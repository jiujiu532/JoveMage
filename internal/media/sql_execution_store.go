package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
)

const defaultSQLMediaTimeout = 10 * time.Second

// SQLExecutionStore 是基于 *storage.SQLStore（jm_image_tasks + jm_dedup_facts）实现的图片执行与幂等账本。
//   - 所有读写均采用短事务/短查询，严禁在事务或数据库连接占用期间发起上游请求、图片编解码或落盘；
//   - 通过 scope_hash（SHA-256 长度前缀编码）在 SQLite / MySQL / PostgreSQL 三库间保证大小写敏感的调用方隔离幂等；
//   - 通过 jm_dedup_facts 独立保留 Q5 防重、实际结算与待核验事实，覆盖恢复回退可见历史后仍能阻止重复出站与重复计量。
type SQLExecutionStore struct {
	store *storage.SQLStore

	mu             sync.Mutex
	inFlightScopes map[string]string // scopeHash -> fingerprint
	settlingTasks  map[string]bool   // taskID -> true
}

// NewSQLExecutionStore 构造基于关系数据库的图片任务执行账本。
func NewSQLExecutionStore(store *storage.SQLStore) (*SQLExecutionStore, error) {
	if store == nil || store.DB() == nil {
		return nil, errors.New("media: sql execution store requires non-nil SQLStore")
	}
	return &SQLExecutionStore{
		store:          store,
		inFlightScopes: make(map[string]string),
		settlingTasks:  make(map[string]bool),
	}, nil
}

// Store 返回底层共享 *storage.SQLStore。
func (s *SQLExecutionStore) Store() *storage.SQLStore {
	if s == nil {
		return nil
	}
	return s.store
}

func (s *SQLExecutionStore) readCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultSQLMediaTimeout)
}

func scopeHashPtr(callerKind CallerKind, callerID, idempotencyKey string) *string {
	iKey := internalScopeKey(callerKind, callerID, idempotencyKey)
	if iKey == "" {
		return nil
	}
	h := storage.HashKeySHA256(iKey)
	return &h
}

func settleKeyForTask(taskID string) string {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return ""
	}
	return "img-" + id
}

// AcquireIdempotencyGate 执行调用方隔离的大小写敏感幂等闸门检查：
//  1. 无幂等键直接放行（0 次数据库查询）；
//  2. 查询 jm_image_tasks 与 Q5 独立账本 jm_dedup_facts，命中则校验 fingerprint 并返回脱敏记录；
//  3. 未命中则在进程内 inFlightScopes 原子占位并复查一次数据库，消除刚提交释放窗口的竞态；
//  4. 全程不在持有 s.mu 时执行数据库 I/O。
func (s *SQLExecutionStore) AcquireIdempotencyGate(
	callerKind CallerKind,
	callerID string,
	idempotencyKey string,
	fingerprint string,
) (existing *ExecutionRecord, inFlightConflict bool, fpConflict bool, release func(), err error) {
	noop := func() {}
	if s == nil || s.store == nil || s.store.DB() == nil {
		return nil, false, false, noop, errors.New("execution store unavailable: nil SQLStore")
	}
	hashPtr := scopeHashPtr(callerKind, callerID, idempotencyKey)
	if hashPtr == nil {
		return nil, false, false, noop, nil
	}
	hash := *hashPtr
	cid := strings.TrimSpace(callerID)
	idem := strings.TrimSpace(idempotencyKey)

	// 1. 先检查数据库已有记录（jm_image_tasks -> jm_dedup_facts），使已完成任务的并发重放零锁竞争。
	ctx, cancel := s.readCtx(context.Background())
	foundRec, lookupErr := s.lookupByScopeHash(ctx, hash, callerKind, cid, idem)
	cancel()
	if lookupErr != nil {
		return nil, false, false, noop, lookupErr
	}
	if foundRec != nil {
		if foundRec.Fingerprint != fingerprint {
			return nil, false, true, noop, nil
		}
		return foundRec, false, false, noop, nil
	}

	// 2. 在进程内并发飞途表原子占位。
	s.mu.Lock()
	if activeFP, active := s.inFlightScopes[hash]; active {
		s.mu.Unlock()
		if activeFP != fingerprint {
			return nil, false, true, noop, nil
		}
		return nil, true, false, noop, nil
	}
	s.inFlightScopes[hash] = fingerprint
	s.mu.Unlock()

	var once sync.Once
	rel := func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.inFlightScopes, hash)
			s.mu.Unlock()
		})
	}

	// 3. 占位后复查数据库一次，闭合「前驱请求刚写库并释放 inFlightScopes」的极小窗口。
	ctx2, cancel2 := s.readCtx(context.Background())
	recheckRec, recheckErr := s.lookupByScopeHash(ctx2, hash, callerKind, cid, idem)
	cancel2()
	if recheckErr != nil {
		rel()
		return nil, false, false, noop, recheckErr
	}
	if recheckRec != nil {
		rel()
		if recheckRec.Fingerprint != fingerprint {
			return nil, false, true, noop, nil
		}
		return recheckRec, false, false, noop, nil
	}

	return nil, false, false, rel, nil
}

// lookupByScopeHash 按 scope_hash 查询 jm_image_tasks 并与 jm_dedup_facts 交叉核验（Q5）。
func (s *SQLExecutionStore) lookupByScopeHash(
	ctx context.Context,
	scopeHash string,
	callerKind CallerKind,
	callerID string,
	idempotencyKey string,
) (*ExecutionRecord, error) {
	db := s.store.DB().WithContext(ctx)

	var taskRow storage.ImageTaskRow
	err := db.Where("scope_hash = ?", scopeHash).First(&taskRow).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("execution store query failed: %w", err)
	}
	if err == nil {
		if taskRow.CallerKind == string(callerKind) && taskRow.CallerID == callerID && taskRow.IdempotencyKey == idempotencyKey {
			rec := taskRowToExecutionRecord(taskRow)
			// Q5 防重交叉核验：若任务因覆盖恢复回退到 submitting/result_saved，但 jm_dedup_facts 已记录真实结算或待核验，
			// 则优先采用更可信的已执行事实，阻止重发或重复计费。
			if rec.Status == ExecStatusSubmitting || rec.Status == ExecStatusResultSaved {
				fact, factFound, factErr := s.findDedupFact(ctx, rec.TaskID, scopeHash)
				if factErr != nil {
					return nil, factErr
				}
				if factFound {
					if fact.UsageSettled || fact.Status == string(ExecStatusSucceeded) {
						rec.Status = ExecStatusSucceeded
						rec.UsageRecorded = true
						if len(rec.SavedImages) == 0 {
							rec.SavedImages = decodeSavedImagesJSON(fact.SavedImagesJSON)
							rec.SucceededCount = len(rec.SavedImages)
							rec.FromDedupFact = true
						}
						if rec.UpstreamID == "" {
							rec.UpstreamID = strings.TrimSpace(fact.UpstreamID)
						}
					} else if fact.Status == string(ExecStatusPendingVerification) && rec.Status == ExecStatusSubmitting {
						rec.Status = ExecStatusPendingVerification
						rec.ErrorHTTPStatus = 502
						rec.ErrorCode = firstNonEmpty(fact.ErrorCode, ErrCodeVerificationPending)
						rec.ErrorType = ErrTypeServer
						rec.ErrorMessage = firstNonEmpty(string(fact.ErrorMessage), "previous submission exists in dedup ledger; manual verification required")
					}
				}
			}
			return &rec, nil
		}
	}

	// 可见表未命中（如 Q5 覆盖恢复已回退 jm_image_tasks）时，查询独立防重账本 jm_dedup_facts。
	var factRow storage.DedupFactRow
	factErr := db.Where("scope_hash = ?", scopeHash).First(&factRow).Error
	if errors.Is(factErr, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if factErr != nil {
		return nil, fmt.Errorf("execution store dedup query failed: %w", factErr)
	}
	if factRow.CallerKind != string(callerKind) || factRow.CallerID != callerID || factRow.IdempotencyKey != idempotencyKey {
		return nil, nil
	}
	if !isBlockingDedupFact(factRow) {
		return nil, nil
	}
	rec := dedupFactToExecutionRecord(factRow)
	return &rec, nil
}

func isBlockingDedupFact(fact storage.DedupFactRow) bool {
	if fact.UsageSettled {
		return true
	}
	switch ExecutionStatus(fact.Status) {
	case ExecStatusSubmitting, ExecStatusPendingVerification, ExecStatusResultSaved, ExecStatusSucceeded:
		return true
	default:
		return false
	}
}

func (s *SQLExecutionStore) findDedupFact(ctx context.Context, taskID, scopeHash string) (storage.DedupFactRow, bool, error) {
	db := s.store.DB().WithContext(ctx)
	var fact storage.DedupFactRow
	if strings.TrimSpace(taskID) != "" {
		err := db.Where("task_id = ?", strings.TrimSpace(taskID)).First(&fact).Error
		if err == nil {
			return fact, true, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return storage.DedupFactRow{}, false, fmt.Errorf("execution store dedup lookup failed: %w", err)
		}
	}
	if strings.TrimSpace(scopeHash) != "" {
		err := db.Where("scope_hash = ?", strings.TrimSpace(scopeHash)).First(&fact).Error
		if err == nil {
			return fact, true, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return storage.DedupFactRow{}, false, fmt.Errorf("execution store dedup scope lookup failed: %w", err)
		}
	}
	return storage.DedupFactRow{}, false, nil
}

// IsSettling 报告指定 taskID 当前是否正在由进程内协程执行 result_saved -> succeeded 结算。
func (s *SQLExecutionStore) IsSettling(taskID string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settlingTasks[strings.TrimSpace(taskID)]
}

// Get 按 TaskID 查询单条脱敏执行记录副本；
// 若 jm_image_tasks 不含该记录，则回查 Q5 独立防重账本 jm_dedup_facts 中未结算的 pending_verification 孤立事实。
func (s *SQLExecutionStore) Get(taskID string) (ExecutionRecord, bool) {
	rec, ok, err := s.GetStrict(context.Background(), taskID)
	if err != nil || !ok {
		return ExecutionRecord{}, false
	}
	return rec, true
}

// GetStrict 按 TaskID 查询单条脱敏执行记录副本，并显式区分记录不存在与底层数据库错误。
func (s *SQLExecutionStore) GetStrict(ctx context.Context, taskID string) (ExecutionRecord, bool, error) {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return ExecutionRecord{}, false, errors.New("execution store unavailable: nil SQLStore")
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return ExecutionRecord{}, false, nil
	}
	qCtx, cancel := s.readCtx(ctx)
	defer cancel()
	var row storage.ImageTaskRow
	err := s.store.DB().WithContext(qCtx).Where("task_id = ?", id).First(&row).Error
	if err == nil {
		if row.TaskID == id {
			return taskRowToExecutionRecord(row), true, nil
		}
		// 兼容 MySQL 大小写不敏感默认排序规则：发现大小写碰撞时仅取有限候选做精确逐字符核对。
		var candidates []storage.ImageTaskRow
		if listErr := s.store.DB().WithContext(qCtx).Where("task_id = ?", id).Limit(16).Find(&candidates).Error; listErr != nil {
			return ExecutionRecord{}, false, fmt.Errorf("execution store get failed: %w", listErr)
		}
		for _, cand := range candidates {
			if cand.TaskID == id {
				return taskRowToExecutionRecord(cand), true, nil
			}
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return ExecutionRecord{}, false, fmt.Errorf("execution store get failed: %w", err)
	}
	var fact storage.DedupFactRow
	fErr := s.store.DB().WithContext(qCtx).
		Where("task_id = ? AND status = ? AND usage_settled = ?", id, string(ExecStatusPendingVerification), false).
		First(&fact).Error
	if fErr == nil {
		if fact.TaskID == id {
			return dedupFactToExecutionRecord(fact), true, nil
		}
		var factCandidates []storage.DedupFactRow
		if listErr := s.store.DB().WithContext(qCtx).
			Where("task_id = ? AND status = ? AND usage_settled = ?", id, string(ExecStatusPendingVerification), false).
			Limit(16).Find(&factCandidates).Error; listErr != nil {
			return ExecutionRecord{}, false, fmt.Errorf("execution store dedup get failed: %w", listErr)
		}
		for _, cand := range factCandidates {
			if cand.TaskID == id {
				return dedupFactToExecutionRecord(cand), true, nil
			}
		}
		return ExecutionRecord{}, false, nil
	}
	if errors.Is(fErr, gorm.ErrRecordNotFound) {
		return ExecutionRecord{}, false, nil
	}
	return ExecutionRecord{}, false, fmt.Errorf("execution store dedup get failed: %w", fErr)
}

// ListByStatus 使用状态复合索引返回指定状态的执行记录列表（按 UpdatedAt 降序）。
func (s *SQLExecutionStore) ListByStatus(status ExecutionStatus) []ExecutionRecord {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return nil
	}
	ctx, cancel := s.readCtx(context.Background())
	defer cancel()
	var rows []storage.ImageTaskRow
	err := s.store.DB().WithContext(ctx).
		Where("status = ?", string(status)).
		Order("updated_at_s DESC, created_at_s DESC, task_id ASC").
		Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return []ExecutionRecord{}
	}
	out := make([]ExecutionRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, taskRowToExecutionRecord(row))
	}
	return out
}

// ListPendingVerificationsIncludingDedup 返回 jm_image_tasks 中全部 pending_verification 记录，
// 并合并覆盖恢复后仅留存在 jm_dedup_facts 中的孤立 pending_verification 记录（Q5 可追溯保证）。
func (s *SQLExecutionStore) ListPendingVerificationsIncludingDedup(ctx context.Context) ([]ExecutionRecord, error) {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return nil, errors.New("execution store unavailable: nil SQLStore")
	}
	qCtx, cancel := s.readCtx(ctx)
	defer cancel()
	db := s.store.DB().WithContext(qCtx)

	var taskRows []storage.ImageTaskRow
	if err := db.Where("status = ?", string(ExecStatusPendingVerification)).
		Order("updated_at_s DESC, created_at_s DESC, task_id ASC").
		Find(&taskRows).Error; err != nil {
		return nil, fmt.Errorf("execution store list pending tasks failed: %w", err)
	}

	var factRows []storage.DedupFactRow
	if err := db.Where("status = ? AND usage_settled = ?", string(ExecStatusPendingVerification), false).
		Order("updated_at_s DESC, created_at_s DESC, task_id ASC").
		Find(&factRows).Error; err != nil {
		return nil, fmt.Errorf("execution store list pending dedup facts failed: %w", err)
	}

	seen := make(map[string]struct{}, len(taskRows)+len(factRows))
	out := make([]ExecutionRecord, 0, len(taskRows)+len(factRows))
	for _, row := range taskRows {
		rec := taskRowToExecutionRecord(row)
		seen[rec.TaskID] = struct{}{}
		out = append(out, rec)
	}
	for _, fact := range factRows {
		tid := strings.TrimSpace(fact.TaskID)
		if tid == "" {
			continue
		}
		if _, exists := seen[tid]; exists {
			continue
		}
		seen[tid] = struct{}{}
		out = append(out, dedupFactToExecutionRecord(fact))
	}
	sortExecutionRecordsDesc(out)
	return out, nil
}

// SaveSubmitting 在短事务内原子写入 jm_image_tasks（submitting）并同步写入 jm_dedup_facts；
// 若在数据库唯一约束层检测到同 scope_hash 并发碰撞，返回结构化 *ExecutionScopeConflictError。
func (s *SQLExecutionStore) SaveSubmitting(ctx context.Context, rec ExecutionRecord) error {
	if s == nil || s.store == nil {
		return errors.New("execution store unavailable: nil SQLStore")
	}
	rec.Status = ExecStatusSubmitting
	cleaned := sanitizeExecutionRecord(rec)
	if cleaned.TaskID == "" {
		return errors.New("execution store: task_id is required")
	}
	taskRow := executionRecordToTaskRow(cleaned)
	factRow := executionRecordToDedupFactRow(cleaned)

	err := s.store.WithTx(ctx, func(tx *gorm.DB) error {
		// 清理历史已确认失败且未结算的同 scope_hash 残留键，避免合法重试被失败记录误拦。
		if factRow.ScopeHash != nil {
			if clrErr := tx.Model(&storage.DedupFactRow{}).
				Where("scope_hash = ? AND status = ? AND usage_settled = ?", *factRow.ScopeHash, string(ExecStatusFailed), false).
				Update("scope_hash", nil).Error; clrErr != nil {
				return clrErr
			}
		}
		if createErr := tx.Create(&taskRow).Error; createErr != nil {
			return createErr
		}
		return upsertDedupFactTx(tx, factRow, false)
	})
	if err != nil {
		if taskRow.ScopeHash != nil && isUniqueConstraintErr(err) {
			fpMismatch := false
			rCtx, cancel := s.readCtx(context.Background())
			existing, lookupErr := s.lookupByScopeHash(rCtx, *taskRow.ScopeHash, cleaned.CallerKind, cleaned.CallerID, cleaned.IdempotencyKey)
			cancel()
			if lookupErr == nil && existing != nil && existing.Fingerprint != cleaned.Fingerprint {
				fpMismatch = true
			}
			return &ExecutionScopeConflictError{
				ScopeKey:            cleaned.ScopeKey,
				FingerprintMismatch: fpMismatch,
			}
		}
		return err
	}
	return nil
}

// SaveAcceptanceCheckpoint 在 submitting 状态下以短事务持久化上游受理检查点，
// 保持 recovery_next_at_s = 0（不激活后台调度）并推进 version。
func (s *SQLExecutionStore) SaveAcceptanceCheckpoint(ctx context.Context, taskID string, meta RecoveryMetadata, updatedAt int64) error {
	if s == nil || s.store == nil {
		return errors.New("execution store unavailable: nil SQLStore")
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return errors.New("execution store: task_id is required")
	}
	encoded, err := EncodeRecoveryMetadata(&meta)
	if err != nil {
		return err
	}
	return s.store.WithTx(ctx, func(tx *gorm.DB) error {
		var row storage.ImageTaskRow
		findErr := tx.Where("task_id = ?", id).First(&row).Error
		if errors.Is(findErr, gorm.ErrRecordNotFound) {
			return fmt.Errorf("execution store: task %q not found", id)
		}
		if findErr != nil {
			return findErr
		}
		if row.Status != string(ExecStatusSubmitting) {
			return fmt.Errorf("execution store: task %q is in status %q, not submitting", id, row.Status)
		}
		nextUpdated := row.UpdatedAtS
		if updatedAt > 0 {
			nextUpdated = updatedAt
		}
		res := tx.Model(&storage.ImageTaskRow{}).
			Where("task_id = ? AND status = ? AND version = ?", id, string(ExecStatusSubmitting), row.Version).
			Updates(map[string]any{
				"recovery_json":      storage.JSONText(encoded),
				"recovery_next_at_s": int64(0),
				"updated_at_s":       nextUpdated,
				"version":            row.Version + 1,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return fmt.Errorf("execution store: acceptance checkpoint conflict for task %q", id)
		}
		return nil
	})
}

// TransitionToPendingVerification 使用乐观版本条件更新将 submitting 原子推进至 pending_verification，
// 并在同一短事务内镜像更新 jm_dedup_facts。
func (s *SQLExecutionStore) TransitionToPendingVerification(
	ctx context.Context,
	taskID string,
	upstreamID string,
	reason string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
) (ExecutionRecord, bool, error) {
	return s.TransitionToPendingWithRecovery(ctx, taskID, upstreamID, reason, outboundCount, elapsedMS, updatedAt, nil, 0)
}

// TransitionToPendingWithRecovery 在 submitting -> pending_verification 同事务内原子合并并落盘恢复元数据与下次处理时间，
// 保留先前已落盘的可信受理检查点，并同步镜像 jm_dedup_facts。
func (s *SQLExecutionStore) TransitionToPendingWithRecovery(
	ctx context.Context,
	taskID string,
	upstreamID string,
	reason string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
	meta *RecoveryMetadata,
	nextAtS int64,
) (ExecutionRecord, bool, error) {
	if s == nil || s.store == nil {
		return ExecutionRecord{}, false, errors.New("execution store unavailable: nil SQLStore")
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return ExecutionRecord{}, false, nil
	}

	var (
		updated ExecutionRecord
		changed bool
	)
	err := s.store.WithTx(ctx, func(tx *gorm.DB) error {
		var row storage.ImageTaskRow
		findErr := tx.Where("task_id = ?", id).First(&row).Error
		if errors.Is(findErr, gorm.ErrRecordNotFound) {
			return nil
		}
		if findErr != nil {
			return findErr
		}
		if row.Status != string(ExecStatusSubmitting) {
			return nil
		}

		nextUpstream := row.UpstreamID
		if trimmed := sanitizePublicErrorMessage(strings.TrimSpace(upstreamID)); trimmed != "" {
			nextUpstream = trimmed
		}
		nextOutbound := row.OutboundCount
		if outboundCount > 0 {
			nextOutbound = outboundCount
		}
		nextElapsed := row.ElapsedMs
		if elapsedMS >= 0 {
			nextElapsed = elapsedMS
		}
		nextUpdated := row.UpdatedAtS
		if updatedAt > 0 {
			nextUpdated = updatedAt
		}
		safeMsg := sanitizePublicErrorMessage(reason)

		existingMeta, _, _ := DecodeRecoveryMetadata(string(row.RecoveryJSON))
		mergedMeta, effNext := mergeRecoveryOnPending(existingMeta, meta, nextAtS, nextUpdated)
		var recoveryJSONStr string
		if mergedMeta != nil {
			var encErr error
			recoveryJSONStr, encErr = EncodeRecoveryMetadata(mergedMeta)
			if encErr != nil {
				return encErr
			}
		} else {
			recoveryJSONStr = string(row.RecoveryJSON)
		}

		res := tx.Model(&storage.ImageTaskRow{}).
			Where("task_id = ? AND status = ? AND version = ?", id, string(ExecStatusSubmitting), row.Version).
			Updates(map[string]any{
				"status":             string(ExecStatusPendingVerification),
				"upstream_id":        nextUpstream,
				"outbound_count":     nextOutbound,
				"error_http_status":  502,
				"error_code":         ErrCodeVerificationPending,
				"error_type":         ErrTypeServer,
				"error_message":      storage.JSONText(safeMsg),
				"elapsed_ms":         nextElapsed,
				"updated_at_s":       nextUpdated,
				"recovery_json":      storage.JSONText(recoveryJSONStr),
				"recovery_next_at_s": effNext,
				"version":            row.Version + 1,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return nil
		}

		row.Status = string(ExecStatusPendingVerification)
		row.UpstreamID = nextUpstream
		row.OutboundCount = nextOutbound
		row.ErrorHTTPStatus = 502
		row.ErrorCode = ErrCodeVerificationPending
		row.ErrorType = ErrTypeServer
		row.ErrorMessage = storage.JSONText(safeMsg)
		row.ElapsedMs = nextElapsed
		row.UpdatedAtS = nextUpdated
		row.RecoveryJSON = storage.JSONText(recoveryJSONStr)
		row.RecoveryNextAtS = effNext
		row.Version++

		updated = taskRowToExecutionRecord(row)
		factRow := executionRecordToDedupFactRow(updated)
		if mirrorErr := upsertDedupFactTx(tx, factRow, false); mirrorErr != nil {
			return mirrorErr
		}
		changed = true
		return nil
	})
	if err != nil {
		return ExecutionRecord{}, false, err
	}
	return updated, changed, nil
}

// hasSettledOrSavedDedupConflictTx 核验 jm_dedup_facts 中是否已存在该任务或同幂等键的已结算/已成功/已存图事实。
func hasSettledOrSavedDedupConflictTx(tx *gorm.DB, taskID string, scopeHash *string) (bool, error) {
	var cnt int64
	if err := tx.Model(&storage.DedupFactRow{}).
		Where("task_id = ? AND (usage_settled = ? OR status IN (?, ?))",
			taskID, true, string(ExecStatusSucceeded), string(ExecStatusResultSaved)).
		Count(&cnt).Error; err != nil {
		return false, err
	}
	if cnt > 0 {
		return true, nil
	}
	if scopeHash != nil && strings.TrimSpace(*scopeHash) != "" {
		if err := tx.Model(&storage.DedupFactRow{}).
			Where("scope_hash = ? AND (usage_settled = ? OR status IN (?, ?))",
				strings.TrimSpace(*scopeHash), true, string(ExecStatusSucceeded), string(ExecStatusResultSaved)).
			Count(&cnt).Error; err != nil {
			return false, err
		}
		if cnt > 0 {
			return true, nil
		}
	}
	return false, nil
}

func hasSettledDedupConflictTx(tx *gorm.DB, taskID string, scopeHash *string) (bool, error) {
	var cnt int64
	if err := tx.Model(&storage.DedupFactRow{}).
		Where("task_id = ? AND (usage_settled = ? OR status = ?)",
			taskID, true, string(ExecStatusSucceeded)).
		Count(&cnt).Error; err != nil {
		return false, err
	}
	if cnt > 0 {
		return true, nil
	}
	if scopeHash != nil && strings.TrimSpace(*scopeHash) != "" {
		if err := tx.Model(&storage.DedupFactRow{}).
			Where("scope_hash = ? AND (usage_settled = ? OR status = ?)",
				strings.TrimSpace(*scopeHash), true, string(ExecStatusSucceeded)).
			Count(&cnt).Error; err != nil {
			return false, err
		}
		if cnt > 0 {
			return true, nil
		}
	}
	return false, nil
}

func dedupFactDigestOfRow(fact storage.DedupFactRow) string {
	return ComputeDedupFactDigest(
		fact.SeqID,
		fact.TaskID,
		derefString(fact.ScopeHash),
		fact.Status,
		fact.UsageSettled,
		fact.OutboundCount,
		fact.UpdatedAtS,
		fact.ErrorCode,
	)
}

func applyDedupFactConditionalWhere(tx *gorm.DB, fact storage.DedupFactRow) *gorm.DB {
	q := tx.Where(
		"seq_id = ? AND task_id = ? AND status = ? AND usage_settled = ? AND updated_at_s = ? AND outbound_count = ? AND error_code = ?",
		fact.SeqID,
		fact.TaskID,
		string(ExecStatusPendingVerification),
		false,
		fact.UpdatedAtS,
		fact.OutboundCount,
		fact.ErrorCode,
	)
	if fact.ScopeHash != nil {
		q = q.Where("scope_hash = ?", *fact.ScopeHash)
	} else {
		q = q.Where("scope_hash IS NULL")
	}
	return q
}

// TransitionToFailed 使用乐观版本条件更新将 submitting / pending_verification 原子推进至 failed；
// 仅当 jm_dedup_facts 尚未标记已结算/成功时，将其同步标记为 failed 并释放 scope_hash。
func (s *SQLExecutionStore) TransitionToFailed(
	ctx context.Context,
	taskID string,
	svcErr *ServiceError,
	upstreamID string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
) (ExecutionRecord, bool, error) {
	return s.TransitionToFailedConditional(ctx, taskID, nil, svcErr, upstreamID, outboundCount, elapsedMS, updatedAt)
}

// TransitionToFailedConditional 在严格并发条件 CAS 下将任务或孤立防重事实推进至 failed 并清零 recovery_next_at_s。
func (s *SQLExecutionStore) TransitionToFailedConditional(
	ctx context.Context,
	taskID string,
	cond *ResolutionCondition,
	svcErr *ServiceError,
	upstreamID string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
) (ExecutionRecord, bool, error) {
	if s == nil || s.store == nil {
		return ExecutionRecord{}, false, errors.New("execution store unavailable: nil SQLStore")
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return ExecutionRecord{}, false, nil
	}

	var (
		updated ExecutionRecord
		changed bool
	)
	err := s.store.WithTx(ctx, func(tx *gorm.DB) error {
		updateOrphanFact := func(requireDigest bool) error {
			var fact storage.DedupFactRow
			fErr := tx.Where("task_id = ? AND status = ? AND usage_settled = ?",
				id, string(ExecStatusPendingVerification), false).First(&fact).Error
			if errors.Is(fErr, gorm.ErrRecordNotFound) {
				return nil
			}
			if fErr != nil {
				return fErr
			}
			if requireDigest {
				if cond.CallerKind != "" && (fact.CallerKind != string(cond.CallerKind) || fact.CallerID != cond.CallerID) {
					return nil
				}
				if dedupFactDigestOfRow(fact) != cond.ExpectedFactDigest {
					return nil
				}
			}

			nextUpstream := fact.UpstreamID
			if trimmed := sanitizePublicErrorMessage(strings.TrimSpace(upstreamID)); trimmed != "" {
				nextUpstream = trimmed
			}
			nextOutbound := fact.OutboundCount
			if outboundCount >= 0 {
				nextOutbound = outboundCount
			}
			nextHTTPStatus := 502
			nextErrCode := firstNonEmpty(fact.ErrorCode, ErrCodeUpstreamError)
			nextErrType := ErrTypeServer
			nextErrMsg := string(fact.ErrorMessage)
			nextRetryAfter := 0
			if svcErr != nil {
				nextHTTPStatus = svcErr.HTTPStatus
				nextErrCode = svcErr.Code
				nextErrType = svcErr.Type
				nextErrMsg = sanitizePublicErrorMessage(svcErr.Message)
				nextRetryAfter = svcErr.RetryAfterSecs
			}
			nextUpdated := fact.UpdatedAtS
			if updatedAt > 0 {
				nextUpdated = updatedAt
			}

			q := tx.Model(&storage.DedupFactRow{})
			if requireDigest {
				q = applyDedupFactConditionalWhere(q, fact)
			} else {
				q = q.Where("task_id = ? AND status = ? AND usage_settled = ?",
					id, string(ExecStatusPendingVerification), false)
			}
			res := q.Updates(map[string]any{
				"status":         string(ExecStatusFailed),
				"scope_hash":     nil,
				"upstream_id":    nextUpstream,
				"outbound_count": nextOutbound,
				"error_code":     nextErrCode,
				"error_message":  storage.JSONText(nextErrMsg),
				"updated_at_s":   nextUpdated,
			})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return nil
			}

			fact.Status = string(ExecStatusFailed)
			fact.ScopeHash = nil
			fact.UpstreamID = nextUpstream
			fact.OutboundCount = nextOutbound
			fact.ErrorCode = nextErrCode
			fact.ErrorMessage = storage.JSONText(nextErrMsg)
			fact.UpdatedAtS = nextUpdated

			updated = dedupFactToExecutionRecord(fact)
			updated.Status = ExecStatusFailed
			updated.ErrorHTTPStatus = nextHTTPStatus
			updated.ErrorCode = nextErrCode
			updated.ErrorType = nextErrType
			updated.ErrorMessage = nextErrMsg
			updated.RetryAfterSecs = nextRetryAfter
			if elapsedMS >= 0 {
				updated.ElapsedMS = elapsedMS
			}
			changed = true
			return nil
		}

		// 若调用方要求严格条件，按 cond.Source 走精确分支，严禁用最新版本替代调用方预期条件。
		if cond != nil && cond.RequireCondition {
			switch cond.Source {
			case PendingSourceDedupFact:
				var taskCnt int64
				if cErr := tx.Model(&storage.ImageTaskRow{}).Where("task_id = ?", id).Count(&taskCnt).Error; cErr != nil {
					return cErr
				}
				if taskCnt > 0 {
					return nil
				}
				return updateOrphanFact(true)
			case PendingSourceImageTask:
				var row storage.ImageTaskRow
				findErr := tx.Where("task_id = ?", id).First(&row).Error
				if errors.Is(findErr, gorm.ErrRecordNotFound) {
					return nil
				}
				if findErr != nil {
					return findErr
				}
				if row.Status != string(ExecStatusPendingVerification) || row.Version != cond.ExpectedVersion || row.UsageRecorded {
					return nil
				}
				if cond.CallerKind != "" && (row.CallerKind != string(cond.CallerKind) || row.CallerID != cond.CallerID) {
					return nil
				}
				conflict, cErr := hasSettledOrSavedDedupConflictTx(tx, id, row.ScopeHash)
				if cErr != nil {
					return cErr
				}
				if conflict {
					return nil
				}
				return s.applyFailedUpdateToTaskRowTx(tx, row, cond.ExpectedVersion, true, svcErr, upstreamID, outboundCount, elapsedMS, updatedAt, &updated, &changed)
			default:
				return nil
			}
		}

		var row storage.ImageTaskRow
		findErr := tx.Where("task_id = ?", id).First(&row).Error
		if errors.Is(findErr, gorm.ErrRecordNotFound) {
			return updateOrphanFact(false)
		}
		if findErr != nil {
			return findErr
		}
		if row.Status != string(ExecStatusSubmitting) && row.Status != string(ExecStatusPendingVerification) {
			return nil
		}
		if row.UsageRecorded {
			return nil
		}
		conflict, cErr := hasSettledOrSavedDedupConflictTx(tx, id, row.ScopeHash)
		if cErr != nil {
			return cErr
		}
		if conflict {
			return nil
		}
		return s.applyFailedUpdateToTaskRowTx(tx, row, row.Version, false, svcErr, upstreamID, outboundCount, elapsedMS, updatedAt, &updated, &changed)
	})
	if err != nil {
		return ExecutionRecord{}, false, err
	}
	return updated, changed, nil
}

func (s *SQLExecutionStore) applyFailedUpdateToTaskRowTx(
	tx *gorm.DB,
	row storage.ImageTaskRow,
	expectedVersion uint64,
	onlyPending bool,
	svcErr *ServiceError,
	upstreamID string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
	outRec *ExecutionRecord,
	outChanged *bool,
) error {
	nextUpstream := row.UpstreamID
	if trimmed := sanitizePublicErrorMessage(strings.TrimSpace(upstreamID)); trimmed != "" {
		nextUpstream = trimmed
	}
	nextOutbound := row.OutboundCount
	if outboundCount >= 0 {
		nextOutbound = outboundCount
	}
	nextHTTPStatus := row.ErrorHTTPStatus
	nextErrCode := row.ErrorCode
	nextErrType := row.ErrorType
	nextErrMsg := string(row.ErrorMessage)
	nextRetryAfter := row.RetryAfterSecs
	if svcErr != nil {
		nextHTTPStatus = svcErr.HTTPStatus
		nextErrCode = svcErr.Code
		nextErrType = svcErr.Type
		nextErrMsg = sanitizePublicErrorMessage(svcErr.Message)
		nextRetryAfter = svcErr.RetryAfterSecs
	}
	nextElapsed := row.ElapsedMs
	if elapsedMS >= 0 {
		nextElapsed = elapsedMS
	}
	nextUpdated := row.UpdatedAtS
	if updatedAt > 0 {
		nextUpdated = updatedAt
	}

	nextRecoveryJSON := string(row.RecoveryJSON)
	if existingMeta, has, _ := DecodeRecoveryMetadata(nextRecoveryJSON); has && existingMeta != nil && existingMeta.LocalRepairNeeded {
		existingMeta.LocalRepairNeeded = false
		if enc, encErr := EncodeRecoveryMetadata(existingMeta); encErr == nil {
			nextRecoveryJSON = enc
		}
	}

	q := tx.Model(&storage.ImageTaskRow{})
	if onlyPending {
		q = q.Where("task_id = ? AND status = ? AND version = ?",
			row.TaskID, string(ExecStatusPendingVerification), expectedVersion)
	} else {
		q = q.Where("task_id = ? AND status IN (?, ?) AND version = ?",
			row.TaskID, string(ExecStatusSubmitting), string(ExecStatusPendingVerification), expectedVersion)
	}
	res := q.Updates(map[string]any{
		"status":             string(ExecStatusFailed),
		"upstream_id":        nextUpstream,
		"outbound_count":     nextOutbound,
		"error_http_status":  nextHTTPStatus,
		"error_code":         nextErrCode,
		"error_type":         nextErrType,
		"error_message":      storage.JSONText(nextErrMsg),
		"retry_after_secs":   nextRetryAfter,
		"elapsed_ms":         nextElapsed,
		"updated_at_s":       nextUpdated,
		"recovery_json":      storage.JSONText(nextRecoveryJSON),
		"recovery_next_at_s": int64(0),
		"version":            expectedVersion + 1,
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return nil
	}

	// 不覆盖已经真实结算成功的 Q5 防重事实；未结算任务转为 failed 并释放 scope_hash。
	if dedupErr := tx.Model(&storage.DedupFactRow{}).
		Where("task_id = ? AND usage_settled = ? AND status <> ?", row.TaskID, false, string(ExecStatusSucceeded)).
		Updates(map[string]any{
			"status":         string(ExecStatusFailed),
			"scope_hash":     nil,
			"upstream_id":    nextUpstream,
			"outbound_count": nextOutbound,
			"error_code":     nextErrCode,
			"error_message":  storage.JSONText(nextErrMsg),
			"updated_at_s":   nextUpdated,
		}).Error; dedupErr != nil {
		return dedupErr
	}

	row.Status = string(ExecStatusFailed)
	row.UpstreamID = nextUpstream
	row.OutboundCount = nextOutbound
	row.ErrorHTTPStatus = nextHTTPStatus
	row.ErrorCode = nextErrCode
	row.ErrorType = nextErrType
	row.ErrorMessage = storage.JSONText(nextErrMsg)
	row.RetryAfterSecs = nextRetryAfter
	row.ElapsedMs = nextElapsed
	row.UpdatedAtS = nextUpdated
	row.RecoveryJSON = storage.JSONText(nextRecoveryJSON)
	row.RecoveryNextAtS = 0
	row.Version = expectedVersion + 1

	*outRec = taskRowToExecutionRecord(row)
	*outChanged = true
	return nil
}

// TransitionToResultSaved 使用乐观版本条件更新将 submitting / pending_verification 原子推进至 result_saved，
// 并在同一短事务内镜像更新 jm_dedup_facts（永不降级已 settled 事实）。
func (s *SQLExecutionStore) TransitionToResultSaved(
	ctx context.Context,
	taskID string,
	saved []SavedImageRef,
	upstreamID string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
) (ExecutionRecord, bool, error) {
	return s.TransitionToResultSavedConditional(ctx, taskID, nil, saved, upstreamID, outboundCount, elapsedMS, updatedAt, "")
}

// TransitionToResultSavedConditional 在可选并发条件 CAS 下推进至 result_saved，清零 recovery_next_at_s 并记录恢复来源。
func (s *SQLExecutionStore) TransitionToResultSavedConditional(
	ctx context.Context,
	taskID string,
	cond *ResolutionCondition,
	saved []SavedImageRef,
	upstreamID string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
	recoveredVia string,
) (ExecutionRecord, bool, error) {
	if s == nil || s.store == nil {
		return ExecutionRecord{}, false, errors.New("execution store unavailable: nil SQLStore")
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return ExecutionRecord{}, false, nil
	}

	savedJSON, encErr := encodeSavedImagesJSON(saved)
	if encErr != nil {
		return ExecutionRecord{}, false, encErr
	}

	var (
		updated ExecutionRecord
		changed bool
	)
	err := s.store.WithTx(ctx, func(tx *gorm.DB) error {
		materializeOrphanFact := func(requireDigest bool) error {
			var fact storage.DedupFactRow
			fErr := tx.Where("task_id = ? AND status = ? AND usage_settled = ?",
				id, string(ExecStatusPendingVerification), false).First(&fact).Error
			if errors.Is(fErr, gorm.ErrRecordNotFound) {
				return nil
			}
			if fErr != nil {
				return fErr
			}
			if requireDigest {
				if cond.CallerKind != "" && (fact.CallerKind != string(cond.CallerKind) || fact.CallerID != cond.CallerID) {
					return nil
				}
				if dedupFactDigestOfRow(fact) != cond.ExpectedFactDigest {
					return nil
				}
			}

			nextUpstream := fact.UpstreamID
			if trimmed := sanitizePublicErrorMessage(strings.TrimSpace(upstreamID)); trimmed != "" {
				nextUpstream = trimmed
			}
			nextOutbound := fact.OutboundCount
			if outboundCount > 0 {
				nextOutbound = outboundCount
			}
			if nextOutbound <= 0 {
				nextOutbound = len(saved)
			}
			requestedCount := nextOutbound
			if requestedCount <= 0 {
				requestedCount = 1
			}
			nextElapsed := elapsedMS
			if nextElapsed < 0 {
				nextElapsed = 0
			}
			nextUpdated := fact.UpdatedAtS
			if updatedAt > 0 {
				nextUpdated = updatedAt
			}
			createdAt := fact.CreatedAtS
			if createdAt <= 0 {
				createdAt = nextUpdated
			}

			q := tx.Model(&storage.DedupFactRow{})
			if requireDigest {
				q = applyDedupFactConditionalWhere(q, fact)
			} else {
				q = q.Where("task_id = ? AND status = ? AND usage_settled = ?",
					id, string(ExecStatusPendingVerification), false)
			}
			dedupRes := q.Updates(map[string]any{
				"status":            string(ExecStatusResultSaved),
				"saved_images_json": savedJSON,
				"upstream_id":       nextUpstream,
				"outbound_count":    nextOutbound,
				"error_code":        "",
				"error_message":     storage.JSONText(""),
				"updated_at_s":      nextUpdated,
			})
			if dedupRes.Error != nil {
				return dedupRes.Error
			}
			if dedupRes.RowsAffected != 1 {
				return nil
			}

			var materializedScopeHash *string
			if fact.ScopeHash != nil && strings.TrimSpace(*fact.ScopeHash) != "" {
				sh := strings.TrimSpace(*fact.ScopeHash)
				var clashCnt int64
				if cErr := tx.Model(&storage.ImageTaskRow{}).Where("scope_hash = ?", sh).Count(&clashCnt).Error; cErr != nil {
					return cErr
				}
				if clashCnt == 0 {
					materializedScopeHash = &sh
				}
			}

			var recJSON storage.JSONText
			if nextMeta := applyRecoveredViaMetadata(nil, recoveredVia); nextMeta != nil {
				if encoded, eErr := EncodeRecoveryMetadata(nextMeta); eErr == nil {
					recJSON = storage.JSONText(encoded)
				}
			}

			materialized := storage.ImageTaskRow{
				TaskID:          fact.TaskID,
				ScopeHash:       materializedScopeHash,
				ScopeKey:        PublicScopeKey(CallerKind(fact.CallerKind), fact.CallerID, fact.IdempotencyKey),
				CallerKind:      fact.CallerKind,
				CallerID:        fact.CallerID,
				IdempotencyKey:  fact.IdempotencyKey,
				Fingerprint:     fact.Fingerprint,
				Operation:       fact.Operation,
				ChannelID:       fact.ChannelID,
				Model:           fact.Model,
				ResponseFormat:  "b64_json",
				UpstreamID:      nextUpstream,
				RequestedCount:  requestedCount,
				OutboundCount:   nextOutbound,
				SucceededCount:  len(saved),
				Status:          string(ExecStatusResultSaved),
				SavedImagesJSON: savedJSON,
				UsageRecorded:   false,
				ElapsedMs:       nextElapsed,
				RecoveryJSON:    recJSON,
				RecoveryNextAtS: 0,
				Version:         1,
				CreatedAtS:      createdAt,
				UpdatedAtS:      nextUpdated,
			}
			if cErr := tx.Create(&materialized).Error; cErr != nil {
				return cErr
			}

			updated = taskRowToExecutionRecord(materialized)
			changed = true
			return nil
		}

		updateTaskRow := func(row storage.ImageTaskRow, expectedVersion uint64, onlyPending bool) error {
			nextUpstream := row.UpstreamID
			if trimmed := sanitizePublicErrorMessage(strings.TrimSpace(upstreamID)); trimmed != "" {
				nextUpstream = trimmed
			}
			nextOutbound := row.OutboundCount
			if outboundCount > 0 {
				nextOutbound = outboundCount
			}
			nextElapsed := row.ElapsedMs
			if elapsedMS >= 0 {
				nextElapsed = elapsedMS
			}
			nextUpdated := row.UpdatedAtS
			if updatedAt > 0 {
				nextUpdated = updatedAt
			}

			existingMeta, _, _ := DecodeRecoveryMetadata(string(row.RecoveryJSON))
			nextMeta := applyRecoveredViaMetadata(existingMeta, recoveredVia)
			recoveryJSONStr := string(row.RecoveryJSON)
			if nextMeta != nil {
				var rErr error
				recoveryJSONStr, rErr = EncodeRecoveryMetadata(nextMeta)
				if rErr != nil {
					return rErr
				}
			}

			q := tx.Model(&storage.ImageTaskRow{})
			if onlyPending {
				q = q.Where("task_id = ? AND status = ? AND version = ?",
					id, string(ExecStatusPendingVerification), expectedVersion)
			} else {
				q = q.Where("task_id = ? AND status IN (?, ?) AND version = ?",
					id, string(ExecStatusSubmitting), string(ExecStatusPendingVerification), expectedVersion)
			}
			res := q.Updates(map[string]any{
				"status":             string(ExecStatusResultSaved),
				"saved_images_json":  savedJSON,
				"succeeded_count":    len(saved),
				"outbound_count":     nextOutbound,
				"upstream_id":        nextUpstream,
				"error_http_status":  0,
				"error_code":         "",
				"error_type":         "",
				"error_message":      storage.JSONText(""),
				"retry_after_secs":   0,
				"elapsed_ms":         nextElapsed,
				"updated_at_s":       nextUpdated,
				"recovery_json":      storage.JSONText(recoveryJSONStr),
				"recovery_next_at_s": int64(0),
				"version":            expectedVersion + 1,
			})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return nil
			}

			row.Status = string(ExecStatusResultSaved)
			row.SavedImagesJSON = savedJSON
			row.SucceededCount = len(saved)
			row.OutboundCount = nextOutbound
			row.UpstreamID = nextUpstream
			row.ErrorHTTPStatus = 0
			row.ErrorCode = ""
			row.ErrorType = ""
			row.ErrorMessage = ""
			row.RetryAfterSecs = 0
			row.ElapsedMs = nextElapsed
			row.UpdatedAtS = nextUpdated
			row.RecoveryJSON = storage.JSONText(recoveryJSONStr)
			row.RecoveryNextAtS = 0
			row.Version = expectedVersion + 1

			updated = taskRowToExecutionRecord(row)
			factRow := executionRecordToDedupFactRow(updated)
			if mirrorErr := upsertDedupFactTx(tx, factRow, false); mirrorErr != nil {
				return mirrorErr
			}
			changed = true
			return nil
		}

		if cond != nil && cond.RequireCondition {
			switch cond.Source {
			case PendingSourceDedupFact:
				var taskCnt int64
				if cErr := tx.Model(&storage.ImageTaskRow{}).Where("task_id = ?", id).Count(&taskCnt).Error; cErr != nil {
					return cErr
				}
				if taskCnt > 0 {
					return nil
				}
				return materializeOrphanFact(true)
			case PendingSourceImageTask:
				var row storage.ImageTaskRow
				findErr := tx.Where("task_id = ?", id).First(&row).Error
				if errors.Is(findErr, gorm.ErrRecordNotFound) {
					return nil
				}
				if findErr != nil {
					return findErr
				}
				if row.Status != string(ExecStatusPendingVerification) || row.Version != cond.ExpectedVersion {
					return nil
				}
				if cond.CallerKind != "" && (row.CallerKind != string(cond.CallerKind) || row.CallerID != cond.CallerID) {
					return nil
				}
				settledConflict, cErr := hasSettledDedupConflictTx(tx, id, row.ScopeHash)
				if cErr != nil {
					return cErr
				}
				if settledConflict {
					return nil
				}
				return updateTaskRow(row, cond.ExpectedVersion, true)
			default:
				return nil
			}
		}

		var row storage.ImageTaskRow
		findErr := tx.Where("task_id = ?", id).First(&row).Error
		if errors.Is(findErr, gorm.ErrRecordNotFound) {
			return materializeOrphanFact(false)
		}
		if findErr != nil {
			return findErr
		}
		if row.Status != string(ExecStatusSubmitting) && row.Status != string(ExecStatusPendingVerification) {
			return nil
		}
		return updateTaskRow(row, row.Version, false)
	})
	if err != nil {
		return ExecutionRecord{}, false, err
	}
	return updated, changed, nil
}

// TryClaimSettlement 唯一抢占处于 result_saved 状态的任务以执行终态结算；
// 若 Q5 防重账本已标记该任务实际结算（usage_settled=true），直接修复可见任务状态为 succeeded 并返回 claimed=false，
// 杜绝重复记账。
func (s *SQLExecutionStore) TryClaimSettlement(taskID string) (rec ExecutionRecord, release func(), claimed bool) {
	noop := func() {}
	id := strings.TrimSpace(taskID)
	if s == nil || s.store == nil || s.store.DB() == nil || id == "" {
		return ExecutionRecord{}, noop, false
	}

	s.mu.Lock()
	if s.settlingTasks[id] {
		s.mu.Unlock()
		return ExecutionRecord{}, noop, false
	}
	s.settlingTasks[id] = true
	s.mu.Unlock()

	var once sync.Once
	rel := func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.settlingTasks, id)
			s.mu.Unlock()
		})
	}

	ctx, cancel := s.readCtx(context.Background())
	defer cancel()

	var row storage.ImageTaskRow
	if err := s.store.DB().WithContext(ctx).Where("task_id = ?", id).First(&row).Error; err != nil {
		rel()
		return ExecutionRecord{}, noop, false
	}
	if row.Status != string(ExecStatusResultSaved) {
		rel()
		return ExecutionRecord{}, noop, false
	}

	// Q5 保护：若独立防重账本已记录结算完成，则不触发重复用量写入，直接把可见任务推进为 succeeded。
	fact, found, factErr := s.findDedupFact(ctx, id, derefString(row.ScopeHash))
	if factErr == nil && found && (fact.UsageSettled || fact.Status == string(ExecStatusSucceeded)) {
		reconciled, recErr := s.reconcileTaskFromSettledFact(ctx, row, fact, time.Now().UTC().Unix())
		if recErr == nil && (reconciled || strings.TrimSpace(fact.TaskID) == strings.TrimSpace(row.TaskID)) {
			rel()
			return ExecutionRecord{}, noop, false
		}
	}

	return taskRowToExecutionRecord(row), rel, true
}

// CompleteSettlementCAS 执行 result_saved -> succeeded 的原子 SQL CAS 推进，并在同一短事务内标记 jm_dedup_facts.usage_settled=true。
func (s *SQLExecutionStore) CompleteSettlementCAS(ctx context.Context, taskID string, updatedAt int64) (ExecutionRecord, bool, error) {
	return s.CompleteSettlementWithHook(ctx, taskID, updatedAt, nil)
}

// CompleteSettlementWithHook 在同一短事务内原子完成：
//  1. jm_image_tasks 条件 CAS（result_saved -> succeeded, usage_recorded=true, version+1）；
//  2. jm_dedup_facts 标记 status=succeeded, usage_settled=true；
//  3. 可选执行 onTx(tx)（如在同一事务内原子写入用量账本），任一步失败整体回滚。
func (s *SQLExecutionStore) CompleteSettlementWithHook(
	ctx context.Context,
	taskID string,
	updatedAt int64,
	onTx func(tx *gorm.DB) error,
) (ExecutionRecord, bool, error) {
	if s == nil || s.store == nil {
		return ExecutionRecord{}, false, errors.New("execution store unavailable: nil SQLStore")
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return ExecutionRecord{}, false, nil
	}

	var (
		settled ExecutionRecord
		won     bool
	)
	err := s.store.WithTx(ctx, func(tx *gorm.DB) error {
		var row storage.ImageTaskRow
		findErr := tx.Where("task_id = ?", id).First(&row).Error
		if errors.Is(findErr, gorm.ErrRecordNotFound) {
			return nil
		}
		if findErr != nil {
			return findErr
		}
		if row.Status != string(ExecStatusResultSaved) {
			return nil
		}

		nextUpdated := row.UpdatedAtS
		if updatedAt > 0 {
			nextUpdated = updatedAt
		}

		res := tx.Model(&storage.ImageTaskRow{}).
			Where("task_id = ? AND status = ? AND version = ?", id, string(ExecStatusResultSaved), row.Version).
			Updates(map[string]any{
				"status":             string(ExecStatusSucceeded),
				"usage_recorded":     true,
				"recovery_next_at_s": int64(0),
				"updated_at_s":       nextUpdated,
				"version":            row.Version + 1,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return nil
		}

		row.Status = string(ExecStatusSucceeded)
		row.UsageRecorded = true
		row.RecoveryNextAtS = 0
		row.UpdatedAtS = nextUpdated
		row.Version++

		settled = taskRowToExecutionRecord(row)
		var existingFact storage.DedupFactRow
		factFound := false
		if fErr := tx.Where("task_id = ?", id).First(&existingFact).Error; fErr == nil {
			factFound = true
		} else if !errors.Is(fErr, gorm.ErrRecordNotFound) {
			return fErr
		}
		alreadySettled := factFound && (existingFact.UsageSettled || existingFact.Status == string(ExecStatusSucceeded))

		factRow := executionRecordToDedupFactRow(settled)
		factRow.UsageSettled = true
		if mirrorErr := upsertDedupFactTx(tx, factRow, true); mirrorErr != nil {
			return mirrorErr
		}

		// Q5 原子防双计费：若独立防重账本在事务内已确认结算完成，跳过 onTx 用量写入，仅推进可见任务态。
		if onTx != nil && !alreadySettled {
			if hookErr := onTx(tx); hookErr != nil {
				return hookErr
			}
		}
		won = true
		return nil
	})
	if err != nil {
		return ExecutionRecord{}, false, err
	}
	return settled, won, nil
}

// DeletePendingForRetry 在管理员人工确认上游未受理且允许原幂等键重试时，
// 在同一短事务内移除 jm_image_tasks 中的 pending_verification 记录并清理可重试的 pending 防重事实。
func (s *SQLExecutionStore) DeletePendingForRetry(ctx context.Context, taskID string) (bool, error) {
	return s.DeletePendingForRetryConditional(ctx, taskID, nil)
}

// DeletePendingForRetryConditional 在严格并发条件 CAS 下移除 pending_verification 记录或孤立防重事实，
// 同步校验不存在已结算或已存图冲突。
func (s *SQLExecutionStore) DeletePendingForRetryConditional(ctx context.Context, taskID string, cond *ResolutionCondition) (bool, error) {
	if s == nil || s.store == nil {
		return false, errors.New("execution store unavailable: nil SQLStore")
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return false, nil
	}

	var deleted bool
	err := s.store.WithTx(ctx, func(tx *gorm.DB) error {
		deleteOrphanFact := func(requireDigest bool) error {
			var taskCnt int64
			if cntErr := tx.Model(&storage.ImageTaskRow{}).Where("task_id = ?", id).Count(&taskCnt).Error; cntErr != nil {
				return cntErr
			}
			if taskCnt > 0 {
				return nil
			}
			if requireDigest {
				var fact storage.DedupFactRow
				fErr := tx.Where("task_id = ? AND status = ? AND usage_settled = ?",
					id, string(ExecStatusPendingVerification), false).First(&fact).Error
				if errors.Is(fErr, gorm.ErrRecordNotFound) {
					return nil
				}
				if fErr != nil {
					return fErr
				}
				if cond.CallerKind != "" && (fact.CallerKind != string(cond.CallerKind) || fact.CallerID != cond.CallerID) {
					return nil
				}
				if dedupFactDigestOfRow(fact) != cond.ExpectedFactDigest {
					return nil
				}
				dedupRes := applyDedupFactConditionalWhere(tx, fact).Delete(&storage.DedupFactRow{})
				if dedupRes.Error != nil {
					return dedupRes.Error
				}
				if dedupRes.RowsAffected == 1 {
					deleted = true
				}
				return nil
			}
			dedupRes := tx.Where("task_id = ? AND status = ? AND usage_settled = ?",
				id, string(ExecStatusPendingVerification), false).
				Delete(&storage.DedupFactRow{})
			if dedupRes.Error != nil {
				return dedupRes.Error
			}
			if dedupRes.RowsAffected > 0 {
				deleted = true
			}
			return nil
		}

		if cond != nil && cond.RequireCondition {
			switch cond.Source {
			case PendingSourceDedupFact:
				return deleteOrphanFact(true)
			case PendingSourceImageTask:
				var row storage.ImageTaskRow
				findErr := tx.Where("task_id = ?", id).First(&row).Error
				if errors.Is(findErr, gorm.ErrRecordNotFound) {
					return nil
				}
				if findErr != nil {
					return findErr
				}
				if row.Status != string(ExecStatusPendingVerification) || row.Version != cond.ExpectedVersion || row.UsageRecorded {
					return nil
				}
				if cond.CallerKind != "" && (row.CallerKind != string(cond.CallerKind) || row.CallerID != cond.CallerID) {
					return nil
				}
				conflict, cErr := hasSettledOrSavedDedupConflictTx(tx, id, row.ScopeHash)
				if cErr != nil {
					return cErr
				}
				if conflict {
					return nil
				}
				res := tx.Where("task_id = ? AND status = ? AND version = ?",
					id, string(ExecStatusPendingVerification), cond.ExpectedVersion).
					Delete(&storage.ImageTaskRow{})
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected != 1 {
					return nil
				}
				if dedupErr := tx.Where("task_id = ? AND status = ? AND usage_settled = ?",
					id, string(ExecStatusPendingVerification), false).
					Delete(&storage.DedupFactRow{}).Error; dedupErr != nil {
					return dedupErr
				}
				deleted = true
				return nil
			default:
				return nil
			}
		}

		var row storage.ImageTaskRow
		findErr := tx.Where("task_id = ?", id).First(&row).Error
		if errors.Is(findErr, gorm.ErrRecordNotFound) {
			return deleteOrphanFact(false)
		}
		if findErr != nil {
			return findErr
		}
		if row.Status != string(ExecStatusPendingVerification) || row.UsageRecorded {
			return nil
		}
		conflict, cErr := hasSettledOrSavedDedupConflictTx(tx, id, row.ScopeHash)
		if cErr != nil {
			return cErr
		}
		if conflict {
			return nil
		}
		res := tx.Where("task_id = ? AND status = ? AND version = ?",
			id, string(ExecStatusPendingVerification), row.Version).
			Delete(&storage.ImageTaskRow{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return nil
		}
		if dedupErr := tx.Where("task_id = ? AND status = ? AND usage_settled = ?",
			id, string(ExecStatusPendingVerification), false).
			Delete(&storage.DedupFactRow{}).Error; dedupErr != nil {
			return dedupErr
		}
		deleted = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return deleted, nil
}

// ClaimDueRecoveryTasks 按索引 idx_jm_image_tasks_recovery_due 选出到期需处理的 pending_verification 候选任务。
func (s *SQLExecutionStore) ClaimDueRecoveryTasks(ctx context.Context, nowUnix int64, limit int) ([]ExecutionRecord, error) {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return nil, errors.New("execution store unavailable: nil SQLStore")
	}
	if limit <= 0 {
		limit = DefaultRecoveryBatchLimit
	}
	qCtx, cancel := s.readCtx(ctx)
	defer cancel()

	var rows []storage.ImageTaskRow
	if err := s.store.DB().WithContext(qCtx).
		Where("status = ? AND recovery_next_at_s > 0 AND recovery_next_at_s <= ?",
			string(ExecStatusPendingVerification), nowUnix).
		Order("recovery_next_at_s ASC, seq_id ASC").
		Limit(limit).
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("execution store claim due recovery tasks failed: %w", err)
	}
	out := make([]ExecutionRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, taskRowToExecutionRecord(row))
	}
	return out, nil
}

// ListLocalRepairCandidates 按状态索引有限量扫描 result_saved 与已过时 submitting 任务，用于本地修复兜底巡检。
func (s *SQLExecutionStore) ListLocalRepairCandidates(ctx context.Context, staleBeforeUnix int64, limit int) ([]ExecutionRecord, error) {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return nil, errors.New("execution store unavailable: nil SQLStore")
	}
	if limit <= 0 {
		limit = DefaultRecoveryBatchLimit
	}
	qCtx, cancel := s.readCtx(ctx)
	defer cancel()
	db := s.store.DB().WithContext(qCtx)

	half := limit / 2
	if half < 1 {
		half = 1
	}

	var savedRows []storage.ImageTaskRow
	if err := db.Where("status = ?", string(ExecStatusResultSaved)).
		Order("updated_at_s ASC, seq_id ASC").
		Limit(limit).
		Find(&savedRows).Error; err != nil {
		return nil, fmt.Errorf("execution store list local repair result_saved failed: %w", err)
	}

	subLimit := limit - len(savedRows)
	if subLimit < half {
		subLimit = half
	}
	var subRows []storage.ImageTaskRow
	if err := db.Where("status = ? AND updated_at_s <= ?", string(ExecStatusSubmitting), staleBeforeUnix).
		Order("updated_at_s ASC, seq_id ASC").
		Limit(subLimit).
		Find(&subRows).Error; err != nil {
		return nil, fmt.Errorf("execution store list local repair submitting failed: %w", err)
	}

	out := make([]ExecutionRecord, 0, limit)
	takeSaved := len(savedRows)
	if takeSaved > limit-len(subRows) {
		takeSaved = limit - len(subRows)
		if takeSaved < half && len(savedRows) >= half {
			takeSaved = half
		}
	}
	if takeSaved > len(savedRows) {
		takeSaved = len(savedRows)
	}
	for i := 0; i < takeSaved; i++ {
		out = append(out, taskRowToExecutionRecord(savedRows[i]))
	}
	for i := 0; i < len(subRows) && len(out) < limit; i++ {
		out = append(out, taskRowToExecutionRecord(subRows[i]))
	}
	return out, nil
}

// ClaimExternalPollCAS 在短事务内以乐观版本 CAS 领取一次外部上游回查租约：
// 末轮领取时调用方须置 LocalRepairNeeded=true 且 leaseUntilS > 0，绝不可提前清零 recovery_next_at_s。
func (s *SQLExecutionStore) ClaimExternalPollCAS(
	ctx context.Context,
	taskID string,
	expectedVersion uint64,
	nextMeta RecoveryMetadata,
	leaseUntilS int64,
	updatedAt int64,
) (ExecutionRecord, bool, error) {
	if leaseUntilS <= 0 {
		return ExecutionRecord{}, false, errors.New("execution store: leaseUntilS must be > 0 on external poll claim")
	}
	return s.UpdateRecoveryStateCAS(ctx, taskID, expectedVersion, nextMeta, leaseUntilS, updatedAt)
}

// UpdateRecoveryStateCAS 在短事务内以乐观版本 CAS 更新 pending_verification 任务的恢复元数据与下次处理时间。
func (s *SQLExecutionStore) UpdateRecoveryStateCAS(
	ctx context.Context,
	taskID string,
	expectedVersion uint64,
	meta RecoveryMetadata,
	nextAtS int64,
	updatedAt int64,
) (ExecutionRecord, bool, error) {
	if s == nil || s.store == nil {
		return ExecutionRecord{}, false, errors.New("execution store unavailable: nil SQLStore")
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return ExecutionRecord{}, false, nil
	}
	encoded, err := EncodeRecoveryMetadata(&meta)
	if err != nil {
		return ExecutionRecord{}, false, err
	}

	var (
		updated ExecutionRecord
		changed bool
	)
	txErr := s.store.WithTx(ctx, func(tx *gorm.DB) error {
		var row storage.ImageTaskRow
		findErr := tx.Where("task_id = ?", id).First(&row).Error
		if errors.Is(findErr, gorm.ErrRecordNotFound) {
			return nil
		}
		if findErr != nil {
			return findErr
		}
		if row.Status != string(ExecStatusPendingVerification) || row.Version != expectedVersion {
			return nil
		}
		nextUpdated := row.UpdatedAtS
		if updatedAt > 0 {
			nextUpdated = updatedAt
		}
		res := tx.Model(&storage.ImageTaskRow{}).
			Where("task_id = ? AND status = ? AND version = ?",
				id, string(ExecStatusPendingVerification), expectedVersion).
			Updates(map[string]any{
				"recovery_json":      storage.JSONText(encoded),
				"recovery_next_at_s": nextAtS,
				"updated_at_s":       nextUpdated,
				"version":            expectedVersion + 1,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return nil
		}
		row.RecoveryJSON = storage.JSONText(encoded)
		row.RecoveryNextAtS = nextAtS
		row.UpdatedAtS = nextUpdated
		row.Version = expectedVersion + 1
		updated = taskRowToExecutionRecord(row)
		changed = true
		return nil
	})
	if txErr != nil {
		return ExecutionRecord{}, false, txErr
	}
	return updated, changed, nil
}

// ReconcileIfDedupSettled 交叉核对 jm_dedup_facts：若该任务在防重账本中已标记真实结算，
// 直接将可见任务推进至 succeeded 并清零 recovery_next_at_s，杜绝重复查上游或重复计费。
func (s *SQLExecutionStore) ReconcileIfDedupSettled(ctx context.Context, taskID string, nowUnix int64) (bool, error) {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return false, errors.New("execution store unavailable: nil SQLStore")
	}
	id := strings.TrimSpace(taskID)
	if id == "" {
		return false, nil
	}
	qCtx, cancel := s.readCtx(ctx)
	defer cancel()

	var row storage.ImageTaskRow
	err := s.store.DB().WithContext(qCtx).Where("task_id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("execution store reconcile lookup failed: %w", err)
	}
	if row.TaskID != id || row.Status == string(ExecStatusSucceeded) {
		return false, nil
	}
	fact, found, fErr := s.findDedupFact(qCtx, id, derefString(row.ScopeHash))
	if fErr != nil {
		return false, fErr
	}
	if !found || (!fact.UsageSettled && fact.Status != string(ExecStatusSucceeded)) {
		return false, nil
	}
	return s.reconcileTaskFromSettledFact(qCtx, row, fact, nowUnix)
}

// Reload 校验关系数据库连接状态（SQL 账本始终直接读写数据库，无陈旧本地文件缓存）。
func (s *SQLExecutionStore) Reload(ctx context.Context) (bool, error) {
	if s == nil || s.store == nil {
		return false, errors.New("execution store unavailable: nil SQLStore")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return false, s.store.Ping(ctx)
}

// InspectAndConvertOnStartup 在服务启动时仅使用状态复合索引扫描活跃未结束任务
// （WHERE status IN ('submitting', 'result_saved')，绝不全表扫描）：
//   - 与 jm_dedup_facts 交叉核验（Q5）：若备份还原回来的 submitting/result_saved 任务在防重账本中已结算，
//     直接推进至 succeeded（usage_recorded=true），绝不重复出站或重复计费；
//   - 其余 submitting 任务转为 pending_verification 并同步 jm_dedup_facts（绝不自动重发）；
//   - 其余未结算 result_saved 任务返回给上层完成幂等去重用量补记。
func (s *SQLExecutionStore) InspectAndConvertOnStartup(ctx context.Context, nowUnix int64) (
	loaded int,
	transitionedToPending int,
	resultSaved []ExecutionRecord,
	degraded bool,
	err error,
) {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return 0, 0, nil, false, errors.New("execution store unavailable: nil SQLStore")
	}
	qCtx, cancel := s.readCtx(ctx)
	defer cancel()

	var activeRows []storage.ImageTaskRow
	if findErr := s.store.DB().WithContext(qCtx).
		Where("status IN (?, ?)", string(ExecStatusSubmitting), string(ExecStatusResultSaved)).
		Order("updated_at_s DESC, created_at_s DESC, task_id ASC").
		Find(&activeRows).Error; findErr != nil {
		return 0, 0, nil, false, fmt.Errorf("execution store startup scan failed: %w", findErr)
	}

	loaded = len(activeRows)
	if loaded == 0 {
		return 0, 0, nil, false, nil
	}

	factByTaskID, factByScopeHash, factErr := s.batchLoadDedupFacts(qCtx, activeRows)
	if factErr != nil {
		return loaded, 0, nil, false, factErr
	}

	for _, row := range activeRows {
		var (
			fact    storage.DedupFactRow
			hasFact bool
		)
		if f, ok := factByTaskID[row.TaskID]; ok {
			fact = f
			hasFact = true
		} else if row.ScopeHash != nil {
			if f, ok := factByScopeHash[*row.ScopeHash]; ok {
				fact = f
				hasFact = true
			}
		}

		// Q5 保护：防重账本已确认实际结算成功 -> 直接推进可见任务至 succeeded，不重复计费、不重发。
		if hasFact && (fact.UsageSettled || fact.Status == string(ExecStatusSucceeded)) {
			reconciled, recErr := s.reconcileTaskFromSettledFact(qCtx, row, fact, nowUnix)
			if recErr != nil {
				return loaded, transitionedToPending, resultSaved, false, recErr
			}
			if reconciled {
				continue
			}
		}

		switch ExecutionStatus(row.Status) {
		case ExecStatusSubmitting:
			reason := "service restarted while upstream submission was in progress; manual verification required"
			upstreamID := row.UpstreamID
			if hasFact && fact.Status == string(ExecStatusPendingVerification) {
				if strings.TrimSpace(string(fact.ErrorMessage)) != "" {
					reason = string(fact.ErrorMessage)
				}
				if strings.TrimSpace(fact.UpstreamID) != "" {
					upstreamID = fact.UpstreamID
				}
			}
			var startupMeta *RecoveryMetadata
			if existingMeta, has, _ := DecodeRecoveryMetadata(string(row.RecoveryJSON)); has && existingMeta != nil && existingMeta.CanAutoPollUpstream() {
				startupMeta = &RecoveryMetadata{
					ReasonCode: "startup_submitting_interrupted",
				}
			}
			_, changed, trErr := s.TransitionToPendingWithRecovery(
				qCtx,
				row.TaskID,
				upstreamID,
				reason,
				row.OutboundCount,
				row.ElapsedMs,
				nowUnix,
				startupMeta,
				nowUnix,
			)
			if trErr != nil {
				return loaded, transitionedToPending, resultSaved, false, trErr
			}
			if changed {
				transitionedToPending++
			}

		case ExecStatusResultSaved:
			resultSaved = append(resultSaved, taskRowToExecutionRecord(row))
		}
	}

	sortExecutionRecordsDesc(resultSaved)
	return loaded, transitionedToPending, resultSaved, false, nil
}

func (s *SQLExecutionStore) batchLoadDedupFacts(
	ctx context.Context,
	rows []storage.ImageTaskRow,
) (byTaskID map[string]storage.DedupFactRow, byScopeHash map[string]storage.DedupFactRow, err error) {
	byTaskID = make(map[string]storage.DedupFactRow, len(rows))
	byScopeHash = make(map[string]storage.DedupFactRow, len(rows))

	taskIDs := make([]string, 0, len(rows))
	scopeHashes := make([]string, 0, len(rows))
	seenTID := make(map[string]struct{}, len(rows))
	seenSH := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		if r.TaskID != "" {
			if _, ok := seenTID[r.TaskID]; !ok {
				seenTID[r.TaskID] = struct{}{}
				taskIDs = append(taskIDs, r.TaskID)
			}
		}
		if r.ScopeHash != nil && *r.ScopeHash != "" {
			if _, ok := seenSH[*r.ScopeHash]; !ok {
				seenSH[*r.ScopeHash] = struct{}{}
				scopeHashes = append(scopeHashes, *r.ScopeHash)
			}
		}
	}

	const chunkSize = 200
	db := s.store.DB().WithContext(ctx)
	for start := 0; start < len(taskIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(taskIDs) {
			end = len(taskIDs)
		}
		var batch []storage.DedupFactRow
		if qErr := db.Where("task_id IN ?", taskIDs[start:end]).Find(&batch).Error; qErr != nil {
			return nil, nil, fmt.Errorf("execution store batch dedup lookup by task_id failed: %w", qErr)
		}
		for _, f := range batch {
			byTaskID[f.TaskID] = f
			if f.ScopeHash != nil && *f.ScopeHash != "" {
				byScopeHash[*f.ScopeHash] = f
			}
		}
	}
	for start := 0; start < len(scopeHashes); start += chunkSize {
		end := start + chunkSize
		if end > len(scopeHashes) {
			end = len(scopeHashes)
		}
		var batch []storage.DedupFactRow
		if qErr := db.Where("scope_hash IN ?", scopeHashes[start:end]).Find(&batch).Error; qErr != nil {
			return nil, nil, fmt.Errorf("execution store batch dedup lookup by scope_hash failed: %w", qErr)
		}
		for _, f := range batch {
			if _, exists := byTaskID[f.TaskID]; !exists {
				byTaskID[f.TaskID] = f
			}
			if f.ScopeHash != nil && *f.ScopeHash != "" {
				byScopeHash[*f.ScopeHash] = f
			}
		}
	}
	return byTaskID, byScopeHash, nil
}

func (s *SQLExecutionStore) reconcileTaskFromSettledFact(
	ctx context.Context,
	row storage.ImageTaskRow,
	fact storage.DedupFactRow,
	nowUnix int64,
) (bool, error) {
	// 当按 scope_hash 跨 task_id 命中防重事实时，必须严格校验双方非空请求指纹完全一致，
	// 防止指纹缺失或不同请求碰撞时把另一任务的 SavedImagesJSON 错误拷贝至当前任务。
	if strings.TrimSpace(fact.TaskID) != strings.TrimSpace(row.TaskID) {
		factFP := strings.TrimSpace(fact.Fingerprint)
		rowFP := strings.TrimSpace(row.Fingerprint)
		if factFP == "" || rowFP == "" || factFP != rowFP {
			return false, nil
		}
	}

	nextUpdated := row.UpdatedAtS
	if nowUnix > 0 {
		nextUpdated = nowUnix
	}
	updates := map[string]any{
		"status":             string(ExecStatusSucceeded),
		"usage_recorded":     true,
		"error_http_status":  0,
		"error_code":         "",
		"error_type":         "",
		"error_message":      storage.JSONText(""),
		"retry_after_secs":   0,
		"recovery_next_at_s": int64(0),
		"updated_at_s":       nextUpdated,
		"version":            row.Version + 1,
	}
	if len(decodeSavedImagesJSON(row.SavedImagesJSON)) == 0 {
		factImgs := decodeSavedImagesJSON(fact.SavedImagesJSON)
		if len(factImgs) > 0 {
			updates["saved_images_json"] = fact.SavedImagesJSON
			updates["succeeded_count"] = len(factImgs)
		}
	}
	if strings.TrimSpace(row.UpstreamID) == "" && strings.TrimSpace(fact.UpstreamID) != "" {
		updates["upstream_id"] = strings.TrimSpace(fact.UpstreamID)
	}
	if row.OutboundCount <= 0 && fact.OutboundCount > 0 {
		updates["outbound_count"] = fact.OutboundCount
	}
	var changed bool
	txErr := s.store.WithTx(ctx, func(tx *gorm.DB) error {
		res := tx.Model(&storage.ImageTaskRow{}).
			Where("task_id = ? AND status = ? AND version = ?", row.TaskID, row.Status, row.Version).
			Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		changed = res.RowsAffected == 1
		return nil
	})
	if txErr != nil {
		return false, txErr
	}
	return changed, nil
}

// upsertDedupFactTx 在当前写事务中原子写入或升级 jm_dedup_facts 记录：
//   - 当 settle=false 时，永不降级已经标记 usage_settled=true 或 status=succeeded 的既有事实；
//   - 当 settle=true 时，强制推进至 status=succeeded 且 usage_settled=true。
func upsertDedupFactTx(tx *gorm.DB, fact storage.DedupFactRow, settle bool) error {
	var existing storage.DedupFactRow
	err := tx.Where("task_id = ?", fact.TaskID).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return tx.Create(&fact).Error
	}
	if err != nil {
		return err
	}

	alreadySettled := existing.UsageSettled || existing.Status == string(ExecStatusSucceeded)
	updates := map[string]any{
		"updated_at_s": fact.UpdatedAtS,
	}
	if existing.ScopeHash == nil && fact.ScopeHash != nil {
		updates["scope_hash"] = fact.ScopeHash
	}
	if strings.TrimSpace(existing.SettleKey) == "" && strings.TrimSpace(fact.SettleKey) != "" {
		updates["settle_key"] = fact.SettleKey
	}
	if strings.TrimSpace(fact.UpstreamID) != "" {
		updates["upstream_id"] = fact.UpstreamID
	}
	if fact.OutboundCount > existing.OutboundCount {
		updates["outbound_count"] = fact.OutboundCount
	}
	if len(decodeSavedImagesJSON(fact.SavedImagesJSON)) > 0 && len(decodeSavedImagesJSON(existing.SavedImagesJSON)) == 0 {
		updates["saved_images_json"] = fact.SavedImagesJSON
	}

	if settle {
		updates["status"] = string(ExecStatusSucceeded)
		updates["usage_settled"] = true
		updates["error_code"] = ""
		updates["error_message"] = storage.JSONText("")
		if len(decodeSavedImagesJSON(fact.SavedImagesJSON)) > 0 {
			updates["saved_images_json"] = fact.SavedImagesJSON
		}
	} else if !alreadySettled {
		updates["status"] = fact.Status
		updates["error_code"] = fact.ErrorCode
		updates["error_message"] = fact.ErrorMessage
		if len(decodeSavedImagesJSON(fact.SavedImagesJSON)) > 0 {
			updates["saved_images_json"] = fact.SavedImagesJSON
		}
	}

	return tx.Model(&storage.DedupFactRow{}).
		Where("task_id = ?", fact.TaskID).
		Updates(updates).Error
}

func executionRecordToTaskRow(rec ExecutionRecord) storage.ImageTaskRow {
	cleaned := sanitizeExecutionRecord(rec)
	savedJSON, _ := encodeSavedImagesJSON(cleaned.SavedImages)
	var recoveryJSON storage.JSONText
	if cleaned.Recovery != nil {
		if encoded, err := EncodeRecoveryMetadata(cleaned.Recovery); err == nil {
			recoveryJSON = storage.JSONText(encoded)
		}
	}
	ver := cleaned.Version
	if ver == 0 {
		ver = 1
	}
	return storage.ImageTaskRow{
		TaskID:          cleaned.TaskID,
		ScopeHash:       scopeHashPtr(cleaned.CallerKind, cleaned.CallerID, cleaned.IdempotencyKey),
		ScopeKey:        cleaned.ScopeKey,
		CallerKind:      string(cleaned.CallerKind),
		CallerID:        cleaned.CallerID,
		CallerName:      cleaned.CallerName,
		IdempotencyKey:  cleaned.IdempotencyKey,
		Fingerprint:     cleaned.Fingerprint,
		RequestID:       cleaned.RequestID,
		TraceID:         cleaned.TraceID,
		Operation:       string(cleaned.Operation),
		ChannelID:       cleaned.ChannelID,
		LineID:          cleaned.LineID,
		Model:           cleaned.Model,
		ResponseFormat:  cleaned.ResponseFormat,
		AccountID:       cleaned.AccountID,
		ProxySource:     cleaned.ProxySource,
		UpstreamID:      cleaned.UpstreamID,
		RequestedCount:  cleaned.RequestedCount,
		OutboundCount:   cleaned.OutboundCount,
		SucceededCount:  cleaned.SucceededCount,
		Status:          string(cleaned.Status),
		SavedImagesJSON: savedJSON,
		UsageRecorded:   cleaned.UsageRecorded,
		ErrorHTTPStatus: cleaned.ErrorHTTPStatus,
		ErrorCode:       cleaned.ErrorCode,
		ErrorType:       cleaned.ErrorType,
		ErrorMessage:    storage.JSONText(cleaned.ErrorMessage),
		RetryAfterSecs:  cleaned.RetryAfterSecs,
		ElapsedMs:       cleaned.ElapsedMS,
		RecoveryJSON:    recoveryJSON,
		RecoveryNextAtS: cleaned.RecoveryNextAtS,
		Version:         ver,
		CreatedAtS:      cleaned.CreatedAt,
		UpdatedAtS:      cleaned.UpdatedAt,
	}
}

func executionRecordToDedupFactRow(rec ExecutionRecord) storage.DedupFactRow {
	cleaned := sanitizeExecutionRecord(rec)
	savedJSON, _ := encodeSavedImagesJSON(cleaned.SavedImages)
	return storage.DedupFactRow{
		TaskID:          cleaned.TaskID,
		ScopeHash:       scopeHashPtr(cleaned.CallerKind, cleaned.CallerID, cleaned.IdempotencyKey),
		SettleKey:       settleKeyForTask(cleaned.TaskID),
		CallerKind:      string(cleaned.CallerKind),
		CallerID:        cleaned.CallerID,
		IdempotencyKey:  cleaned.IdempotencyKey,
		Fingerprint:     cleaned.Fingerprint,
		ChannelID:       cleaned.ChannelID,
		Model:           cleaned.Model,
		Operation:       string(cleaned.Operation),
		Status:          string(cleaned.Status),
		UpstreamID:      cleaned.UpstreamID,
		OutboundCount:   cleaned.OutboundCount,
		UsageSettled:    cleaned.UsageRecorded || cleaned.Status == ExecStatusSucceeded,
		SavedImagesJSON: savedJSON,
		ErrorCode:       cleaned.ErrorCode,
		ErrorMessage:    storage.JSONText(cleaned.ErrorMessage),
		CreatedAtS:      cleaned.CreatedAt,
		UpdatedAtS:      cleaned.UpdatedAt,
	}
}

func taskRowToExecutionRecord(row storage.ImageTaskRow) ExecutionRecord {
	saved := decodeSavedImagesJSON(row.SavedImagesJSON)
	recMeta, hasMeta, _ := DecodeRecoveryMetadata(string(row.RecoveryJSON))
	var recoveryPtr *RecoveryMetadata
	if hasMeta {
		recoveryPtr = recMeta
	}
	return ExecutionRecord{
		TaskID:          row.TaskID,
		ScopeKey:        row.ScopeKey,
		CallerKind:      CallerKind(row.CallerKind),
		CallerID:        row.CallerID,
		CallerName:      row.CallerName,
		IdempotencyKey:  row.IdempotencyKey,
		Fingerprint:     row.Fingerprint,
		RequestID:       row.RequestID,
		TraceID:         row.TraceID,
		Operation:       Operation(row.Operation),
		ChannelID:       row.ChannelID,
		LineID:          row.LineID,
		Model:           row.Model,
		ResponseFormat:  row.ResponseFormat,
		AccountID:       row.AccountID,
		ProxySource:     row.ProxySource,
		UpstreamID:      row.UpstreamID,
		RequestedCount:  row.RequestedCount,
		OutboundCount:   row.OutboundCount,
		SucceededCount:  row.SucceededCount,
		Status:          ExecutionStatus(row.Status),
		SavedImages:     saved,
		UsageRecorded:   row.UsageRecorded,
		ErrorHTTPStatus: row.ErrorHTTPStatus,
		ErrorCode:       row.ErrorCode,
		ErrorType:       row.ErrorType,
		ErrorMessage:    string(row.ErrorMessage),
		RetryAfterSecs:  row.RetryAfterSecs,
		CreatedAt:       row.CreatedAtS,
		UpdatedAt:       row.UpdatedAtS,
		ElapsedMS:       row.ElapsedMs,
		Version:         row.Version,
		Recovery:        recoveryPtr,
		RecoveryNextAtS: row.RecoveryNextAtS,
	}
}

func dedupFactToExecutionRecord(fact storage.DedupFactRow) ExecutionRecord {
	saved := decodeSavedImagesJSON(fact.SavedImagesJSON)
	status := ExecStatusPendingVerification
	usageRecorded := false
	errCode := firstNonEmpty(fact.ErrorCode, ErrCodeVerificationPending)
	errMsg := firstNonEmpty(string(fact.ErrorMessage), "previous submission exists in dedup ledger; manual verification required")
	errHTTP := 502
	errType := ErrTypeServer

	if fact.UsageSettled || fact.Status == string(ExecStatusSucceeded) {
		status = ExecStatusSucceeded
		usageRecorded = true
		errCode = ""
		errMsg = ""
		errHTTP = 0
		errType = ""
	} else if fact.Status == string(ExecStatusResultSaved) {
		// 可见历史已回退但结算尚未确认：绝不重新触发可见用量累加，也绝不重发上游。
		status = ExecStatusPendingVerification
		errCode = ErrCodeVerificationPending
		errMsg = "task result was saved prior to history restore; manual verification required"
	}

	return ExecutionRecord{
		TaskID:          fact.TaskID,
		ScopeKey:        PublicScopeKey(CallerKind(fact.CallerKind), fact.CallerID, fact.IdempotencyKey),
		CallerKind:      CallerKind(fact.CallerKind),
		CallerID:        fact.CallerID,
		IdempotencyKey:  fact.IdempotencyKey,
		Fingerprint:     fact.Fingerprint,
		Operation:       Operation(fact.Operation),
		ChannelID:       fact.ChannelID,
		Model:           fact.Model,
		UpstreamID:      fact.UpstreamID,
		OutboundCount:   fact.OutboundCount,
		SucceededCount:  len(saved),
		Status:          status,
		SavedImages:     saved,
		UsageRecorded:   usageRecorded,
		ErrorHTTPStatus: errHTTP,
		ErrorCode:       errCode,
		ErrorType:       errType,
		ErrorMessage:    errMsg,
		CreatedAt:       fact.CreatedAtS,
		UpdatedAt:       fact.UpdatedAtS,
		FromDedupFact:   true,
		DedupSeqID:      fact.SeqID,
		DedupFactDigest: dedupFactDigestOfRow(fact),
	}
}

func encodeSavedImagesJSON(saved []SavedImageRef) (storage.JSONText, error) {
	if len(saved) == 0 {
		return storage.JSONText("[]"), nil
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return "", fmt.Errorf("execution store encode saved_images: %w", err)
	}
	return storage.JSONText(raw), nil
}

func decodeSavedImagesJSON(raw storage.JSONText) []SavedImageRef {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return nil
	}
	var out []SavedImageRef
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil
	}
	return out
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "unique constraint failed") ||
		strings.Contains(lower, "duplicate entry") ||
		strings.Contains(lower, "error 1062") ||
		strings.Contains(lower, "duplicate key value violates unique constraint") ||
		strings.Contains(lower, "sqlstate 23505")
}

var _ ExecutionLedger = (*SQLExecutionStore)(nil)

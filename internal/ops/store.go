package ops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/jiujiu532/jovemage/internal/storage"
)

// FaultHooks 允许离线单元测试确定性注入同步审计写失败或两阶段收尾失败（生产环境恒为零值）。
type FaultHooks struct {
	BeforeRecordSync   func(req SyncOperationInput) error
	BeforeBeginSync    func(req SyncOperationInput) error
	BeforeFinalizeSync func(opID string, fin FinalizeSyncInput) error
}

const (
	// batchBulkTxTimeout 为万级批量冻结、取消与中断收敛提供充裕的有界事务上限（仅在调用方未设置 deadline 时启用），
	// 避免受 SQLStore 默认 10s 短查询超时限制在慢盘或 -race 环境下误回滚。
	batchBulkTxTimeout = 60 * time.Second
)

// Store 基于统一 SQLStore（SQLite / MySQL / PostgreSQL）持久化实例本地管理操作头、
// 冻结目标逐项结果槽与有界阶段事件（Schema v6 旁表，不进入逻辑备份归档）。
type Store struct {
	sql     *storage.SQLStore
	nowMu   sync.RWMutex
	now     func() time.Time
	opMu    [64]sync.Mutex
	faultMu sync.RWMutex
	faults  FaultHooks
}

// NewStore 创建绑定到指定 SQLStore 的管理操作持久化仓库。
func NewStore(store *storage.SQLStore) *Store {
	return &Store{
		sql: store,
		now: func() time.Time { return time.Now().UTC() },
	}
}

// SetFaultHooks 注入测试期审计故障钩子（传零值清空）。
func (s *Store) SetFaultHooks(hooks FaultHooks) {
	if s == nil {
		return
	}
	s.faultMu.Lock()
	s.faults = hooks
	s.faultMu.Unlock()
}

func (s *Store) checkRecordSyncFault(req SyncOperationInput) error {
	if s == nil {
		return nil
	}
	s.faultMu.RLock()
	fn := s.faults.BeforeRecordSync
	s.faultMu.RUnlock()
	if fn != nil {
		return fn(req)
	}
	return nil
}

func (s *Store) checkBeginSyncFault(req SyncOperationInput) error {
	if s == nil {
		return nil
	}
	s.faultMu.RLock()
	fn := s.faults.BeforeBeginSync
	s.faultMu.RUnlock()
	if fn != nil {
		return fn(req)
	}
	return nil
}

func (s *Store) checkFinalizeSyncFault(opID string, fin FinalizeSyncInput) error {
	if s == nil {
		return nil
	}
	s.faultMu.RLock()
	fn := s.faults.BeforeFinalizeSync
	s.faultMu.RUnlock()
	if fn != nil {
		return fn(opID, fin)
	}
	return nil
}

// CurrentGeneration 读取当前实例控制台持久化代次（jm_restore_state.console_generation）。
func (s *Store) CurrentGeneration(ctx context.Context) (uint64, error) {
	if err := s.ensureReady(); err != nil {
		return 0, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.sql.CurrentConsoleGeneration(ctx)
}

func readConsoleGenerationTx(tx *gorm.DB) (uint64, error) {
	if tx == nil {
		return 0, ErrStoreUnavailable
	}
	var row storage.RestoreStateRow
	err := tx.Select("console_generation").Where("id = ?", 1).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	if row.ConsoleGeneration == 0 {
		return 1, nil
	}
	return row.ConsoleGeneration, nil
}

// SetNow 允许测试注入确定性时钟（并发安全）。
func (s *Store) SetNow(fn func() time.Time) {
	if s == nil {
		return
	}
	s.nowMu.Lock()
	if fn == nil {
		s.now = func() time.Time { return time.Now().UTC() }
	} else {
		s.now = fn
	}
	s.nowMu.Unlock()
}

func (s *Store) nowMs() int64 {
	if s == nil {
		return time.Now().UTC().UnixMilli()
	}
	s.nowMu.RLock()
	fn := s.now
	s.nowMu.RUnlock()
	if fn == nil {
		return time.Now().UTC().UnixMilli()
	}
	return fn().UTC().UnixMilli()
}

func withBatchBulkTxTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, batchBulkTxTimeout)
}

func (s *Store) lockOp(opID string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(opID))
	mu := &s.opMu[h.Sum32()%uint32(len(s.opMu))]
	mu.Lock()
	return mu.Unlock
}

func (s *Store) lockRowForUpdate(tx *gorm.DB) *gorm.DB {
	if s != nil && s.sql != nil && s.sql.BackendName() != storage.BackendSQLite {
		return tx.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return tx
}

func (s *Store) ensureReady() error {
	if s == nil || s.sql == nil || s.sql.DB() == nil {
		return ErrStoreUnavailable
	}
	return nil
}

// ComputeSyncIdempotencyHash 计算跨三库一致的 64 位 SHA-256 幂等键哈希，
// 供同事务业务域在写前执行持久化查重，与 jm_admin_operations.idempotency_key_hash 保持单一事实源。
func ComputeSyncIdempotencyHash(instanceGen uint64, actorID, module, idempotencyKey string) *string {
	return computeIdempotencyKeyHash(instanceGen, actorID, module, idempotencyKey)
}

// computeIdempotencyKeyHash 计算跨三库一致的 64 位 SHA-256 幂等键哈希：
// 纳入实例恢复代次 instanceGen（恢复切换后不跨代次冲突）且不包含 action（由 RequestFingerprint 区分），
// 确保同一幂等键被改换动作复用时稳定触发 409 idempotency_conflict。
func computeIdempotencyKeyHash(instanceGen uint64, actorID, module, idempotencyKey string) *string {
	key := strings.TrimSpace(idempotencyKey)
	if key == "" {
		return nil
	}
	if instanceGen == 0 {
		instanceGen = 1
	}
	raw := fmt.Sprintf("%d|%s|%s|%s", instanceGen, strings.TrimSpace(actorID), strings.ToLower(strings.TrimSpace(module)), key)
	h := storage.HashKeySHA256(raw)
	return &h
}

func generateOperationID() string {
	var buf [12]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("op_%d", time.Now().UTC().UnixNano())
	}
	return "op_" + hex.EncodeToString(buf[:])
}

// LookupIdempotency 只读核查指定幂等键是否已受理：
//   - 未找到：返回 zero, false, nil；
//   - 找到且指纹一致：返回原 OperationHeader, true, nil；
//   - 找到但指纹不一致：返回 zero, false, ErrIdempotencyConflict。
func (s *Store) LookupIdempotency(ctx context.Context, actorID, module, action, idempotencyKey, expectedFingerprint string) (OperationHeader, bool, error) {
	if err := s.ensureReady(); err != nil {
		return OperationHeader{}, false, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(idempotencyKey) == "" {
		return OperationHeader{}, false, nil
	}
	gen, err := s.sql.CurrentConsoleGeneration(ctx)
	if err != nil {
		return OperationHeader{}, false, err
	}
	idemHash := computeIdempotencyKeyHash(gen, actorID, module, idempotencyKey)
	if idemHash == nil {
		return OperationHeader{}, false, nil
	}
	var existing storage.AdminOperationRow
	err = s.sql.DB().WithContext(ctx).Where("idempotency_key_hash = ?", *idemHash).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return OperationHeader{}, false, nil
	}
	if err != nil {
		return OperationHeader{}, false, fmt.Errorf("ops lookup idempotency: %w", err)
	}
	wantAction := strings.ToLower(strings.TrimSpace(action))
	if wantAction != "" && existing.Action != wantAction {
		return OperationHeader{}, false, ErrIdempotencyConflict
	}
	fp := normalizeFingerprint(expectedFingerprint)
	if fp != "" && existing.RequestFingerprint != "" && existing.RequestFingerprint != fp {
		return OperationHeader{}, false, ErrIdempotencyConflict
	}
	return rowToHeader(existing), true, nil
}

// RecordSyncOperation 原子写入一条同步管理操作或安全事件头（及可选单条事件），严格执行脱敏与代次标记。
func (s *Store) RecordSyncOperation(ctx context.Context, req SyncOperationInput) (OperationHeader, error) {
	if err := s.ensureReady(); err != nil {
		return OperationHeader{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OperationHeader{}, err
	}
	if err := s.checkRecordSyncFault(req); err != nil {
		return OperationHeader{}, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	gen, err := s.sql.CurrentConsoleGeneration(ctx)
	if err != nil {
		return OperationHeader{}, err
	}
	var out OperationHeader
	txErr := s.sql.WithTx(ctx, func(tx *gorm.DB) error {
		var recErr error
		out, recErr = s.RecordSyncOperationTx(tx, gen, req)
		return recErr
	})
	if txErr != nil {
		// 并发相同幂等键竞争触发唯一冲突时，脱离失败事务重查以兼容 PostgreSQL 25P02。
		if isUniqueConstraintErr(txErr) && strings.TrimSpace(req.IdempotencyKey) != "" {
			fp := normalizeSyncFingerprint(req)
			existing, found, lookupErr := s.LookupIdempotency(ctx, req.ActorID, req.Module, req.Action, req.IdempotencyKey, fp)
			if lookupErr != nil {
				return OperationHeader{}, lookupErr
			}
			if found {
				return existing, nil
			}
		}
		return OperationHeader{}, txErr
	}
	return out, nil
}

// BeginSyncOperation 开启一条两阶段同步管理操作记录：
// 在副作用执行前先落库 status="running"、finished_at_ms=0 的操作意图头与可选初始事件；
// 若审计存储不可用则立即失败阻断高影响写入，若发生崩溃或维护中断则由 MarkInterruptedOperations 标为 uncertain。
func (s *Store) BeginSyncOperation(ctx context.Context, req SyncOperationInput) (OperationHeader, error) {
	if err := s.ensureReady(); err != nil {
		return OperationHeader{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OperationHeader{}, err
	}
	if err := s.checkBeginSyncFault(req); err != nil {
		return OperationHeader{}, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	if err := s.checkRecordSyncFault(req); err != nil {
		return OperationHeader{}, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}

	beginReq := req
	if strings.TrimSpace(beginReq.Kind) == "" {
		beginReq.Kind = OpKindSync
	}
	beginReq.Status = OpStatusRunning
	beginReq.FinishedAtMs = 0
	if strings.TrimSpace(beginReq.EventType) == "" {
		beginReq.EventType = "started"
		if strings.TrimSpace(beginReq.EventLevel) == "" {
			beginReq.EventLevel = "info"
		}
		if strings.TrimSpace(beginReq.EventMessage) == "" {
			beginReq.EventMessage = beginReq.Summary
		}
	}

	gen, err := s.sql.CurrentConsoleGeneration(ctx)
	if err != nil {
		return OperationHeader{}, err
	}
	var out OperationHeader
	txErr := s.sql.WithTx(ctx, func(tx *gorm.DB) error {
		var recErr error
		out, recErr = s.RecordSyncOperationTx(tx, gen, beginReq)
		return recErr
	})
	if txErr != nil {
		if isUniqueConstraintErr(txErr) && strings.TrimSpace(beginReq.IdempotencyKey) != "" {
			fp := normalizeSyncFingerprint(beginReq)
			existing, found, lookupErr := s.LookupIdempotency(ctx, beginReq.ActorID, beginReq.Module, beginReq.Action, beginReq.IdempotencyKey, fp)
			if lookupErr != nil {
				return OperationHeader{}, lookupErr
			}
			if found {
				return existing, nil
			}
		}
		return OperationHeader{}, txErr
	}
	return out, nil
}

// FinalizeSyncOperation 以条件更新（CAS）将两阶段同步操作从非终态推进至终态
// （succeeded / partial / failed / rejected / uncertain），原子更新脱敏差异、范围、目标快照、
// 原因码、摘要、结束时间与单调 revision，并追加有界收尾事件；已达终态的记录保持幂等不倒退。
func (s *Store) FinalizeSyncOperation(ctx context.Context, opID string, fin FinalizeSyncInput) (OperationHeader, error) {
	if err := s.ensureReady(); err != nil {
		return OperationHeader{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OperationHeader{}, err
	}
	id := strings.TrimSpace(opID)
	if id == "" {
		return OperationHeader{}, ErrOperationNotFound
	}
	finalStatus := strings.ToLower(strings.TrimSpace(fin.Status))
	switch finalStatus {
	case OpStatusSucceeded, OpStatusPartial, OpStatusFailed, OpStatusRejected, OpStatusUncertain:
	default:
		return OperationHeader{}, fmt.Errorf("%w: invalid finalize sync status %q", ErrInvalidInput, fin.Status)
	}
	if err := s.checkFinalizeSyncFault(id, fin); err != nil {
		return OperationHeader{}, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}

	unlock := s.lockOp(id)
	defer unlock()

	nowMs := s.nowMs()
	finishedMs := fin.FinishedAtMs
	if finishedMs <= 0 {
		finishedMs = nowMs
	}
	var outHeader OperationHeader

	txErr := s.sql.WithTx(ctx, func(tx *gorm.DB) error {
		var header storage.AdminOperationRow
		if err := s.lockRowForUpdate(tx).Where("operation_id = ?", id).First(&header).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrOperationNotFound
			}
			return err
		}
		if IsTerminalOpStatus(header.Status) {
			outHeader = rowToHeader(header)
			return nil
		}

		updates := map[string]any{
			"status":         finalStatus,
			"can_cancel":     false,
			"reason_code":    truncateUTF8Runes(strings.TrimSpace(fin.ReasonCode), 64),
			"revision":       header.Revision + 1,
			"updated_at_ms":  nowMs,
			"finished_at_ms": finishedMs,
		}
		header.Status = finalStatus
		header.CanCancel = false
		header.ReasonCode = truncateUTF8Runes(strings.TrimSpace(fin.ReasonCode), 64)
		header.Revision++
		header.UpdatedAtMs = nowMs
		header.FinishedAtMs = finishedMs
		if header.StartedAtMs == 0 {
			header.StartedAtMs = nowMs
			updates["started_at_ms"] = nowMs
		}

		if v := strings.TrimSpace(fin.TargetType); v != "" {
			v = truncateUTF8Runes(v, 32)
			header.TargetType = v
			updates["target_type"] = v
		}
		if v := strings.TrimSpace(fin.TargetID); v != "" {
			v = truncateUTF8Runes(SanitizeText(v, 128), 128)
			header.TargetID = v
			updates["target_id"] = v
		}
		if v := strings.TrimSpace(fin.TargetLabel); v != "" {
			v = truncateUTF8Runes(SanitizeText(v, 255), 255)
			header.TargetLabel = v
			updates["target_label"] = v
		}
		if v := strings.ToLower(strings.TrimSpace(fin.ScopeKind)); v != "" {
			v = truncateUTF8Runes(v, 16)
			header.ScopeKind = v
			updates["scope_kind"] = v
		}
		if v := strings.TrimSpace(fin.ScopeDigest); v != "" {
			v = truncateUTF8Runes(v, 64)
			header.ScopeDigest = v
			updates["scope_digest"] = v
		}
		if fin.Scope != nil {
			scopeJSON := storage.JSONText(marshalSanitizedMap(fin.Scope))
			header.ScopeJSON = scopeJSON
			updates["scope_json"] = scopeJSON
		}
		if fin.Diff != nil {
			diffJSON := storage.JSONText(marshalSanitizedDiff(fin.Diff))
			header.DiffJSON = diffJSON
			updates["diff_json"] = diffJSON
		}
		if v := strings.TrimSpace(fin.Summary); v != "" {
			v = truncateUTF8Runes(SanitizeText(v, 512), 512)
			header.Summary = v
			updates["summary"] = v
		}
		if fin.ReleaseIdempotencyKey || finalStatus == OpStatusRejected {
			header.IdempotencyKeyHash = nil
			updates["idempotency_key_hash"] = nil
		}

		res := tx.Model(&storage.AdminOperationRow{}).
			Where("operation_id = ? AND status IN ?", id, []string{OpStatusQueued, OpStatusRunning, OpStatusCancelRequested}).
			Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			var reread storage.AdminOperationRow
			if err := tx.Where("operation_id = ?", id).First(&reread).Error; err != nil {
				return err
			}
			outHeader = rowToHeader(reread)
			return nil
		}

		evType := strings.TrimSpace(fin.EventType)
		if evType == "" {
			switch finalStatus {
			case OpStatusSucceeded, OpStatusPartial:
				evType = "completed"
			case OpStatusRejected:
				evType = "rejected"
			case OpStatusUncertain:
				evType = "uncertain"
			default:
				evType = "failed"
			}
		}
		evLevel := strings.ToLower(strings.TrimSpace(fin.EventLevel))
		if evLevel == "" {
			switch finalStatus {
			case OpStatusSucceeded:
				evLevel = "info"
			case OpStatusPartial, OpStatusRejected, OpStatusUncertain:
				evLevel = "warn"
			default:
				evLevel = "error"
			}
		}
		evMsg := strings.TrimSpace(fin.EventMessage)
		if evMsg == "" {
			evMsg = header.Summary
		}
		if evMsg == "" {
			evMsg = fmt.Sprintf("finished with status %s", finalStatus)
		}
		evMeta := map[string]any{
			"status": finalStatus,
		}
		if header.ReasonCode != "" {
			evMeta["reason_code"] = header.ReasonCode
		}
		for k, v := range fin.EventMeta {
			evMeta[k] = v
		}
		if err := appendBoundedEventTx(tx, id, evLevel, evType, evMsg, evMeta, nowMs); err != nil {
			return err
		}

		outHeader = rowToHeader(header)
		return nil
	})
	if txErr != nil {
		return OperationHeader{}, txErr
	}
	return outHeader, nil
}

// RecordSyncOperationTx 在调用方已有数据库事务内原子写入一条同步管理操作或安全事件头（供 C03 同事务审计复用）。
func (s *Store) RecordSyncOperationTx(tx *gorm.DB, gen uint64, req SyncOperationInput) (OperationHeader, error) {
	if tx == nil {
		return OperationHeader{}, ErrStoreUnavailable
	}
	module := strings.ToLower(strings.TrimSpace(req.Module))
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if module == "" || action == "" {
		return OperationHeader{}, fmt.Errorf("%w: module and action are required", ErrInvalidInput)
	}
	if gen == 0 {
		gen = 1
	}

	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = OpKindSync
	}
	if kind != OpKindSync && kind != OpKindSecurityEvent {
		return OperationHeader{}, fmt.Errorf("%w: invalid sync operation kind %q", ErrInvalidInput, kind)
	}

	status := strings.ToLower(strings.TrimSpace(req.Status))
	if status == "" {
		status = OpStatusSucceeded
	}

	actorType := strings.ToLower(strings.TrimSpace(req.ActorType))
	if actorType == "" {
		actorType = "admin"
	}
	scopeKind := strings.ToLower(strings.TrimSpace(req.ScopeKind))
	if scopeKind == "" {
		scopeKind = ScopeKindSingle
	}

	nowMs := req.CreatedAtMs
	if nowMs <= 0 {
		nowMs = s.nowMs()
	}
	finishedMs := req.FinishedAtMs
	if finishedMs <= 0 && IsTerminalOpStatus(status) {
		finishedMs = nowMs
	}

	idemHash := computeIdempotencyKeyHash(gen, req.ActorID, module, req.IdempotencyKey)
	fp := normalizeSyncFingerprint(req)
	if idemHash != nil {
		var existing storage.AdminOperationRow
		err := tx.Where("idempotency_key_hash = ?", *idemHash).First(&existing).Error
		if err == nil {
			if existing.Action != action || existing.RequestFingerprint != fp {
				return OperationHeader{}, ErrIdempotencyConflict
			}
			return rowToHeader(existing), nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return OperationHeader{}, fmt.Errorf("ops check sync idempotency: %w", err)
		}
	}

	opID := strings.TrimSpace(req.OperationID)
	if opID == "" {
		opID = generateOperationID()
	}
	opID = truncateUTF8Runes(opID, 64)

	row := storage.AdminOperationRow{
		OperationID:        opID,
		InstanceGeneration: gen,
		Module:             truncateUTF8Runes(module, 32),
		Action:             truncateUTF8Runes(action, 64),
		Kind:               truncateUTF8Runes(kind, 16),
		Status:             truncateUTF8Runes(status, 32),
		ActorType:          truncateUTF8Runes(actorType, 32),
		ActorID:            truncateUTF8Runes(SanitizeText(req.ActorID, 64), 64),
		SourceIP:           truncateUTF8Runes(SanitizeText(req.SourceIP, 64), 64),
		TargetType:         truncateUTF8Runes(strings.TrimSpace(req.TargetType), 32),
		TargetID:           truncateUTF8Runes(SanitizeText(req.TargetID, 128), 128),
		TargetLabel:        truncateUTF8Runes(SanitizeText(req.TargetLabel, 255), 255),
		ScopeKind:          truncateUTF8Runes(scopeKind, 16),
		ScopeDigest:        truncateUTF8Runes(strings.TrimSpace(req.ScopeDigest), 64),
		ScopeJSON:          storage.JSONText(marshalSanitizedMap(req.Scope)),
		IdempotencyKeyHash: idemHash,
		RequestFingerprint: fp,
		Revision:           1,
		CanCancel:          false,
		CancelRequested:    false,
		TotalCount:         0,
		ReasonCode:         truncateUTF8Runes(strings.TrimSpace(req.ReasonCode), 64),
		Summary:            truncateUTF8Runes(SanitizeText(req.Summary, 512), 512),
		DiffJSON:           storage.JSONText(marshalSanitizedDiff(req.Diff)),
		CreatedAtMs:        nowMs,
		StartedAtMs:        nowMs,
		UpdatedAtMs:        nowMs,
		FinishedAtMs:       finishedMs,
	}

	if err := tx.Create(&row).Error; err != nil {
		return OperationHeader{}, fmt.Errorf("ops insert sync operation: %w", err)
	}

	if eventType := strings.TrimSpace(req.EventType); eventType != "" {
		level := strings.ToLower(strings.TrimSpace(req.EventLevel))
		if level == "" {
			level = "info"
		}
		ev := storage.AdminOperationEventRow{
			OperationID: row.OperationID,
			Level:       truncateUTF8Runes(level, 16),
			EventType:   truncateUTF8Runes(eventType, 32),
			Message:     truncateUTF8Runes(SanitizeText(req.EventMessage, 512), 512),
			MetaJSON:    storage.JSONText(marshalSanitizedMap(req.EventMeta)),
			CreatedAtMs: nowMs,
		}
		if err := tx.Create(&ev).Error; err != nil {
			return OperationHeader{}, fmt.Errorf("ops insert sync event: %w", err)
		}
	}

	return rowToHeader(row), nil
}

// CreateBatchOperation 原子冻结并持久化一个异步批量管理操作头、按 500 行分块的目标明细与初始 created 事件。
// 严格执行幂等键查重/载荷冲突拦截、(operation_id, target_id_hash) 去重与分项计数守恒。
func (s *Store) CreateBatchOperation(ctx context.Context, req BatchCreateInput) (OperationHeader, bool, error) {
	if err := s.ensureReady(); err != nil {
		return OperationHeader{}, false, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OperationHeader{}, false, err
	}

	module := strings.ToLower(strings.TrimSpace(req.Module))
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if module == "" || action == "" {
		return OperationHeader{}, false, fmt.Errorf("%w: module and action are required", ErrInvalidInput)
	}
	if len(req.Items) == 0 {
		return OperationHeader{}, false, ErrEmptyScope
	}

	actorType := strings.ToLower(strings.TrimSpace(req.ActorType))
	if actorType == "" {
		actorType = "admin"
	}
	scopeKind := strings.ToLower(strings.TrimSpace(req.ScopeKind))
	if scopeKind == "" {
		scopeKind = ScopeKindIDs
	}

	nowMs := s.nowMs()
	opID := strings.TrimSpace(req.OperationID)
	if opID == "" {
		opID = generateOperationID()
	}
	opID = truncateUTF8Runes(opID, 64)

	// 按 target_id_hash 严格区分大小写去重并保持首次出现顺序，确保每个目标只占一个结果槽。
	seenHashes := make(map[string]struct{}, len(req.Items))
	itemRows := make([]storage.AdminOperationItemRow, 0, len(req.Items))
	var queuedCount, skippedCount int
	for _, rawItem := range req.Items {
		targetID := strings.TrimSpace(rawItem.TargetID)
		if targetID == "" {
			return OperationHeader{}, false, fmt.Errorf("%w: batch item target_id is required", ErrInvalidInput)
		}
		targetHash := storage.HashKeySHA256(targetID)
		if _, dup := seenHashes[targetHash]; dup {
			continue
		}
		seenHashes[targetHash] = struct{}{}

		initStatus := strings.ToLower(strings.TrimSpace(rawItem.InitialStatus))
		if initStatus == "" {
			initStatus = ItemStatusQueued
		}
		var itemFinishedMs int64
		switch initStatus {
		case ItemStatusQueued:
			queuedCount++
		case ItemStatusSkipped:
			skippedCount++
			itemFinishedMs = nowMs
		default:
			return OperationHeader{}, false, fmt.Errorf("%w: invalid initial item status %q", ErrInvalidInput, initStatus)
		}

		itemType := strings.TrimSpace(rawItem.TargetType)
		if itemType == "" {
			itemType = strings.TrimSpace(req.TargetType)
		}
		itemRows = append(itemRows, storage.AdminOperationItemRow{
			OperationID:  opID,
			TargetIndex:  len(itemRows),
			TargetType:   truncateUTF8Runes(itemType, 32),
			TargetID:     truncateUTF8Runes(targetID, 128),
			TargetIDHash: targetHash,
			TargetLabel:  truncateUTF8Runes(SanitizeText(rawItem.TargetLabel, 255), 255),
			Status:       initStatus,
			ReasonCode:   truncateUTF8Runes(strings.TrimSpace(rawItem.ReasonCode), 64),
			ErrorMessage: truncateUTF8Runes(SanitizeText(rawItem.ErrorMessage, 512), 512),
			AttemptCount: 0,
			ResultJSON:   storage.JSONText(marshalSanitizedMap(rawItem.Result)),
			StartedAtMs:  0,
			FinishedAtMs: itemFinishedMs,
			UpdatedAtMs:  nowMs,
		})
	}
	if len(itemRows) == 0 {
		return OperationHeader{}, false, ErrEmptyScope
	}

	totalCount := len(itemRows)
	initStatus := OpStatusQueued
	initReason := ""
	canCancel := req.CanCancel
	var startedMs, finishedMs int64
	// 若全部目标均在冻结阶段即被判定跳过，则无待执行工作：直接落终态 succeeded + reason_code=all_skipped。
	if queuedCount == 0 && skippedCount == totalCount {
		initStatus = OpStatusSucceeded
		initReason = "all_skipped"
		canCancel = false
		startedMs = nowMs
		finishedMs = nowMs
	}

	gen, err := s.sql.CurrentConsoleGeneration(ctx)
	if err != nil {
		return OperationHeader{}, false, err
	}
	idemHash := computeIdempotencyKeyHash(gen, req.ActorID, module, req.IdempotencyKey)
	fp := normalizeBatchFingerprint(req, itemRows)

	headerRow := storage.AdminOperationRow{
		OperationID:        opID,
		InstanceGeneration: gen,
		Module:             truncateUTF8Runes(module, 32),
		Action:             truncateUTF8Runes(action, 64),
		Kind:               OpKindBatchJob,
		Status:             initStatus,
		ActorType:          truncateUTF8Runes(actorType, 32),
		ActorID:            truncateUTF8Runes(SanitizeText(req.ActorID, 64), 64),
		SourceIP:           truncateUTF8Runes(SanitizeText(req.SourceIP, 64), 64),
		TargetType:         truncateUTF8Runes(strings.TrimSpace(req.TargetType), 32),
		TargetID:           truncateUTF8Runes(SanitizeText(req.TargetID, 128), 128),
		TargetLabel:        truncateUTF8Runes(SanitizeText(req.TargetLabel, 255), 255),
		ScopeKind:          truncateUTF8Runes(scopeKind, 16),
		ScopeDigest:        truncateUTF8Runes(strings.TrimSpace(req.ScopeDigest), 64),
		ScopeJSON:          storage.JSONText(marshalSanitizedMap(req.Scope)),
		IdempotencyKeyHash: idemHash,
		RequestFingerprint: fp,
		Revision:           1,
		CanCancel:          canCancel,
		CancelRequested:    false,
		TotalCount:         totalCount,
		QueuedCount:        queuedCount,
		RunningCount:       0,
		SucceededCount:     0,
		SkippedCount:       skippedCount,
		FailedCount:        0,
		CancelledCount:     0,
		UnknownCount:       0,
		ReasonCode:         initReason,
		Summary:            truncateUTF8Runes(SanitizeText(req.Summary, 512), 512),
		DiffJSON:           storage.JSONText(marshalSanitizedDiff(req.Diff)),
		CreatedAtMs:        nowMs,
		StartedAtMs:        startedMs,
		UpdatedAtMs:        nowMs,
		FinishedAtMs:       finishedMs,
	}

	initEventMsg := strings.TrimSpace(req.InitialEventMsg)
	if initEventMsg == "" {
		initEventMsg = fmt.Sprintf("frozen %d targets (%d queued, %d skipped)", totalCount, queuedCount, skippedCount)
	}
	initEventRow := storage.AdminOperationEventRow{
		OperationID: opID,
		Level:       "info",
		EventType:   "created",
		Message:     truncateUTF8Runes(SanitizeText(initEventMsg, 512), 512),
		MetaJSON:    storage.JSONText(marshalSanitizedMap(req.InitialEventMeta)),
		CreatedAtMs: nowMs,
	}

	var (
		outHeader OperationHeader
		replayed  bool
	)
	txCtx := ctx
	if len(itemRows) > BatchInsertChunkSize {
		var cancel context.CancelFunc
		txCtx, cancel = withBatchBulkTxTimeout(ctx)
		defer cancel()
	}
	txErr := s.sql.WithTx(txCtx, func(tx *gorm.DB) error {
		if idemHash != nil {
			var existing storage.AdminOperationRow
			err := tx.Where("idempotency_key_hash = ?", *idemHash).First(&existing).Error
			if err == nil {
				if existing.Action != action || existing.RequestFingerprint != fp {
					return ErrIdempotencyConflict
				}
				outHeader = rowToHeader(existing)
				replayed = true
				return nil
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("ops check batch idempotency: %w", err)
			}
		}

		if err := tx.Create(&headerRow).Error; err != nil {
			return fmt.Errorf("ops insert batch header: %w", err)
		}
		if err := tx.CreateInBatches(itemRows, BatchInsertChunkSize).Error; err != nil {
			return fmt.Errorf("ops insert batch items: %w", err)
		}
		if err := tx.Create(&initEventRow).Error; err != nil {
			return fmt.Errorf("ops insert batch created event: %w", err)
		}
		outHeader = rowToHeader(headerRow)
		return nil
	})
	if txErr != nil {
		if errors.Is(txErr, ErrIdempotencyConflict) {
			return OperationHeader{}, false, ErrIdempotencyConflict
		}
		if isUniqueConstraintErr(txErr) && idemHash != nil {
			existing, found, lookupErr := s.LookupIdempotency(ctx, req.ActorID, module, action, req.IdempotencyKey, fp)
			if lookupErr != nil {
				return OperationHeader{}, false, lookupErr
			}
			if found {
				return existing, true, nil
			}
		}
		return OperationHeader{}, false, txErr
	}
	return outHeader, replayed, nil
}

// GetOperation 读取单个管理操作头及其有界阶段事件列表（最多 MaxEventsPerOperation 条）。
func (s *Store) GetOperation(ctx context.Context, opID string) (OperationHeader, []OperationEvent, error) {
	if err := s.ensureReady(); err != nil {
		return OperationHeader{}, nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OperationHeader{}, nil, err
	}
	id := strings.TrimSpace(opID)
	if id == "" {
		return OperationHeader{}, nil, ErrOperationNotFound
	}

	var row storage.AdminOperationRow
	err := s.sql.DB().WithContext(ctx).Where("operation_id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return OperationHeader{}, nil, ErrOperationNotFound
	}
	if err != nil {
		return OperationHeader{}, nil, fmt.Errorf("ops get header: %w", err)
	}

	var eventRows []storage.AdminOperationEventRow
	if err := s.sql.DB().WithContext(ctx).
		Where("operation_id = ?", id).
		Order("seq_id ASC").
		Limit(MaxEventsPerOperation).
		Find(&eventRows).Error; err != nil {
		return OperationHeader{}, nil, fmt.Errorf("ops get events: %w", err)
	}

	events := make([]OperationEvent, 0, len(eventRows))
	for _, er := range eventRows {
		events = append(events, rowToEvent(er))
	}
	return rowToHeader(row), events, nil
}

// ListOperations 按过滤条件分页查询管理操作头，并在同一筛选集合上聚合状态汇总 Summary。
// 默认仅返回当前 console_generation 内的操作，防止恢复前后历史串联。
func (s *Store) ListOperations(ctx context.Context, filter ListOperationsFilter) (ListOperationsResult, error) {
	if err := s.ensureReady(); err != nil {
		return ListOperationsResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ListOperationsResult{}, err
	}

	currentGen, err := s.sql.CurrentConsoleGeneration(ctx)
	if err != nil {
		return ListOperationsResult{}, err
	}

	actorType := strings.ToLower(strings.TrimSpace(filter.ActorType))
	if actorType != "" && actorType != "admin" && actorType != "unauthenticated_security" {
		return ListOperationsResult{}, fmt.Errorf("%w: invalid actor_type %q", ErrInvalidInput, filter.ActorType)
	}
	idemKey := strings.TrimSpace(filter.IdempotencyKey)
	modFilter := strings.ToLower(strings.TrimSpace(filter.Module))
	if idemKey != "" && modFilter == "" {
		return ListOperationsResult{}, fmt.Errorf("%w: idempotency_key filter requires module", ErrInvalidInput)
	}

	page := filter.Page
	if page <= 0 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = DefaultPageSize
	}
	if pageSize > MaxPageSize {
		pageSize = MaxPageSize
	}
	offset := (page - 1) * pageSize

	// 统计同代次口径下不受当前筛选组限制的全局活跃操作数（D2 / C03）。
	var globalActive int64
	globalActiveTx := s.sql.DB().WithContext(ctx).Model(&storage.AdminOperationRow{}).
		Where("status IN ?", []string{OpStatusQueued, OpStatusRunning, OpStatusCancelRequested})
	if !filter.IncludePreviousGenerations {
		globalActiveTx = globalActiveTx.Where("instance_generation = ?", currentGen)
	}
	if err := globalActiveTx.Count(&globalActive).Error; err != nil {
		return ListOperationsResult{}, fmt.Errorf("ops list global active: %w", err)
	}

	baseQuery := func() *gorm.DB {
		tx := s.sql.DB().WithContext(ctx).Model(&storage.AdminOperationRow{})
		if !filter.IncludePreviousGenerations {
			tx = tx.Where("instance_generation = ?", currentGen)
		}
		if modFilter != "" {
			tx = tx.Where("module = ?", truncateUTF8Runes(modFilter, 32))
		}
		if act := strings.ToLower(strings.TrimSpace(filter.Action)); act != "" {
			tx = tx.Where("action = ?", truncateUTF8Runes(act, 64))
		}
		if kind := strings.ToLower(strings.TrimSpace(filter.Kind)); kind != "" {
			tx = tx.Where("kind = ?", truncateUTF8Runes(kind, 16))
		}
		if actorType != "" {
			tx = tx.Where("actor_type = ?", truncateUTF8Runes(actorType, 32))
		}
		if opID := strings.TrimSpace(filter.OperationID); opID != "" {
			tx = tx.Where("operation_id = ?", truncateUTF8Runes(opID, 64))
		}
		if idemKey != "" {
			actorID := strings.TrimSpace(filter.ActorID)
			if actorID != "" {
				if h := computeIdempotencyKeyHash(currentGen, actorID, modFilter, idemKey); h != nil {
					tx = tx.Where("idempotency_key_hash = ?", *h)
				}
			} else {
				hAdmin := computeIdempotencyKeyHash(currentGen, "admin", modFilter, idemKey)
				hEmpty := computeIdempotencyKeyHash(currentGen, "", modFilter, idemKey)
				hashes := make([]string, 0, 2)
				if hAdmin != nil {
					hashes = append(hashes, *hAdmin)
				}
				if hEmpty != nil && (hAdmin == nil || *hEmpty != *hAdmin) {
					hashes = append(hashes, *hEmpty)
				}
				if len(hashes) > 0 {
					tx = tx.Where("idempotency_key_hash IN ?", hashes)
				}
			}
		}
		if tt := strings.TrimSpace(filter.TargetType); tt != "" {
			tx = tx.Where("target_type = ?", truncateUTF8Runes(tt, 32))
		}
		if tid := strings.TrimSpace(filter.TargetID); tid != "" {
			tx = tx.Where("target_id = ?", truncateUTF8Runes(tid, 128))
		}
		if st := strings.ToLower(strings.TrimSpace(filter.Status)); st != "" {
			if st == "active" {
				tx = tx.Where("status IN ?", []string{OpStatusQueued, OpStatusRunning, OpStatusCancelRequested})
			} else {
				tx = tx.Where("status = ?", truncateUTF8Runes(st, 32))
			}
		}
		if filter.StartMs != nil {
			tx = tx.Where("created_at_ms >= ?", *filter.StartMs)
		}
		if filter.EndMs != nil {
			tx = tx.Where("created_at_ms <= ?", *filter.EndMs)
		}
		if q := strings.TrimSpace(filter.Query); q != "" {
			pattern := "%" + escapeLikePattern(strings.ToLower(truncateUTF8Runes(q, 128))) + "%"
			tx = tx.Where(
				"(LOWER(operation_id) LIKE ? ESCAPE '!' OR LOWER(target_id) LIKE ? ESCAPE '!' OR LOWER(target_label) LIKE ? ESCAPE '!' OR LOWER(summary) LIKE ? ESCAPE '!')",
				pattern, pattern, pattern, pattern,
			)
		}
		return tx
	}

	type statusAgg struct {
		Status string `gorm:"column:status"`
		Cnt    int64  `gorm:"column:cnt"`
	}
	var aggRows []statusAgg
	if err := baseQuery().Select("status, COUNT(*) AS cnt").Group("status").Scan(&aggRows).Error; err != nil {
		return ListOperationsResult{}, fmt.Errorf("ops list summary: %w", err)
	}

	var summary OperationsSummary
	for _, r := range aggRows {
		summary.Total += r.Cnt
		switch r.Status {
		case OpStatusQueued:
			summary.Queued += r.Cnt
			summary.Active += r.Cnt
		case OpStatusRunning:
			summary.Running += r.Cnt
			summary.Active += r.Cnt
		case OpStatusCancelRequested:
			summary.CancelRequested += r.Cnt
			summary.Active += r.Cnt
		case OpStatusSucceeded:
			summary.Succeeded += r.Cnt
		case OpStatusPartial:
			summary.Partial += r.Cnt
		case OpStatusFailed:
			summary.Failed += r.Cnt
		case OpStatusCancelled:
			summary.Cancelled += r.Cnt
		case OpStatusInterrupted:
			summary.Interrupted += r.Cnt
		case OpStatusRejected:
			summary.Rejected += r.Cnt
		case OpStatusUncertain:
			summary.Uncertain += r.Cnt
		}
	}

	items := make([]OperationHeader, 0)
	if summary.Total > 0 && int64(offset) < summary.Total {
		var rows []storage.AdminOperationRow
		if err := baseQuery().
			Order("created_at_ms DESC, seq_id DESC").
			Offset(offset).
			Limit(pageSize).
			Find(&rows).Error; err != nil {
			return ListOperationsResult{}, fmt.Errorf("ops list page: %w", err)
		}
		items = make([]OperationHeader, 0, len(rows))
		for _, row := range rows {
			items = append(items, rowToHeader(row))
		}
	}

	return ListOperationsResult{
		Items:             items,
		Total:             summary.Total,
		Page:              page,
		PageSize:          pageSize,
		Summary:           summary,
		GlobalActive:      globalActive,
		ConsoleGeneration: currentGen,
		AsOf:              s.nowMs(),
	}, nil
}

// ListOperationItems 按稳定冻结顺序（target_index ASC, seq_id ASC）分页读取批作业逐项明细。
func (s *Store) ListOperationItems(ctx context.Context, opID string, filter ListItemsFilter) (ListItemsResult, error) {
	if err := s.ensureReady(); err != nil {
		return ListItemsResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ListItemsResult{}, err
	}
	id := strings.TrimSpace(opID)
	if id == "" {
		return ListItemsResult{}, ErrOperationNotFound
	}

	var headerRow storage.AdminOperationRow
	err := s.sql.DB().WithContext(ctx).Where("operation_id = ?", id).First(&headerRow).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ListItemsResult{}, ErrOperationNotFound
	}
	if err != nil {
		return ListItemsResult{}, fmt.Errorf("ops list items header: %w", err)
	}

	page := filter.Page
	if page <= 0 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = DefaultPageSize
	}
	if pageSize > MaxPageSize {
		pageSize = MaxPageSize
	}
	offset := (page - 1) * pageSize

	baseQuery := func() *gorm.DB {
		tx := s.sql.DB().WithContext(ctx).Model(&storage.AdminOperationItemRow{}).Where("operation_id = ?", id)
		if filter.OnlyAbnormal {
			tx = tx.Where("status IN ?", []string{ItemStatusFailed, ItemStatusSkipped, ItemStatusCancelled, ItemStatusUnknown})
		}
		if st := strings.ToLower(strings.TrimSpace(filter.Status)); st != "" {
			tx = tx.Where("status = ?", truncateUTF8Runes(st, 24))
		}
		return tx
	}

	var total int64
	if err := baseQuery().Count(&total).Error; err != nil {
		return ListItemsResult{}, fmt.Errorf("ops list items count: %w", err)
	}

	items := make([]OperationItem, 0)
	if total > 0 && int64(offset) < total {
		var rows []storage.AdminOperationItemRow
		if err := baseQuery().
			Order("target_index ASC, seq_id ASC").
			Offset(offset).
			Limit(pageSize).
			Find(&rows).Error; err != nil {
			return ListItemsResult{}, fmt.Errorf("ops list items page: %w", err)
		}
		items = make([]OperationItem, 0, len(rows))
		for _, r := range rows {
			items = append(items, rowToItem(r))
		}
	}

	return ListItemsResult{
		OperationID: headerRow.OperationID,
		Revision:    headerRow.Revision,
		Counts:      rowToCounts(headerRow),
		Items:       items,
		Total:       total,
		Page:        page,
		PageSize:    pageSize,
	}, nil
}

// ClaimNextQueuedItem 原子认领指定批次中按冻结顺序排列的下一条 queued 目标，
// 推进 attempt_count / revision，并同步把头记录计数从 queued 转移到 running。
func (s *Store) ClaimNextQueuedItem(ctx context.Context, opID string) (OperationItem, bool, error) {
	if err := s.ensureReady(); err != nil {
		return OperationItem{}, false, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OperationItem{}, false, err
	}
	id := strings.TrimSpace(opID)
	if id == "" {
		return OperationItem{}, false, ErrOperationNotFound
	}

	unlock := s.lockOp(id)
	defer unlock()

	nowMs := s.nowMs()
	var (
		claimed     OperationItem
		hasClaimed  bool
		maxAttempts = 3
	)

	for attempt := 0; attempt < maxAttempts; attempt++ {
		var retryRace bool
		txErr := s.sql.WithTx(ctx, func(tx *gorm.DB) error {
			var header storage.AdminOperationRow
			if err := s.lockRowForUpdate(tx).Where("operation_id = ?", id).First(&header).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrOperationNotFound
				}
				return err
			}
			if header.CancelRequested || IsTerminalOpStatus(header.Status) || header.QueuedCount <= 0 {
				return nil
			}

			var itemRow storage.AdminOperationItemRow
			err := tx.Where("operation_id = ? AND status = ?", id, ItemStatusQueued).
				Order("target_index ASC, seq_id ASC").
				First(&itemRow).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			if err != nil {
				return err
			}

			res := tx.Model(&storage.AdminOperationItemRow{}).
				Where("operation_id = ? AND target_id_hash = ? AND status = ?", id, itemRow.TargetIDHash, ItemStatusQueued).
				Updates(map[string]any{
					"status":        ItemStatusRunning,
					"attempt_count": gorm.Expr("attempt_count + 1"),
					"started_at_ms": nowMs,
					"updated_at_ms": nowMs,
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				retryRace = true
				return nil
			}

			nextStatus := header.Status
			if nextStatus == OpStatusQueued {
				nextStatus = OpStatusRunning
			}
			nextStartedMs := header.StartedAtMs
			if nextStartedMs == 0 {
				nextStartedMs = nowMs
			}
			nextQueued := header.QueuedCount - 1
			if nextQueued < 0 {
				nextQueued = 0
			}
			if err := tx.Model(&storage.AdminOperationRow{}).
				Where("operation_id = ?", id).
				Updates(map[string]any{
					"status":        nextStatus,
					"queued_count":  nextQueued,
					"running_count": header.RunningCount + 1,
					"revision":      header.Revision + 1,
					"started_at_ms": nextStartedMs,
					"updated_at_ms": nowMs,
				}).Error; err != nil {
				return err
			}

			itemRow.Status = ItemStatusRunning
			itemRow.AttemptCount++
			itemRow.StartedAtMs = nowMs
			itemRow.UpdatedAtMs = nowMs
			claimed = rowToItem(itemRow)
			hasClaimed = true
			return nil
		})
		if txErr != nil {
			return OperationItem{}, false, txErr
		}
		if !retryRace {
			return claimed, hasClaimed, nil
		}
	}
	return OperationItem{}, false, nil
}

// CompleteItem 幂等落定单条冻结目标的最终结果并守恒更新操作头计数；
// 若目标已处于终态（如重复投递/乱序回包），直接无副作用返回当前操作头，绝不重复计数。
func (s *Store) CompleteItem(ctx context.Context, opID, targetIDHash, finalItemStatus, reasonCode, errMsg string, result map[string]any) (OperationHeader, error) {
	if err := s.ensureReady(); err != nil {
		return OperationHeader{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OperationHeader{}, err
	}
	id := strings.TrimSpace(opID)
	hash := strings.TrimSpace(targetIDHash)
	if id == "" || hash == "" {
		return OperationHeader{}, ErrOperationNotFound
	}
	finalStatus := strings.ToLower(strings.TrimSpace(finalItemStatus))
	if !IsTerminalItemStatus(finalStatus) {
		return OperationHeader{}, fmt.Errorf("%w: invalid terminal item status %q", ErrInvalidInput, finalItemStatus)
	}

	safeReason := truncateUTF8Runes(strings.TrimSpace(reasonCode), 64)
	safeErr := truncateUTF8Runes(SanitizeText(errMsg, 512), 512)
	resultJSON := storage.JSONText(marshalSanitizedMap(result))

	unlock := s.lockOp(id)
	defer unlock()

	nowMs := s.nowMs()
	var outHeader OperationHeader

	txErr := s.sql.WithTx(ctx, func(tx *gorm.DB) error {
		var header storage.AdminOperationRow
		if err := s.lockRowForUpdate(tx).Where("operation_id = ?", id).First(&header).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrOperationNotFound
			}
			return err
		}

		var item storage.AdminOperationItemRow
		if err := tx.Where("operation_id = ? AND target_id_hash = ?", id, hash).First(&item).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrOperationNotFound
			}
			return err
		}

		// 幂等防护：已落终态的目标绝不重复改写或二次计数。
		if item.Status != ItemStatusQueued && item.Status != ItemStatusRunning {
			outHeader = rowToHeader(header)
			return nil
		}

		prevStatus := item.Status
		res := tx.Model(&storage.AdminOperationItemRow{}).
			Where("operation_id = ? AND target_id_hash = ? AND status = ?", id, hash, prevStatus).
			Updates(map[string]any{
				"status":         finalStatus,
				"reason_code":    safeReason,
				"error_message":  safeErr,
				"result_json":    resultJSON,
				"finished_at_ms": nowMs,
				"updated_at_ms":  nowMs,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			// 并发已被其他执行者落定：回读头记录安全返回。
			outHeader = rowToHeader(header)
			return nil
		}

		switch prevStatus {
		case ItemStatusQueued:
			if header.QueuedCount > 0 {
				header.QueuedCount--
			}
		case ItemStatusRunning:
			if header.RunningCount > 0 {
				header.RunningCount--
			}
		}

		switch finalStatus {
		case ItemStatusSucceeded:
			header.SucceededCount++
		case ItemStatusSkipped:
			header.SkippedCount++
		case ItemStatusFailed:
			header.FailedCount++
		case ItemStatusCancelled:
			header.CancelledCount++
		case ItemStatusUnknown:
			header.UnknownCount++
		}

		header.Revision++
		header.UpdatedAtMs = nowMs

		var terminalEventType, terminalEventLevel, terminalEventMsg string
		if header.QueuedCount == 0 && header.RunningCount == 0 && !IsTerminalOpStatus(header.Status) {
			termStatus, termReason := computeTerminalStatus(header)
			header.Status = termStatus
			header.ReasonCode = termReason
			header.CanCancel = false
			header.FinishedAtMs = nowMs
			if header.StartedAtMs == 0 {
				header.StartedAtMs = nowMs
			}
			switch termStatus {
			case OpStatusCancelled:
				terminalEventType = "cancelled"
				terminalEventLevel = "warn"
				terminalEventMsg = fmt.Sprintf("cancelled (%d succeeded, %d skipped, %d failed, %d cancelled)",
					header.SucceededCount, header.SkippedCount, header.FailedCount, header.CancelledCount)
			case OpStatusInterrupted:
				terminalEventType = "interrupted"
				terminalEventLevel = "warn"
				terminalEventMsg = fmt.Sprintf("interrupted (%d unknown)", header.UnknownCount)
			default:
				terminalEventType = "completed"
				terminalEventLevel = "info"
				if termStatus == OpStatusFailed || termStatus == OpStatusPartial {
					terminalEventLevel = "warn"
				}
				terminalEventMsg = fmt.Sprintf("finished with status %s (%d succeeded, %d skipped, %d failed)",
					termStatus, header.SucceededCount, header.SkippedCount, header.FailedCount)
			}
		}

		if err := tx.Model(&storage.AdminOperationRow{}).
			Where("operation_id = ?", id).
			Updates(map[string]any{
				"status":          header.Status,
				"can_cancel":      header.CanCancel,
				"queued_count":    header.QueuedCount,
				"running_count":   header.RunningCount,
				"succeeded_count": header.SucceededCount,
				"skipped_count":   header.SkippedCount,
				"failed_count":    header.FailedCount,
				"cancelled_count": header.CancelledCount,
				"unknown_count":   header.UnknownCount,
				"reason_code":     header.ReasonCode,
				"revision":        header.Revision,
				"started_at_ms":   header.StartedAtMs,
				"updated_at_ms":   header.UpdatedAtMs,
				"finished_at_ms":  header.FinishedAtMs,
			}).Error; err != nil {
			return err
		}

		if terminalEventType != "" {
			if err := appendBoundedEventTx(tx, id, terminalEventLevel, terminalEventType, terminalEventMsg, map[string]any{
				"status":          header.Status,
				"reason_code":     header.ReasonCode,
				"succeeded_count": header.SucceededCount,
				"skipped_count":   header.SkippedCount,
				"failed_count":    header.FailedCount,
				"cancelled_count": header.CancelledCount,
				"unknown_count":   header.UnknownCount,
			}, nowMs); err != nil {
				return err
			}
		}

		outHeader = rowToHeader(header)
		return nil
	})
	if txErr != nil {
		return OperationHeader{}, txErr
	}
	return outHeader, nil
}

// RequestCancel 幂等请求取消可停止的异步批次：
//   - 非批作业或显式不可取消的活跃作业返回 ErrNotCancellable；
//   - 已达终态的批作业原样返回当前头，绝不倒退；
//   - 分块将仍处于 queued 的目标全部标为 cancelled，若已无 running 项则立即落终态 cancelled。
func (s *Store) RequestCancel(ctx context.Context, opID string) (OperationHeader, error) {
	if err := s.ensureReady(); err != nil {
		return OperationHeader{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OperationHeader{}, err
	}
	id := strings.TrimSpace(opID)
	if id == "" {
		return OperationHeader{}, ErrOperationNotFound
	}

	unlock := s.lockOp(id)
	defer unlock()

	nowMs := s.nowMs()
	var outHeader OperationHeader

	txCtx, txCancel := withBatchBulkTxTimeout(ctx)
	defer txCancel()

	txErr := s.sql.WithTx(txCtx, func(tx *gorm.DB) error {
		var header storage.AdminOperationRow
		if err := s.lockRowForUpdate(tx).Where("operation_id = ?", id).First(&header).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrOperationNotFound
			}
			return err
		}

		if header.Kind != OpKindBatchJob {
			return ErrNotCancellable
		}
		if IsTerminalOpStatus(header.Status) {
			outHeader = rowToHeader(header)
			return nil
		}
		if !header.CanCancel && !header.CancelRequested {
			return ErrNotCancellable
		}

		firstCancelReq := !header.CancelRequested
		cancelledNow, err := cancelQueuedItemsInChunksTx(tx, id, "cancelled_by_admin", nowMs)
		if err != nil {
			return err
		}

		header.CancelRequested = true
		header.CanCancel = false
		if cancelledNow > 0 {
			if header.QueuedCount >= cancelledNow {
				header.QueuedCount -= cancelledNow
			} else {
				header.QueuedCount = 0
			}
			header.CancelledCount += cancelledNow
		}

		var evType, evMsg string
		if header.QueuedCount == 0 && header.RunningCount == 0 {
			termStatus, termReason := computeTerminalStatus(header)
			header.Status = termStatus
			header.ReasonCode = termReason
			header.FinishedAtMs = nowMs
			if header.StartedAtMs == 0 {
				header.StartedAtMs = nowMs
			}
			evType = "cancelled"
			evMsg = fmt.Sprintf("cancelled immediately (%d queued targets cancelled)", cancelledNow)
		} else {
			header.Status = OpStatusCancelRequested
			if firstCancelReq {
				evType = "cancel_requested"
				evMsg = fmt.Sprintf("cancel requested (%d queued cancelled, %d running draining)", cancelledNow, header.RunningCount)
			}
		}

		if firstCancelReq || cancelledNow > 0 || IsTerminalOpStatus(header.Status) {
			header.Revision++
			header.UpdatedAtMs = nowMs
			if err := tx.Model(&storage.AdminOperationRow{}).
				Where("operation_id = ?", id).
				Updates(map[string]any{
					"status":           header.Status,
					"can_cancel":       header.CanCancel,
					"cancel_requested": header.CancelRequested,
					"queued_count":     header.QueuedCount,
					"cancelled_count":  header.CancelledCount,
					"reason_code":      header.ReasonCode,
					"revision":         header.Revision,
					"started_at_ms":    header.StartedAtMs,
					"updated_at_ms":    header.UpdatedAtMs,
					"finished_at_ms":   header.FinishedAtMs,
				}).Error; err != nil {
				return err
			}
		}

		if evType != "" {
			if err := appendBoundedEventTx(tx, id, "warn", evType, evMsg, map[string]any{
				"cancelled_queued": cancelledNow,
				"running_count":    header.RunningCount,
			}, nowMs); err != nil {
				return err
			}
		}

		outHeader = rowToHeader(header)
		return nil
	})
	if txErr != nil {
		return OperationHeader{}, txErr
	}
	return outHeader, nil
}

// AppendEvent 追加一条有界阶段事件（单个操作最多保留 MaxEventsPerOperation=200 条，超出静默丢弃）。
func (s *Store) AppendEvent(ctx context.Context, opID, level, eventType, message string, meta map[string]any) error {
	if err := s.ensureReady(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := strings.TrimSpace(opID)
	if id == "" {
		return ErrOperationNotFound
	}
	return s.sql.WithTx(ctx, func(tx *gorm.DB) error {
		return appendBoundedEventTx(tx, id, level, eventType, message, meta, s.nowMs())
	})
}

// MarkInterruptedOperations 在进程启动或维护排空时：
//   - 将所有未落终态的异步批次（kind='batch_job'）标为 interrupted，其未落定目标标为 unknown；
//   - 将所有未落终态的两阶段同步操作（kind='sync' AND status IN ('queued','running')）标为 uncertain
//     + reason_code（启动 process_interrupted / 维护 paused_for_maintenance），绝不自动重放。
func (s *Store) MarkInterruptedOperations(ctx context.Context, reason string) (int, error) {
	if err := s.ensureReady(); err != nil {
		return 0, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	safeReason := truncateUTF8Runes(strings.TrimSpace(reason), 64)
	if safeReason == "" {
		safeReason = "process_interrupted"
	}
	excludeOpID := excludeInterruptOpIDFromContext(ctx)

	var activeIDs []string
	if err := s.sql.DB().WithContext(ctx).
		Model(&storage.AdminOperationRow{}).
		Where("kind = ? AND status IN ?", OpKindBatchJob, []string{OpStatusQueued, OpStatusRunning, OpStatusCancelRequested}).
		Order("seq_id ASC").
		Pluck("operation_id", &activeIDs).Error; err != nil {
		return 0, fmt.Errorf("ops list unfinished operations: %w", err)
	}

	interrupted := 0
	nowMs := s.nowMs()
	for _, opID := range activeIDs {
		if excludeOpID != "" && opID == excludeOpID {
			continue
		}
		unlock := s.lockOp(opID)
		marked := false
		txCtx, txCancel := withBatchBulkTxTimeout(ctx)
		txErr := s.sql.WithTx(txCtx, func(tx *gorm.DB) error {
			var header storage.AdminOperationRow
			if err := s.lockRowForUpdate(tx).Where("operation_id = ?", opID).First(&header).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil
				}
				return err
			}
			if IsTerminalOpStatus(header.Status) {
				return nil
			}

			// 分块将所有 queued/running 目标标为 unknown，防止未确认目标被静默重放。
			markedItems, err := markUnfinishedItemsUnknownInChunksTx(tx, opID, safeReason, nowMs)
			if err != nil {
				return err
			}

			// 从逐项结果表按 status 重新精确汇总，确保中断后计数严格守恒且 queued/running 归零。
			counts, err := recountItemsTx(tx, opID)
			if err != nil {
				return err
			}

			header.Status = OpStatusInterrupted
			header.CanCancel = false
			header.ReasonCode = safeReason
			header.TotalCount = counts.Total
			header.QueuedCount = counts.Queued
			header.RunningCount = counts.Running
			header.SucceededCount = counts.Succeeded
			header.SkippedCount = counts.Skipped
			header.FailedCount = counts.Failed
			header.CancelledCount = counts.Cancelled
			header.UnknownCount = counts.Unknown
			header.Revision++
			header.UpdatedAtMs = nowMs
			header.FinishedAtMs = nowMs
			if header.StartedAtMs == 0 {
				header.StartedAtMs = nowMs
			}

			if err := tx.Model(&storage.AdminOperationRow{}).
				Where("operation_id = ?", opID).
				Updates(map[string]any{
					"status":          header.Status,
					"can_cancel":      header.CanCancel,
					"reason_code":     header.ReasonCode,
					"total_count":     header.TotalCount,
					"queued_count":    header.QueuedCount,
					"running_count":   header.RunningCount,
					"succeeded_count": header.SucceededCount,
					"skipped_count":   header.SkippedCount,
					"failed_count":    header.FailedCount,
					"cancelled_count": header.CancelledCount,
					"unknown_count":   header.UnknownCount,
					"revision":        header.Revision,
					"started_at_ms":   header.StartedAtMs,
					"updated_at_ms":   header.UpdatedAtMs,
					"finished_at_ms":  header.FinishedAtMs,
				}).Error; err != nil {
				return err
			}

			if err := appendBoundedEventTx(tx, opID, "warn", "interrupted",
				fmt.Sprintf("marked interrupted (%s): %d unfinished targets set to unknown", safeReason, markedItems),
				map[string]any{
					"reason_code":   safeReason,
					"unknown_count": header.UnknownCount,
				}, nowMs); err != nil {
				return err
			}
			marked = true
			return nil
		})
		txCancel()
		unlock()
		if txErr != nil {
			return interrupted, txErr
		}
		if marked {
			interrupted++
		}
	}

	// 同步操作两阶段未终态收敛：将未确认结果的 kind='sync'（queued/running）标为 uncertain，绝不自动重放。
	var syncIDs []string
	if err := s.sql.DB().WithContext(ctx).
		Model(&storage.AdminOperationRow{}).
		Where("kind = ? AND status IN ?", OpKindSync, []string{OpStatusQueued, OpStatusRunning}).
		Order("seq_id ASC").
		Pluck("operation_id", &syncIDs).Error; err != nil {
		return interrupted, fmt.Errorf("ops list unfinished sync operations: %w", err)
	}
	for _, opID := range syncIDs {
		if excludeOpID != "" && opID == excludeOpID {
			continue
		}
		unlock := s.lockOp(opID)
		marked := false
		txErr := s.sql.WithTx(ctx, func(tx *gorm.DB) error {
			var header storage.AdminOperationRow
			if err := s.lockRowForUpdate(tx).Where("operation_id = ?", opID).First(&header).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil
				}
				return err
			}
			if IsTerminalOpStatus(header.Status) {
				return nil
			}

			prevStatus := header.Status
			header.Status = OpStatusUncertain
			header.CanCancel = false
			header.ReasonCode = safeReason
			header.Revision++
			header.UpdatedAtMs = nowMs
			header.FinishedAtMs = nowMs
			if header.StartedAtMs == 0 {
				header.StartedAtMs = nowMs
			}

			if err := tx.Model(&storage.AdminOperationRow{}).
				Where("operation_id = ? AND status IN ?", opID, []string{OpStatusQueued, OpStatusRunning}).
				Updates(map[string]any{
					"status":         header.Status,
					"can_cancel":     false,
					"reason_code":    header.ReasonCode,
					"revision":       header.Revision,
					"started_at_ms":  header.StartedAtMs,
					"updated_at_ms":  header.UpdatedAtMs,
					"finished_at_ms": header.FinishedAtMs,
				}).Error; err != nil {
				return err
			}

			if err := appendBoundedEventTx(tx, opID, "warn", "uncertain",
				fmt.Sprintf("marked uncertain (%s): sync operation did not complete before interruption", safeReason),
				map[string]any{
					"reason_code":     safeReason,
					"previous_status": prevStatus,
				}, nowMs); err != nil {
				return err
			}
			marked = true
			return nil
		})
		unlock()
		if txErr != nil {
			return interrupted, txErr
		}
		if marked {
			interrupted++
		}
	}

	return interrupted, nil
}

func computeTerminalStatus(h storage.AdminOperationRow) (status, reasonCode string) {
	if h.UnknownCount > 0 {
		if h.CancelRequested {
			return OpStatusInterrupted, "cancelled_in_flight"
		}
		return OpStatusInterrupted, "process_interrupted"
	}
	if h.CancelRequested && h.CancelledCount > 0 {
		return OpStatusCancelled, "cancelled_by_admin"
	}
	if h.CancelledCount > 0 {
		return OpStatusCancelled, "cancelled"
	}
	if h.FailedCount == 0 {
		if h.SucceededCount == 0 && h.SkippedCount == h.TotalCount && h.TotalCount > 0 {
			return OpStatusSucceeded, "all_skipped"
		}
		return OpStatusSucceeded, ""
	}
	if h.SucceededCount > 0 || h.SkippedCount > 0 {
		return OpStatusPartial, "partial_failure"
	}
	return OpStatusFailed, "all_failed"
}

func cancelQueuedItemsInChunksTx(tx *gorm.DB, opID, reasonCode string, nowMs int64) (int, error) {
	total := 0
	for {
		var seqIDs []uint64
		if err := tx.Model(&storage.AdminOperationItemRow{}).
			Where("operation_id = ? AND status = ?", opID, ItemStatusQueued).
			Order("target_index ASC, seq_id ASC").
			Limit(BatchInsertChunkSize).
			Pluck("seq_id", &seqIDs).Error; err != nil {
			return total, err
		}
		if len(seqIDs) == 0 {
			break
		}
		res := tx.Model(&storage.AdminOperationItemRow{}).
			Where("operation_id = ? AND seq_id IN ? AND status = ?", opID, seqIDs, ItemStatusQueued).
			Updates(map[string]any{
				"status":         ItemStatusCancelled,
				"reason_code":    reasonCode,
				"finished_at_ms": nowMs,
				"updated_at_ms":  nowMs,
			})
		if res.Error != nil {
			return total, res.Error
		}
		total += int(res.RowsAffected)
		if len(seqIDs) < BatchInsertChunkSize {
			break
		}
	}
	return total, nil
}

func markUnfinishedItemsUnknownInChunksTx(tx *gorm.DB, opID, reasonCode string, nowMs int64) (int, error) {
	total := 0
	for {
		var seqIDs []uint64
		if err := tx.Model(&storage.AdminOperationItemRow{}).
			Where("operation_id = ? AND status IN ?", opID, []string{ItemStatusQueued, ItemStatusRunning}).
			Order("target_index ASC, seq_id ASC").
			Limit(BatchInsertChunkSize).
			Pluck("seq_id", &seqIDs).Error; err != nil {
			return total, err
		}
		if len(seqIDs) == 0 {
			break
		}
		res := tx.Model(&storage.AdminOperationItemRow{}).
			Where("operation_id = ? AND seq_id IN ? AND status IN ?", opID, seqIDs, []string{ItemStatusQueued, ItemStatusRunning}).
			Updates(map[string]any{
				"status":         ItemStatusUnknown,
				"reason_code":    reasonCode,
				"error_message":  "operation interrupted before confirmation",
				"finished_at_ms": nowMs,
				"updated_at_ms":  nowMs,
			})
		if res.Error != nil {
			return total, res.Error
		}
		total += int(res.RowsAffected)
		if len(seqIDs) < BatchInsertChunkSize {
			break
		}
	}
	return total, nil
}

func recountItemsTx(tx *gorm.DB, opID string) (OperationCounts, error) {
	type itemAgg struct {
		Status string `gorm:"column:status"`
		Cnt    int    `gorm:"column:cnt"`
	}
	var rows []itemAgg
	if err := tx.Model(&storage.AdminOperationItemRow{}).
		Select("status, COUNT(*) AS cnt").
		Where("operation_id = ?", opID).
		Group("status").
		Scan(&rows).Error; err != nil {
		return OperationCounts{}, err
	}
	var c OperationCounts
	for _, r := range rows {
		c.Total += r.Cnt
		switch r.Status {
		case ItemStatusQueued:
			c.Queued += r.Cnt
		case ItemStatusRunning:
			c.Running += r.Cnt
		case ItemStatusSucceeded:
			c.Succeeded += r.Cnt
		case ItemStatusSkipped:
			c.Skipped += r.Cnt
		case ItemStatusFailed:
			c.Failed += r.Cnt
		case ItemStatusCancelled:
			c.Cancelled += r.Cnt
		case ItemStatusUnknown:
			c.Unknown += r.Cnt
		}
	}
	return c, nil
}

func appendBoundedEventTx(tx *gorm.DB, opID, level, eventType, message string, meta map[string]any, nowMs int64) error {
	var existingCount int64
	if err := tx.Model(&storage.AdminOperationEventRow{}).
		Where("operation_id = ?", opID).
		Count(&existingCount).Error; err != nil {
		return err
	}
	if existingCount >= MaxEventsPerOperation {
		return nil
	}
	lv := strings.ToLower(strings.TrimSpace(level))
	if lv == "" {
		lv = "info"
	}
	ev := storage.AdminOperationEventRow{
		OperationID: opID,
		Level:       truncateUTF8Runes(lv, 16),
		EventType:   truncateUTF8Runes(strings.TrimSpace(eventType), 32),
		Message:     truncateUTF8Runes(SanitizeText(message, 512), 512),
		MetaJSON:    storage.JSONText(marshalSanitizedMap(meta)),
		CreatedAtMs: nowMs,
	}
	return tx.Create(&ev).Error
}

func rowToCounts(row storage.AdminOperationRow) OperationCounts {
	return OperationCounts{
		Total:     row.TotalCount,
		Queued:    row.QueuedCount,
		Running:   row.RunningCount,
		Succeeded: row.SucceededCount,
		Skipped:   row.SkippedCount,
		Failed:    row.FailedCount,
		Cancelled: row.CancelledCount,
		Unknown:   row.UnknownCount,
	}
}

func rowToHeader(row storage.AdminOperationRow) OperationHeader {
	return OperationHeader{
		SeqID:              row.SeqID,
		OperationID:        row.OperationID,
		InstanceGeneration: row.InstanceGeneration,
		Module:             row.Module,
		Action:             row.Action,
		Kind:               row.Kind,
		Status:             row.Status,
		ActorType:          row.ActorType,
		ActorID:            row.ActorID,
		SourceIP:           row.SourceIP,
		TargetType:         row.TargetType,
		TargetID:           row.TargetID,
		TargetLabel:        row.TargetLabel,
		ScopeKind:          row.ScopeKind,
		ScopeDigest:        row.ScopeDigest,
		Scope:              unmarshalJSONMap(row.ScopeJSON),
		Revision:           row.Revision,
		CanCancel:          row.CanCancel,
		CancelRequested:    row.CancelRequested,
		Counts:             rowToCounts(row),
		ReasonCode:         row.ReasonCode,
		Summary:            row.Summary,
		Diff:               unmarshalJSONMap(row.DiffJSON),
		CreatedAtMs:        row.CreatedAtMs,
		StartedAtMs:        row.StartedAtMs,
		UpdatedAtMs:        row.UpdatedAtMs,
		FinishedAtMs:       row.FinishedAtMs,
	}
}

func rowToItem(row storage.AdminOperationItemRow) OperationItem {
	return OperationItem{
		SeqID:        row.SeqID,
		OperationID:  row.OperationID,
		TargetIndex:  row.TargetIndex,
		TargetType:   row.TargetType,
		TargetID:     row.TargetID,
		TargetIDHash: row.TargetIDHash,
		TargetLabel:  row.TargetLabel,
		Status:       row.Status,
		ReasonCode:   row.ReasonCode,
		ErrorMessage: row.ErrorMessage,
		AttemptCount: row.AttemptCount,
		Result:       unmarshalJSONMap(row.ResultJSON),
		StartedAtMs:  row.StartedAtMs,
		FinishedAtMs: row.FinishedAtMs,
		UpdatedAtMs:  row.UpdatedAtMs,
	}
}

func rowToEvent(row storage.AdminOperationEventRow) OperationEvent {
	return OperationEvent{
		SeqID:       row.SeqID,
		OperationID: row.OperationID,
		Level:       row.Level,
		EventType:   row.EventType,
		Message:     row.Message,
		Meta:        unmarshalJSONMap(row.MetaJSON),
		CreatedAtMs: row.CreatedAtMs,
	}
}

func unmarshalJSONMap(raw storage.JSONText) map[string]any {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "{}" || text == "null" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil || len(m) == 0 {
		return nil
	}
	return m
}

func normalizeFingerprint(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if len(trimmed) <= 64 {
		return trimmed
	}
	return storage.HashKeySHA256(trimmed)
}

func normalizeSyncFingerprint(req SyncOperationInput) string {
	if fp := normalizeFingerprint(req.RequestFingerprint); fp != "" {
		return fp
	}
	raw, _ := json.Marshal(map[string]any{
		"module":      strings.ToLower(strings.TrimSpace(req.Module)),
		"action":      strings.ToLower(strings.TrimSpace(req.Action)),
		"target_type": strings.TrimSpace(req.TargetType),
		"target_id":   strings.TrimSpace(req.TargetID),
		"scope_kind":  strings.ToLower(strings.TrimSpace(req.ScopeKind)),
		"scope":       SanitizeMap(req.Scope),
		"diff":        SanitizeDiff(req.Diff),
	})
	return storage.HashKeySHA256(string(raw))
}

func normalizeBatchFingerprint(req BatchCreateInput, items []storage.AdminOperationItemRow) string {
	if fp := normalizeFingerprint(req.RequestFingerprint); fp != "" {
		return fp
	}
	hashes := make([]string, len(items))
	for i, it := range items {
		hashes[i] = it.TargetIDHash + ":" + it.Status
	}
	raw, _ := json.Marshal(map[string]any{
		"module":       strings.ToLower(strings.TrimSpace(req.Module)),
		"action":       strings.ToLower(strings.TrimSpace(req.Action)),
		"scope_kind":   strings.ToLower(strings.TrimSpace(req.ScopeKind)),
		"scope_digest": strings.TrimSpace(req.ScopeDigest),
		"scope":        SanitizeMap(req.Scope),
		"items":        hashes,
	})
	return storage.HashKeySHA256(string(raw))
}

func escapeLikePattern(s string) string {
	r := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	return r.Replace(s)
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

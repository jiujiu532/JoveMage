package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

const (
	// ExecutionStoreFormatVersion 标识新版图片执行状态与幂等账本文件版本。
	ExecutionStoreFormatVersion = "jovemage-image-tasks-v2"
	// MaxTerminalExecutionRecords 限制持久化账本中已终态（succeeded/failed）记录的保留上限；
	// 永不裁剪 submitting / pending_verification / result_saved 等在途或待核验记录。
	MaxTerminalExecutionRecords = 10000
	executionStoreRestoreWindow = 5 * time.Second
)

// ExecutionStatus 表示单次图片生成/编辑内部任务的持久化生命周期状态。
type ExecutionStatus string

const (
	// ExecStatusSubmitting 出站前已持久化提交意图，正在执行上游调用。
	ExecStatusSubmitting ExecutionStatus = "submitting"
	// ExecStatusPendingVerification 提交后发生断连/超时，无法确认上游是否已受理；人工核验前禁止重发。
	ExecStatusPendingVerification ExecutionStatus = "pending_verification"
	// ExecStatusResultSaved 输出图片已通过真实性校验并落盘图库，待完成唯一终态推进与去重用量记账。
	ExecStatusResultSaved ExecutionStatus = "result_saved"
	// ExecStatusSucceeded 已完成唯一 CAS 终态推进与去重记账的成功终态。
	ExecStatusSucceeded ExecutionStatus = "succeeded"
	// ExecStatusFailed 已明确确认上游未受理、风控拦截或输出非法的失败终态。
	ExecStatusFailed ExecutionStatus = "failed"
)

// SavedImageRef 记录已写入图库 Blobs 与 Catalog 的单张输出图片引用（不含原图字节或 base64）。
type SavedImageRef struct {
	Rel           string `json:"rel"`
	MIMEType      string `json:"mime_type"`
	Size          int64  `json:"size"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	SHA256        string `json:"sha256"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

// ExecutionRecord 是按调用来源隔离的内部图片执行与幂等状态记录。
// 严禁存储 API Key 明文、上游 token/cookie、代理 URL userinfo 或原始图片 base64。
type ExecutionRecord struct {
	TaskID          string          `json:"task_id"`
	ScopeKey        string          `json:"scope_key,omitempty"`
	CallerKind      CallerKind      `json:"caller_kind"`
	CallerID        string          `json:"caller_id"`
	CallerName      string          `json:"caller_name,omitempty"`
	IdempotencyKey  string          `json:"idempotency_key,omitempty"`
	Fingerprint     string          `json:"fingerprint"`
	RequestID       string          `json:"request_id,omitempty"`
	TraceID         string          `json:"trace_id,omitempty"`
	Operation       Operation       `json:"operation"`
	ChannelID       string          `json:"channel_id"`
	LineID          string          `json:"line_id,omitempty"`
	Model           string          `json:"model"`
	ResponseFormat  string          `json:"response_format"`
	AccountID       string          `json:"account_id,omitempty"`
	ProxySource     string          `json:"proxy_source,omitempty"`
	UpstreamID      string          `json:"upstream_id,omitempty"`
	RequestedCount  int             `json:"requested_count"`
	OutboundCount   int             `json:"outbound_count"`
	SucceededCount  int             `json:"succeeded_count"`
	Status          ExecutionStatus `json:"status"`
	SavedImages     []SavedImageRef `json:"saved_images,omitempty"`
	UsageRecorded   bool            `json:"usage_recorded"`
	ErrorHTTPStatus int             `json:"error_http_status,omitempty"`
	ErrorCode       string          `json:"error_code,omitempty"`
	ErrorType       string          `json:"error_type,omitempty"`
	ErrorMessage    string          `json:"error_message,omitempty"`
	RetryAfterSecs  int             `json:"retry_after_secs,omitempty"`
	CreatedAt       int64           `json:"created_at"`
	UpdatedAt       int64           `json:"updated_at"`
	ElapsedMS       int64           `json:"elapsed_ms,omitempty"`
	// FromDedupFact 仅在运行期标识该记录源自 Q5 独立防重账本（jm_dedup_facts），不参与 JSON 序列化。
	FromDedupFact bool `json:"-"`
	// 以下为 P6 内部恢复与并发 CAS 元数据，严禁 JSON 序列化外泄。
	Version         uint64            `json:"-"`
	Recovery        *RecoveryMetadata `json:"-"`
	RecoveryNextAtS int64             `json:"-"`
	DedupSeqID      uint64            `json:"-"`
	DedupFactDigest string            `json:"-"`
}

func (r ExecutionRecord) clone() ExecutionRecord {
	out := r
	if len(r.SavedImages) > 0 {
		out.SavedImages = append([]SavedImageRef(nil), r.SavedImages...)
	}
	if r.Recovery != nil {
		out.Recovery = r.Recovery.Clone()
	}
	return out
}

// mergeRecoveryOnPending 在 submitting -> pending_verification 跃迁时合并既有受理检查点与新恢复参数：
//   - 若既有记录已落盘可信上游受理检查点（vivify_task / igly_queued 且未禁用），严禁被通用 local_only 覆盖；
//   - 仅当最终元数据允许自动上游回查或显式标记 LocalRepairNeeded 时才激活非零 recovery_next_at_s。
func mergeRecoveryOnPending(
	existing *RecoveryMetadata,
	incoming *RecoveryMetadata,
	nextAtS int64,
	updatedAt int64,
) (*RecoveryMetadata, int64) {
	var merged *RecoveryMetadata
	hasTrustedExisting := existing != nil &&
		existing.Version == RecoverySchemaVersion &&
		!existing.ExternalDisabled &&
		(existing.Mode == RecoveryModeVivifyTask || existing.Mode == RecoveryModeIglyQueued)

	hasCorruptExisting := existing != nil &&
		existing.ExternalDisabled &&
		(existing.ReasonCode == "recovery_metadata_corrupt" ||
			existing.ReasonCode == "recovery_metadata_oversized" ||
			existing.ReasonCode == "recovery_version_unsupported")

	switch {
	case hasTrustedExisting:
		merged = existing.Clone()
		if incoming != nil {
			// 若既有持久化检查点尚未完整（例如多图后序槽位写库短暂失败），而内存态 incoming 检查点同模式、未禁用外查、
			// 可自动回查且严格以既有 TaskIDs 为前缀扩展，则安全合并升级为完整检查点。
			if !merged.CanAutoPollUpstream() &&
				incoming.Mode == merged.Mode &&
				!incoming.ExternalDisabled &&
				incoming.CanAutoPollUpstream() &&
				hasStrictStringSlicePrefix(incoming.TaskIDs, merged.TaskIDs) {
				merged.TaskIDs = append([]string(nil), incoming.TaskIDs...)
				merged.Complete = incoming.Complete
				merged.ExpectedCount = incoming.ExpectedCount
				merged.Capability = incoming.Capability
			}
			if merged.MaxExternalAttempts <= 0 && incoming.MaxExternalAttempts > 0 {
				merged.MaxExternalAttempts = incoming.MaxExternalAttempts
			}
			if merged.MaxLocalAttempts <= 0 && incoming.MaxLocalAttempts > 0 {
				merged.MaxLocalAttempts = incoming.MaxLocalAttempts
			}
			if merged.DeadlineAtS <= 0 && incoming.DeadlineAtS > 0 {
				merged.DeadlineAtS = incoming.DeadlineAtS
			}
			if incoming.LocalRepairNeeded {
				merged.LocalRepairNeeded = true
			}
			if incoming.ExternalDisabled && incoming.Mode == merged.Mode {
				merged.ExternalDisabled = true
			}
			if strings.TrimSpace(incoming.ReasonCode) != "" {
				merged.ReasonCode = strings.TrimSpace(incoming.ReasonCode)
			}
			if merged.Source == "" && strings.TrimSpace(incoming.Source) != "" {
				merged.Source = strings.TrimSpace(incoming.Source)
			}
		}
	case hasCorruptExisting:
		merged = existing.Clone()
		if incoming != nil && incoming.LocalRepairNeeded {
			merged.LocalRepairNeeded = true
			if merged.MaxLocalAttempts <= 0 && incoming.MaxLocalAttempts > 0 {
				merged.MaxLocalAttempts = incoming.MaxLocalAttempts
			}
		}
	case incoming != nil:
		merged = incoming.Clone()
		if merged.Version == 0 {
			merged.Version = RecoverySchemaVersion
		}
		if merged.Mode == "" {
			merged.Mode = RecoveryModeNone
		}
	case existing != nil:
		merged = existing.Clone()
	}

	if merged == nil {
		return nil, 0
	}

	var effectiveNext int64
	if merged.CanAutoPollUpstream() {
		if merged.MaxExternalAttempts <= 0 {
			merged.MaxExternalAttempts = DefaultRecoveryMaxExternalAttempts
		}
		if merged.MaxLocalAttempts <= 0 {
			merged.MaxLocalAttempts = DefaultRecoveryMaxLocalAttempts
		}
		if merged.DeadlineAtS <= 0 && updatedAt > 0 {
			merged.DeadlineAtS = updatedAt + int64(DefaultRecoveryMaxWindow.Seconds())
		}
		if nextAtS > 0 {
			effectiveNext = nextAtS
		} else if updatedAt > 0 {
			effectiveNext = updatedAt
		}
	} else if merged.LocalRepairNeeded {
		if merged.MaxLocalAttempts <= 0 {
			merged.MaxLocalAttempts = DefaultRecoveryMaxLocalAttempts
		}
		if nextAtS > 0 {
			effectiveNext = nextAtS
		} else if updatedAt > 0 {
			effectiveNext = updatedAt
		}
	}
	return merged, effectiveNext
}

func hasStrictStringSlicePrefix(full, prefix []string) bool {
	if len(full) <= len(prefix) {
		return false
	}
	for i := range prefix {
		if strings.TrimSpace(full[i]) != strings.TrimSpace(prefix[i]) {
			return false
		}
	}
	return true
}

// applyRecoveredViaMetadata 在跃迁至 result_saved 时记录恢复来源并清除待本地修复标记。
func applyRecoveredViaMetadata(existing *RecoveryMetadata, recoveredVia string) *RecoveryMetadata {
	via := strings.TrimSpace(recoveredVia)
	if existing == nil && via == "" {
		return nil
	}
	var next *RecoveryMetadata
	if existing != nil {
		next = existing.Clone()
	} else {
		next = &RecoveryMetadata{
			Version: RecoverySchemaVersion,
			Mode:    RecoveryModeLocalOnly,
		}
	}
	if via != "" {
		next.RecoveredVia = via
	}
	next.LocalRepairNeeded = false
	return next
}

// ExecutionStore 维护图片任务的原子持久化账本（兼容 data/image_tasks.json 的 {"tasks": [...]} 顶层结构以联动备份恢复）。
type ExecutionStore struct {
	path    string
	writeFn func(ctx context.Context, path string, records []ExecutionRecord) error

	mu             sync.Mutex
	loaded         bool
	byTaskID       map[string]ExecutionRecord
	taskIDByScope  map[string]string
	inFlightScopes map[string]string // internalScopeKey -> fingerprint（覆盖选号/代理解析至落盘前窗口）
	settlingTasks  map[string]bool   // taskID -> true（保证 result_saved -> succeeded 并发唯一获胜）
	unavailableErr error
}

// NewExecutionStore 创建图片执行状态与幂等持久化账本。path 为空时以纯内存模式运行。
func NewExecutionStore(path string) (*ExecutionStore, error) {
	s := &ExecutionStore{
		path:           strings.TrimSpace(path),
		byTaskID:       make(map[string]ExecutionRecord),
		taskIDByScope:  make(map[string]string),
		inFlightScopes: make(map[string]string),
		settlingTasks:  make(map[string]bool),
	}
	if s.path != "" {
		if _, err := s.ensureLoaded(); err != nil {
			return nil, err
		}
	} else {
		s.loaded = true
	}
	return s, nil
}

// Path 返回持久化文件路径（纯内存模式为空串）。
func (s *ExecutionStore) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// PublicScopeKey 生成规范展示用的来源隔离幂等定位键：`CallerKind:CallerID:IdempotencyKey`。
func PublicScopeKey(callerKind CallerKind, callerID, idempotencyKey string) string {
	idem := strings.TrimSpace(idempotencyKey)
	if idem == "" {
		return ""
	}
	return string(callerKind) + ":" + strings.TrimSpace(callerID) + ":" + idem
}

// internalScopeKey 使用带长度前缀的无歧义编码，防止 CallerID 含冒号时发生跨主体拼接碰撞。
func internalScopeKey(callerKind CallerKind, callerID, idempotencyKey string) string {
	idem := strings.TrimSpace(idempotencyKey)
	if idem == "" {
		return ""
	}
	cid := strings.TrimSpace(callerID)
	return fmt.Sprintf("%s|%d:%s|%d:%s", callerKind, len(cid), cid, len(idem), idem)
}

func (s *ExecutionStore) ensureLoaded() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureLoadedLocked()
}

func (s *ExecutionStore) ensureLoadedLocked() (degraded bool, err error) {
	if s.unavailableErr != nil {
		return false, fmt.Errorf("execution store unavailable: %w", s.unavailableErr)
	}
	if s.path == "" {
		s.loaded = true
		return false, nil
	}
	records, exists, status, err := readExecutionSnapshot(s.path)
	if err != nil {
		s.unavailableErr = err
		return false, err
	}
	s.loaded = true
	if !exists {
		s.rebuildIndexLocked(nil)
		return false, nil
	}
	s.rebuildIndexLocked(records)
	return status.Recovered, nil
}

func (s *ExecutionStore) rebuildIndexLocked(records []ExecutionRecord) {
	s.byTaskID = make(map[string]ExecutionRecord, len(records))
	s.taskIDByScope = make(map[string]string, len(records))
	// 按 UpdatedAt / CreatedAt 升序写入索引，使同 scope 后写入的最新记录生效。
	ordered := append([]ExecutionRecord(nil), records...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].UpdatedAt != ordered[j].UpdatedAt {
			return ordered[i].UpdatedAt < ordered[j].UpdatedAt
		}
		if ordered[i].CreatedAt != ordered[j].CreatedAt {
			return ordered[i].CreatedAt < ordered[j].CreatedAt
		}
		return ordered[i].TaskID < ordered[j].TaskID
	})
	for _, rec := range ordered {
		if strings.TrimSpace(rec.TaskID) == "" {
			continue
		}
		cleaned := sanitizeExecutionRecord(rec)
		if cleaned.Version == 0 {
			cleaned.Version = 1
		}
		s.byTaskID[cleaned.TaskID] = cleaned
		if iKey := internalScopeKey(cleaned.CallerKind, cleaned.CallerID, cleaned.IdempotencyKey); iKey != "" {
			s.taskIDByScope[iKey] = cleaned.TaskID
		}
	}
}

// AcquireIdempotencyGate 在互斥锁内原子检查持久化幂等账本与进程内并发飞途表：
//   - 若命中已有持久化记录：校验 Fingerprint（不一致返回 fpConflict=true，一致返回 existing 副本）；
//   - 若命中正在选号/出站前的并发同键请求：校验 Fingerprint（不一致返回 fpConflict=true，一致返回 inFlightConflict=true）；
//   - 若未命中：原子登记进程内并发占位并返回幂等 release 闭包。
func (s *ExecutionStore) AcquireIdempotencyGate(
	callerKind CallerKind,
	callerID string,
	idempotencyKey string,
	fingerprint string,
) (existing *ExecutionRecord, inFlightConflict bool, fpConflict bool, release func(), err error) {
	noop := func() {}
	iKey := internalScopeKey(callerKind, callerID, idempotencyKey)
	if iKey == "" {
		return nil, false, false, noop, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.loaded {
		if _, loadErr := s.ensureLoadedLocked(); loadErr != nil {
			return nil, false, false, noop, loadErr
		}
	} else if s.unavailableErr != nil {
		return nil, false, false, noop, fmt.Errorf("execution store unavailable: %w", s.unavailableErr)
	}

	if taskID, ok := s.taskIDByScope[iKey]; ok {
		if rec, exists := s.byTaskID[taskID]; exists {
			if rec.CallerKind == callerKind && rec.CallerID == strings.TrimSpace(callerID) && rec.IdempotencyKey == strings.TrimSpace(idempotencyKey) {
				if rec.Fingerprint != fingerprint {
					return nil, false, true, noop, nil
				}
				copied := rec.clone()
				return &copied, false, false, noop, nil
			}
		}
	}

	if activeFP, active := s.inFlightScopes[iKey]; active {
		if activeFP != fingerprint {
			return nil, false, true, noop, nil
		}
		return nil, true, false, noop, nil
	}

	s.inFlightScopes[iKey] = fingerprint
	var once sync.Once
	rel := func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.inFlightScopes, iKey)
			s.mu.Unlock()
		})
	}
	return nil, false, false, rel, nil
}

// IsSettling 报告给定 taskID 当前是否正在由某个协程执行 result_saved -> succeeded 唯一结算。
func (s *ExecutionStore) IsSettling(taskID string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settlingTasks[strings.TrimSpace(taskID)]
}

// Get 按 TaskID 返回单条脱敏执行记录副本。
func (s *ExecutionStore) Get(taskID string) (ExecutionRecord, bool) {
	if s == nil {
		return ExecutionRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.byTaskID[strings.TrimSpace(taskID)]
	if !ok {
		return ExecutionRecord{}, false
	}
	return rec.clone(), true
}

// GetStrict 按 TaskID 返回单条脱敏执行记录副本，并显式区分底层存储不可用错误。
func (s *ExecutionStore) GetStrict(ctx context.Context, taskID string) (ExecutionRecord, bool, error) {
	if s == nil {
		return ExecutionRecord{}, false, errors.New("execution store unavailable: nil store")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return ExecutionRecord{}, false, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailableErr != nil {
		return ExecutionRecord{}, false, fmt.Errorf("execution store unavailable: %w", s.unavailableErr)
	}
	rec, ok := s.byTaskID[strings.TrimSpace(taskID)]
	if !ok {
		return ExecutionRecord{}, false, nil
	}
	return rec.clone(), true, nil
}

// ListByStatus 返回指定状态的全部执行记录副本（按 UpdatedAt 降序）。
func (s *ExecutionStore) ListByStatus(status ExecutionStatus) []ExecutionRecord {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ExecutionRecord, 0)
	for _, rec := range s.byTaskID {
		if rec.Status == status {
			out = append(out, rec.clone())
		}
	}
	sortExecutionRecordsDesc(out)
	return out
}

// SaveSubmitting 在发起渠道出站调用前原子持久化 submitting 状态记录。
func (s *ExecutionStore) SaveSubmitting(ctx context.Context, rec ExecutionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkWritableLocked(ctx); err != nil {
		return err
	}
	rec.Status = ExecStatusSubmitting
	if rec.Version == 0 {
		rec.Version = 1
	}
	rec.RecoveryNextAtS = 0
	cleaned := sanitizeExecutionRecord(rec)
	if cleaned.TaskID == "" {
		return errors.New("execution store: task_id is required")
	}
	return s.upsertAndPersistLocked(ctx, cleaned)
}

// SaveAcceptanceCheckpoint 在 submitting 状态下保存上游受理检查点，不激活后台调度（recovery_next_at_s=0）并推进 version。
func (s *ExecutionStore) SaveAcceptanceCheckpoint(ctx context.Context, taskID string, meta RecoveryMetadata, updatedAt int64) error {
	if _, err := EncodeRecoveryMetadata(&meta); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkWritableLocked(ctx); err != nil {
		return err
	}
	id := strings.TrimSpace(taskID)
	rec, ok := s.byTaskID[id]
	if !ok || rec.Status != ExecStatusSubmitting {
		return fmt.Errorf("execution store: task %q is not submitting", id)
	}
	cp := meta.Clone()
	if cp.Version == 0 {
		cp.Version = RecoverySchemaVersion
	}
	rec.Recovery = cp
	rec.RecoveryNextAtS = 0
	if updatedAt > 0 {
		rec.UpdatedAt = updatedAt
	}
	rec.Version++
	cleaned := sanitizeExecutionRecord(rec)
	return s.upsertAndPersistLocked(ctx, cleaned)
}

// TransitionToPendingVerification 将处于 submitting 的任务原子转换为 pending_verification。
func (s *ExecutionStore) TransitionToPendingVerification(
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

// TransitionToPendingWithRecovery 将处于 submitting 的任务原子转换为 pending_verification，
// 保留先前落盘的可信受理检查点并按能力设定 recovery_next_at_s。
func (s *ExecutionStore) TransitionToPendingWithRecovery(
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
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkWritableLocked(ctx); err != nil {
		return ExecutionRecord{}, false, err
	}
	rec, ok := s.byTaskID[strings.TrimSpace(taskID)]
	if !ok || rec.Status != ExecStatusSubmitting {
		return ExecutionRecord{}, false, nil
	}
	rec.Status = ExecStatusPendingVerification
	if strings.TrimSpace(upstreamID) != "" {
		rec.UpstreamID = strings.TrimSpace(upstreamID)
	}
	if outboundCount > 0 {
		rec.OutboundCount = outboundCount
	}
	rec.ErrorHTTPStatus = 502
	rec.ErrorCode = ErrCodeVerificationPending
	rec.ErrorType = ErrTypeServer
	rec.ErrorMessage = sanitizePublicErrorMessage(reason)
	if elapsedMS >= 0 {
		rec.ElapsedMS = elapsedMS
	}
	if updatedAt > 0 {
		rec.UpdatedAt = updatedAt
	}
	mergedMeta, effNext := mergeRecoveryOnPending(rec.Recovery, meta, nextAtS, rec.UpdatedAt)
	if mergedMeta != nil {
		if _, err := EncodeRecoveryMetadata(mergedMeta); err != nil {
			return ExecutionRecord{}, false, err
		}
	}
	rec.Recovery = mergedMeta
	rec.RecoveryNextAtS = effNext
	rec.Version++
	cleaned := sanitizeExecutionRecord(rec)
	if err := s.upsertAndPersistLocked(ctx, cleaned); err != nil {
		return ExecutionRecord{}, false, err
	}
	return cleaned.clone(), true, nil
}

// TransitionToFailed 将处于 submitting 或 pending_verification 的任务原子转换为 failed 终态。
func (s *ExecutionStore) TransitionToFailed(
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

// TransitionToFailedConditional 在可选并发条件 CAS 下将任务推进至 failed 终态并清零 recovery_next_at_s。
func (s *ExecutionStore) TransitionToFailedConditional(
	ctx context.Context,
	taskID string,
	cond *ResolutionCondition,
	svcErr *ServiceError,
	upstreamID string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
) (ExecutionRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkWritableLocked(ctx); err != nil {
		return ExecutionRecord{}, false, err
	}
	rec, ok := s.byTaskID[strings.TrimSpace(taskID)]
	if !ok {
		return ExecutionRecord{}, false, nil
	}
	if cond != nil && cond.RequireCondition {
		if cond.Source != PendingSourceImageTask || rec.Status != ExecStatusPendingVerification {
			return ExecutionRecord{}, false, nil
		}
		if rec.Version != cond.ExpectedVersion {
			return ExecutionRecord{}, false, nil
		}
		if cond.CallerKind != "" && (rec.CallerKind != cond.CallerKind || rec.CallerID != cond.CallerID) {
			return ExecutionRecord{}, false, nil
		}
		if rec.UsageRecorded {
			return ExecutionRecord{}, false, nil
		}
	} else if rec.Status != ExecStatusSubmitting && rec.Status != ExecStatusPendingVerification {
		return ExecutionRecord{}, false, nil
	}
	rec.Status = ExecStatusFailed
	rec.RecoveryNextAtS = 0
	if rec.Recovery != nil {
		cp := rec.Recovery.Clone()
		cp.LocalRepairNeeded = false
		rec.Recovery = cp
	}
	if strings.TrimSpace(upstreamID) != "" {
		rec.UpstreamID = strings.TrimSpace(upstreamID)
	}
	if outboundCount >= 0 {
		rec.OutboundCount = outboundCount
	}
	if svcErr != nil {
		rec.ErrorHTTPStatus = svcErr.HTTPStatus
		rec.ErrorCode = svcErr.Code
		rec.ErrorType = svcErr.Type
		rec.ErrorMessage = sanitizePublicErrorMessage(svcErr.Message)
		rec.RetryAfterSecs = svcErr.RetryAfterSecs
	}
	if elapsedMS >= 0 {
		rec.ElapsedMS = elapsedMS
	}
	if updatedAt > 0 {
		rec.UpdatedAt = updatedAt
	}
	rec.Version++
	cleaned := sanitizeExecutionRecord(rec)
	if err := s.upsertAndPersistLocked(ctx, cleaned); err != nil {
		return ExecutionRecord{}, false, err
	}
	return cleaned.clone(), true, nil
}

// TransitionToResultSaved 在输出图片全部落盘 Gallery 后，将任务原子推进到 result_saved。
func (s *ExecutionStore) TransitionToResultSaved(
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

// TransitionToResultSavedConditional 在可选并发条件 CAS 下推进任务至 result_saved，清零 recovery_next_at_s 并记录恢复来源。
func (s *ExecutionStore) TransitionToResultSavedConditional(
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
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkWritableLocked(ctx); err != nil {
		return ExecutionRecord{}, false, err
	}
	rec, ok := s.byTaskID[strings.TrimSpace(taskID)]
	if !ok {
		return ExecutionRecord{}, false, nil
	}
	if cond != nil && cond.RequireCondition {
		if cond.Source != PendingSourceImageTask || rec.Status != ExecStatusPendingVerification {
			return ExecutionRecord{}, false, nil
		}
		if rec.Version != cond.ExpectedVersion {
			return ExecutionRecord{}, false, nil
		}
		if cond.CallerKind != "" && (rec.CallerKind != cond.CallerKind || rec.CallerID != cond.CallerID) {
			return ExecutionRecord{}, false, nil
		}
	} else if rec.Status != ExecStatusSubmitting && rec.Status != ExecStatusPendingVerification {
		return ExecutionRecord{}, false, nil
	}
	rec.Status = ExecStatusResultSaved
	rec.SavedImages = append([]SavedImageRef(nil), saved...)
	rec.SucceededCount = len(saved)
	rec.RecoveryNextAtS = 0
	rec.Recovery = applyRecoveredViaMetadata(rec.Recovery, recoveredVia)
	if outboundCount > 0 {
		rec.OutboundCount = outboundCount
	}
	if strings.TrimSpace(upstreamID) != "" {
		rec.UpstreamID = strings.TrimSpace(upstreamID)
	}
	rec.ErrorHTTPStatus = 0
	rec.ErrorCode = ""
	rec.ErrorType = ""
	rec.ErrorMessage = ""
	rec.RetryAfterSecs = 0
	if elapsedMS >= 0 {
		rec.ElapsedMS = elapsedMS
	}
	if updatedAt > 0 {
		rec.UpdatedAt = updatedAt
	}
	rec.Version++
	cleaned := sanitizeExecutionRecord(rec)
	if err := s.upsertAndPersistLocked(ctx, cleaned); err != nil {
		return ExecutionRecord{}, false, err
	}
	return cleaned.clone(), true, nil
}

// TryClaimSettlement 尝试唯一抢占一条处于 result_saved 状态的任务以执行终态记账。
// 并发调用下严格保证最多一个调用方拿到 claimed=true。
func (s *ExecutionStore) TryClaimSettlement(taskID string) (rec ExecutionRecord, release func(), claimed bool) {
	noop := func() {}
	id := strings.TrimSpace(taskID)
	if s == nil || id == "" {
		return ExecutionRecord{}, noop, false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	existing, ok := s.byTaskID[id]
	if !ok || existing.Status != ExecStatusResultSaved || s.settlingTasks[id] {
		return ExecutionRecord{}, noop, false
	}
	s.settlingTasks[id] = true
	var once sync.Once
	rel := func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.settlingTasks, id)
			s.mu.Unlock()
		})
	}
	return existing.clone(), rel, true
}

// CompleteSettlementCAS 执行 result_saved -> succeeded 的条件状态跃迁（CAS）并原子持久化。
// 只有当前状态仍为 result_saved 时才返回 won=true。
func (s *ExecutionStore) CompleteSettlementCAS(ctx context.Context, taskID string, updatedAt int64) (ExecutionRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkWritableLocked(ctx); err != nil {
		return ExecutionRecord{}, false, err
	}
	id := strings.TrimSpace(taskID)
	rec, ok := s.byTaskID[id]
	if !ok || rec.Status != ExecStatusResultSaved {
		return ExecutionRecord{}, false, nil
	}
	rec.Status = ExecStatusSucceeded
	rec.UsageRecorded = true
	rec.RecoveryNextAtS = 0
	if updatedAt > 0 {
		rec.UpdatedAt = updatedAt
	}
	rec.Version++
	cleaned := sanitizeExecutionRecord(rec)
	if err := s.upsertAndPersistLocked(ctx, cleaned); err != nil {
		return ExecutionRecord{}, false, err
	}
	return cleaned.clone(), true, nil
}

// DeletePendingForRetry 在管理员人工确认上游未受理且允许原幂等键重试时，原子移除挂起记录。
func (s *ExecutionStore) DeletePendingForRetry(ctx context.Context, taskID string) (bool, error) {
	return s.DeletePendingForRetryConditional(ctx, taskID, nil)
}

// DeletePendingForRetryConditional 在可选并发条件 CAS 下原子移除 pending_verification 记录以允许重试。
func (s *ExecutionStore) DeletePendingForRetryConditional(ctx context.Context, taskID string, cond *ResolutionCondition) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkWritableLocked(ctx); err != nil {
		return false, err
	}
	id := strings.TrimSpace(taskID)
	rec, ok := s.byTaskID[id]
	if !ok || rec.Status != ExecStatusPendingVerification {
		return false, nil
	}
	if cond != nil && cond.RequireCondition {
		if cond.Source != PendingSourceImageTask || rec.Version != cond.ExpectedVersion {
			return false, nil
		}
		if cond.CallerKind != "" && (rec.CallerKind != cond.CallerKind || rec.CallerID != cond.CallerID) {
			return false, nil
		}
		if rec.UsageRecorded {
			return false, nil
		}
	}

	prevByID := cloneTaskMap(s.byTaskID)
	prevByScope := cloneScopeMap(s.taskIDByScope)

	delete(s.byTaskID, id)
	if iKey := internalScopeKey(rec.CallerKind, rec.CallerID, rec.IdempotencyKey); iKey != "" {
		if s.taskIDByScope[iKey] == id {
			delete(s.taskIDByScope, iKey)
		}
	}
	if err := s.persistCurrentLocked(ctx); err != nil {
		s.byTaskID = prevByID
		s.taskIDByScope = prevByScope
		return false, err
	}
	return true, nil
}

// ClaimDueRecoveryTasks 选出到期待恢复的 pending_verification 任务（recovery_next_at_s > 0 && <= nowUnix）。
func (s *ExecutionStore) ClaimDueRecoveryTasks(ctx context.Context, nowUnix int64, limit int) ([]ExecutionRecord, error) {
	if s == nil {
		return nil, errors.New("execution store unavailable: nil store")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if limit <= 0 {
		limit = DefaultRecoveryBatchLimit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailableErr != nil {
		return nil, fmt.Errorf("execution store unavailable: %w", s.unavailableErr)
	}
	out := make([]ExecutionRecord, 0)
	for _, rec := range s.byTaskID {
		if rec.Status == ExecStatusPendingVerification && rec.RecoveryNextAtS > 0 && rec.RecoveryNextAtS <= nowUnix {
			out = append(out, rec.clone())
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].RecoveryNextAtS != out[j].RecoveryNextAtS {
			return out[i].RecoveryNextAtS < out[j].RecoveryNextAtS
		}
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].TaskID < out[j].TaskID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ListLocalRepairCandidates 有限量扫描 result_saved 与已过时 submitting 任务，用于本地修复兜底巡检。
func (s *ExecutionStore) ListLocalRepairCandidates(ctx context.Context, staleBeforeUnix int64, limit int) ([]ExecutionRecord, error) {
	if s == nil {
		return nil, errors.New("execution store unavailable: nil store")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if limit <= 0 {
		limit = DefaultRecoveryBatchLimit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unavailableErr != nil {
		return nil, fmt.Errorf("execution store unavailable: %w", s.unavailableErr)
	}
	var savedList, subList []ExecutionRecord
	for _, rec := range s.byTaskID {
		switch rec.Status {
		case ExecStatusResultSaved:
			savedList = append(savedList, rec.clone())
		case ExecStatusSubmitting:
			if rec.UpdatedAt <= staleBeforeUnix {
				subList = append(subList, rec.clone())
			}
		}
	}
	sortAsc := func(list []ExecutionRecord) {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].UpdatedAt != list[j].UpdatedAt {
				return list[i].UpdatedAt < list[j].UpdatedAt
			}
			return list[i].TaskID < list[j].TaskID
		})
	}
	sortAsc(savedList)
	sortAsc(subList)

	out := make([]ExecutionRecord, 0, limit)
	half := limit / 2
	if half < 1 {
		half = 1
	}
	takeSaved := len(savedList)
	if takeSaved > half {
		takeSaved = half
	}
	takeSub := len(subList)
	if takeSub > limit-takeSaved {
		takeSub = limit - takeSaved
	}
	out = append(out, savedList[:takeSaved]...)
	out = append(out, subList[:takeSub]...)
	if len(out) < limit && takeSaved < len(savedList) {
		rem := limit - len(out)
		if takeSaved+rem > len(savedList) {
			rem = len(savedList) - takeSaved
		}
		out = append(out, savedList[takeSaved:takeSaved+rem]...)
	}
	return out, nil
}

// ClaimExternalPollCAS 以乐观版本 CAS 领取一次外部上游回查租约（严禁提前清零 recovery_next_at_s）。
func (s *ExecutionStore) ClaimExternalPollCAS(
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

// UpdateRecoveryStateCAS 以乐观版本 CAS 更新 pending_verification 任务的恢复元数据与下次处理时间。
func (s *ExecutionStore) UpdateRecoveryStateCAS(
	ctx context.Context,
	taskID string,
	expectedVersion uint64,
	meta RecoveryMetadata,
	nextAtS int64,
	updatedAt int64,
) (ExecutionRecord, bool, error) {
	if _, err := EncodeRecoveryMetadata(&meta); err != nil {
		return ExecutionRecord{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkWritableLocked(ctx); err != nil {
		return ExecutionRecord{}, false, err
	}
	id := strings.TrimSpace(taskID)
	rec, ok := s.byTaskID[id]
	if !ok || rec.Status != ExecStatusPendingVerification || rec.Version != expectedVersion {
		return ExecutionRecord{}, false, nil
	}
	cp := meta.Clone()
	if cp.Version == 0 {
		cp.Version = RecoverySchemaVersion
	}
	rec.Recovery = cp
	rec.RecoveryNextAtS = nextAtS
	if updatedAt > 0 {
		rec.UpdatedAt = updatedAt
	}
	rec.Version++
	cleaned := sanitizeExecutionRecord(rec)
	if err := s.upsertAndPersistLocked(ctx, cleaned); err != nil {
		return ExecutionRecord{}, false, err
	}
	return cleaned.clone(), true, nil
}

// ReconcileIfDedupSettled 在纯内存/JSON 账本中无独立 jm_dedup_facts 表，始终返回 (false, nil)。
func (s *ExecutionStore) ReconcileIfDedupSettled(ctx context.Context, taskID string, nowUnix int64) (bool, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	return false, nil
}

// Reload 在服务启动恢复前从磁盘重新加载持久化账本（纯内存模式直接返回）。
func (s *ExecutionStore) Reload(ctx context.Context) (degraded bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.path == "" {
		s.loaded = true
		return false, nil
	}
	return s.ensureLoadedLocked()
}

// InspectAndConvertOnStartup 在服务启动时重载磁盘账本：
//   - 将遗留的 submitting 记录自动转为 pending_verification（绝不自动重发！）；
//   - 返回所有处于 result_saved 的记录列表供上层执行幂等去重用量补记并推进至 succeeded。
func (s *ExecutionStore) InspectAndConvertOnStartup(ctx context.Context, nowUnix int64) (
	loaded int,
	transitionedToPending int,
	resultSaved []ExecutionRecord,
	degraded bool,
	err error,
) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, nil, false, err
	}
	if s.path != "" {
		deg, loadErr := s.ensureLoadedLocked()
		if loadErr != nil {
			return 0, 0, nil, deg, loadErr
		}
		degraded = deg
	}

	loaded = len(s.byTaskID)
	prevByID := cloneTaskMap(s.byTaskID)
	changed := false

	for id, rec := range s.byTaskID {
		switch rec.Status {
		case ExecStatusSubmitting:
			rec.Status = ExecStatusPendingVerification
			rec.ErrorHTTPStatus = 502
			rec.ErrorCode = ErrCodeVerificationPending
			rec.ErrorType = ErrTypeServer
			rec.ErrorMessage = "service restarted while upstream submission was in progress; manual verification required"
			if nowUnix > 0 {
				rec.UpdatedAt = nowUnix
			}
			mergedMeta, effNext := mergeRecoveryOnPending(rec.Recovery, nil, nowUnix, rec.UpdatedAt)
			if mergedMeta != nil && mergedMeta.CanAutoPollUpstream() && mergedMeta.ReasonCode == "" {
				mergedMeta.ReasonCode = "startup_submitting_interrupted"
			}
			rec.Recovery = mergedMeta
			rec.RecoveryNextAtS = effNext
			rec.Version++
			s.byTaskID[id] = sanitizeExecutionRecord(rec)
			transitionedToPending++
			changed = true
		case ExecStatusResultSaved:
			resultSaved = append(resultSaved, rec.clone())
		}
	}

	if changed {
		if persistErr := s.persistCurrentLocked(ctx); persistErr != nil {
			s.byTaskID = prevByID
			return loaded, 0, nil, degraded, persistErr
		}
	}

	sortExecutionRecordsDesc(resultSaved)
	return loaded, transitionedToPending, resultSaved, degraded, nil
}

func (s *ExecutionStore) checkWritableLocked(ctx context.Context) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if s.unavailableErr != nil {
		return fmt.Errorf("execution store unavailable: %w", s.unavailableErr)
	}
	if !s.loaded && s.path != "" {
		if _, err := s.ensureLoadedLocked(); err != nil {
			return err
		}
	}
	return nil
}

func (s *ExecutionStore) upsertAndPersistLocked(ctx context.Context, rec ExecutionRecord) error {
	prevByID := cloneTaskMap(s.byTaskID)
	prevByScope := cloneScopeMap(s.taskIDByScope)

	s.byTaskID[rec.TaskID] = rec
	if iKey := internalScopeKey(rec.CallerKind, rec.CallerID, rec.IdempotencyKey); iKey != "" {
		s.taskIDByScope[iKey] = rec.TaskID
	}
	s.capTerminalRecordsLocked(MaxTerminalExecutionRecords)

	if err := s.persistCurrentLocked(ctx); err != nil {
		s.byTaskID = prevByID
		s.taskIDByScope = prevByScope
		return err
	}
	return nil
}

func (s *ExecutionStore) capTerminalRecordsLocked(limit int) {
	if limit <= 0 || len(s.byTaskID) <= limit {
		return
	}
	var terminals []ExecutionRecord
	for _, rec := range s.byTaskID {
		if rec.Status == ExecStatusSucceeded || rec.Status == ExecStatusFailed {
			terminals = append(terminals, rec)
		}
	}
	if len(terminals) <= limit {
		return
	}
	sortExecutionRecordsDesc(terminals)
	for _, drop := range terminals[limit:] {
		delete(s.byTaskID, drop.TaskID)
		if iKey := internalScopeKey(drop.CallerKind, drop.CallerID, drop.IdempotencyKey); iKey != "" {
			if s.taskIDByScope[iKey] == drop.TaskID {
				delete(s.taskIDByScope, iKey)
			}
		}
	}
}

func (s *ExecutionStore) persistCurrentLocked(ctx context.Context) error {
	if s.path == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	prevRecords, prevExists, _, readErr := readExecutionSnapshot(s.path)
	if readErr != nil {
		s.unavailableErr = readErr
		return readErr
	}

	next := make([]ExecutionRecord, 0, len(s.byTaskID))
	for _, rec := range s.byTaskID {
		next = append(next, rec.clone())
	}
	sortExecutionRecordsDesc(next)

	degraded := false
	if err := s.writeRecordsFile(ctx, s.path, next); err != nil {
		var backupErr *jsonio.BackupError
		if errors.As(err, &backupErr) {
			degraded = true
		} else {
			_ = s.restoreSnapshotLocked(prevRecords, prevExists)
			return fmt.Errorf("execution store write failed: %w", err)
		}
	}

	readback, rbErr := readExecutionPrimary(s.path)
	if rbErr != nil {
		if !degraded {
			_ = s.restoreSnapshotLocked(prevRecords, prevExists)
			return fmt.Errorf("execution store read-back failed: %w", rbErr)
		}
		s.unavailableErr = rbErr
		return rbErr
	}
	candSum, err1 := jsonio.Checksum(next)
	rbSum, err2 := jsonio.Checksum(readback)
	if err1 != nil || err2 != nil || candSum != rbSum {
		if !degraded {
			_ = s.restoreSnapshotLocked(prevRecords, prevExists)
			return errors.New("execution store read-back checksum mismatch")
		}
		s.unavailableErr = errors.New("execution store read-back checksum mismatch after degraded commit")
		return s.unavailableErr
	}
	return nil
}

func (s *ExecutionStore) restoreSnapshotLocked(prev []ExecutionRecord, prevExists bool) error {
	restoreCtx, cancel := context.WithTimeout(context.Background(), executionStoreRestoreWindow)
	defer cancel()
	if !prevExists {
		_ = os.Remove(s.path)
		_ = os.Remove(jsonio.BackupPath(s.path))
		return nil
	}
	err := writeExecutionAtomic(restoreCtx, s.path, prev)
	if err != nil {
		var backupErr *jsonio.BackupError
		if !errors.As(err, &backupErr) {
			s.unavailableErr = fmt.Errorf("execution store restore failed: %w", err)
			return err
		}
	}
	return nil
}

func (s *ExecutionStore) writeRecordsFile(ctx context.Context, path string, records []ExecutionRecord) error {
	if s.writeFn != nil {
		return s.writeFn(ctx, path, records)
	}
	return writeExecutionAtomic(ctx, path, records)
}

func writeExecutionAtomic(ctx context.Context, path string, records []ExecutionRecord) error {
	if records == nil {
		records = []ExecutionRecord{}
	}
	envelope := map[string]any{
		"format_version": ExecutionStoreFormatVersion,
		"tasks":          records,
	}
	return jsonio.WriteJSON(ctx, path, envelope, jsonio.WithBackup())
}

func readExecutionSnapshot(path string) ([]ExecutionRecord, bool, jsonio.ReadStatus, error) {
	var rawPayload any
	status, readErr := jsonio.ReadJSON(path, &rawPayload)
	if readErr == nil {
		recs, decErr := decodeExecutionEnvelope(rawPayload)
		if decErr == nil {
			return recs, true, status, nil
		}
		if status.Recovered {
			return nil, false, status, decErr
		}
		if bakRecs, ok, bakErr := readExecutionBackup(path); bakErr != nil {
			return nil, false, status, bakErr
		} else if ok {
			return bakRecs, true, jsonio.ReadStatus{Recovered: true, UsedBak: true, Path: jsonio.BackupPath(path), Primary: path}, nil
		}
		return nil, false, status, decErr
	}
	if jsonio.IsReadNotExist(readErr) {
		return nil, false, jsonio.ReadStatus{Primary: path}, nil
	}
	return nil, false, status, fmt.Errorf("execution store snapshot read failed: %w", readErr)
}

func readExecutionBackup(path string) ([]ExecutionRecord, bool, error) {
	raw, err := os.ReadFile(jsonio.BackupPath(path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var payload any
	if err := jsonio.Unmarshal(raw, &payload); err != nil {
		return nil, false, nil
	}
	recs, err := decodeExecutionEnvelope(payload)
	if err != nil {
		return nil, false, nil
	}
	return recs, true, nil
}

func readExecutionPrimary(path string) ([]ExecutionRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var payload any
	if err := jsonio.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return decodeExecutionEnvelopeRaw(payload)
}

func decodeExecutionEnvelope(payload any) ([]ExecutionRecord, error) {
	recs, err := decodeExecutionEnvelopeRaw(payload)
	if err != nil {
		return nil, err
	}
	for i := range recs {
		recs[i] = sanitizeExecutionRecord(recs[i])
	}
	return recs, nil
}

func decodeExecutionEnvelopeRaw(payload any) ([]ExecutionRecord, error) {
	var itemsRaw []any
	switch typed := payload.(type) {
	case []any:
		itemsRaw = typed
	case map[string]any:
		arr, ok := typed["tasks"].([]any)
		if !ok {
			return nil, errors.New("execution store: root object must contain tasks array")
		}
		itemsRaw = arr
	default:
		return nil, errors.New("execution store: invalid root JSON shape")
	}

	out := make([]ExecutionRecord, 0, len(itemsRaw))
	for _, item := range itemsRaw {
		obj, ok := item.(map[string]any)
		if !ok || obj == nil {
			continue
		}
		// 跳过不携带 task_id 的非 v2 记录，避免误解码空白条目。
		if strings.TrimSpace(asString(obj["task_id"])) == "" {
			continue
		}
		encoded, err := json.Marshal(obj)
		if err != nil {
			return nil, err
		}
		var rec ExecutionRecord
		if err := json.Unmarshal(encoded, &rec); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

func sanitizeExecutionRecord(rec ExecutionRecord) ExecutionRecord {
	rec.TaskID = strings.TrimSpace(rec.TaskID)
	rec.CallerID = strings.TrimSpace(rec.CallerID)
	rec.CallerName = sanitizePublicErrorMessage(strings.TrimSpace(rec.CallerName))
	rec.IdempotencyKey = strings.TrimSpace(rec.IdempotencyKey)
	rec.ScopeKey = PublicScopeKey(rec.CallerKind, rec.CallerID, rec.IdempotencyKey)
	rec.Fingerprint = strings.TrimSpace(rec.Fingerprint)
	rec.RequestID = strings.TrimSpace(rec.RequestID)
	rec.TraceID = strings.TrimSpace(rec.TraceID)
	rec.ChannelID = strings.ToLower(strings.TrimSpace(rec.ChannelID))
	rec.LineID = strings.ToLower(strings.TrimSpace(rec.LineID))
	rec.Model = strings.TrimSpace(rec.Model)
	rec.AccountID = safeOpaqueAccountID(rec.AccountID)
	rec.ProxySource = sanitizeProxySourceLabel(rec.ProxySource)
	rec.UpstreamID = sanitizePublicErrorMessage(strings.TrimSpace(rec.UpstreamID))
	rec.ErrorMessage = sanitizePublicErrorMessage(rec.ErrorMessage)
	return rec
}

func sortExecutionRecordsDesc(records []ExecutionRecord) {
	sort.SliceStable(records, func(i, j int) bool {
		if records[i].UpdatedAt != records[j].UpdatedAt {
			return records[i].UpdatedAt > records[j].UpdatedAt
		}
		if records[i].CreatedAt != records[j].CreatedAt {
			return records[i].CreatedAt > records[j].CreatedAt
		}
		return records[i].TaskID < records[j].TaskID
	})
}

func cloneTaskMap(in map[string]ExecutionRecord) map[string]ExecutionRecord {
	out := make(map[string]ExecutionRecord, len(in))
	for k, v := range in {
		out[k] = v.clone()
	}
	return out
}

func cloneScopeMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

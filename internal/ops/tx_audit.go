package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/storage"
)

// ErrAuditUnavailable 表示同事务或高影响写操作的审计持久化失败或存储不可用。
var ErrAuditUnavailable = storage.ErrAuditUnavailable

// ErrAuditIdempotencyConflict 表示同事务审计检测到幂等键冲突（应透传为 409 idempotency_conflict）。
var ErrAuditIdempotencyConflict = storage.ErrAuditIdempotencyConflict

// TxAuditDetail 是 SQL 仓储在同事务提交前向审计回调传递的脱敏目标与差异明细。
type TxAuditDetail = storage.TxAuditDetail

// TxAuditFunc 是带明细参数的同事务审计回调签名。
type TxAuditFunc = storage.TxAuditFunc

// TxAuditRecorder 是一次性同事务审计记录器（防重复触发、错误统一包装为 ErrAuditUnavailable）。
type TxAuditRecorder = storage.TxAuditRecorder

// WithTxAudit 将单笔 SQL 业务事务内的审计写入回调绑定到上下文（一次性防重，失败触发事务回滚）。
func WithTxAudit(ctx context.Context, fn func(tx *gorm.DB) error) context.Context {
	if fn == nil {
		if ctx == nil {
			return context.Background()
		}
		return ctx
	}
	next, _ := storage.WithTxAudit(ctx, func(tx *gorm.DB, _ storage.TxAuditDetail) error {
		return fn(tx)
	})
	return next
}

// WithTxAuditDetail 将接收脱敏业务明细的同事务审计回调绑定到上下文，并返回记录器供调用方核查是否已触发。
func WithTxAuditDetail(ctx context.Context, fn TxAuditFunc) (context.Context, *TxAuditRecorder) {
	return storage.WithTxAudit(ctx, fn)
}

// RunTxAudit 在 SQL 业务事务提交前触发上下文中绑定的审计记录器（未绑定时为空操作）。
func RunTxAudit(ctx context.Context, tx *gorm.DB, detail TxAuditDetail) error {
	return storage.RunTxAudit(ctx, tx, detail)
}

type excludeInterruptOpIDCtxKey struct{}

// WithExcludeInterruptOpID 标记某个正在驱动维护排空的操作 ID（如 backups.backup_restore），
// 防止维护排空阶段把自身误标为 paused_for_maintenance。
func WithExcludeInterruptOpID(ctx context.Context, opID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	id := strings.TrimSpace(opID)
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, excludeInterruptOpIDCtxKey{}, id)
}

func excludeInterruptOpIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(excludeInterruptOpIDCtxKey{}).(string)
	return strings.TrimSpace(id)
}

// BuildSyncTxAuditFunc 构造绑定到 Store 的同事务同步审计回调：
// 在业务仓储自己的 *gorm.DB 事务内读取当前 console_generation、合并业务脱敏明细并原子落盘，
// 若审计写入失败（或注入故障）则返回 ErrAuditUnavailable 促使整个业务事务回滚。
func (s *Store) BuildSyncTxAuditFunc(base SyncOperationInput) TxAuditFunc {
	return func(tx *gorm.DB, detail TxAuditDetail) error {
		if s == nil {
			return fmt.Errorf("%w: ops store is nil", ErrAuditUnavailable)
		}
		if err := s.ensureReady(); err != nil {
			return fmt.Errorf("%w: %v", ErrAuditUnavailable, err)
		}
		merged := mergeSyncInputWithTxDetail(base, detail)
		if err := s.checkRecordSyncFault(merged); err != nil {
			return fmt.Errorf("%w: %v", ErrAuditUnavailable, err)
		}
		gen, err := readConsoleGenerationTx(tx)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrAuditUnavailable, err)
		}
		if _, err := s.RecordSyncOperationTx(tx, gen, merged); err != nil {
			if errors.Is(err, ErrIdempotencyConflict) {
				return fmt.Errorf("%w: %w", storage.ErrAuditIdempotencyConflict, err)
			}
			return fmt.Errorf("%w: %v", ErrAuditUnavailable, err)
		}
		return nil
	}
}

func mergeSyncInputWithTxDetail(base SyncOperationInput, detail TxAuditDetail) SyncOperationInput {
	out := base
	if detail.SkipIdempotencyKey {
		// 与域仓储纯 no-op 语义一致：仍记录操作审计，但不占用 jm_admin_operations 的 idempotency_key_hash。
		out.IdempotencyKey = ""
	}
	if v := strings.TrimSpace(detail.TargetType); v != "" {
		out.TargetType = v
	}
	if v := strings.TrimSpace(detail.TargetID); v != "" {
		out.TargetID = v
	}
	if v := strings.TrimSpace(detail.TargetLabel); v != "" {
		out.TargetLabel = v
	}
	if v := strings.TrimSpace(detail.ScopeKind); v != "" {
		out.ScopeKind = v
	}
	if len(detail.Scope) > 0 {
		mergedScope := make(map[string]any, len(base.Scope)+len(detail.Scope))
		for k, v := range base.Scope {
			mergedScope[k] = v
		}
		for k, v := range detail.Scope {
			mergedScope[k] = v
		}
		out.Scope = mergedScope
	}
	if len(detail.Diff) > 0 {
		mergedDiff := make(map[string]any, len(base.Diff)+len(detail.Diff))
		for k, v := range base.Diff {
			mergedDiff[k] = v
		}
		for k, v := range detail.Diff {
			mergedDiff[k] = v
		}
		out.Diff = mergedDiff
	}
	if v := strings.TrimSpace(detail.Summary); v != "" {
		out.Summary = v
	}
	if v := strings.TrimSpace(detail.Status); v != "" {
		out.Status = v
	}
	if v := strings.TrimSpace(detail.ReasonCode); v != "" {
		out.ReasonCode = v
	}
	if out.Status == "" {
		out.Status = OpStatusSucceeded
	}
	if out.EventType == "" {
		out.EventType = "completed"
		if out.Status == OpStatusPartial {
			out.EventLevel = "warn"
		} else if out.EventLevel == "" {
			out.EventLevel = "info"
		}
		if out.EventMessage == "" {
			out.EventMessage = out.Summary
		}
	}
	return out
}

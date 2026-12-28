package media

import (
	"context"
	"errors"
	"fmt"
)

// ErrExecutionScopeConflict 表示数据库层幂等作用域唯一约束冲突（同调用方+同幂等键已存在）。
var ErrExecutionScopeConflict = errors.New("execution store: idempotency scope already exists")

// ExecutionScopeConflictError 描述在持久化提交意图时触发的幂等作用域冲突细节。
type ExecutionScopeConflictError struct {
	ScopeKey            string
	FingerprintMismatch bool
}

func (e *ExecutionScopeConflictError) Error() string {
	if e == nil {
		return ErrExecutionScopeConflict.Error()
	}
	if e.FingerprintMismatch {
		return fmt.Sprintf("execution store: idempotency scope %q already exists with a different fingerprint", e.ScopeKey)
	}
	return fmt.Sprintf("execution store: idempotency scope %q already exists", e.ScopeKey)
}

func (e *ExecutionScopeConflictError) Unwrap() error {
	return ErrExecutionScopeConflict
}

// ExecutionLedger 是 ImageService 依赖的图片任务持久化与幂等账本抽象端口。
// 既支持既有 JSON/内存账本（*ExecutionStore），也支持 P3 关系数据库账本（*SQLExecutionStore）。
type ExecutionLedger interface {
	AcquireIdempotencyGate(
		callerKind CallerKind,
		callerID string,
		idempotencyKey string,
		fingerprint string,
	) (existing *ExecutionRecord, inFlightConflict bool, fpConflict bool, release func(), err error)
	IsSettling(taskID string) bool
	Get(taskID string) (ExecutionRecord, bool)
	GetStrict(ctx context.Context, taskID string) (ExecutionRecord, bool, error)
	ListByStatus(status ExecutionStatus) []ExecutionRecord
	SaveSubmitting(ctx context.Context, rec ExecutionRecord) error
	SaveAcceptanceCheckpoint(ctx context.Context, taskID string, meta RecoveryMetadata, updatedAt int64) error
	TransitionToPendingVerification(
		ctx context.Context,
		taskID string,
		upstreamID string,
		reason string,
		outboundCount int,
		elapsedMS int64,
		updatedAt int64,
	) (ExecutionRecord, bool, error)
	TransitionToPendingWithRecovery(
		ctx context.Context,
		taskID string,
		upstreamID string,
		reason string,
		outboundCount int,
		elapsedMS int64,
		updatedAt int64,
		meta *RecoveryMetadata,
		nextAtS int64,
	) (ExecutionRecord, bool, error)
	TransitionToFailed(
		ctx context.Context,
		taskID string,
		svcErr *ServiceError,
		upstreamID string,
		outboundCount int,
		elapsedMS int64,
		updatedAt int64,
	) (ExecutionRecord, bool, error)
	TransitionToFailedConditional(
		ctx context.Context,
		taskID string,
		cond *ResolutionCondition,
		svcErr *ServiceError,
		upstreamID string,
		outboundCount int,
		elapsedMS int64,
		updatedAt int64,
	) (ExecutionRecord, bool, error)
	TransitionToResultSaved(
		ctx context.Context,
		taskID string,
		saved []SavedImageRef,
		upstreamID string,
		outboundCount int,
		elapsedMS int64,
		updatedAt int64,
	) (ExecutionRecord, bool, error)
	TransitionToResultSavedConditional(
		ctx context.Context,
		taskID string,
		cond *ResolutionCondition,
		saved []SavedImageRef,
		upstreamID string,
		outboundCount int,
		elapsedMS int64,
		updatedAt int64,
		recoveredVia string,
	) (ExecutionRecord, bool, error)
	TryClaimSettlement(taskID string) (rec ExecutionRecord, release func(), claimed bool)
	CompleteSettlementCAS(ctx context.Context, taskID string, updatedAt int64) (ExecutionRecord, bool, error)
	DeletePendingForRetry(ctx context.Context, taskID string) (bool, error)
	DeletePendingForRetryConditional(ctx context.Context, taskID string, cond *ResolutionCondition) (bool, error)
	ClaimDueRecoveryTasks(ctx context.Context, nowUnix int64, limit int) ([]ExecutionRecord, error)
	ListLocalRepairCandidates(ctx context.Context, staleBeforeUnix int64, limit int) ([]ExecutionRecord, error)
	ClaimExternalPollCAS(
		ctx context.Context,
		taskID string,
		expectedVersion uint64,
		nextMeta RecoveryMetadata,
		leaseUntilS int64,
		updatedAt int64,
	) (ExecutionRecord, bool, error)
	UpdateRecoveryStateCAS(
		ctx context.Context,
		taskID string,
		expectedVersion uint64,
		meta RecoveryMetadata,
		nextAtS int64,
		updatedAt int64,
	) (ExecutionRecord, bool, error)
	ReconcileIfDedupSettled(ctx context.Context, taskID string, nowUnix int64) (bool, error)
	Reload(ctx context.Context) (degraded bool, err error)
	InspectAndConvertOnStartup(ctx context.Context, nowUnix int64) (
		loaded int,
		transitionedToPending int,
		resultSaved []ExecutionRecord,
		degraded bool,
		err error,
	)
}

var _ ExecutionLedger = (*ExecutionStore)(nil)

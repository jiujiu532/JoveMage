package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"gorm.io/gorm"
)

// ErrAuditUnavailable 表示同事务管理员操作审计写入失败或审计存储不可用，
// 用于触发业务事务整体回滚并向 HTTP 层显式返回 503 audit_unavailable。
var ErrAuditUnavailable = errors.New("audit unavailable")

// ErrAuditIdempotencyConflict 表示同事务管理员操作审计检测到幂等键与请求指纹或动作冲突，
// 用于触发业务事务整体回滚并向 HTTP 层显式返回 409 idempotency_conflict（绝不误报为 503 audit_unavailable）。
var ErrAuditIdempotencyConflict = errors.New("storage: audit idempotency conflict")

// TxAuditDetail 描述 SQL 仓储在单笔业务事务提交前向审计回调补充的脱敏目标快照与变更摘要。
// 严禁在任意字段中写入凭据明文、密钥散列、代理密码、提示词或图片二进制。
type TxAuditDetail struct {
	TargetType         string
	TargetID           string
	TargetLabel        string
	ScopeKind          string
	Scope              map[string]any
	Diff               map[string]any
	Summary            string
	Status             string
	ReasonCode         string
	SkipIdempotencyKey bool
}

// TxAuditFunc 在业务 SQL 事务提交前于同一 *gorm.DB 事务内写入管理员操作审计行。
type TxAuditFunc func(tx *gorm.DB, detail TxAuditDetail) error

// TxAuditRecorder 保证同一次请求上下文中的同事务审计回调至多执行一次，
// 从结构上防止重试或嵌套调用导致重复计数，同时将任何写错包装为 ErrAuditUnavailable 促使事务回滚。
type TxAuditRecorder struct {
	once   sync.Once
	fn     TxAuditFunc
	err    error
	called atomic.Bool
}

// NewTxAuditRecorder 构造一次性同事务审计记录器。
func NewTxAuditRecorder(fn TxAuditFunc) *TxAuditRecorder {
	if fn == nil {
		return nil
	}
	return &TxAuditRecorder{fn: fn}
}

// Record 在当前 SQL 事务内执行一次审计写入；重复调用安全返回首次结果而不双写。
func (r *TxAuditRecorder) Record(tx *gorm.DB, detail TxAuditDetail) error {
	if r == nil || r.fn == nil {
		return nil
	}
	r.once.Do(func() {
		r.called.Store(true)
		if tx == nil {
			r.err = fmt.Errorf("%w: nil database transaction", ErrAuditUnavailable)
			return
		}
		if err := r.fn(tx, detail); err != nil {
			switch {
			case errors.Is(err, ErrAuditIdempotencyConflict):
				r.err = err
			case errors.Is(err, ErrAuditUnavailable):
				r.err = err
			default:
				r.err = fmt.Errorf("%w: %v", ErrAuditUnavailable, err)
			}
		}
	})
	return r.err
}

// Called 报告该记录器是否已在某笔 SQL 写事务内被触发。
func (r *TxAuditRecorder) Called() bool {
	if r == nil {
		return false
	}
	return r.called.Load()
}

type txAuditCtxKey struct{}

// WithTxAuditRecorder 将一次性同事务审计记录器绑定到上下文，仅由管理员 HTTP 写入口调用。
// 后台自动维护任务与异步账号作业引擎不会绑定该上下文，从而从结构上杜绝伪造或双写审计。
func WithTxAuditRecorder(ctx context.Context, rec *TxAuditRecorder) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if rec == nil {
		return ctx
	}
	return context.WithValue(ctx, txAuditCtxKey{}, rec)
}

// WithTxAudit 将同事务审计回调包装为一次性记录器并绑定到上下文。
func WithTxAudit(ctx context.Context, fn TxAuditFunc) (context.Context, *TxAuditRecorder) {
	rec := NewTxAuditRecorder(fn)
	return WithTxAuditRecorder(ctx, rec), rec
}

// TxAuditFromContext 从上下文读取同事务审计记录器；未绑定时返回 nil。
func TxAuditFromContext(ctx context.Context) *TxAuditRecorder {
	if ctx == nil {
		return nil
	}
	rec, _ := ctx.Value(txAuditCtxKey{}).(*TxAuditRecorder)
	return rec
}

// RunTxAudit 在 SQL 仓储单笔业务事务提交前显式触发同事务审计写入。
// 若上下文未绑定审计记录器（例如异步批作业或后台维护任务），本函数为空操作直接返回 nil。
func RunTxAudit(ctx context.Context, tx *gorm.DB, detail TxAuditDetail) error {
	rec := TxAuditFromContext(ctx)
	if rec == nil {
		return nil
	}
	return rec.Record(tx, detail)
}

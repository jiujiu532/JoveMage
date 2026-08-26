package storage

import (
	"context"
	"errors"

	"github.com/jiujiu532/jovemage/internal/state"
)

// OwnedWriter 把 JSONWriter 与 state.WriterOwner 门控组合：Save* 只在 owner 为
// active+go 时执行，inactive/draining/rollback 一律拒绝（返回 *state.WriteDeniedError）。
// 回调在 owner 的 mutex 临界区内执行，因此并发 Rollback 会等待写入完成。
// JSONWriter 现有接口保持不变；OwnedWriter 是切换后的安全写入入口。
type OwnedWriter struct {
	inner Writer
	owner *state.WriterOwner
}

// NewOwnedWriter 返回由 owner 门控的写入器。inner 通常为 *JSONWriter。
func NewOwnedWriter(inner Writer, owner *state.WriterOwner) *OwnedWriter {
	return &OwnedWriter{inner: inner, owner: owner}
}

// SaveAccounts 仅在 owner 为 active+go 时写入 accounts.json 纯 list。
func (w *OwnedWriter) SaveAccounts(ctx context.Context, accounts []map[string]any) error {
	return w.write(ctx, func(ctx context.Context) error {
		return w.inner.SaveAccounts(ctx, accounts)
	})
}

// SaveAuthKeys 仅在 owner 为 active+go 时写入 auth_keys.json 的 {"items":[...]}。
func (w *OwnedWriter) SaveAuthKeys(ctx context.Context, keys []map[string]any) error {
	return w.write(ctx, func(ctx context.Context) error {
		return w.inner.SaveAuthKeys(ctx, keys)
	})
}

// SaveChannelUsage 仅在 owner 为 active+go 时写入 channel_usage.json 纯 list。
func (w *OwnedWriter) SaveChannelUsage(ctx context.Context, usage []map[string]any) error {
	return w.write(ctx, func(ctx context.Context) error {
		return w.inner.SaveChannelUsage(ctx, usage)
	})
}

func (w *OwnedWriter) write(ctx context.Context, fn func(context.Context) error) error {
	if w == nil {
		return errors.New("storage: nil OwnedWriter")
	}
	if w.inner == nil {
		return errors.New("storage: OwnedWriter requires inner Writer")
	}
	if w.owner == nil {
		return errors.New("storage: OwnedWriter requires owner")
	}
	return w.owner.WithWriteContext(ctx, fn)
}

var _ Writer = (*OwnedWriter)(nil)

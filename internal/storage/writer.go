package storage

import (
	"context"
	"errors"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

// Writer 是 accounts / auth_keys / channel_usage 的 JSON 写入端口。它只负责
// 兼容 Python 的文件形状与原子写，不包含账号/渠道业务逻辑，也不接管 owner
// 判定 —— owner 状态由 internal/state 管理，本端口在切换确认后才被调用。
// ctx 取消检查由 jsonio.WriteJSON 在写入前/替换前统一处理，这里不再重复。
type Writer interface {
	SaveAccounts(ctx context.Context, accounts []map[string]any) error
	SaveAuthKeys(ctx context.Context, keys []map[string]any) error
	SaveChannelUsage(ctx context.Context, usage []map[string]any) error
}

// JSONWriter 与 JSONReader 共享 resolveJSONPaths，确保读写目标文件一致。
// 每次写入都带 `.bak` 恢复副本。
type JSONWriter struct {
	accountsPath string
	authKeysPath string
	usagePath    string
}

// NewJSONWriter 按 JSONOptions/DataDir 解析目标路径，行为与 NewJSONReader 一致。
func NewJSONWriter(opts JSONOptions) *JSONWriter {
	paths := resolveJSONPaths(opts)
	return &JSONWriter{
		accountsPath: paths.accounts,
		authKeysPath: paths.authKeys,
		usagePath:    paths.usage,
	}
}

// SaveAccounts 写 Python 兼容的纯 list（accounts.json 不是 {items:...}）。
func (w *JSONWriter) SaveAccounts(ctx context.Context, accounts []map[string]any) error {
	if w == nil {
		return errors.New("storage: nil JSONWriter")
	}
	return jsonio.WriteJSON(ctx, w.accountsPath, orEmptyList(accounts), jsonio.WithBackup())
}

// SaveAuthKeys 写 Python 兼容的 {"items":[...]} 形状。
func (w *JSONWriter) SaveAuthKeys(ctx context.Context, keys []map[string]any) error {
	if w == nil {
		return errors.New("storage: nil JSONWriter")
	}
	return jsonio.WriteJSON(ctx, w.authKeysPath, map[string]any{"items": orEmptyList(keys)}, jsonio.WithBackup())
}

// SaveChannelUsage 写 Python 兼容的纯 list。
func (w *JSONWriter) SaveChannelUsage(ctx context.Context, usage []map[string]any) error {
	if w == nil {
		return errors.New("storage: nil JSONWriter")
	}
	return jsonio.WriteJSON(ctx, w.usagePath, orEmptyList(usage), jsonio.WithBackup())
}

// Paths 返回三个目标文件路径（与 JSONReader 一致）。
func (w *JSONWriter) Paths() (accounts, authKeys, usage string) {
	if w == nil {
		return "", "", ""
	}
	return w.accountsPath, w.authKeysPath, w.usagePath
}

func orEmptyList(items []map[string]any) []map[string]any {
	if items == nil {
		return []map[string]any{}
	}
	return items
}

var _ Writer = (*JSONWriter)(nil)

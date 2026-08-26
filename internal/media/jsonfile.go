package media

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

// ReadJSONFile 读取 UTF-8 JSON；主文件损坏或缺失时回退到 `<path>.bak`。
func ReadJSONFile(path string, dest any) error {
	var last error
	for _, candidate := range []string{path, jsonio.BackupPath(path)} {
		raw, err := os.ReadFile(candidate)
		if err != nil {
			last = err
			continue
		}
		if err := json.Unmarshal(raw, dest); err != nil {
			last = err
			continue
		}
		return nil
	}
	if last == nil {
		return os.ErrNotExist
	}
	return last
}

// WriteJSONFile 经临时文件原子替换目标，并同步写入 `.bak` 恢复副本。
// 序列化保持原有 JSON 格式（MarshalIndent + 默认 HTML 转义），低层原子替换
// 委托给 jsonio，避免重复实现。
func WriteJSONFile(path string, value any) error {
	payload, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	fileOpts := jsonio.WriteFileOptions{}
	if err := jsonio.WriteFileAtomic(context.Background(), path, payload, fileOpts); err != nil {
		return err
	}
	return jsonio.WriteFileAtomic(context.Background(), jsonio.BackupPath(path), payload, fileOpts)
}

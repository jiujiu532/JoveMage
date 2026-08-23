package media

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
)

var jsonSeq atomic.Uint64

// ReadJSONFile 读取 UTF-8 JSON；主文件损坏或缺失时回退到 `<path>.bak`。
func ReadJSONFile(path string, dest any) error {
	var last error
	for _, candidate := range []string{path, backupPath(path)} {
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
func WriteJSONFile(path string, value any) error {
	payload, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := writeAtomic(path, payload); err != nil {
		return err
	}
	return writeAtomic(backupPath(path), payload)
}

func backupPath(path string) string {
	return path + ".bak"
}

func writeAtomic(path string, payload []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+filepath.Base(path)+"."+strconv.FormatUint(jsonSeq.Add(1), 10)+".tmp")
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(path)
		if err2 := os.Rename(tmp, path); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	return nil
}

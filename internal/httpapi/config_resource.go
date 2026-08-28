package httpapi

import (
	"path/filepath"
	"strings"

	"github.com/jiujiu532/jovemage/internal/config"
)

// configResource 返回配置写入共享资源键。Settings、Proxy 与 Account Groups
// 共同修改 config.json，必须共享同一锁；无路径的测试 Store 退回稳定逻辑键。
func configResource(store *config.Store, _ string) string {
	if store == nil {
		return "config.json"
	}
	path := strings.TrimSpace(store.Path())
	if path == "" {
		return "config.json"
	}
	if absolute, err := filepath.Abs(path); err == nil {
		return filepath.Clean(absolute)
	}
	return path
}

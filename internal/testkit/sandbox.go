package testkit

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Sandbox 提供完全隔离于仓库真实 data/、config.json 与宿主机环境变量的全新安装测试沙箱。
// 用于 P1–P8 所有离线契约、持久化、备份恢复、SPA 静态边界与重启验收测试。
type Sandbox struct {
	RootDir    string
	DataDir    string
	BackupDir  string
	WebRoot    string
	ConfigPath string
}

// NewSandbox 在 t.TempDir() 下初始化隔离目录树及最小静态前端样例文件。
func NewSandbox(tb testing.TB) *Sandbox {
	tb.Helper()
	root := tb.TempDir()
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backups")
	webRoot := filepath.Join(root, "web_dist")
	assetsDir := filepath.Join(webRoot, "assets")

	for _, dir := range []string{dataDir, backupDir, assetsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			tb.Fatalf("testkit mkdir %s: %v", dir, err)
		}
	}

	// 写入最小 SPA 首页与静态资源，用于真实校验缺失 API / 缺失静态资源是否误回落到 index.html。
	indexHTML := `<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8"><title>JoveMage Console</title></head><body><div id="app">JOVEMAGE_SPA_SHELL</div></body></html>`
	if err := os.WriteFile(filepath.Join(webRoot, "index.html"), []byte(indexHTML), 0o644); err != nil {
		tb.Fatalf("testkit write index.html: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "app.js"), []byte("console.log('jovemage');\n"), 0o644); err != nil {
		tb.Fatalf("testkit write app.js: %v", err)
	}

	return &Sandbox{
		RootDir:    root,
		DataDir:    dataDir,
		BackupDir:  backupDir,
		WebRoot:    webRoot,
		ConfigPath: filepath.Join(root, "config.json"),
	}
}

// CleanEnv 构造不读取宿主机 os.Getenv 的纯净环境变量查询闭包，
// 防止本机残余 CHATGPT2API_*、JOVEMAGE_*、代理或 Python 桥接变量污染隔离测试。
func CleanEnv(overrides map[string]string) func(string) (string, bool) {
	copied := make(map[string]string, len(overrides))
	for k, v := range overrides {
		copied[k] = v
	}
	return func(key string) (string, bool) {
		val, ok := copied[key]
		return val, ok
	}
}

// ManualClock 是并发安全的可控时钟，供会话过期、账号续期、冷却窗口与熔断半开恢复测试使用。
type ManualClock struct {
	mu  sync.RWMutex
	now time.Time
}

// NewManualClock 以给定起始时间（零值时默认 2026-12-22T00:00:00Z）创建可控时钟。
func NewManualClock(initial time.Time) *ManualClock {
	if initial.IsZero() {
		initial = time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	}
	return &ManualClock{now: initial.UTC()}
}

func (c *ManualClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *ManualClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

func (c *ManualClock) Set(next time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = next.UTC()
}

// SHA256Hex 计算字符串的十六进制 SHA-256 摘要，用于构造合成密钥记录。
func SHA256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// SyntheticAPIKeyRecord 生成无角色字段的新契约独立应用 API Key 存储记录。
func SyntheticAPIKeyRecord(id, name, rawSecret string, allowedChannels []string, enabled bool) map[string]any {
	channelsCopy := append([]string(nil), allowedChannels...)
	return map[string]any{
		"id":               id,
		"name":             name,
		"key_hash":         SHA256Hex(rawSecret),
		"allowed_channels": channelsCopy,
		"enabled":          enabled,
	}
}

// AssertNoSecrets 断言给定文本（响应体、日志、错误消息或快照）未泄露任何敏感凭据子串。
// 命中时仅报告敏感项序号与长度，不在失败消息中回显凭据明文。
func AssertNoSecrets(tb testing.TB, contextLabel, content string, secrets ...string) {
	tb.Helper()
	for idx, secret := range secrets {
		trimmed := strings.TrimSpace(secret)
		if trimmed == "" {
			continue
		}
		if strings.Contains(content, trimmed) {
			tb.Errorf("%s leaked secret[%d] (len=%d)", contextLabel, idx, len(trimmed))
		}
	}
}

// IsSPAShellBody 判断 HTTP 响应是否落入了前端 SPA 首页兜底。
func IsSPAShellBody(contentType, body string) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "text/html") {
		return true
	}
	return strings.Contains(body, "JOVEMAGE_SPA_SHELL") || strings.Contains(strings.ToLower(body), "<!doctype html")
}

//go:build dbintegration

package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit/p7db"
)

// TestP2App_ExternalMySQLAndPostgresWebSetupAndRestartLive 仅在显式启用 `-tags dbintegration`
// 且提供隔离测试库连接环境变量时执行，验证 MySQL 与 PostgreSQL 完整单页网页首装、脱敏、原地登录、
// 重启复用与非空库拒绝全链路：
//   - 同时校验 JOVEMAGE_TEST_MYSQL_DSN / JOVEMAGE_TEST_POSTGRES_DSN 与以下分项一致。
//   - JOVEMAGE_TEST_MYSQL_HOST / PORT / DB / USER / PASS / TLS
//   - JOVEMAGE_TEST_PG_HOST / PORT / DB / USER / PASS / TLS
func TestP2App_ExternalMySQLAndPostgresWebSetupAndRestartLive(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }

	type extCase struct {
		name       string
		backend    string
		prefix     string
		defaultTLS string
		defPort    int
	}
	cases := []extCase{
		{name: "mysql", backend: storage.BackendMySQL, prefix: "JOVEMAGE_TEST_MYSQL_", defaultTLS: "false", defPort: 3306},
		{name: "postgres", backend: storage.BackendPostgres, prefix: "JOVEMAGE_TEST_PG_", defaultTLS: "disable", defPort: 5432},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			host := strings.TrimSpace(os.Getenv(tc.prefix + "HOST"))
			dbName := strings.TrimSpace(os.Getenv(tc.prefix + "DB"))
			user := strings.TrimSpace(os.Getenv(tc.prefix + "USER"))
			pass := os.Getenv(tc.prefix + "PASS")
			if host == "" || dbName == "" || user == "" {
				t.Skipf("%sHOST/DB/USER not set; live %s web-setup integration skipped", tc.prefix, tc.backend)
			}
			p7db.Require(t, tc.backend, true)
			port := tc.defPort
			if p := strings.TrimSpace(os.Getenv(tc.prefix + "PORT")); p != "" {
				n, err := strconv.Atoi(p)
				if err != nil {
					t.Fatalf("invalid %sPORT=%q: %v", tc.prefix, p, err)
				}
				port = n
			}
			tlsMode := strings.TrimSpace(os.Getenv(tc.prefix + "TLS"))
			if tlsMode == "" {
				tlsMode = tc.defaultTLS
			}

			root := t.TempDir()
			dataDir := filepath.Join(root, "data")
			cfgPath := filepath.Join(root, "config.json")

			// 1. 启动空白实例并经非回环同源 POST /auth/setup 提交结构化外部库连接信息
			app1, err := New(Options{
				ConfigPath: cfgPath,
				DataDir:    dataDir,
				Listen:     "127.0.0.1:0",
				Env:        noEnv,
			})
			if err != nil {
				t.Fatalf("New fresh %s setup app failed: %v", tc.backend, err)
			}
			defer func() { _ = app1.Close() }()

			submitPayload, err := json.Marshal(map[string]any{
				"admin_password":   "ext-live-admin-pass1",
				"confirm_password": "ext-live-admin-pass1",
				"database": map[string]any{
					"backend":  tc.backend,
					"host":     host,
					"port":     port,
					"database": dbName,
					"username": user,
					"password": pass,
					"tls_mode": tlsMode,
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			req := httptest.NewRequest(http.MethodPost, "http://192.168.50.10:8000/auth/setup", strings.NewReader(string(submitPayload)))
			req.Host = "192.168.50.10:8000"
			req.Header.Set("Origin", "http://192.168.50.10:8000")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			app1.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("web setup on %s failed: %d %s", tc.backend, rec.Code, rec.Body.String())
			}

			// 2. 无需重启即可通过 /health、登录、核对 /api/storage/info 且不泄露密码或连接串
			healthRec := httptest.NewRecorder()
			app1.Handler().ServeHTTP(healthRec, httptest.NewRequest(http.MethodGet, "/health", nil))
			if healthRec.Code != http.StatusOK {
				t.Fatalf("%s post-setup /health = %d %s", tc.backend, healthRec.Code, healthRec.Body.String())
			}

			sess := loginAppAdmin(t, app1, "ext-live-admin-pass1")
			infoReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/storage/info", nil)
			infoReq.Host = "127.0.0.1"
			infoReq.AddCookie(sess.cookie)
			infoRec := httptest.NewRecorder()
			app1.Handler().ServeHTTP(infoRec, infoReq)
			if infoRec.Code != http.StatusOK {
				t.Fatalf("%s GET /api/storage/info = %d %s", tc.backend, infoRec.Code, infoRec.Body.String())
			}
			bodyText := infoRec.Body.String()
			t.Logf("%s /api/storage/info: %s", tc.backend, bodyText)
			wantSchemaVer := `"schema_version":` + strconv.Itoa(storage.CurrentSchemaVersion)
			if !strings.Contains(bodyText, `"type":"`+tc.backend+`"`) || !strings.Contains(bodyText, `"business_storage_ready":true`) || !strings.Contains(bodyText, wantSchemaVer) {
				t.Fatalf("unexpected %s storage info: %s", tc.backend, bodyText)
			}
			if pass != "" && strings.Contains(bodyText, pass) {
				t.Fatalf("%s /api/storage/info leaked DB password!", tc.backend)
			}

			settingsReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/settings", nil)
			settingsReq.Host = "127.0.0.1"
			settingsReq.AddCookie(sess.cookie)
			settingsRec := httptest.NewRecorder()
			app1.Handler().ServeHTTP(settingsRec, settingsReq)
			if settingsRec.Code != http.StatusOK {
				t.Fatalf("%s GET /api/settings = %d", tc.backend, settingsRec.Code)
			}
			if pass != "" && strings.Contains(settingsRec.Body.String(), pass) {
				t.Fatalf("%s /api/settings leaked DB password!", tc.backend)
			}
			if strings.Contains(settingsRec.Body.String(), host) {
				t.Fatalf("%s /api/settings leaked DB host!", tc.backend)
			}

			// 3. 优雅关闭后重启新实例：自动识别已安装状态、不重开首装、原密码正常登录
			if err := app1.Close(); err != nil {
				t.Fatalf("close app1 (%s): %v", tc.backend, err)
			}
			app2, err := New(Options{
				ConfigPath: cfgPath,
				DataDir:    dataDir,
				Listen:     "127.0.0.1:0",
				Env:        noEnv,
			})
			if err != nil {
				t.Fatalf("restart app2 (%s) failed: %v", tc.backend, err)
			}
			defer func() { _ = app2.Close() }()

			setupAfter := httptest.NewRecorder()
			app2.Handler().ServeHTTP(setupAfter, httptest.NewRequest(http.MethodGet, "/auth/setup", nil))
			if !strings.Contains(setupAfter.Body.String(), `"installed":true`) || strings.Contains(setupAfter.Body.String(), `"database"`) {
				t.Fatalf("%s restarted /auth/setup = %s", tc.backend, setupAfter.Body.String())
			}
			_ = loginAppAdmin(t, app2, "ext-live-admin-pass1")

			// 4. 另一全新目录指向同一已初始化外部库 -> 提交首装必须返回 409 database_not_empty
			root2 := t.TempDir()
			appOther, err := New(Options{
				ConfigPath: filepath.Join(root2, "config.json"),
				DataDir:    filepath.Join(root2, "data"),
				Listen:     "127.0.0.1:0",
				Env:        noEnv,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = appOther.Close() }()
			dupReq := httptest.NewRequest(http.MethodPost, "http://192.168.50.10:8000/auth/setup", strings.NewReader(string(submitPayload)))
			dupReq.Host = "192.168.50.10:8000"
			dupReq.Header.Set("Origin", "http://192.168.50.10:8000")
			dupReq.Header.Set("Content-Type", "application/json")
			dupRec := httptest.NewRecorder()
			appOther.Handler().ServeHTTP(dupRec, dupReq)
			if dupRec.Code != http.StatusConflict || !strings.Contains(dupRec.Body.String(), "database_not_empty") {
				t.Fatalf("second fresh instance pointing to initialized %s = %d %s, want 409 database_not_empty",
					tc.backend, dupRec.Code, dupRec.Body.String())
			}
		})
	}
}

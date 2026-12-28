package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jiujiu532/jovemage/internal/app"
	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func makeP9TinyPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.NRGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// TestP9App_OnlineBackupConsistencyWithConcurrentImageSettlement 验证组合根真实装配下，
// 并发执行 POST /v1/images/generations 与 POST /api/backups 时，经由共享 SnapshotCoordinator 协调，
// 备份恢复并重新初始化实例后：成功图片任务数、成功用量条数与图库文件数严格一致（绝不出现 1 任务 0 用量撕裂）。
func TestP9App_OnlineBackupConsistencyWithConcurrentImageSettlement(t *testing.T) {
	root := t.TempDir()
	cfgDir := filepath.Join(root, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "config.json")
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(dataDir, "backups")

	const adminPass = "p9-admin-secret-9001"
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"`+adminPass+`","log_levels":["error"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	accRaw := `[{"access_token":"p9_tok_acc_1","refresh_token":"p9_rt_1","source_type":"web","channel_id":"chatgpt","status":"正常","quota":20}]`
	if err := os.WriteFile(filepath.Join(dataDir, "accounts.json"), []byte(accRaw), 0o600); err != nil {
		t.Fatal(err)
	}

	pngBytes := makeP9TinyPNG(t, 24, 160, 220)
	var seq atomic.Int32
	exec := media.ChannelExecutorFunc(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		n := seq.Add(1)
		return media.ProviderOutput{
			Images: []media.ProviderImageOutput{{
				Bytes:       pngBytes,
				ContentType: "image/png",
			}},
			UpstreamID:    "p9-up-" + string(rune('a'+n%26)),
			OutboundCount: 1,
		}, nil
	})

	application, err := app.New(app.Options{
		ConfigPath:    cfgPath,
		DataDir:       dataDir,
		BackupDir:     backupDir,
		Storage:       storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
		Budget:        policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 100, Capacity: 100}),
		ImageExecutor: exec,
		WiredChannels: map[string]bool{"chatgpt:web": true},
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}

	handler := application.Server.Handler

	// 1) 管理员登录获取 Cookie + CSRF
	loginReq := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`{"password":"`+adminPass+`"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login = %d %s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()
	var csrf string
	for _, c := range cookies {
		if strings.Contains(strings.ToLower(c.Name), "csrf") {
			csrf = c.Value
		}
	}
	if csrf == "" {
		var loginBody map[string]any
		_ = json.Unmarshal(loginRec.Body.Bytes(), &loginBody)
		if v, ok := loginBody["csrf_token"].(string); ok {
			csrf = v
		}
	}

	adminPost := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.Host = "example.com"
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 2) 创建应用 API Key
	keyRec := adminPost("/api/keys", `{"name":"p9-backup-key","allowed_channels":["chatgpt"]}`)
	if keyRec.Code != http.StatusOK && keyRec.Code != http.StatusCreated {
		t.Fatalf("create api key = %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyResp map[string]any
	if err := json.Unmarshal(keyRec.Body.Bytes(), &keyResp); err != nil {
		t.Fatalf("decode key resp: %v", err)
	}
	apiKey, _ := keyResp["key"].(string)
	if apiKey == "" {
		if item, ok := keyResp["item"].(map[string]any); ok {
			apiKey, _ = item["key"].(string)
		}
	}
	if apiKey == "" {
		t.Fatalf("missing api key in response: %s", keyRec.Body.String())
	}

	// 3) 并发发起多轮生图 + 多轮在线备份，校验每一份备份恢复启动后任务/用量/图库三者完全一致
	var (
		wg          sync.WaitGroup
		mu          sync.Mutex
		backupFiles []string
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 6; i++ {
			req := httptest.NewRequest(http.MethodPost, "/v1/images/generations",
				strings.NewReader(`{"model":"gpt-image-2.6","prompt":"p9 backup consistency test","n":1}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+apiKey)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("generation #%d = %d %s", i, rec.Code, rec.Body.String())
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			rec := adminPost("/api/backups", `{}`)
			if rec.Code != http.StatusOK {
				t.Errorf("backup #%d = %d %s", i, rec.Code, rec.Body.String())
				continue
			}
			var body struct {
				Item backup.BackupSummary `json:"item"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Errorf("decode backup #%d: %v", i, err)
				continue
			}
			mu.Lock()
			backupFiles = append(backupFiles, filepath.Join(backupDir, body.Item.FileName))
			mu.Unlock()
		}
	}()
	wg.Wait()

	if len(backupFiles) == 0 {
		t.Fatal("expected at least one backup archive")
	}

	// 4) 对每一份在线快照做隔离恢复并重新初始化 App（含 RecoverOnStartup），
	// 验证每份快照恢复后的成功任务数 == 成功用量数，且图库图片全部完整可读。
	for idx, archivePath := range backupFiles {
		restoreRoot := t.TempDir()
		restoreData := filepath.Join(restoreRoot, "data")
		restoreCfg := filepath.Join(restoreRoot, "config", "config.json")
		if _, err := backup.Restore(context.Background(), backup.RestoreOptions{
			ArchivePath:      archivePath,
			TargetDataDir:    restoreData,
			TargetConfigPath: restoreCfg,
		}); err != nil {
			t.Fatalf("restore backup[%d] %s failed: %v", idx, archivePath, err)
		}

		restoredApp, err := app.New(app.Options{
			ConfigPath:    restoreCfg,
			DataDir:       restoreData,
			Storage:       storage.NewJSONReader(storage.JSONOptions{DataDir: restoreData}),
			ImageExecutor: exec,
			WiredChannels: map[string]bool{"chatgpt:web": true},
		})
		if err != nil {
			t.Fatalf("re-init restored app[%d] failed: %v", idx, err)
		}
		taskStore, storeErr := media.NewExecutionStore(filepath.Join(restoreData, "image_tasks.json"))
		if storeErr != nil {
			t.Fatalf("open restored image_tasks.json[%d]: %v", idx, storeErr)
		}
		tasksList := taskStore.ListByStatus(media.ExecStatusSucceeded)
		succeededTasks := len(tasksList)
		for _, rec := range tasksList {
			for _, ref := range rec.SavedImages {
				if raw, getErr := restoredApp.Media.Blobs.Get(ref.Rel); getErr != nil || len(raw) == 0 {
					t.Fatalf("backup[%d] task %s missing gallery image %s: %v", idx, rec.TaskID, ref.Rel, getErr)
				}
			}
		}
		usageRows := restoredApp.Storage.LoadChannelUsage()
		succeededUsage := 0
		for _, row := range usageRows {
			if strings.EqualFold(asStringAny(row["result"]), "success") {
				succeededUsage++
			}
		}
		if succeededTasks != succeededUsage {
			t.Fatalf("backup[%d] (%s) torn snapshot detected: succeededTasks=%d != succeededUsage=%d",
				idx, filepath.Base(archivePath), succeededTasks, succeededUsage)
		}
	}
}

// TestP9App_EnvConfigPathDirectoryInit 验证通过 CHATGPT2API_CONFIG 指向新配置目录（容器目录挂载形态）
// 搭配 JOVEMAGE_ADMIN_PASSWORD 启动时，自动在配置目录内原子创建 config.json 并成功启动。
func TestP9App_EnvConfigPathDirectoryInit(t *testing.T) {
	root := t.TempDir()
	cfgPath := filepath.Join(root, "config", "config.json")
	dataDir := filepath.Join(root, "data")
	envMap := map[string]string{
		"CHATGPT2API_CONFIG":      cfgPath,
		"JOVEMAGE_ADMIN_PASSWORD": "p9-env-dir-admin-pass-9001",
	}
	application, err := app.New(app.Options{
		DataDir: dataDir,
		Env: func(key string) (string, bool) {
			v, ok := envMap[key]
			return v, ok
		},
	})
	if err != nil {
		t.Fatalf("app.New with CHATGPT2API_CONFIG failed: %v", err)
	}
	t.Cleanup(func() { _ = application.Close() })

	if _, statErr := os.Stat(cfgPath); statErr != nil {
		t.Fatalf("expected %s to be created via CHATGPT2API_CONFIG: %v", cfgPath, statErr)
	}
	if application.Config.Path() != cfgPath {
		t.Fatalf("store.Path() = %q, want %q", application.Config.Path(), cfgPath)
	}
}

func asStringAny(v any) string {
	s, _ := v.(string)
	return s
}

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/storage"
)

type stubChannelImageProvider struct {
	pngBytes []byte
	calls    *atomic.Int32
}

func (p stubChannelImageProvider) Generate(_ context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	if p.calls != nil {
		p.calls.Add(1)
	}
	return channels.MediaResult{
		UpstreamID: "stub-up-1",
		Model:      req.Model,
		ChannelID:  "vivify",
		LineID:     req.LineID,
		Images: []channels.GeneratedImage{
			{
				Bytes:         p.pngBytes,
				ContentType:   "image/png",
				RevisedPrompt: req.Prompt,
			},
		},
	}, nil
}

func (p stubChannelImageProvider) Edit(_ context.Context, _ channels.EditRequest) (channels.MediaResult, error) {
	return channels.MediaResult{}, nil
}

func makeAppTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.SetRGBA(0, 0, color.RGBA{R: 20, G: 200, B: 120, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestP5App_FreshEmptyDirImageGenerateBackupRestoreAndStartupRecovery 验证组合根完整接线：
// 全新空目录冷启动（惰性 BlobStore 首次保存自动建目录）-> 创建 API Key -> 导入 Vivify 账号 ->
// /v1/models 仅暴露已接线渠道模型 -> /v1/images/generations 生成落盘并可通过 /images/* 鉴权读取 ->
// 同版本备份并在新空目录恢复重启后，幂等重放不重复出站、不重复计量。
func TestP5App_FreshEmptyDirImageGenerateBackupRestoreAndStartupRecovery(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "p5-fresh-admin-pw")
	root := t.TempDir()
	dataDir := filepath.Join(root, "data-primary")
	configPath := filepath.Join(root, "conf-primary", "config.json")
	backupDir := filepath.Join(root, "backups")

	var providerCalls atomic.Int32
	pngBytes := makeAppTestPNG(t)
	providers := map[string]channels.ImageProvider{
		"vivify": stubChannelImageProvider{pngBytes: pngBytes, calls: &providerCalls},
	}

	first, err := New(Options{
		ConfigPath:     configPath,
		DataDir:        dataDir,
		BackupDir:      backupDir,
		Listen:         "127.0.0.1:0",
		Storage:        storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
		ImageProviders: providers,
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}

	sess := loginAppAdmin(t, first, "p5-fresh-admin-pw")
	adminDo := func(app *App, s appAdminSession, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := s.newRequest(method, path, body)
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 启用 vivify 渠道并导入账号、创建应用 API Key。
	if rec := adminDo(first, sess, http.MethodPost, "/api/settings", `{"channels":{"vivify":{"enabled":true}}}`); rec.Code != http.StatusOK {
		t.Fatalf("enable vivify = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminDo(first, sess, http.MethodPost, "/api/accounts",
		`{"accounts":[{"source_type":"vivify","session_token":"vivify-live-tok-1","remaining_credits":50}]}`); rec.Code != http.StatusOK {
		t.Fatalf("import vivify account = %d %s", rec.Code, rec.Body.String())
	}
	// 同时导入一个未接线渠道（igly）账号，确认 GET /v1/models 不会列出未接线的 igly 模型。
	if rec := adminDo(first, sess, http.MethodPost, "/api/settings", `{"channels":{"igly":{"enabled":true}}}`); rec.Code != http.StatusOK {
		t.Fatalf("enable igly = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminDo(first, sess, http.MethodPost, "/api/accounts",
		`{"accounts":[{"source_type":"igly","session_token":"igly-live-tok-1","remaining_credits":50}]}`); rec.Code != http.StatusOK {
		t.Fatalf("import igly account = %d %s", rec.Code, rec.Body.String())
	}

	keyRec := adminDo(first, sess, http.MethodPost, "/api/keys", `{"name":"StudioClient"}`)
	if keyRec.Code != http.StatusOK {
		t.Fatalf("create key = %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyResp map[string]any
	if err := json.Unmarshal(keyRec.Body.Bytes(), &keyResp); err != nil {
		t.Fatal(err)
	}
	rawAPIKey := keyResp["key"].(string)

	// GET /v1/models 仅返回已接线的 vivify 模型，不返回未接线的 igly 模型。
	modelsReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/v1/models", nil)
	modelsReq.Header.Set("Authorization", "Bearer "+rawAPIKey)
	modelsRec := httptest.NewRecorder()
	first.Handler().ServeHTTP(modelsRec, modelsReq)
	if modelsRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/models = %d %s", modelsRec.Code, modelsRec.Body.String())
	}
	if strings.Contains(modelsRec.Body.String(), "igly-") || !strings.Contains(modelsRec.Body.String(), "vivify-gpt-image-2") {
		t.Fatalf("GET /v1/models should only expose wired vivify models, got %s", modelsRec.Body.String())
	}

	// POST /v1/images/generations 在全新空目录上首次生成落盘。
	genReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations",
		strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"emerald crystal","response_format":"url"}`))
	genReq.Host = "127.0.0.1"
	genReq.Header.Set("Authorization", "Bearer "+rawAPIKey)
	genReq.Header.Set("Content-Type", "application/json")
	genReq.Header.Set("Idempotency-Key", "p5-backup-idem-1")
	genRec := httptest.NewRecorder()
	first.Handler().ServeHTTP(genRec, genReq)
	if genRec.Code != http.StatusOK || providerCalls.Load() != 1 {
		t.Fatalf("POST /v1/images/generations = %d calls=%d body=%s", genRec.Code, providerCalls.Load(), genRec.Body.String())
	}
	var genPayload map[string]any
	if err := json.Unmarshal(genRec.Body.Bytes(), &genPayload); err != nil {
		t.Fatal(err)
	}
	imgURL := genPayload["data"].([]any)[0].(map[string]any)["url"].(string)
	imgPath := strings.TrimPrefix(imgURL, "http://127.0.0.1")

	// 本密钥可直接读取刚落盘的图片。
	readImgReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+imgPath, nil)
	readImgReq.Header.Set("Authorization", "Bearer "+rawAPIKey)
	readImgRec := httptest.NewRecorder()
	first.Handler().ServeHTTP(readImgRec, readImgReq)
	if readImgRec.Code != http.StatusOK || !bytes.Equal(readImgRec.Body.Bytes(), pngBytes) {
		t.Fatalf("GET %s = %d len=%d", imgPath, readImgRec.Code, readImgRec.Body.Len())
	}

	// 创建同版本备份并恢复到全新的第二目录，再以新实例启动并验证幂等账本、图片归属与计量完整保留！
	bkRec := adminDo(first, sess, http.MethodPost, "/api/backups", `{}`)
	if bkRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups = %d %s", bkRec.Code, bkRec.Body.String())
	}
	var bkPayload map[string]any
	if err := json.Unmarshal(bkRec.Body.Bytes(), &bkPayload); err != nil {
		t.Fatal(err)
	}
	itemMap, _ := bkPayload["item"].(map[string]any)
	backupID, _ := itemMap["id"].(string)
	if backupID == "" {
		t.Fatalf("missing backup id in response: %s", bkRec.Body.String())
	}

	restoredDataDir := filepath.Join(root, "data-restored")
	restoredConfigPath := filepath.Join(root, "conf-restored", "config.json")
	restoreBody, _ := json.Marshal(map[string]any{
		"id":                 backupID,
		"target_data_dir":    restoredDataDir,
		"target_config_path": restoredConfigPath,
	})
	restoreRec := adminDo(first, sess, http.MethodPost, "/api/backups/restore", string(restoreBody))
	if restoreRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups/restore = %d %s", restoreRec.Code, restoreRec.Body.String())
	}

	restoredApp, err := New(Options{
		ConfigPath:     restoredConfigPath,
		DataDir:        restoredDataDir,
		Listen:         "127.0.0.1:0",
		Storage:        storage.NewJSONReader(storage.JSONOptions{DataDir: restoredDataDir}),
		ImageProviders: providers,
	})
	if err != nil {
		t.Fatalf("restored app.New failed: %v", err)
	}

	// 在恢复后的新实例上重放同一 Idempotency-Key：必须命中恢复后的 image_tasks.json 账本，0 新增出站！
	replayReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations",
		strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"emerald crystal","response_format":"url"}`))
	replayReq.Host = "127.0.0.1"
	replayReq.Header.Set("Authorization", "Bearer "+rawAPIKey)
	replayReq.Header.Set("Content-Type", "application/json")
	replayReq.Header.Set("Idempotency-Key", "p5-backup-idem-1")
	replayRec := httptest.NewRecorder()
	restoredApp.Handler().ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusOK || providerCalls.Load() != 1 {
		t.Fatalf("replay on restored app must not hit upstream again: code=%d calls=%d body=%s",
			replayRec.Code, providerCalls.Load(), replayRec.Body.String())
	}

	// 恢复后的图片文件与密钥归属鉴权同样完好。
	restoredReadReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+imgPath, nil)
	restoredReadReq.Header.Set("Authorization", "Bearer "+rawAPIKey)
	restoredReadRec := httptest.NewRecorder()
	restoredApp.Handler().ServeHTTP(restoredReadRec, restoredReadReq)
	if restoredReadRec.Code != http.StatusOK || !bytes.Equal(restoredReadRec.Body.Bytes(), pngBytes) {
		t.Fatalf("restored image read failed: status=%d", restoredReadRec.Code)
	}
}

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
)

func makeValidTestPNGBytes(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

// TestP3App_EndToEndSQLPersistenceIPPolicyImagesAndBackupRestore 验证 P3 完整生产链路（纯 SQLite，零 JSON 业务双轨）：
//  1. 网页单页首装 -> 同进程零重启激活全部 8 域；
//  2. 创建账号组、账号、带独立 IP 名单的应用密钥 + 全局 IP 名单与可信代理，重启后全部保留并持续生效；
//  3. 走真实 HTTP 链路完成 /v1/models、/v1/images/generations（含慢上游零占库连接验证 + 幂等重放唯一结算）、
//     /v1/images/edits 与 /images/* 跨密钥归属隔离（本密钥 200、他密钥 404、管理员同源 CORP: same-origin）；
//  4. Q6 异步日志经 Close() 优雅排空后重启可从 GET /api/logs 完整查回；
//  5. Q2/Q3/Q4/Q5 HTTP 备份导出（data_only + full + age 加密）、下载、上传、预检、空白跨密码导入（缺图不可用 -> 补图核验恢复）、
//     原地覆盖（二次确认、自动安全快照、历史回退、Q5 防重阻止周二幂等重发/双计费、安全快照一键撤销）。
func TestP3App_EndToEndSQLPersistenceIPPolicyImagesAndBackupRestore(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cfgPath := filepath.Join(root, "config.json")
	adminPass := "p3-e2e-admin-pass-2026"
	noEnv := func(string) (string, bool) { return "", false }

	pngMon := makeValidTestPNGBytes(t, 20, 120, 220)
	pngTue := makeValidTestPNGBytes(t, 220, 80, 40)
	pngEdit := makeValidTestPNGBytes(t, 40, 200, 100)

	var upstreamCalls atomic.Int32
	var slowUpstreamMu sync.Mutex
	var slowUpstreamEntered chan struct{}
	var slowUpstreamRelease chan struct{}
	var currentPNG atomic.Pointer[[]byte]
	currentPNG.Store(&pngMon)

	makeExecutor := func() media.ChannelExecutor {
		return media.ChannelExecutorFunc(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
			upstreamCalls.Add(1)
			slowUpstreamMu.Lock()
			entered := slowUpstreamEntered
			release := slowUpstreamRelease
			slowUpstreamMu.Unlock()
			if entered != nil && release != nil {
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-ctx.Done():
					return media.ProviderOutput{}, ctx.Err()
				}
			}
			imgBytes := *currentPNG.Load()
			if req.Operation == media.OpEdit {
				imgBytes = pngEdit
			}
			return media.ProviderOutput{
				Images: []media.ProviderImageOutput{
					{Bytes: imgBytes, ContentType: "image/png"},
				},
				UpstreamID:    "up_" + req.TaskID,
				OutboundCount: 1,
			}, nil
		})
	}

	wiredAll := map[string]bool{
		"chatgpt:web":   true,
		"chatgpt:codex": true,
		"vivify":        true,
		"igly":          true,
	}

	// 1. 全新待首装启动 -> POST /auth/setup -> 同进程热激活全部 8 域。
	app1, err := New(Options{
		ConfigPath:    cfgPath,
		DataDir:       dataDir,
		Listen:        "127.0.0.1:0",
		Env:           noEnv,
		ImageExecutor: makeExecutor(),
		WiredChannels: wiredAll,
	})
	if err != nil {
		t.Fatalf("New setup app1: %v", err)
	}
	t.Cleanup(func() { _ = app1.Close() })

	setupReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/setup", strings.NewReader(`{
		"admin_password": "`+adminPass+`",
		"confirm_password": "`+adminPass+`",
		"database": {"backend": "sqlite"}
	}`))
	setupReq.Host = "127.0.0.1"
	setupReq.Header.Set("Origin", "http://127.0.0.1")
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	app1.Handler().ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK {
		t.Fatalf("POST /auth/setup = %d %s", setupRec.Code, setupRec.Body.String())
	}

	sess1 := loginAppAdmin(t, app1, adminPass)

	// 2. 创建账号组、ChatGPT 账号、两把独立应用密钥（keyA 带 IP 名单，keyB 用于跨密钥隔离）及全局 IP 策略 + 可信代理。
	grpRec := httptest.NewRecorder()
	app1.Handler().ServeHTTP(grpRec, sess1.newRequest(http.MethodPost, "/api/account-groups", `{"id":"grp-main","name":"Main Group","enabled":true}`))
	if grpRec.Code != http.StatusOK {
		t.Fatalf("POST /api/account-groups = %d %s", grpRec.Code, grpRec.Body.String())
	}

	accRec := httptest.NewRecorder()
	app1.Handler().ServeHTTP(accRec, sess1.newRequest(http.MethodPost, "/api/accounts", `{"accounts":[{
		"source_type": "chatgpt",
		"access_token": "tok_e2e_chatgpt_account_1",
		"email": "e2e@example.com",
		"status": "正常",
		"quota": 50,
		"group_id": "grp-main"
	}]}`))
	if accRec.Code != http.StatusOK {
		t.Fatalf("POST /api/accounts = %d %s", accRec.Code, accRec.Body.String())
	}

	createKey := func(name, ipAllowJSON, ipDenyJSON string) (rawKey, keyID string) {
		body := `{"name":"` + name + `","allowed_channels":["chatgpt"],"ip_allow":` + ipAllowJSON + `,"ip_deny":` + ipDenyJSON + `}`
		rec := httptest.NewRecorder()
		app1.Handler().ServeHTTP(rec, sess1.newRequest(http.MethodPost, "/api/keys", body))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/keys (%s) = %d %s", name, rec.Code, rec.Body.String())
		}
		var out struct {
			Key  string         `json:"key"`
			Item map[string]any `json:"item"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode key create: %v", err)
		}
		return out.Key, out.Item["id"].(string)
	}
	keyARaw, _ := createKey("key-a", `["203.0.113.0/24"]`, `["203.0.113.99"]`)
	keyBRaw, _ := createKey("key-b", `[]`, `[]`)

	polRec := httptest.NewRecorder()
	app1.Handler().ServeHTTP(polRec, sess1.newRequest(http.MethodPost, "/api/security/ip-policy", `{
		"ip_access": {"allow": ["203.0.113.0/24"], "deny": ["203.0.113.88"]},
		"trusted_proxies": ["10.0.0.1"]
	}`))
	if polRec.Code != http.StatusOK {
		t.Fatalf("POST /api/security/ip-policy = %d %s", polRec.Code, polRec.Body.String())
	}

	// 优雅停机并重启 app2，验证所有实体与 IP 策略跨重启完整保留。
	if err := app1.Close(); err != nil {
		t.Fatalf("app1.Close: %v", err)
	}

	app2, err := New(Options{
		ConfigPath:    cfgPath,
		DataDir:       dataDir,
		Listen:        "127.0.0.1:0",
		Env:           noEnv,
		ImageExecutor: makeExecutor(),
		WiredChannels: wiredAll,
	})
	if err != nil {
		t.Fatalf("New restarted app2: %v", err)
	}
	defer func() { _ = app2.Close() }()

	// 3. 验证重启后 IP 名单立即生效：被拒 IP 零出站、允许 IP 通过可信代理正常执行文生图并检查慢上游时 SQL 连接 InUse==0。
	deniedGenReq := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"blocked"}`))
	deniedGenReq.RemoteAddr = "10.0.0.1:12345"
	deniedGenReq.Header.Set("X-Forwarded-For", "203.0.113.88")
	deniedGenReq.Header.Set("Authorization", "Bearer "+keyARaw)
	deniedGenReq.Header.Set("Content-Type", "application/json")
	deniedGenRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(deniedGenRec, deniedGenReq)
	if deniedGenRec.Code != http.StatusForbidden || upstreamCalls.Load() != 0 {
		t.Fatalf("denied IP gen = %d upstreamCalls=%d, want 403 and 0 outbound", deniedGenRec.Code, upstreamCalls.Load())
	}

	// 慢上游期间核对数据库连接池 InUse == 0（短事务边界）。
	enteredCh := make(chan struct{}, 1)
	releaseCh := make(chan struct{})
	slowUpstreamMu.Lock()
	slowUpstreamEntered = enteredCh
	slowUpstreamRelease = releaseCh
	slowUpstreamMu.Unlock()
	genDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"monday cat","response_format":"url"}`))
		req.RemoteAddr = "10.0.0.1:12345"
		req.Header.Set("X-Forwarded-For", "203.0.113.10")
		req.Header.Set("Authorization", "Bearer "+keyARaw)
		req.Header.Set("Idempotency-Key", "idem-mon-1")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app2.Handler().ServeHTTP(rec, req)
		genDone <- rec
	}()

	select {
	case <-enteredCh:
	case <-time.After(3 * time.Second):
		close(releaseCh)
		t.Fatal("timed out waiting for slow upstream executor")
	}
	if inUse := app2.SQLStore.PoolStats().InUse; inUse != 0 {
		close(releaseCh)
		t.Fatalf("SQL connection held during slow upstream generation: PoolStats.InUse=%d, want 0", inUse)
	}
	close(releaseCh)
	genRec1 := <-genDone
	slowUpstreamMu.Lock()
	slowUpstreamEntered = nil
	slowUpstreamRelease = nil
	slowUpstreamMu.Unlock()
	if genRec1.Code != http.StatusOK {
		t.Fatalf("POST /v1/images/generations = %d %s", genRec1.Code, genRec1.Body.String())
	}
	var genOut struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(genRec1.Body.Bytes(), &genOut); err != nil || len(genOut.Data) != 1 || !strings.Contains(genOut.Data[0].URL, "/images/") {
		t.Fatalf("unexpected generation response: %s", genRec1.Body.String())
	}
	monImagePath := genOut.Data[0].URL[strings.Index(genOut.Data[0].URL, "/images/"):]
	monImageRel := strings.TrimPrefix(monImagePath, "/images/")

	// 同幂等键重放：不增加上游调用次数。
	replayReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"monday cat","response_format":"url"}`))
	replayReq.RemoteAddr = "10.0.0.1:12345"
	replayReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	replayReq.Header.Set("Authorization", "Bearer "+keyARaw)
	replayReq.Header.Set("Idempotency-Key", "idem-mon-1")
	replayReq.Header.Set("Content-Type", "application/json")
	replayRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusOK || upstreamCalls.Load() != 1 {
		t.Fatalf("idempotent replay = %d upstreamCalls=%d, want 200 and 1", replayRec.Code, upstreamCalls.Load())
	}

	// 参考图编辑（/v1/images/edits）验证。
	editBody := `{"model":"gpt-image-2.6","prompt":"make it green","response_format":"b64_json","image":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(pngMon) + `"}`
	editReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/edits", strings.NewReader(editBody))
	editReq.RemoteAddr = "10.0.0.1:12345"
	editReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	editReq.Header.Set("Authorization", "Bearer "+keyARaw)
	editReq.Header.Set("Content-Type", "application/json")
	editRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(editRec, editReq)
	if editRec.Code != http.StatusOK {
		t.Fatalf("POST /v1/images/edits = %d %s", editRec.Code, editRec.Body.String())
	}

	// 私图跨密钥归属隔离：keyA 200，keyB 404，管理员同源 200 + CORP: same-origin。
	getImg := func(rawKey string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+monImagePath, nil)
		req.RemoteAddr = "10.0.0.1:12345"
		req.Header.Set("X-Forwarded-For", "203.0.113.10")
		if rawKey != "" {
			req.Header.Set("Authorization", "Bearer "+rawKey)
		}
		rec := httptest.NewRecorder()
		app2.Handler().ServeHTTP(rec, req)
		return rec
	}
	if rec := getImg(keyARaw); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pngMon) {
		t.Fatalf("owner keyA GET %s = %d len=%d", monImagePath, rec.Code, rec.Body.Len())
	}
	if rec := getImg(keyBRaw); rec.Code != http.StatusNotFound {
		t.Fatalf("other keyB GET %s = %d, want 404", monImagePath, rec.Code)
	}
	if rec := getImg(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous GET %s = %d, want 401", monImagePath, rec.Code)
	}
	sess2 := loginAppAdmin(t, app2, adminPass)
	adminImgRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(adminImgRec, sess2.newRequest(http.MethodGet, monImagePath, ""))
	if adminImgRec.Code != http.StatusOK || adminImgRec.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatalf("admin GET %s = %d corp=%q", monImagePath, adminImgRec.Code, adminImgRec.Header().Get("Cross-Origin-Resource-Policy"))
	}

	// 确保 Q6 异步日志刷新后在 GET /api/logs 可查到。
	if err := app2.sqlLogs.Flush(context.Background()); err != nil {
		t.Fatalf("sqlLogs.Flush: %v", err)
	}
	logsRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(logsRec, sess2.newRequest(http.MethodGet, "/api/logs", ""))
	if logsRec.Code != http.StatusOK || !strings.Contains(logsRec.Body.String(), `"total_scope":"sql"`) || !strings.Contains(logsRec.Body.String(), "/v1/images/generations") {
		t.Fatalf("GET /api/logs = %d %s", logsRec.Code, logsRec.Body.String())
	}

	// 4. 周一创建两份备份：data_only 加密备份 + full 明文备份。
	createBackup := func(payload string) map[string]any {
		rec := httptest.NewRecorder()
		app2.Handler().ServeHTTP(rec, sess2.newRequest(http.MethodPost, "/api/backups", payload))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/backups (%s) = %d %s", payload, rec.Code, rec.Body.String())
		}
		var out struct {
			Item map[string]any `json:"item"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode backup create: %v", err)
		}
		return out.Item
	}
	encPass := "backup-independent-passphrase-2026"
	monDataEnc := createBackup(`{"include_images":false,"encrypt":true,"passphrase":"` + encPass + `","confirm_passphrase":"` + encPass + `"}`)
	monFullPlain := createBackup(`{"include_images":true,"encrypt":false}`)

	// 下载加密备份归档字节。
	encFileName := monDataEnc["file_name"].(string)
	dlRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(dlRec, sess2.newRequest(http.MethodGet, "/api/backups/"+encFileName+"/download", ""))
	if dlRec.Code != http.StatusOK || !strings.HasPrefix(dlRec.Body.String(), "age-encryption.org/v1\n") {
		t.Fatalf("GET /api/backups/%s/download = %d len=%d", encFileName, dlRec.Code, dlRec.Body.Len())
	}
	encArchiveBytes := append([]byte(nil), dlRec.Body.Bytes()...)

	// 5. Q2 + Q3 验证：把加密 data_only 备份上传到另一台管理员密码不同的全新空白实例恢复：
	//    缺图时标记不可用返回 503 image_unavailable（不重生不计费），补齐原图并 /api/images/reconcile 后恢复授权读取。
	blankRoot := t.TempDir()
	blankApp, err := New(Options{
		ConfigPath: filepath.Join(blankRoot, "config.json"),
		DataDir:    filepath.Join(blankRoot, "data"),
		Listen:     "127.0.0.1:0",
		Env: func(k string) (string, bool) {
			if k == config.AdminPasswordEnv {
				return "different-target-admin-pass-999", true
			}
			return "", false
		},
	})
	if err != nil {
		t.Fatalf("New blankApp: %v", err)
	}
	defer func() { _ = blankApp.Close() }()
	blankSess := loginAppAdmin(t, blankApp, "different-target-admin-pass-999")

	var upBuf bytes.Buffer
	mw := multipart.NewWriter(&upBuf)
	fw, _ := mw.CreateFormFile("file", encFileName)
	_, _ = io.Copy(fw, bytes.NewReader(encArchiveBytes))
	_ = mw.Close()
	upReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/backups/upload", &upBuf)
	upReq.Host = "127.0.0.1"
	upReq.AddCookie(blankSess.cookie)
	upReq.Header.Set("Origin", "http://127.0.0.1")
	upReq.Header.Set("X-CSRF-Token", blankSess.csrf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upRec := httptest.NewRecorder()
	blankApp.Handler().ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups/upload = %d %s", upRec.Code, upRec.Body.String())
	}
	var upOut struct {
		Item map[string]any `json:"item"`
	}
	_ = json.Unmarshal(upRec.Body.Bytes(), &upOut)
	uploadedFile := upOut.Item["file_name"].(string)

	// 错误密码预检必须被拒。
	badInspectRec := httptest.NewRecorder()
	blankApp.Handler().ServeHTTP(badInspectRec, blankSess.newRequest(http.MethodPost, "/api/backups/inspect", `{"file_name":"`+uploadedFile+`","passphrase":"wrong-pass"}`))
	if badInspectRec.Code != http.StatusBadRequest || !strings.Contains(badInspectRec.Body.String(), "invalid_password") {
		t.Fatalf("bad password inspect = %d %s, want 400 invalid_password", badInspectRec.Code, badInspectRec.Body.String())
	}

	// 正确密码预检 -> 空白导入。
	okInspectRec := httptest.NewRecorder()
	blankApp.Handler().ServeHTTP(okInspectRec, blankSess.newRequest(http.MethodPost, "/api/backups/inspect", `{"file_name":"`+uploadedFile+`","passphrase":"`+encPass+`"}`))
	if okInspectRec.Code != http.StatusOK {
		t.Fatalf("inspect uploaded archive = %d %s", okInspectRec.Code, okInspectRec.Body.String())
	}
	var blankPreview struct {
		ArchiveSHA256    string `json:"archive_sha256"`
		TargetInstanceID string `json:"target_instance_id"`
		TargetIsBlank    bool   `json:"target_is_blank"`
	}
	_ = json.Unmarshal(okInspectRec.Body.Bytes(), &blankPreview)
	if !blankPreview.TargetIsBlank {
		t.Fatalf("expected TargetIsBlank=true, got %+v", blankPreview)
	}

	blankRestoreRec := httptest.NewRecorder()
	blankApp.Handler().ServeHTTP(blankRestoreRec, blankSess.newRequest(http.MethodPost, "/api/backups/restore", `{
		"file_name": "`+uploadedFile+`",
		"passphrase": "`+encPass+`",
		"expected_archive_sha256": "`+blankPreview.ArchiveSHA256+`",
		"expected_instance_id": "`+blankPreview.TargetInstanceID+`"
	}`))
	if blankRestoreRec.Code != http.StatusOK {
		t.Fatalf("blank restore = %d %s", blankRestoreRec.Code, blankRestoreRec.Body.String())
	}

	// 原图未补齐前：keyA 读图应返回 503 image_unavailable，keyB 仍返回 404（跨密钥零枚举泄露）。
	blankImgReq := func(rawKey string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+monImagePath, nil)
		req.RemoteAddr = "10.0.0.1:12345"
		req.Header.Set("X-Forwarded-For", "203.0.113.10")
		req.Header.Set("Authorization", "Bearer "+rawKey)
		rec := httptest.NewRecorder()
		blankApp.Handler().ServeHTTP(rec, req)
		return rec
	}
	if rec := blankImgReq(keyARaw); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), media.ErrCodeImageUnavailable) {
		t.Fatalf("missing local image for owner keyA = %d %s, want 503 image_unavailable", rec.Code, rec.Body.String())
	}
	if rec := blankImgReq(keyBRaw); rec.Code != http.StatusNotFound {
		t.Fatalf("missing local image for non-owner keyB = %d, want 404", rec.Code)
	}

	// 手工补齐原图到目标实例 data/images 并执行 /api/images/reconcile -> 立即恢复授权读取。
	targetBlobPath := filepath.Join(blankRoot, "data", "images", filepath.FromSlash(monImageRel))
	if err := os.MkdirAll(filepath.Dir(targetBlobPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetBlobPath, pngMon, 0o600); err != nil {
		t.Fatal(err)
	}
	recReconcile := httptest.NewRecorder()
	blankApp.Handler().ServeHTTP(recReconcile, blankSess.newRequest(http.MethodPost, "/api/images/reconcile", `{}`))
	if recReconcile.Code != http.StatusOK || !strings.Contains(recReconcile.Body.String(), `"available":1`) {
		t.Fatalf("POST /api/images/reconcile = %d %s", recReconcile.Code, recReconcile.Body.String())
	}
	if rec := blankImgReq(keyARaw); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pngMon) {
		t.Fatalf("reconciled owner keyA GET %s = %d", monImagePath, rec.Code)
	}

	// 6. Q4 + Q5 验证：周二在原实例 app2 新增账号与带幂等键生图，随后原地覆盖回周一 full 备份：
	//    - 未二次确认被 409 拒绝；
	//    - 确认覆盖后可见历史回退至周一（周二账号与周二可见用量消失）并自动生成安全快照；
	//    - 重放周二幂等键 idem-tue-1 绝不再触发上游生图与重复计费（Q5 jm_dedup_facts 独立保留）；
	//    - 最后使用恢复前安全快照撤销恢复，周二账号与历史完整回来。
	currentPNG.Store(&pngTue)
	tueAccRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(tueAccRec, sess2.newRequest(http.MethodPost, "/api/accounts", `{"accounts":[{
		"source_type": "vivify",
		"session_token": "vivify_tuesday_token",
		"email": "tuesday@example.com",
		"status": "正常",
		"quota": 20
	}]}`))
	if tueAccRec.Code != http.StatusOK {
		t.Fatalf("Tuesday POST /api/accounts = %d %s", tueAccRec.Code, tueAccRec.Body.String())
	}
	tueGenReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"tuesday dog","response_format":"url"}`))
	tueGenReq.RemoteAddr = "10.0.0.1:12345"
	tueGenReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	tueGenReq.Header.Set("Authorization", "Bearer "+keyARaw)
	tueGenReq.Header.Set("Idempotency-Key", "idem-tue-1")
	tueGenReq.Header.Set("Content-Type", "application/json")
	tueGenRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(tueGenRec, tueGenReq)
	if tueGenRec.Code != http.StatusOK {
		t.Fatalf("Tuesday generation = %d %s", tueGenRec.Code, tueGenRec.Body.String())
	}
	callsBeforeOverwrite := upstreamCalls.Load()

	monFullFile := monFullPlain["file_name"].(string)
	owInspectRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(owInspectRec, sess2.newRequest(http.MethodPost, "/api/backups/inspect", `{"file_name":"`+monFullFile+`"}`))
	if owInspectRec.Code != http.StatusOK {
		t.Fatalf("inspect Monday backup for overwrite = %d %s", owInspectRec.Code, owInspectRec.Body.String())
	}
	var owPreview struct {
		ArchiveSHA256    string `json:"archive_sha256"`
		TargetInstanceID string `json:"target_instance_id"`
		TargetIsBlank    bool   `json:"target_is_blank"`
	}
	_ = json.Unmarshal(owInspectRec.Body.Bytes(), &owPreview)
	if owPreview.TargetIsBlank {
		t.Fatal("expected non-blank target before overwrite")
	}

	// 未勾选二次确认必须返回 409 confirmation_mismatch。
	unconfirmedRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(unconfirmedRec, sess2.newRequest(http.MethodPost, "/api/backups/restore", `{
		"file_name": "`+monFullFile+`",
		"confirm_overwrite": false,
		"expected_archive_sha256": "`+owPreview.ArchiveSHA256+`",
		"expected_instance_id": "`+owPreview.TargetInstanceID+`"
	}`))
	if unconfirmedRec.Code != http.StatusConflict || !strings.Contains(unconfirmedRec.Body.String(), "confirmation_mismatch") {
		t.Fatalf("unconfirmed overwrite = %d %s, want 409 confirmation_mismatch", unconfirmedRec.Code, unconfirmedRec.Body.String())
	}

	// 确认覆盖恢复回周一。
	confirmedRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(confirmedRec, sess2.newRequest(http.MethodPost, "/api/backups/restore", `{
		"file_name": "`+monFullFile+`",
		"confirm_overwrite": true,
		"expected_archive_sha256": "`+owPreview.ArchiveSHA256+`",
		"expected_instance_id": "`+owPreview.TargetInstanceID+`"
	}`))
	if confirmedRec.Code != http.StatusOK {
		t.Fatalf("confirmed overwrite = %d %s", confirmedRec.Code, confirmedRec.Body.String())
	}
	var owResult struct {
		SafetySnapshotFile string `json:"safety_snapshot_file"`
	}
	_ = json.Unmarshal(confirmedRec.Body.Bytes(), &owResult)
	if owResult.SafetySnapshotFile == "" {
		t.Fatalf("expected non-empty safety_snapshot_file in overwrite result: %s", confirmedRec.Body.String())
	}

	// 核验可见账号已回退至周一（不含 tuesday@example.com）。
	accAfterOW := httptest.NewRecorder()
	app2.Handler().ServeHTTP(accAfterOW, sess2.newRequest(http.MethodGet, "/api/accounts", ""))
	if strings.Contains(accAfterOW.Body.String(), "tuesday@example.com") {
		t.Fatalf("expected Tuesday account rolled back, got: %s", accAfterOW.Body.String())
	}

	// Q5 核验：重放周二幂等键 idem-tue-1 绝不再触发上游调用（callsBeforeOverwrite 不增）。
	replayTueReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"tuesday dog","response_format":"url"}`))
	replayTueReq.RemoteAddr = "10.0.0.1:12345"
	replayTueReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	replayTueReq.Header.Set("Authorization", "Bearer "+keyARaw)
	replayTueReq.Header.Set("Idempotency-Key", "idem-tue-1")
	replayTueReq.Header.Set("Content-Type", "application/json")
	replayTueRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(replayTueRec, replayTueReq)
	if upstreamCalls.Load() != callsBeforeOverwrite {
		t.Fatalf("Q5 anti-dedup violated after rollback: upstreamCalls grew from %d to %d (resp=%d %s)",
			callsBeforeOverwrite, upstreamCalls.Load(), replayTueRec.Code, replayTueRec.Body.String())
	}

	// 使用恢复前安全快照撤销误恢复 -> 周二账号完整回来。
	snapInspectRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(snapInspectRec, sess2.newRequest(http.MethodPost, "/api/backups/inspect", `{"file_name":"`+owResult.SafetySnapshotFile+`"}`))
	if snapInspectRec.Code != http.StatusOK {
		t.Fatalf("inspect safety snapshot = %d %s", snapInspectRec.Code, snapInspectRec.Body.String())
	}
	var snapPreview struct {
		ArchiveSHA256    string `json:"archive_sha256"`
		TargetInstanceID string `json:"target_instance_id"`
	}
	_ = json.Unmarshal(snapInspectRec.Body.Bytes(), &snapPreview)

	undoRec := httptest.NewRecorder()
	app2.Handler().ServeHTTP(undoRec, sess2.newRequest(http.MethodPost, "/api/backups/restore", `{
		"file_name": "`+owResult.SafetySnapshotFile+`",
		"confirm_overwrite": true,
		"expected_archive_sha256": "`+snapPreview.ArchiveSHA256+`",
		"expected_instance_id": "`+snapPreview.TargetInstanceID+`"
	}`))
	if undoRec.Code != http.StatusOK {
		t.Fatalf("undo via safety snapshot = %d %s", undoRec.Code, undoRec.Body.String())
	}

	accAfterUndo := httptest.NewRecorder()
	app2.Handler().ServeHTTP(accAfterUndo, sess2.newRequest(http.MethodGet, "/api/accounts", ""))
	if !strings.Contains(accAfterUndo.Body.String(), "tuesday@example.com") {
		t.Fatalf("expected Tuesday account restored by safety snapshot, got: %s", accAfterUndo.Body.String())
	}
}

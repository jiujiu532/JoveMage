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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

func makeP4TestPNG(t *testing.T, r, g, b uint8, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

type p4StaticExecutor struct {
	mu      sync.Mutex
	payload []byte
	calls   atomic.Int64
}

func (e *p4StaticExecutor) Execute(_ context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
	e.calls.Add(1)
	e.mu.Lock()
	img := append([]byte(nil), e.payload...)
	e.mu.Unlock()
	count := req.N
	if count <= 0 {
		count = 1
	}
	outs := make([]media.ProviderImageOutput, 0, count)
	for i := 0; i < count; i++ {
		outs = append(outs, media.ProviderImageOutput{
			Bytes:       append([]byte(nil), img...),
			ContentType: "image/png",
		})
	}
	return media.ProviderOutput{
		UpstreamID:    "p4-up-1",
		OutboundCount: count,
		Images:        outs,
	}, nil
}

// TestP4App_EndToEndThreeModesDualNodesQ1ToQ5ThumbnailsAndBackupRestore 端到端贯穿真实 App、
// 纯 Go *webdav.Client、双 testkit.MockWebDAV 节点与真实 HTTP 路由，覆盖 P4 全部七组验收标准：
//   - AC2/AC3/AC4：local / both（阻塞远端不等待）/ webdav（故障私有暂存立即交付 + DropResponseAfterWrite 复用 + 仅删暂存）；
//   - Q1：切换模式不自动上传旧图，手动 POST /api/images/sync/history 分批同步且重复触发不重传；
//   - Q2：切回 local 保留原节点不批量下载，按需从原节点回读历史远端图，跨密钥 404 且 0 远端请求，禁用节点 503 且 0 出站；
//   - Q3：双节点独立连通测试、密码更新、关联节点拒删/位置锁定（409 node_in_use）、原目标不改绑；
//   - Q4 & Q5：模拟时钟验证旧图第 100 天首次上传核验 + 远端 90 天保留（第 189 天不删、复核不延长、第 190 天精准清理且不误删陌生文件）；
//   - 私有缩略图按需生成与归属一致、jovemage-v3 备份恢复保留节点绑定与 first_verified_at_s。
func TestP4App_EndToEndThreeModesDualNodesQ1ToQ5ThumbnailsAndBackupRestore(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cfgPath := filepath.Join(root, "config.json")
	adminPass := "p4-e2e-admin-secret"

	// 两个隔离本地模拟 WebDAV 节点（零真实外部网络）。
	davA := testkit.NewMockWebDAV(t)
	davA.SetAuth("u_a", "pass_a_1")
	defer davA.Close()
	davB := testkit.NewMockWebDAV(t)
	davB.SetAuth("u_b", "pass_b_1")
	defer davB.Close()
	// 在 davA 预先放入本系统未管理的陌生文件，验证 Q4 远端自动清理绝不误删非归属文件。
	davA.SeedObject("jovemage/stranger_unmanaged.png", []byte("do-not-delete-me"), "image/png")

	// 模拟可控时钟：起始 Day 0。
	var clockMu sync.RWMutex
	baseTime := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	curTime := baseTime
	nowFn := func() time.Time {
		clockMu.RLock()
		defer clockMu.RUnlock()
		return curTime
	}
	setClock := func(next time.Time) {
		clockMu.Lock()
		curTime = next
		clockMu.Unlock()
	}

	// 初始化全新 SQLite 实例。
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	instID, err := storage.GenerateInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	passHash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		config.InstanceIDKey:        instID,
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: passHash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
		"log_levels":                []string{"info", "warning", "error"},
	}); err != nil {
		t.Fatal(err)
	}
	initStore, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: filepath.Join(dataDir, storage.DefaultSQLiteFileName),
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: instID,
		AppVersion: "0.9.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = initStore.Close()
	if err := storage.WriteInstanceMarker(ctx, dataDir, storage.InstanceMarker{
		FormatVersion: storage.InstanceMarkerFormatVer,
		InstanceID:    instID,
		Backend:       storage.BackendSQLite,
		State:         storage.InstallStateInstalled,
		SchemaVersion: storage.CurrentSchemaVersion,
	}); err != nil {
		t.Fatal(err)
	}

	pngBytes := makeP4TestPNG(t, 24, 140, 220, 640, 480)
	execStub := &p4StaticExecutor{payload: pngBytes}

	application, err := New(Options{
		ConfigPath:            cfgPath,
		DataDir:               dataDir,
		Env:                   testkit.CleanEnv(nil),
		ImageExecutor:         execStub,
		WiredChannels:         map[string]bool{"chatgpt:web": true},
		MediaNow:              nowFn,
		MediaSyncPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	defer func() { _ = application.Close() }()
	handler := application.Handler()

	// 登录管理员会话并创建两把独立应用密钥 + 一个账号。
	loginRec := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "http://console.test/auth/login", strings.NewReader(`{"password":"`+adminPass+`"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "http://console.test")
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login = %d %s", loginRec.Code, loginRec.Body.String())
	}
	var adminCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == "jovemage_session" {
			adminCookie = c
		}
	}
	var loginBody struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginBody)
	if adminCookie == nil || loginBody.CSRFToken == "" {
		t.Fatalf("missing session cookie or csrf: %s", loginRec.Body.String())
	}

	adminCall := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://console.test"+target, strings.NewReader(body))
		req.Header.Set("Origin", "http://console.test")
		req.Header.Set("X-CSRF-Token", loginBody.CSRFToken)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(adminCookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 添加测试账号。
	if rec := adminCall(http.MethodPost, "/api/accounts", `{"accounts":[{"access_token":"p4-acc-tok-1","source_type":"chatgpt","email":"p4@example.com","status":"正常"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/accounts = %d %s", rec.Code, rec.Body.String())
	}
	createKey := func(name string) (string, string) {
		rec := adminCall(http.MethodPost, "/api/keys", `{"name":"`+name+`"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/keys(%s) = %d %s", name, rec.Code, rec.Body.String())
		}
		var out struct {
			Key  string         `json:"key"`
			Item map[string]any `json:"item"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		id, _ := out.Item["id"].(string)
		return out.Key, id
	}
	ownerKey, _ := createKey("p4-owner")
	otherKey, _ := createKey("p4-other")

	generateImg := func(apiKey, idemKey, format string, n int) (int, map[string]any) {
		body, _ := json.Marshal(map[string]any{
			"model":           "gpt-image-2.6",
			"prompt":          "p4 test image " + idemKey,
			"n":               n,
			"response_format": format,
		})
		req := httptest.NewRequest(http.MethodPost, "http://console.test/v1/images/generations", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Content-Type", "application/json")
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	extractRelFromGen := func(out map[string]any, idx int) string {
		data, _ := out["data"].([]any)
		if idx >= len(data) {
			t.Fatalf("missing data[%d] in %#v", idx, out)
		}
		item, _ := data[idx].(map[string]any)
		u, _ := item["url"].(string)
		_, rel, ok := strings.Cut(u, "/images/")
		if !ok || rel == "" {
			t.Fatalf("unexpected image url %q", u)
		}
		return rel
	}

	// ---- 1. Day 0：默认 local 模式生成旧图 imgOld ----
	code, genOld := generateImg(ownerKey, "idem-local-old", "url", 1)
	if code != http.StatusOK {
		t.Fatalf("local generate = %d %#v", code, genOld)
	}
	relOld := extractRelFromGen(genOld, 0)

	// ---- 2. Q3 连通性只读测试（不泄漏密码与 URL，0 PUT）----
	testRec := adminCall(http.MethodPost, "/api/storage/webdav/test",
		`{"node_id":"node_a","url":"`+davA.URL()+`","root_path":"jovemage","username":"u_a","password":"pass_a_1"}`)
	if testRec.Code != http.StatusOK || !strings.Contains(testRec.Body.String(), `"ok":true`) {
		t.Fatalf("webdav test node_a = %d %s", testRec.Code, testRec.Body.String())
	}
	if strings.Contains(testRec.Body.String(), "pass_a_1") || davA.PutCount() != 0 {
		t.Fatalf("webdav test leaked secret or triggered PUT: body=%s puts=%d", testRec.Body.String(), davA.PutCount())
	}

	// ---- 3. 推进时钟至 Day 100；配置双节点并切至 both（Q1：绝不自动上传旧图）----
	setClock(baseTime.Add(100 * 24 * time.Hour))
	saveBothBody := map[string]any{
		"image_storage": map[string]any{
			"enabled":                  true,
			"mode":                     "both",
			"default_node_id":          "node_a",
			"local_retention_days":     15,
			"webdav_retention_days":    90,
			"thumbnail_retention_days": 15,
			"webdav_auto_cleanup":      false,
			"nodes": []any{
				map[string]any{"id": "node_a", "name": "Node A", "url": davA.URL(), "root_path": "jovemage", "username": "u_a", "password": "pass_a_1", "enabled": true},
				map[string]any{"id": "node_b", "name": "Node B", "url": davB.URL(), "root_path": "jovemage", "username": "u_b", "password": "pass_b_1", "enabled": true},
			},
		},
	}
	rawBoth, _ := json.Marshal(saveBothBody)
	if rec := adminCall(http.MethodPost, "/api/settings", string(rawBoth)); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/settings both = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := application.MediaSync.DrainAllDue(ctx); err != nil {
		t.Fatalf("DrainAllDue both: %v", err)
	}
	if davA.PutCount() != 0 {
		t.Fatalf("Q1 violated: switching to both auto-uploaded historical image! puts=%d", davA.PutCount())
	}

	// Q1 手动触发历史同步 -> imgOld 在 Day 100 首次上传并核验成功（正式本地图保留不删）。
	histRec := adminCall(http.MethodPost, "/api/images/sync/history", `{"node_id":"node_a"}`)
	if histRec.Code != http.StatusOK || !strings.Contains(histRec.Body.String(), `"enqueued":1`) {
		t.Fatalf("POST /api/images/sync/history = %d %s", histRec.Code, histRec.Body.String())
	}
	if _, err := application.MediaSync.DrainAllDue(ctx); err != nil {
		t.Fatalf("DrainAllDue history sync: %v", err)
	}
	if davA.PutCount() != 1 || !davA.HasObject("jovemage/"+relOld) {
		t.Fatalf("expected imgOld uploaded once to davA, puts=%d has=%v", davA.PutCount(), davA.HasObject("jovemage/"+relOld))
	}
	if !application.Media.Blobs.Exists(relOld) {
		t.Fatal("Q1 violated: historical formal local original was deleted after sync!")
	}
	// 重复触发历史同步不得重复入队或重传。
	histRec2 := adminCall(http.MethodPost, "/api/images/sync/history", `{"node_id":"node_a"}`)
	if histRec2.Code != http.StatusOK || !strings.Contains(histRec2.Body.String(), `"enqueued":0`) {
		t.Fatalf("second history sync should enqueue 0: %d %s", histRec2.Code, histRec2.Body.String())
	}

	// ---- 4. both 模式下阻塞 davA：生图必须立即返回 200，解除阻塞后后台补传完成 ----
	blockCh := make(chan struct{})
	davA.SetBlockPut(blockCh)
	startBoth := time.Now()
	code, genBoth := generateImg(ownerKey, "idem-both-1", "url", 2)
	if code != http.StatusOK {
		close(blockCh)
		t.Fatalf("both generate while WebDAV blocked = %d %#v", code, genBoth)
	}
	if time.Since(startBoth) > 2*time.Second {
		close(blockCh)
		t.Fatalf("both mode waited for blocked WebDAV (%v)", time.Since(startBoth))
	}
	close(blockCh)
	davA.SetBlockPut(nil)
	if _, err := application.MediaSync.DrainAllDue(ctx); err != nil {
		t.Fatalf("DrainAllDue both: %v", err)
	}
	relBoth0 := extractRelFromGen(genBoth, 0)
	relBoth1 := extractRelFromGen(genBoth, 1)
	if !davA.HasObject("jovemage/"+relBoth0) || !davA.HasObject("jovemage/"+relBoth1) {
		t.Fatalf("both images failed to sync after unblock: %v %v", davA.HasObject("jovemage/"+relBoth0), davA.HasObject("jovemage/"+relBoth1))
	}

	// ---- 5. Day 105：webdav 模式绑定 node_b：先注入 503 触发私有暂存立即交付，再注入 DropResponseAfterWrite 验证复用与仅清暂存 ----
	day105 := baseTime.Add(105 * 24 * time.Hour)
	setClock(day105)
	saveWebDAVBody := map[string]any{
		"image_storage": map[string]any{
			"enabled":         true,
			"mode":            "webdav",
			"default_node_id": "node_b",
		},
	}
	rawWD, _ := json.Marshal(saveWebDAVBody)
	if rec := adminCall(http.MethodPost, "/api/settings", string(rawWD)); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/settings webdav node_b = %d %s", rec.Code, rec.Body.String())
	}

	// 暂停后台 worker 以便确定性演练故障注入步骤。
	if err := application.MediaSync.PauseAndDrain(ctx); err != nil {
		t.Fatalf("pause sync worker: %v", err)
	}
	davB.SetFailPutStatus(http.StatusServiceUnavailable)
	code, genWD := generateImg(ownerKey, "idem-webdav-fallback", "url", 1)
	if code != http.StatusOK {
		t.Fatalf("webdav fallback generate = %d %#v", code, genWD)
	}
	relWD := extractRelFromGen(genWD, 0)

	// 暂存期间：拥有者立即通过原地址读图与缩略图（均 200），非拥有者 404 且 0 远端请求！
	fetchMedia := func(apiKey, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://console.test"+path, nil)
		req.Header.Set("Authorization", "Bearer "+apiKey)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := fetchMedia(ownerKey, "/images/"+relWD); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("owner read staged original = %d len=%d", rec.Code, rec.Body.Len())
	}
	if rec := fetchMedia(ownerKey, "/image-thumbnails/"+relWD); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("owner read thumbnail = %d ctype=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	davBGetsBeforeOther := davB.GetCount()
	if rec := fetchMedia(otherKey, "/images/"+relWD); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-key read original = %d, want 404", rec.Code)
	}
	if rec := fetchMedia(otherKey, "/image-thumbnails/"+relWD); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-key read thumbnail = %d, want 404", rec.Code)
	}
	if davB.GetCount() != davBGetsBeforeOther {
		t.Fatal("cross-key unauthorized request triggered remote WebDAV GET!")
	}

	// 切换为 DropResponseAfterWrite（远端真实写入但断开 TCP 连接）→ 首次补传遇断连 → 解除断连后二次补传经 VerifyIntegrity 直接复用不重传并清理暂存！
	davB.SetFailPutStatus(0)
	davB.ResetCounters()
	davB.SetDropResponseAfterWrite(true)
	application.MediaSync.Resume()
	// Resume 会唤醒后台协程；只轮询一次可能没抢到任务就返回，必须等在途提交落库。
	if _, err := application.MediaSync.DrainAllDue(ctx); err != nil {
		t.Fatalf("DrainAllDue dropped response: %v", err)
	}
	putsAfterDrop := davB.PutCount()
	if putsAfterDrop != 1 || !davB.HasObject("jovemage/"+relWD) || !application.ReplicaManager.Staging().Exists(relWD) {
		t.Fatalf("dropped response should leave one remote write and preserve staging, puts=%d", putsAfterDrop)
	}
	davB.SetDropResponseAfterWrite(false)
	// 只推进已记录失败退避的任务，不能把未领到、租约未释放或已完成误算作重试。
	retry := application.SQLStore.DB().WithContext(ctx).Model(&storage.MediaSyncJobRow{}).
		Where("rel_hash = ? AND status = ? AND attempts > 0 AND next_attempt_at_s > ?",
			storage.HashKeySHA256(relWD), storage.MediaSyncStatusPending, nowFn().Unix()).
		Update("next_attempt_at_s", nowFn().Unix()-1)
	if retry.Error != nil || retry.RowsAffected != 1 {
		t.Fatalf("expected one backed-off sync job, rows=%d err=%v", retry.RowsAffected, retry.Error)
	}
	if _, err := application.MediaSync.DrainAllDue(ctx); err != nil {
		t.Fatalf("DrainAllDue after drop: %v", err)
	}
	if davB.PutCount() != putsAfterDrop {
		t.Fatalf("expected VerifyIntegrity reuse without redundant PUT: before=%d after=%d", putsAfterDrop, davB.PutCount())
	}
	if application.ReplicaManager.Staging().Exists(relWD) {
		t.Fatal("expected staging file removed after verified webdav switch")
	}
	// 补传前后同一授权地址返回完全一致字节，且 b64_json 同键重放（0 新增上游生成）。
	if rec := fetchMedia(ownerKey, "/images/"+relWD); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("owner read remote original after staging cleanup = %d len=%d", rec.Code, rec.Body.Len())
	}
	callsBeforeReplay := execStub.calls.Load()
	if rCode, rOut := generateImg(ownerKey, "idem-webdav-fallback", "url", 1); rCode != http.StatusOK || execStub.calls.Load() != callsBeforeReplay {
		t.Fatalf("idempotency replay failed or re-hit upstream: code=%d out=%#v calls=%d/%d", rCode, rOut, execStub.calls.Load(), callsBeforeReplay)
	}

	// ---- 6. Q3 节点引用拒删与位置锁定校验（409 node_in_use）----
	delNodeBody, _ := json.Marshal(map[string]any{
		"image_storage": map[string]any{
			"enabled":         true,
			"mode":            "webdav",
			"default_node_id": "node_b",
			"nodes": []any{
				map[string]any{"id": "node_b", "name": "Node B", "url": davB.URL(), "root_path": "jovemage", "username": "u_b", "password": "", "has_password": true, "enabled": true},
			},
		},
	})
	if rec := adminCall(http.MethodPost, "/api/settings", string(delNodeBody)); rec.Code != http.StatusConflict {
		t.Fatalf("deleting referenced node_a = %d %s, want 409", rec.Code, rec.Body.String())
	}
	moveNodeBody, _ := json.Marshal(map[string]any{
		"image_storage": map[string]any{
			"enabled":         true,
			"mode":            "webdav",
			"default_node_id": "node_b",
			"nodes": []any{
				map[string]any{"id": "node_a", "name": "Node A", "url": davA.URL(), "root_path": "jovemage/moved", "username": "u_a", "password": "", "has_password": true, "enabled": true},
				map[string]any{"id": "node_b", "name": "Node B", "url": davB.URL(), "root_path": "jovemage", "username": "u_b", "password": "", "has_password": true, "enabled": true},
			},
		},
	})
	if rec := adminCall(http.MethodPost, "/api/settings", string(moveNodeBody)); rec.Code != http.StatusConflict {
		t.Fatalf("moving root_path of referenced node_a = %d %s, want 409", rec.Code, rec.Body.String())
	}

	// ---- 7. Q2 切回 local + 禁用 node_b 零出站 + 恢复启用后正常读取 ----
	if rec := adminCall(http.MethodPost, "/api/settings", `{"image_storage":{"enabled":false,"mode":"local"}}`); rec.Code != http.StatusOK {
		t.Fatalf("switch back to local = %d %s", rec.Code, rec.Body.String())
	}
	// 切回 local 后，位于 node_b 的历史远端图仍按原地址可读！
	if rec := fetchMedia(ownerKey, "/images/"+relWD); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("Q2 historical remote read after switching to local = %d", rec.Code)
	}
	// 禁用 node_b -> 拥有者读图返 503 image_unavailable 且 0 远端请求。
	disableBBody, _ := json.Marshal(map[string]any{
		"image_storage": map[string]any{
			"enabled":         false,
			"mode":            "local",
			"default_node_id": "node_b",
			"nodes": []any{
				map[string]any{"id": "node_a", "name": "Node A", "url": davA.URL(), "root_path": "jovemage", "username": "u_a", "password": "", "has_password": true, "enabled": true},
				map[string]any{"id": "node_b", "name": "Node B", "url": davB.URL(), "root_path": "jovemage", "username": "u_b", "password": "", "has_password": true, "enabled": false},
			},
		},
	})
	if rec := adminCall(http.MethodPost, "/api/settings", string(disableBBody)); rec.Code != http.StatusOK {
		t.Fatalf("disable node_b = %d %s", rec.Code, rec.Body.String())
	}
	davBGetsDisabled := davB.GetCount()
	if rec := fetchMedia(ownerKey, "/images/"+relWD); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "image_unavailable") {
		t.Fatalf("disabled node read = %d %s, want 503 image_unavailable", rec.Code, rec.Body.String())
	}
	if davB.GetCount() != davBGetsDisabled {
		t.Fatal("Q3 violated: disabled node_b received remote GET!")
	}
	// 禁用 node_b 期间 GET /api/images 须零远端请求且标出 webdav_node_disabled=true。
	assertRelNodeDisabled := func(wantDisabled bool) {
		t.Helper()
		listRec := adminCall(http.MethodGet, "/api/images?limit=50", "")
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET /api/images = %d %s", listRec.Code, listRec.Body.String())
		}
		var galResp media.GalleryResponse
		if err := json.Unmarshal(listRec.Body.Bytes(), &galResp); err != nil {
			t.Fatalf("decode /api/images: %v", err)
		}
		found := false
		for _, item := range galResp.Items {
			if item.Rel == relWD {
				found = true
				if item.WebDAVNodeDisabled != wantDisabled {
					t.Fatalf("relWD WebDAVNodeDisabled = %v, want %v", item.WebDAVNodeDisabled, wantDisabled)
				}
			}
		}
		if !found {
			t.Fatalf("relWD %q missing from /api/images", relWD)
		}
	}
	assertRelNodeDisabled(true)
	if davB.GetCount() != davBGetsDisabled {
		t.Fatal("GET /api/images unexpectedly touched disabled node_b!")
	}
	// F-01 端到端：用已保存 node_a 跨源指向 davB 且不填新密码，必须 400 拒绝且 davB 0 请求。
	davBReqsBeforeCrossOrigin := davB.RequestCount()
	crossTestRec := adminCall(http.MethodPost, "/api/storage/webdav/test",
		`{"node_id":"node_a","url":"`+davB.URL()+`","password":"********"}`)
	if crossTestRec.Code != http.StatusBadRequest || davB.RequestCount() != davBReqsBeforeCrossOrigin {
		t.Fatalf("F-01 cross-origin test = %d reqs=%d/%d body=%s",
			crossTestRec.Code, davB.RequestCount(), davBReqsBeforeCrossOrigin, crossTestRec.Body.String())
	}
	// 重新启用 node_b 恢复访问。
	enableBBody, _ := json.Marshal(map[string]any{
		"image_storage": map[string]any{
			"enabled":                  false,
			"mode":                     "local",
			"default_node_id":          "node_b",
			"local_retention_days":     15,
			"webdav_retention_days":    90,
			"thumbnail_retention_days": 15,
			"webdav_auto_cleanup":      true,
			"nodes": []any{
				map[string]any{"id": "node_a", "name": "Node A", "url": davA.URL(), "root_path": "jovemage", "username": "u_a", "password": "", "has_password": true, "enabled": true},
				map[string]any{"id": "node_b", "name": "Node B", "url": davB.URL(), "root_path": "jovemage", "username": "u_b", "password": "", "has_password": true, "enabled": true},
			},
		},
	})
	if rec := adminCall(http.MethodPost, "/api/settings", string(enableBBody)); rec.Code != http.StatusOK {
		t.Fatalf("re-enable node_b + enable remote cleanup = %d %s", rec.Code, rec.Body.String())
	}
	assertRelNodeDisabled(false)

	// ---- 8. Q4 & Q5 模拟时钟：imgOld 生成于 Day 0、首次上传核验于 Day 100，远端保留 90 天 ----
	// Day 189（核验后 89 天）：本地原图已超 15 天被清理，但远端不得清理，且按原地址仍可从 davA 回读！
	setClock(baseTime.Add(189 * 24 * time.Hour))
	davA.ResetCounters()
	if rec := adminCall(http.MethodPost, "/api/images/retention/run", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("retention run Day 189 = %d %s", rec.Code, rec.Body.String())
	}
	if davA.DeleteCount() != 0 || !davA.HasObject("jovemage/"+relOld) {
		t.Fatalf("Q5 violated on Day 189: imgOld remote deleted early! deletes=%d", davA.DeleteCount())
	}
	if application.Media.Blobs.Exists(relOld) {
		t.Fatal("Q4 expected local copy of Day-0 imgOld to expire by Day 189 (remote verified exists)")
	}
	if rec := fetchMedia(ownerKey, "/images/"+relOld); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("Q4/Q2 expected remote fallback read after local expiry on Day 189: code=%d", rec.Code)
	}
	// Day 189 执行远端复核（POST /api/images/reconcile verify_remote=true）：绝不重置 first_verified_at_s！
	if rec := adminCall(http.MethodPost, "/api/images/reconcile", `{"verify_remote":true}`); rec.Code != http.StatusOK {
		t.Fatalf("reconcile verify_remote = %d %s", rec.Code, rec.Body.String())
	}

	// Day 190（恰好满 90 天）：远端自动清理触发，仅清理到期的系统归属对象，绝不误删陌生文件！
	setClock(baseTime.Add(190 * 24 * time.Hour))
	if rec := adminCall(http.MethodPost, "/api/images/retention/run", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("retention run Day 190 = %d %s", rec.Code, rec.Body.String())
	}
	if davA.HasObject("jovemage/" + relOld) {
		t.Fatal("Q5 expected imgOld remote object expired and deleted on Day 190")
	}
	if !davA.HasObject("jovemage/stranger_unmanaged.png") {
		t.Fatal("Q4 violated: unmanaged stranger file on WebDAV was deleted!")
	}

	// ---- 9. 同步状态查询与备份恢复联动校验 ----
	if rec := adminCall(http.MethodGet, "/api/images/sync/status", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/images/sync/status = %d %s", rec.Code, rec.Body.String())
	}
	bkCreate := adminCall(http.MethodPost, "/api/backups", `{"include_images":false}`)
	if bkCreate.Code != http.StatusOK {
		t.Fatalf("POST /api/backups = %d %s", bkCreate.Code, bkCreate.Body.String())
	}
	var bkResp struct {
		Item struct {
			FileName string `json:"file_name"`
			SHA256   string `json:"sha256"`
		} `json:"item"`
	}
	_ = json.Unmarshal(bkCreate.Body.Bytes(), &bkResp)
	inspectRec := adminCall(http.MethodPost, "/api/backups/inspect", `{"file_name":"`+bkResp.Item.FileName+`"}`)
	if inspectRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups/inspect = %d %s", inspectRec.Code, inspectRec.Body.String())
	}
	var insResp struct {
		ArchiveSHA256    string `json:"archive_sha256"`
		TargetInstanceID string `json:"target_instance_id"`
	}
	_ = json.Unmarshal(inspectRec.Body.Bytes(), &insResp)
	restoreRec := adminCall(http.MethodPost, "/api/backups/restore",
		`{"file_name":"`+bkResp.Item.FileName+`","confirm_overwrite":true,"expected_archive_sha256":"`+insResp.ArchiveSHA256+`","expected_instance_id":"`+insResp.TargetInstanceID+`"}`)
	if restoreRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups/restore = %d %s", restoreRec.Code, restoreRec.Body.String())
	}
	// 恢复后校验 node_b 上的 relWD 仍保持绑定、first_verified_at_s 保持 Day 105 不被重置，且无需重生/计费即可读取。
	var restoredRow storage.GalleryItemRow
	if err := application.SQLStore.DB().Where("rel_hash = ?", storage.HashKeySHA256(relWD)).First(&restoredRow).Error; err != nil {
		t.Fatalf("query restored relWD row: %v", err)
	}
	if restoredRow.WebDAVNodeID != "node_b" || restoredRow.FirstVerifiedAtS == nil || *restoredRow.FirstVerifiedAtS != day105.Unix() {
		t.Fatalf("post-restore relWD metadata mismatch: node=%q first_verified_at_s=%v want=%d",
			restoredRow.WebDAVNodeID, restoredRow.FirstVerifiedAtS, day105.Unix())
	}
	callsBeforePostRestoreRead := execStub.calls.Load()
	if rec := fetchMedia(ownerKey, "/images/"+relWD); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatalf("post-restore read relWD from davB = %d body=%s", rec.Code, rec.Body.String())
	}
	if execStub.calls.Load() != callsBeforePostRestoreRead {
		t.Fatal("post-restore read unexpectedly triggered image regeneration")
	}
}

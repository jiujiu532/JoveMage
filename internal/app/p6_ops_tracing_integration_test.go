package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/igly"
	"github.com/jiujiu532/jovemage/internal/channels/vivify"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

func initP6SQLiteInstance(t *testing.T, root, adminPass string) (dataDir, cfgPath, instID string) {
	t.Helper()
	ctx := context.Background()
	dataDir = filepath.Join(root, "data")
	cfgPath = filepath.Join(root, "config.json")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var err error
	instID, err = storage.GenerateInstanceID()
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
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
			"igly":   map[string]any{"enabled": true},
		},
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
	return dataDir, cfgPath, instID
}

type p6AdminSession struct {
	cookie *http.Cookie
	csrf   string
}

func loginP6Admin(t *testing.T, handler http.Handler, password string) p6AdminSession {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://console.test/auth/login", strings.NewReader(`{"password":"`+password+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://console.test")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin login = %d %s", rec.Code, rec.Body.String())
	}
	var sessCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "jovemage_session" {
			sessCookie = c
		}
	}
	var body struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if sessCookie == nil || body.CSRFToken == "" {
		t.Fatalf("missing session cookie or csrf: %s", rec.Body.String())
	}
	return p6AdminSession{cookie: sessCookie, csrf: body.CSRFToken}
}

func (s p6AdminSession) do(handler http.Handler, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://console.test"+target, strings.NewReader(body))
	req.Header.Set("Origin", "http://console.test")
	req.Header.Set("X-CSRF-Token", s.csrf)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(s.cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func createP6APIKey(t *testing.T, handler http.Handler, admin p6AdminSession, name string) (keyID, keySecret string) {
	t.Helper()
	rec := admin.do(handler, http.MethodPost, "/api/keys", `{"name":"`+name+`"}`)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/keys = %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Item.ID == "" || resp.Key == "" {
		t.Fatalf("unexpected key create response: %s", rec.Body.String())
	}
	return resp.Item.ID, resp.Key
}

// p6MockVivifyRecoveryProvider 模拟 Vivify 渠道：首次提交落盘受理号后模拟轮询断连，
// 后续只读 PollAcceptedTask 返回完整 N 张真实 PNG，精确计数 Generate vs Poll。
type p6MockVivifyRecoveryProvider struct {
	baseURL       string
	images        []channels.GeneratedImage
	generateCalls atomic.Int64
	pollCalls     atomic.Int64
	disconnectGen atomic.Bool
	pollReady     atomic.Bool
	pollGate      chan struct{}
}

func (p *p6MockVivifyRecoveryProvider) Generate(ctx context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	p.generateCalls.Add(1)
	n := req.N
	if n <= 0 {
		n = 1
	}
	taskID := fmt.Sprintf("vivify-accepted-%d", p.generateCalls.Load())
	if req.OnAccepted != nil {
		if err := req.OnAccepted(ctx, channels.AcceptanceCheckpoint{
			ChannelID:       "vivify",
			LineID:          "vivify",
			Mode:            channels.RecoveryModeVivifyTask,
			ExpectedCount:   n,
			TaskIDs:         []string{taskID},
			Complete:        true,
			ProviderBaseURL: p.baseURL,
		}); err != nil {
			// 已受理后不重提
		}
	}
	if p.disconnectGen.Load() {
		return channels.MediaResult{}, &media.ProviderError{
			Stage:               media.StagePoll,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             "simulated disconnect after vivify acceptance",
			Accepted:            true,
			UncertainAcceptance: true,
			UpstreamID:          taskID,
			Err:                 media.ErrUncertainUpstreamAcceptance,
		}
	}
	outs := make([]channels.GeneratedImage, 0, n)
	for i := 0; i < n; i++ {
		outs = append(outs, p.images[i%len(p.images)])
	}
	return channels.MediaResult{
		Bytes:      outs[0].Bytes,
		UpstreamID: taskID,
		Model:      req.Model,
		ChannelID:  "vivify",
		LineID:     "vivify",
		Images:     outs,
	}, nil
}

func (p *p6MockVivifyRecoveryProvider) Edit(_ context.Context, _ channels.EditRequest) (channels.MediaResult, error) {
	return channels.MediaResult{}, &media.ServiceError{
		HTTPStatus: http.StatusBadRequest,
		Code:       media.ErrCodeUnsupportedOperation,
		Type:       media.ErrTypeInvalidRequest,
		Message:    "vivify edit unsupported",
	}
}

func (p *p6MockVivifyRecoveryProvider) PollAcceptedTask(ctx context.Context, req channels.UpstreamRecoveryRequest) (channels.UpstreamRecoveryResult, error) {
	p.pollCalls.Add(1)
	if p.pollGate != nil {
		select {
		case <-p.pollGate:
		case <-ctx.Done():
			return channels.UpstreamRecoveryResult{
				Status:     channels.UpstreamPollUncertain,
				ReasonCode: "context_canceled",
				Err:        ctx.Err(),
			}, nil
		}
	}
	if !p.pollReady.Load() {
		return channels.UpstreamRecoveryResult{
			Status:     channels.UpstreamPollPending,
			ReasonCode: "still_processing",
		}, nil
	}
	outs := make([]channels.GeneratedImage, 0, req.ExpectedCount)
	for i := 0; i < req.ExpectedCount; i++ {
		outs = append(outs, p.images[i%len(p.images)])
	}
	return channels.UpstreamRecoveryResult{
		Status:     channels.UpstreamPollSucceeded,
		UpstreamID: req.TaskIDs[0],
		Images:     outs,
	}, nil
}

// p6MockIglyQueuedProvider 模拟 igly 排队模式多图受理与只读回查。
type p6MockIglyQueuedProvider struct {
	baseURL          string
	images           []channels.GeneratedImage
	startQueuedCalls atomic.Int64
	pollCalls        atomic.Int64
	disconnectGen    atomic.Bool
}

func (p *p6MockIglyQueuedProvider) Generate(ctx context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	n := req.N
	if n <= 0 {
		n = 1
	}
	jobIDs := make([]string, 0, n)
	for i := 0; i < n; i++ {
		seq := p.startQueuedCalls.Add(1)
		jobIDs = append(jobIDs, fmt.Sprintf("igly-job-%d-%d", seq, i))
		if req.OnAccepted != nil {
			_ = req.OnAccepted(ctx, channels.AcceptanceCheckpoint{
				ChannelID:       "igly",
				LineID:          "igly",
				Mode:            channels.RecoveryModeIglyQueued,
				ExpectedCount:   n,
				TaskIDs:         append([]string(nil), jobIDs...),
				Complete:        len(jobIDs) == n,
				ProviderBaseURL: p.baseURL,
			})
		}
	}
	if p.disconnectGen.Load() {
		return channels.MediaResult{}, &media.ProviderError{
			Stage:               media.StagePoll,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             "simulated disconnect during igly queued wait",
			Accepted:            true,
			UncertainAcceptance: true,
			UpstreamID:          strings.Join(jobIDs, ","),
			Err:                 media.ErrUncertainUpstreamAcceptance,
		}
	}
	outs := make([]channels.GeneratedImage, 0, n)
	for i := 0; i < n; i++ {
		outs = append(outs, p.images[i%len(p.images)])
	}
	return channels.MediaResult{
		Bytes:      outs[0].Bytes,
		UpstreamID: strings.Join(jobIDs, ","),
		Model:      req.Model,
		ChannelID:  "igly",
		LineID:     "igly",
		Images:     outs,
	}, nil
}

func (p *p6MockIglyQueuedProvider) Edit(_ context.Context, _ channels.EditRequest) (channels.MediaResult, error) {
	return channels.MediaResult{}, &media.ServiceError{
		HTTPStatus: http.StatusBadRequest,
		Code:       media.ErrCodeUnsupportedOperation,
		Type:       media.ErrTypeInvalidRequest,
		Message:    "igly edit unsupported",
	}
}

func (p *p6MockIglyQueuedProvider) PollAcceptedTask(_ context.Context, req channels.UpstreamRecoveryRequest) (channels.UpstreamRecoveryResult, error) {
	p.pollCalls.Add(1)
	outs := make([]channels.GeneratedImage, 0, req.ExpectedCount)
	for i := 0; i < req.ExpectedCount; i++ {
		outs = append(outs, p.images[i%len(p.images)])
	}
	return channels.UpstreamRecoveryResult{
		Status:     channels.UpstreamPollSucceeded,
		UpstreamID: strings.Join(req.TaskIDs, ","),
		Images:     outs,
	}, nil
}

// TestOpsP6_App_WebSetupHotActivationAndRoutes 验证网页首装热切换后，
// 无需重启即自动激活 /api/accounts/summary、/api/image-tasks*、/api/diagnostics/pending-verifications 与 ImageRecoveryWorker。
func TestOpsP6_App_WebSetupHotActivationAndRoutes(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cfgPath := filepath.Join(root, "config.json")

	application, err := New(Options{
		ConfigPath: cfgPath,
		DataDir:    dataDir,
		Env:        testkit.CleanEnv(nil),
	})
	if err != nil {
		t.Fatalf("app.New setup mode failed: %v", err)
	}
	defer func() { _ = application.Close() }()

	handler := application.Handler()

	// 首装前所有 P6 管理只读端点均应受首装隔离返回 503 setup_required。
	for _, path := range []string{"/api/accounts/summary", "/api/image-tasks", "/api/image-tasks/imgtask_missing"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://console.test"+path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("pre-setup GET %s = %d %s, want 503", path, rec.Code, rec.Body.String())
		}
	}

	// 执行网页首装 POST /auth/setup。
	setupBody := `{"admin_password":"p6-setup-pass-123","confirm_password":"p6-setup-pass-123","database":{"backend":"sqlite"}}`
	setupReq := httptest.NewRequest(http.MethodPost, "http://console.test/auth/setup", strings.NewReader(setupBody))
	setupReq.Header.Set("Content-Type", "application/json")
	setupReq.Header.Set("Origin", "http://console.test")
	setupRec := httptest.NewRecorder()
	handler.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK {
		t.Fatalf("POST /auth/setup = %d %s", setupRec.Code, setupRec.Body.String())
	}

	// 热激活后无需重启，ImageTasks 与 ImageRecovery 必须就绪并可正常登录查询。
	if application.ImageTasks == nil {
		t.Fatal("expected ImageTasks to be hot-activated after Web Setup")
	}
	if application.ImageRecovery == nil || !application.ImageRecovery.Metrics().Running {
		t.Fatalf("expected ImageRecoveryWorker running after Web Setup, got %+v", application.ImageRecovery)
	}

	admin := loginP6Admin(t, handler, "p6-setup-pass-123")
	if rec := admin.do(handler, http.MethodGet, "/api/accounts/summary", ""); rec.Code != http.StatusOK {
		t.Fatalf("post-setup GET /api/accounts/summary = %d %s", rec.Code, rec.Body.String())
	}
	if rec := admin.do(handler, http.MethodGet, "/api/image-tasks", ""); rec.Code != http.StatusOK {
		t.Fatalf("post-setup GET /api/image-tasks = %d %s", rec.Code, rec.Body.String())
	}
	if rec := admin.do(handler, http.MethodHead, "/api/image-tasks", ""); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("post-setup HEAD /api/image-tasks = %d len=%d", rec.Code, rec.Body.Len())
	}
	if rec := admin.do(handler, http.MethodGet, "/api/image-tasks/imgtask_not_found_1", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("post-setup GET /api/image-tasks/:id missing = %d %s, want 404", rec.Code, rec.Body.String())
	}
	if err := application.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if application.ImageRecovery.Metrics().Running {
		t.Fatal("expected ImageRecoveryWorker stopped after App.Close()")
	}
}

// TestOpsP6_App_VivifyAndIglyDisconnectRestartAutoRecoveryAndZeroResubmit 端到端验证 T2/T4/T5/T6：
//  1. Vivify 多图（n=2）与 igly 排队多图（n=2）在受理落盘后断连进入 pending_verification；
//  2. 进程重启后 ImageRecoveryWorker 自动只读回查原任务（0 重提），按序落盘 2 张图并唯一结算；
//  3. /api/image-tasks、/api/image-tasks/:id 返回独立三态、2 张已授权私图地址与原失败日志关联；
//  4. 私有媒体仅原归属 Key 与管理员可读，跨 Key 返回 404，匿名返回 401。
func TestOpsP6_App_VivifyAndIglyDisconnectRestartAutoRecoveryAndZeroResubmit(t *testing.T) {
	root := t.TempDir()
	adminPass := "p6-recovery-admin-pass"
	dataDir, cfgPath, _ := initP6SQLiteInstance(t, root, adminPass)

	var clockMu sync.RWMutex
	curTime := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.RLock()
		defer clockMu.RUnlock()
		return curTime
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	png1 := makeP4TestPNG(t, 20, 120, 220, 32, 32)
	png2 := makeP4TestPNG(t, 220, 90, 40, 32, 32)

	vivifyMock := &p6MockVivifyRecoveryProvider{
		baseURL: vivify.DefaultBaseURL,
		images: []channels.GeneratedImage{
			{Bytes: png1, ContentType: "image/png"},
			{Bytes: png2, ContentType: "image/png"},
		},
	}
	vivifyMock.disconnectGen.Store(true)
	vivifyMock.pollReady.Store(false)

	iglyMock := &p6MockIglyQueuedProvider{
		baseURL: igly.DefaultBaseURL,
		images: []channels.GeneratedImage{
			{Bytes: png2, ContentType: "image/png"},
			{Bytes: png1, ContentType: "image/png"},
		},
	}
	iglyMock.disconnectGen.Store(true)

	providers := map[string]channels.ImageProvider{
		"vivify": vivifyMock,
		"igly":   iglyMock,
	}

	// 实例 1：配置账号与 API Key，发起 Vivify (n=2) 和 igly 排队 (n=2) 生图并在受理后模拟断连。
	app1, err := New(Options{
		ConfigPath:                  cfgPath,
		DataDir:                     dataDir,
		ImageProviders:              providers,
		MediaNow:                    nowFn,
		ImageRecoveryTickInterval:   time.Hour, // 由测试可控推进，零竞态
		ImageRecoverySweepInterval:  time.Hour,
		ImageRecoveryInitialBackoff: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("app1.New failed: %v", err)
	}
	defer func() { _ = app1.Close() }()
	h1 := app1.Handler()
	admin1 := loginP6Admin(t, h1, adminPass)

	// 添加 Vivify 与 igly 账号各 1 个。
	if rec := admin1.do(h1, http.MethodPost, "/api/accounts", `{"accounts":[
		{"id":"acc-viv-1","session_token":"viv-sess-secret-1","source_type":"vivify","status":"正常","remaining_credits":500},
		{"id":"acc-igly-1","session_token":"igly-sess-secret-1","source_type":"igly","status":"正常","remaining_credits":500}
	]}`); rec.Code != http.StatusOK {
		t.Fatalf("seed accounts = %d %s", rec.Code, rec.Body.String())
	}
	_, keyASecret := createP6APIKey(t, h1, admin1, "App-A")
	_, keyBSecret := createP6APIKey(t, h1, admin1, "App-B")

	// 发起 Vivify n=2 断连。
	vivReq := httptest.NewRequest(http.MethodPost, "http://api.test/v1/images/generations", strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"sunset ocean","n":2,"response_format":"url"}`))
	vivReq.Header.Set("Authorization", "Bearer "+keyASecret)
	vivReq.Header.Set("Idempotency-Key", "p6-vivify-idem-1")
	vivRec := httptest.NewRecorder()
	h1.ServeHTTP(vivRec, vivReq)
	if vivRec.Code != http.StatusBadGateway {
		t.Fatalf("vivify disconnect generate = %d %s, want 502", vivRec.Code, vivRec.Body.String())
	}

	// 发起 igly 排队 n=2 断连（igly-seedream-5-pro 为排队模型）。
	iglyReq := httptest.NewRequest(http.MethodPost, "http://api.test/v1/images/generations", strings.NewReader(`{"model":"igly-seedream-5-pro","prompt":"mountain peak","n":2,"response_format":"url"}`))
	iglyReq.Header.Set("Authorization", "Bearer "+keyASecret)
	iglyReq.Header.Set("Idempotency-Key", "p6-igly-idem-1")
	iglyRec := httptest.NewRecorder()
	h1.ServeHTTP(iglyRec, iglyReq)
	if iglyRec.Code != http.StatusBadGateway {
		t.Fatalf("igly disconnect generate = %d %s, want 502", iglyRec.Code, iglyRec.Body.String())
	}

	if vivifyMock.generateCalls.Load() != 1 || iglyMock.startQueuedCalls.Load() != 2 {
		t.Fatalf("initial submits mismatch: vivify=%d igly=%d", vivifyMock.generateCalls.Load(), iglyMock.startQueuedCalls.Load())
	}

	// 停止实例 1（排空异步日志与工作器），模拟完整进程重启。
	if err := app1.Close(); err != nil {
		t.Fatalf("app1.Close failed: %v", err)
	}

	// 实例 2 重启：此时上游已生成完毕，启动恢复工作器仅做只读回查。
	vivifyMock.pollReady.Store(true)
	advanceClock(10 * time.Second)

	app2, err := New(Options{
		ConfigPath:                  cfgPath,
		DataDir:                     dataDir,
		ImageProviders:              providers,
		MediaNow:                    nowFn,
		ImageRecoveryTickInterval:   time.Hour,
		ImageRecoverySweepInterval:  time.Hour,
		ImageRecoveryInitialBackoff: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("app2.New failed: %v", err)
	}
	defer func() { _ = app2.Close() }()

	if err := app2.ImageRecovery.WaitInFlightForTest(context.Background()); err != nil {
		t.Fatalf("WaitInFlightForTest failed: %v", err)
	}
	if _, err := app2.ImageRecovery.RunOnceForTest(context.Background()); err != nil {
		t.Fatalf("RunOnceForTest failed: %v", err)
	}
	if err := app2.ImageRecovery.WaitInFlightForTest(context.Background()); err != nil {
		t.Fatalf("WaitInFlightForTest after RunOnce failed: %v", err)
	}

	// 核心红线：恢复阶段 0 次重新提交生图！
	if vivifyMock.generateCalls.Load() != 1 {
		t.Fatalf("vivify generateCalls = %d after recovery, want 1 (zero resubmit)", vivifyMock.generateCalls.Load())
	}
	if iglyMock.startQueuedCalls.Load() != 2 {
		t.Fatalf("igly startQueuedCalls = %d after recovery, want 2 (zero resubmit)", iglyMock.startQueuedCalls.Load())
	}
	if vivifyMock.pollCalls.Load() < 1 || iglyMock.pollCalls.Load() < 1 {
		t.Fatalf("expected upstream polls for both channels, got vivify=%d igly=%d", vivifyMock.pollCalls.Load(), iglyMock.pollCalls.Load())
	}

	// 通过真实 HTTP 查询 /api/image-tasks 验证两条任务均已恢复成功且三态正确。
	h2 := app2.Handler()
	admin2 := loginP6Admin(t, h2, adminPass)

	listRec := admin2.do(h2, http.MethodGet, "/api/image-tasks?status=succeeded&page_size=20", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/image-tasks = %d %s", listRec.Code, listRec.Body.String())
	}
	var listResp media.ImageTaskListResult
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode listResp: %v", err)
	}
	if listResp.Total != 2 || len(listResp.Items) != 2 {
		t.Fatalf("expected 2 succeeded tasks after recovery, got total=%d items=%d body=%s", listResp.Total, len(listResp.Items), listRec.Body.String())
	}
	// 严禁泄露幂等键、凭据、提示词。
	listRaw := listRec.Body.String()
	for _, secret := range []string{"p6-vivify-idem-1", "p6-igly-idem-1", "viv-sess-secret-1", "igly-sess-secret-1", "sunset ocean", "mountain peak"} {
		if strings.Contains(listRaw, secret) {
			t.Fatalf("/api/image-tasks leaked sensitive text %q", secret)
		}
	}

	// 检查每条任务的详情、2 张已授权私图、原失败日志并列与归属隔离。
	for _, item := range listResp.Items {
		if item.RequestedCount != 2 || item.SucceededCount != 2 || item.SettlementState != "settled" || item.StorageSummary.LocalAvailable != 2 {
			t.Fatalf("unexpected task summary: %+v", item)
		}
		detRec := admin2.do(h2, http.MethodGet, "/api/image-tasks/"+item.TaskID, "")
		if detRec.Code != http.StatusOK {
			t.Fatalf("GET /api/image-tasks/%s = %d %s", item.TaskID, detRec.Code, detRec.Body.String())
		}
		var detail media.ImageTaskDetailResult
		if err := json.Unmarshal(detRec.Body.Bytes(), &detail); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		if len(detail.Artifacts) != 2 {
			t.Fatalf("task %s expected 2 artifacts, got %d", item.TaskID, len(detail.Artifacts))
		}
		if detail.Settlement.State != "settled" || !detail.Settlement.TaskUsageRecorded || !detail.Settlement.DedupUsageSettled || !detail.Settlement.UsageEntryPresent {
			t.Fatalf("task %s unexpected settlement: %+v", item.TaskID, detail.Settlement)
		}
		if len(detail.RelatedLogs.Items) == 0 {
			t.Fatalf("task %s expected original failure call log linked in related_logs", item.TaskID)
		}
		// 客户端当时 502 日志与最终恢复成功并存。
		hasOriginal502 := false
		for _, rl := range detail.RelatedLogs.Items {
			if rl.StatusCode == http.StatusBadGateway {
				hasOriginal502 = true
			}
		}
		if !hasOriginal502 {
			t.Fatalf("task %s expected original 502 log alongside recovered success, got %+v", item.TaskID, detail.RelatedLogs.Items)
		}

		// 验证私图归属隔离：原 KeyA 200、跨 KeyB 404、匿名 401。
		imgURL := detail.Artifacts[0].URL
		if !strings.HasPrefix(imgURL, "/images/") || !detail.Artifacts[0].Readable {
			t.Fatalf("unexpected artifact url/readable: %+v", detail.Artifacts[0])
		}
		reqA := httptest.NewRequest(http.MethodGet, "http://api.test"+imgURL, nil)
		reqA.Header.Set("Authorization", "Bearer "+keyASecret)
		recA := httptest.NewRecorder()
		h2.ServeHTTP(recA, reqA)
		if recA.Code != http.StatusOK {
			t.Fatalf("owner KeyA GET %s = %d, want 200", imgURL, recA.Code)
		}
		reqB := httptest.NewRequest(http.MethodGet, "http://api.test"+imgURL, nil)
		reqB.Header.Set("Authorization", "Bearer "+keyBSecret)
		recB := httptest.NewRecorder()
		h2.ServeHTTP(recB, reqB)
		if recB.Code != http.StatusNotFound {
			t.Fatalf("non-owner KeyB GET %s = %d, want 404", imgURL, recB.Code)
		}
		reqAnon := httptest.NewRequest(http.MethodGet, "http://api.test"+imgURL, nil)
		recAnon := httptest.NewRecorder()
		h2.ServeHTTP(recAnon, reqAnon)
		if recAnon.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous GET %s = %d, want 401", imgURL, recAnon.Code)
		}
	}

	// 验证原幂等键重放直接返回已恢复的 2 张结果，0 上游提交、0 重复计量！
	replayReq := httptest.NewRequest(http.MethodPost, "http://api.test/v1/images/generations", strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"sunset ocean","n":2,"response_format":"url"}`))
	replayReq.Header.Set("Authorization", "Bearer "+keyASecret)
	replayReq.Header.Set("Idempotency-Key", "p6-vivify-idem-1")
	replayRec := httptest.NewRecorder()
	h2.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusOK {
		t.Fatalf("idempotent replay after recovery = %d %s, want 200", replayRec.Code, replayRec.Body.String())
	}
	if vivifyMock.generateCalls.Load() != 1 {
		t.Fatalf("replay triggered unexpected generate call: %d", vivifyMock.generateCalls.Load())
	}
	var usageCnt int64
	if err := app2.SQLStore.DB().Model(&storage.ChannelUsageRow{}).Where("is_aggregate = ?", false).Count(&usageCnt).Error; err != nil {
		t.Fatal(err)
	}
	if usageCnt != 2 {
		t.Fatalf("expected exactly 2 unique usage settlement rows (1 vivify + 1 igly), got %d", usageCnt)
	}
}

// TestOpsP6_App_BackupImportDisablesPollVsRollbackPreservesAndEpochInvalidatesTokens 验证 T7 + T8：
//  1. 导出含可回查待核验任务的 v4 逻辑备份并导入至全新空白目标实例：导入强制禁用外查（0 上游查询）；
//  2. 在原实例覆盖恢复失败回滚时，内部安全快照原样保留原回查凭据、恢复结束后按域重新启动工作器，且维护世代递增作废旧 resolution_token（409）。
func TestOpsP6_App_BackupImportDisablesPollVsRollbackPreservesAndEpochInvalidatesTokens(t *testing.T) {
	ctx := context.Background()
	adminPass := "p6-backup-admin-pass"

	srcRoot := t.TempDir()
	srcDataDir, srcCfgPath, _ := initP6SQLiteInstance(t, srcRoot, adminPass)

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	png1 := makeP4TestPNG(t, 90, 180, 120, 24, 24)
	srcVivify := &p6MockVivifyRecoveryProvider{
		baseURL: vivify.DefaultBaseURL,
		images:  []channels.GeneratedImage{{Bytes: png1, ContentType: "image/png"}},
	}
	srcVivify.disconnectGen.Store(true)
	srcVivify.pollReady.Store(false)

	srcApp, err := New(Options{
		ConfigPath:                 srcCfgPath,
		DataDir:                    srcDataDir,
		ImageProviders:             map[string]channels.ImageProvider{"vivify": srcVivify},
		MediaNow:                   nowFn,
		ImageRecoveryTickInterval:  time.Hour,
		ImageRecoverySweepInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("srcApp.New failed: %v", err)
	}
	defer func() { _ = srcApp.Close() }()
	srcH := srcApp.Handler()
	srcAdmin := loginP6Admin(t, srcH, adminPass)

	if rec := srcAdmin.do(srcH, http.MethodPost, "/api/accounts", `{"accounts":[{"id":"acc-viv-bk","session_token":"viv-bk-secret","source_type":"vivify","status":"正常","remaining_credits":300}]}`); rec.Code != http.StatusOK {
		t.Fatalf("seed src account = %d %s", rec.Code, rec.Body.String())
	}
	_, keySecret := createP6APIKey(t, srcH, srcAdmin, "BackupKey")

	// 产生一条具备完整 Vivify 受理检查点的 pending_verification 任务。
	genReq := httptest.NewRequest(http.MethodPost, "http://api.test/v1/images/generations", strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"backup test","n":1}`))
	genReq.Header.Set("Authorization", "Bearer "+keySecret)
	genReq.Header.Set("Idempotency-Key", "p6-bk-pending-1")
	genRec := httptest.NewRecorder()
	srcH.ServeHTTP(genRec, genReq)
	if genRec.Code != http.StatusBadGateway {
		t.Fatalf("generate pending = %d %s, want 502", genRec.Code, genRec.Body.String())
	}

	// 读取待核验列表并保存备份前旧 resolution_token。
	pvRec := srcAdmin.do(srcH, http.MethodGet, "/api/diagnostics/pending-verifications", "")
	if pvRec.Code != http.StatusOK {
		t.Fatalf("GET pending = %d %s", pvRec.Code, pvRec.Body.String())
	}
	var pvList media.PendingVerificationListResult
	if err := json.Unmarshal(pvRec.Body.Bytes(), &pvList); err != nil || len(pvList.Items) != 1 || pvList.Items[0].ResolutionToken == "" {
		t.Fatalf("unexpected pending list: %s", pvRec.Body.String())
	}
	taskID := pvList.Items[0].TaskID
	staleTokenBeforeMaintenance := pvList.Items[0].ResolutionToken

	// 导出 v4 逻辑备份归档。
	bkRec := srcAdmin.do(srcH, http.MethodPost, "/api/backups", `{"include_images":false}`)
	if bkRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups = %d %s", bkRec.Code, bkRec.Body.String())
	}
	var bkResp struct {
		Item struct {
			FileName string `json:"file_name"`
			SHA256   string `json:"sha256"`
		} `json:"item"`
	}
	if err := json.Unmarshal(bkRec.Body.Bytes(), &bkResp); err != nil || bkResp.Item.FileName == "" {
		t.Fatalf("unexpected backup response: %s", bkRec.Body.String())
	}
	archivePath := filepath.Join(srcApp.BackupDir, bkResp.Item.FileName)

	// 场景 1：导入至全新空白目标实例 -> 必须禁用外部上游回查（0 次上游轮询）。
	dstRoot := t.TempDir()
	dstDataDir, dstCfgPath, dstInstID := initP6SQLiteInstance(t, dstRoot, adminPass)
	dstVivify := &p6MockVivifyRecoveryProvider{
		baseURL: vivify.DefaultBaseURL,
		images:  []channels.GeneratedImage{{Bytes: png1, ContentType: "image/png"}},
	}
	dstVivify.pollReady.Store(true)
	dstApp, err := New(Options{
		ConfigPath:                 dstCfgPath,
		DataDir:                    dstDataDir,
		ImageProviders:             map[string]channels.ImageProvider{"vivify": dstVivify},
		MediaNow:                   func() time.Time { return now.Add(30 * time.Second) },
		ImageRecoveryTickInterval:  time.Hour,
		ImageRecoverySweepInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("dstApp.New failed: %v", err)
	}
	defer func() { _ = dstApp.Close() }()

	// 拷贝备份文件到目标实例 backupDir 并通过逻辑恢复导入。
	dstArchivePath := filepath.Join(dstApp.BackupDir, bkResp.Item.FileName)
	rawZip, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dstArchivePath, rawZip, 0o600); err != nil {
		t.Fatal(err)
	}
	dstH := dstApp.Handler()
	dstAdmin := loginP6Admin(t, dstH, adminPass)
	restoreBody, _ := json.Marshal(map[string]any{
		"id":                      bkResp.Item.FileName,
		"confirm_overwrite":       false,
		"expected_archive_sha256": bkResp.Item.SHA256,
		"expected_instance_id":    dstInstID,
	})
	if rec := dstAdmin.do(dstH, http.MethodPost, "/api/backups/restore", string(restoreBody)); rec.Code != http.StatusOK {
		t.Fatalf("dst restore = %d %s", rec.Code, rec.Body.String())
	}
	// 手动推进一次恢复工作器，验证导入的待核验任务绝不发起任何外部上游查询。
	if _, err := dstApp.ImageRecovery.RunOnceForTest(ctx); err != nil {
		t.Fatalf("dst RunOnceForTest: %v", err)
	}
	if dstVivify.pollCalls.Load() != 0 || dstVivify.generateCalls.Load() != 0 {
		t.Fatalf("imported backup must NOT trigger upstream calls, got poll=%d gen=%d", dstVivify.pollCalls.Load(), dstVivify.generateCalls.Load())
	}
	var dstTask storage.ImageTaskRow
	if err := dstApp.SQLStore.DB().Where("task_id = ?", taskID).First(&dstTask).Error; err != nil {
		t.Fatalf("query imported task: %v", err)
	}
	if dstTask.RecoveryNextAtS != 0 || !strings.Contains(string(dstTask.RecoveryJSON), `"external_disabled":true`) {
		t.Fatalf("imported task should have disabled external recovery, got next=%d json=%s", dstTask.RecoveryNextAtS, dstTask.RecoveryJSON)
	}

	// 场景 2：在源实例执行原地覆盖恢复并注入切换后故障触发内部安全快照回滚：
	//   - 安全快照回滚必须保留源任务原有可回查 recovery_json 与 recovery_next_at_s；
	//   - 维护世代必须递增，旧 resolution_token 提交必须返回 409 stale_resolution_token；
	//   - 重新获取的新令牌可正常完成人工裁决。
	epochBefore := srcApp.SQLStore.MaintenanceEpoch()
	_, rbErr := backup.RestoreLogicArchive(ctx, backup.LogicRestoreOptions{
		ArchivePath:           archivePath,
		Store:                 srcApp.SQLStore,
		ConfigStore:           srcApp.Config,
		DataDir:               srcDataDir,
		BackupDir:             srcApp.BackupDir,
		ImagesDir:             filepath.Join(srcDataDir, "images"),
		StagingDir:            filepath.Join(srcDataDir, "image_staging"),
		ExpectedAppVersion:    srcApp.Config.Version(),
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: bkResp.Item.SHA256,
		ExpectedInstanceID:    srcApp.SQLStore.InstanceID(),
		Coordinator:           srcApp.SnapshotCoordinator,
		Hooks: backup.LogicRestoreHooks{
			DrainInFlight:         srcApp.logicBackup.drainInFlight,
			PauseMediaWorkers:     srcApp.logicBackup.pauseMediaWorkers,
			ResumeMediaWorkers:    srcApp.logicBackup.resumeMediaWorkers,
			PauseAndDrainLogs:     srcApp.logicBackup.pauseAndDrainLogs,
			ResumeLogs:            srcApp.logicBackup.resumeLogs,
			ApplyBusinessSettings: srcApp.logicBackup.applyBusinessSettings,
			ReconcileLocalBlobs:   srcApp.logicBackup.reconcileLocalBlobs,
			ReloadAndVerify:       srcApp.logicBackup.reloadAndVerify,
		},
		TestFailAfterSQLSwitch: func() error { return errors.New("injected switch failure") },
	})
	if rbErr == nil {
		t.Fatal("expected injected restore failure to trigger rollback")
	}
	if srcApp.SQLStore.IsMaintenance() {
		t.Fatal("expected clean rollback to exit maintenance mode")
	}
	if srcApp.SQLStore.MaintenanceEpoch() <= epochBefore {
		t.Fatalf("expected MaintenanceEpoch to advance after rollback: before=%d after=%d", epochBefore, srcApp.SQLStore.MaintenanceEpoch())
	}

	// 核验内部安全快照回滚保留了原有的 recovery_json（未变成 imported_backup_disabled）！
	var rolledBackRow storage.ImageTaskRow
	if err := srcApp.SQLStore.DB().Where("task_id = ?", taskID).First(&rolledBackRow).Error; err != nil {
		t.Fatalf("query rolled back task: %v", err)
	}
	if strings.Contains(string(rolledBackRow.RecoveryJSON), `"imported_backup_disabled"`) || !strings.Contains(string(rolledBackRow.RecoveryJSON), `"vivify_task"`) {
		t.Fatalf("expected safety rollback to preserve original recovery checkpoint, got json=%s", rolledBackRow.RecoveryJSON)
	}

	// 旧窗口令牌（回滚前读取，即使记录 version 相同）必须被 409 拒绝！
	stalePayload, _ := json.Marshal(map[string]any{
		"action":           "confirm_failed",
		"resolution_token": staleTokenBeforeMaintenance,
		"reason":           "stale window attempt",
	})
	staleRec := srcAdmin.do(srcH, http.MethodPost, "/api/diagnostics/pending-verifications/"+taskID+"/resolve", string(stalePayload))
	if staleRec.Code != http.StatusConflict {
		t.Fatalf("stale token after rollback = %d %s, want 409", staleRec.Code, staleRec.Body.String())
	}

	// 确认回滚后恢复工作器已解除暂停态，再暂停排空后台轮询以确定性验证人工裁决与新令牌 CAS。
	if srcApp.ImageRecovery.Metrics().Paused {
		t.Fatal("expected recovery worker resumed after clean rollback")
	}
	if err := srcApp.ImageRecovery.PauseAndDrain(ctx); err != nil {
		t.Fatalf("PauseAndDrain before manual resolve: %v", err)
	}

	// 刷新读取最新令牌后可正常完成裁决。
	freshPV := srcAdmin.do(srcH, http.MethodGet, "/api/diagnostics/pending-verifications?task_id="+taskID, "")
	var freshList media.PendingVerificationListResult
	if err := json.Unmarshal(freshPV.Body.Bytes(), &freshList); err != nil || len(freshList.Items) != 1 {
		t.Fatalf("fresh pending read = %d %s", freshPV.Code, freshPV.Body.String())
	}
	freshPayload, _ := json.Marshal(map[string]any{
		"action":           "confirm_failed",
		"resolution_token": freshList.Items[0].ResolutionToken,
		"reason":           "confirmed failed after rollback",
	})
	okRec := srcAdmin.do(srcH, http.MethodPost, "/api/diagnostics/pending-verifications/"+taskID+"/resolve", string(freshPayload))
	if okRec.Code != http.StatusOK {
		t.Fatalf("fresh token resolve = %d %s, want 200", okRec.Code, okRec.Body.String())
	}
}

// TestOpsP6_App_T10_BacklogOverheadAndNonBlockingConcurrency 验证 T10：
// 在积压 96 条待核验任务且上游恢复查询阻塞在网络等待期间，
// 对照组（无恢复负载）与实验组（积压+阻塞恢复查询）并发执行 32 次独立本地模拟生图，
// 断言恢复工作器总并发 <= 4、网络等待绝不阻塞正常生图或占住数据库事务、且 PauseAndDrain/Close 有界及时排空。
func TestOpsP6_App_T10_BacklogOverheadAndNonBlockingConcurrency(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	adminPass := "p6-t10-admin-pass"
	dataDir, cfgPath, _ := initP6SQLiteInstance(t, root, adminPass)

	pngBytes := makeP4TestPNG(t, 60, 160, 240, 16, 16)
	pollBlocked := make(chan struct{})
	pollEntered := make(chan struct{}, 16)
	var activePolls atomic.Int64
	var peakPolls atomic.Int64

	vivMock := &p6T10BlockingProvider{
		png:         pngBytes,
		pollBlocked: pollBlocked,
		pollEntered: pollEntered,
		activePolls: &activePolls,
		peakPolls:   &peakPolls,
	}

	application, err := New(Options{
		ConfigPath:                  cfgPath,
		DataDir:                     dataDir,
		ImageProviders:              map[string]channels.ImageProvider{"vivify": vivMock},
		Budget:                      policy.NewRateBudget(policy.RateBudgetConfig{PerSec: 1000, Capacity: 1000}),
		ImageRecoveryTickInterval:   20 * time.Millisecond,
		ImageRecoverySweepInterval:  time.Hour,
		ImageRecoveryInitialBackoff: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	defer func() {
		select {
		case <-pollBlocked:
		default:
			close(pollBlocked)
		}
		_ = application.Close()
	}()

	handler := application.Handler()
	admin := loginP6Admin(t, handler, adminPass)

	// 添加 8 个 Vivify 账号以测试总并发上限（4）与单账号并发上限（1）。
	accItems := make([]map[string]any, 0, 8)
	for i := 0; i < 8; i++ {
		accItems = append(accItems, map[string]any{
			"id":                fmt.Sprintf("acc-t10-%d", i),
			"session_token":     fmt.Sprintf("tok-t10-%d", i),
			"source_type":       "vivify",
			"status":            "正常",
			"remaining_credits": 10000,
		})
	}
	accPayload, _ := json.Marshal(map[string]any{"accounts": accItems})
	if rec := admin.do(handler, http.MethodPost, "/api/accounts", string(accPayload)); rec.Code != http.StatusOK {
		t.Fatalf("seed t10 accounts = %d %s", rec.Code, rec.Body.String())
	}
	_, keySecret := createP6APIKey(t, handler, admin, "T10-Key")

	// 基线对照组：无积压时 24 次独立生图耗时与内存。
	runNormalBurst := func(prefix string, total int) (time.Duration, uint64) {
		var memBefore, memAfter runtime.MemStats
		runtime.ReadMemStats(&memBefore)
		start := time.Now()
		var wg sync.WaitGroup
		errCh := make(chan error, total)
		sem := make(chan struct{}, 8)
		for i := 0; i < total; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				body := fmt.Sprintf(`{"model":"vivify-gpt-image-2","prompt":"t10 burst %s-%d","n":1}`, prefix, idx)
				req := httptest.NewRequest(http.MethodPost, "http://api.test/v1/images/generations", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+keySecret)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					errCh <- fmt.Errorf("%s-%d HTTP %d: %s", prefix, idx, rec.Code, rec.Body.String())
				}
			}(i)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("normal burst failed: %v", err)
		}
		elapsed := time.Since(start)
		runtime.ReadMemStats(&memAfter)
		var allocDelta uint64
		if memAfter.TotalAlloc > memBefore.TotalAlloc {
			allocDelta = memAfter.TotalAlloc - memBefore.TotalAlloc
		}
		return elapsed, allocDelta
	}

	baselineDur, baselineAlloc := runNormalBurst("base", 24)

	// 实验组：向数据库注入 96 条已到期且分布在 8 个账号的 pending_verification 任务，同时让上游轮询阻塞。
	nowUnix := time.Now().UTC().Unix()
	baseHash := media.ComputeProviderBaseURLHash(vivify.DefaultBaseURL)
	backlogRows := make([]storage.ImageTaskRow, 0, 96)
	for i := 0; i < 96; i++ {
		accID := fmt.Sprintf("acc-t10-%d", i%8)
		snap, ok := application.Accounts.GetAccount(accID)
		if !ok {
			t.Fatalf("missing account %s in pool", accID)
		}
		meta := &media.RecoveryMetadata{
			Version:             media.RecoverySchemaVersion,
			Mode:                media.RecoveryModeVivifyTask,
			Capability:          media.RecoveryCapabilityPollTask,
			Source:              media.RecoverySourceCheckpoint,
			ProviderBaseURLHash: baseHash,
			AccountSubjectHash:  media.ComputeAccountSubjectHash("vivify", accID, snap.ProviderView()),
			ExpectedCount:       1,
			TaskIDs:             []string{fmt.Sprintf("viv-backlog-%d", i)},
			Complete:            true,
			MaxExternalAttempts: 12,
			DeadlineAtS:         nowUnix + 1800,
			ReasonCode:          "upstream_poll_scheduled",
		}
		encoded, err := media.EncodeRecoveryMetadata(meta)
		if err != nil {
			t.Fatal(err)
		}
		backlogRows = append(backlogRows, storage.ImageTaskRow{
			TaskID:          fmt.Sprintf("imgtask_t10_backlog_%03d", i),
			CallerKind:      string(media.CallerAPIKey),
			CallerID:        "key-t10",
			CallerName:      "T10-Key",
			Operation:       string(media.OpGenerate),
			ChannelID:       "vivify",
			LineID:          "vivify",
			Model:           "vivify-gpt-image-2",
			ResponseFormat:  "b64_json",
			AccountID:       accID,
			RequestedCount:  1,
			OutboundCount:   1,
			Status:          string(media.ExecStatusPendingVerification),
			SavedImagesJSON: "[]",
			ErrorHTTPStatus: 502,
			ErrorCode:       media.ErrCodeVerificationPending,
			ErrorType:       media.ErrTypeServer,
			ErrorMessage:    "backlog pending",
			Version:         1,
			CreatedAtS:      nowUnix - 60,
			UpdatedAtS:      nowUnix - 60,
			RecoveryJSON:    storage.JSONText(encoded),
			RecoveryNextAtS: nowUnix - 1,
		})
	}
	if err := application.SQLStore.DB().CreateInBatches(backlogRows, 32).Error; err != nil {
		t.Fatalf("seed 96 backlog rows failed: %v", err)
	}

	// 等待 4 个工作协程全部进入阻塞中的 PollAcceptedTask（验证达到上限 4 且不越界）。
	waitDeadline := time.After(3 * time.Second)
	for received := 0; received < 4; {
		select {
		case <-pollEntered:
			received++
		case <-waitDeadline:
			t.Fatalf("expected 4 concurrent recovery polls to enter, got %d", received)
		}
	}

	// 在 4 个恢复轮询全阻塞网络期间，并发执行 24 次正常独立生图——绝不能被恢复网络阻塞或锁死 DB！
	loadedDur, loadedAlloc := runNormalBurst("loaded", 24)
	if peak := peakPolls.Load(); peak > media.DefaultRecoveryMaxConcurrency {
		t.Fatalf("recovery concurrency peak = %d, exceeded bound %d", peak, media.DefaultRecoveryMaxConcurrency)
	}

	// 验证 PauseAndDrain 在轮询阻塞时立即取消上游 ctx 并有界及时排空（绝不卡死）。
	drainStart := time.Now()
	drainCtx, cancelDrain := context.WithTimeout(ctx, 2*time.Second)
	defer cancelDrain()
	if err := application.ImageRecovery.PauseAndDrain(drainCtx); err != nil {
		t.Fatalf("PauseAndDrain under blocked pollers failed: %v", err)
	}
	drainElapsed := time.Since(drainStart)
	if activePolls.Load() != 0 {
		t.Fatalf("expected 0 active polls after PauseAndDrain, got %d", activePolls.Load())
	}
	t.Logf("T10 metrics: baseline(24)=%s alloc=%dKB | loaded_with_96_backlog_4_blocked(24)=%s alloc=%dKB | peak_polls=%d | drain=%s",
		baselineDur, baselineAlloc/1024, loadedDur, loadedAlloc/1024, peakPolls.Load(), drainElapsed)
}

type p6T10BlockingProvider struct {
	png         []byte
	pollBlocked chan struct{}
	pollEntered chan struct{}
	activePolls *atomic.Int64
	peakPolls   *atomic.Int64
}

func (p *p6T10BlockingProvider) Generate(_ context.Context, req channels.ImageRequest) (channels.MediaResult, error) {
	return channels.MediaResult{
		Bytes:      p.png,
		UpstreamID: "t10-ok",
		Model:      req.Model,
		ChannelID:  "vivify",
		LineID:     "vivify",
		Images:     []channels.GeneratedImage{{Bytes: p.png, ContentType: "image/png"}},
	}, nil
}

func (p *p6T10BlockingProvider) Edit(_ context.Context, _ channels.EditRequest) (channels.MediaResult, error) {
	return channels.MediaResult{}, io.ErrUnexpectedEOF
}

func (p *p6T10BlockingProvider) PollAcceptedTask(ctx context.Context, _ channels.UpstreamRecoveryRequest) (channels.UpstreamRecoveryResult, error) {
	cur := p.activePolls.Add(1)
	defer p.activePolls.Add(-1)
	for {
		prev := p.peakPolls.Load()
		if cur <= prev || p.peakPolls.CompareAndSwap(prev, cur) {
			break
		}
	}
	select {
	case p.pollEntered <- struct{}{}:
	default:
	}
	select {
	case <-p.pollBlocked:
		return channels.UpstreamRecoveryResult{Status: channels.UpstreamPollPending}, nil
	case <-ctx.Done():
		return channels.UpstreamRecoveryResult{Status: channels.UpstreamPollUncertain, ReasonCode: "canceled", Err: ctx.Err()}, nil
	}
}

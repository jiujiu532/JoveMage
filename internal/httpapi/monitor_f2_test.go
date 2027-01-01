package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/usage"
)

type monitorF2Fixture struct {
	handler     http.Handler
	calls       *observability.CallRecorder
	adminSecret string
	chatgptKey  string
	execMu      sync.RWMutex
	execHook    func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error)
}

func newMonitorF2Fixture(t *testing.T) *monitorF2Fixture {
	t.Helper()
	sb := testkit.NewSandbox(t)
	adminSecret := "admin-f2-monitor-secret-9001"
	chatgptKey := "sk-f2-monitor-chatgpt-key-1234"

	store, err := config.LoadFromMap(map[string]any{
		"auth-key": adminSecret,
		"channels": map[string]any{
			"vivify": map[string]any{"enabled": true},
			"igly":   map[string]any{"enabled": true},
		},
	}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	rawAccounts := []map[string]any{
		{
			"id":           "acc-f2-web-1",
			"source_type":  "web",
			"status":       "正常",
			"enabled":      true,
			"quota":        10,
			"access_token": "secret-f2-web-token-do-not-leak",
		},
	}

	authKeysPath := filepath.Join(sb.DataDir, "auth_keys.json")
	usagePath := filepath.Join(sb.DataDir, "channel_usage.json")
	logsPath := filepath.Join(sb.DataDir, "logs.jsonl")
	catalogPath := filepath.Join(sb.DataDir, "image_index.json")
	tasksPath := filepath.Join(sb.DataDir, "image_tasks.json")
	imagesDir := filepath.Join(sb.DataDir, "images")

	writer := storage.NewJSONWriter(storage.JSONOptions{
		AccountsPath: filepath.Join(sb.DataDir, "accounts.json"),
		AuthKeysPath: authKeysPath,
	})
	if err := writer.SaveAccounts(context.Background(), rawAccounts); err != nil {
		t.Fatal(err)
	}
	if err := writer.SaveAuthKeys(context.Background(), []map[string]any{
		testkit.SyntheticAPIKeyRecord("key-f2-chatgpt", "F2 Monitor App", chatgptKey, []string{"chatgpt"}, true),
	}); err != nil {
		t.Fatal(err)
	}

	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: sb.DataDir})
	reg := channels.Default()
	pool := accounts.NewPoolFromRaw(rawAccounts, accounts.PoolConfig{})
	blobs, err := media.NewLazyLocalBlobStore(imagesDir)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := media.OpenJSONCatalog(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	gallery := &media.Gallery{Blobs: blobs, Catalog: catalog}
	usageRepo := usage.NewUsageDomain(usagePath)
	logsRepo := logs.NewLogsDomain(logsPath)
	keysRepo := auth.NewKeyRepository(writer, reader, authKeysPath, reg, store.VerifyAdminPassword)
	calls := observability.NewCallRecorder()

	fx := &monitorF2Fixture{
		calls:       calls,
		adminSecret: adminSecret,
		chatgptKey:  chatgptKey,
	}
	defaultPNG := mustMakeTestPNG(t, 4, 4, color.RGBA{R: 32, G: 120, B: 210, A: 255})

	svc, err := media.NewImageService(media.ImageServiceConfig{
		ExecutionStorePath: tasksPath,
		ResolveModel: func(modelID string) (media.ResolvedModel, bool) {
			spec, ok := reg.ResolveImageModel(modelID)
			if !ok {
				return media.ResolvedModel{}, false
			}
			live, liveOK := reg.Live(store, spec.ChannelID)
			return media.ResolvedModel{
				ID:             spec.ID,
				ChannelID:      spec.ChannelID,
				LineID:         spec.LineID,
				OwnedBy:        spec.OwnedBy,
				SupportsImage:  spec.SupportsImage,
				SupportsEdit:   spec.SupportsEdit,
				ChannelEnabled: liveOK && live.Enabled,
				ProviderWired:  true,
			}, true
		},
		Executor: media.ChannelExecutorFunc(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
			fx.execMu.RLock()
			hook := fx.execHook
			fx.execMu.RUnlock()
			if hook != nil {
				return hook(ctx, req)
			}
			items := make([]media.ProviderImageOutput, req.N)
			for i := 0; i < req.N; i++ {
				items[i] = media.ProviderImageOutput{
					Bytes:       defaultPNG,
					ContentType: "image/png",
				}
			}
			return media.ProviderOutput{
				Images:        items,
				UpstreamID:    "up-" + req.TaskID,
				OutboundCount: req.N,
			}, nil
		}),
		Pool:      pool,
		Gallery:   *gallery,
		UsageRepo: usageRepo,
		CallLogs:  logsRepo,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}

	fx.handler = NewWithOptions(Options{
		Config:       store,
		Storage:      reader,
		Channels:     reg,
		Accounts:     pool,
		Media:        gallery,
		Keys:         keysRepo,
		UsageRepo:    usageRepo,
		LogsRepo:     logsRepo,
		Calls:        calls,
		ImageService: svc,
	})
	return fx
}

func (fx *monitorF2Fixture) setExecHook(fn func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error)) {
	fx.execMu.Lock()
	defer fx.execMu.Unlock()
	fx.execHook = fn
}

func TestMonitorF2BlockingUpstreamActiveStagesAndCompletion(t *testing.T) {
	fx := newMonitorF2Fixture(t)
	defaultPNG := mustMakeTestPNG(t, 4, 4, color.RGBA{R: 12, G: 180, B: 90, A: 255})

	entered := make(chan struct{})
	release := make(chan struct{})
	fx.setExecHook(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		close(entered)
		<-release
		return media.ProviderOutput{
			Images: []media.ProviderImageOutput{{Bytes: defaultPNG, ContentType: "image/png"}},
		}, nil
	})

	// 1. 发起真实 /v1/images/generations 请求并阻塞在模拟上游，观察在途状态与阶段事件。
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		body := `{"model":"gpt-image-2.6","prompt":"a quiet blue mountain","size":"1024x1024","response_format":"b64_json"}`
		req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(observability.TraceIDHeader, "trace-block-1")
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		done <- rec
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for request to reach mock upstream")
	}

	rec, payload := opsGet(t, fx.handler, "/api/monitor/realtime", fx.adminSecret)
	if rec.Code != http.StatusOK {
		t.Fatalf("realtime status = %d body=%s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("expected Cache-Control no-store, got %q", cc)
	}

	caps, _ := payload["capabilities"].(map[string]any)
	if caps["active_tracking"] != true || caps["duration_tracking"] != true || caps["stage_events"] != true || caps["p95_latency"] != true || caps["slow_threshold_ms"] != float64(15000) {
		t.Fatalf("capabilities mismatch: %#v", caps)
	}
	win, _ := payload["window"].(map[string]any)
	if win["active"] != float64(1) || win["active_capacity"] != float64(200) || win["active_truncated"] != false || win["completed"] != float64(0) {
		t.Fatalf("active window mismatch: %#v", win)
	}
	summary, _ := payload["summary"].(map[string]any)
	if summary["active"] != float64(1) || summary["completed"] != float64(0) {
		t.Fatalf("active summary mismatch: %#v", summary)
	}
	if summary["success_rate"] != nil || summary["avg_duration_ms"] != nil || summary["p95_duration_ms"] != nil {
		t.Fatalf("zero completed must report null rate/latency, got %#v", summary)
	}

	activeList, _ := payload["active"].([]any)
	if len(activeList) != 1 {
		t.Fatalf("expected 1 active call, got %#v", activeList)
	}
	activeItem := activeList[0].(map[string]any)
	callID, _ := activeItem["call_id"].(string)
	if callID == "" || activeItem["active"] != true || activeItem["current_stage"] != observability.StageUpstreamExecute || activeItem["channel_id"] != "chatgpt" {
		t.Fatalf("active call item mismatch: %#v", activeItem)
	}
	if _, hasDur := activeItem["duration_ms"]; hasDur {
		t.Fatalf("in-flight call must not expose duration_ms: %#v", activeItem)
	}

	// 在途期查详情应返回 200 及当前已发生阶段，绝不包含尚未发生的 result_save。
	detailRec, detailPayload := opsGet(t, fx.handler, "/api/monitor/realtime/"+callID, fx.adminSecret)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("active detail status = %d body=%s", detailRec.Code, detailRec.Body.String())
	}
	detail, _ := detailPayload["detail"].(map[string]any)
	if detail["active"] != true || detail["current_stage"] != observability.StageUpstreamExecute {
		t.Fatalf("active detail mismatch: %#v", detail)
	}
	stages, _ := detail["stages"].([]any)
	seenStage := map[string]bool{}
	for _, raw := range stages {
		ev := raw.(map[string]any)
		seenStage[fmt.Sprint(ev["stage"])+":"+fmt.Sprint(ev["status"])] = true
	}
	for _, want := range []string{"ingress:started", "ingress:ok", "account_select:started", "account_select:ok", "proxy_resolve:started", "proxy_resolve:ok", "upstream_execute:started"} {
		if !seenStage[want] {
			t.Fatalf("missing expected in-flight stage %q in %#v", want, seenStage)
		}
	}
	if seenStage["result_save:started"] || seenStage["result_save:ok"] {
		t.Fatalf("result_save must not be emitted before upstream completes: %#v", seenStage)
	}

	// 2. 放行上游，等待完成并验证完成态、全阶段事件、耗时与零敏感泄露。
	close(release)
	imgRec := <-done
	if imgRec.Code != http.StatusOK {
		t.Fatalf("image generation status = %d body=%s", imgRec.Code, imgRec.Body.String())
	}

	recAfter, payloadAfter := opsGet(t, fx.handler, "/api/monitor/realtime", fx.adminSecret)
	if recAfter.Code != http.StatusOK {
		t.Fatalf("post-complete realtime status = %d", recAfter.Code)
	}
	rawBody := recAfter.Body.String()
	for _, secret := range []string{fx.chatgptKey, "secret-f2-web-token-do-not-leak", "a quiet blue mountain"} {
		if strings.Contains(rawBody, secret) {
			t.Fatalf("monitor payload leaked sensitive content %q", secret)
		}
	}

	winAfter := payloadAfter["window"].(map[string]any)
	if winAfter["active"] != float64(0) || winAfter["completed"] != float64(1) {
		t.Fatalf("post-complete window = %#v", winAfter)
	}
	activeAfter := payloadAfter["active"].([]any)
	if len(activeAfter) != 0 {
		t.Fatalf("expected empty active list after completion, got %#v", activeAfter)
	}
	summaryAfter := payloadAfter["summary"].(map[string]any)
	if summaryAfter["completed"] != float64(1) || summaryAfter["success"] != float64(1) || summaryAfter["failed"] != float64(0) || summaryAfter["rate_limited"] != float64(0) || summaryAfter["unknown"] != float64(0) {
		t.Fatalf("post-complete summary counts mismatch: %#v", summaryAfter)
	}
	if summaryAfter["success_rate"] != float64(100) || summaryAfter["duration_sample_count"] != float64(1) {
		t.Fatalf("post-complete summary rate/samples mismatch: %#v", summaryAfter)
	}
	if summaryAfter["avg_duration_ms"] == nil || summaryAfter["p95_duration_ms"] == nil {
		t.Fatalf("expected non-null latency stats, got %#v", summaryAfter)
	}

	doneDetailRec, doneDetailPayload := opsGet(t, fx.handler, "/api/monitor/realtime/"+callID, fx.adminSecret)
	if doneDetailRec.Code != http.StatusOK {
		t.Fatalf("completed detail status = %d", doneDetailRec.Code)
	}
	doneDetail := doneDetailPayload["detail"].(map[string]any)
	if doneDetail["current_stage"] != observability.StageResultSave || doneDetail["duration_ms"] == nil || doneDetail["completed_at"] == "" {
		t.Fatalf("completed detail mismatch: %#v", doneDetail)
	}
	doneStages := doneDetail["stages"].([]any)
	doneStageSet := map[string]bool{}
	for _, raw := range doneStages {
		ev := raw.(map[string]any)
		doneStageSet[fmt.Sprint(ev["stage"])+":"+fmt.Sprint(ev["status"])] = true
	}
	for _, want := range []string{"upstream_execute:ok", "result_save:started", "result_save:ok"} {
		if !doneStageSet[want] {
			t.Fatalf("missing completed stage %q in %#v", want, doneStageSet)
		}
	}

	// 3. 管理员单图诊断路径同样采集真实阶段与完成记录。
	fx.setExecHook(nil)
	diagBody := `{"model":"gpt-image-2.6","prompt":"diagnostic check","confirm_quota_consumption":true,"response_format":"b64_json"}`
	diagReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/diagnostics/images", strings.NewReader(diagBody))
	diagReq.Header.Set("Content-Type", "application/json")
	diagRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(diagRec, diagReq)
	if diagRec.Code != http.StatusOK {
		t.Fatalf("diagnostics image status = %d body=%s", diagRec.Code, diagRec.Body.String())
	}
	_, diagMonitor := opsGet(t, fx.handler, "/api/monitor/realtime?endpoint=/api/diagnostics/images", fx.adminSecret)
	if diagMonitor["total"] != float64(1) {
		t.Fatalf("expected 1 diagnostic call in monitor, got %#v", diagMonitor)
	}
	diagRecent := diagMonitor["recent"].([]any)[0].(map[string]any)
	if diagRecent["current_stage"] != observability.StageResultSave || diagRecent["duration_ms"] == nil {
		t.Fatalf("diagnostic call monitor record mismatch: %#v", diagRecent)
	}
}

func TestMonitorF2FailureCancelAndPanicCompleteOnceAndCleanActive(t *testing.T) {
	fx := newMonitorF2Fixture(t)

	// 1. 上游返回带敏感凭据的失败错误：仅终结一次、移出在途、无 result_save 假事件、错误脱敏。
	fx.setExecHook(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		return media.ProviderOutput{}, errors.New("upstream failed via http://puser:ppass@10.0.0.9:8080 Authorization: Bearer sk-upstream-leak-999")
	})
	req1 := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"fail case","response_format":"b64_json"}`))
	req1.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec1, req1)
	if rec1.Code < 400 {
		t.Fatalf("expected failure status, got %d", rec1.Code)
	}

	monRec1, mon1 := opsGet(t, fx.handler, "/api/monitor/realtime", fx.adminSecret)
	raw1 := monRec1.Body.String()
	for _, secret := range []string{"puser", "ppass", "sk-upstream-leak-999", "secret-f2-web-token-do-not-leak"} {
		if strings.Contains(raw1, secret) {
			t.Fatalf("failure monitor output leaked %q: %s", secret, raw1)
		}
	}
	win1 := mon1["window"].(map[string]any)
	if win1["active"] != float64(0) || win1["completed"] != float64(1) {
		t.Fatalf("after failure window = %#v", win1)
	}
	recent1 := mon1["recent"].([]any)[0].(map[string]any)
	if recent1["current_stage"] != observability.StageUpstreamExecute {
		t.Fatalf("failed call stage must stop at upstream_execute, got %#v", recent1["current_stage"])
	}

	// 2. 请求取消（阻塞于上游时取消 context）：仅终结一次并清理在途。
	enteredCancel := make(chan struct{})
	fx.setExecHook(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		close(enteredCancel)
		<-ctx.Done()
		return media.ProviderOutput{}, ctx.Err()
	})
	ctxCancel, cancel := context.WithCancel(context.Background())
	cancelDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"cancel case","response_format":"b64_json"}`)).WithContext(ctxCancel)
		req.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		cancelDone <- rec
	}()
	select {
	case <-enteredCancel:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cancel test to reach upstream")
	}
	cancel()
	<-cancelDone

	_, mon2 := opsGet(t, fx.handler, "/api/monitor/realtime", fx.adminSecret)
	win2 := mon2["window"].(map[string]any)
	if win2["active"] != float64(0) || win2["completed"] != float64(2) {
		t.Fatalf("after cancel window = %#v", win2)
	}

	// 3. 上游执行发生 panic：defer 兜底确保仅终结一次、清理在途、不吞 panic、不泄露 panic 现场凭据。
	fx.setExecHook(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		panic("boom with Bearer sk-panic-secret-value")
	})
	reqPanic := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"panic case","response_format":"b64_json"}`))
	reqPanic.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	reqPanic.Header.Set("Content-Type", "application/json")
	recPanic := httptest.NewRecorder()
	// Gin 默认恢复中间件或直接调用：无论内部是否被 Gin Recovery 接住，调用方在途都必须彻底清理且仅终结一次。
	func() {
		defer func() { _ = recover() }()
		fx.handler.ServeHTTP(recPanic, reqPanic)
	}()

	monRec3, mon3 := opsGet(t, fx.handler, "/api/monitor/realtime", fx.adminSecret)
	if strings.Contains(monRec3.Body.String(), "sk-panic-secret-value") {
		t.Fatalf("panic error leaked into monitor output: %s", monRec3.Body.String())
	}
	win3 := mon3["window"].(map[string]any)
	if win3["active"] != float64(0) || win3["completed"] != float64(3) {
		t.Fatalf("after panic window = %#v", win3)
	}
	recent3 := mon3["recent"].([]any)[0].(map[string]any)
	if recent3["status"] != float64(http.StatusInternalServerError) {
		t.Fatalf("panic call status = %#v, want 500", recent3["status"])
	}
}

func TestMonitorF2EmptyWindowStatusBreakdownSlowAndP95Semantics(t *testing.T) {
	calls := observability.NewCallRecorder()
	handler := opsReadHandler(t, nil, calls, nil, nil)

	// 1. 空窗口：success_rate / avg_duration_ms / p95_duration_ms 必须为 null（绝不报 100% 或 0）。
	recEmpty, emptyPayload := opsGet(t, handler, "/api/monitor/realtime", "test-auth")
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("empty monitor status = %d", recEmpty.Code)
	}
	emptySummary := emptyPayload["summary"].(map[string]any)
	for _, nullField := range []string{"success_rate", "avg_duration_ms", "p95_duration_ms"} {
		val, exists := emptySummary[nullField]
		if !exists || val != nil {
			t.Fatalf("empty window summary.%s must exist and be null, got exists=%v val=%#v", nullField, exists, val)
		}
	}
	if emptySummary["duration_sample_count"] != float64(0) || emptySummary["slow_count"] != float64(0) || emptySummary["very_slow_count"] != float64(0) {
		t.Fatalf("empty summary counters mismatch: %#v", emptySummary)
	}
	for _, listField := range []string{"active", "recent", "slow", "events"} {
		arr, ok := emptyPayload[listField].([]any)
		if !ok || len(arr) != 0 {
			t.Fatalf("empty window %s must be empty JSON array, got %#v", listField, emptyPayload[listField])
		}
	}

	// 2. 混合样本：验证 429 与失败分列、快失败不进 slow、无耗时记录不计入耗时样本。
	int64Ptr := func(v int64) *int64 { return &v }
	calls.RecordCompleted(observability.CallInfo{CallID: "m-ok-fast", Endpoint: "/v1/images/generations", ChannelID: "chatgpt", Model: "gpt-image-2.6", Status: http.StatusOK, DurationMs: int64Ptr(50)})
	calls.RecordCompleted(observability.CallInfo{CallID: "m-fail-fast", Endpoint: "/v1/images/generations", ChannelID: "chatgpt", Model: "gpt-image-2.6", Status: http.StatusBadGateway, DurationMs: int64Ptr(80), Error: "fast failure"})
	calls.RecordCompleted(observability.CallInfo{CallID: "m-429", Endpoint: "/v1/images/generations", ChannelID: "chatgpt", Model: "gpt-image-2.6", Status: http.StatusTooManyRequests, DurationMs: int64Ptr(120), Error: "rate limited"})
	calls.RecordCompleted(observability.CallInfo{CallID: "m-unknown-nodur", Endpoint: "/v1/images/generations", ChannelID: "chatgpt", Model: "gpt-image-2.6", Status: 0, DurationMs: nil})
	calls.RecordCompleted(observability.CallInfo{CallID: "m-slow-15s", Endpoint: "/v1/images/generations", ChannelID: "chatgpt", Model: "gpt-image-2.6", Status: http.StatusOK, DurationMs: int64Ptr(15000)})
	calls.RecordCompleted(observability.CallInfo{CallID: "m-slow-120s", Endpoint: "/v1/images/generations", ChannelID: "chatgpt", Model: "gpt-image-2.6", Status: http.StatusOK, DurationMs: int64Ptr(120000)})
	calls.RecordCompleted(observability.CallInfo{CallID: "m-slow-fail", Endpoint: "/v1/images/generations", ChannelID: "chatgpt", Model: "gpt-image-2.6", Status: http.StatusGatewayTimeout, DurationMs: int64Ptr(25000), Error: "slow timeout"})

	_, mixedPayload := opsGet(t, handler, "/api/monitor/realtime", "test-auth")
	ms := mixedPayload["summary"].(map[string]any)
	if ms["completed"] != float64(7) || ms["total"] != float64(7) {
		t.Fatalf("completed/total mismatch: %#v", ms)
	}
	if ms["success"] != float64(3) || ms["failed"] != float64(2) || ms["rate_limited"] != float64(1) || ms["unknown"] != float64(1) {
		t.Fatalf("4-way status breakdown mismatch (must sum to 7): %#v", ms)
	}
	// 3 / 7 = 42.857% -> 42.9
	if ms["success_rate"] != float64(42.9) {
		t.Fatalf("success_rate = %#v, want 42.9", ms["success_rate"])
	}
	if ms["duration_sample_count"] != float64(6) || ms["slow_count"] != float64(3) || ms["very_slow_count"] != float64(1) {
		t.Fatalf("duration/slow counters mismatch: %#v", ms)
	}
	slowList := mixedPayload["slow"].([]any)
	if len(slowList) != 3 {
		t.Fatalf("slow list len = %d, want 3 (fast failure must be excluded): %#v", len(slowList), slowList)
	}
	gotSlowIDs := []string{
		slowList[0].(map[string]any)["call_id"].(string),
		slowList[1].(map[string]any)["call_id"].(string),
		slowList[2].(map[string]any)["call_id"].(string),
	}
	wantSlowIDs := []string{"m-slow-fail", "m-slow-120s", "m-slow-15s"}
	for i := range wantSlowIDs {
		if gotSlowIDs[i] != wantSlowIDs[i] {
			t.Fatalf("slow list newest-first mismatch: got %v want %v", gotSlowIDs, wantSlowIDs)
		}
	}

	// 3. P95 精确验证：筛选后、分页前，ceil(0.95*n)，无样本子集返回 null。
	calls.Reset()
	for i := 1; i <= 20; i++ {
		calls.RecordCompleted(observability.CallInfo{
			CallID:     fmt.Sprintf("p95-20-%02d", i),
			Endpoint:   "/v1/images/generations",
			ChannelID:  "vivify",
			Model:      "vivify-flux",
			Status:     http.StatusOK,
			DurationMs: int64Ptr(int64(i * 10)), // 10, 20, ..., 200
		})
	}
	// 同渠道再追加 3 条无耗时样本，验证不拉低/不污染 P95 和均值。
	for i := 1; i <= 3; i++ {
		calls.RecordCompleted(observability.CallInfo{
			CallID:     fmt.Sprintf("p95-nodur-%d", i),
			Endpoint:   "/v1/images/generations",
			ChannelID:  "vivify",
			Model:      "vivify-flux",
			Status:     http.StatusOK,
			DurationMs: nil,
		})
	}
	// 单独渠道仅有无耗时样本。
	calls.RecordCompleted(observability.CallInfo{
		CallID:     "nodur-only-1",
		Endpoint:   "/v1/images/generations",
		ChannelID:  "igly",
		Model:      "igly-fast",
		Status:     http.StatusOK,
		DurationMs: nil,
	})

	// 分页 limit=2 offset=0 不影响 P95（仍基于筛选后全量 20 条有效样本：ceil(0.95*20)=19 -> 190ms）。
	_, p95Payload20 := opsGet(t, handler, "/api/monitor/realtime?channel=vivify&limit=2&offset=0", "test-auth")
	s20 := p95Payload20["summary"].(map[string]any)
	if len(p95Payload20["recent"].([]any)) != 2 || p95Payload20["total"] != float64(23) {
		t.Fatalf("pagination mismatch: total=%#v recentLen=%d", p95Payload20["total"], len(p95Payload20["recent"].([]any)))
	}
	if s20["duration_sample_count"] != float64(20) || s20["p95_duration_ms"] != float64(190) || s20["avg_duration_ms"] != float64(105) {
		t.Fatalf("20-sample P95/avg mismatch: %#v", s20)
	}

	// 追加第 21 条有效样本 210ms：ceil(0.95*21)=20 -> 200ms。
	calls.RecordCompleted(observability.CallInfo{
		CallID:     "p95-21",
		Endpoint:   "/v1/images/generations",
		ChannelID:  "vivify",
		Model:      "vivify-flux",
		Status:     http.StatusOK,
		DurationMs: int64Ptr(210),
	})
	_, p95Payload21 := opsGet(t, handler, "/api/monitor/realtime?channel=vivify", "test-auth")
	s21 := p95Payload21["summary"].(map[string]any)
	if s21["duration_sample_count"] != float64(21) || s21["p95_duration_ms"] != float64(200) {
		t.Fatalf("21-sample P95 mismatch: %#v", s21)
	}

	// 仅有无耗时样本的子集：avg/p95 为 null，duration_sample_count=0。
	_, nodurPayload := opsGet(t, handler, "/api/monitor/realtime?channel=igly", "test-auth")
	sn := nodurPayload["summary"].(map[string]any)
	if sn["completed"] != float64(1) || sn["duration_sample_count"] != float64(0) || sn["avg_duration_ms"] != nil || sn["p95_duration_ms"] != nil {
		t.Fatalf("no-duration subset must return null avg/p95: %#v", sn)
	}
}

func TestMonitorF2Eviction404HeadAndReset(t *testing.T) {
	calls := observability.NewCallRecorder()
	for i := 1; i <= observability.DefaultCallCompletedCapacity+1; i++ {
		h, _ := calls.Start(context.Background(), observability.CallInfo{
			CallID:    fmt.Sprintf("evict-%04d", i),
			Endpoint:  "/v1/images/generations",
			ChannelID: "chatgpt",
			Model:     "gpt-image-2.6",
		})
		h.Complete(http.StatusOK, nil)
	}
	handler := opsReadHandler(t, nil, calls, nil, nil)

	// 第 1 条已被挤出 -> GET/HEAD 均返回 404，且 HEAD 无响应体。
	rec404, payload404 := opsGet(t, handler, "/api/monitor/realtime/evict-0001", "test-auth")
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("evicted detail GET status = %d, want 404", rec404.Code)
	}
	detail404, _ := payload404["detail"].(map[string]any)
	if detail404 == nil || detail404["error"] != "request not found" {
		t.Fatalf("evicted detail 404 body mismatch: %#v", payload404)
	}

	head404 := httptest.NewRecorder()
	handler.ServeHTTP(head404, newAdminAuthedRequest(t, handler, "test-auth", http.MethodHead, "/api/monitor/realtime/evict-0001", nil))
	if head404.Code != http.StatusNotFound || head404.Body.Len() != 0 {
		t.Fatalf("evicted detail HEAD status=%d bodyLen=%d", head404.Code, head404.Body.Len())
	}

	// 最新一条存在 -> HEAD 返回 200 且无响应体；列表 HEAD 返回 200 且无响应体。
	head200 := httptest.NewRecorder()
	handler.ServeHTTP(head200, newAdminAuthedRequest(t, handler, "test-auth", http.MethodHead, "/api/monitor/realtime/evict-1001", nil))
	if head200.Code != http.StatusOK || head200.Body.Len() != 0 {
		t.Fatalf("present detail HEAD status=%d bodyLen=%d", head200.Code, head200.Body.Len())
	}
	headList := httptest.NewRecorder()
	handler.ServeHTTP(headList, newAdminAuthedRequest(t, handler, "test-auth", http.MethodHead, "/api/monitor/realtime", nil))
	if headList.Code != http.StatusOK || headList.Body.Len() != 0 {
		t.Fatalf("realtime list HEAD status=%d bodyLen=%d", headList.Code, headList.Body.Len())
	}

	// Reset 后窗口清空，原 evict-1001 立即 404。
	calls.Reset()
	_, afterReset := opsGet(t, handler, "/api/monitor/realtime", "test-auth")
	win := afterReset["window"].(map[string]any)
	if win["completed"] != float64(0) || win["active"] != float64(0) || win["events"] != float64(0) {
		t.Fatalf("Reset did not clear realtime window: %#v", win)
	}
	recAfterReset, _ := opsGet(t, handler, "/api/monitor/realtime/evict-1001", "test-auth")
	if recAfterReset.Code != http.StatusNotFound {
		t.Fatalf("post-reset detail status = %d, want 404", recAfterReset.Code)
	}
}

func TestMonitorF2ActiveTruncationSlowAndEventsCapsAndFiltering(t *testing.T) {
	calls := observability.NewCallRecorder()
	handler := opsReadHandler(t, nil, calls, nil, nil)

	// 启动 205 条在途（前 5 条 vivify，后 200 条 chatgpt）。
	handles := make([]*observability.CallHandle, 0, 205)
	for i := 0; i < 205; i++ {
		ch := "chatgpt"
		model := "gpt-image-2.6"
		if i < 5 {
			ch = "vivify"
			model = "vivify-flux"
		}
		h, _ := calls.Start(context.Background(), observability.CallInfo{
			CallID:    fmt.Sprintf("trunc-%03d", i),
			Endpoint:  "/v1/images/generations",
			ChannelID: ch,
			Operation: "image",
			Model:     model,
		})
		h.RecordStage(observability.StageIngress, observability.StageStatusOK)
		handles = append(handles, h)
	}

	// 另灌 60 条慢请求以验证 slow 上限 50，但 summary.slow_count 为精确 60。
	slowMs := int64(20000)
	for i := 0; i < 60; i++ {
		calls.RecordCompleted(observability.CallInfo{
			CallID:     fmt.Sprintf("slow-cap-%02d", i),
			Endpoint:   "/v1/images/generations",
			ChannelID:  "chatgpt",
			Operation:  "image",
			Model:      "gpt-image-2.6",
			Status:     http.StatusOK,
			DurationMs: &slowMs,
		})
	}

	_, full := opsGet(t, handler, "/api/monitor/realtime", "test-auth")
	win := full["window"].(map[string]any)
	sum := full["summary"].(map[string]any)
	if win["active"] != float64(205) || win["active_capacity"] != float64(200) || win["active_truncated"] != true {
		t.Fatalf("truncation window mismatch: %#v", win)
	}
	if sum["active"] != float64(205) || len(full["active"].([]any)) != 200 {
		t.Fatalf("unfiltered active summary/list mismatch: summary.active=%#v listLen=%d", sum["active"], len(full["active"].([]any)))
	}
	if sum["slow_count"] != float64(60) || len(full["slow"].([]any)) != 50 {
		t.Fatalf("slow cap mismatch: slow_count=%#v listLen=%d", sum["slow_count"], len(full["slow"].([]any)))
	}
	if len(full["events"].([]any)) != 100 || win["events"] != float64(200) || win["events_capacity"] != float64(200) {
		t.Fatalf("events cap mismatch: listLen=%d window=%#v", len(full["events"].([]any)), win)
	}

	// 按 channel=vivify 筛选：在途 5 条、事件仅含 vivify。
	_, filtered := opsGet(t, handler, "/api/monitor/realtime?channel=vivify", "test-auth")
	if filtered["summary"].(map[string]any)["active"] != float64(5) || len(filtered["active"].([]any)) != 5 {
		t.Fatalf("filtered vivify active mismatch: %#v", filtered["summary"])
	}
	for _, rawEv := range filtered["events"].([]any) {
		ev := rawEv.(map[string]any)
		if ev["channel_id"] != "vivify" {
			t.Fatalf("filtered events leaked non-vivify event: %#v", ev)
		}
	}

	// 清理在途并确认计数归零。
	for _, h := range handles {
		h.Complete(http.StatusOK, nil)
	}
	_, clean := opsGet(t, handler, "/api/monitor/realtime", "test-auth")
	cleanWin := clean["window"].(map[string]any)
	if cleanWin["active"] != float64(0) || cleanWin["active_truncated"] != false {
		t.Fatalf("expected active=0 active_truncated=false after completing all: %#v", cleanWin)
	}
	// 验证 JSON 序列化无 NaN/非法编码。
	if _, err := json.Marshal(clean); err != nil {
		t.Fatalf("marshal monitor payload: %v", err)
	}
}

type maintenanceMonitorStorage struct {
	storage.Memory
	maintenance bool
	reason      string
}

func (m maintenanceMonitorStorage) BusinessStorageReady() bool   { return !m.maintenance }
func (m maintenanceMonitorStorage) UnreadyDomains() []string     { return nil }
func (m maintenanceMonitorStorage) IsDomainReady(string) bool    { return !m.maintenance }
func (m maintenanceMonitorStorage) IsMaintenance() bool          { return m.maintenance }
func (m maintenanceMonitorStorage) MaintenanceReason() string    { return m.reason }

var _ storage.DomainReadiness = maintenanceMonitorStorage{}

func assertExactObjectKeys(t *testing.T, label string, obj map[string]any, wantKeys []string) {
	t.Helper()
	wantSet := make(map[string]struct{}, len(wantKeys))
	for _, k := range wantKeys {
		wantSet[k] = struct{}{}
		if _, ok := obj[k]; !ok {
			t.Fatalf("%s missing required key %q; got keys=%v", label, k, obj)
		}
	}
	for k := range obj {
		if _, ok := wantSet[k]; !ok {
			t.Fatalf("%s contains unexpected extra key %q (additionalProperties: false)", label, k)
		}
	}
}

func TestMonitorDashboardQueryValidationAuthAndMaintenance(t *testing.T) {
	calls := observability.NewCallRecorder()
	baseNow := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	curNow := baseNow
	calls.SetClock(func() time.Time { return curNow })

	hCall, _ := calls.Start(context.Background(), observability.CallInfo{
		CallID:    "dash-val-1",
		TraceID:   "trace-val-1",
		RequestID: "req-val-1",
		Endpoint:  "/v1/images/generations",
		ChannelID: "chatgpt",
		Model:     "gpt-image-2.6",
		Operation: "image",
	})
	hCall.AssignRoute("chatgpt", "web")
	hCall.RecordStage(observability.StageIngress, observability.StageStatusStarted)
	curNow = curNow.Add(15 * time.Millisecond)
	hCall.RecordStage(observability.StageIngress, observability.StageStatusOK)
	hCall.Complete(http.StatusOK, nil)
	curNow = curNow.Add(2 * time.Second)

	handler := opsReadHandler(t, nil, calls, nil, nil)

	// 1. 旧请求不带 view（以及 ?view= 空值）绝不附加 dashboard / epoch / as_of / stage_breakdown。
	for _, path := range []string{"/api/monitor/realtime", "/api/monitor/realtime?view="} {
		rec, payload := opsGet(t, handler, path, "test-auth")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("GET %s Cache-Control=%q, want no-store", path, cc)
		}
		if _, hasDash := payload["dashboard"]; hasDash {
			t.Fatalf("legacy GET %s must not include dashboard field", path)
		}
	}
	for _, path := range []string{"/api/monitor/realtime/dash-val-1", "/api/monitor/realtime/dash-val-1?view="} {
		rec, payload := opsGet(t, handler, path, "test-auth")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		for _, forbidden := range []string{"epoch", "as_of", "stage_breakdown"} {
			if _, exists := payload[forbidden]; exists {
				t.Fatalf("legacy detail GET %s must not include %q", path, forbidden)
			}
		}
	}

	// 2. 非法 view 与重复/畸形转义参数在列表与详情上均返回 400 invalid_monitor_view + no-store，HEAD 无体。
	invalidViewTargets := []string{
		"/api/monitor/realtime?view=legacy",
		"/api/monitor/realtime?view=DASHBOARD",
		"/api/monitor/realtime?view=dashboard&view=dashboard",
		"/api/monitor/realtime?view=%ZZ",
		"/api/monitor/realtime/dash-val-1?view=summary",
		"/api/monitor/realtime/dash-val-1?view=DASHBOARD",
		"/api/monitor/realtime/dash-val-1?view=dashboard&view=other",
		"/api/monitor/realtime/dash-val-1?view=%ZZ",
	}
	for _, target := range invalidViewTargets {
		rec, payload := opsGet(t, handler, target, "test-auth")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s status=%d, want 400 body=%s", target, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("GET %s Cache-Control=%q, want no-store", target, cc)
		}
		detail, _ := payload["detail"].(map[string]any)
		if detail == nil || detail["code"] != "invalid_monitor_view" {
			t.Fatalf("GET %s detail=%#v, want code=invalid_monitor_view", target, payload)
		}

		headRec := httptest.NewRecorder()
		handler.ServeHTTP(headRec, newAdminAuthedRequest(t, handler, "test-auth", http.MethodHead, target, nil))
		if headRec.Code != http.StatusBadRequest || headRec.Body.Len() != 0 {
			t.Fatalf("HEAD %s status=%d bodyLen=%d, want 400 empty", target, headRec.Code, headRec.Body.Len())
		}
		if cc := headRec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("HEAD %s Cache-Control=%q, want no-store", target, cc)
		}
	}

	// 3. 非法 range_seconds（含不带 view、带 view=dashboard、重复与非法转义）返回 400 invalid_monitor_range，HEAD 无体。
	invalidRangeTargets := []string{
		"/api/monitor/realtime?view=dashboard&range_seconds=60",
		"/api/monitor/realtime?view=dashboard&range_seconds=600",
		"/api/monitor/realtime?view=dashboard&range_seconds=-300",
		"/api/monitor/realtime?view=dashboard&range_seconds=abc",
		"/api/monitor/realtime?view=dashboard&range_seconds=300&range_seconds=900",
		"/api/monitor/realtime?view=dashboard&range_seconds=%ZZ",
		"/api/monitor/realtime?range_seconds=600",
	}
	for _, target := range invalidRangeTargets {
		rec, payload := opsGet(t, handler, target, "test-auth")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s status=%d, want 400 body=%s", target, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("GET %s Cache-Control=%q, want no-store", target, cc)
		}
		detail, _ := payload["detail"].(map[string]any)
		if detail == nil || detail["code"] != "invalid_monitor_range" {
			t.Fatalf("GET %s detail=%#v, want code=invalid_monitor_range", target, payload)
		}

		headRec := httptest.NewRecorder()
		handler.ServeHTTP(headRec, newAdminAuthedRequest(t, handler, "test-auth", http.MethodHead, target, nil))
		if headRec.Code != http.StatusBadRequest || headRec.Body.Len() != 0 {
			t.Fatalf("HEAD %s status=%d bodyLen=%d, want 400 empty", target, headRec.Code, headRec.Body.Len())
		}
		if cc := headRec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("HEAD %s Cache-Control=%q, want no-store", target, cc)
		}
	}

	// 4. 未认证请求一律 401（早于参数校验），HEAD 无体且保留 no-store。
	for _, target := range []string{
		"/api/monitor/realtime?view=dashboard&range_seconds=300",
		"/api/monitor/realtime?view=invalid&range_seconds=600",
		"/api/monitor/realtime/dash-val-1?view=dashboard",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s unauth status=%d, want 401", method, target, rec.Code)
			}
			if method == http.MethodHead && rec.Body.Len() != 0 {
				t.Fatalf("HEAD %s unauth bodyLen=%d, want 0", target, rec.Body.Len())
			}
		}
	}

	// 5. 维护态返回 503 maintenance_mode，HEAD 无响应体。
	maintStore, err := config.LoadFromMap(map[string]any{"auth-key": "test-auth"}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	maintHandler := NewWithOptions(Options{
		Config:  maintStore,
		Calls:   calls,
		Storage: maintenanceMonitorStorage{maintenance: true, reason: "restore in progress"},
	})
	for _, target := range []string{
		"/api/monitor/realtime?view=dashboard&range_seconds=300",
		"/api/monitor/realtime/dash-val-1?view=dashboard",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			rec := httptest.NewRecorder()
			maintHandler.ServeHTTP(rec, newAdminAuthedRequest(t, maintHandler, "test-auth", method, target, nil))
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("maintenance %s %s status=%d, want 503 body=%s", method, target, rec.Code, rec.Body.String())
			}
			if method == http.MethodHead && rec.Body.Len() != 0 {
				t.Fatalf("maintenance HEAD %s bodyLen=%d, want 0", target, rec.Body.Len())
			}
		}
	}
}

func TestMonitorDashboardContractRangesOverflowExceptionsCapAndHead(t *testing.T) {
	calls := observability.NewCallRecorder()
	baseNow := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	curNow := baseNow
	calls.SetClock(func() time.Time { return curNow })
	handler := opsReadHandler(t, nil, calls, nil, nil)

	// 1. 空闲刚启动（coverage_seconds=0, complete=false）：非 nil 空数组、4 线路、61 趋势点、非空 epoch/as_of。
	recIdle, idlePayload := opsGet(t, handler, "/api/monitor/realtime?view=dashboard", "test-auth")
	if recIdle.Code != http.StatusOK {
		t.Fatalf("idle dashboard status=%d body=%s", recIdle.Code, recIdle.Body.String())
	}
	idleDash := idlePayload["dashboard"].(map[string]any)
	assertExactObjectKeys(t, "idle dashboard", idleDash, []string{
		"epoch", "as_of", "as_of_unix", "range_seconds", "window_seconds",
		"coverage_seconds", "complete", "clock_reset", "totals", "lines",
		"unassigned", "series", "detail_scope", "exceptions",
	})
	if idleDash["complete"] != false || idleDash["coverage_seconds"] != float64(0) || idleDash["range_seconds"] != float64(300) {
		t.Fatalf("idle dashboard header mismatch: %#v", idleDash)
	}
	if idleDash["as_of"] != "2026-12-31 18:00:00" || idleDash["as_of_unix"] != float64(baseNow.Unix()) {
		t.Fatalf("idle dashboard as_of mismatch: as_of=%#v unix=%#v", idleDash["as_of"], idleDash["as_of_unix"])
	}
	if ex, ok := idleDash["exceptions"].([]any); !ok || len(ex) != 0 {
		t.Fatalf("idle exceptions must be non-nil empty array, got %#v", idleDash["exceptions"])
	}
	if len(idleDash["lines"].([]any)) != 4 || len(idleDash["series"].([]any)) != 61 {
		t.Fatalf("idle lines/series len mismatch: lines=%d series=%d", len(idleDash["lines"].([]any)), len(idleDash["series"].([]any)))
	}

	// 2. 推进 60 秒进入完整窗口，混入四线路 + 未分线 + 55 条异常（含 429、504 超时、502 非超时）+ 1 条溢出耗时。
	curNow = baseNow.Add(30 * time.Second)
	int64Ptr := func(v int64) *int64 { return &v }

	// chatgpt:web 成功
	hWeb, _ := calls.Start(context.Background(), observability.CallInfo{
		CallID: "line-web-ok", Endpoint: "/v1/images/generations", ChannelID: "chatgpt", Model: "gpt-image-2.6", Operation: "image", DurationMs: int64Ptr(1200),
	})
	hWeb.AssignRoute("chatgpt", "web")
	hWeb.Complete(http.StatusOK, nil)

	// chatgpt:codex 溢出耗时（> 14946801ms）
	overflowMs := observability.HistogramOverflowLowerBound() + 500
	hCodex, _ := calls.Start(context.Background(), observability.CallInfo{
		CallID: "line-codex-overflow", Endpoint: "/v1/images/generations", ChannelID: "chatgpt", Model: "gpt-image-2.6", Operation: "image", DurationMs: int64Ptr(overflowMs),
	})
	hCodex.AssignRoute("chatgpt", "codex")
	hCodex.Complete(http.StatusOK, nil)

	// 未分线成功（模拟幂等重放或服务内早退）
	hUnassigned, _ := calls.Start(context.Background(), observability.CallInfo{
		CallID: "line-unassigned-ok", Endpoint: "/v1/images/generations", ChannelID: "chatgpt", Model: "gpt-image-2.6", Operation: "image", DurationMs: int64Ptr(5),
	})
	hUnassigned.Complete(http.StatusOK, nil)

	// 55 条异常（30 条 vivify 429 + 25 条 igly 失败含 10 条 504 超时、15 条 502 非超时），验证 exceptions 严格截断 50 条。
	for i := 0; i < 30; i++ {
		h, _ := calls.Start(context.Background(), observability.CallInfo{
			CallID: fmt.Sprintf("ex-viv-429-%02d", i), Endpoint: "/v1/images/generations", ChannelID: "vivify", Model: "vivify-flux", Operation: "image", DurationMs: int64Ptr(300),
		})
		h.AssignRoute("vivify", "vivify")
		h.Complete(http.StatusTooManyRequests, errors.New("rate limited"))
	}
	for i := 0; i < 25; i++ {
		h, _ := calls.Start(context.Background(), observability.CallInfo{
			CallID: fmt.Sprintf("ex-igly-err-%02d", i), Endpoint: "/v1/images/generations", ChannelID: "igly", Model: "igly-fast", Operation: "image", DurationMs: int64Ptr(400),
		})
		h.AssignRoute("igly", "igly")
		if i < 10 {
			h.Complete(http.StatusGatewayTimeout, context.DeadlineExceeded)
		} else {
			h.Complete(http.StatusBadGateway, errors.New("upstream 502"))
		}
	}

	// 1 条在途请求（保持未完成）
	hActive, _ := calls.Start(context.Background(), observability.CallInfo{
		CallID: "active-dash-1", Endpoint: "/v1/images/generations", ChannelID: "chatgpt", Model: "gpt-image-2.6", Operation: "image",
	})
	hActive.AssignRoute("chatgpt", "web")
	defer hActive.Complete(http.StatusOK, nil)

	// 2.5 回归 [R1-W2]：<60s 未满窗口（coverage_seconds=35, complete=false）且 starts=59 > 0 时，totals.rps 必须严格为 0（绝不外推）。
	curNow = baseNow.Add(35 * time.Second)
	recWarm, warmPayload := opsGet(t, handler, "/api/monitor/realtime?view=dashboard&range_seconds=300", "test-auth")
	if recWarm.Code != http.StatusOK {
		t.Fatalf("warmup dashboard status=%d body=%s", recWarm.Code, recWarm.Body.String())
	}
	warmDash := warmPayload["dashboard"].(map[string]any)
	warmTotals := warmDash["totals"].(map[string]any)
	if warmDash["complete"] != false || warmDash["coverage_seconds"] != float64(35) {
		t.Fatalf("warmup header mismatch: complete=%#v cov=%#v", warmDash["complete"], warmDash["coverage_seconds"])
	}
	if warmTotals["starts"] != float64(59) || warmTotals["rps"] != float64(0) {
		t.Fatalf("incomplete window (<60s) with starts>0 must keep totals.rps=0, got starts=%#v rps=%#v", warmTotals["starts"], warmTotals["rps"])
	}

	// 推进到 baseNow + 65s，确保所有提交秒闭合且 coverage_seconds=60, complete=true。
	curNow = baseNow.Add(65 * time.Second)

	// 3. 验证 range_seconds=300 与 range_seconds=900 的完整封闭字段集与数值对账。
	for _, tc := range []struct {
		query      string
		wantRange  int
		wantSeries int
	}{
		{"/api/monitor/realtime?view=dashboard&range_seconds=300", 300, 61},
		{"/api/monitor/realtime?view=dashboard&range_seconds=900", 900, 181},
	} {
		rec, payload := opsGet(t, handler, tc.query, "test-auth")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", tc.query, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("GET %s Cache-Control=%q, want no-store", tc.query, cc)
		}
		dash := payload["dashboard"].(map[string]any)
		if dash["range_seconds"] != float64(tc.wantRange) || dash["complete"] != true || dash["coverage_seconds"] != float64(60) {
			t.Fatalf("GET %s header mismatch: range=%#v complete=%#v cov=%#v", tc.query, dash["range_seconds"], dash["complete"], dash["coverage_seconds"])
		}

		totals := dash["totals"].(map[string]any)
		assertExactObjectKeys(t, "totals", totals, []string{
			"starts", "rps", "active", "completed", "success", "failed", "rate_limited",
			"timeout", "unknown", "exceptions", "success_rate", "avg_duration_ms",
			"p95_duration_ms", "p95_approx", "p95_lower_ms", "p95_overflow", "p95_degraded",
			"duration_sample_count", "slow_count", "very_slow_count",
		})
		if totals["starts"] != float64(59) || totals["rps"] != float64(0.98) || totals["active"] != float64(1) || totals["completed"] != float64(58) {
			t.Fatalf("totals counts/rps mismatch: %#v", totals)
		}
		if totals["success"] != float64(3) || totals["rate_limited"] != float64(30) || totals["failed"] != float64(25) || totals["timeout"] != float64(10) || totals["exceptions"] != float64(55) {
			t.Fatalf("totals error breakdown mismatch: %#v", totals)
		}

		lines := dash["lines"].([]any)
		if len(lines) != 4 {
			t.Fatalf("lines len=%d, want 4", len(lines))
		}
		wantKeys := []string{"chatgpt:web", "chatgpt:codex", "vivify:vivify", "igly:igly"}
		for i, rawLine := range lines {
			line := rawLine.(map[string]any)
			assertExactObjectKeys(t, "line["+wantKeys[i]+"]", line, []string{
				"key", "channel_id", "line_id", "label", "active", "assigned", "completed",
				"success", "failed", "rate_limited", "timeout", "unknown", "exceptions",
				"success_rate", "avg_duration_ms", "p95_duration_ms", "p95_approx",
				"p95_lower_ms", "p95_overflow", "p95_degraded", "duration_sample_count",
			})
			if line["key"] != wantKeys[i] {
				t.Fatalf("line[%d].key=%#v, want %q", i, line["key"], wantKeys[i])
			}
		}
		// chatgpt:codex 溢出桶：p95_overflow=true, p95_duration_ms=null, p95_lower_ms=HistogramOverflowLowerBound()
		codexLine := lines[1].(map[string]any)
		if codexLine["p95_overflow"] != true || codexLine["p95_duration_ms"] != nil || codexLine["p95_lower_ms"] != float64(observability.HistogramOverflowLowerBound()) {
			t.Fatalf("codex overflow P95 mismatch: %#v", codexLine)
		}

		unassigned := dash["unassigned"].(map[string]any)
		assertExactObjectKeys(t, "unassigned", unassigned, []string{
			"active", "completed", "success", "failed", "rate_limited", "timeout", "unknown", "exceptions",
		})
		if unassigned["completed"] != float64(1) || unassigned["success"] != float64(1) {
			t.Fatalf("unassigned mismatch: %#v", unassigned)
		}

		series := dash["series"].([]any)
		if len(series) != tc.wantSeries {
			t.Fatalf("GET %s series len=%d, want %d", tc.query, len(series), tc.wantSeries)
		}
		for idx, rawPt := range series {
			pt := rawPt.(map[string]any)
			assertExactObjectKeys(t, fmt.Sprintf("series[%d]", idx), pt, []string{
				"at", "at_unix", "covered", "rpm", "active", "p95_duration_ms",
				"p95_overflow", "p95_degraded", "failed_5s", "rate_limited_5s",
			})
		}

		scope := dash["detail_scope"].(map[string]any)
		assertExactObjectKeys(t, "detail_scope", scope, []string{
			"active_returned", "active_total", "active_capacity", "active_truncated",
			"recent_returned", "recent_retained", "recent_capacity",
			"exceptions_returned", "exceptions_retained", "exceptions_capacity", "exceptions_truncated",
			"events_returned", "events_retained", "events_capacity",
		})
		exceptions := dash["exceptions"].([]any)
		if len(exceptions) != 50 || scope["exceptions_returned"] != float64(50) || scope["exceptions_retained"] != float64(55) || scope["exceptions_capacity"] != float64(50) || scope["exceptions_truncated"] != true {
			t.Fatalf("exceptions truncation mismatch: len=%d scope=%#v", len(exceptions), scope)
		}
		// 异常最新在前：最后写入的是 ex-igly-err-24。
		if exceptions[0].(map[string]any)["call_id"] != "ex-igly-err-24" {
			t.Fatalf("exceptions newest-first mismatch: first=%#v", exceptions[0])
		}

		// HEAD 无响应体 + no-store
		headRec := httptest.NewRecorder()
		handler.ServeHTTP(headRec, newAdminAuthedRequest(t, handler, "test-auth", http.MethodHead, tc.query, nil))
		if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("HEAD %s status=%d bodyLen=%d cc=%q", tc.query, headRec.Code, headRec.Body.Len(), headRec.Header().Get("Cache-Control"))
		}
	}

	// 4. 服务端渠道筛选仅作用明细与 exceptions，绝不改变 dashboard 全局统计！
	_, filteredPayload := opsGet(t, handler, "/api/monitor/realtime?view=dashboard&channel=igly&range_seconds=300", "test-auth")
	fDash := filteredPayload["dashboard"].(map[string]any)
	fTotals := fDash["totals"].(map[string]any)
	if fTotals["completed"] != float64(58) || fTotals["exceptions"] != float64(55) {
		t.Fatalf("channel filter must not alter global dashboard totals: %#v", fTotals)
	}
	fScope := fDash["detail_scope"].(map[string]any)
	fExceptions := fDash["exceptions"].([]any)
	if len(fExceptions) != 25 || fScope["exceptions_returned"] != float64(25) || fScope["exceptions_retained"] != float64(25) || fScope["exceptions_truncated"] != false {
		t.Fatalf("filtered igly exceptions mismatch: len=%d scope=%#v", len(fExceptions), fScope)
	}
}

func TestMonitorDashboardEndToEndRouteAssignmentReplayErrorsAndStageBreakdown(t *testing.T) {
	fx := newMonitorF2Fixture(t)
	baseNow := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curNow := baseNow
	fx.calls.SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	})
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	defaultPNG := mustMakeTestPNG(t, 4, 4, color.RGBA{R: 50, G: 160, B: 230, A: 255})

	// 推进 60s 使窗口覆盖完整。
	advance(60 * time.Second)

	// 1. 正常生图（带幂等键）：触发真实 OnRouteAssigned("chatgpt", "web") 与完整 5 阶段耗时分解。
	fx.setExecHook(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		advance(40 * time.Millisecond)
		return media.ProviderOutput{
			Images:        []media.ProviderImageOutput{{Bytes: defaultPNG, ContentType: "image/png"}},
			UpstreamID:    "up-e2e-1",
			OutboundCount: 1,
		}, nil
	})
	req1 := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"secret prompt never leak","response_format":"b64_json"}`))
	req1.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Idempotency-Key", "idem-monitor-e2e-1")
	rec1 := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first image generation status=%d body=%s", rec1.Code, rec1.Body.String())
	}

	// 2. 幂等重放（相同 Idempotency-Key）：不应触发新线路分配（chatgpt:web assigned 保持 1，归 unassigned）。
	reqReplay := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"secret prompt never leak","response_format":"b64_json"}`))
	reqReplay.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	reqReplay.Header.Set("Content-Type", "application/json")
	reqReplay.Header.Set("Idempotency-Key", "idem-monitor-e2e-1")
	recReplay := httptest.NewRecorder()
	fx.handler.ServeHTTP(recReplay, reqReplay)
	if recReplay.Code != http.StatusOK {
		t.Fatalf("idempotent replay status=%d body=%s", recReplay.Code, recReplay.Body.String())
	}

	// 3. 502 普通上游错误（带凭据 -> failed +1，timeout 不增加，凭据必须脱敏）。
	fx.setExecHook(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		return media.ProviderOutput{}, errors.New("proxy http://alice:supersecretpass@10.1.2.3:8080 failed Bearer sk-secret-502-leak")
	})
	req502 := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"bad gateway case","response_format":"b64_json"}`))
	req502.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	req502.Header.Set("Content-Type", "application/json")
	rec502 := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec502, req502)
	if rec502.Code != http.StatusBadGateway {
		t.Fatalf("502 status=%d, want 502 body=%s", rec502.Code, rec502.Body.String())
	}

	// 4. 504 上游超时（context.DeadlineExceeded -> failed +1, timeout +1, reason_code="timeout"）。
	fx.setExecHook(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		return media.ProviderOutput{}, &media.ProviderError{
			StatusCode: http.StatusGatewayTimeout,
			Message:    "upstream timed out",
			Err:        context.DeadlineExceeded,
		}
	})
	req504 := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"timeout case","response_format":"b64_json"}`))
	req504.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	req504.Header.Set("Content-Type", "application/json")
	rec504 := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec504, req504)
	if rec504.Code != http.StatusGatewayTimeout {
		t.Fatalf("504 status=%d, want 504 body=%s", rec504.Code, rec504.Body.String())
	}

	// 5. 管理员单图诊断（POST /api/diagnostics/images）先阻塞于上游以验证在途详情 ?view=dashboard 的
	// in_progress=true 与实时 elapsed_ms，放行后验证完整 5 阶段耗时分解与真实 OnRouteAssigned。
	entered := make(chan struct{})
	release := make(chan struct{})
	fx.setExecHook(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		close(entered)
		<-release
		advance(25 * time.Millisecond)
		return media.ProviderOutput{
			Images:        []media.ProviderImageOutput{{Bytes: defaultPNG, ContentType: "image/png"}},
			UpstreamID:    "up-diag-1",
			OutboundCount: 1,
		}, nil
	})
	diagDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		diagReq := newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodPost, "/api/diagnostics/images",
			strings.NewReader(`{"model":"gpt-image-2.6","prompt":"diag secret prompt","confirm_quota_consumption":true,"response_format":"b64_json"}`))
		diagReq.Header.Set("Content-Type", "application/json")
		diagRec := httptest.NewRecorder()
		fx.handler.ServeHTTP(diagRec, diagReq)
		diagDone <- diagRec
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight diagnostic request")
	}
	advance(150 * time.Millisecond)

	_, liveSnap := opsGet(t, fx.handler, "/api/monitor/realtime?view=dashboard", fx.adminSecret)
	liveActive := liveSnap["active"].([]any)
	if len(liveActive) != 1 {
		t.Fatalf("expected 1 active call, got %#v", liveActive)
	}
	liveItem := liveActive[0].(map[string]any)
	activeID := liveItem["call_id"].(string)
	if liveItem["line_id"] != "web" || liveItem["elapsed_ms"] == nil {
		t.Fatalf("in-flight active item expected line_id=web & elapsed_ms, got %#v", liveItem)
	}
	_, activeDetail := opsGet(t, fx.handler, "/api/monitor/realtime/"+activeID+"?view=dashboard", fx.adminSecret)
	activeSpans := activeDetail["stage_breakdown"].([]any)
	lastSpan := activeSpans[len(activeSpans)-1].(map[string]any)
	if lastSpan["stage"] != observability.StageUpstreamExecute || lastSpan["status"] != observability.StageStatusStarted || lastSpan["in_progress"] != true {
		t.Fatalf("in-flight tail span mismatch: %#v", lastSpan)
	}
	close(release)
	diagRec := <-diagDone
	if diagRec.Code != http.StatusOK {
		t.Fatalf("diagnostics image status=%d body=%s", diagRec.Code, diagRec.Body.String())
	}

	// 6. 429 限流失败（放于最后避免冷却窗口影响后续同账号请求：rate_limited +1，不误记 timeout）。
	fx.setExecHook(func(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		return media.ProviderOutput{}, &media.ProviderError{
			FeedbackKind: policy.FeedbackRateLimited,
			StatusCode:   http.StatusTooManyRequests,
			Message:      "upstream 429 with Bearer sk-secret-429-leak",
		}
	})
	req429 := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"rate limited case","response_format":"b64_json"}`))
	req429.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	req429.Header.Set("Content-Type", "application/json")
	rec429 := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec429, req429)
	if rec429.Code != http.StatusTooManyRequests {
		t.Fatalf("rate limit status=%d, want 429 body=%s", rec429.Code, rec429.Body.String())
	}

	// 推进 2 秒闭合所有提交秒，读取 dashboard 对账。
	advance(2 * time.Second)

	dashRec, dashPayload := opsGet(t, fx.handler, "/api/monitor/realtime?view=dashboard&range_seconds=300", fx.adminSecret)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("dashboard status=%d body=%s", dashRec.Code, dashRec.Body.String())
	}
	rawDashBody := dashRec.Body.String()
	for _, secret := range []string{
		fx.chatgptKey, "secret-f2-web-token-do-not-leak", "supersecretpass",
		"sk-secret-429-leak", "sk-secret-502-leak", "secret prompt never leak", "diag secret prompt",
	} {
		if strings.Contains(rawDashBody, secret) {
			t.Fatalf("dashboard response leaked sensitive content %q", secret)
		}
	}

	dash := dashPayload["dashboard"].(map[string]any)
	epoch, _ := dash["epoch"].(string)
	if epoch == "" {
		t.Fatalf("expected non-empty dashboard epoch, got %#v", dash)
	}
	totals := dash["totals"].(map[string]any)
	// 总计 6 次调用：1 正常生图 + 1 幂等重放 + 1 502 + 1 504 + 1 诊断 + 1 429。
	if totals["starts"] != float64(6) || totals["completed"] != float64(6) ||
		totals["success"] != float64(3) || totals["rate_limited"] != float64(1) ||
		totals["failed"] != float64(2) || totals["timeout"] != float64(1) ||
		totals["exceptions"] != float64(3) {
		t.Fatalf("e2e totals mismatch: %#v", totals)
	}

	lines := dash["lines"].([]any)
	webLine := lines[0].(map[string]any)
	// chatgpt:web 分配 5 次（1 正常 + 1 502 + 1 504 + 1 诊断 + 1 429），幂等重放不触发分线！
	if webLine["key"] != "chatgpt:web" || webLine["assigned"] != float64(5) || webLine["completed"] != float64(5) ||
		webLine["success"] != float64(2) || webLine["rate_limited"] != float64(1) ||
		webLine["failed"] != float64(2) || webLine["timeout"] != float64(1) {
		t.Fatalf("chatgpt:web line metrics mismatch (replay must not assign route): %#v", webLine)
	}
	unassigned := dash["unassigned"].(map[string]any)
	if unassigned["completed"] != float64(1) || unassigned["success"] != float64(1) {
		t.Fatalf("unassigned replay metrics mismatch: %#v", unassigned)
	}

	// 检查最近 6 条记录：找到诊断请求、幂等重放请求与 504 超时请求。
	recent := dashPayload["recent"].([]any)
	if len(recent) != 6 {
		t.Fatalf("recent len=%d, want 6", len(recent))
	}
	var diagCallID, replayCallID, timeoutCallID string
	for _, rawItem := range recent {
		item := rawItem.(map[string]any)
		switch {
		case item["endpoint"] == "/api/diagnostics/images":
			diagCallID, _ = item["call_id"].(string)
			if item["line_id"] != "web" {
				t.Fatalf("diagnostic call expected line_id=web, got %#v", item)
			}
		case item["status"] == float64(http.StatusGatewayTimeout):
			timeoutCallID, _ = item["call_id"].(string)
			if item["reason_code"] != "timeout" {
				t.Fatalf("504 call expected reason_code=timeout, got %#v", item)
			}
		case item["status"] == float64(http.StatusBadGateway):
			if _, hasRC := item["reason_code"]; hasRC {
				t.Fatalf("502 call must not have reason_code=timeout: %#v", item)
			}
		case item["status"] == float64(http.StatusOK) && item["endpoint"] == "/v1/images/generations":
			if _, hasLine := item["line_id"]; !hasLine {
				replayCallID, _ = item["call_id"].(string)
			}
		}
	}
	if diagCallID == "" || replayCallID == "" || timeoutCallID == "" {
		t.Fatalf("failed to locate expected calls: diag=%q replay=%q timeout=%q", diagCallID, replayCallID, timeoutCallID)
	}

	// 7. 查详情 ?view=dashboard：验证 epoch/as_of/stage_breakdown 与闭环结构（含 HEAD 无体）。
	diagDetailRec, diagDetailPayload := opsGet(t, fx.handler, "/api/monitor/realtime/"+diagCallID+"?view=dashboard", fx.adminSecret)
	if diagDetailRec.Code != http.StatusOK || diagDetailRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("dashboard detail status=%d cc=%q", diagDetailRec.Code, diagDetailRec.Header().Get("Cache-Control"))
	}
	if diagDetailPayload["epoch"] != epoch || diagDetailPayload["as_of"] == "" {
		t.Fatalf("detail epoch/as_of mismatch: got epoch=%#v want=%q as_of=%#v", diagDetailPayload["epoch"], epoch, diagDetailPayload["as_of"])
	}
	spans := diagDetailPayload["stage_breakdown"].([]any)
	if len(spans) != 5 {
		t.Fatalf("diagnostic completed call expected 5 stage spans, got %d: %#v", len(spans), spans)
	}
	wantStages := []string{
		observability.StageIngress,
		observability.StageAccountSelect,
		observability.StageProxyResolve,
		observability.StageUpstreamExecute,
		observability.StageResultSave,
	}
	for i, rawSpan := range spans {
		sp := rawSpan.(map[string]any)
		if sp["stage"] != wantStages[i] || sp["status"] != observability.StageStatusOK || sp["in_progress"] != false || sp["truncated"] != false {
			t.Fatalf("span[%d] mismatch: %#v", i, sp)
		}
		if _, hasLineID := sp["line_id"]; hasLineID {
			t.Fatalf("MonitorStageSpan must not expose extra line_id: %#v", sp)
		}
		if _, hasIncomplete := sp["incomplete"]; hasIncomplete {
			t.Fatalf("MonitorStageSpan must use truncated instead of incomplete: %#v", sp)
		}
	}

	// 幂等重放详情仅经历 ingress 阶段，不伪造选号/上游阶段。
	_, replayDetail := opsGet(t, fx.handler, "/api/monitor/realtime/"+replayCallID+"?view=dashboard", fx.adminSecret)
	replaySpans := replayDetail["stage_breakdown"].([]any)
	if len(replaySpans) == 0 || replaySpans[0].(map[string]any)["stage"] != observability.StageIngress {
		t.Fatalf("replay detail stage_breakdown mismatch: %#v", replaySpans)
	}
	for _, rawSpan := range replaySpans {
		if rawSpan.(map[string]any)["stage"] == observability.StageUpstreamExecute {
			t.Fatalf("idempotent replay must not emit upstream_execute span: %#v", replaySpans)
		}
	}

	// 8. Reset 后离窗 404 且 epoch 切换，HEAD 无响应体。
	fx.calls.Reset()
	evictRec, evictBody := opsGet(t, fx.handler, "/api/monitor/realtime/"+diagCallID+"?view=dashboard", fx.adminSecret)
	if evictRec.Code != http.StatusNotFound {
		t.Fatalf("post-reset dashboard detail status=%d, want 404", evictRec.Code)
	}
	if detail, _ := evictBody["detail"].(map[string]any); detail == nil || detail["error"] != "request not found" {
		t.Fatalf("post-reset 404 body mismatch: %#v", evictBody)
	}
	evictHead := httptest.NewRecorder()
	fx.handler.ServeHTTP(evictHead, newAdminAuthedRequest(t, fx.handler, fx.adminSecret, http.MethodHead, "/api/monitor/realtime/"+diagCallID+"?view=dashboard", nil))
	if evictHead.Code != http.StatusNotFound || evictHead.Body.Len() != 0 {
		t.Fatalf("post-reset detail HEAD status=%d bodyLen=%d", evictHead.Code, evictHead.Body.Len())
	}
	_, afterResetDash := opsGet(t, fx.handler, "/api/monitor/realtime?view=dashboard", fx.adminSecret)
	if afterResetDash["dashboard"].(map[string]any)["epoch"] == epoch {
		t.Fatalf("expected epoch to change after Reset, still %q", epoch)
	}
}

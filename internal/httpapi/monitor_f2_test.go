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

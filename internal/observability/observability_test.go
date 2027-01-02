package observability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRedactAuthMasksSecrets(t *testing.T) {
	t.Parallel()
	input := strings.Join([]string{
		`access_token=eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.aaa.bbb`,
		`Authorization: Bearer abcdef`,
		`sk-abcdefghijklmnopqrstuvwxyz`,
		`https://proxyuser:hunter2@proxy.example/path`,
		`http://singletokensecret@proxy.example:8080`,
		`http://emptysecret:@proxy.example:8080`,
		`http://:onlypasssecret@proxy.example:8080`,
		`socks4://s4user:s4pass@10.0.0.1:1080`,
		`?api_key=secret-value`,
		`password: hunter2`,
	}, " ")
	got := RedactAuth(input, 1000)
	for _, leak := range []string{
		"abcdef", "proxyuser", "hunter2", "singletokensecret",
		"emptysecret", "onlypasssecret", "s4user", "s4pass",
		"secret-value", "abcdefghijklmnopqrstuvwxyz",
	} {
		if strings.Contains(got, leak) {
			t.Fatalf("secret %q leaked in %q", leak, got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected redaction marker, got %q", got)
	}
}

func TestSanitizeMasksBase64AndTokens(t *testing.T) {
	t.Parallel()
	payload := map[string]any{
		"event":    "image_result",
		"token":    "abcdefghijklmnopqrstuvwxyz",
		"b64_json": strings.Repeat("A", 80) + "==",
		"prompt":   "data:image/png;base64," + strings.Repeat("B", 64),
	}
	got := SanitizeValue(payload).(map[string]any)
	if got["token"] != "abcdefghij..." {
		t.Fatalf("token mask = %#v", got["token"])
	}
	if strings.Contains(got["b64_json"].(string), strings.Repeat("A", 80)) {
		t.Fatalf("b64 leaked: %#v", got["b64_json"])
	}
	if strings.Contains(got["prompt"].(string), strings.Repeat("B", 64)) {
		t.Fatalf("data url leaked: %#v", got["prompt"])
	}
}

func TestSanitizeMasksBareBase64(t *testing.T) {
	t.Parallel()
	bare := strings.Repeat("/v7+", 16) // 64 bytes, contains +/, valid base64
	got := SanitizeValue(bare).(string)
	if strings.Contains(got, bare) {
		t.Fatalf("bare base64 leaked: %q", got)
	}
	if !strings.Contains(got, "base64 len=") {
		t.Fatalf("expected base64 mask, got %q", got)
	}

	nested := SanitizeValue(map[string]any{"note": bare}).(map[string]any)
	if strings.Contains(nested["note"].(string), bare) {
		t.Fatalf("nested bare base64 leaked: %#v", nested["note"])
	}

	short := strings.Repeat("A", 32) + "=="
	if SanitizeValue(short).(string) != short {
		t.Fatalf("short non-matching string should stay: %q", SanitizeValue(short))
	}
	alpha := strings.Repeat("Ab", 40)
	if SanitizeValue(alpha).(string) != alpha {
		t.Fatalf("alphanumeric without +/= should stay: %q", SanitizeValue(alpha))
	}
}

func TestLoggerRingAndRedaction(t *testing.T) {
	logger := NewLogger([]string{"info", "warning", "error"})
	logger.capacity = 2
	logger.Info(map[string]any{"event": "first", "token": "super-secret-token"})
	logger.Info("second")
	logger.Info("third")
	logger.Debug("should-be-filtered")
	records := logger.Records(10)
	if len(records) != 2 {
		t.Fatalf("records = %#v", records)
	}
	if records[0].Message != "third" || records[1].Message != "second" {
		t.Fatalf("ring order = %#v", records)
	}
	logger.SetLevels([]string{"info"})
	logger.Info(`Bearer sk-abcdefghijklmnopqrstuvwxyz`)
	latest := logger.Records(1)
	if strings.Contains(latest[0].Message, "sk-abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("logger leaked key: %#v", latest[0])
	}
}

func TestCallRecorderCompletesOnce(t *testing.T) {
	recorder := NewCallRecorder()
	started, _ := recorder.Start(context.Background(), CallInfo{Endpoint: "/v1/chat/completions", ChannelID: "chatgpt"})
	started.Complete(200, nil)
	started.Complete(500, context.Canceled)
	snap := recorder.Snapshot()
	if len(snap) != 1 || snap[0].Status != 200 || snap[0].ChannelID != "chatgpt" {
		t.Fatalf("snapshot = %#v", snap)
	}
	if snap[0].Error != "" {
		t.Fatalf("second Complete must not overwrite: %#v", snap[0])
	}
}

func TestCallRecorderStartSetsTime(t *testing.T) {
	recorder := NewCallRecorder()
	started, _ := recorder.Start(context.Background(), CallInfo{CallID: "call-t", Endpoint: "/v1/chat/completions"})
	started.Complete(200, nil)
	started, _ = recorder.Start(context.Background(), CallInfo{CallID: "call-e", Time: "2026-08-26 12:00:00", Endpoint: "/v1/chat/completions"})
	started.Complete(200, nil)
	snap := recorder.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("snapshot = %#v", snap)
	}
	if snap[0].Time == "" {
		t.Fatalf("Start must auto-fill timestamp, got %#v", snap[0])
	}
	if snap[1].Time != "2026-08-26 12:00:00" {
		t.Fatalf("explicit Time must be preserved, got %#v", snap[1])
	}
}

func TestSanitizeIDAcceptsSafeOpaqueFormat(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"abc-123",
		"req_abc_123",
		strings.Repeat("a", maxRequestIDLength),
		"  trimmed-value  ",
	} {
		if got := sanitizeID(value); got == "" {
			t.Fatalf("sanitizeID(%q) should be accepted", value)
		}
	}
}

func TestSanitizeIDRejectsCredentialsAndInjection(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"",
		"   ",
		strings.Repeat("a", maxRequestIDLength+1),
		"Bearer abcdef",
		"bearer token-value",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.aaa.bbb",
		"req-id\r\nX-Injected: 1",
		"req-id\nX-Injected: 1",
		"space in id",
		"dot.value",
		"slash/id",
		"query?x=1",
	} {
		if got := sanitizeID(value); got != "" {
			t.Fatalf("sanitizeID(%q) must be rejected, got %q", value, got)
		}
	}
}

func TestIDsFromRequestSanitizesInvalidHeaders(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	req.Header.Set(RequestIDHeader, "Bearer sk-secret")
	req.Header.Set(TraceIDHeader, "eyJhbGciOiJIUzI1NiJ9.aaa.bbb")
	requestID, traceID := IDsFromRequest(req)
	if requestID == "" || strings.Contains(requestID, "sk-secret") {
		t.Fatalf("invalid request id must be regenerated, got %q", requestID)
	}
	if traceID != requestID {
		t.Fatalf("invalid trace id must fall back to request id, got %q", traceID)
	}
}

func TestIDsFromRequestPreservesValidOpaqueIDs(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	req.Header.Set(RequestIDHeader, "req-valid-123")
	req.Header.Set(TraceIDHeader, "trace_valid_456")
	requestID, traceID := IDsFromRequest(req)
	if requestID != "req-valid-123" || traceID != "trace_valid_456" {
		t.Fatalf("valid ids must be preserved: %q %q", requestID, traceID)
	}
}

func TestCallRecorderLifecycleStagesDurationAndFindCall(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	base := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	now := base
	recorder.SetClock(func() time.Time { return now })

	var handle *CallHandle
	handle, _ = recorder.Start(context.Background(), CallInfo{
		CallID:   "call-life-1",
		TraceID:  "trace-life-1",
		Endpoint: "/v1/images/generations",
		Model:    "gpt-image-2.6",
	})

	// 在途期可见，且未完成前无 DurationMs / CompletedAt。
	activeSnap := recorder.SnapshotRealtime()
	if activeSnap.ActiveTotal != 1 || len(activeSnap.Active) != 1 || activeSnap.ActiveTruncated {
		t.Fatalf("unexpected active snapshot: %+v", activeSnap)
	}
	if !activeSnap.Active[0].Active || activeSnap.Active[0].DurationMs != nil || activeSnap.Active[0].CompletedAt != "" {
		t.Fatalf("active call must not expose completion fields: %+v", activeSnap.Active[0])
	}
	if activeSnap.Active[0].StartedAt == "" || activeSnap.Active[0].StartedAt != activeSnap.Active[0].Time {
		t.Fatalf("StartedAt must align with Time: %+v", activeSnap.Active[0])
	}

	// 未知阶段名必须被忽略，不污染 CurrentStage 与事件环。
	handle.RecordStage("arbitrary_uncontrolled_stage", StageStatusStarted)
	if info := handle.Info(); info.CurrentStage != "" || len(info.Stages) != 0 {
		t.Fatalf("unknown stage must be ignored, got %+v", info)
	}

	handle.UpdateMeta("chatgpt", "image", "gpt-image-2.6")
	now = base.Add(250 * time.Millisecond)
	handle.RecordStage(StageIngress, StageStatusOK)
	now = base.Add(1500 * time.Millisecond)
	handle.RecordStage(StageUpstreamExecute, StageStatusStarted)

	foundActive, ok := recorder.FindCall("call-life-1")
	if !ok || !foundActive.Active || foundActive.ChannelID != "chatgpt" || foundActive.CurrentStage != StageUpstreamExecute {
		t.Fatalf("FindCall active mismatch: ok=%v info=%+v", ok, foundActive)
	}
	if len(foundActive.Stages) != 2 || foundActive.Stages[1].ElapsedMs == nil || *foundActive.Stages[1].ElapsedMs != 1500 {
		t.Fatalf("unexpected active stages: %+v", foundActive.Stages)
	}

	// 推进到 15000ms 完成 -> 应命中 Slow=true；再次 Complete / RecordStage / UpdateMeta 均忽略。
	now = base.Add(15 * time.Second)
	handle.Complete(http.StatusOK, nil)
	now = base.Add(30 * time.Second)
	handle.Complete(http.StatusInternalServerError, errors.New("Authorization: Bearer sk-should-not-overwrite"))
	handle.RecordStage(StageResultSave, StageStatusFailed)
	handle.UpdateMeta("vivify", "edit", "other-model")

	snap := recorder.SnapshotRealtime()
	if snap.ActiveTotal != 0 || len(snap.Active) != 0 || len(snap.Completed) != 1 {
		t.Fatalf("post-complete snapshot mismatch: %+v", snap)
	}
	got := snap.Completed[0]
	if got.Active || got.Status != http.StatusOK || got.Error != "" || got.ChannelID != "chatgpt" || got.Model != "gpt-image-2.6" {
		t.Fatalf("completed call altered after completion: %+v", got)
	}
	if got.DurationMs == nil || *got.DurationMs != 15000 || !got.Slow {
		t.Fatalf("expected 15000ms slow call, got %+v", got)
	}
	if got.CompletedAt == "" || len(got.Stages) != 2 {
		t.Fatalf("completed metadata mismatch: %+v", got)
	}
	foundDone, ok := recorder.FindCall("call-life-1")
	if !ok || foundDone.Active || foundDone.DurationMs == nil || *foundDone.DurationMs != 15000 {
		t.Fatalf("FindCall completed mismatch: ok=%v info=%+v", ok, foundDone)
	}
}

func TestCallRecorderManualUnmeasuredHasNilDurationAndRedactsError(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()

	// 1. 直接手工构造 StartedCall（未走 Start，无单调起点）完成时，DurationMs 必须保持 nil，绝不伪造 0。
	var captured CallInfo
	manual := &StartedCall{
		info: CallInfo{CallID: "manual-direct", Endpoint: "/v1/images/generations"},
		done: func(ci CallInfo) { captured = ci },
	}
	manual.Complete(http.StatusBadGateway, errors.New("proxy failed http://alice:superpass@10.0.0.1:8080 Bearer sk-secret-xyz"))
	if captured.DurationMs != nil || captured.Slow {
		t.Fatalf("manual unmeasured call must keep nil DurationMs and Slow=false: %+v", captured)
	}
	if strings.Contains(captured.Error, "superpass") || strings.Contains(captured.Error, "sk-secret-xyz") {
		t.Fatalf("error leaked secret: %q", captured.Error)
	}

	// 2. RecordCompleted 未设置 DurationMs 时也保持 nil，绝不伪造 0。
	rec := recorder.RecordCompleted(CallInfo{
		CallID:   "manual-rec-1",
		Endpoint: "/v1/images/generations",
		Status:   http.StatusInternalServerError,
		Error:    "upstream error Bearer sk-another-secret",
	})
	if rec.DurationMs != nil || rec.Slow {
		t.Fatalf("RecordCompleted without DurationMs must remain nil: %+v", rec)
	}
	if strings.Contains(rec.Error, "sk-another-secret") {
		t.Fatalf("RecordCompleted error leaked secret: %q", rec.Error)
	}
}

func TestCallRecorderBoundedWindowsAndActiveTruncation(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()

	// 1. 超过 200 在途上限（启动 205 个），总计数精确且标记 active_truncated=true，全部 Complete 后准确归零。
	const totalActive = DefaultCallActiveCapacity + 5
	handles := make([]*CallHandle, 0, totalActive)
	for i := 0; i < totalActive; i++ {
		h, _ := recorder.Start(context.Background(), CallInfo{
			CallID:   fmt.Sprintf("act-%03d", i),
			Endpoint: "/v1/images/generations",
			Model:    "gpt-image-2.6",
		})
		handles = append(handles, h)
	}
	snap := recorder.SnapshotRealtime()
	if snap.ActiveTotal != totalActive {
		t.Fatalf("ActiveTotal = %d, want %d", snap.ActiveTotal, totalActive)
	}
	if len(snap.Active) != DefaultCallActiveCapacity {
		t.Fatalf("len(Active) = %d, want %d", len(snap.Active), DefaultCallActiveCapacity)
	}
	if !snap.ActiveTruncated {
		t.Fatalf("expected ActiveTruncated=true when %d active exceeds %d", totalActive, DefaultCallActiveCapacity)
	}

	// 完成前 5 条：active_total=200，但仍有 5 条未在明细中，故 active_truncated 仍为 true。
	for i := 0; i < 5; i++ {
		handles[i].Complete(http.StatusOK, nil)
	}
	mid := recorder.SnapshotRealtime()
	if mid.ActiveTotal != totalActive-5 || len(mid.Active) != DefaultCallActiveCapacity-5 || !mid.ActiveTruncated {
		t.Fatalf("mid truncation state mismatch: total=%d len=%d trunc=%v", mid.ActiveTotal, len(mid.Active), mid.ActiveTruncated)
	}

	// 全部完成：active_total=0、len(Active)=0、active_truncated=false。
	for i := 5; i < totalActive; i++ {
		handles[i].Complete(http.StatusOK, nil)
	}
	done := recorder.SnapshotRealtime()
	if done.ActiveTotal != 0 || len(done.Active) != 0 || done.ActiveTruncated {
		t.Fatalf("expected zero active after all complete: total=%d len=%d trunc=%v", done.ActiveTotal, len(done.Active), done.ActiveTruncated)
	}
	if len(done.Completed) != totalActive {
		t.Fatalf("len(Completed) = %d, want %d", len(done.Completed), totalActive)
	}

	// 2. 单调用事件上限 16、全局事件环上限 200。
	recorder.Reset()
	evCall, _ := recorder.Start(context.Background(), CallInfo{CallID: "ev-call", Endpoint: "/v1/images/generations"})
	for i := 0; i < DefaultPerCallStagesLimit+4; i++ {
		evCall.RecordStage(StageUpstreamExecute, StageStatusStarted)
	}
	if got := len(evCall.Info().Stages); got != DefaultPerCallStagesLimit {
		t.Fatalf("per-call stages len = %d, want %d", got, DefaultPerCallStagesLimit)
	}
	evCall.Complete(http.StatusOK, nil)

	for i := 0; i < DefaultStageEventCapacity+30; i++ {
		h, _ := recorder.Start(context.Background(), CallInfo{CallID: fmt.Sprintf("ev-ring-%03d", i), Endpoint: "/v1/images/generations"})
		h.RecordStage(StageIngress, StageStatusOK)
		h.Complete(http.StatusOK, nil)
	}
	evSnap := recorder.SnapshotRealtime()
	if len(evSnap.Events) != DefaultStageEventCapacity {
		t.Fatalf("global events len = %d, want %d", len(evSnap.Events), DefaultStageEventCapacity)
	}

	// 3. 完成窗口 1001 条淘汰：第 1 条被挤出，保留末 1000 条。
	recorder.Reset()
	for i := 1; i <= DefaultCallCompletedCapacity+1; i++ {
		h, _ := recorder.Start(context.Background(), CallInfo{
			CallID:   fmt.Sprintf("ring-%04d", i),
			Endpoint: "/v1/images/generations",
		})
		h.Complete(http.StatusOK, nil)
	}
	ringSnap := recorder.SnapshotRealtime()
	if len(ringSnap.Completed) != DefaultCallCompletedCapacity {
		t.Fatalf("completed window len = %d, want %d", len(ringSnap.Completed), DefaultCallCompletedCapacity)
	}
	if ringSnap.Completed[0].CallID != "ring-0002" || ringSnap.Completed[len(ringSnap.Completed)-1].CallID != "ring-1001" {
		t.Fatalf("ring eviction order wrong: first=%s last=%s", ringSnap.Completed[0].CallID, ringSnap.Completed[len(ringSnap.Completed)-1].CallID)
	}
	if _, ok := recorder.FindCall("ring-0001"); ok {
		t.Fatalf("evicted ring-0001 must not be found")
	}
	if _, ok := recorder.FindCall("ring-1001"); !ok {
		t.Fatalf("latest ring-1001 must be found")
	}
}

func TestCallRecorderResetIsolatesStaleHandles(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()

	stale, _ := recorder.Start(context.Background(), CallInfo{CallID: "stale-active", Endpoint: "/v1/images/generations"})
	stale.RecordStage(StageIngress, StageStatusStarted)
	finished, _ := recorder.Start(context.Background(), CallInfo{CallID: "stale-done", Endpoint: "/v1/images/generations"})
	finished.Complete(http.StatusOK, nil)

	recorder.Reset()
	empty := recorder.SnapshotRealtime()
	if empty.ActiveTotal != 0 || len(empty.Active) != 0 || len(empty.Completed) != 0 || len(empty.Events) != 0 {
		t.Fatalf("Reset must clear all windows: %+v", empty)
	}

	fresh, _ := recorder.Start(context.Background(), CallInfo{CallID: "fresh-active", Endpoint: "/v1/images/generations"})
	// 旧世代句柄在 Reset 后继续上报阶段与完成，绝不能扣减新世代计数或写回新快照。
	stale.RecordStage(StageUpstreamExecute, StageStatusFailed)
	stale.Complete(http.StatusBadGateway, errors.New("stale failure"))

	after := recorder.SnapshotRealtime()
	if after.ActiveTotal != 1 || len(after.Active) != 1 || after.Active[0].CallID != "fresh-active" {
		t.Fatalf("stale handle polluted active window: %+v", after)
	}
	if len(after.Completed) != 0 || len(after.Events) != 0 {
		t.Fatalf("stale handle polluted completed/events window: completed=%d events=%d", len(after.Completed), len(after.Events))
	}
	fresh.Complete(http.StatusOK, nil)
	finalSnap := recorder.SnapshotRealtime()
	if finalSnap.ActiveTotal != 0 || len(finalSnap.Completed) != 1 || finalSnap.Completed[0].CallID != "fresh-active" {
		t.Fatalf("final snapshot mismatch: %+v", finalSnap)
	}
}

func TestCallRecorderConcurrentReadWriteSafety(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	var wg sync.WaitGroup

	// 并发写入与阶段埋点
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				h, _ := recorder.Start(context.Background(), CallInfo{
					CallID:   fmt.Sprintf("w%d-c%d", worker, i),
					Endpoint: "/v1/images/generations",
					Model:    "gpt-image-2.6",
				})
				h.UpdateMeta("chatgpt", "image", "gpt-image-2.6")
				h.RecordStage(StageIngress, StageStatusOK)
				h.RecordStage(StageAccountSelect, StageStatusOK)
				h.RecordStage(StageUpstreamExecute, StageStatusStarted)
				h.Complete(http.StatusOK, nil)
				h.Complete(http.StatusInternalServerError, errors.New("duplicate complete"))
			}
		}(g)
	}

	// 并发读取快照与查询
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				snap := recorder.SnapshotRealtime()
				_ = len(snap.Active) + len(snap.Completed) + len(snap.Events)
				_, _ = recorder.FindCall("w0-c10")
			}
		}()
	}

	wg.Wait()
	final := recorder.SnapshotRealtime()
	if final.ActiveTotal != 0 || len(final.Active) != 0 {
		t.Fatalf("concurrent workers left active calls: total=%d len=%d", final.ActiveTotal, len(final.Active))
	}
	if len(final.Completed) != 480 {
		t.Fatalf("completed count = %d, want 480", len(final.Completed))
	}
}

func TestCallRecorderSanitizesAndTruncatesInboundMetadata(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()

	jwt3Part := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJzZWNyZXQtdXNlciJ9.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	jwt2Part := "eyJhbGciOiJIUzI1NiJ9.eyJwbGF5bG9hZCI6InNlY3JldDIifQ"
	bearerSecret := "super-secret-bearer-token-999"
	proxyPass := "hunter2proxysecret"

	// 1. Start 入站超长多字节 UTF-8 + 携带 Bearer 与 JWT 的元数据
	overlongModel := "Bearer " + bearerSecret + " " + jwt3Part + " " + strings.Repeat("模型", 80)
	overlongEndpoint := "/v1/images/generations?api_key=querysecret123&" + strings.Repeat("路", 60)
	overlongTrace := "trace-" + jwt2Part + "-" + strings.Repeat("t", 160)

	h, _ := recorder.Start(context.Background(), CallInfo{
		CallID:   "call-meta-cap-1",
		TraceID:  overlongTrace,
		Endpoint: overlongEndpoint,
		Model:    overlongModel,
	})
	h.RecordStage(StageIngress, StageStatusStarted)

	// 检查在途快照与阶段事件环
	activeSnap := recorder.SnapshotRealtime()
	if len(activeSnap.Active) != 1 || len(activeSnap.Events) != 1 {
		t.Fatalf("unexpected active snapshot: active=%d events=%d", len(activeSnap.Active), len(activeSnap.Events))
	}
	act := activeSnap.Active[0]
	for name, val := range map[string]string{
		"model":    act.Model,
		"endpoint": act.Endpoint,
		"trace_id": act.TraceID,
	} {
		if len(val) > maxCallModelBytes {
			t.Fatalf("active %s exceeded %d bytes: len=%d val=%q", name, maxCallModelBytes, len(val), val)
		}
		if !utf8.ValidString(val) {
			t.Fatalf("active %s produced invalid UTF-8: %q", name, val)
		}
	}
	for _, secret := range []string{bearerSecret, "SflKxwRJSMeKKF2", "eyJzdWIi", "eyJwbGF5bG9hZCI", "querysecret123"} {
		if strings.Contains(act.Model, secret) || strings.Contains(act.Endpoint, secret) || strings.Contains(act.TraceID, secret) {
			t.Fatalf("active call leaked secret %q: %+v", secret, act)
		}
		if strings.Contains(activeSnap.Events[0].Model, secret) || strings.Contains(activeSnap.Events[0].TraceID, secret) {
			t.Fatalf("stage event leaked secret %q: %+v", secret, activeSnap.Events[0])
		}
	}
	if len(activeSnap.Events[0].Model) > maxCallModelBytes || !utf8.ValidString(activeSnap.Events[0].Model) {
		t.Fatalf("stage event model invalid/unbounded: len=%d valid=%v", len(activeSnap.Events[0].Model), utf8.ValidString(activeSnap.Events[0].Model))
	}

	// 2. UpdateMeta 传入带 2 段 eyJ + 换行注入 + 超长中文的模型名，再次 RecordStage 与 Complete
	dirtyUpdateModel := "prefix-" + jwt2Part + "\r\nhttp://admin:" + proxyPass + "@10.0.0.1:8080/" + strings.Repeat("画", 80)
	h.UpdateMeta("chatgpt", "image", dirtyUpdateModel)
	h.RecordStage(StageUpstreamExecute, StageStatusFailed)
	h.Complete(http.StatusBadGateway, errors.New("Authorization: Bearer "+bearerSecret+" "+strings.Repeat("错", 120)))

	doneSnap := recorder.SnapshotRealtime()
	if len(doneSnap.Completed) != 1 || len(doneSnap.Events) != 2 {
		t.Fatalf("unexpected completed snapshot: completed=%d events=%d", len(doneSnap.Completed), len(doneSnap.Events))
	}
	done := doneSnap.Completed[0]
	if len(done.Model) > maxCallModelBytes || !utf8.ValidString(done.Model) {
		t.Fatalf("completed model invalid/unbounded: len=%d valid=%v val=%q", len(done.Model), utf8.ValidString(done.Model), done.Model)
	}
	if strings.ContainsAny(done.Model, "\r\n") {
		t.Fatalf("completed model retained CR/LF: %q", done.Model)
	}
	if len(done.Error) > maxCallErrorBytes || !utf8.ValidString(done.Error) {
		t.Fatalf("completed error invalid/unbounded: len=%d valid=%v val=%q", len(done.Error), utf8.ValidString(done.Error), done.Error)
	}
	for _, secret := range []string{bearerSecret, proxyPass, "eyJwbGF5bG9hZCI", jwt2Part} {
		if strings.Contains(done.Model, secret) || strings.Contains(done.Error, secret) {
			t.Fatalf("completed call leaked secret %q: model=%q err=%q", secret, done.Model, done.Error)
		}
		if strings.Contains(doneSnap.Events[1].Model, secret) {
			t.Fatalf("second stage event leaked secret %q: %+v", secret, doneSnap.Events[1])
		}
	}

	// 3. RecordCompleted 直接写入超长含凭据元数据同样必须脱敏并安全截断
	rec := recorder.RecordCompleted(CallInfo{
		CallID:   "call-meta-rec-2",
		Endpoint: "/v1/images/edits",
		Model:    "Bearer " + bearerSecret + " " + strings.Repeat("图", 70),
		Error:    "http://u:" + proxyPass + "@proxy.local:8080 " + strings.Repeat("失", 120),
	})
	if len(rec.Model) > maxCallModelBytes || !utf8.ValidString(rec.Model) || strings.Contains(rec.Model, bearerSecret) {
		t.Fatalf("RecordCompleted model not sanitized/bounded: len=%d val=%q", len(rec.Model), rec.Model)
	}
	if len(rec.Error) > maxCallErrorBytes || !utf8.ValidString(rec.Error) || strings.Contains(rec.Error, proxyPass) {
		t.Fatalf("RecordCompleted error not sanitized/bounded: len=%d val=%q", len(rec.Error), rec.Error)
	}
}

func TestCallRecorderAssignRouteStageLineIDNonBackfillAndElapsedMs(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()
	base := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	now := base
	recorder.SetClock(func() time.Time { return now })

	h, _ := recorder.Start(context.Background(), CallInfo{
		CallID:    "call-route-1",
		Endpoint:  "/v1/images/generations",
		Model:     "gpt-image-2.6",
		ChannelID: "chatgpt",
		LineID:    "codex", // Start 阶段尚无权威选号，必须清零归入未分线
	})

	now = base.Add(120 * time.Millisecond)
	h.RecordStage(StageIngress, StageStatusStarted)
	now = base.Add(180 * time.Millisecond)
	h.RecordStage(StageIngress, StageStatusOK)

	// 在途快照应填充 ElapsedMs 且尚未分线。
	now = base.Add(350 * time.Millisecond)
	snap1 := recorder.SnapshotRealtime()
	if len(snap1.Active) != 1 {
		t.Fatalf("len(Active) = %d, want 1", len(snap1.Active))
	}
	if snap1.Active[0].LineID != "" {
		t.Fatalf("unassigned active LineID = %q, want empty", snap1.Active[0].LineID)
	}
	if snap1.Active[0].ElapsedMs == nil || *snap1.Active[0].ElapsedMs != 350 {
		t.Fatalf("active ElapsedMs = %v, want 350", snap1.Active[0].ElapsedMs)
	}

	// 首次权威分线到 chatgpt:web；非法组合与重复分线必须忽略。
	h.AssignRoute("chatgpt", "unknown")
	h.AssignRoute("chatgpt", "web")
	h.AssignRoute("chatgpt", "codex")
	// 分线后 UpdateMeta 不应覆盖权威 ChannelID。
	h.UpdateMeta("vivify", "image", "gpt-image-2.6")

	now = base.Add(500 * time.Millisecond)
	h.RecordStage(StageUpstreamExecute, StageStatusStarted)

	snap2 := recorder.SnapshotRealtime()
	if snap2.Active[0].ChannelID != "chatgpt" || snap2.Active[0].LineID != "web" || snap2.Active[0].Operation != "image" {
		t.Fatalf("assigned active call mismatch: %+v", snap2.Active[0])
	}
	// 早先事件绝不回填 LineID，后续事件携带 "web"。
	if len(snap2.Events) != 3 {
		t.Fatalf("events len = %d, want 3", len(snap2.Events))
	}
	if snap2.Events[0].LineID != "" || snap2.Events[1].LineID != "" || snap2.Events[2].LineID != "web" {
		t.Fatalf("stage event LineID backfill violation: %+v", snap2.Events)
	}

	now = base.Add(900 * time.Millisecond)
	h.Complete(http.StatusOK, nil)
	snap3 := recorder.SnapshotRealtime()
	if len(snap3.Completed) != 1 {
		t.Fatalf("completed len = %d, want 1", len(snap3.Completed))
	}
	done := snap3.Completed[0]
	if done.ElapsedMs != nil {
		t.Fatalf("completed call must not retain ElapsedMs: %v", *done.ElapsedMs)
	}
	if done.DurationMs == nil || *done.DurationMs != 900 || done.LineID != "web" {
		t.Fatalf("completed call mismatch: %+v", done)
	}
	if len(done.Stages) != 3 || done.Stages[0].LineID != "" || done.Stages[2].LineID != "web" {
		t.Fatalf("completed stages LineID mismatch: %+v", done.Stages)
	}
}

func TestCallRecorderCompleteWithReasonTimeoutAndJSONBackwardCompat(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()

	// 1. 504 自动归类 timeout
	h1, _ := recorder.Start(context.Background(), CallInfo{CallID: "t-504", Endpoint: "/v1/images/generations"})
	h1.Complete(http.StatusGatewayTimeout, errors.New("gateway timeout"))

	// 2. context.DeadlineExceeded 包装错误自动归类 timeout
	h2, _ := recorder.Start(context.Background(), CallInfo{CallID: "t-ddl", Endpoint: "/v1/images/generations"})
	h2.Complete(http.StatusBadGateway, fmt.Errorf("upstream call: %w", context.DeadlineExceeded))

	// 3. 普通 502/500 绝不能误标为 timeout
	h3, _ := recorder.Start(context.Background(), CallInfo{CallID: "t-502", Endpoint: "/v1/images/generations"})
	h3.Complete(http.StatusBadGateway, errors.New("upstream timeout text but not deadline"))

	// 4. 显式受控 reasonCode="timeout"
	h4, _ := recorder.Start(context.Background(), CallInfo{CallID: "t-explicit", Endpoint: "/v1/images/generations"})
	h4.CompleteWithReason(http.StatusBadGateway, errors.New("upstream stalled"), "TIMEOUT")

	// 5. 非受控 reasonCode 丢弃
	h5, _ := recorder.Start(context.Background(), CallInfo{CallID: "t-uncontrolled", Endpoint: "/v1/images/generations"})
	h5.CompleteWithReason(http.StatusInternalServerError, errors.New("err"), "Bearer sk-secret-123")

	snap := recorder.Snapshot()
	if len(snap) != 5 {
		t.Fatalf("len(snap) = %d, want 5", len(snap))
	}
	wantReasons := []string{ReasonCodeTimeout, ReasonCodeTimeout, "", ReasonCodeTimeout, ""}
	for i, want := range wantReasons {
		if snap[i].ReasonCode != want {
			t.Fatalf("snap[%d] (%s) ReasonCode = %q, want %q", i, snap[i].CallID, snap[i].ReasonCode, want)
		}
	}

	// 验证向后兼容 JSON：未设置 line_id / elapsed_ms / reason_code 时 omitempty 省略。
	raw, err := json.Marshal(snap[2])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, omittedKey := range []string{"line_id", "elapsed_ms", "reason_code"} {
		if _, exists := obj[omittedKey]; exists {
			t.Fatalf("unexpected key %q in backward-compatible JSON: %s", omittedKey, string(raw))
		}
	}
}

func TestCallRecorderO1RingBuffersMultiWrapOrderAndFind(t *testing.T) {
	t.Parallel()
	recorder := NewCallRecorder()

	const totalCalls = DefaultCallCompletedCapacity*3 + 321
	for i := 1; i <= totalCalls; i++ {
		h, _ := recorder.Start(context.Background(), CallInfo{
			CallID:   fmt.Sprintf("wrap-%04d", i),
			Endpoint: "/v1/images/generations",
		})
		if i%3 == 0 {
			h.RecordStage(StageIngress, StageStatusOK)
		}
		h.Complete(http.StatusOK, nil)
	}

	snap := recorder.Snapshot()
	if len(snap) != DefaultCallCompletedCapacity {
		t.Fatalf("len(Snapshot) = %d, want %d", len(snap), DefaultCallCompletedCapacity)
	}
	firstWant := totalCalls - DefaultCallCompletedCapacity + 1
	for i, item := range snap {
		wantID := fmt.Sprintf("wrap-%04d", firstWant+i)
		if item.CallID != wantID {
			t.Fatalf("snap[%d].CallID = %q, want %q", i, item.CallID, wantID)
		}
	}

	rt := recorder.SnapshotRealtime()
	if len(rt.Events) != DefaultStageEventCapacity {
		t.Fatalf("len(Events) = %d, want %d", len(rt.Events), DefaultStageEventCapacity)
	}
	// 验证事件环严格旧→新顺序
	lastEvCall := fmt.Sprintf("wrap-%04d", totalCalls-(totalCalls%3))
	if rt.Events[len(rt.Events)-1].CallID != lastEvCall {
		t.Fatalf("last event CallID = %q, want %q", rt.Events[len(rt.Events)-1].CallID, lastEvCall)
	}

	if _, ok := recorder.FindCall(fmt.Sprintf("wrap-%04d", firstWant-1)); ok {
		t.Fatalf("evicted call must not be found")
	}
	if found, ok := recorder.FindCall(fmt.Sprintf("wrap-%04d", firstWant)); !ok || found.CallID != fmt.Sprintf("wrap-%04d", firstWant) {
		t.Fatalf("oldest retained call must be found, ok=%v got=%+v", ok, found)
	}
	if found, ok := recorder.FindCall(fmt.Sprintf("wrap-%04d", totalCalls)); !ok || found.CallID != fmt.Sprintf("wrap-%04d", totalCalls) {
		t.Fatalf("newest retained call must be found, ok=%v got=%+v", ok, found)
	}
}

func TestC04RedactAuth_ProxyAtPasswordAndQuotedMultiSegmentCookies(t *testing.T) {
	t.Parallel()

	// 1. 含单个与多个 @ 的代理密码，且不跨路径/查询/引号边界误吞后续内容。
	proxyCases := []struct {
		name     string
		in       string
		wantLeak []string
		wantKeep []string
	}{
		{
			name:     "http_multi_at_with_path_at",
			in:       `proxy failed: http://puser:p@ss@word@127.0.0.1:8888/api/@keep?x=1`,
			wantLeak: []string{"puser", "p@ss@word", "ss@word"},
			wantKeep: []string{"http://[REDACTED]@127.0.0.1:8888/api/@keep?x=1"},
		},
		{
			name:     "socks5h_user_at_and_pass_at",
			in:       `dial socks5h://alice@corp:my@sec@ret@10.0.0.8:1080 failed`,
			wantLeak: []string{"alice@corp", "my@sec@ret", "sec@ret"},
			wantKeep: []string{"socks5h://[REDACTED]@10.0.0.8:1080"},
		},
		{
			name:     "quoted_url_does_not_cross_quote_boundary",
			in:       `{"url":"https://u:p@ss@proxy.local:8443/v1","contact":"ops@example.com"}`,
			wantLeak: []string{"p@ss"},
			wantKeep: []string{`"https://[REDACTED]@proxy.local:8443/v1"`, `"contact":"ops@example.com"`},
		},
		{
			name:     "url_without_userinfo_keeps_path_and_query_at",
			in:       `https://example.com/users/@public?contact=help@example.com`,
			wantLeak: nil,
			wantKeep: []string{`https://example.com/users/@public?contact=help@example.com`},
		},
	}
	for _, tc := range proxyCases {
		got := RedactAuth(tc.in, 2000)
		for _, leak := range tc.wantLeak {
			if strings.Contains(got, leak) {
				t.Fatalf("[%s] leaked %q in %q", tc.name, leak, got)
			}
		}
		for _, keep := range tc.wantKeep {
			if !strings.Contains(got, keep) {
				t.Fatalf("[%s] expected %q in %q", tc.name, keep, got)
			}
		}
	}

	// 2. 多段引号包裹 Cookie / Set-Cookie 整段脱敏且保持引号配对与幂等性。
	cookieCases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "double_quoted_equals",
			in:   `Cookie="a=1; __Host-sid=SECRET_VAL_1; theme=dark" ok`,
			want: `Cookie="[REDACTED]" ok`,
		},
		{
			name: "json_header_cookie",
			in:   `{"Cookie": "a=1; __Host-sid=SECRET_VAL_2", "status": 502}`,
			want: `{"Cookie": "[REDACTED]", "status": 502}`,
		},
		{
			name: "single_quoted_set_cookie",
			in:   `Set-Cookie='a=1; __Secure-sid=SECRET_VAL_3; HttpOnly; Path=/' done`,
			want: `Set-Cookie='[REDACTED]' done`,
		},
		{
			name: "json_header_set_cookie",
			in:   `{"Set-Cookie": "sid=SECRET_VAL_4; Path=/; Secure"}`,
			want: `{"Set-Cookie": "[REDACTED]"}`,
		},
		{
			name: "colon_double_quoted_cookie",
			in:   `Cookie: "a=1; __Host-sid=SECRET_VAL_5"`,
			want: `Cookie: "[REDACTED]"`,
		},
	}
	for _, tc := range cookieCases {
		got := RedactAuth(tc.in, 2000)
		if got != tc.want {
			t.Fatalf("[%s] RedactAuth = %q, want %q", tc.name, got, tc.want)
		}
		// 再次脱敏必须完全幂等（绝不重复拼接引号）。
		if got2 := RedactAuth(got, 2000); got2 != tc.want {
			t.Fatalf("[%s] RedactAuth not idempotent: second=%q want=%q", tc.name, got2, tc.want)
		}
	}
}

func TestRedactAuth_FastPathEquivalence(t *testing.T) {
	t.Parallel()
	for _, safe := range []string{
		"gpt-image-2.6",
		"req-valid-123",
		"user-01@example.test",
		"upstream timeout without secret",
	} {
		if mayContainSensitiveAuthText(safe) {
			t.Fatalf("expected fast path (false) for safe input %q", safe)
		}
		if got := RedactAuth(safe, 256); got != safe {
			t.Fatalf("RedactAuth(%q) = %q, want %q", safe, got, safe)
		}
	}

	sensitiveCases := []struct {
		raw       string
		forbidden string
	}{
		{"Bearer SecretToken123456", "SecretToken123456"},
		{"bEaReR MixedCase999", "MixedCase999"},
		{"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig12345", "eyJhbGciOiJIUzI1NiJ9"},
		{"sk-1234567890abcdef1234", "sk-1234567890abcdef1234"},
		{"rt_refreshsecret123", "rt_refreshsecret123"},
		{"jm_live_secret123456", "jm_live_secret123456"},
		{"http://alice:superpass@127.0.0.1:8080/x", "superpass"},
		{"password=TopSecret123", "TopSecret123"},
		{"Cookie: sid=MyCookieVal", "MyCookieVal"},
	}
	for _, tc := range sensitiveCases {
		if !mayContainSensitiveAuthText(tc.raw) {
			t.Fatalf("expected slow path (true) for sensitive input %q", tc.raw)
		}
		got := RedactAuth(tc.raw, 512)
		if strings.Contains(got, tc.forbidden) {
			t.Fatalf("RedactAuth(%q) leaked %q in %q", tc.raw, tc.forbidden, got)
		}
	}
}

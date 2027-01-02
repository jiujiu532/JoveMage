package observability

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestC04Trace_CallIDContextAndSubStageWhitelist(t *testing.T) {
	if got := CallIDFrom(nil); got != "" {
		t.Fatalf("nil context CallIDFrom = %q, want empty", got)
	}
	ctx := WithCallID(context.Background(), "  call_test_123  ")
	if got := CallIDFrom(ctx); got != "call_test_123" {
		t.Fatalf("CallIDFrom = %q, want call_test_123", got)
	}

	allowed := []string{
		SubStageUpload,
		SubStageRequirements,
		SubStageSubmit,
		SubStagePoll,
		SubStageStream,
		SubStageDownload,
		SubStageAuthRefresh,
	}
	for _, name := range allowed {
		if got := NormalizeSubStageName("  " + strings.ToUpper(name) + " "); got != name {
			t.Fatalf("NormalizeSubStageName(%q) = %q, want %q", name, got, name)
		}
	}
	for _, bad := range []string{"", "unknown", "cookie", "prompt", "proxy_connect"} {
		if got := NormalizeSubStageName(bad); got != "" {
			t.Fatalf("NormalizeSubStageName(%q) = %q, want empty", bad, got)
		}
	}
}

func TestC04Trace_PollCoalescingOverlappingStreamDownloadAndSnapshot(t *testing.T) {
	rec := NewCallRecorder()
	started, _ := rec.Start(context.Background(), CallInfo{
		CallID:    "call_substage_01",
		TraceID:   "trace_01",
		RequestID: "req_01",
		Endpoint:  "/v1/images/generations",
		Model:     "gpt-image-2.6",
		ChannelID: "chatgpt",
		LineID:    "codex",
		Operation: "generate",
	})

	started.RecordStage(StageIngress, StageStatusOK)
	started.RecordStage(StageAccountSelect, StageStatusOK)
	started.RecordStage(StageProxyResolve, StageStatusOK)
	started.RecordStage(StageUpstreamExecute, StageStatusStarted)

	// 未知子事件应被静默忽略，绝不污染 sub_events。
	started.RecordSubStage("arbitrary_secret_stage", StageStatusStarted, "secret")
	started.RecordSubStage("arbitrary_secret_stage", StageStatusOK, "secret")

	// submit
	started.RecordSubStage(SubStageSubmit, StageStatusStarted, "")
	time.Sleep(3 * time.Millisecond)
	started.RecordSubStage(SubStageSubmit, StageStatusOK, "")

	// 连续 4 次 poll 应折叠为 1 条，记录 count=4 与首末次耗时。
	for i := 0; i < 4; i++ {
		started.RecordSubStage(SubStagePoll, StageStatusStarted, "")
		if i == 0 {
			time.Sleep(2 * time.Millisecond)
		} else if i == 3 {
			time.Sleep(5 * time.Millisecond)
		} else {
			time.Sleep(1 * time.Millisecond)
		}
		started.RecordSubStage(SubStagePoll, StageStatusOK, "")
	}

	// 嵌套重叠场景（类似 Codex SSE 流式期间同时下载资源 URL）：
	// stream 启动 -> download 启动/完成 -> stream 完成，两者各自独立，不提前关闭 stream。
	started.RecordSubStage(SubStageStream, StageStatusStarted, "")
	time.Sleep(2 * time.Millisecond)
	started.RecordSubStage(SubStageDownload, StageStatusStarted, "")
	time.Sleep(3 * time.Millisecond)
	started.RecordSubStage(SubStageDownload, StageStatusOK, "Authorization: Bearer secret-tok\r\n")
	time.Sleep(2 * time.Millisecond)
	started.RecordSubStage(SubStageStream, StageStatusOK, "")

	started.RecordStage(StageUpstreamExecute, StageStatusOK)
	started.RecordStage(StageResultSave, StageStatusOK)

	snap := started.CompleteAndSnapshot(200, nil, "")
	if snap.StagesTruncated {
		t.Fatalf("unexpected StagesTruncated=true")
	}
	if snap.Info.CallID != "call_substage_01" {
		t.Fatalf("snap.Info.CallID = %q, want call_substage_01", snap.Info.CallID)
	}
	if len(snap.Spans) != 5 {
		t.Fatalf("len(snap.Spans) = %d, want 5", len(snap.Spans))
	}
	if len(snap.SubEvents) != 4 {
		t.Fatalf("len(snap.SubEvents) = %d, want 4 (submit, coalesced poll, download, stream): %+v", len(snap.SubEvents), snap.SubEvents)
	}

	// 验证 submit
	if snap.SubEvents[0].SubStage != SubStageSubmit || snap.SubEvents[0].Count != 1 || snap.SubEvents[0].Status != StageStatusOK {
		t.Fatalf("unexpected submit event: %+v", snap.SubEvents[0])
	}
	// 验证 poll 折叠
	pollEv := snap.SubEvents[1]
	if pollEv.SubStage != SubStagePoll || pollEv.ParentStage != StageUpstreamExecute || pollEv.Count != 4 || pollEv.Status != StageStatusOK {
		t.Fatalf("unexpected coalesced poll event: %+v", pollEv)
	}
	if pollEv.StartOffsetMs == nil || pollEv.EndOffsetMs == nil || pollEv.DurationMs == nil {
		t.Fatalf("poll offsets/duration missing: %+v", pollEv)
	}
	if *pollEv.EndOffsetMs < *pollEv.StartOffsetMs || *pollEv.DurationMs != (*pollEv.EndOffsetMs-*pollEv.StartOffsetMs) {
		t.Fatalf("poll offset math mismatch: %+v", pollEv)
	}
	if pollEv.FirstDurationMs == nil || pollEv.LastDurationMs == nil {
		t.Fatalf("poll first/last duration missing: %+v", pollEv)
	}

	// 验证嵌套 download 与 stream 的重叠区间及脱敏
	dlEv := snap.SubEvents[2]
	stEv := snap.SubEvents[3]
	if dlEv.SubStage != SubStageDownload || stEv.SubStage != SubStageStream {
		t.Fatalf("expected download then stream, got %q then %q", dlEv.SubStage, stEv.SubStage)
	}
	if strings.Contains(dlEv.Reason, "secret-tok") || strings.Contains(dlEv.Reason, "\r") || strings.Contains(dlEv.Reason, "\n") {
		t.Fatalf("download reason leaked secret or control char: %q", dlEv.Reason)
	}
	if stEv.StartOffsetMs == nil || dlEv.StartOffsetMs == nil || stEv.EndOffsetMs == nil || dlEv.EndOffsetMs == nil {
		t.Fatalf("overlapping stream/download offsets missing: st=%+v dl=%+v", stEv, dlEv)
	}
	if *stEv.StartOffsetMs > *dlEv.StartOffsetMs || *stEv.EndOffsetMs < *dlEv.EndOffsetMs {
		t.Fatalf("expected stream [%d..%d] to encompass download [%d..%d]", *stEv.StartOffsetMs, *stEv.EndOffsetMs, *dlEv.StartOffsetMs, *dlEv.EndOffsetMs)
	}

	// 重复调用 CompleteAndSnapshot 必须幂等返回冻结快照，且终结后 RecordSubStage 不再生效。
	started.RecordSubStage(SubStageAuthRefresh, StageStatusOK, "late")
	snap2 := started.CompleteAndSnapshot(500, errors.New("late error"), "timeout")
	if snap2.Info.Status != 200 || len(snap2.SubEvents) != 4 {
		t.Fatalf("second CompleteAndSnapshot mutated frozen state: status=%d sub=%d", snap2.Info.Status, len(snap2.SubEvents))
	}
}

func TestC04Trace_OpenSubStageFlushAndTruncationFlags(t *testing.T) {
	// 1. 子事件超过 32 条上限触发 StagesTruncated=true，且未闭合子事件如实输出 started（不伪造 duration）。
	rec := NewCallRecorder()
	c1, _ := rec.Start(context.Background(), CallInfo{CallID: "call_trunc_sub"})
	for i := 0; i < DefaultPerCallSubEventsLimit+5; i++ {
		c1.RecordSubStage(SubStageAuthRefresh, StageStatusStarted, "")
		c1.RecordSubStage(SubStageAuthRefresh, StageStatusOK, "")
	}
	// 留一个未闭合的 stream（仅在尚未超限前场景单独验证 flushOpenSubStagesLocked）
	snap1 := c1.CompleteAndSnapshot(502, errors.New("upstream error"), "")
	if !snap1.StagesTruncated {
		t.Fatalf("expected StagesTruncated=true when non-poll sub-events exceed %d", DefaultPerCallSubEventsLimit)
	}
	if len(snap1.SubEvents) != DefaultPerCallSubEventsLimit {
		t.Fatalf("len(SubEvents) = %d, want %d", len(snap1.SubEvents), DefaultPerCallSubEventsLimit)
	}

	// 2. 未闭合子阶段在请求超时终结时保留为 started，DurationMs 必须为 nil（不补零伪造）。
	c2, _ := rec.Start(context.Background(), CallInfo{CallID: "call_open_sub"})
	c2.RecordSubStage(SubStageStream, StageStatusStarted, "eof_wait")
	snap2 := c2.CompleteAndSnapshot(504, context.DeadlineExceeded, "timeout")
	if len(snap2.SubEvents) != 1 {
		t.Fatalf("len(snap2.SubEvents) = %d, want 1", len(snap2.SubEvents))
	}
	if snap2.SubEvents[0].SubStage != SubStageStream || snap2.SubEvents[0].Status != StageStatusStarted || snap2.SubEvents[0].DurationMs != nil {
		t.Fatalf("unclosed sub-stage should stay started with nil DurationMs: %+v", snap2.SubEvents[0])
	}

	// 3. 主阶段事件超过 16 条也应置 StagesTruncated=true。
	c3, _ := rec.Start(context.Background(), CallInfo{CallID: "call_trunc_stage"})
	for i := 0; i < DefaultPerCallStagesLimit+3; i++ {
		c3.RecordStage(StageUpstreamExecute, StageStatusStarted)
	}
	snap3 := c3.CompleteAndSnapshot(200, nil, "")
	if !snap3.StagesTruncated {
		t.Fatalf("expected StagesTruncated=true when stage events exceed %d", DefaultPerCallStagesLimit)
	}
}

package media

import (
	"context"
	"errors"
	"image/color"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// fakeUpstreamRecoveryExecutor 是单测用可控只读原任务回查模拟器（零外部网络、零重提）。
type fakeUpstreamRecoveryExecutor struct {
	mu           sync.Mutex
	baseHashes   map[string]string
	pollFn       func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error)
	pollCalls    atomic.Int32
	lastQueries  []UpstreamRecoveryQuery
}

func newFakeUpstreamRecovery(baseURLByChannel map[string]string, fn func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error)) *fakeUpstreamRecoveryExecutor {
	hashes := make(map[string]string, len(baseURLByChannel))
	for ch, u := range baseURLByChannel {
		hashes[ch] = ComputeProviderBaseURLHash(u)
	}
	return &fakeUpstreamRecoveryExecutor{
		baseHashes: hashes,
		pollFn:     fn,
	}
}

func (f *fakeUpstreamRecoveryExecutor) PollAcceptedTask(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
	f.pollCalls.Add(1)
	f.mu.Lock()
	f.lastQueries = append(f.lastQueries, req)
	fn := f.pollFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return UpstreamRecoveryOutcome{Status: UpstreamPollStatusPending}, nil
}

func (f *fakeUpstreamRecoveryExecutor) CurrentProviderBaseURLHash(channelID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.baseHashes[channelID]
}

func (f *fakeUpstreamRecoveryExecutor) SetBaseURL(channelID, baseURL string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.baseHashes[channelID] = ComputeProviderBaseURLHash(baseURL)
}

// faultInjectingLedger 包装 ExecutionLedger 以确定性注入检查点写库短暂失败或监听结算完成。
type faultInjectingLedger struct {
	ExecutionLedger
	failResultSavedRemaining atomic.Int32
	failPendingRemaining     atomic.Int32
	failAcceptOnCall         atomic.Int32 // 若 >0，则在第 N 次 SaveAcceptanceCheckpoint 时返回写库错误
	acceptCalls              atomic.Int32
	onSettled                func(taskID string)
}

func (l *faultInjectingLedger) SaveAcceptanceCheckpoint(ctx context.Context, taskID string, meta RecoveryMetadata, updatedAt int64) error {
	callNum := l.acceptCalls.Add(1)
	if target := l.failAcceptOnCall.Load(); target > 0 && callNum == target {
		return errors.New("injected transient DB outage on SaveAcceptanceCheckpoint")
	}
	return l.ExecutionLedger.SaveAcceptanceCheckpoint(ctx, taskID, meta, updatedAt)
}

func (l *faultInjectingLedger) CompleteSettlementCAS(ctx context.Context, taskID string, updatedAt int64) (ExecutionRecord, bool, error) {
	rec, won, err := l.ExecutionLedger.CompleteSettlementCAS(ctx, taskID, updatedAt)
	if err == nil && won && l.onSettled != nil {
		l.onSettled(taskID)
	}
	return rec, won, err
}

func (l *faultInjectingLedger) TransitionToResultSavedConditional(
	ctx context.Context,
	taskID string,
	cond *ResolutionCondition,
	saved []SavedImageRef,
	upstreamID string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
	recoveredVia string,
) (ExecutionRecord, bool, error) {
	for {
		rem := l.failResultSavedRemaining.Load()
		if rem <= 0 {
			break
		}
		if l.failResultSavedRemaining.CompareAndSwap(rem, rem-1) {
			return ExecutionRecord{}, false, errors.New("injected transient DB outage on result_saved")
		}
	}
	return l.ExecutionLedger.TransitionToResultSavedConditional(ctx, taskID, cond, saved, upstreamID, outboundCount, elapsedMS, updatedAt, recoveredVia)
}

func (l *faultInjectingLedger) TransitionToPendingWithRecovery(
	ctx context.Context,
	taskID string,
	upstreamID string,
	reason string,
	outboundCount int,
	elapsedMS int64,
	updatedAt int64,
	meta *RecoveryMetadata,
	nextAtS int64,
) (ExecutionRecord, bool, error) {
	for {
		rem := l.failPendingRemaining.Load()
		if rem <= 0 {
			break
		}
		if l.failPendingRemaining.CompareAndSwap(rem, rem-1) {
			return ExecutionRecord{}, false, errors.New("injected transient DB outage on pending_verification")
		}
	}
	return l.ExecutionLedger.TransitionToPendingWithRecovery(ctx, taskID, upstreamID, reason, outboundCount, elapsedMS, updatedAt, meta, nextAtS)
}

// failingTaskCatalog 包装 Catalog 以模拟图库底层读故障。
type failingTaskCatalog struct {
	Catalog
	failErr error
}

func (c *failingTaskCatalog) ListByTaskID(taskID string) ([]MediaMetadata, error) {
	if c.failErr != nil {
		return nil, c.failErr
	}
	if tc, ok := c.Catalog.(TaskCatalog); ok {
		return tc.ListByTaskID(taskID)
	}
	return c.Catalog.All(), nil
}

func testVivifyAndIglyModelResolver() ModelResolver {
	base := defaultTestModelResolver()
	return func(modelID string) (ResolvedModel, bool) {
		switch modelID {
		case "vivify-flux":
			return ResolvedModel{
				ID:             "vivify-flux",
				ChannelID:      "vivify",
				LineID:         "vivify",
				OwnedBy:        "vivify",
				SupportsImage:  true,
				SupportsEdit:   false,
				ChannelEnabled: true,
				ProviderWired:  true,
			}, true
		case "igly-sd":
			return ResolvedModel{
				ID:             "igly-sd",
				ChannelID:      "igly",
				LineID:         "igly",
				OwnedBy:        "igly",
				SupportsImage:  true,
				SupportsEdit:   false,
				ChannelEnabled: true,
				ProviderWired:  true,
			}, true
		default:
			return base(modelID)
		}
	}
}

func testVivifyAccount(id string) map[string]any {
	return map[string]any{
		"id":            id,
		"source_type":   "vivify",
		"channel_id":    "vivify",
		"user_id":       "uid-" + id,
		"session_token": "sess-" + id,
		"status":        accounts.StatusNormal,
		"quota":         100,
	}
}

func newP6SQLHarness(t *testing.T, accs []map[string]any) *sqlServiceHarness {
	t.Helper()
	return newSQLServiceHarness(t, accs)
}

func newP6ServiceAndWorker(
	t *testing.T,
	h *sqlServiceHarness,
	ledger ExecutionLedger,
	exec ChannelExecutor,
	upstream UpstreamRecoveryExecutor,
	workerCfgOverride func(*ImageRecoveryWorkerConfig),
) (*ImageService, *ImageRecoveryWorker) {
	t.Helper()
	if ledger == nil {
		ledger = h.execStore
	}
	svc, err := NewImageService(ImageServiceConfig{
		ExecutionLedger:        ledger,
		ResolveModel:           testVivifyAndIglyModelResolver(),
		Executor:               exec,
		Pool:                   h.pool,
		ProxyResolver:          h.proxyRes,
		Cooldown:               h.cooldown,
		Circuit:                h.circuit,
		Gallery:                Gallery{Blobs: h.blobs, Catalog: h.catalog, Tags: h.tags},
		UsageRepo:              h.usageRepo,
		CallLogs:               h.logsRepo,
		Now:                    h.clock.Now,
		MaintenanceEpoch:       h.sqlStore.MaintenanceEpoch,
		RecoveryInitialBackoff: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}
	svc.resultSavedRetries = 0
	svc.resultSavedRetryDelay = time.Millisecond

	wCfg := ImageRecoveryWorkerConfig{
		ImageService:          svc,
		Ledger:                ledger,
		Upstream:              upstream,
		Pool:                  h.pool,
		ProxyResolver:         h.proxyRes,
		Cooldown:              h.cooldown,
		MaintenanceCheck:      h.sqlStore.IsMaintenance,
		MaintenanceEpoch:      h.sqlStore.MaintenanceEpoch,
		BatchLimit:            32,
		MaxConcurrency:        4,
		PerAccountConcurrency: 1,
		PollTimeout:           15 * time.Second,
		InitialBackoff:        5 * time.Second,
		MaxBackoff:            5 * time.Minute,
		MaxExternalAttempts:   12,
		MaxRecoveryWindow:     30 * time.Minute,
		MaxLocalAttempts:      4,
		TickInterval:          time.Hour, // 单测通过 RunOnceForTest 确定性推进，不依赖真实时钟 tick
		SweepInterval:         time.Hour,
		Now:                   h.clock.Now,
		RandFloat:             func() float64 { return 0 }, // 确定性 0 抖动
	}
	if workerCfgOverride != nil {
		workerCfgOverride(&wCfg)
	}
	worker, err := NewImageRecoveryWorker(wCfg)
	if err != nil {
		t.Fatalf("NewImageRecoveryWorker: %v", err)
	}
	return svc, worker
}

// TestOpsP6_T4_PreSubmitAndPostAcceptFaultMatrix 覆盖验收矩阵 T4 全路径故障与零重提/唯一结算不变量。
func TestOpsP6_T4_PreSubmitAndPostAcceptFaultMatrix(t *testing.T) {
	ctx := context.Background()
	png1 := makeValidPNG(t, 12, 12, color.RGBA{R: 30, G: 140, B: 220, A: 255})
	png2 := makeValidPNG(t, 16, 16, color.RGBA{R: 220, G: 90, B: 40, A: 255})

	t.Run("pre_submit_definite_reject_vs_before_checkpoint_disconnect", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-v1")})
		var submits atomic.Int32
		var mode atomic.Int32
		exec := ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			submits.Add(1)
			if mode.Load() == 0 {
				return ProviderOutput{}, &ProviderError{
					Stage:      StageConnect,
					StatusCode: http.StatusBadRequest,
					Code:       "invalid_prompt",
					Message:    "rejected before acceptance",
				}
			}
			return ProviderOutput{}, &ProviderError{
				Stage:               StageSubmit,
				StatusCode:          http.StatusBadGateway,
				UncertainAcceptance: true,
				Err:                 ErrUncertainUpstreamAcceptance,
			}
		})
		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, nil)
		svc, worker := newP6ServiceAndWorker(t, h, nil, exec, up, nil)

		// 1. 提交前明确拒绝 -> failed（0 恢复调度、0 用量）
		mode.Store(0)
		_, err := svc.Execute(ctx, ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-t4-a",
			IdempotencyKey: "idem-pre-reject",
			Operation:      OpGenerate,
			Model:          "vivify-flux",
			Prompt:         "definite pre-accept reject",
			N:              1,
		})
		if err == nil {
			t.Fatal("expected error for pre-accept reject")
		}
		if failed := h.execStore.ListByStatus(ExecStatusFailed); len(failed) != 1 || failed[0].RecoveryNextAtS != 0 {
			t.Fatalf("expected 1 failed record with nextAt=0, got %+v", failed)
		}

		// 2. 受理号落盘前断连 -> pending_verification(local_only, nextAt=0)，后台 0 外查，防重保持锁定
		mode.Store(1)
		_, err = svc.Execute(ctx, ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-t4-a",
			IdempotencyKey: "idem-before-ckpt",
			Operation:      OpGenerate,
			Model:          "vivify-flux",
			Prompt:         "disconnect before acceptance checkpoint",
			N:              1,
		})
		assertServiceErr(t, err, http.StatusBadGateway, ErrCodeVerificationPending)

		pending := svc.ListPendingVerifications()
		if len(pending) != 1 || pending[0].RecoveryNextAtS != 0 {
			t.Fatalf("expected 1 unscheduled pending task, got %+v", pending)
		}
		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatalf("RunOnceForTest: %v", err)
		}
		if up.pollCalls.Load() != 0 {
			t.Fatalf("expected 0 upstream polls without acceptance checkpoint, got %d", up.pollCalls.Load())
		}
		// 幂等重放仍被 409 拦截，绝不重提
		_, err = svc.Execute(ctx, ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-t4-a",
			IdempotencyKey: "idem-before-ckpt",
			Operation:      OpGenerate,
			Model:          "vivify-flux",
			Prompt:         "disconnect before acceptance checkpoint",
			N:              1,
		})
		assertServiceErr(t, err, http.StatusConflict, ErrCodeVerificationPending)
		if submits.Load() != 2 {
			t.Fatalf("expected total submits=2 (0 extra on replay), got %d", submits.Load())
		}
	})

	t.Run("after_acceptance_checkpoint_disconnect_auto_recovers_and_settles_once", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-v2")})
		var submits atomic.Int32
		exec := ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			submits.Add(1)
			if req.OnAccepted == nil {
				t.Fatal("expected OnAccepted callback to be injected")
			}
			if err := req.OnAccepted(ctx, AcceptanceReport{
				ChannelID:       "vivify",
				LineID:          "vivify",
				Mode:            RecoveryModeVivifyTask,
				ExpectedCount:   1,
				TaskIDs:         []string{"viv-task-101"},
				Complete:        true,
				ProviderBaseURL: "https://vivify.local/",
			}); err != nil {
				t.Fatalf("OnAccepted failed: %v", err)
			}
			// 验证提交中（submitting）写入检查点后 recovery_next_at_s 仍为 0，且 version 已递增。
			midRec, ok := h.execStore.Get(req.TaskID)
			if !ok || midRec.Status != ExecStatusSubmitting || midRec.RecoveryNextAtS != 0 || midRec.Version < 2 {
				t.Fatalf("unexpected mid-submitting checkpoint state: ok=%v rec=%+v", ok, midRec)
			}
			return ProviderOutput{}, &ProviderError{
				Stage:               StagePoll,
				StatusCode:          http.StatusGatewayTimeout,
				Accepted:            true,
				UncertainAcceptance: true,
				UpstreamID:          "viv-task-101",
				Err:                 context.DeadlineExceeded,
			}
		})
		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			if req.Mode != RecoveryModeVivifyTask || len(req.TaskIDs) != 1 || req.TaskIDs[0] != "viv-task-101" {
				t.Fatalf("unexpected recovery query: %+v", req)
			}
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}},
				UpstreamID: "viv-task-101",
			}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, nil, exec, up, nil)

		req := ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-t4-b",
			IdempotencyKey: "idem-viv-poll-ok",
			Operation:      OpGenerate,
			Model:          "vivify-flux",
			Prompt:         "disconnect after vivify acceptance",
			N:              1,
			ResponseFormat: "b64_json",
		}
		_, err := svc.Execute(ctx, req)
		assertServiceErr(t, err, http.StatusGatewayTimeout, ErrCodeVerificationPending)

		pending := svc.ListPendingVerifications()
		if len(pending) != 1 {
			t.Fatalf("expected 1 pending task, got %d", len(pending))
		}
		taskID := pending[0].TaskID
		if pending[0].RecoveryNextAtS <= 0 || pending[0].Recovery == nil || !pending[0].Recovery.CanAutoPollUpstream() {
			t.Fatalf("expected active pollable recovery checkpoint, got %+v", pending[0])
		}

		// 运行一轮后台恢复：拉回原结果、入库、唯一结算，0 次额外提交！
		n, runErr := worker.RunOnceForTest(ctx)
		if runErr != nil || n != 1 {
			t.Fatalf("RunOnceForTest = (%d, %v), want (1, nil)", n, runErr)
		}
		if submits.Load() != 1 || up.pollCalls.Load() != 1 {
			t.Fatalf("submits=%d polls=%d, want 1/1", submits.Load(), up.pollCalls.Load())
		}

		finalRec, ok := svc.GetExecution(taskID)
		if !ok || finalRec.Status != ExecStatusSucceeded || !finalRec.UsageRecorded || finalRec.RecoveryNextAtS != 0 {
			t.Fatalf("unexpected recovered final record: ok=%v rec=%+v", ok, finalRec)
		}
		if finalRec.Recovery == nil || finalRec.Recovery.RecoveredVia != RecoverySourceUpstreamPoll {
			t.Fatalf("expected recovered_via=%q, got %+v", RecoverySourceUpstreamPoll, finalRec.Recovery)
		}
		if got := h.usageCount(t); got != 1 {
			t.Fatalf("usage count = %d, want 1", got)
		}
		// 验证用量明细携带 recovered_via=upstream_poll 且不混用 recovered_on_startup。
		usageItems, err := h.usageRepo.Query(ctx, storage.UsageQuery{Channel: "vivify", Limit: 10})
		if err != nil || len(usageItems) != 1 {
			t.Fatalf("usage query failed: len=%d err=%v", len(usageItems), err)
		}
		extra, _ := usageItems[0]["extra"].(map[string]any)
		if extra["recovered_via"] != RecoverySourceUpstreamPoll {
			t.Fatalf("expected usage extra.recovered_via=%q, got %#v", RecoverySourceUpstreamPoll, extra)
		}
		if _, hasStartup := extra["recovered_on_startup"]; hasStartup {
			t.Fatalf("upstream_poll must not set recovered_on_startup: %#v", extra)
		}

		// 客户端后续同幂等键重放命中已恢复结果，0 额外提交、0 额外计量。
		replayRes, replayErr := svc.Execute(ctx, req)
		if replayErr != nil || !replayRes.Replayed || len(replayRes.Data) != 1 {
			t.Fatalf("expected replayed success, res=%+v err=%v", replayRes, replayErr)
		}
		if submits.Load() != 1 || h.usageCount(t) != 1 {
			t.Fatalf("replay mutated submits=%d or usage=%d", submits.Load(), h.usageCount(t))
		}
	})

	t.Run("post_execute_count_mismatch_corrupt_image_and_gallery_fail_stay_pending", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-v3")})
		var submits atomic.Int32
		var scenario atomic.Int32
		exec := ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			submits.Add(1)
			switch scenario.Load() {
			case 0:
				// 请求 n=2 但返回 3 张（超额绝不截断！）
				return ProviderOutput{
					Images:     []ProviderImageOutput{{Bytes: png1}, {Bytes: png2}, {Bytes: png1}},
					UpstreamID: "up-overcount",
				}, nil
			case 1:
				// 请求 n=1 但返回损坏字节
				return ProviderOutput{
					Images:     []ProviderImageOutput{{Bytes: []byte("\x89PNG\r\n\x1a\nbroken")}},
					UpstreamID: "up-corrupt",
				}, nil
			default:
				// 有效图片，但下方注入图库写失败
				return ProviderOutput{
					Images:     []ProviderImageOutput{{Bytes: png1}},
					UpstreamID: "up-gallery-fail",
				}, nil
			}
		})
		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, nil)
		svc, _ := newP6ServiceAndWorker(t, h, nil, exec, up, nil)

		// 1) 张数超额：返回 502，状态必须为 pending_verification（绝不标 failed 释放防重！）
		scenario.Store(0)
		req1 := ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-t4-c",
			IdempotencyKey: "idem-overcount",
			Operation:      OpGenerate,
			Model:          "vivify-flux",
			Prompt:         "count mismatch",
			N:              2,
		}
		_, err := svc.Execute(ctx, req1)
		assertServiceErr(t, err, http.StatusBadGateway, ErrCodeUpstreamError)
		if failed := h.execStore.ListByStatus(ExecStatusFailed); len(failed) != 0 {
			t.Fatalf("post-execute count mismatch must NOT transition to failed: %+v", failed)
		}
		// 再次重放同幂等键被 409 verification_pending 拦截，0 重提！
		_, err = svc.Execute(ctx, req1)
		assertServiceErr(t, err, http.StatusConflict, ErrCodeVerificationPending)
		if submits.Load() != 1 {
			t.Fatalf("expected 1 submit total, got %d", submits.Load())
		}

		// 2) 验图失败：同样必须为 pending_verification
		scenario.Store(1)
		req2 := ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-t4-c",
			IdempotencyKey: "idem-corrupt",
			Operation:      OpGenerate,
			Model:          "vivify-flux",
			Prompt:         "corrupt output",
			N:              1,
		}
		_, err = svc.Execute(ctx, req2)
		assertServiceErr(t, err, http.StatusBadGateway, ErrCodeUpstreamError)
		if failed := h.execStore.ListByStatus(ExecStatusFailed); len(failed) != 0 {
			t.Fatalf("corrupt output after Execute return must NOT transition to failed: %+v", failed)
		}
		_, err = svc.Execute(ctx, req2)
		assertServiceErr(t, err, http.StatusConflict, ErrCodeVerificationPending)

		// 3) 图库写入失败：同样必须为 pending_verification
		scenario.Store(2)
		badGallerySvc, err := NewImageService(ImageServiceConfig{
			ExecutionLedger: h.execStore,
			ResolveModel:    testVivifyAndIglyModelResolver(),
			Executor:        exec,
			Pool:            h.pool,
			ProxyResolver:   h.proxyRes,
			Cooldown:        h.cooldown,
			Circuit:         h.circuit,
			Gallery:         Gallery{Blobs: p6FailingBlobStore{BlobStore: h.blobs, err: errors.New("disk full")}, Catalog: h.catalog},
			UsageRepo:       h.usageRepo,
			CallLogs:        h.logsRepo,
			Now:             h.clock.Now,
		})
		if err != nil {
			t.Fatalf("NewImageService badGallery: %v", err)
		}
		req3 := ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-t4-c",
			IdempotencyKey: "idem-gallery-fail",
			Operation:      OpGenerate,
			Model:          "vivify-flux",
			Prompt:         "gallery fail",
			N:              1,
		}
		if _, err := badGallerySvc.Execute(ctx, req3); err == nil {
			t.Fatal("expected gallery save error")
		}
		if failed := h.execStore.ListByStatus(ExecStatusFailed); len(failed) != 0 {
			t.Fatalf("gallery save failure after Execute return must NOT transition to failed: %+v", failed)
		}
		if pending := svc.ListPendingVerifications(); len(pending) != 3 {
			t.Fatalf("expected 3 pending_verification records, got %d", len(pending))
		}
		if h.usageCount(t) != 0 {
			t.Fatalf("expected 0 usage across failed/pending outputs, got %d", h.usageCount(t))
		}
	})

	t.Run("crash_after_acceptance_checkpoint_recovers_after_restart", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-v4")})
		accSnap, _ := h.pool.GetAccount("acc-v4")
		nowS := h.clock.Now().Unix()

		// 模拟进程在 SaveSubmitting + SaveAcceptanceCheckpoint 后崩溃（仍为 submitting，recovery_next_at_s=0）。
		taskID := "imgtask_crash_after_ckpt"
		if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID:         taskID,
			CallerKind:     CallerAPIKey,
			CallerID:       "key-crash-ckpt",
			IdempotencyKey: "idem-crash-ckpt",
			Fingerprint:    "fp-crash-ckpt",
			Operation:      OpGenerate,
			ChannelID:      "vivify",
			LineID:         "vivify",
			Model:          "vivify-flux",
			AccountID:      "acc-v4",
			RequestedCount: 1,
			OutboundCount:  1,
			CreatedAt:      nowS,
			UpdatedAt:      nowS,
		}); err != nil {
			t.Fatalf("SaveSubmitting: %v", err)
		}
		if err := h.execStore.SaveAcceptanceCheckpoint(ctx, taskID, RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			Source:              RecoverySourceCheckpoint,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-v4", accountSubjectView(accSnap)),
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-crash-1"},
			Complete:            true,
			MaxExternalAttempts: 6,
			MaxLocalAttempts:    4,
		}, nowS); err != nil {
			t.Fatalf("SaveAcceptanceCheckpoint: %v", err)
		}

		// 重启：RecoverOnStartup 将 submitting 转为 pending_verification 并自动激活 recovery_next_at_s。
		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}},
				UpstreamID: "viv-crash-1",
			}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			t.Fatal("restart recovery must NEVER re-submit to upstream")
			return ProviderOutput{}, nil
		}), up, nil)

		summary, err := svc.RecoverOnStartup(ctx)
		if err != nil || summary.TransitionedToPending != 1 {
			t.Fatalf("RecoverOnStartup = (%+v, %v), want TransitionedToPending=1", summary, err)
		}
		rec, ok := svc.GetExecution(taskID)
		if !ok || rec.Status != ExecStatusPendingVerification || rec.RecoveryNextAtS <= 0 || rec.Recovery == nil || !rec.Recovery.CanAutoPollUpstream() {
			t.Fatalf("expected active pollable pending record after startup, got ok=%v rec=%+v", ok, rec)
		}

		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatalf("RunOnceForTest: %v", err)
		}
		finalRec, _ := svc.GetExecution(taskID)
		if finalRec.Status != ExecStatusSucceeded || !finalRec.UsageRecorded || h.usageCount(t) != 1 || up.pollCalls.Load() != 1 {
			t.Fatalf("expected succeeded after restart poll recovery: rec=%+v usage=%d polls=%d", finalRec, h.usageCount(t), up.pollCalls.Load())
		}
	})

	t.Run("local_gallery_complete_and_result_saved_zero_upstream_poll", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-v5")})
		accSnap, _ := h.pool.GetAccount("acc-v5")
		now := h.clock.Now()
		nowS := now.Unix()

		// 任务 1：pending_verification 且带有可回查凭据，但图库里已有完整归属一致图片 -> 本地优先 0 外查！
		taskGallery := "imgtask_local_first_gallery"
		if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID:         taskGallery,
			CallerKind:     CallerAPIKey,
			CallerID:       "key-local-1",
			Operation:      OpGenerate,
			ChannelID:      "vivify",
			LineID:         "vivify",
			Model:          "vivify-flux",
			AccountID:      "acc-v5",
			RequestedCount: 1,
			OutboundCount:  1,
			CreatedAt:      nowS,
			UpdatedAt:      nowS,
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := h.execStore.TransitionToPendingWithRecovery(ctx, taskGallery, "viv-local-1", "interrupted", 1, 50, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-v5", accountSubjectView(accSnap)),
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-local-1"},
			Complete:            true,
			MaxExternalAttempts: 5,
			DeadlineAtS:         nowS + 1800,
		}, nowS); err != nil {
			t.Fatal(err)
		}
		valid1, err := ValidateImageBytes(png1, DefaultMaxOutputSingleImageBytes, DefaultMaxImageDimension, DefaultMaxImagePixels)
		if err != nil {
			t.Fatal(err)
		}
		rel1 := "2026/12/28/" + taskGallery + "-0.png"
		if err := h.blobs.Save(rel1, png1); err != nil {
			t.Fatal(err)
		}
		if err := h.catalog.Upsert(buildGalleryMediaMetadata(rel1, valid1, CallerAPIKey, "key-local-1", "vivify", "vivify", "vivify-flux", OpGenerate, taskGallery, taskGallery, "viv-local-1", 0, "", now)); err != nil {
			t.Fatal(err)
		}

		// 任务 2：result_saved -> 仅补唯一结算，0 外查！
		taskSaved := "imgtask_local_result_saved"
		if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID:         taskSaved,
			CallerKind:     CallerAPIKey,
			CallerID:       "key-local-1",
			Operation:      OpGenerate,
			ChannelID:      "vivify",
			LineID:         "vivify",
			Model:          "vivify-flux",
			AccountID:      "acc-v5",
			RequestedCount: 1,
			OutboundCount:  1,
			CreatedAt:      nowS,
			UpdatedAt:      nowS,
		}); err != nil {
			t.Fatal(err)
		}
		rel2 := "2026/12/28/" + taskSaved + "-0.png"
		if err := h.blobs.Save(rel2, png2); err != nil {
			t.Fatal(err)
		}
		valid2, _ := ValidateImageBytes(png2, DefaultMaxOutputSingleImageBytes, DefaultMaxImageDimension, DefaultMaxImagePixels)
		if err := h.catalog.Upsert(buildGalleryMediaMetadata(rel2, valid2, CallerAPIKey, "key-local-1", "vivify", "vivify", "vivify-flux", OpGenerate, taskSaved, taskSaved, "viv-saved-2", 0, "", now)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := h.execStore.TransitionToResultSaved(ctx, taskSaved, []SavedImageRef{{
			Rel:      rel2,
			MIMEType: valid2.MIMEType,
			Size:     int64(len(png2)),
			Width:    valid2.Width,
			Height:   valid2.Height,
			SHA256:   valid2.SHA256,
		}}, "viv-saved-2", 1, 80, nowS); err != nil {
			t.Fatal(err)
		}

		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			t.Fatalf("local-first and result_saved must NEVER poll upstream: %+v", req)
			return UpstreamRecoveryOutcome{}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, nil
		}), up, nil)

		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatalf("RunOnceForTest: %v", err)
		}
		rec1, _ := svc.GetExecution(taskGallery)
		rec2, _ := svc.GetExecution(taskSaved)
		if rec1.Status != ExecStatusSucceeded || !rec1.UsageRecorded {
			t.Fatalf("expected gallery-local task succeeded, got %+v", rec1)
		}
		if rec2.Status != ExecStatusSucceeded || !rec2.UsageRecorded {
			t.Fatalf("expected result_saved task succeeded, got %+v", rec2)
		}
		if up.pollCalls.Load() != 0 || h.usageCount(t) != 2 {
			t.Fatalf("polls=%d usage=%d, want 0/2", up.pollCalls.Load(), h.usageCount(t))
		}
	})

	t.Run("last_round_checkpoint_transient_failure_auto_settles_without_restart_or_replay", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-v6")})
		accSnap, _ := h.pool.GetAccount("acc-v6")
		nowS := h.clock.Now().Unix()

		faultLedger := &faultInjectingLedger{ExecutionLedger: h.execStore}
		taskID := "imgtask_last_round_ckpt_fail"
		if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID:         taskID,
			CallerKind:     CallerAPIKey,
			CallerID:       "key-last-round",
			IdempotencyKey: "idem-last-round",
			Fingerprint:    "fp-last-round",
			Operation:      OpGenerate,
			ChannelID:      "vivify",
			LineID:         "vivify",
			Model:          "vivify-flux",
			AccountID:      "acc-v6",
			RequestedCount: 1,
			OutboundCount:  1,
			CreatedAt:      nowS,
			UpdatedAt:      nowS,
		}); err != nil {
			t.Fatal(err)
		}
		// 已用完前 2 轮，仅剩最后 1 轮外查预算（ExternalAttempts=2, MaxExternalAttempts=3）。
		if _, _, err := h.execStore.TransitionToPendingWithRecovery(ctx, taskID, "viv-last-1", "poll timeout", 1, 100, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-v6", accountSubjectView(accSnap)),
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-last-1"},
			Complete:            true,
			ExternalAttempts:    2,
			MaxExternalAttempts: 3,
			MaxLocalAttempts:    4,
			DeadlineAtS:         nowS + 1800,
		}, nowS); err != nil {
			t.Fatal(err)
		}

		// 注入：末轮外查拿回真图并写完图库后，TransitionToResultSavedConditional 短暂失败 1 次！
		faultLedger.failResultSavedRemaining.Store(1)

		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}},
				UpstreamID: "viv-last-1",
			}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, faultLedger, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			t.Fatal("must not re-submit")
			return ProviderOutput{}, nil
		}), up, func(cfg *ImageRecoveryWorkerConfig) {
			cfg.MaxExternalAttempts = 3
		})

		// 第 1 波：末轮外查拉图写图库成功，但检查点写 DB 失败！
		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatalf("wave 1 RunOnceForTest: %v", err)
		}
		midRec, ok := svc.GetExecution(taskID)
		if !ok || midRec.Status != ExecStatusPendingVerification {
			t.Fatalf("expected task still pending_verification after transient checkpoint failure, got %+v", midRec)
		}
		// 关键不变量：末轮领取时 LocalRepairNeeded=true 且 recovery_next_at_s > 0（严禁提前清零！），且图库图片完好保留！
		if midRec.Recovery == nil || !midRec.Recovery.LocalRepairNeeded || midRec.Recovery.ExternalAttempts != 3 || midRec.RecoveryNextAtS <= 0 {
			t.Fatalf("last-round claim must keep LocalRepairNeeded=true & recovery_next_at_s>0: %+v", midRec)
		}
		if items := h.catalog.All(); len(items) != 1 || items[0].TaskID != taskID {
			t.Fatalf("saved gallery image must NOT be deleted on checkpoint failure: %+v", items)
		}
		if h.usageCount(t) != 0 {
			t.Fatalf("usage before repair = %d, want 0", h.usageCount(t))
		}

		// 第 2 波：DB 故障已恢复（无重启、无客户端重放）-> 自动本地修复并唯一结算，且 0 次额外上游查询！
		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatalf("wave 2 RunOnceForTest: %v", err)
		}
		finalRec, ok := svc.GetExecution(taskID)
		if !ok || finalRec.Status != ExecStatusSucceeded || !finalRec.UsageRecorded || finalRec.RecoveryNextAtS != 0 {
			t.Fatalf("expected auto-settled succeeded after transient DB recovery, got ok=%v rec=%+v", ok, finalRec)
		}
		if up.pollCalls.Load() != 1 || h.usageCount(t) != 1 {
			t.Fatalf("polls=%d usage=%d, want 1/1 (zero extra poll on local repair!)", up.pollCalls.Load(), h.usageCount(t))
		}
	})

	t.Run("last_round_queue_full_fallback_via_lease_and_bounded_local_repair_exhaustion", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-v6b")})
		accSnap, _ := h.pool.GetAccount("acc-v6b")
		nowS := h.clock.Now().Unix()

		faultLedger := &faultInjectingLedger{ExecutionLedger: h.execStore}
		taskID := "imgtask_last_round_qfull"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskID, CallerKind: CallerAPIKey, CallerID: "key-qfull", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-v6b",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskID, "viv-qfull", "timeout", 1, 50, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-v6b", accountSubjectView(accSnap)),
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-qfull"},
			Complete:            true,
			ExternalAttempts:    1,
			MaxExternalAttempts: 2,
			MaxLocalAttempts:    2,
			DeadlineAtS:         nowS + 1800,
		}, nowS)

		faultLedger.failResultSavedRemaining.Store(1)
		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}},
				UpstreamID: "viv-qfull",
			}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, faultLedger, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, func(cfg *ImageRecoveryWorkerConfig) {
			cfg.MaxExternalAttempts = 2
			cfg.MaxLocalAttempts = 2
			cfg.LocalQueueCapacity = 1
		})
		// 先占满容量为 1 的本地修复队列（设为远期执行），强制本次 NotifyLocalRepair 溢出丢弃！
		worker.localQMu.Lock()
		worker.localPending["imgtask_queue_occupier"] = localRepairEntry{taskID: "imgtask_queue_occupier", nextAtS: nowS + 99999}
		worker.localQMu.Unlock()

		// 第 1 波：末轮外查写图库成功，检查点写库失败，且队列满导致唤醒信号被丢弃。
		_, _ = worker.RunOnceForTest(ctx)
		midRec, _ := svc.GetExecution(taskID)
		if midRec.Status != ExecStatusPendingVerification || !midRec.Recovery.LocalRepairNeeded || midRec.RecoveryNextAtS <= nowS {
			t.Fatalf("expected leaseUntilS > nowS & LocalRepairNeeded=true when queue dropped signal: %+v", midRec)
		}

		// 推进时钟跨过租约到期时间 -> 兜底 ClaimDueRecoveryTasks 自动接管并在本地优先阶段结算（0 额外外查）！
		h.clock.Advance(time.Duration(midRec.RecoveryNextAtS-nowS+1) * time.Second)
		_, _ = worker.RunOnceForTest(ctx)
		finalRec, _ := svc.GetExecution(taskID)
		if finalRec.Status != ExecStatusSucceeded || !finalRec.UsageRecorded || up.pollCalls.Load() != 1 || h.usageCount(t) != 1 {
			t.Fatalf("lease fallback failed: rec=%+v polls=%d usage=%d", finalRec, up.pollCalls.Load(), h.usageCount(t))
		}

		// 额外验证：持续本地读故障在 MaxLocalAttempts=2 次后有界停止，不无限重跑也不重开外查！
		taskErr := "imgtask_local_repair_bounded"
		now2 := h.clock.Now().Unix()
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskErr, CallerKind: CallerAPIKey, CallerID: "key-loc-bound", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-v6b",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: now2, UpdatedAt: now2,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskErr, "viv-loc-bound", "timeout", 1, 50, now2, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeLocalOnly,
			Capability:          RecoveryCapabilityNone,
			ExternalDisabled:    true,
			LocalRepairNeeded:   true,
			MaxLocalAttempts:    2,
		}, now2)
		failCatSvc, _ := NewImageService(ImageServiceConfig{
			ExecutionLedger: h.execStore,
			ResolveModel:    testVivifyAndIglyModelResolver(),
			Executor:        ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }),
			Pool:            h.pool,
			Gallery:         Gallery{Blobs: h.blobs, Catalog: &failingTaskCatalog{Catalog: h.catalog, failErr: errors.New("persistent catalog outage")}},
			Now:             h.clock.Now,
		})
		failWorker, err := NewImageRecoveryWorker(ImageRecoveryWorkerConfig{
			ImageService:     failCatSvc,
			Ledger:           h.execStore,
			Upstream:         up,
			Pool:             h.pool,
			MaxLocalAttempts: 2,
			InitialBackoff:   5 * time.Second,
			Now:              h.clock.Now,
			RandFloat:        func() float64 { return 0 },
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = failWorker.RunOnceForTest(ctx) // local attempt 1 -> nextAt = now2 + 5
		h.clock.Advance(6 * time.Second)
		_, _ = failWorker.RunOnceForTest(ctx) // local attempt 2 == MaxLocalAttempts -> stop!
		boundRec, _ := failCatSvc.GetExecution(taskErr)
		if boundRec.Status != ExecStatusPendingVerification || boundRec.RecoveryNextAtS != 0 || boundRec.Recovery.ReasonCode != "local_repair_exhausted" || failWorker.Metrics().LocalRepairErrorsTotal < 2 {
			t.Fatalf("expected bounded local repair exhaustion: rec=%+v metrics=%+v", boundRec, failWorker.Metrics())
		}
	})

	t.Run("inflight_live_execute_never_preempted_and_igly_partial_vs_complete_checkpoints", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{
			{
				"id": "acc-igly-1", "source_type": "igly", "channel_id": "igly",
				"user_id": "uid-igly-1", "cookie": "ck-igly-1", "status": accounts.StatusNormal, "quota": 100,
			},
		})
		inExec := make(chan string, 1)
		releaseExec := make(chan struct{})
		var execPhase atomic.Int32
		exec := ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			switch execPhase.Load() {
			case 0:
				// 模拟慢速在途执行：释放前 worker 巡检绝不可抢占该 submitting 任务！
				inExec <- req.TaskID
				<-releaseExec
				return ProviderOutput{Images: []ProviderImageOutput{{Bytes: png1}}, UpstreamID: "igly-live-ok"}, nil
			case 1:
				// 仅受理 1/2（部分 jobId）且 Complete=false -> 绝不自动外查也不补张！
				_ = req.OnAccepted(ctx, AcceptanceReport{
					ChannelID:       "igly",
					LineID:          "igly",
					Mode:            RecoveryModeIglyQueued,
					ExpectedCount:   2,
					TaskIDs:         []string{"job-1"},
					Complete:        false,
					ProviderBaseURL: "https://igly.local",
				})
				return ProviderOutput{}, &ProviderError{Stage: StageSubmit, Accepted: true, UncertainAcceptance: true, Err: ErrUncertainUpstreamAcceptance}
			default:
				// 重复 jobId 即使错误宣称 Complete=true，服务端必须强制降级 Complete=false 禁止外查！
				_ = req.OnAccepted(ctx, AcceptanceReport{
					ChannelID:       "igly",
					LineID:          "igly",
					Mode:            RecoveryModeIglyQueued,
					ExpectedCount:   2,
					TaskIDs:         []string{"job-dup", "job-dup"},
					Complete:        true,
					ProviderBaseURL: "https://igly.local",
				})
				return ProviderOutput{}, &ProviderError{Stage: StagePoll, Accepted: true, UncertainAcceptance: true, Err: ErrUncertainUpstreamAcceptance}
			}
		})
		up := newFakeUpstreamRecovery(map[string]string{"igly": "https://igly.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			t.Fatalf("incomplete/duplicate igly checkpoints must NEVER trigger upstream poll: %+v", req)
			return UpstreamRecoveryOutcome{}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, nil, exec, up, func(cfg *ImageRecoveryWorkerConfig) {
			cfg.StaleSubmittingAge = time.Second
		})

		// 1) 在途活跃请求不被后台巡检抢占
		execDone := make(chan error, 1)
		go func() {
			_, err := svc.Execute(ctx, ExecuteRequest{
				CallerKind: CallerAPIKey, CallerID: "key-igly", IdempotencyKey: "idem-igly-live",
				Operation: OpGenerate, Model: "igly-sd", Prompt: "in flight live", N: 1,
			})
			execDone <- err
		}()
		liveTaskID := <-inExec
		if !svc.IsTaskInFlight(liveTaskID) {
			t.Fatal("expected live task marked in-flight")
		}
		h.clock.Advance(5 * time.Minute) // 即使时钟远超 StaleSubmittingAge，活跃请求也绝不被抢占！
		_, _ = worker.RunOnceForTest(ctx)
		liveMid, _ := svc.GetExecution(liveTaskID)
		if liveMid.Status != ExecStatusSubmitting {
			t.Fatalf("in-flight submitting task was preempted! status=%s", liveMid.Status)
		}
		close(releaseExec)
		if err := <-execDone; err != nil {
			t.Fatalf("live Execute failed: %v", err)
		}
		if svc.IsTaskInFlight(liveTaskID) {
			t.Fatal("in-flight flag leaked after Execute returned")
		}

		// 2) igly 部分受理（1/2）与重复 jobId 均保持 pending_verification 且 recovery_next_at_s=0，0 外查！
		execPhase.Store(1)
		_, _ = svc.Execute(ctx, ExecuteRequest{
			CallerKind: CallerAPIKey, CallerID: "key-igly", IdempotencyKey: "idem-igly-partial",
			Operation: OpGenerate, Model: "igly-sd", Prompt: "partial job ids", N: 2,
		})
		execPhase.Store(2)
		_, _ = svc.Execute(ctx, ExecuteRequest{
			CallerKind: CallerAPIKey, CallerID: "key-igly", IdempotencyKey: "idem-igly-dup",
			Operation: OpGenerate, Model: "igly-sd", Prompt: "dup job ids", N: 2,
		})
		_, _ = worker.RunOnceForTest(ctx)
		pending := svc.ListPendingVerifications()
		if len(pending) != 2 {
			t.Fatalf("expected 2 igly pending tasks, got %d", len(pending))
		}
		for _, p := range pending {
			if p.RecoveryNextAtS != 0 || (p.Recovery != nil && p.Recovery.CanAutoPollUpstream()) {
				t.Fatalf("partial/dup igly task must not be auto-pollable: %+v", p)
			}
		}
		if up.pollCalls.Load() != 0 {
			t.Fatalf("expected 0 polls for incomplete/dup igly checkpoints, got %d", up.pollCalls.Load())
		}
	})

	t.Run("gallery_inspection_rejects_partial_owner_channel_duplicate_sha256_and_read_error", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-v7")})
		now := h.clock.Now()
		valid1, _ := ValidateImageBytes(png1, DefaultMaxOutputSingleImageBytes, DefaultMaxImageDimension, DefaultMaxImagePixels)
		valid2, _ := ValidateImageBytes(png2, DefaultMaxOutputSingleImageBytes, DefaultMaxImageDimension, DefaultMaxImagePixels)
		svc, _ := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, nil
		}), nil, nil)

		baseRec := ExecutionRecord{
			TaskID:         "imgtask_inspect_1",
			CallerKind:     CallerAPIKey,
			CallerID:       "key-owner-A",
			ChannelID:      "vivify",
			RequestedCount: 2,
		}

		// 1. 仅保存 1/2（部分存图）-> galleryInspectPartial，绝不当空或完整
		rel0 := "2026/12/28/insp1-0.png"
		_ = h.blobs.Save(rel0, png1)
		_ = h.catalog.Upsert(buildGalleryMediaMetadata(rel0, valid1, CallerAPIKey, "key-owner-A", "vivify", "vivify", "vivify-flux", OpGenerate, "tr", baseRec.TaskID, "up", 0, "", now))
		insp, err := svc.inspectTaskGallery(ctx, baseRec)
		if err != nil || insp.State != galleryInspectPartial {
			t.Fatalf("expected galleryInspectPartial, got state=%v err=%v", insp.State, err)
		}

		// 2. 重复序号冲突（两张 image_index=0）-> galleryInspectConflict
		rel0Dup := "2026/12/28/insp1-0-dup.png"
		_ = h.blobs.Save(rel0Dup, png2)
		_ = h.catalog.Upsert(buildGalleryMediaMetadata(rel0Dup, valid2, CallerAPIKey, "key-owner-A", "vivify", "vivify", "vivify-flux", OpGenerate, "tr", baseRec.TaskID, "up", 0, "", now))
		insp, err = svc.inspectTaskGallery(ctx, baseRec)
		if err != nil || insp.State != galleryInspectConflict {
			t.Fatalf("expected galleryInspectConflict for duplicate index, got state=%v err=%v", insp.State, err)
		}

		// 3. 调用方归属不匹配（不同 api_key_id）-> galleryInspectConflict
		recWrongOwner := baseRec
		recWrongOwner.TaskID = "imgtask_inspect_owner"
		recWrongOwner.RequestedCount = 1
		relOwner := "2026/12/28/insp-owner-0.png"
		_ = h.blobs.Save(relOwner, png1)
		_ = h.catalog.Upsert(buildGalleryMediaMetadata(relOwner, valid1, CallerAPIKey, "key-owner-B", "vivify", "vivify", "vivify-flux", OpGenerate, "tr", recWrongOwner.TaskID, "up", 0, "", now))
		insp, err = svc.inspectTaskGallery(ctx, recWrongOwner)
		if err != nil || insp.State != galleryInspectConflict || insp.ReasonCode != "gallery_owner_mismatch" {
			t.Fatalf("expected owner mismatch conflict, got %+v err=%v", insp, err)
		}

		// 4. 管理员诊断任务若关联到某 API Key 归属图 -> galleryInspectConflict
		recAdmin := ExecutionRecord{TaskID: recWrongOwner.TaskID, CallerKind: CallerAdminDiagnostic, CallerID: "admin", ChannelID: "vivify", RequestedCount: 1}
		insp, err = svc.inspectTaskGallery(ctx, recAdmin)
		if err != nil || insp.State != galleryInspectConflict || insp.ReasonCode != "gallery_owner_mismatch" {
			t.Fatalf("expected admin diagnostic owner mismatch conflict, got %+v err=%v", insp, err)
		}

		// 5. 渠道不匹配 -> galleryInspectConflict
		recWrongCh := recWrongOwner
		recWrongCh.CallerID = "key-owner-B"
		recWrongCh.ChannelID = "igly"
		insp, err = svc.inspectTaskGallery(ctx, recWrongCh)
		if err != nil || insp.State != galleryInspectConflict || insp.ReasonCode != "gallery_channel_mismatch" {
			t.Fatalf("expected channel mismatch conflict, got %+v err=%v", insp, err)
		}

		// 6. SHA-256 篡改 -> galleryInspectConflict
		recSHA := ExecutionRecord{TaskID: "imgtask_inspect_sha", CallerKind: CallerAPIKey, CallerID: "key-sha", ChannelID: "vivify", RequestedCount: 1}
		relSHA := "2026/12/28/insp-sha-0.png"
		_ = h.blobs.Save(relSHA, png2) // 写入 png2 但 catalog 记录 png1 的 sha256
		_ = h.catalog.Upsert(buildGalleryMediaMetadata(relSHA, valid1, CallerAPIKey, "key-sha", "vivify", "vivify", "vivify-flux", OpGenerate, "tr", recSHA.TaskID, "up", 0, "", now))
		insp, err = svc.inspectTaskGallery(ctx, recSHA)
		if err != nil || insp.State != galleryInspectConflict || insp.ReasonCode != "gallery_sha256_mismatch" {
			t.Fatalf("expected sha256 mismatch conflict, got %+v err=%v", insp, err)
		}

		// 7. 底层图库目录读错 -> 显式返回 err，绝不当作无图
		errSvc, _ := NewImageService(ImageServiceConfig{
			ExecutionLedger: h.execStore,
			ResolveModel:    testVivifyAndIglyModelResolver(),
			Executor:        ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }),
			Pool:            h.pool,
			Gallery:         Gallery{Blobs: h.blobs, Catalog: &failingTaskCatalog{Catalog: h.catalog, failErr: errors.New("db read timeout")}},
			Now:             h.clock.Now,
		})
		if _, readErr := errSvc.inspectTaskGallery(ctx, recSHA); readErr == nil {
			t.Fatal("expected underlying catalog read error to propagate")
		}
	})

	t.Run("concurrent_idempotent_replay_and_background_local_repair_zero_double_write", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-v8")})
		now := h.clock.Now()
		nowS := now.Unix()
		var submits atomic.Int32
		svc, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			submits.Add(1)
			return ProviderOutput{}, nil
		}), nil, nil)

		replayReq := ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-race-replay",
			IdempotencyKey: "idem-race-replay",
			Operation:      OpGenerate,
			Model:          "vivify-flux",
			Prompt:         "concurrent replay and local repair",
			N:              1,
			ResponseFormat: "b64_json",
		}
		norm, valErr := validateAndNormalizeRequest(replayReq, testVivifyAndIglyModelResolver(), normalizeImageLimits(ImageLimits{}))
		if valErr != nil {
			t.Fatalf("normalize: %v", valErr)
		}
		taskID := "imgtask_race_replay_bg"
		if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID:         taskID,
			CallerKind:     norm.CallerKind,
			CallerID:       norm.CallerID,
			IdempotencyKey: norm.IdempotencyKey,
			Fingerprint:    computeExecutionFingerprint(norm),
			Operation:      OpGenerate,
			ChannelID:      "vivify",
			LineID:         "vivify",
			Model:          "vivify-flux",
			ResponseFormat: "b64_json",
			AccountID:      "acc-v8",
			RequestedCount: 1,
			OutboundCount:  1,
			CreatedAt:      nowS - 120,
			UpdatedAt:      nowS - 120,
		}); err != nil {
			t.Fatal(err)
		}
		valid1, _ := ValidateImageBytes(png1, DefaultMaxOutputSingleImageBytes, DefaultMaxImageDimension, DefaultMaxImagePixels)
		rel := "2026/12/28/" + taskID + "-0.png"
		_ = h.blobs.Save(rel, png1)
		_ = h.catalog.Upsert(buildGalleryMediaMetadata(rel, valid1, CallerAPIKey, norm.CallerID, "vivify", "vivify", "vivify-flux", OpGenerate, taskID, taskID, "up-race", 0, "", now))

		startCh := make(chan struct{})
		var wg sync.WaitGroup
		var replayRes ExecuteResult
		var replayErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startCh
			replayRes, replayErr = svc.Execute(ctx, replayReq)
		}()
		go func() {
			defer wg.Done()
			<-startCh
			_, _ = worker.RunOnceForTest(ctx)
		}()
		close(startCh)
		wg.Wait()

		if submits.Load() != 0 {
			t.Fatalf("expected 0 upstream submits, got %d", submits.Load())
		}
		if h.usageCount(t) != 1 {
			t.Fatalf("expected exactly 1 usage entry under concurrent replay + repair, got %d", h.usageCount(t))
		}
		if items := h.catalog.All(); len(items) != 1 {
			t.Fatalf("expected 1 gallery entry (no double write), got %d", len(items))
		}
		// 若重放恰好撞到正在结算（409 request_in_progress）或直接成功（Replayed=true），二次重放必返回 200 Replayed=true。
		if replayErr == nil {
			if !replayRes.Replayed || len(replayRes.Data) != 1 {
				t.Fatalf("unexpected replay result: %+v", replayRes)
			}
		} else {
			assertServiceErr(t, replayErr, http.StatusConflict, ErrCodeRequestInProgress)
			res2, err2 := svc.Execute(ctx, replayReq)
			if err2 != nil || !res2.Replayed || len(res2.Data) != 1 {
				t.Fatalf("follow-up replay failed: res=%+v err=%v", res2, err2)
			}
		}
	})
}

// TestOpsP6_T6_BackoffGatesBudgetConcurrencyAndFencing 覆盖验收矩阵 T6 全部退避、安全门禁、并发界限与栅栏要求。
func TestOpsP6_T6_BackoffGatesBudgetConcurrencyAndFencing(t *testing.T) {
	ctx := context.Background()
	png1 := makeValidPNG(t, 12, 12, color.RGBA{R: 50, G: 180, B: 90, A: 255})

	t.Run("retry_after_429_exponential_backoff_403_404_and_budget_exhaustion", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-t6-1")})
		accSnap, _ := h.pool.GetAccount("acc-t6-1")
		nowS := h.clock.Now().Unix()

		taskID := "imgtask_t6_backoff"
		if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskID, CallerKind: CallerAPIKey, CallerID: "key-t6", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-t6-1",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := h.execStore.TransitionToPendingWithRecovery(ctx, taskID, "viv-b1", "timeout", 1, 100, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-t6-1", accountSubjectView(accSnap)),
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-b1"},
			Complete:            true,
			MaxExternalAttempts: 3,
			DeadlineAtS:         nowS + 1800,
		}, nowS); err != nil {
			t.Fatal(err)
		}

		var step atomic.Int32
		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			switch step.Add(1) {
			case 1:
				// 429 携带更长 Retry-After=120s
				return UpstreamRecoveryOutcome{Status: UpstreamPollStatusUncertain, ReasonCode: "http_429", RetryAfter: 120 * time.Second}, nil
			case 2:
				// 403/404 等不确定响应绝不可判 failed
				return UpstreamRecoveryOutcome{Status: UpstreamPollStatusUncertain, ReasonCode: "http_404"}, nil
			default:
				return UpstreamRecoveryOutcome{Status: UpstreamPollStatusPending, ReasonCode: "still_pending"}, nil
			}
		})
		svc, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, nil
		}), up, func(cfg *ImageRecoveryWorkerConfig) {
			cfg.MaxExternalAttempts = 3
		})

		// 第 1 轮：遵守 Retry-After=120s
		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatal(err)
		}
		rec1, _ := svc.GetExecution(taskID)
		if rec1.Status != ExecStatusPendingVerification || rec1.RecoveryNextAtS != nowS+120 || rec1.Recovery.ExternalAttempts != 1 {
			t.Fatalf("expected Retry-After +120s and attempts=1, got %+v", rec1)
		}
		// 推进 60s（未到 120s）-> 0 次查询
		h.clock.Advance(60 * time.Second)
		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatal(err)
		}
		if up.pollCalls.Load() != 1 {
			t.Fatalf("must respect Retry-After window; polls=%d", up.pollCalls.Load())
		}

		// 推进到 +120s -> 第 2 轮返回 404 uncertain -> 指数退避 attempt=2 => 10s，仍为 pending_verification
		h.clock.Advance(60 * time.Second)
		t2 := h.clock.Now().Unix()
		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatal(err)
		}
		rec2, _ := svc.GetExecution(taskID)
		if rec2.Status != ExecStatusPendingVerification || rec2.RecoveryNextAtS != t2+10 || rec2.Recovery.ExternalAttempts != 2 {
			t.Fatalf("expected 404 uncertain -> pending with +10s backoff, got %+v", rec2)
		}

		// 推进 +10s -> 第 3 轮耗尽预算 -> 清零 recovery_next_at_s，标注 recovery_budget_exhausted，绝不标 failed！
		h.clock.Advance(10 * time.Second)
		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatal(err)
		}
		rec3, _ := svc.GetExecution(taskID)
		if rec3.Status != ExecStatusPendingVerification || rec3.RecoveryNextAtS != 0 || rec3.Recovery.ReasonCode != "recovery_budget_exhausted" {
			t.Fatalf("expected exhausted pending with nextAt=0, got %+v", rec3)
		}
		if worker.Metrics().ExhaustedTotal != 1 {
			t.Fatalf("expected ExhaustedTotal=1, got %+v", worker.Metrics())
		}
		// 后续继续推进时钟也不再发外查
		h.clock.Advance(5 * time.Minute)
		_, _ = worker.RunOnceForTest(ctx)
		if up.pollCalls.Load() != 3 {
			t.Fatalf("expected no further polls after budget exhaustion, got %d", up.pollCalls.Load())
		}
	})

	t.Run("restart_preserves_remaining_budget_and_deadline", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-t6-2")})
		accSnap, _ := h.pool.GetAccount("acc-t6-2")
		nowS := h.clock.Now().Unix()

		taskID := "imgtask_t6_restart_budget"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskID, CallerKind: CallerAPIKey, CallerID: "key-t6", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-t6-2",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskID, "viv-r1", "timeout", 1, 100, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-t6-2", accountSubjectView(accSnap)),
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-r1"},
			Complete:            true,
			MaxExternalAttempts: 4,
			DeadlineAtS:         nowS + 600,
		}, nowS)

		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			return UpstreamRecoveryOutcome{Status: UpstreamPollStatusPending}, nil
		})
		_, worker1 := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, nil)

		// 重启前消耗 1 轮
		_, _ = worker1.RunOnceForTest(ctx)
		// 模拟进程重启：新建 Store / ImageService / Worker 并运行 RecoverOnStartup
		restartedStore, err := NewSQLExecutionStore(h.sqlStore)
		if err != nil {
			t.Fatal(err)
		}
		h.execStore = restartedStore
		svc2, worker2 := newP6ServiceAndWorker(t, h, restartedStore, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, nil)
		if _, err := svc2.RecoverOnStartup(ctx); err != nil {
			t.Fatal(err)
		}
		recAfterRestart, _ := svc2.GetExecution(taskID)
		if recAfterRestart.Recovery.ExternalAttempts != 1 || recAfterRestart.Recovery.DeadlineAtS != nowS+600 {
			t.Fatalf("restart must preserve attempts=1 and deadline=%d, got %+v", nowS+600, recAfterRestart.Recovery)
		}
		// 越过截止时间（+601s）-> 停止外查且标注 recovery_deadline_exceeded（0 次额外外查）
		h.clock.Advance(601 * time.Second)
		_, _ = worker2.RunOnceForTest(ctx)
		recExpired, _ := svc2.GetExecution(taskID)
		if recExpired.Status != ExecStatusPendingVerification || recExpired.RecoveryNextAtS != 0 || recExpired.Recovery.ReasonCode != "recovery_deadline_exceeded" {
			t.Fatalf("expected deadline exceeded stop, got %+v", recExpired)
		}
		if up.pollCalls.Load() != 1 {
			t.Fatalf("expected 0 polls after deadline exceeded, got total polls=%d", up.pollCalls.Load())
		}
	})

	t.Run("mandatory_proxy_broken_or_unbound_never_falls_back_direct", func(t *testing.T) {
		acc := testVivifyAccount("acc-t6-proxy")
		acc["proxy"] = "direct" // 模拟账号后来被解绑改为直连，但提交时 RequireProxy=true！
		h := newP6SQLHarness(t, []map[string]any{acc})
		accSnap, _ := h.pool.GetAccount("acc-t6-proxy")
		nowS := h.clock.Now().Unix()

		taskID := "imgtask_t6_proxy_strict"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskID, CallerKind: CallerAPIKey, CallerID: "key-t6", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-t6-proxy",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskID, "viv-p1", "timeout", 1, 100, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-t6-proxy", accountSubjectView(accSnap)),
			RequireProxy:        true,
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-p1"},
			Complete:            true,
			MaxExternalAttempts: 5,
			DeadlineAtS:         nowS + 1800,
		}, nowS)

		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			t.Fatalf("mandatory proxy task must NEVER fall back to direct poll: %+v", req)
			return UpstreamRecoveryOutcome{}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, nil)

		_, _ = worker.RunOnceForTest(ctx)
		rec, _ := svc.GetExecution(taskID)
		if rec.Status != ExecStatusPendingVerification || !rec.Recovery.ExternalDisabled || rec.Recovery.ReasonCode != "proxy_unavailable" || rec.RecoveryNextAtS != 0 {
			t.Fatalf("expected external disabled due to proxy_unavailable, got %+v", rec)
		}
		if up.pollCalls.Load() != 0 {
			t.Fatalf("expected 0 outbound polls, got %d", up.pollCalls.Load())
		}

		// 同样验证代理配置损坏（引用不存在代理 ID）也不降级直连
		acc2 := testVivifyAccount("acc-t6-proxy-broken")
		acc2["proxy"] = "proxy:missing-profile-id"
		h2 := newP6SQLHarness(t, []map[string]any{acc2})
		h2.proxyRes = proxy.NewResolver(nil, nil)
		accSnap2, _ := h2.pool.GetAccount("acc-t6-proxy-broken")
		nowS2 := h2.clock.Now().Unix()
		taskID2 := "imgtask_t6_proxy_broken"
		_ = h2.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskID2, CallerKind: CallerAPIKey, CallerID: "key-t6", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-t6-proxy-broken",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS2, UpdatedAt: nowS2,
		})
		_, _, _ = h2.execStore.TransitionToPendingWithRecovery(ctx, taskID2, "viv-p2", "timeout", 1, 100, nowS2, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-t6-proxy-broken", accountSubjectView(accSnap2)),
			RequireProxy:        true,
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-p2"},
			Complete:            true,
			MaxExternalAttempts: 5,
			DeadlineAtS:         nowS2 + 1800,
		}, nowS2)
		svc2, worker2 := newP6ServiceAndWorker(t, h2, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, nil)
		_, _ = worker2.RunOnceForTest(ctx)
		rec2, _ := svc2.GetExecution(taskID2)
		if !rec2.Recovery.ExternalDisabled || rec2.Recovery.ReasonCode != "proxy_unavailable" || up.pollCalls.Load() != 0 {
			t.Fatalf("broken proxy must disable external with 0 polls: rec=%+v polls=%d", rec2, up.pollCalls.Load())
		}
	})

	t.Run("account_deleted_disabled_replaced_and_base_url_changed_stop_external", func(t *testing.T) {
		accHealthyBackup := testVivifyAccount("acc-healthy-other")
		accDisabled := testVivifyAccount("acc-disabled")
		accDisabled["enabled"] = false
		accReplaced := testVivifyAccount("acc-replaced")
		accURLChanged := testVivifyAccount("acc-url-changed")

		h := newP6SQLHarness(t, []map[string]any{accHealthyBackup, accDisabled, accReplaced, accURLChanged})
		nowS := h.clock.Now().Unix()

		makePending := func(taskID, accID, subHash, baseURL string) {
			_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
				TaskID: taskID, CallerKind: CallerAPIKey, CallerID: "key-t6", Operation: OpGenerate,
				ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: accID,
				RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
			})
			_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskID, "viv-"+taskID, "timeout", 1, 100, nowS, &RecoveryMetadata{
				Version:             RecoverySchemaVersion,
				Mode:                RecoveryModeVivifyTask,
				Capability:          RecoveryCapabilityPollTask,
				ProviderBaseURLHash: ComputeProviderBaseURLHash(baseURL),
				AccountSubjectHash:  subHash,
				ExpectedCount:       1,
				TaskIDs:             []string{"viv-" + taskID},
				Complete:            true,
				MaxExternalAttempts: 5,
				DeadlineAtS:         nowS + 1800,
			}, nowS)
		}

		snapDis, _ := h.pool.GetAccount("acc-disabled")
		snapURL, _ := h.pool.GetAccount("acc-url-changed")

		// 1) 原账号已删除（即使池中有 acc-healthy-other 也严禁换号！）
		makePending("imgtask_acc_del", "acc-deleted-gone", ComputeAccountSubjectHash("vivify", "acc-deleted-gone", map[string]any{"user_id": "gone"}), "https://vivify.local")
		// 2) 原账号已禁用
		makePending("imgtask_acc_dis", "acc-disabled", ComputeAccountSubjectHash("vivify", "acc-disabled", accountSubjectView(snapDis)), "https://vivify.local")
		// 3) 原账号被替换为其他主体凭据（AccountSubjectHash 不匹配）
		makePending("imgtask_acc_rep", "acc-replaced", ComputeAccountSubjectHash("vivify", "acc-replaced", map[string]any{"user_id": "uid-OLD-OWNER", "session_token": "sess-OLD"}), "https://vivify.local")
		// 4) 渠道 base_url 配置改址
		makePending("imgtask_url_chg", "acc-url-changed", ComputeAccountSubjectHash("vivify", "acc-url-changed", accountSubjectView(snapURL)), "https://old-vivify.local")

		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			t.Fatalf("gate violation: must not poll upstream for %+v", req)
			return UpstreamRecoveryOutcome{}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, nil)

		_, _ = worker.RunOnceForTest(ctx)
		if up.pollCalls.Load() != 0 {
			t.Fatalf("expected 0 polls across all 4 gated tasks, got %d", up.pollCalls.Load())
		}
		wantReasons := map[string]string{
			"imgtask_acc_del": "account_not_found",
			"imgtask_acc_dis": "account_disabled",
			"imgtask_acc_rep": "account_subject_changed",
			"imgtask_url_chg": "provider_base_url_changed",
		}
		for tid, wantReason := range wantReasons {
			rec, ok := svc.GetExecution(tid)
			if !ok || rec.Status != ExecStatusPendingVerification || !rec.Recovery.ExternalDisabled || rec.RecoveryNextAtS != 0 || rec.Recovery.ReasonCode != wantReason {
				t.Fatalf("task %s got ok=%v rec=%+v, want disabled reason=%q", tid, ok, rec, wantReason)
			}
		}
	})

	t.Run("bounded_global_and_per_account_concurrency_and_singleflight", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{
			testVivifyAccount("acc-c1"),
			testVivifyAccount("acc-c2"),
			testVivifyAccount("acc-c3"),
			testVivifyAccount("acc-c4"),
		})
		nowS := h.clock.Now().Unix()

		tasks := []struct {
			id  string
			acc string
		}{
			{"imgtask_conc_1", "acc-c1"},
			{"imgtask_conc_2", "acc-c1"},
			{"imgtask_conc_3", "acc-c1"},
			{"imgtask_conc_4", "acc-c2"},
			{"imgtask_conc_5", "acc-c3"},
			{"imgtask_conc_6", "acc-c4"},
		}
		for _, tc := range tasks {
			snap, _ := h.pool.GetAccount(tc.acc)
			_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
				TaskID: tc.id, CallerKind: CallerAPIKey, CallerID: "key-conc", Operation: OpGenerate,
				ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: tc.acc,
				RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
			})
			_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, tc.id, "viv-"+tc.id, "timeout", 1, 100, nowS, &RecoveryMetadata{
				Version:             RecoverySchemaVersion,
				Mode:                RecoveryModeVivifyTask,
				Capability:          RecoveryCapabilityPollTask,
				ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
				AccountSubjectHash:  ComputeAccountSubjectHash("vivify", tc.acc, accountSubjectView(snap)),
				ExpectedCount:       1,
				TaskIDs:             []string{"viv-" + tc.id},
				Complete:            true,
				MaxExternalAttempts: 5,
				DeadlineAtS:         nowS + 1800,
			}, nowS)
		}

		// MaxConcurrency=3, PerAccountConcurrency=1：第一波应精确并发进入 3 个不同账号（acc-c1, acc-c2, acc-c3），acc-c1 绝不并发超过 1！
		var mu sync.Mutex
		curGlobal := 0
		maxGlobal := 0
		curByAcc := map[string]int{}
		maxByAcc := map[string]int{}
		entered3 := make(chan struct{})
		releasePolls := make(chan struct{})
		var enteredCount atomic.Int32

		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			mu.Lock()
			curGlobal++
			if curGlobal > maxGlobal {
				maxGlobal = curGlobal
			}
			curByAcc[req.AccountID]++
			if curByAcc[req.AccountID] > maxByAcc[req.AccountID] {
				maxByAcc[req.AccountID] = curByAcc[req.AccountID]
			}
			mu.Unlock()

			if enteredCount.Add(1) == 3 {
				close(entered3)
			}
			<-releasePolls

			mu.Lock()
			curGlobal--
			curByAcc[req.AccountID]--
			mu.Unlock()
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}},
				UpstreamID: req.TaskIDs[0],
			}, nil
		})

		_, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, func(cfg *ImageRecoveryWorkerConfig) {
			cfg.MaxConcurrency = 3
			cfg.PerAccountConcurrency = 1
		})

		waveDone := make(chan int, 1)
		go func() {
			n, _ := worker.RunOnceForTest(ctx)
			waveDone <- n
		}()

		select {
		case <-entered3:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for 3 bounded concurrent polls")
		}
		// 确认并发波次尚未释放时，再调用一次并发 RunOnceForTest 受总并发=3 与单任务单飞保护不会超发！
		nExtra, _ := worker.RunOnceForTest(ctx)
		if nExtra != 0 {
			t.Fatalf("expected 0 extra dispatches while global concurrency full, got %d", nExtra)
		}

		close(releasePolls)
		if n := <-waveDone; n != 3 {
			t.Fatalf("expected wave 1 dispatched=3, got %d", n)
		}
		if maxGlobal != 3 {
			t.Fatalf("max global concurrency = %d, want 3", maxGlobal)
		}
		for acc, peak := range maxByAcc {
			if peak > 1 {
				t.Fatalf("account %s exceeded per-account concurrency=1: peak=%d", acc, peak)
			}
		}
	})

	t.Run("stale_result_discarded_before_gallery_write_on_admin_race_and_pause_drain", func(t *testing.T) {
		// 子场景 A：在途轮询期间管理员先裁决 confirm_failed -> 迟到 Succeeded 必须在写图库前丢弃！
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-t6-race")})
		accSnap, _ := h.pool.GetAccount("acc-t6-race")
		nowS := h.clock.Now().Unix()

		taskID := "imgtask_t6_admin_wins"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskID, CallerKind: CallerAPIKey, CallerID: "key-race", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-t6-race",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskID, "viv-race", "timeout", 1, 100, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-t6-race", accountSubjectView(accSnap)),
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-race"},
			Complete:            true,
			MaxExternalAttempts: 5,
			DeadlineAtS:         nowS + 1800,
		}, nowS)

		inPoll := make(chan struct{})
		allowPollReturn := make(chan struct{})
		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			close(inPoll)
			<-allowPollReturn
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}},
				UpstreamID: "viv-race",
			}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, nil)

		doneCh := make(chan struct{})
		go func() {
			_, _ = worker.RunOnceForTest(ctx)
			close(doneCh)
		}()

		<-inPoll
		// 管理员趁轮询在途（零任务锁！）读取最新版本并完成 confirm_failed
		curRec, _ := svc.GetExecution(taskID)
		_, resErr := svc.ResolvePendingVerification(ctx, ResolvePendingInput{
			TaskID: taskID,
			Action: ResolutionConfirmFailed,
			Reason: "operator confirmed failed before poll returned",
			Condition: &ResolutionCondition{
				RequireCondition: true,
				MaintenanceEpoch: svc.MaintenanceEpoch(),
				Source:           PendingSourceImageTask,
				TaskID:           taskID,
				CallerKind:       curRec.CallerKind,
				CallerID:         curRec.CallerID,
				ExpectedVersion:  curRec.Version,
			},
		})
		if resErr != nil {
			t.Fatalf("admin confirm_failed during in-flight poll failed: %v", resErr)
		}
		close(allowPollReturn)
		<-doneCh

		finalRec, _ := svc.GetExecution(taskID)
		if finalRec.Status != ExecStatusFailed {
			t.Fatalf("expected failed status preserved, got %+v", finalRec)
		}
		if items := h.catalog.All(); len(items) != 0 {
			t.Fatalf("stale poll result must be discarded BEFORE gallery write; got %d gallery items", len(items))
		}
		if h.usageCount(t) != 0 || worker.Metrics().ConflictsTotal != 1 {
			t.Fatalf("expected usage=0 conflicts=1, got usage=%d metrics=%+v", h.usageCount(t), worker.Metrics())
		}

		// 子场景 B：PauseAndDrain 立即取消在途查询上下文并等待排空，维护世代推进后无陈旧结果落库！
		taskDrain := "imgtask_t6_pause_drain"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskDrain, CallerKind: CallerAPIKey, CallerID: "key-drain", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-t6-race",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskDrain, "viv-drain", "timeout", 1, 100, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-t6-race", accountSubjectView(accSnap)),
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-drain"},
			Complete:            true,
			MaxExternalAttempts: 5,
			DeadlineAtS:         nowS + 1800,
		}, nowS)

		drainPollEntered := make(chan struct{})
		pollCanceled := atomic.Bool{}
		upDrain := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(pollCtx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			close(drainPollEntered)
			<-pollCtx.Done()
			pollCanceled.Store(true)
			// 即使上游忽略取消强行返回 Succeeded，栅栏仍必须丢弃！
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}},
				UpstreamID: "viv-drain",
			}, nil
		})
		_, workerDrain := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), upDrain, nil)

		runDone := make(chan struct{})
		go func() {
			_, _ = workerDrain.RunOnceForTest(ctx)
			close(runDone)
		}()

		<-drainPollEntered
		h.sqlStore.BumpMaintenanceEpoch()
		drainCtx, cancelDrain := context.WithTimeout(ctx, 3*time.Second)
		defer cancelDrain()
		if err := workerDrain.PauseAndDrain(drainCtx); err != nil {
			t.Fatalf("PauseAndDrain failed: %v", err)
		}
		<-runDone

		if !pollCanceled.Load() {
			t.Fatal("PauseAndDrain must cancel in-flight poll context immediately")
		}
		drainRec, _ := svc.GetExecution(taskDrain)
		if drainRec.Status != ExecStatusPendingVerification {
			t.Fatalf("drained stale result must not commit; status=%s", drainRec.Status)
		}
		if len(h.catalog.All()) != 0 || h.usageCount(t) != 0 {
			t.Fatalf("drained stale result polluted gallery or usage")
		}
		workerDrain.Resume()
	})

	t.Run("imported_backup_disabled_never_polls_and_recovery_due_index_plan", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-t6-imp")})
		nowS := h.clock.Now().Unix()

		// 即使人工把 recovery_next_at_s 置为到期，imported_backup_disabled 也绝不发出外查，并自动清零调度。
		taskID := "imgtask_t6_imported"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskID, CallerKind: CallerAPIKey, CallerID: "key-imp", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-t6-imp",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskID, "viv-imp", "imported", 1, 50, nowS, &RecoveryMetadata{
			Version:          RecoverySchemaVersion,
			Mode:             RecoveryModeLocalOnly,
			Capability:       RecoveryCapabilityNone,
			ExternalDisabled: true,
			ReasonCode:       "imported_backup_disabled",
		}, 0)
		// 手动把 recovery_next_at_s 设成到期以测试防御门禁
		if err := h.sqlStore.DB().Model(&storage.ImageTaskRow{}).
			Where("task_id = ?", taskID).
			Update("recovery_next_at_s", nowS).Error; err != nil {
			t.Fatal(err)
		}

		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			t.Fatal("imported backup disabled task must NEVER poll upstream")
			return UpstreamRecoveryOutcome{}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, nil)
		_, _ = worker.RunOnceForTest(ctx)
		rec, _ := svc.GetExecution(taskID)
		if rec.RecoveryNextAtS != 0 || up.pollCalls.Load() != 0 {
			t.Fatalf("expected imported task cleared with 0 polls: rec=%+v polls=%d", rec, up.pollCalls.Load())
		}

		// 验证 ClaimDueRecoveryTasks 查询计划走 idx_jm_image_tasks_recovery_due 且无 TEMP B-TREE。
		type planRow struct {
			Detail string `gorm:"column:detail"`
		}
		var plans []planRow
		if err := h.sqlStore.DB().Raw(
			"EXPLAIN QUERY PLAN SELECT * FROM jm_image_tasks WHERE status = 'pending_verification' AND recovery_next_at_s > 0 AND recovery_next_at_s <= ? ORDER BY recovery_next_at_s ASC, seq_id ASC LIMIT 32",
			nowS,
		).Scan(&plans).Error; err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
		}
		usedRecoveryIdx := false
		usedTempBTree := false
		for _, p := range plans {
			if strings.Contains(p.Detail, "idx_jm_image_tasks_recovery_due") {
				usedRecoveryIdx = true
			}
			if strings.Contains(p.Detail, "USE TEMP B-TREE") {
				usedTempBTree = true
			}
		}
		if !usedRecoveryIdx || usedTempBTree {
			t.Fatalf("expected idx_jm_image_tasks_recovery_due without TEMP B-TREE, got: %+v", plans)
		}
	})

	t.Run("upstream_terminal_failed_and_poll_count_mismatch_and_start_stop_lifecycle", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-t6-term")})
		accSnap, _ := h.pool.GetAccount("acc-t6-term")
		nowS := h.clock.Now().Unix()

		// 任务 1：上游明确整单终态失败 -> pending_verification -> failed（0 用量，0 图库）
		taskFail := "imgtask_t6_upstream_failed"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskFail, CallerKind: CallerAPIKey, CallerID: "key-term", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-t6-term",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskFail, "viv-term-fail", "timeout", 1, 50, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-t6-term", accountSubjectView(accSnap)),
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-term-fail"},
			Complete:            true,
			MaxExternalAttempts: 3,
			DeadlineAtS:         nowS + 1800,
		}, nowS)

		// 任务 2：请求 n=2，上游回查返回 Succeeded 但仅 1 张图 -> 绝不截断/部分交付，退避保持 pending！
		taskShort := "imgtask_t6_poll_short"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskShort, CallerKind: CallerAPIKey, CallerID: "key-term", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-t6-term",
			RequestedCount: 2, OutboundCount: 2, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskShort, "viv-term-short", "timeout", 2, 50, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-t6-term", accountSubjectView(accSnap)),
			ExpectedCount:       2,
			TaskIDs:             []string{"viv-term-short"},
			Complete:            true,
			MaxExternalAttempts: 3,
			DeadlineAtS:         nowS + 1800,
		}, nowS)

		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(ctx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			if req.TaskIDs[0] == "viv-term-fail" {
				return UpstreamRecoveryOutcome{Status: UpstreamPollStatusFailed, ReasonCode: "upstream_nsfw_rejected"}, nil
			}
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1}}, // 仅 1 张 != ExpectedCount(2)
				UpstreamID: "viv-term-short",
			}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, func(cfg *ImageRecoveryWorkerConfig) {
			cfg.PerAccountConcurrency = 2
		})

		_, _ = worker.RunOnceForTest(ctx)
		recFail, _ := svc.GetExecution(taskFail)
		if recFail.Status != ExecStatusFailed || recFail.RecoveryNextAtS != 0 || worker.Metrics().FailedTerminalTotal != 1 {
			t.Fatalf("expected terminal failed on explicit upstream failed: rec=%+v metrics=%+v", recFail, worker.Metrics())
		}
		recShort, _ := svc.GetExecution(taskShort)
		if recShort.Status != ExecStatusPendingVerification || recShort.Recovery.ReasonCode != "output_count_mismatch" || recShort.RecoveryNextAtS <= nowS {
			t.Fatalf("expected short poll output to remain pending with backoff: %+v", recShort)
		}
		if h.usageCount(t) != 0 || len(h.catalog.All()) != 0 {
			t.Fatalf("must not save partial or failed outputs: usage=%d gallery=%d", h.usageCount(t), len(h.catalog.All()))
		}

		// Start / NotifyLocalRepair / Stop 完整生命周期闭环（纯通道同步，零 time.Sleep）。
		settledDone := make(chan struct{})
		var settledOnce sync.Once
		obsLedger := &faultInjectingLedger{
			ExecutionLedger: h.execStore,
			onSettled: func(tid string) {
				if tid == "imgtask_t6_start_stop_wake" {
					settledOnce.Do(func() { close(settledDone) })
				}
			},
		}
		svcWake, workerWake := newP6ServiceAndWorker(t, h, obsLedger, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, nil)

		taskWake := "imgtask_t6_start_stop_wake"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskWake, CallerKind: CallerAPIKey, CallerID: "key-wake", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-t6-term",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		})
		valid1, _ := ValidateImageBytes(png1, DefaultMaxOutputSingleImageBytes, DefaultMaxImageDimension, DefaultMaxImagePixels)
		relW := "2026/12/28/" + taskWake + "-0.png"
		_ = h.blobs.Save(relW, png1)
		_ = h.catalog.Upsert(buildGalleryMediaMetadata(relW, valid1, CallerAPIKey, "key-wake", "vivify", "vivify", "vivify-flux", OpGenerate, taskWake, taskWake, "up-wake", 0, "", h.clock.Now()))
		_, _, _ = h.execStore.TransitionToResultSaved(ctx, taskWake, []SavedImageRef{{
			Rel: relW, MIMEType: valid1.MIMEType, Size: int64(len(png1)), Width: valid1.Width, Height: valid1.Height, SHA256: valid1.SHA256,
		}}, "up-wake", 1, 50, nowS)

		workerWake.Start(ctx)
		if !workerWake.Metrics().Running {
			t.Fatal("expected Metrics().Running == true after Start")
		}
		workerWake.NotifyLocalRepair(taskWake)
		select {
		case <-settledDone:
		case <-time.After(3 * time.Second):
			t.Fatal("worker Start+NotifyLocalRepair did not settle result_saved task")
		}
		if r, ok := svcWake.GetExecution(taskWake); !ok || r.Status != ExecStatusSucceeded || !r.UsageRecorded {
			t.Fatalf("expected succeeded after Start+NotifyLocalRepair, got ok=%v rec=%+v", ok, r)
		}
		stopCtx, cancelStop := context.WithTimeout(ctx, 3*time.Second)
		defer cancelStop()
		if err := workerWake.Stop(stopCtx); err != nil {
			t.Fatalf("Stop failed: %v", err)
		}
		if workerWake.Metrics().Running {
			t.Fatal("expected Metrics().Running == false after Stop")
		}
	})
}

// TestOpsP6_T7_ConditionalResolutionAndOrphanDedupDomain 覆盖 T7 领域层条件 CAS、空动作 400、维护世代 409 与孤立事实 3 动作。
func TestOpsP6_T7_ConditionalResolutionAndOrphanDedupDomain(t *testing.T) {
	ctx := context.Background()
	png1 := makeValidPNG(t, 12, 12, color.RGBA{R: 120, G: 60, B: 200, A: 255})
	signer := NewResolutionTokenSigner()

	t.Run("empty_unknown_action_400_stale_epoch_409_version_409_and_gallery_guard", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-t7-1")})
		now := h.clock.Now()
		nowS := now.Unix()
		svc, _ := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, &ProviderError{Stage: StageSubmit, UncertainAcceptance: true, Err: ErrUncertainUpstreamAcceptance}
		}), nil, nil)

		_, _ = svc.Execute(ctx, ExecuteRequest{
			CallerKind: CallerAPIKey, CallerID: "key-t7", IdempotencyKey: "idem-t7-1",
			Operation: OpGenerate, Model: "vivify-flux", Prompt: "t7 visible pending", N: 2,
		})
		pending := svc.ListPendingVerifications()
		if len(pending) != 1 {
			t.Fatalf("expected 1 pending task, got %d", len(pending))
		}
		rec := pending[0]

		// 1. 空动作与未知动作一律 400（绝不再默认 confirm_failed！）
		_, err := svc.ResolvePendingVerification(ctx, ResolvePendingInput{TaskID: rec.TaskID, Action: ""})
		assertServiceErr(t, err, http.StatusBadRequest, ErrCodeInvalidRequest)
		_, err = svc.ResolvePendingVerification(ctx, ResolvePendingInput{TaskID: rec.TaskID, Action: "force_succeed"})
		assertServiceErr(t, err, http.StatusBadRequest, ErrCodeInvalidRequest)
		stillPending, ok := svc.GetExecution(rec.TaskID)
		if !ok || stillPending.Status != ExecStatusPendingVerification {
			t.Fatalf("invalid action must not mutate task: %+v", stillPending)
		}

		// 2. 签发令牌并在维护世代递增后提交（即使数据库行 version 未变，仍必须 409 stale_resolution_token！）
		tok, err := signer.Sign(ResolutionCondition{
			MaintenanceEpoch: svc.MaintenanceEpoch(),
			Source:           PendingSourceImageTask,
			TaskID:           rec.TaskID,
			CallerKind:       rec.CallerKind,
			CallerID:         rec.CallerID,
			ExpectedVersion:  rec.Version,
		})
		if err != nil {
			t.Fatalf("Sign: %v", err)
		}
		condOldEpoch, err := signer.Verify(tok)
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		h.sqlStore.BumpMaintenanceEpoch()
		_, err = svc.ResolvePendingVerification(ctx, ResolvePendingInput{
			TaskID:    rec.TaskID,
			Action:    ResolutionConfirmFailed,
			Condition: &condOldEpoch,
		})
		assertServiceErr(t, err, http.StatusConflict, ErrCodeStaleResolutionToken)

		// 3. 跨任务套用条件 -> 409 stale_resolution_token
		condCrossTask := ResolutionCondition{
			RequireCondition: true,
			MaintenanceEpoch: svc.MaintenanceEpoch(),
			Source:           PendingSourceImageTask,
			TaskID:           "imgtask_other_task",
			CallerKind:       rec.CallerKind,
			CallerID:         rec.CallerID,
			ExpectedVersion:  rec.Version,
		}
		_, err = svc.ResolvePendingVerification(ctx, ResolvePendingInput{
			TaskID:    rec.TaskID,
			Action:    ResolutionConfirmFailed,
			Condition: &condCrossTask,
		})
		assertServiceErr(t, err, http.StatusConflict, ErrCodeStaleResolutionToken)

		// 4. 目标任务不存在 -> 404
		_, err = svc.ResolvePendingVerification(ctx, ResolvePendingInput{
			TaskID: "imgtask_does_not_exist",
			Action: ResolutionConfirmFailed,
			Condition: &ResolutionCondition{
				RequireCondition: true,
				MaintenanceEpoch: svc.MaintenanceEpoch(),
				Source:           PendingSourceImageTask,
				TaskID:           "imgtask_does_not_exist",
				ExpectedVersion:  1,
			},
		})
		assertServiceErr(t, err, http.StatusNotFound, ErrCodeInvalidRequest)

		// 5. 旧版本号 -> 409 task_state_conflict
		_, err = svc.ResolvePendingVerification(ctx, ResolvePendingInput{
			TaskID: rec.TaskID,
			Action: ResolutionConfirmFailed,
			Condition: &ResolutionCondition{
				RequireCondition: true,
				MaintenanceEpoch: svc.MaintenanceEpoch(),
				Source:           PendingSourceImageTask,
				TaskID:           rec.TaskID,
				CallerKind:       rec.CallerKind,
				CallerID:         rec.CallerID,
				ExpectedVersion:  rec.Version + 99,
			},
		})
		assertServiceErr(t, err, http.StatusConflict, ErrCodeTaskStateConflict)

		// 6. confirm_succeeded 张数与 RequestedCount=2 不符 -> 400 invalid_image
		validCond := &ResolutionCondition{
			RequireCondition: true,
			MaintenanceEpoch: svc.MaintenanceEpoch(),
			Source:           PendingSourceImageTask,
			TaskID:           rec.TaskID,
			CallerKind:       rec.CallerKind,
			CallerID:         rec.CallerID,
			ExpectedVersion:  rec.Version,
		}
		_, err = svc.ResolvePendingVerification(ctx, ResolvePendingInput{
			TaskID:           rec.TaskID,
			Action:           ResolutionConfirmSucceeded,
			RecoveredOutputs: []ProviderImageOutput{{Bytes: png1}},
			Condition:        validCond,
		})
		assertServiceErr(t, err, http.StatusBadRequest, ErrCodeInvalidImage)

		// 7. 若图库已存在该任务图片，confirm_failed / allow_retry 必须被 409 拦截，防止抹除已有结果！
		valid1, _ := ValidateImageBytes(png1, DefaultMaxOutputSingleImageBytes, DefaultMaxImageDimension, DefaultMaxImagePixels)
		rel := "2026/12/28/t7-existing-0.png"
		_ = h.blobs.Save(rel, png1)
		_ = h.catalog.Upsert(buildGalleryMediaMetadata(rel, valid1, CallerAPIKey, "key-t7", "vivify", "vivify", "vivify-flux", OpGenerate, rec.TaskID, rec.TaskID, "up", 0, "", now))
		_, err = svc.ResolvePendingVerification(ctx, ResolvePendingInput{TaskID: rec.TaskID, Action: ResolutionConfirmFailed, Condition: validCond})
		assertServiceErr(t, err, http.StatusConflict, ErrCodeTaskStateConflict)
		_, err = svc.ResolvePendingVerification(ctx, ResolvePendingInput{TaskID: rec.TaskID, Action: ResolutionAllowRetry, Condition: validCond})
		assertServiceErr(t, err, http.StatusConflict, ErrCodeTaskStateConflict)
		_ = nowS
	})

	t.Run("orphan_dedup_fact_digest_cas_and_all_three_actions", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-t7-orphan")})
		var shouldDisconnect atomic.Bool
		shouldDisconnect.Store(true)
		var submits atomic.Int32
		svc, _ := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			submits.Add(1)
			if shouldDisconnect.Load() {
				return ProviderOutput{}, &ProviderError{Stage: StageSubmit, UncertainAcceptance: true, Err: ErrUncertainUpstreamAcceptance}
			}
			return ProviderOutput{Images: []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}}, UpstreamID: "up-fresh-retry"}, nil
		}), nil, nil)

		createPending := func(idem string) string {
			_, err := svc.Execute(ctx, ExecuteRequest{
				CallerKind: CallerAPIKey, CallerID: "key-orphan", IdempotencyKey: idem,
				Operation: OpGenerate, Model: "vivify-flux", Prompt: "prompt " + idem, N: 1,
			})
			assertServiceErr(t, err, http.StatusBadGateway, ErrCodeVerificationPending)
			var row storage.ImageTaskRow
			if err := h.sqlStore.DB().Where("idempotency_key = ?", idem).First(&row).Error; err != nil {
				t.Fatalf("find created pending: %v", err)
			}
			return row.TaskID
		}
		tidFail := createPending("idem-orph-fail")
		tidRetry := createPending("idem-orph-retry")
		tidSucc := createPending("idem-orph-succ")

		// 模拟覆盖恢复回退 jm_image_tasks，仅留孤立 jm_dedup_facts
		if err := h.sqlStore.DB().Exec("DELETE FROM " + storage.TableImageTasks).Error; err != nil {
			t.Fatal(err)
		}

		// 验证错误摘要（ExpectedFactDigest 不匹配）对 3 个动作一律 409 且 0 副作用！
		recFail, ok := svc.GetExecution(tidFail)
		if !ok || !recFail.FromDedupFact || recFail.DedupFactDigest == "" {
			t.Fatalf("expected orphan dedup record with digest, got ok=%v rec=%+v", ok, recFail)
		}
		badDigestCond := &ResolutionCondition{
			RequireCondition:   true,
			MaintenanceEpoch:   svc.MaintenanceEpoch(),
			Source:             PendingSourceDedupFact,
			TaskID:             tidFail,
			CallerKind:         recFail.CallerKind,
			CallerID:           recFail.CallerID,
			ExpectedFactDigest: "00000000000000000000000000000000",
		}
		_, err := svc.ResolvePendingVerification(ctx, ResolvePendingInput{TaskID: tidFail, Action: ResolutionConfirmFailed, Condition: badDigestCond})
		assertServiceErr(t, err, http.StatusConflict, ErrCodeTaskStateConflict)
		_, err = svc.ResolvePendingVerification(ctx, ResolvePendingInput{TaskID: tidFail, Action: ResolutionAllowRetry, Condition: badDigestCond})
		assertServiceErr(t, err, http.StatusConflict, ErrCodeTaskStateConflict)
		_, err = svc.ResolvePendingVerification(ctx, ResolvePendingInput{TaskID: tidFail, Action: ResolutionConfirmSucceeded, RecoveredOutputs: []ProviderImageOutput{{Bytes: png1}}, Condition: badDigestCond})
		assertServiceErr(t, err, http.StatusConflict, ErrCodeTaskStateConflict)

		// 1) confirm_failed（正确摘要 CAS）：不创建可见任务与用量
		validFailCond := &ResolutionCondition{
			RequireCondition:   true,
			MaintenanceEpoch:   svc.MaintenanceEpoch(),
			Source:             PendingSourceDedupFact,
			TaskID:             tidFail,
			CallerKind:         recFail.CallerKind,
			CallerID:           recFail.CallerID,
			ExpectedFactDigest: recFail.DedupFactDigest,
		}
		failOut, err := svc.ResolvePendingVerification(ctx, ResolvePendingInput{TaskID: tidFail, Action: ResolutionConfirmFailed, Reason: "orphan confirmed failed", Condition: validFailCond})
		if err != nil || failOut.Status != ExecStatusFailed {
			t.Fatalf("orphan confirm_failed failed: rec=%+v err=%v", failOut, err)
		}
		var visCnt int64
		_ = h.sqlStore.DB().Model(&storage.ImageTaskRow{}).Where("task_id = ?", tidFail).Count(&visCnt)
		if visCnt != 0 || h.usageCount(t) != 0 {
			t.Fatalf("orphan confirm_failed must not create visible task or usage: vis=%d usage=%d", visCnt, h.usageCount(t))
		}

		// 2) allow_retry（正确摘要 CAS + 并发双击竞争）：至多 1 胜者，不自动提交，放行原幂等键新提交
		recRetry, _ := svc.GetExecution(tidRetry)
		validRetryCond := &ResolutionCondition{
			RequireCondition:   true,
			MaintenanceEpoch:   svc.MaintenanceEpoch(),
			Source:             PendingSourceDedupFact,
			TaskID:             tidRetry,
			CallerKind:         recRetry.CallerKind,
			CallerID:           recRetry.CallerID,
			ExpectedFactDigest: recRetry.DedupFactDigest,
		}
		startCh := make(chan struct{})
		errCh := make(chan error, 2)
		for i := 0; i < 2; i++ {
			go func() {
				<-startCh
				_, rErr := svc.ResolvePendingVerification(ctx, ResolvePendingInput{TaskID: tidRetry, Action: ResolutionAllowRetry, Condition: validRetryCond})
				errCh <- rErr
			}()
		}
		close(startCh)
		wins, failures := 0, 0
		for i := 0; i < 2; i++ {
			if e := <-errCh; e == nil {
				wins++
			} else {
				var se *ServiceError
				if !errors.As(e, &se) || (se.HTTPStatus != http.StatusConflict && se.HTTPStatus != http.StatusNotFound) {
					t.Fatalf("unexpected error from losing double-click allow_retry: %v", e)
				}
				failures++
			}
		}
		if wins != 1 || failures != 1 {
			t.Fatalf("double-click allow_retry: wins=%d failures=%d, want 1/1", wins, failures)
		}
		if submits.Load() != 3 || h.usageCount(t) != 0 {
			t.Fatalf("allow_retry must not auto-submit or bill: submits=%d usage=%d", submits.Load(), h.usageCount(t))
		}
		// 放行后原幂等键重新提交成功
		shouldDisconnect.Store(false)
		h.clock.Advance(3 * time.Minute)
		retryRes, err := svc.Execute(ctx, ExecuteRequest{
			CallerKind: CallerAPIKey, CallerID: "key-orphan", IdempotencyKey: "idem-orph-retry",
			Operation: OpGenerate, Model: "vivify-flux", Prompt: "prompt idem-orph-retry", N: 1,
		})
		if err != nil || retryRes.Replayed {
			t.Fatalf("fresh retry after orphan allow_retry failed: res=%+v err=%v", retryRes, err)
		}

		// 3) confirm_succeeded（正确摘要 CAS）：物化可见任务、存图并唯一结算 1 次
		recSucc, _ := svc.GetExecution(tidSucc)
		validSuccCond := &ResolutionCondition{
			RequireCondition:   true,
			MaintenanceEpoch:   svc.MaintenanceEpoch(),
			Source:             PendingSourceDedupFact,
			TaskID:             tidSucc,
			CallerKind:         recSucc.CallerKind,
			CallerID:           recSucc.CallerID,
			ExpectedFactDigest: recSucc.DedupFactDigest,
		}
		succOut, err := svc.ResolvePendingVerification(ctx, ResolvePendingInput{
			TaskID:           tidSucc,
			Action:           ResolutionConfirmSucceeded,
			UpstreamID:       "up-orph-succ",
			RecoveredOutputs: []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}},
			Condition:        validSuccCond,
		})
		if err != nil || succOut.Status != ExecStatusSucceeded || !succOut.UsageRecorded {
			t.Fatalf("orphan confirm_succeeded failed: rec=%+v err=%v", succOut, err)
		}
		if h.usageCount(t) != 2 {
			t.Fatalf("expected total usage=2 (1 retry + 1 confirm_succeeded), got %d", h.usageCount(t))
		}
		// 后续客户端重放命中已物化记录，0 新增调用、0 新增用量
		submitsBeforeReplay := submits.Load()
		replaySucc, err := svc.Execute(ctx, ExecuteRequest{
			CallerKind: CallerAPIKey, CallerID: "key-orphan", IdempotencyKey: "idem-orph-succ",
			Operation: OpGenerate, Model: "vivify-flux", Prompt: "prompt idem-orph-succ", N: 1,
		})
		if err != nil || !replaySucc.Replayed || submits.Load() != submitsBeforeReplay || h.usageCount(t) != 2 {
			t.Fatalf("replay after orphan confirm_succeeded failed: res=%+v err=%v submits=%d usage=%d", replaySucc, err, submits.Load(), h.usageCount(t))
		}
	})

	t.Run("memory_execution_store_symmetry", func(t *testing.T) {
		store, err := NewExecutionStore("")
		if err != nil {
			t.Fatal(err)
		}
		nowS := int64(1735344000)
		if err := store.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: "imgtask_mem_1", CallerKind: CallerAPIKey, CallerID: "k1", Operation: OpGenerate,
			ChannelID: "vivify", Model: "vivify-flux", RequestedCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveAcceptanceCheckpoint(ctx, "imgtask_mem_1", RecoveryMetadata{
			Version: RecoverySchemaVersion, Mode: RecoveryModeVivifyTask, Capability: RecoveryCapabilityPollTask,
			ExpectedCount: 1, TaskIDs: []string{"m-1"}, Complete: true,
		}, nowS+1); err != nil {
			t.Fatal(err)
		}
		rec, changed, err := store.TransitionToPendingWithRecovery(ctx, "imgtask_mem_1", "m-1", "disconnect", 1, 50, nowS+2, nil, nowS+2)
		if err != nil || !changed || rec.Version != 3 || rec.RecoveryNextAtS != nowS+2 {
			t.Fatalf("unexpected memory TransitionToPendingWithRecovery: rec=%+v changed=%v err=%v", rec, changed, err)
		}
		due, err := store.ClaimDueRecoveryTasks(ctx, nowS+2, 10)
		if err != nil || len(due) != 1 {
			t.Fatalf("ClaimDueRecoveryTasks = (%d, %v), want 1", len(due), err)
		}
		claimed, ok, err := store.ClaimExternalPollCAS(ctx, "imgtask_mem_1", rec.Version, *rec.Recovery, nowS+60, nowS+3)
		if err != nil || !ok || claimed.Version != rec.Version+1 {
			t.Fatalf("ClaimExternalPollCAS = (%+v, %v, %v)", claimed, ok, err)
		}
		// 错误版本 CAS 必须失败
		if _, ok2, err2 := store.TransitionToFailedConditional(ctx, "imgtask_mem_1", &ResolutionCondition{
			RequireCondition: true, Source: PendingSourceImageTask, TaskID: "imgtask_mem_1", ExpectedVersion: rec.Version,
		}, newServiceError(502, ErrCodeUpstreamError, ErrTypeServer, "fail"), "", 1, 50, nowS+4); err2 != nil || ok2 {
			t.Fatalf("expected stale version CAS failure, got ok=%v err=%v", ok2, err2)
		}
		// 正确版本 CAS 成功并清零 recovery_next_at_s
		failedRec, ok3, err3 := store.TransitionToFailedConditional(ctx, "imgtask_mem_1", &ResolutionCondition{
			RequireCondition: true, Source: PendingSourceImageTask, TaskID: "imgtask_mem_1", ExpectedVersion: claimed.Version,
		}, newServiceError(502, ErrCodeUpstreamError, ErrTypeServer, "confirmed"), "", 1, 50, nowS+5)
		if err3 != nil || !ok3 || failedRec.Status != ExecStatusFailed || failedRec.RecoveryNextAtS != 0 {
			t.Fatalf("expected conditional fail success, got rec=%+v ok=%v err=%v", failedRec, ok3, err3)
		}
	})
}

type p6FailingBlobStore struct {
	BlobStore
	err error
}

func (f p6FailingBlobStore) Save(rel string, data []byte) error { return f.err }
func (f p6FailingBlobStore) Get(rel string) ([]byte, error)     { return nil, f.err }

// blockingQueryLedger 用于测试 PauseAndDrain 对在途 ClaimDueRecoveryTasks / ListLocalRepairCandidates 的立即取消与等待排空。
type blockingQueryLedger struct {
	ExecutionLedger
	blockClaim bool
	blockSweep bool
	enteredCh  chan struct{}
	exitedCh   chan struct{}
	enterOnce  sync.Once
	exitOnce   sync.Once
	canceled   atomic.Bool
}

func (b *blockingQueryLedger) ClaimDueRecoveryTasks(ctx context.Context, nowUnix int64, limit int) ([]ExecutionRecord, error) {
	if b.blockClaim {
		b.enterOnce.Do(func() { close(b.enteredCh) })
		<-ctx.Done()
		b.canceled.Store(true)
		b.exitOnce.Do(func() { close(b.exitedCh) })
		return nil, ctx.Err()
	}
	return b.ExecutionLedger.ClaimDueRecoveryTasks(ctx, nowUnix, limit)
}

func (b *blockingQueryLedger) ListLocalRepairCandidates(ctx context.Context, staleSubmittingBeforeS int64, limit int) ([]ExecutionRecord, error) {
	if b.blockSweep {
		b.enterOnce.Do(func() { close(b.enteredCh) })
		<-ctx.Done()
		b.canceled.Store(true)
		b.exitOnce.Do(func() { close(b.exitedCh) })
		return nil, ctx.Err()
	}
	return b.ExecutionLedger.ListLocalRepairCandidates(ctx, staleSubmittingBeforeS, limit)
}

func TestOpsP6_Wave2ReviewDefectRegressions(t *testing.T) {
	ctx := context.Background()
	png1 := makeValidPNG(t, 12, 12, color.RGBA{R: 35, G: 135, B: 235, A: 255})
	png2 := makeValidPNG(t, 16, 16, color.RGBA{R: 235, G: 135, B: 35, A: 255})

	// 1. T1-C2: 已受理任务明确整单终态失败（0 输出）直返原错误码（非 502 pending）且 recovery_next_at_s=0；
	//    若本地图库已有产物或非 TerminalFailed 则仍保守转 pending_verification。
	t.Run("T1_C2_terminal_failed_after_accept_returns_original_code_and_zero_schedule", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-c2")})
		var mode atomic.Int32
		exec := ChannelExecutorFunc(func(callCtx context.Context, req ProviderRequest) (ProviderOutput, error) {
			if err := req.OnAccepted(callCtx, AcceptanceReport{
				ChannelID:       "vivify",
				LineID:          "vivify",
				Mode:            RecoveryModeVivifyTask,
				ExpectedCount:   1,
				TaskIDs:         []string{"viv-c2-" + req.TaskID},
				Complete:        true,
				ProviderBaseURL: "https://vivify.local",
			}); err != nil {
				t.Fatalf("OnAccepted: %v", err)
			}
			switch mode.Load() {
			case 0:
				return ProviderOutput{}, &ProviderError{
					FeedbackKind:   policy.FeedbackExplicitReject,
					Stage:          StagePoll,
					StatusCode:     http.StatusBadRequest,
					Code:           "content_policy_violation",
					Message:        "prompt blocked by content policy",
					TerminalFailed: true,
					UpstreamID:     "viv-c2-term",
				}
			case 1:
				// 预先向图库写入该任务产物，验证有图产物时即使 TerminalFailed=true 也不得误判 failed
				valid1, _ := ValidateImageBytes(png1, DefaultMaxOutputSingleImageBytes, DefaultMaxImageDimension, DefaultMaxImagePixels)
				rel := "2026/12/28/" + req.TaskID + "-0.png"
				_ = h.blobs.Save(rel, png1)
				_ = h.catalog.Upsert(buildGalleryMediaMetadata(rel, valid1, CallerAPIKey, "key-c2", "vivify", "vivify", "vivify-flux", OpGenerate, req.TraceID, req.TaskID, "viv-c2-gal", 0, "", h.clock.Now()))
				return ProviderOutput{}, &ProviderError{
					FeedbackKind:   policy.FeedbackExplicitReject,
					Stage:          StagePoll,
					StatusCode:     http.StatusBadRequest,
					Code:           "content_policy_violation",
					Message:        "conflicting terminal fail after gallery write",
					TerminalFailed: true,
					UpstreamID:     "viv-c2-gal",
				}
			default:
				// 非终态下游 429 限流（TerminalFailed=false）仍须转 pending_verification
				return ProviderOutput{}, &ProviderError{
					FeedbackKind: policy.FeedbackRateLimited,
					Stage:        StagePoll,
					StatusCode:   http.StatusTooManyRequests,
					Code:         ErrCodeRateLimitExceeded,
					Message:      "rate limited while polling",
					RetryAfter:   30 * time.Second,
					Accepted:     true,
					UpstreamID:   "viv-c2-429",
				}
			}
		})
		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, nil)
		svc, worker := newP6ServiceAndWorker(t, h, nil, exec, up, nil)

		// 子场景 A：明确整单终态失败 -> 400 content_policy_violation + status=failed + recovery_next_at_s=0
		mode.Store(0)
		_, err := svc.Execute(ctx, ExecuteRequest{
			CallerKind: CallerAPIKey, CallerID: "key-c2", IdempotencyKey: "idem-c2-term",
			Operation: OpGenerate, Model: "vivify-flux", Prompt: "blocked prompt", N: 1,
		})
		assertServiceErr(t, err, http.StatusBadRequest, "content_policy_violation")
		failedList := h.execStore.ListByStatus(ExecStatusFailed)
		if len(failedList) != 1 || failedList[0].RecoveryNextAtS != 0 || failedList[0].ErrorHTTPStatus != http.StatusBadRequest || failedList[0].ErrorCode != "content_policy_violation" {
			t.Fatalf("expected 1 failed record with recovery_next_at_s=0 and 400/content_policy_violation, got %+v", failedList)
		}
		if len(svc.ListPendingVerifications()) != 0 {
			t.Fatalf("expected 0 pending records after confirmed terminal fail")
		}
		if _, rErr := worker.RunOnceForTest(ctx); rErr != nil || up.pollCalls.Load() != 0 {
			t.Fatalf("expected 0 upstream polls after confirmed terminal fail: err=%v polls=%d", rErr, up.pollCalls.Load())
		}

		// 子场景 B：本地图库已有产物时即使 TerminalFailed=true 也保守转 pending_verification
		mode.Store(1)
		_, err = svc.Execute(ctx, ExecuteRequest{
			CallerKind: CallerAPIKey, CallerID: "key-c2", IdempotencyKey: "idem-c2-gallery-guard",
			Operation: OpGenerate, Model: "vivify-flux", Prompt: "gallery conflict guard", N: 1,
		})
		assertServiceErr(t, err, http.StatusBadRequest, ErrCodeVerificationPending)
		if pending := svc.ListPendingVerifications(); len(pending) != 1 {
			t.Fatalf("expected 1 pending record when gallery already has artifact, got %d", len(pending))
		}

		// 子场景 C：已受理后下游 429 限流（非 TerminalFailed）仍强制转 pending_verification
		mode.Store(2)
		_, err = svc.Execute(ctx, ExecuteRequest{
			CallerKind: CallerAPIKey, CallerID: "key-c2", IdempotencyKey: "idem-c2-429",
			Operation: OpGenerate, Model: "vivify-flux", Prompt: "poll 429 after accept", N: 1,
		})
		assertServiceErr(t, err, http.StatusTooManyRequests, ErrCodeVerificationPending)
		if pending := svc.ListPendingVerifications(); len(pending) != 2 {
			t.Fatalf("expected 2 pending records total, got %d", len(pending))
		}
	})

	// 2. T1-W1: igly 多图第 2 槽检查点写库短暂失败后，TransitionToPendingWithRecovery 靠内存检查点合并升级并完整恢复。
	t.Run("T1_W1_igly_multi_slot2_checkpoint_write_fail_recovers_from_memory_prefix_upgrade", func(t *testing.T) {
		// 单元测试 mergeRecoveryOnPending 严格前缀门禁：非前缀 incoming 绝不可覆盖既有 TaskIDs
		existingPartial := &RecoveryMetadata{
			Version:       RecoverySchemaVersion,
			Mode:          RecoveryModeIglyQueued,
			Capability:    RecoveryCapabilityPollTask,
			ExpectedCount: 2,
			TaskIDs:       []string{"job-1"},
			Complete:      false,
		}
		badPrefixIncoming := &RecoveryMetadata{
			Version:       RecoverySchemaVersion,
			Mode:          RecoveryModeIglyQueued,
			Capability:    RecoveryCapabilityPollTask,
			ExpectedCount: 2,
			TaskIDs:       []string{"job-WRONG", "job-2"},
			Complete:      true,
		}
		mergedBad, nextBad := mergeRecoveryOnPending(existingPartial, badPrefixIncoming, 1000, 1000)
		if mergedBad.CanAutoPollUpstream() || nextBad != 0 || len(mergedBad.TaskIDs) != 1 || mergedBad.TaskIDs[0] != "job-1" {
			t.Fatalf("non-prefix incoming must not overwrite existing checkpoint: merged=%+v next=%d", mergedBad, nextBad)
		}

		// 端到端回归：igly 2 图，第 1 槽检查点写库成功，第 2 槽写库短暂失败，随后轮询断连 -> 靠内存检查点升级并自动找回 2 张图！
		iglyAcc := map[string]any{
			"id":            "acc-igly-w1",
			"source_type":   "igly",
			"channel_id":    "igly",
			"user_id":       "uid-igly-w1",
			"session_token": "sess-igly-w1",
			"status":        accounts.StatusNormal,
			"quota":         100,
		}
		h := newP6SQLHarness(t, []map[string]any{iglyAcc})
		faultLedger := &faultInjectingLedger{ExecutionLedger: h.execStore}
		faultLedger.failAcceptOnCall.Store(2) // 第 2 次 SaveAcceptanceCheckpoint 注入短暂 DB 失败

		exec := ChannelExecutorFunc(func(callCtx context.Context, req ProviderRequest) (ProviderOutput, error) {
			// 第 1 槽受理写库成功
			if err := req.OnAccepted(callCtx, AcceptanceReport{
				ChannelID:       "igly",
				LineID:          "igly",
				Mode:            RecoveryModeIglyQueued,
				ExpectedCount:   2,
				TaskIDs:         []string{"igly-slot-1"},
				Complete:        false,
				ProviderBaseURL: "https://igly.local",
			}); err != nil {
				t.Fatalf("slot 1 OnAccepted unexpected err: %v", err)
			}
			// 第 2 槽受理写库触发注入故障（容错继续，内存 lastAcceptedMeta 已保留完整 2 槽）
			if err := req.OnAccepted(callCtx, AcceptanceReport{
				ChannelID:       "igly",
				LineID:          "igly",
				Mode:            RecoveryModeIglyQueued,
				ExpectedCount:   2,
				TaskIDs:         []string{"igly-slot-1", "igly-slot-2"},
				Complete:        true,
				ProviderBaseURL: "https://igly.local",
			}); err == nil {
				t.Fatal("expected injected SaveAcceptanceCheckpoint failure on slot 2")
			}
			// 确认此时 DB 里仍仅有不完整的第 1 槽检查点
			mid, ok := h.execStore.Get(req.TaskID)
			if !ok || mid.Recovery == nil || mid.Recovery.Complete || len(mid.Recovery.TaskIDs) != 1 {
				t.Fatalf("expected DB to have incomplete slot-1 checkpoint before pending transition, got %+v", mid)
			}
			// 轮询阶段断连
			return ProviderOutput{}, &ProviderError{
				Stage:               StagePoll,
				StatusCode:          http.StatusBadGateway,
				Accepted:            true,
				UncertainAcceptance: true,
				UpstreamID:          "igly-slot-1,igly-slot-2",
				Err:                 ErrUncertainUpstreamAcceptance,
			}
		})

		up := newFakeUpstreamRecovery(map[string]string{"igly": "https://igly.local"}, func(pollCtx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			if req.Mode != RecoveryModeIglyQueued || req.ExpectedCount != 2 || len(req.TaskIDs) != 2 || req.TaskIDs[0] != "igly-slot-1" || req.TaskIDs[1] != "igly-slot-2" {
				t.Fatalf("unexpected igly recovery query: %+v", req)
			}
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}, {Bytes: png2, ContentType: "image/png"}},
				UpstreamID: "term-1,term-2",
			}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, faultLedger, exec, up, nil)

		_, execErr := svc.Execute(ctx, ExecuteRequest{
			CallerKind: CallerAPIKey, CallerID: "key-w1", IdempotencyKey: "idem-w1-igly-2",
			Operation: OpGenerate, Model: "igly-sd", Prompt: "two queued slots", N: 2,
		})
		assertServiceErr(t, execErr, http.StatusBadGateway, ErrCodeVerificationPending)

		pending := svc.ListPendingVerifications()
		if len(pending) != 1 {
			t.Fatalf("expected 1 pending igly task, got %d", len(pending))
		}
		if pending[0].Recovery == nil || !pending[0].Recovery.Complete || !pending[0].Recovery.CanAutoPollUpstream() ||
			len(pending[0].Recovery.TaskIDs) != 2 || pending[0].Recovery.TaskIDs[0] != "igly-slot-1" || pending[0].Recovery.TaskIDs[1] != "igly-slot-2" ||
			pending[0].RecoveryNextAtS <= 0 {
			t.Fatalf("expected merged complete checkpoint in DB, got %+v", pending[0])
		}

		// 后台恢复应成功拉回全部 2 张图并唯一结算
		if _, runErr := worker.RunOnceForTest(ctx); runErr != nil {
			t.Fatalf("RunOnceForTest: %v", runErr)
		}
		finalRec, ok := svc.GetExecution(pending[0].TaskID)
		if !ok || finalRec.Status != ExecStatusSucceeded || finalRec.SucceededCount != 2 || !finalRec.UsageRecorded {
			t.Fatalf("expected full 2-image recovery succeeded, got ok=%v rec=%+v", ok, finalRec)
		}
		if up.pollCalls.Load() != 1 || h.usageCount(t) != 1 {
			t.Fatalf("polls=%d usage=%d, want 1/1", up.pollCalls.Load(), h.usageCount(t))
		}
	})

	// 3. T1-W3: PauseAndDrain 立即取消并等待 runLoop 在途 ClaimDueRecoveryTasks 与 ListLocalRepairCandidates 退出；
	//    同时 RunOnceForTest 尊重外部 ctx 且并发调用不死锁。
	t.Run("T1_W3_pause_and_drain_cancels_and_waits_for_in_flight_dispatch_db_queries", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			blockClaim bool
			blockSweep bool
		}{
			{name: "claim_due_recovery_tasks", blockClaim: true},
			{name: "list_local_repair_candidates", blockSweep: true},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-w3")})
				blk := &blockingQueryLedger{
					ExecutionLedger: h.execStore,
					blockClaim:      tc.blockClaim,
					blockSweep:      tc.blockSweep,
					enteredCh:       make(chan struct{}),
					exitedCh:        make(chan struct{}),
				}
				_, worker := newP6ServiceAndWorker(t, h, blk, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
					return ProviderOutput{}, nil
				}), nil, func(cfg *ImageRecoveryWorkerConfig) {
					cfg.TickInterval = 10 * time.Millisecond
					cfg.SweepInterval = 10 * time.Millisecond
				})

				runCtx, cancelRun := context.WithCancel(ctx)
				defer cancelRun()
				worker.Start(runCtx)

				select {
				case <-blk.enteredCh:
				case <-time.After(3 * time.Second):
					t.Fatalf("%s: timed out waiting for dispatchWave DB query to enter", tc.name)
				}

				drainCtx, cancelDrain := context.WithTimeout(ctx, 3*time.Second)
				defer cancelDrain()
				if err := worker.PauseAndDrain(drainCtx); err != nil {
					t.Fatalf("%s: PauseAndDrain failed: %v", tc.name, err)
				}
				if !blk.canceled.Load() {
					t.Fatalf("%s: PauseAndDrain must cancel in-flight DB query context immediately", tc.name)
				}
				select {
				case <-blk.exitedCh:
				default:
					t.Fatalf("%s: PauseAndDrain returned before in-flight DB query exited", tc.name)
				}

				stopCtx, cancelStop := context.WithTimeout(ctx, 3*time.Second)
				defer cancelStop()
				if err := worker.Stop(stopCtx); err != nil {
					t.Fatalf("%s: Stop failed: %v", tc.name, err)
				}
			})
		}

		// 验证 RunOnceForTest 尊重外部已取消 ctx，且并发两个 RunOnceForTest 不死锁。
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-w3-ro")})
		_, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, nil
		}), nil, nil)

		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := worker.RunOnceForTest(canceledCtx); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected RunOnceForTest to respect canceled ctx, got err=%v", err)
		}

		var wg sync.WaitGroup
		wg.Add(2)
		for i := 0; i < 2; i++ {
			go func() {
				defer wg.Done()
				_, _ = worker.RunOnceForTest(ctx)
			}()
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("concurrent RunOnceForTest deadlocked")
		}
	})

	// 4. T1-W4: ComputeAccountSubjectHash 稳定主体优先（Vivify 轮换 session_token 不误判换号）、
	//    空主体 fail-closed 返回 "" 被拒外查、空 ProviderBaseURLHash fail-closed 禁外查。
	t.Run("T1_W4_account_subject_hash_rotation_and_fail_closed_gates", func(t *testing.T) {
		// 4.1 稳定主体不变，session_token 正常轮换 -> 哈希不变
		hBefore := ComputeAccountSubjectHash("vivify", "acc-rot", map[string]any{
			"user_id":       "uid-stable-1",
			"email":         "stable@example.com",
			"session_token": "sess-old-token",
		})
		hAfter := ComputeAccountSubjectHash("vivify", "acc-rot", map[string]any{
			"user_id":       "uid-stable-1",
			"email":         "stable@example.com",
			"session_token": "sess-rotated-new-token",
		})
		if hBefore == "" || hBefore != hAfter {
			t.Fatalf("session_token rotation with unchanged user_id/email must preserve subject hash: before=%q after=%q", hBefore, hAfter)
		}

		// 4.2 无稳定主体时仅回退渠道允许的凭据；全空（或 chatgpt 仅 access_token）fail-closed 返回 ""
		if got := ComputeAccountSubjectHash("vivify", "acc-empty", nil); got != "" {
			t.Fatalf("nil providerView must return empty hash, got %q", got)
		}
		if got := ComputeAccountSubjectHash("vivify", "acc-empty", map[string]any{"status": "正常"}); got != "" {
			t.Fatalf("non-identifying providerView must return empty hash, got %q", got)
		}
		if got := ComputeAccountSubjectHash("chatgpt", "acc-cg", map[string]any{"access_token": "short-lived-jwt"}); got != "" {
			t.Fatalf("chatgpt access_token only must return empty hash, got %q", got)
		}
		if got := ComputeAccountSubjectHash("chatgpt", "acc-cg", map[string]any{"refresh_token": "rt-1"}); got == "" {
			t.Fatal("chatgpt refresh_token fallback must produce non-empty hash")
		}
		if got := ComputeAccountSubjectHash("vivify", "acc-v-fb", map[string]any{"session_token": "sess-1"}); got == "" {
			t.Fatal("vivify session_token fallback must produce non-empty hash")
		}

		// 4.3 端到端验证：
		// - 任务 A：Vivify 账号 user_id 不变仅轮换 session_token -> 正常外查并恢复成功！
		// - 任务 B：账号 providerView 无稳定主体也无凭据 -> fail-closed 禁外查（account_subject_changed / unverifiable），0 外查！
		// - 任务 C：RecoveryMetadata.ProviderBaseURLHash 为空 -> fail-closed 禁外查（provider_base_url_unverifiable），0 外查！
		accRotate := map[string]any{
			"id":            "acc-w4-rotate",
			"source_type":   "vivify",
			"channel_id":    "vivify",
			"user_id":       "uid-w4-stable",
			"email":         "w4@example.com",
			"session_token": "sess-AFTER-ROTATION",
			"status":        accounts.StatusNormal,
			"quota":         100,
		}
		accNoSubject := map[string]any{
			"id":           "acc-w4-nosubj",
			"source_type":  "vivify",
			"channel_id":   "vivify",
			"access_token": "non-vivify-only-token",
			"status":       accounts.StatusNormal,
			"quota":        100,
		}
		accNoBaseURL := testVivifyAccount("acc-w4-nobase")
		h := newP6SQLHarness(t, []map[string]any{accRotate, accNoSubject, accNoBaseURL})
		nowS := h.clock.Now().Unix()

		seedPending := func(tid, accID, baseHash, subHash string) {
			_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
				TaskID: tid, CallerKind: CallerAPIKey, CallerID: "key-w4", Operation: OpGenerate,
				ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: accID,
				RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
			})
			_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, tid, "viv-"+tid, "timeout", 1, 50, nowS, &RecoveryMetadata{
				Version:             RecoverySchemaVersion,
				Mode:                RecoveryModeVivifyTask,
				Capability:          RecoveryCapabilityPollTask,
				ProviderBaseURLHash: baseHash,
				AccountSubjectHash:  subHash,
				ExpectedCount:       1,
				TaskIDs:             []string{"viv-" + tid},
				Complete:            true,
				MaxExternalAttempts: 4,
				DeadlineAtS:         nowS + 1800,
			}, nowS)
		}

		// 任务 A：记录轮换前 session_token 的哈希（因 user_id/email 存在，与轮换后完全一致）
		oldHashA := ComputeAccountSubjectHash("vivify", "acc-w4-rotate", map[string]any{
			"user_id":       "uid-w4-stable",
			"email":         "w4@example.com",
			"session_token": "sess-BEFORE-ROTATION",
		})
		seedPending("imgtask_w4_rotate_ok", "acc-w4-rotate", ComputeProviderBaseURLHash("https://vivify.local"), oldHashA)

		// 任务 B：账号 providerView 为空主体 -> curSubHash == "" -> fail-closed 拒外查
		seedPending("imgtask_w4_empty_view", "acc-w4-nosubj", ComputeProviderBaseURLHash("https://vivify.local"), "some-prior-hash")

		// 任务 C：ProviderBaseURLHash 为空 -> fail-closed 禁外查 provider_base_url_unverifiable
		snapNoBase, _ := h.pool.GetAccount("acc-w4-nobase")
		seedPending("imgtask_w4_empty_base", "acc-w4-nobase", "", ComputeAccountSubjectHash("vivify", "acc-w4-nobase", accountSubjectView(snapNoBase)))

		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(pollCtx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			if req.AccountID != "acc-w4-rotate" {
				t.Fatalf("unexpected upstream poll for gated account %q", req.AccountID)
			}
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}},
				UpstreamID: req.TaskIDs[0],
			}, nil
		})
		svc, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, nil
		}), up, nil)

		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatalf("RunOnceForTest: %v", err)
		}
		if up.pollCalls.Load() != 1 {
			t.Fatalf("expected exactly 1 upstream poll (only rotated-session account), got %d", up.pollCalls.Load())
		}
		recA, _ := svc.GetExecution("imgtask_w4_rotate_ok")
		if recA.Status != ExecStatusSucceeded || !recA.UsageRecorded {
			t.Fatalf("rotated session_token with stable user_id/email must recover cleanly: %+v", recA)
		}
		recB, _ := svc.GetExecution("imgtask_w4_empty_view")
		if !recB.Recovery.ExternalDisabled || recB.RecoveryNextAtS != 0 || recB.Recovery.ReasonCode != "account_subject_unverifiable" {
			t.Fatalf("unverifiable providerView must fail-closed with account_subject_unverifiable: %+v", recB.Recovery)
		}
		recC, _ := svc.GetExecution("imgtask_w4_empty_base")
		if !recC.Recovery.ExternalDisabled || recC.RecoveryNextAtS != 0 || recC.Recovery.ReasonCode != "provider_base_url_unverifiable" {
			t.Fatalf("empty ProviderBaseURLHash must fail-closed with provider_base_url_unverifiable: %+v", recC.Recovery)
		}
	})

	// 5. T1-N2: rateLease.Release() 紧随 PollAcceptedTask 返回即释放，不拖延到图库落盘与结算之后。
	t.Run("T1_N2_rate_lease_released_immediately_after_poll", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-n2")})
		accSnap, _ := h.pool.GetAccount("acc-n2")
		nowS := h.clock.Now().Unix()

		taskID := "imgtask_n2_rate_release"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskID, CallerKind: CallerAPIKey, CallerID: "key-n2", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-n2",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskID, "viv-n2", "timeout", 1, 50, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-n2", accountSubjectView(accSnap)),
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-n2"},
			Complete:            true,
			MaxExternalAttempts: 3,
			DeadlineAtS:         nowS + 1800,
		}, nowS)

		budget := policy.NewRateBudget(policy.RateBudgetConfig{
			PerSec:   1,
			Capacity: 2,
			Now:      h.clock.Now,
		})
		t.Cleanup(budget.Close)

		var inUseDuringPoll atomic.Int32
		var inUseBeforeCommit atomic.Int32
		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(pollCtx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			inUseDuringPoll.Store(int32(budget.InUse("vivify", circuitResourceKey("vivify"))))
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}},
				UpstreamID: "viv-n2",
			}, nil
		})
		_, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{}, nil
		}), up, func(cfg *ImageRecoveryWorkerConfig) {
			cfg.RateBudget = budget
		})
		worker.beforeCommitOutcomeHook = func(tid string, _ UpstreamRecoveryPollStatus) {
			if tid == taskID {
				inUseBeforeCommit.Store(int32(budget.InUse("vivify", circuitResourceKey("vivify"))))
			}
		}

		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatalf("RunOnceForTest: %v", err)
		}
		if inUseDuringPoll.Load() != 1 {
			t.Fatalf("expected rateBudget InUse=1 during PollAcceptedTask, got %d", inUseDuringPoll.Load())
		}
		if inUseBeforeCommit.Load() != 0 {
			t.Fatalf("expected rateLease released immediately after PollAcceptedTask (InUse=0 before commit), got %d", inUseBeforeCommit.Load())
		}
	})

	// 6. T1-N3: RecoverOnStartup 在 submitting/pending_verification 循环内先调用 ReconcileIfDedupSettled 再查图库，
	//    避免对已结算记录触发不必要本地/远端图库回读。
	t.Run("T1_N3_recover_on_startup_reconciles_dedup_settled_before_gallery_lookup", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-n3")})
		nowS := h.clock.Now().Unix()

		taskID := "imgtask_n3_settled_first"
		if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskID, CallerKind: CallerAPIKey, CallerID: "key-n3", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-n3",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		}); err != nil {
			t.Fatal(err)
		}
		// 直接在 jm_dedup_facts 标记 usage_settled=true（模拟覆盖恢复/并发已结算），但 jm_image_tasks 仍为 submitting
		if err := h.sqlStore.DB().Model(&storage.DedupFactRow{}).
			Where("task_id = ?", taskID).
			Updates(map[string]any{"status": string(ExecStatusSucceeded), "usage_settled": true}).Error; err != nil {
			t.Fatal(err)
		}

		// 注入一旦访问图库即报错的 catalog，证明 RecoverOnStartup 先调 ReconcileIfDedupSettled 绝不触发图库查询！
		svc, err := NewImageService(ImageServiceConfig{
			ExecutionLedger: h.execStore,
			ResolveModel:    testVivifyAndIglyModelResolver(),
			Executor:        ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }),
			Pool:            h.pool,
			Gallery:         Gallery{Blobs: h.blobs, Catalog: &failingTaskCatalog{Catalog: h.catalog, failErr: errors.New("must not query gallery for dedup-settled task")}},
			Now:             h.clock.Now,
		})
		if err != nil {
			t.Fatalf("NewImageService: %v", err)
		}

		if _, err := svc.RecoverOnStartup(ctx); err != nil {
			t.Fatalf("RecoverOnStartup failed (unexpected gallery read on settled task): %v", err)
		}
		rec, ok := svc.GetExecution(taskID)
		if !ok || rec.Status != ExecStatusSucceeded || !rec.UsageRecorded || rec.RecoveryNextAtS != 0 {
			t.Fatalf("expected reconciled succeeded record, got ok=%v rec=%+v", ok, rec)
		}
	})
}

// failingReadBlobStore 包装 BlobStore 以对指定相对路径返回非 ErrNotExist 的底层 I/O 读错。
type failingReadBlobStore struct {
	BlobStore
	readErr error
}

func (f *failingReadBlobStore) Get(rel string) ([]byte, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.BlobStore.Get(rel)
}

// blockingRemoteStorageClient 用于确定性验证 PauseAndDrain 对慢 WebDAV Get/Put 的即时取消。
type blockingRemoteStorageClient struct {
	onGetEnter chan struct{}
	onGetDone  chan error
	onPutEnter chan struct{}
	onPutDone  chan error
}

func (c *blockingRemoteStorageClient) TestConnection(context.Context, RemoteNode) (RemoteTestResult, error) {
	return RemoteTestResult{OK: true}, nil
}

func (c *blockingRemoteStorageClient) Put(ctx context.Context, _ RemoteNode, _ string, _ []byte, _ string) error {
	if c.onPutEnter != nil {
		select {
		case c.onPutEnter <- struct{}{}:
		default:
		}
	}
	<-ctx.Done()
	if c.onPutDone != nil {
		select {
		case c.onPutDone <- ctx.Err():
		default:
		}
	}
	return ctx.Err()
}

func (c *blockingRemoteStorageClient) Head(context.Context, RemoteNode, string) (RemoteObjectInfo, bool, error) {
	return RemoteObjectInfo{}, false, nil
}

func (c *blockingRemoteStorageClient) Get(ctx context.Context, _ RemoteNode, _ string, _ int64) ([]byte, RemoteObjectInfo, error) {
	if c.onGetEnter != nil {
		select {
		case c.onGetEnter <- struct{}{}:
		default:
		}
	}
	<-ctx.Done()
	if c.onGetDone != nil {
		select {
		case c.onGetDone <- ctx.Err():
		default:
		}
	}
	return nil, RemoteObjectInfo{}, ctx.Err()
}

func (c *blockingRemoteStorageClient) VerifyIntegrity(context.Context, RemoteNode, string, int64, string) (RemoteVerifyResult, error) {
	return RemoteVerifyResult{Matched: true, Exists: true}, nil
}

func (c *blockingRemoteStorageClient) Delete(context.Context, RemoteNode, string) (bool, error) {
	return true, nil
}

// TestOpsP6_WaveB_ReviewFixes 回归验证 Track B 全部 1 Critical + 6 Warning + 5 Nit 修复项。
func TestOpsP6_WaveB_ReviewFixes(t *testing.T) {
	ctx := context.Background()
	png1 := makeValidPNG(t, 8, 8, color.RGBA{R: 40, G: 120, B: 220, A: 255})

	// 1. B-C1: ReplicaManager 返回 ErrImageUnavailable 时：
	//    - inspectTaskGallery 归类为 galleryInspectPartial ("gallery_blob_missing")，绝非 empty 也非 err；
	//    - verifySafeForNegativeResolution 返回 409（而非 503），且绝不误删图库记录；
	//    - RecoverOnStartup 绝不中断启动（submitting 仍转 pending_verification，pending_verification 保留）；
	//    - 底层非 DB 临时副本读错时 RecoverOnStartup 告警并继续且触发 notifyLocalRepair。
	t.Run("B_C1_err_image_unavailable_and_startup_nonfatal_gallery_read_error", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-bc1")})
		nowS := h.clock.Now().Unix()

		stagingDir := filepath.Join(t.TempDir(), "staging")
		stagingBlobs, err := NewLazyLocalBlobStore(stagingDir)
		if err != nil {
			t.Fatalf("NewLazyLocalBlobStore staging: %v", err)
		}
		replicaMgr, err := NewReplicaManager(ReplicaManagerConfig{
			SQLStore: h.sqlStore,
			Catalog:  h.catalog,
			Blobs:    h.blobs,
			Staging:  stagingBlobs,
			StorageConfig: func() config.ImageStorageConfig {
				return config.ImageStorageConfig{
					Enabled:       true,
					Mode:          config.ImageStorageModeWebDAV,
					DefaultNodeID: "node-disabled",
					Nodes: []config.WebDAVNodeConfig{
						{ID: "node-disabled", Name: "Disabled", URL: "https://dav.invalid", Enabled: false},
					},
				}
			},
			Now: h.clock.Now,
		})
		if err != nil {
			t.Fatalf("NewReplicaManager: %v", err)
		}

		// 1a. 写入一条仅标记 webdav 可用但绑定节点已禁用（ReadAuthorizedOriginal 必返 ErrImageUnavailable）的图库元数据
		subTaskID := "imgtask_bc1_sub_unavail"
		pendTaskID := "imgtask_bc1_pend_unavail"
		for _, tc := range []struct {
			id      string
			rel     string
			pending bool
		}{
			{id: subTaskID, rel: "2026/12/28/bc1_sub.png", pending: false},
			{id: pendTaskID, rel: "2026/12/28/bc1_pend.png", pending: true},
		} {
			if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
				TaskID: tc.id, CallerKind: CallerAPIKey, CallerID: "key-bc1", Operation: OpGenerate,
				ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-bc1",
				RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
			}); err != nil {
				t.Fatalf("SaveSubmitting %s: %v", tc.id, err)
			}
			if tc.pending {
				if _, _, err := h.execStore.TransitionToPendingWithRecovery(ctx, tc.id, "viv-bc1", "timeout", 1, 50, nowS, nil, 0); err != nil {
					t.Fatalf("TransitionToPending %s: %v", tc.id, err)
				}
			}
			w8, h8 := 8, 8
			if err := h.catalog.Upsert(MediaMetadata{
				Rel:           tc.rel,
				Filename:      filepath.Base(tc.rel),
				MTime:         nowS,
				Size:          int64(len(png1)),
				Width:         &w8,
				Height:        &h8,
				TaskID:        tc.id,
				ChannelID:     "vivify",
				Storage:       config.ImageStorageModeWebDAV,
				Local:         false,
				WebDAV:        true,
				WebDAVNodeID:  "node-disabled",
				ReplicaStatus: ReplicaStatusSynced,
				Extra:         map[string]any{"api_key_id": "key-bc1", "caller_kind": string(CallerAPIKey), "task_id": tc.id, "image_index": 0, "channel": "vivify"},
			}); err != nil {
				t.Fatalf("catalog.Upsert %s: %v", tc.id, err)
			}
		}

		svc, err := NewImageService(ImageServiceConfig{
			ExecutionLedger: h.execStore,
			ResolveModel:    testVivifyAndIglyModelResolver(),
			Executor:        ChannelExecutorFunc(func(context.Context, ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }),
			Pool:            h.pool,
			Gallery:         Gallery{Blobs: h.blobs, Catalog: h.catalog, Replicas: replicaMgr},
			ReplicaManager:  replicaMgr,
			Now:             h.clock.Now,
		})
		if err != nil {
			t.Fatalf("NewImageService: %v", err)
		}

		// 验证 inspectTaskGallery 将 ErrImageUnavailable 归类为 galleryInspectPartial ("gallery_blob_missing")
		pendRec, ok := svc.GetExecution(pendTaskID)
		if !ok {
			t.Fatalf("missing %s", pendTaskID)
		}
		insp, inspErr := svc.inspectTaskGallery(ctx, pendRec)
		if inspErr != nil || insp.State != galleryInspectPartial || insp.ReasonCode != "gallery_blob_missing" {
			t.Fatalf("expected galleryInspectPartial(gallery_blob_missing), got insp=%+v err=%v", insp, inspErr)
		}

		// 验证 verifySafeForNegativeResolution（confirm_failed / allow_retry）返回 409 而非 503，且不误删记录！
		for _, act := range []PendingResolutionAction{ResolutionConfirmFailed, ResolutionAllowRetry} {
			_, resErr := svc.ResolvePendingVerification(ctx, ResolvePendingInput{
				TaskID: pendTaskID,
				Action: act,
				Reason: "test negative resolution",
				Condition: &ResolutionCondition{
					RequireCondition: true,
					MaintenanceEpoch: svc.MaintenanceEpoch(),
					Source:           PendingSourceImageTask,
					TaskID:           pendTaskID,
					CallerKind:       CallerAPIKey,
					CallerID:         "key-bc1",
					ExpectedVersion:  pendRec.Version,
				},
			})
			var svcErr *ServiceError
			if !errors.As(resErr, &svcErr) || svcErr.HTTPStatus != http.StatusConflict || svcErr.Code != ErrCodeTaskStateConflict {
				t.Fatalf("action=%s expected 409 task_state_conflict (not 503), got %v", act, resErr)
			}
		}
		if len(h.catalog.All()) != 2 {
			t.Fatalf("gallery metadata must remain intact, got %d items", len(h.catalog.All()))
		}

		// 验证 RecoverOnStartup 绝不因 ErrImageUnavailable 中断启动：submitting 正常转 pending_verification！
		summary, recErr := svc.RecoverOnStartup(ctx)
		if recErr != nil {
			t.Fatalf("RecoverOnStartup must not fail on ErrImageUnavailable: %v", recErr)
		}
		if summary.TransitionedToPending != 1 {
			t.Fatalf("expected TransitionedToPending=1, got %+v", summary)
		}
		subAfter, _ := svc.GetExecution(subTaskID)
		pendAfter, _ := svc.GetExecution(pendTaskID)
		if subAfter.Status != ExecStatusPendingVerification || pendAfter.Status != ExecStatusPendingVerification {
			t.Fatalf("expected both pending_verification, got sub=%s pend=%s", subAfter.Status, pendAfter.Status)
		}

		// 1b. 非数据库致命临时底层副本/块读错：RecoverOnStartup 告警并继续，submitting 转 pending 且触发 notifyLocalRepair！
		subIOID := "imgtask_bc1_sub_ioerr"
		pendIOID := "imgtask_bc1_pend_ioerr"
		for _, tc := range []struct {
			id      string
			rel     string
			pending bool
		}{
			{id: subIOID, rel: "2026/12/28/bc1_sub_io.png", pending: false},
			{id: pendIOID, rel: "2026/12/28/bc1_pend_io.png", pending: true},
		} {
			if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
				TaskID: tc.id, CallerKind: CallerAPIKey, CallerID: "key-bc1", Operation: OpGenerate,
				ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-bc1",
				RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
			}); err != nil {
				t.Fatal(err)
			}
			if tc.pending {
				if _, _, err := h.execStore.TransitionToPendingWithRecovery(ctx, tc.id, "viv-io", "timeout", 1, 50, nowS, nil, 0); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.catalog.Upsert(MediaMetadata{
				Rel:       tc.rel,
				Filename:  filepath.Base(tc.rel),
				MTime:     nowS,
				TaskID:    tc.id,
				ChannelID: "vivify",
				Local:     true,
				Extra:     map[string]any{"api_key_id": "key-bc1", "caller_kind": string(CallerAPIKey), "task_id": tc.id, "image_index": 0, "channel": "vivify"},
			}); err != nil {
				t.Fatal(err)
			}
		}

		var notifiedMu sync.Mutex
		notified := map[string]int{}
		ioSvc, err := NewImageService(ImageServiceConfig{
			ExecutionLedger: h.execStore,
			ResolveModel:    testVivifyAndIglyModelResolver(),
			Executor:        ChannelExecutorFunc(func(context.Context, ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }),
			Pool:            h.pool,
			Gallery:         Gallery{Blobs: &failingReadBlobStore{BlobStore: h.blobs, readErr: errors.New("transient webdav/disk read timeout")}, Catalog: h.catalog},
			Now:             h.clock.Now,
			OnLocalRepairNeeded: func(tid string) {
				notifiedMu.Lock()
				notified[tid]++
				notifiedMu.Unlock()
			},
		})
		if err != nil {
			t.Fatalf("NewImageService ioSvc: %v", err)
		}
		summaryIO, errIO := ioSvc.RecoverOnStartup(ctx)
		if errIO != nil {
			t.Fatalf("RecoverOnStartup must not abort on transient non-DB replica read error: %v", errIO)
		}
		if summaryIO.TransitionedToPending != 1 {
			t.Fatalf("expected subIOID transitioned to pending_verification, got %+v", summaryIO)
		}
		subIOAfter, _ := ioSvc.GetExecution(subIOID)
		pendIOAfter, _ := ioSvc.GetExecution(pendIOID)
		if subIOAfter.Status != ExecStatusPendingVerification || pendIOAfter.Status != ExecStatusPendingVerification {
			t.Fatalf("expected both IO-error tasks pending_verification, got sub=%s pend=%s", subIOAfter.Status, pendIOAfter.Status)
		}
		if notified[subIOID] == 0 || notified[pendIOID] == 0 {
			t.Fatalf("expected notifyLocalRepair called for both transient-read-error tasks, got %+v", notified)
		}
	})

	// 2. B-W1: recoverPendingFromLocalGallery 写失败推进 DB 退避与 LocalAttempts（绝不 0ms 紧循环），
	//    且 NotifyLocalRepair 保护队列中正处于指数退避期的条目（attempts > 0 && nextAtS > nowS）。
	t.Run("B_W1_local_gallery_write_failure_bounded_backoff_and_notify_protection", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-bw1")})
		nowS := h.clock.Now().Unix()

		taskID := "imgtask_bw1_backoff"
		if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskID, CallerKind: CallerAPIKey, CallerID: "key-bw1", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-bw1",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := h.execStore.TransitionToPendingWithRecovery(ctx, taskID, "viv-bw1", "timeout", 1, 50, nowS, &RecoveryMetadata{
			Version:           RecoverySchemaVersion,
			Mode:              RecoveryModeLocalOnly,
			Capability:        RecoveryCapabilityNone,
			ExternalDisabled:  true,
			LocalRepairNeeded: true,
			MaxLocalAttempts:  2,
		}, nowS); err != nil {
			t.Fatal(err)
		}

		// 写入完整有效图库图片，使 processDuePendingTask 走 recoverPendingFromLocalGallery 分支。
		rel := "2026/12/28/bw1.png"
		if err := h.blobs.Save(rel, png1); err != nil {
			t.Fatal(err)
		}
		w8, h8 := 8, 8
		if err := h.catalog.Upsert(MediaMetadata{
			Rel: rel, Filename: "bw1.png", MTime: nowS, Size: int64(len(png1)), Width: &w8, Height: &h8,
			TaskID: taskID, ChannelID: "vivify", Local: true,
			Extra: map[string]any{"api_key_id": "key-bw1", "caller_kind": string(CallerAPIKey), "task_id": taskID, "image_index": 0, "channel": "vivify"},
		}); err != nil {
			t.Fatal(err)
		}

		faultLedger := &faultInjectingLedger{ExecutionLedger: h.execStore}
		faultLedger.failResultSavedRemaining.Store(100) // 持续注入 result_saved 写失败

		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, nil)
		svc, worker := newP6ServiceAndWorker(t, h, faultLedger, ChannelExecutorFunc(func(context.Context, ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, func(cfg *ImageRecoveryWorkerConfig) {
			cfg.MaxLocalAttempts = 2
			cfg.InitialBackoff = 5 * time.Second
			cfg.RandFloat = func() float64 { return 0 }
		})

		// Wave 1: 失败 1 次 -> 推进 DB LocalAttempts=1 且 recovery_next_at_s = nowS + 5，且队列无 0ms 条目！
		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatalf("wave 1: %v", err)
		}
		rec1, _ := svc.GetExecution(taskID)
		if rec1.Status != ExecStatusPendingVerification || rec1.Recovery == nil || rec1.Recovery.LocalAttempts != 1 || rec1.RecoveryNextAtS != nowS+5 {
			t.Fatalf("expected DB backoff attempt=1 nextAt=%d, got %+v", nowS+5, rec1)
		}
		// 同一时刻立刻再跑一轮：绝不 0ms 紧循环（0 dispatched）！
		dispatchedNow, err := worker.RunOnceForTest(ctx)
		if err != nil {
			t.Fatalf("immediate wave: %v", err)
		}
		if dispatchedNow != 0 {
			t.Fatalf("expected 0 dispatched during backoff window (no 0ms tight loop), got %d", dispatchedNow)
		}

		// 推进时钟 +6s -> 第 2 次失败达到 MaxLocalAttempts=2 -> 停止调度（recovery_next_at_s=0, local_repair_exhausted）！
		h.clock.Advance(6 * time.Second)
		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatalf("wave 2: %v", err)
		}
		rec2, _ := svc.GetExecution(taskID)
		if rec2.Status != ExecStatusPendingVerification || rec2.RecoveryNextAtS != 0 || rec2.Recovery.ReasonCode != "local_repair_exhausted" {
			t.Fatalf("expected bounded exhaustion nextAt=0, got %+v", rec2)
		}

		// 验证 NotifyLocalRepair 保护正在退避中的队列条目（attempts > 0 && nextAtS > nowS）不被强行重置为 nowS！
		curNow := h.clock.Now().Unix()
		backoffTask := "imgtask_bw1_queue_backoff"
		worker.localQMu.Lock()
		worker.localPending[backoffTask] = localRepairEntry{
			taskID:   backoffTask,
			nextAtS:  curNow + 40,
			attempts: 2,
		}
		worker.localQMu.Unlock()

		worker.NotifyLocalRepair(backoffTask)

		worker.localQMu.Lock()
		gotEntry := worker.localPending[backoffTask]
		worker.localQMu.Unlock()
		if gotEntry.nextAtS != curNow+40 || gotEntry.attempts != 2 {
			t.Fatalf("NotifyLocalRepair must protect backed-off entry (nextAt=%d, attempts=2), got %+v", curNow+40, gotEntry)
		}
	})

	// 3. B-W2: PauseAndDrain 立即中断慢图库远端拉取/上传准备与代理租约等待，
	//    且 resolveRecoveryProxy 遇 ErrAcquireCanceled / ctx.Err() 绝不误调 disableExternalPolling。
	t.Run("B_W2_pause_and_drain_cancels_slow_gallery_and_proxy_without_disabling_external", func(t *testing.T) {
		// 3a. 慢 WebDAV inspectTaskGallery 在 processDuePendingTask 中被 PauseAndDrain 立即取消
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-bw2")})
		nowS := h.clock.Now().Unix()

		remoteClient := &blockingRemoteStorageClient{
			onGetEnter: make(chan struct{}, 1),
			onGetDone:  make(chan error, 1),
			onPutEnter: make(chan struct{}, 1),
			onPutDone:  make(chan error, 1),
		}
		stagingBlobs, err := NewLazyLocalBlobStore(filepath.Join(t.TempDir(), "staging_bw2"))
		if err != nil {
			t.Fatal(err)
		}
		replicaMgr, err := NewReplicaManager(ReplicaManagerConfig{
			SQLStore: h.sqlStore,
			Catalog:  h.catalog,
			Blobs:    h.blobs,
			Staging:  stagingBlobs,
			Remote:   remoteClient,
			StorageConfig: func() config.ImageStorageConfig {
				return config.ImageStorageConfig{
					Enabled:       true,
					Mode:          config.ImageStorageModeWebDAV,
					DefaultNodeID: "node-slow",
					Nodes: []config.WebDAVNodeConfig{
						{ID: "node-slow", Name: "Slow", URL: "https://dav.slow.local", Enabled: true},
					},
				}
			},
			ReadTimeout:   30 * time.Second,
			UploadTimeout: 30 * time.Second,
			Now:           h.clock.Now,
		})
		if err != nil {
			t.Fatal(err)
		}

		slowGetTask := "imgtask_bw2_slow_get"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: slowGetTask, CallerKind: CallerAPIKey, CallerID: "key-bw2", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-bw2",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, slowGetTask, "viv-slow-get", "timeout", 1, 50, nowS, &RecoveryMetadata{
			Version:           RecoverySchemaVersion,
			Mode:              RecoveryModeLocalOnly,
			Capability:        RecoveryCapabilityNone,
			LocalRepairNeeded: true,
			MaxLocalAttempts:  4,
		}, nowS)
		_ = h.catalog.Upsert(MediaMetadata{
			Rel: "2026/12/28/slow_get.png", Filename: "slow_get.png", MTime: nowS,
			TaskID: slowGetTask, ChannelID: "vivify", Storage: config.ImageStorageModeWebDAV,
			Local: false, WebDAV: true, WebDAVNodeID: "node-slow", ReplicaStatus: ReplicaStatusSynced,
			Extra: map[string]any{"api_key_id": "key-bw2", "caller_kind": string(CallerAPIKey), "task_id": slowGetTask, "image_index": 0, "channel": "vivify"},
		})

		svcGet, err := NewImageService(ImageServiceConfig{
			ExecutionLedger: h.execStore,
			ResolveModel:    testVivifyAndIglyModelResolver(),
			Executor:        ChannelExecutorFunc(func(context.Context, ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }),
			Pool:            h.pool,
			Gallery:         Gallery{Blobs: h.blobs, Catalog: h.catalog, Replicas: replicaMgr},
			ReplicaManager:  replicaMgr,
			Now:             h.clock.Now,
		})
		if err != nil {
			t.Fatal(err)
		}
		workerGet, err := NewImageRecoveryWorker(ImageRecoveryWorkerConfig{
			ImageService: svcGet,
			Ledger:       h.execStore,
			Pool:         h.pool,
			TickInterval: 20 * time.Millisecond,
			Now:          h.clock.Now,
		})
		if err != nil {
			t.Fatal(err)
		}
		workerGet.Start(ctx)
		defer func() { _ = workerGet.Stop(context.Background()) }()

		select {
		case <-remoteClient.onGetEnter:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for slow inspectTaskGallery remote Get")
		}
		drainCtx, cancelDrain := context.WithTimeout(ctx, 2*time.Second)
		if err := workerGet.PauseAndDrain(drainCtx); err != nil {
			cancelDrain()
			t.Fatalf("PauseAndDrain during slow inspectTaskGallery failed: %v", err)
		}
		cancelDrain()
		select {
		case getErr := <-remoteClient.onGetDone:
			if !errors.Is(getErr, context.Canceled) {
				t.Fatalf("expected context.Canceled in slow remote Get, got %v", getErr)
			}
		case <-time.After(time.Second):
			t.Fatal("slow remote Get did not observe cancellation")
		}
		recAfterGet, _ := svcGet.GetExecution(slowGetTask)
		if recAfterGet.Recovery != nil && recAfterGet.Recovery.LocalAttempts != 0 {
			t.Fatalf("PauseAndDrain cancellation must not burn LocalAttempts, got %+v", recAfterGet.Recovery)
		}

		// 3b. 慢 WebDAV persistImagesToGallery 在 commitUpstreamRecoveredSuccess 中被 PauseAndDrain 立即取消
		accSnap, _ := h.pool.GetAccount("acc-bw2")
		slowPutTask := "imgtask_bw2_slow_put"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: slowPutTask, CallerKind: CallerAPIKey, CallerID: "key-bw2", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-bw2",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, slowPutTask, "viv-slow-put", "timeout", 1, 50, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-bw2", accountSubjectView(accSnap)),
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-slow-put"},
			Complete:            true,
			MaxExternalAttempts: 3,
			DeadlineAtS:         nowS + 1800,
		}, nowS)
		upPut := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(context.Context, UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			return UpstreamRecoveryOutcome{
				Status:     UpstreamPollStatusSucceeded,
				Images:     []ProviderImageOutput{{Bytes: png1, ContentType: "image/png"}},
				UpstreamID: "viv-slow-put",
			}, nil
		})
		workerPut, err := NewImageRecoveryWorker(ImageRecoveryWorkerConfig{
			ImageService: svcGet,
			Ledger:       h.execStore,
			Upstream:     upPut,
			Pool:         h.pool,
			TickInterval: 20 * time.Millisecond,
			Now:          h.clock.Now,
		})
		if err != nil {
			t.Fatal(err)
		}
		// 仅放行 slowPutTask（将 slowGetTask 移到远期）
		_, _, _ = h.execStore.UpdateRecoveryStateCAS(ctx, slowGetTask, recAfterGet.Version, *recAfterGet.Recovery, nowS+9999, nowS)

		workerPut.Start(ctx)
		defer func() { _ = workerPut.Stop(context.Background()) }()
		select {
		case <-remoteClient.onPutEnter:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for slow persistImagesToGallery remote Put")
		}
		drainPutCtx, cancelDrainPut := context.WithTimeout(ctx, 2*time.Second)
		if err := workerPut.PauseAndDrain(drainPutCtx); err != nil {
			cancelDrainPut()
			t.Fatalf("PauseAndDrain during slow persistImagesToGallery failed: %v", err)
		}
		cancelDrainPut()
		select {
		case putErr := <-remoteClient.onPutDone:
			if !errors.Is(putErr, context.Canceled) {
				t.Fatalf("expected context.Canceled in slow remote Put, got %v", putErr)
			}
		case <-time.After(time.Second):
			t.Fatal("slow remote Put did not observe cancellation")
		}
		recAfterPut, _ := svcGet.GetExecution(slowPutTask)
		if recAfterPut.Status != ExecStatusPendingVerification {
			t.Fatalf("canceled persistImagesToGallery must leave task pending_verification, got %s", recAfterPut.Status)
		}

		// 3c. resolveRecoveryProxy 遇 proxy.ErrAcquireCanceled / PauseAndDrain 绝不误调 disableExternalPolling！
		accProxy := testVivifyAccount("acc-bw2-proxy")
		accProxy["proxy"] = "group:g-single"
		hp := newP6SQLHarness(t, []map[string]any{accProxy})
		accProxySnap, _ := hp.pool.GetAccount("acc-bw2-proxy")
		nowP := hp.clock.Now().Unix()

		proxyCore := proxy.NewCore()
		defer proxyCore.Leases.Close()
		if _, err := proxyCore.Registry.UpsertGroup(proxy.Group{
			ID:       "g-single",
			Strategy: proxy.StrategyRoundRobin,
			Nodes:    []proxy.Node{{ID: "n1", URL: "http://127.0.0.1:19991", ImageConcurrencyLimit: 1, ImageConcurrencySet: true}},
		}); err != nil {
			t.Fatal(err)
		}
		// 先占满唯一代理并发槽位，使 resolveRecoveryProxy 阻塞等待租约！
		heldLease, err := proxyCore.Leases.Acquire(ctx, proxy.AcquireOptions{
			Resolve: proxy.ResolveOptions{
				Account:   proxy.AccountRef{Proxy: "group:g-single"},
				Upstream:  true,
				Isolation: proxy.Isolation{Channel: "vivify", Resource: "image"},
			},
			Isolation: proxy.Isolation{Channel: "vivify", Resource: "image"},
		})
		if err != nil {
			t.Fatalf("hold single proxy slot: %v", err)
		}
		defer heldLease.Release()

		pxTask := "imgtask_bw2_proxy_cancel"
		_ = hp.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: pxTask, CallerKind: CallerAPIKey, CallerID: "key-bw2-px", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-bw2-proxy",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowP, UpdatedAt: nowP,
		})
		_, _, _ = hp.execStore.TransitionToPendingWithRecovery(ctx, pxTask, "viv-px", "timeout", 1, 50, nowP, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-bw2-proxy", accountSubjectView(accProxySnap)),
			RequireProxy:        true,
			ExpectedCount:       1,
			TaskIDs:             []string{"viv-px"},
			Complete:            true,
			MaxExternalAttempts: 3,
			DeadlineAtS:         nowP + 1800,
		}, nowP)

		upPx := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, nil)
		svcPx, workerPx := newP6ServiceAndWorker(t, hp, nil, ChannelExecutorFunc(func(context.Context, ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), upPx, func(cfg *ImageRecoveryWorkerConfig) {
			cfg.ProxyResolver = proxyCore.Resolver
			cfg.ProxyLeaseManager = proxyCore.Leases
		})

		// 直接用已取消/被中断的 cycleCtx 触发 resolveRecoveryProxy（模拟 PauseAndDrain 触发 ErrAcquireCanceled）
		canceledCtx, cancelFn := context.WithCancel(ctx)
		cancelFn()
		recPx, _ := svcPx.GetExecution(pxTask)
		_, _, _, _, tempBusy, canceled, permErr := workerPx.resolveRecoveryProxy(canceledCtx, recPx, accProxySnap, true)
		if !canceled || tempBusy || permErr != nil {
			t.Fatalf("expected canceled=true, tempBusy=false, permErr=nil on canceled ctx, got tempBusy=%v canceled=%v permErr=%v", tempBusy, canceled, permErr)
		}

		// 并发阻塞等待租约时调用 PauseAndDrain：必须立刻解除等待，且绝不触发 disableExternalPolling！
		doneCh := make(chan struct{})
		go func() {
			defer close(doneCh)
			workerPx.processDuePendingTask(ctx, recPx)
		}()
		time.Sleep(30 * time.Millisecond)
		if err := workerPx.PauseAndDrain(ctx); err != nil {
			t.Fatalf("PauseAndDrain during proxy lease wait: %v", err)
		}
		select {
		case <-doneCh:
		case <-time.After(2 * time.Second):
			t.Fatal("processDuePendingTask stuck waiting for proxy lease after PauseAndDrain")
		}
		recPxAfter, _ := svcPx.GetExecution(pxTask)
		if recPxAfter.Recovery == nil || recPxAfter.Recovery.ExternalDisabled || workerPx.Metrics().ExternalDisabledTotal != 0 {
			t.Fatalf("proxy ErrAcquireCanceled must NOT disable external polling! rec=%+v metrics=%+v", recPxAfter.Recovery, workerPx.Metrics())
		}
	})

	// 4. B-W4: ComputeAccountSubjectHash 支持结构化 cookie ([]any / map[string]any) 确定性排序序列化，
	//    同时空容器仍严格 fail-closed。
	t.Run("B_W4_structured_cookie_subject_hash", func(t *testing.T) {
		listCookieA := []any{
			map[string]any{"value": "v1", "name": "sid", "empty": ""},
			"",
			map[string]any{"name": "cf", "value": "v2"},
		}
		listCookieB := []any{
			map[string]any{"name": "sid", "value": "v1"},
			map[string]any{"value": "v2", "name": "cf"},
		}
		hListA := ComputeAccountSubjectHash("igly", "acc-ck-list", map[string]any{"cookie": listCookieA})
		hListB := ComputeAccountSubjectHash("igly", "acc-ck-list", map[string]any{"cookie": listCookieB})
		if hListA == "" || hListA != hListB {
			t.Fatalf("expected non-empty deterministic []any cookie hash, got A=%q B=%q", hListA, hListB)
		}

		mapCookieA := map[string]any{"z_token": "zzz", "a_sid": "aaa", "blank": "   "}
		mapCookieB := map[string]any{"a_sid": "aaa", "z_token": "zzz"}
		hMapA := ComputeAccountSubjectHash("vivify", "acc-ck-map", map[string]any{"cookie": mapCookieA})
		hMapB := ComputeAccountSubjectHash("vivify", "acc-ck-map", map[string]any{"cookie": mapCookieB})
		if hMapA == "" || hMapA != hMapB {
			t.Fatalf("expected non-empty deterministic map cookie hash, got A=%q B=%q", hMapA, hMapB)
		}
		hMapChanged := ComputeAccountSubjectHash("vivify", "acc-ck-map", map[string]any{"cookie": map[string]any{"a_sid": "bbb", "z_token": "zzz"}})
		if hMapChanged == "" || hMapChanged == hMapA {
			t.Fatalf("expected changed cookie to alter subject hash, got %q vs %q", hMapChanged, hMapA)
		}

		// 空结构化容器必须 fail-closed 返回 ""
		for _, emptyVal := range []any{[]any{}, []any{"", map[string]any{}}, map[string]any{}, map[string]any{"empty": ""}} {
			if got := ComputeAccountSubjectHash("vivify", "acc-ck-empty", map[string]any{"cookie": emptyVal}); got != "" {
				t.Fatalf("empty structured cookie %#v must fail-closed to empty hash, got %q", emptyVal, got)
			}
		}

		// 结合 accounts.Pool 真实账户快照验证端到端结构化 Cookie 账号可产生非空主体哈希
		pool := accounts.NewPoolFromRaw([]map[string]any{
			{
				"id":          "acc-igly-struct-ck",
				"source_type": "igly",
				"channel_id":  "igly",
				"cookie":      []any{map[string]any{"name": "__Secure-next-auth.session-token", "value": "tok-struct-1"}},
				"status":      accounts.StatusNormal,
			},
		}, accounts.PoolConfig{})
		snap, ok := pool.GetAccount("acc-igly-struct-ck")
		if !ok {
			t.Fatal("missing pool account")
		}
		if got := ComputeAccountSubjectHash("igly", snap.ID, accountSubjectView(snap)); got == "" {
			t.Fatal("expected non-empty subject hash for structured-cookie-only igly account")
		}
	})

	// 5. B-W5: reconcileTaskFromSettledFact 严格校验 RowsAffected==1（并发 CAS 落空返 false, nil）
	//    与跨 task_id 指纹严格匹配（指纹不一致或为空时禁止拷贝 SavedImagesJSON，返回 false, nil）。
	t.Run("B_W5_reconcile_rows_affected_and_cross_task_fingerprint_guard", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-bw5")})
		nowS := h.clock.Now().Unix()

		// 5a. 并发 CAS 落空：stale row.Version 调 reconcileTaskFromSettledFact 必须返回 (false, nil)
		taskCAS := "imgtask_bw5_cas"
		if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskCAS, CallerKind: CallerAPIKey, CallerID: "key-bw5", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-bw5",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		}); err != nil {
			t.Fatal(err)
		}
		var dbRow storage.ImageTaskRow
		if err := h.sqlStore.DB().Where("task_id = ?", taskCAS).First(&dbRow).Error; err != nil {
			t.Fatal(err)
		}
		var dbFact storage.DedupFactRow
		if err := h.sqlStore.DB().Where("task_id = ?", taskCAS).First(&dbFact).Error; err != nil {
			t.Fatal(err)
		}
		dbFact.Status = string(ExecStatusSucceeded)
		dbFact.UsageSettled = true
		staleRow := dbRow
		staleRow.Version = dbRow.Version + 99 // 模拟并发版本漂移 -> RowsAffected == 0
		changed, err := h.execStore.reconcileTaskFromSettledFact(ctx, staleRow, dbFact, nowS+1)
		if err != nil || changed {
			t.Fatalf("stale CAS must return (false, nil), got (%v, %v)", changed, err)
		}

		// 5b. 跨 task_id 按 scope_hash 命中但指纹不一致 / 为空 -> 严禁拷贝另一任务的 SavedImagesJSON！
		scopeKey := "api_key:key-bw5:generate:idem-bw5-cross"
		scopeHash := storage.HashKeySHA256(scopeKey)
		if err := h.sqlStore.DB().Create(&storage.DedupFactRow{
			TaskID:          "imgtask_bw5_other_settled",
			ScopeHash:       &scopeHash,
			SettleKey:       "img-imgtask_bw5_other_settled",
			CallerKind:      string(CallerAPIKey),
			CallerID:        "key-bw5",
			IdempotencyKey:  "idem-bw5-cross",
			Fingerprint:     "fp-original-request",
			ChannelID:       "vivify",
			Model:           "vivify-flux",
			Operation:       string(OpGenerate),
			Status:          string(ExecStatusSucceeded),
			OutboundCount:   1,
			UsageSettled:    true,
			SavedImagesJSON: storage.JSONText(`[{"rel":"2026/12/28/other_task.png","mime_type":"image/png","size":10,"width":8,"height":8}]`),
			ErrorMessage:    storage.JSONText(""),
			CreatedAtS:      nowS - 10,
			UpdatedAtS:      nowS - 5,
		}).Error; err != nil {
			t.Fatal(err)
		}

		// 5b-1: 不同指纹
		mismatchTask := "imgtask_bw5_mismatch"
		if err := h.sqlStore.DB().Create(&storage.ImageTaskRow{
			TaskID:          mismatchTask,
			ScopeHash:       &scopeHash,
			ScopeKey:        scopeKey,
			CallerKind:      string(CallerAPIKey),
			CallerID:        "key-bw5",
			IdempotencyKey:  "idem-bw5-cross",
			Fingerprint:     "fp-different-request",
			Operation:       string(OpGenerate),
			ChannelID:       "vivify",
			Model:           "vivify-flux",
			AccountID:       "acc-bw5",
			RequestedCount:  1,
			Status:          string(ExecStatusPendingVerification),
			SavedImagesJSON: storage.JSONText("[]"),
			ErrorMessage:    storage.JSONText(""),
			Version:         1,
			CreatedAtS:      nowS,
			UpdatedAtS:      nowS,
		}).Error; err != nil {
			t.Fatal(err)
		}
		reconciledMismatch, err := h.execStore.ReconcileIfDedupSettled(ctx, mismatchTask, nowS+1)
		if err != nil || reconciledMismatch {
			t.Fatalf("cross-task fingerprint mismatch must return (false, nil), got (%v, %v)", reconciledMismatch, err)
		}
		gotMismatch, _ := h.execStore.Get(mismatchTask)
		if gotMismatch.Status != ExecStatusPendingVerification || len(gotMismatch.SavedImages) != 0 {
			t.Fatalf("cross-task mismatch must NOT copy SavedImagesJSON or mark succeeded: %+v", gotMismatch)
		}

		// 5b-2: 空指纹同样禁止拷贝
		if err := h.sqlStore.DB().Model(&storage.ImageTaskRow{}).Where("task_id = ?", mismatchTask).Update("fingerprint", "").Error; err != nil {
			t.Fatal(err)
		}
		reconciledEmptyFP, err := h.execStore.ReconcileIfDedupSettled(ctx, mismatchTask, nowS+2)
		if err != nil || reconciledEmptyFP {
			t.Fatalf("cross-task empty fingerprint must return (false, nil), got (%v, %v)", reconciledEmptyFP, err)
		}

		// 5b-3: 双方非空指纹一致时允许正常对账
		if err := h.sqlStore.DB().Model(&storage.ImageTaskRow{}).Where("task_id = ?", mismatchTask).Update("fingerprint", "fp-original-request").Error; err != nil {
			t.Fatal(err)
		}
		reconciledMatch, err := h.execStore.ReconcileIfDedupSettled(ctx, mismatchTask, nowS+3)
		if err != nil || !reconciledMatch {
			t.Fatalf("cross-task matching fingerprint should reconcile (true, nil), got (%v, %v)", reconciledMatch, err)
		}
		gotMatch, _ := h.execStore.Get(mismatchTask)
		if gotMatch.Status != ExecStatusSucceeded || len(gotMatch.SavedImages) != 1 || gotMatch.SavedImages[0].Rel != "2026/12/28/other_task.png" {
			t.Fatalf("expected reconciled succeeded with copied ref when fingerprint matches, got %+v", gotMatch)
		}
	})

	// 6. B-N4: 多图任务 PollAcceptedTask 拥有额外有界下载预算（pollTimeout + extraDownloadBudget），
	//    单图严格保持 pollTimeout，且 PauseAndDrain 仍立即取消。
	t.Run("B_N4_multi_image_poll_and_download_budget_decoupling", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-bn4")})
		accSnap, _ := h.pool.GetAccount("acc-bn4")
		nowS := h.clock.Now().Unix()

		var observedRemaining time.Duration
		up := newFakeUpstreamRecovery(map[string]string{"vivify": "https://vivify.local"}, func(pollCtx context.Context, req UpstreamRecoveryQuery) (UpstreamRecoveryOutcome, error) {
			if dl, ok := pollCtx.Deadline(); ok {
				observedRemaining = time.Until(dl)
			}
			return UpstreamRecoveryOutcome{Status: UpstreamPollStatusPending}, nil
		})
		_, worker := newP6ServiceAndWorker(t, h, nil, ChannelExecutorFunc(func(context.Context, ProviderRequest) (ProviderOutput, error) { return ProviderOutput{}, nil }), up, func(cfg *ImageRecoveryWorkerConfig) {
			cfg.PollTimeout = 100 * time.Millisecond
		})

		if got := worker.pollAndDownloadBudget(1); got != 100*time.Millisecond {
			t.Fatalf("single image budget = %v, want 100ms", got)
		}
		if got := worker.pollAndDownloadBudget(3); got != 300*time.Millisecond {
			t.Fatalf("3-image budget = %v, want 300ms", got)
		}
		// 生产默认 15s 下的封顶校验（15s + 90s = 105s）
		prodWorker := &ImageRecoveryWorker{pollTimeout: DefaultRecoveryPollTimeout}
		if got := prodWorker.pollAndDownloadBudget(10); got != DefaultRecoveryPollTimeout+DefaultRecoveryMaxExtraDownloadBudget {
			t.Fatalf("capped multi-image budget = %v, want %v", got, DefaultRecoveryPollTimeout+DefaultRecoveryMaxExtraDownloadBudget)
		}

		taskMulti := "imgtask_bn4_multi"
		_ = h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: taskMulti, CallerKind: CallerAPIKey, CallerID: "key-bn4", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-bn4",
			RequestedCount: 3, OutboundCount: 3, CreatedAt: nowS, UpdatedAt: nowS,
		})
		_, _, _ = h.execStore.TransitionToPendingWithRecovery(ctx, taskMulti, "viv-bn4", "timeout", 3, 50, nowS, &RecoveryMetadata{
			Version:             RecoverySchemaVersion,
			Mode:                RecoveryModeVivifyTask,
			Capability:          RecoveryCapabilityPollTask,
			ProviderBaseURLHash: ComputeProviderBaseURLHash("https://vivify.local"),
			AccountSubjectHash:  ComputeAccountSubjectHash("vivify", "acc-bn4", accountSubjectView(accSnap)),
			ExpectedCount:       3,
			TaskIDs:             []string{"viv-bn4"},
			Complete:            true,
			MaxExternalAttempts: 3,
			DeadlineAtS:         nowS + 1800,
		}, nowS)

		if _, err := worker.RunOnceForTest(ctx); err != nil {
			t.Fatalf("RunOnceForTest: %v", err)
		}
		if observedRemaining < 150*time.Millisecond {
			t.Fatalf("expected multi-image pollCtx deadline > 150ms (300ms budget vs 100ms pollTimeout), got %v", observedRemaining)
		}
	})

	// 7. B-N5: SQLExecutionStore.GetStrict 精确大小写匹配校验（防 MySQL 大小写不敏感碰撞）。
	t.Run("B_N5_get_strict_exact_case_task_id", func(t *testing.T) {
		h := newP6SQLHarness(t, []map[string]any{testVivifyAccount("acc-bn5")})
		nowS := h.clock.Now().Unix()

		exactID := "imgtask_CaseExact_BN5"
		if err := h.execStore.SaveSubmitting(ctx, ExecutionRecord{
			TaskID: exactID, CallerKind: CallerAPIKey, CallerID: "key-bn5", Operation: OpGenerate,
			ChannelID: "vivify", LineID: "vivify", Model: "vivify-flux", AccountID: "acc-bn5",
			RequestedCount: 1, OutboundCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
		}); err != nil {
			t.Fatal(err)
		}
		if got, ok, err := h.execStore.GetStrict(ctx, exactID); err != nil || !ok || got.TaskID != exactID {
			t.Fatalf("exact GetStrict failed: ok=%v err=%v rec=%+v", ok, err, got)
		}
		if _, ok, err := h.execStore.GetStrict(ctx, strings.ToLower(exactID)); err != nil || ok {
			t.Fatalf("wrong-case GetStrict must return (false, nil), got ok=%v err=%v", ok, err)
		}

		// 孤立 dedup_fact 同样校验精确大小写
		orphanID := "imgtask_OrphanCase_BN5"
		if err := h.sqlStore.DB().Create(&storage.DedupFactRow{
			TaskID:          orphanID,
			CallerKind:      string(CallerAPIKey),
			CallerID:        "key-bn5",
			ChannelID:       "vivify",
			Model:           "vivify-flux",
			Operation:       string(OpGenerate),
			Status:          string(ExecStatusPendingVerification),
			OutboundCount:   1,
			UsageSettled:    false,
			SavedImagesJSON: storage.JSONText("[]"),
			ErrorMessage:    storage.JSONText(""),
			CreatedAtS:      nowS,
			UpdatedAtS:      nowS,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if got, ok, err := h.execStore.GetStrict(ctx, orphanID); err != nil || !ok || !got.FromDedupFact || got.TaskID != orphanID {
			t.Fatalf("exact orphan GetStrict failed: ok=%v err=%v rec=%+v", ok, err, got)
		}
		if _, ok, err := h.execStore.GetStrict(ctx, strings.ToUpper(orphanID)); err != nil || ok {
			t.Fatalf("wrong-case orphan GetStrict must return (false, nil), got ok=%v err=%v", ok, err)
		}
	})
}

package igly

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

func TestOpsP6_IglyParseGenerateNodeRawJobIDNoFallback(t *testing.T) {
	t.Parallel()

	onlyID := parseGenerateNode(map[string]any{
		"id":     "img-terminal-1",
		"status": "queued",
	})
	if onlyID.RawJobID != "" {
		t.Fatalf("RawJobID must not fall back to id, got %q", onlyID.RawJobID)
	}
	if onlyID.RawID != "img-terminal-1" || onlyID.ID != "img-terminal-1" {
		t.Fatalf("unexpected ID fields: %+v", onlyID)
	}

	both := parseGenerateNode(map[string]any{
		"id":       "img-terminal-2",
		"jobId":    "job-queue-2",
		"status":   "completed",
		"imageUrl": "/assets/2.png",
	})
	if both.RawJobID != "job-queue-2" || both.RawID != "img-terminal-2" {
		t.Fatalf("unexpected separated IDs: %+v", both)
	}
}

func TestOpsP6_IglyQueuedAcceptanceCheckpointsAndEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("single_and_multi_ordered_startQueued_then_wait_with_distinct_terminal_ids", func(t *testing.T) {
		t.Parallel()
		for _, n := range []int{1, 3} {
			n := n
			t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
				t.Parallel()
				upstream := testkit.NewMockUpstream(t)
				tr := newGoTransportForTest(t)

				var (
					mu               sync.Mutex
					events           []string
					checkpoints      []channels.AcceptanceCheckpoint
					startQueuedCount atomic.Int32
					generateCount    atomic.Int32
					statusCount      atomic.Int32
					downloadCount    atomic.Int32
				)

				frames := make([][]byte, n)
				for i := 0; i < n; i++ {
					frames[i] = makeRealPNGBytes(t, 2+i, 2+i, color.RGBA{R: uint8(50 * (i + 1)), G: 110, B: 210, A: 255})
					idx := i
					upstream.Handle(http.MethodGet, fmt.Sprintf("/img/q-%d.png", idx+1), func(w http.ResponseWriter, _ *http.Request) {
						downloadCount.Add(1)
						mu.Lock()
						events = append(events, fmt.Sprintf("download:%d", idx+1))
						mu.Unlock()
						w.Header().Set("Content-Type", "image/png")
						_, _ = w.Write(frames[idx])
					})
				}

				upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.generate", func(w http.ResponseWriter, _ *http.Request) {
					generateCount.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
				})
				upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, _ *http.Request) {
					seq := startQueuedCount.Add(1)
					jobID := fmt.Sprintf("job-p6-%d", seq)
					mu.Lock()
					events = append(events, "startQueued:"+jobID)
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"jobId":%q,"status":"queued"}}}}]`, jobID)
				})
				upstream.Handle(http.MethodGet, "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, r *http.Request) {
					statusCount.Add(1)
					jobID := extractJobIDFromQuery(t, r)
					mu.Lock()
					events = append(events, "status:"+jobID)
					mu.Unlock()
					var slotIdx int
					_, _ = fmt.Sscanf(jobID, "job-p6-%d", &slotIdx)
					// 刻意令终态图片 id 与 jobId 不同，验证不混淆
					terminalImgID := fmt.Sprintf("final-img-%d", slotIdx)
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"id":%q,"jobId":%q,"status":"completed","imageUrl":"/img/q-%d.png"}}}}]`, terminalImgID, jobID, slotIdx)
				})

				plugin := New(tr, WithBaseURL(upstream.BaseURL()), WithPollInterval(5*time.Millisecond), WithPollTimeout(2*time.Second))
				res, err := plugin.Generate(context.Background(), channels.ImageRequest{
					Model:       "igly-gpt-image-2.5",
					Prompt:      "snowy observatory",
					N:           n,
					AccessToken: "igly_tok_p6_ok",
					OnAccepted: func(_ context.Context, cp channels.AcceptanceCheckpoint) error {
						mu.Lock()
						events = append(events, fmt.Sprintf("on_accepted:%d:complete=%t", len(cp.TaskIDs), cp.Complete))
						checkpoints = append(checkpoints, cp)
						mu.Unlock()
						return nil
					},
				})
				if err != nil {
					t.Fatalf("Generate failed: %v", err)
				}
				if generateCount.Load() != 0 || int(startQueuedCount.Load()) != n || int(statusCount.Load()) != n || int(downloadCount.Load()) != n {
					t.Fatalf("unexpected counts: gen=%d startQueued=%d status=%d dl=%d",
						generateCount.Load(), startQueuedCount.Load(), statusCount.Load(), downloadCount.Load())
				}

				mu.Lock()
				gotCPs := append([]channels.AcceptanceCheckpoint(nil), checkpoints...)
				gotEvents := append([]string(nil), events...)
				mu.Unlock()

				if len(gotCPs) != n {
					t.Fatalf("len(checkpoints) = %d, want %d", len(gotCPs), n)
				}
				for i, cp := range gotCPs {
					wantComplete := i == n-1
					if cp.ChannelID != ChannelID || cp.LineID != LineID ||
						cp.Mode != channels.RecoveryModeIglyQueued || cp.ExpectedCount != n ||
						cp.Complete != wantComplete || len(cp.TaskIDs) != i+1 ||
						cp.ProviderBaseURL != NormalizeBaseURL(upstream.BaseURL()) {
						t.Fatalf("checkpoint[%d] mismatch: %+v", i, cp)
					}
				}
				// 全部 StartQueued + OnAccepted 必须在首次 getQueuedStatus 之前完成
				firstStatusIdx := -1
				lastStartIdx := -1
				for i, ev := range gotEvents {
					if len(ev) >= 11 && ev[:11] == "startQueued" {
						lastStartIdx = i
					}
					if len(ev) >= 6 && ev[:6] == "status" && firstStatusIdx == -1 {
						firstStatusIdx = i
					}
				}
				if firstStatusIdx <= lastStartIdx {
					t.Fatalf("expected all StartQueued before first getQueuedStatus, events=%v", gotEvents)
				}

				if len(res.Images) != n {
					t.Fatalf("len(Images) = %d, want %d", len(res.Images), n)
				}
				for i := 0; i < n; i++ {
					if !bytes.Equal(res.Images[i].Bytes, frames[i]) {
						t.Fatalf("image[%d] bytes mismatch", i)
					}
				}
			})
		}
	})

	t.Run("partial_acceptance_k_of_n_keeps_complete_false_and_uncertain", func(t *testing.T) {
		t.Parallel()
		upstream := testkit.NewMockUpstream(t)
		tr := newGoTransportForTest(t)

		var (
			mu               sync.Mutex
			checkpoints      []channels.AcceptanceCheckpoint
			startQueuedCount atomic.Int32
			statusCount      atomic.Int32
		)

		upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, _ *http.Request) {
			seq := startQueuedCount.Add(1)
			if seq <= 2 {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"jobId":"job-part-%d","status":"queued"}}}}]`, seq)
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"upstream 500 on slot 3"}`))
		})
		upstream.Handle(http.MethodGet, "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, _ *http.Request) {
			statusCount.Add(1)
			w.WriteHeader(http.StatusOK)
		})

		plugin := New(tr, WithBaseURL(upstream.BaseURL()))
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			Model:       "igly-gpt-image-2.5",
			Prompt:      "partial accept",
			N:           3,
			AccessToken: "igly_tok_part",
			OnAccepted: func(_ context.Context, cp channels.AcceptanceCheckpoint) error {
				mu.Lock()
				checkpoints = append(checkpoints, cp)
				mu.Unlock()
				return nil
			},
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || !pe.Accepted || !pe.UncertainAcceptance || !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected Accepted+UncertainAcceptance on partial StartQueued failure, got %+v (err=%v)", pe, err)
		}
		if startQueuedCount.Load() != 3 || statusCount.Load() != 0 {
			t.Fatalf("unexpected counts: startQueued=%d status=%d", startQueuedCount.Load(), statusCount.Load())
		}
		mu.Lock()
		gotCPs := append([]channels.AcceptanceCheckpoint(nil), checkpoints...)
		mu.Unlock()
		if len(gotCPs) != 2 {
			t.Fatalf("expected 2 partial checkpoints, got %d", len(gotCPs))
		}
		for i, cp := range gotCPs {
			if cp.Complete {
				t.Fatalf("partial checkpoint[%d] must have Complete=false: %+v", i, cp)
			}
		}
		if !reflect.DeepEqual(gotCPs[1].TaskIDs, []string{"job-part-1", "job-part-2"}) {
			t.Fatalf("unexpected collected TaskIDs: %v", gotCPs[1].TaskIDs)
		}
	})

	t.Run("duplicate_jobId_rejected_incomplete_and_uncertain", func(t *testing.T) {
		t.Parallel()
		upstream := testkit.NewMockUpstream(t)
		tr := newGoTransportForTest(t)

		var (
			mu          sync.Mutex
			checkpoints []channels.AcceptanceCheckpoint
			statusCount atomic.Int32
		)
		upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"job-dup-1","status":"queued"}}}}]`))
		})
		upstream.Handle(http.MethodGet, "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, _ *http.Request) {
			statusCount.Add(1)
			w.WriteHeader(http.StatusOK)
		})

		plugin := New(tr, WithBaseURL(upstream.BaseURL()))
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			Model:       "igly-gpt-image-2.5",
			Prompt:      "dup jobId",
			N:           2,
			AccessToken: "igly_tok_dup",
			OnAccepted: func(_ context.Context, cp channels.AcceptanceCheckpoint) error {
				mu.Lock()
				checkpoints = append(checkpoints, cp)
				mu.Unlock()
				return nil
			},
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || !pe.Accepted || !pe.UncertainAcceptance || !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected UncertainAcceptance on duplicate jobId, got %+v (err=%v)", pe, err)
		}
		if statusCount.Load() != 0 {
			t.Fatalf("must not poll on duplicate jobId, statusCount=%d", statusCount.Load())
		}
		mu.Lock()
		gotCPs := append([]channels.AcceptanceCheckpoint(nil), checkpoints...)
		mu.Unlock()
		if len(gotCPs) != 1 || gotCPs[0].Complete || !reflect.DeepEqual(gotCPs[0].TaskIDs, []string{"job-dup-1"}) {
			t.Fatalf("expected single incomplete checkpoint, got %+v", gotCPs)
		}
	})

	t.Run("missing_raw_jobId_only_id_field_never_falls_back", func(t *testing.T) {
		t.Parallel()
		upstream := testkit.NewMockUpstream(t)
		tr := newGoTransportForTest(t)

		var onAcceptedCount atomic.Int32
		var statusCount atomic.Int32
		upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			// 仅返回 id，缺失 jobId：绝不能把 id 当成 jobId 上报或轮询
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"id":"img-only-id-99","status":"queued"}}}}]`))
		})
		upstream.Handle(http.MethodGet, "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, _ *http.Request) {
			statusCount.Add(1)
			w.WriteHeader(http.StatusOK)
		})

		plugin := New(tr, WithBaseURL(upstream.BaseURL()))
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			Model:       "igly-gpt-image-2.5",
			Prompt:      "missing jobId",
			N:           1,
			AccessToken: "igly_tok_noid",
			OnAccepted: func(_ context.Context, _ channels.AcceptanceCheckpoint) error {
				onAcceptedCount.Add(1)
				return nil
			},
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || !pe.Accepted || !pe.UncertainAcceptance || !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected UncertainAcceptance when startQueued lacks RawJobID, got %+v (err=%v)", pe, err)
		}
		if onAcceptedCount.Load() != 0 || statusCount.Load() != 0 {
			t.Fatalf("must not report checkpoint or poll using fallback id: onAccepted=%d status=%d", onAcceptedCount.Load(), statusCount.Load())
		}
	})

	t.Run("sync_mode_never_emits_recovery_checkpoint", func(t *testing.T) {
		t.Parallel()
		upstream := testkit.NewMockUpstream(t)
		tr := newGoTransportForTest(t)
		pngData := makeRealPNGBytes(t, 2, 2, color.RGBA{R: 12, G: 34, B: 56, A: 255})

		var onAcceptedCount atomic.Int32
		upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.generate", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"id":"sync-img-1","jobId":"sync-ignored","status":"completed","imageUrl":"/img/sync.png"}}}}]`))
		})
		upstream.Handle(http.MethodGet, "/img/sync.png", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngData)
		})

		plugin := New(tr, WithBaseURL(upstream.BaseURL()))
		res, err := plugin.Generate(context.Background(), channels.ImageRequest{
			Model:       "igly-flash", // 同步模型
			Prompt:      "sync model check",
			N:           2,
			AccessToken: "igly_tok_sync",
			OnAccepted: func(_ context.Context, _ channels.AcceptanceCheckpoint) error {
				onAcceptedCount.Add(1)
				return nil
			},
		})
		if err != nil {
			t.Fatalf("sync Generate failed: %v", err)
		}
		if len(res.Images) != 2 {
			t.Fatalf("len(Images) = %d, want 2", len(res.Images))
		}
		if onAcceptedCount.Load() != 0 {
			t.Fatalf("sync mode must NEVER emit recovery checkpoint, got %d", onAcceptedCount.Load())
		}
	})
}

func TestOpsP6_IglyPollAcceptedTaskMatrix(t *testing.T) {
	t.Parallel()

	secretTok := "igly_p6_poll_secret_tok_6677"
	png1 := makeRealPNGBytes(t, 2, 2, color.RGBA{R: 255, G: 10, B: 10, A: 255})
	png2 := makeRealPNGBytes(t, 3, 3, color.RGBA{R: 10, G: 255, B: 10, A: 255})
	png3 := makeRealPNGBytes(t, 4, 4, color.RGBA{R: 10, G: 10, B: 255, A: 255})

	newHarness := func(t *testing.T, statusHandler func(w http.ResponseWriter, r *http.Request, jobID string)) (Plugin, *atomic.Int32, *atomic.Int32, *atomic.Int32, *atomic.Int32) {
		t.Helper()
		upstream := testkit.NewMockUpstream(t)
		tr := newGoTransportForTest(t)

		var startQueuedCnt, generateCnt, statusCnt, dlCnt atomic.Int32
		upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, _ *http.Request) {
			startQueuedCnt.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		})
		upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.generate", func(w http.ResponseWriter, _ *http.Request) {
			generateCnt.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		})
		upstream.Handle(http.MethodGet, "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, r *http.Request) {
			statusCnt.Add(1)
			jobID := extractJobIDFromQuery(t, r)
			statusHandler(w, r, jobID)
		})
		for i, data := range [][]byte{png1, png2, png3} {
			d := data
			upstream.Handle(http.MethodGet, fmt.Sprintf("/img/rec-%d.png", i+1), func(w http.ResponseWriter, _ *http.Request) {
				dlCnt.Add(1)
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(d)
			})
		}

		plugin := New(tr, WithBaseURL(upstream.BaseURL()))
		return plugin, &startQueuedCnt, &generateCnt, &statusCnt, &dlCnt
	}

	baseReq := func(taskIDs []string) channels.UpstreamRecoveryRequest {
		return channels.UpstreamRecoveryRequest{
			ChannelID:     ChannelID,
			LineID:        LineID,
			Mode:          channels.RecoveryModeIglyQueued,
			ExpectedCount: len(taskIDs),
			TaskIDs:       taskIDs,
			Account:       map[string]any{"session_token": secretTok},
		}
	}

	t.Run("all_succeeded_in_exact_order_with_distinct_terminal_ids", func(t *testing.T) {
		t.Parallel()
		plugin, sqCnt, genCnt, stCnt, dlCnt := newHarness(t, func(w http.ResponseWriter, _ *http.Request, jobID string) {
			w.Header().Set("Content-Type", "application/json")
			switch jobID {
			case "job-a":
				_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"id":"term-img-1","status":"completed","imageUrl":"/img/rec-1.png"}}}}]`))
			case "job-b":
				_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"id":"term-img-2","jobId":"job-b","status":"completed","imageUrl":"/img/rec-2.png"}}}}]`))
			case "job-c":
				_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"id":"term-img-3","status":"succeeded","imageUrl":"/img/rec-3.png"}}}}]`))
			}
		})
		res, err := plugin.PollAcceptedTask(context.Background(), baseReq([]string{"job-a", "job-b", "job-c"}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != channels.UpstreamPollSucceeded || len(res.Images) != 3 {
			t.Fatalf("unexpected result: status=%s len=%d", res.Status, len(res.Images))
		}
		if !bytes.Equal(res.Images[0].Bytes, png1) || !bytes.Equal(res.Images[1].Bytes, png2) || !bytes.Equal(res.Images[2].Bytes, png3) {
			t.Fatalf("images out of order")
		}
		if res.UpstreamID != "term-img-1,term-img-2,term-img-3" {
			t.Fatalf("UpstreamID = %q, want term-img-1,term-img-2,term-img-3", res.UpstreamID)
		}
		if sqCnt.Load() != 0 || genCnt.Load() != 0 || stCnt.Load() != 3 || dlCnt.Load() != 3 {
			t.Fatalf("counts mismatch: startQueued=%d gen=%d status=%d dl=%d", sqCnt.Load(), genCnt.Load(), stCnt.Load(), dlCnt.Load())
		}
	})

	t.Run("all_failed_returns_failed", func(t *testing.T) {
		t.Parallel()
		plugin, sqCnt, genCnt, stCnt, dlCnt := newHarness(t, func(w http.ResponseWriter, _ *http.Request, jobID string) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"jobId":%q,"status":"failed","error":"content_policy moderation blocked"}}}}]`, jobID)
		})
		res, err := plugin.PollAcceptedTask(context.Background(), baseReq([]string{"job-f1", "job-f2"}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != channels.UpstreamPollFailed {
			t.Fatalf("status = %s, want failed", res.Status)
		}
		if sqCnt.Load() != 0 || genCnt.Load() != 0 || stCnt.Load() != 2 || dlCnt.Load() != 0 {
			t.Fatalf("counts mismatch: startQueued=%d gen=%d status=%d dl=%d", sqCnt.Load(), genCnt.Load(), stCnt.Load(), dlCnt.Load())
		}
	})

	t.Run("partial_conflict_succeeded_and_failed_returns_uncertain_manual", func(t *testing.T) {
		t.Parallel()
		plugin, sqCnt, genCnt, stCnt, dlCnt := newHarness(t, func(w http.ResponseWriter, _ *http.Request, jobID string) {
			w.Header().Set("Content-Type", "application/json")
			if jobID == "job-ok" {
				_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"id":"img-ok","jobId":"job-ok","status":"completed","imageUrl":"/img/rec-1.png"}}}}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"job-bad","status":"failed","error":"generation failed"}}}}]`))
		})
		res, err := plugin.PollAcceptedTask(context.Background(), baseReq([]string{"job-ok", "job-bad"}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != channels.UpstreamPollUncertain || res.ReasonCode != "partial_conflict_manual" {
			t.Fatalf("expected uncertain partial_conflict_manual, got %+v", res)
		}
		if sqCnt.Load() != 0 || genCnt.Load() != 0 || stCnt.Load() != 2 || dlCnt.Load() != 0 {
			t.Fatalf("counts mismatch: startQueued=%d gen=%d status=%d dl=%d", sqCnt.Load(), genCnt.Load(), stCnt.Load(), dlCnt.Load())
		}
	})

	t.Run("pending_when_any_still_queued_without_conflict", func(t *testing.T) {
		t.Parallel()
		plugin, sqCnt, genCnt, stCnt, dlCnt := newHarness(t, func(w http.ResponseWriter, _ *http.Request, jobID string) {
			w.Header().Set("Content-Type", "application/json")
			if jobID == "job-done" {
				_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"id":"img-done","jobId":"job-done","status":"completed","imageUrl":"/img/rec-1.png"}}}}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"job-wait","status":"processing"}}}}]`))
		})
		res, err := plugin.PollAcceptedTask(context.Background(), baseReq([]string{"job-done", "job-wait"}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != channels.UpstreamPollPending {
			t.Fatalf("status = %s, want pending", res.Status)
		}
		if sqCnt.Load() != 0 || genCnt.Load() != 0 || stCnt.Load() != 2 || dlCnt.Load() != 0 {
			t.Fatalf("counts mismatch: startQueued=%d gen=%d status=%d dl=%d", sqCnt.Load(), genCnt.Load(), stCnt.Load(), dlCnt.Load())
		}
	})

	t.Run("429_retry_after_and_auth_network_errors_always_uncertain", func(t *testing.T) {
		t.Parallel()

		// 429 透传 Retry-After
		plugin429, sqCnt, genCnt, stCnt, dlCnt := newHarness(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
			w.Header().Set("Retry-After", "52")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprintf(w, `{"error":"rate limit for %s"}`, secretTok)
		})
		res429, err := plugin429.PollAcceptedTask(context.Background(), baseReq([]string{"job-429"}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res429.Status != channels.UpstreamPollUncertain || res429.RetryAfter != 52*time.Second {
			t.Fatalf("expected uncertain with RetryAfter=52s, got %+v", res429)
		}
		if res429.Err != nil {
			testkit.AssertNoSecrets(t, "429 err", res429.Err.Error(), secretTok)
		}
		if sqCnt.Load() != 0 || genCnt.Load() != 0 || stCnt.Load() != 1 || dlCnt.Load() != 0 {
			t.Fatalf("counts mismatch: startQueued=%d gen=%d status=%d dl=%d", sqCnt.Load(), genCnt.Load(), stCnt.Load(), dlCnt.Load())
		}

		// 网络中断（Hijack+Close）返回 uncertain，绝不判失败
		pluginDrop, sqDrop, genDrop, stDrop, dlDrop := newHarness(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, hErr := hj.Hijack(); hErr == nil && conn != nil {
					_ = conn.Close()
				}
			}
		})
		resDrop, err := pluginDrop.PollAcceptedTask(context.Background(), baseReq([]string{"job-drop"}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if resDrop.Status != channels.UpstreamPollUncertain {
			t.Fatalf("network disconnect status = %s, want uncertain", resDrop.Status)
		}
		if sqDrop.Load() != 0 || genDrop.Load() != 0 || stDrop.Load() != 1 || dlDrop.Load() != 0 {
			t.Fatalf("counts mismatch: startQueued=%d gen=%d status=%d dl=%d", sqDrop.Load(), genDrop.Load(), stDrop.Load(), dlDrop.Load())
		}

		// 401 / 404 / jobId 矛盾
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{name: "401", status: http.StatusUnauthorized, body: `[{"error":{"json":{"message":"unauthorized","data":{"code":"UNAUTHORIZED"}}}}]`},
			{name: "404", status: http.StatusNotFound, body: `{"error":"not found"}`},
			{name: "job_id_mismatch", status: http.StatusOK, body: `[{"result":{"data":{"json":{"jobId":"job-other","status":"completed","imageUrl":"/img/rec-1.png"}}}}]`},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				pl, sq, gen, st, dl := newHarness(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				})
				res, err := pl.PollAcceptedTask(context.Background(), baseReq([]string{"job-want"}))
				if err != nil || res.Status != channels.UpstreamPollUncertain {
					t.Fatalf("%s: expected uncertain, got res=%+v err=%v", tc.name, res, err)
				}
				if sq.Load() != 0 || gen.Load() != 0 || st.Load() != 1 || dl.Load() != 0 {
					t.Fatalf("%s counts mismatch: startQueued=%d gen=%d status=%d dl=%d", tc.name, sq.Load(), gen.Load(), st.Load(), dl.Load())
				}
			})
		}
	})

	t.Run("invalid_requests_and_proxy_down_zero_outbound", func(t *testing.T) {
		t.Parallel()
		plugin, sqCnt, genCnt, stCnt, dlCnt := newHarness(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
			w.WriteHeader(http.StatusOK)
		})
		for _, bad := range []channels.UpstreamRecoveryRequest{
			{Mode: channels.RecoveryModeVivifyTask, ExpectedCount: 1, TaskIDs: []string{"j1"}},
			{Mode: channels.RecoveryModeIglyQueued, ExpectedCount: 2, TaskIDs: []string{"j1"}},
			{Mode: channels.RecoveryModeIglyQueued, ExpectedCount: 2, TaskIDs: []string{"j1", "j1"}},
			{Mode: channels.RecoveryModeIglyQueued, ExpectedCount: 1, TaskIDs: []string{"   "}},
			{Mode: channels.RecoveryModeIglyQueued, ExpectedCount: 0, TaskIDs: nil},
		} {
			res, err := plugin.PollAcceptedTask(context.Background(), bad)
			if err != nil || res.Status != channels.UpstreamPollUncertain {
				t.Fatalf("bad=%+v expected uncertain, got res=%+v err=%v", bad, res, err)
			}
		}

		proxy := testkit.NewMockProxy(t, "px_user", "px_secret")
		proxy.SetAvailable(false)
		pxReq := baseReq([]string{"job-px"})
		pxReq.Proxy = proxy.ProxyURL()
		pxReq.RequireProxy = true
		pxRes, err := plugin.PollAcceptedTask(context.Background(), pxReq)
		if err != nil || pxRes.Status != channels.UpstreamPollUncertain || pxRes.ReasonCode != "proxy_unavailable" {
			t.Fatalf("expected proxy_unavailable uncertain, got res=%+v err=%v", pxRes, err)
		}
		if sqCnt.Load() != 0 || genCnt.Load() != 0 || stCnt.Load() != 0 || dlCnt.Load() != 0 {
			t.Fatalf("expected 0 upstream hits, got startQueued=%d gen=%d status=%d dl=%d", sqCnt.Load(), genCnt.Load(), stCnt.Load(), dlCnt.Load())
		}
	})
}

func extractJobIDFromQuery(t *testing.T, r *http.Request) string {
	t.Helper()
	rawInput, err := url.QueryUnescape(r.URL.Query().Get("input"))
	if err != nil || rawInput == "" {
		rawInput = r.URL.Query().Get("input")
	}
	var parsed map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(rawInput), &parsed); err != nil {
		t.Fatalf("unmarshal tRPC input %q: %v", rawInput, err)
	}
	return scalarString(parsed["0"]["json"]["jobId"])
}

// TestOpsP6_IglyQueuedTerminalFailedThroughImageService 验证 igly 排队模式（单图与多图）全部 n 槽位
// 明确终态失败且 0 输出时经 ImageService.Execute 直返原错误码（非 502 pending）且 recovery_next_at_s=0；
// 若存在任意 1 槽成功/部分成功+部分失败冲突或轮询异常，绝不置 TerminalFailed，仍强制转 pending_verification。
func TestOpsP6_IglyQueuedTerminalFailedThroughImageService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	runScenario := func(t *testing.T, n int, statusHandler func(w http.ResponseWriter, r *http.Request, jobID string)) (*media.ServiceError, media.ExecutionRecord, *media.SQLExecutionStore) {
		t.Helper()
		upstream := testkit.NewMockUpstream(t)
		tr := newGoTransportForTest(t)

		var seq atomic.Int32
		upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.startQueued", func(w http.ResponseWriter, _ *http.Request) {
			id := seq.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"jobId":"job-term-%d","status":"queued"}}}}]`, id)
		})
		upstream.Handle(http.MethodGet, "/api/trpc/imageGeneration.getQueuedStatus", func(w http.ResponseWriter, r *http.Request) {
			statusHandler(w, r, extractJobIDFromQuery(t, r))
		})

		plugin := New(tr, WithBaseURL(upstream.BaseURL()), WithPollInterval(5*time.Millisecond), WithPollTimeout(2*time.Second))

		sqlStore, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
			Backend:    storage.BackendSQLite,
			DSN:        filepath.Join(t.TempDir(), "igly_term.db"),
			Mode:       storage.OpenModeInitializeFresh,
			InstanceID: "inst-igly-term",
			AppVersion: "0.9.1",
		})
		if err != nil {
			t.Fatalf("OpenSQL: %v", err)
		}
		t.Cleanup(func() { _ = sqlStore.Close() })
		execStore, err := media.NewSQLExecutionStore(sqlStore)
		if err != nil {
			t.Fatalf("NewSQLExecutionStore: %v", err)
		}
		blobs, err := media.NewLazyLocalBlobStore(filepath.Join(t.TempDir(), "images"))
		if err != nil {
			t.Fatalf("NewLazyLocalBlobStore: %v", err)
		}
		pool := accounts.NewPoolFromRaw([]map[string]any{
			{
				"id":            "acc-igly-term",
				"source_type":   "igly",
				"channel_id":    "igly",
				"user_id":       "uid-igly-term",
				"session_token": "sess-igly-term",
				"status":        accounts.StatusNormal,
				"quota":         100,
			},
		}, accounts.PoolConfig{})

		svc, err := media.NewImageService(media.ImageServiceConfig{
			ExecutionLedger: execStore,
			ResolveModel: func(modelID string) (media.ResolvedModel, bool) {
				return media.ResolvedModel{
					ID:             modelID,
					ChannelID:      ChannelID,
					LineID:         LineID,
					OwnedBy:        ChannelID,
					SupportsImage:  true,
					ChannelEnabled: true,
					ProviderWired:  true,
				}, true
			},
			Executor: media.ChannelExecutorFunc(func(callCtx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
				var onAcc channels.AcceptanceSink
				if req.OnAccepted != nil {
					onAcc = func(cbCtx context.Context, cp channels.AcceptanceCheckpoint) error {
						return req.OnAccepted(cbCtx, media.AcceptanceReport{
							ChannelID:       cp.ChannelID,
							LineID:          cp.LineID,
							Mode:            string(cp.Mode),
							ExpectedCount:   cp.ExpectedCount,
							TaskIDs:         append([]string(nil), cp.TaskIDs...),
							Complete:        cp.Complete,
							ProviderBaseURL: cp.ProviderBaseURL,
						})
					}
				}
				res, genErr := plugin.Generate(callCtx, channels.ImageRequest{
					Model:        req.Model.ID,
					Prompt:       req.Prompt,
					N:            req.N,
					Account:      req.AccountProviderView,
					OnAccepted:   onAcc,
					Proxy:        req.ProxyURL,
					RequireProxy: req.RequireProxy,
				})
				if genErr != nil {
					return media.ProviderOutput{}, genErr
				}
				outs := make([]media.ProviderImageOutput, 0, len(res.Images))
				for _, im := range res.Images {
					outs = append(outs, media.ProviderImageOutput{Bytes: im.Bytes, ContentType: im.ContentType})
				}
				return media.ProviderOutput{Images: outs, UpstreamID: res.UpstreamID, OutboundCount: req.N}, nil
			}),
			Pool:    pool,
			Gallery: media.Gallery{Blobs: blobs, Catalog: media.NewMemoryCatalog()},
		})
		if err != nil {
			t.Fatalf("NewImageService: %v", err)
		}

		_, execErr := svc.Execute(ctx, media.ExecuteRequest{
			CallerKind:     media.CallerAPIKey,
			CallerID:       "key-igly-term",
			IdempotencyKey: fmt.Sprintf("idem-igly-term-%d", n),
			Operation:      media.OpGenerate,
			Model:          "igly-gpt-image-2.5",
			Prompt:         "igly queued terminal policy check",
			N:              n,
		})
		var svcErr *media.ServiceError
		if !errors.As(execErr, &svcErr) || svcErr == nil {
			t.Fatalf("expected *media.ServiceError, got %T (%v)", execErr, execErr)
		}
		var rec media.ExecutionRecord
		for _, st := range []media.ExecutionStatus{media.ExecStatusFailed, media.ExecStatusPendingVerification} {
			if list := execStore.ListByStatus(st); len(list) > 0 {
				rec = list[0]
				break
			}
		}
		return svcErr, rec, execStore
	}

	for _, n := range []int{1, 2} {
		n := n
		t.Run(fmt.Sprintf("all_slots_terminal_failed_n=%d_returns_400_and_zero_recovery_next", n), func(t *testing.T) {
			t.Parallel()
			svcErr, rec, execStore := runScenario(t, n, func(w http.ResponseWriter, _ *http.Request, jobID string) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `[{"result":{"data":{"json":{"jobId":%q,"status":"failed","error":"content_policy moderation blocked"}}}}]`, jobID)
			})
			if svcErr.HTTPStatus != http.StatusBadRequest || svcErr.Code != "content_policy_violation" {
				t.Fatalf("n=%d expected 400 content_policy_violation, got %d %s (%s)", n, svcErr.HTTPStatus, svcErr.Code, svcErr.Message)
			}
			if rec.Status != media.ExecStatusFailed || rec.RecoveryNextAtS != 0 {
				t.Fatalf("n=%d expected failed with recovery_next_at_s=0, got %+v", n, rec)
			}
			if pending := execStore.ListByStatus(media.ExecStatusPendingVerification); len(pending) != 0 {
				t.Fatalf("n=%d expected 0 pending records, got %d", n, len(pending))
			}
		})
	}

	t.Run("partial_success_and_failure_conflict_stays_pending_verification", func(t *testing.T) {
		t.Parallel()
		svcErr, rec, _ := runScenario(t, 2, func(w http.ResponseWriter, _ *http.Request, jobID string) {
			w.Header().Set("Content-Type", "application/json")
			if jobID == "job-term-1" {
				_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"id":"img-1","jobId":"job-term-1","status":"completed","imageUrl":"/img/slot1.png"}}}}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"job-term-2","status":"failed","error":"content_policy moderation blocked"}}}}]`))
		})
		if svcErr.HTTPStatus != http.StatusBadGateway || svcErr.Code != media.ErrCodeVerificationPending {
			t.Fatalf("expected 502 verification_pending on partial conflict, got %d %s", svcErr.HTTPStatus, svcErr.Code)
		}
		if rec.Status != media.ExecStatusPendingVerification {
			t.Fatalf("expected pending_verification on partial conflict, got %+v", rec)
		}
	})

	t.Run("slot1_failed_slot2_poll_500_stays_pending_verification", func(t *testing.T) {
		t.Parallel()
		svcErr, rec, _ := runScenario(t, 2, func(w http.ResponseWriter, _ *http.Request, jobID string) {
			if jobID == "job-term-1" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"jobId":"job-term-1","status":"failed","error":"content_policy moderation blocked"}}}}]`))
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"temporary 500"}`))
		})
		if svcErr.HTTPStatus != http.StatusBadGateway || svcErr.Code != media.ErrCodeVerificationPending {
			t.Fatalf("expected 502 verification_pending when slot 2 poll errors, got %d %s", svcErr.HTTPStatus, svcErr.Code)
		}
		if rec.Status != media.ExecStatusPendingVerification || rec.RecoveryNextAtS <= 0 {
			t.Fatalf("expected scheduled pending_verification, got %+v", rec)
		}
	})
}

// TestOpsP6_WaveB_GenerateSyncContradictoryPayload 覆盖 B-W3：
// igly 同步模式（generateSync）在 status=failed 但同时携带非空 imageUrl 时，视为矛盾结果，
// 必须返回 Accepted=true, UncertainAcceptance=true, Code=verification_pending 并包装 ErrUncertainUpstreamAcceptance，绝不判 failed。
func TestOpsP6_WaveB_GenerateSyncContradictoryPayload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	upstream := testkit.NewMockUpstream(t)
	tr := newGoTransportForTest(t)

	upstream.Handle(http.MethodPost, "/api/trpc/imageGeneration.generate", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"result":{"data":{"json":{"id":"sync-contradict-1","status":"failed","error":"content_policy","imageUrl":"/cdn/contradict.png"}}}}]`))
	})

	plugin := New(tr, WithBaseURL(upstream.BaseURL()))
	_, err := plugin.Generate(ctx, channels.ImageRequest{
		Model:   "igly-flash",
		Prompt:  "contradictory sync response",
		N:       1,
		Account: map[string]any{"session_token": "igly-sync-sess"},
	})
	if err == nil {
		t.Fatal("expected error for contradictory sync response")
	}
	var pe *media.ProviderError
	if !errors.As(err, &pe) || pe == nil {
		t.Fatalf("expected *media.ProviderError, got %T (%v)", err, err)
	}
	if !pe.Accepted || !pe.UncertainAcceptance || pe.TerminalFailed || pe.Code != media.ErrCodeVerificationPending || !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
		t.Fatalf("expected uncertain pending error on failed+imageUrl sync payload, got %+v (err=%v)", pe, err)
	}
}

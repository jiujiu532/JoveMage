package vivify_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/vivify"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func TestOpsP6_VivifyOnAcceptedOrderAndFaultTolerance(t *testing.T) {
	t.Parallel()

	t.Run("single_and_multi_image_order", func(t *testing.T) {
		t.Parallel()
		for _, n := range []int{1, 3} {
			n := n
			t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
				t.Parallel()
				upstream := testkit.NewMockUpstream(t)
				tr := transport.NewGoTransport()
				t.Cleanup(func() { _ = tr.Close() })

				var (
					mu            sync.Mutex
					events        []string
					generateCount atomic.Int32
					queryCount    atomic.Int32
					downloadCount atomic.Int32
					checkpoints   []channels.AcceptanceCheckpoint
				)

				frames := make([][]byte, n)
				urls := make([]string, n)
				for i := 0; i < n; i++ {
					frames[i] = samplePNGBytes(t, 2+i, 2+i, color.RGBA{R: uint8(40 * (i + 1)), G: 90, B: 180, A: 255})
					path := fmt.Sprintf("/cdn/p6-%d.png", i)
					urls[i] = path
					imgData := frames[i]
					upstream.Handle(http.MethodGet, path, func(w http.ResponseWriter, _ *http.Request) {
						downloadCount.Add(1)
						mu.Lock()
						events = append(events, "download")
						mu.Unlock()
						w.Header().Set("Content-Type", "image/png")
						_, _ = w.Write(imgData)
					})
				}

				taskID := fmt.Sprintf("viv_task_n_%d", n)
				upstream.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, _ *http.Request) {
					generateCount.Add(1)
					mu.Lock()
					events = append(events, "generate")
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code": 0,
						"data": map[string]any{
							"id":     taskID,
							"status": "pending",
						},
					})
				})
				upstream.Handle(http.MethodPost, "/api/ai/query", func(w http.ResponseWriter, _ *http.Request) {
					hit := queryCount.Add(1)
					mu.Lock()
					events = append(events, "query")
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					if hit == 1 {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"code": 0,
							"data": map[string]any{"id": taskID, "status": "processing"},
						})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code": 0,
						"data": map[string]any{
							"id":         taskID,
							"status":     "completed",
							"taskResult": map[string]any{"results": urls},
						},
					})
				})

				plugin := vivify.NewPlugin(vivify.Config{
					BaseURL:      upstream.BaseURL(),
					Transport:    tr,
					PollInterval: 5 * time.Millisecond,
					PollTimeout:  2 * time.Second,
				})

				res, err := plugin.Generate(context.Background(), channels.ImageRequest{
					Model:       "vivify-gpt-image-2",
					Prompt:      "aurora over fjord",
					N:           n,
					AccessToken: "sess_viv_p6_ok",
					OnAccepted: func(_ context.Context, cp channels.AcceptanceCheckpoint) error {
						mu.Lock()
						events = append(events, "on_accepted")
						checkpoints = append(checkpoints, cp)
						mu.Unlock()
						return nil
					},
				})
				if err != nil {
					t.Fatalf("Generate failed: %v", err)
				}
				if generateCount.Load() != 1 {
					t.Fatalf("generateCount = %d, want 1", generateCount.Load())
				}
				if queryCount.Load() != 2 {
					t.Fatalf("queryCount = %d, want 2", queryCount.Load())
				}
				if int(downloadCount.Load()) != n {
					t.Fatalf("downloadCount = %d, want %d", downloadCount.Load(), n)
				}

				mu.Lock()
				gotEvents := append([]string(nil), events...)
				gotCPs := append([]channels.AcceptanceCheckpoint(nil), checkpoints...)
				mu.Unlock()

				if len(gotEvents) < 3 || gotEvents[0] != "generate" || gotEvents[1] != "on_accepted" || gotEvents[2] != "query" {
					t.Fatalf("unexpected call order: %v (want generate -> on_accepted -> query ...)", gotEvents)
				}
				if len(gotCPs) != 1 {
					t.Fatalf("len(checkpoints) = %d, want 1", len(gotCPs))
				}
				cp := gotCPs[0]
				if cp.ChannelID != vivify.ChannelID || cp.LineID != vivify.LineID ||
					cp.Mode != channels.RecoveryModeVivifyTask || cp.ExpectedCount != n ||
					!cp.Complete || len(cp.TaskIDs) != 1 || cp.TaskIDs[0] != taskID ||
					cp.ProviderBaseURL != vivify.NormalizeBaseURL(upstream.BaseURL()) {
					t.Fatalf("unexpected AcceptanceCheckpoint: %+v", cp)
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

	t.Run("on_accepted_error_never_retries_and_delivers_or_marks_uncertain", func(t *testing.T) {
		t.Parallel()
		pngBytes := samplePNGBytes(t, 3, 3, color.RGBA{R: 10, G: 200, B: 120, A: 255})

		// 子场景 A：OnAccepted 返回错误，后续取图成功 -> 正常交付且 0 重提
		upstreamOK := testkit.NewMockUpstream(t)
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })

		var genHits atomic.Int32
		upstreamOK.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, _ *http.Request) {
			genHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv_cp_err_ok","status":"pending"}}`))
		})
		upstreamOK.Handle(http.MethodPost, "/api/ai/query", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv_cp_err_ok","status":"completed","taskResult":{"results":["/cdn/ok.png"]}}}`))
		})
		upstreamOK.Handle(http.MethodGet, "/cdn/ok.png", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		})

		pOK := vivify.NewPlugin(vivify.Config{BaseURL: upstreamOK.BaseURL(), Transport: tr, PollInterval: 5 * time.Millisecond})
		res, err := pOK.Generate(context.Background(), channels.ImageRequest{
			Model:       "vivify-gpt-image-2",
			Prompt:      "checkpoint write failure tolerance",
			N:           1,
			AccessToken: "sess_tok",
			OnAccepted: func(_ context.Context, _ channels.AcceptanceCheckpoint) error {
				return errors.New("db temporarily locked")
			},
		})
		if err != nil {
			t.Fatalf("expected normal delivery even when OnAccepted fails, got err: %v", err)
		}
		if genHits.Load() != 1 || len(res.Images) != 1 || !bytes.Equal(res.Images[0].Bytes, pngBytes) {
			t.Fatalf("unexpected delivery after OnAccepted error: genHits=%d len=%d", genHits.Load(), len(res.Images))
		}

		// 子场景 B：OnAccepted 返回错误且后续查询失败 -> 绝不重提，返回 UncertainAcceptance
		upstreamFail := testkit.NewMockUpstream(t)
		var genHitsFail atomic.Int32
		upstreamFail.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, _ *http.Request) {
			genHitsFail.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv_cp_err_fail","status":"pending"}}`))
		})
		upstreamFail.Handle(http.MethodPost, "/api/ai/query", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"upstream 500 during poll"}`))
		})

		pFail := vivify.NewPlugin(vivify.Config{BaseURL: upstreamFail.BaseURL(), Transport: tr, PollInterval: 5 * time.Millisecond})
		_, failErr := pFail.Generate(context.Background(), channels.ImageRequest{
			Model:       "vivify-gpt-image-2",
			Prompt:      "checkpoint error then poll fail",
			N:           1,
			AccessToken: "sess_tok",
			OnAccepted: func(_ context.Context, _ channels.AcceptanceCheckpoint) error {
				return errors.New("db busy")
			},
		})
		var pe *media.ProviderError
		if !errors.As(failErr, &pe) || !pe.Accepted || !pe.UncertainAcceptance || !errors.Is(failErr, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected Accepted+UncertainAcceptance ProviderError, got %+v (err=%v)", pe, failErr)
		}
		if genHitsFail.Load() != 1 {
			t.Fatalf("must never resubmit after OnAccepted error; genHits=%d", genHitsFail.Load())
		}
	})
}

func TestOpsP6_VivifyOutputCountIntegrityNoSilentTruncation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		requested int
		returned  []string
	}{
		{name: "short_count_1_of_2", requested: 2, returned: []string{"/cdn/a.png"}},
		{name: "excess_count_2_for_1", requested: 1, returned: []string{"/cdn/a.png", "/cdn/b.png"}},
		{name: "excess_count_3_for_2", requested: 2, returned: []string{"/cdn/a.png", "/cdn/b.png", "/cdn/c.png"}},
		{name: "zero_urls_for_1", requested: 1, returned: nil},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			upstream := testkit.NewMockUpstream(t)
			tr := transport.NewGoTransport()
			t.Cleanup(func() { _ = tr.Close() })

			var downloadCount atomic.Int32
			upstream.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv_cnt_1","status":"pending"}}`))
			})
			upstream.Handle(http.MethodPost, "/api/ai/query", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"id":         "viv_cnt_1",
						"status":     "completed",
						"taskResult": map[string]any{"results": tc.returned},
					},
				})
			})
			upstream.SetFallback(func(w http.ResponseWriter, _ *http.Request) {
				downloadCount.Add(1)
				w.WriteHeader(http.StatusOK)
			})

			plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr, PollInterval: 5 * time.Millisecond})
			_, err := plugin.Generate(context.Background(), channels.ImageRequest{
				Model:       "vivify-gpt-image-2",
				Prompt:      "strict count check",
				N:           tc.requested,
				AccessToken: "sess_tok",
			})
			var pe *media.ProviderError
			if !errors.As(err, &pe) {
				t.Fatalf("expected *media.ProviderError, got %T (%v)", err, err)
			}
			if !pe.Accepted || !pe.UncertainAcceptance || pe.Code != media.ErrCodeVerificationPending || pe.UpstreamID != "viv_cnt_1" {
				t.Fatalf("unexpected count mismatch ProviderError: %+v", pe)
			}
			if !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
				t.Fatalf("expected ErrUncertainUpstreamAcceptance, got %v", err)
			}
			if downloadCount.Load() != 0 {
				t.Fatalf("must reject mismatched output count before downloading; downloadCount=%d", downloadCount.Load())
			}
		})
	}
}

func TestOpsP6_VivifyPollAcceptedTaskMatrix(t *testing.T) {
	t.Parallel()

	secretSess := "viv_p6_poll_secret_token_9988"
	png1 := samplePNGBytes(t, 2, 2, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	png2 := samplePNGBytes(t, 3, 3, color.RGBA{R: 0, G: 255, B: 0, A: 255})
	png3 := samplePNGBytes(t, 4, 4, color.RGBA{R: 0, G: 0, B: 255, A: 255})

	newHarness := func(t *testing.T, queryHandler http.HandlerFunc) (*vivify.Plugin, *atomic.Int32, *atomic.Int32, *atomic.Int32, *testkit.MockUpstream) {
		t.Helper()
		upstream := testkit.NewMockUpstream(t)
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })

		var genCount, queryCount, dlCount atomic.Int32
		upstream.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, _ *http.Request) {
			genCount.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		})
		upstream.Handle(http.MethodPost, "/api/ai/query", func(w http.ResponseWriter, r *http.Request) {
			queryCount.Add(1)
			queryHandler(w, r)
		})
		for idx, data := range [][]byte{png1, png2, png3} {
			d := data
			upstream.Handle(http.MethodGet, fmt.Sprintf("/cdn/img-%d.png", idx+1), func(w http.ResponseWriter, _ *http.Request) {
				dlCount.Add(1)
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(d)
			})
		}
		upstream.Handle(http.MethodGet, "/cdn/corrupt.png", func(w http.ResponseWriter, _ *http.Request) {
			dlCount.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("not-a-valid-png"))
		})

		plugin := vivify.NewPlugin(vivify.Config{
			BaseURL:   upstream.BaseURL(),
			Transport: tr,
		})
		return plugin, &genCount, &queryCount, &dlCount, upstream
	}

	baseReq := func(taskID string, count int) channels.UpstreamRecoveryRequest {
		return channels.UpstreamRecoveryRequest{
			ChannelID:     vivify.ChannelID,
			LineID:        vivify.LineID,
			Mode:          channels.RecoveryModeVivifyTask,
			ExpectedCount: count,
			TaskIDs:       []string{taskID},
			Account:       map[string]any{"source_type": "vivify", "session_token": secretSess},
		}
	}

	t.Run("pending_single_shot", func(t *testing.T) {
		t.Parallel()
		plugin, genCnt, queryCnt, dlCnt, _ := newHarness(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"task_pend_1","status":"processing"}}`))
		})
		res, err := plugin.PollAcceptedTask(context.Background(), baseReq("task_pend_1", 2))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != channels.UpstreamPollPending || res.UpstreamID != "task_pend_1" {
			t.Fatalf("unexpected pending result: %+v", res)
		}
		if genCnt.Load() != 0 || queryCnt.Load() != 1 || dlCnt.Load() != 0 {
			t.Fatalf("counts mismatch: gen=%d query=%d dl=%d", genCnt.Load(), queryCnt.Load(), dlCnt.Load())
		}
	})

	t.Run("succeeded_multi_in_exact_order", func(t *testing.T) {
		t.Parallel()
		plugin, genCnt, queryCnt, dlCnt, _ := newHarness(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"task_ok_3","status":"completed","taskResult":{"results":["/cdn/img-1.png","/cdn/img-2.png","/cdn/img-3.png"]}}}`))
		})
		res, err := plugin.PollAcceptedTask(context.Background(), baseReq("task_ok_3", 3))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != channels.UpstreamPollSucceeded || len(res.Images) != 3 {
			t.Fatalf("unexpected succeeded result: status=%s len=%d", res.Status, len(res.Images))
		}
		if !bytes.Equal(res.Images[0].Bytes, png1) || !bytes.Equal(res.Images[1].Bytes, png2) || !bytes.Equal(res.Images[2].Bytes, png3) {
			t.Fatalf("recovered images out of order")
		}
		if genCnt.Load() != 0 || queryCnt.Load() != 1 || dlCnt.Load() != 3 {
			t.Fatalf("counts mismatch: gen=%d query=%d dl=%d", genCnt.Load(), queryCnt.Load(), dlCnt.Load())
		}
	})

	t.Run("failed_terminal_without_urls", func(t *testing.T) {
		t.Parallel()
		plugin, genCnt, queryCnt, dlCnt, _ := newHarness(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"task_fail_1","status":"failed","failReason":"content moderation rejected"}}`))
		})
		res, err := plugin.PollAcceptedTask(context.Background(), baseReq("task_fail_1", 1))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != channels.UpstreamPollFailed || res.UpstreamID != "task_fail_1" {
			t.Fatalf("unexpected failed result: %+v", res)
		}
		if genCnt.Load() != 0 || queryCnt.Load() != 1 || dlCnt.Load() != 0 {
			t.Fatalf("counts mismatch: gen=%d query=%d dl=%d", genCnt.Load(), queryCnt.Load(), dlCnt.Load())
		}
	})

	t.Run("429_propagates_retry_after_and_is_uncertain", func(t *testing.T) {
		t.Parallel()
		plugin, genCnt, queryCnt, dlCnt, _ := newHarness(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "45")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprintf(w, `{"error":"rate limit for %s"}`, secretSess)
		})
		res, err := plugin.PollAcceptedTask(context.Background(), baseReq("task_429", 1))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != channels.UpstreamPollUncertain || res.RetryAfter != 45*time.Second {
			t.Fatalf("expected UpstreamPollUncertain with RetryAfter=45s, got %+v", res)
		}
		if res.Err != nil {
			testkit.AssertNoSecrets(t, "429 poll err", res.Err.Error(), secretSess)
		}
		if genCnt.Load() != 0 || queryCnt.Load() != 1 || dlCnt.Load() != 0 {
			t.Fatalf("counts mismatch: gen=%d query=%d dl=%d", genCnt.Load(), queryCnt.Load(), dlCnt.Load())
		}
	})

	t.Run("401_403_404_non_json_empty_never_failed", func(t *testing.T) {
		t.Parallel()
		badCases := []struct {
			name   string
			status int
			body   string
		}{
			{name: "401", status: http.StatusUnauthorized, body: `{"error":"unauthorized ` + secretSess + `"}`},
			{name: "403", status: http.StatusForbidden, body: `{"error":"forbidden"}`},
			{name: "404", status: http.StatusNotFound, body: `{"error":"task not found"}`},
			{name: "non_json", status: http.StatusOK, body: `<html>gateway error</html>`},
			{name: "empty_body", status: http.StatusOK, body: ``},
			{name: "empty_status", status: http.StatusOK, body: `{"code":0,"data":{"id":"task_bad"}}`},
		}
		for _, bc := range badCases {
			bc := bc
			t.Run(bc.name, func(t *testing.T) {
				t.Parallel()
				plugin, genCnt, queryCnt, dlCnt, _ := newHarness(t, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(bc.status)
					_, _ = w.Write([]byte(bc.body))
				})
				res, err := plugin.PollAcceptedTask(context.Background(), baseReq("task_bad", 1))
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				if res.Status != channels.UpstreamPollUncertain {
					t.Fatalf("%s: status = %s, want uncertain", bc.name, res.Status)
				}
				if res.Err != nil {
					testkit.AssertNoSecrets(t, bc.name, res.Err.Error(), secretSess)
				}
				if genCnt.Load() != 0 || queryCnt.Load() != 1 || dlCnt.Load() != 0 {
					t.Fatalf("%s counts mismatch: gen=%d query=%d dl=%d", bc.name, genCnt.Load(), queryCnt.Load(), dlCnt.Load())
				}
			})
		}
	})

	t.Run("task_id_mismatch_uncertain", func(t *testing.T) {
		t.Parallel()
		plugin, genCnt, queryCnt, dlCnt, _ := newHarness(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"task_other_999","status":"completed","taskResult":{"results":["/cdn/img-1.png"]}}}`))
		})
		res, err := plugin.PollAcceptedTask(context.Background(), baseReq("task_expected_1", 1))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != channels.UpstreamPollUncertain || res.ReasonCode != "upstream_task_id_mismatch" {
			t.Fatalf("expected upstream_task_id_mismatch, got %+v", res)
		}
		if genCnt.Load() != 0 || queryCnt.Load() != 1 || dlCnt.Load() != 0 {
			t.Fatalf("counts mismatch: gen=%d query=%d dl=%d", genCnt.Load(), queryCnt.Load(), dlCnt.Load())
		}
	})

	t.Run("short_and_excess_output_count_no_truncation", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			count int
			urls  []string
		}{
			{name: "short_1_of_2", count: 2, urls: []string{"/cdn/img-1.png"}},
			{name: "excess_3_for_2", count: 2, urls: []string{"/cdn/img-1.png", "/cdn/img-2.png", "/cdn/img-3.png"}},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				plugin, genCnt, queryCnt, dlCnt, _ := newHarness(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code": 0,
						"data": map[string]any{
							"id":         "task_cnt",
							"status":     "completed",
							"taskResult": map[string]any{"results": tc.urls},
						},
					})
				})
				res, err := plugin.PollAcceptedTask(context.Background(), baseReq("task_cnt", tc.count))
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				if res.Status != channels.UpstreamPollUncertain || res.ReasonCode != "output_count_mismatch" {
					t.Fatalf("%s: expected output_count_mismatch, got %+v", tc.name, res)
				}
				if genCnt.Load() != 0 || queryCnt.Load() != 1 || dlCnt.Load() != 0 {
					t.Fatalf("%s counts mismatch: gen=%d query=%d dl=%d", tc.name, genCnt.Load(), queryCnt.Load(), dlCnt.Load())
				}
			})
		}
	})

	t.Run("corrupt_image_download_uncertain", func(t *testing.T) {
		t.Parallel()
		plugin, genCnt, queryCnt, dlCnt, _ := newHarness(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"task_corrupt","status":"completed","taskResult":{"results":["/cdn/img-1.png","/cdn/corrupt.png"]}}}`))
		})
		res, err := plugin.PollAcceptedTask(context.Background(), baseReq("task_corrupt", 2))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != channels.UpstreamPollUncertain || len(res.Images) != 0 {
			t.Fatalf("expected uncertain with 0 images on corrupt download, got %+v", res)
		}
		if genCnt.Load() != 0 || queryCnt.Load() != 1 || dlCnt.Load() != 2 {
			t.Fatalf("counts mismatch: gen=%d query=%d dl=%d", genCnt.Load(), queryCnt.Load(), dlCnt.Load())
		}
	})

	t.Run("invalid_request_and_proxy_down_zero_outbound", func(t *testing.T) {
		t.Parallel()
		plugin, genCnt, queryCnt, dlCnt, _ := newHarness(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		for _, badReq := range []channels.UpstreamRecoveryRequest{
			{Mode: channels.RecoveryModeIglyQueued, ExpectedCount: 1, TaskIDs: []string{"t1"}},
			{Mode: channels.RecoveryModeVivifyTask, ExpectedCount: 1, TaskIDs: nil},
			{Mode: channels.RecoveryModeVivifyTask, ExpectedCount: 1, TaskIDs: []string{"t1", "t2"}},
			{Mode: channels.RecoveryModeVivifyTask, ExpectedCount: 0, TaskIDs: []string{"t1"}},
			{Mode: channels.RecoveryModeVivifyTask, ExpectedCount: 1, TaskIDs: []string{"   "}},
		} {
			res, err := plugin.PollAcceptedTask(context.Background(), badReq)
			if err != nil || res.Status != channels.UpstreamPollUncertain {
				t.Fatalf("badReq=%+v expected uncertain, got res=%+v err=%v", badReq, res, err)
			}
		}

		proxy := testkit.NewMockProxy(t, "px_user", "p_secret")
		proxy.SetAvailable(false)
		pxReq := baseReq("task_px", 1)
		pxReq.Proxy = proxy.ProxyURL()
		pxReq.RequireProxy = true
		pxRes, err := plugin.PollAcceptedTask(context.Background(), pxReq)
		if err != nil || pxRes.Status != channels.UpstreamPollUncertain || pxRes.ReasonCode != "proxy_unavailable" {
			t.Fatalf("expected proxy_unavailable uncertain, got res=%+v err=%v", pxRes, err)
		}
		if pxRes.Err != nil {
			testkit.AssertNoSecrets(t, "proxy err", pxRes.Err.Error(), "p_secret", secretSess)
		}
		if genCnt.Load() != 0 || queryCnt.Load() != 0 || dlCnt.Load() != 0 {
			t.Fatalf("expected 0 upstream hits, got gen=%d query=%d dl=%d", genCnt.Load(), queryCnt.Load(), dlCnt.Load())
		}
	})
}

// TestOpsP6_VivifyTerminalFailedThroughImageService 验证已受理的 Vivify 任务明确整单终态失败（0 输出）
// 经 ImageService.Execute 直返原错误码（如 400 content_policy_violation）而非 502 pending，且 recovery_next_at_s=0；
// 同时确认失败状态伴随输出 URL 冲突或轮询 500 仍强制进入 pending_verification。
func TestOpsP6_VivifyTerminalFailedThroughImageService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	runScenario := func(t *testing.T, queryHandler http.HandlerFunc) (*media.ServiceError, media.ExecutionRecord, *media.SQLExecutionStore) {
		t.Helper()
		upstream := testkit.NewMockUpstream(t)
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })

		upstream.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv_term_1","status":"pending"}}`))
		})
		upstream.Handle(http.MethodPost, "/api/ai/query", queryHandler)

		plugin := vivify.NewPlugin(vivify.Config{
			BaseURL:      upstream.BaseURL(),
			Transport:    tr,
			PollInterval: 5 * time.Millisecond,
			PollTimeout:  2 * time.Second,
		})

		sqlStore, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
			Backend:    storage.BackendSQLite,
			DSN:        filepath.Join(t.TempDir(), "vivify_term.db"),
			Mode:       storage.OpenModeInitializeFresh,
			InstanceID: "inst-viv-term",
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
				"id":            "acc-viv-term",
				"source_type":   "vivify",
				"channel_id":    "vivify",
				"user_id":       "uid-viv-term",
				"session_token": "sess-viv-term",
				"status":        accounts.StatusNormal,
				"quota":         100,
			},
		}, accounts.PoolConfig{})

		svc, err := media.NewImageService(media.ImageServiceConfig{
			ExecutionLedger: execStore,
			ResolveModel: func(modelID string) (media.ResolvedModel, bool) {
				return media.ResolvedModel{
					ID:             modelID,
					ChannelID:      vivify.ChannelID,
					LineID:         vivify.LineID,
					OwnedBy:        vivify.ChannelID,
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
					Model:       req.Model.ID,
					Prompt:      req.Prompt,
					N:           req.N,
					Account:     req.AccountProviderView,
					OnAccepted:  onAcc,
					Proxy:       req.ProxyURL,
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
			CallerID:       "key-viv-term",
			IdempotencyKey: "idem-viv-term",
			Operation:      media.OpGenerate,
			Model:          "vivify-gpt-image-2",
			Prompt:         "policy test prompt",
			N:              1,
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

	t.Run("terminal_failed_zero_urls_returns_original_400_and_zero_recovery_next", func(t *testing.T) {
		t.Parallel()
		svcErr, rec, execStore := runScenario(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv_term_1","status":"failed","failReason":"content_policy violation blocked"}}`))
		})
		if svcErr.HTTPStatus != http.StatusBadRequest || svcErr.Code != "content_policy_violation" {
			t.Fatalf("expected 400 content_policy_violation, got %d %s (%s)", svcErr.HTTPStatus, svcErr.Code, svcErr.Message)
		}
		if rec.Status != media.ExecStatusFailed || rec.RecoveryNextAtS != 0 {
			t.Fatalf("expected failed with recovery_next_at_s=0, got %+v", rec)
		}
		if pending := execStore.ListByStatus(media.ExecStatusPendingVerification); len(pending) != 0 {
			t.Fatalf("expected 0 pending records, got %d", len(pending))
		}
	})

	t.Run("failed_status_with_urls_conflict_stays_pending_verification", func(t *testing.T) {
		t.Parallel()
		svcErr, rec, _ := runScenario(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"viv_term_1","status":"failed","failReason":"content_policy","taskResult":{"results":["/cdn/conflict.png"]}}}`))
		})
		if svcErr.HTTPStatus != http.StatusBadGateway || svcErr.Code != media.ErrCodeVerificationPending {
			t.Fatalf("expected 502 verification_pending on failed+urls conflict, got %d %s", svcErr.HTTPStatus, svcErr.Code)
		}
		if rec.Status != media.ExecStatusPendingVerification {
			t.Fatalf("expected pending_verification, got %+v", rec)
		}
	})

	t.Run("poll_http_500_after_accept_stays_pending_verification", func(t *testing.T) {
		t.Parallel()
		svcErr, rec, _ := runScenario(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"temporary upstream 500"}`))
		})
		if svcErr.HTTPStatus != http.StatusBadGateway || svcErr.Code != media.ErrCodeVerificationPending {
			t.Fatalf("expected 502 verification_pending on poll 500, got %d %s", svcErr.HTTPStatus, svcErr.Code)
		}
		if rec.Status != media.ExecStatusPendingVerification || rec.RecoveryNextAtS <= 0 {
			t.Fatalf("expected scheduled pending_verification, got %+v", rec)
		}
	})
}

// TestOpsP6_WaveB_SubmitHTTP200AmbiguousPayloads 覆盖 B-W3：
// Vivify 提交阶段（StageSubmit）上游已返回 HTTP 200 但 code=0 缺 data、响应体为空、截断非 JSON 或空对象时，
// 必须标记 Accepted=true, UncertainAcceptance=true, Code=verification_pending 并包装 ErrUncertainUpstreamAcceptance；
// 非零业务错误码仍按确定性业务失败处理。
func TestOpsP6_WaveB_SubmitHTTP200AmbiguousPayloads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cases := []struct {
		name string
		body string
	}{
		{name: "code_zero_missing_data", body: `{"code":0}`},
		{name: "code_zero_empty_data", body: `{"code":0,"data":{}}`},
		{name: "empty_body", body: ``},
		{name: "truncated_non_json", body: `{"code":0,"data":{"id":"viv-trunc`},
		{name: "empty_json_object", body: `{}`},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			upstream := testkit.NewMockUpstream(t)
			tr := transport.NewGoTransport()
			t.Cleanup(func() { _ = tr.Close() })

			upstream.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			})

			plugin := vivify.NewPlugin(vivify.Config{
				BaseURL:   upstream.BaseURL(),
				Transport: tr,
			})
			_, err := plugin.Generate(ctx, channels.ImageRequest{
				Model:   "vivify-gpt-image-2",
				Prompt:  "ambiguous http 200 submit",
				N:       1,
				Account: map[string]any{"source_type": "vivify", "session_token": "viv-ambig-sess"},
			})
			if err == nil {
				t.Fatalf("%s: expected error", tc.name)
			}
			var pe *media.ProviderError
			if !errors.As(err, &pe) || pe == nil {
				t.Fatalf("%s: expected *media.ProviderError, got %T (%v)", tc.name, err, err)
			}
			if !pe.Accepted || !pe.UncertainAcceptance || pe.Code != media.ErrCodeVerificationPending || !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
				t.Fatalf("%s: expected Accepted+UncertainAcceptance+ErrUncertainUpstreamAcceptance, got %+v", tc.name, pe)
			}
		})
	}

	t.Run("nonzero_biz_code_remains_non_accepted_failure", func(t *testing.T) {
		t.Parallel()
		upstream := testkit.NewMockUpstream(t)
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })

		upstream.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":4001,"message":"prompt violates safety policy"}`))
		})
		plugin := vivify.NewPlugin(vivify.Config{BaseURL: upstream.BaseURL(), Transport: tr})
		_, err := plugin.Generate(ctx, channels.ImageRequest{
			Model:   "vivify-gpt-image-2",
			Prompt:  "explicit biz error",
			N:       1,
			Account: map[string]any{"source_type": "vivify", "session_token": "viv-biz-sess"},
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || pe == nil {
			t.Fatalf("expected *media.ProviderError, got %T (%v)", err, err)
		}
		if pe.Accepted || pe.UncertainAcceptance || errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("nonzero business code must NOT be marked Accepted/UncertainAcceptance, got %+v", pe)
		}
	})
}

package chatgpt

import (
	"context"
	"encoding/base64"
	"errors"
	"image/color"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func TestOpsP6_ChatGPTWebExcessOutputNoSilentTruncation(t *testing.T) {
	t.Parallel()

	outPNG := makeSolidPNG(t, 4, 4, color.NRGBA{R: 20, G: 120, B: 220, A: 255})

	t.Run("single_turn_excess_2_for_n1_uncertain_no_download", func(t *testing.T) {
		t.Parallel()
		var downloadHits atomic.Int32
		sse := "data: " + mustJSON(map[string]any{
			"conversation_id": "conv-web-excess-1",
			"message": map[string]any{
				"author":   map[string]any{"role": "tool"},
				"metadata": map[string]any{"async_task_type": "image_gen"},
				"content": map[string]any{
					"content_type": "multimodal_text",
					"parts": []any{
						map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_out_1"},
						map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_out_2"},
					},
				},
			},
		}) + "\n\ndata: [DONE]\n\n"

		fakeTr := transport.RoundTripFunc(func(_ context.Context, req transport.Request) (transport.Response, error) {
			if strings.HasSuffix(req.URL, ImageConversationPath) {
				return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
			}
			downloadHits.Add(1)
			return transport.Response{Status: http.StatusOK, Body: outPNG}, nil
		})

		plugin := Plugin{Transport: fakeTr, Requirements: StaticRequirements{}, BaseURL: "https://chatgpt.test"}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-web-1",
			LineID:      LineWeb,
			Model:       "gpt-image-2",
			Prompt:      "single image strict count",
			N:           1,
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) {
			t.Fatalf("expected *media.ProviderError, got %T (%v)", err, err)
		}
		if !pe.Accepted || !pe.UncertainAcceptance || pe.Code != media.ErrCodeVerificationPending {
			t.Fatalf("expected Accepted+UncertainAcceptance pending error, got %+v", pe)
		}
		if !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected ErrUncertainUpstreamAcceptance, got %v", err)
		}
		if downloadHits.Load() != 0 {
			t.Fatalf("excess Web assets must be rejected before download; downloadHits=%d", downloadHits.Load())
		}
	})

	t.Run("multi_turn_excess_3_total_for_n2_uncertain", func(t *testing.T) {
		t.Parallel()
		var turn atomic.Int32
		fakeTr := transport.RoundTripFunc(func(_ context.Context, req transport.Request) (transport.Response, error) {
			if strings.HasSuffix(req.URL, ImageConversationPath) {
				n := turn.Add(1)
				parts := []any{
					map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_t1"},
				}
				if n == 2 {
					parts = []any{
						map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_t2a"},
						map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_t2b"},
					}
				}
				sse := "data: " + mustJSON(map[string]any{
					"conversation_id": "conv-web-multi-excess",
					"message": map[string]any{
						"author":   map[string]any{"role": "tool"},
						"metadata": map[string]any{"async_task_type": "image_gen"},
						"content": map[string]any{
							"content_type": "multimodal_text",
							"parts":        parts,
						},
					},
				}) + "\n\ndata: [DONE]\n\n"
				return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
			}
			return transport.Response{Status: http.StatusOK, Body: outPNG}, nil
		})

		plugin := Plugin{Transport: fakeTr, Requirements: StaticRequirements{}, BaseURL: "https://chatgpt.test"}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-web-2",
			LineID:      LineWeb,
			Model:       "gpt-image-2",
			Prompt:      "two images strict count",
			N:           2,
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || !pe.Accepted || !pe.UncertainAcceptance || pe.Code != media.ErrCodeVerificationPending || !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected Accepted+UncertainAcceptance on multi-turn Web excess, got %+v (err=%v)", pe, err)
		}
		if turn.Load() != 2 {
			t.Fatalf("expected 2 turns, got %d", turn.Load())
		}
	})

	t.Run("recovered_assets_excess_rejected_without_truncation", func(t *testing.T) {
		t.Parallel()
		var downloadHits atomic.Int32
		fakeTr := transport.RoundTripFunc(func(_ context.Context, req transport.Request) (transport.Response, error) {
			if strings.Contains(req.URL, ConversationsPath) {
				body := mustJSON(map[string]any{
					"messages": []any{
						map[string]any{
							"author":   map[string]any{"role": "tool", "name": "image_gen"},
							"metadata": map[string]any{"image_gen_async": true},
							"content": map[string]any{
								"parts": []any{
									map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_rec_1"},
									map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "sediment://file_rec_2"},
								},
							},
						},
					},
				})
				return transport.Response{Status: http.StatusOK, Body: []byte(body)}, nil
			}
			downloadHits.Add(1)
			return transport.Response{Status: http.StatusOK, Body: outPNG}, nil
		})

		plugin := Plugin{Transport: fakeTr, Requirements: StaticRequirements{}, BaseURL: "https://chatgpt.test"}
		_, err := plugin.DownloadRecoveredAssets(context.Background(), channels.ImageRequest{
			AccessToken: "refreshed-tok",
		}, &AssetDownloadAuthError{
			LineID:                 LineWeb,
			CanonicalModel:         "gpt-image-2",
			Operation:              string(media.OpGenerate),
			UpstreamID:             "conv-rec-excess",
			ConversationID:         "conv-rec-excess",
			Accepted:               true,
			NeedsConversationFetch: true,
			ExpectedTotal:          1,
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || !pe.Accepted || !pe.UncertainAcceptance || !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected UncertainAcceptance when recovered assets exceed ExpectedTotal, got %+v (err=%v)", pe, err)
		}
		if downloadHits.Load() != 0 {
			t.Fatalf("expected 0 downloads on recovered count mismatch, got %d", downloadHits.Load())
		}
	})
}

func TestOpsP6_ChatGPTCodexExcessOutputAndStreamTruncation(t *testing.T) {
	t.Parallel()

	pngA := makeSolidPNG(t, 4, 4, color.NRGBA{R: 220, G: 30, B: 30, A: 255})
	pngB := makeSolidPNG(t, 4, 4, color.NRGBA{R: 30, G: 220, B: 30, A: 255})
	b64A := base64.StdEncoding.EncodeToString(pngA)
	b64B := base64.StdEncoding.EncodeToString(pngB)

	t.Run("codex_single_turn_excess_2_items_for_n1_no_truncation", func(t *testing.T) {
		t.Parallel()
		sse := "data: " + mustJSON(map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id": "resp-codex-excess-1",
				"output": []any{
					map[string]any{"type": "image_generation_call", "id": "ig_ex_1", "result": b64A},
					map[string]any{"type": "image_generation_call", "id": "ig_ex_2", "result": b64B},
				},
			},
		}) + "\n\ndata: [DONE]\n\n"

		fakeTr := transport.RoundTripFunc(func(_ context.Context, _ transport.Request) (transport.Response, error) {
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
		})
		plugin := Plugin{Transport: fakeTr, BaseURL: "https://chatgpt.test"}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-codex-1",
			LineID:      LineCodex,
			Model:       "codex-gpt-image-2",
			Prompt:      "strict single codex image",
			N:           1,
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) {
			t.Fatalf("expected *media.ProviderError, got %T (%v)", err, err)
		}
		if !pe.Accepted || !pe.UncertainAcceptance || pe.Code != media.ErrCodeVerificationPending || pe.UpstreamID != "resp-codex-excess-1" {
			t.Fatalf("unexpected Codex excess ProviderError: %+v", pe)
		}
		if !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected ErrUncertainUpstreamAcceptance, got %v", err)
		}
	})

	t.Run("codex_multi_turn_excess_3_for_n2_no_truncation", func(t *testing.T) {
		t.Parallel()
		var turn atomic.Int32
		fakeTr := transport.RoundTripFunc(func(_ context.Context, _ transport.Request) (transport.Response, error) {
			n := turn.Add(1)
			output := []any{
				map[string]any{"type": "image_generation_call", "id": "ig_m_1", "result": b64A},
			}
			if n == 2 {
				output = []any{
					map[string]any{"type": "image_generation_call", "id": "ig_m_2", "result": b64A},
					map[string]any{"type": "image_generation_call", "id": "ig_m_3", "result": b64B},
				}
			}
			sse := "data: " + mustJSON(map[string]any{
				"type": "response.completed",
				"response": map[string]any{
					"id":     "resp-codex-multi-ex",
					"output": output,
				},
			}) + "\n\ndata: [DONE]\n\n"
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
		})

		plugin := Plugin{Transport: fakeTr, BaseURL: "https://chatgpt.test"}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-codex-2",
			LineID:      LineCodex,
			Model:       "codex-gpt-image-2",
			Prompt:      "strict two codex images",
			N:           2,
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || !pe.Accepted || !pe.UncertainAcceptance || pe.Code != media.ErrCodeVerificationPending || !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected Accepted+UncertainAcceptance on multi-turn Codex excess, got %+v (err=%v)", pe, err)
		}
	})

	t.Run("codex_stream_truncated_before_terminal_is_uncertain_zero_retry", func(t *testing.T) {
		t.Parallel()
		upstream := testkit.NewMockUpstream(t)
		tr := transport.NewGoTransport()
		t.Cleanup(func() { _ = tr.Close() })

		var postHits atomic.Int32
		upstream.Handle(http.MethodPost, CodexResponsesPath, func(w http.ResponseWriter, _ *http.Request) {
			postHits.Add(1)
			// 仅发 1 张 output_item.done 即关闭流（无 response.completed / [DONE]），且请求 N=2
			writeSSEFrames(w,
				mustJSON(map[string]any{"type": "response.created", "response": map[string]any{"id": "resp-trunc-1"}}),
				mustJSON(map[string]any{
					"type": "response.output_item.done",
					"item": map[string]any{"type": "image_generation_call", "id": "ig_trunc_1", "result": b64A},
				}),
			)
		})

		plugin := Plugin{Transport: tr, BaseURL: upstream.BaseURL()}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-codex-trunc",
			LineID:      LineCodex,
			Model:       "codex-gpt-image-2",
			Prompt:      "truncated stream test",
			N:           2,
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) || !pe.Accepted || !pe.UncertainAcceptance || pe.Code != media.ErrCodeVerificationPending || !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected Accepted+UncertainAcceptance on Codex stream truncation, got %+v (err=%v)", pe, err)
		}
		if postHits.Load() != 1 {
			t.Fatalf("must not launch turn 2 after truncated stream; postHits=%d", postHits.Load())
		}
	})

	t.Run("codex_duplicate_done_and_completed_same_id_deduplicated", func(t *testing.T) {
		t.Parallel()
		item := map[string]any{"type": "image_generation_call", "id": "ig_same_1", "result": b64A}
		sse := "data: " + mustJSON(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item}) +
			"\n\ndata: " + mustJSON(map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     "resp-dedup-ok",
				"output": []any{item},
			},
		}) + "\n\ndata: [DONE]\n\n"

		fakeTr := transport.RoundTripFunc(func(_ context.Context, _ transport.Request) (transport.Response, error) {
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
		})
		plugin := Plugin{Transport: fakeTr, BaseURL: "https://chatgpt.test"}
		res, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-codex-dedup",
			LineID:      LineCodex,
			Model:       "codex-gpt-image-2",
			Prompt:      "dedup check",
			N:           1,
		})
		if err != nil {
			t.Fatalf("expected deduplicated item to succeed, got err: %v", err)
		}
		if len(res.Images) != 1 {
			t.Fatalf("len(Images) = %d, want 1", len(res.Images))
		}
	})
}

func TestOpsP6_ChatGPTDoesNotImplementUpstreamTaskRecoveryProvider(t *testing.T) {
	t.Parallel()

	var p channels.ImageProvider = Plugin{}
	if _, ok := p.(channels.UpstreamTaskRecoveryProvider); ok {
		t.Fatal("chatgpt.Plugin must NOT implement UpstreamTaskRecoveryProvider (no conversation scanning or codex response_id guessing)")
	}
	if _, ok := p.(AssetDownloadRecoveryProvider); !ok {
		t.Fatal("chatgpt.Plugin must retain AssetDownloadRecoveryProvider")
	}
}

func TestOpsP6_ChatGPTCodexStreamErrorAndIncompletePromotion(t *testing.T) {
	t.Parallel()

	pngA := makeSolidPNG(t, 4, 4, color.NRGBA{R: 180, G: 60, B: 20, A: 255})
	b64A := base64.StdEncoding.EncodeToString(pngA)

	t.Run("error_event_after_collected_image_promoted_to_accepted_pending", func(t *testing.T) {
		t.Parallel()
		sse := "data: " + mustJSON(map[string]any{"type": "response.created", "response": map[string]any{"id": "resp-err-after-img"}}) +
			"\n\ndata: " + mustJSON(map[string]any{
			"type": "response.output_item.done",
			"item": map[string]any{"type": "image_generation_call", "id": "ig_pre_err", "result": b64A},
		}) +
			"\n\ndata: " + mustJSON(map[string]any{
			"type":  "error",
			"error": map[string]any{"code": "server_error", "message": "stream aborted after partial image"},
		}) + "\n\n"

		fakeTr := transport.RoundTripFunc(func(_ context.Context, _ transport.Request) (transport.Response, error) {
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
		})
		plugin := Plugin{Transport: fakeTr, BaseURL: "https://chatgpt.test"}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-codex-err-after",
			LineID:      LineCodex,
			Model:       "codex-gpt-image-2",
			Prompt:      "partial image then error",
			N:           2,
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) {
			t.Fatalf("expected *media.ProviderError, got %T (%v)", err, err)
		}
		if !pe.Accepted || !pe.UncertainAcceptance || pe.Code != media.ErrCodeVerificationPending || pe.UpstreamID != "resp-err-after-img" {
			t.Fatalf("expected Accepted+UncertainAcceptance pending error, got %+v", pe)
		}
		if !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected ErrUncertainUpstreamAcceptance, got %v", err)
		}
	})

	t.Run("response_failed_after_collected_image_marks_accepted_and_never_terminal_failed", func(t *testing.T) {
		t.Parallel()
		sse := "data: " + mustJSON(map[string]any{"type": "response.created", "response": map[string]any{"id": "resp-fail-after-img"}}) +
			"\n\ndata: " + mustJSON(map[string]any{
			"type": "response.output_item.done",
			"item": map[string]any{"type": "image_generation_call", "id": "ig_pre_fail", "result": b64A},
		}) +
			"\n\ndata: " + mustJSON(map[string]any{
			"type": "response.failed",
			"response": map[string]any{
				"id":    "resp-fail-after-img",
				"error": map[string]any{"code": "content_policy_violation", "message": "safety system rejected second image"},
			},
		}) + "\n\n"

		fakeTr := transport.RoundTripFunc(func(_ context.Context, _ transport.Request) (transport.Response, error) {
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
		})
		plugin := Plugin{Transport: fakeTr, BaseURL: "https://chatgpt.test"}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-codex-fail-after",
			LineID:      LineCodex,
			Model:       "codex-gpt-image-2",
			Prompt:      "partial image then response.failed",
			N:           2,
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) {
			t.Fatalf("expected *media.ProviderError, got %T (%v)", err, err)
		}
		if !pe.Accepted || pe.TerminalFailed || pe.UpstreamID != "resp-fail-after-img" {
			t.Fatalf("expected Accepted=true and TerminalFailed=false after collected image, got %+v", pe)
		}
	})

	t.Run("response_incomplete_with_response_id_zero_collected_promoted_to_accepted_pending", func(t *testing.T) {
		t.Parallel()
		sse := "data: " + mustJSON(map[string]any{"type": "response.created", "response": map[string]any{"id": "resp-incomplete-1"}}) +
			"\n\ndata: " + mustJSON(map[string]any{
			"type": "response.incomplete",
			"response": map[string]any{
				"id":                 "resp-incomplete-1",
				"incomplete_details": map[string]any{"reason": "max_output_tokens"},
			},
		}) + "\n\n"

		fakeTr := transport.RoundTripFunc(func(_ context.Context, _ transport.Request) (transport.Response, error) {
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
		})
		plugin := Plugin{Transport: fakeTr, BaseURL: "https://chatgpt.test"}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-codex-inc",
			LineID:      LineCodex,
			Model:       "codex-gpt-image-2",
			Prompt:      "incomplete response with id",
			N:           1,
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) {
			t.Fatalf("expected *media.ProviderError, got %T (%v)", err, err)
		}
		if !pe.Accepted || !pe.UncertainAcceptance || pe.Code != media.ErrCodeVerificationPending || pe.UpstreamID != "resp-incomplete-1" {
			t.Fatalf("expected Accepted+UncertainAcceptance on response.incomplete with responseID, got %+v", pe)
		}
		if !errors.Is(err, media.ErrUncertainUpstreamAcceptance) {
			t.Fatalf("expected ErrUncertainUpstreamAcceptance, got %v", err)
		}
	})

	t.Run("response_failed_zero_collected_stays_unaccepted_explicit_reject", func(t *testing.T) {
		t.Parallel()
		sse := "data: " + mustJSON(map[string]any{
			"type": "response.failed",
			"response": map[string]any{
				"id":    "resp-fail-zero",
				"error": map[string]any{"code": "content_policy_violation", "message": "safety system rejected prompt"},
			},
		}) + "\n\n"

		fakeTr := transport.RoundTripFunc(func(_ context.Context, _ transport.Request) (transport.Response, error) {
			return transport.Response{Status: http.StatusOK, Body: []byte(sse)}, nil
		})
		plugin := Plugin{Transport: fakeTr, BaseURL: "https://chatgpt.test"}
		_, err := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: "tok-codex-fail-zero",
			LineID:      LineCodex,
			Model:       "codex-gpt-image-2",
			Prompt:      "clean policy reject",
			N:           1,
		})
		var pe *media.ProviderError
		if !errors.As(err, &pe) {
			t.Fatalf("expected *media.ProviderError, got %T (%v)", err, err)
		}
		if pe.Accepted || pe.UncertainAcceptance || pe.Code != "content_policy_violation" {
			t.Fatalf("expected clean unaccepted content_policy_violation, got %+v", pe)
		}
	})
}

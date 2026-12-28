package chatgpt

import (
	"context"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func TestMeQuotaProbeOKWithQuota(t *testing.T) {
	t.Parallel()
	ft := transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
		switch {
		case req.URL == BaseURL+UserInfoPath && req.Method == "GET":
			if req.Headers["Authorization"] != "Bearer tok-a" {
				t.Fatalf("auth header = %#v", req.Headers)
			}
			return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{
				"email": "a@example.com", "id": "user-a",
			})}, nil
		case req.URL == BaseURL+"/backend-api/conversation/init" && req.Method == "POST":
			if req.Headers["Content-Type"] != "application/json" {
				t.Fatalf("content-type = %#v", req.Headers)
			}
			if !strings.Contains(string(req.Body), `"timezone_offset_min":-480`) {
				t.Fatalf("init body = %s", req.Body)
			}
			return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{
				"limits_progress": []any{
					map[string]any{"feature_name": "image_gen", "remaining": 7, "reset_after": "2026-08-30T00:00:00Z"},
				},
			})}, nil
		}
		return transport.Response{Status: 404}, nil
	})
	result, err := NewMeQuotaProbe(ft).Probe(context.Background(), map[string]any{"access_token": "tok-a"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != channels.ProbeOK || result.Quota == nil || *result.Quota != 7 {
		t.Fatalf("result = %+v", result)
	}
	if result.ImageQuotaUnknown == nil || *result.ImageQuotaUnknown {
		t.Fatalf("image unknown = %+v", result.ImageQuotaUnknown)
	}
	if result.RestoreAt != "2026-08-30T00:00:00Z" {
		t.Fatalf("restore_at = %q", result.RestoreAt)
	}
}

func TestMeQuotaProbeExhausted(t *testing.T) {
	t.Parallel()
	ft := transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
		if req.Method == "GET" {
			return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{"id": "user-a"})}, nil
		}
		return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{
			"limits_progress": []any{
				map[string]any{"feature_name": "image_gen", "remaining": 0},
			},
		})}, nil
	})
	result, err := NewMeQuotaProbe(ft).Probe(context.Background(), map[string]any{"access_token": "tok-a"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != channels.ProbeExhausted || result.Quota == nil || *result.Quota != 0 {
		t.Fatalf("result = %+v", result)
	}
	if result.ImageQuotaUnknown == nil || *result.ImageQuotaUnknown {
		t.Fatalf("exhausted must be known-quota: %+v", result.ImageQuotaUnknown)
	}
}

func TestMeQuotaProbeImageQuotaUnknown(t *testing.T) {
	t.Parallel()
	ft := transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
		if req.Method == "GET" {
			return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{"id": "user-a"})}, nil
		}
		// 无 image_gen 条目 → image_quota_unknown=true，状态仍正常。
		return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{
			"limits_progress": []any{map[string]any{"feature_name": "other", "remaining": 5}},
		})}, nil
	})
	result, err := NewMeQuotaProbe(ft).Probe(context.Background(), map[string]any{"access_token": "tok-a"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != channels.ProbeOK || result.ImageQuotaUnknown == nil || !*result.ImageQuotaUnknown {
		t.Fatalf("result = %+v", result)
	}
	if result.Quota == nil || *result.Quota != 0 {
		t.Fatalf("unknown quota must carry 0: %+v", result.Quota)
	}
}

func TestMeQuotaProbeUnauthorized(t *testing.T) {
	t.Parallel()
	ft := transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
		return transport.Response{Status: 401, Body: []byte(`{"error":"invalid_token"}`)}, nil
	})
	result, err := NewMeQuotaProbe(ft).Probe(context.Background(), map[string]any{"access_token": "dead"})
	if err == nil {
		t.Fatal("expected auth error")
	}
	if result.Outcome != channels.ProbeInvalid {
		t.Fatalf("outcome = %+v", result.Outcome)
	}
}

func TestMeQuotaProbeMissingTokenInvalid(t *testing.T) {
	t.Parallel()
	result, err := NewMeQuotaProbe(transport.NewFakeTransport(nil)).Probe(context.Background(), map[string]any{})
	if err == nil || result.Outcome != channels.ProbeInvalid {
		t.Fatalf("result = %+v err=%v", result, err)
	}
}

func TestMeQuotaProbeCanceledContext(t *testing.T) {
	t.Parallel()
	ft := transport.NewFakeTransport(func(context.Context, transport.Request) (transport.Response, error) {
		return transport.Response{Status: 200, Body: []byte(`{}`)}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewMeQuotaProbe(ft).Probe(ctx, map[string]any{"access_token": "tok-a"}); err == nil {
		t.Fatal("canceled ctx must error")
	}
}

func TestMeQuotaProbeNullRemainingStaysUnknown(t *testing.T) {
	t.Parallel()
	ft := transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
		if req.Method == "GET" {
			return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{"id": "user-a"})}, nil
		}
		return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{
			"limits_progress": []any{
				map[string]any{"feature_name": "image_gen", "remaining": nil},
			},
		})}, nil
	})
	result, err := NewMeQuotaProbe(ft).Probe(context.Background(), map[string]any{"access_token": "tok-a"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != channels.ProbeOK || result.ImageQuotaUnknown == nil || !*result.ImageQuotaUnknown {
		t.Fatalf("null remaining must stay unknown + ProbeOK, got %+v", result)
	}
}

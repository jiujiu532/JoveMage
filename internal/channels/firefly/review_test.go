package firefly

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
)

func TestTemporaryHTTPStatusStays503(t *testing.T) {
	t.Parallel()
	rate := ClassifyHTTP(429, nil, "slow down", "submit")
	if rate.Kind != KindTemporary || HTTPStatus(rate) != http.StatusServiceUnavailable {
		t.Fatalf("429 temporary must stay 503, got kind=%s status=%d", rate.Kind, HTTPStatus(rate))
	}
	badGateway := ClassifyHTTP(502, nil, "upstream", "poll")
	if badGateway.Kind != KindTemporary || HTTPStatus(badGateway) != http.StatusServiceUnavailable {
		t.Fatalf("502 temporary must stay 503, got kind=%s status=%d", badGateway.Kind, HTTPStatus(badGateway))
	}
}

func TestUnsupportedVideoDurationRejected(t *testing.T) {
	t.Parallel()
	if _, err := ResolveVideoModel("firefly-sora2-7s-16x9", ""); err == nil {
		t.Fatal("sora duration 7s must be rejected")
	}
}

func TestVideoPayloadsMatchPythonFamilies(t *testing.T) {
	t.Parallel()
	sora, err := ResolveVideoModel("sora2", "")
	if err != nil {
		t.Fatal(err)
	}
	soraPayload, err := BuildVideoPayload(sora, "walk", nil, "blurry")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := soraPayload["camera"].(map[string]any); !ok {
		t.Fatalf("sora camera missing: %#v", soraPayload)
	}
	if soraPayload["debugGenerationEndpoint"] != "" {
		t.Fatalf("debugGenerationEndpoint = %#v", soraPayload["debugGenerationEndpoint"])
	}
	for _, key := range []string{"referenceVideo", "cameraMotionReferenceVideo", "characterReference", "editReferenceVideo"} {
		if soraPayload[key] != nil {
			t.Fatalf("%s = %#v", key, soraPayload[key])
		}
	}
	prompt, _ := soraPayload["prompt"].(string)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(prompt), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["negative_prompt"] != "blurry" || decoded["prompt_text"] != "walk" {
		t.Fatalf("sora prompt json = %#v", decoded)
	}

	veoRef, err := ResolveVideoModel("firefly-veo31-ref", "")
	if err != nil {
		t.Fatal(err)
	}
	veoRefPayload, err := BuildVideoPayload(veoRef, "ref", []string{"a", "b", "c", "d"}, "")
	if err != nil {
		t.Fatal(err)
	}
	blobs := veoRefPayload["referenceBlobs"].([]any)
	if len(blobs) != 3 || blobs[0].(map[string]any)["usage"] != "asset" {
		t.Fatalf("veo-ref blobs = %#v", blobs)
	}

	veo, err := ResolveVideoModel("firefly-veo31", "")
	if err != nil {
		t.Fatal(err)
	}
	veoPayload, err := BuildVideoPayload(veo, "plain", []string{"one", "two"}, "")
	if err != nil {
		t.Fatal(err)
	}
	blobs = veoPayload["referenceBlobs"].([]any)
	if len(blobs) != 2 || blobs[0].(map[string]any)["usage"] != "general" {
		t.Fatalf("veo blobs = %#v", blobs)
	}

	kling, err := ResolveVideoModel("kling3", "")
	if err != nil {
		t.Fatal(err)
	}
	klingPayload, err := BuildVideoPayload(kling, "move", []string{"f1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if klingPayload["generationMetadata"].(map[string]any)["module"] != "image2video" {
		t.Fatalf("kling module = %#v", klingPayload["generationMetadata"])
	}
	if klingPayload["referenceBlobs"].([]any)[0].(map[string]any)["usage"] != "frame" {
		t.Fatalf("kling blobs = %#v", klingPayload["referenceBlobs"])
	}
}

func TestEmptyAccessTokenIsAuthAndRotates(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	repo := accounts.NewMemoryRepository(
		accounts.AccountSnapshot{ID: "ff-a", AccessToken: "placeholder-a", SourceType: "firefly", ChannelID: "firefly", Status: accounts.StatusNormal, Quota: 4, LastRemoteChecked: now},
		accounts.AccountSnapshot{ID: "ff-b", AccessToken: "tok-b", SourceType: "firefly", ChannelID: "firefly", Status: accounts.StatusNormal, Quota: 4, LastRemoteChecked: now},
	)
	pool := accounts.NewPool(repo, accounts.PoolConfig{Now: func() time.Time { return now }, Concurrency: 1})
	plugin := New(newJobTransport(t, jobScript{
		submitStatus: 200,
		submitBody:   map[string]any{"jobId": "job-ok", "links": map[string]any{"result": "https://example/jobs/job-ok"}},
		polls:        []Response{{Status: 200, Body: JSONBody(map[string]any{"status": "SUCCEEDED", "outputs": []any{map[string]any{"image": map[string]any{"presignedUrl": "https://cdn.example/ok.png"}}}})}},
		download:     Response{Status: 200, Body: []byte("OK")},
	}))
	result, err := accounts.NewRunner(pool).Run(context.Background(), accounts.AttemptRequest{
		MaxAttempts: 2,
		Select:      accounts.SelectOptions{Filter: accounts.Filter{ChannelID: "firefly", SourceType: "firefly"}},
	}, func(ctx context.Context, res accounts.Reservation, account accounts.AccountSnapshot) (any, accounts.Outcome, error) {
		req := channels.ImageRequest{Model: "firefly-nano-banana-pro", Prompt: "cat"}
		if account.ID == "ff-a" {
			req.AccessToken = ""
			account.AccessToken = ""
		} else {
			req.AccessToken = account.AccessToken
		}
		return plugin.AttemptImage(ctx, res, account, req)
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.AccountID != "ff-b" || result.Attempts != 2 {
		t.Fatalf("empty token should rotate, got %+v", result)
	}
	first, _ := repo.Get("ff-a")
	if first.Status != accounts.StatusAbnormal {
		t.Fatalf("auth failure status = %s", first.Status)
	}
}

func TestPollMissingURLIsRequestErrorNotPending(t *testing.T) {
	t.Parallel()
	client := Client{Transport: newJobTransport(t, jobScript{
		polls: []Response{{Status: 200, Body: JSONBody(map[string]any{"status": "SUCCEEDED", "outputs": []any{map[string]any{"image": map[string]any{}}}})}},
	})}
	started := time.Now()
	_, err := client.Poll(context.Background(), "tok", JobHandle{ID: "job-empty", PollURL: "https://example/jobs/job-empty", Kind: JobImage})
	if time.Since(started) > 200*time.Millisecond {
		t.Fatalf("missing URL poll waited too long")
	}
	var ferr *Error
	if !errors.As(err, &ferr) || ferr.Kind != KindRequest || !strings.Contains(ferr.Error(), "without image url") {
		t.Fatalf("err=%v", err)
	}
}

func TestRunTimesOutInsteadOfBusyWaiting(t *testing.T) {
	t.Parallel()
	client := Client{
		Transport: newJobTransport(t, jobScript{
			submitStatus: 200,
			submitBody:   map[string]any{"jobId": "job-slow", "links": map[string]any{"result": "https://example/jobs/job-slow"}},
			polls:        []Response{{Status: 200, Body: JSONBody(map[string]any{"status": "RUNNING"})}},
		}),
		Timeout:   40 * time.Millisecond,
		PollEvery: MinPollInterval,
	}
	started := time.Now()
	_, err := client.GenerateImage(context.Background(), channels.ImageRequest{AccessToken: "tok", Model: "firefly-nano-banana-pro", Prompt: "cat"})
	elapsed := time.Since(started)
	if elapsed > 400*time.Millisecond {
		t.Fatalf("timeout path too slow: %s", elapsed)
	}
	var ferr *Error
	if !errors.As(err, &ferr) || ferr.Kind != KindTemporary || !strings.Contains(ferr.Error(), "timed out") {
		t.Fatalf("err=%v", err)
	}
	if HTTPStatus(ferr) != http.StatusServiceUnavailable {
		t.Fatalf("timeout http = %d", HTTPStatus(ferr))
	}
}

func TestRunHonorsShorterCallerDeadline(t *testing.T) {
	t.Parallel()
	client := Client{
		Transport: newJobTransport(t, jobScript{
			submitStatus: 200,
			submitBody:   map[string]any{"jobId": "job-ctx", "links": map[string]any{"result": "https://example/jobs/job-ctx"}},
			polls:        []Response{{Status: 200, Body: JSONBody(map[string]any{"status": "RUNNING"})}},
		}),
		PollEvery: MinPollInterval,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := client.GenerateImage(ctx, channels.ImageRequest{AccessToken: "tok", Model: "firefly-nano-banana-pro", Prompt: "cat"})
	if !errors.Is(err, context.DeadlineExceeded) {
		var ferr *Error
		if !errors.As(err, &ferr) || ferr.Kind != KindTemporary {
			t.Fatalf("expected caller deadline, got %v", err)
		}
	}
}

func TestRefreshCreditsFailureIsNotSwallowed(t *testing.T) {
	t.Parallel()
	token := fakeJWT(map[string]any{"user_id": "acct-1", "exp": 9999999999})
	transport := NewFakeTransport(func(_ context.Context, req Request) (Response, error) {
		switch {
		case strings.Contains(req.URL, "/ims/check/"):
			return Response{Status: 200, Body: JSONBody(map[string]any{"access_token": token, "expires_in": 3600})}, nil
		case strings.Contains(req.URL, "ims-na1.adobelogin.com/ims/profile"):
			return Response{Status: 500, Body: []byte(`{"error":"primary"}`)}, nil
		case strings.Contains(req.URL, "adobeid-na1.services.adobe.com/ims/profile"):
			return Response{Status: 200, Body: JSONBody(map[string]any{"displayName": "Ada", "email": "ada@example.com", "userId": "acct-1"})}, nil
		case strings.Contains(req.URL, "/credits/balance"):
			return Response{Status: 503, Body: []byte(`{"error":"credits down"}`)}, nil
		default:
			t.Fatalf("unexpected url %s", req.URL)
			return Response{}, nil
		}
	})
	_, err := Refresher{Transport: transport}.Refresh(context.Background(), map[string]any{"cookie": "sid=secret-cookie"})
	var ferr *Error
	if !errors.As(err, &ferr) || ferr.Kind != KindTemporary {
		t.Fatalf("credits failure swallowed: %v", err)
	}
}

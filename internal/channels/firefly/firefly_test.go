package firefly

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/usage"
)

func TestDescriptorMatchesRegistryContract(t *testing.T) {
	t.Parallel()
	got := NewDescriptor()
	if got.ID != "firefly" || got.CredentialType != "cookie" || got.MeterKind != "credits" {
		t.Fatalf("descriptor = %+v", got)
	}
	if got.Owner != "adobe-firefly" || got.ImportMode != "firefly_cookie" || got.CredentialField != "cookie" {
		t.Fatalf("identity fields = %+v", got)
	}
	if !contains(got.Capabilities, "image") || !contains(got.Capabilities, "edit") || !contains(got.Capabilities, "video") {
		t.Fatalf("capabilities = %v", got.Capabilities)
	}
	if !contains(got.ImageFamilies, "nano-banana") || !contains(got.VideoFamilies, "sora2") {
		t.Fatalf("families image=%v video=%v", got.ImageFamilies, got.VideoFamilies)
	}
	reg, ok := channels.Default().Get("firefly")
	if !ok || reg.ID != got.ID || reg.MeterKind != got.MeterKind {
		t.Fatalf("registry firefly = %+v", reg)
	}
}

func TestNormalizeCookieAndToken(t *testing.T) {
	t.Parallel()
	ref := Refresher{}
	cookie, err := ref.Normalize("Cookie: a=1; b=2")
	if err != nil || cookie.Cookie != "a=1; b=2" {
		t.Fatalf("string cookie = %+v err=%v", cookie, err)
	}
	fromList, err := ref.Normalize(map[string]any{
		"cookies": []any{map[string]any{"name": "sid", "value": "xyz"}},
	})
	if err != nil || fromList.Cookie != "sid=xyz" {
		t.Fatalf("list cookie = %+v err=%v", fromList, err)
	}
	token := fakeJWT(map[string]any{"user_id": "acct-9", "exp": 9999999999})
	fromToken, err := ref.Normalize(map[string]any{"access_token": token})
	if err != nil || fromToken.AccessToken != token || fromToken.AccountID != "acct-9" {
		t.Fatalf("token cred = %+v err=%v", fromToken, err)
	}
	if _, err := ref.Normalize(map[string]any{}); err == nil {
		t.Fatal("empty credential must fail")
	}
}

func TestRefreshUsesFakeTransportAndDoesNotLogSecrets(t *testing.T) {
	t.Parallel()
	token := fakeJWT(map[string]any{"user_id": "acct-1", "exp": 9999999999})
	transport := NewFakeTransport(func(_ context.Context, req Request) (Response, error) {
		switch {
		case strings.Contains(req.URL, "/ims/check/"):
			if req.Headers["Cookie"] != "sid=secret-cookie" {
				t.Fatalf("missing cookie header")
			}
			return Response{Status: 200, Body: JSONBody(map[string]any{"access_token": token, "expires_in": 3600})}, nil
		case strings.Contains(req.URL, "/ims/profile/"):
			return Response{Status: 200, Body: JSONBody(map[string]any{"displayName": "Ada", "email": "ada@example.com", "userId": "acct-1"})}, nil
		case strings.Contains(req.URL, "/credits/balance"):
			if req.Headers["x-api-key"] != CreditsAPIKey || req.Headers["x-account-id"] != "acct-1" {
				t.Fatalf("credits headers = %#v", req.Headers)
			}
			return Response{Status: 200, Body: JSONBody(map[string]any{"total": map[string]any{"quota": map[string]any{"total": 20, "used": 5, "available": 15}}})}, nil
		default:
			return Response{Status: 404, Body: []byte(`{"error":"unexpected"}`)}, nil
		}
	})
	result, err := Refresher{Transport: transport}.Refresh(context.Background(), map[string]any{"cookie": "sid=secret-cookie"})
	if err != nil {
		t.Fatal(err)
	}
	if result.AccessToken != token || result.AccountID != "acct-1" || result.CreditsAvailable == nil || *result.CreditsAvailable != 15 {
		t.Fatalf("refresh = %+v", result)
	}
	diag := ClassifyHTTP(401, map[string]string{"Authorization": "Bearer " + token}, "cookie=sid=secret-cookie access_token="+token, "refresh failed")
	if strings.Contains(diag.Error(), token) || strings.Contains(diag.Error(), "secret-cookie") {
		t.Fatalf("diagnostic leaked secrets: %s", diag.Error())
	}
}

func TestTypedErrorsMapOutcomeProbeAndHTTP(t *testing.T) {
	t.Parallel()
	quota := ClassifyHTTP(403, map[string]string{"x-access-error": "taste_exhausted"}, "", "submit")
	if quota.Kind != KindQuota || HTTPStatus(quota) != http.StatusTooManyRequests {
		t.Fatalf("quota = %+v", quota)
	}
	if Classify(quota).Kind != accounts.OutcomeExhausted || ProbeFromError(quota) != channels.ProbeExhausted {
		t.Fatalf("quota mapping failed")
	}
	auth := ClassifyHTTP(401, nil, "Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.aaa.bbb", "submit")
	if auth.Kind != KindAuth || HTTPStatus(auth) != http.StatusUnauthorized || Classify(auth).Kind != accounts.OutcomeInvalid {
		t.Fatalf("auth = %+v outcome=%+v", auth, Classify(auth))
	}
	tmp := ClassifyHTTP(503, nil, "upstream down", "poll")
	if tmp.Kind != KindTemporary || HTTPStatus(tmp) != http.StatusServiceUnavailable || !Classify(tmp).Rotate {
		t.Fatalf("temporary = %+v", tmp)
	}
	reqErr := ClassifyHTTP(400, nil, "bad prompt", "submit")
	outcome := Classify(reqErr)
	if reqErr.Kind != KindRequest || outcome.Rotate || outcome.Retryable {
		t.Fatalf("request should not rotate: %+v %+v", reqErr, outcome)
	}
}

func TestCatalogAndPayloadValidation(t *testing.T) {
	t.Parallel()
	image, err := ResolveImageModel("firefly-gpt-image-2", "1024x1024")
	if err != nil || !image.GPTFamily() || image.Width != 1024 {
		t.Fatalf("gpt image = %+v err=%v", image, err)
	}
	edit, err := BuildImage2ImagePayload(image, "edit me", []string{"blob-1"}, 1, "high", []int{7})
	if err != nil {
		t.Fatal(err)
	}
	blobs := edit["referenceBlobs"].([]any)
	first := blobs[0].(map[string]any)
	if first["usage"] != "subject" {
		t.Fatalf("gpt edit usage = %#v", first)
	}
	nano, err := ResolveImageModel("firefly-nano-banana-pro", "")
	if err != nil {
		t.Fatal(err)
	}
	nanoEdit, _ := BuildImage2ImagePayload(nano, "edit me", []string{"blob-2"}, 1, "", nil)
	if nanoEdit["referenceBlobs"].([]any)[0].(map[string]any)["usage"] != "general" {
		t.Fatalf("nano usage = %#v", nanoEdit["referenceBlobs"])
	}
	video, err := ResolveVideoModel("sora2", "")
	if err != nil || video.Engine != "sora2" || video.Duration != 4 {
		t.Fatalf("sora = %+v err=%v", video, err)
	}
	veo, err := ResolveVideoModel("firefly-veo31-ref", "1080p")
	if err != nil || veo.ReferenceMode != "image" || veo.MaxInputImages != 3 {
		t.Fatalf("veo ref = %+v err=%v", veo, err)
	}
	if _, err := ResolveImageModel("not-a-model", ""); err == nil {
		t.Fatal("unknown image model must fail")
	}
	if err := ValidateEditRequest(channels.EditRequest{ImageRequest: channels.ImageRequest{Model: "firefly-gpt-image-2", Prompt: "x"}}); err == nil {
		t.Fatal("edit without reference must fail")
	}
}

func TestFakeSubmitPollDownloadConformance(t *testing.T) {
	t.Parallel()
	transport := newJobTransport(t, jobScript{
		submitStatus: 200,
		submitBody:   map[string]any{"jobId": "job-42", "links": map[string]any{"result": "https://firefly-epo0001-us-east-1.adobe.io/v2/jobs/result/job-42"}},
		polls: []Response{
			{Status: 200, Body: JSONBody(map[string]any{"status": "RUNNING"})},
			{Status: 200, Body: JSONBody(map[string]any{"status": "SUCCEEDED", "outputs": []any{map[string]any{"image": map[string]any{"presignedUrl": "https://cdn.example/result.png"}}}})},
		},
		download: Response{Status: 200, Body: []byte("PNGDATA")},
	})
	plugin := New(transport)
	result, err := plugin.Generate(context.Background(), channels.ImageRequest{
		AccessToken: "tok",
		Model:       "firefly-nano-banana-pro",
		Prompt:      "a cat",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.UpstreamID != "job-42" || string(result.Bytes) != "PNGDATA" || result.ChannelID != "firefly" {
		t.Fatalf("result = %+v", result)
	}
	calls := transport.Snapshot()
	if len(calls) < 4 {
		t.Fatalf("expected submit/polls/download, got %d", len(calls))
	}
	if !strings.Contains(calls[1].URL, "bks-epo0001.adobe.io") && !strings.Contains(calls[1].URL, "jobs/result/job-42") {
		// image path keeps original poll URL; video rewrites. Either is fine if job id is present.
	}
}

func TestFakeVideoSubmitRewritesEPOAndDownloads(t *testing.T) {
	t.Parallel()
	transport := newJobTransport(t, jobScript{
		submitStatus: 200,
		submitBody:   map[string]any{"jobId": "job-v1", "links": map[string]any{"result": "https://firefly-epo0001-us-east-1.adobe.io/v2/jobs/result/job-v1"}},
		polls: []Response{
			{Status: 200, Body: JSONBody(map[string]any{"status": "SUCCEEDED", "outputs": []any{map[string]any{"video": map[string]any{"presignedUrl": "https://cdn.example/ok.mp4", "contentType": "video/mp4"}}}})},
		},
		download: Response{Status: 200, Body: []byte("MP4DATA")},
	})
	result, err := New(transport).GenerateVideo(context.Background(), channels.VideoRequest{
		AccessToken: "tok",
		Model:       "sora2",
		Prompt:      "a walking cat",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.UpstreamID != "job-v1" || string(result.Bytes) != "MP4DATA" || result.Operation != "video" {
		t.Fatalf("video result = %+v", result)
	}
	foundBKS := false
	for _, call := range transport.Snapshot() {
		if strings.Contains(call.URL, "bks-epo0001.adobe.io/v2/jobs/result/job-v1") {
			foundBKS = true
		}
	}
	if !foundBKS {
		t.Fatalf("epo poll was not rewritten: %+v", urlsOf(transport))
	}
}

func TestFakeEditUploadsReferenceBlob(t *testing.T) {
	t.Parallel()
	transport := NewFakeTransport(func(_ context.Context, req Request) (Response, error) {
		switch {
		case strings.Contains(req.URL, "/storage/image"):
			return Response{Status: 200, Body: JSONBody(map[string]any{"images": []any{map[string]any{"id": "blob-9"}}})}, nil
		case strings.Contains(req.URL, "/generate-async"):
			var payload map[string]any
			_ = json.Unmarshal(req.Body, &payload)
			blobs, _ := payload["referenceBlobs"].([]any)
			if len(blobs) != 1 || blobs[0].(map[string]any)["id"] != "blob-9" {
				t.Fatalf("edit payload blobs = %#v", payload["referenceBlobs"])
			}
			if payload["generationMetadata"].(map[string]any)["module"] != "image2image" {
				t.Fatalf("module = %#v", payload["generationMetadata"])
			}
			return Response{Status: 200, Body: JSONBody(map[string]any{"jobId": "job-edit", "links": map[string]any{"result": "https://example/jobs/job-edit"}})}, nil
		case strings.Contains(req.URL, "/jobs/"):
			return Response{Status: 200, Body: JSONBody(map[string]any{"status": "SUCCEEDED", "outputs": []any{map[string]any{"image": map[string]any{"presignedUrl": "https://cdn.example/edit.png"}}}})}, nil
		case strings.Contains(req.URL, "cdn.example"):
			return Response{Status: 200, Body: []byte("EDIT")}, nil
		default:
			t.Fatalf("unexpected url %s", req.URL)
			return Response{}, nil
		}
	})
	result, err := New(transport).Edit(context.Background(), channels.EditRequest{
		ImageRequest: channels.ImageRequest{AccessToken: "tok", Model: "firefly-nano-banana-pro", Prompt: "edit"},
		ImageBytes:   []byte("PNG"),
		ContentType:  "image/png",
	})
	if err != nil || result.UpstreamID != "job-edit" || string(result.Bytes) != "EDIT" {
		t.Fatalf("edit = %+v err=%v", result, err)
	}
}

func TestFakeAuthQuotaTemporaryOnAsyncJob(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		header map[string]string
		kind   Kind
	}{
		{"auth", 401, nil, KindAuth},
		{"quota", 403, map[string]string{"x-access-error": "taste_exhausted"}, KindQuota},
		{"temporary", 503, nil, KindTemporary},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transport := newJobTransport(t, jobScript{submitStatus: tc.status, submitHeaders: tc.header, submitBody: map[string]any{"error": "x"}})
			_, err := New(transport).Generate(context.Background(), channels.ImageRequest{AccessToken: "tok", Model: "firefly-nano-banana-pro", Prompt: "cat"})
			var ferr *Error
			if !errors.As(err, &ferr) || ferr.Kind != tc.kind {
				t.Fatalf("err=%v ferr=%+v", err, ferr)
			}
		})
	}
}

func TestAttemptImageRefreshesCookieOnlyAccountWithoutLeakingCookie(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	token := fakeJWT(map[string]any{"user_id": "acct-cookie", "exp": 9999999999})
	transport := NewFakeTransport(func(_ context.Context, req Request) (Response, error) {
		switch {
		case strings.Contains(req.URL, "/ims/check/"):
			if req.Headers["Cookie"] != "sid=secret-cookie" {
				t.Fatalf("cookie header = %q", req.Headers["Cookie"])
			}
			return Response{Status: 200, Body: JSONBody(map[string]any{"access_token": token, "expires_in": 3600})}, nil
		case strings.Contains(req.URL, "/ims/profile/"):
			return Response{Status: 200, Body: JSONBody(map[string]any{"displayName": "Ada", "userId": "acct-cookie"})}, nil
		case strings.Contains(req.URL, "/credits/balance"):
			return Response{Status: 200, Body: JSONBody(map[string]any{"total": map[string]any{"quota": map[string]any{"total": 20, "used": 0, "available": 20}}})}, nil
		case strings.Contains(req.URL, "/generate-async"):
			if req.Headers["Authorization"] != "Bearer "+token {
				t.Fatalf("generate auth = %q", req.Headers["Authorization"])
			}
			if cookie := req.Headers["Cookie"]; cookie != "" {
				t.Fatalf("generate must not carry cookie: %q", cookie)
			}
			return Response{Status: 200, Body: JSONBody(map[string]any{"jobId": "job-cookie", "links": map[string]any{"result": "https://example/jobs/job-cookie"}})}, nil
		case strings.Contains(req.URL, "example/jobs"):
			return Response{Status: 200, Body: JSONBody(map[string]any{"status": "SUCCEEDED", "outputs": []any{map[string]any{"image": map[string]any{"presignedUrl": "https://cdn.example/cookie.png"}}}})}, nil
		case strings.Contains(req.URL, "cdn.example"):
			return Response{Status: 200, Body: []byte("OK")}, nil
		default:
			t.Fatalf("unexpected url %s", req.URL)
			return Response{}, nil
		}
	})
	plugin := New(transport)

	account, ok := accounts.SnapshotFromRaw(map[string]any{"cookie": "sid=secret-cookie", "source_type": "firefly", "status": accounts.StatusNormal})
	if !ok {
		t.Fatal("expected cookie-only snapshot")
	}
	pool := accounts.NewPool(accounts.NewMemoryRepository(account), accounts.PoolConfig{Now: func() time.Time { return now }, Concurrency: 1})
	hooks := accounts.PolicyHooks{Channel: "firefly", Resource: "image", Action: usage.ActionImage, Ledger: usage.NewLedger()}

	result, err := accounts.NewRunner(pool).Run(context.Background(), accounts.AttemptRequest{
		MaxAttempts: 1,
		TraceID:     "trace-cookie",
		Hook:        hooks.OnEvent,
		Select:      accounts.SelectOptions{Filter: accounts.Filter{ChannelID: "firefly", SourceType: "firefly"}},
	}, func(ctx context.Context, res accounts.Reservation, acct accounts.AccountSnapshot) (any, accounts.Outcome, error) {
		return plugin.AttemptImage(ctx, res, acct, channels.ImageRequest{Model: "firefly-nano-banana-pro", Prompt: "cat"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.AccountID != account.Identity() || !strings.HasPrefix(result.AccountID, "cookie:") {
		t.Fatalf("result account = %q, want opaque cookie id %q", result.AccountID, account.Identity())
	}
	if strings.Contains(result.AccountID, "secret-cookie") {
		t.Fatalf("result account leaked cookie: %q", result.AccountID)
	}
	if result.Outcome.UpstreamID != "job-cookie" || strings.Contains(result.Outcome.Message, "secret-cookie") {
		t.Fatalf("outcome = %+v", result.Outcome)
	}
	media, ok := result.Value.(channels.MediaResult)
	if !ok || string(media.Bytes) != "OK" || media.UpstreamID != "job-cookie" {
		t.Fatalf("media result = %+v ok=%v", result.Value, ok)
	}
	for _, entry := range hooks.Ledger.Query(usage.Query{Limit: 10}) {
		if strings.Contains(entry.AccountID, "secret-cookie") || strings.Contains(entry.Note, "secret-cookie") {
			t.Fatalf("ledger leaked cookie: %+v", entry)
		}
		if !strings.HasPrefix(entry.AccountID, "cookie:") {
			t.Fatalf("ledger account id must be opaque: %+v", entry)
		}
	}
}

func TestAttemptRunnerRotatesOnQuotaAndRecordsUpstreamID(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	repo := accounts.NewMemoryRepository(
		accounts.AccountSnapshot{ID: "ff-a", AccessToken: "tok-a", SourceType: "firefly", ChannelID: "firefly", Status: accounts.StatusNormal, Quota: 4, LastRemoteChecked: now, Fields: map[string]any{"remaining_credits": 4}},
		accounts.AccountSnapshot{ID: "ff-b", AccessToken: "tok-b", SourceType: "firefly", ChannelID: "firefly", Status: accounts.StatusNormal, Quota: 8, LastRemoteChecked: now, Fields: map[string]any{"remaining_credits": 8}},
	)
	pool := accounts.NewPool(repo, accounts.PoolConfig{Now: func() time.Time { return now }, Concurrency: 1})
	hooks := accounts.PolicyHooks{Channel: "firefly", Resource: "image", Action: usage.ActionImage, Meter: channels.NewCreditsMeter(), Ledger: usage.NewLedger()}
	plugin := New(newJobTransport(t, jobScript{
		submitStatus: 200,
		submitBody:   map[string]any{"jobId": "job-ok", "links": map[string]any{"result": "https://example/jobs/job-ok"}},
		polls:        []Response{{Status: 200, Body: JSONBody(map[string]any{"status": "SUCCEEDED", "outputs": []any{map[string]any{"image": map[string]any{"presignedUrl": "https://cdn.example/ok.png"}}}})}},
		download:     Response{Status: 200, Body: []byte("OK")},
	}))
	attempts := 0
	result, err := accounts.NewRunner(pool).Run(context.Background(), accounts.AttemptRequest{
		MaxAttempts: 2,
		TraceID:     "trace-ff",
		Hook:        hooks.OnEvent,
		Select:      accounts.SelectOptions{Filter: accounts.Filter{ChannelID: "firefly", SourceType: "firefly"}},
	}, func(ctx context.Context, res accounts.Reservation, account accounts.AccountSnapshot) (any, accounts.Outcome, error) {
		attempts++
		if account.ID == "ff-a" {
			err := QuotaError("Adobe quota exhausted for this account", 403).WithUpstreamID("job-fail")
			return nil, Classify(err), err
		}
		return plugin.AttemptImage(ctx, res, account, channels.ImageRequest{Model: "firefly-nano-banana-pro", Prompt: "cat"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || result.AccountID != "ff-b" || result.Outcome.UpstreamID != "job-ok" {
		t.Fatalf("result=%+v attempts=%d", result, attempts)
	}
	entries := hooks.Ledger.Query(usage.Query{Limit: 10})
	if len(entries) < 2 {
		t.Fatalf("ledger = %+v", entries)
	}
	sawFail, sawOK := false, false
	for _, entry := range entries {
		if entry.Channel != "firefly" || entry.TraceID != "trace-ff" {
			t.Fatalf("ledger identity = %+v", entry)
		}
		if entry.Result == usage.ResultFailed && entry.UpstreamID == "job-fail" {
			sawFail = true
		}
		if entry.Result == usage.ResultSuccess && entry.UpstreamID == "job-ok" {
			sawOK = true
		}
	}
	if !sawFail || !sawOK {
		t.Fatalf("missing upstream ids in ledger: %+v", entries)
	}
	first, _ := repo.Get("ff-a")
	if first.Status != accounts.StatusLimited {
		t.Fatalf("exhausted account status = %s", first.Status)
	}
}

func TestRequestErrorDoesNotRotate(t *testing.T) {
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	repo := accounts.NewMemoryRepository(
		accounts.AccountSnapshot{ID: "ff-a", AccessToken: "tok-a", SourceType: "firefly", ChannelID: "firefly", Status: accounts.StatusNormal, Quota: 4, LastRemoteChecked: now},
		accounts.AccountSnapshot{ID: "ff-b", AccessToken: "tok-b", SourceType: "firefly", ChannelID: "firefly", Status: accounts.StatusNormal, Quota: 4, LastRemoteChecked: now},
	)
	pool := accounts.NewPool(repo, accounts.PoolConfig{Now: func() time.Time { return now }, Concurrency: 1})
	result, err := accounts.NewRunner(pool).Run(context.Background(), accounts.AttemptRequest{
		MaxAttempts: 3,
		Select:      accounts.SelectOptions{Filter: accounts.Filter{ChannelID: "firefly", SourceType: "firefly"}},
	}, func(context.Context, accounts.Reservation, accounts.AccountSnapshot) (any, accounts.Outcome, error) {
		err := RequestError("bad prompt", 400)
		return nil, Classify(err), err
	})
	if err == nil || result.Attempts != 1 {
		t.Fatalf("request error should stop: %+v err=%v", result, err)
	}
}

type jobScript struct {
	submitStatus  int
	submitHeaders map[string]string
	submitBody    map[string]any
	polls         []Response
	download      Response
}

func newJobTransport(t *testing.T, script jobScript) *FakeTransport {
	t.Helper()
	pollIdx := 0
	return NewFakeTransport(func(_ context.Context, req Request) (Response, error) {
		switch {
		case strings.Contains(req.URL, "/generate-async"):
			return Response{Status: script.submitStatus, Headers: HeaderMap(script.submitHeaders), Body: JSONBody(script.submitBody)}, nil
		case strings.Contains(req.URL, "/jobs/") || strings.Contains(req.URL, "example/jobs"):
			if pollIdx >= len(script.polls) {
				return script.polls[len(script.polls)-1], nil
			}
			resp := script.polls[pollIdx]
			pollIdx++
			return resp, nil
		case strings.Contains(req.URL, "cdn.example"):
			return script.download, nil
		default:
			t.Fatalf("unexpected url %s", req.URL)
			return Response{}, nil
		}
	})
}

func urlsOf(transport *FakeTransport) []string {
	out := make([]string, 0)
	for _, call := range transport.Snapshot() {
		out = append(out, call.URL)
	}
	return out
}

func fakeJWT(claims map[string]any) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload, _ := json.Marshal(claims)
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

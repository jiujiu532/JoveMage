package transport

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestHTTPBridgeDoForwardsRequestAndDecodesResponse(t *testing.T) {
	t.Parallel()
	var got bridgeRequest
	helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(bridgeTokenHeader) != "bridge-secret" {
			t.Fatalf("bridge auth header = %q", r.Header.Get(bridgeTokenHeader))
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(w).Encode(bridgeResponse{
			Status:  201,
			Headers: map[string]string{"Content-Type": "application/json"},
			BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"ok":true}`)),
		})
	}))
	defer helper.Close()

	bridge := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL, AuthToken: "bridge-secret"})
	resp, err := bridge.Do(context.Background(), Request{
		Method:  http.MethodPost,
		URL:     "https://upstream.example/chat",
		Headers: map[string]string{"Authorization": "Bearer secret-token", "X-Test": "1"},
		Body:    []byte(`{"prompt":"hi"}`),
		Form:    url.Values{"a": []string{"b"}},
		Proxy:   "socks5h://proxy:1080",
		Timeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != 201 || string(resp.Body) != `{"ok":true}` || resp.Headers["Content-Type"] != "application/json" {
		t.Fatalf("response = %+v", resp)
	}
	if got.Method != http.MethodPost || got.URL != "https://upstream.example/chat" || got.Proxy != "socks5h://proxy:1080" || got.TimeoutMS != 3000 {
		t.Fatalf("bridge request = %+v", got)
	}
	if got.Headers["Authorization"] != "Bearer secret-token" || got.Headers["X-Test"] != "1" {
		t.Fatalf("headers = %#v", got.Headers)
	}
	body, err := base64.StdEncoding.DecodeString(got.BodyB64)
	if err != nil || string(body) != `{"prompt":"hi"}` {
		t.Fatalf("body = %q err=%v", body, err)
	}
	if len(got.Form["a"]) != 1 || got.Form["a"][0] != "b" {
		t.Fatalf("form = %#v", got.Form)
	}
}

func TestHTTPBridgeStreamConsumesNDJSONFrames(t *testing.T) {
	t.Parallel()
	helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got bridgeRequest
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if !got.Stream {
			t.Fatal("stream flag not forwarded")
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		enc := json.NewEncoder(w)
		_ = enc.Encode(bridgeStreamFrame{Status: 200, Headers: map[string]string{"Content-Type": "text/event-stream"}})
		_ = enc.Encode(bridgeStreamFrame{ChunkB64: base64.StdEncoding.EncodeToString([]byte(`{"delta":"hello"}`))})
		_ = enc.Encode(bridgeStreamFrame{ChunkB64: base64.StdEncoding.EncodeToString([]byte("[DONE]"))})
		_ = enc.Encode(bridgeStreamFrame{Done: true})
	}))
	defer helper.Close()

	bridge := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL})
	stream, err := bridge.Stream(context.Background(), Request{URL: "https://upstream.example/chat"})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	first, err := stream.Recv(context.Background())
	if err != nil || first != `{"delta":"hello"}` {
		t.Fatalf("first = %q err=%v", first, err)
	}
	second, err := stream.Recv(context.Background())
	if err != nil || second != "[DONE]" {
		t.Fatalf("second = %q err=%v", second, err)
	}
	if _, err := stream.Recv(context.Background()); !errors.Is(err, io.EOF) {
		t.Fatalf("eof = %v", err)
	}
}

func TestHTTPBridgeTimeoutAndLimits(t *testing.T) {
	t.Parallel()
	helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(100 * time.Millisecond):
		}
	}))
	defer helper.Close()
	bridge := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL, MaxBodyBytes: 8})
	if _, err := bridge.Do(context.Background(), Request{URL: "https://example", Timeout: 20 * time.Millisecond}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout = %v", err)
	}
	if _, err := bridge.Do(context.Background(), Request{URL: "https://example", Body: []byte("123456789")}); !errors.Is(err, ErrBridgeRequestTooLarge) {
		t.Fatalf("request limit = %v", err)
	}
}

func TestHTTPBridgeRedactsHelperErrors(t *testing.T) {
	t.Parallel()
	helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(bridgeResponse{Error: "Authorization: Bearer sk-1234567890abcdefghijkl"})
	}))
	defer helper.Close()
	bridge := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL})
	_, err := bridge.Do(context.Background(), Request{URL: "https://upstream.example/chat"})
	if err == nil {
		t.Fatal("expected bridge error")
	}
	if strings.Contains(err.Error(), "sk-1234567890abcdefghijkl") || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("error was not redacted: %v", err)
	}
}

func TestHTTPBridgeRejectsOversizedResponseAndChunk(t *testing.T) {
	t.Parallel()
	t.Run("response", func(t *testing.T) {
		helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"status":200,"body_b64":"AAAAAAAAAAAAAAAA"}`))
		}))
		defer helper.Close()
		bridge := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL, MaxBodyBytes: 16, MaxEnvelopeBytes: 16})
		if _, err := bridge.Do(context.Background(), Request{URL: "https://upstream.example/chat"}); !errors.Is(err, ErrBridgeEnvelopeTooLarge) {
			t.Fatalf("response limit = %v", err)
		}
	})
	t.Run("chunk", func(t *testing.T) {
		helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			enc := json.NewEncoder(w)
			_ = enc.Encode(bridgeStreamFrame{Status: 200})
			_ = enc.Encode(bridgeStreamFrame{ChunkB64: base64.StdEncoding.EncodeToString([]byte("12345"))})
		}))
		defer helper.Close()
		bridge := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL, MaxChunkBytes: 4})
		stream, err := bridge.Stream(context.Background(), Request{URL: "https://upstream.example/chat"})
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		if _, err := stream.Recv(context.Background()); !errors.Is(err, ErrBridgeChunkTooLarge) {
			t.Fatalf("chunk limit = %v", err)
		}
	})
}

func TestHTTPBridgeStreamCancellationAndErrorFrames(t *testing.T) {
	t.Parallel()
	t.Run("cancel", func(t *testing.T) {
		started := make(chan struct{})
		helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			enc := json.NewEncoder(w)
			_ = enc.Encode(bridgeStreamFrame{Status: 200})
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			close(started)
			select {
			case <-r.Context().Done():
			case <-time.After(200 * time.Millisecond):
			}
		}))
		defer helper.Close()
		ctx, cancel := context.WithCancel(context.Background())
		stream, err := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL}).Stream(ctx, Request{URL: "https://upstream.example/chat"})
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		<-started
		cancel()
		if _, err := stream.Recv(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel = %v", err)
		}
	})

	t.Run("redacted error frame", func(t *testing.T) {
		helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			enc := json.NewEncoder(w)
			_ = enc.Encode(bridgeStreamFrame{Status: 200})
			_ = enc.Encode(bridgeStreamFrame{Error: "cookie=session-secret", Done: true})
		}))
		defer helper.Close()
		stream, err := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL}).Stream(context.Background(), Request{URL: "https://upstream.example/chat"})
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		_, err = stream.Recv(context.Background())
		if err == nil || strings.Contains(err.Error(), "session-secret") || !strings.Contains(err.Error(), "[REDACTED]") {
			t.Fatalf("error frame was not redacted: %v", err)
		}
	})
}

func TestHTTPBridgeRejectsOversizedEncodedFrame(t *testing.T) {
	t.Parallel()
	helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enc := json.NewEncoder(w)
		_ = enc.Encode(bridgeStreamFrame{Status: 200})
		_, _ = w.Write([]byte(`{"chunk_b64":"` + strings.Repeat("A", 9000) + `"}` + "\n"))
	}))
	defer helper.Close()
	bridge := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL, MaxChunkBytes: 4})
	stream, err := bridge.Stream(context.Background(), Request{URL: "https://upstream.example/chat"})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if _, err := stream.Recv(context.Background()); !errors.Is(err, ErrBridgeChunkTooLarge) {
		t.Fatalf("encoded frame limit = %v", err)
	}
}

func TestHTTPBridgeRequiresEndpoint(t *testing.T) {
	t.Parallel()
	bridge := NewHTTPBridge(HTTPBridgeOptions{})
	if _, err := bridge.Do(context.Background(), Request{}); !errors.Is(err, ErrBridgeEndpointRequired) {
		t.Fatalf("missing endpoint = %v", err)
	}
}

func TestHTTPBridgeRejectsInvalidEndpointScheme(t *testing.T) {
	t.Parallel()
	bridge := NewHTTPBridge(HTTPBridgeOptions{Endpoint: "ftp://helper.example"})
	if _, err := bridge.Do(context.Background(), Request{URL: "https://upstream.example/chat"}); !errors.Is(err, ErrBridgeInvalidEndpoint) {
		t.Fatalf("invalid endpoint scheme = %v", err)
	}
}

func TestHTTPBridgeRejectsUnsafeTargetURLs(t *testing.T) {
	t.Parallel()
	helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(bridgeResponse{Status: 200})
	}))
	defer helper.Close()
	cases := []string{
		"",
		"ftp://upstream.example/chat",
		"http://metadata.google.internal/computeMetadata/v1",
		"http://metadata/",
		"http://instance-data.ec2.internal/",
		"http://169.254.169.254/latest/meta-data",
		"http://127.0.0.1:18071/fixture",
		"http://[::1]:18071/fixture",
		"http://10.0.0.5/internal",
		"http://192.168.1.10/internal",
		"http://0.0.0.0:18071/internal",
		"http://224.0.0.1:18071/internal",
	}
	for _, target := range cases {
		t.Run(target, func(t *testing.T) {
			bridge := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL})
			if _, err := bridge.Do(context.Background(), Request{URL: target}); err == nil {
				t.Fatalf("target %q must be rejected", target)
			}
		})
	}
}

func TestHTTPBridgeAllowlistGatesTargetsAndCanAllowLoopback(t *testing.T) {
	t.Parallel()
	helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(bridgeResponse{Status: 200})
	}))
	defer helper.Close()

	strict := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL, AllowedTargets: []string{"chatgpt.com", "auth.openai.com"}})
	if _, err := strict.Do(context.Background(), Request{URL: "https://chatgpt.com/backend-api/conversation"}); err != nil {
		t.Fatalf("allowlisted host must pass: %v", err)
	}
	if _, err := strict.Do(context.Background(), Request{URL: "https://evil.example/chat"}); !errors.Is(err, ErrBridgeTargetNotAllowed) {
		t.Fatalf("non-allowlisted host must be rejected: %v", err)
	}

	// 显式 allowlist 可放行 loopback 本地 fixture。
	fixture := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL, AllowedTargets: []string{"127.0.0.1"}})
	if _, err := fixture.Do(context.Background(), Request{URL: "http://127.0.0.1:18071/fixture"}); err != nil {
		t.Fatalf("allowlisted loopback fixture must pass: %v", err)
	}
}

func TestHTTPBridgeRejectsUnsafeProxyURLs(t *testing.T) {
	t.Parallel()
	helper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(bridgeResponse{Status: 200})
	}))
	defer helper.Close()
	bridge := NewHTTPBridge(HTTPBridgeOptions{Endpoint: helper.URL})
	for _, proxy := range []string{
		"ftp://proxy.example:1080",
		"http://metadata.google.internal:80",
		"socks5h://169.254.169.254:1080",
		"socks5h://0.0.0.0:1080",
		"socks5h://224.0.0.1:1080",
		"::not-a-url",
	} {
		if _, err := bridge.Do(context.Background(), Request{URL: "https://upstream.example/chat", Proxy: proxy}); err == nil {
			t.Fatalf("proxy %q must be rejected", proxy)
		}
	}
	// 本地/私网 proxy 是合法代理边界，不应被拒绝。
	for _, proxy := range []string{
		"socks5h://proxy:1080",
		"http://127.0.0.1:8118",
		"socks5h://10.0.0.2:1080",
		"",
	} {
		if _, err := bridge.Do(context.Background(), Request{URL: "https://upstream.example/chat", Proxy: proxy}); err != nil {
			t.Fatalf("proxy %q must be allowed: %v", proxy, err)
		}
	}
}

package transport

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/testkit"
)

func TestGoTransportAllStagesThroughHTTPProxyWithAuth(t *testing.T) {
	proxyUser := "egress-admin"
	proxyPass := "pr0xy-top-s3cret"
	bearerSecret := "sk-live-secret-bearer-token-123456"
	cookieSecret := "session_token=super-secret-cookie-val"

	mockProxy := testkit.NewMockProxy(t, proxyUser, proxyPass)
	upstream := testkit.NewMockUpstream(t)

	upstream.Handle("POST", "/v1/do", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"stage":"do","ok":true}`))
	})
	upstream.Handle("POST", "/v1/upload", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"file_id":"img-001"}`))
	})
	upstream.Handle("GET", "/v1/download", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("PNG_BINARY_PAYLOAD"))
	})
	upstream.Handle("POST", "/v1/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte(": stream-open\n\ndata: {\"step\":1}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	})

	gt := NewGoTransport(GoTransportOptions{SkipSSLVerify: true})
	defer func() { _ = gt.Close() }()

	if gt.Kind() != KindGoTLS {
		t.Fatalf("kind = %s, want %s", gt.Kind(), KindGoTLS)
	}

	commonHeaders := map[string]string{
		"Authorization": "Bearer " + bearerSecret,
		"Cookie":        cookieSecret,
	}

	// 1. Do（含 Form 自动编码）
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	resp, err := gt.Do(context.Background(), Request{
		Method:       "POST",
		URL:          upstream.BaseURL() + "/v1/do",
		Headers:      commonHeaders,
		Form:         form,
		Proxy:        mockProxy.ProxyURL(),
		RequireProxy: true,
		Timeout:      5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Do via proxy: %v", err)
	}
	if resp.Status != http.StatusOK || !strings.Contains(resp.Text(), `"stage":"do"`) {
		t.Fatalf("Do response = %d %s", resp.Status, resp.Text())
	}

	// 2. Upload
	upResp, err := gt.Upload(context.Background(), Request{
		URL:          upstream.BaseURL() + "/v1/upload",
		Headers:      commonHeaders,
		Body:         []byte("raw-reference-image-bytes"),
		Proxy:        mockProxy.ProxyURL(),
		RequireProxy: true,
	})
	if err != nil {
		t.Fatalf("Upload via proxy: %v", err)
	}
	if upResp.Status != http.StatusCreated {
		t.Fatalf("Upload status = %d", upResp.Status)
	}

	// 3. Download
	dlResp, err := gt.Download(context.Background(), Request{
		URL:          upstream.BaseURL() + "/v1/download",
		Headers:      commonHeaders,
		Proxy:        mockProxy.ProxyURL(),
		RequireProxy: true,
	})
	if err != nil {
		t.Fatalf("Download via proxy: %v", err)
	}
	if dlResp.Text() != "PNG_BINARY_PAYLOAD" {
		t.Fatalf("Download body = %q", dlResp.Text())
	}

	// 4. Stream
	stream, err := gt.Stream(context.Background(), Request{
		Method:       "POST",
		URL:          upstream.BaseURL() + "/v1/stream",
		Headers:      commonHeaders,
		Body:         JSONBody(map[string]any{"prompt": "cat"}),
		Proxy:        mockProxy.ProxyURL(),
		RequireProxy: true,
	})
	if err != nil {
		t.Fatalf("Stream via proxy: %v", err)
	}
	first, err := stream.Recv(context.Background())
	if err != nil || first != `{"step":1}` {
		t.Fatalf("Stream frame 1 = %q err=%v", first, err)
	}
	second, err := stream.Recv(context.Background())
	if err != nil || second != "[DONE]" {
		t.Fatalf("Stream frame 2 = %q err=%v", second, err)
	}
	if _, err := stream.Recv(context.Background()); !errors.Is(err, io.EOF) {
		t.Fatalf("Stream EOF = %v", err)
	}
	_ = stream.Close()

	// 5. HTTPS CONNECT 隧道经同一代理到达 TLS 上游
	var tlsHits atomic.Int32
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tlsHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"tls":true}`))
	}))
	defer tlsSrv.Close()

	tlsResp, err := gt.Do(context.Background(), Request{
		Method:       "GET",
		URL:          tlsSrv.URL + "/secure",
		Proxy:        mockProxy.ProxyURL(),
		RequireProxy: true,
	})
	if err != nil {
		t.Fatalf("HTTPS via CONNECT proxy: %v", err)
	}
	if tlsResp.Status != http.StatusOK || tlsHits.Load() != 1 {
		t.Fatalf("TLS response = %d hits=%d", tlsResp.Status, tlsHits.Load())
	}

	if upstream.Count() != 4 {
		t.Fatalf("upstream count = %d, want 4", upstream.Count())
	}
	proxyRecs := mockProxy.Records()
	if len(proxyRecs) < 5 {
		t.Fatalf("proxy records = %d, want >= 5", len(proxyRecs))
	}
	sawConnect := false
	for _, rec := range proxyRecs {
		if !rec.HasProxyAuth || !rec.AuthAccepted {
			t.Fatalf("proxy auth not verified on record: %+v", rec)
		}
		if rec.Method == http.MethodConnect {
			sawConnect = true
		}
	}
	if !sawConnect {
		t.Fatal("expected HTTPS request to use proxy CONNECT tunnel")
	}
}

func TestGoTransportRedirectsStayOnProxyAndStripCrossOriginAuth(t *testing.T) {
	mockProxy := testkit.NewMockProxy(t, "rediruser", "redir-secret-pass")

	var sameFinalHasAuth, sameFinalHasCookie atomic.Bool
	var crossFinalHasAuth, crossFinalHasCookie atomic.Bool

	var originAURL, originBURL string
	originB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		crossFinalHasAuth.Store(strings.TrimSpace(r.Header.Get("Authorization")) != "")
		crossFinalHasCookie.Store(strings.TrimSpace(r.Header.Get("Cookie")) != "")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("cross-ok"))
	}))
	defer originB.Close()
	originBURL = originB.URL

	originA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hop-same":
			http.Redirect(w, r, originAURL+"/same-final", http.StatusFound)
		case "/same-final":
			sameFinalHasAuth.Store(strings.TrimSpace(r.Header.Get("Authorization")) != "")
			sameFinalHasCookie.Store(strings.TrimSpace(r.Header.Get("Cookie")) != "")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("same-ok"))
		case "/hop-cross":
			http.Redirect(w, r, originBURL+"/cdn-asset", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, originAURL+"/loop", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer originA.Close()
	originAURL = originA.URL

	gt := NewGoTransport(GoTransportOptions{SkipSSLVerify: true})
	defer func() { _ = gt.Close() }()

	headers := map[string]string{
		"Authorization": "Bearer secret-jwt-token-xyz",
		"Cookie":        "sid=secret-cookie-abc",
	}

	// 同源重定向：保留凭据，且通过代理 CONNECT 隧道完成
	resp, err := gt.Download(context.Background(), Request{
		URL:          originAURL + "/hop-same",
		Headers:      headers,
		Proxy:        mockProxy.ProxyURL(),
		RequireProxy: true,
	})
	if err != nil || resp.Text() != "same-ok" {
		t.Fatalf("same-origin redirect = %v body=%q", err, resp.Text())
	}
	if !sameFinalHasAuth.Load() || !sameFinalHasCookie.Load() {
		t.Fatalf("same-origin should preserve auth headers: auth=%v cookie=%v", sameFinalHasAuth.Load(), sameFinalHasCookie.Load())
	}

	// 跨源重定向（不同端口 origin）：自动剥离 Authorization 与 Cookie，且两跳均经同一代理隧道
	_ = gt.Close()
	mockProxy.Reset()
	resp, err = gt.Download(context.Background(), Request{
		URL:          originAURL + "/hop-cross",
		Headers:      headers,
		Proxy:        mockProxy.ProxyURL(),
		RequireProxy: true,
	})
	if err != nil || resp.Text() != "cross-ok" {
		t.Fatalf("cross-origin redirect = %v body=%q", err, resp.Text())
	}
	if crossFinalHasAuth.Load() || crossFinalHasCookie.Load() {
		t.Fatalf("cross-origin redirect leaked auth/cookie to third-party origin: auth=%v cookie=%v", crossFinalHasAuth.Load(), crossFinalHasCookie.Load())
	}
	if len(mockProxy.Records()) != 2 {
		t.Fatalf("both redirect origins must traverse proxy CONNECT, got %d proxy records", len(mockProxy.Records()))
	}

	// 禁用重定向跟随：直接返回 302
	raw302, err := gt.Do(context.Background(), Request{
		Method:          "GET",
		URL:             originAURL + "/hop-cross",
		FollowRedirects: BoolPtr(false),
		Proxy:           mockProxy.ProxyURL(),
	})
	if err != nil || raw302.Status != http.StatusFound {
		t.Fatalf("FollowRedirects=false got status=%d err=%v", raw302.Status, err)
	}

	// 超出最大重定向次数：终止报错且不泄露凭据
	_, err = gt.Do(context.Background(), Request{
		Method:  "GET",
		URL:     originAURL + "/loop",
		Headers: headers,
		Proxy:   mockProxy.ProxyURL(),
	})
	if !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("expected ErrTooManyRedirects, got %v", err)
	}
	testkit.AssertNoSecrets(t, "redirect loop error", err.Error(), "rediruser", "redir-secret-pass", "secret-jwt-token-xyz", "secret-cookie-abc")
}

func TestGoTransportRequireProxyAndUnavailableNeverFallbackDirect(t *testing.T) {
	proxyUser := "strict-user"
	proxyPass := "strict-pass-999"
	authSecret := "sk-must-never-leak-1234567890"

	mockProxy := testkit.NewMockProxy(t, proxyUser, proxyPass)
	upstream := testkit.NewMockUpstream(t)
	upstream.Handle("*", "/secret", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("should-never-reach-upstream"))
	})

	gt := NewGoTransport(GoTransportOptions{DialTimeout: 500 * time.Millisecond})
	defer func() { _ = gt.Close() }()

	// 1. RequireProxy=true 且 Proxy="" -> 立即返回 ErrProxyRequired，0 出站
	if _, err := gt.Do(context.Background(), Request{
		Method:       "GET",
		URL:          upstream.BaseURL() + "/secret",
		RequireProxy: true,
	}); !errors.Is(err, ErrProxyRequired) {
		t.Fatalf("expected ErrProxyRequired, got %v", err)
	}
	if _, err := gt.Stream(context.Background(), Request{
		Method:       "POST",
		URL:          upstream.BaseURL() + "/secret",
		RequireProxy: true,
	}); !errors.Is(err, ErrProxyRequired) {
		t.Fatalf("stream expected ErrProxyRequired, got %v", err)
	}

	// 2. 代理不可用（502） -> 返回 *ProxyError / ErrProxyUnavailable，绝不直连上游
	mockProxy.SetAvailable(false)
	_, err := gt.Do(context.Background(), Request{
		Method:       "GET",
		URL:          upstream.BaseURL() + "/secret",
		Headers:      map[string]string{"Authorization": "Bearer " + authSecret},
		Proxy:        mockProxy.ProxyURL(),
		RequireProxy: true,
	})
	assertProxyUnavailableAndClean(t, "proxy 502 do", err, proxyUser, proxyPass, authSecret)

	_, err = gt.Stream(context.Background(), Request{
		Method:  "POST",
		URL:     upstream.BaseURL() + "/secret",
		Headers: map[string]string{"Authorization": "Bearer " + authSecret},
		Proxy:   mockProxy.ProxyURL(),
	})
	assertProxyUnavailableAndClean(t, "proxy 502 stream", err, proxyUser, proxyPass, authSecret)

	// 3. 代理口令错误（407） -> 返回 *ProxyError，绝不直连上游
	mockProxy.SetAvailable(true)
	wrongAuthProxy := strings.Replace(mockProxy.ProxyURL(), proxyPass, "wrong-pass-secret", 1)
	_, err = gt.Do(context.Background(), Request{
		Method: "GET",
		URL:    upstream.BaseURL() + "/secret",
		Proxy:  wrongAuthProxy,
	})
	assertProxyUnavailableAndClean(t, "proxy 407", err, proxyUser, "wrong-pass-secret", authSecret)

	// 4. 代理语法/协议非法 -> 返回 *ProxyError，绝不直连上游
	_, err = gt.Do(context.Background(), Request{
		Method: "GET",
		URL:    upstream.BaseURL() + "/secret",
		Proxy:  "ftp://" + proxyUser + ":" + proxyPass + "@127.0.0.1:21",
	})
	assertProxyUnavailableAndClean(t, "invalid scheme", err, proxyUser, proxyPass, authSecret)

	// 5. 代理监听关闭（连接拒绝） -> 返回 *ProxyError，绝不直连上游
	closedProxyURL := mockProxy.ProxyURL()
	mockProxy.Close()
	_, err = gt.Do(context.Background(), Request{
		Method: "GET",
		URL:    upstream.BaseURL() + "/secret",
		Proxy:  closedProxyURL,
	})
	assertProxyUnavailableAndClean(t, "closed proxy", err, proxyUser, proxyPass, authSecret)

	if upstream.Count() != 0 {
		t.Fatalf("upstream must receive 0 direct fallback requests, got %d", upstream.Count())
	}
}

func TestGoTransportSOCKS5AndSOCKS5HHandshakeForwarding(t *testing.T) {
	socksUser := "warp-client"
	socksPass := "warp-s3cret-key"
	socks := newMockSOCKS5Server(t, socksUser, socksPass)
	upstream := testkit.NewMockUpstream(t)

	upstream.Handle("POST", "/socks-image", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"via":"socks5","ok":true}`))
	})
	upstream.Handle("POST", "/socks-stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"chunk\":\"socks\"}\n\ndata: [DONE]\n\n"))
	})

	gt := NewGoTransport()
	defer func() { _ = gt.Close() }()

	// 分别测试 socks5:// 与 socks5h://
	for _, scheme := range []string{"socks5", "socks5h"} {
		proxyURL := fmt.Sprintf("%s://%s:%s@%s", scheme, socksUser, socksPass, socks.Addr())
		resp, err := gt.Do(context.Background(), Request{
			Method:       "POST",
			URL:          upstream.BaseURL() + "/socks-image",
			Body:         JSONBody(map[string]any{"prompt": "astronaut"}),
			Proxy:        proxyURL,
			RequireProxy: true,
		})
		if err != nil {
			t.Fatalf("%s Do failed: %v", scheme, err)
		}
		if resp.Status != http.StatusOK || !strings.Contains(resp.Text(), `"via":"socks5"`) {
			t.Fatalf("%s response = %d %s", scheme, resp.Status, resp.Text())
		}

		stream, err := gt.Stream(context.Background(), Request{
			Method: "POST",
			URL:    upstream.BaseURL() + "/socks-stream",
			Proxy:  proxyURL,
		})
		if err != nil {
			t.Fatalf("%s Stream failed: %v", scheme, err)
		}
		msg, err := stream.Recv(context.Background())
		if err != nil || msg != `{"chunk":"socks"}` {
			t.Fatalf("%s stream msg = %q err=%v", scheme, msg, err)
		}
		_ = stream.Close()
	}

	if socks.AcceptedCount() < 2 {
		t.Fatalf("expected SOCKS5 server to handle connections, accepted=%d", socks.AcceptedCount())
	}

	// 测试 SOCKS5 鉴权失败与不可用：绝不回退直连且零泄露凭据
	upstream.Reset()
	badAuthURL := fmt.Sprintf("socks5h://%s:%s@%s", socksUser, "wrong-socks-secret", socks.Addr())
	_, err := gt.Do(context.Background(), Request{
		Method: "POST",
		URL:    upstream.BaseURL() + "/socks-image",
		Proxy:  badAuthURL,
	})
	assertProxyUnavailableAndClean(t, "socks5 bad auth", err, socksUser, "wrong-socks-secret")

	_ = gt.Close() // 释放之前已建立的空闲 keep-alive 连接，确保重新拨号经过 SOCKS5
	socks.SetAvailable(false)
	goodURL := fmt.Sprintf("socks5h://%s:%s@%s", socksUser, socksPass, socks.Addr())
	_, err = gt.Do(context.Background(), Request{
		Method: "POST",
		URL:    upstream.BaseURL() + "/socks-image",
		Proxy:  goodURL,
	})
	assertProxyUnavailableAndClean(t, "socks5 unavailable", err, socksUser, socksPass)

	if upstream.Count() != 0 {
		t.Fatalf("failed SOCKS5 must not fallback to direct, upstream count = %d", upstream.Count())
	}
}

func TestGoTransportStreamStatusErrorResponseLimitAndFastCancel(t *testing.T) {
	leakedBearer := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTYifQ.sigsecret"
	upstream := testkit.NewMockUpstream(t)

	upstream.Handle("POST", "/rate-limited", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limit for Bearer ` + leakedBearer + `"}`))
	})
	upstream.Handle("GET", "/oversized", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(strings.Repeat("X", 256)))
	})

	hangEntered := make(chan struct{})
	hangDone := make(chan struct{})
	upstream.Handle("POST", "/hang-stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"ready\":true}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		close(hangEntered)
		<-r.Context().Done()
		close(hangDone)
	})

	gt := NewGoTransport(GoTransportOptions{MaxResponseBytes: 64})
	defer func() { _ = gt.Close() }()

	// 1. Stream >= 400 返回类型化 *StatusError 且脱敏
	_, err := gt.Stream(context.Background(), Request{
		Method: "POST",
		URL:    upstream.BaseURL() + "/rate-limited",
	})
	var statusErr *StatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode() != http.StatusTooManyRequests {
		t.Fatalf("expected StatusError 429, got %T %v", err, err)
	}
	testkit.AssertNoSecrets(t, "stream status error", err.Error(), leakedBearer)

	// 2. Do 响应体超限保护
	_, err = gt.Download(context.Background(), Request{
		URL: upstream.BaseURL() + "/oversized",
	})
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("expected ErrResponseTooLarge, got %v", err)
	}

	// 3. Stream ctx 取消立即中断阻塞读
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := gt.Stream(ctx, Request{
		Method: "POST",
		URL:    upstream.BaseURL() + "/hang-stream",
	})
	if err != nil {
		t.Fatalf("open hang stream: %v", err)
	}
	first, err := stream.Recv(ctx)
	if err != nil || first != `{"ready":true}` {
		t.Fatalf("first event = %q err=%v", first, err)
	}
	<-hangEntered

	recvErrCh := make(chan error, 1)
	go func() {
		_, rErr := stream.Recv(ctx)
		recvErrCh <- rErr
	}()
	time.Sleep(15 * time.Millisecond)
	startedCancel := time.Now()
	cancel()

	select {
	case rErr := <-recvErrCh:
		if !errors.Is(rErr, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", rErr)
		}
		if time.Since(startedCancel) > 500*time.Millisecond {
			t.Fatalf("stream cancel took too long: %s", time.Since(startedCancel))
		}
	case <-time.After(time.Second):
		t.Fatal("stream.Recv blocked after context cancel")
	}

	select {
	case <-hangDone:
	case <-time.After(time.Second):
		t.Fatal("upstream connection was not closed on stream cancel")
	}
}

func TestGoTransportMultiHopRedirectBounceAndExtendedSensitiveHeadersStripped(t *testing.T) {
	mockProxy := testkit.NewMockProxy(t, "hopuser", "hop-secret")

	var originAURL, originBURL string
	var originBHasSensitive, bounceBackAHasSensitive atomic.Bool

	hasAnySensitive := func(h http.Header) bool {
		for _, k := range []string{
			"Authorization", "Cookie", "X-API-Key", "X-Session-Token",
			"ChatGPT-Account-Id", "OpenAI-Sentinel-Chat-Requirements-Token", "X-Auth-Custom",
		} {
			if strings.TrimSpace(h.Get(k)) != "" {
				return true
			}
		}
		return false
	}

	// A -> B -> A 回跳链路：一旦跨越过不同源 B，即使跳回 A 也绝不能再附带原敏感头
	originB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originBHasSensitive.Store(hasAnySensitive(r.Header))
		http.Redirect(w, r, originAURL+"/bounced-final", http.StatusFound)
	}))
	defer originB.Close()
	originBURL = originB.URL

	originA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, originBURL+"/middle", http.StatusFound)
		case "/bounced-final":
			bounceBackAHasSensitive.Store(hasAnySensitive(r.Header))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("bounced-ok"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer originA.Close()
	originAURL = originA.URL

	gt := NewGoTransport(GoTransportOptions{SkipSSLVerify: true})
	defer func() { _ = gt.Close() }()

	resp, err := gt.Do(context.Background(), Request{
		Method: "GET",
		URL:    originAURL + "/start",
		Headers: map[string]string{
			"Authorization":                           "Bearer custom-token-secret",
			"Cookie":                                  "session_id=cookie-secret-val",
			"X-API-Key":                               "apikey-raw-secret",
			"X-Session-Token":                         "sess-tok-raw-secret",
			"ChatGPT-Account-Id":                      "acct-sensitive-id",
			"OpenAI-Sentinel-Chat-Requirements-Token": "sentinel-secret-tok",
			"X-Auth-Custom":                           "xauth-secret-tok",
		},
		Proxy:        mockProxy.ProxyURL(),
		RequireProxy: true,
	})
	if err != nil || resp.Text() != "bounced-ok" {
		t.Fatalf("multi-hop redirect failed: err=%v body=%q", err, resp.Text())
	}
	if originBHasSensitive.Load() {
		t.Fatal("sensitive headers leaked to cross-origin hop B")
	}
	if bounceBackAHasSensitive.Load() {
		t.Fatal("sensitive headers leaked on A -> B -> A cross-origin bounce back")
	}
}

func TestGoTransportSingleFieldUserinfoAndBareEchoedSecretsRedacted(t *testing.T) {
	upstream := testkit.NewMockUpstream(t)

	bareSession := "vivify-raw-session-opaque-998877"
	bareRefresh := "rt-raw-opaque-value-554433"
	bareCookieVal := "igly_raw_cookie_secret_112233"
	bareAPIKey := "custom_key_opaque_secret_445566"

	upstream.Handle("POST", "/echo-secrets", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		// 模拟上游以非标准裸文本（无 key= 前缀）直接回显客户端传来的凭据值
		_, _ = w.Write([]byte("denied raw values: " + bareSession + " | " + bareRefresh + " | " + bareCookieVal + " | " + bareAPIKey))
	})
	upstream.Handle("POST", "/single-newline-eof", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// 单换行直接关闭流（无末尾双换行）
		_, _ = w.Write([]byte("data: {\"tail\":1}\n"))
	})

	gt := NewGoTransport(GoTransportOptions{DialTimeout: 300 * time.Millisecond})
	defer func() { _ = gt.Close() }()

	// 1. 单字段代理 userinfo（token@、token:@、:pass@）及非白名单协议（socks4://）错误零泄露
	for _, tc := range []struct {
		proxyURL string
		secret   string
	}{
		{"http://singleonlytoken@127.0.0.1:1", "singleonlytoken"},
		{"http://useremptycolon:@127.0.0.1:1", "useremptycolon"},
		{"http://:onlypasscolon@127.0.0.1:1", "onlypasscolon"},
		{"socks4://s4alice:s4secret@127.0.0.1:1080", "s4alice"},
		{"socks4://s4alice:s4secret@127.0.0.1:1080", "s4secret"},
	} {
		_, err := gt.Do(context.Background(), Request{
			Method: "GET",
			URL:    upstream.BaseURL() + "/never",
			Proxy:  tc.proxyURL,
		})
		assertProxyUnavailableAndClean(t, tc.proxyURL, err, tc.secret)
	}

	// 2. Stream 错误响应体裸回显 Header / Cookie / Form 凭据原值时全部被屏蔽
	form := url.Values{}
	form.Set("refresh_token", bareRefresh)
	_, err := gt.Stream(context.Background(), Request{
		Method: "POST",
		URL:    upstream.BaseURL() + "/echo-secrets",
		Headers: map[string]string{
			"X-Session-Token": bareSession,
			"X-API-Key":       bareAPIKey,
			"Cookie":          "igly_sid=" + bareCookieVal,
		},
		Form: form,
	})
	var statusErr *StatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode() != http.StatusForbidden {
		t.Fatalf("expected 403 StatusError, got %T %v", err, err)
	}
	testkit.AssertNoSecrets(t, "bare echoed credentials in StatusError", err.Error(),
		bareSession, bareRefresh, bareCookieVal, bareAPIKey)

	// 3. 单换行 EOF SSE 流正常读出最后一帧并在随后返回 io.EOF、干净关闭资源
	stream, err := gt.Stream(context.Background(), Request{
		Method: "POST",
		URL:    upstream.BaseURL() + "/single-newline-eof",
	})
	if err != nil {
		t.Fatalf("single-newline stream: %v", err)
	}
	frame, err := stream.Recv(context.Background())
	if err != nil || frame != `{"tail":1}` {
		t.Fatalf("single-newline frame = %q err=%v", frame, err)
	}
	if _, err := stream.Recv(context.Background()); !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF after single-newline tail, got %v", err)
	}
}

func assertProxyUnavailableAndClean(t *testing.T, label string, err error, secrets ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected proxy error, got nil", label)
	}
	if !errors.Is(err, ErrProxyUnavailable) {
		t.Fatalf("%s: expected errors.Is(err, ErrProxyUnavailable), got %T %v", label, err, err)
	}
	var proxyErr *ProxyError
	if !errors.As(err, &proxyErr) {
		t.Fatalf("%s: expected *ProxyError, got %T %v", label, err, err)
	}
	testkit.AssertNoSecrets(t, label, err.Error(), secrets...)
}

// ---------------------------------------------------------------------------
// 本地纯标准库 SOCKS5 模拟服务器（RFC 1928 + RFC 1929），专供离线单测验证
// ---------------------------------------------------------------------------

type mockSOCKS5Server struct {
	ln        net.Listener
	username  string
	password  string
	available atomic.Bool
	accepted  atomic.Int32
	wg        sync.WaitGroup
}

func newMockSOCKS5Server(tb testing.TB, username, password string) *mockSOCKS5Server {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("start mock socks5: %v", err)
	}
	s := &mockSOCKS5Server{
		ln:       ln,
		username: username,
		password: password,
	}
	s.available.Store(true)
	s.wg.Add(1)
	go s.acceptLoop()
	tb.Cleanup(func() {
		s.available.Store(false)
		_ = ln.Close()
		s.wg.Wait()
	})
	return s
}

func (s *mockSOCKS5Server) Addr() string {
	return s.ln.Addr().String()
}

func (s *mockSOCKS5Server) SetAvailable(ok bool) {
	s.available.Store(ok)
}

func (s *mockSOCKS5Server) AcceptedCount() int32 {
	return s.accepted.Load()
}

func (s *mockSOCKS5Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			s.handleConn(c)
		}(conn)
	}
}

func (s *mockSOCKS5Server) handleConn(client net.Conn) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))

	var head [2]byte
	if _, err := io.ReadFull(client, head[:]); err != nil || head[0] != 0x05 {
		return
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}

	if s.username != "" || s.password != "" {
		hasUserPass := false
		for _, m := range methods {
			if m == 0x02 {
				hasUserPass = true
				break
			}
		}
		if !hasUserPass {
			_, _ = client.Write([]byte{0x05, 0xFF})
			return
		}
		_, _ = client.Write([]byte{0x05, 0x02})

		var authVer [2]byte
		if _, err := io.ReadFull(client, authVer[:]); err != nil || authVer[0] != 0x01 {
			return
		}
		uBuf := make([]byte, int(authVer[1]))
		if _, err := io.ReadFull(client, uBuf); err != nil {
			return
		}
		var pLen [1]byte
		if _, err := io.ReadFull(client, pLen[:]); err != nil {
			return
		}
		pBuf := make([]byte, int(pLen[0]))
		if _, err := io.ReadFull(client, pBuf); err != nil {
			return
		}
		if string(uBuf) != s.username || string(pBuf) != s.password {
			_, _ = client.Write([]byte{0x01, 0x01})
			return
		}
		_, _ = client.Write([]byte{0x01, 0x00})
	} else {
		_, _ = client.Write([]byte{0x05, 0x00})
	}

	var reqHead [4]byte
	if _, err := io.ReadFull(client, reqHead[:]); err != nil || reqHead[0] != 0x05 || reqHead[1] != 0x01 {
		return
	}

	var host string
	switch reqHead[3] {
	case 0x01:
		var ip [4]byte
		if _, err := io.ReadFull(client, ip[:]); err != nil {
			return
		}
		host = net.IP(ip[:]).String()
	case 0x04:
		var ip [16]byte
		if _, err := io.ReadFull(client, ip[:]); err != nil {
			return
		}
		host = net.IP(ip[:]).String()
	case 0x03:
		var dLen [1]byte
		if _, err := io.ReadFull(client, dLen[:]); err != nil {
			return
		}
		dom := make([]byte, int(dLen[0]))
		if _, err := io.ReadFull(client, dom); err != nil {
			return
		}
		host = string(dom)
	default:
		return
	}

	var portBuf [2]byte
	if _, err := io.ReadFull(client, portBuf[:]); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(portBuf[:])

	if !s.available.Load() {
		_, _ = client.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	upstream, err := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprintf("%d", port)), 3*time.Second)
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x04, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()

	s.accepted.Add(1)
	_, _ = client.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
	_ = client.SetDeadline(time.Time{})

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(upstream, client)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
		done <- struct{}{}
	}()
	<-done
}

func TestParseRetryAfterAndTransportPreservesHeader(t *testing.T) {
	baseNow := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)

	// 1. 纯函数解析覆盖：整数秒、小数秒、HTTP-date、负数/零/非法/NaN/Inf/过期日期
	if d, ok := ParseRetryAfter("600", baseNow); !ok || d != 600*time.Second {
		t.Fatalf("ParseRetryAfter(600) = (%v, %v), want 600s", d, ok)
	}
	if d, ok := ParseRetryAfter("1.5", baseNow); !ok || d != 1500*time.Millisecond {
		t.Fatalf("ParseRetryAfter(1.5) = (%v, %v), want 1.5s", d, ok)
	}
	httpDate := baseNow.Add(600 * time.Second).UTC().Format(http.TimeFormat)
	if d, ok := ParseRetryAfter(httpDate, baseNow); !ok || d != 600*time.Second {
		t.Fatalf("ParseRetryAfter(%q) = (%v, %v), want 600s", httpDate, d, ok)
	}
	for _, invalid := range []string{"", "0", "-5", "-1.5", "not-a-date", "NaN", "Inf", "+Inf", "-Inf", baseNow.Add(-10 * time.Second).UTC().Format(http.TimeFormat)} {
		if d, ok := ParseRetryAfter(invalid, baseNow); ok || d != 0 {
			t.Fatalf("ParseRetryAfter(%q) = (%v, %v), want (0, false)", invalid, d, ok)
		}
	}

	// 2. 通过 httptest 验证 Do() 与 Stream() 完整保留 Retry-After（整数秒与 HTTP-date）且过滤敏感头
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rl-seconds":
			w.Header().Set("Retry-After", "600")
			w.Header().Set("Set-Cookie", "session=top-secret-cookie-value")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate_limit_exceeded"}`))
		case "/rl-httpdate":
			future := time.Now().UTC().Add(120 * time.Second).Format(http.TimeFormat)
			w.Header().Set("Retry-After", future)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"service_unavailable"}`))
		case "/rl-invalid":
			w.Header().Set("Retry-After", "-30")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"bad_retry_after"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	gt := NewGoTransport()
	defer func() { _ = gt.Close() }()

	// Do() - 整数秒 600
	respSec, err := gt.Do(context.Background(), Request{Method: "POST", URL: srv.URL + "/rl-seconds"})
	if err != nil {
		t.Fatalf("Do /rl-seconds err = %v", err)
	}
	if respSec.Status != http.StatusTooManyRequests || respSec.RetryAfter != 600*time.Second || respSec.RetryAfterSeconds() != 600 {
		t.Fatalf("Do /rl-seconds = status=%d retryAfter=%v secs=%d", respSec.Status, respSec.RetryAfter, respSec.RetryAfterSeconds())
	}

	// Stream() - 整数秒 600，同时确认 Set-Cookie 不进入 StatusError.Headers
	_, err = gt.Stream(context.Background(), Request{Method: "POST", URL: srv.URL + "/rl-seconds"})
	var statusErr *StatusError
	if !errors.As(err, &statusErr) {
		t.Fatalf("Stream /rl-seconds expected *StatusError, got %T %v", err, err)
	}
	if statusErr.StatusCode() != http.StatusTooManyRequests || statusErr.RetryAfter != 600*time.Second || statusErr.RetryAfterSeconds() != 600 {
		t.Fatalf("Stream /rl-seconds StatusError = %+v secs=%d", statusErr, statusErr.RetryAfterSeconds())
	}
	if HeaderGet(statusErr.Headers, "Retry-After") != "600" {
		t.Fatalf("StatusError.Headers missing Retry-After: %+v", statusErr.Headers)
	}
	if HeaderGet(statusErr.Headers, "Set-Cookie") != "" {
		t.Fatalf("StatusError.Headers leaked Set-Cookie: %+v", statusErr.Headers)
	}

	// Do() - HTTP-date（约 120 秒，容忍执行耗时 +/- 3 秒）
	respDate, err := gt.Do(context.Background(), Request{Method: "POST", URL: srv.URL + "/rl-httpdate"})
	if err != nil {
		t.Fatalf("Do /rl-httpdate err = %v", err)
	}
	if secs := respDate.RetryAfterSeconds(); secs < 117 || secs > 121 {
		t.Fatalf("Do /rl-httpdate RetryAfterSeconds = %d, want ~120", secs)
	}

	// Stream() - HTTP-date
	_, err = gt.Stream(context.Background(), Request{Method: "POST", URL: srv.URL + "/rl-httpdate"})
	var dateStatusErr *StatusError
	if !errors.As(err, &dateStatusErr) {
		t.Fatalf("Stream /rl-httpdate expected *StatusError, got %T %v", err, err)
	}
	if dateStatusErr.StatusCode() != http.StatusServiceUnavailable {
		t.Fatalf("Stream /rl-httpdate status = %d, want 503", dateStatusErr.StatusCode())
	}
	if secs := dateStatusErr.RetryAfterSeconds(); secs < 117 || secs > 121 {
		t.Fatalf("Stream /rl-httpdate RetryAfterSeconds = %d, want ~120", secs)
	}

	// 负数/非法值安全忽略为 0
	respInvalid, err := gt.Do(context.Background(), Request{Method: "POST", URL: srv.URL + "/rl-invalid"})
	if err != nil {
		t.Fatalf("Do /rl-invalid err = %v", err)
	}
	if respInvalid.RetryAfter != 0 || respInvalid.RetryAfterSeconds() != 0 {
		t.Fatalf("Do /rl-invalid expected 0, got %v / %d", respInvalid.RetryAfter, respInvalid.RetryAfterSeconds())
	}
	_, err = gt.Stream(context.Background(), Request{Method: "POST", URL: srv.URL + "/rl-invalid"})
	var invStatusErr *StatusError
	if !errors.As(err, &invStatusErr) || invStatusErr.RetryAfter != 0 || invStatusErr.RetryAfterSeconds() != 0 {
		t.Fatalf("Stream /rl-invalid expected 0 RetryAfter, got err=%v", err)
	}
}

func TestGoTransportStreamLargeBase64PNGAndChunkLimit(t *testing.T) {
	if DefaultMaxChunkBytes < 32<<20 {
		t.Fatalf("DefaultMaxChunkBytes = %d, want >= 32 MiB", DefaultMaxChunkBytes)
	}
	if DefaultMaxResponseBytes < 64<<20 {
		t.Fatalf("DefaultMaxResponseBytes = %d, want >= 64 MiB", DefaultMaxResponseBytes)
	}

	// 构造 >= 4,200,000 字节的有效 PNG（未压缩 NRGBA，1024x1028 -> ~4.21 MB 有效 PNG，Base64 后约 5.62 MiB 单帧）
	img := image.NewNRGBA(image.Rect(0, 0, 1024, 1028))
	for y := 0; y < 1028; y += 64 {
		for x := 0; x < 1024; x += 64 {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 0x7f, A: 0xff})
		}
	}
	var pngBuf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&pngBuf, img); err != nil {
		t.Fatalf("encode valid png: %v", err)
	}
	pngBytes := pngBuf.Bytes()
	if len(pngBytes) < 4_200_000 {
		t.Fatalf("generated png too small: %d bytes, want >= 4200000", len(pngBytes))
	}
	if cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes)); err != nil || cfg.Width != 1024 || cfg.Height != 1028 {
		t.Fatalf("generated bytes are not valid PNG: cfg=%+v err=%v", cfg, err)
	}

	b64 := base64.StdEncoding.EncodeToString(pngBytes)
	eventPayload := fmt.Sprintf(`{"type":"response.completed","image_b64":%q}`, b64)
	if len(eventPayload) <= 4<<20 {
		t.Fatalf("expected SSE single frame > 4 MiB, got %d bytes", len(eventPayload))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		// 先发送若干心跳注释块，验证心跳不会侵占后续大图单帧配额
		_, _ = w.Write([]byte(": stream-open\n\n: keep-alive\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = w.Write([]byte("event: response.completed\ndata: "))
		_, _ = w.Write([]byte(eventPayload))
		_, _ = w.Write([]byte("\n\ndata: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	// 1. 默认 GoTransport 完整无损读出 ~5.6 MiB 单帧 Base64 PNG SSE 事件
	gt := NewGoTransport()
	defer func() { _ = gt.Close() }()

	stream, err := gt.Stream(context.Background(), Request{
		Method: "POST",
		URL:    srv.URL + "/v1/responses",
	})
	if err != nil {
		t.Fatalf("Stream large png failed: %v", err)
	}
	defer func() { _ = stream.Close() }()

	frame, err := stream.Recv(context.Background())
	if err != nil {
		t.Fatalf("Recv large png frame failed: %v", err)
	}
	var parsed struct {
		Type     string `json:"type"`
		ImageB64 string `json:"image_b64"`
	}
	if err := json.Unmarshal([]byte(frame), &parsed); err != nil {
		t.Fatalf("unmarshal large sse frame: %v", err)
	}
	decoded, err := base64.StdEncoding.DecodeString(parsed.ImageB64)
	if err != nil {
		t.Fatalf("base64 decode large png: %v", err)
	}
	if !bytes.Equal(decoded, pngBytes) {
		t.Fatalf("decoded png mismatch: got %d bytes want %d bytes", len(decoded), len(pngBytes))
	}

	doneFrame, err := stream.Recv(context.Background())
	if err != nil || doneFrame != "[DONE]" {
		t.Fatalf("second frame = %q err=%v, want [DONE]", doneFrame, err)
	}
	if _, err := stream.Recv(context.Background()); !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF, got %v", err)
	}

	// 2. 超过硬上限时仍安全返回 ErrStreamChunkTooLarge
	capped := NewGoTransport(GoTransportOptions{MaxChunkBytes: 1 << 20})
	defer func() { _ = capped.Close() }()

	cappedStream, err := capped.Stream(context.Background(), Request{
		Method: "POST",
		URL:    srv.URL + "/v1/responses",
	})
	if err != nil {
		t.Fatalf("capped Stream open failed: %v", err)
	}
	defer func() { _ = cappedStream.Close() }()

	if _, err := cappedStream.Recv(context.Background()); !errors.Is(err, ErrStreamChunkTooLarge) {
		t.Fatalf("expected ErrStreamChunkTooLarge when frame exceeds limit, got %v", err)
	}
}

// TestGoTransportPreservesMultipleSetCookieHeaders 验证 Major-5：
// 上游返回多条 Set-Cookie 响应头（例如首条 Cloudflare __cf_bm、次条 better-auth.session_token）时，
// GoTransport.Do 的 flattenHeaders 必须保留全部 Set-Cookie，不得丢弃次条认证会话 cookie。
func TestGoTransportPreservesMultipleSetCookieHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "__cf_bm=cf_bot_token_123; Path=/; HttpOnly; Secure; SameSite=None")
		w.Header().Add("Set-Cookie", "__Secure-better-auth.session_token=new-sess; Path=/; HttpOnly; Secure; SameSite=Lax")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	gt := NewGoTransport()
	defer func() { _ = gt.Close() }()

	resp, err := gt.Do(context.Background(), Request{
		Method: http.MethodGet,
		URL:    srv.URL + "/api/auth/get-session",
	})
	if err != nil {
		t.Fatalf("GoTransport.Do failed: %v", err)
	}
	sc := HeaderGet(resp.Headers, "Set-Cookie")
	if !strings.Contains(sc, "__cf_bm=cf_bot_token_123") || !strings.Contains(sc, "__Secure-better-auth.session_token=new-sess") {
		t.Fatalf("expected both Set-Cookie headers preserved, got %q", sc)
	}
}

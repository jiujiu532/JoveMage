package testkit

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSandboxIsolationAndManualClock(t *testing.T) {
	sb := NewSandbox(t)
	for _, dir := range []string{sb.RootDir, sb.DataDir, sb.BackupDir, sb.WebRoot} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("expected isolated directory %s to exist, err=%v", dir, err)
		}
	}
	indexBytes, err := os.ReadFile(filepath.Join(sb.WebRoot, "index.html"))
	if err != nil {
		t.Fatalf("read sandbox index.html: %v", err)
	}
	if !IsSPAShellBody("text/html; charset=utf-8", string(indexBytes)) {
		t.Fatalf("expected IsSPAShellBody=true for sandbox index.html")
	}
	if IsSPAShellBody("application/json", `{"error":{"message":"not found"}}`) {
		t.Fatalf("expected IsSPAShellBody=false for JSON error")
	}

	env := CleanEnv(map[string]string{"JOVEMAGE_TEST_FLAG": "1"})
	if v, ok := env("JOVEMAGE_TEST_FLAG"); !ok || v != "1" {
		t.Fatalf("expected override env, got %q/%v", v, ok)
	}
	if _, ok := env("PATH"); ok {
		t.Fatalf("CleanEnv must not leak host environment variables")
	}

	clock := NewManualClock(time.Time{})
	start := clock.Now()
	next := clock.Advance(15 * time.Minute)
	if !next.Equal(start.Add(15 * time.Minute)) || !clock.Now().Equal(next) {
		t.Fatalf("unexpected clock advance: start=%v next=%v", start, next)
	}
}

func TestMockProxyAndUpstreamHTTPAndFailureNoDirectFallback(t *testing.T) {
	upstream := NewMockUpstream(t)
	upstream.Handle("POST", "/v1/generate", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	proxySrv := NewMockProxy(t, "proxy-user", "proxy-secret-9988")
	if strings.Contains(proxySrv.RedactedURL(), "proxy-secret-9988") {
		t.Fatalf("RedactedURL leaked password: %s", proxySrv.RedactedURL())
	}

	parsedProxy, err := url.Parse(proxySrv.ProxyURL())
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyURL(parsedProxy),
		},
		Timeout: 3 * time.Second,
	}
	defer client.CloseIdleConnections()

	req, err := http.NewRequest(http.MethodPost, upstream.BaseURL()+"/v1/generate", strings.NewReader(`{"prompt":"cat"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer upstream-secret-token")
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request via mock proxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("unexpected response status=%d body=%s", resp.StatusCode, string(body))
	}

	if upstream.Count() != 1 {
		t.Fatalf("expected 1 upstream request, got %d", upstream.Count())
	}
	upRec := upstream.Records()[0]
	if !upRec.HasAuthorization || upRec.Path != "/v1/generate" {
		t.Fatalf("unexpected upstream record: %+v", upRec)
	}

	proxyRecs := proxySrv.Records()
	if len(proxyRecs) != 1 || !proxyRecs[0].HasProxyAuth || !proxyRecs[0].AuthAccepted {
		t.Fatalf("unexpected proxy records: %+v", proxyRecs)
	}

	// 代理不可用时：请求必须失败在代理层（502），上游不得收到第 2 次直连请求。
	proxySrv.SetAvailable(false)
	resp2, err := client.Do(req.Clone(req.Context()))
	if err == nil {
		_ = resp2.Body.Close()
		if resp2.StatusCode != http.StatusBadGateway {
			t.Fatalf("expected 502 from unavailable proxy, got %d", resp2.StatusCode)
		}
	}
	if upstream.Count() != 1 {
		t.Fatalf("proxy outage leaked direct request to upstream: count=%d", upstream.Count())
	}
}

func TestMockProxyConnectTunnel(t *testing.T) {
	tlsUpstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("tls-tunneled-ok"))
	}))
	defer tlsUpstream.Close()

	proxySrv := NewMockProxy(t, "tunnel-u", "tunnel-p")
	parsedProxy, err := url.Parse(proxySrv.ProxyURL())
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(parsedProxy),
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
		Timeout: 3 * time.Second,
	}
	defer client.CloseIdleConnections()

	resp, err := client.Get(tlsUpstream.URL + "/probe")
	if err != nil {
		t.Fatalf("HTTPS request over CONNECT proxy failed: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(raw) != "tls-tunneled-ok" {
		t.Fatalf("unexpected CONNECT response: status=%d body=%q", resp.StatusCode, string(raw))
	}

	recs := proxySrv.Records()
	if len(recs) != 1 || recs[0].Method != http.MethodConnect || !recs[0].AuthAccepted {
		t.Fatalf("expected CONNECT proxy record, got %+v", recs)
	}
}

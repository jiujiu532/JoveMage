//go:build dbintegration && p7capacity

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit/p7db"
	"github.com/jiujiu532/jovemage/internal/transport"
)

const (
	p7Admin   = "p7-test-only-admin"
	p7Size    = 256
	p7Delay   = 10 * time.Millisecond
	p7Limit   = 32
	p7Timeout = 5 * time.Second
)

// 仅允许 CI 的两种固定连接模板；不把任意 DSN、宿主配置或代理环境传给应用。
func p7CapacityEnv(t *testing.T, backend string) config.EnvLookup {
	t.Helper()
	env := map[string]string{config.AdminPasswordEnv: p7Admin, storage.BackendEnv: backend}
	if backend != storage.BackendSQLite {
		env[storage.DSNEnv] = p7db.Require(t, backend, true)
	}
	return func(k string) (string, bool) { v, ok := env[k]; return v, ok }
}

type p7CapacityFixture struct {
	opts                     Options
	png                      []byte
	key, owner, proxyURL     string
	proxy, upstream, blocked atomic.Int64
	// 仅保留每个成功请求的幂等键与相对路径，用于排空后逐条核账。
	images map[string]string
}

func newP7CapacityFixture(t *testing.T, backend string) *p7CapacityFixture {
	t.Helper()
	env := p7CapacityEnv(t, backend)
	f := &p7CapacityFixture{png: makeP4TestPNG(t, 32, 120, 180, p7Size, p7Size), images: make(map[string]string)}
	encoded := base64.StdEncoding.EncodeToString(f.png)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != chatgpt.CodexResponsesPath || r.Header.Get("X-P7-Proxy") != "local" {
			f.blocked.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		id := f.upstream.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-time.After(p7Delay):
		case <-r.Context().Done():
			return
		}
		writeP6SSE(w,
			fmt.Sprintf(`{"type":"response.output_item.done","item":{"id":"img-%d","type":"image_generation_call","result":"%s"}}`, id, encoded),
			fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp-%d","output":[]}}`, id))
	}))
	t.Cleanup(up.Close)
	endpoint := up.URL + chatgpt.CodexResponsesPath
	// 不提供 CONNECT、通用转发或重定向；代理只向上面这个本进程端点发 POST。
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.String() != endpoint {
			f.blocked.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		f.proxy.Add(1)
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, r.Body)
		req.Header = r.Header.Clone()
		req.Header.Set("X-P7-Proxy", "local")
		res, err := up.Client().Transport.RoundTrip(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer res.Body.Close()
		w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	}))
	t.Cleanup(proxy.Close)
	f.proxyURL = proxy.URL
	tr := transport.NewGoTransport()
	t.Cleanup(func() { _ = tr.Close() })
	guard := transport.RoundTripFunc(func(ctx context.Context, req transport.Request) (transport.Response, error) {
		if req.Method != http.MethodPost || req.URL != endpoint || req.Proxy != proxy.URL || !req.RequireProxy {
			f.blocked.Add(1)
			return transport.Response{}, errors.New("unexpected capacity egress")
		}
		follow := false
		req.FollowRedirects = &follow
		req.Timeout = p7Timeout
		if req.Stream {
			stream, err := tr.Stream(ctx, req)
			return transport.Response{Stream: stream}, err
		}
		return tr.Do(ctx, req)
	})
	root := t.TempDir()
	f.opts = Options{ConfigPath: filepath.Join(root, "config.json"), DataDir: filepath.Join(root, "data"),
		Listen: "127.0.0.1:0", Env: env, Transport: guard}
	if err := config.WriteBootstrapConfig(t.Context(), f.opts.ConfigPath, map[string]any{
		"channels": map[string]any{"chatgpt": map[string]any{"enabled": true, "base_url": up.URL, "skip_sentinel": true}},
	}); err != nil {
		t.Fatal("cannot initialize temporary config")
	}
	return f
}

func (f *p7CapacityFixture) seed(t *testing.T, app *App) {
	t.Helper()
	h := app.Handler()
	admin := loginP6Admin(t, h, p7Admin)
	items := make([]map[string]any, p7Limit)
	for i := range items {
		id := fmt.Sprintf("capacity-%d", i)
		jwt := makeP10UnsignedJWT(map[string]any{"client_id": accounts.CodexOAuthClientID,
			"https://api.openai.com/auth": map[string]any{"chatgpt_plan_type": "plus", "chatgpt_account_id": id}})
		items[i] = map[string]any{"access_token": jwt, "email": id + "@example.invalid", "status": "正常", "quota": 30000, "proxy": f.proxyURL}
	}
	if rec := admin.do(h, http.MethodPost, "/api/accounts", mustP6JSON(map[string]any{"accounts": items})); rec.Code != http.StatusOK {
		t.Fatalf("cannot seed test accounts: status=%d", rec.Code)
	}
	f.owner, f.key = createP6APIKey(t, h, admin, "capacity")
}

// 禁止重放 POST；读取结果也只拼接已校验的本地相对路径，不跟随响应 URL。
func (f *p7CapacityFixture) generate(ctx context.Context, srv *httptest.Server, id string) (kind, rel string) {
	body := fmt.Sprintf(`{"model":"gpt-image-2.6","prompt":"%s","response_format":"url","n":1}`, id)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/images/generations", io.NopCloser(strings.NewReader(body)))
	req.Header.Set("Authorization", "Bearer "+f.key)
	req.Header.Set("Idempotency-Key", id)
	req.Header.Set("Content-Type", "application/json")
	res, err := srv.Client().Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "timeout", ""
		}
		return "transport", ""
	}
	defer res.Body.Close()
	var out struct {
		Data  []struct{ URL string }
		Error struct{ Code, Message string }
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout", ""
	}
	if err != nil || json.Unmarshal(raw, &out) != nil {
		return "invalid", ""
	}
	switch {
	case res.StatusCode == http.StatusOK:
		if len(out.Data) == 1 {
			u, err := url.Parse(out.Data[0].URL)
			if err == nil && strings.HasPrefix(u.Path, "/images/") && (u.Host == "" || "http://"+u.Host == srv.URL) {
				rel := strings.TrimPrefix(u.Path, "/images/")
				if filepath.IsLocal(rel) && filepath.ToSlash(filepath.Clean(rel)) == rel {
					return "ok", rel
				}
			}
		}
		return "invalid", ""
	case res.StatusCode == http.StatusTooManyRequests && out.Error.Code == media.ErrCodeRateLimitExceeded && strings.Contains(out.Error.Message, "local rate budget"):
		return "policy", ""
	case res.StatusCode == http.StatusTooManyRequests || out.Error.Code == media.ErrCodeNoAvailableAccount || out.Error.Code == media.ErrCodeProxyUnavailable:
		return "resource", ""
	case res.StatusCode == http.StatusBadGateway || res.StatusCode == http.StatusGatewayTimeout:
		return "upstream", ""
	case res.StatusCode >= 500:
		return "server", ""
	default:
		return "invalid", ""
	}
}

func (f *p7CapacityFixture) readBack(t *testing.T, srv *httptest.Server, rel string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/images/"+rel, nil)
	req.Header.Set("Authorization", "Bearer "+f.key)
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal("authorized image read failed")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(len(f.png)+1)))
	if err != nil || res.StatusCode != http.StatusOK || !bytes.Equal(data, f.png) {
		t.Fatal("authorized image bytes mismatch")
	}
}

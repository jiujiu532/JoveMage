package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/chatgpt"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/transport"
)

func probeEnvNoop(string) (string, bool) { return "", false }

// probeServer 构造带 ProbeRefresher 的 handler。accountsList 非空时同时装配 durable
// AccountsRepository（JSON 后端）。probe 为 nil 时用 chatgpt.MeQuotaProbe + fake
// transport（fakeMe 路由 /me 与 /conversation/init）。
func probeServer(t *testing.T, mgr *control.Manager, accountsList []map[string]any, fakeMe func(transport.Request) transport.Response) (http.Handler, *config.Store) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{Path: filepath.Join(dir, "config.json"), Version: "0.9.1", Env: probeEnvNoop})
	if err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	if len(accountsList) > 0 {
		if err := writer.SaveAccounts(context.Background(), accountsList); err != nil {
			t.Fatal(err)
		}
	}
	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	pool := accounts.NewPoolFromRaw(reader.LoadAccounts(), accounts.PoolConfig{Now: func() time.Time { return now }})
	registry := proxy.LoadGroupRegistry(store.Raw())
	var durable accounts.AccountProbeRepository
	if len(accountsList) > 0 {
		domain := accounts.NewAccountsDomain(store, writer, accountsPath, registry, pool)
		domain.SetChannelRegistry(channels.Default())
		durable = accounts.NewAccountsRepository(domain)
	}
	var probe channels.QuotaProbe
	if fakeMe != nil {
		probe = chatgpt.NewMeQuotaProbe(transport.NewFakeTransport(func(_ context.Context, req transport.Request) (transport.Response, error) {
			return fakeMe(req), nil
		}))
	} else {
		probe = noopQuotaProbe{}
	}
	refresher := &accounts.ProbeRefresher{
		Pool:      pool,
		Durable:   durable,
		ProbeFor:  chatgptProbeResolver(probe),
		Now:       func() time.Time { return now },
		Freshness: 5 * time.Minute,
	}
	h := NewWithOptions(Options{
		Config:         store,
		Logger:         observability.NewLogger(nil),
		Calls:          observability.NewCallRecorder(),
		Storage:        reader,
		Channels:       channels.Default(),
		Control:        mgr,
		Accounts:       pool,
		Proxy:          registry,
		ProbeRefresher: refresher,
	})
	return h, store
}

// noopQuotaProbe 恒 unreachable（测试空 probe 场景）。
type noopQuotaProbe struct{}

func (noopQuotaProbe) Probe(context.Context, map[string]any) (channels.QuotaProbeResult, error) {
	return channels.QuotaProbeResult{Outcome: channels.ProbeUnreachable}, nil
}

// chatgptProbeResolver 只把 chatgpt 渠道账号解析到 probe。
func chatgptProbeResolver(p channels.QuotaProbe) func(accounts.AccountSnapshot) (channels.QuotaProbe, bool) {
	return func(snap accounts.AccountSnapshot) (channels.QuotaProbe, bool) {
		if snap.ChannelID != "chatgpt" {
			return nil, false
		}
		return p, true
	}
}

func activeProbeManager(t *testing.T) *control.Manager {
	t.Helper()
	mgr := control.NewManager([]string{control.DomainAccounts}, controlFlags{control.DomainAccounts: true})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainAccounts, "snap-probe", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainAccounts)
	return mgr
}

func TestAccountProbeSuccessClosedLoop(t *testing.T) {
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	handler, _ := probeServer(t, activeProbeManager(t),
		[]map[string]any{
			{"access_token": "tok-a", "source_type": "web", "status": "正常", "quota": 5,
				"last_remote_checked_at": now.Add(-10 * time.Minute).Format(time.RFC3339Nano)},
		},
		func(req transport.Request) transport.Response {
			if req.Method == http.MethodGet {
				return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{"id": "user-a"})}
			}
			return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{
				"limits_progress": []any{map[string]any{"feature_name": "image_gen", "remaining": 3}},
			})}
		})

	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/probe", "test-auth", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if payload["current_available"] != float64(1) {
		t.Fatalf("current_available = %#v", payload["current_available"])
	}
	if payload["pool_refreshed"] != float64(1) {
		t.Fatalf("pool_refreshed = %#v", payload["pool_refreshed"])
	}
	probed, _ := payload["probed"].(map[string]any)
	if probed["ok"] != float64(1) || probed["unreachable"] != float64(0) {
		t.Fatalf("probed = %#v", probed)
	}
	if payload["generation"] == nil || payload["generation"] == float64(0) {
		t.Fatalf("generation = %#v", payload["generation"])
	}
	if payload["pool_last_checked_at"] == nil {
		t.Fatal("pool_last_checked_at must be set")
	}
}

func TestAccountProbeRequireAdmin(t *testing.T) {
	handler, _ := probeServer(t, activeProbeManager(t), nil, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/probe", "", `{}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestAccountProbeMethodNotAllowed(t *testing.T) {
	handler, _ := probeServer(t, activeProbeManager(t), nil, nil)
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		rec := authUsersRequest(t, handler, method, "/api/accounts/probe", "test-auth", `{}`)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d", method, rec.Code)
		}
	}
}

func TestAccountProbeMalformedJSON400BeforeGate(t *testing.T) {
	handler, _ := probeServer(t, control.NewManager(nil, controlFlags{}), nil, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/probe", "test-auth", `{bad json`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "invalid_request" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountProbeControlNil503(t *testing.T) {
	// Control 未装配 → 503 write_not_enabled。
	handler, _ := probeServer(t, nil, nil, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/probe", "test-auth", `{}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountProbeOwnerInactive503(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainAccounts}, controlFlags{})
	handler, _ := probeServer(t, mgr, nil, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/probe", "test-auth", `{}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountProbeOwnerActiveFlagOff503(t *testing.T) {
	mgr := control.NewManager([]string{control.DomainAccounts}, controlFlags{})
	ctrl := control.NewController(mgr, nil)
	if err := ctrl.Switch(control.DomainAccounts, "snap-probe", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainAccounts)
	handler, _ := probeServer(t, mgr, nil, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/probe", "test-auth", `{}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "write_not_enabled" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountProbeSourceTypeFilterAndBatchSize(t *testing.T) {
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	// 3 个过期账号但 batch_size=1 → 只探 1 个。
	handler, _ := probeServer(t, activeProbeManager(t),
		[]map[string]any{
			{"access_token": "tok-1", "source_type": "web", "status": "正常", "quota": 1,
				"last_remote_checked_at": now.Add(-10 * time.Minute).Format(time.RFC3339Nano)},
			{"access_token": "tok-2", "source_type": "web", "status": "正常", "quota": 1,
				"last_remote_checked_at": now.Add(-11 * time.Minute).Format(time.RFC3339Nano)},
			{"access_token": "tok-3", "source_type": "web", "status": "正常", "quota": 1,
				"last_remote_checked_at": now.Add(-12 * time.Minute).Format(time.RFC3339Nano)},
		},
		func(req transport.Request) transport.Response {
			if req.Method == http.MethodGet {
				return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{"id": "user-x"})}
			}
			return transport.Response{Status: 200, Body: transport.JSONBody(map[string]any{
				"limits_progress": []any{map[string]any{"feature_name": "image_gen", "remaining": 2}},
			})}
		})
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/probe", "test-auth", `{"batch_size":1}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeAuthResult(t, rec)
	if payload["pool_refreshed"] != float64(1) {
		t.Fatalf("pool_refreshed = %#v (batch_size must cap)", payload["pool_refreshed"])
	}
}

func TestAccountProbeInvalidSourceType400(t *testing.T) {
	handler, _ := probeServer(t, activeProbeManager(t), nil, nil)
	rec := authUsersRequest(t, handler, http.MethodPost, "/api/accounts/probe", "test-auth", `{"source_type":123}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	detail := decodeAuthResult(t, rec)["detail"].(map[string]any)
	if detail["code"] != "invalid_request" {
		t.Fatalf("code = %#v", detail)
	}
}

func TestAccountProbeHeadNoBody(t *testing.T) {
	// HEAD 不是合法方法 → 405，不写 body。
	handler, _ := probeServer(t, activeProbeManager(t), nil, nil)
	req := httptest.NewRequest(http.MethodHead, "/api/accounts/probe", nil)
	req.Header.Set("Authorization", "Bearer test-auth")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d", rec.Code)
	}
}

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/httpapi"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

// TestP1App_GinWiringIPAccessPolicyAndTrustedProxiesPassthrough 验证组合根（app.New）
// 正确透传 IPAccessPolicy 与 TrustedProxies 至 Gin 入站路由：
//  1. 全局与密钥级 IP 拒绝时 /v1/models、/v1/images/generations（含单尾斜杠别名）与 /images/* 返回 403，
//     0 上游调用、0 用量记账且不泄露名单；
//  2. 策略提供方读取失败时 fail-closed 返回 503（不回退为空策略放行）；
//  3. 经可信代理转发白名单 IP 后正常 200 生图、落盘并允许归属读图；
//  4. 损坏的 TrustedProxies 配置在组合根启动后仍 fail-closed 返回 503。
func TestP1App_GinWiringIPAccessPolicyAndTrustedProxiesPassthrough(t *testing.T) {
	t.Setenv(config.AuthKeyEnv, "p1-app-wiring-admin-pw")
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	configPath := filepath.Join(root, "conf", "config.json")

	var (
		policyMu    sync.RWMutex
		currentSnap httpapi.IPAccessSnapshot
		policyErr   error
		seenKeyIDs  []string
	)
	setPolicy := func(snap httpapi.IPAccessSnapshot, err error) {
		policyMu.Lock()
		defer policyMu.Unlock()
		currentSnap = snap
		policyErr = err
	}
	provider := httpapi.IPAccessPolicyFunc(func(_ context.Context, keyID string) (httpapi.IPAccessSnapshot, error) {
		policyMu.Lock()
		seenKeyIDs = append(seenKeyIDs, keyID)
		snap, err := currentSnap, policyErr
		policyMu.Unlock()
		return snap, err
	})

	var providerCalls atomic.Int32
	pngBytes := makeAppTestPNG(t)
	application, err := New(Options{
		ConfigPath:     configPath,
		DataDir:        dataDir,
		Listen:         "127.0.0.1:0",
		Storage:        storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
		ImageProviders: map[string]channels.ImageProvider{"vivify": stubChannelImageProvider{pngBytes: pngBytes, calls: &providerCalls}},
		IPAccessPolicy: provider,
		TrustedProxies: []string{"10.0.0.0/8", "fd00::/8"},
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}

	sess := loginAppAdmin(t, application, "p1-app-wiring-admin-pw")
	adminDo := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, sess.newRequest(method, path, body))
		return rec
	}

	if rec := adminDo(http.MethodPost, "/api/settings", `{"channels":{"vivify":{"enabled":true}}}`); rec.Code != http.StatusOK {
		t.Fatalf("enable vivify = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminDo(http.MethodPost, "/api/accounts",
		`{"accounts":[{"source_type":"vivify","session_token":"vivify-p1-wiring-tok","remaining_credits":50}]}`); rec.Code != http.StatusOK {
		t.Fatalf("import vivify account = %d %s", rec.Code, rec.Body.String())
	}
	keyRec := adminDo(http.MethodPost, "/api/keys", `{"name":"P1WiringClient","allowed_channels":["vivify"]}`)
	if keyRec.Code != http.StatusOK {
		t.Fatalf("create key = %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyResp struct {
		Key  string `json:"key"`
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	if err := json.Unmarshal(keyRec.Body.Bytes(), &keyResp); err != nil {
		t.Fatal(err)
	}
	rawAPIKey := keyResp.Key
	keyID := keyResp.Item.ID

	// 1. 黑名单拒绝（覆盖 /v1/models、/v1/images/generations 与 /v1/images/generations/）→ 403、0 出站、0 计量。
	setPolicy(httpapi.IPAccessSnapshot{
		Global: httpapi.IPListRule{Allow: []string{"198.51.100.0/24"}, Deny: []string{"198.51.100.99"}},
	}, nil)
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/models", ""},
		{http.MethodPost, "/v1/images/generations", `{"model":"vivify-gpt-image-2","prompt":"blocked"}`},
		{http.MethodPost, "/v1/images/generations/", `{"model":"vivify-gpt-image-2","prompt":"blocked slash"}`},
	} {
		req := httptest.NewRequest(tc.method, "http://127.0.0.1"+tc.path, strings.NewReader(tc.body))
		req.RemoteAddr = "198.51.100.99:55555"
		req.Header.Set("Authorization", "Bearer "+rawAPIKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		application.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"ip_not_allowed"`) {
			t.Fatalf("%s %s denied = %d body=%s, want 403 ip_not_allowed", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		testkit.AssertNoSecrets(t, "app 403 must not leak IP list", rec.Body.String(), "198.51.100.99", "198.51.100.0/24")
	}

	// 2. 策略提供方失败 → fail-closed 503，绝不泄露内部错误细节。
	setPolicy(httpapi.IPAccessSnapshot{}, errors.New("secret-db-dsn-down"))
	errReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations",
		strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"provider err"}`))
	errReq.RemoteAddr = "198.51.100.10:55555"
	errReq.Header.Set("Authorization", "Bearer "+rawAPIKey)
	errReq.Header.Set("Content-Type", "application/json")
	errRec := httptest.NewRecorder()
	application.Handler().ServeHTTP(errRec, errReq)
	if errRec.Code != http.StatusServiceUnavailable || !strings.Contains(errRec.Body.String(), `"access_policy_unavailable"`) {
		t.Fatalf("provider error = %d body=%s, want 503 access_policy_unavailable", errRec.Code, errRec.Body.String())
	}
	testkit.AssertNoSecrets(t, "app 503 must not leak internal err", errRec.Body.String(), "secret-db-dsn-down")

	if providerCalls.Load() != 0 {
		t.Fatalf("rejected requests triggered provider calls = %d, want 0", providerCalls.Load())
	}
	usageZeroRec := adminDo(http.MethodGet, "/api/channel-usage", "")
	var usageZero struct {
		Total int `json:"total"`
	}
	_ = json.Unmarshal(usageZeroRec.Body.Bytes(), &usageZero)
	if usageZero.Total != 0 {
		t.Fatalf("rejected requests recorded usage = %d, want 0", usageZero.Total)
	}

	// 3. 经可信代理链转发白名单 IP → 正常 200 生图（含单尾斜杠同幂等键重放不重复出站）+ /images/* 归属读图受 IP 名单约束。
	setPolicy(httpapi.IPAccessSnapshot{
		Global: httpapi.IPListRule{Allow: []string{"198.51.100.0/24"}},
		Key:    httpapi.IPListRule{Allow: []string{"198.51.100.10"}},
	}, nil)
	genReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations",
		strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"allowed app wiring","response_format":"url"}`))
	genReq.Host = "127.0.0.1"
	genReq.RemoteAddr = "10.1.2.3:443"
	genReq.Header.Set("X-Forwarded-For", "192.0.2.9, 198.51.100.10, fd00::2")
	genReq.Header.Set("Authorization", "Bearer "+rawAPIKey)
	genReq.Header.Set("Content-Type", "application/json")
	genReq.Header.Set("Idempotency-Key", "p1-app-wiring-idem")
	genRec := httptest.NewRecorder()
	application.Handler().ServeHTTP(genRec, genReq)
	if genRec.Code != http.StatusOK || providerCalls.Load() != 1 {
		t.Fatalf("allowed generate = %d calls=%d body=%s", genRec.Code, providerCalls.Load(), genRec.Body.String())
	}
	policyMu.RLock()
	if len(seenKeyIDs) == 0 || seenKeyIDs[len(seenKeyIDs)-1] != keyID {
		t.Fatalf("provider keyID = %v, want %s", seenKeyIDs, keyID)
	}
	policyMu.RUnlock()

	var genPayload map[string]any
	if err := json.Unmarshal(genRec.Body.Bytes(), &genPayload); err != nil {
		t.Fatal(err)
	}
	imgURL := genPayload["data"].([]any)[0].(map[string]any)["url"].(string)
	imgPath := strings.TrimPrefix(imgURL, "http://127.0.0.1")

	// 受保护图片在白名单 IP 下 200，黑名单/非白名单 IP 下 403。
	okImgReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+imgPath, nil)
	okImgReq.RemoteAddr = "10.1.2.3:443"
	okImgReq.Header.Set("X-Forwarded-For", "198.51.100.10")
	okImgReq.Header.Set("Authorization", "Bearer "+rawAPIKey)
	okImgRec := httptest.NewRecorder()
	application.Handler().ServeHTTP(okImgRec, okImgReq)
	if okImgRec.Code != http.StatusOK || !bytes.Equal(okImgRec.Body.Bytes(), pngBytes) {
		t.Fatalf("allowed GET %s = %d", imgPath, okImgRec.Code)
	}

	denyImgReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+imgPath, nil)
	denyImgReq.RemoteAddr = "198.51.100.55:443"
	denyImgReq.Header.Set("Authorization", "Bearer "+rawAPIKey)
	denyImgRec := httptest.NewRecorder()
	application.Handler().ServeHTTP(denyImgRec, denyImgReq)
	if denyImgRec.Code != http.StatusForbidden {
		t.Fatalf("denied GET %s = %d, want 403", imgPath, denyImgRec.Code)
	}

	// 4. 损坏的 TrustedProxies 经 app.New 透传后仍 fail-closed 返回 503。
	badApp, err := New(Options{
		ConfigPath:     configPath,
		DataDir:        dataDir,
		Listen:         "127.0.0.1:0",
		Storage:        storage.NewJSONReader(storage.JSONOptions{DataDir: dataDir}),
		ImageProviders: map[string]channels.ImageProvider{"vivify": stubChannelImageProvider{pngBytes: pngBytes}},
		TrustedProxies: []string{"not-a-valid-cidr/99"},
	})
	if err != nil {
		t.Fatalf("app.New with bad trusted proxies: %v", err)
	}
	badTPReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/v1/models", nil)
	badTPReq.Header.Set("Authorization", "Bearer "+rawAPIKey)
	badTPRec := httptest.NewRecorder()
	badApp.Handler().ServeHTTP(badTPRec, badTPReq)
	if badTPRec.Code != http.StatusServiceUnavailable || !strings.Contains(badTPRec.Body.String(), `"access_policy_unavailable"`) {
		t.Fatalf("bad TrustedProxies = %d body=%s, want 503", badTPRec.Code, badTPRec.Body.String())
	}
}

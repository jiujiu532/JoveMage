package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"image/color"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

// TestP1IPAccess_UnitValidatorAndClientIPResolver 验证 IPv4/IPv6/CIDR 校验与可信代理链解析。
func TestP1IPAccess_UnitValidatorAndClientIPResolver(t *testing.T) {
	// 1. 规则语法校验
	if err := ValidateIPListRule(IPListRule{
		Allow: []string{"192.168.1.10", "10.0.0.0/8", "2001:db8::1", "2001:db8:abcd::/48", "::ffff:203.0.113.5"},
		Deny:  []string{"203.0.113.0/24", "::ffff:198.51.100.0/120"},
	}); err != nil {
		t.Fatalf("valid IP/CIDR rule rejected: %v", err)
	}
	for _, bad := range []string{
		"", "not-an-ip", "999.1.1.1", "10.0.0.1/33", "2001:db8::/129", "http://1.2.3.4",
		" 192.168.1.1", "192.168.1.1 ", "10.0.0.0/8\n", "\t2001:db8::1",
		"fe80::1%eth0", "fe80::/64%eth0",
	} {
		if err := ValidateIPListRule(IPListRule{Allow: []string{bad}}); err == nil {
			t.Fatalf("expected error for invalid rule %q", bad)
		}
	}
	if _, err := NewClientIPResolver([]string{"bad-proxy-cidr"}); err == nil {
		t.Fatal("expected error for invalid trusted proxy")
	}
	if _, err := NewClientIPResolver([]string{"fe80::1%eth0"}); err == nil {
		t.Fatal("expected error for trusted proxy with IPv6 zone")
	}

	// 2. 默认不信任转发头（直连伪造 X-Forwarded-For / X-Real-IP 必须被忽略）
	noTrust, err := NewClientIPResolver(nil)
	if err != nil {
		t.Fatal(err)
	}
	reqDirect := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqDirect.RemoteAddr = "198.51.100.77:54321"
	reqDirect.Header.Set("X-Forwarded-For", "127.0.0.1, 10.0.0.5")
	reqDirect.Header.Set("X-Real-IP", "10.0.0.6")
	ip, ok := noTrust.Resolve(reqDirect)
	if !ok || ip.String() != "198.51.100.77" {
		t.Fatalf("direct without trusted proxies = (%v, %v), want 198.51.100.77", ip, ok)
	}

	// 3. 配置可信反代集合（IPv4 + IPv6 CIDR）
	trusted, err := NewClientIPResolver([]string{"10.0.0.0/8", "127.0.0.1", "fd00::/8"})
	if err != nil {
		t.Fatal(err)
	}

	// 3a. 非可信对端伪造转发头 → 仍取对端 IP
	reqUntrustedPeer := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqUntrustedPeer.RemoteAddr = "203.0.113.99:40000"
	reqUntrustedPeer.Header.Set("X-Forwarded-For", "192.0.2.10")
	if ip, ok := trusted.Resolve(reqUntrustedPeer); !ok || ip.String() != "203.0.113.99" {
		t.Fatalf("untrusted peer with forged XFF = (%v, %v), want 203.0.113.99", ip, ok)
	}

	// 3b. 多跳可信反代链（客户端最左侧伪造 IP，中间为真实客户端，最右两跳为可信代理）
	//     从右向左跳过可信代理，准确拿到 198.51.100.42 而绝不信伪造的 192.0.2.1！
	reqChain := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqChain.RemoteAddr = "10.1.2.3:8080"
	reqChain.Header.Add("X-Forwarded-For", "192.0.2.1, 198.51.100.42")
	reqChain.Header.Add("X-Forwarded-For", "10.9.9.9, fd00::1")
	if ip, ok := trusted.Resolve(reqChain); !ok || ip.String() != "198.51.100.42" {
		t.Fatalf("trusted proxy chain = (%v, %v), want 198.51.100.42", ip, ok)
	}

	// 3c. IPv4-mapped IPv6 对端属于可信代理，且 X-Real-IP 生效并归一化
	reqRealIP := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqRealIP.RemoteAddr = "[::ffff:127.0.0.1]:5000"
	reqRealIP.Header.Set("X-Real-IP", "::ffff:203.0.113.55")
	if ip, ok := trusted.Resolve(reqRealIP); !ok || ip.String() != "203.0.113.55" {
		t.Fatalf("X-Real-IP normalized = (%v, %v), want 203.0.113.55", ip, ok)
	}

	// 3d. 可信链出现无法解析的脏跳、空跳、双逗号、尾逗号或 IPv6 %zone → 均 fail-closed (ok=false)
	for _, badXFF := range []string{
		"192.0.2.10, garbage-ip, 10.0.0.2",
		"",
		"   ",
		"192.0.2.10,,10.0.0.2",
		"192.0.2.10,",
		"2001:db8::dead%eth0",
		"2001:db8::dead%eth0, 10.0.0.2",
	} {
		reqBadXFF := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		reqBadXFF.RemoteAddr = "10.0.0.1:443"
		reqBadXFF.Header.Set("X-Forwarded-For", badXFF)
		// 即使同时携带合法 X-Real-IP，存在 X-Forwarded-For 时绝不静默回退 X-Real-IP！
		reqBadXFF.Header.Set("X-Real-IP", "198.51.100.10")
		if _, ok := trusted.Resolve(reqBadXFF); ok {
			t.Fatalf("X-Forwarded-For %q must fail closed without falling back to X-Real-IP", badXFF)
		}
	}

	// 3e. 多个 X-Real-IP 头、含逗号的 X-Real-IP 或带 IPv6 %zone 的 X-Real-IP → fail-closed
	reqMultiRealIP := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqMultiRealIP.RemoteAddr = "10.0.0.1:443"
	reqMultiRealIP.Header.Add("X-Real-IP", "198.51.100.10")
	reqMultiRealIP.Header.Add("X-Real-IP", "203.0.113.99")
	if _, ok := trusted.Resolve(reqMultiRealIP); ok {
		t.Fatal("multiple X-Real-IP headers must fail closed")
	}
	for _, badReal := range []string{"198.51.100.10, 203.0.113.99", "fe80::1%eth0", ""} {
		reqBadReal := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		reqBadReal.RemoteAddr = "10.0.0.1:443"
		reqBadReal.Header.Set("X-Real-IP", badReal)
		if _, ok := trusted.Resolve(reqBadReal); ok {
			t.Fatalf("X-Real-IP %q must fail closed", badReal)
		}
	}

	// 3f. XFF 全链均为可信代理时返回最左侧可信跳 IP
	reqAllTrusted := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqAllTrusted.RemoteAddr = "10.0.0.1:443"
	reqAllTrusted.Header.Set("X-Forwarded-For", "10.0.0.5, fd00::1")
	if ip, ok := trusted.Resolve(reqAllTrusted); !ok || ip.String() != "10.0.0.5" {
		t.Fatalf("all-trusted XFF chain = (%v, %v), want 10.0.0.5", ip, ok)
	}

	// 3g. RemoteAddr 含链路本地 IPv6 %zone 时剥离 zone 并正确归一化（防止绕过黑名单或可信代理匹配）
	reqRemoteZone := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqRemoteZone.RemoteAddr = "[fe80::1%eth0]:54321"
	if ip, ok := noTrust.Resolve(reqRemoteZone); !ok || ip.String() != "fe80::1" || ip.Zone() != "" {
		t.Fatalf("RemoteAddr with IPv6 zone = (%v, %v), want fe80::1 without zone", ip, ok)
	}

	// 4. EvaluateIPAccess 组合矩阵：Key.Deny、仅 Global.Allow、仅 Key.Allow 及带 zone 客户端 IP 防绕过
	mustAddr := func(s string) netip.Addr {
		a, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	// Key.Deny 优先于 Global.Allow
	if ok, err := EvaluateIPAccess(mustAddr("198.51.100.10"), true, IPAccessSnapshot{
		Global: IPListRule{Allow: []string{"198.51.100.0/24"}},
		Key:    IPListRule{Deny: []string{"198.51.100.10"}},
	}); err != nil || ok {
		t.Fatalf("Key.Deny over Global.Allow = (%v, %v), want (false, nil)", ok, err)
	}
	// 仅 Global.Allow（Key.Allow 为空）
	if ok, err := EvaluateIPAccess(mustAddr("198.51.100.10"), true, IPAccessSnapshot{
		Global: IPListRule{Allow: []string{"198.51.100.0/24"}},
	}); err != nil || !ok {
		t.Fatalf("Global.Allow only match = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := EvaluateIPAccess(mustAddr("203.0.113.10"), true, IPAccessSnapshot{
		Global: IPListRule{Allow: []string{"198.51.100.0/24"}},
	}); err != nil || ok {
		t.Fatalf("Global.Allow only mismatch = (%v, %v), want (false, nil)", ok, err)
	}
	// 仅 Key.Allow（Global.Allow 为空）
	if ok, err := EvaluateIPAccess(mustAddr("198.51.100.10"), true, IPAccessSnapshot{
		Key: IPListRule{Allow: []string{"198.51.100.10"}},
	}); err != nil || !ok {
		t.Fatalf("Key.Allow only match = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := EvaluateIPAccess(mustAddr("198.51.100.11"), true, IPAccessSnapshot{
		Key: IPListRule{Allow: []string{"198.51.100.10"}},
	}); err != nil || ok {
		t.Fatalf("Key.Allow only mismatch = (%v, %v), want (false, nil)", ok, err)
	}
	// 带 %zone 的 clientIP 在非空策略下 fail-closed 拒绝（绝不绕过 Deny）
	if ok, err := EvaluateIPAccess(mustAddr("2001:db8::dead%eth0"), true, IPAccessSnapshot{
		Global: IPListRule{Deny: []string{"2001:db8::dead"}},
	}); err != nil || ok {
		t.Fatalf("IPv6 with zone must be denied, got (%v, %v)", ok, err)
	}
}

// TestP1IPAccess_EndToEndBusinessAndMediaEnforcement 在完整业务与私有媒体路由上验证 Q2 & Q4：
//   - 按稳定密钥 ID 取策略（绝不传明文密钥）；
//   - 无效凭据仍返 401；
//   - 全局与密钥级黑白名单冲突（黑名单优先、密钥白名单不能突破全局白/黑名单）；
//   - IPv4/IPv6/CIDR、直连伪造头拒绝、可信反代链放行；
//   - 策略提供方失败/规则损坏/可信代理损坏 → fail-closed 503（绝不当空策略放行）；
//   - 拒绝时上游出站 == 0、用量记账 == 0、响应不泄露名单；
//   - IP 放行后仍严格执行渠道权限与私有图片归属隔离；
//   - 同源管理员会话不受业务 IP 名单阻断。
func TestP1IPAccess_EndToEndBusinessAndMediaEnforcement(t *testing.T) {
	fx := newP5HTTPFixture(t)

	// 构造带受控动态策略提供方与可信代理的新 Server，共享 fx 的全部业务依赖。
	var (
		policyMu    sync.RWMutex
		currentSnap IPAccessSnapshot
		policyErr   error
		seenKeyIDs  []string
	)
	setPolicy := func(snap IPAccessSnapshot, err error) {
		policyMu.Lock()
		defer policyMu.Unlock()
		currentSnap = snap
		policyErr = err
	}
	provider := IPAccessPolicyFunc(func(_ context.Context, keyID string) (IPAccessSnapshot, error) {
		policyMu.Lock()
		seenKeyIDs = append(seenKeyIDs, keyID)
		snap, err := currentSnap, policyErr
		policyMu.Unlock()
		return snap, err
	})

	// 搭建独立受控 Server（复用 fx 沙箱配置、密钥、图库与 ImageService），并在图库中植入归属图片与缩略图。
	sb := fx.sandbox
	store, err := config.LoadFromMap(map[string]any{
		"auth-key": fx.adminSecret,
		"channels": map[string]any{"vivify": map[string]any{"enabled": true}},
	}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	rel := "2026/12/27/ip-acl-owned.png"
	imagesDir := filepath.Join(sb.DataDir, "images")
	thumbsDir := filepath.Join(sb.DataDir, "image_thumbnails")
	pngBytes := mustMakeTestPNG(t, 4, 4, color.RGBA{R: 30, G: 180, B: 240, A: 255})
	_ = os.MkdirAll(filepath.Join(imagesDir, "2026", "12", "27"), 0o755)
	_ = os.MkdirAll(filepath.Join(thumbsDir, "2026", "12", "27"), 0o755)
	_ = os.WriteFile(filepath.Join(imagesDir, filepath.FromSlash(rel)), pngBytes, 0o644)
	_ = os.WriteFile(filepath.Join(thumbsDir, filepath.FromSlash(rel)+".png"), pngBytes, 0o644)

	blobs, err := media.NewLocalBlobStore(imagesDir)
	if err != nil {
		t.Fatal(err)
	}
	thumbs, err := media.NewLocalBlobStore(thumbsDir)
	if err != nil {
		t.Fatal(err)
	}
	cat := media.NewMemoryCatalog()
	_ = cat.Upsert(media.MediaMetadata{
		Rel:   rel,
		Size:  int64(len(pngBytes)),
		Extra: map[string]any{"api_key_id": "key-vivify"},
	})

	reader := storage.NewJSONReader(storage.JSONOptions{DataDir: sb.DataDir})
	srvWithACL := NewServer(Options{
		Config:         store,
		Storage:        reader,
		Media:          &media.Gallery{Catalog: cat, Blobs: blobs, Thumbnails: thumbs},
		IPAccessPolicy: provider,
		TrustedProxies: []string{"10.0.0.0/8", "fd00::/8"},
		WebRoot:        sb.WebRoot,
	})
	h := srvWithACL.Handler()

	// 另测一条真实连接 ImageService 的 ACL Server，严格断言拒绝时 outboundHits==0 与 usage==0。
	fxWithACL := newP5HTTPFixtureWithIPAccess(t, provider, []string{"10.0.0.0/8", "fd00::/8"})

	// 1. 空策略：合法请求放行 200，且 provider 收到的 keyID 为稳定 ID（非明文 sk-*）。
	setPolicy(IPAccessSnapshot{}, nil)
	reqOK := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqOK.RemoteAddr = "198.51.100.10:12345"
	reqOK.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("empty policy GET /v1/models = %d body=%s", recOK.Code, recOK.Body.String())
	}
	policyMu.RLock()
	if len(seenKeyIDs) == 0 || seenKeyIDs[len(seenKeyIDs)-1] != "key-vivify" {
		t.Fatalf("provider must receive stable key ID, got %v", seenKeyIDs)
	}
	for _, id := range seenKeyIDs {
		if strings.HasPrefix(id, "sk-") {
			t.Fatalf("provider must never receive raw secret key")
		}
	}
	policyMu.RUnlock()

	// 2. 无效凭据即使来自黑名单 IP → 仍返回 401（不提前暴露名单）
	setPolicy(IPAccessSnapshot{Global: IPListRule{Deny: []string{"203.0.113.0/24"}}}, nil)
	reqBadKey := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqBadKey.RemoteAddr = "203.0.113.55:12345"
	reqBadKey.Header.Set("Authorization", "Bearer sk-invalid-secret")
	recBadKey := httptest.NewRecorder()
	h.ServeHTTP(recBadKey, reqBadKey)
	if recBadKey.Code != http.StatusUnauthorized {
		t.Fatalf("invalid key from denied IP must return 401, got %d body=%s", recBadKey.Code, recBadKey.Body.String())
	}

	// 3. 全局黑名单与密钥白名单冲突（黑名单优先，密钥白名单不能突破全局黑名单）
	//    覆盖 /v1/models、/v1/images/generations、/v1/images/edits、/images/*、/image-thumbnails/*
	setPolicy(IPAccessSnapshot{
		Global: IPListRule{Allow: []string{"198.51.100.0/24", "2001:db8::/32"}, Deny: []string{"198.51.100.99", "2001:db8::dead"}},
		Key:    IPListRule{Allow: []string{"198.51.100.99", "198.51.100.10", "2001:db8::1", "2001:db8::dead"}},
	}, nil)

	// 3a. 命中全局黑名单（IPv4 & IPv6）→ 全域 403，不泄露名单，0 出站，0 计量
	for _, deniedIP := range []string{"198.51.100.99:9999", "[2001:db8::dead]:9999"} {
		for _, path := range []string{"/v1/images/generations", "/v1/images/edits"} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"denied"}`))
			req.RemoteAddr = deniedIP
			req.Header.Set("Authorization", "Bearer "+fxWithACL.vivifyKey)
			rec := httptest.NewRecorder()
			fxWithACL.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("denied IP %s POST %s = %d body=%s, want 403", deniedIP, path, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"ip_not_allowed"`) {
				t.Fatalf("expected ip_not_allowed code, got %s", rec.Body.String())
			}
			testkit.AssertNoSecrets(t, "403 must not leak IP list", rec.Body.String(), "198.51.100.99", "2001:db8::dead", "198.51.100.0/24")
		}
		for _, mediaPath := range []string{"/images/" + rel, "/image-thumbnails/" + rel} {
			req := httptest.NewRequest(http.MethodGet, mediaPath, nil)
			req.RemoteAddr = deniedIP
			req.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("denied IP %s GET %s = %d body=%s, want 403", deniedIP, mediaPath, rec.Code, rec.Body.String())
			}
			testkit.AssertNoSecrets(t, "media 403 must not leak IP list", rec.Body.String(), "198.51.100.99", "2001:db8::dead")
		}
	}
	// HEAD 被 403 拒绝时响应体为空
	headDenied := httptest.NewRequest(http.MethodHead, "/v1/models", nil)
	headDenied.RemoteAddr = "198.51.100.99:9999"
	headDenied.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	headDeniedRec := httptest.NewRecorder()
	h.ServeHTTP(headDeniedRec, headDenied)
	if headDeniedRec.Code != http.StatusForbidden || headDeniedRec.Body.Len() != 0 {
		t.Fatalf("HEAD /v1/models denied = %d bodyLen=%d", headDeniedRec.Code, headDeniedRec.Body.Len())
	}

	// 3b. 直连伪造 X-Forwarded-For 冒充白名单 IP（对端 203.0.113.8 不在可信代理中）→ 403
	reqSpoof := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"spoof"}`))
	reqSpoof.RemoteAddr = "203.0.113.8:50000"
	reqSpoof.Header.Set("X-Forwarded-For", "198.51.100.10")
	reqSpoof.Header.Set("Authorization", "Bearer "+fxWithACL.vivifyKey)
	recSpoof := httptest.NewRecorder()
	fxWithACL.handler.ServeHTTP(recSpoof, reqSpoof)
	if recSpoof.Code != http.StatusForbidden {
		t.Fatalf("forged XFF from direct peer must be 403, got %d", recSpoof.Code)
	}

	// 3c. 两层白名单交集：命中全局白名单（198.51.100.20）但未命中密钥白名单 → 403
	reqNotInKeyAllow := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"intersection"}`))
	reqNotInKeyAllow.RemoteAddr = "198.51.100.20:50000"
	reqNotInKeyAllow.Header.Set("Authorization", "Bearer "+fxWithACL.vivifyKey)
	recNotInKeyAllow := httptest.NewRecorder()
	fxWithACL.handler.ServeHTTP(recNotInKeyAllow, reqNotInKeyAllow)
	if recNotInKeyAllow.Code != http.StatusForbidden {
		t.Fatalf("IP outside key allowlist must be 403, got %d", recNotInKeyAllow.Code)
	}

	// 3d. Key.Deny 优先于 Global.Allow；带 IPv6 %zone 的伪造转发头 fail-closed 返回 403（绝不绕过黑名单）
	setPolicy(IPAccessSnapshot{
		Global: IPListRule{Allow: []string{"198.51.100.0/24", "2001:db8::/32"}, Deny: []string{"2001:db8::dead"}},
		Key:    IPListRule{Deny: []string{"198.51.100.10"}},
	}, nil)
	reqKeyDeny := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"key deny"}`))
	reqKeyDeny.RemoteAddr = "198.51.100.10:50000"
	reqKeyDeny.Header.Set("Authorization", "Bearer "+fxWithACL.vivifyKey)
	recKeyDeny := httptest.NewRecorder()
	fxWithACL.handler.ServeHTTP(recKeyDeny, reqKeyDeny)
	if recKeyDeny.Code != http.StatusForbidden || !strings.Contains(recKeyDeny.Body.String(), `"ip_not_allowed"`) {
		t.Fatalf("Key.Deny over Global.Allow = %d body=%s, want 403", recKeyDeny.Code, recKeyDeny.Body.String())
	}

	reqZoneBypass := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"zone bypass"}`))
	reqZoneBypass.RemoteAddr = "10.0.0.5:443"
	reqZoneBypass.Header.Set("X-Forwarded-For", "2001:db8::dead%eth0")
	reqZoneBypass.Header.Set("Authorization", "Bearer "+fxWithACL.vivifyKey)
	recZoneBypass := httptest.NewRecorder()
	fxWithACL.handler.ServeHTTP(recZoneBypass, reqZoneBypass)
	if recZoneBypass.Code != http.StatusForbidden {
		t.Fatalf("IPv6 %%zone in XFF must fail closed with 403, got %d body=%s", recZoneBypass.Code, recZoneBypass.Body.String())
	}

	// 4. 策略提供方读取失败或返回损坏规则 → 均 fail-closed 返回 503 access_policy_unavailable（绝不放行，HEAD 无正文）
	setPolicy(IPAccessSnapshot{}, errors.New("db connection refused with secret dsn"))
	reqProvErr := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"err"}`))
	reqProvErr.RemoteAddr = "198.51.100.10:50000"
	reqProvErr.Header.Set("Authorization", "Bearer "+fxWithACL.vivifyKey)
	recProvErr := httptest.NewRecorder()
	fxWithACL.handler.ServeHTTP(recProvErr, reqProvErr)
	if recProvErr.Code != http.StatusServiceUnavailable || !strings.Contains(recProvErr.Body.String(), "access_policy_unavailable") {
		t.Fatalf("provider error = %d body=%s, want 503 access_policy_unavailable", recProvErr.Code, recProvErr.Body.String())
	}
	testkit.AssertNoSecrets(t, "503 must not leak internal error", recProvErr.Body.String(), "secret dsn", "db connection refused")

	reqHeadProvErr := httptest.NewRequest(http.MethodHead, "/v1/models", nil)
	reqHeadProvErr.RemoteAddr = "198.51.100.10:50000"
	reqHeadProvErr.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	recHeadProvErr := httptest.NewRecorder()
	h.ServeHTTP(recHeadProvErr, reqHeadProvErr)
	if recHeadProvErr.Code != http.StatusServiceUnavailable || recHeadProvErr.Body.Len() != 0 || !strings.Contains(recHeadProvErr.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("HEAD /v1/models provider error = %d bodyLen=%d ct=%q", recHeadProvErr.Code, recHeadProvErr.Body.Len(), recHeadProvErr.Header().Get("Content-Type"))
	}

	setPolicy(IPAccessSnapshot{Key: IPListRule{Allow: []string{"corrupt-cidr/99"}}}, nil)
	reqCorruptRule := httptest.NewRequest(http.MethodGet, "/images/"+rel, nil)
	reqCorruptRule.RemoteAddr = "198.51.100.10:50000"
	reqCorruptRule.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	recCorruptRule := httptest.NewRecorder()
	h.ServeHTTP(recCorruptRule, reqCorruptRule)
	if recCorruptRule.Code != http.StatusServiceUnavailable || !strings.Contains(recCorruptRule.Body.String(), "access_policy_unavailable") {
		t.Fatalf("corrupt policy rule = %d body=%s, want 503", recCorruptRule.Code, recCorruptRule.Body.String())
	}

	// 损坏 TrustedProxies 同样 fail-closed 503
	badTrustedSrv := NewServer(Options{
		Config:         store,
		Storage:        reader,
		TrustedProxies: []string{"invalid-trusted-proxy"},
	})
	reqBadTP := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqBadTP.Header.Set("Authorization", "Bearer "+fx.vivifyKey)
	recBadTP := httptest.NewRecorder()
	badTrustedSrv.Handler().ServeHTTP(recBadTP, reqBadTP)
	if recBadTP.Code != http.StatusServiceUnavailable {
		t.Fatalf("corrupt trusted proxies = %d body=%s, want 503", recBadTP.Code, recBadTP.Body.String())
	}

	// 断言截止目前全部拒绝请求造成 0 次业务出站与 0 条用量记账！
	if fxWithACL.outboundHits.Load() != 0 {
		t.Fatalf("rejected IP access requests must have 0 outbound hits, got %d", fxWithACL.outboundHits.Load())
	}
	uRecZero := httptest.NewRecorder()
	fxWithACL.handler.ServeHTTP(uRecZero, newAdminAuthedRequest(t, fxWithACL.handler, fxWithACL.adminSecret, http.MethodGet, "/api/channel-usage", nil))
	var uZero struct {
		Total int `json:"total"`
	}
	_ = json.Unmarshal(uRecZero.Body.Bytes(), &uZero)
	if uZero.Total != 0 {
		t.Fatalf("rejected IP access requests must have 0 usage rows, got %d", uZero.Total)
	}

	// 5. 经可信反代链传入两层白名单都命中的 IPv6（2001:db8::1）→ 正常放行 200！
	setPolicy(IPAccessSnapshot{
		Global: IPListRule{Allow: []string{"198.51.100.0/24", "2001:db8::/32"}, Deny: []string{"198.51.100.99"}},
		Key:    IPListRule{Allow: []string{"198.51.100.10", "2001:db8::1"}},
	}, nil)
	reqAllowed := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"vivify-gpt-image-2","prompt":"allowed via trusted proxy"}`))
	reqAllowed.RemoteAddr = "[fd00::10]:443"
	reqAllowed.Header.Set("X-Forwarded-For", "192.0.2.5, 2001:db8::1, 10.0.0.5")
	reqAllowed.Header.Set("Authorization", "Bearer "+fxWithACL.vivifyKey)
	recAllowed := httptest.NewRecorder()
	fxWithACL.handler.ServeHTTP(recAllowed, reqAllowed)
	if recAllowed.Code != http.StatusOK {
		t.Fatalf("allowed IPv6 via trusted proxy = %d body=%s, want 200", recAllowed.Code, recAllowed.Body.String())
	}
	if fxWithACL.outboundHits.Load() != 1 {
		t.Fatalf("allowed request outboundHits = %d, want 1", fxWithACL.outboundHits.Load())
	}

	// 6. IP 放行绝不替代渠道授权、ChatGPT 线路权限（allowed_routes）与私有图片归属隔离！
	reqCrossChannel := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"channel forbidden"}`))
	reqCrossChannel.RemoteAddr = "198.51.100.10:50000"
	reqCrossChannel.Header.Set("Authorization", "Bearer "+fxWithACL.vivifyKey)
	recCrossChannel := httptest.NewRecorder()
	fxWithACL.handler.ServeHTTP(recCrossChannel, reqCrossChannel)
	if recCrossChannel.Code != http.StatusForbidden || !strings.Contains(recCrossChannel.Body.String(), "permission_denied") {
		t.Fatalf("allowed IP must still enforce channel permission: %d %s", recCrossChannel.Code, recCrossChannel.Body.String())
	}
	// 创建仅限 codex 线路与仅限 web 线路的两把 ChatGPT 密钥，在 IP 白名单放行前提下验证仍严格执行 allowed_routes 隔离。
	createRouteKey := func(name, route string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		fxWithACL.handler.ServeHTTP(rec, newAdminAuthedRequest(t, fxWithACL.handler, fxWithACL.adminSecret, http.MethodPost, "/api/keys",
			strings.NewReader(`{"name":"`+name+`","allowed_channels":["chatgpt"],"allowed_routes":["`+route+`"]}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("create %s key = %d %s", route, rec.Code, rec.Body.String())
		}
		var out struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Key == "" {
			t.Fatalf("parse created key: %s", rec.Body.String())
		}
		return out.Key
	}
	codexOnlyKey := createRouteKey("CodexOnlyACL", "codex")
	webOnlyKey := createRouteKey("WebOnlyACL", "web")

	var observedLines []string
	var observedAccountIDs []string
	defaultPNG := mustMakeTestPNG(t, 4, 4, color.RGBA{R: 60, G: 120, B: 200, A: 255})
	fxWithACL.execHook = func(_ context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
		observedLines = append(observedLines, req.Model.LineID)
		observedAccountIDs = append(observedAccountIDs, req.AccountID)
		return media.ProviderOutput{
			Images:        []media.ProviderImageOutput{{Bytes: defaultPNG, ContentType: "image/png"}},
			UpstreamID:    "up-route-" + req.Model.LineID,
			OutboundCount: 1,
		}, nil
	}
	for _, routeTC := range []struct {
		key      string
		wantLine string
	}{
		{codexOnlyKey, "codex"},
		{webOnlyKey, "web"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2.6","prompt":"route acl check"}`))
		req.RemoteAddr = "198.51.100.10:50000"
		req.Header.Set("Authorization", "Bearer "+routeTC.key)
		rec := httptest.NewRecorder()
		fxWithACL.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("allowed IP route=%s generate = %d body=%s", routeTC.wantLine, rec.Code, rec.Body.String())
		}
	}
	fxWithACL.execHook = nil
	if len(observedLines) != 2 || observedLines[0] != "codex" || observedLines[1] != "web" {
		t.Fatalf("allowed_routes coexistence violated under IP ACL: observedLines=%v, want [codex web]", observedLines)
	}
	if observedAccountIDs[0] != "acc-codex-1" {
		t.Fatalf("codex-only key must select codex account, got %q", observedAccountIDs[0])
	}
	// 验证 GET /v1/models 在 IP 放行后仍严格遵守 allowed_routes：仅含 web 账号时，codex-only 密钥的 /v1/models 不返回 gpt-image-2.6。
	webOnlyStore, err := config.LoadFromMap(map[string]any{"auth-key": fx.adminSecret}, testkit.CleanEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	webOnlySB := testkit.NewSandbox(t)
	webOnlyWriter := storage.NewJSONWriter(storage.JSONOptions{
		AccountsPath: filepath.Join(webOnlySB.DataDir, "accounts.json"),
		AuthKeysPath: filepath.Join(webOnlySB.DataDir, "auth_keys.json"),
	})
	_ = webOnlyWriter.SaveAccounts(context.Background(), []map[string]any{
		{"id": "acc-only-web", "source_type": "web", "status": "正常", "enabled": true, "quota": 5, "access_token": "tok-web-only"},
	})
	codexRestrictedRec := testkit.SyntheticAPIKeyRecord("key-codex-only", "Codex Restricted", "sk-codex-restricted-1234", []string{"chatgpt"}, true)
	codexRestrictedRec["allowed_routes"] = []string{"codex"}
	_ = webOnlyWriter.SaveAuthKeys(context.Background(), []map[string]any{codexRestrictedRec})
	webOnlySrv := NewServer(Options{
		Config:         webOnlyStore,
		Storage:        storage.NewJSONReader(storage.JSONOptions{DataDir: webOnlySB.DataDir}),
		IPAccessPolicy: provider,
	})
	reqCodexModels := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqCodexModels.RemoteAddr = "198.51.100.10:50000"
	reqCodexModels.Header.Set("Authorization", "Bearer sk-codex-restricted-1234")
	recCodexModels := httptest.NewRecorder()
	webOnlySrv.Handler().ServeHTTP(recCodexModels, reqCodexModels)
	if recCodexModels.Code != http.StatusOK || strings.Contains(recCodexModels.Body.String(), "gpt-image-2.6") {
		t.Fatalf("allowed IP must still enforce allowed_routes=[codex] filter on /v1/models: code=%d body=%s", recCodexModels.Code, recCodexModels.Body.String())
	}
	// 非属主 chatgptKey 即使 IP 放行读取 vivifyKey 的图片仍返回 404
	reqCrossMedia := httptest.NewRequest(http.MethodGet, "/images/"+rel, nil)
	reqCrossMedia.RemoteAddr = "198.51.100.10:50000"
	reqCrossMedia.Header.Set("Authorization", "Bearer "+fx.chatgptKey)
	recCrossMedia := httptest.NewRecorder()
	h.ServeHTTP(recCrossMedia, reqCrossMedia)
	if recCrossMedia.Code != http.StatusNotFound {
		t.Fatalf("allowed IP must still enforce media ownership: %d", recCrossMedia.Code)
	}

	// 7. 同源管理员会话从任意 IP 访问管理端与受保护图片不受业务 IP 黑名单阻断
	adminReq := newAdminAuthedRequest(t, h, fx.adminSecret, http.MethodGet, "/images/"+rel, nil)
	adminReq.RemoteAddr = "198.51.100.99:50000"
	adminRec := httptest.NewRecorder()
	h.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("same-origin admin GET image must not be blocked by business IP ACL, got %d", adminRec.Code)
	}
}

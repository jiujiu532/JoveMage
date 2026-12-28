package vivify_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/channels/vivify"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/transport"
)

// 1x1 合法 PNG 字节，用于离线模拟图片下载响应。
var tinyValidPNG = func() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 120, G: 180, B: 240, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}()

// TestVivifyRefreshPersistsNewSessionAcrossRestartAndOutboundUsesNewOnly 验证：
// 2 个带旧 session_token（其一兼带含旧 session 的 cookie）的 Vivify 账号执行续期后，
// 磁盘已同步持久化更新 session_token 与 cookie；重新加载仓库（模拟重启）后执行后续探活与生图，
// 全部出站均使用新会话，旧会话使用严格为 0 次，且保留 cf_clearance 等非会话 cookie。
func TestVivifyRefreshPersistsNewSessionAcrossRestartAndOutboundUsesNewOnly(t *testing.T) {
	t.Parallel()

	const (
		oldSess1 = "viv_old_session_aaa_111"
		newSess1 = "viv_new_session_aaa_222"
		oldSess2 = "viv_old_session_bbb_111"
		newSess2 = "viv_new_session_bbb_222"
	)

	var (
		mu             sync.Mutex
		probeOldHits   int
		probeNewHits   int
		genOldHits     int
		genNewHits     int
		sawClearanceOK bool
	)

	upstream := testkit.NewMockUpstream(t)
	// 1. 续期接口：账号 1 通过 Set-Cookie 轮换新会话；账号 2 通过 JSON session.token 返回新会话。
	upstream.Handle(http.MethodGet, "/api/auth/get-session", func(w http.ResponseWriter, r *http.Request) {
		cookie := r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(cookie, oldSess1):
			w.Header().Set("Set-Cookie", vivify.SessionCookieName+"="+newSess1+"; Path=/; HttpOnly; Secure")
			_, _ = w.Write([]byte(`{"user":{"id":"u-viv-1","email":"v1@example.invalid"},"session":{"token":"` + newSess1 + `","expiresAt":"2027-01-01T00:00:00Z"}}`))
		case strings.Contains(cookie, oldSess2):
			_, _ = w.Write([]byte(`{"user":{"id":"u-viv-2","email":"v2@example.invalid"},"session":{"token":"` + newSess2 + `","expiresAt":"2027-01-01T00:00:00Z"}}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`null`))
		}
	})

	// 2. 探活接口：严格统计新旧会话命中次数，且校验 cf_clearance 未丢失。
	upstream.Handle(http.MethodPost, "/api/user/get-user-credits", func(w http.ResponseWriter, r *http.Request) {
		cookie := r.Header.Get("Cookie")
		mu.Lock()
		if strings.Contains(cookie, oldSess1) || strings.Contains(cookie, oldSess2) {
			probeOldHits++
		}
		if strings.Contains(cookie, newSess1) || strings.Contains(cookie, newSess2) {
			probeNewHits++
		}
		if strings.Contains(cookie, newSess2) && strings.Contains(cookie, "cf_clearance=keep_me_999") {
			sawClearanceOK = true
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"remainingCredits":42}}`))
	})

	// 3. 文生图接口与图片下载：同样严格统计新旧会话命中次数。
	upstream.Handle(http.MethodPost, "/api/ai/generate", func(w http.ResponseWriter, r *http.Request) {
		cookie := r.Header.Get("Cookie")
		mu.Lock()
		if strings.Contains(cookie, oldSess1) || strings.Contains(cookie, oldSess2) {
			genOldHits++
		}
		if strings.Contains(cookie, newSess1) || strings.Contains(cookie, newSess2) {
			genNewHits++
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"id":"task-viv-1","status":"success","images":["` + upstream.BaseURL() + `/cdn/out.png"]}}`))
	})
	upstream.Handle(http.MethodGet, "/cdn/out.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(tinyValidPNG)
	})

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"auth-key":"test-auth"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := config.Load(config.LoadOptions{
		Path:    cfgPath,
		Version: "test",
		Env:     func(string) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatal(err)
	}

	writer := storage.NewJSONWriter(storage.JSONOptions{DataDir: dir})
	accountsPath, _, _ := writer.Paths()
	initialAccounts := []map[string]any{
		{
			"source_type":   "vivify",
			"session_token": oldSess1,
			"status":        accounts.StatusNormal,
			"quota":         20,
		},
		{
			"source_type":   "vivify",
			"session_token": oldSess2,
			"cookie":        vivify.SessionCookieName + "=" + oldSess2 + "; cf_clearance=keep_me_999",
			"status":        accounts.StatusNormal,
			"quota":         20,
		},
	}
	if err := writer.SaveAccounts(context.Background(), initialAccounts); err != nil {
		t.Fatal(err)
	}

	tr := transport.NewGoTransport()
	t.Cleanup(func() { _ = tr.Close() })
	plugin := vivify.NewPlugin(vivify.Config{
		BaseURL:   upstream.BaseURL(),
		Transport: tr,
	})

	// 初始运行期装配并执行 2 个账号的续期。
	reader1 := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	pool1 := accounts.NewPoolFromRaw(reader1.LoadAccounts(), accounts.PoolConfig{Concurrency: 2})
	domain1 := accounts.NewAccountsDomain(store, writer, accountsPath, proxy.LoadGroupRegistry(store.Raw()), pool1)
	repo1 := accounts.NewAccountsRepository(domain1)

	tokenRefresher := accounts.NewTokenRefresher(pool1, repo1, func(snap accounts.AccountSnapshot) (channels.CredentialRefresher, bool) {
		if snap.ChannelID == vivify.ChannelID {
			return plugin.Refresher(), true
		}
		return nil, false
	})

	refreshResults, err := tokenRefresher.RefreshBatch(context.Background(), nil)
	if err != nil {
		t.Fatalf("RefreshBatch failed: %v", err)
	}
	if len(refreshResults) != 2 {
		t.Fatalf("expected 2 refresh results, got %+v", refreshResults)
	}
	for _, res := range refreshResults {
		if res.Outcome != accounts.RefreshOutcomeUpdated {
			t.Fatalf("expected updated outcome, got %+v", res)
		}
	}

	// 验证磁盘 accounts.json 已完整替换为新会话，不包含任何旧会话。
	diskBytes, err := os.ReadFile(accountsPath)
	if err != nil {
		t.Fatal(err)
	}
	diskText := string(diskBytes)
	if strings.Contains(diskText, oldSess1) || strings.Contains(diskText, oldSess2) {
		t.Fatalf("old session token still remained on disk after refresh: %s", diskText)
	}
	if !strings.Contains(diskText, newSess1) || !strings.Contains(diskText, newSess2) {
		t.Fatalf("new session tokens not persisted on disk: %s", diskText)
	}
	var diskItems []map[string]any
	if err := json.Unmarshal(diskBytes, &diskItems); err != nil {
		t.Fatal(err)
	}
	if len(diskItems) != 2 {
		t.Fatalf("disk items len = %d, want 2", len(diskItems))
	}

	// 模拟进程重启：重新创建 JSONReader 与全新 Pool，从磁盘加载账号。
	now := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	reader2 := storage.NewJSONReader(storage.JSONOptions{DataDir: dir})
	restartedPool := accounts.NewPoolFromRaw(reader2.LoadAccounts(), accounts.PoolConfig{
		Concurrency: 2,
		Now:         func() time.Time { return now },
	})
	restartedSnaps := restartedPool.AllSnapshots()
	if len(restartedSnaps) != 2 {
		t.Fatalf("restarted snaps = %d, want 2", len(restartedSnaps))
	}

	// 1) 重启后对 2 个账号执行探活：必须全部使用新会话，旧会话 0 次。
	probeRefresher := &accounts.ProbeRefresher{
		Pool: restartedPool,
		ProbeFor: func(snap accounts.AccountSnapshot) (channels.QuotaProbe, bool) {
			if snap.ChannelID == vivify.ChannelID {
				return plugin.QuotaProbe(), true
			}
			return nil, false
		},
		Now: func() time.Time { return now },
	}
	probeRes, err := probeRefresher.Refresh(context.Background(), accounts.ProbeOptions{SourceType: "vivify"})
	if err != nil {
		t.Fatalf("restarted probe failed: %v", err)
	}
	if probeRes.Probed.OK != 2 || probeRes.Refreshed != 2 {
		t.Fatalf("expected 2 OK probes after restart, got %+v", probeRes)
	}

	// 2) 重启后对 2 个账号各执行一次文生图出站：必须全部使用新会话，旧会话 0 次。
	for _, snap := range restartedSnaps {
		res, genErr := plugin.Generate(context.Background(), channels.ImageRequest{
			AccessToken: snap.AccessToken,
			Account:     snap.ProviderView(),
			Model:       "vivify-nano-banana-2",
			Prompt:      "a peaceful sunrise over mountains",
			N:           1,
		})
		if genErr != nil {
			t.Fatalf("generate after restart failed for %s: %v", snap.Identity(), genErr)
		}
		if len(res.Images) != 1 {
			t.Fatalf("expected 1 image, got %d", len(res.Images))
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if probeOldHits != 0 || probeNewHits != 2 {
		t.Fatalf("probe session hits: old=%d new=%d, want old=0 new=2", probeOldHits, probeNewHits)
	}
	if genOldHits != 0 || genNewHits != 2 {
		t.Fatalf("generate session hits: old=%d new=%d, want old=0 new=2", genOldHits, genNewHits)
	}
	if !sawClearanceOK {
		t.Fatal("expected non-session cookie cf_clearance=keep_me_999 to be preserved alongside new session token")
	}
}

func TestReplaceSessionInCookiePreservesOtherCookies(t *testing.T) {
	t.Parallel()
	got := vivify.ReplaceSessionInCookie(
		"__Secure-better-auth.session_token=old_tok; cf_clearance=keep_cf; theme=dark",
		"new_tok_999",
	)
	if strings.Contains(got, "old_tok") {
		t.Fatalf("old session token must be replaced: %s", got)
	}
	if !strings.Contains(got, vivify.SessionCookieName+"=new_tok_999") {
		t.Fatalf("new session token missing: %s", got)
	}
	if !strings.Contains(got, "cf_clearance=keep_cf") || !strings.Contains(got, "theme=dark") {
		t.Fatalf("other cookies must be preserved: %s", got)
	}
}

// TestVivifyExtractSessionTokenFromMultiSetCookieViaGoTransport 验证 Major-5 端到端：
// 上游通过 GoTransport.Do 返回 2 条 Set-Cookie（首条 __cf_bm，次条 __Secure-better-auth.session_token=new-sess）时，
// 返回头与 vivify.ExtractSessionTokenFromSetCookie 必须完整提取出 new-sess。
func TestVivifyExtractSessionTokenFromMultiSetCookieViaGoTransport(t *testing.T) {
	t.Parallel()

	upstream := testkit.NewMockUpstream(t)
	upstream.Handle(http.MethodGet, "/api/auth/get-session", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "__cf_bm=cf_cookie_first; path=/; expires=Wed, 23 Dec 2026 07:00:00 GMT; HttpOnly; Secure")
		w.Header().Add("Set-Cookie", "__Secure-better-auth.session_token=new-sess; Path=/; HttpOnly; Secure; SameSite=Lax")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user":{"id":"u-multi"},"session":{"expiresAt":"2027-01-01T00:00:00Z"}}`))
	})

	tr := transport.NewGoTransport()
	t.Cleanup(func() { _ = tr.Close() })

	resp, err := tr.Do(context.Background(), transport.Request{
		Method: http.MethodGet,
		URL:    upstream.BaseURL() + "/api/auth/get-session",
	})
	if err != nil {
		t.Fatalf("GoTransport.Do failed: %v", err)
	}
	extracted := vivify.ExtractSessionTokenFromSetCookie(resp.Headers)
	if extracted != "new-sess" {
		t.Fatalf("ExtractSessionTokenFromSetCookie = %q, want %q (headers=%#v)", extracted, "new-sess", resp.Headers)
	}
}

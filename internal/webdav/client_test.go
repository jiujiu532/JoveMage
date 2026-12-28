package webdav_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/webdav"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func assertNoSecretLeak(t *testing.T, text string, node webdav.NodeConfig, extra ...string) {
	t.Helper()
	var forbidden []string
	if node.Password != "" {
		forbidden = append(forbidden, node.Password)
	}
	if node.Username != "" {
		forbidden = append(forbidden, node.Username)
	}
	if node.Username != "" || node.Password != "" {
		forbidden = append(forbidden,
			base64.StdEncoding.EncodeToString([]byte(node.Username+":"+node.Password)),
			base64.RawStdEncoding.EncodeToString([]byte(node.Username+":"+node.Password)),
		)
	}
	if node.URL != "" {
		forbidden = append(forbidden, node.URL)
		if u, err := url.Parse(node.URL); err == nil && u != nil {
			if u.Host != "" {
				forbidden = append(forbidden, u.Host)
			}
			if u.Hostname() != "" {
				forbidden = append(forbidden, u.Hostname())
			}
			if p := strings.TrimRight(u.Path, "/"); p != "" && p != "/" {
				forbidden = append(forbidden, p)
			}
		}
	}
	forbidden = append(forbidden, extra...)
	for _, secret := range forbidden {
		if secret == "" {
			continue
		}
		if strings.Contains(text, secret) {
			t.Fatalf("sanitized text leaked sensitive value %q: %q", secret, text)
		}
	}
}

func TestPathSafety_NormalizeObjectPathAndBuildObjectURL(t *testing.T) {
	validCases := []struct {
		root string
		rel  string
		want string
	}{
		{"", "2026/12/27/img.png", "/2026/12/27/img.png"},
		{"/", "2026/12/27/img.png", "/2026/12/27/img.png"},
		{"/jovemage/images", "2026/12/27/img.png", "/jovemage/images/2026/12/27/img.png"},
		{"jovemage/images/", "/2026/12/27/img.png", "/jovemage/images/2026/12/27/img.png"},
		{"/图库/主目录", "2026/12/27/中文 文件.png", "/图库/主目录/2026/12/27/中文 文件.png"},
	}
	for _, tc := range validCases {
		got, err := webdav.NormalizeObjectPath(tc.root, tc.rel)
		if err != nil {
			t.Fatalf("NormalizeObjectPath(%q, %q) unexpected err: %v", tc.root, tc.rel, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeObjectPath(%q, %q) = %q, want %q", tc.root, tc.rel, got, tc.want)
		}
	}

	invalidRels := []string{
		"",
		"   ",
		"/",
		"//etc/passwd",
		"2026/12/",
		"..",
		".",
		"../secret.png",
		"/../secret.png",
		"2026/../secret.png",
		"2026/./a.png",
		"2026//a.png",
		`2026\12\a.png`,
		"2026/a.png?token=1",
		"2026/a.png#frag",
		"2026/%2f/a.png",
		"2026/%2F/a.png",
		"2026/%5c/a.png",
		"2026/%5C/a.png",
		"2026/%00/a.png",
		"2026/%2e%2e/a.png",
		"2026/.%2e/a.png",
		"2026/%252f/a.png",
		"2026/%252e%252e/a.png",
		"2026/a\x00.png",
		"2026/a\nb.png",
		"2026/a\rb.png",
		"2026/a\tb.png",
		"2026/a\x7fb.png",
	}
	for _, rel := range invalidRels {
		if got, err := webdav.NormalizeObjectPath("/jovemage", rel); !errors.Is(err, webdav.ErrInvalidObjectPath) {
			t.Fatalf("NormalizeObjectPath(/jovemage, %q) = (%q, %v), want ErrInvalidObjectPath", rel, got, err)
		}
	}

	invalidRoots := []string{
		"/../escape",
		`/bad\root`,
		"/bad?q=1",
		"/bad#h",
		"/bad/%2f/x",
		"/bad/%5c/x",
		"/bad\nroot",
		"/a//b",
	}
	for _, root := range invalidRoots {
		if got, err := webdav.NormalizeObjectPath(root, "a.png"); !errors.Is(err, webdav.ErrInvalidObjectPath) {
			t.Fatalf("NormalizeObjectPath(%q, a.png) = (%q, %v), want ErrInvalidObjectPath", root, got, err)
		}
	}

	// BuildObjectURL 正常拼接（带节点基础路径与 URL 编码）。
	node := webdav.NodeConfig{
		ID:       "n1",
		URL:      "https://dav.example.com:8443/remote.php/dav/files/alice/",
		RootPath: "/jovemage/images/",
		Enabled:  true,
	}
	built, err := webdav.BuildObjectURL(node, "2026/12/27/a b.png")
	if err != nil {
		t.Fatalf("BuildObjectURL unexpected err: %v", err)
	}
	wantURL := "https://dav.example.com:8443/remote.php/dav/files/alice/jovemage/images/2026/12/27/a%20b.png"
	if built != wantURL {
		t.Fatalf("BuildObjectURL = %q, want %q", built, wantURL)
	}

	// BuildObjectURL 拒绝非法节点 URL。
	badNodes := []webdav.NodeConfig{
		{URL: "", Enabled: true},
		{URL: "ftp://dav.example.com/dav", Enabled: true},
		{URL: "https://user:pass@dav.example.com/dav", Enabled: true},
		{URL: "https://dav.example.com/dav?x=1", Enabled: true},
		{URL: "https://dav.example.com/dav#frag", Enabled: true},
		{URL: "https:///nohost", Enabled: true},
		{URL: "https://dav.example.com/dav/../escape", Enabled: true},
	}
	for _, bn := range badNodes {
		if got, err := webdav.BuildObjectURL(bn, "2026/a.png"); !errors.Is(err, webdav.ErrInvalidNodeConfig) {
			t.Fatalf("BuildObjectURL(%+v) = (%q, %v), want ErrInvalidNodeConfig", bn, got, err)
		}
	}
}

func TestDisabledNode_ZeroOutboundRequestsAcrossAllMethods(t *testing.T) {
	srv := testkit.NewMockWebDAV(t)
	srv.SeedObject("/jovemage/2026/a.png", []byte("img"), "image/png")

	node := webdav.NodeConfig{
		ID:       "disabled-node",
		Name:     "Disabled",
		URL:      srv.URL(),
		RootPath: "/jovemage",
		Username: "u",
		Password: "p",
		Enabled:  false,
	}
	client := webdav.NewClient(webdav.ClientOptions{})
	ctx := context.Background()

	if res, err := client.TestConnection(ctx, node); !errors.Is(err, webdav.ErrNodeDisabled) || res.OK {
		t.Fatalf("TestConnection expected ErrNodeDisabled, got res=%+v err=%v", res, err)
	}
	if err := client.EnsureDir(ctx, node, "2026/12"); !errors.Is(err, webdav.ErrNodeDisabled) {
		t.Fatalf("EnsureDir expected ErrNodeDisabled, got %v", err)
	}
	if err := client.Put(ctx, node, "2026/a.png", []byte("x"), "image/png"); !errors.Is(err, webdav.ErrNodeDisabled) {
		t.Fatalf("Put expected ErrNodeDisabled, got %v", err)
	}
	if _, _, err := client.Head(ctx, node, "2026/a.png"); !errors.Is(err, webdav.ErrNodeDisabled) {
		t.Fatalf("Head expected ErrNodeDisabled, got %v", err)
	}
	if _, _, err := client.Get(ctx, node, "2026/a.png", 1024); !errors.Is(err, webdav.ErrNodeDisabled) {
		t.Fatalf("Get expected ErrNodeDisabled, got %v", err)
	}
	if _, err := client.VerifyIntegrity(ctx, node, "2026/a.png", 3, sha256Hex([]byte("img"))); !errors.Is(err, webdav.ErrNodeDisabled) {
		t.Fatalf("VerifyIntegrity expected ErrNodeDisabled, got %v", err)
	}
	if deleted, err := client.Delete(ctx, node, "2026/a.png"); !errors.Is(err, webdav.ErrNodeDisabled) || deleted {
		t.Fatalf("Delete expected ErrNodeDisabled, got deleted=%v err=%v", deleted, err)
	}
	if srv.RequestCount() != 0 {
		t.Fatalf("disabled node MUST make 0 outbound requests, got %d", srv.RequestCount())
	}
}

func TestTestConnection_ReadOnlyAndAuthAndFallback(t *testing.T) {
	srv := testkit.NewMockWebDAV(t)
	srv.SetAuth("alice-dav", "SuperSecret#9988")

	node := webdav.NodeConfig{
		ID:       "node-1",
		URL:      srv.URL(),
		RootPath: "/jovemage/private",
		Username: "alice-dav",
		Password: "SuperSecret#9988",
		Enabled:  true,
	}
	client := webdav.NewClient(webdav.ClientOptions{})
	ctx := context.Background()

	// 1. 连通成功但 rootPath 尚未创建：严格只读，绝不发 MKCOL/PUT/DELETE。
	res, err := client.TestConnection(ctx, node)
	if err != nil || !res.OK || res.RootExists || res.StatusCode != http.StatusOK {
		t.Fatalf("TestConnection(missing root) unexpected: res=%+v err=%v", res, err)
	}
	if srv.MkcolCount() != 0 || srv.PutCount() != 0 || srv.DeleteCount() != 0 {
		t.Fatalf("TestConnection must be strictly read-only, got mkcol=%d put=%d del=%d",
			srv.MkcolCount(), srv.PutCount(), srv.DeleteCount())
	}

	// 2. rootPath 存在后，RootExists=true。
	srv.SeedDir("/jovemage/private")
	res, err = client.TestConnection(ctx, node)
	if err != nil || !res.OK || !res.RootExists {
		t.Fatalf("TestConnection(existing root) unexpected: res=%+v err=%v", res, err)
	}

	// 3. OPTIONS 返回 405 时自动回退只读 PROPFIND。
	srv.SetFailOptionsStatus(http.StatusMethodNotAllowed)
	res, err = client.TestConnection(ctx, node)
	if err != nil || !res.OK || !res.RootExists {
		t.Fatalf("TestConnection(OPTIONS 405 fallback) unexpected: res=%+v err=%v", res, err)
	}
	srv.SetFailOptionsStatus(0)

	// 4. 鉴权失败返回 ErrUnauthorized 且脱敏。
	badAuthNode := node
	badAuthNode.Password = "WrongSecret!7766"
	res, err = client.TestConnection(ctx, badAuthNode)
	if !errors.Is(err, webdav.ErrUnauthorized) || res.OK || res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected ErrUnauthorized, got res=%+v err=%v", res, err)
	}
	assertNoSecretLeak(t, err.Error(), badAuthNode)
	assertNoSecretLeak(t, res.Message, badAuthNode)

	// 5. 节点离线返回 503 且脱敏。
	srv.SetOffline(true)
	res, err = client.TestConnection(ctx, node)
	if err == nil || res.OK || res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 offline failure, got res=%+v err=%v", res, err)
	}
	assertNoSecretLeak(t, err.Error(), node)
	assertNoSecretLeak(t, res.Message, node)
}

func TestEnsureDir_CachingEviction409RecoveryAnd301(t *testing.T) {
	srv := testkit.NewMockWebDAV(t)
	node := webdav.NodeConfig{
		ID:       "cache-node",
		URL:      srv.URL(),
		RootPath: "/root",
		Enabled:  true,
	}
	client := webdav.NewClient(webdav.ClientOptions{
		DirCacheMaxEntries: 4,
	})
	ctx := context.Background()

	// 首次 EnsureDir 逐级创建 /root, /root/2026, /root/2026/12。
	if err := client.EnsureDir(ctx, node, "2026/12"); err != nil {
		t.Fatalf("EnsureDir failed: %v", err)
	}
	if srv.MkcolCount() != 3 {
		t.Fatalf("expected 3 MKCOL calls, got %d", srv.MkcolCount())
	}

	// 二次 EnsureDir 命中缓存，0 次 MKCOL。
	if err := client.EnsureDir(ctx, node, "2026/12"); err != nil {
		t.Fatalf("cached EnsureDir failed: %v", err)
	}
	if srv.MkcolCount() != 3 {
		t.Fatalf("expected cached EnsureDir to send 0 extra MKCOL, got total %d", srv.MkcolCount())
	}

	// 远端目录被外部删除（仍留在客户端缓存中），创建子目录触发 409 后自动清缓存重建。
	srv.RemoveDir("/root/2026")
	if err := client.EnsureDir(ctx, node, "2026/12/27"); err != nil {
		t.Fatalf("EnsureDir 409 recovery failed: %v", err)
	}
	if err := client.Put(ctx, node, "2026/12/27/ok.png", []byte("png"), "image/png"); err != nil {
		t.Fatalf("Put after 409 dir recovery failed: %v", err)
	}

	// 缓存驱逐：容量仅 2，写入超过 2 个目录后旧目录会被重新 MKCOL（不无限增长）。
	smallCacheClient := webdav.NewClient(webdav.ClientOptions{DirCacheMaxEntries: 2})
	srv.ResetCounters()
	_ = smallCacheClient.EnsureDir(ctx, node, "d1")
	_ = smallCacheClient.EnsureDir(ctx, node, "d2")
	_ = smallCacheClient.EnsureDir(ctx, node, "d3")
	before := srv.MkcolCount()
	_ = smallCacheClient.EnsureDir(ctx, node, "d1")
	if srv.MkcolCount() <= before {
		t.Fatalf("expected evicted dir d1 to trigger MKCOL again, before=%d after=%d", before, srv.MkcolCount())
	}

	// 服务端对已存在目录的 MKCOL 返回 301 时视为已存在，且绝不转为 GET。
	var gotUnexpectedGet atomic.Int64
	dav301 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			gotUnexpectedGet.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method == "MKCOL" {
			w.Header().Set("Location", r.URL.Path)
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer dav301.Close()

	node301 := webdav.NodeConfig{ID: "n301", URL: dav301.URL, RootPath: "/imgs", Enabled: true}
	if err := client.EnsureDir(ctx, node301, "2026"); err != nil {
		t.Fatalf("MKCOL 301 should be treated as already exists, got err: %v", err)
	}
	if gotUnexpectedGet.Load() != 0 {
		t.Fatalf("MKCOL 301 must not follow redirect as GET, got %d GETs", gotUnexpectedGet.Load())
	}
}

func TestPutHeadGetDelete_AndPropfindFallbackAndMaxBytes(t *testing.T) {
	srv := testkit.NewMockWebDAV(t)
	srv.SetAuth("uploader", "pass-xyz-789")
	srv.SeedDir("/dav")

	node := webdav.NodeConfig{
		ID:       "main",
		URL:      srv.URL() + "/dav",
		RootPath: "/jovemage",
		Username: "uploader",
		Password: "pass-xyz-789",
		Enabled:  true,
	}
	client := webdav.NewClient(webdav.ClientOptions{
		MaxReadBytes: 1024,
	})
	ctx := context.Background()

	payload := bytes.Repeat([]byte("PNGDATA!"), 32) // 256 bytes
	if err := client.Put(ctx, node, "2026/12/27/pic.png", payload, "image/png"); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	// 1. HEAD 正常获取元信息。
	info, exists, err := client.Head(ctx, node, "2026/12/27/pic.png")
	if err != nil || !exists || info.Size != int64(len(payload)) || info.ContentType != "image/png" || info.ETag == "" {
		t.Fatalf("Head unexpected: info=%+v exists=%v err=%v", info, exists, err)
	}

	// 2. HEAD 404 返回 (zero, false, nil)。
	_, exists, err = client.Head(ctx, node, "2026/12/27/missing.png")
	if err != nil || exists {
		t.Fatalf("Head missing expected (false, nil), got exists=%v err=%v", exists, err)
	}

	// 3. HEAD 返回 405/501 时自动回退 PROPFIND Depth: 0。
	for _, code := range []int{http.StatusMethodNotAllowed, http.StatusNotImplemented} {
		srv.SetFailHeadStatus(code)
		pfInfo, pfExists, pfErr := client.Head(ctx, node, "2026/12/27/pic.png")
		if pfErr != nil || !pfExists || pfInfo.Size != int64(len(payload)) || pfInfo.ContentType != "image/png" || pfInfo.ETag == "" {
			t.Fatalf("Head->PROPFIND fallback (code=%d) unexpected: info=%+v exists=%v err=%v", code, pfInfo, pfExists, pfErr)
		}
	}
	srv.SetFailHeadStatus(0)

	// 4. GET 正常读取与 404。
	got, getInfo, err := client.Get(ctx, node, "2026/12/27/pic.png", 0)
	if err != nil || !bytes.Equal(got, payload) || getInfo.Size != int64(len(payload)) {
		t.Fatalf("Get unexpected: len=%d info=%+v err=%v", len(got), getInfo, err)
	}
	if _, _, err := client.Get(ctx, node, "2026/12/27/missing.png", 0); !errors.Is(err, webdav.ErrNotFound) {
		t.Fatalf("Get missing expected ErrNotFound, got %v", err)
	}

	// 5. GET 超限立即中止返回 ErrObjectTooLarge（包括显式 maxBytes 与无 Content-Length 的分块流）。
	if _, _, err := client.Get(ctx, node, "2026/12/27/pic.png", 100); !errors.Is(err, webdav.ErrObjectTooLarge) {
		t.Fatalf("Get exceeding explicit maxBytes expected ErrObjectTooLarge, got %v", err)
	}

	chunkedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.WriteHeader(http.StatusOK)
		chunk := bytes.Repeat([]byte("A"), 256)
		for i := 0; i < 16; i++ {
			_, _ = w.Write(chunk)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer chunkedSrv.Close()
	chunkNode := webdav.NodeConfig{ID: "chunk", URL: chunkedSrv.URL, RootPath: "/", Enabled: true}
	if _, _, err := client.Get(ctx, chunkNode, "big.bin", 512); !errors.Is(err, webdav.ErrObjectTooLarge) {
		t.Fatalf("chunked Get exceeding maxBytes expected ErrObjectTooLarge, got %v", err)
	}

	// 6. PUT 遇到 507/401 等非缓存 409 错误时不自动重试。
	srv.ResetCounters()
	srv.SetFailPutStatus(http.StatusInsufficientStorage)
	err = client.Put(ctx, node, "2026/12/27/nospace.png", []byte("123"), "image/png")
	if err == nil || srv.PutCount() != 1 {
		t.Fatalf("Put 507 must fail once without retry: err=%v putCount=%d", err, srv.PutCount())
	}
	assertNoSecretLeak(t, err.Error(), node)
	srv.SetFailPutStatus(0)

	// 7. 缓存父目录被外部删除后，Put 遇 409 自动清缓存重建并成功上传。
	srv.RemoveDir("/dav/jovemage/2026/12/27")
	if err := client.Put(ctx, node, "2026/12/27/recovered.png", []byte("ok"), "image/png"); err != nil {
		t.Fatalf("Put 409 parent cache recovery failed: %v", err)
	}
	if !srv.HasObject("/dav/jovemage/2026/12/27/recovered.png") {
		t.Fatalf("expected recovered.png persisted on server")
	}

	// 8. Delete：204 -> (true, nil)，404 -> (false, nil)，500 -> (false, err)，断连 -> (false, err)。
	deleted, err := client.Delete(ctx, node, "2026/12/27/recovered.png")
	if err != nil || !deleted {
		t.Fatalf("Delete existing expected (true, nil), got (%v, %v)", deleted, err)
	}
	deleted, err = client.Delete(ctx, node, "2026/12/27/recovered.png")
	if err != nil || deleted {
		t.Fatalf("Delete missing expected (false, nil), got (%v, %v)", deleted, err)
	}

	srv.SetFailDeleteStatus(http.StatusInternalServerError)
	deleted, err = client.Delete(ctx, node, "2026/12/27/pic.png")
	if err == nil || deleted {
		t.Fatalf("Delete 500 must return (false, err), got (%v, %v)", deleted, err)
	}
	assertNoSecretLeak(t, err.Error(), node)
	srv.SetFailDeleteStatus(0)

	srv.SetDropResponseAfterDelete(true)
	deleted, err = client.Delete(ctx, node, "2026/12/27/pic.png")
	if err == nil || deleted {
		t.Fatalf("Delete drop-after-delete must return (false, err), got (%v, %v)", deleted, err)
	}
	assertNoSecretLeak(t, err.Error(), node)
	srv.SetDropResponseAfterDelete(false)
	// 确认远端确已删除，后续 Head 可核对真实状态。
	if _, exists, headErr := client.Head(ctx, node, "2026/12/27/pic.png"); headErr != nil || exists {
		t.Fatalf("expected object gone after drop-after-delete, exists=%v err=%v", exists, headErr)
	}
}

func TestVerifyIntegrity_DropResponseReuseAndCorruptionDetection(t *testing.T) {
	srv := testkit.NewMockWebDAV(t)
	srv.SetAuth("vuser", "vpass-secret-01")

	node := webdav.NodeConfig{
		ID:       "verify-node",
		URL:      srv.URL(),
		RootPath: "/images",
		Username: "vuser",
		Password: "vpass-secret-01",
		Enabled:  true,
	}
	client := webdav.NewClient(webdav.ClientOptions{
		MaxReadBytes: 4096,
	})
	ctx := context.Background()

	content := []byte("real-png-binary-payload-0123456789abcdef")
	wantSHA := sha256Hex(content)
	wantSize := int64(len(content))

	// 场景 1：模拟「远端已落盘但响应丢失」-> Put 返回错误，随后 VerifyIntegrity 核验通过即可安全复用！
	srv.SetDropResponseAfterWrite(true)
	putErr := client.Put(ctx, node, "2026/12/27/img1.png", content, "image/png")
	if putErr == nil {
		t.Fatalf("expected Put to fail when response dropped after write")
	}
	assertNoSecretLeak(t, putErr.Error(), node)
	srv.SetDropResponseAfterWrite(false)

	// 用大写 SHA-256 校验大小写不敏感匹配。
	vres, err := client.VerifyIntegrity(ctx, node, "2026/12/27/img1.png", wantSize, strings.ToUpper(wantSHA))
	if err != nil {
		t.Fatalf("VerifyIntegrity after dropped PUT response failed: %v", err)
	}
	if !vres.Exists || !vres.Matched || vres.ActualSize != wantSize || vres.ActualSHA256 != wantSHA || vres.MismatchReason != "" {
		t.Fatalf("expected exact integrity match for reuse, got %+v", vres)
	}

	// 场景 2：模拟 GET 篡改 1 字节（长度与 ETag 仍一致！）-> VerifyIntegrity 精准拦截！
	srv.SetCorruptOnGet(true)
	vres, err = client.VerifyIntegrity(ctx, node, "2026/12/27/img1.png", wantSize, wantSHA)
	if err != nil {
		t.Fatalf("VerifyIntegrity on corrupted bytes should return nil err + Matched=false, got err=%v", err)
	}
	if !vres.Exists || vres.Matched || vres.ActualSize != wantSize || vres.ActualSHA256 == wantSHA || vres.MismatchReason == "" {
		t.Fatalf("expected corruption mismatch result, got %+v", vres)
	}
	srv.SetCorruptOnGet(false)

	// 场景 3：远端对象不存在（404）-> Exists=false, Matched=false, err=nil。
	vres, err = client.VerifyIntegrity(ctx, node, "2026/12/27/not-found.png", wantSize, wantSHA)
	if err != nil || vres.Exists || vres.Matched {
		t.Fatalf("expected missing verify result, got res=%+v err=%v", vres, err)
	}

	// 场景 4：远端对象比期望短 / 比期望长（超长应于 expectedSize+1 提前中止）。
	srv.SeedObject("/images/2026/12/27/short.png", content[:10], "image/png")
	vres, err = client.VerifyIntegrity(ctx, node, "2026/12/27/short.png", wantSize, wantSHA)
	if err != nil || !vres.Exists || vres.Matched || vres.ActualSize != 10 || vres.MismatchReason == "" {
		t.Fatalf("expected short-size mismatch, got res=%+v err=%v", vres, err)
	}

	srv.SeedObject("/images/2026/12/27/long.png", bytes.Repeat([]byte("X"), 2000), "image/png")
	vres, err = client.VerifyIntegrity(ctx, node, "2026/12/27/long.png", wantSize, wantSHA)
	if err != nil || !vres.Exists || vres.Matched || vres.ActualSize != wantSize+1 || vres.MismatchReason == "" {
		t.Fatalf("expected long-size mismatch stopped at expectedSize+1 (%d), got res=%+v err=%v", wantSize+1, vres, err)
	}

	// 场景 5：期望大小超过 ClientOptions.MaxReadBytes -> 零出站直接返回 ErrObjectTooLarge。
	srv.ResetCounters()
	if _, err := client.VerifyIntegrity(ctx, node, "2026/12/27/img1.png", 8192, wantSHA); !errors.Is(err, webdav.ErrObjectTooLarge) {
		t.Fatalf("expected ErrObjectTooLarge, got %v", err)
	}
	if srv.RequestCount() != 0 {
		t.Fatalf("expected 0 outbound requests when expectedSize > MaxReadBytes, got %d", srv.RequestCount())
	}

	// 场景 6：远端 503 离线 -> 返回错误而非假装不存在/不匹配。
	srv.SetOffline(true)
	if _, err := client.VerifyIntegrity(ctx, node, "2026/12/27/img1.png", wantSize, wantSHA); err == nil {
		t.Fatalf("expected error on 503 during VerifyIntegrity")
	}
	srv.SetOffline(false)
}

func TestRedirectSecurity_CrossOriginBlockedAndSameOriginBounded(t *testing.T) {
	// 1. 跨源重定向测试：邪恶异源服务必须收到 0 请求、0 凭据。
	var evilHits atomic.Int64
	var evilSawAuth atomic.Int64
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			evilSawAuth.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer evilSrv.Close()

	srv := testkit.NewMockWebDAV(t)
	srv.SetAuth("secret-user", "TopSecretPassword!42")
	srv.SeedDir("/images/2026")
	srv.SetRedirectPutTo(evilSrv.URL + "/steal-image")

	node := webdav.NodeConfig{
		ID:       "redir-node",
		URL:      srv.URL(),
		RootPath: "/images",
		Username: "secret-user",
		Password: "TopSecretPassword!42",
		Enabled:  true,
	}
	client := webdav.NewClient(webdav.ClientOptions{})
	ctx := context.Background()

	err := client.Put(ctx, node, "2026/private.png", []byte("private-image-bytes"), "image/png")
	if err == nil {
		t.Fatalf("expected cross-origin redirect on PUT to fail")
	}
	if evilHits.Load() != 0 || evilSawAuth.Load() != 0 {
		t.Fatalf("cross-origin redirect leaked request/auth to foreign origin: hits=%d auth=%d",
			evilHits.Load(), evilSawAuth.Load())
	}
	assertNoSecretLeak(t, err.Error(), node, evilSrv.URL)

	// 2. 同源重定向：3 跳以内放行且保留 Basic Auth；超过 3 跳拦截。
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("u-same:p-same"))
	sameSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/hop1":
			w.Header().Set("Location", "/hop2")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "/hop2":
			w.Header().Set("Location", "/hop3")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "/hop3":
			w.Header().Set("Location", "/final")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "/final":
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("after-3-hops"))
		case "/loop0":
			w.Header().Set("Location", "/hop1")
			w.WriteHeader(http.StatusTemporaryRedirect)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer sameSrv.Close()

	sameNode := webdav.NodeConfig{
		ID:       "same-origin",
		URL:      sameSrv.URL,
		RootPath: "/",
		Username: "u-same",
		Password: "p-same",
		Enabled:  true,
	}
	data, _, err := client.Get(ctx, sameNode, "hop1", 1024)
	if err != nil || string(data) != "after-3-hops" {
		t.Fatalf("expected 3 same-origin hops with preserved Basic Auth to succeed, got data=%q err=%v", string(data), err)
	}
	if _, _, err := client.Get(ctx, sameNode, "loop0", 1024); err == nil {
		t.Fatalf("expected 4 same-origin hops to exceed max redirect limit")
	}

	// 3. 同源 302/307 重定向 PUT：必须保留 PUT 方法、请求体与 Basic Auth（不降级为 GET）。
	var gotPutMethod string
	var gotPutBody []byte
	putRedirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/upload-302":
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Location", "/upload-target")
			w.WriteHeader(http.StatusFound)
		case "/upload-target":
			gotPutMethod = r.Method
			gotPutBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer putRedirSrv.Close()

	putRedirNode := webdav.NodeConfig{
		ID:       "put-redir",
		URL:      putRedirSrv.URL,
		RootPath: "/",
		Username: "u-same",
		Password: "p-same",
		Enabled:  true,
	}
	if err := client.Put(ctx, putRedirNode, "upload-302", []byte("preserved-body"), "image/png"); err != nil {
		t.Fatalf("same-origin PUT 302 redirect failed: %v", err)
	}
	if gotPutMethod != http.MethodPut || string(gotPutBody) != "preserved-body" {
		t.Fatalf("same-origin PUT redirect lost method/body: method=%q body=%q", gotPutMethod, string(gotPutBody))
	}
}

func TestSanitizeError_EliminatesAllCredentialsAndURLs(t *testing.T) {
	node := webdav.NodeConfig{
		ID:       "sec-node",
		Name:     "SecretNAS",
		URL:      "https://DAV.Private-Corp.Internal:8443/remote.php/dav/files/alice-ops",
		RootPath: "/secret-vault/images",
		Username: "alice-ops",
		Password: "P@ssw0rd/With?Special&Chars=99",
		Enabled:  true,
	}
	basicStd := base64.StdEncoding.EncodeToString([]byte(node.Username + ":" + node.Password))
	basicRaw := base64.RawStdEncoding.EncodeToString([]byte(node.Username + ":" + node.Password))

	rawErr := fmt.Errorf(
		"Put %q: Authorization: Basic %s / raw %s / userinfo https://%s:%s@dav.private-corp.internal:8443/x / other https://other-host.local/a?k=1 / dial tcp dav.private-corp.internal:8443: i/o timeout\nBearer secret-jwt-token",
		node.URL+"/secret-vault/images/2026/a.png",
		basicStd,
		basicRaw,
		url.QueryEscape(node.Username),
		url.QueryEscape(node.Password),
	)

	sanitized := webdav.SanitizeError(rawErr, node)
	if sanitized == "" {
		t.Fatalf("expected non-empty sanitized message")
	}
	assertNoSecretLeak(t, sanitized, node,
		url.QueryEscape(node.Password),
		"dav.private-corp.internal",
		"other-host.local",
		"secret-jwt-token",
		"\n",
	)
	if webdav.SanitizeError(nil, node) != "" {
		t.Fatalf("SanitizeError(nil) must return empty string")
	}
}

func TestDualNodeIsolation_AndTimeoutCancellation(t *testing.T) {
	srvA := testkit.NewMockWebDAV(t)
	srvB := testkit.NewMockWebDAV(t)
	srvA.SetAuth("user-a", "pass-a-secret")
	srvB.SetAuth("user-b", "pass-b-secret")

	nodeA := webdav.NodeConfig{
		ID:       "node-a",
		URL:      srvA.URL(),
		RootPath: "/shared-root",
		Username: "user-a",
		Password: "pass-a-secret",
		Enabled:  true,
	}
	nodeB := webdav.NodeConfig{
		ID:       "node-b",
		URL:      srvB.URL(),
		RootPath: "/shared-root",
		Username: "user-b",
		Password: "pass-b-secret",
		Enabled:  true,
	}

	client := webdav.NewClient(webdav.ClientOptions{
		RequestTimeout: 150 * time.Millisecond,
	})
	ctx := context.Background()

	payloadA := []byte("image-on-node-a")
	payloadB := []byte("image-on-node-b")

	// 上传到节点 A，节点 B 必须零请求且无该对象。
	if err := client.Put(ctx, nodeA, "2026/12/27/same-name.png", payloadA, "image/png"); err != nil {
		t.Fatalf("Put nodeA failed: %v", err)
	}
	if srvB.RequestCount() != 0 || srvB.HasObject("/shared-root/2026/12/27/same-name.png") {
		t.Fatalf("nodeA Put must not touch nodeB: reqB=%d", srvB.RequestCount())
	}

	// 上传同名路径到节点 B：目录缓存必须按 nodeID + URL 隔离，节点 B 仍会正确建目录并写入独立内容。
	if err := client.Put(ctx, nodeB, "2026/12/27/same-name.png", payloadB, "image/png"); err != nil {
		t.Fatalf("Put nodeB failed: %v", err)
	}

	gotA, _, err := client.Get(ctx, nodeA, "2026/12/27/same-name.png", 1024)
	if err != nil || !bytes.Equal(gotA, payloadA) {
		t.Fatalf("nodeA Get mismatch: got=%q err=%v", string(gotA), err)
	}
	gotB, _, err := client.Get(ctx, nodeB, "2026/12/27/same-name.png", 1024)
	if err != nil || !bytes.Equal(gotB, payloadB) {
		t.Fatalf("nodeB Get mismatch: got=%q err=%v", string(gotB), err)
	}

	// 禁用节点 A：访问节点 A 返回 ErrNodeDisabled 且 0 出站；节点 B 仍可正常核验与读取。
	srvA.ResetCounters()
	disabledA := nodeA
	disabledA.Enabled = false
	if _, _, err := client.Get(ctx, disabledA, "2026/12/27/same-name.png", 1024); !errors.Is(err, webdav.ErrNodeDisabled) {
		t.Fatalf("expected ErrNodeDisabled for disabled nodeA, got %v", err)
	}
	if srvA.RequestCount() != 0 {
		t.Fatalf("disabled nodeA must receive 0 requests, got %d", srvA.RequestCount())
	}
	vresB, err := client.VerifyIntegrity(ctx, nodeB, "2026/12/27/same-name.png", int64(len(payloadB)), sha256Hex(payloadB))
	if err != nil || !vresB.Matched {
		t.Fatalf("nodeB VerifyIntegrity should remain unaffected, got res=%+v err=%v", vresB, err)
	}

	// 超时验证：阻塞节点 B 的 PUT 超过 RequestTimeout，返回 context.DeadlineExceeded 且脱敏。
	gate := make(chan struct{})
	defer close(gate)
	srvB.SetBlockPut(gate)
	timeoutErr := client.Put(ctx, nodeB, "2026/12/27/slow.png", []byte("slow"), "image/png")
	if !errors.Is(timeoutErr, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded on blocked PUT, got %v", timeoutErr)
	}
	assertNoSecretLeak(t, timeoutErr.Error(), nodeB)
	srvB.SetBlockPut(nil)
}

func TestPropfindXMLNamespaceVariants(t *testing.T) {
	variants := []struct {
		name string
		body string
	}{
		{
			name: "uppercase_D_prefix",
			body: `<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:"><D:response><D:href>/img.png</D:href><D:propstat><D:prop><D:getcontentlength>42</D:getcontentlength><D:getetag>"abc123"</D:getetag><D:getcontenttype>image/webp</D:getcontenttype><D:getlastmodified>Sun, 27 Dec 2026 12:00:00 GMT</D:getlastmodified></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`,
		},
		{
			name: "default_dav_namespace",
			body: `<?xml version="1.0" encoding="utf-8"?><multistatus xmlns="DAV:"><response><href>/img.png</href><propstat><prop><getcontentlength>42</getcontentlength><getetag>"abc123"</getetag><getcontenttype>image/webp</getcontenttype></prop><status>HTTP/1.1 200 OK</status></propstat></response></multistatus>`,
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				if r.Method == "PROPFIND" {
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(http.StatusMultiStatus)
					_, _ = w.Write([]byte(tc.body))
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer srv.Close()

			client := webdav.NewClient(webdav.ClientOptions{})
			node := webdav.NodeConfig{ID: "xml", URL: srv.URL, RootPath: "/", Enabled: true}
			info, exists, err := client.Head(context.Background(), node, "img.png")
			if err != nil || !exists || info.Size != 42 || info.ETag != `"abc123"` || info.ContentType != "image/webp" {
				t.Fatalf("unexpected PROPFIND parse result: info=%+v exists=%v err=%v", info, exists, err)
			}
		})
	}
}

func TestEdgeCases_EmptyObjectInvalidVerifyAndShortUsername(t *testing.T) {
	srv := testkit.NewMockWebDAV(t)
	srv.SetAuth("u", "secret-pass")

	node := webdav.NodeConfig{
		ID:       "edge-node",
		URL:      srv.URL(),
		RootPath: "/edge",
		Username: "u",
		Password: "secret-pass",
		Enabled:  true,
	}
	client := webdav.NewClient(webdav.ClientOptions{})
	ctx := context.Background()

	// 0 字节对象上传与流式核验。
	if err := client.Put(ctx, node, "empty.bin", nil, ""); err != nil {
		t.Fatalf("Put nil empty object failed: %v", err)
	}
	vres, err := client.VerifyIntegrity(ctx, node, "empty.bin", 0, sha256Hex(nil))
	if err != nil || !vres.Exists || !vres.Matched || vres.ActualSize != 0 {
		t.Fatalf("VerifyIntegrity on empty object unexpected: res=%+v err=%v", vres, err)
	}
	srv.SetCorruptOnGet(true)
	vres, err = client.VerifyIntegrity(ctx, node, "empty.bin", 0, sha256Hex(nil))
	if err != nil || !vres.Exists || vres.Matched || vres.ActualSize != 1 {
		t.Fatalf("VerifyIntegrity on corrupted empty object unexpected: res=%+v err=%v", vres, err)
	}
	srv.SetCorruptOnGet(false)

	// 非法预期 SHA-256 必须 0 出站拒绝。
	srv.ResetCounters()
	if _, err := client.VerifyIntegrity(ctx, node, "empty.bin", 0, "not-a-sha256"); !errors.Is(err, webdav.ErrIntegrityMismatch) {
		t.Fatalf("expected ErrIntegrityMismatch for bad expected sha256, got %v", err)
	}
	if srv.RequestCount() != 0 {
		t.Fatalf("invalid expected sha256 must make 0 outbound requests, got %d", srv.RequestCount())
	}

	// 短用户名不会污染静态 HTTP 状态文案，且仍正确返回 ErrUnauthorized。
	wrongPass := node
	wrongPass.Password = "wrong"
	if _, _, err := client.Head(ctx, wrongPass, "empty.bin"); !errors.Is(err, webdav.ErrUnauthorized) || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("expected clean ErrUnauthorized message, got %v", err)
	}
}

func TestSanitizeError_StripsResolvedIPsAndLookupHosts(t *testing.T) {
	node := webdav.NodeConfig{
		ID:       "ip-test",
		URL:      "https://nas.example.internal:8443/dav",
		RootPath: "/jovemage/images",
		Username: "ops",
		Password: "secret",
		Enabled:  true,
	}

	cases := []struct {
		name      string
		rawErr    string
		forbidden []string
		wantKeep  string
	}{
		{
			name:      "dial tcp ipv4",
			rawErr:    `dial tcp 10.24.0.8:8443: connect: connection refused`,
			forbidden: []string{"10.24.0.8", ":8443"},
			wantKeep:  "connection refused",
		},
		{
			name:      "dial tcp local-to-remote ipv4 pair",
			rawErr:    `read tcp 192.168.10.2:54321->172.16.4.9:443: connection reset by peer`,
			forbidden: []string{"192.168.10.2", "172.16.4.9", "54321"},
			wantKeep:  "connection reset by peer",
		},
		{
			name:      "dial tcp bracket ipv6",
			rawErr:    `dial tcp6 [fd00:1234::8]:8443: i/o timeout`,
			forbidden: []string{"fd00:1234::8", ":8443"},
			wantKeep:  "i/o timeout",
		},
		{
			name:      "lookup host and dns server ipv4",
			rawErr:    `lookup private-nas.corp.lan on 10.0.0.53:53: no such host`,
			forbidden: []string{"private-nas.corp.lan", "10.0.0.53"},
			wantKeep:  "no such host",
		},
		{
			name:      "bare ipv6 in message",
			rawErr:    `connect fe80::1%eth0: network is unreachable`,
			forbidden: []string{"fe80::1"},
			wantKeep:  "network is unreachable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := webdav.SanitizeError(errors.New(tc.rawErr), node)
			for _, bad := range tc.forbidden {
				if strings.Contains(got, bad) {
					t.Fatalf("sanitized error leaked %q: %q", bad, got)
				}
			}
			if !strings.Contains(got, tc.wantKeep) {
				t.Fatalf("sanitized error lost diagnostic phrase %q: %q", tc.wantKeep, got)
			}
		})
	}

	// 验证 CloseIdleConnections 可安全重复调用（含 nil 接收者）。
	var nilClient *webdav.Client
	nilClient.CloseIdleConnections()
	client := webdav.NewClient(webdav.ClientOptions{})
	client.CloseIdleConnections()
}

func TestC2AndN2_PropfindStrictStatusHTTP2CollectionAndAuthFailure(t *testing.T) {
	ctx := context.Background()
	client := webdav.NewClient(webdav.ClientOptions{})

	// 1. 验证请求体包含 <d:resourcetype/>，且兼容无尾空格的 HTTP/2 200 与 HTTP/1.1 200。
	for _, statusLine := range []string{"HTTP/2 200", "HTTP/1.1 200"} {
		var sawResourceType atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			rawReq, _ := io.ReadAll(r.Body)
			if strings.Contains(string(rawReq), "resourcetype") {
				sawResourceType.Store(true)
			}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/f.png</d:href><d:propstat><d:prop><d:getcontentlength>128</d:getcontentlength><d:resourcetype/></d:prop><d:status>%s</d:status></d:propstat></d:response></d:multistatus>`, statusLine)
		}))
		node := webdav.NodeConfig{ID: "h2", URL: srv.URL, RootPath: "/", Enabled: true}
		info, exists, err := client.Head(ctx, node, "f.png")
		srv.Close()
		if !sawResourceType.Load() {
			t.Fatalf("PROPFIND request body must request <d:resourcetype/>")
		}
		if err != nil || !exists || info.Size != 128 {
			t.Fatalf("statusLine=%q failed: info=%+v exists=%v err=%v", statusLine, info, exists, err)
		}
	}

	// 2. 响应级 <status> 为 404（含 HTTP/2 404）时才返回 (ObjectInfo{}, false, nil)。
	srvResp404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/gone.png</d:href><d:status>HTTP/2 404</d:status></d:response></d:multistatus>`))
	}))
	defer srvResp404.Close()
	if _, exists, err := client.Head(ctx, webdav.NodeConfig{ID: "r404", URL: srvResp404.URL, RootPath: "/", Enabled: true}, "gone.png"); err != nil || exists {
		t.Fatalf("response-level 404 expected (false, nil), got exists=%v err=%v", exists, err)
	}

	// 3. 目录集合 (<collection/>) 必须返回 ErrObjectConflict (409)，绝不误判为文件或 404。
	srvCollection := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/dir</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`))
	}))
	defer srvCollection.Close()
	_, colExists, colErr := client.Head(ctx, webdav.NodeConfig{ID: "col", URL: srvCollection.URL, RootPath: "/", Enabled: true}, "dir.png")
	if colExists || !errors.Is(colErr, webdav.ErrObjectConflict) {
		t.Fatalf("collection resource expected ErrObjectConflict, got exists=%v err=%v", colExists, colErr)
	}

	// 4. 非 207 状态（如网关 200 OK 错误页）、错误根元素、空 multistatus、属性级 404（无 2xx propstat）、
	//    以及 propstat/response 级 401/403/423/500 一律必须返回 error，绝不误判为 (false, nil)！
	mustErrCases := []struct {
		name     string
		httpCode int
		body     string
		wantErr  error
	}{
		{
			name:     "gateway_200_ok_html_page",
			httpCode: http.StatusOK,
			body:     `<html><body>Gateway Login Required</body></html>`,
		},
		{
			name:     "wrong_xml_root_element",
			httpCode: http.StatusMultiStatus,
			body:     `<?xml version="1.0" encoding="utf-8"?><d:error xmlns:d="DAV:"/>`,
		},
		{
			name:     "empty_multistatus_without_responses",
			httpCode: http.StatusMultiStatus,
			body:     `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"/>`,
		},
		{
			name:     "property_level_404_only_file_still_exists",
			httpCode: http.StatusMultiStatus,
			body:     `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/f.png</d:href><d:propstat><d:prop><d:getetag/></d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat></d:response></d:multistatus>`,
		},
		{
			name:     "propstat_401_unauthorized",
			httpCode: http.StatusMultiStatus,
			body:     `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/f.png</d:href><d:propstat><d:prop><d:getcontentlength/></d:prop><d:status>HTTP/1.1 401 Unauthorized</d:status></d:propstat></d:response></d:multistatus>`,
			wantErr:  webdav.ErrUnauthorized,
		},
		{
			name:     "response_level_403_forbidden",
			httpCode: http.StatusMultiStatus,
			body:     `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/f.png</d:href><d:status>HTTP/2 403</d:status></d:response></d:multistatus>`,
			wantErr:  webdav.ErrUnauthorized,
		},
		{
			name:     "response_level_423_locked",
			httpCode: http.StatusMultiStatus,
			body:     `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/f.png</d:href><d:status>HTTP/1.1 423 Locked</d:status></d:response></d:multistatus>`,
		},
		{
			name:     "response_level_500_error",
			httpCode: http.StatusMultiStatus,
			body:     `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/f.png</d:href><d:status>HTTP/1.1 500 Internal Server Error</d:status></d:response></d:multistatus>`,
		},
		{
			name:     "missing_status_element",
			httpCode: http.StatusMultiStatus,
			body:     `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/f.png</d:href></d:response></d:multistatus>`,
		},
	}
	for _, tc := range mustErrCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				w.WriteHeader(tc.httpCode)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, exists, err := client.Head(ctx, webdav.NodeConfig{ID: "c2", URL: srv.URL, RootPath: "/", Enabled: true}, "f.png")
			if err == nil || exists {
				t.Fatalf("%s MUST return (false, error), got exists=%v err=%v", tc.name, exists, err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s error = %v, want errors.Is(%v)", tc.name, err, tc.wantErr)
			}
		})
	}
}

func TestW3_DirCacheUsernameIsolationAnd404ParentRecovery(t *testing.T) {
	ctx := context.Background()
	client := webdav.NewClient(webdav.ClientOptions{})

	// 1. 同 nodeID + 同 URL 下切换 Username，dirCache 必须按用户名隔离并重新执行 MKCOL。
	var mkcolUsers []string
	userDirs := map[string]map[string]bool{
		"alice": {"/": true},
		"bob":   {"/": true},
	}
	davPerUser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, _ := r.BasicAuth()
		dirs := userDirs[user]
		if dirs == nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		cleanP := strings.TrimRight(r.URL.Path, "/")
		if cleanP == "" {
			cleanP = "/"
		}
		switch r.Method {
		case "MKCOL":
			mkcolUsers = append(mkcolUsers, user+":"+cleanP)
			parent := cleanP[:strings.LastIndex(cleanP, "/")]
			if parent == "" {
				parent = "/"
			}
			if !dirs[parent] {
				// 模拟 Nginx WebDAV 父目录缺失返回 404（而非 409）。
				w.WriteHeader(http.StatusNotFound)
				return
			}
			dirs[cleanP] = true
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			parent := cleanP[:strings.LastIndex(cleanP, "/")]
			if parent == "" {
				parent = "/"
			}
			if !dirs[parent] {
				// 模拟父目录被外部删除时 PUT 返回 404。
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer davPerUser.Close()

	nodeAlice := webdav.NodeConfig{
		ID:       "same-node-id",
		URL:      davPerUser.URL,
		RootPath: "/jovemage",
		Username: "alice",
		Password: "secret-alice",
		Enabled:  true,
	}
	if err := client.Put(ctx, nodeAlice, "2026/12/a.png", []byte("a"), "image/png"); err != nil {
		t.Fatalf("Put as alice failed: %v", err)
	}

	// 同一节点 ID 与 URL 改用 bob 账号：若 dirCache 未包含 Username，bob 将跳过 MKCOL 直接触发 PUT 404 失败。
	nodeBob := nodeAlice
	nodeBob.Username = "bob"
	nodeBob.Password = "secret-bob"
	if err := client.Put(ctx, nodeBob, "2026/12/b.png", []byte("b"), "image/png"); err != nil {
		t.Fatalf("Put as bob after username switch failed (dirCache leaked across users): %v", err)
	}

	// 2. 模拟远端目录被外部删除且服务端对 MKCOL / PUT 返回 404 Not Found：
	//    EnsureDir 与 Put 均应自动清缓存从根目录逐级重建。
	userDirs["alice"] = map[string]bool{"/": true}
	if err := client.EnsureDir(ctx, nodeAlice, "2026/12/28"); err != nil {
		t.Fatalf("EnsureDir 404 parent self-healing failed: %v", err)
	}
	userDirs["alice"] = map[string]bool{"/": true}
	if err := client.Put(ctx, nodeAlice, "2026/12/28/healed.png", []byte("ok"), "image/png"); err != nil {
		t.Fatalf("Put 404 parent self-healing failed: %v", err)
	}
}

func TestW4_SameOriginRedirectRootBoundaryAndSSOHtmlLoginRejection(t *testing.T) {
	ctx := context.Background()
	client := webdav.NewClient(webdav.ClientOptions{})

	// 1. 同源但越出受管根路径（如 /dav/jovemage/images -> /login 或 /dav/jovemage/images-other）：
	//    必须立即拒绝重定向，绝不向受管根路径外发送 PUT / DELETE / GET！
	var escapedHits atomic.Int64
	boundarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login" || strings.HasPrefix(r.URL.Path, "/dav/other") || strings.HasPrefix(r.URL.Path, "/dav/jovemage/images-evil"):
			escapedHits.Add(1)
			w.WriteHeader(http.StatusOK)
		case r.Method == "MKCOL":
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/dav/jovemage/images/escape-login.png":
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Location", "/login")
			w.WriteHeader(http.StatusFound)
		case r.URL.Path == "/dav/jovemage/images/escape-sibling.png":
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Location", "/dav/jovemage/images-evil/escape-sibling.png")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case r.URL.Path == "/dav/jovemage/images/in-scope.png":
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Location", "/dav/jovemage/images/sub/in-scope.png")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case r.URL.Path == "/dav/jovemage/images/sub/in-scope.png":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer boundarySrv.Close()

	bNode := webdav.NodeConfig{
		ID:       "boundary",
		URL:      boundarySrv.URL + "/dav",
		RootPath: "jovemage/images",
		Username: "ops-user",
		Password: "ops-secret-password",
		Enabled:  true,
	}
	if err := client.Put(ctx, bNode, "escape-login.png", []byte("img"), "image/png"); err == nil {
		t.Fatal("expected PUT redirect to /login outside root path to be blocked")
	}
	if _, err := client.Delete(ctx, bNode, "escape-login.png"); err == nil {
		t.Fatal("expected DELETE redirect to /login outside root path to be blocked")
	}
	if err := client.Put(ctx, bNode, "escape-sibling.png", []byte("img"), "image/png"); err == nil {
		t.Fatal("expected PUT redirect to sibling prefix /images-evil to be blocked")
	}
	if escapedHits.Load() != 0 {
		t.Fatalf("out-of-scope redirect target MUST receive 0 requests, got %d", escapedHits.Load())
	}
	// 仍在受管根路径内的同源子路径重定向应正常放行。
	if err := client.Put(ctx, bNode, "in-scope.png", []byte("img"), "image/png"); err != nil {
		t.Fatalf("expected in-scope same-origin redirect within root path to succeed, got: %v", err)
	}

	// 2. TestConnection 防 SSO HTML 登录页假阳性（302 -> 200 text/html 无 DAV 头必须返回 ok:false）。
	ssoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Location", "/sso/auth")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<!doctype html><html><body>SSO Sign In</body></html>`))
	}))
	defer ssoSrv.Close()

	ssoNode := webdav.NodeConfig{
		ID:       "sso-node",
		URL:      ssoSrv.URL,
		RootPath: "jovemage/images",
		Username: "sso-user",
		Password: "sso-secret-pass",
		Enabled:  true,
	}
	ssoRes, ssoErr := client.TestConnection(ctx, ssoNode)
	if ssoErr == nil || ssoRes.OK {
		t.Fatalf("SSO 302->200 text/html login page must NOT pass TestConnection: res=%+v err=%v", ssoRes, ssoErr)
	}
	assertNoSecretLeak(t, ssoRes.Message, ssoNode)

	// PROPFIND 回退路径收到 200 text/html（无 DAV 头）同样必须拒绝。
	ssoPropfindSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<html>login</html>`))
	}))
	defer ssoPropfindSrv.Close()

	pfRes, pfErr := client.TestConnection(ctx, webdav.NodeConfig{
		ID:       "sso-pf",
		URL:      ssoPropfindSrv.URL,
		RootPath: "jovemage/images",
		Enabled:  true,
	})
	if pfErr == nil || pfRes.OK {
		t.Fatalf("PROPFIND 200 text/html without DAV header must fail TestConnection: res=%+v err=%v", pfRes, pfErr)
	}
}

func TestW2_SanitizeError_ShortPasswordPlaceholderSafetyX509SANAndRFC3986Quotes(t *testing.T) {
	// 1. 单字符密码 'e' / 'E' 与包含占位符片段的密码 "RED" / "ACT" / "URL"：
	//    绝不破坏 [REDACTED] / [REDACTED_URL] 占位符，绝不把常规英文错误中的 'e'/'E' 挖空反向泄露密码！
	shortNode := webdav.NodeConfig{
		ID:       "short-cred",
		URL:      "https://dav.internal.corp:8443/webdav",
		RootPath: "jovemage/images",
		Username: "E",
		Password: "e",
		Enabled:  true,
	}
	shortB64 := base64.StdEncoding.EncodeToString([]byte("E:e"))
	shortRaw := fmt.Errorf(`Get "https://E:e@dav.internal.corp:8443/webdav/a.png": Authorization: Basic %s password=e dial tcp 10.1.2.3:8443: connection refused`, shortB64)
	shortGot := webdav.SanitizeError(shortRaw, shortNode)
	if !strings.Contains(shortGot, "[REDACTED_URL]") || !strings.Contains(shortGot, "connection refused") {
		t.Fatalf("1-char password 'e'/'E' corrupted diagnostic message or placeholder: %q", shortGot)
	}
	if strings.Contains(shortGot, "https://E:e@") || strings.Contains(shortGot, shortB64) || strings.Contains(shortGot, "password=e") || strings.Contains(shortGot, "10.1.2.3") {
		t.Fatalf("1-char credential leaked in URL/Basic/KV: %q", shortGot)
	}

	placeholderWordNode := webdav.NodeConfig{
		ID:       "ph-word",
		URL:      "https://dav.internal.corp/webdav",
		RootPath: "jovemage/images",
		Username: "RED",
		Password: "ACT",
		Enabled:  true,
	}
	phGot := webdav.SanitizeError(errors.New(`Put "https://dav.internal.corp/webdav/x.png": user RED pass ACT rejected`), placeholderWordNode)
	wantPH := `Put "[REDACTED_URL]": user [REDACTED] pass [REDACTED] rejected`
	if phGot != wantPH {
		t.Fatalf("password matching placeholder substring produced %q, want %q", phGot, wantPH)
	}

	// 2. x509 证书对端 SAN 内网域名列表脱敏。
	x509Err := errors.New(`Get "https://dav.internal.corp/webdav": tls: failed to verify certificate: x509: certificate is valid for nas01.secret.lan, *.storage.secret.lan, not dav.internal.corp`)
	x509Got := webdav.SanitizeError(x509Err, shortNode)
	if !strings.Contains(x509Got, "x509: certificate is valid for [REDACTED_HOST]") {
		t.Fatalf("expected x509 SAN list replaced with [REDACTED_HOST], got: %q", x509Got)
	}
	for _, san := range []string{"nas01.secret.lan", "storage.secret.lan", "dav.internal.corp"} {
		if strings.Contains(x509Got, san) {
			t.Fatalf("x509 SAN hostname %q leaked: %q", san, x509Got)
		}
	}

	// 3. 空格+冒号混合密码的 RFC 3986 大小写百分号编码（%20 + %3A/%3a）与含引号/反斜杠密码的 %q 转义变体。
	spaceColonNode := webdav.NodeConfig{
		ID:       "rfc3986",
		URL:      "https://dav.internal.corp/dav",
		Username: "admin user",
		Password: "my pass:word/99",
		Enabled:  true,
	}
	rfcErr := errors.New("upstream trace: my%20pass%3Aword%2F99 and lower my%20pass%3aword%2f99 and user admin%20user")
	rfcGot := webdav.SanitizeError(rfcErr, spaceColonNode)
	for _, leak := range []string{"my%20pass", "word%2F99", "word%2f99", "admin%20user"} {
		if strings.Contains(rfcGot, leak) {
			t.Fatalf("RFC 3986 encoded credential %q leaked: %q", leak, rfcGot)
		}
	}

	quoteSlashPass := `p"ass\word#77`
	quoteNode := webdav.NodeConfig{
		ID:       "quote-escape",
		URL:      "https://dav.internal.corp/dav",
		Username: "ops",
		Password: quoteSlashPass,
		Enabled:  true,
	}
	quotedErr := fmt.Errorf("parse %q and raw quoted secret %q: invalid userinfo", "https://ops:"+quoteSlashPass+"@dav.internal.corp/dav", quoteSlashPass)
	quotedGot := webdav.SanitizeError(quotedErr, quoteNode)
	for _, leak := range []string{quoteSlashPass, `p\"ass\\word#77`, "dav.internal.corp"} {
		if strings.Contains(quotedGot, leak) {
			t.Fatalf("strconv.Quote escaped password %q leaked: %q", leak, quotedGot)
		}
	}
}

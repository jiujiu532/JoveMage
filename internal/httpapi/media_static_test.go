package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/media"
)

func newTestMediaStore(t *testing.T) (*media.LocalBlobStore, *media.LocalBlobStore) {
	t.Helper()
	images, err := media.NewLocalBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	thumbs, err := media.NewLocalBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := images.Save("2026/08/24/a.png", []byte("fake-png-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := images.Save("2026/08/24/clip.mp4", []byte("fake-mp4-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := thumbs.Save("2026/08/24/a.png.png", []byte("fake-thumb-png")); err != nil {
		t.Fatal(err)
	}
	return images, thumbs
}

func TestMediaReadHandlerServesGETViaMux(t *testing.T) {
	images, _ := newTestMediaStore(t)
	mux := http.NewServeMux()
	mux.Handle("/images/", NewMediaReadHandler(images, "/images/"))
	req := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "fake-png-bytes" {
		t.Fatalf("body = %q", rec.Body.String())
	}
	if ctype := rec.Header().Get("Content-Type"); ctype != "image/png" {
		t.Fatalf("content-type = %q", ctype)
	}
	if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
		t.Fatalf("cors origin = %q", origin)
	}
}

func TestMediaReadHandlerHEADHasNoBody(t *testing.T) {
	images, _ := newTestMediaStore(t)
	h := NewMediaReadHandler(images, "/images/")
	req := httptest.NewRequest(http.MethodHead, "/images/2026/08/24/a.png", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD wrote body %q", rec.Body.String())
	}
	if ctype := rec.Header().Get("Content-Type"); ctype != "image/png" {
		t.Fatalf("content-type = %q", ctype)
	}
}

func TestMediaReadHandlerIfModifiedSinceReturnsNotModified(t *testing.T) {
	images, _ := newTestMediaStore(t)
	h := NewMediaReadHandler(images, "/images/")
	first := httptest.NewRecorder()
	h.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("initial status = %d", first.Code)
	}
	lastModified := first.Header().Get("Last-Modified")
	if lastModified == "" {
		t.Fatal("initial response missing Last-Modified")
	}
	req := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	req.Header.Set("If-Modified-Since", lastModified)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("conditional response = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("conditional cors = %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestMediaReadHandlerRange(t *testing.T) {
	images, _ := newTestMediaStore(t)
	h := NewMediaReadHandler(images, "/images/")
	req := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "fake" {
		t.Fatalf("range body = %q", rec.Body.String())
	}
}

func TestMediaReadHandlerRejectsTraversalAndAbsolute(t *testing.T) {
	images, _ := newTestMediaStore(t)
	h := NewMediaReadHandler(images, "/images/")
	invalid := []string{
		"/images/../secret.png",
		"/images/..%2fsecret.png",
		"/images/%2e%2e/secret.png",
		"/images/%2e%2e%2fsecret.png",
		"/images/2026/..%5csecret.png",
		"/images/2026/../../etc/passwd",
		"/images/a/./b.png",
		"/images//double.png",
		"/images/%2e/curl.png",
		"/images/C:/windows/win.ini",
		"/images/c:%5cwindows%5cwin.ini",
		"/images/%5c%5cserver%5cshare.png",
		"/images/..%255csecret.png",
		"/images/%2e%2e%255csecret.png",
		"/images/a%2fb.png",
	}
	for _, raw := range invalid {
		req := httptest.NewRequest(http.MethodGet, raw, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("path %q: status = %d body=%q", raw, rec.Code, rec.Body.String())
		}
		if body := strings.TrimSpace(rec.Body.String()); body != `{"detail":"image not found"}` {
			t.Fatalf("path %q: detail envelope = %q", raw, body)
		}
	}
}

func TestMediaReadHandlerRejectsNestedTraversalViaDirectURL(t *testing.T) {
	images, _ := newTestMediaStore(t)
	h := NewMediaReadHandler(images, "/images/")
	// URL.Path 已经过百分比解码；handler 不得信任 RawPath。
	req := httptest.NewRequest(http.MethodGet, "/images/%2e%2e/secret.png", nil)
	if req.URL.RawPath == "" {
		t.Fatal("expected RawPath to be preserved for encoded traversal")
	}
	if req.URL.Path != "/images/../secret.png" {
		t.Fatalf("unexpected decoded path %q", req.URL.Path)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d body=%q", rec.Code, rec.Body.String())
	}
}

// TestMediaReadHandlerRejectsEncodedSeparators 验证编码的 `/`（%2f）与反斜杠
// （%5c）在 RawPath/EscapedPath 中被整体拒绝：`nested%2Ffile.png` 解码后会变成
// 嵌套路径 `nested/file.png`，若不按原始转义形式拦截，就会意外服务解码后的
// 嵌套文件。未编码的正常嵌套路径仍然可用。
func TestMediaReadHandlerRejectsEncodedSeparators(t *testing.T) {
	images, _ := newTestMediaStore(t)
	// 如果编码分隔符被当作路径分隔符解码，这里会命中一个真实存在的嵌套文件。
	if err := images.Save("2026/08/24/nested/file.png", []byte("nested-bytes")); err != nil {
		t.Fatal(err)
	}
	h := NewMediaReadHandler(images, "/images/")

	invalid := []string{
		"/images/2026/08/24/nested%2Ffile.png",
		"/images/2026/08/24/nested%5Cfile.png",
		"/images%2F2026/08/24/a.png",   // 编码前缀也会改变路由归属
		"/images/2026%5C08%5C24/a.png", // 编码反斜杠被解码成多级嵌套
	}
	for _, raw := range invalid {
		req := httptest.NewRequest(http.MethodGet, raw, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("path %q: status = %d body=%q (encoded separator must be rejected)", raw, rec.Code, rec.Body.String())
		}
		if body := strings.TrimSpace(rec.Body.String()); body != `{"detail":"image not found"}` {
			t.Fatalf("path %q: detail envelope = %q", raw, body)
		}
	}

	// 未编码的正常嵌套路径不受影响。
	req := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/nested/file.png", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "nested-bytes" {
		t.Fatalf("plain nested path: status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestMediaReadHandlerNotFoundAndPrefixMismatch(t *testing.T) {
	images, _ := newTestMediaStore(t)
	h := NewMediaReadHandler(images, "/images/")

	req := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/missing.png", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `{"detail":"image not found"}` {
		t.Fatalf("missing: status=%d body=%q", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/other/2026/08/24/a.png", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("prefix mismatch: status=%d body=%q", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/images/", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bare prefix: status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestMediaReadHandlerMethodNotAllowedAndOptions(t *testing.T) {
	images, _ := newTestMediaStore(t)
	h := NewMediaReadHandler(images, "/images/")

	req := httptest.NewRequest(http.MethodPost, "/images/2026/08/24/a.png", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodOptions, "/images/2026/08/24/a.png", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS status = %d", rec.Code)
	}
	if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
		t.Fatalf("options cors origin = %q", origin)
	}
}

func TestMediaReadHandlerThumbnailSuffix(t *testing.T) {
	_, thumbs := newTestMediaStore(t)
	h := NewMediaReadHandler(thumbs, "/image-thumbnails/").WithSuffix(".png")
	req := httptest.NewRequest(http.MethodGet, "/image-thumbnails/2026/08/24/a.png", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("thumbnail status = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "fake-thumb-png" {
		t.Fatalf("thumbnail body = %q", rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/image-thumbnails/2026/08/24/missing.png", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing thumbnail status = %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestMediaReadHandlerRejectsSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink escape needs unix semantics")
	}
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.png")
	if err := os.WriteFile(secret, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlink not permitted: %v", err)
	}
	images, err := media.NewLocalBlobStore(root)
	if err != nil {
		t.Fatal(err)
	}
	h := NewMediaReadHandler(images, "/images/")
	req := httptest.NewRequest(http.MethodGet, "/images/escape/secret.png", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("symlink escape status = %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestMediaReadHandlerFallbackGetPath(t *testing.T) {
	// 非 fileOpener 的 BlobStore 走 Get 内存回退，路径安全语义不变。
	store := &memoryBlobStore{root: t.TempDir()}
	if err := store.Save("x.png", []byte("fallback-bytes")); err != nil {
		t.Fatal(err)
	}
	h := NewMediaReadHandler(store, "/images/")
	req := httptest.NewRequest(http.MethodGet, "/images/x.png", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "fallback-bytes" {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/images/../x.png", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("traversal via fallback status = %d", rec.Code)
	}
}

func TestMediaReadHandlerNilBlob(t *testing.T) {
	h := NewMediaReadHandler(nil, "/images/")
	req := httptest.NewRequest(http.MethodGet, "/images/x.png", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("nil blob status = %d", rec.Code)
	}
}

func TestMediaReadHandlerTypedNilBlobDoesNotPanic(t *testing.T) {
	// 接口持有 typed-nil 指针时 != nil，直接走 Open 会在 nil 指针上 panic；
	// 这里统一按未配置 Blob 返回 404。
	var store *media.LocalBlobStore // typed nil，实现 fileOpener
	h := NewMediaReadHandler(store, "/images/")
	req := httptest.NewRequest(http.MethodGet, "/images/x.png", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("typed-nil blob status = %d body=%q", rec.Code, rec.Body.String())
	}
	if body := strings.TrimSpace(rec.Body.String()); body != `{"detail":"image not found"}` {
		t.Fatalf("typed-nil detail envelope = %q", body)
	}
	if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
		t.Fatalf("typed-nil cors origin = %q", origin)
	}
}

func TestMediaReadHandlerErrorResponsesCarryCORS(t *testing.T) {
	images, _ := newTestMediaStore(t)
	h := NewMediaReadHandler(images, "/images/")

	cases := []struct {
		name   string
		method string
		target string
		status int
	}{
		{"missing", http.MethodGet, "/images/2026/08/24/missing.png", http.StatusNotFound},
		{"traversal", http.MethodGet, "/images/../secret.png", http.StatusNotFound},
		{"prefix-mismatch", http.MethodGet, "/other/2026/08/24/a.png", http.StatusNotFound},
		{"method-not-allowed", http.MethodPost, "/images/2026/08/24/a.png", http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("%s: status = %d, want %d", tc.name, rec.Code, tc.status)
		}
		if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
			t.Fatalf("%s: cors origin = %q", tc.name, origin)
		}
	}
}

func TestMediaReadHandlerFallbackStatFailureServesContent(t *testing.T) {
	// Get 成功但 Stat 失败时，降级为零 modtime 继续输出已读取的内容，不返回 404。
	store := &statFailingStore{memoryBlobStore{root: t.TempDir()}}
	if err := store.Save("x.png", []byte("fallback-bytes")); err != nil {
		t.Fatal(err)
	}
	h := NewMediaReadHandler(store, "/images/")
	req := httptest.NewRequest(http.MethodGet, "/images/x.png", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "fallback-bytes" {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

// memoryBlobStore 是非 Opener 的最小 BlobStore 实现，用于覆盖 Get 回退分支。
type memoryBlobStore struct {
	root string
}

func (s *memoryBlobStore) Root() string { return s.root }
func (s *memoryBlobStore) Save(rel string, payload []byte) error {
	target, err := media.ResolveUnderRoot(s.root, rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, payload, 0o644)
}
func (s *memoryBlobStore) Get(rel string) ([]byte, error) {
	target, err := media.ResolveUnderRoot(s.root, rel)
	if err != nil {
		return nil, err
	}
	payload, err := os.ReadFile(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, media.ErrNotFound
		}
		return nil, err
	}
	return payload, nil
}
func (s *memoryBlobStore) Exists(rel string) bool {
	_, err := s.Get(rel)
	return err == nil
}
func (s *memoryBlobStore) Delete(rel string) error {
	target, err := media.ResolveUnderRoot(s.root, rel)
	if err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
func (s *memoryBlobStore) Stat(rel string) (os.FileInfo, error) {
	target, err := media.ResolveUnderRoot(s.root, rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, media.ErrNotFound
		}
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, media.ErrNotFound
	}
	return info, nil
}

// statFailingStore 覆盖 memoryBlobStore 的 Stat 为恒失败，用于验证 Get 成功但
// Stat 失败时仍降级输出内容（非 Opener 回退分支）。
type statFailingStore struct {
	memoryBlobStore
}

func (s *statFailingStore) Stat(rel string) (os.FileInfo, error) {
	return nil, media.ErrNotFound
}

// TestServerMountsMediaStaticRoutes 验证 Server 装配后把 /images/ 与
// /image-thumbnails/ 挂到 MediaReadHandler：公开 GET 无需鉴权、返回原图与已存在
// 缩略图字节并带 CORS。
func TestServerMountsMediaStaticRoutes(t *testing.T) {
	images, thumbs := newTestMediaStore(t)
	server := NewServer(Options{
		Media: &media.Gallery{Blobs: images, Thumbnails: thumbs},
	})

	req := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "fake-png-bytes" {
		t.Fatalf("public image = %d body=%q", rec.Code, rec.Body.String())
	}
	if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
		t.Fatalf("public image cors origin = %q", origin)
	}

	req = httptest.NewRequest(http.MethodGet, "/image-thumbnails/2026/08/24/a.png", nil)
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "fake-thumb-png" {
		t.Fatalf("public thumbnail = %d body=%q", rec.Code, rec.Body.String())
	}

	// HEAD 无 body。
	req = httptest.NewRequest(http.MethodHead, "/images/2026/08/24/a.png", nil)
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("public image HEAD = %d body=%q", rec.Code, rec.Body.String())
	}
}

// TestServerMediaStaticUsesCurrentGallery 验证公开 static handler 与 `/api/images` 一样，
// 在每次请求读取当前 Server.Media，而不是在 NewServer 时捕获陈旧 BlobStore。
func TestServerMediaStaticUsesCurrentGallery(t *testing.T) {
	server := NewServer(Options{})
	images, _ := newTestMediaStore(t)
	server.Media = &media.Gallery{Blobs: images}

	req := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "fake-png-bytes" {
		t.Fatalf("dynamic gallery image = %d body=%q", rec.Code, rec.Body.String())
	}

	server.Media = &media.Gallery{}
	req = httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("removed gallery image = %d body=%q", rec.Code, rec.Body.String())
	}
}

// TestServerMediaStaticRangeAndMethodNotAllowed 验证经 Server mux 的 Range 与
// 405 仍由 MediaReadHandler/http.ServeContent 保持。
func TestServerMediaStaticRangeAndMethodNotAllowed(t *testing.T) {
	images, _ := newTestMediaStore(t)
	server := NewServer(Options{
		Media: &media.Gallery{Blobs: images},
	})

	req := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "fake" {
		t.Fatalf("range = %d body=%q", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/images/2026/08/24/a.png", nil)
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d body=%q", rec.Code, rec.Body.String())
	}
	if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
		t.Fatalf("405 cors origin = %q", origin)
	}

	// OPTIONS 经 Server middleware 返回 204 并带 CORS。
	req = httptest.NewRequest(http.MethodOptions, "/images/2026/08/24/a.png", nil)
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS = %d body=%q", rec.Code, rec.Body.String())
	}
	if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
		t.Fatalf("OPTIONS cors origin = %q", origin)
	}
}

// TestServerMediaStaticFailSafeWhenUnwired 验证未装配媒体（nil/typed-nil Blob）
// 时公开静态路由返回 404，而不是落到 SPA fallback 或 panic。
func TestServerMediaStaticFailSafeWhenUnwired(t *testing.T) {
	server := NewServer(Options{})
	for _, path := range []string{"/images/x.png", "/image-thumbnails/x.png"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s = %d body=%q", path, rec.Code, rec.Body.String())
		}
		if body := strings.TrimSpace(rec.Body.String()); body != `{"detail":"image not found"}` {
			t.Fatalf("%s detail envelope = %q", path, body)
		}
		if origin := rec.Header().Get("Access-Control-Allow-Origin"); origin != "*" {
			t.Fatalf("%s cors origin = %q", path, origin)
		}
	}
}

// TestServerMediaStaticDoesNotHitSPAFallback 验证挂载了 WebRoot（SPA fallback）
// 时 /images/ 仍由媒体静态 handler 处理，不返回 index.html。
func TestServerMediaStaticDoesNotHitSPAFallback(t *testing.T) {
	images, _ := newTestMediaStore(t)
	webRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(webRoot, "index.html"), []byte("spa"), 0o644); err != nil {
		t.Fatal(err)
	}
	server := NewServer(Options{
		Media:   &media.Gallery{Blobs: images},
		WebRoot: webRoot,
	})

	req := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "fake-png-bytes" {
		t.Fatalf("public image via server = %d body=%q", rec.Code, rec.Body.String())
	}

	// 未挂载媒体时静态路径 404，不得回退到 SPA index.html。
	empty := NewServer(Options{WebRoot: webRoot})
	req = httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	rec = httptest.NewRecorder()
	empty.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unwired image = %d body=%q", rec.Code, rec.Body.String())
	}
}

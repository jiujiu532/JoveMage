package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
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
	if err := images.Save("2026/08/24/b.png", []byte("fake-b-png-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := images.Save("2026/08/24/clip.mp4", []byte("fake-mp4-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := images.Save("2026/08/24/song.mp3", []byte("fake-mp3-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := thumbs.Save("2026/08/24/a.png.png", []byte("fake-thumb-png")); err != nil {
		t.Fatal(err)
	}
	if err := thumbs.Save("2026/08/24/clip.mp4.png", []byte("fake-video-thumb")); err != nil {
		t.Fatal(err)
	}
	return images, thumbs
}

func TestMediaReadHandlerServesImageOnlyAndRejectsAudioVideo(t *testing.T) {
	images, thumbs := newTestMediaStore(t)
	mux := http.NewServeMux()
	mux.Handle("/images/", NewMediaReadHandler(images, "/images/"))
	mux.Handle("/image-thumbnails/", NewMediaReadHandler(thumbs, "/image-thumbnails/").WithSuffix(".png"))

	req := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "fake-png-bytes" {
		t.Fatalf("status = %d body=%q", rec.Code, rec.Body.String())
	}
	if ctype := rec.Header().Get("Content-Type"); ctype != "image/png" {
		t.Fatalf("content-type = %q", ctype)
	}

	// 音视频与文本扩展名必须一律被拒绝返回 404，绝不服务非图片文件。
	for _, nonImagePath := range []string{
		"/images/2026/08/24/clip.mp4",
		"/images/2026/08/24/song.mp3",
		"/image-thumbnails/2026/08/24/clip.mp4",
	} {
		badReq := httptest.NewRequest(http.MethodGet, nonImagePath, nil)
		badRec := httptest.NewRecorder()
		mux.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusNotFound {
			t.Fatalf("%s expected 404, got %d body=%q", nonImagePath, badRec.Code, badRec.Body.String())
		}
	}
}

func TestMediaReadHandlerHEADRangeAndIfModifiedSince(t *testing.T) {
	images, _ := newTestMediaStore(t)
	h := NewMediaReadHandler(images, "/images/")

	headReq := httptest.NewRequest(http.MethodHead, "/images/2026/08/24/a.png", nil)
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD status=%d bodyLen=%d", headRec.Code, headRec.Body.Len())
	}

	first := httptest.NewRecorder()
	h.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil))
	lastModified := first.Header().Get("Last-Modified")
	condReq := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	condReq.Header.Set("If-Modified-Since", lastModified)
	condRec := httptest.NewRecorder()
	h.ServeHTTP(condRec, condReq)
	if condRec.Code != http.StatusNotModified || condRec.Body.Len() != 0 {
		t.Fatalf("conditional response = %d body=%q", condRec.Code, condRec.Body.String())
	}

	rangeReq := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
	rangeReq.Header.Set("Range", "bytes=0-3")
	rangeRec := httptest.NewRecorder()
	h.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent || rangeRec.Body.String() != "fake" {
		t.Fatalf("range status=%d body=%q", rangeRec.Code, rangeRec.Body.String())
	}
}

func TestMediaReadHandlerRejectsTraversalEncodedSeparatorsAndSymlink(t *testing.T) {
	images, _ := newTestMediaStore(t)
	if err := images.Save("2026/08/24/nested/file.png", []byte("nested-bytes")); err != nil {
		t.Fatal(err)
	}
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
		"/images/C:/windows/win.ini",
		"/images/2026/08/24/nested%2Ffile.png",
		"/images/2026/08/24/nested%5Cfile.png",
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

	if runtime.GOOS != "windows" {
		root := t.TempDir()
		outside := t.TempDir()
		_ = os.WriteFile(filepath.Join(outside, "secret.png"), []byte("secret"), 0o644)
		if err := os.Symlink(outside, filepath.Join(root, "escape")); err == nil {
			symStore, _ := media.NewLocalBlobStore(root)
			symRec := httptest.NewRecorder()
			NewMediaReadHandler(symStore, "/images/").ServeHTTP(symRec, httptest.NewRequest(http.MethodGet, "/images/escape/secret.png", nil))
			if symRec.Code != http.StatusNotFound {
				t.Fatalf("symlink escape status = %d", symRec.Code)
			}
		}
	}
}

func TestMediaReadHandlerNilAndFallbackStores(t *testing.T) {
	var typedNil *media.LocalBlobStore
	for _, h := range []*MediaReadHandler{
		NewMediaReadHandler(nil, "/images/"),
		NewMediaReadHandler(typedNil, "/images/"),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/images/x.png", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("nil/typed-nil blob status = %d", rec.Code)
		}
	}

	store := &statFailingStore{memoryBlobStore{root: t.TempDir()}}
	if err := store.Save("x.png", []byte("fallback-bytes")); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	NewMediaReadHandler(store, "/images/").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/images/x.png", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "fallback-bytes" {
		t.Fatalf("fallback status=%d body=%q", rec.Code, rec.Body.String())
	}
}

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
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, media.ErrNotFound
	}
	return info, nil
}

type statFailingStore struct {
	memoryBlobStore
}

func (s *statFailingStore) Stat(rel string) (os.FileInfo, error) {
	return nil, media.ErrNotFound
}

// TestServerMediaStaticOwnershipAndAdminSessionAuth 验证 Server 挂载 /images/ 与 /image-thumbnails/ 的资源归属鉴权：
//  1. 无凭据 / 管理员密码 Bearer / 已停用 API Key → 401 JSON 错误；
//  2. 有效管理员会话 Cookie → 200 允许读取图库原图与缩略图（非图片如 .mp4 仍 404）；
//  3. 归属匹配的启用应用 Key A → 200 允许读取本人图片与缩略图；
//  4. 非归属的另一把启用应用 Key B（或读取无归属记录的后台图片）→ 404（防越权与跨应用枚举）。
func TestServerMediaStaticOwnershipAndAdminSessionAuth(t *testing.T) {
	images, thumbs := newTestMediaStore(t)
	catalog := media.NewMemoryCatalog()
	// a.png 归属 key-a；b.png 为管理员后台检测生成（无 api_key_id）。
	if err := catalog.Upsert(media.MediaMetadata{
		Rel:   "2026/08/24/a.png",
		Size:  14,
		Extra: map[string]any{"api_key_id": "key-a"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.Upsert(media.MediaMetadata{
		Rel:  "2026/08/24/b.png",
		Size: 16,
	}); err != nil {
		t.Fatal(err)
	}

	adminPass := "admin-media-pass-8899"
	keyASecret := "sk-media-owner-key-a-1111"
	keyBSecret := "sk-media-other-key-b-2222"
	disabledSecret := "sk-media-disabled-key-3333"

	store, err := config.LoadFromMap(map[string]any{"auth-key": adminPass}, nil)
	if err != nil {
		t.Fatal(err)
	}
	webRoot := t.TempDir()
	_ = os.WriteFile(filepath.Join(webRoot, "index.html"), []byte("<!doctype html><html>SPA</html>"), 0o644)

	handler := NewWithOptions(Options{
		Config: store,
		Storage: storage.Memory{
			AuthKeys: []map[string]any{
				testkit.SyntheticAPIKeyRecord("key-a", "App A", keyASecret, []string{"chatgpt"}, true),
				testkit.SyntheticAPIKeyRecord("key-b", "App B", keyBSecret, []string{"chatgpt"}, true),
				testkit.SyntheticAPIKeyRecord("key-off", "App Off", disabledSecret, []string{"chatgpt"}, false),
			},
		},
		Media:   &media.Gallery{Catalog: catalog, Blobs: images, Thumbnails: thumbs},
		WebRoot: webRoot,
	})

	// 1. 无凭据访问原图与缩略图 → 401 JSON 错误，绝不返回 200 或 SPA HTML。
	for _, target := range []string{"/images/2026/08/24/a.png", "/image-thumbnails/2026/08/24/a.png"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s expected 401, got %d body=%s", target, rec.Code, rec.Body.String())
		}
		var errPayload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &errPayload); err != nil || errPayload["detail"] == nil {
			t.Fatalf("unauthenticated %s invalid JSON detail: %s", target, rec.Body.String())
		}
	}

	// 管理员明文密码 Bearer 与已停用 API Key → 401。
	for _, badBearer := range []string{adminPass, disabledSecret, "sk-unknown"} {
		req := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/a.png", nil)
		req.Header.Set("Authorization", "Bearer "+badBearer)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("bad bearer (len=%d) expected 401, got %d", len(badBearer), rec.Code)
		}
	}

	// 2. 有效管理员会话 Cookie → 200（可读 key-a 的 a.png、无 key 归属的 b.png 及缩略图，且支持 Range/HEAD；.mp4 仍 404）。
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/images/2026/08/24/a.png", "fake-png-bytes"},
		{"/images/2026/08/24/b.png", "fake-b-png-bytes"},
		{"/image-thumbnails/2026/08/24/a.png", "fake-thumb-png"},
	} {
		req := newAdminAuthedRequest(t, handler, adminPass, http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != tc.want {
			t.Fatalf("admin cookie GET %s = %d body=%q", tc.path, rec.Code, rec.Body.String())
		}
	}

	adminMP4Req := newAdminAuthedRequest(t, handler, adminPass, http.MethodGet, "/images/2026/08/24/clip.mp4", nil)
	adminMP4Rec := httptest.NewRecorder()
	handler.ServeHTTP(adminMP4Rec, adminMP4Req)
	if adminMP4Rec.Code != http.StatusNotFound {
		t.Fatalf("admin cookie GET .mp4 must return 404, got %d", adminMP4Rec.Code)
	}

	// 3. 归属匹配的 Key A → 200（原图与缩略图均可读取），但读取无归属的 b.png 返回 404。
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/images/2026/08/24/a.png", "fake-png-bytes"},
		{"/image-thumbnails/2026/08/24/a.png", "fake-thumb-png"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+keyASecret)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != tc.want {
			t.Fatalf("owner Key A GET %s = %d body=%q", tc.path, rec.Code, rec.Body.String())
		}
	}

	keyAOnAdminImg := httptest.NewRequest(http.MethodGet, "/images/2026/08/24/b.png", nil)
	keyAOnAdminImg.Header.Set("Authorization", "Bearer "+keyASecret)
	keyAOnAdminRec := httptest.NewRecorder()
	handler.ServeHTTP(keyAOnAdminRec, keyAOnAdminImg)
	if keyAOnAdminRec.Code != http.StatusNotFound {
		t.Fatalf("Key A reading unowned b.png must return 404, got %d", keyAOnAdminRec.Code)
	}

	// 4. 非归属的 Key B 读取 Key A 的原图与缩略图 → 一律 404！
	for _, target := range []string{"/images/2026/08/24/a.png", "/image-thumbnails/2026/08/24/a.png"} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Authorization", "Bearer "+keyBSecret)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("non-owner Key B GET %s must return 404, got %d body=%s", target, rec.Code, rec.Body.String())
		}
	}

	// 5. OPTIONS 预检返回 204，POST 返回 405。
	optRec := httptest.NewRecorder()
	handler.ServeHTTP(optRec, httptest.NewRequest(http.MethodOptions, "/images/2026/08/24/a.png", nil))
	if optRec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS status = %d", optRec.Code)
	}
	postRec := httptest.NewRecorder()
	handler.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, "/images/2026/08/24/a.png", nil))
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d", postRec.Code)
	}
}

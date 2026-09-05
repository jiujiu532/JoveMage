package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
)

type galleryHTTPFlags map[string]bool

func (f galleryHTTPFlags) DomainEnabled(domain string) bool { return f[domain] }

func activeGalleryHTTPControl(t *testing.T) *control.Manager {
	t.Helper()
	mgr := control.NewManager([]string{control.DomainGallery}, galleryHTTPFlags{control.DomainGallery: true})
	if err := control.NewController(mgr, nil).Switch(control.DomainGallery, "snap-http-c4", "operator"); err != nil {
		t.Fatal(err)
	}
	persistOwnerAfterSwitch(t, mgr, control.DomainGallery)
	return mgr
}

func galleryWriteHTTPFixture(t *testing.T, active bool) (http.Handler, *media.JSONTagStore, string) {
	t.Helper()
	dir := t.TempDir()
	catalogPath := filepath.Join(dir, "image_index.json")
	tagsPath := filepath.Join(dir, "image_tags.json")
	if err := os.WriteFile(catalogPath, []byte(`{"items":{"2026/08/24/a.png":{"path":"2026/08/24/a.png","local":true},"2026/08/24/b.png":{"path":"2026/08/24/b.png","local":true},"2026/08/24/remote.png":{"path":"2026/08/24/remote.png","local":false,"webdav":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tagsPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	catalog, err := media.OpenJSONCatalog(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := media.OpenJSONTagStore(tagsPath)
	if err != nil {
		t.Fatal(err)
	}
	flags := galleryHTTPFlags{control.DomainGallery: active}
	mgr := control.NewManager([]string{control.DomainGallery}, flags)
	if active {
		if err := control.NewController(mgr, nil).Switch(control.DomainGallery, "snap-http-c4", "operator"); err != nil {
			t.Fatal(err)
		}
		persistOwnerAfterSwitch(t, mgr, control.DomainGallery)
	}
	domain := media.NewGalleryDomain(mgr, tagsPath, catalog)
	domain.SetReadTagStore(tags)
	store, err := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(Options{
		Config:      store,
		Logger:      observability.NewLogger(nil),
		Storage:     storage.Memory{},
		Media:       &media.Gallery{Catalog: catalog, Tags: tags},
		Control:     mgr,
		GalleryTags: domain,
	})
	return server.Handler(), tags, tagsPath
}

func doGalleryWrite(t *testing.T, handler http.Handler, method, path, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == "" {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, path, reader)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeGalleryMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %d body=%q: %v", rec.Code, rec.Body.String(), err)
	}
	return payload
}

func TestGalleryTagsPostOldVueBodyAndImmediateRead(t *testing.T) {
	handler, tags, tagsPath := galleryWriteHTTPFixture(t, true)
	rec := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", `{"path":"2026/08/24/a.png","tags":[" keep ","keep","绘画",""]}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeGalleryMap(t, rec)
	if payload["ok"] != true || payload["generation"] != float64(1) || payload["idempotent"] != false {
		t.Fatalf("unexpected payload: %#v", payload)
	}
	gotTags, ok := payload["tags"].([]any)
	if !ok || len(gotTags) != 2 || gotTags[0] != "keep" || gotTags[1] != "绘画" {
		t.Fatalf("normalized tags=%#v", payload["tags"])
	}
	if got := tags.Get("2026/08/24/a.png"); len(got) != 2 || got[1] != "绘画" {
		t.Fatalf("read cache not refreshed: %#v", got)
	}
	raw, err := os.ReadFile(tagsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("绘画")) || bytes.Contains(raw, []byte("expected_generation")) {
		t.Fatalf("unexpected persisted tags: %s", raw)
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/images/tags", nil)
	getReq.Header.Set("Authorization", "Bearer test-admin")
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), "绘画") {
		t.Fatalf("GET did not see committed tags: %d %s", getRec.Code, getRec.Body.String())
	}
}

func TestGalleryTagsPostNoopAndCommittedReplay(t *testing.T) {
	handler, _, tagsPath := galleryWriteHTTPFixture(t, true)
	body := `{"path":"2026/08/24/a.png","tags":["keep"],"idempotency_key":"idem-1"}`
	first := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", body, "test-admin")
	if first.Code != http.StatusOK {
		t.Fatalf("first=%d %s", first.Code, first.Body.String())
	}
	before, err := os.ReadFile(tagsPath)
	if err != nil {
		t.Fatal(err)
	}
	replay := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", body, "test-admin")
	payload := decodeGalleryMap(t, replay)
	if replay.Code != http.StatusOK || payload["idempotent"] != true || payload["generation"] != float64(1) {
		t.Fatalf("replay=%d %#v", replay.Code, payload)
	}
	after, err := os.ReadFile(tagsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("committed replay rewrote file")
	}

	noop := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", `{"path":"2026/08/24/a.png","tags":["keep"],"idempotency_key":"noop-key"}`, "test-admin")
	noopPayload := decodeGalleryMap(t, noop)
	if noop.Code != http.StatusOK || noopPayload["generation"] != float64(1) || noopPayload["idempotent"] != false {
		t.Fatalf("noop=%d %#v", noop.Code, noopPayload)
	}
	conflict := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", `{"path":"2026/08/24/a.png","tags":["other"],"idempotency_key":"idem-1"}`, "test-admin")
	if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "idempotency_conflict") {
		t.Fatalf("conflict=%d %s", conflict.Code, conflict.Body.String())
	}
}

func TestGalleryTagsHTTPBackupFailureIsCommittedDegraded(t *testing.T) {
	handler, _, tagsPath := galleryWriteHTTPFixture(t, true)
	if err := os.Remove(tagsPath + ".bak"); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(tagsPath+".bak", 0o755); err != nil {
		t.Fatal(err)
	}
	rec := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", `{"path":"2026/08/24/a.png","tags":["degraded"]}`, "test-admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeGalleryMap(t, rec)
	if payload["degraded"] != true || payload["generation"] != float64(1) {
		t.Fatalf("degraded response=%#v", payload)
	}
	if raw, err := os.ReadFile(tagsPath); err != nil || !bytes.Contains(raw, []byte("degraded")) {
		t.Fatalf("primary was not committed: err=%v body=%s", err, raw)
	}
}

func TestGalleryTagsDeleteAndNoop(t *testing.T) {
	handler, tags, _ := galleryWriteHTTPFixture(t, true)
	for _, rel := range []string{"2026/08/24/a.png", "2026/08/24/b.png"} {
		body := `{"path":"` + rel + `","tags":["drop","keep"]}`
		if rec := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", body, "test-admin"); rec.Code != http.StatusOK {
			t.Fatalf("seed %s: %d %s", rel, rec.Code, rec.Body.String())
		}
	}
	rec := doGalleryWrite(t, handler, http.MethodDelete, "/api/images/tags/drop", `{"expected_generation":2}`, "test-admin")
	payload := decodeGalleryMap(t, rec)
	if rec.Code != http.StatusOK || payload["removed_from"] != float64(2) || payload["generation"] != float64(3) {
		t.Fatalf("delete=%d %#v", rec.Code, payload)
	}
	if got := tags.Get("2026/08/24/a.png"); len(got) != 1 || got[0] != "keep" {
		t.Fatalf("kept tags=%#v", got)
	}
	noop := doGalleryWrite(t, handler, http.MethodDelete, "/api/images/tags/missing", "", "test-admin")
	noopPayload := decodeGalleryMap(t, noop)
	if noop.Code != http.StatusOK || noopPayload["removed_from"] != float64(0) || noopPayload["generation"] != float64(3) {
		t.Fatalf("delete noop=%d %#v", noop.Code, noopPayload)
	}
}

func TestGalleryTagsWriteAuthValidationAndMethodMatrix(t *testing.T) {
	handler, _, _ := galleryWriteHTTPFixture(t, true)
	valid := `{"path":"2026/08/24/a.png","tags":["x"]}`
	if rec := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", valid, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth=%d %s", rec.Code, rec.Body.String())
	}
	userStore := storage.Memory{AuthKeys: []map[string]any{{"id": "u1", "role": "user", "key_hash": auth.HashKey("sk-user"), "enabled": true}}}
	store, _ := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	userHandler := NewWithOptions(Options{Config: store, Storage: userStore, Control: activeGalleryHTTPControl(t)})
	if rec := doGalleryWrite(t, userHandler, http.MethodPost, "/api/images/tags", valid, "sk-user"); rec.Code != http.StatusForbidden {
		t.Fatalf("user=%d %s", rec.Code, rec.Body.String())
	}
	cases := []struct {
		body string
		code string
	}{
		{"{", "invalid_request"},
		{`[]`, "invalid_request"},
		{`{"path":1,"tags":[]}`, "invalid_request"},
		{`{"path":"2026/08/24/a.png","tags":[1]}`, "invalid_request"},
		{`{"path":"2026/08/24/a.png","tags":[],"expected_generation":1.5}`, "invalid_request"},
		{`{"path":"2026/08/24/a.png","tags":[],"idempotency_key":1}`, "invalid_request"},
		{`{"path":"2026/08/24/a.png","tags":[]} {}`, "invalid_request"},
	}
	for _, tc := range cases {
		rec := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", tc.body, "test-admin")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.code) {
			t.Fatalf("body=%q got=%d %s", tc.body, rec.Code, rec.Body.String())
		}
	}
	oversized := `{"path":"2026/08/24/a.png","tags":[]}` + strings.Repeat(" ", galleryWriteBodyLimit)
	if rec := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", oversized, "test-admin"); rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "request_too_large") {
		t.Fatalf("oversized=%d %s", rec.Code, rec.Body.String())
	}
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		rec := doGalleryWrite(t, handler, method, "/api/images/tags", valid, "test-admin")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /api/images/tags=%d %s", method, rec.Code, rec.Body.String())
		}
	}
	if rec := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags/x", "", "test-admin"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST wildcard=%d %s", rec.Code, rec.Body.String())
	}
	if rec := doGalleryWrite(t, handler, http.MethodDelete, "/api/images/tags/x", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("DELETE unauth=%d %s", rec.Code, rec.Body.String())
	}
	if rec := doGalleryWrite(t, userHandler, http.MethodDelete, "/api/images/tags/x", "", "sk-user"); rec.Code != http.StatusForbidden {
		t.Fatalf("DELETE user=%d %s", rec.Code, rec.Body.String())
	}
	if rec := doGalleryWrite(t, handler, http.MethodDelete, "/api/images/tags/%20", "", "test-admin"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "validation_error") {
		t.Fatalf("DELETE blank tag=%d %s", rec.Code, rec.Body.String())
	}
}

func TestGalleryTagsWriteOwnerPathAndConflictErrors(t *testing.T) {
	inactive, _, _ := galleryWriteHTTPFixture(t, false)
	rec := doGalleryWrite(t, inactive, http.MethodPost, "/api/images/tags", `{"path":"2026/08/24/a.png","tags":["x"]}`, "test-admin")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "write_not_enabled") {
		t.Fatalf("inactive=%d %s", rec.Code, rec.Body.String())
	}

	handler, _, _ := galleryWriteHTTPFixture(t, true)
	for _, path := range []string{"../../secret.png", "2026/08/24/missing.png", "2026/08/24/remote.png"} {
		body, _ := json.Marshal(map[string]any{"path": path, "tags": []string{"x"}})
		rec := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", string(body), "test-admin")
		want := http.StatusNotFound
		if strings.Contains(path, "..") {
			want = http.StatusBadRequest
		}
		if rec.Code != want {
			t.Fatalf("path=%s got=%d %s", path, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), filepath.Dir(filepath.Dir(path))) {
			t.Fatalf("response leaked path: %s", rec.Body.String())
		}
	}
	first := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", `{"path":"2026/08/24/a.png","tags":["x"]}`, "test-admin")
	if first.Code != http.StatusOK {
		t.Fatalf("first=%d %s", first.Code, first.Body.String())
	}
	stale := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", `{"path":"2026/08/24/a.png","tags":["y"],"expected_generation":0}`, "test-admin")
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), `"current_generation":1`) {
		t.Fatalf("stale=%d %s", stale.Code, stale.Body.String())
	}
}

type failingGalleryRepository struct{ err error }

func (r failingGalleryRepository) Generation() uint64 { return 0 }
func (r failingGalleryRepository) SetTags(_ context.Context, _ string, _ []string, _ media.GalleryWriteMeta, _ media.GalleryActor) (media.GalleryTagResult, error) {
	return media.GalleryTagResult{}, r.err
}
func (r failingGalleryRepository) DeleteTag(_ context.Context, _ string, _ media.GalleryWriteMeta, _ media.GalleryActor) (media.GalleryTagResult, error) {
	return media.GalleryTagResult{}, r.err
}

func TestGalleryTagsInternalErrorDoesNotEchoAbsolutePath(t *testing.T) {
	store, _ := config.LoadFromMap(map[string]any{"auth-key": "test-admin"}, nil)
	secretPath := filepath.Join(t.TempDir(), "secret-token.json")
	handler := NewWithOptions(Options{
		Config:      store,
		Control:     activeGalleryHTTPControl(t),
		GalleryTags: failingGalleryRepository{err: errors.New("failed at " + secretPath + " Authorization: Bearer sk-secret")},
	})
	rec := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", `{"path":"2026/08/24/a.png","tags":["x"]}`, "test-admin")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d %s", rec.Code, rec.Body.String())
	}
	for _, secret := range []string{secretPath, "sk-secret", "Authorization", "Bearer"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("response leaked %q: %s", secret, rec.Body.String())
		}
	}
}

// TestGalleryTagsStaleFenceReturnsSafeConflict 固化 C6 fence 的 HTTP 契约：外部改写
// image_tags.json 后下一次写返回 409 stale_gallery_tags，且响应体不泄漏文件路径、
// checksum、sidecar 状态或标签内容。
func TestGalleryTagsStaleFenceReturnsSafeConflict(t *testing.T) {
	handler, _, tagsPath := galleryWriteHTTPFixture(t, true)
	first := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", `{"path":"2026/08/24/a.png","tags":["keep"]}`, "test-admin")
	if first.Code != http.StatusOK {
		t.Fatalf("seed=%d %s", first.Code, first.Body.String())
	}
	// 模拟迁移窗内的外部 writer 改写主文件与备份。
	if err := os.WriteFile(tagsPath, []byte(`{"2026/08/24/a.png":["external"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tagsPath+".bak", []byte(`{"2026/08/24/a.png":["external"]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := doGalleryWrite(t, handler, http.MethodPost, "/api/images/tags", `{"path":"2026/08/24/a.png","tags":["go-wins"]}`, "test-admin")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeGalleryMap(t, rec)
	detail, ok := payload["detail"].(map[string]any)
	if !ok || detail["code"] != "stale_gallery_tags" {
		t.Fatalf("detail=%#v", payload)
	}
	body := rec.Body.String()
	for _, leak := range []string{tagsPath, "checksum", "generation.json", "external", "go-wins"} {
		if strings.Contains(body, leak) {
			t.Fatalf("response leaked %q: %s", leak, body)
		}
	}
	// 外部写不被覆盖。
	raw, err := os.ReadFile(tagsPath)
	if err != nil || !bytes.Contains(raw, []byte("external")) {
		t.Fatalf("external data was overwritten: err=%v body=%s", err, raw)
	}
}

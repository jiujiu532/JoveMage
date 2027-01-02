package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/storage"
)

type stubRemoteStorageClient struct {
	mu           sync.Mutex
	testCalled   int
	lastTestNode media.RemoteNode
	testResult   media.RemoteTestResult
	testErr      error
	getCalls     int
	objects      map[string][]byte
}

func (c *stubRemoteStorageClient) TestConnection(_ context.Context, node media.RemoteNode) (media.RemoteTestResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.testCalled++
	c.lastTestNode = node
	return c.testResult, c.testErr
}

func (c *stubRemoteStorageClient) Put(_ context.Context, _ media.RemoteNode, rel string, content []byte, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.objects == nil {
		c.objects = map[string][]byte{}
	}
	c.objects[rel] = append([]byte(nil), content...)
	return nil
}

func (c *stubRemoteStorageClient) Head(_ context.Context, _ media.RemoteNode, rel string) (media.RemoteObjectInfo, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.objects[rel]
	if !ok {
		return media.RemoteObjectInfo{}, false, nil
	}
	return media.RemoteObjectInfo{Size: int64(len(data)), ContentType: "image/png"}, true, nil
}

func (c *stubRemoteStorageClient) Get(_ context.Context, _ media.RemoteNode, rel string, _ int64) ([]byte, media.RemoteObjectInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.getCalls++
	data, ok := c.objects[rel]
	if !ok {
		return nil, media.RemoteObjectInfo{}, media.ErrRemoteNotFound
	}
	return append([]byte(nil), data...), media.RemoteObjectInfo{
		Size:        int64(len(data)),
		ContentType: "image/png",
	}, nil
}

func (c *stubRemoteStorageClient) VerifyIntegrity(_ context.Context, _ media.RemoteNode, rel string, _ int64, _ string) (media.RemoteVerifyResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.objects[rel]
	if !ok {
		return media.RemoteVerifyResult{Exists: false}, nil
	}
	return media.RemoteVerifyResult{Exists: true, Matched: true, ActualSize: int64(len(data))}, nil
}

func (c *stubRemoteStorageClient) Delete(_ context.Context, _ media.RemoteNode, rel string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, existed := c.objects[rel]
	delete(c.objects, rel)
	return existed, nil
}

func (c *stubRemoteStorageClient) getCallCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.getCalls
}

type stubMediaSyncController struct {
	mu          sync.Mutex
	resumed     []string
	retriedJobs []string
	retriedRels []string
	retriedAll  int
}

func (m *stubMediaSyncController) StartHistorySync(_ context.Context, nodeID string) (media.HistorySyncResult, error) {
	if nodeID == "disabled_node" {
		return media.HistorySyncResult{}, media.ErrRemoteNodeDisabled
	}
	return media.HistorySyncResult{
		BatchID:          "batch_stub_1",
		NodeID:           nodeID,
		Scanned:          6,
		Enqueued:         2,
		SkippedOtherNode: 3,
	}, nil
}

func (m *stubMediaSyncController) GetSyncStatus(_ context.Context, batchID string) (media.MediaSyncStatusSummary, error) {
	return media.MediaSyncStatusSummary{
		Pending: 1,
		Failed:  1,
		Batch:   &media.MediaSyncBatchSummary{BatchID: batchID, Total: 2, Pending: 1, Failed: 1},
	}, nil
}

func (m *stubMediaSyncController) ListSyncJobs(_ context.Context, filter media.SyncJobsFilter) (media.SyncJobsPage, error) {
	page := filter.Page
	if page < 1 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize <= 0 {
		pageSize = media.DefaultSyncJobsPageSize
	}
	return media.SyncJobsPage{
		Items:    []media.SyncJobItem{},
		Total:    0,
		Page:     page,
		PageSize: pageSize,
		HasMore:  false,
		Summary:  media.SyncJobsSummary{},
		Batches:  []media.SyncJobBatchSummary{},
	}, nil
}

func (m *stubMediaSyncController) RetryFailedJobs(_ context.Context, jobIDs []string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(jobIDs) == 0 {
		m.retriedAll++
		return 4, nil
	}
	m.retriedJobs = append([]string(nil), jobIDs...)
	return int64(len(jobIDs)), nil
}

func (m *stubMediaSyncController) RetryFailedByRels(_ context.Context, rels []string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retriedRels = append([]string(nil), rels...)
	return int64(len(rels)), nil
}

func (m *stubMediaSyncController) ResumePausedJobsForNode(_ context.Context, nodeID string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resumed = append(m.resumed, nodeID)
	return 1, nil
}

func (m *stubMediaSyncController) ReconcileRemoteReplicas(_ context.Context, _ string) (media.RemoteReconcileResult, error) {
	return media.RemoteReconcileResult{Scanned: 1, Verified: 1}, nil
}

type stubRetentionController struct {
	runs int
}

func (r *stubRetentionController) RunOnce(_ context.Context) (media.RetentionRunReport, error) {
	r.runs++
	return media.RetentionRunReport{
		Local:      media.LocalRetentionReport{Removed: 1},
		Remote:     media.RemoteRetentionReport{Removed: 2},
		Thumbnails: media.ThumbnailCleanupResult{Removed: 3},
	}, nil
}

func makeP4HTTPTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 128, 96))
	c := color.RGBA{R: 50, G: 160, B: 230, A: 255}
	for y := 0; y < 96; y++ {
		for x := 0; x < 128; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestP4HTTP_StorageSyncAuthCSRFMaintenanceAndSecretSanitization(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	adminPass := "p4-http-admin-secret"
	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		config.InstanceIDKey:        "inst_httpapi_p4_test",
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: hash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
		"image_storage": map[string]any{
			"enabled":         true,
			"mode":            "both",
			"default_node_id": "node_a",
			"nodes": []any{
				map[string]any{
					"id":        "node_a",
					"name":      "Node A",
					"url":       "https://dav-secret-host.internal/webdav",
					"root_path": "jovemage",
					"username":  "dav_user",
					"password":  "UltraSecretDavPass987!",
					"enabled":   false,
				},
			},
		},
		"log_levels": []string{"info", "error"},
	}); err != nil {
		t.Fatal(err)
	}
	cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	sqlStore := openP3TestSQLStore(t)
	keyRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         sqlStore,
		Registry:      channels.Default(),
		IsAdminSecret: cfgStore.VerifyAdminPassword,
	})
	ownerRes, err := keyRepo.Create(ctx, auth.APIKeyCreate{Name: "p4-owner"}, auth.DomainWriteMeta{}, auth.Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	ownerKey := ownerRes.RawKey
	ownerID, _ := ownerRes.Item["id"].(string)
	otherRes, err := keyRepo.Create(ctx, auth.APIKeyCreate{Name: "p4-other"}, auth.DomainWriteMeta{}, auth.Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	otherKey := otherRes.RawKey

	pngBytes := makeP4HTTPTestPNG(t)
	rel := "2026-12-27/p4_http_remote.png"
	remoteStub := &stubRemoteStorageClient{
		testResult: media.RemoteTestResult{OK: true, StatusCode: 207, RootExists: true, LatencyMs: 12},
		objects:    map[string][]byte{rel: pngBytes},
	}
	syncStub := &stubMediaSyncController{}
	retStub := &stubRetentionController{}

	blobs, err := media.NewLocalBlobStore(filepath.Join(dir, "images"))
	if err != nil {
		t.Fatal(err)
	}
	staging, err := media.NewLocalBlobStore(filepath.Join(dir, "staging"))
	if err != nil {
		t.Fatal(err)
	}
	thumbs, err := media.NewThumbnailCache(filepath.Join(dir, "thumbs"), media.ThumbnailCacheOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sqlCatalog, err := media.NewSQLCatalog(sqlStore)
	if err != nil {
		t.Fatal(err)
	}
	replicaMgr, err := media.NewReplicaManager(media.ReplicaManagerConfig{
		SQLStore:      sqlStore,
		Catalog:       sqlCatalog,
		Blobs:         blobs,
		Staging:       staging,
		Thumbnails:    thumbs,
		Remote:        remoteStub,
		StorageConfig: cfgStore.ImageStorageConfig,
	})
	if err != nil {
		t.Fatal(err)
	}
	gallery := media.Gallery{
		Catalog:  sqlCatalog,
		Blobs:    blobs,
		Replicas: replicaMgr,
	}

	// 写入一条位于 node_a 的远端图库索引（本地无副本，用于测试权限隔离、CORP、缩略图与节点引用 409）。
	if err := sqlStore.DB().Create(&storage.GalleryItemRow{
		RelHash:          storage.HashKeySHA256(rel),
		Rel:              rel,
		Filename:         "p4_http_remote.png",
		OwnerKeyID:       ownerID,
		ChannelID:        "chatgpt",
		Model:            "gpt-image-2.6",
		SizeBytes:        int64(len(pngBytes)),
		MTimeS:           1735257600,
		StorageMode:      "webdav",
		LocalAvailable:   false,
		WebDAVAvailable:  true,
		WebDAVNodeID:     "node_a",
		RemoteObjectPath: rel,
		ReplicaStatus:    media.ReplicaStatusSynced,
	}).Error; err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Options{
		Config:         cfgStore,
		Storage:        sqlStore,
		Keys:           keyRepo,
		Media:          &gallery,
		MediaSync:      syncStub,
		MediaRetention: retStub,
		RemoteStorage:  remoteStub,
	})
	handler := srv.Handler()

	// 1. 匿名与外部 API Key 访问 5 个 P4 管理端路由一律 401，绝不可越权。
	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/storage/webdav/test", `{"node_id":"node_a"}`},
		{http.MethodGet, "/api/images/sync/status", ""},
		{http.MethodPost, "/api/images/sync/history", `{"node_id":"node_a"}`},
		{http.MethodPost, "/api/images/sync/retry", `{"rels":["2026-12-27/a.png"]}`},
		{http.MethodPost, "/api/images/retention/run", `{}`},
	}
	for _, rt := range routes {
		reqAnon := httptest.NewRequest(rt.method, "http://console.test"+rt.path, strings.NewReader(rt.body))
		recAnon := httptest.NewRecorder()
		handler.ServeHTTP(recAnon, reqAnon)
		if recAnon.Code != http.StatusUnauthorized {
			t.Fatalf("anon %s %s = %d, want 401", rt.method, rt.path, recAnon.Code)
		}

		reqKey := httptest.NewRequest(rt.method, "http://console.test"+rt.path, strings.NewReader(rt.body))
		reqKey.Header.Set("Authorization", "Bearer "+ownerKey)
		recKey := httptest.NewRecorder()
		handler.ServeHTTP(recKey, reqKey)
		if recKey.Code != http.StatusUnauthorized {
			t.Fatalf("api_key %s %s = %d, want 401", rt.method, rt.path, recKey.Code)
		}
	}

	// 2. 管理员写接口缺少 CSRF 或跨源 Origin 一律 403。
	adminCookie, adminCSRF := loginAdminTestSession(t, handler, adminPass)
	for _, rt := range routes {
		if rt.method != http.MethodPost {
			continue
		}
		reqNoCSRF := httptest.NewRequest(rt.method, "http://console.test"+rt.path, strings.NewReader(rt.body))
		reqNoCSRF.AddCookie(adminCookie)
		reqNoCSRF.Header.Set("Origin", "http://console.test")
		recNoCSRF := httptest.NewRecorder()
		handler.ServeHTTP(recNoCSRF, reqNoCSRF)
		if recNoCSRF.Code != http.StatusForbidden {
			t.Fatalf("no-csrf %s %s = %d, want 403", rt.method, rt.path, recNoCSRF.Code)
		}

		reqEvilOrigin := httptest.NewRequest(rt.method, "http://console.test"+rt.path, strings.NewReader(rt.body))
		reqEvilOrigin.AddCookie(adminCookie)
		reqEvilOrigin.Header.Set("X-CSRF-Token", adminCSRF)
		reqEvilOrigin.Header.Set("Origin", "http://evil.attacker")
		recEvilOrigin := httptest.NewRecorder()
		handler.ServeHTTP(recEvilOrigin, reqEvilOrigin)
		if recEvilOrigin.Code != http.StatusForbidden {
			t.Fatalf("cross-origin %s %s = %d, want 403", rt.method, rt.path, recEvilOrigin.Code)
		}
	}

	adminCall := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://console.test"+path, strings.NewReader(body))
		req.AddCookie(adminCookie)
		req.Header.Set("Origin", "http://console.test")
		if method == http.MethodPost {
			req.Header.Set("X-CSRF-Token", adminCSRF)
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 3. 维护模式（恢复锁定）期间全部 5 个新路由均须返回 503 maintenance_mode。
	sqlStore.SetMaintenance(true, "restore_in_progress")
	for _, rt := range routes {
		rec := adminCall(rt.method, rt.path, rt.body)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "maintenance_mode") {
			t.Fatalf("maintenance mode %s %s = %d %s, want 503 maintenance_mode", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
	sqlStore.SetMaintenance(false, "")

	// 4. POST /api/storage/webdav/test：参数校验、已存密码内存复用（绝不回显）、上游错误严格脱敏。
	if rec := adminCall(http.MethodPost, "/api/storage/webdav/test", `{"url":"https://user:pass@dav.test/root"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("embedded userinfo url = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := adminCall(http.MethodPost, "/api/storage/webdav/test", `{"url":"https://dav.test","root_path":"a/../b"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("traversal root_path = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := adminCall(http.MethodPost, "/api/storage/webdav/test", `{"node_id":"node_a"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("saved node test = %d %s", rec.Code, rec.Body.String())
	}
	if remoteStub.lastTestNode.Password != "UltraSecretDavPass987!" {
		t.Fatalf("expected saved password loaded in memory for test, got len=%d", len(remoteStub.lastTestNode.Password))
	}
	remoteStub.testErr = errors.New("dial https://dav-secret-host.internal/webdav failed with Authorization: Basic ZGF2OnBhc3M= UltraSecretDavPass987!")
	errRec := adminCall(http.MethodPost, "/api/storage/webdav/test", `{"node_id":"node_a"}`)
	if errRec.Code != http.StatusOK || !strings.Contains(errRec.Body.String(), `"ok":false`) {
		t.Fatalf("failed webdav test = %d %s", errRec.Code, errRec.Body.String())
	}
	for _, secret := range []string{"UltraSecretDavPass987!", "dav-secret-host.internal", "ZGF2OnBhc3M="} {
		if strings.Contains(errRec.Body.String(), secret) {
			t.Fatalf("webdav test error response leaked secret %q: %s", secret, errRec.Body.String())
		}
	}
	remoteStub.testErr = nil

	// 5. retry 路由分发（rels / job_ids / 全量）与 retention/run、sync/status（GET/HEAD）。
	if rec := adminCall(http.MethodPost, "/api/images/sync/retry", `{"rels":["2026-12-27/r1.png","2026-12-27/r2.png"]}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"retried":2`) {
		t.Fatalf("retry by rels = %d %s", rec.Code, rec.Body.String())
	}
	if len(syncStub.retriedRels) != 2 {
		t.Fatalf("expected 2 rels dispatched, got %v", syncStub.retriedRels)
	}
	if rec := adminCall(http.MethodPost, "/api/images/sync/retry", `{"job_ids":["j1"]}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"retried":1`) {
		t.Fatalf("retry by job_ids = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminCall(http.MethodPost, "/api/images/sync/retry", `{}`); rec.Code != http.StatusOK || syncStub.retriedAll != 1 {
		t.Fatalf("retry all = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminCall(http.MethodPost, "/api/images/retention/run", `{}`); rec.Code != http.StatusOK || retStub.runs != 1 {
		t.Fatalf("retention run = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminCall(http.MethodHead, "/api/images/sync/status?batch_id=b1", ""); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD sync status = %d bodyLen=%d", rec.Code, rec.Body.Len())
	}

	// 6. POST /api/settings：删除被引用的 node_a 返回 409 node_in_use；重新启用 node_a 自动唤醒暂停任务。
	if rec := adminCall(http.MethodPost, "/api/settings", `{"image_storage":{"enabled":false,"mode":"local","nodes":[]}}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "node_in_use") {
		t.Fatalf("delete referenced node_a = %d %s, want 409 node_in_use", rec.Code, rec.Body.String())
	}
	if rec := adminCall(http.MethodPost, "/api/settings", `{"image_storage":{"enabled":true,"mode":"both","default_node_id":"node_a","nodes":[{"id":"node_a","name":"Node A","url":"https://dav-secret-host.internal/webdav","root_path":"jovemage","username":"dav_user","has_password":true,"enabled":true}]}}`); rec.Code != http.StatusOK {
		t.Fatalf("re-enable node_a = %d %s", rec.Code, rec.Body.String())
	}
	if len(syncStub.resumed) != 1 || syncStub.resumed[0] != "node_a" {
		t.Fatalf("expected ResumePausedJobsForNode(node_a), got %v", syncStub.resumed)
	}

	// 7. /images/* 与 /image-thumbnails/* 经 ReplicaManager：
	//    - 非拥有者 API Key 返回 404 且 0 远端 WebDAV GET；
	//    - 拥有者 API Key 返回 200 + ACAO:*；
	//    - 同源管理员 Cookie 返回 200 + CORP: same-origin 且无 ACAO 头；
	//    - 非法路径返回无 CORS 头 JSON 404。
	getsBeforeOther := remoteStub.getCallCount()
	otherReq := httptest.NewRequest(http.MethodGet, "http://console.test/images/"+rel, nil)
	otherReq.Header.Set("Authorization", "Bearer "+otherKey)
	otherRec := httptest.NewRecorder()
	handler.ServeHTTP(otherRec, otherReq)
	if otherRec.Code != http.StatusNotFound || remoteStub.getCallCount() != getsBeforeOther {
		t.Fatalf("non-owner image read = %d gets=%d/%d, want 404 and 0 remote GET", otherRec.Code, remoteStub.getCallCount(), getsBeforeOther)
	}

	ownerReq := httptest.NewRequest(http.MethodGet, "http://console.test/images/"+rel, nil)
	ownerReq.Header.Set("Authorization", "Bearer "+ownerKey)
	ownerRec := httptest.NewRecorder()
	handler.ServeHTTP(ownerRec, ownerReq)
	if ownerRec.Code != http.StatusOK || ownerRec.Header().Get("Access-Control-Allow-Origin") != "*" || !bytes.Equal(ownerRec.Body.Bytes(), pngBytes) {
		t.Fatalf("owner image read = %d acao=%q len=%d", ownerRec.Code, ownerRec.Header().Get("Access-Control-Allow-Origin"), ownerRec.Body.Len())
	}

	adminImgRec := adminCall(http.MethodGet, "/images/"+rel, "")
	if adminImgRec.Code != http.StatusOK || adminImgRec.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" || adminImgRec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("admin same-origin image read = %d corp=%q acao=%q",
			adminImgRec.Code, adminImgRec.Header().Get("Cross-Origin-Resource-Policy"), adminImgRec.Header().Get("Access-Control-Allow-Origin"))
	}

	adminThumbRec := adminCall(http.MethodGet, "/image-thumbnails/"+rel, "")
	if adminThumbRec.Code != http.StatusOK || adminThumbRec.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" || adminThumbRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("admin thumbnail read = %d corp=%q ctype=%q",
			adminThumbRec.Code, adminThumbRec.Header().Get("Cross-Origin-Resource-Policy"), adminThumbRec.Header().Get("Content-Type"))
	}

	for _, badPath := range []string{"/images/", "/images/../secret.png", "/images/foo.txt", "/image-thumbnails/"} {
		badReq := httptest.NewRequest(http.MethodGet, "http://console.test"+badPath, nil)
		badReq.Header.Set("Authorization", "Bearer "+ownerKey)
		badRec := httptest.NewRecorder()
		handler.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusNotFound || badRec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("bad media path %q = %d acao=%q, want 404 with no CORS", badPath, badRec.Code, badRec.Header().Get("Access-Control-Allow-Origin"))
		}
	}
}

func TestP4HTTP_F01CrossOriginSecretGuard_F11PublicBaseURL_F12Projections(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	adminPass := "p4-f01-admin-secret"
	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		config.InstanceIDKey:        "inst_httpapi_p4_f01",
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: hash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
		"base_url":                  "https://fallback.example.test",
		"image_storage": map[string]any{
			"enabled":         true,
			"mode":            "both",
			"default_node_id": "node_ok",
			"public_base_url": "https://cdn.jovemage.test/pub/",
			"nodes": []any{
				map[string]any{
					"id":        "node_ok",
					"name":      "Enabled Node",
					"url":       "https://DAV.Origin-Safe.Internal/webdav",
					"root_path": "jovemage/images",
					"username":  "saved_user",
					"password":  "SavedSecretPass!999",
					"enabled":   true,
				},
				map[string]any{
					"id":        "node_off",
					"name":      "Disabled Node",
					"url":       "https://disabled.origin.internal/webdav",
					"root_path": "jovemage/images",
					"username":  "off_user",
					"password":  "OffPass!888",
					"enabled":   false,
				},
			},
		},
		"log_levels": []string{"info", "error"},
	}); err != nil {
		t.Fatal(err)
	}
	cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	sqlStore := openP3TestSQLStore(t)
	sqlCatalog, err := media.NewSQLCatalog(sqlStore)
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := media.NewLocalBlobStore(filepath.Join(dir, "images"))
	if err != nil {
		t.Fatal(err)
	}
	staging, err := media.NewLocalBlobStore(filepath.Join(dir, "staging"))
	if err != nil {
		t.Fatal(err)
	}
	thumbs, err := media.NewThumbnailCache(filepath.Join(dir, "thumbs"), media.ThumbnailCacheOptions{})
	if err != nil {
		t.Fatal(err)
	}
	remoteStub := &stubRemoteStorageClient{
		testResult: media.RemoteTestResult{OK: true, StatusCode: 207, RootExists: true, LatencyMs: 5},
	}
	replicaMgr, err := media.NewReplicaManager(media.ReplicaManagerConfig{
		SQLStore:      sqlStore,
		Catalog:       sqlCatalog,
		Blobs:         blobs,
		Staging:       staging,
		Thumbnails:    thumbs,
		Remote:        remoteStub,
		StorageConfig: cfgStore.ImageStorageConfig,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 插入四条图库记录：启用节点、禁用节点、已删除/未知节点、纯本地无节点。
	seedRows := []storage.GalleryItemRow{
		{
			RelHash: storage.HashKeySHA256("2026/12/27/enabled.png"), Rel: "2026/12/27/enabled.png",
			Filename: "enabled.png", DateStr: "2026-12-27", SizeBytes: 100, MTimeS: 1735257604,
			StorageMode: "webdav", WebDAVAvailable: true, WebDAVNodeID: "node_ok", ReplicaStatus: media.ReplicaStatusSynced,
		},
		{
			RelHash: storage.HashKeySHA256("2026/12/27/disabled.png"), Rel: "2026/12/27/disabled.png",
			Filename: "disabled.png", DateStr: "2026-12-27", SizeBytes: 100, MTimeS: 1735257603,
			StorageMode: "webdav", WebDAVAvailable: true, WebDAVNodeID: "node_off", ReplicaStatus: media.ReplicaStatusSynced,
		},
		{
			RelHash: storage.HashKeySHA256("2026/12/27/orphan.png"), Rel: "2026/12/27/orphan.png",
			Filename: "orphan.png", DateStr: "2026-12-27", SizeBytes: 100, MTimeS: 1735257602,
			StorageMode: "webdav", WebDAVAvailable: true, WebDAVNodeID: "node_removed", ReplicaStatus: media.ReplicaStatusSynced,
		},
		{
			RelHash: storage.HashKeySHA256("2026/12/27/local.png"), Rel: "2026/12/27/local.png",
			Filename: "local.png", DateStr: "2026-12-27", SizeBytes: 100, MTimeS: 1735257601,
			StorageMode: "local", LocalAvailable: true, ReplicaStatus: media.ReplicaStatusAvailable,
		},
	}
	for i := range seedRows {
		if err := sqlStore.DB().Create(&seedRows[i]).Error; err != nil {
			t.Fatalf("seed row %d: %v", i, err)
		}
	}

	syncStub := &stubMediaSyncController{}
	gallery := media.Gallery{Catalog: sqlCatalog, Blobs: blobs, Replicas: replicaMgr}
	srv := NewServer(Options{
		Config:        cfgStore,
		Storage:       sqlStore,
		Media:         &gallery,
		MediaSync:     syncStub,
		RemoteStorage: remoteStub,
	})
	handler := srv.Handler()
	adminCookie, adminCSRF := loginAdminTestSession(t, handler, adminPass)
	adminCall := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://console.test"+target, strings.NewReader(body))
		req.AddCookie(adminCookie)
		req.Header.Set("Origin", "http://console.test")
		if method == http.MethodPost {
			req.Header.Set("X-CSRF-Token", adminCSRF)
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. F-01：跨源改 URL（不同主机 / 降级 http / 不同端口）且未提供新明文密码（空串 / 哨兵 / [REDACTED]）一律 400 且 0 出站！
	crossOriginCases := []struct {
		name string
		body string
	}{
		{"different host blank pass", `{"node_id":"node_ok","url":"https://evil.attacker/webdav","password":""}`},
		{"different host sentinel pass", `{"node_id":"node_ok","url":"https://evil.attacker/webdav","password":"********"}`},
		{"different host redacted pass", `{"node_id":"node_ok","url":"https://evil.attacker/webdav","password":"[REDACTED]"}`},
		{"downgrade scheme http", `{"node_id":"node_ok","url":"http://dav.origin-safe.internal/webdav"}`},
		{"different port 8443", `{"node_id":"node_ok","url":"https://dav.origin-safe.internal:8443/webdav"}`},
	}
	for _, tc := range crossOriginCases {
		beforeCalls := remoteStub.testCalled
		rec := adminCall(http.MethodPost, "/api/storage/webdav/test", tc.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "validation_error") || !strings.Contains(rec.Body.String(), "重新输入 WebDAV 密码") {
			t.Fatalf("F-01 %s = %d %s, want 400 validation_error", tc.name, rec.Code, rec.Body.String())
		}
		if remoteStub.testCalled != beforeCalls {
			t.Fatalf("F-01 %s triggered outbound call! before=%d after=%d", tc.name, beforeCalls, remoteStub.testCalled)
		}
	}

	// 2. F-01：严格同源（大小写主机名 + 显式默认端口 443 + 子路径）留空/哨兵密码时允许复用已保存密码。
	beforeCalls := remoteStub.testCalled
	recSameOrigin := adminCall(http.MethodPost, "/api/storage/webdav/test", `{"node_id":"node_ok","url":"https://dav.origin-safe.internal:443/webdav/sub","password":"********"}`)
	if recSameOrigin.Code != http.StatusOK || !strings.Contains(recSameOrigin.Body.String(), `"ok":true`) {
		t.Fatalf("same-origin test failed = %d %s", recSameOrigin.Code, recSameOrigin.Body.String())
	}
	if remoteStub.testCalled != beforeCalls+1 || remoteStub.lastTestNode.Password != "SavedSecretPass!999" || remoteStub.lastTestNode.Username != "saved_user" {
		t.Fatalf("same-origin test did not reuse saved credentials: calls=%d node=%+v", remoteStub.testCalled, remoteStub.lastTestNode)
	}

	// 3. F-01：跨源改 URL 但显式提供明文新密码时放行，且绝不借用旧密码或旧用户名；空 root_path 默认填充 config.DefaultWebDAVRootPath。
	recNewPass := adminCall(http.MethodPost, "/api/storage/webdav/test", `{"node_id":"node_ok","url":"https://new-dav.example.test/dav","username":"new_user","password":"ExplicitNewPass#1"}`)
	if recNewPass.Code != http.StatusOK || !strings.Contains(recNewPass.Body.String(), `"ok":true`) {
		t.Fatalf("cross-origin explicit password test failed = %d %s", recNewPass.Code, recNewPass.Body.String())
	}
	if remoteStub.lastTestNode.Password != "ExplicitNewPass#1" || remoteStub.lastTestNode.Username != "new_user" || remoteStub.lastTestNode.RootPath != config.DefaultWebDAVRootPath {
		t.Fatalf("cross-origin explicit test node mismatch: %+v", remoteStub.lastTestNode)
	}

	// 4. A-W9：非法 root_path（反斜杠、编码穿越、?/#）与非法 URL（空 hostname、路径含 ../%2f/%5c）必须 400 且 0 出站。
	badInputBodies := []string{
		`{"url":"https://dav.example.test/dav","root_path":"a\\b","password":"p"}`,
		`{"url":"https://dav.example.test/dav","root_path":"a/%2f/b","password":"p"}`,
		`{"url":"https://dav.example.test/dav","root_path":"a/%5c/b","password":"p"}`,
		`{"url":"https://dav.example.test/dav","root_path":"a/%2e%2e/b","password":"p"}`,
		`{"url":"https://dav.example.test/dav","root_path":"a?x=1","password":"p"}`,
		`{"url":"https://dav.example.test/dav","root_path":"a#frag","password":"p"}`,
		`{"url":"https://:8443/dav","password":"p"}`,
		`{"url":"https://dav.example.test/a/../b","password":"p"}`,
		`{"url":"https://dav.example.test/a/%2f/b","password":"p"}`,
		`{"url":"https://dav.example.test/a/%5c/b","password":"p"}`,
	}
	for _, body := range badInputBodies {
		before := remoteStub.testCalled
		rec := adminCall(http.MethodPost, "/api/storage/webdav/test", body)
		if rec.Code != http.StatusBadRequest || remoteStub.testCalled != before {
			t.Fatalf("bad input %s = %d calls=%d/%d, want 400 & 0 outbound", body, rec.Code, remoteStub.testCalled, before)
		}
	}

	// 5. F-11d/e + F-12：GET /api/images 验证 default retention_days=15、public_base_url 优先于 base_url、
	//    webdav_node_disabled 在 items 与 groups 中均准确投影且 0 远端 I/O。
	getsBeforeList := remoteStub.getCallCount()
	listRec := adminCall(http.MethodGet, "/api/images?limit=20", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/images = %d %s", listRec.Code, listRec.Body.String())
	}
	if remoteStub.getCallCount() != getsBeforeList {
		t.Fatalf("GET /api/images must perform 0 remote I/O, got %d", remoteStub.getCallCount()-getsBeforeList)
	}
	var listResp media.GalleryResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode /api/images: %v", err)
	}
	if listResp.RetentionDays != config.DefaultLocalRetentionDays {
		t.Fatalf("GET /api/images retention_days = %d, want %d", listResp.RetentionDays, config.DefaultLocalRetentionDays)
	}
	wantDisabled := map[string]bool{
		"2026/12/27/enabled.png":  false,
		"2026/12/27/disabled.png": true,
		"2026/12/27/orphan.png":   true,
		"2026/12/27/local.png":    false,
	}
	for _, item := range listResp.Items {
		if want, ok := wantDisabled[item.Rel]; ok && item.WebDAVNodeDisabled != want {
			t.Fatalf("item %s WebDAVNodeDisabled = %v, want %v", item.Rel, item.WebDAVNodeDisabled, want)
		}
		if !strings.HasPrefix(item.URL, "https://cdn.jovemage.test/pub/images/") {
			t.Fatalf("item %s URL did not use image_storage.public_base_url: %q", item.Rel, item.URL)
		}
		if strings.Contains(item.URL, "origin-safe.internal") {
			t.Fatalf("item %s URL leaked WebDAV host: %q", item.Rel, item.URL)
		}
	}
	for _, grp := range listResp.Groups {
		for _, item := range grp.Items {
			if want, ok := wantDisabled[item.Rel]; ok && item.WebDAVNodeDisabled != want {
				t.Fatalf("group item %s WebDAVNodeDisabled = %v, want %v", item.Rel, item.WebDAVNodeDisabled, want)
			}
		}
	}

	// 6. F-12d：POST /api/images/sync/history 返回 skipped_other_node。
	histRec := adminCall(http.MethodPost, "/api/images/sync/history", `{"node_id":"node_ok"}`)
	if histRec.Code != http.StatusOK || !strings.Contains(histRec.Body.String(), `"skipped_other_node":3`) {
		t.Fatalf("POST /api/images/sync/history = %d %s, want skipped_other_node:3", histRec.Code, histRec.Body.String())
	}

	// 7. F-12c：MediaSync == nil 时 GET /api/images/sync/status 降级分支必须包含 "total":0。
	srvNoSync := NewServer(Options{
		Config:  cfgStore,
		Storage: sqlStore,
		Media:   &gallery,
	})
	noSyncHandler := srvNoSync.Handler()
	noSyncCookie, _ := loginAdminTestSession(t, noSyncHandler, adminPass)
	noSyncReq := httptest.NewRequest(http.MethodGet, "http://console.test/api/images/sync/status", nil)
	noSyncReq.AddCookie(noSyncCookie)
	noSyncRec := httptest.NewRecorder()
	noSyncHandler.ServeHTTP(noSyncRec, noSyncReq)
	if noSyncRec.Code != http.StatusOK {
		t.Fatalf("degraded sync/status = %d %s", noSyncRec.Code, noSyncRec.Body.String())
	}
	var statusPayload map[string]any
	if err := json.Unmarshal(noSyncRec.Body.Bytes(), &statusPayload); err != nil {
		t.Fatalf("decode sync/status: %v", err)
	}
	if totalVal, exists := statusPayload["total"]; !exists || totalVal != float64(0) {
		t.Fatalf("degraded sync/status missing total:0: %#v", statusPayload)
	}

	// 8. F-07：通过 BeforeCommit + WithNodeMutationLock 拦截被引用节点删除并返回 409 node_in_use（且不落盘不改 generation），
	//    底层数据库不可用时返回 503 node_reference_check_failed。
	genBefore := cfgStore.SettingsGeneration()
	delRec := adminCall(http.MethodPost, "/api/settings", `{"image_storage":{"enabled":false,"mode":"local","nodes":[{"id":"node_ok","name":"Enabled Node","url":"https://DAV.Origin-Safe.Internal/webdav","root_path":"jovemage/images","username":"saved_user","has_password":true,"enabled":true}]}}`)
	if delRec.Code != http.StatusConflict || !strings.Contains(delRec.Body.String(), "node_in_use") {
		t.Fatalf("F-07 delete referenced node_off = %d %s, want 409 node_in_use", delRec.Code, delRec.Body.String())
	}
	if cfgStore.SettingsGeneration() != genBefore {
		t.Fatalf("F-07 rejected settings write unexpectedly advanced generation: %d -> %d", genBefore, cfgStore.SettingsGeneration())
	}

	// 9. W-5 part 1：POST /api/storage/webdav/test 指针字段区分「省略继承」与「显式清空」：
	//    显式传 "username":"" 与 "root_path":""（或 "/"）时按空用户名与默认根目录测试，绝不回退旧用户名/旧自定义根目录。
	if rec := adminCall(http.MethodPost, "/api/settings", `{"image_storage":{"nodes":[{"id":"node_ok","name":"Enabled Node","url":"https://DAV.Origin-Safe.Internal/webdav","root_path":"jovemage/images","username":"saved_user","has_password":true,"enabled":true},{"id":"node_off","name":"Disabled Node","url":"https://disabled.origin.internal/webdav","root_path":"jovemage/images","username":"off_user","has_password":true,"enabled":false},{"id":"node_custom","name":"Custom Root Node","url":"https://custom.origin.internal/webdav","root_path":"custom/team/vault","username":"team_user","password":"TeamPass!123","enabled":true}]}}`); rec.Code != http.StatusOK {
		t.Fatalf("add node_custom = %d %s", rec.Code, rec.Body.String())
	}
	if rec := adminCall(http.MethodPost, "/api/storage/webdav/test", `{"node_id":"node_custom"}`); rec.Code != http.StatusOK {
		t.Fatalf("test omitted fields on node_custom = %d %s", rec.Code, rec.Body.String())
	}
	if remoteStub.lastTestNode.Username != "team_user" || remoteStub.lastTestNode.RootPath != "custom/team/vault" {
		t.Fatalf("omitted username/root_path should inherit saved values, got %+v", remoteStub.lastTestNode)
	}
	if rec := adminCall(http.MethodPost, "/api/storage/webdav/test", `{"node_id":"node_custom","username":"","root_path":""}`); rec.Code != http.StatusOK {
		t.Fatalf("test explicit empty username/root_path on node_custom = %d %s", rec.Code, rec.Body.String())
	}
	if remoteStub.lastTestNode.Username != "" || remoteStub.lastTestNode.RootPath != config.DefaultWebDAVRootPath {
		t.Fatalf("W-5 violated: explicit empty username/root_path fell back to saved values: %+v", remoteStub.lastTestNode)
	}

	// 10. W-10：GET /api/images/storage 返回 catalog_count（包含仅存在 WebDAV 远端的图库总记录数 4，而本地 image_count 为 0）。
	storageRec := adminCall(http.MethodGet, "/api/images/storage", "")
	if storageRec.Code != http.StatusOK {
		t.Fatalf("GET /api/images/storage = %d %s", storageRec.Code, storageRec.Body.String())
	}
	var storageStats map[string]any
	if err := json.Unmarshal(storageRec.Body.Bytes(), &storageStats); err != nil {
		t.Fatalf("decode /api/images/storage: %v", err)
	}
	if gotCat, ok := storageStats["catalog_count"]; !ok || gotCat != float64(4) {
		t.Fatalf("W-10: expected catalog_count=4 in /api/images/storage, got %#v", storageStats)
	}

	// 11. W-9：当数据库故障（如连接已关闭）时，API Key 读取 /images/* 必须返回 503 image_unavailable，绝不伪装为 404！
	keyRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         sqlStore,
		Registry:      channels.Default(),
		IsAdminSecret: cfgStore.VerifyAdminPassword,
	})
	keyRes, err := keyRepo.Create(ctx, auth.APIKeyCreate{Name: "w9-reader"}, auth.DomainWriteMeta{}, auth.Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	srvWithKey := NewServer(Options{
		Config:        cfgStore,
		Storage:       sqlStore,
		Keys:          keyRepo,
		Media:         &gallery,
		MediaSync:     syncStub,
		RemoteStorage: remoteStub,
	})
	keyHandler := srvWithKey.Handler()

	_ = sqlStore.Close()
	failCheckRec := adminCall(http.MethodPost, "/api/settings", `{"image_storage":{"enabled":false,"mode":"local","nodes":[]}}`)
	if failCheckRec.Code != http.StatusServiceUnavailable || !strings.Contains(failCheckRec.Body.String(), "node_reference_check_failed") {
		t.Fatalf("F-07 closed DB node check = %d %s, want 503 node_reference_check_failed", failCheckRec.Code, failCheckRec.Body.String())
	}

	dbDownImgReq := httptest.NewRequest(http.MethodGet, "http://console.test/images/2026/12/27/enabled.png", nil)
	dbDownImgReq.Header.Set("Authorization", "Bearer "+keyRes.RawKey)
	dbDownImgRec := httptest.NewRecorder()
	keyHandler.ServeHTTP(dbDownImgRec, dbDownImgReq)
	if dbDownImgRec.Code != http.StatusServiceUnavailable || !strings.Contains(dbDownImgRec.Body.String(), media.ErrCodeImageUnavailable) {
		t.Fatalf("W-9: closed DB on API Key image read = %d %s, want 503 %s",
			dbDownImgRec.Code, dbDownImgRec.Body.String(), media.ErrCodeImageUnavailable)
	}
}

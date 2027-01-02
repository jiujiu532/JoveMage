package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

type c05StorageFixture struct {
	t               *testing.T
	adminPass       string
	davUser         string
	davPass         string
	davRoot         string
	proxySecret     string
	fallbackSecret  string
	backupR2Secret  string
	backupPass      string
	cfgStore        *config.Store
	sqlStore        *storage.SQLStore
	opsStore        *ops.Store
	keysRepo        *auth.SQLKeyRepository
	blobs           *media.LocalBlobStore
	staging         *media.LocalBlobStore
	thumbs          *media.ThumbnailCache
	sqlCatalog      *media.SQLCatalog
	replicaMgr      *media.ReplicaManager
	syncWorker      *media.MediaSyncWorker
	retentionRunner *media.RetentionRunner
	mockWebDAV      *testkit.MockWebDAV
	mockWebDAVAlt   *testkit.MockWebDAV
	server          *Server
	handler         http.Handler
	adminDoc        map[string]any
	keyA            string
	keyAID          string
	keyB            string
	keyBID          string
}

func newC05StorageFixture(t *testing.T) *c05StorageFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatalf("mkdir data dir: %v", err)
	}

	const (
		adminPass      = "c05-admin-secret-pass-2026"
		davUser        = "c05_dav_user"
		davPass        = "c05_dav_super_secret_8842"
		davRoot        = "jovemage/c05"
		proxySecret    = "http://proxy_u:proxy_secret_pw_1122@127.0.0.1:18080"
		fallbackSecret = "http://fb_u:fb_secret_pw_3344@127.0.0.1:18081"
		backupR2Secret = "r2_secret_access_key_998877"
		backupPass     = "backup_archive_passphrase_5566"
	)

	mockDAV := testkit.NewMockWebDAV(t)
	mockDAV.SetAuth(davUser, davPass)
	mockDAV.SeedDir(davRoot)

	mockDAVAlt := testkit.NewMockWebDAV(t)
	mockDAVAlt.SetAuth("alt_user", "alt_secret_pass_6677")
	mockDAVAlt.SeedDir("jovemage/alt")

	sqlStore, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
		Backend:      storage.BackendSQLite,
		DSN:          filepath.Join(dataDir, "c05_storage.db"),
		Mode:         storage.OpenModeInitializeFresh,
		InstanceID:   "inst-c05-storage",
		AppVersion:   "3.1.0-c05",
		QueryTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("OpenSQL: %v", err)
	}
	t.Cleanup(func() { _ = sqlStore.Close() })
	for _, dom := range storage.AllBusinessDomains {
		sqlStore.MarkDomainReady(dom)
	}

	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}
	cfgPath := filepath.Join(root, "config.json")
	if err := config.WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		config.InstanceIDKey:        "inst-c05-storage",
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: hash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
		"proxy":                     proxySecret,
		"fallback_proxy":            fallbackSecret,
		"backup": map[string]any{
			"enabled":           true,
			"bucket":            "jm-backups-c05",
			"access_key_id":     "r2_ak_c05",
			"secret_access_key": backupR2Secret,
			"passphrase":        backupPass,
		},
		"image_storage": map[string]any{
			"enabled":                  true,
			"mode":                     config.ImageStorageModeBoth,
			"default_node_id":          "dav-primary",
			"local_retention_days":     15,
			"webdav_retention_days":    90,
			"thumbnail_retention_days": 15,
			"webdav_auto_cleanup":      false,
			"nodes": []map[string]any{
				{
					"id":        "dav-primary",
					"name":      "主模拟 WebDAV",
					"url":       mockDAV.URL(),
					"root_path": davRoot,
					"username":  davUser,
					"password":  davPass,
					"enabled":   true,
				},
				{
					"id":        "dav-secondary",
					"name":      "备用模拟 WebDAV",
					"url":       mockDAVAlt.URL(),
					"root_path": "jovemage/alt",
					"username":  "alt_user",
					"password":  "alt_secret_pass_6677",
					"enabled":   true,
				},
				{
					"id":        "dav-disabled",
					"name":      "停用模拟 WebDAV",
					"url":       mockDAV.URL(),
					"root_path": "jovemage/disabled",
					"username":  davUser,
					"password":  davPass,
					"enabled":   false,
				},
			},
		},
	}); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}

	cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	opsStore := ops.NewStore(sqlStore)
	reg := channels.Default()
	keysRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         sqlStore,
		Registry:      reg,
		IsAdminSecret: cfgStore.VerifyAdminPassword,
	})
	resA, err := keysRepo.Create(ctx, auth.APIKeyCreate{Name: "c05-owner-a"}, auth.DomainWriteMeta{}, auth.Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("create keyA: %v", err)
	}
	resB, err := keysRepo.Create(ctx, auth.APIKeyCreate{Name: "c05-owner-b"}, auth.DomainWriteMeta{}, auth.Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("create keyB: %v", err)
	}
	keyAID, _ := resA.Item["id"].(string)
	keyBID, _ := resB.Item["id"].(string)
	rawA := resA.RawKey
	rawB := resB.RawKey
	if keyAID == "" || keyBID == "" || rawA == "" || rawB == "" {
		t.Fatalf("unexpected created keys: A=(%q,%q) B=(%q,%q)", keyAID, rawA, keyBID, rawB)
	}
	ipPolicy := auth.NewSQLIPPolicyStore(sqlStore, auth.SQLIPPolicyOptions{})

	blobs, err := media.NewLocalBlobStore(filepath.Join(dataDir, "images"))
	if err != nil {
		t.Fatalf("NewLocalBlobStore(images): %v", err)
	}
	staging, err := media.NewLocalBlobStore(filepath.Join(dataDir, "staging"))
	if err != nil {
		t.Fatalf("NewLocalBlobStore(staging): %v", err)
	}
	thumbs, err := media.NewThumbnailCache(filepath.Join(dataDir, "thumbnails"), media.ThumbnailCacheOptions{})
	if err != nil {
		t.Fatalf("NewThumbnailCache: %v", err)
	}
	sqlCat, err := media.NewSQLCatalog(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLCatalog: %v", err)
	}
	sqlTags, err := media.NewSQLTagStore(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLTagStore: %v", err)
	}
	galleryTags, err := media.NewSQLGalleryTagDomain(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLGalleryTagDomain: %v", err)
	}

	clock := testkit.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	remoteAdapter := newF4WebDAVRemoteAdapter()
	replicaMgr, err := media.NewReplicaManager(media.ReplicaManagerConfig{
		SQLStore:        sqlStore,
		Catalog:         sqlCat,
		Blobs:           blobs,
		Staging:         staging,
		Thumbnails:      thumbs,
		Remote:          remoteAdapter,
		StorageConfig:   cfgStore.ImageStorageConfig,
		MaxSyncAttempts: 2,
		Now:             clock.Now,
	})
	if err != nil {
		t.Fatalf("NewReplicaManager: %v", err)
	}
	syncWorker, err := media.NewMediaSyncWorker(media.MediaSyncWorkerConfig{
		SQLStore:      sqlStore,
		Catalog:       sqlCat,
		Blobs:         blobs,
		Staging:       staging,
		Remote:        remoteAdapter,
		StorageConfig: cfgStore.ImageStorageConfig,
		MaxAttempts:   2,
		Now:           clock.Now,
	})
	if err != nil {
		t.Fatalf("NewMediaSyncWorker: %v", err)
	}
	retentionRunner, err := media.NewRetentionRunner(media.RetentionRunnerConfig{
		SQLStore:      sqlStore,
		Blobs:         blobs,
		Staging:       staging,
		Thumbnails:    thumbs,
		Remote:        remoteAdapter,
		StorageConfig: cfgStore.ImageStorageConfig,
		ExternalEpoch: syncWorker.Epoch,
	})
	if err != nil {
		t.Fatalf("NewRetentionRunner: %v", err)
	}

	gallery := &media.Gallery{
		Catalog:  sqlCat,
		Tags:     sqlTags,
		Blobs:    blobs,
		Replicas: replicaMgr,
	}

	srv := NewServer(Options{
		Config:          cfgStore,
		Storage:         sqlStore,
		Channels:        reg,
		Proxy:           proxy.NewGroupRegistry(),
		Keys:            keysRepo,
		IPPolicyStore:   ipPolicy,
		OpsStore:        opsStore,
		Media:           gallery,
		GalleryTags:     galleryTags,
		MediaSync:       syncWorker,
		MediaRetention:  retentionRunner,
		RemoteStorage:   remoteAdapter,
	})

	adminRaw, err := os.ReadFile(filepath.Join("..", "..", "frontend", "openapi", "admin.json"))
	if err != nil {
		t.Fatalf("read frontend/openapi/admin.json: %v", err)
	}
	adminDoc := mustUnmarshalMap(t, adminRaw)

	return &c05StorageFixture{
		t:               t,
		adminPass:       adminPass,
		davUser:         davUser,
		davPass:         davPass,
		davRoot:         davRoot,
		proxySecret:     proxySecret,
		fallbackSecret:  fallbackSecret,
		backupR2Secret:  backupR2Secret,
		backupPass:      backupPass,
		cfgStore:        cfgStore,
		sqlStore:        sqlStore,
		opsStore:        opsStore,
		keysRepo:        keysRepo,
		blobs:           blobs,
		staging:         staging,
		thumbs:          thumbs,
		sqlCatalog:      sqlCat,
		replicaMgr:      replicaMgr,
		syncWorker:      syncWorker,
		retentionRunner: retentionRunner,
		mockWebDAV:      mockDAV,
		mockWebDAVAlt:   mockDAVAlt,
		server:          srv,
		handler:         srv.Handler(),
		adminDoc:        adminDoc,
		keyA:            rawA,
		keyAID:          keyAID,
		keyB:            rawB,
		keyBID:          keyBID,
	}
}

func (f *c05StorageFixture) loginAdmin() (*http.Cookie, string) {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(fmt.Sprintf(`{"password":%q}`, f.adminPass)))
	req.Host = "console.local"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://console.local")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("admin login failed: %d %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		f.t.Fatalf("decode login response: %v", err)
	}
	csrf, _ := payload["csrf_token"].(string)
	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || csrf == "" {
		f.t.Fatalf("missing session cookie or csrf_token")
	}
	return sessionCookie, csrf
}

func (f *c05StorageFixture) doAdmin(cookie *http.Cookie, csrf, method, target, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	var bodyReader *strings.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	} else {
		bodyReader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, bodyReader)
	req.Host = "console.local"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://console.local")
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

// TestC05_A19_PrivateMediaKeyIsolationZeroRemoteIOAndEmptyRelRetryGuard 验证 A19：
//   - 私有媒体 /images/* 与 /image-thumbnails/* 跨 API Key 归属隔离，他 Key 必须 404 且触发 0 次远端 MockWebDAV I/O；
//   - 缩略图缓存落盘后他 Key 依然严格 404；跨源管理员 Cookie 被拒绝且零远端 I/O；
//   - 空 rel / 空 job_id 重试请求严格被 400 拒绝，非法 rel 返回 0，绝不扩大为全量重试。
func TestC05_A19_PrivateMediaKeyIsolationZeroRemoteIOAndEmptyRelRetryGuard(t *testing.T) {
	fx := newC05StorageFixture(t)
	cookie, csrf := fx.loginAdmin()

	pngBytes := mustMakeTestPNG(t, 24, 24, color.RGBA{R: 48, G: 140, B: 230, A: 255})
	sum := sha256.Sum256(pngBytes)
	pngSHA := hex.EncodeToString(sum[:])

	// 1. 仅在 MockWebDAV 上预置归属 keyA 的远端图片（本地无副本，用于验证未授权/他 Key 绝不回源 WebDAV）。
	relA := "2026-06-15/a19_remote_owner_a.png"
	fx.mockWebDAV.SeedObject(fx.davRoot+"/"+relA, pngBytes, "image/png")
	if err := fx.sqlStore.DB().Create(&storage.GalleryItemRow{
		RelHash:          storage.HashKeySHA256(relA),
		Rel:              relA,
		Filename:         "a19_remote_owner_a.png",
		OwnerKeyID:       fx.keyAID,
		ChannelID:        "chatgpt",
		Model:            "gpt-image-2.6",
		SizeBytes:        int64(len(pngBytes)),
		SHA256:           pngSHA,
		MTimeS:           1750000100,
		StorageMode:      "webdav",
		LocalAvailable:   false,
		WebDAVAvailable:  true,
		WebDAVNodeID:     "dav-primary",
		RemoteObjectPath: relA,
		ReplicaStatus:    media.ReplicaStatusSynced,
	}).Error; err != nil {
		t.Fatalf("seed remote gallery item: %v", err)
	}

	fx.mockWebDAV.ResetCounters()

	// 匿名访问原图与缩略图均 401 且零远端 I/O。
	for _, path := range []string{"/images/" + relA, "/image-thumbnails/" + relA} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "console.local"
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("anon GET %s = %d, want 401", path, rec.Code)
		}
	}
	if fx.mockWebDAV.RequestCount() != 0 {
		t.Fatalf("anon media requests must cause 0 MockWebDAV requests, got %d", fx.mockWebDAV.RequestCount())
	}

	// 他 Key（keyB）访问 keyA 的原图与缩略图均必须 404 且触发 0 次 MockWebDAV I/O。
	for _, path := range []string{"/images/" + relA, "/image-thumbnails/" + relA} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "console.local"
		req.Header.Set("Authorization", "Bearer "+fx.keyB)
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("other key GET %s = %d %s, want 404", path, rec.Code, rec.Body.String())
		}
	}
	if fx.mockWebDAV.RequestCount() != 0 {
		t.Fatalf("other-key media requests must cause 0 MockWebDAV requests, got %d", fx.mockWebDAV.RequestCount())
	}

	// 跨源管理员 Cookie 尝试读取也必须被拒（401）且零远端 I/O。
	crossReq := httptest.NewRequest(http.MethodGet, "/images/"+relA, nil)
	crossReq.Host = "console.local"
	crossReq.AddCookie(cookie)
	crossReq.Header.Set("Origin", "https://evil.example")
	crossRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusUnauthorized {
		t.Fatalf("cross-origin admin cookie GET image = %d, want 401", crossRec.Code)
	}
	if fx.mockWebDAV.RequestCount() != 0 {
		t.Fatalf("cross-origin admin cookie must cause 0 MockWebDAV requests, got %d", fx.mockWebDAV.RequestCount())
	}

	// 合法归属 Key（keyA）读取原图与缩略图均返回 200 且字节合法。
	reqAImg := httptest.NewRequest(http.MethodGet, "/images/"+relA, nil)
	reqAImg.Host = "console.local"
	reqAImg.Header.Set("Authorization", "Bearer "+fx.keyA)
	recAImg := httptest.NewRecorder()
	fx.handler.ServeHTTP(recAImg, reqAImg)
	if recAImg.Code != http.StatusOK || !bytes.Equal(recAImg.Body.Bytes(), pngBytes) {
		t.Fatalf("owner keyA GET image = %d len=%d, want 200 exact png (%d bytes)", recAImg.Code, recAImg.Body.Len(), len(pngBytes))
	}

	reqAThumb := httptest.NewRequest(http.MethodGet, "/image-thumbnails/"+relA, nil)
	reqAThumb.Host = "console.local"
	reqAThumb.Header.Set("Authorization", "Bearer "+fx.keyA)
	recAThumb := httptest.NewRecorder()
	fx.handler.ServeHTTP(recAThumb, reqAThumb)
	if recAThumb.Code != http.StatusOK || recAThumb.Body.Len() == 0 {
		t.Fatalf("owner keyA GET thumbnail = %d len=%d, want 200 non-empty", recAThumb.Code, recAThumb.Body.Len())
	}

	// 缩略图缓存已落盘后，再次使用他 Key（keyB）访问缩略图仍必须 404 且零远端 I/O。
	beforeCachedCheck := fx.mockWebDAV.RequestCount()
	reqBThumbAfterCache := httptest.NewRequest(http.MethodGet, "/image-thumbnails/"+relA, nil)
	reqBThumbAfterCache.Host = "console.local"
	reqBThumbAfterCache.Header.Set("Authorization", "Bearer "+fx.keyB)
	recBThumbAfterCache := httptest.NewRecorder()
	fx.handler.ServeHTTP(recBThumbAfterCache, reqBThumbAfterCache)
	if recBThumbAfterCache.Code != http.StatusNotFound {
		t.Fatalf("other key GET cached thumbnail = %d, want 404", recBThumbAfterCache.Code)
	}
	if fx.mockWebDAV.RequestCount() != beforeCachedCheck {
		t.Fatalf("other key GET cached thumbnail must not touch MockWebDAV")
	}

	// 同源管理员会话访问原图返回 200 且带 CORP: same-origin。
	reqAdminImg := httptest.NewRequest(http.MethodGet, "/images/"+relA, nil)
	reqAdminImg.Host = "console.local"
	reqAdminImg.AddCookie(cookie)
	recAdminImg := httptest.NewRecorder()
	fx.handler.ServeHTTP(recAdminImg, reqAdminImg)
	if recAdminImg.Code != http.StatusOK || recAdminImg.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatalf("same-origin admin GET image = %d CORP=%q, want 200 same-origin", recAdminImg.Code, recAdminImg.Header().Get("Cross-Origin-Resource-Policy"))
	}

	// 2. 空 rel / 空白 job_id / 越权 rel 重试防扩大校验：写入 3 条 failed 任务，确保 0 条被意外扩大重试。
	for i := 1; i <= 3; i++ {
		rel := fmt.Sprintf("2026-06-15/a19_fail_%d.png", i)
		if err := fx.sqlStore.DB().Create(&storage.MediaSyncJobRow{
			JobID:       fmt.Sprintf("job_a19_%d", i),
			RelHash:     storage.HashKeySHA256(rel),
			Rel:         rel,
			NodeID:      "dav-primary",
			SourceKind:  storage.MediaSyncSourceLocal,
			Status:      storage.MediaSyncStatusFailed,
			Attempts:    2,
			MaxAttempts: 2,
			LastError:   "simulated failure",
			CreatedAtS:  1750000200 + int64(i),
			UpdatedAtS:  1750000200 + int64(i),
		}).Error; err != nil {
			t.Fatalf("seed failed job %d: %v", i, err)
		}
	}

	for _, badBody := range []string{
		`{"rels":[""]}`,
		`{"rels":["   "]}`,
		`{"rels":["2026-06-15/a19_fail_1.png",""]}`,
		`{"job_ids":[""]}`,
		`{"job_ids":["job_a19_1","   "]}`,
	} {
		rec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/images/sync/retry", badBody)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) {
			t.Fatalf("POST /api/images/sync/retry %s = %d %s, want 400 invalid_request", badBody, rec.Code, rec.Body.String())
		}
		assertHeaderEquals(t, rec, "Cache-Control", "no-store")
	}

	// 非法路径 rel 也绝不能扩大为全量重试。
	travRec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/images/sync/retry", `{"rels":["../escape.png"]}`)
	if travRec.Code != http.StatusOK {
		t.Fatalf("POST /api/images/sync/retry traversal rel = %d %s, want 200 retried=0", travRec.Code, travRec.Body.String())
	}
	travBody := decodeJSONObject(t, travRec)
	assertNumberField(t, travBody, "retried", 0)

	// 核验全部 3 条 failed 任务状态纹丝未动（均仍为 failed）。
	var stillFailed int64
	if err := fx.sqlStore.DB().Model(&storage.MediaSyncJobRow{}).
		Where("status = ?", storage.MediaSyncStatusFailed).
		Count(&stillFailed).Error; err != nil {
		t.Fatalf("count stillFailed: %v", err)
	}
	if stillFailed != 3 {
		t.Fatalf("empty/invalid rel retry unexpectedly mutated failed jobs: stillFailed=%d, want 3", stillFailed)
	}
}

// TestC05_A20_SyncJobsPaginationFilterBatchesOverflowAndAuditOperationID 验证 A20：
//   - 隔离库写入 75 条 failed + 10 条 paused_node_disabled + 多状态 + 超过 20 个批次；
//   - GET /api/images/sync/jobs 分页完整覆盖 75 条（不被 50 截断）、按 rel+node_id 精确命中（J09）、
//     paused_node_disabled 绝不算成功、batches 跨批汇总准确、超大 page 不溢出、未知/非法参数 400、HEAD 零响应体；
//   - POST /api/images/sync/history 与 /retry 返回真实 C03 operation_id，并可在 /api/admin-operations/{id} 回查审计头。
func TestC05_A20_SyncJobsPaginationFilterBatchesOverflowAndAuditOperationID(t *testing.T) {
	fx := newC05StorageFixture(t)
	cookie, csrf := fx.loginAdmin()

	baseTS := int64(1750100000)
	rows := make([]storage.MediaSyncJobRow, 0, 130)
	targetJ09Rel := "2026-06-15/a20_fail_042.png"

	// 1. 写入 75 条 failed（batch_alpha 45 条 + batch_beta 29 条 + 无批次 1 条含 LIKE 特殊字符与脏密文测试）。
	for i := 1; i <= 75; i++ {
		rel := fmt.Sprintf("2026-06-15/a20_fail_%03d.png", i)
		batchID := "batch_alpha"
		nodeID := "dav-primary"
		sourceKind := storage.MediaSyncSourceLocal
		lastErr := fmt.Sprintf("upstream webdav 502 error #%d", i)
		if i > 45 && i <= 74 {
			batchID = "batch_beta"
			nodeID = "dav-secondary"
			sourceKind = storage.MediaSyncSourceStaging
		}
		if i == 73 {
			// 注入未脱敏 URL 与节点密码，验证响应脱敏绝不泄露。
			lastErr = fmt.Sprintf("PUT %s/%s auth=%s:%s failed", fx.mockWebDAV.URL(), rel, fx.davUser, fx.davPass)
		}
		if i == 75 {
			batchID = ""
			lastErr = "literal 100%_special!match error"
		}
		rows = append(rows, storage.MediaSyncJobRow{
			JobID:       fmt.Sprintf("job_a20_fail_%03d", i),
			RelHash:     storage.HashKeySHA256(rel),
			Rel:         rel,
			NodeID:      nodeID,
			SourceKind:  sourceKind,
			BatchID:     batchID,
			Status:      storage.MediaSyncStatusFailed,
			Attempts:    2,
			MaxAttempts: 2,
			LastError:   lastErr,
			CreatedAtS:  baseTS + int64(i),
			UpdatedAtS:  baseTS + int64(i),
		})
	}
	// 2. 写入 10 条 paused_node_disabled（4 条在 batch_alpha，6 条在 batch_disabled）。
	for i := 1; i <= 10; i++ {
		rel := fmt.Sprintf("2026-06-15/a20_paused_%02d.png", i)
		batchID := "batch_alpha"
		if i > 4 {
			batchID = "batch_disabled"
		}
		rows = append(rows, storage.MediaSyncJobRow{
			JobID:       fmt.Sprintf("job_a20_paused_%02d", i),
			RelHash:     storage.HashKeySHA256(rel),
			Rel:         rel,
			NodeID:      "dav-disabled",
			SourceKind:  storage.MediaSyncSourceLocal,
			BatchID:     batchID,
			Status:      storage.MediaSyncStatusPausedNodeDisabled,
			Attempts:    1,
			MaxAttempts: 2,
			LastError:   "node disabled",
			CreatedAtS:  baseTS + 100 + int64(i),
			UpdatedAtS:  baseTS + 100 + int64(i),
		})
	}
	// 3. 写入其余 4 种状态覆盖全部 6 态。
	others := []struct {
		id         string
		rel        string
		nodeID     string
		batchID    string
		status     string
		sourceKind string
		ts         int64
	}{
		{"job_a20_ok_1", "2026-06-15/a20_ok_1.png", "dav-primary", "batch_alpha", storage.MediaSyncStatusSucceeded, storage.MediaSyncSourceLocal, baseTS + 201},
		{"job_a20_ok_2", "2026-06-15/a20_ok_2.png", "dav-secondary", "batch_beta", storage.MediaSyncStatusSucceeded, storage.MediaSyncSourceLocal, baseTS + 202},
		{"job_a20_ok_3", "2026-06-15/a20_ok_3.png", "dav-primary", "batch_alpha", storage.MediaSyncStatusSucceeded, storage.MediaSyncSourceStaging, baseTS + 203},
		{"job_a20_pend_1", "2026-06-15/a20_pend_1.png", "dav-primary", "batch_alpha", storage.MediaSyncStatusPending, storage.MediaSyncSourceLocal, baseTS + 204},
		{"job_a20_pend_2", "2026-06-15/a20_pend_2.png", "dav-secondary", "batch_beta", storage.MediaSyncStatusPending, storage.MediaSyncSourceStaging, baseTS + 205},
		{"job_a20_run_1", "2026-06-15/a20_run_1.png", "dav-primary", "batch_alpha", storage.MediaSyncStatusRunning, storage.MediaSyncSourceLocal, baseTS + 206},
		{"job_a20_clean_1", "2026-06-15/a20_clean_1.png", "dav-secondary", "batch_beta", storage.MediaSyncStatusCleanupStaging, storage.MediaSyncSourceStaging, baseTS + 207},
	}
	for _, o := range others {
		rows = append(rows, storage.MediaSyncJobRow{
			JobID:       o.id,
			RelHash:     storage.HashKeySHA256(o.rel),
			Rel:         o.rel,
			NodeID:      o.nodeID,
			SourceKind:  o.sourceKind,
			BatchID:     o.batchID,
			Status:      o.status,
			Attempts:    1,
			MaxAttempts: 2,
			CreatedAtS:  o.ts,
			UpdatedAtS:  o.ts,
		})
	}
	// 4. 追加 20 个更早历史批次（合计 23 个非空批次），验证 batches 严格返回最近 20 个。
	for i := 1; i <= 20; i++ {
		rel := fmt.Sprintf("2026-06-10/a20_hist_%02d.png", i)
		rows = append(rows, storage.MediaSyncJobRow{
			JobID:       fmt.Sprintf("job_a20_hist_%02d", i),
			RelHash:     storage.HashKeySHA256(rel),
			Rel:         rel,
			NodeID:      "dav-primary",
			SourceKind:  storage.MediaSyncSourceLocal,
			BatchID:     fmt.Sprintf("batch_hist_%02d", i),
			Status:      storage.MediaSyncStatusSucceeded,
			Attempts:    1,
			MaxAttempts: 2,
			CreatedAtS:  baseTS - 500 + int64(i),
			UpdatedAtS:  baseTS - 500 + int64(i),
		})
	}
	if err := fx.sqlStore.DB().Create(&rows).Error; err != nil {
		t.Fatalf("seed A20 sync jobs: %v", err)
	}
	// 全表共 75 + 10 + 7 + 20 = 112 条。

	// 5. 翻页覆盖全部 75 条 failed（不被 50 截断），且校验 OpenAPI schema、Cache-Control、脱敏与 summary。
	p1Rec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?status=failed&page=1&page_size=50", "")
	assertStatusAndJSONContentType(t, p1Rec, http.StatusOK)
	assertHeaderEquals(t, p1Rec, "Cache-Control", "no-store")
	testkit.AssertNoSecrets(t, "GET /api/images/sync/jobs p1", p1Rec.Body.String(), fx.davPass, fx.davUser, fx.mockWebDAV.URL())
	p1Body := decodeJSONObject(t, p1Rec)
	validateAgainstOpenAPISchema(t, fx.adminDoc, "MediaSyncJobsListResponse", p1Body, "GET /api/images/sync/jobs p1")

	assertNumberField(t, p1Body, "total", 75)
	assertNumberField(t, p1Body, "page", 1)
	assertNumberField(t, p1Body, "page_size", 50)
	assertBoolField(t, p1Body, "has_more", true)
	p1Items := assertArrayField(t, p1Body, "items")
	if len(p1Items) != 50 {
		t.Fatalf("page 1 failed items = %d, want 50", len(p1Items))
	}

	p2Rec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?status=failed&page=2&page_size=50", "")
	assertStatusAndJSONContentType(t, p2Rec, http.StatusOK)
	assertHeaderEquals(t, p2Rec, "Cache-Control", "no-store")
	p2Body := decodeJSONObject(t, p2Rec)
	validateAgainstOpenAPISchema(t, fx.adminDoc, "MediaSyncJobsListResponse", p2Body, "GET /api/images/sync/jobs p2")

	assertNumberField(t, p2Body, "total", 75)
	assertNumberField(t, p2Body, "page", 2)
	assertBoolField(t, p2Body, "has_more", false)
	p2Items := assertArrayField(t, p2Body, "items")
	if len(p2Items) != 25 {
		t.Fatalf("page 2 failed items = %d, want 25", len(p2Items))
	}

	seenJobIDs := make(map[string]struct{}, 75)
	var prevUpdated int64 = 1<<62 - 1
	for _, rawItem := range append(p1Items, p2Items...) {
		item := rawItem.(map[string]any)
		jid := item["job_id"].(string)
		if _, dup := seenJobIDs[jid]; dup {
			t.Fatalf("duplicate job_id across pages: %s", jid)
		}
		seenJobIDs[jid] = struct{}{}
		upd := int64(item["updated_at"].(float64))
		if upd > prevUpdated {
			t.Fatalf("items not ordered by updated_at DESC: got %d after %d", upd, prevUpdated)
		}
		prevUpdated = upd
	}
	if len(seenJobIDs) != 75 {
		t.Fatalf("merged failed pages covered %d unique jobs, want 75", len(seenJobIDs))
	}

	// 验证 summary 反映非 status 过滤条件下的全量 7 项分布。
	summaryObj := p1Body["summary"].(map[string]any)
	assertNumberField(t, summaryObj, "total", 112)
	assertNumberField(t, summaryObj, "failed", 75)
	assertNumberField(t, summaryObj, "paused_node_disabled", 10)
	assertNumberField(t, summaryObj, "succeeded", 23)
	assertNumberField(t, summaryObj, "pending", 2)
	assertNumberField(t, summaryObj, "running", 1)
	assertNumberField(t, summaryObj, "cleanup_staging", 1)

	// 验证 batches 最多 20 条、跨批汇总准确且 paused_node_disabled 绝不算成功。
	batches := assertArrayField(t, p1Body, "batches")
	if len(batches) != 20 {
		t.Fatalf("batches len = %d, want 20", len(batches))
	}
	batchMap := make(map[string]map[string]any, len(batches))
	for _, rawB := range batches {
		b := rawB.(map[string]any)
		batchMap[b["batch_id"].(string)] = b
	}
	// batch_alpha: 45 failed + 4 paused_node_disabled + 2 succeeded + 1 pending + 1 running = 53
	bAlpha, ok := batchMap["batch_alpha"]
	if !ok {
		t.Fatalf("missing batch_alpha in batches")
	}
	assertNumberField(t, bAlpha, "total", 53)
	assertNumberField(t, bAlpha, "failed", 45)
	assertNumberField(t, bAlpha, "paused_node_disabled", 4)
	assertNumberField(t, bAlpha, "succeeded", 2)
	assertNumberField(t, bAlpha, "pending", 2) // 1 pending + 1 running

	// batch_beta: 29 failed + 1 succeeded + 1 pending + 1 cleanup_staging = 32
	bBeta, ok := batchMap["batch_beta"]
	if !ok {
		t.Fatalf("missing batch_beta in batches")
	}
	assertStringField(t, bBeta, "node_id", "dav-secondary")
	assertNumberField(t, bBeta, "total", 32)
	assertNumberField(t, bBeta, "failed", 29)
	assertNumberField(t, bBeta, "succeeded", 1)
	assertNumberField(t, bBeta, "pending", 2) // 1 pending + 1 cleanup_staging
	assertNumberField(t, bBeta, "paused_node_disabled", 0)

	// batch_disabled: 6 paused_node_disabled -> succeeded 必须为 0、pending 必须为 0。
	bDis, ok := batchMap["batch_disabled"]
	if !ok {
		t.Fatalf("missing batch_disabled in batches")
	}
	assertStringField(t, bDis, "node_id", "dav-disabled")
	assertNumberField(t, bDis, "total", 6)
	assertNumberField(t, bDis, "succeeded", 0)
	assertNumberField(t, bDis, "pending", 0)
	assertNumberField(t, bDis, "failed", 0)
	assertNumberField(t, bDis, "paused_node_disabled", 6)

	// 6. 多选 status、status=all、J09 按 rel+node_id 精确命中、source_kind、q 转义 LIKE。
	multiRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?status=failed,paused_node_disabled&page_size=200", "")
	assertStatusAndJSONContentType(t, multiRec, http.StatusOK)
	assertNumberField(t, decodeJSONObject(t, multiRec), "total", 85)

	allRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?status=all&page_size=10", "")
	assertStatusAndJSONContentType(t, allRec, http.StatusOK)
	assertNumberField(t, decodeJSONObject(t, allRec), "total", 112)

	j09Rec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?rel="+url.QueryEscape(targetJ09Rel)+"&node_id=dav-primary", "")
	assertStatusAndJSONContentType(t, j09Rec, http.StatusOK)
	j09Body := decodeJSONObject(t, j09Rec)
	assertNumberField(t, j09Body, "total", 1)
	j09Items := assertArrayField(t, j09Body, "items")
	if len(j09Items) != 1 || j09Items[0].(map[string]any)["job_id"] != "job_a20_fail_042" {
		t.Fatalf("J09 rel+node_id lookup mismatch: %#v", j09Items)
	}

	likeRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?q="+url.QueryEscape("100%_special!match"), "")
	assertStatusAndJSONContentType(t, likeRec, http.StatusOK)
	likeBody := decodeJSONObject(t, likeRec)
	assertNumberField(t, likeBody, "total", 1)
	if likeBody["items"].([]any)[0].(map[string]any)["job_id"] != "job_a20_fail_075" {
		t.Fatalf("q LIKE escape lookup mismatch: %#v", likeBody["items"])
	}

	// 7. 超大 page 不溢出，返回 200 空 items 与 has_more=false。
	overRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?page=99999999999999999&page_size=200", "")
	assertStatusAndJSONContentType(t, overRec, http.StatusOK)
	overBody := decodeJSONObject(t, overRec)
	validateAgainstOpenAPISchema(t, fx.adminDoc, "MediaSyncJobsListResponse", overBody, "GET /api/images/sync/jobs overflow")
	assertBoolField(t, overBody, "has_more", false)
	if len(assertArrayField(t, overBody, "items")) != 0 {
		t.Fatalf("overflow page must return empty items")
	}

	// 8. HEAD /api/images/sync/jobs 返回 200 + Cache-Control: no-store + 零响应体。
	headRec := fx.doAdmin(cookie, csrf, http.MethodHead, "/api/images/sync/jobs?status=failed", "")
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD /api/images/sync/jobs = %d len=%d, want 200 empty", headRec.Code, headRec.Body.Len())
	}
	assertHeaderEquals(t, headRec, "Cache-Control", "no-store")

	// 9. 未知/重复/非法查询参数均返回 400 invalid_request + Cache-Control: no-store（HEAD 无体）。
	badQueries := []string{
		"unknown_param=1",
		"status=failed&status=pending",
		"status=bogus",
		"status=failed,",
		"status=all,failed",
		"source_kind=remote",
		"page=0",
		"page=-5",
		"page=abc",
		"page_size=0",
		"page_size=201",
		"node_id=" + strings.Repeat("n", 65),
		"q=bad%00ctrl",
		"q=%zz",
	}
	for _, bq := range badQueries {
		rec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?"+bq, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) {
			t.Fatalf("GET /api/images/sync/jobs?%s = %d %s, want 400 invalid_request", bq, rec.Code, rec.Body.String())
		}
		assertHeaderEquals(t, rec, "Cache-Control", "no-store")

		hRec := fx.doAdmin(cookie, csrf, http.MethodHead, "/api/images/sync/jobs?"+bq, "")
		if hRec.Code != http.StatusBadRequest || hRec.Body.Len() != 0 {
			t.Fatalf("HEAD /api/images/sync/jobs?%s = %d len=%d, want 400 empty", bq, hRec.Code, hRec.Body.Len())
		}
		assertHeaderEquals(t, hRec, "Cache-Control", "no-store")
	}

	// 10. J10：POST /api/images/sync/history 与 /retry 返回真实 C03 operation_id，并可在审计接口精确定位。
	histPNG := mustMakeTestPNG(t, 12, 12, color.RGBA{R: 120, G: 200, B: 80, A: 255})
	histRel := "2026-06-15/a20_hist_local.png"
	if err := fx.blobs.Save(histRel, histPNG); err != nil {
		t.Fatalf("save local blob: %v", err)
	}
	histSHA := sha256.Sum256(histPNG)
	if err := fx.sqlStore.DB().Create(&storage.GalleryItemRow{
		RelHash:        storage.HashKeySHA256(histRel),
		Rel:            histRel,
		Filename:       "a20_hist_local.png",
		OwnerKeyID:     fx.keyAID,
		ChannelID:      "chatgpt",
		Model:          "gpt-image-2.6",
		SizeBytes:      int64(len(histPNG)),
		SHA256:         hex.EncodeToString(histSHA[:]),
		MTimeS:         baseTS + 300,
		StorageMode:    "local",
		LocalAvailable: true,
		ReplicaStatus:  media.ReplicaStatusAvailable,
	}).Error; err != nil {
		t.Fatalf("seed local gallery item for history sync: %v", err)
	}

	histRec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/images/sync/history", `{"node_id":"dav-primary"}`)
	assertStatusAndJSONContentType(t, histRec, http.StatusOK)
	assertHeaderEquals(t, histRec, "Cache-Control", "no-store")
	histBody := decodeJSONObject(t, histRec)
	validateAgainstOpenAPISchema(t, fx.adminDoc, "MediaSyncHistoryResponse", histBody, "POST /api/images/sync/history")
	histOpID := assertNonEmptyStringField(t, histBody, "operation_id")

	opHistRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/admin-operations/"+url.PathEscape(histOpID), "")
	assertStatusAndJSONContentType(t, opHistRec, http.StatusOK)
	opHistBody := decodeJSONObject(t, opHistRec)
	opHistObj := opHistBody["operation"].(map[string]any)
	assertStringField(t, opHistObj, "module", "storage")
	assertStringField(t, opHistObj, "action", "storage_sync_history")
	assertStringField(t, opHistObj, "status", ops.OpStatusSucceeded)

	// 单作业重试返回真实 operation_id，且仅目标作业转为 pending，其余 74 条 failed 与 10 条 paused 不受影响。
	retryRec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/images/sync/retry", `{"job_ids":["job_a20_fail_042"]}`)
	assertStatusAndJSONContentType(t, retryRec, http.StatusOK)
	assertHeaderEquals(t, retryRec, "Cache-Control", "no-store")
	retryBody := decodeJSONObject(t, retryRec)
	validateAgainstOpenAPISchema(t, fx.adminDoc, "MediaSyncRetryResponse", retryBody, "POST /api/images/sync/retry")
	assertNumberField(t, retryBody, "retried", 1)
	retryOpID := assertNonEmptyStringField(t, retryBody, "operation_id")

	opRetryRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/admin-operations/"+url.PathEscape(retryOpID), "")
	assertStatusAndJSONContentType(t, opRetryRec, http.StatusOK)
	opRetryObj := decodeJSONObject(t, opRetryRec)["operation"].(map[string]any)
	assertStringField(t, opRetryObj, "module", "storage")
	assertStringField(t, opRetryObj, "action", "storage_sync_retry")
	assertStringField(t, opRetryObj, "status", ops.OpStatusSucceeded)

	// 确认 paused_node_disabled 计数仍精确为 10，failed 计数精确变为 74。
	afterRetryRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?page_size=1", "")
	assertStatusAndJSONContentType(t, afterRetryRec, http.StatusOK)
	afterSummary := decodeJSONObject(t, afterRetryRec)["summary"].(map[string]any)
	assertNumberField(t, afterSummary, "failed", 74)
	assertNumberField(t, afterSummary, "paused_node_disabled", 10)
}

// TestC05_A21_ReconcileRemoteZeroDefault_WebDAVCrossOriginGuard_SettingsIsolationAndStorageInfo 验证 A21：
//   - GET/HEAD /api/storage/info 鉴权、Cache-Control: no-store 与 OpenAPI StorageInfoResponse 契约；
//   - POST /api/images/reconcile 默认 verify_remote=false 零远端请求，显式 verify_remote=true 核验本地 MockWebDAV；
//   - POST /api/storage/webdav/test 跨源变更 URL 缺明文密码返回 400 且 0 远端请求，同源复用密码成功且脱敏；
//   - POST /api/settings 仅 patch image_storage 绝不覆盖 proxy/fallback_proxy/backup，删除或改址已引用节点返回 409 node_in_use。
func TestC05_A21_ReconcileRemoteZeroDefault_WebDAVCrossOriginGuard_SettingsIsolationAndStorageInfo(t *testing.T) {
	fx := newC05StorageFixture(t)
	cookie, csrf := fx.loginAdmin()

	// 1. GET/HEAD /api/storage/info：匿名与 API Key 拒绝 401，管理员返回完整健康契约且 HEAD 零体。
	for _, unauthReq := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/api/storage/info", nil),
		func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/api/storage/info", nil)
			r.Header.Set("Authorization", "Bearer "+fx.keyA)
			return r
		}(),
	} {
		unauthReq.Host = "console.local"
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, unauthReq)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth GET /api/storage/info = %d, want 401", rec.Code)
		}
		assertHeaderEquals(t, rec, "Cache-Control", "no-store")
	}

	infoRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/storage/info", "")
	assertStatusAndJSONContentType(t, infoRec, http.StatusOK)
	assertHeaderEquals(t, infoRec, "Cache-Control", "no-store")
	infoBody := decodeJSONObject(t, infoRec)
	validateAgainstOpenAPISchema(t, fx.adminDoc, "StorageInfoResponse", infoBody, "GET /api/storage/info")
	backendObj := infoBody["backend"].(map[string]any)
	healthObj := infoBody["health"].(map[string]any)
	assertStringField(t, backendObj, "type", storage.BackendSQLite)
	assertBoolField(t, healthObj, "ok", true)
	assertBoolField(t, healthObj, "business_storage_ready", true)

	infoHeadRec := fx.doAdmin(cookie, csrf, http.MethodHead, "/api/storage/info", "")
	if infoHeadRec.Code != http.StatusOK || infoHeadRec.Body.Len() != 0 {
		t.Fatalf("HEAD /api/storage/info = %d len=%d, want 200 empty", infoHeadRec.Code, infoHeadRec.Body.Len())
	}
	assertHeaderEquals(t, infoHeadRec, "Cache-Control", "no-store")

	// 2. 预置一条位于 dav-primary 的远端图库记录（供 reconcile 核验与 node_in_use 保护测试）。
	pngBytes := mustMakeTestPNG(t, 20, 20, color.RGBA{R: 200, G: 90, B: 60, A: 255})
	sum := sha256.Sum256(pngBytes)
	pngSHA := hex.EncodeToString(sum[:])
	rel := "2026-06-15/a21_reconcile_ref.png"
	fx.mockWebDAV.SeedObject(fx.davRoot+"/"+rel, pngBytes, "image/png")
	if err := fx.sqlStore.DB().Create(&storage.GalleryItemRow{
		RelHash:          storage.HashKeySHA256(rel),
		Rel:              rel,
		Filename:         "a21_reconcile_ref.png",
		OwnerKeyID:       fx.keyAID,
		ChannelID:        "chatgpt",
		Model:            "gpt-image-2.6",
		SizeBytes:        int64(len(pngBytes)),
		SHA256:           pngSHA,
		MTimeS:           1750200000,
		StorageMode:      "webdav",
		LocalAvailable:   false,
		WebDAVAvailable:  true,
		WebDAVNodeID:     "dav-primary",
		RemoteObjectPath: rel,
		ReplicaStatus:    media.ReplicaStatusSynced,
	}).Error; err != nil {
		t.Fatalf("seed gallery item for A21: %v", err)
	}

	// 3. POST /api/images/reconcile 默认 verify_remote=false 必须 0 次远端 MockWebDAV 请求。
	fx.mockWebDAV.ResetCounters()
	for _, body := range []string{`{}`, `{"verify_remote":false}`} {
		rec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/images/reconcile", body)
		assertStatusAndJSONContentType(t, rec, http.StatusOK)
		recObj := decodeJSONObject(t, rec)
		assertBoolField(t, recObj, "ok", true)
		assertKeyAbsent(t, recObj, "remote_scanned")
		if fx.mockWebDAV.RequestCount() != 0 {
			t.Fatalf("reconcile %s touched MockWebDAV (%d requests), want 0", body, fx.mockWebDAV.RequestCount())
		}
	}

	// 显式 verify_remote=true 必须真实核验本地 MockWebDAV 远端副本。
	recRemote := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/images/reconcile", `{"verify_remote":true,"node_id":"dav-primary"}`)
	assertStatusAndJSONContentType(t, recRemote, http.StatusOK)
	recRemoteObj := decodeJSONObject(t, recRemote)
	assertBoolField(t, recRemoteObj, "ok", true)
	if fx.mockWebDAV.RequestCount() == 0 || recRemoteObj["remote_verified"].(float64) < 1 {
		t.Fatalf("reconcile verify_remote=true expected remote check: reqs=%d body=%#v", fx.mockWebDAV.RequestCount(), recRemoteObj)
	}

	// 4. POST /api/storage/webdav/test：跨源变更 URL 缺明文新密码返回 400 且 0 远端请求。
	fx.mockWebDAV.ResetCounters()
	fx.mockWebDAVAlt.ResetCounters()
	for _, crossBody := range []string{
		fmt.Sprintf(`{"node_id":"dav-primary","url":%q}`, fx.mockWebDAVAlt.URL()),
		fmt.Sprintf(`{"node_id":"dav-primary","url":%q,"password":"[REDACTED]"}`, fx.mockWebDAVAlt.URL()),
		fmt.Sprintf(`{"node_id":"dav-primary","url":%q,"password":%q}`, fx.mockWebDAVAlt.URL(), config.SecretSentinel),
	} {
		rec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/storage/webdav/test", crossBody)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"validation_error"`) {
			t.Fatalf("cross-origin webdav test %s = %d %s, want 400 validation_error", crossBody, rec.Code, rec.Body.String())
		}
		assertHeaderEquals(t, rec, "Cache-Control", "no-store")
	}
	if fx.mockWebDAV.RequestCount() != 0 || fx.mockWebDAVAlt.RequestCount() != 0 {
		t.Fatalf("cross-origin webdav test must cause 0 remote requests, got primary=%d alt=%d",
			fx.mockWebDAV.RequestCount(), fx.mockWebDAVAlt.RequestCount())
	}

	// 同源测试复用服务端已存密码成功，且响应符合 WebDAVTestResponse 并严禁泄露密码。
	sameOriginRec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/storage/webdav/test", `{"node_id":"dav-primary"}`)
	assertStatusAndJSONContentType(t, sameOriginRec, http.StatusOK)
	assertHeaderEquals(t, sameOriginRec, "Cache-Control", "no-store")
	testkit.AssertNoSecrets(t, "POST /api/storage/webdav/test", sameOriginRec.Body.String(), fx.davPass)
	sameOriginBody := decodeJSONObject(t, sameOriginRec)
	validateAgainstOpenAPISchema(t, fx.adminDoc, "WebDAVTestResponse", sameOriginBody, "POST /api/storage/webdav/test")
	assertBoolField(t, sameOriginBody, "ok", true)
	assertBoolField(t, sameOriginBody, "root_exists", true)

	// 5. POST /api/settings 仅 patch image_storage：绝不覆盖 proxy / fallback_proxy / backup。
	getSetRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/settings", "")
	assertStatusAndJSONContentType(t, getSetRec, http.StatusOK)
	getSetBody := decodeJSONObject(t, getSetRec)
	gen0 := uint64(getSetBody["generation"].(float64))

	patchOnlyStorage := map[string]any{
		"expected_generation": gen0,
		"patch": map[string]any{
			"image_storage": map[string]any{
				"enabled":                  true,
				"mode":                     config.ImageStorageModeBoth,
				"default_node_id":          "dav-primary",
				"local_retention_days":     21,
				"webdav_retention_days":    120,
				"thumbnail_retention_days": 14,
				"webdav_auto_cleanup":      false,
				"nodes": []map[string]any{
					{
						"id":        "dav-primary",
						"name":      "主模拟 WebDAV-更新名",
						"url":       fx.mockWebDAV.URL(),
						"root_path": fx.davRoot,
						"username":  fx.davUser,
						"password":  "", // 留空沿用已保存密码
						"enabled":   true,
					},
					{
						"id":        "dav-secondary",
						"name":      "备用模拟 WebDAV",
						"url":       fx.mockWebDAVAlt.URL(),
						"root_path": "jovemage/alt",
						"username":  "alt_user",
						"password":  "",
						"enabled":   true,
					},
					{
						"id":        "dav-disabled",
						"name":      "停用模拟 WebDAV",
						"url":       fx.mockWebDAV.URL(),
						"root_path": "jovemage/disabled",
						"username":  fx.davUser,
						"password":  "",
						"enabled":   false,
					},
				},
			},
		},
	}
	patchBytes, _ := json.Marshal(patchOnlyStorage)
	updRec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/settings", string(patchBytes))
	assertStatusAndJSONContentType(t, updRec, http.StatusOK)
	updBody := decodeJSONObject(t, updRec)
	gen1 := uint64(updBody["generation"].(float64))
	if gen1 <= gen0 {
		t.Fatalf("expected generation to advance after image_storage patch: gen0=%d gen1=%d", gen0, gen1)
	}

	// 验证底层配置中 proxy / fallback_proxy / backup（含原秘密）完全保持原样。
	rawSnap := fx.cfgStore.Raw()
	if got := rawSnap["proxy"]; got != fx.proxySecret {
		t.Fatalf("image_storage patch clobbered proxy: got=%v want=%v", got, fx.proxySecret)
	}
	if got := rawSnap["fallback_proxy"]; got != fx.fallbackSecret {
		t.Fatalf("image_storage patch clobbered fallback_proxy: got=%v want=%v", got, fx.fallbackSecret)
	}
	backupRaw, ok := rawSnap["backup"].(map[string]any)
	if !ok || backupRaw["passphrase"] != fx.backupPass {
		t.Fatalf("image_storage patch clobbered backup.passphrase: %#v", rawSnap["backup"])
	}
	if backupRaw["secret_access_key"] != fx.backupR2Secret || backupRaw["bucket"] != "jm-backups-c05" || backupRaw["access_key_id"] != "r2_ak_c05" {
		t.Fatalf("image_storage patch clobbered backup fields: %#v", backupRaw)
	}

	// 6. 删除已引用节点 dav-primary 或修改其 url/root_path 必须返回 409 node_in_use。
	deleteInUsePatch, _ := json.Marshal(map[string]any{
		"expected_generation": gen1,
		"patch": map[string]any{
			"image_storage": map[string]any{
				"enabled":         true,
				"mode":            config.ImageStorageModeLocal,
				"default_node_id": "dav-secondary",
				"nodes": []map[string]any{
					{
						"id":        "dav-secondary",
						"name":      "备用模拟 WebDAV",
						"url":       fx.mockWebDAVAlt.URL(),
						"root_path": "jovemage/alt",
						"username":  "alt_user",
						"password":  "",
						"enabled":   true,
					},
				},
			},
		},
	})
	delNodeRec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/settings", string(deleteInUsePatch))
	if delNodeRec.Code != http.StatusConflict || !strings.Contains(delNodeRec.Body.String(), `"node_in_use"`) {
		t.Fatalf("deleting referenced node = %d %s, want 409 node_in_use", delNodeRec.Code, delNodeRec.Body.String())
	}

	relocateInUsePatch, _ := json.Marshal(map[string]any{
		"expected_generation": gen1,
		"patch": map[string]any{
			"image_storage": map[string]any{
				"enabled":         true,
				"mode":            config.ImageStorageModeBoth,
				"default_node_id": "dav-primary",
				"nodes": []map[string]any{
					{
						"id":        "dav-primary",
						"name":      "主模拟 WebDAV-改址",
						"url":       fx.mockWebDAVAlt.URL(),
						"root_path": "jovemage/relocated",
						"username":  fx.davUser,
						"password":  fx.davPass,
						"enabled":   true,
					},
				},
			},
		},
	})
	relocRec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/settings", string(relocateInUsePatch))
	if relocRec.Code != http.StatusConflict || !strings.Contains(relocRec.Body.String(), `"node_in_use"`) {
		t.Fatalf("relocating referenced node = %d %s, want 409 node_in_use", relocRec.Code, relocRec.Body.String())
	}

	// 确认两次 409 拒绝均未推进配置代次，dav-primary 原地址完整保留。
	_, genAfterReject := fx.cfgStore.PublicWithGeneration()
	if genAfterReject != gen1 {
		t.Fatalf("rejected node_in_use mutation advanced generation: got %d want %d", genAfterReject, gen1)
	}
}

// TestC05_ReviewFixes_HTTP_StrictRetry_SanitizeParity_Batches_StrictJSON_ControlChars 覆盖 C-1/C-2/W-1/W-2/N-3/N-4/N-6 的 HTTP 端到端回归：
//   - C-1：POST /api/images/sync/retry 严格拒绝显式空数组/null/同时传参/未知字段/尾随 token（400 + 拒绝审计 + 零变更），仅空体与 {} 允许显式全量；
//   - C-2：GET /api/images/sync/jobs 与 /status 双接口对含 @ 密码代理、旧 webdavs:// URL、Cookie/Set-Cookie/jovemage_session=、
//     Basic 含 :/!、JWT/jm_live_/sk-/rt_/sess_/rtok_ 与 access_token/webdav_password 一致零泄露；
//   - W-1：GET /api/images/sync/jobs 的 batches 尊重 node_id 过滤并补查未落入 Top 20 的 batch_id；
//   - W-2：webdav/test、sync/history、sync/retry 严格单 JSON 对象解码 + webdav/test 字段 rune 上限与控制字符拒绝（400 + 0 出站）；
//   - N-3：rel 非法路径（穿越/绝对路径）短路空页、反斜杠路径自动归一化命中；
//   - N-4：GET/HEAD /api/images/sync/jobs 先校验原值控制字符，拒绝首尾 \r/\n/\t 注入；
//   - N-6：POST /api/storage/webdav/test 在 !res.OK && testErr == nil 分支对 res.Message 兜底脱敏。
func TestC05_ReviewFixes_HTTP_StrictRetry_SanitizeParity_Batches_StrictJSON_ControlChars(t *testing.T) {
	fx := newC05StorageFixture(t)
	cookie, csrf := fx.loginAdmin()

	const (
		proxyPassAt  = "http_px_p@ss@word!77"
		oldDavHost   = "retired-dav-node.internal.example"
		cookieVal    = "http_cookie_secret_9911"
		sessVal      = "http_jm_session_8822"
		basicCred    = "http_u:http_p!9988"
		jwtVal       = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJodHRwX2MwNSJ9.HttpSigSecret77"
		jmKeyVal     = "jm_live_http_c05_secret_6655"
		skKeyVal     = "sk-httpC05SecretKey998877"
		rtVal        = "rt_http_secret_1111"
		sessPrefVal  = "sess_http_secret_2222"
		rtokVal      = "rtok_http_secret_3333"
		accessTokVal = "http_acc_tok_4444"
		davKvPassVal = "http_dav_kv_pass_5555!"
	)

	baseTS := int64(1752000000)
	rel1 := "2026-06-15/c05_rf_1.png"
	rel2 := "2026-06-15/c05_rf_2.png"
	relDis := "2026-06-15/c05_rf_dis.png"

	dirtyErr1 := fmt.Sprintf(
		"proxy socks5://px_u:%s@10.30.40.50:1080 failed for webdavs://%s:8443/dav/1.png Authorization: Basic %s access_token=%s webdav_password=%s",
		proxyPassAt, oldDavHost, basicCred, accessTokVal, davKvPassVal,
	)
	dirtyErr2 := fmt.Sprintf(
		"Cookie: sid=%s; jovemage_session=%s\nSet-Cookie: \"jovemage_session=%s; Path=/\" jwt=%s %s %s %s %s %s %s",
		cookieVal, sessVal, sessVal, jwtVal, jmKeyVal, skKeyVal, rtVal, sessPrefVal, rtokVal, fx.davPass,
	)

	seed := []storage.MediaSyncJobRow{
		{
			JobID: "c05_rf_job_1", RelHash: storage.HashKeySHA256(rel1), Rel: rel1,
			NodeID: "dav-primary", SourceKind: storage.MediaSyncSourceLocal, BatchID: "batch_rf_shared",
			Status: storage.MediaSyncStatusFailed, Attempts: 2, MaxAttempts: 2, LastError: dirtyErr1,
			CreatedAtS: baseTS + 200, UpdatedAtS: baseTS + 200,
		},
		{
			JobID: "c05_rf_job_2", RelHash: storage.HashKeySHA256(rel2), Rel: rel2,
			NodeID: "dav-primary", SourceKind: storage.MediaSyncSourceLocal, BatchID: "batch_rf_shared",
			Status: storage.MediaSyncStatusFailed, Attempts: 2, MaxAttempts: 2, LastError: dirtyErr2,
			CreatedAtS: baseTS + 199, UpdatedAtS: baseTS + 199,
		},
		{
			JobID: "c05_rf_job_dis", RelHash: storage.HashKeySHA256(relDis), Rel: relDis,
			NodeID: "dav-disabled", SourceKind: storage.MediaSyncSourceLocal, BatchID: "batch_rf_shared",
			Status: storage.MediaSyncStatusPausedNodeDisabled, Attempts: 1, MaxAttempts: 2, LastError: "node disabled",
			CreatedAtS: baseTS + 198, UpdatedAtS: baseTS + 198,
		},
	}
	for i := 1; i <= 22; i++ {
		hRel := fmt.Sprintf("2026-06-11/c05_rf_hist_%02d.png", i)
		seed = append(seed, storage.MediaSyncJobRow{
			JobID: fmt.Sprintf("c05_rf_hist_%02d", i), RelHash: storage.HashKeySHA256(hRel), Rel: hRel,
			NodeID: "dav-primary", SourceKind: storage.MediaSyncSourceLocal, BatchID: fmt.Sprintf("batch_rf_hist_%02d", i),
			Status: storage.MediaSyncStatusSucceeded, Attempts: 1, MaxAttempts: 2,
			CreatedAtS: baseTS - 1000 + int64(i), UpdatedAtS: baseTS - 1000 + int64(i),
		})
	}
	if err := fx.sqlStore.DB().Create(&seed).Error; err != nil {
		t.Fatalf("seed c05 review-fix rows: %v", err)
	}

	// 1. C-2：双接口（/api/images/sync/jobs 与 /api/images/sync/status）脱敏严格零泄露且一致。
	forbiddenSecrets := []string{
		proxyPassAt, "px_u:", oldDavHost, "webdavs://", cookieVal, sessVal, basicCred,
		jwtVal, jmKeyVal, skKeyVal, rtVal, sessPrefVal, rtokVal, accessTokVal, davKvPassVal,
		fx.davPass, "10.30.40.50",
	}
	jobsRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?status=failed", "")
	assertStatusAndJSONContentType(t, jobsRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "GET /api/images/sync/jobs C-2", jobsRec.Body.String(), forbiddenSecrets...)

	statusRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/status", "")
	assertStatusAndJSONContentType(t, statusRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "GET /api/images/sync/status C-2", statusRec.Body.String(), forbiddenSecrets...)

	jobsMap := make(map[string]string)
	for _, raw := range assertArrayField(t, decodeJSONObject(t, jobsRec), "items") {
		it := raw.(map[string]any)
		jobsMap[it["job_id"].(string)] = it["last_error"].(string)
	}
	statusMap := make(map[string]string)
	for _, raw := range assertArrayField(t, decodeJSONObject(t, statusRec), "recent_errors") {
		it := raw.(map[string]any)
		statusMap[it["job_id"].(string)] = it["last_error"].(string)
	}
	for _, jid := range []string{"c05_rf_job_1", "c05_rf_job_2"} {
		if jobsMap[jid] == "" || jobsMap[jid] != statusMap[jid] {
			t.Fatalf("C-2 mismatch between /jobs and /status for %s: jobs=%q status=%q", jid, jobsMap[jid], statusMap[jid])
		}
	}

	// 2. W-1：node_id 过滤下 batches 不跨节点失真；筛选 Top 20 之外的老批次 batch_rf_hist_01 补查可见。
	nodeDisRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?node_id=dav-disabled", "")
	assertStatusAndJSONContentType(t, nodeDisRec, http.StatusOK)
	nodeDisBatches := assertArrayField(t, decodeJSONObject(t, nodeDisRec), "batches")
	if len(nodeDisBatches) != 1 {
		t.Fatalf("W-1 dav-disabled batches len = %d, want 1: %#v", len(nodeDisBatches), nodeDisBatches)
	}
	nb0 := nodeDisBatches[0].(map[string]any)
	assertStringField(t, nb0, "batch_id", "batch_rf_shared")
	assertStringField(t, nb0, "node_id", "dav-disabled")
	assertNumberField(t, nb0, "total", 1)
	assertNumberField(t, nb0, "paused_node_disabled", 1)
	assertNumberField(t, nb0, "failed", 0)

	oldBatchRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?batch_id=batch_rf_hist_01", "")
	assertStatusAndJSONContentType(t, oldBatchRec, http.StatusOK)
	oldBatches := assertArrayField(t, decodeJSONObject(t, oldBatchRec), "batches")
	foundHist01 := false
	for _, rawB := range oldBatches {
		b := rawB.(map[string]any)
		if b["batch_id"] == "batch_rf_hist_01" {
			foundHist01 = true
			assertNumberField(t, b, "total", 1)
			assertNumberField(t, b, "succeeded", 1)
		}
	}
	if !foundHist01 {
		t.Fatalf("W-1 batch_rf_hist_01 missing from /api/images/sync/jobs batches")
	}

	// 3. N-3：rel 非法路径（穿越/绝对路径）短路返回 200 空页；反斜杠路径自动归一化命中。
	for _, badRel := range []string{"../escape.png", "/" + rel1} {
		badRelRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?rel="+url.QueryEscape(badRel), "")
		assertStatusAndJSONContentType(t, badRelRec, http.StatusOK)
		badRelBody := decodeJSONObject(t, badRelRec)
		assertNumberField(t, badRelBody, "total", 0)
		if len(assertArrayField(t, badRelBody, "items")) != 0 || len(assertArrayField(t, badRelBody, "batches")) != 0 {
			t.Fatalf("N-3 invalid rel %q expected empty page: %#v", badRel, badRelBody)
		}
	}
	backslashRel := strings.ReplaceAll(rel1, "/", `\`)
	normRelRec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?rel="+url.QueryEscape(backslashRel), "")
	assertStatusAndJSONContentType(t, normRelRec, http.StatusOK)
	normRelBody := decodeJSONObject(t, normRelRec)
	assertNumberField(t, normRelBody, "total", 1)
	if assertArrayField(t, normRelBody, "items")[0].(map[string]any)["job_id"] != "c05_rf_job_1" {
		t.Fatalf("N-3 normalized rel lookup mismatch: %#v", normRelBody)
	}

	// 4. N-4：GET/HEAD /api/images/sync/jobs 拒绝首尾 \r/\n/\t 控制字符注入。
	ctrlQueries := []string{
		"node_id=%0ddav-primary",
		"node_id=dav-primary%0a",
		"batch_id=%09batch_rf_shared",
		"rel=2026-06-15/c05_rf_1.png%0a",
		"q=%09hello%0d",
		"status=failed%0a",
		"source_kind=%09local",
		"page=1%0a",
		"page_size=10%0d",
	}
	for _, cq := range ctrlQueries {
		rec := fx.doAdmin(cookie, csrf, http.MethodGet, "/api/images/sync/jobs?"+cq, "")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) {
			t.Fatalf("N-4 GET /api/images/sync/jobs?%s = %d %s, want 400 invalid_request", cq, rec.Code, rec.Body.String())
		}
		hRec := fx.doAdmin(cookie, csrf, http.MethodHead, "/api/images/sync/jobs?"+cq, "")
		if hRec.Code != http.StatusBadRequest || hRec.Body.Len() != 0 {
			t.Fatalf("N-4 HEAD /api/images/sync/jobs?%s = %d len=%d, want 400 empty", cq, hRec.Code, hRec.Body.Len())
		}
	}

	// 5. C-1 + W-2：POST /api/images/sync/retry 严格拒绝显式空数组/null/同时传参/未知字段/尾随 token/超限体，零变更且写拒绝审计。
	badRetryBodies := []string{
		`{"rels":[]}`,
		`{"job_ids":[]}`,
		`{"rels":[],"job_ids":[]}`,
		`{"rels":null}`,
		`{"job_ids":null}`,
		`{"rels":["2026-06-15/c05_rf_1.png"],"job_ids":["c05_rf_job_1"]}`,
		`{"rels":["2026-06-15/c05_rf_1.png"],"job_ids":[]}`,
		`{"rels":[],"job_ids":["c05_rf_job_1"]}`,
		`{"rels":[null]}`,
		`{"job_ids":["c05_rf_job_1\n"]}`,
		`null`,
		`[]`,
		`123`,
		`{"unknown_field":1}`,
		`{}{}`,
		`{"rels":["` + strings.Repeat("a", 260<<10) + `"]}`,
	}
	for _, body := range badRetryBodies {
		rec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/images/sync/retry", body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) {
			t.Fatalf("C-1/W-2 POST /api/images/sync/retry len=%d = %d %s, want 400 invalid_request", len(body), rec.Code, rec.Body.String())
		}
		assertHeaderEquals(t, rec, "Cache-Control", "no-store")
	}
	// 验证全部 2 条 failed 任务纹丝未动，且拒绝审计已落库。
	var stillFailed int64
	if err := fx.sqlStore.DB().Model(&storage.MediaSyncJobRow{}).Where("status = ?", storage.MediaSyncStatusFailed).Count(&stillFailed).Error; err != nil {
		t.Fatalf("count stillFailed: %v", err)
	}
	if stillFailed != 2 {
		t.Fatalf("C-1 rejected retry payloads mutated failed jobs: stillFailed=%d, want 2", stillFailed)
	}
	var rejectedRetryAudits int64
	if err := fx.sqlStore.DB().Model(&storage.AdminOperationRow{}).
		Where("module = ? AND action = ? AND status = ?", "storage", "storage_sync_retry", ops.OpStatusRejected).
		Count(&rejectedRetryAudits).Error; err != nil {
		t.Fatalf("count rejected retry audits: %v", err)
	}
	if rejectedRetryAudits < int64(len(badRetryBodies)) {
		t.Fatalf("C-1 expected >= %d rejected retry audits, got %d", len(badRetryBodies), rejectedRetryAudits)
	}

	// 空请求体与 {} 仍允许显式全量重试。
	emptyBodyRetry := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/images/sync/retry", "")
	assertStatusAndJSONContentType(t, emptyBodyRetry, http.StatusOK)
	assertNumberField(t, decodeJSONObject(t, emptyBodyRetry), "retried", 2)

	braceRetry := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/images/sync/retry", `{}`)
	assertStatusAndJSONContentType(t, braceRetry, http.StatusOK)
	assertNumberField(t, decodeJSONObject(t, braceRetry), "retried", 0)

	// 6. W-2：POST /api/images/sync/history 与 /api/storage/webdav/test 严格 JSON 解码 + webdav/test 字段长度与控制字符校验（400 + 0 出站）。
	strictJSONBadBodies := []string{
		`null`,
		`[]`,
		`"str"`,
		`{"unknown_key":true}`,
		`{}{}`,
		`{"node_id":"` + strings.Repeat("x", 300<<10) + `"}`,
	}
	for _, b := range strictJSONBadBodies {
		hRec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/images/sync/history", b)
		if hRec.Code != http.StatusBadRequest || !strings.Contains(hRec.Body.String(), `"invalid_request"`) {
			t.Fatalf("W-2 POST /api/images/sync/history len=%d = %d %s, want 400 invalid_request", len(b), hRec.Code, hRec.Body.String())
		}
	}
	// sync/history 也拒绝超长/含控制字符的 node_id。
	for _, badHistNode := range []string{
		fmt.Sprintf(`{"node_id":%q}`, strings.Repeat("n", 65)),
		`{"node_id":"dav-primary\n"}`,
	} {
		hRec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/images/sync/history", badHistNode)
		if hRec.Code != http.StatusBadRequest || !strings.Contains(hRec.Body.String(), `"invalid_request"`) {
			t.Fatalf("W-2 POST /api/images/sync/history %s = %d %s, want 400 invalid_request", badHistNode, hRec.Code, hRec.Body.String())
		}
	}

	fx.mockWebDAV.ResetCounters()
	fx.mockWebDAVAlt.ResetCounters()
	for _, b := range strictJSONBadBodies {
		wRec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/storage/webdav/test", b)
		if wRec.Code != http.StatusBadRequest || !strings.Contains(wRec.Body.String(), `"invalid_request"`) {
			t.Fatalf("W-2 POST /api/storage/webdav/test len=%d = %d %s, want 400 invalid_request", len(b), wRec.Code, wRec.Body.String())
		}
	}
	webdavLimitAndCtrlBodies := []string{
		fmt.Sprintf(`{"node_id":%q}`, strings.Repeat("n", 65)),
		fmt.Sprintf(`{"url":"https://dav.example.test/%s","password":"p"}`, strings.Repeat("a", 1010)),
		fmt.Sprintf(`{"node_id":"dav-primary","root_path":%q}`, strings.Repeat("r", 513)),
		fmt.Sprintf(`{"node_id":"dav-primary","username":%q}`, strings.Repeat("u", 257)),
		fmt.Sprintf(`{"node_id":"dav-primary","password":%q}`, strings.Repeat("p", 1025)),
		`{"node_id":"dav-primary\n"}`,
		`{"node_id":"\tdav-primary"}`,
		`{"url":"https://dav.example.test/dav\r","password":"p"}`,
		`{"node_id":"dav-primary","root_path":"jovemage\t"}`,
		`{"node_id":"dav-primary","username":"user\n"}`,
		`{"node_id":"dav-primary","password":"pass\r\n"}`,
		`{"node_id":"dav-primary","password":"pass\u0000word"}`,
	}
	for _, b := range webdavLimitAndCtrlBodies {
		wRec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/storage/webdav/test", b)
		if wRec.Code != http.StatusBadRequest || !strings.Contains(wRec.Body.String(), `"validation_error"`) {
			t.Fatalf("W-2 POST /api/storage/webdav/test limit/ctrl = %d %s, want 400 validation_error", wRec.Code, wRec.Body.String())
		}
	}
	if fx.mockWebDAV.RequestCount() != 0 || fx.mockWebDAVAlt.RequestCount() != 0 {
		t.Fatalf("W-2 invalid webdav/test payloads must cause 0 outbound requests, got primary=%d alt=%d",
			fx.mockWebDAV.RequestCount(), fx.mockWebDAVAlt.RequestCount())
	}

	// 7. N-6：POST /api/storage/webdav/test 在 !res.OK && testErr == nil 分支对 res.Message 兜底脱敏（响应与审计双零泄露）。
	leakyStub := &stubRemoteStorageClient{
		testResult: media.RemoteTestResult{
			OK:         false,
			StatusCode: 401,
			RootExists: false,
			LatencyMs:  15,
			Message:    fmt.Sprintf("PROPFIND %s failed: Authorization: Basic %s Cookie: sid=%s webdav_password=%s %s", fx.mockWebDAV.URL(), basicCred, cookieVal, davKvPassVal, fx.davPass),
		},
	}
	fx.server.runtimeMu.Lock()
	origRemote := fx.server.RemoteStorage
	fx.server.RemoteStorage = leakyStub
	fx.server.runtimeMu.Unlock()
	t.Cleanup(func() {
		fx.server.runtimeMu.Lock()
		fx.server.RemoteStorage = origRemote
		fx.server.runtimeMu.Unlock()
	})

	n6Rec := fx.doAdmin(cookie, csrf, http.MethodPost, "/api/storage/webdav/test", `{"node_id":"dav-primary"}`)
	assertStatusAndJSONContentType(t, n6Rec, http.StatusOK)
	n6Body := decodeJSONObject(t, n6Rec)
	assertBoolField(t, n6Body, "ok", false)
	testkit.AssertNoSecrets(t, "N-6 webdav/test !res.OK response", n6Rec.Body.String(),
		fx.mockWebDAV.URL(), basicCred, cookieVal, davKvPassVal, fx.davPass)

	var lastAudit storage.AdminOperationRow
	if err := fx.sqlStore.DB().Model(&storage.AdminOperationRow{}).
		Where("module = ? AND action = ? AND status = ?", "storage", "webdav_test", ops.OpStatusFailed).
		Order("seq_id DESC").
		First(&lastAudit).Error; err != nil {
		t.Fatalf("query N-6 webdav_test audit: %v", err)
	}
	testkit.AssertNoSecrets(t, "N-6 webdav_test audit summary", lastAudit.Summary,
		fx.mockWebDAV.URL(), basicCred, cookieVal, davKvPassVal, fx.davPass)
}

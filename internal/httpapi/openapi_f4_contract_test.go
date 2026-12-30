package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/usage"
	"github.com/jiujiu532/jovemage/internal/webdav"
)

// f4WebDAVRemoteAdapter 在测试内把纯 Go *webdav.Client 适配为 media.RemoteStorageClient，
// 零真实外部网络，直接指向本地 testkit.MockWebDAV。
type f4WebDAVRemoteAdapter struct {
	client *webdav.Client
}

func newF4WebDAVRemoteAdapter() *f4WebDAVRemoteAdapter {
	return &f4WebDAVRemoteAdapter{
		client: webdav.NewClient(webdav.ClientOptions{
			RequestTimeout: 5 * time.Second,
		}),
	}
}

func f4ToWebDAVNode(n media.RemoteNode) webdav.NodeConfig {
	return webdav.NodeConfig{
		ID:       n.ID,
		Name:     n.Name,
		URL:      n.URL,
		RootPath: n.RootPath,
		Username: n.Username,
		Password: n.Password,
		Enabled:  n.Enabled,
	}
}

func f4MapWebDAVError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, webdav.ErrNodeDisabled):
		return fmt.Errorf("%w: %v", media.ErrRemoteNodeDisabled, err)
	case errors.Is(err, webdav.ErrNotFound):
		return fmt.Errorf("%w: %v", media.ErrRemoteNotFound, err)
	case errors.Is(err, webdav.ErrIntegrityMismatch):
		return fmt.Errorf("%w: %v", media.ErrRemoteIntegrityMismatch, err)
	case errors.Is(err, webdav.ErrObjectConflict):
		return fmt.Errorf("%w: %v", media.ErrRemoteObjectConflict, err)
	default:
		return err
	}
}

func (a *f4WebDAVRemoteAdapter) TestConnection(ctx context.Context, node media.RemoteNode) (media.RemoteTestResult, error) {
	res, err := a.client.TestConnection(ctx, f4ToWebDAVNode(node))
	return media.RemoteTestResult{
		OK:         res.OK,
		StatusCode: res.StatusCode,
		RootExists: res.RootExists,
		LatencyMs:  res.LatencyMs,
		Message:    res.Message,
	}, f4MapWebDAVError(err)
}

func (a *f4WebDAVRemoteAdapter) Put(ctx context.Context, node media.RemoteNode, objectRel string, content []byte, contentType string) error {
	return f4MapWebDAVError(a.client.Put(ctx, f4ToWebDAVNode(node), objectRel, content, contentType))
}

func (a *f4WebDAVRemoteAdapter) Head(ctx context.Context, node media.RemoteNode, objectRel string) (media.RemoteObjectInfo, bool, error) {
	info, exists, err := a.client.Head(ctx, f4ToWebDAVNode(node), objectRel)
	return media.RemoteObjectInfo{
		Size:         info.Size,
		ETag:         info.ETag,
		ContentType:  info.ContentType,
		LastModified: info.LastModified,
	}, exists, f4MapWebDAVError(err)
}

func (a *f4WebDAVRemoteAdapter) Get(ctx context.Context, node media.RemoteNode, objectRel string, maxBytes int64) ([]byte, media.RemoteObjectInfo, error) {
	data, info, err := a.client.Get(ctx, f4ToWebDAVNode(node), objectRel, maxBytes)
	return data, media.RemoteObjectInfo{
		Size:         info.Size,
		ETag:         info.ETag,
		ContentType:  info.ContentType,
		LastModified: info.LastModified,
	}, f4MapWebDAVError(err)
}

func (a *f4WebDAVRemoteAdapter) VerifyIntegrity(ctx context.Context, node media.RemoteNode, objectRel string, expectedSize int64, expectedSHA256 string) (media.RemoteVerifyResult, error) {
	res, err := a.client.VerifyIntegrity(ctx, f4ToWebDAVNode(node), objectRel, expectedSize, expectedSHA256)
	return media.RemoteVerifyResult{
		Matched:        res.Matched,
		Exists:         res.Exists,
		ActualSize:     res.ActualSize,
		ActualSHA256:   res.ActualSHA256,
		MismatchReason: res.MismatchReason,
	}, f4MapWebDAVError(err)
}

func (a *f4WebDAVRemoteAdapter) Delete(ctx context.Context, node media.RemoteNode, objectRel string) (bool, error) {
	deleted, err := a.client.Delete(ctx, f4ToWebDAVNode(node), objectRel)
	return deleted, f4MapWebDAVError(err)
}

// f4ControllableExecutor 为 F4 契约测试提供可控纯本地模拟生图执行器，
// 支持统计出站次数、捕获编辑模式参考图顺序与蒙版，以及按需注入受理不明错误触发 pending_verification。
type f4ControllableExecutor struct {
	mu            sync.Mutex
	defaultPNG    []byte
	failUncertain bool
	outboundHits  atomic.Int32
	lastReq       media.ProviderRequest
	lastRefBytes  [][]byte
	lastHasMask   bool
}

func (e *f4ControllableExecutor) Execute(_ context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
	e.outboundHits.Add(1)
	e.mu.Lock()
	e.lastReq = req
	e.lastRefBytes = make([][]byte, 0, len(req.Images))
	for _, img := range req.Images {
		e.lastRefBytes = append(e.lastRefBytes, append([]byte(nil), img.Bytes...))
	}
	e.lastHasMask = req.Mask != nil && len(req.Mask.Bytes) > 0
	uncertain := e.failUncertain
	pngPayload := append([]byte(nil), e.defaultPNG...)
	e.mu.Unlock()

	if uncertain {
		return media.ProviderOutput{}, media.ErrUncertainUpstreamAcceptance
	}
	count := req.N
	if count <= 0 {
		count = 1
	}
	images := make([]media.ProviderImageOutput, 0, count)
	for i := 0; i < count; i++ {
		images = append(images, media.ProviderImageOutput{
			Bytes:       append([]byte(nil), pngPayload...),
			ContentType: "image/png",
		})
	}
	return media.ProviderOutput{
		UpstreamID:    fmt.Sprintf("f4-up-%d", e.outboundHits.Load()),
		OutboundCount: count,
		Images:        images,
	}, nil
}

func (e *f4ControllableExecutor) setUncertain(v bool) {
	e.mu.Lock()
	e.failUncertain = v
	e.mu.Unlock()
}

type f4ContractFixture struct {
	root        string
	sqlStore    *storage.SQLStore
	cfgStore    *config.Store
	logger      *observability.Logger
	logsRepo    *logs.SQLLogsDomain
	keysRepo    *auth.SQLKeyRepository
	execStore   *media.SQLExecutionStore
	taskReader  *media.SQLImageTaskReader
	sqlCatalog  *media.SQLCatalog
	syncWorker  *media.MediaSyncWorker
	mockWebDAV  *testkit.MockWebDAV
	executor    *f4ControllableExecutor
	server      *Server
	handler     http.Handler
	adminSecret string
	davPassword string
	appKey      string
	appKeyID    string
}

func newF4ContractFixture(t *testing.T) *f4ContractFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatalf("mkdir data dir: %v", err)
	}

	const (
		adminPass = "f4-contract-admin-pass-9876"
		davUser   = "f4_dav_user"
		davPass   = "f4_dav_super_secret_pw_5512"
	)

	mockDAV := testkit.NewMockWebDAV(t)
	mockDAV.SetAuth(davUser, davPass)

	sqlStore, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
		Backend:      storage.BackendSQLite,
		DSN:          filepath.Join(dataDir, "f4_contract.db"),
		Mode:         storage.OpenModeInitializeFresh,
		InstanceID:   "inst-f4-contract",
		AppVersion:   "3.1.0-f4",
		QueryTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("OpenSQL: %v", err)
	}
	t.Cleanup(func() { _ = sqlStore.Close() })
	for _, dom := range storage.AllBusinessDomains {
		sqlStore.MarkDomainReady(dom)
	}

	cfgPath := filepath.Join(root, "config.json")
	cfgPayload := map[string]any{
		"auth-key": adminPass,
		"channels": map[string]any{
			"chatgpt": map[string]any{"enabled": true},
			"vivify":  map[string]any{"enabled": true},
			"igly":    map[string]any{"enabled": true},
		},
		"image_storage": map[string]any{
			"enabled":                  true,
			"mode":                     config.ImageStorageModeLocal,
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
					"root_path": "jovemage/f4",
					"username":  davUser,
					"password":  davPass,
					"enabled":   true,
				},
				{
					"id":        "dav-disabled",
					"name":      "已停用备用节点",
					"url":       mockDAV.URL(),
					"root_path": "jovemage/f4-disabled",
					"username":  davUser,
					"password":  davPass,
					"enabled":   false,
				},
			},
		},
	}
	rawCfg, err := json.Marshal(cfgPayload)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfgStore, err := config.Load(config.LoadOptions{
		Path:    cfgPath,
		Version: "3.1.0-f4",
		Env:     testkit.CleanEnv(nil),
	})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	reg := channels.Default()
	rawAccounts := []map[string]any{
		{
			"id":           "acc-f4-web-1",
			"source_type":  "web",
			"channel_id":   "chatgpt",
			"line":         "web",
			"status":       "正常",
			"enabled":      true,
			"quota":        10,
			"access_token": "tok-f4-web-secret",
		},
		{
			"id":           "acc-f4-codex-1",
			"source_type":  "codex",
			"channel_id":   "chatgpt",
			"line":         "codex",
			"is_codex":     true,
			"status":       "正常",
			"enabled":      true,
			"quota":        10,
			"access_token": "tok-f4-codex-secret",
		},
		{
			"id":                "acc-f4-vivify-1",
			"source_type":       "vivify",
			"channel_id":        "vivify",
			"status":            "正常",
			"enabled":           true,
			"remaining_credits": 100,
			"session_token":     "tok-f4-vivify-secret",
		},
		{
			"id":                "acc-f4-igly-1",
			"source_type":       "igly",
			"channel_id":        "igly",
			"status":            "正常",
			"enabled":           true,
			"remaining_credits": 100,
			"session_token":     "tok-f4-igly-secret",
		},
	}
	pool := accounts.NewPoolFromRaw(rawAccounts, accounts.PoolConfig{})

	keysRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         sqlStore,
		Registry:      reg,
		IsAdminSecret: cfgStore.VerifyAdminPassword,
	})
	enabledTrue := true
	createdAppKey, err := keysRepo.Create(ctx, auth.APIKeyCreate{
		Name:            "f4-app-client",
		Enabled:         &enabledTrue,
		AllowedChannels: []string{"chatgpt", "vivify", "igly"},
	}, auth.DomainWriteMeta{}, auth.Actor{ID: "admin"})
	if err != nil {
		t.Fatalf("keysRepo.Create: %v", err)
	}
	createdAppKeyID, _ := createdAppKey.Item["id"].(string)

	logsRepo, err := logs.NewSQLLogsDomain(ctx, sqlStore, logs.SQLLogsConfig{})
	if err != nil {
		t.Fatalf("NewSQLLogsDomain: %v", err)
	}
	t.Cleanup(func() { _ = logsRepo.Close(context.Background()) })

	usageRepo, err := usage.NewSQLUsageDomain(ctx, sqlStore)
	if err != nil {
		t.Fatalf("NewSQLUsageDomain: %v", err)
	}

	blobs, err := media.NewLazyLocalBlobStore(filepath.Join(dataDir, "images"))
	if err != nil {
		t.Fatalf("NewLazyLocalBlobStore(images): %v", err)
	}
	staging, err := media.NewLazyLocalBlobStore(filepath.Join(dataDir, "staging"))
	if err != nil {
		t.Fatalf("NewLazyLocalBlobStore(staging): %v", err)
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
	tagsDomain, err := media.NewSQLGalleryTagDomain(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLGalleryTagDomain: %v", err)
	}
	remoteAdapter := newF4WebDAVRemoteAdapter()

	replicaMgr, err := media.NewReplicaManager(media.ReplicaManagerConfig{
		SQLStore:      sqlStore,
		Catalog:       sqlCat,
		Blobs:         blobs,
		Staging:       staging,
		Thumbnails:    thumbs,
		Remote:        remoteAdapter,
		StorageConfig: cfgStore.ImageStorageConfig,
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
		MaxAttempts:   1,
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

	execStore, err := media.NewSQLExecutionStore(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLExecutionStore: %v", err)
	}
	taskReader, err := media.NewSQLImageTaskReader(sqlStore, media.ImageTaskReaderOptions{
		NodeDisabledChecker: func(nodeID string) bool {
			node, ok := cfgStore.ImageStorageConfig().NodeByID(nodeID)
			return !ok || !node.Enabled
		},
	})
	if err != nil {
		t.Fatalf("NewSQLImageTaskReader: %v", err)
	}

	executor := &f4ControllableExecutor{
		defaultPNG: mustMakeTestPNG(t, 16, 16, color.RGBA{R: 32, G: 128, B: 210, A: 255}),
	}
	gallery := &media.Gallery{
		Catalog:  sqlCat,
		Tags:     sqlTags,
		Blobs:    blobs,
		Replicas: replicaMgr,
	}
	wiredChannels := map[string]bool{
		"chatgpt:web":   true,
		"chatgpt:codex": true,
		"vivify:vivify": true,
		"igly:igly":     true,
	}

	imgService, err := media.NewImageService(media.ImageServiceConfig{
		ExecutionLedger: execStore,
		ResolveModel: func(modelID string) (media.ResolvedModel, bool) {
			spec, ok := reg.ResolveImageModelWithConfig(cfgStore, modelID)
			if !ok {
				return media.ResolvedModel{}, false
			}
			return media.ResolvedModel{
				ID:             spec.ID,
				ChannelID:      spec.ChannelID,
				LineID:         spec.LineID,
				OwnedBy:        spec.OwnedBy,
				SupportsImage:  spec.SupportsImage,
				SupportsEdit:   spec.SupportsEdit,
				ChannelEnabled: true,
				ProviderWired:  true,
			}, true
		},
		Executor:       executor,
		Pool:           pool,
		Gallery:        *gallery,
		UsageRepo:      usageRepo,
		CallLogs:       logsRepo,
		ReplicaManager: replicaMgr,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}

	logger := observability.NewLogger([]string{"info", "warning", "error"})
	logger.Info("f4 runtime log info entry")
	logger.Warning("f4 runtime log warning entry")
	logger.Error("f4 runtime log error entry")

	srv := NewServer(Options{
		Config:           cfgStore,
		Logger:           logger,
		Storage:          storage.Memory{Accounts: rawAccounts},
		Channels:         reg,
		Accounts:         pool,
		Keys:             keysRepo,
		LogsRepo:         logsRepo,
		UsageRepo:        usageRepo,
		Media:            gallery,
		GalleryTags:      tagsDomain,
		ImageService:     imgService,
		ImageTasks:       taskReader,
		MediaSync:        syncWorker,
		MediaRetention:   retentionRunner,
		RemoteStorage:    remoteAdapter,
		WiredChannels:    wiredChannels,
		MaintenanceEpoch: sqlStore.MaintenanceEpoch,
		DataDir:          dataDir,
	})

	return &f4ContractFixture{
		root:        root,
		sqlStore:    sqlStore,
		cfgStore:    cfgStore,
		logger:      logger,
		logsRepo:    logsRepo,
		keysRepo:    keysRepo,
		execStore:   execStore,
		taskReader:  taskReader,
		sqlCatalog:  sqlCat,
		syncWorker:  syncWorker,
		mockWebDAV:  mockDAV,
		executor:    executor,
		server:      srv,
		handler:     srv.Handler(),
		adminSecret: adminPass,
		davPassword: davPass,
		appKey:      createdAppKey.RawKey,
		appKeyID:    createdAppKeyID,
	}
}

func (fx *f4ContractFixture) adminJSONReq(
	cookie *http.Cookie,
	csrf string,
	method string,
	target string,
	body string,
) *httptest.ResponseRecorder {
	const originURL = "http://127.0.0.1:8000"
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, originURL+target, reader)
	req.Host = "127.0.0.1:8000"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Origin", originURL)
		if csrf != "" {
			req.Header.Set(auth.CSRFHeaderName, csrf)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	rec := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec, req)
	return rec
}

// TestF4OpenAPIRealHandlerWireContract 基于隔离 SQLite + testkit.MockWebDAV 真实 Server.Handler()
// 全面验证 F4 全部 17 路径 27 操作（含 /api/model-catalog 与 /api/settings image_storage 只读投影）的
// 身份隔离、HEAD 零正文、Cache-Control: no-store 与真实请求/响应线格式契约。
func TestF4OpenAPIRealHandlerWireContract(t *testing.T) {
	fx := newF4ContractFixture(t)
	cookie, csrf, _ := performF1AdminLogin(t, fx.handler, fx.adminSecret, "10.88.4.1:44001")

	// 预先通过真实单图诊断生成一条成功任务与图片，供 GET/HEAD 隔离与详情探测使用。
	seedRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/diagnostics/images", `{
		"channel_id": "chatgpt",
		"model": "gpt-image-2.6",
		"operation": "generate",
		"prompt": "f4 contract seed image",
		"response_format": "url",
		"n": 1,
		"confirm_quota_consumption": true
	}`)
	assertStatusAndJSONContentType(t, seedRec, http.StatusOK)
	seedBody := decodeJSONObject(t, seedRec)
	seedTaskID := assertNonEmptyStringField(t, seedBody, "task_id")
	seedSavedRels := assertStringSliceField(t, seedBody, "saved_rels")
	if len(seedSavedRels) != 1 {
		t.Fatalf("seed diagnostic saved_rels = %v, want 1 item", seedSavedRels)
	}
	seedRel := seedSavedRels[0]
	if err := fx.logsRepo.Flush(context.Background()); err != nil {
		t.Fatalf("logsRepo.Flush: %v", err)
	}

	// 验证共享 GET /api/settings 携带 F4 只读 image_storage 节点投影且严格脱敏密码。
	t.Run("settings_image_storage_readonly_projection", func(t *testing.T) {
		rec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/settings", "")
		assertStatusAndJSONContentType(t, rec, http.StatusOK)
		testkit.AssertNoSecrets(t, "GET /api/settings", rec.Body.String(), fx.davPassword, fx.adminSecret)
		body := decodeJSONObject(t, rec)
		cfgObj := assertObjectField(t, body, "config")
		imgStorage := assertObjectField(t, cfgObj, "image_storage")
		assertStringField(t, imgStorage, "default_node_id", "dav-primary")
		nodes := assertArrayField(t, imgStorage, "nodes")
		if len(nodes) != 2 {
			t.Fatalf("config.image_storage.nodes len = %d, want 2", len(nodes))
		}
		firstNode := nodes[0].(map[string]any)
		assertStringField(t, firstNode, "id", "dav-primary")
		assertStringField(t, firstNode, "name", "主模拟 WebDAV")
		assertBoolField(t, firstNode, "enabled", true)
		assertStringField(t, firstNode, "password", "")
		assertBoolField(t, firstNode, "has_password", true)
	})

	// 1. 全部 9 条 F4 GET/HEAD 与全部 9 条 F4 写路径的身份隔离与 HEAD 零正文矩阵。
	t.Run("auth_isolation_and_head_invariants_all_f4_routes", func(t *testing.T) {
		const originURL = "http://127.0.0.1:8000"

		readPaths := []struct {
			path    string
			noStore bool
		}{
			{path: "/api/runtime-logs", noStore: false},
			{path: "/api/image-tasks", noStore: true},
			{path: "/api/image-tasks/" + url.PathEscape(seedTaskID), noStore: true},
			{path: "/api/images?limit=24&offset=0", noStore: false},
			{path: "/api/images/tags", noStore: false},
			{path: "/api/images/storage", noStore: false},
			{path: "/api/images/sync/status", noStore: false},
			{path: "/api/model-catalog", noStore: false},
			{path: "/api/diagnostics/pending-verifications", noStore: true},
		}

		for _, tc := range readPaths {
			// 未认证 GET & HEAD 必须返回 401（HEAD 正文 0 字节）。
			assertUnauthenticatedGetAndHead(t, fx.handler, tc.path)

			// 应用 API Key Bearer 访问管理端 GET & HEAD 必须拒绝（401 或 403，绝不可放行）。
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				req := httptest.NewRequest(method, originURL+tc.path, nil)
				req.Host = "127.0.0.1:8000"
				req.Header.Set("Authorization", "Bearer "+fx.appKey)
				rec := httptest.NewRecorder()
				fx.handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
					t.Fatalf("API key Bearer %s %s status = %d, want 401/403 (body=%s)", method, tc.path, rec.Code, rec.Body.String())
				}
				if method == http.MethodHead {
					assertHeadEmpty(t, rec, rec.Code)
				}
			}

			// 管理员 Cookie HEAD 必须返回 200 且正文严格为 0 字节。
			headRec := fx.adminJSONReq(cookie, csrf, http.MethodHead, tc.path, "")
			assertHeadEmpty(t, headRec, http.StatusOK)
			if tc.noStore {
				assertHeaderEquals(t, headRec, "Cache-Control", "no-store")
			}
		}

		writeRoutes := []struct {
			method string
			path   string
			body   string
		}{
			{method: http.MethodPost, path: "/api/logs/delete", body: `{"ids":["none"]}`},
			{method: http.MethodPost, path: "/api/images/tags", body: `{"path":"` + seedRel + `","tags":["x"]}`},
			{method: http.MethodDelete, path: "/api/images/tags/nonexistent", body: `{}`},
			{method: http.MethodPost, path: "/api/images/reconcile", body: `{}`},
			{method: http.MethodPost, path: "/api/images/sync/history", body: `{}`},
			{method: http.MethodPost, path: "/api/images/sync/retry", body: `{"job_ids":["missing"]}`},
			{method: http.MethodPost, path: "/api/images/retention/run", body: `{}`},
			{method: http.MethodPost, path: "/api/diagnostics/images", body: `{"model":"gpt-image-2.6","prompt":"x","confirm_quota_consumption":false}`},
			{method: http.MethodPost, path: "/api/diagnostics/pending-verifications/" + url.PathEscape(seedTaskID) + "/resolve", body: `{"action":"confirm_failed","resolution_token":"bad"}`},
		}

		for _, wr := range writeRoutes {
			// 应用 API Key Bearer 写管理端必须被 401/403 拒绝。
			keyReq := httptest.NewRequest(wr.method, originURL+wr.path, strings.NewReader(wr.body))
			keyReq.Host = "127.0.0.1:8000"
			keyReq.Header.Set("Origin", originURL)
			keyReq.Header.Set("Content-Type", "application/json")
			keyReq.Header.Set("Authorization", "Bearer "+fx.appKey)
			keyRec := httptest.NewRecorder()
			fx.handler.ServeHTTP(keyRec, keyReq)
			if keyRec.Code != http.StatusUnauthorized && keyRec.Code != http.StatusForbidden {
				t.Fatalf("API key Bearer %s %s status = %d, want 401/403 (body=%s)", wr.method, wr.path, keyRec.Code, keyRec.Body.String())
			}

			// 管理员 Cookie 缺失 X-CSRF-Token 写管理端必须返回 403。
			noCSRFRec := fx.adminJSONReq(cookie, "", wr.method, wr.path, wr.body)
			if noCSRFRec.Code != http.StatusForbidden {
				t.Fatalf("missing CSRF %s %s status = %d, want 403 (body=%s)", wr.method, wr.path, noCSRFRec.Code, noCSRFRec.Body.String())
			}
		}
	})

	// 2. 运行日志、系统日志详情投影与 POST /api/logs/delete 线格式契约。
	t.Run("logs_runtime_and_delete_wire_contract", func(t *testing.T) {
		rtRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/runtime-logs?level=warning&limit=100&offset=0", "")
		assertStatusAndJSONContentType(t, rtRec, http.StatusOK)
		rtBody := decodeJSONObject(t, rtRec)
		rtItems := assertArrayField(t, rtBody, "items")
		if len(rtItems) < 1 {
			t.Fatalf("GET /api/runtime-logs?level=warning items = %v, want >= 1", rtItems)
		}
		firstRT := rtItems[0].(map[string]any)
		assertNonEmptyStringField(t, firstRT, "id")
		assertNonEmptyStringField(t, firstRT, "time")
		assertStringField(t, firstRT, "level", "warning")
		assertNonEmptyStringField(t, firstRT, "message")
		assertNonEmptyStringField(t, firstRT, "source")
		assertNumberPresent(t, rtBody, "total")
		assertNumberField(t, rtBody, "limit", 100)
		assertNumberField(t, rtBody, "offset", 0)
		sources := assertObjectField(t, rtBody, "sources")
		assertBoolField(t, sources, "memory", true)
		if len(assertArrayField(t, sources, "files")) != 0 {
			t.Fatalf("runtime-logs sources.files = %v, want empty", sources["files"])
		}

		// 验证 /api/logs SQL 模式返回结构化 SystemLogItem 与 detail.task_id。
		logsRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/logs?type=call&limit=20&offset=0", "")
		assertStatusAndJSONContentType(t, logsRec, http.StatusOK)
		logsBody := decodeJSONObject(t, logsRec)
		assertLogsFacetsAndStatsShape(t, logsBody)
		assertStringField(t, logsBody, "facets_scope", "sql")
		assertStringField(t, logsBody, "stats_scope", "sql")
		assertStringField(t, logsBody, "total_scope", "sql")
		logItems := assertArrayField(t, logsBody, "items")
		if len(logItems) < 1 {
			t.Fatalf("GET /api/logs expected >= 1 seeded call log")
		}
		firstLog := logItems[0].(map[string]any)
		seedLogID := assertNonEmptyStringField(t, firstLog, "id")
		assertNonEmptyStringField(t, firstLog, "time")
		assertStringField(t, firstLog, "type", "call")
		assertNonEmptyStringField(t, firstLog, "summary")
		logDetailObj := assertObjectField(t, firstLog, "detail")
		assertStringField(t, logDetailObj, "task_id", seedTaskID)
		assertStringField(t, logDetailObj, "channel", "chatgpt")
		assertStringField(t, logDetailObj, "caller_kind", string(media.CallerAdminDiagnostic))

		// 删除零命中 ID：removed == 0，不推进 generation。
		noopDelRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/logs/delete", `{
			"ids": ["non-existent-log-id"]
		}`)
		assertStatusAndJSONContentType(t, noopDelRec, http.StatusOK)
		noopDelBody := decodeJSONObject(t, noopDelRec)
		assertNumberField(t, noopDelBody, "removed", 0)
		assertNumberField(t, noopDelBody, "generation", 0)
		assertNumberField(t, noopDelBody, "current_generation", 0)
		assertNumberField(t, noopDelBody, "previous_generation", 0)
		assertBoolField(t, noopDelBody, "idempotent", false)
		assertBoolField(t, noopDelBody, "degraded", false)

		// 正常删除种子日志（携带 expected_generation 与 idempotency_key），并验证幂等重放与版本冲突。
		delRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/logs/delete", `{
			"ids": ["`+seedLogID+`"],
			"expected_generation": 0,
			"idempotency_key": "idem-f4-logs-del-1"
		}`)
		assertStatusAndJSONContentType(t, delRec, http.StatusOK)
		delBody := decodeJSONObject(t, delRec)
		assertNumberField(t, delBody, "removed", 1)
		assertNumberField(t, delBody, "generation", 1)
		assertNumberField(t, delBody, "current_generation", 1)
		assertNumberField(t, delBody, "previous_generation", 0)
		assertBoolField(t, delBody, "idempotent", false)
		assertBoolField(t, delBody, "degraded", false)

		replayDelRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/logs/delete", `{
			"ids": ["`+seedLogID+`"],
			"expected_generation": 0,
			"idempotency_key": "idem-f4-logs-del-1"
		}`)
		assertStatusAndJSONContentType(t, replayDelRec, http.StatusOK)
		assertBoolField(t, decodeJSONObject(t, replayDelRec), "idempotent", true)

		conflictDelRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/logs/delete", `{
			"ids": ["another-id"],
			"expected_generation": 0
		}`)
		assertDetailError(t, conflictDelRec, http.StatusConflict, "generation_conflict")
	})

	// 3. /api/model-catalog 与 POST /api/diagnostics/images（JSON、multipart 多参考图+蒙版、未确认 400、Vivify edit 400）。
	t.Run("model_catalog_and_diagnostics_images_wire_contract", func(t *testing.T) {
		catRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/model-catalog", "")
		assertStatusAndJSONContentType(t, catRec, http.StatusOK)
		catBody := decodeJSONObject(t, catRec)
		assertStringField(t, catBody, "object", "model_catalog")
		assertStringField(t, catBody, "openai_models_endpoint", "/v1/models")
		imageModels := assertStringSliceField(t, catBody, "image_models")
		allModels := assertStringSliceField(t, catBody, "all_models")
		if len(imageModels) == 0 || len(allModels) != len(imageModels) {
			t.Fatalf("model-catalog image_models=%v all_models=%v", imageModels, allModels)
		}
		srcObj := assertObjectField(t, catBody, "source")
		assertStringField(t, srcObj, "image", "runtime")
		lines := assertArrayField(t, catBody, "lines")
		if len(lines) != 4 {
			t.Fatalf("model-catalog lines len = %d, want 4", len(lines))
		}
		for _, rawLine := range lines {
			lineObj := rawLine.(map[string]any)
			assertNonEmptyStringField(t, lineObj, "channel_id")
			assertNonEmptyStringField(t, lineObj, "line_id")
			assertBoolField(t, lineObj, "enabled", true)
			assertBoolField(t, lineObj, "wired", true)
			assertStringField(t, lineObj, "status", "ready")
			assertBoolField(t, lineObj, "supports_image", true)
			assertBoolPresent(t, lineObj, "supports_edit")
			assertNumberPresent(t, lineObj, "configured_accounts")
			assertNumberPresent(t, lineObj, "available_accounts")
			assertArrayField(t, lineObj, "models")
		}

		// 未确认消耗额度 -> 400 quota_confirmation_required，0 出站，无 task_id。
		beforeHits := fx.executor.outboundHits.Load()
		unconfirmedRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/diagnostics/images", `{
			"channel_id": "chatgpt",
			"model": "gpt-image-2.6",
			"operation": "generate",
			"prompt": "must reject without confirmation",
			"confirm_quota_consumption": false
		}`)
		assertStatusAndJSONContentType(t, unconfirmedRec, http.StatusBadRequest)
		unconfirmedDetail := assertObjectField(t, decodeJSONObject(t, unconfirmedRec), "detail")
		assertStringField(t, unconfirmedDetail, "code", "quota_confirmation_required")
		assertStringField(t, unconfirmedDetail, "type", media.ErrTypeInvalidRequest)
		assertNonEmptyStringField(t, unconfirmedDetail, "error")
		assertNumberPresent(t, unconfirmedDetail, "elapsed_ms")
		assertKeyAbsent(t, unconfirmedDetail, "task_id")
		if fx.executor.outboundHits.Load() != beforeHits {
			t.Fatalf("unconfirmed diagnostic must not trigger outbound execution")
		}

		// Vivify 不支持编辑 -> 400 unsupported_operation，0 出站。
		refPNG := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 220, G: 50, B: 50, A: 255})
		refB64 := base64.StdEncoding.EncodeToString(refPNG)
		vivEditRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/diagnostics/images", `{
			"channel_id": "vivify",
			"model": "vivify-wan-2.7-image",
			"operation": "edit",
			"prompt": "vivify edit must be rejected",
			"image": "`+refB64+`",
			"confirm_quota_consumption": true
		}`)
		assertStatusAndJSONContentType(t, vivEditRec, http.StatusBadRequest)
		vivEditDetail := assertObjectField(t, decodeJSONObject(t, vivEditRec), "detail")
		assertStringField(t, vivEditDetail, "code", media.ErrCodeUnsupportedOperation)
		assertStringField(t, vivEditDetail, "type", media.ErrTypeInvalidRequest)
		assertNumberPresent(t, vivEditDetail, "elapsed_ms")
		assertKeyAbsent(t, vivEditDetail, "task_id")
		if fx.executor.outboundHits.Load() != beforeHits {
			t.Fatalf("vivify edit diagnostic must not trigger outbound execution")
		}

		// ChatGPT multipart/form-data 多参考图有序编辑 + 首图蒙版。
		ref1 := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 10, G: 20, B: 30, A: 255})
		ref2 := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 40, G: 50, B: 60, A: 255})
		maskPNG := mustMakeTestPNG(t, 8, 8, color.RGBA{R: 0, G: 0, B: 0, A: 0})

		var mpBuf bytes.Buffer
		mpWriter := multipart.NewWriter(&mpBuf)
		_ = mpWriter.WriteField("channel_id", "chatgpt")
		_ = mpWriter.WriteField("model", "gpt-image-2.6")
		_ = mpWriter.WriteField("operation", "edit")
		_ = mpWriter.WriteField("prompt", "edit two ordered references with mask")
		_ = mpWriter.WriteField("response_format", "b64_json")
		_ = mpWriter.WriteField("n", "1")
		_ = mpWriter.WriteField("confirm_quota_consumption", "true")

		p1, err := mpWriter.CreateFormFile("image", "ref1.png")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = p1.Write(ref1)
		p2, err := mpWriter.CreateFormFile("image", "ref2.png")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = p2.Write(ref2)
		pm, err := mpWriter.CreateFormFile("mask", "mask.png")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = pm.Write(maskPNG)
		if err := mpWriter.Close(); err != nil {
			t.Fatal(err)
		}

		const originURL = "http://127.0.0.1:8000"
		mpReq := httptest.NewRequest(http.MethodPost, originURL+"/api/diagnostics/images", &mpBuf)
		mpReq.Host = "127.0.0.1:8000"
		mpReq.Header.Set("Origin", originURL)
		mpReq.Header.Set(auth.CSRFHeaderName, csrf)
		mpReq.Header.Set("Content-Type", mpWriter.FormDataContentType())
		mpReq.AddCookie(cookie)
		mpRec := httptest.NewRecorder()
		fx.handler.ServeHTTP(mpRec, mpReq)
		assertStatusAndJSONContentType(t, mpRec, http.StatusOK)

		mpBody := decodeJSONObject(t, mpRec)
		assertNonEmptyStringField(t, mpBody, "task_id")
		assertNumberPresent(t, mpBody, "created")
		assertStringField(t, mpBody, "channel_id", "chatgpt")
		assertNonEmptyStringField(t, mpBody, "line_id")
		assertStringField(t, mpBody, "model", "gpt-image-2.6")
		assertStringField(t, mpBody, "operation", "edit")
		assertNumberPresent(t, mpBody, "elapsed_ms")
		assertBoolField(t, mpBody, "replayed", false)
		assertStringField(t, mpBody, "caller_kind", string(media.CallerAdminDiagnostic))
		assertStringSliceField(t, mpBody, "saved_rels")
		assertKeyPresentString(t, mpBody, "proxy_source")
		dataArr := assertArrayField(t, mpBody, "data")
		if len(dataArr) != 1 {
			t.Fatalf("multipart diagnostic data len = %d, want 1", len(dataArr))
		}
		assertNonEmptyStringField(t, dataArr[0].(map[string]any), "b64_json")

		// 验证执行器严格按顺序收到 2 张参考图与蒙版。
		fx.executor.mu.Lock()
		gotRefs := fx.executor.lastRefBytes
		gotMask := fx.executor.lastHasMask
		fx.executor.mu.Unlock()
		if len(gotRefs) != 2 || !bytes.Equal(gotRefs[0], ref1) || !bytes.Equal(gotRefs[1], ref2) || !gotMask {
			t.Fatalf("multipart edit reference order/mask mismatch: refs=%d hasMask=%v", len(gotRefs), gotMask)
		}
	})

	// 4. 图片任务列表、详情、待核验列表（no-store）与条件裁决（成功 item 不含 resolution_token）。
	t.Run("image_tasks_detail_and_pending_verification_resolve_wire_contract", func(t *testing.T) {
		// 非法 task_id 必须 400 拒绝。
		badIDRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/image-tasks?task_id=bad..id", "")
		assertDetailError(t, badIDRec, http.StatusBadRequest, "invalid_task_id")
		assertHeaderEquals(t, badIDRec, "Cache-Control", "no-store")

		// GET /api/image-tasks
		tasksRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/image-tasks?channel=chatgpt&status=succeeded&page=1&page_size=20&task_id="+url.QueryEscape(seedTaskID), "")
		assertStatusAndJSONContentType(t, tasksRec, http.StatusOK)
		assertHeaderEquals(t, tasksRec, "Cache-Control", "no-store")
		tasksBody := decodeJSONObject(t, tasksRec)
		assertNumberField(t, tasksBody, "total", 1)
		assertNumberField(t, tasksBody, "page", 1)
		assertNumberField(t, tasksBody, "page_size", 20)
		assertNonEmptyStringField(t, tasksBody, "as_of")
		taskItems := assertArrayField(t, tasksBody, "items")
		if len(taskItems) != 1 {
			t.Fatalf("GET /api/image-tasks items len = %d, want 1", len(taskItems))
		}
		firstTask := taskItems[0].(map[string]any)
		assertStringField(t, firstTask, "task_id", seedTaskID)
		assertStringField(t, firstTask, "channel_id", "chatgpt")
		assertStringField(t, firstTask, "status", string(media.ExecStatusSucceeded))
		assertStringField(t, firstTask, "generation_state", string(media.ExecStatusSucceeded))
		assertNonEmptyStringField(t, firstTask, "settlement_state")
		assertNonEmptyStringField(t, firstTask, "recovery_state")
		ss := assertObjectField(t, firstTask, "storage_summary")
		for _, k := range []string{"total", "local_available", "staging_available", "webdav_available", "pending_sync", "sync_failed", "expired", "unavailable"} {
			assertNumberPresent(t, ss, k)
		}

		// GET /api/image-tasks/{id}
		detailRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/image-tasks/"+url.PathEscape(seedTaskID), "")
		assertStatusAndJSONContentType(t, detailRec, http.StatusOK)
		assertHeaderEquals(t, detailRec, "Cache-Control", "no-store")
		detailBody := decodeJSONObject(t, detailRec)
		assertNonEmptyStringField(t, detailBody, "as_of")
		assertStringField(t, assertObjectField(t, detailBody, "item"), "task_id", seedTaskID)
		arts := assertArrayField(t, detailBody, "artifacts")
		if len(arts) != 1 {
			t.Fatalf("GET /api/image-tasks/{id} artifacts len = %d, want 1", len(arts))
		}
		art0 := arts[0].(map[string]any)
		assertNumberField(t, art0, "image_index", 0)
		assertStringField(t, art0, "rel", seedRel)
		assertBoolField(t, art0, "local_available", true)
		assertBoolField(t, art0, "readable", true)
		assertNonEmptyStringField(t, art0, "status_code")

		settlement := assertObjectField(t, detailBody, "settlement")
		assertStringField(t, settlement, "state", "settled")
		assertBoolField(t, settlement, "task_usage_recorded", true)
		assertBoolPresent(t, settlement, "dedup_usage_settled")
		assertBoolPresent(t, settlement, "usage_entry_present")
		assertBoolPresent(t, settlement, "usage_entry_aggregated_or_pruned")
		assertNumberPresent(t, settlement, "settled_count")

		recovery := assertObjectField(t, detailBody, "recovery")
		assertNonEmptyStringField(t, recovery, "state")
		assertBoolPresent(t, recovery, "can_auto_recover")
		assertNumberPresent(t, recovery, "external_attempts")
		assertNumberPresent(t, recovery, "max_external_attempts")
		assertNumberPresent(t, recovery, "local_attempts")
		assertNumberPresent(t, recovery, "next_attempt_at")
		assertNumberPresent(t, recovery, "deadline_at")

		relLogs := assertObjectField(t, detailBody, "related_logs")
		assertArrayField(t, relLogs, "items")
		assertBoolPresent(t, relLogs, "truncated")

		// 不存在任务返回 404 task_not_found。
		notFoundRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/image-tasks/nonexistent-task-id", "")
		assertDetailError(t, notFoundRec, http.StatusNotFound, "task_not_found")
		assertHeaderEquals(t, notFoundRec, "Cache-Control", "no-store")

		// 触发两次受理不明（pending_verification）任务，分别测试 confirm_failed 与 allow_retry。
		fx.executor.setUncertain(true)
		for i := 1; i <= 2; i++ {
			uncRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/diagnostics/images", fmt.Sprintf(`{
				"channel_id": "vivify",
				"model": "vivify-wan-2.7-image",
				"operation": "generate",
				"prompt": "uncertain upstream acceptance #%d",
				"confirm_quota_consumption": true,
				"idempotency_key": "idem-f4-uncertain-%d"
			}`, i, i))
			if uncRec.Code != http.StatusBadGateway && uncRec.Code != http.StatusGatewayTimeout {
				t.Fatalf("uncertain diagnostic status = %d, want 502/504 (body=%s)", uncRec.Code, uncRec.Body.String())
			}
			uncDetail := assertObjectField(t, decodeJSONObject(t, uncRec), "detail")
			assertStringField(t, uncDetail, "code", media.ErrCodeVerificationPending)
			assertKeyAbsent(t, uncDetail, "task_id")
		}
		fx.executor.setUncertain(false)

		// GET /api/diagnostics/pending-verifications 必须返回 Cache-Control: no-store 与必填 resolution_token。
		pvRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/diagnostics/pending-verifications?channel=vivify&page=1&page_size=50", "")
		assertStatusAndJSONContentType(t, pvRec, http.StatusOK)
		assertHeaderEquals(t, pvRec, "Cache-Control", "no-store")
		pvBody := decodeJSONObject(t, pvRec)
		assertNumberField(t, pvBody, "total", 2)
		assertNumberField(t, pvBody, "page", 1)
		assertNumberField(t, pvBody, "page_size", 50)
		assertNonEmptyStringField(t, pvBody, "as_of")
		pvItems := assertArrayField(t, pvBody, "items")
		if len(pvItems) != 2 {
			t.Fatalf("pending-verifications items len = %d, want 2", len(pvItems))
		}

		pv0 := pvItems[0].(map[string]any)
		taskID0 := assertNonEmptyStringField(t, pv0, "task_id")
		token0 := assertNonEmptyStringField(t, pv0, "resolution_token")
		assertStringField(t, pv0, "source", media.PendingSourceImageTask)
		assertStringField(t, pv0, "status", string(media.ExecStatusPendingVerification))
		assertNonEmptyStringField(t, pv0, "recovery_state")

		pv1 := pvItems[1].(map[string]any)
		taskID1 := assertNonEmptyStringField(t, pv1, "task_id")
		token1 := assertNonEmptyStringField(t, pv1, "resolution_token")

		// 按精确 task_id 过滤查询待核验列表。
		pvExactRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/diagnostics/pending-verifications?task_id="+url.QueryEscape(taskID0), "")
		assertStatusAndJSONContentType(t, pvExactRec, http.StatusOK)
		assertHeaderEquals(t, pvExactRec, "Cache-Control", "no-store")
		pvExactBody := decodeJSONObject(t, pvExactRec)
		assertNumberField(t, pvExactBody, "total", 1)
		pvExactItems := assertArrayField(t, pvExactBody, "items")
		if len(pvExactItems) != 1 || pvExactItems[0].(map[string]any)["task_id"] != taskID0 {
			t.Fatalf("pending-verifications exact task_id mismatch: %#v", pvExactItems)
		}

		// 缺失/错配令牌必须 409 stale_resolution_token。
		badTokRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/diagnostics/pending-verifications/"+url.PathEscape(taskID0)+"/resolve", `{
			"action": "confirm_failed",
			"resolution_token": "`+token1+`"
		}`)
		assertStatusAndJSONContentType(t, badTokRec, http.StatusConflict)
		assertHeaderEquals(t, badTokRec, "Cache-Control", "no-store")
		assertStringField(t, assertObjectField(t, decodeJSONObject(t, badTokRec), "detail"), "code", media.ErrCodeStaleResolutionToken)

		// confirm_failed 成功裁决：响应 {item} 严格不含 resolution_token。
		resFailRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/diagnostics/pending-verifications/"+url.PathEscape(taskID0)+"/resolve", `{
			"action": "confirm_failed",
			"resolution_token": "`+token0+`",
			"reason": "verified upstream rejected request"
		}`)
		assertStatusAndJSONContentType(t, resFailRec, http.StatusOK)
		assertHeaderEquals(t, resFailRec, "Cache-Control", "no-store")
		resFailItem := assertObjectField(t, decodeJSONObject(t, resFailRec), "item")
		assertStringField(t, resFailItem, "task_id", taskID0)
		assertStringField(t, resFailItem, "status", string(media.ExecStatusFailed))
		assertKeyAbsent(t, resFailItem, "resolution_token")
		assertKeyAbsent(t, resFailItem, "recovery_state")

		// 重放旧令牌必须 409。
		replayResRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/diagnostics/pending-verifications/"+url.PathEscape(taskID0)+"/resolve", `{
			"action": "confirm_failed",
			"resolution_token": "`+token0+`"
		}`)
		if replayResRec.Code != http.StatusConflict {
			t.Fatalf("replay resolve status = %d, want 409 (body=%s)", replayResRec.Code, replayResRec.Body.String())
		}

		// allow_retry 成功裁决：响应 {item} 严格不含 resolution_token。
		resRetryRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/diagnostics/pending-verifications/"+url.PathEscape(taskID1)+"/resolve", `{
			"action": "allow_retry",
			"resolution_token": "`+token1+`",
			"reason": "release idempotency lock only"
		}`)
		assertStatusAndJSONContentType(t, resRetryRec, http.StatusOK)
		assertHeaderEquals(t, resRetryRec, "Cache-Control", "no-store")
		resRetryItem := assertObjectField(t, decodeJSONObject(t, resRetryRec), "item")
		assertStringField(t, resRetryItem, "task_id", taskID1)
		assertKeyAbsent(t, resRetryItem, "resolution_token")
	})

	// 5. 图库列表、标签读写与全局删除、存储统计、核验、历史补传同步、失败重试与保留期清理。
	t.Run("gallery_tags_storage_reconcile_sync_retention_wire_contract", func(t *testing.T) {
		// GET /api/images
		imgRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/images?channel=chatgpt&limit=24&offset=0", "")
		assertStatusAndJSONContentType(t, imgRec, http.StatusOK)
		imgBody := decodeJSONObject(t, imgRec)
		imgItems := assertArrayField(t, imgBody, "items")
		if len(imgItems) < 1 {
			t.Fatalf("GET /api/images expected >= 1 item")
		}
		assertArrayField(t, imgBody, "groups")
		assertNumberPresent(t, imgBody, "total")
		assertNumberPresent(t, imgBody, "total_size")
		counts := assertObjectField(t, imgBody, "counts")
		for _, k := range []string{"all", "image", "video", "music"} {
			assertNumberPresent(t, counts, k)
		}
		assertNumberField(t, imgBody, "retention_days", 15)
		assertNumberField(t, imgBody, "limit", 24)
		assertNumberField(t, imgBody, "offset", 0)
		assertNumberField(t, imgBody, "page", 1)
		assertNumberField(t, imgBody, "page_size", 24)
		assertNumberPresent(t, imgBody, "page_count")
		assertBoolPresent(t, imgBody, "has_more")
		assertStringField(t, imgBody, "media_type", "all")

		firstImg := imgItems[0].(map[string]any)
		for _, strKey := range []string{"rel", "path", "name", "filename", "url", "thumbnail_url", "created_at", "date", "type", "storage"} {
			assertNonEmptyStringField(t, firstImg, strKey)
		}
		for _, boolKey := range []string{"expired", "local", "webdav", "staging_available", "local_expired", "remote_expired"} {
			assertBoolPresent(t, firstImg, boolKey)
		}

		// GET /api/images/tags -> 初始为空
		tagsInitRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/images/tags", "")
		assertStatusAndJSONContentType(t, tagsInitRec, http.StatusOK)
		if len(assertStringSliceField(t, decodeJSONObject(t, tagsInitRec), "tags")) != 0 {
			t.Fatalf("initial /api/images/tags expected empty")
		}

		// POST /api/images/tags（全量替换单图标签，含 expected_generation & idempotency_key）
		setTagsRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/images/tags", `{
			"path": "`+seedRel+`",
			"tags": ["portrait", "f4-global-del"],
			"expected_generation": 0,
			"idempotency_key": "idem-f4-tags-set-1"
		}`)
		assertStatusAndJSONContentType(t, setTagsRec, http.StatusOK)
		setTagsBody := decodeJSONObject(t, setTagsRec)
		assertBoolField(t, setTagsBody, "ok", true)
		assertNumberField(t, setTagsBody, "generation", 1)
		assertNumberField(t, setTagsBody, "current_generation", 1)
		assertNumberField(t, setTagsBody, "previous_generation", 0)
		assertBoolField(t, setTagsBody, "idempotent", false)
		assertBoolField(t, setTagsBody, "degraded", false)
		gotTags := assertStringSliceField(t, setTagsBody, "tags")
		if len(gotTags) != 2 {
			t.Fatalf("POST /api/images/tags tags = %v, want 2 items", gotTags)
		}

		// DELETE /api/images/tags/{tag}（全局移除，可选 JSON 控制体）
		delTagRec := fx.adminJSONReq(cookie, csrf, http.MethodDelete, "/api/images/tags/f4-global-del", `{
			"expected_generation": 1,
			"idempotency_key": "idem-f4-tags-del-1"
		}`)
		assertStatusAndJSONContentType(t, delTagRec, http.StatusOK)
		delTagBody := decodeJSONObject(t, delTagRec)
		assertBoolField(t, delTagBody, "ok", true)
		assertNumberField(t, delTagBody, "removed_from", 1)
		assertNumberField(t, delTagBody, "generation", 2)
		assertNumberField(t, delTagBody, "current_generation", 2)
		assertNumberField(t, delTagBody, "previous_generation", 1)
		assertBoolField(t, delTagBody, "idempotent", false)
		assertBoolField(t, delTagBody, "degraded", false)

		// GET /api/images/storage
		storageRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/images/storage", "")
		assertStatusAndJSONContentType(t, storageRec, http.StatusOK)
		storageBody := decodeJSONObject(t, storageRec)
		for _, k := range []string{"disk_total_mb", "disk_used_mb", "disk_free_mb", "image_count", "image_size_mb", "image_size_bytes", "catalog_count"} {
			assertNumberPresent(t, storageBody, k)
		}
		if storageBody["image_count"].(float64) < 1 || storageBody["catalog_count"].(float64) < 1 {
			t.Fatalf("GET /api/images/storage expected image_count >= 1 and catalog_count >= 1, got %#v", storageBody)
		}

		// POST /api/images/reconcile（默认 verify_remote=false 绝不访问远端 WebDAV）
		beforeDAVReqs := fx.mockWebDAV.RequestCount()
		recLocalRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/images/reconcile", `{"verify_remote":false}`)
		assertStatusAndJSONContentType(t, recLocalRec, http.StatusOK)
		recLocalBody := decodeJSONObject(t, recLocalRec)
		assertBoolField(t, recLocalBody, "ok", true)
		assertNumberPresent(t, recLocalBody, "available")
		assertNumberField(t, recLocalBody, "missing", 0)
		assertNumberPresent(t, recLocalBody, "staging_available")
		assertNumberPresent(t, recLocalBody, "staging_missing")
		assertKeyAbsent(t, recLocalBody, "remote_scanned")
		if fx.mockWebDAV.RequestCount() != beforeDAVReqs {
			t.Fatalf("reconcile with verify_remote=false must not touch WebDAV")
		}

		// POST /api/images/sync/history：停用节点拒绝 400 node_disabled；启用节点正常入队。
		disabledSyncRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/images/sync/history", `{"node_id":"dav-disabled"}`)
		assertDetailError(t, disabledSyncRec, http.StatusBadRequest, "node_disabled")

		histRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/images/sync/history", `{"node_id":"dav-primary"}`)
		assertStatusAndJSONContentType(t, histRec, http.StatusOK)
		histBody := decodeJSONObject(t, histRec)
		assertBoolField(t, histBody, "ok", true)
		batchID := assertNonEmptyStringField(t, histBody, "batch_id")
		assertStringField(t, histBody, "node_id", "dav-primary")
		for _, k := range []string{
			"scanned", "enqueued",
			"skipped_already_synced", "skipped_already_queued",
			"skipped_no_local", "skipped_unowned",
			"skipped_expired", "skipped_other_node",
		} {
			assertNumberPresent(t, histBody, k)
		}
		if histBody["enqueued"].(float64) < 1 {
			t.Fatalf("sync/history expected enqueued >= 1, got %#v", histBody)
		}

		// 模拟远端离线消费一次，制造真实 failed 任务以验证 recent_errors 与 /api/images/sync/retry。
		fx.mockWebDAV.SetOffline(true)
		if _, err := fx.syncWorker.DrainAllDue(context.Background()); err != nil {
			t.Fatalf("DrainAllDue(offline): %v", err)
		}
		fx.mockWebDAV.SetOffline(false)

		statusFailRec := fx.adminJSONReq(cookie, csrf, http.MethodGet, "/api/images/sync/status?batch_id="+url.QueryEscape(batchID), "")
		assertStatusAndJSONContentType(t, statusFailRec, http.StatusOK)
		testkit.AssertNoSecrets(t, "GET /api/images/sync/status", statusFailRec.Body.String(), fx.davPassword)
		statusFailBody := decodeJSONObject(t, statusFailRec)
		assertBoolPresent(t, statusFailBody, "paused")
		assertStringField(t, statusFailBody, "active_batch_id", batchID)
		for _, k := range []string{
			"total", "pending", "running", "cleanup_staging", "succeeded", "failed", "paused_node_disabled",
			"batch_total", "batch_succeeded", "batch_failed", "batch_pending",
		} {
			assertNumberPresent(t, statusFailBody, k)
		}
		recentErrors := assertArrayField(t, statusFailBody, "recent_errors")
		if len(recentErrors) < 1 {
			t.Fatalf("sync/status expected >= 1 failed recent_errors after offline drain, got %#v", statusFailBody)
		}
		errItem0 := recentErrors[0].(map[string]any)
		failedJobID := assertNonEmptyStringField(t, errItem0, "job_id")
		assertNonEmptyStringField(t, errItem0, "rel")
		assertStringField(t, errItem0, "node_id", "dav-primary")
		assertNonEmptyStringField(t, errItem0, "source_kind")
		assertStringField(t, errItem0, "batch_id", batchID)
		assertStringField(t, errItem0, "status", "failed")
		assertNumberPresent(t, errItem0, "attempts")
		assertNumberPresent(t, errItem0, "max_attempts")
		assertNonEmptyStringField(t, errItem0, "last_error")
		assertNumberPresent(t, errItem0, "updated_at")

		// POST /api/images/sync/retry（按精确 job_ids 重试）并完成同步。
		retryRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/images/sync/retry", `{"job_ids":["`+failedJobID+`"]}`)
		assertStatusAndJSONContentType(t, retryRec, http.StatusOK)
		retryBody := decodeJSONObject(t, retryRec)
		assertBoolField(t, retryBody, "ok", true)
		assertNumberField(t, retryBody, "retried", 1)

		// 也验证按 rels 与全量空对象 {} 请求线格式合法。
		retryRelsRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/images/sync/retry", `{"rels":["`+seedRel+`"]}`)
		assertStatusAndJSONContentType(t, retryRelsRec, http.StatusOK)
		assertBoolField(t, decodeJSONObject(t, retryRelsRec), "ok", true)

		retryAllRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/images/sync/retry", `{}`)
		assertStatusAndJSONContentType(t, retryAllRec, http.StatusOK)
		assertBoolField(t, decodeJSONObject(t, retryAllRec), "ok", true)

		if _, err := fx.syncWorker.DrainAllDue(context.Background()); err != nil {
			t.Fatalf("DrainAllDue(online): %v", err)
		}

		// POST /api/images/reconcile（显式 verify_remote=true 访问模拟 WebDAV 复核远端副本）。
		recRemoteRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/images/reconcile", `{"verify_remote":true,"node_id":"dav-primary"}`)
		assertStatusAndJSONContentType(t, recRemoteRec, http.StatusOK)
		recRemoteBody := decodeJSONObject(t, recRemoteRec)
		assertBoolField(t, recRemoteBody, "ok", true)
		for _, k := range []string{
			"remote_scanned", "remote_verified", "remote_missing",
			"remote_mismatch", "remote_skipped_disabled", "remote_errors",
		} {
			assertNumberPresent(t, recRemoteBody, k)
		}
		if recRemoteBody["remote_verified"].(float64) < 1 {
			t.Fatalf("reconcile verify_remote=true expected remote_verified >= 1, got %#v", recRemoteBody)
		}

		// POST /api/images/retention/run
		retRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/images/retention/run", `{}`)
		assertStatusAndJSONContentType(t, retRec, http.StatusOK)
		retBody := decodeJSONObject(t, retRec)
		assertBoolField(t, retBody, "ok", true)
		report := assertObjectField(t, retBody, "report")
		assertNonEmptyStringField(t, report, "run_at")
		localRep := assertObjectField(t, report, "local")
		for _, k := range []string{"scanned", "removed", "freed_bytes", "protected_unsynced", "skipped_no_timestamp", "errors"} {
			assertNumberPresent(t, localRep, k)
		}
		remoteRep := assertObjectField(t, report, "remote")
		assertBoolPresent(t, remoteRep, "enabled")
		for _, k := range []string{
			"scanned", "candidates", "removed", "freed_bytes",
			"protected_unowned", "protected_mismatch", "protected_in_flight",
			"skipped_no_verified_at", "skipped_disabled", "errors",
		} {
			assertNumberPresent(t, remoteRep, k)
		}
		thumbRep := assertObjectField(t, report, "thumbnails")
		for _, k := range []string{"scanned", "removed", "freed_bytes", "errors"} {
			assertNumberPresent(t, thumbRep, k)
		}
	})
}

// TestF4OpenAPIPrivateMediaIsolationMatrix 验证 /images/* 与 /image-thumbnails/* GET/HEAD 私图隔离矩阵：
//   - 管理员同源 Cookie 可读 + Cross-Origin-Resource-Policy: same-origin（跨源请求拒借 Cookie）；
//   - 匿名访问 401；
//   - 归属应用 API Key 可读，其他应用 API Key 404（不泄露存在性）；
//   - 归属 Key 轮换（rotate）后旧密钥 401、新密钥保留归属可读；
//   - 归属 Key 删除后重建同名新 Key 不继承旧图归属（404）。
func TestF4OpenAPIPrivateMediaIsolationMatrix(t *testing.T) {
	fx := newF4ContractFixture(t)
	cookie, csrf, _ := performF1AdminLogin(t, fx.handler, fx.adminSecret, "10.88.4.2:44002")

	const originURL = "http://127.0.0.1:8000"

	// 1. 签发两把独立应用 Key：alpha（归属者）与 beta（他者）。
	createKey := func(name string) (id string, plaintext string) {
		t.Helper()
		rec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/keys", `{
			"name": "`+name+`",
			"enabled": true,
			"allowed_channels": ["chatgpt"]
		}`)
		assertStatusAndJSONContentType(t, rec, http.StatusOK)
		body := decodeJSONObject(t, rec)
		plaintext = assertNonEmptyStringField(t, body, "key")
		id = assertNonEmptyStringField(t, assertObjectField(t, body, "item"), "id")
		return id, plaintext
	}
	alphaID, alphaKey := createKey("iso-alpha-owner")
	_, betaKey := createKey("iso-beta-other")

	// 2. 用 alphaKey 通过真实 /v1/images/generations 产出归属 alphaID 的私图。
	genReq := httptest.NewRequest(http.MethodPost, originURL+"/v1/images/generations", strings.NewReader(`{
		"model": "gpt-image-2.6",
		"prompt": "private media isolation matrix image",
		"response_format": "url",
		"n": 1
	}`))
	genReq.Host = "127.0.0.1:8000"
	genReq.Header.Set("Authorization", "Bearer "+alphaKey)
	genReq.Header.Set("Content-Type", "application/json")
	genRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(genRec, genReq)
	assertStatusAndJSONContentType(t, genRec, http.StatusOK)
	genBody := decodeJSONObject(t, genRec)
	genData := assertArrayField(t, genBody, "data")
	if len(genData) != 1 {
		t.Fatalf("/v1/images/generations data len = %d, want 1", len(genData))
	}
	rawImgURL := assertNonEmptyStringField(t, genData[0].(map[string]any), "url")
	parsedImgURL, err := url.Parse(rawImgURL)
	if err != nil {
		t.Fatalf("parse image url %q: %v", rawImgURL, err)
	}
	if !strings.HasPrefix(parsedImgURL.Path, "/images/") {
		t.Fatalf("unexpected generated image path %q", parsedImgURL.Path)
	}
	rel := strings.TrimPrefix(parsedImgURL.Path, "/images/")
	mediaPaths := []string{
		"/images/" + rel,
		"/image-thumbnails/" + rel,
	}

	assertMediaStatus := func(label string, method, path string, setupReq func(*http.Request), wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, originURL+path, nil)
		req.Host = "127.0.0.1:8000"
		if setupReq != nil {
			setupReq(req)
		}
		rec := httptest.NewRecorder()
		fx.handler.ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("%s %s %s status = %d, want %d (body=%q)", label, method, path, rec.Code, wantStatus, rec.Body.String())
		}
		if method == http.MethodHead {
			assertHeadEmpty(t, rec, wantStatus)
		} else if wantStatus == http.StatusOK {
			if rec.Body.Len() == 0 {
				t.Fatalf("%s %s %s returned empty image body", label, method, path)
			}
			if !strings.HasPrefix(rec.Header().Get("Content-Type"), "image/") {
				t.Fatalf("%s %s %s Content-Type = %q, want image/*", label, method, path, rec.Header().Get("Content-Type"))
			}
		}
		return rec
	}

	// 3. 管理员同源 Cookie 可读 + CORP: same-origin 且无 ACAO；跨源禁止借 Cookie。
	for _, p := range mediaPaths {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			rec := assertMediaStatus("admin-same-origin", method, p, func(r *http.Request) {
				r.AddCookie(cookie)
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			}, http.StatusOK)
			assertHeaderEquals(t, rec, "Cross-Origin-Resource-Policy", "same-origin")
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
				t.Fatalf("admin same-origin %s %s must not emit ACAO, got %q", method, p, got)
			}

			// 跨源 Sec-Fetch-Site: cross-site 带管理员 Cookie 必须拒借 Cookie 返回 401。
			assertMediaStatus("admin-cross-site-blocked", method, p, func(r *http.Request) {
				r.AddCookie(cookie)
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			}, http.StatusUnauthorized)
		}
	}

	// 4. 匿名访问必须 401。
	for _, p := range mediaPaths {
		assertMediaStatus("anonymous", http.MethodGet, p, nil, http.StatusUnauthorized)
		assertMediaStatus("anonymous", http.MethodHead, p, nil, http.StatusUnauthorized)
	}

	// 5. 归属 Key 可读 200，其他 Key 404。
	for _, p := range mediaPaths {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			assertMediaStatus("owner-alpha", method, p, func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+alphaKey)
			}, http.StatusOK)
			assertMediaStatus("other-beta", method, p, func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+betaKey)
			}, http.StatusNotFound)
		}
	}

	// 6. 轮换 alphaKey 后：旧密钥 401，新密钥保留归属可读 200。
	rotRec := fx.adminJSONReq(cookie, csrf, http.MethodPost, "/api/keys/"+url.PathEscape(alphaID)+"/rotate", `{}`)
	assertStatusAndJSONContentType(t, rotRec, http.StatusOK)
	rotatedAlphaKey := assertNonEmptyStringField(t, decodeJSONObject(t, rotRec), "key")

	for _, p := range mediaPaths {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			assertMediaStatus("revoked-pre-rotate-alpha", method, p, func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+alphaKey)
			}, http.StatusUnauthorized)
			assertMediaStatus("rotated-alpha-keeps-ownership", method, p, func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+rotatedAlphaKey)
			}, http.StatusOK)
		}
	}

	// 7. 删除 alphaID 并以完全相同的 name 新建密钥：旧密钥 401，同名新密钥 404（绝不继承归属），管理员仍可读 200。
	delRec := fx.adminJSONReq(cookie, csrf, http.MethodDelete, "/api/keys/"+url.PathEscape(alphaID), `{}`)
	assertStatusAndJSONContentType(t, delRec, http.StatusOK)

	newSameNameID, newSameNameKey := createKey("iso-alpha-owner")
	if newSameNameID == alphaID {
		t.Fatalf("recreated same-name key must receive a new opaque ID, got same %q", newSameNameID)
	}

	for _, p := range mediaPaths {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			assertMediaStatus("deleted-alpha-revoked", method, p, func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+rotatedAlphaKey)
			}, http.StatusUnauthorized)
			assertMediaStatus("recreated-same-name-no-inherit", method, p, func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+newSameNameKey)
			}, http.StatusNotFound)
			assertMediaStatus("admin-still-readable", method, p, func(r *http.Request) {
				r.AddCookie(cookie)
			}, http.StatusOK)
		}
	}
}

func assertKeyPresentString(t *testing.T, obj map[string]any, key string) {
	t.Helper()
	val, ok := obj[key]
	if !ok {
		t.Fatalf("missing string field %q in %#v", key, obj)
	}
	if _, isStr := val.(string); !isStr {
		t.Fatalf("field %q = %T (%v), want string", key, val, val)
	}
}

// TestF4OpenAPIModelCatalogEmptyPoolContract 回归验证空号池（0 账号）下 GET /api/model-catalog 的真实线格式：
// Go internal/channels/catalog.go 在 0 账号时会序列化 "all_models": null、"image_models": [] 与 source.image="empty"，
// 确保与 OpenAPI 3.1 ["array", "null"] 及前端 schemas.ts 归一化契约严格对齐。
func TestF4OpenAPIModelCatalogEmptyPoolContract(t *testing.T) {
	root := t.TempDir()
	const adminPass = "f4-empty-pool-admin-pass-7788"

	cfgPath := filepath.Join(root, "config.json")
	cfgPayload := map[string]any{
		"auth-key": adminPass,
		"channels": map[string]any{
			"chatgpt": map[string]any{"enabled": true},
			"vivify":  map[string]any{"enabled": true},
			"igly":    map[string]any{"enabled": true},
		},
	}
	rawCfg, err := json.Marshal(cfgPayload)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfgStore, err := config.Load(config.LoadOptions{
		Path:    cfgPath,
		Version: "3.1.0-f4-empty",
		Env:     testkit.CleanEnv(nil),
	})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	reg := channels.Default()
	emptyPool := accounts.NewPoolFromRaw(nil, accounts.PoolConfig{})
	srv := NewServer(Options{
		Config:   cfgStore,
		Storage:  storage.Memory{Accounts: nil},
		Channels: reg,
		Accounts: emptyPool,
		WiredChannels: map[string]bool{
			"chatgpt:web":   true,
			"chatgpt:codex": true,
			"vivify:vivify": true,
			"igly:igly":     true,
		},
	})
	handler := srv.Handler()

	cookie, _, _ := performF1AdminLogin(t, handler, adminPass, "10.88.4.9:44009")

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8000/api/model-catalog", nil)
	req.Host = "127.0.0.1:8000"
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	assertStatusAndJSONContentType(t, rec, http.StatusOK)
	body := decodeJSONObject(t, rec)
	assertStringField(t, body, "object", "model_catalog")
	assertStringField(t, body, "openai_models_endpoint", "/v1/models")
	assertStringField(t, assertObjectField(t, body, "source"), "image", "empty")

	// 0 账号时 image_models 为空数组 []
	if got := assertStringSliceField(t, body, "image_models"); len(got) != 0 {
		t.Fatalf("empty pool image_models = %v, want []", got)
	}

	// 0 账号时 all_models 必须存在且为 JSON null（或空数组）；实测 Go 序列化为 null
	allModelsRaw, exists := body["all_models"]
	if !exists {
		t.Fatalf("empty pool GET /api/model-catalog missing all_models key: %#v", body)
	}
	if allModelsRaw != nil {
		if arr, ok := allModelsRaw.([]any); !ok || len(arr) != 0 {
			t.Fatalf("empty pool all_models = %#v, want null or []", allModelsRaw)
		}
	}

	lines := assertArrayField(t, body, "lines")
	if len(lines) != 4 {
		t.Fatalf("empty pool lines len = %d, want 4", len(lines))
	}
	for _, rawLine := range lines {
		lineObj := rawLine.(map[string]any)
		assertStringField(t, lineObj, "status", "unconfigured")
		assertNumberField(t, lineObj, "configured_accounts", 0)
		assertNumberField(t, lineObj, "available_accounts", 0)
	}
}

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/tasks"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// c03ImmediateImageExecutor 为 C03 测试提供即时返回合法 PNG 或可切换失败的离线模拟生图执行器。
type c03ImmediateImageExecutor struct {
	mu      sync.Mutex
	png     []byte
	nextErr error
}

func (e *c03ImmediateImageExecutor) SetNextErr(err error) {
	e.mu.Lock()
	e.nextErr = err
	e.mu.Unlock()
}

func (e *c03ImmediateImageExecutor) Execute(_ context.Context, _ media.ProviderRequest) (media.ProviderOutput, error) {
	e.mu.Lock()
	err := e.nextErr
	e.nextErr = nil
	pngCopy := append([]byte(nil), e.png...)
	e.mu.Unlock()
	if err != nil {
		return media.ProviderOutput{}, err
	}
	return media.ProviderOutput{
		Images: []media.ProviderImageOutput{{
			Bytes:       pngCopy,
			ContentType: "image/png",
		}},
	}, nil
}

// c03FakeLogicBackupController 为 C03 审计测试提供离线可控的 LogicBackupController：
// 支持真实磁盘备份文件下载、预检与恢复期调用 MarkInterruptedOperations + BumpConsoleGenerationTx。
type c03FakeLogicBackupController struct {
	mu           sync.Mutex
	dir          string
	sqlStore     *storage.SQLStore
	opsStore     *ops.Store
	archiveID    string
	archiveFile  string
	archiveBytes []byte
}

func newC03FakeLogicBackupController(t *testing.T, sqlStore *storage.SQLStore, opsStore *ops.Store) *c03FakeLogicBackupController {
	t.Helper()
	dir := t.TempDir()
	archiveID := "bak_c03_logic_001"
	archiveFile := "jovemage-v3-c03-test.zip"
	payload := []byte("PK\x03\x04c03-fake-backup-archive-bytes-for-download-audit-check")
	if err := os.WriteFile(filepath.Join(dir, archiveFile), payload, 0o600); err != nil {
		t.Fatalf("write fake backup archive: %v", err)
	}
	return &c03FakeLogicBackupController{
		dir:          dir,
		sqlStore:     sqlStore,
		opsStore:     opsStore,
		archiveID:    archiveID,
		archiveFile:  archiveFile,
		archiveBytes: payload,
	}
}

func (c *c03FakeLogicBackupController) BackupDir() string { return c.dir }

func (c *c03FakeLogicBackupController) List(context.Context) ([]backup.LogicBackupSummary, error) {
	return []backup.LogicBackupSummary{{
		ID:            c.archiveID,
		FileName:      c.archiveFile,
		FormatVersion: backup.LogicFormatVersion,
		SizeBytes:     int64(len(c.archiveBytes)),
	}}, nil
}

func (c *c03FakeLogicBackupController) Create(_ context.Context, includeImages bool, passphrase string) (backup.LogicBackupSummary, error) {
	return backup.LogicBackupSummary{
		ID:            c.archiveID,
		FileName:      c.archiveFile,
		FormatVersion: backup.LogicFormatVersion,
		SizeBytes:     int64(len(c.archiveBytes)),
		IncludeImages: includeImages,
		Encrypted:     strings.TrimSpace(passphrase) != "",
	}, nil
}

func (c *c03FakeLogicBackupController) ResolveDownloadPath(idOrFileName string) (string, string, error) {
	trimmed := strings.TrimSpace(idOrFileName)
	if trimmed != c.archiveID && trimmed != c.archiveFile {
		return "", "", os.ErrNotExist
	}
	return filepath.Join(c.dir, c.archiveFile), c.archiveFile, nil
}

func (c *c03FakeLogicBackupController) SaveUploaded(_ context.Context, r io.Reader, originalName string, maxBytes int64) (backup.LogicBackupSummary, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return backup.LogicBackupSummary{}, err
	}
	name := strings.TrimSpace(originalName)
	if name == "" {
		name = "uploaded-c03.zip"
	}
	return backup.LogicBackupSummary{
		ID:            "bak_c03_uploaded_01",
		FileName:      name,
		FormatVersion: backup.LogicFormatVersion,
		SizeBytes:     int64(len(data)),
	}, nil
}

func (c *c03FakeLogicBackupController) Inspect(_ context.Context, idOrFileName string, passphrase string) (*backup.LogicRestorePreview, error) {
	if strings.TrimSpace(idOrFileName) != c.archiveID && strings.TrimSpace(idOrFileName) != c.archiveFile {
		return nil, os.ErrNotExist
	}
	return &backup.LogicRestorePreview{
		Encrypted:     strings.TrimSpace(passphrase) != "",
		ArchiveSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Manifest: backup.LogicManifest{
			BackupID:      c.archiveID,
			FormatVersion: backup.LogicFormatVersion,
			Mode:          backup.LogicModeDataOnly,
			SourceBackend: storage.BackendSQLite,
		},
	}, nil
}

func (c *c03FakeLogicBackupController) Restore(ctx context.Context, req LogicRestoreRequest) (backup.LogicRestoreResult, error) {
	if strings.TrimSpace(req.IDOrFileName) != c.archiveID && strings.TrimSpace(req.IDOrFileName) != c.archiveFile {
		return backup.LogicRestoreResult{}, os.ErrNotExist
	}
	// 真实模拟恢复过程：维护排空调用 MarkInterruptedOperations(paused_for_maintenance)，随后推进 console_generation。
	if c.opsStore != nil {
		if _, err := c.opsStore.MarkInterruptedOperations(ctx, "paused_for_maintenance"); err != nil {
			return backup.LogicRestoreResult{}, err
		}
	}
	if c.sqlStore != nil {
		if err := c.sqlStore.WithTx(ctx, func(tx *gorm.DB) error {
			_, err := c.sqlStore.BumpConsoleGenerationTx(tx, time.Now().UnixMilli())
			return err
		}); err != nil {
			return backup.LogicRestoreResult{}, err
		}
	}
	return backup.LogicRestoreResult{
		BackupID:         c.archiveID,
		FormatVersion:    backup.LogicFormatVersion,
		Mode:             backup.LogicModeDataOnly,
		SourceBackend:    storage.BackendSQLite,
		TargetBackend:    storage.BackendSQLite,
		ArchiveSHA256:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		SafetySnapshotID: "bak_safety_001",
	}, nil
}

// c03AuditFixture 装配一套完整离线 SQLite 后端服务器（全 11 审计模块与外部 /v1 能力），用于 A11/A12/A13 集成验收。
type c03AuditFixture struct {
	t               *testing.T
	adminPass       string
	dataDir         string
	cfgStore        *config.Store
	sqlStore        *storage.SQLStore
	opsStore        *ops.Store
	accDomain       *accounts.SQLAccountsDomain
	accRepo         *accounts.SQLAccountsRepository
	grpRepo         accounts.AccountGroupRepository
	pool            *accounts.Pool
	keysRepo        *auth.SQLKeyRepository
	ipPolicy        *auth.SQLIPPolicyStore
	proxyReg        *proxy.GroupRegistry
	logsRepo        *logs.SQLLogsDomain
	usageRepo       *usage.SQLUsageDomain
	galleryTags     *media.SQLGalleryTagDomain
	sqlCatalog      *media.SQLCatalog
	replicaMgr      *media.ReplicaManager
	syncWorker      *media.MediaSyncWorker
	retentionRunner *media.RetentionRunner
	imgService      *media.ImageService
	mockExec        *c03ImmediateImageExecutor
	backupCtrl      *c03FakeLogicBackupController
	jobEngine       *ops.AccountJobEngine
	srv             *Server
	handler         http.Handler
}

func newC03AuditFixture(t *testing.T, adminPass string) *c03AuditFixture {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	cfgPath := filepath.Join(dataDir, "config.json")
	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, map[string]any{
		config.InstanceIDKey:        "inst_c03_audit_e2e",
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: hash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
		"image_model_name":          "gpt-image-2.6",
		"log_levels":                []string{"info", "error"},
	}); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}
	cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	sqlStore := openP3TestSQLStore(t)
	opsStore := ops.NewStore(sqlStore)
	reg := channels.Default()
	clock := testkit.NewManualClock(time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC))

	proxyReg := proxy.NewGroupRegistry()
	pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{})
	accDomain := accounts.NewSQLAccountsDomain(sqlStore, proxyReg, pool)
	accDomain.SetChannelRegistry(reg)
	accDomain.SetConfigStore(cfgStore)
	accRepo := accounts.NewSQLAccountsRepository(accDomain)
	grpRepo := accounts.FromSQLAccountDomain(accDomain)

	keysRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         sqlStore,
		Registry:      reg,
		IsAdminSecret: cfgStore.VerifyAdminPassword,
	})
	ipPolicy := auth.NewSQLIPPolicyStore(sqlStore, auth.SQLIPPolicyOptions{})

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
	galleryTags, err := media.NewSQLGalleryTagDomain(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLGalleryTagDomain: %v", err)
	}
	remoteAdapter := newF4WebDAVRemoteAdapter()
	replicaMgr, err := media.NewReplicaManager(media.ReplicaManagerConfig{
		SQLStore:        sqlStore,
		Catalog:         sqlCat,
		Blobs:           blobs,
		Staging:         staging,
		Thumbnails:      thumbs,
		Remote:          remoteAdapter,
		StorageConfig:   cfgStore.ImageStorageConfig,
		MaxSyncAttempts: 1,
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
		MaxAttempts:   1,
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
	execStore, err := media.NewSQLExecutionStore(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLExecutionStore: %v", err)
	}
	samplePNG := mustMakeTestPNG(t, 16, 16, color.RGBA{R: 32, G: 128, B: 220, A: 255})
	mockUpstream := &c03ImmediateImageExecutor{png: samplePNG}
	gallery := &media.Gallery{
		Catalog:  sqlCat,
		Tags:     sqlTags,
		Blobs:    blobs,
		Replicas: replicaMgr,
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
		Executor:         mockUpstream,
		Pool:             pool,
		Gallery:          *gallery,
		UsageRepo:        usageRepo,
		CallLogs:         logsRepo,
		ReplicaManager:   replicaMgr,
		Now:              clock.Now,
		MaintenanceEpoch: sqlStore.MaintenanceEpoch,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}

	backupCtrl := newC03FakeLogicBackupController(t, sqlStore, opsStore)
	taskMgr := tasks.NewManager()

	var srv *Server
	jobEngine := ops.NewAccountJobEngine(ops.AccountJobEngineConfig{
		Store: opsStore,
		ResolveScope: func(rctx context.Context, scope ops.AccountScope) (ops.ResolvedScope, error) {
			return srv.ResolveAccountScope(rctx, scope)
		},
		SetAccountEnabled: func(bctx context.Context, accountID string, enabled bool) (ops.AccountActionOutcome, error) {
			act := "disable"
			if enabled {
				act = "enable"
			}
			res, err := accRepo.BatchUpdate(bctx, accounts.AccountBatchUpdateInput{
				AccountIDs: []string{accountID}, HasAccountIDs: true, Action: act,
			}, accounts.WriteMeta{}, accounts.Actor{ID: "admin-job"})
			if err != nil {
				return ops.AccountActionOutcome{Status: ops.ItemStatusFailed, ReasonCode: "err", Message: err.Error()}, nil
			}
			if res.Updated == 0 {
				return ops.AccountActionOutcome{Status: ops.ItemStatusSkipped, ReasonCode: "already"}, nil
			}
			return ops.AccountActionOutcome{Status: ops.ItemStatusSucceeded}, nil
		},
	})
	if err := jobEngine.Start(ctx); err != nil {
		t.Fatalf("jobEngine.Start: %v", err)
	}
	t.Cleanup(func() { _ = jobEngine.Close() })

	srv = NewServer(Options{
		Config:         cfgStore,
		Storage:        sqlStore,
		OpsStore:       opsStore,
		AccountJobs:    jobEngine,
		Accounts:       pool,
		AccountsRepo:   accRepo,
		AccountGroups:  grpRepo,
		Keys:           keysRepo,
		IPPolicyStore:  ipPolicy,
		IPAccessPolicy: NewSQLIPAccessPolicyProvider(ipPolicy),
		Proxy:          proxyReg,
		LogsRepo:       logsRepo,
		UsageRepo:      usageRepo,
		Media:          gallery,
		GalleryTags:    galleryTags,
		MediaSync:      syncWorker,
		MediaRetention: retentionRunner,
		ImageService:   imgService,
		LogicBackup:    backupCtrl,
		Tasks:          taskMgr,
		DataDir:        dataDir,
	})
	ipPolicy.SetOnTrustedProxiesChange(func(cidrs []string) {
		_ = srv.SetTrustedProxies(cidrs)
	})

	return &c03AuditFixture{
		t:               t,
		adminPass:       adminPass,
		dataDir:         dataDir,
		cfgStore:        cfgStore,
		sqlStore:        sqlStore,
		opsStore:        opsStore,
		accDomain:       accDomain,
		accRepo:         accRepo,
		grpRepo:         grpRepo,
		pool:            pool,
		keysRepo:        keysRepo,
		ipPolicy:        ipPolicy,
		proxyReg:        proxyReg,
		logsRepo:        logsRepo,
		usageRepo:       usageRepo,
		galleryTags:     galleryTags,
		sqlCatalog:      sqlCat,
		replicaMgr:      replicaMgr,
		syncWorker:      syncWorker,
		retentionRunner: retentionRunner,
		imgService:      imgService,
		mockExec:        mockUpstream,
		backupCtrl:      backupCtrl,
		jobEngine:       jobEngine,
		srv:             srv,
		handler:         srv.Handler(),
	}
}

type c03AdminSession struct {
	cookie *http.Cookie
	csrf   string
}

func (f *c03AuditFixture) login(password string, remoteAddr string, extraHeaders map[string]string) (*httptest.ResponseRecorder, *c03AdminSession) {
	f.t.Helper()
	bodyBytes, _ := json.Marshal(map[string]string{"password": password})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/login", bytes.NewReader(bodyBytes))
	req.Host = "127.0.0.1"
	req.Header.Set("Content-Type", "application/json")
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return rec, nil
	}
	var payload struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	var sessCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			sessCookie = c
			break
		}
	}
	return rec, &c03AdminSession{cookie: sessCookie, csrf: payload.CSRFToken}
}

func (f *c03AuditFixture) doAdmin(sess *c03AdminSession, method, path, body string, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	req.Host = "127.0.0.1"
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if sess != nil && sess.cookie != nil {
		req.AddCookie(sess.cookie)
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Origin", "http://127.0.0.1")
		if sess != nil && sess.csrf != "" {
			req.Header.Set("X-CSRF-Token", sess.csrf)
		}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f *c03AuditFixture) listOps(sess *c03AdminSession, rawQuery string) ops.ListOperationsResult {
	f.t.Helper()
	path := "/api/admin-operations"
	if rawQuery != "" {
		path += "?" + rawQuery
	}
	rec := f.doAdmin(sess, http.MethodGet, path, "", "", nil)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body.String())
	}
	var out ops.ListOperationsResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		f.t.Fatalf("decode ListOperationsResult: %v", err)
	}
	return out
}

func (f *c03AuditFixture) countAllOpsDB() int64 {
	f.t.Helper()
	var n int64
	if err := f.sqlStore.DB().Model(&storage.AdminOperationRow{}).Count(&n).Error; err != nil {
		f.t.Fatalf("count jm_admin_operations: %v", err)
	}
	return n
}

// TestC03AdminRouteAuditCoverageGuard 硬门禁遍历真实 Gin 路由表全部 /auth/* 与 /api/* 路由：
//   - 每条写路由（POST/PUT/PATCH/DELETE）与有副作用下载 GET /api/backups/:id/download 均须显式登记在 adminRouteAuditCatalog；
//   - 全部 73 条纯只读 GET/HEAD 路由严禁误登记；
//   - 同步校验 GET/HEAD /api/admin-operations 的严格查询参数门禁与 global_active 字段。
func TestC03AdminRouteAuditCoverageGuard(t *testing.T) {
	srv := NewServer(Options{})
	actualOps, _, err := extractCanonicalAdminRoutes(srv.buildEngine().Routes())
	if err != nil {
		t.Fatalf("extractCanonicalAdminRoutes failed: %v", err)
	}

	catalog := adminRouteAuditCatalog()
	catalogMap := make(map[openAPIOperationKey]AdminRouteAuditEntry, len(catalog))
	for _, entry := range catalog {
		key := openAPIOperationKey{Method: entry.Method, Path: normalizeGinPathParams(entry.Path)}
		if _, dup := catalogMap[key]; dup {
			t.Fatalf("duplicate entry in adminRouteAuditCatalog: %s", key)
		}
		if strings.TrimSpace(entry.Reason) == "" {
			t.Fatalf("catalog entry %s missing reason", key)
		}
		if entry.Strategy != AuditStrategyC02Native && entry.Strategy != AuditStrategyExcludedRead {
			if strings.TrimSpace(entry.Module) == "" || strings.TrimSpace(entry.Action) == "" {
				t.Fatalf("audited catalog entry %s missing module/action: %+v", key, entry)
			}
		}
		if _, exists := actualOps[key]; !exists {
			t.Fatalf("adminRouteAuditCatalog contains non-existent route %s", key)
		}
		catalogMap[key] = entry
	}

	var missingWriteRoutes []string
	var auditedCount, c02NativeCount, excludedPreviewCount, pureReadCount int
	for op := range actualOps {
		entry, inCatalog := catalogMap[op]
		isSideEffectDownload := op.Method == http.MethodGet && op.Path == "/api/backups/{id}/download"
		isWriteMethod := op.Method != http.MethodGet && op.Method != http.MethodHead

		if isWriteMethod || isSideEffectDownload {
			if !inCatalog {
				missingWriteRoutes = append(missingWriteRoutes, op.String())
				continue
			}
			switch entry.Strategy {
			case AuditStrategySQLTx, AuditStrategyTwoPhaseStrict, AuditStrategyNoBlockLogout, AuditStrategyPostBestEffort:
				auditedCount++
			case AuditStrategyC02Native:
				c02NativeCount++
			case AuditStrategyExcludedRead:
				excludedPreviewCount++
			default:
				t.Fatalf("unknown audit strategy %q for %s", entry.Strategy, op)
			}
		} else {
			if inCatalog {
				t.Fatalf("pure read-only route %s must NOT be registered in adminRouteAuditCatalog", op)
			}
			pureReadCount++
		}
	}
	if len(missingWriteRoutes) > 0 {
		sort.Strings(missingWriteRoutes)
		t.Fatalf("unregistered admin write/download routes (must wire audit & register in adminRouteAuditCatalog): %v", missingWriteRoutes)
	}
	if auditedCount != 46 || c02NativeCount != 2 || excludedPreviewCount != 1 || pureReadCount != 79 {
		t.Fatalf("unexpected route audit partition: audited=%d (want 46), c02_native=%d (want 2), excluded_preview=%d (want 1), pure_read=%d (want 79)",
			auditedCount, c02NativeCount, excludedPreviewCount, pureReadCount)
	}

	// 验证 GET/HEAD /api/admin-operations 严格查询参数校验与 global_active。
	fix := newC03AuditFixture(t, "c03-guard-admin-pass-123")
	loginRec, sess := fix.login(fix.adminPass, "127.0.0.1:41001", nil)
	if loginRec.Code != http.StatusOK || sess == nil {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}

	// 未知查询参数、重复查询参数、缺 module 的 idempotency_key、非法 actor_type 一律 400 invalid_request。
	for _, badQuery := range []string{
		"unknown_param=1",
		"module=keys&module=auth",
		"idempotency_key=abc123",
		"actor_type=superuser",
		"status=bogus",
		"kind=unknown",
	} {
		rec := fix.doAdmin(sess, http.MethodGet, "/api/admin-operations?"+badQuery, "", "", nil)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_request"`) {
			t.Fatalf("GET /api/admin-operations?%s = %d %s, want 400 invalid_request", badQuery, rec.Code, rec.Body.String())
		}
		headRec := fix.doAdmin(sess, http.MethodHead, "/api/admin-operations?"+badQuery, "", "", nil)
		if headRec.Code != http.StatusBadRequest || headRec.Body.Len() != 0 {
			t.Fatalf("HEAD /api/admin-operations?%s = %d bodyLen=%d, want 400 empty", badQuery, headRec.Code, headRec.Body.Len())
		}
	}

	// 构造一条 settings running 活跃操作，校验按 module=auth 筛选时 global_active 仍为 1。
	runningOp, err := fix.opsStore.BeginSyncOperation(context.Background(), ops.SyncOperationInput{
		Module: "settings", Action: "settings_update", ActorType: "admin", ActorID: "admin",
		IdempotencyKey: "guard-idem-01", RequestFingerprint: "guard-fp-01", Summary: "配置进行中",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation: %v", err)
	}
	res := fix.listOps(sess, "module=auth&actor_type=admin")
	if res.GlobalActive != 1 {
		t.Fatalf("GET /api/admin-operations?module=auth global_active = %d, want 1", res.GlobalActive)
	}
	if res.Summary.Active != 0 {
		t.Fatalf("GET /api/admin-operations?module=auth summary.active = %d, want 0", res.Summary.Active)
	}
	byID := fix.listOps(sess, "operation_id="+url.QueryEscape(runningOp.OperationID))
	if byID.Total != 1 || byID.Items[0].OperationID != runningOp.OperationID {
		t.Fatalf("operation_id query failed: %+v", byID)
	}
	byIdem := fix.listOps(sess, "module=settings&idempotency_key=guard-idem-01")
	if byIdem.Total != 1 || byIdem.Items[0].OperationID != runningOp.OperationID {
		t.Fatalf("idempotency_key query failed: %+v", byIdem)
	}
	headOK := fix.doAdmin(sess, http.MethodHead, "/api/admin-operations?module=auth", "", "", nil)
	if headOK.Code != http.StatusOK || headOK.Body.Len() != 0 {
		t.Fatalf("HEAD /api/admin-operations = %d bodyLen=%d, want 200 empty", headOK.Code, headOK.Body.Len())
	}
}

// TestC03A11_AllModulesOutcomesDiffsDeletionSnapshotsAndNoDoubleCount 完整验收 A11：
//   - 覆盖 auth/accounts/keys/security/settings/proxy/gallery/storage/logs/backups/diagnostics 全部模块；
//   - 涵盖 succeeded / rejected / partial / failed 状态、脱敏差异、可信来源 IP、删后仍可回查操作事实；
//   - 校验 GET /api/backups/:id/download 记录服务端传输字节而 HEAD 零写入；
//   - 校验 POST /api/backups/restore 推进代次后新代次关联核验；
//   - 校验 C02 异步批次与任务日志计数完全一致且零双写。
func TestC03A11_AllModulesOutcomesDiffsDeletionSnapshotsAndNoDoubleCount(t *testing.T) {
	fix := newC03AuditFixture(t, "c03-a11-pass-initial-99")
	loginRec, sess := fix.login(fix.adminPass, "127.0.0.1:42001", map[string]string{
		"X-Forwarded-For": "203.0.113.199", // 未配置可信代理前必须忽略伪造 XFF！
	})
	if loginRec.Code != http.StatusOK || sess == nil {
		t.Fatalf("initial login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}

	// 1. 核验 auth.login 记录真实可信来源 127.0.0.1（而非伪造的 203.0.113.199）。
	authList := fix.listOps(sess, "module=auth&action=login")
	if authList.Total != 1 || authList.Items[0].SourceIP != "127.0.0.1" {
		t.Fatalf("auth.login source_ip mismatch: total=%d items=%+v", authList.Total, authList.Items)
	}

	// 2. auth.password_change：先错密码 rejected，再正确改密 succeeded + 撤销会话并重新登录。
	badPwdRec := fix.doAdmin(sess, http.MethodPost, "/api/auth/password",
		`{"current_password":"wrong-password","new_password":"c03-a11-pass-rotated-88"}`, "127.0.0.1:42002", nil)
	if badPwdRec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password = %d, want 401", badPwdRec.Code)
	}
	newPass := "c03-a11-pass-rotated-88"
	okPwdRec := fix.doAdmin(sess, http.MethodPost, "/api/auth/password",
		fmt.Sprintf(`{"current_password":%q,"new_password":%q}`, fix.adminPass, newPass), "127.0.0.1:42003", nil)
	if okPwdRec.Code != http.StatusOK {
		t.Fatalf("password_change = %d %s", okPwdRec.Code, okPwdRec.Body.String())
	}
	fix.adminPass = newPass
	loginRec2, sess := fix.login(newPass, "127.0.0.1:42004", nil)
	if loginRec2.Code != http.StatusOK || sess == nil {
		t.Fatalf("re-login after password change failed: %d %s", loginRec2.Code, loginRec2.Body.String())
	}

	// 3. security.ip_policy_update：配置 127.0.0.1/32 为可信代理，先测试非法 CIDR rejected，再成功提交。
	badIPRec := fix.doAdmin(sess, http.MethodPost, "/api/security/ip-policy",
		`{"ip_allow":["not-a-cidr"]}`, "127.0.0.1:42005", nil)
	if badIPRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid CIDR = %d, want 400", badIPRec.Code)
	}
	okIPRec := fix.doAdmin(sess, http.MethodPost, "/api/security/ip-policy",
		`{"trusted_proxies":["127.0.0.1/32"]}`, "127.0.0.1:42006", nil)
	if okIPRec.Code != http.StatusOK {
		t.Fatalf("ip_policy_update = %d %s", okIPRec.Code, okIPRec.Body.String())
	}

	// 4. accounts + account-groups：分组创建、导入、更新、批量更新（partial）、绑组、解冷、C02 批次零双写、删除后事实留存。
	grpRec := fix.doAdmin(sess, http.MethodPost, "/api/account-groups",
		`{"id":"grp-a11","name":"A11测试分组","enabled":true}`, "127.0.0.1:42007", map[string]string{
			"X-Forwarded-For": "198.51.100.42", // 已信任 127.0.0.1/32，应采信 198.51.100.42！
		})
	if grpRec.Code != http.StatusOK {
		t.Fatalf("account_group_upsert = %d %s", grpRec.Code, grpRec.Body.String())
	}
	impRec := fix.doAdmin(sess, http.MethodPost, "/api/accounts",
		`{"accounts":[{"account_id":"acc-a11-1","access_token":"tok_a11_secret_1","refresh_token":"rt_a11_1","email":"a11-1@example.test","source_type":"web","status":"正常","quota":20},{"account_id":"acc-a11-2","access_token":"tok_a11_secret_2","email":"a11-2@example.test","source_type":"web","status":"正常","quota":20}],"refresh":false}`,
		"127.0.0.1:42008", nil)
	if impRec.Code != http.StatusOK {
		t.Fatalf("account_import = %d %s", impRec.Code, impRec.Body.String())
	}
	updRec := fix.doAdmin(sess, http.MethodPost, "/api/accounts/update",
		`{"id":"acc-a11-1","email":"a11-1-renamed@example.test","access_token":"tok_a11_secret_updated"}`, "127.0.0.1:42009", nil)
	if updRec.Code != http.StatusOK {
		t.Fatalf("account_update = %d %s", updRec.Code, updRec.Body.String())
	}
	// batch-update 包含 1 个存在 + 1 个不存在 ID -> 状态必须记为 partial！
	batchUpdRec := fix.doAdmin(sess, http.MethodPost, "/api/accounts/batch-update",
		`{"account_ids":["acc-a11-1","acc-nonexistent-999"],"action":"disable"}`, "127.0.0.1:42010", nil)
	if batchUpdRec.Code != http.StatusOK {
		t.Fatalf("account_batch_update = %d %s", batchUpdRec.Code, batchUpdRec.Body.String())
	}
	bindRec := fix.doAdmin(sess, http.MethodPost, "/api/accounts/group",
		`{"account_ids":["acc-a11-1","acc-a11-2"],"group_id":"grp-a11"}`, "127.0.0.1:42011", nil)
	if bindRec.Code != http.StatusOK {
		t.Fatalf("account_group_bind = %d %s", bindRec.Code, bindRec.Body.String())
	}
	clrRec := fix.doAdmin(sess, http.MethodPost, "/api/accounts/acc-a11-1/clear-cooldown", `{}`, "127.0.0.1:42012", nil)
	if clrRec.Code != http.StatusOK {
		t.Fatalf("account_clear_cooldown = %d %s", clrRec.Code, clrRec.Body.String())
	}

	// C02 预览（零写入）与异步批次（单头，零双写，详情计数与任务日志一致）。
	opsBeforeC02 := fix.countAllOpsDB()
	prevRec := fix.doAdmin(sess, http.MethodPost, "/api/account-jobs/preview",
		`{"action":"enable","scope":{"kind":"ids","ids":["acc-a11-1","acc-a11-2"]}}`, "127.0.0.1:42013", nil)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("account-jobs/preview = %d %s", prevRec.Code, prevRec.Body.String())
	}
	if fix.countAllOpsDB() != opsBeforeC02 {
		t.Fatalf("account-jobs/preview wrote audit rows! before=%d after=%d", opsBeforeC02, fix.countAllOpsDB())
	}
	var prevBody struct {
		PreviewDigest string `json:"preview_digest"`
	}
	_ = json.Unmarshal(prevRec.Body.Bytes(), &prevBody)
	subRec := fix.doAdmin(sess, http.MethodPost, "/api/account-jobs",
		fmt.Sprintf(`{"action":"enable","scope":{"kind":"ids","ids":["acc-a11-1","acc-a11-2"]},"preview_digest":%q,"idempotency_key":"c02-batch-a11"}`, prevBody.PreviewDigest),
		"127.0.0.1:42014", nil)
	if subRec.Code != http.StatusAccepted {
		t.Fatalf("account-jobs submit = %d %s", subRec.Code, subRec.Body.String())
	}
	var subBody struct {
		Operation ops.OperationHeader `json:"operation"`
	}
	_ = json.Unmarshal(subRec.Body.Bytes(), &subBody)
	termBatch := waitHTTPOperationTerminal(t, fix.handler, fix.adminPass, subBody.Operation.OperationID, 5*time.Second)
	// waitHTTPOperationTerminal 内部通过 attachAdminSession 重新登录了一次，但 batch_job 头必须仍只有 1 条且无多余 sync 双写。
	batchList := fix.listOps(sess, "kind=batch_job&operation_id="+url.QueryEscape(termBatch.OperationID))
	if batchList.Total != 1 || batchList.Items[0].Counts != termBatch.Counts {
		t.Fatalf("batch_job list/detail mismatch: list=%+v detail=%+v", batchList, termBatch)
	}
	if batchList.Items[0].Counts.Total != 2 {
		t.Fatalf("batch_job total = %d, want 2", batchList.Items[0].Counts.Total)
	}

	// 删除账号与分组后，审计历史仍完整保留不透明 ID 与名称快照。
	delAccRec := fix.doAdmin(sess, http.MethodDelete, "/api/accounts", `{"account_ids":["acc-a11-2"]}`, "127.0.0.1:42015", nil)
	if delAccRec.Code != http.StatusOK {
		t.Fatalf("account_delete = %d %s", delAccRec.Code, delAccRec.Body.String())
	}
	delGrpRec := fix.doAdmin(sess, http.MethodDelete, "/api/account-groups/grp-a11", "", "127.0.0.1:42016", nil)
	if delGrpRec.Code != http.StatusOK {
		t.Fatalf("account_group_delete = %d %s", delGrpRec.Code, delGrpRec.Body.String())
	}

	// 5. keys：create / update / rotate / delete（删后仍可查名称与前缀快照）。
	keyCreateRec := fix.doAdmin(sess, http.MethodPost, "/api/keys", `{"name":"A11主应用密钥","enabled":true}`, "127.0.0.1:42017", nil)
	if keyCreateRec.Code != http.StatusCreated && keyCreateRec.Code != http.StatusOK {
		t.Fatalf("key_create = %d %s", keyCreateRec.Code, keyCreateRec.Body.String())
	}
	var createdKey struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		APIKey string `json:"api_key"`
	}
	_ = json.Unmarshal(keyCreateRec.Body.Bytes(), &createdKey)
	if createdKey.Item.ID == "" {
		t.Fatalf("key_create missing item.id: %s", keyCreateRec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPatch, "/api/keys/"+createdKey.Item.ID, `{"name":"A11改名密钥"}`, "127.0.0.1:42018", nil); rec.Code != http.StatusOK {
		t.Fatalf("key_update = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/keys/"+createdKey.Item.ID+"/rotate", `{}`, "127.0.0.1:42019", nil); rec.Code != http.StatusOK {
		t.Fatalf("key_rotate = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodDelete, "/api/keys/"+createdKey.Item.ID, "", "127.0.0.1:42020", nil); rec.Code != http.StatusOK {
		t.Fatalf("key_delete = %d %s", rec.Code, rec.Body.String())
	}

	// 6. settings：带幂等键更新并重放一次，确认仅产生 1 条 settings_update 审计记录。
	settingsBody := `{"patch":{"image_model_name":"gpt-image-2.6","proxy":"http://user:proxy_pass_hidden@10.0.0.2:8080"},"idempotency_key":"settings-idem-a11"}`
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/settings", settingsBody, "127.0.0.1:42021", nil); rec.Code != http.StatusOK {
		t.Fatalf("settings_update #1 = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/settings", settingsBody, "127.0.0.1:42022", nil); rec.Code != http.StatusOK {
		t.Fatalf("settings_update replay = %d %s", rec.Code, rec.Body.String())
	}
	settingsOps := fix.listOps(sess, "module=settings&action=settings_update")
	if settingsOps.Total != 1 {
		t.Fatalf("idempotent settings replay created duplicate rows: total=%d", settingsOps.Total)
	}

	// 7. proxy：profile/group upsert + delete（删后保留快照）。
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/proxy/profiles",
		`{"id":"prof-a11","name":"A11代理节点","url":"http://u:secret_proxy_pw@10.1.2.3:8080","enabled":true}`, "127.0.0.1:42023", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxy_profile_upsert = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/proxy/groups",
		`{"id":"pg-a11","name":"A11代理组","profile_ids":["prof-a11"],"strategy":"round_robin","enabled":true}`, "127.0.0.1:42024", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxy_group_upsert = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodDelete, "/api/proxy/groups/pg-a11", "", "127.0.0.1:42025", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxy_group_delete = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodDelete, "/api/proxy/profiles/prof-a11", "", "127.0.0.1:42026", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxy_profile_delete = %d %s", rec.Code, rec.Body.String())
	}

	// 8. gallery + storage + logs + usage：全模块覆盖。
	if err := fix.sqlCatalog.Upsert(media.MediaMetadata{
		Rel:       "2026/06/a11-sample.png",
		Path:      "2026/06/a11-sample.png",
		Name:      "a11-sample.png",
		Filename:  "a11-sample.png",
		Size:      128,
		Type:      media.TypeImage,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		MTime:     time.Now().UTC().Unix(),
		Date:      "2026-06-15",
	}); err != nil {
		t.Fatalf("seed gallery catalog item: %v", err)
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/images/tags",
		`{"path":"2026/06/a11-sample.png","tags":["featured","a11"]}`, "127.0.0.1:42027", nil); rec.Code != http.StatusOK {
		t.Fatalf("image_tags_set = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodDelete, "/api/images/tags/a11", "", "127.0.0.1:42028", nil); rec.Code != http.StatusOK {
		t.Fatalf("image_tag_delete = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/images/reconcile", `{}`, "127.0.0.1:42029", nil); rec.Code != http.StatusOK {
		t.Fatalf("storage_reconcile = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/images/sync/retry", `{}`, "127.0.0.1:42030", nil); rec.Code != http.StatusOK {
		t.Fatalf("storage_sync_retry = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/images/retention/run", `{}`, "127.0.0.1:42031", nil); rec.Code != http.StatusOK {
		t.Fatalf("storage_retention_run = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/usage/append",
		`{"trace_id":"tr-a11-001","channel":"chatgpt","account_id":"acc-a11-1","action":"image","result":"success"}`, "127.0.0.1:42032", nil); rec.Code != http.StatusOK {
		t.Fatalf("usage_append = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/usage/retention", `{"retention_days":30}`, "127.0.0.1:42033", nil); rec.Code != http.StatusOK {
		t.Fatalf("usage_retention_run = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/logs/delete", `{"ids":["nonexistent-log-id"]}`, "127.0.0.1:42034", nil); rec.Code != http.StatusOK {
		t.Fatalf("call_logs_delete = %d %s", rec.Code, rec.Body.String())
	}

	// 9. diagnostics：缺确认 rejected + 正常检测 succeeded + 上游故障 failed + 裁决非法参数 rejected。
	diagRej := fix.doAdmin(sess, http.MethodPost, "/api/diagnostics/images",
		`{"model":"gpt-image-2.6","prompt":"a11 secret prompt text"}`, "127.0.0.1:42035", nil)
	if diagRej.Code != http.StatusBadRequest {
		t.Fatalf("diagnostic without confirmation = %d, want 400", diagRej.Code)
	}
	diagOK := fix.doAdmin(sess, http.MethodPost, "/api/diagnostics/images",
		`{"model":"gpt-image-2.6","prompt":"a11 secret prompt text","confirm_quota_consumption":true}`, "127.0.0.1:42036", nil)
	if diagOK.Code != http.StatusOK {
		t.Fatalf("diagnostic_image_run = %d %s", diagOK.Code, diagOK.Body.String())
	}
	fix.mockExec.SetNextErr(&media.ProviderError{
		Stage:      media.StageSubmit,
		StatusCode: http.StatusBadGateway,
		Code:       media.ErrCodeUpstreamError,
		Message:    "simulated upstream 502 error",
	})
	diagFail := fix.doAdmin(sess, http.MethodPost, "/api/diagnostics/images",
		`{"model":"gpt-image-2.6","prompt":"a11 secret prompt fail","confirm_quota_consumption":true}`, "127.0.0.1:42036", nil)
	if diagFail.Code != http.StatusBadGateway {
		t.Fatalf("diagnostic_image_run failure = %d %s, want 502", diagFail.Code, diagFail.Body.String())
	}
	resRej := fix.doAdmin(sess, http.MethodPost, "/api/diagnostics/pending-verifications/img_a11_1/resolve",
		`{"action":"invalid_action","resolution_token":"tok_res_secret"}`, "127.0.0.1:42037", nil)
	if resRej.Code != http.StatusBadRequest {
		t.Fatalf("pending_verification_resolve invalid action = %d, want 400", resRej.Code)
	}

	// 10. backups：create / inspect / HEAD download（零记录）/ GET download（记录 bytes_sent 与 server_transfer_only）/ restore（跨代次关联核验）。
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/backups", `{"include_images":false}`, "127.0.0.1:42038", nil); rec.Code != http.StatusOK {
		t.Fatalf("backup_create = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/backups/inspect",
		fmt.Sprintf(`{"id":%q}`, fix.backupCtrl.archiveID), "127.0.0.1:42039", nil); rec.Code != http.StatusOK {
		t.Fatalf("backup_inspect = %d %s", rec.Code, rec.Body.String())
	}
	beforeHeadDL := fix.countAllOpsDB()
	headDL := fix.doAdmin(sess, http.MethodHead, "/api/backups/"+fix.backupCtrl.archiveID+"/download", "", "127.0.0.1:42040", nil)
	if headDL.Code != http.StatusOK || headDL.Body.Len() != 0 {
		t.Fatalf("HEAD backup download = %d bodyLen=%d, want 200 empty", headDL.Code, headDL.Body.Len())
	}
	if fix.countAllOpsDB() != beforeHeadDL {
		t.Fatalf("HEAD /api/backups/:id/download must NOT create audit rows")
	}
	getDL := fix.doAdmin(sess, http.MethodGet, "/api/backups/"+fix.backupCtrl.archiveID+"/download", "", "127.0.0.1:42041", nil)
	if getDL.Code != http.StatusOK || !bytes.Equal(getDL.Body.Bytes(), fix.backupCtrl.archiveBytes) {
		t.Fatalf("GET backup download mismatch: code=%d len=%d", getDL.Code, getDL.Body.Len())
	}

	// 在 restore 推进代次前先断言当前第 1 代次中关键 A11 事实（partial、trusted IP、删除对象快照、download 元数据）。
	allGen1 := fix.listOps(sess, "page_size=200")
	foundActions := map[string]ops.OperationHeader{}
	for _, it := range allGen1.Items {
		foundActions[it.Module+"."+it.Action+":"+it.Status] = it
	}
	for _, mustExist := range []string{
		"auth.login:succeeded",
		"auth.password_change:rejected",
		"auth.password_change:succeeded",
		"security.ip_policy_update:rejected",
		"security.ip_policy_update:succeeded",
		"accounts.account_group_upsert:succeeded",
		"accounts.account_import:succeeded",
		"accounts.account_update:succeeded",
		"accounts.account_batch_update:partial",
		"accounts.account_group_bind:succeeded",
		"accounts.account_clear_cooldown:succeeded",
		"accounts.account_delete:succeeded",
		"accounts.account_group_delete:succeeded",
		"keys.key_create:succeeded",
		"keys.key_update:succeeded",
		"keys.key_rotate:succeeded",
		"keys.key_delete:succeeded",
		"settings.settings_update:succeeded",
		"proxy.proxy_profile_upsert:succeeded",
		"proxy.proxy_group_upsert:succeeded",
		"proxy.proxy_group_delete:succeeded",
		"proxy.proxy_profile_delete:succeeded",
		"gallery.image_tags_set:succeeded",
		"gallery.image_tag_delete:succeeded",
		"storage.storage_reconcile:succeeded",
		"storage.storage_sync_retry:succeeded",
		"storage.storage_retention_run:succeeded",
		"logs.usage_append:succeeded",
		"logs.usage_retention_run:succeeded",
		"logs.call_logs_delete:succeeded",
		"diagnostics.diagnostic_image_run:rejected",
		"diagnostics.diagnostic_image_run:succeeded",
		"diagnostics.diagnostic_image_run:failed",
		"diagnostics.pending_verification_resolve:rejected",
		"backups.backup_create:succeeded",
		"backups.backup_inspect:succeeded",
		"backups.backup_download:succeeded",
	} {
		if _, ok := foundActions[mustExist]; !ok {
			t.Fatalf("A11 missing expected audit record %q", mustExist)
		}
	}
	// 验证可信代理生效后的 source_ip = 198.51.100.42。
	if grpOp := foundActions["accounts.account_group_upsert:succeeded"]; grpOp.SourceIP != "198.51.100.42" {
		t.Fatalf("trusted proxy source_ip = %q, want 198.51.100.42", grpOp.SourceIP)
	}
	// 验证删除后的对象快照仍保留 ID 与标签。
	if delAccOp := foundActions["accounts.account_delete:succeeded"]; !strings.Contains(delAccOp.TargetID, "acc-a11-2") && !strings.Contains(fmt.Sprint(delAccOp.Diff), "acc-a11-2") {
		t.Fatalf("deleted account snapshot missing acc-a11-2: %+v", delAccOp)
	}
	if delKeyOp := foundActions["keys.key_delete:succeeded"]; delKeyOp.TargetID != createdKey.Item.ID || !strings.Contains(delKeyOp.TargetLabel, "A11改名密钥") {
		t.Fatalf("deleted key snapshot mismatch: %+v", delKeyOp)
	}
	// 验证 backup_download 仅证实服务端传输字节与完整性。
	dlOp := foundActions["backups.backup_download:succeeded"]
	dlDiffJSON, _ := json.Marshal(dlOp.Diff)
	if !strings.Contains(string(dlDiffJSON), `"verification_scope":"server_transfer_only"`) ||
		!strings.Contains(string(dlDiffJSON), fmt.Sprintf(`"bytes_sent":%d`, len(fix.backupCtrl.archiveBytes))) {
		t.Fatalf("backup_download diff mismatch: %s", dlDiffJSON)
	}

	// 11. backups.backup_restore：恢复推进 console_generation 1 -> 2，自身不被 paused_for_maintenance 误伤，
	//     且在新代次默认视图中可立即查到关联终态核验记录！
	restoreRec := fix.doAdmin(sess, http.MethodPost, "/api/backups/restore",
		fmt.Sprintf(`{"id":%q,"confirm_overwrite":true}`, fix.backupCtrl.archiveID), "127.0.0.1:42042", nil)
	if restoreRec.Code != http.StatusOK {
		t.Fatalf("backup_restore = %d %s", restoreRec.Code, restoreRec.Body.String())
	}
	gen2List := fix.listOps(sess, "module=backups&action=backup_restore")
	if gen2List.ConsoleGeneration < 2 {
		t.Fatalf("console_generation = %d, want >= 2 after restore", gen2List.ConsoleGeneration)
	}
	if gen2List.Total != 1 || gen2List.Items[0].Status != ops.OpStatusSucceeded {
		t.Fatalf("linked restore verification record missing in new generation: %+v", gen2List)
	}
	// 包含历史代次时，旧代次原记录也已正确收敛为 succeeded（而非 uncertain）。
	allGenRestore := fix.listOps(sess, "module=backups&action=backup_restore&include_previous_generations=true")
	if allGenRestore.Total != 2 {
		t.Fatalf("expected 2 restore rows across gen1+gen2, got %d", allGenRestore.Total)
	}
	for _, it := range allGenRestore.Items {
		if it.Status != ops.OpStatusSucceeded {
			t.Fatalf("restore record in gen %d had status %q, want succeeded", it.InstanceGeneration, it.Status)
		}
	}
}

// TestC03A12_StrictNoiseIsolationExternalV1BackgroundAutoAndReads 完整验收 A12：
// 顺序执行外部 /v1 生图、后台自动维护/刷新、列表刷新与预览、管理员单图检测与手动补传重试，
// 断言仅管理员人工检测与手动重试进入 jm_admin_operations，外部客户请求与自动维护零污染。
func TestC03A12_StrictNoiseIsolationExternalV1BackgroundAutoAndReads(t *testing.T) {
	ctx := context.Background()
	fix := newC03AuditFixture(t, "c03-a12-admin-pass-77")

	// 预先直接通过仓储准备 1 个可用账号和 1 把外部 API Key（不经过管理端 HTTP，保持干净基线）。
	if _, err := fix.accRepo.Create(ctx, accounts.AccountCreateInput{
		Accounts: []map[string]any{{
			"account_id":   "acc-a12-web",
			"access_token": "tok_a12_secret",
			"email":        "a12@example.test",
			"source_type":  "web",
			"status":       "正常",
			"quota":        50,
		}},
		Refresh: false,
	}, accounts.WriteMeta{}, accounts.Actor{ID: "seed"}); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	keyEnabled := true
	createdKey, err := fix.keysRepo.Create(ctx, auth.APIKeyCreate{
		Name:    "A12外部应用密钥",
		Enabled: &keyEnabled,
	}, auth.DomainWriteMeta{}, auth.Actor{ID: "seed"})
	if err != nil || createdKey.RawKey == "" {
		t.Fatalf("seed api key failed: err=%v", err)
	}
	rawAPIKey := createdKey.RawKey

	// 管理员登录一次作为基线（1 条 auth.login）。
	loginRec, sess := fix.login(fix.adminPass, "127.0.0.1:43001", nil)
	if loginRec.Code != http.StatusOK || sess == nil {
		t.Fatalf("login failed: %d", loginRec.Code)
	}
	baselineCount := fix.countAllOpsDB()
	if baselineCount != 1 {
		t.Fatalf("baseline audit count = %d, want 1 (auth.login)", baselineCount)
	}

	// 1. 外部 /v1/images/generations 客户生图 -> 200 成功，但 jm_admin_operations 必须零新增！
	v1Req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/images/generations",
		strings.NewReader(`{"model":"gpt-image-2.6","prompt":"customer sunset mountain","n":1}`))
	v1Req.Host = "127.0.0.1"
	v1Req.Header.Set("Content-Type", "application/json")
	v1Req.Header.Set("Authorization", "Bearer "+rawAPIKey)
	v1Rec := httptest.NewRecorder()
	fix.handler.ServeHTTP(v1Rec, v1Req)
	if v1Rec.Code != http.StatusOK {
		t.Fatalf("external /v1/images/generations = %d %s", v1Rec.Code, v1Rec.Body.String())
	}
	if fix.countAllOpsDB() != baselineCount {
		t.Fatalf("external /v1 image generation polluted jm_admin_operations! count=%d want=%d", fix.countAllOpsDB(), baselineCount)
	}

	// 2. 后台自动维护（保留期自动巡检、后台账号续期结果落库）-> 必须零新增！
	if _, err := fix.retentionRunner.RunOnce(ctx); err != nil {
		t.Fatalf("background retentionRunner.RunOnce: %v", err)
	}
	if _, err := fix.accRepo.ApplyRefreshResult(ctx, accounts.RefreshApply{
		Identity:       "acc-a12-web",
		Kind:           accounts.RefreshOutcomeUpdated,
		NewAccessToken: "tok_a12_refreshed",
	}, time.Now().UTC()); err != nil {
		t.Fatalf("background ApplyRefreshResult: %v", err)
	}
	if fix.countAllOpsDB() != baselineCount {
		t.Fatalf("background auto maintenance polluted jm_admin_operations! count=%d want=%d", fix.countAllOpsDB(), baselineCount)
	}

	// 3. 管理员刷新各类列表与预览 -> 必须零新增！
	for _, readPath := range []string{
		"/api/accounts",
		"/api/keys",
		"/api/logs",
		"/api/images",
		"/api/admin-operations",
		"/api/settings",
		"/api/security/ip-policy",
	} {
		rec := fix.doAdmin(sess, http.MethodGet, readPath, "", "127.0.0.1:43002", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", readPath, rec.Code, rec.Body.String())
		}
	}
	prevRec := fix.doAdmin(sess, http.MethodPost, "/api/account-jobs/preview",
		`{"action":"probe","scope":{"kind":"single","account_id":"acc-a12-web"}}`, "127.0.0.1:43003", nil)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("preview = %d %s", prevRec.Code, prevRec.Body.String())
	}
	if fix.countAllOpsDB() != baselineCount {
		t.Fatalf("reads or preview polluted jm_admin_operations! count=%d want=%d", fix.countAllOpsDB(), baselineCount)
	}

	// 4. 管理员主动执行单图检测与手动补传重试 -> 精确新增 2 条！
	diagRec := fix.doAdmin(sess, http.MethodPost, "/api/diagnostics/images",
		`{"model":"gpt-image-2.6","prompt":"admin diagnostic check","confirm_quota_consumption":true}`, "127.0.0.1:43004", nil)
	if diagRec.Code != http.StatusOK {
		t.Fatalf("admin diagnostic = %d %s", diagRec.Code, diagRec.Body.String())
	}
	retryRec := fix.doAdmin(sess, http.MethodPost, "/api/images/sync/retry", `{}`, "127.0.0.1:43005", nil)
	if retryRec.Code != http.StatusOK {
		t.Fatalf("admin sync retry = %d %s", retryRec.Code, retryRec.Body.String())
	}

	finalCount := fix.countAllOpsDB()
	if finalCount != baselineCount+2 {
		t.Fatalf("expected exactly +2 admin audit rows (diagnostic + retry), got baseline=%d final=%d", baselineCount, finalCount)
	}
	list := fix.listOps(sess, "page_size=20")
	gotPairs := make([]string, 0, len(list.Items))
	for _, it := range list.Items {
		gotPairs = append(gotPairs, it.Module+"."+it.Action)
	}
	sort.Strings(gotPairs)
	wantPairs := []string{"auth.login", "diagnostics.diagnostic_image_run", "storage.storage_sync_retry"}
	if strings.Join(gotPairs, ",") != strings.Join(wantPairs, ",") {
		t.Fatalf("A12 audit records = %v, want %v", gotPairs, wantPairs)
	}
}

// TestC03A13_AuditUnavailableRollbackLogoutNonBlockUncertainFinalizeSecurityLimiterAndSecretSentinels 完整验收 A13：
//   - 审计不可用时高影响写全部 503 audit_unavailable 拒写且 SQL 事务整笔回滚，登录撤销新建会话；
//   - 审计故障（包括关闭数据库）绝不阻断 POST /auth/logout 安全退出；
//   - 已提交后 Finalize 失败明确设置 X-Jovemage-Audit-Status: uncertain，绝不伪造终态；
//   - 未认证登录失败与限流按 60s 滑动窗口折叠，不干扰 SessionManager 429 限流；
//   - 注入全套秘密哨兵后全表与全响应零泄露。
func TestC03A13_AuditUnavailableRollbackLogoutNonBlockUncertainFinalizeSecurityLimiterAndSecretSentinels(t *testing.T) {
	ctx := context.Background()
	fix := newC03AuditFixture(t, "SENTINEL_ADMIN_PASS_A13_INIT")

	// ---- Part 1: 注入秘密哨兵并执行真实业务操作，随后全表与响应零泄露扫描 ----
	sentinels := []string{
		"SENTINEL_ADMIN_PASS_A13_INIT",
		"SENTINEL_ADMIN_PASS_A13_NEW",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJhMTNzZW50aW5lbCJ9.sigA13SecretToken",
		"rt_SENTINEL_REFRESH_A13_999",
		"SENTINEL_PROXY_PASS_A13_888",
		"SENTINEL_PROMPT_A13_SECRET_DRAW",
		"SENTINEL_RES_TOKEN_A13_XYZ",
		"SENTINEL_WEBDAV_PASS_A13_777",
		"SENTINEL_R2_ACCESS_A13_666",
		"SENTINEL_R2_SECRET_A13_555",
		"SENTINEL_BACKUP_PASSPHRASE_A13",
		"203.0.113.249",
	}

	loginRec, sess := fix.login(sentinels[0], "127.0.0.1:44001", map[string]string{
		"X-Forwarded-For": sentinels[11], // 未信任代理，禁止泄露进审计
	})
	if loginRec.Code != http.StatusOK || sess == nil {
		t.Fatalf("sentinel login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	// 将真实会话 Cookie 值与 CSRF Token 也加入零泄露哨兵清单！
	if sess.cookie != nil && sess.cookie.Value != "" {
		sentinels = append(sentinels, sess.cookie.Value)
	}
	if sess.csrf != "" {
		sentinels = append(sentinels, sess.csrf)
	}

	// 改密带新旧密码哨兵。
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/auth/password",
		fmt.Sprintf(`{"current_password":%q,"new_password":%q}`, sentinels[0], sentinels[1]), "127.0.0.1:44002", nil); rec.Code != http.StatusOK {
		t.Fatalf("sentinel password change = %d %s", rec.Code, rec.Body.String())
	}
	fix.adminPass = sentinels[1]
	loginRec2, sess := fix.login(sentinels[1], "127.0.0.1:44003", nil)
	if loginRec2.Code != http.StatusOK || sess == nil {
		t.Fatalf("re-login with new sentinel password failed: %d", loginRec2.Code)
	}
	if sess.cookie != nil && sess.cookie.Value != "" {
		sentinels = append(sentinels, sess.cookie.Value)
	}
	if sess.csrf != "" {
		sentinels = append(sentinels, sess.csrf)
	}

	// 导入与更新账号带 JWT / refresh_token 哨兵。
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/accounts",
		fmt.Sprintf(`{"accounts":[{"account_id":"acc-a13-1","access_token":%q,"refresh_token":%q,"email":"a13@example.test","source_type":"web","status":"正常","quota":20}],"refresh":false}`,
			sentinels[2], sentinels[3]), "127.0.0.1:44004", nil); rec.Code != http.StatusOK {
		t.Fatalf("sentinel account_import = %d %s", rec.Code, rec.Body.String())
	}
	// 创建并轮换密钥，把生成的明文 raw_key 与 SHA-256 key_hash 全部加入哨兵清单！
	keyRec := fix.doAdmin(sess, http.MethodPost, "/api/keys", `{"name":"A13哨兵密钥","enabled":true}`, "127.0.0.1:44005", nil)
	if keyRec.Code != http.StatusCreated && keyRec.Code != http.StatusOK {
		t.Fatalf("sentinel key_create = %d %s", keyRec.Code, keyRec.Body.String())
	}
	var keyPayload struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		APIKey string `json:"api_key"`
		Key    string `json:"key"`
	}
	_ = json.Unmarshal(keyRec.Body.Bytes(), &keyPayload)
	rawKey := keyPayload.APIKey
	if rawKey == "" {
		rawKey = keyPayload.Key
	}
	if rawKey != "" {
		sentinels = append(sentinels, rawKey, storage.HashKeySHA256(rawKey))
	}
	rotRec := fix.doAdmin(sess, http.MethodPost, "/api/keys/"+keyPayload.Item.ID+"/rotate", `{}`, "127.0.0.1:44006", nil)
	if rotRec.Code != http.StatusOK {
		t.Fatalf("sentinel key_rotate = %d %s", rotRec.Code, rotRec.Body.String())
	}
	var rotPayload struct {
		APIKey string `json:"api_key"`
		Key    string `json:"key"`
	}
	_ = json.Unmarshal(rotRec.Body.Bytes(), &rotPayload)
	rotRaw := rotPayload.APIKey
	if rotRaw == "" {
		rotRaw = rotPayload.Key
	}
	if rotRaw != "" {
		sentinels = append(sentinels, rotRaw, storage.HashKeySHA256(rotRaw))
	}

	// 代理、设置（WebDAV + R2 + 备份口令 + 代理口令）、备份、诊断（prompt）、裁决（resolution_token）。
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/proxy/profiles",
		fmt.Sprintf(`{"id":"prof-a13","name":"A13代理","url":"http://admin:%s@10.2.3.4:8080","enabled":true}`, sentinels[4]), "127.0.0.1:44007", nil); rec.Code != http.StatusOK {
		t.Fatalf("sentinel proxy_profile_upsert = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/settings",
		fmt.Sprintf(`{"patch":{"proxy":"http://u:%s@10.2.3.4:8080","image_storage":{"enabled":true,"mode":"both","default_node_id":"default","nodes":[{"id":"default","name":"默认","url":"https://dav.example.test","root_path":"jovemage/images","username":"davuser","password":%q,"enabled":true}]},"backup":{"r2":{"access_key_id":%q,"secret_access_key":%q},"passphrase":%q}}}`,
			sentinels[4], sentinels[7], sentinels[8], sentinels[9], sentinels[10]), "127.0.0.1:44008", nil); rec.Code != http.StatusOK {
		t.Fatalf("sentinel settings_update = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/backups",
		fmt.Sprintf(`{"include_images":false,"encrypt":true,"passphrase":%q,"confirm_passphrase":%q}`, sentinels[10], sentinels[10]), "127.0.0.1:44009", nil); rec.Code != http.StatusOK {
		t.Fatalf("sentinel backup_create = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/diagnostics/images",
		fmt.Sprintf(`{"model":"gpt-image-2.6","prompt":%q,"confirm_quota_consumption":true}`, sentinels[5]), "127.0.0.1:44010", nil); rec.Code != http.StatusOK {
		t.Fatalf("sentinel diagnostic_image_run = %d %s", rec.Code, rec.Body.String())
	}
	_ = fix.doAdmin(sess, http.MethodPost, "/api/diagnostics/pending-verifications/img_a13/resolve",
		fmt.Sprintf(`{"action":"invalid","resolution_token":%q}`, sentinels[6]), "127.0.0.1:44011", nil)

	// 扫全表（jm_admin_operations & jm_admin_operation_events）与 HTTP 列表/详情响应 -> 严禁出现任一哨兵！
	var opRows []storage.AdminOperationRow
	if err := fix.sqlStore.DB().Find(&opRows).Error; err != nil {
		t.Fatalf("read all jm_admin_operations: %v", err)
	}
	var evRows []storage.AdminOperationEventRow
	if err := fix.sqlStore.DB().Find(&evRows).Error; err != nil {
		t.Fatalf("read all jm_admin_operation_events: %v", err)
	}
	opRowsJSON, _ := json.Marshal(opRows)
	evRowsJSON, _ := json.Marshal(evRows)
	listRespRec := fix.doAdmin(sess, http.MethodGet, "/api/admin-operations?include_previous_generations=true&page_size=200", "", "127.0.0.1:44012", nil)
	if listRespRec.Code != http.StatusOK {
		t.Fatalf("list admin-operations failed: %d", listRespRec.Code)
	}
	var allDetailsBuf strings.Builder
	for _, row := range opRows {
		detRec := fix.doAdmin(sess, http.MethodGet, "/api/admin-operations/"+row.OperationID, "", "127.0.0.1:44013", nil)
		allDetailsBuf.WriteString(detRec.Body.String())
	}
	for _, s := range sentinels {
		if s == "" {
			continue
		}
		if strings.Contains(string(opRowsJSON), s) {
			t.Fatalf("SECRET SENTINEL LEAK in jm_admin_operations: %q", s)
		}
		if strings.Contains(string(evRowsJSON), s) {
			t.Fatalf("SECRET SENTINEL LEAK in jm_admin_operation_events: %q", s)
		}
		if strings.Contains(listRespRec.Body.String(), s) {
			t.Fatalf("SECRET SENTINEL LEAK in GET /api/admin-operations response: %q", s)
		}
		if strings.Contains(allDetailsBuf.String(), s) {
			t.Fatalf("SECRET SENTINEL LEAK in GET /api/admin-operations/:id response: %q", s)
		}
	}

	// ---- Part 2: 未认证登录失败与 429 限流折叠，绝不干扰 auth.SessionManager 限流行为 ----
	var failed401, limited429 int
	for i := 0; i < 6; i++ {
		rec, _ := fix.login("wrong-pass-attempt", "198.51.100.77:55000", nil)
		switch rec.Code {
		case http.StatusUnauthorized:
			failed401++
		case http.StatusTooManyRequests:
			limited429++
			if rec.Header().Get("Retry-After") == "" {
				t.Fatalf("429 login missing Retry-After header")
			}
		default:
			t.Fatalf("wrong login attempt %d = %d %s", i+1, rec.Code, rec.Body.String())
		}
	}
	if failed401 != 5 || limited429 != 1 {
		t.Fatalf("expected 5x401 + 1x429 from SessionManager, got 401=%d 429=%d", failed401, limited429)
	}
	secOps := fix.listOps(sess, "actor_type=unauthenticated_security")
	var loginFailedRows, rateLimitedRows int
	for _, it := range secOps.Items {
		if it.Kind != ops.OpKindSecurityEvent || it.ActorID != "" || it.ActorType != "unauthenticated_security" {
			t.Fatalf("security event metadata violation: %+v", it)
		}
		if it.Action == "login_failed" {
			loginFailedRows++
		}
		if it.Action == "login_rate_limited" {
			rateLimitedRows++
		}
	}
	if loginFailedRows != 1 || rateLimitedRows != 1 {
		t.Fatalf("security events not folded in 60s window: login_failed=%d login_rate_limited=%d", loginFailedRows, rateLimitedRows)
	}

	// ---- Part 3: 已提交后 FinalizeSyncOperation 失败 -> X-Jovemage-Audit-Status: uncertain，绝不谎报 ----
	fix.opsStore.SetFaultHooks(ops.FaultHooks{
		BeforeFinalizeSync: func(string, ops.FinalizeSyncInput) error {
			return errors.New("simulated post-commit finalize db disconnect")
		},
	})
	uncertainRec := fix.doAdmin(sess, http.MethodPost, "/api/settings",
		`{"patch":{"image_account_daily_limit":42},"idempotency_key":"idem-uncertain-a13"}`, "127.0.0.1:44020", nil)
	if uncertainRec.Code != http.StatusOK {
		t.Fatalf("post-commit finalize failure should still report truthful 200: got %d %s", uncertainRec.Code, uncertainRec.Body.String())
	}
	if gotHdr := uncertainRec.Header().Get(HeaderAuditStatus); gotHdr != ops.OpStatusUncertain {
		t.Fatalf("Header %s = %q, want %q", HeaderAuditStatus, gotHdr, ops.OpStatusUncertain)
	}
	fix.opsStore.SetFaultHooks(ops.FaultHooks{})
	lookupUncertain := fix.listOps(sess, "module=settings&idempotency_key=idem-uncertain-a13")
	if lookupUncertain.Total != 1 || lookupUncertain.Items[0].Status != ops.OpStatusRunning {
		t.Fatalf("expected running op before recovery: %+v", lookupUncertain)
	}
	if affected, err := fix.opsStore.MarkInterruptedOperations(ctx, "process_interrupted"); err != nil || affected < 1 {
		t.Fatalf("MarkInterruptedOperations after uncertain finalize: affected=%d err=%v", affected, err)
	}
	lookupAfterRecovery := fix.listOps(sess, "module=settings&idempotency_key=idem-uncertain-a13")
	if lookupAfterRecovery.Total != 1 || lookupAfterRecovery.Items[0].Status != ops.OpStatusUncertain || lookupAfterRecovery.Items[0].ReasonCode != "process_interrupted" {
		t.Fatalf("expected uncertain after crash recovery: %+v", lookupAfterRecovery)
	}

	// ---- Part 4: 审计写入不可用 -> P-TX 整笔回滚 503，P-2P-STRICT 写前阻断 503，登录撤回会话 503，退出恒返 200！ ----
	// 先种入 1 条图库元数据与 1 条调用日志，验证 gallery_tags 与 call_logs_delete 在审计故障下同样整笔回滚。
	if err := fix.sqlCatalog.Upsert(media.MediaMetadata{
		Rel: "2026/06/a13-rb.png", Path: "2026/06/a13-rb.png", Name: "a13-rb.png", Filename: "a13-rb.png",
		Size: 64, Type: media.TypeImage, CreatedAt: time.Now().UTC().Format(time.RFC3339), MTime: time.Now().UTC().Unix(), Date: "2026-06-15",
	}); err != nil {
		t.Fatalf("seed rollback gallery item: %v", err)
	}
	if err := fix.sqlStore.DB().Create(&storage.CallLogRow{
		LogID:       "log_a13_must_survive",
		LogIDHash:   storage.HashKeySHA256("log_a13_must_survive"),
		LogType:     "call",
		ChannelID:   "chatgpt",
		StatusCode:  200,
		DetailJSON:  `{"id":"log_a13_must_survive","type":"call"}`,
		CreatedAtMs: time.Now().UTC().UnixMilli(),
	}).Error; err != nil {
		t.Fatalf("seed rollback call log: %v", err)
	}
	var keysBefore, accountsBefore, usageBefore, tagsBefore, logsBefore int64
	_ = fix.sqlStore.DB().Model(&storage.AuthKeyRow{}).Count(&keysBefore).Error
	_ = fix.sqlStore.DB().Model(&storage.AccountRow{}).Count(&accountsBefore).Error
	_ = fix.sqlStore.DB().Table(storage.TableChannelUsage).Count(&usageBefore).Error
	_ = fix.sqlStore.DB().Table(storage.TableGalleryTags).Count(&tagsBefore).Error
	_ = fix.sqlStore.DB().Model(&storage.CallLogRow{}).Where("log_id = ?", "log_a13_must_survive").Count(&logsBefore).Error
	cfgBefore, _ := fix.cfgStore.PublicWithGeneration()

	fix.opsStore.SetFaultHooks(ops.FaultHooks{
		BeforeRecordSync: func(ops.SyncOperationInput) error {
			return errors.New("simulated audit db unavailable")
		},
	})

	// P-TX 全部 503 audit_unavailable 且零业务落库。
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"key_create", http.MethodPost, "/api/keys", `{"name":"must-rollback-key","enabled":true}`},
		{"account_import", http.MethodPost, "/api/accounts", `{"accounts":[{"account_id":"acc-rollback","access_token":"tok_rb","source_type":"web","status":"正常"}],"refresh":false}`},
		{"ip_policy_update", http.MethodPost, "/api/security/ip-policy", `{"ip_allow":["10.0.0.0/8"]}`},
		{"gallery_tags_set", http.MethodPost, "/api/images/tags", `{"path":"2026/06/a13-rb.png","tags":["must-rollback"]}`},
		{"call_logs_delete", http.MethodPost, "/api/logs/delete", `{"ids":["log_a13_must_survive"]}`},
		{"usage_append", http.MethodPost, "/api/usage/append", `{"trace_id":"tr-a13-rb","channel":"chatgpt","account_id":"acc-a13-1","action":"image","result":"success"}`},
	} {
		rec := fix.doAdmin(sess, tc.method, tc.path, tc.body, "127.0.0.1:44030", nil)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"audit_unavailable"`) {
			t.Fatalf("P-TX %s with audit fault = %d %s, want 503 audit_unavailable", tc.name, rec.Code, rec.Body.String())
		}
	}
	var keysAfter, accountsAfter, usageAfter, tagsAfter, logsAfter int64
	_ = fix.sqlStore.DB().Model(&storage.AuthKeyRow{}).Count(&keysAfter).Error
	_ = fix.sqlStore.DB().Model(&storage.AccountRow{}).Count(&accountsAfter).Error
	_ = fix.sqlStore.DB().Table(storage.TableChannelUsage).Count(&usageAfter).Error
	_ = fix.sqlStore.DB().Table(storage.TableGalleryTags).Count(&tagsAfter).Error
	_ = fix.sqlStore.DB().Model(&storage.CallLogRow{}).Where("log_id = ?", "log_a13_must_survive").Count(&logsAfter).Error
	if keysAfter != keysBefore || accountsAfter != accountsBefore || usageAfter != usageBefore || tagsAfter != tagsBefore || logsAfter != logsBefore {
		t.Fatalf("SQL rollback FAILED on audit_unavailable: keys(%d->%d) accounts(%d->%d) usage(%d->%d) tags(%d->%d) logs(%d->%d)",
			keysBefore, keysAfter, accountsBefore, accountsAfter, usageBefore, usageAfter, tagsBefore, tagsAfter, logsBefore, logsAfter)
	}

	// P-2P-STRICT 写前阻断 503 且不改 config.json。
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{"settings_update", "/api/settings", `{"patch":{"image_account_daily_limit":999}}`},
		{"password_change", "/api/auth/password", fmt.Sprintf(`{"current_password":%q,"new_password":"blocked-new-pass-99"}`, fix.adminPass)},
		{"proxy_profile_upsert", "/api/proxy/profiles", `{"id":"prof-blocked","name":"blocked","url":"http://10.9.9.9:8080","enabled":true}`},
		{"backup_create", "/api/backups", `{"include_images":false}`},
	} {
		rec := fix.doAdmin(sess, http.MethodPost, tc.path, tc.body, "127.0.0.1:44031", nil)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"audit_unavailable"`) {
			t.Fatalf("P-2P-STRICT %s with audit fault = %d %s, want 503 audit_unavailable", tc.name, rec.Code, rec.Body.String())
		}
	}
	cfgAfter, _ := fix.cfgStore.PublicWithGeneration()
	if fmt.Sprint(cfgAfter["image_account_daily_limit"]) != fmt.Sprint(cfgBefore["image_account_daily_limit"]) {
		t.Fatalf("config.json mutated despite 503 audit_unavailable!")
	}

	// POST /auth/login 审计失败 -> 503 audit_unavailable 且无会话 Cookie 签发。
	blockedLogin, blockedSess := fix.login(fix.adminPass, "127.0.0.1:44032", nil)
	if blockedLogin.Code != http.StatusServiceUnavailable || !strings.Contains(blockedLogin.Body.String(), `"audit_unavailable"`) || blockedSess != nil {
		t.Fatalf("login with audit fault = %d %s, want 503 audit_unavailable without cookie", blockedLogin.Code, blockedLogin.Body.String())
	}
	for _, c := range blockedLogin.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName && c.Value != "" {
			t.Fatalf("login set session cookie despite audit failure!")
		}
	}

	// P-NO-BLOCK 红线：即使数据库彻底关闭，POST /auth/logout 仍必须恒返 200 并彻底撤销会话！
	fix.opsStore.SetFaultHooks(ops.FaultHooks{})
	if err := fix.sqlStore.Close(); err != nil {
		t.Fatalf("close sqlStore to simulate total DB loss: %v", err)
	}
	logoutRec := fix.doAdmin(sess, http.MethodPost, "/auth/logout", "", "127.0.0.1:44033", nil)
	if logoutRec.Code != http.StatusOK || !strings.Contains(logoutRec.Body.String(), `"ok":true`) {
		t.Fatalf("POST /auth/logout with closed DB = %d %s, want 200 ok:true", logoutRec.Code, logoutRec.Body.String())
	}
	statusAfterLogout := fix.doAdmin(sess, http.MethodGet, "/auth/status", "", "127.0.0.1:44034", nil)
	if statusAfterLogout.Code != http.StatusOK || !strings.Contains(statusAfterLogout.Body.String(), `"authenticated":false`) {
		t.Fatalf("session was NOT revoked on logout with closed DB: %d %s", statusAfterLogout.Code, statusAfterLogout.Body.String())
	}
}

// c03IOErrBackupController 包装 c03FakeLogicBackupController，用于测试 NIT-2 区分 os.ErrNotExist 与其他 I/O 错误。
type c03IOErrBackupController struct {
	*c03FakeLogicBackupController
	openErrID string
}

func (c *c03IOErrBackupController) ResolveDownloadPath(idOrFileName string) (string, string, error) {
	if strings.TrimSpace(idOrFileName) == c.openErrID {
		// 含 NUL 字节的路径在 Windows/Linux 上均会让 os.Open 返回非 os.ErrNotExist 的 I/O / EINVAL 错误。
		return filepath.Join(c.dir, "bad\x00archive.zip"), "bad-archive.zip", nil
	}
	return c.c03FakeLogicBackupController.ResolveDownloadPath(idOrFileName)
}

// TestC03ReviewFixes_Critical1And2_RedactionAndTxIdempotency 回归验证 CRITICAL-1 与 CRITICAL-2：
//   - CRITICAL-1：含 @ 密码的代理/WebDAV 节点 URL 在 settings 审计差异中双重脱敏零残留；
//   - CRITICAL-2：全部 SQL P-TX 域（accounts / keys / ip_policy / gallery / logs / usage）同事务审计幂等冲突
//     精确映射为 409 idempotency_conflict 并整笔回滚（绝非 503 audit_unavailable）；
//     稳定请求级 RequestFingerprint 与随机 key_id/结果计数解耦；
//     纯 no-op 路径不向 jm_admin_operations 占用 idempotency_key_hash。
func TestC03ReviewFixes_Critical1And2_RedactionAndTxIdempotency(t *testing.T) {
	ctx := context.Background()
	fix := newC03AuditFixture(t, "c03-crit-admin-pass-88")
	loginRec, sess := fix.login(fix.adminPass, "127.0.0.1:45001", nil)
	if loginRec.Code != http.StatusOK || sess == nil {
		t.Fatalf("login failed: %d", loginRec.Code)
	}

	// ---- CRITICAL-1：含 @ 密码的 proxy 与 image_storage.nodes[].url 双重脱敏零残留 ----
	atProxySecret := "p@ss@word_c1_proxy"
	atWebDAVSecret := "d@v@pass_c1_node"
	// 1) 含 @ 密码的 WebDAV 节点 URL（即便被配置校验 400 拒绝，写前 beginStrictSyncAudit 经 sanitizeSettingsImageStorageValue 落库的 diff 也绝不可残留密码！）
	settingsWithWebDAVAt := fmt.Sprintf(`{
		"patch": {
			"image_storage": {
				"enabled": true,
				"mode": "both",
				"default_node_id": "dav-at",
				"nodes": [{
					"id": "dav-at",
					"name": "含@密码节点",
					"url": "https://dav:%s@dav.example.test/root",
					"root_path": "jovemage/images",
					"username": "dav",
					"password": "%s",
					"enabled": true
				}]
			}
		}
	}`, atWebDAVSecret, atWebDAVSecret)
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/settings", settingsWithWebDAVAt, "127.0.0.1:45002", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/settings with embedded WebDAV userinfo = %d %s, want 400 validation_error", rec.Code, rec.Body.String())
	}
	// 2) 合法带 @ 密码的代理地址 -> 200 OK，审计记录与响应均零残留！
	settingsWithProxyAt := fmt.Sprintf(`{"patch":{"proxy":"http://u:%s@10.9.9.1:8080"}}`, atProxySecret)
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/settings", settingsWithProxyAt, "127.0.0.1:45002", nil); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/settings with @ proxy password = %d %s", rec.Code, rec.Body.String())
	}
	var allRows []storage.AdminOperationRow
	if err := fix.sqlStore.DB().Find(&allRows).Error; err != nil {
		t.Fatalf("read jm_admin_operations: %v", err)
	}
	rowsJSON, _ := json.Marshal(allRows)
	for _, secret := range []string{atProxySecret, atWebDAVSecret, "p@ss", "d@v@pass"} {
		if strings.Contains(string(rowsJSON), secret) {
			t.Fatalf("CRITICAL-1 leaked @-password fragment %q in jm_admin_operations: %s", secret, rowsJSON)
		}
	}

	// ---- CRITICAL-2 (a)：各 P-TX 模块同事务幂等冲突返回 409 idempotency_conflict 并回滚业务事务 ----
	// 1) accounts 域：先创建分组占用 idem-c2-acc，再跨动作（同 module=accounts）用同一幂等键导入账号 -> 409 且账号表零新增！
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/account-groups",
		`{"id":"grp-c2","name":"C2分组","enabled":true,"idempotency_key":"idem-c2-acc"}`, "127.0.0.1:45003", nil); rec.Code != http.StatusOK {
		t.Fatalf("account_group_upsert = %d %s", rec.Code, rec.Body.String())
	}
	var accBefore int64
	_ = fix.sqlStore.DB().Model(&storage.AccountRow{}).Count(&accBefore).Error
	accConflict := fix.doAdmin(sess, http.MethodPost, "/api/accounts",
		`{"accounts":[{"account_id":"acc-c2-must-rb","access_token":"tok_c2_rb","source_type":"web","status":"正常"}],"refresh":false,"idempotency_key":"idem-c2-acc"}`,
		"127.0.0.1:45004", nil)
	if accConflict.Code != http.StatusConflict || !strings.Contains(accConflict.Body.String(), `"idempotency_conflict"`) {
		t.Fatalf("accounts cross-action tx idem conflict = %d %s, want 409 idempotency_conflict", accConflict.Code, accConflict.Body.String())
	}
	var accAfter int64
	_ = fix.sqlStore.DB().Model(&storage.AccountRow{}).Count(&accAfter).Error
	if accAfter != accBefore {
		t.Fatalf("accounts tx did NOT rollback on 409 idempotency_conflict: %d -> %d", accBefore, accAfter)
	}

	// 2) keys 域：先创建密钥占用 idem-c2-key，再新建 SQLKeyRepository 模拟重启清空内存幂等表：
	//    (i) 同参数重放（尽管会生成新随机 key_id）因 RequestFingerprint 与 key_id 解耦，不误判 409；
	//    (ii) 换参数用同一 idem-c2-key 创建密钥 -> 触发同事务审计冲突返回 409 idempotency_conflict 且不新增密钥行！
	keyCreate1 := fix.doAdmin(sess, http.MethodPost, "/api/keys",
		`{"name":"C2稳定指纹密钥","enabled":true,"idempotency_key":"idem-c2-key"}`, "127.0.0.1:45005", nil)
	if keyCreate1.Code != http.StatusOK && keyCreate1.Code != http.StatusCreated {
		t.Fatalf("key_create #1 = %d %s", keyCreate1.Code, keyCreate1.Body.String())
	}
	// 重建内存态 SQLKeyRepository 模拟重启。
	restartedKeys := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         fix.sqlStore,
		Registry:      channels.Default(),
		IsAdminSecret: fix.cfgStore.VerifyAdminPassword,
	})
	if err := restartedKeys.Reload(ctx); err != nil {
		t.Fatalf("restartedKeys.Reload: %v", err)
	}
	fix.srv.Keys = restartedKeys
	fix.keysRepo = restartedKeys

	var keysBeforeConflict int64
	_ = fix.sqlStore.DB().Model(&storage.AuthKeyRow{}).Count(&keysBeforeConflict).Error
	keyConflict := fix.doAdmin(sess, http.MethodPost, "/api/keys",
		`{"name":"C2冲突密钥","enabled":true,"idempotency_key":"idem-c2-key"}`, "127.0.0.1:45006", nil)
	if keyConflict.Code != http.StatusConflict || !strings.Contains(keyConflict.Body.String(), `"idempotency_conflict"`) {
		t.Fatalf("keys restarted tx idem conflict = %d %s, want 409 idempotency_conflict", keyConflict.Code, keyConflict.Body.String())
	}
	var keysAfterConflict int64
	_ = fix.sqlStore.DB().Model(&storage.AuthKeyRow{}).Count(&keysAfterConflict).Error
	if keysAfterConflict != keysBeforeConflict {
		t.Fatalf("keys tx did NOT rollback on 409 idempotency_conflict: %d -> %d", keysBeforeConflict, keysAfterConflict)
	}

	// 同参数（相同 payload，无随机 key_id 干扰）在新建仓储下重试不误判 409：用 rotate 同一 key_id 验证跨重启同参重放！
	var createdKeyResp struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	_ = json.Unmarshal(keyCreate1.Body.Bytes(), &createdKeyResp)
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/keys/"+createdKeyResp.Item.ID+"/rotate",
		`{"idempotency_key":"idem-c2-rot"}`, "127.0.0.1:45007", nil); rec.Code != http.StatusOK {
		t.Fatalf("key_rotate #1 = %d %s", rec.Code, rec.Body.String())
	}
	restartedKeys2 := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         fix.sqlStore,
		Registry:      channels.Default(),
		IsAdminSecret: fix.cfgStore.VerifyAdminPassword,
	})
	_ = restartedKeys2.Reload(ctx)
	fix.srv.Keys = restartedKeys2
	rotReplay := fix.doAdmin(sess, http.MethodPost, "/api/keys/"+createdKeyResp.Item.ID+"/rotate",
		`{"idempotency_key":"idem-c2-rot"}`, "127.0.0.1:45008", nil)
	if rotReplay.Code != http.StatusOK {
		t.Fatalf("same-param key_rotate after restart should NOT false-409: got %d %s", rotReplay.Code, rotReplay.Body.String())
	}
	if rotOps := fix.listOps(sess, "module=keys&action=key_rotate"); rotOps.Total != 1 {
		t.Fatalf("same-param key_rotate replay must not duplicate audit rows: total=%d", rotOps.Total)
	}

	// 3) gallery 域：先设置标签占用 idem-c2-gal，再重建 SQLGalleryTagDomain 换不同标签 -> 409 idempotency_conflict 且标签回滚！
	if err := fix.sqlCatalog.Upsert(media.MediaMetadata{
		Rel: "2026/06/c2-gal.png", Path: "2026/06/c2-gal.png", Name: "c2-gal.png", Filename: "c2-gal.png",
		Size: 64, Type: media.TypeImage, CreatedAt: time.Now().UTC().Format(time.RFC3339), MTime: time.Now().UTC().Unix(), Date: "2026-06-15",
	}); err != nil {
		t.Fatalf("seed gallery item: %v", err)
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/images/tags",
		`{"path":"2026/06/c2-gal.png","tags":["alpha"],"idempotency_key":"idem-c2-gal"}`, "127.0.0.1:45009", nil); rec.Code != http.StatusOK {
		t.Fatalf("gallery set tags #1 = %d %s", rec.Code, rec.Body.String())
	}
	restartedGal, err := media.NewSQLGalleryTagDomain(fix.sqlStore)
	if err != nil {
		t.Fatalf("NewSQLGalleryTagDomain restart: %v", err)
	}
	fix.srv.GalleryTags = restartedGal
	fix.galleryTags = restartedGal
	galConflict := fix.doAdmin(sess, http.MethodPost, "/api/images/tags",
		`{"path":"2026/06/c2-gal.png","tags":["beta"],"idempotency_key":"idem-c2-gal"}`, "127.0.0.1:45010", nil)
	if galConflict.Code != http.StatusConflict || !strings.Contains(galConflict.Body.String(), `"idempotency_conflict"`) {
		t.Fatalf("gallery restarted tx idem conflict = %d %s, want 409 idempotency_conflict", galConflict.Code, galConflict.Body.String())
	}
	var galTags []storage.GalleryTagRow
	_ = fix.sqlStore.DB().Where("rel = ?", "2026/06/c2-gal.png").Find(&galTags).Error
	if len(galTags) != 1 || galTags[0].Tag != "alpha" {
		t.Fatalf("gallery tags did NOT rollback on 409: %+v", galTags)
	}

	// 4) logs + usage 域（同属 module="logs"）：先追加用量占用 idem-c2-logs，再跨动作删除日志复用同一键 -> 409 且日志未被删！
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/usage/append",
		`{"trace_id":"tr-c2-1","channel":"chatgpt","account_id":"acc-c2","action":"image","result":"success","idempotency_key":"idem-c2-logs"}`,
		"127.0.0.1:45011", nil); rec.Code != http.StatusOK {
		t.Fatalf("usage_append #1 = %d %s", rec.Code, rec.Body.String())
	}
	if err := fix.sqlStore.DB().Create(&storage.CallLogRow{
		LogID: "log_c2_survive", LogIDHash: storage.HashKeySHA256("log_c2_survive"),
		LogType: "call", ChannelID: "chatgpt", StatusCode: 200, DetailJSON: `{"id":"log_c2_survive"}`,
		CreatedAtMs: time.Now().UTC().UnixMilli(),
	}).Error; err != nil {
		t.Fatalf("seed call log: %v", err)
	}
	logConflict := fix.doAdmin(sess, http.MethodPost, "/api/logs/delete",
		`{"ids":["log_c2_survive"],"idempotency_key":"idem-c2-logs"}`, "127.0.0.1:45012", nil)
	if logConflict.Code != http.StatusConflict || !strings.Contains(logConflict.Body.String(), `"idempotency_conflict"`) {
		t.Fatalf("logs cross-action tx idem conflict = %d %s, want 409 idempotency_conflict", logConflict.Code, logConflict.Body.String())
	}
	var logCount int64
	_ = fix.sqlStore.DB().Model(&storage.CallLogRow{}).Where("log_id = ?", "log_c2_survive").Count(&logCount).Error
	if logCount != 1 {
		t.Fatalf("call_log was NOT rolled back on 409: count=%d", logCount)
	}

	// usage 域同动作跨重启冲突 -> 409 且用量行零新增。
	restartedUsage, err := usage.NewSQLUsageDomain(ctx, fix.sqlStore)
	if err != nil {
		t.Fatalf("NewSQLUsageDomain restart: %v", err)
	}
	fix.srv.UsageRepo = restartedUsage
	fix.usageRepo = restartedUsage
	var usageBefore int64
	_ = fix.sqlStore.DB().Table(storage.TableChannelUsage).Count(&usageBefore).Error
	usageConflict := fix.doAdmin(sess, http.MethodPost, "/api/usage/append",
		`{"trace_id":"tr-c2-other","channel":"chatgpt","account_id":"acc-c2","action":"image","result":"failed","idempotency_key":"idem-c2-logs"}`,
		"127.0.0.1:45013", nil)
	if usageConflict.Code != http.StatusConflict || !strings.Contains(usageConflict.Body.String(), `"idempotency_conflict"`) {
		t.Fatalf("usage restarted tx idem conflict = %d %s, want 409 idempotency_conflict", usageConflict.Code, usageConflict.Body.String())
	}
	var usageAfter int64
	_ = fix.sqlStore.DB().Table(storage.TableChannelUsage).Count(&usageAfter).Error
	if usageAfter != usageBefore {
		t.Fatalf("usage tx did NOT rollback on 409: %d -> %d", usageBefore, usageAfter)
	}

	// 5) ip_policy 域：验证 storage.ErrAuditIdempotencyConflict 经 SQLIPPolicyStore 透传并由 writeIPPolicyStoreError 映射 409。
	ipRec := httptest.NewRecorder()
	ipReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/security/ip-policy", nil)
	fix.srv.writeIPPolicyStoreError(ipRec, ipReq, fmt.Errorf("%w: conflict", storage.ErrAuditIdempotencyConflict))
	if ipRec.Code != http.StatusConflict || !strings.Contains(ipRec.Body.String(), `"idempotency_conflict"`) {
		t.Fatalf("writeIPPolicyStoreError(ErrAuditIdempotencyConflict) = %d %s, want 409 idempotency_conflict", ipRec.Code, ipRec.Body.String())
	}
	ipConflictCtx, _ := ops.WithTxAuditDetail(ctx, func(*gorm.DB, storage.TxAuditDetail) error {
		return storage.ErrAuditIdempotencyConflict
	})
	if _, err := fix.ipPolicy.SavePolicies(ipConflictCtx, auth.PolicyBatchUpdate{
		HasGlobalAllow: true,
		GlobalAllow:    []string{"10.0.0.0/8"},
	}); !errors.Is(err, storage.ErrAuditIdempotencyConflict) {
		t.Fatalf("SQLIPPolicyStore.SavePolicies did not preserve ErrAuditIdempotencyConflict: %v", err)
	}

	// ---- CRITICAL-2 (b)：no-op 路径绝不占用 jm_admin_operations.idempotency_key_hash ----
	// 1) accounts no-op delete（未命中账号）后同一键用于真实导入 -> 200 OK
	if rec := fix.doAdmin(sess, http.MethodDelete, "/api/accounts",
		`{"account_ids":["nonexistent-noop-acc"],"idempotency_key":"idem-noop-acc"}`, "127.0.0.1:45014", nil); rec.Code != http.StatusOK {
		t.Fatalf("noop account delete = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/accounts",
		`{"accounts":[{"account_id":"acc-after-noop","access_token":"tok_after_noop","source_type":"web","status":"正常"}],"refresh":false,"idempotency_key":"idem-noop-acc"}`,
		"127.0.0.1:45015", nil); rec.Code != http.StatusOK {
		t.Fatalf("real account import reusing noop key failed: %d %s", rec.Code, rec.Body.String())
	}
	// 2) gallery no-op setTags（标签无变化）后同一键用于真实改标签 -> 200 OK
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/images/tags",
		`{"path":"2026/06/c2-gal.png","tags":["alpha"],"idempotency_key":"idem-noop-gal"}`, "127.0.0.1:45016", nil); rec.Code != http.StatusOK {
		t.Fatalf("noop gallery setTags = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/images/tags",
		`{"path":"2026/06/c2-gal.png","tags":["alpha","gamma"],"idempotency_key":"idem-noop-gal"}`, "127.0.0.1:45017", nil); rec.Code != http.StatusOK {
		t.Fatalf("real gallery setTags reusing noop key failed: %d %s", rec.Code, rec.Body.String())
	}
	// 3) logs no-op delete（不存在 ID）后同一键用于真实删除 -> 200 OK
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/logs/delete",
		`{"ids":["nonexistent-noop-log"],"idempotency_key":"idem-noop-logs"}`, "127.0.0.1:45018", nil); rec.Code != http.StatusOK {
		t.Fatalf("noop logs delete = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/logs/delete",
		`{"ids":["log_c2_survive"],"idempotency_key":"idem-noop-logs"}`, "127.0.0.1:45019", nil); rec.Code != http.StatusOK {
		t.Fatalf("real logs delete reusing noop key failed: %d %s", rec.Code, rec.Body.String())
	}
	// 4) usage no-op retention（无过期明细）后同一键用于真实用量追加 -> 200 OK
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/usage/retention",
		`{"retention_days":30,"idempotency_key":"idem-noop-usage"}`, "127.0.0.1:45020", nil); rec.Code != http.StatusOK {
		t.Fatalf("noop usage retention = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/usage/append",
		`{"trace_id":"tr-after-noop","channel":"chatgpt","account_id":"acc-after-noop","action":"image","result":"success","idempotency_key":"idem-noop-usage"}`,
		"127.0.0.1:45021", nil); rec.Code != http.StatusOK {
		t.Fatalf("real usage append reusing noop key failed: %d %s", rec.Code, rec.Body.String())
	}
}

// TestC03ReviewFixes_Warnings1To5 回归验证全部 5 项 WARNING：
//   - WARNING-1：backup_restore 仅依赖精确 excludeOpID，不再通配豁免另一条遗留 backup_restore；
//   - WARNING-2：admin_proxy upsert/delete 在幂等重放且未终态时收敛 running 审计头至 succeeded，已终态不双写；
//   - WARNING-3：SQLUsageDomain.Append 同 entry_id 去重重放（RowsAffected==0）跳过 RunTxAudit 不多写审计行；
//   - WARNING-4：recordUnauthenticatedSecurityEvent 直接遵循 r.Context()（已取消即放弃），短超时防挂死；
//   - WARNING-5：非 SQL 兜底模式透传稳定请求级 RequestFingerprint；handleAPIAccountUpdate 过滤旧版 input.ID 中的疑似凭据。
func TestC03ReviewFixes_Warnings1To5(t *testing.T) {
	ctx := context.Background()
	fix := newC03AuditFixture(t, "c03-warn-admin-pass-77")
	loginRec, sess := fix.login(fix.adminPass, "127.0.0.1:46001", nil)
	if loginRec.Code != http.StatusOK || sess == nil {
		t.Fatalf("login failed: %d", loginRec.Code)
	}

	// ---- WARNING-1：另一条遗留 backups.backup_restore 在恢复排空期间不再享受通配豁免 ----
	staleRestore, err := fix.opsStore.BeginSyncOperation(ctx, ops.SyncOperationInput{
		Module:  "backups",
		Action:  "backup_restore",
		ActorID: "admin",
		Summary: "遗留未收敛的恢复操作",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation(staleRestore): %v", err)
	}
	restoreRec := fix.doAdmin(sess, http.MethodPost, "/api/backups/restore",
		fmt.Sprintf(`{"id":%q,"confirm_overwrite":true}`, fix.backupCtrl.archiveID), "127.0.0.1:46002", nil)
	if restoreRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups/restore = %d %s", restoreRec.Code, restoreRec.Body.String())
	}
	staleAfter, _, err := fix.opsStore.GetOperation(ctx, staleRestore.OperationID)
	if err != nil {
		t.Fatalf("GetOperation(staleRestore): %v", err)
	}
	if staleAfter.Status != ops.OpStatusUncertain || staleAfter.ReasonCode != "paused_for_maintenance" {
		t.Fatalf("WARNING-1 stale backup_restore = (status=%q, reason=%q), want (uncertain, paused_for_maintenance)",
			staleAfter.Status, staleAfter.ReasonCode)
	}

	// ---- WARNING-2：admin_proxy upsert/delete 幂等重放且未终态时收敛 running 头（不滞留 running，已终态不双写）----
	profBody := `{"id":"prof-w2","name":"W2代理","url":"http://10.8.8.8:8080","enabled":true,"idempotency_key":"idem-w2-prof"}`
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/proxy/profiles", profBody, "127.0.0.1:46003", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxy profile upsert #1 = %d %s", rec.Code, rec.Body.String())
	}
	grpBody := `{"id":"grp-w2","name":"W2代理组","nodes":[{"id":"n1","name":"节点1","url":"http://10.8.8.9:8080","enabled":true}],"strategy":"round_robin","enabled":true,"idempotency_key":"idem-w2-grp"}`
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/proxy/groups", grpBody, "127.0.0.1:46004", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxy group upsert #1 = %d %s", rec.Code, rec.Body.String())
	}
	// 推进 console_generation 使 opsStore 不命中旧代次幂等记录，而 config.Store 内存幂等缓存命中（result.Idempotent == true）！
	if err := fix.sqlStore.WithTx(ctx, func(tx *gorm.DB) error {
		_, err := fix.sqlStore.BumpConsoleGenerationTx(tx, time.Now().UnixMilli())
		return err
	}); err != nil {
		t.Fatalf("BumpConsoleGenerationTx: %v", err)
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/proxy/profiles", profBody, "127.0.0.1:46005", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxy profile upsert idempotent replay = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/proxy/groups", grpBody, "127.0.0.1:46006", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxy group upsert idempotent replay = %d %s", rec.Code, rec.Body.String())
	}
	// 同代次再次重放（已终态），绝不双写。
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/proxy/profiles", profBody, "127.0.0.1:46007", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxy profile upsert second replay = %d %s", rec.Code, rec.Body.String())
	}
	// 删除同样走一次「首次删除 -> 推进代次 -> 幂等重放」验证。
	delGrpBody := `{"idempotency_key":"idem-w2-del-grp"}`
	if rec := fix.doAdmin(sess, http.MethodDelete, "/api/proxy/groups/grp-w2", delGrpBody, "127.0.0.1:46008", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxy group delete #1 = %d %s", rec.Code, rec.Body.String())
	}
	if err := fix.sqlStore.WithTx(ctx, func(tx *gorm.DB) error {
		_, err := fix.sqlStore.BumpConsoleGenerationTx(tx, time.Now().UnixMilli())
		return err
	}); err != nil {
		t.Fatalf("BumpConsoleGenerationTx 2: %v", err)
	}
	if rec := fix.doAdmin(sess, http.MethodDelete, "/api/proxy/groups/grp-w2", delGrpBody, "127.0.0.1:46009", nil); rec.Code != http.StatusOK {
		t.Fatalf("proxy group delete idempotent replay = %d %s", rec.Code, rec.Body.String())
	}
	var runningProxyCount int64
	if err := fix.sqlStore.DB().Model(&storage.AdminOperationRow{}).
		Where("module = ? AND status = ?", "proxy", ops.OpStatusRunning).
		Count(&runningProxyCount).Error; err != nil {
		t.Fatalf("count running proxy ops: %v", err)
	}
	if runningProxyCount != 0 {
		t.Fatalf("WARNING-2 dangling running proxy audit rows = %d, want 0", runningProxyCount)
	}
	if curProfOps := fix.listOps(sess, "module=proxy&action=proxy_group_delete"); curProfOps.Total != 1 || curProfOps.Items[0].Status != ops.OpStatusSucceeded {
		t.Fatalf("WARNING-2 proxy delete replay audit state = %+v, want 1 succeeded row", curProfOps)
	}

	// ---- WARNING-3：SQLUsageDomain.Append 同 entry_id 去重重放（RowsAffected == 0）跳过审计 ----
	usagePayload := `{"id":"entry-w3-dedup-001","trace_id":"tr-w3","channel":"chatgpt","account_id":"acc-w3","action":"image","result":"success"}`
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/usage/append", usagePayload, "127.0.0.1:46010", nil); rec.Code != http.StatusOK {
		t.Fatalf("usage_append #1 = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/usage/append", usagePayload, "127.0.0.1:46011", nil); rec.Code != http.StatusOK {
		t.Fatalf("usage_append duplicate entry_id = %d %s", rec.Code, rec.Body.String())
	}
	usageOps := fix.listOps(sess, "module=logs&action=usage_append")
	if usageOps.Total != 1 {
		t.Fatalf("WARNING-3 duplicate entry_id replay created extra audit row: total=%d", usageOps.Total)
	}

	// ---- WARNING-4：recordUnauthenticatedSecurityEvent 直用 r.Context()（已取消立即放弃不写库）& 短超时常量 ----
	if auditBestEffortTimeout > 500*time.Millisecond {
		t.Fatalf("WARNING-4 auditBestEffortTimeout = %v, want <= 500ms", auditBestEffortTimeout)
	}
	beforeCanceledSec := fix.countAllOpsDB()
	canceledCtx, cancelFn := context.WithCancel(context.Background())
	cancelFn()
	canceledReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/login", nil).WithContext(canceledCtx)
	canceledReq.RemoteAddr = "198.51.100.201:55555"
	fix.srv.recordUnauthenticatedSecurityEvent(canceledReq, "login_failed", "invalid_credentials", "客户端已断连")
	if fix.countAllOpsDB() != beforeCanceledSec {
		t.Fatalf("WARNING-4 recordUnauthenticatedSecurityEvent ignored canceled r.Context() and still wrote row")
	}

	// ---- WARNING-5 (a)：非 SQL 兜底模式（JSON 仓库 + OpsStore）透传稳定请求级 RequestFingerprint ----
	jsonKeyDir := t.TempDir()
	jsonWriter := storage.NewJSONWriter(storage.JSONOptions{DataDir: jsonKeyDir})
	jsonReader := storage.NewJSONReader(storage.JSONOptions{DataDir: jsonKeyDir})
	_, authKeysPath, _ := jsonWriter.Paths()
	memKeys := auth.NewKeyRepository(jsonWriter, jsonReader, authKeysPath, channels.Default(), fix.cfgStore.VerifyAdminPassword)
	origKeys := fix.srv.Keys
	fix.srv.Keys = memKeys
	memKey1 := fix.doAdmin(sess, http.MethodPost, "/api/keys",
		`{"name":"W5内存兜底密钥","enabled":true,"idempotency_key":"idem-w5-mem"}`, "127.0.0.1:46012", nil)
	if memKey1.Code != http.StatusOK && memKey1.Code != http.StatusCreated {
		t.Fatalf("fallback json key_create #1 = %d %s", memKey1.Code, memKey1.Body.String())
	}
	memKeyConflict := fix.doAdmin(sess, http.MethodPost, "/api/keys",
		`{"name":"W5冲突名称","enabled":true,"idempotency_key":"idem-w5-mem"}`, "127.0.0.1:46013", nil)
	if memKeyConflict.Code != http.StatusConflict || !strings.Contains(memKeyConflict.Body.String(), `"idempotency_conflict"`) {
		t.Fatalf("WARNING-5 fallback json key conflict = %d %s, want 409 idempotency_conflict", memKeyConflict.Code, memKeyConflict.Body.String())
	}
	fix.srv.Keys = origKeys

	// ---- WARNING-5 (b)：handleAPIAccountUpdate 在非严格 ID 模式下过滤旧版 input.ID 疑似凭据/超长串 ----
	susIDs := []string{
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ3NWxlYWsifQ.sigW5LegacyID",
		"Bearer w5_secret_bearer_token_val",
		"sid=abc; token=w5_secret_cookie_val",
		"w5_overlong_opaque_secret_token_" + strings.Repeat("Z", 50),
	}
	for _, rawID := range susIDs {
		rec := fix.doAdmin(sess, http.MethodPost, "/api/accounts/update",
			fmt.Sprintf(`{"id":%q,"status":"未知非法状态"}`, rawID), "127.0.0.1:46014", nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("update with invalid status = %d %s, want 400", rec.Code, rec.Body.String())
		}
	}
	// 合法 token:<10位十六进制> 仍正常保留。
	opaqueRec := fix.doAdmin(sess, http.MethodPost, "/api/accounts/update",
		`{"id":"token:0123456789","status":"未知非法状态"}`, "127.0.0.1:46015", nil)
	if opaqueRec.Code != http.StatusBadRequest {
		t.Fatalf("update with opaque id + invalid status = %d", opaqueRec.Code)
	}
	var updRows []storage.AdminOperationRow
	if err := fix.sqlStore.DB().Where("module = ? AND action = ?", "accounts", "account_update").Find(&updRows).Error; err != nil {
		t.Fatalf("query account_update audit rows: %v", err)
	}
	updJSON, _ := json.Marshal(updRows)
	for _, rawID := range susIDs {
		if strings.Contains(string(updJSON), rawID) || strings.Contains(string(updJSON), "w5_overlong_opaque_secret_token_") {
			t.Fatalf("WARNING-5 leaked suspicious legacy input.ID %q into audit table: %s", rawID, updJSON)
		}
	}
	if !strings.Contains(string(updJSON), "token:0123456789") {
		t.Fatalf("WARNING-5 opaque token:0123456789 should still be preserved in TargetID: %s", updJSON)
	}
}

// TestC03ReviewFixes_NitsAndNineSupplementaryRoutes 回归验证 NIT-1..NIT-5 及 NIT-6 全部 9 条补充写路由端到端审计落库：
//   - NIT-1：FinalizeAndLinkOnGenerationChange 在 CurrentGeneration 失败时设 X-Jovemage-Audit-Status: uncertain；
//   - NIT-2：GET /api/backups/:id/download 区分 os.ErrNotExist（rejected/backup_not_found）与其他 I/O 错误（failed/backup_download_failed）；
//   - NIT-3：webdav_test / proxy_test / diagnostic_image_run / legacy_task_submit 前置 400 校验拒绝记录 rejected；
//   - NIT-4：GET /api/admin-operations/:id/items 未知/重复参数返回 400；operation_id/idempotency_key 按 rune 计数校验上限；
//   - NIT-6：9 条补充写路由（setup / accounts/probe / accounts/refresh / proxy/test / storage/webdav/test /
//            images/sync/history / tasks / tasks/:id/cancel / backups/upload）全部端到端落库验证。
func TestC03ReviewFixes_NitsAndNineSupplementaryRoutes(t *testing.T) {
	ctx := context.Background()
	fix := newC03AuditFixture(t, "c03-nit-admin-pass-66")

	// 为补充路由装配离线可控依赖（零外网出站）。
	if _, err := fix.accRepo.Create(ctx, accounts.AccountCreateInput{
		Accounts: []map[string]any{{
			"account_id":    "acc-nit-web",
			"access_token":  "tok_nit_web",
			"refresh_token": "rt_nit_web",
			"email":         "nit@example.test",
			"source_type":   "web",
			"status":        "正常",
			"quota":         25,
		}},
		Refresh: false,
	}, accounts.WriteMeta{}, accounts.Actor{ID: "seed"}); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	fix.srv.RemoteStorage = &stubRemoteStorageClient{
		testResult: media.RemoteTestResult{
			OK:         true,
			StatusCode: 207,
			RootExists: true,
			LatencyMs:  5,
			Message:    "WebDAV 连接测试成功",
		},
	}
	fix.srv.ProbeRefresher = &accounts.ProbeRefresher{
		Pool:     fix.pool,
		Durable:  fix.accRepo,
		ProbeFor: chatgptProbeResolver(noopQuotaProbe{}),
		Now:      func() time.Time { return time.Now().UTC() },
	}
	refreshProvider := &countingRefreshProvider{}
	fix.srv.TokenRefresher = &accounts.TokenRefresher{
		Pool: fix.pool,
		RefresherFor: func(accounts.AccountSnapshot) (channels.CredentialRefresher, bool) {
			return refreshProvider, true
		},
	}
	taskStarted := make(chan struct{}, 1)
	taskRelease := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-taskRelease:
		default:
			close(taskRelease)
		}
	})
	fix.srv.Runners = map[string]tasks.RunnerFunc{
		"nit_blocking": func(rctx context.Context, _ tasks.Handle) error {
			select {
			case taskStarted <- struct{}{}:
			default:
			}
			select {
			case <-rctx.Done():
				return rctx.Err()
			case <-taskRelease:
				return nil
			}
		},
	}
	ioBackupCtrl := &c03IOErrBackupController{
		c03FakeLogicBackupController: fix.backupCtrl,
		openErrID:                    "bak_io_open_err",
	}
	fix.srv.LogicBackup = ioBackupCtrl

	loginRec, sess := fix.login(fix.adminPass, "127.0.0.1:47001", nil)
	if loginRec.Code != http.StatusOK || sess == nil {
		t.Fatalf("login failed: %d", loginRec.Code)
	}

	// ---- NIT-2：backup_download 区分 os.ErrNotExist（rejected/backup_not_found）与非 ErrNotExist I/O 错误（failed/backup_download_failed）----
	dlNotFound := fix.doAdmin(sess, http.MethodGet, "/api/backups/bak_does_not_exist/download", "", "127.0.0.1:47002", nil)
	if dlNotFound.Code != http.StatusNotFound {
		t.Fatalf("download missing = %d, want 404", dlNotFound.Code)
	}
	dlIOErr := fix.doAdmin(sess, http.MethodGet, "/api/backups/bak_io_open_err/download", "", "127.0.0.1:47003", nil)
	if dlIOErr.Code != http.StatusInternalServerError {
		t.Fatalf("download io error = %d %s, want 500", dlIOErr.Code, dlIOErr.Body.String())
	}
	dlOps := fix.listOps(sess, "module=backups&action=backup_download")
	var gotNotFoundRej, gotIOErrFail bool
	for _, it := range dlOps.Items {
		if it.TargetID == "bak_does_not_exist" && it.Status == ops.OpStatusRejected && it.ReasonCode == "backup_not_found" {
			gotNotFoundRej = true
		}
		if it.TargetID == "bak_io_open_err" && it.Status == ops.OpStatusFailed && it.ReasonCode == "backup_download_failed" {
			gotIOErrFail = true
		}
	}
	if !gotNotFoundRej || !gotIOErrFail {
		t.Fatalf("NIT-2 backup_download status split failed: notFoundRej=%v ioErrFail=%v items=%+v", gotNotFoundRej, gotIOErrFail, dlOps.Items)
	}

	// ---- NIT-3：4 个入口前置 400 校验拒绝全部记录 rejected ----
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/storage/webdav/test", `{"url":""}`, "127.0.0.1:47004", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("webdav_test bad req = %d, want 400", rec.Code)
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/proxy/test", `{}`, "127.0.0.1:47005", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("proxy_test bad req = %d, want 400", rec.Code)
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/diagnostics/images", `{not-json`, "127.0.0.1:47006", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("diagnostic_image_run bad json = %d, want 400", rec.Code)
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/tasks", `{"type":"","total":1}`, "127.0.0.1:47007", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("legacy_task_submit bad type = %d, want 400", rec.Code)
	}
	for _, pair := range [][2]string{
		{"storage", "webdav_test"},
		{"proxy", "proxy_test"},
		{"diagnostics", "diagnostic_image_run"},
		{"accounts", "legacy_task_submit"},
	} {
		list := fix.listOps(sess, fmt.Sprintf("module=%s&action=%s&status=rejected", pair[0], pair[1]))
		if list.Total < 1 {
			t.Fatalf("NIT-3 missing rejected audit for %s.%s", pair[0], pair[1])
		}
	}

	// ---- NIT-4：items 未知/重复查询参数 400 + operation_id/idempotency_key 按 rune 校验上限 ----
	if rec := fix.doAdmin(sess, http.MethodGet, "/api/admin-operations/op_any/items?unknown_param=1", "", "127.0.0.1:47008", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("NIT-4 items unknown query param = %d, want 400", rec.Code)
	}
	if rec := fix.doAdmin(sess, http.MethodGet, "/api/admin-operations/op_any/items?status=failed&status=succeeded", "", "127.0.0.1:47009", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("NIT-4 items duplicate query param = %d, want 400", rec.Code)
	}
	okOpID64 := url.QueryEscape(strings.Repeat("操", 64))
	badOpID65 := url.QueryEscape(strings.Repeat("操", 65))
	if rec := fix.doAdmin(sess, http.MethodGet, "/api/admin-operations?operation_id="+okOpID64, "", "127.0.0.1:47010", nil); rec.Code != http.StatusOK {
		t.Fatalf("NIT-4 64-rune operation_id = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodGet, "/api/admin-operations?operation_id="+badOpID65, "", "127.0.0.1:47011", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("NIT-4 65-rune operation_id = %d, want 400", rec.Code)
	}
	okIdem128 := url.QueryEscape(strings.Repeat("幂", 128))
	badIdem129 := url.QueryEscape(strings.Repeat("幂", 129))
	if rec := fix.doAdmin(sess, http.MethodGet, "/api/admin-operations?module=settings&idempotency_key="+okIdem128, "", "127.0.0.1:47012", nil); rec.Code != http.StatusOK {
		t.Fatalf("NIT-4 128-rune idempotency_key = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodGet, "/api/admin-operations?module=settings&idempotency_key="+badIdem129, "", "127.0.0.1:47013", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("NIT-4 129-rune idempotency_key = %d, want 400", rec.Code)
	}

	// ---- NIT-6：9 条补充写路由端到端审计落库断言 ----
	// 1) POST /auth/setup -> auth.setup_complete（独立未安装 Server 实测）
	setupCtrl := &stubSetupController{}
	setupCtrl.needsSetup.Store(true)
	setupSrv := NewServer(Options{
		Config:   fix.cfgStore,
		Storage:  fix.sqlStore,
		OpsStore: fix.opsStore,
		Setup:    setupCtrl,
	})
	setupReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/setup",
		strings.NewReader(`{"admin_password":"setup-pass-nit6-99","confirm_password":"setup-pass-nit6-99","database":{"backend":"sqlite"}}`))
	setupReq.Host = "127.0.0.1"
	setupReq.Header.Set("Origin", "http://127.0.0.1")
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	setupSrv.Handler().ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusOK {
		t.Fatalf("POST /auth/setup = %d %s", setupRec.Code, setupRec.Body.String())
	}

	// 2) POST /api/accounts/probe -> accounts.account_probe_legacy
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/accounts/probe", `{"batch_size":1}`, "127.0.0.1:47014", nil); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/accounts/probe = %d %s", rec.Code, rec.Body.String())
	}

	// 3) POST /api/accounts/refresh -> accounts.account_refresh_legacy
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/accounts/refresh", `{"account_id":"acc-nit-web"}`, "127.0.0.1:47015", nil); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/accounts/refresh = %d %s", rec.Code, rec.Body.String())
	}

	// 4) POST /api/proxy/test -> proxy.proxy_test（默认出口直连模式，零外网请求）
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/proxy/test", `{"egress":"default"}`, "127.0.0.1:47016", nil); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/proxy/test = %d %s", rec.Code, rec.Body.String())
	}

	// 5) POST /api/storage/webdav/test -> storage.webdav_test
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/storage/webdav/test",
		`{"url":"https://dav.example.test","root_path":"jovemage/images","username":"u","password":"nit6_dav_secret"}`,
		"127.0.0.1:47017", nil); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/storage/webdav/test = %d %s", rec.Code, rec.Body.String())
	}

	// 6) POST /api/images/sync/history -> storage.storage_sync_history（先配一个已启用节点，只扫描入队不发网）
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/settings", `{
		"patch": {
			"image_storage": {
				"enabled": true,
				"mode": "both",
				"default_node_id": "dav-hist",
				"nodes": [{
					"id": "dav-hist",
					"name": "历史补传节点",
					"url": "https://dav.example.test",
					"root_path": "jovemage/images",
					"username": "u",
					"password": "nit6_hist_secret",
					"enabled": true
				}]
			}
		}
	}`, "127.0.0.1:47018", nil); rec.Code != http.StatusOK {
		t.Fatalf("configure webdav node for sync/history = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fix.doAdmin(sess, http.MethodPost, "/api/images/sync/history", `{"node_id":"dav-hist"}`, "127.0.0.1:47019", nil); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/images/sync/history = %d %s", rec.Code, rec.Body.String())
	}

	// 7) POST /api/tasks -> accounts.legacy_task_submit & 8) POST /api/tasks/:id/cancel -> accounts.legacy_task_cancel
	taskSubmitRec := fix.doAdmin(sess, http.MethodPost, "/api/tasks",
		`{"type":"nit_blocking","tier":"light","total":1,"client_task_id":"cli-nit6-task-1"}`, "127.0.0.1:47020", nil)
	if taskSubmitRec.Code != http.StatusOK {
		t.Fatalf("POST /api/tasks = %d %s", taskSubmitRec.Code, taskSubmitRec.Body.String())
	}
	var taskSubmitPayload struct {
		Task struct {
			TaskID string `json:"task_id"`
		} `json:"task"`
	}
	_ = json.Unmarshal(taskSubmitRec.Body.Bytes(), &taskSubmitPayload)
	if taskSubmitPayload.Task.TaskID == "" {
		t.Fatalf("POST /api/tasks missing task_id: %s", taskSubmitRec.Body.String())
	}
	select {
	case <-taskStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("blocking legacy task did not start")
	}
	taskCancelRec := fix.doAdmin(sess, http.MethodPost, "/api/tasks/"+taskSubmitPayload.Task.TaskID+"/cancel", "", "127.0.0.1:47021", nil)
	if taskCancelRec.Code != http.StatusOK {
		t.Fatalf("POST /api/tasks/:id/cancel = %d %s", taskCancelRec.Code, taskCancelRec.Body.String())
	}
	close(taskRelease)

	// 9) POST /api/backups/upload -> backups.backup_upload（multipart/form-data）
	var mpBuf bytes.Buffer
	mpWriter := multipart.NewWriter(&mpBuf)
	part, err := mpWriter.CreateFormFile("file", "nit6-upload.zip")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = part.Write([]byte("PK\x03\x04nit6-fake-backup-zip-body"))
	_ = mpWriter.Close()
	upReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/backups/upload", &mpBuf)
	upReq.Host = "127.0.0.1"
	upReq.RemoteAddr = "127.0.0.1:47022"
	upReq.Header.Set("Content-Type", mpWriter.FormDataContentType())
	upReq.Header.Set("Origin", "http://127.0.0.1")
	upReq.Header.Set(auth.CSRFHeaderName, sess.csrf)
	upReq.AddCookie(sess.cookie)
	upRec := httptest.NewRecorder()
	fix.handler.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backups/upload = %d %s", upRec.Code, upRec.Body.String())
	}

	// 断言 9 条补充写路由全部产生对应的审计落库记录。
	for _, want := range []struct {
		module string
		action string
		status string
	}{
		{"auth", "setup_complete", ops.OpStatusSucceeded},
		{"accounts", "account_probe_legacy", ""},
		{"accounts", "account_refresh_legacy", ops.OpStatusSucceeded},
		{"proxy", "proxy_test", ops.OpStatusSucceeded},
		{"storage", "webdav_test", ops.OpStatusSucceeded},
		{"storage", "storage_sync_history", ops.OpStatusSucceeded},
		{"accounts", "legacy_task_submit", ops.OpStatusSucceeded},
		{"accounts", "legacy_task_cancel", ops.OpStatusSucceeded},
		{"backups", "backup_upload", ops.OpStatusSucceeded},
	} {
		q := fmt.Sprintf("module=%s&action=%s", want.module, want.action)
		if want.status != "" {
			q += "&status=" + want.status
		}
		res := fix.listOps(sess, q)
		if res.Total < 1 {
			t.Fatalf("NIT-6 missing audit record for %s.%s (status=%q)", want.module, want.action, want.status)
		}
	}

	// ---- NIT-1：FinalizeAndLinkOnGenerationChange 在 CurrentGeneration 失败时设置 X-Jovemage-Audit-Status: uncertain ----
	nit1Store := openP3TestSQLStore(t)
	nit1Ops := ops.NewStore(nit1Store)
	nit1Srv := NewServer(Options{Storage: nit1Store, OpsStore: nit1Ops})
	hdr, err := nit1Ops.BeginSyncOperation(ctx, ops.SyncOperationInput{
		Module:  "backups",
		Action:  "backup_restore",
		ActorID: "admin",
		Summary: "测试代次查询失败",
	})
	if err != nil {
		t.Fatalf("BeginSyncOperation(nit1): %v", err)
	}
	// 先把该条操作标记为 alreadyTerminal=true，再关闭 DB 让 CurrentGeneration 返回错误。
	if _, err := nit1Ops.FinalizeSyncOperation(ctx, hdr.OperationID, ops.FinalizeSyncInput{
		Status:  ops.OpStatusSucceeded,
		Summary: "已完成",
	}); err != nil {
		t.Fatalf("FinalizeSyncOperation(nit1): %v", err)
	}
	_ = nit1Store.Close()
	nit1Sess := &syncAuditSession{
		srv:             nit1Srv,
		store:           nit1Ops,
		opID:            hdr.OperationID,
		alreadyTerminal: true,
		genBefore:       hdr.InstanceGeneration,
		baseReq: ops.SyncOperationInput{
			Module: "backups",
			Action: "backup_restore",
		},
	}
	nit1Rec := httptest.NewRecorder()
	nit1Sess.FinalizeAndLinkOnGenerationChange(nit1Rec, httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/backups/restore", nil), ops.FinalizeSyncInput{
		Status:  ops.OpStatusSucceeded,
		Summary: "完成",
	})
	if got := nit1Rec.Header().Get(HeaderAuditStatus); got != ops.OpStatusUncertain {
		t.Fatalf("NIT-1 CurrentGeneration failure header %s = %q, want %q", HeaderAuditStatus, got, ops.OpStatusUncertain)
	}
}

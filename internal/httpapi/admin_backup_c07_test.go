package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

const c07TestAppVersion = "0.9.1"

var (
	c07AgeArchivePrefix = []byte("age-encryption.org/v1\n")
	c07ZipArchivePrefix = []byte("PK\x03\x04")
)

// c07LogicBackupController 复用生产级 internal/backup 引擎实现 httpapi.LogicBackupController，
// 与 internal/app/sql_wiring.go 保持同口径的导出、上传校验、预检、恢复与重载语义，
// 同时提供可选的测试故障注入钩子以确定性覆盖 A25 故障矩阵。
type c07LogicBackupController struct {
	mu                       sync.Mutex
	store                    *storage.SQLStore
	configStore              *config.Store
	dataDir                  string
	backupDir                string
	imagesDir                string
	stagingDir               string
	appVersion               string
	proxyReg                 *proxy.GroupRegistry
	accDomain                *accounts.SQLAccountsDomain
	keyRepo                  *auth.SQLKeyRepository
	ipPolicyStore            *auth.SQLIPPolicyStore
	sqlCatalog               *media.SQLCatalog
	blobs                    *media.LocalBlobStore
	staging                  *media.LocalBlobStore
	opsStore                 *ops.Store
	accountJobs              *ops.AccountJobEngine
	snapshotCoord            *backup.SnapshotCoordinator
	drainTimeout             time.Duration
	drainInFlightHook        func(ctx context.Context) error
	overrideRestoreBackupDir string
	failAfterSQLSwitch       func() error
	failDuringRollback       func() error
}

func (c *c07LogicBackupController) BackupDir() string { return c.backupDir }

func (c *c07LogicBackupController) List(_ context.Context) ([]backup.LogicBackupSummary, error) {
	return backup.ListLogicBackups(c.backupDir)
}

func (c *c07LogicBackupController) Create(ctx context.Context, includeImages bool, passphrase string) (backup.LogicBackupSummary, error) {
	return backup.CreateLogicBackup(ctx, backup.LogicCreateOptions{
		Store:         c.store,
		ConfigStore:   c.configStore,
		BackupDir:     c.backupDir,
		ImagesDir:     c.imagesDir,
		StagingDir:    c.stagingDir,
		AppVersion:    c.appVersion,
		IncludeImages: includeImages,
		Passphrase:    passphrase,
		Coordinator:   c.snapshotCoord,
	})
}

func (c *c07LogicBackupController) ResolveDownloadPath(idOrFileName string) (string, string, error) {
	return backup.ResolveLogicArchivePath(c.backupDir, idOrFileName)
}

func (c *c07LogicBackupController) SaveUploaded(ctx context.Context, r io.Reader, _ string, maxBytes int64) (backup.LogicBackupSummary, error) {
	if err := os.MkdirAll(c.backupDir, 0o700); err != nil {
		return backup.LogicBackupSummary{}, err
	}
	stagedPath, archiveSHA, sizeBytes, cleanup, err := backup.SaveUploadedLogicArchive(ctx, c.backupDir, r, maxBytes)
	if err != nil {
		return backup.LogicBackupSummary{}, err
	}
	defer cleanup()

	header := make([]byte, len(c07AgeArchivePrefix))
	f, err := os.Open(stagedPath)
	if err != nil {
		return backup.LogicBackupSummary{}, err
	}
	n, readErr := io.ReadFull(f, header)
	_ = f.Close()
	if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) && !errors.Is(readErr, io.EOF) {
		return backup.LogicBackupSummary{}, readErr
	}
	head := header[:n]
	encrypted := bytes.HasPrefix(head, c07AgeArchivePrefix)
	isZip := bytes.HasPrefix(head, c07ZipArchivePrefix)
	if !encrypted && !isZip {
		return backup.LogicBackupSummary{}, fmt.Errorf("%w: uploaded file is neither a ZIP nor an age-encrypted archive", backup.ErrIncompatibleFormat)
	}
	if isZip && !encrypted {
		if err := c07ValidatePlainLogicZipManifest(stagedPath); err != nil {
			return backup.LogicBackupSummary{}, err
		}
	}

	now := time.Now().UTC()
	shortSHA := archiveSHA
	if len(shortSHA) > 8 {
		shortSHA = shortSHA[:8]
	}
	ext := ".zip"
	if encrypted {
		ext = ".zip.age"
	}
	baseID := fmt.Sprintf("jovemage-upload-%s-%s", now.Format("20060102-150405"), shortSHA)
	fileName := baseID + ext
	dstPath := filepath.Join(c.backupDir, fileName)
	for seq := 1; ; seq++ {
		if _, statErr := os.Lstat(dstPath); errors.Is(statErr, os.ErrNotExist) {
			break
		}
		fileName = fmt.Sprintf("%s-%d%s", baseID, seq, ext)
		dstPath = filepath.Join(c.backupDir, fileName)
	}
	if err := os.Rename(stagedPath, dstPath); err != nil {
		return backup.LogicBackupSummary{}, err
	}
	_ = os.Chmod(dstPath, 0o600)

	if items, listErr := backup.ListLogicBackups(c.backupDir); listErr == nil {
		for _, item := range items {
			if item.FileName == fileName {
				return item, nil
			}
		}
	}
	return backup.LogicBackupSummary{
		ID:            strings.TrimSuffix(strings.TrimSuffix(fileName, ".age"), ".zip"),
		FileName:      fileName,
		FormatVersion: backup.LogicFormatVersion,
		CreatedAt:     now.Format(time.RFC3339),
		Encrypted:     encrypted,
		SizeBytes:     sizeBytes,
		SHA256:        archiveSHA,
		Domains:       []string{},
	}, nil
}

func c07ValidatePlainLogicZipManifest(zipPath string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("%w: uploaded zip is unreadable", backup.ErrIncompatibleFormat)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != "manifest.json" {
			continue
		}
		if f.UncompressedSize64 > 4<<20 {
			return fmt.Errorf("%w: manifest.json exceeds limit", backup.ErrArchiveSecurity)
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("%w: cannot open manifest.json", backup.ErrIntegrityCheck)
		}
		raw, readErr := io.ReadAll(io.LimitReader(rc, 4<<20+1))
		_ = rc.Close()
		if readErr != nil || int64(len(raw)) > 4<<20 {
			return fmt.Errorf("%w: manifest.json read failed", backup.ErrIntegrityCheck)
		}
		var hdr struct {
			FormatVersion string `json:"format_version"`
		}
		if err := json.Unmarshal(raw, &hdr); err != nil {
			return fmt.Errorf("%w: invalid manifest.json", backup.ErrIntegrityCheck)
		}
		if strings.TrimSpace(hdr.FormatVersion) != backup.LogicFormatVersion {
			return fmt.Errorf("%w: unsupported format_version %q", backup.ErrIncompatibleFormat, hdr.FormatVersion)
		}
		return nil
	}
	return fmt.Errorf("%w: uploaded zip is missing manifest.json", backup.ErrIncompatibleFormat)
}

func (c *c07LogicBackupController) Inspect(ctx context.Context, idOrFileName string, passphrase string) (*backup.LogicRestorePreview, error) {
	fullPath, _, err := backup.ResolveLogicArchivePath(c.backupDir, idOrFileName)
	if err != nil {
		return nil, err
	}
	return backup.InspectLogicArchive(ctx, backup.LogicInspectOptions{
		ArchivePath:        fullPath,
		Passphrase:         passphrase,
		Store:              c.store,
		ExpectedAppVersion: c.appVersion,
		StagingBaseDir:     c.dataDir,
	})
}

func (c *c07LogicBackupController) Restore(ctx context.Context, req LogicRestoreRequest) (backup.LogicRestoreResult, error) {
	fullPath, _, err := backup.ResolveLogicArchivePath(c.backupDir, req.IDOrFileName)
	if err != nil {
		return backup.LogicRestoreResult{}, err
	}
	c.mu.Lock()
	drainTimeout := c.drainTimeout
	drainHook := c.drainInFlightHook
	backupDir := c.backupDir
	if c.overrideRestoreBackupDir != "" {
		backupDir = c.overrideRestoreBackupDir
	}
	failAfterSQL := c.failAfterSQLSwitch
	failDuringRB := c.failDuringRollback
	c.mu.Unlock()

	return backup.RestoreLogicArchive(ctx, backup.LogicRestoreOptions{
		ArchivePath:           fullPath,
		Passphrase:            req.Passphrase,
		Store:                 c.store,
		ConfigStore:           c.configStore,
		DataDir:               c.dataDir,
		BackupDir:             backupDir,
		ImagesDir:             c.imagesDir,
		StagingDir:            c.stagingDir,
		ExpectedAppVersion:    c.appVersion,
		ConfirmOverwrite:      req.ConfirmOverwrite,
		ExpectedArchiveSHA256: req.ExpectedArchiveSHA256,
		ExpectedInstanceID:    req.ExpectedInstanceID,
		Coordinator:           c.snapshotCoord,
		DrainTimeout:          drainTimeout,
		Hooks: backup.LogicRestoreHooks{
			DrainInFlight: drainHook,
			PauseAndDrainAdminJobs: func(pctx context.Context) error {
				if c.accountJobs != nil {
					return c.accountJobs.PauseAndDrain(pctx)
				}
				if c.opsStore != nil {
					_, mErr := c.opsStore.MarkInterruptedOperations(pctx, "paused_for_maintenance")
					return mErr
				}
				return nil
			},
			ResumeAdminJobs: func(_ context.Context) error {
				if c.accountJobs != nil && (c.store == nil || !c.store.IsMaintenance()) {
					if err := c.accountJobs.Start(context.Background()); err != nil {
						return err
					}
					c.accountJobs.Resume()
				}
				return nil
			},
			ApplyBusinessSettings: func(sctx context.Context, settings map[string]any) error {
				if c.configStore == nil {
					return nil
				}
				return c.configStore.ApplyBusinessSettingsPatch(sctx, settings)
			},
			ReconcileLocalBlobs: func(rctx context.Context) (int, int, error) {
				if c.sqlCatalog == nil || c.blobs == nil {
					return 0, 0, nil
				}
				avail, miss, recErr := c.sqlCatalog.ReconcileLocalBlobs(rctx, c.blobs)
				if recErr != nil {
					return avail, miss, recErr
				}
				if c.staging != nil {
					if _, _, stgErr := c.sqlCatalog.ReconcileStagingBlobs(rctx, c.staging); stgErr != nil {
						return avail, miss, stgErr
					}
				}
				return avail, miss, nil
			},
			ReloadAndVerify: func(vctx context.Context) error {
				if c.proxyReg != nil && c.configStore != nil {
					c.proxyReg.ReloadFromConfig(c.configStore.Raw())
				}
				if c.accDomain != nil {
					if err := c.accDomain.SyncPoolFromDB(vctx); err != nil {
						return err
					}
				}
				if c.keyRepo != nil {
					if err := c.keyRepo.Reload(vctx); err != nil {
						return err
					}
				}
				if c.ipPolicyStore != nil {
					if err := c.ipPolicyStore.Reload(vctx); err != nil {
						return err
					}
				}
				if c.store != nil {
					c.store.SetReadyDomains(storage.AllBusinessDomains...)
				}
				return nil
			},
		},
		TestFailAfterSQLSwitch: failAfterSQL,
		TestFailDuringRollback: failDuringRB,
	})
}

// c07BackupFixture 装配完整隔离的 SQLite + config.json + C03 审计 + 账号/密钥/图库 + 真实 LogicBackupController 测试环境。
type c07BackupFixture struct {
	t             *testing.T
	instanceID    string
	adminPass     string
	rootDir       string
	dataDir       string
	backupDir     string
	imagesDir     string
	stagingDir    string
	cfgPath       string
	cfgStore      *config.Store
	sqlStore      *storage.SQLStore
	opsStore      *ops.Store
	accountJobs   *ops.AccountJobEngine
	accDomain     *accounts.SQLAccountsDomain
	accRepo       *accounts.SQLAccountsRepository
	pool          *accounts.Pool
	keyRepo       *auth.SQLKeyRepository
	ipPolicyStore *auth.SQLIPPolicyStore
	proxyReg      *proxy.GroupRegistry
	sqlCatalog    *media.SQLCatalog
	blobs         *media.LocalBlobStore
	staging       *media.LocalBlobStore
	logger        *observability.Logger
	backupCtrl    *c07LogicBackupController
	srv           *Server
	handler       http.Handler
	cookie        *http.Cookie
	csrfToken     string
}

func newC07BackupFixture(t *testing.T, instanceID, adminPass string, initialConfig map[string]any) *c07BackupFixture {
	t.Helper()
	ctx := context.Background()
	rootDir := t.TempDir()
	dataDir := filepath.Join(rootDir, "data")
	backupDir := filepath.Join(rootDir, "backups")
	imagesDir := filepath.Join(dataDir, "images")
	stagingDir := filepath.Join(dataDir, "image_staging")
	for _, d := range []string{dataDir, backupDir, imagesDir, stagingDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	cfgPath := filepath.Join(rootDir, "config.json")
	hash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}
	seed := map[string]any{
		config.InstanceIDKey:        instanceID,
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: hash,
		config.StorageConfigKey:     map[string]any{"backend": storage.BackendSQLite},
		"log_levels":                []string{"debug", "info", "warning", "error"},
	}
	for k, v := range initialConfig {
		seed[k] = v
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, seed); err != nil {
		t.Fatalf("WriteBootstrapConfig: %v", err)
	}
	cfgStore, err := config.Load(config.LoadOptions{
		Path:    cfgPath,
		Version: c07TestAppVersion,
		Env:     testkit.CleanEnv(nil),
	})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	dbPath := filepath.Join(dataDir, "jovemage.db")
	sqlStore, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dbPath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: instanceID,
		AppVersion: c07TestAppVersion,
	})
	if err != nil {
		t.Fatalf("storage.OpenSQL: %v", err)
	}
	t.Cleanup(func() { _ = sqlStore.Close() })
	sqlStore.SetReadyDomains(storage.AllBusinessDomains...)

	opsStore := ops.NewStore(sqlStore)
	reg := channels.Default()
	proxyReg := proxy.NewGroupRegistry()
	proxyReg.ReloadFromConfig(cfgStore.Raw())

	pool := accounts.NewPool(accounts.NewMemoryRepository(), accounts.PoolConfig{})
	accDomain := accounts.NewSQLAccountsDomain(sqlStore, proxyReg, pool)
	accDomain.SetChannelRegistry(reg)
	accDomain.SetConfigStore(cfgStore)
	accRepo := accounts.NewSQLAccountsRepository(accDomain)
	grpRepo := accounts.FromSQLAccountDomain(accDomain)

	ipPolicyStore := auth.NewSQLIPPolicyStore(sqlStore, auth.SQLIPPolicyOptions{})
	keyRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:          sqlStore,
		Registry:       reg,
		IsAdminSecret:  cfgStore.VerifyAdminPassword,
		OnPolicyChange: func() { _ = ipPolicyStore.Reload(context.Background()) },
	})

	sqlCatalog, err := media.NewSQLCatalog(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLCatalog: %v", err)
	}
	sqlTags, err := media.NewSQLTagStore(sqlStore)
	if err != nil {
		t.Fatalf("NewSQLTagStore: %v", err)
	}
	blobs, err := media.NewLazyLocalBlobStore(imagesDir)
	if err != nil {
		t.Fatalf("NewLazyLocalBlobStore(images): %v", err)
	}
	staging, err := media.NewLazyLocalBlobStore(stagingDir)
	if err != nil {
		t.Fatalf("NewLazyLocalBlobStore(staging): %v", err)
	}
	gallery := &media.Gallery{
		Catalog: sqlCatalog,
		Tags:    sqlTags,
		Blobs:   blobs,
	}

	var srv *Server
	jobEngine := ops.NewAccountJobEngine(ops.AccountJobEngineConfig{
		Store: opsStore,
		ResolveScope: func(rctx context.Context, scope ops.AccountScope) (ops.ResolvedScope, error) {
			return srv.ResolveAccountScope(rctx, scope)
		},
		SetAccountEnabled: func(_ context.Context, _ string, _ bool) (ops.AccountActionOutcome, error) {
			return ops.AccountActionOutcome{Status: ops.ItemStatusSucceeded}, nil
		},
	})
	if err := jobEngine.Start(ctx); err != nil {
		t.Fatalf("jobEngine.Start: %v", err)
	}
	t.Cleanup(func() { _ = jobEngine.Close() })

	logger := observability.NewLogger([]string{"debug", "info", "warning", "error"})
	backupCtrl := &c07LogicBackupController{
		store:         sqlStore,
		configStore:   cfgStore,
		dataDir:       dataDir,
		backupDir:     backupDir,
		imagesDir:     imagesDir,
		stagingDir:    stagingDir,
		appVersion:    c07TestAppVersion,
		proxyReg:      proxyReg,
		accDomain:     accDomain,
		keyRepo:       keyRepo,
		ipPolicyStore: ipPolicyStore,
		sqlCatalog:    sqlCatalog,
		blobs:         blobs,
		staging:       staging,
		opsStore:      opsStore,
		accountJobs:   jobEngine,
		snapshotCoord: backup.NewSnapshotCoordinator(),
	}

	srv = NewServer(Options{
		Config:         cfgStore,
		Storage:        sqlStore,
		Logger:         logger,
		Calls:          observability.NewCallRecorder(),
		OpsStore:       opsStore,
		AccountJobs:    jobEngine,
		Accounts:       pool,
		AccountsRepo:   accRepo,
		AccountGroups:  grpRepo,
		Keys:           keyRepo,
		IPPolicyStore:  ipPolicyStore,
		IPAccessPolicy: NewSQLIPAccessPolicyProvider(ipPolicyStore),
		Proxy:          proxyReg,
		Media:          gallery,
		LogicBackup:    backupCtrl,
		DataDir:        dataDir,
		BackupDir:      backupDir,
		ConfigPath:     cfgPath,
	})
	handler := srv.Handler()

	f := &c07BackupFixture{
		t:             t,
		instanceID:    instanceID,
		adminPass:     adminPass,
		rootDir:       rootDir,
		dataDir:       dataDir,
		backupDir:     backupDir,
		imagesDir:     imagesDir,
		stagingDir:    stagingDir,
		cfgPath:       cfgPath,
		cfgStore:      cfgStore,
		sqlStore:      sqlStore,
		opsStore:      opsStore,
		accountJobs:   jobEngine,
		accDomain:     accDomain,
		accRepo:       accRepo,
		pool:          pool,
		keyRepo:       keyRepo,
		ipPolicyStore: ipPolicyStore,
		proxyReg:      proxyReg,
		sqlCatalog:    sqlCatalog,
		blobs:         blobs,
		staging:       staging,
		logger:        logger,
		backupCtrl:    backupCtrl,
		srv:           srv,
		handler:       handler,
	}
	f.mustLogin(adminPass)
	return f
}

func (f *c07BackupFixture) loginDirect(password string) (*httptest.ResponseRecorder, *http.Cookie, string) {
	f.t.Helper()
	payload, _ := json.Marshal(map[string]string{"password": password})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/auth/login", bytes.NewReader(payload))
	req.Host = "127.0.0.1"
	req.RemoteAddr = "127.0.0.1:48001"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1")
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return rec, nil, ""
	}
	var out struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			cookie = c
			break
		}
	}
	return rec, cookie, out.CSRFToken
}

func (f *c07BackupFixture) mustLogin(password string) {
	f.t.Helper()
	rec, cookie, csrf := f.loginDirect(password)
	if rec.Code != http.StatusOK || cookie == nil || csrf == "" {
		f.t.Fatalf("login failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	f.cookie = cookie
	f.csrfToken = csrf
}

func (f *c07BackupFixture) doAdmin(method, path, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	req.Host = "127.0.0.1"
	req.RemoteAddr = "127.0.0.1:48002"
	if f.cookie != nil {
		req.AddCookie(f.cookie)
	}
	if auth.IsMutatingMethod(method) {
		req.Header.Set("Origin", "http://127.0.0.1")
		req.Header.Set("X-CSRF-Token", f.csrfToken)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f *c07BackupFixture) doAdminJSON(method, path string, payload any) *httptest.ResponseRecorder {
	f.t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatalf("marshal payload: %v", err)
	}
	return f.doAdmin(method, path, string(raw))
}

func (f *c07BackupFixture) doUpload(fieldName, fileName string, content []byte) *httptest.ResponseRecorder {
	f.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if fieldName != "" {
		pw, err := mw.CreateFormFile(fieldName, fileName)
		if err != nil {
			f.t.Fatalf("CreateFormFile: %v", err)
		}
		if _, err := pw.Write(content); err != nil {
			f.t.Fatalf("write upload bytes: %v", err)
		}
	} else {
		if err := mw.WriteField("note", "no-file-field"); err != nil {
			f.t.Fatalf("WriteField: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		f.t.Fatalf("close multipart: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/backups/upload", &buf)
	req.Host = "127.0.0.1"
	req.RemoteAddr = "127.0.0.1:48003"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", "http://127.0.0.1")
	if f.cookie != nil {
		req.AddCookie(f.cookie)
	}
	req.Header.Set("X-CSRF-Token", f.csrfToken)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f *c07BackupFixture) seedGalleryImage(rel, ownerKeyID string, pngBytes []byte) {
	f.t.Helper()
	diskPath := filepath.Join(f.imagesDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(diskPath), 0o755); err != nil {
		f.t.Fatalf("mkdir image parent: %v", err)
	}
	if err := os.WriteFile(diskPath, pngBytes, 0o644); err != nil {
		f.t.Fatalf("write png: %v", err)
	}
	sum := sha256.Sum256(pngBytes)
	w, h := 16, 16
	row := storage.GalleryItemRow{
		RelHash:        storage.HashKeySHA256(rel),
		Rel:            rel,
		Filename:       filepath.Base(rel),
		MediaType:      "image",
		DateStr:        "2026-06-15",
		SizeBytes:      int64(len(pngBytes)),
		Width:          &w,
		Height:         &h,
		SHA256:         hex.EncodeToString(sum[:]),
		OwnerKeyID:     ownerKeyID,
		ChannelID:      "chatgpt",
		Model:          "gpt-image-2.6",
		Operation:      "generate",
		StorageMode:    "local",
		LocalAvailable: true,
		ReplicaStatus:  "available",
		CreatedAtStr:   "2026-06-15T10:00:00Z",
		MTimeS:         time.Now().UTC().Unix(),
		ExtraJSON:      "{}",
	}
	if err := f.sqlStore.DB().Create(&row).Error; err != nil {
		f.t.Fatalf("seed gallery_items: %v", err)
	}
}

func (f *c07BackupFixture) assertNoSecretsInAuditAndLogs(secrets ...string) {
	f.t.Helper()
	// 1. 核对 GET /api/admin-operations 跨代全量审计头与每条操作的详情/事件。
	listRec := f.doAdmin(http.MethodGet, "/api/admin-operations?include_previous_generations=true&page_size=100", "")
	assertStatusAndJSONContentType(f.t, listRec, http.StatusOK)
	testkit.AssertNoSecrets(f.t, "GET /api/admin-operations", listRec.Body.String(), secrets...)

	var listResp ops.ListOperationsResult
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		f.t.Fatalf("decode admin-operations list: %v", err)
	}
	for _, item := range listResp.Items {
		detailRec := f.doAdmin(http.MethodGet, "/api/admin-operations/"+url.PathEscape(item.OperationID), "")
		assertStatusAndJSONContentType(f.t, detailRec, http.StatusOK)
		testkit.AssertNoSecrets(f.t, "GET /api/admin-operations/"+item.OperationID, detailRec.Body.String(), secrets...)
	}

	// 2. 核对服务端内存日志缓冲记录。
	logRecords, err := json.Marshal(f.logger.Records(1000))
	if err != nil {
		f.t.Fatalf("marshal logger records: %v", err)
	}
	testkit.AssertNoSecrets(f.t, "server observability logger", string(logRecords), secrets...)
}

func c07BuildZipWithoutManifest(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("random.txt")
	if err != nil {
		t.Fatalf("create zip entry: %v", err)
	}
	_, _ = w.Write([]byte("not a jovemage-v3 backup"))
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

type c07TripwireRoundTripper struct {
	hits atomic.Int64
}

func (rt *c07TripwireRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.hits.Add(1)
	return nil, fmt.Errorf("unexpected external outbound request in offline C07 test: %s %s", req.Method, req.URL.String())
}

// TestC07Backup_A24_ArchiveLifecyclePlaintextEncryptedAndImages 完整验证 A24 归档生命周期：
//   - 明文不含图 / 明文含图 / 加密归档创建与密码参数校验；
//   - GET/HEAD /api/backups 的 Cache-Control: no-store 与列表展示；
//   - POST /api/backups/inspect 对加密包缺密码/错密码/正确密码及只读性断言；
//   - GET/HEAD /api/backups/:id/download 的鉴权、JSON 404、路径穿越拦截、安全响应头与二进制流完整性；
//   - POST /api/backups/upload 的缺字段/损坏包拦截、合法归档回传上传与失败零残留；
//   - 全链路零密泄露（密码、上游账号 token、API Key 明文均不进入审计与日志）。
func TestC07Backup_A24_ArchiveLifecyclePlaintextEncryptedAndImages(t *testing.T) {
	const (
		adminPass       = "C07-A24-Admin-Pass!123"
		accAccessToken  = "tok_c07_a24_upstream_secret_alpha999"
		accRefreshToken = "rt_c07_a24_refresh_secret_beta888"
		encPassphrase   = "C07-Enc-Archive-Secret!7788"
		wrongPassphrase = "C07-Wrong-Passphrase!0000"
		rejectedPass    = "C07-Should-Not-Leak-Unencrypted!11"
	)

	f := newC07BackupFixture(t, "inst_c07_a24_lifecycle", adminPass, map[string]any{
		"base_url": "https://c07-a24.example.test",
	})

	// 预先写入测试账号（含敏感凭据）、应用 API Key 与合法 PNG 图库条目。
	impRec := f.doAdmin(http.MethodPost, "/api/accounts", fmt.Sprintf(
		`{"accounts":[{"account_id":"acc-c07-a24-1","access_token":%q,"refresh_token":%q,"email":"a24@example.test","source_type":"web","status":"正常","quota":30}],"refresh":false}`,
		accAccessToken, accRefreshToken,
	))
	assertStatusAndJSONContentType(t, impRec, http.StatusOK)

	keyRec := f.doAdmin(http.MethodPost, "/api/keys", `{"name":"c07-a24-key","allowed_channels":["chatgpt"]}`)
	assertStatusAndJSONContentType(t, keyRec, http.StatusOK)
	keyBody := decodeJSONObject(t, keyRec)
	rawAPIKey, _ := keyBody["key"].(string)
	keyID, _ := assertObjectField(t, keyBody, "item")["id"].(string)
	if rawAPIKey == "" || keyID == "" {
		t.Fatalf("expected created key secret and id, got %+v", keyBody)
	}

	samplePNG := mustMakeTestPNG(t, 16, 16, color.RGBA{R: 40, G: 160, B: 230, A: 255})
	f.seedGalleryImage("2026/06/15/c07-a24-pic.png", keyID, samplePNG)

	secrets := []string{
		adminPass, accAccessToken, accRefreshToken, rawAPIKey,
		encPassphrase, wrongPassphrase, rejectedPass,
	}

	// 1. 创建明文不含图归档（include_images=false, encrypt=false）。
	plainDataRec := f.doAdminJSON(http.MethodPost, "/api/backups", map[string]any{
		"include_images": false,
		"encrypt":        false,
	})
	assertStatusAndJSONContentType(t, plainDataRec, http.StatusOK)
	assertHeaderEquals(t, plainDataRec, "Cache-Control", "no-store")
	plainDataBody := decodeJSONObject(t, plainDataRec)
	assertNonEmptyStringField(t, plainDataBody, "operation_id")
	plainDataItem := assertObjectField(t, plainDataBody, "item")
	assertStringField(t, plainDataItem, "format_version", backup.LogicFormatVersion)
	assertBoolField(t, plainDataItem, "encrypted", false)
	assertBoolField(t, plainDataItem, "include_images", false)
	assertStringField(t, plainDataItem, "mode", backup.LogicModeDataOnly)
	plainDataID := assertNonEmptyStringField(t, plainDataItem, "id")
	plainDataFile := assertNonEmptyStringField(t, plainDataItem, "file_name")
	plainDataSHA := assertNonEmptyStringField(t, plainDataItem, "sha256")
	testkit.AssertNoSecrets(t, "create plain data_only", plainDataRec.Body.String(), secrets...)

	// 2. 创建明文含图归档（include_images=true, encrypt=false）。
	plainFullRec := f.doAdminJSON(http.MethodPost, "/api/backups", map[string]any{
		"include_images": true,
		"encrypt":        false,
	})
	assertStatusAndJSONContentType(t, plainFullRec, http.StatusOK)
	assertHeaderEquals(t, plainFullRec, "Cache-Control", "no-store")
	plainFullBody := decodeJSONObject(t, plainFullRec)
	assertNonEmptyStringField(t, plainFullBody, "operation_id")
	plainFullItem := assertObjectField(t, plainFullBody, "item")
	assertStringField(t, plainFullItem, "format_version", backup.LogicFormatVersion)
	assertBoolField(t, plainFullItem, "encrypted", false)
	assertBoolField(t, plainFullItem, "include_images", true)
	assertStringField(t, plainFullItem, "mode", backup.LogicModeFull)
	plainFullFile := assertNonEmptyStringField(t, plainFullItem, "file_name")

	// 3. 加密归档参数校验负例（全部 400 validation_error）。
	badCreateCases := []struct {
		name    string
		payload map[string]any
	}{
		{
			name: "encrypt_false_with_passphrase",
			payload: map[string]any{
				"include_images": false,
				"encrypt":        false,
				"passphrase":     rejectedPass,
			},
		},
		{
			name: "encrypt_true_empty_passphrase",
			payload: map[string]any{
				"include_images": false,
				"encrypt":        true,
				"passphrase":     "",
			},
		},
		{
			name: "encrypt_true_whitespace_passphrase",
			payload: map[string]any{
				"include_images": false,
				"encrypt":        true,
				"passphrase":     "   \t\n ",
			},
		},
		{
			name: "encrypt_true_confirm_mismatch",
			payload: map[string]any{
				"include_images":     false,
				"encrypt":            true,
				"passphrase":         encPassphrase,
				"confirm_passphrase": wrongPassphrase,
			},
		},
	}
	for _, tc := range badCreateCases {
		rec := f.doAdminJSON(http.MethodPost, "/api/backups", tc.payload)
		assertDetailError(t, rec, http.StatusBadRequest, "validation_error")
		assertHeaderEquals(t, rec, "Cache-Control", "no-store")
		testkit.AssertNoSecrets(t, "bad create "+tc.name, rec.Body.String(), secrets...)
	}

	// 4. 合法创建加密归档（encrypt=true 且两次密码一致）。
	encRec := f.doAdminJSON(http.MethodPost, "/api/backups", map[string]any{
		"include_images":     false,
		"encrypt":            true,
		"passphrase":         encPassphrase,
		"confirm_passphrase": encPassphrase,
	})
	assertStatusAndJSONContentType(t, encRec, http.StatusOK)
	assertHeaderEquals(t, encRec, "Cache-Control", "no-store")
	encBody := decodeJSONObject(t, encRec)
	assertNonEmptyStringField(t, encBody, "operation_id")
	encItem := assertObjectField(t, encBody, "item")
	assertStringField(t, encItem, "format_version", backup.LogicFormatVersion)
	assertBoolField(t, encItem, "encrypted", true)
	encID := assertNonEmptyStringField(t, encItem, "id")
	encFile := assertNonEmptyStringField(t, encItem, "file_name")
	if !strings.HasSuffix(strings.ToLower(encFile), ".zip.age") {
		t.Fatalf("encrypted archive filename = %q, want .zip.age suffix", encFile)
	}
	testkit.AssertNoSecrets(t, "create encrypted archive", encRec.Body.String(), secrets...)

	// 5. GET / HEAD /api/backups：均携带 Cache-Control: no-store，列表含全部 3 个归档，HEAD 零响应体。
	listRec := f.doAdmin(http.MethodGet, "/api/backups", "")
	assertStatusAndJSONContentType(t, listRec, http.StatusOK)
	assertHeaderEquals(t, listRec, "Cache-Control", "no-store")
	listBody := decodeJSONObject(t, listRec)
	assertStringField(t, listBody, "format_version", backup.LogicFormatVersion)
	assertStringField(t, listBody, "mode", "logic")
	assertNumberField(t, listBody, "total", 3)
	listedFiles := map[string]bool{}
	for _, rawItem := range assertArrayField(t, listBody, "items") {
		m, _ := rawItem.(map[string]any)
		if fn, _ := m["file_name"].(string); fn != "" {
			listedFiles[fn] = true
		}
	}
	for _, wantFile := range []string{plainDataFile, plainFullFile, encFile} {
		if !listedFiles[wantFile] {
			t.Fatalf("GET /api/backups missing archive %q; got %v", wantFile, listedFiles)
		}
	}
	headListRec := f.doAdmin(http.MethodHead, "/api/backups", "")
	assertHeadEmpty(t, headListRec, http.StatusOK)
	assertHeaderEquals(t, headListRec, "Cache-Control", "no-store")

	// 6. POST /api/backups/inspect（加密归档，使用 file_name 精确指向 .zip.age 避免同秒创建明/密包时 id 碰撞）：
	//    缺密码 400 password_required、错密码 400 invalid_password、正确密码 200 且只读。
	var accBefore, keyBefore, galleryBefore int64
	f.sqlStore.DB().Model(&storage.AccountRow{}).Count(&accBefore)
	f.sqlStore.DB().Model(&storage.AuthKeyRow{}).Count(&keyBefore)
	f.sqlStore.DB().Model(&storage.GalleryItemRow{}).Count(&galleryBefore)
	genBefore, err := f.sqlStore.CurrentConsoleGeneration(context.Background())
	if err != nil {
		t.Fatalf("CurrentConsoleGeneration: %v", err)
	}

	inspectNoPass := f.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{"file_name": encFile})
	assertDetailError(t, inspectNoPass, http.StatusBadRequest, "password_required")
	assertHeaderEquals(t, inspectNoPass, "Cache-Control", "no-store")

	inspectWrongPass := f.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{
		"file_name":  encFile,
		"passphrase": wrongPassphrase,
	})
	assertDetailError(t, inspectWrongPass, http.StatusBadRequest, "invalid_password")
	assertHeaderEquals(t, inspectWrongPass, "Cache-Control", "no-store")
	testkit.AssertNoSecrets(t, "inspect wrong pass", inspectWrongPass.Body.String(), secrets...)

	inspectOK := f.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{
		"file_name":  encFile,
		"passphrase": encPassphrase,
	})
	assertStatusAndJSONContentType(t, inspectOK, http.StatusOK)
	assertHeaderEquals(t, inspectOK, "Cache-Control", "no-store")
	inspectBody := decodeJSONObject(t, inspectOK)
	assertBoolField(t, inspectBody, "ok", true)
	assertBoolField(t, inspectBody, "encrypted", true)
	assertNonEmptyStringField(t, inspectBody, "archive_sha256")
	assertStringField(t, inspectBody, "target_instance_id", f.instanceID)
	assertNonEmptyStringField(t, inspectBody, "operation_id")
	manifestObj := assertObjectField(t, inspectBody, "manifest")
	assertStringField(t, manifestObj, "format_version", backup.LogicFormatVersion)
	if _, exists := inspectBody["warnings"]; !exists {
		t.Fatalf("inspect response missing warnings field: %+v", inspectBody)
	}
	assertObjectField(t, inspectBody, "impact_summary")
	testkit.AssertNoSecrets(t, "inspect ok", inspectOK.Body.String(), secrets...)

	// 验证预检严格只读：业务表计数、console_generation 与维护态均零变更。
	var accAfter, keyAfter, galleryAfter int64
	f.sqlStore.DB().Model(&storage.AccountRow{}).Count(&accAfter)
	f.sqlStore.DB().Model(&storage.AuthKeyRow{}).Count(&keyAfter)
	f.sqlStore.DB().Model(&storage.GalleryItemRow{}).Count(&galleryAfter)
	genAfter, _ := f.sqlStore.CurrentConsoleGeneration(context.Background())
	if accAfter != accBefore || keyAfter != keyBefore || galleryAfter != galleryBefore || genAfter != genBefore {
		t.Fatalf("inspect mutated DB state: acc %d->%d key %d->%d gallery %d->%d gen %d->%d",
			accBefore, accAfter, keyBefore, keyAfter, galleryBefore, galleryAfter, genBefore, genAfter)
	}
	if f.sqlStore.IsMaintenance() {
		t.Fatal("inspect must NOT enter maintenance mode")
	}

	// 7. GET/HEAD /api/backups/:id/download：未登录 401、不存在 JSON 404、路径穿越拦截、正常二进制流下载。
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		unauthReq := httptest.NewRequest(method, "http://127.0.0.1/api/backups/"+url.PathEscape(plainDataID)+"/download", nil)
		unauthRec := httptest.NewRecorder()
		f.handler.ServeHTTP(unauthRec, unauthReq)
		if unauthRec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth %s download = %d, want 401", method, unauthRec.Code)
		}
		assertHeaderEquals(t, unauthRec, "Cache-Control", "no-store")
		if method == http.MethodHead && unauthRec.Body.Len() != 0 {
			t.Fatalf("unauth HEAD download bodyLen = %d, want 0", unauthRec.Body.Len())
		}
	}

	notFoundGet := f.doAdmin(http.MethodGet, "/api/backups/no-such-backup-999/download", "")
	assertDetailError(t, notFoundGet, http.StatusNotFound, "backup_not_found")
	assertHeaderEquals(t, notFoundGet, "Cache-Control", "no-store")
	notFoundHead := f.doAdmin(http.MethodHead, "/api/backups/no-such-backup-999/download", "")
	assertHeadEmpty(t, notFoundHead, http.StatusNotFound)
	assertHeaderEquals(t, notFoundHead, "Cache-Control", "no-store")

	// 路径穿越与非法字符拦截：必须在任何情况下拒绝且返回 JSON 错误（绝不返回 200 二进制流）。
	for _, badPath := range []string{
		"/api/backups/..%2Fevil.zip/download",
		"/api/backups/..%5Cevil.zip/download",
		"/api/backups/.hidden.zip/download",
		"/api/backups/evil:ads.zip/download",
	} {
		badRec := f.doAdmin(http.MethodGet, badPath, "")
		assertDetailError(t, badRec, http.StatusBadRequest, "archive_security_violation")
		assertHeaderEquals(t, badRec, "Cache-Control", "no-store")
	}
	rawTraversalRec := f.doAdmin(http.MethodGet, "/api/backups/../evil.zip/download", "")
	if rawTraversalRec.Code == http.StatusOK || !strings.Contains(strings.ToLower(rawTraversalRec.Header().Get("Content-Type")), "application/json") {
		t.Fatalf("raw traversal download must be rejected with JSON error, got status=%d ct=%q body=%s",
			rawTraversalRec.Code, rawTraversalRec.Header().Get("Content-Type"), rawTraversalRec.Body.String())
	}

	// 正常下载明文 .zip 归档与加密 .zip.age 归档（GET 二进制流 + HEAD 空体）。
	dlPlainRec := f.doAdmin(http.MethodGet, "/api/backups/"+url.PathEscape(plainDataID)+"/download", "")
	if dlPlainRec.Code != http.StatusOK {
		t.Fatalf("GET plain download = %d %s", dlPlainRec.Code, dlPlainRec.Body.String())
	}
	assertHeaderEquals(t, dlPlainRec, "Cache-Control", "no-store")
	assertHeaderEquals(t, dlPlainRec, "X-Content-Type-Options", "nosniff")
	if ct := dlPlainRec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("plain download Content-Type = %q, want application/zip", ct)
	}
	if cd := dlPlainRec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, plainDataFile) {
		t.Fatalf("plain download Content-Disposition = %q, want attachment with %q", cd, plainDataFile)
	}
	plainBytes := dlPlainRec.Body.Bytes()
	if len(plainBytes) == 0 || !bytes.HasPrefix(plainBytes, c07ZipArchivePrefix) {
		t.Fatalf("plain download bytes invalid (len=%d)", len(plainBytes))
	}
	dlSum := sha256.Sum256(plainBytes)
	if hex.EncodeToString(dlSum[:]) != plainDataSHA {
		t.Fatalf("downloaded plain sha256 = %x, want %s", dlSum, plainDataSHA)
	}

	headPlainRec := f.doAdmin(http.MethodHead, "/api/backups/"+url.PathEscape(plainDataID)+"/download", "")
	assertHeadEmpty(t, headPlainRec, http.StatusOK)
	assertHeaderEquals(t, headPlainRec, "Cache-Control", "no-store")
	assertHeaderEquals(t, headPlainRec, "X-Content-Type-Options", "nosniff")

	dlEncRec := f.doAdmin(http.MethodGet, "/api/backups/"+url.PathEscape(encFile)+"/download", "")
	if dlEncRec.Code != http.StatusOK {
		t.Fatalf("GET encrypted download = %d %s", dlEncRec.Code, dlEncRec.Body.String())
	}
	if ct := dlEncRec.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("encrypted download Content-Type = %q, want application/octet-stream", ct)
	}
	encBytes := dlEncRec.Body.Bytes()
	if !bytes.HasPrefix(encBytes, c07AgeArchivePrefix) {
		t.Fatalf("encrypted download missing age header (len=%d)", len(encBytes))
	}
	_ = encID

	// 8. POST /api/backups/upload：缺 file 字段、非法/损坏归档拦截，合法归档上传成功。
	uploadMissingFile := f.doUpload("", "", nil)
	assertDetailError(t, uploadMissingFile, http.StatusBadRequest, "invalid_request")
	assertHeaderEquals(t, uploadMissingFile, "Cache-Control", "no-store")

	uploadJunk := f.doUpload("file", "corrupt.zip", []byte("not-a-valid-zip-or-age-payload"))
	assertStatusAndJSONContentType(t, uploadJunk, http.StatusBadRequest)
	assertHeaderEquals(t, uploadJunk, "Cache-Control", "no-store")
	junkCode := assertStringFieldAnyOf(t, assertObjectField(t, decodeJSONObject(t, uploadJunk), "detail"), "code",
		"incompatible_format", "integrity_check_failed", "backup_upload_failed")
	if junkCode == "" {
		t.Fatal("expected non-empty error code for corrupt upload")
	}

	uploadNoManifestZip := f.doUpload("file", "no-manifest.zip", c07BuildZipWithoutManifest(t))
	assertDetailError(t, uploadNoManifestZip, http.StatusBadRequest, "incompatible_format")

	// 确认失败上传未残留多余归档文件。
	if items, err := backup.ListLogicBackups(f.backupDir); err != nil || len(items) != 3 {
		t.Fatalf("failed uploads polluted backupDir: len=%d err=%v", len(items), err)
	}

	uploadValid := f.doUpload("file", plainDataFile, plainBytes)
	assertStatusAndJSONContentType(t, uploadValid, http.StatusOK)
	assertHeaderEquals(t, uploadValid, "Cache-Control", "no-store")
	uploadBody := decodeJSONObject(t, uploadValid)
	assertBoolField(t, uploadBody, "ok", true)
	assertNonEmptyStringField(t, uploadBody, "operation_id")
	uploadedItem := assertObjectField(t, uploadBody, "item")
	assertNonEmptyStringField(t, uploadedItem, "id")
	assertStringField(t, uploadedItem, "sha256", plainDataSHA)
	assertBoolField(t, uploadedItem, "encrypted", false)
	testkit.AssertNoSecrets(t, "upload valid archive", uploadValid.Body.String(), secrets...)

	// 9. 零密泄露全局断言：遍历所有审计操作头、详情事件与服务端日志，确认无任何密码/凭据明文泄露。
	f.assertNoSecretsInAuditAndLogs(secrets...)
}

// TestC07Backup_A24_R2SettingsSecretPreservationAndNoRealOutbound 验证 A24 R2 备份设置：
//   - 通过 POST /api/settings 仅提交 backup patch 写入 R2 密钥与加密口令；
//   - GET /api/settings 仅回显 has_secret_access_key=true / has_passphrase=true，绝不回传明文；
//   - 二次提交仅修改 rotation_keep 并将 secret_access_key/passphrase 留空 + has_*=true 时，内部真实密钥与口令完整沿用；
//   - 审计与日志零明文泄露，且全程零真实外部网络请求。
func TestC07Backup_A24_R2SettingsSecretPreservationAndNoRealOutbound(t *testing.T) {
	const (
		adminPass     = "C07-R2-Admin-Pass!456"
		r2Secret      = "r2-super-secret-value"
		r2EncPassword = "r2-enc-secret-value"
	)

	// 挂载全局 HTTP 出站熔断探针，确保保存/读取 R2 备份配置期间绝不触发任何真实外部网络请求。
	tripwire := &c07TripwireRoundTripper{}
	origTransport := http.DefaultTransport
	http.DefaultTransport = tripwire
	t.Cleanup(func() { http.DefaultTransport = origTransport })

	f := newC07BackupFixture(t, "inst_c07_a24_r2_settings", adminPass, nil)
	secrets := []string{adminPass, r2Secret, r2EncPassword}

	// 1. 首次提交完整 R2 备份配置（expected_generation=0）。
	save1 := f.doAdminJSON(http.MethodPost, "/api/settings", map[string]any{
		"patch": map[string]any{
			"backup": map[string]any{
				"enabled":           true,
				"provider":          "cloudflare_r2",
				"account_id":        "acct-test",
				"access_key_id":     "ak-test",
				"secret_access_key": r2Secret,
				"bucket":            "jm-bak",
				"prefix":            "daily",
				"interval_minutes":  120,
				"rotation_keep":     5,
				"encrypt":           true,
				"passphrase":        r2EncPassword,
				"include": map[string]any{
					"config":             true,
					"logs":               true,
					"dashboard_metrics":  true,
					"image_tasks":        true,
					"accounts_snapshot":  true,
					"auth_keys_snapshot": true,
					"images":             false,
				},
			},
		},
		"expected_generation": 0,
	})
	assertStatusAndJSONContentType(t, save1, http.StatusOK)
	testkit.AssertNoSecrets(t, "POST /api/settings r2 initial", save1.Body.String(), secrets...)
	body1 := decodeJSONObject(t, save1)
	assertNumberField(t, body1, "generation", 1)

	// 2. GET /api/settings 校验脱敏投影：has_secret_access_key=true、has_passphrase=true，且响应体绝不含明文。
	get1 := f.doAdmin(http.MethodGet, "/api/settings", "")
	assertStatusAndJSONContentType(t, get1, http.StatusOK)
	testkit.AssertNoSecrets(t, "GET /api/settings r2 initial", get1.Body.String(), secrets...)
	get1Cfg := assertObjectField(t, decodeJSONObject(t, get1), "config")
	backupView1 := assertObjectField(t, get1Cfg, "backup")
	assertBoolField(t, backupView1, "enabled", true)
	assertStringField(t, backupView1, "provider", "cloudflare_r2")
	assertStringField(t, backupView1, "account_id", "acct-test")
	assertStringField(t, backupView1, "access_key_id", "")
	assertBoolField(t, backupView1, "has_access_key_id", true)
	assertStringField(t, backupView1, "bucket", "jm-bak")
	assertStringField(t, backupView1, "prefix", "daily")
	assertNumberField(t, backupView1, "interval_minutes", 120)
	assertNumberField(t, backupView1, "rotation_keep", 5)
	assertBoolField(t, backupView1, "encrypt", true)
	assertBoolField(t, backupView1, "has_secret_access_key", true)
	assertBoolField(t, backupView1, "has_passphrase", true)

	// 3. 再次更新 rotation_keep=7，并将 access_key_id=""/secret_access_key=""/passphrase="" 配合 has_*=true 回传。
	save2 := f.doAdminJSON(http.MethodPost, "/api/settings", map[string]any{
		"patch": map[string]any{
			"backup": map[string]any{
				"enabled":               true,
				"provider":              "cloudflare_r2",
				"account_id":            "acct-test",
				"access_key_id":         "",
				"has_access_key_id":     true,
				"secret_access_key":     "",
				"has_secret_access_key": true,
				"bucket":                "jm-bak",
				"prefix":                "daily",
				"interval_minutes":      120,
				"rotation_keep":         7,
				"encrypt":               true,
				"passphrase":            "",
				"has_passphrase":        true,
				"include": map[string]any{
					"config":             true,
					"logs":               true,
					"dashboard_metrics":  true,
					"image_tasks":        true,
					"accounts_snapshot":  true,
					"auth_keys_snapshot": true,
					"images":             false,
				},
			},
		},
		"expected_generation": 1,
	})
	assertStatusAndJSONContentType(t, save2, http.StatusOK)
	testkit.AssertNoSecrets(t, "POST /api/settings r2 rotate_keep", save2.Body.String(), secrets...)
	body2 := decodeJSONObject(t, save2)
	assertNumberField(t, body2, "generation", 2)

	// 4. 核对脱敏视图更新为 rotation_keep=7 且 has_* 仍为 true；磁盘与 ConfigStore.Raw 内部真实秘密未被清空！
	get2 := f.doAdmin(http.MethodGet, "/api/settings", "")
	assertStatusAndJSONContentType(t, get2, http.StatusOK)
	testkit.AssertNoSecrets(t, "GET /api/settings r2 after update", get2.Body.String(), secrets...)
	backupView2 := assertObjectField(t, assertObjectField(t, decodeJSONObject(t, get2), "config"), "backup")
	assertNumberField(t, backupView2, "rotation_keep", 7)
	assertStringField(t, backupView2, "access_key_id", "")
	assertBoolField(t, backupView2, "has_access_key_id", true)
	assertBoolField(t, backupView2, "has_secret_access_key", true)
	assertBoolField(t, backupView2, "has_passphrase", true)

	diskBackup, _ := readRaw(t, f.cfgPath)["backup"].(map[string]any)
	if diskBackup["access_key_id"] != "ak-test" {
		t.Fatalf("disk backup.access_key_id = %#v, want preserved %q", diskBackup["access_key_id"], "ak-test")
	}
	if diskBackup["secret_access_key"] != r2Secret {
		t.Fatalf("disk backup.secret_access_key = %#v, want preserved %q", diskBackup["secret_access_key"], r2Secret)
	}
	if diskBackup["passphrase"] != r2EncPassword {
		t.Fatalf("disk backup.passphrase = %#v, want preserved %q", diskBackup["passphrase"], r2EncPassword)
	}
	rawBackup, _ := f.cfgStore.Raw()["backup"].(map[string]any)
	if rawBackup["access_key_id"] != "ak-test" || rawBackup["secret_access_key"] != r2Secret || rawBackup["passphrase"] != r2EncPassword {
		t.Fatalf("in-memory ConfigStore.Raw backup secrets lost: %#v", rawBackup)
	}

	// 4b. 携带 has_secret_access_key=true 提交新密钥必须覆盖旧密钥，不可被旧值吞掉。
	const r2SecretRotated = "r2-super-secret-rotated-v2"
	secrets = append(secrets, r2SecretRotated)
	save3 := f.doAdminJSON(http.MethodPost, "/api/settings", map[string]any{
		"patch": map[string]any{
			"backup": map[string]any{
				"secret_access_key":     r2SecretRotated,
				"has_secret_access_key": true,
			},
		},
		"expected_generation": 2,
	})
	assertStatusAndJSONContentType(t, save3, http.StatusOK)
	testkit.AssertNoSecrets(t, "POST /api/settings r2 rotate secret", save3.Body.String(), secrets...)
	if got := map[string]any(f.cfgStore.Raw()["backup"].(map[string]any))["secret_access_key"]; got != r2SecretRotated {
		t.Fatalf("rotated secret_access_key = %#v, want %q", got, r2SecretRotated)
	}

	// 5. 审计与日志零明文泄露，且外部 HTTP 请求次数严格为 0。
	f.assertNoSecretsInAuditAndLogs(secrets...)
	if hits := tripwire.hits.Load(); hits != 0 {
		t.Fatalf("expected 0 external network requests, got %d", hits)
	}
}

// TestC07Backup_A25_BlankImportAndOverwriteRestoreWithIsolationAndJ14 完整验证 A25 恢复矩阵：
//   - 源实例构造账号、应用密钥、图库、管理员历史作业及含外部 recovery_json 的 image_tasks，导出不含图与含图两份归档；
//   - 空白目标实例导入：target_is_blank=true、无需 confirm_overwrite=true、保留目标 instance_id 与管理员密码、
//     local_images_missing 精确反映缺图、J14 operation_id 直查可达、image_tasks.recovery_json 规范化禁用外部回查；
//   - 非空目标实例覆盖恢复：target_is_blank=false、confirm_overwrite=false / 篡改 SHA / 篡改 instance_id 均返回
//     409 confirmation_mismatch 且零变更；正确绑定后成功恢复并自动产出 safety_snapshot_file、保持目标身份与密码不变、
//     推进 console_generation、J14 新代次 operation_id 直查可达、旧代次运行中作业被中断且隔离不复活。
func TestC07Backup_A25_BlankImportAndOverwriteRestoreWithIsolationAndJ14(t *testing.T) {
	const (
		srcInstanceID       = "inst_c07_a25_source"
		srcAdminPass        = "C07-Src-Admin-Pass!111"
		blankInstanceID     = "inst_c07_a25_blank_target"
		blankAdminPass      = "C07-Blank-Admin-Pass!222"
		overwriteInstanceID = "inst_c07_a25_overwrite_target"
		overwriteAdminPass  = "C07-Overwrite-Admin-Pass!333"
		srcAccToken         = "tok_c07_src_origin_secret_111"
		tgtAccToken         = "tok_c07_tgt_existing_secret_333"
	)

	// === 1. 构造源实例数据并导出 data_only（不含图）与 full（含图）归档 ===
	src := newC07BackupFixture(t, srcInstanceID, srcAdminPass, map[string]any{
		"base_url":                  "https://src-origin.example.test",
		"image_account_daily_limit": 42,
	})
	impRec := src.doAdmin(http.MethodPost, "/api/accounts", fmt.Sprintf(
		`{"accounts":[{"account_id":"acc-src-01","access_token":%q,"email":"src01@example.test","source_type":"web","status":"正常","quota":25}],"refresh":false}`,
		srcAccToken,
	))
	assertStatusAndJSONContentType(t, impRec, http.StatusOK)

	srcKeyRec := src.doAdmin(http.MethodPost, "/api/keys", `{"name":"src-app-key","allowed_channels":["chatgpt"]}`)
	assertStatusAndJSONContentType(t, srcKeyRec, http.StatusOK)
	srcKeyID, _ := assertObjectField(t, decodeJSONObject(t, srcKeyRec), "item")["id"].(string)

	srcPNG := mustMakeTestPNG(t, 16, 16, color.RGBA{R: 120, G: 60, B: 200, A: 255})
	const srcImageRel = "2026/06/15/src-pic.png"
	src.seedGalleryImage(srcImageRel, srcKeyID, srcPNG)

	// 源实例写入一条带外部回查凭据摘要与调度时间的 pending_verification image_task。
	nowS := time.Now().UTC().Unix()
	srcTask := storage.ImageTaskRow{
		TaskID:          "task-src-recovery-01",
		CallerKind:      "api_key",
		CallerID:        srcKeyID,
		CallerName:      "src-app-key",
		Operation:       "generate",
		ChannelID:       "vivify",
		Model:           "vivify-gpt-image-2",
		Status:          "pending_verification",
		SavedImagesJSON: "[]",
		ErrorMessage:    "",
		RecoveryJSON:    `{"v":1,"mode":"external_poll","capability":"vivify_poll","task_ids":["ext-task-999"],"provider_base_url_hash":"hash-abc","account_subject_hash":"hash-def","complete":false}`,
		RecoveryNextAtS: nowS + 300,
		CreatedAtS:      nowS - 60,
		UpdatedAtS:      nowS,
	}
	if err := src.sqlStore.DB().Create(&srcTask).Error; err != nil {
		t.Fatalf("seed source image_tasks: %v", err)
	}
	// 源实例保留一条管理员历史审计作业（本地旁表，绝不随 12 张业务表迁入目标）。
	if _, err := src.opsStore.RecordSyncOperation(context.Background(), ops.SyncOperationInput{
		Module:      "settings",
		Action:      "settings_update",
		Status:      ops.OpStatusSucceeded,
		ActorType:   "admin",
		ActorID:     "admin",
		TargetType:  "settings",
		TargetID:    "src-history",
		TargetLabel: "源实例历史作业",
		Summary:     "源实例本地历史记录",
	}); err != nil {
		t.Fatalf("seed source admin op: %v", err)
	}

	// 导出两份归档并下载原始字节。
	createDataOnlyRec := src.doAdminJSON(http.MethodPost, "/api/backups", map[string]any{
		"include_images": false,
		"encrypt":        false,
	})
	assertStatusAndJSONContentType(t, createDataOnlyRec, http.StatusOK)
	dataOnlyID := assertNonEmptyStringField(t, assertObjectField(t, decodeJSONObject(t, createDataOnlyRec), "item"), "id")
	dataOnlyFile := assertNonEmptyStringField(t, assertObjectField(t, decodeJSONObject(t, createDataOnlyRec), "item"), "file_name")
	dataOnlyDL := src.doAdmin(http.MethodGet, "/api/backups/"+url.PathEscape(dataOnlyID)+"/download", "")
	if dataOnlyDL.Code != http.StatusOK {
		t.Fatalf("download data_only = %d", dataOnlyDL.Code)
	}
	dataOnlyBytes := append([]byte(nil), dataOnlyDL.Body.Bytes()...)

	createFullRec := src.doAdminJSON(http.MethodPost, "/api/backups", map[string]any{
		"include_images": true,
		"encrypt":        false,
	})
	assertStatusAndJSONContentType(t, createFullRec, http.StatusOK)
	fullID := assertNonEmptyStringField(t, assertObjectField(t, decodeJSONObject(t, createFullRec), "item"), "id")
	fullFile := assertNonEmptyStringField(t, assertObjectField(t, decodeJSONObject(t, createFullRec), "item"), "file_name")
	fullDL := src.doAdmin(http.MethodGet, "/api/backups/"+url.PathEscape(fullID)+"/download", "")
	if fullDL.Code != http.StatusOK {
		t.Fatalf("download full = %d", fullDL.Code)
	}
	fullBytes := append([]byte(nil), fullDL.Body.Bytes()...)

	// === 2. 空白目标实例导入（不含图缺图场景 + 保留目标身份密码 + J14 + recovery_json 禁用）===
	blank := newC07BackupFixture(t, blankInstanceID, blankAdminPass, map[string]any{
		"base_url": "https://blank-init.example.test",
	})
	blankUploadRec := blank.doUpload("file", dataOnlyFile, dataOnlyBytes)
	assertStatusAndJSONContentType(t, blankUploadRec, http.StatusOK)
	blankUploadedFile := assertNonEmptyStringField(t, assertObjectField(t, decodeJSONObject(t, blankUploadRec), "item"), "file_name")

	blankInspectRec := blank.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{"file_name": blankUploadedFile})
	assertStatusAndJSONContentType(t, blankInspectRec, http.StatusOK)
	blankInspectBody := decodeJSONObject(t, blankInspectRec)
	assertBoolField(t, blankInspectBody, "target_is_blank", true)
	assertStringField(t, blankInspectBody, "target_instance_id", blankInstanceID)

	// 空白目标无需 confirm_overwrite=true 即可恢复成功。
	blankRestoreRec := blank.doAdminJSON(http.MethodPost, "/api/backups/restore", map[string]any{
		"file_name":         blankUploadedFile,
		"confirm_overwrite": false,
	})
	assertStatusAndJSONContentType(t, blankRestoreRec, http.StatusOK)
	assertHeaderEquals(t, blankRestoreRec, "Cache-Control", "no-store")
	blankRestoreBody := decodeJSONObject(t, blankRestoreRec)
	assertBoolField(t, blankRestoreBody, "ok", true)
	assertBoolField(t, blankRestoreBody, "was_blank_target", true)
	assertStringField(t, blankRestoreBody, "target_instance_id", blankInstanceID)
	assertNumberField(t, blankRestoreBody, "local_images_missing", 1)
	assertNumberField(t, blankRestoreBody, "local_images_available", 0)
	blankRestoreOpID := assertNonEmptyStringField(t, blankRestoreBody, "operation_id")

	// 验证目标 instance_id 与管理员密码完整保留（源密码绝不可登录目标）。
	if blank.sqlStore.InstanceID() != blankInstanceID {
		t.Fatalf("blank target sqlStore.InstanceID = %q, want %q", blank.sqlStore.InstanceID(), blankInstanceID)
	}
	if readRaw(t, blank.cfgPath)[config.InstanceIDKey] != blankInstanceID {
		t.Fatalf("blank target config instance_id corrupted: %#v", readRaw(t, blank.cfgPath)[config.InstanceIDKey])
	}
	if !blank.cfgStore.VerifyAdminPassword(blankAdminPass) || blank.cfgStore.VerifyAdminPassword(srcAdminPass) {
		t.Fatal("blank target admin password was not preserved after restore")
	}
	if rec, _, _ := blank.loginDirect(srcAdminPass); rec.Code != http.StatusUnauthorized {
		t.Fatalf("source admin password unexpectedly logged into blank target: %d", rec.Code)
	}
	blank.mustLogin(blankAdminPass)

	// 验证业务数据已导入且图库缺图状态正确。
	var blankAcc storage.AccountRow
	if err := blank.sqlStore.DB().Where("account_id = ?", "acc-src-01").First(&blankAcc).Error; err != nil {
		t.Fatalf("expected acc-src-01 imported into blank target: %v", err)
	}
	var blankImg storage.GalleryItemRow
	if err := blank.sqlStore.DB().Where("rel = ?", srcImageRel).First(&blankImg).Error; err != nil {
		t.Fatalf("expected gallery item imported into blank target: %v", err)
	}
	if blankImg.LocalAvailable {
		t.Fatal("expected imported data_only gallery item to have local_available=false when image file is missing")
	}

	// 验证导入的 image_tasks.recovery_json 已规范化禁用外部回查且 recovery_next_at_s 清零。
	var blankTask storage.ImageTaskRow
	if err := blank.sqlStore.DB().Where("task_id = ?", "task-src-recovery-01").First(&blankTask).Error; err != nil {
		t.Fatalf("expected image_task imported into blank target: %v", err)
	}
	if blankTask.RecoveryNextAtS != 0 {
		t.Fatalf("imported RecoveryNextAtS = %d, want 0", blankTask.RecoveryNextAtS)
	}
	recJSON := string(blankTask.RecoveryJSON)
	if !strings.Contains(recJSON, `"external_disabled":true`) ||
		!strings.Contains(recJSON, `"imported_backup_disabled"`) ||
		strings.Contains(recJSON, "ext-task-999") ||
		strings.Contains(recJSON, "provider_base_url_hash") ||
		strings.Contains(recJSON, "external_poll") {
		t.Fatalf("imported recovery_json was not sanitized/disabled: %s", recJSON)
	}

	// 验证 J14：恢复返回的 operation_id 可直接通过 GET /api/admin-operations/{id} 查得。
	blankOpRec := blank.doAdmin(http.MethodGet, "/api/admin-operations/"+url.PathEscape(blankRestoreOpID), "")
	assertStatusAndJSONContentType(t, blankOpRec, http.StatusOK)
	blankOpObj := assertObjectField(t, decodeJSONObject(t, blankOpRec), "operation")
	assertStringField(t, blankOpObj, "operation_id", blankRestoreOpID)
	assertStringField(t, blankOpObj, "action", "backup_restore")
	assertStringField(t, blankOpObj, "status", ops.OpStatusSucceeded)

	// === 3. 非空目标实例原地覆盖恢复 + 防错绑定 + 安全快照 + 旧代次作业隔离 + J14 ===
	ow := newC07BackupFixture(t, overwriteInstanceID, overwriteAdminPass, map[string]any{
		"base_url": "https://tgt-before-overwrite.example.test",
	})
	owImpRec := ow.doAdmin(http.MethodPost, "/api/accounts", fmt.Sprintf(
		`{"accounts":[{"account_id":"acc-tgt-existing","access_token":%q,"email":"tgt@example.test","source_type":"web","status":"正常","quota":10}],"refresh":false}`,
		tgtAccToken,
	))
	assertStatusAndJSONContentType(t, owImpRec, http.StatusOK)

	// 在目标实例第 1 代写入一条已完成历史操作与一条运行中（running）旧作业，验证覆盖后被中断且绝不复活。
	oldSyncOp, err := ow.opsStore.RecordSyncOperation(context.Background(), ops.SyncOperationInput{
		Module:      "settings",
		Action:      "settings_update",
		Status:      ops.OpStatusSucceeded,
		ActorType:   "admin",
		ActorID:     "admin",
		TargetType:  "settings",
		TargetID:    "old-gen-sync",
		TargetLabel: "覆盖前配置修改",
		Summary:     "旧代次已完成同步操作",
	})
	if err != nil {
		t.Fatalf("seed oldSyncOp: %v", err)
	}
	oldRunningOp, err := ow.opsStore.BeginSyncOperation(context.Background(), ops.SyncOperationInput{
		Module:      "accounts",
		Action:      "account_probe",
		ActorType:   "admin",
		ActorID:     "admin",
		TargetType:  "account",
		TargetID:    "acc-tgt-existing",
		TargetLabel: "覆盖前在途探活",
		Summary:     "旧代次运行中同步作业",
	})
	if err != nil {
		t.Fatalf("seed oldRunningOp: %v", err)
	}
	oldBatchOp, _, err := ow.opsStore.CreateBatchOperation(context.Background(), ops.BatchCreateInput{
		Module:    "accounts",
		Action:    "enable",
		ActorType: "admin",
		ActorID:   "admin",
		ScopeKind: ops.ScopeKindIDs,
		Scope:     map[string]any{"kind": "ids", "ids": []string{"acc-tgt-existing"}},
		Items: []ops.BatchItemInput{{
			TargetType:  "account",
			TargetID:    "acc-tgt-existing",
			TargetLabel: "tgt@example.test",
		}},
		Summary: "旧代次排队批次作业",
	})
	if err != nil {
		t.Fatalf("seed oldBatchOp: %v", err)
	}

	genBefore, err := ow.sqlStore.CurrentConsoleGeneration(context.Background())
	if err != nil {
		t.Fatalf("ow CurrentConsoleGeneration before: %v", err)
	}

	owUploadRec := ow.doUpload("file", fullFile, fullBytes)
	assertStatusAndJSONContentType(t, owUploadRec, http.StatusOK)
	owUploadedFile := assertNonEmptyStringField(t, assertObjectField(t, decodeJSONObject(t, owUploadRec), "item"), "file_name")

	owInspectRec := ow.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{"file_name": owUploadedFile})
	assertStatusAndJSONContentType(t, owInspectRec, http.StatusOK)
	owInspectBody := decodeJSONObject(t, owInspectRec)
	assertBoolField(t, owInspectBody, "target_is_blank", false)
	assertStringField(t, owInspectBody, "target_instance_id", overwriteInstanceID)
	owArchiveSHA := assertNonEmptyStringField(t, owInspectBody, "archive_sha256")

	// 防错绑定三项负例：均必须返回 409 confirmation_mismatch 且原数据零变更。
	mismatchCases := []struct {
		name    string
		payload map[string]any
	}{
		{
			name: "confirm_overwrite_false",
			payload: map[string]any{
				"file_name":               owUploadedFile,
				"confirm_overwrite":       false,
				"expected_archive_sha256": owArchiveSHA,
				"expected_instance_id":    overwriteInstanceID,
			},
		},
		{
			name: "tampered_archive_sha256",
			payload: map[string]any{
				"file_name":               owUploadedFile,
				"confirm_overwrite":       true,
				"expected_archive_sha256": strings.Repeat("0", 64),
				"expected_instance_id":    overwriteInstanceID,
			},
		},
		{
			name: "tampered_instance_id",
			payload: map[string]any{
				"file_name":               owUploadedFile,
				"confirm_overwrite":       true,
				"expected_archive_sha256": owArchiveSHA,
				"expected_instance_id":    "inst_wrong_target_999",
			},
		},
	}
	for _, tc := range mismatchCases {
		rec := ow.doAdminJSON(http.MethodPost, "/api/backups/restore", tc.payload)
		assertDetailError(t, rec, http.StatusConflict, "confirmation_mismatch")
		assertHeaderEquals(t, rec, "Cache-Control", "no-store")
	}

	// 验证三项 409 拒绝后原数据、配置与代次零变更。
	var tgtExistCnt, srcExistCnt int64
	ow.sqlStore.DB().Model(&storage.AccountRow{}).Where("account_id = ?", "acc-tgt-existing").Count(&tgtExistCnt)
	ow.sqlStore.DB().Model(&storage.AccountRow{}).Where("account_id = ?", "acc-src-01").Count(&srcExistCnt)
	if tgtExistCnt != 1 || srcExistCnt != 0 {
		t.Fatalf("409 confirmation_mismatch mutated accounts: tgt=%d src=%d", tgtExistCnt, srcExistCnt)
	}
	if readRaw(t, ow.cfgPath)["base_url"] != "https://tgt-before-overwrite.example.test" {
		t.Fatalf("409 confirmation_mismatch mutated config base_url: %#v", readRaw(t, ow.cfgPath)["base_url"])
	}
	if curGen, _ := ow.sqlStore.CurrentConsoleGeneration(context.Background()); curGen != genBefore {
		t.Fatalf("409 confirmation_mismatch advanced console_generation: %d -> %d", genBefore, curGen)
	}

	// 提交精确匹配的覆盖确认 → 200 恢复成功。
	owRestoreRec := ow.doAdminJSON(http.MethodPost, "/api/backups/restore", map[string]any{
		"file_name":               owUploadedFile,
		"confirm_overwrite":       true,
		"expected_archive_sha256": owArchiveSHA,
		"expected_instance_id":    overwriteInstanceID,
	})
	assertStatusAndJSONContentType(t, owRestoreRec, http.StatusOK)
	assertHeaderEquals(t, owRestoreRec, "Cache-Control", "no-store")
	owRestoreBody := decodeJSONObject(t, owRestoreRec)
	assertBoolField(t, owRestoreBody, "ok", true)
	assertBoolField(t, owRestoreBody, "was_blank_target", false)
	assertBoolField(t, owRestoreBody, "include_images", true)
	assertNumberField(t, owRestoreBody, "local_images_available", 1)
	assertNumberField(t, owRestoreBody, "local_images_missing", 0)
	assertStringField(t, owRestoreBody, "target_instance_id", overwriteInstanceID)
	assertNonEmptyStringField(t, owRestoreBody, "safety_snapshot_id")
	safetyFile := assertNonEmptyStringField(t, owRestoreBody, "safety_snapshot_file")
	owRestoreOpID := assertNonEmptyStringField(t, owRestoreBody, "operation_id")

	// 验证自动生成的安全快照文件真实落盘于 backupDir 且非空。
	safetyInfo, err := os.Stat(filepath.Join(ow.backupDir, safetyFile))
	if err != nil || !safetyInfo.Mode().IsRegular() || safetyInfo.Size() <= 0 {
		t.Fatalf("expected regular non-empty safety_snapshot_file %q in backupDir, err=%v info=%v", safetyFile, err, safetyInfo)
	}

	// 验证目标实例身份与管理员密码不变，而业务数据与原图完整切换至源归档内容。
	if ow.sqlStore.InstanceID() != overwriteInstanceID || readRaw(t, ow.cfgPath)[config.InstanceIDKey] != overwriteInstanceID {
		t.Fatal("overwrite restore must preserve target instance_id")
	}
	if !ow.cfgStore.VerifyAdminPassword(overwriteAdminPass) || ow.cfgStore.VerifyAdminPassword(srcAdminPass) {
		t.Fatal("overwrite restore must preserve target admin password")
	}
	ow.mustLogin(overwriteAdminPass)

	ow.sqlStore.DB().Model(&storage.AccountRow{}).Where("account_id = ?", "acc-tgt-existing").Count(&tgtExistCnt)
	ow.sqlStore.DB().Model(&storage.AccountRow{}).Where("account_id = ?", "acc-src-01").Count(&srcExistCnt)
	if tgtExistCnt != 0 || srcExistCnt != 1 {
		t.Fatalf("overwrite restore did not swap accounts: tgt=%d src=%d", tgtExistCnt, srcExistCnt)
	}
	if readRaw(t, ow.cfgPath)["base_url"] != "https://src-origin.example.test" {
		t.Fatalf("overwrite restore did not apply source business settings: base_url=%#v", readRaw(t, ow.cfgPath)["base_url"])
	}
	restoredPNGBytes, err := os.ReadFile(filepath.Join(ow.imagesDir, filepath.FromSlash(srcImageRel)))
	if err != nil || !bytes.Equal(restoredPNGBytes, srcPNG) {
		t.Fatalf("restored image file mismatch: err=%v len=%d wantLen=%d", err, len(restoredPNGBytes), len(srcPNG))
	}

	// 验证 console_generation 严格递增，J14 新代次 operation_id 可直接查得，且旧代次作业隔离不复活！
	genAfter, err := ow.sqlStore.CurrentConsoleGeneration(context.Background())
	if err != nil {
		t.Fatalf("ow CurrentConsoleGeneration after: %v", err)
	}
	if genAfter <= genBefore {
		t.Fatalf("expected console_generation to increment after restore: before=%d after=%d", genBefore, genAfter)
	}

	j14Rec := ow.doAdmin(http.MethodGet, "/api/admin-operations/"+url.PathEscape(owRestoreOpID), "")
	assertStatusAndJSONContentType(t, j14Rec, http.StatusOK)
	j14Body := decodeJSONObject(t, j14Rec)
	j14Op := assertObjectField(t, j14Body, "operation")
	assertStringField(t, j14Op, "operation_id", owRestoreOpID)
	assertStringField(t, j14Op, "action", "backup_restore")
	assertStringField(t, j14Op, "status", ops.OpStatusSucceeded)
	assertNumberField(t, j14Op, "instance_generation", float64(genAfter))

	// 默认代次列表绝不可混入旧代次作业，且 global_active == 0。
	curListRec := ow.doAdmin(http.MethodGet, "/api/admin-operations?page_size=100", "")
	assertStatusAndJSONContentType(t, curListRec, http.StatusOK)
	var curList ops.ListOperationsResult
	if err := json.Unmarshal(curListRec.Body.Bytes(), &curList); err != nil {
		t.Fatalf("decode current generation operations: %v", err)
	}
	if curList.GlobalActive != 0 {
		t.Fatalf("expected global_active=0 after restore, got %d", curList.GlobalActive)
	}
	foundLinkedInCurrent := false
	for _, item := range curList.Items {
		if item.OperationID == oldSyncOp.OperationID ||
			item.OperationID == oldRunningOp.OperationID ||
			item.OperationID == oldBatchOp.OperationID {
			t.Fatalf("old generation operation %q leaked into current generation %d list", item.OperationID, genAfter)
		}
		if item.OperationID == owRestoreOpID {
			foundLinkedInCurrent = true
		}
	}
	if !foundLinkedInCurrent {
		t.Fatalf("linked restore operation %q not visible in current generation %d list", owRestoreOpID, genAfter)
	}

	// 旧代次运行中同步操作必须转为 uncertain（paused_for_maintenance），旧代次批次作业必须转为 interrupted，均绝不复活。
	oldRunningAfter, _, err := ow.opsStore.GetOperation(context.Background(), oldRunningOp.OperationID)
	if err != nil {
		t.Fatalf("GetOperation(oldRunningOp): %v", err)
	}
	if oldRunningAfter.Status != ops.OpStatusUncertain || oldRunningAfter.ReasonCode != "paused_for_maintenance" {
		t.Fatalf("old running sync op status=%q reason=%q, want uncertain/paused_for_maintenance",
			oldRunningAfter.Status, oldRunningAfter.ReasonCode)
	}
	oldBatchAfter, _, err := ow.opsStore.GetOperation(context.Background(), oldBatchOp.OperationID)
	if err != nil {
		t.Fatalf("GetOperation(oldBatchOp): %v", err)
	}
	if oldBatchAfter.Status != ops.OpStatusInterrupted || oldBatchAfter.ReasonCode != "paused_for_maintenance" || oldBatchAfter.Counts.Unknown != 1 {
		t.Fatalf("old batch op status=%q reason=%q counts=%+v, want interrupted/paused_for_maintenance/unknown=1",
			oldBatchAfter.Status, oldBatchAfter.ReasonCode, oldBatchAfter.Counts)
	}
}

// TestC07Backup_A25_FaultMatrixAndMaintenanceLockPolicy 覆盖 A25 全部 5 类真实恢复故障与维护锁路由矩阵：
//  1. backup.ErrRestoreInProgress    → 409 restore_in_progress
//  2. backup.ErrDrainTimeout         → 503 drain_timeout（原数据零变更、维护态解除）
//  3. backup.ErrSafetySnapshotFailed → 500 safety_snapshot_failed（原数据零变更、维护态解除）
//  4. 普通恢复失败 + 自动回滚成功     → 500 backup_restore_failed（原数据回滚一致、维护态已解除）
//  5. backup.ErrRollbackFailed       → 500 rollback_failed（锁定维护态、GET /api/storage/info 报告维护与锁定原因、
//     完整核验维护态允许与禁止的接口矩阵，并验证允许通过 POST /api/backups/restore 重新恢复解困）。
func TestC07Backup_A25_FaultMatrixAndMaintenanceLockPolicy(t *testing.T) {
	const (
		srcInstanceID = "inst_c07_fault_src"
		srcAdminPass  = "C07-Fault-Src-Pass!111"
		tgtInstanceID = "inst_c07_fault_tgt"
		tgtAdminPass  = "C07-Fault-Tgt-Pass!222"
	)

	// 准备源归档（含 acc-fault-src 与 base_url=https://fault-src.example.test）。
	src := newC07BackupFixture(t, srcInstanceID, srcAdminPass, map[string]any{
		"base_url": "https://fault-src.example.test",
	})
	srcImp := src.doAdmin(http.MethodPost, "/api/accounts",
		`{"accounts":[{"account_id":"acc-fault-src","access_token":"tok_fault_src_111","email":"fsrc@example.test","source_type":"web","status":"正常","quota":20}],"refresh":false}`)
	assertStatusAndJSONContentType(t, srcImp, http.StatusOK)

	srcCreate := src.doAdminJSON(http.MethodPost, "/api/backups", map[string]any{
		"include_images": false,
		"encrypt":        false,
	})
	assertStatusAndJSONContentType(t, srcCreate, http.StatusOK)
	srcItem := assertObjectField(t, decodeJSONObject(t, srcCreate), "item")
	srcBakID := assertNonEmptyStringField(t, srcItem, "id")
	srcBakFile := assertNonEmptyStringField(t, srcItem, "file_name")
	srcDL := src.doAdmin(http.MethodGet, "/api/backups/"+url.PathEscape(srcBakID)+"/download", "")
	if srcDL.Code != http.StatusOK {
		t.Fatalf("download fault archive = %d", srcDL.Code)
	}
	archiveBytes := append([]byte(nil), srcDL.Body.Bytes()...)

	// 准备非空目标实例（含 acc-fault-tgt 与 base_url=https://fault-tgt-orig.example.test）。
	tgt := newC07BackupFixture(t, tgtInstanceID, tgtAdminPass, map[string]any{
		"base_url": "https://fault-tgt-orig.example.test",
	})
	tgtImp := tgt.doAdmin(http.MethodPost, "/api/accounts",
		`{"accounts":[{"account_id":"acc-fault-tgt","access_token":"tok_fault_tgt_222","email":"ftgt@example.test","source_type":"web","status":"正常","quota":15}],"refresh":false}`)
	assertStatusAndJSONContentType(t, tgtImp, http.StatusOK)

	upRec := tgt.doUpload("file", srcBakFile, archiveBytes)
	assertStatusAndJSONContentType(t, upRec, http.StatusOK)
	uploadedFile := assertNonEmptyStringField(t, assertObjectField(t, decodeJSONObject(t, upRec), "item"), "file_name")

	inspRec := tgt.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{"file_name": uploadedFile})
	assertStatusAndJSONContentType(t, inspRec, http.StatusOK)
	archiveSHA := assertNonEmptyStringField(t, decodeJSONObject(t, inspRec), "archive_sha256")

	validRestorePayload := map[string]any{
		"file_name":               uploadedFile,
		"confirm_overwrite":       true,
		"expected_archive_sha256": archiveSHA,
		"expected_instance_id":    tgtInstanceID,
	}

	assertTargetOriginalIntact := func(step string) {
		t.Helper()
		var origCnt, srcCnt int64
		tgt.sqlStore.DB().Model(&storage.AccountRow{}).Where("account_id = ?", "acc-fault-tgt").Count(&origCnt)
		tgt.sqlStore.DB().Model(&storage.AccountRow{}).Where("account_id = ?", "acc-fault-src").Count(&srcCnt)
		if origCnt != 1 || srcCnt != 0 {
			t.Fatalf("[%s] original target accounts altered: orig=%d src=%d", step, origCnt, srcCnt)
		}
		if gotURL := readRaw(t, tgt.cfgPath)["base_url"]; gotURL != "https://fault-tgt-orig.example.test" {
			t.Fatalf("[%s] original target base_url altered: %#v", step, gotURL)
		}
		if tgt.sqlStore.IsMaintenance() {
			t.Fatalf("[%s] expected maintenance mode cleared, still active (reason=%q)", step, tgt.sqlStore.MaintenanceReason())
		}
	}

	// --- 故障 1：backup.ErrRestoreInProgress → 409 restore_in_progress ---
	drainEntered := make(chan struct{})
	releaseDrain := make(chan struct{})
	var enterOnce sync.Once
	tgt.backupCtrl.mu.Lock()
	tgt.backupCtrl.drainInFlightHook = func(_ context.Context) error {
		enterOnce.Do(func() { close(drainEntered) })
		<-releaseDrain
		return errors.New("aborted after concurrent conflict test")
	}
	tgt.backupCtrl.mu.Unlock()

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firstDone <- tgt.doAdminJSON(http.MethodPost, "/api/backups/restore", validRestorePayload)
	}()

	select {
	case <-drainEntered:
	case <-time.After(5 * time.Second):
		close(releaseDrain)
		t.Fatal("timed out waiting for first restore to enter drain hook")
	}

	// 并发发送第二次恢复请求，必须命中真实 backup.ErrRestoreInProgress 返回 409 restore_in_progress。
	concurrentRec := tgt.doAdminJSON(http.MethodPost, "/api/backups/restore", validRestorePayload)
	assertDetailError(t, concurrentRec, http.StatusConflict, "restore_in_progress")
	assertHeaderEquals(t, concurrentRec, "Cache-Control", "no-store")

	close(releaseDrain)
	firstRec := <-firstDone
	assertDetailError(t, firstRec, http.StatusServiceUnavailable, "drain_timeout")
	tgt.backupCtrl.mu.Lock()
	tgt.backupCtrl.drainInFlightHook = nil
	tgt.backupCtrl.mu.Unlock()
	assertTargetOriginalIntact("after_restore_in_progress")

	// --- 故障 2：backup.ErrDrainTimeout → 503 drain_timeout（原数据未改）---
	tgt.backupCtrl.mu.Lock()
	tgt.backupCtrl.drainTimeout = 30 * time.Millisecond
	tgt.backupCtrl.drainInFlightHook = func(dctx context.Context) error {
		<-dctx.Done()
		return dctx.Err()
	}
	tgt.backupCtrl.mu.Unlock()

	drainTimeoutRec := tgt.doAdminJSON(http.MethodPost, "/api/backups/restore", validRestorePayload)
	assertDetailError(t, drainTimeoutRec, http.StatusServiceUnavailable, "drain_timeout")
	assertHeaderEquals(t, drainTimeoutRec, "Cache-Control", "no-store")

	tgt.backupCtrl.mu.Lock()
	tgt.backupCtrl.drainTimeout = 0
	tgt.backupCtrl.drainInFlightHook = nil
	tgt.backupCtrl.mu.Unlock()
	assertTargetOriginalIntact("after_drain_timeout")

	// --- 故障 3：backup.ErrSafetySnapshotFailed → 500 safety_snapshot_failed（原数据未改）---
	// 将恢复期的安全快照输出目录指向一个普通文件路径，确定性触发真实 CreateLogicBackup 安全快照失败。
	notADirPath := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(notADirPath, []byte("blocker"), 0o600); err != nil {
		t.Fatalf("create blocker file: %v", err)
	}
	tgt.backupCtrl.mu.Lock()
	tgt.backupCtrl.overrideRestoreBackupDir = notADirPath
	tgt.backupCtrl.mu.Unlock()

	snapFailRec := tgt.doAdminJSON(http.MethodPost, "/api/backups/restore", validRestorePayload)
	assertDetailError(t, snapFailRec, http.StatusInternalServerError, "safety_snapshot_failed")
	assertHeaderEquals(t, snapFailRec, "Cache-Control", "no-store")

	tgt.backupCtrl.mu.Lock()
	tgt.backupCtrl.overrideRestoreBackupDir = ""
	tgt.backupCtrl.mu.Unlock()
	assertTargetOriginalIntact("after_safety_snapshot_failed")

	// --- 故障 4：普通恢复失败并自动回滚 → 500 backup_restore_failed（维护态已解除、原数据完整回滚）---
	tgt.backupCtrl.mu.Lock()
	tgt.backupCtrl.failAfterSQLSwitch = func() error {
		return errors.New("injected post-sql-switch failure for automatic rollback")
	}
	tgt.backupCtrl.mu.Unlock()

	autoRBRec := tgt.doAdminJSON(http.MethodPost, "/api/backups/restore", validRestorePayload)
	assertDetailError(t, autoRBRec, http.StatusInternalServerError, "backup_restore_failed")
	assertHeaderEquals(t, autoRBRec, "Cache-Control", "no-store")

	tgt.backupCtrl.mu.Lock()
	tgt.backupCtrl.failAfterSQLSwitch = nil
	tgt.backupCtrl.mu.Unlock()
	assertTargetOriginalIntact("after_automatic_rollback")

	// 验证自动回滚后 GET /api/storage/info 恢复健康且非维护态。
	infoHealthyRec := tgt.doAdmin(http.MethodGet, "/api/storage/info", "")
	assertStatusAndJSONContentType(t, infoHealthyRec, http.StatusOK)
	infoHealthyHealth := assertObjectField(t, decodeJSONObject(t, infoHealthyRec), "health")
	assertBoolField(t, infoHealthyHealth, "ok", true)
	assertBoolField(t, infoHealthyHealth, "maintenance", false)

	// --- 故障 5：backup.ErrRollbackFailed → 500 rollback_failed（锁定维护态 + 允许/禁止矩阵全核验）---
	tgt.backupCtrl.mu.Lock()
	tgt.backupCtrl.failAfterSQLSwitch = func() error {
		return errors.New("injected post-sql-switch failure before rollback")
	}
	tgt.backupCtrl.failDuringRollback = func() error {
		return errors.New("injected rollback failure")
	}
	tgt.backupCtrl.mu.Unlock()

	rbFailRec := tgt.doAdminJSON(http.MethodPost, "/api/backups/restore", validRestorePayload)
	assertDetailError(t, rbFailRec, http.StatusInternalServerError, "rollback_failed")
	assertHeaderEquals(t, rbFailRec, "Cache-Control", "no-store")

	// 清除故障注入，仅保持真实的 rollback_failed 维护锁定态以验证全部路由策略。
	tgt.backupCtrl.mu.Lock()
	tgt.backupCtrl.failAfterSQLSwitch = nil
	tgt.backupCtrl.failDuringRollback = nil
	tgt.backupCtrl.mu.Unlock()

	if !tgt.sqlStore.IsMaintenance() || tgt.sqlStore.MaintenanceReason() != "restore_rollback_failed" {
		t.Fatalf("expected locked maintenance mode restore_rollback_failed, got active=%v reason=%q",
			tgt.sqlStore.IsMaintenance(), tgt.sqlStore.MaintenanceReason())
	}
	// 验证双侧持久化状态（DB jm_restore_state 与本地标记文件 .jovemage-restore-state.json）均为 rollback_failed。
	rsRow, err := tgt.sqlStore.ReadRestoreState(context.Background())
	if err != nil || rsRow.State != storage.RestoreStateRollbackFailed {
		t.Fatalf("expected DB restore_state=rollback_failed, got state=%q err=%v", rsRow.State, err)
	}
	markerBytes, err := os.ReadFile(filepath.Join(tgt.dataDir, backup.RestoreStateFileName))
	if err != nil || !strings.Contains(string(markerBytes), storage.RestoreStateRollbackFailed) {
		t.Fatalf("expected local restore state marker rollback_failed, err=%v body=%s", err, string(markerBytes))
	}

	// 5a. GET / HEAD /api/storage/info 在维护锁定态下必须放行并明确报告维护态与锁定原因。
	infoLockedRec := tgt.doAdmin(http.MethodGet, "/api/storage/info", "")
	assertStatusAndJSONContentType(t, infoLockedRec, http.StatusOK)
	assertHeaderEquals(t, infoLockedRec, "Cache-Control", "no-store")
	lockedHealth := assertObjectField(t, decodeJSONObject(t, infoLockedRec), "health")
	assertBoolField(t, lockedHealth, "ok", false)
	assertStringField(t, lockedHealth, "status", "maintenance")
	assertBoolField(t, lockedHealth, "maintenance", true)
	assertStringField(t, lockedHealth, "reason", "restore_rollback_failed")
	assertStringField(t, lockedHealth, "maintenance_reason", "restore_rollback_failed")

	infoLockedHead := tgt.doAdmin(http.MethodHead, "/api/storage/info", "")
	assertHeadEmpty(t, infoLockedHead, http.StatusOK)
	assertHeaderEquals(t, infoLockedHead, "Cache-Control", "no-store")

	// 5b. 维护态下允许的端点矩阵：
	//     GET/HEAD /api/backups, GET/HEAD /api/backups/:id/download,
	//     POST /api/backups/upload, POST /api/backups/inspect, POST /api/backups/restore, GET /api/storage/info
	maintListGet := tgt.doAdmin(http.MethodGet, "/api/backups", "")
	assertStatusAndJSONContentType(t, maintListGet, http.StatusOK)
	maintListHead := tgt.doAdmin(http.MethodHead, "/api/backups", "")
	assertHeadEmpty(t, maintListHead, http.StatusOK)

	maintDLGet := tgt.doAdmin(http.MethodGet, "/api/backups/"+url.PathEscape(uploadedFile)+"/download", "")
	if maintDLGet.Code != http.StatusOK || maintDLGet.Body.Len() == 0 {
		t.Fatalf("GET /api/backups/:id/download during maintenance = %d len=%d, want 200 non-empty",
			maintDLGet.Code, maintDLGet.Body.Len())
	}
	maintDLHead := tgt.doAdmin(http.MethodHead, "/api/backups/"+url.PathEscape(uploadedFile)+"/download", "")
	assertHeadEmpty(t, maintDLHead, http.StatusOK)

	maintUpload := tgt.doUpload("file", srcBakFile, archiveBytes)
	assertStatusAndJSONContentType(t, maintUpload, http.StatusOK)
	maintUploadedFile := assertNonEmptyStringField(t, assertObjectField(t, decodeJSONObject(t, maintUpload), "item"), "file_name")

	maintInspect := tgt.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{"file_name": maintUploadedFile})
	assertStatusAndJSONContentType(t, maintInspect, http.StatusOK)
	maintInspectSHA := assertNonEmptyStringField(t, decodeJSONObject(t, maintInspect), "archive_sha256")

	// 5c. 维护态下补充放行/禁止边界校验：/auth/status 放行、/health 与常规管理/业务 /v1 接口返回 503 maintenance_mode。
	authStatusMaint := tgt.doAdmin(http.MethodGet, "/auth/status", "")
	assertStatusAndJSONContentType(t, authStatusMaint, http.StatusOK)

	healthMaint := httptest.NewRecorder()
	tgt.handler.ServeHTTP(healthMaint, httptest.NewRequest(http.MethodGet, "/health", nil))
	if healthMaint.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /health during maintenance = %d, want 503", healthMaint.Code)
	}

	v1MaintReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	v1MaintRec := httptest.NewRecorder()
	tgt.handler.ServeHTTP(v1MaintRec, v1MaintReq)
	if v1MaintRec.Code != http.StatusServiceUnavailable || !strings.Contains(v1MaintRec.Body.String(), "maintenance_mode") {
		t.Fatalf("GET /v1/models during maintenance = %d body=%s, want 503 maintenance_mode", v1MaintRec.Code, v1MaintRec.Body.String())
	}

	forbiddenInMaint := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"create_backup", http.MethodPost, "/api/backups", `{"include_images":false,"encrypt":false}`},
		{"update_settings", http.MethodPost, "/api/settings", `{"patch":{"base_url":"https://blocked.example"}}`},
		{"get_settings", http.MethodGet, "/api/settings", ``},
		{"get_accounts", http.MethodGet, "/api/accounts", ``},
		{"create_key", http.MethodPost, "/api/keys", `{"name":"blocked-key"}`},
		{"import_accounts", http.MethodPost, "/api/accounts", `{"accounts":[{"account_id":"blocked-1","access_token":"tok_blocked","source_type":"web"}],"refresh":false}`},
	}
	for _, tc := range forbiddenInMaint {
		rec := tgt.doAdmin(tc.method, tc.path, tc.body)
		assertDetailError(t, rec, http.StatusServiceUnavailable, "maintenance_mode")
		assertHeaderEquals(t, rec, "Cache-Control", "no-store")
	}

	// 5d. 验证维护态下 POST /api/backups/restore 放行：
	//     先以错误确认触发 409 confirmation_mismatch（非 503 maintenance_mode），再以合法确认恢复脱困并解除维护锁！
	maintRestoreBadConfirm := tgt.doAdminJSON(http.MethodPost, "/api/backups/restore", map[string]any{
		"file_name":               maintUploadedFile,
		"confirm_overwrite":       false,
		"expected_archive_sha256": maintInspectSHA,
		"expected_instance_id":    tgtInstanceID,
	})
	assertDetailError(t, maintRestoreBadConfirm, http.StatusConflict, "confirmation_mismatch")

	maintRestoreRecover := tgt.doAdminJSON(http.MethodPost, "/api/backups/restore", map[string]any{
		"file_name":               maintUploadedFile,
		"confirm_overwrite":       true,
		"expected_archive_sha256": maintInspectSHA,
		"expected_instance_id":    tgtInstanceID,
	})
	assertStatusAndJSONContentType(t, maintRestoreRecover, http.StatusOK)
	assertBoolField(t, decodeJSONObject(t, maintRestoreRecover), "ok", true)

	// 脱困后维护锁已解除，GET /api/storage/info 恢复健康，且审计与日志零密泄露。
	if tgt.sqlStore.IsMaintenance() {
		t.Fatalf("expected maintenance lock cleared after recovery restore, still locked (%q)", tgt.sqlStore.MaintenanceReason())
	}
	infoRecovered := tgt.doAdmin(http.MethodGet, "/api/storage/info", "")
	assertStatusAndJSONContentType(t, infoRecovered, http.StatusOK)
	recHealth := assertObjectField(t, decodeJSONObject(t, infoRecovered), "health")
	assertBoolField(t, recHealth, "ok", true)
	assertBoolField(t, recHealth, "maintenance", false)
	tgt.assertNoSecretsInAuditAndLogs(tgt.adminPass, "tok_blocked")
}

// failingBackupDownloadWriter 模拟客户端下载大归档中途网络断开（写入前 N 字节后报错）。
type failingBackupDownloadWriter struct {
	header      http.Header
	statusCode  int
	limitBytes  int
	written     int
}

func (w *failingBackupDownloadWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *failingBackupDownloadWriter) WriteHeader(code int) {
	w.statusCode = code
}

func (w *failingBackupDownloadWriter) Write(p []byte) (int, error) {
	if w.statusCode == 0 {
		w.statusCode = http.StatusOK
	}
	if w.written >= w.limitBytes {
		return 0, errors.New("simulated client disconnect mid-stream")
	}
	remain := w.limitBytes - w.written
	if len(p) > remain {
		w.written += remain
		return remain, errors.New("simulated client disconnect mid-stream")
	}
	w.written += len(p)
	return len(p), nil
}

// TestC07Backup_A24_A25_ReviewAdditions 补齐独立审查指出的高价值集成回归：
//   - 下载中途中断在审计表中准确落盘 status=partial、reason_code=transfer_interrupted、server_transfer_complete=false；
//   - 损坏/截断的 .zip.age 归档在 POST /api/backups/inspect 下明确失败；
//   - 多文件共享同一 manifest.backup_id 时，仅传 id 显式拒绝静默消歧（400 archive_security_violation），传 file_name 精确命中；
//   - 恢复覆盖后目标实例原有 API Key 失效（不复活旧凭据），且审计与日志零密泄露；
//   - 兼容历史 schema_version=3 的旧版 jovemage-v3 归档经 HTTP upload -> inspect -> restore 成功导入。
func TestC07Backup_A24_A25_ReviewAdditions(t *testing.T) {
	src := newC07BackupFixture(t, "inst-src-rev-01", "SrcRevPass#2026", nil)
	srcKeyRec := src.doAdminJSON(http.MethodPost, "/api/keys", map[string]any{"name": "src-key-rev"})
	assertStatusAndJSONContentType(t, srcKeyRec, http.StatusOK)
	srcAPIKey := assertNonEmptyStringField(t, decodeJSONObject(t, srcKeyRec), "key")

	// 创建明文与加密归档用于下载中断、损坏 .zip.age 与重复上传消歧验证。
	createPlain := src.doAdminJSON(http.MethodPost, "/api/backups", map[string]any{
		"include_images": false,
		"encrypt":        false,
	})
	assertStatusAndJSONContentType(t, createPlain, http.StatusOK)
	plainItem := assertObjectField(t, decodeJSONObject(t, createPlain), "item")
	plainID := assertNonEmptyStringField(t, plainItem, "id")
	plainFile := assertNonEmptyStringField(t, plainItem, "file_name")

	// 1. 模拟下载流中途断开：验证审计记 partial + transfer_interrupted + server_transfer_complete=false。
	dlReq := httptest.NewRequest(http.MethodGet, "/api/backups/"+url.PathEscape(plainFile)+"/download", nil)
	dlReq.AddCookie(src.cookie)
	failW := &failingBackupDownloadWriter{limitBytes: 16}
	src.handler.ServeHTTP(failW, dlReq)
	if failW.written != 16 {
		t.Fatalf("expected 16 bytes written before simulated disconnect, got %d", failW.written)
	}
	opsListRec := src.doAdmin(http.MethodGet, "/api/admin-operations?module=backups&page_size=20", "")
	assertStatusAndJSONContentType(t, opsListRec, http.StatusOK)
	opsItems, _ := decodeJSONObject(t, opsListRec)["items"].([]any)
	foundInterrupted := false
	for _, rawOp := range opsItems {
		m, _ := rawOp.(map[string]any)
		if m["action"] == "backup_download" && m["status"] == "partial" && m["reason_code"] == "transfer_interrupted" {
			foundInterrupted = true
			break
		}
	}
	if !foundInterrupted {
		t.Fatalf("expected partial/transfer_interrupted audit record for interrupted backup download, got %#v", opsItems)
	}

	// 2. 损坏/截断的 .zip.age 文件写入 backupDir 后执行 inspect 必须报 400（非 200）。
	corruptAgeName := "corrupt-truncated-20261231.zip.age"
	corruptAgeContent := []byte("age-encryption.org/v1\n-> scrypt AAAA 10\nnot-valid-age-payload")
	if err := os.WriteFile(filepath.Join(src.backupDir, corruptAgeName), corruptAgeContent, 0o600); err != nil {
		t.Fatalf("write corrupt age archive: %v", err)
	}
	corruptInspect := src.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{
		"file_name":  corruptAgeName,
		"passphrase": "any-passphrase",
	})
	if corruptInspect.Code != http.StatusBadRequest {
		t.Fatalf("inspect corrupt .zip.age status = %d body=%s, want 400", corruptInspect.Code, corruptInspect.Body.String())
	}

	// 3. 多文件共享同一 manifest.backup_id：向全新目标上传同一明文包两次后，仅传 id 必须拒绝静默消歧，传 file_name 精确成功。
	plainBytes, err := os.ReadFile(filepath.Join(src.backupDir, plainFile))
	if err != nil {
		t.Fatalf("read plain archive: %v", err)
	}
	tgt := newC07BackupFixture(t, "inst-tgt-rev-01", "TgtRevPass#2026", nil)
	// 在目标实例预先签发一把旧 API Key，用于验证覆盖恢复后旧凭据失效不复活。
	tgtKeyRec := tgt.doAdminJSON(http.MethodPost, "/api/keys", map[string]any{"name": "tgt-old-key"})
	assertStatusAndJSONContentType(t, tgtKeyRec, http.StatusOK)
	tgtOldAPIKey := assertNonEmptyStringField(t, decodeJSONObject(t, tgtKeyRec), "key")

	up1 := tgt.doUpload("file", plainFile, plainBytes)
	assertStatusAndJSONContentType(t, up1, http.StatusOK)
	up1File := assertNonEmptyStringField(t, assertObjectField(t, decodeJSONObject(t, up1), "item"), "file_name")

	// 手工另存一份不同文件名但同 manifest.backup_id 的副本（模拟二次上传/外部导入同 ID 归档）。
	dupCopyName := "jovemage-upload-duplicate-copy.zip"
	if err := os.WriteFile(filepath.Join(tgt.backupDir, dupCopyName), plainBytes, 0o600); err != nil {
		t.Fatalf("write duplicate manifest archive: %v", err)
	}
	ambigInspect := tgt.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{"id": plainID})
	assertDetailError(t, ambigInspect, http.StatusBadRequest, "archive_security_violation")

	// 指定具体 file_name 可精确预检并覆盖恢复。
	exactInspect := tgt.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{"file_name": up1File})
	assertStatusAndJSONContentType(t, exactInspect, http.StatusOK)
	exactBody := decodeJSONObject(t, exactInspect)
	exactSHA := assertNonEmptyStringField(t, exactBody, "archive_sha256")
	tgtInst := assertNonEmptyStringField(t, exactBody, "target_instance_id")

	restoreRec := tgt.doAdminJSON(http.MethodPost, "/api/backups/restore", map[string]any{
		"file_name":               up1File,
		"confirm_overwrite":       true,
		"expected_archive_sha256": exactSHA,
		"expected_instance_id":    tgtInst,
	})
	assertStatusAndJSONContentType(t, restoreRec, http.StatusOK)

	// 4. 验证目标原有 API Key 在覆盖恢复后立即失效（401），源 API Key 有效（200），且审计/日志零密泄露。
	oldKeyReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	oldKeyReq.Header.Set("Authorization", "Bearer "+tgtOldAPIKey)
	oldKeyResp := httptest.NewRecorder()
	tgt.handler.ServeHTTP(oldKeyResp, oldKeyReq)
	if oldKeyResp.Code != http.StatusUnauthorized {
		t.Fatalf("target old API key should be revoked after overwrite restore, got status %d", oldKeyResp.Code)
	}
	srcKeyReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	srcKeyReq.Header.Set("Authorization", "Bearer "+srcAPIKey)
	srcKeyResp := httptest.NewRecorder()
	tgt.handler.ServeHTTP(srcKeyResp, srcKeyReq)
	if srcKeyResp.Code != http.StatusOK {
		t.Fatalf("restored source API key should work on /v1/models, got status %d body=%s", srcKeyResp.Code, srcKeyResp.Body.String())
	}
	tgt.assertNoSecretsInAuditAndLogs(tgt.adminPass, src.adminPass, tgtOldAPIKey, srcAPIKey)

	// 5. 兼容旧版 schema_version=2（不含 media_sync_jobs）与 schema_version=3 的 jovemage-v3 归档经 HTTP upload -> inspect -> restore 成功导入空实例；
	//    同时验证未来高版本 schema_version=99 归档在 inspect 阶段被 400 incompatible_format 拒绝。
	legacyV2Bytes := buildC07LegacySchemaArchiveBytes(t, c07TestAppVersion, storage.P3SchemaVersion, false)
	blankLegacy := newC07BackupFixture(t, "inst-blank-legacy-v2", "BlankLegPass#2026", nil)
	upLegacy := blankLegacy.doUpload("file", "legacy-v3-schema2.zip", legacyV2Bytes)
	assertStatusAndJSONContentType(t, upLegacy, http.StatusOK)
	legacyFile := assertNonEmptyStringField(t, assertObjectField(t, decodeJSONObject(t, upLegacy), "item"), "file_name")

	inspLegacy := blankLegacy.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{"file_name": legacyFile})
	assertStatusAndJSONContentType(t, inspLegacy, http.StatusOK)
	inspLegacyBody := decodeJSONObject(t, inspLegacy)
	assertBoolField(t, inspLegacyBody, "target_is_blank", true)
	legacySHA := assertNonEmptyStringField(t, inspLegacyBody, "archive_sha256")
	legacyInst := assertNonEmptyStringField(t, inspLegacyBody, "target_instance_id")

	restLegacy := blankLegacy.doAdminJSON(http.MethodPost, "/api/backups/restore", map[string]any{
		"file_name":               legacyFile,
		"confirm_overwrite":       false,
		"expected_archive_sha256": legacySHA,
		"expected_instance_id":    legacyInst,
	})
	assertStatusAndJSONContentType(t, restLegacy, http.StatusOK)
	assertBoolField(t, decodeJSONObject(t, restLegacy), "ok", true)

	// 未来高版本 schema_version=99 在 inspect 阶段必须返回 400 incompatible_format。
	futureBytes := buildC07LegacySchemaArchiveBytes(t, c07TestAppVersion, 99, true)
	futureFile := "future-schema-99.zip"
	if err := os.WriteFile(filepath.Join(blankLegacy.backupDir, futureFile), futureBytes, 0o600); err != nil {
		t.Fatalf("write future schema archive: %v", err)
	}
	inspFuture := blankLegacy.doAdminJSON(http.MethodPost, "/api/backups/inspect", map[string]any{"file_name": futureFile})
	assertDetailError(t, inspFuture, http.StatusBadRequest, "incompatible_format")
}

// buildC07LegacySchemaArchiveBytes 在内存中合成指定 schema_version 的 jovemage-v3 逻辑归档。
func buildC07LegacySchemaArchiveBytes(t *testing.T, appVersion string, schemaVersion int, includeMediaSyncJobs bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	var entries []backup.ManifestEntry
	domainCounts := map[string]int64{}

	addEntry := func(name string, content []byte) {
		sum := sha256.Sum256(content)
		entries = append(entries, backup.ManifestEntry{
			Name:   name,
			Size:   int64(len(content)),
			SHA256: hex.EncodeToString(sum[:]),
		})
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}

	addEntry("settings/business_settings.json", []byte(`{"base_url":"https://legacy-v3.example.test"}`))
	tables := []string{
		"domain_meta",
		"system_policies",
		"account_groups",
		"accounts",
		"auth_keys",
		"image_tasks",
		"dedup_facts",
		"channel_usage",
		"gallery_items",
		"gallery_tags",
		"media_sync_jobs",
		"call_logs",
	}
	for _, tk := range tables {
		if tk == "media_sync_jobs" && !includeMediaSyncJobs {
			continue
		}
		addEntry("tables/"+tk+".ndjson", []byte{})
		domainCounts[tk] = 0
	}

	manifest := backup.LogicManifest{
		FormatVersion: backup.LogicFormatVersion,
		BackupID:      fmt.Sprintf("jovemage-backup-20260101T000000Z-legv%d", schemaVersion),
		CreatedAt:     "2026-01-01T00:00:00Z",
		AppVersion:    appVersion,
		SchemaVersion: schemaVersion,
		SourceBackend: "sqlite",
		Mode:          backup.LogicModeDataOnly,
		IncludeImages: false,
		DomainCounts:  domainCounts,
		Files:         entries,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("marshal legacy manifest: %v", err)
	}
	w, err := zw.Create("manifest.json")
	if err != nil {
		t.Fatalf("zip create manifest.json: %v", err)
	}
	if _, err := w.Write(manifestBytes); err != nil {
		t.Fatalf("zip write manifest.json: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close legacy zip: %v", err)
	}
	return buf.Bytes()
}

func assertStringFieldAnyOf(t *testing.T, obj map[string]any, key string, allowed ...string) string {
	t.Helper()
	got, ok := obj[key].(string)
	if !ok {
		t.Fatalf("field %q is not string: %#v", key, obj[key])
	}
	for _, want := range allowed {
		if got == want {
			return got
		}
	}
	t.Fatalf("field %q = %q, want one of %v", key, got, allowed)
	return ""
}

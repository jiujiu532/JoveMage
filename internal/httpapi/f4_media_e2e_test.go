package httpapi

import (
	"bytes"
	"context"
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
	"github.com/jiujiu532/jovemage/internal/transport"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// f4E2EClock 提供线程安全的可控模拟时钟，确保后台恢复与退避窗口零 sleep 确定性推进。
type f4E2EClock struct {
	mu  sync.RWMutex
	now time.Time
}

func newF4E2EClock() *f4E2EClock {
	return &f4E2EClock{
		now: time.Now().UTC().Truncate(time.Second),
	}
}

func (c *f4E2EClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *f4E2EClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type f4E2EUpstreamBehavior string

const (
	f4BehaviorAcceptThenDisconnectRecoverable f4E2EUpstreamBehavior = "accept_then_disconnect_recoverable"
	f4BehaviorAcceptThenUncertainPoll         f4E2EUpstreamBehavior = "accept_then_uncertain_poll"
	f4BehaviorUncertainWithoutCheckpoint      f4E2EUpstreamBehavior = "uncertain_without_checkpoint"
)

// f4E2EMockUpstream 同时实现 media.ChannelExecutor（生图/编辑提交）与 media.UpstreamRecoveryExecutor（只读原任务回查），
// 严格区分生成出站计数与回查计数，用于隔离验证 A7 与 A8 零重提、唯一结算与条件裁决不变量。
type f4E2EMockUpstream struct {
	mu           sync.Mutex
	behavior     f4E2EUpstreamBehavior
	baseURLs     map[string]string
	recoveredPNG []byte

	// 生成出站与只读回查严格分账计数。
	generateCalls atomic.Int64
	pollCalls     atomic.Int64

	// 记录最近一次提交的完整输入（参考图顺序、蒙版、渠道、操作等）与已受理远端任务表。
	lastReq          media.ProviderRequest
	lastRefImages    [][]byte
	lastMaskBytes    []byte
	lastReturnedErr  error
	remoteTasks      map[string][]byte
	polledTaskIDs    []string
	lastAcceptedTask string
}

func newF4E2EMockUpstream(recoveredPNG []byte) *f4E2EMockUpstream {
	return &f4E2EMockUpstream{
		behavior: f4BehaviorAcceptThenDisconnectRecoverable,
		baseURLs: map[string]string{
			"chatgpt": "https://chatgpt.e2e.local",
			"vivify":  "https://vivify.e2e.local",
			"igly":    "https://igly.e2e.local",
		},
		recoveredPNG: append([]byte(nil), recoveredPNG...),
		remoteTasks:  make(map[string][]byte),
	}
}

func (u *f4E2EMockUpstream) SetBehavior(b f4E2EUpstreamBehavior) {
	u.mu.Lock()
	u.behavior = b
	u.mu.Unlock()
}

func (u *f4E2EMockUpstream) Execute(ctx context.Context, req media.ProviderRequest) (media.ProviderOutput, error) {
	seq := u.generateCalls.Add(1)

	u.mu.Lock()
	behavior := u.behavior
	baseURL := u.baseURLs[strings.ToLower(strings.TrimSpace(req.Model.ChannelID))]
	pngCopy := append([]byte(nil), u.recoveredPNG...)
	u.lastReq = req
	u.lastRefImages = make([][]byte, 0, len(req.Images))
	for _, img := range req.Images {
		u.lastRefImages = append(u.lastRefImages, append([]byte(nil), img.Bytes...))
	}
	if req.Mask != nil && len(req.Mask.Bytes) > 0 {
		u.lastMaskBytes = append([]byte(nil), req.Mask.Bytes...)
	} else {
		u.lastMaskBytes = nil
	}
	u.mu.Unlock()

	switch behavior {
	case f4BehaviorAcceptThenDisconnectRecoverable:
		remoteID := fmt.Sprintf("up-e2e-accepted-%d", seq)
		u.mu.Lock()
		u.remoteTasks[remoteID] = pngCopy
		u.lastAcceptedTask = remoteID
		u.mu.Unlock()

		// 模拟上游已受理并创建远端任务，先同步上报受理检查点。
		if req.OnAccepted != nil {
			if err := req.OnAccepted(ctx, media.AcceptanceReport{
				ChannelID:       req.Model.ChannelID,
				LineID:          req.Model.LineID,
				Mode:            media.RecoveryModeVivifyTask,
				ExpectedCount:   req.N,
				TaskIDs:         []string{remoteID},
				Complete:        true,
				ProviderBaseURL: baseURL,
			}); err != nil {
				return media.ProviderOutput{}, err
			}
		}

		// 模拟提交后（PreUpstream == false）断连/超时：结果尚未返回但远端已受理。
		postSubmitDisconnect := &transport.ProxyError{
			Op:          "read_response",
			Status:      http.StatusGatewayTimeout,
			Reason:      "upstream timeout after request submission",
			PreUpstream: false,
		}
		provErr := &media.ProviderError{
			Stage:               media.StageSubmit,
			StatusCode:          http.StatusGatewayTimeout,
			Code:                media.ErrCodeVerificationPending,
			Message:             "simulated post-submit timeout after remote task accepted",
			Accepted:            true,
			UncertainAcceptance: true,
			UpstreamID:          remoteID,
			Err:                 postSubmitDisconnect,
		}
		u.mu.Lock()
		u.lastReturnedErr = provErr
		u.mu.Unlock()
		return media.ProviderOutput{}, provErr

	case f4BehaviorAcceptThenUncertainPoll:
		remoteID := fmt.Sprintf("up-e2e-uncertain-%d", seq)
		u.mu.Lock()
		u.lastAcceptedTask = remoteID
		u.mu.Unlock()

		if req.OnAccepted != nil {
			if err := req.OnAccepted(ctx, media.AcceptanceReport{
				ChannelID:       req.Model.ChannelID,
				LineID:          req.Model.LineID,
				Mode:            media.RecoveryModeVivifyTask,
				ExpectedCount:   req.N,
				TaskIDs:         []string{remoteID},
				Complete:        true,
				ProviderBaseURL: baseURL,
			}); err != nil {
				return media.ProviderOutput{}, err
			}
		}

		postSubmitDisconnect := &transport.ProxyError{
			Op:          "read_response",
			Status:      http.StatusBadGateway,
			Reason:      "post-submit disconnect with indeterminate upstream status",
			PreUpstream: false,
		}
		provErr := &media.ProviderError{
			Stage:               media.StageSubmit,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             "simulated post-submit disconnect with indeterminate remote state",
			Accepted:            true,
			UncertainAcceptance: true,
			UpstreamID:          remoteID,
			Err:                 postSubmitDisconnect,
		}
		u.mu.Lock()
		u.lastReturnedErr = provErr
		u.mu.Unlock()
		return media.ProviderOutput{}, provErr

	default:
		// 受理结果完全不明且无远端受理号检查点。
		provErr := &media.ProviderError{
			Stage:               media.StageSubmit,
			StatusCode:          http.StatusBadGateway,
			Code:                media.ErrCodeVerificationPending,
			Message:             "simulated disconnect before upstream acceptance confirmation",
			UncertainAcceptance: true,
			Err:                 media.ErrUncertainUpstreamAcceptance,
		}
		u.mu.Lock()
		u.lastReturnedErr = provErr
		u.mu.Unlock()
		return media.ProviderOutput{}, provErr
	}
}

func (u *f4E2EMockUpstream) PollAcceptedTask(_ context.Context, req media.UpstreamRecoveryQuery) (media.UpstreamRecoveryOutcome, error) {
	u.pollCalls.Add(1)

	u.mu.Lock()
	behavior := u.behavior
	if len(req.TaskIDs) > 0 {
		u.polledTaskIDs = append(u.polledTaskIDs, req.TaskIDs[0])
	}
	var payload []byte
	var found bool
	if len(req.TaskIDs) == 1 {
		payload, found = u.remoteTasks[req.TaskIDs[0]]
	}
	u.mu.Unlock()

	if behavior == f4BehaviorAcceptThenUncertainPoll || !found {
		return media.UpstreamRecoveryOutcome{
			Status:     media.UpstreamPollStatusUncertain,
			ReasonCode: "upstream_status_indeterminate",
		}, nil
	}

	return media.UpstreamRecoveryOutcome{
		Status:     media.UpstreamPollStatusSucceeded,
		UpstreamID: req.TaskIDs[0],
		Images: []media.ProviderImageOutput{
			{
				Bytes:       append([]byte(nil), payload...),
				ContentType: "image/png",
			},
		},
	}, nil
}

func (u *f4E2EMockUpstream) CurrentProviderBaseURLHash(channelID string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	baseURL := u.baseURLs[strings.ToLower(strings.TrimSpace(channelID))]
	return media.ComputeProviderBaseURLHash(baseURL)
}

type f4E2EFixture struct {
	root           string
	clock          *f4E2EClock
	sqlStore       *storage.SQLStore
	cfgStore       *config.Store
	logsRepo       *logs.SQLLogsDomain
	usageRepo      *usage.SQLUsageDomain
	execStore      *media.SQLExecutionStore
	taskReader     *media.SQLImageTaskReader
	replicaMgr     *media.ReplicaManager
	syncWorker     *media.MediaSyncWorker
	recoveryWorker *media.ImageRecoveryWorker
	mockWebDAV     *testkit.MockWebDAV
	mockUpstream   *f4E2EMockUpstream
	server         *Server
	handler        http.Handler
	adminSecret    string
	davPassword    string
	recoveredPNG   []byte
}

func newF4E2EFixture(t *testing.T, storageMode string) *f4E2EFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatalf("mkdir dataDir: %v", err)
	}

	const (
		adminPass = "f4-e2e-admin-secret-8841"
		davUser   = "f4_e2e_dav_user"
		davPass   = "f4_e2e_dav_secret_pw_7731"
	)

	clock := newF4E2EClock()
	mockDAV := testkit.NewMockWebDAV(t)
	mockDAV.SetAuth(davUser, davPass)

	sqlStore, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
		Backend:      storage.BackendSQLite,
		DSN:          filepath.Join(dataDir, "f4_e2e.db"),
		Mode:         storage.OpenModeInitializeFresh,
		InstanceID:   "inst-f4-e2e",
		AppVersion:   "3.1.0-f4-e2e",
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
			"mode":                     storageMode,
			"default_node_id":          "dav-e2e-primary",
			"local_retention_days":     15,
			"webdav_retention_days":    90,
			"thumbnail_retention_days": 15,
			"webdav_auto_cleanup":      false,
			"nodes": []map[string]any{
				{
					"id":        "dav-e2e-primary",
					"name":      "E2E 模拟 WebDAV",
					"url":       mockDAV.URL(),
					"root_path": "jovemage/f4-e2e",
					"username":  davUser,
					"password":  davPass,
					"enabled":   true,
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
		Version: "3.1.0-f4-e2e",
		Env:     testkit.CleanEnv(nil),
	})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	reg := channels.Default()
	rawAccounts := []map[string]any{
		{
			"id":            "acc-f4-e2e-web-1",
			"source_type":   "web",
			"channel_id":    "chatgpt",
			"line":          "web",
			"user_id":       "uid-f4-e2e-web-1",
			"email":         "f4-e2e-web@example.test",
			"status":        accounts.StatusNormal,
			"enabled":       true,
			"quota":         20,
			"access_token":  "tok-f4-e2e-web-secret",
			"refresh_token": "rt-f4-e2e-web-secret",
		},
		{
			"id":                "acc-f4-e2e-viv-1",
			"source_type":       "vivify",
			"channel_id":        "vivify",
			"user_id":           "uid-f4-e2e-viv-1",
			"status":            accounts.StatusNormal,
			"enabled":           true,
			"remaining_credits": 100,
			"session_token":     "sess-f4-e2e-viv-secret",
		},
	}
	pool := accounts.NewPoolFromRaw(rawAccounts, accounts.PoolConfig{})

	keysRepo := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
		Store:         sqlStore,
		Registry:      reg,
		IsAdminSecret: cfgStore.VerifyAdminPassword,
	})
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
	taskReader, err := media.NewSQLImageTaskReader(sqlStore, media.ImageTaskReaderOptions{
		Clock: clock.Now,
		NodeDisabledChecker: func(nodeID string) bool {
			node, ok := cfgStore.ImageStorageConfig().NodeByID(nodeID)
			return !ok || !node.Enabled
		},
	})
	if err != nil {
		t.Fatalf("NewSQLImageTaskReader: %v", err)
	}

	recoveredPNG := mustMakeTestPNG(t, 32, 32, color.RGBA{R: 48, G: 162, B: 235, A: 255})
	mockUpstream := newF4E2EMockUpstream(recoveredPNG)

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
		Executor:               mockUpstream,
		Pool:                   pool,
		Gallery:                *gallery,
		UsageRepo:              usageRepo,
		CallLogs:               logsRepo,
		ReplicaManager:         replicaMgr,
		Now:                    clock.Now,
		MaintenanceEpoch:       sqlStore.MaintenanceEpoch,
		RecoveryInitialBackoff: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}

	recoveryWorker, err := media.NewImageRecoveryWorker(media.ImageRecoveryWorkerConfig{
		ImageService:          imgService,
		Ledger:                execStore,
		Upstream:              mockUpstream,
		Pool:                  pool,
		MaintenanceCheck:      sqlStore.IsMaintenance,
		MaintenanceEpoch:      sqlStore.MaintenanceEpoch,
		BatchLimit:            32,
		MaxConcurrency:        4,
		PerAccountConcurrency: 1,
		PollTimeout:           15 * time.Second,
		InitialBackoff:        5 * time.Second,
		MaxBackoff:            5 * time.Minute,
		MaxExternalAttempts:   6,
		MaxRecoveryWindow:     30 * time.Minute,
		MaxLocalAttempts:      4,
		TickInterval:          time.Hour,
		SweepInterval:         time.Hour,
		Now:                   clock.Now,
		RandFloat:             func() float64 { return 0 },
	})
	if err != nil {
		t.Fatalf("NewImageRecoveryWorker: %v", err)
	}

	logger := observability.NewLogger([]string{"info", "warning", "error"})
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
		WiredChannels:    map[string]bool{"chatgpt:web": true, "vivify:vivify": true},
		MaintenanceEpoch: sqlStore.MaintenanceEpoch,
		DataDir:          dataDir,
	})

	return &f4E2EFixture{
		root:           root,
		clock:          clock,
		sqlStore:       sqlStore,
		cfgStore:       cfgStore,
		logsRepo:       logsRepo,
		usageRepo:      usageRepo,
		execStore:      execStore,
		taskReader:     taskReader,
		replicaMgr:     replicaMgr,
		syncWorker:     syncWorker,
		recoveryWorker: recoveryWorker,
		mockWebDAV:     mockDAV,
		mockUpstream:   mockUpstream,
		server:         srv,
		handler:        srv.Handler(),
		adminSecret:    adminPass,
		davPassword:    davPass,
		recoveredPNG:   recoveredPNG,
	}
}

func (fx *f4E2EFixture) adminReq(
	cookie *http.Cookie,
	csrf string,
	method string,
	target string,
	body string,
) *httptest.ResponseRecorder {
	const originURL = "http://127.0.0.1:8000"
	req := httptest.NewRequest(method, originURL+target, strings.NewReader(body))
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

func (fx *f4E2EFixture) adminGetMedia(cookie *http.Cookie, method, path string) *httptest.ResponseRecorder {
	const originURL = "http://127.0.0.1:8000"
	req := httptest.NewRequest(method, originURL+path, nil)
	req.Host = "127.0.0.1:8000"
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec, req)
	return rec
}

func (fx *f4E2EFixture) countChannelUsageRows(t *testing.T, taskID string) (taskRows int64, totalRows int64) {
	t.Helper()
	db := fx.sqlStore.DB()
	if err := db.Model(&storage.ChannelUsageRow{}).Where("is_aggregate = ?", false).Count(&totalRows).Error; err != nil {
		t.Fatalf("count total channel usage rows: %v", err)
	}
	if taskID != "" {
		settleKeyHash := storage.HashKeySHA256("img-" + taskID)
		if err := db.Model(&storage.ChannelUsageRow{}).
			Where("entry_id_hash = ? AND is_aggregate = ?", settleKeyHash, false).
			Count(&taskRows).Error; err != nil {
			t.Fatalf("count task channel usage rows: %v", err)
		}
	}
	return taskRows, totalRows
}

// TestF4E2E_A7_DiagnosticMultiImageMaskTimeoutRecoverSuccessSettledOnce 端到端验证 A7：
//   - 管理员经 POST /api/diagnostics/images 提交 ChatGPT multipart/form-data 多参考图（2 张有序）+ 同尺寸蒙版（n=1, confirm_quota_consumption=true）；
//   - 模拟上游受理并创建远端任务后在提交后断连/超时（PreUpstream == false），响应返 502/504 verification_pending 且 detail 不含 task_id；
//   - 后台恢复前经 GET /api/image-tasks 查得真实权威 task_id 处于 pending_verification，结算未误计成功，生成出站仍为 1；
//   - 驱动后台恢复（仅只读回查原任务，绝不发起第二次生成）：生成出站计数保持 1，任务变 succeeded，结算严格唯一（仅结算 1 次），image_index=0 readable=true；
//   - 管理员 Cookie 读 /api/images、/images/... 与 /image-thumbnails/... 均返回 200 + image/png + CORP: same-origin，多次刷新零额外生成；
//   - 模拟 MockWebDAV 拒绝写入导致副本同步作业 failed 后，原图片任务保持 succeeded 且唯一结算不变，本地原图与缩略图仍可读。
func TestF4E2E_A7_DiagnosticMultiImageMaskTimeoutRecoverSuccessSettledOnce(t *testing.T) {
	ctx := context.Background()
	fx := newF4E2EFixture(t, config.ImageStorageModeBoth)
	fx.mockUpstream.SetBehavior(f4BehaviorAcceptThenDisconnectRecoverable)

	cookie, csrf, _ := performF1AdminLogin(t, fx.handler, fx.adminSecret, "10.88.7.1:45001")

	// 1. 构造 2 张有序参考图（16x16、24x24）+ 1 张与首图同尺寸（16x16）的透明蒙版，发起 multipart 诊断请求。
	ref1 := mustMakeTestPNG(t, 16, 16, color.RGBA{R: 25, G: 80, B: 200, A: 255})
	ref2 := mustMakeTestPNG(t, 24, 24, color.RGBA{R: 210, G: 90, B: 30, A: 255})
	maskPNG := mustMakeTestPNG(t, 16, 16, color.RGBA{R: 0, G: 0, B: 0, A: 0})

	var mpBuf bytes.Buffer
	mpWriter := multipart.NewWriter(&mpBuf)
	for k, v := range map[string]string{
		"channel_id":                "chatgpt",
		"model":                     "gpt-image-2.6",
		"operation":                 "edit",
		"prompt":                    "a7 multi-image ordered reference edit with mask",
		"response_format":           "url",
		"n":                         "1",
		"confirm_quota_consumption": "true",
		"idempotency_key":           "idem-f4-e2e-a7-multi-mask",
	} {
		if err := mpWriter.WriteField(k, v); err != nil {
			t.Fatalf("write field %s: %v", k, err)
		}
	}
	for _, part := range []struct {
		field    string
		filename string
		data     []byte
	}{
		{field: "image", filename: "ref_first.png", data: ref1},
		{field: "image", filename: "ref_second.png", data: ref2},
		{field: "mask", filename: "mask_same_as_first.png", data: maskPNG},
	} {
		fw, err := mpWriter.CreateFormFile(part.field, part.filename)
		if err != nil {
			t.Fatalf("CreateFormFile(%s): %v", part.filename, err)
		}
		if _, err := fw.Write(part.data); err != nil {
			t.Fatalf("Write(%s): %v", part.filename, err)
		}
	}
	if err := mpWriter.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}

	const originURL = "http://127.0.0.1:8000"
	diagReq := httptest.NewRequest(http.MethodPost, originURL+"/api/diagnostics/images", &mpBuf)
	diagReq.Host = "127.0.0.1:8000"
	diagReq.Header.Set("Origin", originURL)
	diagReq.Header.Set(auth.CSRFHeaderName, csrf)
	diagReq.Header.Set("Content-Type", mpWriter.FormDataContentType())
	diagReq.AddCookie(cookie)
	diagRec := httptest.NewRecorder()
	fx.handler.ServeHTTP(diagRec, diagReq)

	// 核对响应为 502/504 verification_pending，且 detail 中绝不含 task_id。
	if diagRec.Code != http.StatusBadGateway && diagRec.Code != http.StatusGatewayTimeout {
		t.Fatalf("POST /api/diagnostics/images status = %d, want 502 or 504 (body=%s)", diagRec.Code, diagRec.Body.String())
	}
	diagBody := decodeJSONObject(t, diagRec)
	diagDetail := assertObjectField(t, diagBody, "detail")
	assertStringField(t, diagDetail, "code", media.ErrCodeVerificationPending)
	assertKeyAbsent(t, diagDetail, "task_id")

	// 核对模拟上游严格收到 2 张有序参考图 + 蒙版，生成出站 = 1，且断连错误满足 PreUpstream == false。
	if got := fx.mockUpstream.generateCalls.Load(); got != 1 {
		t.Fatalf("generateCalls after initial submit = %d, want 1", got)
	}
	fx.mockUpstream.mu.Lock()
	gotRefs := fx.mockUpstream.lastRefImages
	gotMask := fx.mockUpstream.lastMaskBytes
	gotOp := fx.mockUpstream.lastReq.Operation
	gotN := fx.mockUpstream.lastReq.N
	gotErr := fx.mockUpstream.lastReturnedErr
	expectedRemoteID := fx.mockUpstream.lastAcceptedTask
	fx.mockUpstream.mu.Unlock()
	if gotOp != media.OpEdit || gotN != 1 {
		t.Fatalf("upstream received op=%q n=%d, want edit/1", gotOp, gotN)
	}
	if len(gotRefs) != 2 || !bytes.Equal(gotRefs[0], ref1) || !bytes.Equal(gotRefs[1], ref2) {
		t.Fatalf("upstream reference images order/bytes mismatch: len=%d", len(gotRefs))
	}
	if !bytes.Equal(gotMask, maskPNG) {
		t.Fatalf("upstream mask bytes mismatch: len=%d", len(gotMask))
	}
	var proxyErr *transport.ProxyError
	if !errors.As(gotErr, &proxyErr) || proxyErr.PreUpstream {
		t.Fatalf("expected post-submit transport.ProxyError with PreUpstream=false, got err=%v", gotErr)
	}

	// 2. 后台恢复前：经 GET /api/image-tasks 定位真实权威 task_id，核对 pending_verification 与未误计成功结算。
	if err := fx.logsRepo.Flush(ctx); err != nil {
		t.Fatalf("logsRepo.Flush: %v", err)
	}
	listPendingRec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks?channel=chatgpt&status=pending_verification&page=1&page_size=20", "")
	assertStatusAndJSONContentType(t, listPendingRec, http.StatusOK)
	assertHeaderEquals(t, listPendingRec, "Cache-Control", "no-store")
	listPendingBody := decodeJSONObject(t, listPendingRec)
	assertNumberField(t, listPendingBody, "total", 1)
	pendingItems := assertArrayField(t, listPendingBody, "items")
	if len(pendingItems) != 1 {
		t.Fatalf("GET /api/image-tasks pending items len = %d, want 1", len(pendingItems))
	}
	pendingTaskObj := pendingItems[0].(map[string]any)
	taskID := assertNonEmptyStringField(t, pendingTaskObj, "task_id")
	assertStringField(t, pendingTaskObj, "status", string(media.ExecStatusPendingVerification))
	assertStringField(t, pendingTaskObj, "generation_state", string(media.ExecStatusPendingVerification))
	assertStringField(t, pendingTaskObj, "settlement_state", "not_succeeded")
	assertStringField(t, pendingTaskObj, "operation", string(media.OpEdit))
	assertStringField(t, pendingTaskObj, "channel_id", "chatgpt")

	// 核对结构化调用日志同样指向同一权威 task_id。
	logsRec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/logs?type=call&channel=chatgpt&limit=20&offset=0", "")
	assertStatusAndJSONContentType(t, logsRec, http.StatusOK)
	logItems := assertArrayField(t, decodeJSONObject(t, logsRec), "items")
	matchedStructuredLog := false
	for _, rawLog := range logItems {
		logObj := rawLog.(map[string]any)
		if d, ok := logObj["detail"].(map[string]any); ok && d["task_id"] == taskID {
			matchedStructuredLog = true
			break
		}
	}
	if !matchedStructuredLog {
		t.Fatalf("expected structured call log referencing authoritative task_id %q", taskID)
	}

	// 恢复前任务详情与 DB 计量均未误计成功，上游生成次数保持 1，回查次数为 0。
	preDetailRec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks/"+url.PathEscape(taskID), "")
	assertStatusAndJSONContentType(t, preDetailRec, http.StatusOK)
	preDetail := decodeJSONObject(t, preDetailRec)
	preSettlement := assertObjectField(t, preDetail, "settlement")
	assertStringField(t, preSettlement, "state", "not_succeeded")
	assertBoolField(t, preSettlement, "task_usage_recorded", false)
	assertBoolField(t, preSettlement, "dedup_usage_settled", false)
	assertBoolField(t, preSettlement, "usage_entry_present", false)
	assertNumberField(t, preSettlement, "settled_count", 0)
	if taskUsage, totalUsage := fx.countChannelUsageRows(t, taskID); taskUsage != 0 || totalUsage != 0 {
		t.Fatalf("usage settled prematurely before recovery: task=%d total=%d", taskUsage, totalUsage)
	}
	if fx.mockUpstream.generateCalls.Load() != 1 || fx.mockUpstream.pollCalls.Load() != 0 {
		t.Fatalf("unexpected pre-recovery upstream counts: generate=%d poll=%d",
			fx.mockUpstream.generateCalls.Load(), fx.mockUpstream.pollCalls.Load())
	}

	// 3. 驱动后台恢复（仅只读回查原任务状态，绝不发起第二次生成请求）。
	dispatched, runErr := fx.recoveryWorker.RunOnceForTest(ctx)
	if runErr != nil || dispatched != 1 {
		t.Fatalf("recoveryWorker.RunOnceForTest = (%d, %v), want (1, nil)", dispatched, runErr)
	}
	if fx.mockUpstream.generateCalls.Load() != 1 {
		t.Fatalf("background recovery must NEVER re-submit generation: generateCalls = %d, want 1", fx.mockUpstream.generateCalls.Load())
	}
	if fx.mockUpstream.pollCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 read-only poll call, got %d", fx.mockUpstream.pollCalls.Load())
	}
	fx.mockUpstream.mu.Lock()
	polled := append([]string(nil), fx.mockUpstream.polledTaskIDs...)
	fx.mockUpstream.mu.Unlock()
	if len(polled) != 1 || polled[0] != expectedRemoteID {
		t.Fatalf("polled task IDs = %v, want [%s]", polled, expectedRemoteID)
	}

	// 4. 核对 GET /api/image-tasks/{id}：生成 succeeded、唯一结算 1 次、产物 image_index=0 readable=true。
	postDetailRec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks/"+url.PathEscape(taskID), "")
	assertStatusAndJSONContentType(t, postDetailRec, http.StatusOK)
	assertHeaderEquals(t, postDetailRec, "Cache-Control", "no-store")
	postDetail := decodeJSONObject(t, postDetailRec)

	postItem := assertObjectField(t, postDetail, "item")
	assertStringField(t, postItem, "task_id", taskID)
	assertStringField(t, postItem, "status", string(media.ExecStatusSucceeded))
	assertStringField(t, postItem, "generation_state", string(media.ExecStatusSucceeded))
	assertStringField(t, postItem, "settlement_state", "settled")
	assertNumberField(t, postItem, "succeeded_count", 1)

	postSettlement := assertObjectField(t, postDetail, "settlement")
	assertStringField(t, postSettlement, "state", "settled")
	assertBoolField(t, postSettlement, "task_usage_recorded", true)
	assertBoolField(t, postSettlement, "dedup_usage_settled", true)
	assertBoolField(t, postSettlement, "usage_entry_present", true)
	assertNumberField(t, postSettlement, "settled_count", 1)

	postRecovery := assertObjectField(t, postDetail, "recovery")
	assertStringField(t, postRecovery, "state", media.RecoveryStateRecoveredUpstream)

	artifacts := assertArrayField(t, postDetail, "artifacts")
	if len(artifacts) != 1 {
		t.Fatalf("recovered artifacts len = %d, want 1", len(artifacts))
	}
	art0 := artifacts[0].(map[string]any)
	assertNumberField(t, art0, "image_index", 0)
	assertBoolField(t, art0, "readable", true)
	assertBoolField(t, art0, "local_available", true)
	recoveredRel := assertNonEmptyStringField(t, art0, "rel")
	imgURLPath := assertNonEmptyStringField(t, art0, "url")
	thumbURLPath := assertNonEmptyStringField(t, art0, "thumbnail_url")
	if imgURLPath != "/images/"+recoveredRel || thumbURLPath != "/image-thumbnails/"+recoveredRel {
		t.Fatalf("unexpected artifact paths: url=%q thumb=%q rel=%q", imgURLPath, thumbURLPath, recoveredRel)
	}

	if taskUsage, totalUsage := fx.countChannelUsageRows(t, taskID); taskUsage != 1 || totalUsage != 1 {
		t.Fatalf("expected exactly 1 usage settlement row after recovery: task=%d total=%d", taskUsage, totalUsage)
	}

	// 5. 经管理员 Cookie 访问 /api/images、/images/... 与 /image-thumbnails/...，并验证多次刷新零额外生成。
	assertPrivateMediaReadable := func(stageLabel string) {
		t.Helper()
		galRec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/images?channel=chatgpt&limit=24&offset=0", "")
		assertStatusAndJSONContentType(t, galRec, http.StatusOK)
		galItems := assertArrayField(t, decodeJSONObject(t, galRec), "items")
		foundInGallery := false
		for _, raw := range galItems {
			item := raw.(map[string]any)
			if item["rel"] == recoveredRel {
				foundInGallery = true
				assertBoolField(t, item, "local", true)
				break
			}
		}
		if !foundInGallery {
			t.Fatalf("%s: recovered rel %q missing from GET /api/images", stageLabel, recoveredRel)
		}

		for _, tc := range []struct {
			name        string
			path        string
			expectExact bool
		}{
			{name: "original", path: imgURLPath, expectExact: true},
			{name: "thumbnail", path: thumbURLPath, expectExact: false},
		} {
			getRec := fx.adminGetMedia(cookie, http.MethodGet, tc.path)
			if getRec.Code != http.StatusOK {
				t.Fatalf("%s GET %s = %d, want 200 (body=%s)", stageLabel, tc.path, getRec.Code, getRec.Body.String())
			}
			assertHeaderEquals(t, getRec, "Content-Type", "image/png")
			assertHeaderEquals(t, getRec, "Cross-Origin-Resource-Policy", "same-origin")
			if acao := getRec.Header().Get("Access-Control-Allow-Origin"); acao != "" {
				t.Fatalf("%s admin cookie GET %s must not emit ACAO, got %q", stageLabel, tc.path, acao)
			}
			if tc.expectExact {
				if !bytes.Equal(getRec.Body.Bytes(), fx.recoveredPNG) {
					t.Fatalf("%s GET %s body mismatch (got %d bytes, want %d)", stageLabel, tc.path, getRec.Body.Len(), len(fx.recoveredPNG))
				}
			} else if getRec.Body.Len() == 0 {
				t.Fatalf("%s GET %s returned empty thumbnail", stageLabel, tc.path)
			}

			headRec := fx.adminGetMedia(cookie, http.MethodHead, tc.path)
			assertHeadEmpty(t, headRec, http.StatusOK)
			assertHeaderEquals(t, headRec, "Cross-Origin-Resource-Policy", "same-origin")
		}
	}

	assertPrivateMediaReadable("post-recovery")

	// 多次重复刷新任务列表、任务详情、图库与再次空跑恢复轮次，均不得触发任何额外生成或重复结算。
	for i := 0; i < 3; i++ {
		rList := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks?task_id="+url.QueryEscape(taskID), "")
		assertStatusAndJSONContentType(t, rList, http.StatusOK)
		rDetail := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks/"+url.PathEscape(taskID), "")
		assertStatusAndJSONContentType(t, rDetail, http.StatusOK)
		rGal := fx.adminReq(cookie, csrf, http.MethodGet, "/api/images?channel=chatgpt&limit=24&offset=0", "")
		assertStatusAndJSONContentType(t, rGal, http.StatusOK)
	}
	if _, err := fx.recoveryWorker.RunOnceForTest(ctx); err != nil {
		t.Fatalf("second recoveryWorker.RunOnceForTest: %v", err)
	}
	if fx.mockUpstream.generateCalls.Load() != 1 || fx.mockUpstream.pollCalls.Load() != 1 {
		t.Fatalf("refreshes triggered extra upstream traffic: generate=%d poll=%d, want 1/1",
			fx.mockUpstream.generateCalls.Load(), fx.mockUpstream.pollCalls.Load())
	}
	if taskUsage, totalUsage := fx.countChannelUsageRows(t, taskID); taskUsage != 1 || totalUsage != 1 {
		t.Fatalf("refreshes mutated usage rows: task=%d total=%d, want 1/1", taskUsage, totalUsage)
	}

	// 6. 模拟 WebDAV 副本同步失败（MockWebDAV 拒绝 PUT 写入，同步作业转为 failed），
	// 验证副本失败绝不改写原图片任务的生成成功态与唯一结算，且本地原图与缩略图持续可读。
	fx.mockWebDAV.SetFailPutStatus(http.StatusInternalServerError)
	if _, err := fx.syncWorker.DrainAllDue(ctx); err != nil {
		t.Fatalf("syncWorker.DrainAllDue(fail PUT): %v", err)
	}
	if fx.mockWebDAV.PutCount() < 1 {
		t.Fatalf("expected MockWebDAV to receive rejected PUT attempt, got putCount=%d", fx.mockWebDAV.PutCount())
	}

	syncStatusRec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/images/sync/status", "")
	assertStatusAndJSONContentType(t, syncStatusRec, http.StatusOK)
	testkit.AssertNoSecrets(t, "GET /api/images/sync/status", syncStatusRec.Body.String(), fx.davPassword, fx.adminSecret)
	syncStatusBody := decodeJSONObject(t, syncStatusRec)
	assertNumberField(t, syncStatusBody, "failed", 1)
	recentErrors := assertArrayField(t, syncStatusBody, "recent_errors")
	if len(recentErrors) != 1 {
		t.Fatalf("sync/status recent_errors len = %d, want 1", len(recentErrors))
	}
	errJob0 := recentErrors[0].(map[string]any)
	assertStringField(t, errJob0, "rel", recoveredRel)
	assertStringField(t, errJob0, "status", "failed")

	// 重新核对任务详情：副本显示 sync_failed，但生成成功、唯一结算与本地可读性完全不受影响。
	afterSyncFailRec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks/"+url.PathEscape(taskID), "")
	assertStatusAndJSONContentType(t, afterSyncFailRec, http.StatusOK)
	afterSyncFail := decodeJSONObject(t, afterSyncFailRec)

	afterItem := assertObjectField(t, afterSyncFail, "item")
	assertStringField(t, afterItem, "status", string(media.ExecStatusSucceeded))
	assertStringField(t, afterItem, "generation_state", string(media.ExecStatusSucceeded))
	assertStringField(t, afterItem, "settlement_state", "settled")
	afterStorageSum := assertObjectField(t, afterItem, "storage_summary")
	assertNumberField(t, afterStorageSum, "sync_failed", 1)
	assertNumberField(t, afterStorageSum, "local_available", 1)

	afterSettlement := assertObjectField(t, afterSyncFail, "settlement")
	assertStringField(t, afterSettlement, "state", "settled")
	assertBoolField(t, afterSettlement, "task_usage_recorded", true)
	assertBoolField(t, afterSettlement, "dedup_usage_settled", true)
	assertBoolField(t, afterSettlement, "usage_entry_present", true)
	assertNumberField(t, afterSettlement, "settled_count", 1)

	afterArtifacts := assertArrayField(t, afterSyncFail, "artifacts")
	if len(afterArtifacts) != 1 {
		t.Fatalf("after replica failure artifacts len = %d, want 1", len(afterArtifacts))
	}
	afterArt0 := afterArtifacts[0].(map[string]any)
	assertNumberField(t, afterArt0, "image_index", 0)
	assertBoolField(t, afterArt0, "readable", true)
	assertBoolField(t, afterArt0, "local_available", true)
	assertBoolField(t, afterArt0, "webdav_available", false)
	assertStringField(t, afterArt0, "replica_status", media.ReplicaStatusSyncFailed)

	// 核对 DB 唯一结算计数仍为 1、生成出站仍为 1、本地原图与缩略图仍可读。
	if taskUsage, totalUsage := fx.countChannelUsageRows(t, taskID); taskUsage != 1 || totalUsage != 1 {
		t.Fatalf("replica sync failure altered usage settlement: task=%d total=%d, want 1/1", taskUsage, totalUsage)
	}
	if fx.mockUpstream.generateCalls.Load() != 1 {
		t.Fatalf("replica sync failure triggered extra generation: generateCalls=%d, want 1", fx.mockUpstream.generateCalls.Load())
	}
	assertPrivateMediaReadable("post-webdav-sync-failed")
}

// TestF4E2E_A8_DiagnosticUncertainPendingVerificationAndConditionalResolve 端到端验证 A8：
//   - 受理不明且后台回查始终无结论的任务保持 pending_verification，绝不自动重发生成、不误计成功结算；
//   - GET /api/diagnostics/pending-verifications（Cache-Control: no-store）精确按 task_id 命中并下发有效 resolution_token，
//     与 GET /api/image-tasks/{id} 详情协同；
//   - 样本 1：过期/篡改/跨任务/并发版本漂移 resolution_token 调用 resolve 均返 409 且零副作用；最新 token 提交 confirm_failed
//     返 200 {item}（无 resolution_token），闭合为 failed、不计成功、重查不再挂起；
//   - 样本 2：最新 token 提交 allow_retry 返 200 {item}（无 resolution_token），仅释放原幂等防重限制，自动再生成次数严格为 0，
//     重放旧 token 必返 404/409；
//   - 孤立 dedup_fact 样本：pending-verifications 可见且 source == "dedup_fact"，GET /api/image-tasks/{id} 返 404 不伪造详情，
//     且可按最新有效 resolution_token 条件裁决；
//   - 不存在任务号调用 resolve 返回 404。
func TestF4E2E_A8_DiagnosticUncertainPendingVerificationAndConditionalResolve(t *testing.T) {
	ctx := context.Background()
	fx := newF4E2EFixture(t, config.ImageStorageModeLocal)
	cookie, csrf, _ := performF1AdminLogin(t, fx.handler, fx.adminSecret, "10.88.8.1:45002")

	fetchPendingByTaskID := func(taskID string) (map[string]any, int64) {
		t.Helper()
		rec := fx.adminReq(cookie, csrf, http.MethodGet,
			"/api/diagnostics/pending-verifications?task_id="+url.QueryEscape(taskID), "")
		assertStatusAndJSONContentType(t, rec, http.StatusOK)
		assertHeaderEquals(t, rec, "Cache-Control", "no-store")
		body := decodeJSONObject(t, rec)
		total := int64(body["total"].(float64))
		items := assertArrayField(t, body, "items")
		if len(items) == 0 {
			return nil, total
		}
		return items[0].(map[string]any), total
	}

	resolvePending := func(taskID string, payload map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal resolve payload: %v", err)
		}
		return fx.adminReq(cookie, csrf, http.MethodPost,
			"/api/diagnostics/pending-verifications/"+url.PathEscape(taskID)+"/resolve", string(raw))
	}

	// 1. 构造样本 1：诊断提交后断连且后台多次只读回查始终无结论，必须保持 pending_verification、零重发、零误结算。
	fx.mockUpstream.SetBehavior(f4BehaviorAcceptThenUncertainPoll)
	sample1ReqBody := `{
		"channel_id": "vivify",
		"model": "vivify-wan-2.7-image",
		"operation": "generate",
		"prompt": "a8 sample 1 uncertain acceptance and indeterminate poll",
		"n": 1,
		"confirm_quota_consumption": true,
		"idempotency_key": "idem-f4-e2e-a8-sample-1"
	}`
	s1Rec := fx.adminReq(cookie, csrf, http.MethodPost, "/api/diagnostics/images", sample1ReqBody)
	if s1Rec.Code != http.StatusBadGateway && s1Rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("sample 1 diagnostic status = %d, want 502/504 (body=%s)", s1Rec.Code, s1Rec.Body.String())
	}
	s1Detail := assertObjectField(t, decodeJSONObject(t, s1Rec), "detail")
	assertStringField(t, s1Detail, "code", media.ErrCodeVerificationPending)
	assertKeyAbsent(t, s1Detail, "task_id")

	// 查找样本 1 的权威 task_id。
	listS1Rec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks?channel=vivify&status=pending_verification", "")
	assertStatusAndJSONContentType(t, listS1Rec, http.StatusOK)
	listS1Items := assertArrayField(t, decodeJSONObject(t, listS1Rec), "items")
	if len(listS1Items) != 1 {
		t.Fatalf("expected 1 pending vivify task for sample 1, got %d", len(listS1Items))
	}
	sample1TaskID := assertNonEmptyStringField(t, listS1Items[0].(map[string]any), "task_id")

	// 驱动后台回查第 1 轮（上游持续返回 uncertain）：任务保持 pending_verification，不自动重发、不误计成功。
	dispatched, err := fx.recoveryWorker.RunOnceForTest(ctx)
	if err != nil || dispatched != 1 {
		t.Fatalf("sample 1 RunOnceForTest #1 = (%d, %v), want (1, nil)", dispatched, err)
	}
	if fx.mockUpstream.generateCalls.Load() != 1 || fx.mockUpstream.pollCalls.Load() != 1 {
		t.Fatalf("sample 1 after indeterminate poll #1: generate=%d poll=%d, want 1/1",
			fx.mockUpstream.generateCalls.Load(), fx.mockUpstream.pollCalls.Load())
	}
	// 同幂等键再次提交必须被 409 verification_pending 拦截，绝不自动重发！
	s1DupRec := fx.adminReq(cookie, csrf, http.MethodPost, "/api/diagnostics/images", sample1ReqBody)
	assertStatusAndJSONContentType(t, s1DupRec, http.StatusConflict)
	assertStringField(t, assertObjectField(t, decodeJSONObject(t, s1DupRec), "detail"), "code", media.ErrCodeVerificationPending)
	if fx.mockUpstream.generateCalls.Load() != 1 {
		t.Fatalf("duplicate submission while pending_verification must not hit upstream: generate=%d", fx.mockUpstream.generateCalls.Load())
	}

	// 2. 构造样本 2：另一笔独立受理不明诊断请求（ChatGPT 渠道，无检查点），同样保持 pending_verification。
	fx.mockUpstream.SetBehavior(f4BehaviorUncertainWithoutCheckpoint)
	s2Rec := fx.adminReq(cookie, csrf, http.MethodPost, "/api/diagnostics/images", `{
		"channel_id": "chatgpt",
		"model": "gpt-image-2.6",
		"operation": "generate",
		"prompt": "a8 sample 2 uncertain acceptance for allow_retry",
		"n": 1,
		"confirm_quota_consumption": true,
		"idempotency_key": "idem-f4-e2e-a8-sample-2"
	}`)
	if s2Rec.Code != http.StatusBadGateway && s2Rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("sample 2 diagnostic status = %d, want 502/504 (body=%s)", s2Rec.Code, s2Rec.Body.String())
	}
	assertKeyAbsent(t, assertObjectField(t, decodeJSONObject(t, s2Rec), "detail"), "task_id")

	listS2Rec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks?channel=chatgpt&status=pending_verification", "")
	assertStatusAndJSONContentType(t, listS2Rec, http.StatusOK)
	listS2Items := assertArrayField(t, decodeJSONObject(t, listS2Rec), "items")
	if len(listS2Items) != 1 {
		t.Fatalf("expected 1 pending chatgpt task for sample 2, got %d", len(listS2Items))
	}
	sample2TaskID := assertNonEmptyStringField(t, listS2Items[0].(map[string]any), "task_id")
	if fx.mockUpstream.generateCalls.Load() != 2 {
		t.Fatalf("generateCalls after seeding sample 1 & 2 = %d, want 2", fx.mockUpstream.generateCalls.Load())
	}
	if _, totalUsage := fx.countChannelUsageRows(t, ""); totalUsage != 0 {
		t.Fatalf("uncertain pending tasks must never settle usage: totalUsage=%d", totalUsage)
	}

	// 3. 构造一条孤立 jm_dedup_facts 样本（无对应 jm_image_tasks 记录）。
	const orphanTaskID = "imgtask_f4_e2e_orphan_fact_01"
	nowS := fx.clock.Now().Unix()
	orphanScopeHash := storage.HashKeySHA256("admin_diagnostic:admin:idem-f4-e2e-orphan-1")
	if err := fx.sqlStore.DB().Create(&storage.DedupFactRow{
		TaskID:          orphanTaskID,
		ScopeHash:       &orphanScopeHash,
		SettleKey:       "img-" + orphanTaskID,
		CallerKind:      string(media.CallerAdminDiagnostic),
		CallerID:        "admin",
		IdempotencyKey:  "idem-f4-e2e-orphan-1",
		Fingerprint:     "fp-f4-e2e-orphan-1",
		ChannelID:       "vivify",
		Model:           "vivify-wan-2.7-image",
		Operation:       string(media.OpGenerate),
		Status:          string(media.ExecStatusPendingVerification),
		UpstreamID:      "up-hidden-orphan-secret",
		OutboundCount:   1,
		UsageSettled:    false,
		SavedImagesJSON: storage.JSONText("[]"),
		ErrorCode:       media.ErrCodeVerificationPending,
		ErrorMessage:    storage.JSONText("orphan dedup fact pending verification"),
		CreatedAtS:      nowS - 30,
		UpdatedAtS:      nowS - 10,
	}).Error; err != nil {
		t.Fatalf("seed orphan dedup_fact: %v", err)
	}

	// 4. 验证 GET /api/diagnostics/pending-verifications 精确 task_id 命中（no-store）并与 GET /api/image-tasks/{id} 协同。
	pvS1, totalS1 := fetchPendingByTaskID(sample1TaskID)
	if totalS1 != 1 || pvS1 == nil {
		t.Fatalf("pending-verifications exact lookup for sample 1 failed: total=%d item=%#v", totalS1, pvS1)
	}
	assertStringField(t, pvS1, "task_id", sample1TaskID)
	assertStringField(t, pvS1, "source", media.PendingSourceImageTask)
	assertStringField(t, pvS1, "status", string(media.ExecStatusPendingVerification))
	s1StaleVersionToken := assertNonEmptyStringField(t, pvS1, "resolution_token")

	s1TaskDetailRec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks/"+url.PathEscape(sample1TaskID), "")
	assertStatusAndJSONContentType(t, s1TaskDetailRec, http.StatusOK)
	assertHeaderEquals(t, s1TaskDetailRec, "Cache-Control", "no-store")
	s1TaskDetail := decodeJSONObject(t, s1TaskDetailRec)
	assertStringField(t, assertObjectField(t, s1TaskDetail, "item"), "status", string(media.ExecStatusPendingVerification))
	assertStringField(t, assertObjectField(t, s1TaskDetail, "settlement"), "state", "not_succeeded")
	assertNumberField(t, assertObjectField(t, s1TaskDetail, "settlement"), "settled_count", 0)
	assertNumberField(t, assertObjectField(t, s1TaskDetail, "recovery"), "external_attempts", 1)

	pvS2, totalS2 := fetchPendingByTaskID(sample2TaskID)
	if totalS2 != 1 || pvS2 == nil {
		t.Fatalf("pending-verifications exact lookup for sample 2 failed: total=%d", totalS2)
	}
	s2InitialToken := assertNonEmptyStringField(t, pvS2, "resolution_token")

	// 5. 样本 1 条件裁决负向 + 正向验证（confirm_failed）。
	// 5.1 篡改令牌 -> 409
	if r := resolvePending(sample1TaskID, map[string]any{
		"action":           "confirm_failed",
		"resolution_token": "tampered.invalid.token",
	}); r.Code != http.StatusConflict {
		t.Fatalf("sample 1 tampered token resolve = %d, want 409 (body=%s)", r.Code, r.Body.String())
	}

	// 5.2 跨任务令牌（用样本 2 的令牌去裁决样本 1）-> 409
	if r := resolvePending(sample1TaskID, map[string]any{
		"action":           "confirm_failed",
		"resolution_token": s2InitialToken,
	}); r.Code != http.StatusConflict {
		t.Fatalf("sample 1 cross-task token resolve = %d, want 409 (body=%s)", r.Code, r.Body.String())
	}

	// 5.3 后台再次只读回查无结论推进 version 后，旧版本令牌必须 409 拒绝（同维护世代版本过期）。
	fx.mockUpstream.SetBehavior(f4BehaviorAcceptThenUncertainPoll)
	fx.clock.Advance(30 * time.Second)
	dispatched2, err := fx.recoveryWorker.RunOnceForTest(ctx)
	if err != nil || dispatched2 != 1 {
		t.Fatalf("sample 1 RunOnceForTest #2 = (%d, %v), want (1, nil)", dispatched2, err)
	}
	if fx.mockUpstream.generateCalls.Load() != 2 || fx.mockUpstream.pollCalls.Load() != 2 {
		t.Fatalf("sample 1 after indeterminate poll #2: generate=%d poll=%d, want 2/2",
			fx.mockUpstream.generateCalls.Load(), fx.mockUpstream.pollCalls.Load())
	}
	if r := resolvePending(sample1TaskID, map[string]any{
		"action":           "confirm_failed",
		"resolution_token": s1StaleVersionToken,
	}); r.Code != http.StatusConflict {
		t.Fatalf("sample 1 stale-version token resolve = %d, want 409 (body=%s)", r.Code, r.Body.String())
	}

	// 5.4 维护世代推进后，旧世代令牌同样必须 409 拒绝且不改写状态。
	pvS1BeforeMaint, _ := fetchPendingByTaskID(sample1TaskID)
	s1StaleEpochToken := assertNonEmptyStringField(t, pvS1BeforeMaint, "resolution_token")
	fx.sqlStore.SetMaintenance(true, "simulated maintenance cycle")
	fx.sqlStore.SetMaintenance(false, "")
	if r := resolvePending(sample1TaskID, map[string]any{
		"action":           "confirm_failed",
		"resolution_token": s1StaleEpochToken,
	}); r.Code != http.StatusConflict {
		t.Fatalf("sample 1 stale-epoch token resolve = %d, want 409 (body=%s)", r.Code, r.Body.String())
	}

	// 核对所有 409 拒绝均零副作用：状态仍为 pending_verification、未触发生成、未结算。
	if stillRec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks/"+url.PathEscape(sample1TaskID), ""); stillRec.Code != http.StatusOK {
		t.Fatalf("sample 1 detail after 409s = %d", stillRec.Code)
	} else {
		assertStringField(t, assertObjectField(t, decodeJSONObject(t, stillRec), "item"), "status", string(media.ExecStatusPendingVerification))
	}
	if fx.mockUpstream.generateCalls.Load() != 2 {
		t.Fatalf("409 resolve attempts triggered generation: generateCalls=%d, want 2", fx.mockUpstream.generateCalls.Load())
	}

	// 5.5 获取最新有效 resolution_token 并提交 confirm_failed -> 200 {item}（无 resolution_token）。
	pvS1Fresh, _ := fetchPendingByTaskID(sample1TaskID)
	s1FreshToken := assertNonEmptyStringField(t, pvS1Fresh, "resolution_token")
	resS1 := resolvePending(sample1TaskID, map[string]any{
		"action":           "confirm_failed",
		"resolution_token": s1FreshToken,
		"reason":           "upstream remained indeterminate; confirmed failed",
	})
	assertStatusAndJSONContentType(t, resS1, http.StatusOK)
	assertHeaderEquals(t, resS1, "Cache-Control", "no-store")
	resS1Item := assertObjectField(t, decodeJSONObject(t, resS1), "item")
	assertKeyAbsent(t, resS1Item, "resolution_token")
	assertStringField(t, resS1Item, "task_id", sample1TaskID)
	assertStringField(t, resS1Item, "status", string(media.ExecStatusFailed))
	assertBoolField(t, resS1Item, "usage_recorded", false)

	// 核对任务闭合为 failed、不计成功结算、重查待核验不再挂起、重放旧令牌返 409。
	s1AfterDetailRec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks/"+url.PathEscape(sample1TaskID), "")
	assertStatusAndJSONContentType(t, s1AfterDetailRec, http.StatusOK)
	s1AfterDetail := decodeJSONObject(t, s1AfterDetailRec)
	assertStringField(t, assertObjectField(t, s1AfterDetail, "item"), "status", string(media.ExecStatusFailed))
	assertStringField(t, assertObjectField(t, s1AfterDetail, "settlement"), "state", "not_succeeded")
	assertNumberField(t, assertObjectField(t, s1AfterDetail, "settlement"), "settled_count", 0)
	if _, remTotal := fetchPendingByTaskID(sample1TaskID); remTotal != 0 {
		t.Fatalf("sample 1 still listed in pending-verifications after confirm_failed: total=%d", remTotal)
	}
	if replayS1 := resolvePending(sample1TaskID, map[string]any{
		"action":           "confirm_failed",
		"resolution_token": s1FreshToken,
	}); replayS1.Code != http.StatusConflict {
		t.Fatalf("replay confirm_failed token = %d, want 409 (body=%s)", replayS1.Code, replayS1.Body.String())
	}
	if _, totalUsage := fx.countChannelUsageRows(t, sample1TaskID); totalUsage != 0 {
		t.Fatalf("confirm_failed must not settle usage: totalUsage=%d", totalUsage)
	}

	// 6. 样本 2 条件裁决（allow_retry）：仅释放原幂等防重限制，上游自动再生成次数严格为 0，重放旧 token 返 404/409。
	pvS2Fresh, totalS2Fresh := fetchPendingByTaskID(sample2TaskID)
	if totalS2Fresh != 1 || pvS2Fresh == nil {
		t.Fatalf("sample 2 missing from pending-verifications: total=%d", totalS2Fresh)
	}
	s2FreshToken := assertNonEmptyStringField(t, pvS2Fresh, "resolution_token")
	genBeforeAllowRetry := fx.mockUpstream.generateCalls.Load()
	pollBeforeAllowRetry := fx.mockUpstream.pollCalls.Load()

	resS2 := resolvePending(sample2TaskID, map[string]any{
		"action":           "allow_retry",
		"resolution_token": s2FreshToken,
		"reason":           "release original idempotency lock only",
	})
	assertStatusAndJSONContentType(t, resS2, http.StatusOK)
	assertHeaderEquals(t, resS2, "Cache-Control", "no-store")
	resS2Item := assertObjectField(t, decodeJSONObject(t, resS2), "item")
	assertKeyAbsent(t, resS2Item, "resolution_token")
	assertStringField(t, resS2Item, "task_id", sample2TaskID)

	// 严格核对上游自动再生成次数与回查增量均为 0。
	if fx.mockUpstream.generateCalls.Load() != genBeforeAllowRetry {
		t.Fatalf("allow_retry triggered automatic re-generation: before=%d after=%d",
			genBeforeAllowRetry, fx.mockUpstream.generateCalls.Load())
	}
	if fx.mockUpstream.pollCalls.Load() != pollBeforeAllowRetry {
		t.Fatalf("allow_retry triggered unexpected poll: before=%d after=%d",
			pollBeforeAllowRetry, fx.mockUpstream.pollCalls.Load())
	}

	// 核对原幂等防重记录与挂起任务均已释放，且重查待核验为空。
	var s2TaskCnt, s2DedupCnt int64
	_ = fx.sqlStore.DB().Model(&storage.ImageTaskRow{}).Where("task_id = ?", sample2TaskID).Count(&s2TaskCnt).Error
	_ = fx.sqlStore.DB().Model(&storage.DedupFactRow{}).Where("task_id = ?", sample2TaskID).Count(&s2DedupCnt).Error
	if s2TaskCnt != 0 || s2DedupCnt != 0 {
		t.Fatalf("allow_retry did not release task/dedup lock: taskCnt=%d dedupCnt=%d", s2TaskCnt, s2DedupCnt)
	}
	if _, remS2 := fetchPendingByTaskID(sample2TaskID); remS2 != 0 {
		t.Fatalf("sample 2 still listed in pending-verifications after allow_retry: total=%d", remS2)
	}

	// 重放样本 2 的旧 resolution_token 必须返回 404 或 409，且仍零再生成。
	replayS2 := resolvePending(sample2TaskID, map[string]any{
		"action":           "allow_retry",
		"resolution_token": s2FreshToken,
	})
	if replayS2.Code != http.StatusNotFound && replayS2.Code != http.StatusConflict {
		t.Fatalf("replay allow_retry token = %d, want 404 or 409 (body=%s)", replayS2.Code, replayS2.Body.String())
	}
	if fx.mockUpstream.generateCalls.Load() != genBeforeAllowRetry {
		t.Fatalf("replay allow_retry triggered generation: before=%d after=%d",
			genBeforeAllowRetry, fx.mockUpstream.generateCalls.Load())
	}

	// 7. 孤立 dedup_fact 样本：pending-verifications 可见且 source == "dedup_fact"，
	// GET /api/image-tasks/{id} 返回 404（不伪造任务详情），并可按最新有效 resolution_token 条件裁决。
	pvOrphan, totalOrphan := fetchPendingByTaskID(orphanTaskID)
	if totalOrphan != 1 || pvOrphan == nil {
		t.Fatalf("orphan dedup_fact missing from pending-verifications: total=%d", totalOrphan)
	}
	assertStringField(t, pvOrphan, "task_id", orphanTaskID)
	assertStringField(t, pvOrphan, "source", media.PendingSourceDedupFact)
	assertStringField(t, pvOrphan, "status", string(media.ExecStatusPendingVerification))
	orphanToken := assertNonEmptyStringField(t, pvOrphan, "resolution_token")

	orphanTaskDetailRec := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks/"+url.PathEscape(orphanTaskID), "")
	assertDetailError(t, orphanTaskDetailRec, http.StatusNotFound, "task_not_found")
	assertHeaderEquals(t, orphanTaskDetailRec, "Cache-Control", "no-store")

	// 孤立样本篡改令牌返 409 且不修改状态。
	if badOrp := resolvePending(orphanTaskID, map[string]any{
		"action":           "confirm_failed",
		"resolution_token": "forged.orphan.token",
	}); badOrp.Code != http.StatusConflict {
		t.Fatalf("orphan forged token resolve = %d, want 409 (body=%s)", badOrp.Code, badOrp.Body.String())
	}

	// 使用最新有效令牌条件裁决孤立 dedup_fact（confirm_failed）。
	resOrphan := resolvePending(orphanTaskID, map[string]any{
		"action":           "confirm_failed",
		"resolution_token": orphanToken,
		"reason":           "orphan dedup fact verified failed",
	})
	assertStatusAndJSONContentType(t, resOrphan, http.StatusOK)
	assertHeaderEquals(t, resOrphan, "Cache-Control", "no-store")
	resOrphanItem := assertObjectField(t, decodeJSONObject(t, resOrphan), "item")
	assertKeyAbsent(t, resOrphanItem, "resolution_token")
	assertStringField(t, resOrphanItem, "task_id", orphanTaskID)
	assertStringField(t, resOrphanItem, "source", media.PendingSourceDedupFact)
	assertStringField(t, resOrphanItem, "status", string(media.ExecStatusFailed))
	assertBoolField(t, resOrphanItem, "usage_recorded", false)

	// 裁决孤立事实后：jm_dedup_facts 转为 failed 且未结算、不得伪造 jm_image_tasks 行，
	// GET /api/image-tasks/{id} 仍返 404，待核验列表归零，重放旧令牌返 404/409。
	var orphanTaskRowCnt int64
	_ = fx.sqlStore.DB().Model(&storage.ImageTaskRow{}).Where("task_id = ?", orphanTaskID).Count(&orphanTaskRowCnt).Error
	if orphanTaskRowCnt != 0 {
		t.Fatalf("confirm_failed on orphan dedup_fact materialized jm_image_tasks row: count=%d", orphanTaskRowCnt)
	}
	var orphanFactAfter storage.DedupFactRow
	if err := fx.sqlStore.DB().Where("task_id = ?", orphanTaskID).First(&orphanFactAfter).Error; err != nil {
		t.Fatalf("load orphan dedup_fact after confirm_failed: %v", err)
	}
	if orphanFactAfter.Status != string(media.ExecStatusFailed) || orphanFactAfter.UsageSettled {
		t.Fatalf("orphan dedup_fact after confirm_failed = status=%q settled=%v, want failed/false",
			orphanFactAfter.Status, orphanFactAfter.UsageSettled)
	}
	orphanTaskDetailAfter := fx.adminReq(cookie, csrf, http.MethodGet, "/api/image-tasks/"+url.PathEscape(orphanTaskID), "")
	assertDetailError(t, orphanTaskDetailAfter, http.StatusNotFound, "task_not_found")
	if _, remOrp := fetchPendingByTaskID(orphanTaskID); remOrp != 0 {
		t.Fatalf("orphan dedup_fact still pending after confirm_failed: total=%d", remOrp)
	}
	if replayOrp := resolvePending(orphanTaskID, map[string]any{
		"action":           "confirm_failed",
		"resolution_token": orphanToken,
	}); replayOrp.Code != http.StatusNotFound && replayOrp.Code != http.StatusConflict {
		t.Fatalf("replay orphan confirm_failed token = %d, want 404 or 409 (body=%s)", replayOrp.Code, replayOrp.Body.String())
	}

	// 8. 不存在任务号携带当前世代条件令牌调用 resolve 必须返回 404。
	const missingTaskID = "imgtask_f4_e2e_nonexistent_999"
	missingTok, signErr := fx.server.resolutionTokenSigner().Sign(media.ResolutionCondition{
		RequireCondition: true,
		MaintenanceEpoch: fx.sqlStore.MaintenanceEpoch(),
		Source:           media.PendingSourceImageTask,
		TaskID:           missingTaskID,
		CallerKind:       media.CallerAdminDiagnostic,
		CallerID:         "admin",
		ExpectedVersion:  1,
	})
	if signErr != nil {
		t.Fatalf("Sign nonexistent task resolution token: %v", signErr)
	}
	missingRec := resolvePending(missingTaskID, map[string]any{
		"action":           "confirm_failed",
		"resolution_token": missingTok,
	})
	if missingRec.Code != http.StatusNotFound {
		t.Fatalf("resolve nonexistent task_id = %d, want 404 (body=%s)", missingRec.Code, missingRec.Body.String())
	}
	assertHeaderEquals(t, missingRec, "Cache-Control", "no-store")

	// 最终全局不变量复核：总生成调用仍仅为 2（两笔初始诊断，后续所有回查/裁决/重放均零额外生成），成功计量严格为 0。
	if fx.mockUpstream.generateCalls.Load() != 2 {
		t.Fatalf("final generateCalls = %d, want 2", fx.mockUpstream.generateCalls.Load())
	}
	if _, totalUsage := fx.countChannelUsageRows(t, ""); totalUsage != 0 {
		t.Fatalf("final usage rows across A8 = %d, want 0", totalUsage)
	}
}

package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/httpapi"
	"github.com/jiujiu532/jovemage/internal/logs"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/ops"
	"github.com/jiujiu532/jovemage/internal/policy"
	"github.com/jiujiu532/jovemage/internal/proxy"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/transport"
	"github.com/jiujiu532/jovemage/internal/usage"
	"github.com/jiujiu532/jovemage/internal/webdav"
)

const (
	sqlPrivateDirPerm  = 0o700
	sqlPrivateFilePerm = 0o600
	sqlDrainPollPeriod = 25 * time.Millisecond
)

var (
	ageArchivePrefix = []byte("age-encryption.org/v1\n")
	zipArchivePrefix = []byte{'P', 'K', 0x03, 0x04}
)

type sqlRuntimeBundle struct {
	backupDir        string
	imagesDir        string
	stagingDir       string
	accountsDomain   *accounts.SQLAccountsDomain
	accountsRepo     accounts.AccountRepository
	accountGroups    accounts.AccountGroupRepository
	keyRepo          *auth.SQLKeyRepository
	keys             auth.KeyRepository
	ipPolicyStore    *auth.SQLIPPolicyStore
	ipAccessProvider httpapi.IPAccessPolicyProvider
	trustedProxies   []string
	usageDomain      *usage.SQLUsageDomain
	usageRepo        usage.UsageRepository
	logsDomain       *logs.SQLLogsDomain
	logsRepo         logs.LogRepository
	callRecords      *logs.SQLCallRecordsDomain
	callStats        *logs.CallStatsEngine
	sqlCatalog       *media.SQLCatalog
	gallery          *media.Gallery
	remoteStorage    media.RemoteStorageClient
	replicaMgr       *media.ReplicaManager
	syncWorker       *media.MediaSyncWorker
	retentionRunner  *media.RetentionRunner
	sqlGalleryTags   *media.SQLGalleryTagDomain
	galleryTags      media.GalleryTagRepository
	sqlExecStore     *media.SQLExecutionStore
	imageService     *media.ImageService
	imageTasks       media.ImageTaskReader
	recoveryWorker   *media.ImageRecoveryWorker
	resolutionTokens *media.ResolutionTokenSigner
	wiredChannels    map[string]bool
	tokenRefresher   *accounts.TokenRefresher
	probeRefresher   *accounts.ProbeRefresher
	opsStore         *ops.Store
	accountJobs      *ops.AccountJobEngine
	logicBackup      *sqlLogicBackupController
	blockedByRestore bool
}

func (b *sqlRuntimeBundle) closePartial() {
	if b == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if b.accountJobs != nil {
		_ = b.accountJobs.Close()
	}
	if b.recoveryWorker != nil {
		_ = b.recoveryWorker.Stop(ctx)
	}
	if b.syncWorker != nil {
		_ = b.syncWorker.Stop(ctx)
	}
	if b.retentionRunner != nil {
		_ = b.retentionRunner.Stop(ctx)
	}
	if closer, ok := b.remoteStorage.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
	if b.logsDomain != nil {
		_ = b.logsDomain.Close(ctx)
	}
	if b.callRecords != nil {
		_ = b.callRecords.Close(ctx)
	}
	if b.callStats != nil {
		_ = b.callStats.Stop(ctx)
	}
}

type sqlWiringDeps struct {
	Opts          Options
	Store         *config.Store
	SQLStore      *storage.SQLStore
	DataDir       string
	BackupDir     string
	Registry      *channels.Registry
	ProxyRegistry *proxy.GroupRegistry
	AccountPool   *accounts.Pool
	Logger        *observability.Logger
	Calls         *observability.CallRecorder
	Cooldown      *policy.CooldownTracker
	Circuit       *policy.CircuitBreaker
	Budget        *policy.RateBudget
	SnapshotCoord *backup.SnapshotCoordinator
	Transport     transport.Transport
	OnProxiesSync func([]string)
}

// wireSQLBusinessRuntime 是启动初始化与网页首装热切换共用的唯一 P3 SQL 业务域装配函数：
//  1. 优先执行 CheckPendingRestoreOnStartup：若存在未完成恢复或 rollback_failed，锁定维护态并仅暴露恢复控制器；
//  2. 依次装配账号/账号组、应用密钥与双层 IP 策略、用量、Q6 异步批量日志、图库索引与本地原图、
//     图片任务/防重账本与 ImageService、Token/Probe 续期探活及 jovemage-v3 逻辑备份恢复控制器；
//  3. 每域完成初始化与启动恢复后按域标记就绪（MarkDomainReady），8 域全部就绪后 BusinessStorageReady() 自动转为 true。
func wireSQLBusinessRuntime(ctx context.Context, deps sqlWiringDeps) (*sqlRuntimeBundle, error) {
	if deps.SQLStore == nil {
		return nil, errors.New("app: sql business wiring requires non-nil SQLStore")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	backupDir := strings.TrimSpace(deps.BackupDir)
	if backupDir == "" {
		backupDir = filepath.Join(deps.DataDir, "backups")
	}
	imagesDir := filepath.Join(deps.DataDir, "images")
	stagingDir := filepath.Join(deps.DataDir, "image_staging")
	thumbDir := filepath.Join(deps.DataDir, "image_thumbnails")
	if err := os.MkdirAll(backupDir, sqlPrivateDirPerm); err != nil {
		return nil, fmt.Errorf("app: create private backup dir: %w", err)
	}
	// P4：无论初始模式为 local/webdav/both，始终准备好隔离的正式目录、私有暂存目录与缩略图缓存目录，
	// 确保运行时热切存储模式与 webdav 故障暂存/缩略图按需生成零重启即可工作。
	if err := os.MkdirAll(imagesDir, sqlPrivateDirPerm); err != nil {
		return nil, fmt.Errorf("app: create images dir: %w", err)
	}
	if err := os.MkdirAll(stagingDir, sqlPrivateDirPerm); err != nil {
		return nil, fmt.Errorf("app: create private staging dir: %w", err)
	}
	if err := os.MkdirAll(thumbDir, sqlPrivateDirPerm); err != nil {
		return nil, fmt.Errorf("app: create private thumbnails dir: %w", err)
	}

	// 1. 启动前先检测未完成的 Q4 恢复状态机（数据库 + 本地标记文件双侧互证）。
	blocked, restoreState, restoreReason, checkErr := backup.CheckPendingRestoreOnStartup(ctx, deps.DataDir, deps.SQLStore)
	if checkErr != nil {
		return nil, fmt.Errorf("app: inspect pending restore state: %w", checkErr)
	}
	if blocked {
		if strings.TrimSpace(restoreReason) == "" {
			restoreReason = "pending_restore_" + restoreState
		}
		deps.SQLStore.SetMaintenance(true, restoreReason)
		if deps.Logger != nil {
			deps.Logger.Error(map[string]any{
				"event":  "startup_blocked_by_pending_restore",
				"state":  restoreState,
				"reason": restoreReason,
			})
		}
	}

	bundle := &sqlRuntimeBundle{
		backupDir:        backupDir,
		imagesDir:        imagesDir,
		stagingDir:       stagingDir,
		blockedByRestore: blocked,
	}

	// 2. 账号与账号组共享 SQL 域。
	var accountsDomain *accounts.SQLAccountsDomain
	accountsRepo := deps.Opts.AccountRepository
	accountGroups := deps.Opts.AccountGroups
	if accountsRepo == nil && accountGroups == nil {
		accountsDomain = accounts.NewSQLAccountsDomain(deps.SQLStore, deps.ProxyRegistry, deps.AccountPool)
		accountsDomain.SetChannelRegistry(deps.Registry)
		accountsDomain.SetConfigStore(deps.Store)
		accountsRepo = accounts.NewSQLAccountsRepository(accountsDomain)
		accountGroups = accounts.FromSQLAccountDomain(accountsDomain)
		if err := accountsDomain.SyncPoolFromDB(ctx); err != nil {
			if !blocked {
				return nil, fmt.Errorf("app: sync account pool from sql: %w", err)
			}
		} else if !blocked {
			deps.SQLStore.MarkDomainReady(storage.DomainAccounts)
			deps.SQLStore.MarkDomainReady(storage.DomainAccountGroups)
		}
	} else if !blocked {
		if accountsRepo != nil {
			deps.SQLStore.MarkDomainReady(storage.DomainAccounts)
		}
		if accountGroups != nil {
			deps.SQLStore.MarkDomainReady(storage.DomainAccountGroups)
		}
	}
	bundle.accountsDomain = accountsDomain
	bundle.accountsRepo = accountsRepo
	bundle.accountGroups = accountGroups

	// 3. 应用 API Key 与双层 IP/CIDR 策略 + 可信代理 SQL 仓储。
	ipPolicyStore := auth.NewSQLIPPolicyStore(deps.SQLStore, auth.SQLIPPolicyOptions{
		OnTrustedProxiesChange: deps.OnProxiesSync,
	})
	bundle.ipPolicyStore = ipPolicyStore
	if cachedProxies, err := ipPolicyStore.CachedTrustedProxies(); err == nil && len(cachedProxies) > 0 {
		bundle.trustedProxies = cachedProxies
	} else if len(deps.Opts.TrustedProxies) > 0 {
		bundle.trustedProxies = append([]string(nil), deps.Opts.TrustedProxies...)
	} else {
		bundle.trustedProxies = []string{}
	}
	if deps.Opts.IPAccessPolicy != nil {
		bundle.ipAccessProvider = deps.Opts.IPAccessPolicy
	} else {
		bundle.ipAccessProvider = httpapi.NewSQLIPAccessPolicyProvider(ipPolicyStore)
	}

	keysRepo := deps.Opts.Keys
	if keysRepo == nil {
		var verifyAdmin func(string) bool
		if deps.Store != nil {
			verifyAdmin = deps.Store.VerifyAdminPassword
		}
		sqlKeys := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{
			Store:         deps.SQLStore,
			Registry:      deps.Registry,
			IsAdminSecret: verifyAdmin,
			OnPolicyChange: func() {
				_ = ipPolicyStore.Reload(context.Background())
			},
		})
		if err := sqlKeys.Reload(ctx); err != nil {
			if !blocked {
				return nil, fmt.Errorf("app: load auth keys from sql: %w", err)
			}
		} else if !blocked {
			deps.SQLStore.MarkDomainReady(storage.DomainAuthKeys)
		}
		bundle.keyRepo = sqlKeys
		keysRepo = sqlKeys
	} else if !blocked {
		deps.SQLStore.MarkDomainReady(storage.DomainAuthKeys)
	}
	bundle.keys = keysRepo

	// 4. 渠道用量 SQL 仓储。
	usageRepo := deps.Opts.UsageRepo
	if usageRepo == nil {
		sqlUsage, err := usage.NewSQLUsageDomain(ctx, deps.SQLStore)
		if err != nil {
			if !blocked {
				return nil, fmt.Errorf("app: init sql usage domain: %w", err)
			}
		} else {
			if deps.Logger != nil {
				sqlUsage.SetAuditFunc(func(ev usage.AuditEvent) {
					deps.Logger.Info(map[string]any{
						"event":               "usage_audit",
						"domain":              ev.Domain,
						"action":              ev.Action,
						"actor":               ev.Actor,
						"fingerprint":         ev.Fingerprint,
						"count":               ev.Count,
						"generation":          ev.Generation,
						"current_generation":  ev.CurrentGeneration,
						"previous_generation": ev.PreviousGeneration,
						"result":              ev.Result,
					})
				})
			}
			bundle.usageDomain = sqlUsage
			usageRepo = sqlUsage
			if !blocked {
				deps.SQLStore.MarkDomainReady(storage.DomainChannelUsage)
			}
		}
	} else if !blocked {
		deps.SQLStore.MarkDomainReady(storage.DomainChannelUsage)
	}
	bundle.usageRepo = usageRepo

	// 5. Q6 异步有界批量调用日志 SQL 仓储（告警仅写入独立运行日志，绝不回调 AppendCall）。
	logsRepo := deps.Opts.LogsRepo
	if logsRepo == nil {
		sqlLogs, err := logs.NewSQLLogsDomain(ctx, deps.SQLStore, logs.SQLLogsConfig{
			OnAlert: func(alert logs.AsyncLogAlert) {
				if deps.Logger != nil {
					deps.Logger.Warning(map[string]any{
						"event":                "async_call_log_alert",
						"reason":               alert.Reason,
						"dropped_delta":        alert.DroppedDelta,
						"queue_depth":          alert.QueueDepth,
						"queue_capacity":       alert.QueueCapacity,
						"dropped_full":         alert.DroppedFull,
						"dropped_write_failed": alert.DroppedWriteFailed,
						"uncertain_commits":    alert.UncertainCommits,
						"last_error":           alert.LastError,
					})
				}
			},
		})
		if err != nil {
			if !blocked {
				return nil, fmt.Errorf("app: init sql logs domain: %w", err)
			}
		} else {
			bundle.logsDomain = sqlLogs
			logsRepo = sqlLogs
			if !blocked {
				deps.SQLStore.MarkDomainReady(storage.DomainLogs)
			}
		}
	} else if !blocked {
		deps.SQLStore.MarkDomainReady(storage.DomainLogs)
	}
	bundle.logsRepo = logsRepo

	// 5.1 C04 有界非阻塞异步调用记录仓库（Schema v6 jm_call_records，独立于 jm_call_logs，降级告警仅写运行日志）。
	sqlCallRecords, crErr := logs.NewSQLCallRecordsDomain(ctx, deps.SQLStore, logs.SQLCallRecordsConfig{
		OnAlert: func(alert logs.CallRecordAlert) {
			if deps.Logger != nil {
				deps.Logger.Warning(map[string]any{
					"event":                "async_call_records_alert",
					"reason":               alert.Reason,
					"dropped_delta":        alert.DroppedDelta,
					"queue_depth":          alert.QueueDepth,
					"queue_capacity":       alert.QueueCapacity,
					"dropped_full":         alert.DroppedFull,
					"dropped_write_failed": alert.DroppedWriteFailed,
					"dropped_paused":       alert.DroppedPaused,
					"first_degraded_at_ms": alert.FirstDegradedAtMs,
					"last_degraded_at_ms":  alert.LastDegradedAtMs,
					"last_error":           alert.LastError,
				})
			}
		},
	})
	if crErr != nil {
		if !blocked {
			bundle.closePartial()
			return nil, fmt.Errorf("app: init sql call records domain: %w", crErr)
		}
	} else {
		if blocked {
			_ = sqlCallRecords.PauseAndDrain(ctx)
		}
		bundle.callRecords = sqlCallRecords
	}

	// 5.2 F2 派生调用统计增量聚合与概览查询引擎（共享 SQLStore，后台异步推进，绝不反压生图写入）。
	if bundle.logsDomain != nil {
		callStatsEngine, csErr := logs.NewCallStatsEngine(deps.SQLStore, bundle.logsDomain, logs.CallStatsConfig{})
		if csErr != nil {
			if !blocked {
				bundle.closePartial()
				return nil, fmt.Errorf("app: init call stats engine: %w", csErr)
			}
		} else {
			bundle.logsDomain.SetOnBatchFlushed(callStatsEngine.NotifyNewLogs)
			if !blocked {
				callStatsEngine.Start(context.Background())
			} else {
				_ = callStatsEngine.PauseAndDrain(ctx)
			}
			bundle.callStats = callStatsEngine
		}
	}

	// 6. 图库索引、标签、本地正式目录、私有暂存、缩略图缓存与 P4 WebDAV 副本/补传/保留期引擎。
	remoteClient := deps.Opts.RemoteStorage
	if remoteClient == nil {
		remoteClient = newWebDAVRemoteAdapter(webdav.NewClient(webdav.ClientOptions{}))
	}
	bundle.remoteStorage = remoteClient

	storageCfgFn := func() config.ImageStorageConfig {
		if deps.Store == nil {
			return config.ParseImageStorageConfig(nil)
		}
		return deps.Store.ImageStorageConfig()
	}

	gallery := deps.Opts.Media
	galleryTags := deps.Opts.GalleryTags
	if gallery == nil {
		sqlCatalog, err := media.NewSQLCatalog(deps.SQLStore)
		if err != nil {
			bundle.closePartial()
			return nil, fmt.Errorf("app: init sql gallery catalog: %w", err)
		}
		sqlTagStore, err := media.NewSQLTagStore(deps.SQLStore)
		if err != nil {
			bundle.closePartial()
			return nil, fmt.Errorf("app: init sql gallery tags: %w", err)
		}
		bundle.sqlCatalog = sqlCatalog

		localBlobs, blobErr := media.NewLocalBlobStore(imagesDir)
		if blobErr != nil {
			bundle.closePartial()
			return nil, fmt.Errorf("app: init local image blob store: %w", blobErr)
		}
		stagingBlobs, stgErr := media.NewLocalBlobStore(stagingDir)
		if stgErr != nil {
			bundle.closePartial()
			return nil, fmt.Errorf("app: init private staging blob store: %w", stgErr)
		}
		thumbBlobs, tbErr := media.NewLocalBlobStore(thumbDir)
		if tbErr != nil {
			bundle.closePartial()
			return nil, fmt.Errorf("app: init thumbnail blob store: %w", tbErr)
		}
		thumbCache, tcErr := media.NewThumbnailCache(thumbDir, media.ThumbnailCacheOptions{
			Now: deps.Opts.MediaNow,
		})
		if tcErr != nil {
			bundle.closePartial()
			return nil, fmt.Errorf("app: init thumbnail cache: %w", tcErr)
		}

		replicaMgr, rmErr := media.NewReplicaManager(media.ReplicaManagerConfig{
			SQLStore:      deps.SQLStore,
			Catalog:       sqlCatalog,
			Blobs:         localBlobs,
			Staging:       stagingBlobs,
			Thumbnails:    thumbCache,
			Remote:        remoteClient,
			StorageConfig: storageCfgFn,
			Now:           deps.Opts.MediaNow,
		})
		if rmErr != nil {
			bundle.closePartial()
			return nil, fmt.Errorf("app: init media replica manager: %w", rmErr)
		}
		bundle.replicaMgr = replicaMgr

		syncWorker, swErr := media.NewMediaSyncWorker(media.MediaSyncWorkerConfig{
			SQLStore:      deps.SQLStore,
			Catalog:       sqlCatalog,
			Blobs:         localBlobs,
			Staging:       stagingBlobs,
			Remote:        remoteClient,
			StorageConfig: storageCfgFn,
			PollInterval:  deps.Opts.MediaSyncPollInterval,
			Now:           deps.Opts.MediaNow,
			NodeBindMu:    replicaMgr.NodeBindRWMutex(),
		})
		if swErr != nil {
			bundle.closePartial()
			return nil, fmt.Errorf("app: init media sync worker: %w", swErr)
		}
		replicaMgr.SetNotifySync(syncWorker.Notify)
		bundle.syncWorker = syncWorker

		retentionRunner, rrErr := media.NewRetentionRunner(media.RetentionRunnerConfig{
			SQLStore:       deps.SQLStore,
			Blobs:          localBlobs,
			Staging:        stagingBlobs,
			ThumbnailsRoot: thumbDir,
			Thumbnails:     thumbCache,
			Remote:         remoteClient,
			StorageConfig:  storageCfgFn,
			Now:            deps.Opts.MediaNow,
			ExternalEpoch:  syncWorker.Epoch,
		})
		if rrErr != nil {
			bundle.closePartial()
			return nil, fmt.Errorf("app: init media retention runner: %w", rrErr)
		}
		bundle.retentionRunner = retentionRunner

		gallery = &media.Gallery{
			Catalog:    sqlCatalog,
			Tags:       sqlTagStore,
			Blobs:      localBlobs,
			Thumbnails: thumbBlobs,
			Replicas:   replicaMgr,
		}
		if galleryTags == nil {
			tagDomain, err := media.NewSQLGalleryTagDomain(deps.SQLStore)
			if err != nil {
				if !blocked {
					bundle.closePartial()
					return nil, fmt.Errorf("app: init sql gallery tag domain: %w", err)
				}
			} else {
				bundle.sqlGalleryTags = tagDomain
				galleryTags = tagDomain
			}
		}
		if !blocked {
			if _, _, err := sqlCatalog.ReconcileLocalBlobsFast(ctx, localBlobs); err != nil {
				bundle.closePartial()
				return nil, fmt.Errorf("app: reconcile local gallery blobs: %w", err)
			}
			if _, _, err := sqlCatalog.ReconcileStagingBlobsFast(ctx, stagingBlobs); err != nil {
				bundle.closePartial()
				return nil, fmt.Errorf("app: reconcile staging gallery blobs: %w", err)
			}
			syncWorker.Start(context.Background())
			retentionRunner.Start(context.Background())
			deps.SQLStore.MarkDomainReady(storage.DomainGallery)
		} else {
			_ = syncWorker.PauseAndDrain(ctx)
			_ = retentionRunner.PauseAndDrain(ctx)
		}
	} else if !blocked {
		deps.SQLStore.MarkDomainReady(storage.DomainGallery)
	}
	bundle.gallery = gallery
	bundle.galleryTags = galleryTags

	// 7. 代理、凭据续期、探活与图片执行服务（共享 SQLStore，提交前后短事务，绝不在上游生成期间占连接）。
	proxyResolver := proxy.NewResolver(deps.ProxyRegistry, nil)
	tokenRefresher := wireTokenRefresher(deps.Opts, deps.Transport, deps.Store, proxyResolver, deps.AccountPool, accountsRepo)
	probeRefresher := wireProbeRefresher(deps.Opts, deps.Transport, deps.Store, proxyResolver, tokenRefresher, deps.AccountPool, accountsRepo)
	bundle.tokenRefresher = tokenRefresher
	bundle.probeRefresher = probeRefresher

	// 7.1 C02 统一管理操作持久化仓库与有界公平并行账号作业引擎（启动即标记历史未终态为 interrupted/unknown，绝不自动重放）。
	opsStore := ops.NewStore(deps.SQLStore)
	accountJobs := wireSQLAccountJobEngine(deps, opsStore, accountsDomain, accountsRepo, accountGroups, tokenRefresher, probeRefresher)
	bundle.opsStore = opsStore
	bundle.accountJobs = accountJobs
	if !blocked {
		if startErr := accountJobs.Start(ctx); startErr != nil {
			bundle.closePartial()
			return nil, fmt.Errorf("app: start account job engine: %w", startErr)
		}
	} else {
		if _, markErr := opsStore.MarkInterruptedOperations(ctx, "process_interrupted"); markErr != nil && deps.Logger != nil {
			deps.Logger.Warning(map[string]any{
				"event": "blocked_startup_mark_interrupted_failed",
				"error": ops.SanitizeText(markErr.Error(), 300),
			})
		}
		_ = accountJobs.PauseAndDrain(ctx)
	}

	sqlExecStore, execErr := media.NewSQLExecutionStore(deps.SQLStore)
	if execErr != nil {
		bundle.closePartial()
		return nil, fmt.Errorf("app: init sql execution store: %w", execErr)
	}
	bundle.sqlExecStore = sqlExecStore

	imageService, wiredChannels, providers, imgErr := wireSQLImageService(
		ctx,
		deps.Opts,
		deps.Transport,
		tokenRefresher,
		deps.Store,
		deps.Registry,
		deps.AccountPool,
		proxyResolver,
		deps.SnapshotCoord,
		deps.Cooldown,
		deps.Circuit,
		deps.Budget,
		gallery,
		usageRepo,
		logsRepo,
		sqlExecStore,
		!blocked,
	)
	if imgErr != nil {
		bundle.closePartial()
		return nil, fmt.Errorf("app: init sql image service: %w", imgErr)
	}
	bundle.imageService = imageService
	bundle.wiredChannels = wiredChannels

	nodeDisabledChecker := func(nodeID string) bool {
		id := strings.TrimSpace(nodeID)
		if id == "" {
			return false
		}
		cfg := storageCfgFn()
		node, ok := cfg.NodeByID(id)
		if !ok {
			return true
		}
		return !node.Enabled
	}
	sqlTaskReader, trErr := media.NewSQLImageTaskReader(deps.SQLStore, media.ImageTaskReaderOptions{
		NodeDisabledChecker: nodeDisabledChecker,
		Clock:               deps.Opts.MediaNow,
	})
	if trErr != nil {
		bundle.closePartial()
		return nil, fmt.Errorf("app: init sql image task reader: %w", trErr)
	}
	bundle.imageTasks = sqlTaskReader
	bundle.resolutionTokens = media.NewResolutionTokenSigner()

	var recoveryWorker *media.ImageRecoveryWorker
	if imageService != nil {
		recoveryExec := deps.Opts.ImageRecoveryExecutor
		if recoveryExec == nil && len(providers) > 0 {
			recoveryExec = NewProviderMapRecoveryExecutor(providers, deps.Store)
		}
		workerLogger := func(format string, args ...any) {
			if deps.Logger != nil {
				deps.Logger.Warning(map[string]any{
					"event":   "image_recovery_worker",
					"message": fmt.Sprintf(format, args...),
				})
			}
		}
		rw, rwErr := media.NewImageRecoveryWorker(media.ImageRecoveryWorkerConfig{
			ImageService:     imageService,
			Ledger:           sqlExecStore,
			Upstream:         recoveryExec,
			Pool:             deps.AccountPool,
			ProxyResolver:    proxyResolver,
			Cooldown:         deps.Cooldown,
			RateBudget:       deps.Budget,
			MaintenanceCheck: deps.SQLStore.IsMaintenance,
			MaintenanceEpoch: deps.SQLStore.MaintenanceEpoch,
			InitialBackoff:   deps.Opts.ImageRecoveryInitialBackoff,
			TickInterval:     deps.Opts.ImageRecoveryTickInterval,
			SweepInterval:    deps.Opts.ImageRecoverySweepInterval,
			Now:              deps.Opts.MediaNow,
			Logger:           workerLogger,
		})
		if rwErr != nil {
			bundle.closePartial()
			return nil, fmt.Errorf("app: init image recovery worker: %w", rwErr)
		}
		imageService.SetLocalRepairNotifier(rw.NotifyLocalRepair)
		recoveryWorker = rw
	}
	bundle.recoveryWorker = recoveryWorker

	if !blocked && imageService != nil {
		deps.SQLStore.MarkDomainReady(storage.DomainImageTasks)
		if recoveryWorker != nil {
			recoveryWorker.Start(context.Background())
		}
	} else if recoveryWorker != nil {
		_ = recoveryWorker.PauseAndDrain(ctx)
	}

	// 8. jovemage-v3 逻辑备份与跨库/原地覆盖恢复控制器（即使启动被 pending_restore 阻断也装配以便管理员恢复安全快照）。
	ctrl := &sqlLogicBackupController{
		store:           deps.SQLStore,
		configStore:     deps.Store,
		dataDir:         deps.DataDir,
		backupDir:       backupDir,
		imagesDir:       imagesDir,
		stagingDir:      stagingDir,
		proxyRegistry:   deps.ProxyRegistry,
		snapshotCoord:   deps.SnapshotCoord,
		accountsDomain:  bundle.accountsDomain,
		keyRepo:         bundle.keyRepo,
		ipPolicyStore:   bundle.ipPolicyStore,
		usageDomain:     bundle.usageDomain,
		logsDomain:      bundle.logsDomain,
		callRecords:     bundle.callRecords,
		callStats:       bundle.callStats,
		calls:           deps.Calls,
		sqlCatalog:      bundle.sqlCatalog,
		gallery:         bundle.gallery,
		syncWorker:      bundle.syncWorker,
		retentionRunner: bundle.retentionRunner,
		recoveryWorker:  bundle.recoveryWorker,
		accountJobs:     bundle.accountJobs,
		sqlGalleryTags:  bundle.sqlGalleryTags,
		sqlExecStore:    bundle.sqlExecStore,
		imageService:    bundle.imageService,
		onProxiesSync:   deps.OnProxiesSync,
	}
	bundle.logicBackup = ctrl
	if !blocked {
		deps.SQLStore.MarkDomainReady(storage.DomainBackup)
	}

	return bundle, nil
}

func wireSQLImageService(
	ctx context.Context,
	opts Options,
	transportLayer transport.Transport,
	tokenRefresher *accounts.TokenRefresher,
	store *config.Store,
	registry *channels.Registry,
	accountPool *accounts.Pool,
	proxyResolver *proxy.Resolver,
	snapshotCoord *backup.SnapshotCoordinator,
	cooldown *policy.CooldownTracker,
	circuit *policy.CircuitBreaker,
	budget *policy.RateBudget,
	gallery *media.Gallery,
	usageRepo usage.UsageRepository,
	logsRepo logs.LogRepository,
	sqlExecStore *media.SQLExecutionStore,
	runRecover bool,
) (*media.ImageService, map[string]bool, map[string]channels.ImageProvider, error) {
	wired := opts.WiredChannels
	providers := opts.ImageProviders
	if opts.ImageExecutor == nil && providers == nil {
		providers = defaultChannelImageProviders(transportLayer, store)
	}
	if opts.ImageService != nil {
		if runRecover {
			if _, err := opts.ImageService.RecoverOnStartup(ctx); err != nil {
				return nil, nil, nil, err
			}
		}
		return opts.ImageService, wired, providers, nil
	}
	if opts.ImageExecutor == nil && wired == nil {
		wired = WiredChannelsFromProviders(providers)
	}
	if gallery == nil || gallery.Blobs == nil || gallery.Catalog == nil || accountPool == nil {
		return nil, wired, providers, nil
	}

	executor := opts.ImageExecutor
	if executor == nil {
		executor = NewProviderMapExecutorWithRefresher(providers, tokenRefresher)
	}

	var callAppender logs.CallAppender
	if appender, ok := logsRepo.(logs.CallAppender); ok {
		callAppender = appender
	}

	svc, err := media.NewImageService(media.ImageServiceConfig{
		ExecutionLedger:     sqlExecStore,
		ResolveModel:        NewRegistryModelResolver(registry, store, wired),
		Executor:            executor,
		Pool:                accountPool,
		ProxyResolver:       proxyResolver,
		SnapshotCoordinator: snapshotCoord,
		Cooldown:            cooldown,
		Circuit:             circuit,
		Budget:              budget,
		Gallery:             *gallery,
		ReplicaManager:      gallery.Replicas,
		UsageRepo:           usageRepo,
		CallLogs:            callAppender,
		Now:                 opts.MediaNow,
		DailyLimitProvider: func() int {
			if store == nil {
				return 0
			}
			return store.ChatGPTAccountDailyLimit()
		},
	})
	if err != nil {
		return nil, nil, nil, err
	}
	if runRecover {
		if _, err := svc.RecoverOnStartup(ctx); err != nil {
			return nil, nil, nil, err
		}
	}
	return svc, wired, providers, nil
}

// sqlLogicBackupController 实现 httpapi.LogicBackupController，连接 SQLStore、ConfigStore 与各业务域重载钩子。
type sqlLogicBackupController struct {
	mu              sync.RWMutex
	store           *storage.SQLStore
	configStore     *config.Store
	dataDir         string
	backupDir       string
	imagesDir       string
	stagingDir      string
	proxyRegistry   *proxy.GroupRegistry
	snapshotCoord   *backup.SnapshotCoordinator
	accountsDomain  *accounts.SQLAccountsDomain
	keyRepo         *auth.SQLKeyRepository
	ipPolicyStore   *auth.SQLIPPolicyStore
	usageDomain     *usage.SQLUsageDomain
	logsDomain      *logs.SQLLogsDomain
	callRecords     *logs.SQLCallRecordsDomain
	callStats       *logs.CallStatsEngine
	calls           *observability.CallRecorder
	sqlCatalog      *media.SQLCatalog
	gallery         *media.Gallery
	syncWorker      *media.MediaSyncWorker
	retentionRunner *media.RetentionRunner
	recoveryWorker  *media.ImageRecoveryWorker
	accountJobs     *ops.AccountJobEngine
	sqlGalleryTags  *media.SQLGalleryTagDomain
	sqlExecStore    *media.SQLExecutionStore
	imageService    *media.ImageService
	onProxiesSync   func([]string)
}

func (c *sqlLogicBackupController) SetOnProxiesSync(fn func([]string)) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.onProxiesSync = fn
	c.mu.Unlock()
}

func (c *sqlLogicBackupController) BackupDir() string {
	if c == nil {
		return ""
	}
	return c.backupDir
}

func (c *sqlLogicBackupController) appVersion() string {
	if c == nil || c.configStore == nil {
		return "0.0.0"
	}
	return c.configStore.Version()
}

func (c *sqlLogicBackupController) List(_ context.Context) ([]backup.LogicBackupSummary, error) {
	if c == nil {
		return nil, errors.New("backup controller not initialized")
	}
	return backup.ListLogicBackups(c.backupDir)
}

func (c *sqlLogicBackupController) Create(ctx context.Context, includeImages bool, passphrase string) (backup.LogicBackupSummary, error) {
	if c == nil {
		return backup.LogicBackupSummary{}, errors.New("backup controller not initialized")
	}
	return backup.CreateLogicBackup(ctx, backup.LogicCreateOptions{
		Store:         c.store,
		ConfigStore:   c.configStore,
		BackupDir:     c.backupDir,
		ImagesDir:     c.imagesDir,
		StagingDir:    c.stagingDir,
		AppVersion:    c.appVersion(),
		IncludeImages: includeImages,
		Passphrase:    passphrase,
		Coordinator:   c.snapshotCoord,
		Hooks: backup.LogicCreateHooks{
			PauseMediaWorkers:  c.pauseMediaWorkers,
			ResumeMediaWorkers: c.resumeMediaWorkers,
		},
	})
}

func (c *sqlLogicBackupController) ResolveDownloadPath(idOrFileName string) (string, string, error) {
	if c == nil {
		return "", "", errors.New("backup controller not initialized")
	}
	return backup.ResolveLogicArchivePath(c.backupDir, idOrFileName)
}

func (c *sqlLogicBackupController) SaveUploaded(ctx context.Context, r io.Reader, _ string, maxBytes int64) (backup.LogicBackupSummary, error) {
	if c == nil {
		return backup.LogicBackupSummary{}, errors.New("backup controller not initialized")
	}
	if err := os.MkdirAll(c.backupDir, sqlPrivateDirPerm); err != nil {
		return backup.LogicBackupSummary{}, err
	}
	stagedPath, archiveSHA, sizeBytes, cleanup, err := backup.SaveUploadedLogicArchive(ctx, c.backupDir, r, maxBytes)
	if err != nil {
		return backup.LogicBackupSummary{}, err
	}
	defer cleanup()

	header := make([]byte, len(ageArchivePrefix))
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
	encrypted := bytes.HasPrefix(head, ageArchivePrefix)
	isZip := bytes.HasPrefix(head, zipArchivePrefix)
	if !encrypted && !isZip {
		return backup.LogicBackupSummary{}, fmt.Errorf("%w: uploaded file is neither a ZIP nor an age-encrypted archive", backup.ErrIncompatibleFormat)
	}
	// N3：对明文 ZIP 先校验 manifest.json 的 format_version == jovemage-v3，拒绝任意非逻辑备份 ZIP 残留磁盘。
	if isZip && !encrypted {
		if err := validatePlainLogicZipManifest(stagedPath); err != nil {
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

	if err := moveFileRestricted(stagedPath, dstPath, sqlPrivateFilePerm); err != nil {
		return backup.LogicBackupSummary{}, err
	}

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

func (c *sqlLogicBackupController) Inspect(ctx context.Context, idOrFileName string, passphrase string) (*backup.LogicRestorePreview, error) {
	if c == nil {
		return nil, errors.New("backup controller not initialized")
	}
	fullPath, _, err := backup.ResolveLogicArchivePath(c.backupDir, idOrFileName)
	if err != nil {
		return nil, err
	}
	return backup.InspectLogicArchive(ctx, backup.LogicInspectOptions{
		ArchivePath:        fullPath,
		Passphrase:         passphrase,
		Store:              c.store,
		ExpectedAppVersion: c.appVersion(),
		StagingBaseDir:     c.dataDir,
	})
}

func (c *sqlLogicBackupController) Restore(ctx context.Context, req httpapi.LogicRestoreRequest) (backup.LogicRestoreResult, error) {
	if c == nil {
		return backup.LogicRestoreResult{}, errors.New("backup controller not initialized")
	}
	fullPath, _, err := backup.ResolveLogicArchivePath(c.backupDir, req.IDOrFileName)
	if err != nil {
		return backup.LogicRestoreResult{}, err
	}
	return backup.RestoreLogicArchive(ctx, backup.LogicRestoreOptions{
		ArchivePath:           fullPath,
		Passphrase:            req.Passphrase,
		Store:                 c.store,
		ConfigStore:           c.configStore,
		DataDir:               c.dataDir,
		BackupDir:             c.backupDir,
		ImagesDir:             c.imagesDir,
		StagingDir:            c.stagingDir,
		ExpectedAppVersion:    c.appVersion(),
		ConfirmOverwrite:      req.ConfirmOverwrite,
		ExpectedArchiveSHA256: req.ExpectedArchiveSHA256,
		ExpectedInstanceID:    req.ExpectedInstanceID,
		Coordinator:           c.snapshotCoord,
		Hooks: backup.LogicRestoreHooks{
			DrainInFlight:         c.drainInFlight,
			PauseMediaWorkers:     c.pauseMediaWorkers,
			ResumeMediaWorkers:    c.resumeMediaWorkers,
			PauseAndDrainLogs:     c.pauseAndDrainLogs,
			ResumeLogs:            c.resumeLogs,
			PauseCallStats:         c.pauseCallStats,
			ResumeCallStats:        c.resumeCallStats,
			PauseAndDrainAdminJobs:   c.pauseAndDrainAdminJobs,
			ResumeAdminJobs:          c.resumeAdminJobs,
			PauseAndDrainCallRecords: c.pauseAndDrainCallRecords,
			ResumeCallRecords:        c.resumeCallRecords,
			ApplyBusinessSettings:    c.applyBusinessSettings,
			ReconcileLocalBlobs:   c.reconcileLocalBlobs,
			ReloadAndVerify:       c.reloadAndVerify,
		},
	})
}

func (c *sqlLogicBackupController) pauseMediaWorkers(ctx context.Context) error {
	if c == nil {
		return nil
	}
	if c.recoveryWorker != nil {
		if err := c.recoveryWorker.PauseAndDrain(ctx); err != nil {
			return err
		}
	}
	if c.syncWorker != nil {
		if err := c.syncWorker.PauseAndDrain(ctx); err != nil {
			return err
		}
	}
	if c.retentionRunner != nil {
		if err := c.retentionRunner.PauseAndDrain(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (c *sqlLogicBackupController) resumeMediaWorkers(_ context.Context) error {
	if c == nil {
		return nil
	}
	if c.store != nil && c.store.IsMaintenance() {
		return nil
	}
	if c.syncWorker != nil {
		c.syncWorker.Start(context.Background())
		c.syncWorker.Resume()
	}
	if c.retentionRunner != nil {
		c.retentionRunner.Start(context.Background())
		c.retentionRunner.Resume()
	}
	if c.recoveryWorker != nil && (c.store == nil || c.store.IsDomainReady(storage.DomainImageTasks)) {
		c.recoveryWorker.Start(context.Background())
		c.recoveryWorker.Resume()
	}
	return nil
}

func (c *sqlLogicBackupController) drainInFlight(ctx context.Context) error {
	if c == nil || c.imageService == nil {
		return nil
	}
	if c.imageService.ActiveTaskCount() <= 0 {
		return nil
	}
	ticker := time.NewTicker(sqlDrainPollPeriod)
	defer ticker.Stop()
	for {
		if c.imageService.ActiveTaskCount() <= 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: active image tasks remaining=%d", backup.ErrDrainTimeout, c.imageService.ActiveTaskCount())
		case <-ticker.C:
		}
	}
}

func (c *sqlLogicBackupController) pauseAndDrainLogs(ctx context.Context) error {
	if c == nil || c.logsDomain == nil {
		return nil
	}
	return c.logsDomain.PauseAndDrain(ctx)
}

func (c *sqlLogicBackupController) resumeLogs(_ context.Context) error {
	if c == nil || c.logsDomain == nil {
		return nil
	}
	c.logsDomain.Resume()
	return nil
}

func (c *sqlLogicBackupController) pauseCallStats(ctx context.Context) error {
	if c == nil || c.callStats == nil {
		return nil
	}
	return c.callStats.PauseAndDrain(ctx)
}

func (c *sqlLogicBackupController) resumeCallStats(_ context.Context) error {
	if c == nil {
		return nil
	}
	if c.store != nil && c.store.IsMaintenance() {
		return nil
	}
	if c.callStats == nil {
		return nil
	}
	c.callStats.Start(context.Background())
	c.callStats.Resume()
	return nil
}

func (c *sqlLogicBackupController) pauseAndDrainAdminJobs(ctx context.Context) error {
	if c == nil || c.accountJobs == nil {
		return nil
	}
	return c.accountJobs.PauseAndDrain(ctx)
}

func (c *sqlLogicBackupController) resumeAdminJobs(_ context.Context) error {
	if c == nil || c.accountJobs == nil {
		return nil
	}
	if c.store != nil && c.store.IsMaintenance() {
		return nil
	}
	if err := c.accountJobs.Start(context.Background()); err != nil {
		return err
	}
	c.accountJobs.Resume()
	return nil
}

func (c *sqlLogicBackupController) pauseAndDrainCallRecords(ctx context.Context) error {
	if c == nil || c.callRecords == nil {
		return nil
	}
	return c.callRecords.PauseAndDrain(ctx)
}

func (c *sqlLogicBackupController) resumeCallRecords(_ context.Context) error {
	if c == nil || c.callRecords == nil {
		return nil
	}
	if c.store != nil && c.store.IsMaintenance() {
		return nil
	}
	c.callRecords.Resume()
	return nil
}

// wireSQLAccountJobEngine 将 C02 并行账号作业引擎接到真实 SQL 账号域、单飞续期器与精确单号探活器，
// 作用域解析复用 httpapi.ResolveAccountScope，确保预览、提交与 GET /api/accounts 列表零分叉。
func wireSQLAccountJobEngine(
	deps sqlWiringDeps,
	opsStore *ops.Store,
	accountsDomain *accounts.SQLAccountsDomain,
	accountsRepo accounts.AccountRepository,
	accountGroups accounts.AccountGroupRepository,
	tokenRefresher *accounts.TokenRefresher,
	probeRefresher *accounts.ProbeRefresher,
) *ops.AccountJobEngine {
	loadAccounts := func(ctx context.Context) ([]map[string]any, uint64, error) {
		if accountsDomain != nil {
			return accountsDomain.LoadRawAccountsWithGeneration(ctx)
		}
		if reader, ok := accountsRepo.(interface {
			LoadRawAccountsWithGeneration(context.Context) ([]map[string]any, uint64, error)
		}); ok && reader != nil {
			return reader.LoadRawAccountsWithGeneration(ctx)
		}
		if reader, ok := accountsRepo.(interface {
			LoadRawAccounts(context.Context) ([]map[string]any, error)
		}); ok && reader != nil {
			items, err := reader.LoadRawAccounts(ctx)
			if err != nil {
				return nil, 0, err
			}
			return items, accountsRepo.Generation(), nil
		}
		if deps.SQLStore != nil {
			var gen uint64
			if accountsRepo != nil {
				gen = accountsRepo.Generation()
			}
			return deps.SQLStore.LoadAccounts(), gen, nil
		}
		return nil, 0, ops.ErrStoreUnavailable
	}

	var probeFor func(accounts.AccountSnapshot) (channels.QuotaProbe, bool)
	if probeRefresher != nil {
		probeFor = probeRefresher.ProbeFor
	}
	var refresherFor func(accounts.AccountSnapshot) (channels.CredentialRefresher, bool)
	if tokenRefresher != nil {
		refresherFor = tokenRefresher.RefresherFor
	}

	return ops.NewAccountJobEngine(ops.AccountJobEngineConfig{
		Store: opsStore,
		ResolveScope: func(ctx context.Context, scope ops.AccountScope) (ops.ResolvedScope, error) {
			return httpapi.ResolveAccountScope(ctx, httpapi.AccountScopeResolverDeps{
				Registry:     deps.Registry,
				Pool:         deps.AccountPool,
				LoadAccounts: loadAccounts,
				ProbeFor:     probeFor,
				RefresherFor: refresherFor,
			}, scope)
		},
		ValidateGroup: func(ctx context.Context, groupID string) error {
			trimmed := strings.TrimSpace(groupID)
			if trimmed == "" || trimmed == "__ungrouped__" {
				return nil
			}
			want := proxy.SlugID(proxy.StripPrefix(trimmed, "group:"))
			if want == "" {
				return fmt.Errorf("invalid account group %q", groupID)
			}
			var rawGroups []map[string]any
			if accountsDomain != nil {
				groups, err := accountsDomain.LoadAccountGroups(ctx)
				if err != nil {
					return err
				}
				rawGroups = groups
			} else if reader, ok := accountGroups.(interface {
				LoadAccountGroups(context.Context) ([]map[string]any, error)
			}); ok && reader != nil {
				groups, err := reader.LoadAccountGroups(ctx)
				if err != nil {
					return err
				}
				rawGroups = groups
			} else if deps.Store != nil {
				rawGroups = deps.Store.AccountGroups()
			}
			for _, g := range rawGroups {
				if g == nil {
					continue
				}
				if proxy.SlugID(strings.TrimSpace(fmt.Sprint(g["id"]))) == want {
					return nil
				}
			}
			return fmt.Errorf("account group %q not found", groupID)
		},
		ProbeAccount: func(ctx context.Context, accountID string) (accounts.SingleProbeOutcome, error) {
			if probeRefresher == nil {
				return accounts.SingleProbeOutcome{
					Identity:   accountID,
					Status:     ops.ItemStatusFailed,
					Result:     "failed",
					ReasonCode: "probe_unavailable",
					Message:    "probe refresher is not configured",
				}, nil
			}
			return probeRefresher.ProbeSingleByIdentity(ctx, accountID)
		},
		RefreshAccount: func(ctx context.Context, accountID string) (ops.AccountActionOutcome, error) {
			if tokenRefresher == nil {
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusFailed,
					ReasonCode: "refresh_unavailable",
					Message:    "token refresher is not configured",
				}, nil
			}
			res, err := tokenRefresher.RefreshAccountByStrictID(ctx, accountID)
			if err != nil {
				if errors.Is(err, context.Canceled) && ctx.Err() != nil {
					return ops.AccountActionOutcome{}, err
				}
				var notFound *accounts.NotFoundError
				if errors.As(err, &notFound) {
					return ops.AccountActionOutcome{
						Status:     ops.ItemStatusSkipped,
						ReasonCode: "account_not_found",
						Message:    "account not found",
					}, nil
				}
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusFailed,
					ReasonCode: "refresh_error",
					Message:    ops.SanitizeText(err.Error(), 512),
				}, nil
			}
			switch res.Outcome {
			case accounts.RefreshOutcomeUpdated:
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusSucceeded,
					ReasonCode: "updated",
					Result: map[string]any{
						"outcome":    string(res.Outcome),
						"shared":     res.Shared,
						"generation": res.Generation,
					},
				}, nil
			case accounts.RefreshOutcomeSkipped:
				reasonCode := "refresh_skipped"
				lowerReason := strings.ToLower(strings.TrimSpace(res.Reason))
				switch {
				case strings.Contains(lowerReason, "disabled"):
					reasonCode = "account_disabled"
				case strings.Contains(lowerReason, "refresh_token"):
					reasonCode = "missing_refresh_token"
				case strings.Contains(lowerReason, "not require") || strings.Contains(lowerReason, "no credential refresher"):
					reasonCode = "refresh_unsupported"
				}
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusSkipped,
					ReasonCode: reasonCode,
					Message:    ops.SanitizeText(res.Reason, 512),
					Result: map[string]any{
						"outcome": string(res.Outcome),
					},
				}, nil
			case accounts.RefreshOutcomeConflict:
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusFailed,
					ReasonCode: "stale_credential_conflict",
					Message:    ops.SanitizeText(res.Reason, 512),
					Result:     map[string]any{"outcome": string(res.Outcome)},
				}, nil
			case accounts.RefreshOutcomeInvalidated:
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusFailed,
					ReasonCode: "credential_invalidated",
					Message:    ops.SanitizeText(res.Reason, 512),
					Result:     map[string]any{"outcome": string(res.Outcome)},
				}, nil
			default:
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusFailed,
					ReasonCode: "refresh_temporary_error",
					Message:    ops.SanitizeText(res.Reason, 512),
					Result:     map[string]any{"outcome": string(res.Outcome)},
				}, nil
			}
		},
		SetAccountEnabled: func(ctx context.Context, accountID string, enabled bool) (ops.AccountActionOutcome, error) {
			if accountsRepo == nil {
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusFailed,
					ReasonCode: "accounts_repo_unavailable",
					Message:    "accounts repository is not configured",
				}, nil
			}
			action := "disable"
			alreadyCode := "already_disabled"
			if enabled {
				action = "enable"
				alreadyCode = "already_enabled"
			}
			res, err := accountsRepo.BatchUpdate(ctx, accounts.AccountBatchUpdateInput{
				AccountIDs:    []string{accountID},
				HasAccountIDs: true,
				Action:        action,
			}, accounts.WriteMeta{}, accounts.Actor{ID: "admin-job"})
			if err != nil {
				if errors.Is(err, context.Canceled) && ctx.Err() != nil {
					return ops.AccountActionOutcome{}, err
				}
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusFailed,
					ReasonCode: action + "_error",
					Message:    ops.SanitizeText(err.Error(), 512),
				}, nil
			}
			if res.Updated == 0 {
				if len(res.Errors) > 0 {
					return ops.AccountActionOutcome{
						Status:     ops.ItemStatusSkipped,
						ReasonCode: "account_not_found",
						Message:    "account not found",
					}, nil
				}
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusSkipped,
					ReasonCode: alreadyCode,
					Result:     map[string]any{"updated": 0, "generation": res.Generation},
				}, nil
			}
			return ops.AccountActionOutcome{
				Status: ops.ItemStatusSucceeded,
				Result: map[string]any{"updated": res.Updated, "generation": res.Generation},
			}, nil
		},
		BindAccountGroup: func(ctx context.Context, accountID string, groupID string) (ops.AccountActionOutcome, error) {
			if accountGroups == nil {
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusFailed,
					ReasonCode: "account_groups_unavailable",
					Message:    "account groups repository is not configured",
				}, nil
			}
			res, err := accountGroups.Bind(ctx, accounts.AccountGroupBind{
				AccountIDs:    []string{accountID},
				HasAccountIDs: true,
				GroupID:       groupID,
			}, accounts.WriteMeta{}, accounts.Actor{ID: "admin-job"})
			if err != nil {
				if errors.Is(err, context.Canceled) && ctx.Err() != nil {
					return ops.AccountActionOutcome{}, err
				}
				var notFound *accounts.NotFoundError
				if errors.As(err, &notFound) {
					return ops.AccountActionOutcome{
						Status:     ops.ItemStatusFailed,
						ReasonCode: "group_not_found",
						Message:    ops.SanitizeText(notFound.Message, 512),
					}, nil
				}
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusFailed,
					ReasonCode: "group_error",
					Message:    ops.SanitizeText(err.Error(), 512),
				}, nil
			}
			if res.Updated == 0 {
				if len(res.Errors) > 0 {
					return ops.AccountActionOutcome{
						Status:     ops.ItemStatusSkipped,
						ReasonCode: "account_not_found",
						Message:    "account not found",
					}, nil
				}
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusSkipped,
					ReasonCode: "already_in_group",
					Result:     map[string]any{"updated": 0, "group_id": res.GroupID, "generation": res.Generation},
				}, nil
			}
			return ops.AccountActionOutcome{
				Status: ops.ItemStatusSucceeded,
				Result: map[string]any{"updated": res.Updated, "group_id": res.GroupID, "generation": res.Generation},
			}, nil
		},
		DeleteAccount: func(ctx context.Context, accountID string) (ops.AccountActionOutcome, error) {
			if accountsRepo == nil {
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusFailed,
					ReasonCode: "accounts_repo_unavailable",
					Message:    "accounts repository is not configured",
				}, nil
			}
			res, err := accountsRepo.Delete(ctx, accounts.AccountDeleteInput{
				AccountIDs:    []string{accountID},
				HasAccountIDs: true,
			}, accounts.WriteMeta{}, accounts.Actor{ID: "admin-job"})
			if err != nil {
				if errors.Is(err, context.Canceled) && ctx.Err() != nil {
					return ops.AccountActionOutcome{}, err
				}
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusFailed,
					ReasonCode: "delete_error",
					Message:    ops.SanitizeText(err.Error(), 512),
				}, nil
			}
			if res.Removed == 0 {
				return ops.AccountActionOutcome{
					Status:     ops.ItemStatusSkipped,
					ReasonCode: "account_not_found",
					Message:    "account already deleted or not found",
				}, nil
			}
			return ops.AccountActionOutcome{
				Status: ops.ItemStatusSucceeded,
				Result: map[string]any{"removed": res.Removed, "generation": res.Generation},
			}, nil
		},
	})
}

func (c *sqlLogicBackupController) applyBusinessSettings(ctx context.Context, settings map[string]any) error {
	if c == nil || c.configStore == nil {
		return nil
	}
	return c.configStore.ApplyBusinessSettingsPatch(ctx, settings)
}

func (c *sqlLogicBackupController) reconcileLocalBlobs(ctx context.Context) (int, int, error) {
	if c == nil || c.sqlCatalog == nil || c.gallery == nil || c.gallery.Blobs == nil {
		return 0, 0, nil
	}
	avail, miss, err := c.sqlCatalog.ReconcileLocalBlobs(ctx, c.gallery.Blobs)
	if err != nil {
		return avail, miss, err
	}
	if c.gallery.Replicas != nil && c.gallery.Replicas.Staging() != nil {
		if _, _, stgErr := c.sqlCatalog.ReconcileStagingBlobs(ctx, c.gallery.Replicas.Staging()); stgErr != nil {
			return avail, miss, stgErr
		}
	}
	return avail, miss, nil
}

func (c *sqlLogicBackupController) reloadAndVerify(ctx context.Context) error {
	if c == nil {
		return nil
	}
	// 1. 刷新代理配置注册表（后续 SyncPoolFromDB 将同步 SQL 账号分组绑定）。
	if c.proxyRegistry != nil && c.configStore != nil {
		c.proxyRegistry.ReloadFromConfig(c.configStore.Raw())
	}
	// 2. 刷新账号池与账号组运行态缓存。
	if c.accountsDomain != nil {
		if err := c.accountsDomain.SyncPoolFromDB(ctx); err != nil {
			return fmt.Errorf("reload accounts pool: %w", err)
		}
	}
	// 3. 刷新应用 API Key 无锁快照。
	if c.keyRepo != nil {
		if err := c.keyRepo.Reload(ctx); err != nil {
			return fmt.Errorf("reload auth keys: %w", err)
		}
	}
	// 4. 刷新双层 IP 黑白名单与可信代理解析器。
	if c.ipPolicyStore != nil {
		if err := c.ipPolicyStore.Reload(ctx); err != nil {
			return fmt.Errorf("reload ip policy: %w", err)
		}
		if proxies, err := c.ipPolicyStore.CachedTrustedProxies(); err == nil {
			c.mu.RLock()
			syncFn := c.onProxiesSync
			c.mu.RUnlock()
			if syncFn != nil {
				syncFn(proxies)
			}
		}
	}
	// 5. 刷新用量、图库标签与日志 generation/幂等缓存。
	if c.usageDomain != nil {
		if err := c.usageDomain.Reload(ctx); err != nil {
			return fmt.Errorf("reload usage domain: %w", err)
		}
	}
	if c.sqlGalleryTags != nil {
		if err := c.sqlGalleryTags.Reload(ctx); err != nil {
			return fmt.Errorf("reload gallery tags: %w", err)
		}
	}
	if c.logsDomain != nil {
		if err := c.logsDomain.Reload(ctx); err != nil {
			return fmt.Errorf("reload logs domain: %w", err)
		}
	}
	if c.callRecords != nil {
		if err := c.callRecords.ReloadGeneration(ctx); err != nil {
			return fmt.Errorf("reload call records generation: %w", err)
		}
	}
	// 6. 刷新任务账本并执行启动级安全对账（Q5 防重阻止重复结算与重提）。
	if c.sqlExecStore != nil {
		if _, err := c.sqlExecStore.Reload(ctx); err != nil {
			return fmt.Errorf("reload execution store: %w", err)
		}
	}
	if c.imageService != nil {
		if _, err := c.imageService.RecoverOnStartup(ctx); err != nil {
			return fmt.Errorf("recover image tasks after restore: %w", err)
		}
	}
	// 7. 全部域核验通过，确认 8 域就绪（包括从 rollback_failed 恢复安全快照的场景），并重置进程内实时监控窗口。
	if c.calls != nil {
		c.calls.Reset()
	}
	if c.store != nil {
		c.store.SetReadyDomains(storage.AllBusinessDomains...)
	}
	return nil
}

func validatePlainLogicZipManifest(zipPath string) error {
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
		var header struct {
			FormatVersion string `json:"format_version"`
		}
		if err := json.Unmarshal(raw, &header); err != nil {
			return fmt.Errorf("%w: invalid manifest.json", backup.ErrIntegrityCheck)
		}
		if strings.TrimSpace(header.FormatVersion) != backup.LogicFormatVersion {
			return fmt.Errorf("%w: unsupported format_version %q", backup.ErrIncompatibleFormat, header.FormatVersion)
		}
		return nil
	}
	return fmt.Errorf("%w: uploaded zip is missing manifest.json", backup.ErrIncompatibleFormat)
}

func moveFileRestricted(src, dst string, perm os.FileMode) error {
	if err := os.Rename(src, dst); err == nil {
		_ = os.Chmod(dst, perm)
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(dst)
		if copyErr != nil {
			return copyErr
		}
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}
	_ = os.Chmod(dst, perm)
	_ = os.Remove(src)
	return nil
}

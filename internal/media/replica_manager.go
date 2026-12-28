package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
)

const (
	defaultSyncMaxAttempts          = 8
	defaultReplicaDBTimeout         = 10 * time.Second
	DefaultRemoteMaxReadConcurrency = 16
)

// ReplicaManagerConfig 配置 P4 统一图片副本管理器（local / both / webdav 三模式写入、
// 授权读取回落、私有暂存隔离、私有缩略图按需生成与 Q3 节点引用校验）。
type ReplicaManagerConfig struct {
	SQLStore                 *storage.SQLStore
	Catalog                  Catalog
	Blobs                    BlobStore
	Staging                  BlobStore
	Thumbnails               *ThumbnailCache
	Remote                   RemoteStorageClient
	StorageConfig            ImageStorageConfigProvider
	UploadTimeout            time.Duration
	ReadTimeout              time.Duration
	MaxReadBytes             int64
	MaxRemoteReadConcurrency int
	MaxSyncAttempts          int
	NotifySync               func()
	Now                      func() time.Time
	NewJobID                 func() string
}

// ReplicaManager 是 P4 媒体核心副本协调器，供 ImageService 与受保护 HTTP 读图/设置路径共用。
type ReplicaManager struct {
	sqlStore        *storage.SQLStore
	catalog         Catalog
	blobs           BlobStore
	staging         BlobStore
	thumbnails      *ThumbnailCache
	remote          RemoteStorageClient
	storageConfigFn ImageStorageConfigProvider
	uploadTimeout   time.Duration
	readTimeout     time.Duration
	maxReadBytes    int64
	remoteReadSem   chan struct{}
	maxSyncAttempts int
	now             func() time.Time
	newJobID        func() string

	notifyMu   sync.RWMutex
	notifySync func()

	// nodeBindMu 协调 WebDAV 节点删除/改址（写锁）与新图/历史同步绑定写库（读锁），
	// 防止节点引用校验与新记录落库之间的 TOCTOU；绝不在锁内执行网络或磁盘 I/O。
	nodeBindMu sync.RWMutex
}

// SaveReplicaInput 是单张已通过格式与尺寸校验的图片落盘入参。
type SaveReplicaInput struct {
	Meta        MediaMetadata
	Payload     []byte
	ContentType string
	SHA256      string
}

// SaveReplicaResult 汇总单张图片的副本落盘结果。
type SaveReplicaResult struct {
	Meta            MediaMetadata
	Mode            string
	NodeID          string
	SyncJobEnqueued bool
	Staged          bool
}

// ReadOriginalResult 表示经鉴权与归属核验后读取到的原图字节及其实际来源。
type ReadOriginalResult struct {
	Bytes       []byte
	ContentType string
	ModTime     time.Time
	Source      string // "local" | "staging" | "webdav"
	Meta        MediaMetadata
}

// NodeReferenceCount 汇总单个 WebDAV 节点当前在图库与补传队列中的活跃引用数（Q3）。
type NodeReferenceCount struct {
	NodeID         string `json:"node_id"`
	GalleryItems   int64  `json:"gallery_items"`
	ActiveSyncJobs int64  `json:"active_sync_jobs"`
	HasReferences  bool   `json:"has_references"`
}

// NewReplicaManager 校验目录隔离边界与核心依赖，构造 *ReplicaManager。
func NewReplicaManager(cfg ReplicaManagerConfig) (*ReplicaManager, error) {
	cat := cfg.Catalog
	if cat == nil && cfg.SQLStore != nil {
		sqlCat, err := NewSQLCatalog(cfg.SQLStore)
		if err != nil {
			return nil, err
		}
		cat = sqlCat
	}
	if cat == nil {
		return nil, errors.New("media: replica manager requires Catalog or SQLStore")
	}

	// 强制校验目录隔离：正式原图目录、私有暂存目录与缩略图缓存目录两两之间绝不可重叠或嵌套。
	if cfg.Blobs != nil && cfg.Staging != nil {
		if bRoot, sRoot := strings.TrimSpace(cfg.Blobs.Root()), strings.TrimSpace(cfg.Staging.Root()); bRoot != "" && sRoot != "" {
			if RootsOverlap(bRoot, sRoot) {
				return nil, errors.New("media: staging root must be isolated from official blobs root")
			}
		}
	}
	if cfg.Blobs != nil && cfg.Thumbnails != nil {
		if bRoot, tRoot := strings.TrimSpace(cfg.Blobs.Root()), strings.TrimSpace(cfg.Thumbnails.Root()); bRoot != "" && tRoot != "" {
			if RootsOverlap(bRoot, tRoot) {
				return nil, errors.New("media: thumbnail root must be isolated from official blobs root")
			}
		}
	}
	if cfg.Staging != nil && cfg.Thumbnails != nil {
		if sRoot, tRoot := strings.TrimSpace(cfg.Staging.Root()), strings.TrimSpace(cfg.Thumbnails.Root()); sRoot != "" && tRoot != "" {
			if RootsOverlap(sRoot, tRoot) {
				return nil, errors.New("media: staging root must be isolated from thumbnail root")
			}
		}
	}

	uploadTimeout := cfg.UploadTimeout
	if uploadTimeout <= 0 {
		uploadTimeout = DefaultRemoteUploadTimeout
	}
	readTimeout := cfg.ReadTimeout
	if readTimeout <= 0 {
		readTimeout = DefaultRemoteReadTimeout
	}
	maxRead := cfg.MaxReadBytes
	if maxRead <= 0 {
		maxRead = DefaultRemoteMaxReadBytes
	}
	maxRemoteConc := cfg.MaxRemoteReadConcurrency
	if maxRemoteConc <= 0 {
		maxRemoteConc = DefaultRemoteMaxReadConcurrency
	}
	maxAttempts := cfg.MaxSyncAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultSyncMaxAttempts
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	jobIDFn := cfg.NewJobID
	if jobIDFn == nil {
		jobIDFn = defaultSyncJobID
	}
	storageCfgFn := cfg.StorageConfig
	if storageCfgFn == nil {
		storageCfgFn = func() config.ImageStorageConfig {
			return config.ParseImageStorageConfig(nil)
		}
	}

	return &ReplicaManager{
		sqlStore:        cfg.SQLStore,
		catalog:         cat,
		blobs:           cfg.Blobs,
		staging:         cfg.Staging,
		thumbnails:      cfg.Thumbnails,
		remote:          cfg.Remote,
		storageConfigFn: storageCfgFn,
		uploadTimeout:   uploadTimeout,
		readTimeout:     readTimeout,
		maxReadBytes:    maxRead,
		remoteReadSem:   make(chan struct{}, maxRemoteConc),
		maxSyncAttempts: maxAttempts,
		now:             nowFn,
		newJobID:        jobIDFn,
		notifySync:      cfg.NotifySync,
	}, nil
}

// SetNotifySync 绑定后台补传队列唤醒回调（可在构造 MediaSyncWorker 后安全设置）。
func (m *ReplicaManager) SetNotifySync(fn func()) {
	if m == nil {
		return
	}
	m.notifyMu.Lock()
	m.notifySync = fn
	m.notifyMu.Unlock()
}

// NodeBindRWMutex 返回节点绑定与节点删除/改址之间的协调读写锁（供 MediaSyncWorker 共享）。
func (m *ReplicaManager) NodeBindRWMutex() *sync.RWMutex {
	if m == nil {
		return nil
	}
	return &m.nodeBindMu
}

// WithNodeMutationLock 持有节点变更独占写锁执行节点引用校验与配置提交，防止与并发新图/历史同步绑定竞态。
func (m *ReplicaManager) WithNodeMutationLock(fn func() error) error {
	if fn == nil {
		return nil
	}
	if m == nil {
		return fn()
	}
	m.nodeBindMu.Lock()
	defer m.nodeBindMu.Unlock()
	return fn()
}

func (m *ReplicaManager) triggerSyncNotify() {
	if m == nil {
		return
	}
	m.notifyMu.RLock()
	fn := m.notifySync
	m.notifyMu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (m *ReplicaManager) StorageConfig() config.ImageStorageConfig {
	if m == nil || m.storageConfigFn == nil {
		return config.ParseImageStorageConfig(nil)
	}
	return m.storageConfigFn()
}

func (m *ReplicaManager) Catalog() Catalog              { return m.catalog }
func (m *ReplicaManager) Blobs() BlobStore              { return m.blobs }
func (m *ReplicaManager) Staging() BlobStore            { return m.staging }
func (m *ReplicaManager) Thumbnails() *ThumbnailCache   { return m.thumbnails }
func (m *ReplicaManager) Remote() RemoteStorageClient   { return m.remote }
func (m *ReplicaManager) SQLStore() *storage.SQLStore   { return m.sqlStore }

func (m *ReplicaManager) clockNow() time.Time {
	if m == nil || m.now == nil {
		return time.Now().UTC()
	}
	return m.now().UTC()
}

type preparedReplicaSave struct {
	mode           string
	normRel        string
	payload        []byte
	payloadHex     string
	contentType    string
	meta           MediaMetadata
	node           RemoteNode
	nowS           int64
	webdavVerified bool
	verifiedAtS    int64
	remoteErr      error
}

// SaveImageWithReplica 按当前图片存储模式（local / both / webdav）执行严格短事务分离落盘：
//   - local：原子写本地正式目录 -> 短事务写图库索引；
//   - both：原子写本地正式目录并核验 -> 单短事务写图库索引(pending_sync) + 持久化补传队列(source_kind=local) -> 立即返回不等待远端上传；
//   - webdav：先在事务外限时 Put + VerifyIntegrity；成功则单短事务写图库索引(synced + 首次核验时间)；
//     失败或结果不明则在事务外写入隔离私有暂存并回读核验（暂存失败立即报错绝不冒充成功），
//     核验通过后单短事务写图库索引(staging_available=true, pending_sync) + 持久化补传队列(source_kind=staging)并立即返回。
func (m *ReplicaManager) SaveImageWithReplica(ctx context.Context, input SaveReplicaInput) (SaveReplicaResult, error) {
	prep, err := m.prepareReplicaSave(ctx, input)
	if err != nil {
		return SaveReplicaResult{}, err
	}
	return m.commitPreparedReplicaSave(ctx, prep)
}

// prepareReplicaSave 在不持有任何本地快照锁或数据库事务的前提下完成输入校验、模式固定以及（仅 webdav 模式）限时远端上传与流式核验，
// 确保慢速 WebDAV 网络 I/O 绝不阻塞 SnapshotCoordinator.LockSnapshot() 或数据库连接池。
func (m *ReplicaManager) prepareReplicaSave(ctx context.Context, input SaveReplicaInput) (preparedReplicaSave, error) {
	if m == nil {
		return preparedReplicaSave{}, errors.New("media: replica manager is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return preparedReplicaSave{}, err
	}
	if len(input.Payload) == 0 {
		return preparedReplicaSave{}, errors.New("media: empty image payload")
	}

	normRel, err := NormalizeRelativePath(firstNonEmpty(input.Meta.Rel, input.Meta.Path))
	if err != nil {
		return preparedReplicaSave{}, err
	}
	payloadSum := sha256.Sum256(input.Payload)
	payloadHex := hex.EncodeToString(payloadSum[:])
	wantSHA := strings.ToLower(strings.TrimSpace(firstNonEmpty(input.SHA256, input.Meta.SHA256)))
	if wantSHA != "" && wantSHA != payloadHex {
		return preparedReplicaSave{}, fmt.Errorf("media: payload sha256 mismatch")
	}

	meta := cloneMetadata(input.Meta)
	meta.Rel = normRel
	meta.Path = normRel
	meta.Size = int64(len(input.Payload))
	meta.SHA256 = payloadHex
	meta.RemoteURL = "" // P4 严禁向数据库/API 暴露 WebDAV 原始地址或凭据
	if meta.Extra == nil {
		meta.Extra = map[string]any{}
	}
	meta.Extra["sha256"] = payloadHex

	contentType := strings.TrimSpace(input.ContentType)
	if contentType == "" {
		contentType = detectImageContentType(normRel, input.Payload)
	}

	// 固定本次保存的模式与目标节点快照（不因中途设置切换漂移）。
	cfg := m.StorageConfig()
	mode := config.ImageStorageModeLocal
	if cfg.Enabled {
		switch strings.ToLower(strings.TrimSpace(cfg.Mode)) {
		case config.ImageStorageModeBoth:
			mode = config.ImageStorageModeBoth
		case config.ImageStorageModeWebDAV:
			mode = config.ImageStorageModeWebDAV
		}
	}

	prep := preparedReplicaSave{
		mode:        mode,
		normRel:     normRel,
		payload:     input.Payload,
		payloadHex:  payloadHex,
		contentType: contentType,
		meta:        meta,
		nowS:        m.clockNow().Unix(),
	}

	switch mode {
	case config.ImageStorageModeLocal:
		if m.blobs == nil {
			return preparedReplicaSave{}, errors.New("media: local blob store is not configured")
		}
		return prep, nil

	case config.ImageStorageModeBoth:
		node, nodeErr := resolveActiveDefaultNode(cfg)
		if nodeErr != nil {
			return preparedReplicaSave{}, nodeErr
		}
		if m.blobs == nil {
			return preparedReplicaSave{}, errors.New("media: local blob store is not configured")
		}
		prep.node = node
		return prep, nil

	case config.ImageStorageModeWebDAV:
		node, nodeErr := resolveActiveDefaultNode(cfg)
		if nodeErr != nil {
			return preparedReplicaSave{}, nodeErr
		}
		prep.node = node

		// 在事务外且不持 nodeBindMu / SnapshotCoordinator 读锁限时尝试直接上传并流式双核验。
		if m.remote == nil {
			prep.remoteErr = ErrRemoteClientUnavailable
		} else {
			uploadCtx, cancelUpload := m.boundedUploadContext(ctx)
			putErr := m.remote.Put(uploadCtx, node, normRel, input.Payload, contentType)
			if putErr != nil {
				prep.remoteErr = putErr
			} else {
				verRes, verErr := m.remote.VerifyIntegrity(uploadCtx, node, normRel, int64(len(input.Payload)), payloadHex)
				switch {
				case verErr != nil:
					prep.remoteErr = verErr
				case !verRes.Exists:
					prep.remoteErr = fmt.Errorf("%w: uploaded object not found on verification", ErrRemoteIntegrityMismatch)
				case !verRes.Matched:
					reason := firstNonEmpty(strings.TrimSpace(verRes.MismatchReason), "digest or size mismatch")
					prep.remoteErr = fmt.Errorf("%w: %s", ErrRemoteIntegrityMismatch, reason)
				default:
					prep.webdavVerified = true
					prep.verifiedAtS = m.clockNow().Unix()
				}
			}
			cancelUpload()
		}
		return prep, nil

	default:
		return preparedReplicaSave{}, fmt.Errorf("media: unsupported image storage mode %q", mode)
	}
}

func (m *ReplicaManager) commitPreparedReplicaSave(ctx context.Context, prep preparedReplicaSave) (SaveReplicaResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normRel := prep.normRel
	payloadHex := prep.payloadHex
	meta := cloneMetadata(prep.meta)
	node := prep.node
	nowS := m.clockNow().Unix()
	if nowS <= 0 {
		nowS = prep.nowS
	}

	switch prep.mode {
	case config.ImageStorageModeLocal:
		if m.blobs == nil {
			return SaveReplicaResult{}, errors.New("media: local blob store is not configured")
		}
		if err := ctx.Err(); err != nil {
			return SaveReplicaResult{}, err
		}
		if err := m.blobs.Save(normRel, prep.payload); err != nil {
			return SaveReplicaResult{}, fmt.Errorf("media: save local blob failed: %w", err)
		}
		meta.Storage = config.ImageStorageModeLocal
		meta.Local = true
		meta.WebDAV = false
		meta.StagingAvailable = false
		meta.StagingPath = ""
		meta.WebDAVNodeID = ""
		meta.RemoteObjectPath = ""
		meta.LocalExpired = false
		meta.RemoteExpired = false
		meta.LastSyncError = ""
		meta.ReplicaStatus = ReplicaStatusAvailable

		if err := m.catalog.Upsert(meta); err != nil {
			_ = m.blobs.Delete(normRel)
			return SaveReplicaResult{}, fmt.Errorf("media: catalog upsert failed: %w", err)
		}
		return SaveReplicaResult{
			Meta: meta,
			Mode: config.ImageStorageModeLocal,
		}, nil

	case config.ImageStorageModeBoth:
		if m.blobs == nil {
			return SaveReplicaResult{}, errors.New("media: local blob store is not configured")
		}
		if err := ctx.Err(); err != nil {
			return SaveReplicaResult{}, err
		}
		// 事务外原子写入正式本地目录并回读校验（绝不持 nodeBindMu 执行磁盘 I/O）。
		if err := SaveAndVerifyBlob(m.blobs, normRel, prep.payload, payloadHex); err != nil {
			return SaveReplicaResult{}, fmt.Errorf("media: save and verify local blob failed: %w", err)
		}
		meta.Storage = config.ImageStorageModeBoth
		meta.Local = true
		meta.WebDAV = false
		meta.StagingAvailable = false
		meta.StagingPath = ""
		meta.WebDAVNodeID = node.ID
		meta.RemoteObjectPath = normRel
		meta.FirstVerifiedAtS = nil
		meta.FirstVerifiedAt = ""
		meta.LocalExpired = false
		meta.RemoteExpired = false
		meta.LastSyncError = ""
		meta.ReplicaStatus = ReplicaStatusPendingSync

		job := storage.MediaSyncJobRow{
			JobID:            m.newJobID(),
			RelHash:          storage.HashKeySHA256(normRel),
			Rel:              normRel,
			NodeID:           node.ID,
			RemoteObjectPath: normRel,
			SourceKind:       storage.MediaSyncSourceLocal,
			Status:           storage.MediaSyncStatusPending,
			Attempts:         0,
			MaxAttempts:      m.maxSyncAttempts,
			NextAttemptAtS:   nowS,
			LeaseUntilS:      0,
			LastError:        "",
			Version:          1,
			CreatedAtS:       nowS,
			UpdatedAtS:       nowS,
		}

		// 在短事务外层持 nodeBindMu.RLock 复核目标节点仍存在且 URL/RootPath 未变，防止节点删除/改址 TOCTOU。
		finalMode := config.ImageStorageModeBoth
		finalNodeID := node.ID
		enqueued := true
		commitErr := func() error {
			m.nodeBindMu.RLock()
			defer m.nodeBindMu.RUnlock()

			curCfg := m.StorageConfig()
			curNode, curExists := curCfg.NodeByID(node.ID)
			if !curExists || !remoteNodeMatchesConfigLocation(node, curNode) {
				curMode := config.ImageStorageModeLocal
				if curCfg.Enabled {
					switch strings.ToLower(strings.TrimSpace(curCfg.Mode)) {
					case config.ImageStorageModeBoth:
						curMode = config.ImageStorageModeBoth
					case config.ImageStorageModeWebDAV:
						curMode = config.ImageStorageModeWebDAV
					}
				}
				if curMode == config.ImageStorageModeLocal {
					// I/O 期间管理员已切回纯本地并移除未引用节点，正式本地图已落盘，安全回落 local 提交。
					meta.Storage = config.ImageStorageModeLocal
					meta.WebDAVNodeID = ""
					meta.RemoteObjectPath = ""
					meta.ReplicaStatus = ReplicaStatusAvailable
					finalMode = config.ImageStorageModeLocal
					finalNodeID = ""
					enqueued = false
					return m.commitGalleryAndSyncJob(ctx, meta, nil)
				}
				altNode, altErr := resolveActiveDefaultNode(curCfg)
				if altErr != nil {
					return ErrRemoteNodeNotFound
				}
				meta.WebDAVNodeID = altNode.ID
				job.NodeID = altNode.ID
				finalNodeID = altNode.ID
			}
			return m.commitGalleryAndSyncJob(ctx, meta, &job)
		}()
		if commitErr != nil {
			_ = m.blobs.Delete(normRel)
			return SaveReplicaResult{}, fmt.Errorf("media: persist both-mode gallery and sync job failed: %w", commitErr)
		}
		if enqueued {
			// 绝不等待首次远端上传即唤醒后台 worker 并返回！
			m.triggerSyncNotify()
		}
		return SaveReplicaResult{
			Meta:            meta,
			Mode:            finalMode,
			NodeID:          finalNodeID,
			SyncJobEnqueued: enqueued,
		}, nil

	case config.ImageStorageModeWebDAV:
		remoteErr := prep.remoteErr
		if prep.webdavVerified {
			verifiedAtS := prep.verifiedAtS
			if verifiedAtS <= 0 {
				verifiedAtS = m.clockNow().Unix()
			}
			verifiedMeta := cloneMetadata(meta)
			verifiedMeta.Storage = config.ImageStorageModeWebDAV
			verifiedMeta.Local = false
			verifiedMeta.StagingAvailable = false
			verifiedMeta.StagingPath = ""
			verifiedMeta.WebDAV = true
			verifiedMeta.WebDAVNodeID = node.ID
			verifiedMeta.RemoteObjectPath = normRel
			verifiedMeta.FirstVerifiedAtS = &verifiedAtS
			verifiedMeta.FirstVerifiedAt = time.Unix(verifiedAtS, 0).UTC().Format(time.RFC3339)
			verifiedMeta.LocalExpired = false
			verifiedMeta.RemoteExpired = false
			verifiedMeta.LastSyncError = ""
			verifiedMeta.ReplicaStatus = ReplicaStatusSynced

			nodeStillValid := false
			commitErr := func() error {
				m.nodeBindMu.RLock()
				defer m.nodeBindMu.RUnlock()

				curCfg := m.StorageConfig()
				curNode, curExists := curCfg.NodeByID(node.ID)
				if !curExists || !remoteNodeMatchesConfigLocation(node, curNode) {
					return nil
				}
				nodeStillValid = true
				// 远端上传与核验均已通过，使用 WithoutCancel 独立短事务提交，防止外层 ctx 恰好到期回滚留下孤儿远端对象。
				dbCtx, cancelDB := context.WithTimeout(context.WithoutCancel(ctx), defaultReplicaDBTimeout)
				defer cancelDB()
				return m.commitGalleryAndSyncJob(dbCtx, verifiedMeta, nil)
			}()
			if nodeStillValid {
				if commitErr != nil {
					return SaveReplicaResult{}, fmt.Errorf("media: persist verified webdav gallery item failed: %w", commitErr)
				}
				return SaveReplicaResult{
					Meta:   verifiedMeta,
					Mode:   config.ImageStorageModeWebDAV,
					NodeID: node.ID,
				}, nil
			}
			// 上传核验期间目标节点恰被删除或改址：后台异步尽力清理旧目标上的孤儿上传，绝不阻塞当前持锁提交。
			go m.cleanupPreparedRemoteUpload(prep)
			remoteErr = ErrRemoteNodeNotFound
		}

		// 若在 I/O 期间目标节点已失效且配置已切回纯本地，优先落正式本地目录避免丢图或孤儿绑定。
		if curCfg := m.StorageConfig(); !curCfg.Enabled || strings.ToLower(strings.TrimSpace(curCfg.Mode)) == config.ImageStorageModeLocal {
			if curNode, curExists := curCfg.NodeByID(node.ID); !curExists || !remoteNodeMatchesConfigLocation(node, curNode) {
				if m.blobs != nil {
					if err := SaveAndVerifyBlob(m.blobs, normRel, prep.payload, payloadHex); err != nil {
						return SaveReplicaResult{}, fmt.Errorf("media: fallback local blob save failed: %w", err)
					}
					localMeta := cloneMetadata(meta)
					localMeta.Storage = config.ImageStorageModeLocal
					localMeta.Local = true
					localMeta.WebDAV = false
					localMeta.StagingAvailable = false
					localMeta.StagingPath = ""
					localMeta.WebDAVNodeID = ""
					localMeta.RemoteObjectPath = ""
					localMeta.LocalExpired = false
					localMeta.RemoteExpired = false
					localMeta.LastSyncError = ""
					localMeta.ReplicaStatus = ReplicaStatusAvailable
					dbCtx, cancelDB := context.WithTimeout(context.WithoutCancel(ctx), defaultReplicaDBTimeout)
					commitErr := m.commitGalleryAndSyncJob(dbCtx, localMeta, nil)
					cancelDB()
					if commitErr != nil {
						_ = m.blobs.Delete(normRel)
						return SaveReplicaResult{}, fmt.Errorf("media: persist fallback local gallery item failed: %w", commitErr)
					}
					return SaveReplicaResult{
						Meta: localMeta,
						Mode: config.ImageStorageModeLocal,
					}, nil
				}
			}
		}

		// 步骤 2：远端失败或结果不明 -> 在事务外写入隔离私有暂存并回读核验；暂存失败立即报错绝不冒充成功。
		if m.staging == nil {
			return SaveReplicaResult{}, fmt.Errorf("media: webdav upload failed and private staging store is not configured: %s", SanitizeRemoteError(remoteErr, node))
		}
		if stageErr := SaveAndVerifyBlob(m.staging, normRel, prep.payload, payloadHex); stageErr != nil {
			return SaveReplicaResult{}, fmt.Errorf("media: webdav upload failed and private staging write/verify failed: %w", stageErr)
		}

		sanitizedErr := SanitizeRemoteError(remoteErr, node)
		meta.Storage = config.ImageStorageModeWebDAV
		meta.Local = false
		meta.StagingAvailable = true
		meta.StagingPath = normRel
		meta.WebDAV = false
		meta.WebDAVNodeID = node.ID
		meta.RemoteObjectPath = normRel
		meta.FirstVerifiedAtS = nil
		meta.FirstVerifiedAt = ""
		meta.LocalExpired = false
		meta.RemoteExpired = false
		meta.LastSyncError = sanitizedErr
		meta.ReplicaStatus = ReplicaStatusPendingSync

		job := storage.MediaSyncJobRow{
			JobID:            m.newJobID(),
			RelHash:          storage.HashKeySHA256(normRel),
			Rel:              normRel,
			NodeID:           node.ID,
			RemoteObjectPath: normRel,
			SourceKind:       storage.MediaSyncSourceStaging,
			Status:           storage.MediaSyncStatusPending,
			Attempts:         0,
			MaxAttempts:      m.maxSyncAttempts,
			NextAttemptAtS:   nowS,
			LeaseUntilS:      0,
			LastError:        sanitizedErr,
			Version:          1,
			CreatedAtS:       nowS,
			UpdatedAtS:       nowS,
		}

		// 在短事务外层持 nodeBindMu.RLock 复核绑定节点仍存在且未改址，使用独立短事务上下文提交防止暂存无法入库。
		boundNodeID := node.ID
		commitErr := func() error {
			m.nodeBindMu.RLock()
			defer m.nodeBindMu.RUnlock()

			curCfg := m.StorageConfig()
			curNode, curExists := curCfg.NodeByID(node.ID)
			if !curExists || !remoteNodeMatchesConfigLocation(node, curNode) {
				if curCfg.Enabled && strings.ToLower(strings.TrimSpace(curCfg.Mode)) != config.ImageStorageModeLocal {
					if altNode, altErr := resolveActiveDefaultNode(curCfg); altErr == nil {
						meta.WebDAVNodeID = altNode.ID
						job.NodeID = altNode.ID
						boundNodeID = altNode.ID
					} else {
						return ErrRemoteNodeNotFound
					}
				} else {
					return ErrRemoteNodeNotFound
				}
			}
			dbCtx, cancelDB := context.WithTimeout(context.WithoutCancel(ctx), defaultReplicaDBTimeout)
			defer cancelDB()
			return m.commitGalleryAndSyncJob(dbCtx, meta, &job)
		}()
		if commitErr != nil {
			_ = m.staging.Delete(normRel)
			return SaveReplicaResult{}, fmt.Errorf("media: persist staged webdav gallery and sync job failed: %w", commitErr)
		}
		m.triggerSyncNotify()
		return SaveReplicaResult{
			Meta:            meta,
			Mode:            config.ImageStorageModeWebDAV,
			NodeID:          boundNodeID,
			SyncJobEnqueued: true,
			Staged:          true,
		}, nil

	default:
		return SaveReplicaResult{}, fmt.Errorf("media: unsupported image storage mode %q", prep.mode)
	}
}

func (m *ReplicaManager) boundedUploadContext(parent context.Context) (context.Context, context.CancelFunc) {
	timeout := m.uploadTimeout
	if timeout <= 0 {
		timeout = DefaultRemoteUploadTimeout
	}
	if deadline, ok := parent.Deadline(); ok {
		remaining := time.Until(deadline)
		// 为暂存回落与短事务提交预留至少 2 秒缓冲。
		if remaining > 3*time.Second && remaining-2*time.Second < timeout {
			timeout = remaining - 2*time.Second
		}
	}
	return context.WithTimeout(parent, timeout)
}

func resolveActiveDefaultNode(cfg config.ImageStorageConfig) (RemoteNode, error) {
	cfgNode, ok := cfg.DefaultNode()
	if !ok || strings.TrimSpace(cfgNode.ID) == "" {
		return RemoteNode{}, ErrRemoteNodeNotConfigured
	}
	if !cfgNode.Enabled {
		return RemoteNode{}, ErrRemoteNodeDisabled
	}
	return RemoteNodeFromConfig(cfgNode), nil
}

func normalizeNodeLocationRootPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return "/"
	}
	trimmed = strings.ReplaceAll(trimmed, "\\", "/")
	for strings.Contains(trimmed, "//") {
		trimmed = strings.ReplaceAll(trimmed, "//", "/")
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	trimmed = strings.TrimRight(trimmed, "/")
	if trimmed == "" {
		return "/"
	}
	return trimmed
}

func remoteNodeMatchesConfigLocation(expected RemoteNode, cur config.WebDAVNodeConfig) bool {
	return strings.TrimSpace(expected.ID) != "" &&
		strings.TrimSpace(expected.ID) == strings.TrimSpace(cur.ID) &&
		strings.TrimRight(strings.TrimSpace(expected.URL), "/") == strings.TrimRight(strings.TrimSpace(cur.URL), "/") &&
		normalizeNodeLocationRootPath(expected.RootPath) == normalizeNodeLocationRootPath(cur.RootPath)
}

func (m *ReplicaManager) commitGalleryAndSyncJob(ctx context.Context, meta MediaMetadata, job *storage.MediaSyncJobRow) error {
	if m.sqlStore != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, defaultReplicaDBTimeout)
			defer cancel()
		}
		return m.sqlStore.WithTx(ctx, func(tx *gorm.DB) error {
			if err := upsertGalleryItemTx(tx, meta); err != nil {
				return err
			}
			if job != nil {
				if err := upsertSyncJobTx(tx, *job); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return m.catalog.Upsert(meta)
}

func upsertSyncJobTx(tx *gorm.DB, job storage.MediaSyncJobRow) error {
	var existing storage.MediaSyncJobRow
	err := tx.Where("rel_hash = ?", job.RelHash).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return tx.Create(&job).Error
	}
	if err != nil {
		return err
	}
	return tx.Model(&storage.MediaSyncJobRow{}).
		Where("seq_id = ?", existing.SeqID).
		Updates(map[string]any{
			"node_id":            job.NodeID,
			"remote_object_path": job.RemoteObjectPath,
			"source_kind":        job.SourceKind,
			"batch_id":           job.BatchID,
			"status":             job.Status,
			"attempts":           job.Attempts,
			"max_attempts":       job.MaxAttempts,
			"next_attempt_at_s":  job.NextAttemptAtS,
			"lease_until_s":      job.LeaseUntilS,
			"last_sync_error":    job.LastError,
			"version":            existing.Version + 1,
			"updated_at_s":       job.UpdatedAtS,
		}).Error
}

func (m *ReplicaManager) acquireRemoteReadSlot(ctx context.Context) (func(), error) {
	if m == nil || m.remoteReadSem == nil {
		return func() {}, nil
	}
	select {
	case m.remoteReadSem <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() { <-m.remoteReadSem })
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *ReplicaManager) lookupCatalogMetaStrict(ctx context.Context, normRel string) (MediaMetadata, error) {
	if m == nil || m.catalog == nil {
		return MediaMetadata{}, ErrImageUnavailable
	}
	if sqlCat, ok := m.catalog.(*SQLCatalog); ok && sqlCat != nil {
		meta, found, err := sqlCat.GetStrict(ctx, normRel)
		if err != nil {
			return MediaMetadata{}, err
		}
		if !found {
			return MediaMetadata{}, ErrNotFound
		}
		return meta, nil
	}
	meta, found := m.catalog.Get(normRel)
	if !found {
		return MediaMetadata{}, ErrNotFound
	}
	return meta, nil
}

// ReadAuthorizedOriginal 供已完成鉴权与资源归属核验的调用方统一读取原图字节：
//   1. 优先读取正式本地目录（Blobs，且未标记 local_expired）；
//   2. 其次读取隔离私有暂存目录（Staging，当 staging_available=true）；
//   3. 最后按条目原绑定的 webdav_node_id 在有界并发信号量内从已启用远端节点按需拉取（支持 Q2 切回 local 后回读；
//      禁用节点绝不出站，绝不转发到其他节点，绝不改写 first_verified_at_s）；
//   4. 均不可用时返回 ErrImageUnavailable，绝不删除图库索引或重提生图。
func (m *ReplicaManager) ReadAuthorizedOriginal(ctx context.Context, rel string) (ReadOriginalResult, error) {
	if m == nil || m.catalog == nil {
		return ReadOriginalResult{}, ErrImageUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ReadOriginalResult{}, err
	}
	normRel, err := NormalizeRelativePath(rel)
	if err != nil {
		return ReadOriginalResult{}, err
	}
	meta, err := m.lookupCatalogMetaStrict(ctx, normRel)
	if err != nil {
		return ReadOriginalResult{}, err
	}
	return m.readAuthorizedOriginalWithMeta(ctx, normRel, meta)
}

func (m *ReplicaManager) readAuthorizedOriginalWithMeta(ctx context.Context, normRel string, meta MediaMetadata) (ReadOriginalResult, error) {
	// 1. 优先读取正式本地目录（零远端出站）。
	if m.blobs != nil && meta.Local && !meta.LocalExpired {
		if data, readErr := m.blobs.Get(normRel); readErr == nil && len(data) > 0 {
			if digestMatchesIfExpected(data, meta.SHA256) {
				mt := time.Unix(meta.MTime, 0).UTC()
				if info, statErr := m.blobs.Stat(normRel); statErr == nil && info != nil {
					mt = info.ModTime().UTC()
				}
				return ReadOriginalResult{
					Bytes:       data,
					ContentType: detectImageContentType(normRel, data),
					ModTime:     mt,
					Source:      "local",
					Meta:        meta,
				}, nil
			}
		}
	}

	// 2. 其次读取隔离私有暂存目录（webdav 暂存待补传期，补传前后返回完全一致字节，零远端出站）。
	if m.staging != nil && meta.StagingAvailable {
		stageRel := firstNonEmpty(strings.TrimSpace(meta.StagingPath), normRel)
		if data, readErr := m.staging.Get(stageRel); readErr == nil && len(data) > 0 {
			if digestMatchesIfExpected(data, meta.SHA256) {
				mt := time.Unix(meta.MTime, 0).UTC()
				if info, statErr := m.staging.Stat(stageRel); statErr == nil && info != nil {
					mt = info.ModTime().UTC()
				}
				return ReadOriginalResult{
					Bytes:       data,
					ContentType: detectImageContentType(normRel, data),
					ModTime:     mt,
					Source:      "staging",
					Meta:        meta,
				}, nil
			}
		}
	}

	// 3. 按原绑定节点在有界并发信号量内按需回读已核验的远端副本（Q2/Q3：即使当前已切回 local 模式仍按原节点回读；
	//    禁用或不存在节点零出站；绝不转发到默认节点或其他节点；绝不更新 first_verified_at_s）。
	nodeID := strings.TrimSpace(meta.WebDAVNodeID)
	if meta.WebDAV && !meta.RemoteExpired && nodeID != "" && m.remote != nil {
		cfgNode, exists := m.StorageConfig().NodeByID(nodeID)
		if exists && cfgNode.Enabled {
			node := RemoteNodeFromConfig(cfgNode)
			objPath := firstNonEmpty(strings.TrimSpace(meta.RemoteObjectPath), normRel)
			readCtx, cancel := context.WithTimeout(ctx, m.readTimeout)
			var slotFailed bool
			data, info, getErr := func() ([]byte, RemoteObjectInfo, error) {
				defer cancel()
				releaseSlot, slotErr := m.acquireRemoteReadSlot(readCtx)
				if slotErr != nil {
					slotFailed = true
					return nil, RemoteObjectInfo{}, slotErr
				}
				defer releaseSlot()
				return m.remote.Get(readCtx, node, objPath, m.maxReadBytes)
			}()
			if slotFailed {
				if ctx.Err() != nil {
					return ReadOriginalResult{}, ctx.Err()
				}
				return ReadOriginalResult{}, ErrImageUnavailable
			}
			if getErr == nil && len(data) > 0 && digestMatchesIfExpected(data, meta.SHA256) {
				mt := info.LastModified.UTC()
				if mt.IsZero() {
					mt = time.Unix(meta.MTime, 0).UTC()
				}
				return ReadOriginalResult{
					Bytes:       data,
					ContentType: detectImageContentType(normRel, data),
					ModTime:     mt,
					Source:      "webdav",
					Meta:        meta,
				}, nil
			}
		}
	}

	return ReadOriginalResult{}, ErrImageUnavailable
}

// ServeAuthorizedOriginal 供已完成身份鉴权与归属核验的 HTTP 读图处理器直接流式输出原图：
//   - 本地/暂存可读且底层为 *LocalBlobStore 时，经 OpenRead 打开文件句柄交由 http.ServeContent 零拷贝流式输出
//     （天然支持 HEAD 零读盘、Range 与 If-Modified-Since 304，无需整文件读入 Go 堆内存）；
//   - 远端分支遇 HEAD 请求时仅调用 Remote.Head 获取元信息写响应头返回，绝不下载整张远端原图；
//   - 远端读取受有界信号量（默认 16 并发）保护；所有副本均不可读时在写响应头前返回 ErrImageUnavailable。
func (m *ReplicaManager) ServeAuthorizedOriginal(w http.ResponseWriter, r *http.Request, rel string) error {
	if m == nil || m.catalog == nil {
		return ErrImageUnavailable
	}
	if w == nil || r == nil {
		return errors.New("media: nil http writer or request")
	}
	ctx := r.Context()
	if err := ctx.Err(); err != nil {
		return err
	}
	normRel, err := NormalizeRelativePath(rel)
	if err != nil {
		return err
	}
	meta, err := m.lookupCatalogMetaStrict(ctx, normRel)
	if err != nil {
		return err
	}
	return m.ServeAuthorizedOriginalWithMeta(w, r, meta)
}

// ServeAuthorizedOriginalWithMeta 在调用方已持有鉴权通过的 MediaMetadata 时免重复查库直接流式输出原图。
func (m *ReplicaManager) ServeAuthorizedOriginalWithMeta(w http.ResponseWriter, r *http.Request, meta MediaMetadata) error {
	if m == nil {
		return ErrImageUnavailable
	}
	if w == nil || r == nil {
		return errors.New("media: nil http writer or request")
	}
	ctx := r.Context()
	if err := ctx.Err(); err != nil {
		return err
	}
	normRel, err := NormalizeRelativePath(firstNonEmpty(meta.Rel, meta.Path))
	if err != nil {
		return err
	}

	// 1. 正式本地原图（*LocalBlobStore 走 OpenRead + http.ServeContent 零拷贝流式输出）。
	if m.blobs != nil && meta.Local && !meta.LocalExpired {
		if localStore, ok := m.blobs.(*LocalBlobStore); ok {
			served := func() bool {
				f, info, openErr := localStore.OpenRead(normRel)
				if openErr != nil {
					return false
				}
				defer func() { _ = f.Close() }()
				if info.Size() > 0 && (meta.Size <= 0 || info.Size() == meta.Size) {
					ctype := detectOpenFileContentType(normRel, meta, f, r.Method == http.MethodHead)
					w.Header().Set("Content-Type", ctype)
					http.ServeContent(w, r, path.Base(normRel), info.ModTime().UTC(), f)
					return true
				}
				return false
			}()
			if served {
				return nil
			}
		} else {
			if data, readErr := m.blobs.Get(normRel); readErr == nil && len(data) > 0 && digestMatchesIfExpected(data, meta.SHA256) {
				mt := time.Unix(meta.MTime, 0).UTC()
				if info, statErr := m.blobs.Stat(normRel); statErr == nil && info != nil {
					mt = info.ModTime().UTC()
				}
				w.Header().Set("Content-Type", detectImageContentType(normRel, data))
				http.ServeContent(w, r, path.Base(normRel), mt, bytes.NewReader(data))
				return nil
			}
		}
	}

	// 2. 隔离私有暂存原图（*LocalBlobStore 走 OpenRead + http.ServeContent 零拷贝流式输出）。
	if m.staging != nil && meta.StagingAvailable {
		stageRel := firstNonEmpty(strings.TrimSpace(meta.StagingPath), normRel)
		if stageStore, ok := m.staging.(*LocalBlobStore); ok {
			served := func() bool {
				f, info, openErr := stageStore.OpenRead(stageRel)
				if openErr != nil {
					return false
				}
				defer func() { _ = f.Close() }()
				if info.Size() > 0 && (meta.Size <= 0 || info.Size() == meta.Size) {
					ctype := detectOpenFileContentType(normRel, meta, f, r.Method == http.MethodHead)
					w.Header().Set("Content-Type", ctype)
					http.ServeContent(w, r, path.Base(normRel), info.ModTime().UTC(), f)
					return true
				}
				return false
			}()
			if served {
				return nil
			}
		} else {
			if data, readErr := m.staging.Get(stageRel); readErr == nil && len(data) > 0 && digestMatchesIfExpected(data, meta.SHA256) {
				mt := time.Unix(meta.MTime, 0).UTC()
				if info, statErr := m.staging.Stat(stageRel); statErr == nil && info != nil {
					mt = info.ModTime().UTC()
				}
				w.Header().Set("Content-Type", detectImageContentType(normRel, data))
				http.ServeContent(w, r, path.Base(normRel), mt, bytes.NewReader(data))
				return nil
			}
		}
	}

	// 3. 绑定且已启用的远端 WebDAV 副本（HEAD 仅调 Remote.Head 零整图下载，GET 受有界信号量保护）。
	nodeID := strings.TrimSpace(meta.WebDAVNodeID)
	if meta.WebDAV && !meta.RemoteExpired && nodeID != "" && m.remote != nil {
		cfgNode, exists := m.StorageConfig().NodeByID(nodeID)
		if exists && cfgNode.Enabled {
			node := RemoteNodeFromConfig(cfgNode)
			objPath := firstNonEmpty(strings.TrimSpace(meta.RemoteObjectPath), normRel)
			if r.Method == http.MethodHead {
				headCtx, cancel := context.WithTimeout(ctx, m.readTimeout)
				var slotFailed bool
				info, remoteExists, headErr := func() (RemoteObjectInfo, bool, error) {
					defer cancel()
					releaseSlot, slotErr := m.acquireRemoteReadSlot(headCtx)
					if slotErr != nil {
						slotFailed = true
						return RemoteObjectInfo{}, false, slotErr
					}
					defer releaseSlot()
					return m.remote.Head(headCtx, node, objPath)
				}()
				if slotFailed {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					return ErrImageUnavailable
				}
				if headErr == nil && remoteExists {
					if meta.Size > 0 && info.Size > 0 && info.Size != meta.Size {
						return ErrImageUnavailable
					}
					ctype := strings.TrimSpace(info.ContentType)
					if ctype == "" || ctype == "application/octet-stream" {
						ctype = firstNonEmpty(strings.TrimSpace(asString(meta.Extra["mime_type"])), detectImageContentType(normRel, nil))
					}
					mt := info.LastModified.UTC()
					if mt.IsZero() && meta.MTime > 0 {
						mt = time.Unix(meta.MTime, 0).UTC()
					}
					if !mt.IsZero() {
						w.Header().Set("Last-Modified", mt.Format(http.TimeFormat))
						if ims := strings.TrimSpace(r.Header.Get("If-Modified-Since")); ims != "" {
							if parsedIMS, pErr := http.ParseTime(ims); pErr == nil && !mt.Truncate(time.Second).After(parsedIMS) {
								w.Header().Del("Content-Type")
								w.Header().Del("Content-Length")
								w.WriteHeader(http.StatusNotModified)
								return nil
							}
						}
					}
					w.Header().Set("Content-Type", ctype)
					w.Header().Set("Accept-Ranges", "bytes")
					size := info.Size
					if size <= 0 && meta.Size > 0 {
						size = meta.Size
					}
					if size >= 0 {
						w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
					}
					w.WriteHeader(http.StatusOK)
					return nil
				}
				return ErrImageUnavailable
			}

			readCtx, cancel := context.WithTimeout(ctx, m.readTimeout)
			var slotFailed bool
			data, info, getErr := func() ([]byte, RemoteObjectInfo, error) {
				defer cancel()
				releaseSlot, slotErr := m.acquireRemoteReadSlot(readCtx)
				if slotErr != nil {
					slotFailed = true
					return nil, RemoteObjectInfo{}, slotErr
				}
				defer releaseSlot()
				return m.remote.Get(readCtx, node, objPath, m.maxReadBytes)
			}()
			if slotFailed {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return ErrImageUnavailable
			}
			if getErr == nil && len(data) > 0 && digestMatchesIfExpected(data, meta.SHA256) {
				mt := info.LastModified.UTC()
				if mt.IsZero() {
					mt = time.Unix(meta.MTime, 0).UTC()
				}
				w.Header().Set("Content-Type", detectImageContentType(normRel, data))
				http.ServeContent(w, r, path.Base(normRel), mt, bytes.NewReader(data))
				return nil
			}
		}
	}

	return ErrImageUnavailable
}

func detectOpenFileContentType(normRel string, meta MediaMetadata, f *os.File, isHead bool) string {
	if isHead {
		if mime := strings.TrimSpace(asString(meta.Extra["mime_type"])); strings.HasPrefix(mime, "image/") {
			return mime
		}
		if ct := detectImageContentType(normRel, nil); ct != "application/octet-stream" {
			return ct
		}
	}
	var magic [16]byte
	n, _ := f.Read(magic[:])
	_, _ = f.Seek(0, io.SeekStart)
	ct := detectImageContentType(normRel, magic[:n])
	if ct == "application/octet-stream" {
		if mime := strings.TrimSpace(asString(meta.Extra["mime_type"])); mime != "" {
			return mime
		}
	}
	return ct
}

// HasReadableReplica 快速判断指定条目当前是否至少存在一个预期可读副本（本地 / 暂存 / 绑定已启用远端节点），
// 不发起远端网络请求，供防重重放与恢复检查复用。
func (m *ReplicaManager) HasReadableReplica(meta MediaMetadata) bool {
	if m == nil {
		return false
	}
	if m.blobs != nil && meta.Local && !meta.LocalExpired && m.blobs.Exists(meta.Rel) {
		return true
	}
	if m.staging != nil && meta.StagingAvailable {
		stageRel := firstNonEmpty(strings.TrimSpace(meta.StagingPath), meta.Rel)
		if m.staging.Exists(stageRel) {
			return true
		}
	}
	if meta.WebDAV && !meta.RemoteExpired && strings.TrimSpace(meta.WebDAVNodeID) != "" {
		if cfgNode, ok := m.StorageConfig().NodeByID(meta.WebDAVNodeID); ok && cfgNode.Enabled {
			return true
		}
	}
	return false
}

// ReadOrGenerateThumbnail 供已完成鉴权与资源归属核验的调用方获取缩略图：
// 优先命中独立本地缩略图缓存；未命中时经单飞与有界并发从已授权原图（local/staging/bound webdav）按需生成。
func (m *ReplicaManager) ReadOrGenerateThumbnail(ctx context.Context, rel string) (data []byte, contentType string, modTime time.Time, err error) {
	if m == nil || m.catalog == nil {
		return nil, "", time.Time{}, ErrImageUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	normRel, err := NormalizeRelativePath(rel)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	meta, lookupErr := m.lookupCatalogMetaStrict(ctx, normRel)
	if lookupErr != nil {
		return nil, "", time.Time{}, lookupErr
	}
	if m.thumbnails != nil {
		return m.thumbnails.GetOrGenerate(ctx, normRel, func(loadCtx context.Context) ([]byte, error) {
			res, readErr := m.readAuthorizedOriginalWithMeta(loadCtx, normRel, meta)
			if readErr != nil {
				return nil, readErr
			}
			return res.Bytes, nil
		})
	}
	orig, readErr := m.readAuthorizedOriginalWithMeta(ctx, normRel, meta)
	if readErr != nil {
		return nil, "", time.Time{}, readErr
	}
	thumb, ct, makeErr := GenerateThumbnailBytes(orig.Bytes, DefaultThumbnailMaxEdge)
	if makeErr != nil {
		return nil, "", time.Time{}, makeErr
	}
	return thumb, ct, orig.ModTime, nil
}

// HasNodeReferences 查询指定 WebDAV 节点是否仍被图库条目或未完成补传任务引用（Q3）。
func (m *ReplicaManager) HasNodeReferences(ctx context.Context, nodeID string) (NodeReferenceCount, error) {
	id := strings.TrimSpace(nodeID)
	out := NodeReferenceCount{NodeID: id}
	if m == nil || id == "" {
		return out, nil
	}
	if sqlCat, ok := m.catalog.(*SQLCatalog); ok && sqlCat != nil {
		gCnt, jCnt, err := sqlCat.CountNodeReferences(ctx, id)
		if err != nil {
			return out, err
		}
		out.GalleryItems = gCnt
		out.ActiveSyncJobs = jCnt
		out.HasReferences = gCnt > 0 || jCnt > 0
		return out, nil
	}
	if m.sqlStore != nil {
		sqlCat, err := NewSQLCatalog(m.sqlStore)
		if err != nil {
			return out, err
		}
		gCnt, jCnt, err := sqlCat.CountNodeReferences(ctx, id)
		if err != nil {
			return out, err
		}
		out.GalleryItems = gCnt
		out.ActiveSyncJobs = jCnt
		out.HasReferences = gCnt > 0 || jCnt > 0
		return out, nil
	}
	// 内存 Catalog 兜底遍历。
	if m.catalog != nil {
		for _, item := range m.catalog.All() {
			if strings.TrimSpace(item.WebDAVNodeID) != id {
				continue
			}
			if item.WebDAV || (!item.RemoteExpired && (item.Local || item.StagingAvailable || item.ReplicaStatus == ReplicaStatusPendingSync || item.ReplicaStatus == ReplicaStatusSyncFailed)) {
				out.GalleryItems++
			}
		}
		out.HasReferences = out.GalleryItems > 0
	}
	return out, nil
}

// ValidateNodeMutation 校验配置更新中的节点删除与存储位置变更（URL / RootPath），
// 若目标节点仍被图片或未完成补传任务引用则显式拒绝（Q3：需新增节点而不得原地改写绑定位置）。
func (m *ReplicaManager) ValidateNodeMutation(ctx context.Context, prev, next config.ImageStorageConfig) error {
	diff := config.DiffImageStorageNodeMutations(prev, next)
	for _, id := range diff.DeletedNodeIDs {
		ref, err := m.HasNodeReferences(ctx, id)
		if err != nil {
			return err
		}
		if ref.HasReferences {
			return fmt.Errorf("%w: 节点 %q 仍关联 %d 张图片与 %d 条未完成补传任务，禁止直接删除",
				ErrNodeHasReferences, id, ref.GalleryItems, ref.ActiveSyncJobs)
		}
	}
	for _, id := range diff.LocationChangedNodeIDs {
		ref, err := m.HasNodeReferences(ctx, id)
		if err != nil {
			return err
		}
		if ref.HasReferences {
			return fmt.Errorf("%w: 节点 %q 仍关联 %d 张图片与 %d 条未完成补传任务，禁止修改 URL 或根目录，请新增节点并切换默认节点",
				ErrNodeHasReferences, id, ref.GalleryItems, ref.ActiveSyncJobs)
		}
	}
	return nil
}

func (m *ReplicaManager) cleanupPreparedRemoteUpload(prep preparedReplicaSave) {
	if m == nil || m.remote == nil || !prep.webdavVerified {
		return
	}
	node := prep.node
	if !node.Enabled || strings.TrimSpace(node.URL) == "" || strings.TrimSpace(prep.normRel) == "" {
		return
	}
	delCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = m.remote.Delete(delCtx, node, prep.normRel)
}

// RollbackSavedReplica 仅用于在多图写入阶段中途失败时撤销本次尚未提交 result_saved 的本地/暂存/远端文件与索引记录。
func (m *ReplicaManager) RollbackSavedReplica(rel string) {
	if m == nil {
		return
	}
	normRel, err := NormalizeRelativePath(rel)
	if err != nil {
		return
	}
	var (
		remoteNodeID  string
		remoteObjPath string
		hadRemote     bool
	)
	if m.sqlStore != nil {
		ctx, cancel := context.WithTimeout(context.Background(), defaultReplicaDBTimeout)
		relHash := storage.HashKeySHA256(normRel)
		var existing storage.GalleryItemRow
		if qErr := m.sqlStore.DB().WithContext(ctx).
			Select("webdav_available", "webdav_node_id", "remote_object_path").
			Where("rel_hash = ?", relHash).
			First(&existing).Error; qErr == nil && existing.WebDAVAvailable {
			hadRemote = true
			remoteNodeID = strings.TrimSpace(existing.WebDAVNodeID)
			remoteObjPath = firstNonEmpty(strings.TrimSpace(existing.RemoteObjectPath), normRel)
		}
		_ = m.sqlStore.WithTx(ctx, func(tx *gorm.DB) error {
			_ = tx.Where("rel_hash = ?", relHash).Delete(&storage.MediaSyncJobRow{}).Error
			_ = tx.Where("rel_hash = ?", relHash).Delete(&storage.GalleryTagRow{}).Error
			_ = tx.Where("rel_hash = ?", relHash).Delete(&storage.GalleryItemRow{}).Error
			return nil
		})
		cancel()
	} else if m.catalog != nil {
		if meta, ok := m.catalog.Get(normRel); ok && meta.WebDAV {
			hadRemote = true
			remoteNodeID = strings.TrimSpace(meta.WebDAVNodeID)
			remoteObjPath = firstNonEmpty(strings.TrimSpace(meta.RemoteObjectPath), normRel)
		}
		_ = m.catalog.Delete(normRel)
	}
	if m.blobs != nil {
		_ = m.blobs.Delete(normRel)
	}
	if m.staging != nil {
		_ = m.staging.Delete(normRel)
	}
	if hadRemote && remoteNodeID != "" && m.remote != nil {
		if cfgNode, ok := m.StorageConfig().NodeByID(remoteNodeID); ok && cfgNode.Enabled {
			delCtx, cancelDel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = m.remote.Delete(delCtx, RemoteNodeFromConfig(cfgNode), remoteObjPath)
			cancelDel()
		}
	}
}

func digestMatchesIfExpected(payload []byte, expectedSHA256 string) bool {
	want := strings.ToLower(strings.TrimSpace(expectedSHA256))
	if want == "" {
		return true
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]) == want
}

func defaultSyncJobID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("msync_%d_%s", time.Now().UTC().UnixMilli(), hex.EncodeToString(raw[:]))
}

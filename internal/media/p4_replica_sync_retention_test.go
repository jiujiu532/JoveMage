package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/storage"
	"gorm.io/gorm"
)

// mockRemoteStorageClient 是包内解耦的 RemoteStorageClient 模拟替身（严禁 import internal/webdav），
// 支持按节点独立对象库、精确调用计数与各类网络/响应丢失/内容篡改故障注入。
type mockRemoteStorageClient struct {
	mu      sync.Mutex
	objects map[string]map[string][]byte // nodeID -> objectRel -> bytes
	calls   map[string]*mockNodeCalls

	putHook    func(ctx context.Context, node RemoteNode, rel string, content []byte) (handled bool, err error)
	verifyHook func(ctx context.Context, node RemoteNode, rel string, expectedSize int64, expectedSHA string) (*RemoteVerifyResult, error)
	getHook    func(ctx context.Context, node RemoteNode, rel string) ([]byte, error)
	headHook   func(ctx context.Context, node RemoteNode, rel string) (bool, error)
	deleteHook func(ctx context.Context, node RemoteNode, rel string) (bool, error)
}

type mockNodeCalls struct {
	Put    int
	Verify int
	Get    int
	Head   int
	Delete int
	Test   int
}

func (c mockNodeCalls) Total() int {
	return c.Put + c.Verify + c.Get + c.Head + c.Delete + c.Test
}

func newMockRemoteStorage() *mockRemoteStorageClient {
	return &mockRemoteStorageClient{
		objects: make(map[string]map[string][]byte),
		calls:   make(map[string]*mockNodeCalls),
	}
}

func (m *mockRemoteStorageClient) stats(nodeID string) mockNodeCalls {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.calls[nodeID]; c != nil {
		return *c
	}
	return mockNodeCalls{}
}

func (m *mockRemoteStorageClient) resetStats() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = make(map[string]*mockNodeCalls)
}

func (m *mockRemoteStorageClient) incCall(nodeID, kind string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.calls[nodeID]
	if c == nil {
		c = &mockNodeCalls{}
		m.calls[nodeID] = c
	}
	switch kind {
	case "put":
		c.Put++
	case "verify":
		c.Verify++
	case "get":
		c.Get++
	case "head":
		c.Head++
	case "delete":
		c.Delete++
	case "test":
		c.Test++
	}
}

func (m *mockRemoteStorageClient) putDirect(nodeID, rel string, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.objects[nodeID] == nil {
		m.objects[nodeID] = make(map[string][]byte)
	}
	copied := make([]byte, len(data))
	copy(copied, data)
	m.objects[nodeID][rel] = copied
}

func (m *mockRemoteStorageClient) hasObject(nodeID, rel string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.objects[nodeID][rel]
	return ok
}

func (m *mockRemoteStorageClient) deleteDirect(nodeID, rel string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects[nodeID], rel)
}

func (m *mockRemoteStorageClient) TestConnection(ctx context.Context, node RemoteNode) (RemoteTestResult, error) {
	m.incCall(node.ID, "test")
	if !node.Enabled {
		return RemoteTestResult{OK: false, Message: ErrRemoteNodeDisabled.Error()}, ErrRemoteNodeDisabled
	}
	return RemoteTestResult{OK: true, StatusCode: 200, RootExists: true, Message: "connected"}, nil
}

func (m *mockRemoteStorageClient) Put(ctx context.Context, node RemoteNode, objectRel string, content []byte, _ string) error {
	m.incCall(node.ID, "put")
	if !node.Enabled {
		return ErrRemoteNodeDisabled
	}
	m.mu.Lock()
	hook := m.putHook
	m.mu.Unlock()
	if hook != nil {
		handled, err := hook(ctx, node, objectRel, content)
		if err != nil {
			return err
		}
		if handled {
			return nil
		}
	}
	m.putDirect(node.ID, objectRel, content)
	return nil
}

func (m *mockRemoteStorageClient) Head(ctx context.Context, node RemoteNode, objectRel string) (RemoteObjectInfo, bool, error) {
	m.incCall(node.ID, "head")
	if !node.Enabled {
		return RemoteObjectInfo{}, false, ErrRemoteNodeDisabled
	}
	m.mu.Lock()
	hook := m.headHook
	m.mu.Unlock()
	if hook != nil {
		exists, err := hook(ctx, node, objectRel)
		if err != nil {
			return RemoteObjectInfo{}, false, err
		}
		if !exists {
			return RemoteObjectInfo{}, false, nil
		}
	}
	m.mu.Lock()
	data, ok := m.objects[node.ID][objectRel]
	m.mu.Unlock()
	if !ok {
		return RemoteObjectInfo{}, false, nil
	}
	return RemoteObjectInfo{Size: int64(len(data))}, true, nil
}

func (m *mockRemoteStorageClient) Get(ctx context.Context, node RemoteNode, objectRel string, maxBytes int64) ([]byte, RemoteObjectInfo, error) {
	m.incCall(node.ID, "get")
	if !node.Enabled {
		return nil, RemoteObjectInfo{}, ErrRemoteNodeDisabled
	}
	m.mu.Lock()
	hook := m.getHook
	m.mu.Unlock()
	if hook != nil {
		data, err := hook(ctx, node, objectRel)
		if err != nil {
			return nil, RemoteObjectInfo{}, err
		}
		return data, RemoteObjectInfo{Size: int64(len(data))}, nil
	}
	m.mu.Lock()
	data, ok := m.objects[node.ID][objectRel]
	m.mu.Unlock()
	if !ok {
		return nil, RemoteObjectInfo{}, ErrRemoteNotFound
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return nil, RemoteObjectInfo{}, errors.New("object too large")
	}
	copied := make([]byte, len(data))
	copy(copied, data)
	return copied, RemoteObjectInfo{Size: int64(len(copied))}, nil
}

func (m *mockRemoteStorageClient) VerifyIntegrity(ctx context.Context, node RemoteNode, objectRel string, expectedSize int64, expectedSHA256 string) (RemoteVerifyResult, error) {
	m.incCall(node.ID, "verify")
	if !node.Enabled {
		return RemoteVerifyResult{}, ErrRemoteNodeDisabled
	}
	m.mu.Lock()
	hook := m.verifyHook
	m.mu.Unlock()
	if hook != nil {
		res, err := hook(ctx, node, objectRel, expectedSize, expectedSHA256)
		if err != nil {
			return RemoteVerifyResult{}, err
		}
		if res != nil {
			return *res, nil
		}
	}
	m.mu.Lock()
	data, ok := m.objects[node.ID][objectRel]
	m.mu.Unlock()
	if !ok {
		return RemoteVerifyResult{Exists: false, Matched: false}, nil
	}
	sum := sha256.Sum256(data)
	actualSHA := hex.EncodeToString(sum[:])
	if int64(len(data)) != expectedSize {
		return RemoteVerifyResult{
			Exists:         true,
			Matched:        false,
			ActualSize:     int64(len(data)),
			ActualSHA256:   actualSHA,
			MismatchReason: fmt.Sprintf("size mismatch: want %d got %d", expectedSize, len(data)),
		}, nil
	}
	if !strings.EqualFold(actualSHA, strings.TrimSpace(expectedSHA256)) {
		return RemoteVerifyResult{
			Exists:         true,
			Matched:        false,
			ActualSize:     int64(len(data)),
			ActualSHA256:   actualSHA,
			MismatchReason: "sha256 mismatch",
		}, nil
	}
	return RemoteVerifyResult{
		Exists:       true,
		Matched:      true,
		ActualSize:   int64(len(data)),
		ActualSHA256: actualSHA,
	}, nil
}

func (m *mockRemoteStorageClient) Delete(ctx context.Context, node RemoteNode, objectRel string) (bool, error) {
	m.incCall(node.ID, "delete")
	if !node.Enabled {
		return false, ErrRemoteNodeDisabled
	}
	m.mu.Lock()
	hook := m.deleteHook
	m.mu.Unlock()
	if hook != nil {
		return hook(ctx, node, objectRel)
	}
	m.mu.Lock()
	_, existed := m.objects[node.ID][objectRel]
	delete(m.objects[node.ID], objectRel)
	m.mu.Unlock()
	return existed, nil
}

// failingBlobStore 模拟磁盘满或只读目录等暂存写入失败故障。
type failingBlobStore struct {
	root string
	err  error
}

func (f *failingBlobStore) Save(string, []byte) error     { return f.err }
func (f *failingBlobStore) Get(string) ([]byte, error)    { return nil, ErrNotFound }
func (f *failingBlobStore) Exists(string) bool            { return false }
func (f *failingBlobStore) Delete(string) error           { return nil }
func (f *failingBlobStore) Stat(string) (os.FileInfo, error) { return nil, ErrNotFound }
func (f *failingBlobStore) Root() string                  { return f.root }

// p4TestEnv 组合 SQLStore、ReplicaManager、MediaSyncWorker、RetentionRunner 与 mockRemoteStorageClient。
type p4TestEnv struct {
	h          *sqlServiceHarness
	staging    *LocalBlobStore
	thumbs     *ThumbnailCache
	remote     *mockRemoteStorageClient
	cfgMu      sync.RWMutex
	storageCfg config.ImageStorageConfig
	replicas   *ReplicaManager
	worker     *MediaSyncWorker
	retention  *RetentionRunner
}

func newP4TestEnv(t *testing.T, initialCfg config.ImageStorageConfig) *p4TestEnv {
	t.Helper()
	h := newSQLServiceHarness(t, testChatGPTAccount())
	baseDir := t.TempDir()
	staging, err := NewLocalBlobStore(filepath.Join(baseDir, "image_staging"))
	if err != nil {
		t.Fatal(err)
	}
	thumbs, err := NewThumbnailCache(filepath.Join(baseDir, "image_thumbnails"), ThumbnailCacheOptions{
		MaxEdge:        512,
		MaxConcurrency: 2,
		Now:            h.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	remote := newMockRemoteStorage()

	env := &p4TestEnv{
		h:          h,
		staging:    staging,
		thumbs:     thumbs,
		remote:     remote,
		storageCfg: initialCfg,
	}
	cfgProvider := func() config.ImageStorageConfig {
		env.cfgMu.RLock()
		defer env.cfgMu.RUnlock()
		out := env.storageCfg
		out.Nodes = append([]config.WebDAVNodeConfig{}, env.storageCfg.Nodes...)
		return out
	}

	replicas, err := NewReplicaManager(ReplicaManagerConfig{
		SQLStore:        h.sqlStore,
		Catalog:         h.catalog,
		Blobs:           h.blobs,
		Staging:         staging,
		Thumbnails:      thumbs,
		Remote:          remote,
		StorageConfig:   cfgProvider,
		UploadTimeout:   200 * time.Millisecond,
		ReadTimeout:     2 * time.Second,
		MaxSyncAttempts: 3,
		Now:             h.clock.Now,
	})
	if err != nil {
		t.Fatalf("NewReplicaManager: %v", err)
	}
	worker, err := NewMediaSyncWorker(MediaSyncWorkerConfig{
		SQLStore:      h.sqlStore,
		Catalog:       h.catalog,
		Blobs:         h.blobs,
		Staging:       staging,
		Remote:        remote,
		StorageConfig: cfgProvider,
		NodeBindMu:    replicas.NodeBindRWMutex(),
		Concurrency:   2,
		BaseBackoff:   2 * time.Second,
		MaxBackoff:    30 * time.Second,
		MaxAttempts:   3,
		UploadTimeout: 2 * time.Second,
		VerifyTimeout: 2 * time.Second,
		LeaseDuration: 30 * time.Second,
		Now:           h.clock.Now,
	})
	if err != nil {
		t.Fatalf("NewMediaSyncWorker: %v", err)
	}
	replicas.SetNotifySync(worker.Notify)

	retention, err := NewRetentionRunner(RetentionRunnerConfig{
		SQLStore:      h.sqlStore,
		Blobs:         h.blobs,
		Staging:       staging,
		Thumbnails:    thumbs,
		Remote:        remote,
		StorageConfig: cfgProvider,
		Now:           h.clock.Now,
		ExternalEpoch: worker.Epoch,
	})
	if err != nil {
		t.Fatalf("NewRetentionRunner: %v", err)
	}

	env.replicas = replicas
	env.worker = worker
	env.retention = retention
	return env
}

func (e *p4TestEnv) setConfig(cfg config.ImageStorageConfig) {
	e.cfgMu.Lock()
	e.storageCfg = cfg
	e.cfgMu.Unlock()
}

func (e *p4TestEnv) newImageService(t *testing.T, exec ChannelExecutor) *ImageService {
	t.Helper()
	svc, err := NewImageService(ImageServiceConfig{
		ExecutionLedger: e.h.execStore,
		ResolveModel:    defaultTestModelResolver(),
		Executor:        exec,
		Pool:            e.h.pool,
		ProxyResolver:   e.h.proxyRes,
		Cooldown:        e.h.cooldown,
		Circuit:         e.h.circuit,
		Gallery:         Gallery{Blobs: e.h.blobs, Catalog: e.h.catalog, Tags: e.h.tags, Replicas: e.replicas},
		ReplicaManager:  e.replicas,
		UsageRepo:       e.h.usageRepo,
		CallLogs:        e.h.logsRepo,
		Now:             e.h.clock.Now,
	})
	if err != nil {
		t.Fatalf("NewImageService: %v", err)
	}
	return svc
}

func testNodeA() config.WebDAVNodeConfig {
	return config.WebDAVNodeConfig{
		ID:       "node-a",
		Name:     "主节点 A",
		URL:      "https://dav-a.internal.example/remote.php/dav/files/alice",
		RootPath: "jovemage",
		Username: "alice_secret_user",
		Password: "SuperSecretPassword#A123",
		Enabled:  true,
	}
}

func testNodeB() config.WebDAVNodeConfig {
	return config.WebDAVNodeConfig{
		ID:       "node-b",
		Name:     "节点 B",
		URL:      "https://dav-b.internal.example/dav",
		RootPath: "images_b",
		Username: "bob_user",
		Password: "SuperSecretPassword#B456",
		Enabled:  true,
	}
}

func TestLocalBlobStoreSaveAndVerifyAndRootIsolation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blobs, err := NewLocalBlobStore(filepath.Join(dir, "images"))
	if err != nil {
		t.Fatal(err)
	}
	payload := makeValidPNG(t, 16, 16, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])

	if err := blobs.SaveAndVerify("2026/12/27/ok.png", payload, hexSum); err != nil {
		t.Fatalf("SaveAndVerify valid payload failed: %v", err)
	}
	// 错误预期摘要必须拒绝且不落盘。
	if err := blobs.SaveAndVerify("2026/12/27/bad.png", payload, strings.Repeat("0", 64)); !errors.Is(err, ErrBlobVerifyFailed) {
		t.Fatalf("expected ErrBlobVerifyFailed, got %v", err)
	}
	if blobs.Exists("2026/12/27/bad.png") {
		t.Fatal("failed SaveAndVerify must not leave file behind")
	}

	// 验证 ReplicaManager 强制拒绝目录重叠（staging 嵌套在 blobs 内）。
	nestedStaging, err := NewLocalBlobStore(filepath.Join(dir, "images", "staging"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewReplicaManager(ReplicaManagerConfig{
		Catalog: NewMemoryCatalog(),
		Blobs:   blobs,
		Staging: nestedStaging,
	}); err == nil {
		t.Fatal("overlapping blobs and staging roots must be rejected")
	}
}

// TestP4_ThreeModesSaveAndImageServiceIntegration 覆盖验收项 1：
// local / both / webdav 三模式保存、阻塞远端时 both 不等待、webdav 故障走私有暂存立即交付且凭据严格脱敏、
// 暂存失败不冒充成功、无效默认节点显式拒绝、以及单图/多图与 URL/Base64 重放唯一结算。
func TestP4_ThreeModesSaveAndImageServiceIntegration(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       false,
		Mode:          config.ImageStorageModeLocal,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})

	img1 := makeValidPNG(t, 24, 24, color.RGBA{R: 200, G: 50, B: 60, A: 255})
	img2 := makeValidPNG(t, 24, 24, color.RGBA{R: 40, G: 180, B: 90, A: 255})
	var providerCalls atomic.Int32
	exec := ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		providerCalls.Add(1)
		outs := []ProviderImageOutput{{Bytes: img1, ContentType: "image/png"}}
		if req.N == 2 {
			outs = append(outs, ProviderImageOutput{Bytes: img2, ContentType: "image/png"})
		}
		return ProviderOutput{Images: outs, UpstreamID: "up-p4", OutboundCount: req.N}, nil
	})
	svc := env.newImageService(t, exec)
	ctx := context.Background()

	// 1. local 模式：仅落本地，0 远端请求，1 次结算。
	resLocal, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-1",
		IdempotencyKey: "idem-local-1",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "local mode test",
		ResponseFormat: "url",
		BaseURL:        "https://gw.example",
		N:              1,
	})
	if err != nil {
		t.Fatalf("local Execute failed: %v", err)
	}
	if len(resLocal.SavedRels) != 1 || !env.h.blobs.Exists(resLocal.SavedRels[0]) {
		t.Fatalf("local blob missing: %+v", resLocal)
	}
	if env.remote.stats("node-a").Total() != 0 {
		t.Fatalf("local mode must make 0 remote calls, got %+v", env.remote.stats("node-a"))
	}
	if env.h.usageCount(t) != 1 {
		t.Fatalf("usage count = %d, want 1", env.h.usageCount(t))
	}

	// 2. both 模式 + 阻塞远端 Put：必须先落正式本地并立即返回（绝不等待远端上传！），多图 N=2 全部入队，唯一结算。
	blockPut := make(chan struct{})
	env.remote.putHook = func(ctx context.Context, _ RemoteNode, _ string, _ []byte) (bool, error) {
		select {
		case <-blockPut:
			return false, nil
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
	env.setConfig(config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})

	startBoth := time.Now()
	resBoth, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-1",
		IdempotencyKey: "idem-both-1",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "both mode non-blocking test",
		ResponseFormat: "url",
		BaseURL:        "https://gw.example",
		N:              2,
	})
	if err != nil {
		t.Fatalf("both Execute failed: %v", err)
	}
	if elapsed := time.Since(startBoth); elapsed > 2*time.Second {
		t.Fatalf("both mode blocked waiting for remote: elapsed=%v", elapsed)
	}
	if len(resBoth.SavedRels) != 2 {
		t.Fatalf("both SavedRels len = %d, want 2", len(resBoth.SavedRels))
	}
	if env.remote.stats("node-a").Put != 0 {
		t.Fatalf("both mode must NOT call synchronous remote Put, got %d", env.remote.stats("node-a").Put)
	}
	for _, rel := range resBoth.SavedRels {
		if !env.h.blobs.Exists(rel) {
			t.Fatalf("both official local blob missing: %s", rel)
		}
		meta, ok := env.h.catalog.Get(rel)
		if !ok || meta.Storage != "both" || !meta.Local || meta.WebDAV || meta.WebDAVNodeID != "node-a" || meta.ReplicaStatus != ReplicaStatusPendingSync {
			t.Fatalf("unexpected both meta: %+v", meta)
		}
		if meta.FirstVerifiedAtS != nil {
			t.Fatalf("unsynced both item must have nil FirstVerifiedAtS, got %v", *meta.FirstVerifiedAtS)
		}
	}
	// 放开远端并执行后台补传 -> 两张图均核验同步，且正式本地原图完整保留！
	close(blockPut)
	env.remote.putHook = nil
	processed, err := env.worker.DrainAllDue(ctx)
	if err != nil || processed != 2 {
		t.Fatalf("DrainAllDue both = %d err=%v, want 2", processed, err)
	}
	for _, rel := range resBoth.SavedRels {
		meta, _ := env.h.catalog.Get(rel)
		if !meta.Local || !meta.WebDAV || meta.ReplicaStatus != ReplicaStatusSynced || meta.FirstVerifiedAtS == nil {
			t.Fatalf("both item after sync = %+v", meta)
		}
		if !env.h.blobs.Exists(rel) {
			t.Fatalf("both official local blob must NEVER be deleted after sync: %s", rel)
		}
	}

	// 3. webdav 模式正常直传：仅存远端，不落本地正式目录也不落暂存，Base64 幂等重放经 ReplicaManager 拉取原图。
	env.setConfig(config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeWebDAV,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	resDavOK, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-1",
		IdempotencyKey: "idem-webdav-ok",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "webdav direct upload",
		ResponseFormat: "b64_json",
		N:              1,
	})
	if err != nil {
		t.Fatalf("webdav direct Execute failed: %v", err)
	}
	davRel := resDavOK.SavedRels[0]
	if env.h.blobs.Exists(davRel) || env.staging.Exists(davRel) {
		t.Fatal("verified webdav-only image must not exist in local blobs or staging")
	}
	metaDav, _ := env.h.catalog.Get(davRel)
	if metaDav.Local || metaDav.StagingAvailable || !metaDav.WebDAV || metaDav.ReplicaStatus != ReplicaStatusSynced || metaDav.FirstVerifiedAtS == nil || metaDav.RemoteURL != "" {
		t.Fatalf("unexpected webdav direct meta: %+v", metaDav)
	}
	// 幂等 Base64 重放（inMemoryImages 为空，走 ReplicaManager.ReadAuthorizedOriginal -> webdav）返回完全相同字节，且 0 次重生/重计！
	callsBeforeReplay := providerCalls.Load()
	usageBeforeReplay := env.h.usageCount(t)
	replayRes, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-1",
		IdempotencyKey: "idem-webdav-ok",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "webdav direct upload",
		ResponseFormat: "b64_json",
		N:              1,
	})
	if err != nil || !replayRes.Replayed {
		t.Fatalf("webdav b64 replay failed: replayed=%v err=%v", replayRes.Replayed, err)
	}
	decodedReplay, err := base64.StdEncoding.DecodeString(replayRes.Data[0].B64JSON)
	if err != nil || !bytes.Equal(decodedReplay, img1) {
		t.Fatalf("webdav b64 replay bytes mismatch: err=%v", err)
	}
	if providerCalls.Load() != callsBeforeReplay || env.h.usageCount(t) != usageBeforeReplay {
		t.Fatal("webdav replay must not re-invoke provider or double-bill")
	}

	// 4. webdav 模式远端故障（报错内故意夹带 URL 与明文密码）：落隔离暂存并立即交付，错误严格脱敏；
	//    补传前后经同一路径读取到完全相同字节，补传后仅清理暂存。
	env.remote.putHook = func(_ context.Context, n RemoteNode, _ string, _ []byte) (bool, error) {
		return true, fmt.Errorf("PUT %s/img.png failed for %s:%s: 503 service unavailable", n.URL, n.Username, n.Password)
	}
	resStaged, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-1",
		IdempotencyKey: "idem-webdav-staged",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "webdav fallback to staging",
		ResponseFormat: "url",
		BaseURL:        "https://gw.example",
		N:              1,
	})
	if err != nil {
		t.Fatalf("webdav staged Execute failed: %v", err)
	}
	stagedRel := resStaged.SavedRels[0]
	if env.h.blobs.Exists(stagedRel) {
		t.Fatal("webdav staged image must NOT write to official local blobs dir")
	}
	if !env.staging.Exists(stagedRel) {
		t.Fatal("webdav staged image must exist in isolated staging dir")
	}
	metaStaged, _ := env.h.catalog.Get(stagedRel)
	if metaStaged.Local || !metaStaged.StagingAvailable || metaStaged.WebDAV || metaStaged.ReplicaStatus != ReplicaStatusPendingSync || metaStaged.FirstVerifiedAtS != nil {
		t.Fatalf("unexpected staged meta: %+v", metaStaged)
	}
	if strings.Contains(metaStaged.LastSyncError, "SuperSecretPassword#A123") ||
		strings.Contains(metaStaged.LastSyncError, "alice_secret_user") ||
		strings.Contains(metaStaged.LastSyncError, "dav-a.internal.example") {
		t.Fatalf("last_sync_error leaked sensitive info: %q", metaStaged.LastSyncError)
	}
	// 补传前读取（走 staging）与补传后读取（走 webdav）返回完全一致字节。
	beforeSyncRead, err := env.replicas.ReadAuthorizedOriginal(ctx, stagedRel)
	if err != nil || beforeSyncRead.Source != "staging" || !bytes.Equal(beforeSyncRead.Bytes, img1) {
		t.Fatalf("before sync read = source:%q err:%v", beforeSyncRead.Source, err)
	}

	env.remote.putHook = nil
	if _, err := env.worker.DrainAllDue(ctx); err != nil {
		t.Fatalf("worker drain staged failed: %v", err)
	}
	if env.staging.Exists(stagedRel) {
		t.Fatal("staging file must be cleaned up after verified remote switch")
	}
	afterSyncRead, err := env.replicas.ReadAuthorizedOriginal(ctx, stagedRel)
	if err != nil || afterSyncRead.Source != "webdav" || !bytes.Equal(afterSyncRead.Bytes, img1) {
		t.Fatalf("after sync read = source:%q err:%v", afterSyncRead.Source, err)
	}

	// 5. webdav 模式远端故障且私有暂存写入失败（模拟磁盘满）：绝不冒充成功、不记用量、不写图库索引。
	env.remote.putHook = func(_ context.Context, _ RemoteNode, _ string, _ []byte) (bool, error) {
		return true, errors.New("upstream 503")
	}
	badReplicas, err := NewReplicaManager(ReplicaManagerConfig{
		SQLStore: env.h.sqlStore,
		Catalog:  env.h.catalog,
		Blobs:    env.h.blobs,
		Staging:  &failingBlobStore{root: filepath.Join(t.TempDir(), "full_staging"), err: errors.New("no space left on device")},
		Remote:   env.remote,
		StorageConfig: func() config.ImageStorageConfig {
			return config.ImageStorageConfig{
				Enabled:       true,
				Mode:          config.ImageStorageModeWebDAV,
				DefaultNodeID: "node-a",
				Nodes:         []config.WebDAVNodeConfig{testNodeA()},
			}
		},
		Now: env.h.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	usageBeforeFail := env.h.usageCount(t)
	badSvc, err := NewImageService(ImageServiceConfig{
		ExecutionLedger: env.h.execStore,
		ResolveModel:    defaultTestModelResolver(),
		Executor:        exec,
		Pool:            env.h.pool,
		ProxyResolver:   env.h.proxyRes,
		Cooldown:        env.h.cooldown,
		Circuit:         env.h.circuit,
		Gallery:         Gallery{Blobs: env.h.blobs, Catalog: env.h.catalog, Tags: env.h.tags, Replicas: badReplicas},
		ReplicaManager:  badReplicas,
		UsageRepo:       env.h.usageRepo,
		CallLogs:        env.h.logsRepo,
		Now:             env.h.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := badSvc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-1",
		IdempotencyKey: "idem-staging-full",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "staging disk full",
		ResponseFormat: "url",
		N:              1,
	}); err == nil {
		t.Fatal("expected error when both remote upload and staging fail")
	}
	if env.h.usageCount(t) != usageBeforeFail {
		t.Fatalf("failed staging save must not bill usage: before=%d after=%d", usageBeforeFail, env.h.usageCount(t))
	}

	// 6. webdav 模式默认节点被禁用或未配置：显式报错，绝不静默回落 local，0 出站请求。
	env.remote.putHook = nil
	env.remote.resetStats()
	disabledA := testNodeA()
	disabledA.Enabled = false
	env.setConfig(config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeWebDAV,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{disabledA},
	})
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: "2026/12/27/disabled_def.png", CreatedAt: FormatCreatedAt(env.h.clock.Now())},
		Payload: img1,
	}); !errors.Is(err, ErrRemoteNodeDisabled) {
		t.Fatalf("expected ErrRemoteNodeDisabled, got %v", err)
	}
	if env.remote.stats("node-a").Total() != 0 || env.h.blobs.Exists("2026/12/27/disabled_def.png") {
		t.Fatal("disabled default node must not emit outbound requests or silently fall back to local")
	}
}

// TestP4_WorkerResponseLostReuseTamperRejectAndCrashSafeStagingCleanup 覆盖验收项 2：
// 远端已写响应丢失复用不重复 PUT、内容篡改被 VerifyIntegrity 拒绝、清理暂存中断重启仅续清暂存、
// PauseAndDrain 世代栅栏阻断旧回写、退避重试与手动 RetryFailedJobs。
func TestP4_WorkerResponseLostReuseTamperRejectAndCrashSafeStagingCleanup(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeWebDAV,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	ctx := context.Background()
	img := makeValidPNG(t, 20, 20, color.RGBA{R: 77, G: 88, B: 99, A: 255})
	sum := sha256.Sum256(img)
	hexSum := hex.EncodeToString(sum[:])

	// 场景 1：远端已完整写入但响应丢失 -> 落暂存 -> worker 启动前先 VerifyIntegrity 命中复用，0 次重复 PUT！
	relLost := "2026/12/27/resp_lost.png"
	env.remote.putHook = func(_ context.Context, node RemoteNode, objectRel string, content []byte) (bool, error) {
		// 模拟远端实际上已保存完整字节，但在返回响应前断连。
		env.remote.putDirect(node.ID, objectRel, content)
		return true, context.DeadlineExceeded
	}
	saveRes, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta: MediaMetadata{
			Rel:       relLost,
			CreatedAt: FormatCreatedAt(env.h.clock.Now()),
			TaskID:    "task-lost",
			Extra:     map[string]any{"api_key_id": "key-1"},
		},
		Payload: img,
		SHA256:  hexSum,
	})
	if err != nil || !saveRes.Staged {
		t.Fatalf("expected staged fallback on response-lost: res=%+v err=%v", saveRes, err)
	}
	env.remote.putHook = nil
	env.remote.resetStats()

	if _, err := env.worker.DrainAllDue(ctx); err != nil {
		t.Fatalf("DrainAllDue response-lost failed: %v", err)
	}
	st := env.remote.stats("node-a")
	if st.Put != 0 || st.Verify != 1 {
		t.Fatalf("response-lost recovery must reuse via VerifyIntegrity with 0 PUTs, got put=%d verify=%d", st.Put, st.Verify)
	}
	metaLost, _ := env.h.catalog.Get(relLost)
	if !metaLost.WebDAV || metaLost.StagingAvailable || metaLost.FirstVerifiedAtS == nil || env.staging.Exists(relLost) {
		t.Fatalf("response-lost final state invalid: %+v stagingExists=%v", metaLost, env.staging.Exists(relLost))
	}

	// 场景 2A：远端目标路径已存在不同内容对象 -> worker 拒绝覆盖（0 PUT），远端原对象完整不被改写！
	relConflict := "2026/12/27/conflict.png"
	foreignBytes := []byte("foreign-user-important-file")
	env.remote.putDirect("node-a", relConflict, foreignBytes)
	env.remote.putHook = func(_ context.Context, _ RemoteNode, _ string, _ []byte) (bool, error) {
		return true, errors.New("temp fail to stage")
	}
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relConflict, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "task-conflict"},
		Payload: img,
	}); err != nil {
		t.Fatal(err)
	}
	env.remote.putHook = nil
	env.remote.resetStats()

	if _, err := env.worker.DrainAllDue(ctx); err != nil {
		t.Fatal(err)
	}
	if env.remote.stats("node-a").Put != 0 {
		t.Fatalf("conflict object must NOT be overwritten, got Put=%d", env.remote.stats("node-a").Put)
	}
	gotForeign, _, _ := env.remote.Get(ctx, RemoteNodeFromConfig(testNodeA()), relConflict, 0)
	if !bytes.Equal(gotForeign, foreignBytes) {
		t.Fatal("foreign remote object was modified!")
	}
	metaConflict, _ := env.h.catalog.Get(relConflict)
	if metaConflict.WebDAV || metaConflict.ReplicaStatus != ReplicaStatusSyncFailed {
		t.Fatalf("conflict item must be sync_failed and webdav=false: %+v", metaConflict)
	}

	// 场景 2B：PUT 返回 200 但远端返回篡改内容 -> VerifyIntegrity 拒绝，绝不置 webdav_available=true 或写 first_verified_at_s！
	relTamper := "2026/12/27/tamper.png"
	env.remote.putHook = func(_ context.Context, node RemoteNode, objectRel string, _ []byte) (bool, error) {
		env.remote.putDirect(node.ID, objectRel, []byte("corrupted-bytes-on-server"))
		return true, nil
	}
	saveTamper, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relTamper, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "task-tamper"},
		Payload: img,
	})
	if err != nil || !saveTamper.Staged {
		t.Fatalf("tampered upload must fall back to staging, res=%+v err=%v", saveTamper, err)
	}
	metaTamper, _ := env.h.catalog.Get(relTamper)
	if metaTamper.WebDAV || metaTamper.FirstVerifiedAtS != nil || !metaTamper.StagingAvailable {
		t.Fatalf("tampered upload must NOT mark webdav_available or first_verified_at_s: %+v", metaTamper)
	}
	// 清理掉篡改冲突对象以便后续测试干净
	env.remote.putHook = nil
	env.remote.deleteDirect("node-a", relTamper)
	_, _ = env.worker.DrainAllDue(ctx)

	// 场景 3：清理暂存阶段中断重启 -> 仅续办清理暂存（0 PUT、0 Verify），不重复上传，不删正式本地原图！
	relCrash := "2026/12/27/crash_cleanup.png"
	env.remote.putHook = func(_ context.Context, _ RemoteNode, _ string, _ []byte) (bool, error) {
		return true, errors.New("initial outage")
	}
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relCrash, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "task-crash"},
		Payload: img,
	}); err != nil {
		t.Fatal(err)
	}
	env.remote.putHook = nil

	// 注入崩溃：DB 提交 webdav_available=true + status=cleanup_staging 后、删除暂存文件前返回错误中断。
	env.worker.beforeStagingCleanupHook = func(_, _ string) error {
		return errors.New("simulated crash before staging unlink")
	}
	if _, err := env.worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	env.worker.beforeStagingCleanupHook = nil

	// 验证崩溃快照：DB 已切换 webdav_available=true 且暂存文件尚未删，job 停在 cleanup_staging。
	metaCrashMid, _ := env.h.catalog.Get(relCrash)
	if !metaCrashMid.WebDAV || !metaCrashMid.StagingAvailable || metaCrashMid.FirstVerifiedAtS == nil || !env.staging.Exists(relCrash) {
		t.Fatalf("mid-crash state unexpected: %+v stagingExists=%v", metaCrashMid, env.staging.Exists(relCrash))
	}
	savedFirstVerified := *metaCrashMid.FirstVerifiedAtS

	// 推进时钟使租约过期，模拟重启后新 worker 接管：必须 0 次 PUT、0 次 Verify，仅删除暂存文件并收口 succeeded！
	env.h.clock.Advance(2 * time.Minute)
	env.remote.resetStats()
	if _, err := env.worker.DrainAllDue(ctx); err != nil {
		t.Fatal(err)
	}
	if stCrash := env.remote.stats("node-a"); stCrash.Put != 0 || stCrash.Verify != 0 {
		t.Fatalf("cleanup_staging resume must perform 0 remote PUT/Verify, got %+v", stCrash)
	}
	if env.staging.Exists(relCrash) {
		t.Fatal("staging file must be removed after cleanup_staging resume")
	}
	metaCrashDone, _ := env.h.catalog.Get(relCrash)
	if metaCrashDone.StagingAvailable || !metaCrashDone.WebDAV || metaCrashDone.FirstVerifiedAtS == nil || *metaCrashDone.FirstVerifiedAtS != savedFirstVerified {
		t.Fatalf("post-crash-resume state unexpected: %+v", metaCrashDone)
	}

	// 场景 4：PauseAndDrain + generation fencing 防止恢复后陈旧在途任务写回 DB。
	relFence := "2026/12/27/fence.png"
	env.remote.putHook = func(_ context.Context, _ RemoteNode, _ string, _ []byte) (bool, error) {
		return true, errors.New("stage first")
	}
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relFence, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "task-fence"},
		Payload: img,
	}); err != nil {
		t.Fatal(err)
	}
	env.remote.putHook = nil

	reachedCommit := make(chan struct{})
	releaseCommit := make(chan struct{})
	env.worker.beforeCommitVerifyHook = func(_, _ string) {
		close(reachedCommit)
		<-releaseCommit
	}
	doneProc := make(chan struct{})
	go func() {
		defer close(doneProc)
		_, _ = env.worker.ProcessOnce(ctx)
	}()
	<-reachedCommit
	// 模拟维护/备份恢复触发 PauseAndDrain 推进 epoch，随后放行旧任务。
	drainDone := make(chan error, 1)
	go func() {
		drainDone <- env.worker.PauseAndDrain(ctx)
	}()
	time.Sleep(20 * time.Millisecond)
	close(releaseCommit)
	if err := <-drainDone; err != nil {
		t.Fatalf("PauseAndDrain failed: %v", err)
	}
	<-doneProc
	env.worker.beforeCommitVerifyHook = nil

	// 旧任务被 epoch 栅栏拦截，不得写回 webdav_available=true！
	metaFence, _ := env.h.catalog.Get(relFence)
	if metaFence.WebDAV || metaFence.FirstVerifiedAtS != nil {
		t.Fatalf("fenced stale worker must NOT write back to DB: %+v", metaFence)
	}
	env.worker.Resume()

	// 场景 5：指数退避耗尽转 failed -> GetSyncStatus 可见 -> RetryFailedJobs 手动重试恢复成功。
	env.remote.putHook = func(_ context.Context, _ RemoteNode, _ string, _ []byte) (bool, error) {
		return true, errors.New("persistent 502 error")
	}
	env.remote.deleteDirect("node-a", relFence)
	// 先推进时钟超过租约回收旧 running 任务并连续失败至 MaxAttempts=3。
	for i := 0; i < 4; i++ {
		env.h.clock.Advance(2 * time.Minute)
		_, _ = env.worker.ProcessOnce(ctx)
	}
	metaFenceFailed, _ := env.h.catalog.Get(relFence)
	if metaFenceFailed.ReplicaStatus != ReplicaStatusSyncFailed {
		t.Fatalf("expected relFence to enter sync_failed after exhausting retries, got %+v", metaFenceFailed)
	}
	statusFailed, err := env.worker.GetSyncStatus(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var fenceJobID string
	for _, fj := range statusFailed.FailedJobs {
		if fj.Rel == relFence {
			fenceJobID = fj.JobID
			break
		}
	}
	if fenceJobID == "" {
		t.Fatalf("expected relFence in GetSyncStatus.FailedJobs, got %+v", statusFailed)
	}
	env.remote.putHook = nil
	retried, err := env.worker.RetryFailedJobs(ctx, []string{fenceJobID})
	if err != nil || retried != 1 {
		t.Fatalf("RetryFailedJobs(%s) = %d err=%v, want 1", fenceJobID, retried, err)
	}
	if _, err := env.worker.DrainAllDue(ctx); err != nil {
		t.Fatal(err)
	}
	metaFenceAfter, _ := env.h.catalog.Get(relFence)
	if !metaFenceAfter.WebDAV || metaFenceAfter.ReplicaStatus != ReplicaStatusSynced {
		t.Fatalf("expected relFence synced after RetryFailedJobs, got %+v", metaFenceAfter)
	}
}

// TestP4_Q1ManualHistorySyncPaginationDedupAndPreservesLocal 覆盖验收项 3（Q1）：
// 切模式不自动上传旧图、手动分批扫描入队、进度统计、重复触发不重复上传、历史正式本地原图保留、已有失败任务独立保留。
func TestP4_Q1ManualHistorySyncPaginationDedupAndPreservesLocal(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       false,
		Mode:          config.ImageStorageModeLocal,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	ctx := context.Background()

	// 在 local 模式下生成 3 张有归属的本地图 + 1 张已同步图 + 1 张无归属孤立记录 + 1 张远端已过期记录。
	for i := 1; i <= 3; i++ {
		rel := fmt.Sprintf("2026/12/20/hist_%d.png", i)
		data := makeValidPNG(t, 16, 16, color.RGBA{R: uint8(i * 40), G: 60, B: 90, A: 255})
		if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
			Meta: MediaMetadata{
				Rel:       rel,
				CreatedAt: FormatCreatedAt(env.h.clock.Now()),
				TaskID:    fmt.Sprintf("task-h-%d", i),
				Extra:     map[string]any{"api_key_id": "key-owner-1"},
			},
			Payload: data,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 无归属孤立记录（无 OwnerKeyID / TaskID / caller_kind）不应被批量同步。
	orphanData := makeValidPNG(t, 16, 16, color.RGBA{R: 1, G: 2, B: 3, A: 255})
	if err := env.h.blobs.Save("2026/12/20/orphan.png", orphanData); err != nil {
		t.Fatal(err)
	}
	if err := env.h.catalog.Upsert(MediaMetadata{
		Rel:       "2026/12/20/orphan.png",
		Size:      int64(len(orphanData)),
		Local:     true,
		CreatedAt: FormatCreatedAt(env.h.clock.Now()),
	}); err != nil {
		t.Fatal(err)
	}
	// 已远端过期的图不应再被历史同步入队。
	expData := makeValidPNG(t, 16, 16, color.RGBA{R: 5, G: 6, B: 7, A: 255})
	if err := env.h.blobs.Save("2026/12/20/rem_exp.png", expData); err != nil {
		t.Fatal(err)
	}
	if err := env.h.catalog.Upsert(MediaMetadata{
		Rel:           "2026/12/20/rem_exp.png",
		Size:          int64(len(expData)),
		Local:         true,
		RemoteExpired: true,
		TaskID:        "task-exp",
		Extra:         map[string]any{"api_key_id": "key-owner-1"},
		CreatedAt:     FormatCreatedAt(env.h.clock.Now()),
	}); err != nil {
		t.Fatal(err)
	}

	// 切换至 both / webdav 模式不自动上传任何历史旧图！
	env.setConfig(config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	if processed, err := env.worker.DrainAllDue(ctx); err != nil || processed != 0 || env.remote.stats("node-a").Total() != 0 {
		t.Fatalf("mode switch must NOT auto-sync historical images: processed=%d stats=%+v", processed, env.remote.stats("node-a"))
	}

	// 管理员手动触发历史同步：仅 3 张有归属本地图入队。
	res1, err := env.worker.StartHistorySync(ctx, "node-a")
	if err != nil {
		t.Fatalf("StartHistorySync #1 failed: %v", err)
	}
	if res1.Enqueued != 3 || res1.SkippedUnowned != 1 || res1.SkippedExpired != 1 {
		t.Fatalf("StartHistorySync #1 unexpected: %+v", res1)
	}

	// 队列中尚在待处理时重复触发 -> 0 重复入队。
	res2, err := env.worker.StartHistorySync(ctx, "node-a")
	if err != nil {
		t.Fatalf("StartHistorySync #2 failed: %v", err)
	}
	if res2.Enqueued != 0 || res2.SkippedQueued != 3 {
		t.Fatalf("StartHistorySync #2 must skip queued items: %+v", res2)
	}

	// 执行后台补传并验证批次进度统计。
	if processed, err := env.worker.DrainAllDue(ctx); err != nil || processed != 3 {
		t.Fatalf("DrainAllDue history = %d err=%v", processed, err)
	}
	stBatch, err := env.worker.GetSyncStatus(ctx, res1.BatchID)
	if err != nil || stBatch.Batch == nil || stBatch.Batch.Total != 3 || stBatch.Batch.Succeeded != 3 {
		t.Fatalf("unexpected batch status: %+v err=%v", stBatch, err)
	}

	// 已全部同步后再次触发历史同步 -> 0 入队、0 重复 PUT，且全部历史正式本地原图完整保留！
	env.remote.resetStats()
	res3, err := env.worker.StartHistorySync(ctx, "node-a")
	if err != nil {
		t.Fatal(err)
	}
	if res3.Enqueued != 0 || res3.SkippedSynced != 3 {
		t.Fatalf("StartHistorySync #3 must skip already synced: %+v", res3)
	}
	if _, err := env.worker.DrainAllDue(ctx); err != nil {
		t.Fatal(err)
	}
	if env.remote.stats("node-a").Put != 0 {
		t.Fatalf("repeat history sync must make 0 PUTs, got %d", env.remote.stats("node-a").Put)
	}
	for i := 1; i <= 3; i++ {
		rel := fmt.Sprintf("2026/12/20/hist_%d.png", i)
		if !env.h.blobs.Exists(rel) {
			t.Fatalf("historical official local blob %s must remain intact", rel)
		}
		meta, _ := env.h.catalog.Get(rel)
		if !meta.Local || !meta.WebDAV || asString(meta.Extra["api_key_id"]) != "key-owner-1" {
			t.Fatalf("historical metadata corrupted: %+v", meta)
		}
	}
}

// TestP4_Q2SwitchBackToLocalOnDemandReadAndDisabledNodeZeroOutbound 覆盖验收项 4（Q2）：
// 切回 local 后不批量下载、本地可读旧图 0 远端请求、远端旧图按原绑定节点按需回读不改 first_verified_at_s、
// 禁用节点 0 出站且返回 ErrImageUnavailable / 503，恢复启用后 ReconcileRemoteReplicas 复核可用。
func TestP4_Q2SwitchBackToLocalOnDemandReadAndDisabledNodeZeroOutbound(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeWebDAV,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA(), testNodeB()},
	})
	ctx := context.Background()

	remoteImg := makeValidPNG(t, 32, 32, color.RGBA{R: 111, G: 222, B: 33, A: 255})
	localImg := makeValidPNG(t, 32, 32, color.RGBA{R: 44, G: 55, B: 66, A: 255})

	// 1. webdav 模式下上传远端独有图（绑定 node-a）。
	davRel := "2026/12/27/q2_remote.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: davRel, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "task-q2-dav", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: remoteImg,
	}); err != nil {
		t.Fatal(err)
	}
	metaBefore, _ := env.h.catalog.Get(davRel)
	origVerified := *metaBefore.FirstVerifiedAtS

	// 2. 切回 local 模式（保留 nodes 连接配置）。
	env.setConfig(config.ImageStorageConfig{
		Enabled:       false,
		Mode:          config.ImageStorageModeLocal,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA(), testNodeB()},
	})
	localRel := "2026/12/27/q2_local.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: localRel, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "task-q2-loc", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: localImg,
	}); err != nil {
		t.Fatal(err)
	}

	env.remote.resetStats()
	env.h.clock.Advance(48 * time.Hour)

	// 本地可读图不触碰远端（0 出站）。
	readLoc, err := env.replicas.ReadAuthorizedOriginal(ctx, localRel)
	if err != nil || readLoc.Source != "local" || !bytes.Equal(readLoc.Bytes, localImg) {
		t.Fatalf("local read failed: source=%q err=%v", readLoc.Source, err)
	}
	if env.remote.stats("node-a").Total() != 0 || env.remote.stats("node-b").Total() != 0 {
		t.Fatal("local-readable image must trigger 0 remote requests")
	}

	// 远端历史图按原绑定 node-a 按需回读，不写回 Blobs，不访问 node-b，不改写 first_verified_at_s！
	readDav, err := env.replicas.ReadAuthorizedOriginal(ctx, davRel)
	if err != nil || readDav.Source != "webdav" || !bytes.Equal(readDav.Bytes, remoteImg) {
		t.Fatalf("remote on-demand read failed: source=%q err=%v", readDav.Source, err)
	}
	if env.h.blobs.Exists(davRel) {
		t.Fatal("Q2 switch-back read must NOT batch-download into local blobs")
	}
	if env.remote.stats("node-a").Get != 1 || env.remote.stats("node-b").Total() != 0 {
		t.Fatalf("remote read stats mismatch: node-a=%+v node-b=%+v", env.remote.stats("node-a"), env.remote.stats("node-b"))
	}
	metaAfterRead, _ := env.h.catalog.Get(davRel)
	if *metaAfterRead.FirstVerifiedAtS != origVerified {
		t.Fatalf("read must NOT alter first_verified_at_s: want %d got %d", origVerified, *metaAfterRead.FirstVerifiedAtS)
	}

	// 3. 禁用 node-a -> 0 出站、返回 ErrImageUnavailable，索引与归属仍完整保留。
	env.remote.resetStats()
	disabledA := testNodeA()
	disabledA.Enabled = false
	env.setConfig(config.ImageStorageConfig{
		Enabled:       false,
		Mode:          config.ImageStorageModeLocal,
		DefaultNodeID: "node-b",
		Nodes:         []config.WebDAVNodeConfig{disabledA, testNodeB()},
	})
	if _, err := env.replicas.ReadAuthorizedOriginal(ctx, davRel); !errors.Is(err, ErrImageUnavailable) {
		t.Fatalf("disabled node must return ErrImageUnavailable, got %v", err)
	}
	if env.remote.stats("node-a").Total() != 0 || env.remote.stats("node-b").Total() != 0 {
		t.Fatalf("disabled node must make 0 outbound calls to any node: a=%+v b=%+v", env.remote.stats("node-a"), env.remote.stats("node-b"))
	}
	if mCheck, ok := env.h.catalog.Get(davRel); !ok || asString(mCheck.Extra["api_key_id"]) != "key-1" {
		t.Fatalf("unavailable image must keep catalog index and ownership: ok=%v meta=%+v", ok, mCheck)
	}

	// 4. 重新启用 node-a -> ReconcileRemoteReplicas 复核通过且不修改 first_verified_at_s，可恢复正常读取。
	env.setConfig(config.ImageStorageConfig{
		Enabled:       false,
		Mode:          config.ImageStorageModeLocal,
		DefaultNodeID: "node-b",
		Nodes:         []config.WebDAVNodeConfig{testNodeA(), testNodeB()},
	})
	env.h.clock.Advance(24 * time.Hour)
	recRes, err := env.worker.ReconcileRemoteReplicas(ctx, "node-a")
	if err != nil || recRes.Verified != 1 {
		t.Fatalf("ReconcileRemoteReplicas = %+v err=%v", recRes, err)
	}
	metaAfterRec, _ := env.h.catalog.Get(davRel)
	if *metaAfterRec.FirstVerifiedAtS != origVerified {
		t.Fatalf("ReconcileRemoteReplicas must NOT modify first_verified_at_s: want %d got %d", origVerified, *metaAfterRec.FirstVerifiedAtS)
	}
	readRecovered, err := env.replicas.ReadAuthorizedOriginal(ctx, davRel)
	if err != nil || !bytes.Equal(readRecovered.Bytes, remoteImg) {
		t.Fatalf("read after re-enable failed: %v", err)
	}

	// 5. ImageService 幂等 Base64 重放：远端节点禁用时返回 503 image_unavailable，绝不重提生成也不计费。
	var genCalls atomic.Int32
	svc := env.newImageService(t, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		genCalls.Add(1)
		return ProviderOutput{
			Images:        []ProviderImageOutput{{Bytes: remoteImg, ContentType: "image/png"}},
			UpstreamID:    "up-q2",
			OutboundCount: 1,
		}, nil
	}))
	env.setConfig(config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeWebDAV,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA(), testNodeB()},
	})
	if _, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-q2",
		IdempotencyKey: "idem-q2-b64",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "q2 b64 replay",
		ResponseFormat: "b64_json",
		N:              1,
	}); err != nil {
		t.Fatalf("initial webdav Execute failed: %v", err)
	}
	usageAfterGen := env.h.usageCount(t)
	env.remote.resetStats()
	env.setConfig(config.ImageStorageConfig{
		Enabled:       false,
		Mode:          config.ImageStorageModeLocal,
		DefaultNodeID: "node-b",
		Nodes:         []config.WebDAVNodeConfig{disabledA, testNodeB()},
	})
	_, replayErr := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-q2",
		IdempotencyKey: "idem-q2-b64",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "q2 b64 replay",
		ResponseFormat: "b64_json",
		N:              1,
	})
	assertServiceErr(t, replayErr, http.StatusServiceUnavailable, ErrCodeImageUnavailable)
	if genCalls.Load() != 1 || env.h.usageCount(t) != usageAfterGen || env.remote.stats("node-a").Total() != 0 {
		t.Fatalf("disabled node replay must not re-generate, re-bill or call disabled node: genCalls=%d usage=%d remote=%+v",
			genCalls.Load(), env.h.usageCount(t), env.remote.stats("node-a"))
	}
}

// TestP4_Q3MultiNodeSwitchIsolationAndReferenceGuard 覆盖验收项 5（Q3）：
// 双节点切换不改旧图与旧队列绑定、HasNodeReferences 与 ValidateNodeMutation 拦截有引用节点的删除或 URL/RootPath 修改。
func TestP4_Q3MultiNodeSwitchIsolationAndReferenceGuard(t *testing.T) {
	nodeA := testNodeA()
	nodeB := testNodeB()
	nodeC := config.WebDAVNodeConfig{
		ID:       "node-c",
		Name:     "未引用节点 C",
		URL:      "https://dav-c.internal.example/dav",
		RootPath: "unused_c",
		Username: "c",
		Password: "secret-c",
		Enabled:  true,
	}

	cfgA := config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{nodeA, nodeB, nodeC},
	}
	env := newP4TestEnv(t, cfgA)
	ctx := context.Background()
	imgA := makeValidPNG(t, 16, 16, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	imgB := makeValidPNG(t, 16, 16, color.RGBA{R: 90, G: 80, B: 70, A: 255})

	// 在默认节点 node-a 下保存图 1（队列待补传至 node-a）。
	relA := "2026/12/27/q3_from_a.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relA, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "t-a", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: imgA,
	}); err != nil {
		t.Fatal(err)
	}

	// 切换默认节点到 node-b，并保存图 2。
	cfgB := cfgA
	cfgB.DefaultNodeID = "node-b"
	env.setConfig(cfgB)

	relB := "2026/12/27/q3_from_b.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relB, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "t-b", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: imgB,
	}); err != nil {
		t.Fatal(err)
	}

	// 后台补传必须把 relA 发往原绑定 node-a、把 relB 发往 node-b，绝不改绑！
	if _, err := env.worker.DrainAllDue(ctx); err != nil {
		t.Fatal(err)
	}
	if !env.remote.hasObject("node-a", relA) || env.remote.hasObject("node-b", relA) {
		t.Fatal("relA must be uploaded ONLY to its original bound node-a")
	}
	if !env.remote.hasObject("node-b", relB) || env.remote.hasObject("node-a", relB) {
		t.Fatal("relB must be uploaded ONLY to node-b")
	}

	// Q3 引用检查与配置变更拦截：
	refA, err := env.replicas.HasNodeReferences(ctx, "node-a")
	if err != nil || !refA.HasReferences || refA.GalleryItems != 1 {
		t.Fatalf("HasNodeReferences(node-a) = %+v err=%v", refA, err)
	}
	refC, err := env.replicas.HasNodeReferences(ctx, "node-c")
	if err != nil || refC.HasReferences {
		t.Fatalf("HasNodeReferences(node-c) = %+v err=%v", refC, err)
	}

	// 拒绝删除仍有引用的 node-a。
	delA := cfgB
	delA.Nodes = []config.WebDAVNodeConfig{nodeB, nodeC}
	if err := env.replicas.ValidateNodeMutation(ctx, cfgB, delA); !errors.Is(err, ErrNodeHasReferences) {
		t.Fatalf("deleting referenced node-a must fail with ErrNodeHasReferences, got %v", err)
	}

	// 拒绝修改仍有引用的 node-a 的 RootPath / URL。
	movedA := nodeA
	movedA.RootPath = "different_root"
	moveCfg := cfgB
	moveCfg.Nodes = []config.WebDAVNodeConfig{movedA, nodeB, nodeC}
	if err := env.replicas.ValidateNodeMutation(ctx, cfgB, moveCfg); !errors.Is(err, ErrNodeHasReferences) {
		t.Fatalf("changing RootPath of referenced node-a must fail with ErrNodeHasReferences, got %v", err)
	}

	// 允许更新 node-a 密码/名称/启停，且允许删除无引用的 node-c。
	updatedA := nodeA
	updatedA.Password = "NewRotatedPassword#999"
	updatedA.Name = "主节点 A（已换密）"
	okCfg := cfgB
	okCfg.Nodes = []config.WebDAVNodeConfig{updatedA, nodeB}
	if err := env.replicas.ValidateNodeMutation(ctx, cfgB, okCfg); err != nil {
		t.Fatalf("rotating password on node-a and deleting unused node-c should succeed, got %v", err)
	}
}

// TestP4_Q4IndependentRetentionChannelsAndProtections 覆盖验收项 6（Q4）：
// 默认关闭远端清理 0 删除；开启后三条保留期互不干扰、保护 both 未同步唯一正式本地副本与暂存唯一副本、
// 远端删前校验摘要拒绝篡改文件、网络失败先 Head 复核、remote_expired 永不再补传、清缩略图不影响原图、
// 且本地过期但远端可读时 Gallery.ListStrict 绝不误标 Expired=true。
func TestP4_Q4IndependentRetentionChannelsAndProtections(t *testing.T) {
	day0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:                true,
		Mode:                   config.ImageStorageModeBoth,
		DefaultNodeID:          "node-a",
		Nodes:                  []config.WebDAVNodeConfig{testNodeA()},
		LocalRetentionDays:     15,
		WebDAVRetentionDays:    0,
		ThumbnailRetentionDays: 7,
		WebDAVAutoCleanup:      false,
	})
	env.h.clock.Set(day0)
	ctx := context.Background()

	imgSynced := makeValidPNG(t, 40, 40, color.RGBA{R: 10, G: 100, B: 200, A: 255})
	imgUnsyncedBoth := makeValidPNG(t, 40, 40, color.RGBA{R: 200, G: 100, B: 10, A: 255})
	imgStaged := makeValidPNG(t, 40, 40, color.RGBA{R: 100, G: 200, B: 10, A: 255})
	imgTampered := makeValidPNG(t, 40, 40, color.RGBA{R: 50, G: 50, B: 220, A: 255})
	imgNetFail := makeValidPNG(t, 40, 40, color.RGBA{R: 220, G: 50, B: 50, A: 255})

	// 1. 保存并同步 imgSynced、imgTampered、imgNetFail（both 模式）。
	for _, tc := range []struct {
		rel  string
		data []byte
		tid  string
	}{
		{"2026/01/01/synced.png", imgSynced, "t-synced"},
		{"2026/01/01/tampered.png", imgTampered, "t-tampered"},
		{"2026/01/01/netfail.png", imgNetFail, "t-netfail"},
	} {
		if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
			Meta:    MediaMetadata{Rel: tc.rel, CreatedAt: FormatCreatedAt(day0), TaskID: tc.tid, Extra: map[string]any{"api_key_id": "key-1"}},
			Payload: tc.data,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.worker.DrainAllDue(ctx); err != nil {
		t.Fatal(err)
	}

	// 2. 保存 both 未同步唯一正式本地图（不跑 worker）。
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: "2026/01/01/unsynced_both.png", CreatedAt: FormatCreatedAt(day0), TaskID: "t-unsynced", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: imgUnsyncedBoth,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. webdav 模式远端故障保存私有暂存唯一副本。
	env.setConfig(config.ImageStorageConfig{
		Enabled:                true,
		Mode:                   config.ImageStorageModeWebDAV,
		DefaultNodeID:          "node-a",
		Nodes:                  []config.WebDAVNodeConfig{testNodeA()},
		LocalRetentionDays:     15,
		WebDAVRetentionDays:    0,
		ThumbnailRetentionDays: 7,
		WebDAVAutoCleanup:      false,
	})
	env.remote.putHook = func(_ context.Context, _ RemoteNode, _ string, _ []byte) (bool, error) {
		return true, errors.New("offline")
	}
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: "2026/01/01/staged_only.png", CreatedAt: FormatCreatedAt(day0), TaskID: "t-staged", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: imgStaged,
	}); err != nil {
		t.Fatal(err)
	}
	env.remote.putHook = nil

	// 为 synced.png 生成缩略图，并将缓存 mtime 设为 day0。
	if _, _, _, err := env.replicas.ReadOrGenerateThumbnail(ctx, "2026/01/01/synced.png"); err != nil {
		t.Fatalf("ReadOrGenerateThumbnail failed: %v", err)
	}
	thumbPath, _ := env.thumbs.PathFor("2026/01/01/synced.png")
	_ = os.Chtimes(thumbPath, day0, day0)

	// 插入一条无归属远端记录（验证远端自动清理绝不误删无归属文件）。
	t0 := day0.Unix()
	sumUnowned := sha256.Sum256(imgSynced)
	env.remote.putDirect("node-a", "2026/01/01/unowned.png", imgSynced)
	if err := env.h.catalog.Upsert(MediaMetadata{
		Rel:              "2026/01/01/unowned.png",
		Size:             int64(len(imgSynced)),
		SHA256:           hex.EncodeToString(sumUnowned[:]),
		Storage:          "webdav",
		Local:            false,
		WebDAV:           true,
		WebDAVNodeID:     "node-a",
		RemoteObjectPath: "2026/01/01/unowned.png",
		FirstVerifiedAtS: &t0,
		ReplicaStatus:    ReplicaStatusSynced,
		CreatedAt:        FormatCreatedAt(day0),
	}); err != nil {
		t.Fatal(err)
	}

	// 验证 A：默认关闭远端自动清理 -> 即使时间推进 400 天，远端清理 0 出站 0 删除！
	env.h.clock.Set(day0.Add(400 * 24 * time.Hour))
	env.remote.resetStats()
	remOff, err := env.retention.RunRemoteRetention(ctx)
	if err != nil || remOff.Enabled || remOff.Removed != 0 || env.remote.stats("node-a").Total() != 0 {
		t.Fatalf("disabled remote cleanup must make 0 outbound/delete: rep=%+v stats=%+v err=%v", remOff, env.remote.stats("node-a"), err)
	}

	// 验证 B：推进至第 16 天（本地 15 天已到期，缩略图 7 天已到期，远端设 30 天尚未到期）：
	day16 := day0.Add(16 * 24 * time.Hour)
	env.h.clock.Set(day16)
	env.setConfig(config.ImageStorageConfig{
		Enabled:                true,
		Mode:                   config.ImageStorageModeBoth,
		DefaultNodeID:          "node-a",
		Nodes:                  []config.WebDAVNodeConfig{testNodeA()},
		LocalRetentionDays:     15,
		WebDAVRetentionDays:    30,
		ThumbnailRetentionDays: 7,
		WebDAVAutoCleanup:      true,
	})

	rep16, err := env.retention.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce day16 failed: %v", err)
	}
	// 本地已同步的 3 张图被清本地；unsynced_both 被保护；staged_only 隔离不受影响；缩略图被清 1 张；远端 0 删除。
	if rep16.Local.Removed != 3 || rep16.Local.ProtectedUnsynced != 1 {
		t.Fatalf("day16 local retention unexpected: %+v", rep16.Local)
	}
	if rep16.Remote.Removed != 0 {
		t.Fatalf("day16 remote retention must remove 0, got %+v", rep16.Remote)
	}
	if rep16.Thumbnails.Removed != 1 {
		t.Fatalf("day16 thumbnail cleanup expected 1 removed, got %+v", rep16.Thumbnails)
	}
	if !env.h.blobs.Exists("2026/01/01/unsynced_both.png") {
		t.Fatal("unsynced both unique official local copy must be protected!")
	}
	if !env.staging.Exists("2026/01/01/staged_only.png") {
		t.Fatal("staged unique copy must be protected from local retention!")
	}
	// 本地已过期但远端可读的 synced.png：Gallery.ListStrict 绝不可误标 Expired=true，且可按原路径回读！
	gal := Gallery{Catalog: env.h.catalog, Tags: env.h.tags, Blobs: env.h.blobs, Replicas: env.replicas}
	listResp, err := gal.ListStrict(ctx, ListQuery{
		RetentionDays:       15,
		WebDAVRetentionDays: 30,
		WebDAVAutoCleanup:   true,
		Now:                 day16,
	})
	if err != nil {
		t.Fatal(err)
	}
	var foundSynced *MediaMetadata
	for i := range listResp.Items {
		if listResp.Items[i].Rel == "2026/01/01/synced.png" {
			foundSynced = &listResp.Items[i]
			break
		}
	}
	if foundSynced == nil {
		t.Fatal("synced.png missing from ListStrict")
	}
	if foundSynced.Expired || !foundSynced.LocalExpired || !foundSynced.WebDAV || foundSynced.RemoteExpiresInSeconds == nil || *foundSynced.RemoteExpiresInSeconds <= 0 {
		t.Fatalf("local-expired + remote-available item must NOT be marked Expired=true: %+v", *foundSynced)
	}
	readBack, err := env.replicas.ReadAuthorizedOriginal(ctx, "2026/01/01/synced.png")
	if err != nil || readBack.Source != "webdav" || !bytes.Equal(readBack.Bytes, imgSynced) {
		t.Fatalf("reading local-expired image from verified remote failed: source=%q err=%v", readBack.Source, err)
	}

	// 验证 C：推进至第 31 天（远端 30 天到期）：
	//   - tampered.png 远端被换成陌生字节 -> VerifyIntegrity 不符，拒绝删除！
	//   - unowned.png 无归属 -> 拒绝删除！
	//   - netfail.png 首次 Delete 断网且 Head 仍存在 -> 不误标 remote_expired！
	//   - synced.png 正常校验通过并删除 -> 置 webdav_available=false, remote_expired=true！
	env.remote.putDirect("node-a", "2026/01/01/tampered.png", []byte("someone-elses-file-do-not-delete"))
	netFailPhase := 1
	env.remote.deleteHook = func(_ context.Context, node RemoteNode, rel string) (bool, error) {
		if rel == "2026/01/01/netfail.png" {
			if netFailPhase == 1 {
				// 阶段 1：网络失败且远端仍存在。
				return false, errors.New("connection reset before delete")
			}
			// 阶段 2：远端实际已删除但响应丢失，需由 Head 复核确认 404。
			env.remote.deleteDirect(node.ID, rel)
			return false, errors.New("connection reset after delete")
		}
		env.remote.deleteDirect(node.ID, rel)
		return true, nil
	}

	day31 := day0.Add(31 * 24 * time.Hour)
	env.h.clock.Set(day31)
	rem31, err := env.retention.RunRemoteRetention(ctx)
	if err != nil {
		t.Fatalf("RunRemoteRetention day31 failed: %v", err)
	}
	if rem31.Removed != 1 || rem31.ProtectedMismatch != 1 || rem31.ProtectedUnowned != 1 || rem31.Errors != 1 {
		t.Fatalf("day31 remote retention unexpected: %+v", rem31)
	}
	if !env.remote.hasObject("node-a", "2026/01/01/tampered.png") {
		t.Fatal("tampered/foreign remote file MUST NOT be deleted!")
	}
	if !env.remote.hasObject("node-a", "2026/01/01/unowned.png") {
		t.Fatal("unowned remote file MUST NOT be deleted!")
	}
	mNetFail1, _ := env.h.catalog.Get("2026/01/01/netfail.png")
	if !mNetFail1.WebDAV || mNetFail1.RemoteExpired {
		t.Fatalf("netfail when still exists on Head must NOT be marked expired: %+v", mNetFail1)
	}
	mSyncedExp, _ := env.h.catalog.Get("2026/01/01/synced.png")
	if mSyncedExp.WebDAV || !mSyncedExp.RemoteExpired || mSyncedExp.ReplicaStatus != ReplicaStatusExpired {
		t.Fatalf("synced.png after remote expiry unexpected: %+v", mSyncedExp)
	}

	// 阶段 2：netfail.png 删除断网但 Head 确认已 404 -> 正确收口 remote_expired=true！
	netFailPhase = 2
	rem31b, err := env.retention.RunRemoteRetention(ctx)
	if err != nil || rem31b.Removed != 1 {
		t.Fatalf("day31 phase 2 Head-confirmed delete failed: %+v err=%v", rem31b, err)
	}
	mNetFail2, _ := env.h.catalog.Get("2026/01/01/netfail.png")
	if mNetFail2.WebDAV || !mNetFail2.RemoteExpired {
		t.Fatalf("netfail after Head-confirmed 404 must be remote_expired=true: %+v", mNetFail2)
	}

	// 验证 D：已主动过期（remote_expired=true）的条目永不再被历史同步或 worker 补传！
	env.remote.deleteHook = nil
	env.remote.resetStats()
	if err := env.h.blobs.Save("2026/01/01/synced.png", imgSynced); err != nil {
		t.Fatal(err)
	}
	_, _, _ = env.h.catalog.ReconcileLocalBlobs(ctx, env.h.blobs)
	hsRes, err := env.worker.StartHistorySync(ctx, "node-a")
	if err != nil {
		t.Fatal(err)
	}
	if hsRes.SkippedExpired < 1 {
		t.Fatalf("expected remote_expired item to be skipped by history sync: %+v", hsRes)
	}
}

// TestP4_Q5FirstVerifiedAtWriteOnceAndExact90DayBoundary 覆盖验收项 7（Q5）：
// 第 0 天生成旧图 -> 第 100 天首次上传核验 -> 设远端保留 90 天 ->
// 第 189 天不得清理、第 190 天进入候选并清理；重复同步/复核/读取/Upsert 均不重置 first_verified_at_s，
// 原始 CreatedAt 与本地到期日完全不变。
func TestP4_Q5FirstVerifiedAtWriteOnceAndExact90DayBoundary(t *testing.T) {
	day0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:                false,
		Mode:                   config.ImageStorageModeLocal,
		DefaultNodeID:          "node-a",
		Nodes:                  []config.WebDAVNodeConfig{testNodeA()},
		LocalRetentionDays:     15,
		WebDAVRetentionDays:    0,
		ThumbnailRetentionDays: 15,
		WebDAVAutoCleanup:      false,
	})
	env.h.clock.Set(day0)
	ctx := context.Background()

	img := makeValidPNG(t, 24, 24, color.RGBA{R: 123, G: 45, B: 67, A: 255})
	rel := "2026/01/01/q5_old_image.png"
	origCreatedStr := FormatCreatedAt(day0)

	// Day 0：本地模式落库（未上传远端 -> first_verified_at_s 必须为 nil）。
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta: MediaMetadata{
			Rel:       rel,
			CreatedAt: origCreatedStr,
			TaskID:    "task-q5",
			Extra:     map[string]any{"api_key_id": "key-q5"},
		},
		Payload: img,
	}); err != nil {
		t.Fatal(err)
	}
	metaDay0, _ := env.h.catalog.Get(rel)
	if metaDay0.FirstVerifiedAtS != nil {
		t.Fatalf("unverified image must have nil FirstVerifiedAtS, got %v", *metaDay0.FirstVerifiedAtS)
	}

	// Day 100：开启 WebDAV 并首次手动同步上传且核验成功（即使此时清理关闭也必须记录 first_verified_at_s！）。
	day100 := day0.Add(100 * 24 * time.Hour)
	env.h.clock.Set(day100)
	env.setConfig(config.ImageStorageConfig{
		Enabled:                true,
		Mode:                   config.ImageStorageModeBoth,
		DefaultNodeID:          "node-a",
		Nodes:                  []config.WebDAVNodeConfig{testNodeA()},
		LocalRetentionDays:     15,
		WebDAVRetentionDays:    90,
		ThumbnailRetentionDays: 15,
		WebDAVAutoCleanup:      false,
	})
	if _, err := env.worker.StartHistorySync(ctx, "node-a"); err != nil {
		t.Fatal(err)
	}
	if processed, err := env.worker.DrainAllDue(ctx); err != nil || processed != 1 {
		t.Fatalf("Day 100 sync failed: processed=%d err=%v", processed, err)
	}
	metaDay100, _ := env.h.catalog.Get(rel)
	if metaDay100.FirstVerifiedAtS == nil || *metaDay100.FirstVerifiedAtS != day100.Unix() {
		t.Fatalf("FirstVerifiedAtS = %v, want %d", metaDay100.FirstVerifiedAtS, day100.Unix())
	}
	if metaDay100.CreatedAt != origCreatedStr {
		t.Fatalf("CreatedAt changed: got %q want %q", metaDay100.CreatedAt, origCreatedStr)
	}

	// Day 150：重复历史同步、远端复核、读取、甚至带更晚时间戳的 Catalog.Upsert —— 均绝不得改写 first_verified_at_s！
	day150 := day0.Add(150 * 24 * time.Hour)
	env.h.clock.Set(day150)
	_, _ = env.worker.StartHistorySync(ctx, "node-a")
	_, _ = env.worker.ReconcileRemoteReplicas(ctx, "node-a")
	_, _ = env.replicas.ReadAuthorizedOriginal(ctx, rel)

	laterTS := day150.Unix()
	attemptOverwrite := metaDay100
	attemptOverwrite.FirstVerifiedAtS = &laterTS
	attemptOverwrite.FirstVerifiedAt = day150.Format(time.RFC3339)
	if err := env.h.catalog.Upsert(attemptOverwrite); err != nil {
		t.Fatal(err)
	}

	metaDay150, _ := env.h.catalog.Get(rel)
	if metaDay150.FirstVerifiedAtS == nil || *metaDay150.FirstVerifiedAtS != day100.Unix() {
		t.Fatalf("first_verified_at_s was mutated! got %v want %d", metaDay150.FirstVerifiedAtS, day100.Unix())
	}

	// 开启远端自动清理，设置远端保留 90 天。
	env.setConfig(config.ImageStorageConfig{
		Enabled:                true,
		Mode:                   config.ImageStorageModeBoth,
		DefaultNodeID:          "node-a",
		Nodes:                  []config.WebDAVNodeConfig{testNodeA()},
		LocalRetentionDays:     15,
		WebDAVRetentionDays:    90,
		ThumbnailRetentionDays: 15,
		WebDAVAutoCleanup:      true,
	})

	// Day 189（首次核验后第 89 天，差 1 天才满 90 天）：绝不得进入候选或清理！
	day189 := day0.Add(189 * 24 * time.Hour)
	env.h.clock.Set(day189)
	rep189, err := env.retention.RunRemoteRetention(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep189.Candidates != 0 || rep189.Removed != 0 {
		t.Fatalf("Day 189 (89d after first verify) MUST NOT clean remote: %+v", rep189)
	}
	if !env.remote.hasObject("node-a", rel) {
		t.Fatal("Day 189 remote object was prematurely deleted!")
	}
	// 验证 ListStrict 的远端剩余秒数约等于 1 天且原始本地到期仍按 Day 0 计算。
	gal := Gallery{Catalog: env.h.catalog, Tags: env.h.tags, Blobs: env.h.blobs}
	list189, err := gal.ListStrict(ctx, ListQuery{
		RetentionDays:       15,
		WebDAVRetentionDays: 90,
		WebDAVAutoCleanup:   true,
		Now:                 day189,
	})
	if err != nil || len(list189.Items) != 1 {
		t.Fatalf("ListStrict day189 = %+v err=%v", list189, err)
	}
	it189 := list189.Items[0]
	if it189.Expired || it189.RemoteExpiresInSeconds == nil || *it189.RemoteExpiresInSeconds != 86400 {
		t.Fatalf("Day 189 expiry projection unexpected: expired=%v remSecs=%v", it189.Expired, it189.RemoteExpiresInSeconds)
	}
	if it189.ExpiresInSeconds == nil || *it189.ExpiresInSeconds != 0 || it189.CreatedAt != origCreatedStr {
		t.Fatalf("Day 189 local created_at / expiry altered: created=%q localSecs=%v", it189.CreatedAt, it189.ExpiresInSeconds)
	}

	// Day 190（首次核验后正好满 90 天）：进入候选并清理远端副本，保留原始 CreatedAt 与 FirstVerifiedAtS！
	day190 := day0.Add(190 * 24 * time.Hour)
	env.h.clock.Set(day190)
	rep190, err := env.retention.RunRemoteRetention(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep190.Candidates != 1 || rep190.Removed != 1 {
		t.Fatalf("Day 190 (90d after first verify) must clean remote: %+v", rep190)
	}
	if env.remote.hasObject("node-a", rel) {
		t.Fatal("Day 190 remote object should have been deleted")
	}
	metaDay190, _ := env.h.catalog.Get(rel)
	if metaDay190.WebDAV || !metaDay190.RemoteExpired || metaDay190.CreatedAt != origCreatedStr || *metaDay190.FirstVerifiedAtS != day100.Unix() {
		t.Fatalf("Day 190 final metadata unexpected: %+v", metaDay190)
	}
}

// TestP4_ReconcileLocalAndStagingBlobs 验证 P4 感知的 ReconcileLocalBlobs 与 ReconcileStagingBlobs：
// 本地巡检绝不把待补传暂存条目误降级为 missing_local，暂存巡检准确识别完好/篡改/缺失。
func TestP4_ReconcileLocalAndStagingBlobs(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeWebDAV,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	ctx := context.Background()
	img := makeValidPNG(t, 16, 16, color.RGBA{R: 5, G: 50, B: 150, A: 255})

	env.remote.putHook = func(_ context.Context, _ RemoteNode, _ string, _ []byte) (bool, error) {
		return true, errors.New("offline")
	}
	rel := "2026/12/27/staged_reconcile.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: rel, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "t-rec", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: img,
	}); err != nil {
		t.Fatal(err)
	}

	// ReconcileLocalBlobs 遇到 staging_available=true 时必须保留 pending_sync，绝不误标 missing_local。
	if _, _, err := env.h.catalog.ReconcileLocalBlobs(ctx, env.h.blobs); err != nil {
		t.Fatal(err)
	}
	meta1, _ := env.h.catalog.Get(rel)
	if meta1.ReplicaStatus != ReplicaStatusPendingSync || !meta1.StagingAvailable {
		t.Fatalf("ReconcileLocalBlobs clobbered staged item: %+v", meta1)
	}

	// ReconcileStagingBlobs 核验暂存完好。
	avail, missing, err := env.h.catalog.ReconcileStagingBlobs(ctx, env.staging)
	if err != nil || avail != 1 || missing != 0 {
		t.Fatalf("ReconcileStagingBlobs intact = avail:%d missing:%d err:%v", avail, missing, err)
	}

	// 篡改暂存文件 -> 核验失败标 staging_available=false, replica_status=missing_local。
	if err := env.staging.Save(rel, []byte("corrupted-staging")); err != nil {
		t.Fatal(err)
	}
	avail, missing, err = env.h.catalog.ReconcileStagingBlobs(ctx, env.staging)
	if err != nil || avail != 0 || missing != 1 {
		t.Fatalf("ReconcileStagingBlobs tampered = avail:%d missing:%d err:%v", avail, missing, err)
	}
	meta2, _ := env.h.catalog.Get(rel)
	if meta2.StagingAvailable || meta2.ReplicaStatus != ReplicaStatusMissingLocal {
		t.Fatalf("tampered staging must be marked unavailable/missing_local: %+v", meta2)
	}

	// 补回正确暂存文件 -> 恢复 staging_available=true, replica_status=pending_sync。
	if err := env.staging.Save(rel, img); err != nil {
		t.Fatal(err)
	}
	avail, missing, err = env.h.catalog.ReconcileStagingBlobs(ctx, env.staging)
	if err != nil || avail != 1 || missing != 0 {
		t.Fatalf("ReconcileStagingBlobs restored = avail:%d missing:%d err:%v", avail, missing, err)
	}
	meta3, _ := env.h.catalog.Get(rel)
	if !meta3.StagingAvailable || meta3.ReplicaStatus != ReplicaStatusPendingSync {
		t.Fatalf("restored staging item unexpected: %+v", meta3)
	}
}

// TestP4_StartupRecoveryWithWebDAVStagedResultSaved 验证 ImageService.RecoverOnStartup 与
// ensureCatalogEntriesForSaved / discoverPreservedGalleryRefs 在 webdav 暂存模式下无需本地正式目录即可正确恢复并唯一结算。
func TestP4_StartupRecoveryWithWebDAVStagedResultSaved(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeWebDAV,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	ctx := context.Background()
	img := makeValidPNG(t, 24, 24, color.RGBA{R: 60, G: 120, B: 180, A: 255})

	env.remote.putHook = func(_ context.Context, _ RemoteNode, _ string, _ []byte) (bool, error) {
		return true, errors.New("temporary outage during first upload")
	}
	svc := env.newImageService(t, ChannelExecutorFunc(func(ctx context.Context, req ProviderRequest) (ProviderOutput, error) {
		return ProviderOutput{
			Images:        []ProviderImageOutput{{Bytes: img, ContentType: "image/png"}},
			UpstreamID:    "up-rec-webdav",
			OutboundCount: 1,
		}, nil
	}))
	// 注入：写入 result_saved 后、完成唯一结算前模拟进程崩溃。
	svc.afterResultSavedHook = func(taskID string) error {
		return errors.New("simulated crash after result_saved")
	}
	if _, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-rec",
		IdempotencyKey: "idem-rec-webdav",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "crash after result_saved in webdav staged mode",
		ResponseFormat: "b64_json",
		N:              1,
	}); err == nil {
		t.Fatal("expected simulated crash error")
	}
	if env.h.usageCount(t) != 0 {
		t.Fatalf("usage before startup recovery = %d, want 0", env.h.usageCount(t))
	}

	// 模拟进程重启并执行 RecoverOnStartup：图片仅在 Staging 中（不在 Blobs），仍必须完成唯一结算！
	svc.afterResultSavedHook = nil
	summary, err := svc.RecoverOnStartup(ctx)
	if err != nil {
		t.Fatalf("RecoverOnStartup failed for webdav staged result_saved: %v", err)
	}
	if summary.FinalizedSucceeded != 1 {
		t.Fatalf("FinalizedSucceeded = %d, want 1 (summary=%+v)", summary.FinalizedSucceeded, summary)
	}
	if env.h.usageCount(t) != 1 {
		t.Fatalf("usage after startup recovery = %d, want 1", env.h.usageCount(t))
	}

	// 重启后幂等重放（b64_json）从 Staging 读回完全相同字节，且不重复计费。
	replay, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-rec",
		IdempotencyKey: "idem-rec-webdav",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "crash after result_saved in webdav staged mode",
		ResponseFormat: "b64_json",
		N:              1,
	})
	if err != nil || !replay.Replayed {
		t.Fatalf("replay after webdav staged recovery failed: replayed=%v err=%v", replay.Replayed, err)
	}
	raw, err := base64.StdEncoding.DecodeString(replay.Data[0].B64JSON)
	if err != nil || !bytes.Equal(raw, img) {
		t.Fatalf("replay bytes mismatch: err=%v", err)
	}
	if env.h.usageCount(t) != 1 {
		t.Fatalf("usage after replay = %d, want 1", env.h.usageCount(t))
	}
}

// failingDeleteBlobStore 包装正常 BlobStore，仅在 Delete 时注入指定错误（如带本地绝对路径的 *os.PathError）。
type failingDeleteBlobStore struct {
	BlobStore
	delErr error
}

func (f *failingDeleteBlobStore) Delete(string) error {
	return f.delErr
}

// TestP4_F02_LeaseMinimumAndStaleWorkerCASGuard 覆盖 F-02：
// 1. 默认租约 >= 180s 且随 uploadTimeout+2*verifyTimeout+30s 自动抬升；
// 2. 旧 worker 超时失联后回写（retryOrFailJob / failJobPermanent / commitVerifiedAndCleanup / finishStagingCleanup）
//    必须先 CAS 更新 jm_media_sync_jobs 并检查 RowsAffected==1，绝不可覆写已被其他协程同步成功或已过期的 jm_gallery_items。
func TestP4_F02_LeaseMinimumAndStaleWorkerCASGuard(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	ctx := context.Background()

	// 1. 验证租约下限抬升规则。
	wDefault, err := NewMediaSyncWorker(MediaSyncWorkerConfig{
		SQLStore:      env.h.sqlStore,
		Catalog:       env.h.catalog,
		Blobs:         env.h.blobs,
		Staging:       env.staging,
		Remote:        env.remote,
		StorageConfig: env.replicas.StorageConfig,
	})
	if err != nil {
		t.Fatal(err)
	}
	if wDefault.leaseDuration != 180*time.Second {
		t.Fatalf("default leaseDuration = %v, want 180s", wDefault.leaseDuration)
	}

	wLargeTimeouts, err := NewMediaSyncWorker(MediaSyncWorkerConfig{
		SQLStore:      env.h.sqlStore,
		Catalog:       env.h.catalog,
		Blobs:         env.h.blobs,
		Staging:       env.staging,
		Remote:        env.remote,
		StorageConfig: env.replicas.StorageConfig,
		UploadTimeout: 120 * time.Second,
		VerifyTimeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := 270 * time.Second; wLargeTimeouts.leaseDuration != want {
		t.Fatalf("lifted leaseDuration = %v, want %v", wLargeTimeouts.leaseDuration, want)
	}

	wShortCustom, err := NewMediaSyncWorker(MediaSyncWorkerConfig{
		SQLStore:      env.h.sqlStore,
		Catalog:       env.h.catalog,
		Blobs:         env.h.blobs,
		Staging:       env.staging,
		Remote:        env.remote,
		StorageConfig: env.replicas.StorageConfig,
		UploadTimeout: 1 * time.Second,
		VerifyTimeout: 1 * time.Second,
		LeaseDuration: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if wShortCustom.leaseDuration != 10*time.Second {
		t.Fatalf("custom short leaseDuration = %v, want 10s", wShortCustom.leaseDuration)
	}

	// 2. 模拟旧 worker 1 在 Put 阶段卡顿导致租约过期 -> worker 2 接管并同步成功 -> worker 1 随后失败返回，
	// 绝不可将已 synced 的图库记录覆写为 sync_failed 或写入 last_sync_error！
	img := makeValidPNG(t, 20, 20, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	rel := "2026/12/27/f02_stale_worker.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: rel, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "t-f02", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: img,
	}); err != nil {
		t.Fatal(err)
	}

	var putAttempt atomic.Int32
	worker1InPut := make(chan struct{})
	releaseWorker1 := make(chan struct{})
	env.remote.putHook = func(_ context.Context, node RemoteNode, objectRel string, content []byte) (bool, error) {
		if putAttempt.Add(1) == 1 {
			close(worker1InPut)
			<-releaseWorker1
			return true, errors.New("stale worker 1 timed out")
		}
		env.remote.putDirect(node.ID, objectRel, content)
		return true, nil
	}

	w1Done := make(chan struct{})
	go func() {
		defer close(w1Done)
		_, _ = env.worker.ProcessOnce(ctx)
	}()
	<-worker1InPut

	// 推进时钟使 worker 1 租约过期，由 worker 2 接管并完整上传核验成功。
	env.h.clock.Advance(2 * time.Minute)
	processed, err := env.worker.ProcessOnce(ctx)
	if err != nil || !processed {
		t.Fatalf("worker 2 takeover failed: processed=%v err=%v", processed, err)
	}
	metaSynced, _ := env.h.catalog.Get(rel)
	if !metaSynced.WebDAV || metaSynced.ReplicaStatus != ReplicaStatusSynced {
		t.Fatalf("worker 2 must have synced item: %+v", metaSynced)
	}

	// 放行迟到的 worker 1（它会进入 retryOrFailJob）—— CAS 未命中，不得触碰 jm_gallery_items！
	close(releaseWorker1)
	<-w1Done
	env.remote.putHook = nil

	metaAfterStale, _ := env.h.catalog.Get(rel)
	if !metaAfterStale.WebDAV || metaAfterStale.ReplicaStatus != ReplicaStatusSynced || metaAfterStale.LastSyncError != "" {
		t.Fatalf("stale worker 1 clobbered synced gallery item: %+v", metaAfterStale)
	}

	// 3. 验证 remote_expired = true 守卫：commitVerifiedAndCleanup 绝不复活已远端过期的条目，
	// failJobPermanent / retryOrFailJob 绝不覆写已远端过期或已同步条目。
	relExp := "2026/12/27/f02_remote_expired.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relExp, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "t-f02-exp", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: img,
	}); err != nil {
		t.Fatal(err)
	}
	relExpHash := storage.HashKeySHA256(relExp)
	var expJob storage.MediaSyncJobRow
	if err := env.h.sqlStore.DB().Where("rel_hash = ?", relExpHash).First(&expJob).Error; err != nil {
		t.Fatal(err)
	}
	// 并发将其标记为 remote_expired=true, replica_status=expired。
	if err := env.h.sqlStore.DB().Model(&storage.GalleryItemRow{}).
		Where("rel_hash = ?", relExpHash).
		Updates(map[string]any{
			"webdav_available": false,
			"remote_expired":   true,
			"replica_status":   ReplicaStatusExpired,
		}).Error; err != nil {
		t.Fatal(err)
	}
	var expItem storage.GalleryItemRow
	_ = env.h.sqlStore.DB().Where("rel_hash = ?", relExpHash).First(&expItem).Error
	env.worker.commitVerifiedAndCleanup(ctx, env.worker.Epoch(), expJob, &expItem, RemoteNodeFromConfig(testNodeA()), relExp)
	metaExpAfter, _ := env.h.catalog.Get(relExp)
	if metaExpAfter.WebDAV || !metaExpAfter.RemoteExpired || metaExpAfter.ReplicaStatus != ReplicaStatusExpired {
		t.Fatalf("commitVerifiedAndCleanup revived remote_expired item: %+v", metaExpAfter)
	}
}

// TestP4_F03_RetentionFailClosedAtomicCASRaceAndRemoteSQLPushdown 覆盖 F-03 与 A-W8：
// 1. 活跃任务查询失败时 RunLocalRetention 与 RunRemoteRetention 必须 fail-closed 报错且 0 删除；
// 2. RunLocalRetention 与并发 StartHistorySync 竞态：先 DB CAS 抢占再删盘，CAS 未命中绝不删盘；
// 3. RunRemoteRetention SQL 下推过滤 first_verified_at_s <= cutoff 且通过 COUNT(*) 维护 SkippedNoVerifiedAt。
func TestP4_F03_RetentionFailClosedAtomicCASRaceAndRemoteSQLPushdown(t *testing.T) {
	day0 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()
	img := makeValidPNG(t, 20, 20, color.RGBA{R: 33, G: 66, B: 99, A: 255})

	// 子场景 A：RunLocalRetention vs 并发 StartHistorySync 原子 CAS 竞态绝不删盘。
	t.Run("LocalRetentionVsConcurrentHistorySyncNoDiskDelete", func(t *testing.T) {
		env := newP4TestEnv(t, config.ImageStorageConfig{
			Enabled:            false,
			Mode:               config.ImageStorageModeLocal,
			DefaultNodeID:      "node-a",
			Nodes:              []config.WebDAVNodeConfig{testNodeA()},
			LocalRetentionDays: 15,
		})
		env.h.clock.Set(day0)

		rel := "2026/02/01/race_local.png"
		if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
			Meta:    MediaMetadata{Rel: rel, CreatedAt: FormatCreatedAt(day0), TaskID: "t-race", Extra: map[string]any{"api_key_id": "key-1"}},
			Payload: img,
		}); err != nil {
			t.Fatal(err)
		}

		// 推进至第 20 天（已超本地 15 天保留期），并开启 WebDAV 节点以允许手动历史同步。
		env.h.clock.Set(day0.Add(20 * 24 * time.Hour))
		env.setConfig(config.ImageStorageConfig{
			Enabled:            true,
			Mode:               config.ImageStorageModeBoth,
			DefaultNodeID:      "node-a",
			Nodes:              []config.WebDAVNodeConfig{testNodeA()},
			LocalRetentionDays: 15,
		})

		// 在 RunLocalRetention 已扫描候选行并查完活跃任务后、进入原子 CAS 抢占前，并发触发 StartHistorySync！
		var hooked atomic.Bool
		env.retention.beforeLocalClaimHook = func(r string) {
			if r == rel && hooked.CompareAndSwap(false, true) {
				if hsRes, hsErr := env.worker.StartHistorySync(ctx, "node-a"); hsErr != nil || hsRes.Enqueued != 1 {
					t.Errorf("concurrent StartHistorySync failed: res=%+v err=%v", hsRes, hsErr)
				}
			}
		}

		rep, err := env.retention.RunLocalRetention(ctx)
		env.retention.beforeLocalClaimHook = nil
		if err != nil {
			t.Fatalf("RunLocalRetention unexpected err: %v", err)
		}
		if rep.Removed != 0 {
			t.Fatalf("RunLocalRetention MUST skip item claimed by concurrent StartHistorySync, got %+v", rep)
		}
		if !env.h.blobs.Exists(rel) {
			t.Fatal("local formal blob was deleted despite concurrent StartHistorySync!")
		}
		meta, _ := env.h.catalog.Get(rel)
		if !meta.Local || meta.LocalExpired || meta.ReplicaStatus != ReplicaStatusPendingSync {
			t.Fatalf("gallery item state corrupted by raced retention: %+v", meta)
		}
	})

	// 子场景 B：活跃任务查询异常时，本地与远端保留期清理都必须 fail-closed 中止且不删除任何文件。
	t.Run("ActiveSyncJobsQueryFailureFailClosed", func(t *testing.T) {
		env := newP4TestEnv(t, config.ImageStorageConfig{
			Enabled:             true,
			Mode:                config.ImageStorageModeBoth,
			DefaultNodeID:       "node-a",
			Nodes:               []config.WebDAVNodeConfig{testNodeA()},
			LocalRetentionDays:  15,
			WebDAVRetentionDays: 30,
			WebDAVAutoCleanup:   true,
		})
		env.h.clock.Set(day0)

		relLoc := "2026/02/01/failclosed_local.png"
		if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
			Meta:    MediaMetadata{Rel: relLoc, CreatedAt: FormatCreatedAt(day0), TaskID: "t-fc-1", Extra: map[string]any{"api_key_id": "key-1"}},
			Payload: img,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := env.worker.DrainAllDue(ctx); err != nil {
			t.Fatal(err)
		}

		// 推进至第 40 天，使本地和远端均已到期，然后重命名 jm_media_sync_jobs 模拟活跃任务表查询故障。
		env.h.clock.Set(day0.Add(40 * 24 * time.Hour))
		if err := env.h.sqlStore.DB().Exec("ALTER TABLE jm_media_sync_jobs RENAME TO jm_media_sync_jobs_broken").Error; err != nil {
			t.Fatalf("rename sync jobs table: %v", err)
		}
		defer func() {
			_ = env.h.sqlStore.DB().Exec("ALTER TABLE jm_media_sync_jobs_broken RENAME TO jm_media_sync_jobs").Error
		}()

		locRep, locErr := env.retention.RunLocalRetention(ctx)
		if locErr == nil {
			t.Fatalf("RunLocalRetention MUST fail-closed on active jobs query error, got rep=%+v", locRep)
		}
		if locRep.Removed != 0 || !env.h.blobs.Exists(relLoc) {
			t.Fatalf("RunLocalRetention deleted local file despite query failure: rep=%+v exists=%v", locRep, env.h.blobs.Exists(relLoc))
		}

		remRep, remErr := env.retention.RunRemoteRetention(ctx)
		if remErr == nil {
			t.Fatalf("RunRemoteRetention MUST fail-closed on active jobs query error, got rep=%+v", remRep)
		}
		if remRep.Removed != 0 || !env.remote.hasObject("node-a", relLoc) {
			t.Fatalf("RunRemoteRetention deleted remote object despite query failure: rep=%+v hasObj=%v", remRep, env.remote.hasObject("node-a", relLoc))
		}
	})

	// 子场景 C：RunRemoteRetention SQL 下推仅扫描到期记录，同时精确计数 first_verified_at_s IS NULL。
	t.Run("RemoteRetentionSQLPushdownAndNullCount", func(t *testing.T) {
		env := newP4TestEnv(t, config.ImageStorageConfig{
			Enabled:             true,
			Mode:                config.ImageStorageModeWebDAV,
			DefaultNodeID:       "node-a",
			Nodes:               []config.WebDAVNodeConfig{testNodeA()},
			WebDAVRetentionDays: 30,
			WebDAVAutoCleanup:   true,
		})
		sum := sha256.Sum256(img)
		hexSum := hex.EncodeToString(sum[:])

		tOld := day0.Unix()
		tRecent := day0.Add(25 * 24 * time.Hour).Unix()

		relExpired := "2026/02/01/push_expired.png"
		relFresh := "2026/02/26/push_fresh.png"
		relNoTS := "2026/02/01/push_nots.png"
		for _, r := range []string{relExpired, relFresh, relNoTS} {
			env.remote.putDirect("node-a", r, img)
		}
		for _, m := range []MediaMetadata{
			{Rel: relExpired, Size: int64(len(img)), SHA256: hexSum, Storage: "webdav", WebDAV: true, WebDAVNodeID: "node-a", RemoteObjectPath: relExpired, FirstVerifiedAtS: &tOld, ReplicaStatus: ReplicaStatusSynced, CreatedAt: FormatCreatedAt(day0), TaskID: "t-1", Extra: map[string]any{"api_key_id": "key-1"}},
			{Rel: relFresh, Size: int64(len(img)), SHA256: hexSum, Storage: "webdav", WebDAV: true, WebDAVNodeID: "node-a", RemoteObjectPath: relFresh, FirstVerifiedAtS: &tRecent, ReplicaStatus: ReplicaStatusSynced, CreatedAt: FormatCreatedAt(day0), TaskID: "t-2", Extra: map[string]any{"api_key_id": "key-1"}},
			{Rel: relNoTS, Size: int64(len(img)), SHA256: hexSum, Storage: "webdav", WebDAV: true, WebDAVNodeID: "node-a", RemoteObjectPath: relNoTS, FirstVerifiedAtS: nil, ReplicaStatus: ReplicaStatusSynced, CreatedAt: FormatCreatedAt(day0), TaskID: "t-3", Extra: map[string]any{"api_key_id": "key-1"}},
		} {
			if err := env.h.catalog.Upsert(m); err != nil {
				t.Fatal(err)
			}
		}

		// 第 35 天：relExpired(0+30<=35) 到期；relFresh(25+30=55>35) 不应被 SQL 拉取；relNoTS 计入 SkippedNoVerifiedAt。
		env.h.clock.Set(day0.Add(35 * 24 * time.Hour))
		rep, err := env.retention.RunRemoteRetention(ctx)
		if err != nil {
			t.Fatalf("RunRemoteRetention failed: %v", err)
		}
		if rep.Scanned != 1 || rep.Candidates != 1 || rep.Removed != 1 || rep.SkippedNoVerifiedAt != 1 {
			t.Fatalf("unexpected pushdown report (fresh row must not be scanned): %+v", rep)
		}
		if env.remote.hasObject("node-a", relExpired) || !env.remote.hasObject("node-a", relFresh) || !env.remote.hasObject("node-a", relNoTS) {
			t.Fatal("unexpected remote object presence after SQL pushdown retention")
		}
	})
}

// TestP4_F04_DynamicCommitTimeoutWithoutCancelAndNoPathLeak 覆盖 F-04：
// 1. n=4 慢网盘超时回落暂存不因总超时回滚销毁已扣费图片；
// 2. webdav 上传核验成功后即使外层 ctx 恰好到期，WithoutCancel 仍可靠落库不留孤儿远端对象；
// 3. 写/删暂存文件报错严禁向外部 ServiceError 或数据库 last_sync_error 泄露服务器本地绝对路径。
func TestP4_F04_DynamicCommitTimeoutWithoutCancelAndNoPathLeak(t *testing.T) {
	ctx := context.Background()
	img := makeValidPNG(t, 20, 20, color.RGBA{R: 20, G: 180, B: 90, A: 255})

	// 1. n=4 慢 WebDAV：每张图均触发上传超时回落暂存，4 张全部可靠交付并唯一结算，随后可全部补传收口。
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeWebDAV,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	env.replicas.uploadTimeout = 80 * time.Millisecond
	env.remote.putHook = func(callCtx context.Context, _ RemoteNode, _ string, _ []byte) (bool, error) {
		<-callCtx.Done()
		return true, callCtx.Err()
	}
	svc := env.newImageService(t, ChannelExecutorFunc(func(_ context.Context, req ProviderRequest) (ProviderOutput, error) {
		imgs := make([]ProviderImageOutput, req.N)
		for i := range imgs {
			imgs[i] = ProviderImageOutput{Bytes: img, ContentType: "image/png"}
		}
		return ProviderOutput{Images: imgs, UpstreamID: "up-n4-slow", OutboundCount: req.N}, nil
	}))
	res, err := svc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-n4",
		IdempotencyKey: "idem-n4-slow-webdav",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "n=4 slow webdav fallback",
		ResponseFormat: "url",
		BaseURL:        "https://gw.example",
		N:              4,
	})
	if err != nil {
		t.Fatalf("n=4 slow webdav Execute failed: %v", err)
	}
	if len(res.SavedRels) != 4 || env.h.usageCount(t) != 1 {
		t.Fatalf("n=4 slow webdav result unexpected: saved=%d usage=%d", len(res.SavedRels), env.h.usageCount(t))
	}
	for _, rel := range res.SavedRels {
		if !env.staging.Exists(rel) {
			t.Fatalf("expected %s in staging", rel)
		}
	}
	env.remote.putHook = nil
	if processed, err := env.worker.DrainAllDue(ctx); err != nil || processed != 4 {
		t.Fatalf("DrainAllDue after n=4 slow webdav = %d err=%v", processed, err)
	}

	// 2. webdav 上传与核验均已成功，但外层 ctx 在核验完成瞬间被取消 -> WithoutCancel 仍可靠落库！
	outerCtx, cancelOuter := context.WithCancel(ctx)
	env.remote.verifyHook = func(_ context.Context, node RemoteNode, rel string, expectedSize int64, expectedSHA string) (*RemoteVerifyResult, error) {
		cancelOuter() // 核验完成瞬间外层 ctx 到期/取消
		return &RemoteVerifyResult{
			Exists:       true,
			Matched:      true,
			ActualSize:   expectedSize,
			ActualSHA256: expectedSHA,
		}, nil
	}
	relWC := "2026/12/27/f04_without_cancel.png"
	saveWC, err := env.replicas.SaveImageWithReplica(outerCtx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relWC, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "t-wc", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: img,
	})
	env.remote.verifyHook = nil
	if err != nil || !saveWC.Meta.WebDAV || saveWC.Meta.ReplicaStatus != ReplicaStatusSynced {
		t.Fatalf("WithoutCancel verified webdav commit failed: res=%+v err=%v", saveWC, err)
	}
	if persisted, ok := env.h.catalog.Get(relWC); !ok || !persisted.WebDAV {
		t.Fatalf("verified webdav item missing from DB after outer ctx cancel: ok=%v meta=%+v", ok, persisted)
	}

	// 3. 写/删本地暂存文件失败绝不向外部 ServiceError 或数据库 last_sync_error 泄露服务器绝对路径。
	secretAbsPath := "/var/lib/jovemage/secret_host_dir/staging/file.png"
	pathErr := &os.PathError{Op: "open", Path: secretAbsPath, Err: errors.New("permission denied")}
	env.remote.putHook = func(_ context.Context, _ RemoteNode, _ string, _ []byte) (bool, error) {
		return true, errors.New("offline")
	}
	badStageMgr, err := NewReplicaManager(ReplicaManagerConfig{
		SQLStore:      env.h.sqlStore,
		Catalog:       env.h.catalog,
		Blobs:         env.h.blobs,
		Staging:       &failingBlobStore{root: filepath.Join(t.TempDir(), "s"), err: pathErr},
		Remote:        env.remote,
		StorageConfig: env.replicas.StorageConfig,
		Now:           env.h.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	badSvc, err := NewImageService(ImageServiceConfig{
		ExecutionLedger: env.h.execStore,
		ResolveModel:    defaultTestModelResolver(),
		Executor: ChannelExecutorFunc(func(_ context.Context, _ ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{Images: []ProviderImageOutput{{Bytes: img, ContentType: "image/png"}}, OutboundCount: 1}, nil
		}),
		Pool:           env.h.pool,
		ProxyResolver:  env.h.proxyRes,
		Cooldown:       env.h.cooldown,
		Circuit:        env.h.circuit,
		Gallery:        Gallery{Blobs: env.h.blobs, Catalog: env.h.catalog, Tags: env.h.tags, Replicas: badStageMgr},
		ReplicaManager: badStageMgr,
		UsageRepo:      env.h.usageRepo,
		CallLogs:       env.h.logsRepo,
		Now:            env.h.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, execErr := badSvc.Execute(ctx, ExecuteRequest{
		CallerKind:     CallerAPIKey,
		CallerID:       "key-path-leak",
		IdempotencyKey: "idem-path-leak",
		Operation:      OpGenerate,
		Model:          "gpt-image-2",
		Prompt:         "staging path leak check",
		ResponseFormat: "url",
		N:              1,
	})
	if execErr == nil {
		t.Fatal("expected error on staging write failure")
	}
	if strings.Contains(execErr.Error(), "secret_host_dir") || strings.Contains(execErr.Error(), "/var/lib/jovemage") {
		t.Fatalf("external error leaked server absolute path: %q", execErr.Error())
	}

	// 检查 sync_worker 清理暂存失败时 last_sync_error 也不泄露本地绝对路径。
	relDelLeak := "2026/12/27/f04_del_leak.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relDelLeak, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "t-del-leak", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: img,
	}); err != nil {
		t.Fatal(err)
	}
	env.remote.putHook = nil
	origStaging := env.worker.staging
	env.worker.staging = &failingDeleteBlobStore{
		BlobStore: origStaging,
		delErr:    &os.PathError{Op: "remove", Path: secretAbsPath, Err: errors.New("busy")},
	}
	_, _ = env.worker.ProcessOnce(ctx)
	env.worker.staging = origStaging

	var jobDel storage.MediaSyncJobRow
	if err := env.h.sqlStore.DB().Where("rel_hash = ?", storage.HashKeySHA256(relDelLeak)).First(&jobDel).Error; err != nil {
		t.Fatal(err)
	}
	if jobDel.Status != storage.MediaSyncStatusCleanupStaging {
		t.Fatalf("expected cleanup_staging status after delete failure, got %q", jobDel.Status)
	}
	if strings.Contains(jobDel.LastError, "secret_host_dir") || jobDel.LastError != "staging file cleanup failed" {
		t.Fatalf("cleanup failure last_sync_error unexpected or leaked path: %q", jobDel.LastError)
	}
}

// TestP4_F05_ManagementWriteMethodsInFlightDrainAndEpochFencing 覆盖 F-05：
// 全部 5 个管理写方法在 PauseAndDrain 后拒绝进入，且在途 ReconcileRemoteReplicas 被 PauseAndDrain 排空并受 epoch 栅栏阻断写回。
func TestP4_F05_ManagementWriteMethodsInFlightDrainAndEpochFencing(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeWebDAV,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	ctx := context.Background()
	img := makeValidPNG(t, 16, 16, color.RGBA{R: 50, G: 60, B: 70, A: 255})
	sum := sha256.Sum256(img)
	hexSum := hex.EncodeToString(sum[:])

	// 1. PauseAndDrain 后全部 5 个管理写入口立即返回 paused 错误。
	if err := env.worker.PauseAndDrain(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := env.worker.StartHistorySync(ctx, "node-a"); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("StartHistorySync while paused = %v, want paused error", err)
	}
	if _, err := env.worker.RetryFailedJobs(ctx, nil); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("RetryFailedJobs while paused = %v, want paused error", err)
	}
	if _, err := env.worker.RetryFailedByRels(ctx, []string{"2026/12/27/x.png"}); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("RetryFailedByRels while paused = %v, want paused error", err)
	}
	if _, err := env.worker.ResumePausedJobsForNode(ctx, "node-a"); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("ResumePausedJobsForNode while paused = %v, want paused error", err)
	}
	if _, err := env.worker.ReconcileRemoteReplicas(ctx, "node-a"); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("ReconcileRemoteReplicas while paused = %v, want paused error", err)
	}
	env.worker.Resume()

	// 2. 在途 ReconcileRemoteReplicas：PauseAndDrain 等待其结束，同时推进 epoch 阻止其写回 DB！
	rel := "2026/12/27/f05_reconcile_fence.png"
	env.remote.putDirect("node-a", rel, img)
	if err := env.h.catalog.Upsert(MediaMetadata{
		Rel:              rel,
		Size:             int64(len(img)),
		SHA256:           hexSum,
		Storage:          "webdav",
		Local:            false,
		WebDAV:           false,
		WebDAVNodeID:     "node-a",
		RemoteObjectPath: rel,
		ReplicaStatus:    ReplicaStatusMissingLocal,
		CreatedAt:        FormatCreatedAt(env.h.clock.Now()),
		TaskID:           "t-f05",
		Extra:            map[string]any{"api_key_id": "key-1"},
	}); err != nil {
		t.Fatal(err)
	}

	inVerify := make(chan struct{})
	releaseVerify := make(chan struct{})
	env.remote.verifyHook = func(_ context.Context, _ RemoteNode, _ string, expectedSize int64, expectedSHA string) (*RemoteVerifyResult, error) {
		close(inVerify)
		<-releaseVerify
		return &RemoteVerifyResult{Exists: true, Matched: true, ActualSize: expectedSize, ActualSHA256: expectedSHA}, nil
	}

	recErrCh := make(chan error, 1)
	go func() {
		_, err := env.worker.ReconcileRemoteReplicas(ctx, "node-a")
		recErrCh <- err
	}()
	<-inVerify

	drainDone := make(chan error, 1)
	go func() {
		drainDone <- env.worker.PauseAndDrain(ctx)
	}()
	// 确认 PauseAndDrain 正在等待在途 ReconcileRemoteReplicas，不会提前返回。
	select {
	case err := <-drainDone:
		t.Fatalf("PauseAndDrain returned before in-flight ReconcileRemoteReplicas finished: %v", err)
	case <-time.After(30 * time.Millisecond):
	}

	close(releaseVerify)
	if err := <-drainDone; err != nil {
		t.Fatalf("PauseAndDrain failed: %v", err)
	}
	if recErr := <-recErrCh; !errors.Is(recErr, errSyncWorkerEpochChanged) {
		t.Fatalf("expected errSyncWorkerEpochChanged from fenced ReconcileRemoteReplicas, got %v", recErr)
	}
	env.remote.verifyHook = nil

	// 确认被栅栏拦截的对账未把 webdav_available 写回为 true！
	metaAfter, _ := env.h.catalog.Get(rel)
	if metaAfter.WebDAV || metaAfter.FirstVerifiedAtS != nil {
		t.Fatalf("fenced ReconcileRemoteReplicas wrote back to DB: %+v", metaAfter)
	}
}

// TestP4_F07_NodeBindingAntiTOCTOU 覆盖 F-07：
// SaveImageWithReplica 与 StartHistorySync 在写库前持 nodeBindMu.RLock 复核节点存在且 URL/RootPath 未变，
// 并发删除或改址节点时绝不写入孤儿绑定。
func TestP4_F07_NodeBindingAntiTOCTOU(t *testing.T) {
	ctx := context.Background()
	img := makeValidPNG(t, 16, 16, color.RGBA{R: 88, G: 44, B: 22, A: 255})

	// 场景 A：webdav 上传核验期间目标节点被 WithNodeMutationLock 删除 -> 绝不写入指向已删节点的孤儿绑定！
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeWebDAV,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	env.remote.putHook = func(_ context.Context, node RemoteNode, rel string, content []byte) (bool, error) {
		env.remote.putDirect(node.ID, rel, content)
		// 模拟上传 I/O 期间管理员通过 WithNodeMutationLock 删除了尚无引用的 node-a（保持 webdav 模式无默认节点）。
		_ = env.replicas.WithNodeMutationLock(func() error {
			env.setConfig(config.ImageStorageConfig{
				Enabled:       true,
				Mode:          config.ImageStorageModeWebDAV,
				DefaultNodeID: "",
				Nodes:         nil,
			})
			return nil
		})
		return true, nil
	}
	relOrphan := "2026/12/27/f07_no_orphan.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relOrphan, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "t-f07"},
		Payload: img,
	}); !errors.Is(err, ErrRemoteNodeNotFound) {
		t.Fatalf("expected ErrRemoteNodeNotFound when node deleted during upload, got %v", err)
	}
	if _, exists := env.h.catalog.Get(relOrphan); exists {
		t.Fatal("orphan gallery item referencing deleted node-a MUST NOT be committed")
	}
	if env.staging.Exists(relOrphan) {
		t.Fatal("staging file should be cleaned when orphan commit is rejected")
	}

	// 场景 B：StartHistorySync 写库前目标节点 URL/RootPath 被并发改址 -> 拒绝写入指向旧址的同步任务！
	env2 := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       false,
		Mode:          config.ImageStorageModeLocal,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	relH := "2026/12/27/f07_hist.png"
	if _, err := env2.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relH, CreatedAt: FormatCreatedAt(env2.h.clock.Now()), TaskID: "t-f07-h", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: img,
	}); err != nil {
		t.Fatal(err)
	}
	// 用带读次数的 config provider：第一次读取（StartHistorySync 入口）返回原 node-a，第二次读取（RLock 写前复核）返回已改址 node-a。
	var reads atomic.Int32
	origNode := testNodeA()
	relocatedNode := testNodeA()
	relocatedNode.RootPath = "/moved_root"
	env2.worker.storageConfigFn = func() config.ImageStorageConfig {
		n := origNode
		if reads.Add(1) >= 2 {
			n = relocatedNode
		}
		return config.ImageStorageConfig{
			Enabled:       true,
			Mode:          config.ImageStorageModeBoth,
			DefaultNodeID: "node-a",
			Nodes:         []config.WebDAVNodeConfig{n},
		}
	}
	hsRes, hsErr := env2.worker.StartHistorySync(ctx, "node-a")
	if !errors.Is(hsErr, ErrRemoteNodeNotFound) || hsRes.Enqueued != 0 {
		t.Fatalf("StartHistorySync must reject relocated node under RLock: res=%+v err=%v", hsRes, hsErr)
	}
	var jobCnt int64
	_ = env2.h.sqlStore.DB().Model(&storage.MediaSyncJobRow{}).Count(&jobCnt).Error
	if jobCnt != 0 {
		t.Fatalf("no sync job should be created for relocated node, got %d", jobCnt)
	}
}

// TestP4_F08_DisabledNodeDoesNotStarveEnabledNode 覆盖 F-08：
// 禁用节点积压大量更早到期的任务时，绝不阻塞/饿死其他已启用节点的就绪任务，且禁用节点 0 出站。
func TestP4_F08_DisabledNodeDoesNotStarveEnabledNode(t *testing.T) {
	nodeA := testNodeA()
	nodeB := testNodeB()
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{nodeA, nodeB},
	})
	ctx := context.Background()
	img := makeValidPNG(t, 16, 16, color.RGBA{R: 15, G: 25, B: 35, A: 255})

	// 在 node-a 先写入 20 张 pending 任务（超过单次 Limit(8) 窗口）。
	for i := 0; i < 20; i++ {
		rel := fmt.Sprintf("2026/12/27/f08_a_%02d.png", i)
		if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
			Meta:    MediaMetadata{Rel: rel, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: fmt.Sprintf("t-a-%d", i), Extra: map[string]any{"api_key_id": "key-1"}},
			Payload: img,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 切换默认节点为 node-b 并禁用 node-a，在 node-b 写入 2 张任务。
	disabledA := nodeA
	disabledA.Enabled = false
	env.setConfig(config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node-b",
		Nodes:         []config.WebDAVNodeConfig{disabledA, nodeB},
	})
	var relBs []string
	for i := 0; i < 2; i++ {
		rel := fmt.Sprintf("2026/12/27/f08_b_%02d.png", i)
		relBs = append(relBs, rel)
		if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
			Meta:    MediaMetadata{Rel: rel, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: fmt.Sprintf("t-b-%d", i), Extra: map[string]any{"api_key_id": "key-1"}},
			Payload: img,
		}); err != nil {
			t.Fatal(err)
		}
	}

	env.remote.resetStats()
	processed, err := env.worker.DrainAllDue(ctx)
	if err != nil {
		t.Fatalf("DrainAllDue failed: %v", err)
	}
	if processed != 2 {
		t.Fatalf("processed = %d, want 2 (only enabled node-b jobs)", processed)
	}
	if env.remote.stats("node-a").Total() != 0 {
		t.Fatalf("disabled node-a must have 0 outbound calls, got %+v", env.remote.stats("node-a"))
	}
	for _, rel := range relBs {
		if !env.remote.hasObject("node-b", rel) {
			t.Fatalf("enabled node-b job %s was starved!", rel)
		}
	}
	status, err := env.worker.GetSyncStatus(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if status.PausedNodeDisabled != 20 || status.Succeeded != 2 {
		t.Fatalf("unexpected sync status after disabled-node batch defer: %+v", status)
	}
}

// TestP4_F09_StartHistorySyncConcurrentIdempotency 覆盖 F-09：
// 并发多路同时触发 StartHistorySync 绝不因唯一键冲突报错，且总入队数严格等于符合条件的图片数。
func TestP4_F09_StartHistorySyncConcurrentIdempotency(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       false,
		Mode:          config.ImageStorageModeLocal,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	ctx := context.Background()
	img := makeValidPNG(t, 16, 16, color.RGBA{R: 70, G: 80, B: 90, A: 255})

	const totalImages = 8
	for i := 0; i < totalImages; i++ {
		rel := fmt.Sprintf("2026/12/27/f09_conc_%02d.png", i)
		if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
			Meta:    MediaMetadata{Rel: rel, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: fmt.Sprintf("t-f09-%d", i), Extra: map[string]any{"api_key_id": "key-1"}},
			Payload: img,
		}); err != nil {
			t.Fatal(err)
		}
	}

	env.setConfig(config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})

	const callers = 4
	startGate := make(chan struct{})
	var (
		wg          sync.WaitGroup
		mu          sync.Mutex
		totalEnq    int
		errs        []error
	)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startGate
			r, err := env.worker.StartHistorySync(ctx, "node-a")
			mu.Lock()
			if err != nil {
				errs = append(errs, err)
			}
			totalEnq += r.Enqueued
			mu.Unlock()
		}()
	}
	close(startGate)
	wg.Wait()

	if len(errs) > 0 {
		t.Fatalf("concurrent StartHistorySync returned errors: %v", errs)
	}
	if totalEnq != totalImages {
		t.Fatalf("sum(Enqueued) = %d, want %d", totalEnq, totalImages)
	}
	var jobCount int64
	if err := env.h.sqlStore.DB().Model(&storage.MediaSyncJobRow{}).Count(&jobCount).Error; err != nil {
		t.Fatal(err)
	}
	if jobCount != totalImages {
		t.Fatalf("jm_media_sync_jobs count = %d, want %d", jobCount, totalImages)
	}
}

// TestP4_F10_ReconcileProtectsUnuploadedBothItemsAndUsesCAS 覆盖 F-10：
// ReconcileRemoteReplicas 对尚未上传的 both 条目（webdav_available=false）遇远端 404 不计为 Missing、
// 不抹掉 pending_sync / sync_failed，且写回携带 version 乐观 CAS。
func TestP4_F10_ReconcileProtectsUnuploadedBothItemsAndUsesCAS(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	ctx := context.Background()
	img := makeValidPNG(t, 16, 16, color.RGBA{R: 100, G: 50, B: 200, A: 255})

	relPending := "2026/12/27/f10_both_pending.png"
	relFailed := "2026/12/27/f10_both_failed.png"
	relMissingSynced := "2026/12/27/f10_synced_deleted.png"

	for _, rel := range []string{relPending, relFailed, relMissingSynced} {
		if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
			Meta:    MediaMetadata{Rel: rel, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "t-f10", Extra: map[string]any{"api_key_id": "key-1"}},
			Payload: img,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 将 relFailed 置为 sync_failed；将 relMissingSynced 置为 webdav_available=true（模拟远端被外部删掉）。
	if err := env.h.sqlStore.DB().Model(&storage.GalleryItemRow{}).
		Where("rel_hash = ?", storage.HashKeySHA256(relFailed)).
		Update("replica_status", ReplicaStatusSyncFailed).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.h.sqlStore.DB().Model(&storage.GalleryItemRow{}).
		Where("rel_hash = ?", storage.HashKeySHA256(relMissingSynced)).
		Updates(map[string]any{
			"webdav_available": true,
			"replica_status":   ReplicaStatusSynced,
		}).Error; err != nil {
		t.Fatal(err)
	}

	out, err := env.worker.ReconcileRemoteReplicas(ctx, "node-a")
	if err != nil {
		t.Fatalf("ReconcileRemoteReplicas failed: %v", err)
	}
	if out.Missing != 1 {
		t.Fatalf("out.Missing = %d, want 1 (only relMissingSynced); full=%+v", out.Missing, out)
	}

	mPend, _ := env.h.catalog.Get(relPending)
	if mPend.ReplicaStatus != ReplicaStatusPendingSync {
		t.Fatalf("pending_sync both item was clobbered: %+v", mPend)
	}
	mFail, _ := env.h.catalog.Get(relFailed)
	if mFail.ReplicaStatus != ReplicaStatusSyncFailed {
		t.Fatalf("sync_failed both item was clobbered: %+v", mFail)
	}
	mMiss, _ := env.h.catalog.Get(relMissingSynced)
	if mMiss.WebDAV || mMiss.ReplicaStatus != ReplicaStatusAvailable {
		t.Fatalf("synced item missing on remote unexpected: %+v", mMiss)
	}
}

// TestP4_F12_BatchedRetryAndAutoRestoreLatestBatchStatus 覆盖 F-12a 与 F-12b：
// 1. RetryFailedJobs / RetryFailedByRels 按 seq_id 分批（>200 条）短事务更新且不覆写 remote_expired 条目；
// 2. GetSyncStatus("") 自动恢复最新活跃批次（无活跃批次时回退最近更新非空批次），且不误过滤非批次 FailedJobs。
func TestP4_F12_BatchedRetryAndAutoRestoreLatestBatchStatus(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	ctx := context.Background()
	nowS := env.h.clock.Now().Unix()

	// 1. 插入 215 条失败任务（跨 2 批：200 + 15）+ 1 条已 remote_expired=true 的图库条目对应失败任务。
	const totalFailed = 215
	items := make([]storage.GalleryItemRow, 0, totalFailed+1)
	jobs := make([]storage.MediaSyncJobRow, 0, totalFailed+1)
	for i := 0; i <= totalFailed; i++ {
		rel := fmt.Sprintf("2026/12/27/f12_batch_%03d.png", i)
		relHash := storage.HashKeySHA256(rel)
		isExpired := i == totalFailed
		status := ReplicaStatusSyncFailed
		if isExpired {
			status = ReplicaStatusExpired
		}
		items = append(items, storage.GalleryItemRow{
			RelHash:          relHash,
			Rel:              rel,
			Filename:         filepath.Base(rel),
			MediaType:        string(TypeImage),
			DateStr:          "2026-12-27",
			SizeBytes:        100,
			StorageMode:      config.ImageStorageModeBoth,
			LocalAvailable:   true,
			WebDAVAvailable:  false,
			WebDAVNodeID:     "node-a",
			RemoteObjectPath: rel,
			RemoteExpired:    isExpired,
			ReplicaStatus:    status,
			Version:          1,
			CreatedAtStr:     FormatCreatedAt(env.h.clock.Now()),
			MTimeS:           nowS,
			ExtraJSON:        storage.JSONText(`{}`),
		})
		jobs = append(jobs, storage.MediaSyncJobRow{
			JobID:            fmt.Sprintf("job-f12-%03d", i),
			RelHash:          relHash,
			Rel:              rel,
			NodeID:           "node-a",
			RemoteObjectPath: rel,
			SourceKind:       storage.MediaSyncSourceLocal,
			Status:           storage.MediaSyncStatusFailed,
			Attempts:         3,
			MaxAttempts:      3,
			NextAttemptAtS:   nowS,
			LastError:        "upstream 502",
			Version:          1,
			CreatedAtS:       nowS,
			UpdatedAtS:       nowS,
		})
	}
	if err := env.h.sqlStore.DB().CreateInBatches(items, 100).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.h.sqlStore.DB().CreateInBatches(jobs, 100).Error; err != nil {
		t.Fatal(err)
	}

	retried, err := env.worker.RetryFailedJobs(ctx, nil)
	if err != nil {
		t.Fatalf("batched RetryFailedJobs failed: %v", err)
	}
	if retried != totalFailed+1 {
		t.Fatalf("retried = %d, want %d", retried, totalFailed+1)
	}
	// 验证已 remote_expired=true 的图库条目绝未被 RetryFailedJobs 覆写为 pending_sync！
	expMeta, _ := env.h.catalog.Get(fmt.Sprintf("2026/12/27/f12_batch_%03d.png", totalFailed))
	if !expMeta.RemoteExpired || expMeta.ReplicaStatus != ReplicaStatusExpired {
		t.Fatalf("RetryFailedJobs clobbered remote_expired gallery item: %+v", expMeta)
	}
	normMeta, _ := env.h.catalog.Get("2026/12/27/f12_batch_000.png")
	if normMeta.ReplicaStatus != ReplicaStatusPendingSync {
		t.Fatalf("expected non-expired item to transition to pending_sync, got %+v", normMeta)
	}

	// 2. 验证 GetSyncStatus("") 自动恢复最新活跃批次与回退最近更新非空批次（且保留非批次 FailedJobs）。
	env2 := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	tBase := env2.h.clock.Now().Unix()
	seedJobs := []storage.MediaSyncJobRow{
		{
			JobID: "j-old-done", RelHash: storage.HashKeySHA256("2026/12/27/b1.png"), Rel: "2026/12/27/b1.png",
			NodeID: "node-a", SourceKind: storage.MediaSyncSourceLocal, BatchID: "hsync_old_done",
			Status: storage.MediaSyncStatusSucceeded, MaxAttempts: 3, Version: 1, CreatedAtS: tBase, UpdatedAtS: tBase + 100,
		},
		{
			JobID: "j-active-pend", RelHash: storage.HashKeySHA256("2026/12/27/b2.png"), Rel: "2026/12/27/b2.png",
			NodeID: "node-a", SourceKind: storage.MediaSyncSourceLocal, BatchID: "hsync_active",
			Status: storage.MediaSyncStatusPending, MaxAttempts: 3, Version: 1, CreatedAtS: tBase, UpdatedAtS: tBase + 50,
		},
		{
			JobID: "j-nonbatch-fail", RelHash: storage.HashKeySHA256("2026/12/27/single_fail.png"), Rel: "2026/12/27/single_fail.png",
			NodeID: "node-a", SourceKind: storage.MediaSyncSourceStaging, BatchID: "",
			Status: storage.MediaSyncStatusFailed, Attempts: 3, MaxAttempts: 3, LastError: "503", Version: 1, CreatedAtS: tBase, UpdatedAtS: tBase + 120,
		},
	}
	if err := env2.h.sqlStore.DB().Create(&seedJobs).Error; err != nil {
		t.Fatal(err)
	}

	// 即使 hsync_old_done 更新时间更晚，存在未终态任务的 hsync_active 必须被优先选中！
	stActive, err := env2.worker.GetSyncStatus(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if stActive.Batch == nil || stActive.Batch.BatchID != "hsync_active" || stActive.Batch.Pending != 1 {
		t.Fatalf("GetSyncStatus(\"\") must prefer active non-terminal batch: %+v", stActive.Batch)
	}
	if len(stActive.FailedJobs) != 1 || stActive.FailedJobs[0].JobID != "j-nonbatch-fail" {
		t.Fatalf("GetSyncStatus(\"\") must not filter out non-batch FailedJobs: %+v", stActive.FailedJobs)
	}

	// 将 hsync_active 置为终态 succeeded 且更新时间更晚 -> 回退到最近更新的非空批次 hsync_active！
	if err := env2.h.sqlStore.DB().Model(&storage.MediaSyncJobRow{}).
		Where("job_id = ?", "j-active-pend").
		Updates(map[string]any{"status": storage.MediaSyncStatusSucceeded, "updated_at_s": tBase + 200}).Error; err != nil {
		t.Fatal(err)
	}
	stLatest, err := env2.worker.GetSyncStatus(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if stLatest.Batch == nil || stLatest.Batch.BatchID != "hsync_active" || stLatest.Batch.Succeeded != 1 {
		t.Fatalf("GetSyncStatus(\"\") fallback to latest updated batch failed: %+v", stLatest.Batch)
	}
}

// TestP4_AN2_ThumbnailSingleDecodeAndPanicRecovery 覆盖 A-N2：
// GenerateThumbnailBytes 单次解码仍严格校验尺寸与格式，且 GetOrGenerate 后台协程 panic 转为错误不崩进程、不泄漏信号量。
func TestP4_AN2_ThumbnailSingleDecodeAndPanicRecovery(t *testing.T) {
	ctx := context.Background()
	cache, err := NewThumbnailCache(filepath.Join(t.TempDir(), "thumbs"), ThumbnailCacheOptions{
		MaxEdge:        128,
		MaxConcurrency: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 畸形数据被安全拒绝。
	if _, _, err := GenerateThumbnailBytes([]byte("not-an-image"), 128); !errors.Is(err, ErrThumbnailFailed) {
		t.Fatalf("expected ErrThumbnailFailed for corrupt bytes, got %v", err)
	}

	// 2. 合法 PNG 正常缩放输出 PNG。
	bigPNG := makeValidPNG(t, 256, 128, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	thumbBytes, ct, err := GenerateThumbnailBytes(bigPNG, 64)
	if err != nil || ct != "image/png" || len(thumbBytes) == 0 {
		t.Fatalf("GenerateThumbnailBytes valid PNG failed: ct=%q len=%d err=%v", ct, len(thumbBytes), err)
	}

	// 3. GetOrGenerate 后台单飞协程发生 panic 时转为 ErrThumbnailFailed，绝不崩进程且释放并发信号量，后续请求正常恢复。
	rel := "2026/12/27/panic_thumb.png"
	_, _, _, panicErr := cache.GetOrGenerate(ctx, rel, func(context.Context) ([]byte, error) {
		panic("simulated decoder panic on malformed image")
	})
	if !errors.Is(panicErr, ErrThumbnailFailed) {
		t.Fatalf("expected ErrThumbnailFailed from recovered panic, got %v", panicErr)
	}

	// 确认 MaxConcurrency=1 的信号量已完整释放且 inFlight 已清理：再次请求同 rel 可正常生成缩略图！
	gotThumb, gotCT, _, okErr := cache.GetOrGenerate(ctx, rel, func(context.Context) ([]byte, error) {
		return bigPNG, nil
	})
	if okErr != nil || gotCT != "image/png" || len(gotThumb) == 0 {
		t.Fatalf("subsequent GetOrGenerate after panic recovery failed: ct=%q len=%d err=%v", gotCT, len(gotThumb), okErr)
	}
}

// interceptingBlobStore 在 Get/Stat 时触发回调，用于确定性模拟 Reconcile 读批后、写库前的并发版本推进竞态。
type interceptingBlobStore struct {
	BlobStore
	onAccess  func(rel string)
	failDelMu sync.Mutex
	failDel   bool
}

func (b *interceptingBlobStore) Get(rel string) ([]byte, error) {
	if b.onAccess != nil {
		b.onAccess(rel)
	}
	return b.BlobStore.Get(rel)
}

func (b *interceptingBlobStore) Stat(rel string) (os.FileInfo, error) {
	if b.onAccess != nil {
		b.onAccess(rel)
	}
	return b.BlobStore.Stat(rel)
}

func (b *interceptingBlobStore) Delete(rel string) error {
	b.failDelMu.Lock()
	shouldFail := b.failDel
	b.failDelMu.Unlock()
	if shouldFail {
		return errors.New("simulated file handle busy on windows")
	}
	return b.BlobStore.Delete(rel)
}

func (b *interceptingBlobStore) setFailDelete(v bool) {
	b.failDelMu.Lock()
	b.failDel = v
	b.failDelMu.Unlock()
}

// TestP4_C3_ReconcileOptimisticCASNeverRevivesExpiredAndRetriesFailedLocalDeletes 覆盖 C-3：
// 1. ReconcileLocalBlobs / ReconcileLocalBlobsFast / ReconcileStagingBlobs / ReconcileStagingBlobsFast 携带 version 乐观 CAS，
//    并发版本已推进时绝不覆写新状态；
// 2. 严禁复活 local_expired=true 的已过期本地图，且在事务外幂等续删残留过期文件（保护未同步 both 唯一副本）；
// 3. RetentionRunner.RunLocalRetention 删盘失败后登记内存待续删集合，下次巡检自动重试彻底清除残留文件。
func TestP4_C3_ReconcileOptimisticCASNeverRevivesExpiredAndRetriesFailedLocalDeletes(t *testing.T) {
	day0 := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:            false,
		Mode:               config.ImageStorageModeLocal,
		DefaultNodeID:      "node-a",
		Nodes:              []config.WebDAVNodeConfig{testNodeA()},
		LocalRetentionDays: 15,
	})
	env.h.clock.Set(day0)
	ctx := context.Background()

	img := makeValidPNG(t, 16, 16, color.RGBA{R: 60, G: 90, B: 140, A: 255})
	sum := sha256.Sum256(img)
	hexSum := hex.EncodeToString(sum[:])

	// 1. 并发对账 version CAS：ReconcileLocalBlobs 读出 local_available=false (version=1) 后，
	//    在校验磁盘文件期间，模拟 RetentionRunner 并发将其推进为 local_expired=true, version=2；
	//    ReconcileLocalBlobs 写回 CAS 遇 RowsAffected==0 必须自动跳过，绝不将其复活为 local_available=true！
	relCAS := "2026/03/01/c3_cas_race.png"
	if err := env.h.blobs.Save(relCAS, img); err != nil {
		t.Fatal(err)
	}
	if err := env.h.catalog.Upsert(MediaMetadata{
		Rel:           relCAS,
		Size:          int64(len(img)),
		SHA256:        hexSum,
		Storage:       "local",
		Local:         false,
		LocalExpired:  false,
		ReplicaStatus: ReplicaStatusMissingLocal,
		CreatedAt:     FormatCreatedAt(day0),
		TaskID:        "t-c3-cas",
		Extra:         map[string]any{"api_key_id": "key-1"},
	}); err != nil {
		t.Fatal(err)
	}

	var bumpedOnce atomic.Bool
	wrappedBlobs := &interceptingBlobStore{
		BlobStore: env.h.blobs,
		onAccess: func(r string) {
			if r == relCAS && bumpedOnce.CompareAndSwap(false, true) {
				_ = env.h.sqlStore.DB().Model(&storage.GalleryItemRow{}).
					Where("rel_hash = ?", storage.HashKeySHA256(relCAS)).
					Updates(map[string]any{
						"local_available": false,
						"local_expired":   true,
						"replica_status":  ReplicaStatusExpired,
						"version":         gorm.Expr("version + 1"),
					}).Error
			}
		},
	}
	if _, _, err := env.h.catalog.ReconcileLocalBlobs(ctx, wrappedBlobs); err != nil {
		t.Fatalf("ReconcileLocalBlobs failed: %v", err)
	}
	metaCAS, ok := env.h.catalog.Get(relCAS)
	if !ok || metaCAS.Local || !metaCAS.LocalExpired || metaCAS.ReplicaStatus != ReplicaStatusExpired {
		t.Fatalf("ReconcileLocalBlobs clobbered newer concurrent version! got=%+v", metaCAS)
	}

	// 2. 再次执行 ReconcileLocalBlobs / ReconcileLocalBlobsFast：面对 local_expired=true 且磁盘残留文件，
	//    绝不可复活 Local=true，且必须在事务外自动续删残留文件！
	if !env.h.blobs.Exists(relCAS) {
		t.Fatal("expected leftover file before second reconcile")
	}
	if _, _, err := env.h.catalog.ReconcileLocalBlobsFast(ctx, env.h.blobs); err != nil {
		t.Fatalf("ReconcileLocalBlobsFast failed: %v", err)
	}
	metaAfterClean, _ := env.h.catalog.Get(relCAS)
	if metaAfterClean.Local || !metaAfterClean.LocalExpired || metaAfterClean.ReplicaStatus != ReplicaStatusExpired {
		t.Fatalf("ReconcileLocalBlobsFast revived local_expired item! got=%+v", metaAfterClean)
	}
	if env.h.blobs.Exists(relCAS) {
		t.Fatal("ReconcileLocalBlobsFast must delete leftover local_expired file on disk")
	}

	// 同时验证 Staging 对账 CAS：并发推进版本为 synced 后，ReconcileStagingBlobsFast 绝不回退状态。
	relStageCAS := "2026/03/01/c3_stage_cas.png"
	if err := env.staging.Save(relStageCAS, img); err != nil {
		t.Fatal(err)
	}
	if err := env.h.catalog.Upsert(MediaMetadata{
		Rel:              relStageCAS,
		Size:             int64(len(img)),
		SHA256:           hexSum,
		Storage:          "webdav",
		StagingPath:      relStageCAS,
		StagingAvailable: false,
		ReplicaStatus:    ReplicaStatusMissingLocal,
		CreatedAt:        FormatCreatedAt(day0),
	}); err != nil {
		t.Fatal(err)
	}
	var stageBumped atomic.Bool
	wrappedStaging := &interceptingBlobStore{
		BlobStore: env.staging,
		onAccess: func(r string) {
			if r == relStageCAS && stageBumped.CompareAndSwap(false, true) {
				_ = env.h.sqlStore.DB().Model(&storage.GalleryItemRow{}).
					Where("rel_hash = ?", storage.HashKeySHA256(relStageCAS)).
					Updates(map[string]any{
						"webdav_available":  true,
						"staging_available": false,
						"staging_path":      "",
						"replica_status":    ReplicaStatusSynced,
						"version":           gorm.Expr("version + 1"),
					}).Error
			}
		},
	}
	if _, _, err := env.h.catalog.ReconcileStagingBlobsFast(ctx, wrappedStaging); err != nil {
		t.Fatalf("ReconcileStagingBlobsFast failed: %v", err)
	}
	metaStageCAS, _ := env.h.catalog.Get(relStageCAS)
	if !metaStageCAS.WebDAV || metaStageCAS.StagingAvailable || metaStageCAS.ReplicaStatus != ReplicaStatusSynced {
		t.Fatalf("ReconcileStagingBlobsFast clobbered newer synced state: %+v", metaStageCAS)
	}
	_ = env.staging.Delete(relStageCAS)

	// 3. RetentionRunner 删盘失败自动登记 pendingLocalDeletes 并在下次 RunLocalRetention 续删。
	relPendingDel := "2026/03/01/c3_pending_del.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relPendingDel, CreatedAt: FormatCreatedAt(day0), TaskID: "t-c3-del", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: img,
	}); err != nil {
		t.Fatal(err)
	}
	flakyBlobs := &interceptingBlobStore{BlobStore: env.h.blobs}
	flakyBlobs.setFailDelete(true)
	env.retention.blobs = flakyBlobs

	env.h.clock.Set(day0.Add(20 * 24 * time.Hour))
	rep1, err := env.retention.RunLocalRetention(ctx)
	if err != nil {
		t.Fatalf("RunLocalRetention #1 failed: %v", err)
	}
	if rep1.Errors != 1 || rep1.Removed != 0 {
		t.Fatalf("expected 1 delete error and 0 removed on locked file, got %+v", rep1)
	}
	metaLocked, _ := env.h.catalog.Get(relPendingDel)
	if metaLocked.Local || !metaLocked.LocalExpired {
		t.Fatalf("DB must already be marked local_expired=true: %+v", metaLocked)
	}
	if !env.h.blobs.Exists(relPendingDel) {
		t.Fatal("file should still exist while delete failed")
	}

	// 解除删盘故障，执行第二次 RunLocalRetention -> 开头自动续删残留文件！
	flakyBlobs.setFailDelete(false)
	rep2, err := env.retention.RunLocalRetention(ctx)
	if err != nil {
		t.Fatalf("RunLocalRetention #2 failed: %v", err)
	}
	if rep2.Removed != 1 || rep2.Errors != 0 {
		t.Fatalf("expected pending local delete retry to remove 1 file with 0 errors, got %+v", rep2)
	}
	if env.h.blobs.Exists(relPendingDel) {
		t.Fatal("leftover file must be deleted after RunLocalRetention retry")
	}
}

// TestP4_W1_W2_N5_RemoteURLHiddenSanitizeHardeningAndHistorySyncExpiry 覆盖 W-1、W-2 与 N-5：
// 1. W-1：MediaMetadata JSON 序列化永不输出 remote_url（Go 字段保留内部兼容）；
// 2. W-2：SanitizeRemoteError 短凭据 len>=3 门槛不破坏正常单词与 [REDACTED]/[REDACTED_URL]，
//    剥离 x509 SAN 域名列表、dial/read/write tcp 与 lookup 地址、RFC 3986 %20/%3A（大小写不敏感）与引号转义密码；
// 3. N-5：ApplyReplicaExpiry 对正在进行 Q1 历史同步（pending_sync）的超期本地图保持 Expired=false。
func TestP4_W1_W2_N5_RemoteURLHiddenSanitizeHardeningAndHistorySyncExpiry(t *testing.T) {
	t.Parallel()

	// 1. W-1：MediaMetadata.RemoteURL 永不出现在 JSON 响应中。
	meta := MediaMetadata{
		Rel:       "2026/12/27/w1.png",
		Storage:   "webdav",
		WebDAV:    true,
		RemoteURL: "https://secret-dav.internal.corp/dav/2026/12/27/w1.png",
	}
	if meta.RemoteURL == "" {
		t.Fatal("internal Go field RemoteURL must remain readable")
	}
	rawJSON, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("json.Marshal(MediaMetadata): %v", err)
	}
	jsonStr := string(rawJSON)
	if strings.Contains(jsonStr, "remote_url") || strings.Contains(jsonStr, "secret-dav.internal.corp") {
		t.Fatalf("MediaMetadata JSON leaked remote_url: %s", jsonStr)
	}

	// 2. W-2A：1-2 字符短凭据与与占位符同子串的凭据（"RED" / "URL"）绝不破坏 [REDACTED] / [REDACTED_URL] 或普通单词。
	shortNode := RemoteNode{
		ID:       "n-short",
		URL:      "https://dav.corp.internal:8443/webdav",
		RootPath: "/URL",
		Username: "ed",
		Password: "re",
	}
	rawShortErr := errors.New(`Put "https://ed:re@dav.corp.internal:8443/webdav/a.png": redirect failed (Authorization: Basic ZWQ6cmU=, password=re)`)
	gotShort := SanitizeRemoteError(rawShortErr, shortNode)
	if !strings.Contains(gotShort, "[REDACTED_URL]") || !strings.Contains(gotShort, "redirect failed") {
		t.Fatalf("short credentials mangled placeholders or English words: %q", gotShort)
	}
	if strings.Contains(gotShort, "ed:re") || strings.Contains(gotShort, "ZWQ6cmU=") || strings.Contains(gotShort, "password=re") || strings.Contains(gotShort, "dav.corp.internal") {
		t.Fatalf("short credentials or host leaked: %q", gotShort)
	}

	// W-2B：凭据本身包含 RED / URL / ACTED，且夹带 x509 SAN、网络 IP/主机、RFC 3986 %20/%3a 与引号转义密码。
	trickyNode := RemoteNode{
		ID:       "n-tricky",
		URL:      "https://dav-gw.example.internal/dav",
		RootPath: "jovemage",
		Username: "RED_USER",
		Password: `My Pass:123"q\z`,
	}
	rawComplexErr := errors.New(
		`Put "https://dav-gw.example.internal/dav/img.png": ` +
			`tls: failed to verify certificate: x509: certificate is valid for san-a.secret.lan, *.secret.lan, not dav-gw.example.internal; ` +
			`dial tcp 10.24.36.48:443: lookup internal-dns.secret.lan: ` +
			`read tcp [fd00:1234::1]:443->[fd00:1234::2]:55112: ` +
			`auth failed for RED_USER with escaped=My%20Pass%3a123%22q%5cz and quoted="My Pass:123\"q\\z"`,
	)
	gotComplex := SanitizeRemoteError(rawComplexErr, trickyNode)
	for _, forbidden := range []string{
		"san-a.secret.lan",
		"*.secret.lan",
		"dav-gw.example.internal",
		"10.24.36.48",
		"internal-dns.secret.lan",
		"fd00:1234",
		"RED_USER",
		"My%20Pass",
		"%3a123",
		`My Pass:123`,
		`123\"q\\z`,
		"[R[REDACTED]",
		"[REDACTED_[REDACTED]]",
	} {
		if strings.Contains(gotComplex, forbidden) {
			t.Fatalf("SanitizeRemoteError leaked or corrupted %q in output: %q", forbidden, gotComplex)
		}
	}

	// 3. N-5：Q1 历史同步在途（ReplicaStatus == pending_sync）的超期本地图保持 Expired=false。
	day0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	day20 := day0.Add(20 * 24 * time.Hour)
	histPending := MediaMetadata{
		Rel:           "2026/01/01/hist_pending.png",
		CreatedAt:     FormatCreatedAt(day0),
		Storage:       "local",
		Local:         true,
		WebDAV:        false,
		LocalExpired:  false,
		RemoteExpired: false,
		WebDAVNodeID:  "node-a",
		ReplicaStatus: ReplicaStatusPendingSync,
	}
	evaluated := ApplyReplicaExpiry(histPending, day20, 15, 0, false)
	if evaluated.Expired {
		t.Fatalf("history-sync pending_sync local image must keep Expired=false while protected, got %+v", evaluated)
	}
}

// TestP4_W7_W8_ReconcileCrashWindowRemoteExpiryAndDeadNodeDeletion 覆盖 W-7、W-8 与 N-1：
// 1. W-7：开启远端自动清理且已达保留期时，若远端对象已 404（RunRemoteRetention 删远端后写库前崩溃窗口），
//    ReconcileRemoteReplicas 自动补标 remote_expired=true（无其他副本时 expired），阻断 StartHistorySync 重新上传；
// 2. N-1：first_verified_at_s 为 0 时，COALESCE(NULLIF(first_verified_at_s, 0), ?) 正确修正为首次核验时间戳且后续 write-once；
// 3. W-8：旧节点损毁且经远端对账 + 本地过期后无任何可用副本与未完成同步任务时，CountNodeReferences 返回 0 放行删除废弃节点。
func TestP4_W7_W8_ReconcileCrashWindowRemoteExpiryAndDeadNodeDeletion(t *testing.T) {
	day0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:             true,
		Mode:                config.ImageStorageModeBoth,
		DefaultNodeID:       "node-a",
		Nodes:               []config.WebDAVNodeConfig{testNodeA(), testNodeB()},
		LocalRetentionDays:  0,
		WebDAVRetentionDays: 30,
		WebDAVAutoCleanup:   true,
	})
	env.h.clock.Set(day0)
	ctx := context.Background()

	img := makeValidPNG(t, 20, 20, color.RGBA{R: 150, G: 80, B: 40, A: 255})
	sum := sha256.Sum256(img)
	hexSum := hex.EncodeToString(sum[:])

	// 1. 准备两条已核验记录（t0 核验）：一条 both 仍有本地副本，一条纯 webdav 无本地副本；另准备一条 first_verified_at_s=0 的历史记录。
	t0 := day0.Unix()
	relBothCrash := "2026/01/01/w7_both_crash.png"
	relWebdavCrash := "2026/01/01/w7_webdav_crash.png"
	relZeroVerified := "2026/01/01/n1_zero_verified.png"

	if err := env.h.blobs.Save(relBothCrash, img); err != nil {
		t.Fatal(err)
	}
	env.remote.putDirect("node-a", relZeroVerified, img)

	for _, item := range []MediaMetadata{
		{
			Rel: relBothCrash, Size: int64(len(img)), SHA256: hexSum, Storage: "both",
			Local: true, WebDAV: true, WebDAVNodeID: "node-a", RemoteObjectPath: relBothCrash,
			FirstVerifiedAtS: &t0, ReplicaStatus: ReplicaStatusSynced, CreatedAt: FormatCreatedAt(day0),
			TaskID: "t-w7-both", Extra: map[string]any{"api_key_id": "key-1"},
		},
		{
			Rel: relWebdavCrash, Size: int64(len(img)), SHA256: hexSum, Storage: "webdav",
			Local: false, WebDAV: true, WebDAVNodeID: "node-a", RemoteObjectPath: relWebdavCrash,
			FirstVerifiedAtS: &t0, ReplicaStatus: ReplicaStatusSynced, CreatedAt: FormatCreatedAt(day0),
			TaskID: "t-w7-dav", Extra: map[string]any{"api_key_id": "key-1"},
		},
		{
			Rel: relZeroVerified, Size: int64(len(img)), SHA256: hexSum, Storage: "webdav",
			Local: false, WebDAV: false, WebDAVNodeID: "node-a", RemoteObjectPath: relZeroVerified,
			ReplicaStatus: ReplicaStatusMissingLocal, CreatedAt: FormatCreatedAt(day0),
			TaskID: "t-n1-zero", Extra: map[string]any{"api_key_id": "key-1"},
		},
	} {
		if err := env.h.catalog.Upsert(item); err != nil {
			t.Fatal(err)
		}
	}
	// 强制将 relZeroVerified 的 first_verified_at_s 写成 0 以验证 NULLIF(first_verified_at_s, 0)。
	if err := env.h.sqlStore.DB().Model(&storage.GalleryItemRow{}).
		Where("rel_hash = ?", storage.HashKeySHA256(relZeroVerified)).
		Update("first_verified_at_s", 0).Error; err != nil {
		t.Fatal(err)
	}

	// 推进至第 31 天（已满 30 天远端保留期），此时 relBothCrash 与 relWebdavCrash 在远端均已 404（模拟删后写库前崩溃）。
	day31 := day0.Add(31 * 24 * time.Hour)
	env.h.clock.Set(day31)
	recOut, err := env.worker.ReconcileRemoteReplicas(ctx, "node-a")
	if err != nil {
		t.Fatalf("ReconcileRemoteReplicas failed: %v", err)
	}
	if recOut.Missing != 2 || recOut.Verified != 1 {
		t.Fatalf("unexpected ReconcileRemoteReplicas result: %+v", recOut)
	}

	mBoth, _ := env.h.catalog.Get(relBothCrash)
	if mBoth.WebDAV || !mBoth.RemoteExpired || mBoth.ReplicaStatus != ReplicaStatusAvailable {
		t.Fatalf("W-7 crash-window both item must mark RemoteExpired=true & available: %+v", mBoth)
	}
	mDav, _ := env.h.catalog.Get(relWebdavCrash)
	if mDav.WebDAV || !mDav.RemoteExpired || mDav.ReplicaStatus != ReplicaStatusExpired {
		t.Fatalf("W-7 crash-window webdav-only item must mark RemoteExpired=true & expired: %+v", mDav)
	}
	mZero, _ := env.h.catalog.Get(relZeroVerified)
	if mZero.FirstVerifiedAtS == nil || *mZero.FirstVerifiedAtS != day31.Unix() {
		t.Fatalf("N-1 NULLIF(first_verified_at_s, 0) failed: got=%v want=%d", mZero.FirstVerifiedAtS, day31.Unix())
	}

	// 验证 StartHistorySync 绝不将 relBothCrash 重新排队上传！
	hs, err := env.worker.StartHistorySync(ctx, "node-a")
	if err != nil {
		t.Fatalf("StartHistorySync failed: %v", err)
	}
	if hs.Enqueued != 0 || hs.SkippedExpired < 1 {
		t.Fatalf("W-7 remote-expired item must not be re-enqueued by StartHistorySync: %+v", hs)
	}

	// 2. W-8：模拟 node-b 上关联的图片因节点物理损毁已对账为 webdav_available=false（且未开启远端清理故 remote_expired=false），
	//    同时本地也已过期无任何副本、无未完成同步任务 -> 必须允许管理员删除废弃节点 node-b！
	relDeadNode := "2026/01/01/w8_dead_node.png"
	if err := env.h.catalog.Upsert(MediaMetadata{
		Rel:              relDeadNode,
		Size:             int64(len(img)),
		SHA256:           hexSum,
		Storage:          "webdav",
		Local:            false,
		WebDAV:           true,
		WebDAVNodeID:     "node-b",
		RemoteObjectPath: relDeadNode,
		LocalExpired:     true,
		RemoteExpired:    false,
		ReplicaStatus:    ReplicaStatusSynced,
		CreatedAt:        FormatCreatedAt(day0),
		TaskID:           "t-w8",
		Extra:            map[string]any{"api_key_id": "key-1"},
	}); err != nil {
		t.Fatal(err)
	}
	// 对账前 webdav_available=true（保护 data_only 待核验项）：禁止删除 node-b！
	refBefore, err := env.replicas.HasNodeReferences(ctx, "node-b")
	if err != nil || !refBefore.HasReferences || refBefore.GalleryItems != 1 {
		t.Fatalf("expected node-b protected while webdav_available=true: %+v err=%v", refBefore, err)
	}

	// 关闭远端自动清理并执行 node-b 远端对账 -> 确认远端 404，切换为 webdav_available=false, replica_status=expired（remote_expired 仍为 false）。
	cfgNoAuto := env.replicas.StorageConfig()
	cfgNoAuto.WebDAVAutoCleanup = false
	env.setConfig(cfgNoAuto)
	if _, err := env.worker.ReconcileRemoteReplicas(ctx, "node-b"); err != nil {
		t.Fatalf("ReconcileRemoteReplicas(node-b) failed: %v", err)
	}

	// 此时该记录无远端、无本地、无暂存、无未完成同步任务（终态死记录） -> CountNodeReferences 必须放行删除 node-b！
	refAfter, err := env.replicas.HasNodeReferences(ctx, "node-b")
	if err != nil || refAfter.HasReferences || refAfter.GalleryItems != 0 {
		t.Fatalf("W-8 terminal replica-less record must NOT block deleting dead node-b: %+v err=%v", refAfter, err)
	}
	nextCfgDropB := cfgNoAuto
	nextCfgDropB.Nodes = []config.WebDAVNodeConfig{testNodeA()}
	if err := env.replicas.ValidateNodeMutation(ctx, cfgNoAuto, nextCfgDropB); err != nil {
		t.Fatalf("ValidateNodeMutation should allow deleting dead node-b, got: %v", err)
	}
}

// TestP4_W9_ServeAuthorizedOriginalStreamingRemoteHeadGetStrictAndSnapshotLock 覆盖 W-9：
// 1. ServeAuthorizedOriginal 本地流式输出（含 Range 206 与 HEAD 零远端请求）+ 本地文件大小损坏自动回落远端；
// 2. 远端独有图收到 HEAD 请求仅调 Remote.Head 返回响应头，0 次 Remote.Get 下载整图；
// 3. SQLCatalog.GetStrict 精确区分 ErrRecordNotFound (false, nil) 与已关闭数据库的底层错误 (false, err)，以及 CountItems 计数；
// 4. ImageService 在 webdav 模式慢速远端上传（Put + VerifyIntegrity）期间不持有 SnapshotCoordinator 读锁，在线备份 LockSnapshot() 毫秒级直通。
func TestP4_W9_ServeAuthorizedOriginalStreamingRemoteHeadGetStrictAndSnapshotLock(t *testing.T) {
	env := newP4TestEnv(t, config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeBoth,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	ctx := context.Background()

	imgLocal := makeValidPNG(t, 32, 32, color.RGBA{R: 12, G: 130, B: 210, A: 255})
	imgRemote := makeValidPNG(t, 32, 32, color.RGBA{R: 210, G: 90, B: 30, A: 255})

	// 1. 保存并同步一张 both 图（本地+远端）与一张纯 webdav 远端图。
	relBoth := "2026/12/27/w9_stream_both.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relBoth, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "t-w9-both", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: imgLocal,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.worker.DrainAllDue(ctx); err != nil {
		t.Fatal(err)
	}

	env.setConfig(config.ImageStorageConfig{
		Enabled:       true,
		Mode:          config.ImageStorageModeWebDAV,
		DefaultNodeID: "node-a",
		Nodes:         []config.WebDAVNodeConfig{testNodeA()},
	})
	relRemote := "2026/12/27/w9_head_remote.png"
	if _, err := env.replicas.SaveImageWithReplica(ctx, SaveReplicaInput{
		Meta:    MediaMetadata{Rel: relRemote, CreatedAt: FormatCreatedAt(env.h.clock.Now()), TaskID: "t-w9-rem", Extra: map[string]any{"api_key_id": "key-1"}},
		Payload: imgRemote,
	}); err != nil {
		t.Fatal(err)
	}
	env.remote.resetStats()

	// 1A. 本地流式 GET 与 Range 请求（0 次远端请求）。
	recGet := httptest.NewRecorder()
	reqGet := httptest.NewRequest(http.MethodGet, "/images/"+relBoth, nil)
	if err := env.replicas.ServeAuthorizedOriginal(recGet, reqGet, relBoth); err != nil {
		t.Fatalf("ServeAuthorizedOriginal local GET failed: %v", err)
	}
	if recGet.Code != http.StatusOK || !bytes.Equal(recGet.Body.Bytes(), imgLocal) || recGet.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("local stream GET mismatch: code=%d ct=%q len=%d", recGet.Code, recGet.Header().Get("Content-Type"), recGet.Body.Len())
	}

	recRange := httptest.NewRecorder()
	reqRange := httptest.NewRequest(http.MethodGet, "/images/"+relBoth, nil)
	reqRange.Header.Set("Range", "bytes=0-7")
	if err := env.replicas.ServeAuthorizedOriginal(recRange, reqRange, relBoth); err != nil {
		t.Fatalf("ServeAuthorizedOriginal local Range failed: %v", err)
	}
	if recRange.Code != http.StatusPartialContent || !bytes.Equal(recRange.Body.Bytes(), imgLocal[:8]) {
		t.Fatalf("local stream Range expected 206 PNG magic, got code=%d body=%x", recRange.Code, recRange.Body.Bytes())
	}
	if env.remote.stats("node-a").Total() != 0 {
		t.Fatalf("local ServeAuthorizedOriginal must make 0 remote calls, got %+v", env.remote.stats("node-a"))
	}

	// 1B. 破坏本地文件长度（模拟磁盘半截损坏文件），ServeAuthorizedOriginal 自动回落已核验 WebDAV 副本成功输出完整原图！
	if err := env.h.blobs.Save(relBoth, []byte("truncated")); err != nil {
		t.Fatal(err)
	}
	recFallback := httptest.NewRecorder()
	reqFallback := httptest.NewRequest(http.MethodGet, "/images/"+relBoth, nil)
	if err := env.replicas.ServeAuthorizedOriginal(recFallback, reqFallback, relBoth); err != nil {
		t.Fatalf("ServeAuthorizedOriginal fallback to remote failed: %v", err)
	}
	if recFallback.Code != http.StatusOK || !bytes.Equal(recFallback.Body.Bytes(), imgLocal) {
		t.Fatalf("fallback to remote returned wrong response: code=%d len=%d", recFallback.Code, recFallback.Body.Len())
	}

	// 2. 远端独有图收到 HEAD 请求：必须只调 Remote.Head（Head==1, Get==0），绝不下载整张远端图片！
	env.remote.resetStats()
	recHead := httptest.NewRecorder()
	reqHead := httptest.NewRequest(http.MethodHead, "/images/"+relRemote, nil)
	if err := env.replicas.ServeAuthorizedOriginal(recHead, reqHead, relRemote); err != nil {
		t.Fatalf("ServeAuthorizedOriginal remote HEAD failed: %v", err)
	}
	stHead := env.remote.stats("node-a")
	if stHead.Head != 1 || stHead.Get != 0 {
		t.Fatalf("remote HEAD must call Head=1 and Get=0, got %+v", stHead)
	}
	if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 || recHead.Header().Get("Content-Length") != fmt.Sprintf("%d", len(imgRemote)) {
		t.Fatalf("remote HEAD response mismatch: code=%d cl=%q bodyLen=%d", recHead.Code, recHead.Header().Get("Content-Length"), recHead.Body.Len())
	}

	// 3. 验证 ImageService 在 webdav 模式慢速上传期间绝不持有 SnapshotCoordinator 读锁阻塞 LockSnapshot()。
	coord := backup.NewSnapshotCoordinator()
	inPut := make(chan struct{})
	releasePut := make(chan struct{})
	env.remote.putHook = func(_ context.Context, node RemoteNode, objectRel string, content []byte) (bool, error) {
		close(inPut)
		<-releasePut
		env.remote.putDirect(node.ID, objectRel, content)
		return true, nil
	}
	svc, err := NewImageService(ImageServiceConfig{
		ExecutionLedger:     env.h.execStore,
		ResolveModel:        defaultTestModelResolver(),
		Executor: ChannelExecutorFunc(func(_ context.Context, _ ProviderRequest) (ProviderOutput, error) {
			return ProviderOutput{Images: []ProviderImageOutput{{Bytes: imgRemote, ContentType: "image/png"}}, OutboundCount: 1}, nil
		}),
		Pool:                env.h.pool,
		ProxyResolver:       env.h.proxyRes,
		SnapshotCoordinator: coord,
		Cooldown:            env.h.cooldown,
		Circuit:             env.h.circuit,
		Gallery:             Gallery{Blobs: env.h.blobs, Catalog: env.h.catalog, Tags: env.h.tags, Replicas: env.replicas},
		ReplicaManager:      env.replicas,
		UsageRepo:           env.h.usageRepo,
		CallLogs:            env.h.logsRepo,
		Now:                 env.h.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}

	execErrCh := make(chan error, 1)
	go func() {
		_, e := svc.Execute(ctx, ExecuteRequest{
			CallerKind:     CallerAPIKey,
			CallerID:       "key-lock",
			IdempotencyKey: "idem-w9-no-snap-block",
			Operation:      OpGenerate,
			Model:          "gpt-image-2",
			Prompt:         "webdav upload must not hold snapshot lock",
			ResponseFormat: "url",
			N:              1,
		})
		execErrCh <- e
	}()
	<-inPut

	// 远端 Put 阻塞期间，在线备份请求独占 LockSnapshot() 必须立即成功（绝不被慢速 WebDAV 上传卡住）！
	lockAcquired := make(chan func(), 1)
	go func() {
		lockAcquired <- coord.LockSnapshot()
	}()
	select {
	case unlockSnap := <-lockAcquired:
		unlockSnap()
	case <-time.After(300 * time.Millisecond):
		close(releasePut)
		t.Fatal("SnapshotCoordinator.LockSnapshot() was blocked during remote WebDAV upload!")
	}
	close(releasePut)
	if execErr := <-execErrCh; execErr != nil {
		t.Fatalf("Execute failed after releasing WebDAV Put: %v", execErr)
	}
	env.remote.putHook = nil

	// 4. 验证 SQLCatalog.CountItems 与 GetStrict 的存在 / 不存在 / DB 故障三态严格区分。
	cnt, err := env.h.catalog.CountItems(ctx)
	if err != nil || cnt != 3 {
		t.Fatalf("CountItems = %d err=%v, want 3", cnt, err)
	}
	gotMeta, found, err := env.h.catalog.GetStrict(ctx, relRemote)
	if err != nil || !found || gotMeta.Rel != relRemote {
		t.Fatalf("GetStrict existing = found:%v err:%v meta:%+v", found, err, gotMeta)
	}
	_, foundMiss, errMiss := env.h.catalog.GetStrict(ctx, "2026/12/27/does_not_exist.png")
	if errMiss != nil || foundMiss {
		t.Fatalf("GetStrict missing must return (false, nil), got found=%v err=%v", foundMiss, errMiss)
	}

	// 关闭独立 SQLStore 验证 GetStrict 与 ServeAuthorizedOriginal 传播底层数据库故障而非伪装为 ErrNotFound。
	closedStore := openTestMediaSQLStore(t)
	closedCat, err := NewSQLCatalog(closedStore)
	if err != nil {
		t.Fatal(err)
	}
	closedMgr, err := NewReplicaManager(ReplicaManagerConfig{
		SQLStore: closedStore,
		Catalog:  closedCat,
		Blobs:    env.h.blobs,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := closedStore.Close(); err != nil {
		t.Fatal(err)
	}
	if _, foundClosed, dbErr := closedCat.GetStrict(ctx, relRemote); dbErr == nil || foundClosed {
		t.Fatalf("GetStrict on closed DB must return non-nil error, got found=%v err=%v", foundClosed, dbErr)
	}
	if _, countErr := closedCat.CountItems(ctx); countErr == nil {
		t.Fatal("CountItems on closed DB must return non-nil error")
	}
	recClosed := httptest.NewRecorder()
	reqClosed := httptest.NewRequest(http.MethodGet, "/images/"+relRemote, nil)
	if serveErr := closedMgr.ServeAuthorizedOriginal(recClosed, reqClosed, relRemote); serveErr == nil || errors.Is(serveErr, ErrNotFound) {
		t.Fatalf("ServeAuthorizedOriginal on closed DB must return DB error (not ErrNotFound), got %v", serveErr)
	}

	// 5. W-NEW-2：RollbackSavedReplica 回滚已核验 WebDAV 副本时必须同步尽力清理远端孤儿对象。
	if !env.remote.hasObject("node-a", relRemote) {
		t.Fatalf("expected relRemote present on node-a before rollback")
	}
	env.replicas.RollbackSavedReplica(relRemote)
	if env.remote.hasObject("node-a", relRemote) {
		t.Fatal("W-NEW-2 violated: RollbackSavedReplica left orphan remote object on WebDAV node-a")
	}
}

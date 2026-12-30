//go:build dbintegration

package backup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/auth"
	"github.com/jiujiu532/jovemage/internal/backup"
	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/httpapi"
	"github.com/jiujiu532/jovemage/internal/media"
	"github.com/jiujiu532/jovemage/internal/storage"
	"github.com/jiujiu532/jovemage/internal/testkit"
	"github.com/jiujiu532/jovemage/internal/testkit/p7db"
	"github.com/jiujiu532/jovemage/internal/usage"
	"gorm.io/gorm"
)

const crossDBAppVersion = "1.0.0"

type crossDBBackendSpec struct {
	name    string
	backend string
	envKey  string
}

var crossDBBackends = []crossDBBackendSpec{
	{name: "sqlite", backend: storage.BackendSQLite},
	{name: "mysql", backend: storage.BackendMySQL, envKey: "JOVEMAGE_TEST_MYSQL_DSN"},
	{name: "postgres", backend: storage.BackendPostgres, envKey: "JOVEMAGE_TEST_POSTGRES_DSN"},
}

// 只清理由本用例在空库新建的表；关闭重开时把清理责任交给新句柄。
type crossDBInstance struct {
	store *storage.SQLStore
	opts  storage.SQLOpenOptions
	cfg   *config.Store
	dir   string
}

func (db *crossDBInstance) finish(t *testing.T) {
	t.Helper()
	if db.store == nil {
		return
	}
	defer func() {
		if err := db.store.Close(); err != nil {
			t.Errorf("close %s: %v", db.opts.Backend, err)
		}
		db.store = nil
	}()
	if db.opts.Backend != storage.BackendSQLite {
		var meta storage.InstallMeta
		if err := db.store.DB().Take(&meta).Error; err != nil || meta.InstanceID != db.opts.InstanceID {
			t.Error("refusing to clear database with mismatched installation identity")
			return
		}
		for _, tbl := range storage.KnownSchemaTableNames() {
			if err := db.store.DB().Exec("DROP TABLE IF EXISTS " + tbl).Error; err != nil {
				t.Errorf("cleanup %s: %v", tbl, err)
			}
		}
	}
}

func (db *crossDBInstance) reopen(t *testing.T, original map[string]any) {
	t.Helper()
	if err := db.store.Close(); err != nil {
		t.Fatal(err)
	}
	db.store = nil
	cfg, err := config.Load(config.LoadOptions{Path: db.cfg.Path(), Env: testkit.CleanEnv(nil)})
	if err != nil {
		t.Fatal(err)
	}
	// 重新从磁盘读取安装身份和连接配置。先比对，绝不连接归档指定的其他目标。
	raw := cfg.Raw()
	for _, key := range []string{config.InstanceIDKey, config.InstallStateKey, config.StorageConfigKey, config.AdminPasswordHashKey} {
		if !reflect.DeepEqual(original[key], raw[key]) {
			t.Fatalf("target setting %s changed", key)
		}
	}
	db.cfg = cfg
	db.opts.Mode = storage.OpenModeOpenExisting
	db.opts.InstanceID = raw[config.InstanceIDKey].(string)
	db.store, err = storage.OpenSQL(context.Background(), db.opts)
	if err != nil {
		t.Fatalf("reopen %s: %v", db.opts.Backend, err)
	}
}

func openFreshIsolatedSQLStore(t *testing.T, spec crossDBBackendSpec, dsn string, label string) *crossDBInstance {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	instID, err := storage.GenerateInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	adminHash, err := config.HashAdminPassword("crossdb-admin-" + label + "-2026")
	if err != nil {
		t.Fatal(err)
	}
	storageSettings := map[string]any{"backend": spec.backend}
	if spec.backend == storage.BackendSQLite {
		storageSettings["sqlite_path"] = filepath.Join(dir, label+".db")
	}
	cfgRaw := map[string]any{
		config.InstanceIDKey:        instID,
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: adminHash,
		config.StorageConfigKey:     storageSettings,
		"image_model_name":          "gpt-image-" + label,
		"log_levels":                []string{"info", "error"},
		"proxy_profiles": []any{
			map[string]any{"id": "prof-" + label, "name": "Profile " + label, "url": "http://u:p@127.0.0.1:7890"},
		},
	}
	if err := config.WriteBootstrapConfig(ctx, cfgPath, cfgRaw); err != nil {
		t.Fatalf("WriteBootstrapConfig(%s): %v", label, err)
	}
	cfgStore, err := config.Load(config.LoadOptions{Path: cfgPath, Env: testkit.CleanEnv(nil)})
	if err != nil {
		t.Fatalf("config.Load(%s): %v", label, err)
	}

	openOpts := storage.SQLOpenOptions{
		Backend:    spec.backend,
		DSN:        dsn,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: instID,
		AppVersion: crossDBAppVersion,
	}
	if spec.backend == storage.BackendSQLite {
		openOpts.SQLitePath = storageSettings["sqlite_path"].(string)
	}
	store, err := storage.OpenSQL(ctx, openOpts)
	if err != nil {
		t.Fatalf("OpenSQL(%s/%s): %v", spec.backend, label, err)
	}
	db := &crossDBInstance{store: store, cfg: cfgStore, opts: openOpts, dir: dir}
	t.Cleanup(func() { db.finish(t) })
	return db
}

func makeCrossDBPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 6, 6))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 6; y++ {
		for x := 0; x < 6; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// 源端与重开后的目标端使用同一请求。只模拟渠道出图，幂等指纹、归属、结算均由生产链路写入。
func crossDBImageService(t *testing.T, store *storage.SQLStore, imagesDir, tag string, executor media.ChannelExecutor) (*media.ImageService, *media.SQLExecutionStore, media.Gallery) {
	t.Helper()
	ledger, err := media.NewSQLExecutionStore(store)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := media.NewSQLCatalog(store)
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := media.NewLocalBlobStore(imagesDir)
	if err != nil {
		t.Fatal(err)
	}
	gallery := media.Gallery{Catalog: catalog, Blobs: blobs}
	meter, err := usage.NewSQLUsageDomain(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	pool := accounts.NewPoolFromRaw([]map[string]any{{
		"id": "acc_CaseA_" + tag, "source_type": "web", "channel_id": "chatgpt",
		"access_token": "tok_alpha_" + tag, "quota": 42,
	}}, accounts.PoolConfig{})
	svc, err := media.NewImageService(media.ImageServiceConfig{
		ExecutionLedger: ledger, Gallery: gallery, Pool: pool, UsageRepo: meter, Executor: executor,
		NewID: func() string { return "task_A_" + tag },
		ResolveModel: func(model string) (media.ResolvedModel, bool) {
			return media.ResolvedModel{ID: model, ChannelID: "chatgpt", LineID: "web", SupportsImage: true, ChannelEnabled: true, ProviderWired: true}, model == "gpt-image-2.6"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc, ledger, gallery
}

func crossDBRequest(tag string) media.ExecuteRequest {
	return media.ExecuteRequest{CallerKind: media.CallerAPIKey, CallerID: "key_Alpha", IdempotencyKey: "Idem-CaseSensitive-" + tag, TraceID: "trace_" + tag,
		Operation: media.OpGenerate, Model: "gpt-image-2.6", Prompt: "cross-db", N: 1, ResponseFormat: "url"}
}

func submitCrossDBImage(t *testing.T, store *storage.SQLStore, imagesDir, tag string) (string, []byte, *media.SQLExecutionStore) {
	t.Helper()
	ctx := context.Background()
	imgBytes := makeCrossDBPNG(t, 12, 134, 210)
	calls := 0
	svc, ledger, _ := crossDBImageService(t, store, imagesDir, tag, media.ChannelExecutorFunc(func(context.Context, media.ProviderRequest) (media.ProviderOutput, error) {
		calls++
		return media.ProviderOutput{Images: []media.ProviderImageOutput{{Bytes: imgBytes, ContentType: "image/png"}}, OutboundCount: 1}, nil
	}))
	result, execErr := svc.Execute(ctx, crossDBRequest(tag))
	if execErr != nil || calls != 1 || result.Replayed || len(result.SavedRels) != 1 || result.TaskID != "task_A_"+tag {
		t.Fatalf("source generation calls=%d err=%v", calls, execErr)
	}
	return result.SavedRels[0], imgBytes, ledger
}

func seedFullCrossDBDataset(t *testing.T, store *storage.SQLStore, imagesDir string, tag string) (imgRel string, imgBytes []byte) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	nowS := now.Unix()
	nowMs := now.UnixMilli()

	imgRel, imgBytes, ledger := submitCrossDBImage(t, store, imagesDir, tag)
	// 第二个大小写不同的幂等键是可回查的在途任务，导入后必须保留待核验事实而不能恢复调度。
	idem := "idem-casesensitive-" + tag
	pending := media.ExecutionRecord{
		TaskID: "task_B_" + tag, CallerKind: media.CallerAPIKey, CallerID: "key_Alpha", IdempotencyKey: idem,
		ScopeKey: media.PublicScopeKey(media.CallerAPIKey, "key_Alpha", idem), Fingerprint: "fp_B",
		Operation: media.OpGenerate, ChannelID: "vivify", LineID: "vivify", Model: "vivify-1", RequestedCount: 1, CreatedAt: nowS, UpdatedAt: nowS,
	}
	if err := ledger.SaveSubmitting(ctx, pending); err != nil {
		t.Fatal(err)
	}
	meta := &media.RecoveryMetadata{
		Version: media.RecoverySchemaVersion, Mode: media.RecoveryModeVivifyTask, Capability: "vivify_poll",
		TaskIDs: []string{"job_" + tag}, ExpectedCount: 1, Complete: true, DeadlineAtS: nowS + 3600,
	}
	if _, ok, err := ledger.TransitionToPendingWithRecovery(ctx, pending.TaskID, "up_"+tag, "pending", 1, 10, nowS, meta, nowS); err != nil || !ok {
		t.Fatalf("seed pending: changed=%v err=%v", ok, err)
	}
	if due, err := ledger.ClaimDueRecoveryTasks(ctx, nowS, 2); err != nil || len(due) != 1 ||
		due[0].TaskID != pending.TaskID || !due[0].Recovery.CanAutoPollUpstream() {
		t.Fatalf("source expected one pollable task: %v", err)
	}

	err := store.WithTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Create(&storage.DomainMetaRow{Domain: storage.DomainAccounts, Generation: 3, UpdatedAtMs: nowMs}).Error; err != nil {
			return err
		}
		if err := tx.Create(&storage.SystemPolicyRow{
			PolicyKey:   "ip_access_global",
			PayloadJSON: storage.JSONText(`{"allow":["203.0.113.0/24"],"deny":["203.0.113.55"]}`),
			Version:     2,
			UpdatedAtMs: nowMs,
		}).Error; err != nil {
			return err
		}
		if err := tx.Create(&storage.SystemPolicyRow{
			PolicyKey:   "trusted_proxies",
			PayloadJSON: storage.JSONText(`["10.0.0.1"]`),
			Version:     1,
			UpdatedAtMs: nowMs,
		}).Error; err != nil {
			return err
		}
		if err := tx.Create(&storage.AccountGroupRow{
			GroupID:     "grp_Alpha_" + tag,
			GroupIDHash: storage.HashKeySHA256("grp_Alpha_" + tag),
			Name:        "Alpha Group",
			Proxy:       "direct",
			Enabled:     true,
			Notes:       "cross-db note",
			Version:     1,
			CreatedAtMs: nowMs,
			UpdatedAtMs: nowMs,
		}).Error; err != nil {
			return err
		}
		// W3 + C1：大小写不同但小写同名的禁用账号组（Enabled=false），检验 MySQL 大小写不敏感排序规则不冲突且布尔 false 不被复活为 true。
		if err := tx.Create(&storage.AccountGroupRow{
			GroupID:     "grp_alpha_" + tag,
			GroupIDHash: storage.HashKeySHA256("grp_alpha_" + tag),
			Name:        "alpha disabled group",
			Proxy:       "direct",
			Enabled:     false,
			Notes:       "disabled case-sensitive group",
			Version:     1,
			CreatedAtMs: nowMs,
			UpdatedAtMs: nowMs,
		}).Error; err != nil {
			return err
		}
		if err := tx.Create(&storage.AccountRow{
			AccountID:         "acc_CaseA_" + tag,
			AccountIDHash:     storage.HashKeySHA256("acc_CaseA_" + tag),
			TokenHash:         storage.HashKeySHA256("tok_alpha_" + tag),
			ChannelID:         "chatgpt",
			SourceType:        "chatgpt",
			Status:            "正常",
			GroupID:           "grp_Alpha_" + tag,
			Quota:             42,
			ImageQuotaUnknown: false,
			PayloadJSON:       storage.JSONText(`{"id":"acc_CaseA_` + tag + `","access_token":"tok_alpha_` + tag + `","source_type":"chatgpt","email":"alpha@example.com","status":"正常","quota":42,"image_quota_unknown":false,"group_id":"grp_Alpha_` + tag + `"}`),
			Version:           1,
			CreatedAtMs:       nowMs,
			UpdatedAtMs:       nowMs,
		}).Error; err != nil {
			return err
		}
		// W3：大小写不同账号共存（验证 MySQL utf8mb4_unicode_ci 仅按 account_id_hash 唯一，不误碰撞）。
		if err := tx.Create(&storage.AccountRow{
			AccountID:         "acc_casea_" + tag,
			AccountIDHash:     storage.HashKeySHA256("acc_casea_" + tag),
			TokenHash:         storage.HashKeySHA256("tok_alpha_lower_" + tag),
			ChannelID:         "chatgpt",
			SourceType:        "chatgpt",
			Status:            "正常",
			GroupID:           "grp_alpha_" + tag,
			Quota:             7,
			ImageQuotaUnknown: true,
			PayloadJSON:       storage.JSONText(`{"id":"acc_casea_` + tag + `","access_token":"tok_alpha_lower_` + tag + `","source_type":"chatgpt","email":"alpha2@example.com","status":"正常","quota":7,"image_quota_unknown":true,"group_id":"grp_alpha_` + tag + `"}`),
			Version:           1,
			CreatedAtMs:       nowMs,
			UpdatedAtMs:       nowMs,
		}).Error; err != nil {
			return err
		}
		if err := tx.Create(&storage.AuthKeyRow{
			KeyID:               "key_Alpha",
			KeyHash:             storage.HashKeySHA256("jm_secret_key_alpha_" + tag),
			KeyPrefix:           "jm_sec",
			Name:                "Alpha Key",
			Enabled:             true,
			AllowedChannelsJSON: storage.JSONText(`["chatgpt","vivify"]`),
			AllowedRoutesJSON:   storage.JSONText(`["web"]`),
			IPAllowJSON:         storage.JSONText(`["203.0.113.10"]`),
			IPDenyJSON:          storage.JSONText(`["203.0.113.99"]`),
			Version:             1,
			CreatedAtMs:         nowMs,
			UpdatedAtMs:         nowMs,
		}).Error; err != nil {
			return err
		}
		// C1：禁用应用密钥（Enabled=false），验证跨三库恢复后绝不因默认布尔值复活为 true。
		if err := tx.Create(&storage.AuthKeyRow{
			KeyID:               "key_Disabled",
			KeyHash:             storage.HashKeySHA256("jm_secret_key_disabled_" + tag),
			KeyPrefix:           "jm_dis",
			Name:                "Disabled Key",
			Enabled:             false,
			AllowedChannelsJSON: storage.JSONText(`["chatgpt"]`),
			AllowedRoutesJSON:   storage.JSONText(`["web"]`),
			IPAllowJSON:         storage.JSONText(`[]`),
			IPDenyJSON:          storage.JSONText(`[]`),
			Version:             1,
			CreatedAtMs:         nowMs,
			UpdatedAtMs:         nowMs,
		}).Error; err != nil {
			return err
		}
		if err := tx.Create(&storage.AuthKeyRow{
			KeyID: "key_Other", KeyHash: storage.HashKeySHA256("jm_other_" + tag), Enabled: true,
			AllowedChannelsJSON: `["chatgpt"]`, AllowedRoutesJSON: `["web"]`, IPAllowJSON: `[]`, IPDenyJSON: `[]`,
		}).Error; err != nil {
			return err
		}
		if err := tx.Model(&storage.GalleryItemRow{}).Where("rel_hash = ?", storage.HashKeySHA256(imgRel)).Updates(map[string]any{
			"storage_mode": "both", "webdav_node_id": "node_crossdb_a", "remote_object_path": imgRel, "first_verified_at_s": nowS - 3600, "replica_status": "pending_sync",
		}).Error; err != nil {
			return err
		}
		if err := tx.Create(&storage.MediaSyncJobRow{
			JobID:            "job_crossdb_" + tag,
			RelHash:          storage.HashKeySHA256(imgRel),
			Rel:              imgRel,
			NodeID:           "node_crossdb_a",
			RemoteObjectPath: imgRel,
			SourceKind:       storage.MediaSyncSourceLocal,
			Status:           storage.MediaSyncStatusPending,
			MaxAttempts:      8,
			NextAttemptAtS:   nowS,
			Version:          1,
			CreatedAtS:       nowS,
			UpdatedAtS:       nowS,
		}).Error; err != nil {
			return err
		}
		if err := tx.Create(&storage.GalleryTagRow{
			RelHash:     storage.HashKeySHA256(imgRel),
			Rel:         imgRel,
			Tag:         "CrossDBTag",
			TagHash:     storage.HashKeySHA256("CrossDBTag"),
			CreatedAtMs: nowMs,
		}).Error; err != nil {
			return err
		}
		if err := tx.Create(&storage.CallLogRow{
			LogID:        "log_" + tag,
			LogIDHash:    storage.HashKeySHA256("log_" + tag),
			DateStr:      now.Format("2006-01-02"),
			TimeStr:      now.Format("2006-01-02 15:04:05"),
			LogType:      "call",
			StatusCode:   200,
			StatusBucket: "success",
			Endpoint:     "/v1/images/generations",
			Model:        "gpt-image-2.6",
			Summary:      "cross-db call log",
			DetailJSON:   storage.JSONText(`{"endpoint":"/v1/images/generations","model":"gpt-image-2.6","status":"success"}`),
			CreatedAtMs:  nowMs,
		}).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seedFullCrossDBDataset(%s): %v", tag, err)
	}
	return imgRel, imgBytes
}

func verifyCrossDBState(t *testing.T, target *crossDBInstance, tag, rel string, png []byte, full bool) {
	t.Helper()
	ctx := context.Background()
	db := target.store.DB()
	dir := filepath.Join(target.dir, "images")
	calls := 0
	svc, ledger, gallery := crossDBImageService(t, target.store, dir, tag, media.ChannelExecutorFunc(func(context.Context, media.ProviderRequest) (media.ProviderOutput, error) {
		calls++
		return media.ProviderOutput{}, fmt.Errorf("unexpected resubmission")
	}))
	req := crossDBRequest(tag)
	taskID := "task_A_" + tag
	var image storage.GalleryItemRow
	if err := db.Where("rel_hash = ?", storage.HashKeySHA256(rel)).Take(&image).Error; err != nil ||
		image.OwnerKeyID != req.CallerID || image.Rel != rel || image.TaskID != taskID || image.ImageIndex != 0 ||
		image.LocalAvailable != full || image.WebDAVAvailable {
		t.Fatalf("restored image ownership or replica mismatch: %v", err)
	}
	if !full {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("data_only should not restore image: %v", err)
		}
	}
	keys := auth.NewSQLKeyRepository(auth.SQLKeyRepositoryOptions{Store: target.store})
	handler := httpapi.NewWithOptions(httpapi.Options{Config: target.cfg, Keys: keys, Media: &gallery, DataDir: target.dir})
	read := func(secret string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/images/"+rel, nil)
		r.Header.Set("Authorization", "Bearer "+secret)
		r.RemoteAddr = "203.0.113.10:43123"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want || (want == http.StatusOK && !bytes.Equal(w.Body.Bytes(), png)) ||
			(want != http.StatusOK && bytes.Contains(w.Body.Bytes(), png)) {
			t.Fatalf("image read: got %d, want %d or unexpected content", w.Code, want)
		}
	}
	ownerStatus := http.StatusOK
	if !full {
		ownerStatus = http.StatusServiceUnavailable
	}
	read("jm_secret_key_alpha_"+tag, ownerStatus)
	read("jm_other_"+tag, http.StatusNotFound)

	// 同一主体下仅大小写不同的幂等键应继续命中待核验任务，而不是成功任务。
	pending, busy, conflict, release, err := ledger.AcquireIdempotencyGate(req.CallerKind, req.CallerID, "idem-casesensitive-"+tag, "fp_B")
	release()
	if err != nil || busy || conflict || pending == nil || pending.TaskID != "task_B_"+tag ||
		pending.Status != media.ExecStatusPendingVerification || pending.UsageRecorded || pending.RecoveryNextAtS != 0 {
		t.Fatalf("imported pending task mismatch: %v", err)
	}
	if m := pending.Recovery; m == nil || !m.ExternalDisabled || m.Mode != "local_only" || m.Capability != "none" ||
		m.ReasonCode != "imported_backup_disabled" || len(m.TaskIDs) != 0 || m.CanAutoPollUpstream() {
		t.Fatal("imported recovery metadata is not disabled")
	}
	if due, err := ledger.ClaimDueRecoveryTasks(ctx, time.Now().Unix()+86400, 2); err != nil || len(due) != 0 {
		t.Fatalf("imported tasks became eligible: count=%d err=%v", len(due), err)
	}

	replay, err := svc.Execute(ctx, req)
	if err != nil || !replay.Replayed || calls != 0 || replay.TaskID != taskID || len(replay.SavedRels) != 1 || replay.SavedRels[0] != rel {
		t.Fatalf("expected replay of restored task, calls=%d err=%v", calls, err)
	}
	var task storage.ImageTaskRow
	if err := db.Where("task_id = ?", taskID).Take(&task).Error; err != nil || task.CallerID != req.CallerID ||
		task.Status != "succeeded" || task.ScopeHash == nil || task.IdempotencyKey != req.IdempotencyKey ||
		!task.UsageRecorded || task.OutboundCount != 1 || task.SucceededCount != 1 {
		t.Fatalf("restored task mismatch: %v", err)
	}
	var fact storage.DedupFactRow
	if err := db.Where("scope_hash = ?", *task.ScopeHash).Take(&fact).Error; err != nil || fact.TaskID != taskID ||
		fact.CallerID != task.CallerID || fact.IdempotencyKey != req.IdempotencyKey || fact.Fingerprint != task.Fingerprint ||
		fact.SettleKey != "img-"+taskID || !fact.UsageSettled || fact.Status != "succeeded" || fact.OutboundCount != 1 ||
		fact.SavedImagesJSON != task.SavedImagesJSON {
		t.Fatalf("restored settlement fact mismatch: %v", err)
	}
	var entries []storage.ChannelUsageRow
	if err := db.Find(&entries).Error; err != nil || len(entries) != 1 {
		t.Fatalf("usage count=%d err=%v", len(entries), err)
	}
	entry := entries[0]
	var payload struct {
		Extra struct {
			TaskID string `json:"task_id"`
		} `json:"extra"`
	}
	if err := json.Unmarshal([]byte(entry.PayloadJSON), &payload); err != nil || payload.Extra.TaskID != taskID ||
		entry.EntryID != fact.SettleKey || entry.EntryIDHash != storage.HashKeySHA256(fact.SettleKey) ||
		entry.APIKeyID != image.OwnerKeyID || entry.AccountID != task.AccountID || entry.Channel != task.ChannelID ||
		entry.QuotaCost != 1 || entry.Action != usage.ActionImage || entry.Result != usage.ResultSuccess {
		t.Fatalf("restored usage association mismatch: %v", err)
	}
}

func verifyRestoredAndPostInsert(t *testing.T, target *storage.SQLStore, targetCfg *config.Store, expectedModel, imgRel string, expectedPNG []byte, expectFull bool, targetImagesDir, tag string) {
	t.Helper()
	ctx := context.Background()
	nowMs := time.Now().UTC().UnixMilli()
	nowS := time.Now().UTC().Unix()

	// 1. 核对业务表行数与大小写敏感唯一记录完整保留。
	for _, item := range []struct {
		model any
		want  int64
	}{
		{&storage.AccountRow{}, 2}, {&storage.AccountGroupRow{}, 2}, {&storage.AuthKeyRow{}, 3},
		{&storage.ImageTaskRow{}, 2}, {&storage.DedupFactRow{}, 2}, {&storage.ChannelUsageRow{}, 1},
		{&storage.GalleryItemRow{}, 1}, {&storage.GalleryTagRow{}, 1}, {&storage.CallLogRow{}, 1}, {&storage.MediaSyncJobRow{}, 1},
	} {
		var got int64
		if err := target.DB().Model(item.model).Count(&got).Error; err != nil ||
			got != item.want {
			t.Fatalf("%s restored %T count=%d want=%d err=%v", tag, item.model, got, item.want, err)
		}
	}

	// MySQL 默认不区分大小写的排序规则下，业务原文等价，但持久化哈希应能精确分离两条记录。
	if target.BackendName() == storage.BackendMySQL {
		for _, q := range []string{
			`SELECT COUNT(DISTINCT account_id COLLATE utf8mb4_unicode_ci), COUNT(DISTINCT account_id_hash) FROM jm_accounts`,
			`SELECT COUNT(DISTINCT group_id COLLATE utf8mb4_unicode_ci), COUNT(DISTINCT group_id_hash) FROM jm_account_groups`,
			`SELECT COUNT(DISTINCT idempotency_key COLLATE utf8mb4_unicode_ci), COUNT(DISTINCT scope_hash) FROM jm_image_tasks`,
		} {
			var folded, distinct int
			if err := target.DB().Raw(q).Row().Scan(&folded, &distinct); err != nil || folded != 1 ||
				distinct != 2 {
				t.Fatalf("MySQL case-sensitive identity: folded=%d distinct=%d err=%v", folded, distinct, err)
			}
		}
	}

	// C1 + W3 专项核验：显式 false 布尔列跨库恢复后必须精确保持 false，且大小写敏感账号/分组共存无碰撞。
	var disKey storage.AuthKeyRow
	if err := target.DB().Where("key_id = ?", "key_Disabled").First(&disKey).Error; err != nil || disKey.Enabled {
		t.Fatalf("C1 check (%s): key_Disabled expected enabled=false, err=%v", tag, err)
	}
	var disGrp storage.AccountGroupRow
	if err := target.DB().Where("group_id_hash = ?", storage.HashKeySHA256("grp_alpha_"+tag)).First(&disGrp).Error; err != nil || disGrp.Enabled {
		t.Fatalf("C1/W3 check (%s): grp_alpha expected enabled=false, err=%v", tag, err)
	}
	var knownAcc storage.AccountRow
	if err := target.DB().Where("account_id_hash = ?", storage.HashKeySHA256("acc_CaseA_"+tag)).First(&knownAcc).Error; err != nil ||
		knownAcc.ImageQuotaUnknown {
		t.Fatalf("C1/W3 check (%s): acc_CaseA expected image_quota_unknown=false, err=%v", tag, err)
	}
	var galRow storage.GalleryItemRow
	if err := target.DB().Where("rel_hash = ?", storage.HashKeySHA256(imgRel)).First(&galRow).Error; err != nil {
		t.Fatalf("gallery row missing (%s): %v", tag, err)
	}
	if galRow.WebDAVNodeID != "node_crossdb_a" || galRow.FirstVerifiedAtS == nil || *galRow.FirstVerifiedAtS <= 0 ||
		galRow.StagingAvailable || galRow.LocalExpired || galRow.RemoteExpired {
		t.Fatalf("P4 gallery columns mismatch (%s): %+v", tag, galRow)
	}
	if expectFull && !galRow.LocalAvailable {
		t.Fatalf("full restore (%s): expected local_available=true, got false", tag)
	}
	if !expectFull && galRow.LocalAvailable {
		t.Fatalf("data_only restore (%s): expected local_available=false (C1), got true", tag)
	}
	// 2. 核对业务设置已迁移，且目标实例标识与数据库类型未被覆盖。
	if got := targetCfg.Raw()["image_model_name"]; got != expectedModel {
		t.Fatalf("expected restored image_model_name=%q, got %#v", expectedModel, got)
	}

	// 3. 核对完整备份的原图字节一致。
	if expectFull {
		gotBytes, err := os.ReadFile(filepath.Join(targetImagesDir, filepath.FromSlash(imgRel)))
		if err != nil || !bytes.Equal(gotBytes, expectedPNG) {
			t.Fatalf("full restore image blob mismatch: err=%v len=%d", err, len(gotBytes))
		}
	}

	// 4. 关键跨库序列验证：恢复后向每张自增表新增记录不得产生主键/序列冲突（验证 PostgreSQL BIGSERIAL / MySQL AUTO_INCREMENT / SQLite）。
	postScope := storage.HashKeySHA256("post-restore-scope-" + tag)
	err := target.WithTx(ctx, func(tx *gorm.DB) error {
		if err := tx.Create(&storage.AccountGroupRow{
			GroupID: "grp_post_" + tag, GroupIDHash: storage.HashKeySHA256("grp_post_" + tag),
			Name: "Post", Enabled: true, Version: 1, CreatedAtMs: nowMs, UpdatedAtMs: nowMs,
		}).Error; err != nil {
			return fmt.Errorf("post insert account_groups: %w", err)
		}
		if err := tx.Create(&storage.AccountRow{
			AccountID: "acc_post_" + tag, AccountIDHash: storage.HashKeySHA256("acc_post_" + tag),
			ChannelID: "chatgpt", SourceType: "chatgpt", Status: "正常", PayloadJSON: "{}", Version: 1, CreatedAtMs: nowMs, UpdatedAtMs: nowMs,
		}).Error; err != nil {
			return fmt.Errorf("post insert accounts: %w", err)
		}
		if err := tx.Create(&storage.AuthKeyRow{
			KeyID: "key_post_" + tag, KeyHash: storage.HashKeySHA256("raw_post_" + tag), KeyPrefix: "jm_p",
			Name: "Post Key", Enabled: true, Version: 1, CreatedAtMs: nowMs, UpdatedAtMs: nowMs,
		}).Error; err != nil {
			return fmt.Errorf("post insert auth_keys: %w", err)
		}
		if err := tx.Create(&storage.ImageTaskRow{
			TaskID: "task_post_" + tag, ScopeHash: &postScope, ScopeKey: "post|" + tag,
			CallerKind: "api_key", CallerID: "key_Alpha", IdempotencyKey: "post-" + tag, Fingerprint: "fp_post",
			Operation: "generate", Model: "gpt-image-2.6", ChannelID: "chatgpt", Status: "succeeded",
			Version: 1, CreatedAtS: nowS, UpdatedAtS: nowS,
		}).Error; err != nil {
			return fmt.Errorf("post insert image_tasks: %w", err)
		}
		if err := tx.Create(&storage.ChannelUsageRow{
			EntryID: "usage_post_" + tag, EntryIDHash: storage.HashKeySHA256("usage_post_" + tag),
			TS: float64(nowS), DayKey: "2026-12-27", Channel: "chatgpt", AccountID: "acc_post_" + tag,
			Action: "image", Result: "success", PayloadJSON: "{}",
		}).Error; err != nil {
			return fmt.Errorf("post insert channel_usage: %w", err)
		}
		if err := tx.Create(&storage.GalleryItemRow{
			RelHash: storage.HashKeySHA256("2026/12/post_" + tag + ".png"), Rel: "2026/12/post_" + tag + ".png",
			Filename: "post.png", MediaType: "image", DateStr: "2026-12-27", OwnerKeyID: "key_Alpha",
			ReplicaStatus: "available", CreatedAtStr: time.Now().UTC().Format(time.RFC3339), MTimeS: nowS, ExtraJSON: "{}",
		}).Error; err != nil {
			return fmt.Errorf("post insert gallery_items: %w", err)
		}
		if err := tx.Create(&storage.GalleryTagRow{
			RelHash: storage.HashKeySHA256("2026/12/post_" + tag + ".png"), Rel: "2026/12/post_" + tag + ".png",
			Tag: "PostTag", TagHash: storage.HashKeySHA256("PostTag"), CreatedAtMs: nowMs,
		}).Error; err != nil {
			return fmt.Errorf("post insert gallery_tags: %w", err)
		}
		if err := tx.Create(&storage.MediaSyncJobRow{
			JobID: "job_post_" + tag, RelHash: storage.HashKeySHA256("2026/12/post_" + tag + ".png"),
			Rel: "2026/12/post_" + tag + ".png", NodeID: "node_crossdb_a", RemoteObjectPath: "2026/12/post_" + tag + ".png",
			SourceKind: storage.MediaSyncSourceLocal, Status: storage.MediaSyncStatusPending,
			MaxAttempts: 8, NextAttemptAtS: nowS, Version: 1, CreatedAtS: nowS, UpdatedAtS: nowS,
		}).Error; err != nil {
			return fmt.Errorf("post insert media_sync_jobs: %w", err)
		}
		if err := tx.Create(&storage.CallLogRow{
			LogID: "log_post_" + tag, LogIDHash: storage.HashKeySHA256("log_post_" + tag),
			DateStr: "2026-12-27", TimeStr: "2026-12-27 12:00:00", LogType: "call", StatusCode: 200, StatusBucket: "success",
			Endpoint: "/v1/images/generations", Model: "gpt-image-2.6", DetailJSON: "{}", CreatedAtMs: nowMs,
		}).Error; err != nil {
			return fmt.Errorf("post insert call_logs: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("post-restore inserts failed (%s): %v", tag, err)
	}
}

// TestP3CrossDBRestoreMatrix3x3Live 在 `-tags dbintegration` + 隔离 MySQL/PostgreSQL 实例下
// 完整逐向实测 SQLite / MySQL / PostgreSQL 全部 9 个方向（3×3）的跨库逻辑备份与恢复：
//   - 覆盖 (data_only, full) × (plain, age-encrypted) 全部 4 种组合；
//   - 校验目标实例标识与数据库类型不变、业务数据与大小写敏感唯一约束完整迁移、恢复后新增无主键/序列冲突；
//   - 在 MySQL 与 PostgreSQL 上额外实测原地覆盖恢复 + Q5 防重保留 + 安全快照回滚。
func TestP3CrossDBRestoreMatrix3x3Live(t *testing.T) {
	// 允许精确选择 SQLite 方向做离线冒烟；完整矩阵仍逐项报告缺失的外库，不允许 CI 把 SKIP 计为成功。
	dsnFor := func(t *testing.T, spec crossDBBackendSpec) string {
		t.Helper()
		if spec.backend == storage.BackendSQLite {
			return ""
		}
		for _, external := range crossDBBackends[1:] {
			if strings.TrimSpace(os.Getenv(external.envKey)) == "" {
				t.Skipf("%s required for full 3x3 cross-DB matrix", external.envKey)
			}
		}
		return p7db.Require(t, spec.backend, false)
	}

	version, err := os.ReadFile(filepath.Join("..", "..", "VERSION"))
	if err != nil || strings.TrimSpace(string(version)) != crossDBAppVersion {
		t.Fatalf("cross-DB fixture version %s differs from VERSION: %v", crossDBAppVersion, err)
	}

	// 1. 全部 9 个方向（3×3）：逐方向使用隔离实例，循环覆盖 4 种 (mode × encryption) 组合。
	dirIdx := 0
	for _, srcSpec := range crossDBBackends {
		for _, dstSpec := range crossDBBackends {
			dirIdx++
			includeImages := dirIdx%2 == 1
			encrypt := (dirIdx/2)%2 == 1
			name := fmt.Sprintf("%s_to_%s_img%v_enc%v", srcSpec.name, dstSpec.name, includeImages, encrypt)

			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				srcDSN, dstDSN := dsnFor(t, srcSpec), dsnFor(t, dstSpec)
				src := openFreshIsolatedSQLStore(t, srcSpec, srcDSN, "src-"+name)
				srcStore, srcDir, srcCfg := src.store, src.dir, src.cfg
				srcImagesDir := filepath.Join(srcDir, "images")
				srcBackupDir := filepath.Join(srcDir, "backups")
				imgRel, imgBytes := seedFullCrossDBDataset(t, srcStore, srcImagesDir, name)

				passphrase := ""
				if encrypt {
					passphrase = "crossdb-pass-" + name
				}
				summary, err := backup.CreateLogicBackup(ctx, backup.LogicCreateOptions{
					Store:         srcStore,
					ConfigStore:   srcCfg,
					BackupDir:     srcBackupDir,
					ImagesDir:     srcImagesDir,
					AppVersion:    crossDBAppVersion,
					IncludeImages: includeImages,
					Passphrase:    passphrase,
				})
				if err != nil {
					t.Fatalf("backup.CreateLogicBackup(%s): %v", name, err)
				}
				archivePath := filepath.Join(srcBackupDir, summary.FileName)

				if summary.AppVersion != crossDBAppVersion || summary.SchemaVersion != storage.CurrentSchemaVersion ||
					summary.IncludeImages != includeImages || summary.Encrypted != encrypt {
					t.Fatal("unexpected backup version or options")
				}
				src.finish(t)
				if t.Failed() {
					return
				}
				dst := openFreshIsolatedSQLStore(t, dstSpec, dstDSN, "dst-"+name)
				dstStore, dstDir, dstCfg := dst.store, dst.dir, dst.cfg
				original := dstCfg.Raw()
				dstImagesDir := filepath.Join(dstDir, "images")
				dstBackupDir := filepath.Join(dstDir, "backups")
				origDstInst := dstStore.InstanceID()

				preview, err := backup.InspectLogicArchive(ctx, backup.LogicInspectOptions{
					ArchivePath:        archivePath,
					Passphrase:         passphrase,
					Store:              dstStore,
					ExpectedAppVersion: crossDBAppVersion,
					StagingBaseDir:     dstDir,
				})
				if err != nil {
					t.Fatalf("backup.InspectLogicArchive(%s): %v", name, err)
				}
				if !preview.TargetIsBlank || preview.TargetInstanceID != origDstInst || preview.Encrypted != encrypt ||
					preview.Manifest.AppVersion != crossDBAppVersion || preview.Manifest.SchemaVersion != storage.CurrentSchemaVersion ||
					preview.Manifest.IncludeImages != includeImages {
					t.Fatalf("unexpected target, manifest version, or archive options for %s", name)
				}

				res, err := backup.RestoreLogicArchive(ctx, backup.LogicRestoreOptions{
					ArchivePath:           archivePath,
					Passphrase:            passphrase,
					Store:                 dstStore,
					ConfigStore:           dstCfg,
					DataDir:               dstDir,
					BackupDir:             dstBackupDir,
					ImagesDir:             dstImagesDir,
					ExpectedAppVersion:    crossDBAppVersion,
					ExpectedArchiveSHA256: preview.ArchiveSHA256,
					ExpectedInstanceID:    origDstInst,
					Hooks: backup.LogicRestoreHooks{
						ApplyBusinessSettings: func(ctx context.Context, settings map[string]any) error {
							return dstCfg.ApplyBusinessSettingsPatch(ctx, settings)
						},
					},
				})
				if err != nil {
					t.Fatalf("backup.RestoreLogicArchive(%s): %v", name, err)
				}
				if res.SourceBackend != srcSpec.backend || res.TargetBackend != dstSpec.backend || res.TargetInstanceID != origDstInst {
					t.Fatalf("unexpected restore backends/instance (%s): %+v", name, res)
				}

				verifyCrossDBState(t, dst, name, imgRel, imgBytes, includeImages)
				dst.reopen(t, original)
				if dst.store.InstanceID() != origDstInst || dst.store.SchemaVersion() != storage.CurrentSchemaVersion || dst.store.BackendName() != dstSpec.backend {
					t.Fatal("reopened target identity mismatch")
				}
				if !dst.cfg.VerifyAdminPassword("crossdb-admin-dst-"+name+"-2026") || dst.cfg.VerifyAdminPassword("crossdb-admin-src-"+name+"-2026") {
					t.Fatal("target administrator password mismatch")
				}
				verifyCrossDBState(t, dst, name, imgRel, imgBytes, includeImages)
				verifyRestoredAndPostInsert(t, dst.store, dst.cfg, "gpt-image-src-"+name, imgRel, imgBytes, includeImages, dstImagesDir, name)
				t.Logf("PASS %s (%s -> %s, encrypted=%v, include_images=%v, server=%q)",
					name, srcSpec.backend, dstSpec.backend, encrypt, includeImages, dst.store.ServerVersion())
			})
		}
	}

	// 2. 在真实 MySQL 与 PostgreSQL 上额外验证原地覆盖恢复 + Q5 防重保留 + 安全快照撤销。
	for _, spec := range []crossDBBackendSpec{crossDBBackends[1], crossDBBackends[2]} {
		t.Run("inplace_overwrite_q5_"+spec.name, func(t *testing.T) {
			ctx := context.Background()
			db := openFreshIsolatedSQLStore(t, spec, dsnFor(t, spec), "ow-"+spec.name)
			store, dir, cfgStore := db.store, db.dir, db.cfg
			imagesDir := filepath.Join(dir, "images")
			backupDir := filepath.Join(dir, "backups")
			_, _ = seedFullCrossDBDataset(t, store, imagesDir, "mon-"+spec.name)

			monSum, err := backup.CreateLogicBackup(ctx, backup.LogicCreateOptions{
				Store:         store,
				ConfigStore:   cfgStore,
				BackupDir:     backupDir,
				ImagesDir:     imagesDir,
				AppVersion:    crossDBAppVersion,
				IncludeImages: true,
			})
			if err != nil {
				t.Fatalf("CreateLogicBackup Monday(%s): %v", spec.name, err)
			}

			// 周二通过真实 SQL 执行账本、图库和计量仓库完成新请求，禁止手写幂等 scope。
			original := cfgStore.Raw()
			tueTag := "tue-" + spec.name
			tueID := "acc_CaseA_" + tueTag
			if err := store.DB().Create(&storage.AccountRow{AccountID: tueID, AccountIDHash: storage.HashKeySHA256(tueID),
				ChannelID: "chatgpt", SourceType: "web", Status: "正常", PayloadJSON: "{}", Version: 1}).Error; err != nil {
				t.Fatal(err)
			}
			tueRel, _, _ := submitCrossDBImage(t, store, imagesDir, tueTag)
			verifyQ5Visibility(t, store, tueTag, tueRel, true)

			monPath := filepath.Join(backupDir, monSum.FileName)
			preview, err := backup.InspectLogicArchive(ctx, backup.LogicInspectOptions{
				ArchivePath:        monPath,
				Store:              store,
				ExpectedAppVersion: crossDBAppVersion,
				StagingBaseDir:     dir,
			})
			if err != nil || preview.TargetIsBlank {
				t.Fatalf("InspectLogicArchive overwrite(%s): preview=%+v err=%v", spec.name, preview, err)
			}

			owRes, err := backup.RestoreLogicArchive(ctx, backup.LogicRestoreOptions{
				ArchivePath:           monPath,
				Store:                 store,
				ConfigStore:           cfgStore,
				DataDir:               dir,
				BackupDir:             backupDir,
				ImagesDir:             imagesDir,
				ExpectedAppVersion:    crossDBAppVersion,
				ConfirmOverwrite:      true,
				ExpectedArchiveSHA256: preview.ArchiveSHA256,
				ExpectedInstanceID:    store.InstanceID(),
			})
			if err != nil {
				t.Fatalf("RestoreLogicArchive overwrite(%s): %v", spec.name, err)
			}
			if owRes.SafetySnapshotFile == "" {
				t.Fatalf("missing safety snapshot on %s", spec.name)
			}

			db.reopen(t, original)
			store, cfgStore = db.store, db.cfg
			verifyQ5Visibility(t, store, tueTag, tueRel, false)
			calls := 0
			svc, _, _ := crossDBImageService(t, store, imagesDir, tueTag, media.ChannelExecutorFunc(func(context.Context, media.ProviderRequest) (media.ProviderOutput, error) {
				calls++
				return media.ProviderOutput{}, fmt.Errorf("unexpected post-restore resubmission")
			}))
			// 可见图库已经回退，只有独立防重事实：URL 重放应返回 410，绝不能重提或恢复可见计量。
			_, replayErr := svc.Execute(ctx, crossDBRequest(tueTag))
			var serviceErr *media.ServiceError
			if calls != 0 || !errors.As(replayErr, &serviceErr) || serviceErr.HTTPStatus != http.StatusGone ||
				serviceErr.Code != media.ErrCodeImageUnavailable {
				t.Fatalf("Q5 replay calls=%d err=%v", calls, replayErr)
			}
			verifyQ5Visibility(t, store, tueTag, tueRel, false)

			// 用安全快照撤销回周二（账号恢复为 3 条）。
			snapPath := filepath.Join(backupDir, owRes.SafetySnapshotFile)
			snapPrev, err := backup.InspectLogicArchive(ctx, backup.LogicInspectOptions{
				ArchivePath:        snapPath,
				Store:              store,
				ExpectedAppVersion: crossDBAppVersion,
				StagingBaseDir:     dir,
			})
			if err != nil {
				t.Fatalf("inspect safety snapshot(%s): %v", spec.name, err)
			}
			if _, err := backup.RestoreLogicArchive(ctx, backup.LogicRestoreOptions{
				ArchivePath:           snapPath,
				Store:                 store,
				ConfigStore:           cfgStore,
				DataDir:               dir,
				BackupDir:             backupDir,
				ImagesDir:             imagesDir,
				ExpectedAppVersion:    crossDBAppVersion,
				ConfirmOverwrite:      true,
				ExpectedArchiveSHA256: snapPrev.ArchiveSHA256,
				ExpectedInstanceID:    store.InstanceID(),
			}); err != nil {
				t.Fatalf("undo via safety snapshot(%s): %v", spec.name, err)
			}
			verifyQ5Visibility(t, store, tueTag, tueRel, true)
		})
	}
}

func verifyQ5Visibility(t *testing.T, store *storage.SQLStore, tag, rel string, visible bool) {
	t.Helper()
	taskID := "task_A_" + tag
	var fact storage.DedupFactRow
	if err := store.DB().Where("task_id = ?", taskID).Take(&fact).Error; err != nil || fact.ScopeHash == nil ||
		!fact.UsageSettled || fact.SettleKey != "img-"+taskID || fact.OutboundCount != 1 {
		t.Fatalf("Q5 settled fact missing or changed: %v", err)
	}
	var n int64
	if visible {
		n = 1
	}
	count := func(model any, column string, value any, want int64) {
		t.Helper()
		q := store.DB().Model(model)
		if column != "" {
			q = q.Where(column+" = ?", value)
		}
		var got int64
		if err := q.Count(&got).Error; err != nil || got != want {
			t.Fatalf("Q5 %T %s count=%d want=%d err=%v", model, column, got, want, err)
		}
	}
	count(&storage.AccountRow{}, "", nil, 2+n)
	count(&storage.ImageTaskRow{}, "task_id", taskID, n)
	count(&storage.GalleryItemRow{}, "rel_hash", storage.HashKeySHA256(rel), n)
	count(&storage.ChannelUsageRow{}, "entry_id_hash", storage.HashKeySHA256(fact.SettleKey), n)
	count(&storage.ChannelUsageRow{}, "", nil, 1+n)
}

package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/config"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
)

type testLogicInstance struct {
	rootDir    string
	dataDir    string
	backupDir  string
	imagesDir  string
	configPath string
	sqlitePath string
	instanceID string
	appVersion string
	adminPass  string
	store      *storage.SQLStore
	cfgStore   *config.Store
}

func useFastTestScrypt(t *testing.T) {
	t.Helper()
	prev := ageScryptWorkFactor
	ageScryptWorkFactor = 10
	t.Cleanup(func() {
		ageScryptWorkFactor = prev
	})
}

func newTestLogicInstance(
	t *testing.T,
	instanceID string,
	adminPass string,
	appVersion string,
	extraSettings map[string]any,
) *testLogicInstance {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backups")
	imagesDir := filepath.Join(dataDir, "images")
	configPath := filepath.Join(root, "config.json")
	sqlitePath := filepath.Join(dataDir, "jovemage.db")

	for _, dir := range []string{dataDir, backupDir, imagesDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	store, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: sqlitePath,
		Mode:       storage.OpenModeInitializeFresh,
		InstanceID: instanceID,
		AppVersion: appVersion,
	})
	if err != nil {
		t.Fatalf("OpenSQL(%s): %v", instanceID, err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})

	passHash, err := config.HashAdminPassword(adminPass)
	if err != nil {
		t.Fatalf("HashAdminPassword: %v", err)
	}

	rawCfg := map[string]any{
		config.InstanceIDKey:        instanceID,
		config.InstallStateKey:      config.InstallStateInstalled,
		config.AdminPasswordHashKey: passHash,
		config.StorageConfigKey: map[string]any{
			"backend":     "sqlite",
			"sqlite_path": sqlitePath,
			"dsn":         "mysql://root:super-secret-db-pass@10.0.0.1:3306/jovemage",
		},
		"listen": "127.0.0.1:8088",
		"host":   "127.0.0.1",
		"port":   8088,
		"account_groups": []map[string]any{
			{"id": "legacy-cfg-grp", "name": "should-not-export-from-config"},
		},
	}
	for k, v := range extraSettings {
		rawCfg[k] = v
	}

	if err := jsonio.WriteJSON(ctx, configPath, rawCfg, jsonio.WithBackup(), jsonio.WithPerm(config.ConfigFilePerm)); err != nil {
		t.Fatalf("WriteJSON config: %v", err)
	}
	cfgStore, err := config.Load(config.LoadOptions{
		Path:    configPath,
		Version: appVersion,
		Env:     func(string) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	return &testLogicInstance{
		rootDir:    root,
		dataDir:    dataDir,
		backupDir:  backupDir,
		imagesDir:  imagesDir,
		configPath: configPath,
		sqlitePath: sqlitePath,
		instanceID: instanceID,
		appVersion: appVersion,
		adminPass:  adminPass,
		store:      store,
		cfgStore:   cfgStore,
	}
}

func writeTestImageFile(t *testing.T, imagesDir, rel string, content []byte) string {
	t.Helper()
	full := filepath.Join(imagesDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir image dir: %v", err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		t.Fatalf("write image %s: %v", rel, err)
	}
	return sha256HexBytes(content)
}

func strPtr(s string) *string   { return &s }
func intPtr(v int) *int         { return &v }
func floatPtr(v float64) *float64 { return &v }

func seedRichSourceData(t *testing.T, inst *testLogicInstance, extraLogRows int) (img1Bytes, img2Bytes []byte) {
	t.Helper()
	db := inst.store.DB()

	img1Bytes = []byte("\x89PNG\r\n\x1a\nFAKE_PNG_IMAGE_ONE_PAYLOAD_1234567890")
	img2Bytes = []byte("\x89PNG\r\n\x1a\nFAKE_PNG_IMAGE_TWO_PAYLOAD_ABCDEFGHIJ")
	sha1 := writeTestImageFile(t, inst.imagesDir, "2026-12-27/img_one.png", img1Bytes)
	sha2 := writeTestImageFile(t, inst.imagesDir, "2026-12-27/img_two.png", img2Bytes)
	// 额外放入未引用的图片与缩略图缓存，确认全量备份绝不夹带它们。
	writeTestImageFile(t, inst.imagesDir, "2026-12-27/unreferenced.png", []byte("unreferenced-bytes"))
	writeTestImageFile(t, inst.imagesDir, "thumbnails/2026-12-27/img_one_thumb.jpg", []byte("thumb-bytes"))
	writeTestImageFile(t, inst.imagesDir, ".thumbs/cache.webp", []byte("dot-thumb-bytes"))

	if err := db.Create(&storage.DomainMetaRow{Domain: "accounts", Generation: 7, UpdatedAtMs: 1700000001000}).Error; err != nil {
		t.Fatalf("seed domain_meta: %v", err)
	}
	if err := db.Create(&storage.SystemPolicyRow{
		PolicyKey:   "global_ip_policy",
		PayloadJSON: `{"allow":["10.0.0.0/8"],"deny":["192.0.2.1"],"trusted_proxies":["127.0.0.1/32"]}`,
		Version:     3,
		UpdatedAtMs: 1700000002000,
	}).Error; err != nil {
		t.Fatalf("seed system_policies: %v", err)
	}
	if err := db.Create(&storage.AccountGroupRow{
		GroupID:      "grp_alpha",
		GroupIDHash:  storage.HashKeySHA256("grp_alpha"),
		Name:         "Alpha Group",
		Proxy:        "http://u:p@127.0.0.1:7890",
		ProxyGroupID: "pg_main",
		Enabled:      true,
		Notes:        "primary pool",
		ExtraJSON:    `{"tier":"pro"}`,
		Version:      2,
		CreatedAtMs:  1700000003000,
		UpdatedAtMs:  1700000004000,
	}).Error; err != nil {
		t.Fatalf("seed account_groups: %v", err)
	}
	if err := db.Create(&storage.AccountRow{
		AccountID:         "acc_001",
		AccountIDHash:     storage.HashKeySHA256("acc_001"),
		TokenHash:         storage.HashKeySHA256("tok_secret_value"),
		ChannelID:         "chatgpt",
		SourceType:        "oauth",
		IsCodex:           true,
		Status:            "active",
		GroupID:           "grp_alpha",
		Quota:             50,
		ImageQuotaUnknown: false,
		RemainingCredits:  floatPtr(123.5),
		PayloadJSON:       `{"id":"acc_001","access_token":"at_secret_123","refresh_token":"rt_secret_456"}`,
		Version:           4,
		CreatedAtMs:       1700000005000,
		UpdatedAtMs:       1700000006000,
	}).Error; err != nil {
		t.Fatalf("seed accounts: %v", err)
	}
	if err := db.Create(&storage.AuthKeyRow{
		KeyID:               "key_app_1",
		KeyHash:             storage.HashKeySHA256("sk-app-key-secret-1"),
		KeyPrefix:           "sk-app-",
		Name:                "App Key One",
		Enabled:             true,
		AllowedChannelsJSON: `["chatgpt","vivify"]`,
		AllowedRoutesJSON:   `["web","codex"]`,
		IPAllowJSON:         `["10.1.0.0/16"]`,
		IPDenyJSON:          `[]`,
		ExtraJSON:           `{}`,
		Version:             2,
		CreatedAtMs:         1700000007000,
		UpdatedAtMs:         1700000008000,
	}).Error; err != nil {
		t.Fatalf("seed auth_keys: %v", err)
	}

	scopeHash := storage.HashKeySHA256("api_key:key_app_1:idem-001")
	if err := db.Create(&storage.ImageTaskRow{
		TaskID:          "task_001",
		ScopeHash:       strPtr(scopeHash),
		ScopeKey:        "api_key:key_app_1:idem-001",
		CallerKind:      "api_key",
		CallerID:        "key_app_1",
		CallerName:      "App Key One",
		IdempotencyKey:  "idem-001",
		Fingerprint:     "fp_001",
		Operation:       "generate",
		ChannelID:       "chatgpt",
		LineID:          "codex",
		Model:           "gpt-image-custom",
		AccountID:       "acc_001",
		RequestedCount:  2,
		OutboundCount:   1,
		SucceededCount:  2,
		Status:          "succeeded",
		SavedImagesJSON: `[{"rel":"2026-12-27/img_one.png"},{"rel":"2026-12-27/img_two.png"}]`,
		UsageRecorded:   true,
		Version:         3,
		CreatedAtS:      1700000100,
		UpdatedAtS:      1700000120,
	}).Error; err != nil {
		t.Fatalf("seed image_tasks: %v", err)
	}
	if err := db.Create(&storage.DedupFactRow{
		TaskID:          "task_001",
		ScopeHash:       strPtr(scopeHash),
		SettleKey:       "img-task_001",
		CallerKind:      "api_key",
		CallerID:        "key_app_1",
		IdempotencyKey:  "idem-001",
		Fingerprint:     "fp_001",
		ChannelID:       "chatgpt",
		Model:           "gpt-image-custom",
		Operation:       "generate",
		Status:          "succeeded",
		OutboundCount:   1,
		UsageSettled:    true,
		SavedImagesJSON: `[{"rel":"2026-12-27/img_one.png"},{"rel":"2026-12-27/img_two.png"}]`,
		CreatedAtS:      1700000100,
		UpdatedAtS:      1700000120,
	}).Error; err != nil {
		t.Fatalf("seed dedup_facts: %v", err)
	}
	if err := db.Create(&storage.ChannelUsageRow{
		EntryID:     "img-task_001",
		EntryIDHash: storage.HashKeySHA256("img-task_001"),
		TS:          1700000120,
		DayKey:      "2026-12-27",
		Channel:     "chatgpt",
		AccountID:   "acc_001",
		APIKeyID:    "key_app_1",
		Action:      "generate",
		Result:      "success",
		TraceID:     "trace_001",
		QuotaCost:   2,
		PayloadJSON: `{"model":"gpt-image-custom"}`,
	}).Error; err != nil {
		t.Fatalf("seed channel_usage: %v", err)
	}
	if err := db.Create(&storage.GalleryItemRow{
		RelHash:        storage.HashKeySHA256("2026-12-27/img_one.png"),
		Rel:            "2026-12-27/img_one.png",
		Filename:       "img_one.png",
		MediaType:      "image",
		DateStr:        "2026-12-27",
		SizeBytes:      int64(len(img1Bytes)),
		Width:          intPtr(1024),
		Height:         intPtr(1024),
		SHA256:         sha1,
		OwnerKeyID:     "key_app_1",
		TaskID:         "task_001",
		ImageIndex:     0,
		ChannelID:      "chatgpt",
		Model:          "gpt-image-custom",
		Operation:      "generate",
		LocalAvailable: true,
		ReplicaStatus:  "available",
		MTimeS:         1700000110,
		ExtraJSON:      `{"api_key_id":"key_app_1"}`,
	}).Error; err != nil {
		t.Fatalf("seed gallery_items 1: %v", err)
	}
	if err := db.Create(&storage.GalleryItemRow{
		RelHash:        storage.HashKeySHA256("2026-12-27/img_two.png"),
		Rel:            "2026-12-27/img_two.png",
		Filename:       "img_two.png",
		MediaType:      "image",
		DateStr:        "2026-12-27",
		SizeBytes:      int64(len(img2Bytes)),
		Width:          intPtr(512),
		Height:         intPtr(768),
		SHA256:         sha2,
		OwnerKeyID:     "key_app_1",
		TaskID:         "task_001",
		ImageIndex:     1,
		ChannelID:      "chatgpt",
		Model:          "gpt-image-custom",
		Operation:      "generate",
		LocalAvailable: true,
		ReplicaStatus:  "available",
		MTimeS:         1700000115,
		ExtraJSON:      `{"api_key_id":"key_app_1"}`,
	}).Error; err != nil {
		t.Fatalf("seed gallery_items 2: %v", err)
	}
	if err := db.Create(&storage.GalleryTagRow{
		RelHash:     storage.HashKeySHA256("2026-12-27/img_one.png"),
		Rel:         "2026-12-27/img_one.png",
		TagHash:     storage.HashKeySHA256("portrait"),
		Tag:         "portrait",
		CreatedAtMs: 1700000125000,
	}).Error; err != nil {
		t.Fatalf("seed gallery_tags: %v", err)
	}

	logCount := 1 + extraLogRows
	logBatch := make([]storage.CallLogRow, 0, logCount)
	for i := 0; i < logCount; i++ {
		lid := fmt.Sprintf("log_%04d", i+1)
		logBatch = append(logBatch, storage.CallLogRow{
			LogID:        lid,
			LogIDHash:    storage.HashKeySHA256(lid),
			LogType:      "call",
			TimeStr:      "2026-12-27T08:00:00Z",
			DateStr:      "2026-12-27",
			CreatedAtMs:  1700000200000 + int64(i),
			StatusCode:   200,
			StatusBucket: "2xx",
			Endpoint:     "/v1/images/generations",
			Model:        "gpt-image-custom",
			ChannelID:    "chatgpt",
			AccountID:    "acc_001",
			TraceID:      "trace_001",
			Summary:      "ok",
			DetailJSON:   `{"ok":true}`,
		})
	}
	if err := db.CreateInBatches(&logBatch, 200).Error; err != nil {
		t.Fatalf("seed call_logs: %v", err)
	}
	return img1Bytes, img2Bytes
}

// TestLogicBackupFourCombinationsAndBlankImport 验证 (data_only, full) × (plain, age-encrypted)
// 全部四种组合的导出、列表、下载解析、上传暂存、预检与空白目标跨实例导入（含 >500 行分块流式导出/导入）。
func TestLogicBackupFourCombinationsAndBlankImport(t *testing.T) {
	useFastTestScrypt(t)
	ctx := context.Background()
	const appVer = "2.3.0"
	const passphrase = "Correct-Horse-Battery-Staple!2026"

	srcSettings := map[string]any{
		"base_url":         "https://src.jovemage.local",
		"image_model_name": "gpt-image-custom",
		"channels": map[string]any{
			"chatgpt": map[string]any{
				"enabled":          true,
				"image_model_name": "gpt-image-custom",
			},
			"vivify": map[string]any{"enabled": true},
		},
		"proxy_profiles": []map[string]any{
			{"id": "p_us", "name": "US Proxy", "url": "http://proxyuser:proxypass@10.2.3.4:8080"},
		},
		"proxy_groups": []map[string]any{
			{"id": "pg_main", "name": "Main Group", "profile_ids": []string{"p_us"}},
		},
		"image_storage": map[string]any{
			"enabled":         true,
			"mode":            "both",
			"webdav_url":      "https://dav.example/remote",
			"webdav_password": "dav-secret-value",
		},
	}

	src := newTestLogicInstance(t, "jm_src_instance_001", "source-admin-pass-123", appVer, srcSettings)
	// 写入 520 条日志以覆盖 500 行 keyset 分块导出与 200 行分批导入路径。
	img1Bytes, img2Bytes := seedRichSourceData(t, src, 519)

	// 在源备份目录额外放一个旧版 jovemage-v2 归档，验证 ListLogicBackups 自动忽略旧格式。
	if _, err := Create(ctx, CreateOptions{
		BackupDir:  src.backupDir,
		ConfigPath: src.configPath,
		AppVersion: appVer,
		Now:        time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("legacy Create: %v", err)
	}

	cases := []struct {
		name          string
		includeImages bool
		passphrase    string
		wantMode      string
		wantExt       string
	}{
		{"data_only_plain", false, "", LogicModeDataOnly, ".zip"},
		{"data_only_encrypted", false, passphrase, LogicModeDataOnly, ".zip.age"},
		{"full_plain", true, "", LogicModeFull, ".zip"},
		{"full_encrypted", true, passphrase, LogicModeFull, ".zip.age"},
	}

	for idx, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
				Store:         src.store,
				ConfigStore:   src.cfgStore,
				BackupDir:     src.backupDir,
				ImagesDir:     src.imagesDir,
				AppVersion:    appVer,
				IncludeImages: tc.includeImages,
				Passphrase:    tc.passphrase,
				Now:           time.Date(2026, 12, 27, 9, idx, 0, 0, time.UTC),
			})
			if err != nil {
				t.Fatalf("CreateLogicBackup(%s): %v", tc.name, err)
			}
			if sum.FormatVersion != LogicFormatVersion || sum.Mode != tc.wantMode || sum.Encrypted != (tc.passphrase != "") {
				t.Fatalf("unexpected summary: %+v", sum)
			}
			if !strings.HasSuffix(sum.FileName, tc.wantExt) {
				t.Fatalf("file name %q does not end with %q", sum.FileName, tc.wantExt)
			}
			if sum.DomainCounts["call_logs"] != 520 {
				t.Fatalf("call_logs count = %d, want 520", sum.DomainCounts["call_logs"])
			}

			// 校验 ResolveLogicArchivePath 安全定位与路径穿越拒绝。
			resolvedPath, resolvedName, err := ResolveLogicArchivePath(src.backupDir, sum.ID)
			if err != nil || resolvedName != sum.FileName {
				t.Fatalf("ResolveLogicArchivePath(%s) = %q, %q, %v", sum.ID, resolvedPath, resolvedName, err)
			}
			if _, _, err := ResolveLogicArchivePath(src.backupDir, "../evil.zip"); !errors.Is(err, ErrArchiveSecurity) {
				t.Fatalf("expected ErrArchiveSecurity for traversal, got %v", err)
			}

			// 加密文件必须带有标准 age 文件头；未加密 full 包绝不含缩略图或未引用图片。
			if tc.passphrase != "" {
				enc, err := isAgeEncryptedFile(resolvedPath)
				if err != nil || !enc {
					t.Fatalf("expected valid age header for %s: enc=%v err=%v", resolvedPath, enc, err)
				}
			} else if tc.includeImages {
				zr, err := zip.OpenReader(resolvedPath)
				if err != nil {
					t.Fatalf("zip.OpenReader: %v", err)
				}
				foundImg := 0
				for _, zf := range zr.File {
					if strings.Contains(zf.Name, "unreferenced") || strings.Contains(zf.Name, "thumb") {
						t.Fatalf("archive must exclude unreferenced/thumbnail file %q", zf.Name)
					}
					if strings.HasPrefix(zf.Name, "images/") {
						foundImg++
					}
				}
				_ = zr.Close()
				if foundImg != 2 {
					t.Fatalf("full archive image entries = %d, want 2", foundImg)
				}
			}

			// 准备全新空白目标实例（不同管理员密码、不同 instance_id、不同 SQLite 路径）。
			dst := newTestLogicInstance(t, "jm_dst_instance_"+tc.name, "target-admin-pass-999", appVer, map[string]any{
				"image_model_name": "gpt-image-2.6",
				"base_url":         "https://dst.old.local",
			})

			// 通过 SaveUploadedLogicArchive 模拟流式上传再预检。
			rawFile, err := os.Open(resolvedPath)
			if err != nil {
				t.Fatalf("open archive: %v", err)
			}
			upPath, upSHA, upSize, cleanupUp, err := SaveUploadedLogicArchive(ctx, dst.backupDir, rawFile, 0)
			_ = rawFile.Close()
			if err != nil {
				t.Fatalf("SaveUploadedLogicArchive: %v", err)
			}
			defer cleanupUp()
			if upSHA != sum.SHA256 || upSize != sum.SizeBytes {
				t.Fatalf("upload hash/size mismatch: got (%s,%d) want (%s,%d)", upSHA, upSize, sum.SHA256, sum.SizeBytes)
			}

			preview, err := InspectLogicArchive(ctx, LogicInspectOptions{
				ArchivePath:        upPath,
				Passphrase:         tc.passphrase,
				Store:              dst.store,
				ExpectedAppVersion: appVer,
			})
			if err != nil {
				t.Fatalf("InspectLogicArchive: %v", err)
			}
			if !preview.TargetIsBlank || preview.TargetInstanceID != dst.instanceID || preview.ArchiveSHA256 != sum.SHA256 {
				t.Fatalf("unexpected preview: %+v", preview)
			}
			if tc.includeImages && preview.Manifest.ImageCount != 2 {
				t.Fatalf("full preview image_count = %d, want 2", preview.Manifest.ImageCount)
			}
			if !tc.includeImages && preview.Manifest.ImageCount != 0 {
				t.Fatalf("data_only preview image_count = %d, want 0", preview.Manifest.ImageCount)
			}

			// 空白目标导入无需 ConfirmOverwrite=true。
			reloaded := false
			res, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
				ArchivePath:        upPath,
				Passphrase:         tc.passphrase,
				Store:              dst.store,
				ConfigStore:        dst.cfgStore,
				DataDir:            dst.dataDir,
				BackupDir:          dst.backupDir,
				ImagesDir:          dst.imagesDir,
				ExpectedAppVersion: appVer,
				Hooks: LogicRestoreHooks{
					ReloadAndVerify: func(context.Context) error {
						reloaded = true
						return nil
					},
				},
			})
			if err != nil {
				t.Fatalf("RestoreLogicArchive(%s): %v", tc.name, err)
			}
			if !reloaded || !res.WasBlankTarget || res.RestoredCounts["call_logs"] != 520 || dst.store.IsMaintenance() {
				t.Fatalf("unexpected restore result: %+v reloaded=%v maint=%v", res, reloaded, dst.store.IsMaintenance())
			}

			// 校验目标管理员密码、instance_id、storage 配置与监听地址未被源实例覆盖。
			if !dst.cfgStore.VerifyAdminPassword("target-admin-pass-999") {
				t.Fatalf("target admin password must remain unchanged")
			}
			if dst.cfgStore.VerifyAdminPassword("source-admin-pass-123") {
				t.Fatalf("source admin password must not replace target admin password")
			}
			dstRaw := dst.cfgStore.Raw()
			if dstRaw[config.InstanceIDKey] != dst.instanceID || dstRaw["listen"] != "127.0.0.1:8088" {
				t.Fatalf("target instance identity or listen changed: %v", dstRaw)
			}
			if stMap, ok := dstRaw[config.StorageConfigKey].(map[string]any); !ok || stMap["sqlite_path"] != dst.sqlitePath {
				t.Fatalf("target storage config changed: %v", dstRaw[config.StorageConfigKey])
			}

			// 校验白名单业务设置（渠道模型名、代理配置、WebDAV 凭据等）已恢复。
			if dst.cfgStore.ChatGPTImageModelName() != "gpt-image-custom" || dst.cfgStore.BaseURL() != "https://src.jovemage.local" {
				t.Fatalf("business settings not restored: model=%q base_url=%q", dst.cfgStore.ChatGPTImageModelName(), dst.cfgStore.BaseURL())
			}
			if len(dst.cfgStore.ProxyProfiles()) != 1 || len(dst.cfgStore.ProxyGroups()) != 1 {
				t.Fatalf("proxy profiles/groups not restored: profiles=%v groups=%v", dst.cfgStore.ProxyProfiles(), dst.cfgStore.ProxyGroups())
			}

			// 校验核心业务表行数据与归属，以及恢复后新增记录无 SeqID 冲突。
			var acc storage.AccountRow
			if err := dst.store.DB().Where("account_id = ?", "acc_001").First(&acc).Error; err != nil {
				t.Fatalf("restored account missing: %v", err)
			}
			if acc.RemainingCredits == nil || *acc.RemainingCredits != 123.5 || !strings.Contains(string(acc.PayloadJSON), "at_secret_123") {
				t.Fatalf("restored account fields mismatch: %+v", acc)
			}
			var tagCnt int64
			dst.store.DB().Model(&storage.GalleryTagRow{}).Count(&tagCnt)
			if tagCnt != 1 {
				t.Fatalf("restored gallery_tags = %d, want 1", tagCnt)
			}
			// 恢复后插入新记录，验证自增主键无冲突。
			if err := dst.store.DB().Create(&storage.AccountRow{
				AccountID:     "acc_post_restore",
				AccountIDHash: storage.HashKeySHA256("acc_post_restore"),
				ChannelID:     "chatgpt",
				PayloadJSON:   `{}`,
			}).Error; err != nil {
				t.Fatalf("post-restore insert failed (sequence conflict?): %v", err)
			}

			// 校验 full 与 data_only 模式下的图库原图语义（Q2）。
			if tc.includeImages {
				if res.LocalImagesAvailable != 2 || res.LocalImagesMissing != 0 {
					t.Fatalf("full restore image availability = (%d, %d), want (2, 0)", res.LocalImagesAvailable, res.LocalImagesMissing)
				}
				got1, err := os.ReadFile(filepath.Join(dst.imagesDir, "2026-12-27", "img_one.png"))
				if err != nil || !bytes.Equal(got1, img1Bytes) {
					t.Fatalf("restored img_one.png mismatch: err=%v", err)
				}
				got2, err := os.ReadFile(filepath.Join(dst.imagesDir, "2026-12-27", "img_two.png"))
				if err != nil || !bytes.Equal(got2, img2Bytes) {
					t.Fatalf("restored img_two.png mismatch: err=%v", err)
				}
			} else {
				if res.LocalImagesAvailable != 0 || res.LocalImagesMissing != 2 {
					t.Fatalf("data_only restore image availability = (%d, %d), want (0, 2)", res.LocalImagesAvailable, res.LocalImagesMissing)
				}
				var gi storage.GalleryItemRow
				if err := dst.store.DB().Where("rel = ?", "2026-12-27/img_one.png").First(&gi).Error; err != nil {
					t.Fatalf("gallery_items index missing in data_only restore: %v", err)
				}
				if gi.LocalAvailable || gi.ReplicaStatus != "missing_local" || gi.OwnerKeyID != "key_app_1" {
					t.Fatalf("unexpected data_only gallery item state: %+v", gi)
				}
				// 手动补齐本地原图并重新对账，验证无重生不计费即可恢复可用。
				writeTestImageFile(t, dst.imagesDir, "2026-12-27/img_one.png", img1Bytes)
				writeTestImageFile(t, dst.imagesDir, "2026-12-27/img_two.png", img2Bytes)
				avail, miss, err := reconcileLocalBlobsFallback(ctx, dst.store, dst.imagesDir)
				if err != nil || avail != 2 || miss != 0 {
					t.Fatalf("reconcile after placing images = (%d, %d, %v), want (2, 0, nil)", avail, miss, err)
				}
				if err := dst.store.DB().Where("rel = ?", "2026-12-27/img_one.png").First(&gi).Error; err != nil {
					t.Fatalf("reload gallery item: %v", err)
				}
				if !gi.LocalAvailable || gi.ReplicaStatus != "available" {
					t.Fatalf("expected gallery item available after placing blobs, got %+v", gi)
				}
			}
		})
	}

	// 验证 ListLogicBackups 列出全部 4 份 v3 备份并忽略旧版 v2 备份。
	list, err := ListLogicBackups(src.backupDir)
	if err != nil {
		t.Fatalf("ListLogicBackups: %v", err)
	}
	if len(list) != 4 {
		t.Fatalf("ListLogicBackups len = %d, want 4 (legacy v2 must be skipped): %+v", len(list), list)
	}
	encCount := 0
	for _, item := range list {
		if item.FormatVersion != LogicFormatVersion || item.SHA256 == "" {
			t.Fatalf("unexpected listed summary: %+v", item)
		}
		if item.Encrypted {
			encCount++
		}
	}
	if encCount != 2 {
		t.Fatalf("encrypted backup count in list = %d, want 2", encCount)
	}
}

// TestLogicBackupSettingsWhitelistExclusion 验证导出的 business_settings.json 严格遵守白名单，
// 绝不包含 storage/dsn/admin_password_hash/instance_id/install_state/listen/account_groups，
// 且导入端亦拒绝任何夹带禁止键的篡改归档。
func TestLogicBackupSettingsWhitelistExclusion(t *testing.T) {
	ctx := context.Background()
	const appVer = "2.3.0"

	src := newTestLogicInstance(t, "jm_whitelist_src", "secret-admin-pass-777", appVer, map[string]any{
		"image_model_name": "gpt-image-wl",
		"proxy_profiles": []map[string]any{
			{"id": "p1", "name": "P1", "url": "http://127.0.0.1:8888"},
		},
		"proxy_groups": []map[string]any{
			{"id": "g1", "name": "G1", "profile_ids": []string{"p1"}},
		},
	})
	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:       src.store,
		ConfigStore: src.cfgStore,
		BackupDir:   src.backupDir,
		AppVersion:  appVer,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup: %v", err)
	}

	archivePath := filepath.Join(src.backupDir, sum.FileName)
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	var settingsRaw []byte
	for _, zf := range zr.File {
		if zf.Name == logicBusinessSettingsEntry {
			settingsRaw, err = readBoundedZIPEntry(zf, DefaultMaxEntryBytes)
			if err != nil {
				t.Fatalf("read business_settings: %v", err)
			}
		}
	}
	_ = zr.Close()
	if len(settingsRaw) == 0 {
		t.Fatalf("missing %s in archive", logicBusinessSettingsEntry)
	}
	var parsed map[string]any
	if err := json.Unmarshal(settingsRaw, &parsed); err != nil {
		t.Fatalf("unmarshal business_settings: %v", err)
	}

	forbidden := []string{"storage", "dsn", "sqlite_path", "instance_id", "install_state", "admin_password_hash", "auth-key", "listen", "host", "port", "account_groups", "basic"}
	for _, k := range forbidden {
		if _, exists := parsed[k]; exists {
			t.Fatalf("forbidden key %q leaked into business_settings.json", k)
		}
	}
	if strings.Contains(string(settingsRaw), "super-secret-db-pass") || strings.Contains(string(settingsRaw), "jm_whitelist_src") {
		t.Fatalf("source db secret or instance_id leaked into business_settings.json: %s", string(settingsRaw))
	}
	if parsed["image_model_name"] != "gpt-image-wl" {
		t.Fatalf("expected whitelisted image_model_name in business_settings.json, got %v", parsed["image_model_name"])
	}
	if _, ok := parsed["proxy_profiles"]; !ok {
		t.Fatalf("expected proxy_profiles in business_settings.json")
	}
	if _, ok := parsed["proxy_groups"]; !ok {
		t.Fatalf("expected proxy_groups in business_settings.json")
	}

	// 构造夹带 admin_password_hash 的恶意归档，验证预检直接以 ErrIntegrityCheck 拒绝。
	tamperedPath := rewriteArchiveEntry(t, archivePath, logicBusinessSettingsEntry, []byte(`{"image_model_name":"x","admin_password_hash":"pbkdf2_sha256$fake"}`))
	if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        tamperedPath,
		Store:              src.store,
		ExpectedAppVersion: appVer,
	}); !errors.Is(err, ErrIntegrityCheck) {
		t.Fatalf("expected ErrIntegrityCheck for forbidden setting key, got %v", err)
	}
}

// TestLogicArchiveRejectionAndEncryptionSecurity 验证旧版 v2、跨应用版本、缺密码、错密码、
// 密文篡改、full 模式缺图等异常场景全部被严格拒绝，绝不改写目标且绝不泄露密码。
func TestLogicArchiveRejectionAndEncryptionSecurity(t *testing.T) {
	useFastTestScrypt(t)
	ctx := context.Background()
	const appVer = "2.3.0"
	const secretPass = "Ultra-Secret-Backup-Passphrase#99"
	const wrongPass = "Wrong-Candidate-Passphrase#00"

	src := newTestLogicInstance(t, "jm_sec_src", "src-pass-123", appVer, map[string]any{"image_model_name": "gpt-image-sec"})
	seedRichSourceData(t, src, 0)

	// 1. 旧版 jovemage-v2 归档必须以 ErrIncompatibleFormat 拒绝。
	legacySum, err := Create(ctx, CreateOptions{
		BackupDir:  src.backupDir,
		ConfigPath: src.configPath,
		AppVersion: appVer,
	})
	if err != nil {
		t.Fatalf("legacy Create: %v", err)
	}
	legacyPath := filepath.Join(src.backupDir, legacySum.FileName)
	dst := newTestLogicInstance(t, "jm_sec_dst", "dst-pass-456", appVer, map[string]any{"image_model_name": "gpt-image-orig"})

	if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        legacyPath,
		Store:              dst.store,
		ExpectedAppVersion: appVer,
	}); !errors.Is(err, ErrIncompatibleFormat) {
		t.Fatalf("legacy v2 archive expected ErrIncompatibleFormat, got %v", err)
	}

	// 2. 跨应用版本归档必须以 ErrIncompatibleFormat 拒绝。
	encSum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		AppVersion:    appVer,
		IncludeImages: true,
		Passphrase:    secretPass,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup encrypted: %v", err)
	}
	encPath := filepath.Join(src.backupDir, encSum.FileName)

	if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        encPath,
		Passphrase:         secretPass,
		Store:              dst.store,
		ExpectedAppVersion: "9.9.9",
	}); !errors.Is(err, ErrIncompatibleFormat) {
		t.Fatalf("cross app_version expected ErrIncompatibleFormat, got %v", err)
	}

	// 3. 加密归档：缺密码 -> ErrPasswordRequired。
	if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        encPath,
		Passphrase:         "",
		Store:              dst.store,
		ExpectedAppVersion: appVer,
	}); !errors.Is(err, ErrPasswordRequired) {
		t.Fatalf("missing password expected ErrPasswordRequired, got %v", err)
	}

	// 4. 加密归档：错密码 -> ErrInvalidPassword，且错误信息绝不包含任何密码原文。
	_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:        encPath,
		Passphrase:         wrongPass,
		Store:              dst.store,
		ConfigStore:        dst.cfgStore,
		DataDir:            dst.dataDir,
		BackupDir:          dst.backupDir,
		ImagesDir:          dst.imagesDir,
		ExpectedAppVersion: appVer,
	})
	if !errors.Is(err, ErrInvalidPassword) {
		t.Fatalf("wrong password expected ErrInvalidPassword, got %v", err)
	}
	if strings.Contains(err.Error(), wrongPass) || strings.Contains(err.Error(), secretPass) {
		t.Fatalf("passphrase leaked in error message: %q", err.Error())
	}

	// 5. 加密归档密文负载翻转单字节 -> ErrIntegrityCheck（验证整包 STREAM 认证至 EOF）。
	encBytes, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatalf("read encrypted file: %v", err)
	}
	flipped := append([]byte(nil), encBytes...)
	flipped[len(flipped)-8] ^= 0xFF
	flippedPath := filepath.Join(t.TempDir(), "flipped.zip.age")
	if err := os.WriteFile(flippedPath, flipped, 0o600); err != nil {
		t.Fatalf("write flipped: %v", err)
	}
	_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:        flippedPath,
		Passphrase:         secretPass,
		Store:              dst.store,
		ConfigStore:        dst.cfgStore,
		DataDir:            dst.dataDir,
		BackupDir:          dst.backupDir,
		ImagesDir:          dst.imagesDir,
		ExpectedAppVersion: appVer,
	})
	if !errors.Is(err, ErrIntegrityCheck) {
		t.Fatalf("flipped ciphertext expected ErrIntegrityCheck, got %v", err)
	}
	if strings.Contains(err.Error(), secretPass) {
		t.Fatalf("passphrase leaked in integrity error: %q", err.Error())
	}

	// 6. full 模式归档缺少清单声明的原图 -> ErrIntegrityCheck。
	plainFullSum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		ImagesDir:     src.imagesDir,
		AppVersion:    appVer,
		IncludeImages: true,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup plain full: %v", err)
	}
	missingImgZip := dropArchiveEntryKeepingManifest(t, filepath.Join(src.backupDir, plainFullSum.FileName), "images/2026-12-27/img_two.png")
	if _, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        missingImgZip,
		Store:              dst.store,
		ExpectedAppVersion: appVer,
	}); !errors.Is(err, ErrIntegrityCheck) {
		t.Fatalf("missing image in full archive expected ErrIntegrityCheck, got %v", err)
	}

	// 确认目标实例经上述全部拒绝后零变更、未进入维护态。
	var accCnt int64
	dst.store.DB().Model(&storage.AccountRow{}).Count(&accCnt)
	if accCnt != 0 || dst.store.IsMaintenance() || dst.cfgStore.ChatGPTImageModelName() != "gpt-image-orig" {
		t.Fatalf("target mutated after rejected restores: accCnt=%d maint=%v model=%q", accCnt, dst.store.IsMaintenance(), dst.cfgStore.ChatGPTImageModelName())
	}
}

// TestLogicOverwriteRestoreQ4GuardsAndConcurrency 验证非空目标覆盖的二次确认绑定、
// 在途排空超时中止、安全快照失败中止以及进程内单飞互斥（ErrRestoreInProgress）。
func TestLogicOverwriteRestoreQ4GuardsAndConcurrency(t *testing.T) {
	ctx := context.Background()
	const appVer = "2.3.0"

	src := newTestLogicInstance(t, "jm_q4_src", "pass-src-123", appVer, map[string]any{"image_model_name": "gpt-image-src"})
	seedRichSourceData(t, src, 0)
	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:       src.store,
		ConfigStore: src.cfgStore,
		BackupDir:   src.backupDir,
		AppVersion:  appVer,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup: %v", err)
	}
	archivePath := filepath.Join(src.backupDir, sum.FileName)

	// 目标非空实例。
	dst := newTestLogicInstance(t, "jm_q4_dst", "pass-dst-123", appVer, map[string]any{"image_model_name": "gpt-image-dst"})
	if err := dst.store.DB().Create(&storage.AccountRow{
		AccountID:     "acc_existing_dst",
		AccountIDHash: storage.HashKeySHA256("acc_existing_dst"),
		ChannelID:     "chatgpt",
		PayloadJSON:   `{}`,
	}).Error; err != nil {
		t.Fatalf("seed dst account: %v", err)
	}

	preview, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        archivePath,
		Store:              dst.store,
		ExpectedAppVersion: appVer,
	})
	if err != nil {
		t.Fatalf("InspectLogicArchive: %v", err)
	}
	if preview.TargetIsBlank {
		t.Fatalf("expected non-blank target")
	}

	// 1. 缺少 ConfirmOverwrite / 错 SHA / 错 InstanceID -> ErrConfirmationMismatch。
	badConfirmCases := []struct {
		name string
		opts LogicRestoreOptions
	}{
		{
			name: "missing_confirm_flag",
			opts: LogicRestoreOptions{
				ConfirmOverwrite:      false,
				ExpectedArchiveSHA256: preview.ArchiveSHA256,
				ExpectedInstanceID:    preview.TargetInstanceID,
			},
		},
		{
			name: "wrong_archive_sha",
			opts: LogicRestoreOptions{
				ConfirmOverwrite:      true,
				ExpectedArchiveSHA256: strings.Repeat("0", 64),
				ExpectedInstanceID:    preview.TargetInstanceID,
			},
		},
		{
			name: "wrong_instance_id",
			opts: LogicRestoreOptions{
				ConfirmOverwrite:      true,
				ExpectedArchiveSHA256: preview.ArchiveSHA256,
				ExpectedInstanceID:    "jm_wrong_instance",
			},
		},
	}
	for _, bc := range badConfirmCases {
		opts := bc.opts
		opts.ArchivePath = archivePath
		opts.Store = dst.store
		opts.ConfigStore = dst.cfgStore
		opts.DataDir = dst.dataDir
		opts.BackupDir = dst.backupDir
		opts.ExpectedAppVersion = appVer
		if _, err := RestoreLogicArchive(ctx, opts); !errors.Is(err, ErrConfirmationMismatch) {
			t.Fatalf("%s: expected ErrConfirmationMismatch, got %v", bc.name, err)
		}
	}

	// 2. 在途任务排空超时 -> ErrDrainTimeout，自动退出维护态且目标数据零修改。
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           archivePath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ExpectedAppVersion:    appVer,
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: preview.ArchiveSHA256,
		ExpectedInstanceID:    preview.TargetInstanceID,
		Hooks: LogicRestoreHooks{
			DrainInFlight: func(context.Context) error {
				return context.DeadlineExceeded
			},
		},
	}); !errors.Is(err, ErrDrainTimeout) {
		t.Fatalf("expected ErrDrainTimeout, got %v", err)
	}
	if dst.store.IsMaintenance() {
		t.Fatalf("maintenance mode must be cleared after drain timeout abort")
	}

	// 3. 安全快照创建失败（BackupDir 指向普通文件）-> ErrSafetySnapshotFailed，恢复日志、退出维护、目标原封不动。
	badBackupPath := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(badBackupPath, []byte("file"), 0o600); err != nil {
		t.Fatalf("write bad backup file: %v", err)
	}
	logsResumed := false
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           archivePath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             badBackupPath,
		ExpectedAppVersion:    appVer,
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: preview.ArchiveSHA256,
		ExpectedInstanceID:    preview.TargetInstanceID,
		Hooks: LogicRestoreHooks{
			PauseAndDrainLogs: func(context.Context) error { return nil },
			ResumeLogs:        func(context.Context) error { logsResumed = true; return nil },
		},
	}); !errors.Is(err, ErrSafetySnapshotFailed) {
		t.Fatalf("expected ErrSafetySnapshotFailed, got %v", err)
	}
	if !logsResumed || dst.store.IsMaintenance() {
		t.Fatalf("after safety snapshot failure: logsResumed=%v maint=%v", logsResumed, dst.store.IsMaintenance())
	}
	var existingAcc storage.AccountRow
	if err := dst.store.DB().Where("account_id = ?", "acc_existing_dst").First(&existingAcc).Error; err != nil {
		t.Fatalf("target data must remain untouched after safety snapshot abort: %v", err)
	}

	// 4. 并发恢复单飞互斥：第二个并发恢复立即返回 ErrRestoreInProgress。
	enteredDrain := make(chan struct{})
	releaseDrain := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	var firstErr error
	go func() {
		defer wg.Done()
		_, firstErr = RestoreLogicArchive(ctx, LogicRestoreOptions{
			ArchivePath:           archivePath,
			Store:                 dst.store,
			ConfigStore:           dst.cfgStore,
			DataDir:               dst.dataDir,
			BackupDir:             dst.backupDir,
			ExpectedAppVersion:    appVer,
			ConfirmOverwrite:      true,
			ExpectedArchiveSHA256: preview.ArchiveSHA256,
			ExpectedInstanceID:    preview.TargetInstanceID,
			Hooks: LogicRestoreHooks{
				DrainInFlight: func(context.Context) error {
					close(enteredDrain)
					<-releaseDrain
					return nil
				},
			},
		})
	}()

	<-enteredDrain
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           archivePath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ExpectedAppVersion:    appVer,
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: preview.ArchiveSHA256,
		ExpectedInstanceID:    preview.TargetInstanceID,
	}); !errors.Is(err, ErrRestoreInProgress) {
		close(releaseDrain)
		wg.Wait()
		t.Fatalf("concurrent restore expected ErrRestoreInProgress, got %v", err)
	}
	close(releaseDrain)
	wg.Wait()
	if firstErr != nil {
		t.Fatalf("first restore failed: %v", firstErr)
	}
}

// TestLogicOverwriteRestoreQ5DedupFactsAndSafetySnapshotUndo 完整演练 Q5 核心不变量：
//   - T1 备份（含在途 submitting 任务 A + 已结算任务 B）；
//   - T2 演进（任务 A 结算成功 + 新增成功任务 C 及其磁盘原图 + 新增待核验任务 D）；
//   - 覆盖恢复 T1 -> 可见用量与任务历史完整回退至 T1，任务 A 依据 jm_dedup_facts 立即对账为 succeeded（不重发不双计费），
//     任务 C 与 D 保留在 jm_dedup_facts（不进入可见 jm_channel_usage），T2 额外原图绝不删除；
//   - 再用自动生成的恢复前安全快照恢复 -> 干净回到 T2！
func TestLogicOverwriteRestoreQ5DedupFactsAndSafetySnapshotUndo(t *testing.T) {
	useFastTestScrypt(t)
	ctx := context.Background()
	const appVer = "2.3.0"
	const passphrase = "Q5-Encryption-Passphrase!2026"

	inst := newTestLogicInstance(t, "jm_q5_inst", "admin-q5-pass", appVer, map[string]any{
		"image_model_name": "gpt-image-t1",
	})
	db := inst.store.DB()

	// ---- T1 状态 ----
	imgBBytes := []byte("\x89PNG\r\n\x1a\nIMAGE_B_T1")
	imgBSHA := writeTestImageFile(t, inst.imagesDir, "2026-12-27/img_b.png", imgBBytes)

	scopeA := storage.HashKeySHA256("api_key:k1:idem-a")
	scopeB := storage.HashKeySHA256("api_key:k1:idem-b")
	scopeC := storage.HashKeySHA256("api_key:k1:idem-c")
	scopeD := storage.HashKeySHA256("api_key:k1:idem-d")

	// 任务 A：T1 时刻正处于 submitting（尚未结算）。
	if err := db.Create(&storage.ImageTaskRow{
		TaskID: "task_a", ScopeHash: strPtr(scopeA), ScopeKey: "api_key:k1:idem-a",
		CallerKind: "api_key", CallerID: "k1", IdempotencyKey: "idem-a", Fingerprint: "fp_a",
		Operation: "generate", ChannelID: "chatgpt", Model: "gpt-image-t1",
		RequestedCount: 1, OutboundCount: 1, Status: "submitting",
		SavedImagesJSON: "[]", UsageRecorded: false, Version: 1, CreatedAtS: 1000, UpdatedAtS: 1000,
	}).Error; err != nil {
		t.Fatalf("seed task_a T1: %v", err)
	}
	if err := db.Create(&storage.DedupFactRow{
		TaskID: "task_a", ScopeHash: strPtr(scopeA), SettleKey: "img-task_a",
		CallerKind: "api_key", CallerID: "k1", IdempotencyKey: "idem-a", Fingerprint: "fp_a",
		ChannelID: "chatgpt", Model: "gpt-image-t1", Operation: "generate",
		Status: "submitting", OutboundCount: 1, UsageSettled: false, SavedImagesJSON: "[]",
		CreatedAtS: 1000, UpdatedAtS: 1000,
	}).Error; err != nil {
		t.Fatalf("seed dedup_a T1: %v", err)
	}

	// 任务 B：T1 时刻已结算成功。
	if err := db.Create(&storage.ImageTaskRow{
		TaskID: "task_b", ScopeHash: strPtr(scopeB), ScopeKey: "api_key:k1:idem-b",
		CallerKind: "api_key", CallerID: "k1", IdempotencyKey: "idem-b", Fingerprint: "fp_b",
		Operation: "generate", ChannelID: "chatgpt", Model: "gpt-image-t1",
		RequestedCount: 1, OutboundCount: 1, SucceededCount: 1, Status: "succeeded",
		SavedImagesJSON: `[{"rel":"2026-12-27/img_b.png"}]`, UsageRecorded: true, Version: 2, CreatedAtS: 900, UpdatedAtS: 950,
	}).Error; err != nil {
		t.Fatalf("seed task_b T1: %v", err)
	}
	if err := db.Create(&storage.DedupFactRow{
		TaskID: "task_b", ScopeHash: strPtr(scopeB), SettleKey: "img-task_b",
		CallerKind: "api_key", CallerID: "k1", IdempotencyKey: "idem-b", Fingerprint: "fp_b",
		ChannelID: "chatgpt", Model: "gpt-image-t1", Operation: "generate",
		Status: "succeeded", OutboundCount: 1, UsageSettled: true,
		SavedImagesJSON: `[{"rel":"2026-12-27/img_b.png"}]`, CreatedAtS: 900, UpdatedAtS: 950,
	}).Error; err != nil {
		t.Fatalf("seed dedup_b T1: %v", err)
	}
	if err := db.Create(&storage.ChannelUsageRow{
		EntryID: "img-task_b", EntryIDHash: storage.HashKeySHA256("img-task_b"),
		TS: 950, DayKey: "2026-12-27", Channel: "chatgpt", APIKeyID: "k1",
		Action: "generate", Result: "success", QuotaCost: 1, PayloadJSON: `{}`,
	}).Error; err != nil {
		t.Fatalf("seed usage_b T1: %v", err)
	}
	if err := db.Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256("2026-12-27/img_b.png"), Rel: "2026-12-27/img_b.png",
		Filename: "img_b.png", SizeBytes: int64(len(imgBBytes)), SHA256: imgBSHA,
		OwnerKeyID: "k1", TaskID: "task_b", LocalAvailable: true, ReplicaStatus: "available", ExtraJSON: `{}`,
	}).Error; err != nil {
		t.Fatalf("seed gallery_b T1: %v", err)
	}

	// 在 T1 时刻创建加密全量备份。
	t1Sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         inst.store,
		ConfigStore:   inst.cfgStore,
		BackupDir:     inst.backupDir,
		ImagesDir:     inst.imagesDir,
		AppVersion:    appVer,
		IncludeImages: true,
		Passphrase:    passphrase,
		Now:           time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup T1: %v", err)
	}
	t1Path := filepath.Join(inst.backupDir, t1Sum.FileName)

	// ---- T2 状态演进（T1 备份之后） ----
	// 1. 跨快照任务 A 结算成功。
	if err := db.Model(&storage.ImageTaskRow{}).Where("task_id = ?", "task_a").Updates(map[string]any{
		"status":            "succeeded",
		"usage_recorded":    true,
		"succeeded_count":   1,
		"upstream_id":       "up_a_settled",
		"saved_images_json": storage.JSONText(`[{"rel":"2026-12-27/img_a.png"}]`),
		"updated_at_s":      1100,
		"version":           2,
	}).Error; err != nil {
		t.Fatalf("settle task_a T2: %v", err)
	}
	if err := db.Model(&storage.DedupFactRow{}).Where("task_id = ?", "task_a").Updates(map[string]any{
		"status":            "succeeded",
		"usage_settled":     true,
		"upstream_id":       "up_a_settled",
		"saved_images_json": storage.JSONText(`[{"rel":"2026-12-27/img_a.png"}]`),
		"updated_at_s":      1100,
	}).Error; err != nil {
		t.Fatalf("settle dedup_a T2: %v", err)
	}
	if err := db.Create(&storage.ChannelUsageRow{
		EntryID: "img-task_a", EntryIDHash: storage.HashKeySHA256("img-task_a"),
		TS: 1100, DayKey: "2026-12-27", Channel: "chatgpt", APIKeyID: "k1",
		Action: "generate", Result: "success", QuotaCost: 1, PayloadJSON: `{}`,
	}).Error; err != nil {
		t.Fatalf("seed usage_a T2: %v", err)
	}

	// 2. 新增任务 C 成功并写入磁盘原图 img_c.png。
	imgCBytes := []byte("\x89PNG\r\n\x1a\nIMAGE_C_T2_EXTRA")
	imgCSHA := writeTestImageFile(t, inst.imagesDir, "2026-12-27/img_c.png", imgCBytes)
	if err := db.Create(&storage.ImageTaskRow{
		TaskID: "task_c", ScopeHash: strPtr(scopeC), ScopeKey: "api_key:k1:idem-c",
		CallerKind: "api_key", CallerID: "k1", IdempotencyKey: "idem-c", Fingerprint: "fp_c",
		Operation: "generate", ChannelID: "chatgpt", Model: "gpt-image-t2",
		RequestedCount: 1, OutboundCount: 1, SucceededCount: 1, Status: "succeeded",
		UpstreamID: "up_c", SavedImagesJSON: `[{"rel":"2026-12-27/img_c.png"}]`,
		UsageRecorded: true, Version: 2, CreatedAtS: 1200, UpdatedAtS: 1210,
	}).Error; err != nil {
		t.Fatalf("seed task_c T2: %v", err)
	}
	if err := db.Create(&storage.DedupFactRow{
		TaskID: "task_c", ScopeHash: strPtr(scopeC), SettleKey: "img-task_c",
		CallerKind: "api_key", CallerID: "k1", IdempotencyKey: "idem-c", Fingerprint: "fp_c",
		ChannelID: "chatgpt", Model: "gpt-image-t2", Operation: "generate",
		Status: "succeeded", UpstreamID: "up_c", OutboundCount: 1, UsageSettled: true,
		SavedImagesJSON: `[{"rel":"2026-12-27/img_c.png"}]`, CreatedAtS: 1200, UpdatedAtS: 1210,
	}).Error; err != nil {
		t.Fatalf("seed dedup_c T2: %v", err)
	}
	if err := db.Create(&storage.ChannelUsageRow{
		EntryID: "img-task_c", EntryIDHash: storage.HashKeySHA256("img-task_c"),
		TS: 1210, DayKey: "2026-12-27", Channel: "chatgpt", APIKeyID: "k1",
		Action: "generate", Result: "success", QuotaCost: 1, PayloadJSON: `{}`,
	}).Error; err != nil {
		t.Fatalf("seed usage_c T2: %v", err)
	}
	if err := db.Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256("2026-12-27/img_c.png"), Rel: "2026-12-27/img_c.png",
		Filename: "img_c.png", SizeBytes: int64(len(imgCBytes)), SHA256: imgCSHA,
		OwnerKeyID: "k1", TaskID: "task_c", LocalAvailable: true, ReplicaStatus: "available", ExtraJSON: `{}`,
	}).Error; err != nil {
		t.Fatalf("seed gallery_c T2: %v", err)
	}

	// 3. 新增任务 D 进入 pending_verification（故意仅写入 jm_image_tasks，以验证收割逻辑亦能将其收割进 jm_dedup_facts）。
	if err := db.Create(&storage.ImageTaskRow{
		TaskID: "task_d", ScopeHash: strPtr(scopeD), ScopeKey: "api_key:k1:idem-d",
		CallerKind: "api_key", CallerID: "k1", IdempotencyKey: "idem-d", Fingerprint: "fp_d",
		Operation: "generate", ChannelID: "chatgpt", Model: "gpt-image-t2",
		RequestedCount: 1, OutboundCount: 1, Status: "pending_verification",
		UpstreamID: "up_d_uncertain", SavedImagesJSON: "[]", UsageRecorded: false,
		ErrorHTTPStatus: 502, ErrorCode: "verification_pending", ErrorMessage: "upstream disconnect after submit",
		Version: 2, CreatedAtS: 1300, UpdatedAtS: 1310,
	}).Error; err != nil {
		t.Fatalf("seed task_d T2: %v", err)
	}

	// 更新 T2 业务配置。
	if err := ApplyBusinessSettingsToConfigFile(ctx, inst.cfgStore, map[string]any{
		"image_model_name": "gpt-image-t2",
	}); err != nil {
		t.Fatalf("update T2 settings: %v", err)
	}

	// ---- 执行原地覆盖恢复 T1 ----
	t1Preview, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        t1Path,
		Passphrase:         passphrase,
		Store:              inst.store,
		ExpectedAppVersion: appVer,
	})
	if err != nil {
		t.Fatalf("InspectLogicArchive T1: %v", err)
	}
	if t1Preview.TargetIsBlank || len(t1Preview.Warnings) == 0 {
		t.Fatalf("expected non-blank preview with warnings: %+v", t1Preview)
	}

	var hookOrder []string
	restoreRes, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           t1Path,
		Passphrase:            passphrase,
		Store:                 inst.store,
		ConfigStore:           inst.cfgStore,
		DataDir:               inst.dataDir,
		BackupDir:             inst.backupDir,
		ImagesDir:             inst.imagesDir,
		ExpectedAppVersion:    appVer,
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: t1Preview.ArchiveSHA256,
		ExpectedInstanceID:    t1Preview.TargetInstanceID,
		Now:                   time.Date(2026, 12, 27, 11, 0, 0, 0, time.UTC),
		Hooks: LogicRestoreHooks{
			DrainInFlight: func(context.Context) error {
				hookOrder = append(hookOrder, "drain")
				return nil
			},
			PauseAndDrainLogs: func(context.Context) error {
				hookOrder = append(hookOrder, "pause_logs")
				return nil
			},
			ResumeLogs: func(context.Context) error {
				hookOrder = append(hookOrder, "resume_logs")
				return nil
			},
			ReloadAndVerify: func(context.Context) error {
				hookOrder = append(hookOrder, "reload_verify")
				return nil
			},
		},
	})
	if err != nil {
		t.Fatalf("RestoreLogicArchive T1 overwrite: %v", err)
	}
	if restoreRes.SafetySnapshotFile == "" || restoreRes.WasBlankTarget {
		t.Fatalf("expected verified safety snapshot on overwrite restore: %+v", restoreRes)
	}
	if strings.Join(hookOrder, ",") != "drain,pause_logs,resume_logs,reload_verify" {
		t.Fatalf("unexpected hook order: %v", hookOrder)
	}

	// 验证可见用量严格回退到 T1（仅 img-task_b，绝不把 task_a/task_c 加回可见统计）。
	var usages []storage.ChannelUsageRow
	db.Order("entry_id ASC").Find(&usages)
	if len(usages) != 1 || usages[0].EntryID != "img-task_b" {
		t.Fatalf("visible channel_usage after T1 restore = %+v, want only [img-task_b]", usages)
	}

	// 验证可见任务仅含 task_a 与 task_b，且跨快照任务 A 已被对账为 succeeded + usage_recorded=true。
	var tasks []storage.ImageTaskRow
	db.Order("task_id ASC").Find(&tasks)
	if len(tasks) != 2 || tasks[0].TaskID != "task_a" || tasks[1].TaskID != "task_b" {
		t.Fatalf("visible image_tasks after T1 restore = %+v, want [task_a, task_b]", tasks)
	}
	if tasks[0].Status != "succeeded" || !tasks[0].UsageRecorded || tasks[0].UpstreamID != "up_a_settled" {
		t.Fatalf("task_a must be reconciled to succeeded+usage_recorded via dedup_facts, got %+v", tasks[0])
	}

	// 验证独立防重账本 jm_dedup_facts 完整保留 A/B/C(settled) 与 D(pending_verification)。
	var facts []storage.DedupFactRow
	db.Order("task_id ASC").Find(&facts)
	factByID := map[string]storage.DedupFactRow{}
	for _, f := range facts {
		factByID[f.TaskID] = f
	}
	if len(factByID) != 4 {
		t.Fatalf("jm_dedup_facts count = %d, want 4 (A,B,C,D): %+v", len(factByID), facts)
	}
	if !factByID["task_a"].UsageSettled || factByID["task_a"].Status != "succeeded" {
		t.Fatalf("dedup fact A downgraded: %+v", factByID["task_a"])
	}
	if !factByID["task_c"].UsageSettled || factByID["task_c"].Status != "succeeded" {
		t.Fatalf("dedup fact C lost: %+v", factByID["task_c"])
	}
	if factByID["task_d"].Status != "pending_verification" || factByID["task_d"].UpstreamID != "up_d_uncertain" {
		t.Fatalf("dedup fact D not harvested/preserved: %+v", factByID["task_d"])
	}

	// 验证备份外的 T2 原图 img_c.png 绝未被删除。
	gotC, err := os.ReadFile(filepath.Join(inst.imagesDir, "2026-12-27", "img_c.png"))
	if err != nil || !bytes.Equal(gotC, imgCBytes) {
		t.Fatalf("extra T2 image img_c.png must NOT be deleted on history rollback: err=%v", err)
	}
	if inst.cfgStore.ChatGPTImageModelName() != "gpt-image-t1" {
		t.Fatalf("business setting should revert to T1, got %q", inst.cfgStore.ChatGPTImageModelName())
	}

	// ---- 用自动生成的安全快照撤销误恢复，完整回到 T2 ----
	safetyPath := filepath.Join(inst.backupDir, restoreRes.SafetySnapshotFile)
	safetyPreview, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath:        safetyPath,
		Store:              inst.store,
		ExpectedAppVersion: appVer,
	})
	if err != nil {
		t.Fatalf("InspectLogicArchive safety snapshot: %v", err)
	}
	if !safetyPreview.Manifest.IsSafetySnapshot {
		t.Fatalf("expected IsSafetySnapshot=true in safety manifest")
	}

	undoRes, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           safetyPath,
		Store:                 inst.store,
		ConfigStore:           inst.cfgStore,
		DataDir:               inst.dataDir,
		BackupDir:             inst.backupDir,
		ImagesDir:             inst.imagesDir,
		ExpectedAppVersion:    appVer,
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: safetyPreview.ArchiveSHA256,
		ExpectedInstanceID:    safetyPreview.TargetInstanceID,
		Now:                   time.Date(2026, 12, 27, 11, 5, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("RestoreLogicArchive safety snapshot undo: %v", err)
	}
	if undoRes.LocalImagesAvailable != 2 || undoRes.LocalImagesMissing != 0 {
		t.Fatalf("after safety undo, both T1 img_b and T2 img_c must be available on disk: (%d,%d)", undoRes.LocalImagesAvailable, undoRes.LocalImagesMissing)
	}
	db.Order("entry_id ASC").Find(&usages)
	if len(usages) != 3 {
		t.Fatalf("after safety undo, expected 3 usage entries (A,B,C), got %d", len(usages))
	}
	db.Order("task_id ASC").Find(&tasks)
	if len(tasks) != 4 {
		t.Fatalf("after safety undo, expected 4 tasks (A,B,C,D), got %d", len(tasks))
	}
	if inst.cfgStore.ChatGPTImageModelName() != "gpt-image-t2" {
		t.Fatalf("after safety undo, business setting should return to T2, got %q", inst.cfgStore.ChatGPTImageModelName())
	}
	if !inst.cfgStore.VerifyAdminPassword("admin-q5-pass") {
		t.Fatalf("admin password must remain unchanged across overwrite & safety undo")
	}
}

// TestLogicOverwriteFaultInjectionAndStartupBlocking 验证故障注入下的自动回滚与失败锁定：
//  1. TestFailAfterFilesSwitch -> 自动回滚至 T2、还原被覆写同名图片、清除状态标记并退出维护态；
//  2. TestFailDuringRollback -> 返回 ErrRollbackFailed，保持维护锁定并双侧落盘 rollback_failed，
//     重开库后 CheckPendingRestoreOnStartup 阻断对外服务；
//  3. 任一单侧（仅本地标记文件或仅 DB 状态）非 idle 均触发启动阻断。
func TestLogicOverwriteFaultInjectionAndStartupBlocking(t *testing.T) {
	ctx := context.Background()
	const appVer = "2.3.0"

	// 准备 T1 备份（含同名图片 img_same.png 的 T1 版本）。
	srcT1 := newTestLogicInstance(t, "jm_fault_t1", "p1", appVer, map[string]any{"image_model_name": "gpt-image-t1"})
	t1ImgBytes := []byte("T1_IMAGE_VERSION")
	t1ImgSHA := writeTestImageFile(t, srcT1.imagesDir, "2026-12-27/img_same.png", t1ImgBytes)
	if err := srcT1.store.DB().Create(&storage.AccountRow{
		AccountID: "acc_t1", AccountIDHash: storage.HashKeySHA256("acc_t1"), ChannelID: "chatgpt", PayloadJSON: `{}`,
	}).Error; err != nil {
		t.Fatalf("seed acc_t1: %v", err)
	}
	if err := srcT1.store.DB().Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256("2026-12-27/img_same.png"), Rel: "2026-12-27/img_same.png",
		Filename: "img_same.png", SizeBytes: int64(len(t1ImgBytes)), SHA256: t1ImgSHA,
		LocalAvailable: true, ReplicaStatus: "available", ExtraJSON: `{}`,
	}).Error; err != nil {
		t.Fatalf("seed gallery_t1: %v", err)
	}
	t1Sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store: srcT1.store, ConfigStore: srcT1.cfgStore, BackupDir: srcT1.backupDir,
		ImagesDir: srcT1.imagesDir, AppVersion: appVer, IncludeImages: true,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup T1: %v", err)
	}
	t1Path := filepath.Join(srcT1.backupDir, t1Sum.FileName)

	// 准备目标 T2 实例。
	dst := newTestLogicInstance(t, "jm_fault_dst", "p2", appVer, map[string]any{"image_model_name": "gpt-image-t2"})
	t2ImgBytes := []byte("T2_IMAGE_VERSION_NEWER")
	t2ImgSHA := writeTestImageFile(t, dst.imagesDir, "2026-12-27/img_same.png", t2ImgBytes)
	if err := dst.store.DB().Create(&storage.AccountRow{
		AccountID: "acc_t2", AccountIDHash: storage.HashKeySHA256("acc_t2"), ChannelID: "chatgpt", PayloadJSON: `{}`,
	}).Error; err != nil {
		t.Fatalf("seed acc_t2: %v", err)
	}
	if err := dst.store.DB().Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256("2026-12-27/img_same.png"), Rel: "2026-12-27/img_same.png",
		Filename: "img_same.png", SizeBytes: int64(len(t2ImgBytes)), SHA256: t2ImgSHA,
		LocalAvailable: true, ReplicaStatus: "available", ExtraJSON: `{}`,
	}).Error; err != nil {
		t.Fatalf("seed gallery_t2: %v", err)
	}

	preview, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath: t1Path, Store: dst.store, ExpectedAppVersion: appVer,
	})
	if err != nil {
		t.Fatalf("InspectLogicArchive: %v", err)
	}

	// ---- 子场景 1：TestFailAfterFilesSwitch -> 自动回滚成功并退出维护态 ----
	injectedErr := errors.New("injected failure after files switch")
	_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:              t1Path,
		Store:                    dst.store,
		ConfigStore:              dst.cfgStore,
		DataDir:                  dst.dataDir,
		BackupDir:                dst.backupDir,
		ImagesDir:                dst.imagesDir,
		ExpectedAppVersion:       appVer,
		ConfirmOverwrite:         true,
		ExpectedArchiveSHA256:    preview.ArchiveSHA256,
		ExpectedInstanceID:       preview.TargetInstanceID,
		TestFailAfterFilesSwitch: func() error { return injectedErr },
	})
	if !errors.Is(err, injectedErr) || errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("expected original injectedErr after successful rollback, got %v", err)
	}
	if dst.store.IsMaintenance() {
		t.Fatalf("maintenance mode must be cleared after successful rollback")
	}
	var acc storage.AccountRow
	if err := dst.store.DB().Where("account_id = ?", "acc_t2").First(&acc).Error; err != nil {
		t.Fatalf("acc_t2 must be restored by rollback: %v", err)
	}
	if dst.cfgStore.ChatGPTImageModelName() != "gpt-image-t2" {
		t.Fatalf("settings must be rolled back to T2, got %q", dst.cfgStore.ChatGPTImageModelName())
	}
	gotImg, err := os.ReadFile(filepath.Join(dst.imagesDir, "2026-12-27", "img_same.png"))
	if err != nil || !bytes.Equal(gotImg, t2ImgBytes) {
		t.Fatalf("overwritten same-path image must be restored to T2 bytes on rollback: got=%q err=%v", string(gotImg), err)
	}
	blocked, st, _, err := CheckPendingRestoreOnStartup(ctx, dst.dataDir, dst.store)
	if err != nil || blocked || st != storage.RestoreStateIdle {
		t.Fatalf("expected idle startup state after clean rollback: blocked=%v state=%q err=%v", blocked, st, err)
	}

	// ---- 子场景 2：TestFailDuringRollback -> 锁定 rollback_failed 并在重启后持续阻断 ----
	_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:              t1Path,
		Store:                    dst.store,
		ConfigStore:              dst.cfgStore,
		DataDir:                  dst.dataDir,
		BackupDir:                dst.backupDir,
		ImagesDir:                dst.imagesDir,
		ExpectedAppVersion:       appVer,
		ConfirmOverwrite:         true,
		ExpectedArchiveSHA256:    preview.ArchiveSHA256,
		ExpectedInstanceID:       preview.TargetInstanceID,
		TestFailAfterFilesSwitch: func() error { return injectedErr },
		TestFailDuringRollback:   func() error { return errors.New("injected rollback failure") },
	})
	if !errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("expected ErrRollbackFailed, got %v", err)
	}
	if !dst.store.IsMaintenance() || dst.store.MaintenanceReason() != "restore_rollback_failed" {
		t.Fatalf("store must stay locked in maintenance after rollback failure: maint=%v reason=%q", dst.store.IsMaintenance(), dst.store.MaintenanceReason())
	}
	if _, statErr := os.Stat(filepath.Join(dst.dataDir, RestoreStateFileName)); statErr != nil {
		t.Fatalf("local restore state marker missing after rollback failure: %v", statErr)
	}

	// 模拟进程重启：重新打开同一 SQLite 实例并执行 CheckPendingRestoreOnStartup。
	_ = dst.store.Close()
	reopened, err := storage.OpenSQL(ctx, storage.SQLOpenOptions{
		Backend:    storage.BackendSQLite,
		SQLitePath: dst.sqlitePath,
		Mode:       storage.OpenModeOpenExisting,
		InstanceID: dst.instanceID,
		AppVersion: appVer,
	})
	if err != nil {
		t.Fatalf("reopen SQLite after rollback failure: %v", err)
	}
	defer reopened.Close()

	blocked, st, reason, err := CheckPendingRestoreOnStartup(ctx, dst.dataDir, reopened)
	if err != nil || !blocked || st != storage.RestoreStateRollbackFailed || !reopened.IsMaintenance() {
		t.Fatalf("startup check must block after rollback_failed: blocked=%v state=%q reason=%q maint=%v err=%v", blocked, st, reason, reopened.IsMaintenance(), err)
	}

	// ---- 子场景 3：验证仅单侧（仅本地标记或仅 DB 状态）非 idle 亦会阻断启动 ----
	// 3a. 清除 DB 为 idle 但保留本地标记 -> 仍阻断。
	if err := reopened.SaveRestoreState(ctx, storage.RestoreStateRow{State: storage.RestoreStateIdle}); err != nil {
		t.Fatalf("reset db state: %v", err)
	}
	reopened.SetMaintenance(false, "")
	blocked, st, _, err = CheckPendingRestoreOnStartup(ctx, dst.dataDir, reopened)
	if err != nil || !blocked || st != storage.RestoreStateRollbackFailed || !reopened.IsMaintenance() {
		t.Fatalf("local marker alone must block startup: blocked=%v state=%q maint=%v err=%v", blocked, st, reopened.IsMaintenance(), err)
	}

	// 3b. 删除本地标记但 DB 仍为 verifying -> 仍阻断。
	_ = os.Remove(filepath.Join(dst.dataDir, RestoreStateFileName))
	if err := reopened.SaveRestoreState(ctx, storage.RestoreStateRow{State: storage.RestoreStateVerifying}); err != nil {
		t.Fatalf("set db verifying: %v", err)
	}
	reopened.SetMaintenance(false, "")
	blocked, st, _, err = CheckPendingRestoreOnStartup(ctx, dst.dataDir, reopened)
	if err != nil || !blocked || st != storage.RestoreStateVerifying || !reopened.IsMaintenance() {
		t.Fatalf("db state alone must block startup: blocked=%v state=%q maint=%v err=%v", blocked, st, reopened.IsMaintenance(), err)
	}

	// 3c. DB 为 idle 但本地标记文件损坏 -> fail-closed 阻断。
	if err := reopened.SaveRestoreState(ctx, storage.RestoreStateRow{State: storage.RestoreStateIdle}); err != nil {
		t.Fatalf("reset db idle: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dst.dataDir, RestoreStateFileName), []byte("{corrupt json"), 0o600); err != nil {
		t.Fatalf("write corrupt marker: %v", err)
	}
	reopened.SetMaintenance(false, "")
	blocked, st, _, err = CheckPendingRestoreOnStartup(ctx, dst.dataDir, reopened)
	if err != nil || !blocked || st != storage.RestoreStateRollbackFailed || !reopened.IsMaintenance() {
		t.Fatalf("corrupt marker must fail-closed block startup: blocked=%v state=%q maint=%v err=%v", blocked, st, reopened.IsMaintenance(), err)
	}
	_ = os.Remove(filepath.Join(dst.dataDir, RestoreStateFileName))
	reopened.SetMaintenance(false, "")

	// ---- 子场景 4：TestFailAfterSQLSwitch 与空白目标 TestFailAfterFilesSwitch 自动回滚 ----
	previewReopened, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath: t1Path, Store: reopened, ExpectedAppVersion: appVer,
	})
	if err != nil {
		t.Fatalf("InspectLogicArchive reopened: %v", err)
	}
	sqlErrInjected := errors.New("injected failure right after sql switch")
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:            t1Path,
		Store:                  reopened,
		ConfigStore:            dst.cfgStore,
		DataDir:                dst.dataDir,
		BackupDir:              dst.backupDir,
		ImagesDir:              dst.imagesDir,
		ExpectedAppVersion:     appVer,
		ConfirmOverwrite:       true,
		ExpectedArchiveSHA256:  previewReopened.ArchiveSHA256,
		ExpectedInstanceID:     previewReopened.TargetInstanceID,
		TestFailAfterSQLSwitch: func() error { return sqlErrInjected },
	}); !errors.Is(err, sqlErrInjected) || errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("expected clean rollback on TestFailAfterSQLSwitch, got %v", err)
	}
	if reopened.IsMaintenance() {
		t.Fatalf("maintenance should be cleared after TestFailAfterSQLSwitch rollback")
	}

	blank := newTestLogicInstance(t, "jm_fault_blank", "p3", appVer, map[string]any{"image_model_name": "gpt-image-blank"})
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:              t1Path,
		Store:                    blank.store,
		ConfigStore:              blank.cfgStore,
		DataDir:                  blank.dataDir,
		BackupDir:                blank.backupDir,
		ImagesDir:                blank.imagesDir,
		ExpectedAppVersion:       appVer,
		TestFailAfterFilesSwitch: func() error { return injectedErr },
	}); !errors.Is(err, injectedErr) || errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("blank target rollback expected injectedErr, got %v", err)
	}
	var blankAccCnt int64
	blank.store.DB().Model(&storage.AccountRow{}).Count(&blankAccCnt)
	if blankAccCnt != 0 || blank.store.IsMaintenance() || blank.cfgStore.ChatGPTImageModelName() != "gpt-image-blank" {
		t.Fatalf("blank target not cleanly rolled back: acc=%d maint=%v model=%q", blankAccCnt, blank.store.IsMaintenance(), blank.cfgStore.ChatGPTImageModelName())
	}
}

// TestLogicProductionDefaultScryptAndStreamReaderRestore 验证生产默认 scrypt 工作因子（0 -> age 默认 18）、
// ArchiveReader 流式直传恢复及上传上限拒绝。
func TestLogicProductionDefaultScryptAndStreamReaderRestore(t *testing.T) {
	ctx := context.Background()
	const appVer = "2.3.0"
	const pass = "Prod-Default-Scrypt-Passphrase-2026"

	if ageScryptWorkFactor != 0 {
		t.Fatalf("production ageScryptWorkFactor must default to 0, got %d", ageScryptWorkFactor)
	}

	src := newTestLogicInstance(t, "jm_prod_scrypt_src", "admin1", appVer, map[string]any{"image_model_name": "gpt-image-prod"})
	if err := src.store.DB().Create(&storage.AccountRow{
		AccountID: "acc_prod_1", AccountIDHash: storage.HashKeySHA256("acc_prod_1"), ChannelID: "chatgpt", PayloadJSON: `{}`,
	}).Error; err != nil {
		t.Fatalf("seed acc_prod_1: %v", err)
	}

	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:       src.store,
		ConfigStore: src.cfgStore,
		BackupDir:   src.backupDir,
		AppVersion:  appVer,
		Passphrase:  pass,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup with default scrypt work factor: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(src.backupDir, sum.FileName))
	if err != nil {
		t.Fatalf("read encrypted archive: %v", err)
	}

	// 验证 SaveUploadedLogicArchive 超过 maxBytes 时返回 ErrArchiveSecurity。
	if _, _, _, _, err := SaveUploadedLogicArchive(ctx, src.backupDir, bytes.NewReader(raw), 16); !errors.Is(err, ErrArchiveSecurity) {
		t.Fatalf("expected ErrArchiveSecurity for oversized upload, got %v", err)
	}

	// 验证通过 ArchiveReader 直接流式预检与恢复。
	dst := newTestLogicInstance(t, "jm_prod_scrypt_dst", "admin2", appVer, nil)
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchiveReader:      bytes.NewReader(raw),
		Passphrase:         pass,
		Store:              dst.store,
		ConfigStore:        dst.cfgStore,
		DataDir:            dst.dataDir,
		BackupDir:          dst.backupDir,
		ExpectedAppVersion: appVer,
	}); err != nil {
		t.Fatalf("RestoreLogicArchive via ArchiveReader: %v", err)
	}
	var acc storage.AccountRow
	if err := dst.store.DB().Where("account_id = ?", "acc_prod_1").First(&acc).Error; err != nil {
		t.Fatalf("restored acc_prod_1 missing: %v", err)
	}
}

// rewriteArchiveEntry 复制一份 ZIP 并替换指定条目内容同时更新 manifest 摘要（用于构造内容语义非法但校验和合法的恶意包）。
func rewriteArchiveEntry(t *testing.T, srcZip, targetName string, newPayload []byte) string {
	t.Helper()
	zr, err := zip.OpenReader(srcZip)
	if err != nil {
		t.Fatalf("open src zip: %v", err)
	}
	defer zr.Close()

	var manifest LogicManifest
	for _, zf := range zr.File {
		if zf.Name == ManifestFileName {
			raw, err := readBoundedZIPEntry(zf, DefaultMaxManifestBytes)
			if err != nil {
				t.Fatalf("read manifest: %v", err)
			}
			if err := jsonio.Unmarshal(raw, &manifest); err != nil {
				t.Fatalf("unmarshal manifest: %v", err)
			}
		}
	}
	for i := range manifest.Files {
		if manifest.Files[i].Name == targetName {
			manifest.Files[i].Size = int64(len(newPayload))
			manifest.Files[i].SHA256 = sha256HexBytes(newPayload)
		}
	}
	newManifestBytes, err := marshalLogicManifest(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}

	outPath := filepath.Join(t.TempDir(), "rewritten.zip")
	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatalf("create rewritten zip: %v", err)
	}
	zw := zip.NewWriter(outFile)
	for _, zf := range zr.File {
		var data []byte
		switch zf.Name {
		case targetName:
			data = newPayload
		case ManifestFileName:
			data = newManifestBytes
		default:
			data, err = readBoundedZIPEntry(zf, DefaultMaxEntryBytes)
			if err != nil {
				t.Fatalf("read zip entry %s: %v", zf.Name, err)
			}
		}
		if err := writeZIPFile(zw, zf.Name, data, time.Now().UTC()); err != nil {
			t.Fatalf("write zip entry %s: %v", zf.Name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zw: %v", err)
	}
	if err := outFile.Close(); err != nil {
		t.Fatalf("close outFile: %v", err)
	}
	return outPath
}

// dropArchiveEntryKeepingManifest 复制 ZIP 但删除某个条目而保留原 manifest.json，用于模拟完整包缺图。
func dropArchiveEntryKeepingManifest(t *testing.T, srcZip, dropName string) string {
	t.Helper()
	zr, err := zip.OpenReader(srcZip)
	if err != nil {
		t.Fatalf("open src zip: %v", err)
	}
	defer zr.Close()

	outPath := filepath.Join(t.TempDir(), "missing-entry.zip")
	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatalf("create missing-entry zip: %v", err)
	}
	zw := zip.NewWriter(outFile)
	for _, zf := range zr.File {
		if zf.Name == dropName {
			continue
		}
		data, err := readBoundedZIPEntry(zf, DefaultMaxEntryBytes)
		if err != nil {
			t.Fatalf("read entry %s: %v", zf.Name, err)
		}
		if err := writeZIPFile(zw, zf.Name, data, time.Now().UTC()); err != nil {
			t.Fatalf("write entry %s: %v", zf.Name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zw: %v", err)
	}
	if err := outFile.Close(); err != nil {
		t.Fatalf("close outFile: %v", err)
	}
	return outPath
}

// TestLogicBackupRestorePreservesFalseBooleans 验证 C1 回归修复：
// 禁用密钥（AuthKeyRow.Enabled=false）、禁用账号组（AccountGroupRow.Enabled=false）、
// 已知额度账号（AccountRow.ImageQuotaUnknown=false）与本地不可用图库项（GalleryItemRow.LocalAvailable=false）
// 在逻辑备份导出与恢复后全部精确保持 false，绝不被 GORM default:true 静默覆写为 true。
func TestLogicBackupRestorePreservesFalseBooleans(t *testing.T) {
	ctx := context.Background()
	const appVer = "2.3.0"

	src := newTestLogicInstance(t, "jm_c1_bool_src", "src-pass-c1", appVer, nil)
	db := src.store.DB()

	// 使用显式列 map 写入源库，确保源库记录本身精确落库为 false（不受结构体 default tag 干扰）。
	if err := db.Table(storage.TableAccountGroups).Create(map[string]any{
		"group_id":       "grp_disabled",
		"group_id_hash":  storage.HashKeySHA256("grp_disabled"),
		"name":           "Disabled Group",
		"proxy":          "",
		"proxy_group_id": "",
		"enabled":        false,
		"notes":          "disabled",
		"extra_json":     "{}",
		"version":        uint64(1),
		"created_at_ms":  int64(1700000001000),
		"updated_at_ms":  int64(1700000001000),
	}).Error; err != nil {
		t.Fatalf("seed disabled account group: %v", err)
	}
	if err := db.Table(storage.TableAccounts).Create(map[string]any{
		"account_id":               "acc_known_quota",
		"account_id_hash":          storage.HashKeySHA256("acc_known_quota"),
		"token_hash":               storage.HashKeySHA256("tok_known"),
		"channel_id":               "chatgpt",
		"source_type":              "web",
		"is_codex":                 false,
		"status":                   "active",
		"group_id":                 "grp_disabled",
		"quota":                    25,
		"image_quota_unknown":      false,
		"remaining_credits":        nil,
		"cooldown_until_ms":        int64(0),
		"upload_cooldown_until_ms": int64(0),
		"last_remote_checked_ms":   int64(1700000002000),
		"payload_json":             `{"id":"acc_known_quota"}`,
		"version":                  uint64(1),
		"created_at_ms":            int64(1700000002000),
		"updated_at_ms":            int64(1700000002000),
	}).Error; err != nil {
		t.Fatalf("seed known-quota account: %v", err)
	}
	if err := db.Table(storage.TableAuthKeys).Create(map[string]any{
		"key_id":                "key_disabled",
		"key_hash":              storage.HashKeySHA256("sk-disabled-key"),
		"key_prefix":            "sk-dis-",
		"name":                  "Disabled Key",
		"enabled":               false,
		"allowed_channels_json": `["chatgpt"]`,
		"allowed_routes_json":   `["web"]`,
		"ip_allow_json":         `[]`,
		"ip_deny_json":          `[]`,
		"extra_json":            `{}`,
		"version":               uint64(1),
		"created_at_ms":         int64(1700000003000),
		"updated_at_ms":         int64(1700000003000),
	}).Error; err != nil {
		t.Fatalf("seed disabled auth key: %v", err)
	}
	if err := db.Table(storage.TableGalleryItems).Create(map[string]any{
		"rel_hash":         storage.HashKeySHA256("2026/12/27/remote_only.png"),
		"rel":              "2026/12/27/remote_only.png",
		"filename":         "remote_only.png",
		"media_type":       "image",
		"date_str":         "2026-12-27",
		"size_bytes":       int64(512),
		"width":            nil,
		"height":           nil,
		"sha256":           strings.Repeat("a", 64),
		"owner_key_id":     "key_disabled",
		"task_id":          "task_remote",
		"image_index":      0,
		"channel_id":       "chatgpt",
		"model":            "gpt-image-2.6",
		"operation":        "generate",
		"call_id":          "",
		"trace_id":         "",
		"storage_mode":     "webdav",
		"local_available":  false,
		"webdav_available": true,
		"remote_url":       "https://dav.example/remote_only.png",
		"replica_status":   "synced",
		"created_at_str":   "2026-12-27 10:00:00",
		"mtime_s":          int64(1700000004),
		"extra_json":       `{"api_key_id":"key_disabled"}`,
	}).Error; err != nil {
		t.Fatalf("seed local-unavailable gallery item: %v", err)
	}

	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:         src.store,
		ConfigStore:   src.cfgStore,
		BackupDir:     src.backupDir,
		AppVersion:    appVer,
		IncludeImages: false,
	})
	if err != nil {
		t.Fatalf("CreateLogicBackup: %v", err)
	}

	// 恢复到空白目标且不触发本地原图对账（ImagesDir=""），直接核验 SQL 批量插入对 false 的保真性。
	dst := newTestLogicInstance(t, "jm_c1_bool_dst", "dst-pass-c1", appVer, nil)
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:        filepath.Join(src.backupDir, sum.FileName),
		Store:              dst.store,
		ConfigStore:        dst.cfgStore,
		DataDir:            dst.dataDir,
		BackupDir:          dst.backupDir,
		ImagesDir:          "",
		ExpectedAppVersion: appVer,
	}); err != nil {
		t.Fatalf("RestoreLogicArchive: %v", err)
	}

	var gotKey storage.AuthKeyRow
	if err := dst.store.DB().Where("key_id = ?", "key_disabled").First(&gotKey).Error; err != nil {
		t.Fatalf("load restored auth key: %v", err)
	}
	if gotKey.Enabled {
		t.Fatalf("AuthKeyRow.Enabled flipped to true after restore, want false")
	}

	var gotGroup storage.AccountGroupRow
	if err := dst.store.DB().Where("group_id = ?", "grp_disabled").First(&gotGroup).Error; err != nil {
		t.Fatalf("load restored account group: %v", err)
	}
	if gotGroup.Enabled {
		t.Fatalf("AccountGroupRow.Enabled flipped to true after restore, want false")
	}

	var gotAcc storage.AccountRow
	if err := dst.store.DB().Where("account_id = ?", "acc_known_quota").First(&gotAcc).Error; err != nil {
		t.Fatalf("load restored account: %v", err)
	}
	if gotAcc.ImageQuotaUnknown {
		t.Fatalf("AccountRow.ImageQuotaUnknown flipped to true after restore, want false")
	}

	var gotGallery storage.GalleryItemRow
	if err := dst.store.DB().Where("rel = ?", "2026/12/27/remote_only.png").First(&gotGallery).Error; err != nil {
		t.Fatalf("load restored gallery item: %v", err)
	}
	if gotGallery.LocalAvailable {
		t.Fatalf("GalleryItemRow.LocalAvailable flipped to true after restore, want false")
	}
}

// TestLogicRestorePreservesLockedMaintenanceStateUntilCleanRecovery 验证 C2 回归修复：
//  1. 目标实例处于 rollback_failed 锁定态时，触发确认不匹配或排空超时中止 -> 仍保持维护锁定且启动检查持续阻断；
//  2. 目标实例处于 rollback_failed 锁定态时，触发切换后失败的恢复尝试 -> 绝不创建损坏态安全快照并解锁，仍锁定 rollback_failed；
//  3. 最终使用有效安全快照完整通过第 10 步恢复 -> 干净解除维护锁定且启动检查返回 idle。
func TestLogicRestorePreservesLockedMaintenanceStateUntilCleanRecovery(t *testing.T) {
	ctx := context.Background()
	const appVer = "2.3.0"

	// 源备份 T1（含 acc_t1）。
	srcT1 := newTestLogicInstance(t, "jm_c2_src", "pass-t1", appVer, map[string]any{"image_model_name": "gpt-image-t1"})
	if err := srcT1.store.DB().Create(&storage.AccountRow{
		AccountID: "acc_t1", AccountIDHash: storage.HashKeySHA256("acc_t1"), ChannelID: "chatgpt", PayloadJSON: `{}`,
	}).Error; err != nil {
		t.Fatal(err)
	}
	t1Sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store: srcT1.store, ConfigStore: srcT1.cfgStore, BackupDir: srcT1.backupDir, AppVersion: appVer,
	})
	if err != nil {
		t.Fatal(err)
	}
	t1Path := filepath.Join(srcT1.backupDir, t1Sum.FileName)

	// 目标健康 T2 实例（含 acc_t2）。
	dst := newTestLogicInstance(t, "jm_c2_dst", "pass-t2", appVer, map[string]any{"image_model_name": "gpt-image-t2"})
	if err := dst.store.DB().Create(&storage.AccountRow{
		AccountID: "acc_t2", AccountIDHash: storage.HashKeySHA256("acc_t2"), ChannelID: "chatgpt", PayloadJSON: `{}`,
	}).Error; err != nil {
		t.Fatal(err)
	}

	t1Preview, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath: t1Path, Store: dst.store, ExpectedAppVersion: appVer,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 注入回滚失败，将目标推入真实的 rollback_failed 维护锁定态（并获得合法的恢复前安全快照）。
	_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:            t1Path,
		Store:                  dst.store,
		ConfigStore:            dst.cfgStore,
		DataDir:                dst.dataDir,
		BackupDir:              dst.backupDir,
		ExpectedAppVersion:     appVer,
		ConfirmOverwrite:       true,
		ExpectedArchiveSHA256:  t1Preview.ArchiveSHA256,
		ExpectedInstanceID:     t1Preview.TargetInstanceID,
		TestFailAfterSQLSwitch: func() error { return errors.New("fail after sql switch") },
		TestFailDuringRollback: func() error { return errors.New("fail during rollback") },
	})
	if !errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("expected ErrRollbackFailed, got %v", err)
	}
	if !dst.store.IsMaintenance() {
		t.Fatal("expected maintenance locked after rollback_failed")
	}

	lockedRow, err := dst.store.ReadRestoreState(ctx)
	if err != nil || lockedRow.State != storage.RestoreStateRollbackFailed || lockedRow.SafetySnapshotPath == "" {
		t.Fatalf("expected persisted rollback_failed with safety snapshot path, got row=%+v err=%v", lockedRow, err)
	}
	validSafetyPath := lockedRow.SafetySnapshotPath

	// 2a. 在 rollback_failed 锁定态下触发错误确认 -> 仍锁定维护态且启动检查仍阻断。
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           t1Path,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ExpectedAppVersion:    appVer,
		ConfirmOverwrite:      false,
		ExpectedArchiveSHA256: t1Preview.ArchiveSHA256,
		ExpectedInstanceID:    t1Preview.TargetInstanceID,
	}); !errors.Is(err, ErrConfirmationMismatch) {
		t.Fatalf("expected ErrConfirmationMismatch, got %v", err)
	}
	if !dst.store.IsMaintenance() {
		t.Fatal("bad confirmation must NOT clear maintenance lock")
	}

	// 2b. 在 rollback_failed 锁定态下触发 drain timeout 中止 -> abortBeforeSwitch 绝不得清状态或解除维护！
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           t1Path,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ExpectedAppVersion:    appVer,
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: t1Preview.ArchiveSHA256,
		ExpectedInstanceID:    t1Preview.TargetInstanceID,
		Hooks: LogicRestoreHooks{
			DrainInFlight: func(context.Context) error { return context.DeadlineExceeded },
		},
	}); !errors.Is(err, ErrDrainTimeout) {
		t.Fatalf("expected ErrDrainTimeout, got %v", err)
	}
	if !dst.store.IsMaintenance() {
		t.Fatal("drain timeout abort while previously locked MUST keep maintenance locked")
	}
	if blocked, st, _, err := CheckPendingRestoreOnStartup(ctx, dst.dataDir, dst.store); err != nil || !blocked || st != storage.RestoreStateRollbackFailed {
		t.Fatalf("after aborted restore while locked, startup check = (blocked=%v, state=%q, err=%v), want (true, rollback_failed, nil)", blocked, st, err)
	}

	// 2c. 在 rollback_failed 锁定态下触发第 3 步 persistRestoreState 失败（DataDir 指向普通文件）-> 仍保持维护锁定与 rollback_failed。
	badDataDir := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(badDataDir, []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           t1Path,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               badDataDir,
		BackupDir:             dst.backupDir,
		ExpectedAppVersion:    appVer,
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: t1Preview.ArchiveSHA256,
		ExpectedInstanceID:    t1Preview.TargetInstanceID,
	}); err == nil {
		t.Fatal("expected Step 3 persistRestoreState error when DataDir is a regular file")
	}
	if !dst.store.IsMaintenance() {
		t.Fatal("Step 3 persistRestoreState failure while previously locked MUST keep maintenance locked")
	}
	if blocked, st, _, err := CheckPendingRestoreOnStartup(ctx, dst.dataDir, dst.store); err != nil || !blocked || st != storage.RestoreStateRollbackFailed {
		t.Fatalf("after Step 3 persist failure while locked, startup check = (blocked=%v, state=%q, err=%v)", blocked, st, err)
	}

	// 3. 在 rollback_failed 锁定态下触发切换后失败的恢复尝试 -> 绝不创建新安全快照、绝不解锁，返回 ErrRollbackFailed 且保持 rollback_failed。
	backupsBefore, _ := ListLogicBackups(dst.backupDir)
	_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           t1Path,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ExpectedAppVersion:    appVer,
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: t1Preview.ArchiveSHA256,
		ExpectedInstanceID:    t1Preview.TargetInstanceID,
		Hooks: LogicRestoreHooks{
			ReloadAndVerify: func(context.Context) error { return errors.New("verify failed during recovery") },
		},
	})
	if !errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("failing recovery restore while locked expected ErrRollbackFailed, got %v", err)
	}
	if !dst.store.IsMaintenance() {
		t.Fatal("failing recovery restore while locked MUST keep maintenance locked")
	}
	backupsAfter, _ := ListLogicBackups(dst.backupDir)
	if len(backupsAfter) != len(backupsBefore) {
		t.Fatalf("must NOT create new safety snapshot from corrupted locked state: before=%d after=%d", len(backupsBefore), len(backupsAfter))
	}
	if blocked, st, _, err := CheckPendingRestoreOnStartup(ctx, dst.dataDir, dst.store); err != nil || !blocked || st != storage.RestoreStateRollbackFailed {
		t.Fatalf("after failed recovery restore, startup check = (blocked=%v, state=%q, err=%v)", blocked, st, err)
	}

	// 4. 最终使用原始有效安全快照干净恢复通过第 10 步 -> 解除维护并清理恢复状态标记。
	safetyPreview, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath: validSafetyPath, Store: dst.store, ExpectedAppVersion: appVer,
	})
	if err != nil {
		t.Fatalf("InspectLogicArchive valid safety snapshot: %v", err)
	}
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           validSafetyPath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ExpectedAppVersion:    appVer,
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: safetyPreview.ArchiveSHA256,
		ExpectedInstanceID:    safetyPreview.TargetInstanceID,
	}); err != nil {
		t.Fatalf("final recovery restore from valid safety snapshot failed: %v", err)
	}
	if dst.store.IsMaintenance() {
		t.Fatal("maintenance lock should be cleanly cleared after successful recovery restore")
	}
	if blocked, st, _, err := CheckPendingRestoreOnStartup(ctx, dst.dataDir, dst.store); err != nil || blocked || st != storage.RestoreStateIdle {
		t.Fatalf("expected idle after clean recovery: blocked=%v state=%q err=%v", blocked, st, err)
	}
	var acc storage.AccountRow
	if err := dst.store.DB().Where("account_id = ?", "acc_t2").First(&acc).Error; err != nil {
		t.Fatalf("expected original acc_t2 restored from safety snapshot: %v", err)
	}
}

// TestCreateLogicBackupRejectedDuringMaintenanceOrRestore 验证 C3 回归修复：
//  1. 维护模式或恢复进行中时，非安全快照 CreateLogicBackup 立即返回 ErrRestoreInProgress 且不生成残包；
//  2. IsSafetySnapshot=true 在维护模式/恢复流程中仍可正常创建安全快照；
//  3. withRestoreSQLTimeout 在无 deadline 时提供 5 分钟超时并尊重调用方更短 deadline。
func TestCreateLogicBackupRejectedDuringMaintenanceOrRestore(t *testing.T) {
	ctx := context.Background()
	const appVer = "2.3.0"

	inst := newTestLogicInstance(t, "jm_c3_inst", "pass-c3", appVer, nil)

	// 1. 维护模式下非安全快照必须被拒。
	inst.store.SetMaintenance(true, "restore_in_progress")
	if _, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:            inst.store,
		ConfigStore:      inst.cfgStore,
		BackupDir:        inst.backupDir,
		AppVersion:       appVer,
		IsSafetySnapshot: false,
	}); !errors.Is(err, ErrRestoreInProgress) {
		t.Fatalf("non-safety backup during maintenance expected ErrRestoreInProgress, got %v", err)
	}
	entries, _ := os.ReadDir(inst.backupDir)
	if len(entries) != 0 {
		t.Fatalf("rejected backup must not leave files in backupDir: %v", entries)
	}

	// 2. 维护模式下 IsSafetySnapshot=true 必须正常工作。
	safetySum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:            inst.store,
		ConfigStore:      inst.cfgStore,
		BackupDir:        inst.backupDir,
		AppVersion:       appVer,
		IsSafetySnapshot: true,
	})
	if err != nil || !safetySum.IsSafetySnapshot {
		t.Fatalf("safety snapshot during maintenance failed: sum=%+v err=%v", safetySum, err)
	}
	inst.store.SetMaintenance(false, "")

	// 3. 恢复进行中（restoreInProgress=true）时非安全快照必须被拒。
	restoreInProgress.Store(true)
	defer restoreInProgress.Store(false)
	if _, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store:            inst.store,
		ConfigStore:      inst.cfgStore,
		BackupDir:        inst.backupDir,
		AppVersion:       appVer,
		IsSafetySnapshot: false,
	}); !errors.Is(err, ErrRestoreInProgress) {
		t.Fatalf("non-safety backup while restoreInProgress expected ErrRestoreInProgress, got %v", err)
	}
	restoreInProgress.Store(false)

	// 4. 验证 withRestoreSQLTimeout 语义。
	sqlCtx, cancel := withRestoreSQLTimeout(context.Background())
	defer cancel()
	dl, ok := sqlCtx.Deadline()
	if !ok || time.Until(dl) < 4*time.Minute {
		t.Fatalf("expected ~5m restore SQL deadline, got ok=%v remaining=%v", ok, time.Until(dl))
	}
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer shortCancel()
	derivedShort, derivedCancel := withRestoreSQLTimeout(shortCtx)
	defer derivedCancel()
	shortDL, ok := derivedShort.Deadline()
	if !ok || time.Until(shortDL) > 3*time.Second {
		t.Fatalf("expected shorter caller deadline to be preserved, got ok=%v remaining=%v", ok, time.Until(shortDL))
	}
}

// TestLogicRestoreSystemPoliciesNotBlankAndPreservesDedupFactsOnBlankRollback 验证 C5 回归修复：
//  1. 仅存在 jm_system_policies（或仅存在 jm_gallery_tags）的目标实例 TargetIsBlank 必须为 false 并强制二次确认；
//  2. 可见业务表全空但存在 Q5 jm_dedup_facts 的目标实例在 SQL 切换后失败回滚时，
//     清空可见业务表及失败归档新带入的 dedup 行，但完整保留切换前已有的 jm_dedup_facts。
func TestLogicRestoreSystemPoliciesNotBlankAndPreservesDedupFactsOnBlankRollback(t *testing.T) {
	ctx := context.Background()
	const appVer = "2.3.0"

	src := newTestLogicInstance(t, "jm_c5_src", "pass-c5-src", appVer, nil)
	if err := src.store.DB().Create(&storage.AccountRow{
		AccountID: "acc_from_archive", AccountIDHash: storage.HashKeySHA256("acc_from_archive"), ChannelID: "chatgpt", PayloadJSON: `{}`,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := src.store.DB().Create(&storage.DedupFactRow{
		TaskID: "task_from_archive", SettleKey: "img-task_from_archive",
		CallerKind: "api_key", CallerID: "k_arch", ChannelID: "chatgpt",
		Status: "succeeded", UsageSettled: true, SavedImagesJSON: "[]",
	}).Error; err != nil {
		t.Fatal(err)
	}
	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store: src.store, ConfigStore: src.cfgStore, BackupDir: src.backupDir, AppVersion: appVer,
	})
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(src.backupDir, sum.FileName)

	// 场景 (a)：仅含 jm_system_policies 的目标实例 -> TargetIsBlank=false 且无确认直接拒绝。
	policyOnly := newTestLogicInstance(t, "jm_c5_policy_only", "pass-p", appVer, nil)
	if err := policyOnly.store.DB().Create(&storage.SystemPolicyRow{
		PolicyKey: "global_ip_policy", PayloadJSON: `{"allow":["10.0.0.0/8"]}`, Version: 1, UpdatedAtMs: 1700000001000,
	}).Error; err != nil {
		t.Fatal(err)
	}
	prevPolicy, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath: archivePath, Store: policyOnly.store, ExpectedAppVersion: appVer,
	})
	if err != nil {
		t.Fatal(err)
	}
	if prevPolicy.TargetIsBlank {
		t.Fatalf("target with jm_system_policies must NOT be blank: %+v", prevPolicy.ImpactSummary)
	}
	if _, err := RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath: archivePath, Store: policyOnly.store, ConfigStore: policyOnly.cfgStore,
		DataDir: policyOnly.dataDir, BackupDir: policyOnly.backupDir, ExpectedAppVersion: appVer,
		ConfirmOverwrite: false,
	}); !errors.Is(err, ErrConfirmationMismatch) {
		t.Fatalf("policy-only non-blank target must require confirmation, got %v", err)
	}

	// 同样验证仅含 jm_gallery_tags 的目标实例 TargetIsBlank=false。
	tagOnly := newTestLogicInstance(t, "jm_c5_tag_only", "pass-t", appVer, nil)
	if err := tagOnly.store.DB().Create(&storage.GalleryTagRow{
		RelHash: storage.HashKeySHA256("2026/12/27/x.png"), Rel: "2026/12/27/x.png",
		TagHash: storage.HashKeySHA256("fav"), Tag: "fav", CreatedAtMs: 1700000001000,
	}).Error; err != nil {
		t.Fatal(err)
	}
	prevTag, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath: archivePath, Store: tagOnly.store, ExpectedAppVersion: appVer,
	})
	if err != nil {
		t.Fatal(err)
	}
	if prevTag.TargetIsBlank {
		t.Fatalf("target with jm_gallery_tags must NOT be blank: %+v", prevTag.ImpactSummary)
	}

	// 场景 (b)：可见业务表全空但已有 jm_dedup_facts 的目标实例在 SQL 切换后失败回滚 -> 原有 jm_dedup_facts 绝不丢失！
	blankWithDedup := newTestLogicInstance(t, "jm_c5_blank_dedup", "pass-d", appVer, nil)
	origScope := storage.HashKeySHA256("api_key:k_orig:idem-orig-1")
	if err := blankWithDedup.store.DB().Create(&storage.DedupFactRow{
		TaskID: "task_preexisting_q5", ScopeHash: strPtr(origScope), SettleKey: "img-task_preexisting_q5",
		CallerKind: "api_key", CallerID: "k_orig", IdempotencyKey: "idem-orig-1", Fingerprint: "fp_orig",
		ChannelID: "chatgpt", Model: "gpt-image-2.6", Operation: "generate",
		Status: "succeeded", OutboundCount: 1, UsageSettled: true, SavedImagesJSON: "[]",
		CreatedAtS: 1700000010, UpdatedAtS: 1700000020,
	}).Error; err != nil {
		t.Fatal(err)
	}

	injected := errors.New("fail after blank sql switch")
	_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:            archivePath,
		Store:                  blankWithDedup.store,
		ConfigStore:            blankWithDedup.cfgStore,
		DataDir:                blankWithDedup.dataDir,
		BackupDir:              blankWithDedup.backupDir,
		ExpectedAppVersion:     appVer,
		TestFailAfterSQLSwitch: func() error { return injected },
	})
	if !errors.Is(err, injected) || errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("expected clean blank rollback returning injected error, got %v", err)
	}

	var accCnt int64
	blankWithDedup.store.DB().Model(&storage.AccountRow{}).Count(&accCnt)
	if accCnt != 0 {
		t.Fatalf("visible accounts must be cleared on blank rollback, got %d", accCnt)
	}
	var facts []storage.DedupFactRow
	if err := blankWithDedup.store.DB().Order("task_id ASC").Find(&facts).Error; err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 || facts[0].TaskID != "task_preexisting_q5" || !facts[0].UsageSettled {
		t.Fatalf("blank rollback must preserve ONLY pre-existing dedup_facts, got %+v", facts)
	}
}

// TestLogicRestoreRollbackImageFailureLocksMaintenance 验证 W7 回归修复：
// 回滚覆写过的本地原图失败时绝不吞错解除维护，必须返回 ErrRollbackFailed 并锁定 rollback_failed。
func TestLogicRestoreRollbackImageFailureLocksMaintenance(t *testing.T) {
	ctx := context.Background()
	const appVer = "2.3.0"

	src := newTestLogicInstance(t, "jm_w7_src", "p1", appVer, nil)
	img1 := []byte("IMAGE_V1")
	sha1 := writeTestImageFile(t, src.imagesDir, "2026-12-27/same.png", img1)
	if err := src.store.DB().Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256("2026-12-27/same.png"), Rel: "2026-12-27/same.png",
		Filename: "same.png", SizeBytes: int64(len(img1)), SHA256: sha1,
		LocalAvailable: true, ReplicaStatus: "available", ExtraJSON: `{}`,
	}).Error; err != nil {
		t.Fatal(err)
	}
	sum, err := CreateLogicBackup(ctx, LogicCreateOptions{
		Store: src.store, ConfigStore: src.cfgStore, BackupDir: src.backupDir,
		ImagesDir: src.imagesDir, AppVersion: appVer, IncludeImages: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(src.backupDir, sum.FileName)

	dst := newTestLogicInstance(t, "jm_w7_dst", "p2", appVer, nil)
	img2 := []byte("IMAGE_V2_EXISTING")
	sha2 := writeTestImageFile(t, dst.imagesDir, "2026-12-27/same.png", img2)
	if err := dst.store.DB().Create(&storage.GalleryItemRow{
		RelHash: storage.HashKeySHA256("2026-12-27/same.png"), Rel: "2026-12-27/same.png",
		Filename: "same.png", SizeBytes: int64(len(img2)), SHA256: sha2,
		LocalAvailable: true, ReplicaStatus: "available", ExtraJSON: `{}`,
	}).Error; err != nil {
		t.Fatal(err)
	}

	preview, err := InspectLogicArchive(ctx, LogicInspectOptions{
		ArchivePath: archivePath, Store: dst.store, ExpectedAppVersion: appVer,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 在文件切换后将目标图片路径替换为非空目录，确定性导致 rollback 中的 atomicCopyFile rename 失败。
	targetImgPath := filepath.Join(dst.imagesDir, "2026-12-27", "same.png")
	_, err = RestoreLogicArchive(ctx, LogicRestoreOptions{
		ArchivePath:           archivePath,
		Store:                 dst.store,
		ConfigStore:           dst.cfgStore,
		DataDir:               dst.dataDir,
		BackupDir:             dst.backupDir,
		ImagesDir:             dst.imagesDir,
		ExpectedAppVersion:    appVer,
		ConfirmOverwrite:      true,
		ExpectedArchiveSHA256: preview.ArchiveSHA256,
		ExpectedInstanceID:    preview.TargetInstanceID,
		TestFailAfterFilesSwitch: func() error {
			_ = os.Remove(targetImgPath)
			if mkErr := os.MkdirAll(targetImgPath, 0o755); mkErr != nil {
				return mkErr
			}
			_ = os.WriteFile(filepath.Join(targetImgPath, "blocker"), []byte("x"), 0o600)
			return errors.New("injected post-file failure")
		},
	})
	if !errors.Is(err, ErrRollbackFailed) {
		t.Fatalf("expected ErrRollbackFailed when image rollback fails, got %v", err)
	}
	if !dst.store.IsMaintenance() {
		t.Fatal("failed image rollback must keep maintenance locked")
	}
	if blocked, st, _, sErr := CheckPendingRestoreOnStartup(ctx, dst.dataDir, dst.store); sErr != nil || !blocked || st != storage.RestoreStateRollbackFailed {
		t.Fatalf("expected rollback_failed startup block after image rollback failure: blocked=%v state=%q err=%v", blocked, st, sErr)
	}
}

// TestResolveLogicArchivePathRejectsColonsAndEscape 验证 W10 回归修复：
// 拒绝 Windows ADS/盘符冒号（foo:stream.zip、C:foo.zip）、路径穿越与子目录引用。
func TestResolveLogicArchivePathRejectsColonsAndEscape(t *testing.T) {
	dir := t.TempDir()
	badTokens := []string{
		"foo:stream.zip",
		"C:foo.zip",
		"C:\\evil.zip",
		"../evil.zip",
		"sub/archive.zip",
		".hidden.zip",
		"CON.zip",
		"bad\x00name.zip",
	}
	for _, tok := range badTokens {
		if _, _, err := ResolveLogicArchivePath(dir, tok); !errors.Is(err, ErrArchiveSecurity) {
			t.Fatalf("ResolveLogicArchivePath(%q) expected ErrArchiveSecurity, got %v", tok, err)
		}
	}
}

// TestLogicRestoreRespectsCustomMaxEntryBytesAndRejectsHugeAgeWorkFactor 验证 W9 与 N2 回归修复：
//  1. applyStagedSQLSwitch 遵守传入的 limits.MaxEntryBytes 而非写死 DefaultMaxEntryBytes；
//  2. decryptAgeToTempZip 设置 SetMaxWorkFactor(20)，拒绝工作因子 >20 的不可信 .age 文件防止 OOM DoS。
func TestLogicRestoreRespectsCustomMaxEntryBytesAndRejectsHugeAgeWorkFactor(t *testing.T) {
	ctx := context.Background()
	const appVer = "2.3.0"

	// W9: 构造包含超出行上限单行的暂存表，直接验证 applyStagedSQLSwitch 尊重传入的 maxLineBytes。
	inst := newTestLogicInstance(t, "jm_w9_inst", "pass-w9", appVer, nil)
	stageDir := t.TempDir()
	tableFiles := make(map[string]string, len(logicTableOrder))
	for _, tk := range logicTableOrder {
		p := filepath.Join(stageDir, tk+".ndjson")
		content := ""
		if tk == "domain_meta" {
			content = `{"Domain":"accounts","Generation":1,"UpdatedAtMs":1700000000000}` + "\n"
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		tableFiles[tk] = p
	}
	if _, err := applyStagedSQLSwitch(ctx, inst.store, &stagedLogicArchive{tableFiles: tableFiles}, 16); !errors.Is(err, ErrArchiveSecurity) {
		t.Fatalf("applyStagedSQLSwitch with small maxLineBytes=16 expected ErrArchiveSecurity, got %v", err)
	}

	// N2: 构造携带 scrypt work factor = 25（>20）的合法格式 age 文件头，验证 decryptAgeToTempZip 立即拒绝而不 OOM。
	highWFHeader := "age-encryption.org/v1\n-> scrypt AAAAAAAAAAAAAAAAAAAAAA 25\nAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n--- AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"
	agePath := filepath.Join(t.TempDir(), "dos-wf25.zip.age")
	if err := os.WriteFile(agePath, []byte(highWFHeader), 0o600); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(t.TempDir(), "out.zip")
	if _, err := decryptAgeToTempZip(ctx, agePath, outPath, "any-passphrase", 1<<20, make([]byte, 1024)); err == nil {
		t.Fatal("expected decryptAgeToTempZip to reject scrypt work factor 25 (>20)")
	}
}

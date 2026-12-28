package backup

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
	"testing"
	"time"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/testkit"
)

type seededSecrets struct {
	accountToken  string
	refreshToken  string
	apiKeyRaw     string
	apiKeyHash    string
	adminPassHash string
	proxySecret   string
}

// seedFullV2Fixture 在沙箱中写入完整的新版本业务文件，并故意附带 .bak/.tmp/.txn/.generation*/会话等应被跳过的文件。
func seedFullV2Fixture(t *testing.T, sbx *testkit.Sandbox) (seededSecrets, map[string][]byte) {
	t.Helper()
	sec := seededSecrets{
		accountToken:  "eyJhbGciOi-Account-Secret-AccessToken-998877",
		refreshToken:  "rt-super-secret-refresh-token-665544",
		apiKeyRaw:     "jm-live-app-secret-key-11223344",
		adminPassHash: "$2a$12$SecretAdminBcryptHashValueXYZ1234567890",
		proxySecret:   "http://proxyuser:proxypass999@127.0.0.1:7890",
	}
	keyRec := testkit.SyntheticAPIKeyRecord("key-app-1", "ProdApp", sec.apiKeyRaw, []string{"chatgpt", "vivify"}, true)
	sec.apiKeyHash, _ = keyRec["key_hash"].(string)

	expectedFiles := map[string][]byte{}

	writeExpected := func(diskPath, archiveName, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(diskPath), 0o755); err != nil {
			t.Fatal(err)
		}
		raw := []byte(content)
		if err := os.WriteFile(diskPath, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		expectedFiles[archiveName] = raw
	}

	configJSON, err := json.MarshalIndent(map[string]any{
		"admin": map[string]any{
			"password_hash": sec.adminPassHash,
		},
		"proxy": sec.proxySecret,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeExpected(sbx.ConfigPath, "config.json", string(configJSON)+"\n")

	accountsJSON, err := json.MarshalIndent([]map[string]any{
		{
			"id":            "acc-1",
			"channel":       "chatgpt",
			"access_token":  sec.accountToken,
			"refresh_token": sec.refreshToken,
			"status":        "active",
		},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeExpected(filepath.Join(sbx.DataDir, "accounts.json"), "data/accounts.json", string(accountsJSON)+"\n")

	authKeysJSON, err := json.MarshalIndent(map[string]any{
		"items": []map[string]any{keyRec},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeExpected(filepath.Join(sbx.DataDir, "auth_keys.json"), "data/auth_keys.json", string(authKeysJSON)+"\n")

	writeExpected(filepath.Join(sbx.DataDir, "channel_usage.json"), "data/channel_usage.json",
		`[{"id":"u-1","ts":1734825600,"trace_id":"tr-1","channel":"chatgpt","account_id":"acc-1","action":"image","result":"success","cost":{"credits":1}}]`+"\n")
	writeExpected(filepath.Join(sbx.DataDir, "image_index.json"), "data/image_index.json",
		`{"items":{"2026/12/22/sample.png":{"rel":"2026/12/22/sample.png","path":"2026/12/22/sample.png","local":true,"size":16}}}`+"\n")
	writeExpected(filepath.Join(sbx.DataDir, "image_tags.json"), "data/image_tags.json",
		`{"2026/12/22/sample.png":["風景","featured"]}`+"\n")
	writeExpected(filepath.Join(sbx.DataDir, "image_tasks.json"), "data/image_tasks.json",
		`{"tasks":[{"id":"task-1","owner_id":"key-app-1","status":"success","model":"gpt-image-1"}]}`+"\n")
	writeExpected(filepath.Join(sbx.DataDir, "logs.jsonl"), "data/logs.jsonl",
		`{"id":"log-1","time":"2026-12-22 08:00:00","type":"call","model":"gpt-image-1"}`+"\n")

	pngPayload := "\x89PNG\r\n\x1a\nSAMPLE16"
	writeExpected(filepath.Join(sbx.DataDir, "images", "2026", "12", "22", "sample.png"), "data/images/2026/12/22/sample.png", pngPayload)

	// 写入各类严禁进入备份包的临时、备份、generation sidecar 与会话文件，验证导出时显式跳过。
	noiseFiles := []string{
		sbx.ConfigPath + ".bak",
		filepath.Join(sbx.DataDir, "accounts.json.bak"),
		filepath.Join(sbx.DataDir, "accounts.json.tmp"),
		filepath.Join(sbx.DataDir, "image_tags.json.txn"),
		filepath.Join(sbx.DataDir, "logs.jsonl.generation.json"),
		filepath.Join(sbx.DataDir, "logs.jsonl.generation.journal.json"),
		filepath.Join(sbx.DataDir, "sessions.json"),
		filepath.Join(sbx.DataDir, "admin_session.json"),
		filepath.Join(sbx.DataDir, "images", "2026", "12", "22", "sample.png.tmp"),
		filepath.Join(sbx.DataDir, "images", "2026", "12", "22", "sample.png.bak"),
		filepath.Join(sbx.DataDir, "images", "2026", "12", "22", ".sample.png.1.tmp"),
		filepath.Join(sbx.DataDir, "images", "sessions", "leak.png"),
	}
	for _, nf := range noiseFiles {
		if err := os.MkdirAll(filepath.Dir(nf), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(nf, []byte("NOISE-"+sec.accountToken), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return sec, expectedFiles
}

func TestCreateListAndRestoreIsolatedRoundTrip(t *testing.T) {
	t.Parallel()
	srcSbx := testkit.NewSandbox(t)
	clock := testkit.NewManualClock(time.Date(2026, 12, 22, 8, 30, 0, 0, time.UTC))
	sec, expectedFiles := seedFullV2Fixture(t, srcSbx)
	allSecrets := []string{
		sec.accountToken,
		sec.refreshToken,
		sec.apiKeyRaw,
		sec.apiKeyHash,
		sec.adminPassHash,
		sec.proxySecret,
		"proxypass999",
	}

	ctx := context.Background()
	summary1, err := Create(ctx, CreateOptions{
		BackupDir:  srcSbx.BackupDir,
		DataDir:    srcSbx.DataDir,
		ConfigPath: srcSbx.ConfigPath,
		AppVersion: "2.0.0",
		Now:        clock.Now(),
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if summary1.FormatVersion != FormatVersion {
		t.Fatalf("FormatVersion = %q, want %q", summary1.FormatVersion, FormatVersion)
	}
	if !strings.HasPrefix(summary1.FileName, "jovemage-backup-20261222T083000Z-") || !strings.HasSuffix(summary1.FileName, ".zip") {
		t.Fatalf("unexpected backup file name: %q", summary1.FileName)
	}
	if summary1.FileCount != len(expectedFiles) {
		t.Fatalf("FileCount = %d, want %d", summary1.FileCount, len(expectedFiles))
	}

	// 验证 Create 返回摘要脱敏。
	summaryJSON, _ := json.Marshal(summary1)
	testkit.AssertNoSecrets(t, "Create summary JSON", string(summaryJSON), allSecrets...)

	// 再创建一个较新的备份，并在 BackupDir 中混入损坏 zip 与旧版无 manifest zip，验证 List 倒序与容错脱敏。
	clock.Advance(10 * time.Minute)
	summary2, err := Create(ctx, CreateOptions{
		BackupDir:  srcSbx.BackupDir,
		DataDir:    srcSbx.DataDir,
		ConfigPath: srcSbx.ConfigPath,
		AppVersion: "2.0.1",
		Now:        clock.Now(),
	})
	if err != nil {
		t.Fatalf("second Create failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcSbx.BackupDir, "corrupt.zip"), []byte("not-a-zip-"+sec.accountToken), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyZip := buildCustomZIP(t, map[string][]byte{
		"register.json": []byte(`{"secret":"` + sec.accountToken + `"}`),
	})
	if err := os.WriteFile(filepath.Join(srcSbx.BackupDir, "legacy-v1.zip"), legacyZip, 0o644); err != nil {
		t.Fatal(err)
	}

	listed, err := List(srcSbx.BackupDir)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(listed) != 2 {
		t.Fatalf("List count = %d, want 2: %+v", len(listed), listed)
	}
	if listed[0].ID != summary2.ID || listed[1].ID != summary1.ID {
		t.Fatalf("List order not newest-first: got [%s, %s]", listed[0].ID, listed[1].ID)
	}
	listJSON, _ := json.Marshal(listed)
	testkit.AssertNoSecrets(t, "List JSON", string(listJSON), allSecrets...)

	// 检查备份 ZIP 内严禁出现 register.json、*.bak、*.tmp、*.txn、*.generation*、会话或 go_migrate。
	archivePath := filepath.Join(srcSbx.BackupDir, summary1.FileName)
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, zf := range zr.File {
		lower := strings.ToLower(zf.Name)
		if strings.Contains(lower, "register") ||
			strings.HasSuffix(lower, ".bak") ||
			strings.HasSuffix(lower, ".tmp") ||
			strings.HasSuffix(lower, ".txn") ||
			strings.Contains(lower, ".generation") ||
			strings.Contains(lower, "session") ||
			strings.Contains(lower, "go_migrate") {
			_ = zr.Close()
			t.Fatalf("forbidden file leaked into backup zip: %s", zf.Name)
		}
	}
	_ = zr.Close()

	// 在完全独立的新目录恢复，并逐文件核对字节完全一致、无 register.json。
	dstSbx := testkit.NewSandbox(t)
	restoreRes, err := Restore(ctx, RestoreOptions{
		ArchivePath:      archivePath,
		TargetDataDir:    dstSbx.DataDir,
		TargetConfigPath: dstSbx.ConfigPath,
	})
	if err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	if restoreRes.RestoredFiles != len(expectedFiles) || restoreRes.FormatVersion != FormatVersion {
		t.Fatalf("RestoreResult = %+v", restoreRes)
	}
	resJSON, _ := json.Marshal(restoreRes)
	testkit.AssertNoSecrets(t, "RestoreResult JSON", string(resJSON), allSecrets...)

	for archiveName, wantBytes := range expectedFiles {
		var restoredPath string
		if archiveName == "config.json" {
			restoredPath = dstSbx.ConfigPath
		} else {
			restoredPath = filepath.Join(dstSbx.DataDir, filepath.FromSlash(strings.TrimPrefix(archiveName, "data/")))
		}
		gotBytes, readErr := os.ReadFile(restoredPath)
		if readErr != nil {
			t.Fatalf("missing restored file %s (%s): %v", archiveName, restoredPath, readErr)
		}
		if !bytes.Equal(gotBytes, wantBytes) {
			t.Fatalf("restored file %s content mismatch:\n got=%q\nwant=%q", archiveName, gotBytes, wantBytes)
		}
	}
	if _, statErr := os.Stat(filepath.Join(dstSbx.DataDir, "register.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("restored directory must not contain register.json")
	}
}

func TestListAbsentBackupDirReturnsEmpty(t *testing.T) {
	t.Parallel()
	absent := filepath.Join(t.TempDir(), "does-not-exist")
	items, err := List(absent)
	if err != nil {
		t.Fatalf("List absent dir err = %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("expected empty slice, got %+v", items)
	}
}

func TestCreateRejectsLegacyDataDir(t *testing.T) {
	t.Parallel()
	for _, legacy := range []string{"register.json", "go_migrate"} {
		legacy := legacy
		t.Run(legacy, func(t *testing.T) {
			t.Parallel()
			sbx := testkit.NewSandbox(t)
			target := filepath.Join(sbx.DataDir, legacy)
			if legacy == "go_migrate" {
				if err := os.MkdirAll(target, 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(target, []byte(`{"secret":"tok-legacy-secret"}`), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			_, err := Create(context.Background(), CreateOptions{
				BackupDir: sbx.BackupDir,
				DataDir:   sbx.DataDir,
			})
			if !errors.Is(err, ErrLegacySource) {
				t.Fatalf("expected ErrLegacySource for %s, got %v", legacy, err)
			}
			testkit.AssertNoSecrets(t, "Create legacy error", err.Error(), "tok-legacy-secret")
		})
	}
}

func TestRestoreRejectsIncompatibleFormat(t *testing.T) {
	t.Parallel()
	t.Run("missing manifest.json", func(t *testing.T) {
		t.Parallel()
		sbx := testkit.NewSandbox(t)
		rawZip := buildCustomZIP(t, map[string][]byte{
			"data/accounts.json": []byte(`[{"access_token":"tok-v1-secret"}]`),
		})
		_, err := Restore(context.Background(), RestoreOptions{
			ArchiveBytes:     rawZip,
			TargetDataDir:    sbx.DataDir,
			TargetConfigPath: sbx.ConfigPath,
		})
		if !errors.Is(err, ErrIncompatibleFormat) {
			t.Fatalf("expected ErrIncompatibleFormat, got %v", err)
		}
		testkit.AssertNoSecrets(t, "missing manifest error", err.Error(), "tok-v1-secret")
	})

	t.Run("wrong format_version", func(t *testing.T) {
		t.Parallel()
		sbx := testkit.NewSandbox(t)
		payload := []byte(`[]`)
		m := Manifest{
			FormatVersion: "jovemage-v1",
			BackupID:      "old-1",
			CreatedAt:     "2026-01-01T00:00:00Z",
			Files: []ManifestEntry{
				{Name: "data/accounts.json", Size: int64(len(payload)), SHA256: sha256HexBytes(payload)},
			},
		}
		mRaw, _ := marshalManifest(m)
		rawZip := buildCustomZIP(t, map[string][]byte{
			ManifestFileName:     mRaw,
			"data/accounts.json": payload,
		})
		_, err := Restore(context.Background(), RestoreOptions{
			ArchiveBytes:     rawZip,
			TargetDataDir:    sbx.DataDir,
			TargetConfigPath: sbx.ConfigPath,
		})
		if !errors.Is(err, ErrIncompatibleFormat) {
			t.Fatalf("expected ErrIncompatibleFormat, got %v", err)
		}
	})
}

func TestRestoreRejectsTamperedSHA256ExtraFilesAndInvalidJSON(t *testing.T) {
	t.Parallel()
	srcSbx := testkit.NewSandbox(t)
	sec, _ := seedFullV2Fixture(t, srcSbx)
	summary, err := Create(context.Background(), CreateOptions{
		BackupDir:  srcSbx.BackupDir,
		DataDir:    srcSbx.DataDir,
		ConfigPath: srcSbx.ConfigPath,
		AppVersion: "2.0.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	origZip, err := os.ReadFile(filepath.Join(srcSbx.BackupDir, summary.FileName))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("tampered payload sha256 mismatch", func(t *testing.T) {
		t.Parallel()
		tampered := mutateZIPEntry(t, origZip, "data/accounts.json", []byte(`[{"access_token":"tampered-tok-secret"}]`))
		dstSbx := testkit.NewSandbox(t)
		_, err := Restore(context.Background(), RestoreOptions{
			ArchiveBytes:     tampered,
			TargetDataDir:    dstSbx.DataDir,
			TargetConfigPath: dstSbx.ConfigPath,
		})
		if !errors.Is(err, ErrIntegrityCheck) {
			t.Fatalf("expected ErrIntegrityCheck, got %v", err)
		}
		testkit.AssertNoSecrets(t, "tampered error", err.Error(), sec.accountToken, "tampered-tok-secret")
		assertDirEmptyAndNoFile(t, dstSbx.DataDir, dstSbx.ConfigPath)
	})

	t.Run("unregistered extra file in archive", func(t *testing.T) {
		t.Parallel()
		withExtra := addZIPEntry(t, origZip, "data/extra.json", []byte(`{}`))
		dstSbx := testkit.NewSandbox(t)
		_, err := Restore(context.Background(), RestoreOptions{
			ArchiveBytes:     withExtra,
			TargetDataDir:    dstSbx.DataDir,
			TargetConfigPath: dstSbx.ConfigPath,
		})
		if !errors.Is(err, ErrIntegrityCheck) {
			t.Fatalf("expected ErrIntegrityCheck, got %v", err)
		}
		assertDirEmptyAndNoFile(t, dstSbx.DataDir, dstSbx.ConfigPath)
	})

	t.Run("register.json smuggled in manifest", func(t *testing.T) {
		t.Parallel()
		regBytes := []byte(`{"enabled":true}`)
		m := Manifest{
			FormatVersion: FormatVersion,
			BackupID:      "bad-reg",
			CreatedAt:     "2026-12-22T00:00:00Z",
			Files: []ManifestEntry{
				{Name: "data/register.json", Size: int64(len(regBytes)), SHA256: sha256HexBytes(regBytes)},
			},
		}
		mRaw, _ := marshalManifest(m)
		badZip := buildCustomZIP(t, map[string][]byte{
			ManifestFileName:     mRaw,
			"data/register.json": regBytes,
		})
		dstSbx := testkit.NewSandbox(t)
		_, err := Restore(context.Background(), RestoreOptions{
			ArchiveBytes:  badZip,
			TargetDataDir: dstSbx.DataDir,
		})
		if !errors.Is(err, ErrIntegrityCheck) {
			t.Fatalf("expected ErrIntegrityCheck for register.json, got %v", err)
		}
		assertDirEmptyAndNoFile(t, dstSbx.DataDir, dstSbx.ConfigPath)
	})

	t.Run("invalid JSON syntax with matching sha256", func(t *testing.T) {
		t.Parallel()
		badJSON := []byte(`[{"access_token":"broken-secret"`)
		m := Manifest{
			FormatVersion: FormatVersion,
			BackupID:      "bad-json",
			CreatedAt:     "2026-12-22T00:00:00Z",
			Files: []ManifestEntry{
				{Name: "data/accounts.json", Size: int64(len(badJSON)), SHA256: sha256HexBytes(badJSON)},
			},
		}
		mRaw, _ := marshalManifest(m)
		badZip := buildCustomZIP(t, map[string][]byte{
			ManifestFileName:     mRaw,
			"data/accounts.json": badJSON,
		})
		dstSbx := testkit.NewSandbox(t)
		_, err := Restore(context.Background(), RestoreOptions{
			ArchiveBytes:  badZip,
			TargetDataDir: dstSbx.DataDir,
		})
		if !errors.Is(err, ErrIntegrityCheck) {
			t.Fatalf("expected ErrIntegrityCheck for invalid json, got %v", err)
		}
		testkit.AssertNoSecrets(t, "invalid json error", err.Error(), "broken-secret")
		assertDirEmptyAndNoFile(t, dstSbx.DataDir, dstSbx.ConfigPath)
	})
}

func TestRestoreSecurityZipSlipAndSizeCaps(t *testing.T) {
	t.Parallel()
	t.Run("zip-slip traversal rejected", func(t *testing.T) {
		t.Parallel()
		evilZip := buildCustomZIP(t, map[string][]byte{
			ManifestFileName:    []byte(`{"format_version":"jovemage-v2","files":[]}`),
			"../evil-escape.sh": []byte("echo pwned"),
		})
		dstSbx := testkit.NewSandbox(t)
		_, err := Restore(context.Background(), RestoreOptions{
			ArchiveBytes:  evilZip,
			TargetDataDir: dstSbx.DataDir,
		})
		if !errors.Is(err, ErrArchiveSecurity) {
			t.Fatalf("expected ErrArchiveSecurity, got %v", err)
		}
	})

	t.Run("max entry bytes limit enforced", func(t *testing.T) {
		t.Parallel()
		bigPayload := []byte(`[{"id":"` + strings.Repeat("x", 2048) + `"}]`)
		m := Manifest{
			FormatVersion: FormatVersion,
			BackupID:      "oversize",
			CreatedAt:     "2026-12-22T00:00:00Z",
			Files: []ManifestEntry{
				{Name: "data/accounts.json", Size: int64(len(bigPayload)), SHA256: sha256HexBytes(bigPayload)},
			},
		}
		mRaw, _ := marshalManifest(m)
		oversizeZip := buildCustomZIP(t, map[string][]byte{
			ManifestFileName:     mRaw,
			"data/accounts.json": bigPayload,
		})
		dstSbx := testkit.NewSandbox(t)
		_, err := Restore(context.Background(), RestoreOptions{
			ArchiveBytes:  oversizeZip,
			TargetDataDir: dstSbx.DataDir,
			MaxEntryBytes: 1024,
		})
		if !errors.Is(err, ErrArchiveSecurity) {
			t.Fatalf("expected ErrArchiveSecurity for oversized entry, got %v", err)
		}
		assertDirEmptyAndNoFile(t, dstSbx.DataDir, dstSbx.ConfigPath)
	})
}

func TestRestoreRefusesNonEmptyInUseTargetsAndPreservesOriginalFiles(t *testing.T) {
	t.Parallel()
	srcSbx := testkit.NewSandbox(t)
	seedFullV2Fixture(t, srcSbx)
	summary, err := Create(context.Background(), CreateOptions{
		BackupDir:  srcSbx.BackupDir,
		DataDir:    srcSbx.DataDir,
		ConfigPath: srcSbx.ConfigPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(srcSbx.BackupDir, summary.FileName)

	t.Run("non-empty TargetDataDir preserved intact", func(t *testing.T) {
		t.Parallel()
		inUseSbx := testkit.NewSandbox(t)
		liveAccountsPath := filepath.Join(inUseSbx.DataDir, "accounts.json")
		originalContent := `[{"id":"live-in-use-account"}]`
		if err := os.WriteFile(liveAccountsPath, []byte(originalContent), 0o644); err != nil {
			t.Fatal(err)
		}

		_, err := Restore(context.Background(), RestoreOptions{
			ArchivePath:      archivePath,
			TargetDataDir:    inUseSbx.DataDir,
			TargetConfigPath: inUseSbx.ConfigPath,
		})
		if !errors.Is(err, ErrTargetNotEmpty) {
			t.Fatalf("expected ErrTargetNotEmpty, got %v", err)
		}
		got, readErr := os.ReadFile(liveAccountsPath)
		if readErr != nil || string(got) != originalContent {
			t.Fatalf("live file altered! got=%q err=%v", got, readErr)
		}
		if _, statErr := os.Stat(inUseSbx.ConfigPath); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("TargetConfigPath must not be created when TargetDataDir check fails")
		}
	})

	t.Run("existing TargetConfigPath preserved intact", func(t *testing.T) {
		t.Parallel()
		inUseSbx := testkit.NewSandbox(t)
		originalConfig := `{"live":true}`
		if err := os.WriteFile(inUseSbx.ConfigPath, []byte(originalConfig), 0o644); err != nil {
			t.Fatal(err)
		}

		_, err := Restore(context.Background(), RestoreOptions{
			ArchivePath:      archivePath,
			TargetDataDir:    inUseSbx.DataDir,
			TargetConfigPath: inUseSbx.ConfigPath,
		})
		if !errors.Is(err, ErrTargetNotEmpty) {
			t.Fatalf("expected ErrTargetNotEmpty, got %v", err)
		}
		got, readErr := os.ReadFile(inUseSbx.ConfigPath)
		if readErr != nil || string(got) != originalConfig {
			t.Fatalf("live config altered! got=%q err=%v", got, readErr)
		}
		entries, _ := os.ReadDir(inUseSbx.DataDir)
		if len(entries) != 0 {
			t.Fatalf("TargetDataDir must remain empty when TargetConfigPath exists")
		}
	})
}

func buildCustomZIP(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func mutateZIPEntry(t *testing.T, rawZip []byte, targetName string, replacement []byte) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string][]byte, len(zr.File))
	for _, zf := range zr.File {
		if zf.Name == targetName {
			out[zf.Name] = replacement
			continue
		}
		rc, openErr := zf.Open()
		if openErr != nil {
			t.Fatal(openErr)
		}
		data, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		out[zf.Name] = data
	}
	return buildCustomZIP(t, out)
}

func addZIPEntry(t *testing.T, rawZip []byte, extraName string, payload []byte) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string][]byte, len(zr.File)+1)
	for _, zf := range zr.File {
		rc, openErr := zf.Open()
		if openErr != nil {
			t.Fatal(openErr)
		}
		data, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		out[zf.Name] = data
	}
	out[extraName] = payload
	_ = jsonio.BackupSuffix
	return buildCustomZIP(t, out)
}

func assertDirEmptyAndNoFile(t *testing.T, dataDir, configPath string) {
	t.Helper()
	if entries, err := os.ReadDir(dataDir); err == nil && len(entries) != 0 {
		t.Fatalf("expected TargetDataDir empty after rejected restore, got %d entries", len(entries))
	}
	if configPath != "" {
		if _, err := os.Stat(configPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected TargetConfigPath absent after rejected restore")
		}
	}
}

// TestCreateSnapshotConsistencyPreventsTornUsageAndTasks 验证 SnapshotCoordinator 防止在线备份在
// channel_usage.json 与 image_tasks.json 之间发生跨文件撕裂快照（杜绝「1 条成功图片任务、0 条用量」）。
func TestCreateSnapshotConsistencyPreventsTornUsageAndTasks(t *testing.T) {
	writePair := func(t *testing.T, dataDir string, count int) {
		t.Helper()
		usageRows := make([]map[string]any, 0, count)
		taskRows := make([]map[string]any, 0, count)
		for i := 1; i <= count; i++ {
			usageRows = append(usageRows, map[string]any{
				"id":         fmt.Sprintf("u-%d", i),
				"ts":         1734825600 + i,
				"trace_id":   fmt.Sprintf("tr-%d", i),
				"channel":    "chatgpt",
				"account_id": "acc-1",
				"action":     "image",
				"result":     "success",
				"cost":       map[string]any{"quota": 1},
			})
			taskRows = append(taskRows, map[string]any{
				"id":       fmt.Sprintf("task-%d", i),
				"owner_id": "key-1",
				"status":   "succeeded",
				"model":    "gpt-image-1",
			})
		}
		if err := jsonio.WriteJSON(context.Background(), filepath.Join(dataDir, "channel_usage.json"), usageRows); err != nil {
			t.Fatal(err)
		}
		if err := jsonio.WriteJSON(context.Background(), filepath.Join(dataDir, "image_tasks.json"), map[string]any{"tasks": taskRows}); err != nil {
			t.Fatal(err)
		}
	}

	readRestoredCounts := func(t *testing.T, archivePath string) (usageCount, taskCount int) {
		t.Helper()
		dst := testkit.NewSandbox(t)
		if _, err := Restore(context.Background(), RestoreOptions{
			ArchivePath:      archivePath,
			TargetDataDir:    dst.DataDir,
			TargetConfigPath: dst.ConfigPath,
		}); err != nil {
			t.Fatalf("Restore failed: %v", err)
		}
		var usageRows []map[string]any
		if _, err := jsonio.ReadJSON(filepath.Join(dst.DataDir, "channel_usage.json"), &usageRows); err != nil {
			t.Fatalf("read restored usage: %v", err)
		}
		var taskDoc struct {
			Tasks []map[string]any `json:"tasks"`
		}
		if _, err := jsonio.ReadJSON(filepath.Join(dst.DataDir, "image_tasks.json"), &taskDoc); err != nil {
			t.Fatalf("read restored tasks: %v", err)
		}
		return len(usageRows), len(taskDoc.Tasks)
	}

	t.Run("backup waits for in-flight settlement across usage and tasks", func(t *testing.T) {
		sbx := testkit.NewSandbox(t)
		writePair(t, sbx.DataDir, 0)
		coord := NewSnapshotCoordinator()

		usageWritten := make(chan struct{})
		releaseSettlement := make(chan struct{})
		settlementDone := make(chan error, 1)

		go func() {
			settlementDone <- coord.RunUnderBusinessWrite(func() error {
				// 第一步：先写 channel_usage.json（1 条用量），此时 image_tasks.json 仍是 0 条任务。
				usageRows := []map[string]any{{
					"id":         "u-1",
					"ts":         1734825601,
					"trace_id":   "tr-1",
					"channel":    "chatgpt",
					"account_id": "acc-1",
					"action":     "image",
					"result":     "success",
					"cost":       map[string]any{"quota": 1},
				}}
				if err := jsonio.WriteJSON(context.Background(), filepath.Join(sbx.DataDir, "channel_usage.json"), usageRows); err != nil {
					return err
				}
				close(usageWritten)
				<-releaseSettlement
				// 第二步：再写 image_tasks.json（1 条成功任务），完成跨文件结算。
				return jsonio.WriteJSON(context.Background(), filepath.Join(sbx.DataDir, "image_tasks.json"), map[string]any{
					"tasks": []map[string]any{{"id": "task-1", "owner_id": "key-1", "status": "succeeded"}},
				})
			})
		}()

		<-usageWritten

		type createOut struct {
			summary BackupSummary
			err     error
		}
		backupCh := make(chan createOut, 1)
		go func() {
			s, err := Create(context.Background(), CreateOptions{
				BackupDir:   sbx.BackupDir,
				DataDir:     sbx.DataDir,
				Coordinator: coord,
			})
			backupCh <- createOut{summary: s, err: err}
		}()

		// 在结算未释放读锁前，Create 必须保持阻塞，绝不抢读半成品状态。
		select {
		case out := <-backupCh:
			t.Fatalf("Create finished before in-flight settlement released lock: summary=%+v err=%v", out.summary, out.err)
		case <-time.After(60 * time.Millisecond):
		}

		close(releaseSettlement)
		if err := <-settlementDone; err != nil {
			t.Fatalf("settlement failed: %v", err)
		}
		out := <-backupCh
		if out.err != nil {
			t.Fatalf("Create failed: %v", out.err)
		}

		uCnt, tCnt := readRestoredCounts(t, filepath.Join(sbx.BackupDir, out.summary.FileName))
		if uCnt != 1 || tCnt != 1 {
			t.Fatalf("torn snapshot detected: usage=%d tasks=%d, want 1/1", uCnt, tCnt)
		}
	})

	t.Run("settlement between reading usage and reading tasks is serialized by snapshot lock", func(t *testing.T) {
		sbx := testkit.NewSandbox(t)
		writePair(t, sbx.DataDir, 0)
		coord := NewSnapshotCoordinator()

		usageStaged := make(chan struct{})
		settlementStarted := make(chan struct{})
		settlementDone := make(chan error, 1)

		prevHook := onFileStagedHook
		onFileStagedHook = func(archiveName string) {
			if archiveName == "data/channel_usage.json" {
				close(usageStaged)
				// 给并发结算 goroutine 充分时间尝试抢入写入 image_tasks.json。
				<-settlementStarted
				time.Sleep(40 * time.Millisecond)
			}
		}
		defer func() { onFileStagedHook = prevHook }()

		go func() {
			<-usageStaged
			close(settlementStarted)
			// 结算必须在 coord 独占快照锁释放后才能进入写盘，避免产生「1 条任务、0 条用量」。
			settlementDone <- coord.RunUnderBusinessWrite(func() error {
				if err := jsonio.WriteJSON(context.Background(), filepath.Join(sbx.DataDir, "channel_usage.json"), []map[string]any{{
					"id": "u-1", "ts": 1734825601, "trace_id": "tr-1", "channel": "chatgpt", "account_id": "acc-1", "action": "image", "result": "success",
				}}); err != nil {
					return err
				}
				return jsonio.WriteJSON(context.Background(), filepath.Join(sbx.DataDir, "image_tasks.json"), map[string]any{
					"tasks": []map[string]any{{"id": "task-1", "owner_id": "key-1", "status": "succeeded"}},
				})
			})
		}()

		summary, err := Create(context.Background(), CreateOptions{
			BackupDir:    sbx.BackupDir,
			DataDir:      sbx.DataDir,
			SnapshotLock: coord.SnapshotLocker(),
		})
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		if err := <-settlementDone; err != nil {
			t.Fatalf("settlement failed: %v", err)
		}

		// 备份中必须严格冻结为 0/0（绝不允许 0 条用量 + 1 条任务）。
		uCnt, tCnt := readRestoredCounts(t, filepath.Join(sbx.BackupDir, summary.FileName))
		if uCnt != 0 || tCnt != 0 {
			t.Fatalf("torn snapshot detected between usage and tasks: usage=%d tasks=%d, want 0/0", uCnt, tCnt)
		}
	})

	t.Run("concurrent settlements and repeated backups maintain strict consistency", func(t *testing.T) {
		sbx := testkit.NewSandbox(t)
		writePair(t, sbx.DataDir, 0)
		coord := NewSnapshotCoordinator()

		var writerMu sync.Mutex
		settledCount := 0
		stopWriters := make(chan struct{})
		var writerWG sync.WaitGroup
		writerErrCh := make(chan error, 1)

		writerWG.Add(1)
		go func() {
			defer writerWG.Done()
			for i := 1; i <= 15; i++ {
				select {
				case <-stopWriters:
					return
				default:
				}
				err := coord.RunUnderBusinessWrite(func() error {
					writerMu.Lock()
					defer writerMu.Unlock()
					settledCount++
					n := settledCount
					imgPath := filepath.Join(sbx.DataDir, "images", "2026", "12", fmt.Sprintf("img-%02d.png", n))
					if err := os.MkdirAll(filepath.Dir(imgPath), 0o755); err != nil {
						return err
					}
					if err := os.WriteFile(imgPath, []byte(fmt.Sprintf("PNG-PAYLOAD-%02d", n)), 0o644); err != nil {
						return err
					}
					usageRows := make([]map[string]any, 0, n)
					taskRows := make([]map[string]any, 0, n)
					for k := 1; k <= n; k++ {
						usageRows = append(usageRows, map[string]any{
							"id": fmt.Sprintf("u-%d", k), "ts": 1734825600 + k, "trace_id": fmt.Sprintf("tr-%d", k),
							"channel": "chatgpt", "account_id": "acc-1", "action": "image", "result": "success",
						})
						taskRows = append(taskRows, map[string]any{
							"id": fmt.Sprintf("task-%d", k), "owner_id": "key-1", "status": "succeeded",
						})
					}
					if err := jsonio.WriteJSON(context.Background(), filepath.Join(sbx.DataDir, "channel_usage.json"), usageRows); err != nil {
						return err
					}
					return jsonio.WriteJSON(context.Background(), filepath.Join(sbx.DataDir, "image_tasks.json"), map[string]any{"tasks": taskRows})
				})
				if err != nil {
					select {
					case writerErrCh <- err:
					default:
					}
					return
				}
				time.Sleep(2 * time.Millisecond)
			}
		}()

		for b := 0; b < 6; b++ {
			summary, err := Create(context.Background(), CreateOptions{
				BackupDir:   sbx.BackupDir,
				DataDir:     sbx.DataDir,
				Coordinator: coord,
				Now:         time.Date(2026, 12, 23, 6, 0, b, 0, time.UTC),
			})
			if err != nil {
				close(stopWriters)
				writerWG.Wait()
				t.Fatalf("Create #%d failed: %v", b, err)
			}
			dst := testkit.NewSandbox(t)
			if _, err := Restore(context.Background(), RestoreOptions{
				ArchivePath:      filepath.Join(sbx.BackupDir, summary.FileName),
				TargetDataDir:    dst.DataDir,
				TargetConfigPath: dst.ConfigPath,
			}); err != nil {
				close(stopWriters)
				writerWG.Wait()
				t.Fatalf("Restore #%d failed: %v", b, err)
			}
			var usageRows []map[string]any
			if _, err := jsonio.ReadJSON(filepath.Join(dst.DataDir, "channel_usage.json"), &usageRows); err != nil {
				t.Fatal(err)
			}
			var taskDoc struct {
				Tasks []map[string]any `json:"tasks"`
			}
			if _, err := jsonio.ReadJSON(filepath.Join(dst.DataDir, "image_tasks.json"), &taskDoc); err != nil {
				t.Fatal(err)
			}
			imgDir := filepath.Join(dst.DataDir, "images", "2026", "12")
			imgEntries, _ := os.ReadDir(imgDir)
			if len(usageRows) != len(taskDoc.Tasks) || len(usageRows) != len(imgEntries) {
				close(stopWriters)
				writerWG.Wait()
				t.Fatalf("backup #%d inconsistent: usage=%d tasks=%d images=%d", b, len(usageRows), len(taskDoc.Tasks), len(imgEntries))
			}
		}

		writerWG.Wait()
		select {
		case err := <-writerErrCh:
			t.Fatalf("writer failed: %v", err)
		default:
		}
	})
}

// TestCreateEnforcesSharedLimitsAndStreamsRoundTrip 验证 Create 与 Restore 严格共用同一套 Limits：
// 超限数据在 Create 阶段即明确拒绝且不遗留临时文件，正常流式生成的归档可被 List 与 Restore 完整校验恢复。
func TestCreateEnforcesSharedLimitsAndStreamsRoundTrip(t *testing.T) {
	t.Parallel()

	assertNoTempArtifacts := func(t *testing.T, backupDir string) {
		t.Helper()
		entries, err := os.ReadDir(backupDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return
			}
			t.Fatal(err)
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasSuffix(name, ".tmp") || strings.Contains(name, ".jovemage-backup-stage-") {
				t.Fatalf("leftover temporary backup artifact: %s", name)
			}
		}
	}

	t.Run("reject single entry exceeding MaxEntryBytes at Create", func(t *testing.T) {
		t.Parallel()
		sbx := testkit.NewSandbox(t)
		imgPath := filepath.Join(sbx.DataDir, "images", "2026", "12", "oversize.png")
		if err := os.MkdirAll(filepath.Dir(imgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(imgPath, bytes.Repeat([]byte("A"), 2048), 0o644); err != nil {
			t.Fatal(err)
		}

		_, err := Create(context.Background(), CreateOptions{
			BackupDir: sbx.BackupDir,
			DataDir:   sbx.DataDir,
			Limits: Limits{
				MaxEntryBytes: 1024,
				MaxTotalBytes: 8192,
			},
		})
		if !errors.Is(err, ErrArchiveSecurity) {
			t.Fatalf("expected ErrArchiveSecurity, got %v", err)
		}
		assertNoTempArtifacts(t, sbx.BackupDir)
		if listed, listErr := List(sbx.BackupDir); listErr != nil || len(listed) != 0 {
			t.Fatalf("oversized Create must not emit any archive: listed=%+v err=%v", listed, listErr)
		}
	})

	t.Run("reject total bytes exceeding MaxTotalBytes at Create", func(t *testing.T) {
		t.Parallel()
		sbx := testkit.NewSandbox(t)
		for i := 0; i < 3; i++ {
			imgPath := filepath.Join(sbx.DataDir, "images", "2026", "12", fmt.Sprintf("chunk-%d.png", i))
			if err := os.MkdirAll(filepath.Dir(imgPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(imgPath, bytes.Repeat([]byte{byte('a' + i)}, 1024), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		_, err := Create(context.Background(), CreateOptions{
			BackupDir: sbx.BackupDir,
			DataDir:   sbx.DataDir,
			Limits: Limits{
				MaxEntryBytes: 2048,
				MaxTotalBytes: 2500,
			},
		})
		if !errors.Is(err, ErrArchiveSecurity) {
			t.Fatalf("expected ErrArchiveSecurity for total limit, got %v", err)
		}
		assertNoTempArtifacts(t, sbx.BackupDir)
	})

	t.Run("reject entry count exceeding MaxArchiveEntries at Create", func(t *testing.T) {
		t.Parallel()
		sbx := testkit.NewSandbox(t)
		for i := 0; i < 3; i++ {
			imgPath := filepath.Join(sbx.DataDir, "images", "2026", "12", fmt.Sprintf("f-%d.png", i))
			if err := os.MkdirAll(filepath.Dir(imgPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(imgPath, []byte("small"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		// 3 个业务文件 + 1 个 manifest.json = 4 个条目，超过 MaxArchiveEntries=3 时应在 Create 阶段拒绝。
		_, err := Create(context.Background(), CreateOptions{
			BackupDir: sbx.BackupDir,
			DataDir:   sbx.DataDir,
			Limits: Limits{
				MaxArchiveEntries: 3,
			},
		})
		if !errors.Is(err, ErrArchiveSecurity) {
			t.Fatalf("expected ErrArchiveSecurity for entry count limit, got %v", err)
		}
		assertNoTempArtifacts(t, sbx.BackupDir)
	})

	t.Run("reject manifest exceeding MaxManifestBytes at Create", func(t *testing.T) {
		t.Parallel()
		sbx := testkit.NewSandbox(t)
		if err := os.WriteFile(filepath.Join(sbx.DataDir, "accounts.json"), []byte(`[]`), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Create(context.Background(), CreateOptions{
			BackupDir: sbx.BackupDir,
			DataDir:   sbx.DataDir,
			Limits: Limits{
				MaxManifestBytes: 64,
			},
		})
		if !errors.Is(err, ErrArchiveSecurity) {
			t.Fatalf("expected ErrArchiveSecurity for manifest limit, got %v", err)
		}
		assertNoTempArtifacts(t, sbx.BackupDir)
	})

	t.Run("streaming multi-image archive round-trips through List and Restore", func(t *testing.T) {
		t.Parallel()
		sbx := testkit.NewSandbox(t)
		seedFullV2Fixture(t, sbx)

		expectedImages := map[string][]byte{}
		for i := 0; i < 4; i++ {
			rel := fmt.Sprintf("2026/12/23/stream-%d.bin", i)
			full := filepath.Join(sbx.DataDir, "images", filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			payload := bytes.Repeat([]byte{byte(i + 1), byte(255 - i), 0x5A, 0xA5}, 64*1024) // 256 KiB each
			if err := os.WriteFile(full, payload, 0o644); err != nil {
				t.Fatal(err)
			}
			expectedImages[rel] = payload
		}

		sharedLimits := Limits{
			MaxEntryBytes:     1 << 20,
			MaxTotalBytes:     4 << 20,
			MaxArchiveEntries: 100,
			MaxManifestBytes:  1 << 20,
		}
		summary, err := Create(context.Background(), CreateOptions{
			BackupDir:  sbx.BackupDir,
			DataDir:    sbx.DataDir,
			ConfigPath: sbx.ConfigPath,
			AppVersion: "2.1.0",
			Limits:     sharedLimits,
		})
		if err != nil {
			t.Fatalf("streaming Create failed: %v", err)
		}
		assertNoTempArtifacts(t, sbx.BackupDir)

		listed, err := List(sbx.BackupDir)
		if err != nil || len(listed) != 1 || listed[0].ID != summary.ID {
			t.Fatalf("List after streaming Create = %+v, err=%v", listed, err)
		}

		dst := testkit.NewSandbox(t)
		res, err := Restore(context.Background(), RestoreOptions{
			ArchivePath:      filepath.Join(sbx.BackupDir, summary.FileName),
			TargetDataDir:    dst.DataDir,
			TargetConfigPath: dst.ConfigPath,
			Limits:           sharedLimits,
		})
		if err != nil {
			t.Fatalf("Restore of streaming archive failed: %v", err)
		}
		if res.RestoredFiles != summary.FileCount {
			t.Fatalf("RestoredFiles = %d, want %d", res.RestoredFiles, summary.FileCount)
		}
		for rel, want := range expectedImages {
			got, readErr := os.ReadFile(filepath.Join(dst.DataDir, "images", filepath.FromSlash(rel)))
			if readErr != nil {
				t.Fatalf("missing restored image %s: %v", rel, readErr)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("restored image %s bytes mismatch", rel)
			}
		}
	})
}

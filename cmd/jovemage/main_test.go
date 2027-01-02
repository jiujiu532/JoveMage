package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestParseOptionsDefaults 验证无参数启动的默认值：单进程 CLI 默认 data-dir 为 "data"，
// backup-dir 为空串（交由 app.New 默认派生为 <data-dir>/backups），不启用任务 checkpoint，
// 也不注入任何候选 runner/provider。
func TestParseOptionsDefaults(t *testing.T) {
	opts, err := parseOptions(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.ConfigPath != "" {
		t.Fatalf("config path = %q, want empty", opts.ConfigPath)
	}
	if opts.DataDir != "data" {
		t.Fatalf("data dir = %q, want data", opts.DataDir)
	}
	if opts.BackupDir != "" {
		t.Fatalf("backup dir = %q, want empty", opts.BackupDir)
	}
	if opts.TaskCheckpointPath != "" {
		t.Fatalf("default task checkpoint path = %q, want empty", opts.TaskCheckpointPath)
	}
	if opts.TaskRunners != nil {
		t.Fatalf("default task runners must be nil, got %#v", opts.TaskRunners)
	}
	if opts.ImageService != nil || opts.ImageExecutor != nil || opts.ImageProviders != nil || opts.ProbeRefresher != nil || opts.ProbeFor != nil {
		t.Fatal("production CLI must not inject image/probe candidate adapters")
	}
}

// TestParseOptionsTaskCheckpointAndBackupDir 验证 -backup-dir 与 -task-checkpoint-path
// 旗标正确接线到 app.Options，且不影响其他参数。
func TestParseOptionsTaskCheckpointAndBackupDir(t *testing.T) {
	opts, err := parseOptions([]string{
		"-config", "tmp/config.json",
		"-data-dir", "tmp/data",
		"-backup-dir", "tmp/backups",
		"-task-checkpoint-path", "tmp/data/tasks.json",
		"-listen", "127.0.0.1:9000",
	})
	if err != nil {
		t.Fatal(err)
	}
	if opts.ConfigPath != "tmp/config.json" {
		t.Fatalf("config path = %q", opts.ConfigPath)
	}
	if opts.DataDir != "tmp/data" {
		t.Fatalf("data dir = %q", opts.DataDir)
	}
	if opts.BackupDir != "tmp/backups" {
		t.Fatalf("backup dir = %q", opts.BackupDir)
	}
	if opts.TaskCheckpointPath != "tmp/data/tasks.json" {
		t.Fatalf("task checkpoint path = %q", opts.TaskCheckpointPath)
	}
	if opts.Listen != "127.0.0.1:9000" {
		t.Fatalf("listen = %q", opts.Listen)
	}
}

// TestParseOptionsRejectsRemovedMigrationFlags 验证跨进程迁移旗标已彻底移除。
func TestParseOptionsRejectsRemovedMigrationFlags(t *testing.T) {
	for _, removedFlag := range [][]string{
		{"-owner-dir", "tmp/owners"},
		{"-stop-proof-dir", "tmp/stopped"},
		{"-lease-ttl-seconds", "30"},
	} {
		if _, err := parseOptions(removedFlag); err == nil {
			t.Fatalf("expected error for removed migration flag %v", removedFlag)
		}
	}
}

// TestDefaultWebRootResolutionAndExplicitEmpty 验证 B3 默认静态目录解析优先级：
// 1. web_dist 与 frontend/dist 并存时优先 web_dist（兼容容器 /app/web_dist 及发行包）；
// 2. 仅 frontend/dist 存在时自动选中 frontend/dist；
// 3. 仅旧 web-vue/dist 存在时不再作为默认入口，返回空串；
// 4. 显式 -web-root "" 可禁用静态托管，显式 -web-root web-vue/dist 可同二进制应急回退。
func TestDefaultWebRootResolutionAndExplicitEmpty(t *testing.T) {
	t.Run("empty_dir_returns_empty", func(t *testing.T) {
		tmp := t.TempDir()
		t.Chdir(tmp)
		if got := defaultWebRoot(); got != "" {
			t.Fatalf("defaultWebRoot() = %q, want empty", got)
		}
		opts, err := parseOptions(nil)
		if err != nil {
			t.Fatal(err)
		}
		if opts.WebRoot != "" {
			t.Fatalf("opts.WebRoot = %q, want empty", opts.WebRoot)
		}
	})

	t.Run("legacy_web_vue_dist_is_not_auto_selected", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.MkdirAll(filepath.Join(tmp, "web-vue", "dist"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(tmp)
		if got := defaultWebRoot(); got != "" {
			t.Fatalf("defaultWebRoot() = %q, want empty when only web-vue/dist exists", got)
		}
		opts, err := parseOptions([]string{"-web-root", "web-vue/dist"})
		if err != nil {
			t.Fatal(err)
		}
		if opts.WebRoot != "web-vue/dist" {
			t.Fatalf("explicit rollback web-root = %q, want web-vue/dist", opts.WebRoot)
		}
	})

	t.Run("frontend_dist_is_default_when_web_dist_absent", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.MkdirAll(filepath.Join(tmp, "frontend", "dist"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(tmp, "web-vue", "dist"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(tmp)
		if got := defaultWebRoot(); got != "frontend/dist" {
			t.Fatalf("defaultWebRoot() = %q, want frontend/dist", got)
		}
		opts, err := parseOptions(nil)
		if err != nil {
			t.Fatal(err)
		}
		if opts.WebRoot != "frontend/dist" {
			t.Fatalf("opts.WebRoot = %q, want frontend/dist", opts.WebRoot)
		}
		optsEmpty, err := parseOptions([]string{"-web-root", ""})
		if err != nil {
			t.Fatal(err)
		}
		if optsEmpty.WebRoot != "" {
			t.Fatalf("explicit empty web-root = %q, want empty", optsEmpty.WebRoot)
		}
	})

	t.Run("web_dist_takes_precedence_over_frontend_dist", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.MkdirAll(filepath.Join(tmp, "web_dist"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(tmp, "frontend", "dist"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(tmp)
		if got := defaultWebRoot(); got != "web_dist" {
			t.Fatalf("defaultWebRoot() = %q, want web_dist", got)
		}
		opts, err := parseOptions(nil)
		if err != nil {
			t.Fatal(err)
		}
		if opts.WebRoot != "web_dist" {
			t.Fatalf("opts.WebRoot = %q, want web_dist", opts.WebRoot)
		}
		optsEmpty, err := parseOptions([]string{"-web-root", ""})
		if err != nil {
			t.Fatal(err)
		}
		if optsEmpty.WebRoot != "" {
			t.Fatalf("explicit empty web-root = %q, want empty", optsEmpty.WebRoot)
		}
	})

	t.Run("regular_files_are_skipped_by_is_dir_check", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.WriteFile(filepath.Join(tmp, "web_dist"), []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(tmp, "frontend", "dist"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(tmp)
		if got := defaultWebRoot(); got != "frontend/dist" {
			t.Fatalf("defaultWebRoot() with regular file web_dist = %q, want frontend/dist", got)
		}

		tmp2 := t.TempDir()
		if err := os.MkdirAll(filepath.Join(tmp2, "frontend"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp2, "frontend", "dist"), []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(tmp2)
		if got := defaultWebRoot(); got != "" {
			t.Fatalf("defaultWebRoot() with regular file frontend/dist = %q, want empty", got)
		}
	})
}

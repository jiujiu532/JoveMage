package main

import (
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

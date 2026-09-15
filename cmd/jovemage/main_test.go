package main

import (
	"testing"
	"time"
)

// TestParseOptionsDefaults 验证无参数启动的默认值：Python owner/flag-off 行为由
// app 组合根保持。CLI 默认不启用任务 checkpoint，也不注入任何 runner/provider。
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
	if opts.TaskCheckpointPath != "" {
		t.Fatalf("default task checkpoint path = %q, want empty", opts.TaskCheckpointPath)
	}
	if opts.LeaseTTL != 0 {
		t.Fatalf("default lease ttl = %v, want 0", opts.LeaseTTL)
	}
	if opts.TaskRunners != nil {
		t.Fatalf("default task runners must be nil, got %#v", opts.TaskRunners)
	}
	if opts.ImageTasks != nil || opts.ImageProvider != nil || opts.ProbeRefresher != nil || opts.ProbeFor != nil {
		t.Fatal("production CLI must not inject image/probe candidate adapters")
	}
	if opts.Search != nil || opts.ChatProvider != nil {
		t.Fatal("production CLI must not inject search or chat providers")
	}
}

// TestParseOptionsTaskCheckpointPath 验证 -task-checkpoint-path 旗标接线到
// app.Options.TaskCheckpointPath，且不影响既有旗标。空值不从 data-dir 猜测。
func TestParseOptionsTaskCheckpointPath(t *testing.T) {
	opts, err := parseOptions([]string{
		"-data-dir", "tmp/data",
		"-task-checkpoint-path", "tmp/data/tasks.json",
		"-lease-ttl-seconds", "30",
		"-listen", "127.0.0.1:9000",
	})
	if err != nil {
		t.Fatal(err)
	}
	if opts.DataDir != "tmp/data" {
		t.Fatalf("data dir = %q", opts.DataDir)
	}
	if opts.TaskCheckpointPath != "tmp/data/tasks.json" {
		t.Fatalf("task checkpoint path = %q", opts.TaskCheckpointPath)
	}
	if opts.LeaseTTL != 30*time.Second {
		t.Fatalf("lease ttl = %v", opts.LeaseTTL)
	}
	if opts.Listen != "127.0.0.1:9000" {
		t.Fatalf("listen = %q", opts.Listen)
	}
}

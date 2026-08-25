package media

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCountFilesCountsRegularFilesAndSizes(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "2026", "08"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite := func(rel string, size int) {
		t.Helper()
		payload := make([]byte, size)
		for i := range payload {
			payload[i] = 1
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("a.png", 10)
	mustWrite("2026/b.mp4", 20)
	mustWrite("2026/08/c.mp3", 30)

	count, size := CountFiles(dir)
	if count != 3 {
		t.Fatalf("count = %d, want 3", count)
	}
	if size != 60 {
		t.Fatalf("size = %d, want 60", size)
	}
}

func TestCountFilesEmptyAndMissingRoot(t *testing.T) {
	dir := t.TempDir()
	if count, size := CountFiles(dir); count != 0 || size != 0 {
		t.Fatalf("empty dir => count=%d size=%d", count, size)
	}
	if count, size := CountFiles(filepath.Join(dir, "missing")); count != 0 || size != 0 {
		t.Fatalf("missing dir => count=%d size=%d", count, size)
	}
	if count, size := CountFiles(""); count != 0 || size != 0 {
		t.Fatalf("empty root => count=%d size=%d", count, size)
	}
}

func TestMeasureDiskUsageExistingDir(t *testing.T) {
	usage := MeasureDiskUsage(t.TempDir())
	// 任何真实文件系统下 total 都应大于 0；free/used 之和不应超过 total。
	if usage.Total == 0 {
		t.Fatalf("total = 0 for an existing directory")
	}
	if usage.Used+usage.Free > usage.Total {
		t.Fatalf("used+free (%d) > total (%d)", usage.Used, usage.Free)
	}
}

func TestMeasureDiskUsageMissingPath(t *testing.T) {
	usage := MeasureDiskUsage(filepath.Join(t.TempDir(), "not-exist"))
	// 路径不存在时为明确 fallback：全零，不 panic。
	if usage.Total != 0 || usage.Used != 0 || usage.Free != 0 {
		t.Fatalf("missing path => %+v", usage)
	}
	if usage := MeasureDiskUsage(""); usage.Total != 0 || usage.Used != 0 || usage.Free != 0 {
		t.Fatalf("empty path => %+v", usage)
	}
}

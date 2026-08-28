package control

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fixedNow() func() time.Time {
	return func() time.Time { return time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC) }
}

// writeProofMarker 在 dir 下写一个指定参数的停止证明 marker（测试辅助）。
func writeProofMarker(t *testing.T, dir, domain, stoppedAt string, ttlSeconds int64) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := StopProofMarker{
		SchemaVersion: StopProofSchemaVersion,
		Domain:        domain,
		StoppedAt:     stoppedAt,
		TTLSeconds:    ttlSeconds,
	}
	raw, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, domain+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFileStopProofValidMarker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	proof := NewFileStopProof(dir)
	proof.SetNow(fixedNow())
	writeProofMarker(t, dir, DomainSettings, "2026-08-28T11:00:00Z", 3600)
	result := proof.Check(DomainSettings)
	if !result.OK() || result.Status != StopProofValid {
		t.Fatalf("valid marker = %#v", result)
	}
}

func TestFileStopProofMissingMarkerFailClosed(t *testing.T) {
	t.Parallel()
	proof := NewFileStopProof(t.TempDir())
	proof.SetNow(fixedNow())
	result := proof.Check(DomainSettings)
	if result.OK() {
		t.Fatalf("missing marker must fail closed: %#v", result)
	}
	if result.Status != StopProofMissing {
		t.Fatalf("missing marker status = %q, want missing", result.Status)
	}
}

func TestFileStopProofMissingDirFailClosed(t *testing.T) {
	t.Parallel()
	proof := NewFileStopProof("")
	proof.SetNow(fixedNow())
	result := proof.Check(DomainSettings)
	if result.OK() || result.Status != StopProofMissing {
		t.Fatalf("empty dir must fail closed as missing: %#v", result)
	}
}

func TestFileStopProofCorruptMarkerFailClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, DomainSettings+".json"), []byte("{ not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	proof := NewFileStopProof(dir)
	proof.SetNow(fixedNow())
	result := proof.Check(DomainSettings)
	if result.OK() || result.Status != StopProofInvalid {
		t.Fatalf("corrupt marker = %#v", result)
	}
}

func TestFileStopProofUnsupportedSchemaFailClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeProofMarker(t, dir, DomainSettings, "2026-08-28T11:00:00Z", 3600)
	// 覆盖为不支持的 schema_version。
	raw, err := os.ReadFile(filepath.Join(dir, DomainSettings+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var marker StopProofMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatal(err)
	}
	marker.SchemaVersion = 99
	updated, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, DomainSettings+".json"), updated, 0o644); err != nil {
		t.Fatal(err)
	}
	proof := NewFileStopProof(dir)
	proof.SetNow(fixedNow())
	result := proof.Check(DomainSettings)
	if result.OK() || result.Status != StopProofInvalid {
		t.Fatalf("unsupported schema = %#v", result)
	}
}

func TestFileStopProofDomainMismatchFailClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// marker 内容 domain=accounts，但按 settings.json 文件名放置 → 域名不匹配。
	writeProofMarker(t, dir, DomainAccounts, "2026-08-28T11:00:00Z", 3600)
	raw, err := os.ReadFile(filepath.Join(dir, DomainAccounts+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, DomainSettings+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	proof := NewFileStopProof(dir)
	proof.SetNow(fixedNow())
	result := proof.Check(DomainSettings)
	if result.OK() || result.Status != StopProofInvalid {
		t.Fatalf("domain mismatch must fail closed: %#v", result)
	}
}

func TestFileStopProofInvalidStoppedAtFailClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeProofMarker(t, dir, DomainSettings, "not-a-time", 3600)
	proof := NewFileStopProof(dir)
	proof.SetNow(fixedNow())
	result := proof.Check(DomainSettings)
	if result.OK() || result.Status != StopProofInvalid {
		t.Fatalf("invalid stopped_at = %#v", result)
	}
}

func TestFileStopProofFutureStoppedAtFailClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeProofMarker(t, dir, DomainSettings, "2026-08-28T13:00:00Z", 3600)
	proof := NewFileStopProof(dir)
	proof.SetNow(fixedNow()) // now = 12:00Z
	result := proof.Check(DomainSettings)
	if result.OK() || result.Status != StopProofInvalid {
		t.Fatalf("future stopped_at must fail closed: %#v", result)
	}
}

func TestFileStopProofNonPositiveTTLFailClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeProofMarker(t, dir, DomainSettings, "2026-08-28T11:00:00Z", 0)
	proof := NewFileStopProof(dir)
	proof.SetNow(fixedNow())
	result := proof.Check(DomainSettings)
	if result.OK() || result.Status != StopProofInvalid {
		t.Fatalf("zero ttl = %#v", result)
	}
}

func TestFileStopProofExpiredFailClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// stopped_at = 10:00Z，ttl=1h，now=12:00Z → 过期 1h。
	writeProofMarker(t, dir, DomainSettings, "2026-08-28T10:00:00Z", 3600)
	proof := NewFileStopProof(dir)
	proof.SetNow(fixedNow())
	result := proof.Check(DomainSettings)
	if result.OK() {
		t.Fatalf("expired marker must fail closed: %#v", result)
	}
	if result.Status != StopProofExpired {
		t.Fatalf("expired marker status = %q, want expired", result.Status)
	}
}

func TestFileStopProofBoundaryNotExpired(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// now - stopped_at 恰好等于 TTL 视为仍有效（边界不误判过期）。
	writeProofMarker(t, dir, DomainSettings, "2026-08-28T11:00:00Z", 3600)
	proof := NewFileStopProof(dir)
	proof.SetNow(fixedNow()) // now = 12:00Z，差值正好 1h == ttl
	result := proof.Check(DomainSettings)
	if !result.OK() {
		t.Fatalf("boundary marker should be valid: %#v", result)
	}
}

func TestFileStopProofEmptyDomainFailClosed(t *testing.T) {
	t.Parallel()
	proof := NewFileStopProof(t.TempDir())
	proof.SetNow(fixedNow())
	result := proof.Check("   ")
	if result.OK() || result.Status != StopProofInvalid {
		t.Fatalf("empty domain = %#v", result)
	}
}

func TestFileStopProofMarkerPathIsDirectoryFailClosed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 把 marker 位置占成一个目录 → 读取失败 fail-closed。
	if err := os.MkdirAll(filepath.Join(dir, DomainSettings+".json"), 0o755); err != nil {
		t.Fatal(err)
	}
	proof := NewFileStopProof(dir)
	proof.SetNow(fixedNow())
	result := proof.Check(DomainSettings)
	if result.OK() || result.Status != StopProofInvalid {
		t.Fatalf("directory marker = %#v", result)
	}
}

func TestFileStopProofSetNowNilRestoresDefault(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	proof := NewFileStopProof(dir)
	proof.SetNow(nil) // 恢复 time.Now
	writeProofMarker(t, dir, DomainSettings, time.Now().UTC().Format(time.RFC3339), 3600)
	if result := proof.Check(DomainSettings); !result.OK() {
		t.Fatalf("marker written at real now must be valid: %#v", result)
	}
}

func TestFileStopProofNilReceiver(t *testing.T) {
	t.Parallel()
	var proof *FileStopProof
	if got := proof.Dir(); got != "" {
		t.Fatalf("nil Dir = %q", got)
	}
	if got := proof.Path(DomainSettings); got != "" {
		t.Fatalf("nil Path = %q", got)
	}
	result := proof.Check(DomainSettings)
	if result.OK() || result.Status != StopProofMissing {
		t.Fatalf("nil receiver = %#v", result)
	}
}

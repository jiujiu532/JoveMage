package logs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
)

// newLogsDomain 构造写向 TempDir 的 LogsDomain；initial 非空时先写入 logs.jsonl
// 原样内容（不规范化），并生成 `.bak` 恢复副本。
func newLogsDomain(t *testing.T, initial string) (*LogsDomain, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "logs.jsonl")
	if initial != "" {
		if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".bak", []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return NewLogsDomain(path), path
}

// mustReadBytes 读取文件原始字节；期望存在。
func mustReadBytes(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func u64p(v uint64) *uint64 { return &v }

func TestDeleteSuccessRemovesMatchingLinesAndPreservesRaw(t *testing.T) {
	t.Parallel()
	initial := "{\"id\":\"a\",\"time\":\"2026-08-28 10:00:00\",\"type\":\"call\"}\n" +
		"{\"id\":\"b\",\"time\":\"2026-08-28 11:00:00\",\"type\":\"call\"}\n" +
		"{\"id\":\"c\",\"time\":\"2026-08-28 12:00:00\",\"type\":\"call\"}\n"
	domain, path := newLogsDomain(t, initial)

	result, err := domain.Delete(context.Background(), []string{"b", "a"}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 2 {
		t.Fatalf("removed = %d", result.Removed)
	}
	if result.Generation != 1 || result.CurrentGeneration != 1 || result.PreviousGeneration != 0 {
		t.Fatalf("generation = %+v", result)
	}
	if result.Idempotent || result.Degraded {
		t.Fatalf("result flags = %+v", result)
	}
	if got := domain.Generation(); got != 1 {
		t.Fatalf("domain generation = %d", got)
	}
	got := mustReadBytes(t, path)
	if string(got) != "{\"id\":\"c\",\"time\":\"2026-08-28 12:00:00\",\"type\":\"call\"}\n" {
		t.Fatalf("persisted content = %q", got)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
	// 单进程模式不再生成任何 sidecar 文件。
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != "logs.jsonl" && entry.Name() != "logs.jsonl.bak" {
			t.Fatalf("unexpected sidecar file generated: %s", entry.Name())
		}
	}
}

// TestDeletePreservesRawLineBytesExceptRemoved 验证只删除命中的完整行，其余字节
// （坏行、空行、CRLF、尾部半行、unknown 字段、大整数）原样保留，绝不重排或重序列化。
func TestDeletePreservesRawLineBytesExceptRemoved(t *testing.T) {
	t.Parallel()
	initial := "{\"id\":\"keep\",\"type\":\"call\",\"unknown\":\"值\",\"big\":9007199254740993}\r\n" +
		"not-json-line\n" +
		"{\"id\":\"drop\",\"type\":\"call\"}\n" +
		"\n" +
		"{\"id\":\"tail\",\"type\":\"call\"}"
	domain, path := newLogsDomain(t, initial)

	result, err := domain.Delete(context.Background(), []string{"drop"}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 1 {
		t.Fatalf("removed = %d", result.Removed)
	}
	want := "{\"id\":\"keep\",\"type\":\"call\",\"unknown\":\"值\",\"big\":9007199254740993}\r\n" +
		"not-json-line\n" +
		"\n" +
		"{\"id\":\"tail\",\"type\":\"call\"}"
	got := mustReadBytes(t, path)
	if string(got) != want {
		t.Fatalf("raw preservation failed:\n got %q\nwant %q", got, want)
	}
	if bak := mustReadBytes(t, path+".bak"); string(bak) != want {
		t.Fatalf("backup content = %q", bak)
	}
}

// TestDeleteByLegacyID 验证缺失显式 id 的行通过只读 reader 派生的 legacy id 也能被删除。
func TestDeleteByLegacyID(t *testing.T) {
	t.Parallel()
	initial := "{\"id\":\"a\",\"type\":\"call\"}\n" +
		"{\"time\":\"2026-08-28 11:00:00\",\"type\":\"call\"}\n"
	domain, path := newLogsDomain(t, initial)

	items, present := storage.ReadJSONLLogs(path)
	if !present || len(items) != 2 {
		t.Fatalf("read items = %#v present=%v", items, present)
	}
	legacyID, _ := items[1]["id"].(string)
	if legacyID == "" {
		t.Fatal("legacy id missing")
	}
	result, err := domain.Delete(context.Background(), []string{legacyID}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 1 {
		t.Fatalf("removed = %d", result.Removed)
	}
	got := mustReadBytes(t, path)
	if string(got) != "{\"id\":\"a\",\"type\":\"call\"}\n" {
		t.Fatalf("persisted content = %q", got)
	}
}

func TestDeleteNoopCasesDoNotWriteOrAdvanceGeneration(t *testing.T) {
	t.Parallel()
	domain, path := newLogsDomain(t, "{\"id\":\"a\"}\n")
	result, err := domain.Delete(context.Background(), nil, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 0 || result.Generation != 0 {
		t.Fatalf("empty ids result = %+v", result)
	}

	// 文件缺失：no-op，不创建文件。
	missingPath := filepath.Join(t.TempDir(), "logs.jsonl")
	missing := NewLogsDomain(missingPath)
	result, err = missing.Delete(context.Background(), []string{"x"}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 0 {
		t.Fatalf("missing file result = %+v", result)
	}
	if _, statErr := os.Stat(missingPath); !os.IsNotExist(statErr) {
		t.Fatal("missing-file no-op must not create logs.jsonl")
	}

	// 无匹配 id：文件存在但没有任何行命中，不写盘、不推进 generation。
	before := mustReadBytes(t, path)
	result, err = domain.Delete(context.Background(), []string{"does-not-exist"}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Removed != 0 || result.Generation != 0 {
		t.Fatalf("no-match result = %+v", result)
	}
	after := mustReadBytes(t, path)
	if string(before) != string(after) {
		t.Fatal("no-match no-op must not rewrite the file")
	}
}

func TestDeleteGenerationConflict(t *testing.T) {
	t.Parallel()
	domain, _ := newLogsDomain(t, "{\"id\":\"a\"}\n")
	if _, err := domain.Delete(context.Background(), []string{"a"}, WriteMeta{}, Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	_, err := domain.Delete(context.Background(), []string{"a"}, WriteMeta{ExpectedGeneration: u64p(0)}, Actor{ID: "admin"})
	var conflict *LogsGenerationConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("expected generation conflict, got %T: %v", err, err)
	}
	if conflict.Expected != 0 || conflict.Current != 1 {
		t.Fatalf("conflict = %+v", conflict)
	}
}

func TestDeleteIdempotentReplayAndConflict(t *testing.T) {
	t.Parallel()
	domain, path := newLogsDomain(t, "{\"id\":\"a\"}\n")
	body := WriteMeta{IdempotencyKey: "idem-logs"}
	first, err := domain.Delete(context.Background(), []string{"a"}, body, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Removed != 1 || first.Idempotent {
		t.Fatalf("first = %+v", first)
	}
	before := mustReadBytes(t, path)
	replay, err := domain.Delete(context.Background(), []string{"a"}, body, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !replay.Idempotent || replay.Removed != 1 || replay.Generation != first.Generation {
		t.Fatalf("replay = %+v", replay)
	}
	if replay.CurrentGeneration != 1 {
		t.Fatalf("replay current generation = %d", replay.CurrentGeneration)
	}
	after := mustReadBytes(t, path)
	if string(before) != string(after) {
		t.Fatal("replay must not rewrite the file")
	}

	_, err = domain.Delete(context.Background(), []string{"different"}, body, Actor{ID: "admin"})
	var idem *LogsIdempotencyConflictError
	if !errors.As(err, &idem) {
		t.Fatalf("expected idempotency conflict, got %T: %v", err, err)
	}
}

func TestDeleteEmptyPathOrNilDomainNotEnabled(t *testing.T) {
	t.Parallel()
	emptyPathDomain := NewLogsDomain("   ")
	_, err := emptyPathDomain.Delete(context.Background(), []string{"a"}, WriteMeta{}, Actor{ID: "admin"})
	var notEnabled *LogsWriteNotEnabledError
	if !errors.As(err, &notEnabled) {
		t.Fatalf("empty path expected write-not-enabled, got %T: %v", err, err)
	}

	var nilDomain *LogsDomain
	_, err = nilDomain.Delete(context.Background(), []string{"a"}, WriteMeta{}, Actor{ID: "admin"})
	if !errors.As(err, &notEnabled) {
		t.Fatalf("nil domain expected write-not-enabled, got %T: %v", err, err)
	}
}

func TestDeleteBackupErrorIsCommittedDegraded(t *testing.T) {
	t.Parallel()
	domain, path := newLogsDomain(t, "{\"id\":\"a\"}\n{\"id\":\"b\"}\n")
	domain.writeFn = func(ctx context.Context, p string, content []byte) error {
		if err := jsonio.WriteFileAtomic(ctx, p, content, jsonio.WriteFileOptions{}); err != nil {
			return err
		}
		return &jsonio.BackupError{Path: p, Backup: jsonio.BackupPath(p), Err: errors.New("injected backup failure")}
	}
	result, err := domain.Delete(context.Background(), []string{"a"}, WriteMeta{}, Actor{ID: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Degraded {
		t.Fatalf("expected degraded, got %+v", result)
	}
	if result.Generation != 1 {
		t.Fatalf("generation = %d, want 1", result.Generation)
	}
	got := mustReadBytes(t, path)
	if string(got) != "{\"id\":\"b\"}\n" {
		t.Fatalf("primary content = %q", got)
	}
}

// TestDeleteWriteFailureRestoresSnapshot 验证 primary 写失败时用写前快照恢复，generation 不推进。
func TestDeleteWriteFailureRestoresSnapshot(t *testing.T) {
	t.Parallel()
	initial := "{\"id\":\"a\"}\n{\"id\":\"b\"}\n"
	domain, path := newLogsDomain(t, initial)
	domain.writeFn = func(ctx context.Context, p string, content []byte) error {
		return errors.New("injected primary write failure")
	}
	_, err := domain.Delete(context.Background(), []string{"a"}, WriteMeta{}, Actor{ID: "admin"})
	if err == nil || !strings.Contains(err.Error(), "injected primary write failure") {
		t.Fatalf("write failure error = %v", err)
	}
	if got := domain.Generation(); got != 0 {
		t.Fatalf("generation advanced on failed write: %d", got)
	}
	if got := mustReadBytes(t, path); string(got) != initial {
		t.Fatalf("snapshot not restored: %q", got)
	}
}

// TestDeleteReadBackMismatchRestoresSnapshot 验证 read-back 与 candidate 不一致时恢复快照。
func TestDeleteReadBackMismatchRestoresSnapshot(t *testing.T) {
	t.Parallel()
	initial := "{\"id\":\"a\"}\n{\"id\":\"b\"}\n"
	domain, path := newLogsDomain(t, initial)
	domain.writeFn = func(ctx context.Context, p string, content []byte) error {
		return writeLogsAtomic(ctx, p, []byte("{\"id\":\"tampered\"}\n"))
	}
	_, err := domain.Delete(context.Background(), []string{"a"}, WriteMeta{}, Actor{ID: "admin"})
	if err == nil || !strings.Contains(err.Error(), "read-back mismatch") {
		t.Fatalf("read-back error = %v", err)
	}
	if got := domain.Generation(); got != 0 {
		t.Fatalf("generation advanced on read-back mismatch: %d", got)
	}
	if got := mustReadBytes(t, path); string(got) != initial {
		t.Fatalf("snapshot not restored: %q", got)
	}
}

// TestDeleteRestoreFailureFailClosed 验证恢复失败后仓库进入 unavailable，后续写全部拒绝。
func TestDeleteRestoreFailureFailClosed(t *testing.T) {
	t.Parallel()
	domain, path := newLogsDomain(t, "{\"id\":\"a\"}\n")
	domain.writeFn = func(ctx context.Context, p string, content []byte) error {
		return errors.New("injected write failure")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := domain.Delete(context.Background(), []string{"a"}, WriteMeta{}, Actor{ID: "admin"})
	if err == nil {
		t.Fatal("expected write failure")
	}
	_, err = domain.Delete(context.Background(), []string{"a"}, WriteMeta{}, Actor{ID: "admin"})
	var unavailable *LogsUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected unavailable after restore failure, got %T: %v", err, err)
	}
}

func TestDeleteContextCancellation(t *testing.T) {
	t.Parallel()
	domain, path := newLogsDomain(t, "{\"id\":\"a\"}\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := domain.Delete(ctx, []string{"a"}, WriteMeta{}, Actor{ID: "admin"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context canceled, got %T: %v", err, err)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("cancel must not modify file: %v", statErr)
	}
}

// TestDeleteConcurrentSerializesWrites 验证并发删除由唯一 mutex 串行，且每次写都
// 原子推进 generation，最终文件内容与总删除数一致。
func TestDeleteConcurrentSerializesWrites(t *testing.T) {
	t.Parallel()
	var builder strings.Builder
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&builder, "{\"id\":\"id-%02d\",\"type\":\"call\"}\n", i)
	}
	domain, path := newLogsDomain(t, builder.String())

	var wg sync.WaitGroup
	errs := make([]error, 5)
	for worker := 0; worker < 5; worker++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			var ids []string
			for i := w; i < 20; i += 5 {
				ids = append(ids, fmt.Sprintf("id-%02d", i))
			}
			_, errs[w] = domain.Delete(context.Background(), ids, WriteMeta{}, Actor{ID: fmt.Sprintf("admin-%d", w)})
		}(worker)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d error: %v", i, err)
		}
	}
	if got := domain.Generation(); got != 5 {
		t.Fatalf("generation = %d, want 5", got)
	}
	got := mustReadBytes(t, path)
	if len(got) != 0 {
		t.Fatalf("all lines should be deleted, got %q", got)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("expected backup: %v", err)
	}
}

// TestDeleteAuditEventRedactedScalars 验证已提交删除触发一次脱敏审计事件，且不携带
// raw ids / 绝对路径。
func TestDeleteAuditEventRedactedScalars(t *testing.T) {
	t.Parallel()
	domain, _ := newLogsDomain(t, "{\"id\":\"sk-live-secret-token-1\"}\n{\"id\":\"b\"}\n")
	var got *AuditEvent
	domain.SetAuditFunc(func(ev AuditEvent) { got = &ev })
	if _, err := domain.Delete(context.Background(), []string{"sk-live-secret-token-1"}, WriteMeta{}, Actor{ID: "admin", RequestID: "req-1", TraceID: "tr-1"}); err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("expected audit event")
	}
	if got.Action != "delete_logs" || got.Count != 1 || got.Generation != 1 || got.Actor != "admin" {
		t.Fatalf("audit = %+v", got)
	}
	if got.RequestID != "req-1" || got.TraceID != "tr-1" || got.SnapshotID == "" {
		t.Fatalf("audit correlation = %+v", got)
	}
	if strings.Contains(got.Fingerprint, "secret") || strings.Contains(got.Fingerprint, "token") {
		t.Fatalf("fingerprint leaked credential-like ids: %q", got.Fingerprint)
	}
	if strings.Contains(got.SnapshotID, "secret") {
		t.Fatalf("snapshot id leaked ids: %q", got.SnapshotID)
	}
}

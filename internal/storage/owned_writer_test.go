package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jiujiu532/jovemage/internal/state"
)

func TestOwnedWriterGatesSaves(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	inner := NewJSONWriter(JSONOptions{DataDir: dir})
	owner := state.NewWriterOwner("accounts")
	gated := NewOwnedWriter(inner, owner)

	// inactive → denied，且不落盘。
	if err := gated.SaveAccounts(context.Background(), []map[string]any{{"id": "a"}}); err == nil {
		t.Fatal("inactive owner must deny save")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "accounts.json")); !os.IsNotExist(statErr) {
		t.Fatal("denied save must not create the file")
	}
	var denied *state.WriteDeniedError
	if err := gated.SaveAuthKeys(context.Background(), nil); !errors.As(err, &denied) {
		t.Fatalf("expected *state.WriteDeniedError, got %T: %v", err, err)
	}

	// draining → denied。
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := gated.SaveChannelUsage(context.Background(), nil); err == nil {
		t.Fatal("draining owner must deny save")
	}

	// active → allowed，Reader 可 reload。
	if err := owner.MarkSnapshot("snap-1"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	// owner/data 原子切换：active+go 必须先持久化才允许数据写入。
	if err := owner.Save(filepath.Join(t.TempDir(), "owner.json")); err != nil {
		t.Fatal(err)
	}
	if err := gated.SaveAccounts(context.Background(), []map[string]any{
		{"access_token": "tok", "status": "正常", "custom": "keep"},
	}); err != nil {
		t.Fatal(err)
	}
	accounts := NewJSONReader(JSONOptions{DataDir: dir}).LoadAccounts()
	if len(accounts) != 1 || accounts[0]["custom"] != "keep" {
		t.Fatalf("accounts after active save = %#v", accounts)
	}

	// rollback → denied。
	if err := owner.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := gated.SaveAuthKeys(context.Background(), nil); err == nil {
		t.Fatal("rollback owner must deny save")
	}
}

func TestOwnedWriterRollbackWaitsForInFlightSave(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	inner := NewJSONWriter(JSONOptions{DataDir: dir})
	owner := state.NewWriterOwner("accounts")
	if err := owner.Drain(); err != nil {
		t.Fatal(err)
	}
	if err := owner.MarkSnapshot("snap-1"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Activate(); err != nil {
		t.Fatal(err)
	}
	// owner/data 原子切换：active+go 必须先持久化才允许数据写入。
	if err := owner.Save(filepath.Join(t.TempDir(), "owner.json")); err != nil {
		t.Fatal(err)
	}

	// 用一个阻塞的 inner 模拟慢写，验证 Rollback 会等待写入完成。
	blocking := &blockingWriter{inner: inner, inLock: make(chan struct{}), release: make(chan struct{})}
	gatedBlocking := NewOwnedWriter(blocking, owner)

	writeDone := make(chan error, 1)
	go func() {
		writeDone <- gatedBlocking.SaveAccounts(context.Background(), []map[string]any{{"id": "x"}})
	}()
	<-blocking.inLock // inner SaveAccounts 已进入锁内

	rollbackDone := make(chan error, 1)
	go func() { rollbackDone <- owner.Rollback() }()

	select {
	case err := <-rollbackDone:
		t.Fatalf("rollback should wait for in-flight save, returned early: %v", err)
	default:
	}

	close(blocking.release)
	if err := <-writeDone; err != nil {
		t.Fatalf("save failed: %v", err)
	}
	if err := <-rollbackDone; err != nil {
		t.Fatalf("rollback after save failed: %v", err)
	}
	if owner.State() != state.StateRollback || owner.CanWrite() {
		t.Fatalf("owner should be rolled back: %s canWrite=%v", owner.State(), owner.CanWrite())
	}
}

func TestOwnedWriterRequiresInnerAndOwner(t *testing.T) {
	t.Parallel()
	if err := NewOwnedWriter(nil, nil).SaveAccounts(context.Background(), nil); err == nil {
		t.Fatal("nil inner+owner must fail")
	}
	inner := NewJSONWriter(JSONOptions{DataDir: t.TempDir()})
	if err := NewOwnedWriter(inner, nil).SaveAccounts(context.Background(), nil); err == nil {
		t.Fatal("nil owner must fail")
	}
	if err := NewOwnedWriter(nil, state.NewWriterOwner("x")).SaveAccounts(context.Background(), nil); err == nil {
		t.Fatal("nil inner must fail")
	}
}

func TestOwnedWriterImplementsWriter(t *testing.T) {
	t.Parallel()
	inner := NewJSONWriter(JSONOptions{DataDir: t.TempDir()})
	var writer Writer = NewOwnedWriter(inner, state.NewWriterOwner("x"))
	_ = writer
}

// blockingWriter 包装 JSONWriter，让 SaveAccounts 在锁内阻塞，用于测试 rollback 等待。
type blockingWriter struct {
	inner   Writer
	inLock  chan struct{}
	release chan struct{}
}

func (b *blockingWriter) SaveAccounts(ctx context.Context, accounts []map[string]any) error {
	close(b.inLock)
	<-b.release
	return b.inner.SaveAccounts(ctx, accounts)
}

func (b *blockingWriter) SaveAuthKeys(ctx context.Context, keys []map[string]any) error {
	return b.inner.SaveAuthKeys(ctx, keys)
}

func (b *blockingWriter) SaveChannelUsage(ctx context.Context, usage []map[string]any) error {
	return b.inner.SaveChannelUsage(ctx, usage)
}

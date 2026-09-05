package auth

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jiujiu532/jovemage/internal/channels"
	"github.com/jiujiu532/jovemage/internal/jsonio"
	"github.com/jiujiu532/jovemage/internal/storage"
)

func TestAuthFenceRestartRestoresGenerationAndIdempotency(t *testing.T) {
	repo, reader, path := newAuthRepo(t, "admin-secret")
	result, err := repo.Create(context.Background(), AuthUserCreate{Name: "durable"}, DomainWriteMeta{IdempotencyKey: "create-1"}, Actor{ID: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != 1 {
		t.Fatalf("generation = %d, want 1", result.Generation)
	}
	markerRaw, err := os.ReadFile(authFencePath(path))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(markerRaw), result.RawKey) || strings.Contains(string(markerRaw), "key_hash") {
		t.Fatal("durable marker leaked credential material")
	}

	writer := storage.NewJSONWriter(storage.JSONOptions{AuthKeysPath: path})
	restarted := NewAuthUserRepository(writer, reader, path, channels.Default(), func() string { return "admin-secret" })
	if got := restarted.Generation(); got != 1 {
		t.Fatalf("restarted generation = %d, want 1", got)
	}
	if _, err := restarted.Create(context.Background(), AuthUserCreate{Name: "durable"}, DomainWriteMeta{IdempotencyKey: "create-1"}, Actor{ID: "operator"}); err == nil {
		t.Fatal("secret-bearing replay must stay unavailable after restart")
	} else {
		var unavailable *SecretReplayUnavailableError
		if !errors.As(err, &unavailable) {
			t.Fatalf("replay error = %T: %v", err, err)
		}
	}
	if items := reader.LoadAuthKeys(); len(items) != 1 {
		t.Fatalf("restart replay wrote duplicate: %#v", items)
	}
}

func TestAuthFenceRejectsExternalRewrite(t *testing.T) {
	repo, _, path := newAuthRepo(t, "admin-secret")
	if _, err := repo.Create(context.Background(), AuthUserCreate{Name: "first"}, DomainWriteMeta{}, Actor{ID: "operator"}); err != nil {
		t.Fatal(err)
	}
	if err := jsonio.WriteJSON(context.Background(), path, map[string]any{"items": []any{}}, jsonio.WithBackup()); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Create(context.Background(), AuthUserCreate{Name: "second"}, DomainWriteMeta{}, Actor{ID: "operator"}); err == nil {
		t.Fatal("external rewrite must reject write")
	} else {
		var stale *StaleAuthKeysError
		if !errors.As(err, &stale) {
			t.Fatalf("error = %T: %v", err, err)
		}
	}
}

func TestAuthFenceJournalRecoveryCompletesCommittedData(t *testing.T) {
	repo, reader, path := newAuthRepo(t, "admin-secret")
	created, err := repo.Create(context.Background(), AuthUserCreate{Name: "first"}, DomainWriteMeta{}, Actor{ID: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	payload, exists, err := readAuthKeysSnapshot(path)
	if err != nil || !exists {
		t.Fatalf("baseline = %#v, %v, %v", payload, exists, err)
	}
	baseline, err := jsonio.Checksum(payload)
	if err != nil {
		t.Fatal(err)
	}
	next := map[string]any{"items": []any{map[string]any{
		"id": "second", "name": "second", "role": "user", "key_hash": HashKey("sk-second"), "enabled": true,
	}}}
	nextChecksum, err := jsonio.Checksum(next)
	if err != nil {
		t.Fatal(err)
	}
	marker := authFenceMarker{SchemaVersion: authFenceSchema, Resource: authFenceResource, Generation: created.Generation + 1, Checksum: nextChecksum}
	if err := persistAuthFenceJournal(context.Background(), path, baseline, marker); err != nil {
		t.Fatal(err)
	}
	if err := jsonio.WriteJSON(context.Background(), path, next, jsonio.WithBackup()); err != nil {
		t.Fatal(err)
	}

	writer := storage.NewJSONWriter(storage.JSONOptions{AuthKeysPath: path})
	restarted := NewAuthUserRepository(writer, reader, path, channels.Default(), func() string { return "admin-secret" })
	if got := restarted.Generation(); got != marker.Generation {
		t.Fatalf("recovered generation = %d, want %d", got, marker.Generation)
	}
	if _, err := os.Stat(authFenceJournalPath(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal still exists: %v", err)
	}
}

func TestAuthFenceRejectsUnsafeIdempotencyMetadata(t *testing.T) {
	_, reader, path := newAuthRepo(t, "admin-secret")
	payload := map[string]any{"items": []any{}}
	if err := jsonio.WriteJSON(context.Background(), path, payload, jsonio.WithBackup()); err != nil {
		t.Fatal(err)
	}
	checksum, err := jsonio.Checksum(payload)
	if err != nil {
		t.Fatal(err)
	}
	marker := authFenceMarker{
		SchemaVersion: authFenceSchema,
		Resource:      authFenceResource,
		Generation:    1,
		Checksum:      checksum,
		Idempotency: []authFenceIdemRecord{{
			Key: "Bearer secret", Actor: "operator", Fingerprint: strings.Repeat("a", 64),
		}},
	}
	if err := jsonio.WriteJSON(context.Background(), authFencePath(path), marker, jsonio.WithBackup()); err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{AuthKeysPath: path})
	restarted := NewAuthUserRepository(writer, reader, path, channels.Default(), func() string { return "admin-secret" })
	if _, err := restarted.Create(context.Background(), AuthUserCreate{Name: "second"}, DomainWriteMeta{}, Actor{ID: "operator"}); err == nil {
		t.Fatal("unsafe fence metadata must fail closed")
	} else {
		var unavailable *AuthFenceUnavailableError
		if !errors.As(err, &unavailable) {
			t.Fatalf("error = %T: %v", err, err)
		}
	}
}

func TestAuthFenceJournalChecksumMismatchFailsClosed(t *testing.T) {
	repo, reader, path := newAuthRepo(t, "admin-secret")
	if _, err := repo.Create(context.Background(), AuthUserCreate{Name: "first"}, DomainWriteMeta{}, Actor{ID: "operator"}); err != nil {
		t.Fatal(err)
	}
	marker, err := loadAuthFence(path)
	if err != nil || marker == nil {
		t.Fatalf("marker = %#v, %v", marker, err)
	}
	next := *marker
	next.Generation++
	next.Checksum = strings.Repeat("a", 64)
	if err := persistAuthFenceJournal(context.Background(), path, marker.Checksum, next); err != nil {
		t.Fatal(err)
	}
	if err := jsonio.WriteJSON(context.Background(), path, map[string]any{"items": []any{}}, jsonio.WithBackup()); err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{AuthKeysPath: path})
	restarted := NewAuthUserRepository(writer, reader, path, channels.Default(), func() string { return "admin-secret" })
	if _, err := restarted.Create(context.Background(), AuthUserCreate{Name: "second"}, DomainWriteMeta{}, Actor{ID: "operator"}); err == nil {
		t.Fatal("unprovable journal state must fail closed")
	} else {
		var unavailable *AuthFenceUnavailableError
		if !errors.As(err, &unavailable) {
			t.Fatalf("error = %T: %v", err, err)
		}
	}
}

func TestAuthFenceMarkerCorruptionFailsClosed(t *testing.T) {
	repo, reader, path := newAuthRepo(t, "admin-secret")
	if _, err := repo.Create(context.Background(), AuthUserCreate{Name: "first"}, DomainWriteMeta{}, Actor{ID: "operator"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authFencePath(path), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonio.BackupPath(authFencePath(path)), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	writer := storage.NewJSONWriter(storage.JSONOptions{AuthKeysPath: path})
	restarted := NewAuthUserRepository(writer, reader, path, channels.Default(), func() string { return "admin-secret" })
	if _, err := restarted.Create(context.Background(), AuthUserCreate{Name: "second"}, DomainWriteMeta{}, Actor{ID: "operator"}); err == nil {
		t.Fatal("corrupt marker must fail closed")
	} else {
		var unavailable *AuthFenceUnavailableError
		if !errors.As(err, &unavailable) {
			t.Fatalf("error = %T: %v", err, err)
		}
	}
}

package logs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jiujiu532/jovemage/internal/jsonio"
)

const (
	logsFenceSchema        = 1
	logsFenceResource      = "logs"
	logsFenceSuffix        = ".generation.json"
	logsFenceJournalSuffix = ".generation.journal.json"
)

type StaleLogsError struct{}

func (*StaleLogsError) Error() string {
	return "logs: write rejected: logs.jsonl was externally modified"
}

type logsFenceMarker struct {
	SchemaVersion int                   `json:"schema_version"`
	Resource      string                `json:"resource"`
	Generation    uint64                `json:"generation"`
	Checksum      string                `json:"checksum"`
	Idempotency   []logsFenceIdemRecord `json:"idempotency,omitempty"`
}
type logsFenceIdemRecord struct {
	Key                string `json:"key"`
	Actor              string `json:"actor"`
	Fingerprint        string `json:"fingerprint"`
	Op                 string `json:"op"`
	Removed            int    `json:"removed,omitempty"`
	Generation         uint64 `json:"generation"`
	PreviousGeneration uint64 `json:"previous_generation"`
	SnapshotID         string `json:"snapshot_id"`
}
type logsFenceJournal struct {
	SchemaVersion    int             `json:"schema_version"`
	Resource         string          `json:"resource"`
	BaselineChecksum string          `json:"baseline_checksum"`
	Next             logsFenceMarker `json:"next"`
}

func logsFencePath(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	return p + logsFenceSuffix
}
func logsFenceJournalPath(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	return p + logsFenceJournalSuffix
}
func isLogsFingerprint(v string) bool {
	if len(v) != sha256.Size*2 {
		return false
	}
	_, e := hex.DecodeString(v)
	return e == nil
}
func isLogsOpaque(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 256 {
		return false
	}
	for i := range v {
		c := v[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}
func validateLogsFence(m logsFenceMarker) error {
	if m.SchemaVersion != logsFenceSchema || m.Resource != logsFenceResource || !isLogsFingerprint(m.Checksum) || len(m.Idempotency) > logsIdemMaxRecords {
		return errors.New("logs: generation marker invalid")
	}
	seen := map[string]struct{}{}
	for _, r := range m.Idempotency {
		if !isLogsOpaque(r.Key) || !isLogsOpaque(r.Actor) || !isLogsFingerprint(r.Fingerprint) || !isLogsFingerprint(r.SnapshotID) || (r.Op != "delete_logs") || r.Removed < 0 {
			return errors.New("logs: generation marker invalid")
		}
		if _, ok := seen[r.Key]; ok {
			return errors.New("logs: generation marker invalid")
		}
		seen[r.Key] = struct{}{}
	}
	return nil
}
func logsFenceChecksum(path string) (string, bool, error) {
	b, e := os.ReadFile(path)
	if errors.Is(e, os.ErrNotExist) {
		return "", false, nil
	}
	if e != nil {
		return "", false, e
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), true, nil
}
func loadLogsFence(path string) (*logsFenceMarker, error) {
	var m logsFenceMarker
	_, e := jsonio.ReadJSON(logsFencePath(path), &m)
	if jsonio.IsReadNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, errors.New("logs: generation marker unreadable")
	}
	if e = validateLogsFence(m); e != nil {
		return nil, e
	}
	return &m, nil
}
func removeLogsFenceJournal(p string) error {
	for _, x := range []string{p, jsonio.BackupPath(p)} {
		if e := os.Remove(x); e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	return nil
}
func persistLogsFenceJournal(ctx context.Context, path, base string, next logsFenceMarker) error {
	if base == "" && next.Generation != 1 {
		return errors.New("logs: generation journal baseline missing")
	}
	j := logsFenceJournal{logsFenceSchema, logsFenceResource, base, next}
	if e := jsonio.WriteJSON(ctx, logsFenceJournalPath(path), j, jsonio.WithBackup(), jsonio.WithSync()); e != nil {
		return fmt.Errorf("logs: generation journal write failed: %w", e)
	}
	return nil
}
func persistLogsFenceMarker(ctx context.Context, path string, m logsFenceMarker) error {
	if e := validateLogsFence(m); e != nil {
		return e
	}
	if e := jsonio.WriteJSON(ctx, logsFencePath(path), m, jsonio.WithBackup(), jsonio.WithSync()); e != nil {
		return fmt.Errorf("logs: generation marker write failed: %w", e)
	}
	return nil
}
func recoverLogsFence(path string, m *logsFenceMarker) (*logsFenceMarker, error) {
	jp := logsFenceJournalPath(path)
	var j logsFenceJournal
	_, e := jsonio.ReadJSON(jp, &j)
	if jsonio.IsReadNotExist(e) {
		return m, nil
	}
	if e != nil {
		return nil, errors.New("logs: generation journal unreadable")
	}
	if j.SchemaVersion != logsFenceSchema || j.Resource != logsFenceResource || validateLogsFence(j.Next) != nil {
		return nil, errors.New("logs: generation journal invalid")
	}
	sum, exists, e := logsFenceChecksum(path)
	if e != nil {
		return nil, errors.New("logs: generation journal data unavailable")
	}
	if !exists {
		if j.BaselineChecksum == "" {
			if e = removeLogsFenceJournal(jp); e != nil {
				return nil, e
			}
			return m, nil
		}
		return nil, errors.New("logs: generation journal data unavailable")
	}
	switch sum {
	case j.BaselineChecksum:
		if e = removeLogsFenceJournal(jp); e != nil {
			return nil, e
		}
		return m, nil
	case j.Next.Checksum:
		if m == nil || m.Checksum != j.Next.Checksum || m.Generation < j.Next.Generation {
			if e = persistLogsFenceMarker(context.Background(), path, j.Next); e != nil {
				return nil, e
			}
			m = &j.Next
		}
		if e = removeLogsFenceJournal(jp); e != nil {
			return nil, e
		}
		return m, nil
	default:
		return nil, errors.New("logs: generation journal checksum mismatch")
	}
}

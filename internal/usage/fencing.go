package usage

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
	usageFenceSchema        = 1
	usageFenceResource      = "channel_usage"
	usageFenceSuffix        = ".generation.json"
	usageFenceJournalSuffix = ".generation.journal.json"
)

type StaleUsageError struct{}

func (*StaleUsageError) Error() string {
	return "usage: write rejected: channel_usage.json was externally modified"
}

type usageFenceMarker struct {
	SchemaVersion int                    `json:"schema_version"`
	Resource      string                 `json:"resource"`
	Generation    uint64                 `json:"generation"`
	Checksum      string                 `json:"checksum"`
	Idempotency   []usageFenceIdemRecord `json:"idempotency,omitempty"`
}
type usageFenceIdemRecord struct {
	Key                string `json:"key"`
	Actor              string `json:"actor"`
	Fingerprint        string `json:"fingerprint"`
	Op                 string `json:"op"`
	Generation         uint64 `json:"generation"`
	PreviousGeneration uint64 `json:"previous_generation"`
	SnapshotID         string `json:"snapshot_id"`
}
type usageFenceJournal struct {
	SchemaVersion    int              `json:"schema_version"`
	Resource         string           `json:"resource"`
	BaselineChecksum string           `json:"baseline_checksum"`
	Next             usageFenceMarker `json:"next"`
}

func usageFencePath(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	return p + usageFenceSuffix
}
func usageFenceJournalPath(p string) string {
	if strings.TrimSpace(p) == "" {
		return ""
	}
	return p + usageFenceJournalSuffix
}

func isUsageFingerprint(v string) bool {
	if len(v) != sha256.Size*2 {
		return false
	}
	_, e := hex.DecodeString(v)
	return e == nil
}
func isUsageOpaque(v string) bool {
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
func validateUsageFence(m usageFenceMarker) error {
	if m.SchemaVersion != usageFenceSchema || m.Resource != usageFenceResource || !isUsageFingerprint(m.Checksum) || len(m.Idempotency) > usageIdemMaxRecords {
		return errors.New("usage: generation marker invalid")
	}
	seen := map[string]struct{}{}
	for _, r := range m.Idempotency {
		if !isUsageOpaque(r.Key) || !isUsageOpaque(r.Actor) || !isUsageFingerprint(r.Fingerprint) || !isUsageFingerprint(r.SnapshotID) || (r.Op != "append_usage" && r.Op != "retention_usage") {
			return errors.New("usage: generation marker invalid")
		}
		if _, ok := seen[r.Key]; ok {
			return errors.New("usage: generation marker invalid")
		}
		seen[r.Key] = struct{}{}
	}
	return nil
}

func usageFenceChecksum(p string) (string, bool, error) {
	x, e := readUsagePrimary(p)
	if errors.Is(e, os.ErrNotExist) {
		return "", false, nil
	}
	if e != nil {
		return "", false, e
	}
	s, e := jsonio.Checksum(x)
	return s, true, e
}
func loadUsageFence(p string) (*usageFenceMarker, error) {
	var m usageFenceMarker
	_, e := jsonio.ReadJSON(usageFencePath(p), &m)
	if jsonio.IsReadNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, errors.New("usage: generation marker unreadable")
	}
	if e = validateUsageFence(m); e != nil {
		return nil, e
	}
	return &m, nil
}
func removeUsageFenceJournal(p string) error {
	for _, x := range []string{p, jsonio.BackupPath(p)} {
		if e := os.Remove(x); e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	return nil
}
func persistUsageFenceJournal(c context.Context, p, b string, n usageFenceMarker) error {
	return jsonio.WriteJSON(c, usageFenceJournalPath(p), usageFenceJournal{usageFenceSchema, usageFenceResource, b, n}, jsonio.WithBackup(), jsonio.WithSync())
}
func persistUsageFenceMarker(c context.Context, p string, m usageFenceMarker) error {
	if e := validateUsageFence(m); e != nil {
		return e
	}
	if e := jsonio.WriteJSON(c, usageFencePath(p), m, jsonio.WithBackup(), jsonio.WithSync()); e != nil {
		return fmt.Errorf("usage: generation marker write failed: %w", e)
	}
	return nil
}
func recoverUsageFence(p string, m *usageFenceMarker) (*usageFenceMarker, error) {
	jp := usageFenceJournalPath(p)
	var j usageFenceJournal
	_, e := jsonio.ReadJSON(jp, &j)
	if jsonio.IsReadNotExist(e) {
		return m, nil
	}
	if e != nil {
		return nil, errors.New("usage: generation journal unreadable")
	}
	if j.SchemaVersion != usageFenceSchema || j.Resource != usageFenceResource || validateUsageFence(j.Next) != nil {
		return nil, errors.New("usage: generation journal invalid")
	}
	sum, ok, e := usageFenceChecksum(p)
	if e != nil {
		return nil, errors.New("usage: generation journal data unavailable")
	}
	if !ok {
		if j.BaselineChecksum == "" {
			if e = removeUsageFenceJournal(jp); e != nil {
				return nil, e
			}
			return m, nil
		}
		return nil, errors.New("usage: generation journal data unavailable")
	}
	switch sum {
	case j.BaselineChecksum:
		if e = removeUsageFenceJournal(jp); e != nil {
			return nil, e
		}
		return m, nil
	case j.Next.Checksum:
		if m == nil || m.Checksum != j.Next.Checksum || m.Generation < j.Next.Generation {
			if e = persistUsageFenceMarker(context.Background(), p, j.Next); e != nil {
				return nil, e
			}
			m = &j.Next
		}
		if e = removeUsageFenceJournal(jp); e != nil {
			return nil, e
		}
		return m, nil
	default:
		return nil, errors.New("usage: generation journal checksum mismatch")
	}
}

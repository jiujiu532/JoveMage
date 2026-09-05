package usage

import (
	"context"
	"errors"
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
	return jsonio.WriteJSON(c, usageFencePath(p), m, jsonio.WithBackup(), jsonio.WithSync())
}
func recoverUsageFence(p string, m *usageFenceMarker) (*usageFenceMarker, error) {
	var j usageFenceJournal
	_, e := jsonio.ReadJSON(usageFenceJournalPath(p), &j)
	if jsonio.IsReadNotExist(e) {
		return m, nil
	}
	if e != nil {
		return nil, e
	}
	sum, ok, e := usageFenceChecksum(p)
	if e != nil {
		return nil, e
	}
	if !ok {
		return m, nil
	}
	if sum == j.BaselineChecksum {
		removeUsageFenceJournal(usageFenceJournalPath(p))
		return m, nil
	}
	if sum == j.Next.Checksum {
		persistUsageFenceMarker(context.Background(), p, j.Next)
		removeUsageFenceJournal(usageFenceJournalPath(p))
		return &j.Next, nil
	}
	return nil, errors.New("usage: generation journal checksum mismatch")
}

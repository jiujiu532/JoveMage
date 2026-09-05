package auth

// auth_fencing.go 为 auth_keys.json 提供 C6 的本地 durable fencing 元数据。
//
// 数据文件和 sidecar 不可能在一次 rename 中原子提交，因此写路径使用：
//
//	prepared journal -> auth_keys.json atomic commit -> committed marker -> remove journal
//
// 新进程只会在当前数据 checksum 能证明「尚未提交」或「已提交候选」时清理/完成
// journal；任何其它组合均 fail-closed，绝不猜测或重置 generation。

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
	authFenceSchema        = 1
	authFenceResource      = "auth_keys"
	authFenceSuffix        = ".generation.json"
	authFenceJournalSuffix = ".generation.journal.json"
)

// StaleAuthKeysError 表示 auth_keys.json 在上次 Go 提交后被外部改写。错误不包含
// 路径、checksum 或任何 key 信息，HTTP 层可安全映射为冲突。
type StaleAuthKeysError struct{}

func (*StaleAuthKeysError) Error() string {
	return "auth_users: write rejected: auth_keys.json was externally modified"
}

// AuthFenceUnavailableError 表示 durable fence 无法证明；后续写必须 fail-closed。
type AuthFenceUnavailableError struct{ Err error }

func (e *AuthFenceUnavailableError) Error() string {
	return "auth_users: durable fence unavailable"
}

func (e *AuthFenceUnavailableError) Unwrap() error { return e.Err }

type authFenceMarker struct {
	SchemaVersion int                   `json:"schema_version"`
	Resource      string                `json:"resource"`
	Generation    uint64                `json:"generation"`
	Checksum      string                `json:"checksum"`
	Idempotency   []authFenceIdemRecord `json:"idempotency,omitempty"`
}

// authFenceIdemRecord 只保存幂等判定与公开结果；RawKey 永远为空，不能从 sidecar
// 恢复或重放明文 credential。
type authFenceIdemRecord struct {
	Key         string         `json:"key"`
	Actor       string         `json:"actor"`
	Fingerprint string         `json:"fingerprint"`
	Result      AuthUserResult `json:"result"`
}

type authFenceJournal struct {
	SchemaVersion    int             `json:"schema_version"`
	Resource         string          `json:"resource"`
	BaselineChecksum string          `json:"baseline_checksum"`
	Next             authFenceMarker `json:"next"`
}

func authFencePath(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	return path + authFenceSuffix
}

func authFenceJournalPath(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	return path + authFenceJournalSuffix
}

func loadAuthFence(path string) (*authFenceMarker, error) {
	markerPath := authFencePath(path)
	if markerPath == "" {
		return nil, nil
	}
	var marker authFenceMarker
	if _, err := jsonio.ReadJSON(markerPath, &marker); err != nil {
		if jsonio.IsReadNotExist(err) {
			return nil, nil
		}
		return nil, errors.New("auth_users: generation marker unreadable")
	}
	if err := validateAuthFenceMarker(marker); err != nil {
		return nil, err
	}
	return &marker, nil
}

func validateAuthFenceMarker(marker authFenceMarker) error {
	if marker.SchemaVersion != authFenceSchema || marker.Resource != authFenceResource || marker.Checksum == "" {
		return errors.New("auth_users: generation marker invalid")
	}
	if len(marker.Idempotency) > authIdemMaxRecords {
		return errors.New("auth_users: generation marker invalid")
	}
	seen := make(map[string]struct{}, len(marker.Idempotency))
	for _, rec := range marker.Idempotency {
		if strings.TrimSpace(rec.Key) == "" || strings.TrimSpace(rec.Actor) == "" ||
			strings.TrimSpace(rec.Fingerprint) == "" || !isAuthFenceOpaque(rec.Key) ||
			!isAuthFenceOpaque(rec.Actor) || !isAuthFenceFingerprint(rec.Fingerprint) {
			return errors.New("auth_users: generation marker invalid")
		}
		if _, ok := seen[rec.Key]; ok {
			return errors.New("auth_users: generation marker invalid")
		}
		if rec.Result.RawKey != "" {
			return errors.New("auth_users: generation marker invalid")
		}
		seen[rec.Key] = struct{}{}
	}
	return nil
}

func isAuthFenceOpaque(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 256 {
		return false
	}
	lower := strings.ToLower(value)
	if strings.Contains(lower, "bearer") || strings.HasPrefix(lower, "eyj") {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func isAuthFenceFingerprint(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// recoverAuthFence 在构造期收敛 data/sidecar 崩溃窗口。journal 存在时只有 checksum
// 精确匹配 journal 的基线或候选提交时才允许继续；其它状态表明外部改写或不可证明的
// 部分提交，必须 fail-closed。
func recoverAuthFence(path string, marker *authFenceMarker) (*authFenceMarker, error) {
	journalPath := authFenceJournalPath(path)
	if journalPath == "" {
		return marker, nil
	}
	var journal authFenceJournal
	if _, err := jsonio.ReadJSON(journalPath, &journal); err != nil {
		if jsonio.IsReadNotExist(err) {
			return marker, nil
		}
		return nil, errors.New("auth_users: generation journal unreadable")
	}
	if journal.SchemaVersion != authFenceSchema || journal.Resource != authFenceResource ||
		validateAuthFenceMarker(journal.Next) != nil {
		return nil, errors.New("auth_users: generation journal invalid")
	}
	if marker != nil && marker.Checksum != journal.BaselineChecksum && marker.Checksum != journal.Next.Checksum {
		return nil, errors.New("auth_users: generation journal baseline mismatch")
	}
	payload, exists, err := readAuthKeysSnapshot(path)
	if err != nil {
		return nil, errors.New("auth_users: generation journal data unavailable")
	}
	if !exists {
		if journal.BaselineChecksum == "" {
			if err := removeAuthFenceJournal(journalPath); err != nil {
				return nil, errors.New("auth_users: generation journal cleanup failed")
			}
			return marker, nil
		}
		return nil, errors.New("auth_users: generation journal data unavailable")
	}
	checksum, err := jsonio.Checksum(payload)
	if err != nil {
		return nil, errors.New("auth_users: generation journal checksum failed")
	}
	switch checksum {
	case journal.BaselineChecksum:
		if err := removeAuthFenceJournal(journalPath); err != nil {
			return nil, errors.New("auth_users: generation journal cleanup failed")
		}
		return marker, nil
	case journal.Next.Checksum:
		// 数据已提交、sidecar 尚未提交（或清理 journal 前进程崩溃）。重新持久化 next
		// marker 是唯一可证明的收敛动作。
		if marker == nil || marker.Generation <= journal.Next.Generation || marker.Checksum != journal.Next.Checksum {
			if err := persistAuthFenceMarker(context.Background(), path, journal.Next); err != nil {
				return nil, errors.New("auth_users: generation marker recovery failed")
			}
			marker = &journal.Next
		}
		if err := removeAuthFenceJournal(journalPath); err != nil {
			return nil, errors.New("auth_users: generation journal cleanup failed")
		}
		return marker, nil
	default:
		return nil, errors.New("auth_users: generation journal checksum mismatch")
	}
}

func persistAuthFenceJournal(ctx context.Context, path, baseline string, next authFenceMarker) error {
	if baseline == "" && next.Generation != 1 {
		return errors.New("auth_users: generation journal baseline missing")
	}
	journal := authFenceJournal{
		SchemaVersion:    authFenceSchema,
		Resource:         authFenceResource,
		BaselineChecksum: baseline,
		Next:             next,
	}
	if err := jsonio.WriteJSON(ctx, authFenceJournalPath(path), journal, jsonio.WithBackup(), jsonio.WithSync()); err != nil {
		return fmt.Errorf("auth_users: generation journal write failed: %w", err)
	}
	return nil
}

func persistAuthFenceMarker(ctx context.Context, path string, marker authFenceMarker) error {
	if err := validateAuthFenceMarker(marker); err != nil {
		return err
	}
	if err := jsonio.WriteJSON(ctx, authFencePath(path), marker, jsonio.WithBackup(), jsonio.WithSync()); err != nil {
		return fmt.Errorf("auth_users: generation marker write failed: %w", err)
	}
	return nil
}

func removeAuthFenceJournal(path string) error {
	for _, candidate := range []string{path, jsonio.BackupPath(path)} {
		if err := os.Remove(candidate); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func authFenceChecksum(path string) (string, error) {
	payload, exists, err := readAuthKeysSnapshot(path)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", nil
	}
	return jsonio.Checksum(payload)
}

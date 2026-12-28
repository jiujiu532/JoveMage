package config

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	// DefaultPBKDF2Iterations 是单管理员密码哈希默认的 PBKDF2-HMAC-SHA256 迭代次数。
	DefaultPBKDF2Iterations = 120000
	minPBKDF2Iterations     = 1000
	maxPBKDF2Iterations     = 2000000
	pbkdf2SaltBytes         = 16
	pbkdf2KeyBytes          = 32
	pbkdf2Prefix            = "pbkdf2$sha256$"
)

// AdminPasswordAuthError 表示校验当前管理员密码失败。
type AdminPasswordAuthError struct {
	Message string
}

func (e *AdminPasswordAuthError) Error() string {
	if e == nil || strings.TrimSpace(e.Message) == "" {
		return "当前管理员密码错误"
	}
	return e.Message
}

// HashAdminPassword 使用默认迭代次数生成标准 PBKDF2-HMAC-SHA256 口令哈希字符串：
// 格式为 pbkdf2$sha256$<iterations>$<base64_salt>$<base64_dk>。
func HashAdminPassword(password string) (string, error) {
	return HashAdminPasswordWithIterations(password, DefaultPBKDF2Iterations)
}

// HashAdminPasswordWithIterations 使用指定迭代次数生成 PBKDF2-HMAC-SHA256 口令哈希。
func HashAdminPasswordWithIterations(password string, iterations int) (string, error) {
	if strings.TrimSpace(password) == "" {
		return "", errors.New("config: admin password must not be empty")
	}
	if iterations < minPBKDF2Iterations || iterations > maxPBKDF2Iterations {
		return "", fmt.Errorf("config: pbkdf2 iterations %d out of allowed range [%d, %d]", iterations, minPBKDF2Iterations, maxPBKDF2Iterations)
	}
	salt := make([]byte, pbkdf2SaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("config: generate password salt: %w", err)
	}
	dk := pbkdf2HMACSHA256([]byte(password), salt, iterations, pbkdf2KeyBytes)
	return fmt.Sprintf(
		"pbkdf2$sha256$%d$%s$%s",
		iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk),
	), nil
}

// IsAdminPasswordHash 判断字符串是否为格式合法的 PBKDF2-HMAC-SHA256 口令哈希。
func IsAdminPasswordHash(encoded string) bool {
	_, _, _, ok := parsePBKDF2Hash(encoded)
	return ok
}

// VerifyAdminPasswordHash 以常量时间校验候选密码是否匹配已编码的 PBKDF2-HMAC-SHA256 哈希。
func VerifyAdminPasswordHash(encodedHash, candidate string) bool {
	if strings.TrimSpace(candidate) == "" {
		return false
	}
	iterations, salt, expectedDK, ok := parsePBKDF2Hash(encodedHash)
	if !ok {
		return false
	}
	actualDK := pbkdf2HMACSHA256([]byte(candidate), salt, iterations, len(expectedDK))
	return subtle.ConstantTimeCompare(actualDK, expectedDK) == 1
}

// constantTimeEqualSecret 使用固定长度 SHA-256 摘要做常量时间相等性比较，避免泄露口令长度。
func constantTimeEqualSecret(expected, candidate string) bool {
	if strings.TrimSpace(expected) == "" || strings.TrimSpace(candidate) == "" {
		return false
	}
	left := sha256.Sum256([]byte(expected))
	right := sha256.Sum256([]byte(candidate))
	return subtle.ConstantTimeCompare(left[:], right[:]) == 1
}

func parsePBKDF2Hash(encoded string) (iterations int, salt, dk []byte, ok bool) {
	trimmed := strings.TrimSpace(encoded)
	if !strings.HasPrefix(trimmed, pbkdf2Prefix) {
		return 0, nil, nil, false
	}
	parts := strings.Split(trimmed, "$")
	if len(parts) != 5 || parts[0] != "pbkdf2" || parts[1] != "sha256" {
		return 0, nil, nil, false
	}
	iter, err := strconv.Atoi(parts[2])
	if err != nil || iter < minPBKDF2Iterations || iter > maxPBKDF2Iterations {
		return 0, nil, nil, false
	}
	saltBytes, okSalt := decodeBase64Flexible(parts[3])
	if !okSalt || len(saltBytes) < 8 || len(saltBytes) > 128 {
		return 0, nil, nil, false
	}
	dkBytes, okDK := decodeBase64Flexible(parts[4])
	if !okDK || len(dkBytes) != pbkdf2KeyBytes {
		return 0, nil, nil, false
	}
	return iter, saltBytes, dkBytes, true
}

func decodeBase64Flexible(s string) ([]byte, bool) {
	if s == "" {
		return nil, false
	}
	for _, enc := range []*base64.Encoding{
		base64.RawStdEncoding,
		base64.StdEncoding,
		base64.RawURLEncoding,
		base64.URLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, true
		}
	}
	return nil, false
}

// pbkdf2HMACSHA256 按 RFC 8018 §5.2 纯标准库实现 PBKDF2-HMAC-SHA256。
func pbkdf2HMACSHA256(password, salt []byte, iter, keyLen int) []byte {
	if iter <= 0 || keyLen <= 0 {
		return nil
	}
	numBlocks := (keyLen + sha256.Size - 1) / sha256.Size
	dk := make([]byte, 0, numBlocks*sha256.Size)
	var blockIdx [4]byte
	var u [sha256.Size]byte
	var t [sha256.Size]byte

	for block := 1; block <= numBlocks; block++ {
		prf := hmac.New(sha256.New, password)
		_, _ = prf.Write(salt)
		binary.BigEndian.PutUint32(blockIdx[:], uint32(block))
		_, _ = prf.Write(blockIdx[:])
		sum := prf.Sum(u[:0])
		copy(t[:], sum)

		for i := 2; i <= iter; i++ {
			prf.Reset()
			_, _ = prf.Write(u[:])
			_ = prf.Sum(u[:0])
			for j := 0; j < sha256.Size; j++ {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t[:]...)
	}
	return dk[:keyLen]
}

package logs

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/proxy"
)

var (
	callLogZone = time.FixedZone("CST", 8*3600)

	inlineDataImagePattern      = regexp.MustCompile(`(?i)data:image/[a-z0-9.+-]+(?:;base64,[A-Za-z0-9+/=_-]+|,[^\s"',)}\]]*)`)
	inlineJSONB64Pattern        = regexp.MustCompile(`(?i)("b64_json"\s*:\s*")([^"]+)(")`)
	longOpaqueBlobPattern       = regexp.MustCompile(`[A-Za-z0-9+/=_-]{128,}`)
	opaqueTokenIDPattern        = regexp.MustCompile(`^token:[0-9a-f]{10}$`)
	spaceSeparatedSecretPattern = regexp.MustCompile(`(?i)\b(access_token|refresh_token|session_token|id_token|api_key|apikey|client_secret|password|passwd|cookie|token)\s+([^\s,;"'}\]]*[0-9!@#$%^&*_-][^\s,;"'}\]]{5,})`)
)

// CallAppender 是结构化脱敏调用日志原子追加端口。
// 与既有 LogRepository 解耦以保持向后兼容，*LogsDomain 同时实现两者并共享同一把互斥锁。
type CallAppender interface {
	AppendCall(ctx context.Context, record map[string]any) error
}

// AppendCall 将一条调用日志脱敏后以纯正单行 JSONL 格式（UTF-8 JSON + '\n'）原子追加到 logs.jsonl。
// 与 LogsDomain.Delete 共享 d.mu 与 commitLogsLocked，彻底避免并发追加与按 ID 删除之间的竞态。
func (d *LogsDomain) AppendCall(ctx context.Context, record map[string]any) error {
	if d == nil || strings.TrimSpace(d.path) == "" {
		return &LogsWriteNotEnabledError{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if record == nil {
		return &LogsValidationError{Message: "call log record is nil"}
	}

	sanitized := SanitizeCallRecord(record)
	lineBytes, err := encodeJSONLLine(sanitized)
	if err != nil {
		return fmt.Errorf("logs: encode call record: %w", err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	if d.unavailableErr != nil {
		return &LogsUnavailableError{Err: fmt.Errorf("repository unavailable: %w", d.unavailableErr)}
	}
	path := strings.TrimSpace(d.path)
	if path == "" {
		return &LogsWriteNotEnabledError{}
	}

	raw, present, err := readRawLogs(path)
	if err != nil {
		return &LogsUnavailableError{Err: fmt.Errorf("logs read failed: %w", err)}
	}

	var buf bytes.Buffer
	if present && len(raw) > 0 {
		needSep := raw[len(raw)-1] != '\n'
		extra := len(lineBytes)
		if needSep {
			extra++
		}
		buf.Grow(len(raw) + extra)
		buf.Write(raw)
		if needSep {
			buf.WriteByte('\n')
		}
	} else {
		buf.Grow(len(lineBytes))
	}
	buf.Write(lineBytes)

	if _, _, err := d.commitLogsLocked(ctx, buf.Bytes(), raw, present); err != nil {
		return err
	}
	d.gen++
	return nil
}

// SanitizeCallRecord 对调用日志记录做递归深拷贝与严格脱敏：
//   - 补齐缺失的 id、time、type="call" 顶层字段；
//   - 屏蔽所有 token/cookie/password/secret/api_key/proxy userinfo；
//   - 屏蔽所有原始字节切片、data:image/* data URL、b64_json 及大段 base64 串。
func SanitizeCallRecord(record map[string]any) map[string]any {
	out := sanitizeLogMap(record)
	if id, _ := out["id"].(string); strings.TrimSpace(id) == "" {
		out["id"] = newCallLogID()
	}
	if typ, _ := out["type"].(string); strings.TrimSpace(typ) == "" {
		out["type"] = "call"
	}
	if ts, _ := out["time"].(string); strings.TrimSpace(ts) == "" {
		out["time"] = time.Now().In(callLogZone).Format("2006-01-02 15:04:05")
	}
	return out
}

func sanitizeLogMap(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for key, val := range in {
		out[key] = sanitizeLogField(key, val)
	}
	return out
}

func sanitizeLogField(key string, val any) any {
	if val == nil {
		return nil
	}
	lowerKey := strings.ToLower(strings.TrimSpace(key))

	if isImagePayloadLogKey(lowerKey) {
		if isEmptyLogValue(val) {
			return val
		}
		return "[REDACTED_IMAGE]"
	}
	if isProxyURLKey(lowerKey) {
		if str, ok := val.(string); ok {
			trimmed := strings.TrimSpace(str)
			if trimmed == "" {
				return ""
			}
			if strings.Contains(trimmed, "://") {
				return proxy.MaskProxyURL(trimmed)
			}
			return "[REDACTED]"
		}
		if !isEmptyLogValue(val) {
			return "[REDACTED]"
		}
		return val
	}
	if isCredentialLogKey(lowerKey) {
		if isEmptyLogValue(val) {
			return val
		}
		return "[REDACTED]"
	}

	switch typed := val.(type) {
	case []byte:
		if len(typed) == 0 {
			return ""
		}
		return "[REDACTED_BYTES]"
	case map[string]any:
		return sanitizeLogMap(typed)
	case map[string]string:
		m := make(map[string]any, len(typed))
		for k, v := range typed {
			m[k] = sanitizeLogField(k, v)
		}
		return m
	case []map[string]any:
		arr := make([]any, len(typed))
		for i, item := range typed {
			arr[i] = sanitizeLogMap(item)
		}
		return arr
	case []any:
		arr := make([]any, len(typed))
		for i, item := range typed {
			arr[i] = sanitizeLogField("", item)
		}
		return arr
	case []string:
		arr := make([]string, len(typed))
		for i, item := range typed {
			arr[i] = sanitizeLogString(item)
		}
		return arr
	case string:
		if lowerKey == "account_id" && opaqueTokenIDPattern.MatchString(strings.TrimSpace(typed)) {
			return strings.TrimSpace(typed)
		}
		return sanitizeLogString(typed)
	default:
		return val
	}
}

func sanitizeLogString(raw string) string {
	if raw == "" {
		return ""
	}
	trimmed := strings.TrimSpace(raw)
	lowerTrimmed := strings.ToLower(trimmed)
	if strings.HasPrefix(lowerTrimmed, "data:image/") {
		return "data:image/[REDACTED]"
	}
	if strings.HasPrefix(lowerTrimmed, "data:") && strings.Contains(lowerTrimmed, ";base64,") {
		return "data:[REDACTED_BASE64]"
	}
	if looksLikeBareBase64(trimmed) {
		return "[REDACTED_BASE64]"
	}

	cleaned := inlineDataImagePattern.ReplaceAllString(raw, "data:image/[REDACTED]")
	cleaned = inlineJSONB64Pattern.ReplaceAllString(cleaned, `${1}[REDACTED_IMAGE]${3}`)
	cleaned = proxy.MaskProxyCredentials(cleaned)
	cleaned = spaceSeparatedSecretPattern.ReplaceAllString(cleaned, "${1} [REDACTED]")
	cleaned = observability.RedactAuth(cleaned, 2000)
	cleaned = longOpaqueBlobPattern.ReplaceAllString(cleaned, "[REDACTED_BASE64]")
	return cleaned
}

func looksLikeBareBase64(value string) bool {
	if len(value) < 64 {
		return false
	}
	if len(value) >= 128 && isBase64AlphabetOnly(value) {
		return true
	}
	if len(value)%4 == 0 && strings.ContainsAny(value, "+/=") {
		if _, err := base64.StdEncoding.DecodeString(value); err == nil {
			return true
		}
	}
	return false
}

func isBase64AlphabetOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		isSym := c == '+' || c == '/' || c == '=' || c == '_' || c == '-'
		if !isAlphaNum && !isSym {
			return false
		}
	}
	return true
}

func isSafeMetadataLogKey(lowerKey string) bool {
	switch lowerKey {
	case "id", "time", "type", "summary",
		"api_key_id", "key_id", "key_name",
		"caller_id", "caller_name", "caller_kind",
		"account_id", "task_id", "request_id", "trace_id", "upstream_id",
		"proxy_source", "egress_mode", "egress_label",
		"channel", "channel_id", "line", "line_id", "model", "operation", "endpoint",
		"status", "http_status", "error_code", "failure_code", "stage",
		"duration_ms", "elapsed_ms", "retry_after_secs",
		"requested_count", "outbound_count", "succeeded_count", "replayed",
		"token_count", "tokens", "input_tokens", "output_tokens", "total_tokens",
		"prompt_tokens", "completion_tokens":
		return true
	default:
		return false
	}
}

func isImagePayloadLogKey(lowerKey string) bool {
	if lowerKey == "" {
		return false
	}
	switch lowerKey {
	case "b64_json", "image", "images", "mask", "image_bytes", "mask_bytes",
		"raw_image", "image_data", "data_url":
		return true
	}
	return strings.Contains(lowerKey, "base64") || strings.Contains(lowerKey, "b64")
}

func isProxyURLKey(lowerKey string) bool {
	return lowerKey == "proxy" || lowerKey == "proxy_url" || lowerKey == "resource_proxy_url" || lowerKey == "raw_proxy"
}

func isCredentialLogKey(lowerKey string) bool {
	if lowerKey == "" || isSafeMetadataLogKey(lowerKey) {
		return false
	}
	if lowerKey == "dx" {
		return true
	}
	for _, tok := range []string{
		"token", "cookie", "password", "passwd", "secret",
		"authorization", "bearer", "api_key", "apikey",
		"clearance", "passphrase", "access_key", "private_key", "credential",
	} {
		if strings.Contains(lowerKey, tok) {
			return true
		}
	}
	return false
}

func isEmptyLogValue(val any) bool {
	switch typed := val.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(typed) == ""
	case []byte:
		return len(typed) == 0
	case []any:
		return len(typed) == 0
	case []string:
		return len(typed) == 0
	case map[string]any:
		return len(typed) == 0
	default:
		return false
	}
}

func encodeJSONLLine(record map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(record); err != nil {
		return nil, err
	}
	raw := buf.Bytes()
	// json.Encoder.Encode 保证仅在末尾附加单个 '\n'，字符串内部换行均已转义为 \n。
	raw = bytes.TrimRight(raw, "\r\n")
	if bytes.ContainsAny(raw, "\r\n") {
		raw = bytes.ReplaceAll(raw, []byte{'\r'}, nil)
		raw = bytes.ReplaceAll(raw, []byte{'\n'}, []byte{' '})
	}
	raw = append(raw, '\n')
	return raw, nil
}

func newCallLogID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "call-" + strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return "call-" + hex.EncodeToString(buf[:])
}

var _ CallAppender = (*LogsDomain)(nil)

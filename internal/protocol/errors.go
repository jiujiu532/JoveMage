package protocol

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

type EnvelopeKind int

const (
	EnvelopeFastAPI EnvelopeKind = iota
	EnvelopeOpenAI
)

type ErrorBody struct {
	Status  int
	Kind    EnvelopeKind
	Payload any
}

// KindForPath 按请求路径选择错误信封：所有 /v1 与 /v1/* 统一使用 OpenAI 错误信封，
// 非 /v1 路径使用 FastAPI detail 信封。
func KindForPath(path string) EnvelopeKind {
	if path == "/v1" || strings.HasPrefix(path, "/v1/") {
		return EnvelopeOpenAI
	}
	return EnvelopeFastAPI
}

func MessageFromDetail(detail any) string {
	switch typed := detail.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			itemMap, ok := item.(map[string]any)
			if !ok {
				continue
			}
			locationParts, _ := itemMap["loc"].([]any)
			location := make([]string, 0, len(locationParts))
			for _, part := range locationParts {
				if fmt.Sprint(part) == "body" {
					continue
				}
				location = append(location, fmt.Sprint(part))
			}
			message := strings.TrimSpace(fmt.Sprint(itemMap["msg"]))
			if message == "" {
				continue
			}
			if len(location) > 0 {
				parts = append(parts, strings.Join(location, ".")+": "+message)
			} else {
				parts = append(parts, message)
			}
		}
		return strings.Join(parts, "; ")
	case map[string]any:
		if nested, ok := typed["error"]; ok {
			if message := messageFromValue(nested); message != "" {
				return message
			}
		}
		return messageFromValue(typed)
	default:
		return strings.TrimSpace(fmt.Sprint(detail))
	}
}

func messageFromValue(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		if message, ok := typed["message"].(string); ok && strings.TrimSpace(message) != "" {
			return strings.TrimSpace(message)
		}
		if nested, ok := typed["error"]; ok {
			return messageFromValue(nested)
		}
	}
	return ""
}

func defaultErrorType(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	default:
		if status >= 400 && status < 500 {
			return "invalid_request_error"
		}
		return "server_error"
	}
}

func defaultErrorCode(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "invalid_api_key"
	case http.StatusForbidden:
		return "permission_denied"
	case http.StatusTooManyRequests:
		return "rate_limit_exceeded"
	default:
		if status >= 400 && status < 500 {
			return "bad_request"
		}
		return "upstream_error"
	}
}

func OpenAIPayload(detail any, status int) map[string]any {
	message := MessageFromDetail(detail)
	if message == "" {
		message = "request failed"
	}
	errorType := defaultErrorType(status)
	code := any(defaultErrorCode(status))
	var param any
	if detailMap, ok := detail.(map[string]any); ok {
		if nested, ok := detailMap["error"].(map[string]any); ok {
			if nestedMessage := MessageFromDetail(nested); nestedMessage != "" {
				message = nestedMessage
			}
			if value := strings.TrimSpace(fmt.Sprint(nested["type"])); value != "" && value != "<nil>" {
				errorType = value
			}
			if _, exists := nested["param"]; exists {
				param = nested["param"]
			}
			if _, exists := nested["code"]; exists {
				code = nested["code"]
			}
		}
	}
	return map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errorType,
			"param":   param,
			"code":    code,
		},
	}
}

func FastAPIPayload(detail any) map[string]any {
	return map[string]any{"detail": detail}
}

func PayloadFor(path string, detail any, status int) any {
	switch KindForPath(path) {
	case EnvelopeOpenAI:
		return OpenAIPayload(detail, status)
	default:
		return FastAPIPayload(detail)
	}
}

func WriteJSON(w http.ResponseWriter, status int, payload any) {
	WriteJSONFor(w, http.MethodGet, status, payload)
}

func WriteJSONFor(w http.ResponseWriter, method string, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if strings.EqualFold(method, http.MethodHead) {
		return
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func WriteError(w http.ResponseWriter, r *http.Request, status int, detail any) {
	method := http.MethodGet
	path := ""
	if r != nil {
		method = r.Method
		if r.URL != nil {
			path = r.URL.Path
		}
	}
	WriteJSONFor(w, method, status, PayloadFor(path, detail, status))
}

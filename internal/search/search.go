// Package search 是 web-search 的最小本地闭环域：提供 provider 边界、tool 检测、
// 查询提取与 Python 兼容的答案/引用格式。它不访问网络；真实上游搜索由后续
// transport 切片接入，本切片只定义合同与纯函数，供 /v1/search 与 chat tool 复用。
package search

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// WebSearchToolTypes 对应 Python WEB_SEARCH_TOOL_TYPES。
var WebSearchToolTypes = map[string]struct{}{
	"web_search":                    {},
	"web_search_preview":            {},
	"web_search_preview_2025_03_11": {},
}

// SearchChatModelPrefixes 对应 Python SEARCH_CHAT_MODEL_PREFIXES。
var SearchChatModelPrefixes = []string{
	"gpt-4o-search-preview",
	"gpt-4o-mini-search-preview",
	"gpt-5-search-api",
}

// Source 是 web_search 结果的单条引用，形状对齐 Python normalized_sources。
type Source struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

// Result 携带上游搜索返回的 Python 兼容原始字典。Raw 是 /v1/search 响应体
// 的来源（answer/sources/image_groups/...），Answer/Sources 供 tool 格式化读取。
// Raw 不得包含 access/refresh token、cookie、password 或代理凭据；写 provider 的
// 责任是保证这些字段只保留非敏感内容，HTTP 层仍会整体过 SanitizeValue。
type Result struct {
	Raw map[string]any
}

func (r Result) Answer() string {
	return strings.TrimSpace(stringify(r.Raw["answer"]))
}

func (r Result) Sources() []Source {
	return NormalizedSources(r.Raw["sources"])
}

// Response 返回 Raw 的浅拷贝，供 /v1/search 写入响应；调用方负责添加
// _account_email 并做脱敏。
func (r Result) Response() map[string]any {
	if r.Raw == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(r.Raw))
	for key, value := range r.Raw {
		out[key] = value
	}
	return out
}

func (r Result) AccountEmail() string {
	if value, ok := r.Raw["_account_email"].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

// Provider 是 web-search 的最小上游边界。实现必须尊重 ctx 取消/超时；不得把
// 凭据写入 Result.Raw。
type Provider interface {
	Search(ctx context.Context, query string) (Result, error)
}

// HasWebSearchTool 检查 tools 列表或 tool_choice 是否包含 web_search 类型。
func HasWebSearchTool(payload map[string]any) bool {
	if tools, ok := payload["tools"].([]any); ok {
		for _, tool := range tools {
			if isWebSearchType(toolType(tool)) {
				return true
			}
		}
	}
	if choice, ok := payload["tool_choice"].(map[string]any); ok {
		return isWebSearchType(toolType(choice))
	}
	return false
}

// IsWebSearchChatRequest 对应 Python is_web_search_chat_request：命中 web_search
// tool、web_search_options 或 search-preview 模型前缀即视为 web-search 聊天请求。
func IsWebSearchChatRequest(payload map[string]any) bool {
	model := strings.TrimSpace(stringify(payload["model"]))
	if HasWebSearchTool(payload) {
		return true
	}
	if _, ok := payload["web_search_options"].(map[string]any); ok {
		return true
	}
	for _, prefix := range SearchChatModelPrefixes {
		if model == prefix || strings.HasPrefix(model, prefix+"-") {
			return true
		}
	}
	return false
}

// HasUnsupportedTools 对应 Python has_unsupported_tools：tools 中存在不属于
// allowed 的类型时返回 true（此时 Python 走普通文本聊天并注入 tool 不可用提示，
// 而不执行 web search）。
func HasUnsupportedTools(payload map[string]any, allowed map[string]struct{}) bool {
	tools, ok := payload["tools"].([]any)
	if !ok {
		return false
	}
	for _, tool := range tools {
		object, ok := tool.(map[string]any)
		if !ok {
			continue
		}
		kind := toolType(object)
		if kind == "" {
			continue
		}
		if _, ok := allowed[kind]; !ok {
			return true
		}
	}
	return false
}

// SearchQueryFromMessages 返回最后一条 user 消息的纯文本，对齐 Python
// search_query_from_messages。
func SearchQueryFromMessages(messages []ChatMessage) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if !strings.EqualFold(strings.TrimSpace(messages[i].Role), "user") {
			continue
		}
		text := messageText(messages[i].Content)
		if text != "" {
			return text
		}
	}
	return ""
}

// ChatMessage 是 search 包自己声明的消息形状，避免依赖 channels 包。
type ChatMessage struct {
	Role    string
	Content any
}

// NormalizedSources 对齐 Python normalized_sources：只保留 title/url/snippet，
// 去重并跳过空 url。
func NormalizedSources(value any) []Source {
	items, ok := value.([]any)
	if !ok {
		if typed, ok := value.([]Source); ok {
			out := make([]Source, 0, len(typed))
			seen := map[string]struct{}{}
			for _, source := range typed {
				if strings.TrimSpace(source.URL) == "" {
					continue
				}
				if _, dup := seen[source.URL]; dup {
					continue
				}
				seen[source.URL] = struct{}{}
				out = append(out, source)
			}
			return out
		}
		return nil
	}
	out := make([]Source, 0, len(items))
	seen := map[string]struct{}{}
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			continue
		}
		url := strings.TrimSpace(stringify(object["url"]))
		title := strings.TrimSpace(stringify(object["title"]))
		snippet := strings.TrimSpace(stringify(object["snippet"]))
		if url == "" {
			continue
		}
		if _, dup := seen[url]; dup {
			continue
		}
		seen[url] = struct{}{}
		out = append(out, Source{Title: title, URL: url, Snippet: snippet})
	}
	return out
}

// TextWithURLCitations 对齐 Python text_with_url_citations：把答案文本与引用
// 合并为可读文本，并返回 url_citation 注释（start_index/end_index 使用 rune
// 下标以匹配 Python 的 code point 长度语义）。
func TextWithURLCitations(result Result) (string, []map[string]any) {
	text := cleanSearchText(result.Answer())
	var annotations []map[string]any
	sources := result.Sources()
	if len(sources) > 0 {
		text = strings.TrimRight(text, " \t\n")
		if text != "" {
			text += "\n\n"
		}
		text += "Sources:\n"
		for index, source := range sources {
			title := source.Title
			if title == "" {
				title = source.URL
			}
			linePrefix := fmt.Sprintf("%d. %s", index+1, title)
			text += linePrefix
			if source.URL != "" {
				if source.Title != "" {
					text += " - "
				}
				start := runeLen(text)
				text += source.URL
				annotations = append(annotations, map[string]any{
					"type":       "url_citation",
					"start_index": start,
					"end_index":   runeLen(text),
					"url":         source.URL,
					"title":       firstNonEmptyString(source.Title, source.URL),
				})
			}
			text += "\n"
		}
	}
	return strings.TrimSpace(text), annotations
}

// ChatCompletionAnnotations 把 TextWithURLCitations 返回的内部注释转换为
// OpenAI chat.completion 的 message.annotations 形状，对齐 Python
// chat_completion_annotations。
func ChatCompletionAnnotations(annotations []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(annotations))
	for _, item := range annotations {
		if stringify(item["type"]) != "url_citation" {
			continue
		}
		out = append(out, map[string]any{
			"type": "url_citation",
			"url_citation": map[string]any{
				"start_index": item["start_index"],
				"end_index":   item["end_index"],
				"url":         item["url"],
				"title":       item["title"],
			},
		})
	}
	return out
}

// ---- 内部纯函数 ----

func toolType(tool any) string {
	object, ok := tool.(map[string]any)
	if !ok {
		return ""
	}
	return strings.TrimSpace(stringify(object["type"]))
}

func isWebSearchType(kind string) bool {
	_, ok := WebSearchToolTypes[kind]
	return ok
}

func messageText(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case []any:
		var parts []string
		for _, item := range typed {
			var text string
			switch itemTyped := item.(type) {
			case string:
				text = strings.TrimSpace(itemTyped)
			case map[string]any:
				text = strings.TrimSpace(stringify(firstNonEmptyValue(itemTyped["text"], itemTyped["input_text"])))
			}
			if text != "" {
				parts = append(parts, text)
			}
		}
		return strings.TrimSpace(strings.Join(parts, "\n"))
	case []map[string]any:
		var parts []string
		for _, item := range typed {
			text := strings.TrimSpace(stringify(firstNonEmptyValue(item["text"], item["input_text"])))
			if text != "" {
				parts = append(parts, text)
			}
		}
		return strings.TrimSpace(strings.Join(parts, "\n"))
	default:
		return strings.TrimSpace(stringify(value))
	}
}

var (
	searchAnnotationRe    = regexp.MustCompile("([^]*)")
	searchAnnotationTailRe = regexp.MustCompile("[^]*$")
	searchTrailingPunctRe = regexp.MustCompile(`\s+([.,;:!?])`)
)

func cleanSearchText(text string) string {
	text = searchAnnotationRe.ReplaceAllStringFunc(text, replaceSearchAnnotation)
	text = searchAnnotationTailRe.ReplaceAllString(text, "")
	text = searchTrailingPunctRe.ReplaceAllString(text, "$1")
	return strings.TrimSpace(text)
}

var searchDigitsRe = regexp.MustCompile(`^\d+$`)

func replaceSearchAnnotation(match string) string {
	sub := searchAnnotationRe.FindStringSubmatch(match)
	if len(sub) < 2 {
		return ""
	}
	parts := strings.Split(sub[1], "")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	kind := strings.ToLower(firstString(parts))
	data := parts[1:]
	if kind == "url" {
		label := firstString(data)
		url := secondString(data)
		if label != "" && (strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://")) {
			return label + " (" + url + ")"
		}
		return firstNonEmptyString(label, url)
	}
	return readableAnnotationPart(data)
}

func readableAnnotationPart(parts []string) string {
	for _, part := range parts {
		value := strings.TrimSpace(part)
		lower := strings.ToLower(value)
		if value != "" && !strings.HasPrefix(lower, "turn") && !strings.HasPrefix(lower, "source") && !searchDigitsRe.MatchString(value) {
			return value
		}
	}
	return ""
}

func firstNonEmptyValue(values ...any) any {
	for _, value := range values {
		if strings.TrimSpace(stringify(value)) != "" {
			return value
		}
	}
	return nil
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func firstString(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func secondString(values []string) string {
	if len(values) < 2 {
		return ""
	}
	return values[1]
}

func stringify(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		return strings.TrimSpace(fmt.Sprint(typed))
	}
}

func runeLen(value string) int {
	return utf8.RuneCountInString(value)
}

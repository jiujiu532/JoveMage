package search

import (
	"strings"
	"testing"
)

func TestHasWebSearchTool(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		payload map[string]any
		want    bool
	}{
		{name: "tools list web_search", payload: map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}, want: true},
		{name: "tools list preview", payload: map[string]any{"tools": []any{map[string]any{"type": "web_search_preview"}}}, want: true},
		{name: "tools list dated preview", payload: map[string]any{"tools": []any{map[string]any{"type": "web_search_preview_2025_03_11"}}}, want: true},
		{name: "tool_choice", payload: map[string]any{"tool_choice": map[string]any{"type": "web_search"}}, want: true},
		{name: "other tool", payload: map[string]any{"tools": []any{map[string]any{"type": "function"}}}, want: false},
		{name: "empty", payload: map[string]any{}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasWebSearchTool(tc.payload); got != tc.want {
				t.Fatalf("HasWebSearchTool(%#v) = %v, want %v", tc.payload, got, tc.want)
			}
		})
	}
}

func TestIsWebSearchChatRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		payload map[string]any
		want    bool
	}{
		{name: "search tool", payload: map[string]any{"model": "gpt-5", "tools": []any{map[string]any{"type": "web_search"}}}, want: true},
		{name: "web_search_options", payload: map[string]any{"model": "gpt-5", "web_search_options": map[string]any{}}, want: true},
		{name: "search model prefix", payload: map[string]any{"model": "gpt-4o-search-preview"}, want: true},
		{name: "search model suffixed", payload: map[string]any{"model": "gpt-5-search-api"}, want: true},
		{name: "plain model no tool", payload: map[string]any{"model": "gpt-5"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsWebSearchChatRequest(tc.payload); got != tc.want {
				t.Fatalf("IsWebSearchChatRequest(%#v) = %v, want %v", tc.payload, got, tc.want)
			}
		})
	}
}

func TestHasUnsupportedTools(t *testing.T) {
	t.Parallel()
	allowed := WebSearchToolTypes
	if HasUnsupportedTools(map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}, allowed) {
		t.Fatal("web_search must be allowed")
	}
	if !HasUnsupportedTools(map[string]any{"tools": []any{map[string]any{"type": "function"}}}, allowed) {
		t.Fatal("function must be unsupported")
	}
	if HasUnsupportedTools(map[string]any{}, allowed) {
		t.Fatal("no tools must not be unsupported")
	}
}

func TestSearchQueryFromMessages(t *testing.T) {
	t.Parallel()
	messages := []ChatMessage{
		{Role: "system", Content: "you are helpful"},
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "reply"},
		{Role: "user", Content: []any{map[string]any{"type": "text", "text": "second query"}}},
	}
	if got := SearchQueryFromMessages(messages); got != "second query" {
		t.Fatalf("query = %q, want second query", got)
	}
	if got := SearchQueryFromMessages([]ChatMessage{{Role: "assistant", Content: "no user"}}); got != "" {
		t.Fatalf("query = %q, want empty", got)
	}
}

func TestNormalizedSourcesDedupeAndSkipEmpty(t *testing.T) {
	t.Parallel()
	raw := []any{
		map[string]any{"title": "A", "url": "https://a.example", "snippet": "a", "source_type": "web"},
		map[string]any{"title": "A", "url": "https://a.example", "snippet": "dup"},
		map[string]any{"title": "", "url": "", "snippet": "no url"},
		"not a map",
	}
	sources := NormalizedSources(raw)
	if len(sources) != 1 {
		t.Fatalf("sources = %#v, want exactly 1", sources)
	}
	if sources[0].URL != "https://a.example" || sources[0].Title != "A" {
		t.Fatalf("source = %#v", sources[0])
	}
}

func TestTextWithURLCitations(t *testing.T) {
	t.Parallel()
	result := Result{Raw: map[string]any{
		"answer": "Go is a programming language.",
		"sources": []any{
			map[string]any{"title": "Go", "url": "https://go.dev", "snippet": "site"},
		},
	}}
	text, annotations := TextWithURLCitations(result)
	if !strings.Contains(text, "Go is a programming language.") {
		t.Fatalf("text = %q", text)
	}
	if !strings.Contains(text, "Sources:\n1. Go - https://go.dev") {
		t.Fatalf("text = %q", text)
	}
	if len(annotations) != 1 {
		t.Fatalf("annotations = %#v", annotations)
	}
	item := annotations[0]
	if item["url"] != "https://go.dev" || item["title"] != "Go" {
		t.Fatalf("annotation = %#v", item)
	}
	start, _ := item["start_index"].(int)
	end, _ := item["end_index"].(int)
	if end <= start || end-start != len("https://go.dev") {
		t.Fatalf("annotation indices start=%d end=%d", start, end)
	}

	text, annotations = TextWithURLCitations(Result{Raw: map[string]any{"answer": "", "sources": []any{}}})
	if text != "" || len(annotations) != 0 {
		t.Fatalf("empty text = %q annotations = %#v", text, annotations)
	}
}

func TestChatCompletionAnnotations(t *testing.T) {
	t.Parallel()
	inner := []map[string]any{
		{"type": "url_citation", "start_index": 1, "end_index": 2, "url": "https://go.dev", "title": "Go"},
		{"type": "other", "start_index": 0, "end_index": 0},
	}
	out := ChatCompletionAnnotations(inner)
	if len(out) != 1 {
		t.Fatalf("out = %#v", out)
	}
	urlCitation, ok := out[0]["url_citation"].(map[string]any)
	if !ok || urlCitation["url"] != "https://go.dev" {
		t.Fatalf("annotation = %#v", out[0])
	}
}

func TestCleanSearchTextAnnotations(t *testing.T) {
	t.Parallel()
	text := "Answer with urlGohttps://go.dev here and tail broken"
	cleaned := cleanSearchText(text)
	if strings.Contains(cleaned, "") || strings.Contains(cleaned, "") {
		t.Fatalf("cleaned = %q", cleaned)
	}
	if !strings.Contains(cleaned, "https://go.dev") {
		t.Fatalf("cleaned = %q", cleaned)
	}
}

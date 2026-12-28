package storage

import (
	"math"
	"testing"
)

func TestProjectValue_TypedStringSliceAndMapSliceRedaction(t *testing.T) {
	t.Parallel()

	origProxies := []string{
		"http://alice:secret-pass@10.0.0.1:8080",
		"socks5://bob:top-secret@proxy.internal:1080",
		"direct",
	}
	origChildren := []map[string]any{
		{
			"id":            "child-1",
			"access_token":  "sk-child-secret-1",
			"refresh_token": "rt-child-secret-1",
			"proxy":         "http://u1:p1@127.0.0.1:8888",
			"label":         "keep-1",
		},
		{
			"id":            "child-2",
			"session_token": "st-child-secret-2",
			"label":         "keep-2",
		},
	}

	// 1. 直接验证 projectValue 对 []string 与 []map[string]any 返回全新脱敏切片且不修改输入。
	gotProxies, ok := projectValue("fallback_proxies", origProxies).([]string)
	if !ok || len(gotProxies) != 3 {
		t.Fatalf("expected []string of len 3, got %T %#v", gotProxies, gotProxies)
	}
	if gotProxies[0] != "http://[REDACTED]@10.0.0.1:8080" ||
		gotProxies[1] != "socks5://[REDACTED]@proxy.internal:1080" ||
		gotProxies[2] != "direct" {
		t.Fatalf("[]string proxy credentials not masked: %#v", gotProxies)
	}
	if origProxies[0] != "http://alice:secret-pass@10.0.0.1:8080" {
		t.Fatalf("projectValue mutated input []string: %#v", origProxies)
	}

	gotChildren, ok := projectValue("items", origChildren).([]map[string]any)
	if !ok || len(gotChildren) != 2 {
		t.Fatalf("expected []map[string]any of len 2, got %T %#v", gotChildren, gotChildren)
	}
	if gotChildren[0]["access_token"] != "[REDACTED]" ||
		gotChildren[0]["refresh_token"] != "[REDACTED]" ||
		gotChildren[0]["proxy"] != "http://[REDACTED]@127.0.0.1:8888" ||
		gotChildren[0]["label"] != "keep-1" {
		t.Fatalf("[]map[string]any child[0] not properly projected: %#v", gotChildren[0])
	}
	if gotChildren[1]["session_token"] != "[REDACTED]" || gotChildren[1]["label"] != "keep-2" {
		t.Fatalf("[]map[string]any child[1] not properly projected: %#v", gotChildren[1])
	}
	if origChildren[0]["access_token"] != "sk-child-secret-1" {
		t.Fatalf("projectValue mutated input []map[string]any: %#v", origChildren[0])
	}

	// 2. 验证当 cloneMap 因不可 JSON 序列化值（如 NaN）回退浅拷贝保留 []string / []map[string]any 原生类型时，
	//    ProjectRecord 依然能完整脱敏且绝不修改原始切片。
	rawWithNaN := map[string]any{
		"metric":  math.NaN(),
		"proxies": origProxies,
		"items":   origChildren,
		"tokens":  []string{"tok-a", "tok-b"},
		"secrets": []map[string]any{{"k": "v"}},
	}
	projected := ProjectRecord(rawWithNaN)
	pProxies, ok := projected["proxies"].([]string)
	if !ok || pProxies[0] != "http://[REDACTED]@10.0.0.1:8080" {
		t.Fatalf("ProjectRecord fallback []string not masked: %T %#v", projected["proxies"], projected["proxies"])
	}
	pItems, ok := projected["items"].([]map[string]any)
	if !ok || pItems[0]["access_token"] != "[REDACTED]" {
		t.Fatalf("ProjectRecord fallback []map[string]any not redacted: %T %#v", projected["items"], projected["items"])
	}
	if projected["tokens"] != "[REDACTED]" || projected["secrets"] != "[REDACTED]" {
		t.Fatalf("secret-keyed non-empty slices must redact to [REDACTED]: tokens=%#v secrets=%#v",
			projected["tokens"], projected["secrets"])
	}
}

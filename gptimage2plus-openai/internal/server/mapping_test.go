package server

import "testing"

func TestMapSize(t *testing.T) {
	cases := map[string]string{
		"":           "1024x1024",
		"1024x1024":  "1024x1024",
		"1:1":        "1024x1024",
		"square":     "1024x1024",
		"portrait":   "1024x1536",
		"1024x1536":  "1024x1536",
		"9:16":       "1024x1536",
		"landscape":  "1536x1024",
		"16:9":       "1536x1024",
		"1792x1024":  "1536x1024",
		"1024x1792":  "1024x1536",
		"auto":       "auto",
		"800x600":    "1536x1024", // 4:3 closer to landscape than square? 1.333 vs 1.5 landscape / 1.0 square
	}
	for in, want := range cases {
		got := mapSize(in, "1024x1024")
		if got != want {
			t.Errorf("mapSize(%q)=%q want %q", in, got, want)
		}
	}
}

func TestMapQuality(t *testing.T) {
	cases := map[string]string{
		"":         "medium",
		"standard": "medium",
		"hd":       "high",
		"low":      "low",
		"fast":     "low",
		"high":     "high",
		"中":        "medium",
	}
	for in, want := range cases {
		got := mapQuality(in, "medium")
		if got != want {
			t.Errorf("mapQuality(%q)=%q want %q", in, got, want)
		}
	}
}

func TestMapToolSlug(t *testing.T) {
	if got := mapToolSlug("", "text-to-image", false); got != "text-to-image" {
		t.Fatalf("text: %s", got)
	}
	if got := mapToolSlug("", "", true); got != "ai-image-editor" {
		t.Fatalf("edit: %s", got)
	}
	if got := mapToolSlug("logo-generator", "text-to-image", false); got != "logo-generator" {
		t.Fatalf("custom: %s", got)
	}
}

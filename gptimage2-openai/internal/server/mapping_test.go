package server

import "testing"

func TestMapSize(t *testing.T) {
	cases := map[string]string{
		"1024x1024": "1:1",
		"1792x1024": "16:9",
		"1024x1792": "9:16",
		"1:1":       "1:1",
		"16:9":      "16:9",
		"9:16":      "9:16",
		"1:2":       "1:2",
		"2:1":       "2:1",
		"3:2":       "3:2",
		"2:3":       "2:3",
		"3:4":       "3:4",
		"4:3":       "4:3",
		"4:5":       "4:5",
		"5:4":       "5:4",
		"9:21":      "9:21",
		"21:9":      "21:9",
		"auto":      "auto",
		"":          "1:1",
		// snap uncommon ratios (nearest by aspect value: 1.6 → 3:2)
		"16:10": "3:2",
	}
	for in, want := range cases {
		if got := mapSize(in, "1:1"); got != want {
			t.Fatalf("mapSize(%q)=%q want %q", in, got, want)
		}
	}
}

func TestMapQuality(t *testing.T) {
	if mapQuality("standard", "medium") != "medium" {
		t.Fatal("standard")
	}
	if mapQuality("hd", "medium") != "high" {
		t.Fatal("hd")
	}
	if mapQuality("low", "medium") != "low" {
		t.Fatal("low")
	}
}

func TestMapResolution(t *testing.T) {
	if mapResolution("1K", "1K") != "1K" {
		t.Fatal("1K")
	}
	if mapResolution("4k", "1K") != "4K" {
		t.Fatal("4k")
	}
}

func TestNormalizeModel(t *testing.T) {
	if normalizeModel("dall-e-3", "gpt-image-2") != "gpt-image-2" {
		t.Fatal("dall-e-3")
	}
	if normalizeModel("evolink/gpt-image-2", "x") != "gpt-image-2" {
		t.Fatal("prefix")
	}
}

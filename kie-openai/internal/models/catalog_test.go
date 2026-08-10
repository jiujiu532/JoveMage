package models

import "testing"

func TestResolve(t *testing.T) {
	cases := []struct {
		in, wantPublic, wantT2I string
	}{
		{"gpt-image-2", "gpt-image-2", "gpt-image-2-text-to-image"},
		{"dall-e-3", "gpt-image-2", "gpt-image-2-text-to-image"},
		{"nano-banana", "nano-banana", "nano-banana-2"},
		{"nano-banana-2", "nano-banana-2", "nano-banana-2"},
		{"nano-banana-pro", "nano-banana-pro", "nano-banana-pro"},
		{"flux-2", "flux-2", "flux-2/flex-text-to-image"},
		{"flux-2-flex", "flux-2-flex", "flux-2/flex-text-to-image"},
		{"kie/gpt-image-2", "gpt-image-2", "gpt-image-2-text-to-image"},
	}
	for _, c := range cases {
		s, ok := Resolve(c.in)
		if !ok {
			t.Fatalf("Resolve(%q) failed", c.in)
		}
		if s.PublicID != c.wantPublic {
			t.Errorf("Resolve(%q).PublicID=%q want %q", c.in, s.PublicID, c.wantPublic)
		}
		if s.T2I != c.wantT2I {
			t.Errorf("Resolve(%q).T2I=%q want %q", c.in, s.T2I, c.wantT2I)
		}
	}
}

func TestClampResolution(t *testing.T) {
	if got := ClampResolution("4K", "2K"); got != "2K" {
		t.Fatalf("clamp 4K under 2K max = %s", got)
	}
	if got := ClampResolution("2K", "4K"); got != "2K" {
		t.Fatalf("2K under 4K max = %s", got)
	}
	if got := ClampResolution("", "4K"); got != "1K" {
		t.Fatalf("empty = %s", got)
	}
}

func TestRuntimeModel(t *testing.T) {
	s, _ := Resolve("gpt-image-2")
	if s.RuntimeModel(false) != "gpt-image-2-text-to-image" {
		t.Fatal(s.RuntimeModel(false))
	}
	if s.RuntimeModel(true) != "gpt-image-2-image-to-image" {
		t.Fatal(s.RuntimeModel(true))
	}
}

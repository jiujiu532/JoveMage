package version

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadFallsBackWhenMissing(t *testing.T) {
	t.Parallel()
	if got := Read(filepath.Join(t.TempDir(), "VERSION")); got != Fallback {
		t.Fatalf("got %q", got)
	}
}

func TestReadTrimsFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "VERSION")
	if err := os.WriteFile(path, []byte(" 0.9.1 \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Read(path); got != "0.9.1" {
		t.Fatalf("got %q", got)
	}
}

func TestResolveKeepsExplicitVersionFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	explicit := filepath.Join(dir, "custom.VERSION")
	if err := os.WriteFile(explicit, []byte("9.9.9"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Resolve(explicit); got != explicit {
		t.Fatalf("absolute path should stay, got %q", got)
	}
	rel := filepath.Join(".", "custom.VERSION")
	if got := Resolve(rel); got != rel {
		t.Fatalf("explicit relative path should stay, got %q", got)
	}
}

func TestResolveBareNameUsesSearchRootsNotCWDOnly(t *testing.T) {
	t.Parallel()
	exeDir := t.TempDir()
	cwd := t.TempDir()
	path := filepath.Join(exeDir, "VERSION")
	if err := os.WriteFile(path, []byte("1.2.3"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := resolveFrom("VERSION", []string{exeDir, cwd})
	if got != path {
		t.Fatalf("resolved %q, want %q", got, path)
	}
	if Read(got) != "1.2.3" {
		t.Fatalf("read %q", Read(got))
	}
}

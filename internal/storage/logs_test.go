package storage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadJSONLLogsSkipsMalformedAndIncompleteLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs.jsonl")
	data := "{\"id\":\"old\",\"time\":\"2026-08-28 10:00:00\",\"type\":\"call\"}\n" +
		"not-json\n" +
		"{\"time\":\"2026-08-28 11:00:00\",\"type\":\"call\"}\n" +
		"{\"id\":\"partial\"}"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	items, present := ReadJSONLLogs(path)
	if !present || len(items) != 2 {
		t.Fatalf("present=%v items=%#v", present, items)
	}
	if items[0]["id"] != "old" || items[1]["id"] == "" {
		t.Fatalf("unexpected ids: %#v", items)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestReadJSONLLogsEmptyAndMissing(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "logs.jsonl")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	items, present := ReadJSONLLogs(empty)
	if !present || len(items) != 0 {
		t.Fatalf("empty present=%v items=%#v", present, items)
	}
	items, present = ReadJSONLLogs(filepath.Join(t.TempDir(), "missing.jsonl"))
	if present || len(items) != 0 {
		t.Fatalf("missing present=%v items=%#v", present, items)
	}
}

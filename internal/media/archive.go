package media

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

var (
	ErrArchiveEmpty     = errors.New("no images found")
	ErrArchiveTraversal = errors.New("zip entry escapes archive")
	ErrArchiveDuplicate = errors.New("duplicate zip entry")
)

type ArchiveEntry struct {
	Name    string
	Payload []byte
}

func ArchiveZIP(entries []ArchiveEntry) ([]byte, error) {
	buf := &bytes.Buffer{}
	zw := zip.NewWriter(buf)
	used := map[string]struct{}{}
	added := 0
	for _, entry := range entries {
		name, err := safeArchiveName(entry.Name)
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if _, exists := used[name]; exists {
			_ = zw.Close()
			return nil, fmt.Errorf("%w: %s", ErrArchiveDuplicate, name)
		}
		writer, err := zw.Create(name)
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if _, err := writer.Write(entry.Payload); err != nil {
			_ = zw.Close()
			return nil, err
		}
		used[name] = struct{}{}
		added++
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if added == 0 {
		return nil, ErrArchiveEmpty
	}
	return buf.Bytes(), nil
}

func ArchivePaths(store BlobStore, rels []string) ([]byte, error) {
	if store == nil {
		return nil, errors.New("blob store is required")
	}
	entries := make([]ArchiveEntry, 0, len(rels))
	for _, rel := range rels {
		normalized, err := NormalizeRelativePath(rel)
		if err != nil {
			return nil, err
		}
		payload, err := store.Get(normalized)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return nil, err
		}
		entries = append(entries, ArchiveEntry{Name: path.Base(normalized), Payload: payload})
	}
	return ArchiveZIP(entries)
}

func ValidateZIP(payload []byte) error {
	reader, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		return err
	}
	seen := map[string]struct{}{}
	for _, file := range reader.File {
		name, err := NormalizeRelativePath(file.Name)
		if err != nil {
			return fmt.Errorf("%w: %s", ErrArchiveTraversal, file.Name)
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("%w: %s", ErrArchiveDuplicate, name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

func CopyZIPEntry(w io.Writer, file *zip.File) error {
	reader, err := file.Open()
	if err != nil {
		return err
	}
	defer reader.Close()
	_, err = io.Copy(w, reader)
	return err
}

func safeArchiveName(raw string) (string, error) {
	value := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if value == "" {
		return "", ErrArchiveTraversal
	}
	if strings.Contains(value, "/") || strings.Contains(value, "..") {
		return "", ErrArchiveTraversal
	}
	base := path.Base(value)
	if base == "." || base == ".." {
		return "", ErrArchiveTraversal
	}
	if _, err := NormalizeRelativePath(base); err != nil {
		return "", ErrArchiveTraversal
	}
	return base, nil
}

package media

import (
	"crypto/md5"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

type BlobStore interface {
	Save(rel string, payload []byte) error
	Get(rel string) ([]byte, error)
	Exists(rel string) bool
	Delete(rel string) error
	Stat(rel string) (os.FileInfo, error)
	Root() string
}

type LocalBlobStore struct {
	root string
}

func NewLocalBlobStore(root string) (*LocalBlobStore, error) {
	absRoot, err := absCleanRoot(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return nil, err
	}
	return &LocalBlobStore{root: absRoot}, nil
}

func (s *LocalBlobStore) Root() string { return s.root }

func (s *LocalBlobStore) Save(rel string, payload []byte) error {
	target, err := ResolveUnderRoot(s.root, rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(target)
		if err2 := os.Rename(tmp, target); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	return nil
}

func (s *LocalBlobStore) Get(rel string) ([]byte, error) {
	target, err := ResolveUnderRoot(s.root, rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrPathEscape
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotFound
	}
	return os.ReadFile(target)
}

func (s *LocalBlobStore) Exists(rel string) bool {
	target, err := ResolveUnderRoot(s.root, rel)
	if err != nil {
		return false
	}
	info, err := os.Lstat(target)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0
}

func (s *LocalBlobStore) Delete(rel string) error {
	target, err := ResolveUnderRoot(s.root, rel)
	if err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (s *LocalBlobStore) Stat(rel string) (os.FileInfo, error) {
	target, err := ResolveUnderRoot(s.root, rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrNotFound
	}
	return info, nil
}

func (s *LocalBlobStore) Open(rel string) (*os.File, error) {
	target, err := ResolveUnderRoot(s.root, rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrNotFound
	}
	return os.Open(target)
}

func CopyTo(w io.Writer, r io.Reader) error {
	_, err := io.Copy(w, r)
	return err
}

// StableRelativePath 生成 YYYY/MM/DD/<unix>_<md5><ext> 相对路径，日期按北京时间。
func StableRelativePath(payload []byte, now time.Time, ext string) string {
	if now.IsZero() {
		now = time.Now()
	}
	local := now.In(beijing)
	ext = strings.ToLower(strings.TrimSpace(ext))
	if ext == "" {
		ext = ".png"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	sum := md5.Sum(payload)
	name := fmt.Sprintf("%d_%x%s", local.Unix(), sum, ext)
	return path.Join(local.Format("2006"), local.Format("01"), local.Format("02"), name)
}

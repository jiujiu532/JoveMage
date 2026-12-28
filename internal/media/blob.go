package media

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// ErrBlobVerifyFailed 表示本地文件原子落盘后回读的长度或 SHA-256 摘要校验失败。
var ErrBlobVerifyFailed = errors.New("media: blob readback verification failed")

// VerifiedBlobStore 是支持原子落盘并回读核验的可选 BlobStore 扩展接口。
type VerifiedBlobStore interface {
	BlobStore
	SaveAndVerify(rel string, payload []byte, expectedSHA256 string) error
}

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

// NewLazyLocalBlobStore 构造惰性本地图片存储：初始化时不预先创建磁盘目录，
// 读路径在目录尚不存在时安全返回 ErrNotFound，首次 Save 时自动创建目标子目录。
func NewLazyLocalBlobStore(root string) (*LocalBlobStore, error) {
	absRoot, err := absCleanRoot(root)
	if err != nil {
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
	tmpFile, err := os.CreateTemp(filepath.Dir(target), ".jm-blob-*.tmp")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	cleanupTmp := func() {
		_ = os.Remove(tmp)
	}
	if _, err := tmpFile.Write(payload); err != nil {
		_ = tmpFile.Close()
		cleanupTmp()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		cleanupTmp()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		cleanupTmp()
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		// Windows 等平台忽略非致命权限设置差异
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(target)
		if err2 := os.Rename(tmp, target); err2 != nil {
			cleanupTmp()
			return err2
		}
	}
	return nil
}

// SaveAndVerify 将字节原子落盘后重新打开目标文件流式回读校验长度与 SHA-256，
// 任何写入或回读不符均清理残留文件并返回错误，防止磁盘满/半写入被误判为成功。
func (s *LocalBlobStore) SaveAndVerify(rel string, payload []byte, expectedSHA256 string) error {
	if s == nil {
		return errors.New("media: local blob store is nil")
	}
	wantSHA := strings.ToLower(strings.TrimSpace(expectedSHA256))
	payloadSum := sha256.Sum256(payload)
	payloadHex := hex.EncodeToString(payloadSum[:])
	if wantSHA == "" {
		wantSHA = payloadHex
	} else if wantSHA != payloadHex {
		return fmt.Errorf("%w: payload digest mismatch before write", ErrBlobVerifyFailed)
	}

	if err := s.Save(rel, payload); err != nil {
		return err
	}

	f, err := s.Open(rel)
	if err != nil {
		_ = s.Delete(rel)
		return fmt.Errorf("%w: reopen failed: %v", ErrBlobVerifyFailed, err)
	}
	hasher := sha256.New()
	written, copyErr := io.Copy(hasher, f)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		_ = s.Delete(rel)
		if copyErr != nil {
			return fmt.Errorf("%w: readback failed: %v", ErrBlobVerifyFailed, copyErr)
		}
		return fmt.Errorf("%w: close failed: %v", ErrBlobVerifyFailed, closeErr)
	}
	actualHex := hex.EncodeToString(hasher.Sum(nil))
	if written != int64(len(payload)) || actualHex != wantSHA {
		_ = s.Delete(rel)
		return fmt.Errorf("%w: expected size=%d sha256=%s, got size=%d sha256=%s",
			ErrBlobVerifyFailed, len(payload), wantSHA, written, actualHex)
	}
	return nil
}

// SaveAndVerifyBlob 对任意 BlobStore 执行原子落盘与回读完整性校验。
func SaveAndVerifyBlob(store BlobStore, rel string, payload []byte, expectedSHA256 string) error {
	if store == nil {
		return errors.New("media: blob store is nil")
	}
	if verified, ok := store.(VerifiedBlobStore); ok {
		return verified.SaveAndVerify(rel, payload, expectedSHA256)
	}
	wantSHA := strings.ToLower(strings.TrimSpace(expectedSHA256))
	payloadSum := sha256.Sum256(payload)
	payloadHex := hex.EncodeToString(payloadSum[:])
	if wantSHA == "" {
		wantSHA = payloadHex
	} else if wantSHA != payloadHex {
		return fmt.Errorf("%w: payload digest mismatch before write", ErrBlobVerifyFailed)
	}
	if err := store.Save(rel, payload); err != nil {
		return err
	}
	readBack, err := store.Get(rel)
	if err != nil {
		_ = store.Delete(rel)
		return fmt.Errorf("%w: readback failed: %v", ErrBlobVerifyFailed, err)
	}
	actualSum := sha256.Sum256(readBack)
	actualHex := hex.EncodeToString(actualSum[:])
	if len(readBack) != len(payload) || actualHex != wantSHA {
		_ = store.Delete(rel)
		return fmt.Errorf("%w: expected size=%d sha256=%s, got size=%d sha256=%s",
			ErrBlobVerifyFailed, len(payload), wantSHA, len(readBack), actualHex)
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

// OpenRead 校验路径位于 root 内、Lstat 确认为非软链普通文件后只读打开，并返回已打开句柄与最新 FileInfo。
func (s *LocalBlobStore) OpenRead(rel string) (*os.File, os.FileInfo, error) {
	if s == nil {
		return nil, nil, errors.New("media: local blob store is nil")
	}
	target, err := ResolveUnderRoot(s.root, rel)
	if err != nil {
		return nil, nil, err
	}
	linfo, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, nil, ErrPathEscape
	}
	if !linfo.Mode().IsRegular() {
		return nil, nil, ErrNotFound
	}
	f, err := os.Open(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	finfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !finfo.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, ErrNotFound
	}
	return f, finfo, nil
}

func (s *LocalBlobStore) Open(rel string) (*os.File, error) {
	f, _, err := s.OpenRead(rel)
	return f, err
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

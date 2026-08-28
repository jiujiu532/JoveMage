package media

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

var ErrThumbnailFailed = errors.New("failed to create thumbnail")

// ThumbnailProvider 把缩略图写到独立缓存根。不得覆盖/删除原 blob。
type ThumbnailProvider interface {
	Ensure(rel string) (string, error)
	PathFor(rel string) (string, error)
	Delete(rel string) error
	Root() string
}

type FileThumbnailProvider struct {
	blob  BlobStore
	root  string
	maker ThumbnailMaker
}

type ThumbnailMaker interface {
	Make(src []byte) ([]byte, error)
}

type passthroughMaker struct{}

func (passthroughMaker) Make(src []byte) ([]byte, error) {
	if len(src) == 0 {
		return nil, ErrThumbnailFailed
	}
	return src, nil
}

func NewFileThumbnailProvider(blob BlobStore, root string, maker ThumbnailMaker) (*FileThumbnailProvider, error) {
	if blob == nil {
		return nil, errors.New("thumbnail blob store is required")
	}
	absRoot, err := absCleanRoot(root)
	if err != nil {
		return nil, err
	}
	if blobRoot := strings.TrimSpace(blob.Root()); blobRoot != "" {
		if RootsOverlap(blobRoot, absRoot) {
			return nil, errors.New("thumbnail root must be independent from blob root")
		}
	}
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return nil, err
	}
	if maker == nil {
		maker = passthroughMaker{}
	}
	return &FileThumbnailProvider{blob: blob, root: absRoot, maker: maker}, nil
}

func (p *FileThumbnailProvider) Root() string { return p.root }

func (p *FileThumbnailProvider) PathFor(rel string) (string, error) {
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return "", err
	}
	return ResolveUnderRoot(p.root, normalized+".png")
}

func (p *FileThumbnailProvider) Ensure(rel string) (string, error) {
	target, err := p.PathFor(rel)
	if err != nil {
		return "", err
	}
	payload, err := p.blob.Get(rel)
	if err != nil {
		return "", err
	}
	thumb, err := p.maker.Make(payload)
	if err != nil {
		return "", ErrThumbnailFailed
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, thumb, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(target)
		if err2 := os.Rename(tmp, target); err2 != nil {
			_ = os.Remove(tmp)
			return "", err2
		}
	}
	return target, nil
}

func (p *FileThumbnailProvider) Delete(rel string) error {
	target, err := p.PathFor(rel)
	if err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// RootsOverlap 判断两个目录 root 是否相同或互为包含关系；任何一方解析失败返回 false。
// 用于装配期拒绝"缩略图缓存根与原图根重叠"这类不安全配置。
func RootsOverlap(a, b string) bool {
	left, err1 := filepath.Abs(a)
	right, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return false
	}
	left = filepath.Clean(left)
	right = filepath.Clean(right)
	return left == right || isInside(left, right) || isInside(right, left)
}

// StdlibThumbnailMaker 明确不使用 Pillow。Go 标准库只能无损透传已有 PNG 字节；
// JPEG/WebP 解码与缩放属于后续独立媒体处理，本切片不实现。
type StdlibThumbnailMaker struct{}

func (StdlibThumbnailMaker) Make(src []byte) ([]byte, error) {
	if len(src) < 8 {
		return nil, ErrThumbnailFailed
	}
	if string(src[:8]) != "\x89PNG\r\n\x1a\n" {
		return nil, ErrThumbnailFailed
	}
	return src, nil
}

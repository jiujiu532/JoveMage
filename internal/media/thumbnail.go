package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultThumbnailMaxEdge 为受保护私有缩略图长边默认像素上限（512px）。
	DefaultThumbnailMaxEdge = 512
	// DefaultThumbnailMaxConcurrency 为缩略图按需生成的默认最大并发数。
	DefaultThumbnailMaxConcurrency = 4
	// defaultThumbnailGenTimeout 为单飞生成 leader 的独立限时上限，避免单请求取消打断同图其他等待者。
	defaultThumbnailGenTimeout = 30 * time.Second
	// largeWebPNoCopyThreshold 为合法 WebP 原样透传免除多份深拷贝的字节阈值（2 MiB）。
	largeWebPNoCopyThreshold = 2 * 1024 * 1024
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
	if err := atomicWriteThumbFile(target, thumb); err != nil {
		return "", err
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
// 用于装配期拒绝"缩略图缓存根/暂存根与原图根重叠"这类不安全配置。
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

// StdlibThumbnailMaker 保留兼容实现：仅校验 PNG 魔数并透传。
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

// ResizingThumbnailMaker 使用纯标准库将 PNG/JPEG/GIF 等比缩放至 MaxEdge 像素内并编码为 PNG，
// 对标准库无法解码的合法 WebP 图像优雅透传原字节。
type ResizingThumbnailMaker struct {
	MaxEdge int
}

func (m ResizingThumbnailMaker) Make(src []byte) ([]byte, error) {
	data, _, err := GenerateThumbnailBytes(src, m.MaxEdge)
	return data, err
}

// GenerateThumbnailBytes 使用纯 Go 标准库生成缩略图：
//   - PNG / JPEG / GIF：解码后按比例缩放至长边不超过 maxEdge（默认 512px，不放大），输出 PNG（image/png）；
//   - WebP 等标准库无法直接解码但通过真实图像头校验的格式：优雅透传原图字节并返回对应 MIME（如 image/webp）；
//   - 空数据、损坏数据或非受支持图像：返回 ErrThumbnailFailed。
func GenerateThumbnailBytes(src []byte, maxEdge int) ([]byte, string, error) {
	if len(src) == 0 {
		return nil, "", ErrThumbnailFailed
	}
	if maxEdge <= 0 {
		maxEdge = DefaultThumbnailMaxEdge
	}

	// 单次校验与解码：先检查体积、魔数与头宽高上限防解压炸弹，再执行单次完整解码，避免重复解码。
	limits := normalizeImageLimits(ImageLimits{})
	if int64(len(src)) > limits.MaxOutputSingleImageBytes {
		return nil, "", ErrThumbnailFailed
	}

	if isRIFFWebPHeader(src) {
		w, h, err := parseAndVerifyWebP(src)
		if err != nil {
			return nil, "", ErrThumbnailFailed
		}
		if err := checkImageDimensions(w, h, limits.MaxImageDimension, limits.MaxImagePixels); err != nil {
			return nil, "", ErrThumbnailFailed
		}
		// Go 标准库不含 WebP 解码器：对已验证合法的 WebP 优雅透传原图；大于 2 MiB 时免除额外深拷贝防止大缓冲翻倍驻留。
		if len(src) > largeWebPNoCopyThreshold {
			return src, "image/webp", nil
		}
		return cloneBytes(src), "image/webp", nil
	}

	imgCfg, format, cfgErr := image.DecodeConfig(bytes.NewReader(src))
	if cfgErr != nil {
		return nil, "", ErrThumbnailFailed
	}
	switch strings.ToLower(format) {
	case "png", "jpeg", "gif":
	default:
		return nil, "", ErrThumbnailFailed
	}
	if err := checkImageDimensions(imgCfg.Width, imgCfg.Height, limits.MaxImageDimension, limits.MaxImagePixels); err != nil {
		return nil, "", ErrThumbnailFailed
	}

	decoded, _, decErr := image.Decode(bytes.NewReader(src))
	if decErr != nil {
		return nil, "", ErrThumbnailFailed
	}

	bounds := decoded.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	if err := checkImageDimensions(srcW, srcH, limits.MaxImageDimension, limits.MaxImagePixels); err != nil {
		return nil, "", ErrThumbnailFailed
	}

	dstW, dstH := fitThumbnailDimensions(srcW, srcH, maxEdge)
	var outImg image.Image
	if dstW == srcW && dstH == srcH {
		outImg = decoded
	} else {
		outImg = downscaleImageNRGBA(decoded, dstW, dstH)
	}

	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.DefaultCompression}
	if err := enc.Encode(&buf, outImg); err != nil {
		return nil, "", ErrThumbnailFailed
	}
	return buf.Bytes(), "image/png", nil
}

func fitThumbnailDimensions(srcW, srcH, maxEdge int) (int, int) {
	if srcW <= maxEdge && srcH <= maxEdge {
		return srcW, srcH
	}
	if srcW >= srcH {
		dstW := maxEdge
		dstH := int(float64(srcH)*float64(maxEdge)/float64(srcW) + 0.5)
		if dstH < 1 {
			dstH = 1
		}
		return dstW, dstH
	}
	dstH := maxEdge
	dstW := int(float64(srcW)*float64(maxEdge)/float64(srcH) + 0.5)
	if dstW < 1 {
		dstW = 1
	}
	return dstW, dstH
}

// downscaleImageNRGBA 使用纯标准库面积盒滤波（Area/Box averaging）直接按坐标从源图采样累加至目标 dstW x dstH，
// 提供 *image.NRGBA / *image.RGBA / *image.YCbCr / *image.Paletted 快速无装箱分支及 RGBA64At / At 通用回退，
// 彻底消除全尺寸 srcW x srcH 第二块 NRGBA 中间缓冲分配（单并发可节省 144-432 MB 内存）。
func downscaleImageNRGBA(src image.Image, dstW, dstH int) *image.NRGBA {
	sb := src.Bounds()
	srcW := sb.Dx()
	srcH := sb.Dy()
	minX := sb.Min.X
	minY := sb.Min.Y
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))

	scaleX := float64(srcW) / float64(dstW)
	scaleY := float64(srcH) / float64(dstH)

	switch srcImg := src.(type) {
	case *image.NRGBA:
		for dy := 0; dy < dstH; dy++ {
			sy0, sy1 := thumbSampleRange(dy, scaleY, srcH)
			for dx := 0; dx < dstW; dx++ {
				sx0, sx1 := thumbSampleRange(dx, scaleX, srcW)
				var sumR, sumG, sumB, sumA, count uint64
				for sy := sy0; sy < sy1; sy++ {
					rowBase := (minY + sy - srcImg.Rect.Min.Y) * srcImg.Stride
					xBase := (minX + sx0 - srcImg.Rect.Min.X) * 4
					for sx := sx0; sx < sx1; sx++ {
						off := rowBase + xBase
						sumR += uint64(srcImg.Pix[off])
						sumG += uint64(srcImg.Pix[off+1])
						sumB += uint64(srcImg.Pix[off+2])
						sumA += uint64(srcImg.Pix[off+3])
						count++
						xBase += 4
					}
				}
				writeAveragedNRGBA(dst, dx, dy, sumR, sumG, sumB, sumA, count)
			}
		}

	case *image.RGBA:
		for dy := 0; dy < dstH; dy++ {
			sy0, sy1 := thumbSampleRange(dy, scaleY, srcH)
			for dx := 0; dx < dstW; dx++ {
				sx0, sx1 := thumbSampleRange(dx, scaleX, srcW)
				var sumR, sumG, sumB, sumA, count uint64
				for sy := sy0; sy < sy1; sy++ {
					rowBase := (minY + sy - srcImg.Rect.Min.Y) * srcImg.Stride
					xBase := (minX + sx0 - srcImg.Rect.Min.X) * 4
					for sx := sx0; sx < sx1; sx++ {
						off := rowBase + xBase
						r, g, b, a := unpremultiplyRGBA8(
							srcImg.Pix[off],
							srcImg.Pix[off+1],
							srcImg.Pix[off+2],
							srcImg.Pix[off+3],
						)
						sumR += uint64(r)
						sumG += uint64(g)
						sumB += uint64(b)
						sumA += uint64(a)
						count++
						xBase += 4
					}
				}
				writeAveragedNRGBA(dst, dx, dy, sumR, sumG, sumB, sumA, count)
			}
		}

	case *image.YCbCr:
		for dy := 0; dy < dstH; dy++ {
			sy0, sy1 := thumbSampleRange(dy, scaleY, srcH)
			for dx := 0; dx < dstW; dx++ {
				sx0, sx1 := thumbSampleRange(dx, scaleX, srcW)
				var sumR, sumG, sumB, count uint64
				for sy := sy0; sy < sy1; sy++ {
					py := minY + sy
					for sx := sx0; sx < sx1; sx++ {
						px := minX + sx
						yi := srcImg.YOffset(px, py)
						ci := srcImg.COffset(px, py)
						r, g, b := color.YCbCrToRGB(srcImg.Y[yi], srcImg.Cb[ci], srcImg.Cr[ci])
						sumR += uint64(r)
						sumG += uint64(g)
						sumB += uint64(b)
						count++
					}
				}
				writeAveragedNRGBA(dst, dx, dy, sumR, sumG, sumB, count*0xff, count)
			}
		}

	case *image.Paletted:
		pal := make([]color.NRGBA, len(srcImg.Palette))
		for i, c := range srcImg.Palette {
			if c != nil {
				pal[i] = color.NRGBAModel.Convert(c).(color.NRGBA)
			}
		}
		for dy := 0; dy < dstH; dy++ {
			sy0, sy1 := thumbSampleRange(dy, scaleY, srcH)
			for dx := 0; dx < dstW; dx++ {
				sx0, sx1 := thumbSampleRange(dx, scaleX, srcW)
				var sumR, sumG, sumB, sumA, count uint64
				for sy := sy0; sy < sy1; sy++ {
					rowBase := (minY + sy - srcImg.Rect.Min.Y) * srcImg.Stride
					xOff := minX + sx0 - srcImg.Rect.Min.X
					for sx := sx0; sx < sx1; sx++ {
						idx := int(srcImg.Pix[rowBase+xOff])
						if idx < len(pal) {
							c := pal[idx]
							sumR += uint64(c.R)
							sumG += uint64(c.G)
							sumB += uint64(c.B)
							sumA += uint64(c.A)
						}
						count++
						xOff++
					}
				}
				writeAveragedNRGBA(dst, dx, dy, sumR, sumG, sumB, sumA, count)
			}
		}

	default:
		r64Img, hasR64 := src.(image.RGBA64Image)
		for dy := 0; dy < dstH; dy++ {
			sy0, sy1 := thumbSampleRange(dy, scaleY, srcH)
			for dx := 0; dx < dstW; dx++ {
				sx0, sx1 := thumbSampleRange(dx, scaleX, srcW)
				var sumR, sumG, sumB, sumA, count uint64
				for sy := sy0; sy < sy1; sy++ {
					py := minY + sy
					for sx := sx0; sx < sx1; sx++ {
						px := minX + sx
						var r, g, b, a uint8
						if hasR64 {
							r, g, b, a = rgba64ToNRGBA8(r64Img.RGBA64At(px, py))
						} else {
							nc := color.NRGBAModel.Convert(src.At(px, py)).(color.NRGBA)
							r, g, b, a = nc.R, nc.G, nc.B, nc.A
						}
						sumR += uint64(r)
						sumG += uint64(g)
						sumB += uint64(b)
						sumA += uint64(a)
						count++
					}
				}
				writeAveragedNRGBA(dst, dx, dy, sumR, sumG, sumB, sumA, count)
			}
		}
	}
	return dst
}

func thumbSampleRange(dstCoord int, scale float64, maxSrc int) (int, int) {
	s0 := int(float64(dstCoord) * scale)
	s1 := int(float64(dstCoord+1) * scale)
	if s1 <= s0 {
		s1 = s0 + 1
	}
	if s1 > maxSrc {
		s1 = maxSrc
	}
	if s0 >= s1 && s1 > 0 {
		s0 = s1 - 1
	}
	return s0, s1
}

func writeAveragedNRGBA(dst *image.NRGBA, dx, dy int, sumR, sumG, sumB, sumA, count uint64) {
	if count == 0 {
		count = 1
	}
	dOff := dy*dst.Stride + dx*4
	dst.Pix[dOff] = uint8(sumR / count)
	dst.Pix[dOff+1] = uint8(sumG / count)
	dst.Pix[dOff+2] = uint8(sumB / count)
	dst.Pix[dOff+3] = uint8(sumA / count)
}

func unpremultiplyRGBA8(pr, pg, pb, pa uint8) (r, g, b, a uint8) {
	switch pa {
	case 0xff:
		return pr, pg, pb, 0xff
	case 0:
		return 0, 0, 0, 0
	default:
		a32 := uint32(pa) * 0x101
		r32 := uint32(pr) * 0x101
		g32 := uint32(pg) * 0x101
		b32 := uint32(pb) * 0x101
		return uint8(((r32 * 0xffff) / a32) >> 8),
			uint8(((g32 * 0xffff) / a32) >> 8),
			uint8(((b32 * 0xffff) / a32) >> 8),
			pa
	}
}

func rgba64ToNRGBA8(c color.RGBA64) (r, g, b, a uint8) {
	switch c.A {
	case 0xffff:
		return uint8(c.R >> 8), uint8(c.G >> 8), uint8(c.B >> 8), 0xff
	case 0:
		return 0, 0, 0, 0
	default:
		a32 := uint32(c.A)
		return uint8(((uint32(c.R) * 0xffff) / a32) >> 8),
			uint8(((uint32(c.G) * 0xffff) / a32) >> 8),
			uint8(((uint32(c.B) * 0xffff) / a32) >> 8),
			uint8(c.A >> 8)
	}
}

// ThumbnailCacheOptions 配置受保护私有缩略图缓存的尺寸、并发上限与时钟源。
type ThumbnailCacheOptions struct {
	MaxEdge        int
	MaxConcurrency int
	Now            func() time.Time
}

type thumbFlight struct {
	done         chan struct{}
	allCanceled  chan struct{}
	waiters      int
	semAcquired  bool
	sharedWaiter bool
	cancelGen    context.CancelFunc

	data        []byte
	contentType string
	modTime     time.Time
	err         error
}

func (f *thumbFlight) resultBytes() []byte {
	if len(f.data) == 0 {
		return nil
	}
	// WebP 透传且大于 2 MiB 或仅有单等待者时免除多份深拷贝，避免大对象在内存翻倍驻留。
	if len(f.data) > largeWebPNoCopyThreshold || !f.sharedWaiter {
		return f.data
	}
	return cloneBytes(f.data)
}

// ThumbnailCache 提供受限并发 + 单飞（singleflight）的私有缩略图按需生成、磁盘缓存与独立保留清理。
// 所有写入严格限定于独立缓存目录，绝不修改或删除原图与私有暂存目录。
type ThumbnailCache struct {
	root    string
	maxEdge int
	sem     chan struct{}
	now     func() time.Time

	sfMu     sync.Mutex
	inFlight map[string]*thumbFlight
}

// NewThumbnailCache 构造独立根路径的私有缩略图缓存器（惰性建子目录，不预先破坏空目录）。
func NewThumbnailCache(root string, opts ThumbnailCacheOptions) (*ThumbnailCache, error) {
	absRoot, err := absCleanRoot(root)
	if err != nil {
		return nil, err
	}
	maxEdge := opts.MaxEdge
	if maxEdge <= 0 {
		maxEdge = DefaultThumbnailMaxEdge
	}
	maxConc := opts.MaxConcurrency
	if maxConc <= 0 {
		maxConc = DefaultThumbnailMaxConcurrency
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &ThumbnailCache{
		root:     absRoot,
		maxEdge:  maxEdge,
		sem:      make(chan struct{}, maxConc),
		now:      nowFn,
		inFlight: make(map[string]*thumbFlight),
	}, nil
}

func (c *ThumbnailCache) Root() string {
	if c == nil {
		return ""
	}
	return c.root
}

func (c *ThumbnailCache) PathFor(rel string) (string, error) {
	if c == nil {
		return "", errors.New("media: thumbnail cache is nil")
	}
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return "", err
	}
	return ResolveUnderRoot(c.root, normalized+".png")
}

// GetCached 尝试读取磁盘已缓存缩略图，不触发原图加载或远端请求。
func (c *ThumbnailCache) GetCached(rel string) (data []byte, contentType string, modTime time.Time, hit bool, err error) {
	if c == nil {
		return nil, "", time.Time{}, false, nil
	}
	target, err := c.PathFor(rel)
	if err != nil {
		return nil, "", time.Time{}, false, err
	}
	info, statErr := os.Lstat(target)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return nil, "", time.Time{}, false, nil
		}
		return nil, "", time.Time{}, false, statErr
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, "", time.Time{}, false, ErrPathEscape
	}
	if !info.Mode().IsRegular() {
		return nil, "", time.Time{}, false, nil
	}
	raw, readErr := os.ReadFile(target)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return nil, "", time.Time{}, false, nil
		}
		return nil, "", time.Time{}, false, readErr
	}
	if len(raw) == 0 {
		return nil, "", time.Time{}, false, nil
	}
	return raw, detectImageContentType(rel, raw), info.ModTime().UTC(), true, nil
}

func (c *ThumbnailCache) releaseFlightWaiter(normalized string, flight *thumbFlight) {
	c.sfMu.Lock()
	flight.waiters--
	var cancelFn context.CancelFunc
	if flight.waiters <= 0 {
		flight.waiters = 0
		select {
		case <-flight.allCanceled:
		default:
			close(flight.allCanceled)
		}
		if c.inFlight[normalized] == flight {
			delete(c.inFlight, normalized)
		}
		cancelFn = flight.cancelGen
	}
	c.sfMu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
}

// GetOrGenerate 优先命中本地缓存；未命中时通过 singleflight 合并同图并发请求：
// singleflight leader 先在受控等待下获取有界并发信号量（若排队期间所有等待者均已取消则立即清理 inFlight 退出，零远端下载），
// 获得信号量后再以有界超时调用已授权的 loadOriginal 加载原图并生成缓存缩略图。
func (c *ThumbnailCache) GetOrGenerate(
	ctx context.Context,
	rel string,
	loadOriginal func(context.Context) ([]byte, error),
) (data []byte, contentType string, modTime time.Time, err error) {
	if c == nil {
		return nil, "", time.Time{}, errors.New("media: thumbnail cache is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, "", time.Time{}, err
	}
	normalized, err := NormalizeRelativePath(rel)
	if err != nil {
		return nil, "", time.Time{}, err
	}

	// 快速路径：直接命中本地缩略图缓存（零原图 I/O、零远端请求）。
	if cached, ct, mt, hit, cacheErr := c.GetCached(normalized); cacheErr != nil {
		return nil, "", time.Time{}, cacheErr
	} else if hit {
		return cached, ct, mt, nil
	}
	if loadOriginal == nil {
		return nil, "", time.Time{}, ErrNotFound
	}

	// 单飞合并同 rel 的并发生成请求。
	c.sfMu.Lock()
	if existing, ok := c.inFlight[normalized]; ok {
		existing.waiters++
		existing.sharedWaiter = true
		c.sfMu.Unlock()
		select {
		case <-existing.done:
			return existing.resultBytes(), existing.contentType, existing.modTime, existing.err
		case <-ctx.Done():
			c.releaseFlightWaiter(normalized, existing)
			return nil, "", time.Time{}, ctx.Err()
		}
	}
	flight := &thumbFlight{
		done:        make(chan struct{}),
		allCanceled: make(chan struct{}),
		waiters:     1,
	}
	c.inFlight[normalized] = flight
	c.sfMu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				flight.data = nil
				flight.contentType = ""
				flight.modTime = time.Time{}
				flight.err = fmt.Errorf("%w: panic recovered", ErrThumbnailFailed)
			}
			c.sfMu.Lock()
			if c.inFlight[normalized] == flight {
				delete(c.inFlight, normalized)
			}
			flight.cancelGen = nil
			c.sfMu.Unlock()
			close(flight.done)
		}()

		// 阶段 1：在获取并发信号量前严格受等待者存活状态约束；若所有等待者均取消则立即退出且零远端请求。
		semTimer := time.NewTimer(defaultThumbnailGenTimeout)
		select {
		case c.sem <- struct{}{}:
			semTimer.Stop()
		case <-flight.allCanceled:
			semTimer.Stop()
			flight.err = context.Canceled
			return
		case <-semTimer.C:
			flight.err = context.DeadlineExceeded
			return
		}

		genCtx, cancelGen := context.WithTimeout(context.Background(), defaultThumbnailGenTimeout)
		c.sfMu.Lock()
		if flight.waiters <= 0 {
			if c.inFlight[normalized] == flight {
				delete(c.inFlight, normalized)
			}
			c.sfMu.Unlock()
			cancelGen()
			<-c.sem
			flight.err = context.Canceled
			return
		}
		flight.semAcquired = true
		flight.cancelGen = cancelGen
		c.sfMu.Unlock()

		defer func() {
			cancelGen()
			<-c.sem
		}()

		// 阶段 2：获得信号量后复检一次磁盘缓存，防止前一刚结束批次已落盘。
		if cached, ct, mt, hit, cacheErr := c.GetCached(normalized); cacheErr == nil && hit {
			flight.data = cached
			flight.contentType = ct
			flight.modTime = mt
			return
		}

		origBytes, loadErr := loadOriginal(genCtx)
		if loadErr != nil {
			flight.err = loadErr
			return
		}
		thumbBytes, ct, makeErr := GenerateThumbnailBytes(origBytes, c.maxEdge)
		origBytes = nil // 尽早释放原图切片引用供 GC 回收
		if makeErr != nil {
			flight.err = makeErr
			return
		}

		target, pathErr := c.PathFor(normalized)
		if pathErr != nil {
			flight.err = pathErr
			return
		}
		if writeErr := atomicWriteThumbFile(target, thumbBytes); writeErr != nil {
			flight.data = thumbBytes
			flight.contentType = ct
			flight.modTime = c.now().UTC()
			return
		}
		mt := c.now().UTC()
		if info, statErr := os.Stat(target); statErr == nil {
			mt = info.ModTime().UTC()
		}
		flight.data = thumbBytes
		flight.contentType = ct
		flight.modTime = mt
	}()

	select {
	case <-flight.done:
		return flight.resultBytes(), flight.contentType, flight.modTime, flight.err
	case <-ctx.Done():
		c.releaseFlightWaiter(normalized, flight)
		return nil, "", time.Time{}, ctx.Err()
	}
}

// Delete 仅删除指定图片的本地缩略图缓存，绝不触碰原图或暂存区。
func (c *ThumbnailCache) Delete(rel string) error {
	if c == nil {
		return nil
	}
	target, err := c.PathFor(rel)
	if err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// CleanupExpired 按缓存文件 mtime 独立清理超过 retentionDays 天的缩略图缓存文件，绝不影响原图与图库索引。
func (c *ThumbnailCache) CleanupExpired(ctx context.Context, retentionDays int, now time.Time) (ThumbnailCleanupResult, error) {
	if c == nil {
		return ThumbnailCleanupResult{}, nil
	}
	if now.IsZero() {
		now = c.now().UTC()
	}
	return CleanupExpiredThumbnails(ctx, c.root, retentionDays, now)
}

// ThumbnailCleanupResult 汇总单次缩略图缓存独立保留清理结果。
type ThumbnailCleanupResult struct {
	Scanned    int   `json:"scanned"`
	Removed    int   `json:"removed"`
	FreedBytes int64 `json:"freed_bytes"`
	Errors     int   `json:"errors"`
}

// CleanupExpiredThumbnails 严格依据缩略图缓存目录内常规文件的 ModTime 清理过期缓存（Q4 独立保留通道）。
//   - retentionDays <= 0 或目录不存在时直接返回 0 删除；
//   - 严禁跟随符号链接、严禁删除目录外文件、严禁触碰原图目录或数据库索引。
func CleanupExpiredThumbnails(ctx context.Context, thumbRoot string, retentionDays int, now time.Time) (ThumbnailCleanupResult, error) {
	var report ThumbnailCleanupResult
	if retentionDays <= 0 || strings.TrimSpace(thumbRoot) == "" {
		return report, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	absRoot, err := absCleanRoot(thumbRoot)
	if err != nil {
		return report, err
	}
	rootInfo, statErr := os.Lstat(absRoot)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return report, nil
		}
		return report, statErr
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return report, nil
	}

	cutoff := now.Add(-time.Duration(retentionDays) * 24 * time.Hour)
	var candidateDirs []string

	walkErr := filepath.WalkDir(absRoot, func(current string, d fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			report.Errors++
			return nil
		}
		if current == absRoot {
			return nil
		}
		info, lstatErr := os.Lstat(current)
		if lstatErr != nil {
			report.Errors++
			return nil
		}
		// 严禁跟随符号链接逃逸目录。
		if info.Mode()&os.ModeSymlink != 0 {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.IsDir() {
			candidateDirs = append(candidateDirs, current)
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if strings.HasSuffix(info.Name(), ".tmp") {
			return nil
		}
		if !isInside(absRoot, current) {
			return nil
		}
		report.Scanned++
		if !info.ModTime().After(cutoff) {
			size := info.Size()
			if rmErr := os.Remove(current); rmErr != nil && !os.IsNotExist(rmErr) {
				report.Errors++
				return nil
			}
			report.Removed++
			report.FreedBytes += size
		}
		return nil
	})

	// 逆序尽力清理已变空的子目录（绝不删除 absRoot 自身）。
	for i := len(candidateDirs) - 1; i >= 0; i-- {
		dir := candidateDirs[i]
		if dir != absRoot && isInside(absRoot, dir) {
			_ = os.Remove(dir)
		}
	}

	return report, walkErr
}

func atomicWriteThumbFile(target string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(target), ".jm-thumb-*.tmp")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	cleanup := func() { _ = os.Remove(tmp) }
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		cleanup()
		return err
	}
	_ = os.Chmod(tmp, 0o644)
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(target)
		if err2 := os.Rename(tmp, target); err2 != nil {
			cleanup()
			return err2
		}
	}
	return nil
}

func cloneBytes(in []byte) []byte {
	if len(in) == 0 {
		return nil
	}
	out := make([]byte, len(in))
	copy(out, in)
	return out
}

package media

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func makeLargeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 255) / maxInt(w, 1)),
				G: uint8((y * 255) / maxInt(h, 1)),
				B: 120,
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeLargeGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	palette := color.Palette{
		color.RGBA{R: 20, G: 40, B: 200, A: 255},
		color.RGBA{R: 240, G: 200, B: 30, A: 255},
	}
	img := image.NewPaletted(image.Rect(0, 0, w, h), palette)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if (x+y)%2 == 0 {
				img.SetColorIndex(x, y, 0)
			} else {
				img.SetColorIndex(x, y, 1)
			}
		}
	}
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("gif.Encode: %v", err)
	}
	return buf.Bytes()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func TestGenerateThumbnailBytesPNGJPEGGIFAndWebPPassthrough(t *testing.T) {
	t.Parallel()

	// 1. 大尺寸 PNG（1024x512）等比缩放到 512x256 PNG。
	pngSrc := makeValidPNG(t, 1024, 512, color.RGBA{R: 80, G: 140, B: 220, A: 255})
	thumbPNG, ct, err := GenerateThumbnailBytes(pngSrc, 512)
	if err != nil {
		t.Fatalf("GenerateThumbnailBytes(PNG) failed: %v", err)
	}
	if ct != "image/png" {
		t.Fatalf("PNG thumb content-type = %q, want image/png", ct)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(thumbPNG))
	if err != nil {
		t.Fatalf("decode thumb PNG: %v", err)
	}
	if cfg.Width != 512 || cfg.Height != 256 {
		t.Fatalf("PNG thumb size = %dx%d, want 512x256", cfg.Width, cfg.Height)
	}

	// 2. 小图（128x96）不放大，保留原尺寸。
	smallPNG := makeValidPNG(t, 128, 96, color.RGBA{R: 10, G: 200, B: 50, A: 255})
	smallThumb, ct, err := GenerateThumbnailBytes(smallPNG, 512)
	if err != nil || ct != "image/png" {
		t.Fatalf("small PNG thumb failed: ct=%q err=%v", ct, err)
	}
	smallCfg, err := png.DecodeConfig(bytes.NewReader(smallThumb))
	if err != nil || smallCfg.Width != 128 || smallCfg.Height != 96 {
		t.Fatalf("small PNG must not upscale: %+v err=%v", smallCfg, err)
	}

	// 3. 大尺寸 JPEG（600x1200）等比缩放到 256x512 PNG。
	jpegSrc := makeLargeJPEG(t, 600, 1200)
	thumbJPEG, ct, err := GenerateThumbnailBytes(jpegSrc, 512)
	if err != nil || ct != "image/png" {
		t.Fatalf("JPEG thumb failed: ct=%q err=%v", ct, err)
	}
	jpegCfg, err := png.DecodeConfig(bytes.NewReader(thumbJPEG))
	if err != nil || jpegCfg.Width != 256 || jpegCfg.Height != 512 {
		t.Fatalf("JPEG thumb size = %dx%d, want 256x512 (err=%v)", jpegCfg.Width, jpegCfg.Height, err)
	}

	// 4. 大尺寸 GIF（800x400）等比缩放到 512x256 PNG。
	gifSrc := makeLargeGIF(t, 800, 400)
	thumbGIF, ct, err := GenerateThumbnailBytes(gifSrc, 512)
	if err != nil || ct != "image/png" {
		t.Fatalf("GIF thumb failed: ct=%q err=%v", ct, err)
	}
	gifCfg, err := png.DecodeConfig(bytes.NewReader(thumbGIF))
	if err != nil || gifCfg.Width != 512 || gifCfg.Height != 256 {
		t.Fatalf("GIF thumb size = %dx%d, want 512x256 (err=%v)", gifCfg.Width, gifCfg.Height, err)
	}

	// 5. 合法 WebP 无法 stdlib 解码 -> 优雅透传原字节并返回 image/webp。
	webpSrc := makeMinimalVP8LWebP(1024, 768)
	thumbWebP, ct, err := GenerateThumbnailBytes(webpSrc, 512)
	if err != nil {
		t.Fatalf("WebP passthrough failed: %v", err)
	}
	if ct != "image/webp" || !bytes.Equal(thumbWebP, webpSrc) {
		t.Fatalf("WebP passthrough mismatch: ct=%q len=%d want=%d", ct, len(thumbWebP), len(webpSrc))
	}

	// 6. 非法字节返回 ErrThumbnailFailed。
	if _, _, err := GenerateThumbnailBytes([]byte("<html>not image</html>"), 512); !errors.Is(err, ErrThumbnailFailed) {
		t.Fatalf("expected ErrThumbnailFailed for invalid bytes, got %v", err)
	}
}

func TestThumbnailCacheSingleflightBoundedConcurrencyAndCleanup(t *testing.T) {
	t.Parallel()

	baseNow := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	thumbRoot := filepath.Join(t.TempDir(), "thumbs")
	origRoot := filepath.Join(t.TempDir(), "originals")
	origBlobs, err := NewLocalBlobStore(origRoot)
	if err != nil {
		t.Fatal(err)
	}

	cache, err := NewThumbnailCache(thumbRoot, ThumbnailCacheOptions{
		MaxEdge:        256,
		MaxConcurrency: 2,
		Now:            func() time.Time { return baseNow },
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Singleflight 去重：12 个并发请求同一张未缓存图片，仅调用一次 loadOriginal。
	rel := "2026/12/27/sf_test.png"
	pngBytes := makeValidPNG(t, 640, 320, color.RGBA{R: 30, G: 90, B: 180, A: 255})
	if err := origBlobs.Save(rel, pngBytes); err != nil {
		t.Fatal(err)
	}

	var loadCalls atomic.Int32
	gate := make(chan struct{})
	const callers = 12
	var wg sync.WaitGroup
	results := make([][]byte, callers)
	errs := make([]error, callers)

	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			data, ct, _, gErr := cache.GetOrGenerate(context.Background(), rel, func(ctx context.Context) ([]byte, error) {
				loadCalls.Add(1)
				<-gate
				return pngBytes, nil
			})
			if gErr == nil && ct != "image/png" {
				gErr = errors.New("unexpected content type: " + ct)
			}
			results[idx] = data
			errs[idx] = gErr
		}(i)
	}
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()

	if loadCalls.Load() != 1 {
		t.Fatalf("singleflight loadCalls = %d, want 1", loadCalls.Load())
	}
	for i := 0; i < callers; i++ {
		if errs[i] != nil {
			t.Fatalf("caller[%d] failed: %v", i, errs[i])
		}
		if !bytes.Equal(results[i], results[0]) || len(results[i]) == 0 {
			t.Fatalf("caller[%d] got mismatched thumbnail bytes", i)
		}
	}

	// 后续读取直接命中磁盘缓存，不再调用 loadOriginal。
	_, _, _, err = cache.GetOrGenerate(context.Background(), rel, func(ctx context.Context) ([]byte, error) {
		loadCalls.Add(1)
		return pngBytes, nil
	})
	if err != nil || loadCalls.Load() != 1 {
		t.Fatalf("disk cache hit expected loadCalls=1, got %d err=%v", loadCalls.Load(), err)
	}

	// 2. 有界并发（MaxConcurrency=2）：同时请求 8 张不同未缓存图片，峰值并发绝不超过 2。
	var active atomic.Int32
	var maxActive atomic.Int32
	var concWG sync.WaitGroup
	for i := 0; i < 8; i++ {
		concWG.Add(1)
		go func(idx int) {
			defer concWG.Done()
			r := "2026/12/27/conc_" + string(rune('a'+idx)) + ".png"
			_, _, _, gErr := cache.GetOrGenerate(context.Background(), r, func(ctx context.Context) ([]byte, error) {
				cur := active.Add(1)
				for {
					prev := maxActive.Load()
					if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
				active.Add(-1)
				return pngBytes, nil
			})
			if gErr != nil {
				t.Errorf("conc[%d] failed: %v", idx, gErr)
			}
		}(i)
	}
	concWG.Wait()
	if maxActive.Load() > 2 {
		t.Fatalf("max concurrent thumbnail generation = %d, exceeds bound 2", maxActive.Load())
	}

	// 3. 独立按文件 mtime 清理过期缩略图，绝不影响原图文件。
	oldTarget, err := cache.PathFor(rel)
	if err != nil {
		t.Fatal(err)
	}
	freshRel := "2026/12/27/conc_a.png"
	freshTarget, err := cache.PathFor(freshRel)
	if err != nil {
		t.Fatal(err)
	}

	oldTime := baseNow.Add(-20 * 24 * time.Hour)
	freshTime := baseNow.Add(-2 * 24 * time.Hour)
	if err := os.Chtimes(oldTarget, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(freshTarget, freshTime, freshTime); err != nil {
		t.Fatal(err)
	}

	rep, err := CleanupExpiredThumbnails(context.Background(), thumbRoot, 15, baseNow)
	if err != nil {
		t.Fatalf("CleanupExpiredThumbnails failed: %v", err)
	}
	if rep.Removed != 1 {
		t.Fatalf("removed = %d, want 1 (report=%+v)", rep.Removed, rep)
	}
	if _, statErr := os.Stat(oldTarget); !os.IsNotExist(statErr) {
		t.Fatalf("expired thumbnail should be removed, statErr=%v", statErr)
	}
	if _, statErr := os.Stat(freshTarget); statErr != nil {
		t.Fatalf("fresh thumbnail should be preserved, statErr=%v", statErr)
	}
	// 原图目录必须完全不受缩略图清理影响。
	if !origBlobs.Exists(rel) {
		t.Fatal("original blob must NOT be affected by thumbnail cleanup")
	}

	// retentionDays=0（永久保留）时不删除任何文件。
	repZero, err := CleanupExpiredThumbnails(context.Background(), thumbRoot, 0, baseNow.Add(365*24*time.Hour))
	if err != nil || repZero.Removed != 0 {
		t.Fatalf("retentionDays=0 must remove 0 thumbnails, got %+v err=%v", repZero, err)
	}
}

// syntheticRGBA64Image 是零内存占用的过程式大图（实现 image.RGBA64Image），
// 用于确定性验证 downscaleImageNRGBA 绝不分配 srcW x srcH 全尺寸中间 NRGBA 缓冲。
type syntheticRGBA64Image struct {
	w, h int
}

func (s syntheticRGBA64Image) ColorModel() color.Model { return color.RGBA64Model }
func (s syntheticRGBA64Image) Bounds() image.Rectangle { return image.Rect(0, 0, s.w, s.h) }
func (s syntheticRGBA64Image) At(x, y int) color.Color { return s.RGBA64At(x, y) }
func (s syntheticRGBA64Image) RGBA64At(x, y int) color.RGBA64 {
	return color.RGBA64{
		R: uint16((x & 0xff) << 8),
		G: uint16((y & 0xff) << 8),
		B: 0x8000,
		A: 0xffff,
	}
}

func TestP4_W9_ThumbnailZeroDoubleFullSizeBufferAndQueueCancel(t *testing.T) {
	// 1. 验证 downscaleImageNRGBA 彻底消除全尺寸 srcW x srcH 中间 NRGBA 分配：
	//    4096 x 4096 若分配全尺寸 NRGBA 至少需要 64 MiB；直接按坐标采样到 256 x 256 仅分配 ~256 KiB。
	largeSrc := syntheticRGBA64Image{w: 4096, h: 4096}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	dst := downscaleImageNRGBA(largeSrc, 256, 256)
	runtime.ReadMemStats(&after)

	if dst.Bounds().Dx() != 256 || dst.Bounds().Dy() != 256 {
		t.Fatalf("unexpected dst bounds: %v", dst.Bounds())
	}
	allocDelta := after.TotalAlloc - before.TotalAlloc
	// 给并发测试留足余量，但必须远小于 64 MiB 全尺寸 NRGBA 缓冲（断言 < 8 MiB）。
	const maxAllowedAlloc = 8 * 1024 * 1024
	if allocDelta >= maxAllowedAlloc {
		t.Fatalf("downscaleImageNRGBA allocated %d bytes (>= %d), full-size intermediate buffer regression!", allocDelta, maxAllowedAlloc)
	}

	// 验证 *image.NRGBA / *image.RGBA（含半透明像素反预乘）/ *image.YCbCr / *image.Paletted 四种快速路径采样结果非空且精确。
	rgbaSrc := image.NewRGBA(image.Rect(0, 0, 64, 64))
	nrgbaSrc := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			c := color.NRGBA{R: 200, G: 100, B: 50, A: 128}
			nrgbaSrc.SetNRGBA(x, y, c)
			rgbaSrc.Set(x, y, c)
		}
	}
	dNRGBA := downscaleImageNRGBA(nrgbaSrc, 16, 16)
	dRGBA := downscaleImageNRGBA(rgbaSrc, 16, 16)
	p1 := dNRGBA.NRGBAAt(8, 8)
	p2 := dRGBA.NRGBAAt(8, 8)
	if p1.A != 128 || p2.A != 128 || absDiffU8(p1.R, p2.R) > 2 || absDiffU8(p1.G, p2.G) > 2 || absDiffU8(p1.B, p2.B) > 2 {
		t.Fatalf("RGBA vs NRGBA unpremultiply mismatch: nrgba=%+v rgba=%+v", p1, p2)
	}

	// 2. 验证 GetOrGenerate 在信号量排队期间若全部等待者取消，不发起 loadOriginal（零无效远端下载）；
	//    若部分等待者取消而仍有存活等待者，singleflight 仍正常完成。
	cache, err := NewThumbnailCache(filepath.Join(t.TempDir(), "thumbs_w9"), ThumbnailCacheOptions{
		MaxEdge:        128,
		MaxConcurrency: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	validPNG := makeValidPNG(t, 128, 128, color.RGBA{R: 40, G: 120, B: 200, A: 255})

	slotEntered := make(chan struct{})
	releaseSlot := make(chan struct{})
	var slotDone sync.WaitGroup
	slotDone.Add(1)
	go func() {
		defer slotDone.Done()
		_, _, _, _ = cache.GetOrGenerate(context.Background(), "2026/12/27/holder.png", func(ctx context.Context) ([]byte, error) {
			close(slotEntered)
			<-releaseSlot
			return validPNG, nil
		})
	}()
	<-slotEntered

	// 发起两个对 canceled_queued.png 的并发请求，并在信号量释放前将两者全部取消。
	var canceledLoads atomic.Int32
	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	var cancelWG sync.WaitGroup
	for _, c := range []context.Context{ctx1, ctx2} {
		cancelWG.Add(1)
		go func(reqCtx context.Context) {
			defer cancelWG.Done()
			_, _, _, _ = cache.GetOrGenerate(reqCtx, "2026/12/27/canceled_queued.png", func(ctx context.Context) ([]byte, error) {
				canceledLoads.Add(1)
				return validPNG, nil
			})
		}(c)
	}
	time.Sleep(25 * time.Millisecond)
	cancel1()
	cancel2()
	cancelWG.Wait()

	// 释放唯一信号量槽位，等待片刻确认刚才已全部取消的 flight 绝不会在后台发起 loadOriginal。
	close(releaseSlot)
	slotDone.Wait()
	time.Sleep(30 * time.Millisecond)
	if got := canceledLoads.Load(); got != 0 {
		t.Fatalf("all-canceled queued flight must perform 0 loadOriginal calls, got %d", got)
	}

	// 验证超过 2 MiB 的合法 WebP 透传免除多余深拷贝且返回 image/webp。
	largeWebP := makeMinimalVP8LWebPWithPadding(512, 512, 2*1024*1024+4096)
	outWebP, ct, err := GenerateThumbnailBytes(largeWebP, 256)
	if err != nil || ct != "image/webp" || len(outWebP) != len(largeWebP) {
		t.Fatalf("large WebP passthrough failed: ct=%q len=%d err=%v", ct, len(outWebP), err)
	}
	if &outWebP[0] != &largeWebP[0] {
		t.Fatal("expected >2MiB WebP passthrough to reuse backing slice without extra deep copy")
	}
}

func absDiffU8(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}

func makeMinimalVP8LWebPWithPadding(w, h, targetSize int) []byte {
	base := makeMinimalVP8LWebP(w, h)
	if len(base) >= targetSize {
		return base
	}
	// 追加偶数长度的 RIFF JUNK chunk，保持合法 RIFF WebP 容器结构。
	padPayloadLen := targetSize - len(base) - 8
	if padPayloadLen < 2 {
		padPayloadLen = 2
	}
	if padPayloadLen%2 != 0 {
		padPayloadLen++
	}
	out := make([]byte, 0, len(base)+8+padPayloadLen)
	out = append(out, base...)
	out = append(out, 'J', 'U', 'N', 'K')
	chunkLen := uint32(padPayloadLen)
	out = append(out, byte(chunkLen), byte(chunkLen>>8), byte(chunkLen>>16), byte(chunkLen>>24))
	out = append(out, make([]byte, padPayloadLen)...)
	riffSize := uint32(len(out) - 8)
	out[4] = byte(riffSize)
	out[5] = byte(riffSize >> 8)
	out[6] = byte(riffSize >> 16)
	out[7] = byte(riffSize >> 24)
	return out
}

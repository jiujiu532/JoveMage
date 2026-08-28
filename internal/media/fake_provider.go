package media

// 本文件实现 Track B 的最小本地 fake media provider：模拟图片任务在本地 fixture
// 中产出结果并写入 Gallery catalog（MemoryCatalog 或临时路径 JSONCatalog）。
//
// 边界：
//   - 只写调用方注入的 Catalog 与可选的 BlobStore，绝不写生产 data/image_index.json、
//     不访问真实网络、不调用 WebDAV/R2、不生成/删除 thumbnail、不触发 retention/cleanup。
//   - 与 C4 GalleryDomain 的关系：C4 明确禁止 producer/task 写入 image_index.json，
//     因此本 provider 不接入生产组合根；测试通过 httpapi.Options.Runners 注入来
//     演示「submit → 任务执行 → blob 产出 → catalog 更新」的垂直闭环。
//   - 失败/取消不留半写状态：blob 先原子落盘、catalog upsert 后置，保证 catalog 条目
//     永远指向已存在且 Size 一致的真实 blob；catalog 提交失败或提交前取消时，
//     best-effort 清理已写 blob，保持 blob 与 catalog 一致。

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jiujiu532/jovemage/internal/tasks"
)

// FakeMediaOptions 配置本地 fake media provider。
type FakeMediaOptions struct {
	// Catalog 是 fake provider 写入结果的目录。nil 时 runner 直接失败。
	Catalog Catalog
	// BlobStore 非 nil 时，fake provider 会把确定性真实字节写入该 store，并保证
	// catalog 元数据与实际 blob 一致（Size 与真实字节数相等、rel 可读、失败无残留）。
	// nil 时保持旧行为：只写 catalog 元数据，不落盘 blob。
	BlobStore BlobStore
	// Delay 模拟每次进度处理的耗时；<=0 表示不等待。
	Delay time.Duration
	// FailErr 非 nil 时模拟一次 provider 失败。
	FailErr error
	// Size 是产出媒体文件的模拟字节数；<=0 时使用默认 1024。
	Size int64
}

// NewFakeMediaRunner 返回一个 tasks.RunnerFunc：模拟图片任务在本地 fixture 中
// 产出结果并写入 Gallery catalog。它返回的任务 result 包含 rel/path/size 等
// 标量，供 GET /api/tasks 观察。
func NewFakeMediaRunner(opts FakeMediaOptions) tasks.RunnerFunc {
	return func(ctx context.Context, task tasks.Handle) error {
		if opts.Catalog == nil {
			return fmt.Errorf("fake media provider: catalog is nil")
		}
		if opts.FailErr != nil {
			return opts.FailErr
		}
		step := func(progress int) bool {
			task.Bump(progress, nil)
			if opts.Delay <= 0 {
				select {
				case <-ctx.Done():
					return false
				default:
					return true
				}
			}
			select {
			case <-ctx.Done():
				return false
			case <-time.After(opts.Delay):
				return true
			}
		}
		if !step(25) || !step(50) || !step(75) {
			return ctx.Err()
		}
		now := time.Now()
		rel := fmt.Sprintf("%s/fake-%s.png", FormatDate(now), task.ID())
		payload := fakeMediaPayload(opts.Size)

		// blob 先写、catalog 后写：catalog 条目永远指向已存在且 Size 一致的 blob。
		if opts.BlobStore != nil {
			if err := opts.BlobStore.Save(rel, payload); err != nil {
				return fmt.Errorf("fake media provider: blob save: %w", err)
			}
		}
		// 取消发生在最后一步到 catalog 提交之间：清理已写 blob 后退出，不留孤儿。
		if err := ctx.Err(); err != nil {
			if opts.BlobStore != nil {
				_ = opts.BlobStore.Delete(rel)
			}
			return err
		}
		size := int64(len(payload))
		item := MediaMetadata{
			Rel:       rel,
			Path:      rel,
			Name:      "fake-" + task.ID() + ".png",
			Filename:  "fake-" + task.ID() + ".png",
			Size:      size,
			CreatedAt: FormatCreatedAt(now),
			MTime:     now.Unix(),
			Date:      FormatDate(now),
			Type:      TypeImage,
			Storage:   "local",
			Local:     true,
			Width:     intPtr(1024),
			Height:    intPtr(1024),
			TaskID:    task.ID(),
		}
		if opts.BlobStore != nil {
			if info, err := opts.BlobStore.Stat(rel); err == nil {
				item.MTime = info.ModTime().Unix()
			}
		}
		if err := opts.Catalog.Upsert(item); err != nil {
			if opts.BlobStore != nil {
				if cleanErr := opts.BlobStore.Delete(rel); cleanErr != nil && !errors.Is(cleanErr, ErrNotFound) {
					return fmt.Errorf("fake media provider: catalog upsert: %w (blob cleanup failed: %v)", err, cleanErr)
				}
			}
			return fmt.Errorf("fake media provider: catalog upsert: %w", err)
		}
		task.Bump(100, map[string]any{
			"rel":      rel,
			"path":     rel,
			"size":     size,
			"produced": true,
		})
		return nil
	}
}

// fakeMediaPayload 生成确定性的模拟媒体字节，长度固定为 size（<=0 时为默认 1024）。
// 以 PNG 魔数开头便于识别为图片类产物；其余为确定性填充，保证同 size 产出字节完全一致。
func fakeMediaPayload(size int64) []byte {
	if size <= 0 {
		size = 1024
	}
	payload := make([]byte, size)
	copy(payload, pngMagic)
	for i := len(pngMagic); i < len(payload); i++ {
		payload[i] = byte((i*31 + 7) & 0xff)
	}
	return payload
}

// pngMagic 是 PNG 文件头魔数，用于让 fake blob 可被识别为图片类产物。
var pngMagic = []byte("\x89PNG\r\n\x1a\n")

func intPtr(value int) *int { return &value }

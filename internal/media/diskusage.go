package media

import (
	"io/fs"
	"path/filepath"
	"strings"
)

// DiskUsage 报告目录所在文件系统的总/已用/可用字节数。
// 平台查询失败、路径不存在或平台不支持时返回全零；调用方应把磁盘字段视为尽力而为，
// image_count / image_size 不依赖它。
type DiskUsage struct {
	Total uint64
	Used  uint64
	Free  uint64
}

// diskUsageFor 由平台实现（diskusage_windows.go / diskusage_unix.go / diskusage_other.go）
// 按平台导出给同包调用方；返回全零表示无法获取所在卷容量。

// MeasureDiskUsage 报告 path 所在文件系统的卷容量；path 为空、不存在或平台不支持时
// 返回全零（尽力而为）。
func MeasureDiskUsage(path string) DiskUsage {
	return diskUsageFor(path)
}

// CountFiles 统计目录下常规文件的数量与字节总和，语义与 Python
// `image_service.storage_stats` 的 `images_dir.rglob("*")` 一致（只统计文件）。
// 根为空、不存在或不可读时返回 0,0；不跟随符号链接，避免把目录外的目标计入媒体统计；
// 逐条目读取错误被跳过，不中断整次统计。
func CountFiles(root string) (count int, size int64) {
	if strings.TrimSpace(root) == "" {
		return 0, 0
	}
	_ = filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		count++
		if info, infoErr := entry.Info(); infoErr == nil {
			size += info.Size()
		}
		return nil
	})
	return count, size
}

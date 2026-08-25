//go:build unix

package media

import "syscall"

// diskUsageFor 使用 syscall.Statfs 读取所在文件系统容量，语义与 Python
// `shutil.disk_usage` 对齐：total=blocks*bsize，free=bavail*bsize，
// used=(blocks-bfree)*bsize。bfree 大于 blocks 的异常情况按 used=0 处理。
func diskUsageFor(path string) DiskUsage {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return DiskUsage{}
	}
	bsize := uint64(stat.Bsize)
	blocks := uint64(stat.Blocks)
	bfree := uint64(stat.Bfree)
	bavail := uint64(stat.Bavail)
	var used uint64
	if blocks >= bfree {
		used = (blocks - bfree) * bsize
	}
	return DiskUsage{
		Total: blocks * bsize,
		Used:  used,
		Free:  bavail * bsize,
	}
}

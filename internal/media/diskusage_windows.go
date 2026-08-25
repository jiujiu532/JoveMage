//go:build windows

package media

import (
	"syscall"
	"unsafe"
)

// diskUsageFor 通过 kernel32.GetDiskFreeSpaceExW 读取卷容量，语义与 Python
// `shutil.disk_usage` 对齐：total=totalNumberOfBytes，free=totalNumberOfFreeBytes，
// used=total-free。路径不存在或调用失败时返回全零。
func diskUsageFor(path string) DiskUsage {
	pathPtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return DiskUsage{}
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")
	ret, _, _ := proc.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&freeBytesAvailable)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFreeBytes)),
	)
	if ret == 0 {
		return DiskUsage{}
	}
	return DiskUsage{
		Total: totalBytes,
		Used:  totalBytes - totalFreeBytes,
		Free:  totalFreeBytes,
	}
}

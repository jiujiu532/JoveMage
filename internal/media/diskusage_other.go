//go:build !windows && !unix

package media

// diskUsageFor 在不支持磁盘容量统计的平台显式返回全零，调用方仍返回 image_count/image_size，
// 磁盘字段按尽力而为处理。
func diskUsageFor(string) DiskUsage {
	return DiskUsage{}
}

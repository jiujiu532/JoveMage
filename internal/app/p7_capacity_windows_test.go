//go:build dbintegration && p7capacity

package app

import "syscall"

func init() {
	p7CPUMillis = func() int64 {
		process, err := syscall.GetCurrentProcess()
		var start, end, kernel, user syscall.Filetime
		if err != nil || syscall.GetProcessTimes(process, &start, &end, &kernel, &user) != nil {
			return -1
		}
		// 这是持续时间（100ns），不能调用会平移纪元的 Filetime.Nanoseconds。
		ticks := func(ft syscall.Filetime) uint64 { return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime) }
		return int64((ticks(kernel) + ticks(user)) / 10000)
	}
}

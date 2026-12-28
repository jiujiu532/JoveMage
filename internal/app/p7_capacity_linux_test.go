//go:build dbintegration && p7capacity

package app

import "syscall"

func init() {
	p7CPUMillis = func() int64 {
		var ru syscall.Rusage
		if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
			return -1
		}
		return (ru.Utime.Nano() + ru.Stime.Nano()) / 1e6
	}
}

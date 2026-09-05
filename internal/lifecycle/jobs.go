package lifecycle

import (
	"context"
	"time"
)

// Hook 是一个可注入的后台业务入口。调用方负责在 Hook 内执行 owner gate、
// 单 writer 和敏感信息脱敏；Runtime 只负责调度与 bounded shutdown。
type Hook func(context.Context, time.Time) error

// Hooks 是 Python lifespan 中后台职责的 Go 组合根边界。nil Hook 不会注册
// 任务，避免默认启动时触网或创建业务文件。
type Hooks struct {
	AccountWatcher Hook
	QuotaRefresh   Hook
	Cleanup        Hook
	Retention      Hook
	Backup         Hook
}

// Schedule 描述各后台职责的周期。<=0 表示不周期调度；RunOnStart 只对已注入
// 的 Hook 生效。默认零值不注册任何任务。
type Schedule struct {
	AccountWatcherInterval time.Duration
	QuotaRefreshInterval   time.Duration
	CleanupInterval        time.Duration
	RetentionInterval      time.Duration
	BackupInterval         time.Duration
	RunOnStart             bool
}

// Jobs 将显式注入的后台 Hook 转成稳定命名的 Runtime Job。它是唯一的职责到
// scheduler 映射点，保证 watcher/quota/cleanup/retention/backup 不在 app 或
// HTTP handler 中重复启动。返回值不包含 nil Hook。
func Jobs(hooks Hooks, schedule Schedule) []Job {
	candidates := []struct {
		name     string
		interval time.Duration
		hook     Hook
	}{
		{"account-watcher", schedule.AccountWatcherInterval, hooks.AccountWatcher},
		{"quota-refresh", schedule.QuotaRefreshInterval, hooks.QuotaRefresh},
		{"cleanup", schedule.CleanupInterval, hooks.Cleanup},
		{"retention", schedule.RetentionInterval, hooks.Retention},
		{"backup", schedule.BackupInterval, hooks.Backup},
	}
	jobs := make([]Job, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.hook == nil || (candidate.interval <= 0 && !schedule.RunOnStart) {
			continue
		}
		hook := candidate.hook
		jobs = append(jobs, Job{
			Name:       candidate.name,
			Interval:   candidate.interval,
			RunOnStart: schedule.RunOnStart,
			Run:        hook,
		})
	}
	return jobs
}

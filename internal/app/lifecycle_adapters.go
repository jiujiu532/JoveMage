package app

import (
	"context"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/control"
	"github.com/jiujiu532/jovemage/internal/lifecycle"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// lifecycleJobs 汇总显式 Hook 与已接入的安全内建适配器。默认零 Schedule 不产生
// Job；自定义同名 Hook 优先，避免一个周期重复执行同一业务职责。
func lifecycleJobs(hooks lifecycle.Hooks, schedule lifecycle.Schedule, probe *accounts.ProbeRefresher, manager *control.Manager, usageRepo usage.UsageRepository) []lifecycle.Job {
	if hooks.QuotaRefresh == nil && lifecycleEnabled(schedule.QuotaRefreshInterval, schedule.RunOnStart) && probe != nil && manager != nil {
		hooks.QuotaRefresh = probeLifecycleHook(probe, manager)
	}
	if hooks.Retention == nil && lifecycleEnabled(schedule.RetentionInterval, schedule.RunOnStart) && usageRepo != nil {
		hooks.Retention = usageRetentionLifecycleHook(usageRepo)
	}
	return lifecycle.Jobs(hooks, schedule)
}

func lifecycleEnabled(interval time.Duration, runOnStart bool) bool {
	return interval > 0 || runOnStart
}

// probeLifecycleHook 保持网络探活位于 owner/process lock 外。只有 PlanProbe 成功后，
// 才短暂取得 accounts owner permit 执行 Commit；不得调用 Refresh，因为它会把探活
// 锁进写临界区。
func probeLifecycleHook(probe *accounts.ProbeRefresher, manager *control.Manager) lifecycle.Hook {
	return func(ctx context.Context, _ time.Time) error {
		plan, err := probe.PlanProbe(ctx, accounts.ProbeOptions{})
		if err != nil {
			return err
		}
		return manager.WithWrite(control.DomainAccounts, ctx, func(ctx context.Context) error {
			_, err := probe.Commit(ctx, plan)
			return err
		})
	}
}

// usageRetentionLifecycleHook 复用 UsageRepository 的单次 DomainUsage owner gate。
// RunRetention 已在仓库内部取得 permit；这里不得再包 WithWrite，避免不可重入锁死锁。
func usageRetentionLifecycleHook(repository usage.UsageRepository) lifecycle.Hook {
	return func(ctx context.Context, _ time.Time) error {
		_, err := repository.RunRetention(ctx, 0, usage.WriteMeta{}, usage.Actor{ID: "go-lifecycle"})
		return err
	}
}

// registerLifecycleJobs 在 runtime 启动前注册任务。非法/重复任务不阻断 HTTP 组合根，
// 但以结构化脱敏字段记录拒绝原因。
func registerLifecycleJobs(logger *observability.Logger, runtime *lifecycle.Runtime, jobs []lifecycle.Job) {
	if runtime == nil {
		return
	}
	for _, job := range jobs {
		if err := runtime.Add(job); err != nil && logger != nil {
			logger.Warning(map[string]any{
				"event":  "lifecycle_job_add_rejected",
				"job":    job.Name,
				"reason": err.Error(),
			})
		}
	}
}

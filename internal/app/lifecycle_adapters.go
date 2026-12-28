package app

import (
	"context"
	"time"

	"github.com/jiujiu532/jovemage/internal/accounts"
	"github.com/jiujiu532/jovemage/internal/lifecycle"
	"github.com/jiujiu532/jovemage/internal/observability"
	"github.com/jiujiu532/jovemage/internal/usage"
)

// lifecycleJobs 汇总显式 Hook 与已接入的安全内建适配器。默认零 Schedule 不产生
// Job；自定义同名 Hook 优先，避免一个周期重复执行同一业务职责。
func lifecycleJobs(hooks lifecycle.Hooks, schedule lifecycle.Schedule, probe *accounts.ProbeRefresher, usageRepo usage.UsageRepository) []lifecycle.Job {
	if hooks.QuotaRefresh == nil && schedule.QuotaRefreshInterval > 0 && probe != nil {
		hooks.QuotaRefresh = probeLifecycleHook(probe)
	}
	if hooks.Retention == nil && lifecycleEnabled(schedule.RetentionInterval, schedule.RunOnStart) && usageRepo != nil {
		hooks.Retention = usageRetentionLifecycleHook(usageRepo)
	}
	return lifecycle.Jobs(hooks, schedule)
}

func lifecycleEnabled(interval time.Duration, runOnStart bool) bool {
	return interval > 0 || runOnStart
}

// probeLifecycleHook 先在写临界区外执行网络探活 PlanProbe，成功后直接调用 Commit 提交结果。
func probeLifecycleHook(probe *accounts.ProbeRefresher) lifecycle.Hook {
	return func(ctx context.Context, _ time.Time) error {
		plan, err := probe.PlanProbe(ctx, accounts.ProbeOptions{})
		if err != nil {
			return err
		}
		_, err = probe.Commit(ctx, plan)
		return err
	}
}

// usageRetentionLifecycleHook 委托 UsageRepository 执行日志/用量保留期归档清理。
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

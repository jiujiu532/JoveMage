import { Activity, CheckCircle2, Gauge, Radio, Timer } from 'lucide-react'
import type { MonitorRealtimeSnapshot } from '@/contracts/console'
import { cn } from '@/lib/utils'
import {
  DEFAULT_SLOW_THRESHOLD_MS,
  formatDurationMs,
  formatSuccessRate,
} from './monitorFormat'

export interface MonitorMetricsProps {
  snapshot: MonitorRealtimeSnapshot
  hasActiveFilters: boolean
}

const KPI_CELL_CLASS =
  'flex min-w-0 flex-col gap-1 px-4 py-3 text-left transition-colors hover:bg-[var(--hover)]/60'

/**
 * 实时监控 5 列等宽 KPI 整条（与概览 KPI 同源高克制排印，去冗余彩色 Badge）：
 * 1) 在途请求（含 activeTruncated 显性提示）
 * 2) 已完成窗口（筛选后数量 / 内存窗口保有量）
 * 3) 成功率（空样本显 `—`，分列成功 / 失败 / 限流）
 * 4) P95 / 平均耗时（缺样本显 `—`，显式标注有效样本数）
 * 5) 慢请求（仅耗时超阈值，独立展示超慢 ≥120s 与失败计数）
 */
export function MonitorMetrics({
  snapshot,
  hasActiveFilters,
}: MonitorMetricsProps) {
  const { capabilities, window: win, summary } = snapshot
  const slowThresholdMs =
    capabilities.slowThresholdMs > 0
      ? capabilities.slowThresholdMs
      : DEFAULT_SLOW_THRESHOLD_MS
  const slowThresholdSec = Math.round(slowThresholdMs / 1_000)

  const successSubtext = (() => {
    if (summary.completed === 0) {
      return '当前窗口暂无已完成样本'
    }
    const parts = [
      `成功 ${summary.success.toLocaleString('zh-CN')}`,
      `失败 ${summary.failed.toLocaleString('zh-CN')}`,
      `限流 ${summary.rateLimited.toLocaleString('zh-CN')}`,
    ]
    if (summary.unknown > 0) {
      parts.push(`未知 ${summary.unknown.toLocaleString('zh-CN')}`)
    }
    return parts.join(' · ')
  })()

  const latencyMainValue = capabilities.p95Latency
    ? formatDurationMs(summary.p95DurationMs)
    : '—'

  const latencySubtext = (() => {
    if (!capabilities.durationTracking && !capabilities.p95Latency) {
      return '未开启该项采集'
    }
    const avgLabel = capabilities.durationTracking
      ? formatDurationMs(summary.avgDurationMs)
      : '—'
    const base = `均值 ${avgLabel} · 样本 ${summary.durationSampleCount.toLocaleString('zh-CN')}`
    if (!capabilities.p95Latency) {
      return `P95 未采集 · ${base}`
    }
    return base
  })()

  const activeSubtext = !capabilities.activeTracking
    ? '未开启该项采集'
    : win.activeTruncated
      ? `共 ${win.active.toLocaleString('zh-CN')} · 明细截断 ${win.activeCapacity}`
      : `当前在途 ${win.active.toLocaleString('zh-CN')} / 上限 ${win.activeCapacity}`

  const completedSubtext = hasActiveFilters
    ? `筛选命中 · 窗口 ${win.completed.toLocaleString('zh-CN')} / ${win.completedCapacity.toLocaleString('zh-CN')}`
    : `窗口 ${win.completed.toLocaleString('zh-CN')} / ${win.completedCapacity.toLocaleString('zh-CN')}`

  const slowSubtext = capabilities.durationTracking
    ? `超慢 ≥120s ${summary.verySlowCount} · 失败 ${summary.failed}`
    : '未开启该项采集'

  return (
    <section aria-label="实时监控关键指标">
      <div
        data-slot="monitor-kpi-strip"
        className="grid grid-cols-2 divide-y divide-[var(--border)]/70 overflow-hidden rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--elevation-sm)] sm:grid-cols-3 sm:divide-x lg:grid-cols-5 lg:divide-y-0"
      >
        {/* 第 1 格：在途请求 */}
        <div data-testid="kpi-active" className={KPI_CELL_CLASS}>
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <Radio
              className={cn(
                'size-3.5 shrink-0',
                capabilities.activeTracking && summary.active > 0
                  ? 'text-[var(--primary)]'
                  : 'text-[var(--status-info-bar)]',
              )}
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>在途请求</span>
          </span>
          <span className="font-sans text-[22px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums">
            {capabilities.activeTracking
              ? summary.active.toLocaleString('zh-CN')
              : '—'}
          </span>
          <span
            className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
            title={activeSubtext}
          >
            {activeSubtext}
          </span>
        </div>

        {/* 第 2 格：已完成窗口 */}
        <div data-testid="kpi-completed" className={KPI_CELL_CLASS}>
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <Activity
              className="size-3.5 shrink-0 text-[var(--status-info-bar)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>已完成窗口</span>
          </span>
          <span className="font-sans text-[22px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums">
            {summary.completed.toLocaleString('zh-CN')}
          </span>
          <span
            className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
            title={`保留最近 ${win.completed} / ${win.completedCapacity} 条已完成调用`}
          >
            {completedSubtext}
          </span>
        </div>

        {/* 第 3 格：成功率 */}
        <div data-testid="kpi-success-rate" className={KPI_CELL_CLASS}>
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <CheckCircle2
              className="size-3.5 shrink-0 text-[var(--status-normal-bar)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>成功率</span>
          </span>
          <span className="font-sans text-[22px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums">
            {formatSuccessRate(summary.successRate)}
          </span>
          <span
            className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
            title={successSubtext}
          >
            {successSubtext}
          </span>
        </div>

        {/* 第 4 格：P95 / 平均耗时 */}
        <div data-testid="kpi-latency" className={KPI_CELL_CLASS}>
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <Gauge
              className="size-3.5 shrink-0 text-[var(--chart-6)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>P95 / 平均耗时</span>
          </span>
          <span className="font-sans text-[22px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums">
            {latencyMainValue}
          </span>
          <span
            className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
            title={latencySubtext}
          >
            {latencySubtext}
          </span>
        </div>

        {/* 第 5 格：慢请求（与失败严格分离） */}
        <div data-testid="kpi-slow" className={KPI_CELL_CLASS}>
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <Timer
              className={cn(
                'size-3.5 shrink-0',
                capabilities.durationTracking && summary.slowCount > 0
                  ? 'text-[var(--status-limited-bar)]'
                  : 'text-[var(--muted-foreground)]',
              )}
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>慢请求 (≥{slowThresholdSec}s)</span>
          </span>
          <span
            className={cn(
              'font-sans text-[22px] leading-tight font-semibold tracking-tight tabular-nums',
              capabilities.durationTracking && summary.slowCount > 0
                ? 'text-[var(--status-limited)]'
                : 'text-[var(--foreground)]',
            )}
          >
            {capabilities.durationTracking
              ? summary.slowCount.toLocaleString('zh-CN')
              : '—'}
          </span>
          <span
            className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
            title={slowSubtext}
          >
            {slowSubtext}
          </span>
        </div>
      </div>
    </section>
  )
}

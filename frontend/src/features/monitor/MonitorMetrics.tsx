import {
  Activity,
  CircleCheck,
  Gauge,
  Radio,
  Timer,
} from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { Card } from '@/components/ui/card'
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

function getSuccessRateBadge(rate: number): {
  label: string
  variant: 'normal' | 'limited' | 'abnormal'
} {
  if (rate >= 90) return { label: '平稳', variant: 'normal' }
  if (rate >= 80) return { label: '波动', variant: 'limited' }
  return { label: '告警', variant: 'abnormal' }
}

/**
 * DawmUI 五格无缝监控 KPI 整条：
 * 1) 在途请求（含 activeTruncated 显性提示）
 * 2) 已完成窗口（筛选后数量 / 进程内存窗口保有量）
 * 3) 成功率（空样本显 `—`，分列成功 / 失败 / 限流 429）
 * 4) P95 / 平均耗时（缺样本显 `—`，显式标注有效样本数）
 * 5) 慢请求（仅耗时超阈值，独立展示超慢 ≥120s 与失败计数，明确区分慢与失败）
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

  const rateBadge =
    summary.successRate !== null
      ? getSuccessRateBadge(summary.successRate)
      : null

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
      return '当前接口未提供该采集能力'
    }
    const avgLabel = capabilities.durationTracking
      ? formatDurationMs(summary.avgDurationMs)
      : '—'
    const base = `均值 ${avgLabel} · 样本 ${summary.durationSampleCount.toLocaleString('zh-CN')}`
    if (!capabilities.p95Latency) {
      return `P95 未提供 · ${base}`
    }
    return base
  })()

  return (
    <section aria-label="实时监控关键指标">
      <Card className="grid grid-cols-2 overflow-hidden text-[12px] num-tabular min-[1080px]:grid-cols-5">
        {/* 第 1 格：在途请求 */}
        <div
          data-testid="kpi-active"
          className="col-span-2 flex flex-col justify-between gap-1 px-[14px] py-[13px] transition-colors hover:bg-[var(--hover)]/60 min-[1080px]:col-span-1 min-[1280px]:px-[16px]"
        >
          <span className="flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <Radio
              size={14}
              className={cn(
                'shrink-0',
                capabilities.activeTracking && summary.active > 0
                  ? 'text-[var(--primary)]'
                  : 'text-[var(--status-info)]',
              )}
              aria-hidden="true"
            />
            <span>在途请求</span>
          </span>
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-[22px] font-semibold leading-tight tracking-tight text-[var(--foreground)]">
              {capabilities.activeTracking
                ? summary.active.toLocaleString('zh-CN')
                : '—'}
            </span>
            {capabilities.activeTracking && win.activeTruncated && (
              <Badge
                variant="limited"
                className="h-[19px] px-1.5 text-[10.5px]"
              >
                明细截断 {win.activeCapacity}
              </Badge>
            )}
          </div>
          <span className="truncate text-[11.5px] text-[var(--muted-foreground)]">
            {!capabilities.activeTracking
              ? '当前接口未提供该采集能力'
              : win.activeTruncated
                ? `进程在途 ${win.active.toLocaleString('zh-CN')} · 明细上限 ${win.activeCapacity}`
                : `进程在途 ${win.active.toLocaleString('zh-CN')} / 上限 ${win.activeCapacity}`}
          </span>
        </div>

        {/* 第 2 格：已完成窗口 */}
        <div
          data-testid="kpi-completed"
          className="flex flex-col justify-between gap-1 border-t px-[14px] py-[13px] transition-colors hover:bg-[var(--hover)]/60 odd:border-l min-[1080px]:border-t-0 min-[1080px]:border-l min-[1280px]:px-[16px]"
        >
          <span className="flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <Activity
              size={14}
              className="shrink-0 text-[var(--status-info)]"
              aria-hidden="true"
            />
            <span>已完成窗口</span>
          </span>
          <div className="flex items-center gap-2">
            <span className="text-[22px] font-semibold leading-tight tracking-tight text-[var(--foreground)]">
              {summary.completed.toLocaleString('zh-CN')}
            </span>
            {hasActiveFilters && (
              <Badge variant="info" className="h-[19px] px-1.5 text-[10.5px]">
                筛选命中
              </Badge>
            )}
          </div>
          <span
            className="truncate text-[11.5px] text-[var(--muted-foreground)]"
            title={`进程内存保留 ${win.completed} / ${win.completedCapacity} 条已完成调用`}
          >
            窗口 {win.completed.toLocaleString('zh-CN')} /{' '}
            {win.completedCapacity.toLocaleString('zh-CN')}
          </span>
        </div>

        {/* 第 3 格：成功率 */}
        <div
          data-testid="kpi-success-rate"
          className="flex flex-col justify-between gap-1 border-t px-[14px] py-[13px] transition-colors hover:bg-[var(--hover)]/60 odd:border-l min-[1080px]:border-t-0 min-[1080px]:border-l min-[1280px]:px-[16px]"
        >
          <span className="flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <CircleCheck
              size={14}
              className="shrink-0 text-[var(--status-normal-bar)]"
              aria-hidden="true"
            />
            <span>成功率</span>
          </span>
          <div className="flex items-center gap-2">
            <span className="text-[22px] font-semibold leading-tight tracking-tight text-[var(--foreground)]">
              {formatSuccessRate(summary.successRate)}
            </span>
            {rateBadge && (
              <Badge
                variant={rateBadge.variant}
                className="h-[19px] px-1.5 text-[10.5px]"
              >
                {rateBadge.label}
              </Badge>
            )}
          </div>
          <span
            className="truncate text-[11.5px] text-[var(--muted-foreground)]"
            title={successSubtext}
          >
            {successSubtext}
          </span>
        </div>

        {/* 第 4 格：P95 / 平均耗时 */}
        <div
          data-testid="kpi-latency"
          className="flex flex-col justify-between gap-1 border-t px-[14px] py-[13px] transition-colors hover:bg-[var(--hover)]/60 odd:border-l min-[1080px]:border-t-0 min-[1080px]:border-l min-[1280px]:px-[16px]"
        >
          <span className="flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <Gauge
              size={14}
              className="shrink-0 text-[var(--chart-6)]"
              aria-hidden="true"
            />
            <span>P95 / 平均耗时</span>
          </span>
          <div className="flex items-baseline gap-2">
            <span className="text-[22px] font-semibold leading-tight tracking-tight text-[var(--foreground)]">
              {latencyMainValue}
            </span>
          </div>
          <span
            className="truncate text-[11.5px] text-[var(--muted-foreground)]"
            title={latencySubtext}
          >
            {latencySubtext}
          </span>
        </div>

        {/* 第 5 格：慢请求（与失败严格分离） */}
        <div
          data-testid="kpi-slow"
          className="flex flex-col justify-between gap-1 border-t px-[14px] py-[13px] transition-colors hover:bg-[var(--hover)]/60 odd:border-l min-[1080px]:border-t-0 min-[1080px]:border-l min-[1280px]:px-[16px]"
        >
          <span className="flex items-center gap-1.5 text-[var(--muted-foreground)]">
            <Timer
              size={14}
              className={cn(
                'shrink-0',
                capabilities.durationTracking && summary.slowCount > 0
                  ? 'text-[var(--status-limited)]'
                  : 'text-[var(--muted-foreground)]',
              )}
              aria-hidden="true"
            />
            <span>慢请求 (≥{slowThresholdSec}s)</span>
          </span>
          <div className="flex items-center gap-2">
            <span
              className={cn(
                'text-[22px] font-semibold leading-tight tracking-tight',
                capabilities.durationTracking && summary.slowCount > 0
                  ? 'text-[var(--status-limited)]'
                  : 'text-[var(--foreground)]',
              )}
            >
              {capabilities.durationTracking
                ? summary.slowCount.toLocaleString('zh-CN')
                : '—'}
            </span>
            {capabilities.durationTracking && summary.verySlowCount > 0 && (
              <Badge
                variant="abnormal"
                className="h-[19px] px-1.5 text-[10.5px]"
              >
                超慢 {summary.verySlowCount}
              </Badge>
            )}
          </div>
          <span
            className="truncate text-[11.5px] text-[var(--muted-foreground)]"
            title={
              capabilities.durationTracking
                ? `超慢 ≥120s ${summary.verySlowCount} · 失败 ${summary.failed}`
                : '当前接口未提供该采集能力'
            }
          >
            {capabilities.durationTracking
              ? `超慢 ≥120s ${summary.verySlowCount} · 失败 ${summary.failed}`
              : '当前接口未提供该采集能力'}
          </span>
        </div>
      </Card>
    </section>
  )
}

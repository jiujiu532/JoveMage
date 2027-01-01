import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  Gauge,
  Radio,
} from 'lucide-react'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import type { MonitorRealtimeSnapshot } from '@/contracts/console'
import { cn } from '@/lib/utils'
import {
  formatApproxP95Label,
  formatDurationMs,
  formatInt,
  formatP95TooltipDetail,
  formatSuccessRate,
} from './monitorFormat'

export interface MonitorMetricsProps {
  snapshot: MonitorRealtimeSnapshot
  /** 仅在同会话、同监控代次且存在前次有效快照时传入并发差值；首次或换代必须为 null */
  activeDelta: number | null
}

const TILE_BASE =
  'flex min-w-0 flex-col justify-between gap-1 px-3 py-3 min-[641px]:px-4 min-[641px]:py-3.5 text-left transition-colors hover:bg-[var(--hover)]/50'

/**
 * 第一层：五项真实实时 KPI 条（桌面 5 等分单卡，手机 <=640px 3+2 栅格）：
 * 1) 入口 RPM（近 60 秒，<60s 标「采集中」绝不外推）
 * 2) 当前并发（含同代较上次变化与未分线在途附注）
 * 3) 成功率（完成为 0 显 `—`，未知单列）
 * 4) P95 耗时（近似标 `≈` / 溢出标 `> 下界`，Tooltip 披露直方图区间与降级提示）
 * 5) 异常请求（429 + 其余 ≥400 互斥去重，超时仅在 >0 时单列，慢请求绝不算失败）
 */
export function MonitorMetrics({
  snapshot,
  activeDelta,
}: MonitorMetricsProps) {
  const { capabilities, summary, dashboard } = snapshot

  // 1) 入口 RPM
  const rpmMain = (() => {
    if (!dashboard) return '—'
    if (!dashboard.complete) return '采集中'
    return formatInt(dashboard.totals.starts)
  })()

  const rpmSub = (() => {
    if (!dashboard) return '旧服务未提供 60 秒吞吐'
    if (!dashboard.complete) {
      return `已记录 ${formatInt(dashboard.totals.starts)} 次 / ${dashboard.coverageSeconds} 秒（不外推）`
    }
    return `${dashboard.totals.rps.toFixed(1)} 次 / 秒`
  })()

  const rpmTooltip = dashboard
    ? '近 60 秒进入图片服务的调用次数（含生成、编辑、单图诊断、预检拒绝与幂等重放，不含更早鉴权拒绝；非真实出站或计费数）。'
    : '当前服务端未返回 60 秒滚动聚合，无法统计入口 RPM（绝不以近期明细外推）。'

  // 2) 当前并发
  const activeCount = dashboard ? dashboard.totals.active : summary.active
  const activeMain = capabilities.activeTracking ? formatInt(activeCount) : '—'
  const activeSub = (() => {
    if (!capabilities.activeTracking) return '未开启在途跟踪'
    if (!dashboard) {
      return activeCount === 0 ? '暂无在途' : '近期窗口在途'
    }
    const parts: string[] = []
    if (activeDelta !== null) {
      if (activeDelta > 0) {
        parts.push(`较上次 +${formatInt(activeDelta)}`)
      } else if (activeDelta < 0) {
        parts.push(`较上次 -${formatInt(Math.abs(activeDelta))}`)
      } else {
        parts.push('较上次 持平')
      }
    }
    if (dashboard.unassigned.active > 0) {
      parts.push(`未分线 ${formatInt(dashboard.unassigned.active)}`)
    }
    if (parts.length > 0) {
      return parts.join(' · ')
    }
    return activeCount === 0 ? '暂无在途' : '当前在途'
  })()

  // 3) 成功率
  const completedCount = dashboard
    ? dashboard.totals.completed
    : summary.completed
  const successRateVal = dashboard
    ? dashboard.totals.successRate
    : summary.successRate
  const unknownCount = dashboard ? dashboard.totals.unknown : summary.unknown
  const successMain =
    completedCount > 0 && successRateVal !== null
      ? formatSuccessRate(successRateVal, 2)
      : '—'
  const successSub = (() => {
    if (completedCount <= 0) return '暂无完成样本'
    const base = dashboard
      ? `完成 ${formatInt(completedCount)}`
      : `近期完成 ${formatInt(completedCount)}`
    return unknownCount > 0 ? `${base} · 未知 ${formatInt(unknownCount)}` : base
  })()

  // 4) P95 耗时
  const p95Samples = dashboard
    ? dashboard.totals.durationSampleCount
    : summary.durationSampleCount
  const p95Main = (() => {
    if (!capabilities.p95Latency) return '—'
    if (!dashboard) {
      return p95Samples > 0 ? formatDurationMs(summary.p95DurationMs) : '—'
    }
    return formatApproxP95Label({
      p95DurationMs: dashboard.totals.p95DurationMs,
      p95Approx: dashboard.totals.p95Approx,
      p95LowerMs: dashboard.totals.p95LowerMs,
      p95Overflow: dashboard.totals.p95Overflow,
      durationSampleCount: dashboard.totals.durationSampleCount,
    })
  })()

  const p95Sub = (() => {
    if (!capabilities.durationTracking && !capabilities.p95Latency) {
      return '未开启耗时采集'
    }
    if (p95Samples <= 0) return '暂无耗时样本'
    const avgVal = dashboard
      ? dashboard.totals.avgDurationMs
      : summary.avgDurationMs
    const avgText = capabilities.durationTracking
      ? `平均 ${formatDurationMs(avgVal)}`
      : `样本 ${formatInt(p95Samples)}`
    if (dashboard?.totals.p95Degraded) {
      return `${avgText} · 精度降级`
    }
    return avgText
  })()

  const p95Tooltip = dashboard
    ? formatP95TooltipDetail({
        p95DurationMs: dashboard.totals.p95DurationMs,
        p95Approx: dashboard.totals.p95Approx,
        p95LowerMs: dashboard.totals.p95LowerMs,
        p95Overflow: dashboard.totals.p95Overflow,
        p95Degraded: dashboard.totals.p95Degraded,
        durationSampleCount: dashboard.totals.durationSampleCount,
      })
    : formatP95TooltipDetail({
        p95DurationMs: summary.p95DurationMs,
        p95Approx: false,
        durationSampleCount: summary.durationSampleCount,
      })

  // 5) 异常请求（429 + 其余 >=400 互斥去重，慢请求绝不计入失败）
  const exceptionsTotal = dashboard
    ? dashboard.totals.exceptions
    : summary.failed + summary.rateLimited
  const failedCount = dashboard ? dashboard.totals.failed : summary.failed
  const rateLimitedCount = dashboard
    ? dashboard.totals.rateLimited
    : summary.rateLimited
  const timeoutCount = dashboard ? dashboard.totals.timeout : 0

  const exceptionsMain = formatInt(exceptionsTotal)
  const exceptionsSub = (() => {
    if (exceptionsTotal <= 0) return '暂无异常'
    const parts = [
      `失败 ${formatInt(failedCount)}`,
      `限流 ${formatInt(rateLimitedCount)}`,
    ]
    if (timeoutCount > 0) {
      parts.push(`超时 ${formatInt(timeoutCount)}`)
    }
    return parts.join(' · ')
  })()

  return (
    <section aria-label="实时监控关键指标">
      <div
        data-slot="monitor-kpi-strip"
        className="grid grid-cols-6 overflow-hidden rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--elevation-sm)] min-[641px]:grid-cols-5"
      >
        {/* 第 1 格：入口 RPM */}
        <Tooltip>
          <TooltipTrigger asChild>
            <div
              data-testid="kpi-rpm"
              tabIndex={0}
              className={cn(
                TILE_BASE,
                'col-span-2 outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-[var(--focus-ring)] min-[641px]:col-span-1',
              )}
            >
              <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
                <Activity
                  className="hidden size-3.5 shrink-0 text-[var(--primary)] min-[641px]:inline-block"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span className="truncate">入口 RPM</span>
              </span>
              <span
                className={cn(
                  'font-sans leading-tight font-semibold tracking-tight tabular-nums',
                  dashboard && !dashboard.complete
                    ? 'text-[18px] text-[var(--status-info)] min-[641px]:text-[20px]'
                    : 'text-[20px] text-[var(--foreground)] min-[641px]:text-[24px]',
                )}
              >
                {rpmMain}
              </span>
              <span
                className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
                title={rpmSub}
              >
                {rpmSub}
              </span>
            </div>
          </TooltipTrigger>
          <TooltipContent side="bottom" className="max-w-xs leading-relaxed">
            {rpmTooltip}
          </TooltipContent>
        </Tooltip>

        {/* 第 2 格：当前并发 */}
        <div
          data-testid="kpi-active"
          className={cn(
            TILE_BASE,
            'col-span-2 border-l border-[var(--border)]/70 min-[641px]:col-span-1',
          )}
        >
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <Radio
              className={cn(
                'hidden size-3.5 shrink-0 min-[641px]:inline-block',
                capabilities.activeTracking && activeCount > 0
                  ? 'text-[var(--primary)]'
                  : 'text-[var(--muted-foreground)]',
              )}
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span className="truncate">当前并发</span>
          </span>
          <span className="font-sans text-[20px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums min-[641px]:text-[24px]">
            {activeMain}
          </span>
          <span
            className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
            title={activeSub}
          >
            {activeSub}
          </span>
        </div>

        {/* 第 3 格：成功率 */}
        <div
          data-testid="kpi-success-rate"
          className={cn(
            TILE_BASE,
            'col-span-2 border-l border-[var(--border)]/70 min-[641px]:col-span-1',
          )}
        >
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <CheckCircle2
              className="hidden size-3.5 shrink-0 text-[var(--status-normal-bar)] min-[641px]:inline-block"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span className="truncate">成功率</span>
          </span>
          <span className="font-sans text-[20px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums min-[641px]:text-[24px]">
            {successMain}
          </span>
          <span
            className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
            title={successSub}
          >
            {successSub}
          </span>
        </div>

        {/* 第 4 格：P95 耗时 */}
        <Tooltip>
          <TooltipTrigger asChild>
            <div
              data-testid="kpi-latency"
              tabIndex={0}
              title={p95Tooltip ?? undefined}
              className={cn(
                TILE_BASE,
                'col-span-3 border-t border-[var(--border)]/70 outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-[var(--focus-ring)] min-[641px]:col-span-1 min-[641px]:border-t-0 min-[641px]:border-l',
              )}
            >
              <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
                <Gauge
                  className="hidden size-3.5 shrink-0 text-[var(--primary)] min-[641px]:inline-block"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span className="truncate">P95 耗时</span>
              </span>
              <span className="font-sans text-[20px] leading-tight font-semibold tracking-tight text-[var(--foreground)] tabular-nums min-[641px]:text-[24px]">
                {p95Main}
              </span>
              <span
                className={cn(
                  'truncate font-sans text-[11.5px] tabular-nums',
                  dashboard?.totals.p95Degraded
                    ? 'text-[var(--status-limited)]'
                    : 'text-[var(--muted-foreground)]',
                )}
                title={p95Sub}
              >
                {p95Sub}
              </span>
            </div>
          </TooltipTrigger>
          {p95Tooltip && (
            <TooltipContent side="bottom" className="max-w-xs leading-relaxed">
              {p95Tooltip}
            </TooltipContent>
          )}
        </Tooltip>

        {/* 第 5 格：异常请求 */}
        <div
          data-testid="kpi-exceptions"
          className={cn(
            TILE_BASE,
            'col-span-3 border-t border-l border-[var(--border)]/70 min-[641px]:col-span-1 min-[641px]:border-t-0',
          )}
        >
          <span className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
            <AlertTriangle
              className={cn(
                'hidden size-3.5 shrink-0 min-[641px]:inline-block',
                exceptionsTotal > 0
                  ? 'text-[var(--status-abnormal-bar)]'
                  : 'text-[var(--muted-foreground)]',
              )}
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span className="truncate">异常请求</span>
          </span>
          <span
            className={cn(
              'font-sans text-[20px] leading-tight font-semibold tracking-tight tabular-nums min-[641px]:text-[24px]',
              exceptionsTotal > 0
                ? 'text-[var(--status-abnormal)]'
                : 'text-[var(--foreground)]',
            )}
          >
            {exceptionsMain}
          </span>
          <span
            className="truncate font-sans text-[11.5px] text-[var(--muted-foreground)] tabular-nums"
            title={exceptionsSub}
          >
            {exceptionsSub}
          </span>
        </div>
      </div>
    </section>
  )
}

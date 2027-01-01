import { useMemo } from 'react'
import { AlertTriangle } from 'lucide-react'
import { Card } from '@/components/ui/card'
import type {
  ModelCatalogLineItem,
  ModelCatalogSnapshot,
  MonitorRealtimeDashboard,
} from '@/contracts/console'
import { cn } from '@/lib/utils'
import {
  formatApproxP95Label,
  formatCatalogLineStatus,
  formatInt,
  formatMonitorTime,
  formatSuccessRate,
  normalizeDashboardLines,
  type MonitorLineFilterValue,
} from './monitorFormat'

export interface MonitorLineLoadCardProps {
  dashboard: MonitorRealtimeDashboard | null
  catalog: ModelCatalogSnapshot | null
  catalogUpdatedAt: string | null
  catalogError: string | null
  catalogAvailable: boolean
  selectedLineFilter: MonitorLineFilterValue
  onToggleLineFilter: (lineKey: MonitorLineFilterValue) => void
}

/**
 * 第二层右侧（4 栏）：四条规范线路负载卡
 * - 固定顺序展示 ChatGPT · Web / ChatGPT · Codex / Vivify / igly；
 * - 将流量表现（并发、分配速率、成功率、P95）与 /api/model-catalog 目录就绪度严格分离，无流量显「就绪 · 无流量」不误报宕机；
 * - 点击线路或底部「未分线」仅筛选下方明细工作区，再点清除，绝不改变全局 KPI 与趋势。
 */
export function MonitorLineLoadCard({
  dashboard,
  catalog,
  catalogUpdatedAt,
  catalogError,
  catalogAvailable,
  selectedLineFilter,
  onToggleLineFilter,
}: MonitorLineLoadCardProps) {
  const lines = useMemo(
    () => normalizeDashboardLines(dashboard?.lines),
    [dashboard],
  )

  const catalogByKey = useMemo(() => {
    const map = new Map<string, ModelCatalogLineItem>()
    if (!catalog) return map
    for (const item of catalog.lines) {
      map.set(`${item.channelId}:${item.lineId}`, item)
    }
    return map
  }, [catalog])

  const totalActive = dashboard?.totals.active ?? 0
  const unassigned = dashboard?.unassigned ?? null

  const handleToggle = (key: MonitorLineFilterValue) => {
    onToggleLineFilter(selectedLineFilter === key ? 'all' : key)
  }

  return (
    <Card
      data-slot="monitor-line-load-card"
      className="flex h-full min-w-0 flex-col overflow-hidden [--monitor-plot:#b85d2e] dark:[--monitor-plot:#d96e39] forced-colors:[--monitor-plot:CanvasText]"
    >
      {/* 卡头 */}
      <div className="flex items-center justify-between gap-2 px-4 pt-3.5 pb-2">
        <h2 className="text-[14px] font-semibold tracking-[-0.01em] text-[var(--foreground)]">
          线路负载
        </h2>
        <span className="text-[11.5px] text-[var(--muted-foreground)]">
          {dashboard ? '按并发占比 · 点选筛明细' : '点选筛下方明细'}
        </span>
      </div>

      {/* 四条规范线路固定顺序列表 */}
      <div
        role="group"
        aria-label="四线路负载与筛选"
        className="flex flex-1 flex-col divide-y divide-[var(--border)]/70 border-t border-[var(--border)]/70 px-3.5"
      >
        {lines.map((line) => {
          const isSelected = selectedLineFilter === line.key
          const catalogItem = catalogByKey.get(line.key)
          const readiness = formatCatalogLineStatus(
            catalogItem,
            catalogError,
            catalogAvailable,
          )
          const hasTraffic =
            Boolean(dashboard) &&
            (line.active > 0 || line.assigned > 0 || line.completed > 0)
          const sharePct =
            dashboard && totalActive > 0
              ? Math.max(0, Math.min(100, (line.active / totalActive) * 100))
              : 0

          // 严格分离流量表现与目录就绪度
          const statusSummary = (() => {
            if (!dashboard) {
              if (readiness.label) {
                return {
                  text: readiness.label,
                  toneClass:
                    readiness.tone === 'warn'
                      ? 'text-[var(--status-limited)]'
                      : readiness.tone === 'disabled'
                        ? 'text-[var(--status-disabled)]'
                        : 'text-[var(--muted-foreground)]',
                }
              }
              return { text: '无分线统计', toneClass: 'text-[var(--muted-foreground)]' }
            }

            if (line.exceptions > 0) {
              const prefix = readiness.label ? `${readiness.label} · ` : ''
              return {
                text: `${prefix}异常 ${formatInt(line.exceptions)}`,
                toneClass: 'font-medium text-[var(--status-abnormal)]',
              }
            }

            if (!hasTraffic) {
              if (readiness.label === '就绪') {
                return {
                  text: '就绪 · 无流量',
                  toneClass: 'text-[var(--muted-foreground)]',
                }
              }
              if (readiness.label) {
                return {
                  text: readiness.label,
                  toneClass:
                    readiness.tone === 'warn'
                      ? 'text-[var(--status-limited)]'
                      : readiness.tone === 'disabled'
                        ? 'text-[var(--status-disabled)]'
                        : 'text-[var(--muted-foreground)]',
                }
              }
              return {
                text: '无流量',
                toneClass: 'text-[var(--muted-foreground)]',
              }
            }

            const prefix = readiness.label ? `${readiness.label} · ` : ''
            return {
              text: `${prefix}正常`,
              toneClass:
                readiness.tone === 'warn'
                  ? 'text-[var(--status-limited)]'
                  : 'text-[var(--status-normal)]',
            }
          })()

          const successText =
            dashboard && line.completed > 0 && line.successRate !== null
              ? formatSuccessRate(line.successRate, 1)
              : '—'
          const p95Text = dashboard
            ? formatApproxP95Label({
                p95DurationMs: line.p95DurationMs,
                p95Approx: line.p95Approx,
                p95LowerMs: line.p95LowerMs,
                p95Overflow: line.p95Overflow,
                durationSampleCount: line.durationSampleCount,
              })
            : '—'

          return (
            <button
              key={line.key}
              type="button"
              data-testid={`monitor-line-${line.key}`}
              aria-pressed={isSelected}
              aria-label={`筛选 ${line.label} 线路明细`}
              title={
                readiness.detail
                  ? `${line.label} · ${readiness.detail}`
                  : line.label
              }
              onClick={() => handleToggle(line.key)}
              className={cn(
                'group -mx-1.5 my-0.5 flex flex-col gap-1.5 rounded-lg px-2 py-2.5 text-left transition-colors outline-none cursor-pointer',
                'focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]',
                isSelected
                  ? 'bg-[var(--primary-soft)] ring-1 ring-[var(--primary-soft-border)]'
                  : 'hover:bg-[var(--hover)]',
              )}
            >
              {/* 首行：线路名 + 目录就绪与异常摘要 */}
              <div className="flex items-center justify-between gap-2 text-[12.5px]">
                <span
                  className={cn(
                    'truncate font-semibold',
                    isSelected
                      ? 'text-[var(--primary-text)]'
                      : 'text-[var(--foreground)]',
                  )}
                >
                  {line.label}
                </span>
                <span
                  className={cn(
                    'inline-flex shrink-0 items-center gap-1 text-[11.5px] whitespace-nowrap num-tabular',
                    statusSummary.toneClass,
                  )}
                >
                  {dashboard && line.exceptions > 0 && (
                    <AlertTriangle
                      className="size-3 shrink-0"
                      strokeWidth={2}
                      aria-hidden="true"
                    />
                  )}
                  <span>{statusSummary.text}</span>
                </span>
              </div>

              {/* 次行：并发 / 分配速率 / 成功率 / P95 */}
              <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-0.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                <span>
                  并发 {dashboard ? formatInt(line.active) : '—'}
                </span>
                <span>
                  分配{' '}
                  {dashboard
                    ? dashboard.complete
                      ? `${formatInt(line.assigned)}/分`
                      : `${formatInt(line.assigned)}次/${dashboard.coverageSeconds}s`
                    : '—'}
                </span>
                <span>{successText}</span>
                <span>{p95Text}</span>
              </div>

              {/* 并发占比条（同色暖陶条，绝不与业务红绿混色） */}
              <div
                aria-hidden="true"
                className="h-1 w-full overflow-hidden rounded-full bg-[var(--elevated)]"
              >
                <div
                  className="h-full rounded-r-full bg-[var(--monitor-plot)] transition-[width] duration-200 ease-out"
                  style={{ width: `${sharePct.toFixed(1)}%` }}
                />
              </div>
            </button>
          )
        })}
      </div>

      {/* 底栏：左 未分线可点击筛选 | 右 目录同步时间或独立降级提示 */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border)]/60 px-4 py-2 text-[11.5px] num-tabular">
        <button
          type="button"
          data-testid="monitor-line-unassigned"
          aria-pressed={selectedLineFilter === 'unassigned'}
          aria-label="筛选未分线请求明细"
          onClick={() => handleToggle('unassigned')}
          className={cn(
            'inline-flex cursor-pointer items-center gap-1 rounded-md px-1.5 py-0.5 transition-colors outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]',
            selectedLineFilter === 'unassigned'
              ? 'bg-[var(--primary-soft)] font-medium text-[var(--primary-text)]'
              : 'text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]',
          )}
        >
          <span>未分线</span>
          {unassigned ? (
            <span>
              · 在途 {formatInt(unassigned.active)} · 完成{' '}
              {formatInt(unassigned.completed)}
            </span>
          ) : (
            <span>· 筛选</span>
          )}
        </button>

        <span className="min-w-0 truncate text-[var(--muted-foreground)]">
          {catalogError ? (
            <span
              data-testid="monitor-catalog-error"
              title={catalogError}
              className="text-[var(--status-limited)]"
            >
              目录同步失败（不影响监控）
            </span>
          ) : catalogUpdatedAt ? (
            `目录 ${formatMonitorTime(catalogUpdatedAt)}`
          ) : (
            '流量与目录独立'
          )}
        </span>
      </div>
    </Card>
  )
}

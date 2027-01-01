import { AlertTriangle, Pause, Play } from 'lucide-react'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { Button } from '@/components/ui/button'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import type { MonitorRealtimeSnapshot } from '@/contracts/console'
import { cn } from '@/lib/utils'
import { formatMonitorTime } from './monitorFormat'

export interface MonitorHeaderControlsProps {
  snapshot: MonitorRealtimeSnapshot | null
  loadError: string | null
  autoRefresh: boolean
  isPageVisible: boolean
  isFetching: boolean
  intervalSecs: number
  intervalOptions: ReadonlyArray<{ value: string; label: string }>
  disabled: boolean
  onToggleAutoRefresh: (next: boolean) => void
  onIntervalChange: (nextValue: string) => void
  onManualRefresh: () => void | Promise<unknown>
}

/**
 * 实时监控页头右侧紧凑控制簇：
 * - 复用 ConsoleShell 的 `headerRight` 槽与页面标题同行对齐，不单开顶部工具栏卡片；
 * - 清晰区分正常更新（含 <60s 采集中进度）、暂停、采集失败保留旧数据、旧服务降级四种采集状态；
 * - 后台轮询静默更新，仅手动刷新驱动 RefreshIconButton 旋转。
 */
export function MonitorHeaderControls({
  snapshot,
  loadError,
  autoRefresh,
  isPageVisible,
  isFetching,
  intervalSecs,
  intervalOptions,
  disabled,
  onToggleAutoRefresh,
  onIntervalChange,
  onManualRefresh,
}: MonitorHeaderControlsProps) {
  const dashboard = snapshot?.dashboard ?? null
  const updatedTimeText = snapshot
    ? formatMonitorTime(dashboard?.asOf || snapshot.updatedAt)
    : null
  const isLegacyDegraded = Boolean(snapshot && !dashboard)
  const isPaused = !autoRefresh || !isPageVisible

  const statusTitle = (() => {
    if (snapshot && loadError) {
      return `采集失败，当前保留同代旧快照（更新于 ${dashboard?.asOf || snapshot.updatedAt}）：${loadError}`
    }
    if (!snapshot && loadError) {
      return `实时监控加载失败：${loadError}`
    }
    if (isLegacyDegraded && snapshot) {
      return `旧服务仅提供近期明细窗口（更新于 ${snapshot.updatedAt}）`
    }
    if (dashboard) {
      const base = `快照时间 ${dashboard.asOf}（覆盖 ${dashboard.coverageSeconds}/${dashboard.windowSeconds}s）`
      return dashboard.clockReset ? `${base} · 检测到时钟跳变已重建窗口` : base
    }
    return '实时监控采集状态'
  })()

  return (
    <div
      data-slot="monitor-header-controls"
      className="flex max-w-full flex-wrap items-center justify-end gap-1.5 text-[12px] sm:gap-2 num-tabular"
    >
      {/* 采集状态灯 + 更新时间 */}
      <span
        data-testid="monitor-freshness-status"
        title={statusTitle}
        className="inline-flex min-w-0 items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]"
      >
        {snapshot && loadError ? (
          <>
            <AlertTriangle
              className="size-3.5 shrink-0 text-[var(--status-abnormal)]"
              strokeWidth={2}
              aria-hidden="true"
            />
            <span className="font-medium whitespace-nowrap text-[var(--status-abnormal)]">
              采集失败 · 旧数据
            </span>
            {updatedTimeText && (
              <span className="whitespace-nowrap text-[var(--muted-foreground)]">
                {updatedTimeText}
              </span>
            )}
          </>
        ) : !snapshot && loadError ? (
          <>
            <AlertTriangle
              className="size-3.5 shrink-0 text-[var(--status-abnormal)]"
              strokeWidth={2}
              aria-hidden="true"
            />
            <span className="font-medium whitespace-nowrap text-[var(--status-abnormal)]">
              采集失败
            </span>
          </>
        ) : isLegacyDegraded ? (
          <>
            <span
              className={cn(
                'size-2 shrink-0 rounded-full',
                isPaused
                  ? 'bg-[var(--status-disabled-bar)]'
                  : 'bg-[var(--status-limited-bar)]',
              )}
              aria-hidden="true"
            />
            <span className="whitespace-nowrap text-[var(--status-limited)]">
              {isPaused ? '已暂停 · 仅提供近期明细' : '仅提供近期明细'}
            </span>
            {updatedTimeText && (
              <span className="whitespace-nowrap text-[var(--muted-foreground)]">
                {updatedTimeText}
              </span>
            )}
          </>
        ) : isPaused ? (
          <>
            <span
              aria-hidden="true"
              className="text-[11px] font-semibold text-[var(--muted-foreground)]"
            >
              ‖
            </span>
            <span className="whitespace-nowrap">已暂停</span>
            {updatedTimeText && (
              <span className="whitespace-nowrap text-[var(--subtle-foreground)]">
                {updatedTimeText}
              </span>
            )}
          </>
        ) : snapshot ? (
          <>
            <span
              className="size-2 shrink-0 rounded-full bg-[var(--status-normal-bar)]"
              aria-hidden="true"
            />
            <span className="whitespace-nowrap text-[var(--foreground)]">
              已更新 {updatedTimeText}
            </span>
            {dashboard && !dashboard.complete && (
              <span
                data-testid="monitor-collecting-badge"
                className="rounded-md bg-[var(--status-info-bg)] px-1.5 py-0.5 text-[11px] font-medium whitespace-nowrap text-[var(--status-info)]"
              >
                采集中 · {dashboard.coverageSeconds}/{dashboard.windowSeconds}s
              </span>
            )}
          </>
        ) : (
          <>
            <span
              className="size-2 shrink-0 rounded-full bg-[var(--status-info-bar)]"
              aria-hidden="true"
            />
            <span className="whitespace-nowrap">采集中…</span>
          </>
        )}
      </span>

      <span
        className="hidden h-4 w-px bg-[var(--border)] sm:inline-block"
        aria-hidden="true"
      />

      {/* 自动刷新 暂停 / 恢复 按钮 */}
      <Button
        type="button"
        size="sm"
        variant="outline"
        disabled={disabled}
        aria-label={autoRefresh ? '暂停自动刷新' : '恢复自动刷新'}
        onClick={() => onToggleAutoRefresh(!autoRefresh)}
        className="h-8 gap-1.5 rounded-lg border-[var(--border)] bg-[var(--card)] px-2.5 text-[12px] font-medium text-[var(--foreground)] shadow-[var(--elevation-sm)] hover:border-[var(--border-strong)] hover:bg-[var(--hover)]"
      >
        {autoRefresh ? (
          <>
            <Pause
              className="size-3 shrink-0 text-[var(--muted-foreground)]"
              strokeWidth={2}
              aria-hidden="true"
            />
            <span>暂停</span>
          </>
        ) : (
          <>
            <Play
              className="size-3 shrink-0 text-[var(--primary)]"
              strokeWidth={2}
              aria-hidden="true"
            />
            <span>恢复</span>
          </>
        )}
      </Button>

      {/* 轮询间隔下拉（5s / 10s / 30s，复用本地偏好） */}
      <Select
        value={String(intervalSecs)}
        disabled={disabled}
        onValueChange={onIntervalChange}
      >
        <SelectTrigger
          size="sm"
          aria-label="刷新间隔"
          className="min-w-[74px] text-[12px] num-tabular"
        >
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {intervalOptions.map((option) => (
            <SelectItem key={option.value} value={option.value}>
              {option.label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>

      {/* 手动刷新（仅手动触发旋转，同时刷新快照与模型目录） */}
      <RefreshIconButton
        fetching={isFetching}
        stale={Boolean(snapshot && loadError)}
        label="刷新实时监控"
        disabled={disabled}
        onRefresh={onManualRefresh}
      />
    </div>
  )
}

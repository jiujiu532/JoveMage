import type { BadgeProps } from '@/components/ui/badge'
import type {
  OverviewStatsCoverage,
  OverviewStatsRange,
} from '@/contracts/console'
import {
  formatChannelLabel,
  formatUtc8DateTime,
  formatUtc8ShortTime,
} from '@/lib/formatters'
import { ACCOUNT_CHANNELS, type AccountChannel } from '@/lib/routes'

export { formatUtc8DateTime, formatUtc8ShortTime }

const RETAINED_CHANNEL_SET: ReadonlySet<string> = new Set<string>(
  ACCOUNT_CHANNELS,
)

export const MODEL_SERIES_COLORS = [
  'var(--model-primary, var(--chart-1))',
  'var(--chart-4)',
  'var(--chart-2)',
  'var(--chart-6)',
  'var(--chart-5)',
  'var(--chart-3)',
  'var(--status-info)',
  'var(--status-normal)',
] as const

export function isRetainedAccountChannel(
  channelId: string,
): channelId is AccountChannel {
  return RETAINED_CHANNEL_SET.has(channelId)
}

export function serializeOverviewStatsRangeKey(
  range: OverviewStatsRange,
): string {
  if (typeof range === 'string') return range
  return `${range.start}..${range.end}`
}

/**
 * 格式化有效响应耗时（毫秒）。无样本或非有限值一律返回破折号，绝不伪造 0ms。
 */
export function formatDurationMs(
  ms: number | null | undefined,
  sampleCount?: number,
): string {
  if (sampleCount !== undefined && sampleCount <= 0) return '—'
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) {
    return '—'
  }
  if (ms < 1000) {
    return `${Math.round(ms)} ms`
  }
  return `${(ms / 1000).toFixed(1)} s`
}

/**
 * 格式化百分比数值（输入为 0–100 百分数）；无样本时返回破折号，绝不报 0.0% 或 NaN。
 */
export function formatRatePercent(rate: number | null | undefined): string {
  if (rate === null || rate === undefined || !Number.isFinite(rate)) {
    return '—'
  }
  return `${rate.toFixed(1)}%`
}

/**
 * 格式化服务端返回的左闭右开 UTC+8 实际统计边界（from → toExclusive）。
 */
export function formatUtc8WindowBoundary(
  from: string | null | undefined,
  toExclusive: string | null | undefined,
): string {
  const start = formatUtc8DateTime(from)
  const end = formatUtc8DateTime(toExclusive)
  if (start === '—' || end === '—') return '—'
  return `${start} → ${end} (UTC+8)`
}

export function formatStatsModelLabel(item: {
  model: string
  present: boolean
  isOther: boolean
}): string {
  if (!item.present) return '未标模型'
  if (item.isOther || item.model === '__other__') return '其他模型'
  return item.model.trim() || '未标模型'
}

export function getStatsModelColor(
  item: { present: boolean; isOther: boolean },
  index: number,
): string {
  if (!item.present) return 'var(--status-disabled-bar)'
  if (item.isOther) return 'var(--muted-foreground)'
  return (
    MODEL_SERIES_COLORS[index % MODEL_SERIES_COLORS.length] ??
    'var(--chart-1)'
  )
}

export function formatStatsChannelLabel(
  item: { channelId: string; present: boolean },
  catalogNameMap?: ReadonlyMap<string, string>,
): string {
  if (!item.present) return '未标渠道'
  const id = item.channelId.trim()
  if (!id) return '未标渠道'
  const fromCatalog = catalogNameMap?.get(id)
  if (fromCatalog && fromCatalog.trim()) return fromCatalog.trim()
  if (isRetainedAccountChannel(id)) {
    return formatChannelLabel(id)
  }
  return id
}

export function getCoverageBadgeMeta(coverage: OverviewStatsCoverage): {
  label: string
  variant: NonNullable<BadgeProps['variant']>
} {
  switch (coverage.status) {
    case 'ready':
      if (!coverage.complete) {
        return { label: '部分覆盖', variant: 'limited' }
      }
      return { label: '已就绪', variant: 'normal' }
    case 'building': {
      const pct = coverage.backfillProgressPct
      if (pct !== null && Number.isFinite(pct)) {
        const formatted = Number.isInteger(pct)
          ? String(pct)
          : pct.toFixed(1)
        return { label: `回填中 ${formatted}%`, variant: 'info' }
      }
      return { label: '回填中', variant: 'info' }
    }
    case 'lagging':
      return { label: '追赶中', variant: 'limited' }
    case 'invalidated':
      return { label: '重建中', variant: 'abnormal' }
  }
}

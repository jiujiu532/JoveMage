import { useState } from 'react'
import { ChevronDown } from 'lucide-react'
import { EmptyState } from '@/components/console/EmptyState'
import { Badge } from '@/components/ui/badge'
import { Card } from '@/components/ui/card'
import { SegmentedControl } from '@/components/ui/segmented-control'
import type { OverviewStatsSnapshot } from '@/contracts/console'
import { cn } from '@/lib/utils'
import { getChannelColor } from './channelColors'
import {
  formatDurationMs,
  formatRatePercent,
  formatStatsChannelLabel,
  formatStatsModelLabel,
  getStatsModelColor,
  isRetainedAccountChannel,
} from './overviewFormat'
import type { OverviewPageProps } from './OverviewPage'

type AnalysisTab = 'models' | 'channels'

const TAB_OPTIONS: readonly {
  value: AnalysisTab
  label: string
}[] = [
  { value: 'models', label: '模型排行' },
  { value: 'channels', label: '分渠道分析' },
]

export interface OverviewAnalysisTablesProps {
  stats: OverviewStatsSnapshot
  channelCatalogMap?: ReadonlyMap<string, string>
  onDrilldownAccounts: OverviewPageProps['onDrilldownAccounts']
}

const headingClass =
  'sticky top-0 z-10 h-[32px] border-b border-[var(--border)] bg-[var(--card)] text-[12px] font-medium text-[var(--muted-foreground)]'

/**
 * 可折叠调用排行明细（默认收拢，避免与上方 8:4 占比卡重复堆叠，按需展开查看完整对账表）。
 */
export function OverviewAnalysisTables({
  stats,
  channelCatalogMap,
  onDrilldownAccounts,
}: OverviewAnalysisTablesProps) {
  const [expanded, setExpanded] = useState(false)
  const [activeTab, setActiveTab] = useState<AnalysisTab>('models')
  const { totals, models, channels, coverage } = stats

  const isInvalidated = coverage.status === 'invalidated'
  const hasCoveredBuckets =
    coverage.complete ||
    stats.buckets.length === 0 ||
    stats.buckets.some((bucket) => bucket.covered)
  const hasUsableData = !isInvalidated && hasCoveredBuckets

  const totalFailedOrLimited = totals.failed + totals.limited

  return (
    <section aria-label="模型排行与分渠道调用分析">
      <Card className="min-w-0 overflow-hidden text-[12.5px] num-tabular">
        <div
          className={cn(
            'flex flex-wrap items-center justify-between gap-2 px-3.5 py-2',
            expanded && 'border-b border-[var(--border)]/70',
          )}
        >
          <button
            type="button"
            aria-expanded={expanded}
            onClick={() => setExpanded((prev) => !prev)}
            className="flex min-w-0 flex-1 cursor-pointer items-center gap-2 rounded-md text-left outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]"
          >
            <ChevronDown
              className={cn(
                'size-3.5 shrink-0 text-[var(--muted-foreground)] transition-transform duration-150',
                !expanded && '-rotate-90',
              )}
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <h2 className="text-section-title text-[var(--foreground)]">
              {expanded
                ? activeTab === 'models'
                  ? '模型调用排行'
                  : '分渠道调用分析'
                : '调用明细排行'}
            </h2>
            <span className="truncate text-[12px] text-[var(--muted-foreground)]">
              {hasUsableData
                ? `${stats.chartRangeLabel} · ${totals.total.toLocaleString('zh-CN')} 次 · 均耗 ${formatDurationMs(totals.avgDurationMs, totals.durationSampleCount)}`
                : isInvalidated
                  ? '统计重建中'
                  : '等待回填覆盖'}
            </span>
          </button>

          {expanded ? (
            <SegmentedControl
              value={activeTab}
              onValueChange={setActiveTab}
              options={TAB_OPTIONS}
              ariaLabel="明细分析视图"
              size="xs"
            />
          ) : (
            <button
              type="button"
              onClick={() => setExpanded(true)}
              className="cursor-pointer rounded-md px-2 py-1 text-[12px] font-medium text-[var(--primary-text)] transition-colors hover:bg-[var(--hover)]"
            >
              展开明细
            </button>
          )}
        </div>

        {expanded &&
          (!hasUsableData ? (
            <EmptyState
              variant="table"
              tone="neutral"
              title={isInvalidated ? '历史统计正在重建' : '当前区间尚无已覆盖数据'}
              description={
                isInvalidated
                  ? '重建完成后将自动展示模型排行与渠道分解。'
                  : '待回填推进后展示排行与渠道明细。'
              }
              className="min-h-32 py-6"
            />
          ) : activeTab === 'models' ? (
            models.length === 0 ? (
              <EmptyState
                variant="table"
                tone="neutral"
                title="当前区间暂无模型调用排行数据"
                className="min-h-32 py-6"
              />
            ) : (
              <div className="console-scroll max-h-[280px] overflow-auto scroll-pt-[32px]">
                <table className="w-full min-w-[580px] table-fixed border-separate border-spacing-0 text-left">
                  <thead>
                    <tr>
                      <th className={`${headingClass} w-[8%] pl-3.5 text-center`}>
                        #
                      </th>
                      <th className={`${headingClass} w-[34%]`}>模型</th>
                      <th className={`${headingClass} w-[14%] text-right`}>
                        调用次数
                      </th>
                      <th className={`${headingClass} w-[12%] text-right`}>
                        占比
                      </th>
                      <th className={`${headingClass} w-[15%] text-right`}>
                        成功率
                      </th>
                      <th className={`${headingClass} w-[17%] pr-3.5 text-right`}>
                        平均耗时
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {models.map((item, idx) => {
                      const label = formatStatsModelLabel(item)
                      const color = getStatsModelColor(item, idx)
                      const isSpecial = !item.present || item.isOther
                      const rankText = isSpecial ? '—' : String(idx + 1)
                      const durationText = formatDurationMs(
                        item.avgDurationMs,
                        item.durationSampleCount,
                      )
                      const effectiveSuccessRate =
                        item.total > 0 ? item.successRate : null
                      const rateTone =
                        effectiveSuccessRate === null
                          ? 'text-[var(--subtle-foreground)]'
                          : effectiveSuccessRate >= 90
                            ? 'text-[var(--status-normal)]'
                            : effectiveSuccessRate >= 80
                              ? 'text-[var(--status-limited)]'
                              : 'text-[var(--status-abnormal)]'

                      return (
                        <tr
                          key={`${item.present ? 'p' : 'u'}-${item.isOther ? 'o' : 'n'}-${item.model}`}
                          className="h-9 transition-colors hover:bg-[var(--hover)] [&>td]:border-t [&>td]:border-[var(--border)]/60 [&>th]:border-t [&>th]:border-[var(--border)]/60 first:[&>td]:border-t-0 first:[&>th]:border-t-0"
                        >
                          <td className="pl-3.5 text-center text-[12px] text-[var(--muted-foreground)]">
                            {rankText}
                          </td>
                          <th
                            scope="row"
                            className="pr-2 font-medium"
                            title={label}
                          >
                            <div className="flex min-w-0 items-center gap-2">
                              <span
                                className="size-2 shrink-0 rounded-full"
                                style={{ backgroundColor: color }}
                                aria-hidden="true"
                              />
                              {isSpecial ? (
                                <Badge
                                  variant="neutral"
                                  className="h-[19px] px-1.5 text-[11px]"
                                >
                                  {label}
                                </Badge>
                              ) : (
                                <span className="truncate font-mono-tech text-[12px] font-medium text-[var(--foreground)]">
                                  {label}
                                </span>
                              )}
                            </div>
                          </th>
                          <td className="text-right font-semibold text-[var(--foreground)]">
                            {item.total.toLocaleString('zh-CN')}
                          </td>
                          <td className="text-right text-[var(--muted-foreground)]">
                            {item.sharePercent.toFixed(1)}%
                          </td>
                          <td
                            className={cn('text-right font-medium', rateTone)}
                            title={
                              item.total > 0
                                ? `成功 ${item.success} / 失败 ${item.failed} / 限流 ${item.limited}${item.unknown > 0 ? ` / 未知 ${item.unknown}` : ''}`
                                : undefined
                            }
                          >
                            {formatRatePercent(effectiveSuccessRate)}
                          </td>
                          <td
                            className="pr-3.5 text-right text-[var(--foreground)]"
                            title={
                              item.durationSampleCount > 0 &&
                              item.avgDurationMs !== null
                                ? `有效耗时样本 ${item.durationSampleCount.toLocaleString('zh-CN')} 条 · 均值 ${Math.round(item.avgDurationMs).toLocaleString('zh-CN')} ms`
                                : '无有效耗时样本'
                            }
                          >
                            {durationText}
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                  <tfoot>
                    <tr className="h-9 bg-[var(--background)]/55 text-[12px] font-medium text-[var(--muted-foreground)] [&>td]:border-t [&>td]:border-[var(--border)] [&>th]:border-t [&>th]:border-[var(--border)]">
                      <td className="pl-3.5 text-center">总计</td>
                      <th scope="row" className="pr-2 font-medium">
                        <span>
                          活跃 {totals.activeModelCount} 款（具名{' '}
                          {totals.namedModelCallsTotal.toLocaleString('zh-CN')}
                          {totals.unnamedModelCallsTotal > 0
                            ? ` · 未标 ${totals.unnamedModelCallsTotal.toLocaleString('zh-CN')}`
                            : ''}
                          ）
                        </span>
                      </th>
                      <td className="text-right font-semibold text-[var(--foreground)]">
                        {totals.total.toLocaleString('zh-CN')}
                      </td>
                      <td className="text-right">
                        {totals.total > 0 ? '100.0%' : '—'}
                      </td>
                      <td className="text-right font-semibold text-[var(--foreground)]">
                        {formatRatePercent(
                          totals.total > 0 ? totals.successRate : null,
                        )}
                      </td>
                      <td className="pr-3.5 text-right font-semibold text-[var(--foreground)]">
                        {formatDurationMs(
                          totals.avgDurationMs,
                          totals.durationSampleCount,
                        )}
                      </td>
                    </tr>
                  </tfoot>
                </table>
              </div>
            )
          ) : channels.length === 0 ? (
            <EmptyState
              variant="table"
              tone="neutral"
              title="当前区间暂无分渠道调用数据"
              className="min-h-32 py-6"
            />
          ) : (
            <div className="console-scroll max-h-[280px] overflow-auto scroll-pt-[32px]">
              <table className="w-full min-w-[600px] table-fixed border-separate border-spacing-0 text-left">
                <thead>
                  <tr>
                    <th className={`${headingClass} w-[24%] pl-3.5`}>渠道</th>
                    <th className={`${headingClass} w-[14%] text-right`}>
                      调用次数
                    </th>
                    <th className={`${headingClass} w-[11%] text-right`}>
                      占比
                    </th>
                    <th className={`${headingClass} w-[13%] text-right`}>
                      成功率
                    </th>
                    <th className={`${headingClass} w-[21%] text-right`}>
                      失败 / 限流
                    </th>
                    <th className={`${headingClass} w-[17%] pr-3.5 text-right`}>
                      平均耗时
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {channels.map((ch, idx) => {
                    const label = formatStatsChannelLabel(ch, channelCatalogMap)
                    const dotColor = ch.present
                      ? getChannelColor(ch.channelId, idx)
                      : 'var(--status-disabled-bar)'
                    const drilldownChannel =
                      ch.present && isRetainedAccountChannel(ch.channelId)
                        ? ch.channelId
                        : null
                    const failedAndLimited = ch.failed + ch.limited
                    const durationText = formatDurationMs(
                      ch.avgDurationMs,
                      ch.durationSampleCount,
                    )
                    const effectiveSuccessRate =
                      ch.total > 0 ? ch.successRate : null
                    const rateTone =
                      effectiveSuccessRate === null
                        ? 'text-[var(--subtle-foreground)]'
                        : effectiveSuccessRate >= 90
                          ? 'text-[var(--status-normal)]'
                          : effectiveSuccessRate >= 80
                            ? 'text-[var(--status-limited)]'
                            : 'text-[var(--status-abnormal)]'

                    return (
                      <tr
                        key={`${ch.present ? 'p' : 'u'}-${ch.channelId}`}
                        className="h-9 transition-colors hover:bg-[var(--hover)] [&>td]:border-t [&>td]:border-[var(--border)]/60 [&>th]:border-t [&>th]:border-[var(--border)]/60 first:[&>td]:border-t-0 first:[&>th]:border-t-0"
                      >
                        <th scope="row" className="pl-3.5 pr-2 font-medium">
                          <div className="flex min-w-0 items-center gap-2">
                            <span
                              className="size-2 shrink-0 rounded-full"
                              style={{ backgroundColor: dotColor }}
                              aria-hidden="true"
                            />
                            {drilldownChannel ? (
                              <button
                                type="button"
                                onClick={() =>
                                  onDrilldownAccounts({
                                    channel: drilldownChannel,
                                  })
                                }
                                className="cursor-pointer truncate font-medium text-[var(--foreground)] transition-colors hover:text-[var(--primary-text)] hover:underline"
                              >
                                {label}
                              </button>
                            ) : !ch.present ? (
                              <Badge
                                variant="neutral"
                                className="h-[19px] px-1.5 text-[11px]"
                              >
                                {label}
                              </Badge>
                            ) : (
                              <span className="truncate font-medium text-[var(--foreground)]">
                                {label}
                              </span>
                            )}
                          </div>
                        </th>
                        <td className="text-right font-semibold text-[var(--foreground)]">
                          {ch.total.toLocaleString('zh-CN')}
                        </td>
                        <td className="text-right text-[var(--muted-foreground)]">
                          {ch.sharePercent.toFixed(1)}%
                        </td>
                        <td className={cn('text-right font-medium', rateTone)}>
                          {formatRatePercent(effectiveSuccessRate)}
                        </td>
                        <td className="text-right">
                          <span
                            className={cn(
                              'font-medium',
                              failedAndLimited > 0
                                ? 'text-[var(--status-abnormal)]'
                                : 'text-[var(--muted-foreground)]',
                            )}
                          >
                            {failedAndLimited.toLocaleString('zh-CN')}
                          </span>
                          <span className="ml-1.5 text-[11px] text-[var(--subtle-foreground)]">
                            ({ch.failed} / {ch.limited}
                            {ch.unknown > 0 ? ` · 未知 ${ch.unknown}` : ''})
                          </span>
                        </td>
                        <td
                          className="pr-3.5 text-right text-[var(--foreground)]"
                          title={
                            ch.durationSampleCount > 0 &&
                            ch.avgDurationMs !== null
                              ? `有效耗时样本 ${ch.durationSampleCount.toLocaleString('zh-CN')} 条 · 均值 ${Math.round(ch.avgDurationMs).toLocaleString('zh-CN')} ms`
                              : '无有效耗时样本'
                          }
                        >
                          {durationText}
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
                <tfoot>
                  <tr className="h-9 bg-[var(--background)]/55 text-[12px] font-medium text-[var(--muted-foreground)] [&>td]:border-t [&>td]:border-[var(--border)] [&>th]:border-t [&>th]:border-[var(--border)]">
                    <th scope="row" className="pl-3.5 pr-2 font-medium">
                      总计（具名{' '}
                      {totals.namedChannelCallsTotal.toLocaleString('zh-CN')}
                      {totals.unnamedChannelCallsTotal > 0
                        ? ` · 未标 ${totals.unnamedChannelCallsTotal.toLocaleString('zh-CN')}`
                        : ''}
                      ）
                    </th>
                    <td className="text-right font-semibold text-[var(--foreground)]">
                      {totals.total.toLocaleString('zh-CN')}
                    </td>
                    <td className="text-right">
                      {totals.total > 0 ? '100.0%' : '—'}
                    </td>
                    <td className="text-right font-semibold text-[var(--foreground)]">
                      {formatRatePercent(
                        totals.total > 0 ? totals.successRate : null,
                      )}
                    </td>
                    <td className="text-right font-semibold text-[var(--foreground)]">
                      {totalFailedOrLimited.toLocaleString('zh-CN')}
                      <span className="ml-1.5 text-[11px] font-normal text-[var(--subtle-foreground)]">
                        ({totals.failed} / {totals.limited}
                        {totals.unknown > 0 ? ` · 未知 ${totals.unknown}` : ''})
                      </span>
                    </td>
                    <td className="pr-3.5 text-right font-semibold text-[var(--foreground)]">
                      {formatDurationMs(
                        totals.avgDurationMs,
                        totals.durationSampleCount,
                      )}
                    </td>
                  </tr>
                </tfoot>
              </table>
            </div>
          ))}
      </Card>
    </section>
  )
}

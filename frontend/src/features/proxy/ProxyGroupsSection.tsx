import {
  AlertTriangle,
  Layers,
  Loader2,
  Pencil,
  Power,
  RefreshCw,
  Trash2,
} from 'lucide-react'
import type {
  ProxyAggregateSnapshot,
  ProxyGroupRecord,
  ProxyPublicNodeHealth,
} from '@/contracts/console'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { cn } from '@/lib/utils'
import {
  formatConcurrencyLabel,
  formatStrategyLabel,
  maskProxyUrlForDisplay,
} from './proxyHelpers'

export interface ProxyDomainNotice {
  tone: 'warning' | 'error' | 'info'
  message: string
  actionLabel?: string
  onAction?: () => void
}

export interface ProxyGroupsSectionProps {
  groups: readonly ProxyGroupRecord[]
  generation: number | null
  aggregate: ProxyAggregateSnapshot | undefined
  loading: boolean
  error: string | null
  canWrite: boolean
  isDemoMode: boolean
  togglingGroupId: string | null
  deletingGroupId: string | null
  actionLocked: boolean
  notice: ProxyDomainNotice | null
  onDismissNotice: () => void
  onRetryRead: () => Promise<unknown>
  onEditGroup: (group: ProxyGroupRecord, triggerEl: HTMLElement | null) => void
  onToggleGroup: (group: ProxyGroupRecord) => void
  onDeleteGroup: (
    group: ProxyGroupRecord,
    triggerEl: HTMLElement | null,
  ) => void
}

function summarizeGroupConcurrency(group: ProxyGroupRecord): string {
  if (group.nodes.length === 0) return '暂无节点'
  const limits = group.nodes.map((n) => n.imageConcurrencyLimit)
  const hasUnlimited = limits.some((v) => v === 0)
  const positive = limits.filter((v) => v > 0)
  if (hasUnlimited && positive.length === 0) {
    return '全部 0（不限并发）'
  }
  const minPos = positive.length > 0 ? Math.min(...positive) : 0
  const maxPos = positive.length > 0 ? Math.max(...positive) : 0
  if (hasUnlimited) {
    return `含不限并发 · 其余 ${minPos === maxPos ? minPos : `${minPos}–${maxPos}`}`
  }
  return minPos === maxPos ? `单节点 ${minPos} 并发` : `单节点 ${minPos}–${maxPos} 并发`
}

function findPublicNodeHealth(
  aggregate: ProxyAggregateSnapshot | undefined,
  groupId: string,
  nodeId: string,
): ProxyPublicNodeHealth | null {
  if (!aggregate) return null
  const group = aggregate.groups.find((g) => g.id === groupId)
  if (!group) return null
  return group.nodes.find((n) => n.id === nodeId) ?? null
}

export function ProxyGroupsSection({
  groups,
  generation,
  aggregate,
  loading,
  error,
  canWrite,
  isDemoMode,
  togglingGroupId,
  deletingGroupId,
  actionLocked,
  notice,
  onDismissNotice,
  onRetryRead,
  onEditGroup,
  onToggleGroup,
  onDeleteGroup,
}: ProxyGroupsSectionProps) {
  const hasValidGen = isValidGeneration(generation)
  const writeDisabled =
    isDemoMode || !canWrite || !hasValidGen || Boolean(error) || actionLocked

  const disabledReason = !isDemoMode
    ? error
      ? '代理组列表读取失败，已禁用编辑、启停与删除操作，请先重试读取。'
      : !loading && !hasValidGen
        ? '服务端未返回有效的 proxy 域版本号（generation），已禁用代理组写操作，请刷新后重试。'
        : null
    : null

  return (
    <Card
      aria-labelledby="proxy-groups-heading"
      className="min-w-0 overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)] px-4 py-3">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <h2
              id="proxy-groups-heading"
              className="text-[14px] font-semibold tracking-[-0.01em] text-[var(--foreground)]"
            >
              代理组与节点
            </h2>
            <Badge variant="neutral" className="h-5 px-1.5 text-[11px]">
              proxy 域
              {hasValidGen ? ` · v${generation}` : ' · 版本未知'}
            </Badge>
            <span className="text-[12px] text-[var(--muted-foreground)] num-tabular">
              共 {groups.length} 组
            </span>
          </div>
          <p className="mt-0.5 text-[12px] text-[var(--muted-foreground)]">
            按完整代理组原子维护节点、并发上限（0–10000，0 不限）与调度策略；删除受引用保护。
          </p>
        </div>

        {error && (
          <Button
            variant="outline"
            size="sm"
            onClick={() => void onRetryRead()}
          >
            <RefreshCw className="size-3.5" aria-hidden="true" />
            <span>重试读取</span>
          </Button>
        )}
      </div>

      <div className="space-y-3 px-4 py-4">
        {disabledReason && (
          <div
            role="alert"
            className="flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55 px-3 py-2 text-[12px] text-[var(--foreground)]"
          >
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
            <span>{disabledReason}</span>
          </div>
        )}

        {notice && (
          <div
            role={notice.tone === 'error' ? 'alert' : 'status'}
            className={cn(
              'flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2.5 text-[12px] text-[var(--foreground)]',
              notice.tone === 'error'
                ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]'
                : notice.tone === 'warning'
                  ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55'
                  : 'border-[var(--status-info-border)] bg-[var(--status-info-bg)]/55',
            )}
          >
            <div className="flex min-w-0 items-start gap-2">
              <AlertTriangle
                className={cn(
                  'mt-0.5 size-4 shrink-0',
                  notice.tone === 'error'
                    ? 'text-[var(--status-abnormal)]'
                    : notice.tone === 'warning'
                      ? 'text-[var(--status-limited)]'
                      : 'text-[var(--status-info)]',
                )}
                aria-hidden="true"
              />
              <span className="break-words">{notice.message}</span>
            </div>
            <div className="flex shrink-0 items-center gap-1.5">
              {notice.actionLabel && notice.onAction && (
                <Button variant="outline" size="sm" onClick={notice.onAction}>
                  {notice.actionLabel}
                </Button>
              )}
              <Button variant="ghost" size="sm" onClick={onDismissNotice}>
                知道了
              </Button>
            </div>
          </div>
        )}

        {loading && groups.length === 0 ? (
          <div
            className="space-y-2.5"
            aria-busy="true"
            aria-label="正在加载代理组列表"
          >
            <div className="console-skeleton h-20 rounded-lg" />
            <div className="console-skeleton h-20 rounded-lg" />
          </div>
        ) : groups.length === 0 ? (
          <div
            aria-label="代理组空状态"
            className="flex flex-col items-center justify-center py-10 text-center"
          >
            <Layers
              className="size-7 text-[var(--subtle-foreground)]"
              aria-hidden="true"
            />
            <p className="mt-2.5 text-[13.5px] font-medium text-[var(--foreground)]">
              暂无代理组
            </p>
            <p className="mt-1 max-w-sm text-[12px] text-[var(--muted-foreground)]">
              使用页面右上角“新建代理组”创建出口组并添加节点，创建后可绑定至默认出口、备用出口或账号分组。
            </p>
          </div>
        ) : (
          <ul
            aria-label="代理组列表"
            className="divide-y divide-[var(--border)] rounded-xl border border-[var(--border)] bg-[var(--canvas)]/45"
          >
            {groups.map((group) => {
              const enabledNodes = group.nodes.filter((n) => n.enabled).length
              const isToggling = togglingGroupId === group.id
              const isDeleting = deletingGroupId === group.id
              const rowBusy = isToggling || isDeleting

              return (
                <li
                  key={group.id}
                  data-group-id={group.id}
                  className="min-w-0 space-y-3 p-3.5 sm:p-4"
                >
                  {/* 代理组头行与操作 */}
                  <div className="flex flex-col gap-2.5 sm:flex-row sm:items-start sm:justify-between">
                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="truncate text-[14px] font-semibold text-[var(--foreground)]">
                          {group.name}
                        </span>
                        <code className="font-mono-tech rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] text-[var(--muted-foreground)]">
                          {group.id}
                        </code>
                        <Badge variant={group.enabled ? 'normal' : 'disabled'}>
                          {group.enabled ? '已启用' : '已停用'}
                        </Badge>
                        <Badge variant="info">
                          {formatStrategyLabel(group.strategy)}
                          {(group.strategy === 'time_window' ||
                            group.rotationIntervalMinutes > 0) &&
                            ` · ${group.rotationIntervalMinutes} 分钟`}
                        </Badge>
                      </div>

                      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[12px] text-[var(--muted-foreground)] num-tabular">
                        <span>
                          节点：启用 {enabledNodes} / 共 {group.nodes.length}
                        </span>
                        <span>·</span>
                        <span>{summarizeGroupConcurrency(group)}</span>
                        {group.notes && (
                          <>
                            <span>·</span>
                            <span className="truncate" title={group.notes}>
                              {group.notes}
                            </span>
                          </>
                        )}
                      </div>
                    </div>

                    <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={writeDisabled || rowBusy}
                        aria-label={`编辑代理组 ${group.name}`}
                        onClick={(event) =>
                          onEditGroup(group, event.currentTarget)
                        }
                      >
                        <Pencil className="size-3.5" aria-hidden="true" />
                        <span>编辑</span>
                      </Button>

                      <Button
                        variant="secondary"
                        size="sm"
                        disabled={writeDisabled || rowBusy}
                        aria-busy={isToggling}
                        aria-label={`${group.enabled ? '停用' : '启用'}代理组 ${group.name}`}
                        onClick={() => onToggleGroup(group)}
                      >
                        {isToggling ? (
                          <Loader2
                            className="size-3.5 animate-spin"
                            aria-hidden="true"
                          />
                        ) : (
                          <Power className="size-3.5" aria-hidden="true" />
                        )}
                        <span>{group.enabled ? '停用' : '启用'}</span>
                      </Button>

                      <Button
                        variant="destructive"
                        size="sm"
                        disabled={writeDisabled || rowBusy}
                        aria-busy={isDeleting}
                        aria-label={`删除代理组 ${group.name}`}
                        onClick={(event) =>
                          onDeleteGroup(group, event.currentTarget)
                        }
                      >
                        {isDeleting ? (
                          <Loader2
                            className="size-3.5 animate-spin"
                            aria-hidden="true"
                          />
                        ) : (
                          <Trash2 className="size-3.5" aria-hidden="true" />
                        )}
                        <span>删除</span>
                      </Button>
                    </div>
                  </div>

                  {/* 组内节点紧凑清单 */}
                  {group.nodes.length > 0 && (
                    <div className="divide-y divide-[var(--border)] rounded-lg border border-[var(--border)] bg-[var(--card)]/75">
                      {group.nodes.map((node) => {
                        const health = findPublicNodeHealth(
                          aggregate,
                          group.id,
                          node.id,
                        )
                        const maskedUrl = maskProxyUrlForDisplay(node.url)
                        return (
                          <div
                            key={node.id}
                            className="flex flex-col gap-1.5 px-3 py-2 text-[12px] sm:flex-row sm:items-center sm:justify-between"
                          >
                            <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
                              <span
                                aria-hidden="true"
                                className={cn(
                                  'size-2 shrink-0 rounded-full',
                                  node.enabled
                                    ? 'bg-[var(--status-normal-bar)]'
                                    : 'bg-[var(--status-disabled-bar)]',
                                )}
                              />
                              <span className="font-medium text-[var(--foreground)]">
                                {node.name || node.id}
                              </span>
                              <span
                                className="font-mono-tech min-w-0 truncate text-[11.5px] text-[var(--muted-foreground)]"
                                title={maskedUrl}
                              >
                                {maskedUrl || '—'}
                              </span>
                              {!node.enabled && (
                                <Badge
                                  variant="disabled"
                                  className="h-5 px-1.5 text-[11px]"
                                >
                                  停用
                                </Badge>
                              )}
                            </div>

                            <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                              <Badge
                                variant={
                                  node.imageConcurrencyLimit === 0
                                    ? 'info'
                                    : 'neutral'
                                }
                                className="h-5 px-1.5 text-[11px]"
                              >
                                {formatConcurrencyLabel(
                                  node.imageConcurrencyLimit,
                                )}
                              </Badge>

                              {health && health.lastLatencyMs !== null && (
                                <span
                                  className="text-[11px] text-[var(--muted-foreground)] num-tabular"
                                  title="只读历史观测延迟（非主动测速）"
                                >
                                  {health.lastLatencyMs} ms
                                </span>
                              )}

                              {health && health.failCount > 0 && (
                                <Badge
                                  variant="limited"
                                  className="h-5 px-1.5 text-[11px]"
                                >
                                  历史失败 {health.failCount}
                                </Badge>
                              )}
                            </div>
                          </div>
                        )
                      })}
                    </div>
                  )}
                </li>
              )
            })}
          </ul>
        )}
      </div>
    </Card>
  )
}

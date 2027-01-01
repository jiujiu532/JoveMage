import * as React from 'react'
import {
  Activity,
  AlertTriangle,
  Layers,
  Loader2,
  MoreVertical,
  Pencil,
  RefreshCw,
  Trash2,
} from 'lucide-react'
import type {
  ProxyAggregateSnapshot,
  ProxyGroupRecord,
  ProxyPublicNodeHealth,
  ProxyTestInput,
  ProxyTestResult,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { MicroCopyButton } from '@/components/console/CollapsibleErrorBar'
import { EmptyState } from '@/components/console/EmptyState'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import { cn } from '@/lib/utils'
import {
  formatConcurrencyLabel,
  formatProxyTestError,
  formatProxyTestResult,
  formatStrategyLabel,
  maskProxyUrlForDisplay,
  type ProxyConnectivityFeedback,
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
  sessionEpoch: number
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
  onTestConnectivity?: (
    input: ProxyTestInput,
    signal?: AbortSignal,
  ) => Promise<ProxyTestResult>
}

function summarizeGroupConcurrency(group: ProxyGroupRecord): string {
  if (group.nodes.length === 0) return '暂无节点'
  const limits = group.nodes.map((n) => n.imageConcurrencyLimit)
  const hasUnlimited = limits.some((v) => v === 0)
  const positive = limits.filter((v) => v > 0)
  if (hasUnlimited && positive.length === 0) {
    return '全部不限并发'
  }
  const minPos = positive.length > 0 ? Math.min(...positive) : 0
  const maxPos = positive.length > 0 ? Math.max(...positive) : 0
  if (hasUnlimited) {
    return `含不限并发 · 其余 ${minPos === maxPos ? minPos : `${minPos}–${maxPos}`}`
  }
  return minPos === maxPos
    ? `单节点 ${minPos} 并发`
    : `单节点 ${minPos}–${maxPos} 并发`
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

function InlineProbeResultPill({
  feedback,
  compact = false,
}: {
  feedback: ProxyConnectivityFeedback
  compact?: boolean
}) {
  const latencyText =
    feedback.ok && feedback.latencyMs !== null
      ? `${feedback.latencyMs}ms`
      : feedback.summary

  return (
    <span
      role="status"
      title={
        feedback.ok
          ? feedback.maskedProxy
            ? `${feedback.summary}（${feedback.maskedProxy}）`
            : feedback.summary
          : feedback.reason
      }
      className={cn(
        'inline-flex max-w-full items-center gap-1 rounded-md px-1.5 py-0.5 text-[11.5px] leading-tight font-medium tabular-nums',
        feedback.ok
          ? 'bg-[var(--status-normal-bg)] text-[var(--status-normal)]'
          : 'bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]',
      )}
    >
      <span
        aria-hidden="true"
        className={cn(
          'size-1.5 shrink-0 rounded-full',
          feedback.ok
            ? 'bg-[var(--status-normal-bar)]'
            : 'bg-[var(--status-abnormal-bar)]',
        )}
      />
      <span className={cn('truncate', compact ? 'max-w-[140px]' : 'max-w-[200px]')}>
        {feedback.ok
          ? compact
            ? latencyText
            : feedback.summary
          : `${feedback.summary}：${feedback.reason}`}
      </span>
    </span>
  )
}

function ProxyGroupRowMoreMenu({
  group,
  disabled,
  isDeleting,
  onEditGroup,
  onDeleteGroup,
}: {
  group: ProxyGroupRecord
  disabled: boolean
  isDeleting: boolean
  onEditGroup: (group: ProxyGroupRecord, triggerEl: HTMLElement | null) => void
  onDeleteGroup: (
    group: ProxyGroupRecord,
    triggerEl: HTMLElement | null,
  ) => void
}) {
  const [open, setOpen] = React.useState(false)
  const triggerRef = React.useRef<HTMLButtonElement | null>(null)
  const openingModalRef = React.useRef(false)

  const handleOpenModalAction = (
    action: (target: ProxyGroupRecord, triggerEl: HTMLElement | null) => void,
  ) => {
    openingModalRef.current = true
    // 先将焦点显式移回常驻触发按钮，避免 Popover 卸载导致菜单项成为 detached 节点，
    // 同时配合 onCloseAutoFocus 阻断关闭后的焦点回抢，保证弹窗/确认框焦点稳定。
    triggerRef.current?.focus({ preventScroll: true })
    setOpen(false)
    action(group, triggerRef.current)
  }

  return (
    <Popover
      open={open}
      onOpenChange={(nextOpen) => {
        if (nextOpen) {
          openingModalRef.current = false
        }
        setOpen(nextOpen)
      }}
    >
      <PopoverTrigger asChild>
        <Button
          ref={triggerRef}
          variant="ghost"
          size="icon-sm"
          disabled={disabled}
          aria-busy={isDeleting || undefined}
          aria-label={`代理组 ${group.name} 更多操作`}
          title="更多操作"
        >
          {isDeleting ? (
            <Loader2
              className="size-3.5 animate-spin"
              strokeWidth={1.75}
              aria-hidden="true"
            />
          ) : (
            <MoreVertical
              className="size-3.5"
              strokeWidth={1.75}
              aria-hidden="true"
            />
          )}
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="end"
        sideOffset={4}
        aria-label={`代理组 ${group.name} 操作菜单`}
        className="w-36 p-1"
        onCloseAutoFocus={(event) => {
          if (openingModalRef.current) {
            event.preventDefault()
            openingModalRef.current = false
          }
        }}
      >
        <button
          type="button"
          className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors outline-none hover:bg-[var(--elevated)] focus-visible:bg-[var(--elevated)]"
          onClick={() => handleOpenModalAction(onEditGroup)}
        >
          <Pencil
            className="size-3.5 text-[var(--muted-foreground)]"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>编辑代理组</span>
        </button>
        <button
          type="button"
          aria-label={`删除代理组 ${group.name}`}
          className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--err-text)] transition-colors outline-none hover:bg-[var(--err-soft)] focus-visible:bg-[var(--err-soft)]"
          onClick={() => handleOpenModalAction(onDeleteGroup)}
        >
          <Trash2
            className="size-3.5"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>删除</span>
        </button>
      </PopoverContent>
    </Popover>
  )
}

export function ProxyGroupsSection({
  groups,
  generation,
  aggregate,
  loading,
  error,
  canWrite,
  sessionEpoch,
  togglingGroupId,
  deletingGroupId,
  actionLocked,
  notice,
  onDismissNotice,
  onRetryRead,
  onEditGroup,
  onToggleGroup,
  onDeleteGroup,
  onTestConnectivity,
}: ProxyGroupsSectionProps) {
  const [testingKeys, setTestingKeys] = React.useState<Record<string, boolean>>(
    {},
  )
  const [testResults, setTestResults] = React.useState<
    Record<string, ProxyConnectivityFeedback>
  >({})

  const testingRef = React.useRef<Set<string>>(new Set())
  const abortMapRef = React.useRef<Map<string, AbortController>>(new Map())
  const seqMapRef = React.useRef<Map<string, number>>(new Map())
  const mountedRef = React.useRef(true)
  const epochRef = React.useRef(sessionEpoch)

  React.useLayoutEffect(() => {
    epochRef.current = sessionEpoch
  })

  React.useEffect(() => {
    mountedRef.current = true
    const abortMap = abortMapRef.current
    const activeSet = testingRef.current
    return () => {
      mountedRef.current = false
      for (const controller of abortMap.values()) {
        controller.abort()
      }
      abortMap.clear()
      activeSet.clear()
    }
  }, [])

  const runProbe = React.useCallback(
    async (probeKey: string, input: ProxyTestInput) => {
      if (!onTestConnectivity || testingRef.current.has(probeKey)) return

      abortMapRef.current.get(probeKey)?.abort()
      const controller = new AbortController()
      abortMapRef.current.set(probeKey, controller)
      testingRef.current.add(probeKey)

      const nextSeq = (seqMapRef.current.get(probeKey) ?? 0) + 1
      seqMapRef.current.set(probeKey, nextSeq)
      const startEpoch = epochRef.current

      setTestingKeys((prev) => ({ ...prev, [probeKey]: true }))

      try {
        const result = await onTestConnectivity(input, controller.signal)
        if (
          controller.signal.aborted ||
          !mountedRef.current ||
          epochRef.current !== startEpoch ||
          seqMapRef.current.get(probeKey) !== nextSeq
        ) {
          return
        }
        setTestResults((prev) => ({
          ...prev,
          [probeKey]: formatProxyTestResult(result),
        }))
      } catch (err) {
        if (
          controller.signal.aborted ||
          isAbortError(err) ||
          !mountedRef.current ||
          epochRef.current !== startEpoch ||
          seqMapRef.current.get(probeKey) !== nextSeq
        ) {
          return
        }
        setTestResults((prev) => ({
          ...prev,
          [probeKey]: formatProxyTestError(err),
        }))
      } finally {
        if (abortMapRef.current.get(probeKey) === controller) {
          abortMapRef.current.delete(probeKey)
        }
        if (seqMapRef.current.get(probeKey) === nextSeq) {
          testingRef.current.delete(probeKey)
          if (mountedRef.current) {
            setTestingKeys((prev) => {
              if (!prev[probeKey]) return prev
              const next = { ...prev }
              delete next[probeKey]
              return next
            })
          }
        }
      }
    },
    [onTestConnectivity],
  )

  const hasValidGen = isValidGeneration(generation)
  const writeDisabled =
    !canWrite || !hasValidGen || Boolean(error) || actionLocked

  const disabledReason = !canWrite
    ? null
    : error
      ? '代理组列表读取失败，已暂停编辑、启停与删除操作，请先重试读取。'
      : !loading && !hasValidGen
        ? '服务端未返回有效的代理配置版本号，已暂停代理组写操作，请刷新后重试。'
        : null

  return (
    <div aria-label="代理组与节点面板" className="flex min-w-0 grow shrink-0 flex-col">
      {(error || disabledReason) && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-5 py-2.5 text-[12px] text-[var(--foreground)]"
        >
          <div className="flex min-w-0 items-start gap-2">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>{disabledReason ?? error}</span>
          </div>
          {error && (
            <Button
              variant="outline"
              size="sm"
              onClick={() => void onRetryRead()}
            >
              <RefreshCw
                className="size-3.5"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>重试读取</span>
            </Button>
          )}
        </div>
      )}

      {notice && (
        <div
          role={notice.tone === 'error' ? 'alert' : 'status'}
          className={cn(
            'flex flex-wrap items-center justify-between gap-2 border-b px-5 py-2.5 text-[12px] text-[var(--foreground)]',
            notice.tone === 'error'
              ? 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]'
              : notice.tone === 'warning'
                ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45'
                : 'border-[var(--status-info-border)] bg-[var(--status-info-bg)]/45',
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
              strokeWidth={1.75}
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
          className="space-y-2.5 px-5 py-4"
          aria-busy="true"
          aria-label="正在加载代理组列表"
        >
          <div className="console-skeleton h-20 rounded-lg" />
          <div className="console-skeleton h-20 rounded-lg" />
        </div>
      ) : groups.length === 0 ? (
        <EmptyState
          variant="table"
          tone="neutral"
          icon={<Layers strokeWidth={1.75} />}
          title="暂无代理组"
          description="创建多节点代理组后，可分配给默认出口或账号分组。"
          className="flex-1 justify-center"
        />
      ) : (
        <ul
          aria-label="代理组列表"
          className="divide-y divide-[var(--border)]"
        >
          {groups.map((group) => {
            const enabledNodes = group.nodes.filter((n) => n.enabled).length
            const isToggling = togglingGroupId === group.id
            const isDeleting = deletingGroupId === group.id
            const rowBusy = isToggling || isDeleting
            const groupProbeKey = `group:${group.id}`
            const isTestingGroup = Boolean(testingKeys[groupProbeKey])
            const groupProbeResult = testResults[groupProbeKey]
            const strategyText =
              group.strategy === 'time_window' ||
              group.rotationIntervalMinutes > 0
                ? `${formatStrategyLabel(group.strategy)} · ${group.rotationIntervalMinutes} 分钟`
                : formatStrategyLabel(group.strategy)

            return (
              <li
                key={group.id}
                data-group-id={group.id}
                className="min-w-0 space-y-2.5 px-5 py-4"
              >
                {/* 代理组头行与收口操作 */}
                <div className="flex flex-col gap-2.5 sm:flex-row sm:items-start sm:justify-between">
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="truncate text-[14px] font-semibold text-[var(--foreground)]">
                        {group.name}
                      </span>
                      <Badge variant={group.enabled ? 'normal' : 'disabled'}>
                        {group.enabled ? '已启用' : '已停用'}
                      </Badge>
                      {groupProbeResult && (
                        <InlineProbeResultPill feedback={groupProbeResult} />
                      )}
                    </div>

                    <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[12px] text-[var(--muted-foreground)] tabular-nums">
                      <span>
                        启用 {enabledNodes}/{group.nodes.length} 节点
                      </span>
                      <span aria-hidden="true">·</span>
                      <span>{strategyText}</span>
                      <span aria-hidden="true">·</span>
                      <span>{summarizeGroupConcurrency(group)}</span>
                      {group.notes && (
                        <>
                          <span aria-hidden="true">·</span>
                          <span className="truncate" title={group.notes}>
                            {group.notes}
                          </span>
                        </>
                      )}
                    </div>
                  </div>

                  <div className="flex shrink-0 items-center gap-1.5">
                    {onTestConnectivity && (
                      <Button
                        type="button"
                        variant="outline"
                        size="xs"
                        disabled={
                          isTestingGroup ||
                          group.nodes.length === 0 ||
                          rowBusy
                        }
                        aria-busy={isTestingGroup || undefined}
                        aria-label={`测试代理组 ${group.name} 连通性`}
                        title={
                          group.nodes.length === 0
                            ? '当前代理组暂无节点可测'
                            : '测试代理组连通性'
                        }
                        onClick={() =>
                          void runProbe(groupProbeKey, { groupId: group.id })
                        }
                        className="h-7 px-2 text-[11.5px]"
                      >
                        {isTestingGroup ? (
                          <Loader2
                            className="size-3 animate-spin"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                        ) : (
                          <Activity
                            className="size-3"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                        )}
                        <span>{isTestingGroup ? '测试中…' : '测速'}</span>
                      </Button>
                    )}

                    <StretchSwitch
                      size="sm"
                      checked={group.enabled}
                      pending={isToggling}
                      disabled={writeDisabled || rowBusy}
                      aria-busy={isToggling || undefined}
                      aria-label={`${group.enabled ? '停用' : '启用'}代理组 ${group.name}`}
                      title={group.enabled ? '停用代理组' : '启用代理组'}
                      onCheckedChange={() => onToggleGroup(group)}
                    />

                    <Button
                      variant="ghost"
                      size="icon-sm"
                      disabled={writeDisabled || rowBusy}
                      aria-label={`编辑代理组 ${group.name}`}
                      title="编辑代理组"
                      onClick={(event) =>
                        onEditGroup(group, event.currentTarget)
                      }
                    >
                      <Pencil
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                    </Button>

                    <ProxyGroupRowMoreMenu
                      group={group}
                      disabled={writeDisabled || rowBusy}
                      isDeleting={isDeleting}
                      onEditGroup={onEditGroup}
                      onDeleteGroup={onDeleteGroup}
                    />
                  </div>
                </div>

                {/* 组内节点缩进平铺行（零嵌套圆角框，脱敏地址支持微复制与单节点测速） */}
                {group.nodes.length > 0 && (
                  <div className="ml-1.5 divide-y divide-[var(--border)]/60 border-l-2 border-[var(--border)] pl-3.5">
                    {group.nodes.map((node) => {
                      const health = findPublicNodeHealth(
                        aggregate,
                        group.id,
                        node.id,
                      )
                      const maskedUrl = maskProxyUrlForDisplay(node.url)
                      const nodeProbeKey = `node:${group.id}:${node.id}`
                      const isTestingNode = Boolean(testingKeys[nodeProbeKey])
                      const nodeProbeResult = testResults[nodeProbeKey]

                      return (
                        <div
                          key={node.id}
                          className="group flex flex-col gap-1.5 py-2 text-[12px] first:pt-1 last:pb-1 sm:flex-row sm:items-center sm:justify-between"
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
                            <span className="dk-copyable min-w-0">
                              <span
                                className="font-mono min-w-0 truncate text-[11.5px] text-[var(--muted-foreground)]"
                                title={maskedUrl}
                              >
                                {maskedUrl || '—'}
                              </span>
                              {maskedUrl ? (
                                <MicroCopyButton
                                  value={maskedUrl}
                                  label={`复制节点 ${node.name || node.id} 脱敏地址`}
                                  copiedText="已复制脱敏地址"
                                />
                              ) : null}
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

                          <div className="flex shrink-0 flex-wrap items-center gap-2 tabular-nums">
                            {nodeProbeResult && (
                              <InlineProbeResultPill
                                feedback={nodeProbeResult}
                                compact
                              />
                            )}

                            <span
                              className={cn(
                                'text-[11.5px]',
                                node.imageConcurrencyLimit === 0
                                  ? 'font-medium text-[var(--status-info)]'
                                  : 'text-[var(--muted-foreground)]',
                              )}
                            >
                              {formatConcurrencyLabel(
                                node.imageConcurrencyLimit,
                              )}
                            </span>

                            {!nodeProbeResult &&
                              health &&
                              health.lastLatencyMs !== null && (
                                <span
                                  className="text-[11.5px] text-[var(--muted-foreground)]"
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

                            {onTestConnectivity && (
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-xs"
                                disabled={isTestingNode || rowBusy}
                                aria-busy={isTestingNode || undefined}
                                aria-label={`测试节点 ${node.name || node.id} 连通性`}
                                title="测试该节点连通性"
                                onClick={() =>
                                  void runProbe(nodeProbeKey, {
                                    groupId: group.id,
                                    nodeId: node.id,
                                  })
                                }
                              >
                                {isTestingNode ? (
                                  <Loader2
                                    className="size-3 animate-spin"
                                    strokeWidth={1.75}
                                    aria-hidden="true"
                                  />
                                ) : (
                                  <Activity
                                    className="size-3"
                                    strokeWidth={1.75}
                                    aria-hidden="true"
                                  />
                                )}
                              </Button>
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
  )
}

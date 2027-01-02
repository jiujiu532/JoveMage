import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { AlertTriangle, ExternalLink, Info, RefreshCw } from 'lucide-react'
import { isAbortError } from '@/api/http'
import { sanitizeSafeErrorText } from '@/api/schemas'
import {
  CollapsibleErrorBar,
  CopyIconButton,
} from '@/components/console/CollapsibleErrorBar'
import { DrawerPagerNav } from '@/components/console/DrawerPagerNav'
import { EmptyState } from '@/components/console/EmptyState'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import type {
  MonitorCallDetailResult,
  MonitorStageSpan,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useDrawerPager } from '@/hooks/useDrawerPager'
import { cn } from '@/lib/utils'
import {
  computeStageBreakdownFallback,
  DEFAULT_SLOW_THRESHOLD_MS,
  escapeAttrSelector,
  formatChannelName,
  formatDurationMs,
  formatMonitorTime,
  formatOperationLabel,
  formatRecordLineLabel,
  formatStageLabel,
  getHttpStatusBadgeMeta,
  getStageStatusBadgeMeta,
  isMonitorNotFoundError,
  isRecordSlow,
  MAX_STAGE_EVENTS_PER_CALL,
  resolveRecordStageLabel,
  shortCallId,
} from './monitorFormat'

export interface MonitorDetailDrawerProps {
  callId: string | null
  /** 当前实时监控服务端代次（用于同代校验与 Reset 后立即清理残留快照） */
  dashboardEpoch: string | null
  isMobile: boolean
  slowThresholdMs?: number
  /** 打开抽屉时冻结的有序 Call ID 列表，供 Alt+↑/↓ 连续翻阅 */
  orderedIds?: readonly string[]
  onSelectCall?: (nextCallId: string) => void
  triggerElementRef: React.RefObject<HTMLElement | null>
  fallbackAnchorRef: React.RefObject<HTMLElement | null>
  onClose: () => void
  /** J03：已结束请求跳转调用日志查看完整记录（含异步批写有界只读重查） */
  onViewFullCallRecord?: (callId: string) => void
}

interface VerifiedDetailSnapshot {
  sessionEpoch: number
  dashboardEpoch: string | null
  callId: string
  result: MonitorCallDetailResult
  verifiedAt: string
}

type DetailIssue =
  | { kind: 'not_found'; message: string }
  | { kind: 'mismatch'; message: string }
  | { kind: 'error'; message: string }

interface DetailLoadEntry {
  key: string
  status: 'loading' | 'ready' | 'failed'
  issue: DetailIssue | null
}

function isFocusableTrigger(el: HTMLElement): boolean {
  if (!el.isConnected) return false
  if (
    el.hasAttribute('disabled') ||
    el.getAttribute('aria-disabled') === 'true'
  ) {
    return false
  }
  if (
    el.hidden ||
    el.closest('[hidden]') ||
    el.getAttribute('aria-hidden') === 'true'
  ) {
    return false
  }
  if (
    typeof window !== 'undefined' &&
    typeof window.getComputedStyle === 'function'
  ) {
    const style = window.getComputedStyle(el)
    if (style.display === 'none' || style.visibility === 'hidden') {
      return false
    }
  }
  return true
}

function focusSafelyAfterClose(
  triggerEl: HTMLElement | null,
  targetCallId: string | null,
  fallbackAnchor: HTMLElement | null,
): void {
  if (triggerEl && isFocusableTrigger(triggerEl)) {
    triggerEl.focus({ preventScroll: true })
    triggerEl.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
    return
  }

  if (targetCallId) {
    const selector = `[data-monitor-detail-trigger="${escapeAttrSelector(targetCallId)}"]`
    const matched = document.querySelector<HTMLElement>(selector)
    if (matched && isFocusableTrigger(matched)) {
      matched.focus({ preventScroll: true })
      matched.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
      return
    }
  }

  const triggers = document.querySelectorAll<HTMLElement>(
    '[data-monitor-detail-trigger]',
  )
  for (const candidate of triggers) {
    if (isFocusableTrigger(candidate)) {
      candidate.focus({ preventScroll: true })
      candidate.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
      return
    }
  }

  const pageHeading = document.getElementById('console-page-heading')
  if (pageHeading && isFocusableTrigger(pageHeading)) {
    pageHeading.focus({ preventScroll: true })
    return
  }

  if (fallbackAnchor && fallbackAnchor.isConnected) {
    fallbackAnchor.focus({ preventScroll: true })
  }
}

function spanDotClass(span: MonitorStageSpan): string {
  if (span.status === 'failed') return 'bg-[var(--status-abnormal-bar)]'
  if (span.status === 'ok') return 'bg-[var(--status-normal-bar)]'
  if (span.inProgress || span.status === 'started') {
    return 'bg-[var(--status-info-bar)]'
  }
  return 'bg-[var(--status-disabled-bar)]'
}

function formatSpanDurationLabel(span: MonitorStageSpan): string {
  if (span.inProgress) {
    return span.durationMs !== null
      ? `执行中 · 截至快照 ${formatDurationMs(span.durationMs)}`
      : '执行中 · 耗时未知'
  }
  if (span.truncated) {
    return '耗时未知（记录不完整）'
  }
  if (span.durationMs !== null) {
    return formatDurationMs(span.durationMs)
  }
  return '耗时未知'
}

const EMPTY_ORDERED_IDS: readonly string[] = []

/**
 * 第四层：单请求五阶段追踪抽屉
 * - 优先调用 `getMonitorCallDetailWithMeta(callId, { view: 'dashboard' }, signal)`，兼容仅提供 `getMonitorCallDetail` 的旧数据源；
 * - 严格校验 `detail.callId === callId` 与同代次 `epoch`，错 ID 或跨代直接拒收；
 * - 同会话同代内刷新遇到 404/5xx 时保留最后一次已核对快照并标注时间与过期，换代/登出/Reset 立即清零；
 * - 逐阶段展示真实已采事件与累计差耗时（服务端 `stageBreakdown` 优先，旧端按发射顺序配对降级计算），绝不伪造缺失阶段或耗时；
 * - 支持抽屉内单独手动刷新、Esc 精准回焦（在列表解冻提交后执行）与 Alt+↑/↓ 连续翻阅。
 */
export function MonitorDetailDrawer({
  callId,
  dashboardEpoch,
  isMobile,
  slowThresholdMs = DEFAULT_SLOW_THRESHOLD_MS,
  orderedIds = EMPTY_ORDERED_IDS,
  onSelectCall,
  triggerElementRef,
  fallbackAnchorRef,
  onClose,
  onViewFullCallRecord,
}: MonitorDetailDrawerProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isOpen = Boolean(callId) && session.authenticated
  const supportsDetailApi =
    typeof dataSource.getMonitorCallDetailWithMeta === 'function' ||
    typeof dataSource.getMonitorCallDetail === 'function'

  const [refreshNonce, setRefreshNonce] = useState(0)
  const activeKey =
    isOpen && callId
      ? `${session.sessionEpoch}:${dashboardEpoch ?? 'legacy'}:${callId}:${refreshNonce}`
      : ''

  const [loadEntry, setLoadEntry] = useState<DetailLoadEntry>({
    key: '',
    status: 'ready',
    issue: null,
  })
  const [verifiedSnapshot, setVerifiedSnapshot] =
    useState<VerifiedDetailSnapshot | null>(null)

  // 会话换代或服务端监控代次切换时立即清除内存中的旧代核对快照
  if (
    verifiedSnapshot !== null &&
    (verifiedSnapshot.sessionEpoch !== session.sessionEpoch ||
      verifiedSnapshot.dashboardEpoch !== dashboardEpoch)
  ) {
    setVerifiedSnapshot(null)
  }

  const lastCallIdRef = useRef<string | null>(null)
  const wasOpenRef = useRef(false)
  const requestSeqRef = useRef(0)
  const controllerRef = useRef<AbortController | null>(null)

  const pager = useDrawerPager({
    open: isOpen,
    activeId: callId,
    orderedIds,
    onSelect: (nextId) => onSelectCall?.(nextId),
    shortcutDisabled: !onSelectCall,
  })

  useLayoutEffect(() => {
    if (callId) {
      lastCallIdRef.current = callId
    }
  }, [callId])

  // 关闭抽屉后在 React 提交解冻列表之后执行回焦，确保已淘汰行安全回退至可见锚点或页面标题
  useEffect(() => {
    if (isOpen) {
      wasOpenRef.current = true
      return
    }
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      focusSafelyAfterClose(
        triggerElementRef.current,
        lastCallIdRef.current,
        fallbackAnchorRef.current,
      )
    }
  }, [isOpen, triggerElementRef, fallbackAnchorRef])

  useEffect(() => {
    if (!activeKey || !callId || !supportsDetailApi) {
      controllerRef.current?.abort()
      controllerRef.current = null
      requestSeqRef.current += 1
      return
    }

    controllerRef.current?.abort()
    const controller = new AbortController()
    controllerRef.current = controller
    const seq = requestSeqRef.current + 1
    requestSeqRef.current = seq
    const reqSessionEpoch = session.sessionEpoch
    const reqDashboardEpoch = dashboardEpoch

    const fetchTask: Promise<MonitorCallDetailResult> =
      typeof dataSource.getMonitorCallDetailWithMeta === 'function'
        ? dataSource.getMonitorCallDetailWithMeta(
            callId,
            { view: 'dashboard' },
            controller.signal,
          )
        : dataSource.getMonitorCallDetail!(callId, controller.signal).then(
            (detail) => ({ detail }),
          )

    let cancelled = false
    fetchTask
      .then((result) => {
        if (
          cancelled ||
          seq !== requestSeqRef.current ||
          controller.signal.aborted
        ) {
          return
        }

        // 严格校验返回 Call ID 匹配（错 ID 一律拒收并清除旧核对快照）
        if (!result.detail || result.detail.callId !== callId) {
          setVerifiedSnapshot(null)
          setLoadEntry({
            key: activeKey,
            status: 'failed',
            issue: {
              kind: 'mismatch',
              message:
                '服务端返回的调用标识与当前请求不匹配，已拒绝展示以防错看其他请求。',
            },
          })
          return
        }

        // 严格校验代次匹配（若服务端返回 epoch 与当前监控代次不一致，拒收并清除旧快照）
        if (
          result.epoch &&
          reqDashboardEpoch &&
          result.epoch !== reqDashboardEpoch
        ) {
          setVerifiedSnapshot(null)
          setLoadEntry({
            key: activeKey,
            status: 'failed',
            issue: {
              kind: 'mismatch',
              message:
                '服务端监控代次已变更（可能发生重启或重置），原请求追踪已失效。',
            },
          })
          return
        }

        setVerifiedSnapshot({
          sessionEpoch: reqSessionEpoch,
          dashboardEpoch: reqDashboardEpoch,
          callId,
          result,
          verifiedAt:
            result.asOf ||
            result.detail.completedAt ||
            result.detail.startedAt ||
            new Date().toISOString(),
        })
        setLoadEntry({
          key: activeKey,
          status: 'ready',
          issue: null,
        })
      })
      .catch((err: unknown) => {
        if (
          cancelled ||
          seq !== requestSeqRef.current ||
          controller.signal.aborted ||
          isAbortError(err)
        ) {
          return
        }
        if (isMonitorNotFoundError(err)) {
          setLoadEntry({
            key: activeKey,
            status: 'failed',
            issue: {
              kind: 'not_found',
              message:
                '该请求已离开当前内存监控窗口（不代表持久日志已被删除）。',
            },
          })
          return
        }
        const safeMsg =
          err instanceof Error
            ? (sanitizeSafeErrorText(err.message) ??
              '读取调用追踪失败，请稍后重试。')
            : '读取调用追踪失败，请稍后重试。'
        setLoadEntry({
          key: activeKey,
          status: 'failed',
          issue: {
            kind: 'error',
            message: safeMsg,
          },
        })
      })
      .finally(() => {
        if (controllerRef.current === controller) {
          controllerRef.current = null
        }
      })

    return () => {
      cancelled = true
      controller.abort()
      if (controllerRef.current === controller) {
        controllerRef.current = null
      }
      requestSeqRef.current += 1
    }
  }, [
    activeKey,
    callId,
    dashboardEpoch,
    dataSource,
    session.sessionEpoch,
    supportsDetailApi,
  ])

  // 同会话、同监控代次、同 callId 才允许复用已核对快照；换代或注销后自动隔离清零
  const activeVerified =
    isOpen &&
    callId &&
    verifiedSnapshot &&
    verifiedSnapshot.sessionEpoch === session.sessionEpoch &&
    verifiedSnapshot.dashboardEpoch === dashboardEpoch &&
    verifiedSnapshot.callId === callId
      ? verifiedSnapshot
      : null

  const isCurrentRequestInFlight =
    Boolean(activeKey) && supportsDetailApi && loadEntry.key !== activeKey
  const currentIssue: DetailIssue | null =
    !activeKey || !supportsDetailApi
      ? !supportsDetailApi && activeKey
        ? { kind: 'error', message: '当前数据源未提供调用详情读取能力。' }
        : null
      : loadEntry.key === activeKey
        ? loadEntry.issue
        : null

  // 错 ID / 跨代错配时绝不继续以错配响应伪装实时，仅在非错配的 404/5xx 时保留同代最后核对快照
  const displayResult =
    currentIssue?.kind === 'mismatch'
      ? null
      : (activeVerified?.result ?? null)
  const record = displayResult?.detail ?? null
  const isInitialLoading = isCurrentRequestInFlight && !record
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)

  const { spans, hitEventCap, hasIncompleteSpans } = useMemo(() => {
    if (!displayResult) {
      return {
        spans: [] as MonitorStageSpan[],
        hitEventCap: false,
        hasIncompleteSpans: false,
      }
    }
    const reachedCap =
      (displayResult.detail.stages?.length ?? 0) >= MAX_STAGE_EVENTS_PER_CALL
    if (
      Array.isArray(displayResult.stageBreakdown) &&
      displayResult.stageBreakdown.length > 0
    ) {
      const nextSpans = displayResult.stageBreakdown
      return {
        spans: nextSpans,
        hitEventCap: reachedCap,
        hasIncompleteSpans: nextSpans.some(
          (sp) =>
            sp.truncated ||
            (sp.status !== 'skipped' && sp.durationMs === null),
        ),
      }
    }
    const fallback = computeStageBreakdownFallback(displayResult.detail)
    return {
      spans: fallback.spans,
      hitEventCap: reachedCap || fallback.possiblyTruncated,
      hasIncompleteSpans: fallback.spans.some(
        (sp) =>
          sp.truncated || (sp.status !== 'skipped' && sp.durationMs === null),
      ),
    }
  }, [displayResult])

  const isSlow = record !== null && isRecordSlow(record, slowThresholdMs)
  const statusMeta = record
    ? getHttpStatusBadgeMeta(record.status, record.reasonCode)
    : null
  const lineLabel = record ? formatRecordLineLabel(record) : null
  const durationVal = record
    ? record.active
      ? record.elapsedMs
      : record.durationMs
    : null

  const handleManualRefreshDetail = () => {
    if (!callId || !supportsDetailApi) return
    setRefreshNonce((prev) => prev + 1)
  }

  return (
    <Dialog
      open={isOpen}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) onClose()
      }}
    >
      <DialogContent
        side={isMobile ? 'bottom' : 'right'}
        className="p-0"
        onCloseAutoFocus={(event) => {
          // 阻止 Radix 在解冻前抢先回焦，统一交由 post-commit effect 精准回焦
          event.preventDefault()
        }}
      >
        {/* 抽屉页头 */}
        <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <DialogTitle className="flex min-w-0 flex-wrap items-center gap-2 text-[16px]">
              <span>请求追踪</span>
              {callId && (
                <span className="font-mono-tech text-[12.5px] font-medium text-[var(--muted-foreground)]">
                  {shortCallId(callId)}
                </span>
              )}
            </DialogTitle>
            <div className="flex shrink-0 items-center gap-1.5">
              {callId && supportsDetailApi && (
                <RefreshIconButton
                  compact
                  fetching={isCurrentRequestInFlight}
                  stale={Boolean(record && currentIssue)}
                  label="刷新当前追踪"
                  onRefresh={handleManualRefreshDetail}
                />
              )}
              <DrawerPagerNav pager={pager} />
            </div>
          </div>

          <DialogDescription className="mt-1.5 flex flex-wrap items-center gap-1.5">
            {record ? (
              <>
                <Badge variant="neutral">{lineLabel}</Badge>
                {record.active ? (
                  <Badge variant="info">执行中</Badge>
                ) : (
                  statusMeta && (
                    <Badge variant={statusMeta.variant}>
                      {statusMeta.label}
                    </Badge>
                  )
                )}
                <Badge variant="neutral">
                  {resolveRecordStageLabel(record)}
                </Badge>
                {isSlow && <Badge variant="limited">慢请求</Badge>}
              </>
            ) : (
              <span>查看单笔请求的五阶段轨迹与累计差耗时</span>
            )}
          </DialogDescription>
        </div>

        {/* 抽屉主体 */}
        <div className="console-scroll flex-1 overflow-y-auto px-5 pb-6">
          {/* 若存在同代已核对快照但本次手动刷新遇 404/5xx，顶部标明过期与上次核对时间 */}
          {record && currentIssue && activeVerified && (
            <div
              role="status"
              data-testid={
                currentIssue.kind === 'not_found'
                  ? 'monitor-detail-stale-evicted'
                  : 'monitor-detail-stale-error'
              }
              className="mt-3.5 space-y-1.5 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-3 py-2.5 text-[12px]"
            >
              <div className="flex items-center justify-between gap-2 font-medium text-[var(--status-limited)]">
                <span>
                  {currentIssue.kind === 'not_found'
                    ? '请求已离窗 · 以下为上次核对快照（已过期）'
                    : '刷新失败 · 以下为上次核对快照（已过期）'}
                </span>
                <span className="num-tabular text-[11.5px]">
                  核对于 {formatMonitorTime(activeVerified.verifiedAt)}
                </span>
              </div>
              <p className="text-[var(--muted-foreground)]">
                {currentIssue.message}
              </p>
            </div>
          )}

          {isInitialLoading ? (
            showSkeleton ? (
              <div
                className="divide-y divide-[var(--border)]/60 py-2"
                aria-hidden="true"
              >
                {Array.from({ length: 7 }).map((_, idx) => (
                  <div
                    key={`monitor-detail-sk-${idx}`}
                    className="flex items-center justify-between gap-4 py-2.5"
                  >
                    <div className="console-skeleton h-3.5 w-20 rounded" />
                    <div className="console-skeleton h-3.5 w-44 rounded" />
                  </div>
                ))}
              </div>
            ) : (
              <div
                className="min-h-[200px]"
                aria-busy="true"
                aria-label="正在读取请求追踪"
              />
            )
          ) : !record && currentIssue?.kind === 'not_found' ? (
            <div
              role="status"
              data-testid="monitor-detail-not-found"
              className="mt-4 space-y-3 border-l-2 border-[var(--status-limited-bar)] py-1 pl-3.5 text-[var(--foreground)]"
            >
              <div className="flex items-center gap-2 text-[13px] font-semibold text-[var(--status-limited)]">
                <Info
                  className="size-4 shrink-0"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>请求已离开当前内存监控窗口</span>
              </div>
              <p className="text-[12.5px] leading-relaxed text-[var(--foreground)]">
                {currentIssue.message}
              </p>
              <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                实时监控仅在内存中保留近期有限窗口；如需核查更早记录，可前往调用日志查看持久记录。
              </p>
              {callId && (
                <div className="flex flex-wrap items-center gap-2 text-[12px] text-[var(--muted-foreground)]">
                  <span>Call ID：</span>
                  <span className="font-mono-tech break-all text-[var(--foreground)]">
                    {callId}
                  </span>
                  <CopyIconButton
                    value={callId}
                    label="复制 Call ID"
                    copiedText="已复制 Call ID"
                  />
                  {onViewFullCallRecord && (
                    <Button
                      type="button"
                      variant="primary"
                      size="sm"
                      onClick={() => onViewFullCallRecord(callId)}
                      className="h-7 gap-1 px-2.5 text-[12px]"
                    >
                      <ExternalLink
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                      <span>查看完整调用记录</span>
                    </Button>
                  )}
                </div>
              )}
            </div>
          ) : !record && currentIssue?.kind === 'mismatch' ? (
            <div
              role="alert"
              data-testid="monitor-detail-mismatch"
              className="mt-4 space-y-3 border-l-2 border-[var(--status-abnormal-bar)] py-1 pl-3.5 text-[var(--foreground)]"
            >
              <div className="flex items-center gap-2 text-[13px] font-semibold text-[var(--status-abnormal)]">
                <AlertTriangle
                  className="size-4 shrink-0"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>追踪数据不匹配，已拒收</span>
              </div>
              <p className="text-[12.5px] text-[var(--muted-foreground)]">
                {currentIssue.message}
              </p>
              {callId && supportsDetailApi && (
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={handleManualRefreshDetail}
                >
                  <RefreshCw
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>重新读取</span>
                </Button>
              )}
            </div>
          ) : !record && currentIssue?.kind === 'error' ? (
            <div
              role="alert"
              data-testid="monitor-detail-error"
              className="mt-4 space-y-3 border-l-2 border-[var(--status-abnormal-bar)] py-1 pl-3.5 text-[var(--foreground)]"
            >
              <div className="flex items-center gap-2 text-[13px] font-semibold text-[var(--status-abnormal)]">
                <AlertTriangle
                  className="size-4 shrink-0"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>调用追踪读取失败</span>
              </div>
              <p className="text-[12.5px] text-[var(--muted-foreground)]">
                {currentIssue.message}
              </p>
              {callId && supportsDetailApi && (
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  onClick={handleManualRefreshDetail}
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
          ) : record ? (
            <div className="divide-y divide-[var(--border)]">
              {record.error && record.error.trim().length > 0 && (
                <div className="py-3.5">
                  <CollapsibleErrorBar
                    title="错误摘要"
                    summary={record.error}
                    detail={record.error}
                    copyValue={record.error}
                    copyLabel="复制错误信息"
                    resetKey={record.callId}
                  />
                </div>
              )}

              {/* 五阶段追踪时间线（突出阶段耗时差与真实状态，绝不伪造未采集阶段） */}
              <section aria-label="阶段时间线" className="py-4">
                <div className="mb-3 flex items-baseline justify-between gap-2">
                  <h3 className="text-[13.5px] font-semibold text-[var(--foreground)]">
                    五阶段执行追踪
                  </h3>
                  <span className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                    已采 {spans.length} 段
                  </span>
                </div>

                {spans.length === 0 ? (
                  <EmptyState
                    variant="quiet"
                    tone="neutral"
                    framed={false}
                    className="border-0 bg-transparent px-0 py-3"
                    title="暂无阶段轨迹记录"
                    description="当前请求未采集到阶段事件。"
                  />
                ) : (
                  <ol
                    data-testid="monitor-stage-breakdown"
                    className="ml-1.5 space-y-0"
                  >
                    {spans.map((span, index) => {
                      const isLast = index === spans.length - 1
                      const spanMeta = getStageStatusBadgeMeta(span.status)
                      const durationLabel = formatSpanDurationLabel(span)
                      const timeText =
                        span.startedAt &&
                        span.endedAt &&
                        span.startedAt !== span.endedAt
                          ? `${formatMonitorTime(span.startedAt)} → ${formatMonitorTime(span.endedAt)}`
                          : formatMonitorTime(span.endedAt || span.startedAt)

                      return (
                        <li
                          key={`${span.stage}-${index}-${span.startedAt ?? ''}-${span.endedAt ?? ''}`}
                          data-testid={`stage-span-${span.stage}`}
                          className={cn(
                            'relative pb-4 pl-5',
                            !isLast && 'border-l border-[var(--border)]',
                          )}
                        >
                          <span
                            aria-hidden="true"
                            className={cn(
                              'absolute top-1.5 -left-[5px] size-2.5 rounded-full ring-2 ring-[var(--popover)]',
                              spanDotClass(span),
                            )}
                          />
                          <div className="flex items-center justify-between gap-2 text-[13px]">
                            <div className="flex min-w-0 items-center gap-1.5">
                              <span className="font-medium text-[var(--foreground)]">
                                {formatStageLabel(span.stage)}
                              </span>
                              <Badge
                                variant={spanMeta.variant}
                                className="h-[19px] px-1.5 text-[10.5px]"
                              >
                                {spanMeta.label}
                              </Badge>
                            </div>
                            <span
                              className={cn(
                                'shrink-0 font-mono-tech text-[12px] num-tabular',
                                span.status === 'failed'
                                  ? 'font-medium text-[var(--status-abnormal)]'
                                  : span.inProgress
                                    ? 'font-medium text-[var(--status-info)]'
                                    : span.durationMs === null
                                      ? 'text-[var(--muted-foreground)]'
                                      : 'font-medium text-[var(--foreground)]',
                              )}
                            >
                              {durationLabel}
                            </span>
                          </div>

                          <div className="mt-0.5 flex flex-wrap items-center justify-between gap-2 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                            <span>{timeText}</span>
                            {typeof span.endElapsedMs === 'number' ? (
                              <span>
                                累计 {formatDurationMs(span.endElapsedMs)}
                              </span>
                            ) : typeof span.startElapsedMs === 'number' ? (
                              <span>
                                起点 {formatDurationMs(span.startElapsedMs)}
                              </span>
                            ) : null}
                          </div>
                        </li>
                      )
                    })}
                  </ol>
                )}

                {hitEventCap && (
                  <p
                    data-testid="monitor-stage-truncated-note"
                    className="mt-1 text-[11.5px] text-[var(--status-limited)]"
                  >
                    单笔调用阶段事件已达到上限（16 条），部分过程可能已截断。
                  </p>
                )}

                {!hitEventCap && hasIncompleteSpans && (
                  <p
                    data-testid="monitor-stage-incomplete-note"
                    className="mt-1 text-[11.5px] text-[var(--muted-foreground)]"
                  >
                    部分阶段缺少起止或耗时记录，未完整采样的耗时按未知展示。
                  </p>
                )}
              </section>

              {/* 基本元数据（扁平 divide-y，无多余套盒） */}
              <dl className="divide-y divide-[var(--border)]/60 py-1 text-[13px]">
                <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[96px_1fr] sm:items-center sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    端到端耗时
                  </dt>
                  <dd
                    data-testid="monitor-detail-duration"
                    className={cn(
                      'font-medium num-tabular',
                      isSlow
                        ? 'text-[var(--status-limited)]'
                        : 'text-[var(--foreground)]',
                    )}
                  >
                    {formatDurationMs(durationVal)}
                    {record.active && durationVal !== null && (
                      <span className="ml-1.5 text-[11.5px] font-normal text-[var(--muted-foreground)]">
                        （截至快照已用时）
                      </span>
                    )}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[96px_1fr] sm:items-center sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    执行线路
                  </dt>
                  <dd className="text-[var(--foreground)]">
                    {lineLabel}
                    {record.channelId && (
                      <span className="ml-1.5 text-[11.5px] text-[var(--muted-foreground)]">
                        · {formatChannelName(record.channelId)} ·{' '}
                        {formatOperationLabel(record.operation)}
                      </span>
                    )}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[96px_1fr] sm:items-center sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    模型
                  </dt>
                  <dd className="font-mono-tech break-all text-[12px] text-[var(--foreground)]">
                    {record.model || '未知'}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[96px_1fr] sm:items-center sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    Call ID
                  </dt>
                  <dd className="flex min-w-0 items-center gap-1.5">
                    <span className="font-mono-tech min-w-0 break-all text-[12px] text-[var(--foreground)]">
                      {record.callId}
                    </span>
                    <CopyIconButton
                      value={record.callId}
                      label="复制 Call ID"
                      copiedText="已复制 Call ID"
                    />
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[96px_1fr] sm:items-center sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    Trace ID
                  </dt>
                  <dd className="flex min-w-0 items-center gap-1.5">
                    <span className="font-mono-tech min-w-0 break-all text-[12px] text-[var(--foreground)]">
                      {record.traceId || '—'}
                    </span>
                    {record.traceId ? (
                      <CopyIconButton
                        value={record.traceId}
                        label="复制 Trace ID"
                        copiedText="已复制 Trace ID"
                      />
                    ) : null}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[96px_1fr] sm:items-center sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    Request ID
                  </dt>
                  <dd className="font-mono-tech break-all text-[12px] text-[var(--foreground)]">
                    {record.requestId || '—'}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[96px_1fr] sm:items-center sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    接口路径
                  </dt>
                  <dd className="font-mono-tech break-all text-[12px] text-[var(--foreground)]">
                    {record.endpoint || '—'}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[96px_1fr] sm:items-center sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    开始 / 完成
                  </dt>
                  <dd className="num-tabular text-[12px] text-[var(--foreground)]">
                    <span>{record.startedAt || record.time || '—'}</span>
                    <span className="mx-1.5 text-[var(--muted-foreground)]">
                      /
                    </span>
                    <span>
                      {record.completedAt || (record.active ? '执行中' : '—')}
                    </span>
                  </dd>
                </div>

                {record.identityId && (
                  <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[96px_1fr] sm:items-center sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      调用方
                    </dt>
                    <dd className="font-mono-tech text-[12px] text-[var(--foreground)]">
                      {record.identityId}
                    </dd>
                  </div>
                )}
              </dl>

              {/* J03：已结束请求直达调用日志查看完整调用记录与产物 */}
              {!record.active && onViewFullCallRecord && (
                <div className="flex items-center justify-end pt-4">
                  <Button
                    type="button"
                    variant="primary"
                    size="sm"
                    onClick={() => onViewFullCallRecord(record.callId)}
                  >
                    <ExternalLink
                      className="size-3.5"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>查看完整调用记录</span>
                  </Button>
                </div>
              )}
            </div>
          ) : null}
        </div>
      </DialogContent>
    </Dialog>
  )
}

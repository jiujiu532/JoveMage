import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { AlertTriangle, Clock, Info, RefreshCw } from 'lucide-react'
import { isAbortError } from '@/api/http'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import type { MonitorCallRecord } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { cn } from '@/lib/utils'
import {
  DEFAULT_SLOW_THRESHOLD_MS,
  escapeAttrSelector,
  formatChannelName,
  formatDurationMs,
  formatMonitorTime,
  formatOperationLabel,
  formatStageLabel,
  getHttpStatusBadgeMeta,
  getStageStatusBadgeMeta,
  isMonitorNotFoundError,
  resolveRecordStageLabel,
  shortCallId,
} from './monitorFormat'

export interface MonitorDetailDrawerProps {
  callId: string | null
  isMobile: boolean
  slowThresholdMs?: number
  triggerElementRef: React.RefObject<HTMLElement | null>
  fallbackAnchorRef: React.RefObject<HTMLElement | null>
  onClose: () => void
}

type DetailLoadState =
  | { status: 'idle' }
  | { status: 'loading' }
  | { status: 'loaded'; record: MonitorCallRecord }
  | { status: 'not_found'; message: string }
  | { status: 'error'; message: string }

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

function stageDotColor(status?: string): string {
  switch (status) {
    case 'ok':
      return 'bg-[var(--status-normal-bar)]'
    case 'failed':
      return 'bg-[var(--status-abnormal-bar)]'
    case 'started':
      return 'bg-[var(--status-info-bar)]'
    default:
      return 'bg-[var(--status-disabled-bar)]'
  }
}

/**
 * 单次实时调用详情抽屉：
 * - 仅在管理员点击某条记录/阶段事件时才按需请求 `getMonitorCallDetail(callId, signal)`；
 * - 404 时温和提示「该请求已离开当前内存监控窗口（不代表持久日志已被删除）」；
 * - 关闭后（Esc / 按钮）精准回焦原触发按钮，原行被淘汰时回焦可见列表锚点或页面标题；
 * - 会话退出或代次切换时立即中止请求并关闭抽屉。
 */
export function MonitorDetailDrawer({
  callId,
  isMobile,
  slowThresholdMs = DEFAULT_SLOW_THRESHOLD_MS,
  triggerElementRef,
  fallbackAnchorRef,
  onClose,
}: MonitorDetailDrawerProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isOpen = Boolean(callId) && session.authenticated
  const supportsDetailApi = typeof dataSource.getMonitorCallDetail === 'function'
  const [retryNonce, setRetryNonce] = useState(0)
  const activeKey =
    isOpen && callId ? `${session.sessionEpoch}:${callId}:${retryNonce}` : ''

  const [entry, setEntry] = useState<{
    key: string
    state: DetailLoadState
  }>({ key: '', state: { status: 'idle' } })

  const lastCallIdRef = useRef<string | null>(null)
  const wasOpenRef = useRef(false)
  const handledCloseFocusRef = useRef(false)
  const requestSeqRef = useRef(0)
  const controllerRef = useRef<AbortController | null>(null)

  useLayoutEffect(() => {
    if (callId) {
      lastCallIdRef.current = callId
    }
  }, [callId])

  useEffect(() => {
    if (isOpen) {
      wasOpenRef.current = true
      handledCloseFocusRef.current = false
      return
    }
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      if (!handledCloseFocusRef.current) {
        handledCloseFocusRef.current = true
        focusSafelyAfterClose(
          triggerElementRef.current,
          lastCallIdRef.current,
          fallbackAnchorRef.current,
        )
      }
    }
  }, [isOpen, triggerElementRef, fallbackAnchorRef])

  useEffect(() => {
    const fetchDetail = dataSource.getMonitorCallDetail
    if (!activeKey || !callId || typeof fetchDetail !== 'function') {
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

    let cancelled = false
    fetchDetail(callId, controller.signal)
      .then((record) => {
        if (
          cancelled ||
          seq !== requestSeqRef.current ||
          controller.signal.aborted
        ) {
          return
        }
        setEntry({ key: activeKey, state: { status: 'loaded', record } })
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
          setEntry({
            key: activeKey,
            state: {
              status: 'not_found',
              message:
                '该请求已离开当前内存监控窗口（不代表持久日志已被删除）。',
            },
          })
          return
        }
        setEntry({
          key: activeKey,
          state: {
            status: 'error',
            message:
              err instanceof Error
                ? err.message
                : '读取实时调用详情失败，请稍后重试。',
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
  }, [activeKey, callId, dataSource])

  const state: DetailLoadState = !activeKey
    ? { status: 'idle' }
    : !supportsDetailApi
      ? { status: 'error', message: '当前数据源未提供调用详情读取能力。' }
      : entry.key === activeKey
        ? entry.state
        : { status: 'loading' }

  const showSkeleton = useDelayedLoading(state.status === 'loading', 150)
  const record = state.status === 'loaded' ? state.record : null
  const isSlow =
    record !== null &&
    ((typeof record.durationMs === 'number' &&
      record.durationMs >= slowThresholdMs) ||
      Boolean(record.slow))
  const statusMeta = record ? getHttpStatusBadgeMeta(record.status) : null
  const stages = record?.stages ?? []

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
          event.preventDefault()
          handledCloseFocusRef.current = true
          focusSafelyAfterClose(
            triggerElementRef.current,
            lastCallIdRef.current,
            fallbackAnchorRef.current,
          )
        }}
      >
        <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
          <DialogTitle className="flex flex-wrap items-center gap-2">
            <span>调用监控详情</span>
            {callId && (
              <span className="font-mono-tech text-[13px] font-medium text-[var(--muted-foreground)]">
                {shortCallId(callId)}
              </span>
            )}
          </DialogTitle>
          <DialogDescription className="mt-1 flex flex-wrap items-center gap-2">
            {record ? (
              <>
                {record.active ? (
                  <Badge variant="info">在途处理中</Badge>
                ) : (
                  statusMeta && (
                    <Badge variant={statusMeta.variant}>
                      {statusMeta.label}
                    </Badge>
                  )
                )}
                <Badge variant="neutral">
                  阶段：{resolveRecordStageLabel(record)}
                </Badge>
                {isSlow && <Badge variant="limited">慢请求</Badge>}
              </>
            ) : (
              <span>仅查看当前进程内存窗口内的调用元数据与阶段轨迹</span>
            )}
          </DialogDescription>
        </div>

        <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
          {state.status === 'loading' ? (
            showSkeleton ? (
              <div className="space-y-4" aria-hidden="true">
                <div className="space-y-2.5 rounded-xl border border-[var(--border)] p-4">
                  {Array.from({ length: 7 }).map((_, idx) => (
                    <div
                      key={`monitor-detail-sk-${idx}`}
                      className="flex items-center justify-between gap-4"
                    >
                      <div className="h-3.5 w-20 rounded console-skeleton" />
                      <div className="h-3.5 w-44 rounded console-skeleton" />
                    </div>
                  ))}
                </div>
                <div className="h-32 rounded-xl console-skeleton" />
              </div>
            ) : (
              <div
                className="min-h-[200px]"
                aria-busy="true"
                aria-label="正在读取调用详情"
              />
            )
          ) : state.status === 'not_found' ? (
            <div
              role="status"
              data-testid="monitor-detail-not-found"
              className="flex flex-col gap-2.5 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] p-4 text-[var(--foreground)]"
            >
              <div className="flex items-center gap-2 font-semibold text-[var(--status-limited)]">
                <Info className="h-4 w-4 shrink-0" aria-hidden="true" />
                <span>请求已离开当前内存监控窗口</span>
              </div>
              <p className="text-[12.5px] leading-relaxed text-[var(--foreground)]">
                {state.message}
              </p>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                内存监控仅保留最近 1000 条已完成调用；若该请求早已被新请求挤出窗口或服务曾重启，请前往持久日志检索完整历史记录。
              </p>
              {callId && (
                <div className="rounded-lg border border-[var(--border)] bg-[var(--card)] px-3 py-2 text-[12px] text-[var(--muted-foreground)]">
                  Call ID：
                  <span className="font-mono-tech break-all text-[var(--foreground)]">
                    {callId}
                  </span>
                </div>
              )}
            </div>
          ) : state.status === 'error' ? (
            <div
              role="alert"
              className="flex flex-col items-start gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] p-4 text-[var(--foreground)]"
            >
              <div className="flex items-center gap-2 font-semibold text-[var(--status-abnormal)]">
                <AlertTriangle className="h-4 w-4 shrink-0" aria-hidden="true" />
                <span>调用详情读取失败</span>
              </div>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                {state.message}
              </p>
              {callId && supportsDetailApi && activeKey && (
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => setRetryNonce((prev) => prev + 1)}
                >
                  <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
                  <span>重试读取</span>
                </Button>
              )}
            </div>
          ) : record ? (
            <>
              {record.error && record.error.trim().length > 0 && (
                <section
                  aria-label="脱敏错误摘要"
                  className="space-y-1.5 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-3"
                >
                  <div className="flex items-center gap-1.5 text-[12px] font-semibold text-[var(--status-abnormal)]">
                    <AlertTriangle
                      className="h-3.5 w-3.5 shrink-0"
                      aria-hidden="true"
                    />
                    <span>脱敏错误摘要</span>
                  </div>
                  <p className="break-words font-mono-tech text-[12px] leading-relaxed text-[var(--foreground)]">
                    {record.error}
                  </p>
                </section>
              )}

              <dl className="divide-y divide-[var(--border)] rounded-xl border border-[var(--border)] bg-[var(--canvas)] text-[13px]">
                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[108px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    Call ID
                  </dt>
                  <dd className="break-all font-mono-tech text-[12px] text-[var(--foreground)]">
                    {record.callId}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[108px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    Trace ID
                  </dt>
                  <dd className="break-all font-mono-tech text-[12px] text-[var(--foreground)]">
                    {record.traceId || '—'}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[108px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    Request ID
                  </dt>
                  <dd className="break-all font-mono-tech text-[12px] text-[var(--foreground)]">
                    {record.requestId || '—'}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[108px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    端点
                  </dt>
                  <dd className="break-all font-mono-tech text-[12px] text-[var(--foreground)]">
                    {record.endpoint || '—'}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[108px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    渠道 / 操作
                  </dt>
                  <dd className="text-[var(--foreground)]">
                    {formatChannelName(record.channelId)} ·{' '}
                    {formatOperationLabel(record.operation)}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[108px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    模型
                  </dt>
                  <dd className="break-all font-mono-tech text-[12px] text-[var(--foreground)]">
                    {record.model || '未知'}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[108px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    调用状态
                  </dt>
                  <dd className="flex flex-wrap items-center gap-2">
                    {record.active ? (
                      <Badge variant="info">在途处理中</Badge>
                    ) : (
                      statusMeta && (
                        <Badge variant={statusMeta.variant}>
                          {statusMeta.label}
                        </Badge>
                      )
                    )}
                    {record.identityId && (
                      <span className="font-mono-tech text-[11.5px] text-[var(--muted-foreground)]">
                        调用方 {record.identityId}
                      </span>
                    )}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[108px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    开始时间
                  </dt>
                  <dd className="num-tabular text-[12.5px] text-[var(--foreground)]">
                    {record.startedAt || record.time || '—'}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[108px_1fr] sm:gap-3">
                  <dt className="text-[12px] text-[var(--muted-foreground)]">
                    完成时间
                  </dt>
                  <dd className="num-tabular text-[12.5px] text-[var(--foreground)]">
                    {record.completedAt || (record.active ? '处理中' : '—')}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[108px_1fr] sm:gap-3">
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
                    {formatDurationMs(record.durationMs)}
                  </dd>
                </div>
              </dl>

              <section
                aria-label="阶段时间线"
                className="space-y-2.5 rounded-xl border border-[var(--border)] bg-[var(--canvas)] p-3.5"
              >
                <div className="flex items-center justify-between gap-2">
                  <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
                    阶段时间线
                  </h3>
                  <Badge variant="neutral">{stages.length} 条事件</Badge>
                </div>

                {stages.length === 0 ? (
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    暂无阶段事件记录（当前请求未采集到阶段轨迹，不进行阶段推算）。
                  </p>
                ) : (
                  <ol className="space-y-2">
                    {stages.map((ev, index) => {
                      const evMeta = getStageStatusBadgeMeta(ev.status)
                      return (
                        <li
                          key={`${ev.stage}-${ev.at}-${index}`}
                          className="relative flex items-start gap-2.5 rounded-lg border border-[var(--border)] bg-[var(--card)] px-3 py-2 text-[12px]"
                        >
                          <span
                            className={cn(
                              'mt-1.5 size-2 shrink-0 rounded-full',
                              stageDotColor(ev.status),
                            )}
                            aria-hidden="true"
                          />
                          <div className="min-w-0 flex-1 space-y-1">
                            <div className="flex flex-wrap items-center justify-between gap-1.5">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="font-medium text-[var(--foreground)]">
                                  {formatStageLabel(ev.stage)}
                                </span>
                                <Badge
                                  variant={evMeta.variant}
                                  className="h-[19px] px-1.5 text-[10.5px]"
                                >
                                  {evMeta.label}
                                </Badge>
                              </div>
                              <span className="font-mono-tech text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                                {formatDurationMs(ev.elapsedMs)}
                              </span>
                            </div>
                            <div className="flex items-center gap-1 text-[11px] text-[var(--muted-foreground)] num-tabular">
                              <Clock
                                className="h-3 w-3 shrink-0"
                                aria-hidden="true"
                              />
                              <span title={ev.at}>
                                {formatMonitorTime(ev.at)}
                              </span>
                            </div>
                          </div>
                        </li>
                      )
                    })}
                  </ol>
                )}
              </section>
            </>
          ) : null}
        </div>

        <div className="flex items-center justify-end border-t border-[var(--border)] px-5 py-3">
          <Button variant="outline" size="sm" onClick={onClose}>
            关闭
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  )
}

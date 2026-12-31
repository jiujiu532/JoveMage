import * as React from 'react'
import {
  AlertTriangle,
  Check,
  Copy,
  ExternalLink,
  Info,
  ShieldAlert,
} from 'lucide-react'
import { toast } from 'sonner'
import {
  CollapsibleErrorBar,
  CopyIconButton,
} from '@/components/console/CollapsibleErrorBar'
import { DrawerPagerNav } from '@/components/console/DrawerPagerNav'
import { PrivateMediaImage } from '@/components/console/PrivateMediaImage'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import type { SystemLogItem } from '@/contracts/console'
import {
  formatTaskCallerKindLabel,
  formatTaskChannelLabel,
} from '@/features/image-tasks/imageTasksMeta'
import { useDrawerPager } from '@/hooks/useDrawerPager'
import { cn } from '@/lib/utils'
import { resolveCorrelatedImageTask } from './logTaskCorrelation'
import {
  copyTextSafely,
  extractSafeDetailImageUrls,
  formatLogDurationMs,
  formatLogStatusMeta,
  formatLogTimestampUtc8,
  formatLogTypeLabel,
  restoreFocusSafely,
  stripForbiddenTokensDeep,
} from './logsFormat'

export interface LogDetailDrawerProps {
  log: SystemLogItem | null
  isMobile: boolean
  /** 当前页稳定有序的 rowKey 列表，用于顶栏 1/N ↑ ↓ 与 Alt+↑/↓ 本页连续翻阅 */
  orderedRowKeys?: readonly string[]
  onSelectRowKey?: (nextRowKey: string) => void
  /** 存在更高层弹层（如共享图片任务详情弹窗）时锁定本层 Esc 与外部点击 */
  hasUpperOverlay?: boolean
  triggerElementRef?: React.RefObject<HTMLElement | null>
  onClose: () => void
  onOpenImageTask: (
    taskId: string,
    expected?: {
      expectedChannel?: string
      expectedCallerKind?: string
    },
  ) => void
}

function formatJsonFieldValue(val: unknown): string {
  if (val === null || val === undefined) return '—'
  if (typeof val === 'string') return val
  if (typeof val === 'number' || typeof val === 'boolean') return String(val)
  try {
    return JSON.stringify(val)
  } catch {
    return String(val)
  }
}

/**
 * 系统日志脱敏详情抽屉：
 * - 展示脱敏基础字段、诊断元数据、时间线、受控同源私有图片预览与脱敏 JSON；
 * - 通过 `resolveCorrelatedImageTask` 严格核验结构化任务号、三渠道一致性与调用方/密钥归属一致性，
 *   绝不凭 summary / traceId / call- 前缀或时间戳猜测任务；
 * - 逐层 Esc 与关闭后回焦原触发行或可见替代项（退回 `#console-page-heading`）。
 */
export function LogDetailDrawer({
  log,
  isMobile,
  orderedRowKeys,
  onSelectRowKey,
  hasUpperOverlay = false,
  triggerElementRef,
  onClose,
  onOpenImageTask,
}: LogDetailDrawerProps) {
  const isOpen = Boolean(log)
  const [copiedJson, setCopiedJson] = React.useState(false)
  const copyTimerRef = React.useRef<number | null>(null)
  const capturedFocusRef = React.useRef<HTMLElement | null>(null)
  const wasOpenRef = React.useRef(false)
  const handledCloseFocusRef = React.useRef(false)

  const pager = useDrawerPager({
    open: isOpen,
    activeId: log?.rowKey ?? null,
    orderedIds: orderedRowKeys ?? [],
    onSelect: (nextKey) => onSelectRowKey?.(nextKey),
    shortcutDisabled: hasUpperOverlay,
  })

  React.useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
        copyTimerRef.current = null
      }
    }
  }, [])

  const restoreFocusOnce = React.useCallback(() => {
    if (handledCloseFocusRef.current) return
    handledCloseFocusRef.current = true
    const primary = triggerElementRef?.current ?? capturedFocusRef.current
    capturedFocusRef.current = null
    restoreFocusSafely(primary, '[data-log-detail-trigger]')
  }, [triggerElementRef])

  React.useEffect(() => {
    if (isOpen) {
      wasOpenRef.current = true
      handledCloseFocusRef.current = false
      return
    }
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      restoreFocusOnce()
    }
  }, [isOpen, restoreFocusOnce])

  const correlation = React.useMemo(
    () => (log ? resolveCorrelatedImageTask(log) : null),
    [log],
  )

  const safeImageUrls = React.useMemo(
    () => (log ? extractSafeDetailImageUrls(log) : []),
    [log],
  )

  const sanitizedRawJson = React.useMemo(() => {
    if (!log) return ''
    try {
      return JSON.stringify(stripForbiddenTokensDeep(log.rawWireItem), null, 2)
    } catch {
      return '{}'
    }
  }, [log])

  const handleCopyJson = async () => {
    if (!sanitizedRawJson) return
    const ok = await copyTextSafely(sanitizedRawJson)
    if (ok) {
      setCopiedJson(true)
      toast.success('已复制脱敏日志 JSON')
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
      }
      copyTimerRef.current = window.setTimeout(() => {
        setCopiedJson(false)
        copyTimerRef.current = null
      }, 1500)
    } else {
      toast.error('复制失败，请手动选中下方 JSON 复制')
    }
  }

  const statusMeta = log
    ? formatLogStatusMeta(
        log.status,
        log.detail.statusCode ?? log.detail.httpStatus,
      )
    : null

  const detail = log?.detail
  const timeline = Array.isArray(detail?.timeline) ? detail.timeline : []

  // 提取脱敏错误诊断信息供顶部 CollapsibleErrorBar 展示
  const errorDiagnosis = React.useMemo(() => {
    if (!log || !detail) return null
    const code = detail.errorCode ?? detail.failureCode ?? ''
    const primaryReason = detail.reason ?? detail.error ?? ''
    const upstreamPreview = detail.upstreamMessagePreview ?? ''
    const rawMsg = detail.rawUpstreamMessage ?? ''
    const hasErrorStatus =
      log.status === 'failed' ||
      log.status === 'error' ||
      log.status === 'limited' ||
      (typeof (detail.statusCode ?? detail.httpStatus) === 'number' &&
        (detail.statusCode ?? detail.httpStatus ?? 0) >= 400)
    if (!code && !primaryReason && !upstreamPreview && !rawMsg && !hasErrorStatus) {
      return null
    }
    const summaryText =
      primaryReason ||
      upstreamPreview ||
      (code ? `错误码 ${code}` : log.summary || '请求未成功')
    const detailParts = [
      primaryReason && primaryReason !== summaryText ? primaryReason : '',
      upstreamPreview && upstreamPreview !== primaryReason
        ? `上游返回：${upstreamPreview}`
        : '',
      rawMsg && rawMsg !== upstreamPreview && rawMsg !== primaryReason
        ? rawMsg
        : '',
      detail.upstreamRequestId
        ? `上游请求 ID：${detail.upstreamRequestId}`
        : '',
    ].filter(Boolean)
    const fullDetail =
      detailParts.length > 0
        ? detailParts.join('\n')
        : primaryReason || upstreamPreview || undefined
    const copyParts = [
      code ? `code=${code}` : '',
      detail.upstreamErrorType ? `type=${detail.upstreamErrorType}` : '',
      fullDetail ?? summaryText,
    ].filter(Boolean)

    return {
      title: log.status === 'limited' ? '限流诊断信息' : '错误诊断信息',
      summary: summaryText,
      detail: fullDetail,
      category:
        [code, detail.upstreamErrorType].filter(Boolean).join(' · ') ||
        undefined,
      copyValue: copyParts.join('\n'),
    }
  }, [detail, log])

  const egressSummary = React.useMemo(() => {
    if (!detail) return ''
    return [
      detail.egressLabel,
      detail.proxyNodeName,
      detail.proxySource,
      detail.egressMode,
      detail.proxyGroupId ? `组 ${detail.proxyGroupId}` : '',
    ]
      .filter((v): v is string => typeof v === 'string' && v.trim().length > 0)
      .join(' · ')
  }, [detail])

  const keySummary = React.useMemo(() => {
    if (!detail) return ''
    return [detail.keyName, detail.apiKeyId || detail.keyId]
      .filter((v): v is string => typeof v === 'string' && v.trim().length > 0)
      .join(' / ')
  }, [detail])

  const diagnosticPairs = React.useMemo(() => {
    if (!detail) return []
    const items: Array<{ label: string; value: string }> = []
    const pushIf = (label: string, val: unknown) => {
      if (val === undefined || val === null || val === '') return
      items.push({ label, value: formatJsonFieldValue(val) })
    }
    pushIf('状态码', detail.statusCode ?? detail.httpStatus)
    pushIf('错误码', detail.errorCode ?? detail.failureCode)
    pushIf('阶段', detail.stage)
    pushIf('失败/异常原因', detail.reason ?? detail.error)
    pushIf('上游错误类型', detail.upstreamErrorType)
    pushIf('上游请求 ID', detail.upstreamRequestId)
    pushIf('上游返回预览', detail.upstreamMessagePreview)
    pushIf('请求形状', detail.requestShape)
    if (typeof detail.retryAfterSecs === 'number') {
      pushIf('建议退避秒数', `${detail.retryAfterSecs} s`)
    }
    if (typeof detail.toolInvoked === 'boolean') {
      pushIf('工具调用', detail.toolInvoked ? '是' : '否')
    }
    if (typeof detail.blocked === 'boolean') {
      pushIf('触发阻断', detail.blocked ? '是' : '否')
    }
    if (detail.recoveredOnStartup) {
      pushIf('启动恢复', detail.recoveredVia || '是')
    }
    return items
  }, [detail])

  return (
    <Dialog
      open={isOpen}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) {
          if (hasUpperOverlay) return
          onClose()
        }
      }}
    >
      <DialogContent
        side={isMobile ? 'bottom' : 'right'}
        data-testid="log-detail-drawer"
        onOpenAutoFocus={(event) => {
          const active = document.activeElement
          const contentEl = event.currentTarget
          if (
            active instanceof HTMLElement &&
            active !== document.body &&
            !(contentEl instanceof HTMLElement && contentEl.contains(active))
          ) {
            capturedFocusRef.current = active
          }
        }}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          restoreFocusOnce()
        }}
        onEscapeKeyDown={(event) => {
          if (hasUpperOverlay) {
            event.preventDefault()
          }
        }}
        onPointerDownOutside={(event) => {
          if (hasUpperOverlay) {
            event.preventDefault()
          }
        }}
        onInteractOutside={(event) => {
          if (hasUpperOverlay) {
            event.preventDefault()
          }
        }}
        className={cn(
          'z-50 flex flex-col p-0',
          isMobile
            ? 'max-h-[88dvh]'
            : 'w-[min(600px,calc(100vw-24px))] max-w-none',
        )}
      >
        {log && (
          <>
            <header className="flex shrink-0 flex-col gap-1.5 border-b border-[var(--border)] px-5 py-3.5 pr-12">
              <div className="flex items-center justify-between gap-2">
                <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                  <DialogTitle>日志脱敏详情</DialogTitle>
                  <Badge variant="neutral">
                    {formatLogTypeLabel(log.type)}
                  </Badge>
                  {log.channel && (
                    <Badge variant="primary">
                      {formatTaskChannelLabel(log.channel)}
                    </Badge>
                  )}
                  {statusMeta && (
                    <Badge variant={statusMeta.variant}>
                      {statusMeta.label}
                    </Badge>
                  )}
                </div>
                <DrawerPagerNav pager={pager} />
              </div>

              <DialogDescription className="flex flex-wrap items-center gap-1.5 text-[12px] num-tabular">
                <span>{formatLogTimestampUtc8(log.timestamp)}</span>
                <span>·</span>
                <span>耗时 {formatLogDurationMs(log.durationMs)}</span>
                {log.hasServerId && log.id ? (
                  <>
                    <span>·</span>
                    <span className="inline-flex items-center gap-1 font-mono-tech">
                      <span>{log.id}</span>
                      <CopyIconButton
                        value={log.id}
                        label="复制日志 ID"
                        copiedText="已复制日志 ID"
                        className="size-5"
                      />
                    </span>
                  </>
                ) : (
                  <>
                    <span>·</span>
                    <span className="text-[var(--status-limited)]">
                      临时记录（不可删除）
                    </span>
                  </>
                )}
              </DialogDescription>
            </header>

            <div className="console-scroll min-h-0 flex-1 overflow-y-auto px-5 py-4">
              {/* 错误诊断折叠栏（默认单行摘要，独立脱敏复制，切记录自动复位折叠） */}
              {errorDiagnosis && (
                <CollapsibleErrorBar
                  title={errorDiagnosis.title}
                  summary={errorDiagnosis.summary}
                  detail={errorDiagnosis.detail}
                  category={errorDiagnosis.category}
                  copyValue={errorDiagnosis.copyValue}
                  copyLabel="复制脱敏错误信息"
                  copiedText="已复制脱敏错误信息"
                  resetKey={log.rowKey}
                  className="mb-4"
                />
              )}

              {/* 原图片任务关联状态告警 */}
              {correlation?.ok && correlation.callerKindMissingWarning && (
                <div
                  role="note"
                  className="mb-4 flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60 px-3 py-2 text-[12px] text-[var(--foreground)]"
                >
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>
                    {correlation.warningMessage}（点击「查看原图片任务」仍将按任务号与已知渠道进行二次复核，但不宣称已核验同一把应用密钥）。
                  </span>
                </div>
              )}

              {correlation && !correlation.ok && correlation.hasConflictEvidence && (
                <div
                  role="alert"
                  className="mb-4 flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/70 px-3 py-2 text-[12px] text-[var(--foreground)]"
                >
                  <ShieldAlert
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>{correlation.message}</span>
                </div>
              )}

              {correlation && !correlation.ok && !correlation.hasConflictEvidence && (
                <div
                  role="note"
                  className="mb-4 flex items-start gap-2 text-[12px] leading-relaxed text-[var(--muted-foreground)]"
                >
                  <Info
                    className="mt-0.5 size-4 shrink-0"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>{correlation.message}</span>
                </div>
              )}

              {/* 平铺分区：去卡片套卡片，统一以 1px 细线与垂直留白分层 */}
              <div className="divide-y divide-[var(--border)]">
                {/* 摘要 */}
                {log.summary && (
                  <section className="space-y-1.5 py-4 first:pt-0 last:pb-0">
                    <h3 className="text-[12.5px] font-semibold text-[var(--foreground)]">
                      日志摘要
                    </h3>
                    <p className="break-words text-[12.5px] leading-relaxed text-[var(--foreground)]">
                      {log.summary}
                    </p>
                  </section>
                )}

                {/* 基础与调用上下文 */}
                <section className="space-y-2.5 py-4 first:pt-0 last:pb-0">
                  <h3 className="text-[12.5px] font-semibold text-[var(--foreground)]">
                    基础与调用上下文
                  </h3>
                  <dl className="grid grid-cols-1 gap-x-4 gap-y-2 text-[12px] sm:grid-cols-2">
                    {correlation?.ok && (
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5 sm:col-span-2">
                        <dt className="text-[var(--muted-foreground)]">
                          图片任务 ID
                        </dt>
                        <dd className="font-mono-tech break-all text-right text-[var(--foreground)]">
                          {correlation.taskId}
                        </dd>
                      </div>
                    )}
                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="text-[var(--muted-foreground)]">接口</dt>
                      <dd className="font-mono-tech break-all text-right text-[var(--foreground)]">
                        {log.endpoint || '—'}
                      </dd>
                    </div>
                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="text-[var(--muted-foreground)]">模型</dt>
                      <dd className="font-mono-tech break-all text-right text-[var(--foreground)]">
                        {log.model || '—'}
                      </dd>
                    </div>
                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="text-[var(--muted-foreground)]">账号</dt>
                      <dd className="font-mono-tech break-all text-right text-[var(--foreground)]">
                        {log.account || log.accountId || '—'}
                      </dd>
                    </div>
                    <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                      <dt className="text-[var(--muted-foreground)]">
                        调用方 / 密钥
                      </dt>
                      <dd className="break-all text-right text-[var(--foreground)]">
                        {[
                          log.detail.callerKind
                            ? formatTaskCallerKindLabel(log.detail.callerKind)
                            : '',
                          keySummary,
                        ]
                          .filter(Boolean)
                          .join(' · ') || '—'}
                      </dd>
                    </div>
                    {log.detail.lineId || log.detail.line ? (
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="text-[var(--muted-foreground)]">
                          执行线路
                        </dt>
                        <dd className="font-mono-tech text-right text-[var(--foreground)]">
                          {log.detail.lineId || log.detail.line}
                        </dd>
                      </div>
                    ) : null}
                    {log.detail.traceId && (
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="text-[var(--muted-foreground)]">
                          Trace ID
                        </dt>
                        <dd className="font-mono-tech break-all text-right text-[var(--foreground)]">
                          {log.detail.traceId}
                        </dd>
                      </div>
                    )}
                    {log.detail.requestId && (
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="text-[var(--muted-foreground)]">
                          Request ID
                        </dt>
                        <dd className="font-mono-tech break-all text-right text-[var(--foreground)]">
                          {log.detail.requestId}
                        </dd>
                      </div>
                    )}
                    {log.conversationId && (
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5">
                        <dt className="text-[var(--muted-foreground)]">
                          会话 ID
                        </dt>
                        <dd className="font-mono-tech break-all text-right text-[var(--foreground)]">
                          {log.conversationId}
                        </dd>
                      </div>
                    )}
                    {egressSummary && (
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5 sm:col-span-2">
                        <dt className="text-[var(--muted-foreground)]">
                          代理出口
                        </dt>
                        <dd className="break-all text-right text-[var(--foreground)]">
                          {egressSummary}
                        </dd>
                      </div>
                    )}
                    {(log.detail.requestedCount != null ||
                      log.detail.succeededCount != null) && (
                      <div className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5 sm:col-span-2">
                        <dt className="text-[var(--muted-foreground)]">
                          张数统计
                        </dt>
                        <dd className="font-mono-tech num-tabular text-right text-[var(--foreground)]">
                          请求 {log.detail.requestedCount ?? '—'} · 成功{' '}
                          {log.detail.succeededCount ?? '—'}
                          {log.detail.outboundCount != null
                            ? ` · 出站 ${log.detail.outboundCount}`
                            : ''}
                        </dd>
                      </div>
                    )}
                  </dl>
                </section>

                {/* 诊断元数据 */}
                {diagnosticPairs.length > 0 && (
                  <section className="space-y-2.5 py-4 first:pt-0 last:pb-0">
                    <h3 className="text-[12.5px] font-semibold text-[var(--foreground)]">
                      结构化诊断元数据
                    </h3>
                    <dl className="grid grid-cols-1 gap-x-4 gap-y-2 text-[12px] sm:grid-cols-2">
                      {diagnosticPairs.map((pair) => (
                        <div
                          key={pair.label}
                          className="flex justify-between gap-2 border-b border-[var(--border)]/60 pb-1.5"
                        >
                          <dt className="shrink-0 text-[var(--muted-foreground)]">
                            {pair.label}
                          </dt>
                          <dd className="font-mono-tech break-all text-right text-[var(--foreground)]">
                            {pair.value}
                          </dd>
                        </div>
                      ))}
                    </dl>
                  </section>
                )}

                {/* 脱敏时间线（扁平左轨 + 细线分隔，去内嵌小卡边框） */}
                {timeline.length > 0 && (
                  <section className="space-y-2.5 py-4 first:pt-0 last:pb-0">
                    <h3 className="text-[12.5px] font-semibold text-[var(--foreground)]">
                      执行时间线（{timeline.length} 步）
                    </h3>
                    <ol className="divide-y divide-[var(--border)]/70 border-l-2 border-[var(--border-strong)] pl-3.5">
                      {timeline.map((step, idx) => {
                        const cleanStep = stripForbiddenTokensDeep(
                          step,
                        ) as Record<string, unknown>
                        const stage =
                          typeof cleanStep.stage === 'string'
                            ? cleanStep.stage
                            : typeof cleanStep.event === 'string'
                              ? cleanStep.event
                              : `步骤 #${idx + 1}`
                        const stepTime =
                          typeof cleanStep.at === 'string'
                            ? formatLogTimestampUtc8(cleanStep.at)
                            : typeof cleanStep.time === 'string'
                              ? formatLogTimestampUtc8(cleanStep.time)
                              : ''
                        const stepStatus =
                          typeof cleanStep.status === 'string'
                            ? cleanStep.status
                            : ''
                        const stepElapsed =
                          typeof cleanStep.elapsed_ms === 'number'
                            ? formatLogDurationMs(cleanStep.elapsed_ms)
                            : typeof cleanStep.elapsedMs === 'number'
                              ? formatLogDurationMs(cleanStep.elapsedMs)
                              : ''
                        const stepMessage =
                          typeof cleanStep.message === 'string'
                            ? cleanStep.message
                            : typeof cleanStep.detail === 'string'
                              ? cleanStep.detail
                              : ''

                        return (
                          <li
                            key={`tl-${idx}`}
                            className="py-2 text-[12px] first:pt-0.5 last:pb-0.5"
                          >
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="font-mono-tech font-medium text-[var(--foreground)]">
                                  {stage}
                                </span>
                                {stepStatus && (
                                  <Badge variant="neutral">{stepStatus}</Badge>
                                )}
                                {stepElapsed && (
                                  <span className="font-mono-tech text-[11px] text-[var(--muted-foreground)]">
                                    {stepElapsed}
                                  </span>
                                )}
                              </div>
                              {stepTime && (
                                <span className="font-mono-tech text-[11px] text-[var(--subtle-foreground)]">
                                  {stepTime}
                                </span>
                              )}
                            </div>
                            {stepMessage && (
                              <p className="mt-1 break-words text-[12px] text-[var(--muted-foreground)]">
                                {stepMessage}
                              </p>
                            )}
                          </li>
                        )
                      })}
                    </ol>
                  </section>
                )}

                {/* 受控私图预览（仅同源白名单地址，保留缩略图自身边界） */}
                {safeImageUrls.length > 0 && (
                  <section className="space-y-2.5 py-4 first:pt-0 last:pb-0">
                    <div className="flex items-center justify-between gap-2">
                      <h3 className="text-[12.5px] font-semibold text-[var(--foreground)]">
                        受控私有图片预览（{safeImageUrls.length}）
                      </h3>
                      <span className="text-[11px] text-[var(--muted-foreground)]">
                        仅展示经同源白名单校验的私图地址
                      </span>
                    </div>
                    <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-3">
                      {safeImageUrls.map((url, idx) => (
                        <div
                          key={url}
                          className="overflow-hidden rounded-lg border border-[var(--border)] bg-[var(--canvas)]"
                        >
                          <PrivateMediaImage
                            src={url}
                            kind="thumbnail"
                            lazy={false}
                            alt={`日志受控预览图 #${idx + 1}`}
                            className="aspect-square w-full"
                            imgClassName="object-cover"
                          />
                        </div>
                      ))}
                    </div>
                  </section>
                )}

                {/* 脱敏原始 JSON（保留代码块边界） */}
                <section className="space-y-2.5 py-4 first:pt-0 last:pb-0">
                  <h3 className="text-[12.5px] font-semibold text-[var(--foreground)]">
                    脱敏结构化载荷（JSON）
                  </h3>
                  <pre className="console-scroll max-h-60 overflow-auto rounded-lg border border-[var(--border)] bg-[var(--canvas)] p-3 font-mono-tech text-[11.5px] leading-relaxed text-[var(--foreground)]">
                    {sanitizedRawJson}
                  </pre>
                </section>
              </div>
            </div>

            {/* 清爽抽屉底栏：收口「复制脱敏 JSON」与「查看原图片任务」主次动作 */}
            <footer className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] bg-[var(--popover)] px-5 py-3 pb-[calc(0.75rem+env(safe-area-inset-bottom,0px))]">
              <Button
                variant="outline"
                size="sm"
                onClick={() => void handleCopyJson()}
              >
                {copiedJson ? (
                  <Check
                    className="size-3.5 text-[var(--status-normal)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                ) : (
                  <Copy className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                )}
                <span>{copiedJson ? '已复制脱敏 JSON' : '复制脱敏 JSON'}</span>
              </Button>

              {correlation?.ok && (
                <Button
                  variant="primary"
                  size="sm"
                  onClick={() =>
                    onOpenImageTask(correlation.taskId, {
                      ...(correlation.expectedChannel
                        ? { expectedChannel: correlation.expectedChannel }
                        : {}),
                      ...(correlation.expectedCallerKind
                        ? { expectedCallerKind: correlation.expectedCallerKind }
                        : {}),
                    })
                  }
                >
                  <ExternalLink
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>查看原图片任务</span>
                </Button>
              )}
            </footer>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

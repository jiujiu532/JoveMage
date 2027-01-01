import type { BadgeProps } from '@/components/ui/badge'
import {
  ConsoleServiceError,
  type ModelCatalogLineItem,
  type MonitorCallRecord,
  type MonitorDashboardLine,
  type MonitorDashboardLineKey,
  type MonitorLineId,
  type MonitorReasonCode,
  type MonitorStageEvent,
  type MonitorStageName,
  type MonitorStageSpan,
  type MonitorStageSpanStatus,
  type MonitorStageStatus,
} from '@/contracts/console'

export type MonitorLineFilterValue =
  | 'all'
  | MonitorDashboardLineKey
  | 'unassigned'

export type MonitorQuickStatusFilterValue =
  | 'all'
  | 'active'
  | 'success'
  | 'rate_limited'
  | 'failed'
  | 'slow'

export type MonitorWorkspaceMode = 'realtime' | 'exceptions' | 'events'

export type MonitorTrendMetric = 'rpm' | 'active' | 'p95'

export interface CanonicalLineMeta {
  readonly key: MonitorDashboardLineKey
  readonly channelId: 'chatgpt' | 'vivify' | 'igly'
  readonly lineId: MonitorLineId
  readonly label: string
}

/** 固定四条规范执行线路（ChatGPT Web / Codex、Vivify、igly），展示顺序恒定。 */
export const CANONICAL_MONITOR_LINES: readonly CanonicalLineMeta[] = [
  {
    key: 'chatgpt:web',
    channelId: 'chatgpt',
    lineId: 'web',
    label: 'ChatGPT · Web',
  },
  {
    key: 'chatgpt:codex',
    channelId: 'chatgpt',
    lineId: 'codex',
    label: 'ChatGPT · Codex',
  },
  {
    key: 'vivify:vivify',
    channelId: 'vivify',
    lineId: 'vivify',
    label: 'Vivify',
  },
  {
    key: 'igly:igly',
    channelId: 'igly',
    lineId: 'igly',
    label: 'igly',
  },
] as const

export const DEFAULT_SLOW_THRESHOLD_MS = 15_000
export const VERY_SLOW_THRESHOLD_MS = 120_000
export const MAX_STAGE_EVENTS_PER_CALL = 16

export function formatInt(value: number | null | undefined): string {
  if (typeof value !== 'number' || !Number.isFinite(value)) {
    return '—'
  }
  return Math.trunc(value).toLocaleString('zh-CN')
}

/**
 * 综合搜索匹配：按不区分大小写子串匹配模型名称、Trace ID 与 Call ID（仅局部筛选，不改全局指标）。
 */
export function matchesMonitorSearch(
  record: {
    model?: string | null
    traceId?: string | null
    callId?: string | null
  },
  keyword: string,
): boolean {
  const normalized = keyword.trim().toLowerCase()
  if (!normalized) return true
  const model = record.model?.toLowerCase() ?? ''
  const traceId = record.traceId?.toLowerCase() ?? ''
  const callId = record.callId?.toLowerCase() ?? ''
  return (
    model.includes(normalized) ||
    traceId.includes(normalized) ||
    callId.includes(normalized)
  )
}

/** 展示短 Call ID（前 8 位），缺失时返回破折号。 */
export function shortCallId(callId: string | null | undefined): string {
  const trimmed = callId?.trim() ?? ''
  if (!trimmed) return '—'
  return trimmed.slice(0, 8)
}

/**
 * 格式化耗时：仅有效非负数字才格式化，缺失/null/undefined 一律返回 `—`，绝不伪报 `0 ms`。
 */
export function formatDurationMs(ms: number | null | undefined): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms) || ms < 0) {
    return '—'
  }
  if (ms < 1_000) {
    return `${Math.round(ms)} ms`
  }
  if (ms < 60_000) {
    return `${(ms / 1_000).toFixed(ms < 10_000 ? 2 : 1)} s`
  }
  const totalSeconds = ms / 1_000
  let mins = Math.floor(totalSeconds / 60)
  let remainSecs = totalSeconds - mins * 60
  if (remainSecs >= 59.95) {
    mins += 1
    remainSecs = 0
  }
  return `${mins}m ${remainSecs.toFixed(1)}s`
}

/** 紧凑 P95 耗时格式化（用于 KPI 与线路卡），显式标注近似 `≈` 或溢出 `> 下界`。 */
export function formatApproxP95Label(opts: {
  p95DurationMs: number | null | undefined
  p95Approx?: boolean
  p95LowerMs?: number | null
  p95Overflow?: boolean
  durationSampleCount: number
}): string {
  if (opts.durationSampleCount <= 0) {
    return '—'
  }
  if (opts.p95Overflow) {
    const lower = opts.p95LowerMs ?? opts.p95DurationMs
    return lower !== null && lower !== undefined
      ? `> ${formatDurationMs(lower)}`
      : '—'
  }
  if (
    typeof opts.p95DurationMs !== 'number' ||
    !Number.isFinite(opts.p95DurationMs)
  ) {
    return '—'
  }
  const formatted = formatDurationMs(opts.p95DurationMs)
  return opts.p95Approx ? `≈ ${formatted}` : formatted
}

/** 生成直方图 P95 的区段披露说明（供 Tooltip 展示）。 */
export function formatP95TooltipDetail(opts: {
  p95DurationMs: number | null | undefined
  p95Approx?: boolean
  p95LowerMs?: number | null
  p95Overflow?: boolean
  p95Degraded?: boolean
  durationSampleCount: number
}): string | null {
  if (opts.durationSampleCount <= 0) {
    return '当前 60 秒窗口暂无有效耗时样本。'
  }
  const parts: string[] = []
  if (opts.p95Overflow) {
    const lower = opts.p95LowerMs ?? opts.p95DurationMs
    parts.push(
      `滚动 P95 超出直方图最高常规桶，下界为 > ${formatDurationMs(lower)}`,
    )
  } else if (opts.p95Approx) {
    if (
      typeof opts.p95LowerMs === 'number' &&
      typeof opts.p95DurationMs === 'number'
    ) {
      parts.push(
        `直方图桶上界近似值，真实 P95 落在 [${formatDurationMs(opts.p95LowerMs)}, ${formatDurationMs(opts.p95DurationMs)}]`,
      )
    } else {
      parts.push('滚动 P95 为 256 桶对数直方图近似上界')
    }
  } else {
    parts.push('基于近期窗口已完成样本的精确 P95')
  }
  parts.push(`有效样本 ${formatInt(opts.durationSampleCount)} 条`)
  if (opts.p95Degraded) {
    parts.push('提示：直方图计数已饱和，当前分位近似精度已降级')
  }
  return parts.join('；')
}

/**
 * 格式化成功率：`null`（空窗口或无样本）必须显示 `—`，绝不回退 `100%` 或 `0%`。
 */
export function formatSuccessRate(
  rate: number | null | undefined,
  digits = 2,
): string {
  if (typeof rate !== 'number' || !Number.isFinite(rate)) {
    return '—'
  }
  return `${rate.toFixed(digits)}%`
}

/** 提取适合界面展示的 UTC+8 `HH:mm:ss` 时间片段。 */
export function formatMonitorTime(ts: string | null | undefined): string {
  const trimmed = ts?.trim() ?? ''
  if (!trimmed) return '—'
  if (/^\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}/.test(trimmed)) {
    return trimmed.split(/\s+/).at(-1)?.slice(0, 8) ?? trimmed
  }
  const parsed = Date.parse(trimmed)
  if (!Number.isNaN(parsed)) {
    return new Date(parsed + 8 * 60 * 60 * 1000).toISOString().slice(11, 19)
  }
  return trimmed
}

/** 将 UTC Unix 秒转换为 UTC+8 `HH:mm:ss`。 */
export function formatUnixUtc8Time(unixSec: number): string {
  if (!Number.isFinite(unixSec) || unixSec <= 0) return '—'
  return new Date((unixSec + 8 * 60 * 60) * 1000).toISOString().slice(11, 19)
}

export function formatChannelName(channelId?: string | null): string {
  const normalized = channelId?.trim().toLowerCase() ?? ''
  switch (normalized) {
    case 'chatgpt':
      return 'ChatGPT'
    case 'vivify':
      return 'Vivify'
    case 'igly':
      return 'igly'
    case '':
      return '未知'
    default:
      return channelId!.trim()
  }
}

/**
 * 严格按服务端权威 `lineId` 解析线路键：
 * 缺失 `lineId` 时一律归入 `'unassigned'`（未分线），绝不根据模型名或仅凭 `channelId` 猜测线路。
 */
export function resolveMonitorLineKey(record: {
  lineId?: MonitorLineId | string | null
  channelId?: string | null
}): MonitorDashboardLineKey | 'unassigned' {
  const line = record.lineId?.trim().toLowerCase() ?? ''
  switch (line) {
    case 'web':
      return 'chatgpt:web'
    case 'codex':
      return 'chatgpt:codex'
    case 'vivify':
      return 'vivify:vivify'
    case 'igly':
      return 'igly:igly'
    default:
      return 'unassigned'
  }
}

export function formatLineLabel(
  lineKey: MonitorLineFilterValue | string,
): string {
  switch (lineKey) {
    case 'chatgpt:web':
      return 'ChatGPT · Web'
    case 'chatgpt:codex':
      return 'ChatGPT · Codex'
    case 'vivify:vivify':
      return 'Vivify'
    case 'igly:igly':
      return 'igly'
    case 'unassigned':
      return '未分线'
    case 'all':
      return '全部线路'
    default:
      return '未分线'
  }
}

export function formatRecordLineLabel(record: {
  lineId?: MonitorLineId | string | null
  channelId?: string | null
}): string {
  return formatLineLabel(resolveMonitorLineKey(record))
}

export function formatOperationLabel(operation?: string | null): string {
  const normalized = operation?.trim().toLowerCase() ?? ''
  switch (normalized) {
    case 'generate':
    case 'generations':
    case 'image_generate':
      return '文生图'
    case 'edit':
    case 'edits':
    case 'image_edit':
      return '参考图编辑'
    case 'diagnostic':
    case 'diagnostics':
    case 'debug':
      return '单图诊断'
    case '':
      return '未知'
    default:
      return operation!.trim()
  }
}

/** 五阶段规范中文名：缺失或未知阶段明确返回「未知」，绝不推算阶段。 */
export function formatStageLabel(
  stage?: MonitorStageName | string | null,
): string {
  switch (stage) {
    case 'ingress':
      return '请求进入'
    case 'account_select':
      return '账号选择'
    case 'proxy_resolve':
      return '代理解析'
    case 'upstream_execute':
      return '上游执行'
    case 'result_save':
      return '结果保存'
    default:
      return '未知'
  }
}

export function getStageStatusBadgeMeta(
  status?: MonitorStageSpanStatus | MonitorStageStatus | null,
): {
  label: string
  variant: NonNullable<BadgeProps['variant']>
} {
  switch (status) {
    case 'started':
      return { label: '执行中', variant: 'info' }
    case 'ok':
      return { label: '完成', variant: 'normal' }
    case 'failed':
      return { label: '失败', variant: 'abnormal' }
    case 'skipped':
      return { label: '跳过', variant: 'neutral' }
    default:
      return { label: '未知', variant: 'neutral' }
  }
}

export function getHttpStatusBadgeMeta(
  status?: number | null,
  reasonCode?: MonitorReasonCode,
): {
  label: string
  variant: NonNullable<BadgeProps['variant']>
} {
  if (typeof status !== 'number' || !Number.isFinite(status) || status <= 0) {
    return { label: '未知', variant: 'neutral' }
  }
  if (status >= 200 && status < 300) {
    return { label: `${status} 成功`, variant: 'normal' }
  }
  if (status === 429) {
    return { label: '429 限流', variant: 'limited' }
  }
  if (status >= 300 && status < 400) {
    return { label: String(status), variant: 'info' }
  }
  if (reasonCode === 'timeout') {
    return { label: `${status} 超时`, variant: 'abnormal' }
  }
  return { label: `${status} 失败`, variant: 'abnormal' }
}

/**
 * 提取记录的当前/末阶段展示名：仅使用服务端真实返回的 `currentStage` 或 `stages` 末条，绝不推算。
 */
export function resolveRecordStageLabel(record: MonitorCallRecord): string {
  if (record.currentStage) {
    return formatStageLabel(record.currentStage)
  }
  if (record.stages && record.stages.length > 0) {
    const lastStage = record.stages[record.stages.length - 1]
    if (lastStage) {
      return formatStageLabel(lastStage.stage)
    }
  }
  return '未知'
}

/**
 * 慢请求严格守卫：仅有效耗时达到阈值才认定为慢请求，绝不将快失败混入慢请求。
 */
export function isRecordSlow(
  record: MonitorCallRecord,
  slowThresholdMs: number,
): boolean {
  const threshold =
    Number.isFinite(slowThresholdMs) && slowThresholdMs > 0
      ? slowThresholdMs
      : DEFAULT_SLOW_THRESHOLD_MS
  if (record.active) {
    return (
      typeof record.elapsedMs === 'number' &&
      Number.isFinite(record.elapsedMs) &&
      record.elapsedMs >= threshold
    )
  }
  return (
    typeof record.durationMs === 'number' &&
    Number.isFinite(record.durationMs) &&
    record.durationMs >= threshold
  )
}

export function filterTrueSlowCalls(
  records: readonly MonitorCallRecord[],
  slowThresholdMs: number,
): MonitorCallRecord[] {
  return records.filter((item) => isRecordSlow(item, slowThresholdMs))
}

/** 异常请求判定：HTTP 429 与其余 ≥400（慢请求 200 绝不归为异常）。 */
export function isRecordException(record: MonitorCallRecord): boolean {
  return (
    !record.active &&
    typeof record.status === 'number' &&
    Number.isFinite(record.status) &&
    record.status >= 400
  )
}

export function matchesLineFilter(
  record: { lineId?: MonitorLineId | string | null; channelId?: string | null },
  lineFilter: MonitorLineFilterValue,
): boolean {
  if (lineFilter === 'all') return true
  return resolveMonitorLineKey(record) === lineFilter
}

export function matchesRecordStatusFilter(
  record: MonitorCallRecord,
  statusFilter: MonitorQuickStatusFilterValue,
  slowThresholdMs: number,
): boolean {
  switch (statusFilter) {
    case 'all':
      return true
    case 'active':
      return Boolean(record.active)
    case 'success':
      return (
        !record.active &&
        typeof record.status === 'number' &&
        record.status >= 200 &&
        record.status < 300
      )
    case 'rate_limited':
      return !record.active && record.status === 429
    case 'failed':
      return (
        !record.active &&
        typeof record.status === 'number' &&
        record.status >= 400 &&
        record.status !== 429
      )
    case 'slow':
      return isRecordSlow(record, slowThresholdMs)
  }
}

export function matchesEventStatusFilter(
  ev: MonitorStageEvent,
  statusFilter: MonitorQuickStatusFilterValue,
  slowThresholdMs: number,
  rateLimitedCallIds?: ReadonlySet<string>,
): boolean {
  switch (statusFilter) {
    case 'all':
      return true
    case 'active':
      return ev.status === 'started'
    case 'success':
      return ev.status === 'ok'
    case 'failed':
      return ev.status === 'failed'
    case 'rate_limited':
      return Boolean(rateLimitedCallIds?.has(ev.callId))
    case 'slow':
      return (
        typeof ev.elapsedMs === 'number' &&
        Number.isFinite(ev.elapsedMs) &&
        ev.elapsedMs >= slowThresholdMs
      )
  }
}

/** 归一化为固定顺序的四条规范线路，缺省线路补零（不编造成功率或耗时）。 */
export function normalizeDashboardLines(
  lines?: readonly MonitorDashboardLine[] | null,
): MonitorDashboardLine[] {
  const byKey = new Map<MonitorDashboardLineKey, MonitorDashboardLine>()
  if (lines) {
    for (const line of lines) {
      byKey.set(line.key, line)
    }
  }
  return CANONICAL_MONITOR_LINES.map((meta) => {
    const found = byKey.get(meta.key)
    if (found) {
      return {
        ...found,
        label: meta.label,
      }
    }
    return {
      key: meta.key,
      channelId: meta.channelId,
      lineId: meta.lineId,
      label: meta.label,
      active: 0,
      assigned: 0,
      completed: 0,
      success: 0,
      failed: 0,
      rateLimited: 0,
      timeout: 0,
      unknown: 0,
      exceptions: 0,
      successRate: null,
      avgDurationMs: null,
      p95DurationMs: null,
      p95Approx: true,
      p95LowerMs: null,
      p95Overflow: false,
      p95Degraded: false,
      durationSampleCount: 0,
    }
  })
}

export function formatCatalogLineStatus(
  item: ModelCatalogLineItem | undefined,
  catalogError: string | null,
  catalogAvailable: boolean,
): {
  label: string | null
  tone: 'ok' | 'neutral' | 'warn' | 'disabled'
  detail: string | null
} {
  if (!catalogAvailable) {
    return { label: null, tone: 'neutral', detail: null }
  }
  if (item) {
    const accountInfo = `可用账号 ${formatInt(item.availableAccounts)} / 配置 ${formatInt(item.configuredAccounts)}`
    switch (item.status) {
      case 'ready':
        return { label: '就绪', tone: 'ok', detail: accountInfo }
      case 'unconfigured':
        return { label: '未配置账号', tone: 'neutral', detail: accountInfo }
      case 'unavailable':
        return { label: '暂无可用账号', tone: 'warn', detail: accountInfo }
      case 'disabled':
        return { label: '已禁用', tone: 'disabled', detail: '线路已在配置中停用' }
    }
  }
  if (catalogError) {
    return {
      label: '目录未同步',
      tone: 'neutral',
      detail: catalogError,
    }
  }
  return { label: null, tone: 'neutral', detail: null }
}

/**
 * 旧服务端未提供 `stage_breakdown` 时的客户端降级计算（严格对齐 Go `BuildStageSpans` 口径）：
 * - 仅按真实已采事件发射顺序配对 `started` → `ok/failed/skipped`，使用累计差值 `endElapsedMs - startElapsedMs`；
 * - 仅在途请求的尾部未闭合 `started` 标为 `inProgress`，用 `record.elapsedMs - startElapsedMs` 算截至快照耗时；
 * - 缺失前序 `started`、错序、耗时回退、未闭合非尾段一律 `durationMs = null`（耗时未知），绝不伪造阶段或耗时；
 * - 幂等重放短链只渲染真实采集到的阶段。
 */
export function computeStageBreakdownFallback(record: MonitorCallRecord): {
  spans: MonitorStageSpan[]
  possiblyTruncated: boolean
} {
  const events = record.stages ?? []
  if (events.length === 0) {
    return { spans: [], possiblyTruncated: false }
  }

  const spans: MonitorStageSpan[] = []
  const openByStage = new Map<MonitorStageName, number>()
  const possiblyTruncated = events.length >= MAX_STAGE_EVENTS_PER_CALL

  for (const ev of events) {
    const stage = ev.stage
    const status = ev.status

    if (status === 'started') {
      const prevIdx = openByStage.get(stage)
      if (prevIdx !== undefined) {
        const prev = spans[prevIdx]
        if (prev) {
          prev.status = 'unknown'
          prev.durationMs = null
          prev.inProgress = false
        }
        openByStage.delete(stage)
      }
      const nextSpan: MonitorStageSpan = {
        stage,
        status: 'started',
        startedAt: ev.at,
        ...(typeof ev.elapsedMs === 'number'
          ? { startElapsedMs: ev.elapsedMs }
          : {}),
        durationMs: null,
        inProgress: false,
        truncated: false,
      }
      const idx = spans.length
      spans.push(nextSpan)
      openByStage.set(stage, idx)
    } else if (
      status === 'ok' ||
      status === 'failed' ||
      status === 'skipped'
    ) {
      const openIdx = openByStage.get(stage)
      if (openIdx !== undefined) {
        openByStage.delete(stage)
        const target = spans[openIdx]
        if (target) {
          target.status = status
          target.endedAt = ev.at
          if (typeof ev.elapsedMs === 'number') {
            target.endElapsedMs = ev.elapsedMs
          }
          if (
            typeof target.startElapsedMs === 'number' &&
            typeof target.endElapsedMs === 'number' &&
            target.endElapsedMs >= target.startElapsedMs
          ) {
            target.durationMs = target.endElapsedMs - target.startElapsedMs
          } else {
            target.durationMs = null
          }
        }
      } else {
        spans.push({
          stage,
          status,
          endedAt: ev.at,
          ...(typeof ev.elapsedMs === 'number'
            ? { endElapsedMs: ev.elapsedMs }
            : {}),
          durationMs: null,
          inProgress: false,
          truncated: false,
        })
      }
    } else {
      spans.push({
        stage,
        status: 'unknown',
        endedAt: ev.at,
        ...(typeof ev.elapsedMs === 'number'
          ? { endElapsedMs: ev.elapsedMs }
          : {}),
        durationMs: null,
        inProgress: false,
        truncated: false,
      })
    }
  }

  const tailIdx = spans.length - 1
  for (const [, idx] of openByStage.entries()) {
    const target = spans[idx]
    if (!target) continue
    if (record.active && idx === tailIdx) {
      target.inProgress = true
      if (
        typeof record.elapsedMs === 'number' &&
        typeof target.startElapsedMs === 'number' &&
        record.elapsedMs >= target.startElapsedMs
      ) {
        target.endElapsedMs = record.elapsedMs
        target.durationMs = record.elapsedMs - target.startElapsedMs
      } else {
        target.durationMs = null
      }
    } else {
      target.status = 'unknown'
      target.durationMs = null
      target.inProgress = false
    }
  }

  return { spans, possiblyTruncated }
}

export function isMonitorNotFoundError(err: unknown): boolean {
  if (!(err instanceof ConsoleServiceError)) return false
  return err.status === 404 || err.code === 'not_found'
}

export function escapeAttrSelector(value: string): string {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') {
    return CSS.escape(value)
  }
  return value.replace(/["\\]/g, '\\$&')
}

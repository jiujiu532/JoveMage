import {
  ConsoleServiceError,
  type MonitorCallRecord,
  type MonitorRealtimeQuery,
  type MonitorStageName,
  type MonitorStageStatus,
} from '@/contracts/console'
import type { BadgeProps } from '@/components/ui/badge'

export type MonitorChannelFilterValue = 'all' | 'chatgpt' | 'vivify' | 'igly'

export type MonitorStatusFilterValue =
  | 'all'
  | '200'
  | '400'
  | '429'
  | '500'
  | '502'
  | '503'
  | 'unknown'

export interface MonitorFilterState {
  channel: MonitorChannelFilterValue
  status: MonitorStatusFilterValue
  model: string
  traceId: string
}

export const INITIAL_MONITOR_FILTERS: MonitorFilterState = {
  channel: 'all',
  status: 'all',
  model: '',
  traceId: '',
}

export const DEFAULT_SLOW_THRESHOLD_MS = 15_000
export const VERY_SLOW_THRESHOLD_MS = 120_000

/**
 * 构造真实查询参数：未选渠道/状态或空文本一律省略，绝不发送 `channel=all` 或 `status=all`。
 */
export function buildMonitorQuery(
  filters: MonitorFilterState,
): MonitorRealtimeQuery {
  const query: MonitorRealtimeQuery = {}
  if (filters.channel !== 'all') {
    query.channel = filters.channel
  }
  if (filters.status !== 'all') {
    query.status = filters.status
  }
  const trimmedModel = filters.model.trim()
  if (trimmedModel.length > 0) {
    query.model = trimmedModel
  }
  const trimmedTraceId = filters.traceId.trim()
  if (trimmedTraceId.length > 0) {
    query.traceId = trimmedTraceId
  }
  return query
}

export function hasActiveMonitorFilters(filters: MonitorFilterState): boolean {
  return (
    filters.channel !== 'all' ||
    filters.status !== 'all' ||
    filters.model.trim().length > 0 ||
    filters.traceId.trim().length > 0
  )
}

export function serializeMonitorFilters(filters: MonitorFilterState): string {
  return JSON.stringify([
    filters.channel,
    filters.status,
    filters.model.trim(),
    filters.traceId.trim(),
  ])
}

/**
 * 综合搜索匹配：同时按不区分大小写子串匹配模型名称、Trace ID 与 Call ID。
 */
export function matchesMonitorSearch(
  record: { model?: string | null; traceId?: string | null; callId?: string | null },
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
 * 格式化端到端耗时：仅有效非负数字才格式化，缺失/null/undefined 一律返回 `—`，绝不伪报 `0 ms`。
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
  const mins = Math.floor(totalSeconds / 60)
  const remainSecs = totalSeconds - mins * 60
  return `${mins}m ${remainSecs.toFixed(1)}s`
}

/**
 * 格式化成功率：`null`（空窗口或无样本）必须显示 `—`，绝不回退 `100%` 或 `0%`。
 */
export function formatSuccessRate(rate: number | null | undefined): string {
  if (typeof rate !== 'number' || !Number.isFinite(rate)) {
    return '—'
  }
  return `${rate.toFixed(1)}%`
}

/** 提取适合表格和状态条展示的 UTC+8 `HH:mm:ss` 时间片段。 */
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

/** 阶段中文展示：缺失或未知阶段明确返回「未知」，绝不推算阶段。 */
export function formatStageLabel(
  stage?: MonitorStageName | string | null,
): string {
  switch (stage) {
    case 'ingress':
      return '入口接收'
    case 'account_select':
      return '账号选择'
    case 'proxy_resolve':
      return '出口解析'
    case 'upstream_execute':
      return '上游执行'
    case 'result_save':
      return '结果保存'
    default:
      return '未知'
  }
}

export function getStageStatusBadgeMeta(status?: MonitorStageStatus | null): {
  label: string
  variant: NonNullable<BadgeProps['variant']>
} {
  switch (status) {
    case 'started':
      return { label: '进行中', variant: 'info' }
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

export function getHttpStatusBadgeMeta(status?: number | null): {
  label: string
  variant: NonNullable<BadgeProps['variant']>
} {
  if (typeof status !== 'number' || !Number.isFinite(status) || status <= 0) {
    return { label: 'unknown', variant: 'neutral' }
  }
  if (status >= 200 && status < 300) {
    return { label: String(status), variant: 'normal' }
  }
  if (status === 429) {
    return { label: '429 限流', variant: 'limited' }
  }
  if (status >= 300 && status < 400) {
    return { label: String(status), variant: 'info' }
  }
  return { label: String(status), variant: 'abnormal' }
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
 * 慢请求严格守卫：仅有效耗时达到阈值才认定为慢请求，绝不将快失败混入慢请求列表。
 */
export function filterTrueSlowCalls(
  records: readonly MonitorCallRecord[],
  slowThresholdMs: number,
): MonitorCallRecord[] {
  const threshold =
    Number.isFinite(slowThresholdMs) && slowThresholdMs > 0
      ? slowThresholdMs
      : DEFAULT_SLOW_THRESHOLD_MS
  return records.filter(
    (item) =>
      typeof item.durationMs === 'number' &&
      Number.isFinite(item.durationMs) &&
      item.durationMs >= threshold,
  )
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

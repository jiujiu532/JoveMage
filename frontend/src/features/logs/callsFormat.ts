import { sanitizeSafeErrorText } from '@/api/schemas'
import type { StatPillItem } from '@/components/console/StatPills'
import {
  ConsoleServiceError,
  type CallFinalStatus,
  type CallIdempotencyOutcome,
  type CallRecordSummary,
  type CallRecordsSummary,
} from '@/contracts/console'
import { isValidCalendarDate } from '@/lib/f4Query'
import { formatUtc8DateTime } from '@/lib/formatters'
import type {
  CallsUrlLine,
  CallsUrlOperation,
  CallsUrlStatus,
} from '@/lib/routes'

export type CallBadgeVariant =
  | 'normal'
  | 'limited'
  | 'abnormal'
  | 'info'
  | 'neutral'
  | 'primary'
  | 'disabled'

export const CALLS_SEARCH_DEBOUNCE_MS = 200

export const CALLS_OPERATION_OPTIONS: ReadonlyArray<{
  readonly value: 'all' | CallsUrlOperation
  readonly label: string
}> = [
  { value: 'all', label: '全部操作' },
  { value: 'image', label: '全部图片' },
  { value: 'generate', label: '文生图' },
  { value: 'edit', label: '图生图' },
  { value: 'models', label: '模型列表' },
]

export const CALLS_CHANNEL_OPTIONS: ReadonlyArray<{
  readonly value: 'all' | 'chatgpt' | 'vivify' | 'igly'
  readonly label: string
}> = [
  { value: 'all', label: '全部渠道' },
  { value: 'chatgpt', label: 'ChatGPT' },
  { value: 'vivify', label: 'Vivify' },
  { value: 'igly', label: 'igly' },
]

export const CALLS_LINE_OPTIONS: ReadonlyArray<{
  readonly value: 'all' | CallsUrlLine
  readonly label: string
}> = [
  { value: 'all', label: '全部线路' },
  { value: 'web', label: 'ChatGPT Web' },
  { value: 'codex', label: 'ChatGPT Codex' },
  { value: 'vivify', label: 'Vivify' },
  { value: 'igly', label: 'igly' },
]

/**
 * 根据已选渠道过滤可用线路选项（避免选择与当前渠道冲突的线路导致 URL 白名单静默丢弃）。
 */
export function getCallsLineOptionsForChannel(
  channel: 'all' | 'chatgpt' | 'vivify' | 'igly',
): ReadonlyArray<{
  readonly value: 'all' | CallsUrlLine
  readonly label: string
}> {
  if (channel === 'all') return CALLS_LINE_OPTIONS
  if (channel === 'chatgpt') {
    return CALLS_LINE_OPTIONS.filter(
      (opt) => opt.value === 'all' || opt.value === 'web' || opt.value === 'codex',
    )
  }
  return CALLS_LINE_OPTIONS.filter(
    (opt) => opt.value === 'all' || opt.value === channel,
  )
}

/**
 * 判断线路值在指定渠道下是否有效（供渠道切换联动复位线路筛选）。
 */
export function isCallsLineAllowedForChannel(
  channel: 'all' | 'chatgpt' | 'vivify' | 'igly',
  line: 'all' | CallsUrlLine,
): boolean {
  if (line === 'all' || channel === 'all') return true
  if (channel === 'chatgpt') {
    return (
      line === 'web' ||
      line === 'codex' ||
      line === 'chatgpt_web' ||
      line === 'chatgpt_codex'
    )
  }
  return line === channel
}

export const CALLS_STATUS_OPTIONS: ReadonlyArray<{
  readonly value: 'all' | CallsUrlStatus
  readonly label: string
}> = [
  { value: 'all', label: '全部状态' },
  { value: 'succeeded', label: '成功' },
  { value: 'partial', label: '部分成功' },
  { value: 'pending_verification', label: '待核验' },
  { value: 'rate_limited', label: '限流' },
  { value: 'failed', label: '失败' },
  { value: 'cancelled', label: '已取消' },
  { value: 'unknown', label: '未知' },
]

export const CALLS_HTTP_STATUS_OPTIONS: ReadonlyArray<{
  readonly value: string
  readonly label: string
}> = [
  { value: 'all', label: '全部 HTTP' },
  { value: '200', label: 'HTTP 200' },
  { value: '400', label: 'HTTP 400' },
  { value: '401', label: 'HTTP 401' },
  { value: '403', label: 'HTTP 403' },
  { value: '404', label: 'HTTP 404' },
  { value: '409', label: 'HTTP 409' },
  { value: '429', label: 'HTTP 429' },
  { value: '500', label: 'HTTP 500' },
  { value: '502', label: 'HTTP 502' },
  { value: '503', label: 'HTTP 503' },
  { value: '504', label: 'HTTP 504' },
  { value: '0', label: '无回包 (0)' },
]

export const CALLS_SLOW_THRESHOLD_OPTIONS: ReadonlyArray<{
  readonly value: string
  readonly label: string
}> = [
  { value: 'all', label: '全部耗时' },
  { value: '1000', label: '慢请求 ≥1s' },
  { value: '3000', label: '慢请求 ≥3s' },
  { value: '10000', label: '慢请求 ≥10s' },
  { value: '30000', label: '慢请求 ≥30s' },
  { value: '60000', label: '慢请求 ≥60s' },
]

export function formatCallTimeUtc8(ms?: number | null): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms) || ms <= 0) return '—'
  return formatUtc8DateTime(new Date(ms).toISOString(), {
    includeSeconds: true,
  })
}

export function formatCallDurationMs(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) {
    return '—'
  }
  if (ms < 1000) return `${Math.round(ms)} ms`
  if (ms < 10_000) return `${(ms / 1000).toFixed(2)} s`
  return `${(ms / 1000).toFixed(1)} s`
}

export function formatCallOperationLabel(op: string | undefined): string {
  switch ((op ?? '').trim().toLowerCase()) {
    case 'models':
      return '模型列表'
    case 'generate':
      return '文生图'
    case 'edit':
      return '图生图'
    case 'image':
      return '全部图片'
    default:
      return op?.trim() || '—'
  }
}

export function formatCallChannelLabel(channelId: string | undefined): string {
  switch ((channelId ?? '').trim().toLowerCase()) {
    case 'chatgpt':
      return 'ChatGPT'
    case 'vivify':
      return 'Vivify'
    case 'igly':
      return 'igly'
    default:
      return channelId?.trim() || ''
  }
}

export function formatCallLineLabel(lineId: string | undefined): string {
  switch ((lineId ?? '').trim().toLowerCase()) {
    case 'web':
    case 'chatgpt_web':
      return 'Web'
    case 'codex':
    case 'chatgpt_codex':
      return 'Codex'
    case 'vivify':
      return 'Vivify'
    case 'igly':
      return 'igly'
    default:
      return lineId?.trim() || ''
  }
}

export function formatCallChannelLineDisplay(
  channelId: string | undefined,
  lineId: string | undefined,
): string {
  const ch = formatCallChannelLabel(channelId)
  const line = formatCallLineLabel(lineId)
  if (!ch && !line) return '—'
  if (ch && line && ch.toLowerCase() !== line.toLowerCase()) {
    return `${ch} · ${line}`
  }
  return ch || line
}

export function formatCallFinalStatusMeta(
  status: CallFinalStatus | string | undefined,
): { label: string; variant: CallBadgeVariant } {
  switch ((status ?? '').trim().toLowerCase()) {
    case 'succeeded':
      return { label: '成功', variant: 'normal' }
    case 'partial':
      return { label: '部分成功', variant: 'info' }
    case 'pending_verification':
      return { label: '待核验', variant: 'limited' }
    case 'rate_limited':
      return { label: '限流', variant: 'limited' }
    case 'failed':
      return { label: '失败', variant: 'abnormal' }
    case 'cancelled':
      return { label: '已取消', variant: 'disabled' }
    case 'unknown':
    default:
      return { label: '未知', variant: 'neutral' }
  }
}

export function formatCallHttpStatusMeta(httpStatus: number): {
  label: string
  variant: CallBadgeVariant
} {
  if (!Number.isFinite(httpStatus) || httpStatus <= 0) {
    return { label: '无回包', variant: 'abnormal' }
  }
  if (httpStatus >= 200 && httpStatus < 300) {
    return { label: `${httpStatus}`, variant: 'normal' }
  }
  if (httpStatus === 429) {
    return { label: '429', variant: 'limited' }
  }
  if (httpStatus >= 400 && httpStatus < 500) {
    return { label: `${httpStatus}`, variant: 'limited' }
  }
  if (httpStatus >= 500) {
    return { label: `${httpStatus}`, variant: 'abnormal' }
  }
  return { label: `${httpStatus}`, variant: 'neutral' }
}

/**
 * 判断首次 HTTP 回包与图片最终执行结果是否出现异步恢复分叉：
 * 例如首次 HTTP 超时/断连（504/502/408/0）或返回失败，但后台恢复后图片最终成功/部分成功。
 */
export function hasHttpVsFinalOutcomeDivergence(
  call: Pick<CallRecordSummary, 'httpStatus' | 'finalStatus' | 'taskFinalStatus'>,
): boolean {
  const httpOk = call.httpStatus >= 200 && call.httpStatus < 300
  const finalOk =
    call.finalStatus === 'succeeded' || call.finalStatus === 'partial'
  if (!httpOk && finalOk) return true
  if (httpOk && call.finalStatus === 'pending_verification') return true
  if (httpOk && call.finalStatus === 'failed') return true
  return false
}

export function formatCallIdempotencyLabel(
  outcome: CallIdempotencyOutcome | string | undefined,
): string {
  switch ((outcome ?? '').trim().toLowerCase()) {
    case 'created':
      return '首次创建'
    case 'replayed':
      return '幂等重放（未重复出图）'
    case 'conflict':
      return '幂等键冲突'
    case 'in_progress':
      return '同键执行中'
    case 'pending_verification':
      return '待核验锁定'
    case 'none':
    default:
      return '未携带幂等键'
  }
}

export function formatCallStageLabel(stage: string | undefined): string {
  switch ((stage ?? '').trim().toLowerCase()) {
    case 'ingress':
      return '入口接收'
    case 'account_select':
      return '账号选取'
    case 'proxy_resolve':
      return '出口代理'
    case 'upstream_execute':
      return '上游执行'
    case 'result_save':
      return '结果保存'
    default:
      return stage?.trim() || '未知阶段'
  }
}

export function formatCallSubStageLabel(subStage: string | undefined): string {
  const key = (subStage ?? '').trim().toLowerCase()
  const map: Record<string, string> = {
    upload: '参考图上传',
    image_upload: '参考图上传',
    mask_compose: '蒙版合成',
    pow: 'PoW 令牌计算',
    pow_challenge: 'PoW 挑战计算',
    submit: '提交上游生成',
    upstream_submit: '提交上游生成',
    poll: '状态轮询',
    upstream_poll: '状态轮询',
    stream: '流式读取',
    sse_stream: 'SSE 流式读取',
    download: '产物下载',
    image_download: '产物下载',
    token_refresh: '令牌续期',
    session_refresh: '会话刷新',
    connect: '上游建连',
  }
  return map[key] ?? (subStage?.trim() || '上游子事件')
}

export function formatSpanStatusMeta(status: string | undefined): {
  label: string
  variant: CallBadgeVariant
} {
  switch ((status ?? '').trim().toLowerCase()) {
    case 'ok':
    case 'succeeded':
    case 'completed':
      return { label: '完成', variant: 'normal' }
    case 'failed':
    case 'error':
      return { label: '失败', variant: 'abnormal' }
    case 'rate_limited':
      return { label: '限流', variant: 'limited' }
    case 'in_progress':
    case 'started':
    case 'running':
      return { label: '进行中', variant: 'info' }
    case 'cancelled':
      return { label: '已取消', variant: 'disabled' }
    case 'skipped':
      return { label: '已跳过', variant: 'neutral' }
    default:
      return { label: status?.trim() || '已记录', variant: 'neutral' }
  }
}

export function formatCallSettlementLabel(
  status: string | undefined,
): { label: string; variant: CallBadgeVariant } {
  switch ((status ?? '').trim().toLowerCase()) {
    case 'settled':
      return { label: '已结算', variant: 'normal' }
    case 'pending_settlement':
    case 'pending':
      return { label: '待结算', variant: 'limited' }
    case 'not_settled':
      return { label: '未结算', variant: 'neutral' }
    case 'not_succeeded':
    case 'unsettled':
      return { label: '未扣费（未成功）', variant: 'neutral' }
    case 'conflict':
      return { label: '计量冲突', variant: 'abnormal' }
    default:
      return { label: status?.trim() || '未知', variant: 'disabled' }
  }
}

export function formatCallSourceLabel(source: string | undefined): string {
  switch ((source ?? '').trim().toLowerCase()) {
    case 'v1_capture':
    case 'call_record':
    case 'captured':
      return '实时请求采集'
    case 'legacy_task':
      return '历史执行账本（无原始 HTTP 入口快照）'
    case 'admin_diagnostic':
      return '管理员单图检测执行记录'
    default:
      return source?.trim() || '实时请求采集'
  }
}

export function dateRangeToUtc8Ms(
  startDate: string,
  endDate: string,
): { startMs?: number; endMs?: number } {
  const cleanStart = startDate.trim()
  const cleanEnd = endDate.trim()
  const out: { startMs?: number; endMs?: number } = {}

  if (cleanStart && isValidCalendarDate(cleanStart)) {
    const parsed = Date.parse(`${cleanStart}T00:00:00+08:00`)
    if (Number.isFinite(parsed) && parsed >= 0) {
      out.startMs = parsed
    }
  }
  if (cleanEnd && isValidCalendarDate(cleanEnd)) {
    const parsed = Date.parse(`${cleanEnd}T23:59:59.999+08:00`)
    if (Number.isFinite(parsed) && parsed >= 0) {
      out.endMs = parsed
    }
  }
  if (
    out.startMs !== undefined &&
    out.endMs !== undefined &&
    out.startMs > out.endMs
  ) {
    return {}
  }
  return out
}

export function utc8DayStartMs(dateStr: string): number | null {
  const clean = dateStr.trim()
  if (!isValidCalendarDate(clean)) return null
  const parsed = Date.parse(`${clean}T00:00:00+08:00`)
  return Number.isFinite(parsed) && parsed > 0 ? parsed : null
}

export function buildCallsStatPills(
  summary: CallRecordsSummary | undefined,
): StatPillItem[] {
  return [
    {
      id: 'total',
      label: '总计',
      value: summary ? summary.total : '—',
      tone: 'primary',
    },
    {
      id: 'succeeded',
      label: '成功',
      value: summary ? summary.succeeded : '—',
      tone: 'ok',
    },
    {
      id: 'partial',
      label: '部分成功',
      value: summary ? summary.partial : '—',
      tone: 'info',
    },
    {
      id: 'pending_verification',
      label: '待核验',
      value: summary ? summary.pendingVerification : '—',
      tone: 'warn',
    },
    {
      id: 'rate_limited',
      label: '限流',
      value: summary ? summary.rateLimited : '—',
      tone: 'warn',
    },
    {
      id: 'failed',
      label: '失败',
      value: summary ? summary.failed : '—',
      tone: 'err',
    },
  ]
}

export function resolveSafeCallsErrorMessage(
  err: unknown,
  fallback = '读取调用日志失败，请稍后重试。',
): string {
  if (err instanceof ConsoleServiceError) {
    if (err.kind === 'maintenance' || err.status === 503) {
      return (
        sanitizeSafeErrorText(err.message) ??
        '调用日志存储暂不可用或系统处于维护状态，请稍后重试。'
      )
    }
    return sanitizeSafeErrorText(err.message) ?? fallback
  }
  if (err instanceof Error) {
    return sanitizeSafeErrorText(err.message) ?? fallback
  }
  return fallback
}

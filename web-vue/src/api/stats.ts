import { ref } from 'vue'
import apiClient from './client'
import { onForcedSessionCleanup } from '@/composables/useUnsavedGuard'
import {
  DEFAULT_CHANNELS,
  setChannelsFromApi,
  type ChannelDescriptor,
} from '@/config/channels'
import type {
  AccountPoolSummary,
  AdminStats,
  AdminStatsTrend,
  ChannelAccountSummary,
  ChannelQuota,
} from '@/types/api'

type RawRecord = Record<string, any>

type ChannelsPayload = {
  channels?: ChannelDescriptor[]
}

export interface AccountsSummaryState {
  loading: boolean
  asOf: string
  summary: AccountPoolSummary | null
  error: boolean
  errorMessage: string
}

const accountsSummaryState = ref<AccountsSummaryState>({
  loading: false,
  asOf: '',
  summary: null,
  error: false,
  errorMessage: '',
})

type CoalescedSummaryFlight = {
  seq: number
  promise: Promise<AccountPoolSummary>
}

let inflightSummaryFlight: CoalescedSummaryFlight | null = null
let summaryStateGeneration = 0
let latestSummaryRequestSeq = 0

export function useAccountsSummaryState() {
  return accountsSummaryState
}

export function resetAccountsSummaryState() {
  summaryStateGeneration += 1
  latestSummaryRequestSeq += 1
  inflightSummaryFlight = null
  accountsSummaryState.value = {
    loading: false,
    asOf: '',
    summary: null,
    error: false,
    errorMessage: '',
  }
}

// 订阅强制会话失效（登出、改密或 401）：立即清空模块级号池汇总快照与在途请求承诺
onForcedSessionCleanup(() => {
  inflightSummaryFlight = null
  resetAccountsSummaryState()
})

type ChannelUsagePayload = {
  items?: RawRecord[]
  total?: number
  generation?: number
}

type LogsPagePayload = {
  items?: RawRecord[]
  total?: number
  stats?: {
    total?: number
    success?: number
    failed?: number
    limited?: number
  }
}

type BucketSpec = {
  labels: string[]
  startMs: number
  endMs: number
  stepMs: number
  count: number
  startDateText: string
}

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

function formatDateYmd(date: Date): string {
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`
}

function buildBucketSpec(timeRange: string): BucketSpec {
  const now = new Date()
  if (timeRange === '7d' || timeRange === '30d') {
    const days = timeRange === '30d' ? 30 : 7
    const stepMs = 86400 * 1000
    const endDayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime()
    const startMs = endDayStart - (days - 1) * stepMs
    const labels: string[] = []
    for (let i = 0; i < days; i += 1) {
      const d = new Date(startMs + i * stepMs)
      labels.push(`${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`)
    }
    return {
      labels,
      startMs,
      endMs: endDayStart + stepMs,
      stepMs,
      count: days,
      startDateText: formatDateYmd(new Date(startMs)),
    }
  }

  // 默认 24h：按整点划分为 24 个小时桶
  const count = 24
  const stepMs = 3600 * 1000
  const currentHourStart = new Date(
    now.getFullYear(),
    now.getMonth(),
    now.getDate(),
    now.getHours(),
    0,
    0,
    0,
  ).getTime()
  const startMs = currentHourStart - (count - 1) * stepMs
  const labels: string[] = []
  for (let i = 0; i < count; i += 1) {
    const d = new Date(startMs + i * stepMs)
    labels.push(`${pad2(d.getHours())}:00`)
  }
  return {
    labels,
    startMs,
    endMs: currentHourStart + stepMs,
    stepMs,
    count,
    startDateText: formatDateYmd(new Date(startMs)),
  }
}

function parseTimestampMs(value: unknown): number {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return value > 1e12 ? value : value * 1000
  }
  const raw = String(value || '').trim()
  if (!raw) return 0
  if (/^\d+(\.\d+)?$/.test(raw)) {
    const num = Number(raw)
    if (Number.isFinite(num)) return num > 1e12 ? num : num * 1000
  }
  const normalized = raw.includes(' ') && !raw.includes('T') ? raw.replace(' ', 'T') : raw
  const parsed = Date.parse(normalized)
  return Number.isNaN(parsed) ? 0 : parsed
}

function classifyOutcome(rawStatus: unknown, errorCode?: unknown): 'success' | 'limited' | 'failed' {
  const status = String(rawStatus || '').trim().toLowerCase()
  const code = String(errorCode || '').trim().toLowerCase()
  if (
    status === 'limited'
    || status === 'rate_limited'
    || status === '429'
    || status.includes('rate_limit')
    || status.includes('quota')
    || status.includes('cooldown')
    || status.includes('throttl')
    || code === '429'
    || code.includes('rate_limit')
    || code.includes('quota')
  ) {
    return 'limited'
  }
  if (['success', 'ok', 'done', 'completed', 'succeeded', '200'].includes(status)) {
    return 'success'
  }
  return 'failed'
}

function toNonNegativeInt(value: unknown): number {
  const num = Number(value)
  if (!Number.isFinite(num) || num < 0) return 0
  return Math.trunc(num)
}

function normalizeAccountPoolSummary(raw: unknown): AccountPoolSummary {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    throw new Error('账号汇总响应格式无效')
  }
  const obj = raw as RawRecord
  if (typeof obj.total !== 'number' || !Number.isFinite(obj.total) || !obj.by_status || typeof obj.by_status !== 'object') {
    throw new Error('账号汇总响应缺少有效统计字段')
  }
  const byStatusRaw = obj.by_status as RawRecord
  const byChannelRaw = obj.by_channel && typeof obj.by_channel === 'object' ? obj.by_channel as Record<string, RawRecord> : {}
  const byChannel: Record<string, ChannelAccountSummary> = {}
  for (const [channelId, entry] of Object.entries(byChannelRaw)) {
    if (!entry || typeof entry !== 'object') continue
    const meter: 'quota' | 'credits' = entry.meter === 'credits' ? 'credits' : 'quota'
    const entryStatus = entry.by_status && typeof entry.by_status === 'object' ? entry.by_status as RawRecord : {}
    byChannel[channelId] = {
      channel_id: String(entry.channel_id || channelId),
      meter,
      total: toNonNegativeInt(entry.total),
      by_status: {
        normal: toNonNegativeInt(entryStatus.normal),
        limited: toNonNegativeInt(entryStatus.limited),
        abnormal: toNonNegativeInt(entryStatus.abnormal),
        disabled: toNonNegativeInt(entryStatus.disabled),
      },
      ...(meter === 'quota'
        ? {
            quota_total: toNonNegativeInt(entry.quota_total),
            unlimited_quota_count: toNonNegativeInt(entry.unlimited_quota_count),
          }
        : {
            credits_total: toNonNegativeInt(entry.credits_total),
          }),
      unknown_quota_count: toNonNegativeInt(entry.unknown_quota_count),
    }
  }
  return {
    as_of: String(obj.as_of || '').trim(),
    total: toNonNegativeInt(obj.total),
    by_status: {
      normal: toNonNegativeInt(byStatusRaw.normal),
      limited: toNonNegativeInt(byStatusRaw.limited),
      abnormal: toNonNegativeInt(byStatusRaw.abnormal),
      disabled: toNonNegativeInt(byStatusRaw.disabled),
    },
    by_channel: byChannel,
    total_quota: toNonNegativeInt(obj.total_quota),
    total_credits: toNonNegativeInt(obj.total_credits),
    unlimited_quota_count: toNonNegativeInt(obj.unlimited_quota_count),
    unknown_quota_count: toNonNegativeInt(obj.unknown_quota_count),
  }
}

export function extractAccountsSummaryErrorMessage(error: unknown): string {
  const fallback = '账号汇总读取失败，请检查数据库连接或服务状态后重试'
  if (!error) return fallback
  const errObj = error as RawRecord
  const responseData = errObj?.response?.data
  const detail = responseData?.detail ?? errObj?.detail
  let rawMessage = ''
  if (typeof detail === 'string') {
    rawMessage = detail
  } else if (detail && typeof detail === 'object') {
    rawMessage = String(detail.error || detail.message || '').trim()
  } else if (error instanceof Error) {
    rawMessage = String(error.message || '').trim()
  } else if (typeof error === 'string') {
    rawMessage = error.trim()
  }
  if (!rawMessage) return fallback
  // 避免透传敏感连接串或底层堆栈
  if (/(postgres|mysql|sqlite|password=|:\/\/[^/\s]+:[^@\s]+@)/i.test(rawMessage)) {
    return fallback
  }
  return rawMessage.slice(0, 180)
}

function fetchAccountsSummaryCoalesced(
  forceFresh = false,
  trackStateSeq = true,
): CoalescedSummaryFlight {
  if (!forceFresh && inflightSummaryFlight) {
    return inflightSummaryFlight
  }
  const requestGen = summaryStateGeneration
  const mySeq = trackStateSeq ? ++latestSummaryRequestSeq : latestSummaryRequestSeq
  const promise = apiClient
    .get<never, AccountPoolSummary>('/api/accounts/summary')
    .then((payload) => normalizeAccountPoolSummary(payload))
    .finally(() => {
      if (inflightSummaryFlight?.promise === promise) {
        inflightSummaryFlight = null
      }
    })
  const flight: CoalescedSummaryFlight = { seq: mySeq, promise }
  if (trackStateSeq && requestGen === summaryStateGeneration) {
    inflightSummaryFlight = flight
  }
  return flight
}

/**
 * 纯 Go 管理端概览聚合：
 * 通过 Promise.allSettled 并行读取已挂载的
 * /api/channels、/api/accounts/summary、/api/channel-usage、/api/logs 聚合 AdminStats。
 * 账号统计严格以 /api/accounts/summary 为唯一事实源；读取失败时显式标记 accounts_summary_error，
 * 绝不回退分页推算或静默伪造 0。
 */
export const statsApi = {
  async accountsSummary(): Promise<AccountPoolSummary> {
    return fetchAccountsSummaryCoalesced(true, false).promise
  },

  async refreshAccountsSummary(): Promise<AccountsSummaryState> {
    const requestGen = summaryStateGeneration
    const flight = fetchAccountsSummaryCoalesced(true, true)
    const mySeq = flight.seq
    if (mySeq === latestSummaryRequestSeq && requestGen === summaryStateGeneration) {
      accountsSummaryState.value = {
        ...accountsSummaryState.value,
        loading: true,
      }
    }
    try {
      const summary = await flight.promise
      if (mySeq !== latestSummaryRequestSeq || requestGen !== summaryStateGeneration) {
        return accountsSummaryState.value
      }
      accountsSummaryState.value = {
        loading: false,
        asOf: summary.as_of,
        summary,
        error: false,
        errorMessage: '',
      }
    } catch (error) {
      if (mySeq !== latestSummaryRequestSeq || requestGen !== summaryStateGeneration) {
        return accountsSummaryState.value
      }
      accountsSummaryState.value = {
        loading: false,
        asOf: '',
        summary: null,
        error: true,
        errorMessage: extractAccountsSummaryErrorMessage(error),
      }
    }
    return accountsSummaryState.value
  },

  async overview(timeRange: string = '24h'): Promise<AdminStats> {
    const requestGen = summaryStateGeneration
    const spec = buildBucketSpec(timeRange)
    const fromUnixSec = Math.floor(spec.startMs / 1000)
    const summaryFlight = fetchAccountsSummaryCoalesced(false, true)
    const summarySeq = summaryFlight.seq

    const [channelsResult, summaryResult, usageResult, logsResult] = await Promise.allSettled([
      apiClient.get<never, ChannelsPayload>('/api/channels'),
      summaryFlight.promise,
      apiClient.get<never, ChannelUsagePayload>('/api/channel-usage', {
        params: { from: fromUnixSec, limit: 1000 },
      }),
      apiClient.get<never, LogsPagePayload>('/api/logs', {
        params: { type: 'call', start_date: spec.startDateText, limit: 200 },
      }),
    ])

    const liveChannels: ChannelDescriptor[] =
      channelsResult.status === 'fulfilled' && Array.isArray(channelsResult.value?.channels)
        ? setChannelsFromApi(channelsResult.value.channels)
        : DEFAULT_CHANNELS.map((item) => ({ ...item }))

    const channelQuotas: Record<string, ChannelQuota> = {}
    let totalAccounts = 0
    let activeAccounts = 0
    let limitedAccounts = 0
    let abnormalAccounts = 0
    let disabledAccounts = 0
    let totalQuota = 0
    let totalCredits = 0
    let unlimitedQuotaCount = 0
    let unknownQuotaCount = 0
    let accountsAsOf = ''
    let accountsSummaryError = false
    let accountsSummaryErrorMessage = ''
    let byChannel: Record<string, ChannelAccountSummary> | undefined

    if (summaryResult.status === 'fulfilled') {
      const summary = summaryResult.value
      if (summarySeq === latestSummaryRequestSeq && requestGen === summaryStateGeneration) {
        accountsSummaryState.value = {
          loading: false,
          asOf: summary.as_of,
          summary,
          error: false,
          errorMessage: '',
        }
      }
      accountsAsOf = summary.as_of
      byChannel = summary.by_channel
      totalAccounts = summary.total
      activeAccounts = summary.by_status.normal
      limitedAccounts = summary.by_status.limited
      abnormalAccounts = summary.by_status.abnormal
      disabledAccounts = summary.by_status.disabled
      totalQuota = summary.total_quota
      totalCredits = summary.total_credits
      unlimitedQuotaCount = summary.unlimited_quota_count
      unknownQuotaCount = summary.unknown_quota_count

      for (const ch of liveChannels) {
        const chSum = summary.by_channel[ch.id]
        if (chSum) {
          channelQuotas[ch.id] = chSum.meter === 'credits'
            ? { value: toNonNegativeInt(chSum.credits_total), meter: 'credits' }
            : {
                value: toNonNegativeInt(chSum.quota_total),
                meter: 'quota',
                unlimited: toNonNegativeInt(chSum.unlimited_quota_count),
              }
        } else {
          channelQuotas[ch.id] = {
            value: 0,
            meter: ch.meter_kind === 'credits' ? 'credits' : 'quota',
          }
        }
      }
    } else {
      accountsSummaryError = true
      accountsSummaryErrorMessage = extractAccountsSummaryErrorMessage(summaryResult.reason)
      if (summarySeq === latestSummaryRequestSeq && requestGen === summaryStateGeneration) {
        accountsSummaryState.value = {
          loading: false,
          asOf: '',
          summary: null,
          error: true,
          errorMessage: accountsSummaryErrorMessage,
        }
      }
    }

    const totalRequests = Array.from({ length: spec.count }, () => 0)
    const successRequests = Array.from({ length: spec.count }, () => 0)
    const failedRequests = Array.from({ length: spec.count }, () => 0)
    const rateLimitedRequests = Array.from({ length: spec.count }, () => 0)
    const modelRequests: Record<string, number[]> = {}
    const modelElapsedSum: Record<string, number[]> = {}
    const modelElapsedCount: Record<string, number[]> = {}
    const recentFailures: NonNullable<AdminStats['recent_failures']> = []
    let successCount = 0
    let failedCount = 0

    const ensureModelBuckets = (model: string) => {
      if (!modelRequests[model]) {
        modelRequests[model] = Array.from({ length: spec.count }, () => 0)
        modelElapsedSum[model] = Array.from({ length: spec.count }, () => 0)
        modelElapsedCount[model] = Array.from({ length: spec.count }, () => 0)
      }
    }

    const recordSample = (params: {
      tsMs: number
      outcome: 'success' | 'limited' | 'failed'
      model?: string
      elapsedMs?: number
    }) => {
      if (!params.tsMs || params.tsMs < spec.startMs || params.tsMs >= spec.endMs) return
      const idx = Math.min(
        spec.count - 1,
        Math.max(0, Math.floor((params.tsMs - spec.startMs) / spec.stepMs)),
      )
      totalRequests[idx] += 1
      if (params.outcome === 'success') {
        successRequests[idx] += 1
        successCount += 1
      } else if (params.outcome === 'limited') {
        rateLimitedRequests[idx] += 1
        failedCount += 1
      } else {
        failedRequests[idx] += 1
        failedCount += 1
      }

      const model = String(params.model || '').trim()
      if (model) {
        ensureModelBuckets(model)
        modelRequests[model][idx] += 1
        const elapsed = Number(params.elapsedMs)
        if (Number.isFinite(elapsed) && elapsed > 0) {
          modelElapsedSum[model][idx] += elapsed
          modelElapsedCount[model][idx] += 1
        }
      }
    }

    const seenTraces = new Set<string>()

    if (logsResult.status === 'fulfilled' && Array.isArray(logsResult.value?.items)) {
      for (const raw of logsResult.value.items) {
        if (!raw || typeof raw !== 'object') continue
        if (raw.type && String(raw.type) !== 'call') continue
        const detail = raw.detail && typeof raw.detail === 'object' ? raw.detail as RawRecord : {}
        const traceId = String(detail.trace_id || detail.conversation_id || raw.id || '').trim()
        if (traceId) seenTraces.add(traceId)

        const tsMs = parseTimestampMs(raw.time || detail.created_at || detail.ts)
        const outcome = classifyOutcome(detail.status ?? detail.status_code, detail.error_code || detail.failure_code)
        const perfTotal = detail.perf && typeof detail.perf === 'object'
          ? Number((detail.perf as RawRecord).total_ms || (detail.perf as RawRecord).elapsed_ms || 0)
          : 0
        const elapsedMs = Number(detail.elapsed_ms || detail.duration_ms || perfTotal || 0)

        recordSample({
          tsMs,
          outcome,
          model: String(detail.model || '').trim(),
          elapsedMs,
        })

        if (outcome !== 'success' && recentFailures.length < 10) {
          recentFailures.push({
            id: String(raw.id || ''),
            time: String(raw.time || ''),
            summary: String(raw.summary || ''),
            endpoint: String(detail.endpoint || ''),
            error_code: String(detail.error_code || detail.status_code || ''),
            stage: String(detail.stage || ''),
            reason: String(detail.reason || detail.error || ''),
            conversation_id: String(detail.conversation_id || detail.trace_id || ''),
          })
        }
      }
    }

    if (usageResult.status === 'fulfilled' && Array.isArray(usageResult.value?.items)) {
      for (const entry of usageResult.value.items) {
        if (!entry || typeof entry !== 'object') continue
        const traceId = String(entry.trace_id || '').trim()
        if (traceId && seenTraces.has(traceId)) continue
        if (traceId) seenTraces.add(traceId)

        const tsMs = parseTimestampMs(entry.ts ?? entry.time ?? entry.created_at)
        const outcome = classifyOutcome(entry.result ?? entry.status, entry.note)
        const elapsedMs = Number(entry.elapsed_ms || 0)

        recordSample({
          tsMs,
          outcome,
          model: String(entry.model || '').trim(),
          elapsedMs,
        })
      }
    }

    const modelTotalTimes: Record<string, number[]> = {}
    for (const [model, sums] of Object.entries(modelElapsedSum)) {
      const counts = modelElapsedCount[model] || []
      modelTotalTimes[model] = sums.map((sum, idx) => {
        const cnt = counts[idx] || 0
        return cnt > 0 ? Math.round(sum / cnt) : 0
      })
    }

    const trend: AdminStatsTrend = {
      labels: spec.labels,
      total_requests: totalRequests,
      success_requests: successRequests,
      failed_requests: failedRequests,
      rate_limited_requests: rateLimitedRequests,
      model_requests: modelRequests,
      model_ttfb_times: {},
      model_total_times: modelTotalTimes,
    }

    const failedAccounts = abnormalAccounts + disabledAccounts
    const idleAccounts = Math.max(totalAccounts - activeAccounts - limitedAccounts - failedAccounts, 0)

    return {
      total_accounts: totalAccounts,
      active_accounts: activeAccounts,
      abnormal_accounts: abnormalAccounts,
      disabled_accounts: disabledAccounts,
      failed_accounts: failedAccounts,
      rate_limited_accounts: limitedAccounts,
      idle_accounts: idleAccounts,
      total_quota: totalQuota,
      total_credits: totalCredits,
      unlimited_quota_count: unlimitedQuotaCount,
      unknown_quota_count: unknownQuotaCount,
      channel_quotas: channelQuotas,
      accounts_as_of: accountsAsOf || undefined,
      accounts_summary_error: accountsSummaryError,
      accounts_summary_error_message: accountsSummaryErrorMessage || undefined,
      by_channel: byChannel,
      success_count: successCount,
      failed_count: failedCount,
      recent_failures: recentFailures,
      trend,
    }
  },
}

import apiClient from './client'
import { resolveBackendAccountId } from './accounts'
import type { ChannelDescriptor } from '@/config/channels'

/**
 * GET /api/channels 响应。
 * 字段与后端 internal/channels/registry.go 对齐；
 * 仅返回保留的三渠道（chatgpt / vivify / igly）。
 */
export type ChannelsListResponse = {
  channels: ChannelDescriptor[]
}

/**
 * 账号行为档案（基于已挂载的 GET /api/channel-usage 按 account_id 聚合）。
 */
export type AccountUsageToday = {
  calls: number
  success: number
  failed: number
  /** 0-1 */
  success_rate: number
  credits: number
  quota: number
}

export type AccountUsageRecentItem = {
  ts?: number
  trace_id?: string
  channel?: string
  account_id?: string
  action?: string
  model?: string
  cost?: { credits?: number; quota?: number; kind?: string }
  result?: string
  upstream_id?: string
  elapsed_ms?: number
  attempt_seq?: number
  note?: string
}

export type AccountUsageFailureReason = {
  reason: string
  count: number
}

export type AccountUsageProfile = {
  account_id: string
  today: AccountUsageToday
  failure_reasons: AccountUsageFailureReason[]
  recent: AccountUsageRecentItem[]
}

type ChannelUsageQueryResponse = {
  items?: AccountUsageRecentItem[]
  total?: number
  limit?: number
  offset?: number
}

function parseEntryUnixSeconds(raw: unknown): number {
  if (typeof raw === 'number' && Number.isFinite(raw)) {
    return raw > 1e12 ? Math.floor(raw / 1000) : Math.floor(raw)
  }
  const text = String(raw || '').trim()
  if (!text) return 0
  if (/^\d+(\.\d+)?$/.test(text)) {
    const num = Number(text)
    if (Number.isFinite(num)) return num > 1e12 ? Math.floor(num / 1000) : Math.floor(num)
  }
  const parsed = Date.parse(text.includes(' ') && !text.includes('T') ? text.replace(' ', 'T') : text)
  return Number.isNaN(parsed) ? 0 : Math.floor(parsed / 1000)
}

function isSuccessOutcome(result: unknown): boolean {
  const lower = String(result || '').trim().toLowerCase()
  return ['success', 'ok', 'done', 'completed', 'succeeded'].includes(lower)
}

function aggregateAccountProfileFromUsage(
  accountId: string,
  items: AccountUsageRecentItem[],
): AccountUsageProfile {
  const now = new Date()
  const todayStartSec = Math.floor(new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime() / 1000)

  const ordered = [...items].sort((a, b) => parseEntryUnixSeconds(b.ts) - parseEntryUnixSeconds(a.ts))
  let todayCalls = 0
  let todaySuccess = 0
  let todayFailed = 0
  let todayCredits = 0
  let todayQuota = 0
  const failureCounts = new Map<string, number>()

  for (const item of ordered) {
    const tsSec = parseEntryUnixSeconds(item.ts)
    const ok = isSuccessOutcome(item.result)

    if (!ok) {
      const reason = String(item.note || item.result || 'unknown').trim() || 'unknown'
      failureCounts.set(reason, (failureCounts.get(reason) || 0) + 1)
    }

    if (tsSec >= todayStartSec) {
      todayCalls += 1
      if (ok) todaySuccess += 1
      else todayFailed += 1

      const cost = item.cost && typeof item.cost === 'object' ? item.cost : undefined
      const credits = Number(cost?.credits || 0)
      const quota = Number(cost?.quota || 0)
      if (Number.isFinite(credits) && credits > 0) todayCredits += credits
      if (Number.isFinite(quota) && quota > 0) todayQuota += quota
    }
  }

  const failureReasons: AccountUsageFailureReason[] = Array.from(failureCounts.entries())
    .map(([reason, count]) => ({ reason, count }))
    .sort((a, b) => b.count - a.count)

  return {
    account_id: accountId,
    today: {
      calls: todayCalls,
      success: todaySuccess,
      failed: todayFailed,
      success_rate: todayCalls > 0 ? todaySuccess / todayCalls : 0,
      credits: todayCredits,
      quota: todayQuota,
    },
    failure_reasons: failureReasons,
    recent: ordered.slice(0, 50),
  }
}

export const channelsApi = {
  /** 渠道描述符权威列表（管理员 Cookie 会话鉴权） */
  list: () => apiClient.get<never, ChannelsListResponse>('/api/channels'),

  /**
   * 账号行为档案：通过已挂载的 GET /api/channel-usage 按 account_id 过滤并聚合今日调用、成功率、最近流水与失败原因。
   */
  getAccountProfile: async (accountId: string, channel?: string): Promise<AccountUsageProfile> => {
    const rawId = String(accountId || '').trim()
    const targetId = resolveBackendAccountId(rawId)
    const response = await apiClient.get<never, ChannelUsageQueryResponse>('/api/channel-usage', {
      params: {
        account_id: targetId,
        limit: 200,
        ...(channel ? { channel } : {}),
      },
    })
    const items = (Array.isArray(response?.items) ? response.items : []).filter((item) => {
      const itemAccountId = String(item?.account_id || '').trim()
      return !itemAccountId || itemAccountId === targetId || itemAccountId === rawId
    })
    return aggregateAccountProfileFromUsage(targetId || rawId, items)
  },
}

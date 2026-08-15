import type { Account, AccountLane } from '@/api/accounts'
import { proxyReferenceLabel } from '@/api/proxy'
import { channelCredentialType, channelMeterKind, channelShortName, getChannel, resolveAccountChannelId } from '@/config/channels'
import { maskToken } from '@/lib/mask'

export type QuotaKey = 'fast' | 'thinking' | 'pro' | 'image' | 'music' | 'video'
export type AccountStatusFilter = 'all' | 'normal' | 'limited' | 'abnormal' | 'disabled'

export type QuotaLine = {
  used: number
  limit: number
  remaining: number
  limited: boolean
}

type GroupLevel = 'ok' | 'warn' | 'error'
type GroupStatus = 'ok' | 'cooldown' | 'local_full' | 'upstream_hint'

type GroupState = {
  id: 'pro' | 'image' | 'music' | 'video'
  title: string
  quotaKey: QuotaKey
  status: GroupStatus
  level: GroupLevel
  detail: string
}

type GroupEvalContext = {
  item: Account
  line: QuotaLine
  resetHint: string
}

type GroupDefinition = {
  id: GroupState['id']
  title: string
  quotaKey: QuotaKey
  evaluate: (ctx: GroupEvalContext) => GroupState
}

export const quotaOrder: QuotaKey[] = ['fast', 'thinking', 'pro', 'image', 'music', 'video']

const laneOrder: AccountLane[] = ['fast', 'thinking', 'pro']

/* 状态徽标：浅色=饱和实色块；深色降明度压饱和（暗底淡字），不荧光刺眼。
 * 整行另由 rowClass 加状态色 tint，双层可辨。 */
const PILL_TONE_CLASS = {
  success: 'border-transparent font-bold bg-[var(--bauhaus-blue)] text-white dark:bg-[hsl(var(--tone-info-bg))] dark:text-[hsl(var(--tone-info-foreground))] dark:border-[hsl(var(--tone-info-border)/0.5)]',
  warning: 'border-transparent font-bold bg-[var(--bauhaus-yellow)] text-[#221c12] dark:bg-[hsl(var(--tone-warning-bg))] dark:text-[hsl(var(--tone-warning-foreground))] dark:border-[hsl(var(--tone-warning-border)/0.5)]',
  danger: 'border-transparent font-bold bg-[var(--bauhaus-red)] text-white dark:bg-[hsl(var(--tone-error-bg))] dark:text-[hsl(var(--tone-error-foreground))] dark:border-[hsl(var(--tone-error-border)/0.5)]',
  info: 'border-transparent font-bold bg-[var(--bauhaus-blue)] text-white dark:bg-[hsl(var(--tone-info-bg))] dark:text-[hsl(var(--tone-info-foreground))] dark:border-[hsl(var(--tone-info-border)/0.5)]',
  neutral: 'border-transparent font-bold bg-[hsl(var(--muted-foreground)/0.35)] text-[hsl(var(--foreground))] dark:bg-[hsl(var(--muted))] dark:text-[hsl(var(--muted-foreground))]',
} as const

const IMAGE_UNAVAILABLE_HINTS = [
  '不能创建图片',
  '无法生成更多图像',
  '今天无法为您生成更多图像',
  '请明天再来',
  "can't create any",
  'cannot create any',
  "can't seem to create any",
  "image creation isn't available",
  'image creation may not be available',
  'unable to generate more images',
  "can't generate more images",
  'generate more images today',
]

function cleanString(value: unknown): string {
  return String(value || '').trim()
}

function includesHint(input: unknown, hints: string[]): boolean {
  const text = String(input || '').toLowerCase()
  return Boolean(text) && hints.some((hint) => text.includes(hint.toLowerCase()))
}

function normalizeLimit(value: unknown): number {
  const n = Number(value)
  return Number.isFinite(n) ? Math.trunc(n) : -1
}

function normalizeUsed(value: unknown): number {
  const n = Number(value)
  return Number.isFinite(n) ? Math.max(0, Math.trunc(n)) : 0
}

function buildQuotaLine(used: number, limit: number): QuotaLine {
  if (limit < 0) {
    return { used, limit: -1, remaining: -1, limited: false }
  }
  const safeLimit = Math.max(0, limit)
  return {
    used,
    limit: safeLimit,
    remaining: Math.max(0, safeLimit - used),
    limited: true,
  }
}

function formatDateTime(timestampSeconds: number): string {
  const date = new Date(timestampSeconds * 1000)
  if (Number.isNaN(date.getTime())) return '-'
  const yyyy = date.getFullYear()
  const mm = String(date.getMonth() + 1).padStart(2, '0')
  const dd = String(date.getDate()).padStart(2, '0')
  const hh = String(date.getHours()).padStart(2, '0')
  const mi = String(date.getMinutes()).padStart(2, '0')
  return `${yyyy}-${mm}-${dd} ${hh}:${mi}`
}

export function formatAccountDate(timestampSeconds?: number): string {
  const value = Number(timestampSeconds || 0)
  if (!Number.isFinite(value) || value <= 0) return '-'
  return formatDateTime(value)
}

export function formatDuration(seconds: number): string {
  const total = Math.max(0, Math.floor(seconds))
  const hours = Math.floor(total / 3600)
  const minutes = Math.floor((total % 3600) / 60)
  if (hours > 0) return `${hours}h${minutes}m`
  return `${Math.max(1, minutes)}m`
}

function quotaResetHint(item: Account): string {
  const resetInSeconds = Number(item.quota_summary?.reset_in_seconds || 0)
  return resetInSeconds > 0 ? `约 ${formatDuration(resetInSeconds)} 后重置` : ''
}

export function quotaLine(item: Account, key: QuotaKey): QuotaLine {
  const usage = item.daily_usage || { fast: 0, thinking: 0, pro: 0, image: 0, music: 0, video: 0 }
  const limits = item.quota_limits || { enabled: true, fast: -1, thinking: -1, pro: -1, image: -1, music: -1, video: -1 }
  return buildQuotaLine(normalizeUsed(usage[key]), normalizeLimit(limits[key]))
}

const GROUPS: GroupDefinition[] = [
  {
    id: 'pro',
    title: 'Pro',
    quotaKey: 'pro',
    evaluate: ({ item, line, resetHint }) => {
      const cooldownSeconds = Number(item.pro_cooldown_seconds || 0)
      if (cooldownSeconds > 0) {
        return {
          id: 'pro',
          title: 'Pro',
          quotaKey: 'pro',
          status: 'cooldown',
          level: 'warn',
          detail: `Pro：冷却 ${formatDuration(cooldownSeconds)}（到 ${formatDateTime(Number(item.pro_cooldown_until || 0))}）`,
        }
      }
      if (line.limited && line.remaining <= 0) {
        return {
          id: 'pro',
          title: 'Pro',
          quotaKey: 'pro',
          status: 'local_full',
          level: 'error',
          detail: resetHint ? `Pro：本地配额已满，${resetHint}` : 'Pro：本地配额已满',
        }
      }
      return {
        id: 'pro',
        title: 'Pro',
        quotaKey: 'pro',
        status: 'ok',
        level: 'ok',
        detail: 'Pro：正常',
      }
    },
  },
  {
    id: 'image',
    title: '图片',
    quotaKey: 'image',
    evaluate: ({ item, line, resetHint }) => {
      if (line.limited && line.remaining <= 0) {
        return {
          id: 'image',
          title: '图片',
          quotaKey: 'image',
          status: 'local_full',
          level: 'error',
          detail: resetHint ? `图片：本地配额已满，${resetHint}` : '图片：本地配额已满',
        }
      }

      if (item.status_reason_code === 'image_degraded_to_fast' || String(item.last_error_kind || '') === 'media_degraded') {
        return {
          id: 'image',
          title: '图片',
          quotaKey: 'image',
          status: 'upstream_hint',
          level: 'warn',
          detail: '图片：本次请求被降级到 Fast，建议检查登录状态或上游能力',
        }
      }

      if (
        item.status_reason_code === 'image_generation_unavailable' ||
        String(item.last_error_kind || '') === 'media_generation_unavailable' ||
        includesHint(item.status_reason, IMAGE_UNAVAILABLE_HINTS) ||
        includesHint(item.last_error, IMAGE_UNAVAILABLE_HINTS)
      ) {
        const detail = String(item.status_reason || item.last_error || '').trim()
        return {
          id: 'image',
          title: '图片',
          quotaKey: 'image',
          status: 'upstream_hint',
          level: 'warn',
          detail: detail ? `图片：${detail}` : '图片：上游暂时不可用',
        }
      }

      return {
        id: 'image',
        title: '图片',
        quotaKey: 'image',
        status: 'ok',
        level: 'ok',
        detail: '图片：正常',
      }
    },
  },
  {
    id: 'video',
    title: '视频',
    quotaKey: 'video',
    evaluate: ({ item, line, resetHint }) => {
      const cooldownSeconds = Number(item.video_cooldown_seconds || 0)
      if (cooldownSeconds > 0) {
        return {
          id: 'video',
          title: '视频',
          quotaKey: 'video',
          status: 'cooldown',
          level: 'warn',
          detail: `视频：冷却 ${formatDuration(cooldownSeconds)}（到 ${formatDateTime(Number(item.video_cooldown_until || 0))}）`,
        }
      }
      if (line.limited && line.remaining <= 0) {
        return {
          id: 'video',
          title: '视频',
          quotaKey: 'video',
          status: 'local_full',
          level: 'error',
          detail: resetHint ? `视频：本地配额已满，${resetHint}` : '视频：本地配额已满',
        }
      }
      return {
        id: 'video',
        title: '视频',
        quotaKey: 'video',
        status: 'ok',
        level: 'ok',
        detail: '视频：正常',
      }
    },
  },
  {
    id: 'music',
    title: '音乐',
    quotaKey: 'music',
    evaluate: ({ line, resetHint }) => {
      if (line.limited && line.remaining <= 0) {
        return {
          id: 'music',
          title: '音乐',
          quotaKey: 'music',
          status: 'local_full',
          level: 'error',
          detail: resetHint ? `音乐：本地配额已满，${resetHint}` : '音乐：本地配额已满',
        }
      }
      return {
        id: 'music',
        title: '音乐',
        quotaKey: 'music',
        status: 'ok',
        level: 'ok',
        detail: '音乐：正常',
      }
    },
  },
]

function getGroupStates(item: Account): GroupState[] {
  const resetHint = quotaResetHint(item)
  return GROUPS.map((group) => group.evaluate({ item, line: quotaLine(item, group.quotaKey), resetHint }))
}

function laneBackoffDetailLines(item: Account): string[] {
  const summary = item.lane_backoff_summary
  if (!summary?.active || !Array.isArray(summary.items)) return []
  return summary.items.map((entry) => {
    const lane = String(entry.lane || '').trim()
    const waitSeconds = Number(entry.wait_seconds || 0)
    const untilLocal = String(entry.until_local || '').trim()
    const reason = String(entry.reason || '').trim()
    const base = lane
      ? `${lane}：临时避让 ${formatDuration(waitSeconds)}`
      : `临时避让 ${formatDuration(waitSeconds)}`
    const withUntil = untilLocal ? `${base}（到 ${untilLocal}）` : base
    return reason ? `${withUntil}；原因：${reason}` : withUntil
  })
}

function getStateByQuotaKey(states: GroupState[], key: QuotaKey): GroupState | null {
  return states.find((state) => state.quotaKey === key) || null
}

export function quotaIssueDetailLines(item: Account): string[] {
  return [
    ...laneBackoffDetailLines(item),
    ...getGroupStates(item)
    .filter((state) => state.status !== 'ok')
    .map((state) => state.detail),
  ]
}

/** 读账号本地余额（积分渠道）；对齐后端 read_credits_balance。无法解析返回 null */
function accountCreditsBalance(item: Account): number | null {
  const credits = item.credits
  const candidates: unknown[] = [
    credits?.available,
    credits?.total != null && credits?.used != null ? credits.total - credits.used : undefined,
    credits?.total,
    item.quota,
  ]
  for (const value of candidates) {
    if (value === undefined || value === null || value === '') continue
    const num = Number(value)
    if (Number.isFinite(num)) return Math.max(0, Math.trunc(num))
  }
  return null
}

/** 积分渠道余额不足最便宜一档（vivify=6 等，min_cost 由后端透出）→ 视为「限流」 */
function accountCreditsInsufficient(item: Account): boolean {
  if (!accountUsesCreditsMeter(item)) return false
  const channelId = resolveAccountChannelId(item.source_type)
  const minCost = getChannel(channelId)?.min_cost
  if (minCost == null || !Number.isFinite(minCost)) return false
  const balance = accountCreditsBalance(item)
  if (balance == null) return false
  return balance < minCost
}

export function statusText(item: Account): string {
  const reasonCode = String(item.status_reason_code || '').toLowerCase()
  const errorKind = String(item.last_error_kind || '').toLowerCase()
  const laneBackoffLanes = Array.isArray(item.lane_backoff_summary?.lanes)
    ? item.lane_backoff_summary.lanes.filter(Boolean)
    : []

  if (!item.enabled || item.status === 'disabled') return '已禁用'
  if (item.status === 'incomplete') return '不完整'
  if (
    item.status === 'invalid' ||
    reasonCode === 'snlm0e_refresh_failed' ||
    reasonCode === 'account_invalid' ||
    reasonCode === 'parse_failure' ||
    reasonCode === 'upstream_error' ||
    errorKind === 'auth_invalid' ||
    errorKind === 'parse_failure' ||
    errorKind === 'upstream_error'
  ) return '异常'
  if (reasonCode === 'lane_backoff' || laneBackoffLanes.length > 0) {
    if (laneBackoffLanes.length === 1) return `${laneBackoffLanes[0]} 避让`
    if (laneBackoffLanes.length > 1) return '多路避让'
    return '临时避让'
  }
  if (
    reasonCode === 'pro_cooldown' ||
    reasonCode === 'video_cooldown' ||
    reasonCode === 'image_generation_unavailable' ||
    reasonCode === 'image_degraded_to_fast' ||
    reasonCode === 'lane_degraded' ||
    reasonCode === 'text_pending' ||
    errorKind === 'quota_exhausted' ||
    errorKind === 'media_pending' ||
    errorKind === 'media_generation_unavailable' ||
    errorKind === 'media_degraded' ||
    errorKind === 'lane_degraded' ||
    errorKind === 'text_pending'
  ) return '限流'
  // 积分渠道余额不足最便宜一档（连最便宜的图都出不了）→ 视同限流
  if (accountCreditsInsufficient(item)) return '限流'
  return '正常'
}

export function statusCategory(item: Account): Exclude<AccountStatusFilter, 'all'> {
  const text = statusText(item)
  if (text === '已禁用') return 'disabled'
  if (text === '正常') return 'normal'
  if (text === '限流' || text.includes('避让')) return 'limited'
  return 'abnormal'
}

export function statusClass(item: Account): string {
  const text = statusText(item)
  if (text === '正常') return PILL_TONE_CLASS.success
  if (text === '限流' || text.includes('避让')) return PILL_TONE_CLASS.warning
  if (text === '异常') return PILL_TONE_CLASS.danger
  if (text === '不完整') return PILL_TONE_CLASS.info
  return PILL_TONE_CLASS.neutral
}

export function statusReason(item: Account): string {
  const explicitReason = String(item.status_reason || '').trim()
  if (explicitReason) return explicitReason

  if (String(item.last_error_kind || '').toLowerCase() === 'auth_invalid') {
    return '登录态失效'
  }

  const issueLines = quotaIssueDetailLines(item)
  if (issueLines.length > 0) return issueLines.join('；')

  const lastError = String(item.last_error || '').trim()
  if (lastError) return lastError
  if (!item.enabled || item.status === 'disabled') return '账号已禁用'
  if (item.status === 'incomplete') return '配置不完整，请检查 access token、账号类型或代理'
  if (item.status === 'invalid') return '账号鉴权异常'
  return '账号正常可用'
}

export function statusRawError(item: Account): string {
  const raw = String(item.last_error || '').trim()
  if (!raw) return ''
  const human = String(item.status_reason || '').trim()
  return raw === human ? '' : raw
}

/* 整行状态染色：异常泛淡红、限流泛淡黄、禁用泛灰，深浅色下都能一眼扫出状态。
 * 用 tone-* 令牌（深色自动适配暗底），左侧另配状态色条（见账号表 CSS）。 */
export function rowClass(item: Account): string {
  const category = statusCategory(item)
  if (category === 'disabled') return 'bg-[hsl(var(--muted-foreground)/0.10)]'
  if (category === 'abnormal') return 'bg-[hsl(var(--tone-error-bg)/0.55)]'
  if (category === 'limited') return 'bg-[hsl(var(--tone-warning-bg)/0.6)]'
  if (!item.access_token && !item.cookie) return 'bg-[hsl(var(--muted-foreground)/0.08)]'
  return ''
}

export function quotaLabel(key: QuotaKey): string {
  if (key === 'fast') return '文本 fast'
  if (key === 'thinking') return '文本 thinking'
  if (key === 'pro') return '文本 pro'
  if (key === 'image') return '图片'
  if (key === 'music') return '音乐'
  return '视频'
}

export function quotaLineText(line: QuotaLine): string {
  if (line.limit < 0 || !line.limited) return `${line.used}/∞`
  return `${line.used}/${line.limit}`
}

function isLowRemaining(line: QuotaLine): boolean {
  if (line.limit < 0 || !line.limited || line.remaining <= 0) return false
  const threshold = Math.max(1, Math.min(3, Math.floor(line.limit * 0.1)))
  return line.remaining <= threshold
}

export function quotaLineClass(item: Account, key: QuotaKey, line?: QuotaLine): string {
  const target = line || quotaLine(item, key)
  const state = getStateByQuotaKey(getGroupStates(item), key)

  if (state?.level === 'error') return PILL_TONE_CLASS.danger
  if (state?.level === 'warn' && !(target.limited && target.remaining <= 0)) return PILL_TONE_CLASS.warning
  if (target.limit < 0 || !target.limited) return PILL_TONE_CLASS.neutral
  if (target.remaining <= 0) return PILL_TONE_CLASS.danger
  if (isLowRemaining(target)) return PILL_TONE_CLASS.warning
  return PILL_TONE_CLASS.success
}

export function quotaSummaryClass(item: Account): string {
  if (item.lane_backoff_summary?.active) return PILL_TONE_CLASS.warning

  const proEnabled = Array.isArray(item.lanes) && item.lanes.includes('pro')
  if (!proEnabled) return PILL_TONE_CLASS.neutral

  const proState = getStateByQuotaKey(getGroupStates(item), 'pro')
  const proLine = quotaLine(item, 'pro')

  if (proState?.status === 'cooldown') return PILL_TONE_CLASS.warning
  if (proLine.limited && proLine.remaining <= 0) return PILL_TONE_CLASS.danger
  if (proLine.limit < 0 || !proLine.limited) return PILL_TONE_CLASS.neutral
  if (isLowRemaining(proLine)) return PILL_TONE_CLASS.warning
  return PILL_TONE_CLASS.success
}

export function quotaSummaryText(): string {
  return '图片额度'
}

export function laneEnabled(lanes: AccountLane[], lane: AccountLane): boolean {
  return lanes.includes(lane)
}

function laneCount(lanes: AccountLane[]): number {
  return laneOrder.filter((lane) => lanes.includes(lane)).length
}

export function laneSummaryClass(lanes: AccountLane[]): string {
  const enabledCount = laneCount(lanes)
  if (enabledCount === laneOrder.length) return PILL_TONE_CLASS.success
  if (enabledCount === 0) return PILL_TONE_CLASS.neutral
  return PILL_TONE_CLASS.warning
}

export function laneSummaryText(lanes: AccountLane[]): string {
  return `${laneCount(lanes)}/${laneOrder.length}`
}

export function laneLineClass(lane: AccountLane, lanes: AccountLane[]): string {
  if (!laneEnabled(lanes, lane)) return 'text-muted-foreground'
  // 成功语义=蓝；thinking 用 info 令牌，避免 emerald/cyan-700 深色糊
  if (lane === 'fast') {
    return 'bg-[color-mix(in_srgb,var(--bauhaus-blue)_12%,transparent)] text-[var(--bauhaus-blue)]'
  }
  if (lane === 'thinking') {
    return 'bg-[hsl(var(--tone-info-bg))] text-[hsl(var(--tone-info-foreground))]'
  }
  return 'bg-[color-mix(in_srgb,var(--bauhaus-blue)_12%,transparent)] text-[var(--bauhaus-blue)]'
}

export function accountPrimaryText(item: Account): string {
  return cleanString(item.display_name)
    || cleanString(item.email)
    || cleanString(item.user_id)
    || cleanString(item.name)
    || item.id
}

export function accountSecondaryText(item: Account): string {
  const displayName = cleanString(item.display_name)
  const email = cleanString(item.email)
  const userId = cleanString(item.user_id)
  if (displayName && email) return email
  if (email && userId) return userId
  if (email && email !== accountPrimaryText(item)) return email
  return item.id
}

export function accountSourceText(item: Account): string {
  const type = cleanString(item.type) || 'free'
  const sourceType = cleanString(item.source_type) || 'web'
  const channelId = resolveAccountChannelId(sourceType)
  if (channelCredentialType(channelId) === 'cookie') {
    const shortName = channelShortName(channelId) || channelId
    return `${shortName} / ${type || 'adobe'}`
  }
  return `${type} / ${sourceType}`
}

/** 账号所属渠道 id（chatgpt / firefly …）；渠道列主展示用 */
export function accountChannelId(item: Account): string {
  return resolveAccountChannelId(item.source_type)
}

/**
 * 渠道列次要文案：仅 source_type（web / cpa / codex / register …）。
 * 与渠道 id 相同（如 firefly）时不重复显示。
 */
export function accountSourceTypeSecondary(item: Account): string {
  const source = cleanString(item.source_type) || 'web'
  const channelId = accountChannelId(item)
  if (!source || source === channelId) return ''
  return source
}

export function accountProxyText(item: Account): string {
  return proxyReferenceLabel(item.proxy)
}

export function accountTokenPreview(item: Account): string {
  const isCookieChannel = channelCredentialType(resolveAccountChannelId(item.source_type)) === 'cookie'
  if (isCookieChannel) {
    const cookie = cleanString(item.cookie)
    if (cookie) return maskToken(cookie)
    const token = cleanString(item.access_token)
    if (token) return maskToken(token)
    return '凭证缺失'
  }
  const token = cleanString(item.access_token)
  if (token) return maskToken(token)
  const cookie = cleanString(item.cookie)
  if (cookie) return cookie.includes('...') ? cookie : maskToken(cookie)
  return '凭证缺失'
}

/** 积分制渠道（档案 meter_kind=credits）；ChatGPT 为次数 quota */
export function accountUsesCreditsMeter(item: Account): boolean {
  const channelId = resolveAccountChannelId(item.source_type)
  return channelMeterKind(channelId) === 'credits'
}

export function accountQuotaText(item: Account): string {
  const credits = item.credits
  const usesCredits = accountUsesCreditsMeter(item)
  if (credits && (credits.available != null || credits.total != null || credits.used != null)) {
    const available = credits.available
    const total = credits.total
    const used = credits.used
    if (available != null && total != null) {
      return usesCredits ? `${available}/${total}积分` : `${available}/${total}`
    }
    if (available != null && used != null) {
      return usesCredits
        ? `${available}积分 · 已用 ${used}`
        : `${available} 可用 / 已用 ${used}`
    }
    if (available != null) return usesCredits ? `${available}积分` : String(available)
    if (total != null && used != null) {
      const left = Math.max(0, total - used)
      return usesCredits ? `${left}/${total}积分` : `${left}/${total}`
    }
    if (total != null) return usesCredits ? `${total}积分` : String(total)
  }
  if (item.image_quota_unknown) return '未知'
  return `${Math.max(0, Number(item.quota || 0))}`
}

export function accountCreditsText(item: Account): string {
  const credits = item.credits
  if (!credits) return ''
  const usesCredits = accountUsesCreditsMeter(item)
  // 积分渠道：徽标已展示可用积分；副文案只补「已用 / 总计」
  if (usesCredits) {
    const parts: string[] = []
    if (credits.used != null) parts.push(`已用 ${credits.used}`)
    if (credits.total != null && credits.available == null) {
      parts.push(`总计 ${credits.total}积分`)
    } else if (credits.total != null && credits.available != null && credits.total !== credits.available) {
      parts.push(`总计 ${credits.total}`)
    }
    return parts.join(' · ')
  }
  const parts: string[] = []
  if (credits.available != null) parts.push(`可用 ${credits.available}`)
  if (credits.used != null) parts.push(`已用 ${credits.used}`)
  if (credits.total != null) parts.push(`总计 ${credits.total}`)
  return parts.join(' · ')
}

/** 图片额度列表头说明（各渠道计量含义，面向运营） */
export const IMAGE_QUOTA_COLUMN_HINT =
  '各渠道「图片额度」含义不同：\n'
  + '· ChatGPT：剩余可生成图片次数（用 1 次减 1）\n'
  + '· Vivify：剩余积分，按分辨率扣费——1K 扣 6、2K 扣 10、4K 扣 16；新号约 12≈两张 1K。'
  + 'Studio 里「分辨率」直接对应 1K/2K/4K；「质量」只是兼容别名（高≈2K，低/中≈1K，自动时跟分辨率走）\n'
  + '· Firefly：Adobe Credits 余额'

export function accountCreatedText(item: Account): string {
  return formatAccountDate(item.created_at)
}

export function accountRestoreText(item: Account): string {
  return formatAccountDate(item.restore_at)
}

import type { Account, AccountLane } from '@/api/accounts'
import { proxyReferenceLabel } from '@/api/proxy'
import { channelCredentialType, channelMeterKind, channelShortName, getChannel, resolveAccountChannelId } from '@/config/channels'
import { maskToken } from '@/lib/mask'

export type QuotaKey = 'fast' | 'thinking' | 'pro' | 'image'
export type AccountStatusFilter = 'all' | 'normal' | 'limited' | 'abnormal' | 'disabled'
export type AccountQuotaState = 'known_positive' | 'known_zero' | 'unknown' | 'unconfirmed'

export type QuotaLine = {
  used: number
  limit: number
  remaining: number
  limited: boolean
}

const PILL_TONE_CLASS = {
  success: 'border-transparent font-bold bg-[var(--bauhaus-blue)] text-white dark:bg-[hsl(var(--tone-info-bg))] dark:text-[hsl(var(--tone-info-foreground))] dark:border-[hsl(var(--tone-info-border)/0.5)]',
  warning: 'border-transparent font-bold bg-[var(--bauhaus-yellow)] text-[#221c12] dark:bg-[hsl(var(--tone-warning-bg))] dark:text-[hsl(var(--tone-warning-foreground))] dark:border-[hsl(var(--tone-warning-border)/0.5)]',
  danger: 'border-transparent font-bold bg-[var(--bauhaus-red)] text-white dark:bg-[hsl(var(--tone-error-bg))] dark:text-[hsl(var(--tone-error-foreground))] dark:border-[hsl(var(--tone-error-border)/0.5)]',
  info: 'border-transparent font-bold bg-[var(--bauhaus-blue)] text-white dark:bg-[hsl(var(--tone-info-bg))] dark:text-[hsl(var(--tone-info-foreground))] dark:border-[hsl(var(--tone-info-border)/0.5)]',
  neutral: 'border-transparent font-bold bg-[hsl(var(--muted-foreground)/0.35)] text-[hsl(var(--foreground))] dark:bg-[hsl(var(--muted))] dark:text-[hsl(var(--muted-foreground))]',
} as const

function cleanString(value: unknown): string {
  return String(value || '').trim()
}

function parseTimestampMs(value: unknown): number {
  const raw = cleanString(value)
  if (!raw) return Number.NaN
  return Date.parse(raw.replace(' ', 'T'))
}

function hasActiveTimestamp(value: unknown): boolean {
  const raw = cleanString(value)
  if (!raw) return false
  const parsed = parseTimestampMs(raw)
  if (Number.isNaN(parsed)) return true
  return parsed > Date.now()
}

function formatCooldownTime(value: unknown): string {
  const raw = cleanString(value)
  if (!raw) return ''
  const parsed = parseTimestampMs(raw)
  if (Number.isNaN(parsed)) return raw
  return formatDateTime(Math.floor(parsed / 1000))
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

/** 账号所属渠道 id（chatgpt / vivify / igly / unknown） */
export function accountChannelId(item: Account): string {
  return resolveAccountChannelId(item.source_type, item.channel_id)
}

/**
 * 判断 ChatGPT 账号是否已自动识别为 Codex 账号：
 * - 后端返回 is_codex === true 时始终展示 Codex 徽标；
 * - 后端显式返回 is_codex === false 时不展示；
 * - 缺省时兼容按 source_type === 'codex' 判断。
 */
export function isCodexAccount(item: Account): boolean {
  if (accountChannelId(item) !== 'chatgpt') return false
  if (item.is_codex === true) return true
  if (item.is_codex === false) return false
  return cleanString(item.source_type).toLowerCase() === 'codex'
}

/** 判断账号当前是否存在冷却期、账号待验证暂停或限流状态 */
export function hasAccountCooldown(item: Account): boolean {
  if (!item) return false
  const reasonCode = cleanString(item.reason_code).toLowerCase()
  if (item.verification_required === true || reasonCode === 'account_verification_required') return true
  if (reasonCode === 'image_cooldown' || reasonCode === 'upload_cooldown') return true
  if (hasActiveTimestamp(item.image_cooldown_until)) return true
  if (hasActiveTimestamp(item.upload_cooldown_until)) return true
  if (cleanString(item.backend_status) === '限流') return true
  if (statusCategory(item) === 'limited') return true
  return false
}

/** 汇总账号当前冷却与账号待验证暂停信息，供详情浮层与确认弹窗展示 */
export function accountCooldownSummary(item: Account): string {
  const parts: string[] = []
  const reasonCode = cleanString(item.reason_code).toLowerCase()
  if (item.verification_required === true || reasonCode === 'account_verification_required') {
    const reason = cleanString(item.verification_reason)
    parts.push(reason ? `账号待验证暂停（${reason}）` : '账号待验证暂停')
  }
  if (hasActiveTimestamp(item.image_cooldown_until)) {
    parts.push(`生图冷却至 ${formatCooldownTime(item.image_cooldown_until)}`)
  }
  if (hasActiveTimestamp(item.upload_cooldown_until)) {
    parts.push(`上传冷却至 ${formatCooldownTime(item.upload_cooldown_until)}`)
  }
  if (!parts.length && (cleanString(item.backend_status) === '限流' || statusCategory(item) === 'limited')) {
    if (reasonCode === 'credits_insufficient') {
      parts.push('已知积分低于最低出图成本')
    } else if (reasonCode === 'quota_exhausted' || reasonCode === 'image_quota_exhausted') {
      parts.push('已确认额度耗尽')
    } else {
      parts.push('限流/冷却中')
    }
  }
  return parts.join(' · ')
}

/** 积分制渠道（档案 meter_kind=credits，如 Vivify / igly）；ChatGPT 为次数 quota */
export function accountUsesCreditsMeter(item: Account): boolean {
  return channelMeterKind(accountChannelId(item)) === 'credits'
}

/** 读账号本地数值余额；无法解析返回 null */
export function accountNumericBalance(item: Account): number | null {
  const credits = item.credits
  const candidates: unknown[] = [
    item.remaining_credits,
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

/**
 * 清晰区分四态额度语义：
 * - known_positive：已知正余额
 * - known_zero：远程探活/限流已确认零值（耗尽）
 * - unknown：显式标记未知（image_quota_unknown）
 * - unconfirmed：本地零值但尚未经远程探活确认
 */
export function resolveAccountQuotaState(item: Account): AccountQuotaState {
  const probe = cleanString(item.last_probe_result).toLowerCase()
  const hasExplicitCredits = item.remaining_credits != null || item.credits?.available != null
  if (item.image_quota_unknown && !hasExplicitCredits) {
    return 'unknown'
  }
  const balance = accountNumericBalance(item)
  if (balance != null && balance > 0) {
    return 'known_positive'
  }
  const isConfirmedZero = (
    cleanString(item.backend_status) === '限流'
    || probe === 'exhausted'
    || Boolean(cleanString(item.last_remote_checked_at))
    || hasExplicitCredits
  )
  return isConfirmedZero ? 'known_zero' : 'unconfirmed'
}

/** 积分渠道已确认余额低于最低出图成本（min_cost）→ 视为限流 */
function accountCreditsInsufficient(item: Account): boolean {
  if (!accountUsesCreditsMeter(item)) return false
  const state = resolveAccountQuotaState(item)
  if (state !== 'known_positive' && state !== 'known_zero') return false
  const channelId = accountChannelId(item)
  const minCost = getChannel(channelId)?.min_cost
  if (minCost == null || !Number.isFinite(minCost)) return false
  const balance = accountNumericBalance(item)
  if (balance == null) return false
  return balance < minCost
}

function normalizeEffectiveStatus(value: unknown): Exclude<AccountStatusFilter, 'all'> | null {
  const raw = cleanString(value).toLowerCase()
  if (raw === 'normal' || raw === 'limited' || raw === 'abnormal' || raw === 'disabled') {
    return raw
  }
  return null
}

function legacyStatusText(item: Account): string {
  const reasonCode = String(item.status_reason_code || '').toLowerCase()
  const errorKind = String(item.last_error_kind || '').toLowerCase()
  const laneBackoffLanes = Array.isArray(item.lane_backoff_summary?.lanes)
    ? item.lane_backoff_summary.lanes.filter(Boolean)
    : []

  if (!item.enabled || item.status === 'disabled') return '已禁用'
  if (item.status === 'incomplete') return '不完整'
  if (
    item.status === 'invalid'
    || reasonCode === 'snlm0e_refresh_failed'
    || reasonCode === 'account_invalid'
    || reasonCode === 'parse_failure'
    || reasonCode === 'upstream_error'
    || errorKind === 'auth_invalid'
    || errorKind === 'parse_failure'
    || errorKind === 'upstream_error'
  ) return '异常'
  if (item.verification_required === true) return '账号待验证'
  if (reasonCode === 'lane_backoff' || laneBackoffLanes.length > 0) {
    if (laneBackoffLanes.length === 1) return `${laneBackoffLanes[0]} 避让`
    if (laneBackoffLanes.length > 1) return '多路避让'
    return '临时避让'
  }
  if (hasActiveTimestamp(item.image_cooldown_until) || hasActiveTimestamp(item.upload_cooldown_until)) {
    return '冷却中'
  }
  if (
    cleanString(item.backend_status) === '限流'
    || reasonCode === 'image_quota_exhausted'
    || reasonCode === 'image_generation_unavailable'
    || errorKind === 'quota_exhausted'
    || errorKind === 'media_generation_unavailable'
  ) return '限流'
  if (accountCreditsInsufficient(item)) return '限流'
  return '正常'
}

export function statusText(item: Account): string {
  const effective = normalizeEffectiveStatus(item.effective_status)
  const reason = cleanString(item.reason_code).toLowerCase()
  const laneBackoffLanes = Array.isArray(item.lane_backoff_summary?.lanes)
    ? item.lane_backoff_summary.lanes.filter(Boolean)
    : []

  if (effective) {
    if (effective === 'disabled') return '已禁用'
    if (effective === 'abnormal') {
      if (reason === 'account_incomplete' || item.status === 'incomplete') return '不完整'
      return '异常'
    }
    if (effective === 'limited') {
      if (reason === 'account_verification_required' || item.verification_required === true) {
        return '账号待验证'
      }
      if (reason === 'image_cooldown') return '生图冷却'
      if (reason === 'upload_cooldown') return '上传冷却'
      if (reason === 'lane_backoff') {
        if (laneBackoffLanes.length === 1) return `${laneBackoffLanes[0]} 避让`
        if (laneBackoffLanes.length > 1) return '多路避让'
        return '临时避让'
      }
      if (reason === 'credits_insufficient') return '积分不足'
      if (reason === 'quota_exhausted' || reason === 'image_quota_exhausted') return '额度耗尽'
      return '限流'
    }
    return '正常'
  }

  return legacyStatusText(item)
}

export function statusCategory(item: Account): Exclude<AccountStatusFilter, 'all'> {
  const effective = normalizeEffectiveStatus(item.effective_status)
  if (effective) return effective
  const text = legacyStatusText(item)
  if (text === '已禁用') return 'disabled'
  if (text === '正常') return 'normal'
  if (
    text === '限流'
    || text === '账号待验证'
    || text === '待验证'
    || text === '冷却中'
    || text === '生图冷却'
    || text === '上传冷却'
    || text === '积分不足'
    || text === '额度耗尽'
    || text.includes('避让')
  ) {
    return 'limited'
  }
  return 'abnormal'
}

export function statusClass(item: Account): string {
  const category = statusCategory(item)
  if (category === 'normal') return PILL_TONE_CLASS.success
  if (category === 'limited') return PILL_TONE_CLASS.warning
  if (category === 'abnormal') {
    return statusText(item) === '不完整' ? PILL_TONE_CLASS.info : PILL_TONE_CLASS.danger
  }
  return PILL_TONE_CLASS.neutral
}

export function statusReason(item: Account): string {
  const explicitReason = String(item.status_reason || '').trim()
  if (explicitReason) return explicitReason

  const reasonCode = cleanString(item.reason_code).toLowerCase()
  switch (reasonCode) {
    case 'account_disabled':
      return '账号已禁用'
    case 'account_incomplete':
      return '配置不完整，请检查凭据、来源类型或代理'
    case 'account_verification_required':
      return cleanString(item.verification_reason) || '账号触发风控待验证已暂停，核实后可点击「解除冷却」恢复'
    case 'image_cooldown':
      return '账号当前处于生图冷却期，等待恢复或手动解除冷却'
    case 'upload_cooldown':
      return '账号当前处于参考图上传冷却期，纯文生图不受影响'
    case 'lane_backoff':
      return '当前线路临时避让中'
    case 'credits_insufficient':
      return '账号已知积分低于该渠道最低出图成本'
    case 'quota_exhausted':
    case 'image_quota_exhausted':
      return '账号已确认生图额度耗尽'
    case 'image_generation_unavailable':
      return '当前账号暂不可用于图片生成'
    case 'rate_limited':
      return '账号处于限流状态'
    case 'account_invalid':
      return '登录态或凭据失效'
    case 'snlm0e_refresh_failed':
    case 'parse_failure':
    case 'upstream_error':
    case 'account_abnormal':
      return '账号状态异常'
    case 'normal':
      return '账号正常可用'
    default:
      break
  }

  if (String(item.last_error_kind || '').toLowerCase() === 'auth_invalid') {
    return '登录态或凭据失效'
  }

  const lastError = String(item.last_error || '').trim()
  if (lastError) return lastError
  if (!item.enabled || item.status === 'disabled') return '账号已禁用'
  if (item.status === 'incomplete') return '配置不完整，请检查凭据、来源类型或代理'
  if (item.status === 'invalid') return '账号鉴权异常'
  return '账号正常可用'
}

export function statusRawError(item: Account): string {
  const raw = String(item.last_error || '').trim()
  if (!raw) return ''
  const human = String(item.status_reason || '').trim()
  return raw === human ? '' : raw
}

export function rowClass(item: Account): string {
  const category = statusCategory(item)
  if (category === 'disabled') return 'bg-[hsl(var(--muted-foreground)/0.10)]'
  if (category === 'abnormal') return 'bg-[hsl(var(--tone-error-bg)/0.55)]'
  if (category === 'limited') return 'bg-[hsl(var(--tone-warning-bg)/0.6)]'
  if (!item.access_token && !item.cookie && !item.session_token && !item.backend_id) {
    return 'bg-[hsl(var(--muted-foreground)/0.08)]'
  }
  return ''
}

export function laneEnabled(lanes: AccountLane[], lane: AccountLane): boolean {
  return lanes.includes(lane)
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
  return cleanString(item.backend_id) || item.id
}

export function accountSourceText(item: Account): string {
  const type = cleanString(item.type) || 'free'
  const sourceType = cleanString(item.source_type) || 'web'
  const channelId = accountChannelId(item)
  if (channelCredentialType(channelId) === 'cookie') {
    const shortName = channelShortName(channelId) || channelId
    return type && type !== channelId ? `${shortName} / ${type}` : shortName
  }
  return `${type} / ${sourceType}`
}

/**
 * 渠道列次要文案：展示具体线路 source_type（如 web / codex）。
 * 与渠道 id 相同（如 vivify / igly）时不重复显示。
 */
export function accountSourceTypeSecondary(item: Account): string {
  const source = cleanString(item.source_type)
  const channelId = accountChannelId(item)
  if (!source || source === channelId) return ''
  return source
}

export function accountProxyText(item: Account): string {
  return proxyReferenceLabel(item.proxy)
}

export function accountTokenPreview(item: Account): string {
  const channelId = accountChannelId(item)
  const isCookieChannel = channelCredentialType(channelId) === 'cookie'
  if (isCookieChannel) {
    const sessionToken = cleanString(item.session_token)
    const cookie = cleanString(item.cookie)
    if (sessionToken === '[REDACTED]') return 'Session [已脱敏]'
    if (sessionToken) return maskToken(sessionToken)
    if (cookie === '[REDACTED]') return 'Cookie [已脱敏]'
    if (cookie) return maskToken(cookie)
    if (cleanString(item.backend_id)) return cleanString(item.backend_id)
    const token = cleanString(item.access_token)
    if (token) return maskToken(token)
    return '凭据缺失'
  }
  const token = cleanString(item.access_token)
  if (token === '[REDACTED]') return 'Token [已脱敏]'
  if (token) return maskToken(token)
  const refreshToken = cleanString(item.refresh_token)
  if (refreshToken && refreshToken !== '[REDACTED]') return maskToken(refreshToken)
  const sessionToken = cleanString(item.session_token)
  if (sessionToken && sessionToken !== '[REDACTED]') return maskToken(sessionToken)
  const cookie = cleanString(item.cookie)
  if (cookie && cookie !== '[REDACTED]') return cookie.includes('...') ? cookie : maskToken(cookie)
  return '凭据缺失'
}

export function accountQuotaText(item: Account): string {
  const state = resolveAccountQuotaState(item)
  const usesCredits = accountUsesCreditsMeter(item)
  const unit = usesCredits ? '积分' : ''

  if (state === 'unknown') return '未知'
  if (state === 'unconfirmed') return '待确认'
  if (state === 'known_zero') return usesCredits ? '0积分 · 已耗尽' : '0 · 已耗尽'

  const credits = item.credits
  if (credits && (credits.available != null || credits.total != null)) {
    if (credits.available != null && credits.total != null) {
      return `${credits.available}/${credits.total}${unit}`
    }
    if (credits.available != null) {
      return `${credits.available}${unit}`
    }
  }
  const balance = accountNumericBalance(item) ?? 0
  return `${balance}${unit}`
}

export function accountCreditsText(item: Account): string {
  const parts: string[] = []
  const credits = item.credits
  if (credits) {
    if (credits.used != null) parts.push(`已用 ${credits.used}`)
    if (credits.total != null && credits.available != null && credits.total !== credits.available) {
      parts.push(`总计 ${credits.total}`)
    }
  }
  if (item.last_remote_checked_at) {
    parts.push('已探活')
  }
  return parts.join(' · ')
}

export const IMAGE_QUOTA_COLUMN_HINT =
  '各保留渠道额度计量与四态说明：\n'
  + '· ChatGPT（Web / Codex）：按剩余可生成图片次数（quota）计量\n'
  + '· Vivify / igly：按剩余积分（credits）计量\n'
  + '· 四态区分：正数值（已知余额）、0 · 已耗尽（已确认零值）、未知（上游未返回额度）、待确认（尚未执行远程探活）'

export function accountCreatedText(item: Account): string {
  return formatAccountDate(item.created_at)
}

export function accountRestoreText(item: Account): string {
  return formatAccountDate(item.restore_at)
}

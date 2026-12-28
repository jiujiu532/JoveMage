import apiClient from './client'
import type { ProxyGroup } from './proxy'
import { resolveAccountChannelId } from '@/config/channels'
import { isCookieCredentialSource } from '@/views/accounts/accountPageShared'

export type AccountLane = 'fast' | 'thinking' | 'pro'
export type AccountBackendStatus = '正常' | '限流' | '异常' | '禁用'

export interface AccountCredits {
  total?: number
  used?: number
  available?: number
  available_until?: string
}

export interface Account {
  id: string
  /** 后端主键（access_token 或 opaque token:<hex>） */
  backend_id?: string
  channel_id?: string
  access_token?: string
  refresh_token?: string
  session_token?: string
  backend_status?: string
  /** 后端统一有效状态（normal | limited | abnormal | disabled） */
  effective_status?: 'normal' | 'limited' | 'abnormal' | 'disabled'
  /** 后端统一有效状态原因码（如 account_verification_required / image_cooldown / credits_insufficient） */
  reason_code?: string
  email?: string
  display_name?: string
  user_id?: string
  type?: string
  source_type?: string
  /** 后端自动识别是否为 Codex 账号 */
  is_codex?: boolean
  /** 北京时间自然日已生图次数 */
  daily_image_count?: number
  /** 生图冷却截止时间（ISO 字符串） */
  image_cooldown_until?: string
  /** 上传冷却截止时间（ISO 字符串） */
  upload_cooldown_until?: string
  /** 是否因人机/风控验证暂停等待人工介入 */
  verification_required?: boolean
  /** 人机/风控验证暂停原因（后端已脱敏） */
  verification_reason?: string
  proxy?: string
  group_id?: string
  quota?: number
  remaining_credits?: number
  image_quota_unknown?: boolean
  last_remote_checked_at?: string
  last_probe_result?: string
  /** credits 计量渠道（Vivify / igly）积分信息 */
  credits?: AccountCredits
  name: string
  status?: 'ready' | 'incomplete' | 'disabled' | 'invalid' | 'auto_disabled' | 'cooling' | 'backoff'
  status_reason?: string
  status_reason_code?:
    | 'disabled'
    | 'snlm0e_refresh_failed'
    | 'account_invalid'
    | 'pro_cooldown'
    | 'video_cooldown'
    | 'lane_backoff'
    | 'lane_degraded'
    | 'image_generation_unavailable'
    | 'image_degraded_to_fast'
    | 'parse_failure'
    | 'text_pending'
    | 'upstream_error'
    | 'image_quota_exhausted'
    | ''
  /** 账号 Cookie（单管理员后台默认打码展示，可按需切明文查看） */
  cookie: string
  snlm0e: string
  push_id: string
  push_id_set?: boolean
  enabled: boolean
  auto_disabled?: boolean
  auto_disabled_reason?: string
  auto_disabled_at?: number
  health_fail_streak?: number
  last_health_check_at?: number
  lanes: AccountLane[]
  model_ids: Record<AccountLane, string>
  failure_count: number
  success_count: number
  last_error: string
  last_error_kind?:
    | 'quota_exhausted'
    | 'media_pending'
    | 'media_generation_unavailable'
    | 'media_degraded'
    | 'lane_degraded'
    | 'parse_failure'
    | 'text_pending'
    | 'upstream_error'
    | 'auth_invalid'
    | ''
  pro_cooldown_until?: number
  pro_cooldown_seconds?: number
  pro_cooldown_local?: string
  pro_cooldown_reason?: string
  video_cooldown_until?: number
  video_cooldown_seconds?: number
  video_cooldown_local?: string
  video_cooldown_reason?: string
  daily_usage?: {
    fast: number
    thinking: number
    pro: number
    image: number
    music: number
    video: number
  }
  quota_limits?: {
    enabled: boolean
    fast: number
    thinking: number
    pro: number
    image: number
    music: number
    video: number
  }
  quota_summary?: {
    enabled: boolean
    period: string
    reset_in_seconds: number
    conversation: { used: number; limit: number; remaining: number; limited: boolean }
    pro: { used: number; limit: number; remaining: number; limited: boolean }
    image: { used: number; limit: number; remaining: number; limited: boolean }
    music: { used: number; limit: number; remaining: number; limited: boolean }
    video: { used: number; limit: number; remaining: number; limited: boolean }
  }
  lane_backoff_summary?: {
    active: boolean
    lanes: AccountLane[]
    max_wait_seconds: number
    summary: string
    items: Array<{
      lane: AccountLane
      wait_seconds: number
      until: number
      until_local: string
      reason: string
      kind: string
      label: string
    }>
  }
  last_used_at: number
  created_at: number
  restore_at?: number
  updated_at: number
  is_demo?: boolean
}

export interface AccountsResponse {
  accounts: Account[]
  total?: number
  all_total?: number
  page?: number
  page_size?: number
  as_of?: string
}

export interface AccountsBulkResponse {
  status: string
  success_count: number
  errors: string[]
}

export interface AccountGroup {
  id: string
  name: string
  proxy?: string
  proxy_group_id?: string
  enabled: boolean
  notes?: string
  account_count?: number
}

export interface AccountGroupPayload extends Partial<AccountGroup> {
  create_only?: boolean
}

export interface AccountProbeResponse {
  current_quota: number
  current_available: number
  estimated_quota: number
  estimated_available: number
  unconfirmed_available: number
  unknown_quota_count: number
  pool_freshness_seconds: number
  pool_refreshed: number
  pool_refresh_errors: string[]
  probed: {
    ok: number
    exhausted: number
    invalid: number
    unreachable: number
  }
  pool_last_checked_at?: string | null
  generation?: number
  degraded?: boolean
}

export interface AccountRefreshResultItem {
  account_id: string
  outcome: 'updated' | 'skipped' | 'conflict' | 'invalidated' | 'temporary_error' | string
  shared?: boolean
  generation?: number
  reason?: string
}

export interface AccountRefreshResponse {
  status: string
  total: number
  updated: number
  skipped: number
  conflict: number
  invalidated: number
  temporary_error: number
  results: AccountRefreshResultItem[]
}

/** 账号批量任务档位：底栏 ≤50 light；顶栏范围或 >50 heavy */
export type AccountTaskTier = 'light' | 'heavy'

export type AccountTaskType =
  | 'account_refresh'
  | 'account_inspect'
  | 'account_delete'
  | 'account_enable'
  | 'account_disable'
  | 'account_reset'
  | string

export interface TaskStatus {
  task_id: string
  task_type?: string
  type?: string
  tier?: AccountTaskTier | string
  status: 'running' | 'completed' | 'failed' | 'cancelled' | 'stopped' | string
  progress: number
  total: number
  batch_remaining?: number
  current_batch_size?: number
  current_batch_done?: number
  cancel_requested?: boolean
  result?: Record<string, unknown>
  error?: string | null
  created_at?: number | string
  updated_at?: number | string
}

export interface AccountActiveTask {
  task_id: string
  type: string
  tier: AccountTaskTier | string
  status: string
  progress: number
  total: number
  batch_remaining?: number
  cancel_requested?: boolean
}

export interface AccountActiveTasksResponse {
  heavy: AccountActiveTask | null
  light: AccountActiveTask | null
}

export interface AccountTaskSubmitResult {
  task_id: string
  total?: number
  tier?: AccountTaskTier | string
  progress_id?: string
}

export type AccountGlobalScope = 'selected' | 'filter' | 'channel' | 'all'
export type AccountInspectScope = 'filter' | 'channel' | 'all'

export interface AccountInspectRequest {
  scope: AccountInspectScope
  keyword?: string
  status?: string
  group_id?: string
  source_type?: string
}

export interface AccountInspectResult {
  total?: number
  processed?: number
  ok?: number
  removed_invalid?: number
  removed_quota_exhausted?: number
  marked_invalid?: number
  marked_rate_limited?: number
  refresh_failed?: number
  stopped?: boolean
  errors?: string[]
}

export interface AccountInspectPreviewChannel {
  id: string
  name: string
  count: number
  probe_available: boolean
  auto_remove_invalid: boolean
  auto_remove_invalid_source: 'channel' | 'global' | string
  auto_remove_exhausted: boolean
  auto_remove_exhausted_source: 'channel' | 'global' | string
  estimated_delete: number
  estimated_mark: number
  estimated_ok: number
}

export interface AccountInspectPreview {
  total: number
  estimated_delete: number
  estimated_mark: number
  estimated_ok: number
  channels: AccountInspectPreviewChannel[]
}

export type BackendAccount = Record<string, any>

export interface ClearAccountCooldownResponse {
  cleared?: boolean
  account_id?: string
  channel_id?: string
  is_codex?: boolean
  cleared_pool?: boolean
  cleared_tracker?: boolean
  item?: BackendAccount
}

type BackendAccountsResponse = {
  items?: BackendAccount[]
  total?: number
  all_total?: number
  page?: number
  page_size?: number
  as_of?: string
}

type BackendAccountMutationResponse = {
  item?: BackendAccount
  items?: BackendAccount[]
  added?: number
  skipped?: number
  refreshed?: number
  updated?: number
  removed?: number
  errors?: Array<{ token?: string; error?: string } | string>
  group_id?: string
  groups?: AccountGroup[]
}

type AccountImportPayload = Record<string, unknown>
type AccountImportOptions = {
  refresh?: boolean
  returnItems?: boolean
}

const DEFAULT_LANES: AccountLane[] = ['fast', 'thinking', 'pro']
const EMPTY_MODEL_IDS: Record<AccountLane, string> = { fast: '', thinking: '', pro: '' }
export const ACCOUNT_BACKEND_STATUS_VALUES = ['正常', '限流', '异常', '禁用'] as const
const STATUS_NORMAL: AccountBackendStatus = '正常'
const STATUS_DISABLED: AccountBackendStatus = '禁用'
const STATUS_LIMITED: AccountBackendStatus = '限流'
const STATUS_INVALID: AccountBackendStatus = '异常'

/** 允许写入后端的合法 source_type 白名单（对齐 internal/accounts/snapshot.go） */
const VALID_SOURCE_TYPES = new Set(['web', 'codex', 'chatgpt', 'vivify', 'igly'])

const accountTokenById = new Map<string, string>()
const accountBackendIdById = new Map<string, string>()

export function resolveBackendAccountId(accountIdOrToken: string): string {
  const value = cleanString(accountIdOrToken)
  return accountBackendIdById.get(value) || value
}

function cleanString(value: unknown): string {
  return String(value || '').trim()
}

/** 兼容结构化对象/数组形式的 Cookie 字段，避免 String(obj) 退化为 "[object Object]" */
function normalizeCookieField(value: unknown): string {
  if (value == null) return ''
  if (typeof value === 'string') return value.trim()
  if (typeof value === 'object') {
    try {
      return JSON.stringify(value).trim()
    } catch {
      return ''
    }
  }
  return String(value).trim()
}

export function normalizeAccountBackendStatus(
  value: unknown,
  fallback: AccountBackendStatus = STATUS_NORMAL,
): AccountBackendStatus {
  const raw = cleanString(value)
  return ACCOUNT_BACKEND_STATUS_VALUES.includes(raw as AccountBackendStatus) ? raw as AccountBackendStatus : fallback
}

function normalizeValidSourceType(rawSourceType: unknown, channelHint?: unknown): string {
  const raw = cleanString(rawSourceType).toLowerCase()
  if (VALID_SOURCE_TYPES.has(raw)) return raw
  const hint = cleanString(channelHint).toLowerCase()
  if (VALID_SOURCE_TYPES.has(hint)) return hint
  // 旧前端 ChatGPT 导入别名统一归入 web 线路
  if (raw === 'manual' || raw === 'session_json' || raw === 'cpa_json' || raw === 'oauth_login') {
    return 'web'
  }
  return raw || 'web'
}

function toTimestampSeconds(value: unknown): number {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return Math.floor(value > 10_000_000_000 ? value / 1000 : value)
  }
  const raw = cleanString(value)
  if (!raw) return 0
  const parsed = Date.parse(raw.replace(' ', 'T'))
  return Number.isNaN(parsed) ? 0 : Math.floor(parsed / 1000)
}

function isMaskedSecret(value: string): boolean {
  const trimmed = value.trim()
  if (!trimmed) return true
  if (trimmed.toUpperCase() === '[REDACTED]' || trimmed.includes('[REDACTED]')) return true
  return trimmed.includes('...') || /^\*+$/.test(trimmed)
}

function displayIdForAccount(item: BackendAccount, index: number, usedIds: Set<string>): string {
  const base = (
    cleanString(item.email)
    || cleanString(item.user_id)
    || cleanString(item.account_id)
    || cleanString(item.id)
    || `account-${index + 1}`
  ).slice(0, 96)
  let candidate = base
  let suffix = 2
  while (usedIds.has(candidate)) {
    candidate = `${base}#${suffix}`
    suffix += 1
  }
  usedIds.add(candidate)
  return candidate
}

function backendStatusToFrontend(item: BackendAccount): Pick<
  Account,
  'enabled' | 'status' | 'status_reason' | 'status_reason_code' | 'last_error_kind'
> {
  const rawStatus = cleanString(item.status)
  const quota = Number(item.quota ?? 0)
  const imageQuotaUnknown = Boolean(item.image_quota_unknown)
  const lastRefreshError = cleanString(item.last_refresh_error || item.last_token_refresh_error)
  const lastRemoteChecked = cleanString(item.last_remote_checked_at)
  const verificationRequired = Boolean(item.verification_required)
  const imageCooldownUntil = cleanString(item.image_cooldown_until)
  const uploadCooldownUntil = cleanString(item.upload_cooldown_until)
  const nowMs = Date.now()
  const hasCooldown = [imageCooldownUntil, uploadCooldownUntil].some((raw) => {
    if (!raw) return false
    const parsed = Date.parse(raw.replace(' ', 'T'))
    return Number.isNaN(parsed) ? true : parsed > nowMs
  })

  if (rawStatus === STATUS_DISABLED || rawStatus.toLowerCase() === 'disabled') {
    return {
      enabled: false,
      status: 'disabled',
      status_reason: '账号已禁用',
      status_reason_code: 'disabled',
      last_error_kind: '',
    }
  }

  if (rawStatus === STATUS_INVALID || rawStatus.toLowerCase() === 'invalid') {
    return {
      enabled: true,
      status: 'invalid',
      status_reason: lastRefreshError || '账号鉴权异常',
      status_reason_code: 'account_invalid',
      last_error_kind: 'auth_invalid',
    }
  }

  const invalidCount = Number(item.invalid_count ?? 0) || 0
  if (invalidCount >= 1 && lastRefreshError && rawStatus !== STATUS_LIMITED) {
    return {
      enabled: true,
      status: 'invalid',
      status_reason: '已检测到鉴权异常，建议执行额度探活或更新凭据。',
      status_reason_code: 'account_invalid',
      last_error_kind: 'auth_invalid',
    }
  }

  if (verificationRequired) {
    return {
      enabled: true,
      status: 'cooling',
      status_reason: cleanString(item.verification_reason) || '账号触发风控待验证已暂停，核实后可点击「解除冷却」恢复',
      status_reason_code: '',
      last_error_kind: '',
    }
  }

  if (rawStatus === STATUS_LIMITED || hasCooldown) {
    return {
      enabled: true,
      status: 'cooling',
      status_reason: hasCooldown ? '账号当前处于冷却期，等待恢复或手动解除冷却' : '远程确认额度已耗尽或处于冷却期',
      status_reason_code: 'image_quota_exhausted',
      last_error_kind: 'quota_exhausted',
    }
  }

  return {
    enabled: true,
    status: 'ready',
    status_reason: lastRefreshError || (!imageQuotaUnknown && quota <= 0 && !lastRemoteChecked ? '本地额度待远程探活确认' : ''),
    status_reason_code: '',
    last_error_kind: lastRefreshError ? 'upstream_error' : '',
  }
}

function normalizeCredits(item: BackendAccount): AccountCredits | undefined {
  const raw = item.credits || item.credits_balance
  const remainingCredits = item.remaining_credits
  if ((!raw || typeof raw !== 'object' || Array.isArray(raw)) && remainingCredits == null) {
    return undefined
  }
  const source = raw && typeof raw === 'object' && !Array.isArray(raw)
    ? raw as Record<string, unknown>
    : {}
  const total = Number(source.total)
  const used = Number(source.used)
  const availableRaw = source.available !== undefined ? source.available : remainingCredits
  const available = Number(availableRaw)
  const availableUntil = cleanString(source.available_until || source.availableUntil)
  const hasAny = [total, used, available].some((value) => Number.isFinite(value)) || Boolean(availableUntil)
  if (!hasAny) return undefined
  return {
    total: Number.isFinite(total) ? Math.max(0, Math.trunc(total)) : undefined,
    used: Number.isFinite(used) ? Math.max(0, Math.trunc(used)) : undefined,
    available: Number.isFinite(available) ? Math.max(0, Math.trunc(available)) : undefined,
    available_until: availableUntil || undefined,
  }
}

function mapBackendAccount(
  item: BackendAccount,
  index: number,
  usedIds: Set<string>,
  updateCache = true,
): Account {
  const accessToken = cleanString(item.access_token || item.accessToken)
  const backendId = cleanString(item.id)
  const id = displayIdForAccount(item, index, usedIds)
  if (updateCache) {
    // 优先存真实 access_token，若为 Cookie/Session 账号（无 access_token）则存后端 opaque id (token:<hex>)
    const mutationKey = accessToken || backendId
    if (mutationKey) accountTokenById.set(id, mutationKey)
    if (backendId) accountBackendIdById.set(id, backendId)
  }

  const quota = Math.max(0, Number(item.quota ?? 0) || 0)
  const remainingCreditsNum = Number(item.remaining_credits)
  const remainingCredits = Number.isFinite(remainingCreditsNum) ? Math.max(0, Math.trunc(remainingCreditsNum)) : undefined
  const imageQuotaUnknown = Boolean(item.image_quota_unknown)
  const rawStatus = cleanString(item.status)
  const status = backendStatusToFrontend(item)
  const createdAt = toTimestampSeconds(item.created_at)
  const updatedAt = toTimestampSeconds(item.updated_at || item.last_used_at || item.created_at)
  const imageCooldownUntil = cleanString(item.image_cooldown_until) || undefined
  const uploadCooldownUntil = cleanString(item.upload_cooldown_until) || undefined
  const restoreAt = toTimestampSeconds(
    item.restore_at
    || item.quota_restore_at
    || item.reset_at
    || imageCooldownUntil
    || uploadCooldownUntil,
  )
  const lastRefreshError = cleanString(item.last_refresh_error || item.last_token_refresh_error)
  const channelId = cleanString(item.channel_id).toLowerCase()
  const sourceType = cleanString(item.source_type || channelId || 'web')
  const resolvedChannel = resolveAccountChannelId(sourceType, channelId)
  const defaultType = resolvedChannel === 'vivify' || resolvedChannel === 'igly' ? resolvedChannel : 'free'
  const type = cleanString(item.type || item.plan_type || defaultType)
  const email = cleanString(item.email)
  const displayName = cleanString(item.display_name || item.displayName)
  const userId = cleanString(item.user_id || item.account_id)
  const rawRefreshToken = cleanString(item.refresh_token || item.refreshToken)
  const rawCookie = normalizeCookieField(item.cookie)
  const rawSessionToken = cleanString(item.session_token || item.sessionToken)
  const credits = normalizeCredits(item)
  const isCodex = typeof item.is_codex === 'boolean' ? item.is_codex : undefined
  const dailyImageCountNum = Number(item.daily_image_count)
  const dailyImageCount = item.daily_image_count != null && Number.isFinite(dailyImageCountNum)
    ? Math.max(0, Math.trunc(dailyImageCountNum))
    : undefined
  const verificationRequired = item.verification_required !== undefined
    ? Boolean(item.verification_required)
    : undefined
  const verificationReason = cleanString(item.verification_reason) || undefined
  const rawEffectiveStatus = cleanString(item.effective_status).toLowerCase()
  const effectiveStatus: Account['effective_status'] = (
    rawEffectiveStatus === 'normal'
    || rawEffectiveStatus === 'limited'
    || rawEffectiveStatus === 'abnormal'
    || rawEffectiveStatus === 'disabled'
  )
    ? rawEffectiveStatus
    : undefined
  const reasonCode = cleanString(item.reason_code) || undefined

  return {
    id,
    backend_id: backendId || undefined,
    channel_id: channelId || (resolvedChannel !== 'unknown' ? resolvedChannel : undefined),
    access_token: accessToken,
    refresh_token: rawRefreshToken,
    session_token: rawSessionToken,
    backend_status: rawStatus || STATUS_NORMAL,
    effective_status: effectiveStatus,
    reason_code: reasonCode,
    email,
    display_name: displayName,
    user_id: userId,
    type,
    source_type: sourceType,
    is_codex: isCodex,
    daily_image_count: dailyImageCount,
    image_cooldown_until: imageCooldownUntil,
    upload_cooldown_until: uploadCooldownUntil,
    verification_required: verificationRequired,
    verification_reason: verificationReason,
    proxy: cleanString(item.proxy),
    group_id: cleanString(item.group_id),
    quota,
    remaining_credits: remainingCredits,
    image_quota_unknown: imageQuotaUnknown,
    last_remote_checked_at: cleanString(item.last_remote_checked_at) || undefined,
    last_probe_result: cleanString(item.last_probe_result) || undefined,
    credits,
    name: displayName || email || backendId || `${type} / ${sourceType}`,
    cookie: rawCookie,
    snlm0e: '',
    push_id: '',
    enabled: status.enabled,
    status: status.status,
    status_reason: status.status_reason,
    status_reason_code: status.status_reason_code,
    lanes: [...DEFAULT_LANES],
    model_ids: { ...EMPTY_MODEL_IDS },
    failure_count: Number(item.fail ?? 0) || 0,
    success_count: Number(item.success ?? 0) || 0,
    last_error: lastRefreshError,
    last_error_kind: status.last_error_kind,
    daily_usage: { fast: 0, thinking: 0, pro: 0, image: dailyImageCount ?? 0, music: 0, video: 0 },
    quota_limits: {
      enabled: !imageQuotaUnknown,
      fast: -1,
      thinking: -1,
      pro: -1,
      image: imageQuotaUnknown ? -1 : quota,
      music: -1,
      video: -1,
    },
    quota_summary: {
      enabled: !imageQuotaUnknown,
      period: 'current',
      reset_in_seconds: 0,
      conversation: { used: 0, limit: -1, remaining: -1, limited: false },
      pro: { used: 0, limit: -1, remaining: -1, limited: false },
      image: {
        used: 0,
        limit: imageQuotaUnknown ? -1 : quota,
        remaining: imageQuotaUnknown ? -1 : quota,
        limited: rawStatus === STATUS_LIMITED,
      },
      music: { used: 0, limit: -1, remaining: -1, limited: false },
      video: { used: 0, limit: -1, remaining: -1, limited: false },
    },
    last_used_at: toTimestampSeconds(item.last_used_at),
    created_at: createdAt,
    restore_at: restoreAt,
    updated_at: updatedAt || createdAt,
  }
}

export type AccountListParams = {
  page?: number
  page_size?: number
  keyword?: string
  status?: 'all' | 'normal' | 'limited' | 'abnormal' | 'disabled'
  /** 状态筛选口径：管理端统一传 effective，缺省默认 effective */
  status_mode?: 'effective' | 'stored'
  group_id?: string
  /** 渠道筛选：all | chatgpt | vivify | igly */
  source_type?: 'all' | 'chatgpt' | 'vivify' | 'igly' | string
}

function mapAccountsResponse(
  response: BackendAccountsResponse,
  clearCache = true,
  updateCache = true,
): AccountsResponse {
  if (clearCache) {
    accountTokenById.clear()
    accountBackendIdById.clear()
  }
  const usedIds = new Set<string>()
  const accounts = (response.items || []).map((item, index) => mapBackendAccount(item, index, usedIds, updateCache))
  return {
    accounts,
    total: Number.isFinite(Number(response.total)) ? Number(response.total) : accounts.length,
    all_total: Number.isFinite(Number(response.all_total)) ? Number(response.all_total) : undefined,
    page: Number.isFinite(Number(response.page)) ? Number(response.page) : undefined,
    page_size: Number.isFinite(Number(response.page_size)) ? Number(response.page_size) : undefined,
    as_of: cleanString(response.as_of) || undefined,
  }
}

function resolveToken(accountIdOrToken: string): string {
  const value = cleanString(accountIdOrToken)
  return accountTokenById.get(value) || value
}

function payloadToken(payload: Partial<Account>): string {
  const mappedToken = payload.id ? accountTokenById.get(payload.id) : ''
  const candidate = cleanString(payload.access_token)
  if (candidate && !isMaskedSecret(candidate)) return candidate
  return mappedToken || cleanString(payload.backend_id) || ''
}

function payloadUnmaskedField(raw: unknown): string {
  const candidate = cleanString(raw)
  if (!candidate || isMaskedSecret(candidate)) return ''
  return candidate
}

function backendStatusForEnabled(enabled: boolean | undefined): AccountBackendStatus {
  return enabled === false ? STATUS_DISABLED : STATUS_NORMAL
}

function backendStatusForPayload(payload: Partial<Account>): AccountBackendStatus {
  const raw = cleanString(payload.backend_status || payload.status)
  if (ACCOUNT_BACKEND_STATUS_VALUES.includes(raw as AccountBackendStatus)) {
    return raw as AccountBackendStatus
  }
  return backendStatusForEnabled(payload.enabled)
}

function accountFromPayload(
  payload: Partial<Account> & Record<string, unknown>,
  options: { isEdit?: boolean } = {},
) {
  const sourceType = normalizeValidSourceType(payload.source_type, payload.channel_id)
  const channelId = resolveAccountChannelId(sourceType, payload.channel_id)
  const isCookieChannel = isCookieCredentialSource(sourceType, channelId)
  const accessToken = payloadToken(payload)
  const refreshToken = payloadUnmaskedField(payload.refresh_token ?? payload.refreshToken)
  const idToken = payloadUnmaskedField(payload.id_token ?? payload.idToken)
  const sessionToken = payloadUnmaskedField(payload.session_token ?? payload.sessionToken)
  const cookie = payloadUnmaskedField(payload.cookie)
  const clientId = cleanString(payload.client_id ?? payload.clientId)
  const accountId = cleanString(payload.account_id ?? payload.accountId)
  const chatgptAccountId = cleanString(payload.chatgpt_account_id ?? payload.chatgptAccountId)
  const email = cleanString(payload.email)
  const userId = cleanString(payload.user_id ?? payload.userId)
  const rawExpiresAt = payload.expires_at ?? payload.expiresAt
  const expiresAt = typeof rawExpiresAt === 'number' && Number.isFinite(rawExpiresAt) && rawExpiresAt > 0
    ? rawExpiresAt
    : cleanString(rawExpiresAt) || undefined

  const extraFields: Record<string, unknown> = {
    ...(refreshToken ? { refresh_token: refreshToken } : {}),
    ...(idToken ? { id_token: idToken } : {}),
    ...(clientId ? { client_id: clientId } : {}),
    ...(accountId ? { account_id: accountId } : {}),
    ...(chatgptAccountId ? { chatgpt_account_id: chatgptAccountId } : {}),
    ...(email ? { email } : {}),
    ...(userId ? { user_id: userId } : {}),
    ...(expiresAt !== undefined ? { expires_at: expiresAt } : {}),
  }

  if (isCookieChannel) {
    if (!options.isEdit && !sessionToken && !cookie && !accessToken) {
      throw new Error(`请填写 ${channelId === 'igly' ? 'igly' : 'Vivify'} 的 Session Token 或 Cookie`)
    }
    return {
      ...extraFields,
      ...(accessToken ? { access_token: accessToken } : {}),
      ...(sessionToken ? { session_token: sessionToken } : {}),
      ...(cookie ? { cookie } : {}),
      channel_id: channelId !== 'unknown' ? channelId : sourceType,
      type: cleanString(payload.type) || sourceType,
      source_type: sourceType,
      proxy: payload.proxy,
      group_id: payload.group_id,
      quota: payload.quota,
      status: backendStatusForPayload(payload),
    }
  }

  if (!options.isEdit && !accessToken) {
    throw new Error('请填写 Access Token')
  }
  return {
    ...extraFields,
    ...(accessToken ? { access_token: accessToken } : {}),
    ...(sessionToken ? { session_token: sessionToken } : {}),
    ...(cookie ? { cookie } : {}),
    channel_id: 'chatgpt',
    type: cleanString(payload.type) || 'free',
    source_type: sourceType,
    proxy: payload.proxy,
    group_id: payload.group_id,
    quota: payload.quota,
    status: backendStatusForPayload(payload),
  }
}

function emptyProbeResponse(): AccountProbeResponse {
  return {
    current_quota: 0,
    current_available: 0,
    estimated_quota: 0,
    estimated_available: 0,
    unconfirmed_available: 0,
    unknown_quota_count: 0,
    pool_freshness_seconds: 0,
    pool_refreshed: 0,
    pool_refresh_errors: [],
    probed: {
      ok: 0,
      exhausted: 0,
      invalid: 0,
      unreachable: 0,
    },
    pool_last_checked_at: null,
  }
}

function mergeProbeResponses(items: AccountProbeResponse[]): AccountProbeResponse {
  if (!items.length) return emptyProbeResponse()
  if (items.length === 1) return items[0]
  const merged = emptyProbeResponse()
  for (const item of items) {
    merged.current_quota += Number(item.current_quota || 0)
    merged.current_available += Number(item.current_available || 0)
    merged.estimated_quota += Number(item.estimated_quota || 0)
    merged.estimated_available += Number(item.estimated_available || 0)
    merged.unconfirmed_available += Number(item.unconfirmed_available || 0)
    merged.unknown_quota_count += Number(item.unknown_quota_count || 0)
    merged.pool_refreshed += Number(item.pool_refreshed || 0)
    if (Array.isArray(item.pool_refresh_errors)) {
      merged.pool_refresh_errors.push(...item.pool_refresh_errors)
    }
    merged.probed.ok += Number(item.probed?.ok || 0)
    merged.probed.exhausted += Number(item.probed?.exhausted || 0)
    merged.probed.invalid += Number(item.probed?.invalid || 0)
    merged.probed.unreachable += Number(item.probed?.unreachable || 0)
    if (item.pool_last_checked_at) {
      merged.pool_last_checked_at = item.pool_last_checked_at
    }
  }
  return merged
}

async function updateStatus(accountId: string, status: AccountBackendStatus) {
  const accessToken = resolveToken(accountId)
  const response = await apiClient.post<
    { access_token: string; status: string },
    BackendAccountMutationResponse
  >('/api/accounts/update', { access_token: accessToken, status })
  return {
    status: 'ok',
    account: response.item ? mapBackendAccount(response.item, 0, new Set(), false) : undefined,
  }
}

async function updateStatusBatch(
  accountIdsOrTokens: string[],
  status: AccountBackendStatus,
  action: 'enable' | 'disable' | 'reset',
) {
  const accessTokens = Array.from(new Set(accountIdsOrTokens.map(resolveToken).filter(Boolean)))
  if (!accessTokens.length) {
    return { status: 'ok', success_count: 0, errors: [] as string[] }
  }
  const response = await apiClient.post<
    { access_tokens: string[]; status: string; action: 'enable' | 'disable' | 'reset' },
    BackendAccountMutationResponse
  >('/api/accounts/batch-update', { access_tokens: accessTokens, status, action })
  return {
    status: 'ok',
    success_count: Number(response.updated || 0),
    errors: Array.isArray(response.errors)
      ? response.errors.map((item) => (typeof item === 'string' ? item : String(item.error || item.token || ''))).filter(Boolean)
      : [],
  }
}

async function deleteAccountsByIds(accountIdsOrTokens: string[]) {
  const accessTokens = Array.from(new Set(accountIdsOrTokens.map(resolveToken).filter(Boolean)))
  if (!accessTokens.length) {
    return { status: 'ok', success_count: 0, errors: [] as string[] }
  }
  const response = await apiClient.request<unknown, BackendAccountMutationResponse>({
    method: 'DELETE',
    url: '/api/accounts',
    data: { tokens: accessTokens },
  })
  for (const accountId of accountIdsOrTokens) {
    accountTokenById.delete(accountId)
    accountBackendIdById.delete(accountId)
  }
  return {
    status: 'ok',
    success_count: Number(response.removed || 0),
    errors: Array.isArray(response.errors)
      ? response.errors.map((item) => (typeof item === 'string' ? item : String(item.error || item.token || ''))).filter(Boolean)
      : [],
  }
}

/**
 * 判断候选标识是否为可安全拼入 URL Path 的不透明账号 ID，
 * 严禁把明文 JWT、Bearer 凭据、Cookie 或敏感令牌拼入路径。
 */
function isSafeOpaqueAccountId(value: string): boolean {
  const text = cleanString(value)
  if (!text || isMaskedSecret(text)) return false
  if (/^token:[A-Za-z0-9_-]{6,}$/.test(text)) return true
  if (text.length > 128 || /\s/.test(text)) return false
  const lower = text.toLowerCase()
  if (lower.startsWith('bearer ')) return false
  if (text.includes(';') || text.includes('=')) return false
  if (text.includes('/') || text.includes('\\') || text.includes('?') || text.includes('#')) return false
  if (text.startsWith('eyJ') && text.includes('.')) return false
  const dotParts = text.split('.')
  // 收紧 3 段点分串的 JWT 判定：避免误拒 team.prod.acct 等合法账号 ID
  if (
    dotParts.length === 3
    && (
      text.startsWith('eyJ')
      || (
        text.length >= 40
        && dotParts[2].length >= 16
        && dotParts.every((part) => /^[A-Za-z0-9_-]+$/.test(part))
      )
    )
  ) {
    return false
  }
  if (/^(sk-|sess-|rt_|at_|__secure-|__host-)/i.test(text)) return false
  return true
}

function resolveSafeOpaqueAccountId(accountId: string): string {
  const cleanId = cleanString(accountId)
  if (!cleanId) {
    throw new Error('缺少安全的账号 ID，请刷新账号列表后重试')
  }
  const mappedBackendId = accountBackendIdById.get(cleanId)
  if (mappedBackendId) {
    if (isSafeOpaqueAccountId(mappedBackendId)) {
      return mappedBackendId
    }
    throw new Error('缺少安全的账号 ID，请刷新账号列表后重试')
  }
  // 已知前端展示 ID 若未缓存不透明 backend_id，严禁回落明文 token 或展示名
  if (accountTokenById.has(cleanId)) {
    throw new Error('缺少安全的账号 ID，请刷新账号列表后重试')
  }
  if (!isSafeOpaqueAccountId(cleanId)) {
    throw new Error('缺少安全的账号 ID，请刷新账号列表后重试')
  }
  if (!cleanId.startsWith('token:')) {
    for (const [mappedKey, rawSecret] of accountTokenById.entries()) {
      if (rawSecret === cleanId && accountBackendIdById.get(mappedKey) !== cleanId) {
        throw new Error('缺少安全的账号 ID，请刷新账号列表后重试')
      }
    }
  }
  return cleanId
}

/**
 * 一键解除账号冷却与待验证暂停状态：对接 POST /api/accounts/{id}/clear-cooldown
 */
export async function clearAccountCooldown(accountId: string): Promise<
  ClearAccountCooldownResponse & { account?: Account }
> {
  const targetId = resolveSafeOpaqueAccountId(accountId)
  const response = await apiClient.post<
    Record<string, never>,
    ClearAccountCooldownResponse
  >(`/api/accounts/${encodeURIComponent(targetId)}/clear-cooldown`, {})
  return {
    ...response,
    account: response?.item ? mapBackendAccount(response.item, 0, new Set(), false) : undefined,
  }
}

export const accountsApi = {
  list: async (params?: AccountListParams, requestOptions?: { signal?: AbortSignal }) => {
    const queryParams: AccountListParams = {
      ...(params || {}),
      status_mode: params?.status_mode ?? 'effective',
    }
    const response = await apiClient.get<never, BackendAccountsResponse>('/api/accounts', {
      params: queryParams,
      signal: requestOptions?.signal,
    })
    return mapAccountsResponse(response)
  },

  listGroups: (requestOptions?: { signal?: AbortSignal }) =>
    apiClient.get<never, { groups: AccountGroup[]; proxy_groups?: ProxyGroup[] }>('/api/account-groups', {
      signal: requestOptions?.signal,
    }),

  saveGroup: (payload: AccountGroupPayload) =>
    apiClient.post<AccountGroupPayload, { group: AccountGroup; groups: AccountGroup[]; proxy_groups?: ProxyGroup[] }>(
      '/api/account-groups',
      payload,
    ),

  deleteGroup: (id: string) =>
    apiClient.delete<never, { deleted: string; groups: AccountGroup[]; proxy_groups?: ProxyGroup[]; items?: BackendAccount[] }>(
      `/api/account-groups/${encodeURIComponent(id)}`,
    ),

  upsert: async (payload: Partial<Account>) => {
    const existingToken = payload.id ? accountTokenById.get(payload.id) : ''
    const existingBackendId = payload.id ? accountBackendIdById.get(payload.id) : ''
    const stableBackendId = existingBackendId || cleanString(payload.backend_id)
    const locatorKey = existingToken || stableBackendId
    const isEditing = Boolean(locatorKey)
    const account = accountFromPayload(payload, { isEdit: isEditing }) as Record<string, unknown>
    const isCookieChannel = isCookieCredentialSource(account.source_type, account.channel_id)
    // 编辑模式下仅透传本次表单显式输入的非空未打码替换凭据，留空则不传避免误清空原凭据
    const nextAccessToken = payloadUnmaskedField(payload.access_token)
    const nextRefreshToken = payloadUnmaskedField(payload.refresh_token)
    const nextSessionToken = payloadUnmaskedField(payload.session_token)
    const nextCookie = payloadUnmaskedField(payload.cookie)

    // 已存在账号：一律走 POST /api/accounts/update 原地更新（支持替换四类凭据），避免新增重复号
    if (locatorKey) {
      const updatePayload: Record<string, unknown> = stableBackendId
        ? { id: stableBackendId }
        : { access_token: locatorKey }
      updatePayload.type = account.type as string | undefined
      updatePayload.source_type = account.source_type as string | undefined
      updatePayload.status = account.status as string | undefined
      updatePayload.proxy = account.proxy as string | undefined
      updatePayload.group_id = account.group_id as string | undefined
      if (typeof account.quota === 'number' && Number.isFinite(account.quota)) {
        updatePayload.quota = Math.max(0, Math.trunc(account.quota))
      }
      if (nextAccessToken) {
        updatePayload.new_access_token = nextAccessToken
      }
      if (nextRefreshToken) {
        updatePayload.refresh_token = nextRefreshToken
      }
      if (nextSessionToken) {
        updatePayload.session_token = nextSessionToken
      }
      if (nextCookie) {
        updatePayload.cookie = nextCookie
      }
      const response = await apiClient.post<Record<string, unknown>, BackendAccountMutationResponse>(
        '/api/accounts/update',
        updatePayload,
      )
      if (payload.id) {
        accountTokenById.delete(payload.id)
        accountBackendIdById.delete(payload.id)
      }
      return {
        status: 'ok',
        account: response.item ? mapBackendAccount(response.item, 0, new Set(), false) : undefined,
      }
    }

    const createRecord: Record<string, unknown> = { ...account }

    const response = await apiClient.post<
      {
        tokens: string[]
        accounts: Array<Record<string, unknown>>
        refresh?: boolean
        return_items?: boolean
      },
      { items?: BackendAccount[] }
    >('/api/accounts', {
      tokens: [],
      accounts: [createRecord],
      refresh: !isCookieChannel,
      return_items: true,
    })
    const mapped = mapAccountsResponse({ items: response.items || [] }, false, false)
    return { status: 'ok', account: mapped.accounts[0] }
  },

  importAccounts: async (
    accountPayloads: AccountImportPayload[],
    fallbackSourceType = 'web',
    options: AccountImportOptions = {},
  ) => {
    const deduped = new Map<string, AccountImportPayload>()
    for (const payload of accountPayloads) {
      if (!payload || typeof payload !== 'object') continue
      const sourceType = normalizeValidSourceType(payload.source_type || fallbackSourceType)
      let nextPayload: AccountImportPayload
      try {
        nextPayload = {
          ...accountFromPayload({
            ...payload,
            source_type: sourceType,
            backend_status: cleanString(payload.status) || STATUS_NORMAL,
          } as Partial<Account> & Record<string, unknown>),
        } as AccountImportPayload
      } catch {
        continue
      }
      const dedupeKey = isCookieCredentialSource(sourceType)
        ? cleanString(nextPayload.session_token || nextPayload.cookie || nextPayload.access_token)
        : cleanString(nextPayload.access_token)
      if (!dedupeKey) continue
      const existing = deduped.get(dedupeKey)
      if (existing) {
        deduped.set(dedupeKey, {
          ...existing,
          ...Object.fromEntries(
            Object.entries(nextPayload).filter(([, fieldValue]) => fieldValue !== undefined && fieldValue !== ''),
          ),
        })
      } else {
        deduped.set(dedupeKey, nextPayload)
      }
    }
    const accounts = Array.from(deduped.values())
    if (!accounts.length) {
      return { status: 'ok', added: 0, skipped: 0, refreshed: 0, errors: [] as string[] }
    }
    const anyCookieChannel = accounts.some((acc) => isCookieCredentialSource(acc.source_type))
    const response = await apiClient.post<
      {
        tokens: string[]
        accounts: Array<Record<string, unknown>>
        refresh?: boolean
        return_items?: boolean
      },
      BackendAccountMutationResponse
    >('/api/accounts', {
      tokens: [],
      accounts,
      refresh: options.refresh ?? !anyCookieChannel,
      return_items: options.returnItems ?? false,
    })
    return {
      status: 'ok',
      added: Number(response.added || 0),
      skipped: Number(response.skipped || 0),
      refreshed: Number(response.refreshed || 0),
      errors: Array.isArray(response.errors)
        ? response.errors.map((item) => (typeof item === 'string' ? item : [item.token, item.error].filter(Boolean).join(': '))).filter(Boolean)
        : [],
    }
  },

  importTokens: async (tokens: string[], sourceType: string) => {
    const validSource = normalizeValidSourceType(sourceType)
    const accounts = Array.from(new Set(tokens.map((token) => cleanString(token)).filter(Boolean)))
      .map((accessToken) => ({
        access_token: accessToken,
        type: 'free',
        source_type: validSource,
        status: STATUS_NORMAL,
      }))
    return accountsApi.importAccounts(accounts, validSource)
  },

  /**
   * 账号池额度探活刷新：对接 POST /api/accounts/probe
   * 支持对 chatgpt（web / codex）、vivify、igly 或全池发起探测。
   */
  probe: (options?: { source_type?: string; batch_size?: number }) => {
    const payload: Record<string, unknown> = {}
    if (options?.source_type && options.source_type !== 'all') {
      payload.source_type = options.source_type
    }
    if (typeof options?.batch_size === 'number' && Number.isFinite(options.batch_size) && options.batch_size > 0) {
      payload.batch_size = Math.trunc(options.batch_size)
    }
    return apiClient.post<Record<string, unknown>, AccountProbeResponse>('/api/accounts/probe', payload)
  },

  /**
   * 按渠道 ID 或具体 source_type 触发探活：
   * - 'all' 或空：全池探活
   * - 'chatgpt'：依次探测 web / codex / chatgpt 来源并汇总结果
   * - 'vivify' / 'igly' / 'web' / 'codex'：按对应 source_type 探活
   */
  probeChannel: async (channelOrSource?: string, batchSize?: number): Promise<AccountProbeResponse> => {
    const target = cleanString(channelOrSource).toLowerCase()
    if (!target || target === 'all') {
      return accountsApi.probe({ batch_size: batchSize })
    }
    if (target === 'chatgpt') {
      const results: AccountProbeResponse[] = []
      for (const src of ['web', 'codex', 'chatgpt']) {
        const res = await accountsApi.probe({ source_type: src, batch_size: batchSize })
        results.push(res)
      }
      return mergeProbeResponses(results)
    }
    return accountsApi.probe({ source_type: target, batch_size: batchSize })
  },

  delete: async (accountId: string) => {
    await deleteAccountsByIds([accountId])
    accountTokenById.delete(accountId)
    accountBackendIdById.delete(accountId)
    return { status: 'ok', deleted: accountId }
  },

  /**
   * 已有账号单飞授权/会话续期：对接 POST /api/accounts/refresh
   * - 有 accountId 时传 { account_id: resolvedAccountId }
   * - 无 accountId 时按 source_type（非 'all'）或全池非禁用账号续期
   */
  refreshToken: (accountId?: string, sourceType?: string) => {
    const cleanId = cleanString(accountId)
    if (cleanId) {
      const targetId = accountBackendIdById.get(cleanId) || resolveToken(cleanId)
      return apiClient.post<{ account_id: string }, AccountRefreshResponse>('/api/accounts/refresh', {
        account_id: targetId,
      })
    }
    const cleanSource = cleanString(sourceType).toLowerCase()
    const payload: Record<string, unknown> = {}
    if (cleanSource && cleanSource !== 'all') {
      payload.source_type = cleanSource
    }
    return apiClient.post<Record<string, unknown>, AccountRefreshResponse>('/api/accounts/refresh', payload)
  },

  /**
   * 通过 GET /api/accounts/ids 统一按有效状态口径（status_mode=effective）拉取全部匹配账号标识，
   * 与 /api/accounts 列表及 /api/accounts/summary 保持完全一致，无千号分页截断风险。
   */
  fetchAccountIds: async (params?: AccountListParams) => {
    const response = await apiClient.get<
      never,
      { tokens?: string[]; total?: number; as_of?: string }
    >('/api/accounts/ids', {
      params: {
        keyword: params?.keyword || undefined,
        status: params?.status || undefined,
        status_mode: params?.status_mode ?? 'effective',
        group_id: params?.group_id || undefined,
        source_type: params?.source_type || undefined,
      },
    })
    const unique = Array.from(
      new Set((Array.isArray(response?.tokens) ? response.tokens : []).map(cleanString).filter(Boolean)),
    )
    return {
      tokens: unique,
      total: Number.isFinite(Number(response?.total)) ? Number(response.total) : unique.length,
    }
  },

  resetAccountState: async (accountId: string) =>
    updateStatusBatch([accountId], STATUS_NORMAL, 'reset'),

  clearAccountCooldown,

  bindGroup: async (accountIdsOrTokens: string[], groupId: string) => {
    const accessTokens = Array.from(new Set(accountIdsOrTokens.map(resolveToken).filter(Boolean)))
    const response = await apiClient.post<
      { access_tokens: string[]; group_id: string },
      BackendAccountMutationResponse
    >('/api/accounts/group', {
      access_tokens: accessTokens,
      group_id: groupId,
    })
    return {
      status: 'ok',
      updated: response.updated || 0,
      group_id: response.group_id || groupId,
      groups: response.groups || [],
      accounts: response.items ? mapAccountsResponse({ items: response.items }, false, false).accounts : [],
    }
  },

  enable: async (accountId: string) =>
    updateStatus(accountId, STATUS_NORMAL),

  disable: async (accountId: string) =>
    updateStatus(accountId, STATUS_DISABLED),

  bulkEnable: (accountIds: string[]) =>
    updateStatusBatch(accountIds, STATUS_NORMAL, 'enable'),

  bulkDisable: (accountIds: string[]) =>
    updateStatusBatch(accountIds, STATUS_DISABLED, 'disable'),

  bulkReset: (accountIds: string[]) =>
    updateStatusBatch(accountIds, STATUS_NORMAL, 'reset'),

  bulkDelete: (accountIds: string[]) =>
    deleteAccountsByIds(accountIds),

  /** 兼容未使用的任务状态与预览降级签名 */
  fetchTaskStatus: (taskId: string) =>
    apiClient.get<never, TaskStatus>(`/api/tasks/${encodeURIComponent(taskId)}`),

  cancelTask: (taskId: string) =>
    apiClient.post<
      never,
      {
        ok: boolean
        task_id: string
        status: string
        cancel_requested?: boolean
        batch_remaining?: number
        tier?: string
      }
    >(`/api/tasks/${encodeURIComponent(taskId)}/cancel`),

  inspectPreview: async (_params: AccountInspectRequest): Promise<AccountInspectPreview> => {
    throw new Error('inspect preview not enabled')
  },
}

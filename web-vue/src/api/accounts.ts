import apiClient from './client'
import type { ProxyGroup } from './proxy'
import { isFireflySourceType } from '@/views/accounts/accountPageShared'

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
  access_token?: string
  backend_status?: string
  email?: string
  display_name?: string
  user_id?: string
  type?: string
  source_type?: string
  proxy?: string
  group_id?: string
  quota?: number
  image_quota_unknown?: boolean
  /** Adobe Firefly credits（total/used/available），后端有则展示 */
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
  /** Firefly: Express 登录 cookie；ChatGPT 列表里可能为空（展示用 access_token 脱敏） */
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
  snlm0e_refreshed_at?: number
  snlm0e_refresh_fail_count?: number
  snlm0e_last_refresh_error?: string
  snlm0e_next_refresh_after?: number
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
  lane_backoff_until?: Partial<Record<AccountLane, number>>
  lane_backoff_reason?: Partial<Record<AccountLane, string>>
  lane_backoff_kind?: Partial<Record<AccountLane, string>>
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

export interface ReverseMonitorLane {
  total: number
  enabled: number
  available: number
}

export interface ReverseMonitor {
  total_accounts: number
  lanes: Record<AccountLane, ReverseMonitorLane>
}

export interface AccountsResponse {
  accounts: Account[]
  total?: number
  all_total?: number
  page?: number
  page_size?: number
}

export interface AccountsBulkResponse {
  status: string
  success_count: number
  errors: string[]
}

export type ReverseLane = AccountLane
export type ReverseAccount = Account
export type ReverseAccountsResponse = AccountsResponse
export type ReverseAccountsBulkResponse = AccountsBulkResponse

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

export interface AccountRefreshProgress {
  total: number
  processed: number
  done: boolean
  error?: string | null
  status_counts?: Record<string, number>
  total_quota?: number
  result?: {
    refreshed?: number
    errors?: Array<{ token?: string; error?: string } | string>
    items?: BackendAccount[]
  } | null
}

/** 账号批量任务档位：底栏 ≤50 light；顶栏范围或 >50 heavy */
export type AccountTaskTier = 'light' | 'heavy'

/** 统一账号任务类型（与后端 TaskManager.task_type 对齐） */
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
  /** 后端主字段；部分接口也回 type */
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

/** GET /api/account-tasks/active 单条快照 */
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
  /** 兼容旧刷新接口 */
  progress_id?: string
}

/** 全局操作范围：selected / filter / channel / all */
export type AccountGlobalScope = 'selected' | 'filter' | 'channel' | 'all'

export type AccountInspectScope = 'filter' | 'channel' | 'all'

export interface AccountInspectRequest {
  scope: AccountInspectScope
  keyword?: string
  status?: string
  group_id?: string
  source_type?: string
}

/** 一键巡检结果（见 04-inspection.md） */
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

/** 巡检预估：单渠道切片（GET /api/accounts/inspect-preview） */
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

/** 巡检预估总览（失败时前端降级不展示） */
export interface AccountInspectPreview {
  total: number
  estimated_delete: number
  estimated_mark: number
  estimated_ok: number
  channels: AccountInspectPreviewChannel[]
}

type BackendAccount = Record<string, any>

type BackendAccountsResponse = {
  items?: BackendAccount[]
  total?: number
  all_total?: number
  page?: number
  page_size?: number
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
type AccountImportCleanupResponse = {
  checked?: number
  abnormal?: number
  removed?: number
}

const DEFAULT_LANES: AccountLane[] = ['fast', 'thinking', 'pro']
const EMPTY_MODEL_IDS: Record<AccountLane, string> = { fast: '', thinking: '', pro: '' }
export const ACCOUNT_BACKEND_STATUS_VALUES = ['正常', '限流', '异常', '禁用'] as const
const STATUS_NORMAL: AccountBackendStatus = '正常'
const STATUS_DISABLED: AccountBackendStatus = '禁用'
const STATUS_LIMITED: AccountBackendStatus = '限流'
const STATUS_INVALID: AccountBackendStatus = '异常'

const accountTokenById = new Map<string, string>()

function cleanString(value: unknown): string {
  return String(value || '').trim()
}

export function normalizeAccountBackendStatus(
  value: unknown,
  fallback: AccountBackendStatus = STATUS_NORMAL,
): AccountBackendStatus {
  const raw = cleanString(value)
  return ACCOUNT_BACKEND_STATUS_VALUES.includes(raw as AccountBackendStatus) ? raw as AccountBackendStatus : fallback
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

function isMaskedToken(value: string): boolean {
  return value.includes('...') || /^\*+$/.test(value)
}

function displayIdForAccount(item: BackendAccount, index: number, usedIds: Set<string>): string {
  const base = (
    cleanString(item.email)
    || cleanString(item.user_id)
    || cleanString(item.account_id)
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
      status_reason: '已检测到鉴权异常，已进入统一异常处理流程。',
      status_reason_code: 'account_invalid',
      last_error_kind: 'auth_invalid',
    }
  }

  if (rawStatus === STATUS_LIMITED) {
    return {
      enabled: true,
      status: 'cooling',
      status_reason: '远程确认图片额度已用完',
      status_reason_code: 'image_quota_exhausted',
      last_error_kind: 'quota_exhausted',
    }
  }

  return {
    enabled: true,
    status: 'ready',
    status_reason: lastRefreshError || (!imageQuotaUnknown && quota <= 0 ? '本地额度待远程刷新，以请求前预检结果为准' : ''),
    status_reason_code: '',
    last_error_kind: lastRefreshError ? 'upstream_error' : '',
  }
}

function normalizeCredits(raw: unknown): AccountCredits | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined
  const source = raw as Record<string, unknown>
  const total = Number(source.total)
  const used = Number(source.used)
  const available = Number(source.available)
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

function mapBackendAccount(item: BackendAccount, index: number, usedIds: Set<string>): Account {
  const accessToken = cleanString(item.access_token || item.accessToken)
  const id = displayIdForAccount(item, index, usedIds)
  if (accessToken) accountTokenById.set(id, accessToken)

  const quota = Math.max(0, Number(item.quota ?? 0) || 0)
  const imageQuotaUnknown = Boolean(item.image_quota_unknown)
  const rawStatus = cleanString(item.status)
  const status = backendStatusToFrontend(item)
  const createdAt = toTimestampSeconds(item.created_at)
  const updatedAt = toTimestampSeconds(item.updated_at || item.last_used_at || item.created_at)
  const restoreAt = toTimestampSeconds(item.restore_at || item.quota_restore_at || item.reset_at)
  const lastRefreshError = cleanString(item.last_refresh_error || item.last_token_refresh_error)
  const type = cleanString(item.type || item.plan_type || 'free')
  const sourceType = cleanString(item.source_type || 'web')
  const email = cleanString(item.email)
  const displayName = cleanString(item.display_name || item.displayName)
  const userId = cleanString(item.user_id || item.account_id)
  const realCookie = cleanString(item.cookie)
  const credits = normalizeCredits(item.credits || item.credits_balance)

  return {
    id,
    access_token: accessToken,
    backend_status: rawStatus || STATUS_NORMAL,
    email,
    display_name: displayName,
    user_id: userId,
    type,
    source_type: sourceType,
    proxy: cleanString(item.proxy),
    group_id: cleanString(item.group_id),
    quota,
    image_quota_unknown: imageQuotaUnknown,
    credits,
    name: displayName || email || `${type} / ${sourceType}`,
    // Firefly 保留真实 cookie；ChatGPT 不把脱敏 token 塞进 cookie 字段，展示走 access_token
    cookie: realCookie,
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
    daily_usage: { fast: 0, thinking: 0, pro: 0, image: 0, music: 0, video: 0 },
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
  group_id?: string
  /** 渠道筛选：all | chatgpt | firefly；由后端过滤，避免分页失真 */
  source_type?: 'all' | 'chatgpt' | 'firefly' | string
}

function mapAccountsResponse(response: BackendAccountsResponse): AccountsResponse {
  accountTokenById.clear()
  const usedIds = new Set<string>()
  const accounts = (response.items || []).map((item, index) => mapBackendAccount(item, index, usedIds))
  return {
    accounts,
    total: Number.isFinite(Number(response.total)) ? Number(response.total) : accounts.length,
    all_total: Number.isFinite(Number(response.all_total)) ? Number(response.all_total) : undefined,
    page: Number.isFinite(Number(response.page)) ? Number(response.page) : undefined,
    page_size: Number.isFinite(Number(response.page_size)) ? Number(response.page_size) : undefined,
  }
}

function resolveToken(accountIdOrToken: string): string {
  const value = cleanString(accountIdOrToken)
  return accountTokenById.get(value) || value
}

function payloadToken(payload: Partial<Account>): string {
  const mappedToken = payload.id ? accountTokenById.get(payload.id) : ''
  const candidate = cleanString(payload.access_token || mappedToken)
  if (candidate && !isMaskedToken(candidate)) return candidate
  return mappedToken || ''
}

function payloadCookie(payload: Partial<Account>): string {
  const candidate = cleanString(payload.cookie)
  if (!candidate || isMaskedToken(candidate)) return ''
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

function accountFromPayload(payload: Partial<Account>) {
  const sourceType = cleanString(payload.source_type) || 'web'
  const isFirefly = isFireflySourceType(sourceType)
  const accessToken = payloadToken(payload)
  const cookie = payloadCookie(payload)

  if (isFirefly) {
    if (!cookie && !accessToken) {
      throw new Error('请填写 Adobe Express Cookie（或已有 access token）')
    }
    return {
      ...(accessToken ? { access_token: accessToken } : {}),
      ...(cookie ? { cookie } : {}),
      type: cleanString(payload.type) || 'firefly',
      source_type: 'firefly',
      proxy: payload.proxy,
      group_id: payload.group_id,
      quota: payload.quota,
      status: backendStatusForPayload(payload),
    }
  }

  if (!accessToken) {
    throw new Error('请填写 access token')
  }
  return {
    access_token: accessToken,
    type: payload.type,
    source_type: sourceType,
    proxy: payload.proxy,
    group_id: payload.group_id,
    quota: payload.quota,
    status: backendStatusForPayload(payload),
  }
}

async function refreshAndPoll(accessTokens: string[]) {
  const start = await apiClient.post<{ access_tokens: string[] }, { progress_id: string }>(
    '/api/accounts/refresh',
    { access_tokens: accessTokens },
  )
  const progressId = cleanString(start.progress_id)
  if (!progressId) return { status: 'ok' }

  const deadline = Date.now() + 60_000
  while (Date.now() < deadline) {
    const progress = await apiClient.get<never, AccountRefreshProgress>(
      `/api/accounts/refresh/progress/${encodeURIComponent(progressId)}`,
    )
    const legacyProgress = progress as AccountRefreshProgress & { status?: string; finished?: boolean }
    if (progress.done || legacyProgress.status === 'done' || legacyProgress.finished) {
      if (progress.error) throw new Error(String(progress.error))
      const errors = Array.isArray(progress?.result?.errors) ? progress.result.errors : []
      if (errors.length) {
        const first = errors[0]
        const message = typeof first === 'string'
          ? first
          : [first?.token, first?.error].map(cleanString).filter(Boolean).join(': ')
        throw new Error(message || `账号刷新失败，共 ${errors.length} 个错误`)
      }
      return { status: 'ok', progress }
    }
    await new Promise((resolve) => window.setTimeout(resolve, 800))
  }
  throw new Error('刷新进度超时，请稍后重新打开列表查看结果')
}

async function refreshAndPollWithProgress(
  accountIdsOrTokens: string[],
  onProgress?: (progress: AccountRefreshProgress) => void,
  options?: { all?: boolean },
) {
  const accessTokens = Array.from(new Set(accountIdsOrTokens.map(resolveToken).filter(Boolean)))
  if (!accessTokens.length && !options?.all) {
    throw new Error('没有可刷新的 access token')
  }

  const start = await apiClient.post<{ access_tokens: string[] }, { progress_id: string }>(
    '/api/accounts/refresh',
    { access_tokens: accessTokens },
  )
  const progressId = cleanString(start.progress_id)
  if (!progressId) {
    return { status: 'ok', progress: null as AccountRefreshProgress | null }
  }

  const deadline = Date.now() + (
    options?.all ? 12 * 60 * 60 * 1000 : Math.max(90_000, accessTokens.length * 15_000)
  )
  while (Date.now() < deadline) {
    const progress = await apiClient.get<never, AccountRefreshProgress>(
      `/api/accounts/refresh/progress/${encodeURIComponent(progressId)}`,
    )
    onProgress?.(progress)
    if (progress.done || progress.error) {
      if (progress.error) throw new Error(String(progress.error))
      return { status: 'ok', progress }
    }
    await new Promise((resolve) => window.setTimeout(resolve, 900))
  }

  throw new Error('刷新进度超时，请稍后重新打开列表查看结果')
}

async function updateStatus(accountId: string, status: string) {
  const accessToken = resolveToken(accountId)
  const response = await apiClient.post<
    { access_token: string; status: string },
    BackendAccountMutationResponse
  >('/api/accounts/update', { access_token: accessToken, status })
  return {
    status: 'ok',
    account: response.item ? mapBackendAccount(response.item, 0, new Set()) : undefined,
  }
}

async function updateStatusBatch(accountIdsOrTokens: string[], status: string) {
  const accessTokens = Array.from(new Set(accountIdsOrTokens.map(resolveToken).filter(Boolean)))
  if (!accessTokens.length) {
    return { status: 'ok', success_count: 0, errors: [] as string[] }
  }
  const response = await apiClient.post<
    { access_tokens: string[]; status: string },
    BackendAccountMutationResponse
  >('/api/accounts/batch-update', { access_tokens: accessTokens, status })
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
  for (const accountId of accountIdsOrTokens) accountTokenById.delete(accountId)
  return {
    status: 'ok',
    success_count: Number(response.removed || 0),
    errors: Array.isArray(response.errors)
      ? response.errors.map((item) => (typeof item === 'string' ? item : String(item.error || item.token || ''))).filter(Boolean)
      : [],
  }
}

export const accountsApi = {
  list: async (params?: AccountListParams) => {
    const response = await apiClient.get<never, BackendAccountsResponse>('/api/accounts', {
      params: params || undefined,
    })
    return mapAccountsResponse(response)
  },

  listGroups: () =>
    apiClient.get<never, { groups: AccountGroup[]; proxy_groups?: ProxyGroup[] }>('/api/account-groups'),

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
    const account = accountFromPayload(payload) as Record<string, unknown>
    const existingToken = payload.id ? accountTokenById.get(payload.id) : ''
    const nextAccessToken = cleanString(account.access_token)
    const isFirefly = isFireflySourceType(account.source_type)
    if (existingToken && nextAccessToken && existingToken === nextAccessToken && !isFirefly) {
      const response = await apiClient.post<
        {
          access_token: string
          type?: string
          source_type?: string
          status?: string
          quota?: number
          proxy?: string
          group_id?: string
          cookie?: string
        },
        BackendAccountMutationResponse
      >('/api/accounts/update', {
        access_token: existingToken,
        type: account.type as string | undefined,
        source_type: account.source_type as string | undefined,
        status: account.status as string | undefined,
        quota: account.quota as number | undefined,
        proxy: account.proxy as string | undefined,
        group_id: account.group_id as string | undefined,
        ...(account.cookie ? { cookie: cleanString(account.cookie) } : {}),
      })
      return {
        status: 'ok',
        account: response.item ? mapBackendAccount(response.item, 0, new Set()) : undefined,
      }
    }

    // Firefly 更新：优先走 update（有 access_token 时），否则走新增导入
    if (existingToken && isFirefly) {
      const response = await apiClient.post<
        {
          access_token: string
          type?: string
          source_type?: string
          status?: string
          quota?: number
          proxy?: string
          group_id?: string
          cookie?: string
        },
        BackendAccountMutationResponse
      >('/api/accounts/update', {
        access_token: existingToken,
        type: account.type as string | undefined,
        source_type: 'firefly',
        status: account.status as string | undefined,
        quota: account.quota as number | undefined,
        proxy: account.proxy as string | undefined,
        group_id: account.group_id as string | undefined,
        ...(account.cookie ? { cookie: cleanString(account.cookie) } : {}),
      })
      return {
        status: 'ok',
        account: response.item ? mapBackendAccount(response.item, 0, new Set()) : undefined,
      }
    }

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
      accounts: [account],
      // Firefly 走 IMS，禁止默认 ChatGPT refresh
      refresh: isFirefly ? false : true,
      return_items: true,
    })
    const mapped = mapAccountsResponse({ items: response.items || [] })
    const matched = mapped.accounts.find((item) => (
      (nextAccessToken && item.access_token === nextAccessToken)
      || (cleanString(account.cookie) && item.cookie === cleanString(account.cookie))
    ))
    return { status: 'ok', account: matched || mapped.accounts[0] }
  },

  importAccounts: async (
    accountPayloads: AccountImportPayload[],
    fallbackSourceType = 'manual',
    options: AccountImportOptions = {},
  ) => {
    const deduped = new Map<string, AccountImportPayload>()
    for (const payload of accountPayloads) {
      if (!payload || typeof payload !== 'object') continue
      const sourceType = cleanString(payload.source_type) || fallbackSourceType
      // Firefly 用 cookie 作主键；ChatGPT 用 access_token。避免把 cookie 误塞进 access_token
      let nextPayload: AccountImportPayload
      try {
        nextPayload = {
          ...accountFromPayload({
            ...payload,
            source_type: sourceType,
            backend_status: cleanString(payload.status) || STATUS_NORMAL,
          } as Partial<Account>),
        } as AccountImportPayload
      } catch {
        continue
      }
      const dedupeKey = isFireflySourceType(sourceType)
        ? cleanString(nextPayload.cookie || nextPayload.access_token)
        : cleanString(nextPayload.access_token)
      if (!dedupeKey) continue
      deduped.set(dedupeKey, nextPayload)
    }
    const accounts = Array.from(deduped.values())
    if (!accounts.length) {
      return { status: 'ok', added: 0, skipped: 0, refreshed: 0, errors: [] as string[] }
    }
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
      refresh: options.refresh ?? true,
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
    const accounts = Array.from(new Set(tokens.map((token) => cleanString(token)).filter(Boolean)))
      .map((accessToken) => ({
        access_token: accessToken,
        type: 'free',
        source_type: sourceType,
        status: STATUS_NORMAL,
      }))
    return accountsApi.importAccounts(accounts, sourceType)
  },

  cleanupImportedAbnormalAccounts: async (tokens: string[], remove = false) => {
    const accessTokens = Array.from(new Set(tokens.map((token) => cleanString(token)).filter(Boolean)))
    if (!accessTokens.length) {
      return { status: 'ok', checked: 0, abnormal: 0, removed: 0 }
    }
    const response = await apiClient.post<
      { access_tokens: string[]; remove: boolean },
      AccountImportCleanupResponse
    >('/api/accounts/import-cleanup', {
      access_tokens: accessTokens,
      remove,
    })
    return {
      status: 'ok',
      checked: Number(response.checked || 0),
      abnormal: Number(response.abnormal || 0),
      removed: Number(response.removed || 0),
    }
  },

  delete: async (accountId: string) => {
    await deleteAccountsByIds([accountId])
    accountTokenById.delete(accountId)
    return { status: 'ok', deleted: accountId }
  },

  refreshToken: async (accountId: string) => {
    await refreshAndPoll([resolveToken(accountId)])
    return { status: 'ok', account: undefined as unknown as Account }
  },

  refreshAccountsWithProgress: (
    accountIdsOrTokens: string[],
    onProgress?: (progress: AccountRefreshProgress) => void,
  ) => refreshAndPollWithProgress(accountIdsOrTokens, onProgress),

  refreshAllAccountsWithProgress: (
    onProgress?: (progress: AccountRefreshProgress) => void,
  ) => refreshAndPollWithProgress([], onProgress, { all: true }),

  /**
   * 刷新任务化提交：带 tier。
   * 新后端返回 task_id；旧后端仍可能只回 progress_id（前端走兼容轮询）。
   */
  submitRefreshTask: async (
    accountIdsOrTokens: string[],
    tier: AccountTaskTier = 'heavy',
  ): Promise<AccountTaskSubmitResult> => {
    const accessTokens = Array.from(new Set(accountIdsOrTokens.map(resolveToken).filter(Boolean)))
    const response = await apiClient.post<
      { access_tokens: string[]; tier: AccountTaskTier },
      AccountTaskSubmitResult
    >('/api/accounts/refresh', { access_tokens: accessTokens, tier })
    return {
      task_id: cleanString(response?.task_id),
      progress_id: cleanString(response?.progress_id),
      total: Number(response?.total || accessTokens.length) || accessTokens.length,
      tier: response?.tier || tier,
    }
  },

  /** 删除任务化提交（后端分批 + 批边界 cancel） */
  submitDeleteTask: (
    accountIdsOrTokens: string[],
    tier: AccountTaskTier = 'light',
  ) => {
    const tokens = Array.from(new Set(accountIdsOrTokens.map(resolveToken).filter(Boolean)))
    return apiClient.post<{ tokens: string[]; tier: AccountTaskTier }, AccountTaskSubmitResult>(
      '/api/accounts/delete-batch',
      { tokens, tier },
    )
  },

  /** 启用/禁用/重置任务化提交 */
  submitStatusTask: (
    accountIdsOrTokens: string[],
    action: 'enable' | 'disable' | 'reset',
    tier: AccountTaskTier = 'light',
  ) => {
    const tokens = Array.from(new Set(accountIdsOrTokens.map(resolveToken).filter(Boolean)))
    return apiClient.post<
      { tokens: string[]; action: string; tier: AccountTaskTier },
      AccountTaskSubmitResult
    >('/api/accounts/status-batch', { tokens, action, tier })
  },

  fetchTaskStatus: (taskId: string) =>
    apiClient.get<never, TaskStatus>(`/api/tasks/${encodeURIComponent(taskId)}`),

  /** 请求取消后台任务（批边界停止；返回含 batch_remaining） */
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

  /** 进账号页恢复：heavy/light 各至多一条进行中任务 */
  fetchActiveAccountTasks: () =>
    apiClient.get<never, AccountActiveTasksResponse>('/api/account-tasks/active'),

  fetchRunningTasks: () =>
    apiClient.get<never, { tasks: TaskStatus[] }>('/api/tasks'),

  exportAccounts: (accountIdsOrTokens: string[], format: 'json' | 'zip' = 'json') =>
    apiClient.post<{ access_tokens: string[]; format: 'json' | 'zip' }, Blob>('/api/accounts/export', {
      access_tokens: Array.from(new Set(accountIdsOrTokens.map(resolveToken).filter(Boolean))),
      format,
    }, {
      responseType: 'blob',
    }),

  /** 按筛选返回全部账号 token（无分页上限），供全局批量操作拉 id */
  fetchAccountIds: async (params?: AccountListParams) => {
    const response = await apiClient.get<never, { tokens?: string[]; total?: number }>('/api/accounts/ids', {
      params: {
        keyword: params?.keyword || undefined,
        status: params?.status || undefined,
        group_id: params?.group_id || undefined,
        source_type: params?.source_type || undefined,
      },
    })
    const tokens = Array.isArray(response?.tokens)
      ? response.tokens.map((token) => cleanString(token)).filter(Boolean)
      : []
    return {
      tokens: Array.from(new Set(tokens)),
      total: Number.isFinite(Number(response?.total)) ? Number(response.total) : tokens.length,
    }
  },

  /** 一键巡检：scope + 筛选 → task_id；固定 heavy 档位 */
  inspectAccounts: (payload: AccountInspectRequest & { tier?: AccountTaskTier }) =>
    apiClient.post<
      AccountInspectRequest & { tier?: AccountTaskTier },
      AccountTaskSubmitResult
    >('/api/accounts/inspect', {
      scope: payload.scope,
      keyword: payload.keyword ?? '',
      status: payload.status ?? 'all',
      group_id: payload.group_id ?? 'all',
      source_type: payload.source_type ?? 'all',
      tier: payload.tier ?? 'heavy',
    }),

  /**
   * 巡检后果预估（只读）。
   * 404/失败由调用方吞掉并降级：不展示预估区。
   */
  inspectPreview: async (params: AccountInspectRequest): Promise<AccountInspectPreview> => {
    const response = await apiClient.get<never, AccountInspectPreview>('/api/accounts/inspect-preview', {
      params: {
        scope: params.scope,
        keyword: params.keyword ?? '',
        status: params.status ?? 'all',
        group_id: params.group_id ?? 'all',
        source_type: params.source_type ?? 'all',
      },
    })
    const channels = Array.isArray(response?.channels)
      ? response.channels.map((item) => ({
          id: String(item?.id || '').trim(),
          name: String(item?.name || item?.id || '').trim(),
          count: Number(item?.count) || 0,
          probe_available: Boolean(item?.probe_available),
          auto_remove_invalid: Boolean(item?.auto_remove_invalid),
          auto_remove_invalid_source: String(item?.auto_remove_invalid_source || 'global'),
          auto_remove_exhausted: Boolean(item?.auto_remove_exhausted),
          auto_remove_exhausted_source: String(item?.auto_remove_exhausted_source || 'global'),
          estimated_delete: Number(item?.estimated_delete) || 0,
          estimated_mark: Number(item?.estimated_mark) || 0,
          estimated_ok: Number(item?.estimated_ok) || 0,
        })).filter((item) => item.id)
      : []
    return {
      total: Number(response?.total) || 0,
      estimated_delete: Number(response?.estimated_delete) || 0,
      estimated_mark: Number(response?.estimated_mark) || 0,
      estimated_ok: Number(response?.estimated_ok) || 0,
      channels,
    }
  },

  resetAccountState: async (accountId: string) => {
    return updateStatus(accountId, STATUS_NORMAL)
  },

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
      accounts: response.items ? mapAccountsResponse({ items: response.items }).accounts : [],
    }
  },

  enable: async (accountId: string) =>
    updateStatus(accountId, STATUS_NORMAL),

  disable: async (accountId: string) =>
    updateStatus(accountId, STATUS_DISABLED),

  bulkEnable: (accountIds: string[]) =>
    updateStatusBatch(accountIds, STATUS_NORMAL),

  bulkDisable: (accountIds: string[]) =>
    updateStatusBatch(accountIds, STATUS_DISABLED),

  bulkDelete: (accountIds: string[]) =>
    deleteAccountsByIds(accountIds),

  resolveCookie: async (_cookie: string) => ({
    status: 'unsupported',
    snlm0e: '',
    model_ids: { ...EMPTY_MODEL_IDS },
  }),
}

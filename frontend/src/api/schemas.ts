import { z } from 'zod'
import type {
  AccountBatchUpdateResult,
  AccountClearCooldownResult,
  AccountCreateBatchResult,
  AccountDeleteResult,
  AccountGroupBindResult,
  AccountGroupDeleteResult,
  AccountGroupDetail,
  AccountGroupsCatalog,
  AccountGroupSaveResult,
  AccountProbeResult,
  AccountRecord,
  AccountRefreshResult,
  AccountUpdateResult,
  AccountUsageEntry,
  AccountUsageSnapshot,
  ApiKeyDeleteResult,
  ApiKeyListSnapshot,
  ApiKeyMutationResult,
  ApiKeyRecord,
  ApiKeyRouteId,
  ApiKeyUsageSummary,
  ConsoleTaskCancelResult,
  ConsoleTaskSnapshot,
  MonitorCallRecord,
  MonitorRealtimeSnapshot,
  MonitorStageEvent,
  OpaqueAccountIdsResult,
  OverviewStatsBucket,
  OverviewStatsBucketChannel,
  OverviewStatsChannelItem,
  OverviewStatsCoverage,
  OverviewStatsModelItem,
  OverviewStatsModelSeries,
  OverviewStatsRange,
  OverviewStatsSnapshot,
  OverviewStatsTotals,
  ProxyAggregateSnapshot,
  ProxyClearanceMode,
  ProxyEgressMode,
  ProxyGroupDeleteResult,
  ProxyGroupOption,
  ProxyGroupRecord,
  ProxyGroupSaveResult,
  ProxyGroupsListSnapshot,
  ProxyGroupStrategy,
  ProxyNodeRecord,
  ProxyProfileDeleteResult,
  ProxyProfileRecord,
  ProxyProfileSaveResult,
  ProxyProfilesListSnapshot,
  ProxyPublicAccountGroupView,
  ProxyPublicClearanceSettings,
  ProxyPublicGroupView,
  ProxyPublicNamedProfileView,
  ProxyPublicNodeHealth,
  ProxyPublicRuntimeConfig,
  ProxyRuntimeSnapshot,
  ProxyRuntimeStatusView,
  ProxySettingsRuntimeClearanceSlice,
  ProxySettingsRuntimeSlice,
  ProxySettingsSnapshot,
  ProxySettingsUpdateResult,
  SettingsApplyMode,
} from '@/contracts/console'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import type { components } from './schema'

// 保留与生成类型文件的显式编译期关联，确保传输层枚举与边界保持同步
export type WireSetupStatusResponse = components['schemas']['SetupStatusResponse']
export type WireAuthStatusResponse = components['schemas']['AuthStatusResponse']
export type WireAdminLoginResponse = components['schemas']['AdminLoginResponse']
export type WireChannelsResponse = components['schemas']['ChannelsResponse']
export type WireAccountPoolSummaryResponse =
  components['schemas']['AccountPoolSummaryResponse']
export type WireAccountsListResponse =
  components['schemas']['AccountsListResponse']
export type WireAccountGroupsResponse =
  components['schemas']['AccountGroupsResponse']
export type WireLogsListResponse = components['schemas']['LogsListResponse']
export type WireErrorDetailEnvelope =
  components['schemas']['ErrorDetailEnvelope']
export type WireOverviewStatsResponse =
  components['schemas']['OverviewStatsResponse']
export type WireMonitorRealtimeResponse =
  components['schemas']['MonitorRealtimeResponse']
export type WireMonitorRealtimeDetailResponse =
  components['schemas']['MonitorRealtimeDetailResponse']
export type WireAccountIdsOpaqueResponse =
  components['schemas']['AccountIdsOpaqueResponse']
export type WireAccountCreateResponse =
  components['schemas']['AccountCreateResponse']
export type WireAccountUpdateResponse =
  components['schemas']['AccountUpdateResponse']
export type WireAccountDeleteResponse =
  components['schemas']['AccountDeleteResponse']
export type WireAccountBatchUpdateResponse =
  components['schemas']['AccountBatchUpdateResponse']
export type WireAccountGroupBindResponse =
  components['schemas']['AccountGroupBindResponse']
export type WireAccountGroupUpsertResponse =
  components['schemas']['AccountGroupUpsertResponse']
export type WireAccountGroupDeleteResponse =
  components['schemas']['AccountGroupDeleteResponse']
export type WireAccountClearCooldownResponse =
  components['schemas']['AccountClearCooldownResponse']
export type WireAccountRefreshResponse =
  components['schemas']['AccountRefreshResponse']
export type WireAccountProbeResponse =
  components['schemas']['AccountProbeResponse']
export type WireChannelUsageListResponse =
  components['schemas']['ChannelUsageListResponse']
export type WireTasksListResponse = components['schemas']['TasksListResponse']
export type WireTaskSnapshot = components['schemas']['TaskSnapshot']
export type WireTaskCancelResponse =
  components['schemas']['TaskCancelResponse']
export type WireAPIKeysListResponse =
  components['schemas']['APIKeysListResponse']
export type WireAPIKeyPublicItem = components['schemas']['APIKeyPublicItem']
export type WireAPIKeySecretWriteResponse =
  components['schemas']['APIKeySecretWriteResponse']
export type WireAPIKeyUpdateResponse =
  components['schemas']['APIKeyUpdateResponse']
export type WireAPIKeyDeleteResponse =
  components['schemas']['APIKeyDeleteResponse']
export type WireProxyRegistrySnapshotResponse =
  components['schemas']['ProxyRegistrySnapshotResponse']
export type WireProxyRuntimeResponse =
  components['schemas']['ProxyRuntimeResponse']
export type WireProxyGroupsListResponse =
  components['schemas']['ProxyGroupsListResponse']
export type WireProxyGroupUpsertResponse =
  components['schemas']['ProxyGroupUpsertResponse']
export type WireProxyProfilesListResponse =
  components['schemas']['ProxyProfilesListResponse']
export type WireProxyProfileUpsertResponse =
  components['schemas']['ProxyProfileUpsertResponse']
export type WireProxyDeleteResponse =
  components['schemas']['ProxyDeleteResponse']
export type WireAdminSettingsGetResponse =
  components['schemas']['AdminSettingsGetResponse']
export type WireAdminSettingsUpdateResponse =
  components['schemas']['AdminSettingsUpdateResponse']

export const DATABASE_BACKENDS = ['sqlite', 'mysql', 'postgres'] as const
export type SetupDatabaseBackend = (typeof DATABASE_BACKENDS)[number]

export const RETAINED_CHANNELS = ['chatgpt', 'vivify', 'igly'] as const
export type RetainedChannelId = (typeof RETAINED_CHANNELS)[number]

export const ACCOUNT_ROUTE_LINES = ['web', 'codex', 'vivify', 'igly'] as const
export type AccountRouteLine = (typeof ACCOUNT_ROUTE_LINES)[number]

export const EFFECTIVE_STATUSES = [
  'normal',
  'limited',
  'abnormal',
  'disabled',
] as const
export type AccountEffectiveStatus = (typeof EFFECTIVE_STATUSES)[number]

export const ACCOUNT_REASON_CODES = [
  'account_disabled',
  'account_incomplete',
  'account_abnormal',
  'account_invalid',
  'snlm0e_refresh_failed',
  'parse_failure',
  'upstream_error',
  'account_verification_required',
  'image_cooldown',
  'upload_cooldown',
  'lane_backoff',
  'rate_limited',
  'image_quota_exhausted',
  'image_generation_unavailable',
  'credits_insufficient',
  'quota_exhausted',
  'normal',
] as const
export type AccountKnownReasonCode = (typeof ACCOUNT_REASON_CODES)[number]
export type AccountReasonCode = AccountKnownReasonCode | 'unknown'

const ACCOUNT_REASON_CODE_SET = new Set<string>(ACCOUNT_REASON_CODES)
const RETAINED_CHANNEL_SET = new Set<string>(RETAINED_CHANNELS)

const nonEmptyTrimmedStringSchema = z
  .string()
  .refine((val) => val.trim().length > 0, { message: '不能为空白字符串' })

const nonNegIntSchema = z
  .number()
  .int()
  .min(0)
  .refine(Number.isSafeInteger, 'must be a safe integer')
const posIntSchema = z.number().int().min(1)

const isoTimestampSchema = z.string().refine(
  (val) => val.trim().length > 0 && !Number.isNaN(Date.parse(val)),
  { message: '必须是合法的 ISO 时间字符串' },
)

const databaseBackendSchema = z.enum(DATABASE_BACKENDS)
const meterKindSchema = z.enum(['quota', 'credits'])
const effectiveStatusSchema = z.enum(EFFECTIVE_STATUSES)

// ---------------------------------------------------------------------------
// 1. 首装状态与提交响应（GET/POST /auth/setup）
// ---------------------------------------------------------------------------

export interface SetupDatabaseViewDto {
  backend: SetupDatabaseBackend
  backendManagedByEnv: boolean
  dsnManagedByEnv: boolean
  supportedBackends: SetupDatabaseBackend[]
}

export type SetupStatusDto =
  | {
      state: 'installed'
      installed: true
      needsSetup: false
      interrupted: false
    }
  | {
      state: 'interrupted'
      installed: false
      needsSetup: false
      interrupted: true
    }
  | {
      state: 'needs_setup'
      installed: false
      needsSetup: true
      interrupted: false
      database: SetupDatabaseViewDto
    }

const setupDatabaseViewWireSchema = z.object({
  backend: databaseBackendSchema,
  backend_managed_by_env: z.boolean(),
  dsn_managed_by_env: z.boolean(),
  supported_backends: z.array(databaseBackendSchema).min(1),
})

export const setupStatusWireSchema = z
  .object({
    installed: z.boolean(),
    needs_setup: z.boolean(),
    interrupted: z.boolean().optional(),
    database: setupDatabaseViewWireSchema.optional(),
  })
  .superRefine((data, ctx) => {
    const isInterrupted = data.interrupted === true

    if (data.installed && data.needs_setup) {
      ctx.addIssue({
        code: 'custom',
        path: ['needs_setup'],
        message: 'installed 与 needs_setup 不能同时为 true',
      })
    }
    if (data.installed && isInterrupted) {
      ctx.addIssue({
        code: 'custom',
        path: ['interrupted'],
        message: 'installed 与 interrupted 不能同时为 true',
      })
    }
    if (data.needs_setup && isInterrupted) {
      ctx.addIssue({
        code: 'custom',
        path: ['interrupted'],
        message: 'needs_setup 与 interrupted 不能同时为 true',
      })
    }
    if (!data.installed && !data.needs_setup && !isInterrupted) {
      ctx.addIssue({
        code: 'custom',
        path: ['interrupted'],
        message: '未安装且非待安装态必须显式标记 interrupted=true',
      })
    }
    if (data.needs_setup) {
      if (!data.database) {
        ctx.addIssue({
          code: 'custom',
          path: ['database'],
          message: 'needs_setup=true 时必须返回 database 配置视图',
        })
      } else if (!data.database.supported_backends.includes(data.database.backend)) {
        ctx.addIssue({
          code: 'custom',
          path: ['database', 'backend'],
          message: '默认数据库 backend 必须包含在 supported_backends 中',
        })
      }
    }
  })

export function parseSetupStatusResponse(raw: unknown): SetupStatusDto {
  const parsed = setupStatusWireSchema.parse(raw)
  if (parsed.installed) {
    return {
      state: 'installed',
      installed: true,
      needsSetup: false,
      interrupted: false,
    }
  }
  if (parsed.interrupted === true) {
    return {
      state: 'interrupted',
      installed: false,
      needsSetup: false,
      interrupted: true,
    }
  }
  const db = parsed.database!
  const uniqueBackends = Array.from(new Set(db.supported_backends))
  return {
    state: 'needs_setup',
    installed: false,
    needsSetup: true,
    interrupted: false,
    database: {
      backend: db.backend,
      backendManagedByEnv: db.backend_managed_by_env,
      dsnManagedByEnv: db.dsn_managed_by_env,
      supportedBackends: uniqueBackends,
    },
  }
}

export interface SetupSubmitResultDto {
  ok: true
  installed: true
  needsSetup: false
}

export const setupSubmitResponseWireSchema = z.object({
  ok: z.literal(true),
  installed: z.literal(true),
  needs_setup: z.literal(false),
})

export function parseSetupSubmitResponse(raw: unknown): SetupSubmitResultDto {
  setupSubmitResponseWireSchema.parse(raw)
  return {
    ok: true,
    installed: true,
    needsSetup: false,
  }
}

// ---------------------------------------------------------------------------
// 2. 会话状态、登录、退出与改密响应
// ---------------------------------------------------------------------------

export type AuthStatusDto =
  | {
      ok: false
      authenticated: false
    }
  | {
      ok: true
      authenticated: true
      csrfToken: string
      version: string
    }

export const authStatusWireSchema = z.discriminatedUnion('authenticated', [
  z.object({
    ok: z.literal(false),
    authenticated: z.literal(false),
  }),
  z.object({
    ok: z.literal(true),
    authenticated: z.literal(true),
    csrf_token: nonEmptyTrimmedStringSchema,
    version: nonEmptyTrimmedStringSchema,
  }),
])

export function parseAuthStatusResponse(raw: unknown): AuthStatusDto {
  const parsed = authStatusWireSchema.parse(raw)
  if (!parsed.authenticated) {
    return {
      ok: false,
      authenticated: false,
    }
  }
  return {
    ok: true,
    authenticated: true,
    csrfToken: parsed.csrf_token.trim(),
    version: parsed.version.trim(),
  }
}

export interface LoginResultDto {
  ok: true
  authenticated: true
  csrfToken: string
  version: string
}

export const loginResponseWireSchema = z.object({
  ok: z.literal(true),
  authenticated: z.literal(true),
  csrf_token: nonEmptyTrimmedStringSchema,
  version: nonEmptyTrimmedStringSchema,
})

export function parseLoginResponse(raw: unknown): LoginResultDto {
  const parsed = loginResponseWireSchema.parse(raw)
  return {
    ok: true,
    authenticated: true,
    csrfToken: parsed.csrf_token.trim(),
    version: parsed.version.trim(),
  }
}

export interface OkResultDto {
  ok: true
}

export const okResponseWireSchema = z.object({
  ok: z.literal(true),
})

export function parseOkResponse(raw: unknown): OkResultDto {
  okResponseWireSchema.parse(raw)
  return { ok: true }
}

// ---------------------------------------------------------------------------
// 3. 渠道目录与全池汇总（GET /api/channels、GET /api/accounts/summary）
// ---------------------------------------------------------------------------

export interface ChannelDirectoryItemDto {
  id: string
  name: string
  shortName: string
  enabled: boolean
  meterKind: 'quota' | 'credits'
  credentialType: string
  capabilities: string[]
  imageFamilies: string[]
  imageModels: string[]
  accountCount: number
  healthyCount: number
  normalCount: number
  creditsTotal?: number
}

export interface ChannelsResponseDto {
  channels: ChannelDirectoryItemDto[]
}

const channelPublicItemWireSchema = z.object({
  id: nonEmptyTrimmedStringSchema,
  name: z.string(),
  short_name: z.string(),
  enabled: z.boolean(),
  meter_kind: meterKindSchema,
  credential_type: z.string(),
  capabilities: z.array(z.string()),
  image_families: z.array(z.string()),
  image_models: z.array(z.string()),
  account_count: nonNegIntSchema,
  healthy_count: nonNegIntSchema,
  normal_count: nonNegIntSchema,
  credits_total: nonNegIntSchema.optional(),
})

export const channelsResponseWireSchema = z.object({
  channels: z.array(channelPublicItemWireSchema),
})

export function parseChannelsResponse(raw: unknown): ChannelsResponseDto {
  const parsed = channelsResponseWireSchema.parse(raw)
  return {
    channels: parsed.channels.map((ch) => {
      const item: ChannelDirectoryItemDto = {
        id: ch.id.trim(),
        name: ch.name,
        shortName: ch.short_name,
        enabled: ch.enabled,
        meterKind: ch.meter_kind,
        credentialType: ch.credential_type,
        capabilities: [...ch.capabilities],
        imageFamilies: [...ch.image_families],
        imageModels: [...ch.image_models],
        accountCount: ch.account_count,
        healthyCount: ch.healthy_count,
        normalCount: ch.normal_count,
      }
      if (ch.credits_total !== undefined) {
        item.creditsTotal = ch.credits_total
      }
      return item
    }),
  }
}

export interface StatusCountsDto {
  normal: number
  limited: number
  abnormal: number
  disabled: number
}

export interface ChannelAccountSummaryDto {
  channelId: string
  meter: 'quota' | 'credits'
  total: number
  byStatus: StatusCountsDto
  quotaTotal?: number
  creditsTotal?: number
  unlimitedQuotaCount?: number
  unknownQuotaCount: number
  zeroQuotaCount?: number
}

export interface AccountPoolSummaryDto {
  asOf: string
  total: number
  byStatus: StatusCountsDto
  byChannel: Record<string, ChannelAccountSummaryDto>
  totalQuota: number
  totalCredits: number
  unlimitedQuotaCount: number
  unknownQuotaCount: number
  zeroQuotaCount?: number
}

const statusCountsWireSchema = z.object({
  normal: nonNegIntSchema,
  limited: nonNegIntSchema,
  abnormal: nonNegIntSchema,
  disabled: nonNegIntSchema,
})

const channelAccountSummaryWireSchema = z.object({
  channel_id: nonEmptyTrimmedStringSchema,
  meter: meterKindSchema,
  total: nonNegIntSchema,
  by_status: statusCountsWireSchema,
  quota_total: nonNegIntSchema.optional(),
  credits_total: nonNegIntSchema.optional(),
  unlimited_quota_count: nonNegIntSchema.optional(),
  unknown_quota_count: nonNegIntSchema,
  zero_quota_count: nonNegIntSchema.optional(),
})

export const accountPoolSummaryWireSchema = z.object({
  as_of: isoTimestampSchema,
  total: nonNegIntSchema,
  by_status: statusCountsWireSchema,
  by_channel: z.record(z.string(), channelAccountSummaryWireSchema),
  total_quota: nonNegIntSchema,
  total_credits: nonNegIntSchema,
  unlimited_quota_count: nonNegIntSchema,
  unknown_quota_count: nonNegIntSchema,
  zero_quota_count: nonNegIntSchema.optional(),
})

export function parseAccountPoolSummaryResponse(
  raw: unknown,
): AccountPoolSummaryDto {
  const parsed = accountPoolSummaryWireSchema.parse(raw)
  const byChannel: Record<string, ChannelAccountSummaryDto> = {}
  for (const [key, ch] of Object.entries(parsed.by_channel)) {
    const entry: ChannelAccountSummaryDto = {
      channelId: ch.channel_id.trim(),
      meter: ch.meter,
      total: ch.total,
      byStatus: {
        normal: ch.by_status.normal,
        limited: ch.by_status.limited,
        abnormal: ch.by_status.abnormal,
        disabled: ch.by_status.disabled,
      },
      unknownQuotaCount: ch.unknown_quota_count,
    }
    if (ch.quota_total !== undefined) {
      entry.quotaTotal = ch.quota_total
    }
    if (ch.credits_total !== undefined) {
      entry.creditsTotal = ch.credits_total
    }
    if (ch.unlimited_quota_count !== undefined) {
      entry.unlimitedQuotaCount = ch.unlimited_quota_count
    }
    if (ch.zero_quota_count !== undefined) {
      entry.zeroQuotaCount = ch.zero_quota_count
    }
    byChannel[key] = entry
  }

  const out: AccountPoolSummaryDto = {
    asOf: parsed.as_of,
    total: parsed.total,
    byStatus: {
      normal: parsed.by_status.normal,
      limited: parsed.by_status.limited,
      abnormal: parsed.by_status.abnormal,
      disabled: parsed.by_status.disabled,
    },
    byChannel,
    totalQuota: parsed.total_quota,
    totalCredits: parsed.total_credits,
    unlimitedQuotaCount: parsed.unlimited_quota_count,
    unknownQuotaCount: parsed.unknown_quota_count,
  }
  if (parsed.zero_quota_count !== undefined) {
    out.zeroQuotaCount = parsed.zero_quota_count
  }
  return out
}

// ---------------------------------------------------------------------------
// 4. 账号分组目录（GET /api/account-groups，仅提取 id/name，彻底丢弃代理详情）
// ---------------------------------------------------------------------------

export interface AccountGroupSummaryDto {
  id: string
  name: string
}

export interface AccountGroupsResponseDto {
  groups: AccountGroupSummaryDto[]
}

const accountGroupWireItemSchema = z.object({
  id: nonEmptyTrimmedStringSchema,
  name: nonEmptyTrimmedStringSchema,
})

export const accountGroupsResponseWireSchema = z.object({
  groups: z.array(accountGroupWireItemSchema),
})

export function parseAccountGroupsResponse(
  raw: unknown,
): AccountGroupsResponseDto {
  const parsed = accountGroupsResponseWireSchema.parse(raw)
  return {
    groups: parsed.groups.map((g) => ({
      id: g.id.trim(),
      name: g.name.trim(),
    })),
  }
}

// ---------------------------------------------------------------------------
// 5. 调用日志概览聚合（GET /api/logs，丢弃 items 与 facets.accounts）
// ---------------------------------------------------------------------------

export type LogsOverviewScopeState = 'sql' | 'window' | 'unavailable'

export interface LogsOverviewModelCountDto {
  model: string
  count: number
}

export interface LogsOverviewDto {
  total: number
  scopes: {
    facets: string | null
    stats: string | null
    total: string | null
  }
  scopeState: LogsOverviewScopeState
  stats: {
    total: number
    success: number
    failed: number
    limited: number
    image: number
  }
  modelCounts: LogsOverviewModelCountDto[]
  namedModelCallsTotal: number
}

const logsStatsWireSchema = z.object({
  total: nonNegIntSchema,
  success: nonNegIntSchema,
  failed: nonNegIntSchema,
  limited: nonNegIntSchema,
  image: nonNegIntSchema,
})

const logsFacetsWireSchema = z.object({
  models: z.record(z.string(), nonNegIntSchema).nullable().optional(),
})

export const logsOverviewWireSchema = z.object({
  total: nonNegIntSchema,
  facets_scope: z.string().nullable().optional(),
  stats_scope: z.string().nullable().optional(),
  total_scope: z.string().nullable().optional(),
  facets: logsFacetsWireSchema.nullable().optional(),
  stats: logsStatsWireSchema,
})

function normalizeScopeToken(raw: string | null | undefined): string | null {
  if (typeof raw !== 'string') return null
  const trimmed = raw.trim().toLowerCase()
  return trimmed.length > 0 ? trimmed : null
}

function resolveLogsScopeState(
  facetsScope: string | null,
  statsScope: string | null,
  totalScope: string | null,
): LogsOverviewScopeState {
  if (
    facetsScope === 'sql' &&
    statsScope === 'sql' &&
    totalScope === 'sql'
  ) {
    return 'sql'
  }
  if (
    facetsScope === 'window' &&
    statsScope === 'window' &&
    totalScope === 'window'
  ) {
    return 'window'
  }
  return 'unavailable'
}

export function parseLogsOverviewResponse(raw: unknown): LogsOverviewDto {
  const parsed = logsOverviewWireSchema.parse(raw)
  const facetsScope = normalizeScopeToken(parsed.facets_scope)
  const statsScope = normalizeScopeToken(parsed.stats_scope)
  const totalScope = normalizeScopeToken(parsed.total_scope)
  const scopeState = resolveLogsScopeState(facetsScope, statsScope, totalScope)

  const rawModels = parsed.facets?.models ?? {}
  const modelCounts: LogsOverviewModelCountDto[] = []
  let namedModelCallsTotal = 0

  for (const [modelName, count] of Object.entries(rawModels)) {
    const cleanModel = modelName.trim()
    if (!cleanModel || count <= 0) {
      continue
    }
    modelCounts.push({ model: cleanModel, count })
    namedModelCallsTotal += count
  }

  modelCounts.sort((a, b) => {
    if (b.count !== a.count) return b.count - a.count
    return a.model.localeCompare(b.model)
  })

  // 严格只输出统计与具名模型计数，items、facets.accounts/endpoints/statuses 全部丢弃
  return {
    total: parsed.total,
    scopes: {
      facets: facetsScope,
      stats: statsScope,
      total: totalScope,
    },
    scopeState,
    stats: {
      total: parsed.stats.total,
      success: parsed.stats.success,
      failed: parsed.stats.failed,
      limited: parsed.stats.limited,
      image: parsed.stats.image,
    },
    modelCounts,
    namedModelCallsTotal,
  }
}

// ---------------------------------------------------------------------------
// 6. 账号列表安全白名单投影（GET /api/accounts，彻底剥离凭据/代理/原始错误正文）
// ---------------------------------------------------------------------------

export interface ProjectedAccountQuota {
  meter: 'quota' | 'credits'
  kind: 'numeric' | 'unlimited' | 'unknown'
  unit: 'images_per_day' | 'credits'
  remaining?: number
  label: string
}

export interface ProjectedAdminAccount {
  id: string
  identifier: string
  channel: RetainedChannelId
  routeLine: AccountRouteLine
  sourceType: AccountRouteLine
  accountType?: string
  rawStatus?: string
  effectiveStatus: AccountEffectiveStatus
  reasonCode: AccountReasonCode
  statusSummary: string
  statusReason: string
  enabled: boolean
  groupId: string | null
  groupName: string
  proxy?: string
  notes?: string
  hasAccessToken: boolean
  hasRefreshToken: boolean
  hasSessionToken: boolean
  hasCookie: boolean
  meterKind: 'quota' | 'credits'
  quotaState: 'unlimited' | 'known' | 'unknown'
  quotaValue: number | null
  quota: ProjectedAccountQuota
  dailyImageCount: number | null
  imageCooldownUntil: string | null
  uploadCooldownUntil: string | null
  verificationRequired: boolean
  lastCheckedAt: string | null
  lastUsedAt: string | null
}

export interface ProjectedAccountsListDto {
  items: ProjectedAdminAccount[]
  total: number
  allTotal: number
  page: number
  pageSize: number
  asOf: string
}

/**
 * 识别疑似凭据形态（JWT、Bearer/Basic 鉴权头、Cookie 键值对、常见密钥前缀与含口令代理 URL），
 * 防止凭据误入展示标识、不透明 ID 或前端状态缓存。
 */
export function looksLikeCredentialString(value: string): boolean {
  const trimmed = value.trim()
  if (!trimmed) return false
  // 完整三段 JWT 或两段式截断 JWT 前缀（防止针对 access_token 子串检索）
  if (/^eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}(?:\.[A-Za-z0-9_-]*)?$/.test(trimmed)) {
    return true
  }
  if (/^(?:bearer|basic)\s+\S/i.test(trimmed)) {
    return true
  }
  if (/^(?:authorization|cookie)\s*:/i.test(trimmed)) {
    return true
  }
  if (trimmed.includes('=') && trimmed.includes(';')) {
    return true
  }
  if (
    /^(?:__Secure-[A-Za-z0-9_.-]+|__Host-[A-Za-z0-9_.-]+|cf_clearance|session_token|access_token|refresh_token|jovemage_session)=/i.test(
      trimmed,
    )
  ) {
    return true
  }
  if (
    /^(?:sk-[A-Za-z0-9_-]{8,}|sess[_-][A-Za-z0-9_-]{6,}|rt_[A-Za-z0-9_-]{6,}|at_[A-Za-z0-9_-]{6,})/i.test(
      trimmed,
    )
  ) {
    return true
  }
  if (/^[a-z][a-z0-9+.-]*:\/\/[^/\s@]+:[^/\s@]+@/i.test(trimmed)) {
    return true
  }
  return false
}

export function maskDisplayIdentifier(rawValue: string): string {
  const trimmed = rawValue.trim()
  if (!trimmed || looksLikeCredentialString(trimmed)) {
    return '已脱敏账号'
  }
  if (trimmed.startsWith('token:')) {
    const suffix = trimmed.slice('token:'.length)
    if (suffix.length <= 8) return trimmed
    return `token:${suffix.slice(0, 4)}…${suffix.slice(-4)}`
  }
  const atIndex = trimmed.indexOf('@')
  if (atIndex > 0 && atIndex < trimmed.length - 1) {
    const local = trimmed.slice(0, atIndex)
    const domain = trimmed.slice(atIndex + 1)
    if (local.length <= 1) {
      return `*@${domain}`
    }
    if (local.length === 2) {
      return `${local[0]}*@${domain}`
    }
    return `${local.slice(0, 2)}***@${domain}`
  }
  if (trimmed.length <= 4) {
    return `${trimmed[0]}***`
  }
  if (trimmed.length <= 8) {
    return `${trimmed.slice(0, 2)}***${trimmed.slice(-1)}`
  }
  return `${trimmed.slice(0, 3)}***${trimmed.slice(-3)}`
}

const REASON_LABEL_MAP: Record<AccountReasonCode, { summary: string; detail: string }> = {
  normal: {
    summary: '正常可用',
    detail: '账号当前处于有效可用状态',
  },
  account_disabled: {
    summary: '已禁用',
    detail: '账号已被管理员禁用，不参与调度与余额汇总',
  },
  account_incomplete: {
    summary: '凭据不完整',
    detail: '账号缺少必需凭据或标记为不完整，当前不可调度',
  },
  account_abnormal: {
    summary: '状态异常',
    detail: '账号当前处于异常状态，请后续在账号管理中核查',
  },
  account_invalid: {
    summary: '凭据失效',
    detail: '上游认证失效或账号无效，需要重新授权或替换凭据',
  },
  snlm0e_refresh_failed: {
    summary: '会话刷新失败',
    detail: '上游会话令牌续期失败，账号当前归入异常状态',
  },
  parse_failure: {
    summary: '上游响应解析异常',
    detail: '上游返回结构未能正常解析，账号暂归入异常状态',
  },
  upstream_error: {
    summary: '上游服务异常',
    detail: '上游调用发生持续错误，账号暂归入异常状态',
  },
  account_verification_required: {
    summary: '待人工验证',
    detail: '账号触发上游验证暂停，已归入限流并暂停调度',
  },
  image_cooldown: {
    summary: '生图冷却中',
    detail: '账号正处于生图冷却窗口，冷却结束后自动恢复',
  },
  upload_cooldown: {
    summary: '上传冷却中',
    detail: '账号正处于参考图上传冷却窗口，冷却结束后自动恢复',
  },
  lane_backoff: {
    summary: '线路退避中',
    detail: '对应执行线路正处于退避窗口，暂不分配新请求',
  },
  rate_limited: {
    summary: '触发限流',
    detail: '上游返回频率限制，账号当前处于限流状态',
  },
  image_quota_exhausted: {
    summary: '生图额度耗尽',
    detail: '账号当前周期生图额度已耗尽，暂归入限流状态',
  },
  image_generation_unavailable: {
    summary: '生图能力暂不可用',
    detail: '上游反馈该账号生图功能暂不可用，暂归入限流状态',
  },
  credits_insufficient: {
    summary: '积分不足',
    detail: '账号剩余积分低于该渠道单次生图最低门槛',
  },
  quota_exhausted: {
    summary: '额度已耗尽',
    detail: '经探测确认账号当前可用额度为 0',
  },
  unknown: {
    summary: '状态待确认',
    detail: '当前状态原因未在已知枚举中，仅提供只读展示',
  },
}

function resolveStatusFallbackText(
  effectiveStatus: AccountEffectiveStatus,
): { summary: string; detail: string } {
  switch (effectiveStatus) {
    case 'normal':
      return REASON_LABEL_MAP.normal
    case 'disabled':
      return REASON_LABEL_MAP.account_disabled
    case 'abnormal':
      return REASON_LABEL_MAP.account_abnormal
    case 'limited':
      return REASON_LABEL_MAP.rate_limited
  }
}

function asOptionalTrimmedString(value: unknown): string | null {
  if (typeof value !== 'string') return null
  const trimmed = value.trim()
  return trimmed.length > 0 ? trimmed : null
}

function parseFiniteNumber(value: unknown): number | null {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return value
  }
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (!trimmed) return null
    const parsed = Number(trimmed)
    if (Number.isFinite(parsed)) {
      return parsed
    }
  }
  return null
}

function parseNonNegInt(value: unknown): number | null {
  const num = parseFiniteNumber(value)
  if (num === null || num < 0) return null
  return Math.trunc(num)
}

function normalizeTimestampValue(value: unknown): string | null {
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (!trimmed) return null
    const parsedMs = Date.parse(trimmed)
    if (!Number.isNaN(parsedMs)) {
      return new Date(parsedMs).toISOString()
    }
    return null
  }
  if (typeof value === 'number' && Number.isFinite(value) && value > 0) {
    const ms = value > 1e12 ? value : value * 1000
    const dt = new Date(ms)
    if (!Number.isNaN(dt.getTime())) {
      return dt.toISOString()
    }
  }
  return null
}

function extractExplicitCredits(item: Record<string, unknown>): number | null {
  const direct = parseNonNegInt(item.remaining_credits)
  if (direct !== null) return direct

  for (const key of ['credits', 'credits_balance'] as const) {
    const candidate = item[key]
    if (typeof candidate !== 'object' || candidate === null || Array.isArray(candidate)) {
      continue
    }
    const obj = candidate as Record<string, unknown>
    const remaining = parseNonNegInt(obj.remaining)
    if (remaining !== null) return remaining
    const available = parseNonNegInt(obj.available)
    if (available !== null) return available
    const total = parseFiniteNumber(obj.total)
    const used = parseFiniteNumber(obj.used)
    if (total !== null && used !== null) {
      return Math.max(0, Math.trunc(total - used))
    }
    if (total !== null && total >= 0) {
      return Math.trunc(total)
    }
  }
  return null
}

function deriveChannelFromSource(rawSource: string): RetainedChannelId | null {
  if (rawSource === '' || rawSource === 'web' || rawSource === 'codex' || rawSource === 'chatgpt') {
    return 'chatgpt'
  }
  if (RETAINED_CHANNEL_SET.has(rawSource)) {
    return rawSource as RetainedChannelId
  }
  return null
}

function resolveChannelAndRoute(
  item: Record<string, unknown>,
): { channel: RetainedChannelId; routeLine: AccountRouteLine } {
  const rawChannel = (asOptionalTrimmedString(item.channel_id) ?? '').toLowerCase()
  const rawSource = (asOptionalTrimmedString(item.source_type) ?? '').toLowerCase()

  let channel: RetainedChannelId
  if (rawChannel) {
    if (!RETAINED_CHANNEL_SET.has(rawChannel)) {
      throw new z.ZodError([
        {
          code: 'custom',
          path: ['channel_id'],
          message: `不支持的渠道标识：${rawChannel}`,
        },
      ])
    }
    if (rawSource) {
      const derived = deriveChannelFromSource(rawSource)
      if (!derived || derived !== rawChannel) {
        throw new z.ZodError([
          {
            code: 'custom',
            path: ['source_type'],
            message: `source_type(${rawSource}) 与 channel_id(${rawChannel}) 冲突`,
          },
        ])
      }
    }
    channel = rawChannel as RetainedChannelId
  } else {
    const derived = deriveChannelFromSource(rawSource)
    if (!derived) {
      throw new z.ZodError([
        {
          code: 'custom',
          path: ['source_type'],
          message: `不支持的账号来源：${rawSource}`,
        },
      ])
    }
    channel = derived
  }

  let routeLine: AccountRouteLine
  if (channel === 'vivify') {
    routeLine = 'vivify'
  } else if (channel === 'igly') {
    routeLine = 'igly'
  } else {
    routeLine = item.is_codex === true || rawSource === 'codex' ? 'codex' : 'web'
  }

  return { channel, routeLine }
}

function resolveEffectiveStatus(
  item: Record<string, unknown>,
): AccountEffectiveStatus {
  const explicit = effectiveStatusSchema.safeParse(item.effective_status)
  if (explicit.success) {
    return explicit.data
  }
  const rawStatus = (asOptionalTrimmedString(item.status) ?? '').toLowerCase()
  switch (rawStatus) {
    case 'normal':
    case '正常':
      return 'normal'
    case 'limited':
    case '限流':
      return 'limited'
    case 'abnormal':
    case '异常':
    case 'invalid':
    case 'incomplete':
      return 'abnormal'
    case 'disabled':
    case '禁用':
      return 'disabled'
    default:
      throw new z.ZodError([
        {
          code: 'custom',
          path: ['effective_status'],
          message: '账号记录缺少合法的 effective_status',
        },
      ])
  }
}

function resolveReasonCode(
  item: Record<string, unknown>,
  effectiveStatus: AccountEffectiveStatus,
): AccountReasonCode {
  for (const rawCandidate of [item.reason_code, item.status_reason_code]) {
    const token = asOptionalTrimmedString(rawCandidate)?.toLowerCase()
    if (token && ACCOUNT_REASON_CODE_SET.has(token)) {
      return token as AccountKnownReasonCode
    }
  }
  return effectiveStatus === 'normal' ? 'normal' : 'unknown'
}

function resolveProjectedQuota(
  item: Record<string, unknown>,
  channel: RetainedChannelId,
): {
  quota: ProjectedAccountQuota
  meterKind: 'quota' | 'credits'
  quotaState: 'unlimited' | 'known' | 'unknown'
  quotaValue: number | null
} {
  const explicitMeter = asOptionalTrimmedString(item.meter_kind)?.toLowerCase()
  const meter: 'quota' | 'credits' =
    explicitMeter === 'quota' || explicitMeter === 'credits'
      ? explicitMeter
      : channel === 'vivify' || channel === 'igly'
        ? 'credits'
        : 'quota'
  const isCredits = meter === 'credits'
  const unit: 'images_per_day' | 'credits' = isCredits
    ? 'credits'
    : 'images_per_day'

  // F2 优先消费后端显式 meter_kind / quota_state / quota_value 分类
  const explicitState = asOptionalTrimmedString(item.quota_state)?.toLowerCase()
  if (explicitState === 'unlimited') {
    return {
      quota: { meter, kind: 'unlimited', unit, label: '不限' },
      meterKind: meter,
      quotaState: 'unlimited',
      quotaValue: null,
    }
  }
  if (explicitState === 'unknown') {
    return {
      quota: { meter, kind: 'unknown', unit, label: '未知' },
      meterKind: meter,
      quotaState: 'unknown',
      quotaValue: null,
    }
  }
  if (explicitState === 'known') {
    const explicitValue = parseNonNegInt(item.quota_value)
    if (explicitValue !== null) {
      return {
        quota: {
          meter,
          kind: 'numeric',
          unit,
          remaining: explicitValue,
          label: isCredits ? `${explicitValue} 积分` : `${explicitValue} 张`,
        },
        meterKind: meter,
        quotaState: 'known',
        quotaValue: explicitValue,
      }
    }
    return {
      quota: { meter, kind: 'unknown', unit, label: '未知' },
      meterKind: meter,
      quotaState: 'unknown',
      quotaValue: null,
    }
  }

  // 缺省显式分类时回退 F1 兼容推断逻辑
  const imageQuotaUnknown = item.image_quota_unknown === true

  const hasRemoteCheck =
    normalizeTimestampValue(item.last_remote_checked_at) !== null ||
    (parseFiniteNumber(item.last_remote_checked_ms) ?? 0) > 0 ||
    asOptionalTrimmedString(item.last_probe_result)?.toLowerCase() ===
      'exhausted'

  const rawQuota = parseFiniteNumber(item.quota)

  if (isCredits) {
    if (imageQuotaUnknown) {
      return {
        quota: { meter, kind: 'unknown', unit, label: '未知' },
        meterKind: meter,
        quotaState: 'unknown',
        quotaValue: null,
      }
    }
    const explicitCredits = extractExplicitCredits(item)
    if (explicitCredits !== null) {
      return {
        quota: {
          meter,
          kind: 'numeric',
          unit,
          remaining: explicitCredits,
          label: `${explicitCredits} 积分`,
        },
        meterKind: meter,
        quotaState: 'known',
        quotaValue: explicitCredits,
      }
    }
    if (rawQuota !== null) {
      const truncated = Math.trunc(rawQuota)
      if (truncated > 0) {
        return {
          quota: {
            meter,
            kind: 'numeric',
            unit,
            remaining: truncated,
            label: `${truncated} 积分`,
          },
          meterKind: meter,
          quotaState: 'known',
          quotaValue: truncated,
        }
      }
      if (truncated === 0 && hasRemoteCheck) {
        return {
          quota: {
            meter,
            kind: 'numeric',
            unit,
            remaining: 0,
            label: '0 积分',
          },
          meterKind: meter,
          quotaState: 'known',
          quotaValue: 0,
        }
      }
    }
    return {
      quota: { meter, kind: 'unknown', unit, label: '未知' },
      meterKind: meter,
      quotaState: 'unknown',
      quotaValue: null,
    }
  }

  // ChatGPT quota 渠道
  if (rawQuota !== null && rawQuota < 0 && !imageQuotaUnknown) {
    return {
      quota: { meter, kind: 'unlimited', unit, label: '不限' },
      meterKind: meter,
      quotaState: 'unlimited',
      quotaValue: null,
    }
  }
  if (imageQuotaUnknown) {
    return {
      quota: { meter, kind: 'unknown', unit, label: '未知' },
      meterKind: meter,
      quotaState: 'unknown',
      quotaValue: null,
    }
  }
  if (rawQuota !== null) {
    const truncated = Math.trunc(rawQuota)
    if (truncated > 0) {
      return {
        quota: {
          meter,
          kind: 'numeric',
          unit,
          remaining: truncated,
          label: `${truncated} 张`,
        },
        meterKind: meter,
        quotaState: 'known',
        quotaValue: truncated,
      }
    }
    if (truncated === 0 && hasRemoteCheck) {
      return {
        quota: {
          meter,
          kind: 'numeric',
          unit,
          remaining: 0,
          label: '0 张',
        },
        meterKind: meter,
        quotaState: 'known',
        quotaValue: 0,
      }
    }
  }
  return {
    quota: { meter, kind: 'unknown', unit, label: '未知' },
    meterKind: meter,
    quotaState: 'unknown',
    quotaValue: null,
  }
}

const COLON_PROXY_WITH_CREDS_RE = /^[^/\s:]+:\d{1,5}:[^/\s:]+:([^/\s]+)$/

// 非行首锚定的句子级内嵌敏感片段正则，用于防止服务端错误/备注携带凭据穿透缓存或界面
const EMBEDDED_PROXY_CREDS_RE = /([a-z][a-z0-9+.-]*:\/\/)[^/\s@]+:[^/\s@]+@/gi
const EMBEDDED_AUTH_HEADER_RE =
  /\bauthorization\s*:\s*(?:(?:bearer|basic)\s+)?[^\s,;'"`<>]+/gi
const EMBEDDED_BEARER_BASIC_RE = /\b(?:bearer|basic)\s+[^\s,;'"`<>]+/gi
const EMBEDDED_COOKIE_KV_RE =
  /(?<![A-Za-z0-9_.-])(?:__Secure-[A-Za-z0-9_.-]+|__Host-[A-Za-z0-9_.-]+|cf_clearance|session_token|access_token|refresh_token|jovemage_session)=[^\s,;'"`<>]+/gi
const EMBEDDED_JWT_RE =
  /(?<![A-Za-z0-9_-])eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]{4,})?/g
const EMBEDDED_SECRET_PREFIX_RE =
  /(?<![A-Za-z0-9_-])(?:sk-[A-Za-z0-9_-]{8,}|sess[_-][A-Za-z0-9_-]{6,}|rt_[A-Za-z0-9_-]{6,}|at_[A-Za-z0-9_-]{6,})/gi

/**
 * 扫描并掩码替换句子中内嵌的 JWT、Bearer/Basic 令牌、常见密钥前缀、常见 Cookie 键值与含口令代理 URL。
 * 保留非敏感诊断上下文，杜绝服务端句子级错误携带凭据穿透进 Query 缓存或界面。
 */
export function maskEmbeddedCredentials(value: string): string {
  if (!value) return value
  return value
    .replace(EMBEDDED_PROXY_CREDS_RE, '$1[REDACTED]@')
    .replace(EMBEDDED_AUTH_HEADER_RE, '[REDACTED]')
    .replace(EMBEDDED_BEARER_BASIC_RE, '[REDACTED]')
    .replace(EMBEDDED_COOKIE_KV_RE, '[REDACTED]')
    .replace(EMBEDDED_JWT_RE, '[REDACTED]')
    .replace(EMBEDDED_SECRET_PREFIX_RE, '[REDACTED]')
}

export function containsEmbeddedCredential(value: string): boolean {
  if (!value) return false
  return maskEmbeddedCredentials(value) !== value
}

function hasConfiguredCredential(value: unknown): boolean {
  if (typeof value !== 'string') return false
  const trimmed = value.trim()
  return trimmed.length > 0 && trimmed !== '[REDACTED]'
}

/**
 * 代理展示字段安全净化：
 * 放行空值、direct、global、group:/profile: 与无口令/服务端已脱敏 URL；
 * 若检测到含明文密码的代理 URL（scheme://user:pass@host 或 host:port:user:pass）或任何疑似凭据形态，
 * 一律整体替换为 `"[REDACTED]"` 保护，杜绝代理密码或敏感主机泄露。
 */
export function sanitizeDisplayProxy(raw: unknown): string | undefined {
  const trimmed = asOptionalTrimmedString(raw)
  if (!trimmed) return undefined
  if (trimmed === '[REDACTED]') return '[REDACTED]'
  if (looksLikeCredentialString(trimmed)) {
    return '[REDACTED]'
  }
  const colonMatch = COLON_PROXY_WITH_CREDS_RE.exec(trimmed)
  if (colonMatch && colonMatch[1] !== '[REDACTED]') {
    return '[REDACTED]'
  }
  return trimmed
}

function sanitizeSafeOptionalText(raw: unknown): string | undefined {
  const trimmed = asOptionalTrimmedString(raw)
  if (!trimmed || looksLikeCredentialString(trimmed)) return undefined
  return maskEmbeddedCredentials(trimmed)
}

export function sanitizeSafeErrorText(raw: unknown): string | null {
  const trimmed = asOptionalTrimmedString(raw)
  if (!trimmed) return null
  if (looksLikeCredentialString(trimmed)) {
    return '操作未完成（详细错误已脱敏）'
  }
  return maskEmbeddedCredentials(trimmed)
}

function isReadonlyStringMap(
  value: ReadonlyMap<string, string> | Readonly<Record<string, string>> | undefined,
): value is ReadonlyMap<string, string> {
  return value instanceof Map
}

function lookupGroupName(
  groupId: string | null,
  groupNameById?: ReadonlyMap<string, string> | Readonly<Record<string, string>>,
): string {
  if (!groupId) return '未分组'
  if (isReadonlyStringMap(groupNameById)) {
    const matched = groupNameById.get(groupId)
    if (matched && matched.trim().length > 0) return matched.trim()
  } else if (groupNameById && Object.prototype.hasOwnProperty.call(groupNameById, groupId)) {
    const matched = groupNameById[groupId]
    if (matched && matched.trim().length > 0) return matched.trim()
  }
  return groupId
}

function resolveDisplayIdentifier(
  item: Record<string, unknown>,
  safeId: string,
): string {
  for (const field of ['email', 'user_id', 'account_id'] as const) {
    const candidate = asOptionalTrimmedString(item[field])
    if (candidate && !looksLikeCredentialString(candidate)) {
      return maskDisplayIdentifier(candidate)
    }
  }
  return maskDisplayIdentifier(safeId)
}

function projectSingleAccount(
  item: Record<string, unknown>,
  index: number,
  groupNameById?: ReadonlyMap<string, string> | Readonly<Record<string, string>>,
): ProjectedAdminAccount {
  const rawId = asOptionalTrimmedString(item.id)
  if (!rawId || looksLikeCredentialString(rawId)) {
    throw new z.ZodError([
      {
        code: 'custom',
        path: ['items', index, 'id'],
        message: '账号记录缺少合法的非凭据不透明 id',
      },
    ])
  }

  const { channel, routeLine } = resolveChannelAndRoute(item)
  const effectiveStatus = resolveEffectiveStatus(item)
  const reasonCode = resolveReasonCode(item, effectiveStatus)
  const reasonText =
    reasonCode === 'unknown'
      ? resolveStatusFallbackText(effectiveStatus)
      : REASON_LABEL_MAP[reasonCode]

  const rawGroupId = asOptionalTrimmedString(item.group_id)
  const groupId =
    rawGroupId && !looksLikeCredentialString(rawGroupId) ? rawGroupId : null

  const dailyImageCount = parseNonNegInt(item.daily_image_count)
  const imageCooldownUntil = normalizeTimestampValue(item.image_cooldown_until)
  const uploadCooldownUntil = normalizeTimestampValue(item.upload_cooldown_until)
  const lastCheckedAt =
    normalizeTimestampValue(item.last_remote_checked_at) ??
    normalizeTimestampValue(item.last_checked_at) ??
    normalizeTimestampValue(item.last_remote_checked_ms)
  const lastUsedAt = normalizeTimestampValue(item.last_used_at)
  const resolvedQuota = resolveProjectedQuota(item, channel)
  const safeProxy = sanitizeDisplayProxy(item.proxy)
  const safeAccountType = sanitizeSafeOptionalText(item.type)
  const safeRawStatus = sanitizeSafeOptionalText(item.status)
  const safeNotes = sanitizeSafeOptionalText(item.notes)

  // 严格白名单构造全新扁平对象：四类凭据原文、代理密码、原始错误正文与所有未列明/嵌套字段一律丢弃
  const projected: ProjectedAdminAccount = {
    id: rawId,
    identifier: resolveDisplayIdentifier(item, rawId),
    channel,
    routeLine,
    sourceType: routeLine,
    effectiveStatus,
    reasonCode,
    statusSummary: reasonText.summary,
    statusReason: reasonText.detail,
    enabled:
      typeof item.enabled === 'boolean'
        ? item.enabled
        : effectiveStatus !== 'disabled',
    groupId,
    groupName: lookupGroupName(groupId, groupNameById),
    hasAccessToken: hasConfiguredCredential(item.access_token),
    hasRefreshToken: hasConfiguredCredential(item.refresh_token),
    hasSessionToken: hasConfiguredCredential(item.session_token),
    hasCookie: hasConfiguredCredential(item.cookie),
    meterKind: resolvedQuota.meterKind,
    quotaState: resolvedQuota.quotaState,
    quotaValue: resolvedQuota.quotaValue,
    quota: resolvedQuota.quota,
    dailyImageCount,
    imageCooldownUntil,
    uploadCooldownUntil,
    verificationRequired:
      item.verification_required === true ||
      reasonCode === 'account_verification_required',
    lastCheckedAt,
    lastUsedAt,
  }
  if (safeProxy !== undefined) projected.proxy = safeProxy
  if (safeAccountType !== undefined) projected.accountType = safeAccountType
  if (safeRawStatus !== undefined) projected.rawStatus = safeRawStatus
  if (safeNotes !== undefined) projected.notes = safeNotes
  return projected
}

export function projectSingleAdminAccount(
  raw: unknown,
  groupNameById?: ReadonlyMap<string, string> | Readonly<Record<string, string>>,
): ProjectedAdminAccount {
  const parsed = z.record(z.string(), z.unknown()).parse(raw)
  return projectSingleAccount(parsed, 0, groupNameById)
}

export const accountsListEnvelopeWireSchema = z.object({
  items: z.array(z.record(z.string(), z.unknown())),
  total: nonNegIntSchema,
  all_total: nonNegIntSchema,
  page: posIntSchema,
  page_size: posIntSchema,
  as_of: isoTimestampSchema,
})

export function projectAccountsListResponse(
  raw: unknown,
  groupNameById?: ReadonlyMap<string, string> | Readonly<Record<string, string>>,
): ProjectedAccountsListDto {
  const parsed = accountsListEnvelopeWireSchema.parse(raw)
  return {
    items: parsed.items.map((item, idx) =>
      projectSingleAccount(item, idx, groupNameById),
    ),
    total: parsed.total,
    allTotal: parsed.all_total,
    page: parsed.page,
    pageSize: parsed.page_size,
    asOf: parsed.as_of,
  }
}

// ---------------------------------------------------------------------------
// 7. 安全错误信封解析与白名单中文文案映射（绝不透传原始响应体或敏感原文）
// ---------------------------------------------------------------------------

export type ApiErrorKind =
  | 'setup_required'
  | 'maintenance'
  | 'unauthorized'
  | 'invalid_credentials'
  | 'csrf_or_origin'
  | 'rate_limited'
  | 'conflict'
  | 'validation'
  | 'unavailable'
  | 'server_error'
  | 'unknown'

export interface SafeApiError {
  status: number
  code: string | null
  kind: ApiErrorKind
  message: string
  retryAfterSeconds: number | null
  conflictGeneration: number | null
}

const errorDetailObjectWireSchema = z.object({
  error: z.string().optional(),
  message: z.string().optional(),
  code: z.string().optional(),
  reason: z.string().optional(),
  domain: z.string().optional(),
  retry_after_secs: z.number().finite().min(0).optional(),
  generation: z.unknown().optional(),
  current_generation: z.unknown().optional(),
})

const errorEnvelopeWireSchema = z.object({
  detail: z.union([z.string(), errorDetailObjectWireSchema]),
})

const SAFE_ERROR_CODE_RE = /^[a-z][a-z0-9_]{0,63}$/

interface ErrorCatalogEntry {
  kind: ApiErrorKind
  message: string
}

const SAFE_ERROR_CATALOG: Readonly<Record<string, ErrorCatalogEntry>> = {
  setup_required: {
    kind: 'setup_required',
    message: '实例尚未完成首次安装，请先前往初始化页面完成配置',
  },
  already_installed: {
    kind: 'conflict',
    message: '实例已完成安装，首次安装入口已永久关闭',
  },
  setup_in_progress: {
    kind: 'conflict',
    message: '已有安装提交正在执行中，请勿重复提交并稍后重新检查状态',
  },
  setup_interrupted: {
    kind: 'conflict',
    message: '首次安装在中途中断并已锁定，请重启服务自动续办或检查数据库与配置状态',
  },
  database_not_empty: {
    kind: 'conflict',
    message: '目标数据库非空，请准备全新空数据库或独立空 Schema 后重试',
  },
  legacy_data_detected: {
    kind: 'conflict',
    message: '检测到旧版数据目录，当前版本仅支持全新安装',
  },
  env_managed_conflict: {
    kind: 'validation',
    message: '数据库配置已由环境变量接管，不可通过网页表单覆盖',
  },
  unsupported_backend: {
    kind: 'validation',
    message: '不支持的数据库类型，仅支持 SQLite、MySQL 或 PostgreSQL',
  },
  invalid_database_config: {
    kind: 'validation',
    message: '数据库连接参数格式无效，请检查主机、端口、库名与 TLS 设置后重试',
  },
  database_connection_failed: {
    kind: 'unavailable',
    message: '无法连接目标数据库，请检查连接参数、网络与 TLS 设置后重试',
  },
  setup_timeout: {
    kind: 'unavailable',
    message: '初始化超时或已取消，请先重新检查安装状态，切勿盲目重提',
  },
  server_shutting_down: {
    kind: 'unavailable',
    message: '服务正在关闭，请重启服务后检查安装状态',
  },
  runtime_activation_failed: {
    kind: 'unavailable',
    message: '初始化已完成持久化写入，但运行态激活失败，请重启服务完成加载',
  },
  setup_failed: {
    kind: 'server_error',
    message: '初始化失败，请检查数据目录权限与数据库状态后重试',
  },
  admin_not_configured: {
    kind: 'unavailable',
    message: '管理员密码尚未配置，管理控制台当前不可用',
  },
  invalid_credentials: {
    kind: 'invalid_credentials',
    message: '管理员密码不正确，请检查后重试',
  },
  unauthorized: {
    kind: 'unauthorized',
    message: '未登录或管理员会话已失效，请重新登录',
  },
  rate_limited: {
    kind: 'rate_limited',
    message: '登录尝试过于频繁，请冷却结束后再试',
  },
  origin_forbidden: {
    kind: 'csrf_or_origin',
    message: '同源校验未通过，请通过同源管理控制台页面重试',
  },
  csrf_missing: {
    kind: 'csrf_or_origin',
    message: '缺少安全校验令牌（CSRF），请刷新页面后重试',
  },
  csrf_invalid: {
    kind: 'csrf_or_origin',
    message: '安全校验令牌（CSRF）已失效，请刷新页面后重试',
  },
  session_create_failed: {
    kind: 'server_error',
    message: '创建管理员会话失败，请稍后重试',
  },
  password_reset_failed: {
    kind: 'server_error',
    message: '管理员密码更新失败，请稍后重试',
  },
  settings_unavailable: {
    kind: 'unavailable',
    message: '配置存储暂不可用，请稍后重试',
  },
  write_not_enabled: {
    kind: 'unavailable',
    message: '当前实例未启用写入能力，请稍后重试',
  },
  cancelled: {
    kind: 'unavailable',
    message: '请求已取消，请重新检查当前状态',
  },
  maintenance_mode: {
    kind: 'maintenance',
    message: '系统当前处于维护模式，请稍后重试',
  },
  business_storage_not_ready: {
    kind: 'unavailable',
    message: '业务存储尚未就绪，请稍后重试',
  },
  accounts_read_failed: {
    kind: 'unavailable',
    message: '账号数据读取失败，请检查数据库连接后重试',
  },
  account_groups_read_failed: {
    kind: 'unavailable',
    message: '账号分组读取失败，请检查数据库连接后重试',
  },
  logs_read_failed: {
    kind: 'unavailable',
    message: '调用日志统计读取失败，请检查数据库连接后重试',
  },
  invalid_channel: {
    kind: 'validation',
    message: '渠道筛选参数无效，仅支持 all、chatgpt、vivify、igly',
  },
  invalid_request: {
    kind: 'validation',
    message: '请求参数格式无效，请检查后重试',
  },
  validation_error: {
    kind: 'validation',
    message: '输入内容未通过校验，请检查表单字段后重试',
  },
  // --- F2 概览派生统计 ---
  overview_stats_unavailable: {
    kind: 'unavailable',
    message: '历史调用统计服务暂不可用，请稍后重试',
  },
  overview_stats_busy: {
    kind: 'unavailable',
    message: '历史调用统计查询繁忙，请稍后重试',
  },
  overview_stats_not_ready: {
    kind: 'unavailable',
    message: '历史调用统计存储尚未就绪，请稍后重试',
  },
  overview_stats_paused: {
    kind: 'maintenance',
    message: '历史调用统计正处于维护暂停状态，请稍后重试',
  },
  overview_stats_timeout: {
    kind: 'unavailable',
    message: '历史调用统计查询超时或已取消，请稍后重试',
  },
  invalid_date_range: {
    kind: 'validation',
    message: '日期范围无效，请检查起止自然日（UTC+8）与最大 365 天限制后重试',
  },
  invalid_range: {
    kind: 'validation',
    message: '统计范围参数无效，请重新选择时间范围',
  },
  missing_range: {
    kind: 'validation',
    message: '缺少统计范围参数，请重新选择时间范围',
  },
  missing_date_range: {
    kind: 'validation',
    message: '自定义日期查询必须同时提供有效的起止日期',
  },
  conflicting_range_params: {
    kind: 'validation',
    message: '滚动范围与自定义日期参数不可同时传入',
  },
  future_date_not_allowed: {
    kind: 'validation',
    message: '查询日期不能晚于今日（UTC+8）',
  },
  date_range_too_large: {
    kind: 'validation',
    message: '自定义日期跨度不能超过 365 个自然日',
  },
  // --- F2 账号/分组/任务写路径 ---
  task_owner_python: {
    kind: 'validation',
    message: '当前实例不支持异步批量账号任务，请使用同步分批操作',
  },
  generation_conflict: {
    kind: 'conflict',
    message: '数据已被其他操作更新（版本冲突），请刷新核对后再确认',
  },
  idempotency_conflict: {
    kind: 'conflict',
    message: '幂等键已被不同请求参数占用，请核对当前状态后重试',
  },
  secret_replay_unavailable: {
    kind: 'conflict',
    message:
      '该请求已提交处理，但密钥明文仅在首次成功响应中返回一次、不可重放；请刷新密钥列表核对记录，如需新凭据请另行确认轮换',
  },
  reference_conflict: {
    kind: 'conflict',
    message:
      '目标代理对象仍被账号、账号分组、默认出口、备用出口或运行态配置引用，请先解除引用后再删除',
  },
  api_keys_unavailable: {
    kind: 'unavailable',
    message: '应用密钥持久化状态无法确认，写入已安全关闭，请检查存储状态后重试',
  },
  keys_unavailable: {
    kind: 'unavailable',
    message: '应用密钥存储暂不可用，请检查服务与数据库连接状态后重试',
  },
  api_keys_read_failed: {
    kind: 'server_error',
    message: '应用密钥或累计用量读取失败，请检查存储状态后重试',
  },
  api_keys_write_failed: {
    kind: 'server_error',
    message: '应用密钥写入失败，请刷新核对最新状态后再操作',
  },
  proxy_unavailable: {
    kind: 'unavailable',
    message: '代理配置存储暂不可用或状态不可验证，请稍后重试',
  },
  proxy_write_failed: {
    kind: 'server_error',
    message: '代理配置写入失败，请刷新核对当前配置后重试',
  },
  proxy_reference_check_failed: {
    kind: 'unavailable',
    message: '代理引用关系检查失败，已中止删除，请检查数据库连接后重试',
  },
  reference_check_failed: {
    kind: 'unavailable',
    message: '关联引用检查失败，已中止操作，请检查数据库连接后重试',
  },
  settings_write_failed: {
    kind: 'server_error',
    message: '配置保存失败，请刷新核对当前设置后重试',
  },
  config_unavailable: {
    kind: 'unavailable',
    message: '配置存储暂不可用，请检查配置文件与权限后重试',
  },
  access_policy_unavailable: {
    kind: 'unavailable',
    message: '访问控制策略存储暂不可用，请检查数据库连接后重试',
  },
  node_in_use: {
    kind: 'conflict',
    message: '目标存储节点仍被现有记录引用，请先解除引用后再修改',
  },
  node_reference_check_failed: {
    kind: 'unavailable',
    message: '存储节点引用检查失败，请检查数据库连接后重试',
  },
  masked_value_requires_full_replacement: {
    kind: 'validation',
    message: '已遮罩的代理地址不支持局部修改，请保留原值或输入完整新地址',
  },
  accounts_unavailable: {
    kind: 'unavailable',
    message: '账号存储暂不可用，请检查服务与数据库连接状态后重试',
  },
  accounts_write_failed: {
    kind: 'server_error',
    message: '账号写入失败，请刷新确认当前状态后重试',
  },
  account_groups_write_failed: {
    kind: 'server_error',
    message: '账号分组写入失败，请稍后重试',
  },
  storage_backend_unsupported: {
    kind: 'unavailable',
    message: '当前存储后端不支持该写入路径，请检查实例配置',
  },
  usage_read_failed: {
    kind: 'unavailable',
    message: '渠道用量记录读取失败，请检查数据库连接后重试',
  },
  not_found: {
    kind: 'validation',
    message: '目标资源不存在或已被移除，请刷新后重试',
  },
  conflict: {
    kind: 'conflict',
    message: '操作与当前状态冲突，请刷新后重试',
  },
  group_not_found: {
    kind: 'validation',
    message: '指定的账号分组不存在，请刷新分组列表后重试',
  },
  tier_conflict: {
    kind: 'conflict',
    message: '同级别后台任务正在运行中，请等待当前任务结束后再试',
  },
  task_not_found: {
    kind: 'validation',
    message: '任务不存在或已结束',
  },
}

function parseRetryAfterSeconds(
  retryAfterHeader?: string | null,
  bodySeconds?: number,
): number | null {
  if (typeof retryAfterHeader === 'string') {
    const trimmed = retryAfterHeader.trim()
    if (/^[0-9]+$/.test(trimmed)) {
      const parsed = Number.parseInt(trimmed, 10)
      if (Number.isFinite(parsed) && parsed > 0) {
        return parsed
      }
    } else if (trimmed.length > 0) {
      const parsedDate = Date.parse(trimmed)
      if (!Number.isNaN(parsedDate)) {
        const deltaSecs = Math.ceil((parsedDate - Date.now()) / 1000)
        if (deltaSecs > 0) {
          return deltaSecs
        }
      }
    }
  }
  if (typeof bodySeconds === 'number' && Number.isFinite(bodySeconds) && bodySeconds > 0) {
    return Math.ceil(bodySeconds)
  }
  return null
}

function fallbackByHttpStatus(status: number): ErrorCatalogEntry {
  switch (status) {
    case 400:
      return { kind: 'validation', message: '请求参数无效，请检查输入后重试' }
    case 401:
      return { kind: 'unauthorized', message: '未登录或管理员会话已失效，请重新登录' }
    case 403:
      return { kind: 'csrf_or_origin', message: '请求被安全策略拒绝，请刷新页面后重试' }
    case 404:
      return { kind: 'unknown', message: '请求的接口或资源不存在' }
    case 405:
      return { kind: 'validation', message: '当前接口不支持该请求方法' }
    case 409:
      return { kind: 'conflict', message: '操作与当前实例状态冲突，请刷新状态后重试' }
    case 429:
      return { kind: 'rate_limited', message: '请求过于频繁，请冷却结束后再试' }
    case 502:
    case 503:
    case 504:
      return { kind: 'unavailable', message: '服务暂不可用，请稍后重试' }
    default:
      if (status >= 500) {
        return { kind: 'server_error', message: '服务端处理失败，请稍后重试' }
      }
      return { kind: 'unknown', message: '请求未能完成，请稍后重试' }
  }
}

export function parseApiErrorEnvelope(
  status: number,
  rawBody: unknown,
  retryAfterHeader?: string | null,
): SafeApiError {
  const normalizedStatus = Number.isInteger(status) ? status : 0
  let extractedCode: string | null = null
  let bodyRetryAfter: number | undefined
  let conflictGeneration: number | null = null

  const envelope = errorEnvelopeWireSchema.safeParse(rawBody)
  if (envelope.success && typeof envelope.data.detail === 'object') {
    const rawCode = envelope.data.detail.code?.trim().toLowerCase()
    if (rawCode && SAFE_ERROR_CODE_RE.test(rawCode)) {
      extractedCode = rawCode
    }
    bodyRetryAfter = envelope.data.detail.retry_after_secs
    // 仅提取非负安全整数版本，绝不透传任意服务端原始字符串
    if (isValidGeneration(envelope.data.detail.current_generation)) {
      conflictGeneration = envelope.data.detail.current_generation
    } else if (isValidGeneration(envelope.data.detail.generation)) {
      conflictGeneration = envelope.data.detail.generation
    }
  }

  const retryAfterSeconds = parseRetryAfterSeconds(retryAfterHeader, bodyRetryAfter)

  const catalogEntry =
    extractedCode && Object.prototype.hasOwnProperty.call(SAFE_ERROR_CATALOG, extractedCode)
      ? SAFE_ERROR_CATALOG[extractedCode]!
      : fallbackByHttpStatus(normalizedStatus)

  const message =
    catalogEntry.kind === 'rate_limited' && retryAfterSeconds !== null
      ? `登录尝试过于频繁，请在 ${retryAfterSeconds} 秒后重试`
      : catalogEntry.message

  return {
    status: normalizedStatus,
    code: extractedCode,
    kind: catalogEntry.kind,
    message,
    retryAfterSeconds,
    conflictGeneration,
  }
}

// ---------------------------------------------------------------------------
// 8. 历史调用派生统计解析（GET /api/overview/stats）
// ---------------------------------------------------------------------------

const finiteNonNegNumberSchema = z.number().finite().min(0)
const nullableFiniteNonNegNumberSchema = z.number().finite().min(0).nullable()
const nullableIsoTimestampSchema = isoTimestampSchema.nullable()

const overviewCoverageStatusSchema = z.enum([
  'ready',
  'building',
  'lagging',
  'invalidated',
])
const overviewGranularitySchema = z.enum(['hour', 'day'])
const overviewRangeModeSchema = z.enum(['24h', 'day', 'multi_day'])

const overviewStatsCoverageWireSchema = z.object({
  status: overviewCoverageStatusSchema,
  complete: z.boolean(),
  generation: nonNegIntSchema,
  backfill_done: z.boolean(),
  backfill_progress_pct: z.number().finite().min(0).max(100).nullable(),
  watermark_at: nullableIsoTimestampSchema,
  covered_from: nullableIsoTimestampSchema,
  covered_to_exclusive: nullableIsoTimestampSchema,
  log_dropped_count: nonNegIntSchema,
  log_uncertain_count: nonNegIntSchema,
  notice: z.string(),
})

const overviewStatsTotalsWireSchema = z.object({
  total: nonNegIntSchema,
  success: nonNegIntSchema,
  failed: nonNegIntSchema,
  limited: nonNegIntSchema,
  unknown: nonNegIntSchema,
  success_rate: nullableFiniteNonNegNumberSchema,
  avg_duration_ms: nullableFiniteNonNegNumberSchema,
  duration_sample_count: nonNegIntSchema,
  active_model_count: nonNegIntSchema,
  named_model_calls_total: nonNegIntSchema,
  unnamed_model_calls_total: nonNegIntSchema,
  named_channel_calls_total: nonNegIntSchema,
  unnamed_channel_calls_total: nonNegIntSchema,
})

const overviewStatsBucketChannelWireSchema = z.object({
  channel_id: z.string(),
  present: z.boolean(),
  total: nonNegIntSchema,
  success: nonNegIntSchema,
  failed: nonNegIntSchema,
  limited: nonNegIntSchema,
  unknown: nonNegIntSchema,
  success_rate: nullableFiniteNonNegNumberSchema,
  avg_duration_ms: nullableFiniteNonNegNumberSchema,
  duration_sample_count: nonNegIntSchema,
})

const overviewStatsBucketWireSchema = z.object({
  start: isoTimestampSchema,
  end_exclusive: isoTimestampSchema,
  label: z.string(),
  covered: z.boolean(),
  total: nonNegIntSchema,
  success: nonNegIntSchema,
  failed: nonNegIntSchema,
  limited: nonNegIntSchema,
  unknown: nonNegIntSchema,
  success_rate: nullableFiniteNonNegNumberSchema,
  avg_duration_ms: nullableFiniteNonNegNumberSchema,
  duration_sample_count: nonNegIntSchema,
  by_channel: z.array(overviewStatsBucketChannelWireSchema),
})

const overviewStatsChannelItemWireSchema = z.object({
  channel_id: z.string(),
  present: z.boolean(),
  total: nonNegIntSchema,
  success: nonNegIntSchema,
  failed: nonNegIntSchema,
  limited: nonNegIntSchema,
  unknown: nonNegIntSchema,
  success_rate: nullableFiniteNonNegNumberSchema,
  avg_duration_ms: nullableFiniteNonNegNumberSchema,
  duration_sample_count: nonNegIntSchema,
  share_percent: finiteNonNegNumberSchema,
})

const overviewStatsModelItemWireSchema = z.object({
  model: z.string(),
  present: z.boolean(),
  is_other: z.boolean(),
  total: nonNegIntSchema,
  success: nonNegIntSchema,
  failed: nonNegIntSchema,
  limited: nonNegIntSchema,
  unknown: nonNegIntSchema,
  success_rate: nullableFiniteNonNegNumberSchema,
  avg_duration_ms: nullableFiniteNonNegNumberSchema,
  duration_sample_count: nonNegIntSchema,
  share_percent: finiteNonNegNumberSchema,
})

const overviewStatsModelSeriesWireSchema = z.object({
  model: z.string(),
  present: z.boolean(),
  is_other: z.boolean(),
  total: nonNegIntSchema,
  points: z.array(nonNegIntSchema),
})

export const overviewStatsResponseWireSchema = z
  .object({
    scope: z.literal('derived'),
    timezone: z.literal('Asia/Shanghai'),
    range_mode: overviewRangeModeSchema,
    granularity: overviewGranularitySchema,
    from: isoTimestampSchema,
    to_exclusive: isoTimestampSchema,
    as_of: isoTimestampSchema,
    coverage: overviewStatsCoverageWireSchema,
    totals: overviewStatsTotalsWireSchema,
    buckets: z.array(overviewStatsBucketWireSchema),
    channels: z.array(overviewStatsChannelItemWireSchema),
    models: z.array(overviewStatsModelItemWireSchema),
    model_series: z.array(overviewStatsModelSeriesWireSchema),
  })
  .superRefine((data, ctx) => {
    const bucketCount = data.buckets.length
    for (let i = 0; i < data.model_series.length; i += 1) {
      const series = data.model_series[i]
      if (series && series.points.length !== bucketCount) {
        ctx.addIssue({
          code: 'custom',
          path: ['model_series', i, 'points'],
          message: '模型序列点数与时间桶数量不一致',
        })
      }
    }
  })

export interface ParseOverviewStatsMeta {
  fetchedAt: string
  chartRange: OverviewStatsRange
  chartRangeLabel: string
  chartWindowDescription: string
}

export function parseOverviewStatsResponse(
  raw: unknown,
  meta: ParseOverviewStatsMeta,
): OverviewStatsSnapshot {
  const parsed = overviewStatsResponseWireSchema.parse(raw)

  const coverage: OverviewStatsCoverage = {
    status: parsed.coverage.status,
    complete: parsed.coverage.complete,
    generation: parsed.coverage.generation,
    backfillDone: parsed.coverage.backfill_done,
    backfillProgressPct: parsed.coverage.backfill_progress_pct,
    watermarkAt: parsed.coverage.watermark_at,
    coveredFrom: parsed.coverage.covered_from,
    coveredToExclusive: parsed.coverage.covered_to_exclusive,
    logDroppedCount: parsed.coverage.log_dropped_count,
    logUncertainCount: parsed.coverage.log_uncertain_count,
    notice: parsed.coverage.notice,
  }

  const totals: OverviewStatsTotals = {
    total: parsed.totals.total,
    success: parsed.totals.success,
    failed: parsed.totals.failed,
    limited: parsed.totals.limited,
    unknown: parsed.totals.unknown,
    successRate: parsed.totals.success_rate,
    avgDurationMs: parsed.totals.avg_duration_ms,
    durationSampleCount: parsed.totals.duration_sample_count,
    activeModelCount: parsed.totals.active_model_count,
    namedModelCallsTotal: parsed.totals.named_model_calls_total,
    unnamedModelCallsTotal: parsed.totals.unnamed_model_calls_total,
    namedChannelCallsTotal: parsed.totals.named_channel_calls_total,
    unnamedChannelCallsTotal: parsed.totals.unnamed_channel_calls_total,
  }

  const buckets: OverviewStatsBucket[] = parsed.buckets.map((bucket) => {
    const byChannel: Record<string, number> = {}
    const channelDetails: OverviewStatsBucketChannel[] = bucket.by_channel.map(
      (ch) => {
        const key = ch.present ? ch.channel_id.trim() : ''
        byChannel[key] = (byChannel[key] ?? 0) + ch.total
        return {
          channelId: ch.channel_id,
          present: ch.present,
          total: ch.total,
          success: ch.success,
          failed: ch.failed,
          limited: ch.limited,
          unknown: ch.unknown,
          successRate: ch.success_rate,
          avgDurationMs: ch.avg_duration_ms,
          durationSampleCount: ch.duration_sample_count,
        }
      },
    )
    return {
      start: bucket.start,
      endExclusive: bucket.end_exclusive,
      label: bucket.label,
      covered: bucket.covered,
      total: bucket.total,
      success: bucket.success,
      failed: bucket.failed,
      limited: bucket.limited,
      unknown: bucket.unknown,
      successRate: bucket.success_rate,
      avgDurationMs: bucket.avg_duration_ms,
      durationSampleCount: bucket.duration_sample_count,
      byChannel,
      channelDetails,
    }
  })

  const channels: OverviewStatsChannelItem[] = parsed.channels.map((ch) => ({
    channelId: ch.channel_id,
    present: ch.present,
    total: ch.total,
    success: ch.success,
    failed: ch.failed,
    limited: ch.limited,
    unknown: ch.unknown,
    successRate: ch.success_rate,
    avgDurationMs: ch.avg_duration_ms,
    durationSampleCount: ch.duration_sample_count,
    sharePercent: ch.share_percent,
  }))

  const models: OverviewStatsModelItem[] = parsed.models.map((m) => ({
    model: m.model,
    present: m.present,
    isOther: m.is_other,
    total: m.total,
    success: m.success,
    failed: m.failed,
    limited: m.limited,
    unknown: m.unknown,
    successRate: m.success_rate,
    avgDurationMs: m.avg_duration_ms,
    durationSampleCount: m.duration_sample_count,
    sharePercent: m.share_percent,
  }))

  const modelSeries: OverviewStatsModelSeries[] = parsed.model_series.map(
    (s) => ({
      model: s.model,
      present: s.present,
      isOther: s.is_other,
      total: s.total,
      points: [...s.points],
    }),
  )

  return {
    fetchedAt: meta.fetchedAt,
    chartRange: meta.chartRange,
    chartRangeLabel: meta.chartRangeLabel,
    chartWindowDescription: meta.chartWindowDescription,
    scope: 'derived',
    rangeMode: parsed.range_mode,
    granularity: parsed.granularity,
    timezone: 'Asia/Shanghai',
    from: parsed.from,
    toExclusive: parsed.to_exclusive,
    asOf: parsed.as_of,
    coverage,
    totals,
    buckets,
    channels,
    models,
    modelSeries,
  }
}

// ---------------------------------------------------------------------------
// 9. 实时监控解析（GET /api/monitor/realtime & /{call_id}）
// ---------------------------------------------------------------------------

const monitorStageNameSchema = z.enum([
  'ingress',
  'account_select',
  'proxy_resolve',
  'upstream_execute',
  'result_save',
])
const monitorStageStatusSchema = z.enum(['started', 'ok', 'failed', 'skipped'])
const monitorCountMapSchema = z.record(z.string(), nonNegIntSchema)

const monitorStageEventWireSchema = z.object({
  at: z.string(),
  call_id: nonEmptyTrimmedStringSchema,
  trace_id: z.string().optional(),
  channel_id: z.string().optional(),
  model: z.string().optional(),
  stage: monitorStageNameSchema,
  status: monitorStageStatusSchema.optional(),
  elapsed_ms: nonNegIntSchema.optional(),
})

const monitorCallInfoWireSchema = z.object({
  call_id: nonEmptyTrimmedStringSchema,
  trace_id: z.string(),
  request_id: z.string(),
  endpoint: z.string(),
  model: z.string(),
  channel_id: z.string().optional(),
  operation: z.string().optional(),
  identity_id: z.string().optional(),
  status: z.number().int().min(0).optional(),
  error: z.string().optional(),
  time: z.string().optional(),
  started_at: z.string().optional(),
  completed_at: z.string().optional(),
  duration_ms: nonNegIntSchema.optional(),
  active: z.boolean().optional(),
  slow: z.boolean().optional(),
  current_stage: monitorStageNameSchema.optional(),
  stages: z.array(monitorStageEventWireSchema).optional(),
})

const monitorCapabilitiesWireSchema = z.object({
  active_tracking: z.boolean(),
  duration_tracking: z.boolean(),
  stage_events: z.boolean(),
  p95_latency: z.boolean(),
  slow_threshold_ms: nonNegIntSchema,
})

const monitorWindowWireSchema = z.object({
  completed: nonNegIntSchema,
  completed_capacity: nonNegIntSchema,
  active: nonNegIntSchema,
  active_capacity: nonNegIntSchema,
  active_truncated: z.boolean(),
  events: nonNegIntSchema,
  events_capacity: nonNegIntSchema,
})

const monitorSummaryWireSchema = z.object({
  active: nonNegIntSchema,
  completed: nonNegIntSchema,
  total: nonNegIntSchema,
  success: nonNegIntSchema,
  failed: nonNegIntSchema,
  rate_limited: nonNegIntSchema,
  unknown: nonNegIntSchema,
  success_rate: nullableFiniteNonNegNumberSchema,
  avg_duration_ms: nullableFiniteNonNegNumberSchema,
  p95_duration_ms: nullableFiniteNonNegNumberSchema,
  duration_sample_count: nonNegIntSchema,
  slow_count: nonNegIntSchema,
  very_slow_count: nonNegIntSchema,
  by_channel: monitorCountMapSchema,
  by_operation: monitorCountMapSchema,
  by_status: monitorCountMapSchema,
  by_endpoint: monitorCountMapSchema,
  by_model: monitorCountMapSchema,
})

export const monitorRealtimeResponseWireSchema = z.object({
  updated_at: nonEmptyTrimmedStringSchema,
  capabilities: monitorCapabilitiesWireSchema,
  window: monitorWindowWireSchema,
  summary: monitorSummaryWireSchema,
  active: z.array(monitorCallInfoWireSchema),
  recent: z.array(monitorCallInfoWireSchema),
  slow: z.array(monitorCallInfoWireSchema),
  events: z.array(monitorStageEventWireSchema),
  total: nonNegIntSchema,
  limit: posIntSchema,
  offset: nonNegIntSchema,
})

export const monitorRealtimeDetailResponseWireSchema = z.object({
  detail: monitorCallInfoWireSchema,
})

function projectMonitorStageEvent(
  ev: z.infer<typeof monitorStageEventWireSchema>,
): MonitorStageEvent {
  const out: MonitorStageEvent = {
    at: ev.at,
    callId: ev.call_id.trim(),
    stage: ev.stage,
  }
  if (ev.trace_id !== undefined) out.traceId = ev.trace_id
  if (ev.channel_id !== undefined) out.channelId = ev.channel_id
  if (ev.model !== undefined) out.model = ev.model
  if (ev.status !== undefined) out.status = ev.status
  if (ev.elapsed_ms !== undefined) out.elapsedMs = ev.elapsed_ms
  return out
}

function projectMonitorCallInfo(
  item: z.infer<typeof monitorCallInfoWireSchema>,
): MonitorCallRecord {
  const out: MonitorCallRecord = {
    callId: item.call_id.trim(),
    traceId: item.trace_id,
    requestId: item.request_id,
    endpoint: item.endpoint,
    model: item.model,
  }
  if (item.channel_id !== undefined) out.channelId = item.channel_id
  if (item.operation !== undefined) out.operation = item.operation
  if (item.identity_id !== undefined) out.identityId = item.identity_id
  if (item.status !== undefined) out.status = item.status
  if (item.error !== undefined) {
    out.error = sanitizeSafeErrorText(item.error) ?? ''
  }
  if (item.time !== undefined) out.time = item.time
  if (item.started_at !== undefined) out.startedAt = item.started_at
  if (item.completed_at !== undefined) out.completedAt = item.completed_at
  if (item.duration_ms !== undefined) out.durationMs = item.duration_ms
  if (item.active !== undefined) out.active = item.active
  if (item.slow !== undefined) out.slow = item.slow
  if (item.current_stage !== undefined) out.currentStage = item.current_stage
  if (item.stages !== undefined) {
    out.stages = item.stages.map(projectMonitorStageEvent)
  }
  return out
}

export function parseMonitorRealtimeResponse(
  raw: unknown,
  fetchedAt: string = new Date().toISOString(),
): MonitorRealtimeSnapshot {
  const parsed = monitorRealtimeResponseWireSchema.parse(raw)
  return {
    updatedAt: parsed.updated_at.trim(),
    fetchedAt,
    capabilities: {
      activeTracking: parsed.capabilities.active_tracking,
      durationTracking: parsed.capabilities.duration_tracking,
      stageEvents: parsed.capabilities.stage_events,
      p95Latency: parsed.capabilities.p95_latency,
      slowThresholdMs: parsed.capabilities.slow_threshold_ms,
    },
    window: {
      completed: parsed.window.completed,
      completedCapacity: parsed.window.completed_capacity,
      active: parsed.window.active,
      activeCapacity: parsed.window.active_capacity,
      activeTruncated: parsed.window.active_truncated,
      events: parsed.window.events,
      eventsCapacity: parsed.window.events_capacity,
    },
    summary: {
      active: parsed.summary.active,
      completed: parsed.summary.completed,
      total: parsed.summary.total,
      success: parsed.summary.success,
      failed: parsed.summary.failed,
      rateLimited: parsed.summary.rate_limited,
      unknown: parsed.summary.unknown,
      successRate: parsed.summary.success_rate,
      avgDurationMs: parsed.summary.avg_duration_ms,
      p95DurationMs: parsed.summary.p95_duration_ms,
      durationSampleCount: parsed.summary.duration_sample_count,
      slowCount: parsed.summary.slow_count,
      verySlowCount: parsed.summary.very_slow_count,
      byChannel: { ...parsed.summary.by_channel },
      byOperation: { ...parsed.summary.by_operation },
      byStatus: { ...parsed.summary.by_status },
      byEndpoint: { ...parsed.summary.by_endpoint },
      byModel: { ...parsed.summary.by_model },
    },
    active: parsed.active.map(projectMonitorCallInfo),
    recent: parsed.recent.map(projectMonitorCallInfo),
    slow: parsed.slow.map(projectMonitorCallInfo),
    events: parsed.events.map(projectMonitorStageEvent),
    total: parsed.total,
    limit: parsed.limit,
    offset: parsed.offset,
  }
}

export function parseMonitorRealtimeDetailResponse(
  raw: unknown,
): MonitorCallRecord {
  const parsed = monitorRealtimeDetailResponseWireSchema.parse(raw)
  return projectMonitorCallInfo(parsed.detail)
}

// ---------------------------------------------------------------------------
// 10. Opaque 账号 ID、完整分组/代理目录与渠道用量解析
// ---------------------------------------------------------------------------

const opaqueAccountIdsWireSchema = z
  .object({
    id_mode: z.literal('opaque'),
    account_ids: z.array(nonEmptyTrimmedStringSchema),
    total: nonNegIntSchema,
    as_of: isoTimestampSchema,
  })
  .passthrough()
  .superRefine((data, ctx) => {
    if ('tokens' in data) {
      ctx.addIssue({
        code: 'custom',
        path: ['tokens'],
        message: 'id_mode=opaque 响应严禁包含 tokens 字段',
      })
    }
    const seen = new Set<string>()
    for (let i = 0; i < data.account_ids.length; i += 1) {
      const id = data.account_ids[i]!.trim()
      if (!id || looksLikeCredentialString(id)) {
        ctx.addIssue({
          code: 'custom',
          path: ['account_ids', i],
          message: 'account_ids 中检测到非法或疑似凭据标识',
        })
      }
      seen.add(id)
    }
    if (seen.size !== data.total) {
      ctx.addIssue({
        code: 'custom',
        path: ['total'],
        message: '去重后的 account_ids 数量与 total 不一致，拒绝不完整集合',
      })
    }
  })

export function parseOpaqueAccountIdsResponse(
  raw: unknown,
): OpaqueAccountIdsResult {
  const parsed = opaqueAccountIdsWireSchema.parse(raw)
  const uniqueIds = Array.from(
    new Set(parsed.account_ids.map((id) => id.trim())),
  )
  return {
    idMode: 'opaque',
    accountIds: uniqueIds,
    total: uniqueIds.length,
    asOf: parsed.as_of,
  }
}

const accountGroupDetailWireSchema = z.object({
  id: nonEmptyTrimmedStringSchema,
  name: z.string(),
  proxy: z.string().optional(),
  proxy_group_id: z.string().optional(),
  enabled: z.boolean().optional(),
  notes: z.string().optional(),
  account_count: nonNegIntSchema.optional(),
})

function projectAccountGroupDetail(
  raw: z.infer<typeof accountGroupDetailWireSchema>,
): AccountGroupDetail {
  const id = raw.id.trim()
  const name = raw.name.trim() || id
  const safeProxy = sanitizeDisplayProxy(raw.proxy) ?? ''
  const rawProxyGroupId = asOptionalTrimmedString(raw.proxy_group_id) ?? ''
  const proxyGroupId =
    rawProxyGroupId && !looksLikeCredentialString(rawProxyGroupId)
      ? rawProxyGroupId
      : ''
  const notes = sanitizeSafeOptionalText(raw.notes) ?? ''
  return {
    id,
    name,
    proxy: safeProxy,
    proxyGroupId,
    enabled: raw.enabled ?? true,
    notes,
    accountCount: raw.account_count ?? 0,
  }
}

function parseProxyGroupOptions(rawList: unknown): ProxyGroupOption[] {
  if (!Array.isArray(rawList)) return []
  const out: ProxyGroupOption[] = []
  const seen = new Set<string>()
  for (const item of rawList) {
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue
    const obj = item as Record<string, unknown>
    const id = asOptionalTrimmedString(obj.id)
    if (!id || looksLikeCredentialString(id) || seen.has(id)) continue
    seen.add(id)
    const rawName = sanitizeSafeOptionalText(obj.name) ?? id
    const enabled = typeof obj.enabled === 'boolean' ? obj.enabled : true
    const explicitCount = parseNonNegInt(obj.member_count)
    const nodesCount = Array.isArray(obj.nodes) ? obj.nodes.length : null
    const membersCount = Array.isArray(obj.members) ? obj.members.length : null
    out.push({
      id,
      name: rawName,
      enabled,
      memberCount: explicitCount ?? nodesCount ?? membersCount ?? 0,
    })
  }
  return out
}

const accountGroupsCatalogWireSchema = z.object({
  groups: z.array(accountGroupDetailWireSchema),
  proxy_groups: z.array(z.record(z.string(), z.unknown())).optional(),
  generation: nonNegIntSchema.optional(),
})

export function parseAccountGroupsCatalogResponse(
  raw: unknown,
): AccountGroupsCatalog {
  const parsed = accountGroupsCatalogWireSchema.parse(raw)
  const out: AccountGroupsCatalog = {
    groups: parsed.groups.map(projectAccountGroupDetail),
    proxyGroups: parseProxyGroupOptions(parsed.proxy_groups),
  }
  if (parsed.generation !== undefined) {
    out.generation = parsed.generation
  }
  return out
}

const usageCostWireSchema = z.object({
  kind: z.string().optional(),
  quota: z.number().finite().optional(),
  credits: z.number().finite().optional(),
  aggregated: z.boolean().optional(),
})

const channelUsageItemWireSchema = z.object({
  id: z.string().optional(),
  ts: z.number().finite().optional(),
  trace_id: z.string().optional(),
  channel: z.string().optional(),
  account_id: z.string().optional(),
  action: z.string().optional(),
  model: z.string().optional(),
  result: z.string().optional(),
  upstream_id: z.string().optional(),
  note: z.string().optional(),
  attempt_seq: z.number().int().nullable().optional(),
  elapsed_ms: z.number().int().nullable().optional(),
  cost: usageCostWireSchema.optional(),
})

const channelUsageListWireSchema = z.object({
  items: z.array(channelUsageItemWireSchema),
  total: nonNegIntSchema,
  limit: nonNegIntSchema,
  offset: nonNegIntSchema,
})

export function parseChannelUsageResponse(raw: unknown): AccountUsageSnapshot {
  const parsed = channelUsageListWireSchema.parse(raw)
  const items: AccountUsageEntry[] = parsed.items.map((item, idx) => {
    const entry: AccountUsageEntry = {
      id: asOptionalTrimmedString(item.id) ?? `usage-${idx}`,
      ts: typeof item.ts === 'number' && Number.isFinite(item.ts) ? item.ts : 0,
      traceId: item.trace_id ?? '',
      channel: item.channel ?? '',
      accountId: item.account_id ?? '',
      action: item.action ?? '',
      model: item.model ?? '',
      result: item.result ?? '',
      upstreamId: item.upstream_id ?? '',
    }
    const safeNote = sanitizeSafeOptionalText(item.note)
    if (safeNote !== undefined) entry.note = safeNote
    if (item.attempt_seq !== undefined) entry.attemptSeq = item.attempt_seq
    if (item.elapsed_ms !== undefined) entry.elapsedMs = item.elapsed_ms
    if (item.cost !== undefined) {
      entry.cost = {
        ...(item.cost.kind !== undefined ? { kind: item.cost.kind } : {}),
        ...(item.cost.quota !== undefined ? { quota: item.cost.quota } : {}),
        ...(item.cost.credits !== undefined
          ? { credits: item.cost.credits }
          : {}),
        ...(item.cost.aggregated !== undefined
          ? { aggregated: item.cost.aggregated }
          : {}),
      }
    }
    return entry
  })
  return {
    items,
    total: parsed.total,
    limit: parsed.limit,
    offset: parsed.offset,
  }
}

// ---------------------------------------------------------------------------
// 11. 账号/分组写操作响应与通用任务解析（所有返回账号均经白名单脱敏投影）
// ---------------------------------------------------------------------------

const accountWriteMetaWireShape = {
  generation: nonNegIntSchema,
  current_generation: nonNegIntSchema,
  previous_generation: nonNegIntSchema,
  idempotent: z.boolean(),
  degraded: z.boolean(),
}

function toAccountRecordFromProjected(
  item: ProjectedAdminAccount,
): AccountRecord {
  return {
    id: item.id,
    identifier: item.identifier,
    channel: item.channel,
    routeLine: item.routeLine,
    sourceType: item.sourceType,
    ...(item.accountType !== undefined ? { accountType: item.accountType } : {}),
    ...(item.rawStatus !== undefined ? { rawStatus: item.rawStatus } : {}),
    status: item.effectiveStatus,
    reasonCode: item.reasonCode,
    statusSummary: item.statusSummary,
    statusReason: item.statusReason,
    groupId: item.groupId,
    group: item.groupName,
    ...(item.proxy !== undefined ? { proxy: item.proxy } : {}),
    ...(item.notes !== undefined ? { notes: item.notes } : {}),
    hasAccessToken: item.hasAccessToken,
    hasRefreshToken: item.hasRefreshToken,
    hasSessionToken: item.hasSessionToken,
    hasCookie: item.hasCookie,
    meterKind: item.meterKind,
    quotaState: item.quotaState,
    quotaValue: item.quotaValue,
    quota:
      item.quota.kind === 'numeric'
        ? {
            kind: 'numeric',
            unit: item.quota.unit,
            remaining: item.quota.remaining,
            label: item.quota.label,
          }
        : {
            kind: item.quota.kind,
            unit: item.quota.unit,
            label: item.quota.label,
          },
    lastCheckedAt: item.lastCheckedAt,
    lastUsedAt: item.lastUsedAt,
    imageCooldownUntil: item.imageCooldownUntil,
    uploadCooldownUntil: item.uploadCooldownUntil,
    dailyImageCount: item.dailyImageCount,
    verificationRequired: item.verificationRequired,
  }
}

function projectAccountRecordList(
  rawItems: Record<string, unknown>[],
  groupNameById?: ReadonlyMap<string, string> | Readonly<Record<string, string>>,
): AccountRecord[] {
  return rawItems.map((item, idx) =>
    toAccountRecordFromProjected(
      projectSingleAccount(item, idx, groupNameById),
    ),
  )
}

function sanitizeErrorsArray(errors: string[]): string[] {
  const out: string[] = []
  for (const rawErr of errors) {
    const clean = sanitizeSafeErrorText(rawErr)
    if (clean) out.push(clean)
  }
  return out
}

const accountCreateResponseWireSchema = z.object({
  ...accountWriteMetaWireShape,
  added: nonNegIntSchema,
  skipped: nonNegIntSchema,
  refreshed: nonNegIntSchema,
  refresh_deferred: z.boolean().optional(),
  errors: z.array(z.string()),
  items: z.array(z.record(z.string(), z.unknown())),
})

export function parseAccountCreateResponse(
  raw: unknown,
  groupNameById?: ReadonlyMap<string, string> | Readonly<Record<string, string>>,
): AccountCreateBatchResult {
  const parsed = accountCreateResponseWireSchema.parse(raw)
  return {
    added: parsed.added,
    skipped: parsed.skipped,
    refreshed: parsed.refreshed,
    refreshDeferred: parsed.refresh_deferred === true,
    errors: sanitizeErrorsArray(parsed.errors),
    items: projectAccountRecordList(parsed.items, groupNameById),
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const accountUpdateResponseWireSchema = z.object({
  ...accountWriteMetaWireShape,
  item: z.record(z.string(), z.unknown()).nullable(),
  items: z.array(z.record(z.string(), z.unknown())),
})

export function parseAccountUpdateResponse(
  raw: unknown,
  groupNameById?: ReadonlyMap<string, string> | Readonly<Record<string, string>>,
): AccountUpdateResult {
  const parsed = accountUpdateResponseWireSchema.parse(raw)
  return {
    item: parsed.item
      ? toAccountRecordFromProjected(
          projectSingleAccount(parsed.item, 0, groupNameById),
        )
      : null,
    items: projectAccountRecordList(parsed.items, groupNameById),
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const accountDeleteResponseWireSchema = z.object({
  ...accountWriteMetaWireShape,
  removed: nonNegIntSchema,
  items: z.array(z.record(z.string(), z.unknown())),
})

export function parseAccountDeleteResponse(
  raw: unknown,
  groupNameById?: ReadonlyMap<string, string> | Readonly<Record<string, string>>,
): AccountDeleteResult {
  const parsed = accountDeleteResponseWireSchema.parse(raw)
  return {
    removed: parsed.removed,
    items: projectAccountRecordList(parsed.items, groupNameById),
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const accountBatchUpdateResponseWireSchema = z.object({
  ...accountWriteMetaWireShape,
  updated: nonNegIntSchema,
  errors: z.array(z.string()),
  items: z.array(z.record(z.string(), z.unknown())),
})

export function parseAccountBatchUpdateResponse(
  raw: unknown,
  groupNameById?: ReadonlyMap<string, string> | Readonly<Record<string, string>>,
): AccountBatchUpdateResult {
  const parsed = accountBatchUpdateResponseWireSchema.parse(raw)
  return {
    updated: parsed.updated,
    errors: sanitizeErrorsArray(parsed.errors),
    items: projectAccountRecordList(parsed.items, groupNameById),
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const accountGroupBindResponseWireSchema = z.object({
  ...accountWriteMetaWireShape,
  updated: nonNegIntSchema,
  errors: z.array(z.string()),
  group_id: z.string(),
  groups: z.array(accountGroupDetailWireSchema),
  proxy_groups: z.array(z.record(z.string(), z.unknown())),
  items: z.array(z.record(z.string(), z.unknown())),
})

export function parseAccountGroupBindResponse(
  raw: unknown,
): AccountGroupBindResult {
  const parsed = accountGroupBindResponseWireSchema.parse(raw)
  const groups = parsed.groups.map(projectAccountGroupDetail)
  const groupNameById = new Map(groups.map((g) => [g.id, g.name]))
  return {
    updated: parsed.updated,
    errors: sanitizeErrorsArray(parsed.errors),
    groupId: parsed.group_id,
    groups,
    proxyGroups: parseProxyGroupOptions(parsed.proxy_groups),
    items: projectAccountRecordList(parsed.items, groupNameById),
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const accountClearCooldownResponseWireSchema = z.object({
  cleared: z.boolean(),
  account_id: nonEmptyTrimmedStringSchema,
  channel_id: z.string(),
  is_codex: z.boolean(),
  cleared_disk: z.boolean(),
  cleared_pool: z.boolean(),
  cleared_tracker: z.boolean(),
  item: z.record(z.string(), z.unknown()).nullable(),
})

export function parseAccountClearCooldownResponse(
  raw: unknown,
  groupNameById?: ReadonlyMap<string, string> | Readonly<Record<string, string>>,
): AccountClearCooldownResult {
  const parsed = accountClearCooldownResponseWireSchema.parse(raw)
  return {
    cleared: parsed.cleared,
    accountId: parsed.account_id.trim(),
    channelId: parsed.channel_id,
    isCodex: parsed.is_codex,
    clearedDisk: parsed.cleared_disk,
    clearedPool: parsed.cleared_pool,
    clearedTracker: parsed.cleared_tracker,
    item: parsed.item
      ? toAccountRecordFromProjected(
          projectSingleAccount(parsed.item, 0, groupNameById),
        )
      : null,
  }
}

const accountRefreshOutcomeSchema = z.enum([
  'updated',
  'skipped',
  'conflict',
  'temporary_error',
  'invalidated',
])

const accountRefreshItemWireSchema = z.object({
  account_id: nonEmptyTrimmedStringSchema,
  outcome: accountRefreshOutcomeSchema,
  reason: z.string().optional(),
  shared: z.boolean().optional(),
  generation: nonNegIntSchema.optional(),
})

const accountRefreshResponseWireSchema = z.object({
  status: z.literal('success'),
  total: nonNegIntSchema,
  updated: nonNegIntSchema,
  skipped: nonNegIntSchema,
  conflict: nonNegIntSchema,
  invalidated: nonNegIntSchema,
  temporary_error: nonNegIntSchema,
  results: z.array(accountRefreshItemWireSchema),
})

export function parseAccountRefreshResponse(
  raw: unknown,
): AccountRefreshResult {
  const parsed = accountRefreshResponseWireSchema.parse(raw)
  return {
    status: 'success',
    total: parsed.total,
    updated: parsed.updated,
    skipped: parsed.skipped,
    conflict: parsed.conflict,
    invalidated: parsed.invalidated,
    temporaryError: parsed.temporary_error,
    results: parsed.results.map((item) => {
      const safeReason =
        item.reason !== undefined ? sanitizeSafeErrorText(item.reason) : null
      return {
        accountId: item.account_id.trim(),
        outcome: item.outcome,
        ...(safeReason ? { reason: safeReason } : {}),
        ...(item.shared !== undefined ? { shared: item.shared } : {}),
        ...(item.generation !== undefined
          ? { generation: item.generation }
          : {}),
      }
    }),
  }
}

const accountProbeResponseWireSchema = z.object({
  current_available: nonNegIntSchema,
  current_quota: nonNegIntSchema,
  estimated_available: nonNegIntSchema,
  estimated_quota: nonNegIntSchema,
  unconfirmed_available: nonNegIntSchema,
  unknown_quota_count: nonNegIntSchema,
  pool_freshness_seconds: finiteNonNegNumberSchema,
  pool_last_checked_at: nullableIsoTimestampSchema,
  pool_refreshed: nonNegIntSchema,
  pool_refresh_errors: z.array(z.string()),
  probed: z.object({
    ok: nonNegIntSchema,
    exhausted: nonNegIntSchema,
    invalid: nonNegIntSchema,
    unreachable: nonNegIntSchema,
  }),
  generation: nonNegIntSchema,
  current_generation: nonNegIntSchema,
  previous_generation: nonNegIntSchema,
  degraded: z.boolean(),
})

export function parseAccountProbeResponse(raw: unknown): AccountProbeResult {
  const parsed = accountProbeResponseWireSchema.parse(raw)
  return {
    currentAvailable: parsed.current_available,
    currentQuota: parsed.current_quota,
    estimatedAvailable: parsed.estimated_available,
    estimatedQuota: parsed.estimated_quota,
    unconfirmedAvailable: parsed.unconfirmed_available,
    unknownQuotaCount: parsed.unknown_quota_count,
    poolFreshnessSeconds: parsed.pool_freshness_seconds,
    poolLastCheckedAt: parsed.pool_last_checked_at,
    poolRefreshed: parsed.pool_refreshed,
    poolRefreshErrors: sanitizeErrorsArray(parsed.pool_refresh_errors),
    probed: {
      ok: parsed.probed.ok,
      exhausted: parsed.probed.exhausted,
      invalid: parsed.probed.invalid,
      unreachable: parsed.probed.unreachable,
    },
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    degraded: parsed.degraded,
  }
}

const accountGroupUpsertResponseWireSchema = z.object({
  ...accountWriteMetaWireShape,
  group: accountGroupDetailWireSchema.optional(),
  groups: z.array(accountGroupDetailWireSchema),
  proxy_groups: z.array(z.record(z.string(), z.unknown())),
})

export function parseAccountGroupUpsertResponse(
  raw: unknown,
): AccountGroupSaveResult {
  const parsed = accountGroupUpsertResponseWireSchema.parse(raw)
  return {
    group: parsed.group ? projectAccountGroupDetail(parsed.group) : null,
    groups: parsed.groups.map(projectAccountGroupDetail),
    proxyGroups: parseProxyGroupOptions(parsed.proxy_groups),
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const accountGroupDeleteResponseWireSchema = z.object({
  ...accountWriteMetaWireShape,
  deleted: nonEmptyTrimmedStringSchema,
  groups: z.array(accountGroupDetailWireSchema),
  proxy_groups: z.array(z.record(z.string(), z.unknown())),
  items: z.array(z.record(z.string(), z.unknown())),
})

export function parseAccountGroupDeleteResponse(
  raw: unknown,
): AccountGroupDeleteResult {
  const parsed = accountGroupDeleteResponseWireSchema.parse(raw)
  const groups = parsed.groups.map(projectAccountGroupDetail)
  const groupNameById = new Map(groups.map((g) => [g.id, g.name]))
  return {
    deleted: parsed.deleted.trim(),
    groups,
    proxyGroups: parseProxyGroupOptions(parsed.proxy_groups),
    items: projectAccountRecordList(parsed.items, groupNameById),
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const taskStatusSchema = z.enum([
  'queued',
  'running',
  'completed',
  'failed',
  'cancelled',
])
const taskTierSchema = z.enum(['light', 'heavy'])

const taskSnapshotWireSchema = z.object({
  task_id: nonEmptyTrimmedStringSchema,
  task_type: z.string(),
  type: z.string(),
  tier: taskTierSchema,
  status: taskStatusSchema,
  progress: nonNegIntSchema,
  total: nonNegIntSchema,
  progress_id: z.string(),
  client_task_id: z.string(),
  current_batch_size: nonNegIntSchema,
  current_batch_done: nonNegIntSchema,
  batch_remaining: nonNegIntSchema,
  cancel_requested: z.boolean(),
  error: z.string(),
  result: z.record(z.string(), z.unknown()).nullable(),
  request_id: z.string().optional(),
  trace_id: z.string().optional(),
  created_at: z.string(),
  updated_at: z.string(),
})

function projectTaskSnapshot(
  task: z.infer<typeof taskSnapshotWireSchema>,
): ConsoleTaskSnapshot {
  return {
    taskId: task.task_id.trim(),
    taskType: task.task_type,
    type: task.type,
    tier: task.tier,
    status: task.status,
    progress: task.progress,
    total: task.total,
    progressId: task.progress_id,
    clientTaskId: task.client_task_id,
    currentBatchSize: task.current_batch_size,
    currentBatchDone: task.current_batch_done,
    batchRemaining: task.batch_remaining,
    cancelRequested: task.cancel_requested,
    error: sanitizeSafeErrorText(task.error) ?? '',
    result: task.result,
    ...(task.request_id !== undefined ? { requestId: task.request_id } : {}),
    ...(task.trace_id !== undefined ? { traceId: task.trace_id } : {}),
    createdAt: task.created_at,
    updatedAt: task.updated_at,
  }
}

const tasksListWireSchema = z.object({
  tasks: z.array(taskSnapshotWireSchema),
})

export function parseTasksListResponse(raw: unknown): ConsoleTaskSnapshot[] {
  const parsed = tasksListWireSchema.parse(raw)
  return parsed.tasks.map(projectTaskSnapshot)
}

export function parseTaskSnapshotResponse(raw: unknown): ConsoleTaskSnapshot {
  return projectTaskSnapshot(taskSnapshotWireSchema.parse(raw))
}

const taskCancelResponseWireSchema = z.object({
  ok: z.literal(true),
  task_id: nonEmptyTrimmedStringSchema,
  status: taskStatusSchema,
  cancel_requested: z.boolean(),
  batch_remaining: nonNegIntSchema,
  tier: taskTierSchema,
})

export function parseTaskCancelResponse(raw: unknown): ConsoleTaskCancelResult {
  const parsed = taskCancelResponseWireSchema.parse(raw)
  return {
    ok: true,
    taskId: parsed.task_id.trim(),
    status: parsed.status,
    cancelRequested: parsed.cancel_requested,
    batchRemaining: parsed.batch_remaining,
    tier: parsed.tier,
  }
}

// ---------------------------------------------------------------------------
// 11. F3 应用 API 密钥严格 Zod 校验与白名单投影（/api/keys*）
// ---------------------------------------------------------------------------

const apiKeyRouteIdSchema = z.enum(['web', 'codex'])

const apiKeyUsageSummaryWireSchema = z.object({
  total_calls: nonNegIntSchema,
  success_calls: nonNegIntSchema,
  failed_calls: nonNegIntSchema,
})

const apiKeyPublicItemBaseShape = {
  id: nonEmptyTrimmedStringSchema,
  name: z.string(),
  key_prefix: z.string(),
  enabled: z.boolean(),
  allowed_channels: z.array(z.string()).nullable(),
  allowed_routes: z.array(apiKeyRouteIdSchema).nullable(),
  ip_allow: z.array(z.string()),
  ip_deny: z.array(z.string()),
  created_at: z.string(),
  rotated_at: z.string().nullable(),
  last_used_at: z.string().nullable(),
}

const apiKeyPublicItemForListWireSchema = z.object({
  ...apiKeyPublicItemBaseShape,
  usage_summary: apiKeyUsageSummaryWireSchema,
})

const apiKeyPublicItemForWriteWireSchema = z.object({
  ...apiKeyPublicItemBaseShape,
  usage_summary: apiKeyUsageSummaryWireSchema.optional(),
})

function projectApiKeyAllowedChannels(
  rawChannels: string[] | null,
): string[] | null {
  // 严格保留三态：null（全部渠道）、[]（历史零授权）、非空数组（指定渠道）
  if (rawChannels === null) {
    return null
  }
  if (rawChannels.length === 0) {
    return []
  }
  const seen = new Set<string>()
  const out: string[] = []
  for (const ch of rawChannels) {
    const normalized = ch.trim().toLowerCase()
    if (!normalized || seen.has(normalized)) continue
    seen.add(normalized)
    out.push(normalized)
  }
  return out
}

function projectApiKeyAllowedRoutes(
  rawRoutes: ApiKeyRouteId[] | null,
): ApiKeyRouteId[] | null {
  if (rawRoutes === null || rawRoutes.length === 0) {
    return null
  }
  const seen = new Set<ApiKeyRouteId>()
  const out: ApiKeyRouteId[] = []
  for (const route of rawRoutes) {
    if (!seen.has(route)) {
      seen.add(route)
      out.push(route)
    }
  }
  return out.length > 0 ? out : null
}

function projectApiKeyUsageSummary(
  rawSummary?: z.infer<typeof apiKeyUsageSummaryWireSchema>,
): ApiKeyUsageSummary {
  if (!rawSummary) {
    return { totalCalls: 0, successCalls: 0, failedCalls: 0 }
  }
  return {
    totalCalls: rawSummary.total_calls,
    successCalls: rawSummary.success_calls,
    failedCalls: rawSummary.failed_calls,
  }
}

function projectApiKeyPublicItem(
  item: z.infer<typeof apiKeyPublicItemForWriteWireSchema>,
): ApiKeyRecord {
  const safeId = item.id.trim()
  if (looksLikeCredentialString(safeId)) {
    throw new z.ZodError([
      {
        code: 'custom',
        path: ['id'],
        message: '应用密钥记录缺少合法的非凭据稳定 ID',
      },
    ])
  }
  const rawPrefix = item.key_prefix.trim()
  const safePrefix = looksLikeCredentialString(rawPrefix) ? 'sk-****' : rawPrefix
  const safeName = sanitizeSafeOptionalText(item.name) ?? ''

  // 严格白名单构造全新对象：绝不透传 key_hash、role、嵌套 key 或未知字段
  return {
    id: safeId,
    name: safeName,
    keyPrefix: safePrefix,
    enabled: item.enabled,
    allowedChannels: projectApiKeyAllowedChannels(item.allowed_channels),
    allowedRoutes: projectApiKeyAllowedRoutes(item.allowed_routes),
    ipAllow: item.ip_allow.map((entry) => entry.trim()).filter(Boolean),
    ipDeny: item.ip_deny.map((entry) => entry.trim()).filter(Boolean),
    createdAt: item.created_at.trim(),
    rotatedAt: asOptionalTrimmedString(item.rotated_at),
    lastUsedAt: asOptionalTrimmedString(item.last_used_at),
    usageSummary: projectApiKeyUsageSummary(item.usage_summary),
  }
}

const apiKeysListResponseWireSchema = z.object({
  items: z.array(apiKeyPublicItemForListWireSchema),
  generation: nonNegIntSchema.optional(),
})

export function parseApiKeysListResponse(raw: unknown): ApiKeyListSnapshot {
  const parsed = apiKeysListResponseWireSchema.parse(raw)
  return {
    items: parsed.items.map(projectApiKeyPublicItem),
    generation:
      parsed.generation !== undefined && isValidGeneration(parsed.generation)
        ? parsed.generation
        : null,
  }
}

const apiKeyWriteEnvelopeMetaShape = {
  generation: nonNegIntSchema,
  current_generation: nonNegIntSchema,
  previous_generation: nonNegIntSchema,
  idempotent: z.boolean(),
  degraded: z.boolean(),
}

const apiKeySecretWriteResponseWireSchema = z.object({
  ...apiKeyWriteEnvelopeMetaShape,
  key: z.string().nullable().optional(),
  item: apiKeyPublicItemForWriteWireSchema.nullable().optional(),
  items: z.array(apiKeyPublicItemForWriteWireSchema),
})

export function parseApiKeySecretWriteResponse(
  raw: unknown,
): ApiKeyMutationResult {
  const parsed = apiKeySecretWriteResponseWireSchema.parse(raw)
  const rawKey =
    typeof parsed.key === 'string' && parsed.key.trim().length > 0
      ? parsed.key.trim()
      : null
  return {
    item: parsed.item ? projectApiKeyPublicItem(parsed.item) : null,
    items: parsed.items.map(projectApiKeyPublicItem),
    key: rawKey,
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const apiKeyUpdateResponseWireSchema = z.object({
  ...apiKeyWriteEnvelopeMetaShape,
  item: apiKeyPublicItemForWriteWireSchema.nullable().optional(),
  items: z.array(apiKeyPublicItemForWriteWireSchema),
})

export function parseApiKeyUpdateResponse(raw: unknown): ApiKeyMutationResult {
  const parsed = apiKeyUpdateResponseWireSchema.parse(raw)
  return {
    item: parsed.item ? projectApiKeyPublicItem(parsed.item) : null,
    items: parsed.items.map(projectApiKeyPublicItem),
    key: null,
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const apiKeyDeleteResponseWireSchema = z.object({
  ...apiKeyWriteEnvelopeMetaShape,
  deleted: nonEmptyTrimmedStringSchema,
  items: z.array(apiKeyPublicItemForWriteWireSchema),
})

export function parseApiKeyDeleteResponse(raw: unknown): ApiKeyDeleteResult {
  const parsed = apiKeyDeleteResponseWireSchema.parse(raw)
  return {
    deleted: parsed.deleted.trim(),
    items: parsed.items.map(projectApiKeyPublicItem),
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

// ---------------------------------------------------------------------------
// 12. F3 代理池与共享设置代理切片严格 Zod 校验与白名单投影（/api/proxy* & /api/settings）
// ---------------------------------------------------------------------------

export const DEFAULT_PROXY_NODE_IMAGE_CONCURRENCY = 30
export const MAX_PROXY_NODE_IMAGE_CONCURRENCY = 10_000
export const MAX_PROXY_ROTATION_MINUTES = 1_440

const proxyEgressModeSchema = z.enum(['direct', 'single_proxy'])
const proxyClearanceModeSchema = z.enum(['none', 'manual', 'flaresolverr'])
const settingsApplyModeSchema = z.enum([
  'hot',
  'restart_required',
  'rolled_back',
  'degraded',
])

function normalizeProxyGroupStrategy(raw: unknown): ProxyGroupStrategy {
  const token = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
  if (token === 'round_robin') return 'round_robin'
  if (token === 'time_window') return 'time_window'
  return 'request_random'
}

function clampProxyRotationMinutes(raw: unknown): number {
  const num = parseFiniteNumber(raw)
  if (num === null || num < 0) return 0
  if (num > MAX_PROXY_ROTATION_MINUTES) return MAX_PROXY_ROTATION_MINUTES
  return num
}

function clampProxyNodeConcurrency(raw: number): number {
  const truncated = Math.trunc(raw)
  if (truncated < 0) return 0
  if (truncated > MAX_PROXY_NODE_IMAGE_CONCURRENCY) {
    return MAX_PROXY_NODE_IMAGE_CONCURRENCY
  }
  return truncated
}

function resolveProxyNodeConcurrency(node: {
  image_concurrency_limit?: number | null
  image_concurrency?: number | null
  max_image_concurrency?: number | null
}): number {
  // 严格按 Go internal/proxy/config.go 兼容优先级读取：
  // image_concurrency_limit -> image_concurrency -> max_image_concurrency；
  // 保留 0 为不限并发，仅在三者全部缺失时回退历史默认 30。
  for (const candidate of [
    node.image_concurrency_limit,
    node.image_concurrency,
    node.max_image_concurrency,
  ]) {
    if (candidate !== undefined && candidate !== null) {
      return clampProxyNodeConcurrency(candidate)
    }
  }
  return DEFAULT_PROXY_NODE_IMAGE_CONCURRENCY
}

function normalizeOptionalProxyTimestamp(raw: unknown): string | null {
  if (typeof raw !== 'string') return null
  const trimmed = raw.trim()
  if (!trimmed) return null
  // Go 零值 time.Time（0001-01-01T00:00:00Z）按 null 处理
  if (trimmed.startsWith('0001-01-01')) return null
  const parsedMs = Date.parse(trimmed)
  if (Number.isNaN(parsedMs)) return null
  const dt = new Date(parsedMs)
  if (dt.getUTCFullYear() <= 1) return null
  return dt.toISOString()
}

const optionalFiniteNumberSchema = z.number().finite().nullable().optional()

const proxyGroupNodeEditWireSchema = z.object({
  id: nonEmptyTrimmedStringSchema,
  name: z.string().optional(),
  url: z.string().optional(),
  enabled: z.boolean().optional(),
  image_concurrency_limit: optionalFiniteNumberSchema,
  image_concurrency: optionalFiniteNumberSchema,
  max_image_concurrency: optionalFiniteNumberSchema,
  notes: z.string().optional(),
})

const proxyGroupEditWireSchema = z.object({
  id: nonEmptyTrimmedStringSchema,
  name: z.string().optional(),
  strategy: z.string().optional(),
  rotation_interval_minutes: z.number().finite().min(0).optional(),
  enabled: z.boolean().optional(),
  notes: z.string().optional(),
  nodes: z.array(proxyGroupNodeEditWireSchema),
})

const proxyProfileEditWireSchema = z.object({
  id: nonEmptyTrimmedStringSchema,
  name: z.string().optional(),
  proxy: z.string().optional(),
  no_proxy: z.string().optional(),
  enabled: z.boolean().optional(),
  notes: z.string().optional(),
})

function projectProxyNodeEditItem(
  node: z.infer<typeof proxyGroupNodeEditWireSchema>,
): ProxyNodeRecord {
  const id = node.id.trim()
  const name = asOptionalTrimmedString(node.name) ?? id
  return {
    id,
    name: sanitizeSafeOptionalText(name) ?? id,
    url: sanitizeDisplayProxy(node.url) ?? '',
    enabled: node.enabled ?? true,
    imageConcurrencyLimit: resolveProxyNodeConcurrency(node),
    notes: sanitizeSafeOptionalText(node.notes) ?? '',
  }
}

function projectProxyGroupEditItem(
  group: z.infer<typeof proxyGroupEditWireSchema>,
): ProxyGroupRecord {
  const id = group.id.trim()
  const name = asOptionalTrimmedString(group.name) ?? id
  return {
    id,
    name: sanitizeSafeOptionalText(name) ?? id,
    strategy: normalizeProxyGroupStrategy(group.strategy),
    rotationIntervalMinutes: clampProxyRotationMinutes(
      group.rotation_interval_minutes,
    ),
    enabled: group.enabled ?? true,
    notes: sanitizeSafeOptionalText(group.notes) ?? '',
    nodes: group.nodes.map(projectProxyNodeEditItem),
  }
}

function projectProxyProfileEditItem(
  profile: z.infer<typeof proxyProfileEditWireSchema>,
): ProxyProfileRecord {
  const id = profile.id.trim()
  const name = asOptionalTrimmedString(profile.name) ?? id
  return {
    id,
    name: sanitizeSafeOptionalText(name) ?? id,
    proxy: sanitizeDisplayProxy(profile.proxy) ?? '',
    noProxy: sanitizeSafeOptionalText(profile.no_proxy) ?? '',
    enabled: profile.enabled ?? true,
    notes: sanitizeSafeOptionalText(profile.notes) ?? '',
  }
}

const proxyGroupsListResponseWireSchema = z.object({
  groups: z.array(proxyGroupEditWireSchema),
  generation: nonNegIntSchema.optional(),
})

export function parseProxyGroupsListResponse(
  raw: unknown,
): ProxyGroupsListSnapshot {
  const parsed = proxyGroupsListResponseWireSchema.parse(raw)
  return {
    groups: parsed.groups.map(projectProxyGroupEditItem),
    generation:
      parsed.generation !== undefined && isValidGeneration(parsed.generation)
        ? parsed.generation
        : null,
  }
}

const proxyProfilesListResponseWireSchema = z.object({
  profiles: z.array(proxyProfileEditWireSchema),
  generation: nonNegIntSchema.optional(),
})

export function parseProxyProfilesListResponse(
  raw: unknown,
): ProxyProfilesListSnapshot {
  const parsed = proxyProfilesListResponseWireSchema.parse(raw)
  return {
    profiles: parsed.profiles.map(projectProxyProfileEditItem),
    generation:
      parsed.generation !== undefined && isValidGeneration(parsed.generation)
        ? parsed.generation
        : null,
  }
}

const proxyWriteMetaWireShape = {
  generation: nonNegIntSchema,
  previous_generation: nonNegIntSchema,
  idempotent: z.boolean(),
  degraded: z.boolean(),
}

const proxyGroupUpsertResponseWireSchema = z.object({
  ...proxyWriteMetaWireShape,
  group: proxyGroupEditWireSchema.optional(),
  groups: z.array(proxyGroupEditWireSchema),
  profiles: z.array(proxyProfileEditWireSchema),
})

export function parseProxyGroupUpsertResponse(
  raw: unknown,
): ProxyGroupSaveResult {
  const parsed = proxyGroupUpsertResponseWireSchema.parse(raw)
  return {
    group: parsed.group ? projectProxyGroupEditItem(parsed.group) : null,
    groups: parsed.groups.map(projectProxyGroupEditItem),
    profiles: parsed.profiles.map(projectProxyProfileEditItem),
    generation: parsed.generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const proxyProfileUpsertResponseWireSchema = z.object({
  ...proxyWriteMetaWireShape,
  profile: proxyProfileEditWireSchema.optional(),
  profiles: z.array(proxyProfileEditWireSchema),
  groups: z.array(proxyGroupEditWireSchema),
})

export function parseProxyProfileUpsertResponse(
  raw: unknown,
): ProxyProfileSaveResult {
  const parsed = proxyProfileUpsertResponseWireSchema.parse(raw)
  return {
    profile: parsed.profile
      ? projectProxyProfileEditItem(parsed.profile)
      : null,
    profiles: parsed.profiles.map(projectProxyProfileEditItem),
    groups: parsed.groups.map(projectProxyGroupEditItem),
    generation: parsed.generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const proxyDeleteResponseWireSchema = z.object({
  ...proxyWriteMetaWireShape,
  deleted: nonEmptyTrimmedStringSchema,
  groups: z.array(proxyGroupEditWireSchema),
  profiles: z.array(proxyProfileEditWireSchema),
})

export function parseProxyGroupDeleteResponse(
  raw: unknown,
): ProxyGroupDeleteResult {
  const parsed = proxyDeleteResponseWireSchema.parse(raw)
  return {
    deleted: parsed.deleted.trim(),
    groups: parsed.groups.map(projectProxyGroupEditItem),
    profiles: parsed.profiles.map(projectProxyProfileEditItem),
    generation: parsed.generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

export function parseProxyProfileDeleteResponse(
  raw: unknown,
): ProxyProfileDeleteResult {
  const parsed = proxyDeleteResponseWireSchema.parse(raw)
  return {
    deleted: parsed.deleted.trim(),
    profiles: parsed.profiles.map(projectProxyProfileEditItem),
    groups: parsed.groups.map(projectProxyGroupEditItem),
    generation: parsed.generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const proxyPublicClearanceWireSchema = z.object({
  enabled: z.boolean(),
  mode: proxyClearanceModeSchema,
  has_cf_clearance: z.boolean(),
  has_cf_cookies: z.boolean(),
  has_flaresolverr_url: z.boolean(),
  has_user_agent: z.boolean(),
  refresh_interval: nonNegIntSchema,
  timeout_sec: nonNegIntSchema,
})

const proxyPublicRuntimeSettingsWireSchema = z.object({
  enabled: z.boolean(),
  egress_mode: proxyEgressModeSchema,
  has_proxy: z.boolean(),
  masked_proxy_url: z.string(),
  has_resource_proxy: z.boolean(),
  masked_resource_proxy_url: z.string(),
  skip_ssl_verify: z.boolean(),
  reset_session_status_codes: z.array(nonNegIntSchema),
  clearance: proxyPublicClearanceWireSchema,
})

const proxyPublicNodeWireSchema = z.object({
  id: nonEmptyTrimmedStringSchema,
  name: z.string(),
  enabled: z.boolean(),
  has_url: z.boolean(),
  masked_url: z.string(),
  image_concurrency_limit: nonNegIntSchema,
  last_latency_ms: nonNegIntSchema.optional(),
  fail_count: nonNegIntSchema.optional(),
  last_error: z.string().optional(),
  last_checked_at: z.string().optional(),
  last_error_at: z.string().optional(),
  cooldown_until: z.string().optional(),
})

const proxyPublicGroupWireSchema = z.object({
  id: nonEmptyTrimmedStringSchema,
  name: z.string(),
  enabled: z.boolean(),
  strategy: z.string(),
  rotation_interval_minutes: z.number().finite().min(0),
  notes: z.string().optional(),
  nodes: z.array(proxyPublicNodeWireSchema),
})

const proxyPublicNamedProfileWireSchema = z.object({
  id: nonEmptyTrimmedStringSchema,
  name: z.string(),
  enabled: z.boolean(),
  has_proxy: z.boolean(),
  masked_url: z.string(),
  notes: z.string().optional(),
})

const proxyPublicAccountGroupWireSchema = z.object({
  id: nonEmptyTrimmedStringSchema,
  enabled: z.boolean(),
  has_proxy: z.boolean(),
  masked_proxy: z.string(),
  proxy_group_id: z.string().optional(),
})

const proxyRegistrySnapshotWireSchema = z.object({
  default_ref: z.string(),
  fallback_ref: z.string(),
  groups: z.array(proxyPublicGroupWireSchema),
  named_profiles: z.array(proxyPublicNamedProfileWireSchema),
  account_groups: z.array(proxyPublicAccountGroupWireSchema),
  runtime: proxyPublicRuntimeSettingsWireSchema,
})

function projectProxyPublicClearance(
  raw: z.infer<typeof proxyPublicClearanceWireSchema>,
): ProxyPublicClearanceSettings {
  return {
    enabled: raw.enabled,
    mode: raw.mode,
    hasCfClearance: raw.has_cf_clearance,
    hasCfCookies: raw.has_cf_cookies,
    hasFlaresolverrUrl: raw.has_flaresolverr_url,
    hasUserAgent: raw.has_user_agent,
    refreshInterval: raw.refresh_interval,
    timeoutSec: raw.timeout_sec,
  }
}

function projectProxyPublicRuntimeConfig(
  raw: z.infer<typeof proxyPublicRuntimeSettingsWireSchema>,
): ProxyPublicRuntimeConfig {
  return {
    enabled: raw.enabled,
    egressMode: raw.egress_mode,
    hasProxy: raw.has_proxy,
    maskedProxyUrl: sanitizeDisplayProxy(raw.masked_proxy_url) ?? '',
    hasResourceProxy: raw.has_resource_proxy,
    maskedResourceProxyUrl:
      sanitizeDisplayProxy(raw.masked_resource_proxy_url) ?? '',
    skipSslVerify: raw.skip_ssl_verify,
    resetSessionStatusCodes: [...raw.reset_session_status_codes],
    clearance: projectProxyPublicClearance(raw.clearance),
  }
}

function projectProxyPublicNode(
  node: z.infer<typeof proxyPublicNodeWireSchema>,
): ProxyPublicNodeHealth {
  const id = node.id.trim()
  return {
    id,
    name: sanitizeSafeOptionalText(node.name) ?? id,
    enabled: node.enabled,
    hasUrl: node.has_url,
    maskedUrl: sanitizeDisplayProxy(node.masked_url) ?? '',
    imageConcurrencyLimit: clampProxyNodeConcurrency(
      node.image_concurrency_limit,
    ),
    lastLatencyMs: node.last_latency_ms ?? null,
    failCount: node.fail_count ?? 0,
    lastError: sanitizeSafeErrorText(node.last_error),
    lastCheckedAt: normalizeOptionalProxyTimestamp(node.last_checked_at),
    lastErrorAt: normalizeOptionalProxyTimestamp(node.last_error_at),
    cooldownUntil: normalizeOptionalProxyTimestamp(node.cooldown_until),
  }
}

function projectProxyPublicGroup(
  group: z.infer<typeof proxyPublicGroupWireSchema>,
): ProxyPublicGroupView {
  const id = group.id.trim()
  return {
    id,
    name: sanitizeSafeOptionalText(group.name) ?? id,
    enabled: group.enabled,
    strategy: normalizeProxyGroupStrategy(group.strategy),
    rotationIntervalMinutes: clampProxyRotationMinutes(
      group.rotation_interval_minutes,
    ),
    notes: sanitizeSafeOptionalText(group.notes) ?? '',
    nodes: group.nodes.map(projectProxyPublicNode),
  }
}

function projectProxyPublicNamedProfile(
  profile: z.infer<typeof proxyPublicNamedProfileWireSchema>,
): ProxyPublicNamedProfileView {
  const id = profile.id.trim()
  return {
    id,
    name: sanitizeSafeOptionalText(profile.name) ?? id,
    enabled: profile.enabled,
    hasProxy: profile.has_proxy,
    maskedUrl: sanitizeDisplayProxy(profile.masked_url) ?? '',
    notes: sanitizeSafeOptionalText(profile.notes) ?? '',
  }
}

function projectProxyPublicAccountGroup(
  group: z.infer<typeof proxyPublicAccountGroupWireSchema>,
): ProxyPublicAccountGroupView {
  const id = group.id.trim()
  return {
    id,
    enabled: group.enabled,
    hasProxy: group.has_proxy,
    maskedProxy: sanitizeDisplayProxy(group.masked_proxy) ?? '',
    proxyGroupId: (group.proxy_group_id ?? '').trim(),
  }
}

export function parseProxyAggregateResponse(
  raw: unknown,
): ProxyAggregateSnapshot {
  const parsed = proxyRegistrySnapshotWireSchema.parse(raw)
  const defaultRef = sanitizeDisplayProxy(parsed.default_ref) ?? ''
  const fallbackRef = sanitizeDisplayProxy(parsed.fallback_ref) ?? ''
  return {
    defaultRef,
    fallbackRef,
    hasDefaultProxy: defaultRef.length > 0,
    hasFallbackProxy: fallbackRef.length > 0,
    groups: parsed.groups.map(projectProxyPublicGroup),
    namedProfiles: parsed.named_profiles.map(projectProxyPublicNamedProfile),
    accountGroups: parsed.account_groups.map(projectProxyPublicAccountGroup),
    runtime: projectProxyPublicRuntimeConfig(parsed.runtime),
  }
}

const proxyPublicRuntimeStatusWireSchema = z.object({
  enabled: z.boolean(),
  egress_mode: z.string(),
  egress_key: z.string(),
  egress_label: z.string(),
  proxy_source: z.string(),
  has_proxy: z.boolean(),
  image_concurrency_limit: nonNegIntSchema,
  skip_ssl_verify: z.boolean(),
  clearance_enabled: z.boolean(),
  clearance_mode: proxyClearanceModeSchema,
  has_clearance_bundle: z.boolean(),
  cached_clearance_hosts: z.array(z.string()).nullable().optional(),
})

const proxyRuntimeResponseWireSchema = z.object({
  runtime: proxyPublicRuntimeSettingsWireSchema,
  status: proxyPublicRuntimeStatusWireSchema,
})

function projectProxyRuntimeStatus(
  status: z.infer<typeof proxyPublicRuntimeStatusWireSchema>,
): ProxyRuntimeStatusView {
  return {
    enabled: status.enabled,
    egressMode: status.egress_mode.trim(),
    egressKey: sanitizeSafeErrorText(status.egress_key) ?? '',
    egressLabel: sanitizeSafeErrorText(status.egress_label) ?? '',
    proxySource: sanitizeSafeErrorText(status.proxy_source) ?? '',
    hasProxy: status.has_proxy,
    imageConcurrencyLimit: clampProxyNodeConcurrency(
      status.image_concurrency_limit,
    ),
    skipSslVerify: status.skip_ssl_verify,
    clearanceEnabled: status.clearance_enabled,
    clearanceMode: status.clearance_mode,
    hasClearanceBundle: status.has_clearance_bundle,
    cachedClearanceHosts: (status.cached_clearance_hosts ?? [])
      .map((host) => sanitizeSafeOptionalText(host))
      .filter((host): host is string => Boolean(host)),
  }
}

export function parseProxyRuntimeResponse(raw: unknown): ProxyRuntimeSnapshot {
  const parsed = proxyRuntimeResponseWireSchema.parse(raw)
  return {
    runtime: projectProxyPublicRuntimeConfig(parsed.runtime),
    status: projectProxyRuntimeStatus(parsed.status),
  }
}

// 仅白名单投影 /api/settings 的 F3 代理切片，严格丢弃所有 F5 非代理字段与敏感凭据
const settingsBasicProxyWireSchema = z.object({
  proxy: z.string().optional(),
  has_proxy: z.boolean().optional(),
})

const settingsRuntimeClearanceWireSchema = z.object({
  enabled: z.boolean().optional(),
  mode: z.string().optional(),
  has_cf_clearance: z.boolean().optional(),
  has_cf_cookies: z.boolean().optional(),
  refresh_interval: nonNegIntSchema.optional(),
  timeout_sec: nonNegIntSchema.optional(),
  warm_up_on_start: z.boolean().optional(),
})

const settingsProxyRuntimeWireSchema = z.object({
  enabled: z.boolean().optional(),
  egress_mode: z.string().optional(),
  has_proxy: z.boolean().optional(),
  proxy_url: z.string().optional(),
  has_resource_proxy: z.boolean().optional(),
  resource_proxy_url: z.string().optional(),
  skip_ssl_verify: z.boolean().optional(),
  reset_session_status_codes: z.array(nonNegIntSchema).nullable().optional(),
  clearance: settingsRuntimeClearanceWireSchema.nullable().optional(),
})

const settingsProxyConfigSliceWireSchema = z.object({
  proxy: z.string().optional(),
  fallback_proxy: z.string().optional(),
  has_proxy: z.boolean().optional(),
  has_fallback_proxy: z.boolean().optional(),
  basic: settingsBasicProxyWireSchema.nullable().optional(),
  proxy_runtime: settingsProxyRuntimeWireSchema.nullable().optional(),
})

function normalizeProxyEgressMode(raw: unknown): ProxyEgressMode {
  return typeof raw === 'string' && raw.trim().toLowerCase() === 'single_proxy'
    ? 'single_proxy'
    : 'direct'
}

function normalizeProxyClearanceMode(raw: unknown): ProxyClearanceMode {
  const token = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
  if (token === 'manual') return 'manual'
  if (token === 'flaresolverr') return 'flaresolverr'
  return 'none'
}

function projectSettingsProxyRuntimeSlice(
  rawRuntime: z.infer<typeof settingsProxyRuntimeWireSchema> | null | undefined,
): ProxySettingsRuntimeSlice | null {
  if (!rawRuntime) return null
  const clearance: ProxySettingsRuntimeClearanceSlice | null =
    rawRuntime.clearance
      ? {
          enabled: rawRuntime.clearance.enabled ?? false,
          mode: normalizeProxyClearanceMode(rawRuntime.clearance.mode),
          hasCfClearance: rawRuntime.clearance.has_cf_clearance ?? false,
          hasCfCookies: rawRuntime.clearance.has_cf_cookies ?? false,
          refreshInterval: rawRuntime.clearance.refresh_interval ?? null,
          timeoutSec: rawRuntime.clearance.timeout_sec ?? null,
          warmUpOnStart: rawRuntime.clearance.warm_up_on_start ?? false,
        }
      : null

  const proxyUrl = sanitizeDisplayProxy(rawRuntime.proxy_url) ?? ''
  const resourceProxyUrl =
    sanitizeDisplayProxy(rawRuntime.resource_proxy_url) ?? ''

  return {
    enabled: rawRuntime.enabled ?? false,
    egressMode: normalizeProxyEgressMode(rawRuntime.egress_mode),
    hasProxy: rawRuntime.has_proxy ?? proxyUrl.length > 0,
    proxyUrl,
    hasResourceProxy:
      rawRuntime.has_resource_proxy ?? resourceProxyUrl.length > 0,
    resourceProxyUrl,
    skipSslVerify: rawRuntime.skip_ssl_verify ?? false,
    resetSessionStatusCodes: rawRuntime.reset_session_status_codes
      ? [...rawRuntime.reset_session_status_codes]
      : [],
    clearance,
  }
}

function projectProxySettingsConfigSlice(
  configRaw: z.infer<typeof settingsProxyConfigSliceWireSchema>,
): Omit<ProxySettingsSnapshot, 'generation'> {
  const proxy = sanitizeDisplayProxy(configRaw.proxy) ?? ''
  const fallbackProxy = sanitizeDisplayProxy(configRaw.fallback_proxy) ?? ''
  const legacyBasicProxy = sanitizeDisplayProxy(configRaw.basic?.proxy) ?? ''
  return {
    proxy,
    fallbackProxy,
    hasProxy: configRaw.has_proxy ?? proxy.length > 0,
    hasFallbackProxy: configRaw.has_fallback_proxy ?? fallbackProxy.length > 0,
    legacyBasicProxy,
    proxyRuntime: projectSettingsProxyRuntimeSlice(configRaw.proxy_runtime),
  }
}

const proxySettingsGetResponseWireSchema = z.object({
  config: settingsProxyConfigSliceWireSchema,
  generation: nonNegIntSchema.optional(),
})

export function parseProxySettingsResponse(
  raw: unknown,
): ProxySettingsSnapshot {
  const parsed = proxySettingsGetResponseWireSchema.parse(raw)
  return {
    ...projectProxySettingsConfigSlice(parsed.config),
    generation:
      parsed.generation !== undefined && isValidGeneration(parsed.generation)
        ? parsed.generation
        : null,
  }
}

const proxySettingsUpdateResponseWireSchema = z.object({
  config: settingsProxyConfigSliceWireSchema,
  generation: nonNegIntSchema,
  previous_generation: nonNegIntSchema,
  apply_mode: settingsApplyModeSchema,
  idempotent: z.boolean(),
  degraded: z.boolean(),
})

export function parseProxySettingsUpdateResponse(
  raw: unknown,
): ProxySettingsUpdateResult {
  const parsed = proxySettingsUpdateResponseWireSchema.parse(raw)
  return {
    ...projectProxySettingsConfigSlice(parsed.config),
    generation: parsed.generation,
    previousGeneration: parsed.previous_generation,
    applyMode: parsed.apply_mode as SettingsApplyMode,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

import { z } from 'zod'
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

const nonNegIntSchema = z.number().int().min(0)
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
    byChannel[key] = entry
  }

  return {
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
  effectiveStatus: AccountEffectiveStatus
  reasonCode: AccountReasonCode
  statusSummary: string
  statusReason: string
  enabled: boolean
  groupId: string | null
  groupName: string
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
): ProjectedAccountQuota {
  const isCredits = channel === 'vivify' || channel === 'igly'
  const meter: 'quota' | 'credits' = isCredits ? 'credits' : 'quota'
  const unit: 'images_per_day' | 'credits' = isCredits ? 'credits' : 'images_per_day'
  const imageQuotaUnknown = item.image_quota_unknown === true

  const hasRemoteCheck =
    normalizeTimestampValue(item.last_remote_checked_at) !== null ||
    (parseFiniteNumber(item.last_remote_checked_ms) ?? 0) > 0 ||
    asOptionalTrimmedString(item.last_probe_result)?.toLowerCase() === 'exhausted'

  const rawQuota = parseFiniteNumber(item.quota)

  if (isCredits) {
    if (imageQuotaUnknown) {
      return { meter, kind: 'unknown', unit, label: '未知' }
    }
    const explicitCredits = extractExplicitCredits(item)
    if (explicitCredits !== null) {
      return {
        meter,
        kind: 'numeric',
        unit,
        remaining: explicitCredits,
        label: `${explicitCredits} 积分`,
      }
    }
    if (rawQuota !== null) {
      const truncated = Math.trunc(rawQuota)
      if (truncated > 0) {
        return {
          meter,
          kind: 'numeric',
          unit,
          remaining: truncated,
          label: `${truncated} 积分`,
        }
      }
      if (truncated === 0 && hasRemoteCheck) {
        return {
          meter,
          kind: 'numeric',
          unit,
          remaining: 0,
          label: '0 积分',
        }
      }
    }
    return { meter, kind: 'unknown', unit, label: '未知' }
  }

  // ChatGPT quota 渠道
  if (rawQuota !== null && rawQuota < 0 && !imageQuotaUnknown) {
    return { meter, kind: 'unlimited', unit, label: '不限' }
  }
  if (imageQuotaUnknown) {
    return { meter, kind: 'unknown', unit, label: '未知' }
  }
  if (rawQuota !== null) {
    const truncated = Math.trunc(rawQuota)
    if (truncated > 0) {
      return {
        meter,
        kind: 'numeric',
        unit,
        remaining: truncated,
        label: `${truncated} 张`,
      }
    }
    if (truncated === 0 && hasRemoteCheck) {
      return {
        meter,
        kind: 'numeric',
        unit,
        remaining: 0,
        label: '0 张',
      }
    }
  }
  return { meter, kind: 'unknown', unit, label: '未知' }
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

  // 严格白名单构造全新扁平对象：四类凭据、代理、原始错误正文与所有未列明/嵌套字段一律丢弃
  return {
    id: rawId,
    identifier: resolveDisplayIdentifier(item, rawId),
    channel,
    routeLine,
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
    quota: resolveProjectedQuota(item, channel),
    dailyImageCount,
    imageCooldownUntil,
    uploadCooldownUntil,
    verificationRequired:
      item.verification_required === true ||
      reasonCode === 'account_verification_required',
    lastCheckedAt,
    lastUsedAt,
  }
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
}

const errorDetailObjectWireSchema = z.object({
  error: z.string().optional(),
  message: z.string().optional(),
  code: z.string().optional(),
  reason: z.string().optional(),
  domain: z.string().optional(),
  retry_after_secs: z.number().finite().min(0).optional(),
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

  const envelope = errorEnvelopeWireSchema.safeParse(rawBody)
  if (envelope.success && typeof envelope.data.detail === 'object') {
    const rawCode = envelope.data.detail.code?.trim().toLowerCase()
    if (rawCode && SAFE_ERROR_CODE_RE.test(rawCode)) {
      extractedCode = rawCode
    }
    bodyRetryAfter = envelope.data.detail.retry_after_secs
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
  }
}

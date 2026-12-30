import {
  ConsoleServiceError,
  type AccountBatchUpdateInput,
  type AccountBatchUpdateResult,
  type AccountClearCooldownResult,
  type AccountCreateBatchInput,
  type AccountCreateBatchResult,
  type AccountCreateItemInput,
  type AccountDeleteInput,
  type AccountDeleteResult,
  type AccountGroupBindInput,
  type AccountGroupBindResult,
  type AccountGroupDeleteResult,
  type AccountGroupOption,
  type AccountGroupsCatalog,
  type AccountGroupSaveInput,
  type AccountGroupSaveResult,
  type AccountListQuery,
  type AccountListResult,
  type AccountPoolSummary,
  type AccountProbeInput,
  type AccountProbeResult,
  type AccountQuota,
  type AccountRecord,
  type AccountRefreshInput,
  type AccountRefreshResult,
  type AccountUpdateInput,
  type AccountUpdateResult,
  type AccountUsageSnapshot,
  type AccountWriteMeta,
  type ChannelBalanceRollup,
  type ChannelCatalogEntry,
  type ChannelCatalogSnapshot,
  type ChannelHealthStatus,
  type ChannelOverviewItem,
  type ChartRange,
  type ConsoleDataSource,
  type ConsoleTaskCancelResult,
  type ConsoleTaskSnapshot,
  type ModelShareItem,
  type MonitorCallRecord,
  type MonitorRealtimeQuery,
  type MonitorRealtimeSnapshot,
  type OpaqueAccountIdsQuery,
  type OpaqueAccountIdsResult,
  type OverviewCallsSnapshot,
  type OverviewPoolSnapshot,
  type OverviewStatsRange,
  type OverviewStatsSnapshot,
  type RevealedAccountCredentials,
} from '@/contracts/console'
import { parseAccountsPageSize } from '@/lib/preferences'
import type { AccountChannel, AccountChannelFilter } from '@/lib/routes'
import type { RealAuthRuntime } from './authService'
import { createAbortError } from './http'
import {
  RETAINED_CHANNELS,
  looksLikeCredentialString,
  parseAccountBatchUpdateResponse,
  parseAccountClearCooldownResponse,
  parseAccountCreateResponse,
  parseAccountDeleteResponse,
  parseAccountGroupBindResponse,
  parseAccountGroupDeleteResponse,
  parseAccountGroupsCatalogResponse,
  parseAccountGroupsResponse,
  parseAccountGroupUpsertResponse,
  parseAccountPoolSummaryResponse,
  parseAccountProbeResponse,
  parseAccountRefreshResponse,
  parseAccountUpdateResponse,
  parseChannelUsageResponse,
  parseChannelsResponse,
  parseLogsOverviewResponse,
  parseMonitorRealtimeDetailResponse,
  parseMonitorRealtimeResponse,
  parseOpaqueAccountIdsResponse,
  parseOverviewStatsResponse,
  parseTaskCancelResponse,
  parseTaskSnapshotResponse,
  parseTasksListResponse,
  projectAccountsListResponse,
  type ChannelAccountSummaryDto,
  type ProjectedAdminAccount,
} from './schemas'

const UTC_PLUS_8_OFFSET_MS = 8 * 60 * 60 * 1000
const DAY_MS = 86_400_000
const MAX_OVERVIEW_STATS_DAYS = 365
const ISO_DAY_RE = /^\d{4}-\d{2}-\d{2}$/
const MAX_REVEAL_FALLBACK_PAGES = 50
const REVEAL_FALLBACK_PAGE_SIZE = 500

export const UNGROUPED_ACCOUNT_GROUP_ID = '__ungrouped__'

export const OVERVIEW_TREND_UNAVAILABLE_REASON =
  '当前接口返回所选自然日汇总与模型分布；按小时/日与分渠道趋势聚合请使用派生统计接口。'

const ACCOUNT_READ_ONLY_NOTICE =
  '当前仅展示经白名单脱敏后的状态与冷却信息，凭据原文默认隐藏，仅管理员显式操作时按需临时读取。'

const CHANNEL_DISPLAY_META: Readonly<
  Record<string, { label: string; routesLabel: string }>
> = {
  chatgpt: {
    label: 'ChatGPT',
    routesLabel: 'Web / Codex',
  },
  vivify: {
    label: 'Vivify',
    routesLabel: 'Vivify',
  },
  igly: {
    label: 'igly',
    routesLabel: 'igly',
  },
}

export interface ResolvedNaturalDayRange {
  startDate: string
  endDate: string
  chartRangeLabel: string
  chartWindowDescription: string
  effectiveRange: ChartRange
}

export interface ResolvedOverviewStatsRange {
  query:
    | { range: '24h' }
    | { start_date: string; end_date: string }
  chartRangeLabel: string
  chartWindowDescription: string
  effectiveRange: OverviewStatsRange
}

export interface RealDataSourceOptions {
  /** 可选时钟注入（毫秒时间戳），供单测固定 UTC+8 跨日/跨月边界 */
  nowMs?: () => number
}

function isValidIsoDay(day: string): boolean {
  if (!ISO_DAY_RE.test(day)) return false
  const parsed = Date.parse(`${day}T00:00:00Z`)
  if (Number.isNaN(parsed)) return false
  return new Date(parsed).toISOString().slice(0, 10) === day
}

function shiftIsoDay(day: string, deltaDays: number): string {
  const baseMs = Date.parse(`${day}T00:00:00Z`)
  return new Date(baseMs + deltaDays * DAY_MS).toISOString().slice(0, 10)
}

function countInclusiveIsoDays(startDate: string, endDate: string): number {
  return (
    Math.round(
      (Date.parse(`${endDate}T00:00:00Z`) -
        Date.parse(`${startDate}T00:00:00Z`)) /
        DAY_MS,
    ) + 1
  )
}

/**
 * 固定按 UTC+8（Asia/Shanghai，与后端日志 date_str 默认时区一致）计算当前自然日 YYYY-MM-DD。
 * 结果不依赖运行环境本地时区。
 */
export function getTodayUtc8(nowMs: number = Date.now()): string {
  const shifted = new Date(nowMs + UTC_PLUS_8_OFFSET_MS)
  const year = shifted.getUTCFullYear()
  const month = String(shifted.getUTCMonth() + 1).padStart(2, '0')
  const day = String(shifted.getUTCDate()).padStart(2, '0')
  return `${year}-${month}-${day}`
}

/**
 * 将 F1 ChartRange 解析为固定 UTC+8 的双端包含自然日区间：
 * - '7d'：含今日在内的最近 7 个自然日（today-6 ~ today）；
 * - '{ start, end }'：严格校验合法 ISO 日期且 start <= end；
 * - '24h'：F1 日志接口安全回退至今日自然日（绝不谎称为近 24 小时滚动聚合）。
 */
export function resolveNaturalDayRange(
  chartRange: ChartRange,
  todayUtc8: string = getTodayUtc8(),
): ResolvedNaturalDayRange {
  if (!isValidIsoDay(todayUtc8)) {
    throw new ConsoleServiceError({
      kind: 'validation',
      code: 'invalid_reference_date',
      message: '统计基准自然日格式无效。',
    })
  }

  if (chartRange === '7d') {
    const startDate = shiftIsoDay(todayUtc8, -6)
    const endDate = todayUtc8
    return {
      startDate,
      endDate,
      chartRangeLabel: '近 7 日',
      chartWindowDescription: `${startDate} – ${endDate}（UTC+8 自然日，共 7 天，含首尾当日）`,
      effectiveRange: '7d',
    }
  }

  if (chartRange === '24h') {
    return {
      startDate: todayUtc8,
      endDate: todayUtc8,
      chartRangeLabel: '今日',
      chartWindowDescription: `${todayUtc8}（UTC+8 今日自然日）`,
      effectiveRange: { start: todayUtc8, end: todayUtc8 },
    }
  }

  const startDate = chartRange.start.trim()
  const endDate = chartRange.end.trim()
  if (!isValidIsoDay(startDate) || !isValidIsoDay(endDate) || startDate > endDate) {
    throw new ConsoleServiceError({
      kind: 'validation',
      code: 'invalid_date_range',
      message: '日期范围无效，请选择合法的起止自然日且开始日期不能晚于结束日期。',
    })
  }

  const dayCount = countInclusiveIsoDays(startDate, endDate)

  if (startDate === endDate) {
    const isToday = startDate === todayUtc8
    return {
      startDate,
      endDate,
      chartRangeLabel: isToday ? '今日' : startDate,
      chartWindowDescription: isToday
        ? `${startDate}（UTC+8 今日自然日）`
        : `${startDate}（UTC+8 自然日，共 1 天）`,
      effectiveRange: { start: startDate, end: endDate },
    }
  }

  return {
    startDate,
    endDate,
    chartRangeLabel: `${startDate} – ${endDate}`,
    chartWindowDescription: `${startDate} – ${endDate}（UTC+8 自然日，共 ${dayCount} 天，含首尾当日）`,
    effectiveRange: { start: startDate, end: endDate },
  }
}

/**
 * 将 F2 OverviewStatsRange 解析为 `/api/overview/stats` 严格互斥的查询参数（固定 UTC+8，不依赖浏览器本地时区）：
 * - `'24h'` → `{ range: '24h' }`
 * - `'today'` / `'7d'` / `'30d'` / `'90d'` / `'this_month'` / `{ start, end }`
 *   → `{ start_date, end_date }`（校验合法 ISO 日期、不反序、不含未来日期、双端包含 <= 365 天）
 */
export function resolveOverviewStatsRange(
  chartRange: OverviewStatsRange,
  todayUtc8: string = getTodayUtc8(),
): ResolvedOverviewStatsRange {
  if (!isValidIsoDay(todayUtc8)) {
    throw new ConsoleServiceError({
      kind: 'validation',
      code: 'invalid_reference_date',
      message: '统计基准自然日格式无效。',
    })
  }

  if (chartRange === '24h') {
    return {
      query: { range: '24h' },
      chartRangeLabel: '滚动 24 小时',
      chartWindowDescription: '滚动 24 小时（UTC+8，按统计截止完整分钟对齐）',
      effectiveRange: '24h',
    }
  }

  let startDate: string
  let endDate: string
  let label: string

  if (chartRange === 'today') {
    startDate = todayUtc8
    endDate = todayUtc8
    label = '今日'
  } else if (chartRange === '7d') {
    startDate = shiftIsoDay(todayUtc8, -6)
    endDate = todayUtc8
    label = '近 7 日'
  } else if (chartRange === '30d') {
    startDate = shiftIsoDay(todayUtc8, -29)
    endDate = todayUtc8
    label = '近 30 日'
  } else if (chartRange === '90d') {
    startDate = shiftIsoDay(todayUtc8, -89)
    endDate = todayUtc8
    label = '近 90 日'
  } else if (chartRange === 'this_month') {
    startDate = `${todayUtc8.slice(0, 7)}-01`
    endDate = todayUtc8
    label = '本月'
  } else {
    startDate = chartRange.start.trim()
    endDate = chartRange.end.trim()
    if (!isValidIsoDay(startDate) || !isValidIsoDay(endDate) || startDate > endDate) {
      throw new ConsoleServiceError({
        kind: 'validation',
        code: 'invalid_date_range',
        message: '日期范围无效，请选择合法的起止自然日且开始日期不能晚于结束日期。',
      })
    }
    if (startDate > todayUtc8 || endDate > todayUtc8) {
      throw new ConsoleServiceError({
        kind: 'validation',
        code: 'future_date_not_allowed',
        message: '查询日期不能晚于今日（UTC+8）。',
      })
    }
    const spanDays = countInclusiveIsoDays(startDate, endDate)
    if (spanDays > MAX_OVERVIEW_STATS_DAYS) {
      throw new ConsoleServiceError({
        kind: 'validation',
        code: 'date_range_too_large',
        message: `自定义日期跨度不能超过 ${MAX_OVERVIEW_STATS_DAYS} 个自然日。`,
      })
    }
    label =
      startDate === endDate
        ? startDate === todayUtc8
          ? '今日'
          : startDate
        : `${startDate} – ${endDate}`
  }

  const dayCount = countInclusiveIsoDays(startDate, endDate)
  const chartWindowDescription =
    startDate === endDate
      ? startDate === todayUtc8
        ? `${startDate}（UTC+8 今日自然日，按小时聚合）`
        : `${startDate}（UTC+8 单日，按小时聚合）`
      : `${startDate} – ${endDate}（UTC+8 自然日，共 ${dayCount} 天，含首尾当日）`

  return {
    query: { start_date: startDate, end_date: endDate },
    chartRangeLabel: label,
    chartWindowDescription,
    effectiveRange: chartRange,
  }
}

function resolveChannelHealthStatus(
  counts: AccountPoolSummary,
): ChannelHealthStatus {
  if (counts.total === 0) return 'empty'
  if (counts.disabled === counts.total) return 'disabled'
  if (counts.abnormal > 0) return 'attention'
  if (counts.limited > 0) return 'degraded'
  return 'healthy'
}

function buildChannelBalanceRollup(
  entry: ChannelAccountSummaryDto,
): ChannelBalanceRollup {
  const isQuota = entry.meter === 'quota'
  const unit = isQuota ? 'images_per_day' : 'credits'
  // 严禁跨单位相加：quota 仅读 quotaTotal，credits 仅读 creditsTotal
  const numericTotal = isQuota
    ? entry.quotaTotal !== undefined
      ? entry.quotaTotal
      : null
    : entry.creditsTotal !== undefined
      ? entry.creditsTotal
      : null
  const unlimitedCount = isQuota
    ? entry.unlimitedQuotaCount !== undefined
      ? entry.unlimitedQuotaCount
      : null
    : null
  const unknownCount = entry.unknownQuotaCount
  // 后端提供 zero_quota_count 时精确透传，缺省兼容回退 null，绝不从缺项反推
  const zeroCount =
    entry.zeroQuotaCount !== undefined ? entry.zeroQuotaCount : null

  let formattedSummary: string
  if (entry.total === 0) {
    formattedSummary = '暂无账号'
  } else {
    const unitLabel = isQuota ? '张/日' : '积分'
    const notes: string[] = []
    if (unlimitedCount !== null && unlimitedCount > 0) {
      notes.push(`无限 ${unlimitedCount}`)
    }
    if (unknownCount > 0) {
      notes.push(`未知 ${unknownCount}`)
    }
    if (zeroCount !== null && zeroCount > 0) {
      notes.push(`零额 ${zeroCount}`)
    }
    const suffix = notes.length > 0 ? `（另含 ${notes.join(' · ')}）` : ''
    if (numericTotal !== null) {
      formattedSummary = `${numericTotal.toLocaleString('zh-CN')} ${unitLabel}${suffix}`
    } else if (notes.length > 0) {
      formattedSummary = `未返回数值汇总（${notes.join(' · ')}）`
    } else {
      formattedSummary = '余额未知'
    }
  }

  return {
    unit,
    numericTotal,
    unlimitedCount,
    unknownCount,
    zeroCount,
    formattedSummary,
  }
}

function toChannelOverviewItem(
  entry: ChannelAccountSummaryDto,
): ChannelOverviewItem {
  const meta = CHANNEL_DISPLAY_META[entry.channelId] ?? {
    label: entry.channelId,
    routesLabel: entry.channelId,
  }
  const counts: AccountPoolSummary = {
    total: entry.total,
    normal: entry.byStatus.normal,
    limited: entry.byStatus.limited,
    abnormal: entry.byStatus.abnormal,
    disabled: entry.byStatus.disabled,
  }
  return {
    channel: entry.channelId as AccountChannel,
    label: meta.label,
    routesLabel: meta.routesLabel,
    counts,
    balance: buildChannelBalanceRollup(entry),
    healthStatus: resolveChannelHealthStatus(counts),
  }
}

function toAccountRecord(item: ProjectedAdminAccount): AccountRecord {
  const quota: AccountQuota =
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
        }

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
    quota,
    lastCheckedAt: item.lastCheckedAt,
    lastUsedAt: item.lastUsedAt,
    imageCooldownUntil: item.imageCooldownUntil,
    uploadCooldownUntil: item.uploadCooldownUntil,
    dailyImageCount: item.dailyImageCount,
    verificationRequired: item.verificationRequired,
    readOnlyNotice: ACCOUNT_READ_ONLY_NOTICE,
  }
}

function wrapSchemaError(message: string): ConsoleServiceError {
  return new ConsoleServiceError({
    kind: 'server_error',
    code: 'invalid_response',
    message,
    outcomeUnknown: false,
  })
}

function assertValidOpaqueId(rawId: string, label: string): string {
  const trimmed = rawId.trim()
  if (!trimmed || looksLikeCredentialString(trimmed)) {
    throw new ConsoleServiceError({
      kind: 'validation',
      code: 'invalid_account_id',
      message: `${label}缺少有效的稳定不透明账号 ID。`,
      outcomeUnknown: false,
    })
  }
  return trimmed
}

function validateNonEmptyOpaqueIds(
  ids: readonly string[] | undefined,
  actionLabel: string,
): string[] {
  if (!Array.isArray(ids) || ids.length === 0) {
    throw new ConsoleServiceError({
      kind: 'validation',
      code: 'empty_account_ids',
      message: `未选择任何有效的${actionLabel}目标账号，已中止操作。`,
      outcomeUnknown: false,
    })
  }
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of ids) {
    if (typeof raw !== 'string') continue
    const trimmed = raw.trim()
    if (!trimmed) continue
    if (looksLikeCredentialString(trimmed)) {
      throw new ConsoleServiceError({
        kind: 'validation',
        code: 'invalid_account_id',
        message: `${actionLabel}目标仅允许使用稳定不透明 ID，禁止提交凭据原文。`,
        outcomeUnknown: false,
      })
    }
    if (!seen.has(trimmed)) {
      seen.add(trimmed)
      out.push(trimmed)
    }
  }
  if (out.length === 0) {
    throw new ConsoleServiceError({
      kind: 'validation',
      code: 'empty_account_ids',
      message: `未选择任何有效的${actionLabel}目标账号，已中止操作。`,
      outcomeUnknown: false,
    })
  }
  return out
}

function isMaskedCredentialPlaceholder(value: string): boolean {
  const trimmed = value.trim()
  return (
    trimmed === '[REDACTED]' ||
    trimmed.includes('••••') ||
    trimmed.includes('***') ||
    trimmed.includes('…') ||
    trimmed.endsWith('...')
  )
}

function attachWriteMeta(
  target: Record<string, unknown>,
  meta?: AccountWriteMeta,
): void {
  if (!meta) return
  if (
    meta.expectedGeneration !== undefined &&
    Number.isSafeInteger(meta.expectedGeneration) &&
    meta.expectedGeneration >= 0
  ) {
    target.expected_generation = meta.expectedGeneration
  }
  if (meta.idempotencyKey && meta.idempotencyKey.trim().length > 0) {
    target.idempotency_key = meta.idempotencyKey.trim()
  }
}

function mapCreateItemToWire(
  item: AccountCreateItemInput,
): Record<string, unknown> {
  const wire: Record<string, unknown> = {}
  if (item.accessToken !== undefined) wire.access_token = item.accessToken
  if (item.refreshToken !== undefined) wire.refresh_token = item.refreshToken
  if (item.sessionToken !== undefined) wire.session_token = item.sessionToken
  if (item.cookie !== undefined) wire.cookie = item.cookie
  if (item.sourceType !== undefined) wire.source_type = item.sourceType
  if (item.channelId !== undefined) wire.channel_id = item.channelId
  if (item.accountType !== undefined) wire.type = item.accountType
  if (item.status !== undefined) wire.status = item.status
  if (item.quota !== undefined && item.quota !== null) wire.quota = item.quota
  if (item.groupId !== undefined) wire.group_id = item.groupId
  if (item.proxy !== undefined) wire.proxy = item.proxy
  if (item.email !== undefined) wire.email = item.email
  if (item.userId !== undefined) wire.user_id = item.userId
  if (item.accountId !== undefined) wire.account_id = item.accountId
  if (item.notes !== undefined) wire.notes = item.notes
  return wire
}

function extractRawCredentialString(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined
  const trimmed = value.trim()
  if (!trimmed || trimmed === '[REDACTED]') return undefined
  return trimmed
}

function extractRevealedFromRawPage(
  rawData: unknown,
  targetId: string,
): {
  matched: RevealedAccountCredentials | null
  total: number
  itemCount: number
} {
  if (!rawData || typeof rawData !== 'object' || Array.isArray(rawData)) {
    throw wrapSchemaError('账号凭据读取响应格式异常，请稍后重试。')
  }
  const obj = rawData as Record<string, unknown>
  if (!Array.isArray(obj.items)) {
    throw wrapSchemaError('账号凭据读取响应缺少 items 列表，请稍后重试。')
  }
  const total =
    typeof obj.total === 'number' && Number.isFinite(obj.total) && obj.total >= 0
      ? Math.trunc(obj.total)
      : obj.items.length

  for (const rawItem of obj.items) {
    if (!rawItem || typeof rawItem !== 'object' || Array.isArray(rawItem)) {
      continue
    }
    const record = rawItem as Record<string, unknown>
    const id = typeof record.id === 'string' ? record.id.trim() : ''
    if (id !== targetId) continue

    const accessToken = extractRawCredentialString(record.access_token)
    const refreshToken = extractRawCredentialString(record.refresh_token)
    const sessionToken = extractRawCredentialString(record.session_token)
    const cookie = extractRawCredentialString(record.cookie)

    const credentials: RevealedAccountCredentials = {
      accountId: targetId,
      ...(accessToken !== undefined ? { accessToken } : {}),
      ...(refreshToken !== undefined ? { refreshToken } : {}),
      ...(sessionToken !== undefined ? { sessionToken } : {}),
      ...(cookie !== undefined ? { cookie } : {}),
    }
    return { matched: credentials, total, itemCount: obj.items.length }
  }

  return { matched: null, total, itemCount: obj.items.length }
}

function mergeProbeResults(results: AccountProbeResult[]): AccountProbeResult {
  const latest = results[results.length - 1]!
  const probed = { ok: 0, exhausted: 0, invalid: 0, unreachable: 0 }
  let poolRefreshed = 0
  const poolRefreshErrors: string[] = []
  let degraded = false

  for (const res of results) {
    probed.ok += res.probed.ok
    probed.exhausted += res.probed.exhausted
    probed.invalid += res.probed.invalid
    probed.unreachable += res.probed.unreachable
    poolRefreshed += res.poolRefreshed
    poolRefreshErrors.push(...res.poolRefreshErrors)
    if (res.degraded) degraded = true
  }

  return {
    currentAvailable: latest.currentAvailable,
    currentQuota: latest.currentQuota,
    estimatedAvailable: latest.estimatedAvailable,
    estimatedQuota: latest.estimatedQuota,
    unconfirmedAvailable: latest.unconfirmedAvailable,
    unknownQuotaCount: latest.unknownQuotaCount,
    poolFreshnessSeconds: latest.poolFreshnessSeconds,
    poolLastCheckedAt: latest.poolLastCheckedAt,
    poolRefreshed,
    poolRefreshErrors,
    probed,
    generation: latest.generation,
    currentGeneration: latest.currentGeneration,
    previousGeneration: results[0]!.previousGeneration,
    degraded,
  }
}

/**
 * 创建真实管理端数据源（mode: 'real'）：
 * - 所有读请求经 authRuntime.protectedGet、写请求经 authRuntime.protectedPost/protectedDelete，
 *   自动注入私有 CSRF 令牌、隔离 sessionEpoch 并合流 401；
 * - 返回给 TanStack Query 缓存前严格完成白名单脱敏投影，凭据原文绝不进通用缓存；
 * - revealAccountCredentials 仅在管理员显式点击时临时查回单号凭据，绝不写入 QueryClient 或持久化存储。
 */
export function createRealDataSource(
  authRuntime: RealAuthRuntime,
  options?: RealDataSourceOptions,
): ConsoleDataSource {
  const nowMs = options?.nowMs ?? (() => Date.now())

  async function runSingleProbe(
    sourceType: string | undefined,
    batchSize: number | undefined,
    signal?: AbortSignal,
  ): Promise<AccountProbeResult> {
    const body: Record<string, unknown> = {}
    if (sourceType) {
      body.source_type = sourceType
    }
    if (
      typeof batchSize === 'number' &&
      Number.isFinite(batchSize) &&
      batchSize > 0
    ) {
      body.batch_size = Math.trunc(batchSize)
    }
    const res = await authRuntime.protectedPost('/api/accounts/probe', {
      body,
      signal,
    })
    try {
      return parseAccountProbeResponse(res.data)
    } catch {
      throw wrapSchemaError('账号额度探活响应格式异常，请稍后重试。')
    }
  }

  return {
    mode: 'real',

    getAccountPoolSummary: async (
      signal?: AbortSignal,
    ): Promise<OverviewPoolSnapshot> => {
      const res = await authRuntime.protectedGet('/api/accounts/summary', {
        signal,
      })

      let dto: ReturnType<typeof parseAccountPoolSummaryResponse>
      try {
        dto = parseAccountPoolSummaryResponse(res.data)
      } catch {
        throw wrapSchemaError('账号池汇总响应格式异常，请稍后重试。')
      }

      const channels: ChannelOverviewItem[] = []
      const seen = new Set<string>()

      for (const fixedId of RETAINED_CHANNELS) {
        const entry = dto.byChannel[fixedId]
        if (entry) {
          channels.push(toChannelOverviewItem(entry))
          seen.add(fixedId)
        }
      }

      const extraKeys = Object.keys(dto.byChannel)
        .filter((key) => !seen.has(key))
        .sort()
      for (const key of extraKeys) {
        const entry = dto.byChannel[key]
        if (entry) {
          channels.push(toChannelOverviewItem(entry))
        }
      }

      return {
        snapshotAt: dto.asOf,
        pool: {
          total: dto.total,
          normal: dto.byStatus.normal,
          limited: dto.byStatus.limited,
          abnormal: dto.byStatus.abnormal,
          disabled: dto.byStatus.disabled,
        },
        channels,
      }
    },

    getChannelCatalog: async (
      signal?: AbortSignal,
    ): Promise<ChannelCatalogSnapshot> => {
      const res = await authRuntime.protectedGet('/api/channels', { signal })

      let dto: ReturnType<typeof parseChannelsResponse>
      try {
        dto = parseChannelsResponse(res.data)
      } catch {
        throw wrapSchemaError('渠道目录响应格式异常，请稍后重试。')
      }

      const channels: ChannelCatalogEntry[] = dto.channels.map((ch) => {
        const displayName = ch.name.trim() || ch.shortName.trim() || ch.id
        const shortName = ch.shortName.trim() || displayName
        return {
          id: ch.id as AccountChannel,
          name: displayName,
          shortName,
          enabled: ch.enabled,
          routesLabel: ch.id === 'chatgpt' ? 'Web / Codex' : shortName,
          meterKind: ch.meterKind,
        }
      })

      return { channels }
    },

    getOverviewCalls: async (
      chartRange: ChartRange,
      signal?: AbortSignal,
    ): Promise<OverviewCallsSnapshot> => {
      const resolved = resolveNaturalDayRange(chartRange, getTodayUtc8(nowMs()))

      // 严格单次请求，固定 limit=1&offset=0，严禁翻页拉全量或按桶/渠道 fan-out
      const res = await authRuntime.protectedGet('/api/logs', {
        query: {
          type: 'call',
          start_date: resolved.startDate,
          end_date: resolved.endDate,
          limit: 1,
          offset: 0,
        },
        signal,
      })

      let dto: ReturnType<typeof parseLogsOverviewResponse>
      try {
        dto = parseLogsOverviewResponse(res.data)
      } catch {
        throw wrapSchemaError('调用日志统计响应格式异常，请稍后重试。')
      }

      const fetchedAt = new Date(nowMs()).toISOString()

      if (dto.scopeState === 'unavailable') {
        return {
          fetchedAt,
          chartRange: resolved.effectiveRange,
          chartRangeLabel: resolved.chartRangeLabel,
          chartWindowDescription: resolved.chartWindowDescription,
          scope: 'unavailable',
          scopeLabel: '日志统计口径未知或不一致，暂不可用',
          totalCalls: null,
          successCalls: null,
          failedCalls: null,
          limitedCalls: null,
          namedModelCallsTotal: null,
          activeModelCount: null,
          callTrend: null,
          trendUnavailableReason: OVERVIEW_TREND_UNAVAILABLE_REASON,
          supportsChannelBreakdown: false,
          modelShares: null,
        }
      }

      const denom = dto.namedModelCallsTotal
      const modelShares: ModelShareItem[] = dto.modelCounts.map((item) => ({
        model: item.model,
        // 真实后端不提供模型所属渠道，严禁从模型名猜测，保持 undefined
        channel: undefined,
        calls: item.count,
        sharePercent:
          denom > 0 ? Math.round((item.count / denom) * 1000) / 10 : 0,
      }))

      return {
        fetchedAt,
        chartRange: resolved.effectiveRange,
        chartRangeLabel: resolved.chartRangeLabel,
        chartWindowDescription: resolved.chartWindowDescription,
        scope: dto.scopeState,
        scopeLabel:
          dto.scopeState === 'sql'
            ? '所选自然日已记录调用（SQL 汇总）'
            : '内存/文件窗口样本（非全区间汇总）',
        totalCalls: dto.stats.total,
        successCalls: dto.stats.success,
        failedCalls: dto.stats.failed,
        limitedCalls: dto.stats.limited,
        namedModelCallsTotal: dto.namedModelCallsTotal,
        activeModelCount: dto.modelCounts.length,
        callTrend: null,
        trendUnavailableReason: OVERVIEW_TREND_UNAVAILABLE_REASON,
        supportsChannelBreakdown: false,
        modelShares,
      }
    },

    getOverviewStats: async (
      chartRange: OverviewStatsRange,
      signal?: AbortSignal,
    ): Promise<OverviewStatsSnapshot> => {
      const resolved = resolveOverviewStatsRange(
        chartRange,
        getTodayUtc8(nowMs()),
      )

      const res = await authRuntime.protectedGet('/api/overview/stats', {
        query: resolved.query,
        signal,
      })

      try {
        return parseOverviewStatsResponse(res.data, {
          fetchedAt: new Date(nowMs()).toISOString(),
          chartRange: resolved.effectiveRange,
          chartRangeLabel: resolved.chartRangeLabel,
          chartWindowDescription: resolved.chartWindowDescription,
        })
      } catch {
        throw wrapSchemaError('历史调用统计响应格式异常，请稍后重试。')
      }
    },

    getMonitorRealtime: async (
      query?: MonitorRealtimeQuery,
      signal?: AbortSignal,
    ): Promise<MonitorRealtimeSnapshot> => {
      const params: Record<string, string | number> = {}
      const cleanParam = (val?: string) => {
        const trimmed = val?.trim()
        if (!trimmed || trimmed.toLowerCase() === 'all') return undefined
        return trimmed
      }

      const channel = cleanParam(query?.channel)
      const operation = cleanParam(query?.operation)
      const model = cleanParam(query?.model)
      const status = cleanParam(query?.status)
      const traceId = query?.traceId?.trim() || undefined
      const endpoint = query?.endpoint?.trim() || undefined

      if (channel) params.channel = channel
      if (operation) params.operation = operation
      if (model) params.model = model
      if (status) params.status = status
      if (traceId) params.trace_id = traceId
      if (endpoint) params.endpoint = endpoint
      if (
        typeof query?.limit === 'number' &&
        Number.isSafeInteger(query.limit) &&
        query.limit >= 1
      ) {
        params.limit = Math.min(1000, query.limit)
      }
      if (
        typeof query?.offset === 'number' &&
        Number.isSafeInteger(query.offset) &&
        query.offset >= 0
      ) {
        params.offset = query.offset
      }

      const res = await authRuntime.protectedGet('/api/monitor/realtime', {
        query: params,
        signal,
      })

      try {
        return parseMonitorRealtimeResponse(
          res.data,
          new Date(nowMs()).toISOString(),
        )
      } catch {
        throw wrapSchemaError('实时监控快照响应格式异常，请稍后重试。')
      }
    },

    getMonitorCallDetail: async (
      callId: string,
      signal?: AbortSignal,
    ): Promise<MonitorCallRecord> => {
      const trimmedId = callId.trim()
      if (!trimmedId) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_call_id',
          message: '缺少有效的调用 ID。',
          outcomeUnknown: false,
        })
      }

      try {
        const res = await authRuntime.protectedGet(
          `/api/monitor/realtime/${encodeURIComponent(trimmedId)}`,
          { signal },
        )
        try {
          return parseMonitorRealtimeDetailResponse(res.data)
        } catch {
          throw wrapSchemaError('实时调用详情响应格式异常，请稍后重试。')
        }
      } catch (err) {
        if (err instanceof ConsoleServiceError && err.status === 404) {
          throw new ConsoleServiceError({
            kind: 'validation',
            status: 404,
            code: 'not_found',
            message:
              '该请求已离开当前内存监控窗口或不存在（不代表持久日志已被删除）',
            outcomeUnknown: false,
          })
        }
        throw err
      }
    },

    listAccounts: async (
      query: AccountListQuery,
      signal?: AbortSignal,
    ): Promise<AccountListResult> => {
      const trimmedSearch = query.search.trim()
      if (trimmedSearch.length > 0 && looksLikeCredentialString(trimmedSearch)) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'credential_search_forbidden',
          message:
            '不支持使用凭据原文作为检索词，请改用账号标识、ID 或分组检索。',
          outcomeUnknown: false,
        })
      }

      const startEpoch = authRuntime.getSessionEpoch()

      const accountsQuery: Record<string, string | number> = {
        status_mode: 'effective',
        page: Math.max(1, Math.trunc(query.page || 1)),
        page_size: query.pageSize,
      }
      if (query.channel && query.channel !== 'all') {
        accountsQuery.channel = query.channel
      }
      if (query.status && query.status !== 'all') {
        accountsQuery.status = query.status
      }
      if (query.group && query.group !== 'all') {
        accountsQuery.group_id = query.group
      }
      if (trimmedSearch.length > 0) {
        accountsQuery.keyword = trimmedSearch
      }

      const [accountsOutcome, groupsOutcome, summaryOutcome] =
        await Promise.allSettled([
          authRuntime.protectedGet('/api/accounts', {
            query: accountsQuery,
            signal,
          }),
          authRuntime.protectedGet('/api/account-groups', { signal }),
          authRuntime.protectedGet('/api/accounts/summary', { signal }),
        ])

      if (accountsOutcome.status === 'rejected') {
        throw accountsOutcome.reason
      }

      if (signal?.aborted || authRuntime.getSessionEpoch() !== startEpoch) {
        throw createAbortError('会话已切换或请求已取消')
      }

      // 分组辅助读取失败时优雅降级，绝不抹掉主列表
      const groupNameById = new Map<string, string>()
      const availableGroups: AccountGroupOption[] = [
        { id: UNGROUPED_ACCOUNT_GROUP_ID, name: '未分组' },
      ]
      if (groupsOutcome.status === 'fulfilled') {
        try {
          const parsedGroups = parseAccountGroupsResponse(
            groupsOutcome.value.data,
          )
          for (const g of parsedGroups.groups) {
            if (g.id === UNGROUPED_ACCOUNT_GROUP_ID) continue
            if (!groupNameById.has(g.id)) {
              groupNameById.set(g.id, g.name)
              availableGroups.push({ id: g.id, name: g.name })
            }
          }
        } catch {
          // 降级保留默认未分组选项
        }
      }

      // 汇总辅助读取失败时降级标记 summaryDegraded，绝不抹掉主列表
      let channelTotal: number | null = null
      let summarySnapshotAt: string | null = null
      let summaryDegraded = false

      if (summaryOutcome.status === 'fulfilled') {
        try {
          const parsedSummary = parseAccountPoolSummaryResponse(
            summaryOutcome.value.data,
          )
          summarySnapshotAt = parsedSummary.asOf
          if (query.channel === 'all') {
            channelTotal = parsedSummary.total
          } else {
            channelTotal = parsedSummary.byChannel[query.channel]?.total ?? 0
          }
        } catch {
          channelTotal = null
          summarySnapshotAt = null
          summaryDegraded = true
        }
      } else {
        summaryDegraded = true
      }

      // 在返回给 TanStack Query 缓存之前立刻执行严格白名单投影，剥离全部凭据/代理密码/原始错误
      let projected: ReturnType<typeof projectAccountsListResponse>
      try {
        projected = projectAccountsListResponse(
          accountsOutcome.value.data,
          groupNameById,
        )
      } catch {
        throw wrapSchemaError('账号列表响应格式异常，已拒绝渲染，请稍后重试。')
      }

      const resolvedPageSize =
        parseAccountsPageSize(projected.pageSize) ?? query.pageSize
      const totalPages = Math.max(
        1,
        Math.ceil(projected.total / Math.max(1, projected.pageSize)),
      )

      return {
        items: projected.items.map(toAccountRecord),
        filteredTotal: projected.total,
        channelTotal,
        totalAll: projected.allTotal,
        page: projected.page,
        pageSize: resolvedPageSize,
        totalPages,
        availableGroups,
        snapshotAt: projected.asOf,
        summarySnapshotAt,
        summaryDegraded,
      }
    },

    getAccountGroupsCatalog: async (
      signal?: AbortSignal,
    ): Promise<AccountGroupsCatalog> => {
      const res = await authRuntime.protectedGet('/api/account-groups', {
        signal,
      })
      try {
        return parseAccountGroupsCatalogResponse(res.data)
      } catch {
        throw wrapSchemaError('账号分组目录响应格式异常，请稍后重试。')
      }
    },

    saveAccountGroup: async (
      input: AccountGroupSaveInput,
      signal?: AbortSignal,
    ): Promise<AccountGroupSaveResult> => {
      const trimmedName = input.name.trim()
      if (!trimmedName) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '分组名称不能为空。',
          outcomeUnknown: false,
        })
      }

      const body: Record<string, unknown> = {
        name: trimmedName,
        enabled: input.enabled ?? true,
        create_only: input.createOnly ?? false,
      }
      if (input.id && input.id.trim().length > 0) {
        body.id = input.id.trim()
      }
      if (input.proxy !== undefined) {
        body.proxy = input.proxy
      }
      if (input.proxyGroupId !== undefined) {
        body.proxy_group_id = input.proxyGroupId
      }
      if (input.notes !== undefined) {
        body.notes = input.notes
      }
      attachWriteMeta(body, input)

      const res = await authRuntime.protectedPost('/api/account-groups', {
        body,
        signal,
      })
      try {
        return parseAccountGroupUpsertResponse(res.data)
      } catch {
        throw wrapSchemaError('保存账号分组响应格式异常，请刷新确认当前分组状态。')
      }
    },

    deleteAccountGroup: async (
      groupId: string,
      meta?: AccountWriteMeta,
      signal?: AbortSignal,
    ): Promise<AccountGroupDeleteResult> => {
      const trimmedId = groupId.trim()
      if (!trimmedId) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '分组 ID 不能为空。',
          outcomeUnknown: false,
        })
      }
      const body: Record<string, unknown> = {}
      attachWriteMeta(body, meta)
      const hasBody = Object.keys(body).length > 0

      const res = await authRuntime.protectedDelete(
        `/api/account-groups/${encodeURIComponent(trimmedId)}`,
        {
          ...(hasBody ? { body } : {}),
          signal,
        },
      )
      try {
        return parseAccountGroupDeleteResponse(res.data)
      } catch {
        throw wrapSchemaError('删除账号分组响应格式异常，请刷新确认分组状态。')
      }
    },

    fetchOpaqueAccountIds: async (
      query: OpaqueAccountIdsQuery,
      signal?: AbortSignal,
    ): Promise<OpaqueAccountIdsResult> => {
      const trimmedSearch = query.search?.trim() ?? ''
      if (trimmedSearch.length > 0 && looksLikeCredentialString(trimmedSearch)) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'credential_search_forbidden',
          message:
            '不支持使用凭据原文作为筛选条件拉取目标集合，请调整筛选条件。',
          outcomeUnknown: false,
        })
      }

      const params: Record<string, string> = {
        id_mode: 'opaque',
        status_mode: 'effective',
      }
      if (query.channel && query.channel !== 'all') {
        params.channel = query.channel
      }
      if (query.status && query.status !== 'all') {
        params.status = query.status
      }
      if (query.group && query.group !== 'all') {
        params.group_id = query.group
      }
      if (query.sourceType && query.sourceType !== 'all') {
        params.source_type = query.sourceType
      }
      if (trimmedSearch.length > 0) {
        params.keyword = trimmedSearch
      }

      const res = await authRuntime.protectedGet('/api/accounts/ids', {
        query: params,
        signal,
      })

      try {
        return parseOpaqueAccountIdsResponse(res.data)
      } catch {
        throw wrapSchemaError(
          '目标账号 ID 集合未通过安全校验（要求 id_mode=opaque 且无 tokens/凭据/缺漏），已中止后续操作。',
        )
      }
    },

    createAccounts: async (
      input: AccountCreateBatchInput,
      signal?: AbortSignal,
    ): Promise<AccountCreateBatchResult> => {
      const hasAccounts =
        Array.isArray(input.accounts) && input.accounts.length > 0
      const hasTokens = Array.isArray(input.tokens) && input.tokens.length > 0
      if (!hasAccounts && !hasTokens) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'empty_create_payload',
          message: '至少需要提供一条待新增或导入的账号条目。',
          outcomeUnknown: false,
        })
      }

      const body: Record<string, unknown> = {
        tokens: hasTokens ? input.tokens : [],
        refresh: input.refresh ?? true,
        return_items: input.returnItems ?? true,
      }
      if (hasAccounts) {
        body.accounts = input.accounts!.map(mapCreateItemToWire)
      }
      attachWriteMeta(body, input)

      const res = await authRuntime.protectedPost('/api/accounts', {
        body,
        signal,
      })
      try {
        return parseAccountCreateResponse(res.data)
      } catch {
        throw wrapSchemaError('新增账号响应格式异常，请刷新账号列表核实结果。')
      }
    },

    updateAccount: async (
      input: AccountUpdateInput,
      signal?: AbortSignal,
    ): Promise<AccountUpdateResult> => {
      // 严禁传 access_token 作为定位键，强制使用稳定不透明 account_id
      const accountId = assertValidOpaqueId(input.accountId, '编辑账号')

      const body: Record<string, unknown> = {
        account_id: accountId,
      }
      if (input.channelId !== undefined) body.channel_id = input.channelId
      if (input.sourceType !== undefined) body.source_type = input.sourceType
      if (input.accountType !== undefined) body.type = input.accountType
      if (input.status !== undefined) body.status = input.status
      if (input.quota !== undefined) body.quota = input.quota
      if (input.groupId !== undefined) {
        body.group_id =
          input.groupId === UNGROUPED_ACCOUNT_GROUP_ID ? '' : input.groupId
      }
      if (input.proxy !== undefined) body.proxy = input.proxy

      // 四类凭据替换：严禁把遮罩占位提交为替换值；Access 替换走 new_access_token
      const credentialPairs: ReadonlyArray<
        readonly [string | null | undefined, string, string]
      > = [
        [input.newAccessToken, 'new_access_token', 'Access Token'],
        [input.refreshToken, 'refresh_token', 'Refresh Token'],
        [input.sessionToken, 'session_token', 'Session Token'],
        [input.cookie, 'cookie', 'Cookie'],
      ]
      for (const [val, wireKey, label] of credentialPairs) {
        if (val === undefined) continue
        if (val === null) {
          body[wireKey] = null
          continue
        }
        const trimmed = val.trim()
        if (trimmed.length === 0) continue
        if (isMaskedCredentialPlaceholder(trimmed)) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'masked_value_requires_full_replacement',
            message: `${label} 为遮罩占位，禁止直接提交；如需替换请输入完整新凭据，否则留空。`,
            outcomeUnknown: false,
          })
        }
        body[wireKey] = trimmed
      }

      attachWriteMeta(body, input)

      const res = await authRuntime.protectedPost('/api/accounts/update', {
        body,
        signal,
      })
      try {
        return parseAccountUpdateResponse(res.data)
      } catch {
        throw wrapSchemaError('更新账号响应格式异常，请刷新列表核实最新状态。')
      }
    },

    deleteAccounts: async (
      input: AccountDeleteInput,
      signal?: AbortSignal,
    ): Promise<AccountDeleteResult> => {
      const accountIds = validateNonEmptyOpaqueIds(input.accountIds, '删除')
      const body: Record<string, unknown> = {
        account_ids: accountIds,
        as_task: false,
      }
      attachWriteMeta(body, input)

      const res = await authRuntime.protectedDelete('/api/accounts', {
        body,
        signal,
      })
      try {
        return parseAccountDeleteResponse(res.data)
      } catch {
        throw wrapSchemaError('删除账号响应格式异常，请刷新列表核实删除结果。')
      }
    },

    batchUpdateAccounts: async (
      input: AccountBatchUpdateInput,
      signal?: AbortSignal,
    ): Promise<AccountBatchUpdateResult> => {
      const accountIds = validateNonEmptyOpaqueIds(input.accountIds, '批量更新')
      const body: Record<string, unknown> = {
        account_ids: accountIds,
        as_task: false,
      }
      if (input.action !== undefined) body.action = input.action
      if (input.status !== undefined) body.status = input.status
      attachWriteMeta(body, input)

      const res = await authRuntime.protectedPost(
        '/api/accounts/batch-update',
        {
          body,
          signal,
        },
      )
      try {
        return parseAccountBatchUpdateResponse(res.data)
      } catch {
        throw wrapSchemaError('批量更新账号响应格式异常，请刷新列表核实结果。')
      }
    },

    bindAccountsGroup: async (
      input: AccountGroupBindInput,
      signal?: AbortSignal,
    ): Promise<AccountGroupBindResult> => {
      const accountIds = validateNonEmptyOpaqueIds(input.accountIds, '分组绑定')
      const normalizedGroupId =
        input.groupId.trim() === UNGROUPED_ACCOUNT_GROUP_ID
          ? ''
          : input.groupId.trim()
      const body: Record<string, unknown> = {
        account_ids: accountIds,
        group_id: normalizedGroupId,
      }
      attachWriteMeta(body, input)

      const res = await authRuntime.protectedPost('/api/accounts/group', {
        body,
        signal,
      })
      try {
        return parseAccountGroupBindResponse(res.data)
      } catch {
        throw wrapSchemaError('账号分组绑定响应格式异常，请刷新列表核实结果。')
      }
    },

    clearAccountCooldown: async (
      accountId: string,
      signal?: AbortSignal,
    ): Promise<AccountClearCooldownResult> => {
      const safeId = assertValidOpaqueId(accountId, '解除冷却')
      const res = await authRuntime.protectedPost(
        `/api/accounts/${encodeURIComponent(safeId)}/clear-cooldown`,
        { signal },
      )
      try {
        return parseAccountClearCooldownResponse(res.data)
      } catch {
        throw wrapSchemaError('解除冷却响应格式异常，请刷新账号状态。')
      }
    },

    refreshAccounts: async (
      input: AccountRefreshInput,
      signal?: AbortSignal,
    ): Promise<AccountRefreshResult> => {
      const hasSingle = input.accountId !== undefined
      const hasMany = input.accountIds !== undefined
      const hasSource = input.sourceType !== undefined

      const providedCount =
        (hasSingle ? 1 : 0) + (hasMany ? 1 : 0) + (hasSource ? 1 : 0)
      if (providedCount === 0) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'empty_refresh_target',
          message: '必须明确指定续期目标（单号、账号集合或渠道），禁止隐式扩大为全池。',
          outcomeUnknown: false,
        })
      }
      if (providedCount > 1) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '单号、批量集合与来源续期参数互斥，不可同时传入。',
          outcomeUnknown: false,
        })
      }

      const body: Record<string, unknown> = {}
      if (hasSingle) {
        body.account_id = assertValidOpaqueId(input.accountId ?? '', '授权续期')
      } else if (hasMany) {
        body.account_ids = validateNonEmptyOpaqueIds(
          input.accountIds,
          '授权续期',
        )
      } else if (hasSource) {
        const trimmedSource = (input.sourceType ?? '').trim().toLowerCase()
        if (!trimmedSource || trimmedSource === 'all') {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_request',
            message: '按来源续期必须指定具体渠道或来源类型。',
            outcomeUnknown: false,
          })
        }
        body.source_type = trimmedSource
      }

      const res = await authRuntime.protectedPost('/api/accounts/refresh', {
        body,
        signal,
      })
      try {
        return parseAccountRefreshResponse(res.data)
      } catch {
        throw wrapSchemaError('账号授权续期响应格式异常，请刷新列表核实状态。')
      }
    },

    probeAccounts: async (
      input?: AccountProbeInput,
      signal?: AbortSignal,
    ): Promise<AccountProbeResult> => {
      const target = input?.sourceType?.trim().toLowerCase() ?? ''
      const batchSize = input?.batchSize

      if (!target || target === 'all') {
        return runSingleProbe(undefined, batchSize, signal)
      }

      // Go ProbeRefresher.PlanProbe 按精确 source_type 匹配：
      // ChatGPT 渠道包含 web / codex / chatgpt 三种 source_type，须顺序探活并汇总，
      // 中途失败立即停止，绝不自动重放前序已完成的探活。
      if (target === 'chatgpt') {
        const results: AccountProbeResult[] = []
        for (const src of ['web', 'codex', 'chatgpt'] as const) {
          if (signal?.aborted) {
            throw createAbortError()
          }
          const single = await runSingleProbe(src, batchSize, signal)
          results.push(single)
        }
        return mergeProbeResults(results)
      }

      return runSingleProbe(target, batchSize, signal)
    },

    revealAccountCredentials: async (
      accountId: string,
      revealOptions?: {
        channel?: AccountChannelFilter
        signal?: AbortSignal
      },
    ): Promise<RevealedAccountCredentials> => {
      const targetId = assertValidOpaqueId(accountId, '查看凭据')
      const channelFilter =
        revealOptions?.channel && revealOptions.channel !== 'all'
          ? revealOptions.channel
          : undefined
      const signal = revealOptions?.signal
      const startEpoch = authRuntime.getSessionEpoch()

      // 第一步：优先以稳定不透明 ID 作为 keyword 精准缩小范围（不写 QueryClient）
      const fastQuery: Record<string, string | number> = {
        status_mode: 'effective',
        page: 1,
        page_size: 100,
        keyword: targetId,
      }
      if (channelFilter) {
        fastQuery.channel = channelFilter
      }

      const fastRes = await authRuntime.protectedGet('/api/accounts', {
        query: fastQuery,
        signal,
      })
      if (signal?.aborted || authRuntime.getSessionEpoch() !== startEpoch) {
        throw createAbortError('会话已切换，已终止凭据读取')
      }

      const fastParsed = extractRevealedFromRawPage(fastRes.data, targetId)
      if (fastParsed.matched) {
        return fastParsed.matched
      }

      // 第二步：兼容运行期合成的不透明 ID（如 raw DB 未存 id 列的 token:xxx），按页扫描精确定位
      for (let page = 1; page <= MAX_REVEAL_FALLBACK_PAGES; page += 1) {
        if (signal?.aborted || authRuntime.getSessionEpoch() !== startEpoch) {
          throw createAbortError('会话已切换，已终止凭据读取')
        }
        const scanQuery: Record<string, string | number> = {
          status_mode: 'effective',
          page,
          page_size: REVEAL_FALLBACK_PAGE_SIZE,
        }
        if (channelFilter) {
          scanQuery.channel = channelFilter
        }
        const scanRes = await authRuntime.protectedGet('/api/accounts', {
          query: scanQuery,
          signal,
        })
        if (signal?.aborted || authRuntime.getSessionEpoch() !== startEpoch) {
          throw createAbortError('会话已切换，已终止凭据读取')
        }

        const scanParsed = extractRevealedFromRawPage(scanRes.data, targetId)
        if (scanParsed.matched) {
          return scanParsed.matched
        }
        if (
          scanParsed.itemCount === 0 ||
          page * REVEAL_FALLBACK_PAGE_SIZE >= scanParsed.total
        ) {
          break
        }
      }

      throw new ConsoleServiceError({
        kind: 'validation',
        status: 404,
        code: 'not_found',
        message: '未找到指定账号，可能已被移除或凭据已变更，请刷新列表后重试。',
        outcomeUnknown: false,
      })
    },

    getAccountUsage: async (
      accountId: string,
      usageOptions?: {
        limit?: number
        offset?: number
        signal?: AbortSignal
      },
    ): Promise<AccountUsageSnapshot> => {
      const safeId = assertValidOpaqueId(accountId, '查看用量')
      const limit = Math.min(
        1000,
        Math.max(1, Math.trunc(usageOptions?.limit ?? 200)),
      )
      const offset = Math.max(0, Math.trunc(usageOptions?.offset ?? 0))

      const res = await authRuntime.protectedGet('/api/channel-usage', {
        query: {
          account_id: safeId,
          limit,
          offset,
        },
        signal: usageOptions?.signal,
      })
      try {
        return parseChannelUsageResponse(res.data)
      } catch {
        throw wrapSchemaError('账号用量记录响应格式异常，请稍后重试。')
      }
    },

    listTasks: async (
      signal?: AbortSignal,
    ): Promise<ConsoleTaskSnapshot[]> => {
      const res = await authRuntime.protectedGet('/api/tasks', { signal })
      try {
        return parseTasksListResponse(res.data)
      } catch {
        throw wrapSchemaError('后台任务列表响应格式异常，请稍后重试。')
      }
    },

    getTask: async (
      taskId: string,
      signal?: AbortSignal,
    ): Promise<ConsoleTaskSnapshot> => {
      const trimmedId = taskId.trim()
      if (!trimmedId) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '任务 ID 不能为空。',
          outcomeUnknown: false,
        })
      }
      const res = await authRuntime.protectedGet(
        `/api/tasks/${encodeURIComponent(trimmedId)}`,
        { signal },
      )
      try {
        return parseTaskSnapshotResponse(res.data)
      } catch {
        throw wrapSchemaError('任务状态响应格式异常，请稍后重试。')
      }
    },

    cancelTask: async (
      taskId: string,
      signal?: AbortSignal,
    ): Promise<ConsoleTaskCancelResult> => {
      const trimmedId = taskId.trim()
      if (!trimmedId) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '任务 ID 不能为空。',
          outcomeUnknown: false,
        })
      }
      const res = await authRuntime.protectedPost(
        `/api/tasks/${encodeURIComponent(trimmedId)}/cancel`,
        { signal },
      )
      try {
        return parseTaskCancelResponse(res.data)
      } catch {
        throw wrapSchemaError('取消任务响应格式异常，请稍后重试。')
      }
    },
  }
}

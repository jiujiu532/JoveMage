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
  type AccountJobAction,
  type AccountJobParams,
  type AccountJobPreviewRequest,
  type AccountJobPreviewResult,
  type AccountJobScope,
  type AccountJobSubmitRequest,
  type AccountJobSubmitResult,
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
  type AdminOperationCancelResult,
  type AdminOperationDetailResult,
  type AdminOperationItemsQuery,
  type AdminOperationItemsResult,
  type AdminOperationListQuery,
  type AdminOperationListResult,
  type ApiKeyCreateInput,
  type ApiKeyDeleteResult,
  type ApiKeyListSnapshot,
  type ApiKeyMutationResult,
  type ApiKeyUpdateInput,
  type ApiKeyWriteControlInput,
  BACKUP_INCLUDE_KEYS,
  type BackupCreateInput,
  type BackupCreateResult,
  type BackupDownloadResult,
  type BackupInspectInput,
  type BackupInspectPreview,
  type BackupListSnapshot,
  type BackupRestoreInput,
  type BackupRestoreResult,
  type BackupSettingsSnapshot,
  type BackupSettingsUpdateInput,
  type BackupSettingsUpdateResult,
  type BackupUploadResult,
  type CallRecordDetail,
  type CallRecordsDeleteInput,
  type CallRecordsDeleteResult,
  type CallRecordsListQuery,
  type CallRecordsListResult,
  type ChannelBalanceRollup,
  type ChannelCatalogEntry,
  type ChannelCatalogSnapshot,
  type ChannelHealthStatus,
  type ChannelOverviewItem,
  type ChartRange,
  type ConsoleDataSource,
  type ConsoleTaskCancelResult,
  type ConsoleTaskSnapshot,
  type DiagnosticImageInput,
  type DiagnosticImageResult,
  type FetchPrivateMediaOptions,
  type GalleryDeleteGlobalTagInput,
  type GalleryDeleteGlobalTagResult,
  type GalleryImagesQuery,
  type GalleryImagesResponse,
  type GalleryTagsResponse,
  type GalleryUpdateTagsInput,
  type GalleryUpdateTagsResult,
  type ImageStorageNodesSnapshot,
  type ImageStorageSettingsSnapshot,
  type ImageStorageSettingsUpdateInput,
  type ImageStorageSettingsUpdateResult,
  type ImageStorageSummary,
  type ImageTaskDetailResponse,
  type ImageTasksListResponse,
  type ImageTasksQuery,
  type MediaSyncJobsListResult,
  type MediaSyncJobsQuery,
  type ModelCatalogSnapshot,
  type ModelShareItem,
  type MonitorCallDetailResult,
  type MonitorCallRecord,
  type MonitorRealtimeQuery,
  type MonitorRealtimeSnapshot,
  type OpaqueAccountIdsQuery,
  type OpaqueAccountIdsResult,
  type OverviewCallsSnapshot,
  type OverviewPoolSnapshot,
  type OverviewStatsRange,
  type OverviewStatsSnapshot,
  type PendingVerificationsQuery,
  type PendingVerificationsResponse,
  type PrivateMediaBlobResult,
  type ProxyAggregateSnapshot,
  type ProxyGroupDeleteResult,
  type ProxyGroupSaveInput,
  type ProxyGroupSaveResult,
  type ProxyGroupsListSnapshot,
  type ProxyProfileDeleteResult,
  type ProxyProfileSaveInput,
  type ProxyProfileSaveResult,
  type ProxyProfilesListSnapshot,
  type ProxyRuntimeSnapshot,
  type ProxySettingsSnapshot,
  type ProxySettingsUpdateInput,
  type ProxySettingsUpdateResult,
  type ProxyTestInput,
  type ProxyTestResult,
  type ProxyWriteControlInput,
  type ResolvePendingVerificationInput,
  type ResolvePendingVerificationResult,
  type RevealedAccountCredentials,
  type RuntimeLogsQuery,
  type RuntimeLogsResponse,
  type SecurityIpPolicySnapshot,
  type SecurityIpPolicyUpdateInput,
  type SecurityIpPolicyUpdateResult,
  type StorageInfoSnapshot,
  type StorageReconcileInput,
  type StorageReconcileResult,
  type StorageRetentionRunResult,
  type StorageSyncHistoryInput,
  type StorageSyncHistoryResult,
  type StorageSyncRetryInput,
  type StorageSyncRetryResult,
  type StorageSyncStatusSnapshot,
  type SystemLogsDeleteInput,
  type SystemLogsDeleteResult,
  type SystemLogsQuery,
  type SystemLogsResponse,
  type SystemSettingsPatch,
  type SystemSettingsSnapshot,
  type SystemSettingsUpdateInput,
  type SystemSettingsUpdateResult,
  type WebdavNodeTestInput,
  type WebdavNodeTestResult,
} from '@/contracts/console'
import {
  DIAGNOSTIC_MAX_EDIT_IMAGES,
  DIAGNOSTIC_MAX_MULTIPART_BODY_BYTES,
  DIAGNOSTIC_MAX_OPTION_STRING_BYTES,
  DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES,
  DIAGNOSTIC_MAX_TOTAL_IMAGE_BYTES,
  estimateDiagnosticMultipartBodyBytes,
  getUtf8ByteLength,
  isAllowedDiagnosticImageMime,
  isDiagnosticChannelEditSupported,
  validateDiagnosticPrompt,
} from '@/lib/diagnosticValidation'
import {
  isValidGeneration,
  validateSingleIpOrCidr,
} from '@/lib/ipPolicyValidation'
import { isValidOpsTaskId } from '@/lib/opsHandoff'
import { parseAccountsPageSize } from '@/lib/preferences'
import type { AccountChannel, AccountChannelFilter } from '@/lib/routes'
import {
  isBlankOrSentinelPassword,
  normalizeWebdavNodeUrl,
  normalizeWebdavRootPath,
  validatePublicBaseUrl,
  validateWebdavNodeId,
  validateWebdavNodeUrl,
  validateWebdavRootPath,
} from '@/lib/storageValidation'
import type { RealAuthRuntime } from './authService'
import {
  createAbortError,
  DIAGNOSTIC_IMAGE_TIMEOUT_MS,
  STORAGE_LONG_OP_TIMEOUT_MS,
} from './http'
import {
  MAX_PROXY_NODE_IMAGE_CONCURRENCY,
  MAX_PROXY_ROTATION_MINUTES,
  RETAINED_CHANNELS,
  containsEmbeddedCredential,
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
  parseAccountJobPreviewResponse,
  parseAccountJobSubmitResponse,
  parseAccountPoolSummaryResponse,
  parseAccountProbeResponse,
  parseAccountRefreshResponse,
  parseAccountUpdateResponse,
  parseAdminOperationCancelResponse,
  parseAdminOperationDetailResponse,
  parseAdminOperationItemsResponse,
  parseAdminOperationsListResponse,
  parseApiKeyDeleteResponse,
  parseApiKeySecretWriteResponse,
  parseApiKeysListResponse,
  parseApiKeyUpdateResponse,
  parseBackupCreateResponse,
  parseBackupInspectResponse,
  parseBackupListResponse,
  parseBackupRestoreResponse,
  parseBackupSettingsResponse,
  parseBackupSettingsUpdateResponse,
  parseBackupUploadResponse,
  parseCallRecordDetailResponse,
  parseCallRecordsDeleteResponse,
  parseCallRecordsListResponse,
  parseChannelUsageResponse,
  parseChannelsResponse,
  parseDiagnosticImageResponse,
  parseGalleryDeleteGlobalTagResponse,
  parseGalleryImagesResponse,
  parseGalleryTagsResponse,
  parseGalleryUpdateTagsResponse,
  parseImageStorageNodesSettingsResponse,
  parseImageStorageSettingsResponse,
  parseImageStorageSettingsUpdateResponse,
  parseImageStorageSummaryResponse,
  parseImageTaskDetailResponse,
  parseImageTasksListResponse,
  parseLogsOverviewResponse,
  parseMediaSyncJobsResponse,
  parseModelCatalogResponse,
  parseMonitorRealtimeDetailResponse,
  parseMonitorRealtimeDetailWithMetaResponse,
  parseMonitorRealtimeResponse,
  parseOpaqueAccountIdsResponse,
  parseOverviewStatsResponse,
  parsePendingVerificationsResponse,
  parseProxyAggregateResponse,
  parseProxyGroupDeleteResponse,
  parseProxyGroupsListResponse,
  parseProxyGroupUpsertResponse,
  parseProxyProfileDeleteResponse,
  parseProxyProfilesListResponse,
  parseProxyProfileUpsertResponse,
  parseProxyRuntimeResponse,
  parseProxySettingsResponse,
  parseProxySettingsUpdateResponse,
  parseProxyTestResponse,
  parseResolvePendingVerificationResponse,
  parseRuntimeLogsResponse,
  parseSecurityIpPolicyResponse,
  parseSecurityIpPolicyUpdateResponse,
  parseStorageInfoResponse,
  parseStorageReconcileResponse,
  parseStorageRetentionRunResponse,
  parseStorageSyncHistoryResponse,
  parseStorageSyncRetryResponse,
  parseStorageSyncStatusResponse,
  parseSystemLogsDeleteResponse,
  parseSystemSettingsResponse,
  parseSystemSettingsUpdateResponse,
  parseSystemLogsResponse,
  parseTaskCancelResponse,
  parseTaskSnapshotResponse,
  parseTasksListResponse,
  parseWebdavTestResponse,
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
const PROXY_TEST_TIMEOUT_MS = 20_000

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

function wrapWriteSchemaError(message: string): ConsoleServiceError {
  return new ConsoleServiceError({
    kind: 'network_unknown',
    code: 'invalid_write_response',
    message,
    outcomeUnknown: true,
  })
}

function containsAsciiControlChar(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    if (code <= 0x1f || code === 0x7f) {
      return true
    }
  }
  return false
}

function assertValidOpaqueId(
  rawId: string,
  label: string,
  options?: { entityLabel?: string; code?: string },
): string {
  const trimmed = rawId.trim()
  const entityLabel = options?.entityLabel ?? '账号'
  const code = options?.code ?? 'invalid_account_id'
  if (
    !trimmed ||
    trimmed === '.' ||
    trimmed === '..' ||
    containsAsciiControlChar(rawId) ||
    looksLikeCredentialString(trimmed) ||
    containsEmbeddedCredential(trimmed)
  ) {
    throw new ConsoleServiceError({
      kind: 'validation',
      code,
      message: `${label}缺少有效的稳定不透明${entityLabel} ID。`,
      outcomeUnknown: false,
    })
  }
  return trimmed
}

function assertValidExpectedGeneration(
  generation: unknown,
  actionLabel: string,
): number {
  if (!isValidGeneration(generation)) {
    throw new ConsoleServiceError({
      kind: 'validation',
      code: 'invalid_expected_generation',
      message: `${actionLabel}缺少有效的当前同步版本，已阻止写入；请先刷新最新状态后再试。`,
      outcomeUnknown: false,
    })
  }
  return generation
}

function attachRequiredControlMeta(
  target: Record<string, unknown>,
  control: { expectedGeneration: number; idempotencyKey?: string },
  actionLabel: string,
): void {
  target.expected_generation = assertValidExpectedGeneration(
    control.expectedGeneration,
    actionLabel,
  )
  if (control.idempotencyKey && control.idempotencyKey.trim().length > 0) {
    target.idempotency_key = control.idempotencyKey.trim()
  }
}

function validateProxyNodeConcurrency(value: unknown, nodeLabel: string): number {
  if (
    typeof value !== 'number' ||
    !Number.isInteger(value) ||
    !Number.isSafeInteger(value) ||
    value < 0 ||
    value > MAX_PROXY_NODE_IMAGE_CONCURRENCY
  ) {
    throw new ConsoleServiceError({
      kind: 'validation',
      code: 'validation_error',
      message: `${nodeLabel}并发上限必须是 0–${MAX_PROXY_NODE_IMAGE_CONCURRENCY} 之间的整数（0 表示不限）。`,
      outcomeUnknown: false,
    })
  }
  return value
}

function validateProxyRotationMinutes(value: unknown): number {
  if (
    typeof value !== 'number' ||
    !Number.isFinite(value) ||
    value < 0 ||
    value > MAX_PROXY_ROTATION_MINUTES
  ) {
    throw new ConsoleServiceError({
      kind: 'validation',
      code: 'validation_error',
      message: `代理组轮换间隔必须是 0–${MAX_PROXY_ROTATION_MINUTES} 之间的非负数值。`,
      outcomeUnknown: false,
    })
  }
  return value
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
    if (
      looksLikeCredentialString(trimmed) ||
      containsEmbeddedCredential(trimmed)
    ) {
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

const VALID_ACCOUNT_JOB_ACTIONS = new Set<AccountJobAction>([
  'probe',
  'refresh',
  'enable',
  'disable',
  'group',
  'delete',
])

function assertValidAccountJobAction(action: unknown): AccountJobAction {
  if (
    typeof action !== 'string' ||
    !VALID_ACCOUNT_JOB_ACTIONS.has(action as AccountJobAction)
  ) {
    throw new ConsoleServiceError({
      kind: 'validation',
      code: 'invalid_request',
      message: '不支持的账号批量作业动作。',
      outcomeUnknown: false,
    })
  }
  return action as AccountJobAction
}

function serializeAccountJobScopeToWire(
  scope: AccountJobScope,
  actionLabel: string,
): Record<string, unknown> {
  if (scope.kind === 'single') {
    const safeId = assertValidOpaqueId(scope.accountId, actionLabel)
    return {
      kind: 'single',
      account_id: safeId,
    }
  }
  if (scope.kind === 'ids') {
    const ids = validateNonEmptyOpaqueIds(scope.accountIds, actionLabel)
    return {
      kind: 'ids',
      ids,
    }
  }
  if (scope.kind === 'filter') {
    const raw = scope.filter ?? {}
    const filter: Record<string, string> = {
      status_mode: raw.statusMode === 'stored' ? 'stored' : 'effective',
    }
    const channel = (raw.channel ?? raw.channelId)?.trim()
    if (channel && channel.toLowerCase() !== 'all') {
      filter.channel = channel
    }
    const sourceType = raw.sourceType?.trim()
    if (sourceType && sourceType.toLowerCase() !== 'all') {
      filter.source_type = sourceType
    }
    const status = raw.status?.trim()
    if (status && status.toLowerCase() !== 'all') {
      filter.status = status
    }
    const groupId = raw.groupId?.trim()
    if (groupId && groupId.toLowerCase() !== 'all') {
      filter.group_id = groupId
    }
    const keyword = raw.keyword?.trim()
    if (keyword) {
      if (
        looksLikeCredentialString(keyword) ||
        containsEmbeddedCredential(keyword)
      ) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'credential_search_forbidden',
          message:
            '不支持使用凭据原文作为筛选关键词，请改用账号邮箱、ID 或分组。',
          outcomeUnknown: false,
        })
      }
      filter.keyword = keyword
    }
    return {
      kind: 'filter',
      filter,
    }
  }
  throw new ConsoleServiceError({
    kind: 'validation',
    code: 'invalid_request',
    message: '账号批量作业范围仅支持 filter、ids 或 single。',
    outcomeUnknown: false,
  })
}

function isBroadFilterScopeForDelete(scope: AccountJobScope): {
  isAllPool: boolean
  isChannelOnly: boolean
} {
  if (scope.kind !== 'filter') {
    return { isAllPool: false, isChannelOnly: false }
  }
  const raw = scope.filter ?? {}
  const hasChannel = Boolean(
    (raw.channel && raw.channel.trim().toLowerCase() !== 'all') ||
      (raw.channelId && raw.channelId.trim().toLowerCase() !== 'all') ||
      (raw.sourceType && raw.sourceType.trim().toLowerCase() !== 'all'),
  )
  const hasNarrowFilter = Boolean(
    (raw.status && raw.status.trim().toLowerCase() !== 'all') ||
      (raw.groupId && raw.groupId.trim().toLowerCase() !== 'all') ||
      (raw.keyword && raw.keyword.trim().length > 0),
  )
  if (!hasChannel && !hasNarrowFilter) {
    return { isAllPool: true, isChannelOnly: false }
  }
  if (hasChannel && !hasNarrowFilter) {
    return { isAllPool: false, isChannelOnly: true }
  }
  return { isAllPool: false, isChannelOnly: false }
}

function serializeAccountJobParamsToWire(
  action: AccountJobAction,
  params: AccountJobParams | undefined,
  mode: 'preview' | 'submit',
): Record<string, unknown> | undefined {
  if (action === 'group') {
    const rawGroupId = params?.groupId?.trim() ?? ''
    const isClear =
      params?.clearGroup === true || rawGroupId === UNGROUPED_ACCOUNT_GROUP_ID
    if (isClear) {
      return { clear_group: true }
    }
    if (!rawGroupId) {
      throw new ConsoleServiceError({
        kind: 'validation',
        code: 'invalid_request',
        message: '分组作业必须指定目标分组或选择取消分组。',
        outcomeUnknown: false,
      })
    }
    return { group_id: rawGroupId }
  }

  if (action === 'delete') {
    if (mode === 'preview') {
      return undefined
    }
    if (params?.confirmDelete !== true) {
      throw new ConsoleServiceError({
        kind: 'validation',
        code: 'confirmation_required',
        message: '删除作业缺少显式确认标记，已中止提交。',
        outcomeUnknown: false,
      })
    }
    const out: Record<string, unknown> = {
      confirm_delete: true,
    }
    const phrase = params.confirmPhrase?.trim()
    if (phrase) {
      out.confirm_phrase = phrase
    }
    return out
  }

  return undefined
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
  // 数据源闭包级单飞锁：防并发双调导致单图诊断重复消耗上游额度
  let diagnosticImageInFlight = false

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
      const baseParams: Record<string, string | number> = {}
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

      if (channel) baseParams.channel = channel
      if (operation) baseParams.operation = operation
      if (model) baseParams.model = model
      if (status) baseParams.status = status
      if (traceId) baseParams.trace_id = traceId
      if (endpoint) baseParams.endpoint = endpoint
      if (
        typeof query?.limit === 'number' &&
        Number.isSafeInteger(query.limit) &&
        query.limit >= 1
      ) {
        baseParams.limit = Math.min(1000, query.limit)
      }
      if (
        typeof query?.offset === 'number' &&
        Number.isSafeInteger(query.offset) &&
        query.offset >= 0
      ) {
        baseParams.offset = query.offset
      }

      const wantsDashboard = query?.view === 'dashboard'
      const requestParams: Record<string, string | number> = { ...baseParams }
      if (wantsDashboard) {
        requestParams.view = 'dashboard'
        if (query?.rangeSeconds === 300 || query?.rangeSeconds === 900) {
          requestParams.range_seconds = query.rangeSeconds
        }
      }

      let res
      try {
        res = await authRuntime.protectedGet('/api/monitor/realtime', {
          query: requestParams,
          signal,
        })
      } catch (err) {
        // 仅当显式请求 view=dashboard 且旧服务端返回明确 HTTP 400 时，执行一次只读兼容降级重试；
        // 严禁对 401/403/503/网络错误或非 dashboard 请求回退重试。
        if (
          wantsDashboard &&
          !signal?.aborted &&
          err instanceof ConsoleServiceError &&
          err.status === 400
        ) {
          res = await authRuntime.protectedGet('/api/monitor/realtime', {
            query: baseParams,
            signal,
          })
        } else {
          throw err
        }
      }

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

    getMonitorCallDetailWithMeta: async (
      callId: string,
      options?: { view?: 'dashboard' },
      signal?: AbortSignal,
    ): Promise<MonitorCallDetailResult> => {
      const trimmedId = callId.trim()
      if (!trimmedId) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_call_id',
          message: '缺少有效的调用 ID。',
          outcomeUnknown: false,
        })
      }

      const wantsDashboard = options?.view === 'dashboard'
      const detailPath = `/api/monitor/realtime/${encodeURIComponent(trimmedId)}`

      try {
        let res
        try {
          res = await authRuntime.protectedGet(detailPath, {
            ...(wantsDashboard ? { query: { view: 'dashboard' } } : {}),
            signal,
          })
        } catch (err) {
          // 仅当显式请求 view=dashboard 且旧服务端返回明确 HTTP 400 时，执行一次只读兼容降级重试；
          // 严禁对 401/403/404/503/网络错误回退重试。
          if (
            wantsDashboard &&
            !signal?.aborted &&
            err instanceof ConsoleServiceError &&
            err.status === 400
          ) {
            res = await authRuntime.protectedGet(detailPath, { signal })
          } else {
            throw err
          }
        }
        try {
          return parseMonitorRealtimeDetailWithMetaResponse(res.data)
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
      if (
        trimmedSearch.length > 0 &&
        (looksLikeCredentialString(trimmedSearch) ||
          containsEmbeddedCredential(trimmedSearch))
      ) {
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
        ...(projected.generation !== undefined
          ? { generation: projected.generation }
          : {}),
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
      if (
        trimmedSearch.length > 0 &&
        (looksLikeCredentialString(trimmedSearch) ||
          containsEmbeddedCredential(trimmedSearch))
      ) {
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
      if (input.notes !== undefined) body.notes = input.notes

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

    // -----------------------------------------------------------------------
    // F3 应用 API 密钥管理（/api/keys*）
    // -----------------------------------------------------------------------

    listApiKeys: async (signal?: AbortSignal): Promise<ApiKeyListSnapshot> => {
      const res = await authRuntime.protectedGet('/api/keys', { signal })
      try {
        return parseApiKeysListResponse(res.data)
      } catch {
        throw wrapSchemaError('应用 API 密钥列表响应格式异常，请稍后重试。')
      }
    },

    createApiKey: async (
      input: ApiKeyCreateInput,
      signal?: AbortSignal,
    ): Promise<ApiKeyMutationResult> => {
      const body: Record<string, unknown> = {}
      attachRequiredControlMeta(body, input, '创建应用密钥')

      if (input.name !== undefined) {
        body.name = input.name
      }
      if (input.enabled !== undefined) {
        body.enabled = input.enabled
      }
      if (input.allowedChannels !== undefined) {
        // 严禁以空数组 [] 作为新建拒绝全部的误扩权输入（后端会将新建 [] 归一为不限）
        if (
          Array.isArray(input.allowedChannels) &&
          input.allowedChannels.length === 0
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: '创建密钥时至少选择一个允许渠道，或明确选择“全部渠道”。',
            outcomeUnknown: false,
          })
        }
        body.allowed_channels =
          input.allowedChannels === null ? null : [...input.allowedChannels]
      }
      if (input.allowedRoutes !== undefined) {
        body.allowed_routes =
          input.allowedRoutes === null ? null : [...input.allowedRoutes]
      }
      if (input.ipAllow !== undefined) {
        body.ip_allow = [...input.ipAllow]
      }
      if (input.ipDeny !== undefined) {
        body.ip_deny = [...input.ipDeny]
      }

      const res = await authRuntime.protectedPost('/api/keys', {
        body,
        signal,
      })
      try {
        return parseApiKeySecretWriteResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '创建应用密钥响应格式异常，无法确认是否已签发，请刷新密钥列表核实，切勿重复创建。',
        )
      }
    },

    updateApiKey: async (
      id: string,
      input: ApiKeyUpdateInput,
      signal?: AbortSignal,
    ): Promise<ApiKeyMutationResult> => {
      const safeId = assertValidOpaqueId(id, '更新应用密钥', {
        entityLabel: '应用密钥',
        code: 'invalid_key_id',
      })
      const body: Record<string, unknown> = {}
      attachRequiredControlMeta(body, input, '更新应用密钥')

      let hasMutableField = false
      if (input.name !== undefined) {
        body.name = input.name
        hasMutableField = true
      }
      if (input.enabled !== undefined) {
        body.enabled = input.enabled
        hasMutableField = true
      }
      if (input.allowedChannels !== undefined) {
        // 严禁以空数组 [] 保存，避免经 Go ValidateAllowedChannels 意外将受限密钥放宽为全部渠道
        if (
          Array.isArray(input.allowedChannels) &&
          input.allowedChannels.length === 0
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: '不允许以空渠道数组保存；请选择至少一个渠道或显式设为全部渠道',
            outcomeUnknown: false,
          })
        }
        body.allowed_channels =
          input.allowedChannels === null ? null : [...input.allowedChannels]
        hasMutableField = true
      }
      if (input.allowedRoutes !== undefined) {
        body.allowed_routes =
          input.allowedRoutes === null ? null : [...input.allowedRoutes]
        hasMutableField = true
      }
      if (input.ipAllow !== undefined) {
        body.ip_allow = [...input.ipAllow]
        hasMutableField = true
      }
      if (input.ipDeny !== undefined) {
        body.ip_deny = [...input.ipDeny]
        hasMutableField = true
      }

      if (!hasMutableField) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '未检测到任何需要更新的字段，请修改后再保存。',
          outcomeUnknown: false,
        })
      }

      const res = await authRuntime.protectedRequest(
        `/api/keys/${encodeURIComponent(safeId)}`,
        {
          method: 'PATCH',
          body,
          signal,
        },
      )
      try {
        return parseApiKeyUpdateResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '更新应用密钥响应格式异常，无法确认是否已生效，请刷新列表核实状态。',
        )
      }
    },

    rotateApiKey: async (
      id: string,
      input: ApiKeyWriteControlInput,
      signal?: AbortSignal,
    ): Promise<ApiKeyMutationResult> => {
      const safeId = assertValidOpaqueId(id, '轮换应用密钥', {
        entityLabel: '应用密钥',
        code: 'invalid_key_id',
      })
      const body: Record<string, unknown> = {}
      attachRequiredControlMeta(body, input, '轮换应用密钥')

      const res = await authRuntime.protectedPost(
        `/api/keys/${encodeURIComponent(safeId)}/rotate`,
        {
          body,
          signal,
        },
      )
      try {
        return parseApiKeySecretWriteResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '轮换应用密钥响应格式异常，无法确认旧凭据是否已失效，请刷新列表核实后再操作。',
        )
      }
    },

    deleteApiKey: async (
      id: string,
      input: ApiKeyWriteControlInput,
      signal?: AbortSignal,
    ): Promise<ApiKeyDeleteResult> => {
      const safeId = assertValidOpaqueId(id, '删除应用密钥', {
        entityLabel: '应用密钥',
        code: 'invalid_key_id',
      })
      const body: Record<string, unknown> = {}
      attachRequiredControlMeta(body, input, '删除应用密钥')

      const res = await authRuntime.protectedDelete(
        `/api/keys/${encodeURIComponent(safeId)}`,
        {
          body,
          signal,
        },
      )
      try {
        return parseApiKeyDeleteResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '删除应用密钥响应格式异常，无法确认删除结果，请刷新列表核实状态。',
        )
      }
    },

    // -----------------------------------------------------------------------
    // F3 代理池与出口配置管理（/api/proxy* & /api/settings 代理切片）
    // -----------------------------------------------------------------------

    getProxyAggregate: async (
      signal?: AbortSignal,
    ): Promise<ProxyAggregateSnapshot> => {
      const res = await authRuntime.protectedGet('/api/proxy', { signal })
      try {
        return parseProxyAggregateResponse(res.data)
      } catch {
        throw wrapSchemaError('代理聚合状态响应格式异常，请稍后重试。')
      }
    },

    getProxyRuntime: async (
      signal?: AbortSignal,
    ): Promise<ProxyRuntimeSnapshot> => {
      const res = await authRuntime.protectedGet('/api/proxy/runtime', {
        signal,
      })
      try {
        return parseProxyRuntimeResponse(res.data)
      } catch {
        throw wrapSchemaError('代理运行态响应格式异常，请稍后重试。')
      }
    },

    listProxyGroups: async (
      signal?: AbortSignal,
    ): Promise<ProxyGroupsListSnapshot> => {
      const res = await authRuntime.protectedGet('/api/proxy/groups', {
        signal,
      })
      try {
        return parseProxyGroupsListResponse(res.data)
      } catch {
        throw wrapSchemaError('代理组列表响应格式异常，请稍后重试。')
      }
    },

    saveProxyGroup: async (
      input: ProxyGroupSaveInput,
      signal?: AbortSignal,
    ): Promise<ProxyGroupSaveResult> => {
      const trimmedName = input.name.trim()
      if (!trimmedName) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '代理组名称不能为空。',
          outcomeUnknown: false,
        })
      }
      const rotationMinutes = validateProxyRotationMinutes(
        input.rotationIntervalMinutes,
      )
      const wireNodes = input.nodes.map((node, index) => {
        const limit = validateProxyNodeConcurrency(
          node.imageConcurrencyLimit,
          `第 ${index + 1} 个代理节点`,
        )
        const wireNode: Record<string, unknown> = {
          name: (node.name ?? '').trim(),
          url: node.url.trim(),
          enabled: Boolean(node.enabled),
          image_concurrency_limit: limit,
          notes: (node.notes ?? '').trim(),
        }
        if (node.id && node.id.trim().length > 0) {
          wireNode.id = node.id.trim()
        }
        return wireNode
      })

      const body: Record<string, unknown> = {
        name: trimmedName,
        strategy: input.strategy,
        rotation_interval_minutes: rotationMinutes,
        enabled: Boolean(input.enabled),
        notes: input.notes.trim(),
        nodes: wireNodes,
      }
      if (input.id && input.id.trim().length > 0) {
        body.id = input.id.trim()
      }
      if (input.createOnly === true) {
        body.create_only = true
      }
      attachRequiredControlMeta(body, input, '保存代理组')

      const res = await authRuntime.protectedPost('/api/proxy/groups', {
        body,
        signal,
      })
      try {
        return parseProxyGroupUpsertResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '保存代理组响应格式异常，无法确认是否已生效，请刷新代理组列表核实。',
        )
      }
    },

    deleteProxyGroup: async (
      groupId: string,
      input: ProxyWriteControlInput,
      signal?: AbortSignal,
    ): Promise<ProxyGroupDeleteResult> => {
      const safeId = assertValidOpaqueId(groupId, '删除代理组', {
        entityLabel: '代理组',
        code: 'invalid_proxy_id',
      })
      const body: Record<string, unknown> = {}
      attachRequiredControlMeta(body, input, '删除代理组')

      const res = await authRuntime.protectedDelete(
        `/api/proxy/groups/${encodeURIComponent(safeId)}`,
        {
          body,
          signal,
        },
      )
      try {
        return parseProxyGroupDeleteResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '删除代理组响应格式异常，无法确认删除结果，请刷新代理组列表核实。',
        )
      }
    },

    listProxyProfiles: async (
      signal?: AbortSignal,
    ): Promise<ProxyProfilesListSnapshot> => {
      const res = await authRuntime.protectedGet('/api/proxy/profiles', {
        signal,
      })
      try {
        return parseProxyProfilesListResponse(res.data)
      } catch {
        throw wrapSchemaError('命名代理配置列表响应格式异常，请稍后重试。')
      }
    },

    saveProxyProfile: async (
      input: ProxyProfileSaveInput,
      signal?: AbortSignal,
    ): Promise<ProxyProfileSaveResult> => {
      const trimmedName = input.name.trim()
      if (!trimmedName) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '命名代理配置名称不能为空。',
          outcomeUnknown: false,
        })
      }
      const body: Record<string, unknown> = {
        name: trimmedName,
        proxy: input.proxy.trim(),
        no_proxy: (input.noProxy ?? '').trim(),
        enabled: Boolean(input.enabled),
        notes: (input.notes ?? '').trim(),
      }
      if (input.id && input.id.trim().length > 0) {
        body.id = input.id.trim()
      }
      if (input.createOnly === true) {
        body.create_only = true
      }
      attachRequiredControlMeta(body, input, '保存命名代理配置')

      const res = await authRuntime.protectedPost('/api/proxy/profiles', {
        body,
        signal,
      })
      try {
        return parseProxyProfileUpsertResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '保存命名代理配置响应格式异常，无法确认是否已生效，请刷新列表核实。',
        )
      }
    },

    deleteProxyProfile: async (
      profileId: string,
      input: ProxyWriteControlInput,
      signal?: AbortSignal,
    ): Promise<ProxyProfileDeleteResult> => {
      const safeId = assertValidOpaqueId(profileId, '删除命名代理配置', {
        entityLabel: '命名代理配置',
        code: 'invalid_proxy_id',
      })
      const body: Record<string, unknown> = {}
      attachRequiredControlMeta(body, input, '删除命名代理配置')

      const res = await authRuntime.protectedDelete(
        `/api/proxy/profiles/${encodeURIComponent(safeId)}`,
        {
          body,
          signal,
        },
      )
      try {
        return parseProxyProfileDeleteResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '删除命名代理配置响应格式异常，无法确认删除结果，请刷新列表核实。',
        )
      }
    },

    getProxySettings: async (
      signal?: AbortSignal,
    ): Promise<ProxySettingsSnapshot> => {
      const res = await authRuntime.protectedGet('/api/settings', { signal })
      try {
        return parseProxySettingsResponse(res.data)
      } catch {
        throw wrapSchemaError('代理出口设置响应格式异常，请稍后重试。')
      }
    },

    updateProxySettings: async (
      input: ProxySettingsUpdateInput,
      signal?: AbortSignal,
    ): Promise<ProxySettingsUpdateResult> => {
      const patch: Record<string, string> = {}
      if (input.proxy !== undefined) {
        patch.proxy = input.proxy.trim()
      }
      if (input.fallbackProxy !== undefined) {
        patch.fallback_proxy = input.fallbackProxy.trim()
      }
      if (Object.keys(patch).length === 0) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '未检测到任何出口配置改动，请修改后再保存。',
          outcomeUnknown: false,
        })
      }
      if (
        (patch.proxy !== undefined && patch.proxy.includes('[REDACTED]@')) ||
        (patch.fallback_proxy !== undefined &&
          patch.fallback_proxy.includes('[REDACTED]@'))
      ) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'masked_value_requires_full_replacement',
          message: '已遮罩的代理地址不支持局部修改，请保留原值或输入完整新地址',
          outcomeUnknown: false,
        })
      }

      const body: Record<string, unknown> = {
        patch,
      }
      attachRequiredControlMeta(body, input, '保存代理出口配置')

      const res = await authRuntime.protectedPost('/api/settings', {
        body,
        signal,
      })
      try {
        return parseProxySettingsUpdateResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '保存代理出口配置响应格式异常，无法确认是否已生效，请刷新设置核实状态。',
        )
      }
    },

    testProxyConnectivity: async (
      input: ProxyTestInput,
      signal?: AbortSignal,
    ): Promise<ProxyTestResult> => {
      const proxyUrl = input.proxyUrl?.trim() ?? ''
      const profileId = input.profileId?.trim() ?? ''
      const groupId = input.groupId?.trim() ?? ''
      const nodeId = input.nodeId?.trim() ?? ''
      const egress = input.egress?.trim() ?? ''

      const locatorCount =
        (proxyUrl ? 1 : 0) +
        (profileId ? 1 : 0) +
        (groupId ? 1 : 0) +
        (egress ? 1 : 0)
      if (locatorCount === 0) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '请指定待测代理地址、命名代理、代理组或默认出口。',
          outcomeUnknown: false,
        })
      }
      if (locatorCount > 1) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '代理探测目标互斥，请仅指定一种定位方式。',
          outcomeUnknown: false,
        })
      }
      if (nodeId && !groupId) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '指定节点探测时必须同时提供代理组 ID。',
          outcomeUnknown: false,
        })
      }

      const body: Record<string, unknown> = {}
      if (proxyUrl) {
        if (proxyUrl.toLowerCase().includes('[redacted]')) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'masked_value_requires_full_replacement',
            message: '代理地址包含脱敏占位，请输入完整的代理地址后再测试。',
            outcomeUnknown: false,
          })
        }
        body.proxy_url = proxyUrl
      } else if (profileId) {
        body.profile_id = profileId
      } else if (groupId) {
        body.group_id = groupId
        if (nodeId) {
          body.node_id = nodeId
        }
      } else if (egress) {
        if (egress !== 'default') {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_request',
            message: '默认出口探测仅支持 default 模式。',
            outcomeUnknown: false,
          })
        }
        body.egress = 'default'
      }

      const targetUrl = input.targetUrl?.trim() ?? ''
      if (targetUrl) {
        body.target_url = targetUrl
      }
      if (input.timeoutMs !== undefined) {
        if (
          typeof input.timeoutMs !== 'number' ||
          !Number.isFinite(input.timeoutMs) ||
          !Number.isSafeInteger(input.timeoutMs) ||
          input.timeoutMs < 1000 ||
          input.timeoutMs > 15000
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_request',
            message: '探测超时时间必须为 1000 至 15000 毫秒之间的整数。',
            outcomeUnknown: false,
          })
        }
        body.timeout_ms = input.timeoutMs
      }

      const res = await authRuntime.protectedPost('/api/proxy/test', {
        body,
        timeoutMs: PROXY_TEST_TIMEOUT_MS,
        signal,
      })
      try {
        return parseProxyTestResponse(res.data)
      } catch {
        throw wrapSchemaError('代理连通性探测响应格式异常，请稍后重试。')
      }
    },

    // -----------------------------------------------------------------------
    // F4 系统日志与运行日志（/api/logs、/api/logs/delete、/api/runtime-logs）
    // -----------------------------------------------------------------------

    listSystemLogs: async (
      query?: SystemLogsQuery,
      signal?: AbortSignal,
    ): Promise<SystemLogsResponse> => {
      const params: Record<string, string | number> = {}
      const trimmedType = query?.type?.trim().toLowerCase() ?? ''
      if (trimmedType && trimmedType !== 'all') {
        params.type = trimmedType
      }
      const trimmedChannel = query?.channel?.trim().toLowerCase() ?? ''
      if (trimmedChannel && trimmedChannel !== 'all') {
        params.channel = trimmedChannel
      }
      const trimmedStatus = query?.status?.trim().toLowerCase() ?? ''
      if (trimmedStatus && trimmedStatus !== 'all') {
        params.status = trimmedStatus
      }
      const trimmedEndpoint = query?.endpoint?.trim() ?? ''
      if (trimmedEndpoint) params.endpoint = trimmedEndpoint
      const trimmedModel = query?.model?.trim() ?? ''
      if (trimmedModel) params.model = trimmedModel
      const trimmedAccount = query?.account?.trim() ?? ''
      if (trimmedAccount) params.account = trimmedAccount
      const trimmedConv = query?.conversationId?.trim() ?? ''
      if (trimmedConv) params.conversation_id = trimmedConv
      const trimmedSearch = query?.search?.trim() ?? ''
      if (trimmedSearch) params.search = trimmedSearch
      const trimmedStart = query?.startDate?.trim() ?? ''
      if (trimmedStart) params.start_date = trimmedStart
      const trimmedEnd = query?.endDate?.trim() ?? ''
      if (trimmedEnd) params.end_date = trimmedEnd

      if (
        typeof query?.limit === 'number' &&
        Number.isSafeInteger(query.limit) &&
        query.limit >= 1
      ) {
        params.limit = Math.min(20_000, query.limit)
      }
      if (
        typeof query?.offset === 'number' &&
        Number.isSafeInteger(query.offset) &&
        query.offset >= 0
      ) {
        params.offset = query.offset
      }

      const res = await authRuntime.protectedGet('/api/logs', {
        query: params,
        signal,
      })
      try {
        return parseSystemLogsResponse(res.data)
      } catch {
        throw wrapSchemaError('系统日志列表响应格式异常，请稍后重试。')
      }
    },

    deleteSystemLogs: async (
      input: SystemLogsDeleteInput,
      signal?: AbortSignal,
    ): Promise<SystemLogsDeleteResult> => {
      if (!Array.isArray(input?.ids) || input.ids.length === 0) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'empty_log_ids',
          message: '请至少选择一条具备服务端真实 ID 的日志记录后再删除。',
          outcomeUnknown: false,
        })
      }

      const seen = new Set<string>()
      const cleanIds: string[] = []
      for (const raw of input.ids) {
        if (typeof raw !== 'string') continue
        const trimmed = raw.trim()
        if (
          !trimmed ||
          containsAsciiControlChar(raw) ||
          looksLikeCredentialString(trimmed) ||
          containsEmbeddedCredential(trimmed)
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_log_id',
            message: '删除目标包含无效日志 ID，已中止删除。',
            outcomeUnknown: false,
          })
        }
        if (!seen.has(trimmed)) {
          seen.add(trimmed)
          cleanIds.push(trimmed)
        }
      }
      if (cleanIds.length === 0) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'empty_log_ids',
          message: '请至少选择一条具备服务端真实 ID 的日志记录后再删除。',
          outcomeUnknown: false,
        })
      }

      // 无 generation 时绝不虚构 expected_generation
      const body: Record<string, unknown> = { ids: cleanIds }
      attachWriteMeta(body, input)

      const res = await authRuntime.protectedPost('/api/logs/delete', {
        body,
        signal,
      })
      try {
        return parseSystemLogsDeleteResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '删除日志响应格式异常，无法确认是否已生效，请刷新日志列表核实。',
        )
      }
    },

    listRuntimeLogs: async (
      query?: RuntimeLogsQuery,
      signal?: AbortSignal,
    ): Promise<RuntimeLogsResponse> => {
      const params: Record<string, string | number> = {}
      const trimmedLevel = query?.level?.trim().toLowerCase() ?? ''
      if (trimmedLevel && trimmedLevel !== 'all') {
        params.level = trimmedLevel
      }
      const trimmedSource = query?.source?.trim() ?? ''
      if (trimmedSource && trimmedSource.toLowerCase() !== 'all') {
        params.source = trimmedSource
      }
      const trimmedSearch = query?.search?.trim() ?? ''
      if (trimmedSearch) params.search = trimmedSearch
      if (
        typeof query?.limit === 'number' &&
        Number.isSafeInteger(query.limit) &&
        query.limit >= 1
      ) {
        params.limit = Math.min(2000, query.limit)
      }
      if (
        typeof query?.offset === 'number' &&
        Number.isSafeInteger(query.offset) &&
        query.offset >= 0
      ) {
        params.offset = query.offset
      }

      const res = await authRuntime.protectedGet('/api/runtime-logs', {
        query: params,
        signal,
      })
      try {
        return parseRuntimeLogsResponse(res.data)
      } catch {
        throw wrapSchemaError('运行日志响应格式异常，请稍后重试。')
      }
    },

    // -----------------------------------------------------------------------
    // F4 图片任务（/api/image-tasks、/api/image-tasks/{id}）
    // -----------------------------------------------------------------------

    listImageTasks: async (
      query?: ImageTasksQuery,
      signal?: AbortSignal,
    ): Promise<ImageTasksListResponse> => {
      const params: Record<string, string | number> = {}
      const rawTaskId = query?.taskId?.trim() ?? ''
      if (rawTaskId.length > 0) {
        if (!isValidOpsTaskId(rawTaskId)) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_task_id',
            message:
              '任务 ID 格式无效，仅允许 1–128 位字母、数字及 _ . : -，且不能为 . 或包含 ..',
            outcomeUnknown: false,
          })
        }
        params.task_id = rawTaskId
      }

      const trimmedChannel = query?.channel?.trim().toLowerCase() ?? ''
      if (trimmedChannel && trimmedChannel !== 'all') {
        params.channel = trimmedChannel
      }
      const trimmedStatus = query?.status?.trim().toLowerCase() ?? ''
      if (trimmedStatus && trimmedStatus !== 'all') {
        params.status = trimmedStatus
      }
      const trimmedStart = query?.startDate?.trim() ?? ''
      if (trimmedStart) params.start_date = trimmedStart
      const trimmedEnd = query?.endDate?.trim() ?? ''
      if (trimmedEnd) params.end_date = trimmedEnd

      if (
        typeof query?.page === 'number' &&
        Number.isSafeInteger(query.page) &&
        query.page >= 1
      ) {
        params.page = query.page
      }
      if (
        query?.pageSize === 20 ||
        query?.pageSize === 50 ||
        query?.pageSize === 100 ||
        query?.pageSize === 200 ||
        query?.pageSize === 500
      ) {
        params.page_size = query.pageSize
      }

      const res = await authRuntime.protectedGet('/api/image-tasks', {
        query: params,
        signal,
      })
      let parsed: ImageTasksListResponse
      try {
        parsed = parseImageTasksListResponse(res.data)
      } catch {
        throw wrapSchemaError('图片任务列表响应格式异常，请稍后重试。')
      }

      // 精确 taskId 查询强制校验唯一性（至多 1 条）与大小写精确匹配，重复或错配立即拒显
      if (
        rawTaskId.length > 0 &&
        (parsed.items.length > 1 ||
          parsed.items.some((item) => item.taskId !== rawTaskId))
      ) {
        throw new ConsoleServiceError({
          kind: 'server_error',
          code: 'task_id_mismatch',
          message: '图片任务精确查询返回了重复或不匹配的记录，已拒绝展示。',
          outcomeUnknown: false,
        })
      }

      return parsed
    },

    getImageTaskDetail: async (
      taskId: string,
      signal?: AbortSignal,
    ): Promise<ImageTaskDetailResponse> => {
      const cleanTaskId = taskId.trim()
      if (!isValidOpsTaskId(cleanTaskId)) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_task_id',
          message:
            '任务 ID 格式无效，仅允许 1–128 位字母、数字及 _ . : -，且不能为 . 或包含 ..',
          outcomeUnknown: false,
        })
      }

      const res = await authRuntime.protectedGet(
        `/api/image-tasks/${encodeURIComponent(cleanTaskId)}`,
        { signal },
      )
      let parsed: ImageTaskDetailResponse
      try {
        parsed = parseImageTaskDetailResponse(res.data)
      } catch {
        throw wrapSchemaError('图片任务详情响应格式异常，请稍后重试。')
      }

      // 严格核对精确任务 ID（大小写敏感），错配直接拒显
      if (parsed.item.taskId !== cleanTaskId) {
        throw new ConsoleServiceError({
          kind: 'server_error',
          code: 'task_id_mismatch',
          message: '返回的图片任务 ID 与请求目标不一致，已拒绝展示。',
          outcomeUnknown: false,
        })
      }

      return parsed
    },

    // -----------------------------------------------------------------------
    // F4 图库、单图标签与多副本存储运维（/api/images* & /api/settings 节点切片）
    // -----------------------------------------------------------------------

    listGalleryImages: async (
      query: GalleryImagesQuery,
      signal?: AbortSignal,
    ): Promise<GalleryImagesResponse> => {
      // 严禁 limit=0 触发服务端全量拉取，强制要求正整数分页上限
      if (
        typeof query?.limit !== 'number' ||
        !Number.isSafeInteger(query.limit) ||
        query.limit <= 0
      ) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_limit',
          message: '图库分页查询必须传入正整数 limit，禁止传 0 拉取全量。',
          outcomeUnknown: false,
        })
      }

      const params: Record<string, string | number> = {
        limit: Math.min(500, query.limit),
        offset:
          typeof query.offset === 'number' &&
          Number.isSafeInteger(query.offset) &&
          query.offset >= 0
            ? query.offset
            : 0,
      }
      const trimmedChannel = query.channel?.trim().toLowerCase() ?? ''
      if (trimmedChannel && trimmedChannel !== 'all') {
        params.channel = trimmedChannel
      }
      const trimmedStart = query.startDate?.trim() ?? ''
      if (trimmedStart) params.start_date = trimmedStart
      const trimmedEnd = query.endDate?.trim() ?? ''
      if (trimmedEnd) params.end_date = trimmedEnd
      const trimmedSearch = query.search?.trim() ?? ''
      if (trimmedSearch) params.search = trimmedSearch
      const trimmedTag = query.tag?.trim() ?? ''
      if (trimmedTag && trimmedTag.toLowerCase() !== 'all') {
        params.tag = trimmedTag
      }
      if (query.mediaType && query.mediaType !== 'all') {
        params.media_type = query.mediaType
      }

      const res = await authRuntime.protectedGet('/api/images', {
        query: params,
        signal,
      })
      try {
        return parseGalleryImagesResponse(res.data)
      } catch {
        throw wrapSchemaError('图库列表响应格式异常，请稍后重试。')
      }
    },

    listGalleryTags: async (
      signal?: AbortSignal,
    ): Promise<GalleryTagsResponse> => {
      const res = await authRuntime.protectedGet('/api/images/tags', { signal })
      try {
        return parseGalleryTagsResponse(res.data)
      } catch {
        throw wrapSchemaError('图库标签列表响应格式异常，请稍后重试。')
      }
    },

    updateGalleryImageTags: async (
      input: GalleryUpdateTagsInput,
      signal?: AbortSignal,
    ): Promise<GalleryUpdateTagsResult> => {
      const cleanPath = input.path.trim()
      if (
        !cleanPath ||
        cleanPath === '.' ||
        cleanPath === '..' ||
        cleanPath.includes('..') ||
        containsAsciiControlChar(input.path)
      ) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_image_path',
          message: '缺少有效的图片相对路径（rel），已阻止标签写入。',
          outcomeUnknown: false,
        })
      }
      if (!Array.isArray(input.tags)) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: 'tags 必须为字符串数组（空数组表示清空标签）。',
          outcomeUnknown: false,
        })
      }

      const cleanTags: string[] = []
      const seenTags = new Set<string>()
      for (const rawTag of input.tags) {
        if (typeof rawTag !== 'string') continue
        const trimmed = rawTag.trim()
        if (!trimmed || seenTags.has(trimmed)) continue
        seenTags.add(trimmed)
        cleanTags.push(trimmed)
      }

      const body: Record<string, unknown> = {
        path: cleanPath,
        tags: cleanTags,
      }
      attachWriteMeta(body, input)

      const res = await authRuntime.protectedPost('/api/images/tags', {
        body,
        signal,
      })
      try {
        return parseGalleryUpdateTagsResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '保存图片标签响应格式异常，无法确认是否已生效，请刷新图库核实。',
        )
      }
    },

    deleteGalleryGlobalTag: async (
      input: GalleryDeleteGlobalTagInput,
      signal?: AbortSignal,
    ): Promise<GalleryDeleteGlobalTagResult> => {
      const cleanTag = input.tag.trim()
      if (
        !cleanTag ||
        cleanTag === '.' ||
        cleanTag === '..' ||
        containsAsciiControlChar(input.tag)
      ) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '待删除的全局标签名不能为空或包含非法字符。',
          outcomeUnknown: false,
        })
      }

      const body: Record<string, unknown> = {}
      attachWriteMeta(body, input)
      const hasBody = Object.keys(body).length > 0

      const res = await authRuntime.protectedDelete(
        `/api/images/tags/${encodeURIComponent(cleanTag)}`,
        {
          ...(hasBody ? { body } : {}),
          signal,
        },
      )
      try {
        return parseGalleryDeleteGlobalTagResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '全局删除标签响应格式异常，无法确认是否已生效，请刷新标签列表核实。',
        )
      }
    },

    getImageStorageSummary: async (
      signal?: AbortSignal,
    ): Promise<ImageStorageSummary> => {
      const res = await authRuntime.protectedGet('/api/images/storage', {
        signal,
      })
      try {
        return parseImageStorageSummaryResponse(res.data)
      } catch {
        throw wrapSchemaError('图库存储统计响应格式异常，请稍后重试。')
      }
    },

    getImageStorageNodes: async (
      signal?: AbortSignal,
    ): Promise<ImageStorageNodesSnapshot> => {
      // 独立只读白名单投影 config.image_storage.{default_node_id, nodes:[{id,name,enabled}]}，绝不触碰或放宽代理配置投影
      const res = await authRuntime.protectedGet('/api/settings', { signal })
      try {
        return parseImageStorageNodesSettingsResponse(res.data)
      } catch {
        throw wrapSchemaError('存储节点配置切片响应格式异常，请稍后重试。')
      }
    },

    getStorageSyncStatus: async (
      options?: { batchId?: string },
      signal?: AbortSignal,
    ): Promise<StorageSyncStatusSnapshot> => {
      const batchId = options?.batchId?.trim() ?? ''
      const res = await authRuntime.protectedGet('/api/images/sync/status', {
        ...(batchId ? { query: { batch_id: batchId } } : {}),
        signal,
      })
      try {
        return parseStorageSyncStatusResponse(res.data)
      } catch {
        throw wrapSchemaError('存储同步队列状态响应格式异常，请稍后重试。')
      }
    },

    startStorageSyncHistory: async (
      input?: StorageSyncHistoryInput,
      signal?: AbortSignal,
    ): Promise<StorageSyncHistoryResult> => {
      const nodeId = input?.nodeId?.trim() ?? ''
      const body: Record<string, unknown> = nodeId ? { node_id: nodeId } : {}
      const res = await authRuntime.protectedPost('/api/images/sync/history', {
        body,
        signal,
      })
      try {
        return parseStorageSyncHistoryResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '历史补传入队响应格式异常，无法确认是否已入队，请刷新同步状态核实。',
        )
      }
    },

    retryStorageSync: async (
      input: StorageSyncRetryInput,
      signal?: AbortSignal,
    ): Promise<StorageSyncRetryResult> => {
      let body: Record<string, unknown>

      if (input.mode === 'jobs') {
        const cleaned = Array.from(
          new Set(
            (input.jobIds ?? [])
              .filter((id): id is string => typeof id === 'string')
              .map((id) => id.trim())
              .filter((id) => id.length > 0 && !containsAsciiControlChar(id)),
          ),
        )
        if (cleaned.length === 0) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'empty_retry_target',
            message:
              '按作业重试必须提供至少一个有效的作业编号，已阻止意外扩大为全量重试。',
            outcomeUnknown: false,
          })
        }
        body = { job_ids: cleaned }
      } else if (input.mode === 'rels') {
        const cleaned = Array.from(
          new Set(
            (input.rels ?? [])
              .filter((rel): rel is string => typeof rel === 'string')
              .map((rel) => rel.trim())
              .filter((rel) => rel.length > 0 && !containsAsciiControlChar(rel)),
          ),
        )
        if (cleaned.length === 0) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'empty_retry_target',
            message:
              '按图片重试必须提供至少一个有效的相对路径 rel，已阻止意外扩大为全量重试。',
            outcomeUnknown: false,
          })
        }
        body = { rels: cleaned }
      } else if (input.mode === 'all') {
        if (input.confirmAll !== true) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'confirm_all_required',
            message: '全量重试失败补传任务必须显式确认（confirmAll=true）。',
            outcomeUnknown: false,
          })
        }
        body = {}
      } else {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_retry_mode',
          message: '不支持的重试模式，已中止提交。',
          outcomeUnknown: false,
        })
      }

      const res = await authRuntime.protectedPost('/api/images/sync/retry', {
        body,
        signal,
      })
      try {
        return parseStorageSyncRetryResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '重试补传响应格式异常，无法确认是否已重新入队，请刷新同步状态核实。',
        )
      }
    },

    reconcileImageStorage: async (
      input: StorageReconcileInput,
      signal?: AbortSignal,
    ): Promise<StorageReconcileResult> => {
      const verifyRemote = input.verifyRemote === true
      const body: Record<string, unknown> = {
        verify_remote: verifyRemote,
      }
      const trimmedNodeId = input.nodeId?.trim() ?? ''
      if (verifyRemote && trimmedNodeId) {
        body.node_id = trimmedNodeId
      }

      const res = await authRuntime.protectedPost('/api/images/reconcile', {
        body,
        timeoutMs: STORAGE_LONG_OP_TIMEOUT_MS,
        signal,
      })
      try {
        return parseStorageReconcileResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '副本完整性核验响应格式异常，请刷新图库与同步状态核实结果。',
        )
      }
    },

    runImageRetention: async (
      signal?: AbortSignal,
    ): Promise<StorageRetentionRunResult> => {
      const res = await authRuntime.protectedPost('/api/images/retention/run', {
        body: {},
        timeoutMs: STORAGE_LONG_OP_TIMEOUT_MS,
        signal,
      })
      try {
        return parseStorageRetentionRunResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '保留期清理响应格式异常，可能已有部分副本被实际清理，请刷新图库与磁盘统计核实，切勿重复执行。',
        )
      }
    },

    // -----------------------------------------------------------------------
    // C05 独立存储管理：后端健康、节点配置、WebDAV 探测与同步作业分页队列
    // -----------------------------------------------------------------------

    getStorageInfo: async (
      signal?: AbortSignal,
    ): Promise<StorageInfoSnapshot> => {
      const res = await authRuntime.protectedGet('/api/storage/info', {
        signal,
      })
      try {
        return parseStorageInfoResponse(res.data)
      } catch {
        throw wrapSchemaError('存储后端信息响应格式异常，请稍后重试。')
      }
    },

    testWebdavNode: async (
      input: WebdavNodeTestInput,
      signal?: AbortSignal,
    ): Promise<WebdavNodeTestResult> => {
      const nodeId = input.nodeId?.trim() ?? ''
      if (nodeId) {
        const idErr = validateWebdavNodeId(nodeId)
        if (idErr) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: idErr,
            outcomeUnknown: false,
          })
        }
      }
      const rawUrl = input.url?.trim() ?? ''
      if (rawUrl) {
        const urlErr = validateWebdavNodeUrl(rawUrl)
        if (urlErr) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: urlErr,
            outcomeUnknown: false,
          })
        }
      }
      if (!nodeId && !rawUrl) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '请提供待测试的 WebDAV 节点 ID 或服务地址。',
          outcomeUnknown: false,
        })
      }
      if (input.rootPath !== undefined) {
        const rootErr = validateWebdavRootPath(input.rootPath)
        if (rootErr) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: rootErr,
            outcomeUnknown: false,
          })
        }
      }

      const body: Record<string, unknown> = {}
      if (nodeId) body.node_id = nodeId
      if (rawUrl) body.url = normalizeWebdavNodeUrl(rawUrl)
      if (input.rootPath !== undefined) {
        body.root_path = normalizeWebdavRootPath(input.rootPath)
      }
      if (input.username !== undefined) {
        body.username = input.username.trim()
      }
      // 严禁把脱敏占位符（******** / [REDACTED]）当作密码发出；留空则省略字段交由后端同源安全沿用
      if (!isBlankOrSentinelPassword(input.password)) {
        body.password = String(input.password).trim()
      }

      const res = await authRuntime.protectedPost('/api/storage/webdav/test', {
        body,
        timeoutMs: PROXY_TEST_TIMEOUT_MS,
        signal,
      })
      try {
        return parseWebdavTestResponse(res.data)
      } catch {
        throw wrapSchemaError('WebDAV 连通性测试响应格式异常，请稍后重试。')
      }
    },

    listMediaSyncJobs: async (
      query?: MediaSyncJobsQuery,
      signal?: AbortSignal,
    ): Promise<MediaSyncJobsListResult> => {
      const params: Record<string, string | number | boolean> = {}

      const cleanSafeParam = (raw: string | undefined, label: string) => {
        const trimmed = raw?.trim() ?? ''
        if (!trimmed) return ''
        if (
          looksLikeCredentialString(trimmed) ||
          containsEmbeddedCredential(trimmed) ||
          containsAsciiControlChar(trimmed)
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'credential_search_forbidden',
            message: `不支持使用凭据原文或控制字符作为${label}筛选同步队列。`,
            outcomeUnknown: false,
          })
        }
        return trimmed
      }

      const status = query?.status?.trim() ?? ''
      if (status && status !== 'all') {
        params.status = status
      }
      const nodeId = cleanSafeParam(query?.nodeId, '节点 ID')
      if (nodeId && nodeId !== 'all') {
        params.node_id = nodeId
      }
      const batchId = cleanSafeParam(query?.batchId, '批次 ID')
      if (batchId && batchId !== 'all') {
        params.batch_id = batchId
      }
      const rel = cleanSafeParam(query?.rel, '图片相对路径')
      if (rel) {
        params.rel = rel
      }
      if (query?.sourceKind === 'local' || query?.sourceKind === 'staging') {
        params.source_kind = query.sourceKind
      }
      const q = cleanSafeParam(query?.q, '搜索关键词')
      if (q) {
        params.q = q
      }
      if (
        typeof query?.page === 'number' &&
        Number.isSafeInteger(query.page) &&
        query.page >= 1
      ) {
        params.page = query.page
      }
      if (
        typeof query?.pageSize === 'number' &&
        Number.isSafeInteger(query.pageSize) &&
        query.pageSize >= 1
      ) {
        params.page_size = Math.min(200, query.pageSize)
      }

      const res = await authRuntime.protectedGet('/api/images/sync/jobs', {
        query: params,
        signal,
      })
      try {
        return parseMediaSyncJobsResponse(res.data)
      } catch {
        throw wrapSchemaError('同步作业队列分页响应格式异常，请稍后重试。')
      }
    },

    getImageStorageSettings: async (
      signal?: AbortSignal,
    ): Promise<ImageStorageSettingsSnapshot> => {
      const res = await authRuntime.protectedGet('/api/settings', { signal })
      try {
        return parseImageStorageSettingsResponse(res.data)
      } catch {
        throw wrapSchemaError('图片存储配置响应格式异常，请稍后重试。')
      }
    },

    updateImageStorageSettings: async (
      input: ImageStorageSettingsUpdateInput,
      signal?: AbortSignal,
    ): Promise<ImageStorageSettingsUpdateResult> => {
      const mode = input.mode
      if (mode !== 'local' && mode !== 'both' && mode !== 'webdav') {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '不支持的图片存储模式，仅支持 local、both 或 webdav。',
          outcomeUnknown: false,
        })
      }

      const pubUrlErr = validatePublicBaseUrl(input.publicBaseUrl)
      if (pubUrlErr) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: pubUrlErr,
          outcomeUnknown: false,
        })
      }

      const validateDays = (val: number, label: string): number => {
        if (
          typeof val !== 'number' ||
          !Number.isSafeInteger(val) ||
          val < 0
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: `${label}必须为大于等于 0 的整数（0 表示永久保留）。`,
            outcomeUnknown: false,
          })
        }
        return val
      }

      const localDays = validateDays(input.localRetentionDays, '本地原图保留天数')
      const webdavDays = validateDays(
        input.webdavRetentionDays,
        'WebDAV 远端原图保留天数',
      )
      const thumbDays = validateDays(
        input.thumbnailRetentionDays,
        '缩略图缓存保留天数',
      )

      const seenIds = new Set<string>()
      const wireNodes: Record<string, unknown>[] = []
      for (const node of input.nodes) {
        const id = node.id.trim()
        const idErr = validateWebdavNodeId(id)
        if (idErr) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: idErr,
            outcomeUnknown: false,
          })
        }
        const lowerId = id.toLowerCase()
        if (seenIds.has(lowerId)) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: `节点 ID「${id}」重复，请使用唯一稳定标识。`,
            outcomeUnknown: false,
          })
        }
        seenIds.add(lowerId)

        const urlErr = validateWebdavNodeUrl(node.url)
        if (urlErr) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: `节点「${node.name || id}」：${urlErr}`,
            outcomeUnknown: false,
          })
        }
        const rootErr = validateWebdavRootPath(node.rootPath)
        if (rootErr) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: `节点「${node.name || id}」：${rootErr}`,
            outcomeUnknown: false,
          })
        }

        // 严禁下发 has_password 或任何旧顶层 webdav_* 键；密码留空或命中哨兵时直接省略
        const wireNode: Record<string, unknown> = {
          id,
          name: node.name.trim() || id,
          url: normalizeWebdavNodeUrl(node.url),
          root_path: normalizeWebdavRootPath(node.rootPath),
          username: node.username.trim(),
          enabled: Boolean(node.enabled),
        }
        if (!isBlankOrSentinelPassword(node.password)) {
          wireNode.password = String(node.password).trim()
        }
        wireNodes.push(wireNode)
      }

      // 严格单域增量补丁：仅包含 patch.image_storage，绝不夹带 proxy / fallback_proxy / backup / 5 个旧 webdav_* 顶层键
      const imageStoragePatch: Record<string, unknown> = {
        mode,
        enabled: mode !== 'local',
        default_node_id: input.defaultNodeId.trim(),
        public_base_url: input.publicBaseUrl.trim().replace(/\/+$/, ''),
        local_retention_days: localDays,
        webdav_retention_days: webdavDays,
        thumbnail_retention_days: thumbDays,
        webdav_auto_cleanup: Boolean(input.webdavAutoCleanup),
        nodes: wireNodes,
      }

      const body: Record<string, unknown> = {
        patch: {
          image_storage: imageStoragePatch,
        },
      }
      attachRequiredControlMeta(body, input, '保存图片存储配置')

      const res = await authRuntime.protectedPost('/api/settings', {
        body,
        signal,
      })
      try {
        return parseImageStorageSettingsUpdateResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '保存图片存储配置响应格式异常，无法确认是否已生效，请刷新存储配置核实状态。',
        )
      }
    },

    // -----------------------------------------------------------------------
    // F4 实时模型目录、单图诊断与待核验条件裁决
    // -----------------------------------------------------------------------

    getModelCatalog: async (
      signal?: AbortSignal,
    ): Promise<ModelCatalogSnapshot> => {
      const res = await authRuntime.protectedGet('/api/model-catalog', {
        signal,
      })
      try {
        return parseModelCatalogResponse(res.data)
      } catch {
        throw wrapSchemaError('实时图片模型目录响应格式异常，请稍后重试。')
      }
    },

    runDiagnosticImage: async (
      input: DiagnosticImageInput,
      signal?: AbortSignal,
    ): Promise<DiagnosticImageResult> => {
      if (diagnosticImageInFlight) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          code: 'request_in_progress',
          message: '已有单图诊断请求正在处理中，请等待当前请求结束后再操作。',
          outcomeUnknown: false,
        })
      }
      diagnosticImageInFlight = true

      try {
        if (input.confirmQuotaConsumption !== true) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'quota_confirmation_required',
            message:
              '管理员单图诊断可能消耗真实上游额度，必须显式勾选确认（confirmQuotaConsumption=true）后才能提交。',
            outcomeUnknown: false,
          })
        }
        if (input.n !== 1) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_request',
            message: '管理员单图诊断固定仅允许生成 1 张图片（n=1）。',
            outcomeUnknown: false,
          })
        }

        const channelId = String(input.channelId ?? '')
          .trim()
          .toLowerCase()
        if (
          channelId !== 'chatgpt' &&
          channelId !== 'vivify' &&
          channelId !== 'igly'
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_channel',
            message: '无效的诊断渠道，仅支持 chatgpt、vivify 或 igly。',
            outcomeUnknown: false,
          })
        }

        const model = String(input.model ?? '').trim()
        if (!model) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'unknown_model',
            message: '请选择有效的目标图片模型后再发起诊断。',
            outcomeUnknown: false,
          })
        }

        const operation = String(input.operation ?? '')
          .trim()
          .toLowerCase()
        if (operation !== 'generate' && operation !== 'edit') {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'unsupported_operation',
            message: '诊断模式仅支持 generate（文生图）或 edit（参考图编辑）。',
            outcomeUnknown: false,
          })
        }

        const promptCheck = validateDiagnosticPrompt(input.prompt)
        if (!promptCheck.valid) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: promptCheck.issue?.code ?? 'invalid_request',
            message: promptCheck.issue?.message ?? '提示词未通过校验。',
            outcomeUnknown: false,
          })
        }

        const size = input.size?.trim() ?? ''
        if (
          size &&
          getUtf8ByteLength(size) > DIAGNOSTIC_MAX_OPTION_STRING_BYTES
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: `size 参数长度超过上限 ${DIAGNOSTIC_MAX_OPTION_STRING_BYTES} 字节。`,
            outcomeUnknown: false,
          })
        }
        const quality = input.quality?.trim() ?? ''
        if (
          quality &&
          getUtf8ByteLength(quality) > DIAGNOSTIC_MAX_OPTION_STRING_BYTES
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: `quality 参数长度超过上限 ${DIAGNOSTIC_MAX_OPTION_STRING_BYTES} 字节。`,
            outcomeUnknown: false,
          })
        }
        const responseFormat = input.responseFormat?.trim().toLowerCase() ?? ''
        if (
          responseFormat &&
          responseFormat !== 'b64_json' &&
          responseFormat !== 'url'
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: 'responseFormat 仅支持 b64_json 或 url。',
            outcomeUnknown: false,
          })
        }

        const idempotencyKey = input.idempotencyKey?.trim() ?? ''
        if (idempotencyKey && containsAsciiControlChar(idempotencyKey)) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_request',
            message: '幂等键包含非法控制字符，请重试。',
            outcomeUnknown: false,
          })
        }

        const images = input.images ?? []
        const mask = input.mask ?? null

        let res
        if (operation === 'generate') {
          if (images.length > 0 || mask !== null) {
            throw new ConsoleServiceError({
              kind: 'validation',
              code: 'unsupported_operation',
              message:
                '文生图模式不接受参考图或蒙版，请移除附件或切换至编辑模式。',
              outcomeUnknown: false,
            })
          }

          const jsonBody: Record<string, unknown> = {
            channel_id: channelId,
            model,
            operation: 'generate',
            prompt: promptCheck.trimmedPrompt,
            n: 1,
            confirm_quota_consumption: true,
          }
          if (size) jsonBody.size = size
          if (quality) jsonBody.quality = quality
          if (responseFormat) jsonBody.response_format = responseFormat
          if (idempotencyKey) jsonBody.idempotency_key = idempotencyKey

          res = await authRuntime.protectedPost('/api/diagnostics/images', {
            body: jsonBody,
            timeoutMs: DIAGNOSTIC_IMAGE_TIMEOUT_MS,
            ...(idempotencyKey ? { idempotencyKey } : {}),
            signal,
          })
        } else {
          if (!isDiagnosticChannelEditSupported(channelId)) {
            throw new ConsoleServiceError({
              kind: 'validation',
              code: 'unsupported_operation',
              message: `渠道 ${channelId} 仅支持文生图（generate），不支持参考图编辑（edit）。`,
              outcomeUnknown: false,
            })
          }
          if (images.length === 0) {
            throw new ConsoleServiceError({
              kind: 'validation',
              code: 'missing_image',
              message: '编辑模式至少需要上传 1 张参考图。',
              outcomeUnknown: false,
            })
          }
          if (images.length > DIAGNOSTIC_MAX_EDIT_IMAGES) {
            throw new ConsoleServiceError({
              kind: 'validation',
              code: 'invalid_image',
              message: `参考图数量超过上限 ${DIAGNOSTIC_MAX_EDIT_IMAGES} 张。`,
              outcomeUnknown: false,
            })
          }

          let totalBytes = 0
          for (let idx = 0; idx < images.length; idx += 1) {
            const file = images[idx]!
            if (file.size <= 0 || file.size > DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES) {
              throw new ConsoleServiceError({
                kind: 'validation',
                code: 'invalid_image',
                message: `参考图 #${idx + 1} 文件为空或超过单文件 10 MiB 上限。`,
                outcomeUnknown: false,
              })
            }
            if (!isAllowedDiagnosticImageMime(file.type)) {
              throw new ConsoleServiceError({
                kind: 'validation',
                code: 'invalid_image',
                message: `参考图 #${idx + 1} 格式不受支持，仅允许 PNG、JPEG、GIF 或 WebP。`,
                outcomeUnknown: false,
              })
            }
            totalBytes += file.size
          }

          if (mask) {
            if (mask.size <= 0 || mask.size > DIAGNOSTIC_MAX_SINGLE_IMAGE_BYTES) {
              throw new ConsoleServiceError({
                kind: 'validation',
                code: 'invalid_image',
                message: '蒙版文件为空或超过单文件 10 MiB 上限。',
                outcomeUnknown: false,
              })
            }
            if (!isAllowedDiagnosticImageMime(mask.type)) {
              throw new ConsoleServiceError({
                kind: 'validation',
                code: 'invalid_image',
                message: '蒙版格式不受支持，仅允许 PNG、JPEG、GIF 或 WebP。',
                outcomeUnknown: false,
              })
            }
            totalBytes += mask.size
          }

          if (totalBytes > DIAGNOSTIC_MAX_TOTAL_IMAGE_BYTES) {
            throw new ConsoleServiceError({
              kind: 'validation',
              code: 'invalid_image',
              message: '参考图与蒙版总大小超过 25 MiB 上限。',
              outcomeUnknown: false,
            })
          }

          const estimatedBodyBytes = estimateDiagnosticMultipartBodyBytes({
            images: images.map((f) => ({
              name: f.name,
              size: f.size,
              type: f.type,
            })),
            mask: mask
              ? { name: mask.name, size: mask.size, type: mask.type }
              : null,
            extraFieldBytes:
              promptCheck.byteLength +
              getUtf8ByteLength(channelId) +
              getUtf8ByteLength(model) +
              getUtf8ByteLength(size) +
              getUtf8ByteLength(quality) +
              getUtf8ByteLength(responseFormat) +
              getUtf8ByteLength(idempotencyKey),
          })
          if (estimatedBodyBytes > DIAGNOSTIC_MAX_MULTIPART_BODY_BYTES) {
            throw new ConsoleServiceError({
              kind: 'validation',
              code: 'payload_too_large',
              message: '估算 multipart 请求体大小超过 36 MiB 上限。',
              outcomeUnknown: false,
            })
          }

          const form = new FormData()
          form.append('channel_id', channelId)
          form.append('model', model)
          form.append('operation', 'edit')
          form.append('prompt', promptCheck.trimmedPrompt)
          form.append('n', '1')
          form.append('confirm_quota_consumption', 'true')
          if (size) form.append('size', size)
          if (quality) form.append('quality', quality)
          if (responseFormat) form.append('response_format', responseFormat)
          if (idempotencyKey) form.append('idempotency_key', idempotencyKey)

          // 严格按原始数组顺序重复 append('image', file) 保序上传参考图
          for (const file of images) {
            form.append('image', file)
          }
          if (mask) {
            form.append('mask', mask)
          }

          res = await authRuntime.protectedPost('/api/diagnostics/images', {
            body: form,
            timeoutMs: DIAGNOSTIC_IMAGE_TIMEOUT_MS,
            ...(idempotencyKey ? { idempotencyKey } : {}),
            signal,
          })
        }

        try {
          return parseDiagnosticImageResponse(res.data)
        } catch {
          throw wrapWriteSchemaError(
            '单图诊断返回了非预期的响应格式，无法确认上游是否已完成生成与落盘，请前往图片任务或待核验列表核查，切勿重复提交。',
          )
        }
      } finally {
        diagnosticImageInFlight = false
      }
    },

    listPendingVerifications: async (
      query?: PendingVerificationsQuery,
      signal?: AbortSignal,
    ): Promise<PendingVerificationsResponse> => {
      const params: Record<string, string | number> = {}
      const exactTaskId = query?.taskId?.trim() ?? ''
      if (exactTaskId.length > 0) {
        if (!isValidOpsTaskId(exactTaskId)) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_task_id',
            message:
              '任务 ID 格式无效，仅允许 1–128 位字母、数字及 _ . : -，且不能为 . 或包含 ..',
            outcomeUnknown: false,
          })
        }
        params.task_id = exactTaskId
      }

      const trimmedChannel = query?.channel?.trim().toLowerCase() ?? ''
      if (trimmedChannel && trimmedChannel !== 'all') {
        params.channel = trimmedChannel
      }
      if (
        typeof query?.page === 'number' &&
        Number.isSafeInteger(query.page) &&
        query.page >= 1
      ) {
        params.page = query.page
      }
      if (
        query?.pageSize === 20 ||
        query?.pageSize === 50 ||
        query?.pageSize === 100 ||
        query?.pageSize === 200 ||
        query?.pageSize === 500
      ) {
        params.page_size = query.pageSize
      }

      const res = await authRuntime.protectedGet(
        '/api/diagnostics/pending-verifications',
        {
          query: params,
          signal,
        },
      )

      let parsed: PendingVerificationsResponse
      try {
        parsed = parsePendingVerificationsResponse(res.data)
      } catch {
        throw wrapSchemaError('待核验任务列表响应格式异常，请稍后重试。')
      }

      // 精确 taskId 查询时强制校验唯一性（至多 1 条）且大小写严格一致，重复或错配直接拒显
      if (
        exactTaskId.length > 0 &&
        (parsed.items.length > 1 ||
          parsed.items.some((item) => item.taskId !== exactTaskId))
      ) {
        throw new ConsoleServiceError({
          kind: 'server_error',
          code: 'task_id_mismatch',
          message: '待核验查询返回了重复或与目标任务 ID 不匹配的记录，已拒绝展示。',
          outcomeUnknown: false,
        })
      }

      return parsed
    },

    resolvePendingVerification: async (
      input: ResolvePendingVerificationInput,
      signal?: AbortSignal,
    ): Promise<ResolvePendingVerificationResult> => {
      // 运行期强守卫：控制台仅允许 confirm_failed 或 allow_retry，严禁 confirm_succeeded 补图
      const action = input.action as string
      if (action !== 'confirm_failed' && action !== 'allow_retry') {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'unsupported_operation',
          message:
            '控制台人工裁决仅支持 confirm_failed（确认失败）或 allow_retry（允许重试）。',
          outcomeUnknown: false,
        })
      }

      const cleanTaskId = input.taskId.trim()
      if (!isValidOpsTaskId(cleanTaskId)) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_task_id',
          message:
            '任务 ID 格式无效，仅允许 1–128 位字母、数字及 _ . : -，且不能为 . 或包含 ..',
          outcomeUnknown: false,
        })
      }

      const cleanToken = input.resolutionToken.trim()
      if (!cleanToken) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          code: 'stale_resolution_token',
          message:
            '缺少有效核验条件令牌（resolution_token），请刷新待核验列表后重试。',
          outcomeUnknown: false,
        })
      }

      const body: Record<string, unknown> = {
        action,
        resolution_token: cleanToken,
      }
      const cleanReason = input.reason?.trim() ?? ''
      if (cleanReason) {
        body.reason = cleanReason
      }

      const res = await authRuntime.protectedPost(
        `/api/diagnostics/pending-verifications/${encodeURIComponent(cleanTaskId)}/resolve`,
        {
          body,
          signal,
        },
      )

      let parsed: ResolvePendingVerificationResult
      try {
        parsed = parseResolvePendingVerificationResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '待核验裁决响应格式异常，无法确认是否已生效，请刷新待核验列表核实当前状态，切勿重复提交。',
        )
      }

      if (parsed.item.taskId !== cleanTaskId) {
        throw wrapWriteSchemaError(
          '待核验裁决返回的任务 ID 与目标不一致，请刷新待核验列表核实状态，切勿重复提交。',
        )
      }

      return parsed
    },

    // -----------------------------------------------------------------------
    // C02 账号并行作业与通用管理操作底座（/api/account-jobs* & /api/admin-operations*）
    // -----------------------------------------------------------------------

    previewAccountJob: async (
      input: AccountJobPreviewRequest,
      signal?: AbortSignal,
    ): Promise<AccountJobPreviewResult> => {
      const action = assertValidAccountJobAction(input.action)
      const wireScope = serializeAccountJobScopeToWire(
        input.scope,
        '预览账号作业',
      )
      const wireParams = serializeAccountJobParamsToWire(
        action,
        input.params,
        'preview',
      )
      const body: Record<string, unknown> = {
        action,
        scope: wireScope,
      }
      if (wireParams !== undefined) {
        body.params = wireParams
      }

      const res = await authRuntime.protectedPost('/api/account-jobs/preview', {
        body,
        signal,
      })
      try {
        return parseAccountJobPreviewResponse(res.data)
      } catch {
        throw wrapSchemaError('账号作业预览响应格式异常，请稍后重试。')
      }
    },

    submitAccountJob: async (
      input: AccountJobSubmitRequest,
      signal?: AbortSignal,
    ): Promise<AccountJobSubmitResult> => {
      const action = assertValidAccountJobAction(input.action)
      const previewDigest = input.previewDigest.trim()
      if (!previewDigest) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '缺少预览摘要（preview_digest），请先重新预览后再提交。',
          outcomeUnknown: false,
        })
      }
      const wireScope = serializeAccountJobScopeToWire(
        input.scope,
        '提交账号作业',
      )
      // 仅对明显空 filter（全池）或仅 channel filter（等价整渠道）的删除强制核验短语，绝不误拒合法细分筛选删除
      if (action === 'delete') {
        const { isAllPool, isChannelOnly } = isBroadFilterScopeForDelete(
          input.scope,
        )
        if (
          (isAllPool || isChannelOnly) &&
          input.params?.confirmPhrase?.trim() !== 'DELETE'
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'confirmation_phrase_required',
            message: isAllPool
              ? '全池范围删除必须提供确认短语 DELETE，已中止提交。'
              : '仅限定单渠道的范围删除等价整渠道删除，必须提供确认短语 DELETE，已中止提交。',
            outcomeUnknown: false,
          })
        }
      }
      const wireParams = serializeAccountJobParamsToWire(
        action,
        input.params,
        'submit',
      )
      const body: Record<string, unknown> = {
        action,
        scope: wireScope,
        preview_digest: previewDigest,
      }
      if (wireParams !== undefined) {
        body.params = wireParams
      }
      if (
        input.expectedGeneration !== undefined &&
        isValidGeneration(input.expectedGeneration)
      ) {
        body.expected_generation = input.expectedGeneration
      }
      const cleanIdempotencyKey = input.idempotencyKey?.trim()
      if (cleanIdempotencyKey) {
        body.idempotency_key = cleanIdempotencyKey
      }

      const res = await authRuntime.protectedPost('/api/account-jobs', {
        body,
        signal,
      })
      try {
        return parseAccountJobSubmitResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '提交账号批量作业响应格式异常，无法确认作业是否已受理，请刷新任务抽屉核查，切勿重复提交。',
        )
      }
    },

    listAdminOperations: async (
      query?: AdminOperationListQuery,
      signal?: AbortSignal,
    ): Promise<AdminOperationListResult> => {
      const params: Record<string, string | number | boolean> = {}
      const addTrimmed = (key: string, val?: string) => {
        const trimmed = val?.trim()
        if (trimmed) params[key] = trimmed
      }
      addTrimmed('module', query?.module)
      addTrimmed('action', query?.action)
      addTrimmed('status', query?.status)
      addTrimmed('kind', query?.kind)
      if (
        query?.actorType === 'admin' ||
        query?.actorType === 'unauthenticated_security'
      ) {
        params.actor_type = query.actorType
      }
      const rawOperationId = query?.operationId?.trim()
      if (rawOperationId) {
        const safeOperationId = assertValidOpaqueId(
          rawOperationId,
          '检索管理操作',
          {
            entityLabel: '管理操作',
            code: 'invalid_operation_id',
          },
        )
        if (safeOperationId.length > 64) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_operation_id',
            message: '管理操作 ID 长度不能超过 64 位。',
            outcomeUnknown: false,
          })
        }
        params.operation_id = safeOperationId
      }
      const rawIdempotencyKey = query?.idempotencyKey?.trim()
      if (rawIdempotencyKey) {
        if (
          looksLikeCredentialString(rawIdempotencyKey) ||
          containsEmbeddedCredential(rawIdempotencyKey) ||
          containsAsciiControlChar(rawIdempotencyKey) ||
          rawIdempotencyKey.length > 128
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_idempotency_key',
            message: '幂等键格式无效或包含敏感凭据特征，已拒绝检索。',
            outcomeUnknown: false,
          })
        }
        params.idempotency_key = rawIdempotencyKey
      }
      addTrimmed('target_type', query?.targetType)
      const rawTargetId = query?.targetId?.trim()
      if (rawTargetId) {
        if (
          looksLikeCredentialString(rawTargetId) ||
          containsEmbeddedCredential(rawTargetId) ||
          containsAsciiControlChar(rawTargetId)
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'credential_search_forbidden',
            message: '不支持使用凭据原文作为目标 ID 检索管理操作记录。',
            outcomeUnknown: false,
          })
        }
        params.target_id = rawTargetId
      }

      const q = query?.q?.trim()
      if (q) {
        if (looksLikeCredentialString(q) || containsEmbeddedCredential(q)) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'credential_search_forbidden',
            message: '不支持使用凭据原文检索管理操作记录。',
            outcomeUnknown: false,
          })
        }
        params.q = q
      }
      if (
        typeof query?.startMs === 'number' &&
        Number.isSafeInteger(query.startMs) &&
        query.startMs >= 0
      ) {
        params.start_ms = query.startMs
      }
      if (
        typeof query?.endMs === 'number' &&
        Number.isSafeInteger(query.endMs) &&
        query.endMs >= 0
      ) {
        params.end_ms = query.endMs
      }
      if (query?.includePreviousGenerations === true) {
        params.include_previous_generations = true
      }
      if (
        typeof query?.page === 'number' &&
        Number.isSafeInteger(query.page) &&
        query.page >= 1
      ) {
        params.page = query.page
      }
      if (
        typeof query?.pageSize === 'number' &&
        Number.isSafeInteger(query.pageSize) &&
        query.pageSize >= 1
      ) {
        params.page_size = Math.min(500, query.pageSize)
      }

      const res = await authRuntime.protectedGet('/api/admin-operations', {
        query: params,
        signal,
      })
      try {
        return parseAdminOperationsListResponse(res.data)
      } catch {
        throw wrapSchemaError('管理操作列表响应格式异常，请稍后重试。')
      }
    },

    getAdminOperationDetail: async (
      operationId: string,
      signal?: AbortSignal,
    ): Promise<AdminOperationDetailResult> => {
      const safeId = assertValidOpaqueId(operationId, '查看管理操作详情', {
        entityLabel: '管理操作',
        code: 'invalid_operation_id',
      })
      const res = await authRuntime.protectedGet(
        `/api/admin-operations/${encodeURIComponent(safeId)}`,
        { signal },
      )
      try {
        return parseAdminOperationDetailResponse(res.data)
      } catch {
        throw wrapSchemaError('管理操作详情响应格式异常，请稍后重试。')
      }
    },

    listAdminOperationItems: async (
      operationId: string,
      query?: AdminOperationItemsQuery,
      signal?: AbortSignal,
    ): Promise<AdminOperationItemsResult> => {
      const safeId = assertValidOpaqueId(operationId, '查看管理操作明细', {
        entityLabel: '管理操作',
        code: 'invalid_operation_id',
      })
      const params: Record<string, string | number | boolean> = {}
      if (query?.status) {
        params.status = query.status
      }
      if (query?.onlyAbnormal === true) {
        params.only_abnormal = true
      }
      if (
        typeof query?.page === 'number' &&
        Number.isSafeInteger(query.page) &&
        query.page >= 1
      ) {
        params.page = query.page
      }
      if (
        typeof query?.pageSize === 'number' &&
        Number.isSafeInteger(query.pageSize) &&
        query.pageSize >= 1
      ) {
        params.page_size = Math.min(500, query.pageSize)
      }

      const res = await authRuntime.protectedGet(
        `/api/admin-operations/${encodeURIComponent(safeId)}/items`,
        {
          query: params,
          signal,
        },
      )
      try {
        return parseAdminOperationItemsResponse(res.data)
      } catch {
        throw wrapSchemaError('管理操作逐项明细响应格式异常，请稍后重试。')
      }
    },

    cancelAdminOperation: async (
      operationId: string,
      signal?: AbortSignal,
    ): Promise<AdminOperationCancelResult> => {
      const safeId = assertValidOpaqueId(operationId, '停止管理操作', {
        entityLabel: '管理操作',
        code: 'invalid_operation_id',
      })
      const res = await authRuntime.protectedPost(
        `/api/admin-operations/${encodeURIComponent(safeId)}/cancel`,
        { signal },
      )
      try {
        return parseAdminOperationCancelResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '停止管理操作响应格式异常，无法确认停止状态，请刷新任务抽屉核查。',
        )
      }
    },

    // -----------------------------------------------------------------------
    // C04 统一调用日志与历史请求链路（/api/calls*）
    // -----------------------------------------------------------------------

    listCalls: async (
      query?: CallRecordsListQuery,
      signal?: AbortSignal,
    ): Promise<CallRecordsListResult> => {
      const params: Record<string, string | number | boolean> = {}

      const rejectCredentialLike = (value: string, label: string): string => {
        const trimmed = value.trim()
        if (!trimmed) return ''
        if (
          looksLikeCredentialString(trimmed) ||
          containsEmbeddedCredential(trimmed) ||
          containsAsciiControlChar(trimmed)
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'credential_search_forbidden',
            message: `不支持使用凭据原文或控制字符作为${label}检索调用日志。`,
            outcomeUnknown: false,
          })
        }
        return trimmed
      }

      if (
        query?.operation === 'models' ||
        query?.operation === 'generate' ||
        query?.operation === 'edit' ||
        query?.operation === 'image'
      ) {
        params.operation = query.operation
      }
      if (
        query?.channel === 'chatgpt' ||
        query?.channel === 'vivify' ||
        query?.channel === 'igly'
      ) {
        params.channel = query.channel
      }
      const line = query?.line?.trim().toLowerCase()
      if (
        line === 'web' ||
        line === 'codex' ||
        line === 'chatgpt_web' ||
        line === 'chatgpt_codex' ||
        line === 'vivify' ||
        line === 'igly'
      ) {
        params.line = line
      }
      if (
        query?.status === 'succeeded' ||
        query?.status === 'partial' ||
        query?.status === 'pending_verification' ||
        query?.status === 'rate_limited' ||
        query?.status === 'failed' ||
        query?.status === 'cancelled' ||
        query?.status === 'unknown'
      ) {
        params.status = query.status
      }
      if (
        typeof query?.httpStatus === 'number' &&
        Number.isSafeInteger(query.httpStatus) &&
        query.httpStatus >= 0 &&
        query.httpStatus <= 599
      ) {
        params.http_status = query.httpStatus
      }
      if (
        typeof query?.minDurationMs === 'number' &&
        Number.isSafeInteger(query.minDurationMs) &&
        query.minDurationMs >= 1
      ) {
        params.min_duration_ms = query.minDurationMs
      }

      if (query?.model) {
        const cleanModel = rejectCredentialLike(query.model, '模型名')
        if (cleanModel) params.model = cleanModel
      }
      if (query?.callId) {
        const safeCallId = assertValidOpaqueId(query.callId, '检索调用日志', {
          entityLabel: '调用记录',
          code: 'invalid_call_id',
        })
        params.call_id = safeCallId
      }
      if (query?.requestId) {
        const cleanRequestId = rejectCredentialLike(
          query.requestId,
          'Request ID',
        )
        if (cleanRequestId) params.request_id = cleanRequestId
      }
      if (query?.traceId) {
        const cleanTraceId = rejectCredentialLike(query.traceId, 'Trace ID')
        if (cleanTraceId) params.trace_id = cleanTraceId
      }
      if (query?.taskId) {
        const cleanTaskId = query.taskId.trim()
        if (!isValidOpsTaskId(cleanTaskId)) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_task_id',
            message: '任务 ID 格式无效，已拒绝检索调用日志。',
            outcomeUnknown: false,
          })
        }
        params.task_id = cleanTaskId
      }
      if (query?.apiKeyId) {
        const safeKeyId = assertValidOpaqueId(query.apiKeyId, '检索调用日志', {
          entityLabel: '应用密钥',
          code: 'invalid_api_key_id',
        })
        params.api_key_id = safeKeyId
      }
      if (query?.accountId) {
        const safeAccountId = assertValidOpaqueId(
          query.accountId,
          '检索调用日志',
          {
            entityLabel: '账号',
            code: 'invalid_account_id',
          },
        )
        params.account_id = safeAccountId
      }
      if (query?.q) {
        const cleanQ = rejectCredentialLike(query.q, '搜索关键词')
        if (cleanQ) params.q = cleanQ
      }
      if (
        typeof query?.startMs === 'number' &&
        Number.isSafeInteger(query.startMs) &&
        query.startMs >= 0
      ) {
        params.start_ms = query.startMs
      }
      if (
        typeof query?.endMs === 'number' &&
        Number.isSafeInteger(query.endMs) &&
        query.endMs >= 0
      ) {
        params.end_ms = query.endMs
      }
      if (query?.includePreviousGenerations === true) {
        params.include_previous_generations = true
      }
      if (
        typeof query?.page === 'number' &&
        Number.isSafeInteger(query.page) &&
        query.page >= 1
      ) {
        params.page = query.page
      }
      if (
        typeof query?.pageSize === 'number' &&
        Number.isSafeInteger(query.pageSize) &&
        query.pageSize >= 1
      ) {
        params.page_size = Math.min(500, query.pageSize)
      }

      const res = await authRuntime.protectedGet('/api/calls', {
        query: params,
        signal,
      })
      try {
        return parseCallRecordsListResponse(res.data)
      } catch {
        throw wrapSchemaError('调用日志列表响应格式异常，请稍后重试。')
      }
    },

    getCallDetail: async (
      callId: string,
      signal?: AbortSignal,
    ): Promise<CallRecordDetail> => {
      const safeId = assertValidOpaqueId(callId, '查看调用详情', {
        entityLabel: '调用记录',
        code: 'invalid_call_id',
      })
      const res = await authRuntime.protectedGet(
        `/api/calls/${encodeURIComponent(safeId)}`,
        { signal },
      )
      let parsed: CallRecordDetail
      try {
        parsed = parseCallRecordDetailResponse(res.data)
      } catch {
        throw wrapSchemaError('调用详情响应格式异常，请稍后重试。')
      }
      if (parsed.call.callId !== safeId) {
        throw new ConsoleServiceError({
          kind: 'server_error',
          code: 'call_id_mismatch',
          message:
            '服务端返回的调用标识与请求目标不一致，已拒绝展示以防错看其他请求。',
          outcomeUnknown: false,
        })
      }
      return parsed
    },

    deleteCalls: async (
      input: CallRecordsDeleteInput,
      signal?: AbortSignal,
    ): Promise<CallRecordsDeleteResult> => {
      const hasCallIds = Array.isArray(input.callIds) && input.callIds.length > 0
      const hasBeforeMs =
        typeof input.beforeMs === 'number' &&
        Number.isSafeInteger(input.beforeMs) &&
        input.beforeMs >= 1

      if (!hasCallIds && !hasBeforeMs) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '必须明确指定待清理的调用记录 ID 列表或早于的时间点。',
          outcomeUnknown: false,
        })
      }
      if (hasCallIds && hasBeforeMs) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '按勾选 ID 清理与按时间点清理不可同时提交，请仅选择一种方式。',
          outcomeUnknown: false,
        })
      }

      const body: Record<string, unknown> = {}
      if (hasCallIds) {
        const deduped: string[] = []
        const seen = new Set<string>()
        for (const rawId of input.callIds!) {
          const safeId = assertValidOpaqueId(rawId, '清理调用日志', {
            entityLabel: '调用记录',
            code: 'invalid_call_id',
          })
          if (safeId.length > 64) {
            throw new ConsoleServiceError({
              kind: 'validation',
              code: 'invalid_call_id',
              message: '待清理的调用 ID 长度不能超过 64 位。',
              outcomeUnknown: false,
            })
          }
          if (!seen.has(safeId)) {
            seen.add(safeId)
            deduped.push(safeId)
          }
        }
        if (deduped.length === 0 || deduped.length > 500) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_request',
            message: '单次按 ID 清理仅支持 1 至 500 条调用记录。',
            outcomeUnknown: false,
          })
        }
        body.call_ids = deduped
      } else if (hasBeforeMs) {
        body.before_ms = input.beforeMs
      }

      const cleanIdempotencyKey = input.idempotencyKey?.trim()
      if (cleanIdempotencyKey) {
        if (
          looksLikeCredentialString(cleanIdempotencyKey) ||
          containsEmbeddedCredential(cleanIdempotencyKey) ||
          containsAsciiControlChar(cleanIdempotencyKey) ||
          cleanIdempotencyKey.length > 128
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'invalid_idempotency_key',
            message: '清理请求的幂等键格式非法。',
            outcomeUnknown: false,
          })
        }
        body.idempotency_key = cleanIdempotencyKey
      }

      const res = await authRuntime.protectedPost('/api/calls/delete', {
        body,
        signal,
      })
      try {
        return parseCallRecordsDeleteResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '清理调用日志响应格式异常，无法确认清理结果，请刷新调用日志列表核对，切勿盲目重放。',
        )
      }
    },

    // -----------------------------------------------------------------------
    // C06 系统设置（基础 / 三渠道 / 图片错误增量补丁）与独立访问控制
    // -----------------------------------------------------------------------

    getSystemSettings: async (
      signal?: AbortSignal,
    ): Promise<SystemSettingsSnapshot> => {
      const res = await authRuntime.protectedGet('/api/settings', { signal })
      try {
        return parseSystemSettingsResponse(res.data)
      } catch {
        throw wrapSchemaError('系统设置响应格式异常，请稍后重试。')
      }
    },

    updateSystemSettings: async (
      input: SystemSettingsUpdateInput,
      signal?: AbortSignal,
    ): Promise<SystemSettingsUpdateResult> => {
      const ALLOWED_C06_TOP_KEYS = new Set<string>([
        'base_url',
        'log_retention_days',
        'image_account_concurrency',
        'image_upscale_enabled',
        'image_upscale_engine',
        'auto_remove_invalid_accounts',
        'auto_remove_rate_limited_accounts',
        'log_levels',
        'global_system_prompt',
        'sensitive_words',
        'image_model_name',
        'default_upstream_model_name',
        'image_codex_model',
        'image_codex_image_model',
        'image_codex_timeout_secs',
        'image_account_daily_limit',
        'refresh_account_interval_minute',
        'image_poll_initial_wait_secs',
        'image_poll_interval_secs',
        'image_poll_timeout_secs',
        'image_stream_timeout_secs',
        'image_timeout_retry_secs',
        'image_settle_enabled',
        'image_settle_secs',
        'image_remove_conversation_after_result',
        'image_error_friendly_enabled',
        'image_error_messages',
        'channels',
      ])
      const ALLOWED_C06_CHANNELS = new Set<string>(['chatgpt', 'vivify', 'igly'])

      const rawPatch = input.patch as Record<string, unknown>
      const cleanPatch: SystemSettingsPatch = {}
      const rawEntries = Object.entries(rawPatch ?? {})
      for (const [key, value] of rawEntries) {
        if (value === undefined) continue
        if (!ALLOWED_C06_TOP_KEYS.has(key)) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: `系统设置增量补丁包含不允许跨域或已移除的字段：${key}`,
            outcomeUnknown: false,
          })
        }
        if (key === 'channels') {
          if (typeof value !== 'object' || value === null || Array.isArray(value)) {
            throw new ConsoleServiceError({
              kind: 'validation',
              code: 'validation_error',
              message: 'channels 配置补丁格式无效。',
              outcomeUnknown: false,
            })
          }
          const cleanChannels: Record<string, Record<string, unknown>> = {}
          for (const [cid, section] of Object.entries(
            value as Record<string, unknown>,
          )) {
            if (section === undefined) continue
            if (!ALLOWED_C06_CHANNELS.has(cid)) {
              throw new ConsoleServiceError({
                kind: 'validation',
                code: 'validation_error',
                message: `渠道配置补丁包含不受支持或已移除渠道：${cid}`,
                outcomeUnknown: false,
              })
            }
            if (
              typeof section !== 'object' ||
              section === null ||
              Array.isArray(section)
            ) {
              throw new ConsoleServiceError({
                kind: 'validation',
                code: 'validation_error',
                message: `channels.${cid} 补丁必须为对象。`,
                outcomeUnknown: false,
              })
            }
            const cleanSection: Record<string, unknown> = {}
            for (const [sk, sv] of Object.entries(
              section as Record<string, unknown>,
            )) {
              if (sv !== undefined) {
                cleanSection[sk] = sv
              }
            }
            if (Object.keys(cleanSection).length > 0) {
              cleanChannels[cid] = cleanSection
            }
          }
          if (Object.keys(cleanChannels).length > 0) {
            cleanPatch.channels = cleanChannels as SystemSettingsPatch['channels']
          }
          continue
        }
        ;(cleanPatch as Record<string, unknown>)[key] = value
      }

      if (Object.keys(cleanPatch).length === 0) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '未检测到任何系统设置改动，请修改后再保存。',
          outcomeUnknown: false,
        })
      }

      const body: Record<string, unknown> = {
        patch: cleanPatch,
      }
      attachRequiredControlMeta(body, input, '保存系统设置')

      const res = await authRuntime.protectedPost('/api/settings', {
        body,
        signal,
      })
      try {
        return parseSystemSettingsUpdateResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '保存系统设置响应格式异常，无法确认是否已生效，请刷新设置核实最新配置。',
        )
      }
    },

    getSecurityIpPolicy: async (
      signal?: AbortSignal,
    ): Promise<SecurityIpPolicySnapshot> => {
      const res = await authRuntime.protectedGet('/api/security/ip-policy', {
        signal,
      })
      try {
        return parseSecurityIpPolicyResponse(res.data)
      } catch {
        throw wrapSchemaError('访问控制策略响应格式异常，请稍后重试。')
      }
    },

    updateSecurityIpPolicy: async (
      input: SecurityIpPolicyUpdateInput,
      signal?: AbortSignal,
    ): Promise<SecurityIpPolicyUpdateResult> => {
      const hasIpAccess = input.ipAccess !== undefined
      const hasTrustedProxies = input.trustedProxies !== undefined
      if (!hasIpAccess && !hasTrustedProxies) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '请至少提交全局 IP 名单或可信反向代理中的一项改动。',
          outcomeUnknown: false,
        })
      }
      if (hasIpAccess && !isValidGeneration(input.expectedGlobalGeneration)) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message:
            '缺少合法的全局名单版本号（expected_global_generation 须为非负整数），已阻止保存以防止盲覆盖，请先刷新策略。',
          outcomeUnknown: false,
        })
      }
      if (
        hasTrustedProxies &&
        !isValidGeneration(input.expectedTrustedProxiesGeneration)
      ) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message:
            '缺少合法的可信反代版本号（expected_trusted_proxies_generation 须为非负整数），已阻止保存以防止盲覆盖，请先刷新策略。',
          outcomeUnknown: false,
        })
      }

      const validateList = (entries: readonly string[], label: string) => {
        for (let idx = 0; idx < entries.length; idx += 1) {
          const item = entries[idx] ?? ''
          const check = validateSingleIpOrCidr(item)
          if (!check.valid) {
            throw new ConsoleServiceError({
              kind: 'validation',
              code: 'validation_error',
              message: `${label} 第 ${idx + 1} 行：${check.reason}`,
              outcomeUnknown: false,
            })
          }
        }
      }

      // 独立写请求直达 POST /api/security/ip-policy，按实际改动域提交并绑定对应版本号，严禁借道 POST /api/settings
      const body: Record<string, unknown> = {}
      if (hasIpAccess && input.ipAccess) {
        validateList(input.ipAccess.allow, '全局允许名单（ip_access.allow）')
        validateList(input.ipAccess.deny, '全局拒绝名单（ip_access.deny）')
        body.ip_access = {
          allow: [...input.ipAccess.allow],
          deny: [...input.ipAccess.deny],
        }
        body.expected_global_generation = input.expectedGlobalGeneration
      }
      if (hasTrustedProxies && input.trustedProxies) {
        validateList(input.trustedProxies, '可信反向代理（trusted_proxies）')
        body.trusted_proxies = [...input.trustedProxies]
        body.expected_trusted_proxies_generation =
          input.expectedTrustedProxiesGeneration
      }

      const res = await authRuntime.protectedPost('/api/security/ip-policy', {
        body,
        signal,
      })
      try {
        return parseSecurityIpPolicyUpdateResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '保存访问控制策略响应格式异常，无法确认是否已生效，请先刷新策略核实当前状态。',
        )
      }
    },

    // -----------------------------------------------------------------------
    // C07 备份恢复独立工作区（/api/backups* & /api/settings backup 段）
    // -----------------------------------------------------------------------

    listBackups: async (signal?: AbortSignal): Promise<BackupListSnapshot> => {
      const res = await authRuntime.protectedGet('/api/backups', { signal })
      try {
        return parseBackupListResponse(res.data)
      } catch {
        throw wrapSchemaError('备份归档列表响应格式异常，请稍后重试。')
      }
    },

    createBackup: async (
      input: BackupCreateInput,
      signal?: AbortSignal,
    ): Promise<BackupCreateResult> => {
      const includeImages = input.includeImages === true
      const encrypt = input.encrypt === true
      const body: Record<string, unknown> = {
        include_images: includeImages,
        encrypt,
      }
      if (encrypt) {
        const passphrase = input.passphrase ?? ''
        const confirmPassphrase = input.confirmPassphrase ?? ''
        if (!passphrase.trim()) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: '开启加密备份时必须填写非空备份密码。',
            outcomeUnknown: false,
          })
        }
        if (
          input.confirmPassphrase !== undefined &&
          passphrase !== confirmPassphrase
        ) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: '两次输入的备份密码不一致。',
            outcomeUnknown: false,
          })
        }
        // 密码保留原始字符，绝不 trim
        body.passphrase = passphrase
        if (input.confirmPassphrase !== undefined) {
          body.confirm_passphrase = confirmPassphrase
        }
      } else if (input.passphrase && input.passphrase.length > 0) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '未开启加密开关时不可提交备份密码。',
          outcomeUnknown: false,
        })
      }

      const res = await authRuntime.protectedPost('/api/backups', {
        body,
        timeoutMs: 300_000,
        signal,
      })
      try {
        return parseBackupCreateResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '创建备份归档响应格式异常，无法确认是否已落盘，请刷新备份列表核实，切勿盲目重试。',
        )
      }
    },

    uploadBackup: async (
      file: File,
      signal?: AbortSignal,
    ): Promise<BackupUploadResult> => {
      if (!(file instanceof File) || file.size <= 0) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '请选择有效的非空备份归档文件（.zip 或 .zip.age）。',
          outcomeUnknown: false,
        })
      }
      const maxUploadBytes = 512 * 1024 * 1024
      if (file.size > maxUploadBytes) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'request_too_large',
          message: '上传备份文件超过 512 MiB 上限，已阻止上传。',
          outcomeUnknown: false,
        })
      }

      const form = new FormData()
      form.append('file', file, file.name)

      const res = await authRuntime.protectedPost('/api/backups/upload', {
        body: form,
        timeoutMs: 300_000,
        signal,
      })
      try {
        return parseBackupUploadResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '上传备份响应格式异常，无法确认文件是否已落盘，请刷新备份列表核实。',
        )
      }
    },

    inspectBackup: async (
      input: BackupInspectInput,
      signal?: AbortSignal,
    ): Promise<BackupInspectPreview> => {
      const id = input.id?.trim() ?? ''
      const fileName = input.fileName?.trim() ?? ''
      if (!id && !fileName) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '预检备份必须指定备份 ID 或归档文件名。',
          outcomeUnknown: false,
        })
      }
      const body: Record<string, unknown> = {}
      if (id) body.id = id
      if (fileName) body.file_name = fileName
      // 密码保留原值，空字符串不传
      if (typeof input.passphrase === 'string' && input.passphrase.length > 0) {
        body.passphrase = input.passphrase
      }

      const res = await authRuntime.protectedPost('/api/backups/inspect', {
        body,
        timeoutMs: 120_000,
        signal,
      })
      try {
        return parseBackupInspectResponse(res.data)
      } catch {
        throw wrapSchemaError('备份预检响应格式异常，请稍后重新预检。')
      }
    },

    restoreBackup: async (
      input: BackupRestoreInput,
      signal?: AbortSignal,
    ): Promise<BackupRestoreResult> => {
      const id = input.id?.trim() ?? ''
      const fileName = input.fileName?.trim() ?? ''
      const expectedSha = input.expectedArchiveSha256.trim()
      const expectedInstance = input.expectedInstanceId.trim()
      if (!id && !fileName) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'invalid_request',
          message: '执行恢复必须指定备份 ID 或归档文件名。',
          outcomeUnknown: false,
        })
      }
      if (!expectedSha || !expectedInstance) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'confirmation_mismatch',
          message: '缺少预检绑定的归档摘要或目标实例标识，请先完成预检再确认恢复。',
          outcomeUnknown: false,
        })
      }

      const body: Record<string, unknown> = {
        confirm_overwrite: input.confirmOverwrite === true,
        expected_archive_sha256: expectedSha,
        expected_instance_id: expectedInstance,
      }
      if (id) body.id = id
      if (fileName) body.file_name = fileName
      if (typeof input.passphrase === 'string' && input.passphrase.length > 0) {
        body.passphrase = input.passphrase
      }

      // 严禁自动重试恢复请求；任何超时/网络中断均以 outcomeUnknown=true 返回，要求先核查维护态
      const res = await authRuntime.protectedPost('/api/backups/restore', {
        body,
        timeoutMs: 300_000,
        signal,
      })
      try {
        return parseBackupRestoreResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '备份恢复响应格式异常，无法确认服务端恢复与维护状态，请先刷新检查维护态与操作记录，切勿重试。',
        )
      }
    },

    downloadBackup: (
      idOrFileName: string,
      signal?: AbortSignal,
    ): Promise<BackupDownloadResult> => {
      return authRuntime.protectedBackupDownload(idOrFileName, signal)
    },

    getBackupSettings: async (
      signal?: AbortSignal,
    ): Promise<BackupSettingsSnapshot> => {
      const res = await authRuntime.protectedGet('/api/settings', { signal })
      try {
        return parseBackupSettingsResponse(res.data)
      } catch {
        throw wrapSchemaError('备份配置响应格式异常，请稍后重试。')
      }
    },

    updateBackupSettings: async (
      input: BackupSettingsUpdateInput,
      signal?: AbortSignal,
    ): Promise<BackupSettingsUpdateResult> => {
      const cfg = input.backup
      if (
        !Number.isSafeInteger(cfg.intervalMinutes) ||
        cfg.intervalMinutes < 1
      ) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '备份间隔（分钟）必须是大于等于 1 的整数。',
          outcomeUnknown: false,
        })
      }
      if (!Number.isSafeInteger(cfg.rotationKeep) || cfg.rotationKeep < 0) {
        throw new ConsoleServiceError({
          kind: 'validation',
          code: 'validation_error',
          message: '保留份数必须是大于等于 0 的整数。',
          outcomeUnknown: false,
        })
      }

      const rawAccessKeyId = cfg.accessKeyId ?? ''
      const rawSecretAccessKey = cfg.secretAccessKey ?? ''
      const rawPassphrase = cfg.passphrase ?? ''

      const assertSafeBackupSecretField = (raw: string, label: string) => {
        if (raw.length > 0 && raw.trim().length === 0) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'validation_error',
            message: `${label} 不可仅填写空白字符，请留空沿用原值或输入有效新值。`,
            outcomeUnknown: false,
          })
        }
        const trimmed = raw.trim()
        if (trimmed === '********' || trimmed.includes('[REDACTED]')) {
          throw new ConsoleServiceError({
            kind: 'validation',
            code: 'masked_value_requires_full_replacement',
            message: `${label} 不可提交打码占位，请留空沿用原值或输入完整新值。`,
            outcomeUnknown: false,
          })
        }
      }

      assertSafeBackupSecretField(rawAccessKeyId, 'Access Key ID')
      assertSafeBackupSecretField(rawSecretAccessKey, 'Secret Access Key')
      assertSafeBackupSecretField(rawPassphrase, '加密口令')

      const accessKeyId = rawAccessKeyId.trim()
      const secretAccessKey = rawSecretAccessKey.trim()
      const passphrase = rawPassphrase.trim()

      const includeWire: Record<string, boolean> = {}
      for (const key of BACKUP_INCLUDE_KEYS) {
        includeWire[key] = cfg.include[key] === true
      }

      const backupPatch: Record<string, unknown> = {
        enabled: cfg.enabled === true,
        provider: 'cloudflare_r2',
        account_id: cfg.accountId.trim(),
        access_key_id: accessKeyId,
        has_access_key_id:
          accessKeyId.length > 0 ? true : cfg.hasAccessKeyId === true,
        secret_access_key: secretAccessKey,
        has_secret_access_key:
          secretAccessKey.length > 0 ? true : cfg.hasSecretAccessKey === true,
        bucket: cfg.bucket.trim(),
        prefix: cfg.prefix.trim() || 'backups',
        interval_minutes: cfg.intervalMinutes,
        rotation_keep: cfg.rotationKeep,
        encrypt: cfg.encrypt === true,
        passphrase,
        has_passphrase:
          passphrase.length > 0 ? true : cfg.hasPassphrase === true,
        include: includeWire,
      }

      const body: Record<string, unknown> = {
        patch: { backup: backupPatch },
      }
      attachRequiredControlMeta(body, input, '保存远端 R2 备份配置')

      const res = await authRuntime.protectedPost('/api/settings', {
        body,
        signal,
      })
      try {
        return parseBackupSettingsUpdateResponse(res.data)
      } catch {
        throw wrapWriteSchemaError(
          '保存备份配置响应格式异常，无法确认是否已生效，请刷新核实最新配置。',
        )
      }
    },

    // -----------------------------------------------------------------------
    // F4 受控同源私有媒体二进制读取
    // -----------------------------------------------------------------------

    fetchPrivateMediaBlob: (
      rawUrl: string,
      options?: FetchPrivateMediaOptions,
    ): Promise<PrivateMediaBlobResult> => {
      return authRuntime.protectedMediaFetch(rawUrl, options)
    },
  }
}

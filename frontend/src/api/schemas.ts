import { z } from 'zod'
import { BACKUP_INCLUDE_KEYS } from '@/contracts/console'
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
  AccountJobAction,
  AccountJobPreviewResult,
  AccountJobSampleTarget,
  AccountJobScopeKind,
  AccountJobSubmitResult,
  AccountProbeResult,
  AccountRecord,
  AccountRefreshResult,
  AccountUpdateResult,
  AccountUsageEntry,
  AccountUsageSnapshot,
  AdminOperationActorType,
  AdminOperationCancelResult,
  AdminOperationCounts,
  AdminOperationDetailResult,
  AdminOperationEvent,
  AdminOperationHeader,
  AdminOperationItem,
  AdminOperationItemsResult,
  AdminOperationItemStatus,
  AdminOperationKind,
  AdminOperationListResult,
  AdminOperationsSummary,
  AdminOperationStatus,
  ApiKeyDeleteResult,
  ApiKeyListSnapshot,
  ApiKeyMutationResult,
  ApiKeyRecord,
  ApiKeyRouteId,
  ApiKeyUsageSummary,
  BackupCreateResult,
  BackupIncludeKey,
  BackupIncludeMap,
  BackupInspectImpactSummary,
  BackupInspectPreview,
  BackupListSnapshot,
  BackupManifestSummary,
  BackupRestoreResult,
  BackupSettingsConfig,
  BackupSettingsSnapshot,
  BackupSettingsUpdateResult,
  BackupSummaryItem,
  BackupUploadResult,
  CallCallerKind,
  CallCaptureHealth,
  CallFinalStatus,
  CallIdempotencyOutcome,
  CallLinkedTaskImage,
  CallLinkedTaskRecoveryEvent,
  CallLinkedTaskSummary,
  CallRecordDetail,
  CallRecordSummary,
  CallRecordsDeleteResult,
  CallRecordsListResult,
  CallRecordsSummary,
  CallRequestParamsSnapshot,
  CallRequestSnapshot,
  CallResponseSnapshot,
  CallTaskCorrelationStatus,
  CallTraceSnapshot,
  CallTraceStageSpan,
  CallTraceSubEvent,
  ConsoleTaskCancelResult,
  ConsoleTaskSnapshot,
  DiagnosticImageOutputItem,
  DiagnosticImageResult,
  GalleryCounts,
  GalleryDeleteGlobalTagResult,
  GalleryGroupItem,
  GalleryImageItem,
  GalleryImagesResponse,
  GalleryMediaType,
  GalleryTagsResponse,
  GalleryUpdateTagsResult,
  ChatGPTChannelSettings,
  ImageErrorMessageKey,
  ImageErrorMessagesMap,
  ImageStorageMode,
  ImageUpscaleEngine,
  ManagedChannelSettings,
  ImageStorageNodeItem,
  ImageStorageNodesSnapshot,
  ImageStorageSettingsSnapshot,
  ImageStorageSettingsUpdateResult,
  ImageStorageSummary,
  ImageStorageWebdavNodeConfig,
  ImageTaskArtifactItem,
  ImageTaskDetailItem,
  ImageTaskDetailResponse,
  ImageTaskRecoveryView,
  ImageTaskRelatedLogItem,
  ImageTaskRelatedLogsView,
  ImageTaskSettlementState,
  ImageTaskSettlementView,
  ImageTasksListResponse,
  ImageTaskStorageSummary,
  ImageTaskSummaryItem,
  LocalRetentionReport,
  MediaSyncBatchSummary,
  MediaSyncJobItem,
  MediaSyncJobSourceKind,
  MediaSyncJobsListResult,
  MediaSyncJobsSummary,
  MediaSyncJobStatus,
  ModelCatalogLineItem,
  ModelCatalogLineStatus,
  ModelCatalogSnapshot,
  MonitorCallDetailResult,
  MonitorCallRecord,
  MonitorDashboardDetailScope,
  MonitorDashboardLine,
  MonitorDashboardSeriesPoint,
  MonitorDashboardTotals,
  MonitorDashboardUnassigned,
  MonitorRealtimeDashboard,
  MonitorRealtimeSnapshot,
  MonitorStageEvent,
  MonitorStageSpan,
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
  PendingVerificationListItem,
  PendingVerificationSource,
  PendingVerificationsResponse,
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
  ProxyTestResult,
  RemoteRetentionReport,
  ResolvedPendingVerificationSummary,
  ResolvePendingVerificationResult,
  RuntimeLogItem,
  RuntimeLogsResponse,
  SecurityIpPolicySnapshot,
  SecurityIpPolicyUpdateResult,
  SettingsApplyMode,
  SettingsLogLevel,
  StorageInfoPoolStats,
  StorageInfoSnapshot,
  StorageReconcileResult,
  StorageRetentionRunResult,
  StorageSyncErrorItem,
  StorageSyncHistoryResult,
  StorageSyncRetryResult,
  StorageSyncStatusSnapshot,
  SystemLogDetail,
  SystemLogItem,
  SystemLogsDeleteResult,
  SystemLogsResponse,
  SystemLogsScope,
  SystemSettingsSnapshot,
  SystemSettingsUpdateResult,
  ThumbnailCleanupResult,
  WebdavNodeTestResult,
} from '@/contracts/console'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { composePrivateMediaUrl } from '@/lib/mediaPaths'
import { sanitizeSyncError } from '@/lib/mediaReplica'
import { isValidOpsTaskId } from '@/lib/opsHandoff'
import type { AccountChannel } from '@/lib/routes'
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
export type WireProxyTestResponse =
  components['schemas']['ProxyTestResponse']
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
export type WireAdminSettingsImageStorageSummary =
  components['schemas']['AdminSettingsImageStorageSummary']
export type WireAdminSettingsImageStorageNodeSummary =
  components['schemas']['AdminSettingsImageStorageNodeSummary']
export type WireStorageInfoResponse =
  components['schemas']['StorageInfoResponse']
export type WireWebDAVTestRequest = components['schemas']['WebDAVTestRequest']
export type WireWebDAVTestResponse = components['schemas']['WebDAVTestResponse']
export type WireMediaSyncJobItem = components['schemas']['MediaSyncJobItem']
export type WireMediaSyncBatchSummary =
  components['schemas']['MediaSyncBatchSummary']
export type WireMediaSyncJobsSummary =
  components['schemas']['MediaSyncJobsSummary']
export type WireMediaSyncJobsListResponse =
  components['schemas']['MediaSyncJobsListResponse']
export type WireSystemLogItem = components['schemas']['SystemLogItem']
export type WireSystemLogDetail = components['schemas']['SystemLogDetail']
export type WireLogsDeleteResponse = components['schemas']['LogsDeleteResponse']
export type WireRuntimeLogsListResponse =
  components['schemas']['RuntimeLogsListResponse']
export type WireImageTaskListResponse =
  components['schemas']['ImageTaskListResponse']
export type WireImageTaskDetailResponse =
  components['schemas']['ImageTaskDetailResponse']
export type WireGalleryListResponse =
  components['schemas']['GalleryListResponse']
export type WireGalleryTagsListResponse =
  components['schemas']['GalleryTagsListResponse']
export type WireGallerySetTagsResponse =
  components['schemas']['GallerySetTagsResponse']
export type WireGalleryDeleteTagResponse =
  components['schemas']['GalleryDeleteTagResponse']
export type WireGalleryStorageStatsResponse =
  components['schemas']['GalleryStorageStatsResponse']
export type WireMediaSyncStatusResponse =
  components['schemas']['MediaSyncStatusResponse']
export type WireMediaSyncHistoryResponse =
  components['schemas']['MediaSyncHistoryResponse']
export type WireMediaSyncRetryResponse =
  components['schemas']['MediaSyncRetryResponse']
export type WireAccountJobPreviewRequest =
  components['schemas']['AccountJobPreviewRequest']
export type WireAccountJobPreviewResponse =
  components['schemas']['AccountJobPreviewResponse']
export type WireAccountJobSubmitRequest =
  components['schemas']['AccountJobSubmitRequest']
export type WireAccountJobSubmitResponse =
  components['schemas']['AccountJobSubmitResponse']
export type WireAdminOperationsListResponse =
  components['schemas']['AdminOperationsListResponse']
export type WireAdminOperationDetailResponse =
  components['schemas']['AdminOperationDetailResponse']
export type WireAdminOperationItemsResponse =
  components['schemas']['AdminOperationItemsResponse']
export type WireAdminOperationCancelResponse =
  components['schemas']['AdminOperationCancelResponse']
export type WireAdminOperationHeader =
  components['schemas']['AdminOperationHeader']
export type WireAdminOperationItem =
  components['schemas']['AdminOperationItem']
export type WireAdminOperationEvent =
  components['schemas']['AdminOperationEvent']
export type WireMediaReconcileResponse =
  components['schemas']['MediaReconcileResponse']
export type WireMediaRetentionRunResponse =
  components['schemas']['MediaRetentionRunResponse']
export type WireModelCatalogResponse =
  components['schemas']['ModelCatalogResponse']
export type WireDiagnosticsImageResponse =
  components['schemas']['DiagnosticsImageResponse']
export type WirePendingVerificationListResponse =
  components['schemas']['PendingVerificationListResponse']
export type WireResolvePendingVerificationResponse =
  components['schemas']['ResolvePendingVerificationResponse']
export type WireCallCaptureHealth =
  components['schemas']['CallCaptureHealth']
export type WireCallFinalStatus = components['schemas']['CallFinalStatus']
export type WireCallIdempotencyOutcome =
  components['schemas']['CallIdempotencyOutcome']
export type WireCallRecordSummary =
  components['schemas']['CallRecordSummary']
export type WireCallRecordsSummary =
  components['schemas']['CallRecordsSummary']
export type WireCallRecordsListResponse =
  components['schemas']['CallRecordsListResponse']
export type WireCallTraceStageSpan =
  components['schemas']['CallTraceStageSpan']
export type WireCallTraceSubEvent =
  components['schemas']['CallTraceSubEvent']
export type WireCallTraceSnapshot =
  components['schemas']['CallTraceSnapshot']
export type WireCallRequestSnapshot =
  components['schemas']['CallRequestSnapshot']
export type WireCallResponseSnapshot =
  components['schemas']['CallResponseSnapshot']
export type WireCallLinkedTaskImage =
  components['schemas']['CallLinkedTaskImage']
export type WireCallLinkedTaskRecoveryEvent =
  components['schemas']['CallLinkedTaskRecoveryEvent']
export type WireCallLinkedTaskSummary =
  components['schemas']['CallLinkedTaskSummary']
export type WireCallRecordDetailResponse =
  components['schemas']['CallRecordDetailResponse']
export type WireCallRecordsDeleteRequest =
  components['schemas']['CallRecordsDeleteRequest']
export type WireCallRecordsDeleteResponse =
  components['schemas']['CallRecordsDeleteResponse']
export type WireBackupsListResponse =
  components['schemas']['BackupsListResponse']
export type WireBackupCreateResponse =
  components['schemas']['BackupCreateResponse']
export type WireBackupUploadResponse =
  components['schemas']['BackupUploadResponse']
export type WireBackupInspectResponse =
  components['schemas']['BackupInspectResponse']
export type WireBackupRestoreResponse =
  components['schemas']['BackupRestoreResponse']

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
  generation?: number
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
    /^(?:__Secure-[A-Za-z0-9_.-]+|__Host-[A-Za-z0-9_.-]+|cf_clearance|session_token|access_token|refresh_token|id_token|auth_token|resolution_token|jovemage_session|csrf_token)\s*=/i.test(
      trimmed,
    )
  ) {
    return true
  }
  if (
    /^(?:jm_live_[A-Za-z0-9_-]{6,}|sk-[A-Za-z0-9_-]{8,}|sess[_-][A-Za-z0-9._-]{6,}|rt_[A-Za-z0-9._-]{6,}|rtok_[A-Za-z0-9._-]{3,}|at_[A-Za-z0-9_-]{6,})/i.test(
      trimmed,
    )
  ) {
    return true
  }
  if (/^[a-z][a-z0-9+.-]*:\/\/(?!\[REDACTED\]@)[^/\s?#]+:[^/\s?#]+@/i.test(trimmed)) {
    return true
  }
  const colonProxyMatch = /^[^/\s:]+:(\d{1,5}):[^/\s:]+:([^/\s:]+)$/.exec(trimmed)
  if (colonProxyMatch) {
    const port = Number(colonProxyMatch[1])
    if (
      Number.isInteger(port) &&
      port >= 1 &&
      port <= 65535 &&
      colonProxyMatch[2] !== '[REDACTED]'
    ) {
      return true
    }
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
const EMBEDDED_DATA_IMAGE_URL_RE =
  /data:image\/[^;\s"'`<>]+;base64,[A-Za-z0-9+/=]+/gi
const EMBEDDED_JSON_B64_RE = /("b64_json"\s*:\s*")([A-Za-z0-9+/=]+)(")/gi
const EMBEDDED_PROXY_CREDS_RE = /([a-z][a-z0-9+.-]*:\/\/)([^/\s?#]+)@/gi
const EMBEDDED_COLON_PROXY_CREDS_RE =
  /(?<![A-Za-z0-9_.:/-])([a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?)*):(\d{1,5}):([^/\s:@,;'"`<>]+):([^/\s:,;'"`<>]+)(?=$|[\s,;'"`<>)\]}])/g
const EMBEDDED_AUTH_HEADER_RE =
  /\bauthorization\s*:\s*(?:(?:bearer|basic)\s+)?[^\s,;'"`<>]+/gi
const EMBEDDED_BEARER_BASIC_RE = /\b(?:bearer|basic)\s+[^\s,;'"`<>]+/gi
const EMBEDDED_COOKIE_KV_RE =
  /(?<![A-Za-z0-9_.-])(?:__Secure-[A-Za-z0-9_.-]+|__Host-[A-Za-z0-9_.-]+|cf_clearance|session_token|access_token|refresh_token|id_token|auth_token|resolution_token|jovemage_session|csrf_token)\s*=\s*[^\s,;'"`<>]+/gi
const EMBEDDED_JWT_RE =
  /(?<![A-Za-z0-9_-])eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]{4,})?/g
const EMBEDDED_SECRET_PREFIX_RE =
  /(?<![A-Za-z0-9_-])(?:jm_live_[A-Za-z0-9_-]{6,}|sk-[A-Za-z0-9_-]{8,}|sess[_-][A-Za-z0-9._-]{6,}|rt_[A-Za-z0-9._-]{6,}|rtok_[A-Za-z0-9._-]{3,}|at_[A-Za-z0-9_-]{6,})/gi

/**
 * 扫描并掩码替换句子中内嵌的 JWT、Bearer/Basic 令牌、常见密钥前缀（含 rtok_）、
 * 常见 Cookie 键值、含口令代理 URL、四段式代理凭据与 data:image base64 负载。
 * 保留非敏感诊断上下文，杜绝服务端句子级错误携带凭据穿透进 Query 缓存或界面。
 */
export function maskEmbeddedCredentials(value: string): string {
  if (!value) return value
  return value
    .replace(EMBEDDED_DATA_IMAGE_URL_RE, '[REDACTED_BINARY]')
    .replace(EMBEDDED_JSON_B64_RE, '$1[REDACTED_BINARY]$3')
    .replace(EMBEDDED_PROXY_CREDS_RE, '$1[REDACTED]@')
    .replace(
      EMBEDDED_COLON_PROXY_CREDS_RE,
      (match, host: string, portStr: string, _user: string, pass: string) => {
        const port = Number(portStr)
        if (!Number.isInteger(port) || port < 1 || port > 65535) {
          return match
        }
        if (pass === '[REDACTED]') {
          return match
        }
        return `${host}:${portStr}:[REDACTED]`
      },
    )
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
  // 已认证管理员账号台账展示完整非凭据邮箱/标识；任何疑似凭据字符一律拒绝并回退安全不透明 ID
  for (const field of ['email', 'user_id', 'account_id'] as const) {
    const candidate = asOptionalTrimmedString(item[field])
    if (candidate && !looksLikeCredentialString(candidate)) {
      return candidate
    }
  }
  return safeId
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
  generation: nonNegIntSchema.optional(),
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
    ...(parsed.generation !== undefined
      ? { generation: parsed.generation }
      : {}),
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
  errorType: string | null
  elapsedMs: number | null
  kind: ApiErrorKind
  message: string
  retryAfterSeconds: number | null
  conflictGeneration: number | null
}

const errorDetailStringFieldSchema = z.string()
const errorDetailNonNegNumberFieldSchema = z.number().finite().min(0)

// 允许任意对象结构承载 detail，各字段在 parseApiErrorEnvelope 中独立 safeParse 容错提取，
// 防止 elapsed_ms / retry_after_secs 等可选字段为 null 或单一畸形字段吞掉稳定 code。
const errorDetailObjectWireSchema = z.record(z.string(), z.unknown())

const errorEnvelopeWireSchema = z.object({
  detail: z.union([z.string(), errorDetailObjectWireSchema]),
})

const SAFE_ERROR_CODE_RE = /^[a-z][a-z0-9_]{0,63}$/
const SAFE_ERROR_TYPE_RE = /^[a-z][a-z0-9_.-]{0,63}$/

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
  audit_unavailable: {
    kind: 'unavailable',
    message: '管理审计记录存储暂不可用，为保证操作可追溯本次写入已拒绝，请检查数据库后重试',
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
  // --- C02 账号并行作业与通用管理操作底座 ---
  scope_changed: {
    kind: 'conflict',
    message: '目标范围自预览后已发生变化，请重新预览确认后再提交',
  },
  confirmation_required: {
    kind: 'validation',
    message: '删除操作缺少必需的显式确认条件，请核对后重试',
  },
  empty_target: {
    kind: 'validation',
    message: '当前范围未匹配任何目标账号，无需提交作业',
  },
  queue_saturated: {
    kind: 'rate_limited',
    message: '并发管理作业队列已满，请等待已有批次结束后再试',
  },
  account_jobs_unavailable: {
    kind: 'unavailable',
    message: '账号并行作业引擎尚未启用或暂不可用，请稍后重试',
  },
  admin_operations_unavailable: {
    kind: 'unavailable',
    message: '管理操作仓库暂不可用，请稍后重试',
  },
  operation_not_found: {
    kind: 'validation',
    message: '未找到指定的管理操作记录，可能已过期或不存在',
  },
  not_cancellable: {
    kind: 'conflict',
    message: '该管理操作当前不可取消或已进入终态',
  },
  admin_operation_failed: {
    kind: 'server_error',
    message: '管理操作处理失败，请稍后重试',
  },
  // --- F4 日志删除、图片任务、图库标签、副本存储与单图诊断/待核验 ---
  request_too_large: {
    kind: 'validation',
    message: '请求体大小超过服务端限制，请精简数据或文件后重试',
  },
  payload_too_large: {
    kind: 'validation',
    message: '请求载荷大小超过服务端限制，请精简输入后重试',
  },
  stale_write: {
    kind: 'conflict',
    message: '底层数据已被外部修改，请刷新核对当前状态后再操作',
  },
  logs_unavailable: {
    kind: 'unavailable',
    message: '日志存储暂不可用，请检查服务与数据库状态后重试',
  },
  logs_delete_failed: {
    kind: 'server_error',
    message: '日志删除失败，请刷新核对当前列表后重试',
  },
  image_tasks_not_ready: {
    kind: 'unavailable',
    message: '图片任务查询服务尚未装配，请检查服务状态后重试',
  },
  image_tasks_read_failed: {
    kind: 'unavailable',
    message: '图片任务查询失败，请检查数据库连接后重试',
  },
  invalid_task_id: {
    kind: 'validation',
    message: '任务 ID 格式无效，仅允许 1–128 位字母、数字及 _ . : -，且不能为 . 或包含 ..',
  },
  invalid_status: {
    kind: 'validation',
    message: '状态筛选参数无效，请重新选择有效状态',
  },
  invalid_date: {
    kind: 'validation',
    message: '日期参数格式无效，请使用合法公历 YYYY-MM-DD',
  },
  invalid_page_size: {
    kind: 'validation',
    message: '每页条数参数无效，请选择允许的分页档位',
  },
  invalid_page: {
    kind: 'validation',
    message: '页码参数无效，必须为正整数且未超出分页上限',
  },
  gallery_read_failed: {
    kind: 'unavailable',
    message: '图库列表读取失败，请检查数据库连接后重试',
  },
  images_read_failed: {
    kind: 'unavailable',
    message: '图库图片读取失败，请检查数据库连接后重试',
  },
  gallery_not_ready: {
    kind: 'unavailable',
    message: '图库目录服务尚未装配，请检查服务配置后重试',
  },
  gallery_tags_read_failed: {
    kind: 'unavailable',
    message: '图库标签读取失败，请检查数据库连接后重试',
  },
  stale_gallery_tags: {
    kind: 'conflict',
    message: '图库标签数据已被外部修改，请刷新图库后重试',
  },
  gallery_unavailable: {
    kind: 'unavailable',
    message: '图库标签存储暂不可用，请检查存储状态后重试',
  },
  gallery_write_failed: {
    kind: 'server_error',
    message: '图库标签写入失败，请刷新核对当前标签后重试',
  },
  tags_write_failed: {
    kind: 'server_error',
    message: '图片标签保存失败，请刷新核对后重试',
  },
  image_not_found: {
    kind: 'validation',
    message: '目标图片不存在或已被移除，请刷新图库后重试',
  },
  image_unavailable: {
    kind: 'unavailable',
    message: '图片原文件当前不可用，请检查本地或远端存储副本状态',
  },
  reconcile_failed: {
    kind: 'unavailable',
    message: '本地原图完整性核验失败，请稍后重试',
  },
  reconcile_staging_failed: {
    kind: 'unavailable',
    message: '本地私有暂存原图核验失败，请稍后重试',
  },
  reconcile_remote_failed: {
    kind: 'unavailable',
    message: 'WebDAV 远端副本核验失败，请检查节点连通性后重试',
  },
  webdav_client_unavailable: {
    kind: 'unavailable',
    message: 'WebDAV 存储客户端尚未装配，请检查图片存储配置',
  },
  media_sync_status_failed: {
    kind: 'unavailable',
    message: '同步队列状态读取失败，请稍后重试',
  },
  media_sync_jobs_failed: {
    kind: 'unavailable',
    message: '同步作业列表读取失败，请稍后重试',
  },
  media_sync_not_ready: {
    kind: 'unavailable',
    message: 'WebDAV 补传同步引擎尚未装配，请检查图片存储配置',
  },
  storage_sync_unavailable: {
    kind: 'unavailable',
    message: '存储同步服务暂不可用，请稍后重试',
  },
  storage_paused: {
    kind: 'maintenance',
    message: '存储同步队列当前处于暂停状态，请稍后查看或解除暂停后再操作',
  },
  history_sync_failed: {
    kind: 'unavailable',
    message: '发起历史图片补传入队失败，请检查节点状态后重试',
  },
  node_disabled: {
    kind: 'validation',
    message: '目标 WebDAV 节点当前已停用，请先启用该节点或选择其他已启用节点',
  },
  storage_node_disabled: {
    kind: 'validation',
    message: '目标存储节点当前已停用，请先启用该节点或选择其他已启用节点',
  },
  node_not_configured: {
    kind: 'validation',
    message: '请先配置并选择有效的已启用 WebDAV 目标节点',
  },
  storage_node_not_found: {
    kind: 'validation',
    message: '目标存储节点不存在，请刷新节点列表后重试',
  },
  media_sync_retry_failed: {
    kind: 'unavailable',
    message: '重新入队失败补传任务失败，请刷新同步状态后重试',
  },
  media_retention_not_ready: {
    kind: 'unavailable',
    message: '保留期清理引擎尚未装配，无法执行清理',
  },
  media_retention_run_failed: {
    kind: 'unavailable',
    message: '执行保留期清理失败，请检查存储与数据库状态后核对',
  },
  quota_confirmation_required: {
    kind: 'validation',
    message: '管理员单图诊断可能消耗真实上游额度，请先勾选显式确认后再提交',
  },
  unknown_model: {
    kind: 'validation',
    message: '所选图片模型不存在或不受当前实例支持，请刷新模型目录后重选',
  },
  channel_disabled: {
    kind: 'validation',
    message: '所选渠道当前已禁用，请启用该渠道或切换其他渠道',
  },
  channel_unavailable: {
    kind: 'unavailable',
    message: '所选渠道图片生成服务尚未装配或暂不可用，请稍后重试',
  },
  permission_denied: {
    kind: 'validation',
    message: '当前调用方无权访问所选渠道或模型',
  },
  unsupported_operation: {
    kind: 'validation',
    message: '所选渠道或模型不支持当前操作模式（例如非 ChatGPT 渠道不支持参考图编辑）',
  },
  edit_not_supported: {
    kind: 'validation',
    message: '当前渠道或模型不支持参考图编辑，仅支持文生图',
  },
  invalid_image: {
    kind: 'validation',
    message: '上传的参考图或蒙版未通过格式、大小或尺寸校验，请检查图片后重试',
  },
  missing_image: {
    kind: 'validation',
    message: '参考图编辑模式至少需要上传 1 张有效参考图',
  },
  mask_dimension_mismatch: {
    kind: 'validation',
    message: '蒙版尺寸必须与首张参考图尺寸完全一致，请调整后重试',
  },
  request_in_progress: {
    kind: 'conflict',
    message: '相同幂等键的请求正在执行或收尾中，请等待结果核查，切勿重复提交',
  },
  verification_pending: {
    kind: 'conflict',
    message: '上游受理结果未确认（verification_pending），任务已转入待核验，请前往任务或待核验面板核查，切勿直接重发',
  },
  insufficient_quota: {
    kind: 'unavailable',
    message: '可用账号图片额度或积分不足，请检查账号池余额后再试',
  },
  rate_limit_exceeded: {
    kind: 'rate_limited',
    message: '请求触发限流，请冷却结束后再试',
  },
  verification_required: {
    kind: 'unavailable',
    message: '上游账号触发人机或安全验证限制，请前往账号池检查并处理',
  },
  no_available_account: {
    kind: 'unavailable',
    message: '当前渠道暂无可用账号（可能全部禁用、冷却、限流或异常），请检查账号池状态',
  },
  no_available_accounts: {
    kind: 'unavailable',
    message: '当前渠道暂无可用账号（可能全部禁用、冷却、限流或异常），请检查账号池状态',
  },
  circuit_open: {
    kind: 'unavailable',
    message: '目标渠道熔断保护已开启，请稍后冷却恢复再试',
  },
  upstream_error: {
    kind: 'server_error',
    message: '上游服务返回异常或处理失败，请检查调用日志与任务状态后再决定后续操作',
  },
  pending_verifications_read_failed: {
    kind: 'unavailable',
    message: '待核验任务列表读取失败，请检查数据库连接后重试',
  },
  stale_resolution_token: {
    kind: 'conflict',
    message: '核验条件令牌无效、已过期或系统发生重启/维护，请刷新待核验列表后重新确认',
  },
  resolution_token_invalid: {
    kind: 'conflict',
    message: '核验条件令牌无效，请刷新待核验列表后重新确认',
  },
  resolution_token_expired: {
    kind: 'conflict',
    message: '核验条件令牌已过期，请刷新待核验列表后重新确认',
  },
  task_state_conflict: {
    kind: 'conflict',
    message: '任务状态已并发变化、正在恢复或已有结算/落盘证据，本次裁决已拒绝，请刷新待核验列表核对',
  },
  resolution_conflict: {
    kind: 'conflict',
    message: '任务核验状态冲突，本次裁决已拒绝，请刷新待核验列表核对最新状态',
  },
  // --- C07 备份归档、上传下载、预检与恢复状态机 ---
  backup_not_configured: {
    kind: 'unavailable',
    message: '备份目录或逻辑备份服务尚未配置，请检查实例启动参数',
  },
  backup_not_found: {
    kind: 'validation',
    message: '指定的备份归档不存在或已被移除，请刷新备份列表核实',
  },
  backup_list_failed: {
    kind: 'server_error',
    message: '读取备份归档列表失败，请稍后重试',
  },
  backup_create_failed: {
    kind: 'server_error',
    message: '创建备份归档失败，请检查存储空间与数据库状态后重试',
  },
  backup_upload_failed: {
    kind: 'server_error',
    message: '上传备份归档保存失败，请确认文件为合法的 jovemage-v3 归档',
  },
  backup_download_failed: {
    kind: 'server_error',
    message: '读取备份归档下载流失败，请稍后重试',
  },
  backup_inspect_failed: {
    kind: 'validation',
    message: '备份预检失败，请确认归档完整性或备份解密密码',
  },
  backup_restore_failed: {
    kind: 'server_error',
    message: '备份恢复失败，请先刷新核查系统维护状态后再决定下一步，切勿盲目重试',
  },
  password_required: {
    kind: 'validation',
    message: '该备份归档已加密，请输入创建时设置的独立备份密码',
  },
  invalid_password: {
    kind: 'validation',
    message: '备份解密密码错误，无法解密该加密归档',
  },
  confirmation_mismatch: {
    kind: 'conflict',
    message: '归档摘要、目标实例或覆盖确认已失效，请重新执行预检并核对确认',
  },
  restore_in_progress: {
    kind: 'conflict',
    message: '当前已有另一项备份恢复任务正在执行中，请勿并发发起恢复',
  },
  drain_timeout: {
    kind: 'unavailable',
    message: '等待在途生图任务或异步日志排空超时，已安全中止恢复且未修改任何原数据',
  },
  safety_snapshot_failed: {
    kind: 'server_error',
    message: '恢复前安全快照创建或校验失败，已安全中止恢复且未修改任何原数据',
  },
  rollback_failed: {
    kind: 'maintenance',
    message: '恢复失败且自动回滚未能确认完整，系统已锁定维护模式，禁止自动解锁，请核对安全快照或人工介入',
  },
  incompatible_format: {
    kind: 'validation',
    message: '备份归档格式或应用版本与当前实例不兼容，已拒绝执行',
  },
  integrity_check_failed: {
    kind: 'validation',
    message: '备份归档完整性、清单或 SHA-256 校验未通过，文件可能已损坏或被篡改',
  },
  archive_security_violation: {
    kind: 'validation',
    message: '备份文件名或归档内部条目违反安全约束，已拒绝处理',
  },
  target_not_empty: {
    kind: 'conflict',
    message: '恢复目标实例或目录非空，需完成预检与显式覆盖确认',
  },
  legacy_source_rejected: {
    kind: 'conflict',
    message: '源数据目录包含旧版遗留文件，拒绝导出备份',
  },
  target_in_use: {
    kind: 'conflict',
    message: '恢复目标路径与当前运行目录冲突，已拒绝执行',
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

export interface ParseApiErrorEnvelopeOptions {
  path?: string
}

export function parseApiErrorEnvelope(
  status: number,
  rawBody: unknown,
  retryAfterHeader?: string | null,
  options?: ParseApiErrorEnvelopeOptions,
): SafeApiError {
  const normalizedStatus = Number.isInteger(status) ? status : 0
  let extractedCode: string | null = null
  let extractedErrorType: string | null = null
  let extractedElapsedMs: number | null = null
  let bodyRetryAfter: number | undefined
  let conflictGeneration: number | null = null

  const envelope = errorEnvelopeWireSchema.safeParse(rawBody)
  if (
    envelope.success &&
    typeof envelope.data.detail === 'object' &&
    envelope.data.detail !== null &&
    !Array.isArray(envelope.data.detail)
  ) {
    const detail = envelope.data.detail

    // 各字段独立 safeParse：单个可选字段为 null 或畸形时绝不丢弃稳定 code 或其他合法字段
    const codeRes = errorDetailStringFieldSchema.safeParse(detail.code)
    if (codeRes.success) {
      const rawCode = codeRes.data.trim().toLowerCase()
      if (rawCode && SAFE_ERROR_CODE_RE.test(rawCode)) {
        extractedCode = rawCode
      }
    }

    const typeRes = errorDetailStringFieldSchema.safeParse(detail.type)
    if (typeRes.success) {
      const rawType = typeRes.data.trim().toLowerCase()
      if (rawType && SAFE_ERROR_TYPE_RE.test(rawType)) {
        extractedErrorType = rawType
      }
    }

    const elapsedRes = errorDetailNonNegNumberFieldSchema.safeParse(
      detail.elapsed_ms,
    )
    if (elapsedRes.success) {
      extractedElapsedMs = elapsedRes.data
    }

    const retryAfterRes = errorDetailNonNegNumberFieldSchema.safeParse(
      detail.retry_after_secs,
    )
    if (retryAfterRes.success) {
      bodyRetryAfter = retryAfterRes.data
    }

    // 仅提取非负安全整数版本，绝不透传任意服务端原始字符串
    if (isValidGeneration(detail.current_generation)) {
      conflictGeneration = detail.current_generation
    } else if (isValidGeneration(detail.generation)) {
      conflictGeneration = detail.generation
    }
  }

  const retryAfterSeconds = parseRetryAfterSeconds(retryAfterHeader, bodyRetryAfter)

  const catalogEntry =
    extractedCode && Object.prototype.hasOwnProperty.call(SAFE_ERROR_CATALOG, extractedCode)
      ? SAFE_ERROR_CATALOG[extractedCode]!
      : fallbackByHttpStatus(normalizedStatus)

  const normalizedPath = options?.path?.trim() ?? ''
  const isApiPath = normalizedPath.startsWith('/api/')
  const isAuthPath = normalizedPath.startsWith('/auth/')
  const isLoginRateLimit =
    isAuthPath || (!normalizedPath && extractedCode === 'rate_limited')

  let message = catalogEntry.message
  if (catalogEntry.kind === 'rate_limited') {
    if (isApiPath) {
      message =
        retryAfterSeconds !== null
          ? `请求触发限流，请在 ${retryAfterSeconds} 秒后重试`
          : '请求触发限流，请冷却结束后再试'
    } else if (isLoginRateLimit) {
      message =
        retryAfterSeconds !== null
          ? `登录尝试过于频繁，请在 ${retryAfterSeconds} 秒后重试`
          : '登录尝试过于频繁，请冷却结束后再试'
    } else {
      message =
        retryAfterSeconds !== null
          ? `请求触发限流，请在 ${retryAfterSeconds} 秒后重试`
          : '请求触发限流，请冷却结束后再试'
    }
  }

  return {
    status: normalizedStatus,
    code: extractedCode,
    errorType: extractedErrorType,
    elapsedMs: extractedElapsedMs,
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
const monitorLineIdSchema = z.enum(['web', 'codex', 'vivify', 'igly'])
const monitorChannelIdSchema = z.enum(['chatgpt', 'vivify', 'igly'])
const monitorDashboardLineKeySchema = z.enum([
  'chatgpt:web',
  'chatgpt:codex',
  'vivify:vivify',
  'igly:igly',
])
const monitorReasonCodeSchema = z.enum(['timeout'])
const monitorStageSpanStatusSchema = z.enum([
  'started',
  'ok',
  'failed',
  'skipped',
  'unknown',
])
const monitorDashboardRangeSecondsSchema = z.union([
  z.literal(300),
  z.literal(900),
])
const nullableNonNegIntSchema = nonNegIntSchema.nullable()
const nullableSuccessRateSchema = z.number().finite().min(0).max(100).nullable()
const monitorCountMapSchema = z.record(z.string(), nonNegIntSchema)

const monitorStageEventWireSchema = z.object({
  at: z.string(),
  call_id: nonEmptyTrimmedStringSchema,
  trace_id: z.string().optional(),
  channel_id: z.string().optional(),
  line_id: monitorLineIdSchema.optional(),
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
  line_id: monitorLineIdSchema.optional(),
  operation: z.string().optional(),
  identity_id: z.string().optional(),
  status: z.number().int().min(0).optional(),
  error: z.string().optional(),
  reason_code: monitorReasonCodeSchema.optional(),
  time: z.string().optional(),
  started_at: z.string().optional(),
  completed_at: z.string().optional(),
  duration_ms: nonNegIntSchema.optional(),
  elapsed_ms: nonNegIntSchema.optional(),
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

const monitorDashboardTotalsWireSchema = z.object({
  starts: nonNegIntSchema,
  rps: finiteNonNegNumberSchema,
  active: nonNegIntSchema,
  completed: nonNegIntSchema,
  success: nonNegIntSchema,
  failed: nonNegIntSchema,
  rate_limited: nonNegIntSchema,
  timeout: nonNegIntSchema,
  unknown: nonNegIntSchema,
  exceptions: nonNegIntSchema,
  success_rate: nullableSuccessRateSchema,
  avg_duration_ms: nullableFiniteNonNegNumberSchema,
  p95_duration_ms: nullableNonNegIntSchema,
  p95_approx: z.boolean(),
  p95_lower_ms: nullableNonNegIntSchema,
  p95_overflow: z.boolean(),
  p95_degraded: z.boolean(),
  duration_sample_count: nonNegIntSchema,
  slow_count: nonNegIntSchema,
  very_slow_count: nonNegIntSchema,
})

const monitorDashboardLineWireSchema = z
  .object({
    key: monitorDashboardLineKeySchema,
    channel_id: monitorChannelIdSchema,
    line_id: monitorLineIdSchema,
    label: nonEmptyTrimmedStringSchema,
    active: nonNegIntSchema,
    assigned: nonNegIntSchema,
    completed: nonNegIntSchema,
    success: nonNegIntSchema,
    failed: nonNegIntSchema,
    rate_limited: nonNegIntSchema,
    timeout: nonNegIntSchema,
    unknown: nonNegIntSchema,
    exceptions: nonNegIntSchema,
    success_rate: nullableSuccessRateSchema,
    avg_duration_ms: nullableFiniteNonNegNumberSchema,
    p95_duration_ms: nullableNonNegIntSchema,
    p95_approx: z.boolean(),
    p95_lower_ms: nullableNonNegIntSchema,
    p95_overflow: z.boolean(),
    p95_degraded: z.boolean(),
    duration_sample_count: nonNegIntSchema,
  })
  .superRefine((line, ctx) => {
    if (`${line.channel_id}:${line.line_id}` !== line.key) {
      ctx.addIssue({
        code: 'custom',
        path: ['key'],
        message: 'dashboard line key 必须与 channel_id:line_id 一致',
      })
    }
  })

const monitorDashboardUnassignedWireSchema = z.object({
  active: nonNegIntSchema,
  completed: nonNegIntSchema,
  success: nonNegIntSchema,
  failed: nonNegIntSchema,
  rate_limited: nonNegIntSchema,
  timeout: nonNegIntSchema,
  unknown: nonNegIntSchema,
  exceptions: nonNegIntSchema,
})

const monitorDashboardSeriesPointWireSchema = z.object({
  at: nonEmptyTrimmedStringSchema,
  at_unix: nonNegIntSchema,
  covered: z.boolean(),
  rpm: nullableNonNegIntSchema,
  active: nullableNonNegIntSchema,
  p95_duration_ms: nullableNonNegIntSchema,
  p95_overflow: z.boolean(),
  p95_degraded: z.boolean(),
  failed_5s: nonNegIntSchema,
  rate_limited_5s: nonNegIntSchema,
})

const monitorDashboardDetailScopeWireSchema = z.object({
  active_returned: nonNegIntSchema,
  active_total: nonNegIntSchema,
  active_capacity: nonNegIntSchema,
  active_truncated: z.boolean(),
  recent_returned: nonNegIntSchema,
  recent_retained: nonNegIntSchema,
  recent_capacity: nonNegIntSchema,
  exceptions_returned: nonNegIntSchema,
  exceptions_retained: nonNegIntSchema,
  exceptions_capacity: nonNegIntSchema,
  exceptions_truncated: z.boolean(),
  events_returned: nonNegIntSchema,
  events_retained: nonNegIntSchema,
  events_capacity: nonNegIntSchema,
})

export const monitorRealtimeDashboardWireSchema = z
  .object({
    epoch: nonEmptyTrimmedStringSchema,
    as_of: nonEmptyTrimmedStringSchema,
    as_of_unix: nonNegIntSchema,
    range_seconds: monitorDashboardRangeSecondsSchema,
    window_seconds: posIntSchema,
    coverage_seconds: z.number().int().min(0).max(60),
    complete: z.boolean(),
    clock_reset: z.boolean(),
    totals: monitorDashboardTotalsWireSchema,
    lines: z.array(monitorDashboardLineWireSchema),
    unassigned: monitorDashboardUnassignedWireSchema,
    series: z.array(monitorDashboardSeriesPointWireSchema),
    detail_scope: monitorDashboardDetailScopeWireSchema,
    exceptions: z.array(monitorCallInfoWireSchema),
  })
  .superRefine((dashboard, ctx) => {
    if (dashboard.coverage_seconds > dashboard.window_seconds) {
      ctx.addIssue({
        code: 'custom',
        path: ['coverage_seconds'],
        message: 'coverage_seconds 不得大于 window_seconds',
      })
    }
    const seenKeys = new Set<string>()
    for (let i = 0; i < dashboard.lines.length; i += 1) {
      const key = dashboard.lines[i]!.key
      if (seenKeys.has(key)) {
        ctx.addIssue({
          code: 'custom',
          path: ['lines', i, 'key'],
          message: `dashboard lines 中存在重复线路键 ${key}`,
        })
      }
      seenKeys.add(key)
    }
  })

const monitorStageSpanWireSchema = z.object({
  stage: monitorStageNameSchema,
  status: monitorStageSpanStatusSchema,
  started_at: z.string().optional(),
  ended_at: z.string().optional(),
  start_elapsed_ms: nonNegIntSchema.optional(),
  end_elapsed_ms: nonNegIntSchema.optional(),
  duration_ms: nullableNonNegIntSchema.optional(),
  in_progress: z.boolean(),
  truncated: z.boolean(),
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
  dashboard: monitorRealtimeDashboardWireSchema.optional(),
})

export const monitorRealtimeDetailResponseWireSchema = z.object({
  detail: monitorCallInfoWireSchema,
  epoch: nonEmptyTrimmedStringSchema.optional(),
  as_of: nonEmptyTrimmedStringSchema.optional(),
  stage_breakdown: z.array(monitorStageSpanWireSchema).optional(),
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
  if (ev.line_id !== undefined) out.lineId = ev.line_id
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
  if (item.line_id !== undefined) out.lineId = item.line_id
  if (item.operation !== undefined) out.operation = item.operation
  if (item.identity_id !== undefined) out.identityId = item.identity_id
  if (item.status !== undefined) out.status = item.status
  if (item.error !== undefined) {
    out.error = sanitizeSafeErrorText(item.error) ?? ''
  }
  if (item.reason_code !== undefined) out.reasonCode = item.reason_code
  if (item.time !== undefined) out.time = item.time
  if (item.started_at !== undefined) out.startedAt = item.started_at
  if (item.completed_at !== undefined) out.completedAt = item.completed_at
  if (item.duration_ms !== undefined) out.durationMs = item.duration_ms
  if (item.elapsed_ms !== undefined) out.elapsedMs = item.elapsed_ms
  if (item.active !== undefined) out.active = item.active
  if (item.slow !== undefined) out.slow = item.slow
  if (item.current_stage !== undefined) out.currentStage = item.current_stage
  if (item.stages !== undefined) {
    out.stages = item.stages.map(projectMonitorStageEvent)
  }
  return out
}

function projectMonitorDashboardTotals(
  totals: z.infer<typeof monitorDashboardTotalsWireSchema>,
): MonitorDashboardTotals {
  return {
    starts: totals.starts,
    rps: totals.rps,
    active: totals.active,
    completed: totals.completed,
    success: totals.success,
    failed: totals.failed,
    rateLimited: totals.rate_limited,
    timeout: totals.timeout,
    unknown: totals.unknown,
    exceptions: totals.exceptions,
    successRate: totals.success_rate,
    avgDurationMs: totals.avg_duration_ms,
    p95DurationMs: totals.p95_duration_ms,
    p95Approx: totals.p95_approx,
    p95LowerMs: totals.p95_lower_ms,
    p95Overflow: totals.p95_overflow,
    p95Degraded: totals.p95_degraded,
    durationSampleCount: totals.duration_sample_count,
    slowCount: totals.slow_count,
    verySlowCount: totals.very_slow_count,
  }
}

function projectMonitorDashboardLine(
  line: z.infer<typeof monitorDashboardLineWireSchema>,
): MonitorDashboardLine {
  return {
    key: line.key,
    channelId: line.channel_id,
    lineId: line.line_id,
    label: line.label.trim(),
    active: line.active,
    assigned: line.assigned,
    completed: line.completed,
    success: line.success,
    failed: line.failed,
    rateLimited: line.rate_limited,
    timeout: line.timeout,
    unknown: line.unknown,
    exceptions: line.exceptions,
    successRate: line.success_rate,
    avgDurationMs: line.avg_duration_ms,
    p95DurationMs: line.p95_duration_ms,
    p95Approx: line.p95_approx,
    p95LowerMs: line.p95_lower_ms,
    p95Overflow: line.p95_overflow,
    p95Degraded: line.p95_degraded,
    durationSampleCount: line.duration_sample_count,
  }
}

function projectMonitorDashboardUnassigned(
  unassigned: z.infer<typeof monitorDashboardUnassignedWireSchema>,
): MonitorDashboardUnassigned {
  return {
    active: unassigned.active,
    completed: unassigned.completed,
    success: unassigned.success,
    failed: unassigned.failed,
    rateLimited: unassigned.rate_limited,
    timeout: unassigned.timeout,
    unknown: unassigned.unknown,
    exceptions: unassigned.exceptions,
  }
}

function projectMonitorDashboardSeriesPoint(
  point: z.infer<typeof monitorDashboardSeriesPointWireSchema>,
): MonitorDashboardSeriesPoint {
  return {
    at: point.at.trim(),
    atUnix: point.at_unix,
    covered: point.covered,
    rpm: point.rpm,
    active: point.active,
    p95DurationMs: point.p95_duration_ms,
    p95Overflow: point.p95_overflow,
    p95Degraded: point.p95_degraded,
    failed5s: point.failed_5s,
    rateLimited5s: point.rate_limited_5s,
  }
}

function projectMonitorDashboardDetailScope(
  scope: z.infer<typeof monitorDashboardDetailScopeWireSchema>,
): MonitorDashboardDetailScope {
  return {
    activeReturned: scope.active_returned,
    activeTotal: scope.active_total,
    activeCapacity: scope.active_capacity,
    activeTruncated: scope.active_truncated,
    recentReturned: scope.recent_returned,
    recentRetained: scope.recent_retained,
    recentCapacity: scope.recent_capacity,
    exceptionsReturned: scope.exceptions_returned,
    exceptionsRetained: scope.exceptions_retained,
    exceptionsCapacity: scope.exceptions_capacity,
    exceptionsTruncated: scope.exceptions_truncated,
    eventsReturned: scope.events_returned,
    eventsRetained: scope.events_retained,
    eventsCapacity: scope.events_capacity,
  }
}

function projectMonitorRealtimeDashboard(
  dashboard: z.infer<typeof monitorRealtimeDashboardWireSchema>,
): MonitorRealtimeDashboard {
  return {
    epoch: dashboard.epoch.trim(),
    asOf: dashboard.as_of.trim(),
    asOfUnix: dashboard.as_of_unix,
    rangeSeconds: dashboard.range_seconds,
    windowSeconds: dashboard.window_seconds,
    coverageSeconds: dashboard.coverage_seconds,
    complete: dashboard.complete,
    clockReset: dashboard.clock_reset,
    totals: projectMonitorDashboardTotals(dashboard.totals),
    lines: dashboard.lines.map(projectMonitorDashboardLine),
    unassigned: projectMonitorDashboardUnassigned(dashboard.unassigned),
    series: dashboard.series.map(projectMonitorDashboardSeriesPoint),
    detailScope: projectMonitorDashboardDetailScope(dashboard.detail_scope),
    exceptions: dashboard.exceptions.map(projectMonitorCallInfo),
  }
}

function projectMonitorStageSpan(
  span: z.infer<typeof monitorStageSpanWireSchema>,
): MonitorStageSpan {
  const out: MonitorStageSpan = {
    stage: span.stage,
    status: span.status,
    durationMs: span.duration_ms ?? null,
    inProgress: span.in_progress,
    truncated: span.truncated,
  }
  if (span.started_at !== undefined) out.startedAt = span.started_at
  if (span.ended_at !== undefined) out.endedAt = span.ended_at
  if (span.start_elapsed_ms !== undefined) {
    out.startElapsedMs = span.start_elapsed_ms
  }
  if (span.end_elapsed_ms !== undefined) out.endElapsedMs = span.end_elapsed_ms
  return out
}

export function parseMonitorRealtimeResponse(
  raw: unknown,
  fetchedAt: string = new Date().toISOString(),
): MonitorRealtimeSnapshot {
  const parsed = monitorRealtimeResponseWireSchema.parse(raw)
  const out: MonitorRealtimeSnapshot = {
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
  if (parsed.dashboard !== undefined) {
    out.dashboard = projectMonitorRealtimeDashboard(parsed.dashboard)
  }
  return out
}

export function parseMonitorRealtimeDetailResponse(
  raw: unknown,
): MonitorCallRecord {
  const parsed = monitorRealtimeDetailResponseWireSchema.parse(raw)
  return projectMonitorCallInfo(parsed.detail)
}

export function parseMonitorRealtimeDetailWithMetaResponse(
  raw: unknown,
): MonitorCallDetailResult {
  const parsed = monitorRealtimeDetailResponseWireSchema.parse(raw)
  const out: MonitorCallDetailResult = {
    detail: projectMonitorCallInfo(parsed.detail),
  }
  if (parsed.epoch !== undefined) out.epoch = parsed.epoch.trim()
  if (parsed.as_of !== undefined) out.asOf = parsed.as_of.trim()
  if (parsed.stage_breakdown !== undefined) {
    out.stageBreakdown = parsed.stage_breakdown.map(projectMonitorStageSpan)
  }
  return out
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

const proxyTestResponseWireSchema = z.object({
  reachable: z.boolean(),
  status: nonNegIntSchema,
  latency_ms: nonNegIntSchema,
  masked_proxy: z.string(),
  reason: z.string(),
  checked_at: isoTimestampSchema,
})

export function parseProxyTestResponse(raw: unknown): ProxyTestResult {
  const parsed = proxyTestResponseWireSchema.parse(raw)
  const safeMaskedProxy = maskEmbeddedCredentials(parsed.masked_proxy.trim())
  const safeReason = sanitizeSafeErrorText(parsed.reason) ?? ''
  return {
    reachable: parsed.reachable,
    status: parsed.status,
    latencyMs: parsed.latency_ms,
    maskedProxy: safeMaskedProxy,
    reason: safeReason,
    checkedAt: parsed.checked_at,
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

// ---------------------------------------------------------------------------
// 14. F4 日志、图片任务、图库、存储运维、实时模型目录与诊断核验解析
// ---------------------------------------------------------------------------

export const RUNTIME_LOG_MEMORY_CAPACITY = 1000

const SYSTEM_LOG_FORBIDDEN_KEYS = new Set<string>([
  'access_token',
  'refresh_token',
  'session_token',
  'cookie',
  'cookies',
  'authorization',
  'password',
  'admin_password',
  'admin_password_hash',
  'csrf_token',
  'resolution_token',
  'key_hash',
  'secret',
  'api_key',
  'cf_clearance',
  'cf_cookies',
])

const SYSTEM_LOG_DETAIL_HANDLED_KEYS = new Set<string>([
  'endpoint',
  'model',
  'status',
  'status_code',
  'http_status',
  'duration_ms',
  'elapsed_ms',
  'task_id',
  'channel',
  'channel_id',
  'caller_kind',
  'api_key_id',
  'key_id',
  'key_name',
  'identity_id',
  'account_id',
  'account_email',
  'conversation_id',
  'line',
  'line_id',
  'operation',
  'request_id',
  'trace_id',
  'upstream_id',
  'proxy_source',
  'proxy_hash',
  'egress_key',
  'egress_label',
  'proxy_group_id',
  'proxy_node_id',
  'proxy_node_name',
  'image_egress_limit',
  'has_proxy',
  'egress_mode',
  'stage',
  'error',
  'error_code',
  'failure_code',
  'reason',
  'raw_upstream_message',
  'upstream_message_preview',
  'upstream_error_type',
  'upstream_request_id',
  'request_text',
  'request_text_full',
  'request_text_truncated',
  'request_shape',
  'started_at',
  'ended_at',
  'requested_count',
  'succeeded_count',
  'outbound_count',
  'retry_after_secs',
  'recovered_on_startup',
  'recovered_via',
  'can_resume_poll',
  'tool_invoked',
  'blocked',
  'urls',
  'url',
  'image_url',
  'image_urls',
  'timeline',
  'stages',
  'monitor',
])

function sanitizeLogUnknownValue(value: unknown, depth = 0): unknown {
  if (depth > 8) return '[TRUNCATED]'
  if (value === null || value === undefined) return value
  if (typeof value === 'string') {
    if (looksLikeCredentialString(value)) return '[REDACTED]'
    return maskEmbeddedCredentials(value)
  }
  if (typeof value === 'number' || typeof value === 'boolean') {
    return value
  }
  if (Array.isArray(value)) {
    return value.map((item) => sanitizeLogUnknownValue(item, depth + 1))
  }
  if (typeof value === 'object') {
    const out: Record<string, unknown> = {}
    for (const [k, v] of Object.entries(value as Record<string, unknown>)) {
      if (SYSTEM_LOG_FORBIDDEN_KEYS.has(k.trim().toLowerCase())) {
        continue
      }
      out[k] = sanitizeLogUnknownValue(v, depth + 1)
    }
    return out
  }
  return undefined
}

function asCleanLogString(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined
  const trimmed = value.trim()
  if (!trimmed) return undefined
  if (looksLikeCredentialString(trimmed)) return '[REDACTED]'
  return maskEmbeddedCredentials(trimmed)
}

function asCleanLogNumber(value: unknown): number | null {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return value
  }
  if (typeof value === 'string' && value.trim().length > 0) {
    const num = Number(value.trim())
    if (Number.isFinite(num)) return num
  }
  return null
}

function asCleanLogBool(value: unknown): boolean | null {
  if (typeof value === 'boolean') return value
  if (typeof value === 'string') {
    const lower = value.trim().toLowerCase()
    if (lower === 'true') return true
    if (lower === 'false') return false
  }
  return null
}

function collectLogDetailUrls(detail: Record<string, unknown>): string[] {
  const seen = new Set<string>()
  const urls: string[] = []
  const push = (val: unknown) => {
    if (typeof val !== 'string') return
    const trimmed = val.trim()
    if (!trimmed || looksLikeCredentialString(trimmed) || seen.has(trimmed)) {
      return
    }
    seen.add(trimmed)
    urls.push(trimmed)
  }
  for (const key of ['url', 'image_url'] as const) {
    push(detail[key])
  }
  for (const key of ['urls', 'image_urls'] as const) {
    const list = detail[key]
    if (Array.isArray(list)) {
      for (const entry of list) {
        push(entry)
      }
    }
  }
  return urls
}

function projectSystemLogDetail(
  rawDetail: Record<string, unknown>,
): SystemLogDetail {
  const monitorRaw =
    rawDetail.monitor &&
    typeof rawDetail.monitor === 'object' &&
    !Array.isArray(rawDetail.monitor)
      ? (rawDetail.monitor as Record<string, unknown>)
      : {}

  const pickStr = (key: string, fallbackMonitorKey?: string): string | undefined => {
    const primary = asCleanLogString(rawDetail[key])
    if (primary !== undefined) return primary
    if (fallbackMonitorKey) {
      return asCleanLogString(monitorRaw[fallbackMonitorKey])
    }
    return undefined
  }

  const out: SystemLogDetail = {}
  const endpoint = pickStr('endpoint')
  if (endpoint !== undefined) out.endpoint = endpoint
  const model = pickStr('model')
  if (model !== undefined) out.model = model
  const status = pickStr('status')
  if (status !== undefined) out.status = status

  const statusCode = asCleanLogNumber(rawDetail.status_code)
  if (statusCode !== null) out.statusCode = statusCode
  const httpStatus = asCleanLogNumber(rawDetail.http_status)
  if (httpStatus !== null) out.httpStatus = httpStatus
  const durationMs = asCleanLogNumber(rawDetail.duration_ms)
  if (durationMs !== null) out.durationMs = durationMs
  const elapsedMs = asCleanLogNumber(rawDetail.elapsed_ms)
  if (elapsedMs !== null) out.elapsedMs = elapsedMs

  // 严格保留独立结构化定位与关联证据字段，绝不合并或掩盖字段间冲突
  const taskId = pickStr('task_id')
  if (taskId !== undefined) out.taskId = taskId
  const channel = pickStr('channel')
  if (channel !== undefined) out.channel = channel
  const channelId = pickStr('channel_id')
  if (channelId !== undefined) out.channelId = channelId
  const callerKind = pickStr('caller_kind')
  if (callerKind !== undefined) out.callerKind = callerKind
  const apiKeyId = pickStr('api_key_id')
  if (apiKeyId !== undefined) out.apiKeyId = apiKeyId
  const keyId = pickStr('key_id')
  if (keyId !== undefined) out.keyId = keyId
  const keyName = pickStr('key_name')
  if (keyName !== undefined) out.keyName = keyName
  const identityId = pickStr('identity_id')
  if (identityId !== undefined) out.identityId = identityId
  const accountId = pickStr('account_id')
  if (accountId !== undefined) out.accountId = accountId
  const accountEmail = pickStr('account_email')
  if (accountEmail !== undefined) out.accountEmail = accountEmail
  const conversationId = pickStr('conversation_id')
  if (conversationId !== undefined) out.conversationId = conversationId
  const line = pickStr('line')
  if (line !== undefined) out.line = line
  const lineId = pickStr('line_id')
  if (lineId !== undefined) out.lineId = lineId
  const operation = pickStr('operation')
  if (operation !== undefined) out.operation = operation
  const requestId = pickStr('request_id')
  if (requestId !== undefined) out.requestId = requestId
  const traceId = pickStr('trace_id')
  if (traceId !== undefined) out.traceId = traceId
  const upstreamId = pickStr('upstream_id')
  if (upstreamId !== undefined) out.upstreamId = upstreamId

  const proxySource = pickStr('proxy_source', 'proxy_source')
  if (proxySource !== undefined) out.proxySource = proxySource
  const proxyHash = pickStr('proxy_hash', 'proxy_hash')
  if (proxyHash !== undefined) out.proxyHash = proxyHash
  const egressKey = pickStr('egress_key', 'egress_key')
  if (egressKey !== undefined) out.egressKey = egressKey
  const egressLabel = pickStr('egress_label', 'egress_label')
  if (egressLabel !== undefined) out.egressLabel = egressLabel
  const proxyGroupId = pickStr('proxy_group_id', 'proxy_group_id')
  if (proxyGroupId !== undefined) out.proxyGroupId = proxyGroupId
  const proxyNodeId = pickStr('proxy_node_id', 'proxy_node_id')
  if (proxyNodeId !== undefined) out.proxyNodeId = proxyNodeId
  const proxyNodeName = pickStr('proxy_node_name', 'proxy_node_name')
  if (proxyNodeName !== undefined) out.proxyNodeName = proxyNodeName
  const imageEgressLimit = pickStr('image_egress_limit', 'image_egress_limit')
  if (imageEgressLimit !== undefined) out.imageEgressLimit = imageEgressLimit
  const hasProxy = asCleanLogBool(rawDetail.has_proxy ?? monitorRaw.has_proxy)
  if (hasProxy !== null) out.hasProxy = hasProxy
  const egressMode = pickStr('egress_mode', 'egress_mode')
  if (egressMode !== undefined) out.egressMode = egressMode

  const stage = pickStr('stage')
  if (stage !== undefined) out.stage = stage
  const error = pickStr('error')
  if (error !== undefined) out.error = error
  const errorCode = pickStr('error_code')
  if (errorCode !== undefined) out.errorCode = errorCode
  const failureCode = pickStr('failure_code')
  if (failureCode !== undefined) out.failureCode = failureCode
  const reason = pickStr('reason')
  if (reason !== undefined) out.reason = reason
  const rawUpstreamMessage = pickStr('raw_upstream_message')
  if (rawUpstreamMessage !== undefined) {
    out.rawUpstreamMessage = rawUpstreamMessage
  }
  const upstreamMessagePreview = pickStr('upstream_message_preview')
  if (upstreamMessagePreview !== undefined) {
    out.upstreamMessagePreview = upstreamMessagePreview
  }
  const upstreamErrorType = pickStr('upstream_error_type')
  if (upstreamErrorType !== undefined) {
    out.upstreamErrorType = upstreamErrorType
  }
  const upstreamRequestId = pickStr('upstream_request_id')
  if (upstreamRequestId !== undefined) {
    out.upstreamRequestId = upstreamRequestId
  }
  const requestText = pickStr('request_text')
  if (requestText !== undefined) out.requestText = requestText
  const requestTextFull = pickStr('request_text_full')
  if (requestTextFull !== undefined) out.requestTextFull = requestTextFull
  const requestTextTruncated = asCleanLogBool(rawDetail.request_text_truncated)
  if (requestTextTruncated !== null) {
    out.requestTextTruncated = requestTextTruncated
  }
  const requestShape = pickStr('request_shape')
  if (requestShape !== undefined) out.requestShape = requestShape
  const startedAt = pickStr('started_at')
  if (startedAt !== undefined) out.startedAt = startedAt
  const endedAt = pickStr('ended_at')
  if (endedAt !== undefined) out.endedAt = endedAt

  const requestedCount = asCleanLogNumber(rawDetail.requested_count)
  if (requestedCount !== null) out.requestedCount = requestedCount
  const succeededCount = asCleanLogNumber(rawDetail.succeeded_count)
  if (succeededCount !== null) out.succeededCount = succeededCount
  const outboundCount = asCleanLogNumber(rawDetail.outbound_count)
  if (outboundCount !== null) out.outboundCount = outboundCount
  const retryAfterSecs = asCleanLogNumber(rawDetail.retry_after_secs)
  if (retryAfterSecs !== null) out.retryAfterSecs = retryAfterSecs

  const recoveredOnStartup = asCleanLogBool(rawDetail.recovered_on_startup)
  if (recoveredOnStartup !== null) out.recoveredOnStartup = recoveredOnStartup
  const recoveredVia = pickStr('recovered_via')
  if (recoveredVia !== undefined) out.recoveredVia = recoveredVia
  const canResumePoll = asCleanLogBool(rawDetail.can_resume_poll)
  if (canResumePoll !== null) out.canResumePoll = canResumePoll
  const toolInvoked = asCleanLogBool(rawDetail.tool_invoked)
  if (toolInvoked !== null) out.toolInvoked = toolInvoked
  const blocked = asCleanLogBool(rawDetail.blocked)
  if (blocked !== null) out.blocked = blocked

  const urls = collectLogDetailUrls(rawDetail)
  if (urls.length > 0) out.urls = urls

  const rawTimeline = Array.isArray(rawDetail.timeline)
    ? rawDetail.timeline
    : Array.isArray(rawDetail.stages)
      ? rawDetail.stages
      : null
  if (rawTimeline) {
    out.timeline = rawTimeline
      .filter(
        (entry): entry is Record<string, unknown> =>
          Boolean(entry) && typeof entry === 'object' && !Array.isArray(entry),
      )
      .map(
        (entry) =>
          sanitizeLogUnknownValue(entry) as Record<string, unknown>,
      )
  }

  const extra: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(rawDetail)) {
    const lower = k.trim().toLowerCase()
    if (
      SYSTEM_LOG_DETAIL_HANDLED_KEYS.has(lower) ||
      SYSTEM_LOG_FORBIDDEN_KEYS.has(lower)
    ) {
      continue
    }
    const sanitized = sanitizeLogUnknownValue(v)
    if (sanitized !== undefined) {
      extra[k] = sanitized
    }
  }
  if (Object.keys(extra).length > 0) {
    out.extra = extra
  }

  return out
}

const logsFacetCountMapWireSchema = z
  .record(z.string(), nonNegIntSchema)
  .nullable()
  .optional()

const systemLogsListResponseWireSchema = z.object({
  items: z.array(z.record(z.string(), z.unknown())),
  total: nonNegIntSchema,
  limit: nonNegIntSchema,
  offset: nonNegIntSchema,
  has_more: z.boolean(),
  facets_scope: z.enum(['sql', 'window']),
  stats_scope: z.enum(['sql', 'window']),
  total_scope: z.enum(['sql', 'window']),
  facets: z
    .object({
      statuses: logsFacetCountMapWireSchema,
      endpoints: logsFacetCountMapWireSchema,
      models: logsFacetCountMapWireSchema,
      accounts: logsFacetCountMapWireSchema,
    })
    .nullable()
    .optional(),
  stats: logsStatsWireSchema,
})

function normalizeFacetRecord(
  raw: Record<string, number> | null | undefined,
): Record<string, number> {
  if (!raw) return {}
  const out: Record<string, number> = {}
  for (const [k, v] of Object.entries(raw)) {
    if (looksLikeCredentialString(k)) continue
    out[k] = v
  }
  return out
}

export function parseSystemLogsResponse(raw: unknown): SystemLogsResponse {
  const parsed = systemLogsListResponseWireSchema.parse(raw)
  const items: SystemLogItem[] = parsed.items.map((rawItem, idx) => {
    const rawDetail =
      rawItem.detail &&
      typeof rawItem.detail === 'object' &&
      !Array.isArray(rawItem.detail)
        ? (rawItem.detail as Record<string, unknown>)
        : {}
    const detail = projectSystemLogDetail(rawDetail)

    const rawServerId =
      typeof rawItem.id === 'string' ? rawItem.id.trim() : ''
    const hasServerId =
      rawServerId.length > 0 && !looksLikeCredentialString(rawServerId)

    const topChannel = asCleanLogString(rawItem.channel)
    const topChannelId = asCleanLogString(rawItem.channel_id)
    const channel = (
      detail.channelId ??
      detail.channel ??
      topChannelId ??
      topChannel ??
      ''
    ).toLowerCase()

    const timestamp =
      detail.startedAt ??
      asCleanLogString(rawItem.time) ??
      detail.endedAt ??
      ''
    const accountId = detail.accountId ?? ''
    const account =
      detail.accountEmail ??
      detail.accountId ??
      asCleanLogString(rawItem.account) ??
      ''
    const durationMs = detail.durationMs ?? detail.elapsedMs ?? null

    const rawWireItem = sanitizeLogUnknownValue(rawItem) as Record<
      string,
      unknown
    >

    return {
      id: hasServerId ? rawServerId : null,
      hasServerId,
      rowKey: hasServerId ? rawServerId : `row-${parsed.offset + idx}`,
      timestamp,
      type: asCleanLogString(rawItem.type) ?? '',
      channel,
      status: detail.status ?? asCleanLogString(rawItem.status) ?? '',
      endpoint: detail.endpoint ?? '',
      model: detail.model ?? '',
      account,
      accountId,
      conversationId: detail.conversationId ?? '',
      durationMs,
      summary: asCleanLogString(rawItem.summary) ?? '',
      detail,
      rawWireItem,
    }
  })

  return {
    items,
    total: parsed.total,
    limit: parsed.limit,
    offset: parsed.offset,
    hasMore: parsed.has_more,
    facets: {
      statuses: normalizeFacetRecord(parsed.facets?.statuses),
      endpoints: normalizeFacetRecord(parsed.facets?.endpoints),
      models: normalizeFacetRecord(parsed.facets?.models),
      accounts: normalizeFacetRecord(parsed.facets?.accounts),
    },
    stats: {
      total: parsed.stats.total,
      success: parsed.stats.success,
      failed: parsed.stats.failed,
      limited: parsed.stats.limited,
      image: parsed.stats.image,
    },
    facetsScope: parsed.facets_scope as SystemLogsScope,
    statsScope: parsed.stats_scope as SystemLogsScope,
    totalScope: parsed.total_scope as SystemLogsScope,
  }
}

const systemLogsDeleteResponseWireSchema = z.object({
  removed: nonNegIntSchema,
  generation: nonNegIntSchema,
  current_generation: nonNegIntSchema,
  previous_generation: nonNegIntSchema,
  idempotent: z.boolean(),
  degraded: z.boolean(),
  snapshot_id: z.string().optional(),
})

export function parseSystemLogsDeleteResponse(
  raw: unknown,
): SystemLogsDeleteResult {
  const parsed = systemLogsDeleteResponseWireSchema.parse(raw)
  const out: SystemLogsDeleteResult = {
    removed: parsed.removed,
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
  if (parsed.snapshot_id && parsed.snapshot_id.trim().length > 0) {
    out.snapshotId = parsed.snapshot_id.trim()
  }
  return out
}

const runtimeLogItemWireSchema = z.object({
  id: z.string(),
  time: z.string(),
  level: z.string(),
  message: z.string(),
  source: z.string(),
})

const runtimeLogsListResponseWireSchema = z.object({
  items: z.array(runtimeLogItemWireSchema),
  total: nonNegIntSchema,
  limit: nonNegIntSchema,
  offset: nonNegIntSchema.optional(),
  sources: z.object({
    memory: z.boolean(),
    files: z.array(z.string()),
  }),
})

export function parseRuntimeLogsResponse(raw: unknown): RuntimeLogsResponse {
  const parsed = runtimeLogsListResponseWireSchema.parse(raw)
  const items: RuntimeLogItem[] = parsed.items.map((item) => ({
    id: item.id,
    time: item.time,
    level: item.level,
    message: maskEmbeddedCredentials(item.message),
    source: item.source,
  }))
  return {
    items,
    total: parsed.total,
    limit: parsed.limit,
    offset: parsed.offset ?? 0,
    sources: {
      memory: parsed.sources.memory,
      files: [...parsed.sources.files],
    },
    memoryCapacity: RUNTIME_LOG_MEMORY_CAPACITY,
  }
}

// --- 图片任务列表与详情（/api/image-tasks、/api/image-tasks/{id}）---

const imageTaskStorageSummaryWireSchema = z.object({
  total: nonNegIntSchema,
  local_available: nonNegIntSchema,
  staging_available: nonNegIntSchema,
  webdav_available: nonNegIntSchema,
  pending_sync: nonNegIntSchema,
  sync_failed: nonNegIntSchema,
  expired: nonNegIntSchema,
  unavailable: nonNegIntSchema,
})

function projectImageTaskStorageSummary(
  s: z.infer<typeof imageTaskStorageSummaryWireSchema>,
): ImageTaskStorageSummary {
  return {
    total: s.total,
    localAvailable: s.local_available,
    stagingAvailable: s.staging_available,
    webdavAvailable: s.webdav_available,
    pendingSync: s.pending_sync,
    syncFailed: s.sync_failed,
    expired: s.expired,
    unavailable: s.unavailable,
  }
}

const imageTaskListItemWireSchema = z.object({
  task_id: nonEmptyTrimmedStringSchema,
  created_at: nonNegIntSchema,
  updated_at: nonNegIntSchema,
  operation: z.string(),
  channel_id: z.string(),
  line_id: z.string().optional(),
  model: z.string(),
  caller_kind: z.string(),
  caller_label: z.string(),
  status: z.string(),
  requested_count: nonNegIntSchema,
  succeeded_count: nonNegIntSchema,
  elapsed_ms: nonNegIntSchema,
  generation_state: z.string(),
  settlement_state: z.string(),
  storage_summary: imageTaskStorageSummaryWireSchema,
  recovery_state: z.string(),
  recovery_reason_code: z.string().optional(),
})

function projectImageTaskSummaryItem(
  item: z.infer<typeof imageTaskListItemWireSchema>,
): ImageTaskSummaryItem {
  return {
    taskId: item.task_id.trim(),
    createdAt: item.created_at,
    updatedAt: item.updated_at,
    operation: item.operation.trim(),
    channelId: item.channel_id.trim(),
    lineId: (item.line_id ?? '').trim(),
    model: item.model.trim(),
    callerKind: item.caller_kind.trim(),
    callerLabel: sanitizeSafeOptionalText(item.caller_label) ?? '',
    status: item.status.trim(),
    requestedCount: item.requested_count,
    succeededCount: item.succeeded_count,
    elapsedMs: item.elapsed_ms,
    generationState: item.generation_state.trim(),
    settlementState: item.settlement_state.trim(),
    storageSummary: projectImageTaskStorageSummary(item.storage_summary),
    recoveryState: item.recovery_state.trim(),
    recoveryReasonCode: (item.recovery_reason_code ?? '').trim(),
  }
}

const imageTaskPageSizeWireSchema = z.union([
  z.literal(20),
  z.literal(50),
  z.literal(100),
  z.literal(200),
  z.literal(500),
])

const imageTasksListResponseWireSchema = z.object({
  items: z.array(imageTaskListItemWireSchema),
  total: nonNegIntSchema,
  page: posIntSchema,
  page_size: imageTaskPageSizeWireSchema,
  as_of: isoTimestampSchema,
})

export function parseImageTasksListResponse(
  raw: unknown,
): ImageTasksListResponse {
  const parsed = imageTasksListResponseWireSchema.parse(raw)
  return {
    items: parsed.items.map(projectImageTaskSummaryItem),
    total: parsed.total,
    page: parsed.page,
    pageSize: parsed.page_size,
    asOf: parsed.as_of,
  }
}

const imageTaskDetailItemWireSchema = imageTaskListItemWireSchema.extend({
  account_alias: z.string().optional(),
  error_code: z.string().optional(),
  error_http_status: nonNegIntSchema.optional(),
  // 服务端在 pending_verification 详情中可能携带 resolution_token；解析后强制剥离，绝不透传！
  resolution_token: z.string().optional(),
})

const imageTaskArtifactWireSchema = z.object({
  image_index: nonNegIntSchema,
  rel: z.string().optional(),
  url: z.string().optional(),
  thumbnail_url: z.string().optional(),
  mime_type: z.string().optional(),
  size: nonNegIntSchema.optional(),
  width: nonNegIntSchema.nullable().optional(),
  height: nonNegIntSchema.nullable().optional(),
  storage_mode: z.string().optional(),
  replica_status: z.string().optional(),
  local_available: z.boolean(),
  staging_available: z.boolean(),
  webdav_available: z.boolean(),
  webdav_node_id: z.string().optional(),
  webdav_node_disabled: z.boolean().optional(),
  local_expired: z.boolean(),
  remote_expired: z.boolean(),
  remote_expires_in_seconds: z.number().finite().nullable().optional(),
  last_sync_error: z.string().optional(),
  readable: z.boolean(),
  status_code: z.string(),
})

const imageTaskSettlementWireSchema = z.object({
  state: z.enum([
    'settled',
    'pending_settlement',
    'not_succeeded',
    'conflict',
    'unknown',
  ]),
  task_usage_recorded: z.boolean(),
  dedup_usage_settled: z.boolean(),
  usage_entry_present: z.boolean(),
  usage_entry_aggregated_or_pruned: z.boolean(),
  settled_count: nonNegIntSchema,
})

const imageTaskRecoveryWireSchema = z.object({
  state: z.string(),
  reason_code: z.string().optional(),
  can_auto_recover: z.boolean(),
  external_attempts: nonNegIntSchema,
  max_external_attempts: nonNegIntSchema,
  local_attempts: nonNegIntSchema,
  next_attempt_at: nonNegIntSchema,
  deadline_at: nonNegIntSchema,
  source: z.string().optional(),
})

const imageTaskRelatedLogWireSchema = z.object({
  id: z.string(),
  time: z.string(),
  status_code: nonNegIntSchema,
  status_bucket: z.string(),
  endpoint: z.string(),
  channel_id: z.string().optional(),
  model: z.string().optional(),
  error_code: z.string().optional(),
  summary: z.string(),
})

const imageTaskDetailResponseWireSchema = z.object({
  item: imageTaskDetailItemWireSchema,
  artifacts: z.array(imageTaskArtifactWireSchema),
  settlement: imageTaskSettlementWireSchema,
  recovery: imageTaskRecoveryWireSchema,
  related_logs: z.object({
    items: z.array(imageTaskRelatedLogWireSchema),
    truncated: z.boolean(),
  }),
  as_of: isoTimestampSchema,
})

export function parseImageTaskDetailResponse(
  raw: unknown,
): ImageTaskDetailResponse {
  const parsed = imageTaskDetailResponseWireSchema.parse(raw)
  const summary = projectImageTaskSummaryItem(parsed.item)

  // 显式构造全新详情主体，彻底剔除 resolution_token
  const item: ImageTaskDetailItem = {
    ...summary,
    accountAlias: sanitizeSafeOptionalText(parsed.item.account_alias) ?? '',
    errorCode: (parsed.item.error_code ?? '').trim(),
    errorHttpStatus:
      parsed.item.error_http_status !== undefined &&
      parsed.item.error_http_status > 0
        ? parsed.item.error_http_status
        : null,
  }

  const artifacts: ImageTaskArtifactItem[] = parsed.artifacts.map((a) => {
    const replicaStatus = (a.replica_status ?? '').trim()
    const expired =
      replicaStatus === 'expired' ||
      (a.local_expired && (!a.webdav_available || a.remote_expired))
    return {
      imageIndex: a.image_index,
      rel: (a.rel ?? '').trim(),
      url: (a.url ?? '').trim(),
      thumbnailUrl: (a.thumbnail_url ?? '').trim(),
      mimeType: (a.mime_type ?? '').trim(),
      size: a.size !== undefined ? a.size : null,
      width: a.width ?? null,
      height: a.height ?? null,
      storageMode: (a.storage_mode ?? '').trim(),
      replicaStatus,
      readable: a.readable,
      statusCode: a.status_code.trim(),
      local: a.local_available,
      webdav: a.webdav_available,
      localAvailable: a.local_available,
      webdavAvailable: a.webdav_available,
      stagingAvailable: a.staging_available,
      expired,
      localExpired: a.local_expired,
      remoteExpired: a.remote_expired,
      remoteExpiresInSeconds: a.remote_expires_in_seconds ?? null,
      webdavNodeId: (a.webdav_node_id ?? '').trim(),
      webdavNodeDisabled: Boolean(a.webdav_node_disabled),
      lastSyncError: sanitizeSyncError(a.last_sync_error),
    }
  })

  const settlement: ImageTaskSettlementView = {
    state: parsed.settlement.state as ImageTaskSettlementState,
    taskUsageRecorded: parsed.settlement.task_usage_recorded,
    dedupUsageSettled: parsed.settlement.dedup_usage_settled,
    usageEntryPresent: parsed.settlement.usage_entry_present,
    usageEntryAggregatedOrPruned:
      parsed.settlement.usage_entry_aggregated_or_pruned,
    settledCount: parsed.settlement.settled_count,
  }

  const recovery: ImageTaskRecoveryView = {
    state: parsed.recovery.state.trim(),
    reasonCode: (parsed.recovery.reason_code ?? '').trim(),
    canAutoRecover: parsed.recovery.can_auto_recover,
    externalAttempts: parsed.recovery.external_attempts,
    maxExternalAttempts: parsed.recovery.max_external_attempts,
    localAttempts: parsed.recovery.local_attempts,
    nextAttemptAt: parsed.recovery.next_attempt_at,
    deadlineAt: parsed.recovery.deadline_at,
    source: (parsed.recovery.source ?? '').trim(),
  }

  const relatedLogs: ImageTaskRelatedLogsView = {
    items: parsed.related_logs.items.map(
      (logItem): ImageTaskRelatedLogItem => ({
        id: logItem.id,
        time: logItem.time,
        statusCode: logItem.status_code,
        statusBucket: logItem.status_bucket,
        endpoint: logItem.endpoint,
        channelId: (logItem.channel_id ?? '').trim(),
        model: (logItem.model ?? '').trim(),
        errorCode: (logItem.error_code ?? '').trim(),
        summary: maskEmbeddedCredentials(logItem.summary),
      }),
    ),
    truncated: parsed.related_logs.truncated,
  }

  return {
    item,
    artifacts,
    settlement,
    recovery,
    relatedLogs,
    asOf: parsed.as_of,
  }
}

// --- 图库、标签与存储运维（/api/images* & /api/settings image_storage 节点切片）---

const galleryMediaTypeWireSchema = z.enum(['all', 'image', 'video', 'music'])

const galleryMediaItemWireSchema = z.object({
  rel: z.string(),
  path: z.string(),
  name: z.string(),
  filename: z.string(),
  type: galleryMediaTypeWireSchema,
  storage: z.string(),
  created_at: z.string(),
  date: z.string(),
  mtime: z.number().finite(),
  size: nonNegIntSchema,
  width: nonNegIntSchema.nullable().optional(),
  height: nonNegIntSchema.nullable().optional(),
  sha256: z.string().optional(),
  url: z.string().optional(),
  thumbnail_url: z.string().optional(),
  tags: z.array(z.string()).nullable().optional(),
  channel_id: z.string().optional(),
  model: z.string().optional(),
  operation: z.string().optional(),
  task_id: z.string().optional(),
  call_id: z.string().optional(),
  trace_id: z.string().optional(),
  local: z.boolean(),
  webdav: z.boolean(),
  staging_available: z.boolean(),
  expired: z.boolean(),
  local_expired: z.boolean(),
  remote_expired: z.boolean(),
  expires_in_seconds: z.number().finite().nullable().optional(),
  remote_expires_in_seconds: z.number().finite().nullable().optional(),
  first_verified_at: z.string().optional(),
  webdav_node_id: z.string().optional(),
  webdav_node_disabled: z.boolean().optional(),
  replica_status: z.string().optional(),
  last_sync_error: z.string().optional(),
})

function projectGalleryMediaItem(
  item: z.infer<typeof galleryMediaItemWireSchema>,
): GalleryImageItem {
  return {
    rel: item.rel,
    path: item.path,
    name: item.name,
    filename: item.filename,
    type: item.type as GalleryMediaType,
    storage: item.storage,
    createdAt: item.created_at,
    date: item.date,
    mtime: item.mtime,
    size: item.size,
    width: item.width ?? null,
    height: item.height ?? null,
    sha256: (item.sha256 ?? '').trim(),
    url: (item.url ?? '').trim(),
    thumbnailUrl: (item.thumbnail_url ?? '').trim(),
    tags: item.tags ? [...item.tags] : [],
    channelId: (item.channel_id ?? '').trim(),
    model: (item.model ?? '').trim(),
    operation: (item.operation ?? '').trim(),
    taskId: (item.task_id ?? '').trim(),
    callId: (item.call_id ?? '').trim(),
    traceId: (item.trace_id ?? '').trim(),
    local: item.local,
    webdav: item.webdav,
    stagingAvailable: item.staging_available,
    expired: item.expired,
    localExpired: item.local_expired,
    remoteExpired: item.remote_expired,
    expiresInSeconds: item.expires_in_seconds ?? null,
    remoteExpiresInSeconds: item.remote_expires_in_seconds ?? null,
    firstVerifiedAt: (item.first_verified_at ?? '').trim(),
    webdavNodeId: (item.webdav_node_id ?? '').trim(),
    webdavNodeDisabled: Boolean(item.webdav_node_disabled),
    replicaStatus: (item.replica_status ?? '').trim(),
    lastSyncError: sanitizeSyncError(item.last_sync_error),
  }
}

const galleryCountsWireSchema = z.object({
  all: nonNegIntSchema,
  image: nonNegIntSchema,
  video: nonNegIntSchema,
  music: nonNegIntSchema,
})

const galleryGroupWireSchema = z.object({
  date: z.string(),
  items: z.array(galleryMediaItemWireSchema),
})

const galleryListResponseWireSchema = z.object({
  items: z.array(galleryMediaItemWireSchema),
  groups: z.array(galleryGroupWireSchema).optional(),
  total: nonNegIntSchema,
  total_size: nonNegIntSchema,
  counts: galleryCountsWireSchema,
  media_type: galleryMediaTypeWireSchema,
  limit: nonNegIntSchema,
  offset: nonNegIntSchema,
  has_more: z.boolean(),
  page: posIntSchema,
  page_size: nonNegIntSchema,
  page_count: posIntSchema,
  retention_days: nonNegIntSchema,
})

export function parseGalleryImagesResponse(
  raw: unknown,
): GalleryImagesResponse {
  const parsed = galleryListResponseWireSchema.parse(raw)
  const counts: GalleryCounts = {
    all: parsed.counts.all,
    image: parsed.counts.image,
    video: parsed.counts.video,
    music: parsed.counts.music,
  }
  const groups: GalleryGroupItem[] = (parsed.groups ?? []).map((g) => ({
    date: g.date,
    items: g.items.map(projectGalleryMediaItem),
  }))
  return {
    items: parsed.items.map(projectGalleryMediaItem),
    groups,
    total: parsed.total,
    totalSize: parsed.total_size,
    counts,
    mediaType: parsed.media_type as GalleryMediaType,
    limit: parsed.limit,
    offset: parsed.offset,
    hasMore: parsed.has_more,
    page: parsed.page,
    pageSize: parsed.page_size,
    pageCount: parsed.page_count,
    retentionDays: parsed.retention_days,
  }
}

const galleryTagsListResponseWireSchema = z.object({
  tags: z.array(z.string()),
})

export function parseGalleryTagsResponse(raw: unknown): GalleryTagsResponse {
  const parsed = galleryTagsListResponseWireSchema.parse(raw)
  return {
    tags: [...parsed.tags],
  }
}

const gallerySetTagsResponseWireSchema = z.object({
  ok: z.literal(true),
  tags: z.array(z.string()),
  generation: nonNegIntSchema,
  current_generation: nonNegIntSchema,
  previous_generation: nonNegIntSchema,
  idempotent: z.boolean(),
  degraded: z.boolean(),
  snapshot_id: z.string().optional(),
})

export function parseGalleryUpdateTagsResponse(
  raw: unknown,
): GalleryUpdateTagsResult {
  const parsed = gallerySetTagsResponseWireSchema.parse(raw)
  const out: GalleryUpdateTagsResult = {
    ok: true,
    tags: [...parsed.tags],
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
  if (parsed.snapshot_id && parsed.snapshot_id.trim().length > 0) {
    out.snapshotId = parsed.snapshot_id.trim()
  }
  return out
}

const galleryDeleteTagResponseWireSchema = z.object({
  ok: z.literal(true),
  removed_from: nonNegIntSchema,
  generation: nonNegIntSchema,
  current_generation: nonNegIntSchema,
  previous_generation: nonNegIntSchema,
  idempotent: z.boolean(),
  degraded: z.boolean(),
  snapshot_id: z.string().optional(),
})

export function parseGalleryDeleteGlobalTagResponse(
  raw: unknown,
): GalleryDeleteGlobalTagResult {
  const parsed = galleryDeleteTagResponseWireSchema.parse(raw)
  const out: GalleryDeleteGlobalTagResult = {
    ok: true,
    removedFrom: parsed.removed_from,
    generation: parsed.generation,
    currentGeneration: parsed.current_generation,
    previousGeneration: parsed.previous_generation,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
  if (parsed.snapshot_id && parsed.snapshot_id.trim().length > 0) {
    out.snapshotId = parsed.snapshot_id.trim()
  }
  return out
}

const galleryStorageStatsResponseWireSchema = z.object({
  disk_total_mb: nonNegIntSchema,
  disk_used_mb: nonNegIntSchema,
  disk_free_mb: nonNegIntSchema,
  image_count: nonNegIntSchema,
  image_size_mb: nonNegIntSchema,
  image_size_bytes: nonNegIntSchema,
  catalog_count: nonNegIntSchema.optional(),
})

export function parseImageStorageSummaryResponse(
  raw: unknown,
): ImageStorageSummary {
  const parsed = galleryStorageStatsResponseWireSchema.parse(raw)
  return {
    diskTotalMb: parsed.disk_total_mb,
    diskUsedMb: parsed.disk_used_mb,
    diskFreeMb: parsed.disk_free_mb,
    imageCount: parsed.image_count,
    imageSizeMb: parsed.image_size_mb,
    imageSizeBytes: parsed.image_size_bytes,
    catalogCount:
      parsed.catalog_count !== undefined ? parsed.catalog_count : null,
  }
}

// 独立只读 /api/settings 的 F4 image_storage 节点白名单投影（绝不放宽或修改 parseProxySettingsResponse）
const settingsImageStorageNodeWireSchema = z.object({
  id: z.string(),
  name: z.string().optional(),
  enabled: z.boolean().optional(),
})

const settingsImageStorageSliceWireSchema = z.object({
  default_node_id: z.string().optional(),
  nodes: z.array(settingsImageStorageNodeWireSchema).nullable().optional(),
})

const settingsImageStorageGetResponseWireSchema = z.object({
  config: z.object({
    image_storage: settingsImageStorageSliceWireSchema.nullable().optional(),
  }),
  generation: nonNegIntSchema.optional(),
})

export function parseImageStorageNodesSettingsResponse(
  raw: unknown,
): ImageStorageNodesSnapshot {
  const parsed = settingsImageStorageGetResponseWireSchema.parse(raw)
  const slice = parsed.config.image_storage
  const defaultNodeId = (slice?.default_node_id ?? '').trim()
  const seen = new Set<string>()
  const nodes: ImageStorageNodeItem[] = []

  for (const rawNode of slice?.nodes ?? []) {
    const id = rawNode.id.trim()
    if (!id || seen.has(id) || looksLikeCredentialString(id)) continue
    seen.add(id)
    const cleanName = sanitizeSafeOptionalText(rawNode.name) ?? id
    nodes.push({
      id,
      name: cleanName,
      enabled: rawNode.enabled === true,
    })
  }

  return {
    defaultNodeId,
    nodes,
    generation:
      parsed.generation !== undefined && isValidGeneration(parsed.generation)
        ? parsed.generation
        : null,
  }
}

const mediaSyncRecentErrorWireSchema = z.object({
  job_id: z.string(),
  rel: z.string(),
  node_id: z.string(),
  source_kind: z.string(),
  batch_id: z.string(),
  status: z.string(),
  attempts: nonNegIntSchema,
  max_attempts: nonNegIntSchema,
  last_error: z.string(),
  updated_at: nonNegIntSchema,
})

const mediaSyncStatusResponseWireSchema = z.object({
  paused: z.boolean(),
  total: nonNegIntSchema,
  pending: nonNegIntSchema,
  running: nonNegIntSchema,
  cleanup_staging: nonNegIntSchema,
  succeeded: nonNegIntSchema,
  failed: nonNegIntSchema,
  paused_node_disabled: nonNegIntSchema,
  active_batch_id: z.string(),
  batch_total: nonNegIntSchema,
  batch_succeeded: nonNegIntSchema,
  batch_failed: nonNegIntSchema,
  batch_pending: nonNegIntSchema,
  recent_errors: z.array(mediaSyncRecentErrorWireSchema),
})

export function parseStorageSyncStatusResponse(
  raw: unknown,
): StorageSyncStatusSnapshot {
  const parsed = mediaSyncStatusResponseWireSchema.parse(raw)
  const recentErrors: StorageSyncErrorItem[] = parsed.recent_errors.map(
    (item) => ({
      jobId: item.job_id,
      rel: item.rel,
      nodeId: item.node_id,
      sourceKind: item.source_kind,
      batchId: item.batch_id,
      status: item.status,
      attempts: item.attempts,
      maxAttempts: item.max_attempts,
      lastError: sanitizeSyncError(item.last_error),
      updatedAt: item.updated_at,
    }),
  )
  return {
    paused: parsed.paused,
    total: parsed.total,
    pending: parsed.pending,
    running: parsed.running,
    cleanupStaging: parsed.cleanup_staging,
    succeeded: parsed.succeeded,
    failed: parsed.failed,
    pausedNodeDisabled: parsed.paused_node_disabled,
    activeBatchId: parsed.active_batch_id.trim(),
    batchTotal: parsed.batch_total,
    batchSucceeded: parsed.batch_succeeded,
    batchFailed: parsed.batch_failed,
    batchPending: parsed.batch_pending,
    recentErrors,
  }
}

const mediaSyncHistoryResponseWireSchema = z.object({
  ok: z.literal(true),
  batch_id: z.string(),
  node_id: z.string(),
  scanned: nonNegIntSchema,
  enqueued: nonNegIntSchema,
  skipped_already_synced: nonNegIntSchema,
  skipped_already_queued: nonNegIntSchema,
  skipped_no_local: nonNegIntSchema,
  skipped_unowned: nonNegIntSchema,
  skipped_expired: nonNegIntSchema,
  skipped_other_node: nonNegIntSchema,
  operation_id: z.string().optional(),
})

function sanitizeOptionalOperationId(raw: string | undefined): string | undefined {
  if (typeof raw !== 'string') return undefined
  const trimmed = raw.trim()
  if (!trimmed || trimmed.length > 128) return undefined
  if (looksLikeCredentialString(trimmed) || containsEmbeddedCredential(trimmed)) {
    return undefined
  }
  if (!/^[A-Za-z0-9_.:-]+$/.test(trimmed) || trimmed.includes('..')) {
    return undefined
  }
  return trimmed
}

export function parseStorageSyncHistoryResponse(
  raw: unknown,
): StorageSyncHistoryResult {
  const parsed = mediaSyncHistoryResponseWireSchema.parse(raw)
  const operationId = sanitizeOptionalOperationId(parsed.operation_id)
  return {
    ok: true,
    batchId: parsed.batch_id.trim(),
    nodeId: parsed.node_id.trim(),
    scanned: parsed.scanned,
    enqueued: parsed.enqueued,
    skippedAlreadySynced: parsed.skipped_already_synced,
    skippedAlreadyQueued: parsed.skipped_already_queued,
    skippedNoLocal: parsed.skipped_no_local,
    skippedUnowned: parsed.skipped_unowned,
    skippedExpired: parsed.skipped_expired,
    skippedOtherNode: parsed.skipped_other_node,
    ...(operationId ? { operationId } : {}),
  }
}

const mediaSyncRetryResponseWireSchema = z.object({
  ok: z.literal(true),
  retried: nonNegIntSchema,
  operation_id: z.string().optional(),
})

export function parseStorageSyncRetryResponse(
  raw: unknown,
): StorageSyncRetryResult {
  const parsed = mediaSyncRetryResponseWireSchema.parse(raw)
  const operationId = sanitizeOptionalOperationId(parsed.operation_id)
  return {
    ok: true,
    retried: parsed.retried,
    ...(operationId ? { operationId } : {}),
  }
}

// ---------------------------------------------------------------------------
// C05 独立存储管理：后端信息、WebDAV 探测、同步作业分页、完整 image_storage 配置切片
// ---------------------------------------------------------------------------

const storageInfoResponseWireSchema = z.object({
  backend: z.object({
    type: z.string(),
  }),
  health: z.object({
    ok: z.boolean(),
    status: z.string(),
    reason: z.string().nullable().optional(),
    schema_version: nonNegIntSchema.nullable().optional(),
    server_version: z.string().nullable().optional(),
    business_storage_ready: z.boolean().nullable().optional(),
    maintenance: z.boolean().nullable().optional(),
    maintenance_reason: z.string().nullable().optional(),
    unready_domains: z.array(z.string()).nullable().optional(),
    pool: z.record(z.string(), z.unknown()).nullable().optional(),
  }),
})

function extractSafePoolInt(
  pool: Record<string, unknown>,
  keys: readonly string[],
): number | null {
  for (const key of keys) {
    const val = pool[key]
    if (typeof val === 'number' && Number.isFinite(val) && val >= 0) {
      return Math.trunc(val)
    }
  }
  return null
}

export function parseStorageInfoResponse(raw: unknown): StorageInfoSnapshot {
  const parsed = storageInfoResponseWireSchema.parse(raw)
  const h = parsed.health
  let pool: StorageInfoPoolStats | null = null
  if (h.pool && typeof h.pool === 'object' && !Array.isArray(h.pool)) {
    const openConnections = extractSafePoolInt(h.pool, [
      'open_connections',
      'OpenConnections',
    ])
    const inUse = extractSafePoolInt(h.pool, ['in_use', 'InUse'])
    const idle = extractSafePoolInt(h.pool, ['idle', 'Idle'])
    const maxOpenConnections = extractSafePoolInt(h.pool, [
      'max_open_connections',
      'MaxOpenConnections',
    ])
    const waitCount = extractSafePoolInt(h.pool, ['wait_count', 'WaitCount'])
    const waitDurationMs = extractSafePoolInt(h.pool, [
      'wait_duration_ms',
      'WaitDurationMs',
    ])
    if (
      openConnections !== null ||
      inUse !== null ||
      idle !== null ||
      maxOpenConnections !== null ||
      waitCount !== null ||
      waitDurationMs !== null
    ) {
      pool = {
        openConnections,
        inUse,
        idle,
        maxOpenConnections,
        waitCount,
        waitDurationMs,
      }
    }
  }

  const rawReason = typeof h.reason === 'string' ? sanitizeSyncError(h.reason) : ''
  const rawMaintReason =
    typeof h.maintenance_reason === 'string'
      ? sanitizeSyncError(h.maintenance_reason)
      : ''
  const rawServerVersion =
    typeof h.server_version === 'string'
      ? sanitizeSafeOptionalText(h.server_version)
      : null

  return {
    backendType: parsed.backend.type.trim() || 'unknown',
    ok: h.ok,
    status: h.status.trim() || (h.ok ? 'healthy' : 'unhealthy'),
    reason: rawReason || null,
    schemaVersion:
      typeof h.schema_version === 'number' ? h.schema_version : null,
    serverVersion: rawServerVersion ?? null,
    businessStorageReady:
      typeof h.business_storage_ready === 'boolean'
        ? h.business_storage_ready
        : null,
    maintenance: h.maintenance === true,
    maintenanceReason: rawMaintReason || null,
    unreadyDomains: Array.isArray(h.unready_domains)
      ? h.unready_domains
          .map((d) => d.trim())
          .filter((d) => d.length > 0 && !looksLikeCredentialString(d))
      : [],
    pool,
  }
}

const webdavTestResponseWireSchema = z.object({
  ok: z.boolean(),
  status_code: nonNegIntSchema.optional().default(0),
  root_exists: z.boolean().optional().default(false),
  latency_ms: nonNegIntSchema.optional().default(0),
  message: z.string().optional().default(''),
})

export function parseWebdavTestResponse(raw: unknown): WebdavNodeTestResult {
  const parsed = webdavTestResponseWireSchema.parse(raw)
  return {
    ok: parsed.ok,
    statusCode: parsed.status_code,
    rootExists: parsed.root_exists,
    latencyMs: parsed.latency_ms,
    message: sanitizeSyncError(parsed.message),
  }
}

const MEDIA_SYNC_JOB_STATUS_ENUM = z.enum([
  'pending',
  'running',
  'cleanup_staging',
  'succeeded',
  'failed',
  'paused_node_disabled',
])

const MEDIA_SYNC_SOURCE_KIND_ENUM = z.enum(['local', 'staging'])

const mediaSyncJobItemWireSchema = z.object({
  job_id: z.string(),
  rel: z.string(),
  node_id: z.string(),
  source_kind: MEDIA_SYNC_SOURCE_KIND_ENUM,
  batch_id: z.string(),
  status: MEDIA_SYNC_JOB_STATUS_ENUM,
  attempts: nonNegIntSchema,
  max_attempts: nonNegIntSchema,
  last_error: z.string(),
  created_at: nonNegIntSchema,
  updated_at: nonNegIntSchema,
})

const mediaSyncBatchSummaryWireSchema = z.object({
  batch_id: z.string(),
  node_id: z.string(),
  total: nonNegIntSchema,
  pending: nonNegIntSchema,
  succeeded: nonNegIntSchema,
  failed: nonNegIntSchema,
  paused_node_disabled: nonNegIntSchema,
  latest_updated_at: nonNegIntSchema,
})

const mediaSyncJobsSummaryWireSchema = z.object({
  total: nonNegIntSchema,
  pending: nonNegIntSchema,
  running: nonNegIntSchema,
  cleanup_staging: nonNegIntSchema,
  succeeded: nonNegIntSchema,
  failed: nonNegIntSchema,
  paused_node_disabled: nonNegIntSchema,
})

const mediaSyncJobsListResponseWireSchema = z.object({
  items: z.array(mediaSyncJobItemWireSchema),
  total: nonNegIntSchema,
  page: z.number().int().min(1),
  page_size: z.number().int().min(1),
  has_more: z.boolean(),
  summary: mediaSyncJobsSummaryWireSchema,
  batches: z.array(mediaSyncBatchSummaryWireSchema),
})

export function parseMediaSyncJobsResponse(
  raw: unknown,
): MediaSyncJobsListResult {
  const parsed = mediaSyncJobsListResponseWireSchema.parse(raw)
  const items: MediaSyncJobItem[] = parsed.items.map((item) => ({
    jobId: item.job_id.trim(),
    rel: item.rel.trim(),
    nodeId: item.node_id.trim(),
    sourceKind: item.source_kind as MediaSyncJobSourceKind,
    batchId: item.batch_id.trim(),
    status: item.status as MediaSyncJobStatus,
    attempts: item.attempts,
    maxAttempts: item.max_attempts,
    lastError: sanitizeSyncError(item.last_error),
    createdAt: item.created_at,
    updatedAt: item.updated_at,
  }))
  const batches: MediaSyncBatchSummary[] = parsed.batches.map((b) => ({
    batchId: b.batch_id.trim(),
    nodeId: b.node_id.trim(),
    total: b.total,
    pending: b.pending,
    succeeded: b.succeeded,
    failed: b.failed,
    pausedNodeDisabled: b.paused_node_disabled,
    latestUpdatedAt: b.latest_updated_at,
  }))
  const summary: MediaSyncJobsSummary = {
    total: parsed.summary.total,
    pending: parsed.summary.pending,
    running: parsed.summary.running,
    cleanupStaging: parsed.summary.cleanup_staging,
    succeeded: parsed.summary.succeeded,
    failed: parsed.summary.failed,
    pausedNodeDisabled: parsed.summary.paused_node_disabled,
  }
  return {
    items,
    total: parsed.total,
    page: parsed.page,
    pageSize: parsed.page_size,
    hasMore: parsed.has_more,
    summary,
    batches,
  }
}

const fullImageStorageNodeWireSchema = z.object({
  id: z.string(),
  name: z.string().optional(),
  url: z.string().optional(),
  root_path: z.string().optional(),
  username: z.string().optional(),
  has_password: z.boolean().optional(),
  enabled: z.boolean().optional(),
})

const fullImageStorageConfigWireSchema = z.object({
  mode: z.enum(['local', 'both', 'webdav']).optional(),
  enabled: z.boolean().optional(),
  default_node_id: z.string().optional(),
  public_base_url: z.string().optional(),
  local_retention_days: nonNegIntSchema.optional(),
  webdav_retention_days: nonNegIntSchema.optional(),
  thumbnail_retention_days: nonNegIntSchema.optional(),
  webdav_auto_cleanup: z.boolean().optional(),
  nodes: z.array(fullImageStorageNodeWireSchema).nullable().optional(),
})

const fullImageStorageSettingsGetResponseWireSchema = z.object({
  config: z.object({
    image_storage: fullImageStorageConfigWireSchema.nullable().optional(),
  }),
  generation: nonNegIntSchema.optional(),
})

const fullImageStorageSettingsUpdateResponseWireSchema = z.object({
  config: z.object({
    image_storage: fullImageStorageConfigWireSchema.nullable().optional(),
  }),
  generation: nonNegIntSchema,
  previous_generation: nonNegIntSchema,
  apply_mode: settingsApplyModeSchema,
  idempotent: z.boolean(),
  degraded: z.boolean(),
})

function stripUrlUserInfoForDisplay(raw: string | undefined): string {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) return ''
  return trimmed.replace(/^([a-z][a-z0-9+.-]*:\/\/)[^@\s/]+@/i, '$1')
}

function projectImageStorageSettingsSlice(
  slice: z.infer<typeof fullImageStorageConfigWireSchema> | null | undefined,
): Omit<ImageStorageSettingsSnapshot, 'generation'> {
  const rawMode = slice?.mode ?? 'local'
  const mode: ImageStorageMode =
    rawMode === 'both' || rawMode === 'webdav' ? rawMode : 'local'
  const enabled =
    mode === 'local' ? false : slice?.enabled !== undefined ? slice.enabled : true
  const defaultNodeId = (slice?.default_node_id ?? '').trim()
  const publicBaseUrl = stripUrlUserInfoForDisplay(slice?.public_base_url)

  const seen = new Set<string>()
  const nodes: ImageStorageWebdavNodeConfig[] = []
  for (const rawNode of slice?.nodes ?? []) {
    const id = rawNode.id.trim()
    if (!id || seen.has(id) || looksLikeCredentialString(id)) continue
    seen.add(id)
    const cleanName = sanitizeSafeOptionalText(rawNode.name) ?? id
    const cleanUrl = stripUrlUserInfoForDisplay(rawNode.url)
    const cleanRootPath =
      (rawNode.root_path ?? '').trim().replace(/^\/+|\/+$/g, '') ||
      'jovemage/images'
    const cleanUsername = (rawNode.username ?? '').trim()
    nodes.push({
      id,
      name: cleanName,
      url: cleanUrl,
      rootPath: cleanRootPath,
      username: cleanUsername,
      // 严禁把服务端可能误传的明文 password 落入快照，仅保留布尔标记
      hasPassword: rawNode.has_password === true,
      enabled: rawNode.enabled === true,
    })
  }

  return {
    mode,
    enabled,
    defaultNodeId,
    publicBaseUrl,
    localRetentionDays: slice?.local_retention_days ?? 15,
    webdavRetentionDays: slice?.webdav_retention_days ?? 0,
    thumbnailRetentionDays: slice?.thumbnail_retention_days ?? 15,
    webdavAutoCleanup: slice?.webdav_auto_cleanup === true,
    nodes,
  }
}

export function parseImageStorageSettingsResponse(
  raw: unknown,
): ImageStorageSettingsSnapshot {
  const parsed = fullImageStorageSettingsGetResponseWireSchema.parse(raw)
  return {
    ...projectImageStorageSettingsSlice(parsed.config.image_storage),
    generation:
      parsed.generation !== undefined && isValidGeneration(parsed.generation)
        ? parsed.generation
        : null,
  }
}

export function parseImageStorageSettingsUpdateResponse(
  raw: unknown,
): ImageStorageSettingsUpdateResult {
  const parsed = fullImageStorageSettingsUpdateResponseWireSchema.parse(raw)
  return {
    ...projectImageStorageSettingsSlice(parsed.config.image_storage),
    generation: parsed.generation,
    previousGeneration: parsed.previous_generation,
    applyMode: parsed.apply_mode as SettingsApplyMode,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const mediaReconcileResponseWireSchema = z.object({
  ok: z.literal(true),
  available: nonNegIntSchema,
  missing: nonNegIntSchema,
  staging_available: nonNegIntSchema.optional(),
  staging_missing: nonNegIntSchema.optional(),
  remote_scanned: nonNegIntSchema.optional(),
  remote_verified: nonNegIntSchema.optional(),
  remote_missing: nonNegIntSchema.optional(),
  remote_mismatch: nonNegIntSchema.optional(),
  remote_skipped_disabled: nonNegIntSchema.optional(),
  remote_errors: nonNegIntSchema.optional(),
})

export function parseStorageReconcileResponse(
  raw: unknown,
): StorageReconcileResult {
  const parsed = mediaReconcileResponseWireSchema.parse(raw)
  // 严格保留缺失字段为 null，绝不将未返回的远端/暂存字段伪造为 0 通过
  return {
    ok: true,
    available: parsed.available,
    missing: parsed.missing,
    stagingAvailable:
      parsed.staging_available !== undefined ? parsed.staging_available : null,
    stagingMissing:
      parsed.staging_missing !== undefined ? parsed.staging_missing : null,
    remoteScanned:
      parsed.remote_scanned !== undefined ? parsed.remote_scanned : null,
    remoteVerified:
      parsed.remote_verified !== undefined ? parsed.remote_verified : null,
    remoteMissing:
      parsed.remote_missing !== undefined ? parsed.remote_missing : null,
    remoteMismatch:
      parsed.remote_mismatch !== undefined ? parsed.remote_mismatch : null,
    remoteSkippedDisabled:
      parsed.remote_skipped_disabled !== undefined
        ? parsed.remote_skipped_disabled
        : null,
    remoteErrors:
      parsed.remote_errors !== undefined ? parsed.remote_errors : null,
  }
}

const localRetentionReportWireSchema = z.object({
  scanned: nonNegIntSchema,
  removed: nonNegIntSchema,
  protected_unsynced: nonNegIntSchema,
  skipped_no_timestamp: nonNegIntSchema,
  errors: nonNegIntSchema,
  freed_bytes: nonNegIntSchema,
})

const remoteRetentionReportWireSchema = z.object({
  enabled: z.boolean(),
  scanned: nonNegIntSchema,
  candidates: nonNegIntSchema,
  removed: nonNegIntSchema,
  skipped_disabled: nonNegIntSchema,
  skipped_no_verified_at: nonNegIntSchema,
  protected_unowned: nonNegIntSchema,
  protected_in_flight: nonNegIntSchema,
  protected_mismatch: nonNegIntSchema,
  errors: nonNegIntSchema,
  freed_bytes: nonNegIntSchema,
})

const thumbnailCleanupResultWireSchema = z.object({
  scanned: nonNegIntSchema,
  removed: nonNegIntSchema,
  errors: nonNegIntSchema,
  freed_bytes: nonNegIntSchema,
})

const mediaRetentionRunResponseWireSchema = z.object({
  ok: z.literal(true),
  report: z.object({
    run_at: isoTimestampSchema,
    local: localRetentionReportWireSchema,
    remote: remoteRetentionReportWireSchema,
    thumbnails: thumbnailCleanupResultWireSchema,
  }),
})

export function parseStorageRetentionRunResponse(
  raw: unknown,
): StorageRetentionRunResult {
  const parsed = mediaRetentionRunResponseWireSchema.parse(raw)
  const local: LocalRetentionReport = {
    scanned: parsed.report.local.scanned,
    removed: parsed.report.local.removed,
    protectedUnsynced: parsed.report.local.protected_unsynced,
    skippedNoTimestamp: parsed.report.local.skipped_no_timestamp,
    errors: parsed.report.local.errors,
    freedBytes: parsed.report.local.freed_bytes,
  }
  const remote: RemoteRetentionReport = {
    enabled: parsed.report.remote.enabled,
    scanned: parsed.report.remote.scanned,
    candidates: parsed.report.remote.candidates,
    removed: parsed.report.remote.removed,
    skippedDisabled: parsed.report.remote.skipped_disabled,
    skippedNoVerifiedAt: parsed.report.remote.skipped_no_verified_at,
    protectedUnowned: parsed.report.remote.protected_unowned,
    protectedInFlight: parsed.report.remote.protected_in_flight,
    protectedMismatch: parsed.report.remote.protected_mismatch,
    errors: parsed.report.remote.errors,
    freedBytes: parsed.report.remote.freed_bytes,
  }
  const thumbnails: ThumbnailCleanupResult = {
    scanned: parsed.report.thumbnails.scanned,
    removed: parsed.report.thumbnails.removed,
    errors: parsed.report.thumbnails.errors,
    freedBytes: parsed.report.thumbnails.freed_bytes,
  }
  return {
    ok: true,
    runAt: parsed.report.run_at,
    local,
    remote,
    thumbnails,
  }
}

// --- 实时模型目录、单图诊断与待核验条件裁决 ---

const modelCatalogLineWireSchema = z.object({
  channel_id: z.enum(RETAINED_CHANNELS),
  line_id: z.enum(ACCOUNT_ROUTE_LINES),
  enabled: z.boolean(),
  wired: z.boolean(),
  status: z.enum(['ready', 'unconfigured', 'unavailable', 'disabled']),
  configured_accounts: nonNegIntSchema,
  available_accounts: nonNegIntSchema,
  supports_image: z.boolean(),
  supports_edit: z.boolean(),
  models: z.array(z.string()).nullable().optional(),
})

const modelCatalogResponseWireSchema = z.object({
  object: z.literal('model_catalog'),
  openai_models_endpoint: z.literal('/v1/models'),
  source: z.object({
    image: z.enum(['runtime', 'empty']),
  }),
  lines: z.array(modelCatalogLineWireSchema),
  image_models: z.array(z.string()).nullable().optional(),
  all_models: z.array(z.string()).nullable().optional(),
})

export function parseModelCatalogResponse(raw: unknown): ModelCatalogSnapshot {
  const parsed = modelCatalogResponseWireSchema.parse(raw)
  const lines: ModelCatalogLineItem[] = parsed.lines.map((line) => ({
    channelId: line.channel_id as AccountChannel,
    lineId: line.line_id,
    enabled: line.enabled,
    wired: line.wired,
    status: line.status as ModelCatalogLineStatus,
    configuredAccounts: line.configured_accounts,
    availableAccounts: line.available_accounts,
    supportsImage: line.supports_image,
    supportsEdit: line.supports_edit,
    models: [...(line.models ?? [])],
  }))
  return {
    object: 'model_catalog',
    openaiModelsEndpoint: '/v1/models',
    source: { image: parsed.source.image },
    lines,
    imageModels: [...(parsed.image_models ?? [])],
    allModels: [...(parsed.all_models ?? [])],
  }
}

const diagnosticImageOutputItemWireSchema = z.object({
  url: z.string().optional(),
  b64_json: z.string().optional(),
  revised_prompt: z.string().optional(),
})

const diagnosticsImageResponseWireSchema = z.object({
  task_id: nonEmptyTrimmedStringSchema.refine((val) => isValidOpsTaskId(val.trim()), {
    message: 'task_id 格式无效',
  }),
  created: nonNegIntSchema,
  channel_id: nonEmptyTrimmedStringSchema,
  line_id: z.string(),
  model: nonEmptyTrimmedStringSchema,
  operation: z.enum(['generate', 'edit']),
  elapsed_ms: nonNegIntSchema,
  replayed: z.boolean(),
  saved_rels: z.array(z.string()).nullable().optional(),
  proxy_source: z.string(),
  caller_kind: z.literal('admin_diagnostic'),
  data: z.array(diagnosticImageOutputItemWireSchema),
})

export function parseDiagnosticImageResponse(
  raw: unknown,
): DiagnosticImageResult {
  const parsed = diagnosticsImageResponseWireSchema.parse(raw)
  const savedRels = (parsed.saved_rels ?? []).map((rel) => rel.trim()).filter(Boolean)
  const images: DiagnosticImageOutputItem[] = parsed.data.map((entry, idx) => {
    const out: DiagnosticImageOutputItem = {}
    if (entry.url && entry.url.trim().length > 0) {
      out.url = entry.url.trim()
    }
    if (entry.b64_json && entry.b64_json.trim().length > 0) {
      out.b64Json = entry.b64_json.trim()
    }
    const rel = savedRels[idx]
    if (rel) {
      out.rel = rel
    }
    if (entry.revised_prompt !== undefined && entry.revised_prompt.trim().length > 0) {
      out.revisedPrompt = maskEmbeddedCredentials(entry.revised_prompt.trim())
    }
    return out
  })

  return {
    taskId: parsed.task_id.trim(),
    created: parsed.created,
    channelId: parsed.channel_id.trim(),
    lineId: parsed.line_id.trim(),
    model: parsed.model.trim(),
    operation: parsed.operation,
    elapsedMs: parsed.elapsed_ms,
    replayed: parsed.replayed,
    savedRels,
    proxySource: sanitizeDisplayProxy(parsed.proxy_source) ?? '',
    callerKind: 'admin_diagnostic',
    images,
  }
}

const pendingVerificationSourceWireSchema = z.enum([
  'image_task',
  'dedup_fact',
])

const pendingVerificationItemWireSchema = z.object({
  task_id: nonEmptyTrimmedStringSchema,
  source: pendingVerificationSourceWireSchema,
  caller_kind: z.string(),
  caller_label: z.string(),
  operation: z.string(),
  channel_id: z.string(),
  line_id: z.string().optional(),
  model: z.string(),
  account_alias: z.string().optional(),
  requested_count: nonNegIntSchema,
  outbound_count: nonNegIntSchema,
  succeeded_count: nonNegIntSchema,
  status: z.string(),
  usage_recorded: z.boolean(),
  error_http_status: nonNegIntSchema.optional(),
  error_code: z.string().optional(),
  error_type: z.string().optional(),
  error_message: z.string().optional(),
  created_at: nonNegIntSchema,
  updated_at: nonNegIntSchema,
  elapsed_ms: nonNegIntSchema,
  recovery_state: z.string(),
  recovery_reason_code: z.string().optional(),
  resolution_token: nonEmptyTrimmedStringSchema,
})

const pendingVerificationListResponseWireSchema = z.object({
  items: z.array(pendingVerificationItemWireSchema),
  total: nonNegIntSchema,
  page: posIntSchema,
  page_size: imageTaskPageSizeWireSchema,
  as_of: isoTimestampSchema,
})

export function parsePendingVerificationsResponse(
  raw: unknown,
): PendingVerificationsResponse {
  const parsed = pendingVerificationListResponseWireSchema.parse(raw)
  const items: PendingVerificationListItem[] = parsed.items.map((item) => ({
    taskId: item.task_id.trim(),
    source: item.source as PendingVerificationSource,
    callerKind: item.caller_kind.trim(),
    callerLabel: sanitizeSafeOptionalText(item.caller_label) ?? '',
    operation: item.operation.trim(),
    channelId: item.channel_id.trim(),
    lineId: (item.line_id ?? '').trim(),
    model: item.model.trim(),
    accountAlias: sanitizeSafeOptionalText(item.account_alias) ?? '',
    requestedCount: item.requested_count,
    outboundCount: item.outbound_count,
    succeededCount: item.succeeded_count,
    status: item.status.trim(),
    usageRecorded: item.usage_recorded,
    errorHttpStatus:
      item.error_http_status !== undefined && item.error_http_status > 0
        ? item.error_http_status
        : null,
    errorCode: (item.error_code ?? '').trim(),
    errorType: (item.error_type ?? '').trim(),
    errorMessage: sanitizeSafeErrorText(item.error_message) ?? '',
    createdAt: item.created_at,
    updatedAt: item.updated_at,
    elapsedMs: item.elapsed_ms,
    recoveryState: item.recovery_state.trim(),
    recoveryReasonCode: (item.recovery_reason_code ?? '').trim(),
    resolutionToken: item.resolution_token.trim(),
  }))

  return {
    items,
    total: parsed.total,
    page: parsed.page,
    pageSize: parsed.page_size,
    asOf: parsed.as_of,
  }
}

const resolvedPendingSummaryWireSchema = z.object({
  task_id: nonEmptyTrimmedStringSchema,
  source: pendingVerificationSourceWireSchema,
  caller_kind: z.string(),
  caller_label: z.string(),
  operation: z.string(),
  channel_id: z.string(),
  line_id: z.string().optional(),
  model: z.string(),
  account_alias: z.string().optional(),
  requested_count: nonNegIntSchema,
  outbound_count: nonNegIntSchema,
  succeeded_count: nonNegIntSchema,
  status: z.string(),
  usage_recorded: z.boolean(),
  error_http_status: nonNegIntSchema.optional(),
  error_code: z.string().optional(),
  error_type: z.string().optional(),
  error_message: z.string().optional(),
  created_at: nonNegIntSchema,
  updated_at: nonNegIntSchema,
  elapsed_ms: nonNegIntSchema,
})

const resolvePendingVerificationResponseWireSchema = z.object({
  item: resolvedPendingSummaryWireSchema,
})

export function parseResolvePendingVerificationResponse(
  raw: unknown,
): ResolvePendingVerificationResult {
  const parsed = resolvePendingVerificationResponseWireSchema.parse(raw)
  const src = parsed.item
  // 严格白名单构造无令牌摘要对象，杜绝任何 resolution_token 字段残留
  const item: ResolvedPendingVerificationSummary = {
    taskId: src.task_id.trim(),
    source: src.source as PendingVerificationSource,
    callerKind: src.caller_kind.trim(),
    callerLabel: sanitizeSafeOptionalText(src.caller_label) ?? '',
    operation: src.operation.trim(),
    channelId: src.channel_id.trim(),
    lineId: (src.line_id ?? '').trim(),
    model: src.model.trim(),
    accountAlias: sanitizeSafeOptionalText(src.account_alias) ?? '',
    requestedCount: src.requested_count,
    outboundCount: src.outbound_count,
    succeededCount: src.succeeded_count,
    status: src.status.trim(),
    usageRecorded: src.usage_recorded,
    errorHttpStatus:
      src.error_http_status !== undefined && src.error_http_status > 0
        ? src.error_http_status
        : null,
    errorCode: (src.error_code ?? '').trim(),
    errorType: (src.error_type ?? '').trim(),
    errorMessage: sanitizeSafeErrorText(src.error_message) ?? '',
    createdAt: src.created_at,
    updatedAt: src.updated_at,
    elapsedMs: src.elapsed_ms,
  }
  return { item }
}

// ---------------------------------------------------------------------------
// 19. C02 账号并行批次作业与通用管理操作底座解析（/api/account-jobs* & /api/admin-operations*）
// ---------------------------------------------------------------------------

const accountJobActionWireSchema = z.enum([
  'probe',
  'refresh',
  'enable',
  'disable',
  'group',
  'delete',
])

const accountJobScopeKindWireSchema = z.enum(['filter', 'ids', 'single'])

const adminOperationKindWireSchema = z.enum([
  'sync',
  'batch_job',
  'security_event',
])

const adminOperationActorTypeWireSchema = z.enum([
  'admin',
  'unauthenticated_security',
])

const adminOperationStatusWireSchema = z.enum([
  'queued',
  'running',
  'cancel_requested',
  'succeeded',
  'partial',
  'failed',
  'cancelled',
  'interrupted',
  'rejected',
  'uncertain',
])

const adminOperationItemStatusWireSchema = z.enum([
  'queued',
  'running',
  'succeeded',
  'skipped',
  'failed',
  'cancelled',
  'unknown',
])

const adminOperationCountsWireSchema = z.object({
  total: nonNegIntSchema,
  queued: nonNegIntSchema,
  running: nonNegIntSchema,
  succeeded: nonNegIntSchema,
  skipped: nonNegIntSchema,
  failed: nonNegIntSchema,
  cancelled: nonNegIntSchema,
  unknown: nonNegIntSchema,
})

const accountJobSampleTargetWireSchema = z.object({
  account_id: nonEmptyTrimmedStringSchema,
  channel_id: z.string().optional(),
  eligible: z.boolean(),
  group_id: z.string().optional(),
  label: z.string(),
  skip_reason: z.string().optional(),
})

const accountJobPreviewResponseWireSchema = z.object({
  accounts_generation: nonNegIntSchema,
  action: accountJobActionWireSchema,
  eligible_count: nonNegIntSchema,
  is_unfiltered_all_pool: z.boolean(),
  matched_count: nonNegIntSchema,
  preview_digest: nonEmptyTrimmedStringSchema,
  requires_confirm_delete: z.boolean(),
  requires_confirm_phrase: z.boolean(),
  sample_targets: z.array(accountJobSampleTargetWireSchema),
  scope_kind: accountJobScopeKindWireSchema,
  scope_summary: z.string(),
  skip_reasons: z.record(z.string(), nonNegIntSchema).optional(),
  skipped_count: nonNegIntSchema,
})

const adminOperationHeaderWireSchema = z.object({
  operation_id: nonEmptyTrimmedStringSchema,
  seq_id: nonNegIntSchema,
  kind: adminOperationKindWireSchema,
  module: z.string(),
  action: z.string(),
  scope_kind: z.string(),
  scope_digest: z.string(),
  scope: z.record(z.string(), z.unknown()).optional(),
  target_type: z.string(),
  target_id: z.string(),
  target_label: z.string(),
  actor_type: adminOperationActorTypeWireSchema,
  actor_id: z.string(),
  source_ip: z.string(),
  status: adminOperationStatusWireSchema,
  reason_code: z.string().optional(),
  summary: z.string(),
  can_cancel: z.boolean(),
  cancel_requested: z.boolean(),
  counts: adminOperationCountsWireSchema,
  revision: nonNegIntSchema,
  instance_generation: nonNegIntSchema,
  diff: z.record(z.string(), z.unknown()).optional(),
  created_at_ms: nonNegIntSchema,
  started_at_ms: nonNegIntSchema.optional(),
  updated_at_ms: nonNegIntSchema,
  finished_at_ms: nonNegIntSchema.optional(),
})

const accountJobSubmitResponseWireSchema = z.object({
  idempotent_replay: z.boolean(),
  operation: adminOperationHeaderWireSchema,
})

const adminOperationEventWireSchema = z.object({
  seq_id: nonNegIntSchema,
  operation_id: nonEmptyTrimmedStringSchema,
  event_type: z.string(),
  level: z.string(),
  message: z.string(),
  meta: z.record(z.string(), z.unknown()).optional(),
  created_at_ms: nonNegIntSchema,
})

const adminOperationDetailResponseWireSchema = z.object({
  operation: adminOperationHeaderWireSchema,
  events: z.array(adminOperationEventWireSchema),
})

const adminOperationItemWireSchema = z.object({
  seq_id: nonNegIntSchema,
  operation_id: nonEmptyTrimmedStringSchema,
  target_index: nonNegIntSchema,
  target_type: z.string(),
  target_id: z.string(),
  target_label: z.string(),
  status: adminOperationItemStatusWireSchema,
  attempt_count: nonNegIntSchema,
  reason_code: z.string().optional(),
  error_message: z.string().optional(),
  result: z.record(z.string(), z.unknown()).optional(),
  started_at_ms: nonNegIntSchema.optional(),
  updated_at_ms: nonNegIntSchema,
  finished_at_ms: nonNegIntSchema.optional(),
})

const adminOperationItemsResponseWireSchema = z.object({
  operation_id: nonEmptyTrimmedStringSchema,
  revision: nonNegIntSchema,
  counts: adminOperationCountsWireSchema,
  items: z.array(adminOperationItemWireSchema),
  total: nonNegIntSchema,
  page: posIntSchema,
  page_size: posIntSchema,
})

const adminOperationsSummaryWireSchema = z.object({
  total: nonNegIntSchema,
  active: nonNegIntSchema,
  queued: nonNegIntSchema,
  running: nonNegIntSchema,
  cancel_requested: nonNegIntSchema,
  succeeded: nonNegIntSchema,
  partial: nonNegIntSchema,
  failed: nonNegIntSchema,
  cancelled: nonNegIntSchema,
  interrupted: nonNegIntSchema,
  rejected: nonNegIntSchema,
  uncertain: nonNegIntSchema,
})

const adminOperationsListResponseWireSchema = z.object({
  as_of: nonNegIntSchema,
  console_generation: nonNegIntSchema,
  global_active: nonNegIntSchema.optional(),
  items: z.array(adminOperationHeaderWireSchema),
  page: posIntSchema,
  page_size: posIntSchema,
  total: nonNegIntSchema,
  summary: adminOperationsSummaryWireSchema,
})

const adminOperationCancelResponseWireSchema = z.object({
  operation: adminOperationHeaderWireSchema,
})

function sanitizeOperationText(raw: string | undefined): string {
  if (!raw) return ''
  const trimmed = raw.trim()
  if (!trimmed) return ''
  const masked = maskEmbeddedCredentials(trimmed)
  if (looksLikeCredentialString(masked)) return '[REDACTED]'
  return masked
}

const OPERATION_PROTOTYPE_POLLUTION_KEYS = new Set([
  '__proto__',
  'constructor',
  'prototype',
])

// 与后端 internal/ops/redact.go 对齐的归一化敏感键全集（放行纯存在性布尔 has_* 及 key_prefix / idempotency_key / scope_kind 等安全键）
const SENSITIVE_OPERATION_EXACT_KEYS = new Set([
  'token',
  'access_token',
  'refresh_token',
  'session_token',
  'sessiontoken',
  'id_token',
  'csrf_token',
  'auth_token',
  'resolution_token',
  'csrf',
  'cookie',
  'cookies',
  'authorization',
  'bearer',
  'password',
  'passwd',
  'passphrase',
  'confirm_passphrase',
  'secret',
  'secret_access_key',
  'access_key',
  'access_key_id',
  'api_key',
  'apikey',
  'client_secret',
  'cf_clearance',
  'clearance',
  'private_key',
  'credentials',
  'credential',
  'dx',
  'oai_sc',
  'raw_key',
  'key_plaintext',
  'prompt',
  'prompts',
  'key_hash',
  'x_forwarded_for',
  'x_real_ip',
  'forwarded',
  'raw_headers',
])

const SENSITIVE_OPERATION_SUBSTRINGS = [
  'access_token',
  'refresh_token',
  'session_token',
  'sessiontoken',
  'id_token',
  'csrf_token',
  'auth_token',
  'resolution_token',
  'password',
  'passwd',
  'passphrase',
  'secret',
  'cookie',
  'authorization',
  'api_key',
  'apikey',
  'access_key',
  'raw_key',
  'key_plaintext',
  'key_hash',
  'clearance',
  'private_key',
  'bearer',
  'credential',
  'x_forwarded_for',
  'x_real_ip',
  'raw_headers',
] as const

function isSensitiveOperationFieldKey(key: string, value: unknown): boolean {
  const norm = key.trim().toLowerCase().replace(/-/g, '_')
  if (!norm) return false
  // 仅报告存在性的布尔字段（如 has_passphrase / has_secret_access_key / has_refresh_token）本身非秘密
  if (norm.startsWith('has_') && typeof value === 'boolean') {
    return false
  }
  if (SENSITIVE_OPERATION_EXACT_KEYS.has(norm)) {
    return true
  }
  for (const sub of SENSITIVE_OPERATION_SUBSTRINGS) {
    if (norm.includes(sub)) return true
  }
  return norm.endsWith('_token') || norm.endsWith('_prompt')
}

function isBinaryOperationFieldKey(key: string): boolean {
  const norm = key.trim().toLowerCase().replace(/-/g, '_')
  return norm === 'b64_json' || norm.includes('base64')
}

/**
 * 严格判定服务端脱敏变更标记：仅允许纯对象、键集 ⊆ { changed, redacted }、
 * `changed === true` 且无任何额外字段，杜绝伪造 `{ changed: true, plaintext: "..." }` 留存或误显。
 */
export function isRedactedChangedMarker(value: unknown): boolean {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return false
  const proto = Object.getPrototypeOf(value)
  if (proto !== Object.prototype && proto !== null) return false
  const entries = Object.entries(value as Record<string, unknown>)
  if (entries.length === 0) return false
  let hasChangedTrue = false
  for (const [k, v] of entries) {
    if (k === 'changed' && v === true) {
      hasChangedTrue = true
      continue
    }
    if (k === 'redacted' && typeof v === 'boolean') {
      continue
    }
    // 禁止任何额外字符串或前后原值穿透
    return false
  }
  return hasChangedTrue
}

function sanitizeOperationPayloadValue(value: unknown, depth = 0): unknown {
  if (depth > 4) return '[TRUNCATED]'
  if (value === null || value === undefined) return value
  if (typeof value === 'string') {
    return sanitizeOperationText(value)
  }
  if (typeof value === 'number' || typeof value === 'boolean') {
    return value
  }
  if (Array.isArray(value)) {
    return value
      .slice(0, 50)
      .map((entry) => sanitizeOperationPayloadValue(entry, depth + 1))
  }
  if (typeof value === 'object') {
    const out: Record<string, unknown> = {}
    for (const [k, v] of Object.entries(value as Record<string, unknown>)) {
      if (OPERATION_PROTOTYPE_POLLUTION_KEYS.has(k)) {
        continue
      }
      const norm = k.trim().toLowerCase().replace(/-/g, '_')
      if (OPERATION_PROTOTYPE_POLLUTION_KEYS.has(norm)) {
        continue
      }
      if (
        isSensitiveOperationFieldKey(k, v) ||
        isBinaryOperationFieldKey(k)
      ) {
        // 仅在严格满足纯布尔脱敏标记 `{ changed: true }` 时保留标记供差异视图展示「已更改（脱敏保护）」，其余一律剔除
        if (isRedactedChangedMarker(v)) {
          out[k] = { changed: true }
        }
        continue
      }
      out[k] = sanitizeOperationPayloadValue(v, depth + 1)
    }
    return out
  }
  return undefined
}

function sanitizeOperationRecord(
  raw: Record<string, unknown> | undefined,
): Record<string, unknown> | undefined {
  if (!raw) return undefined
  const sanitized = sanitizeOperationPayloadValue(raw, 0)
  return sanitized && typeof sanitized === 'object' && !Array.isArray(sanitized)
    ? (sanitized as Record<string, unknown>)
    : undefined
}

function mapAdminOperationCounts(
  raw: z.infer<typeof adminOperationCountsWireSchema>,
): AdminOperationCounts {
  return {
    total: raw.total,
    queued: raw.queued,
    running: raw.running,
    succeeded: raw.succeeded,
    skipped: raw.skipped,
    failed: raw.failed,
    cancelled: raw.cancelled,
    unknown: raw.unknown,
  }
}

function mapAdminOperationHeader(
  raw: z.infer<typeof adminOperationHeaderWireSchema>,
): AdminOperationHeader {
  const safeTargetId = raw.target_id.trim()
  const rawLabel = sanitizeOperationText(raw.target_label)
  const targetLabel =
    rawLabel && rawLabel !== '[REDACTED]' ? rawLabel : safeTargetId
  const safeScope = sanitizeOperationRecord(raw.scope)
  const safeDiff = sanitizeOperationRecord(raw.diff)

  return {
    operationId: raw.operation_id.trim(),
    seqId: raw.seq_id,
    kind: raw.kind as AdminOperationKind,
    module: raw.module.trim(),
    action: raw.action.trim(),
    scopeKind: raw.scope_kind.trim(),
    scopeDigest: raw.scope_digest.trim(),
    ...(safeScope !== undefined ? { scope: safeScope } : {}),
    targetType: raw.target_type.trim(),
    targetId: safeTargetId,
    targetLabel,
    actorType: raw.actor_type as AdminOperationActorType,
    actorId: raw.actor_id.trim(),
    sourceIp: raw.source_ip.trim(),
    status: raw.status as AdminOperationStatus,
    ...(raw.reason_code ? { reasonCode: raw.reason_code.trim() } : {}),
    summary: sanitizeOperationText(raw.summary),
    canCancel: raw.can_cancel,
    cancelRequested: raw.cancel_requested,
    counts: mapAdminOperationCounts(raw.counts),
    revision: raw.revision,
    instanceGeneration: raw.instance_generation,
    ...(safeDiff !== undefined ? { diff: safeDiff } : {}),
    createdAtMs: raw.created_at_ms,
    ...(raw.started_at_ms !== undefined && raw.started_at_ms > 0
      ? { startedAtMs: raw.started_at_ms }
      : {}),
    updatedAtMs: raw.updated_at_ms,
    ...(raw.finished_at_ms !== undefined && raw.finished_at_ms > 0
      ? { finishedAtMs: raw.finished_at_ms }
      : {}),
  }
}

export function parseAccountJobPreviewResponse(
  raw: unknown,
): AccountJobPreviewResult {
  const parsed = accountJobPreviewResponseWireSchema.parse(raw)
  const sampleTargets: AccountJobSampleTarget[] = parsed.sample_targets.map(
    (target) => {
      const safeId = target.account_id.trim()
      const cleanLabel = sanitizeOperationText(target.label)
      return {
        accountId: safeId,
        ...(target.channel_id ? { channelId: target.channel_id.trim() } : {}),
        eligible: target.eligible,
        ...(target.group_id ? { groupId: target.group_id.trim() } : {}),
        label: cleanLabel && cleanLabel !== '[REDACTED]' ? cleanLabel : safeId,
        ...(target.skip_reason
          ? { skipReason: target.skip_reason.trim() }
          : {}),
      }
    },
  )

  const skipReasons: Record<string, number> = {}
  if (parsed.skip_reasons) {
    for (const [k, v] of Object.entries(parsed.skip_reasons)) {
      const key = k.trim()
      if (key) skipReasons[key] = v
    }
  }

  return {
    accountsGeneration: parsed.accounts_generation,
    action: parsed.action as AccountJobAction,
    eligibleCount: parsed.eligible_count,
    isUnfilteredAllPool: parsed.is_unfiltered_all_pool,
    matchedCount: parsed.matched_count,
    previewDigest: parsed.preview_digest.trim(),
    requiresConfirmDelete: parsed.requires_confirm_delete,
    requiresConfirmPhrase: parsed.requires_confirm_phrase,
    sampleTargets,
    scopeKind: parsed.scope_kind as AccountJobScopeKind,
    scopeSummary: sanitizeOperationText(parsed.scope_summary),
    skipReasons,
    skippedCount: parsed.skipped_count,
  }
}

export function parseAccountJobSubmitResponse(
  raw: unknown,
): AccountJobSubmitResult {
  const parsed = accountJobSubmitResponseWireSchema.parse(raw)
  return {
    idempotentReplay: parsed.idempotent_replay,
    operation: mapAdminOperationHeader(parsed.operation),
  }
}

export function parseAdminOperationsListResponse(
  raw: unknown,
): AdminOperationListResult {
  const parsed = adminOperationsListResponseWireSchema.parse(raw)
  const summary: AdminOperationsSummary = {
    total: parsed.summary.total,
    active: parsed.summary.active,
    queued: parsed.summary.queued,
    running: parsed.summary.running,
    cancelRequested: parsed.summary.cancel_requested,
    succeeded: parsed.summary.succeeded,
    partial: parsed.summary.partial,
    failed: parsed.summary.failed,
    cancelled: parsed.summary.cancelled,
    interrupted: parsed.summary.interrupted,
    rejected: parsed.summary.rejected,
    uncertain: parsed.summary.uncertain,
  }
  return {
    asOf: parsed.as_of,
    consoleGeneration: parsed.console_generation,
    ...(parsed.global_active !== undefined
      ? { globalActive: parsed.global_active }
      : {}),
    items: parsed.items.map(mapAdminOperationHeader),
    page: parsed.page,
    pageSize: parsed.page_size,
    total: parsed.total,
    summary,
  }
}

export function parseAdminOperationDetailResponse(
  raw: unknown,
): AdminOperationDetailResult {
  const parsed = adminOperationDetailResponseWireSchema.parse(raw)
  const events: AdminOperationEvent[] = parsed.events.map((ev) => {
    const safeMeta = sanitizeOperationRecord(ev.meta)
    return {
      seqId: ev.seq_id,
      operationId: ev.operation_id.trim(),
      eventType: ev.event_type.trim(),
      level: ev.level.trim(),
      message: sanitizeOperationText(ev.message),
      ...(safeMeta !== undefined ? { meta: safeMeta } : {}),
      createdAtMs: ev.created_at_ms,
    }
  })
  return {
    operation: mapAdminOperationHeader(parsed.operation),
    events,
  }
}

export function parseAdminOperationItemsResponse(
  raw: unknown,
): AdminOperationItemsResult {
  const parsed = adminOperationItemsResponseWireSchema.parse(raw)
  const items: AdminOperationItem[] = parsed.items.map((item) => {
    const safeId = item.target_id.trim()
    const cleanLabel = sanitizeOperationText(item.target_label)
    const safeError = sanitizeOperationText(item.error_message)
    const safeResult = sanitizeOperationRecord(item.result)
    return {
      seqId: item.seq_id,
      operationId: item.operation_id.trim(),
      targetIndex: item.target_index,
      targetType: item.target_type.trim(),
      targetId: safeId,
      targetLabel:
        cleanLabel && cleanLabel !== '[REDACTED]' ? cleanLabel : safeId,
      status: item.status as AdminOperationItemStatus,
      attemptCount: item.attempt_count,
      ...(item.reason_code ? { reasonCode: item.reason_code.trim() } : {}),
      ...(safeError ? { errorMessage: safeError } : {}),
      ...(safeResult !== undefined ? { result: safeResult } : {}),
      ...(item.started_at_ms !== undefined && item.started_at_ms > 0
        ? { startedAtMs: item.started_at_ms }
        : {}),
      updatedAtMs: item.updated_at_ms,
      ...(item.finished_at_ms !== undefined && item.finished_at_ms > 0
        ? { finishedAtMs: item.finished_at_ms }
        : {}),
    }
  })

  return {
    operationId: parsed.operation_id.trim(),
    revision: parsed.revision,
    counts: mapAdminOperationCounts(parsed.counts),
    items,
    total: parsed.total,
    page: parsed.page,
    pageSize: parsed.page_size,
  }
}

export function parseAdminOperationCancelResponse(
  raw: unknown,
): AdminOperationCancelResult {
  const parsed = adminOperationCancelResponseWireSchema.parse(raw)
  return {
    operation: mapAdminOperationHeader(parsed.operation),
  }
}

// ---------------------------------------------------------------------------
// C04 调用日志与历史请求链路响应解析与强脱敏（/api/calls* · A17）
// ---------------------------------------------------------------------------

const CALL_FINAL_STATUS_VALUES = [
  'succeeded',
  'partial',
  'pending_verification',
  'rate_limited',
  'failed',
  'cancelled',
  'unknown',
] as const

const CALL_IDEMPOTENCY_OUTCOME_VALUES = [
  'none',
  'created',
  'replayed',
  'conflict',
  'in_progress',
  'pending_verification',
] as const

const CALL_TASK_CORRELATION_STATUS_VALUES = [
  'none',
  'linked',
  'not_found',
  'conflict_rejected',
] as const

const callFinalStatusWireSchema: z.ZodType<WireCallFinalStatus> = z.enum(
  CALL_FINAL_STATUS_VALUES,
)
const callIdempotencyOutcomeWireSchema: z.ZodType<WireCallIdempotencyOutcome> =
  z.enum(CALL_IDEMPOTENCY_OUTCOME_VALUES)

const callCaptureHealthWireSchema: z.ZodType<WireCallCaptureHealth> = z
  .object({
    enqueued: nonNegIntSchema,
    flushed: nonNegIntSchema,
    dropped_full: nonNegIntSchema,
    dropped_write_failed: nonNegIntSchema,
    dropped_paused: nonNegIntSchema,
    queue_depth: nonNegIntSchema,
    queue_capacity: nonNegIntSchema,
    degraded: z.boolean(),
    first_degraded_at_ms: nonNegIntSchema.optional(),
    last_degraded_at_ms: nonNegIntSchema.optional(),
  })
  .strict()

const callRecordSummaryWireSchema: z.ZodType<WireCallRecordSummary> = z
  .object({
    seq_id: nonNegIntSchema,
    call_id: z.string(),
    instance_generation: nonNegIntSchema,
    request_id: z.string(),
    trace_id: z.string(),
    endpoint: z.string(),
    method: z.string(),
    operation: z.string(),
    caller_kind: z.enum(['api_key', 'anonymous']),
    api_key_id: z.string(),
    api_key_name: z.string(),
    channel_id: z.string(),
    line_id: z.string(),
    model: z.string(),
    account_id: z.string(),
    account_label: z.string(),
    task_id: z.string(),
    idempotency_outcome: callIdempotencyOutcomeWireSchema,
    http_status: nonNegIntSchema,
    final_status: callFinalStatusWireSchema,
    task_final_status: z.string().optional(),
    error_code: z.string(),
    error_stage: z.string(),
    summary: z.string(),
    started_at_ms: nonNegIntSchema,
    ended_at_ms: nonNegIntSchema,
    duration_ms: nonNegIntSchema,
    requested_count: nonNegIntSchema,
    succeeded_count: nonNegIntSchema,
    outbound_attempts: nonNegIntSchema,
    has_images: z.boolean(),
    stages_truncated: z.boolean(),
    snapshot_truncated: z.boolean(),
  })
  .strict()

const callRecordsSummaryWireSchema: z.ZodType<WireCallRecordsSummary> = z
  .object({
    total: nonNegIntSchema,
    succeeded: nonNegIntSchema,
    partial: nonNegIntSchema,
    pending_verification: nonNegIntSchema,
    rate_limited: nonNegIntSchema,
    failed: nonNegIntSchema,
    cancelled: nonNegIntSchema,
    unknown: nonNegIntSchema,
  })
  .strict()

const callRecordsListResponseWireSchema: z.ZodType<WireCallRecordsListResponse> =
  z
    .object({
      items: z.array(callRecordSummaryWireSchema),
      total: nonNegIntSchema,
      page: posIntSchema,
      page_size: posIntSchema,
      summary: callRecordsSummaryWireSchema,
      capture_health: callCaptureHealthWireSchema,
      console_generation: nonNegIntSchema,
      as_of: nonNegIntSchema,
    })
    .strict()

const callNullableNonNegIntSchema = nonNegIntSchema.nullable().optional()

const callTraceStageSpanWireSchema: z.ZodType<WireCallTraceStageSpan> = z
  .object({
    stage: z.string(),
    status: z.string(),
    start_offset_ms: callNullableNonNegIntSchema,
    end_offset_ms: callNullableNonNegIntSchema,
    duration_ms: callNullableNonNegIntSchema,
    reason: z.string().optional(),
    incomplete: z.boolean().optional(),
    in_progress: z.boolean().optional(),
  })
  .strict()

const callTraceSubEventWireSchema: z.ZodType<WireCallTraceSubEvent> = z
  .object({
    parent_stage: z.string(),
    sub_stage: z.string(),
    status: z.string(),
    count: posIntSchema,
    start_offset_ms: callNullableNonNegIntSchema,
    end_offset_ms: callNullableNonNegIntSchema,
    duration_ms: callNullableNonNegIntSchema,
    first_duration_ms: callNullableNonNegIntSchema,
    last_duration_ms: callNullableNonNegIntSchema,
    reason: z.string().optional(),
  })
  .strict()

const callRequestSnapshotWireSchema: z.ZodType<WireCallRequestSnapshot> = z
  .object({
    headers: z.record(z.string(), z.string()),
    client_category: z.string(),
    idempotency_key_present: z.boolean(),
    params: z
      .object({
        model: z.string().optional(),
        operation: z.string().optional(),
        size: z.string().optional(),
        quality: z.string().optional(),
        response_format: z.string().optional(),
        n: nonNegIntSchema.optional(),
        input_image_count: nonNegIntSchema.optional(),
        has_mask: z.boolean().optional(),
      })
      .strict(),
  })
  .strict()

const callResponseSnapshotWireSchema: z.ZodType<WireCallResponseSnapshot> = z
  .object({
    http_status: nonNegIntSchema,
    headers: z.record(z.string(), z.string()),
    error_code: z.string().optional(),
    error_type: z.string().optional(),
    error_message: z.string().optional(),
  })
  .strict()

const callTraceSnapshotWireSchema: z.ZodType<WireCallTraceSnapshot> = z
  .object({
    spans: z.array(callTraceStageSpanWireSchema),
    sub_events: z.array(callTraceSubEventWireSchema),
    stages_truncated: z.boolean(),
  })
  .strict()

const callLinkedTaskImageWireSchema: z.ZodType<WireCallLinkedTaskImage> = z
  .object({
    rel: z.string(),
    url: z.string(),
    thumbnail_url: z.string(),
    width: nonNegIntSchema.optional(),
    height: nonNegIntSchema.optional(),
    size_bytes: nonNegIntSchema.optional(),
    mime_type: z.string().optional(),
    replica_status: z.string().optional(),
    local_available: z.boolean().optional(),
    remote_synced: z.boolean().optional(),
  })
  .strict()

const callLinkedTaskRecoveryEventWireSchema: z.ZodType<WireCallLinkedTaskRecoveryEvent> =
  z
    .object({
      ts: z.string(),
      source: z.string(),
      outcome: z.string(),
      detail: z.string().optional(),
    })
    .strict()

const callLinkedTaskSummaryWireSchema: z.ZodType<WireCallLinkedTaskSummary> = z
  .object({
    task_id: z.string(),
    status: z.string(),
    channel_id: z.string(),
    line_id: z.string(),
    operation: z.string(),
    model: z.string(),
    execution_duration_ms: callNullableNonNegIntSchema,
    requested_count: nonNegIntSchema,
    succeeded_count: nonNegIntSchema,
    created_at: z.string().optional(),
    finished_at: z.string().optional(),
    error_code: z.string().optional(),
    error_message: z.string().optional(),
    recovery_source: z.string().optional(),
    settlement_status: z.string().optional(),
    pending_verification: z.boolean(),
    images: z.array(callLinkedTaskImageWireSchema),
    recovery_events: z.array(callLinkedTaskRecoveryEventWireSchema),
  })
  .strict()

const callRecordDetailResponseWireSchema: z.ZodType<WireCallRecordDetailResponse> =
  z
    .object({
      call: callRecordSummaryWireSchema,
      request: callRequestSnapshotWireSchema,
      response: callResponseSnapshotWireSchema,
      trace: callTraceSnapshotWireSchema,
      meta: z
        .object({
          proxy_source: z.string().optional(),
          source: z.string(),
          snapshot_truncated: z.boolean(),
          stages_truncated: z.boolean(),
        })
        .strict(),
      task_correlation_status: z.enum(CALL_TASK_CORRELATION_STATUS_VALUES),
      related_call_ids: z.array(z.string()),
      task: callLinkedTaskSummaryWireSchema.nullable().optional(),
    })
    .strict()

const callRecordsDeleteResponseWireSchema: z.ZodType<WireCallRecordsDeleteResponse> =
  z
    .object({
      removed: nonNegIntSchema,
      scope: z.string(),
      untouched_domains: z.array(z.string()),
    })
    .strict()

function stripCallControlChars(raw: string, replacement: string): string {
  let out = ''
  for (let i = 0; i < raw.length; i += 1) {
    const code = raw.charCodeAt(i)
    if (code <= 0x1f || code === 0x7f) {
      out += replacement
    } else {
      out += raw[i]
    }
  }
  return out
}

const CALL_DATA_IMAGE_URI_RE =
  /data:image\/[a-z0-9.+-]+;base64,[A-Za-z0-9+/=\s]{8,}/gi
// 覆盖 `/` 开头、Base64URL 与 `key=<base64>` 紧邻 `=` 后的长编码串（lookbehind 不排斥 `=`，lookahead 防截断尾部字符）
const CALL_LONG_BASE64_RE =
  /(?<![A-Za-z0-9+/_-])[A-Za-z0-9+/_-]{64,}={0,2}(?![A-Za-z0-9+/_=-])/g
const CALL_SIGNED_URL_RE =
  /https?:\/\/[^\s"'<>]*\?(?:[^\s"'<>]*?(?:x-amz-signature|x-amz-credential|x-amz-security-token|signature|sig|token|access_token|auth|key|se|sp|st|expires)=[^\s"'<>]+)/gi
const CALL_PROMPT_KEYVAL_RE =
  /(?:["']?prompt["']?\s*[:=]\s*)(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\r\n,;&}\]]+)/gi
const CALL_COOKIE_TEXT_RE =
  /\b(?:set-cookie|cookie)\s*[:=]\s*[^\r\n;]+(?:;\s*[A-Za-z0-9_.-]+\s*=\s*[^\r\n;\s]+)*/gi
const CALL_AUTH_TEXT_RE =
  /(?:\b(?:authorization|proxy-authorization|x-api-key)\s*[:=]\s*(?:bearer\s+|basic\s+)?(?:["'][^"'\s,;<>]+["']|[^\s,;'"<>]+)|["']?\b(?:(?:access|refresh|session|id|csrf|auth|resolution)_)?token["']?\s*[:=]\s*(?:["'][^"'\s,;<>]+["']|[^\s,;'"<>]+))/gi
/** C04 诊断 Header 严格白名单（彻底拦截 idempotency-key 与一切未知自定义头） */
const CALL_ALLOWED_DIAGNOSTIC_HEADER_KEYS: ReadonlySet<string> = new Set([
  'content-type',
  'accept',
  'content-length',
  'retry-after',
  'x-request-id',
  'x-trace-id',
])

/**
 * C04 诊断文本强脱敏：
 * 剥离控制字符、内嵌凭据（Cookie/Authorization/JWT/代理口令/token）、提示词片段、签名 URL 与图片 Base64 正文。
 */
export function sanitizeCallDiagnosticText(
  raw: string | undefined | null,
  maxLength = 512,
): string {
  if (!raw) return ''
  let text = stripCallControlChars(raw, ' ').trim()
  if (!text) return ''
  text = text.replace(CALL_DATA_IMAGE_URI_RE, '[IMAGE_DATA_REDACTED]')
  text = text.replace(CALL_SIGNED_URL_RE, '[SIGNED_URL_REDACTED]')
  text = text.replace(CALL_PROMPT_KEYVAL_RE, 'prompt=[REDACTED]')
  text = text.replace(CALL_COOKIE_TEXT_RE, '[COOKIE_REDACTED]')
  text = text.replace(CALL_AUTH_TEXT_RE, '[AUTH_REDACTED]')
  text = maskEmbeddedCredentials(text)
  if (looksLikeCredentialString(text)) {
    return '[REDACTED]'
  }
  text = text.replace(CALL_LONG_BASE64_RE, '[BASE64_REDACTED]')
  if (text.length > maxLength) {
    return `${text.slice(0, maxLength)}…`
  }
  return text
}

/**
 * C04 诊断 Header 严格白名单清洗：
 * 仅保留 6 项无害诊断头（content-type / accept / content-length / retry-after / x-request-id / x-trace-id），
 * 彻底丢弃 idempotency-key、敏感头及任意未知自定义头，并对保留值执行诊断文本脱敏。
 */
export function sanitizeCallDiagnosticHeaders(
  headers: Record<string, string>,
): Record<string, string> {
  const out: Record<string, string> = {}
  const entries = Object.entries(headers)
  for (const [rawKey, rawValue] of entries) {
    const key = stripCallControlChars(rawKey, '').trim()
    if (!key) continue
    const normalizedKey = key.toLowerCase()
    if (OPERATION_PROTOTYPE_POLLUTION_KEYS.has(normalizedKey)) continue
    if (!CALL_ALLOWED_DIAGNOSTIC_HEADER_KEYS.has(normalizedKey)) continue
    let preparedValue = rawValue
    if (normalizedKey === 'content-type') {
      // 先剥离 multipart boundary 再执行诊断文本脱敏，避免 boundary 触发误伤整条 Content-Type
      preparedValue = preparedValue.replace(/;\s*boundary=[^;\s]+/i, '').trim()
    }
    const val = sanitizeCallDiagnosticText(preparedValue, 256)
    if (!val) continue
    out[normalizedKey] = val
  }
  return out
}

function sanitizeCallSafeIdentifier(raw: string | undefined | null): string {
  if (!raw) return ''
  const clean = stripCallControlChars(raw, '').trim()
  if (!clean) return ''
  if (looksLikeCredentialString(clean) || containsEmbeddedCredential(clean)) {
    return '[REDACTED]'
  }
  return clean.length > 128 ? `${clean.slice(0, 128)}…` : clean
}

function mapCallRecordSummary(raw: WireCallRecordSummary): CallRecordSummary {
  const safeApiKeyName = sanitizeCallDiagnosticText(raw.api_key_name, 128)
  const safeAccountLabel = sanitizeCallDiagnosticText(raw.account_label, 128)
  return {
    seqId: raw.seq_id,
    callId: sanitizeCallSafeIdentifier(raw.call_id),
    instanceGeneration: raw.instance_generation,
    requestId: sanitizeCallSafeIdentifier(raw.request_id),
    traceId: sanitizeCallSafeIdentifier(raw.trace_id),
    endpoint: sanitizeCallDiagnosticText(raw.endpoint, 128),
    method: sanitizeCallSafeIdentifier(raw.method),
    operation: sanitizeCallSafeIdentifier(raw.operation),
    callerKind: raw.caller_kind as CallCallerKind,
    apiKeyId: sanitizeCallSafeIdentifier(raw.api_key_id),
    apiKeyName: safeApiKeyName,
    channelId: sanitizeCallSafeIdentifier(raw.channel_id),
    lineId: sanitizeCallSafeIdentifier(raw.line_id),
    model: sanitizeCallDiagnosticText(raw.model, 128),
    accountId: sanitizeCallSafeIdentifier(raw.account_id),
    accountLabel: safeAccountLabel,
    taskId: sanitizeCallSafeIdentifier(raw.task_id),
    idempotencyOutcome: raw.idempotency_outcome as CallIdempotencyOutcome,
    httpStatus: raw.http_status,
    finalStatus: raw.final_status as CallFinalStatus,
    ...(raw.task_final_status
      ? { taskFinalStatus: sanitizeCallSafeIdentifier(raw.task_final_status) }
      : {}),
    errorCode: sanitizeCallSafeIdentifier(raw.error_code),
    errorStage: sanitizeCallSafeIdentifier(raw.error_stage),
    summary: sanitizeCallDiagnosticText(raw.summary, 256),
    startedAtMs: raw.started_at_ms,
    endedAtMs: raw.ended_at_ms,
    durationMs: raw.duration_ms,
    requestedCount: raw.requested_count,
    succeededCount: raw.succeeded_count,
    outboundAttempts: raw.outbound_attempts,
    hasImages: raw.has_images,
    stagesTruncated: raw.stages_truncated,
    snapshotTruncated: raw.snapshot_truncated,
  }
}

function mapCallCaptureHealth(raw: WireCallCaptureHealth): CallCaptureHealth {
  return {
    enqueued: raw.enqueued,
    flushed: raw.flushed,
    droppedFull: raw.dropped_full,
    droppedWriteFailed: raw.dropped_write_failed,
    droppedPaused: raw.dropped_paused,
    queueDepth: raw.queue_depth,
    queueCapacity: raw.queue_capacity,
    degraded: raw.degraded,
    ...(raw.first_degraded_at_ms !== undefined && raw.first_degraded_at_ms > 0
      ? { firstDegradedAtMs: raw.first_degraded_at_ms }
      : {}),
    ...(raw.last_degraded_at_ms !== undefined && raw.last_degraded_at_ms > 0
      ? { lastDegradedAtMs: raw.last_degraded_at_ms }
      : {}),
  }
}

function mapCallLinkedTaskSummary(
  raw: WireCallLinkedTaskSummary,
): CallLinkedTaskSummary {
  const images: CallLinkedTaskImage[] = raw.images.map((img) => {
    const cleanRel = stripCallControlChars(img.rel, '').trim()
    const safeRel =
      cleanRel && !cleanRel.includes('..') && !cleanRel.includes('\\')
        ? cleanRel
        : ''
    // 严格通过同源私有媒体白名单校验，杜绝签名外链或凭据参数落入前端状态
    const safeUrl = composePrivateMediaUrl(img.url)
    const safeThumbUrl = composePrivateMediaUrl(img.thumbnail_url)
    return {
      rel: safeRel,
      url: safeUrl,
      thumbnailUrl: safeThumbUrl,
      ...(img.width !== undefined ? { width: img.width } : {}),
      ...(img.height !== undefined ? { height: img.height } : {}),
      ...(img.size_bytes !== undefined ? { sizeBytes: img.size_bytes } : {}),
      ...(img.mime_type
        ? { mimeType: sanitizeCallDiagnosticText(img.mime_type, 64) }
        : {}),
      ...(img.replica_status
        ? { replicaStatus: sanitizeCallSafeIdentifier(img.replica_status) }
        : {}),
      ...(img.local_available !== undefined
        ? { localAvailable: img.local_available }
        : {}),
      ...(img.remote_synced !== undefined
        ? { remoteSynced: img.remote_synced }
        : {}),
    }
  })

  const recoveryEvents: CallLinkedTaskRecoveryEvent[] = raw.recovery_events.map(
    (ev) => ({
      ts: sanitizeCallDiagnosticText(ev.ts, 64),
      source: sanitizeCallDiagnosticText(ev.source, 64),
      outcome: sanitizeCallDiagnosticText(ev.outcome, 64),
      ...(ev.detail
        ? { detail: sanitizeCallDiagnosticText(ev.detail, 256) }
        : {}),
    }),
  )

  return {
    taskId: sanitizeCallSafeIdentifier(raw.task_id),
    status: sanitizeCallSafeIdentifier(raw.status),
    channelId: sanitizeCallSafeIdentifier(raw.channel_id),
    lineId: sanitizeCallSafeIdentifier(raw.line_id),
    operation: sanitizeCallSafeIdentifier(raw.operation),
    model: sanitizeCallDiagnosticText(raw.model, 128),
    executionDurationMs: raw.execution_duration_ms ?? null,
    requestedCount: raw.requested_count,
    succeededCount: raw.succeeded_count,
    ...(raw.created_at
      ? { createdAt: sanitizeCallDiagnosticText(raw.created_at, 64) }
      : {}),
    ...(raw.finished_at
      ? { finishedAt: sanitizeCallDiagnosticText(raw.finished_at, 64) }
      : {}),
    ...(raw.error_code
      ? { errorCode: sanitizeCallSafeIdentifier(raw.error_code) }
      : {}),
    ...(raw.error_message
      ? { errorMessage: sanitizeCallDiagnosticText(raw.error_message, 320) }
      : {}),
    ...(raw.recovery_source
      ? { recoverySource: sanitizeCallDiagnosticText(raw.recovery_source, 64) }
      : {}),
    ...(raw.settlement_status
      ? {
          settlementStatus: sanitizeCallSafeIdentifier(raw.settlement_status),
        }
      : {}),
    pendingVerification: raw.pending_verification,
    images,
    recoveryEvents,
  }
}

export function parseCallRecordsListResponse(
  raw: unknown,
): CallRecordsListResult {
  const parsed = callRecordsListResponseWireSchema.parse(raw)
  const summary: CallRecordsSummary = {
    total: parsed.summary.total,
    succeeded: parsed.summary.succeeded,
    partial: parsed.summary.partial,
    pendingVerification: parsed.summary.pending_verification,
    rateLimited: parsed.summary.rate_limited,
    failed: parsed.summary.failed,
    cancelled: parsed.summary.cancelled,
    unknown: parsed.summary.unknown,
  }
  return {
    items: parsed.items.map(mapCallRecordSummary),
    total: parsed.total,
    page: parsed.page,
    pageSize: parsed.page_size,
    summary,
    captureHealth: mapCallCaptureHealth(parsed.capture_health),
    consoleGeneration: parsed.console_generation,
    asOf: parsed.as_of,
  }
}

export function parseCallRecordDetailResponse(raw: unknown): CallRecordDetail {
  const parsed = callRecordDetailResponseWireSchema.parse(raw)
  const requestParams: CallRequestParamsSnapshot = {
    ...(parsed.request.params.model
      ? { model: sanitizeCallDiagnosticText(parsed.request.params.model, 128) }
      : {}),
    ...(parsed.request.params.operation
      ? {
          operation: sanitizeCallSafeIdentifier(
            parsed.request.params.operation,
          ),
        }
      : {}),
    ...(parsed.request.params.size
      ? { size: sanitizeCallSafeIdentifier(parsed.request.params.size) }
      : {}),
    ...(parsed.request.params.quality
      ? { quality: sanitizeCallSafeIdentifier(parsed.request.params.quality) }
      : {}),
    ...(parsed.request.params.response_format
      ? {
          responseFormat: sanitizeCallSafeIdentifier(
            parsed.request.params.response_format,
          ),
        }
      : {}),
    ...(parsed.request.params.n !== undefined
      ? { n: parsed.request.params.n }
      : {}),
    ...(parsed.request.params.input_image_count !== undefined
      ? { inputImageCount: parsed.request.params.input_image_count }
      : {}),
    ...(parsed.request.params.has_mask !== undefined
      ? { hasMask: parsed.request.params.has_mask }
      : {}),
  }

  const request: CallRequestSnapshot = {
    headers: sanitizeCallDiagnosticHeaders(parsed.request.headers),
    clientCategory: sanitizeCallDiagnosticText(
      parsed.request.client_category,
      64,
    ),
    idempotencyKeyPresent: parsed.request.idempotency_key_present,
    params: requestParams,
  }

  const response: CallResponseSnapshot = {
    httpStatus: parsed.response.http_status,
    headers: sanitizeCallDiagnosticHeaders(parsed.response.headers),
    ...(parsed.response.error_code
      ? { errorCode: sanitizeCallSafeIdentifier(parsed.response.error_code) }
      : {}),
    ...(parsed.response.error_type
      ? { errorType: sanitizeCallSafeIdentifier(parsed.response.error_type) }
      : {}),
    ...(parsed.response.error_message
      ? {
          errorMessage: sanitizeCallDiagnosticText(
            parsed.response.error_message,
            320,
          ),
        }
      : {}),
  }

  const spans: CallTraceStageSpan[] = parsed.trace.spans.map((span) => ({
    stage: sanitizeCallSafeIdentifier(span.stage),
    status: sanitizeCallSafeIdentifier(span.status),
    startOffsetMs: span.start_offset_ms ?? null,
    endOffsetMs: span.end_offset_ms ?? null,
    durationMs: span.duration_ms ?? null,
    ...(span.reason
      ? { reason: sanitizeCallDiagnosticText(span.reason, 200) }
      : {}),
    incomplete: Boolean(span.incomplete),
    inProgress: Boolean(span.in_progress),
  }))

  const subEvents: CallTraceSubEvent[] = parsed.trace.sub_events.map((ev) => ({
    parentStage: sanitizeCallSafeIdentifier(ev.parent_stage),
    subStage: sanitizeCallSafeIdentifier(ev.sub_stage),
    status: sanitizeCallSafeIdentifier(ev.status),
    count: ev.count,
    startOffsetMs: ev.start_offset_ms ?? null,
    endOffsetMs: ev.end_offset_ms ?? null,
    durationMs: ev.duration_ms ?? null,
    firstDurationMs: ev.first_duration_ms ?? null,
    lastDurationMs: ev.last_duration_ms ?? null,
    ...(ev.reason
      ? { reason: sanitizeCallDiagnosticText(ev.reason, 200) }
      : {}),
  }))

  const trace: CallTraceSnapshot = {
    spans,
    subEvents,
    stagesTruncated: parsed.trace.stages_truncated,
  }

  const correlationStatus =
    parsed.task_correlation_status as CallTaskCorrelationStatus
  // 关联冲突时 fail-closed 强制置空任务与产物，杜绝疑似结果进入 UI 状态
  const safeTask =
    correlationStatus === 'linked' && parsed.task
      ? mapCallLinkedTaskSummary(parsed.task)
      : null

  const relatedCallIds = parsed.related_call_ids
    .map((id) => sanitizeCallSafeIdentifier(id))
    .filter((id) => id.length > 0 && id !== '[REDACTED]')

  return {
    call: mapCallRecordSummary(parsed.call),
    request,
    response,
    trace,
    meta: {
      ...(parsed.meta.proxy_source
        ? {
            proxySource: sanitizeCallDiagnosticText(
              parsed.meta.proxy_source,
              128,
            ),
          }
        : {}),
      source: sanitizeCallSafeIdentifier(parsed.meta.source),
      snapshotTruncated: parsed.meta.snapshot_truncated,
      stagesTruncated: parsed.meta.stages_truncated,
    },
    taskCorrelationStatus: correlationStatus,
    relatedCallIds,
    task: safeTask,
  }
}

export function parseCallRecordsDeleteResponse(
  raw: unknown,
): CallRecordsDeleteResult {
  const parsed = callRecordsDeleteResponseWireSchema.parse(raw)
  return {
    removed: parsed.removed,
    scope: sanitizeCallDiagnosticText(parsed.scope, 64),
    untouchedDomains: parsed.untouched_domains
      .map((item) => sanitizeCallDiagnosticText(item, 64))
      .filter(Boolean),
  }
}

// ---------------------------------------------------------------------------
// 15. C06 系统设置（基础 / 三渠道 / 图片错误）与独立全局访问控制解析
// ---------------------------------------------------------------------------

export const DEFAULT_C06_IMAGE_ERROR_MESSAGES: Readonly<ImageErrorMessagesMap> =
  {
    fallback: '图片生成请求失败，请稍后重试。',
    quota: '图片账号额度已用完，请稍后再试或联系管理员。',
    no_account:
      '当前图片账号暂不可用，可能是账号池、并发或上游波动，请稍后重试。',
    local_busy: '当前没有可用的图片账号或账号并发已满，请稍后重试。',
    unsupported_model: '当前模型不支持图片生成，请检查 model 参数。',
    poll_timeout:
      '图片任务暂未返回结果，可能仍在排队或上游处理较慢，请重试。',
    stream_interrupted:
      '图片生成连接中断，可能是上游服务繁忙或网络波动，请重试。',
    connection_failed: '连接上游图片服务失败，可能是网络或代理波动，请重试。',
    connection_timeout: '连接上游图片服务超时，请稍后重试。',
    token_invalid: '图片生成账号状态异常，请稍后重试。',
    text_reply: '上游返回了文本说明，未生成图片。请调整提示词或重试。',
  }

const SETTINGS_LOG_LEVEL_SET: ReadonlySet<string> = new Set([
  'debug',
  'info',
  'warning',
  'error',
])

const IMAGE_ERROR_MESSAGE_KEYS: readonly ImageErrorMessageKey[] = [
  'fallback',
  'quota',
  'no_account',
  'local_busy',
  'unsupported_model',
  'poll_timeout',
  'stream_interrupted',
  'connection_failed',
  'connection_timeout',
  'token_invalid',
  'text_reply',
]

function asPlainRecord(value: unknown): Record<string, unknown> | null {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    return null
  }
  return value as Record<string, unknown>
}

function readSettingsInt(
  value: unknown,
  fallback: number,
  min: number,
  max?: number,
): number {
  if (typeof value === 'boolean' || value === null || value === undefined) {
    return fallback
  }
  const num =
    typeof value === 'number'
      ? value
      : typeof value === 'string' && value.trim() !== ''
        ? Number(value.trim())
        : Number.NaN
  if (!Number.isFinite(num)) return fallback
  let next = Math.trunc(num)
  if (next < min) next = min
  if (typeof max === 'number' && next > max) next = max
  return next
}

function readSettingsNumber(
  value: unknown,
  fallback: number,
  min: number,
  max?: number,
): number {
  if (typeof value === 'boolean' || value === null || value === undefined) {
    return fallback
  }
  const num =
    typeof value === 'number'
      ? value
      : typeof value === 'string' && value.trim() !== ''
        ? Number(value.trim())
        : Number.NaN
  if (!Number.isFinite(num)) return fallback
  let next = num
  if (next < min) next = min
  if (typeof max === 'number' && next > max) next = max
  return next
}

function readSettingsBool(value: unknown, fallback: boolean): boolean {
  if (typeof value === 'boolean') return value
  return fallback
}

function readSettingsTriBool(value: unknown): boolean | null {
  if (value === true) return true
  if (value === false) return false
  return null
}

function readSettingsString(value: unknown, fallback = ''): string {
  if (typeof value !== 'string') return fallback
  const trimmed = value.trim()
  return trimmed || fallback
}

function readRawString(value: unknown): string {
  return typeof value === 'string' ? value : ''
}

function readStringArray(value: unknown): string[] {
  if (!Array.isArray(value)) return []
  const out: string[] = []
  for (const item of value) {
    if (typeof item === 'string') {
      out.push(item)
    }
  }
  return out
}

function readLogLevels(value: unknown): SettingsLogLevel[] {
  if (!Array.isArray(value)) return ['info', 'warning', 'error']
  const out: SettingsLogLevel[] = []
  const seen = new Set<string>()
  for (const item of value) {
    if (typeof item !== 'string') continue
    const lower = item.trim().toLowerCase()
    if (SETTINGS_LOG_LEVEL_SET.has(lower) && !seen.has(lower)) {
      seen.add(lower)
      out.push(lower as SettingsLogLevel)
    }
  }
  return out
}

function readSensitiveWords(value: unknown): string[] {
  if (!Array.isArray(value)) return []
  const out: string[] = []
  for (const item of value) {
    if (typeof item !== 'string') continue
    const trimmed = item.trim()
    if (trimmed) out.push(trimmed)
  }
  return out
}

function projectSystemSettingsConfig(
  rawConfig: Record<string, unknown>,
  generation: number | null,
): SystemSettingsSnapshot {
  const basicObj = asPlainRecord(rawConfig.basic)
  const channelsObj = asPlainRecord(rawConfig.channels)
  const chatgptCh = asPlainRecord(channelsObj?.chatgpt)
  const vivifyCh = asPlainRecord(channelsObj?.vivify)
  const iglyCh = asPlainRecord(channelsObj?.igly)
  const imgStorageObj = asPlainRecord(rawConfig.image_storage)
  const ipAccessObj = asPlainRecord(rawConfig.ip_access)
  const errMsgsObj = asPlainRecord(rawConfig.image_error_messages)

  const baseUrlRaw =
    typeof rawConfig.base_url === 'string'
      ? rawConfig.base_url
      : typeof basicObj?.base_url === 'string'
        ? basicObj.base_url
        : ''
  const baseUrl = stripUrlUserInfoForDisplay(baseUrlRaw).replace(/\/+$/, '')

  const rawUpscaleEngine =
    typeof rawConfig.image_upscale_engine === 'string'
      ? rawConfig.image_upscale_engine.trim().toLowerCase()
      : ''
  const imageUpscaleEngine: ImageUpscaleEngine =
    rawUpscaleEngine === 'pillow_lanczos' ? 'pillow_lanczos' : 'sharp_lanczos3'

  const chatgptProbeRaw =
    chatgptCh && chatgptCh.probe_interval_minutes !== undefined
      ? chatgptCh.probe_interval_minutes
      : rawConfig.refresh_account_interval_minute
  const chatgptProbeInterval = readSettingsInt(chatgptProbeRaw, 5, 1)

  const chatgptSettings: ChatGPTChannelSettings = {
    autoRemoveInvalid: readSettingsTriBool(chatgptCh?.auto_remove_invalid),
    autoRemoveExhausted: readSettingsTriBool(chatgptCh?.auto_remove_exhausted),
    probeIntervalMinutes: chatgptProbeInterval,
  }

  // Vivify 读取优先 channels.vivify.*，缺省时兼容读取服务端投影的 vivify_* 字段
  const vivifySettings: ManagedChannelSettings = {
    enabled: readSettingsBool(
      vivifyCh?.enabled !== undefined
        ? vivifyCh.enabled
        : rawConfig.vivify_enabled,
      false,
    ),
    genTimeoutSec: readSettingsInt(
      vivifyCh?.gen_timeout_sec !== undefined
        ? vivifyCh.gen_timeout_sec
        : rawConfig.vivify_gen_timeout_sec,
      180,
      1,
    ),
    pollIntervalSec: readSettingsInt(
      vivifyCh?.poll_interval_sec !== undefined
        ? vivifyCh.poll_interval_sec
        : rawConfig.vivify_poll_interval_sec,
      2,
      1,
    ),
    retryMaxAttempts: readSettingsInt(
      vivifyCh?.retry_max_attempts !== undefined
        ? vivifyCh.retry_max_attempts
        : rawConfig.vivify_retry_max_attempts,
      3,
      1,
    ),
    defaultModel: readSettingsString(
      vivifyCh?.default_model !== undefined
        ? vivifyCh.default_model
        : rawConfig.vivify_default_model,
      'vivify-gpt-image-2',
    ),
    baseUrl: stripUrlUserInfoForDisplay(
      readSettingsString(
        vivifyCh?.base_url !== undefined
          ? vivifyCh.base_url
          : rawConfig.vivify_base_url,
        'https://vivify.video',
      ),
    ).replace(/\/+$/, ''),
    creditsTtlMinutes: readSettingsInt(
      vivifyCh?.credits_ttl_minutes !== undefined
        ? vivifyCh.credits_ttl_minutes
        : rawConfig.vivify_credits_ttl_minutes,
      30,
      1,
    ),
    autoRemoveInvalid: readSettingsTriBool(vivifyCh?.auto_remove_invalid),
    autoRemoveExhausted: readSettingsTriBool(vivifyCh?.auto_remove_exhausted),
    probeIntervalMinutes: readSettingsInt(
      vivifyCh?.probe_interval_minutes,
      30,
      1,
    ),
  }

  // igly 严格读取 channels.igly.*（无平铺旧键）
  const iglySettings: ManagedChannelSettings = {
    enabled: readSettingsBool(iglyCh?.enabled, false),
    genTimeoutSec: readSettingsInt(iglyCh?.gen_timeout_sec, 180, 1),
    pollIntervalSec: readSettingsInt(iglyCh?.poll_interval_sec, 2, 1),
    retryMaxAttempts: readSettingsInt(iglyCh?.retry_max_attempts, 3, 1),
    defaultModel: readSettingsString(
      iglyCh?.default_model,
      'igly-nano-banana-2',
    ),
    baseUrl: stripUrlUserInfoForDisplay(
      readSettingsString(iglyCh?.base_url, 'https://igly.ai'),
    ).replace(/\/+$/, ''),
    creditsTtlMinutes: readSettingsInt(iglyCh?.credits_ttl_minutes, 30, 1),
    autoRemoveInvalid: readSettingsTriBool(iglyCh?.auto_remove_invalid),
    autoRemoveExhausted: readSettingsTriBool(iglyCh?.auto_remove_exhausted),
    probeIntervalMinutes: readSettingsInt(
      iglyCh?.probe_interval_minutes,
      30,
      1,
    ),
  }

  const imageErrorMessages = {} as ImageErrorMessagesMap
  for (const key of IMAGE_ERROR_MESSAGE_KEYS) {
    const custom = errMsgsObj ? readRawString(errMsgsObj[key]).trim() : ''
    imageErrorMessages[key] = custom || DEFAULT_C06_IMAGE_ERROR_MESSAGES[key]
  }

  const rawStorageMode =
    typeof imgStorageObj?.mode === 'string'
      ? imgStorageObj.mode.trim().toLowerCase()
      : 'local'
  const imageStorageMode: ImageStorageMode =
    rawStorageMode === 'both' || rawStorageMode === 'webdav'
      ? rawStorageMode
      : 'local'

  const proxyDisplay = sanitizeDisplayProxy(
    typeof rawConfig.proxy === 'string' ? rawConfig.proxy : undefined,
  ) ?? ''
  const fallbackProxyDisplay = sanitizeDisplayProxy(
    typeof rawConfig.fallback_proxy === 'string'
      ? rawConfig.fallback_proxy
      : undefined,
  ) ?? ''

  return {
    generation,
    baseUrl,
    logRetentionDays: readSettingsInt(rawConfig.log_retention_days, 30, 1),
    imageAccountConcurrency: readSettingsInt(
      rawConfig.image_account_concurrency,
      3,
      1,
    ),
    imageUpscaleEnabled: readSettingsBool(
      rawConfig.image_upscale_enabled,
      false,
    ),
    imageUpscaleEngine,
    autoRemoveInvalidAccounts: readSettingsBool(
      rawConfig.auto_remove_invalid_accounts,
      false,
    ),
    autoRemoveRateLimitedAccounts: readSettingsBool(
      rawConfig.auto_remove_rate_limited_accounts,
      false,
    ),
    logLevels: readLogLevels(rawConfig.log_levels),
    globalSystemPrompt: readRawString(rawConfig.global_system_prompt).trim(),
    sensitiveWords: readSensitiveWords(rawConfig.sensitive_words),
    imageModelName: readSettingsString(
      rawConfig.image_model_name !== undefined
        ? rawConfig.image_model_name
        : chatgptCh?.image_model_name,
      'gpt-image-2.6',
    ),
    defaultUpstreamModelName: readSettingsString(
      rawConfig.default_upstream_model_name !== undefined
        ? rawConfig.default_upstream_model_name
        : chatgptCh?.default_upstream_model_name,
      'auto',
    ),
    imageCodexModel: readSettingsString(
      rawConfig.image_codex_model !== undefined
        ? rawConfig.image_codex_model
        : chatgptCh?.codex_model,
      'gpt-6-luna',
    ),
    imageCodexImageModel: readSettingsString(
      rawConfig.image_codex_image_model !== undefined
        ? rawConfig.image_codex_image_model
        : chatgptCh?.codex_image_model,
      'gpt-image-2.6',
    ),
    imageCodexTimeoutSecs: readSettingsInt(
      rawConfig.image_codex_timeout_secs !== undefined
        ? rawConfig.image_codex_timeout_secs
        : chatgptCh?.codex_timeout_secs,
      1200,
      30,
      3600,
    ),
    imageAccountDailyLimit: readSettingsInt(
      rawConfig.image_account_daily_limit !== undefined
        ? rawConfig.image_account_daily_limit
        : chatgptCh?.account_daily_limit,
      0,
      0,
    ),
    refreshAccountIntervalMinute: chatgptProbeInterval,
    imagePollInitialWaitSecs: readSettingsInt(
      rawConfig.image_poll_initial_wait_secs,
      10,
      0,
    ),
    imagePollIntervalSecs: readSettingsInt(
      rawConfig.image_poll_interval_secs,
      5,
      1,
    ),
    imagePollTimeoutSecs: readSettingsInt(
      rawConfig.image_poll_timeout_secs,
      300,
      1,
    ),
    imageStreamTimeoutSecs: readSettingsInt(
      rawConfig.image_stream_timeout_secs,
      300,
      1,
    ),
    imageTimeoutRetrySecs: readSettingsInt(
      rawConfig.image_timeout_retry_secs,
      30,
      1,
    ),
    imageSettleEnabled: readSettingsBool(rawConfig.image_settle_enabled, true),
    imageSettleSecs: readSettingsNumber(rawConfig.image_settle_secs, 5, 0.5),
    imageRemoveConversationAfterResult: readSettingsBool(
      rawConfig.image_remove_conversation_after_result,
      false,
    ),
    channels: {
      chatgpt: chatgptSettings,
      vivify: vivifySettings,
      igly: iglySettings,
    },
    imageErrorFriendlyEnabled: readSettingsBool(
      rawConfig.image_error_friendly_enabled,
      false,
    ),
    imageErrorMessages,
    summaries: {
      proxyDisplay,
      hasProxy: readSettingsBool(rawConfig.has_proxy, proxyDisplay.length > 0),
      fallbackProxyDisplay,
      hasFallbackProxy: readSettingsBool(
        rawConfig.has_fallback_proxy,
        fallbackProxyDisplay.length > 0,
      ),
      imageStorageMode,
      localRetentionDays: readSettingsInt(
        imgStorageObj?.local_retention_days !== undefined
          ? imgStorageObj.local_retention_days
          : rawConfig.image_retention_days,
        15,
        0,
      ),
      webdavRetentionDays: readSettingsInt(
        imgStorageObj?.webdav_retention_days,
        0,
        0,
      ),
      thumbnailRetentionDays: readSettingsInt(
        imgStorageObj?.thumbnail_retention_days,
        15,
        0,
      ),
      ipAllowCount: readStringArray(ipAccessObj?.allow).length,
      ipDenyCount: readStringArray(ipAccessObj?.deny).length,
      trustedProxiesCount: readStringArray(rawConfig.trusted_proxies).length,
    },
  }
}

const systemSettingsGetWireSchema = z.object({
  config: z.record(z.string(), z.unknown()),
  generation: z.unknown().optional(),
})

const systemSettingsUpdateWireSchema = z.object({
  config: z.record(z.string(), z.unknown()),
  generation: nonNegIntSchema,
  previous_generation: nonNegIntSchema,
  apply_mode: settingsApplyModeSchema,
  idempotent: z.boolean(),
  degraded: z.boolean(),
})

export function parseSystemSettingsResponse(
  raw: unknown,
): SystemSettingsSnapshot {
  const parsed = systemSettingsGetWireSchema.parse(raw)
  const generation = isValidGeneration(parsed.generation)
    ? parsed.generation
    : null
  return projectSystemSettingsConfig(parsed.config, generation)
}

export function parseSystemSettingsUpdateResponse(
  raw: unknown,
): SystemSettingsUpdateResult {
  const parsed = systemSettingsUpdateWireSchema.parse(raw)
  return {
    config: projectSystemSettingsConfig(parsed.config, parsed.generation),
    generation: parsed.generation,
    previousGeneration: parsed.previous_generation,
    applyMode: parsed.apply_mode as SettingsApplyMode,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

const securityIpAccessWireSchema = z.object({
  allow: z.array(z.string()),
  deny: z.array(z.string()),
})

const securityIpPolicyGetWireSchema = z.object({
  ip_access: securityIpAccessWireSchema.optional(),
  ip_allow: z.array(z.string()).optional(),
  ip_deny: z.array(z.string()).optional(),
  trusted_proxies: z.array(z.string()),
  global_generation: z.unknown().optional(),
  trusted_proxies_generation: z.unknown().optional(),
})

const securityIpPolicyUpdateWireSchema = z.object({
  ok: z.literal(true),
  ip_access: securityIpAccessWireSchema.optional(),
  ip_allow: z.array(z.string()).optional(),
  ip_deny: z.array(z.string()).optional(),
  trusted_proxies: z.array(z.string()),
  global_generation: nonNegIntSchema,
  trusted_proxies_generation: nonNegIntSchema,
})

function extractSecurityIpAccess(parsed: {
  ip_access?: { allow: string[]; deny: string[] }
  ip_allow?: string[]
  ip_deny?: string[]
}): { allow: string[]; deny: string[] } {
  if (parsed.ip_access) {
    return {
      allow: [...parsed.ip_access.allow],
      deny: [...parsed.ip_access.deny],
    }
  }
  if (parsed.ip_allow !== undefined && parsed.ip_deny !== undefined) {
    return {
      allow: [...parsed.ip_allow],
      deny: [...parsed.ip_deny],
    }
  }
  throw new Error('missing ip_access list in security ip policy payload')
}

export function parseSecurityIpPolicyResponse(
  raw: unknown,
): SecurityIpPolicySnapshot {
  const parsed = securityIpPolicyGetWireSchema.parse(raw)
  const ipAccess = extractSecurityIpAccess(parsed)
  // 严格校验非负安全整数版本：缺失或非法时保持 null，绝不伪造为 0
  const globalGeneration = isValidGeneration(parsed.global_generation)
    ? parsed.global_generation
    : null
  const trustedProxiesGeneration = isValidGeneration(
    parsed.trusted_proxies_generation,
  )
    ? parsed.trusted_proxies_generation
    : null

  return {
    ipAccess,
    trustedProxies: [...parsed.trusted_proxies],
    globalGeneration,
    trustedProxiesGeneration,
  }
}

export function parseSecurityIpPolicyUpdateResponse(
  raw: unknown,
): SecurityIpPolicyUpdateResult {
  const parsed = securityIpPolicyUpdateWireSchema.parse(raw)
  const ipAccess = extractSecurityIpAccess(parsed)
  if (
    !isValidGeneration(parsed.global_generation) ||
    !isValidGeneration(parsed.trusted_proxies_generation)
  ) {
    throw new Error('invalid security ip policy generations')
  }
  return {
    ok: true,
    ipAccess,
    trustedProxies: [...parsed.trusted_proxies],
    globalGeneration: parsed.global_generation,
    trustedProxiesGeneration: parsed.trusted_proxies_generation,
  }
}

// ---------------------------------------------------------------------------
// 17. C07 备份恢复工作区解析（/api/backups* & /api/settings backup 段）
// ---------------------------------------------------------------------------

function readNonNegIntRecord(
  value: unknown,
): Record<string, number> | null {
  const rec = asPlainRecord(value)
  if (!rec) return null
  const out: Record<string, number> = {}
  for (const [k, v] of Object.entries(rec)) {
    if (
      typeof v === 'number' &&
      Number.isSafeInteger(v) &&
      v >= 0
    ) {
      out[k] = v
    }
  }
  return out
}

function projectBackupSummaryItem(
  raw: Record<string, unknown>,
): BackupSummaryItem {
  const id = readSettingsString(raw.id)
  const fileName = readSettingsString(raw.file_name)
  const resolvedId = id || fileName
  if (!resolvedId) {
    throw new Error('backup summary item missing id and file_name')
  }
  const sizeBytes =
    typeof raw.size_bytes === 'number' &&
    Number.isFinite(raw.size_bytes) &&
    raw.size_bytes >= 0
      ? Math.trunc(raw.size_bytes)
      : 0
  const fileCount =
    typeof raw.file_count === 'number' &&
    Number.isSafeInteger(raw.file_count) &&
    raw.file_count >= 0
      ? raw.file_count
      : null
  const schemaVersion =
    typeof raw.schema_version === 'number' &&
    Number.isSafeInteger(raw.schema_version) &&
    raw.schema_version >= 0
      ? raw.schema_version
      : null
  const mode = readSettingsString(raw.mode) || null
  const includeImages =
    typeof raw.include_images === 'boolean'
      ? raw.include_images
      : mode === 'full'

  return {
    id: resolvedId,
    fileName,
    formatVersion: readSettingsString(raw.format_version),
    createdAt: readSettingsString(raw.created_at),
    appVersion: readSettingsString(raw.app_version) || null,
    schemaVersion,
    sourceBackend: readSettingsString(raw.source_backend) || null,
    mode,
    includeImages,
    encrypted: raw.encrypted === true,
    sizeBytes,
    fileCount,
    domainCounts: readNonNegIntRecord(raw.domain_counts),
    domains: readStringArray(raw.domains),
    sha256: readSettingsString(raw.sha256) || null,
    isSafetySnapshot: raw.is_safety_snapshot === true,
  }
}

const backupListResponseWireSchema = z.object({
  items: z.array(z.record(z.string(), z.unknown())),
  total: nonNegIntSchema.optional(),
  format_version: z.string().optional(),
  mode: z.string().optional(),
})

export function parseBackupListResponse(raw: unknown): BackupListSnapshot {
  const parsed = backupListResponseWireSchema.parse(raw)
  const items = parsed.items.map(projectBackupSummaryItem)
  const formatVersion = readSettingsString(parsed.format_version, 'jovemage-v3')
  const mode =
    readSettingsString(parsed.mode) ||
    (formatVersion === 'jovemage-v3' ? 'logic' : 'legacy')
  return {
    items,
    total: parsed.total ?? items.length,
    formatVersion,
    mode,
  }
}

const backupItemWriteResponseWireSchema = z.object({
  ok: z.literal(true),
  format_version: z.string().optional(),
  item: z.record(z.string(), z.unknown()),
  operation_id: z.string().optional(),
})

export function parseBackupCreateResponse(raw: unknown): BackupCreateResult {
  const parsed = backupItemWriteResponseWireSchema.parse(raw)
  const item = projectBackupSummaryItem(parsed.item)
  return {
    ok: true,
    formatVersion: readSettingsString(parsed.format_version, item.formatVersion),
    item,
    operationId: readSettingsString(parsed.operation_id) || null,
  }
}

export function parseBackupUploadResponse(raw: unknown): BackupUploadResult {
  const parsed = backupItemWriteResponseWireSchema.parse(raw)
  const item = projectBackupSummaryItem(parsed.item)
  return {
    ok: true,
    item,
    operationId: readSettingsString(parsed.operation_id) || null,
  }
}

function projectBackupManifest(raw: Record<string, unknown>): BackupManifestSummary {
  const schemaVersion =
    typeof raw.schema_version === 'number' &&
    Number.isSafeInteger(raw.schema_version) &&
    raw.schema_version >= 0
      ? raw.schema_version
      : null
  const imageCount =
    typeof raw.image_count === 'number' &&
    Number.isSafeInteger(raw.image_count) &&
    raw.image_count >= 0
      ? raw.image_count
      : null
  const imageBytes =
    typeof raw.image_bytes === 'number' &&
    Number.isFinite(raw.image_bytes) &&
    raw.image_bytes >= 0
      ? Math.trunc(raw.image_bytes)
      : null

  return {
    formatVersion: readSettingsString(raw.format_version, 'jovemage-v3'),
    backupId: readSettingsString(raw.backup_id),
    createdAt: readSettingsString(raw.created_at),
    appVersion: readSettingsString(raw.app_version),
    schemaVersion,
    sourceBackend: readSettingsString(raw.source_backend),
    mode: readSettingsString(raw.mode),
    includeImages: raw.include_images === true,
    isSafetySnapshot: raw.is_safety_snapshot === true,
    domainCounts: readNonNegIntRecord(raw.domain_counts) ?? {},
    imageCount,
    imageBytes,
  }
}

function projectBackupImpactSummary(
  rawImpact: unknown,
): BackupInspectImpactSummary {
  const rec = asPlainRecord(rawImpact) ?? {}
  const sanitizedRaw = sanitizeLogUnknownValue(rec) as Record<string, unknown>
  return {
    targetBackend: readSettingsString(rec.target_backend) || null,
    sourceBackend: readSettingsString(rec.source_backend) || null,
    targetIsBlank:
      typeof rec.target_is_blank === 'boolean' ? rec.target_is_blank : null,
    overwriteRequired:
      typeof rec.overwrite_required === 'boolean'
        ? rec.overwrite_required
        : null,
    preservesIdentity:
      typeof rec.preserves_identity === 'boolean'
        ? rec.preserves_identity
        : null,
    preservesAdminPassword:
      typeof rec.preserves_admin_password === 'boolean'
        ? rec.preserves_admin_password
        : null,
    preservesDatabaseConfig:
      typeof rec.preserves_database_config === 'boolean'
        ? rec.preserves_database_config
        : null,
    willCreateSafetySnapshot:
      typeof rec.will_create_safety_snapshot === 'boolean'
        ? rec.will_create_safety_snapshot
        : null,
    targetExistingCounts: readNonNegIntRecord(
      rec.target_existing_counts ?? rec.target_domain_counts,
    ),
    sourceDomainCounts: readNonNegIntRecord(
      rec.source_domain_counts ?? rec.domain_counts,
    ),
    missingImagesHint:
      asCleanLogString(rec.missing_images_hint ?? rec.images_note) ?? null,
    raw: sanitizedRaw,
  }
}

const backupInspectResponseWireSchema = z.object({
  ok: z.literal(true),
  archive_sha256: nonEmptyTrimmedStringSchema,
  target_instance_id: nonEmptyTrimmedStringSchema,
  target_is_blank: z.boolean(),
  encrypted: z.boolean(),
  manifest: z.record(z.string(), z.unknown()),
  warnings: z.array(z.string()).nullable().optional(),
  impact_summary: z.record(z.string(), z.unknown()).nullable().optional(),
  operation_id: z.string().optional(),
})

export function parseBackupInspectResponse(
  raw: unknown,
): BackupInspectPreview {
  const parsed = backupInspectResponseWireSchema.parse(raw)
  const warnings = (parsed.warnings ?? [])
    .map((w) => maskEmbeddedCredentials(w.trim()))
    .filter((w) => w.length > 0)
  return {
    ok: true,
    archiveSha256: parsed.archive_sha256.trim(),
    targetInstanceId: parsed.target_instance_id.trim(),
    targetIsBlank: parsed.target_is_blank,
    encrypted: parsed.encrypted,
    manifest: projectBackupManifest(parsed.manifest),
    warnings,
    impactSummary: projectBackupImpactSummary(parsed.impact_summary),
    operationId: readSettingsString(parsed.operation_id) || null,
  }
}

const backupRestoreResponseWireSchema = z.object({
  ok: z.literal(true),
  backup_id: nonEmptyTrimmedStringSchema,
  format_version: z.string().optional(),
  created_at: z.string().optional(),
  app_version: z.string().optional(),
  mode: z.string().optional(),
  include_images: z.boolean().optional(),
  encrypted: z.boolean().optional(),
  source_backend: z.string().optional(),
  target_backend: z.string().optional(),
  target_instance_id: z.string().optional(),
  was_blank_target: z.boolean().optional(),
  archive_sha256: z.string().optional(),
  safety_snapshot_id: z.string().optional(),
  safety_snapshot_file: z.string().optional(),
  restored_counts: z.record(z.string(), z.unknown()).nullable().optional(),
  local_images_available: nonNegIntSchema.optional(),
  local_images_missing: nonNegIntSchema.optional(),
  operation_id: z.string().optional(),
})

export function parseBackupRestoreResponse(raw: unknown): BackupRestoreResult {
  const parsed = backupRestoreResponseWireSchema.parse(raw)
  return {
    ok: true,
    backupId: parsed.backup_id.trim(),
    formatVersion: readSettingsString(parsed.format_version, 'jovemage-v3'),
    createdAt: readSettingsString(parsed.created_at),
    appVersion: readSettingsString(parsed.app_version),
    mode: readSettingsString(parsed.mode),
    includeImages: parsed.include_images === true,
    encrypted: parsed.encrypted === true,
    sourceBackend: readSettingsString(parsed.source_backend),
    targetBackend: readSettingsString(parsed.target_backend),
    targetInstanceId: readSettingsString(parsed.target_instance_id),
    wasBlankTarget: parsed.was_blank_target === true,
    archiveSha256: readSettingsString(parsed.archive_sha256),
    safetySnapshotId: readSettingsString(parsed.safety_snapshot_id) || null,
    safetySnapshotFile: readSettingsString(parsed.safety_snapshot_file) || null,
    restoredCounts: readNonNegIntRecord(parsed.restored_counts) ?? {},
    localImagesAvailable:
      parsed.local_images_available !== undefined
        ? parsed.local_images_available
        : null,
    localImagesMissing:
      parsed.local_images_missing !== undefined
        ? parsed.local_images_missing
        : null,
    operationId: readSettingsString(parsed.operation_id) || null,
  }
}

const DEFAULT_BACKUP_INCLUDE_MAP: BackupIncludeMap = {
  config: true,
  logs: true,
  dashboard_metrics: true,
  image_tasks: true,
  accounts_snapshot: true,
  auth_keys_snapshot: true,
  images: false,
}

function projectBackupSettingsConfig(
  rawConfig: Record<string, unknown>,
): BackupSettingsConfig {
  const rawBackup = asPlainRecord(rawConfig.backup) ?? {}
  const rawInclude = asPlainRecord(rawBackup.include) ?? {}
  const include = {} as BackupIncludeMap
  for (const key of BACKUP_INCLUDE_KEYS) {
    include[key as BackupIncludeKey] = readSettingsBool(
      rawInclude[key],
      DEFAULT_BACKUP_INCLUDE_MAP[key],
    )
  }

  const rawAccessKey = readSettingsString(rawBackup.access_key_id)
  const accessKeyIsMasked =
    rawAccessKey === '[REDACTED]' || rawAccessKey === '********'
  const hasAccessKeyId =
    readSettingsBool(rawBackup.has_access_key_id, false) ||
    accessKeyIsMasked ||
    rawAccessKey.length > 0

  return {
    enabled: readSettingsBool(rawBackup.enabled, false),
    provider: 'cloudflare_r2',
    accountId: readSettingsString(rawBackup.account_id),
    // 脱敏字段按 hasAccessKeyId 建模，绝不将 [REDACTED] 或旧明文直接回填进表单输入框
    accessKeyId: '',
    hasAccessKeyId,
    hasSecretAccessKey: readSettingsBool(rawBackup.has_secret_access_key, false),
    bucket: readSettingsString(rawBackup.bucket),
    prefix: readSettingsString(rawBackup.prefix, 'backups'),
    intervalMinutes: readSettingsInt(rawBackup.interval_minutes, 360, 1),
    rotationKeep: readSettingsInt(rawBackup.rotation_keep, 10, 0),
    encrypt: readSettingsBool(rawBackup.encrypt, false),
    hasPassphrase: readSettingsBool(rawBackup.has_passphrase, false),
    include,
  }
}

export function parseBackupSettingsResponse(
  raw: unknown,
): BackupSettingsSnapshot {
  const parsed = systemSettingsGetWireSchema.parse(raw)
  const generation = isValidGeneration(parsed.generation)
    ? parsed.generation
    : null
  return {
    config: projectBackupSettingsConfig(parsed.config),
    generation,
  }
}

export function parseBackupSettingsUpdateResponse(
  raw: unknown,
): BackupSettingsUpdateResult {
  const parsed = systemSettingsUpdateWireSchema.parse(raw)
  return {
    config: projectBackupSettingsConfig(parsed.config),
    generation: parsed.generation,
    previousGeneration: parsed.previous_generation,
    applyMode: parsed.apply_mode as SettingsApplyMode,
    idempotent: parsed.idempotent,
    degraded: parsed.degraded,
  }
}

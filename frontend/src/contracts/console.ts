import type {
  AccountChannel,
  AccountChannelFilter,
  AccountEffectiveStatus,
  AccountStatusFilter,
} from '@/lib/routes'
import type { AccountsPageSize } from '@/lib/preferences'
import { isValidGeneration } from '@/lib/ipPolicyValidation'

export type AccountRouteLine = 'web' | 'codex' | 'vivify' | 'igly'

export type QuotaKind = 'numeric' | 'unlimited' | 'unknown'

export type QuotaUnit = 'images_per_day' | 'credits'

export interface AccountQuota {
  kind: QuotaKind
  unit: QuotaUnit
  /** 仅 kind === 'numeric' 时存在，0 明确表示零额，与 unknown/unlimited 区分 */
  remaining?: number
  /** 仅图片额度按日上限等场景提供 */
  limit?: number
  /** 面向展示的简洁中文说明 */
  label: string
}

export interface AccountGroupOption {
  id: string
  name: string
}

export interface AccountRecord {
  id: string
  /** 管理员鉴权后展示标识（合法非凭据邮箱原文或安全不透明 ID，绝不含上游凭据） */
  identifier: string
  channel: AccountChannel
  routeLine: AccountRouteLine
  status: AccountEffectiveStatus
  reasonCode?: string
  /** 例如账号待验证归入限流等详细说明 */
  statusSummary: string
  statusReason?: string
  /** 真实模式保留分组 ID（未分组为 null），列表与抽屉展示 group 名称 */
  groupId?: string | null
  group: string
  quota: AccountQuota
  /** F2 显式后端计量分类（与 quota_state / quota_value 同步） */
  meterKind?: 'quota' | 'credits'
  quotaState?: 'unlimited' | 'known' | 'unknown'
  quotaValue?: number | null
  /** F2 账号来源类型、套餐类型、持久化原始状态、脱敏代理与备注 */
  sourceType?: AccountRouteLine
  accountType?: string
  rawStatus?: string
  /** 脱敏后的代理配置（空/direct/group:/profile: 或已屏蔽口令 URL），永不含代理密码 */
  proxy?: string
  notes?: string
  /** 仅标记四类凭据是否已配置，绝不在 AccountRecord 存放任何凭据原文 */
  hasAccessToken?: boolean
  hasRefreshToken?: boolean
  hasSessionToken?: boolean
  hasCookie?: boolean
  /** 未知或不可用时为 null */
  lastCheckedAt: string | null
  lastUsedAt?: string | null
  /** 真实模式分列生图冷却与上传冷却；无冷却为 null */
  imageCooldownUntil?: string | null
  uploadCooldownUntil?: string | null
  /** 真实模式今日已生图张数；不可用时为 null（严禁称作近 24 小时调用） */
  dailyImageCount?: number | null
  /** 仅测试夹具可选提供近 24 小时模拟调用数；真实后端返回 undefined */
  recentCalls24h?: number
  verificationRequired?: boolean
  readOnlyNotice?: string
}

export interface AccountDetailRecord extends AccountRecord {
  statusReason: string
  cooldownUntil?: string | null
  lastUsedAt: string | null
  readOnlyNotice: string
}

export interface AccountPoolSummary {
  total: number
  normal: number
  limited: number
  abnormal: number
  disabled: number
}

export interface ChannelBalanceRollup {
  unit: QuotaUnit
  /** 仅汇总数值型余额，绝不跨单位相加；后端未返回对应数值字段时为 null */
  numericTotal: number | null
  /** 无限额度账号数；积分渠道不适用时为 null */
  unlimitedCount: number | null
  unknownCount: number
  /** 已确认零额账号数（后端提供 zero_quota_count 时精确透传，缺省回退 null） */
  zeroCount: number | null
  formattedSummary: string
}

export type ChannelHealthStatus =
  | 'healthy'
  | 'degraded'
  | 'attention'
  | 'empty'
  | 'disabled'

export interface ChannelOverviewItem {
  channel: AccountChannel
  label: string
  routesLabel: string
  counts: AccountPoolSummary
  balance: ChannelBalanceRollup
  healthStatus: ChannelHealthStatus
}

export interface OverviewPoolSnapshot {
  snapshotAt: string
  pool: AccountPoolSummary
  channels: ChannelOverviewItem[]
}

export interface ChannelCatalogEntry {
  id: AccountChannel
  name: string
  shortName: string
  enabled: boolean
  routesLabel: string
  meterKind: 'quota' | 'credits'
}

export interface ChannelCatalogSnapshot {
  channels: ChannelCatalogEntry[]
}

/**
 * 历史兼容统计范围类型：
 * 7d 与自选 `{ start, end }` 按自然日聚合，ISO 日期 YYYY-MM-DD 两端均含；
 * 24h 保留作兼容取值，概览统计统一使用其超集 `OverviewStatsRange`。
 */
export type ChartRange = '24h' | '7d' | { start: string; end: string }

/**
 * F2 历史调用统计范围（ChartRange 的超集）：
 * 支持滚动 24 小时、今日、近 7/30/90 日、本月及双端包含的自选 UTC+8 自然日区间。
 */
export type OverviewStatsRange =
  | '24h'
  | 'today'
  | '7d'
  | '30d'
  | '90d'
  | 'this_month'
  | { start: string; end: string }

export type OverviewCoverageStatus =
  | 'ready'
  | 'building'
  | 'lagging'
  | 'invalidated'

export type OverviewRangeMode = '24h' | 'day' | 'multi_day'
export type OverviewGranularity = 'hour' | 'day'

export interface OverviewStatsCoverage {
  status: OverviewCoverageStatus
  complete: boolean
  generation: number
  backfillDone: boolean
  backfillProgressPct: number | null
  watermarkAt: string | null
  coveredFrom: string | null
  coveredToExclusive: string | null
  logDroppedCount: number
  logUncertainCount: number
  notice: string
}

export interface OverviewStatsTotals {
  total: number
  success: number
  failed: number
  limited: number
  unknown: number
  successRate: number | null
  avgDurationMs: number | null
  durationSampleCount: number
  activeModelCount: number
  namedModelCallsTotal: number
  unnamedModelCallsTotal: number
  namedChannelCallsTotal: number
  unnamedChannelCallsTotal: number
}

export interface OverviewStatsBucketChannel {
  channelId: string
  present: boolean
  total: number
  success: number
  failed: number
  limited: number
  unknown: number
  successRate: number | null
  avgDurationMs: number | null
  durationSampleCount: number
}

export interface OverviewStatsBucket {
  start: string
  endExclusive: string
  label: string
  covered: boolean
  total: number
  success: number
  failed: number
  limited: number
  unknown: number
  successRate: number | null
  avgDurationMs: number | null
  durationSampleCount: number
  /** 按渠道汇总的调用数映射（未标渠道键为 ''） */
  byChannel: Record<string, number>
  /** 保留完整分渠道单桶明细供高级分析使用 */
  channelDetails?: OverviewStatsBucketChannel[]
}

export interface OverviewStatsChannelItem {
  channelId: string
  present: boolean
  total: number
  success: number
  failed: number
  limited: number
  unknown: number
  successRate: number | null
  avgDurationMs: number | null
  durationSampleCount: number
  sharePercent: number
}

export interface OverviewStatsModelItem {
  model: string
  present: boolean
  isOther: boolean
  total: number
  success: number
  failed: number
  limited: number
  unknown: number
  successRate: number | null
  avgDurationMs: number | null
  durationSampleCount: number
  sharePercent: number
}

export interface OverviewStatsModelSeries {
  model: string
  present: boolean
  isOther: boolean
  total: number
  points: number[]
}

export interface OverviewStatsSnapshot {
  fetchedAt: string
  chartRange: OverviewStatsRange
  chartRangeLabel: string
  chartWindowDescription: string
  scope: 'derived'
  rangeMode: OverviewRangeMode
  granularity: OverviewGranularity
  timezone: 'Asia/Shanghai'
  from: string
  toExclusive: string
  asOf: string
  coverage: OverviewStatsCoverage
  totals: OverviewStatsTotals
  buckets: OverviewStatsBucket[]
  channels: OverviewStatsChannelItem[]
  models: OverviewStatsModelItem[]
  modelSeries: OverviewStatsModelSeries[]
}

// ---------------------------------------------------------------------------
// F2 实时监控领域契约（GET /api/monitor/realtime & /{call_id}）
// ---------------------------------------------------------------------------

export type MonitorStageName =
  | 'ingress'
  | 'account_select'
  | 'proxy_resolve'
  | 'upstream_execute'
  | 'result_save'

export type MonitorStageStatus = 'started' | 'ok' | 'failed' | 'skipped'

export type MonitorLineId = 'web' | 'codex' | 'vivify' | 'igly'

export type MonitorDashboardLineKey =
  | 'chatgpt:web'
  | 'chatgpt:codex'
  | 'vivify:vivify'
  | 'igly:igly'

export type MonitorReasonCode = 'timeout'

export type MonitorStageSpanStatus =
  | 'started'
  | 'ok'
  | 'failed'
  | 'skipped'
  | 'unknown'

export type MonitorDashboardRangeSeconds = 300 | 900

export interface MonitorCapabilities {
  activeTracking: boolean
  durationTracking: boolean
  stageEvents: boolean
  p95Latency: boolean
  slowThresholdMs: number
}

export interface MonitorWindowStats {
  completed: number
  completedCapacity: number
  active: number
  activeCapacity: number
  activeTruncated: boolean
  events: number
  eventsCapacity: number
}

export interface MonitorStageEvent {
  at: string
  callId: string
  traceId?: string
  channelId?: string
  lineId?: MonitorLineId
  model?: string
  stage: MonitorStageName
  status?: MonitorStageStatus
  elapsedMs?: number
}

export interface MonitorCallRecord {
  callId: string
  traceId: string
  requestId: string
  endpoint: string
  model: string
  channelId?: string
  lineId?: MonitorLineId
  operation?: string
  identityId?: string
  status?: number
  error?: string
  reasonCode?: MonitorReasonCode
  time?: string
  startedAt?: string
  completedAt?: string
  durationMs?: number
  elapsedMs?: number
  active?: boolean
  slow?: boolean
  currentStage?: MonitorStageName
  stages?: MonitorStageEvent[]
}

export interface MonitorDashboardTotals {
  starts: number
  rps: number
  active: number
  completed: number
  success: number
  failed: number
  rateLimited: number
  timeout: number
  unknown: number
  exceptions: number
  successRate: number | null
  avgDurationMs: number | null
  p95DurationMs: number | null
  p95Approx: boolean
  p95LowerMs: number | null
  p95Overflow: boolean
  p95Degraded: boolean
  durationSampleCount: number
  slowCount: number
  verySlowCount: number
}

export interface MonitorDashboardLine {
  key: MonitorDashboardLineKey
  channelId: 'chatgpt' | 'vivify' | 'igly'
  lineId: MonitorLineId
  label: string
  active: number
  assigned: number
  completed: number
  success: number
  failed: number
  rateLimited: number
  timeout: number
  unknown: number
  exceptions: number
  successRate: number | null
  avgDurationMs: number | null
  p95DurationMs: number | null
  p95Approx: boolean
  p95LowerMs: number | null
  p95Overflow: boolean
  p95Degraded: boolean
  durationSampleCount: number
}

export interface MonitorDashboardUnassigned {
  active: number
  completed: number
  success: number
  failed: number
  rateLimited: number
  timeout: number
  unknown: number
  exceptions: number
}

export interface MonitorDashboardSeriesPoint {
  at: string
  atUnix: number
  covered: boolean
  rpm: number | null
  active: number | null
  p95DurationMs: number | null
  p95Overflow: boolean
  p95Degraded: boolean
  failed5s: number
  rateLimited5s: number
}

export interface MonitorDashboardDetailScope {
  activeReturned: number
  activeTotal: number
  activeCapacity: number
  activeTruncated: boolean
  recentReturned: number
  recentRetained: number
  recentCapacity: number
  exceptionsReturned: number
  exceptionsRetained: number
  exceptionsCapacity: number
  exceptionsTruncated: boolean
  eventsReturned: number
  eventsRetained: number
  eventsCapacity: number
}

export interface MonitorRealtimeDashboard {
  epoch: string
  asOf: string
  asOfUnix: number
  rangeSeconds: MonitorDashboardRangeSeconds
  windowSeconds: number
  coverageSeconds: number
  complete: boolean
  clockReset: boolean
  totals: MonitorDashboardTotals
  lines: MonitorDashboardLine[]
  unassigned: MonitorDashboardUnassigned
  series: MonitorDashboardSeriesPoint[]
  detailScope: MonitorDashboardDetailScope
  exceptions: MonitorCallRecord[]
}

export interface MonitorStageSpan {
  stage: MonitorStageName
  status: MonitorStageSpanStatus
  startedAt?: string
  endedAt?: string
  startElapsedMs?: number
  endElapsedMs?: number
  durationMs: number | null
  inProgress: boolean
  truncated: boolean
}

export interface MonitorCallDetailResult {
  detail: MonitorCallRecord
  epoch?: string
  asOf?: string
  stageBreakdown?: MonitorStageSpan[]
}

export interface MonitorRealtimeSummary {
  active: number
  completed: number
  total: number
  success: number
  failed: number
  rateLimited: number
  unknown: number
  successRate: number | null
  avgDurationMs: number | null
  p95DurationMs: number | null
  durationSampleCount: number
  slowCount: number
  verySlowCount: number
  byChannel: Record<string, number>
  byOperation: Record<string, number>
  byStatus: Record<string, number>
  byEndpoint: Record<string, number>
  byModel: Record<string, number>
}

export interface MonitorRealtimeSnapshot {
  updatedAt: string
  fetchedAt: string
  capabilities: MonitorCapabilities
  window: MonitorWindowStats
  summary: MonitorRealtimeSummary
  active: MonitorCallRecord[]
  recent: MonitorCallRecord[]
  slow: MonitorCallRecord[]
  events: MonitorStageEvent[]
  total: number
  limit: number
  offset: number
  dashboard?: MonitorRealtimeDashboard
}

export interface MonitorRealtimeQuery {
  channel?: string
  operation?: string
  model?: string
  status?: string
  traceId?: string
  endpoint?: string
  limit?: number
  offset?: number
  view?: 'dashboard'
  rangeSeconds?: MonitorDashboardRangeSeconds
}

// ---------------------------------------------------------------------------
// F2 账号管理读写、分组、代理目录、按需凭据、用量与通用任务契约
// ---------------------------------------------------------------------------

export interface AccountGroupDetail {
  id: string
  name: string
  /** 脱敏后的代理配置（空/direct/group:/profile: 或屏蔽口令后的 URL），永不含代理密码 */
  proxy: string
  proxyGroupId: string
  enabled: boolean
  notes: string
  accountCount: number
}

export interface ProxyGroupOption {
  id: string
  name: string
  enabled: boolean
  memberCount: number
}

export interface AccountGroupsCatalog {
  groups: AccountGroupDetail[]
  proxyGroups: ProxyGroupOption[]
  generation?: number
}

/**
 * 仅由专用私有方法在当前管理员显式操作时按需返回的短期内存凭据对象；
 * 严禁写入 QueryClient、Mutation 缓存、localStorage、sessionStorage、URL 或错误日志。
 */
export interface RevealedAccountCredentials {
  accountId: string
  accessToken?: string
  refreshToken?: string
  sessionToken?: string
  cookie?: string
}

export interface AccountUsageCost {
  kind?: string
  quota?: number
  credits?: number
  aggregated?: boolean
}

export interface AccountUsageEntry {
  id: string
  ts: number
  traceId: string
  channel: string
  accountId: string
  action: string
  model: string
  result: string
  upstreamId: string
  note?: string
  attemptSeq?: number | null
  elapsedMs?: number | null
  cost?: AccountUsageCost
}

export interface AccountUsageSnapshot {
  items: AccountUsageEntry[]
  total: number
  limit: number
  offset: number
}

export interface AccountWriteMeta {
  expectedGeneration?: number
  idempotencyKey?: string
}

export interface AccountWriteResultMeta {
  generation: number
  currentGeneration: number
  previousGeneration: number
  idempotent: boolean
  degraded: boolean
}

export interface AccountCreateItemInput {
  accessToken?: string
  refreshToken?: string
  sessionToken?: string
  cookie?: string
  sourceType?: string
  channelId?: string
  accountType?: string
  status?: string
  quota?: number | null
  groupId?: string
  proxy?: string
  email?: string
  userId?: string
  accountId?: string
  notes?: string
}

export interface AccountCreateBatchInput extends AccountWriteMeta {
  accounts?: AccountCreateItemInput[]
  tokens?: string[]
  refresh?: boolean
  returnItems?: boolean
}

export interface AccountCreateBatchResult extends AccountWriteResultMeta {
  added: number
  skipped: number
  refreshed: number
  refreshDeferred: boolean
  errors: string[]
  items: AccountRecord[]
}

export interface AccountUpdateInput extends AccountWriteMeta {
  /** 严格使用后端稳定不透明 ID 定位，严禁传 access_token 作为定位键 */
  accountId: string
  channelId?: string | null
  sourceType?: string | null
  accountType?: string | null
  status?: string | null
  quota?: number | null
  groupId?: string | null
  proxy?: string | null
  /** 可选备注（传空串清空，省略或 null 保持不变） */
  notes?: string | null
  /** 替换 Access 凭据专用字段；仅显式非空非遮罩值提交 */
  newAccessToken?: string | null
  refreshToken?: string | null
  sessionToken?: string | null
  cookie?: string | null
}

export interface AccountUpdateResult extends AccountWriteResultMeta {
  item: AccountRecord | null
  items: AccountRecord[]
}

export interface AccountDeleteInput extends AccountWriteMeta {
  accountIds: string[]
}

export interface AccountDeleteResult extends AccountWriteResultMeta {
  removed: number
  items: AccountRecord[]
}

export type AccountBatchUpdateAction = 'enable' | 'disable' | 'reset'

export interface AccountBatchUpdateInput extends AccountWriteMeta {
  accountIds: string[]
  action?: AccountBatchUpdateAction
  status?: string
}

export interface AccountBatchUpdateResult extends AccountWriteResultMeta {
  updated: number
  errors: string[]
  items: AccountRecord[]
}

export interface AccountGroupBindInput extends AccountWriteMeta {
  accountIds: string[]
  /** 空串或 '__ungrouped__' 表示解绑至未分组 */
  groupId: string
}

export interface AccountGroupBindResult extends AccountWriteResultMeta {
  updated: number
  errors: string[]
  groupId: string
  groups: AccountGroupDetail[]
  proxyGroups: ProxyGroupOption[]
  items: AccountRecord[]
}

export interface AccountClearCooldownResult {
  cleared: boolean
  accountId: string
  channelId: string
  isCodex: boolean
  clearedDisk: boolean
  clearedPool: boolean
  clearedTracker: boolean
  item: AccountRecord | null
}

export type AccountRefreshOutcome =
  | 'updated'
  | 'skipped'
  | 'conflict'
  | 'temporary_error'
  | 'invalidated'

export interface AccountRefreshItemResult {
  accountId: string
  outcome: AccountRefreshOutcome
  reason?: string
  shared?: boolean
  generation?: number
}

export interface AccountRefreshInput {
  /** 单号续期（与 accountIds / sourceType 严格互斥） */
  accountId?: string
  /** 非空批量续期（与 accountId / sourceType 严格互斥，严禁传空数组） */
  accountIds?: string[]
  /** 按渠道/来源续期（与 accountId / accountIds 严格互斥） */
  sourceType?: string
}

export interface AccountRefreshResult {
  status: 'success'
  total: number
  updated: number
  skipped: number
  conflict: number
  invalidated: number
  temporaryError: number
  results: AccountRefreshItemResult[]
}

export interface AccountProbeInput {
  /** 具体渠道/来源类型；省略或 'all' 表示全池探活 */
  sourceType?: 'all' | AccountChannel | AccountRouteLine
  batchSize?: number
}

export interface AccountProbeCounts {
  ok: number
  exhausted: number
  invalid: number
  unreachable: number
}

export interface AccountProbeResult {
  currentAvailable: number
  currentQuota: number
  estimatedAvailable: number
  estimatedQuota: number
  unconfirmedAvailable: number
  unknownQuotaCount: number
  poolFreshnessSeconds: number
  poolLastCheckedAt: string | null
  poolRefreshed: number
  poolRefreshErrors: string[]
  probed: AccountProbeCounts
  generation: number
  currentGeneration: number
  previousGeneration: number
  degraded: boolean
}

export interface OpaqueAccountIdsQuery {
  channel?: AccountChannelFilter
  status?: AccountStatusFilter
  group?: string
  sourceType?: string
  search?: string
}

export interface OpaqueAccountIdsResult {
  idMode: 'opaque'
  accountIds: string[]
  total: number
  asOf: string
}

export interface AccountGroupSaveInput extends AccountWriteMeta {
  id?: string
  name: string
  proxy?: string
  proxyGroupId?: string
  enabled?: boolean
  notes?: string
  createOnly?: boolean
}

export interface AccountGroupSaveResult extends AccountWriteResultMeta {
  group: AccountGroupDetail | null
  groups: AccountGroupDetail[]
  proxyGroups: ProxyGroupOption[]
}

export interface AccountGroupDeleteResult extends AccountWriteResultMeta {
  deleted: string
  groups: AccountGroupDetail[]
  proxyGroups: ProxyGroupOption[]
  items: AccountRecord[]
}

export type ConsoleTaskStatus =
  | 'queued'
  | 'running'
  | 'completed'
  | 'failed'
  | 'cancelled'

export type ConsoleTaskTier = 'light' | 'heavy'

export interface ConsoleTaskSnapshot {
  taskId: string
  taskType: string
  type: string
  tier: ConsoleTaskTier
  status: ConsoleTaskStatus
  progress: number
  total: number
  progressId: string
  clientTaskId: string
  currentBatchSize: number
  currentBatchDone: number
  batchRemaining: number
  cancelRequested: boolean
  error: string
  result: Record<string, unknown> | null
  requestId?: string
  traceId?: string
  createdAt: string
  updatedAt: string
}

export interface ConsoleTaskCancelResult {
  ok: true
  taskId: string
  status: ConsoleTaskStatus
  cancelRequested: boolean
  batchRemaining: number
  tier: ConsoleTaskTier
}

// ---------------------------------------------------------------------------
// C02 账号并行批次作业与通用管理操作底座契约（/api/account-jobs* & /api/admin-operations*）
// ---------------------------------------------------------------------------

export type AccountJobAction =
  | 'probe'
  | 'refresh'
  | 'enable'
  | 'disable'
  | 'group'
  | 'delete'

export type AccountJobScopeKind = 'filter' | 'ids' | 'single'

export interface AccountJobScopeFilter {
  channel?: string
  channelId?: string
  groupId?: string
  keyword?: string
  sourceType?: string
  status?: string
  statusMode?: 'effective' | 'stored'
}

/** 三种严格互斥的账号批次目标范围（filter / ids / single 不可混用） */
export type AccountJobScope =
  | { kind: 'single'; accountId: string }
  | { kind: 'ids'; accountIds: string[] }
  | { kind: 'filter'; filter: AccountJobScopeFilter }

export interface AccountJobParams {
  groupId?: string
  clearGroup?: boolean
  confirmDelete?: boolean
  confirmPhrase?: string
}

export interface AccountJobPreviewRequest {
  action: AccountJobAction
  scope: AccountJobScope
  params?: AccountJobParams
}

export interface AccountJobSampleTarget {
  accountId: string
  channelId?: string
  eligible: boolean
  groupId?: string
  label: string
  skipReason?: string
}

export interface AccountJobPreviewResult {
  accountsGeneration: number
  action: AccountJobAction
  eligibleCount: number
  isUnfilteredAllPool: boolean
  matchedCount: number
  previewDigest: string
  requiresConfirmDelete: boolean
  requiresConfirmPhrase: boolean
  sampleTargets: AccountJobSampleTarget[]
  scopeKind: AccountJobScopeKind
  scopeSummary: string
  skipReasons: Record<string, number>
  skippedCount: number
}

export interface AccountJobSubmitRequest {
  action: AccountJobAction
  scope: AccountJobScope
  params?: AccountJobParams
  previewDigest: string
  expectedGeneration?: number
  idempotencyKey?: string
}

export type AdminOperationKind = 'sync' | 'batch_job' | 'security_event'

export type AdminOperationActorType = 'admin' | 'unauthenticated_security'

export type AdminOperationStatus =
  | 'queued'
  | 'running'
  | 'cancel_requested'
  | 'succeeded'
  | 'partial'
  | 'failed'
  | 'cancelled'
  | 'interrupted'
  | 'rejected'
  | 'uncertain'

export type AdminOperationItemStatus =
  | 'queued'
  | 'running'
  | 'succeeded'
  | 'skipped'
  | 'failed'
  | 'cancelled'
  | 'unknown'

export interface AdminOperationCounts {
  total: number
  queued: number
  running: number
  succeeded: number
  skipped: number
  failed: number
  cancelled: number
  unknown: number
}

export interface AdminOperationHeader {
  operationId: string
  seqId: number
  kind: AdminOperationKind
  module: string
  action: string
  scopeKind: string
  scopeDigest: string
  scope?: Record<string, unknown>
  targetType: string
  targetId: string
  targetLabel: string
  actorType: AdminOperationActorType
  actorId: string
  sourceIp: string
  status: AdminOperationStatus
  reasonCode?: string
  summary: string
  canCancel: boolean
  cancelRequested: boolean
  counts: AdminOperationCounts
  revision: number
  instanceGeneration: number
  diff?: Record<string, unknown>
  createdAtMs: number
  startedAtMs?: number
  updatedAtMs: number
  finishedAtMs?: number
}

export interface AccountJobSubmitResult {
  idempotentReplay: boolean
  operation: AdminOperationHeader
}

export interface AdminOperationEvent {
  seqId: number
  operationId: string
  eventType: string
  level: string
  message: string
  meta?: Record<string, unknown>
  createdAtMs: number
}

export interface AdminOperationItem {
  seqId: number
  operationId: string
  targetIndex: number
  targetType: string
  targetId: string
  targetLabel: string
  status: AdminOperationItemStatus
  attemptCount: number
  reasonCode?: string
  errorMessage?: string
  result?: Record<string, unknown>
  startedAtMs?: number
  updatedAtMs: number
  finishedAtMs?: number
}

export interface AdminOperationsSummary {
  total: number
  active: number
  queued: number
  running: number
  cancelRequested: number
  succeeded: number
  partial: number
  failed: number
  cancelled: number
  interrupted: number
  rejected: number
  uncertain: number
}

export interface AdminOperationListQuery {
  module?: string
  action?: string
  status?: AdminOperationStatus | 'active'
  kind?: AdminOperationKind
  actorType?: AdminOperationActorType
  operationId?: string
  idempotencyKey?: string
  targetType?: string
  targetId?: string
  q?: string
  startMs?: number
  endMs?: number
  includePreviousGenerations?: boolean
  page?: number
  pageSize?: number
}

export interface AdminOperationListResult {
  asOf: number
  consoleGeneration: number
  globalActive?: number
  items: AdminOperationHeader[]
  page: number
  pageSize: number
  total: number
  summary: AdminOperationsSummary
}

export interface AdminOperationDetailResult {
  operation: AdminOperationHeader
  events: AdminOperationEvent[]
}

export interface AdminOperationItemsQuery {
  status?: AdminOperationItemStatus
  onlyAbnormal?: boolean
  page?: number
  pageSize?: number
}

export interface AdminOperationItemsResult {
  operationId: string
  revision: number
  counts: AdminOperationCounts
  items: AdminOperationItem[]
  total: number
  page: number
  pageSize: number
}

export interface AdminOperationCancelResult {
  operation: AdminOperationHeader
}

export interface CallTrendPoint {
  bucket: string
  success: number
  failedOrLimited: number
  total: number
  /** 按渠道拆分的同口径调用量，各渠道之和恒等于 total */
  channels: Record<AccountChannel, number>
}

export interface ModelShareItem {
  model: string
  /** 真实后端 /api/logs 不提供模型所属渠道，绝不从模型名猜测，恒为 undefined */
  channel?: AccountChannel
  calls: number
  sharePercent: number
}

export type OverviewCallsScope = 'sql' | 'window' | 'unavailable'

export interface OverviewCallsSnapshot {
  fetchedAt: string
  chartRange: ChartRange
  chartRangeLabel: string
  chartWindowDescription: string
  scope: OverviewCallsScope
  scopeLabel: string
  totalCalls: number | null
  successCalls: number | null
  failedCalls: number | null
  limitedCalls: number | null
  /** 具名模型样本分母；不强行补差或凑成 100% */
  namedModelCallsTotal: number | null
  activeModelCount: number | null
  /** 真实后端不支持分时/分渠道序列时为 null */
  callTrend: CallTrendPoint[] | null
  trendUnavailableReason?: string
  supportsChannelBreakdown: boolean
  modelShares: ModelShareItem[] | null
}

/**
 * 历史兼容汇总快照类型（页面统一使用拆分的 pool / channels / calls / derived stats 查询）
 */
export interface OverviewSnapshot {
  snapshotAt: string
  pool: AccountPoolSummary
  channels: ChannelOverviewItem[]
  chartRange: ChartRange
  chartRangeLabel: string
  chartWindowDescription: string
  totalCallsInRange: number
  callTrend: CallTrendPoint[]
  modelShares: ModelShareItem[]
}

export interface AccountListQuery {
  channel: AccountChannelFilter
  status: AccountStatusFilter
  group: string
  search: string
  page: number
  pageSize: AccountsPageSize
  /** 用于识别私有筛选变化的短期修订号，不进入 URL 或日志 */
  filterRevision: number
}

export interface AccountListResult {
  items: AccountRecord[]
  filteredTotal: number
  /** 若 summary 读取失败则为 null，不抹掉已成功读取的列表 */
  channelTotal: number | null
  totalAll: number
  page: number
  pageSize: AccountsPageSize
  totalPages: number
  availableGroups: AccountGroupOption[]
  snapshotAt: string
  summarySnapshotAt?: string | null
  summaryDegraded?: boolean
  /** accounts 域同快照乐观并发版本号（后端未返回时省略） */
  generation?: number
}

export type SetupBackend = 'sqlite' | 'mysql' | 'postgres'

export interface SetupDatabaseInfo {
  backend: SetupBackend
  backendManagedByEnv: boolean
  dsnManagedByEnv: boolean
  supportedBackends: SetupBackend[]
}

export type SetupLifecycleState =
  | 'unknown'
  | 'installed'
  | 'needs_setup'
  | 'interrupted'
  | 'error'

export interface SetupStatusSnapshot {
  state: SetupLifecycleState
  database: SetupDatabaseInfo | null
}

export interface SetupSubmitInput {
  adminPassword: string
  confirmPassword: string
  database?: {
    backend: SetupBackend
    host?: string
    port?: number
    database?: string
    username?: string
    password?: string
    tlsMode?: string
  }
}

export type ConsoleErrorKind =
  | 'setup_required'
  | 'maintenance'
  | 'unauthorized'
  | 'invalid_credentials'
  | 'csrf_or_origin'
  | 'rate_limited'
  | 'conflict'
  | 'validation'
  | 'unavailable'
  | 'network_unknown'
  | 'server_error'
  | 'unknown'

export interface ConsoleErrorInfo {
  kind: ConsoleErrorKind
  status?: number
  code?: string | null
  /** 服务端脱敏错误类型白名单（如 invalid_request_error / server_error / rate_limit_error） */
  errorType?: string | null
  /** 服务端记录的实际耗时（毫秒），仅诊断等接口提供 */
  elapsedMs?: number | null
  message: string
  retryAfterSeconds?: number | null
  /** 网络中断、超时、网关异常或写响应不可解析导致结果未知：写操作严禁自动重放，仅允许只读重检状态 */
  outcomeUnknown?: boolean
  /** 409 版本冲突或一次性明文重放冲突时由服务端返回的安全非负整数版本号（绝不透传原始文本） */
  conflictGeneration?: number | null
}

export class ConsoleServiceError extends Error {
  readonly kind: ConsoleErrorKind
  readonly status?: number
  readonly code?: string | null
  readonly errorType: string | null
  readonly elapsedMs: number | null
  readonly retryAfterSeconds?: number | null
  readonly outcomeUnknown: boolean
  readonly conflictGeneration: number | null

  constructor(info: ConsoleErrorInfo, options?: ErrorOptions) {
    super(info.message, options)
    this.name = 'ConsoleServiceError'
    this.kind = info.kind
    this.status = info.status
    this.code = info.code ?? null
    this.errorType =
      typeof info.errorType === 'string' && info.errorType.trim().length > 0
        ? info.errorType.trim()
        : null
    this.elapsedMs =
      typeof info.elapsedMs === 'number' &&
      Number.isFinite(info.elapsedMs) &&
      info.elapsedMs >= 0
        ? info.elapsedMs
        : null
    this.retryAfterSeconds = info.retryAfterSeconds ?? null
    this.outcomeUnknown = Boolean(info.outcomeUnknown)
    this.conflictGeneration = isValidGeneration(info.conflictGeneration)
      ? info.conflictGeneration
      : null
  }
}

// ---------------------------------------------------------------------------
// F3 应用 API 密钥管理领域契约（/api/keys*）
// ---------------------------------------------------------------------------

export type ApiKeyRouteId = 'web' | 'codex'

export interface ApiKeyUsageSummary {
  totalCalls: number
  successCalls: number
  failedCalls: number
}

export interface ApiKeyRecord {
  id: string
  name: string
  keyPrefix: string
  enabled: boolean
  /**
   * 允许渠道三态（严禁混淆）：
   * - `null`：全部保留渠道；
   * - 非空数组：限定指定渠道集合；
   * - `[]`：历史零可用授权（绝不归一为 null）。
   */
  allowedChannels: string[] | null
  /** 可选 ChatGPT 执行线路白名单（`null` 表示不限线路自动分流） */
  allowedRoutes: ApiKeyRouteId[] | null
  ipAllow: string[]
  ipDeny: string[]
  createdAt: string
  rotatedAt: string | null
  lastUsedAt: string | null
  usageSummary: ApiKeyUsageSummary
}

export interface ApiKeyListSnapshot {
  items: ApiKeyRecord[]
  /** 密钥域乐观并发版本（0 合法） */
  generation: number | null
}

export interface ApiKeyWriteControlInput {
  /** 冻结的密钥域乐观并发版本（0 合法；缺失或非法由前端本地阻断） */
  expectedGeneration: number
  idempotencyKey?: string
}

export interface ApiKeyCreateInput extends ApiKeyWriteControlInput {
  name?: string
  enabled?: boolean
  allowedChannels?: string[] | null
  allowedRoutes?: ApiKeyRouteId[] | null
  ipAllow?: string[]
  ipDeny?: string[]
}

export interface ApiKeyUpdateInput extends ApiKeyWriteControlInput {
  name?: string
  enabled?: boolean
  allowedChannels?: string[] | null
  allowedRoutes?: ApiKeyRouteId[] | null
  ipAllow?: string[]
  ipDeny?: string[]
}

export interface ApiKeyMutationResult {
  item: ApiKeyRecord | null
  items: ApiKeyRecord[]
  /** 仅首次签发或轮换成功且响应携带非空顶层 key 时有值；绝不进 Query 缓存或持久化存储 */
  key: string | null
  generation: number
  currentGeneration: number
  previousGeneration: number
  idempotent: boolean
  degraded: boolean
}

export interface ApiKeyDeleteResult {
  deleted: string
  items: ApiKeyRecord[]
  generation: number
  currentGeneration: number
  previousGeneration: number
  idempotent: boolean
  degraded: boolean
}

// ---------------------------------------------------------------------------
// F3 代理池与出口配置管理领域契约（/api/proxy* & /api/settings 代理切片）
// ---------------------------------------------------------------------------

export type ProxyGroupStrategy =
  | 'request_random'
  | 'round_robin'
  | 'time_window'

export type ProxyEgressMode = 'direct' | 'single_proxy'

export type ProxyClearanceMode = 'none' | 'manual' | 'flaresolverr'

export type SettingsApplyMode =
  | 'hot'
  | 'restart_required'
  | 'rolled_back'
  | 'degraded'

export interface ProxyNodeRecord {
  id: string
  name: string
  /** 脱敏后的代理 URL（含凭据时由后端掩码为 [REDACTED]@），绝不存放原始密码 */
  url: string
  enabled: boolean
  /** 节点生图并发上限：0 表示不限，1..10000（历史缺失字段读取默认 30） */
  imageConcurrencyLimit: number
  notes: string
}

export interface ProxyNodeInput {
  id?: string
  name?: string
  url: string
  enabled: boolean
  /** 节点生图并发上限：0 表示不限，1..10000（新建显式传 30） */
  imageConcurrencyLimit: number
  notes?: string
}

export interface ProxyGroupRecord {
  id: string
  name: string
  strategy: ProxyGroupStrategy
  rotationIntervalMinutes: number
  enabled: boolean
  notes: string
  nodes: ProxyNodeRecord[]
}

export interface ProxyGroupsListSnapshot {
  groups: ProxyGroupRecord[]
  /** 同快照 proxy 域乐观并发版本（0 合法；配置未装配时服务端省略 -> null） */
  generation: number | null
}

export interface ProxyProfileRecord {
  id: string
  name: string
  /** 脱敏后的代理 URL（对应服务端 proxy 字段，含凭据时由后端掩码为 [REDACTED]@） */
  proxy: string
  noProxy: string
  enabled: boolean
  notes: string
}

export interface ProxyProfilesListSnapshot {
  profiles: ProxyProfileRecord[]
  /** 同快照 proxy 域乐观并发版本（0 合法；配置未装配时服务端省略 -> null） */
  generation: number | null
}

export interface ProxyWriteControlInput {
  /** 冻结的对应域乐观并发版本（proxy 域与 settings 域严格独立；0 合法） */
  expectedGeneration: number
  idempotencyKey?: string
}

export interface ProxyGroupSaveInput extends ProxyWriteControlInput {
  id?: string
  name: string
  strategy: ProxyGroupStrategy
  rotationIntervalMinutes: number
  enabled: boolean
  notes: string
  nodes: ProxyNodeInput[]
  createOnly?: boolean
}

export interface ProxyGroupSaveResult {
  group: ProxyGroupRecord | null
  groups: ProxyGroupRecord[]
  profiles: ProxyProfileRecord[]
  generation: number
  previousGeneration: number
  idempotent: boolean
  degraded: boolean
}

export interface ProxyGroupDeleteResult {
  deleted: string
  groups: ProxyGroupRecord[]
  profiles: ProxyProfileRecord[]
  generation: number
  previousGeneration: number
  idempotent: boolean
  degraded: boolean
}

export interface ProxyProfileSaveInput extends ProxyWriteControlInput {
  id?: string
  name: string
  proxy: string
  noProxy?: string
  enabled: boolean
  notes?: string
  createOnly?: boolean
}

export interface ProxyProfileSaveResult {
  profile: ProxyProfileRecord | null
  profiles: ProxyProfileRecord[]
  groups: ProxyGroupRecord[]
  generation: number
  previousGeneration: number
  idempotent: boolean
  degraded: boolean
}

export interface ProxyProfileDeleteResult {
  deleted: string
  profiles: ProxyProfileRecord[]
  groups: ProxyGroupRecord[]
  generation: number
  previousGeneration: number
  idempotent: boolean
  degraded: boolean
}

export interface ProxyPublicClearanceSettings {
  enabled: boolean
  mode: ProxyClearanceMode
  hasCfClearance: boolean
  hasCfCookies: boolean
  hasFlaresolverrUrl: boolean
  hasUserAgent: boolean
  refreshInterval: number
  timeoutSec: number
}

export interface ProxyPublicRuntimeConfig {
  enabled: boolean
  egressMode: ProxyEgressMode
  hasProxy: boolean
  maskedProxyUrl: string
  hasResourceProxy: boolean
  maskedResourceProxyUrl: string
  skipSslVerify: boolean
  resetSessionStatusCodes: number[]
  clearance: ProxyPublicClearanceSettings
}

export interface ProxyPublicNodeHealth {
  id: string
  name: string
  enabled: boolean
  hasUrl: boolean
  maskedUrl: string
  imageConcurrencyLimit: number
  lastLatencyMs: number | null
  failCount: number
  lastError: string | null
  lastCheckedAt: string | null
  lastErrorAt: string | null
  cooldownUntil: string | null
}

export interface ProxyPublicGroupView {
  id: string
  name: string
  enabled: boolean
  strategy: ProxyGroupStrategy
  rotationIntervalMinutes: number
  notes: string
  nodes: ProxyPublicNodeHealth[]
}

export interface ProxyPublicNamedProfileView {
  id: string
  name: string
  enabled: boolean
  hasProxy: boolean
  maskedUrl: string
  notes: string
}

export interface ProxyPublicAccountGroupView {
  id: string
  enabled: boolean
  hasProxy: boolean
  maskedProxy: string
  proxyGroupId: string
}

export interface ProxyAggregateSnapshot {
  defaultRef: string
  fallbackRef: string
  hasDefaultProxy: boolean
  hasFallbackProxy: boolean
  groups: ProxyPublicGroupView[]
  namedProfiles: ProxyPublicNamedProfileView[]
  accountGroups: ProxyPublicAccountGroupView[]
  runtime: ProxyPublicRuntimeConfig
}

export interface ProxyRuntimeStatusView {
  enabled: boolean
  egressMode: string
  egressKey: string
  egressLabel: string
  proxySource: string
  hasProxy: boolean
  imageConcurrencyLimit: number
  skipSslVerify: boolean
  clearanceEnabled: boolean
  clearanceMode: ProxyClearanceMode
  hasClearanceBundle: boolean
  cachedClearanceHosts: string[]
}

export interface ProxyRuntimeSnapshot {
  runtime: ProxyPublicRuntimeConfig
  status: ProxyRuntimeStatusView
}

export interface ProxyTestInput {
  /** 直接探测完整代理地址（禁止含 [REDACTED]@ 脱敏占位） */
  proxyUrl?: string
  /** 探测已保存命名代理配置 ID */
  profileId?: string
  /** 探测已保存代理组 ID（省略 nodeId 时取首个已启用节点） */
  groupId?: string
  /** 与 groupId 搭配使用的节点 ID */
  nodeId?: string
  /** 探测当前系统默认出口（仅支持 default） */
  egress?: 'default'
  /** 可选探测目标地址（仅允许 http:// 或 https://） */
  targetUrl?: string
  /** 可选探测超时毫秒数（1000..15000，默认 8000） */
  timeoutMs?: number
}

export interface ProxyTestResult {
  reachable: boolean
  status: number
  latencyMs: number
  maskedProxy: string
  reason: string
  checkedAt: string
}

export interface ProxySettingsRuntimeClearanceSlice {
  enabled: boolean
  mode: ProxyClearanceMode
  hasCfClearance: boolean
  hasCfCookies: boolean
  refreshInterval: number | null
  timeoutSec: number | null
  warmUpOnStart: boolean
}

export interface ProxySettingsRuntimeSlice {
  enabled: boolean
  egressMode: ProxyEgressMode
  hasProxy: boolean
  /** 脱敏后的运行时代理 URL，绝不含明文口令 */
  proxyUrl: string
  hasResourceProxy: boolean
  /** 脱敏后的资源拉取代理 URL，绝不含明文口令 */
  resourceProxyUrl: string
  skipSslVerify: boolean
  resetSessionStatusCodes: number[]
  clearance: ProxySettingsRuntimeClearanceSlice | null
}

export interface ProxySettingsSnapshot {
  /** 默认出口配置（空串表示未设置，与显式 'direct' 含义不同） */
  proxy: string
  /** 备用出口配置（空串表示关闭，与显式 'direct' 含义不同） */
  fallbackProxy: string
  hasProxy: boolean
  hasFallbackProxy: boolean
  /** 仅用于展示提示：顶层 proxy 为空时旧 basic.proxy 脱敏值（绝不含明文口令） */
  legacyBasicProxy: string
  proxyRuntime: ProxySettingsRuntimeSlice | null
  /** settings 域乐观并发版本（与 proxy 域版本严格独立；0 合法） */
  generation: number | null
}

export interface ProxySettingsUpdateInput extends ProxyWriteControlInput {
  proxy?: string
  fallbackProxy?: string
}

export interface ProxySettingsUpdateResult {
  proxy: string
  fallbackProxy: string
  hasProxy: boolean
  hasFallbackProxy: boolean
  legacyBasicProxy: string
  proxyRuntime: ProxySettingsRuntimeSlice | null
  generation: number
  previousGeneration: number
  applyMode: SettingsApplyMode
  idempotent: boolean
  degraded: boolean
}

// ---------------------------------------------------------------------------
// F4 受控同源私有媒体二进制读取契约（/images/* & /image-thumbnails/*）
// ---------------------------------------------------------------------------

export type PrivateMediaPriorityKind = 'thumbnail' | 'original'

export interface FetchPrivateMediaOptions {
  /** 并发优先级通道：thumbnail 默认最大并发 6；original 独立高优通道不被大量缩略图饿死 */
  kind?: PrivateMediaPriorityKind
  /** 主 URL 含未编码特殊字符或被拒绝时的受控逻辑路径回落（如由 rel 经 buildPrivateMediaLogicalPathFromRel 构造） */
  fallbackLogicalPath?: string | null
  signal?: AbortSignal
}

export interface PrivateMediaBlobResult {
  blob: Blob
  objectUrl: string
  contentType: string
  size: number
  /** 幂等释放当前 Object URL 并从全局活跃集合移除 */
  revoke: () => void
}

// ---------------------------------------------------------------------------
// F4 系统日志与运行日志领域契约（/api/logs、/api/logs/delete、/api/runtime-logs）
// ---------------------------------------------------------------------------

export type SystemLogsScope = 'sql' | 'window'

export interface SystemLogsQuery {
  /** 日志类型：call / account / all（传 all 或省略时 API 不传 type 参数） */
  type?: string
  channel?: string
  status?: string
  endpoint?: string
  model?: string
  account?: string
  conversationId?: string
  search?: string
  startDate?: string
  endDate?: string
  limit?: number
  offset?: number
}

export interface SystemLogDetail {
  endpoint?: string
  model?: string
  status?: string
  statusCode?: number | null
  httpStatus?: number | null
  durationMs?: number | null
  elapsedMs?: number | null
  taskId?: string
  channel?: string
  channelId?: string
  callerKind?: string
  apiKeyId?: string
  keyId?: string
  keyName?: string
  identityId?: string
  accountId?: string
  accountEmail?: string
  conversationId?: string
  line?: string
  lineId?: string
  operation?: string
  requestId?: string
  traceId?: string
  upstreamId?: string
  proxySource?: string
  proxyHash?: string
  egressKey?: string
  egressLabel?: string
  proxyGroupId?: string
  proxyNodeId?: string
  proxyNodeName?: string
  imageEgressLimit?: string
  hasProxy?: boolean | null
  egressMode?: string
  stage?: string
  error?: string
  errorCode?: string
  failureCode?: string
  reason?: string
  rawUpstreamMessage?: string
  upstreamMessagePreview?: string
  upstreamErrorType?: string
  upstreamRequestId?: string
  requestText?: string
  requestTextFull?: string
  requestTextTruncated?: boolean
  requestShape?: string
  startedAt?: string
  endedAt?: string
  requestedCount?: number | null
  succeededCount?: number | null
  outboundCount?: number | null
  retryAfterSecs?: number | null
  recoveredOnStartup?: boolean
  recoveredVia?: string
  canResumePoll?: boolean
  toolInvoked?: boolean | null
  blocked?: boolean | null
  urls?: string[]
  timeline?: Array<Record<string, unknown>>
  extra?: Record<string, unknown>
}

export interface SystemLogItem {
  /** 仅当服务端返回真实非空 id 时有值；缺失为 null，严禁使用前端占位键发起删除 */
  id: string | null
  /** 明确标识该行是否具备服务端真实可删 ID */
  hasServerId: boolean
  /** 仅用于前端列表渲染的稳定行键（绝不可提交给 /api/logs/delete） */
  rowKey: string
  timestamp: string
  type: string
  channel: string
  status: string
  endpoint: string
  model: string
  account: string
  accountId: string
  conversationId: string
  durationMs: number | null
  summary: string
  detail: SystemLogDetail
  /** 仅供当前页脱敏 JSON 导出使用的当前视图内存副本（已剔除敏感凭据与裁决令牌） */
  rawWireItem: Record<string, unknown>
}

export interface SystemLogsFacets {
  statuses: Record<string, number>
  endpoints: Record<string, number>
  models: Record<string, number>
  accounts: Record<string, number>
}

export interface SystemLogsStats {
  total: number
  success: number
  failed: number
  limited: number
  image: number
}

export interface SystemLogsResponse {
  items: SystemLogItem[]
  total: number
  limit: number
  offset: number
  hasMore: boolean
  facets: SystemLogsFacets
  stats: SystemLogsStats
  facetsScope: SystemLogsScope
  statsScope: SystemLogsScope
  totalScope: SystemLogsScope
}

export interface SystemLogsDeleteInput {
  /** 必须为真实服务端日志 ID 非空数组 */
  ids: string[]
  expectedGeneration?: number
  idempotencyKey?: string
}

export interface SystemLogsDeleteResult {
  removed: number
  generation: number
  currentGeneration: number
  previousGeneration: number
  idempotent: boolean
  degraded: boolean
  snapshotId?: string
}

export type RuntimeLogLevel = 'debug' | 'info' | 'warning' | 'error'

export interface RuntimeLogsQuery {
  level?: RuntimeLogLevel | 'all' | ''
  source?: string
  search?: string
  limit?: number
  offset?: number
}

export interface RuntimeLogItem {
  id: string
  time: string
  level: string
  message: string
  source: string
}

export interface RuntimeLogsSources {
  memory: boolean
  files: string[]
}

export interface RuntimeLogsResponse {
  items: RuntimeLogItem[]
  total: number
  limit: number
  offset: number
  sources: RuntimeLogsSources
  /** Go 进程内存环形缓冲区固定上限（1000 条） */
  memoryCapacity: number
}

// ---------------------------------------------------------------------------
// C04 统一调用日志与历史请求链路领域契约（/api/calls、/api/calls/{id}、/api/calls/delete）
// ---------------------------------------------------------------------------

export type CallFinalStatus =
  | 'succeeded'
  | 'partial'
  | 'pending_verification'
  | 'rate_limited'
  | 'failed'
  | 'cancelled'
  | 'unknown'

export type CallIdempotencyOutcome =
  | 'none'
  | 'created'
  | 'replayed'
  | 'conflict'
  | 'in_progress'
  | 'pending_verification'

export type CallOperationFilter =
  | 'all'
  | 'models'
  | 'generate'
  | 'edit'
  | 'image'

export type CallCallerKind = 'api_key' | 'anonymous'

export type CallTaskCorrelationStatus =
  | 'none'
  | 'linked'
  | 'not_found'
  | 'conflict_rejected'

export interface CallCaptureHealth {
  enqueued: number
  flushed: number
  droppedFull: number
  droppedWriteFailed: number
  droppedPaused: number
  queueDepth: number
  queueCapacity: number
  degraded: boolean
  firstDegradedAtMs?: number
  lastDegradedAtMs?: number
}

export interface CallRecordsSummary {
  total: number
  succeeded: number
  partial: number
  pendingVerification: number
  rateLimited: number
  failed: number
  cancelled: number
  unknown: number
}

export interface CallRecordSummary {
  seqId: number
  callId: string
  instanceGeneration: number
  requestId: string
  traceId: string
  endpoint: string
  method: string
  operation: string
  callerKind: CallCallerKind
  apiKeyId: string
  apiKeyName: string
  channelId: string
  lineId: string
  model: string
  accountId: string
  accountLabel: string
  taskId: string
  idempotencyOutcome: CallIdempotencyOutcome
  httpStatus: number
  finalStatus: CallFinalStatus
  taskFinalStatus?: string
  errorCode: string
  errorStage: string
  summary: string
  startedAtMs: number
  endedAtMs: number
  durationMs: number
  requestedCount: number
  succeededCount: number
  outboundAttempts: number
  hasImages: boolean
  stagesTruncated: boolean
  snapshotTruncated: boolean
}

export interface CallRecordsListQuery {
  operation?: 'models' | 'generate' | 'edit' | 'image'
  channel?: AccountChannel
  line?: string
  status?: CallFinalStatus
  httpStatus?: number
  minDurationMs?: number
  model?: string
  callId?: string
  requestId?: string
  traceId?: string
  taskId?: string
  apiKeyId?: string
  accountId?: string
  q?: string
  startMs?: number
  endMs?: number
  includePreviousGenerations?: boolean
  page?: number
  pageSize?: number
}

export interface CallRecordsListResult {
  items: CallRecordSummary[]
  total: number
  page: number
  pageSize: number
  summary: CallRecordsSummary
  captureHealth: CallCaptureHealth
  consoleGeneration: number
  asOf: number
}

export interface CallTraceStageSpan {
  stage: string
  status: string
  startOffsetMs: number | null
  endOffsetMs: number | null
  durationMs: number | null
  reason?: string
  incomplete: boolean
  inProgress: boolean
}

export interface CallTraceSubEvent {
  parentStage: string
  subStage: string
  status: string
  count: number
  startOffsetMs: number | null
  endOffsetMs: number | null
  durationMs: number | null
  firstDurationMs: number | null
  lastDurationMs: number | null
  reason?: string
}

export interface CallTraceSnapshot {
  spans: CallTraceStageSpan[]
  subEvents: CallTraceSubEvent[]
  stagesTruncated: boolean
}

export interface CallRequestParamsSnapshot {
  model?: string
  operation?: string
  size?: string
  quality?: string
  responseFormat?: string
  n?: number
  inputImageCount?: number
  hasMask?: boolean
}

export interface CallRequestSnapshot {
  headers: Record<string, string>
  clientCategory: string
  idempotencyKeyPresent: boolean
  params: CallRequestParamsSnapshot
}

export interface CallResponseSnapshot {
  httpStatus: number
  headers: Record<string, string>
  errorCode?: string
  errorType?: string
  errorMessage?: string
}

export interface CallLinkedTaskImage {
  rel: string
  url: string
  thumbnailUrl: string
  width?: number
  height?: number
  sizeBytes?: number
  mimeType?: string
  replicaStatus?: string
  localAvailable?: boolean
  remoteSynced?: boolean
}

export interface CallLinkedTaskRecoveryEvent {
  ts: string
  source: string
  outcome: string
  detail?: string
}

export interface CallLinkedTaskSummary {
  taskId: string
  status: string
  channelId: string
  lineId: string
  operation: string
  model: string
  executionDurationMs: number | null
  requestedCount: number
  succeededCount: number
  createdAt?: string
  finishedAt?: string
  errorCode?: string
  errorMessage?: string
  recoverySource?: string
  settlementStatus?: string
  pendingVerification: boolean
  images: CallLinkedTaskImage[]
  recoveryEvents: CallLinkedTaskRecoveryEvent[]
}

export interface CallRecordDetailMeta {
  proxySource?: string
  source: string
  snapshotTruncated: boolean
  stagesTruncated: boolean
}

export interface CallRecordDetail {
  call: CallRecordSummary
  request: CallRequestSnapshot
  response: CallResponseSnapshot
  trace: CallTraceSnapshot
  meta: CallRecordDetailMeta
  taskCorrelationStatus: CallTaskCorrelationStatus
  relatedCallIds: string[]
  task: CallLinkedTaskSummary | null
}

export interface CallRecordsDeleteInput {
  callIds?: string[]
  beforeMs?: number
  idempotencyKey?: string
}

export interface CallRecordsDeleteResult {
  removed: number
  scope: string
  untouchedDomains: string[]
}

// ---------------------------------------------------------------------------
// F4 图片任务列表与详情领域契约（/api/image-tasks、/api/image-tasks/{id}）
// ---------------------------------------------------------------------------

export type ImageTaskStatus =
  | 'submitting'
  | 'pending_verification'
  | 'result_saved'
  | 'succeeded'
  | 'failed'

export type ImageTaskSettlementState =
  | 'settled'
  | 'pending_settlement'
  | 'not_succeeded'
  | 'conflict'
  | 'unknown'

export interface ImageTasksQuery {
  channel?: string
  status?: ImageTaskStatus | 'all' | ''
  startDate?: string
  endDate?: string
  taskId?: string
  page?: number
  pageSize?: 20 | 50 | 100 | 200 | 500
}

export interface ImageTaskStorageSummary {
  total: number
  localAvailable: number
  stagingAvailable: number
  webdavAvailable: number
  pendingSync: number
  syncFailed: number
  expired: number
  unavailable: number
}

export interface ImageTaskSummaryItem {
  taskId: string
  createdAt: number
  updatedAt: number
  operation: string
  channelId: string
  lineId: string
  model: string
  callerKind: string
  callerLabel: string
  status: ImageTaskStatus | string
  requestedCount: number
  succeededCount: number
  elapsedMs: number
  generationState: string
  settlementState: string
  storageSummary: ImageTaskStorageSummary
  recoveryState: string
  recoveryReasonCode: string
}

export interface ImageTasksListResponse {
  items: ImageTaskSummaryItem[]
  total: number
  page: number
  pageSize: 20 | 50 | 100 | 200 | 500
  asOf: string
}

/**
 * 单个图片任务详情主体（显式不含 resolutionToken，解析层强制剥离，绝不透传至 UI/缓存/交接）。
 */
export interface ImageTaskDetailItem extends ImageTaskSummaryItem {
  accountAlias: string
  errorCode: string
  errorHttpStatus: number | null
}

export interface ImageTaskArtifactItem {
  /** 真实零基产物序号（含 0，严禁用数组下标代替） */
  imageIndex: number
  rel: string
  url: string
  thumbnailUrl: string
  mimeType: string
  size: number | null
  width: number | null
  height: number | null
  storageMode: string
  replicaStatus: string
  readable: boolean
  statusCode: string
  /** 兼容 resolveReplicaState 的副本标志（与 localAvailable / webdavAvailable 同源） */
  local: boolean
  webdav: boolean
  localAvailable: boolean
  webdavAvailable: boolean
  stagingAvailable: boolean
  expired: boolean
  localExpired: boolean
  remoteExpired: boolean
  remoteExpiresInSeconds: number | null
  webdavNodeId: string
  webdavNodeDisabled: boolean
  lastSyncError: string
}

export interface ImageTaskSettlementView {
  state: ImageTaskSettlementState
  taskUsageRecorded: boolean
  dedupUsageSettled: boolean
  usageEntryPresent: boolean
  usageEntryAggregatedOrPruned: boolean
  settledCount: number
}

export interface ImageTaskRecoveryView {
  state: string
  reasonCode: string
  canAutoRecover: boolean
  externalAttempts: number
  maxExternalAttempts: number
  localAttempts: number
  nextAttemptAt: number
  deadlineAt: number
  source: string
}

export interface ImageTaskRelatedLogItem {
  id: string
  time: string
  statusCode: number
  statusBucket: string
  endpoint: string
  channelId: string
  model: string
  errorCode: string
  summary: string
}

export interface ImageTaskRelatedLogsView {
  items: ImageTaskRelatedLogItem[]
  truncated: boolean
}

export interface ImageTaskDetailResponse {
  item: ImageTaskDetailItem
  artifacts: ImageTaskArtifactItem[]
  settlement: ImageTaskSettlementView
  recovery: ImageTaskRecoveryView
  relatedLogs: ImageTaskRelatedLogsView
  asOf: string
}

// ---------------------------------------------------------------------------
// F4 图库、单图标签与多副本存储运维领域契约（/api/images* & /api/settings 节点切片）
// ---------------------------------------------------------------------------

export type GalleryMediaType = 'all' | 'image' | 'video' | 'music'

export type GalleryReplicaStatus =
  | 'available'
  | 'missing_local'
  | 'pending_sync'
  | 'synced'
  | 'sync_failed'
  | 'expired'

export interface GalleryImagesQuery {
  channel?: string
  startDate?: string
  endDate?: string
  search?: string
  tag?: string
  mediaType?: GalleryMediaType
  /** 必须为正整数（禁止 0 全量拉取），控制台默认 24 / 48 / 96 */
  limit: number
  offset?: number
}

export interface GalleryCounts {
  all: number
  image: number
  video: number
  music: number
}

export interface GalleryImageItem {
  rel: string
  path: string
  name: string
  filename: string
  type: GalleryMediaType
  storage: string
  createdAt: string
  date: string
  mtime: number
  size: number
  width: number | null
  height: number | null
  sha256: string
  url: string
  thumbnailUrl: string
  tags: string[]
  channelId: string
  model: string
  operation: string
  taskId: string
  callId: string
  traceId: string
  local: boolean
  webdav: boolean
  stagingAvailable: boolean
  expired: boolean
  localExpired: boolean
  remoteExpired: boolean
  expiresInSeconds: number | null
  remoteExpiresInSeconds: number | null
  firstVerifiedAt: string
  webdavNodeId: string
  webdavNodeDisabled: boolean
  replicaStatus: GalleryReplicaStatus | string
  lastSyncError: string
}

export interface GalleryGroupItem {
  date: string
  items: GalleryImageItem[]
}

export interface GalleryImagesResponse {
  items: GalleryImageItem[]
  groups: GalleryGroupItem[]
  total: number
  totalSize: number
  counts: GalleryCounts
  mediaType: GalleryMediaType
  limit: number
  offset: number
  hasMore: boolean
  page: number
  pageSize: number
  pageCount: number
  retentionDays: number
}

export interface GalleryTagsResponse {
  tags: string[]
}

export interface GalleryUpdateTagsInput {
  /** 目标图片真实相对路径 rel */
  path: string
  /** 全量替换后的标签集合（空数组 [] 表示清空标签） */
  tags: string[]
  expectedGeneration?: number
  idempotencyKey?: string
}

export interface GalleryUpdateTagsResult {
  ok: true
  tags: string[]
  generation: number
  currentGeneration: number
  previousGeneration: number
  idempotent: boolean
  degraded: boolean
  snapshotId?: string
}

/** 仅数据层与契约层覆覆盖全局删标签，单图编辑 UI 严禁暴露此入口 */
export interface GalleryDeleteGlobalTagInput {
  tag: string
  expectedGeneration?: number
  idempotencyKey?: string
}

export interface GalleryDeleteGlobalTagResult {
  ok: true
  removedFrom: number
  generation: number
  currentGeneration: number
  previousGeneration: number
  idempotent: boolean
  degraded: boolean
  snapshotId?: string
}

export interface ImageStorageSummary {
  diskTotalMb: number
  diskUsedMb: number
  diskFreeMb: number
  imageCount: number
  imageSizeMb: number
  imageSizeBytes: number
  /** 可选 SQL 全目录计数（含仅远端 WebDAV 条目），未返回时为 null */
  catalogCount: number | null
}

export interface ImageStorageNodeItem {
  id: string
  name: string
  enabled: boolean
}

/** 独立只读 `/api/settings` 白名单投影（仅含 default_node_id 与 nodes[id/name/enabled]） */
export interface ImageStorageNodesSnapshot {
  defaultNodeId: string
  nodes: ImageStorageNodeItem[]
  generation: number | null
}

export interface StorageSyncErrorItem {
  jobId: string
  rel: string
  nodeId: string
  sourceKind: string
  batchId: string
  status: string
  attempts: number
  maxAttempts: number
  lastError: string
  updatedAt: number
}

export interface StorageSyncStatusSnapshot {
  paused: boolean
  total: number
  pending: number
  running: number
  cleanupStaging: number
  succeeded: number
  failed: number
  pausedNodeDisabled: number
  activeBatchId: string
  batchTotal: number
  batchSucceeded: number
  batchFailed: number
  batchPending: number
  recentErrors: StorageSyncErrorItem[]
}

export interface StorageSyncHistoryInput {
  nodeId?: string
}

export interface StorageSyncHistoryResult {
  ok: true
  batchId: string
  nodeId: string
  scanned: number
  enqueued: number
  skippedAlreadySynced: number
  skippedAlreadyQueued: number
  skippedNoLocal: number
  skippedUnowned: number
  skippedExpired: number
  skippedOtherNode: number
  /** 可选同步审计操作 ID（供 J10 跳转 `/task-logs` 精确定位） */
  operationId?: string
}

/**
 * 补传失败重试强制不相交判别联合类型：
 * 杜绝按作业/按图片过滤空数组后静默扩大为全量重试。
 */
export type StorageSyncRetryInput =
  | { mode: 'jobs'; jobIds: string[] }
  | { mode: 'rels'; rels: string[] }
  | { mode: 'all'; confirmAll: true }

export interface StorageSyncRetryResult {
  ok: true
  retried: number
  /** 可选同步审计操作 ID（供 J10 跳转 `/task-logs` 精确定位） */
  operationId?: string
}

// ---------------------------------------------------------------------------
// C05 独立存储管理：存储后端信息、WebDAV 节点配置与连通探测、同步作业分页队列
// ---------------------------------------------------------------------------

export interface StorageInfoPoolStats {
  openConnections: number | null
  inUse: number | null
  idle: number | null
  maxOpenConnections: number | null
  waitCount: number | null
  waitDurationMs: number | null
}

export interface StorageInfoSnapshot {
  backendType: string
  ok: boolean
  status: string
  reason: string | null
  schemaVersion: number | null
  serverVersion: string | null
  businessStorageReady: boolean | null
  maintenance: boolean
  maintenanceReason: string | null
  unreadyDomains: string[]
  pool: StorageInfoPoolStats | null
}

export interface WebdavNodeTestInput {
  nodeId?: string
  url?: string
  rootPath?: string
  username?: string
  /** 仅提供新明文密码时传参；留空则由服务端在严格同源条件下沿用已保存密码 */
  password?: string
}

export interface WebdavNodeTestResult {
  ok: boolean
  statusCode: number
  rootExists: boolean
  latencyMs: number
  message: string
}

export type MediaSyncJobStatus =
  | 'pending'
  | 'running'
  | 'cleanup_staging'
  | 'succeeded'
  | 'failed'
  | 'paused_node_disabled'

export type MediaSyncJobSourceKind = 'local' | 'staging'

export interface MediaSyncJobsQuery {
  status?: MediaSyncJobStatus | string
  nodeId?: string
  batchId?: string
  rel?: string
  sourceKind?: MediaSyncJobSourceKind
  q?: string
  page?: number
  pageSize?: 50 | 100 | 200 | number
}

export interface MediaSyncJobItem {
  jobId: string
  rel: string
  nodeId: string
  sourceKind: MediaSyncJobSourceKind
  batchId: string
  status: MediaSyncJobStatus
  attempts: number
  maxAttempts: number
  lastError: string
  createdAt: number
  updatedAt: number
}

export interface MediaSyncBatchSummary {
  batchId: string
  nodeId: string
  total: number
  pending: number
  succeeded: number
  failed: number
  pausedNodeDisabled: number
  latestUpdatedAt: number
}

export interface MediaSyncJobsSummary {
  total: number
  pending: number
  running: number
  cleanupStaging: number
  succeeded: number
  failed: number
  pausedNodeDisabled: number
}

export interface MediaSyncJobsListResult {
  items: MediaSyncJobItem[]
  total: number
  page: number
  pageSize: number
  hasMore: boolean
  summary: MediaSyncJobsSummary
  batches: MediaSyncBatchSummary[]
}

export type ImageStorageMode = 'local' | 'both' | 'webdav'

export interface ImageStorageWebdavNodeConfig {
  id: string
  name: string
  url: string
  rootPath: string
  username: string
  /** 仅标记服务端是否已配置密码，永不携带明文密码 */
  hasPassword: boolean
  enabled: boolean
}

export interface ImageStorageSettingsSnapshot {
  mode: ImageStorageMode
  enabled: boolean
  defaultNodeId: string
  publicBaseUrl: string
  localRetentionDays: number
  webdavRetentionDays: number
  thumbnailRetentionDays: number
  webdavAutoCleanup: boolean
  nodes: ImageStorageWebdavNodeConfig[]
  generation: number | null
}

export interface ImageStorageWebdavNodeUpdateInput {
  id: string
  name: string
  url: string
  rootPath: string
  username: string
  /** 仅管理员输入新明文密码时传递；留空省略，绝不传递哨兵占位符或 has_password */
  password?: string
  enabled: boolean
}

export interface ImageStorageSettingsUpdateInput {
  mode: ImageStorageMode
  enabled: boolean
  defaultNodeId: string
  publicBaseUrl: string
  localRetentionDays: number
  webdavRetentionDays: number
  thumbnailRetentionDays: number
  webdavAutoCleanup: boolean
  nodes: ImageStorageWebdavNodeUpdateInput[]
  expectedGeneration: number
  idempotencyKey: string
}

export interface ImageStorageSettingsUpdateResult
  extends Omit<ImageStorageSettingsSnapshot, 'generation'> {
  generation: number
  previousGeneration: number
  applyMode: SettingsApplyMode
  idempotent: boolean
  degraded: boolean
}

export interface StorageReconcileInput {
  verifyRemote: boolean
  nodeId?: string
}

/**
 * 副本核验结果：暂存与远端字段在服务端未返回时保持 null，严禁将缺失字段伪造为 0 通过。
 */
export interface StorageReconcileResult {
  ok: true
  available: number
  missing: number
  stagingAvailable: number | null
  stagingMissing: number | null
  remoteScanned: number | null
  remoteVerified: number | null
  remoteMissing: number | null
  remoteMismatch: number | null
  remoteSkippedDisabled: number | null
  remoteErrors: number | null
}

export interface LocalRetentionReport {
  scanned: number
  removed: number
  protectedUnsynced: number
  skippedNoTimestamp: number
  errors: number
  freedBytes: number
}

export interface RemoteRetentionReport {
  enabled: boolean
  scanned: number
  candidates: number
  removed: number
  skippedDisabled: number
  skippedNoVerifiedAt: number
  protectedUnowned: number
  protectedInFlight: number
  protectedMismatch: number
  errors: number
  freedBytes: number
}

export interface ThumbnailCleanupResult {
  scanned: number
  removed: number
  errors: number
  freedBytes: number
}

export interface StorageRetentionRunResult {
  ok: true
  runAt: string
  local: LocalRetentionReport
  remote: RemoteRetentionReport
  thumbnails: ThumbnailCleanupResult
}

// ---------------------------------------------------------------------------
// F4 实时模型目录、管理员单图诊断与待核验条件裁决契约
// ---------------------------------------------------------------------------

export type ModelCatalogLineStatus =
  | 'ready'
  | 'unconfigured'
  | 'unavailable'
  | 'disabled'

export interface ModelCatalogLineItem {
  channelId: AccountChannel
  lineId: AccountRouteLine
  enabled: boolean
  wired: boolean
  status: ModelCatalogLineStatus
  configuredAccounts: number
  availableAccounts: number
  supportsImage: boolean
  supportsEdit: boolean
  models: string[]
}

export interface ModelCatalogSnapshot {
  object: 'model_catalog'
  openaiModelsEndpoint: '/v1/models'
  source: {
    image: 'runtime' | 'empty'
  }
  lines: ModelCatalogLineItem[]
  imageModels: string[]
  allModels: string[]
}

export interface DiagnosticImageInput {
  channelId: AccountChannel
  model: string
  operation: 'generate' | 'edit'
  prompt: string
  n: 1
  confirmQuotaConsumption: true
  size?: string
  quality?: string
  responseFormat?: 'b64_json' | 'url'
  /** 仅 operation === 'edit' 且 channelId === 'chatgpt' 时允许传入（保序 1–16 张） */
  images?: File[]
  /** 仅 operation === 'edit' 时可选传入，至多 1 张且尺寸须与首图一致 */
  mask?: File | null
  idempotencyKey?: string
}

export interface DiagnosticImageOutputItem {
  url?: string
  b64Json?: string
  rel?: string
  revisedPrompt?: string
}

export interface DiagnosticImageResult {
  taskId: string
  created: number
  channelId: string
  lineId: string
  model: string
  operation: 'generate' | 'edit'
  elapsedMs: number
  replayed: boolean
  savedRels: string[]
  proxySource: string
  callerKind: 'admin_diagnostic'
  images: DiagnosticImageOutputItem[]
}

export type PendingVerificationSource = 'image_task' | 'dedup_fact'

export interface PendingVerificationsQuery {
  taskId?: string
  channel?: string
  page?: number
  pageSize?: 20 | 50 | 100 | 200 | 500
}

export interface PendingVerificationListItem {
  taskId: string
  source: PendingVerificationSource
  callerKind: string
  callerLabel: string
  operation: string
  channelId: string
  lineId: string
  model: string
  accountAlias: string
  requestedCount: number
  outboundCount: number
  succeededCount: number
  status: string
  usageRecorded: boolean
  errorHttpStatus: number | null
  errorCode: string
  errorType: string
  errorMessage: string
  createdAt: number
  updatedAt: number
  elapsedMs: number
  recoveryState: string
  recoveryReasonCode: string
  /**
   * 仅在当前待核验列表视图内存中有效：
   * 严禁展示、复制、导出、持久化或传递至任务详情、URL、history 或跨页交接。
   */
  resolutionToken: string
}

export interface PendingVerificationsResponse {
  items: PendingVerificationListItem[]
  total: number
  page: number
  pageSize: 20 | 50 | 100 | 200 | 500
  asOf: string
}

/** 控制台人工裁决仅开放 confirm_failed 与 allow_retry，类型层面直接封禁 confirm_succeeded */
export type PendingVerificationConsoleAction = 'confirm_failed' | 'allow_retry'

export interface ResolvePendingVerificationInput {
  taskId: string
  action: PendingVerificationConsoleAction
  resolutionToken: string
  reason?: string
}

/** 裁决成功响应返回无令牌摘要，明确不可用返回的旧状态推断任务仍挂起 */
export interface ResolvedPendingVerificationSummary {
  taskId: string
  source: PendingVerificationSource
  callerKind: string
  callerLabel: string
  operation: string
  channelId: string
  lineId: string
  model: string
  accountAlias: string
  requestedCount: number
  outboundCount: number
  succeededCount: number
  status: string
  usageRecorded: boolean
  errorHttpStatus: number | null
  errorCode: string
  errorType: string
  errorMessage: string
  createdAt: number
  updatedAt: number
  elapsedMs: number
}

export interface ResolvePendingVerificationResult {
  item: ResolvedPendingVerificationSummary
}

export type AuthBootPhase =
  | 'idle'
  | 'checking'
  | 'setup_required'
  | 'setup_interrupted'
  | 'unauthenticated'
  | 'authenticated'
  | 'session_uncertain'
  | 'error'

export interface AuthSession {
  phase: AuthBootPhase
  authenticated: boolean
  sessionEpoch: number
  displayName: string
  version: string | null
  setup: SetupStatusSnapshot
  bootError: ConsoleErrorInfo | null
  uncertainReason: string | null
  sessionNotice: string | null
}

export interface LogoutResult {
  status: 'logged_out' | 'rejected' | 'unknown'
  error?: ConsoleErrorInfo
}

export interface ChangePasswordInput {
  currentPassword: string
  newPassword: string
}

export interface ConsoleAuthService {
  getSession: () => AuthSession
  subscribe: (listener: () => void) => () => void
  /** 初始化探测（合并并发；先查 /auth/setup，再查 /auth/status） */
  initialize: (options?: {
    force?: boolean
    signal?: AbortSignal
  }) => Promise<AuthSession>
  /** 重新核查安装状态（中断锁定、409 或结果未知后只读重检） */
  recheckSetup: (signal?: AbortSignal) => Promise<AuthSession>
  /** 重新核查会话状态（登出/改密结果未知后只读重检） */
  recheckSession: (signal?: AbortSignal) => Promise<AuthSession>
  /** 提交首次安装（仅真实模式提供；成功后不签发登录会话） */
  completeSetup?: (
    input: SetupSubmitInput,
    signal?: AbortSignal,
  ) => Promise<AuthSession>
  login: (password: string, signal?: AbortSignal) => Promise<AuthSession>
  /** 异步退出登录；拒绝、403 或超时绝不谎报已退出 */
  logout: () => Promise<LogoutResult>
  /** 修改管理员密码（仅真实模式提供） */
  changePassword?: (input: ChangePasswordInput) => Promise<void>
  /** 清除一次性会话通知 */
  clearNotice?: () => void
  /** 注册受保护请求 401 失效时的单次路由回调（每代次最多触发一次） */
  setUnauthorizedRedirectHandler?: (handler: (() => void) | null) => void
}

// ---------------------------------------------------------------------------
// C06 系统设置（基础 / 三渠道 / 图片错误提示）与独立全局访问控制（IP / 可信反代）
// ---------------------------------------------------------------------------

export type SettingsLogLevel = 'debug' | 'info' | 'warning' | 'error'

export type ImageUpscaleEngine = 'sharp_lanczos3' | 'pillow_lanczos'

export type ImageErrorMessageKey =
  | 'fallback'
  | 'quota'
  | 'no_account'
  | 'local_busy'
  | 'unsupported_model'
  | 'poll_timeout'
  | 'stream_interrupted'
  | 'connection_failed'
  | 'connection_timeout'
  | 'token_invalid'
  | 'text_reply'

export type ImageErrorMessagesMap = Record<ImageErrorMessageKey, string>

export interface ChatGPTChannelSettings {
  autoRemoveInvalid: boolean | null
  autoRemoveExhausted: boolean | null
  probeIntervalMinutes: number
}

export interface ManagedChannelSettings {
  enabled: boolean
  genTimeoutSec: number
  pollIntervalSec: number
  retryMaxAttempts: number
  defaultModel: string
  baseUrl: string
  creditsTtlMinutes: number
  autoRemoveInvalid: boolean | null
  autoRemoveExhausted: boolean | null
  probeIntervalMinutes: number
}

/**
 * 跨业务域只读摘要（仅供 C06 基础页展示当前状态与跳转引导，严禁从 C06 写回）。
 */
export interface SystemSettingsReadOnlySummaries {
  proxyDisplay: string
  hasProxy: boolean
  fallbackProxyDisplay: string
  hasFallbackProxy: boolean
  imageStorageMode: ImageStorageMode
  localRetentionDays: number
  webdavRetentionDays: number
  thumbnailRetentionDays: number
  ipAllowCount: number
  ipDenyCount: number
  trustedProxiesCount: number
}

export interface SystemSettingsSnapshot {
  /** settings 域乐观并发版本（0 合法；缺失或非法时为 null 禁止保存） */
  generation: number | null
  // --- 基础配置 ---
  baseUrl: string
  logRetentionDays: number
  imageAccountConcurrency: number
  imageUpscaleEnabled: boolean
  imageUpscaleEngine: ImageUpscaleEngine
  autoRemoveInvalidAccounts: boolean
  autoRemoveRateLimitedAccounts: boolean
  logLevels: SettingsLogLevel[]
  globalSystemPrompt: string
  sensitiveWords: string[]
  // --- ChatGPT 顶层热配置与出图节奏 ---
  imageModelName: string
  defaultUpstreamModelName: string
  imageCodexModel: string
  imageCodexImageModel: string
  imageCodexTimeoutSecs: number
  imageAccountDailyLimit: number
  refreshAccountIntervalMinute: number
  imagePollInitialWaitSecs: number
  imagePollIntervalSecs: number
  imagePollTimeoutSecs: number
  imageStreamTimeoutSecs: number
  imageTimeoutRetrySecs: number
  imageSettleEnabled: boolean
  imageSettleSecs: number
  imageRemoveConversationAfterResult: boolean
  // --- 三保留渠道命名空间 ---
  channels: {
    chatgpt: ChatGPTChannelSettings
    vivify: ManagedChannelSettings
    igly: ManagedChannelSettings
  }
  // --- 图片友好错误提示 ---
  imageErrorFriendlyEnabled: boolean
  imageErrorMessages: ImageErrorMessagesMap
  // --- 他域只读摘要 ---
  summaries: SystemSettingsReadOnlySummaries
}

export interface ChatGPTChannelSettingsPatch {
  auto_remove_invalid?: boolean | null
  auto_remove_exhausted?: boolean | null
  probe_interval_minutes?: number
}

export interface ManagedChannelSettingsPatch {
  enabled?: boolean
  gen_timeout_sec?: number
  poll_interval_sec?: number
  retry_max_attempts?: number
  default_model?: string
  base_url?: string
  credits_ttl_minutes?: number
  auto_remove_invalid?: boolean | null
  auto_remove_exhausted?: boolean | null
  probe_interval_minutes?: number
}

export interface SystemSettingsChannelsPatch {
  chatgpt?: ChatGPTChannelSettingsPatch
  vivify?: ManagedChannelSettingsPatch
  igly?: ManagedChannelSettingsPatch
}

/**
 * C06 允许通过 POST /api/settings 增量提交的配置补丁白名单：
 * 严禁携带 proxy / fallback_proxy / proxy_runtime / image_storage / image_retention_days /
 * backup / ai_review / ip_access / trusted_proxies / 已删四渠道或平铺 vivify_* / igly_* 键。
 */
export interface SystemSettingsPatch {
  base_url?: string
  log_retention_days?: number
  image_account_concurrency?: number
  image_upscale_enabled?: boolean
  image_upscale_engine?: ImageUpscaleEngine
  auto_remove_invalid_accounts?: boolean
  auto_remove_rate_limited_accounts?: boolean
  log_levels?: SettingsLogLevel[]
  global_system_prompt?: string
  sensitive_words?: string[]
  image_model_name?: string
  default_upstream_model_name?: string
  image_codex_model?: string
  image_codex_image_model?: string
  image_codex_timeout_secs?: number
  image_account_daily_limit?: number
  refresh_account_interval_minute?: number
  image_poll_initial_wait_secs?: number
  image_poll_interval_secs?: number
  image_poll_timeout_secs?: number
  image_stream_timeout_secs?: number
  image_timeout_retry_secs?: number
  image_settle_enabled?: boolean
  image_settle_secs?: number
  image_remove_conversation_after_result?: boolean
  image_error_friendly_enabled?: boolean
  image_error_messages?: ImageErrorMessagesMap
  channels?: SystemSettingsChannelsPatch
}

export interface SystemSettingsUpdateInput {
  patch: SystemSettingsPatch
  expectedGeneration: number
  idempotencyKey: string
}

export interface SystemSettingsUpdateResult {
  config: SystemSettingsSnapshot
  generation: number
  previousGeneration: number
  applyMode: SettingsApplyMode
  idempotent: boolean
  degraded: boolean
}

export interface SecurityIpAccessList {
  allow: string[]
  deny: string[]
}

export interface SecurityIpPolicySnapshot {
  ipAccess: SecurityIpAccessList
  trustedProxies: string[]
  /** 缺失或非合法非负整数时保持 null，绝不伪造 0 */
  globalGeneration: number | null
  /** 缺失或非合法非负整数时保持 null，绝不伪造 0 */
  trustedProxiesGeneration: number | null
}

export interface SecurityIpPolicyUpdateInput {
  /** 仅在全局允许/拒绝名单有改动时提交，独立绑定 expectedGlobalGeneration */
  ipAccess?: SecurityIpAccessList
  /** 仅在可信反向代理列表有改动时提交，独立绑定 expectedTrustedProxiesGeneration */
  trustedProxies?: string[]
  expectedGlobalGeneration?: number
  expectedTrustedProxiesGeneration?: number
}

export interface SecurityIpPolicyUpdateResult {
  ok: true
  ipAccess: SecurityIpAccessList
  trustedProxies: string[]
  globalGeneration: number
  trustedProxiesGeneration: number
}

// ---------------------------------------------------------------------------
// C07 备份恢复独立工作区（/api/backups* & /api/settings backup 段）
// ---------------------------------------------------------------------------

export const BACKUP_INCLUDE_KEYS = [
  'config',
  'logs',
  'dashboard_metrics',
  'image_tasks',
  'accounts_snapshot',
  'auth_keys_snapshot',
  'images',
] as const

export type BackupIncludeKey = (typeof BACKUP_INCLUDE_KEYS)[number]
export type BackupIncludeMap = Record<BackupIncludeKey, boolean>

export interface BackupSummaryItem {
  id: string
  fileName: string
  formatVersion: string
  createdAt: string
  appVersion: string | null
  schemaVersion: number | null
  sourceBackend: string | null
  mode: string | null
  includeImages: boolean
  encrypted: boolean
  sizeBytes: number
  fileCount: number | null
  domainCounts: Record<string, number> | null
  domains: string[]
  sha256: string | null
  isSafetySnapshot: boolean
}

export interface BackupListSnapshot {
  items: BackupSummaryItem[]
  total: number
  formatVersion: string
  mode: string
}

export interface BackupCreateInput {
  includeImages: boolean
  encrypt: boolean
  /** 仅在本次提交内存透传，绝不写入任何持久化或缓存 */
  passphrase?: string
  confirmPassphrase?: string
}

export interface BackupCreateResult {
  ok: true
  formatVersion: string
  item: BackupSummaryItem
  operationId: string | null
}

export interface BackupUploadResult {
  ok: true
  item: BackupSummaryItem
  operationId: string | null
}

export interface BackupInspectInput {
  id?: string
  fileName?: string
  /** 仅加密归档按需透传，不缓存不持久化 */
  passphrase?: string
}

export interface BackupManifestSummary {
  formatVersion: string
  backupId: string
  createdAt: string
  appVersion: string
  schemaVersion: number | null
  sourceBackend: string
  mode: string
  includeImages: boolean
  isSafetySnapshot: boolean
  domainCounts: Record<string, number>
  imageCount: number | null
  imageBytes: number | null
}

export interface BackupInspectImpactSummary {
  targetBackend: string | null
  sourceBackend: string | null
  targetIsBlank: boolean | null
  overwriteRequired: boolean | null
  preservesIdentity: boolean | null
  preservesAdminPassword: boolean | null
  preservesDatabaseConfig: boolean | null
  willCreateSafetySnapshot: boolean | null
  targetExistingCounts: Record<string, number> | null
  sourceDomainCounts: Record<string, number> | null
  missingImagesHint: string | null
  raw: Record<string, unknown>
}

export interface BackupInspectPreview {
  ok: true
  archiveSha256: string
  targetInstanceId: string
  targetIsBlank: boolean
  encrypted: boolean
  manifest: BackupManifestSummary
  warnings: string[]
  impactSummary: BackupInspectImpactSummary
  operationId: string | null
}

export interface BackupRestoreInput {
  id?: string
  fileName?: string
  passphrase?: string
  confirmOverwrite: boolean
  expectedArchiveSha256: string
  expectedInstanceId: string
}

export interface BackupRestoreResult {
  ok: true
  backupId: string
  formatVersion: string
  createdAt: string
  appVersion: string
  mode: string
  includeImages: boolean
  encrypted: boolean
  sourceBackend: string
  targetBackend: string
  targetInstanceId: string
  wasBlankTarget: boolean
  archiveSha256: string
  safetySnapshotId: string | null
  safetySnapshotFile: string | null
  restoredCounts: Record<string, number>
  localImagesAvailable: number | null
  localImagesMissing: number | null
  operationId: string | null
}

export interface BackupDownloadResult {
  blob: Blob
  fileName: string
  contentType: string
  sizeBytes: number
}

export interface BackupSettingsConfig {
  enabled: boolean
  provider: 'cloudflare_r2'
  accountId: string
  accessKeyId: string
  hasAccessKeyId: boolean
  hasSecretAccessKey: boolean
  bucket: string
  prefix: string
  intervalMinutes: number
  rotationKeep: number
  encrypt: boolean
  hasPassphrase: boolean
  include: BackupIncludeMap
}

export interface BackupSettingsSnapshot {
  config: BackupSettingsConfig
  /** 缺失或非合法非负整数时保持 null，绝不伪造 0 */
  generation: number | null
}

export interface BackupSettingsPatch {
  enabled: boolean
  provider?: 'cloudflare_r2'
  accountId: string
  /** 留空表示沿用服务端已保存 Access Key ID；拒绝打码哨兵 "********" / "[REDACTED]" */
  accessKeyId: string
  hasAccessKeyId?: boolean
  /** 留空表示沿用服务端已保存密钥；拒绝打码哨兵 "********" / "[REDACTED]" */
  secretAccessKey?: string
  hasSecretAccessKey?: boolean
  bucket: string
  prefix: string
  intervalMinutes: number
  rotationKeep: number
  encrypt: boolean
  /** 留空表示沿用服务端已保存加密口令；拒绝打码哨兵 "********" */
  passphrase?: string
  hasPassphrase?: boolean
  include: BackupIncludeMap
}

export interface BackupSettingsUpdateInput {
  backup: BackupSettingsPatch
  expectedGeneration: number
  idempotencyKey?: string
}

export interface BackupSettingsUpdateResult {
  config: BackupSettingsConfig
  generation: number
  previousGeneration: number
  applyMode: SettingsApplyMode
  idempotent: boolean
  degraded: boolean
}

export interface ConsoleDataSource {
  /** 真实后端数据源标识 */
  readonly mode: 'real'
  getAccountPoolSummary: (signal?: AbortSignal) => Promise<OverviewPoolSnapshot>
  getChannelCatalog: (signal?: AbortSignal) => Promise<ChannelCatalogSnapshot>
  getOverviewCalls: (
    chartRange: ChartRange,
    signal?: AbortSignal,
  ) => Promise<OverviewCallsSnapshot>
  listAccounts: (
    query: AccountListQuery,
    signal?: AbortSignal,
  ) => Promise<AccountListResult>
  /** 可选异步详情读取（供测试夹具使用）；真实数据源直接复用当前页已脱敏投影，零额外请求 */
  getAccountDetail?: (
    id: string,
    signal?: AbortSignal,
  ) => Promise<AccountDetailRecord>

  // --- F2 概览派生统计 ---
  getOverviewStats?: (
    chartRange: OverviewStatsRange,
    signal?: AbortSignal,
  ) => Promise<OverviewStatsSnapshot>

  // --- F2 实时监控 ---
  getMonitorRealtime?: (
    query?: MonitorRealtimeQuery,
    signal?: AbortSignal,
  ) => Promise<MonitorRealtimeSnapshot>
  getMonitorCallDetail?: (
    callId: string,
    signal?: AbortSignal,
  ) => Promise<MonitorCallRecord>
  getMonitorCallDetailWithMeta?: (
    callId: string,
    options?: { view?: 'dashboard' },
    signal?: AbortSignal,
  ) => Promise<MonitorCallDetailResult>

  // --- F2 账号与分组管理 ---
  getAccountGroupsCatalog?: (
    signal?: AbortSignal,
  ) => Promise<AccountGroupsCatalog>
  saveAccountGroup?: (
    input: AccountGroupSaveInput,
    signal?: AbortSignal,
  ) => Promise<AccountGroupSaveResult>
  deleteAccountGroup?: (
    groupId: string,
    meta?: AccountWriteMeta,
    signal?: AbortSignal,
  ) => Promise<AccountGroupDeleteResult>
  fetchOpaqueAccountIds?: (
    query: OpaqueAccountIdsQuery,
    signal?: AbortSignal,
  ) => Promise<OpaqueAccountIdsResult>
  createAccounts?: (
    input: AccountCreateBatchInput,
    signal?: AbortSignal,
  ) => Promise<AccountCreateBatchResult>
  updateAccount?: (
    input: AccountUpdateInput,
    signal?: AbortSignal,
  ) => Promise<AccountUpdateResult>
  deleteAccounts?: (
    input: AccountDeleteInput,
    signal?: AbortSignal,
  ) => Promise<AccountDeleteResult>
  batchUpdateAccounts?: (
    input: AccountBatchUpdateInput,
    signal?: AbortSignal,
  ) => Promise<AccountBatchUpdateResult>
  bindAccountsGroup?: (
    input: AccountGroupBindInput,
    signal?: AbortSignal,
  ) => Promise<AccountGroupBindResult>
  clearAccountCooldown?: (
    accountId: string,
    signal?: AbortSignal,
  ) => Promise<AccountClearCooldownResult>
  refreshAccounts?: (
    input: AccountRefreshInput,
    signal?: AbortSignal,
  ) => Promise<AccountRefreshResult>
  probeAccounts?: (
    input?: AccountProbeInput,
    signal?: AbortSignal,
  ) => Promise<AccountProbeResult>
  /**
   * 仅限当前已登录管理员显式查看/复制凭据时在私有短期内存中按需提取，
   * 绝不写入 QueryClient、Mutation 缓存、存储、URL 或错误日志。
   */
  revealAccountCredentials?: (
    accountId: string,
    options?: { channel?: AccountChannelFilter; signal?: AbortSignal },
  ) => Promise<RevealedAccountCredentials>
  getAccountUsage?: (
    accountId: string,
    options?: { limit?: number; offset?: number; signal?: AbortSignal },
  ) => Promise<AccountUsageSnapshot>

  // --- F2 通用任务只读与取消契约 ---
  listTasks?: (signal?: AbortSignal) => Promise<ConsoleTaskSnapshot[]>
  getTask?: (
    taskId: string,
    signal?: AbortSignal,
  ) => Promise<ConsoleTaskSnapshot>
  cancelTask?: (
    taskId: string,
    signal?: AbortSignal,
  ) => Promise<ConsoleTaskCancelResult>

  // --- C02 账号并行作业与通用管理操作底座 ---
  previewAccountJob?: (
    input: AccountJobPreviewRequest,
    signal?: AbortSignal,
  ) => Promise<AccountJobPreviewResult>
  submitAccountJob?: (
    input: AccountJobSubmitRequest,
    signal?: AbortSignal,
  ) => Promise<AccountJobSubmitResult>
  listAdminOperations?: (
    query?: AdminOperationListQuery,
    signal?: AbortSignal,
  ) => Promise<AdminOperationListResult>
  getAdminOperationDetail?: (
    operationId: string,
    signal?: AbortSignal,
  ) => Promise<AdminOperationDetailResult>
  listAdminOperationItems?: (
    operationId: string,
    query?: AdminOperationItemsQuery,
    signal?: AbortSignal,
  ) => Promise<AdminOperationItemsResult>
  cancelAdminOperation?: (
    operationId: string,
    signal?: AbortSignal,
  ) => Promise<AdminOperationCancelResult>

  // --- F3 应用 API 密钥管理 ---
  listApiKeys?: (signal?: AbortSignal) => Promise<ApiKeyListSnapshot>
  createApiKey?: (
    input: ApiKeyCreateInput,
    signal?: AbortSignal,
  ) => Promise<ApiKeyMutationResult>
  updateApiKey?: (
    id: string,
    input: ApiKeyUpdateInput,
    signal?: AbortSignal,
  ) => Promise<ApiKeyMutationResult>
  rotateApiKey?: (
    id: string,
    input: ApiKeyWriteControlInput,
    signal?: AbortSignal,
  ) => Promise<ApiKeyMutationResult>
  deleteApiKey?: (
    id: string,
    input: ApiKeyWriteControlInput,
    signal?: AbortSignal,
  ) => Promise<ApiKeyDeleteResult>

  // --- F3 代理池与出口配置管理 ---
  getProxyAggregate?: (signal?: AbortSignal) => Promise<ProxyAggregateSnapshot>
  getProxyRuntime?: (signal?: AbortSignal) => Promise<ProxyRuntimeSnapshot>
  listProxyGroups?: (signal?: AbortSignal) => Promise<ProxyGroupsListSnapshot>
  saveProxyGroup?: (
    input: ProxyGroupSaveInput,
    signal?: AbortSignal,
  ) => Promise<ProxyGroupSaveResult>
  deleteProxyGroup?: (
    groupId: string,
    input: ProxyWriteControlInput,
    signal?: AbortSignal,
  ) => Promise<ProxyGroupDeleteResult>
  listProxyProfiles?: (
    signal?: AbortSignal,
  ) => Promise<ProxyProfilesListSnapshot>
  saveProxyProfile?: (
    input: ProxyProfileSaveInput,
    signal?: AbortSignal,
  ) => Promise<ProxyProfileSaveResult>
  deleteProxyProfile?: (
    profileId: string,
    input: ProxyWriteControlInput,
    signal?: AbortSignal,
  ) => Promise<ProxyProfileDeleteResult>
  getProxySettings?: (signal?: AbortSignal) => Promise<ProxySettingsSnapshot>
  updateProxySettings?: (
    input: ProxySettingsUpdateInput,
    signal?: AbortSignal,
  ) => Promise<ProxySettingsUpdateResult>
  testProxyConnectivity?: (
    input: ProxyTestInput,
    signal?: AbortSignal,
  ) => Promise<ProxyTestResult>

  // --- C04 统一调用日志与历史请求链路 ---
  listCalls?: (
    query?: CallRecordsListQuery,
    signal?: AbortSignal,
  ) => Promise<CallRecordsListResult>
  getCallDetail?: (
    callId: string,
    signal?: AbortSignal,
  ) => Promise<CallRecordDetail>
  deleteCalls?: (
    input: CallRecordsDeleteInput,
    signal?: AbortSignal,
  ) => Promise<CallRecordsDeleteResult>

  // --- F4 系统日志与运行日志 ---
  listSystemLogs?: (
    query?: SystemLogsQuery,
    signal?: AbortSignal,
  ) => Promise<SystemLogsResponse>
  deleteSystemLogs?: (
    input: SystemLogsDeleteInput,
    signal?: AbortSignal,
  ) => Promise<SystemLogsDeleteResult>
  listRuntimeLogs?: (
    query?: RuntimeLogsQuery,
    signal?: AbortSignal,
  ) => Promise<RuntimeLogsResponse>

  // --- F4 图片任务 ---
  listImageTasks?: (
    query?: ImageTasksQuery,
    signal?: AbortSignal,
  ) => Promise<ImageTasksListResponse>
  getImageTaskDetail?: (
    taskId: string,
    signal?: AbortSignal,
  ) => Promise<ImageTaskDetailResponse>

  // --- F4 图库、标签与多副本存储运维 ---
  listGalleryImages?: (
    query: GalleryImagesQuery,
    signal?: AbortSignal,
  ) => Promise<GalleryImagesResponse>
  listGalleryTags?: (signal?: AbortSignal) => Promise<GalleryTagsResponse>
  updateGalleryImageTags?: (
    input: GalleryUpdateTagsInput,
    signal?: AbortSignal,
  ) => Promise<GalleryUpdateTagsResult>
  deleteGalleryGlobalTag?: (
    input: GalleryDeleteGlobalTagInput,
    signal?: AbortSignal,
  ) => Promise<GalleryDeleteGlobalTagResult>
  getImageStorageSummary?: (
    signal?: AbortSignal,
  ) => Promise<ImageStorageSummary>
  getImageStorageNodes?: (
    signal?: AbortSignal,
  ) => Promise<ImageStorageNodesSnapshot>
  getStorageSyncStatus?: (
    options?: { batchId?: string },
    signal?: AbortSignal,
  ) => Promise<StorageSyncStatusSnapshot>
  startStorageSyncHistory?: (
    input?: StorageSyncHistoryInput,
    signal?: AbortSignal,
  ) => Promise<StorageSyncHistoryResult>
  retryStorageSync?: (
    input: StorageSyncRetryInput,
    signal?: AbortSignal,
  ) => Promise<StorageSyncRetryResult>
  reconcileImageStorage?: (
    input: StorageReconcileInput,
    signal?: AbortSignal,
  ) => Promise<StorageReconcileResult>
  runImageRetention?: (
    signal?: AbortSignal,
  ) => Promise<StorageRetentionRunResult>

  // --- C05 独立存储管理：后端健康、节点配置、WebDAV 探测与同步作业分页队列 ---
  getStorageInfo?: (signal?: AbortSignal) => Promise<StorageInfoSnapshot>
  testWebdavNode?: (
    input: WebdavNodeTestInput,
    signal?: AbortSignal,
  ) => Promise<WebdavNodeTestResult>
  listMediaSyncJobs?: (
    query?: MediaSyncJobsQuery,
    signal?: AbortSignal,
  ) => Promise<MediaSyncJobsListResult>
  getImageStorageSettings?: (
    signal?: AbortSignal,
  ) => Promise<ImageStorageSettingsSnapshot>
  updateImageStorageSettings?: (
    input: ImageStorageSettingsUpdateInput,
    signal?: AbortSignal,
  ) => Promise<ImageStorageSettingsUpdateResult>

  // --- C06 系统设置（共享配置域增量补丁）与独立访问控制（SQL /api/security/ip-policy） ---
  getSystemSettings?: (
    signal?: AbortSignal,
  ) => Promise<SystemSettingsSnapshot>
  updateSystemSettings?: (
    input: SystemSettingsUpdateInput,
    signal?: AbortSignal,
  ) => Promise<SystemSettingsUpdateResult>
  getSecurityIpPolicy?: (
    signal?: AbortSignal,
  ) => Promise<SecurityIpPolicySnapshot>
  updateSecurityIpPolicy?: (
    input: SecurityIpPolicyUpdateInput,
    signal?: AbortSignal,
  ) => Promise<SecurityIpPolicyUpdateResult>

  // --- F4 模型目录、管理员单图诊断与待核验 ---
  getModelCatalog?: (signal?: AbortSignal) => Promise<ModelCatalogSnapshot>
  runDiagnosticImage?: (
    input: DiagnosticImageInput,
    signal?: AbortSignal,
  ) => Promise<DiagnosticImageResult>
  listPendingVerifications?: (
    query?: PendingVerificationsQuery,
    signal?: AbortSignal,
  ) => Promise<PendingVerificationsResponse>
  resolvePendingVerification?: (
    input: ResolvePendingVerificationInput,
    signal?: AbortSignal,
  ) => Promise<ResolvePendingVerificationResult>

  // --- C07 备份恢复独立工作区（/api/backups* & /api/settings backup 段） ---
  listBackups?: (signal?: AbortSignal) => Promise<BackupListSnapshot>
  createBackup?: (
    input: BackupCreateInput,
    signal?: AbortSignal,
  ) => Promise<BackupCreateResult>
  uploadBackup?: (
    file: File,
    signal?: AbortSignal,
  ) => Promise<BackupUploadResult>
  inspectBackup?: (
    input: BackupInspectInput,
    signal?: AbortSignal,
  ) => Promise<BackupInspectPreview>
  restoreBackup?: (
    input: BackupRestoreInput,
    signal?: AbortSignal,
  ) => Promise<BackupRestoreResult>
  downloadBackup?: (
    idOrFileName: string,
    signal?: AbortSignal,
  ) => Promise<BackupDownloadResult>
  getBackupSettings?: (
    signal?: AbortSignal,
  ) => Promise<BackupSettingsSnapshot>
  updateBackupSettings?: (
    input: BackupSettingsUpdateInput,
    signal?: AbortSignal,
  ) => Promise<BackupSettingsUpdateResult>

  // --- F4 受控同源私有媒体二进制读取 ---
  fetchPrivateMediaBlob?: (
    rawUrl: string,
    options?: FetchPrivateMediaOptions,
  ) => Promise<PrivateMediaBlobResult>
}

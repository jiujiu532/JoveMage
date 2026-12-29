import type {
  AccountChannel,
  AccountChannelFilter,
  AccountEffectiveStatus,
  AccountStatusFilter,
} from '@/lib/routes'
import type { AccountsPageSize } from '@/lib/preferences'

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
  /** 脱敏后的展示标识，绝不含真实邮箱原文或上游凭据 */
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
  /** 未知或不可用时为 null */
  lastCheckedAt: string | null
  lastUsedAt?: string | null
  /** 真实模式分列生图冷却与上传冷却；无冷却为 null */
  imageCooldownUntil?: string | null
  uploadCooldownUntil?: string | null
  /** 真实模式今日已生图张数；不可用时为 null（严禁称作近 24 小时调用） */
  dailyImageCount?: number | null
  /** 仅 F0 演示模式提供模拟近 24 小时调用数；真实模式为 undefined */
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
  /** 真实后端 /api/accounts/summary 不提供零额账号数，恒为 null；仅 F0 演示提供具体值 */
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
 * 24h 仅限 F0 演示模式保留滚动分时聚合；
 * 7d 与自选 `{ start, end }` 按自然日聚合，ISO 日期 YYYY-MM-DD 两端均含。
 */
export type ChartRange = '24h' | '7d' | { start: string; end: string }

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
  /** 真实后端 /api/logs 不提供模型所属渠道，绝不从模型名猜测，恒为 undefined；F0 演示提供 */
  channel?: AccountChannel
  calls: number
  sharePercent: number
}

export type OverviewCallsScope = 'sql' | 'window' | 'unavailable' | 'demo'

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
 * F0 兼容汇总快照类型（仅用于向后兼容过渡；F1 页面统一使用拆分的 pool / channels / calls 查询）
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
  message: string
  retryAfterSeconds?: number | null
  /** 网络中断或超时导致结果未知：写操作严禁自动重放，仅允许只读重检状态 */
  outcomeUnknown?: boolean
}

export class ConsoleServiceError extends Error {
  readonly kind: ConsoleErrorKind
  readonly status?: number
  readonly code?: string | null
  readonly retryAfterSeconds?: number | null
  readonly outcomeUnknown: boolean

  constructor(info: ConsoleErrorInfo, options?: ErrorOptions) {
    super(info.message, options)
    this.name = 'ConsoleServiceError'
    this.kind = info.kind
    this.status = info.status
    this.code = info.code ?? null
    this.retryAfterSeconds = info.retryAfterSeconds ?? null
    this.outcomeUnknown = Boolean(info.outcomeUnknown)
  }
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
  isDemoPreview: boolean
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

export interface ConsoleDataSource {
  /** 区分真实只读后端（按页内已投影记录展详情，0 额外请求）与 F0 演示模式 */
  readonly mode: 'real' | 'demo'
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
  /** 仅 F0 演示模式需要异步详情读取；真实模式直接复用当前页已脱敏投影，零额外请求 */
  getAccountDetail?: (
    id: string,
    signal?: AbortSignal,
  ) => Promise<AccountDetailRecord>
}

export type DemoScenarioMode = 'normal' | 'slow' | 'fail-next'

export interface DemoControlState {
  mode: DemoScenarioMode
  failNextArmed: boolean
  dropOneOnNextRefresh: boolean
}

export interface DemoControlHandle {
  getState: () => DemoControlState
  subscribe: (listener: () => void) => () => void
  setMode: (mode: DemoScenarioMode) => void
  armFailNext: () => void
  armDropOneOnNextRefresh: () => void
  reset: () => void
}

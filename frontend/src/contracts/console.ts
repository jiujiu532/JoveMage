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

export interface AccountRecord {
  id: string
  /** 脱敏后的合成展示标识，非真实邮箱或凭据 */
  identifier: string
  channel: AccountChannel
  routeLine: AccountRouteLine
  status: AccountEffectiveStatus
  /** 例如账号待验证归入限流等详细说明 */
  statusSummary: string
  group: string
  quota: AccountQuota
  lastCheckedAt: string
}

export interface AccountDetailRecord extends AccountRecord {
  statusReason: string
  cooldownUntil: string | null
  recentCalls24h: number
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
  /** 仅汇总数值型余额，绝不跨单位相加 */
  numericTotal: number
  unlimitedCount: number
  unknownCount: number
  zeroCount: number
  formattedSummary: string
}

export interface ChannelOverviewItem {
  channel: AccountChannel
  label: string
  routesLabel: string
  counts: AccountPoolSummary
  balance: ChannelBalanceRollup
  healthStatus: 'healthy' | 'degraded' | 'attention'
}

/** 24h 保留分时聚合；7d 与自选范围按自然日聚合，ISO 日期 YYYY-MM-DD 两端均含。 */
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
  channel: AccountChannel
  calls: number
  sharePercent: number
}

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
  channelTotal: number
  totalAll: number
  page: number
  pageSize: AccountsPageSize
  totalPages: number
  availableGroups: string[]
  snapshotAt: string
}

export interface AuthSession {
  authenticated: boolean
  sessionEpoch: number
  displayName: string
  isDemoPreview: boolean
}

export interface ConsoleAuthService {
  getSession: () => AuthSession
  subscribe: (listener: () => void) => () => void
  login: (password: string, signal?: AbortSignal) => Promise<AuthSession>
  logout: () => void
}

export interface ConsoleDataSource {
  getOverviewSnapshot: (
    chartRange: ChartRange,
    signal?: AbortSignal,
  ) => Promise<OverviewSnapshot>
  listAccounts: (
    query: AccountListQuery,
    signal?: AbortSignal,
  ) => Promise<AccountListResult>
  getAccountDetail: (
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

import {
  ConsoleServiceError,
  type AccountGroupOption,
  type AccountListQuery,
  type AccountListResult,
  type AccountPoolSummary,
  type AccountQuota,
  type AccountRecord,
  type ChannelBalanceRollup,
  type ChannelCatalogEntry,
  type ChannelCatalogSnapshot,
  type ChannelHealthStatus,
  type ChannelOverviewItem,
  type ChartRange,
  type ConsoleDataSource,
  type ModelShareItem,
  type OverviewCallsSnapshot,
  type OverviewPoolSnapshot,
} from '@/contracts/console'
import { parseAccountsPageSize } from '@/lib/preferences'
import type { AccountChannel } from '@/lib/routes'
import type { RealAuthRuntime } from './authService'
import { createAbortError } from './http'
import {
  RETAINED_CHANNELS,
  looksLikeCredentialString,
  parseAccountGroupsResponse,
  parseAccountPoolSummaryResponse,
  parseChannelsResponse,
  parseLogsOverviewResponse,
  projectAccountsListResponse,
  type ChannelAccountSummaryDto,
  type ProjectedAdminAccount,
} from './schemas'

const UTC_PLUS_8_OFFSET_MS = 8 * 60 * 60 * 1000
const DAY_MS = 86_400_000
const ISO_DAY_RE = /^\d{4}-\d{2}-\d{2}$/

export const UNGROUPED_ACCOUNT_GROUP_ID = '__ungrouped__'

export const OVERVIEW_TREND_UNAVAILABLE_REASON =
  '当前接口返回所选自然日汇总与模型分布；按小时/日与分渠道趋势聚合将在 F2 评估接入，避免高吞吐场景下浏览器拉取全量日志。'

const ACCOUNT_READ_ONLY_NOTICE =
  '当前为只读账号详情视图，仅展示经白名单脱敏后的状态与冷却信息，不暴露凭据且不触发探活、续期或修改。'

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
 * 将 ChartRange 解析为固定 UTC+8 的双端包含自然日区间：
 * - '7d'：含今日在内的最近 7 个自然日（today-6 ~ today）；
 * - '{ start, end }'：严格校验合法 ISO 日期且 start <= end；
 * - '24h'：真实模式安全回退至今日自然日（绝不谎称为近 24 小时滚动聚合）。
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

  const dayCount =
    Math.round(
      (Date.parse(`${endDate}T00:00:00Z`) - Date.parse(`${startDate}T00:00:00Z`)) /
        DAY_MS,
    ) + 1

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
  // 真实后端 /api/accounts/summary 不提供零额账号数，恒为 null，严禁反推
  const zeroCount = null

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
    status: item.effectiveStatus,
    reasonCode: item.reasonCode,
    statusSummary: item.statusSummary,
    statusReason: item.statusReason,
    groupId: item.groupId,
    group: item.groupName,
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

/**
 * 创建真实管理端只读数据源（mode: 'real'）：
 * - 所有请求经 authRuntime.protectedGet 执行，自动隔离代次并合流 401；
 * - 返回给 TanStack Query 缓存前严格完成白名单脱敏投影；
 * - 不定义 getAccountDetail，详情抽屉直接复用当前页已脱敏记录（零额外请求）。
 */
export function createRealDataSource(
  authRuntime: RealAuthRuntime,
  options?: RealDataSourceOptions,
): ConsoleDataSource {
  const nowMs = options?.nowMs ?? (() => Date.now())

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

      // 在返回给 TanStack Query 缓存之前立刻执行严格白名单投影，剥离全部凭据/代理/原始错误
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
  }
}

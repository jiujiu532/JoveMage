import type { QueryClient } from '@tanstack/react-query'
import type {
  AccountDetailRecord,
  AccountGroupsCatalog,
  AccountListQuery,
  AccountListResult,
  AccountUsageSnapshot,
  AuthSession,
  ChannelCatalogSnapshot,
  ChartRange,
  ConsoleAuthService,
  ConsoleDataSource,
  DemoControlHandle,
  DemoControlState,
  DemoScenarioMode,
  MonitorCallRecord,
  MonitorRealtimeQuery,
  MonitorRealtimeSnapshot,
  OverviewCallsSnapshot,
  OverviewPoolSnapshot,
  OverviewStatsBucket,
  OverviewStatsRange,
  OverviewStatsSnapshot,
} from '@/contracts/console'
import {
  DEMO_ACCOUNT_DETAILS,
  DEMO_SNAPSHOT_AT,
  computeOverviewSnapshot,
  toAccountSummaryRecord,
} from './dataset'

export const DEMO_PASSWORD = 'demo'

function createAbortError(): DOMException {
  return new DOMException('请求已取消', 'AbortError')
}

function waitAbortable(ms: number, signal?: AbortSignal): Promise<void> {
  if (signal?.aborted) {
    return Promise.reject(createAbortError())
  }
  return new Promise((resolve, reject) => {
    const onAbort = () => {
      window.clearTimeout(timer)
      reject(createAbortError())
    }
    const timer = window.setTimeout(() => {
      signal?.removeEventListener('abort', onAbort)
      resolve()
    }, ms)
    signal?.addEventListener('abort', onAbort, { once: true })
  })
}

export interface DemoServicesBundle {
  auth: ConsoleAuthService
  dataSource: ConsoleDataSource
  demoControls: DemoControlHandle
}

export function createDemoServices(
  queryClient: QueryClient,
  options?: {
    initialAuthenticated?: boolean
    normalDelayMs?: number
    slowDelayMs?: number
    loginDelayMs?: number
  },
): DemoServicesBundle {
  const normalDelayMs = options?.normalDelayMs ?? 35
  const slowDelayMs = options?.slowDelayMs ?? 900
  const loginDelayMs = options?.loginDelayMs ?? 180

  const initialAuth = options?.initialAuthenticated ?? false
  let session: AuthSession = {
    phase: initialAuth ? 'authenticated' : 'unauthenticated',
    authenticated: initialAuth,
    sessionEpoch: 1,
    displayName: '管理员（模拟预览）',
    version: __APP_VERSION__,
    isDemoPreview: true,
    setup: {
      state: 'installed',
      database: null,
    },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }
  const authListeners = new Set<() => void>()

  let controlState: DemoControlState = {
    mode: 'normal',
    failNextArmed: false,
    dropOneOnNextRefresh: false,
  }
  const controlListeners = new Set<() => void>()

  const notifyAuth = () => {
    authListeners.forEach((fn) => fn())
  }

  const notifyControls = () => {
    controlListeners.forEach((fn) => fn())
  }

  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: (listener) => {
      authListeners.add(listener)
      return () => {
        authListeners.delete(listener)
      }
    },
    initialize: async () => session,
    recheckSetup: async () => session,
    recheckSession: async () => session,
    login: async (password: string, signal?: AbortSignal) => {
      const startEpoch = session.sessionEpoch
      await waitAbortable(loginDelayMs, signal)
      if (signal?.aborted || session.sessionEpoch !== startEpoch) {
        throw createAbortError()
      }
      if (password !== DEMO_PASSWORD) {
        throw new Error('演示密码不正确，请输入公开示例密码 demo 进入。')
      }
      session = {
        ...session,
        phase: 'authenticated',
        authenticated: true,
        sessionEpoch: session.sessionEpoch + 1,
        sessionNotice: null,
      }
      notifyAuth()
      return session
    },
    logout: async () => {
      session = {
        ...session,
        phase: 'unauthenticated',
        authenticated: false,
        sessionEpoch: session.sessionEpoch + 1,
        sessionNotice: null,
      }
      // 退出时立即中止全部在途读请求并清空缓存，防止过期响应或旧快照残留
      void queryClient.cancelQueries()
      queryClient.clear()
      notifyAuth()
      return { status: 'logged_out' }
    },
    clearNotice: () => {
      if (!session.sessionNotice) return
      session = { ...session, sessionNotice: null }
      notifyAuth()
    },
  }

  const demoControls: DemoControlHandle = {
    getState: () => controlState,
    subscribe: (listener) => {
      controlListeners.add(listener)
      return () => {
        controlListeners.delete(listener)
      }
    },
    setMode: (mode: DemoScenarioMode) => {
      controlState = {
        ...controlState,
        mode,
        failNextArmed: mode === 'fail-next',
      }
      notifyControls()
    },
    armFailNext: () => {
      controlState = {
        ...controlState,
        mode: 'fail-next',
        failNextArmed: true,
      }
      notifyControls()
    },
    armDropOneOnNextRefresh: () => {
      controlState = {
        ...controlState,
        dropOneOnNextRefresh: true,
      }
      notifyControls()
    },
    reset: () => {
      controlState = {
        mode: 'normal',
        failNextArmed: false,
        dropOneOnNextRefresh: false,
      }
      notifyControls()
    },
  }

  async function runSimulatedRead<T>(
    label: string,
    producer: () => T,
    signal?: AbortSignal,
  ): Promise<T> {
    const startEpoch = session.sessionEpoch
    const isSlow = controlState.mode === 'slow'

    const delay = isSlow ? slowDelayMs : normalDelayMs
    await waitAbortable(delay, signal)

    if (
      signal?.aborted ||
      !session.authenticated ||
      session.sessionEpoch !== startEpoch
    ) {
      throw createAbortError()
    }

    // 仅在请求未中止且即将结算时消费单次失败标记，避免被取消的请求吞掉故障演练
    if (controlState.failNextArmed) {
      controlState = {
        ...controlState,
        mode: 'normal',
        failNextArmed: false,
      }
      notifyControls()
      throw new Error(
        `模拟读取「${label}」失败：已触发故障演练，点击“重试”即可恢复正常读取。`,
      )
    }

    return producer()
  }

  const allSummaries = DEMO_ACCOUNT_DETAILS.map(toAccountSummaryRecord)
  const detailById = new Map<string, AccountDetailRecord>(
    DEMO_ACCOUNT_DETAILS.map((item) => [item.id, item]),
  )

  const dataSource: ConsoleDataSource = {
    mode: 'demo',

    getAccountPoolSummary: (signal?: AbortSignal) =>
      runSimulatedRead<OverviewPoolSnapshot>(
        '号池快照',
        () => {
          const snap = computeOverviewSnapshot(allSummaries, '24h')
          return {
            snapshotAt: snap.snapshotAt,
            pool: snap.pool,
            channels: snap.channels,
          }
        },
        signal,
      ),

    getChannelCatalog: (signal?: AbortSignal) =>
      runSimulatedRead<ChannelCatalogSnapshot>(
        '渠道目录',
        () => ({
          channels: [
            {
              id: 'chatgpt',
              name: 'ChatGPT',
              shortName: 'ChatGPT',
              enabled: true,
              routesLabel: 'Web / Codex',
              meterKind: 'quota',
            },
            {
              id: 'vivify',
              name: 'Vivify',
              shortName: 'Vivify',
              enabled: true,
              routesLabel: 'Vivify',
              meterKind: 'credits',
            },
            {
              id: 'igly',
              name: 'igly',
              shortName: 'igly',
              enabled: true,
              routesLabel: 'igly',
              meterKind: 'credits',
            },
          ],
        }),
        signal,
      ),

    getOverviewCalls: (chartRange: ChartRange, signal?: AbortSignal) =>
      runSimulatedRead<OverviewCallsSnapshot>(
        '调用统计',
        () => {
          const snap = computeOverviewSnapshot(allSummaries, chartRange)
          const successCalls = snap.callTrend.reduce(
            (sum, point) => sum + point.success,
            0,
          )
          const failedOrLimited = snap.callTrend.reduce(
            (sum, point) => sum + point.failedOrLimited,
            0,
          )
          const activeModelCount = snap.modelShares.filter(
            (m) => m.calls > 0,
          ).length
          return {
            fetchedAt: snap.snapshotAt,
            chartRange: snap.chartRange,
            chartRangeLabel: snap.chartRangeLabel,
            chartWindowDescription: snap.chartWindowDescription,
            scope: 'demo',
            scopeLabel: '本地合成样本',
            totalCalls: snap.totalCallsInRange,
            successCalls,
            failedCalls: failedOrLimited,
            limitedCalls: 0,
            namedModelCallsTotal: snap.totalCallsInRange,
            activeModelCount,
            callTrend: snap.callTrend,
            supportsChannelBreakdown: true,
            modelShares: snap.modelShares,
          }
        },
        signal,
      ),

    listAccounts: (query: AccountListQuery, signal?: AbortSignal) =>
      runSimulatedRead<AccountListResult>(
        '账号列表',
        () => {
          const applyFilter = (
            source: readonly (typeof allSummaries)[number][],
          ) => {
            const inChannel =
              query.channel === 'all'
                ? source
                : source.filter((a) => a.channel === query.channel)
            const keyword = query.search.trim().toLowerCase()
            const filtered = inChannel.filter((item) => {
              if (query.status !== 'all' && item.status !== query.status) {
                return false
              }
              if (query.group !== 'all' && item.group !== query.group) {
                return false
              }
              if (keyword.length > 0) {
                const haystack = [
                  item.id,
                  item.identifier,
                  item.channel,
                  item.routeLine,
                  item.group,
                  item.statusSummary,
                ]
                  .join(' ')
                  .toLowerCase()
                if (!haystack.includes(keyword)) return false
              }
              return true
            })
            return { inChannel, filtered }
          }

          let source = allSummaries
          if (controlState.dropOneOnNextRefresh) {
            // 动态剔除当前命中列表中的首条记录，保证任何筛选视角下都可验证刷新缺行与选择交集
            controlState = { ...controlState, dropOneOnNextRefresh: false }
            notifyControls()
            const preview = applyFilter(allSummaries)
            const dropTarget = preview.filtered[0]?.id ?? 'acc-vvfy-01'
            source = allSummaries.filter((a) => a.id !== dropTarget)
          }

          // 1. 先按渠道范围统计
          const { inChannel, filtered } = applyFilter(source)
          const channelTotal = inChannel.length

          const availableGroups = Array.from(
            new Set(source.map((a) => a.group)),
          ).map((name) => ({ id: name, name }))

          // 2. 分页切片与越界回落
          const filteredTotal = filtered.length
          const totalPages = Math.max(
            1,
            Math.ceil(filteredTotal / query.pageSize),
          )
          const safePage = Math.min(Math.max(1, query.page), totalPages)
          const startIdx = (safePage - 1) * query.pageSize
          const items = filtered.slice(startIdx, startIdx + query.pageSize)

          return {
            items,
            filteredTotal,
            channelTotal,
            totalAll: source.length,
            page: safePage,
            pageSize: query.pageSize,
            totalPages,
            availableGroups,
            snapshotAt: DEMO_SNAPSHOT_AT,
            summarySnapshotAt: DEMO_SNAPSHOT_AT,
            summaryDegraded: false,
          }
        },
        signal,
      ),

    getAccountDetail: (id: string, signal?: AbortSignal) =>
      runSimulatedRead<AccountDetailRecord>(
        '账号详情',
        () => {
          const found = detailById.get(id)
          if (!found) {
            throw new Error(`未找到标识为 ${id} 的模拟账号记录。`)
          }
          return { ...found }
        },
        signal,
      ),

    getOverviewStats: (
      chartRange: OverviewStatsRange,
      signal?: AbortSignal,
    ) =>
      runSimulatedRead<OverviewStatsSnapshot>(
        '历史调用统计',
        () => {
          const snapshotDay = DEMO_SNAPSHOT_AT.slice(0, 10)
          const shiftDemoDay = (deltaDays: number) =>
            new Date(Date.parse(`${snapshotDay}T00:00:00Z`) + deltaDays * 86_400_000)
              .toISOString()
              .slice(0, 10)
          const compatRange: ChartRange =
            chartRange === 'today'
              ? { start: snapshotDay, end: snapshotDay }
              : chartRange === '30d'
                ? { start: shiftDemoDay(-29), end: snapshotDay }
                : chartRange === '90d'
                  ? { start: shiftDemoDay(-89), end: snapshotDay }
                  : chartRange === 'this_month'
                    ? { start: `${snapshotDay.slice(0, 7)}-01`, end: snapshotDay }
                    : chartRange

          const snap = computeOverviewSnapshot(allSummaries, compatRange)
          const is24h = chartRange === '24h'
          const buckets: OverviewStatsBucket[] = snap.callTrend.map((point) => ({
            start: `${snapshotDay}T00:00:00+08:00`,
            endExclusive: `${snapshotDay}T23:59:59+08:00`,
            label: point.bucket,
            covered: true,
            total: point.total,
            success: point.success,
            failed: point.failedOrLimited,
            limited: 0,
            unknown: 0,
            successRate:
              point.total > 0
                ? Math.round((point.success / point.total) * 1000) / 10
                : null,
            avgDurationMs: null,
            durationSampleCount: 0,
            byChannel: { ...point.channels },
          }))

          const success = snap.callTrend.reduce((sum, p) => sum + p.success, 0)
          const failed = snap.callTrend.reduce(
            (sum, p) => sum + p.failedOrLimited,
            0,
          )
          const total = snap.totalCallsInRange

          const channelTotals: Record<string, number> = {
            chatgpt: 0,
            vivify: 0,
            igly: 0,
          }
          for (const point of snap.callTrend) {
            channelTotals.chatgpt =
              (channelTotals.chatgpt ?? 0) + point.channels.chatgpt
            channelTotals.vivify =
              (channelTotals.vivify ?? 0) + point.channels.vivify
            channelTotals.igly = (channelTotals.igly ?? 0) + point.channels.igly
          }

          return {
            fetchedAt: DEMO_SNAPSHOT_AT,
            chartRange,
            chartRangeLabel: snap.chartRangeLabel,
            chartWindowDescription: snap.chartWindowDescription,
            scope: 'derived',
            rangeMode: is24h ? '24h' : buckets.length <= 1 ? 'day' : 'multi_day',
            granularity: is24h || buckets.length <= 1 ? 'hour' : 'day',
            timezone: 'Asia/Shanghai',
            from: `${snapshotDay}T00:00:00+08:00`,
            toExclusive: `${shiftDemoDay(1)}T00:00:00+08:00`,
            asOf: `${snapshotDay}T13:20:00+08:00`,
            coverage: {
              status: 'ready',
              complete: true,
              generation: 1,
              backfillDone: true,
              backfillProgressPct: 100,
              watermarkAt: `${snapshotDay}T13:20:00+08:00`,
              coveredFrom: `${snapshotDay}T00:00:00+08:00`,
              coveredToExclusive: `${shiftDemoDay(1)}T00:00:00+08:00`,
              logDroppedCount: 0,
              logUncertainCount: 0,
              notice: '演示预览合成样本',
            },
            totals: {
              total,
              success,
              failed,
              limited: 0,
              unknown: 0,
              successRate:
                total > 0 ? Math.round((success / total) * 1000) / 10 : null,
              avgDurationMs: null,
              durationSampleCount: 0,
              activeModelCount: snap.modelShares.filter((m) => m.calls > 0).length,
              namedModelCallsTotal: total,
              unnamedModelCallsTotal: 0,
              namedChannelCallsTotal: total,
              unnamedChannelCallsTotal: 0,
            },
            buckets,
            channels: (['chatgpt', 'vivify', 'igly'] as const).map((cid) => {
              const chTotal = channelTotals[cid] ?? 0
              return {
                channelId: cid,
                present: true,
                total: chTotal,
                success: chTotal,
                failed: 0,
                limited: 0,
                unknown: 0,
                successRate: chTotal > 0 ? 100 : null,
                avgDurationMs: null,
                durationSampleCount: 0,
                sharePercent:
                  total > 0 ? Math.round((chTotal / total) * 1000) / 10 : 0,
              }
            }),
            models: snap.modelShares.map((m) => ({
              model: m.model,
              present: true,
              isOther: false,
              total: m.calls,
              success: m.calls,
              failed: 0,
              limited: 0,
              unknown: 0,
              successRate: m.calls > 0 ? 100 : null,
              avgDurationMs: null,
              durationSampleCount: 0,
              sharePercent: m.sharePercent,
            })),
            modelSeries: snap.modelShares.map((m) => ({
              model: m.model,
              present: true,
              isOther: false,
              total: m.calls,
              points: buckets.map((_, idx) =>
                idx === buckets.length - 1 ? m.calls : 0,
              ),
            })),
          }
        },
        signal,
      ),

    getMonitorRealtime: (
      query?: MonitorRealtimeQuery,
      signal?: AbortSignal,
    ) =>
      runSimulatedRead<MonitorRealtimeSnapshot>(
        '实时监控',
        () => ({
          updatedAt: DEMO_SNAPSHOT_AT,
          fetchedAt: DEMO_SNAPSHOT_AT,
          capabilities: {
            activeTracking: true,
            durationTracking: true,
            stageEvents: true,
            p95Latency: true,
            slowThresholdMs: 15_000,
          },
          window: {
            completed: 0,
            completedCapacity: 1000,
            active: 0,
            activeCapacity: 256,
            activeTruncated: false,
            events: 0,
            eventsCapacity: 500,
          },
          summary: {
            active: 0,
            completed: 0,
            total: 0,
            success: 0,
            failed: 0,
            rateLimited: 0,
            unknown: 0,
            successRate: null,
            avgDurationMs: null,
            p95DurationMs: null,
            durationSampleCount: 0,
            slowCount: 0,
            verySlowCount: 0,
            byChannel: {},
            byOperation: {},
            byStatus: {},
            byEndpoint: {},
            byModel: {},
          },
          active: [],
          recent: [],
          slow: [],
          events: [],
          total: 0,
          limit: query?.limit ?? 100,
          offset: query?.offset ?? 0,
        }),
        signal,
      ),

    getMonitorCallDetail: (callId: string, signal?: AbortSignal) =>
      runSimulatedRead<MonitorCallRecord>(
        '实时监控详情',
        () => {
          throw new Error(`演示预览中不存在调用 ${callId}。`)
        },
        signal,
      ),

    getAccountGroupsCatalog: (signal?: AbortSignal) =>
      runSimulatedRead<AccountGroupsCatalog>(
        '账号分组目录',
        () => {
          const counts = new Map<string, number>()
          for (const item of allSummaries) {
            counts.set(item.group, (counts.get(item.group) ?? 0) + 1)
          }
          return {
            groups: Array.from(counts.entries()).map(([name, count]) => ({
              id: name,
              name,
              proxy: '',
              proxyGroupId: '',
              enabled: true,
              notes: '',
              accountCount: count,
            })),
            proxyGroups: [],
          }
        },
        signal,
      ),

    getAccountUsage: (_accountId: string, options) =>
      runSimulatedRead<AccountUsageSnapshot>(
        '账号用量',
        () => ({
          items: [],
          total: 0,
          limit: options?.limit ?? 200,
          offset: options?.offset ?? 0,
        }),
        options?.signal,
      ),
  }

  return { auth, dataSource, demoControls }
}

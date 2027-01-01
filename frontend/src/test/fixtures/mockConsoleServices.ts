import type { QueryClient } from '@tanstack/react-query'
import { ConsoleServiceError } from '@/contracts/console'
import type {
  AccountDetailRecord,
  AccountGroupsCatalog,
  AccountListQuery,
  AccountListResult,
  AccountUsageSnapshot,
  ApiKeyListSnapshot,
  AuthSession,
  ChannelCatalogSnapshot,
  ChartRange,
  ConsoleAuthService,
  ConsoleDataSource,
  FetchPrivateMediaOptions,
  GalleryImagesQuery,
  GalleryImagesResponse,
  GalleryTagsResponse,
  ImageStorageNodesSnapshot,
  ImageStorageSummary,
  ImageTaskDetailResponse,
  ImageTasksListResponse,
  ImageTasksQuery,
  ModelCatalogSnapshot,
  MonitorCallDetailResult,
  MonitorCallRecord,
  MonitorDashboardSeriesPoint,
  MonitorRealtimeDashboard,
  MonitorRealtimeQuery,
  MonitorRealtimeSnapshot,
  OverviewCallsSnapshot,
  OverviewPoolSnapshot,
  OverviewStatsBucket,
  OverviewStatsRange,
  OverviewStatsSnapshot,
  PendingVerificationsQuery,
  PendingVerificationsResponse,
  PrivateMediaBlobResult,
  ProxyAggregateSnapshot,
  ProxyGroupsListSnapshot,
  ProxyProfilesListSnapshot,
  ProxyRuntimeSnapshot,
  ProxySettingsSnapshot,
  RuntimeLogsQuery,
  RuntimeLogsResponse,
  StorageSyncStatusSnapshot,
  SystemLogsQuery,
  SystemLogsResponse,
} from '@/contracts/console'
import { composePrivateMediaUrl } from '@/lib/mediaPaths'
import { clearOpsHandoff } from '@/lib/opsHandoff'
import {
  DEMO_ACCOUNT_DETAILS,
  DEMO_SNAPSHOT_AT,
  computeOverviewSnapshot,
  toAccountSummaryRecord,
} from './dataset'

export const DEMO_PASSWORD = 'demo'

/** 1x1 像素合法 PNG 二进制样本，供演示预览模式合成受控私图 Blob */
const DEMO_1X1_PNG_BYTES = new Uint8Array([
  0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
  0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
  0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
  0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
  0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
  0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
  0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
  0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
  0x42, 0x60, 0x82,
])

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

export type TestScenarioMode = 'normal' | 'slow' | 'fail-next'
export interface TestControlState { mode: TestScenarioMode; failNextArmed: boolean; dropOneOnNextRefresh: boolean }
export interface TestControlHandle { getState: () => TestControlState; subscribe: (listener: () => void) => () => void; setMode: (mode: TestScenarioMode) => void; armFailNext: () => void; armDropOneOnNextRefresh: () => void; reset: () => void }
export interface DemoServicesBundle {
  auth: ConsoleAuthService
  dataSource: ConsoleDataSource
  demoControls: TestControlHandle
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
    displayName: '管理员',
    version: __APP_VERSION__,
    setup: {
      state: 'installed',
      database: null,
    },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }
  const authListeners = new Set<() => void>()

  let controlState: TestControlState = {
    mode: 'normal',
    failNextArmed: false,
    dropOneOnNextRefresh: false,
  }
  const controlListeners = new Set<() => void>()
  const demoBlobUrls = new Set<string>()

  const revokeDemoBlobUrls = () => {
    for (const url of Array.from(demoBlobUrls)) {
      demoBlobUrls.delete(url)
      try {
        URL.revokeObjectURL(url)
      } catch {
        // 忽略释放异常
      }
    }
  }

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
      clearOpsHandoff()
      revokeDemoBlobUrls()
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

  const demoControls: TestControlHandle = {
    getState: () => controlState,
    subscribe: (listener) => {
      controlListeners.add(listener)
      return () => {
        controlListeners.delete(listener)
      }
    },
    setMode: (mode: TestScenarioMode) => {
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
    mode: 'real',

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
            scope: 'sql',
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
        () => {
          const baseSnapshot: MonitorRealtimeSnapshot = {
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
              activeCapacity: 200,
              activeTruncated: false,
              events: 0,
              eventsCapacity: 200,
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
          }

          if (query?.view !== 'dashboard') {
            return baseSnapshot
          }

          const rangeSeconds = query.rangeSeconds === 900 ? 900 : 300
          const asOfUnix = Math.floor(Date.parse(DEMO_SNAPSHOT_AT) / 1000)
          const stepCount = rangeSeconds / 5 + 1
          const series: MonitorDashboardSeriesPoint[] = []
          for (let i = 0; i < stepCount; i += 1) {
            const pointUnix = asOfUnix - rangeSeconds + i * 5
            series.push({
              at: new Date(pointUnix * 1000).toISOString(),
              atUnix: pointUnix,
              covered: true,
              rpm: 0,
              active: 0,
              p95DurationMs: null,
              p95Overflow: false,
              p95Degraded: false,
              failed5s: 0,
              rateLimited5s: 0,
            })
          }

          const dashboard: MonitorRealtimeDashboard = {
            epoch: 'demo-monitor-epoch-1',
            asOf: DEMO_SNAPSHOT_AT,
            asOfUnix,
            rangeSeconds,
            windowSeconds: 60,
            coverageSeconds: 60,
            complete: true,
            clockReset: false,
            totals: {
              starts: 0,
              rps: 0,
              active: 0,
              completed: 0,
              success: 0,
              failed: 0,
              rateLimited: 0,
              timeout: 0,
              unknown: 0,
              exceptions: 0,
              successRate: null,
              avgDurationMs: null,
              p95DurationMs: null,
              p95Approx: true,
              p95LowerMs: null,
              p95Overflow: false,
              p95Degraded: false,
              durationSampleCount: 0,
              slowCount: 0,
              verySlowCount: 0,
            },
            lines: [
              {
                key: 'chatgpt:web',
                channelId: 'chatgpt',
                lineId: 'web',
                label: 'ChatGPT Web',
                active: 0,
                assigned: 0,
                completed: 0,
                success: 0,
                failed: 0,
                rateLimited: 0,
                timeout: 0,
                unknown: 0,
                exceptions: 0,
                successRate: null,
                avgDurationMs: null,
                p95DurationMs: null,
                p95Approx: true,
                p95LowerMs: null,
                p95Overflow: false,
                p95Degraded: false,
                durationSampleCount: 0,
              },
              {
                key: 'chatgpt:codex',
                channelId: 'chatgpt',
                lineId: 'codex',
                label: 'ChatGPT Codex',
                active: 0,
                assigned: 0,
                completed: 0,
                success: 0,
                failed: 0,
                rateLimited: 0,
                timeout: 0,
                unknown: 0,
                exceptions: 0,
                successRate: null,
                avgDurationMs: null,
                p95DurationMs: null,
                p95Approx: true,
                p95LowerMs: null,
                p95Overflow: false,
                p95Degraded: false,
                durationSampleCount: 0,
              },
              {
                key: 'vivify:vivify',
                channelId: 'vivify',
                lineId: 'vivify',
                label: 'Vivify',
                active: 0,
                assigned: 0,
                completed: 0,
                success: 0,
                failed: 0,
                rateLimited: 0,
                timeout: 0,
                unknown: 0,
                exceptions: 0,
                successRate: null,
                avgDurationMs: null,
                p95DurationMs: null,
                p95Approx: true,
                p95LowerMs: null,
                p95Overflow: false,
                p95Degraded: false,
                durationSampleCount: 0,
              },
              {
                key: 'igly:igly',
                channelId: 'igly',
                lineId: 'igly',
                label: 'igly',
                active: 0,
                assigned: 0,
                completed: 0,
                success: 0,
                failed: 0,
                rateLimited: 0,
                timeout: 0,
                unknown: 0,
                exceptions: 0,
                successRate: null,
                avgDurationMs: null,
                p95DurationMs: null,
                p95Approx: true,
                p95LowerMs: null,
                p95Overflow: false,
                p95Degraded: false,
                durationSampleCount: 0,
              },
            ],
            unassigned: {
              active: 0,
              completed: 0,
              success: 0,
              failed: 0,
              rateLimited: 0,
              timeout: 0,
              unknown: 0,
              exceptions: 0,
            },
            series,
            detailScope: {
              activeReturned: 0,
              activeTotal: 0,
              activeCapacity: 200,
              activeTruncated: false,
              recentReturned: 0,
              recentRetained: 0,
              recentCapacity: 1000,
              exceptionsReturned: 0,
              exceptionsRetained: 0,
              exceptionsCapacity: 50,
              exceptionsTruncated: false,
              eventsReturned: 0,
              eventsRetained: 0,
              eventsCapacity: 200,
            },
            exceptions: [],
          }

          return {
            ...baseSnapshot,
            dashboard,
          }
        },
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

    getMonitorCallDetailWithMeta: (
      callId: string,
      _options?: { view?: 'dashboard' },
      signal?: AbortSignal,
    ) =>
      runSimulatedRead<MonitorCallDetailResult>(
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

    // --- F3 只读演示夹具（绝不虚构任何密钥签发/轮换/删除或代理/设置写成功） ---

    listApiKeys: (signal?: AbortSignal) =>
      runSimulatedRead<ApiKeyListSnapshot>(
        '应用密钥列表',
        () => ({
          generation: 4,
          items: [
            {
              id: 'demo-key-all-01',
              name: '演示生产网关（全渠道）',
              keyPrefix: 'sk-...9a2f',
              enabled: true,
              allowedChannels: null,
              allowedRoutes: null,
              ipAllow: ['198.51.100.0/24'],
              ipDeny: [],
              createdAt: '2026-12-10T02:00:00Z',
              rotatedAt: '2026-12-20T06:30:00Z',
              lastUsedAt: '2026-12-29T05:10:00Z',
              usageSummary: {
                totalCalls: 428,
                successCalls: 416,
                failedCalls: 12,
              },
            },
            {
              id: 'demo-key-codex-02',
              name: '演示设计协作端（限定渠道与 Codex）',
              keyPrefix: 'sk-...4c8d',
              enabled: true,
              allowedChannels: ['chatgpt', 'vivify'],
              allowedRoutes: ['codex'],
              ipAllow: ['2001:db8:10::/48'],
              ipDeny: ['203.0.113.42'],
              createdAt: '2026-12-18T08:15:00Z',
              rotatedAt: null,
              lastUsedAt: '2026-12-29T04:45:00Z',
              usageSummary: {
                totalCalls: 164,
                successCalls: 159,
                failedCalls: 5,
              },
            },
            {
              id: 'demo-key-legacy-03',
              name: '演示历史旧渠道密钥（零可用授权）',
              keyPrefix: 'sk-...1e0b',
              enabled: false,
              allowedChannels: [],
              allowedRoutes: null,
              ipAllow: [],
              ipDeny: [],
              createdAt: '2026-11-05T11:20:00Z',
              rotatedAt: null,
              lastUsedAt: null,
              usageSummary: {
                totalCalls: 19,
                successCalls: 14,
                failedCalls: 5,
              },
            },
          ],
        }),
        signal,
      ),

    listProxyGroups: (signal?: AbortSignal) =>
      runSimulatedRead<ProxyGroupsListSnapshot>(
        '代理组列表',
        () => ({
          generation: 2,
          groups: [
            {
              id: 'demo-egress-main',
              name: '演示主力代理组',
              strategy: 'round_robin',
              rotationIntervalMinutes: 0,
              enabled: true,
              notes: '演示预览只读样本，不含真实出口地址',
              nodes: [
                {
                  id: 'demo-node-a',
                  name: '演示节点 A（默认并发 30）',
                  url: 'http://[REDACTED]@proxy-a.demo.invalid:8080',
                  enabled: true,
                  imageConcurrencyLimit: 30,
                  notes: '标准并发示例',
                },
                {
                  id: 'demo-node-b',
                  name: '演示节点 B（不限并发 0）',
                  url: 'socks5://[REDACTED]@proxy-b.demo.invalid:1080',
                  enabled: true,
                  imageConcurrencyLimit: 0,
                  notes: '0 表示不限并发',
                },
              ],
            },
            {
              id: 'demo-egress-window',
              name: '演示时间窗代理组',
              strategy: 'time_window',
              rotationIntervalMinutes: 15,
              enabled: true,
              notes: '每 15 分钟轮换节点',
              nodes: [
                {
                  id: 'demo-node-c',
                  name: '演示节点 C（停用）',
                  url: 'http://proxy-c.demo.invalid:8080',
                  enabled: false,
                  imageConcurrencyLimit: 12,
                  notes: '',
                },
              ],
            },
          ],
        }),
        signal,
      ),

    listProxyProfiles: (signal?: AbortSignal) =>
      runSimulatedRead<ProxyProfilesListSnapshot>(
        '命名代理配置列表',
        () => ({
          generation: 2,
          profiles: [
            {
              id: 'demo-legacy-profile',
              name: '演示历史命名出口',
              proxy: 'http://[REDACTED]@legacy.demo.invalid:3128',
              noProxy: 'localhost,127.0.0.1',
              enabled: true,
              notes: '仅作历史命名配置兼容展示',
            },
          ],
        }),
        signal,
      ),

    getProxyAggregate: (signal?: AbortSignal) =>
      runSimulatedRead<ProxyAggregateSnapshot>(
        '代理聚合快照',
        () => ({
          defaultRef: 'group:demo-egress-main',
          fallbackRef: '',
          hasDefaultProxy: true,
          hasFallbackProxy: false,
          groups: [
            {
              id: 'demo-egress-main',
              name: '演示主力代理组',
              enabled: true,
              strategy: 'round_robin',
              rotationIntervalMinutes: 0,
              notes: '演示预览只读样本，不含真实出口地址',
              nodes: [
                {
                  id: 'demo-node-a',
                  name: '演示节点 A（默认并发 30）',
                  enabled: true,
                  hasUrl: true,
                  maskedUrl: 'http://[REDACTED]@proxy-a.demo.invalid:8080',
                  imageConcurrencyLimit: 30,
                  lastLatencyMs: 142,
                  failCount: 0,
                  lastError: null,
                  lastCheckedAt: DEMO_SNAPSHOT_AT,
                  lastErrorAt: null,
                  cooldownUntil: null,
                },
                {
                  id: 'demo-node-b',
                  name: '演示节点 B（不限并发 0）',
                  enabled: true,
                  hasUrl: true,
                  maskedUrl: 'socks5://[REDACTED]@proxy-b.demo.invalid:1080',
                  imageConcurrencyLimit: 0,
                  lastLatencyMs: 186,
                  failCount: 0,
                  lastError: null,
                  lastCheckedAt: DEMO_SNAPSHOT_AT,
                  lastErrorAt: null,
                  cooldownUntil: null,
                },
              ],
            },
          ],
          namedProfiles: [
            {
              id: 'demo-legacy-profile',
              name: '演示历史命名出口',
              enabled: true,
              hasProxy: true,
              maskedUrl: 'http://[REDACTED]@legacy.demo.invalid:3128',
              notes: '仅作历史命名配置兼容展示',
            },
          ],
          accountGroups: [],
          runtime: {
            enabled: false,
            egressMode: 'direct',
            hasProxy: false,
            maskedProxyUrl: '',
            hasResourceProxy: false,
            maskedResourceProxyUrl: '',
            skipSslVerify: false,
            resetSessionStatusCodes: [403],
            clearance: {
              enabled: false,
              mode: 'none',
              hasCfClearance: false,
              hasCfCookies: false,
              hasFlaresolverrUrl: false,
              hasUserAgent: false,
              refreshInterval: 0,
              timeoutSec: 30,
            },
          },
        }),
        signal,
      ),

    getProxyRuntime: (signal?: AbortSignal) =>
      runSimulatedRead<ProxyRuntimeSnapshot>(
        '代理运行态',
        () => ({
          runtime: {
            enabled: false,
            egressMode: 'direct',
            hasProxy: false,
            maskedProxyUrl: '',
            hasResourceProxy: false,
            maskedResourceProxyUrl: '',
            skipSslVerify: false,
            resetSessionStatusCodes: [403],
            clearance: {
              enabled: false,
              mode: 'none',
              hasCfClearance: false,
              hasCfCookies: false,
              hasFlaresolverrUrl: false,
              hasUserAgent: false,
              refreshInterval: 0,
              timeoutSec: 30,
            },
          },
          status: {
            enabled: false,
            egressMode: 'direct',
            egressKey: 'group:demo-egress-main',
            egressLabel: '演示主力代理组',
            proxySource: 'default',
            hasProxy: true,
            imageConcurrencyLimit: 30,
            skipSslVerify: false,
            clearanceEnabled: false,
            clearanceMode: 'none',
            hasClearanceBundle: false,
            cachedClearanceHosts: [],
          },
        }),
        signal,
      ),

    getProxySettings: (signal?: AbortSignal) =>
      runSimulatedRead<ProxySettingsSnapshot>(
        '代理出口设置',
        () => ({
          proxy: 'group:demo-egress-main',
          fallbackProxy: '',
          hasProxy: true,
          hasFallbackProxy: false,
          legacyBasicProxy: '',
          proxyRuntime: {
            enabled: false,
            egressMode: 'direct',
            hasProxy: false,
            proxyUrl: '',
            hasResourceProxy: false,
            resourceProxyUrl: '',
            skipSslVerify: false,
            resetSessionStatusCodes: [403],
            clearance: {
              enabled: false,
              mode: 'none',
              hasCfClearance: false,
              hasCfCookies: false,
              refreshInterval: null,
              timeoutSec: 30,
              warmUpOnStart: false,
            },
          },
          generation: 3,
        }),
        signal,
      ),

    // --- F4 只读演示样本（日志、图片任务、图库、存储状态、模型目录与待核验；所有 F4 写操作保持 undefined） ---

    listSystemLogs: (query?: SystemLogsQuery, signal?: AbortSignal) =>
      runSimulatedRead<SystemLogsResponse>(
        '系统日志',
        () => {
          const allItems: SystemLogsResponse['items'] = [
            {
              id: 'demo-log-01',
              hasServerId: true,
              rowKey: 'demo-log-01',
              timestamp: '2026-12-29T13:18:10+08:00',
              type: 'call',
              channel: 'chatgpt',
              status: 'success',
              endpoint: '/v1/images/generations',
              model: 'gpt-image-2.6',
              account: 'cg***@demo.invalid',
              accountId: 'acc-cgpt-01',
              conversationId: 'demo-conv-01',
              durationMs: 4820,
              summary: '文生图完成（演示样本）',
              detail: {
                endpoint: '/v1/images/generations',
                model: 'gpt-image-2.6',
                status: 'success',
                statusCode: 200,
                durationMs: 4820,
                taskId: 'demo-task-001',
                channel: 'chatgpt',
                channelId: 'chatgpt',
                callerKind: 'api_key',
                apiKeyId: 'demo-key-all-01',
                keyId: 'demo-key-all-01',
                lineId: 'codex',
                proxySource: 'group:demo-egress-main',
              },
              rawWireItem: {
                id: 'demo-log-01',
                time: '2026-12-29T13:18:10+08:00',
                type: 'call',
                channel: 'chatgpt',
                summary: '文生图完成（演示样本）',
                detail: {
                  endpoint: '/v1/images/generations',
                  model: 'gpt-image-2.6',
                  status: 'success',
                  task_id: 'demo-task-001',
                  channel_id: 'chatgpt',
                  caller_kind: 'api_key',
                  api_key_id: 'demo-key-all-01',
                },
              },
            },
            {
              id: 'demo-log-02',
              hasServerId: true,
              rowKey: 'demo-log-02',
              timestamp: '2026-12-29T13:12:44+08:00',
              type: 'call',
              channel: 'vivify',
              status: 'failed',
              endpoint: '/api/diagnostics/images',
              model: 'vivify-wan-2.7-image',
              account: 'vv***@demo.invalid',
              accountId: 'acc-vvfy-01',
              conversationId: '',
              durationMs: 19240,
              summary: '受理后超时转待核验（演示样本）',
              detail: {
                endpoint: '/api/diagnostics/images',
                model: 'vivify-wan-2.7-image',
                status: 'failed',
                statusCode: 504,
                durationMs: 19240,
                taskId: 'demo-task-pending-002',
                channel: 'vivify',
                channelId: 'vivify',
                callerKind: 'admin_diagnostic',
                lineId: 'vivify',
                errorCode: 'verification_pending',
              },
              rawWireItem: {
                id: 'demo-log-02',
                time: '2026-12-29T13:12:44+08:00',
                type: 'call',
                channel: 'vivify',
                summary: '受理后超时转待核验（演示样本）',
                detail: {
                  endpoint: '/api/diagnostics/images',
                  model: 'vivify-wan-2.7-image',
                  status: 'failed',
                  task_id: 'demo-task-pending-002',
                  channel_id: 'vivify',
                  caller_kind: 'admin_diagnostic',
                  error_code: 'verification_pending',
                },
              },
            },
          ]

          const channel = query?.channel?.trim().toLowerCase() ?? ''
          const status = query?.status?.trim().toLowerCase() ?? ''
          const search = query?.search?.trim().toLowerCase() ?? ''
          const filtered = allItems.filter((item) => {
            if (channel && channel !== 'all' && item.channel !== channel) {
              return false
            }
            if (status && status !== 'all' && item.status !== status) {
              return false
            }
            if (search) {
              const haystack = `${item.summary} ${item.model} ${item.endpoint} ${item.detail.taskId ?? ''}`.toLowerCase()
              if (!haystack.includes(search)) return false
            }
            return true
          })

          const limit = query?.limit ?? 20
          const offset = query?.offset ?? 0
          const items = filtered.slice(offset, offset + limit)

          return {
            items,
            total: filtered.length,
            limit,
            offset,
            hasMore: offset + items.length < filtered.length,
            facets: {
              statuses: { success: 1, failed: 1 },
              endpoints: {
                '/v1/images/generations': 1,
                '/api/diagnostics/images': 1,
              },
              models: {
                'gpt-image-2.6': 1,
                'vivify-wan-2.7-image': 1,
              },
              accounts: {
                'acc-cgpt-01': 1,
                'acc-vvfy-01': 1,
              },
            },
            stats: {
              total: filtered.length,
              success: filtered.filter((i) => i.status === 'success').length,
              failed: filtered.filter((i) => i.status === 'failed').length,
              limited: 0,
              image: filtered.length,
            },
            facetsScope: 'sql',
            statsScope: 'sql',
            totalScope: 'sql',
          }
        },
        signal,
      ),

    listRuntimeLogs: (query?: RuntimeLogsQuery, signal?: AbortSignal) =>
      runSimulatedRead<RuntimeLogsResponse>(
        '运行日志',
        () => {
          const allItems: RuntimeLogsResponse['items'] = [
            {
              id: 'rt-demo-02',
              time: '2026-12-29T13:19:02+08:00',
              level: 'info',
              source: 'memory',
              message: '[demo] media sync worker idle (0 pending jobs)',
            },
            {
              id: 'rt-demo-01',
              time: '2026-12-29T13:18:10+08:00',
              level: 'warning',
              source: 'memory',
              message: '[demo] task demo-task-pending-002 awaiting verification',
            },
          ]
          const level = query?.level?.trim().toLowerCase() ?? ''
          const search = query?.search?.trim().toLowerCase() ?? ''
          const filtered = allItems.filter((item) => {
            if (level && level !== 'all' && item.level !== level) return false
            if (
              search &&
              !`${item.level} ${item.message}`.toLowerCase().includes(search)
            ) {
              return false
            }
            return true
          })
          const limit = query?.limit ?? 500
          const offset = query?.offset ?? 0
          return {
            items: filtered.slice(offset, offset + limit),
            total: filtered.length,
            limit,
            offset,
            sources: { memory: true, files: [] },
            memoryCapacity: 1000,
          }
        },
        signal,
      ),

    listImageTasks: (query?: ImageTasksQuery, signal?: AbortSignal) =>
      runSimulatedRead<ImageTasksListResponse>(
        '图片任务列表',
        () => {
          const allItems: ImageTasksListResponse['items'] = [
            {
              taskId: 'demo-task-001',
              createdAt: 1798521490,
              updatedAt: 1798521495,
              operation: 'generate',
              channelId: 'chatgpt',
              lineId: 'codex',
              model: 'gpt-image-2.6',
              callerKind: 'api_key',
              callerLabel: '演示生产网关（全渠道）',
              status: 'succeeded',
              requestedCount: 1,
              succeededCount: 1,
              elapsedMs: 4820,
              generationState: 'succeeded',
              settlementState: 'settled',
              storageSummary: {
                total: 1,
                localAvailable: 1,
                stagingAvailable: 0,
                webdavAvailable: 1,
                pendingSync: 0,
                syncFailed: 0,
                expired: 0,
                unavailable: 0,
              },
              recoveryState: 'none',
              recoveryReasonCode: '',
            },
            {
              taskId: 'demo-task-pending-002',
              createdAt: 1798521164,
              updatedAt: 1798521183,
              operation: 'generate',
              channelId: 'vivify',
              lineId: 'vivify',
              model: 'vivify-wan-2.7-image',
              callerKind: 'admin_diagnostic',
              callerLabel: '管理员单图检测',
              status: 'pending_verification',
              requestedCount: 1,
              succeededCount: 0,
              elapsedMs: 19240,
              generationState: 'pending_verification',
              settlementState: 'not_succeeded',
              storageSummary: {
                total: 0,
                localAvailable: 0,
                stagingAvailable: 0,
                webdavAvailable: 0,
                pendingSync: 0,
                syncFailed: 0,
                expired: 0,
                unavailable: 0,
              },
              recoveryState: 'manual_required',
              recoveryReasonCode: 'uncertain_acceptance',
            },
          ]

          const channel = query?.channel?.trim().toLowerCase() ?? ''
          const status = query?.status?.trim().toLowerCase() ?? ''
          const taskId = query?.taskId?.trim() ?? ''
          const filtered = allItems.filter((item) => {
            if (taskId && item.taskId !== taskId) return false
            if (channel && channel !== 'all' && item.channelId !== channel) {
              return false
            }
            if (status && status !== 'all' && item.status !== status) {
              return false
            }
            return true
          })

          const pageSize = query?.pageSize ?? 20
          const page = Math.max(1, query?.page ?? 1)
          const start = (page - 1) * pageSize
          return {
            items: filtered.slice(start, start + pageSize),
            total: filtered.length,
            page,
            pageSize,
            asOf: DEMO_SNAPSHOT_AT,
          }
        },
        signal,
      ),

    getImageTaskDetail: (taskId: string, signal?: AbortSignal) =>
      runSimulatedRead<ImageTaskDetailResponse>(
        '图片任务详情',
        () => {
          if (taskId === 'demo-task-pending-002') {
            return {
              item: {
                taskId: 'demo-task-pending-002',
                createdAt: 1798521164,
                updatedAt: 1798521183,
                operation: 'generate',
                channelId: 'vivify',
                lineId: 'vivify',
                model: 'vivify-wan-2.7-image',
                callerKind: 'admin_diagnostic',
                callerLabel: '管理员单图检测',
                status: 'pending_verification',
                requestedCount: 1,
                succeededCount: 0,
                elapsedMs: 19240,
                generationState: 'pending_verification',
                settlementState: 'not_succeeded',
                storageSummary: {
                  total: 0,
                  localAvailable: 0,
                  stagingAvailable: 0,
                  webdavAvailable: 0,
                  pendingSync: 0,
                  syncFailed: 0,
                  expired: 0,
                  unavailable: 0,
                },
                recoveryState: 'manual_required',
                recoveryReasonCode: 'uncertain_acceptance',
                accountAlias: 'vv***@demo.invalid',
                errorCode: 'verification_pending',
                errorHttpStatus: 504,
              },
              artifacts: [],
              settlement: {
                state: 'not_succeeded',
                taskUsageRecorded: false,
                dedupUsageSettled: false,
                usageEntryPresent: false,
                usageEntryAggregatedOrPruned: false,
                settledCount: 0,
              },
              recovery: {
                state: 'manual_required',
                reasonCode: 'uncertain_acceptance',
                canAutoRecover: false,
                externalAttempts: 2,
                maxExternalAttempts: 2,
                localAttempts: 0,
                nextAttemptAt: 0,
                deadlineAt: 1798521783,
                source: 'checkpoint',
              },
              relatedLogs: {
                items: [
                  {
                    id: 'demo-log-02',
                    time: '2026-12-29T13:12:44+08:00',
                    statusCode: 504,
                    statusBucket: 'failed',
                    endpoint: '/api/diagnostics/images',
                    channelId: 'vivify',
                    model: 'vivify-wan-2.7-image',
                    errorCode: 'verification_pending',
                    summary: '受理后超时转待核验（演示样本）',
                  },
                ],
                truncated: false,
              },
              asOf: DEMO_SNAPSHOT_AT,
            }
          }
          if (taskId === 'demo-task-001') {
            return {
              item: {
                taskId: 'demo-task-001',
                createdAt: 1798521490,
                updatedAt: 1798521495,
                operation: 'generate',
                channelId: 'chatgpt',
                lineId: 'codex',
                model: 'gpt-image-2.6',
                callerKind: 'api_key',
                callerLabel: '演示生产网关（全渠道）',
                status: 'succeeded',
                requestedCount: 1,
                succeededCount: 1,
                elapsedMs: 4820,
                generationState: 'succeeded',
                settlementState: 'settled',
                storageSummary: {
                  total: 1,
                  localAvailable: 1,
                  stagingAvailable: 0,
                  webdavAvailable: 1,
                  pendingSync: 0,
                  syncFailed: 0,
                  expired: 0,
                  unavailable: 0,
                },
                recoveryState: 'none',
                recoveryReasonCode: '',
                accountAlias: 'cg***@demo.invalid',
                errorCode: '',
                errorHttpStatus: null,
              },
              artifacts: [
                {
                  imageIndex: 0,
                  rel: '2026-12-29/demo-sample-01.png',
                  url: '/images/2026-12-29/demo-sample-01.png',
                  thumbnailUrl: '/image-thumbnails/2026-12-29/demo-sample-01.png',
                  mimeType: 'image/png',
                  size: DEMO_1X1_PNG_BYTES.byteLength,
                  width: 1024,
                  height: 1024,
                  storageMode: 'local+webdav',
                  replicaStatus: 'synced',
                  readable: true,
                  statusCode: 'available',
                  local: true,
                  webdav: true,
                  localAvailable: true,
                  webdavAvailable: true,
                  stagingAvailable: false,
                  expired: false,
                  localExpired: false,
                  remoteExpired: false,
                  remoteExpiresInSeconds: null,
                  webdavNodeId: 'demo-wd-main',
                  webdavNodeDisabled: false,
                  lastSyncError: '',
                },
              ],
              settlement: {
                state: 'settled',
                taskUsageRecorded: true,
                dedupUsageSettled: true,
                usageEntryPresent: true,
                usageEntryAggregatedOrPruned: false,
                settledCount: 1,
              },
              recovery: {
                state: 'none',
                reasonCode: '',
                canAutoRecover: false,
                externalAttempts: 0,
                maxExternalAttempts: 0,
                localAttempts: 0,
                nextAttemptAt: 0,
                deadlineAt: 0,
                source: '',
              },
              relatedLogs: {
                items: [
                  {
                    id: 'demo-log-01',
                    time: '2026-12-29T13:18:10+08:00',
                    statusCode: 200,
                    statusBucket: 'success',
                    endpoint: '/v1/images/generations',
                    channelId: 'chatgpt',
                    model: 'gpt-image-2.6',
                    errorCode: '',
                    summary: '文生图完成（演示样本）',
                  },
                ],
                truncated: false,
              },
              asOf: DEMO_SNAPSHOT_AT,
            }
          }
          throw new ConsoleServiceError({
            kind: 'validation',
            status: 404,
            code: 'task_not_found',
            message: '任务不存在或已被清理',
            outcomeUnknown: false,
          })
        },
        signal,
      ),

    listGalleryImages: (query: GalleryImagesQuery, signal?: AbortSignal) =>
      runSimulatedRead<GalleryImagesResponse>(
        '图库列表',
        () => {
          const sampleItems: GalleryImagesResponse['items'] = [
            {
              rel: '2026-12-29/demo-sample-01.png',
              path: '2026-12-29/demo-sample-01.png',
              name: 'demo-sample-01.png',
              filename: 'demo-sample-01.png',
              type: 'image',
              storage: 'local+webdav',
              createdAt: '2026-12-29T13:18:15+08:00',
              date: '2026-12-29',
              mtime: 1798521495,
              size: DEMO_1X1_PNG_BYTES.byteLength,
              width: 1024,
              height: 1024,
              sha256: 'demo-sha256-0001',
              url: '/images/2026-12-29/demo-sample-01.png',
              thumbnailUrl: '/image-thumbnails/2026-12-29/demo-sample-01.png',
              tags: ['演示', '海报'],
              channelId: 'chatgpt',
              model: 'gpt-image-2.6',
              operation: 'generate',
              taskId: 'demo-task-001',
              callId: 'demo-log-01',
              traceId: 'demo-trace-01',
              local: true,
              webdav: true,
              stagingAvailable: false,
              expired: false,
              localExpired: false,
              remoteExpired: false,
              expiresInSeconds: 1_296_000,
              remoteExpiresInSeconds: null,
              firstVerifiedAt: '2026-12-29T13:18:20+08:00',
              webdavNodeId: 'demo-wd-main',
              webdavNodeDisabled: false,
              replicaStatus: 'synced',
              lastSyncError: '',
            },
          ]

          const channel = query.channel?.trim().toLowerCase() ?? ''
          const tag = query.tag?.trim() ?? ''
          const search = query.search?.trim().toLowerCase() ?? ''
          const filtered = sampleItems.filter((item) => {
            if (channel && channel !== 'all' && item.channelId !== channel) {
              return false
            }
            if (tag && tag !== 'all' && !item.tags.includes(tag)) {
              return false
            }
            if (
              search &&
              !`${item.name} ${item.rel} ${item.tags.join(' ')}`
                .toLowerCase()
                .includes(search)
            ) {
              return false
            }
            return true
          })

          const limit = Math.max(1, query.limit)
          const offset = Math.max(0, query.offset ?? 0)
          const pageItems = filtered.slice(offset, offset + limit)
          const pageSize = limit
          const page = Math.floor(offset / pageSize) + 1
          const pageCount = Math.max(1, Math.ceil(filtered.length / pageSize))

          return {
            items: pageItems,
            groups:
              pageItems.length > 0
                ? [{ date: '2026-12-29', items: pageItems }]
                : [],
            total: filtered.length,
            totalSize: filtered.reduce((acc, i) => acc + i.size, 0),
            counts: {
              all: filtered.length,
              image: filtered.length,
              video: 0,
              music: 0,
            },
            mediaType: query.mediaType ?? 'all',
            limit,
            offset,
            hasMore: offset + pageItems.length < filtered.length,
            page,
            pageSize,
            pageCount,
            retentionDays: 15,
          }
        },
        signal,
      ),

    listGalleryTags: (signal?: AbortSignal) =>
      runSimulatedRead<GalleryTagsResponse>(
        '图库标签',
        () => ({ tags: ['演示', '海报'] }),
        signal,
      ),

    getImageStorageSummary: (signal?: AbortSignal) =>
      runSimulatedRead<ImageStorageSummary>(
        '图库存储统计',
        () => ({
          diskTotalMb: 102_400,
          diskUsedMb: 42_000,
          diskFreeMb: 60_400,
          imageCount: 1,
          imageSizeMb: 0,
          imageSizeBytes: DEMO_1X1_PNG_BYTES.byteLength,
          catalogCount: 1,
        }),
        signal,
      ),

    getImageStorageNodes: (signal?: AbortSignal) =>
      runSimulatedRead<ImageStorageNodesSnapshot>(
        '存储节点列表',
        () => ({
          defaultNodeId: 'demo-wd-main',
          nodes: [
            { id: 'demo-wd-main', name: '演示 WebDAV 主节点', enabled: true },
            { id: 'demo-wd-cold', name: '演示归档节点（停用）', enabled: false },
          ],
          generation: 3,
        }),
        signal,
      ),

    getStorageSyncStatus: (_options, signal?: AbortSignal) =>
      runSimulatedRead<StorageSyncStatusSnapshot>(
        '同步队列状态',
        () => ({
          paused: false,
          total: 1,
          pending: 0,
          running: 0,
          cleanupStaging: 0,
          succeeded: 1,
          failed: 0,
          pausedNodeDisabled: 0,
          activeBatchId: '',
          batchTotal: 0,
          batchSucceeded: 0,
          batchFailed: 0,
          batchPending: 0,
          recentErrors: [],
        }),
        signal,
      ),

    getModelCatalog: (signal?: AbortSignal) =>
      runSimulatedRead<ModelCatalogSnapshot>(
        '实时图片模型目录',
        () => ({
          object: 'model_catalog',
          openaiModelsEndpoint: '/v1/models',
          source: { image: 'runtime' },
          lines: [
            {
              channelId: 'chatgpt',
              lineId: 'web',
              enabled: true,
              wired: true,
              status: 'ready',
              configuredAccounts: 2,
              availableAccounts: 2,
              supportsImage: true,
              supportsEdit: true,
              models: ['gpt-image-2.6'],
            },
            {
              channelId: 'chatgpt',
              lineId: 'codex',
              enabled: true,
              wired: true,
              status: 'ready',
              configuredAccounts: 2,
              availableAccounts: 1,
              supportsImage: true,
              supportsEdit: true,
              models: ['gpt-image-2.6'],
            },
            {
              channelId: 'vivify',
              lineId: 'vivify',
              enabled: true,
              wired: true,
              status: 'ready',
              configuredAccounts: 2,
              availableAccounts: 1,
              supportsImage: true,
              supportsEdit: false,
              models: ['vivify-wan-2.7-image'],
            },
            {
              channelId: 'igly',
              lineId: 'igly',
              enabled: true,
              wired: true,
              status: 'ready',
              configuredAccounts: 1,
              availableAccounts: 1,
              supportsImage: true,
              supportsEdit: false,
              models: ['igly-flash'],
            },
          ],
          imageModels: ['gpt-image-2.6', 'vivify-wan-2.7-image', 'igly-flash'],
          allModels: ['gpt-image-2.6', 'vivify-wan-2.7-image', 'igly-flash'],
        }),
        signal,
      ),

    listPendingVerifications: (
      query?: PendingVerificationsQuery,
      signal?: AbortSignal,
    ) =>
      runSimulatedRead<PendingVerificationsResponse>(
        '待核验任务列表',
        () => {
          const allItems: PendingVerificationsResponse['items'] = [
            {
              taskId: 'demo-task-pending-002',
              source: 'image_task',
              callerKind: 'admin_diagnostic',
              callerLabel: '管理员单图检测',
              operation: 'generate',
              channelId: 'vivify',
              lineId: 'vivify',
              model: 'vivify-wan-2.7-image',
              accountAlias: 'vv***@demo.invalid',
              requestedCount: 1,
              outboundCount: 1,
              succeededCount: 0,
              status: 'pending_verification',
              usageRecorded: false,
              errorHttpStatus: 504,
              errorCode: 'verification_pending',
              errorType: 'server_error',
              errorMessage: '模拟受理后超时待核验',
              createdAt: 1798521164,
              updatedAt: 1798521183,
              elapsedMs: 19240,
              recoveryState: 'manual_required',
              recoveryReasonCode: 'uncertain_acceptance',
              resolutionToken: 'demo-synthetic-token-002',
            },
          ]
          const taskId = query?.taskId?.trim() ?? ''
          const channel = query?.channel?.trim().toLowerCase() ?? ''
          const filtered = allItems.filter((item) => {
            if (taskId && item.taskId !== taskId) return false
            if (channel && channel !== 'all' && item.channelId !== channel) {
              return false
            }
            return true
          })
          const pageSize = query?.pageSize ?? 50
          const page = Math.max(1, query?.page ?? 1)
          const start = (page - 1) * pageSize
          return {
            items: filtered.slice(start, start + pageSize),
            total: filtered.length,
            page,
            pageSize,
            asOf: DEMO_SNAPSHOT_AT,
          }
        },
        signal,
      ),

    fetchPrivateMediaBlob: (
      rawUrl: string,
      options?: FetchPrivateMediaOptions,
    ) =>
      runSimulatedRead<PrivateMediaBlobResult>(
        '受控私图样本',
        () => {
          const safeUrl = composePrivateMediaUrl(rawUrl, {
            fallbackLogicalPath: options?.fallbackLogicalPath,
          })
          if (!safeUrl) {
            throw new Error('演示模式拒绝非法私有媒体路径。')
          }
          const blob = new Blob([DEMO_1X1_PNG_BYTES], { type: 'image/png' })
          const objectUrl = URL.createObjectURL(blob)
          demoBlobUrls.add(objectUrl)
          let revoked = false
          return {
            blob,
            objectUrl,
            contentType: 'image/png',
            size: blob.size,
            revoke: () => {
              if (revoked) return
              revoked = true
              demoBlobUrls.delete(objectUrl)
              try {
                URL.revokeObjectURL(objectUrl)
              } catch {
                // 忽略释放异常
              }
            },
          }
        },
        options?.signal,
      ),
  }

  return { auth, dataSource, demoControls }
}

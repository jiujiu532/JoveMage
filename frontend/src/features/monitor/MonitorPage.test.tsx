import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { TooltipProvider } from '@/components/ui/tooltip'
import {
  ConsoleServiceError,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type ModelCatalogSnapshot,
  type MonitorCallDetailResult,
  type MonitorCallRecord,
  type MonitorDashboardSeriesPoint,
  type MonitorRealtimeDashboard,
  type MonitorRealtimeQuery,
  type MonitorRealtimeSnapshot,
} from '@/contracts/console'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import {
  clearConsoleHandoff,
  consumeConsoleHandoff,
} from '@/lib/consoleHandoff'
import { MonitorPage, type MonitorPageProps } from './MonitorPage'
import { MonitorTrendChart } from './MonitorTrendChart'
import { formatDurationMs } from './monitorFormat'

interface Deferred<T> {
  promise: Promise<T>
  resolve: (value: T) => void
  reject: (reason?: unknown) => void
}

function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function createMockAuth(initialOverrides?: Partial<AuthSession>) {
  const listeners = new Set<() => void>()
  let session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 1,
    displayName: '管理员',
    version: '1.0.0',
    setup: { state: 'installed', database: null },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
    ...initialOverrides,
  }

  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    initialize: vi.fn(async () => session),
    recheckSetup: vi.fn(async () => session),
    recheckSession: vi.fn(async () => session),
    login: vi.fn(async () => session),
    logout: vi.fn(async () => ({ status: 'logged_out' as const })),
  }

  const updateSession = (patch: Partial<AuthSession>) => {
    session = { ...session, ...patch }
    for (const listener of listeners) {
      listener()
    }
  }

  return { auth, updateSession }
}

function buildSeriesFixture(
  rangeSeconds: 300 | 900,
  options?: {
    idle?: boolean
    uncoveredIndices?: number[]
    peakFailedIdx?: number
    peakRateIdx?: number
  },
): MonitorDashboardSeriesPoint[] {
  const count = rangeSeconds === 900 ? 181 : 61
  const endUnix = 1798610400 // 2026-12-30 14:00:00 UTC+8
  const uncoveredSet = new Set(options?.uncoveredIndices ?? [])
  const out: MonitorDashboardSeriesPoint[] = []
  for (let i = 0; i < count; i += 1) {
    const atUnix = endUnix - (count - 1 - i) * 5
    const covered = !uncoveredSet.has(i)
    const idle = Boolean(options?.idle)
    out.push({
      at: new Date(atUnix * 1000).toISOString(),
      atUnix,
      covered,
      rpm: !covered ? null : idle ? 0 : 9800 + (i % 7) * 80,
      active: !covered ? null : idle ? 0 : 4200 + (i % 5) * 40,
      p95DurationMs: !covered || idle ? null : 28_000 + (i % 6) * 1_500,
      p95Overflow: false,
      p95Degraded: false,
      failed5s:
        covered && options?.peakFailedIdx === i ? 9 : 0,
      rateLimited5s:
        covered && options?.peakRateIdx === i ? 12 : 0,
    })
  }
  return out
}

function createDashboardFixture(
  overrides?: Partial<MonitorRealtimeDashboard>,
): MonitorRealtimeDashboard {
  const rangeSeconds = overrides?.rangeSeconds ?? 300
  const base: MonitorRealtimeDashboard = {
    epoch: 'srv-epoch-1',
    asOf: '2026-12-30T06:00:00.000Z',
    asOfUnix: 1798610400,
    rangeSeconds,
    windowSeconds: 60,
    coverageSeconds: 60,
    complete: true,
    clockReset: false,
    totals: {
      starts: 10_240,
      rps: 170.7,
      active: 4_816,
      completed: 10_000,
      success: 9_930,
      failed: 58,
      rateLimited: 12,
      timeout: 6,
      unknown: 0,
      exceptions: 70,
      successRate: 99.3,
      avgDurationMs: 26_400,
      p95DurationMs: 42_000,
      p95Approx: true,
      p95LowerMs: 39_600,
      p95Overflow: false,
      p95Degraded: false,
      durationSampleCount: 9_995,
      slowCount: 420,
      verySlowCount: 5,
    },
    lines: [
      {
        key: 'chatgpt:web',
        channelId: 'chatgpt',
        lineId: 'web',
        label: 'ChatGPT · Web',
        active: 1_968,
        assigned: 4_096,
        completed: 4_000,
        success: 3_992,
        failed: 6,
        rateLimited: 2,
        timeout: 0,
        unknown: 0,
        exceptions: 8,
        successRate: 99.8,
        avgDurationMs: 24_000,
        p95DurationMs: 38_000,
        p95Approx: true,
        p95LowerMs: 35_800,
        p95Overflow: false,
        p95Degraded: false,
        durationSampleCount: 4_000,
      },
      {
        key: 'chatgpt:codex',
        channelId: 'chatgpt',
        lineId: 'codex',
        label: 'ChatGPT · Codex',
        active: 1_496,
        assigned: 3_072,
        completed: 3_000,
        success: 2_952,
        failed: 38,
        rateLimited: 10,
        timeout: 6,
        unknown: 0,
        exceptions: 48,
        successRate: 98.4,
        avgDurationMs: 32_100,
        p95DurationMs: 58_000,
        p95Approx: true,
        p95LowerMs: 54_700,
        p95Overflow: false,
        p95Degraded: false,
        durationSampleCount: 3_000,
      },
      {
        key: 'vivify:vivify',
        channelId: 'vivify',
        lineId: 'vivify',
        label: 'Vivify',
        active: 884,
        assigned: 2_048,
        completed: 2_000,
        success: 1_994,
        failed: 6,
        rateLimited: 0,
        timeout: 0,
        unknown: 0,
        exceptions: 6,
        successRate: 99.7,
        avgDurationMs: 18_500,
        p95DurationMs: 29_000,
        p95Approx: true,
        p95LowerMs: 27_300,
        p95Overflow: false,
        p95Degraded: false,
        durationSampleCount: 2_000,
      },
      {
        key: 'igly:igly',
        channelId: 'igly',
        lineId: 'igly',
        label: 'igly',
        active: 428,
        assigned: 1_024,
        completed: 1_000,
        success: 992,
        failed: 8,
        rateLimited: 0,
        timeout: 0,
        unknown: 0,
        exceptions: 8,
        successRate: 99.2,
        avgDurationMs: 21_200,
        p95DurationMs: 35_000,
        p95Approx: true,
        p95LowerMs: 33_000,
        p95Overflow: false,
        p95Degraded: false,
        durationSampleCount: 995,
      },
    ],
    unassigned: {
      active: 40,
      completed: 12,
      success: 10,
      failed: 2,
      rateLimited: 0,
      timeout: 0,
      unknown: 0,
      exceptions: 2,
    },
    series: buildSeriesFixture(rangeSeconds, {
      peakFailedIdx: rangeSeconds === 900 ? 150 : 48,
      peakRateIdx: rangeSeconds === 900 ? 160 : 52,
    }),
    detailScope: {
      activeReturned: 200,
      activeTotal: 4_816,
      activeCapacity: 200,
      activeTruncated: true,
      recentReturned: 100,
      recentRetained: 1_000,
      recentCapacity: 1_000,
      exceptionsReturned: 50,
      exceptionsRetained: 70,
      exceptionsCapacity: 50,
      exceptionsTruncated: true,
      eventsReturned: 100,
      eventsRetained: 200,
      eventsCapacity: 200,
    },
    exceptions: [
      {
        callId: 'exc429codex001',
        traceId: 'trace-exc-429',
        requestId: 'req-exc-429',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        lineId: 'codex',
        operation: 'generate',
        status: 429,
        startedAt: '2026-12-30 13:59:50',
        completedAt: '2026-12-30 13:59:51',
        durationMs: 1_400,
        currentStage: 'upstream_execute',
        error: 'upstream rate limited',
      },
      {
        callId: 'exc504codex002',
        traceId: 'trace-exc-504',
        requestId: 'req-exc-504',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        lineId: 'codex',
        operation: 'generate',
        status: 504,
        reasonCode: 'timeout',
        startedAt: '2026-12-30 13:59:10',
        completedAt: '2026-12-30 14:00:14',
        durationMs: 64_200,
        currentStage: 'upstream_execute',
        error: 'upstream timeout',
      },
    ],
  }

  return {
    ...base,
    ...overrides,
    totals: { ...base.totals, ...overrides?.totals },
    unassigned: { ...base.unassigned, ...overrides?.unassigned },
    detailScope: { ...base.detailScope, ...overrides?.detailScope },
  }
}

function createMonitorSnapshotFixture(
  overrides?: Partial<MonitorRealtimeSnapshot> & {
    omitDashboard?: boolean
  },
): MonitorRealtimeSnapshot {
  const { omitDashboard, ...rest } = overrides ?? {}
  const base: MonitorRealtimeSnapshot = {
    updatedAt: '2026-12-30 14:00:00',
    fetchedAt: '2026-12-30T06:00:00.000Z',
    capabilities: {
      activeTracking: true,
      durationTracking: true,
      stageEvents: true,
      p95Latency: true,
      slowThresholdMs: 15_000,
    },
    window: {
      completed: 1_000,
      completedCapacity: 1_000,
      active: 4_816,
      activeCapacity: 200,
      activeTruncated: true,
      events: 200,
      eventsCapacity: 200,
    },
    summary: {
      active: 4_816,
      completed: 1_000,
      total: 1_000,
      success: 980,
      failed: 15,
      rateLimited: 5,
      unknown: 0,
      successRate: 98.0,
      avgDurationMs: 24_500,
      p95DurationMs: 41_200,
      durationSampleCount: 1_000,
      slowCount: 40,
      verySlowCount: 1,
      byChannel: { chatgpt: 700, vivify: 200, igly: 100 },
      byOperation: { generate: 900, edit: 100 },
      byStatus: { '200': 980, '429': 5, '500': 15 },
      byEndpoint: { '/v1/images/generations': 1_000 },
      byModel: { 'gpt-image-2.6': 700, 'vivify-v1': 300 },
    },
    active: [
      {
        callId: 'act11111codex',
        traceId: 'trace-act-codex',
        requestId: 'req-act-codex',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        lineId: 'codex',
        operation: 'generate',
        startedAt: '2026-12-30 13:59:30',
        elapsedMs: 31_200,
        active: true,
        currentStage: 'upstream_execute',
      },
      {
        callId: 'act22222unassigned',
        traceId: 'trace-act-unassigned',
        requestId: 'req-act-unassigned',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        // 故意不给 lineId：必须显示为「未分线」，绝不按模型名猜为 Web/Codex
        operation: 'generate',
        startedAt: '2026-12-30 13:59:59',
        elapsedMs: 120,
        active: true,
        currentStage: 'ingress',
      },
    ],
    recent: [
      {
        callId: 'rec11111web001',
        traceId: 'trace-rec-web',
        requestId: 'req-rec-web',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        lineId: 'web',
        operation: 'generate',
        status: 200,
        startedAt: '2026-12-30 13:59:35',
        completedAt: '2026-12-30 13:59:56',
        durationMs: 21_500,
        slow: true,
        currentStage: 'result_save',
      },
      {
        callId: 'rec22222vvfy002',
        traceId: 'trace-rec-vivify',
        requestId: 'req-rec-vivify',
        endpoint: '/v1/images/generations',
        model: 'vivify-v1',
        channelId: 'vivify',
        lineId: 'vivify',
        operation: 'generate',
        status: 200,
        startedAt: '2026-12-30 13:59:40',
        completedAt: '2026-12-30 13:59:44',
        durationMs: 4_200,
        currentStage: 'result_save',
      },
      {
        callId: 'rec33333igly003',
        traceId: 'trace-rec-igly',
        requestId: 'req-rec-igly',
        endpoint: '/v1/images/generations',
        model: 'igly-fast-fail',
        channelId: 'igly',
        lineId: 'igly',
        operation: 'generate',
        status: 500,
        startedAt: '2026-12-30 13:59:45',
        completedAt: '2026-12-30 13:59:45',
        durationMs: 320,
        currentStage: 'upstream_execute',
        error: 'fast failure',
      },
      {
        callId: 'rec44444nodur004',
        traceId: 'trace-rec-nodur',
        requestId: 'req-rec-nodur',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        lineId: 'web',
        operation: 'edit',
        status: 0,
        startedAt: '2026-12-30 13:59:10',
        completedAt: '2026-12-30 13:59:11',
      },
    ],
    slow: [
      {
        callId: 'fastfail00001111',
        traceId: 'trace-fastfail',
        requestId: 'req-fastfail',
        endpoint: '/v1/images/generations',
        model: 'igly-fast-fail-slow-pool',
        channelId: 'igly',
        lineId: 'igly',
        status: 500,
        durationMs: 320,
        error: 'fast error',
      },
      {
        callId: 'rec11111web001',
        traceId: 'trace-rec-web',
        requestId: 'req-rec-web',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        lineId: 'web',
        status: 200,
        durationMs: 21_500,
        slow: true,
      },
    ],
    events: [
      // 故意乱序验证前端按事件时间逆序排列
      {
        at: '2026-12-30 13:59:20',
        callId: 'rec22222vvfy002',
        traceId: 'trace-rec-vivify',
        channelId: 'vivify',
        lineId: 'vivify',
        model: 'vivify-v1',
        stage: 'account_select',
        status: 'ok',
        elapsedMs: 120,
      },
      {
        at: '2026-12-30 13:59:58',
        callId: 'act11111codex',
        traceId: 'trace-act-codex',
        channelId: 'chatgpt',
        lineId: 'codex',
        model: 'gpt-image-2.6',
        stage: 'upstream_execute',
        status: 'started',
        elapsedMs: 28_000,
      },
    ],
    total: 1_000,
    limit: 100,
    offset: 0,
    ...(omitDashboard ? {} : { dashboard: createDashboardFixture() }),
  }

  return {
    ...base,
    ...rest,
    capabilities: { ...base.capabilities, ...rest.capabilities },
    window: { ...base.window, ...rest.window },
    summary: { ...base.summary, ...rest.summary },
    dashboard: omitDashboard
      ? undefined
      : rest.dashboard !== undefined
        ? rest.dashboard
        : base.dashboard,
  }
}

function createCatalogFixture(): ModelCatalogSnapshot {
  return {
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
        configuredAccounts: 4,
        availableAccounts: 4,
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
        configuredAccounts: 3,
        availableAccounts: 2,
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
        availableAccounts: 2,
        supportsImage: true,
        supportsEdit: false,
        models: ['vivify-v1'],
      },
      {
        channelId: 'igly',
        lineId: 'igly',
        enabled: true,
        wired: true,
        status: 'unavailable',
        configuredAccounts: 1,
        availableAccounts: 0,
        supportsImage: true,
        supportsEdit: false,
        models: ['igly-pro'],
      },
    ],
    imageModels: ['gpt-image-2.6', 'vivify-v1', 'igly-pro'],
    allModels: ['gpt-image-2.6', 'vivify-v1', 'igly-pro'],
  }
}

function createMockDataSource(options?: {
  getMonitorRealtime?: ConsoleDataSource['getMonitorRealtime']
  getMonitorCallDetail?: ConsoleDataSource['getMonitorCallDetail']
  getMonitorCallDetailWithMeta?: ConsoleDataSource['getMonitorCallDetailWithMeta']
  getModelCatalog?: ConsoleDataSource['getModelCatalog']
  omitCatalog?: boolean
  omitDetailWithMeta?: boolean
}): ConsoleDataSource {
  const base: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    getMonitorRealtime:
      options?.getMonitorRealtime ??
      vi.fn(async (query?: MonitorRealtimeQuery) => {
        const range = query?.rangeSeconds === 900 ? 900 : 300
        return createMonitorSnapshotFixture({
          dashboard: createDashboardFixture({ rangeSeconds: range }),
        })
      }),
    getMonitorCallDetail:
      options?.getMonitorCallDetail ??
      vi.fn(async (callId: string): Promise<MonitorCallRecord> => ({
        callId,
        traceId: `trace-${callId}`,
        requestId: `req-${callId}`,
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        lineId: 'web',
        operation: 'generate',
        status: 200,
        startedAt: '2026-12-30 13:59:35',
        completedAt: '2026-12-30 13:59:56',
        durationMs: 21_500,
        currentStage: 'result_save',
        stages: [
          {
            at: '2026-12-30 13:59:35',
            callId,
            stage: 'ingress',
            status: 'started',
            elapsedMs: 0,
          },
          {
            at: '2026-12-30 13:59:35',
            callId,
            stage: 'ingress',
            status: 'ok',
            elapsedMs: 20,
          },
        ],
      })),
  }

  if (!options?.omitDetailWithMeta) {
    base.getMonitorCallDetailWithMeta =
      options?.getMonitorCallDetailWithMeta ??
      vi.fn(
        async (
          callId: string,
          _opts?: { view?: 'dashboard' },
        ): Promise<MonitorCallDetailResult> => ({
          epoch: 'srv-epoch-1',
          asOf: '2026-12-30T06:00:00.000Z',
          detail: {
            callId,
            traceId: `trace-${callId}`,
            requestId: `req-${callId}`,
            endpoint: '/v1/images/generations',
            model: 'gpt-image-2.6',
            channelId: 'chatgpt',
            lineId: 'codex',
            operation: 'generate',
            status: 429,
            startedAt: '2026-12-30 13:59:50',
            completedAt: '2026-12-30 13:59:51',
            durationMs: 1_400,
            currentStage: 'upstream_execute',
            error: 'upstream rate limited',
            stages: [],
          },
          stageBreakdown: [
            {
              stage: 'ingress',
              status: 'ok',
              startedAt: '2026-12-30 13:59:50',
              endedAt: '2026-12-30 13:59:50',
              startElapsedMs: 0,
              endElapsedMs: 20,
              durationMs: 20,
              inProgress: false,
              truncated: false,
            },
            {
              stage: 'account_select',
              status: 'ok',
              startedAt: '2026-12-30 13:59:50',
              endedAt: '2026-12-30 13:59:50',
              startElapsedMs: 20,
              endElapsedMs: 180,
              durationMs: 160,
              inProgress: false,
              truncated: false,
            },
            {
              stage: 'proxy_resolve',
              status: 'ok',
              startedAt: '2026-12-30 13:59:50',
              endedAt: '2026-12-30 13:59:50',
              startElapsedMs: 180,
              endElapsedMs: 300,
              durationMs: 120,
              inProgress: false,
              truncated: false,
            },
            {
              stage: 'upstream_execute',
              status: 'failed',
              startedAt: '2026-12-30 13:59:50',
              endedAt: '2026-12-30 13:59:51',
              startElapsedMs: 300,
              endElapsedMs: 1_400,
              durationMs: 1_100,
              inProgress: false,
              truncated: false,
            },
          ],
        }),
      )
  }

  if (!options?.omitCatalog) {
    base.getModelCatalog =
      options?.getModelCatalog ?? vi.fn(async () => createCatalogFixture())
  }

  return base
}

function setDocumentVisibility(state: 'visible' | 'hidden') {
  Object.defineProperty(document, 'visibilityState', {
    configurable: true,
    get: () => state,
  })
  document.dispatchEvent(new Event('visibilitychange'))
}

async function flushMicrotasks(rounds = 6) {
  for (let i = 0; i < rounds; i += 1) {
    await Promise.resolve()
  }
}

function renderMonitorPage(options?: {
  dataSource?: ConsoleDataSource
  sessionOverrides?: Partial<AuthSession>
  withConsoleHeading?: boolean
  pageProps?: MonitorPageProps
}) {
  const { auth, updateSession } = createMockAuth(options?.sessionOverrides)
  const dataSource = options?.dataSource ?? createMockDataSource()
  const services: ConsoleServices = { auth, dataSource }

  const utils = render(
    <TooltipProvider delayDuration={0}>
      <ConsoleServicesProvider value={services}>
        {options?.withConsoleHeading && (
          <h1 id="console-page-heading" tabIndex={-1}>
            实时监控
          </h1>
        )}
        <MonitorPage {...options?.pageProps} />
      </ConsoleServicesProvider>
    </TooltipProvider>,
  )

  return {
    ...utils,
    auth,
    dataSource,
    updateSession,
  }
}

describe('MonitorPage (实时监控中心重构与全链路请求追踪)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    window.localStorage.clear()
    Object.defineProperty(document, 'visibilityState', {
      configurable: true,
      get: () => 'visible',
    })
  })

  afterEach(() => {
    vi.useRealTimers()
    window.localStorage.clear()
  })

  it('首载带 view=dashboard&rangeSeconds=300 与独立目录请求，展示五项真实 KPI、同代并发差值与页头 Portal 控制', async () => {
    const headerHost = document.createElement('div')
    document.body.appendChild(headerHost)

    let pollCount = 0
    const getMonitorRealtime = vi.fn(async (query?: MonitorRealtimeQuery) => {
      pollCount += 1
      const activeVal = pollCount === 1 ? 4_816 : pollCount === 2 ? 4_840 : 4_840
      const epoch = pollCount === 3 ? 'srv-epoch-2' : 'srv-epoch-1'
      return createMonitorSnapshotFixture({
        dashboard: createDashboardFixture({
          epoch,
          rangeSeconds: query?.rangeSeconds === 900 ? 900 : 300,
          totals: {
            ...createDashboardFixture().totals,
            active: activeVal,
          },
        }),
      })
    })
    const getModelCatalog = vi.fn(async () => createCatalogFixture())
    const getMonitorCallDetailWithMeta = vi.fn()

    const { unmount } = renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime,
        getModelCatalog,
        getMonitorCallDetailWithMeta,
      }),
      pageProps: {
        headerSlotElement: headerHost,
        useHeaderPortal: true,
      },
    })

    try {
      await act(async () => {
        await flushMicrotasks()
      })

      expect(getMonitorRealtime).toHaveBeenCalledTimes(1)
      expect(getMonitorRealtime.mock.calls[0]?.[0]).toEqual({
        view: 'dashboard',
        rangeSeconds: 300,
      })
      expect(getModelCatalog).toHaveBeenCalledTimes(1)
      expect(getMonitorCallDetailWithMeta).not.toHaveBeenCalled()

      // 页头控制簇已通过 Portal 渲染进 headerHost，而不是正文中
      expect(
        within(headerHost).getByTestId('monitor-freshness-status'),
      ).toHaveTextContent('已更新 14:00:00')

      // 五项真实 KPI（绝不把上限 200 / 窗口 0/1,000 当主值）
      const rpmTile = screen.getByTestId('kpi-rpm')
      expect(rpmTile.textContent).toContain('10,240')
      expect(rpmTile.textContent).toContain('170.7 次 / 秒')

      const activeTile = screen.getByTestId('kpi-active')
      expect(activeTile.textContent).toContain('4,816')
      expect(activeTile.textContent).toContain('未分线 40')
      expect(activeTile.textContent).not.toContain('较上次')
      expect(activeTile.textContent).not.toContain('上限 200')

      const successTile = screen.getByTestId('kpi-success-rate')
      expect(successTile.textContent).toContain('99.30%')
      expect(successTile.textContent).toContain('完成 10,000')

      const latencyTile = screen.getByTestId('kpi-latency')
      expect(latencyTile.textContent).toContain('≈ 42.0 s')
      expect(latencyTile.textContent).toContain('平均 26.4 s')
      expect(latencyTile.getAttribute('title')).toContain('[39.6 s, 42.0 s]')

      const excTile = screen.getByTestId('kpi-exceptions')
      expect(excTile.textContent).toContain('70')
      expect(excTile.textContent).toContain('失败 58 · 限流 12 · 超时 6')

      // 第 2 次同代轮询：并发从 4,816 -> 4,840，显示「较上次 +24」且不重复请求目录
      await act(async () => {
        vi.advanceTimersByTime(5_000)
        await flushMicrotasks()
      })
      expect(getMonitorRealtime).toHaveBeenCalledTimes(2)
      expect(getModelCatalog).toHaveBeenCalledTimes(1)
      expect(screen.getByTestId('kpi-active').textContent).toContain('较上次 +24')

      // 第 3 次轮询服务端 epoch 变更（Reset/重启）：绝不显示假变化
      await act(async () => {
        vi.advanceTimersByTime(5_000)
        await flushMicrotasks()
      })
      expect(screen.getByTestId('kpi-active').textContent).not.toContain('较上次')

      // 点击手动刷新：同时重拉快照与 /api/model-catalog，且无任何 Trace ID 落入 localStorage
      fireEvent.click(within(headerHost).getByRole('button', { name: '刷新实时监控' }))
      await act(async () => {
        await flushMicrotasks()
      })
      expect(getMonitorRealtime).toHaveBeenCalledTimes(4)
      expect(getModelCatalog).toHaveBeenCalledTimes(2)
      expect(window.localStorage.length).toBe(0)
    } finally {
      unmount()
      headerHost.remove()
    }
  })

  it('不足 60 秒明确显示「采集中」绝不外推；空闲态保留完整时间轴、0 基线与「就绪 · 无流量」不误报宕机', async () => {
    // 场景 A：<60s 采集中（18 秒记录 240 次，绝不外推为 800）
    const collectingSnap = createMonitorSnapshotFixture({
      dashboard: createDashboardFixture({
        complete: false,
        coverageSeconds: 18,
        totals: {
          ...createDashboardFixture().totals,
          starts: 240,
          rps: 4,
          p95Overflow: true,
          p95LowerMs: 120_000,
          p95DurationMs: null,
          p95Degraded: true,
          timeout: 0,
        },
      }),
    })
    const { unmount } = renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime: vi.fn(async () => collectingSnap),
      }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    const rpmTile = screen.getByTestId('kpi-rpm')
    expect(rpmTile.textContent).toContain('采集中')
    expect(rpmTile.textContent).toContain('已记录 240 次 / 18 秒（不外推）')
    expect(rpmTile.textContent).not.toContain('800')
    expect(screen.getByTestId('monitor-collecting-badge')).toHaveTextContent(
      '采集中 · 18/60s',
    )
    // P95 溢出标 > 下界，精度降级提示存在，超时为 0 时不追加超时
    expect(screen.getByTestId('kpi-latency').textContent).toContain('> 2m 0.0s')
    expect(screen.getByTestId('kpi-latency').textContent).toContain('精度降级')
    expect(screen.getByTestId('kpi-exceptions').textContent).not.toContain('超时')
    unmount()

    // 场景 B：空闲态（全 0 流量 + 目录就绪）
    const idleDashboard = createDashboardFixture({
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
      lines: createDashboardFixture().lines.map((line) => ({
        ...line,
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
        durationSampleCount: 0,
      })),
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
      series: buildSeriesFixture(300, { idle: true }),
      exceptions: [],
    })
    const idleSnap = createMonitorSnapshotFixture({
      active: [],
      recent: [],
      slow: [],
      events: [],
      dashboard: idleDashboard,
    })

    renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime: vi.fn(async () => idleSnap),
      }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    expect(screen.getByTestId('kpi-rpm').textContent).toContain('0')
    expect(screen.getByTestId('kpi-success-rate').textContent).toContain('—')
    expect(screen.getByTestId('kpi-success-rate').textContent).toContain('暂无完成样本')
    expect(screen.getByTestId('kpi-latency').textContent).toContain('—')
    expect(screen.getByTestId('kpi-latency').textContent).toContain('暂无耗时样本')
    expect(screen.getByTestId('kpi-exceptions').textContent).toContain('暂无异常')

    // 就绪线路无流量显示「就绪 · 无流量」，绝不误报宕机；无可用账号线路如实显示「暂无可用账号」
    expect(screen.getByTestId('monitor-line-chatgpt:web').textContent).toContain(
      '就绪 · 无流量',
    )
    expect(screen.getByTestId('monitor-line-igly:igly').textContent).toContain(
      '暂无可用账号',
    )

    // 趋势图保留 SVG 时间轴并温和提示「当前无流量」，切到「耗时」提示「暂无耗时样本」
    const plot = screen.getByTestId('monitor-trend-plot')
    expect(plot.querySelector('svg')).not.toBeNull()
    expect(plot.textContent).toContain('当前无流量')

    const metricTabs = screen.getByRole('group', { name: '趋势指标' })
    fireEvent.click(within(metricTabs).getByRole('button', { name: '耗时' }))
    expect(plot.textContent).toContain('暂无耗时样本')
  })

  it('趋势图支持 5m/15m 切换不改 60s KPI、未覆盖断点断开不补零、同点异常峰值合并、图形/明细切换与键盘左右键读数', async () => {
    const getMonitorRealtime = vi.fn(async (query?: MonitorRealtimeQuery) => {
      const range = query?.rangeSeconds === 900 ? 900 : 300
      return createMonitorSnapshotFixture({
        dashboard: createDashboardFixture({
          rangeSeconds: range,
          // 第 20 点未覆盖 -> 必须断开成 2 个连续段；第 40 点同时为失败与限流最高点 -> 合并标签
          series: buildSeriesFixture(range, {
            uncoveredIndices: [20],
            peakFailedIdx: 40,
            peakRateIdx: 40,
          }),
        }),
      })
    })

    renderMonitorPage({
      dataSource: createMockDataSource({ getMonitorRealtime }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    const plot = screen.getByTestId('monitor-trend-plot')
    // 未覆盖缺口严格断开为 2 条独立曲线段
    expect(plot.querySelectorAll('[data-slot="trend-segment"]')).toHaveLength(2)
    // 同点异常峰值合并为单一标签
    const mergedPeak = screen.getByTestId('trend-peak-both')
    expect(mergedPeak.textContent).toContain('失败 9 · 限流 12')

    // 键盘左右方向键逐点读数
    fireEvent.focus(plot)
    expect(screen.getByTestId('monitor-trend-tooltip')).toBeInTheDocument()
    const firstReadout = screen.getByTestId('monitor-trend-tooltip').textContent
    fireEvent.keyDown(plot, { key: 'ArrowLeft' })
    const prevReadout = screen.getByTestId('monitor-trend-tooltip').textContent
    expect(prevReadout).not.toEqual(firstReadout)

    // 切换至可键盘阅读的数值明细表，验证未覆盖点显示 `—` 而非 `0`
    fireEvent.click(screen.getByTestId('monitor-trend-table-toggle'))
    const trendTable = screen.getByTestId('monitor-trend-table')
    expect(trendTable).toBeInTheDocument()
    expect(trendTable.textContent).toContain('未覆盖')
    expect(trendTable.textContent).toContain('—')

    // 切回图形
    fireEvent.click(screen.getByTestId('monitor-trend-table-toggle'))
    expect(screen.getByTestId('monitor-trend-plot')).toBeInTheDocument()

    // 切换近 15 分钟：发出 rangeSeconds: 900 请求，上方 60 秒 KPI 保持不变
    const rpmBefore = screen.getByTestId('kpi-rpm').textContent
    const rangeGroup = screen.getByRole('group', { name: '趋势时间范围' })
    fireEvent.click(within(rangeGroup).getByRole('button', { name: '近 15 分钟' }))
    await act(async () => {
      await flushMicrotasks()
    })

    expect(getMonitorRealtime).toHaveBeenLastCalledWith(
      { view: 'dashboard', rangeSeconds: 900 },
      expect.any(AbortSignal),
    )
    expect(screen.getByTestId('kpi-rpm').textContent).toEqual(rpmBefore)
  })

  it('四线路点击仅筛下方明细且不改全局统计，未分线绝不按模型名猜测，目录失败独立降级', async () => {
    vi.useRealTimers()
    const user = userEvent.setup()
    const getModelCatalog = vi.fn(async () => {
      throw new Error('catalog timeout')
    })

    renderMonitorPage({
      dataSource: createMockDataSource({ getModelCatalog }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // 目录失败独立降级，不影响 KPI 与四线路展示
    expect(screen.getByTestId('monitor-catalog-error')).toHaveTextContent(
      '目录同步失败',
    )
    expect(screen.getByTestId('kpi-rpm').textContent).toContain('10,240')

    // 校验四条规范线路固定顺序
    const lineGroup = screen.getByRole('group', { name: '四线路负载与筛选' })
    const lineButtons = within(lineGroup).getAllByRole('button')
    expect(lineButtons.map((b) => b.getAttribute('data-testid'))).toEqual([
      'monitor-line-chatgpt:web',
      'monitor-line-chatgpt:codex',
      'monitor-line-vivify:vivify',
      'monitor-line-igly:igly',
    ])

    // 未提供 lineId 的 gpt-image-2.6 记录严格显示为「未分线」，绝不猜成 Web/Codex
    const unassignedRow = screen
      .getByRole('button', { name: '查看调用 act22222 详情' })
      .closest('tr')!
    expect(unassignedRow.textContent).toContain('未分线')

    // 点击 ChatGPT · Codex 线路：仅筛选下方明细，不改变全局 KPI
    const codexBtn = screen.getByTestId('monitor-line-chatgpt:codex')
    await user.click(codexBtn)
    expect(codexBtn).toHaveAttribute('aria-pressed', 'true')
    expect(
      screen.getByRole('button', { name: '查看调用 act11111 详情' }),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '查看调用 rec22222 详情' }),
    ).not.toBeInTheDocument()
    expect(screen.getByTestId('kpi-rpm').textContent).toContain('10,240')

    // 再次点击清除筛选
    await user.click(codexBtn)
    expect(codexBtn).toHaveAttribute('aria-pressed', 'false')
    expect(
      screen.getByRole('button', { name: '查看调用 rec22222 详情' }),
    ).toBeInTheDocument()

    // 点击底部「未分线」：仅命中缺失 lineId 的记录
    const unassignedBtn = screen.getByTestId('monitor-line-unassigned')
    await user.click(unassignedBtn)
    expect(unassignedBtn).toHaveAttribute('aria-pressed', 'true')
    expect(
      screen.getByRole('button', { name: '查看调用 act22222 详情' }),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '查看调用 act11111 详情' }),
    ).not.toBeInTheDocument()
  })

  it('工作区三模式（实时请求防饥饿 / 异常请求 / 阶段事件逆序）、独立慢请求筛选与范围说明条完整可用', async () => {
    vi.useRealTimers()
    const user = userEvent.setup()

    // 构造 12 条在途 + 4 条最近完成，验证默认限量展示在途不淹没最近完成
    const manyActive: MonitorCallRecord[] = Array.from({ length: 12 }, (_, idx) => ({
      callId: `bulkact${String(idx + 1).padStart(2, '0')}xx`,
      traceId: `trace-bulk-${idx + 1}`,
      requestId: `req-bulk-${idx + 1}`,
      endpoint: '/v1/images/generations',
      model: 'gpt-image-2.6',
      channelId: 'chatgpt',
      lineId: 'web',
      startedAt: '2026-12-30 13:59:50',
      elapsedMs: 5_000 + idx * 100,
      active: true,
      currentStage: 'upstream_execute',
    }))

    const { container } = renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime: vi.fn(async () =>
          createMonitorSnapshotFixture({ active: manyActive }),
        ),
      }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // 零 border-dashed 虚线框与零可见原生 select
    expect(container.querySelector('.border-dashed')).toBeNull()
    expect(
      container.querySelectorAll('select:not([aria-hidden="true"])'),
    ).toHaveLength(0)

    // 实时请求同屏展示截断后的 8 条在途 + 最近完成，不饥饿
    expect(screen.getByText(/在途请求 · 展示 8 \/ 12/)).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '查看调用 rec11111 详情' }),
    ).toBeInTheDocument()
    // 缺失耗时的 rec44444 显 `—` 不报 `0 ms`
    const noDurRow = screen
      .getByRole('button', { name: '查看调用 rec44444 详情' })
      .closest('tr')!
    expect(noDurRow.textContent).toContain('—')
    expect(noDurRow.textContent).not.toContain('0 ms')

    // 范围说明条如实披露截断与局部筛选边界
    const scopeBar = screen.getByTestId('monitor-detail-scope')
    expect(scopeBar.textContent).toContain('在途明细 200 / 4,816（已截断）')
    expect(scopeBar.textContent).toContain(
      '局部筛选仅作用于已加载样本，未命中不代表全站不存在',
    )

    // 状态下拉选择「慢请求 ≥15s」：仅命真慢请求（rec11111 21.5s），快失败 320ms 绝不进入
    await user.click(screen.getByLabelText('状态筛选'))
    await user.click(screen.getByRole('option', { name: '慢请求 ≥15s' }))
    expect(
      screen.getByRole('button', { name: '查看调用 rec11111 详情' }),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: /fastfail/ }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '查看调用 rec33333 详情' }),
    ).not.toBeInTheDocument()

    // 清除筛选后切「异常请求」：直接消费 dashboard.exceptions（429 + 504 超时）
    await user.click(screen.getByRole('button', { name: '清除全部筛选' }))
    const modeTabs = screen.getByRole('group', { name: '实时请求视图' })
    await user.click(within(modeTabs).getByRole('button', { name: /异常请求/ }))
    expect(
      screen.getByRole('button', { name: '查看调用 exc429co 详情' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '查看调用 exc504co 详情' }),
    ).toBeInTheDocument()
    expect(screen.getByText('429 限流')).toBeInTheDocument()
    expect(screen.getByText('超时 504')).toBeInTheDocument()

    // 切「阶段事件」：验证按时间逆序排列（13:59:58 在 13:59:20 之前）
    await user.click(within(modeTabs).getByRole('button', { name: /阶段事件/ }))
    const eventRows = screen.getAllByRole('row').slice(1)
    expect(eventRows[0]?.textContent).toContain('13:59:58')
    expect(eventRows[1]?.textContent).toContain('13:59:20')
  })

  it('抽屉五阶段差值（含旧端降级/在途截至快照/截断/短链）、离窗 404 与 5xx 区分、错 ID 拒收、打开冻结列表与 Esc/Alt 翻阅', async () => {
    // 场景 A：服务端返回 stageBreakdown + 抽屉打开冻结列表 + 刷新离窗 404 保留上次核对快照 + Alt 翻阅 + Esc 精准回焦
    let realtimeCalls = 0
    const getMonitorRealtime = vi.fn(async () => {
      realtimeCalls += 1
      if (realtimeCalls >= 2) {
        // 第 2 次轮询列表清空，但抽屉打开时工作区必须冻结，关闭后回焦页面标题
        return createMonitorSnapshotFixture({
          active: [],
          recent: [],
          dashboard: createDashboardFixture({
            totals: { ...createDashboardFixture().totals, starts: 11_000 },
          }),
        })
      }
      return createMonitorSnapshotFixture()
    })

    const getMonitorCallDetailWithMeta = vi
      .fn<NonNullable<ConsoleDataSource['getMonitorCallDetailWithMeta']>>()
      // 1. 首次打开 rec11111web001 成功
      .mockResolvedValueOnce({
        epoch: 'srv-epoch-1',
        asOf: '2026-12-30T06:00:00.000Z',
        detail: {
          callId: 'rec11111web001',
          traceId: 'trace-rec-web',
          requestId: 'req-rec-web',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channelId: 'chatgpt',
          lineId: 'web',
          operation: 'generate',
          status: 200,
          durationMs: 21_500,
          currentStage: 'result_save',
        },
        stageBreakdown: [
          {
            stage: 'ingress',
            status: 'ok',
            startedAt: '2026-12-30 13:59:35',
            endedAt: '2026-12-30 13:59:35',
            startElapsedMs: 0,
            endElapsedMs: 25,
            durationMs: 25,
            inProgress: false,
            truncated: false,
          },
          {
            stage: 'result_save',
            status: 'ok',
            startedAt: '2026-12-30 13:59:55',
            endedAt: '2026-12-30 13:59:56',
            startElapsedMs: 21_100,
            endElapsedMs: 21_500,
            durationMs: 400,
            inProgress: false,
            truncated: false,
          },
        ],
      })
      // 2. 抽屉内手动刷新遇到 404 离窗 -> 保留上次核对快照并标注过期
      .mockRejectedValueOnce(
        new ConsoleServiceError({
          kind: 'validation',
          status: 404,
          code: 'not_found',
          message: '该请求已离开当前内存监控窗口（不代表持久日志已被删除）。',
          outcomeUnknown: false,
        }),
      )
      // 3. Alt+ArrowDown 切到下一条时返回错 ID -> 严格拒收
      .mockResolvedValueOnce({
        epoch: 'srv-epoch-1',
        detail: {
          callId: 'wrong-other-call-id',
          traceId: 'trace-wrong',
          requestId: 'req-wrong',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          status: 200,
        },
      })

    const { unmount } = renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime,
        getMonitorCallDetailWithMeta,
      }),
      withConsoleHeading: true,
    })
    await act(async () => {
      await flushMicrotasks()
    })

    const triggerBtn = screen.getByRole('button', {
      name: '查看调用 rec11111 详情',
    })
    fireEvent.click(triggerBtn)
    await act(async () => {
      await flushMicrotasks()
    })

    expect(getMonitorCallDetailWithMeta).toHaveBeenCalledWith(
      'rec11111web001',
      { view: 'dashboard' },
      expect.any(AbortSignal),
    )

    const dialog = screen.getByRole('dialog')
    const timeline = within(dialog).getByRole('region', { name: '阶段时间线' })
    expect(within(timeline).getByText('请求进入')).toBeInTheDocument()
    expect(within(timeline).getByText('25 ms')).toBeInTheDocument()
    expect(within(timeline).getByText('结果保存')).toBeInTheDocument()
    expect(within(timeline).getByText('400 ms')).toBeInTheDocument()

    // 抽屉打开期间自动轮询更新上方 KPI，但工作区列表顺序冻结不跳行（背景 DOM 仍保留原行）
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    expect(screen.getByTestId('kpi-rpm').textContent).toContain('11,000')
    expect(screen.getByTestId('monitor-list-frozen-badge')).toBeInTheDocument()
    expect(
      document.querySelector('[data-call-id="rec11111web001"]'),
    ).not.toBeNull()

    // 抽屉内点击单独刷新遇到 404 -> 保留上次核对快照并标注已过期
    fireEvent.click(within(dialog).getByRole('button', { name: '刷新当前追踪' }))
    await act(async () => {
      await flushMicrotasks()
    })
    expect(
      within(dialog).getByTestId('monitor-detail-stale-evicted'),
    ).toHaveTextContent('请求已离窗 · 以下为上次核对快照（已过期）')
    expect(within(dialog).getByText('trace-rec-web')).toBeInTheDocument()

    // Alt+ArrowDown 翻阅至下一条，服务端返回错 callId -> 严格拒收，绝不展示错位内容
    fireEvent.keyDown(window, { key: 'ArrowDown', altKey: true })
    await act(async () => {
      await flushMicrotasks()
    })
    expect(within(dialog).getByTestId('monitor-detail-mismatch')).toBeInTheDocument()
    expect(within(dialog).queryByText('trace-wrong')).not.toBeInTheDocument()

    // Esc 关闭抽屉 -> 列表解冻（原行已淘汰）-> 安全回焦 #console-page-heading
    fireEvent.keyDown(dialog, { key: 'Escape', code: 'Escape' })
    await act(async () => {
      vi.advanceTimersByTime(0)
      await flushMicrotasks()
    })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(document.activeElement).toBe(
      document.getElementById('console-page-heading'),
    )
    unmount()

    // 场景 B：仅注入旧 getMonitorCallDetail（无 stageBreakdown）时前端配对差值计算（含在途截至快照 + 缺失 started 显未知）
    const legacyDetailFetch = vi
      .fn<NonNullable<ConsoleDataSource['getMonitorCallDetail']>>()
      .mockResolvedValueOnce({
        callId: 'act11111codex',
        traceId: 'trace-act-codex',
        requestId: 'req-act-codex',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        lineId: 'codex',
        active: true,
        elapsedMs: 5_200,
        stages: [
          {
            at: '2026-12-30 13:59:30',
            callId: 'act11111codex',
            stage: 'ingress',
            status: 'started',
            elapsedMs: 0,
          },
          {
            at: '2026-12-30 13:59:30',
            callId: 'act11111codex',
            stage: 'ingress',
            status: 'ok',
            elapsedMs: 40,
          },
          {
            at: '2026-12-30 13:59:30',
            callId: 'act11111codex',
            stage: 'account_select',
            status: 'ok',
            elapsedMs: 200,
          },
          {
            at: '2026-12-30 13:59:31',
            callId: 'act11111codex',
            stage: 'upstream_execute',
            status: 'started',
            elapsedMs: 1_200,
          },
        ],
      })
      // 下一次打开返回 503 服务错误（与 404 离窗严格区分）
      .mockRejectedValueOnce(new Error('upstream gateway 503'))
      // 第三次打开返回 404 离窗（无历史核对快照 -> 渲染 monitor-detail-not-found）
      .mockRejectedValueOnce(
        new ConsoleServiceError({
          kind: 'validation',
          status: 404,
          code: 'not_found',
          message: '该请求已离开当前内存监控窗口（不代表持久日志已被删除）。',
          outcomeUnknown: false,
        }),
      )
      // 第四次打开返回 16 条阶段事件触发截断提示
      .mockResolvedValueOnce({
        callId: 'rec44444nodur004',
        traceId: 'trace-trunc-16',
        requestId: 'req-trunc-16',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        lineId: 'web',
        status: 200,
        stages: Array.from({ length: 16 }, (_, idx) => ({
          at: `2026-12-30 13:59:${String(10 + idx).padStart(2, '0')}`,
          callId: 'rec44444nodur004',
          stage: idx % 2 === 0 ? ('upstream_execute' as const) : ('upstream_execute' as const),
          status: idx % 2 === 0 ? ('started' as const) : ('ok' as const),
          elapsedMs: idx * 100,
        })),
      })

    renderMonitorPage({
      dataSource: createMockDataSource({
        omitDetailWithMeta: true,
        getMonitorCallDetail: legacyDetailFetch,
      }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    const activeTrigger = screen.getByRole('button', {
      name: '查看调用 act11111 详情',
    })
    fireEvent.click(activeTrigger)
    await act(async () => {
      await flushMicrotasks()
    })

    const fallbackDialog = screen.getByRole('dialog')
    // 配对差值：ingress 40ms；缺失 started 的 account_select 显「耗时未知」；尾部未闭合在途显「执行中 · 截至快照 4.00 s」
    expect(
      within(fallbackDialog).getByTestId('stage-span-ingress').textContent,
    ).toContain('40 ms')
    expect(
      within(fallbackDialog).getByTestId('stage-span-account_select').textContent,
    ).toContain('耗时未知')
    expect(
      within(fallbackDialog).getByTestId('stage-span-upstream_execute').textContent,
    ).toContain('执行中 · 截至快照 4.00 s')
    // 未采阶段（proxy_resolve / result_save）绝不伪造
    expect(
      within(fallbackDialog).queryByTestId('stage-span-proxy_resolve'),
    ).not.toBeInTheDocument()

    // Esc 关闭回焦原触发按钮
    fireEvent.keyDown(fallbackDialog, { key: 'Escape', code: 'Escape' })
    await act(async () => {
      vi.advanceTimersByTime(0)
      await flushMicrotasks()
    })
    expect(document.activeElement).toBe(activeTrigger)

    // 打开另一行触发 5xx 错误（与 404 区分）
    fireEvent.click(
      screen.getByRole('button', { name: '查看调用 rec22222 详情' }),
    )
    await act(async () => {
      await flushMicrotasks()
    })
    expect(screen.getByTestId('monitor-detail-error')).toHaveTextContent(
      'upstream gateway 503',
    )
    expect(screen.queryByTestId('monitor-detail-not-found')).not.toBeInTheDocument()

    // 关闭后打开第 3 行触发首次 404 离窗提示
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape', code: 'Escape' })
    await act(async () => {
      vi.advanceTimersByTime(0)
      await flushMicrotasks()
    })
    fireEvent.click(
      screen.getByRole('button', { name: '查看调用 rec33333 详情' }),
    )
    await act(async () => {
      await flushMicrotasks()
    })
    expect(screen.getByTestId('monitor-detail-not-found')).toHaveTextContent(
      '该请求已离开当前内存监控窗口（不代表持久日志已被删除）',
    )

    // 关闭后打开第 4 行验证 16 条事件截断提示
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape', code: 'Escape' })
    await act(async () => {
      vi.advanceTimersByTime(0)
      await flushMicrotasks()
    })
    fireEvent.click(
      screen.getByRole('button', { name: '查看调用 rec44444 详情' }),
    )
    await act(async () => {
      await flushMicrotasks()
    })
    expect(screen.getByTestId('monitor-stage-truncated-note')).toHaveTextContent(
      '16 条',
    )
  })

  it('旧服务端无 dashboard 时温和降级显示「仅提供近期明细」且绝不外推 60 秒 RPM', async () => {
    const legacySnap = createMonitorSnapshotFixture({ omitDashboard: true })
    renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime: vi.fn(async () => legacySnap),
      }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    expect(screen.getByTestId('monitor-legacy-banner')).toHaveTextContent(
      '旧服务仅提供近期明细窗口，暂无法统计完整 60 秒吞吐与趋势。',
    )
    expect(screen.getByTestId('monitor-freshness-status')).toHaveTextContent(
      '仅提供近期明细',
    )
    expect(screen.getByTestId('kpi-rpm').textContent).toContain('—')
    expect(screen.getByTestId('kpi-rpm').textContent).toContain(
      '旧服务未提供 60 秒吞吐',
    )
    expect(screen.getByText('旧服务暂不支持实时趋势曲线')).toBeInTheDocument()
    // 仍可查看近期明细
    expect(
      screen.getByRole('button', { name: '查看调用 rec11111 详情' }),
    ).toBeInTheDocument()
  })

  it('保留单飞锁、自动轮询不旋转、暂停/恢复与间隔偏好、隐藏停轮询、会话换代 abort 与刷新失败旧快照提示', async () => {
    window.localStorage.setItem('jovemage_monitor_refresh_interval_secs', '12')
    const queue: Array<
      Deferred<MonitorRealtimeSnapshot> & { signal?: AbortSignal }
    > = []
    const getMonitorRealtime = vi.fn(
      (_query?: MonitorRealtimeQuery, signal?: AbortSignal) => {
        const d = createDeferred<MonitorRealtimeSnapshot>()
        queue.push({ ...d, signal })
        return d.promise
      },
    )

    const { unmount, updateSession } = renderMonitorPage({
      dataSource: createMockDataSource({ getMonitorRealtime }),
    })

    expect(getMonitorRealtime).toHaveBeenCalledTimes(1)
    expect(screen.getByRole('combobox', { name: '刷新间隔' })).toHaveTextContent(
      '12s',
    )

    // 放行首载
    await act(async () => {
      queue[0]!.resolve(createMonitorSnapshotFixture())
      await flushMicrotasks()
    })

    // 12s 触发第 2 次自动轮询（挂起中）：RefreshIconButton 绝不转圈，且后续 tick 跳过单飞不叠加
    const refreshBtn = screen.getByRole('button', { name: '刷新实时监控' })
    await act(async () => {
      vi.advanceTimersByTime(12_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(2)
    expect(refreshBtn).not.toHaveAttribute('aria-busy', 'true')

    await act(async () => {
      vi.advanceTimersByTime(24_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(2)

    // 页面隐藏立即 abort 第 2 次在途并停轮询，迟到响应不回填
    await act(async () => {
      setDocumentVisibility('hidden')
      await flushMicrotasks()
    })
    expect(queue[1]!.signal?.aborted).toBe(true)

    await act(async () => {
      vi.advanceTimersByTime(36_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(2)

    // 重新可见后切换间隔为 5s 并暂停自动刷新
    await act(async () => {
      setDocumentVisibility('visible')
      await flushMicrotasks()
    })
    fireEvent.click(screen.getByRole('combobox', { name: '刷新间隔' }))
    fireEvent.click(screen.getByRole('option', { name: '5s' }))
    expect(
      window.localStorage.getItem('jm-console:monitor-refresh-interval-secs'),
    ).toBe('5')

    fireEvent.click(screen.getByRole('button', { name: '暂停自动刷新' }))
    expect(screen.getByTestId('monitor-freshness-status')).toHaveTextContent(
      '已暂停',
    )
    await act(async () => {
      vi.advanceTimersByTime(20_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(2)

    // 暂停态下手动刷新 -> 按钮进入 busy 旋转，失败时保留旧快照并标「采集失败 · 旧数据」
    fireEvent.click(refreshBtn)
    await act(async () => {
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(3)
    expect(refreshBtn).toHaveAttribute('aria-busy', 'true')

    await act(async () => {
      queue[2]!.reject(new Error('后端短暂超时'))
      vi.advanceTimersByTime(600)
      await flushMicrotasks()
    })
    expect(screen.getByTestId('monitor-stale-error')).toHaveTextContent('后端短暂超时')
    expect(screen.getByTestId('monitor-freshness-status')).toHaveTextContent(
      '采集失败 · 旧数据',
    )

    // 会话换代 -> 立即清空旧数据并发起新代请求；卸载立即 abort
    await act(async () => {
      updateSession({ sessionEpoch: 2 })
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(4)
    expect(screen.queryByTestId('kpi-rpm')).not.toBeInTheDocument()

    unmount()
    expect(queue[3]!.signal?.aborted).toBe(true)
  })

  it('窄屏 <=640px 切换为卡片流（工作区零 table）并支持打开底部追踪抽屉', async () => {
    vi.useRealTimers()
    const user = userEvent.setup()
    const originalMatchMedia = window.matchMedia
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: query.includes('max-width: 640px'),
      media: query,
      onchange: null,
      addListener: vi.fn(),
      removeListener: vi.fn(),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      dispatchEvent: vi.fn(),
    }))

    try {
      const { container } = renderMonitorPage()
      await act(async () => {
        await flushMicrotasks()
      })

      // 窄屏下工作区无 <table> 溢出
      expect(container.querySelectorAll('table')).toHaveLength(0)

      await user.click(
        screen.getByRole('button', { name: '查看调用 rec11111 详情' }),
      )
      await act(async () => {
        await flushMicrotasks()
      })
      const dialog = screen.getByRole('dialog')
      expect(dialog).toHaveAttribute('data-side', 'bottom')
    } finally {
      window.matchMedia = originalMatchMedia
    }
  })

  it('R2-C4 & R2-W9：抽屉打开期间服务端 epoch 变更自动关闭并解冻（不重查旧 ID），错 callId 拒收清空核对快照', async () => {
    let realtimeCalls = 0
    const getMonitorRealtime = vi.fn(async () => {
      realtimeCalls += 1
      if (realtimeCalls === 1) {
        return createMonitorSnapshotFixture()
      }
      // 模拟服务端 Reset / 重启换代：dashboard.epoch 变更且记录换新
      return createMonitorSnapshotFixture({
        active: [],
        recent: [
          {
            callId: 'newepoch0001',
            traceId: 'trace-new-epoch',
            requestId: 'req-new-epoch',
            endpoint: '/v1/images/generations',
            model: 'gpt-image-2.6',
            channelId: 'chatgpt',
            lineId: 'web',
            operation: 'generate',
            status: 200,
            startedAt: '2026-12-30 14:00:05',
            completedAt: '2026-12-30 14:00:06',
            durationMs: 1_200,
            currentStage: 'result_save',
          },
        ],
        dashboard: createDashboardFixture({ epoch: 'srv-epoch-2' }),
      })
    })

    const getMonitorCallDetailWithMeta = vi
      .fn<NonNullable<ConsoleDataSource['getMonitorCallDetailWithMeta']>>()
      .mockResolvedValue({
        epoch: 'srv-epoch-1',
        asOf: '2026-12-30T06:00:00.000Z',
        detail: {
          callId: 'rec11111web001',
          traceId: 'trace-rec-web',
          requestId: 'req-rec-web',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channelId: 'chatgpt',
          lineId: 'web',
          operation: 'generate',
          status: 200,
          durationMs: 21_500,
          currentStage: 'result_save',
        },
        stageBreakdown: [],
      })

    const { unmount } = renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime,
        getMonitorCallDetailWithMeta,
      }),
      withConsoleHeading: true,
    })
    await act(async () => {
      await flushMicrotasks()
    })

    fireEvent.click(
      screen.getByRole('button', { name: '查看调用 rec11111 详情' }),
    )
    await act(async () => {
      await flushMicrotasks()
    })

    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(screen.getByTestId('monitor-list-frozen-badge')).toBeInTheDocument()
    expect(getMonitorCallDetailWithMeta).toHaveBeenCalledTimes(1)

    // 5s 后后台轮询发现服务端 epoch 变更为 srv-epoch-2 -> 立刻关闭旧代抽屉并解冻，绝不重查旧 callId
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(
      screen.queryByTestId('monitor-list-frozen-badge'),
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '查看调用 newepoch 详情' }),
    ).toBeInTheDocument()
    expect(getMonitorCallDetailWithMeta).toHaveBeenCalledTimes(1)
    unmount()

    // R2-W9：已核对快照后刷新遇到错 callId 拒收时同步清空 verifiedSnapshot，后续 503 绝不复活旧快照
    const mismatchDetailFetch = vi
      .fn<NonNullable<ConsoleDataSource['getMonitorCallDetailWithMeta']>>()
      .mockResolvedValueOnce({
        epoch: 'srv-epoch-1',
        asOf: '2026-12-30T06:00:00.000Z',
        detail: {
          callId: 'rec11111web001',
          traceId: 'trace-verified-before-mismatch',
          requestId: 'req-rec-web',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channelId: 'chatgpt',
          lineId: 'web',
          status: 200,
          durationMs: 2_000,
        },
        stageBreakdown: [],
      })
      .mockResolvedValueOnce({
        epoch: 'srv-epoch-1',
        detail: {
          callId: 'wrong-other-call-id',
          traceId: 'trace-wrong-call',
          requestId: 'req-wrong',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          status: 200,
        },
      })
      .mockRejectedValueOnce(new Error('backend 503'))

    renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorCallDetailWithMeta: mismatchDetailFetch,
      }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    fireEvent.click(
      screen.getByRole('button', { name: '查看调用 rec11111 详情' }),
    )
    await act(async () => {
      await flushMicrotasks()
    })
    const dialog = screen.getByRole('dialog')
    expect(
      within(dialog).getByText('trace-verified-before-mismatch'),
    ).toBeInTheDocument()

    // 手动刷新触发错 callId -> 拒收并清空旧核对快照
    fireEvent.click(within(dialog).getByRole('button', { name: '刷新当前追踪' }))
    await act(async () => {
      await flushMicrotasks()
    })
    expect(
      within(dialog).getByTestId('monitor-detail-mismatch'),
    ).toBeInTheDocument()

    // 再次点击「重新读取」遇 503 -> 显示错误态，绝不再展示先前已清空的旧核对快照
    fireEvent.click(within(dialog).getByRole('button', { name: '重新读取' }))
    await act(async () => {
      await flushMicrotasks()
    })
    expect(
      within(dialog).getByTestId('monitor-detail-error'),
    ).toBeInTheDocument()
    expect(
      within(dialog).queryByText('trace-verified-before-mismatch'),
    ).not.toBeInTheDocument()
  })

  it('R2-C2/C3/W5/W8/N4：趋势图按实测宽高建 viewBox 无 preserveAspectRatio、切表/触屏/卸载解除轮询锁、全溢出文案与浮条右端钳制', async () => {
    // 1. 集成验证：悬停锁自动轮询 -> 切表立即解锁恢复轮询 -> 切回图形后 touch pointerUp 立即解锁恢复轮询
    const getMonitorRealtime = vi.fn(async () => createMonitorSnapshotFixture())
    const { unmount } = renderMonitorPage({
      dataSource: createMockDataSource({ getMonitorRealtime }),
    })
    await act(async () => {
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(1)

    const plot = screen.getByTestId('monitor-trend-plot')
    const svg = plot.querySelector('svg')!
    expect(svg.getAttribute('preserveAspectRatio')).toBeNull()
    expect(plot.getAttribute('style')).toBeNull()

    // 聚焦交互中 -> 5s 自动轮询被暂停跳过
    fireEvent.focus(plot)
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(1)

    // 切到明细表 -> 具备 role="region" 且交互锁立即释放，下一个 5s 正常轮询
    fireEvent.click(screen.getByTestId('monitor-trend-table-toggle'))
    const trendTable = screen.getByTestId('monitor-trend-table')
    expect(trendTable).toHaveAttribute('role', 'region')
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(2)

    // 切回图形，聚焦后再触发 touch pointerUp -> 解除交互锁，下一个 5s 正常轮询
    fireEvent.click(screen.getByTestId('monitor-trend-table-toggle'))
    const plotAgain = screen.getByTestId('monitor-trend-plot')
    fireEvent.focus(plotAgain)
    fireEvent.pointerUp(plotAgain, { pointerType: 'touch' })
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(3)
    unmount()

    // 2. 组件直测：ResizeObserver 实测宽高 720x300 同步到 viewBox、全溢出 P95 提示、右端浮条钳制、卸载 cleanup
    const onInteractionChange = vi.fn()
    const overflowSeries = buildSeriesFixture(300).map((pt) => ({
      ...pt,
      covered: true,
      p95DurationMs: null,
      p95Overflow: true,
    }))
    const overflowDashboard = createDashboardFixture({
      series: overflowSeries,
    })

    const originalRO = globalThis.ResizeObserver
    let roCallback: ResizeObserverCallback | null = null
    class MockResizeObserver implements ResizeObserver {
      constructor(cb: ResizeObserverCallback) {
        roCallback = cb
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    }
    globalThis.ResizeObserver = MockResizeObserver

    try {
      const rendered = render(
        <MonitorTrendChart
          dashboard={overflowDashboard}
          requestedRangeSeconds={300}
          isRangeLoading={false}
          isRangeSwitching={false}
          isMobile={false}
          onRangeChange={vi.fn()}
          onInteractionChange={onInteractionChange}
        />,
      )

      const directPlot = screen.getByTestId('monitor-trend-plot')
      Object.defineProperty(directPlot, 'clientWidth', {
        configurable: true,
        value: 720,
      })
      Object.defineProperty(directPlot, 'clientHeight', {
        configurable: true,
        value: 300,
      })
      act(() => {
        roCallback?.([], {} as ResizeObserver)
      })

      const directSvg = directPlot.querySelector('svg')!
      expect(directSvg.getAttribute('viewBox')).toBe('0 0 720 300')
      expect(directSvg.getAttribute('preserveAspectRatio')).toBeNull()

      // 切换至「耗时」：全溢出点必须提示超出直方图上限，绝不误显「暂无耗时样本」
      const metricTabs = screen.getByRole('group', { name: '趋势指标' })
      fireEvent.click(within(metricTabs).getByRole('button', { name: '耗时' }))
      expect(
        screen.getByTestId('monitor-trend-p95-overflow'),
      ).toHaveTextContent('当前窗口 P95 超出直方图上限')
      expect(directPlot.textContent).not.toContain('暂无耗时样本')

      // 聚焦最右点：浮条左偏移严格钳制 <= chartW - 264 (= 456)
      fireEvent.focus(directPlot)
      const tooltip = screen.getByTestId('monitor-trend-tooltip')
      const leftPx = Number.parseFloat(tooltip.style.left)
      expect(leftPx).toBeGreaterThanOrEqual(4)
      expect(leftPx).toBeLessThanOrEqual(720 - 264)

      // 交互中直接卸载组件：cleanup 必回调 onInteractionChange(false)
      onInteractionChange.mockClear()
      rendered.unmount()
      expect(onInteractionChange).toHaveBeenLastCalledWith(false)
    } finally {
      globalThis.ResizeObserver = originalRO
    }
  })

  it('R2-W4：<60s 采集中线路卡展示「次数/秒」绝不标「/分」，满 60s 后才标「/分」', async () => {
    const collectingSnap = createMonitorSnapshotFixture({
      dashboard: createDashboardFixture({
        complete: false,
        coverageSeconds: 18,
        lines: createDashboardFixture().lines.map((line) =>
          line.key === 'chatgpt:web' ? { ...line, assigned: 120 } : line,
        ),
      }),
    })

    const { unmount } = renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime: vi.fn(async () => collectingSnap),
      }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    const webLine = screen.getByTestId('monitor-line-chatgpt:web')
    expect(webLine.textContent).toContain('分配 120次/18s')
    expect(webLine.textContent).not.toContain('/分')
    unmount()

    renderMonitorPage()
    await act(async () => {
      await flushMicrotasks()
    })
    expect(
      screen.getByTestId('monitor-line-chatgpt:web').textContent,
    ).toContain('分配 4,096/分')
  })

  it('R2-W6：5m/15m 切换失败后经二次自动/手动刷新失败仍保留不匹配提示，并可通过「重试」重新请求 15m', async () => {
    const getMonitorRealtime = vi
      .fn<NonNullable<ConsoleDataSource['getMonitorRealtime']>>()
      // 1. 首载 5m 成功
      .mockResolvedValueOnce(
        createMonitorSnapshotFixture({
          dashboard: createDashboardFixture({ rangeSeconds: 300 }),
        }),
      )
      // 2. 切换 15m 失败
      .mockRejectedValueOnce(new Error('range switch timeout'))
      // 3. 随后自动轮询再次失败
      .mockRejectedValueOnce(new Error('auto poll timeout'))
      // 4. 点击「重试」后 15m 成功
      .mockResolvedValueOnce(
        createMonitorSnapshotFixture({
          dashboard: createDashboardFixture({ rangeSeconds: 900 }),
        }),
      )

    renderMonitorPage({
      dataSource: createMockDataSource({ getMonitorRealtime }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // 切近 15 分钟 -> 失败
    const rangeGroup = screen.getByRole('group', { name: '趋势时间范围' })
    fireEvent.click(within(rangeGroup).getByRole('button', { name: '近 15 分钟' }))
    await act(async () => {
      await flushMicrotasks()
    })

    expect(
      screen.getByTestId('monitor-trend-range-mismatch'),
    ).toHaveTextContent('当前仍显示近 5 分钟')
    expect(screen.getByTestId('monitor-trend-range-retry')).toBeInTheDocument()

    // 5s 自动轮询再次失败 -> 不匹配提示与「重试」按钮依然保留，不消失也不卡死
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(3)
    expect(
      screen.getByTestId('monitor-trend-range-mismatch'),
    ).toBeInTheDocument()
    expect(screen.getByTestId('monitor-trend-range-retry')).toBeInTheDocument()

    // 点击「重试」重新请求 900s -> 成功后提示消失
    fireEvent.click(screen.getByTestId('monitor-trend-range-retry'))
    await act(async () => {
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenLastCalledWith(
      { view: 'dashboard', rangeSeconds: 900 },
      expect.any(AbortSignal),
    )
    expect(
      screen.queryByTestId('monitor-trend-range-mismatch'),
    ).not.toBeInTheDocument()
  })

  it('R2-W1：详情抽屉优先显示「执行中 · 耗时未知」，区分 16 条事件上限截断与部分阶段记录缺失提示', async () => {
    const getMonitorCallDetailWithMeta = vi
      .fn<NonNullable<ConsoleDataSource['getMonitorCallDetailWithMeta']>>()
      // 1. 不满 16 条但存在在途缺耗时（inProgress + truncated）与不完整段
      .mockResolvedValueOnce({
        epoch: 'srv-epoch-1',
        asOf: '2026-12-30T06:00:00.000Z',
        detail: {
          callId: 'act11111codex',
          traceId: 'trace-inprogress-nodur',
          requestId: 'req-inprogress-nodur',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channelId: 'chatgpt',
          lineId: 'codex',
          active: true,
          stages: [
            {
              at: '2026-12-30 13:59:30',
              callId: 'act11111codex',
              stage: 'ingress',
              status: 'ok',
              elapsedMs: 20,
            },
            {
              at: '2026-12-30 13:59:31',
              callId: 'act11111codex',
              stage: 'upstream_execute',
              status: 'started',
            },
          ],
        },
        stageBreakdown: [
          {
            stage: 'ingress',
            status: 'ok',
            endedAt: '2026-12-30 13:59:30',
            endElapsedMs: 20,
            durationMs: null,
            inProgress: false,
            truncated: true,
          },
          {
            stage: 'upstream_execute',
            status: 'started',
            startedAt: '2026-12-30 13:59:31',
            durationMs: null,
            inProgress: true,
            truncated: true,
          },
        ],
      })
      // 2. 满 16 条阶段事件（即使 stageBreakdown 中所有 span.truncated 都是 false，也应显示 16 条上限截断提示）
      .mockResolvedValueOnce({
        epoch: 'srv-epoch-1',
        asOf: '2026-12-30T06:00:00.000Z',
        detail: {
          callId: 'rec11111web001',
          traceId: 'trace-full-16',
          requestId: 'req-full-16',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channelId: 'chatgpt',
          lineId: 'web',
          status: 200,
          durationMs: 21_500,
          stages: Array.from({ length: 16 }, (_, idx) => ({
            at: `2026-12-30 13:59:${String(10 + idx).padStart(2, '0')}`,
            callId: 'rec11111web001',
            stage: 'upstream_execute' as const,
            status: idx % 2 === 0 ? ('started' as const) : ('ok' as const),
            elapsedMs: idx * 100,
          })),
        },
        stageBreakdown: [
          {
            stage: 'upstream_execute',
            status: 'ok',
            startedAt: '2026-12-30 13:59:10',
            endedAt: '2026-12-30 13:59:11',
            startElapsedMs: 0,
            endElapsedMs: 100,
            durationMs: 100,
            inProgress: false,
            truncated: false,
          },
        ],
      })

    renderMonitorPage({
      dataSource: createMockDataSource({ getMonitorCallDetailWithMeta }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // 场景 1：在途缺耗时优先显示「执行中 · 耗时未知」，且仅展示缺记录提示而不误报 16 条上限截断
    fireEvent.click(
      screen.getByRole('button', { name: '查看调用 act11111 详情' }),
    )
    await act(async () => {
      await flushMicrotasks()
    })
    const dialog1 = screen.getByRole('dialog')
    expect(
      within(dialog1).getByTestId('stage-span-upstream_execute').textContent,
    ).toContain('执行中 · 耗时未知')
    expect(
      within(dialog1).getByTestId('stage-span-ingress').textContent,
    ).toContain('耗时未知（记录不完整）')
    expect(
      within(dialog1).getByTestId('monitor-stage-incomplete-note'),
    ).toBeInTheDocument()
    expect(
      within(dialog1).queryByTestId('monitor-stage-truncated-note'),
    ).not.toBeInTheDocument()

    // 关闭后打开场景 2：满 16 条事件触发上限截断提示
    fireEvent.keyDown(dialog1, { key: 'Escape', code: 'Escape' })
    await act(async () => {
      vi.advanceTimersByTime(0)
      await flushMicrotasks()
    })
    fireEvent.click(
      screen.getByRole('button', { name: '查看调用 rec11111 详情' }),
    )
    await act(async () => {
      await flushMicrotasks()
    })
    const dialog2 = screen.getByRole('dialog')
    expect(
      within(dialog2).getByTestId('monitor-stage-truncated-note'),
    ).toHaveTextContent('16 条')
    expect(
      within(dialog2).queryByTestId('monitor-stage-incomplete-note'),
    ).not.toBeInTheDocument()
  })

  it('R2-C1/W3/W7/N1..N6：formatDurationMs 进位、底栏已载入/留存截断披露、断点对齐与无障碍细节', async () => {
    // R2-N6：remainSecs >= 59.95 向分钟进位，绝不出现 1m 60.0s
    expect(formatDurationMs(119_990)).toBe('2m 0.0s')
    expect(formatDurationMs(119_950)).toBe('2m 0.0s')
    expect(formatDurationMs(119_949)).toBe('1m 59.9s')
    expect(formatDurationMs(60_000)).toBe('1m 0.0s')

    // R2-N5：混合无时区 UTC+8 字符串与带 Z 的 ISO 时间按真实瞬时逆序排序
    const mixedEventsSnap = createMonitorSnapshotFixture({
      events: [
        {
          at: '2026-12-30T06:00:02.000Z', // 14:00:02 UTC+8
          callId: 'rec22222vvfy002',
          traceId: 'trace-iso-z',
          channelId: 'vivify',
          lineId: 'vivify',
          model: 'vivify-v1',
          stage: 'account_select',
          status: 'ok',
          elapsedMs: 120,
        },
        {
          at: '2026-12-30 14:00:05', // 14:00:05 UTC+8（更晚，应排首行）
          callId: 'act11111codex',
          traceId: 'trace-plain-utc8',
          channelId: 'chatgpt',
          lineId: 'codex',
          model: 'gpt-image-2.6',
          stage: 'upstream_execute',
          status: 'started',
          elapsedMs: 500,
        },
      ],
    })

    const { container } = renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime: vi.fn(async () => mixedEventsSnap),
      }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // R2-N1 & R2-N2：暂停按钮无矛盾 aria-pressed；间隔选择器具 min-w-[74px]
    const pauseBtn = screen.getByRole('button', { name: '暂停自动刷新' })
    expect(pauseBtn.getAttribute('aria-pressed')).toBeNull()
    expect(screen.getByRole('combobox', { name: '刷新间隔' }).className).toContain(
      'min-w-[74px]',
    )

    // R2-W3 & R2-N3：KPI 断点使用 min-[641px]:grid-cols-5，Tooltip 触发格可键盘聚焦
    const kpiStrip = container.querySelector('[data-slot="monitor-kpi-strip"]')!
    expect(kpiStrip.className).toContain('min-[641px]:grid-cols-5')
    expect(kpiStrip.className).not.toContain('sm:grid-cols-5')
    expect(screen.getByTestId('kpi-rpm')).toHaveAttribute('tabindex', '0')
    expect(screen.getByTestId('kpi-latency')).toHaveAttribute('tabindex', '0')

    // R2-C1：搜索框 <=640px 独占首行全宽，下拉触发器平分宽度且 641px 起回桌面定宽
    const searchSlot = container.querySelector('[data-slot="monitor-search"]')!
    expect(searchSlot.className).toContain('basis-full')
    expect(searchSlot.className).toContain('min-[641px]:basis-auto')
    expect(screen.getByRole('combobox', { name: '线路筛选' }).className).toContain(
      'min-[641px]:w-[136px]',
    )
    expect(screen.getByRole('combobox', { name: '状态筛选' }).className).toContain(
      'min-[641px]:w-[136px]',
    )

    // R2-W7：底栏如实披露「完成明细 已载入 / 留存（已截断）（上限）」与「阶段事件 已载入 / 留存（已截断）（上限）」
    const scopeBar = screen.getByTestId('monitor-detail-scope')
    expect(scopeBar.textContent).toContain(
      '完成明细 已载入 100 / 留存 1,000（已截断）（上限 1,000）',
    )

    const modeTabs = screen.getByRole('group', { name: '实时请求视图' })
    fireEvent.click(within(modeTabs).getByRole('button', { name: /阶段事件/ }))
    expect(scopeBar.textContent).toContain(
      '阶段事件 已载入 100 / 留存 200（已截断）（上限 200）',
    )
    const eventRows = screen.getAllByRole('row').slice(1)
    expect(eventRows[0]?.textContent).toContain('14:00:05')
    expect(eventRows[1]?.textContent).toContain('14:00:02')
  })

  it('C04 · J03：已结束请求可在抽屉中经 J03 前往调用日志查看完整调用记录（带 allowBoundedRecheck），在途请求不暴露该入口', async () => {
    clearConsoleHandoff()
    const onNavigateToCalls = vi.fn()
    renderMonitorPage({
      pageProps: { onNavigateToCalls },
      dataSource: createMockDataSource(),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // 点击已结束请求详情 -> 呈现「查看完整调用记录」并发布 J03（allowBoundedRecheck: true）
    const finishedTrigger = screen.getByRole('button', {
      name: '查看调用 rec11111 详情',
    })
    fireEvent.click(finishedTrigger)
    await act(async () => {
      await flushMicrotasks()
    })

    const dialog = screen.getByRole('dialog')
    const fullRecordBtn = within(dialog).getByRole('button', {
      name: /查看完整调用记录/,
    })
    fireEvent.click(fullRecordBtn)

    expect(onNavigateToCalls).toHaveBeenCalledWith('rec11111web001')
    const handoff = consumeConsoleHandoff(['J03'], { sessionEpoch: 1 })
    expect(handoff?.payload).toEqual({
      flowId: 'J03',
      callId: 'rec11111web001',
      allowBoundedRecheck: true,
    })
  })
})

import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ConsoleServiceError,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type MonitorCallRecord,
  type MonitorRealtimeQuery,
  type MonitorRealtimeSnapshot,
} from '@/contracts/console'
import { TooltipProvider } from '@/components/ui/tooltip'
import { ConsoleServicesProvider, type ConsoleServices } from '@/contracts/context'
import { MonitorPage } from './MonitorPage'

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

function createMonitorSnapshotFixture(
  overrides?: Partial<MonitorRealtimeSnapshot>,
): MonitorRealtimeSnapshot {
  const base: MonitorRealtimeSnapshot = {
    updatedAt: '2026-12-29 14:20:30',
    fetchedAt: '2026-12-29T06:20:30.000Z',
    capabilities: {
      activeTracking: true,
      durationTracking: true,
      stageEvents: true,
      p95Latency: true,
      slowThresholdMs: 15_000,
    },
    window: {
      completed: 12,
      completedCapacity: 1000,
      active: 1,
      activeCapacity: 200,
      activeTruncated: false,
      events: 24,
      eventsCapacity: 2000,
    },
    summary: {
      active: 1,
      completed: 12,
      total: 12,
      success: 9,
      failed: 2,
      rateLimited: 1,
      unknown: 0,
      successRate: 75.0,
      avgDurationMs: 4_250,
      p95DurationMs: 18_400,
      durationSampleCount: 11,
      slowCount: 1,
      verySlowCount: 0,
      byChannel: { chatgpt: 7, vivify: 3, igly: 2 },
      byOperation: { generate: 10, edit: 2 },
      byStatus: { '200': 9, '429': 1, '500': 2 },
      byEndpoint: { '/v1/images/generations': 12 },
      byModel: { 'gpt-image-2.6': 7, 'vivify-v1': 5 },
    },
    active: [
      {
        callId: 'act1234567890abcdef',
        traceId: 'trace-act-01',
        requestId: 'req-act-01',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        operation: 'generate',
        startedAt: '2026-12-29 14:20:25',
        active: true,
        currentStage: 'upstream_execute',
      },
    ],
    recent: [
      {
        callId: 'rec11111aaaa2222',
        traceId: 'trace-rec-01',
        requestId: 'req-rec-01',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        operation: 'generate',
        status: 200,
        startedAt: '2026-12-29 14:20:01',
        completedAt: '2026-12-29 14:20:04',
        durationMs: 3_120,
        currentStage: 'result_save',
      },
      {
        callId: 'rec22222bbbb3333',
        traceId: 'trace-rec-02',
        requestId: 'req-rec-02',
        endpoint: '/v1/images/generations',
        model: 'vivify-v1',
        channelId: 'vivify',
        operation: 'generate',
        status: 429,
        startedAt: '2026-12-29 14:19:50',
        completedAt: '2026-12-29 14:19:51',
        durationMs: 980,
        currentStage: 'upstream_execute',
        error: 'rate limited by upstream',
      },
      {
        callId: 'rec33333cccc4444',
        traceId: 'trace-rec-03',
        requestId: 'req-rec-03',
        endpoint: '/v1/images/generations',
        model: 'igly-pro',
        channelId: 'igly',
        operation: 'generate',
        status: 500,
        startedAt: '2026-12-29 14:19:40',
        completedAt: '2026-12-29 14:19:40',
        durationMs: 320,
        error: 'fast upstream error',
      },
      {
        callId: 'rec44444dddd5555',
        traceId: 'trace-rec-04',
        requestId: 'req-rec-04',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        operation: 'edit',
        status: 0,
        startedAt: '2026-12-29 14:19:10',
        completedAt: '2026-12-29 14:19:11',
      },
    ],
    slow: [
      {
        callId: 'slo99999eeee8888',
        traceId: 'trace-slo-01',
        requestId: 'req-slo-01',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        operation: 'generate',
        status: 200,
        startedAt: '2026-12-29 14:18:00',
        completedAt: '2026-12-29 14:18:19',
        durationMs: 18_400,
        slow: true,
        currentStage: 'result_save',
      },
    ],
    events: [
      {
        at: '2026-12-29 14:20:28',
        callId: 'act1234567890abcdef',
        traceId: 'trace-act-01',
        channelId: 'chatgpt',
        model: 'gpt-image-2.6',
        stage: 'upstream_execute',
        status: 'started',
        elapsedMs: 1_200,
      },
      {
        at: '2026-12-29 14:20:04',
        callId: 'rec11111aaaa2222',
        traceId: 'trace-rec-01',
        channelId: 'chatgpt',
        model: 'gpt-image-2.6',
        stage: 'result_save',
        status: 'ok',
        elapsedMs: 3_120,
      },
    ],
    total: 12,
    limit: 100,
    offset: 0,
  }

  return {
    ...base,
    ...overrides,
    capabilities: { ...base.capabilities, ...overrides?.capabilities },
    window: { ...base.window, ...overrides?.window },
    summary: { ...base.summary, ...overrides?.summary },
  }
}

function createEmptyWindowSnapshot(): MonitorRealtimeSnapshot {
  return createMonitorSnapshotFixture({
    updatedAt: '2026-12-29 14:25:00',
    window: {
      completed: 0,
      completedCapacity: 1000,
      active: 0,
      activeCapacity: 200,
      activeTruncated: false,
      events: 0,
      eventsCapacity: 2000,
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
  })
}

function createMockDataSource(options?: {
  getMonitorRealtime?: ConsoleDataSource['getMonitorRealtime']
  getMonitorCallDetail?: ConsoleDataSource['getMonitorCallDetail']
}): ConsoleDataSource {
  return {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    getMonitorRealtime:
      options?.getMonitorRealtime ??
      vi.fn(async () => createMonitorSnapshotFixture()),
    getMonitorCallDetail:
      options?.getMonitorCallDetail ??
      vi.fn(async (callId: string): Promise<MonitorCallRecord> => ({
        callId,
        traceId: 'trace-detail-01',
        requestId: 'req-detail-01',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        operation: 'generate',
        identityId: 'key_prod_01',
        status: 200,
        startedAt: '2026-12-29 14:20:01',
        completedAt: '2026-12-29 14:20:04',
        durationMs: 3_120,
        currentStage: 'result_save',
        stages: [
          {
            at: '2026-12-29 14:20:01',
            callId,
            stage: 'ingress',
            status: 'ok',
            elapsedMs: 12,
          },
          {
            at: '2026-12-29 14:20:02',
            callId,
            stage: 'account_select',
            status: 'ok',
            elapsedMs: 85,
          },
          {
            at: '2026-12-29 14:20:04',
            callId,
            stage: 'result_save',
            status: 'ok',
            elapsedMs: 3_120,
          },
        ],
      })),
  }
}

function setDocumentVisibility(state: 'visible' | 'hidden') {
  Object.defineProperty(document, 'visibilityState', {
    configurable: true,
    get: () => state,
  })
  document.dispatchEvent(new Event('visibilitychange'))
}

async function flushMicrotasks(rounds = 4) {
  for (let i = 0; i < rounds; i += 1) {
    await Promise.resolve()
  }
}

function renderMonitorPage(options?: {
  dataSource?: ConsoleDataSource
  sessionOverrides?: Partial<AuthSession>
  withConsoleHeading?: boolean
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
        <MonitorPage />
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

describe('MonitorPage', () => {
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

  it('首载立即请求且不发 channel=all/status=all，按默认 5s 自动轮询，且绝不逐行拉详情', async () => {
    const getMonitorRealtime = vi.fn(
      async (_query?: MonitorRealtimeQuery, _signal?: AbortSignal) =>
        createMonitorSnapshotFixture(),
    )
    const getMonitorCallDetail = vi.fn()
    const dataSource = createMockDataSource({
      getMonitorRealtime,
      getMonitorCallDetail,
    })

    renderMonitorPage({ dataSource })
    await act(async () => {
      await flushMicrotasks()
    })

    expect(getMonitorRealtime).toHaveBeenCalledTimes(1)
    expect(getMonitorRealtime.mock.calls[0]?.[0]).toEqual({})
    expect(getMonitorCallDetail).not.toHaveBeenCalled()
    // 工具栏精简为「更新 HH:mm:ss」，彻底去掉孤立 ⓘ 按钮，且合并为单一综合搜索框
    expect(
      screen.queryByRole('button', { name: '监控窗口说明' }),
    ).not.toBeInTheDocument()
    expect(screen.getByText('更新 14:20:30')).toBeInTheDocument()
    expect(
      screen.getByPlaceholderText('搜索模型或 Trace ID…'),
    ).toBeInTheDocument()
    expect(screen.queryByPlaceholderText('模型名称')).not.toBeInTheDocument()
    expect(screen.queryByPlaceholderText('Trace ID')).not.toBeInTheDocument()

    // 单焦点 4-Tab 主面板卡头含全部 4 项及实时计数徽标
    const tabGroup = screen.getByRole('group', { name: '实时监控视图' })
    expect(
      within(tabGroup).getByRole('button', { name: '在途请求 1' }),
    ).toBeInTheDocument()
    expect(
      within(tabGroup).getByRole('button', { name: '最近完成 4' }),
    ).toBeInTheDocument()
    expect(
      within(tabGroup).getByRole('button', { name: '慢请求 (≥15s) 1' }),
    ).toBeInTheDocument()
    expect(
      within(tabGroup).getByRole('button', { name: '阶段事件流 2' }),
    ).toBeInTheDocument()

    // 4999ms 尚不到 5s，不触发第 2 次
    await act(async () => {
      vi.advanceTimersByTime(4_999)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(1)

    // 满 5s 触发第 2 次自动轮询
    await act(async () => {
      vi.advanceTimersByTime(1)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(2)
    expect(getMonitorCallDetail).not.toHaveBeenCalled()
  })

  it('兼容旧间隔偏好并支持 Radix Select 切换刷新间隔，修改间隔重建单一定时器绝不叠加', async () => {
    // 旧偏好键：12 秒（只读兼容，自动加入下拉选项展示）
    window.localStorage.setItem('jovemage_monitor_refresh_interval_secs', '12')
    const getMonitorRealtime = vi.fn(async () => createMonitorSnapshotFixture())
    renderMonitorPage({ dataSource: createMockDataSource({ getMonitorRealtime }) })

    await act(async () => {
      await flushMicrotasks()
    })
    const intervalTrigger = screen.getByRole('combobox', { name: '刷新间隔' })
    expect(intervalTrigger).toHaveTextContent('12s')

    // 按 12s 周期触发
    const callsAfterInit = getMonitorRealtime.mock.calls.length
    await act(async () => {
      vi.advanceTimersByTime(11_999)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(callsAfterInit)
    await act(async () => {
      vi.advanceTimersByTime(1)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(callsAfterInit + 1)

    // 通过自定义 Select 切为 10s：旧 12s 定时器清除，仅保留 10s 单一定时器并写入新键
    fireEvent.click(intervalTrigger)
    fireEvent.click(screen.getByRole('option', { name: '10s' }))
    expect(intervalTrigger).toHaveTextContent('10s')
    expect(
      window.localStorage.getItem('jm-console:monitor-refresh-interval-secs'),
    ).toBe('10')

    const callsBefore = getMonitorRealtime.mock.calls.length
    await act(async () => {
      vi.advanceTimersByTime(9_999)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(callsBefore)

    await act(async () => {
      vi.advanceTimersByTime(1)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(callsBefore + 1)

    await act(async () => {
      vi.advanceTimersByTime(10_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(callsBefore + 2)
  })

  it('在途请求未完成时自动 tick 跳过防重叠；自动轮询绝不触发刷新按钮旋转，手动刷新才旋转；暂停可手刷、恢复立即读一次', async () => {
    const queue: Array<Deferred<MonitorRealtimeSnapshot>> = []
    const getMonitorRealtime = vi.fn(() => {
      const deferred = createDeferred<MonitorRealtimeSnapshot>()
      queue.push(deferred)
      return deferred.promise
    })

    renderMonitorPage({ dataSource: createMockDataSource({ getMonitorRealtime }) })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(1)

    // 首载完成后开始验证自动轮询
    await act(async () => {
      queue[0]!.resolve(createMonitorSnapshotFixture())
      await flushMicrotasks()
    })

    const refreshBtn = screen.getByRole('button', { name: '刷新实时监控' })
    const refreshIcon = refreshBtn.querySelector('svg')

    // 5s 触发自动 tick（挂起未返回）
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(2)
    // 自动轮询在途期间，刷新按钮绝不触发旋转动效
    expect(refreshBtn).not.toHaveAttribute('aria-busy', 'true')
    expect(refreshBtn).toHaveAttribute('data-state', 'idle')
    expect(refreshIcon?.getAttribute('class') ?? '').not.toContain('animate-')

    // 在途尚未结束，再过 10s（2 个 tick）必须全部跳过，绝不叠加请求
    await act(async () => {
      vi.advanceTimersByTime(10_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(2)

    // 放行第 2 次响应
    await act(async () => {
      queue[1]!.resolve(createMonitorSnapshotFixture())
      await flushMicrotasks()
    })

    // 通过 StretchSwitch 暂停自动刷新：后续 20s 不会触发自动 tick
    const autoSwitch = screen.getByRole('switch', { name: '暂停自动刷新' })
    expect(autoSwitch).toHaveAttribute('aria-checked', 'true')
    fireEvent.click(autoSwitch)
    expect(autoSwitch).toHaveAttribute('aria-checked', 'false')
    await act(async () => {
      vi.advanceTimersByTime(20_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(2)

    // 暂停态下手动点击刷新：发出请求且按钮图标播放棘轮/旋转动效
    fireEvent.click(refreshBtn)
    await act(async () => {
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(3)
    expect(refreshBtn).toHaveAttribute('aria-busy', 'true')
    expect(refreshBtn).toHaveAttribute('data-state', 'busy')
    expect(refreshBtn.querySelector('svg')?.getAttribute('class') ?? '').toContain('animate-')

    // 手动刷新完成后停止 busy，棘轮结束后清除动画类
    await act(async () => {
      queue[2]!.resolve(createMonitorSnapshotFixture())
      vi.advanceTimersByTime(600)
      await flushMicrotasks()
    })
    expect(refreshBtn).not.toHaveAttribute('aria-busy', 'true')
    expect(refreshBtn).toHaveAttribute('data-state', 'idle')
    expect(refreshBtn.querySelector('svg')?.getAttribute('class') ?? '').not.toContain('animate-')

    // 通过 StretchSwitch 恢复自动刷新：立即触发一次读取且重启 5s 定时器
    fireEvent.click(screen.getByRole('switch', { name: '恢复自动刷新' }))
    await act(async () => {
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(4)
    expect(refreshBtn).not.toHaveAttribute('aria-busy', 'true')

    await act(async () => {
      queue[3]!.resolve(createMonitorSnapshotFixture())
      await flushMicrotasks()
    })
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenCalledTimes(5)
  })

  it('visibilitychange 隐藏、卸载、切换筛选与 sessionEpoch 变化时立即 abort 在途请求且迟到响应绝不回填', async () => {
    const calls: Array<{
      query?: MonitorRealtimeQuery
      signal?: AbortSignal
      deferred: Deferred<MonitorRealtimeSnapshot>
    }> = []

    const getMonitorRealtime = vi.fn(
      (query?: MonitorRealtimeQuery, signal?: AbortSignal) => {
        const deferred = createDeferred<MonitorRealtimeSnapshot>()
        calls.push({ query, signal, deferred })
        return deferred.promise
      },
    )

    const { unmount, updateSession } = renderMonitorPage({
      dataSource: createMockDataSource({ getMonitorRealtime }),
    })
    expect(calls).toHaveLength(1)

    // 先放行首载
    await act(async () => {
      calls[0]!.deferred.resolve(
        createMonitorSnapshotFixture({ updatedAt: '2026-12-29 14:20:30' }),
      )
      await flushMicrotasks()
    })
    expect(screen.getByText('更新 14:20:30')).toBeInTheDocument()

    // 1. 触发自动刷新后立即隐藏页面 -> abort 在途，迟到响应绝不回填
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    expect(calls).toHaveLength(2)
    expect(calls[1]!.signal?.aborted).toBe(false)

    await act(async () => {
      setDocumentVisibility('hidden')
      await flushMicrotasks()
    })
    expect(calls[1]!.signal?.aborted).toBe(true)

    // 模拟迟到响应（无视 abort 强行 resolve）-> 绝不覆盖当前页面
    await act(async () => {
      calls[1]!.deferred.resolve(
        createMonitorSnapshotFixture({ updatedAt: '2026-12-29 19:59:59' }),
      )
      await flushMicrotasks()
    })
    expect(screen.queryByText('更新 19:59:59')).not.toBeInTheDocument()
    expect(screen.getByText('更新 14:20:30')).toBeInTheDocument()

    // 隐藏期间 15s 不产生任何轮询
    await act(async () => {
      vi.advanceTimersByTime(15_000)
      await flushMicrotasks()
    })
    expect(calls).toHaveLength(2)

    // 重新可见 -> 平稳恢复轮询
    await act(async () => {
      setDocumentVisibility('visible')
      await flushMicrotasks()
    })
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    expect(calls).toHaveLength(3)

    // 2. 在途时变更渠道筛选 -> 立即 abort 第 3 次，发出带筛选参数的第 4 次
    fireEvent.click(screen.getByLabelText('渠道筛选'))
    fireEvent.click(screen.getByRole('option', { name: 'Vivify' }))
    await act(async () => {
      await flushMicrotasks()
    })

    expect(calls[2]!.signal?.aborted).toBe(true)
    expect(calls).toHaveLength(4)
    expect(calls[3]!.query).toEqual({
      channel: 'vivify',
    })

    // 第 3 次迟到响应绝不覆盖；第 4 次生效
    await act(async () => {
      calls[2]!.deferred.resolve(
        createMonitorSnapshotFixture({ updatedAt: '2026-12-29 18:88:88' }),
      )
      calls[3]!.deferred.resolve(
        createMonitorSnapshotFixture({ updatedAt: '2026-12-29 14:22:00' }),
      )
      await flushMicrotasks()
    })
    expect(screen.queryByText('更新 18:88:88')).not.toBeInTheDocument()
    expect(screen.getByText('更新 14:22:00')).toBeInTheDocument()

    // 3. 发起新轮询后变更 sessionEpoch -> 立即 abort 旧代次并清空旧快照，迟到响应不回填
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    expect(calls).toHaveLength(5)

    await act(async () => {
      updateSession({ sessionEpoch: 2 })
      await flushMicrotasks()
    })
    expect(calls[4]!.signal?.aborted).toBe(true)
    expect(calls).toHaveLength(6)

    await act(async () => {
      calls[4]!.deferred.resolve(
        createMonitorSnapshotFixture({ updatedAt: '2026-12-29 17:77:77' }),
      )
      await flushMicrotasks()
    })
    expect(screen.queryByText('更新 17:77:77')).not.toBeInTheDocument()

    // 4. 卸载时立即 abort 第 6 次在途并停掉全部定时器
    unmount()
    expect(calls[5]!.signal?.aborted).toBe(true)

    await act(async () => {
      calls[5]!.deferred.resolve(createMonitorSnapshotFixture())
      vi.advanceTimersByTime(30_000)
      await flushMicrotasks()
    })
    expect(calls).toHaveLength(6)
  })

  it('空窗口成功率显 — 不报 100%，无耗时显 — 不报 0ms，快失败绝不进慢请求，429 与失败分列，截断与能力降级诚实提示', async () => {
    // 场景 A：空窗口（单焦点 4-Tab 面板每次仅渲染唯一一个空态，不再满屏 4 个空圈）
    const emptySource = createMockDataSource({
      getMonitorRealtime: vi.fn(async () => createEmptyWindowSnapshot()),
    })
    const { unmount, container: emptyContainer } = renderMonitorPage({
      dataSource: emptySource,
    })
    await act(async () => {
      await flushMicrotasks()
    })

    const successRateCard = screen.getByTestId('kpi-success-rate')
    expect(within(successRateCard).getByText('—')).toBeInTheDocument()
    expect(successRateCard.textContent).not.toContain('100%')
    expect(successRateCard.textContent).not.toContain('0.0%')

    const latencyCard = screen.getByTestId('kpi-latency')
    expect(within(latencyCard).getByText('—')).toBeInTheDocument()
    expect(latencyCard.textContent).not.toContain('0 ms')
    expect(latencyCard.textContent).toContain('样本 0')
    expect(
      emptyContainer.querySelectorAll('[data-slot="empty-state"]'),
    ).toHaveLength(1)
    unmount()

    // 场景 B：含无耗时记录、快失败、429 限流、截断在途、未知阶段
    const mixedSnapshot = createMonitorSnapshotFixture({
      window: {
        completed: 4,
        completedCapacity: 1000,
        active: 260,
        activeCapacity: 200,
        activeTruncated: true,
        events: 2,
        eventsCapacity: 2000,
      },
      summary: {
        active: 260,
        completed: 4,
        total: 4,
        success: 1,
        failed: 1,
        rateLimited: 1,
        unknown: 1,
        successRate: 25.0,
        avgDurationMs: 6_500,
        p95DurationMs: 18_400,
        durationSampleCount: 3,
        slowCount: 1,
        verySlowCount: 0,
        byChannel: { chatgpt: 2, vivify: 1, igly: 1 },
        byOperation: { generate: 3, edit: 1 },
        byStatus: { '200': 1, '429': 1, '500': 1, unknown: 1 },
        byEndpoint: {},
        byModel: {},
      },
      active: [
        {
          callId: 'actunknownstage001',
          traceId: 'trace-unk',
          requestId: 'req-unk',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channelId: 'chatgpt',
          operation: 'generate',
          startedAt: '2026-12-29 14:20:25',
          active: true,
        },
      ],
      // 故意混入一条快失败（320ms）检验前端守卫绝不将其放进慢请求面板
      slow: [
        {
          callId: 'fastfail00001111',
          traceId: 'trace-ff',
          requestId: 'req-ff',
          endpoint: '/v1/images/generations',
          model: 'igly-fast-fail',
          channelId: 'igly',
          status: 500,
          durationMs: 320,
          error: 'fast error',
        },
        {
          callId: 'trueslow00002222',
          traceId: 'trace-slow',
          requestId: 'req-slow',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channelId: 'chatgpt',
          status: 200,
          durationMs: 19_200,
          slow: true,
        },
      ],
    })

    const mixedRender = renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime: vi.fn(async () => mixedSnapshot),
      }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // 在途截断提示
    expect(screen.getByTestId('kpi-active').textContent).toContain('明细截断 200')
    // 429 与失败分列
    expect(screen.getByTestId('kpi-success-rate').textContent).toContain(
      '成功 1 · 失败 1 · 限流 1 · 未知 1',
    )
    // 慢请求与失败分列
    expect(screen.getByTestId('kpi-slow').textContent).toContain(
      '超慢 ≥120s 0 · 失败 1',
    )

    const mainPanel = screen.getByRole('region', { name: '实时监控明细' })
    const tabGroup = within(mainPanel).getByRole('group', {
      name: '实时监控视图',
    })

    // 默认「最近完成」Tab：缺失耗时的行（rec44444）必须显示 `—` 而非 `0 ms`，429 限流语义徽章
    const missingDurationRow = within(mainPanel)
      .getByRole('button', { name: /rec44444/ })
      .closest('tr')!
    expect(missingDurationRow.textContent).toContain('—')
    expect(missingDurationRow.textContent).not.toContain('0 ms')
    expect(within(missingDurationRow).getByText('unknown')).toBeInTheDocument()
    expect(within(mainPanel).getByText('429 限流')).toBeInTheDocument()

    // 切到「慢请求 (≥15s)」Tab：渲染规范台账表格且只含真正 ≥15s 的慢请求，绝不含 fastfail
    fireEvent.click(
      within(tabGroup).getByRole('button', { name: '慢请求 (≥15s) 1' }),
    )
    expect(within(mainPanel).getByRole('table')).toBeInTheDocument()
    expect(within(mainPanel).getByText('trueslow')).toBeInTheDocument()
    expect(within(mainPanel).queryByText('fastfail')).not.toBeInTheDocument()
    expect(
      within(mainPanel).queryByText('igly-fast-fail'),
    ).not.toBeInTheDocument()

    // 切到「在途请求」Tab：阶段为空显示「未知」
    fireEvent.click(within(tabGroup).getByRole('button', { name: '在途请求 1' }))
    expect(within(mainPanel).getByText('未知')).toBeInTheDocument()
    mixedRender.unmount()

    // 场景 C：后端 capabilities 降级诚实提示（分别切至在途/慢请求/事件流验证）
    const degradedSnapshot = createMonitorSnapshotFixture({
      capabilities: {
        activeTracking: false,
        durationTracking: false,
        stageEvents: false,
        p95Latency: false,
        slowThresholdMs: 15_000,
      },
    })
    renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime: vi.fn(async () => degradedSnapshot),
      }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    const degradedTabs = screen.getByRole('group', { name: '实时监控视图' })
    fireEvent.click(within(degradedTabs).getByRole('button', { name: '在途请求' }))
    expect(screen.getByText('未开启在途请求跟踪')).toBeInTheDocument()
    fireEvent.click(
      within(degradedTabs).getByRole('button', { name: '慢请求 (≥15s)' }),
    )
    expect(screen.getByText('未开启请求耗时采集')).toBeInTheDocument()
    fireEvent.click(
      within(degradedTabs).getByRole('button', { name: '阶段事件流' }),
    )
    expect(screen.getByText('未开启阶段事件采集')).toBeInTheDocument()
  })

  it('点击行才拉详情并渲染阶段时间线，遇 404 温和提示离开内存窗口，Esc 关闭精准回焦原按钮或安全锚点', async () => {
    const getMonitorRealtime = vi
      .fn<NonNullable<ConsoleDataSource['getMonitorRealtime']>>()
      .mockResolvedValueOnce(createMonitorSnapshotFixture())
      .mockResolvedValueOnce(
        createMonitorSnapshotFixture({
          active: [],
          recent: [],
          slow: [],
          events: [],
          total: 0,
        }),
      )

    const getMonitorCallDetail = vi
      .fn<NonNullable<ConsoleDataSource['getMonitorCallDetail']>>()
      .mockResolvedValueOnce({
        callId: 'rec11111aaaa2222',
        traceId: 'trace-rec-01',
        requestId: 'req-rec-01',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        operation: 'generate',
        status: 200,
        startedAt: '2026-12-29 14:20:01',
        completedAt: '2026-12-29 14:20:04',
        durationMs: 3_120,
        currentStage: 'result_save',
        stages: [
          {
            at: '2026-12-29 14:20:01',
            callId: 'rec11111aaaa2222',
            stage: 'ingress',
            status: 'ok',
            elapsedMs: 15,
          },
          {
            at: '2026-12-29 14:20:04',
            callId: 'rec11111aaaa2222',
            stage: 'result_save',
            status: 'ok',
            elapsedMs: 3_120,
          },
        ],
      })
      .mockRejectedValueOnce(
        new ConsoleServiceError({
          kind: 'validation',
          status: 404,
          code: 'not_found',
          message: '该请求已离开当前内存监控窗口或不存在（不代表持久日志已被删除）',
          outcomeUnknown: false,
        }),
      )

    renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime,
        getMonitorCallDetail,
      }),
      withConsoleHeading: true,
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // 列表首载不发详情请求
    expect(getMonitorCallDetail).not.toHaveBeenCalled()

    // 点击最近完成中的 rec11111 按钮
    const detailTrigger = screen.getByRole('button', {
      name: '查看调用 rec11111 详情',
    })
    fireEvent.click(detailTrigger)
    await act(async () => {
      vi.advanceTimersByTime(0)
      await flushMicrotasks()
    })

    expect(getMonitorCallDetail).toHaveBeenCalledTimes(1)
    expect(getMonitorCallDetail.mock.calls[0]?.[0]).toBe('rec11111aaaa2222')

    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('trace-rec-01')).toBeInTheDocument()
    const timeline = within(dialog).getByRole('region', { name: '阶段时间线' })
    expect(within(timeline).getByText('入口接收')).toBeInTheDocument()
    expect(within(timeline).getByText('结果保存')).toBeInTheDocument()
    expect(
      within(dialog).getByTestId('monitor-detail-duration'),
    ).toHaveTextContent('3.12 s')
    // 抽屉页头支持本页连续翻阅（DrawerPagerNav，当前最近完成共 4 条，位于 1/4）
    expect(within(dialog).getByText('1/4')).toBeInTheDocument()

    // Esc 关闭抽屉 -> 精准回焦原触发按钮
    fireEvent.keyDown(dialog, { key: 'Escape', code: 'Escape' })
    await act(async () => {
      vi.advanceTimersByTime(0)
      await flushMicrotasks()
    })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(document.activeElement).toBe(detailTrigger)

    // 点击 rec22222 -> 服务端返回 404 -> 抽屉内温和提示离开内存监控窗口
    const evictedTrigger = screen.getByRole('button', {
      name: '查看调用 rec22222 详情',
    })
    fireEvent.click(evictedTrigger)
    await act(async () => {
      vi.advanceTimersByTime(0)
      await flushMicrotasks()
    })

    expect(getMonitorCallDetail).toHaveBeenCalledTimes(2)
    expect(
      screen.getByTestId('monitor-detail-not-found').textContent,
    ).toContain('该请求已离开当前内存监控窗口（不代表持久日志已被删除）')

    // 打开抽屉期间列表自动刷新将该行淘汰 -> 关闭后安全回焦页面标题锚点
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    const openDialog = screen.getByRole('dialog')
    fireEvent.keyDown(openDialog, { key: 'Escape', code: 'Escape' })
    await act(async () => {
      vi.advanceTimersByTime(0)
      await flushMicrotasks()
    })
    expect(document.activeElement).toBe(
      document.getElementById('console-page-heading'),
    )
  })

  it('首载失败展示明确失败态不渲染假 0，刷新失败保留旧快照并标过期，恢复成功后自动清错', async () => {
    const getMonitorRealtime = vi
      .fn<NonNullable<ConsoleDataSource['getMonitorRealtime']>>()
      .mockRejectedValueOnce(new Error('服务暂不可达'))
      .mockResolvedValueOnce(
        createMonitorSnapshotFixture({ updatedAt: '2026-12-29 14:30:00' }),
      )
      .mockRejectedValueOnce(new Error('网络瞬断'))
      .mockResolvedValueOnce(
        createMonitorSnapshotFixture({ updatedAt: '2026-12-29 14:30:10' }),
      )

    renderMonitorPage({
      dataSource: createMockDataSource({ getMonitorRealtime }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // 1. 首载失败：展示明确失败态，绝不渲染 KPI 卡片假 0
    expect(screen.getByTestId('monitor-initial-error')).toBeInTheDocument()
    expect(screen.getByText('服务暂不可达')).toBeInTheDocument()
    expect(screen.queryByTestId('kpi-active')).not.toBeInTheDocument()

    // 2. 点击重新加载 -> 成功渲染快照并清错
    fireEvent.click(screen.getByRole('button', { name: '重新加载' }))
    await act(async () => {
      await flushMicrotasks()
    })
    expect(screen.queryByTestId('monitor-initial-error')).not.toBeInTheDocument()
    expect(screen.getByTestId('kpi-active')).toBeInTheDocument()
    expect(screen.getByText('更新 14:30:00')).toBeInTheDocument()

    // 3. 5s 后自动刷新失败 -> 保留旧快照并展示带最近更新时间的过期警告条
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    const staleBanner = screen.getByTestId('monitor-stale-error')
    expect(staleBanner.textContent).toContain('已过期')
    expect(staleBanner.textContent).toContain('14:30:00')
    expect(staleBanner.textContent).toContain('网络瞬断')
    // 旧快照数据仍保留可见
    expect(screen.getByTestId('kpi-completed')).toBeInTheDocument()

    // 4. 下一次自动刷新恢复成功 -> 自动清除错误条并更新快照时间
    await act(async () => {
      vi.advanceTimersByTime(5_000)
      await flushMicrotasks()
    })
    expect(screen.queryByTestId('monitor-stale-error')).not.toBeInTheDocument()
    expect(screen.getByText('更新 14:30:10')).toBeInTheDocument()
  })

  it('使用 Radix Select（零原生 select）筛选渠道与状态，未选时省略查询参数，并支持事件流打开无阶段详情与登出清理', async () => {
    vi.useRealTimers()
    const user = userEvent.setup()
    const getMonitorRealtime = vi.fn(
      async (_query?: MonitorRealtimeQuery) => createMonitorSnapshotFixture(),
    )
    const getMonitorCallDetail = vi.fn(
      async (callId: string): Promise<MonitorCallRecord> => ({
        callId,
        traceId: 'trace-ev-01',
        requestId: 'req-ev-01',
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        operation: 'generate',
        status: 500,
        error: 'upstream timeout [REDACTED]',
        stages: [],
      }),
    )

    const { container, updateSession } = renderMonitorPage({
      dataSource: createMockDataSource({
        getMonitorRealtime,
        getMonitorCallDetail,
      }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // 零可见原生 <select>（渠道、状态与刷新间隔均使用 Radix Select combobox）
    expect(
      container.querySelectorAll('select:not([aria-hidden="true"])'),
    ).toHaveLength(0)
    expect(screen.getAllByRole('combobox')).toHaveLength(3)
    expect(getMonitorRealtime).toHaveBeenLastCalledWith({}, expect.any(AbortSignal))

    // 使用 Radix Select 选择渠道 Vivify
    await user.click(screen.getByLabelText('渠道筛选'))
    await user.click(screen.getByRole('option', { name: 'Vivify' }))
    await act(async () => {
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenLastCalledWith(
      { channel: 'vivify' },
      expect.any(AbortSignal),
    )

    // 选择状态 429 限流
    await user.click(screen.getByLabelText('状态筛选'))
    await user.click(screen.getByRole('option', { name: '429 限流' }))
    await act(async () => {
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenLastCalledWith(
      { channel: 'vivify', status: '429' },
      expect.any(AbortSignal),
    )

    // 使用单一综合搜索框同时匹配模型名称与 Trace ID 并实时联动 Tab 计数
    const searchInput = screen.getByLabelText('搜索模型或 Trace ID')
    await user.type(searchInput, 'vivify-v1')
    expect(screen.getByRole('button', { name: '最近完成 1' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '查看调用 rec22222 详情' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '查看调用 rec11111 详情' })).not.toBeInTheDocument()

    await user.clear(searchInput)
    await user.type(searchInput, 'trace-rec-03')
    expect(screen.getByRole('button', { name: '最近完成 1' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '查看调用 rec33333 详情' })).toBeInTheDocument()

    // 点击动态 ClearFiltersButton（FunnelX）-> 回到空查询参数对象并清空搜索词
    await user.click(screen.getByRole('button', { name: '清除全部筛选' }))
    await act(async () => {
      await flushMicrotasks()
    })
    expect(getMonitorRealtime).toHaveBeenLastCalledWith({}, expect.any(AbortSignal))
    expect(searchInput).toHaveValue('')
    expect(screen.getByRole('button', { name: '最近完成 4' })).toBeInTheDocument()

    // 切换到「阶段事件流」Tab 后点击关联 Call ID 打开详情：无阶段轨迹时显式提示，错误使用 CollapsibleErrorBar，无耗时显示 `—`
    await user.click(screen.getByRole('button', { name: '阶段事件流 2' }))
    const eventTrigger = screen.getByRole('button', {
      name: '查看事件关联调用 act12345 详情',
    })
    await user.click(eventTrigger)
    await act(async () => {
      await flushMicrotasks()
    })

    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('暂无阶段轨迹记录')).toBeInTheDocument()
    expect(within(dialog).getByText('upstream timeout [REDACTED]')).toBeInTheDocument()
    expect(within(dialog).getByTestId('monitor-detail-duration')).toHaveTextContent('—')

    // 会话退出时自动关闭详情抽屉并清空监控数据
    await act(async () => {
      updateSession({ authenticated: false, phase: 'unauthenticated' })
      await flushMicrotasks()
    })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.queryByTestId('kpi-active')).not.toBeInTheDocument()
  })

  it('窄屏 <=640px 切换为卡片流且无 table 溢出，点击卡片详情按钮可打开底部抽屉', async () => {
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
      const getMonitorCallDetail = vi.fn(
        async (callId: string): Promise<MonitorCallRecord> => ({
          callId,
          traceId: 'trace-mobile-01',
          requestId: 'req-mobile-01',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channelId: 'chatgpt',
          operation: 'generate',
          status: 200,
          durationMs: 2_450,
          stages: [],
        }),
      )

      const { container } = renderMonitorPage({
        dataSource: createMockDataSource({ getMonitorCallDetail }),
      })
      await act(async () => {
        await flushMicrotasks()
      })

      // 窄屏下在途请求与最近完成均切为卡片流，无桌面表格
      expect(container.querySelectorAll('table')).toHaveLength(0)

      const mobileDetailBtn = screen.getByRole('button', {
        name: '查看调用 rec11111 详情',
      })
      await user.click(mobileDetailBtn)
      await act(async () => {
        await flushMicrotasks()
      })

      expect(getMonitorCallDetail).toHaveBeenCalledWith(
        'rec11111aaaa2222',
        expect.any(AbortSignal),
      )
      expect(screen.getByRole('dialog')).toBeInTheDocument()
      expect(screen.getByText('trace-mobile-01')).toBeInTheDocument()
    } finally {
      window.matchMedia = originalMatchMedia
    }
  })

  it('[W5] 跨筛选条件切换后新筛选请求失败时绝不借用旧筛选快照误标「筛选命中」，而是清晰展示错误恢复态', async () => {
    vi.useRealTimers()
    const user = userEvent.setup()
    const getMonitorRealtime = vi
      .fn<NonNullable<ConsoleDataSource['getMonitorRealtime']>>()
      .mockResolvedValueOnce(
        createMonitorSnapshotFixture({
          updatedAt: '2026-12-29 14:40:00',
          summary: {
            ...createMonitorSnapshotFixture().summary,
            completed: 12,
            total: 12,
          },
        }),
      )
      .mockRejectedValueOnce(new Error('筛选渠道查询超时'))
      .mockResolvedValueOnce(
        createMonitorSnapshotFixture({
          updatedAt: '2026-12-29 14:41:00',
          summary: {
            ...createMonitorSnapshotFixture().summary,
            completed: 3,
            total: 3,
          },
        }),
      )

    renderMonitorPage({
      dataSource: createMockDataSource({ getMonitorRealtime }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // 初始 channel=all 加载成功
    expect(screen.getByText('更新 14:40:00')).toBeInTheDocument()
    expect(screen.getByTestId('kpi-completed')).toBeInTheDocument()

    // 切换渠道筛选为 Vivify，且服务端返回失败
    await user.click(screen.getByLabelText('渠道筛选'))
    await user.click(screen.getByRole('option', { name: 'Vivify' }))
    await act(async () => {
      await flushMicrotasks()
    })

    // 必须展示清晰的错误恢复态，绝不能保留旧 channel=all 快照或渲染 monitor-stale-error
    expect(screen.getByTestId('monitor-initial-error')).toBeInTheDocument()
    expect(screen.getByText('筛选渠道查询超时')).toBeInTheDocument()
    expect(screen.queryByTestId('monitor-stale-error')).not.toBeInTheDocument()
    expect(screen.queryByTestId('kpi-completed')).not.toBeInTheDocument()
    expect(screen.queryByText('更新 14:40:00')).not.toBeInTheDocument()

    // 点击重新加载成功恢复新筛选快照
    await user.click(screen.getByRole('button', { name: '重新加载' }))
    await act(async () => {
      await flushMicrotasks()
    })
    expect(screen.queryByTestId('monitor-initial-error')).not.toBeInTheDocument()
    expect(screen.getByText('更新 14:41:00')).toBeInTheDocument()
  })

  it('抽屉接入 DrawerPagerNav（支持 Alt+↑/↓ 连续翻阅）与 CollapsibleErrorBar，且全页零 border-dashed 虚线框', async () => {
    vi.useRealTimers()
    const user = userEvent.setup()
    const getMonitorCallDetail = vi.fn(
      async (callId: string): Promise<MonitorCallRecord> => ({
        callId,
        traceId: `trace-${callId.slice(0, 8)}`,
        requestId: `req-${callId.slice(0, 8)}`,
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        channelId: 'chatgpt',
        operation: 'generate',
        status: callId.startsWith('rec22222') ? 429 : 200,
        durationMs: callId.startsWith('rec22222') ? 980 : 3_120,
        error: callId.startsWith('rec22222')
          ? 'rate limited by upstream'
          : undefined,
        stages: [],
      }),
    )

    const { container } = renderMonitorPage({
      dataSource: createMockDataSource({ getMonitorCallDetail }),
    })
    await act(async () => {
      await flushMicrotasks()
    })

    // 确认监控页面无任何 border-dashed 虚线空态框
    expect(container.querySelector('.border-dashed')).toBeNull()

    // 点击第一条最近完成记录打开详情
    await user.click(
      screen.getByRole('button', { name: '查看调用 rec11111 详情' }),
    )
    await act(async () => {
      await flushMicrotasks()
    })

    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('1/4')).toBeInTheDocument()
    expect(within(dialog).getByText('trace-rec11111')).toBeInTheDocument()

    // 按 Alt+ArrowDown 翻阅至第 2 条记录（含错误摘要，走 CollapsibleErrorBar）
    fireEvent.keyDown(window, { key: 'ArrowDown', altKey: true })
    await act(async () => {
      await flushMicrotasks()
    })

    expect(within(dialog).getByText('2/4')).toBeInTheDocument()
    expect(within(dialog).getByText('trace-rec22222')).toBeInTheDocument()
    const errorBar = dialog.querySelector('[data-slot="collapsible-error-bar"]')
    expect(errorBar).not.toBeNull()
    expect(errorBar).toHaveAttribute('data-expanded', 'false')

    // 点击错误摘要展开详情
    await user.click(
      within(errorBar as HTMLElement).getByRole('button', { name: /错误摘要/ }),
    )
    expect(errorBar).toHaveAttribute('data-expanded', 'true')

    // 按 Alt+ArrowUp 回到第 1 条
    fireEvent.keyDown(window, { key: 'ArrowUp', altKey: true })
    await act(async () => {
      await flushMicrotasks()
    })
    expect(within(dialog).getByText('1/4')).toBeInTheDocument()
    expect(within(dialog).getByText('trace-rec11111')).toBeInTheDocument()
  })
})

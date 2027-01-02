import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type {
  AuthSession,
  ChannelCatalogSnapshot,
  ChartRange,
  ConsoleAuthService,
  ConsoleDataSource,
  OverviewCallsSnapshot,
  OverviewPoolSnapshot,
  OverviewStatsRange,
  OverviewStatsSnapshot,
} from '@/contracts/console'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import { TooltipProvider } from '@/components/ui/tooltip'
import {
  clearAllConsoleHandoffsAndReturnState,
  consumeConsoleHandoff,
  hasPendingReturnSnapshot,
  saveConsoleReturnSnapshot,
} from '@/lib/consoleHandoff'
import { createDemoServices } from '@/test/fixtures/mockConsoleServices'
import { OverviewPage, type OverviewPageProps } from './OverviewPage'

function renderOverview(options?: {
  onDrilldownAccounts?: OverviewPageProps['onDrilldownAccounts']
  onNavigate?: OverviewPageProps['onNavigate']
  normalDelayMs?: number
  slowDelayMs?: number
  beforeRender?: (services: ReturnType<typeof createDemoServices>) => void
}) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
      },
    },
  })
  const services = createDemoServices(queryClient, {
    initialAuthenticated: true,
    normalDelayMs: options?.normalDelayMs ?? 5,
    slowDelayMs: options?.slowDelayMs ?? 240,
  })
  options?.beforeRender?.(services)

  const onDrilldownAccounts = options?.onDrilldownAccounts ?? vi.fn()
  const onNavigate = options?.onNavigate ?? vi.fn()
  const utils = render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider delayDuration={0}>
        <ConsoleServicesProvider value={services}>
          <OverviewPage
            todayDay="2026-12-29"
            onDrilldownAccounts={onDrilldownAccounts}
            onNavigate={onNavigate}
          />
        </ConsoleServicesProvider>
      </TooltipProvider>
    </QueryClientProvider>,
  )

  return {
    ...utils,
    queryClient,
    services,
    onDrilldownAccounts,
    onNavigate,
  }
}

function createRealPoolFixture(
  overrides?: Partial<OverviewPoolSnapshot>,
): OverviewPoolSnapshot {
  return {
    snapshotAt: '2026-03-01T06:15:30Z',
    pool: {
      total: 10,
      normal: 7,
      limited: 1,
      abnormal: 1,
      disabled: 1,
    },
    channels: [
      {
        channel: 'chatgpt',
        label: 'ChatGPT 默认',
        routesLabel: '默认线路',
        counts: { total: 5, normal: 3, limited: 0, abnormal: 1, disabled: 1 },
        balance: {
          unit: 'images_per_day',
          numericTotal: 80,
          unlimitedCount: 1,
          unknownCount: 1,
          zeroCount: 1,
          formattedSummary: '80 张/日',
        },
        healthStatus: 'attention',
      },
      {
        channel: 'vivify',
        label: 'Vivify 默认',
        routesLabel: '默认线路',
        counts: { total: 2, normal: 1, limited: 1, abnormal: 0, disabled: 0 },
        balance: {
          unit: 'credits',
          numericTotal: 320,
          unlimitedCount: null,
          unknownCount: 0,
          zeroCount: 0,
          formattedSummary: '320 积分',
        },
        healthStatus: 'degraded',
      },
      {
        channel: 'igly',
        label: 'igly 默认',
        routesLabel: '默认线路',
        counts: { total: 3, normal: 3, limited: 0, abnormal: 0, disabled: 0 },
        balance: {
          unit: 'credits',
          numericTotal: null,
          unlimitedCount: null,
          unknownCount: 3,
          zeroCount: null,
          formattedSummary: '—',
        },
        healthStatus: 'healthy',
      },
    ],
    ...overrides,
  }
}

function createRealCatalogFixture(): ChannelCatalogSnapshot {
  return {
    channels: [
      {
        id: 'chatgpt',
        name: 'ChatGPT 生产',
        shortName: 'ChatGPT',
        enabled: true,
        routesLabel: 'Web / Codex 双线路',
        meterKind: 'quota',
      },
      {
        id: 'vivify',
        name: 'Vivify 生产',
        shortName: 'Vivify',
        enabled: true,
        routesLabel: '8 款 vivify-* 模型',
        meterKind: 'credits',
      },
      {
        id: 'igly',
        name: 'igly 生产',
        shortName: 'igly',
        enabled: true,
        routesLabel: '8 款 igly-* 模型',
        meterKind: 'credits',
      },
    ],
  }
}

function createRealStatsFixture(
  overrides?: Partial<OverviewStatsSnapshot>,
): OverviewStatsSnapshot {
  return {
    fetchedAt: '2026-03-01T08:00:10Z',
    chartRange: '24h',
    chartRangeLabel: '滚动 24 小时',
    chartWindowDescription: '滚动 24 小时（UTC+8，按统计截止完整分钟对齐）',
    scope: 'derived',
    rangeMode: '24h',
    granularity: 'hour',
    timezone: 'Asia/Shanghai',
    from: '2026-02-28T16:00:00+08:00',
    toExclusive: '2026-03-01T16:00:00+08:00',
    asOf: '2026-03-01T16:00:10+08:00',
    coverage: {
      status: 'ready',
      complete: true,
      generation: 3,
      backfillDone: true,
      backfillProgressPct: 100,
      watermarkAt: '2026-03-01T16:00:00+08:00',
      coveredFrom: '2026-02-28T16:00:00+08:00',
      coveredToExclusive: '2026-03-01T16:00:00+08:00',
      logDroppedCount: 0,
      logUncertainCount: 0,
      notice: '',
    },
    totals: {
      total: 150,
      success: 132,
      failed: 10,
      limited: 8,
      unknown: 0,
      successRate: 88.0,
      avgDurationMs: 2450,
      durationSampleCount: 140,
      activeModelCount: 25,
      namedModelCallsTotal: 145,
      unnamedModelCallsTotal: 5,
      namedChannelCallsTotal: 147,
      unnamedChannelCallsTotal: 3,
    },
    buckets: [
      {
        start: '2026-03-01T13:00:00+08:00',
        endExclusive: '2026-03-01T14:00:00+08:00',
        label: '13:00',
        covered: true,
        total: 60,
        success: 54,
        failed: 4,
        limited: 2,
        unknown: 0,
        successRate: 90.0,
        avgDurationMs: 2200,
        durationSampleCount: 55,
        byChannel: { chatgpt: 36, vivify: 22, '': 2 },
      },
      {
        start: '2026-03-01T14:00:00+08:00',
        endExclusive: '2026-03-01T15:00:00+08:00',
        label: '14:00',
        covered: true,
        total: 0,
        success: 0,
        failed: 0,
        limited: 0,
        unknown: 0,
        successRate: null,
        avgDurationMs: null,
        durationSampleCount: 0,
        byChannel: {},
      },
      {
        start: '2026-03-01T15:00:00+08:00',
        endExclusive: '2026-03-01T16:00:00+08:00',
        label: '15:00',
        covered: true,
        total: 90,
        success: 78,
        failed: 6,
        limited: 6,
        unknown: 0,
        successRate: 86.7,
        avgDurationMs: 2612,
        durationSampleCount: 85,
        byChannel: { chatgpt: 54, vivify: 35, '': 1 },
      },
    ],
    channels: [
      {
        channelId: 'chatgpt',
        present: true,
        total: 90,
        success: 81,
        failed: 5,
        limited: 4,
        unknown: 0,
        successRate: 90.0,
        avgDurationMs: 2100,
        durationSampleCount: 85,
        sharePercent: 60.0,
      },
      {
        channelId: 'vivify',
        present: true,
        total: 57,
        success: 49,
        failed: 4,
        limited: 4,
        unknown: 0,
        successRate: 86.0,
        avgDurationMs: 3000,
        durationSampleCount: 55,
        sharePercent: 38.0,
      },
      {
        channelId: '',
        present: false,
        total: 3,
        success: 2,
        failed: 1,
        limited: 0,
        unknown: 0,
        successRate: 66.7,
        avgDurationMs: null,
        durationSampleCount: 0,
        sharePercent: 2.0,
      },
    ],
    models: [
      {
        model: 'gpt-image-2.6',
        present: true,
        isOther: false,
        total: 90,
        success: 81,
        failed: 5,
        limited: 4,
        unknown: 0,
        successRate: 90.0,
        avgDurationMs: 2100,
        durationSampleCount: 85,
        sharePercent: 60.0,
      },
      {
        model: 'vivify-flux-pro',
        present: true,
        isOther: false,
        total: 45,
        success: 40,
        failed: 3,
        limited: 2,
        unknown: 0,
        successRate: 88.9,
        avgDurationMs: 3100,
        durationSampleCount: 45,
        sharePercent: 30.0,
      },
      {
        model: '__other__',
        present: true,
        isOther: true,
        total: 10,
        success: 8,
        failed: 1,
        limited: 1,
        unknown: 0,
        successRate: 80.0,
        avgDurationMs: 2800,
        durationSampleCount: 10,
        sharePercent: 6.7,
      },
      {
        model: '',
        present: false,
        isOther: false,
        total: 5,
        success: 3,
        failed: 1,
        limited: 1,
        unknown: 0,
        successRate: 60.0,
        avgDurationMs: null,
        durationSampleCount: 0,
        sharePercent: 3.3,
      },
    ],
    modelSeries: [
      {
        model: 'gpt-image-2.6',
        present: true,
        isOther: false,
        total: 90,
        points: [36, 0, 54],
      },
      {
        model: 'vivify-flux-pro',
        present: true,
        isOther: false,
        total: 45,
        points: [18, 0, 27],
      },
      {
        model: '__other__',
        present: true,
        isOther: true,
        total: 10,
        points: [4, 0, 6],
      },
      {
        model: '',
        present: false,
        isOther: false,
        total: 5,
        points: [2, 0, 3],
      },
    ],
    ...overrides,
  }
}

function createRealCallsFixture(
  overrides?: Partial<OverviewCallsSnapshot>,
): OverviewCallsSnapshot {
  return {
    fetchedAt: '2026-03-01T06:18:45Z',
    chartRange: { start: '2026-03-01', end: '2026-03-01' },
    chartRangeLabel: '2026-03-01（今日）',
    chartWindowDescription: '2026-03-01 – 2026-03-01（按 UTC+8 自然日统计）',
    scope: 'sql',
    scopeLabel: 'SQL 汇总',
    totalCalls: 120,
    successCalls: 100,
    failedCalls: 12,
    limitedCalls: 8,
    namedModelCallsTotal: 110,
    activeModelCount: 2,
    callTrend: null,
    supportsChannelBreakdown: false,
    modelShares: [
      { model: 'gpt-image-2.6', calls: 77, sharePercent: 70.0 },
      { model: 'vivify-flux-pro', calls: 33, sharePercent: 30.0 },
    ],
    ...overrides,
  }
}

function renderRealOverview(options?: {
  todayDay?: string
  getAccountPoolSummary?: ConsoleDataSource['getAccountPoolSummary']
  getChannelCatalog?: ConsoleDataSource['getChannelCatalog']
  getOverviewStats?: ConsoleDataSource['getOverviewStats'] | null
  getOverviewCalls?: ConsoleDataSource['getOverviewCalls']
  getMonitorRealtime?: ConsoleDataSource['getMonitorRealtime']
  listImageTasks?: ConsoleDataSource['listImageTasks']
  onDrilldownAccounts?: OverviewPageProps['onDrilldownAccounts']
  onNavigate?: OverviewPageProps['onNavigate']
}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 2,
    displayName: '管理员',
    version: '1.0.0',
    setup: { state: 'installed', database: null },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }
  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: () => () => {},
    initialize: async () => session,
    recheckSetup: async () => session,
    recheckSession: async () => session,
    login: async () => session,
    logout: async () => ({ status: 'logged_out' }),
  }

  const getAccountPoolSummary = vi.fn(
    options?.getAccountPoolSummary ?? (async () => createRealPoolFixture()),
  )
  const getChannelCatalog = vi.fn(
    options?.getChannelCatalog ?? (async () => createRealCatalogFixture()),
  )
  const getOverviewStats =
    options?.getOverviewStats === null
      ? undefined
      : vi.fn(
          options?.getOverviewStats ??
            (async (range: OverviewStatsRange) => {
              const label =
                range === '24h'
                  ? '滚动 24 小时'
                  : range === 'today'
                    ? '今日'
                    : range === '7d'
                      ? '近 7 日'
                      : range === '30d'
                        ? '近 30 日'
                        : range === '90d'
                          ? '近 90 日'
                          : range === 'this_month'
                            ? '本月'
                            : `${range.start} – ${range.end}`
              return createRealStatsFixture({
                chartRange: range,
                chartRangeLabel: label,
                rangeMode:
                  range === '24h'
                    ? '24h'
                    : range === 'today'
                      ? 'day'
                      : 'multi_day',
                granularity:
                  range === '24h' || range === 'today' ? 'hour' : 'day',
              })
            }),
        )
  const getOverviewCalls = vi.fn(
    options?.getOverviewCalls ??
      (async (range: ChartRange) => {
        const rangeLabel =
          typeof range === 'string'
            ? range
            : range.start === range.end
              ? `${range.start}（今日）`
              : `${range.start} – ${range.end}`
        return createRealCallsFixture({
          chartRange: range,
          chartRangeLabel: rangeLabel,
        })
      }),
  )

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary,
    getChannelCatalog,
    getOverviewCalls,
    ...(getOverviewStats ? { getOverviewStats } : {}),
    ...(options?.getMonitorRealtime
      ? { getMonitorRealtime: options.getMonitorRealtime }
      : {}),
    ...(options?.listImageTasks ? { listImageTasks: options.listImageTasks } : {}),
    listAccounts: vi.fn(),
  }

  const services: ConsoleServices = { auth, dataSource }
  const onDrilldownAccounts = options?.onDrilldownAccounts ?? vi.fn()
  const onNavigate = options?.onNavigate ?? vi.fn()

  const utils = render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider delayDuration={0}>
        <ConsoleServicesProvider value={services}>
          <OverviewPage
            todayDay={options?.todayDay ?? '2026-03-01'}
            onDrilldownAccounts={onDrilldownAccounts}
            onNavigate={onNavigate}
          />
        </ConsoleServicesProvider>
      </TooltipProvider>
    </QueryClientProvider>,
  )

  return {
    ...utils,
    queryClient,
    services,
    onDrilldownAccounts,
    onNavigate,
    getAccountPoolSummary,
    getChannelCatalog,
    getOverviewStats,
    getOverviewCalls,
  }
}

describe('OverviewPage（样本夹具回归与懒加载图表）', () => {
  it('展示由统一样本计算的 24 = 19 + 2 + 1 + 2 号池统计与「渠道状态」[账号 | 余额] 单位隔离切换', async () => {
    const user = userEvent.setup()
    renderOverview()

    const kpiSection = await screen.findByRole('region', {
      name: '号池账号统计',
    })

    expect(
      await screen.findByTitle('号池快照 · 2026-12-29 13:20:00'),
    ).toBeInTheDocument()
    expect(
      within(kpiSection).getByRole('button', { name: '查看全部账号，共 24 个' }),
    ).toHaveTextContent('24')
    expect(
      within(kpiSection).getByRole('button', {
        name: '筛选正常状态账号，共 19 个',
      }),
    ).toHaveTextContent('19')
    expect(
      within(kpiSection).getByRole('button', {
        name: '筛选限流状态账号，共 2 个',
      }),
    ).toHaveTextContent('2')
    expect(
      within(kpiSection).getByRole('button', {
        name: '筛选异常状态账号，共 1 个',
      }),
    ).toHaveTextContent('1')
    expect(
      within(kpiSection).getByRole('button', {
        name: '筛选禁用状态账号，共 2 个',
      }),
    ).toHaveTextContent('2')

    const channelsSection = screen.getByRole('region', {
      name: '渠道状态与近期运维',
    })
    // 默认展示「账号」视图，仅 1 张合并后的「渠道状态」卡
    expect(
      within(channelsSection).getByRole('heading', { name: '渠道状态' }),
    ).toBeInTheDocument()
    expect(
      within(channelsSection).getByRole('heading', { name: '近期异常与待核验' }),
    ).toBeInTheDocument()
    for (const name of ['ChatGPT', 'Vivify', 'igly']) {
      expect(
        within(channelsSection).getAllByRole('rowheader', { name }),
      ).toHaveLength(1)
    }

    // 切换到「余额」视图，严格保持图片额度与积分独立核算
    const channelViewGroup = within(channelsSection).getByRole('group', {
      name: '渠道状态视图',
    })
    await user.click(within(channelViewGroup).getByRole('button', { name: '余额' }))

    expect(
      within(channelsSection).getByText('图片额度与积分独立核算'),
    ).toBeInTheDocument()
    expect(within(channelsSection).getByTitle('ChatGPT（图片额度）')).toBeInTheDocument()
    expect(within(channelsSection).getByTitle('Vivify（可用积分）')).toBeInTheDocument()
    expect(within(channelsSection).getByTitle('igly（可用积分）')).toBeInTheDocument()

    expect(within(channelsSection).getByText('174 张/日')).toBeInTheDocument()
    expect(within(channelsSection).getByText('420 积分')).toBeInTheDocument()
    expect(within(channelsSection).getByText('2,830 积分')).toBeInTheDocument()

    const balanceTable = within(channelsSection).getByRole('table')
    const balanceRows = within(balanceTable).getAllByRole('row')
    const chatgptBalanceRow = balanceRows.find((r) =>
      within(r).queryByRole('rowheader', { name: 'ChatGPT' }),
    )!
    const vivifyBalanceRow = balanceRows.find((r) =>
      within(r).queryByRole('rowheader', { name: 'Vivify' }),
    )!
    const iglyBalanceRow = balanceRows.find((r) =>
      within(r).queryByRole('rowheader', { name: 'igly' }),
    )!

    expect(within(chatgptBalanceRow).getByText('无限 1')).toBeInTheDocument()
    expect(within(chatgptBalanceRow).getByText('未知 2')).toBeInTheDocument()
    expect(within(chatgptBalanceRow).getByText('零额 1')).toBeInTheDocument()

    expect(within(vivifyBalanceRow).getByText('零额 1')).toBeInTheDocument()
    expect(within(vivifyBalanceRow).queryByText(/无限/)).not.toBeInTheDocument()
    expect(within(vivifyBalanceRow).queryByText(/未知/)).not.toBeInTheDocument()

    expect(within(iglyBalanceRow).getByText('无限 1')).toBeInTheDocument()
    expect(within(iglyBalanceRow).getByText('未知 1')).toBeInTheDocument()
    expect(within(iglyBalanceRow).getByText('零额 1')).toBeInTheDocument()

    expect(screen.queryByText(/3,?424/)).not.toBeInTheDocument()
  })

  it('点击「Vivify · 限流 1」及 KPI / 渠道总数触发准确下钻参数', async () => {
    const user = userEvent.setup()
    const { onDrilldownAccounts } = renderOverview()

    const vivifyLimitedBtn = await screen.findByRole('button', {
      name: 'Vivify · 限流 1',
    })
    expect(vivifyLimitedBtn).toHaveTextContent(/^1$/)

    await user.click(vivifyLimitedBtn)
    expect(onDrilldownAccounts).toHaveBeenLastCalledWith({
      channel: 'vivify',
      status: 'limited',
    })

    await user.click(
      screen.getByRole('button', { name: '查看 Vivify 渠道全部账号，共 2 个' }),
    )
    expect(onDrilldownAccounts).toHaveBeenLastCalledWith({
      channel: 'vivify',
    })

    await user.click(
      screen.getByRole('button', { name: '筛选限流状态账号，共 2 个' }),
    )
    expect(onDrilldownAccounts).toHaveBeenLastCalledWith({
      status: 'limited',
    })

    await user.click(
      screen.getByRole('button', { name: '查看全部账号，共 24 个' }),
    )
    expect(onDrilldownAccounts).toHaveBeenLastCalledWith({})

    await user.click(
      screen.getByRole('button', { name: /健康摘要：ChatGPT/ }),
    )
    expect(onDrilldownAccounts).toHaveBeenLastCalledWith({
      channel: 'chatgpt',
      status: 'abnormal',
    })
  })

  it('切换 24h 与 7d 图表周期仅更新调用统计，不改变上方号池 24 快照，且支持图表样式切换与语义无障碍表', async () => {
    const user = userEvent.setup()
    renderOverview()

    const chartsSection = await screen.findByRole('region', {
      name: '调用趋势与模型占比',
    })

    const kpi = within(screen.getByRole('region', { name: '号池账号统计' }))
    expect(kpi.getByText('798')).toBeInTheDocument()
    expect(kpi.getByText('94.2%')).toBeInTheDocument()
    expect(kpi.getByText('46')).toBeInTheDocument()
    expect(kpi.getByText('5')).toBeInTheDocument()
    expect(within(chartsSection).queryByText('798 次')).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    await user.click(screen.getByRole('button', { name: '近 7 日' }))
    await user.click(screen.getByRole('button', { name: '确认' }))

    expect(await kpi.findByText('5,233')).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '查看全部账号，共 24 个' }),
    ).toHaveTextContent('24')

    const barToggle = screen.getByRole('button', { name: '柱状图' })
    await user.click(barToggle)
    expect(barToggle).toHaveAttribute('aria-pressed', 'true')
    expect(
      screen.queryByText(/查看调用趋势数值明细/),
    ).not.toBeInTheDocument()
    expect(screen.getByText('近 7 天调用统计时间桶明细')).toBeInTheDocument()
    expect(screen.getAllByText('gpt-image-2.6').length).toBeGreaterThanOrEqual(1)

    const viewSelect = screen.getByRole('combobox', { name: '趋势分析维度' })
    await user.click(viewSelect)
    await user.click(screen.getByRole('option', { name: '分渠道' }))
    expect(
      screen.getByRole('heading', { name: '分渠道趋势' }),
    ).toBeInTheDocument()
    const breakdownGroup = screen.getByRole('group', { name: '占比构成视角' })
    await user.click(
      within(breakdownGroup).getByRole('button', { name: '渠道' }),
    )
    expect(
      screen.getByRole('heading', { name: '渠道调用占比' }),
    ).toBeInTheDocument()

    await user.click(barToggle)
    expect(barToggle).toHaveAttribute('aria-pressed', 'true')
    await user.click(
      within(breakdownGroup).getByRole('button', { name: '模型' }),
    )
    expect(screen.getAllByText('gpt-image-2.6').length).toBeGreaterThanOrEqual(1)

    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    await user.click(screen.getByRole('button', { name: '滚动 24 小时' }))
    await user.click(screen.getByRole('button', { name: '确认' }))
    expect(await kpi.findByText('798')).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '查看全部账号，共 24 个' }),
    ).toHaveTextContent('24')
  })

  it('只在手动读取时旋转刷新图标，可切换单序列再恢复', async () => {
    const user = userEvent.setup()
    renderOverview({ normalDelayMs: 120 })
    const refresh = screen.getByRole('button', { name: '刷新概览' })
    expect(refresh).toHaveAttribute('data-state', 'idle')
    expect(refresh).not.toHaveAttribute('aria-busy', 'true')
    expect(refresh).toHaveTextContent(/^$/)
    const success = await screen.findByRole('button', { name: '成功 752' })
    await user.click(success)
    expect(success).toHaveAttribute('aria-pressed', 'true')
    await user.click(success)
    expect(success).toHaveAttribute('aria-pressed', 'false')
    await user.click(refresh)
    expect(refresh).toHaveAttribute('aria-busy', 'true')
    expect(refresh).toHaveAttribute('data-state', 'busy')
    await waitFor(() =>
      expect(refresh).toHaveAttribute('data-state', 'idle'),
    )
  })

  it('渠道增加时在单张「渠道状态」卡内联动检索账号与余额两视图且不改变账号汇总', async () => {
    const user = userEvent.setup()
    renderOverview({
      beforeRender: ({ dataSource }) => {
        const load = dataSource.getAccountPoolSummary
        vi.spyOn(dataSource, 'getAccountPoolSummary').mockImplementation(
          async (...args) => {
            const snapshot = await load(...args)
            const [first] = snapshot.channels
            if (!first) throw new Error('缺少渠道样本')
            for (let i = 1; i <= 10; i++) {
              snapshot.channels.push({
                ...first,
                channel: `test-${i}` as typeof first.channel,
                label: `演示渠道 ${i}`,
              })
            }
            return snapshot
          },
        )
      },
    })
    const section = within(
      await screen.findByRole('region', { name: '渠道状态与近期运维' }),
    )
    const search = section.getByRole('searchbox')
    expect(section.getAllByRole('table')).toHaveLength(1)
    expect(section.getAllByRole('rowheader')).toHaveLength(13)
    await user.type(search, 'Vivify')
    expect(section.getAllByRole('rowheader')).toHaveLength(1)
    expect(
      section.getByRole('button', { name: 'Vivify · 限流 1' }),
    ).toBeEnabled()
    expect(
      screen.getByRole('button', { name: '查看全部账号，共 24 个' }),
    ).toBeEnabled()

    // 切到余额视图仍沿用同一检索过滤
    const channelViewGroup = section.getByRole('group', {
      name: '渠道状态视图',
    })
    await user.click(within(channelViewGroup).getByRole('button', { name: '余额' }))
    expect(section.getAllByRole('rowheader')).toHaveLength(1)
    expect(section.getByText('420 积分')).toBeInTheDocument()

    await user.clear(search)
    expect(section.getAllByRole('rowheader')).toHaveLength(13)
  })

  it('首次号池与调用同时读取失败时展示行内错误卡且绝不渲染假零统计，点击重试可完整恢复', async () => {
    const user = userEvent.setup()
    renderOverview({
      beforeRender: ({ dataSource }) => {
        const poolOrig = dataSource.getAccountPoolSummary
        const statsOrig = dataSource.getOverviewStats!
        vi.spyOn(dataSource, 'getAccountPoolSummary')
          .mockRejectedValueOnce(new Error('模拟号池首次失败'))
          .mockImplementation(poolOrig)
        vi.spyOn(dataSource, 'getOverviewStats')
          .mockRejectedValueOnce(new Error('模拟调用首次失败'))
          .mockImplementation(statsOrig)
      },
    })

    const alerts = await screen.findAllByRole('alert')
    expect(alerts).toHaveLength(2)
    expect(screen.getByText('号池快照读取失败')).toBeInTheDocument()
    expect(screen.getByText('滚动 24 小时调用统计读取失败')).toBeInTheDocument()

    expect(
      screen.queryByRole('region', { name: '号池账号统计' }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('region', { name: '渠道状态与近期运维' }),
    ).not.toBeInTheDocument()
    expect(screen.queryByText('账号总数')).not.toBeInTheDocument()

    await user.click(within(alerts[0]!).getByRole('button', { name: '重试' }))
    await user.click(within(alerts[1]!).getByRole('button', { name: '重试' }))
    expect(
      await screen.findByRole('button', { name: 'Vivify · 限流 1' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '查看全部账号，共 24 个' }),
    ).toHaveTextContent('24')
  })

  it('已有缓存时刷新失败保留旧快照并弹出过期警告条，点击重试恢复正常', async () => {
    const user = userEvent.setup()
    const { services } = renderOverview()

    expect(
      await screen.findByRole('button', { name: 'Vivify · 限流 1' }),
    ).toBeInTheDocument()
    // 等待底部右侧「近期异常与待核验」首次静默探测落定，避免与 armFailNext() 竞态
    await waitFor(() => {
      expect(
        screen.queryByText(/正在检查近期异常与待核验状态/),
      ).not.toBeInTheDocument()
    })

    services.demoControls.armFailNext()
    await user.click(screen.getByRole('button', { name: '刷新概览' }))

    const staleBanner = await screen.findByRole('alert')
    expect(
      within(staleBanner).getByText(
        '号池快照刷新失败，当前展示为上次缓存快照（可能已过期）',
      ),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '查看全部账号，共 24 个' }),
    ).toHaveTextContent('24')
    expect(
      screen.getByRole('button', { name: 'Vivify · 限流 1' }),
    ).toBeInTheDocument()
    // 切换余额视图确认旧缓存同样保留
    const channelViewGroup = screen.getByRole('group', {
      name: '渠道状态视图',
    })
    await user.click(within(channelViewGroup).getByRole('button', { name: '余额' }))
    expect(screen.getByText('420 积分')).toBeInTheDocument()

    await user.click(within(staleBanner).getByRole('button', { name: '重试' }))
    await waitFor(() => {
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    })
    expect(
      screen.getByRole('button', { name: '查看全部账号，共 24 个' }),
    ).toHaveTextContent('24')
  })

  it('慢速首次等待在 150ms 前不闪烁骨架，超过 150ms 显示结构骨架并在完成后撤除', async () => {
    renderOverview({
      slowDelayMs: 260,
      beforeRender: ({ demoControls }) => {
        demoControls.setMode('slow')
      },
    })

    expect(screen.queryByTestId('overview-skeleton')).not.toBeInTheDocument()
    expect(await screen.findByTestId('overview-skeleton')).toBeInTheDocument()
    expect(
      await screen.findByRole('button', { name: 'Vivify · 限流 1' }),
    ).toBeInTheDocument()
    expect(screen.queryByTestId('overview-skeleton')).not.toBeInTheDocument()
  })
})

describe('OverviewPage（F2 真实派生调用统计、完整 6 类分析与权威零额）', () => {
  it('默认选中「滚动 24 小时」，标明 UTC+8 实际边界与独立截止时间，切换预设仅重发 getOverviewStats 且不重发号池与目录', async () => {
    const user = userEvent.setup()
    const {
      getAccountPoolSummary,
      getChannelCatalog,
      getOverviewStats,
      getOverviewCalls,
    } = renderRealOverview({ todayDay: '2026-03-01' })

    const trigger = await screen.findByRole('button', {
      name: '日期范围：滚动 24 小时（UTC+8）',
    })
    expect(trigger).toHaveTextContent('滚动 24 小时')

    // 口径详情收纳在 ⓘ 统计口径说明中（无重复原生 title），号池更新时间位于健康细带
    const scopeInfoBtn = await screen.findByRole('button', {
      name: '统计口径说明',
    })
    expect(scopeInfoBtn).not.toHaveAttribute('title')
    await userEvent.setup().hover(scopeInfoBtn)
    const scopeTooltip = await screen.findByRole('tooltip')
    expect(scopeTooltip).toHaveTextContent(
      '2026-02-28 16:00 → 2026-03-01 16:00 (UTC+8)',
    )
    expect(scopeTooltip).toHaveTextContent(
      '统计截止：2026-03-01 16:00:00 (UTC+8)',
    )
    expect(
      screen.getByTitle('号池快照 · 2026-03-01T06:15:30Z'),
    ).toHaveTextContent('更新于 14:15:30')

    // 彻底移除 F1 占位提示
    expect(
      screen.queryByText(/当前接口暂未返回分时/),
    ).not.toBeInTheDocument()
    expect(screen.queryByText('F2 聚合')).not.toBeInTheDocument()

    expect(getAccountPoolSummary).toHaveBeenCalledTimes(1)
    expect(getChannelCatalog).toHaveBeenCalledTimes(1)
    expect(getOverviewStats).toHaveBeenCalledTimes(1)
    expect(getOverviewStats).toHaveBeenLastCalledWith(
      '24h',
      expect.any(AbortSignal),
    )
    expect(getOverviewCalls).not.toHaveBeenCalled()

    // 切换多个 F2 预设仅重发 getOverviewStats，号池与渠道目录绝不重发
    for (const [presetLabel, expectedRange] of [
      ['今日', 'today'],
      ['近 7 日', '7d'],
      ['近 30 日', '30d'],
      ['近 90 日', '90d'],
      ['本月', 'this_month'],
    ] as const) {
      await user.click(screen.getByRole('button', { name: /^日期范围/ }))
      const dialog = screen.getByRole('dialog', { name: '选择日期范围' })
      expect(
        within(dialog).queryByRole('button', { name: '近 24 小时' }),
      ).not.toBeInTheDocument()
      await user.click(within(dialog).getByRole('button', { name: presetLabel }))
      await user.click(within(dialog).getByRole('button', { name: '确认' }))

      await waitFor(() => {
        expect(getOverviewStats).toHaveBeenLastCalledWith(
          expectedRange,
          expect.any(AbortSignal),
        )
      })
    }

    expect(getOverviewStats).toHaveBeenCalledTimes(6)
    expect(getAccountPoolSummary).toHaveBeenCalledTimes(1)
    expect(getChannelCatalog).toHaveBeenCalledTimes(1)
    expect(
      screen.getByRole('button', { name: '查看全部账号，共 10 个' }),
    ).toHaveTextContent('10')
  })

  it('支持 5 类趋势视角、面积/柱状切换、模型/渠道占比（显式分母且不猜模型渠道）、排行对账及渠道余额真实选期调用与零额', async () => {
    const user = userEvent.setup()
    const { onDrilldownAccounts } = renderRealOverview({
      todayDay: '2026-03-01',
    })

    // 1. KPI 对账：150 次、88.0%、18（失败 10 · 限流 8）、活跃模型 25（非截断长度 4）、均耗 2.5 s（去冗余彩色 Badge）
    const kpi = within(
      await screen.findByRole('region', { name: '号池账号统计' }),
    )
    expect(kpi.getByText('150')).toBeInTheDocument()
    expect(kpi.getByText('成功 132 · 均耗 2.5 s')).toBeInTheDocument()
    expect(kpi.getByText('88.0%')).toBeInTheDocument()
    expect(kpi.getByText('18')).toBeInTheDocument()
    expect(kpi.getByText('失败 10 · 限流 8')).toBeInTheDocument()
    expect(kpi.getByText('25')).toBeInTheDocument()
    expect(kpi.queryByText('已就绪')).not.toBeInTheDocument()
    expect(kpi.queryByText('平稳')).not.toBeInTheDocument()

    // 2. 8:4 趋势图：切换全部 5 种视角（单下拉）与面积/柱状形态（单分段器）
    const charts = await screen.findByRole('region', {
      name: '调用趋势与模型占比',
    })
    const viewSelect = within(charts).getByRole('combobox', {
      name: '趋势分析维度',
    })
    const styleGroup = within(charts).getByRole('group', {
      name: '调用趋势图表样式',
    })

    expect(charts.querySelector('.recharts-responsive-container')).not.toBeNull()

    // 切柱状图
    await user.click(within(styleGroup).getByRole('button', { name: '柱状图' }))
    expect(
      within(styleGroup).getByRole('button', { name: '柱状图' }),
    ).toHaveAttribute('aria-pressed', 'true')

    // 切成功率
    await user.click(viewSelect)
    await user.click(screen.getByRole('option', { name: '成功率' }))
    expect(
      within(charts).getByRole('heading', { name: '成功率趋势' }),
    ).toBeInTheDocument()
    expect(within(charts).getByText(/区间加权成功率/)).toBeInTheDocument()

    // 切平均耗时
    await user.click(viewSelect)
    await user.click(screen.getByRole('option', { name: '平均耗时' }))
    expect(
      within(charts).getByRole('heading', { name: '平均响应时间' }),
    ).toBeInTheDocument()
    expect(within(charts).getByText(/有效样本 140 条/)).toBeInTheDocument()

    // 切分渠道
    await user.click(viewSelect)
    await user.click(screen.getByRole('option', { name: '分渠道' }))
    expect(
      within(charts).getByRole('heading', { name: '分渠道趋势' }),
    ).toBeInTheDocument()
    expect(
      within(charts).getByRole('button', { name: /ChatGPT 生产 90/ }),
    ).toBeInTheDocument()

    // 切模型分布并切回面积图
    await user.click(viewSelect)
    await user.click(screen.getByRole('option', { name: '模型分布' }))
    expect(
      within(charts).getByRole('heading', { name: '模型请求分布' }),
    ).toBeInTheDocument()
    await user.click(within(styleGroup).getByRole('button', { name: '面积图' }))
    expect(
      within(charts).getByRole('button', { name: /gpt-image-2\.6/ }),
    ).toBeInTheDocument()
    expect(
      within(charts).getByRole('button', { name: /其他模型/ }),
    ).toBeInTheDocument()
    expect(
      within(charts).getByRole('button', { name: /未标模型/ }),
    ).toBeInTheDocument()

    // 3. 右侧占比卡：卡头同行对齐 + 上半圆环占比 + 下半聚合排行明细（含次数/占比/成功率/均耗），彻底移除底部重复折叠卡
    expect(
      screen.queryByRole('region', { name: '模型排行与分渠道调用分析' }),
    ).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '展开明细' })).not.toBeInTheDocument()

    const breakdownGroup = within(charts).getByRole('group', {
      name: '占比构成视角',
    })
    const rightCardHeader = breakdownGroup.closest('[data-slot="card-header"]')
    expect(rightCardHeader).not.toBeNull()
    expect(rightCardHeader?.className).toContain('flex-row')
    const leftCardHeader = viewSelect.closest('[data-slot="card-header"]')
    expect(leftCardHeader).not.toBeNull()
    expect(leftCardHeader?.className).toContain('flex-row')

    expect(
      within(charts).getByRole('img', { name: /模型调用占比圆环/ }),
    ).toBeInTheDocument()
    expect(
      within(charts).getByText(/共 150 次（具名 145 · 未标 5 · 含其他模型）/),
    ).toBeInTheDocument()
    expect(within(charts).getByText('25 款')).toBeInTheDocument()
    const modelList = within(charts).getByRole('list')
    expect(within(modelList).getByText('gpt-image-2.6')).toBeInTheDocument()
    expect(within(modelList).getByText('其他模型')).toBeInTheDocument()
    expect(within(modelList).getByText('未标模型')).toBeInTheDocument()
    expect(within(modelList).getByText('90.0%')).toBeInTheDocument()
    expect(within(modelList).getByText('均耗 2.1 s')).toBeInTheDocument()
    // 模型列表绝不渲染渠道徽章或虚假下钻按钮
    expect(within(modelList).queryAllByRole('button')).toHaveLength(0)

    await user.click(
      within(breakdownGroup).getByRole('button', { name: '渠道' }),
    )
    expect(
      within(charts).getByRole('heading', { name: '渠道调用占比' }),
    ).toBeInTheDocument()
    expect(
      within(charts).getByRole('img', { name: /渠道调用占比圆环/ }),
    ).toBeInTheDocument()
    expect(within(charts).getByText('未标渠道')).toBeInTheDocument()
    const chBtn = within(charts).getByRole('button', {
      name: /ChatGPT 生产/,
    })
    await user.click(chBtn)
    expect(onDrilldownAccounts).toHaveBeenLastCalledWith({ channel: 'chatgpt' })

    // 4. 底部渠道状态卡：切到「余额」视图验证选期调用真实列值 + 真实「零额 1」
    const details = screen.getByRole('region', { name: '渠道状态与近期运维' })
    const channelViewGroup = within(details).getByRole('group', {
      name: '渠道状态视图',
    })
    await user.click(within(channelViewGroup).getByRole('button', { name: '余额' }))
    const balanceTable = within(details).getByRole('table')
    const balanceRows = within(balanceTable).getAllByRole('row')
    const chatgptRow = balanceRows.find((r) =>
      within(r).queryByRole('rowheader', { name: 'ChatGPT 生产' }),
    )!
    const vivifyRow = balanceRows.find((r) =>
      within(r).queryByRole('rowheader', { name: 'Vivify 生产' }),
    )!
    const iglyRow = balanceRows.find((r) =>
      within(r).queryByRole('rowheader', { name: 'igly 生产' }),
    )!

    expect(within(chatgptRow).getByText('90 次')).toBeInTheDocument()
    expect(within(chatgptRow).getByText('60.0%')).toBeInTheDocument()
    expect(within(chatgptRow).getByText('零额 1')).toBeInTheDocument()

    expect(within(vivifyRow).getByText('57 次')).toBeInTheDocument()
    expect(within(vivifyRow).getByText('38.0%')).toBeInTheDocument()
    expect(within(vivifyRow).queryByText(/零额/)).not.toBeInTheDocument()

    expect(within(iglyRow).getByText('0 次')).toBeInTheDocument()
    expect(within(iglyRow).getByText('0.0%')).toBeInTheDocument()
    expect(within(iglyRow).getByText('暂无数值汇总')).toBeInTheDocument()
    expect(within(iglyRow).queryByText(/零额/)).not.toBeInTheDocument()
  })

  it('诚实处理 0 调用、零耗时样本、回填中（含未覆盖段不画假 0）、追赶中、重建中及异步日志队列丢弃告警', async () => {
    const user = userEvent.setup()

    // 场景 1：回填中 45% + 未覆盖桶 + 零耗时样本 + 日志队列丢弃告警
    const building = renderRealOverview({
      getOverviewStats: async () =>
        createRealStatsFixture({
          coverage: {
            status: 'building',
            complete: false,
            generation: 4,
            backfillDone: false,
            backfillProgressPct: 45,
            watermarkAt: '2026-03-01T15:00:00+08:00',
            coveredFrom: '2026-03-01T14:00:00+08:00',
            coveredToExclusive: '2026-03-01T15:00:00+08:00',
            logDroppedCount: 12,
            logUncertainCount: 3,
            notice: '历史调用统计回填中，当前仅展示已完成部分',
          },
          totals: {
            total: 20,
            success: 18,
            failed: 1,
            limited: 1,
            unknown: 0,
            successRate: 90.0,
            avgDurationMs: null,
            durationSampleCount: 0,
            activeModelCount: 1,
            namedModelCallsTotal: 20,
            unnamedModelCallsTotal: 0,
            namedChannelCallsTotal: 20,
            unnamedChannelCallsTotal: 0,
          },
          buckets: [
            {
              start: '2026-03-01T13:00:00+08:00',
              endExclusive: '2026-03-01T14:00:00+08:00',
              label: '13:00',
              covered: false,
              total: 0,
              success: 0,
              failed: 0,
              limited: 0,
              unknown: 0,
              successRate: null,
              avgDurationMs: null,
              durationSampleCount: 0,
              byChannel: {},
            },
            {
              start: '2026-03-01T14:00:00+08:00',
              endExclusive: '2026-03-01T15:00:00+08:00',
              label: '14:00',
              covered: true,
              total: 20,
              success: 18,
              failed: 1,
              limited: 1,
              unknown: 0,
              successRate: 90.0,
              avgDurationMs: null,
              durationSampleCount: 0,
              byChannel: { chatgpt: 20 },
            },
          ],
          channels: [
            {
              channelId: 'chatgpt',
              present: true,
              total: 20,
              success: 18,
              failed: 1,
              limited: 1,
              unknown: 0,
              successRate: 90.0,
              avgDurationMs: null,
              durationSampleCount: 0,
              sharePercent: 100.0,
            },
          ],
          models: [
            {
              model: 'gpt-image-2.6',
              present: true,
              isOther: false,
              total: 20,
              success: 18,
              failed: 1,
              limited: 1,
              unknown: 0,
              successRate: 90.0,
              avgDurationMs: null,
              durationSampleCount: 0,
              sharePercent: 100.0,
            },
          ],
          modelSeries: [
            {
              model: 'gpt-image-2.6',
              present: true,
              isOther: false,
              total: 20,
              points: [0, 20],
            },
          ],
        }),
    })

    expect((await screen.findAllByText('回填中 45%')).length).toBeGreaterThanOrEqual(2)
    expect(screen.getByText(/1\/2 个未覆盖时段已自动留白/)).toBeInTheDocument()
    // 队列丢弃温和提示且明确称「已记录调用」
    const queueNotice = screen.getByText(/日志记录提示/)
    expect(queueNotice).toBeInTheDocument()
    expect(queueNotice).toHaveTextContent(/12\s*条记录未能完整入库/)
    expect(queueNotice).toHaveTextContent(/含\s*3\s*条状态未确认/)
    expect(queueNotice).toHaveTextContent(/已记录调用/)
    // durationSampleCount === 0 显示 —，绝不报 0 ms
    const kpi = within(screen.getByRole('region', { name: '号池账号统计' }))
    expect(kpi.getByText('已覆盖成功 18 · 均耗 —')).toBeInTheDocument()
    expect(kpi.queryByText(/0\s*ms/)).not.toBeInTheDocument()

    // sr-only 表中未覆盖桶标注「未覆盖」且数值为破折号，不画假 0
    const charts = screen.getByRole('region', { name: '调用趋势与模型占比' })
    const srTable = within(charts).getByRole('table')
    const uncoveredRow = within(srTable)
      .getAllByRole('row')
      .find((r) => within(r).queryByText('13:00'))!
    expect(within(uncoveredRow).getByText('未覆盖')).toBeInTheDocument()

    // 切至平均耗时视图：无有效耗时样本直接显示空样本提示（EmptyState，零 border-dashed），绝不画 0ms 曲线
    await user.click(
      within(charts).getByRole('combobox', { name: '趋势分析维度' }),
    )
    await user.click(screen.getByRole('option', { name: '平均耗时' }))
    expect(
      within(charts).getByText('当前区间暂无耗时样本'),
    ).toBeInTheDocument()
    building.unmount()

    // 场景 2：lagging 追赶中 + 0 调用（成功率显示 — 而非 0.0%）
    const laggingZero = renderRealOverview({
      getOverviewStats: async () =>
        createRealStatsFixture({
          coverage: {
            status: 'lagging',
            complete: false,
            generation: 4,
            backfillDone: true,
            backfillProgressPct: 100,
            watermarkAt: '2026-03-01T15:50:00+08:00',
            coveredFrom: '2026-02-28T15:50:00+08:00',
            coveredToExclusive: '2026-03-01T15:50:00+08:00',
            logDroppedCount: 0,
            logUncertainCount: 0,
            notice: '实时调用统计正在追赶最新日志',
          },
          totals: {
            total: 0,
            success: 0,
            failed: 0,
            limited: 0,
            unknown: 0,
            successRate: null,
            avgDurationMs: null,
            durationSampleCount: 0,
            activeModelCount: 0,
            namedModelCallsTotal: 0,
            unnamedModelCallsTotal: 0,
            namedChannelCallsTotal: 0,
            unnamedChannelCallsTotal: 0,
          },
          buckets: [
            {
              start: '2026-03-01T14:50:00+08:00',
              endExclusive: '2026-03-01T15:50:00+08:00',
              label: '14:50',
              covered: true,
              total: 0,
              success: 0,
              failed: 0,
              limited: 0,
              unknown: 0,
              successRate: null,
              avgDurationMs: null,
              durationSampleCount: 0,
              byChannel: {},
            },
          ],
          channels: [],
          models: [],
          modelSeries: [],
        }),
    })

    expect((await screen.findAllByText('追赶中')).length).toBeGreaterThanOrEqual(2)
    const zeroKpi = within(screen.getByRole('region', { name: '号池账号统计' }))
    expect(zeroKpi.queryByText('0.0%')).not.toBeInTheDocument()
    expect(zeroKpi.queryByText(/NaN/)).not.toBeInTheDocument()
    const zeroCharts = screen.getByRole('region', { name: '调用趋势与模型占比' })
    await user.click(
      within(zeroCharts).getByRole('combobox', { name: '趋势分析维度' }),
    )
    await user.click(screen.getByRole('option', { name: '成功率' }))
    expect(
      within(zeroCharts).getByText('当前区间暂无调用记录'),
    ).toBeInTheDocument()
    laggingZero.unmount()

    // 场景 3：invalidated 重建中 → 不展示虚假全期 0，展示重建中状态
    renderRealOverview({
      getOverviewStats: async () =>
        createRealStatsFixture({
          coverage: {
            status: 'invalidated',
            complete: false,
            generation: 5,
            backfillDone: false,
            backfillProgressPct: null,
            watermarkAt: null,
            coveredFrom: null,
            coveredToExclusive: null,
            logDroppedCount: 0,
            logUncertainCount: 0,
            notice: '历史调用统计已失效，正在重建新代次聚合数据',
          },
          totals: {
            total: 0,
            success: 0,
            failed: 0,
            limited: 0,
            unknown: 0,
            successRate: null,
            avgDurationMs: null,
            durationSampleCount: 0,
            activeModelCount: 0,
            namedModelCallsTotal: 0,
            unnamedModelCallsTotal: 0,
            namedChannelCallsTotal: 0,
            unnamedChannelCallsTotal: 0,
          },
          buckets: [
            {
              start: '2026-03-01T15:00:00+08:00',
              endExclusive: '2026-03-01T16:00:00+08:00',
              label: '15:00',
              covered: false,
              total: 0,
              success: 0,
              failed: 0,
              limited: 0,
              unknown: 0,
              successRate: null,
              avgDurationMs: null,
              durationSampleCount: 0,
              byChannel: {},
            },
          ],
          channels: [],
          models: [],
          modelSeries: [],
        }),
    })

    expect((await screen.findAllByText('重建中')).length).toBeGreaterThanOrEqual(2)
    expect(
      screen.getByText('统计重建中，暂不展示旧值'),
    ).toBeInTheDocument()
  })

  it('局部失败隔离与防迟到覆盖：号池/目录/统计互不影响，同键保留旧值标过期，异键失败不借旧值，快速切区间丢弃迟到响应', async () => {
    const user = userEvent.setup()

    // 场景 A：pool 失败而 stats 成功
    const poolFail = renderRealOverview({
      getAccountPoolSummary: async () => {
        throw new Error('号池接口 503')
      },
    })
    expect(await screen.findByText('号池快照读取失败')).toBeInTheDocument()
    expect(screen.getByText('号池快照暂不可用')).toBeInTheDocument()
    expect(
      screen.queryByRole('region', { name: '渠道状态与近期运维' }),
    ).not.toBeInTheDocument()
    expect(
      within(screen.getByRole('region', { name: '号池账号统计' })).getByText(
        '150',
      ),
    ).toBeInTheDocument()
    poolFail.unmount()

    // 场景 B：channels 目录失败而 pool 成功 → 优雅回退
    const catalogFail = renderRealOverview({
      getChannelCatalog: async () => {
        throw new Error('目录接口超时')
      },
    })
    expect(
      await screen.findByRole('button', { name: '查看全部账号，共 10 个' }),
    ).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.getAllByText('ChatGPT 默认').length).toBeGreaterThanOrEqual(1)
    catalogFail.unmount()

    // 场景 C：同键刷新失败保留旧值并标过期；切换新区间失败绝不借用上一周期值
    let statsAttempt = 0
    const staleAndSwitch = renderRealOverview({
      todayDay: '2026-03-01',
      getOverviewStats: async (range) => {
        statsAttempt += 1
        if (statsAttempt === 1) {
          return createRealStatsFixture({ chartRange: range })
        }
        if (statsAttempt === 2) {
          throw new Error('同键刷新断连')
        }
        throw new Error('新区间统计超时')
      },
    })

    const kpi = within(
      await screen.findByRole('region', { name: '号池账号统计' }),
    )
    expect(await kpi.findByText('150')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: '刷新概览' }))
    expect(
      await screen.findByText(
        '调用统计刷新失败，当前展示为上次缓存数据（可能已过期）',
      ),
    ).toBeInTheDocument()
    expect(kpi.getByText('150')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    await user.click(screen.getByRole('button', { name: '近 7 日' }))
    await user.click(screen.getByRole('button', { name: '确认' }))

    expect(
      await screen.findByText('近 7 日调用统计读取失败'),
    ).toBeInTheDocument()
    expect(kpi.queryByText('150')).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '查看全部账号，共 10 个' }),
    ).toBeInTheDocument()
    staleAndSwitch.unmount()

    // 场景 D：快速连续切区间遇到旧请求迟到，绝不覆盖新区间数值
    const slow7d: {
      resolve: ((value: OverviewStatsSnapshot) => void) | null
    } = { resolve: null }

    renderRealOverview({
      todayDay: '2026-03-01',
      getOverviewStats: (range) => {
        if (range === '7d') {
          return new Promise<OverviewStatsSnapshot>((resolve) => {
            slow7d.resolve = resolve
          })
        }
        if (range === '30d') {
          return Promise.resolve(
            createRealStatsFixture({
              chartRange: '30d',
              chartRangeLabel: '近 30 日',
              rangeMode: 'multi_day',
              granularity: 'day',
              totals: {
                total: 999,
                success: 950,
                failed: 30,
                limited: 19,
                unknown: 0,
                successRate: 95.1,
                avgDurationMs: 1800,
                durationSampleCount: 999,
                activeModelCount: 1,
                namedModelCallsTotal: 999,
                unnamedModelCallsTotal: 0,
                namedChannelCallsTotal: 999,
                unnamedChannelCallsTotal: 0,
              },
              models: [
                {
                  model: 'igly-imagen-3',
                  present: true,
                  isOther: false,
                  total: 999,
                  success: 950,
                  failed: 30,
                  limited: 19,
                  unknown: 0,
                  successRate: 95.1,
                  avgDurationMs: 1800,
                  durationSampleCount: 999,
                  sharePercent: 100.0,
                },
              ],
            }),
          )
        }
        return Promise.resolve(createRealStatsFixture({ chartRange: range }))
      },
    })

    const raceKpi = within(
      await screen.findByRole('region', { name: '号池账号统计' }),
    )
    expect(await raceKpi.findByText('150')).toBeInTheDocument()

    // 切到慢速近 7 日：读取中绝不借用旧 150
    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    await user.click(screen.getByRole('button', { name: '近 7 日' }))
    await user.click(screen.getByRole('button', { name: '确认' }))
    expect(raceKpi.queryByText('150')).not.toBeInTheDocument()

    // 立刻切到快速近 30 日
    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    await user.click(screen.getByRole('button', { name: '近 30 日' }))
    await user.click(screen.getByRole('button', { name: '确认' }))

    expect(await raceKpi.findByText('999')).toBeInTheDocument()
    expect(
      (await screen.findAllByText('igly-imagen-3')).length,
    ).toBeGreaterThanOrEqual(1)

    // 迟到的近 7 日响应现在才返回，绝不能覆盖 999
    slow7d.resolve?.(
      createRealStatsFixture({
        chartRange: '7d',
        chartRangeLabel: '近 7 日',
        totals: {
          total: 555,
          success: 500,
          failed: 40,
          limited: 15,
          unknown: 0,
          successRate: 90.1,
          avgDurationMs: 2000,
          durationSampleCount: 555,
          activeModelCount: 1,
          namedModelCallsTotal: 555,
          unnamedModelCallsTotal: 0,
          namedChannelCallsTotal: 555,
          unnamedChannelCallsTotal: 0,
        },
      }),
    )

    await waitFor(() => {
      expect(raceKpi.getByText('999')).toBeInTheDocument()
    })
    expect(raceKpi.queryByText('555')).not.toBeInTheDocument()
  })

  it('真实模式禁用+无限混合渠道（zeroCount=0）显示破折号而非假 0，确认零额渠道（zeroCount=1）准确显示 0 张/日与「零额 1」', async () => {
    const user = userEvent.setup()
    renderRealOverview({
      getAccountPoolSummary: async () => ({
        snapshotAt: '2026-03-01 12:00:00',
        pool: { total: 7, normal: 2, limited: 1, abnormal: 0, disabled: 4 },
        channels: [
          {
            channel: 'chatgpt',
            label: 'ChatGPT',
            routesLabel: 'Web / Codex',
            counts: { total: 2, normal: 1, limited: 0, abnormal: 0, disabled: 1 },
            balance: {
              unit: 'images_per_day',
              numericTotal: 0,
              unlimitedCount: 1,
              unknownCount: 0,
              zeroCount: 0,
              formattedSummary: '0 张/日',
            },
            healthStatus: 'healthy',
          },
          {
            channel: 'vivify',
            label: 'Vivify',
            routesLabel: 'Vivify',
            counts: { total: 3, normal: 0, limited: 0, abnormal: 0, disabled: 3 },
            balance: {
              unit: 'credits',
              numericTotal: 0,
              unlimitedCount: null,
              unknownCount: 0,
              zeroCount: 0,
              formattedSummary: '0 积分',
            },
            healthStatus: 'disabled',
          },
          {
            channel: 'igly',
            label: 'igly',
            routesLabel: 'igly',
            counts: { total: 2, normal: 1, limited: 1, abnormal: 0, disabled: 0 },
            balance: {
              unit: 'credits',
              numericTotal: 0,
              unlimitedCount: null,
              unknownCount: 1,
              zeroCount: 1,
              formattedSummary: '0 积分（另含 未知 1 · 零额 1）',
            },
            healthStatus: 'degraded',
          },
        ],
      }),
    })

    const channelsSection = await screen.findByRole('region', {
      name: '渠道状态与近期运维',
    })
    const channelViewGroup = within(channelsSection).getByRole('group', {
      name: '渠道状态视图',
    })
    await user.click(within(channelViewGroup).getByRole('button', { name: '余额' }))
    const balanceTable = within(channelsSection).getByRole('table')
    const balanceRows = within(balanceTable).getAllByRole('row')

    // 禁用 1 + 无限 1，zeroCount=0 → 不得误报 0 张/日 或 零额
    const chatgptRow = balanceRows.find((r) =>
      within(r).queryByRole('rowheader', { name: 'ChatGPT 生产' }),
    )!
    expect(within(chatgptRow).queryByText('0 张/日')).not.toBeInTheDocument()
    expect(within(chatgptRow).getByText('无数值账户')).toBeInTheDocument()
    expect(within(chatgptRow).getByText('无限 1')).toBeInTheDocument()
    expect(within(chatgptRow).queryByText(/零额/)).not.toBeInTheDocument()

    // 全部禁用 → 不得报 0 积分
    const vivifyRow = balanceRows.find((r) =>
      within(r).queryByRole('rowheader', { name: 'Vivify 生产' }),
    )!
    expect(within(vivifyRow).queryByText('0 积分')).not.toBeInTheDocument()
    expect(within(vivifyRow).getByText('全部已禁用')).toBeInTheDocument()
    expect(within(vivifyRow).queryByText(/零额/)).not.toBeInTheDocument()

    // 未知 1 + 实测零 1（zeroCount=1）→ 展示 0 积分、未知 1、零额 1
    const iglyRow = balanceRows.find((r) =>
      within(r).queryByRole('rowheader', { name: 'igly 生产' }),
    )!
    expect(within(iglyRow).getByText('0 积分')).toBeInTheDocument()
    expect(within(iglyRow).getByText('未知 1')).toBeInTheDocument()
    expect(within(iglyRow).getByText('零额 1')).toBeInTheDocument()
  })

  it('向后兼容仅注入旧 getOverviewCalls 的数据源而不崩溃', async () => {
    const { getOverviewCalls } = renderRealOverview({
      todayDay: '2026-03-01',
      getOverviewStats: null,
    })

    const kpi = within(
      await screen.findByRole('region', { name: '号池账号统计' }),
    )
    expect(await kpi.findByText('120')).toBeInTheDocument()
    expect(getOverviewCalls).toHaveBeenCalledTimes(1)
  })

  it('底部右侧「近期异常与待核验」展示待核验与近期异常三栏列表、支持分段筛选与直达；零异常时展示绿灯健康提示与 3 个快捷业务入口；接口异常绝不阻塞主概览', async () => {
    const user = userEvent.setup()

    // 场景 A：有待核验任务 + 近期失败/限流调用 → 待核验置顶、支持分段筛选，点击直达对应路由
    const onNavigateA = vi.fn()
    const listImageTasksA = vi.fn(async () => ({
      items: [
        {
          taskId: 'task-pending-0001',
          createdAt: 1772348400,
          updatedAt: 1772348500,
          operation: 'generate',
          channelId: 'chatgpt',
          lineId: 'web',
          model: 'gpt-image-2.6',
          callerKind: 'api_key',
          callerLabel: 'prod-key',
          status: 'pending_verification' as const,
          requestedCount: 1,
          succeededCount: 0,
          elapsedMs: 12000,
          generationState: 'pending_verification',
          settlementState: 'pending_settlement',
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
          recoveryState: 'pending',
          recoveryReasonCode: 'upstream_timeout',
        },
      ],
      total: 1,
      page: 1,
      pageSize: 20 as const,
      asOf: '2026-03-01T08:00:00Z',
    }))
    const getMonitorRealtimeA = vi.fn(async () => ({
      updatedAt: '2026-03-01T07:15:00Z',
      fetchedAt: '2026-03-01T07:15:00Z',
      capabilities: {
        activeTracking: true,
        durationTracking: true,
        stageEvents: true,
        p95Latency: true,
        slowThresholdMs: 15000,
      },
      window: {
        completed: 5,
        completedCapacity: 1000,
        active: 0,
        activeCapacity: 200,
        activeTruncated: false,
        events: 0,
        eventsCapacity: 200,
      },
      summary: {
        active: 0,
        completed: 5,
        total: 5,
        success: 0,
        failed: 3,
        rateLimited: 2,
        unknown: 0,
        successRate: 0,
        avgDurationMs: 900,
        p95DurationMs: 1200,
        durationSampleCount: 5,
        slowCount: 0,
        verySlowCount: 0,
        byChannel: {},
        byOperation: {},
        byStatus: {},
        byEndpoint: {},
        byModel: {},
      },
      active: [],
      recent: [
        ...[1, 2, 3].map((i) => ({
          callId: `fail-${i}`,
          traceId: `trace-fail-${i}`,
          requestId: `req-fail-${i}`,
          endpoint: '/v1/images/generations',
          model: `vivify-fail-${i}`,
          channelId: 'vivify',
          status: 502,
          error: `err_${i}`,
          completedAt: `2026-03-01T07:0${i}:00Z`,
          durationMs: 1200,
        })),
        ...[1, 2].map((i) => ({
          callId: `lim-${i}`,
          traceId: `trace-lim-${i}`,
          requestId: `req-lim-${i}`,
          endpoint: '/v1/images/generations',
          model: `gpt-limit-${i}`,
          channelId: 'chatgpt',
          status: 429,
          error: 'rate_limit',
          completedAt: `2026-03-01T07:1${i}:00Z`,
          durationMs: 600,
        })),
      ],
      slow: [],
      events: [],
      total: 5,
      limit: 30,
      offset: 0,
    }))

    const viewA = renderRealOverview({
      onNavigate: onNavigateA,
      listImageTasks: listImageTasksA,
      getMonitorRealtime: getMonitorRealtimeA,
    })

    const opsList = await screen.findByRole('list', {
      name: '近期异常与待核验列表',
    })
    const opsButtons = within(opsList).getAllByRole('button')
    expect(opsButtons).toHaveLength(6)
    expect(opsButtons[0]).toHaveTextContent('待核验')
    expect(opsButtons[0]).toHaveTextContent('task-pending-0001')
    expect(opsButtons[0]).toHaveTextContent('文生图 · prod-key')
    expect(opsButtons[0]).toHaveTextContent('ChatGPT · Web')

    await user.click(opsButtons[0]!)
    expect(onNavigateA).toHaveBeenLastCalledWith('/debug')
    const j02 = consumeConsoleHandoff(['J02'], { sessionEpoch: 2 })
    expect(j02?.payload).toEqual({ flowId: 'J02', taskId: 'task-pending-0001' })

    await user.click(opsButtons[1]!)
    expect(onNavigateA).toHaveBeenLastCalledWith('/logs')
    const j01 = consumeConsoleHandoff(['J01'], { sessionEpoch: 2 })
    expect(j01?.payload).toEqual({
      flowId: 'J01',
      callId: 'lim-2',
      allowBoundedRecheck: true,
    })

    // 同时存在待核验与异常时，支持在卡头切换「仅异常」与「仅待核验」
    const opsFilterGroup = screen.getByRole('group', {
      name: '异常与待核验筛选',
    })
    await user.click(
      within(opsFilterGroup).getByRole('button', { name: '异常 5' }),
    )
    expect(within(opsList).getAllByRole('button')).toHaveLength(5)
    await user.click(
      within(opsFilterGroup).getByRole('button', { name: '待核验 1' }),
    )
    expect(within(opsList).getAllByRole('button')).toHaveLength(1)
    viewA.unmount()

    // 场景 B：0 异常且 0 待核验 → 清爽绿灯健康提示 + 底部 3 个快捷业务入口
    const onNavigateB = vi.fn()
    const viewB = renderRealOverview({
      onNavigate: onNavigateB,
      listImageTasks: vi.fn(async () => ({
        items: [],
        total: 0,
        page: 1,
        pageSize: 20 as const,
        asOf: '2026-03-01T08:00:00Z',
      })),
      getMonitorRealtime: vi.fn(async () => ({
        updatedAt: '2026-03-01T08:00:00Z',
        fetchedAt: '2026-03-01T08:00:00Z',
        capabilities: {
          activeTracking: true,
          durationTracking: true,
          stageEvents: true,
          p95Latency: true,
          slowThresholdMs: 15000,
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
        limit: 30,
        offset: 0,
      })),
    })

    expect(
      await screen.findByText('运行健康，当前无待核验任务与近期异常调用'),
    ).toBeInTheDocument()
    const opsFilterGroupB = screen.getByRole('group', {
      name: '异常与待核验筛选',
    })
    expect(
      within(opsFilterGroupB).getByRole('button', { name: '待核验 0' }),
    ).toBeInTheDocument()
    expect(
      within(opsFilterGroupB).getByRole('button', { name: '异常 0' }),
    ).toBeInTheDocument()
    await user.click(
      within(opsFilterGroupB).getByRole('button', { name: '异常 0' }),
    )
    expect(
      screen.getByText('当前实时监控窗口无异常调用'),
    ).toBeInTheDocument()
    await user.click(
      within(opsFilterGroupB).getByRole('button', { name: '全部' }),
    )
    await user.click(screen.getByRole('button', { name: '单图检测' }))
    expect(onNavigateB).toHaveBeenLastCalledWith('/debug')
    await user.click(screen.getByRole('button', { name: 'API 密钥' }))
    expect(onNavigateB).toHaveBeenLastCalledWith('/keys')
    await user.click(screen.getByRole('button', { name: '账号管理' }))
    expect(onNavigateB).toHaveBeenLastCalledWith('/accounts')
    viewB.unmount()

    // 场景 C：辅助运维接口失败绝不阻塞或影响主概览数据
    renderRealOverview({
      listImageTasks: vi.fn(async () => {
        throw new Error('tasks 503')
      }),
      getMonitorRealtime: vi.fn(async () => {
        throw new Error('monitor 503')
      }),
    })
    const kpiC = within(
      await screen.findByRole('region', { name: '号池账号统计' }),
    )
    expect(await kpiC.findByText('150')).toBeInTheDocument()
    expect(
      await screen.findByText(/异常摘要暂未获取/),
    ).toBeInTheDocument()
  })

  it('W7：概览页接入 useConsoleReturnRestore("/")，从调用日志返回后待近期异常渲染完成再恢复滚动与焦点', async () => {
    clearAllConsoleHandoffsAndReturnState()

    saveConsoleReturnSnapshot(
      '/',
      {
        scrollTop: 310,
        scrollContainerSelector: '[data-slot="app-canvas"]',
        focusTargetId: 'recent-ops-item:call:lim-return-1',
      },
      { sessionEpoch: 2 },
    )

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    const session: AuthSession = {
      phase: 'authenticated',
      authenticated: true,
      sessionEpoch: 2,
      displayName: '管理员',
      version: __APP_VERSION__,
      setup: { state: 'installed', database: null },
      bootError: null,
      uncertainReason: null,
      sessionNotice: null,
    }
    const auth: ConsoleAuthService = {
      getSession: () => session,
      subscribe: () => () => {},
      initialize: vi.fn().mockResolvedValue(session),
      recheckSetup: vi.fn().mockResolvedValue(session),
      recheckSession: vi.fn().mockResolvedValue(session),
      login: vi.fn().mockResolvedValue(session),
      logout: vi.fn().mockResolvedValue({ status: 'logged_out' as const }),
    }
    const dataSource: ConsoleDataSource = {
      mode: 'real',
      getAccountPoolSummary: async () => createRealPoolFixture(),
      getChannelCatalog: async () => createRealCatalogFixture(),
      getOverviewCalls: vi.fn(),
      getOverviewStats: async () => createRealStatsFixture(),
      listAccounts: vi.fn(),
      listImageTasks: async () => ({
        items: [],
        total: 0,
        page: 1,
        pageSize: 20 as const,
        asOf: '2026-03-01T08:00:00Z',
      }),
      getMonitorRealtime: async () => ({
        updatedAt: '2026-03-01T07:15:00Z',
        fetchedAt: '2026-03-01T07:15:00Z',
        capabilities: {
          activeTracking: true,
          durationTracking: true,
          stageEvents: true,
          p95Latency: true,
          slowThresholdMs: 15000,
        },
        window: {
          completed: 1,
          completedCapacity: 1000,
          active: 0,
          activeCapacity: 200,
          activeTruncated: false,
          events: 0,
          eventsCapacity: 200,
        },
        summary: {
          active: 0,
          completed: 1,
          total: 1,
          success: 0,
          failed: 0,
          rateLimited: 1,
          unknown: 0,
          successRate: 0,
          avgDurationMs: 600,
          p95DurationMs: 600,
          durationSampleCount: 1,
          slowCount: 0,
          verySlowCount: 0,
          byChannel: {},
          byOperation: {},
          byStatus: {},
          byEndpoint: {},
          byModel: {},
        },
        active: [],
        recent: [
          {
            callId: 'lim-return-1',
            traceId: 'trace-lim-return-1',
            requestId: 'req-lim-return-1',
            endpoint: '/v1/images/generations',
            model: 'gpt-image-2.6',
            channelId: 'chatgpt',
            status: 429,
            error: 'rate_limit',
            completedAt: '2026-03-01T07:10:00Z',
            durationMs: 600,
          },
        ],
        slow: [],
        events: [],
        total: 1,
        limit: 30,
        offset: 0,
      }),
    }

    const view = render(
      <QueryClientProvider client={queryClient}>
        <TooltipProvider delayDuration={0}>
          <ConsoleServicesProvider value={{ auth, dataSource }}>
            <div data-slot="app-canvas">
              <OverviewPage
                todayDay="2026-03-01"
                onDrilldownAccounts={vi.fn()}
                onNavigate={vi.fn()}
              />
            </div>
          </ConsoleServicesProvider>
        </TooltipProvider>
      </QueryClientProvider>,
    )

    const opsList = await screen.findByRole('list', {
      name: '近期异常与待核验列表',
    })
    const targetBtn = within(opsList).getByRole('button')

    await waitFor(() => {
      const canvas = document.querySelector<HTMLElement>(
        '[data-slot="app-canvas"]',
      )
      expect(canvas?.scrollTop).toBe(310)
      expect(document.activeElement).toBe(targetBtn)
      expect(hasPendingReturnSnapshot('/', { sessionEpoch: 2 })).toBe(false)
    })

    view.unmount()
    clearAllConsoleHandoffsAndReturnState()
  })
})

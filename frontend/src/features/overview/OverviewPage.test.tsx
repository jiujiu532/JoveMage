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
} from '@/contracts/console'
import { ConsoleServicesProvider, type ConsoleServices } from '@/contracts/context'
import { createDemoServices } from '@/demo/demoServices'
import { OverviewPage, type OverviewPageProps } from './OverviewPage'

function renderOverview(options?: {
  onDrilldownAccounts?: OverviewPageProps['onDrilldownAccounts']
  normalDelayMs?: number
  slowDelayMs?: number
  beforeRender?: (
    services: ReturnType<typeof createDemoServices>,
  ) => void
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
  const utils = render(
    <QueryClientProvider client={queryClient}>
      <ConsoleServicesProvider value={services}>
        <OverviewPage onDrilldownAccounts={onDrilldownAccounts} />
      </ConsoleServicesProvider>
    </QueryClientProvider>,
  )

  return {
    ...utils,
    queryClient,
    services,
    onDrilldownAccounts,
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
          zeroCount: null,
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
          zeroCount: null,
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
    trendUnavailableReason:
      '后端日志接口当前仅返回区间聚合与具名模型计数，分时序列将在 F2 聚合接口接入。',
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
  getOverviewCalls?: ConsoleDataSource['getOverviewCalls']
  onDrilldownAccounts?: OverviewPageProps['onDrilldownAccounts']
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
    isDemoPreview: false,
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
    options?.getAccountPoolSummary ??
      (async () => createRealPoolFixture()),
  )
  const getChannelCatalog = vi.fn(
    options?.getChannelCatalog ??
      (async () => createRealCatalogFixture()),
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
    listAccounts: vi.fn(),
  }

  const services: ConsoleServices = { auth, dataSource }
  const onDrilldownAccounts = options?.onDrilldownAccounts ?? vi.fn()

  const utils = render(
    <QueryClientProvider client={queryClient}>
      <ConsoleServicesProvider value={services}>
        <OverviewPage
          todayDay={options?.todayDay ?? '2026-03-01'}
          onDrilldownAccounts={onDrilldownAccounts}
        />
      </ConsoleServicesProvider>
    </QueryClientProvider>,
  )

  return {
    ...utils,
    queryClient,
    services,
    onDrilldownAccounts,
    getAccountPoolSummary,
    getChannelCatalog,
    getOverviewCalls,
  }
}

describe('OverviewPage（F0 演示概览页与懒加载图表）', () => {
  it('展示由统一样本计算的 24 = 19 + 2 + 1 + 2 号池统计与单位隔离的三渠道余额', async () => {
    renderOverview()

    const kpiSection = await screen.findByRole('region', {
      name: '号池账号统计',
    })

    // 校验号池快照时间与 5 项 KPI 精准口径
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

    // 校验三渠道独立单位余额与 无限 / 未知 / 零额 明确区分
    const channelsSection = screen.getByRole('region', {
      name: '渠道状态与单位余额',
    })
    for (const name of ['ChatGPT', 'Vivify', 'igly']) {
      expect(
        within(channelsSection).getAllByRole('rowheader', { name }),
      ).toHaveLength(2)
    }

    expect(
      within(channelsSection).getByText('图片额度'),
    ).toBeInTheDocument()
    expect(
      within(channelsSection).getAllByText('可用积分'),
    ).toHaveLength(2)

    expect(
      within(channelsSection).getByText('174 张/日'),
    ).toBeInTheDocument()
    expect(
      within(channelsSection).getByText('420 积分'),
    ).toBeInTheDocument()
    expect(
      within(channelsSection).getByText('2,830 积分'),
    ).toBeInTheDocument()

    // 无限 / 未知 / 零额 在对应渠道余额行中以独立语义微章清楚区分
    const balanceTables = within(channelsSection).getAllByRole('table')
    const balanceRows = within(balanceTables[1]!).getAllByRole('row')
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

    // 严禁把图片张数(174)与积分(420+2830=3250)跨单位相加成 3,424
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

    // 健康细带芯片点击同样准确下钻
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

    // 等待懒加载图表模块挂载完成
    const chartsSection = await screen.findByRole('region', {
      name: '调用趋势与模型占比',
    })

    // 号池四态在一格，其他指标响应区间变更，不在两张图重复合计。
    const kpi = within(screen.getByRole('region', { name: '号池账号统计' }))
    expect(kpi.getByText('798')).toBeInTheDocument()
    expect(kpi.getByText('94.2%')).toBeInTheDocument()
    expect(kpi.getByText('46')).toBeInTheDocument()
    expect(kpi.getByText('5')).toBeInTheDocument()
    expect(within(chartsSection).queryByText('798 次')).not.toBeInTheDocument()

    // 切换到近 7 天：总调用变为 5,233 次，号池总数保持 24 不变
    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    await user.click(screen.getByRole('button', { name: '近 7 天' }))
    await user.click(screen.getByRole('button', { name: '确认' }))

    expect(await kpi.findByText('5,233')).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '查看全部账号，共 24 个' }),
    ).toHaveTextContent('24')

    // 切换柱状图样式，确认无冗余可见 details 折叠表，仅保留 sr-only 语义数据表
    const barToggle = screen.getByRole('button', { name: '柱状图' })
    await user.click(barToggle)
    expect(barToggle).toHaveAttribute('aria-pressed', 'true')
    expect(
      screen.queryByText(/查看调用趋势数值明细/),
    ).not.toBeInTheDocument()
    expect(screen.getByText('近 7 天调用趋势数值明细')).toBeInTheDocument()
    expect(screen.getByText('gpt-image-2.6')).toBeInTheDocument()

    // 切换分渠道模式与右侧渠道占比视角
    const channelsChartToggle = screen.getByRole('button', { name: '分渠道' })
    await user.click(channelsChartToggle)
    expect(channelsChartToggle).toHaveAttribute('aria-pressed', 'true')
    const breakdownGroup = screen.getByRole('group', { name: '占比构成视角' })
    await user.click(within(breakdownGroup).getByRole('button', { name: '渠道' }))
    expect(
      screen.getByRole('heading', { name: '渠道调用占比' }),
    ).toBeInTheDocument()

    // 切回柱状图和模型视角验证
    await user.click(barToggle)
    expect(barToggle).toHaveAttribute('aria-pressed', 'true')
    await user.click(within(breakdownGroup).getByRole('button', { name: '模型' }))
    expect(screen.getByText('gpt-image-2.6')).toBeInTheDocument()

    // 切回近 24 小时
    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    await user.click(screen.getByRole('button', { name: '近 24 小时' }))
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
    expect(refresh).toHaveAttribute('aria-busy', 'false')
    expect(refresh).toHaveTextContent(/^$/)
    const success = await screen.findByRole('button', { name: '成功 752' })
    await user.click(success)
    expect(success).toHaveAttribute('aria-pressed', 'true')
    await user.click(success)
    expect(success).toHaveAttribute('aria-pressed', 'false')
    await user.click(refresh)
    expect(refresh).toHaveAttribute('aria-busy', 'true')
    await waitFor(() => expect(refresh).toHaveAttribute('aria-busy', 'false'))
  })

  it('渠道增加时仍只有两张表，联动检索与恢复均不改变账号汇总', async () => {
    const user = userEvent.setup()
    renderOverview({
      beforeRender: ({ dataSource }) => {
        const load = dataSource.getAccountPoolSummary
        vi.spyOn(dataSource, 'getAccountPoolSummary').mockImplementation(
          async (...args) => {
            const snapshot = await load(...args)
            const [first] = snapshot.channels
            if (!first) throw new Error('缺少渠道样本')
            // 仅扩展展示数据，不扩充业务渠道白名单。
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
      await screen.findByRole('region', { name: '渠道状态与单位余额' }),
    )
    const search = section.getByRole('searchbox')
    expect(section.getAllByRole('table')).toHaveLength(2)
    expect(section.getAllByRole('rowheader')).toHaveLength(26)
    await user.type(search, 'Vivify')
    expect(section.getAllByRole('rowheader')).toHaveLength(2)
    expect(
      section.getByRole('button', { name: 'Vivify · 限流 1' }),
    ).toBeEnabled()
    expect(
      screen.getByRole('button', { name: '查看全部账号，共 24 个' }),
    ).toBeEnabled()
    await user.clear(search)
    expect(section.getAllByRole('rowheader')).toHaveLength(26)
  })

  it('首次号池与调用同时读取失败时展示行内错误卡且绝不渲染假零统计，点击重试可完整恢复', async () => {
    const user = userEvent.setup()
    renderOverview({
      beforeRender: ({ dataSource }) => {
        const poolOrig = dataSource.getAccountPoolSummary
        const callsOrig = dataSource.getOverviewCalls
        vi.spyOn(dataSource, 'getAccountPoolSummary')
          .mockRejectedValueOnce(new Error('模拟号池首次失败'))
          .mockImplementation(poolOrig)
        vi.spyOn(dataSource, 'getOverviewCalls')
          .mockRejectedValueOnce(new Error('模拟调用首次失败'))
          .mockImplementation(callsOrig)
      },
    })

    const alerts = await screen.findAllByRole('alert')
    expect(alerts).toHaveLength(2)
    expect(screen.getByText('号池快照读取失败')).toBeInTheDocument()
    expect(screen.getByText('近 24 小时调用统计读取失败')).toBeInTheDocument()

    // 绝不渲染假 0 KPI 或假渠道卡片
    expect(
      screen.queryByRole('region', { name: '号池账号统计' }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('region', { name: '渠道状态与单位余额' }),
    ).not.toBeInTheDocument()
    expect(screen.queryByText('账号总数')).not.toBeInTheDocument()

    // 点击重试后恢复真实快照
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

    // 等待首次有效快照加载完成
    expect(
      await screen.findByRole('button', { name: 'Vivify · 限流 1' }),
    ).toBeInTheDocument()

    // 注入下一次刷新失败
    services.demoControls.armFailNext()
    await user.click(screen.getByRole('button', { name: '刷新概览' }))

    // 展示过期警告条的同时保留上次有效数据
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
    expect(screen.getByText('420 积分')).toBeInTheDocument()

    // 点击重试后警告条消除且快照持续有效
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

    // 刚挂载（< 150ms）不应闪烁骨架
    expect(screen.queryByTestId('overview-skeleton')).not.toBeInTheDocument()

    // 超过 150ms 后出现局部骨架
    expect(await screen.findByTestId('overview-skeleton')).toBeInTheDocument()

    // 读取完成后骨架撤除，展示真实数据
    expect(
      await screen.findByRole('button', { name: 'Vivify · 限流 1' }),
    ).toBeInTheDocument()
    expect(screen.queryByTestId('overview-skeleton')).not.toBeInTheDocument()
  })
})

describe('OverviewPage（F1 真实只读模式：拆分查询、自然日口径与失败隔离）', () => {
  it('默认选中 UTC+8 今日且无「近 24 小时」；切换日期只发 1 次 calls 请求，不重发号池与渠道目录，且分别标时并合并渠道目录元数据', async () => {
    const user = userEvent.setup()
    const {
      getAccountPoolSummary,
      getChannelCatalog,
      getOverviewCalls,
    } = renderRealOverview({ todayDay: '2026-03-01' })

    const trigger = await screen.findByRole('button', {
      name: '日期范围：2026-03-01，今日（1 天）',
    })
    expect(trigger).toHaveTextContent('2026-03-01')
    expect(trigger).toHaveTextContent('今日')

    // 分别标时：号池快照与调用统计时间独立展示
    expect(
      await screen.findByTitle('号池快照 · 2026-03-01T06:15:30Z'),
    ).toHaveTextContent('号池快照 · 14:15:30')
    expect(
      screen.getByTitle('调用统计 · 2026-03-01T06:18:45Z'),
    ).toHaveTextContent('调用统计 · 14:18:45')

    // 渠道目录元数据合并进号池展示（保留 pool 计数与余额权威口径）
    const channelsSection = screen.getByRole('region', {
      name: '渠道状态与单位余额',
    })
    expect(
      within(channelsSection).getAllByRole('rowheader', {
        name: 'ChatGPT 生产',
      }),
    ).toHaveLength(2)

    expect(getAccountPoolSummary).toHaveBeenCalledTimes(1)
    expect(getChannelCatalog).toHaveBeenCalledTimes(1)
    expect(getOverviewCalls).toHaveBeenCalledTimes(1)
    expect(getOverviewCalls).toHaveBeenLastCalledWith(
      { start: '2026-03-01', end: '2026-03-01' },
      expect.any(AbortSignal),
    )

    // 打开日期选择器：严禁出现「近 24 小时」；切换「近 7 天」仅重发 1 次 calls
    await user.click(trigger)
    const dialog = screen.getByRole('dialog', { name: '选择日期范围' })
    expect(
      within(dialog).queryByRole('button', { name: /24\s*小时/ }),
    ).not.toBeInTheDocument()

    await user.click(within(dialog).getByRole('button', { name: '近 7 天' }))
    await user.click(within(dialog).getByRole('button', { name: '确认' }))

    await waitFor(() => {
      expect(getOverviewCalls).toHaveBeenCalledTimes(2)
    })
    expect(getOverviewCalls).toHaveBeenLastCalledWith(
      { start: '2026-02-23', end: '2026-03-01' },
      expect.any(AbortSignal),
    )
    expect(getAccountPoolSummary).toHaveBeenCalledTimes(1)
    expect(getChannelCatalog).toHaveBeenCalledTimes(1)
  })

  it('真实模式 SQL 口径正确区分失败与限流、展示具名分母差异提示、无假零线/无效切换器/猜测渠道徽章及虚假零额', async () => {
    renderRealOverview({ todayDay: '2026-03-01' })

    const kpi = within(
      await screen.findByRole('region', { name: '号池账号统计' }),
    )
    expect(kpi.getByText('120')).toBeInTheDocument()
    expect(kpi.getByText('83.3%')).toBeInTheDocument()
    expect(kpi.getByText('20')).toBeInTheDocument()
    expect(kpi.getByText('失败 12 · 限流 8')).toBeInTheDocument()
    expect(kpi.getByText('2')).toBeInTheDocument()
    // 真实模式不支持模型归属渠道，活跃模型格不展示「N 渠道」徽章
    expect(kpi.queryByText(/^\d+\s*渠道$/)).not.toBeInTheDocument()

    // 8:4 分析区：左卡无切换器与假曲线，右卡无模型/渠道切换器、无猜测渠道徽章且标明具名分母差异
    const charts = await screen.findByRole('region', {
      name: '调用趋势与模型占比',
    })
    expect(
      within(charts).queryByRole('group', { name: '调用趋势图表样式' }),
    ).not.toBeInTheDocument()
    expect(
      within(charts).queryByRole('group', { name: '占比构成视角' }),
    ).not.toBeInTheDocument()
    expect(charts.querySelector('.recharts-responsive-container')).toBeNull()
    expect(
      within(charts).getByText(/后端日志接口当前仅返回区间聚合与具名模型计数/),
    ).toBeInTheDocument()
    expect(within(charts).getByText('具名样本分母 110 次')).toBeInTheDocument()
    expect(
      within(charts).getByText(/与总调用存在并发\/未具名差异，不补差/),
    ).toBeInTheDocument()

    // 模型列表不含猜出来的渠道徽章，也不渲染虚假的下钻按钮
    const modelList = within(charts).getByRole('list')
    expect(within(modelList).getByText('gpt-image-2.6')).toBeInTheDocument()
    expect(within(modelList).getByText('vivify-flux-pro')).toBeInTheDocument()
    expect(within(modelList).queryByText('ChatGPT')).not.toBeInTheDocument()
    expect(within(modelList).queryByText('Vivify')).not.toBeInTheDocument()
    expect(within(modelList).queryAllByRole('button')).toHaveLength(0)

    // 渠道余额表：numericTotal=null 显示 —，zeroCount=null 不渲染「零额」，选期调用显示 — / F2 聚合
    const details = screen.getByRole('region', { name: '渠道状态与单位余额' })
    const balanceTable = within(details).getAllByRole('table')[1]!
    const iglyRow = within(balanceTable)
      .getAllByRole('row')
      .find((r) => within(r).queryByRole('rowheader', { name: 'igly 生产' }))!
    expect(within(iglyRow).getByText('暂无数值汇总')).toBeInTheDocument()
    expect(within(balanceTable).queryByText(/零额/)).not.toBeInTheDocument()
    expect(within(balanceTable).getAllByText('F2 聚合')).toHaveLength(3)
  })

  it('区分窗口样本（window）、口径不可用（unavailable）与 0 调用（成功率显示 — 而非 0.0%）', async () => {
    // 1. window 窗口样本
    const win = renderRealOverview({
      getOverviewCalls: async () =>
        createRealCallsFixture({
          scope: 'window',
          scopeLabel: '窗口样本',
          totalCalls: 45,
          successCalls: 42,
          failedCalls: 2,
          limitedCalls: 1,
          namedModelCallsTotal: 45,
          activeModelCount: 1,
          modelShares: [{ model: 'gpt-image-2.6', calls: 45, sharePercent: 100 }],
        }),
    })
    expect(
      (await screen.findAllByText('窗口样本（非全区间）')).length,
    ).toBeGreaterThanOrEqual(2)
    const winKpi = within(
      screen.getByRole('region', { name: '号池账号统计' }),
    )
    expect(winKpi.getByText('45')).toBeInTheDocument()
    win.unmount()

    // 2. unavailable 口径不可用
    const unavail = renderRealOverview({
      getOverviewCalls: async () =>
        createRealCallsFixture({
          scope: 'unavailable',
          scopeLabel: '口径不可用',
          totalCalls: null,
          successCalls: null,
          failedCalls: null,
          limitedCalls: null,
          namedModelCallsTotal: null,
          activeModelCount: null,
          modelShares: null,
        }),
    })
    expect(
      (await screen.findAllByText('口径不可用')).length,
    ).toBeGreaterThanOrEqual(2)
    expect(
      (await screen.findAllByText('日志统计口径异常，指标暂不可用')).length,
    ).toBeGreaterThanOrEqual(2)
    unavail.unmount()

    // 3. 0 调用：成功率必为 —，绝不报 0.0% 或 NaN
    renderRealOverview({
      getOverviewCalls: async () =>
        createRealCallsFixture({
          scope: 'sql',
          totalCalls: 0,
          successCalls: 0,
          failedCalls: 0,
          limitedCalls: 0,
          namedModelCallsTotal: 0,
          activeModelCount: 0,
          modelShares: [],
        }),
    })
    const kpi = within(
      await screen.findByRole('region', { name: '号池账号统计' }),
    )
    expect(kpi.getByText('当前区间零异常')).toBeInTheDocument()
    expect(kpi.queryByText('0.0%')).not.toBeInTheDocument()
    expect(kpi.queryByText(/NaN/)).not.toBeInTheDocument()
    expect(
      await screen.findByText('当前区间暂无模型调用记录'),
    ).toBeInTheDocument()
  })

  it('空渠道与全禁用渠道绝不报告「运行健康」', async () => {
    // 空渠道场景
    const emptyPool = renderRealOverview({
      getAccountPoolSummary: async () =>
        createRealPoolFixture({
          pool: { total: 0, normal: 0, limited: 0, abnormal: 0, disabled: 0 },
          channels: [
            {
              channel: 'chatgpt',
              label: 'ChatGPT',
              routesLabel: 'Web / Codex',
              counts: { total: 0, normal: 0, limited: 0, abnormal: 0, disabled: 0 },
              balance: {
                unit: 'images_per_day',
                numericTotal: 0,
                unlimitedCount: 0,
                unknownCount: 0,
                zeroCount: null,
                formattedSummary: '0 张/日',
              },
              healthStatus: 'empty',
            },
          ],
        }),
    })
    expect(await screen.findByText('暂无活跃账号')).toBeInTheDocument()
    expect(screen.queryByText(/运行健康/)).not.toBeInTheDocument()
    expect(screen.getAllByText('无账号').length).toBeGreaterThanOrEqual(2)
    emptyPool.unmount()

    // 全禁用渠道场景
    renderRealOverview({
      getAccountPoolSummary: async () =>
        createRealPoolFixture({
          pool: { total: 3, normal: 0, limited: 0, abnormal: 0, disabled: 3 },
          channels: [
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
                zeroCount: null,
                formattedSummary: '0 积分',
              },
              healthStatus: 'disabled',
            },
          ],
        }),
    })
    expect((await screen.findAllByText('全部已禁用')).length).toBeGreaterThanOrEqual(1)
    expect(screen.queryByText(/运行健康/)).not.toBeInTheDocument()
    expect(screen.getAllByText('全部禁用').length).toBeGreaterThanOrEqual(2)
  })

  it('局部失败隔离：号池失败不影响调用、调用失败不置零号池、渠道目录失败优雅回退、同键保留标过期、异键切换失败绝不借旧区间值', async () => {
    const user = userEvent.setup()

    // 场景 A：pool 失败而 calls 成功
    const poolFail = renderRealOverview({
      getAccountPoolSummary: async () => {
        throw new Error('号池接口 503')
      },
    })
    expect(await screen.findByText('号池快照读取失败')).toBeInTheDocument()
    expect(screen.getByText('号池快照暂不可用')).toBeInTheDocument()
    expect(
      screen.queryByRole('region', { name: '渠道状态与单位余额' }),
    ).not.toBeInTheDocument()
    // 调用统计与模型分布仍正常展示
    expect(await screen.findByText('gpt-image-2.6')).toBeInTheDocument()
    expect(
      within(screen.getByRole('region', { name: '号池账号统计' })).getByText(
        '120',
      ),
    ).toBeInTheDocument()
    poolFail.unmount()

    // 场景 B：channels 目录失败而 pool 成功 → 优雅回退使用 pool.channels 默认元数据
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

    // 场景 C：calls 初始失败而 pool 成功 → 保留号池与明细，调用区清晰报错不报零
    const callsFail = renderRealOverview({
      getOverviewCalls: async () => {
        throw new Error('日志聚合超时')
      },
    })
    expect(
      await screen.findByRole('button', { name: '查看全部账号，共 10 个' }),
    ).toBeInTheDocument()
    expect(
      await screen.findByText('2026-03-01（今日）调用统计读取失败'),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('region', { name: '调用趋势与模型占比' }),
    ).not.toBeInTheDocument()
    callsFail.unmount()

    // 场景 D：同键刷新失败保留旧值并标过期；异键切换失败绝不借旧区间值
    let callsAttempt = 0
    renderRealOverview({
      todayDay: '2026-03-01',
      getOverviewCalls: async (range) => {
        callsAttempt += 1
        // 第 1 次：今日加载成功（120）
        if (callsAttempt === 1) {
          return createRealCallsFixture({ chartRange: range })
        }
        // 第 2 次：同键手动刷新失败
        if (callsAttempt === 2) {
          throw new Error('同键刷新断连')
        }
        // 第 3 次：切换到近 7 天失败（异键）
        throw new Error('新区间统计超时')
      },
    })

    const kpi = within(
      await screen.findByRole('region', { name: '号池账号统计' }),
    )
    expect(await kpi.findByText('120')).toBeInTheDocument()

    // 同键手动刷新失败 → 保留 120 并提示可能已过期
    await user.click(screen.getByRole('button', { name: '刷新概览' }))
    expect(
      await screen.findByText(
        '调用统计刷新失败，当前展示为上次缓存数据（可能已过期）',
      ),
    ).toBeInTheDocument()
    expect(kpi.getByText('120')).toBeInTheDocument()

    // 切换到新区间（近 7 天）读取失败 → 绝不借用今日的 120 或旧模型分布，号池 10 保持完好
    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    await user.click(screen.getByRole('button', { name: '近 7 天' }))
    await user.click(screen.getByRole('button', { name: '确认' }))

    expect(
      await screen.findByText('2026-02-23 – 2026-03-01调用统计读取失败'),
    ).toBeInTheDocument()
    expect(kpi.queryByText('120')).not.toBeInTheDocument()
    expect(screen.queryByText('gpt-image-2.6')).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '查看全部账号，共 10 个' }),
    ).toBeInTheDocument()
  })

  it('快速连续切换区间遇到旧请求乱序迟到时，绝不覆盖新区间统计结果', async () => {
    const user = userEvent.setup()
    const slow7d: {
      resolve: ((value: OverviewCallsSnapshot) => void) | null
    } = { resolve: null }

    renderRealOverview({
      todayDay: '2026-03-01',
      getOverviewCalls: (range) => {
        if (typeof range !== 'string' && range.start === '2026-02-23') {
          return new Promise<OverviewCallsSnapshot>((resolve) => {
            slow7d.resolve = resolve
          })
        }
        if (typeof range !== 'string' && range.start === '2026-01-31') {
          return Promise.resolve(
            createRealCallsFixture({
              chartRange: range,
              chartRangeLabel: '2026-01-31 – 2026-03-01',
              totalCalls: 999,
              successCalls: 950,
              failedCalls: 30,
              limitedCalls: 19,
              namedModelCallsTotal: 999,
              modelShares: [
                { model: 'igly-imagen-3', calls: 999, sharePercent: 100 },
              ],
            }),
          )
        }
        return Promise.resolve(createRealCallsFixture({ chartRange: range }))
      },
    })

    const kpi = within(
      await screen.findByRole('region', { name: '号池账号统计' }),
    )
    expect(await kpi.findByText('120')).toBeInTheDocument()

    // 切到慢速「近 7 天」：读取期间不得把旧区间 120 显示成近 7 天数据
    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    await user.click(screen.getByRole('button', { name: '近 7 天' }))
    await user.click(screen.getByRole('button', { name: '确认' }))
    expect(kpi.queryByText('120')).not.toBeInTheDocument()

    // 尚未返回即切到快速「近 30 天」
    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    await user.click(screen.getByRole('button', { name: '近 30 天' }))
    await user.click(screen.getByRole('button', { name: '确认' }))

    expect(await kpi.findByText('999')).toBeInTheDocument()
    expect(await screen.findByText('igly-imagen-3')).toBeInTheDocument()

    // 迟到的近 7 天响应此时才结算，绝不能覆盖当前近 30 天的 999
    slow7d.resolve?.(
      createRealCallsFixture({
        chartRange: { start: '2026-02-23', end: '2026-03-01' },
        chartRangeLabel: '2026-02-23 – 2026-03-01',
        totalCalls: 555,
        successCalls: 500,
        failedCalls: 40,
        limitedCalls: 15,
      }),
    )

    await waitFor(() => {
      expect(kpi.getByText('999')).toBeInTheDocument()
    })
    expect(kpi.queryByText('555')).not.toBeInTheDocument()
  })

  it('真实模式禁用+无限混合渠道与全禁用渠道均显示破折号而非虚假 0 张/日或 0 积分', async () => {
    renderRealOverview({
      getAccountPoolSummary: async () => ({
        snapshotAt: '2026-03-01 12:00:00',
        pool: { total: 5, normal: 1, limited: 0, abnormal: 0, disabled: 4 },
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
              zeroCount: null,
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
              zeroCount: null,
              formattedSummary: '0 积分',
            },
            healthStatus: 'disabled',
          },
        ],
      }),
      getOverviewCalls: async () => createRealCallsFixture(),
    })

    const channelsSection = await screen.findByRole('region', {
      name: '渠道状态与单位余额',
    })
    const tables = within(channelsSection).getAllByRole('table')
    const balanceRows = within(tables[1]!).getAllByRole('row')

    const chatgptRow = balanceRows.find((r) =>
      within(r).queryByRole('rowheader', { name: 'ChatGPT 生产' }),
    )!
    expect(within(chatgptRow).queryByText('0 张/日')).not.toBeInTheDocument()
    expect(within(chatgptRow).getByText('无数值账户')).toBeInTheDocument()
    expect(within(chatgptRow).getByText('无限 1')).toBeInTheDocument()

    const vivifyRow = balanceRows.find((r) =>
      within(r).queryByRole('rowheader', { name: 'Vivify 生产' }),
    )!
    expect(within(vivifyRow).queryByText('0 积分')).not.toBeInTheDocument()
    expect(within(vivifyRow).getByText('全部已禁用')).toBeInTheDocument()
  })
})

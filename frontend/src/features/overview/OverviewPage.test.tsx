import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { ConsoleServicesProvider } from '@/contracts/context'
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

describe('OverviewPage（F0 概览页与懒加载图表）', () => {
  it('展示由统一样本计算的 24 = 19 + 2 + 1 + 2 号池统计与单位隔离的三渠道余额', async () => {
    renderOverview()

    const kpiSection = await screen.findByRole('region', {
      name: '号池账号统计',
    })

    // 校验号池快照时间与 5 项 KPI 精准口径
    expect(
      screen.getByTitle('号池快照 · 2026-12-29 13:20:00'),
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
      expect(within(channelsSection).getAllByRole('rowheader', { name })).toHaveLength(2)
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
    expect(screen.getByRole('heading', { name: '渠道调用占比' })).toBeInTheDocument()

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
    renderOverview({ beforeRender: ({ dataSource }) => {
      const load = dataSource.getOverviewSnapshot
      vi.spyOn(dataSource, 'getOverviewSnapshot').mockImplementation(async (...args) => {
        const snapshot = await load(...args)
        const [first] = snapshot.channels
        if (!first) throw new Error('缺少渠道样本')
        // 仅扩展展示数据，不扩充业务渠道白名单。
        for (let i = 1; i <= 10; i++) {
          snapshot.channels.push({ ...first, channel: `test-${i}` as typeof first.channel, label: `演示渠道 ${i}` })
        }
        return snapshot
      })
    } })
    const section = within(await screen.findByRole('region', { name: '渠道状态与单位余额' }))
    const search = section.getByRole('searchbox')
    expect(section.getAllByRole('table')).toHaveLength(2)
    expect(section.getAllByRole('rowheader')).toHaveLength(26)
    await user.type(search, 'Vivify')
    expect(section.getAllByRole('rowheader')).toHaveLength(2)
    expect(section.getByRole('button', { name: 'Vivify · 限流 1' })).toBeEnabled()
    expect(screen.getByRole('button', { name: '查看全部账号，共 24 个' })).toBeEnabled()
    await user.clear(search)
    expect(section.getAllByRole('rowheader')).toHaveLength(26)
  })

  it('首次读取失败时展示行内错误卡且绝不渲染假零统计，点击重试可完整恢复', async () => {
    const user = userEvent.setup()
    renderOverview({
      beforeRender: ({ demoControls }) => {
        demoControls.armFailNext()
      },
    })

    const alertBox = await screen.findByRole('alert')
    expect(within(alertBox).getByText('概览快照读取失败')).toBeInTheDocument()
    expect(within(alertBox).getByText(/模拟读取「概览快照」失败/)).toBeInTheDocument()

    // 绝不渲染假 0 KPI 或假渠道卡片
    expect(
      screen.queryByRole('region', { name: '号池账号统计' }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('region', { name: '渠道状态与单位余额' }),
    ).not.toBeInTheDocument()
    expect(screen.queryByText('账号总数')).not.toBeInTheDocument()

    // 点击重试后恢复真实快照
    await user.click(within(alertBox).getByRole('button', { name: '重试' }))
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
        '刷新失败，当前展示为上次缓存快照（可能已过期）',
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

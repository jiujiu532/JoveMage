import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it } from 'vitest'
import {
  DEMO_ACCOUNT_DETAILS,
  computeOverviewSnapshot,
  toAccountSummaryRecord,
} from './dataset'
import { DEMO_PASSWORD, createDemoServices } from './demoServices'

describe('F0 统一模拟样本与读取契约', () => {
  it('24 条合成账号严格满足 24 = 19 + 2 + 1 + 2 与三渠道分布', () => {
    const summaries = DEMO_ACCOUNT_DETAILS.map(toAccountSummaryRecord)
    const snap24h = computeOverviewSnapshot(summaries, '24h')
    const snap7d = computeOverviewSnapshot(summaries, '7d')

    expect(snap24h.pool).toEqual({
      total: 24,
      normal: 19,
      limited: 2,
      abnormal: 1,
      disabled: 2,
    })

    // 切换图表时间窗口不改变号池实时快照
    expect(snap7d.pool).toEqual(snap24h.pool)
    expect(snap7d.totalCallsInRange).toBeGreaterThan(snap24h.totalCallsInRange)

    const byChannel = Object.fromEntries(
      snap24h.channels.map((c) => [c.channel, c]),
    )
    expect(byChannel.chatgpt?.counts).toEqual({
      total: 16,
      normal: 13,
      limited: 1,
      abnormal: 1,
      disabled: 1,
    })
    expect(byChannel.vivify?.counts).toEqual({
      total: 2,
      normal: 1,
      limited: 1,
      abnormal: 0,
      disabled: 0,
    })
    expect(byChannel.igly?.counts).toEqual({
      total: 6,
      normal: 5,
      limited: 0,
      abnormal: 0,
      disabled: 1,
    })

    // 单位隔离：ChatGPT 为张/日，Vivify 与 igly 为积分，绝不跨单位合并
    expect(byChannel.chatgpt?.balance.unit).toBe('images_per_day')
    expect(byChannel.vivify?.balance.unit).toBe('credits')
    expect(byChannel.igly?.balance.unit).toBe('credits')
    expect(byChannel.chatgpt?.balance.unlimitedCount).toBeGreaterThan(0)
    expect(byChannel.chatgpt?.balance.unknownCount).toBeGreaterThan(0)
    expect(byChannel.vivify?.balance.zeroCount).toBe(1)
  })

  it('近七日与相同自选范围共用日样本，模型、分时与账号统计一致', () => {
    const preset = computeOverviewSnapshot(DEMO_ACCOUNT_DETAILS, '7d')
    const custom = computeOverviewSnapshot(DEMO_ACCOUNT_DETAILS, { start: '2026-12-23', end: '2026-12-29' })
    expect(custom.callTrend).toEqual(preset.callTrend)
    expect(custom.modelShares).toEqual(preset.modelShares)
    expect(preset.totalCallsInRange).toBe(5233)
    expect(preset.modelShares.map((m) => m.calls)).toEqual([2746, 1044, 762, 396, 285])
    const hourly = computeOverviewSnapshot(DEMO_ACCOUNT_DETAILS, '24h')
    expect(hourly.totalCallsInRange).toBe(798)
    expect(hourly.callTrend).toHaveLength(12)
    const today = hourly.callTrend.filter((point) => point.bucket < '14:00')
    expect(preset.callTrend.at(-1)?.total).toBe(today.reduce((n, p) => n + p.total, 0))
    expect(preset.callTrend.at(-1)?.failedOrLimited).toBe(today.reduce((n, p) => n + p.failedOrLimited, 0))
    for (const { channel } of hourly.channels) {
      const accountCalls = DEMO_ACCOUNT_DETAILS.filter((a) => a.channel === channel)
        .reduce((n, a) => n + (a.recentCalls24h ?? 0), 0)
      const modelCalls = hourly.modelShares.filter((m) => m.channel === channel)
        .reduce((n, m) => n + m.calls, 0)
      const trendChannelCalls = hourly.callTrend.reduce(
        (n, p) => n + p.channels[channel],
        0,
      )
      expect(accountCalls).toBe(modelCalls)
      expect(trendChannelCalls).toBe(modelCalls)
    }
    for (const p of [...hourly.callTrend, ...preset.callTrend]) {
      expect(p.channels.chatgpt + p.channels.vivify + p.channels.igly).toBe(
        p.total,
      )
    }
    expect(hourly.modelShares.reduce((n, m) => n + m.calls, 0)).toBe(798)
  })

  it('相交区间的同日记录相同，跨月趋势与模型可加，号池、余额不变', async () => {
    const { dataSource } = createDemoServices(new QueryClient(), { initialAuthenticated: true, normalDelayMs: 0 })
    const range = { start: '2026-11-30', end: '2026-12-29' }
    const pool = await dataSource.getAccountPoolSummary()
    const month = await dataSource.getOverviewCalls(range)
    const first = computeOverviewSnapshot(DEMO_ACCOUNT_DETAILS, { ...range, end: range.start })
    const rest = computeOverviewSnapshot(DEMO_ACCOUNT_DETAILS, { ...range, start: '2026-12-01' })
    expect(pool.pool).toEqual(first.pool)
    expect(pool.channels).toEqual(first.channels)
    expect(month.callTrend).toHaveLength(30)
    expect(month.chartWindowDescription).toBe('2026-11-30 – 2026-12-29（按自然日聚合）')
    expect(month.callTrend).toEqual([...first.callTrend, ...rest.callTrend])
    expect(month.callTrend?.[0]?.bucket).toBe('11-30')
    expect(month.callTrend?.at(-1)?.bucket).toBe('12-29')
    expect(month.modelShares?.reduce((n, m) => n + m.calls, 0)).toBe(month.totalCalls)
    month.modelShares?.forEach((model, i) => {
      expect(model.calls).toBe(first.modelShares[i]!.calls + rest.modelShares[i]!.calls)
      expect(model.sharePercent).toBe(Math.round(model.calls / month.totalCalls! * 1000) / 10)
    })
  })

  it('仅提供快照日及之前共 365 天，跨年保留年份，拒绝越界、无效或反序日期', () => {
    const all = computeOverviewSnapshot([], { start: '2025-12-30', end: '2026-12-29' })
    expect(all.callTrend).toHaveLength(365)
    expect(all.callTrend[0]?.bucket).toBe('2025-12-30')
    expect(all.callTrend.at(-1)?.bucket).toBe('2026-12-29')
    for (const range of [
      { start: '2025-12-29', end: '2026-01-01' },
      { start: '2026-12-29', end: '2026-12-30' },
      { start: '2026-02-29', end: '2026-03-01' },
      { start: '2026-02-01', end: '2026-01-31' },
      { start: '2026-1-2', end: '2026-01-03' },
    ]) expect(() => computeOverviewSnapshot([], range)).toThrow(RangeError)
  })

  it('Vivify 限流下钻精确返回 筛选 1 / 渠道 2，放开状态得到 2，全清后 20+4 分页', async () => {
    const qc = new QueryClient()
    const { auth, dataSource } = createDemoServices(qc, {
      initialAuthenticated: true,
      normalDelayMs: 5,
    })

    const limitedVivify = await dataSource.listAccounts({
      channel: 'vivify',
      status: 'limited',
      group: 'all',
      search: '',
      page: 1,
      pageSize: 20,
      filterRevision: 0,
    })
    expect(limitedVivify.filteredTotal).toBe(1)
    expect(limitedVivify.channelTotal).toBe(2)
    expect(limitedVivify.items).toHaveLength(1)
    expect(limitedVivify.items[0]?.id).toBe('acc-vvfy-02')

    const allVivify = await dataSource.listAccounts({
      channel: 'vivify',
      status: 'all',
      group: 'all',
      search: '',
      page: 1,
      pageSize: 20,
      filterRevision: 0,
    })
    expect(allVivify.filteredTotal).toBe(2)
    expect(allVivify.channelTotal).toBe(2)

    const page1 = await dataSource.listAccounts({
      channel: 'all',
      status: 'all',
      group: 'all',
      search: '',
      page: 1,
      pageSize: 20,
      filterRevision: 0,
    })
    const page2 = await dataSource.listAccounts({
      channel: 'all',
      status: 'all',
      group: 'all',
      search: '',
      page: 2,
      pageSize: 20,
      filterRevision: 0,
    })
    expect(page1.items).toHaveLength(20)
    expect(page2.items).toHaveLength(4)
    expect(page2.totalPages).toBe(2)

    // 越界页回落至有效末页
    const outOfRange = await dataSource.listAccounts({
      channel: 'all',
      status: 'all',
      group: 'all',
      search: '',
      page: 99,
      pageSize: 20,
      filterRevision: 0,
    })
    expect(outOfRange.page).toBe(2)
    expect(outOfRange.items).toHaveLength(4)

    await auth.logout()
  })

  it('支持模拟登录校验、取消信号与下一次读取失败演练', async () => {
    const qc = new QueryClient()
    const { auth, dataSource, demoControls } = createDemoServices(qc, {
      initialAuthenticated: false,
      normalDelayMs: 5,
      slowDelayMs: 120,
      loginDelayMs: 5,
    })

    await expect(auth.login('wrong')).rejects.toThrow(/演示密码不正确/)
    expect(auth.getSession().authenticated).toBe(false)

    await auth.login(DEMO_PASSWORD)
    expect(auth.getSession().authenticated).toBe(true)

    // 演练单次失败与重试恢复
    demoControls.armFailNext()
    await expect(dataSource.getAccountPoolSummary()).rejects.toThrow(/模拟读取/)
    const recovered = await dataSource.getAccountPoolSummary()
    expect(recovered.pool.total).toBe(24)

    // 演练慢速读取中止
    demoControls.setMode('slow')
    const controller = new AbortController()
    const pending = dataSource.getOverviewCalls('24h', controller.signal)
    controller.abort()
    await expect(pending).rejects.toThrow()
  })
})

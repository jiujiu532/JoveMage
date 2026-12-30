import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { ChartRange, OverviewStatsRange } from '@/contracts/console'
import { computeOverviewSnapshot, DEMO_SNAPSHOT_AT } from '@/demo/dataset'
import {
  DateRangePicker,
  formatRangeLabel,
  getUtc8TodayDay,
  validateCustomDateRange,
  type DateRangePickerMode,
} from './DateRangePicker'

async function openPicker(
  value: OverviewStatsRange = '7d',
  options?: {
    mode?: DateRangePickerMode
    todayDay?: string
    supportsRolling24h?: boolean
  },
) {
  const user = userEvent.setup()
  const onChange = vi.fn<(value: OverviewStatsRange) => void>()
  const utils = render(
    <DateRangePicker
      value={value}
      onChange={onChange}
      mode={options?.mode}
      todayDay={options?.todayDay}
      supportsRolling24h={options?.supportsRolling24h}
    />,
  )
  const trigger = screen.getByRole('button', { name: /^日期范围/ })
  await user.click(trigger)
  const panel = within(screen.getByRole('dialog', { name: '选择日期范围' }))
  const button = (name: string) => panel.getByRole('button', { name })
  return { ...utils, user, trigger, panel, button, onChange }
}

describe('概览日期范围（F0 演示模式回归）', () => {
  it.each([
    ['近 7 天', '7d', 7],
    ['近 30 天', { start: '2026-11-30', end: '2026-12-29' }, 30],
    ['近 90 天', { start: '2026-10-01', end: '2026-12-29' }, 90],
    ['本月', { start: '2026-12-01', end: '2026-12-29' }, 29],
    ['近 24 小时', '24h', 12],
  ] as const)(
    '预设 %s 以快照日为准，确认前不改变图表',
    async (label, expected, buckets) => {
      const { user, trigger, button, onChange } = await openPicker('24h')
      expect(trigger).toHaveTextContent(DEMO_SNAPSHOT_AT.slice(0, 10))
      await user.click(button(label))
      expect(onChange).not.toHaveBeenCalled()
      await user.click(button('确认'))
      expect(onChange).toHaveBeenCalledExactlyOnceWith(expected)
      const snapshot = computeOverviewSnapshot([], expected as ChartRange)
      expect(snapshot.chartRangeLabel).toBe(formatRangeLabel(expected))
      expect(snapshot.callTrend).toHaveLength(buckets)
    },
  )

  it('通过年月快选逆向跨月选择，汇总和高亮按两端都包含计算', async () => {
    const { user, panel, button, onChange } = await openPicker()
    expect(button('2026-12-30')).toBeDisabled()
    expect(button('下个月')).toBeDisabled()
    await user.click(button('2026-12-02'))
    await user.click(button('12 月'))
    await user.click(button('11 月'))
    await user.click(button('2026-11-29'))
    expect(button('2026-11-30')).toHaveAttribute('aria-pressed', 'true')
    expect(button('2026-11-28')).toHaveAttribute('aria-pressed', 'false')
    expect(panel.getByText('共 4 天')).toBeInTheDocument()
    await user.click(button('确认'))
    expect(onChange).toHaveBeenCalledWith({
      start: '2026-11-29',
      end: '2026-12-02',
    })
  })

  it('年快选停在最早可用月份，可确认单日', async () => {
    const { user, button, panel, onChange } = await openPicker()
    await user.click(button('2026 年'))
    await user.click(button('2025'))
    expect(button('上个月')).toBeDisabled()
    expect(button('2025-12-29')).toBeDisabled()
    await user.click(button('2025-12-30'))
    expect(panel.getByText('共 1 天')).toBeInTheDocument()
    await user.click(button('确认'))
    expect(onChange).toHaveBeenCalledWith({
      start: '2025-12-30',
      end: '2025-12-30',
    })
  })

  it('方向键跨月保留焦点，Esc 与取消都丢弃草稿并回焦', async () => {
    const { user, button, trigger, onChange } = await openPicker()
    button('2026-12-29').focus()
    await user.keyboard('{Home}{Enter}{ArrowLeft}{Enter}')
    expect(button('2026-11-30')).toHaveFocus()
    expect(screen.getByText('共 2 天')).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await waitFor(() => expect(trigger).toHaveFocus())
    await user.keyboard('{Enter}')
    expect(screen.getByText('共 7 天')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '取消' }))
    await waitFor(() => expect(trigger).toHaveFocus())
    expect(onChange).not.toHaveBeenCalled()
  })
})

describe('真实模式完整预设与 UTC+8 范围校验（F2）', () => {
  it('按固定 UTC+8 偏移计算跨日、跨月、跨年与闰年当日日期', () => {
    expect(getUtc8TodayDay(Date.parse('2026-02-28T15:59:59Z'))).toBe(
      '2026-02-28',
    )
    expect(getUtc8TodayDay(Date.parse('2026-02-28T16:00:00Z'))).toBe(
      '2026-03-01',
    )
    expect(getUtc8TodayDay(Date.parse('2025-12-31T16:00:00Z'))).toBe(
      '2026-01-01',
    )
    expect(getUtc8TodayDay(Date.parse('2024-02-28T16:00:00Z'))).toBe(
      '2024-02-29',
    )
  })

  it('validateCustomDateRange 严格拦截反序、未来日期、非法日期与超过 365 天，并放行恰好 365 天', () => {
    expect(validateCustomDateRange('2025-03-02', '2026-03-01', '2026-03-01')).toEqual({
      ok: true,
      days: 365,
    })
    expect(validateCustomDateRange('2025-03-01', '2026-03-01', '2026-03-01')).toMatchObject({
      ok: false,
      code: 'exceeds_max_days',
    })
    expect(validateCustomDateRange('2026-03-01', '2026-02-28', '2026-03-01')).toMatchObject({
      ok: false,
      code: 'reverse_order',
    })
    expect(validateCustomDateRange('2026-03-01', '2026-03-02', '2026-03-01')).toMatchObject({
      ok: false,
      code: 'future_date',
    })
    expect(validateCustomDateRange('2026-02-30', '2026-03-01', '2026-03-01')).toMatchObject({
      ok: false,
      code: 'invalid_format',
    })
  })

  it.each([
    ['滚动 24 小时', '24h'],
    ['今日', 'today'],
    ['近 7 日', '7d'],
    ['近 30 日', '30d'],
    ['近 90 日', '90d'],
    ['本月', 'this_month'],
  ] as const)(
    '真实模式完整支持预设「%s」且确认前不改变已生效范围，绝不出现「近 24 小时」',
    async (label, expected) => {
      const { user, panel, button, onChange } = await openPicker(
        { start: '2026-02-25', end: '2026-02-28' },
        { mode: 'real', todayDay: '2026-03-01' },
      )
      expect(
        panel.queryByRole('button', { name: '近 24 小时' }),
      ).not.toBeInTheDocument()
      await user.click(button(label))
      expect(onChange).not.toHaveBeenCalled()
      await user.click(button('确认'))
      expect(onChange).toHaveBeenCalledExactlyOnceWith(expected)
    },
  )

  it('真实模式触发按钮清晰区分滚动 24 小时、今日、近 N 日、历史单日与自选多日', () => {
    const { rerender } = render(
      <DateRangePicker
        mode="real"
        todayDay="2026-03-01"
        value="24h"
        onChange={vi.fn()}
      />,
    )
    const rollingTrigger = screen.getByRole('button', {
      name: '日期范围：滚动 24 小时（UTC+8）',
    })
    expect(rollingTrigger).toHaveTextContent('滚动 24 小时')
    expect(rollingTrigger).not.toHaveTextContent('近 24 小时')

    rerender(
      <DateRangePicker
        mode="real"
        todayDay="2026-03-01"
        value="today"
        onChange={vi.fn()}
      />,
    )
    const todayTrigger = screen.getByRole('button', {
      name: '日期范围：2026-03-01，今日（1 天）',
    })
    expect(todayTrigger).toHaveTextContent('2026-03-01')
    expect(todayTrigger).toHaveTextContent('今日')
    expect(todayTrigger).not.toHaveTextContent(/滚动\s*24/)

    rerender(
      <DateRangePicker
        mode="real"
        todayDay="2026-03-01"
        value="7d"
        onChange={vi.fn()}
      />,
    )
    const sevenDayTrigger = screen.getByRole('button', {
      name: '日期范围：2026-02-23 – 2026-03-01，近 7 日（7 天）',
    })
    expect(sevenDayTrigger).toHaveTextContent('2026-02-23 – 2026-03-01')
    expect(sevenDayTrigger).toHaveTextContent('近 7 日')

    rerender(
      <DateRangePicker
        mode="real"
        todayDay="2026-03-01"
        value={{ start: '2026-02-27', end: '2026-02-27' }}
        onChange={vi.fn()}
      />,
    )
    expect(
      screen.getByRole('button', { name: '日期范围：2026-02-27，1 天' }),
    ).toHaveTextContent('2026-02-27')

    expect(
      formatRangeLabel('24h', { mode: 'real', todayDay: '2026-03-01' }),
    ).toBe('滚动 24 小时')
    expect(
      formatRangeLabel('24h', {
        mode: 'real',
        todayDay: '2026-03-01',
        supportsRolling24h: false,
      }),
    ).toBe('2026-03-01（今日）')
  })

  it('自选输入框实时拦截未来日期、反序与超 365 天，取消不改变已生效范围，合法 365 天可确认提交', async () => {
    const { user, panel, button, onChange } = await openPicker('7d', {
      mode: 'real',
      todayDay: '2026-03-01',
    })

    const startInput = panel.getByLabelText('开始日期')
    const endInput = panel.getByLabelText('结束日期')
    const confirmBtn = button('确认')

    // 1. 未来日期 → 禁用确认并提示错误
    await user.clear(endInput)
    await user.type(endInput, '2026-03-02')
    expect(panel.getByRole('alert')).toHaveTextContent(
      '查询日期不能晚于今日（UTC+8）',
    )
    expect(confirmBtn).toBeDisabled()

    // 2. 反序日期 → 禁用确认并提示错误
    await user.clear(startInput)
    await user.type(startInput, '2026-03-01')
    await user.clear(endInput)
    await user.type(endInput, '2026-02-20')
    expect(panel.getByRole('alert')).toHaveTextContent(
      '开始日期不能晚于结束日期',
    )
    expect(confirmBtn).toBeDisabled()

    // 3. 超过 365 天（366 天）→ 禁用确认并提示错误
    await user.clear(startInput)
    await user.type(startInput, '2025-03-01')
    await user.clear(endInput)
    await user.type(endInput, '2026-03-01')
    expect(panel.getByRole('alert')).toHaveTextContent(
      '自定义日期跨度不能超过 365 个自然日',
    )
    expect(confirmBtn).toBeDisabled()

    // 取消后不改变已生效范围
    await user.click(button('取消'))
    expect(onChange).not.toHaveBeenCalled()

    // 重新打开输入恰好 365 天并确认
    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    const dialog2 = within(
      screen.getByRole('dialog', { name: '选择日期范围' }),
    )
    const s2 = dialog2.getByLabelText('开始日期')
    const e2 = dialog2.getByLabelText('结束日期')
    await user.clear(s2)
    await user.type(s2, '2025-03-02')
    await user.clear(e2)
    await user.type(e2, '2026-03-01')
    expect(dialog2.queryByRole('alert')).not.toBeInTheDocument()
    expect(dialog2.getByText('共 365 天')).toBeInTheDocument()
    const c2 = dialog2.getByRole('button', { name: '确认' })
    expect(c2).toBeEnabled()
    await user.click(c2)
    expect(onChange).toHaveBeenCalledExactlyOnceWith({
      start: '2025-03-02',
      end: '2026-03-01',
    })
  })

  it('真实模式跨月日历自选、禁用未来日与闰年年视图无重复键', async () => {
    const { user, panel, button, onChange, unmount } = await openPicker(
      'today',
      { mode: 'real', todayDay: '2026-03-01' },
    )
    expect(button('2026-03-02')).toBeDisabled()
    await user.click(button('2026-03-01'))
    await user.click(button('上个月'))
    await user.click(button('2026-02-28'))
    expect(panel.getByText('共 2 天')).toBeInTheDocument()
    await user.click(button('确认'))
    expect(onChange).toHaveBeenCalledWith({
      start: '2026-02-28',
      end: '2026-03-01',
    })
    unmount()

    const leap = await openPicker('today', {
      mode: 'real',
      todayDay: '2024-12-31',
    })
    await leap.user.click(leap.button('2024 年'))
    expect(leap.panel.getAllByRole('button', { name: '2024' })).toHaveLength(1)
  })
})

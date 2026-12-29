import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { ChartRange } from '@/contracts/console'
import { computeOverviewSnapshot, DEMO_SNAPSHOT_AT } from '@/demo/dataset'
import {
  DateRangePicker,
  formatRangeLabel,
  getUtc8TodayDay,
  type DateRangePickerMode,
} from './DateRangePicker'

async function openPicker(
  value: ChartRange = '7d',
  options?: { mode?: DateRangePickerMode; todayDay?: string },
) {
  const user = userEvent.setup()
  const onChange = vi.fn<(value: ChartRange) => void>()
  const utils = render(
    <DateRangePicker
      value={value}
      onChange={onChange}
      mode={options?.mode}
      todayDay={options?.todayDay}
    />,
  )
  const trigger = screen.getByRole('button', { name: /^日期范围/ })
  await user.click(trigger)
  const panel = within(screen.getByRole('dialog', { name: '选择日期范围' }))
  const button = (name: string) => panel.getByRole('button', { name })
  return { ...utils, user, trigger, panel, button, onChange }
}

describe('概览日期范围', () => {
  it.each([
    ['近 7 天', '7d', 7],
    ['近 30 天', { start: '2026-11-30', end: '2026-12-29' }, 30],
    ['近 90 天', { start: '2026-10-01', end: '2026-12-29' }, 90],
    ['本月', { start: '2026-12-01', end: '2026-12-29' }, 29],
    ['近 24 小时', '24h', 12],
  ] as const)('预设 %s 以快照日为准，确认前不改变图表', async (label, expected, buckets) => {
    const { user, trigger, button, onChange } = await openPicker('24h')
    expect(trigger).toHaveTextContent(DEMO_SNAPSHOT_AT.slice(0, 10))
    await user.click(button(label))
    expect(onChange).not.toHaveBeenCalled()
    await user.click(button('确认'))
    expect(onChange).toHaveBeenCalledExactlyOnceWith(expected)
    const snapshot = computeOverviewSnapshot([], expected)
    expect(snapshot.chartRangeLabel).toBe(formatRangeLabel(expected))
    expect(snapshot.callTrend).toHaveLength(buckets)
  })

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
    expect(onChange).toHaveBeenCalledWith({ start: '2026-11-29', end: '2026-12-02' })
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
    expect(onChange).toHaveBeenCalledWith({ start: '2025-12-30', end: '2025-12-30' })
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

describe('真实模式自然日范围（UTC+8）', () => {
  it('按固定 UTC+8 偏移计算跨日、跨月与跨年当日日期', () => {
    expect(getUtc8TodayDay(Date.parse('2026-02-28T15:59:59Z'))).toBe('2026-02-28')
    expect(getUtc8TodayDay(Date.parse('2026-02-28T16:00:00Z'))).toBe('2026-03-01')
    expect(getUtc8TodayDay(Date.parse('2025-12-31T16:00:00Z'))).toBe('2026-01-01')
    expect(getUtc8TodayDay(Date.parse('2024-02-28T16:00:00Z'))).toBe('2024-02-29')
  })

  it.each([
    ['今日', { start: '2026-03-01', end: '2026-03-01' }],
    ['近 7 天', { start: '2026-02-23', end: '2026-03-01' }],
    ['近 30 天', { start: '2026-01-31', end: '2026-03-01' }],
    ['近 90 天', { start: '2025-12-02', end: '2026-03-01' }],
    ['本月', { start: '2026-03-01', end: '2026-03-01' }],
  ] as const)(
    '真实模式跨月边界预设 %s 两端包含且绝不展示「近 24 小时」',
    async (label, expected) => {
      const { user, panel, button, onChange } = await openPicker(
        { start: '2026-02-25', end: '2026-02-28' },
        { mode: 'real', todayDay: '2026-03-01' },
      )
      expect(
        panel.queryByRole('button', { name: /24\s*小时/ }),
      ).not.toBeInTheDocument()
      await user.click(button(label))
      expect(onChange).not.toHaveBeenCalled()
      await user.click(button('确认'))
      expect(onChange).toHaveBeenCalledExactlyOnceWith(expected)
    },
  )

  it('真实模式触发按钮清晰展示单日今日、历史单日与多日范围，绝不称作近 24 小时', () => {
    const { rerender } = render(
      <DateRangePicker
        mode="real"
        todayDay="2026-03-01"
        value={{ start: '2026-03-01', end: '2026-03-01' }}
        onChange={vi.fn()}
      />,
    )
    const todayTrigger = screen.getByRole('button', {
      name: '日期范围：2026-03-01，今日（1 天）',
    })
    expect(todayTrigger).toHaveTextContent('2026-03-01')
    expect(todayTrigger).toHaveTextContent('今日')
    expect(todayTrigger).not.toHaveTextContent(/24\s*小时/)

    rerender(
      <DateRangePicker
        mode="real"
        todayDay="2026-03-01"
        value={{ start: '2026-02-27', end: '2026-02-27' }}
        onChange={vi.fn()}
      />,
    )
    const singleDayTrigger = screen.getByRole('button', {
      name: '日期范围：2026-02-27，1 天',
    })
    expect(singleDayTrigger).toHaveTextContent('2026-02-27')
    expect(singleDayTrigger).toHaveTextContent('1 天')

    rerender(
      <DateRangePicker
        mode="real"
        todayDay="2026-03-01"
        value={{ start: '2026-02-23', end: '2026-03-01' }}
        onChange={vi.fn()}
      />,
    )
    const multiDayTrigger = screen.getByRole('button', {
      name: '日期范围：2026-02-23 – 2026-03-01，7 天',
    })
    expect(multiDayTrigger).toHaveTextContent('2026-02-23 – 2026-03-01')
    expect(multiDayTrigger).toHaveTextContent('7 天')

    // 即使防御性收到 '24h'，真实模式也按今日单日展示，绝不标称「近 24 小时」
    expect(
      formatRangeLabel('24h', { mode: 'real', todayDay: '2026-03-01' }),
    ).toBe('2026-03-01（今日）')
  })

  it('真实模式跨月自选与闰年 12-31 年视图边界正常', async () => {
    const { user, panel, button, onChange, unmount } = await openPicker(
      { start: '2026-03-01', end: '2026-03-01' },
      { mode: 'real', todayDay: '2026-03-01' },
    )
    expect(button('2026-03-02')).toBeDisabled()
    await user.click(button('2026-03-01'))
    await user.click(button('上个月'))
    await user.click(button('2026-02-28'))
    expect(panel.getByText('共 2 天')).toBeInTheDocument()
    await user.click(button('确认'))
    expect(onChange).toHaveBeenCalledWith({ start: '2026-02-28', end: '2026-03-01' })
    unmount()

    // 闰年 2024-12-31 往前 364 天仍落在 2024-01-02，年选择网格不重复键
    const leap = await openPicker(
      { start: '2024-12-31', end: '2024-12-31' },
      { mode: 'real', todayDay: '2024-12-31' },
    )
    await leap.user.click(leap.button('2024 年'))
    expect(leap.panel.getAllByRole('button', { name: '2024' })).toHaveLength(1)
  })
})

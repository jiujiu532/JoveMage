import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { ChartRange } from '@/contracts/console'
import { computeOverviewSnapshot, DEMO_SNAPSHOT_AT } from '@/demo/dataset'
import { DateRangePicker, formatRangeLabel } from './DateRangePicker'

async function openPicker(value: ChartRange = '7d') {
  const user = userEvent.setup()
  const onChange = vi.fn<(value: ChartRange) => void>()
  render(<DateRangePicker value={value} onChange={onChange} />)
  const trigger = screen.getByRole('button', { name: /^日期范围/ })
  await user.click(trigger)
  const panel = within(screen.getByRole('dialog', { name: '选择日期范围' }))
  const button = (name: string) => panel.getByRole('button', { name })
  return { user, trigger, panel, button, onChange }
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

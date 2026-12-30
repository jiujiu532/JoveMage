import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import {
  CalendarDateRangePicker,
  type CalendarDateRangeValue,
} from './CalendarDateRangePicker'

async function openPicker(props?: {
  startDate?: string
  endDate?: string
  todayDay?: string
  placeholder?: string
  ariaLabel?: string
  disabled?: boolean
}) {
  const user = userEvent.setup()
  const onChange = vi.fn<(next: CalendarDateRangeValue) => void>()
  const utils = render(
    <CalendarDateRangePicker
      startDate={props?.startDate ?? ''}
      endDate={props?.endDate ?? ''}
      onChange={onChange}
      todayDay={props?.todayDay ?? '2026-03-04'}
      placeholder={props?.placeholder}
      ariaLabel={props?.ariaLabel}
      disabled={props?.disabled}
    />,
  )
  const trigger = screen.getByRole('button', {
    name: new RegExp(`^${props?.ariaLabel ?? '日期范围'}`),
  })
  await user.click(trigger)
  const dialog = screen.getByRole('dialog', {
    name: `选择${props?.ariaLabel ?? '日期范围'}`,
  })
  const panel = within(dialog)
  return { ...utils, user, trigger, dialog, panel, onChange }
}

describe('CalendarDateRangePicker（DawmUI v4.4 可选自然日范围选择器）', () => {
  it('正确展示空态、单日、双侧区间、仅起始与仅截止触发文案，且全程零原生 date input', async () => {
    const onChange = vi.fn()
    const { container, rerender } = render(
      <CalendarDateRangePicker
        startDate=""
        endDate=""
        onChange={onChange}
        todayDay="2026-03-04"
      />,
    )
    expect(container.querySelectorAll('input[type="date"]')).toHaveLength(0)
    expect(screen.getByRole('button', { name: '日期范围：全部时间' })).toHaveTextContent(
      '全部时间',
    )

    rerender(
      <CalendarDateRangePicker
        startDate="2026-03-04"
        endDate="2026-03-04"
        onChange={onChange}
        todayDay="2026-03-04"
      />,
    )
    expect(
      screen.getByRole('button', { name: '日期范围：2026-03-04' }),
    ).toHaveTextContent('2026-03-04')

    rerender(
      <CalendarDateRangePicker
        startDate="2026-03-01"
        endDate="2026-03-04"
        onChange={onChange}
        todayDay="2026-03-04"
      />,
    )
    expect(
      screen.getByRole('button', { name: '日期范围：2026-03-01 ~ 2026-03-04' }),
    ).toHaveTextContent('2026-03-01 ~ 2026-03-04')

    rerender(
      <CalendarDateRangePicker
        startDate="2026-03-01"
        endDate=""
        onChange={onChange}
        todayDay="2026-03-04"
      />,
    )
    expect(
      screen.getByRole('button', { name: '日期范围：2026-03-01 起' }),
    ).toHaveTextContent('2026-03-01 起')

    rerender(
      <CalendarDateRangePicker
        startDate=""
        endDate="2026-03-10"
        onChange={onChange}
        todayDay="2026-03-04"
      />,
    )
    expect(
      screen.getByRole('button', { name: '日期范围：截至 2026-03-10' }),
    ).toHaveTextContent('截至 2026-03-10')

    // 展开面板后整页 DOM 与 Portal 内均无任何 <input type="date">
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    expect(container.querySelectorAll('input[type="date"]')).toHaveLength(0)
    expect(document.querySelectorAll('input[type="date"]')).toHaveLength(0)
  })

  it.each([
    ['今天', { startDate: '2026-03-04', endDate: '2026-03-04' }],
    ['近 7 天', { startDate: '2026-02-26', endDate: '2026-03-04' }],
    ['本周', { startDate: '2026-03-02', endDate: '2026-03-04' }],
    ['近 30 天', { startDate: '2026-02-03', endDate: '2026-03-04' }],
    ['本月', { startDate: '2026-03-01', endDate: '2026-03-04' }],
  ] as const)(
    '点击预设「%s」在确认前不触发 onChange，点击确认后提交准确 UTC+8 区间',
    async (label, expected) => {
      const { user, panel, onChange } = await openPicker({
        startDate: '',
        endDate: '',
        todayDay: '2026-03-04',
      })
      await user.click(panel.getByRole('button', { name: label }))
      expect(onChange).not.toHaveBeenCalled()
      await user.click(panel.getByRole('button', { name: '确认' }))
      expect(onChange).toHaveBeenCalledExactlyOnceWith(expected)
      expect(
        screen.queryByRole('dialog', { name: '选择日期范围' }),
      ).not.toBeInTheDocument()
    },
  )

  it('周日跨月时「本周」预设回溯至该周周一（UTC+8）', async () => {
    const { user, panel, onChange } = await openPicker({
      startDate: '',
      endDate: '',
      todayDay: '2026-03-01', // 周日
    })
    await user.click(panel.getByRole('button', { name: '本周' }))
    expect(onChange).not.toHaveBeenCalled()
    await user.click(panel.getByRole('button', { name: '确认' }))
    expect(onChange).toHaveBeenCalledExactlyOnceWith({
      startDate: '2026-02-23',
      endDate: '2026-03-01',
    })
  })

  it('Esc 与「取消」均丢弃面板草稿且不触发 onChange，未变更时点「确认」也不重复触发', async () => {
    const { user, trigger, panel, onChange } = await openPicker({
      startDate: '2026-03-01',
      endDate: '2026-03-03',
      todayDay: '2026-03-04',
    })

    // 选预设后按 Esc 丢弃
    await user.click(panel.getByRole('button', { name: '近 30 天' }))
    await user.keyboard('{Escape}')
    await waitFor(() =>
      expect(
        screen.queryByRole('dialog', { name: '选择日期范围' }),
      ).not.toBeInTheDocument(),
    )
    await waitFor(() => expect(trigger).toHaveFocus())
    expect(onChange).not.toHaveBeenCalled()

    // 重新打开应仍保留原草稿，修改后点取消同样丢弃
    await user.click(trigger)
    const panel2 = within(screen.getByRole('dialog', { name: '选择日期范围' }))
    expect(panel2.getByLabelText('开始日期')).toHaveValue('2026-03-01')
    expect(panel2.getByLabelText('结束日期')).toHaveValue('2026-03-03')
    await user.click(panel2.getByRole('button', { name: '今天' }))
    await user.click(panel2.getByRole('button', { name: '取消' }))
    await waitFor(() =>
      expect(
        screen.queryByRole('dialog', { name: '选择日期范围' }),
      ).not.toBeInTheDocument(),
    )
    expect(onChange).not.toHaveBeenCalled()

    // 重新打开后未作修改直接点确认，关闭面板且不触发 onChange
    await user.click(trigger)
    const panel3 = within(screen.getByRole('dialog', { name: '选择日期范围' }))
    await user.click(panel3.getByRole('button', { name: '确认' }))
    expect(onChange).not.toHaveBeenCalled()
  })

  it('日历网格两步选区自动翻转逆序，支持方向键跨月移动并保留焦点', async () => {
    const { user, panel, onChange } = await openPicker({
      startDate: '',
      endDate: '',
      todayDay: '2026-03-04',
    })

    // 先点 2026-03-10，再点更早的 2026-03-02 自动排为 03-02 ~ 03-10
    await user.click(panel.getByRole('button', { name: '2026-03-10' }))
    expect(panel.getByText('请选择另一日期，或确认单日')).toBeInTheDocument()
    await user.click(panel.getByRole('button', { name: '2026-03-02' }))
    expect(panel.getByText('共 9 天')).toBeInTheDocument()
    expect(onChange).not.toHaveBeenCalled()

    // 测试键盘 Home + ArrowLeft 跨回 2 月末并保持焦点
    panel.getByRole('button', { name: '2026-03-02' }).focus()
    await user.keyboard('{Home}{ArrowLeft}')
    expect(panel.getByRole('button', { name: '2026-02-28' })).toHaveFocus()

    await user.click(panel.getByRole('button', { name: '确认' }))
    expect(onChange).toHaveBeenCalledExactlyOnceWith({
      startDate: '2026-03-02',
      endDate: '2026-03-10',
    })
  })

  it('非法公历日期与反序区间展示行内错误并禁用确认；合法超 365 天历史区间与单侧日期均可提交', async () => {
    const { user, trigger, panel, onChange } = await openPicker({
      startDate: '',
      endDate: '',
      todayDay: '2026-03-04',
    })

    const startInput = panel.getByLabelText('开始日期')
    const endInput = panel.getByLabelText('结束日期')
    const confirmBtn = panel.getByRole('button', { name: '确认' })

    // 1. 非法公历日期（2026-02-30）
    await user.type(startInput, '2026-02-30')
    expect(panel.getByRole('alert')).toHaveTextContent('开始日期')
    expect(confirmBtn).toBeDisabled()

    // 2. 反序日期
    await user.clear(startInput)
    await user.type(startInput, '2026-03-12')
    await user.type(endInput, '2026-03-01')
    expect(panel.getByRole('alert')).toHaveTextContent(
      '开始日期不能晚于结束日期',
    )
    expect(confirmBtn).toBeDisabled()

    // 3. 历史跨度超 365 天（不设 365 天上限）
    await user.clear(startInput)
    await user.type(startInput, '2024-01-01')
    await user.clear(endInput)
    await user.type(endInput, '2026-03-04')
    expect(panel.queryByRole('alert')).not.toBeInTheDocument()
    expect(confirmBtn).toBeEnabled()
    await user.click(confirmBtn)
    expect(onChange).toHaveBeenLastCalledWith({
      startDate: '2024-01-01',
      endDate: '2026-03-04',
    })

    // 4. 单侧起始日期（仅 startDate）
    await user.click(trigger)
    const panel2 = within(screen.getByRole('dialog', { name: '选择日期范围' }))
    await user.type(panel2.getByLabelText('开始日期'), '2026-02-15')
    expect(panel2.queryByRole('alert')).not.toBeInTheDocument()
    expect(panel2.getByText('单侧起始')).toBeInTheDocument()
    await user.click(panel2.getByRole('button', { name: '确认' }))
    expect(onChange).toHaveBeenLastCalledWith({
      startDate: '2026-02-15',
      endDate: '',
    })

    // 5. 单侧截止日期（仅 endDate）
    await user.click(trigger)
    const panel3 = within(screen.getByRole('dialog', { name: '选择日期范围' }))
    await user.type(panel3.getByLabelText('结束日期'), '2026-02-20')
    expect(panel3.queryByRole('alert')).not.toBeInTheDocument()
    expect(panel3.getByText('单侧截止')).toBeInTheDocument()
    await user.click(panel3.getByRole('button', { name: '确认' }))
    expect(onChange).toHaveBeenLastCalledWith({
      startDate: '',
      endDate: '2026-02-20',
    })
  })

  it('点击「清空」仅清空草稿，再点「确认」提交空区间；点击「全部时间」预设同样清空', async () => {
    const { user, trigger, panel, onChange } = await openPicker({
      startDate: '2026-03-01',
      endDate: '2026-03-04',
      todayDay: '2026-03-04',
    })

    await user.click(panel.getByRole('button', { name: '清空' }))
    expect(panel.getByLabelText('开始日期')).toHaveValue('')
    expect(panel.getByLabelText('结束日期')).toHaveValue('')
    expect(onChange).not.toHaveBeenCalled()

    await user.click(panel.getByRole('button', { name: '确认' }))
    expect(onChange).toHaveBeenCalledExactlyOnceWith({
      startDate: '',
      endDate: '',
    })

    // 通过「全部时间」预设清空
    onChange.mockClear()
    await user.click(trigger)
    const panel2 = within(screen.getByRole('dialog', { name: '选择日期范围' }))
    await user.click(panel2.getByRole('button', { name: '全部时间' }))
    expect(onChange).not.toHaveBeenCalled()
    await user.click(panel2.getByRole('button', { name: '确认' }))
    expect(onChange).toHaveBeenCalledExactlyOnceWith({
      startDate: '',
      endDate: '',
    })
  })
})

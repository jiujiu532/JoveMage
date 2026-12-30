import * as React from 'react'
import { act, render, renderHook, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { ConfirmActionDialog } from './ConfirmActionDialog'
import { DataTablePagination } from './DataTablePagination'
import { useTableSelection } from './useTableSelection'

describe('DataTablePagination', () => {
  it('展示起止序号、总条数、页码省略与禁用态，并支持翻页和 20/50/100 切换', async () => {
    const user = userEvent.setup()
    const onPageChange = vi.fn()
    const onPageSizeChange = vi.fn()

    const { rerender } = render(
      <DataTablePagination
        page={1}
        pageSize={20}
        total={205}
        ariaLabel="任务列表分页"
        onPageChange={onPageChange}
        onPageSizeChange={onPageSizeChange}
      />,
    )

    const footer = screen.getByRole('contentinfo', { name: '任务列表分页' })
    expect(footer).toHaveTextContent('显示第 1–20 条，共 205 条')
    expect(screen.getByRole('button', { name: '上一页' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '第 1 页' })).toHaveAttribute(
      'aria-current',
      'page',
    )
    expect(screen.getByRole('button', { name: '第 11 页' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: '下一页' }))
    expect(onPageChange).toHaveBeenCalledWith(2)

    await user.click(screen.getByRole('button', { name: '第 11 页' }))
    expect(onPageChange).toHaveBeenCalledWith(11)

    // 末页且 itemCount=5，精准展示 201–205 并禁用下一页
    rerender(
      <DataTablePagination
        page={11}
        pageSize={20}
        total={205}
        itemCount={5}
        ariaLabel="任务列表分页"
        onPageChange={onPageChange}
        onPageSizeChange={onPageSizeChange}
      />,
    )
    expect(footer).toHaveTextContent('显示第 201–205 条，共 205 条')
    expect(screen.getByRole('button', { name: '下一页' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '上一页' })).toBeEnabled()

    // 空数据与整体禁用态
    rerender(
      <DataTablePagination
        page={1}
        pageSize={50}
        total={0}
        disabled
        ariaLabel="任务列表分页"
        onPageChange={onPageChange}
        onPageSizeChange={onPageSizeChange}
      />,
    )
    expect(footer).toHaveTextContent('共 0 条')
    expect(screen.getByRole('button', { name: '上一页' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '下一页' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '第 1 页' })).toBeDisabled()
  })
})

describe('ConfirmActionDialog', () => {
  it('展示范围摘要，强确认短语精确匹配前禁用确认按钮，提交期间锁防重复点击，关闭自动回焦触发源', async () => {
    const user = userEvent.setup()
    let resolveConfirm!: () => void
    const onConfirm = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          resolveConfirm = resolve
        }),
    )

    function Harness() {
      const [open, setOpen] = React.useState(false)
      return (
        <div>
          <button type="button" onClick={() => setOpen(true)}>
            打开危险删除
          </button>
          <ConfirmActionDialog
            open={open}
            onOpenChange={setOpen}
            title="确认删除当前渠道账号"
            description="删除操作不可撤销，请核对受影响范围。"
            summaryItems={[
              { label: '目标范围', value: 'ChatGPT 渠道全部账号' },
              { label: '预计影响数量', value: '128 个', tone: 'danger' },
            ]}
            warningNote="正在执行的生图请求不会回滚。"
            confirmPhrase="DELETE"
            confirmLabel="确认删除"
            confirmVariant="destructive"
            onConfirm={async () => {
              await onConfirm()
              setOpen(false)
            }}
          />
        </div>
      )
    }

    render(<Harness />)

    const trigger = screen.getByRole('button', { name: '打开危险删除' })
    await user.click(trigger)

    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('ChatGPT 渠道全部账号')).toBeInTheDocument()
    expect(within(dialog).getByText('128 个')).toBeInTheDocument()
    expect(within(dialog).getByText('正在执行的生图请求不会回滚。')).toBeInTheDocument()

    const confirmBtn = within(dialog).getByRole('button', { name: '确认删除' })
    const phraseInput = within(dialog).getByPlaceholderText('DELETE')
    expect(confirmBtn).toBeDisabled()

    // 大小写不匹配或多余空格不放行
    await user.type(phraseInput, 'delete')
    expect(confirmBtn).toBeDisabled()
    await user.clear(phraseInput)
    await user.type(phraseInput, 'DELETE ')
    expect(confirmBtn).toBeDisabled()

    // 取消关闭并回焦原触发按钮，重开后草稿清空
    await user.click(within(dialog).getByRole('button', { name: '取消' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(trigger).toHaveFocus()

    // 再次打开，输入框已复位为空
    await user.click(trigger)
    const reopenedDialog = screen.getByRole('dialog')
    const reopenedInput = within(reopenedDialog).getByPlaceholderText('DELETE')
    expect(reopenedInput).toHaveValue('')

    await user.type(reopenedInput, 'DELETE')
    const activeConfirmBtn = within(reopenedDialog).getByRole('button', {
      name: '确认删除',
    })
    expect(activeConfirmBtn).toBeEnabled()

    // 触发异步提交：锁定确认/取消/Esc 并防止重复点击
    await user.click(activeConfirmBtn)
    expect(onConfirm).toHaveBeenCalledTimes(1)
    expect(within(reopenedDialog).getByRole('button', { name: '处理中…' })).toBeDisabled()
    expect(within(reopenedDialog).getByRole('button', { name: '取消' })).toBeDisabled()

    await user.keyboard('{Escape}')
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(onConfirm).toHaveBeenCalledTimes(1)

    await act(async () => {
      resolveConfirm()
    })
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(trigger).toHaveFocus()
  })
})

describe('useTableSelection', () => {
  it('支持单选、Shift 区间选、全选当页、刷新交集剪枝与 resetKey 变化自动清空', () => {
    const { result, rerender } = renderHook(
      ({ visibleIds, resetKey }: { visibleIds: string[]; resetKey: string }) =>
        useTableSelection({ visibleIds, resetKey }),
      {
        initialProps: {
          visibleIds: ['a1', 'a2', 'a3', 'a4'],
          resetKey: 'epoch1|p1',
        },
      },
    )

    expect(result.current.selectedCount).toBe(0)
    expect(result.current.allVisibleSelected).toBe(false)
    expect(result.current.someVisibleSelected).toBe(false)

    // 单选 + Shift 区间选择
    act(() => result.current.toggleOne('a1'))
    expect(result.current.selectedList).toEqual(['a1'])
    expect(result.current.someVisibleSelected).toBe(true)

    act(() => result.current.toggleOne('a3', true, true))
    expect(result.current.selectedList).toEqual(['a1', 'a2', 'a3'])
    expect(result.current.selectedCount).toBe(3)
    expect(result.current.someVisibleSelected).toBe(true)
    expect(result.current.allVisibleSelected).toBe(false)

    // 刷新后 a2 消失，自动取交集剪枝
    rerender({
      visibleIds: ['a1', 'a3', 'a4'],
      resetKey: 'epoch1|p1',
    })
    expect(result.current.selectedList).toEqual(['a1', 'a3'])
    expect(result.current.selectedCount).toBe(2)

    // 全选当前页
    act(() => result.current.toggleAllVisible())
    expect(result.current.allVisibleSelected).toBe(true)
    expect(result.current.someVisibleSelected).toBe(false)
    expect(result.current.selectedList).toEqual(['a1', 'a3', 'a4'])

    // 再次调用 toggleAllVisible 清空
    act(() => result.current.toggleAllVisible())
    expect(result.current.selectedCount).toBe(0)

    // 重新选中后变更 resetKey 自动清空
    act(() => result.current.toggleOne('a4'))
    expect(result.current.selectedCount).toBe(1)
    rerender({
      visibleIds: ['a1', 'a3', 'a4'],
      resetKey: 'epoch1|p2',
    })
    expect(result.current.selectedCount).toBe(0)
    expect(result.current.selectedList).toEqual([])
  })
})

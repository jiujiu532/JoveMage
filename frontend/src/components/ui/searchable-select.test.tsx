import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import {
  SearchableSelect,
  type SearchableSelectOption,
} from './searchable-select'

function makeOptions(count: number): SearchableSelectOption[] {
  return Array.from({ length: count }, (_, idx) => {
    const num = idx + 1
    return {
      value: `model-${num}`,
      label: `Model ${num}`,
      hint: num % 2 === 0 ? 'vivify' : 'chatgpt',
      keywords: [`alias-${num}`, num === 5 ? 'special-keyword' : `tag-${num}`],
    }
  })
}

describe('SearchableSelect（DawmUI v4.4 .dk-select 协议）', () => {
  it('真实业务选项 < 8（即使叠加 allOption 渲染共 8 行）不展示搜索框，且全程无原生 select', async () => {
    const user = userEvent.setup()
    const onValueChange = vi.fn()
    const options = makeOptions(7)

    const { container } = render(
      <SearchableSelect
        value="all"
        onValueChange={onValueChange}
        options={options}
        allOption={{ value: 'all', label: '全部模型' }}
        ariaLabel="筛选模型"
      />,
    )

    expect(container.querySelectorAll('select')).toHaveLength(0)

    const trigger = screen.getByRole('combobox', { name: '筛选模型' })
    expect(trigger).toHaveTextContent('全部模型')
    await user.click(trigger)

    expect(document.querySelectorAll('select')).toHaveLength(0)
    const listbox = screen.getByRole('listbox', { name: '筛选模型' })
    expect(within(listbox).getAllByRole('option')).toHaveLength(8)
    expect(
      screen.queryByRole('textbox', { name: '搜索筛选模型' }),
    ).not.toBeInTheDocument()

    // 点击业务项触发变更并关闭
    await user.click(within(listbox).getByRole('option', { name: /Model 3/ }))
    expect(onValueChange).toHaveBeenCalledExactlyOnceWith('model-3')
    await waitFor(() =>
      expect(
        screen.queryByRole('listbox', { name: '筛选模型' }),
      ).not.toBeInTheDocument(),
    )
  })

  it('真实业务选项 >= 8 时顶部固定展示并自动聚焦搜索框，支持跨 label/value/hint/keywords 大小写不敏感检索', async () => {
    const user = userEvent.setup()
    const onValueChange = vi.fn()
    const options = makeOptions(9)

    render(
      <SearchableSelect
        value="model-1"
        onValueChange={onValueChange}
        options={options}
        allOption={{ value: 'all', label: '全部模型' }}
        ariaLabel="选择模型"
        searchPlaceholder="输入名称或别名…"
      />,
    )

    const trigger = screen.getByRole('combobox', { name: '选择模型' })
    expect(trigger).toHaveTextContent('Model 1')
    await user.click(trigger)

    const searchInput = screen.getByPlaceholderText('输入名称或别名…')
    expect(searchInput).toBeInTheDocument()
    await waitFor(() => expect(searchInput).toHaveFocus())

    // 按 keywords 大小写不敏感过滤到仅 1 项：搜索框保持常驻，输入期间不改动原选中值
    await user.type(searchInput, 'SPECIAL-KEYWORD')
    expect(onValueChange).not.toHaveBeenCalled()
    expect(searchInput).toBeInTheDocument()
    const listbox = screen.getByRole('listbox', { name: '选择模型' })
    const singleMatches = within(listbox).getAllByRole('option')
    expect(singleMatches).toHaveLength(1)
    expect(singleMatches[0]).toHaveTextContent('Model 5')

    // 过滤到 0 项：搜索框依然保留，展示静默空态，且绝不改动已选值
    await user.clear(searchInput)
    await user.type(searchInput, 'non-existent-xyz')
    expect(onValueChange).not.toHaveBeenCalled()
    expect(searchInput).toBeInTheDocument()
    expect(within(listbox).queryAllByRole('option')).toHaveLength(0)
    expect(within(listbox).getByText('无匹配选项')).toBeInTheDocument()
    expect(trigger).toHaveTextContent('Model 1')

    // 按 hint 检索同样命中
    await user.clear(searchInput)
    await user.type(searchInput, 'VIVIFY')
    expect(within(listbox).getAllByRole('option')).toHaveLength(4)
  })

  it('关闭浮层后清空临时搜索词，重新打开恢复完整选项列表', async () => {
    const user = userEvent.setup()
    const onValueChange = vi.fn()
    const options = makeOptions(8)

    render(
      <SearchableSelect
        value="model-1"
        onValueChange={onValueChange}
        options={options}
        ariaLabel="目标模型"
      />,
    )

    const trigger = screen.getByRole('combobox', { name: '目标模型' })
    await user.click(trigger)
    const searchInput = screen.getByRole('textbox', { name: '搜索目标模型' })
    await user.type(searchInput, 'model-8')
    expect(screen.getAllByRole('option')).toHaveLength(1)

    // 按 Esc 关闭，不改动当前选中值并回焦触发按钮
    await user.keyboard('{Escape}')
    await waitFor(() =>
      expect(
        screen.queryByRole('listbox', { name: '目标模型' }),
      ).not.toBeInTheDocument(),
    )
    await waitFor(() => expect(trigger).toHaveFocus())
    expect(onValueChange).not.toHaveBeenCalled()

    // 重新打开后搜索词已清空、8 项全部恢复
    await user.click(trigger)
    expect(screen.getByRole('textbox', { name: '搜索目标模型' })).toHaveValue('')
    expect(screen.getAllByRole('option')).toHaveLength(8)
  })

  it('支持键盘 ArrowDown/ArrowUp（自动跳过禁用项）+ Enter 选中并关闭，Escape 取消不改值', async () => {
    const user = userEvent.setup()
    const onValueChange = vi.fn()
    const options: SearchableSelectOption[] = [
      { value: 'a', label: '选项 A' },
      { value: 'b', label: '选项 B（不可用）', disabled: true },
      { value: 'c', label: '选项 C' },
      { value: 'd', label: '选项 D' },
      { value: 'e', label: '选项 E' },
      { value: 'f', label: '选项 F' },
      { value: 'g', label: '选项 G' },
      { value: 'h', label: '选项 H' },
    ]

    render(
      <SearchableSelect
        value="a"
        onValueChange={onValueChange}
        options={options}
        ariaLabel="状态列表"
      />,
    )

    const trigger = screen.getByRole('combobox', { name: '状态列表' })
    await user.click(trigger)

    // 当前高亮在 a（下标 0），ArrowDown 应自动跳过禁用项 b 到 c，Enter 选中 c
    await user.keyboard('{ArrowDown}{Enter}')
    expect(onValueChange).toHaveBeenCalledExactlyOnceWith('c')
    await waitFor(() =>
      expect(
        screen.queryByRole('listbox', { name: '状态列表' }),
      ).not.toBeInTheDocument(),
    )

    // 再次打开，先 ArrowDown 再按 Escape，不触发 onValueChange
    onValueChange.mockClear()
    await user.click(trigger)
    await user.keyboard('{ArrowDown}{Escape}')
    await waitFor(() =>
      expect(
        screen.queryByRole('listbox', { name: '状态列表' }),
      ).not.toBeInTheDocument(),
    )
    expect(onValueChange).not.toHaveBeenCalled()
  })

  it('无搜索框模式下同样支持 ArrowDown + Enter 键盘选中与选中态校验', async () => {
    const user = userEvent.setup()
    const onValueChange = vi.fn()
    const options = makeOptions(3)

    render(
      <SearchableSelect
        value="model-1"
        onValueChange={onValueChange}
        options={options}
        ariaLabel="短列表"
      />,
    )

    const trigger = screen.getByRole('combobox', { name: '短列表' })
    await user.click(trigger)
    expect(
      screen.getByRole('option', { name: /Model 1/ }),
    ).toHaveAttribute('aria-selected', 'true')

    await user.keyboard('{ArrowDown}{Enter}')
    expect(onValueChange).toHaveBeenCalledExactlyOnceWith('model-2')
  })

  it('支持自定义 searchThreshold 与空值占位文本', async () => {
    const user = userEvent.setup()
    const onValueChange = vi.fn()

    render(
      <SearchableSelect
        value=""
        onValueChange={onValueChange}
        options={makeOptions(4)}
        searchThreshold={4}
        placeholder="请选择渠道"
        emptyText="暂无符合项"
        ariaLabel="渠道选择"
      />,
    )

    const trigger = screen.getByRole('combobox', { name: '渠道选择' })
    expect(trigger).toHaveTextContent('请选择渠道')

    await user.click(trigger)
    const searchInput = screen.getByRole('textbox', { name: '搜索渠道选择' })
    await user.type(searchInput, 'zzz')
    expect(screen.getByText('暂无符合项')).toBeInTheDocument()
  })
})

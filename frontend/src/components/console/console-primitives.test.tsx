import * as React from 'react'
import { act, fireEvent, render, renderHook, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { SegmentedControl } from '@/components/ui/segmented-control'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import { ConfirmActionDialog } from './ConfirmActionDialog'
import { DataTablePagination } from './DataTablePagination'
import { StatPills } from './StatPills'
import {
  TableColumnMenu,
  usePersistedColumnVisibility,
} from './TableColumnMenu'
import { useTableSelection } from './useTableSelection'

describe('DataTablePagination', () => {
  it('展示起止序号、总条数、首末页按钮、页码省略与禁用态，并支持翻页和 20/50/100 切换', async () => {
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
    expect(footer).toHaveClass('dk-cq-pager-stage')
    expect(footer).toHaveClass('-mx-4')
    expect(footer).toHaveTextContent('显示第 1–20 条，共 205 条')
    expect(screen.getByRole('button', { name: '首页' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '上一页' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '末页' })).toBeEnabled()
    expect(screen.getByRole('button', { name: '第 1 页' })).toHaveAttribute(
      'aria-current',
      'page',
    )
    expect(screen.getByRole('button', { name: '第 11 页' })).toBeInTheDocument()

    // 容量下拉采用非旋转双箭头，触发器仅展示纯数字并可切换页长
    const sizeTrigger = screen.getByRole('combobox', { name: '每页显示条数' })
    expect(sizeTrigger).toHaveTextContent('20')
    expect(sizeTrigger.querySelector('svg')).not.toHaveClass(
      '[[data-state=open]>&]:rotate-180',
    )
    await user.click(sizeTrigger)
    await user.click(screen.getByRole('option', { name: '每页 50 条' }))
    expect(onPageSizeChange).toHaveBeenCalledWith(50)

    await user.click(screen.getByRole('button', { name: '下一页' }))
    expect(onPageChange).toHaveBeenCalledWith(2)

    await user.click(screen.getByRole('button', { name: '末页' }))
    expect(onPageChange).toHaveBeenCalledWith(11)

    await user.click(screen.getByRole('button', { name: '第 11 页' }))
    expect(onPageChange).toHaveBeenCalledWith(11)

    // 末页且 itemCount=5，精准展示 201–205 并禁用下一页与末页；首页按钮可用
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
    expect(screen.getByRole('button', { name: '末页' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '上一页' })).toBeEnabled()
    expect(screen.getByRole('button', { name: '首页' })).toBeEnabled()

    await user.click(screen.getByRole('button', { name: '首页' }))
    expect(onPageChange).toHaveBeenCalledWith(1)

    // 空数据与整体禁用态，且 bleed=false 去除负边距
    rerender(
      <DataTablePagination
        page={1}
        pageSize={50}
        total={0}
        disabled
        bleed={false}
        ariaLabel="任务列表分页"
        onPageChange={onPageChange}
        onPageSizeChange={onPageSizeChange}
      />,
    )
    expect(footer).not.toHaveClass('-mx-4')
    expect(footer).toHaveTextContent('共 0 条')
    expect(screen.getByRole('button', { name: '首页' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '上一页' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '下一页' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '末页' })).toBeDisabled()
    expect(screen.getByRole('button', { name: '第 1 页' })).toBeDisabled()
  })

  it('总页数 <= 10 隐藏跳页输入；> 10 渲染跳页输入并支持 Enter 与失焦跳页且拦截越界值', async () => {
    const user = userEvent.setup()
    const onPageChange = vi.fn()

    const { rerender } = render(
      <DataTablePagination
        page={1}
        pageSize={20}
        total={200}
        onPageChange={onPageChange}
      />,
    )
    expect(screen.queryByRole('textbox', { name: '跳转页码' })).not.toBeInTheDocument()

    // 220 / 20 = 11 页 -> 显示跳页输入
    rerender(
      <DataTablePagination
        page={1}
        pageSize={20}
        total={220}
        onPageChange={onPageChange}
      />,
    )
    const jumpInput = screen.getByRole('textbox', { name: '跳转页码' })

    // Enter 跳转有效页码并清空输入
    await user.type(jumpInput, '7{Enter}')
    expect(onPageChange).toHaveBeenCalledWith(7)
    expect(jumpInput).toHaveValue('')

    // 失焦跳转有效页码并清空输入
    await user.type(jumpInput, '11')
    fireEvent.blur(jumpInput)
    expect(onPageChange).toHaveBeenCalledWith(11)
    expect(jumpInput).toHaveValue('')

    // 越界/非法值只清空不触发翻页
    onPageChange.mockClear()
    await user.type(jumpInput, '99{Enter}')
    expect(onPageChange).not.toHaveBeenCalled()
    expect(jumpInput).toHaveValue('')

    await user.type(jumpInput, 'abc{Enter}')
    expect(onPageChange).not.toHaveBeenCalled()
    expect(jumpInput).toHaveValue('')

    // IME 组合态中按下 Enter 不触发提前提交
    await user.type(jumpInput, '5')
    fireEvent.keyDown(jumpInput, { key: 'Enter', isComposing: true })
    expect(onPageChange).not.toHaveBeenCalled()
    expect(jumpInput).toHaveValue('5')
  })
})

describe('StatPills', () => {
  it('渲染独立只读彩色竖条胶囊，无交互按钮或 aria-pressed，且不使用等宽字体类', () => {
    const { container, rerender } = render(
      <StatPills
        ariaLabel="列表状态汇总"
        items={[
          { id: 'total', label: '总计', value: 128, tone: 'primary' },
          { id: 'ok', label: '正常', value: 112, tone: 'ok' },
          { id: 'warn', label: '限流', value: 10, tone: 'warn' },
          { id: 'err', label: '异常', value: 4, tone: 'err' },
          { id: 'info', label: '处理中', value: 1, tone: 'info' },
          { id: 'off', label: '停用', value: 1, tone: 'neutral', title: '手动停用账号' },
        ]}
      />,
    )

    const group = screen.getByRole('group', { name: '列表状态汇总' })
    expect(within(group).queryAllByRole('button')).toHaveLength(0)
    expect(container.querySelectorAll('[aria-pressed]')).toHaveLength(0)
    expect(container.querySelectorAll('.font-mono-tech')).toHaveLength(0)

    const pills = container.querySelectorAll('.dk-stat-pill')
    expect(pills).toHaveLength(6)
    expect(pills[0]).toHaveClass('rounded-full')
    expect(pills[0]).toHaveTextContent('总计128')
    expect(pills[5]).toHaveAttribute('title', '手动停用账号')

    // 矩形变体
    rerender(
      <StatPills
        rect
        items={[{ id: 'only', label: '总数', value: 42 }]}
      />,
    )
    expect(container.querySelector('.dk-stat-pill')).toHaveClass('rounded-lg')
  })
})

describe('TableColumnMenu & usePersistedColumnVisibility', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  afterEach(() => {
    window.localStorage.clear()
  })

  it('支持切换列显隐、锁定列禁用、持久化到 jm-console:cols:* 与恢复默认列', async () => {
    const user = userEvent.setup()

    function Harness() {
      const { visible, setColumnVisible, reset } = usePersistedColumnVisibility(
        'test-accounts',
        {
          email: true,
          channel: true,
          proxy: true,
          actions: true,
        },
      )
      return (
        <div>
          <TableColumnMenu
            columns={[
              { id: 'email', label: '账号', locked: true },
              { id: 'channel', label: '渠道' },
              { id: 'proxy', label: '代理' },
              { id: 'actions', label: '操作', locked: true },
            ]}
            visible={visible}
            onToggle={setColumnVisible}
            onReset={reset}
          />
          <output data-testid="proxy-state">
            {visible.proxy ? 'shown' : 'hidden'}
          </output>
        </div>
      )
    }

    const { unmount } = render(<Harness />)
    expect(screen.getByTestId('proxy-state')).toHaveTextContent('shown')

    await user.click(screen.getByRole('button', { name: '自定义显示列' }))
    expect(screen.getByText('4/4')).toBeInTheDocument()
    expect(screen.getByRole('checkbox', { name: '账号' })).toBeDisabled()
    expect(screen.getByRole('checkbox', { name: '操作' })).toBeDisabled()
    expect(
      screen.queryByRole('button', { name: '恢复默认列' }),
    ).not.toBeInTheDocument()

    // 取消勾选代理列 -> 持久化并出现「恢复默认列」
    await user.click(screen.getByRole('checkbox', { name: '代理' }))
    expect(screen.getByTestId('proxy-state')).toHaveTextContent('hidden')
    expect(screen.getByText('3/4')).toBeInTheDocument()
    expect(
      JSON.parse(
        window.localStorage.getItem('jm-console:cols:test-accounts') ?? '{}',
      ),
    ).toMatchObject({ proxy: false, channel: true })

    const resetBtn = screen.getByRole('button', { name: '恢复默认列' })
    expect(resetBtn).toBeInTheDocument()

    // 卸载重建后保留隐藏状态
    unmount()
    render(<Harness />)
    expect(screen.getByTestId('proxy-state')).toHaveTextContent('hidden')

    await user.click(screen.getByRole('button', { name: '自定义显示列' }))
    await user.click(screen.getByRole('button', { name: '恢复默认列' }))
    expect(screen.getByTestId('proxy-state')).toHaveTextContent('shown')
    expect(
      screen.queryByRole('button', { name: '恢复默认列' }),
    ).not.toBeInTheDocument()
  })

  it('忽略本地存储中的未知列键或受损 JSON', () => {
    window.localStorage.setItem(
      'jm-console:cols:sanitized',
      JSON.stringify({ status: false, unknownCol: false, channel: 'bad' }),
    )
    const { result } = renderHook(() =>
      usePersistedColumnVisibility('sanitized', {
        status: true,
        channel: true,
      }),
    )
    expect(result.current.visible).toEqual({ status: false, channel: true })

    window.localStorage.setItem('jm-console:cols:broken', '{not-json')
    const broken = renderHook(() =>
      usePersistedColumnVisibility('broken', { status: true }),
    )
    expect(broken.result.current.visible).toEqual({ status: true })
  })

  it('传入含默认隐藏列（false）的 defaultVisible 时，初始不高亮且不显示「恢复默认列」，偏离默认后才显示', async () => {
    const user = userEvent.setup()
    const defaultVisible = {
      id: true,
      model: true,
      traceId: false,
    }

    function Harness() {
      const { visible, setColumnVisible, reset } = usePersistedColumnVisibility(
        'test-default-hidden',
        defaultVisible,
      )
      return (
        <TableColumnMenu
          columns={[
            { id: 'id', label: 'ID', locked: true },
            { id: 'model', label: '模型' },
            { id: 'traceId', label: 'Trace ID' },
          ]}
          visible={visible}
          defaultVisible={defaultVisible}
          onToggle={setColumnVisible}
          onReset={reset}
        />
      )
    }

    render(<Harness />)
    const trigger = screen.getByRole('button', { name: '自定义显示列' })
    expect(trigger.className).not.toContain('text-[var(--primary-text)]')

    await user.click(trigger)
    expect(screen.getByText('2/3')).toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '恢复默认列' }),
    ).not.toBeInTheDocument()

    // 勾选默认隐藏列 Trace ID -> 偏离默认，按钮高亮并展示「恢复默认列」
    await user.click(screen.getByRole('checkbox', { name: 'Trace ID' }))
    expect(screen.getByText('3/3')).toBeInTheDocument()
    expect(trigger.className).toContain('text-[var(--primary-text)]')
    const resetBtn = screen.getByRole('button', { name: '恢复默认列' })
    expect(resetBtn).toBeInTheDocument()

    // 恢复默认后回到初始态，移除高亮并隐藏「恢复默认列」
    await user.click(resetBtn)
    expect(screen.getByText('2/3')).toBeInTheDocument()
    expect(trigger.className).not.toContain('text-[var(--primary-text)]')
    expect(
      screen.queryByRole('button', { name: '恢复默认列' }),
    ).not.toBeInTheDocument()
  })
})

describe('SegmentedControl', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  it('支持 solid/equal 变体、镜像粗体占位、jsdom 静态降级与有尺寸时的滑块平移动效', async () => {
    const user = userEvent.setup()

    function Harness() {
      const [val, setVal] = React.useState<'enabled' | 'disabled'>('enabled')
      return (
        <SegmentedControl
          value={val}
          onValueChange={setVal}
          ariaLabel="状态开关"
          variant="solid"
          equal
          options={[
            { value: 'enabled', label: '已启用' },
            { value: 'disabled', label: '已禁用' },
          ]}
        />
      )
    }

    const { container } = render(<Harness />)
    const group = screen.getByRole('group', { name: '状态开关' })
    expect(group).toHaveClass('dk-seg', 'dk-seg-solid', 'dk-seg-equal')
    // jsdom offsetWidth=0 自动保持静态降级（不写入 data-ready="true"）
    expect(group).not.toHaveAttribute('data-ready', 'true')

    const labels = container.querySelectorAll('.dk-seg-label')
    expect(labels[0]).toHaveAttribute('data-text', '已启用')
    expect(labels[1]).toHaveAttribute('data-text', '已禁用')

    await user.click(screen.getByRole('button', { name: '已禁用' }))
    expect(screen.getByRole('button', { name: '已禁用' })).toHaveAttribute(
      'aria-pressed',
      'true',
    )
  })

  it('真实布局尺寸下首帧禁止飞入，后续切换滑块定位并短暂触发 is-hopping 果冻拉伸', () => {
    vi.useFakeTimers()

    const offsetLeftSpy = vi
      .spyOn(HTMLElement.prototype, 'offsetLeft', 'get')
      .mockImplementation(function (this: HTMLElement) {
        if (this.textContent === '系统日志') return 3
        if (this.textContent === '运行日志') return 91
        return 0
      })
    const offsetWidthSpy = vi
      .spyOn(HTMLElement.prototype, 'offsetWidth', 'get')
      .mockImplementation(function (this: HTMLElement) {
        if (this.textContent === '系统日志') return 84
        if (this.textContent === '运行日志') return 92
        return 0
      })

    try {
      const { container, rerender } = render(
        <SegmentedControl
          value="system"
          onValueChange={() => {}}
          ariaLabel="日志视图"
          options={[
            { value: 'system', label: '系统日志' },
            { value: 'runtime', label: '运行日志' },
          ]}
        />,
      )

      const group = screen.getByRole('group', { name: '日志视图' })
      const slider = container.querySelector('.dk-seg-slider') as HTMLSpanElement
      expect(group).toHaveAttribute('data-ready', 'true')
      expect(slider).toHaveAttribute('data-animate', 'false')
      expect(slider.style.width).toBe('84px')
      expect(slider.style.transform).toMatch(/^translate3d\(3px,\s*0(?:px)?,\s*0(?:px)?\)$/)
      expect(slider).not.toHaveClass('is-hopping')

      // 切换激活项 -> 开启动画、更新坐标并挂上 is-hopping，250ms 后自动移除
      rerender(
        <SegmentedControl
          value="runtime"
          onValueChange={() => {}}
          ariaLabel="日志视图"
          options={[
            { value: 'system', label: '系统日志' },
            { value: 'runtime', label: '运行日志' },
          ]}
        />,
      )

      expect(slider).toHaveAttribute('data-animate', 'true')
      expect(slider.style.width).toBe('92px')
      expect(slider.style.transform).toMatch(/^translate3d\(91px,\s*0(?:px)?,\s*0(?:px)?\)$/)
      expect(slider).toHaveClass('is-hopping')

      act(() => {
        vi.advanceTimersByTime(250)
      })
      expect(slider).not.toHaveClass('is-hopping')
    } finally {
      offsetLeftSpy.mockRestore()
      offsetWidthSpy.mockRestore()
    }
  })

  it('真实浏览器风格 ResizeObserver 触发初始回调时，切换 SegmentedControl 选项不重建观察器且不抹杀 data-animate="true"', () => {
    vi.useFakeTimers()

    let runtimeWidth = 92
    let runtimeLeft = 91
    const instances: Array<{
      callback: ResizeObserverCallback
      targets: Set<Element>
    }> = []

    vi.stubGlobal(
      'ResizeObserver',
      class {
        private readonly record: {
          callback: ResizeObserverCallback
          targets: Set<Element>
        }
        constructor(callback: ResizeObserverCallback) {
          this.record = { callback, targets: new Set() }
          instances.push(this.record)
        }
        observe(target: Element) {
          this.record.targets.add(target)
          this.record.callback(
            [
              {
                target,
                contentRect: {
                  width: 186,
                  height: 34,
                } as DOMRectReadOnly,
              } as ResizeObserverEntry,
            ],
            this as unknown as ResizeObserver,
          )
        }
        unobserve(target: Element) {
          this.record.targets.delete(target)
        }
        disconnect() {
          this.record.targets.clear()
        }
      },
    )

    const offsetLeftSpy = vi
      .spyOn(HTMLElement.prototype, 'offsetLeft', 'get')
      .mockImplementation(function (this: HTMLElement) {
        if (this.textContent === '系统日志') return 3
        if (this.textContent === '运行日志') return runtimeLeft
        return 0
      })
    const offsetWidthSpy = vi
      .spyOn(HTMLElement.prototype, 'offsetWidth', 'get')
      .mockImplementation(function (this: HTMLElement) {
        if (this.textContent === '系统日志') return 84
        if (this.textContent === '运行日志') return runtimeWidth
        return 0
      })

    try {
      const { container, rerender } = render(
        <SegmentedControl
          value="system"
          onValueChange={() => {}}
          ariaLabel="日志视图"
          options={[
            { value: 'system', label: '系统日志' },
            { value: 'runtime', label: '运行日志' },
          ]}
        />,
      )

      const slider = container.querySelector('.dk-seg-slider') as HTMLSpanElement
      expect(slider).toHaveAttribute('data-animate', 'false')
      expect(instances).toHaveLength(1)

      // 切换选项且传入新数组字面量 options：不得重建 ResizeObserver，data-animate 保持 true
      rerender(
        <SegmentedControl
          value="runtime"
          onValueChange={() => {}}
          ariaLabel="日志视图"
          options={[
            { value: 'system', label: '系统日志' },
            { value: 'runtime', label: '运行日志' },
          ]}
        />,
      )

      expect(instances).toHaveLength(1)
      expect(slider).toHaveAttribute('data-animate', 'true')
      expect(slider).toHaveClass('is-hopping')

      // 容器尺寸真实变化且激活按钮几何改变时，无动画同步新位置
      runtimeLeft = 104
      runtimeWidth = 110
      const target = Array.from(instances[0]!.targets)[0]!
      act(() => {
        instances[0]!.callback(
          [
            {
              target,
              contentRect: {
                width: 240,
                height: 34,
              } as DOMRectReadOnly,
            } as ResizeObserverEntry,
          ],
          {} as ResizeObserver,
        )
      })
      expect(slider).toHaveAttribute('data-animate', 'false')
      expect(slider.style.width).toBe('110px')
      expect(slider.style.transform).toMatch(
        /^translate3d\(104px,\s*0(?:px)?,\s*0(?:px)?\)$/,
      )
    } finally {
      vi.unstubAllGlobals()
      offsetLeftSpy.mockRestore()
      offsetWidthSpy.mockRestore()
    }
  })
})

describe('StretchSwitch', () => {
  it('原地更新 aria-checked 绝不重建 DOM，支持点击、Space/Enter 键盘、禁用与紧凑尺寸', async () => {
    const user = userEvent.setup()

    function Harness() {
      const [checked, setChecked] = React.useState(false)
      return (
        <StretchSwitch
          checked={checked}
          onCheckedChange={setChecked}
          size="sm"
          aria-label="自动刷新"
        />
      )
    }

    render(<Harness />)
    const sw = screen.getByRole('switch', { name: '自动刷新' })
    const knob = sw.querySelector('.dk-stretch-knob')
    expect(sw).toHaveClass('dk-stretch-sw', 'dk-stretch-sw-sm')
    expect(sw).toHaveAttribute('aria-checked', 'false')

    await user.click(sw)
    expect(screen.getByRole('switch', { name: '自动刷新' })).toBe(sw)
    expect(sw.querySelector('.dk-stretch-knob')).toBe(knob)
    expect(sw).toHaveAttribute('aria-checked', 'true')

    // 键盘 Space 与 Enter 均可原地切换
    sw.focus()
    await user.keyboard(' ')
    expect(sw).toHaveAttribute('aria-checked', 'false')
    expect(screen.getByRole('switch', { name: '自动刷新' })).toBe(sw)

    await user.keyboard('{Enter}')
    expect(sw).toHaveAttribute('aria-checked', 'true')

    // 禁用态不响应点击
    const onChange = vi.fn()
    render(
      <StretchSwitch
        checked={false}
        disabled
        pending
        onCheckedChange={onChange}
        aria-label="禁用开关"
      />,
    )
    const disabledSw = screen.getByRole('switch', { name: '禁用开关' })
    expect(disabledSw).toBeDisabled()
    expect(disabledSw).toHaveClass('is-pending')
    await user.click(disabledSw)
    expect(onChange).not.toHaveBeenCalled()
  })

  it('使用声明式 data-init 禁首帧动画，双层 rAF 放开后父组件重渲染绝不将 data-init="true" 写回 DOM', () => {
    const rafQueue: FrameRequestCallback[] = []
    const rafSpy = vi
      .spyOn(window, 'requestAnimationFrame')
      .mockImplementation((cb) => {
        rafQueue.push(cb)
        return rafQueue.length
      })
    const cancelSpy = vi
      .spyOn(window, 'cancelAnimationFrame')
      .mockImplementation(() => {})

    try {
      const { rerender } = render(
        <StretchSwitch
          checked={false}
          onCheckedChange={() => {}}
          aria-label="声明式开关"
        />,
      )
      const sw = screen.getByRole('switch', { name: '声明式开关' })
      expect(sw).toHaveAttribute('data-init', 'true')

      // 第一帧 rAF 后进入第二帧 rAF
      act(() => {
        rafQueue.shift()?.(16)
      })
      expect(sw).toHaveAttribute('data-init', 'true')

      // 第二帧 rAF 后正式放开过渡，移除 data-init 属性
      act(() => {
        rafQueue.shift()?.(32)
      })
      expect(sw).not.toHaveAttribute('data-init')

      // 后续父组件重渲染切换 checked / pending，data-init 绝不被写回
      rerender(
        <StretchSwitch
          checked
          pending
          onCheckedChange={() => {}}
          aria-label="声明式开关"
        />,
      )
      expect(sw).toHaveAttribute('aria-checked', 'true')
      expect(sw).not.toHaveAttribute('data-init')
    } finally {
      rafSpy.mockRestore()
      cancelSpy.mockRestore()
    }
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

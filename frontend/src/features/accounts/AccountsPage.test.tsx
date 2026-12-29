import { useCallback, useState } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ConsoleServicesProvider } from '@/contracts/context'
import { createDemoServices } from '@/demo/demoServices'
import { LONG_CHINESE_GROUP } from '@/demo/dataset'
import {
  readAccountsPageSizePreference,
  readAccountsViewPreference,
} from '@/lib/preferences'
import type { AccountsUrlSearch } from '@/lib/routes'
import { TooltipProvider } from '@/components/ui/tooltip'
import { AccountsPage } from './AccountsPage'

interface ViewportController {
  setWidth: (width: number) => void
  restore: () => void
}

function installViewportMock(initialWidth = 1280): ViewportController {
  let currentWidth = initialWidth
  const originalMatchMedia = window.matchMedia
  const listenersByQuery = new Map<
    string,
    Set<(event: MediaQueryListEvent) => void>
  >()

  const evaluateQuery = (query: string, width: number): boolean => {
    const maxMatch = query.match(/max-width:\s*(\d+)px/)
    const minMatch = query.match(/min-width:\s*(\d+)px/)
    if (minMatch && maxMatch) {
      return width >= Number(minMatch[1]) && width <= Number(maxMatch[1])
    }
    if (maxMatch) {
      return width <= Number(maxMatch[1])
    }
    if (minMatch) {
      return width >= Number(minMatch[1])
    }
    return false
  }

  window.matchMedia = vi.fn().mockImplementation((query: string) => {
    const mql: MediaQueryList = {
      get matches() {
        return evaluateQuery(query, currentWidth)
      },
      media: query,
      onchange: null,
      addListener: vi.fn(),
      removeListener: vi.fn(),
      addEventListener: (
        event: string,
        listener: EventListenerOrEventListenerObject,
      ) => {
        if (event !== 'change' || typeof listener !== 'function') return
        let set = listenersByQuery.get(query)
        if (!set) {
          set = new Set()
          listenersByQuery.set(query, set)
        }
        set.add(listener as (e: MediaQueryListEvent) => void)
      },
      removeEventListener: (
        event: string,
        listener: EventListenerOrEventListenerObject,
      ) => {
        if (event !== 'change' || typeof listener !== 'function') return
        listenersByQuery
          .get(query)
          ?.delete(listener as (e: MediaQueryListEvent) => void)
      },
      dispatchEvent: vi.fn(() => true),
    }
    return mql
  })

  return {
    setWidth: (nextWidth: number) => {
      const prevWidth = currentWidth
      currentWidth = nextWidth
      listenersByQuery.forEach((listeners, query) => {
        const prevMatch = evaluateQuery(query, prevWidth)
        const nextMatch = evaluateQuery(query, nextWidth)
        if (prevMatch !== nextMatch) {
          const event = {
            matches: nextMatch,
            media: query,
          } as MediaQueryListEvent
          listeners.forEach((fn) => fn(event))
        }
      })
    },
    restore: () => {
      window.matchMedia = originalMatchMedia
    },
  }
}

function renderAccountsHarness(options?: {
  initialSearch?: AccountsUrlSearch
  normalDelayMs?: number
  slowDelayMs?: number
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
    normalDelayMs: options?.normalDelayMs ?? 1,
    slowDelayMs: options?.slowDelayMs ?? 260,
  })
  const listSpy = vi.spyOn(services.dataSource, 'listAccounts')
  const urlCalls: Array<{
    next: AccountsUrlSearch
    options?: { replace?: boolean }
  }> = []

  function Harness() {
    const [urlSearch, setUrlSearch] = useState<AccountsUrlSearch>(
      () => options?.initialSearch ?? {},
    )
    const handleUpdateUrlSearch = useCallback(
      (next: AccountsUrlSearch, opts?: { replace?: boolean }) => {
        urlCalls.push({ next, options: opts })
        setUrlSearch(next)
      },
      [],
    )
    return (
      <QueryClientProvider client={queryClient}>
        <ConsoleServicesProvider value={services}>
          <h1 id="console-page-heading" tabIndex={-1}>
            账号管理
          </h1>
          <AccountsPage
            urlSearch={urlSearch}
            onUpdateUrlSearch={handleUpdateUrlSearch}
          />
        </ConsoleServicesProvider>
      </QueryClientProvider>
    )
  }

  const utils = render(<main><Harness /></main>, { wrapper: TooltipProvider })
  return {
    ...utils,
    queryClient,
    services,
    listSpy,
    urlCalls,
  }
}

describe('AccountsPage F0 交互样板', () => {
  let viewport: ViewportController

  beforeEach(() => {
    window.localStorage.clear()
    viewport = installViewportMock(1280)
  })

  afterEach(() => {
    viewport.restore()
    vi.useRealTimers()
  })

  it('Vivify 限流下钻精确展示 筛选 1 / 渠道 2 / 已选 0，不覆写页长偏好；解除状态得 2 条；全清后 20+4 分页', async () => {
    const user = userEvent.setup()
    window.localStorage.setItem('accounts-page-size', '50')

    const { container, urlCalls } = renderAccountsHarness({
      initialSearch: { channel: 'vivify', status: 'limited' },
    })

    // 首次进入带参链接 replace 规范化 page_size=20，且不覆盖已有页长偏好 50
    await waitFor(() => {
      expect(urlCalls.length).toBeGreaterThanOrEqual(1)
    })
    expect(urlCalls[0]).toEqual({
      next: { channel: 'vivify', status: 'limited', page_size: 20 },
      options: { replace: true },
    })
    expect(readAccountsPageSizePreference()).toBe(50)

    // 精确范围计数与仅匹配 1 条限流记录
    expect(
      await screen.findByText('筛选 1 / 渠道 2 / 已选 0'),
    ).toBeInTheDocument()
    expect(
      screen.getByText('vivify-burst-02-长中文备注测试账号@demo.local'),
    ).toBeInTheDocument()
    expect(
      screen.queryByText('vivify-studio-01@demo.local'),
    ).not.toBeInTheDocument()

    // 零原生 <select>
    expect(container.querySelectorAll('select')).toHaveLength(0)

    // 解除状态限制（改为全部状态）-> 展示该渠道 2 条
    await user.click(screen.getByRole('combobox', { name: '筛选状态' }))
    await user.click(screen.getByRole('option', { name: '全部状态' }))

    expect(
      await screen.findByText('筛选 2 / 渠道 2 / 已选 0'),
    ).toBeInTheDocument()
    expect(
      screen.getByText('vivify-studio-01@demo.local'),
    ).toBeInTheDocument()
    expect(
      screen.getByText('vivify-burst-02-长中文备注测试账号@demo.local'),
    ).toBeInTheDocument()

    // 点击清除全部筛选 -> 恢复 24 条并 20 + 4 两页浏览
    await user.click(screen.getByRole('button', { name: '清除全部筛选' }))

    expect(
      await screen.findByText('筛选 24 / 渠道 24 / 已选 0'),
    ).toBeInTheDocument()
    expect(screen.getByText('第 1–20 条，共 24 条')).toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '清除全部筛选' }),
    ).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: '下一页' }))
    expect(await screen.findByText('第 21–24 条，共 24 条')).toBeInTheDocument()
  })

  it('同条件刷新不重建列表或重置滚动，页码及私有筛选变化才回顶', async () => {
    const user = userEvent.setup()
    const { services } = renderAccountsHarness({ initialSearch: { page_size: 20 } })
    await screen.findByText('筛选 24 / 渠道 24 / 已选 0')
    const list = screen.getByRole('region', { name: '账号列表内容' })
    expect(within(list).getByRole('table')).toBeInTheDocument()
    expect(within(list).queryByRole('navigation')).not.toBeInTheDocument()
    expect(within(list).queryByRole('textbox')).not.toBeInTheDocument()
    expect(screen.getAllByRole('navigation', { name: '分页导航' })).toHaveLength(1)
    const refresh = screen.getByRole('button', { name: '刷新账号列表' })
    list.scrollTop = 160
    services.demoControls.setMode('slow')
    await user.click(refresh)
    expect(refresh).toHaveAttribute('aria-busy', 'true')
    expect(refresh).toBeDisabled()
    await waitFor(() => expect(refresh).toBeEnabled())
    expect(screen.getByRole('region', { name: '账号列表内容' })).toBe(list)
    expect(list.scrollTop).toBe(160)
    services.demoControls.setMode('normal')
    await user.click(screen.getByRole('button', { name: '下一页' }))
    expect(list.scrollTop).toBe(0)
    await screen.findByText('第 21–24 条，共 24 条')
    await user.click(screen.getByRole('button', { name: '上一页' }))
    await screen.findByText('第 1–20 条，共 24 条')
    await user.click(screen.getByRole('combobox', { name: '切换桌面展示视图' }))
    await user.click(screen.getByRole('option', { name: '卡片' }))
    expect(within(list).getAllByRole('article')).toHaveLength(20)
    list.scrollTop = 100
    await user.type(screen.getByRole('textbox', { name: '搜索账号' }), 'vvfy{Enter}')
    expect(list.scrollTop).toBe(0)
  })

  it('视图切换保留选择、变更条件/页码/页长清空选择、刷新缺行自动取交集且不覆写历史 single 偏好', async () => {
    const user = userEvent.setup()
    window.localStorage.setItem('accounts-view-mode', 'single')

    const { services } = renderAccountsHarness({
      initialSearch: { channel: 'vivify', page_size: 20 },
    })

    // 挂载识别历史 single 为单列卡片且不改写 localStorage
    expect(
      await screen.findByText('筛选 2 / 渠道 2 / 已选 0'),
    ).toBeInTheDocument()
    expect(window.localStorage.getItem('accounts-view-mode')).toBe('single')
    expect(window.localStorage.getItem('jm-f0:accounts-view-mode')).toBeNull()
    expect(
      document.querySelector('[data-card-density="single"]'),
    ).toBeInTheDocument()

    // 勾选本页全部 2 条
    await user.click(
      screen.getByRole('checkbox', {
        name: '选择账号 vivify-studio-01@demo.local',
      }),
    )
    await user.click(
      screen.getByRole('checkbox', {
        name: '选择账号 vivify-burst-02-长中文备注测试账号@demo.local',
      }),
    )

    expect(screen.getByText('筛选 2 / 渠道 2 / 已选 2')).toBeInTheDocument()
    const bulkRegion = screen.getByRole('region', { name: '本页批量选择栏' })
    expect(bulkRegion).toHaveTextContent(
      '本页已选 2 条（仅作用于当前页，不含渠道或全池）',
    )

    // 核对范围弹窗列出已选合成 ID 并说明写操作属 F2
    await user.click(within(bulkRegion).getByRole('button', { name: '核对范围' }))
    const scopeDialog = await screen.findByRole('dialog')
    expect(scopeDialog).toHaveTextContent('核对本页已选范围（2 条）')
    expect(scopeDialog).toHaveTextContent('acc-vvfy-01')
    expect(scopeDialog).toHaveTextContent('acc-vvfy-02')
    expect(scopeDialog).toHaveTextContent('F2')
    await user.click(within(scopeDialog).getByRole('button', { name: '关闭预览' }))

    // 主动切换桌面视图 卡片 -> 表格：保留已选 2 条，且写入隔离前缀
    await user.click(screen.getByRole('combobox', { name: '切换桌面展示视图' }))
    await user.click(screen.getByRole('option', { name: '表格' }))
    expect(screen.getByText('筛选 2 / 渠道 2 / 已选 2')).toBeInTheDocument()
    expect(window.localStorage.getItem('accounts-view-mode')).toBe('single')
    expect(window.localStorage.getItem('jm-f0:accounts-view-mode')).toBe(
      'compact',
    )
    expect(readAccountsViewPreference().view).toBe('compact')

    // 演练刷新后当页缺失 acc-vvfy-01：自动取交集仅保留 acc-vvfy-02
    services.demoControls.armDropOneOnNextRefresh()
    await user.click(screen.getByRole('button', { name: '刷新账号列表' }))
    expect(
      await screen.findByText('筛选 1 / 渠道 1 / 已选 1'),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('region', { name: '本页批量选择栏' }),
    ).toHaveTextContent('本页已选 1 条')

    // 改变页长：写入偏好、清空选择、回归全量展示
    await user.click(screen.getByRole('combobox', { name: '每页显示条数' }))
    await user.click(screen.getByRole('option', { name: '每页 50 条' }))
    await waitFor(() => {
      expect(
        screen.queryByRole('region', { name: '本页批量选择栏' }),
      ).not.toBeInTheDocument()
    })
    expect(window.localStorage.getItem('jm-f0:accounts-page-size')).toBe('50')

    // 再次勾选后按 Esc（无浮层打开）清空选择
    await user.click(
      await screen.findByRole('checkbox', {
        name: '选择账号 vivify-studio-01@demo.local',
      }),
    )
    expect(screen.getByText('筛选 2 / 渠道 2 / 已选 1')).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.getByText('筛选 2 / 渠道 2 / 已选 0')).toBeInTheDocument()
    })
  })

  it('只读详情抽屉不污染历史，Esc 精准回焦原行按钮，原行消失时回焦列表标题', async () => {
    const user = userEvent.setup()
    const historyLengthBefore = window.history.length

    const { services } = renderAccountsHarness({
      initialSearch: { channel: 'vivify', page_size: 20 },
    })

    const detailBtn = await screen.findByRole('button', {
      name: '查看 vivify-burst-02-长中文备注测试账号@demo.local 详情',
    })
    const list = screen.getByRole('region', { name: '账号列表内容' })
    list.scrollTop = 64
    expect(within(list).queryByText('acc-vvfy-02')).not.toBeInTheDocument()
    expect(detailBtn.textContent).toBe('') // 图标操作只通过可访问名称说明用途
    await user.click(detailBtn)

    const drawer = await screen.findByRole('dialog')
    expect(
      await within(drawer).findByText(/触发 Vivify 窗口限流/),
    ).toBeInTheDocument()
    expect(
      within(drawer).getAllByText('acc-vvfy-02').length,
    ).toBeGreaterThanOrEqual(1)
    expect(within(drawer).getByText(/冷却截止：/)).toBeInTheDocument()
    expect(within(drawer).getByText(/F0 样板仅展示脱敏只读信息/)).toBeInTheDocument()
    expect(window.history.length).toBe(historyLengthBefore)

    // 按 Esc 关闭后精准回焦到原行触发按钮
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(document.activeElement).toBe(detailBtn)
    expect(list.scrollTop).toBe(64)
    expect(window.history.length).toBe(historyLengthBefore)

    // 详情读取失败时显示行内错误与重试按钮，点击重试后恢复
    services.demoControls.armFailNext()
    const firstTrigger = screen.getByRole('button', {
      name: '查看 vivify-studio-01@demo.local 详情',
    })
    await user.click(firstTrigger)
    const errDrawer = await screen.findByRole('dialog')
    const errAlert = await within(errDrawer).findByRole('alert')
    expect(errAlert).toHaveTextContent('账号详情读取失败')
    await user.click(within(errAlert).getByRole('button', { name: '重试' }))
    expect(
      await within(errDrawer).findByText(/最近一次积分探测正常返回/),
    ).toBeInTheDocument()

    // 模拟原行消失后再按 Esc 关闭抽屉 -> 安全回焦至 #console-page-heading
    firstTrigger.remove()
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(document.activeElement).toBe(
      document.getElementById('console-page-heading'),
    )
  })

  it('首次失败绝不展示假零并支持重试恢复；刷新失败保留同范围旧数据并展示过期横幅', async () => {
    const user = userEvent.setup()
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    const services = createDemoServices(queryClient, {
      initialAuthenticated: true,
      normalDelayMs: 1,
    })
    services.demoControls.armFailNext()

    function FailHarness() {
      const [urlSearch, setUrlSearch] = useState<AccountsUrlSearch>({
        channel: 'vivify',
        page_size: 20,
      })
      return (
        <QueryClientProvider client={queryClient}>
          <ConsoleServicesProvider value={services}>
            <AccountsPage
              urlSearch={urlSearch}
              onUpdateUrlSearch={(next) => setUrlSearch(next)}
            />
          </ConsoleServicesProvider>
        </QueryClientProvider>
      )
    }

    render(<FailHarness />, { wrapper: TooltipProvider })

    // 首次失败：显示行内错误卡片 + 范围读取失败，绝无假零与空态框
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('账号列表读取失败')
    expect(screen.getByText('范围读取失败')).toBeInTheDocument()
    expect(screen.queryByText(/筛选 0/)).not.toBeInTheDocument()
    expect(screen.queryByText('没有符合条件的账号')).not.toBeInTheDocument()

    // 点击重试恢复成功
    await user.click(within(alert).getByRole('button', { name: '重试' }))
    expect(
      await screen.findByText('筛选 2 / 渠道 2 / 已选 0'),
    ).toBeInTheDocument()
    expect(
      screen.getByText('vivify-studio-01@demo.local'),
    ).toBeInTheDocument()

    // 刷新失败：保留已有 2 条记录与范围计数 + 展示过期横幅
    services.demoControls.armFailNext()
    await user.click(screen.getByRole('button', { name: '刷新账号列表' }))

    const staleBanner = await screen.findByRole('alert')
    expect(staleBanner).toHaveTextContent(
      '刷新失败，当前展示为上次缓存数据（可能已过期）',
    )
    expect(screen.getByText('筛选 2 / 渠道 2 / 已选 0')).toBeInTheDocument()
    expect(
      screen.getByText('vivify-studio-01@demo.local'),
    ).toBeInTheDocument()

    // 在过期横幅点击重试恢复正常，横幅消失
    await user.click(within(staleBanner).getByRole('button', { name: '重试' }))
    await waitFor(() => {
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    })
  })

  it('私有搜索与分组不进 URL，空结果居中且盒内零按钮，工具栏清除后恢复', async () => {
    const user = userEvent.setup()
    const { urlCalls } = renderAccountsHarness({
      initialSearch: { page_size: 20 },
    })

    expect(
      await screen.findByText('筛选 24 / 渠道 24 / 已选 0'),
    ).toBeInTheDocument()
    const callsBeforePrivate = urlCalls.length

    // 长中文分组筛选不写 URL
    await user.click(screen.getByRole('combobox', { name: '筛选分组' }))
    await user.click(
      screen.getByRole('option', { name: LONG_CHINESE_GROUP }),
    )
    expect(
      await screen.findByText('筛选 3 / 渠道 24 / 已选 0'),
    ).toBeInTheDocument()
    expect(urlCalls.length).toBe(callsBeforePrivate)

    // 搜索无匹配项 -> 出现居中空态且空态内部无任何按钮/链接
    const searchInput = screen.getByRole('textbox', { name: '搜索账号' })
    await user.type(searchInput, '不存在的关键词{Enter}')

    const emptyHeading = await screen.findByText('没有符合条件的账号')
    const emptyBox = emptyHeading.parentElement!
    expect(emptyBox).toHaveTextContent('请调整或清除上方筛选条件后重试')
    expect(within(emptyBox).queryAllByRole('button')).toHaveLength(0)
    expect(within(emptyBox).queryAllByRole('link')).toHaveLength(0)
    expect(urlCalls.length).toBe(callsBeforePrivate)

    // 从工具栏点击清除全部筛选恢复
    await user.click(screen.getByRole('button', { name: '清除全部筛选' }))
    expect(
      await screen.findByText('筛选 24 / 渠道 24 / 已选 0'),
    ).toBeInTheDocument()
  })

  it('移动端 <=640px 强制卡片不写桌面偏好；底部筛选面板取消丢弃草稿、应用一次生效、跨断点自动关闭', async () => {
    const user = userEvent.setup()
    viewport.setWidth(390)

    const { listSpy } = renderAccountsHarness({
      initialSearch: { page_size: 20 },
    })

    expect(
      await screen.findByText('筛选 24 / 渠道 24 / 已选 0'),
    ).toBeInTheDocument()
    // 移动端渲染卡片且不污染桌面偏好存储
    expect(
      document.querySelector('[data-card-density="single"]'),
    ).toBeInTheDocument()
    expect(window.localStorage.getItem('jm-f0:accounts-view-mode')).toBeNull()

    const queryCallsBeforeSheet = listSpy.mock.calls.length

    const canvas = screen.getByRole('main')
    canvas.scrollTop = 260
    // 打开底部筛选面板，修改草稿后点取消 -> 零额外查询，活跃条件未变
    await user.click(screen.getByRole('button', { name: '筛选' }))
    const sheet1 = await screen.findByRole('dialog')
    await user.click(
      within(sheet1).getByRole('combobox', { name: '移动端筛选渠道' }),
    )
    await user.click(screen.getByRole('option', { name: 'Vivify' }))
    await user.click(
      within(sheet1).getByRole('combobox', { name: '移动端筛选状态' }),
    )
    await user.click(screen.getByRole('option', { name: '限流' }))
    expect(listSpy.mock.calls.length).toBe(queryCallsBeforeSheet)

    await user.click(within(sheet1).getByRole('button', { name: '取消' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(listSpy.mock.calls.length).toBe(queryCallsBeforeSheet)
    expect(screen.getByText('筛选 24 / 渠道 24 / 已选 0')).toBeInTheDocument()

    expect(canvas.scrollTop).toBe(260)
    // 再次打开并点应用筛选 -> 一次性提交并得到 筛选 1 / 渠道 2 / 已选 0
    await user.click(screen.getByRole('button', { name: '筛选' }))
    const sheet2 = await screen.findByRole('dialog')
    await user.click(
      within(sheet2).getByRole('combobox', { name: '移动端筛选渠道' }),
    )
    await user.click(screen.getByRole('option', { name: 'Vivify' }))
    await user.click(
      within(sheet2).getByRole('combobox', { name: '移动端筛选状态' }),
    )
    await user.click(screen.getByRole('option', { name: '限流' }))
    await user.click(within(sheet2).getByRole('button', { name: '应用筛选' }))

    expect(
      await screen.findByText('筛选 1 / 渠道 2 / 已选 0'),
    ).toBeInTheDocument()
    expect(listSpy.mock.calls.length).toBe(queryCallsBeforeSheet + 1)
    expect(canvas.scrollTop).toBe(0)

    // 打开草稿并修改后将视口拉宽 >640px -> 自动关闭丢弃草稿并恢复桌面表格
    await user.click(screen.getByRole('button', { name: /^筛选/ }))
    const sheet3 = await screen.findByRole('dialog')
    await user.click(
      within(sheet3).getByRole('combobox', { name: '移动端筛选渠道' }),
    )
    await user.click(screen.getByRole('option', { name: 'ChatGPT' }))

    act(() => {
      viewport.setWidth(1280)
    })

    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    // 仍为 Vivify 限流条件，且桌面紧凑表格已自动恢复
    expect(screen.getByText('筛选 1 / 渠道 2 / 已选 0')).toBeInTheDocument()
    expect(screen.getByRole('table')).toBeInTheDocument()
  })

  it('中等窄屏 641–767px 隐藏分组列防挤压，且详情抽屉仍完整呈现长中文分组名', async () => {
    const user = userEvent.setup()
    viewport.setWidth(700)

    renderAccountsHarness({
      initialSearch: { channel: 'chatgpt', page_size: 20 },
    })

    expect(
      await screen.findByText('筛选 16 / 渠道 16 / 已选 0'),
    ).toBeInTheDocument()
    expect(screen.getByRole('table')).toBeInTheDocument()
    expect(
      screen.queryByRole('columnheader', { name: '分组' }),
    ).not.toBeInTheDocument()

    // 打开含长中文分组名的 acc-cgpt-03 详情抽屉，分组名完整可读
    await user.click(
      screen.getByRole('button', { name: '查看 cgpt-web-03@demo.local 详情' }),
    )
    const drawer = await screen.findByRole('dialog')
    expect(
      await within(drawer).findByText(LONG_CHINESE_GROUP),
    ).toBeInTheDocument()
  })

  it('首次慢读 150ms 内不闪骨架，150ms 后展现局部骨架并在数据到达后撤除', async () => {
    const { services, container } = renderAccountsHarness({
      initialSearch: { channel: 'vivify', page_size: 20 },
      slowDelayMs: 280,
    })
    services.demoControls.setMode('slow')

    // 触发慢读（重新用 slow 模式独立挂载，确保首次即慢读）
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    const slowServices = createDemoServices(queryClient, {
      initialAuthenticated: true,
      slowDelayMs: 260,
    })
    slowServices.demoControls.setMode('slow')

    const { container: slowContainer } = render(
      <QueryClientProvider client={queryClient}>
        <ConsoleServicesProvider value={slowServices}>
          <AccountsPage
            urlSearch={{ channel: 'vivify', page_size: 20 }}
            onUpdateUrlSearch={() => {}}
          />
        </ConsoleServicesProvider>
      </QueryClientProvider>,
      { wrapper: TooltipProvider },
    )

    // 初始 0ms：显示加载范围中，绝无骨架与假零
    expect(slowContainer.querySelectorAll('.console-skeleton')).toHaveLength(0)
    expect(screen.getAllByText('加载范围中…').length).toBeGreaterThanOrEqual(1)

    // 超过 150ms 后出现局部骨架
    await waitFor(
      () => {
        expect(
          slowContainer.querySelectorAll('.console-skeleton').length,
        ).toBeGreaterThan(0)
      },
      { timeout: 600 },
    )

    // 数据返回后骨架撤除
    await waitFor(
      () => {
        expect(slowContainer.querySelectorAll('.console-skeleton')).toHaveLength(
          0,
        )
      },
      { timeout: 1000 },
    )
    expect(container).toBeInTheDocument()
  })

  it('中文输入法组词期间不触发提前搜索，结束后按防抖或回车提交', async () => {
    const { listSpy } = renderAccountsHarness({
      initialSearch: { page_size: 20 },
    })

    expect(
      await screen.findByText('筛选 24 / 渠道 24 / 已选 0'),
    ).toBeInTheDocument()
    const callsBefore = listSpy.mock.calls.length

    const searchInput = screen.getByRole('textbox', { name: '搜索账号' })
    fireEvent.compositionStart(searchInput)
    fireEvent.change(searchInput, { target: { value: 'zhuli' } })
    fireEvent.keyDown(searchInput, { key: 'Enter' })

    // 组词期间即使超过 220ms 也不应发查询
    await new Promise((resolve) => setTimeout(resolve, 240))
    expect(listSpy.mock.calls.length).toBe(callsBefore)

    // 组词结束输入中文关键词后立即回车提交
    fireEvent.change(searchInput, { target: { value: '长中文备注' } })
    fireEvent.compositionEnd(searchInput)
    fireEvent.keyDown(searchInput, { key: 'Enter' })

    expect(
      await screen.findByText('筛选 1 / 渠道 24 / 已选 0'),
    ).toBeInTheDocument()
    expect(
      screen.getByText('vivify-burst-02-长中文备注测试账号@demo.local'),
    ).toBeInTheDocument()
  })

  it('支持 Shift 区间连选与越界页码 replace 回落至有效末页', async () => {
    const { urlCalls } = renderAccountsHarness({
      initialSearch: { page: 99, page_size: 20 },
    })

    // 越界页 99 通过 replace 回落至有效末页 2（显示 4 条）
    expect(await screen.findByText('第 21–24 条，共 24 条')).toBeInTheDocument()
    await waitFor(() => {
      expect(
        urlCalls.some(
          (call) =>
            call.next.page === 2 &&
            call.next.page_size === 20 &&
            call.options?.replace === true,
        ),
      ).toBe(true)
    })

    // Shift 连选第 1 行到第 3 行 -> 选中 3 条
    const checkboxes = screen
      .getAllByRole('checkbox')
      .filter((el) => el.getAttribute('aria-label')?.startsWith('选择账号 '))
    expect(checkboxes).toHaveLength(4)

    fireEvent.click(checkboxes[0]!)
    expect(screen.getByRole('status')).toHaveTextContent(
      '筛选 24 / 渠道 24 / 已选 1',
    )

    fireEvent.click(checkboxes[2]!, { shiftKey: true })
    expect(
      checkboxes.map((el) => el.getAttribute('data-state')),
    ).toEqual(['checked', 'checked', 'checked', 'unchecked'])
    expect(screen.getByRole('status')).toHaveTextContent(
      '筛选 24 / 渠道 24 / 已选 3',
    )
  })
})

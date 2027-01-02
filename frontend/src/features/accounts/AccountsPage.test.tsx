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
import {
  looksLikeCredentialString,
  projectAccountsListResponse,
} from '@/api/schemas'
import {
  ConsoleServiceError,
  type AccountListQuery,
  type AccountListResult,
  type AccountRecord,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import { createDemoServices } from '@/test/fixtures/mockConsoleServices'
import { LONG_CHINESE_GROUP } from '@/test/fixtures/dataset'
import { readAccountsPageSizePreference } from '@/lib/preferences'
import {
  clearAllConsoleHandoffsAndReturnState,
  consumeConsoleHandoff,
  consumeConsoleReturnSnapshot,
  saveConsoleReturnSnapshot,
  setConsoleHandoffSessionEpochReader,
} from '@/lib/consoleHandoff'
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
    expect(
      screen.queryByRole('radiogroup', { name: '桌面展示视图' }),
    ).not.toBeInTheDocument()
    list.scrollTop = 100
    await user.type(screen.getByRole('textbox', { name: '搜索账号' }), 'vvfy{Enter}')
    expect(list.scrollTop).toBe(0)
  })

  it('桌面端固定表格不渲染视图开关且不覆写历史偏好；变更条件/页码/页长清空选择、刷新缺行自动取交集', async () => {
    const user = userEvent.setup()
    window.localStorage.setItem('accounts-view-mode', 'single')

    const { services } = renderAccountsHarness({
      initialSearch: { channel: 'vivify', page_size: 20 },
    })

    // 桌面端始终固定渲染表格，无 [表|卡] 切换按钮，且不覆写历史 accounts-view-mode 键
    expect(
      await screen.findByText('筛选 2 / 渠道 2 / 已选 0'),
    ).toBeInTheDocument()
    expect(screen.getByRole('table')).toBeInTheDocument()
    expect(
      screen.queryByRole('radiogroup', { name: '桌面展示视图' }),
    ).not.toBeInTheDocument()
    expect(window.localStorage.getItem('accounts-view-mode')).toBe('single')
    expect(window.localStorage.getItem('jm-console:accounts-view-mode')).toBeNull()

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
    expect(bulkRegion).toHaveAttribute('data-slot', 'bulk-action-dock')
    expect(bulkRegion).toHaveTextContent(
      '本页已选 2 条（仅作用于当前页，不含渠道或全池）',
    )
    // 已淘汰常驻橙底「核对范围」废钮
    expect(
      within(bulkRegion).queryByRole('button', { name: '核对范围' }),
    ).not.toBeInTheDocument()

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
    expect(window.localStorage.getItem('jm-console:accounts-page-size')).toBe('50')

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

  it('详情抽屉零额外请求且不污染历史，Esc 精准回焦原行按钮，原行消失时回焦可见触发或标题', async () => {
    const user = userEvent.setup()
    const historyLengthBefore = window.history.length

    renderAccountsHarness({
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
    expect(within(drawer).getByText('触发上游限流冷却')).toBeInTheDocument()
    expect(
      within(drawer).getAllByText('acc-vvfy-02').length,
    ).toBeGreaterThanOrEqual(1)
    expect(within(drawer).getByText('不透明 ID')).toBeInTheDocument()
    expect(within(drawer).getByText('生图冷却截止')).toBeInTheDocument()
    expect(within(drawer).getByText('上传冷却截止')).toBeInTheDocument()
    expect(window.history.length).toBe(historyLengthBefore)

    // 按 Esc 关闭后精准回焦到原行触发按钮
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(document.activeElement).toBe(detailBtn)
    expect(list.scrollTop).toBe(64)
    expect(window.history.length).toBe(historyLengthBefore)

    // 打开首行后模拟本页全部行按钮消失，按 Esc 关闭抽屉 -> 安全回焦至 #console-page-heading
    const firstTrigger = screen.getByRole('button', {
      name: '查看 vivify-studio-01@demo.local 详情',
    })
    await user.click(firstTrigger)
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    firstTrigger.remove()
    detailBtn.remove()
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
    expect(window.localStorage.getItem('jm-console:accounts-view-mode')).toBeNull()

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

    // 初始 0ms：无骨架与假零（StatPills 接入 150ms 延迟骨架）
    expect(slowContainer.querySelectorAll('.console-skeleton')).toHaveLength(0)
    expect(
      slowContainer.querySelectorAll('[data-slot="stat-pill-skeleton"]'),
    ).toHaveLength(0)
    expect(screen.queryByText(/筛选 0/)).not.toBeInTheDocument()

    // 超过 150ms 后出现局部骨架（表体行骨架 + StatPills 胶囊骨架）
    await waitFor(
      () => {
        expect(
          slowContainer.querySelectorAll('.console-skeleton').length,
        ).toBeGreaterThan(0)
        expect(
          slowContainer.querySelectorAll('[data-slot="stat-pill-skeleton"]')
            .length,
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

function createMockRealAuth(): ConsoleAuthService {
  const session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 7,
    displayName: '管理员',
    version: '1.0.0',
    setup: { state: 'installed', database: null },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }
  return {
    getSession: () => session,
    subscribe: () => () => {},
    initialize: async () => session,
    recheckSetup: async () => session,
    recheckSession: async () => session,
    login: async () => session,
    logout: async () => ({ status: 'logged_out' }),
  }
}

function renderRealAccountsHarness(options: {
  initialSearch?: AccountsUrlSearch
  listAccounts: (
    query: AccountListQuery,
    signal?: AbortSignal,
  ) => Promise<AccountListResult>
  getAccountDetail?: ConsoleDataSource['getAccountDetail']
}) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  })
  const listSpy = vi.fn(options.listAccounts)
  const detailSpy = options.getAccountDetail
    ? vi.fn(options.getAccountDetail)
    : vi.fn(async () => {
        throw new Error('真实模式绝不应调用 getAccountDetail')
      })

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: async () => {
      throw new Error('unused')
    },
    getChannelCatalog: async () => {
      throw new Error('unused')
    },
    getOverviewCalls: async () => {
      throw new Error('unused')
    },
    listAccounts: listSpy,
    getAccountDetail: detailSpy,
  }
  const services = {
    auth: createMockRealAuth(),
    dataSource,
  }
  const urlCalls: Array<{
    next: AccountsUrlSearch
    options?: { replace?: boolean }
  }> = []

  function Harness() {
    const [urlSearch, setUrlSearch] = useState<AccountsUrlSearch>(
      () => options.initialSearch ?? { page_size: 20 },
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
    detailSpy,
    urlCalls,
  }
}

describe('AccountsPage F1 真实只读接入', () => {
  let viewport: ViewportController

  beforeEach(() => {
    window.localStorage.clear()
    viewport = installViewportMock(1280)
  })

  afterEach(() => {
    viewport.restore()
    vi.useRealTimers()
  })

  it('固定样本 Vivify 限流 1：展示 筛选 1 / 渠道 2 / 已选 0，打开详情 0 次额外请求，Esc 精准回焦触发按钮', async () => {
    const user = userEvent.setup()
    const vivifyLimited: AccountRecord = {
      id: 'acc-real-vvfy-02',
      identifier: 'vv***@vivify.example',
      channel: 'vivify',
      routeLine: 'vivify',
      status: 'limited',
      reasonCode: 'image_cooldown',
      statusSummary: '生图冷却中',
      statusReason: '账号正处于生图冷却窗口，冷却结束后自动恢复',
      groupId: 'grp-prod',
      group: '生产主力组',
      quota: {
        kind: 'numeric',
        unit: 'credits',
        remaining: 0,
        label: '0 积分',
      },
      lastCheckedAt: '2026-12-29T13:15:00.000Z',
      lastUsedAt: '2026-12-29T13:10:00.000Z',
      imageCooldownUntil: '2026-12-29T14:30:00.000Z',
      uploadCooldownUntil: null,
      dailyImageCount: 7,
    }

    const { listSpy, detailSpy } = renderRealAccountsHarness({
      initialSearch: { channel: 'vivify', status: 'limited', page_size: 20 },
      listAccounts: async () => ({
        items: [vivifyLimited],
        filteredTotal: 1,
        channelTotal: 2,
        totalAll: 24,
        page: 1,
        pageSize: 20,
        totalPages: 1,
        availableGroups: [
          { id: '__ungrouped__', name: '未分组' },
          { id: 'grp-prod', name: '生产主力组' },
        ],
        snapshotAt: '2026-12-29T13:20:00.000Z',
        summarySnapshotAt: '2026-12-29T13:20:00.000Z',
        summaryDegraded: false,
      }),
    })

    expect(
      await screen.findByText('筛选 1 / 渠道 2 / 已选 0'),
    ).toBeInTheDocument()
    const listCallsBeforeDetail = listSpy.mock.calls.length

    const triggerBtn = screen.getByRole('button', {
      name: '查看 vv***@vivify.example 详情',
    })
    await user.click(triggerBtn)

    const drawer = await screen.findByRole('dialog')
    expect(within(drawer).getByText('不透明 ID')).toBeInTheDocument()
    expect(within(drawer).queryByText('合成 ID')).not.toBeInTheDocument()
    expect(within(drawer).getByText('生图冷却截止')).toBeInTheDocument()
    expect(
      within(drawer).getByText('2026-12-29 22:30:00 (UTC+8)'),
    ).toBeInTheDocument()
    expect(within(drawer).getByText('上传冷却截止')).toBeInTheDocument()
    expect(within(drawer).getByText('无冷却')).toBeInTheDocument()
    expect(within(drawer).getByText('今日已生图')).toBeInTheDocument()
    expect(within(drawer).getByText('7 张')).toBeInTheDocument()
    expect(within(drawer).queryByText('近 24 小时调用')).not.toBeInTheDocument()
    expect(
      within(drawer).getByText(
        '当前数据源仅提供只读账号台账与诊断状态展示，未启用账号编辑、凭据查看与写操作能力。',
      ),
    ).toBeInTheDocument()
    expect(drawer.textContent).not.toContain('F0 样板')
    expect(drawer.textContent).not.toContain('合成账号')
    expect(drawer.textContent).not.toContain('F1 当前提供只读')
    expect(drawer.textContent).not.toContain('将在 F2')

    // 抽屉内仅允许只读导航/折叠诊断/复制/关闭控件，严禁出现任何写操作或探活按钮
    const drawerButtons = within(drawer).getAllByRole('button')
    const allowedReadOnlyLabels = new Set([
      '关闭弹窗',
      '上一条 (Alt+↑)',
      '下一条 (Alt+↓)',
      '复制诊断信息',
      '复制账号',
      '复制账号 ID',
    ])
    expect(
      drawerButtons.every((btn) => {
        if (btn.hasAttribute('aria-expanded')) return true
        const label = btn.getAttribute('aria-label') ?? btn.textContent?.trim()
        return Boolean(label && allowedReadOnlyLabels.has(label))
      }),
    ).toBe(true)
    expect(
      within(drawer).queryByRole('button', { name: /启用|禁用|解除冷却|刷新|删除|保存/ }),
    ).not.toBeInTheDocument()

    // 严守 0 次额外请求
    expect(detailSpy).toHaveBeenCalledTimes(0)
    expect(listSpy).toHaveBeenCalledTimes(listCallsBeforeDetail)

    // Esc 精准回焦原行触发按钮
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(document.activeElement).toBe(triggerBtn)
  })

  it('真实模式详情与卡片对未知时间/未知今日生图显示「不可用」，批量核对弹窗无 F0 样板/合成账号文案', async () => {
    const user = userEvent.setup()
    const unknownRecord: AccountRecord = {
      id: 'acc-real-cgpt-01',
      identifier: 'cg***@example.com',
      channel: 'chatgpt',
      routeLine: 'codex',
      status: 'limited',
      reasonCode: 'upload_cooldown',
      statusSummary: '上传冷却中',
      statusReason: '账号正处于参考图上传冷却窗口，冷却结束后自动恢复',
      groupId: null,
      group: '未分组',
      quota: {
        kind: 'unknown',
        unit: 'images_per_day',
        label: '未知',
      },
      lastCheckedAt: null,
      lastUsedAt: null,
      imageCooldownUntil: null,
      uploadCooldownUntil: '2026-12-29T15:00:00.000Z',
      dailyImageCount: null,
    }

    renderRealAccountsHarness({
      initialSearch: { page_size: 20 },
      listAccounts: async () => ({
        items: [unknownRecord],
        filteredTotal: 1,
        channelTotal: 1,
        totalAll: 1,
        page: 1,
        pageSize: 20,
        totalPages: 1,
        availableGroups: [{ id: '__ungrouped__', name: '未分组' }],
        snapshotAt: '2026-12-29T13:20:00.000Z',
      }),
    })

    expect(
      await screen.findByText('筛选 1 / 渠道 1 / 已选 0'),
    ).toBeInTheDocument()

    // 打开详情验证：uploadCooldownUntil 有值（UTC+8 可读）、imageCooldownUntil 无冷却、今日已生图/上次检测/最近使用均为「不可用」
    await user.click(
      screen.getByRole('button', { name: '查看 cg***@example.com 详情' }),
    )
    const drawer = await screen.findByRole('dialog')
    expect(
      within(drawer).getByText('2026-12-29 23:00:00 (UTC+8)'),
    ).toBeInTheDocument()
    expect(within(drawer).getByText('无冷却')).toBeInTheDocument()
    expect(within(drawer).getAllByText('不可用')).toHaveLength(3)
    expect(within(drawer).queryByText('暂无记录')).not.toBeInTheDocument()
    expect(within(drawer).queryByText('近 24 小时调用')).not.toBeInTheDocument()
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    // 勾选本行后呈现 BulkActionDock 浮岛，无「核对范围」废钮且无 F0 样板/合成账号残留
    await user.click(
      screen.getByRole('checkbox', { name: '选择账号 cg***@example.com' }),
    )
    const bulkBar = screen.getByRole('region', { name: '本页批量选择栏' })
    expect(bulkBar).toHaveAttribute('data-slot', 'bulk-action-dock')
    expect(bulkBar.textContent).not.toContain('F0 样板')
    expect(bulkBar.textContent).not.toContain('合成账号')
    expect(bulkBar.textContent).not.toContain('将在 F2')
    expect(
      within(bulkBar).queryByRole('button', { name: '核对范围' }),
    ).not.toBeInTheDocument()

    // 切至移动端（≤640px）自动渲染卡片流，上次检测时间 null 展示「上次检测 不可用」而非「上次检测 null」
    act(() => {
      viewport.setWidth(390)
    })
    expect(await screen.findByText('上次检测 不可用')).toBeInTheDocument()
    expect(screen.queryByText(/上次检测\s*null/)).not.toBeInTheDocument()
  })

  it('真实模式刷新后已打开详情行从当前页消失：自动关闭抽屉并回焦当前可见首个详情按钮（空页回焦页标题）', async () => {
    const user = userEvent.setup()
    const row1: AccountRecord = {
      id: 'acc-keep-01',
      identifier: 'keep***@example.com',
      channel: 'vivify',
      routeLine: 'vivify',
      status: 'normal',
      statusSummary: '正常可用',
      statusReason: '账号当前处于有效可用状态',
      groupId: null,
      group: '未分组',
      quota: { kind: 'numeric', unit: 'credits', remaining: 100, label: '100 积分' },
      lastCheckedAt: '2026-12-29T13:18:00.000Z',
      lastUsedAt: null,
      imageCooldownUntil: null,
      uploadCooldownUntil: null,
      dailyImageCount: 2,
    }
    const row2: AccountRecord = {
      ...row1,
      id: 'acc-drop-02',
      identifier: 'drop***@example.com',
      status: 'limited',
      statusSummary: '生图冷却中',
    }

    let stage: 'both' | 'only-first' | 'empty' = 'both'
    const { queryClient } = renderRealAccountsHarness({
      initialSearch: { page_size: 20 },
      listAccounts: async () => {
        const currentItems =
          stage === 'both' ? [row1, row2] : stage === 'only-first' ? [row1] : []
        return {
          items: currentItems,
          filteredTotal: currentItems.length,
          channelTotal: currentItems.length,
          totalAll: currentItems.length,
          page: 1,
          pageSize: 20,
          totalPages: 1,
          availableGroups: [{ id: '__ungrouped__', name: '未分组' }],
          snapshotAt: '2026-12-29T13:20:00.000Z',
        }
      },
    })

    const dropTrigger = await screen.findByRole('button', {
      name: '查看 drop***@example.com 详情',
    })
    await user.click(dropTrigger)
    expect(await screen.findByRole('dialog')).toBeInTheDocument()

    // 刷新后 row2 离开当前页、row1 仍存在 -> 自动关闭并回焦首个可见触发按钮 row1
    stage = 'only-first'
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ['accounts'] })
    })

    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    const keepTrigger = screen.getByRole('button', {
      name: '查看 keep***@example.com 详情',
    })
    expect(document.activeElement).toBe(keepTrigger)

    // 再次刷新使 row2 回归，抽屉绝不应自动重开
    stage = 'both'
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ['accounts'] })
    })
    await screen.findByRole('button', { name: '查看 drop***@example.com 详情' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    // 打开 row1 详情，刷新后整页为空 -> 自动关闭并安全回焦至 #console-page-heading
    await user.click(keepTrigger)
    expect(await screen.findByRole('dialog')).toBeInTheDocument()

    stage = 'empty'
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ['accounts'] })
    })
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(document.activeElement).toBe(
      document.getElementById('console-page-heading'),
    )
  })

  it('越界页码自动回落且同一筛选作用域最多 replace 回落一次（防后端总数持续缩小死循环）', async () => {
    let callCount = 0
    const { listSpy, urlCalls } = renderRealAccountsHarness({
      initialSearch: { page: 99, page_size: 20 },
      listAccounts: async (query) => {
        callCount += 1
        if (callCount === 1) {
          // 首次请求 page=99，返回 totalPages=3 且当页为空
          return {
            items: [],
            filteredTotal: 45,
            channelTotal: 45,
            totalAll: 45,
            page: query.page,
            pageSize: query.pageSize,
            totalPages: 3,
            availableGroups: [{ id: '__ungrouped__', name: '未分组' }],
            snapshotAt: '2026-12-29T13:20:00.000Z',
          }
        }
        // 回落到 page=3 时后端总数继续缩小为 totalPages=2
        return {
          items: [],
          filteredTotal: 35,
          channelTotal: 35,
          totalAll: 35,
          page: query.page,
          pageSize: query.pageSize,
          totalPages: 2,
          availableGroups: [{ id: '__ungrouped__', name: '未分组' }],
          snapshotAt: '2026-12-29T13:20:05.000Z',
        }
      },
    })

    // 应从 99 自动 replace 回落一次至 3
    await waitFor(() => {
      expect(urlCalls).toEqual([
        { next: { page: 3, page_size: 20 }, options: { replace: true } },
      ])
    })
    // 等待 page=3 响应落定
    expect(await screen.findByText('当前页无记录，共 35 条')).toBeInTheDocument()

    // 给异步效果一个观察窗口，确认不会再次自动回落到 page=2 造成循环
    await new Promise((resolve) => setTimeout(resolve, 40))
    expect(urlCalls).toHaveLength(1)
    expect(listSpy).toHaveBeenCalledTimes(2)
  })

  it('支持未分组 __ungrouped__ 选项选择与提交（桌面下拉 + 移动草稿面板），且绝不写入 URL', async () => {
    const user = userEvent.setup()
    const { listSpy, urlCalls } = renderRealAccountsHarness({
      initialSearch: { page_size: 20 },
      listAccounts: async (query) => ({
        items: [],
        filteredTotal: 0,
        channelTotal: 4,
        totalAll: 4,
        page: query.page,
        pageSize: query.pageSize,
        totalPages: 1,
        availableGroups: [
          { id: '__ungrouped__', name: '未分组' },
          { id: 'grp-vip', name: 'VIP 专享组' },
        ],
        snapshotAt: '2026-12-29T13:20:00.000Z',
      }),
    })

    expect(
      await screen.findByText('筛选 0 / 渠道 4 / 已选 0'),
    ).toBeInTheDocument()
    const urlCallsBefore = urlCalls.length

    await user.click(screen.getByRole('combobox', { name: '筛选分组' }))
    await user.click(screen.getByRole('option', { name: '未分组' }))

    await waitFor(() => {
      expect(listSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({ group: '__ungrouped__' }),
        expect.anything(),
      )
    })
    expect(urlCalls).toHaveLength(urlCallsBefore)
    expect(
      screen.getByRole('combobox', { name: '筛选分组' }),
    ).toHaveAttribute('title', '未分组')

    // 切至移动端，在底部筛选面板改选 VIP 专享组并应用，提交稳定 id 'grp-vip'
    act(() => {
      viewport.setWidth(390)
    })
    await user.click(screen.getByRole('button', { name: /^筛选/ }))
    const sheet = await screen.findByRole('dialog')
    await user.click(
      within(sheet).getByRole('combobox', { name: '移动端筛选分组' }),
    )
    await user.click(screen.getByRole('option', { name: 'VIP 专享组' }))
    await user.click(within(sheet).getByRole('button', { name: '应用筛选' }))

    await waitFor(() => {
      expect(listSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({ group: 'grp-vip' }),
        expect.anything(),
      )
    })
    expect(urlCalls).toHaveLength(urlCallsBefore)
  })

  it('summaryDegraded 为 true 或 channelTotal 为 null 时保留列表，统计胶囊显示「渠道 —」并附降级提示', async () => {
    const sampleItem: AccountRecord = {
      id: 'acc-degraded-01',
      identifier: 'de***@example.com',
      channel: 'igly',
      routeLine: 'igly',
      status: 'normal',
      statusSummary: '正常可用',
      statusReason: '账号当前处于有效可用状态',
      groupId: null,
      group: '未分组',
      quota: { kind: 'numeric', unit: 'credits', remaining: 50, label: '50 积分' },
      lastCheckedAt: null,
      lastUsedAt: null,
      imageCooldownUntil: null,
      uploadCooldownUntil: null,
      dailyImageCount: 0,
    }

    renderRealAccountsHarness({
      initialSearch: { channel: 'igly', page_size: 20 },
      listAccounts: async () => ({
        items: [sampleItem],
        filteredTotal: 1,
        channelTotal: null,
        totalAll: 10,
        page: 1,
        pageSize: 20,
        totalPages: 1,
        availableGroups: [{ id: '__ungrouped__', name: '未分组' }],
        snapshotAt: '2026-12-29T13:20:00.000Z',
        summarySnapshotAt: null,
        summaryDegraded: true,
      }),
    })

    await screen.findByText('筛选 1 / 渠道 — / 已选 0')
    const statusPill = screen.getByRole('status')
    expect(statusPill).toHaveTextContent('筛选 1 / 渠道 — / 已选 0')
    expect(statusPill).toHaveAttribute(
      'title',
      '渠道汇总暂不可用，不影响当前列表',
    )
    expect(screen.getByText('de***@example.com')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('疑似凭据搜索词触发校验错误时行内优雅提示，不泄露原关键词且保留渠道与状态筛选', async () => {
    const user = userEvent.setup()
    const fakeJwt =
      'eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJzZWNyZXQifQ.sig_do_not_leak'
    const validItem: AccountRecord = {
      id: 'acc-valid-01',
      identifier: 'ok***@example.com',
      channel: 'vivify',
      routeLine: 'vivify',
      status: 'limited',
      statusSummary: '触发限流',
      statusReason: '上游返回频率限制',
      groupId: null,
      group: '未分组',
      quota: { kind: 'numeric', unit: 'credits', remaining: 10, label: '10 积分' },
      lastCheckedAt: null,
      lastUsedAt: null,
      imageCooldownUntil: null,
      uploadCooldownUntil: null,
      dailyImageCount: 1,
    }

    const { queryClient, urlCalls } = renderRealAccountsHarness({
      initialSearch: { channel: 'vivify', status: 'limited', page_size: 20 },
      listAccounts: async (query) => {
        if (looksLikeCredentialString(query.search)) {
          throw new ConsoleServiceError({
            kind: 'validation',
            message:
              '不支持使用凭据或敏感令牌作为搜索关键词，请改用账号标识或分组名称。',
          })
        }
        return {
          items: [validItem],
          filteredTotal: 1,
          channelTotal: 2,
          totalAll: 10,
          page: 1,
          pageSize: 20,
          totalPages: 1,
          availableGroups: [{ id: '__ungrouped__', name: '未分组' }],
          snapshotAt: '2026-12-29T13:20:00.000Z',
        }
      },
    })

    expect(await screen.findByText('ok***@example.com')).toBeInTheDocument()
    const urlCallsBefore = urlCalls.length

    const searchInput = screen.getByRole('textbox', { name: '搜索账号' })
    await user.type(searchInput, `${fakeJwt}{Enter}`)

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('筛选条件未通过校验')
    expect(alert).toHaveTextContent('不支持使用凭据或敏感令牌作为搜索关键词')
    expect(alert.textContent).not.toContain(fakeJwt)

    // 原关键词绝不写入 URL、QueryKey 或 localStorage
    expect(urlCalls).toHaveLength(urlCallsBefore)
    const serializedKeys = JSON.stringify(
      queryClient.getQueryCache().getAll().map((q) => q.queryKey),
    )
    expect(serializedKeys).not.toContain(fakeJwt)
    expect(JSON.stringify(window.localStorage)).not.toContain(fakeJwt)

    // 点击「清空搜索」恢复列表且保持 vivify / limited 筛选不变
    await user.click(within(alert).getByRole('button', { name: '清空搜索' }))
    expect(await screen.findByText('ok***@example.com')).toBeInTheDocument()
    expect(screen.getByText('筛选 1 / 渠道 2 / 已选 0')).toBeInTheDocument()
  })

  it('真实后端含四类上游凭据响应经白名单投影后，DOM、QueryClient 缓存与 localStorage 均零凭据残留', async () => {
    const user = userEvent.setup()
    const secretAccess = 'at_secret_access_marker_9911'
    const secretRefresh = 'rt_secret_refresh_marker_9922'
    const secretCookie = '__Secure-next-auth.session-token=cookie_secret_9933; cf_clearance=cf_9933'
    const secretSession = 'sess_secret_token_marker_9944'
    const secretProxy = 'http://proxyuser:proxy_secret_9955@proxy.internal:8080'
    const secretRawErr = 'upstream 401 Bearer secret_error_marker_9966'
    const rawEmail = 'alice.operator@secret-corp.example'

    const rawBackendResponse = {
      items: [
        {
          id: 'acc-opaque-01',
          email: rawEmail,
          channel_id: 'chatgpt',
          source_type: 'codex',
          is_codex: true,
          effective_status: 'limited',
          reason_code: 'image_cooldown',
          enabled: true,
          group_id: 'grp-alpha',
          quota: 12,
          daily_image_count: 8,
          image_cooldown_until: '2026-12-29T14:45:00Z',
          upload_cooldown_until: null,
          last_remote_checked_at: '2026-12-29T13:15:00Z',
          last_used_at: '2026-12-29T13:12:00Z',
          // 四类上游原始凭据 + 代理与错误正文，均应被白名单投影彻底丢弃
          access_token: secretAccess,
          refresh_token: secretRefresh,
          cookie: secretCookie,
          session_token: secretSession,
          proxy_url: secretProxy,
          last_error: secretRawErr,
        },
      ],
      total: 1,
      all_total: 1,
      page: 1,
      page_size: 20,
      as_of: '2026-12-29T13:20:00Z',
    }

    const projected = projectAccountsListResponse(rawBackendResponse, {
      'grp-alpha': '核心生产组',
    })
    const mappedItems: AccountRecord[] = projected.items.map((item) => ({
      id: item.id,
      identifier: item.identifier,
      channel: item.channel,
      routeLine: item.routeLine,
      status: item.effectiveStatus,
      reasonCode: item.reasonCode,
      statusSummary: item.statusSummary,
      statusReason: item.statusReason,
      groupId: item.groupId,
      group: item.groupName,
      quota: item.quota,
      lastCheckedAt: item.lastCheckedAt,
      lastUsedAt: item.lastUsedAt,
      imageCooldownUntil: item.imageCooldownUntil,
      uploadCooldownUntil: item.uploadCooldownUntil,
      dailyImageCount: item.dailyImageCount,
      verificationRequired: item.verificationRequired,
    }))

    const { queryClient } = renderRealAccountsHarness({
      initialSearch: { page_size: 20 },
      listAccounts: async () => ({
        items: mappedItems,
        filteredTotal: projected.total,
        channelTotal: 1,
        totalAll: projected.allTotal,
        page: projected.page,
        pageSize: 20,
        totalPages: 1,
        availableGroups: [
          { id: '__ungrouped__', name: '未分组' },
          { id: 'grp-alpha', name: '核心生产组' },
        ],
        snapshotAt: projected.asOf,
      }),
    })

    // A06：已认证管理员台账默认展示完整非凭据邮箱原文，同时六类上游凭据/代理口令/原始错误 100% 剥离
    expect(await screen.findByText(rawEmail)).toBeInTheDocument()

    // 打开详情抽屉并核对完整邮箱与不透明 ID
    await user.click(
      screen.getByRole('button', { name: `查看 ${rawEmail} 详情` }),
    )
    const drawer = await screen.findByRole('dialog')
    expect(
      within(drawer).getAllByText('acc-opaque-01').length,
    ).toBeGreaterThanOrEqual(1)
    expect(within(drawer).getByText('8 张')).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    // 勾选后验证 BulkActionDock 浮岛出现且不含任何敏感凭据
    await user.click(
      screen.getByRole('checkbox', { name: `选择账号 ${rawEmail}` }),
    )
    expect(
      screen.getByRole('region', { name: '本页批量选择栏' }),
    ).toHaveAttribute('data-slot', 'bulk-action-dock')

    // 全量扫描 DOM、QueryClient 缓存与 localStorage，确保六类秘密零残留
    const domSnapshot = `${document.body.innerHTML}\n${document.body.textContent ?? ''}`
    const cacheSnapshot = JSON.stringify(
      queryClient.getQueryCache().getAll().map((q) => ({
        queryKey: q.queryKey,
        data: q.state.data,
        error: q.state.error,
      })),
    )
    const storageSnapshot = JSON.stringify(window.localStorage)

    for (const secret of [
      secretAccess,
      secretRefresh,
      secretCookie,
      secretSession,
      secretProxy,
      secretRawErr,
    ]) {
      expect(domSnapshot).not.toContain(secret)
      expect(cacheSnapshot).not.toContain(secret)
      expect(storageSnapshot).not.toContain(secret)
    }
  })

  it('DawmUI v4.4: 独立 StatPills（无勾选违例）、维护簇顺序（脱敏眼→刷新→列菜单）、表级脱敏、微复制、抽屉翻阅与空态保留表头', async () => {
    const user = userEvent.setup()
    const { container } = renderAccountsHarness({
      initialSearch: { channel: 'vivify', page_size: 20 },
    })

    await screen.findByText('筛选 2 / 渠道 2 / 已选 0')

    // 1. Row 2 Left 仅保留结果集 StatPills（筛选 / 渠道 2 枚，移除违例的「已选」胶囊）
    const pills = container.querySelectorAll('.dk-stat-pill')
    expect(pills).toHaveLength(2)
    expect(pills[0]?.textContent).toBe('筛选2')
    expect(pills[1]?.textContent).toBe('渠道2')

    // 2. Row 1 筛选激活态传递 data-filtered="true"
    expect(
      screen.getByRole('combobox', { name: '筛选渠道' }),
    ).toHaveAttribute('data-filtered', 'true')
    expect(
      screen.getByRole('combobox', { name: '筛选状态' }),
    ).not.toHaveAttribute('data-filtered', 'true')

    // 3. Row 2 Right 维护簇顺序：PrivacyToggleButton → RefreshIconButton → TableColumnMenu（无桌面 [表|卡] 切换）
    const maint = container.querySelector('.dk-toolbar-maint') as HTMLElement
    expect(maint).not.toBeNull()
    const privacyBtn = within(maint).getByRole('button', { name: '开启隐私脱敏' })
    const refreshBtn = within(maint).getByRole('button', { name: '刷新账号列表' })
    const colMenuBtn = within(maint).getByRole('button', { name: '自定义显示列' })
    expect(
      within(maint).queryByRole('radiogroup', { name: '桌面展示视图' }),
    ).not.toBeInTheDocument()
    expect(
      within(maint).queryByRole('radio', { name: '卡片' }),
    ).not.toBeInTheDocument()
    expect(
      Boolean(privacyBtn.compareDocumentPosition(refreshBtn) & Node.DOCUMENT_POSITION_FOLLOWING),
    ).toBe(true)
    expect(
      Boolean(refreshBtn.compareDocumentPosition(colMenuBtn) & Node.DOCUMENT_POSITION_FOLLOWING),
    ).toBe(true)

    // 4. 点击脱敏眼瞬间切换表级 data-privacy="masked"，标识单元格带 data-sensitive
    const listRegion = screen.getByRole('region', { name: '账号列表内容' })
    expect(listRegion).not.toHaveAttribute('data-privacy', 'masked')
    expect(listRegion.querySelectorAll('[data-sensitive]').length).toBe(2)
    expect(
      listRegion.querySelectorAll('[data-slot="micro-copy-button"]').length,
    ).toBe(2)

    await user.click(privacyBtn)
    expect(listRegion).toHaveAttribute('data-privacy', 'masked')
    expect(
      within(maint).getByRole('button', { name: '关闭隐私脱敏' }),
    ).toHaveAttribute('aria-pressed', 'true')
    await user.click(
      within(maint).getByRole('button', { name: '关闭隐私脱敏' }),
    )
    expect(listRegion).not.toHaveAttribute('data-privacy', 'masked')

    // 5. 展开公共 TableColumnMenu（自定义显示列）：验证锁定列（「账号」「操作」）与可切换列（「上次检测」）持久化
    await user.click(colMenuBtn)
    const menu = await screen.findByRole('dialog', { name: '自定义显示列' })
    expect(
      within(menu).getByRole('checkbox', { name: '账号' }),
    ).toBeDisabled()
    expect(
      within(menu).getByRole('checkbox', { name: '操作' }),
    ).toBeDisabled()
    expect(
      screen.getByRole('columnheader', { name: '上次检测' }),
    ).toBeInTheDocument()

    await user.click(within(menu).getByRole('checkbox', { name: '上次检测' }))
    expect(
      screen.queryByRole('columnheader', { name: '上次检测' }),
    ).not.toBeInTheDocument()
    expect(
      window.localStorage.getItem('jm-console:cols:accounts'),
    ).toContain('"lastCheckedAt":false')

    await user.click(within(menu).getByRole('button', { name: '恢复默认列' }))
    expect(
      screen.getByRole('columnheader', { name: '上次检测' }),
    ).toBeInTheDocument()
    expect(window.localStorage.getItem('jm-console:cols:accounts')).toBeNull()
    await user.keyboard('{Escape}')

    // 6. 详情抽屉本页连续翻阅（DrawerPagerNav 1/2 → 2/2 + Alt+↑/↓）与 CollapsibleErrorBar
    await user.click(
      screen.getByRole('button', { name: '查看 vivify-studio-01@demo.local 详情' }),
    )
    const drawer = await screen.findByRole('dialog')
    expect(
      within(drawer).getByText('1/2'),
    ).toBeInTheDocument()
    expect(
      within(drawer).getByRole('button', { name: '上一条 (Alt+↑)' }),
    ).toBeDisabled()
    await user.click(
      within(drawer).getByRole('button', { name: '下一条 (Alt+↓)' }),
    )
    expect(within(drawer).getByText('2/2')).toBeInTheDocument()
    expect(
      within(drawer).getByText('触发上游限流冷却'),
    ).toBeInTheDocument()
    expect(
      drawer.querySelector('[data-slot="collapsible-error-bar"]'),
    ).not.toBeNull()
    await user.keyboard('{Escape}')

    // 7. 空态保留表头并居中渲染 EmptyState variant="table"（零按钮、零虚线框）
    await user.type(
      screen.getByRole('textbox', { name: '搜索账号' }),
      '不存在的账号关键词{Enter}',
    )
    expect(await screen.findByText('没有符合条件的账号')).toBeInTheDocument()
    expect(
      screen.getByRole('columnheader', { name: '账号' }),
    ).toBeInTheDocument()
    const emptyEl = container.querySelector('[data-slot="empty-state"]')
    expect(emptyEl).toHaveAttribute('data-variant', 'table')
    expect(within(emptyEl as HTMLElement).queryAllByRole('button')).toHaveLength(0)
  })

  it('DawmUI v4.4: 真实分组数达到 8 项时，「全部分组」SearchableSelect 自动顶置内搜且不计公共全部项', async () => {
    const user = userEvent.setup()
    const eightGroups = Array.from({ length: 8 }, (_, idx) => ({
      id: `grp-0${idx + 1}`,
      name: `业务分组 ${idx + 1}`,
    }))
    renderRealAccountsHarness({
      initialSearch: { page_size: 20 },
      listAccounts: async (query) => ({
        items: [],
        filteredTotal: 0,
        channelTotal: 0,
        totalAll: 0,
        page: query.page,
        pageSize: query.pageSize,
        totalPages: 1,
        availableGroups: eightGroups,
        snapshotAt: '2026-12-29T13:20:00.000Z',
      }),
    })

    await screen.findByText('筛选 0 / 渠道 0 / 已选 0')
    await user.click(screen.getByRole('combobox', { name: '筛选分组' }))
    const searchBox = await screen.findByRole('textbox', { name: '搜索筛选分组' })
    expect(searchBox).toBeInTheDocument()
    await user.type(searchBox, '分组 8')
    expect(screen.getByRole('option', { name: '业务分组 8' })).toBeInTheDocument()
    expect(
      screen.queryByRole('option', { name: '业务分组 1' }),
    ).not.toBeInTheDocument()
  })

  it('C02 · A06：长短邮箱/缺邮箱/同名不同 ID 稳定渲染 52px 行高，连续切换隐私打码 10 次复制按钮不卸载且打码态仍复制完整邮箱', async () => {
    const user = userEvent.setup()
    const writeTextMock = vi.fn(async () => {})
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText: writeTextMock },
      configurable: true,
    })

    const longEmail =
      'very.long.operations.department.image.gateway.account.2026@enterprise-subdomain.example.com'
    const shortEmail = 'a@b.io'
    const dupEmail = 'shared.team@example.com'

    const projected = projectAccountsListResponse({
      items: [
        {
          id: 'acc-long-01',
          email: longEmail,
          channel_id: 'chatgpt',
          source_type: 'codex',
          effective_status: 'normal',
          enabled: true,
          quota: 10,
        },
        {
          id: 'acc-short-02',
          email: shortEmail,
          channel_id: 'chatgpt',
          source_type: 'web',
          effective_status: 'normal',
          enabled: true,
          quota: 5,
        },
        {
          id: 'acc-no-email-03',
          channel_id: 'vivify',
          source_type: 'vivify',
          effective_status: 'normal',
          enabled: true,
          remaining_credits: 20,
        },
        {
          id: 'acc-dup-04',
          email: dupEmail,
          channel_id: 'igly',
          source_type: 'igly',
          effective_status: 'normal',
          enabled: true,
          remaining_credits: 30,
        },
        {
          id: 'acc-dup-05',
          email: dupEmail,
          channel_id: 'igly',
          source_type: 'igly',
          effective_status: 'disabled',
          enabled: false,
          remaining_credits: 0,
        },
      ],
      total: 5,
      all_total: 5,
      page: 1,
      page_size: 20,
      as_of: '2026-12-29T13:20:00Z',
    })

    const records: AccountRecord[] = projected.items.map((item) => ({
      id: item.id,
      identifier: item.identifier,
      channel: item.channel,
      routeLine: item.routeLine,
      status: item.effectiveStatus,
      statusSummary: item.statusSummary,
      statusReason: item.statusReason,
      groupId: item.groupId,
      group: item.groupName,
      quota: item.quota,
      lastCheckedAt: item.lastCheckedAt,
      lastUsedAt: item.lastUsedAt,
      imageCooldownUntil: item.imageCooldownUntil,
      uploadCooldownUntil: item.uploadCooldownUntil,
      dailyImageCount: item.dailyImageCount,
    }))

    renderRealAccountsHarness({
      initialSearch: { page_size: 20 },
      listAccounts: async () => ({
        items: records,
        filteredTotal: 5,
        channelTotal: 5,
        totalAll: 5,
        page: 1,
        pageSize: 20,
        totalPages: 1,
        availableGroups: [{ id: '__ungrouped__', name: '未分组' }],
        snapshotAt: '2026-12-29T13:20:00Z',
      }),
    })

    // 1. 默认完整邮箱、缺邮箱回退安全不透明 ID、同名不同 ID 各自独立行且保持 h-[52px]
    expect(await screen.findByText(longEmail)).toBeInTheDocument()
    expect(screen.getByText(shortEmail)).toBeInTheDocument()
    expect(screen.getByText('acc-no-email-03')).toBeInTheDocument()
    expect(screen.getAllByText(dupEmail)).toHaveLength(2)

    const listRegion = screen.getByRole('region', { name: '账号列表内容' })
    const rows = listRegion.querySelectorAll('tbody tr[data-account-row]')
    expect(rows).toHaveLength(5)
    for (const row of rows) {
      expect(row.className).toContain('h-[52px]')
    }

    // 2. 连续切换打码 10 次：复制按钮数量始终恒定为 5（绝不卸载），打码开启态点击仍复制完整邮箱
    for (let i = 0; i < 10; i += 1) {
      const toggleBtn = screen.getByRole('button', {
        name: i % 2 === 0 ? '开启隐私脱敏' : '关闭隐私脱敏',
      })
      await user.click(toggleBtn)
      expect(
        listRegion.querySelectorAll('[data-slot="micro-copy-button"]'),
      ).toHaveLength(5)
    }

    // 再开启打码，验证 data-privacy="masked" 且点击复制按钮复制的是完整长邮箱原文
    await user.click(screen.getByRole('button', { name: '开启隐私脱敏' }))
    expect(listRegion).toHaveAttribute('data-privacy', 'masked')
    await user.click(screen.getByRole('button', { name: '复制账号 acc-long-01' }))
    expect(writeTextMock).toHaveBeenCalledWith(longEmail)
  })

  it('C03 C2 / W1：J05 返回 /accounts 时恢复分组递增 filterRevision 触发重查，并在存在侧栏 .console-scroll 时精准恢复 [data-slot="table-scroll"] 滚动位且跳过归零竞争', async () => {
    clearAllConsoleHandoffsAndReturnState()
    setConsoleHandoffSessionEpochReader(() => 7)

    // 预先保存来自 J05 的返回上下文（第 2 页 + 分组 grp-vip + 滚动位 340 + 目标容器 [data-slot="table-scroll"]）
    saveConsoleReturnSnapshot(
      '/accounts',
      {
        filters: {
          channel: 'chatgpt',
          status: 'normal',
          group: 'grp-vip',
        },
        page: 2,
        pageSize: 20,
        scrollTop: 340,
        scrollContainerSelector: '[data-slot="table-scroll"]',
      },
      { sessionEpoch: 7 },
    )

    // 模拟左侧导航栏先于主体挂载的 .console-scroll 容器，确保恢复绝不误选侧栏
    const sidebarNav = document.createElement('nav')
    sidebarNav.className = 'console-scroll'
    sidebarNav.scrollTop = 0
    document.body.prepend(sidebarNav)

    const receivedQueries: AccountListQuery[] = []
    const harness = renderRealAccountsHarness({
      initialSearch: { page_size: 20 },
      listAccounts: async (query) => {
        receivedQueries.push(query)
        return {
          items: [
            {
              id: `acc-${query.group}-p${query.page}`,
              identifier: `user-${query.group}-p${query.page}@example.com`,
              channel: query.channel === 'all' ? 'chatgpt' : query.channel,
              routeLine: 'codex',
              status: 'normal',
              statusSummary: '正常',
              statusReason: '',
              groupId: query.group === 'all' ? null : query.group,
              group: query.group === 'grp-vip' ? 'VIP 组' : '未分组',
              quota: { kind: 'numeric', value: 10, unit: 'images_per_day', label: '10 张/日' },
              lastCheckedAt: '2026-12-29T13:00:00Z',
              lastUsedAt: null,
              imageCooldownUntil: null,
              uploadCooldownUntil: null,
              dailyImageCount: 1,
            },
          ],
          filteredTotal: 40,
          channelTotal: 40,
          totalAll: 40,
          page: query.page,
          pageSize: query.pageSize,
          totalPages: 2,
          availableGroups: [
            { id: '__ungrouped__', name: '未分组' },
            { id: 'grp-vip', name: 'VIP 组' },
          ],
          snapshotAt: '2026-12-29T13:20:00Z',
        }
      },
    })

    // 1. C2：恢复分组时递增 filterRevision，触发携带 group='grp-vip'、channel='chatgpt'、page=2 的真实查询
    await screen.findByText('user-grp-vip-p2@example.com')
    const restoredQuery = receivedQueries.find(
      (q) =>
        q.channel === 'chatgpt' &&
        q.status === 'normal' &&
        q.group === 'grp-vip' &&
        q.page === 2,
    )
    expect(restoredQuery).toBeDefined()
    expect(restoredQuery?.filterRevision).toBeGreaterThan(0)

    // 2. W1：目标容器具备 data-slot="table-scroll" 且在目标数据就绪后精准恢复 scrollTop=340，侧栏 .console-scroll 保持 0
    const tableScroll = document.querySelector<HTMLElement>(
      '[data-slot="table-scroll"]',
    )
    expect(tableScroll).not.toBeNull()
    await waitFor(() => {
      expect(tableScroll!.scrollTop).toBe(340)
    })
    expect(sidebarNav.scrollTop).toBe(0)

    // 确认快照已被一次性消费
    expect(consumeConsoleReturnSnapshot('/accounts', { sessionEpoch: 7 })).toBeNull()

    harness.unmount()
    sidebarNav.remove()
    clearAllConsoleHandoffsAndReturnState()
  })

  it('C04 · J04：账号详情抽屉「查看全部请求」仅发布不透明 accountId 交接跳往 /logs，绝不传邮箱', async () => {
    clearAllConsoleHandoffsAndReturnState()
    const user = userEvent.setup()
    const onViewAccountCalls = vi.fn()
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    const secretEmail = 'j04-private-email@example.com'
    const sampleAccount: AccountRecord = {
      id: 'acc-opaque-j04-999',
      identifier: secretEmail,
      channel: 'chatgpt',
      routeLine: 'web',
      status: 'normal',
      statusSummary: '正常',
      statusReason: '',
      groupId: null,
      group: '未分组',
      quota: { kind: 'numeric', remaining: 12, unit: 'images_per_day', label: '12 张/日' },
      lastCheckedAt: '2026-12-29T13:00:00Z',
      lastUsedAt: null,
      imageCooldownUntil: null,
      uploadCooldownUntil: null,
      dailyImageCount: 2,
    }
    const dataSource: ConsoleDataSource = {
      mode: 'real',
      getAccountPoolSummary: async () => {
        throw new Error('unused')
      },
      getChannelCatalog: async () => {
        throw new Error('unused')
      },
      getOverviewCalls: async () => {
        throw new Error('unused')
      },
      listAccounts: async () => ({
        items: [sampleAccount],
        filteredTotal: 1,
        channelTotal: 1,
        totalAll: 1,
        page: 1,
        pageSize: 20,
        totalPages: 1,
        availableGroups: [{ id: '__ungrouped__', name: '未分组' }],
        snapshotAt: '2026-12-29T13:20:00Z',
      }),
    }

    render(
      <QueryClientProvider client={queryClient}>
        <ConsoleServicesProvider
          value={{ auth: createMockRealAuth(), dataSource }}
        >
          <TooltipProvider>
            <AccountsPage
              urlSearch={{ page_size: 20 }}
              onUpdateUrlSearch={vi.fn()}
              onViewAccountCalls={onViewAccountCalls}
            />
          </TooltipProvider>
        </ConsoleServicesProvider>
      </QueryClientProvider>,
    )

    const detailBtn = await screen.findByRole('button', {
      name: `查看 ${secretEmail} 详情`,
    })
    await user.click(detailBtn)
    const drawer = await screen.findByRole('dialog')
    const viewCallsBtn = within(drawer).getByTestId('account-view-all-calls')
    await user.click(viewCallsBtn)

    expect(onViewAccountCalls).toHaveBeenCalledWith('acc-opaque-j04-999')
    const handoff = consumeConsoleHandoff(['J04'], { sessionEpoch: 7 })
    expect(handoff?.payload).toEqual({
      flowId: 'J04',
      accountId: 'acc-opaque-j04-999',
    })
    expect(JSON.stringify(handoff)).not.toContain(secretEmail)
    clearAllConsoleHandoffsAndReturnState()
  })
})

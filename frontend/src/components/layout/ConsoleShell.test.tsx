import * as React from 'react'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type {
  AuthSession,
  ConsoleAuthService,
  ConsoleDataSource,
  DemoControlHandle,
  DemoControlState,
  DemoScenarioMode,
} from '@/contracts/console'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import { TooltipProvider } from '@/components/ui/tooltip'
import { resetThemeForTest } from '@/lib/theme'
import { ConsoleShell } from './ConsoleShell'

function createViewportController(initialMaxWidth960: boolean) {
  let matchesDrawer = initialMaxWidth960
  let matchesMobile = false
  let matchesShortHeight = false
  const drawerListeners = new Set<() => void>()
  const mobileListeners = new Set<() => void>()
  const shortHeightListeners = new Set<() => void>()

  const matchMediaMock = vi.fn().mockImplementation((query: string) => {
    const isDrawerQuery = query.includes('max-width: 960px')
    const isMobileQuery = query.includes('max-width: 640px')
    const isShortHeightQuery = query.includes('max-height: 400px')
    const listeners = isDrawerQuery
      ? drawerListeners
      : isMobileQuery
        ? mobileListeners
        : isShortHeightQuery
          ? shortHeightListeners
          : null
    return {
      get matches() {
        if (isDrawerQuery) return matchesDrawer
        if (isMobileQuery) return matchesMobile
        if (isShortHeightQuery) return matchesShortHeight
        return false
      },
      media: query,
      onchange: null,
      addListener: vi.fn(),
      removeListener: vi.fn(),
      addEventListener: (_event: string, listener: () => void) => {
        listeners?.add(listener)
      },
      removeEventListener: (_event: string, listener: () => void) => {
        listeners?.delete(listener)
      },
      dispatchEvent: vi.fn(),
    }
  })

  Object.defineProperty(window, 'matchMedia', {
    writable: true,
    configurable: true,
    value: matchMediaMock,
  })

  return {
    setDrawerViewport(next: boolean) {
      matchesDrawer = next
      act(() => drawerListeners.forEach((fn) => fn()))
    },
    setMobileViewport(next: boolean) {
      matchesMobile = next
      act(() => mobileListeners.forEach((fn) => fn()))
    },
    setShortHeightViewport(next: boolean) {
      matchesShortHeight = next
      act(() => shortHeightListeners.forEach((fn) => fn()))
    },
  }
}

function createMockServices(options?: {
  withDemoControls?: boolean
  withPasswordChange?: boolean
  serverVersion?: string
}): {
  services: ConsoleServices
  demoControls?: DemoControlHandle
} {
  const session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 1,
    displayName: options?.withDemoControls === false ? '管理员' : '管理员（模拟预览）',
    version: options?.serverVersion ?? __APP_VERSION__,
    isDemoPreview: options?.withDemoControls ?? true,
    setup: { state: 'installed', database: null },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }

  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: () => () => {},
    initialize: vi.fn().mockResolvedValue(session),
    recheckSetup: vi.fn().mockResolvedValue(session),
    recheckSession: vi.fn().mockResolvedValue(session),
    login: vi.fn().mockResolvedValue(session),
    logout: vi.fn().mockResolvedValue({ status: 'logged_out' as const }),
    ...(options?.withPasswordChange
      ? { changePassword: vi.fn().mockResolvedValue(undefined) }
      : {}),
  }

  const dataSource: ConsoleDataSource = {
    mode: options?.withDemoControls === false ? 'real' : 'demo',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    getAccountDetail: vi.fn(),
  }

  if (options?.withDemoControls === false) {
    return { services: { auth, dataSource } }
  }

  let controlState: DemoControlState = {
    mode: 'normal',
    failNextArmed: false,
    dropOneOnNextRefresh: false,
  }
  const controlListeners = new Set<() => void>()
  const notify = () => controlListeners.forEach((fn) => fn())

  const demoControls: DemoControlHandle = {
    getState: () => controlState,
    subscribe: (listener) => {
      controlListeners.add(listener)
      return () => {
        controlListeners.delete(listener)
      }
    },
    setMode: vi.fn((mode: DemoScenarioMode) => {
      controlState = {
        ...controlState,
        mode,
        failNextArmed: mode === 'fail-next',
      }
      notify()
    }),
    armFailNext: vi.fn(() => {
      controlState = {
        ...controlState,
        mode: 'fail-next',
        failNextArmed: true,
      }
      notify()
    }),
    armDropOneOnNextRefresh: vi.fn(() => {
      controlState = {
        ...controlState,
        dropOneOnNextRefresh: true,
      }
      notify()
    }),
    reset: vi.fn(() => {
      controlState = {
        mode: 'normal',
        failNextArmed: false,
        dropOneOnNextRefresh: false,
      }
      notify()
    }),
  }

  return {
    services: { auth, dataSource, demoControls },
    demoControls,
  }
}

function renderShell(
  ui: React.ReactElement,
  services: ConsoleServices,
) {
  return render(
    <ConsoleServicesProvider value={services}>
      <TooltipProvider delayDuration={0}>{ui}</TooltipProvider>
    </ConsoleServicesProvider>,
  )
}

describe('ConsoleShell / ThemeControl / ScenarioMenu', () => {
  beforeEach(() => {
    window.localStorage.clear()
    document.documentElement.classList.remove('dark', 'theme-transitioning')
    delete document.documentElement.dataset.theme
    resetThemeForTest()
    createViewportController(false)
  })

  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('桌面端渲染品牌、版本号、五条真实导航（概览/实时监控/账号管理/API 密钥/代理管理）、纯文本页头与面包屑', async () => {
    const user = userEvent.setup()
    const onNavigate = vi.fn()
    const onLogout = vi.fn()
    const { services } = createMockServices()

    renderShell(
      <ConsoleShell
        currentPath="/"
        pageTitle="概览"
        onNavigate={onNavigate}
        onLogout={onLogout}
        resolveHref={(to) => `/jovemage${to === '/' ? '/' : to}`}
      >
        <div>工作区正文</div>
      </ConsoleShell>,
      services,
    )

    const aside = screen.getByRole('complementary', { name: '主导航' })
    expect(within(aside).getByText('JoveMage')).toBeInTheDocument()
    expect(within(aside).getByText(`v${__APP_VERSION__}`)).toBeInTheDocument()

    const nav = screen.getByRole('navigation', { name: '控制台导航' })
    const links = within(nav).getAllByRole('link')
    expect(links).toHaveLength(5)
    expect(links[0]).toHaveAttribute('aria-current', 'page')
    expect(links[0]).toHaveAttribute('href', '/jovemage/')
    expect(links[0]).toHaveAccessibleName('概览')
    expect(links[1]).toHaveAttribute('href', '/jovemage/monitor')
    expect(links[1]).toHaveAccessibleName('实时监控')
    expect(links[2]).toHaveAttribute('href', '/jovemage/accounts')
    expect(links[2]).toHaveAccessibleName('账号管理')
    expect(links[3]).toHaveAttribute('href', '/jovemage/keys')
    expect(links[3]).toHaveAccessibleName('API 密钥')
    expect(links[4]).toHaveAttribute('href', '/jovemage/proxy')
    expect(links[4]).toHaveAccessibleName('代理管理')

    const heading = screen.getByRole('heading', { level: 1, name: '概览' })
    expect(heading).toHaveAttribute('id', 'console-page-heading')
    expect(heading).toHaveAttribute('tabindex', '-1')

    const breadcrumb = screen.getByRole('navigation', { name: '面包屑' })
    expect(within(breadcrumb).getByText('JoveMage')).toBeInTheDocument()
    expect(within(breadcrumb).getByText('概览')).toBeInTheDocument()

    await user.click(links[1]!)
    expect(onNavigate).toHaveBeenCalledWith('/monitor')

    await user.click(links[2]!)
    expect(onNavigate).toHaveBeenCalledWith('/accounts')

    await user.click(links[3]!)
    expect(onNavigate).toHaveBeenCalledWith('/keys')

    await user.click(links[4]!)
    expect(onNavigate).toHaveBeenCalledWith('/proxy')

    expect(screen.queryByRole('button', { name: '退出登录' })).not.toBeInTheDocument()
    const admin = screen.getByRole('button', { name: '管理员菜单' })
    await user.click(admin)
    const menu = screen.getByRole('dialog', { name: '管理员菜单' })
    expect(within(menu).getByText(`v${__APP_VERSION__}`)).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await waitFor(() => expect(admin).toHaveFocus())
    await user.click(admin)
    await user.click(screen.getByRole('button', { name: '退出登录' }))
    expect(onLogout).toHaveBeenCalledTimes(1)
  })

  it('/keys 继承固定列表桌面滚动并在 <=640px 或高度 <=400px 切单画布，/keys 与 /proxy 激活态正确', () => {
    const viewport = createViewportController(false)
    const { services } = createMockServices()

    const { rerender } = renderShell(
      <ConsoleShell
        currentPath="/keys"
        pageTitle="API 密钥"
        onNavigate={vi.fn()}
        onLogout={vi.fn()}
      >
        <section>密钥表体和分页</section>
      </ConsoleShell>,
      services,
    )

    const nav = screen.getByRole('navigation', { name: '控制台导航' })
    expect(within(nav).getByRole('link', { name: 'API 密钥' })).toHaveAttribute(
      'aria-current',
      'page',
    )
    expect(
      within(nav).getByRole('link', { name: '代理管理' }),
    ).not.toHaveAttribute('aria-current')

    const main = screen.getByRole('main')
    const contentWrap = screen.getByText('密钥表体和分页').parentElement
    expect(main).toHaveClass('flex', 'flex-col', 'min-h-0', 'overflow-hidden')
    expect(contentWrap).toHaveClass(
      'flex',
      'flex-col',
      'flex-1',
      'min-h-0',
      'overflow-hidden',
    )

    // 641–960px 抽屉模式下仍保持固定表体滚动
    viewport.setDrawerViewport(true)
    expect(main).toHaveClass('overflow-hidden')
    expect(contentWrap).toHaveClass('overflow-hidden')

    // <=640px 切换单画布卡片流滚动
    viewport.setMobileViewport(true)
    expect(main).toHaveClass('overflow-y-auto')
    expect(contentWrap).not.toHaveClass('overflow-hidden')

    // 恢复宽度，切换高度 <=400px 短横屏同样退为单画布滚动
    viewport.setMobileViewport(false)
    expect(main).toHaveClass('overflow-hidden')
    viewport.setShortHeightViewport(true)
    expect(main).toHaveClass('overflow-y-auto')
    expect(contentWrap).not.toHaveClass('overflow-hidden')

    viewport.setShortHeightViewport(false)
    viewport.setDrawerViewport(false)
    expect(main).toHaveClass('overflow-hidden')

    // /proxy 使用正常单画布滚动且导航激活态切至「代理管理」
    rerender(
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <ConsoleShell
            currentPath="/proxy"
            pageTitle="代理管理"
            onNavigate={vi.fn()}
            onLogout={vi.fn()}
          >
            <section>代理工作区</section>
          </ConsoleShell>
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    const updatedNav = screen.getByRole('navigation', { name: '控制台导航' })
    expect(
      within(updatedNav).getByRole('link', { name: '代理管理' }),
    ).toHaveAttribute('aria-current', 'page')
    expect(
      within(updatedNav).getByRole('link', { name: 'API 密钥' }),
    ).not.toHaveAttribute('aria-current')
    expect(screen.getByRole('main')).toHaveClass('overflow-y-auto')
  })

  it('账号页在 641–960px 抽屉下仍锁定画布，只有手机改回整页滚动', () => {
    const viewport = createViewportController(false)
    const { services } = createMockServices()
    renderShell(
      <ConsoleShell currentPath="/accounts" pageTitle="账号管理" onNavigate={vi.fn()} onLogout={vi.fn()}>
        <section>表体和分页</section>
      </ConsoleShell>,
      services,
    )
    const main = screen.getByRole('main')
    const parent = screen.getByText('表体和分页').parentElement
    expect(main).toHaveClass('flex', 'flex-col', 'min-h-0', 'overflow-hidden')
    expect(screen.getByRole('heading').parentElement).toHaveClass('shrink-0')
    viewport.setDrawerViewport(true)
    expect(main).toHaveClass('overflow-hidden')
    expect(parent).toHaveClass('flex', 'flex-col', 'flex-1', 'min-h-0', 'overflow-hidden')
    viewport.setMobileViewport(true)
    expect(main).toHaveClass('overflow-y-auto')
    expect(parent).not.toHaveClass('overflow-hidden')
    viewport.setMobileViewport(false)
    expect(main).not.toHaveClass('overflow-y-auto')
    expect(parent).toHaveClass('overflow-hidden')
  })

  it('概览在内容和视口变化时按 1.6 屏切换滑条，不禁止短页滚动', () => {
    let measure!: () => void
    const observed = new Set<Element>()
    vi.stubGlobal('ResizeObserver', class {
      constructor(callback: () => void) { measure = callback }
      observe(el: Element) { observed.add(el) }
      disconnect() { observed.clear() }
    })
    const { services } = createMockServices()
    const { unmount } = renderShell(
      <ConsoleShell currentPath="/" pageTitle="概览" onNavigate={vi.fn()} onLogout={vi.fn()}>
        <section>动态内容</section>
      </ConsoleShell>,
      services,
    )
    const main = screen.getByRole('main')
    expect(observed.has(main)).toBe(true)
    expect(observed.has(screen.getByText('动态内容').parentElement!)).toBe(true)
    let height = 800
    Object.defineProperties(main, {
      clientHeight: { value: 500 },
      scrollHeight: { get: () => height },
    })
    act(() => measure())
    expect(main).toHaveClass('overflow-y-auto', '[scrollbar-width:none]')
    height = 801
    act(() => measure())
    expect(main).toHaveClass('overflow-y-auto', 'console-scroll')
    expect(main).not.toHaveClass('[scrollbar-width:none]')
    height = 600
    act(() => measure())
    expect(main).toHaveClass('overflow-y-auto', '[scrollbar-width:none]')
    unmount()
    expect(observed.size).toBe(0)
  })

  it('侧栏折叠读写隔离偏好键，且切换窄屏不覆盖桌面折叠偏好', async () => {
    const user = userEvent.setup()
    const viewport = createViewportController(false)
    window.localStorage.setItem('sidebar-collapsed', 'true')
    const { services } = createMockServices()

    renderShell(
      <ConsoleShell
        currentPath="/accounts"
        pageTitle="账号管理"
        onNavigate={vi.fn()}
        onLogout={vi.fn()}
      >
        <div>账号内容</div>
      </ConsoleShell>,
      services,
    )

    // 初始识别历史折叠键且不改写旧键
    const aside = screen.getByRole('complementary', { name: '主导航' })
    expect(aside).toHaveAttribute('data-collapsed', 'true')
    expect(window.localStorage.getItem('jm-f0:sidebar-collapsed')).toBeNull()
    expect(window.localStorage.getItem('sidebar-collapsed')).toBe('true')

    // 主动展开：写入隔离键 jm-f0:sidebar-collapsed='false'，保留旧键不动
    const toggle = screen.getByRole('button', { name: '展开侧栏' })
    const nav = within(aside).getByRole('navigation')
    expect(toggle).toHaveClass('size-9')
    expect(nav).toHaveClass('gap-0.5', 'py-2')
    for (const link of within(nav).getAllByRole('link')) expect(link).toHaveClass('h-9', 'w-9')
    await user.click(toggle)
    expect(toggle).toHaveFocus()
    expect(toggle).toHaveClass('size-[30px]')
    expect(nav).toHaveClass('gap-0.5', 'py-2')
    for (const link of within(nav).getAllByRole('link')) expect(link).toHaveClass('h-9')
    expect(aside).toHaveAttribute('data-collapsed', 'false')
    expect(window.localStorage.getItem('jm-f0:sidebar-collapsed')).toBe('false')
    expect(window.localStorage.getItem('sidebar-collapsed')).toBe('true')

    // 主动收起：写入 'true'
    await user.click(screen.getByRole('button', { name: '收起侧栏' }))
    expect(aside).toHaveAttribute('data-collapsed', 'true')
    expect(window.localStorage.getItem('jm-f0:sidebar-collapsed')).toBe('true')

    // 缩至 <=960px 窄屏：隐藏桌面侧栏、出现抽屉触发钮，且绝不改写桌面折叠偏好
    const setItemSpy = vi.spyOn(Storage.prototype, 'setItem')
    viewport.setDrawerViewport(true)
    expect(screen.queryByRole('complementary', { name: '主导航' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: '打开导航菜单' })).toBeInTheDocument()
    expect(setItemSpy).not.toHaveBeenCalled()

    // 恢复桌面宽度后，保持原折叠态
    viewport.setDrawerViewport(false)
    expect(
      screen.getByRole('complementary', { name: '主导航' }),
    ).toHaveAttribute('data-collapsed', 'true')
    expect(window.localStorage.getItem('jm-f0:sidebar-collapsed')).toBe('true')
  })

  it('窄屏（<=960px）导航抽屉支持打开、跳转关闭与 Esc 关闭回焦', async () => {
    const user = userEvent.setup()
    createViewportController(true)
    const onNavigate = vi.fn()
    const { services } = createMockServices()

    renderShell(
      <ConsoleShell
        currentPath="/"
        pageTitle="概览"
        onNavigate={onNavigate}
        onLogout={vi.fn()}
      >
        <div>内容</div>
      </ConsoleShell>,
      services,
    )

    const menuButton = screen.getByRole('button', { name: '打开导航菜单' })
    await user.click(menuButton)

    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('JoveMage')).toBeInTheDocument()
    expect(within(dialog).getByText(`v${__APP_VERSION__}`)).toBeInTheDocument()
    expect(within(dialog).getByRole('link', { name: '概览' })).toHaveAttribute(
      'aria-current',
      'page',
    )

    // 按 Esc 关闭并回焦触发按钮
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(menuButton).toHaveFocus()

    // 重新打开并点击导航项，触发跳转并自动关闭抽屉
    await user.click(menuButton)
    const accountsLink = within(screen.getByRole('dialog')).getByRole('link', {
      name: '账号管理',
    })
    await user.click(accountsLink)
    expect(onNavigate).toHaveBeenCalledWith('/accounts')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
  })

  it('单键直切明暗传递点击坐标，管理员菜单可跟随系统并回焦', async () => {
    const user = userEvent.setup()
    const { services } = createMockServices()

    const animateMock = vi.fn()
    const originalAnimate = document.documentElement.animate
    document.documentElement.animate = animateMock
    const startViewTransitionMock = vi.fn((cb: () => void) => {
      cb()
      return {
        ready: Promise.resolve(),
        finished: Promise.resolve(),
      }
    })
    Object.defineProperty(document, 'startViewTransition', {
      writable: true,
      configurable: true,
      value: startViewTransitionMock,
    })

    try {
      renderShell(
        <ConsoleShell
          currentPath="/"
          pageTitle="概览"
          onNavigate={vi.fn()}
          onLogout={vi.fn()}
        >
          <div>内容</div>
        </ConsoleShell>,
        services,
      )

      // 新访客默认暗色
      expect(document.documentElement.classList.contains('dark')).toBe(true)

      // 快速切浅色并携带点击坐标触发 View Transitions 圆形扩散
      const quickToggle = screen.getByRole('button', {
        name: '切换到暖棉纸浅色主题',
      })
      fireEvent.click(quickToggle, { clientX: 1120, clientY: 28 })
      expect(document.documentElement.classList.contains('dark')).toBe(false)
      expect(window.localStorage.getItem('jm-f0:theme-mode')).toBe('light')
      expect(startViewTransitionMock).toHaveBeenCalledTimes(1)
      await waitFor(() => {
        expect(animateMock).toHaveBeenCalledWith(
          expect.objectContaining({
            clipPath: [
              'circle(0px at 1120px 28px)',
              expect.stringContaining('at 1120px 28px)'),
            ],
          }),
          expect.objectContaining({
            pseudoElement: '::view-transition-new(root)',
          }),
        )
      })

      expect(screen.queryByRole('button', { name: '选择主题模式' })).not.toBeInTheDocument()
      const admin = screen.getByRole('button', { name: '管理员菜单' })
      await user.click(admin)
      await user.click(screen.getByRole('button', { name: '跟随系统', pressed: false }))
      expect(window.localStorage.getItem('jm-f0:theme-mode')).toBe('system')
      await waitFor(() => expect(admin).toHaveFocus())
      await user.click(admin)
      expect(screen.getByRole('button', { name: '跟随系统', pressed: true })).toBeInTheDocument()
      await user.keyboard('{Escape}')
      // 测试环境不匹配 prefers-color-scheme: light，跟随系统后解析为暗色。
      expect(document.documentElement).toHaveClass('dark')
      await user.click(screen.getByRole('button', { name: '切换到暖棉纸浅色主题' }))
      expect(window.localStorage.getItem('jm-f0:theme-mode')).toBe('light')
      await user.click(screen.getByRole('button', { name: '切换到黑曜石暗色主题' }))
      expect(window.localStorage.getItem('jm-f0:theme-mode')).toBe('dark')
      expect(document.documentElement.classList.contains('dark')).toBe(true)
    } finally {
      document.documentElement.animate = originalAnimate
      Reflect.deleteProperty(document, 'startViewTransition')
    }
  })

  it('ScenarioMenu 仅在注入 demoControls 时显示，并可控制慢读/失败/缺行与恢复默认', async () => {
    const user = userEvent.setup()

    // 未提供 demoControls 时完全不渲染
    const withoutDemo = createMockServices({ withDemoControls: false })
    const { unmount } = renderShell(
      <ConsoleShell
        currentPath="/"
        pageTitle="概览"
        onNavigate={vi.fn()}
        onLogout={vi.fn()}
      >
        <div>内容</div>
      </ConsoleShell>,
      withoutDemo.services,
    )
    expect(screen.queryByText('模拟预览')).not.toBeInTheDocument()
    unmount()

    // 提供 demoControls 时完整可操作
    const { services, demoControls } = createMockServices({
      withDemoControls: true,
    })
    renderShell(
      <ConsoleShell
        currentPath="/"
        pageTitle="概览"
        onNavigate={vi.fn()}
        onLogout={vi.fn()}
      >
        <div>内容</div>
      </ConsoleShell>,
      services,
    )

    const trigger = screen.getByRole('button', { name: /模拟预览场景设置/ })
    await user.click(trigger)

    expect(screen.getByText(/本地合成数据/)).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: /慢速读取/ }))
    expect(demoControls?.setMode).toHaveBeenCalledWith('slow')

    await user.click(screen.getByRole('button', { name: /下一次读取失败/ }))
    expect(demoControls?.armFailNext).toHaveBeenCalledTimes(1)

    await user.click(screen.getByRole('button', { name: /下次刷新模拟缺行/ }))
    expect(demoControls?.armDropOneOnNextRefresh).toHaveBeenCalledTimes(1)

    await user.click(screen.getByRole('button', { name: /默认正常/ }))
    expect(demoControls?.setMode).toHaveBeenCalledWith('normal')
    expect(trigger).toHaveAccessibleName(/当前状态：下次缺行/)

    await user.click(screen.getByRole('button', { name: '恢复默认' }))
    expect(demoControls?.reset).toHaveBeenCalledTimes(1)
    expect(trigger).toHaveAccessibleName(/当前状态：默认正常/)
    await user.keyboard('{Escape}')
    await waitFor(() => expect(trigger).toHaveFocus())
  })

  it('真实模式管理员菜单展示修改密码入口与服务端版本号，并打开改密对话框', async () => {
    const user = userEvent.setup()
    const onPasswordChanged = vi.fn()
    const { services } = createMockServices({
      withDemoControls: false,
      withPasswordChange: true,
      serverVersion: '1.2.3',
    })

    renderShell(
      <ConsoleShell
        currentPath="/"
        pageTitle="概览"
        onNavigate={vi.fn()}
        onLogout={vi.fn()}
        onPasswordChanged={onPasswordChanged}
      >
        <div>内容</div>
      </ConsoleShell>,
      services,
    )

    expect(screen.getByText('v1.2.3')).toBeInTheDocument()
    expect(screen.queryByText('模拟预览')).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: '管理员菜单' }))
    const changePwBtn = await screen.findByRole('button', { name: '修改密码' })
    await user.click(changePwBtn)

    expect(
      await screen.findByRole('heading', { name: '修改管理员密码' }),
    ).toBeInTheDocument()
  })
})

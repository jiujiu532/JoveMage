import * as React from 'react'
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
import type {
  AuthSession,
  ConsoleAuthService,
  ConsoleDataSource,
} from '@/contracts/console'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import { TooltipProvider } from '@/components/ui/tooltip'
import { FONT_PRESET_STORAGE_KEY, resetFontPresetForTest } from '@/lib/font'
import {
  createConsoleNavRegistry,
  createFullV1ConsoleNavRegistry,
} from '@/lib/navRegistry'
import { resetThemeForTest } from '@/lib/theme'
import { ConsoleShell, type ConsoleNavPath } from './ConsoleShell'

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
  withPasswordChange?: boolean
  serverVersion?: string
}): { services: ConsoleServices } {
  const session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 1,
    displayName: '管理员',
    version: options?.serverVersion ?? __APP_VERSION__,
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
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    getAccountDetail: vi.fn(),
  }

  return { services: { auth, dataSource } }
}

function renderShell(ui: React.ReactElement, services: ConsoleServices) {
  return render(
    <ConsoleServicesProvider value={services}>
      <TooltipProvider delayDuration={0}>{ui}</TooltipProvider>
    </ConsoleServicesProvider>,
  )
}

describe('ConsoleShell / ThemeControl / CommandPalette / ShortcutsHelp', () => {
  beforeEach(() => {
    window.localStorage.clear()
    document.documentElement.classList.remove('dark', 'theme-transitioning')
    delete document.documentElement.dataset.theme
    resetThemeForTest()
    resetFontPresetForTest()
    createViewportController(false)
  })

  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('桌面端渲染品牌、版本号、按新 IA 全量开放的 5 组 13 条导航、纯文本页头与面包屑，且无任何模拟预览或空壳入口', async () => {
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

    expect(screen.queryByText(/模拟预览/)).not.toBeInTheDocument()

    const aside = screen.getByRole('complementary', { name: '主导航' })
    const brandText = within(aside).getByText('JoveMage')
    expect(brandText).toBeInTheDocument()
    expect(brandText).toHaveClass('shrink-0')
    expect(brandText).not.toHaveClass('truncate')
    expect(within(aside).getByText(`v${__APP_VERSION__}`)).toBeInTheDocument()

    const nav = screen.getByRole('navigation', { name: '控制台导航' })
    const monitorGroup = within(nav).getByRole('group', { name: '监控' })
    const resourceGroup = within(nav).getByRole('group', { name: '资源' })
    const mediaGroup = within(nav).getByRole('group', { name: '图片' })
    const opsGroup = within(nav).getByRole('group', { name: '运维' })
    const systemGroup = within(nav).getByRole('group', { name: '系统' })

    expect(
      within(monitorGroup)
        .getAllByRole('link')
        .map((el) => el.getAttribute('aria-label')),
    ).toEqual(['概览', '实时监控'])
    expect(
      within(resourceGroup)
        .getAllByRole('link')
        .map((el) => el.getAttribute('aria-label')),
    ).toEqual(['账号管理', 'API 密钥', '代理管理'])
    expect(
      within(mediaGroup)
        .getAllByRole('link')
        .map((el) => el.getAttribute('aria-label')),
    ).toEqual(['图片管理', '存储管理'])
    expect(
      within(opsGroup)
        .getAllByRole('link')
        .map((el) => el.getAttribute('aria-label')),
    ).toEqual(['调用日志', '任务日志', '单图检测'])
    expect(
      within(systemGroup)
        .getAllByRole('link')
        .map((el) => el.getAttribute('aria-label')),
    ).toEqual(['系统设置', '备份恢复', '接口文档'])

    const links = within(nav).getAllByRole('link')
    expect(links).toHaveLength(13)
    expect(links[0]).toHaveAttribute('aria-current', 'page')
    expect(links[0]).toHaveAttribute('href', '/jovemage/')
    expect(links[1]).toHaveAttribute('href', '/jovemage/monitor')
    expect(links[2]).toHaveAttribute('href', '/jovemage/accounts')
    expect(links[3]).toHaveAttribute('href', '/jovemage/keys')
    expect(links[4]).toHaveAttribute('href', '/jovemage/proxy')
    expect(links[5]).toHaveAttribute('href', '/jovemage/gallery')
    expect(links[6]).toHaveAttribute('href', '/jovemage/storage')
    expect(links[7]).toHaveAttribute('href', '/jovemage/logs')
    expect(links[8]).toHaveAttribute('href', '/jovemage/task-logs')
    expect(links[9]).toHaveAttribute('href', '/jovemage/debug')
    expect(links[10]).toHaveAttribute('href', '/jovemage/settings')
    expect(links[11]).toHaveAttribute('href', '/jovemage/backups')
    expect(links[12]).toHaveAttribute('href', '/jovemage/docs')

    const heading = screen.getByRole('heading', { level: 1, name: '概览' })
    expect(heading).toHaveAttribute('id', 'console-page-heading')
    expect(heading).toHaveAttribute('tabindex', '-1')

    const breadcrumb = screen.getByRole('navigation', { name: '面包屑' })
    expect(within(breadcrumb).queryByText('JoveMage')).not.toBeInTheDocument()
    expect(within(breadcrumb).getByText('监控')).toBeInTheDocument()
    expect(within(breadcrumb).getByText('概览')).toHaveAttribute(
      'aria-current',
      'page',
    )

    // 日志管理导航使用 FileText 图标且全壳层 Lucide 图标线宽为 1.75
    const logsLink = links[7]!
    const logsSvg = logsLink.querySelector('svg')
    expect(logsSvg).not.toBeNull()
    expect(logsSvg?.classList.contains('lucide-file-text')).toBe(true)
    expect(logsSvg).toHaveAttribute('stroke-width', '1.75')

    await user.click(links[1]!)
    expect(onNavigate).toHaveBeenCalledWith('/monitor')

    await user.click(links[2]!)
    expect(onNavigate).toHaveBeenCalledWith('/accounts')

    await user.click(links[3]!)
    expect(onNavigate).toHaveBeenCalledWith('/keys')

    await user.click(links[4]!)
    expect(onNavigate).toHaveBeenCalledWith('/proxy')

    await user.click(links[5]!)
    expect(onNavigate).toHaveBeenCalledWith('/gallery')

    await user.click(links[6]!)
    expect(onNavigate).toHaveBeenCalledWith('/storage')

    await user.click(links[7]!)
    expect(onNavigate).toHaveBeenCalledWith('/logs')

    await user.click(links[8]!)
    expect(onNavigate).toHaveBeenCalledWith('/task-logs')

    await user.click(links[9]!)
    expect(onNavigate).toHaveBeenCalledWith('/debug')

    await user.click(links[10]!)
    expect(onNavigate).toHaveBeenCalledWith('/settings')

    await user.click(links[11]!)
    expect(onNavigate).toHaveBeenCalledWith('/backups')

    await user.click(links[12]!)
    expect(onNavigate).toHaveBeenCalledWith('/docs')

    expect(
      screen.queryByRole('button', { name: '退出登录' }),
    ).not.toBeInTheDocument()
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

  it('侧栏 .dk-nav-pill 首帧无飞入（data-animate="false"），路由切换时沿 Y 轴弹簧滑动更新位置', () => {
    const topByHref: Record<string, number> = {
      '/': 24,
      '/monitor': 62,
      '/accounts': 136,
      '/keys': 174,
      '/proxy': 212,
      '/logs': 286,
      '/gallery': 324,
      '/debug': 362,
    }

    const offsetHeightSpy = vi
      .spyOn(HTMLElement.prototype, 'offsetHeight', 'get')
      .mockImplementation(function (this: HTMLElement) {
        return this.tagName === 'A' && this.hasAttribute('aria-label') ? 36 : 0
      })
    const offsetTopSpy = vi
      .spyOn(HTMLElement.prototype, 'offsetTop', 'get')
      .mockImplementation(function (this: HTMLElement) {
        if (this.tagName === 'A') {
          const href = this.getAttribute('href') ?? ''
          return topByHref[href] ?? 0
        }
        return 0
      })

    try {
      const { services } = createMockServices()
      const { rerender } = renderShell(
        <ConsoleShell
          currentPath="/"
          pageTitle="概览"
          onNavigate={vi.fn()}
          onLogout={vi.fn()}
        >
          <div>正文</div>
        </ConsoleShell>,
        services,
      )

      const nav = screen.getByRole('navigation', { name: '控制台导航' })
      const pill = nav.querySelector<HTMLSpanElement>('.dk-nav-pill')
      expect(pill).not.toBeNull()
      // 首帧测量禁飞入
      expect(pill).toHaveAttribute('data-animate', 'false')
      expect(pill!.style.transform).toBe('translate3d(0px, 24px, 0px)')
      expect(pill!.style.height).toBe('36px')
      expect(pill!.style.opacity).toBe('1')
      expect(pill!.parentElement).toHaveAttribute('data-ready', 'true')

      // 切换路由到 /keys -> 启用动画并滑到 174px
      rerender(
        <ConsoleServicesProvider value={services}>
          <TooltipProvider delayDuration={0}>
            <ConsoleShell
              currentPath="/keys"
              pageTitle="API 密钥"
              onNavigate={vi.fn()}
              onLogout={vi.fn()}
            >
              <div>密钥页</div>
            </ConsoleShell>
          </TooltipProvider>
        </ConsoleServicesProvider>,
      )

      expect(pill).toHaveAttribute('data-animate', 'true')
      expect(pill!.style.transform).toBe('translate3d(0px, 174px, 0px)')

      // 切换路由到 /logs -> 滑到「调用日志」对应位置 286px
      rerender(
        <ConsoleServicesProvider value={services}>
          <TooltipProvider delayDuration={0}>
            <ConsoleShell
              currentPath="/logs"
              pageTitle="调用日志"
              onNavigate={vi.fn()}
              onLogout={vi.fn()}
            >
              <div>调用日志页</div>
            </ConsoleShell>
          </TooltipProvider>
        </ConsoleServicesProvider>,
      )

      expect(pill).toHaveAttribute('data-animate', 'true')
      expect(pill!.style.transform).toBe('translate3d(0px, 286px, 0px)')
    } finally {
      offsetHeightSpy.mockRestore()
      offsetTopSpy.mockRestore()
    }
  })

  it('顶栏 ⌘K 命令面板支持按钮点击与 Ctrl+K 快捷键打开，过滤并跳转至 /keys 与 /logs（不含已退场的 /logs/tasks），无匹配时展示静默空态', async () => {
    const user = userEvent.setup()
    const onNavigate = vi.fn<(to: ConsoleNavPath) => void>()
    const { services } = createMockServices()

    renderShell(
      <ConsoleShell
        currentPath="/"
        pageTitle="概览"
        onNavigate={onNavigate}
        onLogout={vi.fn()}
      >
        <div>工作区</div>
      </ConsoleShell>,
      services,
    )

    // 1. 点击顶栏弹性触发按钮打开命令面板（使用 .dk-cmdk-trigger 与 .dk-cmdk-trigger-ico）
    const cmdTrigger = screen.getByRole('button', { name: /搜索页面或命令/ })
    expect(cmdTrigger).toHaveClass('dk-cmdk-trigger')
    expect(cmdTrigger).not.toHaveAttribute('data-open')
    expect(cmdTrigger.querySelector('.dk-cmdk-trigger-ico')).not.toBeNull()
    await user.click(cmdTrigger)
    expect(cmdTrigger).toHaveAttribute('data-open', 'true')

    // 命令面板内补齐 3 项完整主题动作（浅色 / 暗色 / 跟随系统）
    expect(
      screen.getByRole('option', { name: /外观主题 · 浅色/ }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: /外观主题 · 暗色/ }),
    ).toHaveAttribute('aria-current', 'true')
    expect(
      screen.getByRole('option', { name: /外观主题 · 跟随系统/ }),
    ).toBeInTheDocument()

    const searchInput = await screen.findByRole('combobox', {
      name: '搜索页面或命令',
    })
    expect(searchInput).toHaveFocus()

    // 过滤到 API 密钥并通过 Enter 跳转至 /keys
    await user.type(searchInput, 'keys')
    const keysOption = screen.getByRole('option', { name: /API 密钥/ })
    expect(keysOption).toHaveAttribute('aria-selected', 'true')
    await user.keyboard('{Enter}')

    expect(onNavigate).toHaveBeenLastCalledWith('/keys')
    await waitFor(() => {
      expect(
        screen.queryByRole('combobox', { name: '搜索页面或命令' }),
      ).not.toBeInTheDocument()
    })

    // 2. 全局 Ctrl+K 打开命令面板，搜索「调用日志」跳转至 /logs，且已移除旧「图片任务」条目
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    const searchInput2 = await screen.findByRole('combobox', {
      name: '搜索页面或命令',
    })
    expect(screen.queryByRole('option', { name: /图片任务/ })).not.toBeInTheDocument()
    await user.type(searchInput2, '调用日志')
    await user.click(screen.getByRole('option', { name: /调用日志/ }))
    expect(onNavigate).toHaveBeenLastCalledWith('/logs')
    await waitFor(() => {
      expect(
        screen.queryByRole('combobox', { name: '搜索页面或命令' }),
      ).not.toBeInTheDocument()
    })

    // 3. 无匹配项时显示安静空态，且再次 Ctrl+K 可关闭
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    const searchInput3 = await screen.findByRole('combobox', {
      name: '搜索页面或命令',
    })
    await user.type(searchInput3, '不存在的神秘指令xyz')
    expect(screen.getByText('未找到匹配的页面或命令')).toBeInTheDocument()
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    await waitFor(() => {
      expect(
        screen.queryByRole('combobox', { name: '搜索页面或命令' }),
      ).not.toBeInTheDocument()
    })
  })

  it('顶栏 ? 按钮与全局 ? 快捷键打开快捷键帮助弹窗，焦点在输入框内时自动停用', async () => {
    const user = userEvent.setup()
    const { services } = createMockServices()

    renderShell(
      <ConsoleShell
        currentPath="/"
        pageTitle="概览"
        onNavigate={vi.fn()}
        onLogout={vi.fn()}
      >
        <input aria-label="测试输入框" type="text" />
      </ConsoleShell>,
      services,
    )

    // 1. 焦点在输入框内按 ? 不应触发弹窗
    const pageInput = screen.getByLabelText('测试输入框')
    pageInput.focus()
    fireEvent.keyDown(pageInput, { key: '?', shiftKey: true })
    expect(
      screen.queryByRole('heading', { name: '快捷键与帮助' }),
    ).not.toBeInTheDocument()

    // 2. 失焦后按 ? 打开帮助弹窗
    pageInput.blur()
    fireEvent.keyDown(window, { key: '?', shiftKey: true })
    expect(
      await screen.findByRole('heading', { name: '快捷键与帮助' }),
    ).toBeInTheDocument()
    expect(screen.getByText('打开或关闭命令面板')).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(
        screen.queryByRole('heading', { name: '快捷键与帮助' }),
      ).not.toBeInTheDocument()
    })

    // 3. 点击顶栏 ? 图标按钮同样打开帮助弹窗
    const helpBtn = screen.getByRole('button', { name: '快捷键与帮助' })
    await user.click(helpBtn)
    expect(
      await screen.findByRole('heading', { name: '快捷键与帮助' }),
    ).toBeInTheDocument()
  })

  it('管理员头像菜单提供 3 项外观主题与 4 项排印字体预设，切换「工程严谨」实时写入 data-font 与持久化存储', async () => {
    const user = userEvent.setup()
    const { services } = createMockServices({
      withPasswordChange: true,
      serverVersion: '1.2.3',
    })

    renderShell(
      <ConsoleShell
        currentPath="/"
        pageTitle="概览"
        onNavigate={vi.fn()}
        onLogout={vi.fn()}
        onPasswordChanged={vi.fn()}
      >
        <div>内容</div>
      </ConsoleShell>,
      services,
    )

    expect(screen.getByText('v1.2.3')).toBeInTheDocument()

    const admin = screen.getByRole('button', { name: '管理员菜单' })
    await user.click(admin)
    const menu = screen.getByRole('dialog', { name: '管理员菜单' })

    // 3 项外观主题
    const themeGroup = within(menu).getByRole('group', { name: '外观主题' })
    expect(
      within(themeGroup).getByRole('button', { name: '浅色' }),
    ).toBeInTheDocument()
    expect(
      within(themeGroup).getByRole('button', { name: '暗色', pressed: true }),
    ).toBeInTheDocument()
    expect(
      within(themeGroup).getByRole('button', { name: '跟随系统' }),
    ).toBeInTheDocument()

    // 4 项排印字体，默认激活「亲和几何」
    const fontGroup = within(menu).getByRole('group', { name: '排印字体' })
    const friendlyBtn = within(fontGroup).getByRole('button', {
      name: /亲和几何/,
      pressed: true,
    })
    const technicalBtn = within(fontGroup).getByRole('button', {
      name: /工程严谨/,
      pressed: false,
    })
    expect(friendlyBtn).toBeInTheDocument()
    expect(
      within(fontGroup).getByRole('button', { name: /暖纸中性/ }),
    ).toBeInTheDocument()
    expect(
      within(fontGroup).getByRole('button', { name: /极简精密/ }),
    ).toBeInTheDocument()

    await user.click(technicalBtn)
    expect(document.documentElement.dataset.font).toBe('technical')
    expect(window.localStorage.getItem(FONT_PRESET_STORAGE_KEY)).toBe(
      'technical',
    )
    expect(technicalBtn).toHaveAttribute('aria-pressed', 'true')
    expect(friendlyBtn).toHaveAttribute('aria-pressed', 'false')

    // 打开改密弹窗
    const changePwBtn = within(menu).getByRole('button', { name: '修改密码' })
    await user.click(changePwBtn)
    expect(
      await screen.findByRole('heading', { name: '修改管理员密码' }),
    ).toBeInTheDocument()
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

    // <=640px 切换单画布卡片流滚动（.dk-inset overflow-y-scroll）
    viewport.setMobileViewport(true)
    expect(main).toHaveClass('dk-inset', 'overflow-y-scroll')
    expect(contentWrap).not.toHaveClass('overflow-hidden')

    // 恢复宽度，切换高度 <=400px 短横屏同样退为单画布滚动
    viewport.setMobileViewport(false)
    expect(main).toHaveClass('overflow-hidden')
    viewport.setShortHeightViewport(true)
    expect(main).toHaveClass('dk-inset', 'overflow-y-scroll')
    expect(contentWrap).not.toHaveClass('overflow-hidden')

    viewport.setShortHeightViewport(false)
    viewport.setDrawerViewport(false)
    expect(main).toHaveClass('overflow-hidden')

    // /proxy 使用正常单画布滚动且导航激活态切至「代理管理」，面包屑显示「资源 > 代理管理」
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
    expect(screen.getByRole('main')).toHaveClass('dk-inset', 'overflow-y-scroll')
    const proxyCrumb = screen.getByRole('navigation', { name: '面包屑' })
    expect(within(proxyCrumb).getByText('资源')).toBeInTheDocument()
    expect(within(proxyCrumb).getByText('代理管理')).toHaveAttribute(
      'aria-current',
      'page',
    )

    // /logs（C04 调用日志）渲染二级面包屑「运维 > 调用日志」，不堆重复父标题
    const onNavigateLogs = vi.fn()
    rerender(
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <ConsoleShell
            currentPath="/logs"
            pageTitle="调用日志"
            onNavigate={onNavigateLogs}
            onLogout={vi.fn()}
          >
            <section>调用日志列表</section>
          </ConsoleShell>
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )
    const callsCrumb = screen.getByRole('navigation', { name: '面包屑' })
    expect(within(callsCrumb).getByText('运维')).toBeInTheDocument()
    expect(within(callsCrumb).queryByText('日志管理')).not.toBeInTheDocument()
    expect(within(callsCrumb).getByText('调用日志')).toHaveAttribute(
      'aria-current',
      'page',
    )
    const callsNav = screen.getByRole('navigation', { name: '控制台导航' })
    expect(within(callsNav).getAllByRole('link')).toHaveLength(13)
    expect(
      within(callsNav).getByRole('link', { name: '调用日志' }),
    ).toHaveAttribute('aria-current', 'page')
    expect(screen.getByRole('main')).toHaveClass('overflow-hidden')

    // /gallery 桌面端采用固定画布壳（与账号/密钥/日志一致，底部分页常驻视口底边）
    rerender(
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <ConsoleShell
            currentPath="/gallery"
            pageTitle="图片管理"
            onNavigate={vi.fn()}
            onLogout={vi.fn()}
          >
            <section>图片管理内容</section>
          </ConsoleShell>
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )
    expect(
      within(
        screen.getByRole('navigation', { name: '控制台导航' }),
      ).getByRole('link', { name: '图片管理' }),
    ).toHaveAttribute('aria-current', 'page')
    expect(screen.getByRole('main')).toHaveClass('dk-inset', 'overflow-hidden')

    // /debug 使用自然画布滚动
    rerender(
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <ConsoleShell
            currentPath="/debug"
            pageTitle="单图检测"
            onNavigate={vi.fn()}
            onLogout={vi.fn()}
          >
            <section>单图检测内容</section>
          </ConsoleShell>
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )
    expect(
      within(
        screen.getByRole('navigation', { name: '控制台导航' }),
      ).getByRole('link', { name: '单图检测' }),
    ).toHaveAttribute('aria-current', 'page')
    expect(screen.getByRole('main')).toHaveClass(
      'dk-inset',
      'overflow-y-scroll',
    )
  })

  it('账号页在 641–960px 抽屉下仍锁定画布，只有手机改回整页滚动', () => {
    const viewport = createViewportController(false)
    const { services } = createMockServices()
    renderShell(
      <ConsoleShell
        currentPath="/accounts"
        pageTitle="账号管理"
        onNavigate={vi.fn()}
        onLogout={vi.fn()}
      >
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
    expect(parent).toHaveClass(
      'flex',
      'flex-col',
      'flex-1',
      'min-h-0',
      'overflow-hidden',
    )
    viewport.setMobileViewport(true)
    expect(main).toHaveClass('dk-inset', 'overflow-y-scroll')
    expect(parent).not.toHaveClass('overflow-hidden')
    viewport.setMobileViewport(false)
    expect(main).not.toHaveClass('overflow-y-scroll')
    expect(parent).toHaveClass('overflow-hidden')
  })

  it('概览通过 .dk-inset + data-scroll-long 按 1.6 屏切换滑条，滚动写入 .dk-page-header data-scrolled 且切页自动回顶', () => {
    let measure!: () => void
    const observed = new Set<Element>()
    vi.stubGlobal(
      'ResizeObserver',
      class {
        constructor(callback: () => void) {
          measure = callback
        }
        observe(el: Element) {
          observed.add(el)
        }
        disconnect() {
          observed.clear()
        }
      },
    )
    const { services } = createMockServices()
    const { rerender, unmount } = renderShell(
      <ConsoleShell
        currentPath="/"
        pageTitle="概览"
        onNavigate={vi.fn()}
        onLogout={vi.fn()}
      >
        <section>动态内容</section>
      </ConsoleShell>,
      services,
    )
    const main = screen.getByRole('main')
    const pageHeader = main.querySelector<HTMLElement>('.dk-page-header')!
    expect(observed.has(main)).toBe(true)
    expect(observed.has(screen.getByText('动态内容').parentElement!)).toBe(true)
    let height = 800
    Object.defineProperties(main, {
      clientHeight: { value: 500, configurable: true },
      scrollHeight: { get: () => height, configurable: true },
    })
    act(() => measure())
    expect(main).toHaveClass('dk-inset', 'overflow-y-scroll')
    expect(main).toHaveAttribute('data-scroll-long', 'false')
    height = 801
    act(() => measure())
    expect(main).toHaveAttribute('data-scroll-long', 'true')
    height = 600
    act(() => measure())
    expect(main).toHaveAttribute('data-scroll-long', 'false')

    // 滚动 > 4px 激活 .dk-page-header data-scrolled="true"
    expect(pageHeader).not.toHaveAttribute('data-scrolled')
    main.scrollTop = 32
    fireEvent.scroll(main)
    expect(pageHeader).toHaveAttribute('data-scrolled', 'true')

    // 切换路由时同步归零 scrollTop 并复位 data-scrolled
    rerender(
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <ConsoleShell
            currentPath="/proxy"
            pageTitle="代理管理"
            onNavigate={vi.fn()}
            onLogout={vi.fn()}
          >
            <section>代理内容</section>
          </ConsoleShell>
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )
    expect(main.scrollTop).toBe(0)
    expect(pageHeader).not.toHaveAttribute('data-scrolled')

    unmount()
    expect(observed.size).toBe(0)
  })

  it('侧栏折叠读写隔离偏好键，分组标题折叠为等高细分隔线且切换窄屏不覆盖桌面折叠偏好', async () => {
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

    // 初始识别历史折叠键且不改写旧键；外框 .dk-app-frame 暴露 --dk-sidebar-inset=60px
    const frame = document.querySelector<HTMLElement>('.dk-app-frame')!
    expect(frame.style.getPropertyValue('--dk-sidebar-inset')).toBe('60px')
    const aside = screen.getByRole('complementary', { name: '主导航' })
    expect(aside).toHaveAttribute('data-collapsed', 'true')
    expect(window.localStorage.getItem('jm-console:sidebar-collapsed')).toBeNull()
    expect(window.localStorage.getItem('sidebar-collapsed')).toBe('true')

    // 折叠态隐藏分组文字标题，且仅第 2/3 组顶部有分组细线（第 1 组「监控」无多余顶线）
    const toggle = screen.getByRole('button', { name: '展开侧栏' })
    const nav = within(aside).getByRole('navigation')
    expect(toggle).toHaveClass('size-9', 'dk-collapsed-toggle')
    expect(nav).toHaveClass('py-2')
    expect(within(nav).queryByText('监控')).not.toBeInTheDocument()
    const monitorGroup = within(nav).getByRole('group', { name: '监控' })
    const resourceGroup = within(nav).getByRole('group', { name: '资源' })
    const opsGroup = within(nav).getByRole('group', { name: '运维' })
    expect(
      monitorGroup.querySelector('[data-slot="sidebar-group-divider"]'),
    ).toBeNull()
    expect(
      resourceGroup.querySelector('[data-slot="sidebar-group-divider"]'),
    ).not.toBeNull()
    expect(
      opsGroup.querySelector('[data-slot="sidebar-group-divider"]'),
    ).not.toBeNull()
    for (const link of within(nav).getAllByRole('link')) {
      expect(link).toHaveClass('h-9', 'w-9')
    }

    // 主动展开：展示 3 组文字标签、--dk-sidebar-inset 更新为 228px 并写入隔离键
    await user.click(toggle)
    expect(toggle).toHaveFocus()
    expect(toggle).toHaveClass('size-7')
    expect(frame.style.getPropertyValue('--dk-sidebar-inset')).toBe('228px')
    expect(within(nav).getByText('监控')).toBeInTheDocument()
    expect(within(nav).getByText('资源')).toBeInTheDocument()
    expect(within(nav).getByText('运维')).toBeInTheDocument()
    for (const link of within(nav).getAllByRole('link')) {
      expect(link).toHaveClass('h-9')
    }
    expect(aside).toHaveAttribute('data-collapsed', 'false')
    expect(window.localStorage.getItem('jm-console:sidebar-collapsed')).toBe('false')
    expect(window.localStorage.getItem('sidebar-collapsed')).toBe('true')

    // 全局 `[` 快捷键可折叠/展开桌面侧栏
    fireEvent.keyDown(window, { key: '[' })
    expect(aside).toHaveAttribute('data-collapsed', 'true')
    expect(frame.style.getPropertyValue('--dk-sidebar-inset')).toBe('60px')
    fireEvent.keyDown(window, { key: '[' })
    expect(aside).toHaveAttribute('data-collapsed', 'false')
    expect(frame.style.getPropertyValue('--dk-sidebar-inset')).toBe('228px')

    // 主动收起：写入 'true'
    await user.click(screen.getByRole('button', { name: '收起侧栏' }))
    expect(aside).toHaveAttribute('data-collapsed', 'true')
    expect(window.localStorage.getItem('jm-console:sidebar-collapsed')).toBe('true')

    // 缩至 <=960px 窄屏：--dk-sidebar-inset 切换为 0px、隐藏桌面侧栏、出现抽屉触发钮，且绝不改写桌面折叠偏好
    const setItemSpy = vi.spyOn(Storage.prototype, 'setItem')
    viewport.setDrawerViewport(true)
    expect(frame.style.getPropertyValue('--dk-sidebar-inset')).toBe('0px')
    expect(
      screen.queryByRole('complementary', { name: '主导航' }),
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '打开导航菜单' }),
    ).toBeInTheDocument()
    expect(setItemSpy).not.toHaveBeenCalled()

    // 恢复桌面宽度后，保持原折叠态
    viewport.setDrawerViewport(false)
    expect(
      screen.getByRole('complementary', { name: '主导航' }),
    ).toHaveAttribute('data-collapsed', 'true')
    expect(window.localStorage.getItem('jm-console:sidebar-collapsed')).toBe('true')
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
    expect(dialog).toHaveAttribute('data-slot', 'sheet-content')
    expect(dialog).toHaveAttribute('data-shell-dialog', 'nav-drawer')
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

  it('单键直切明暗传递点击坐标，管理员菜单三态外观主题与 Esc 回焦正确', async () => {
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

      // 快速切浅色并携带点击坐标触发 View Transitions 圆形扩散，同步维护 aria-pressed 与双图标叠放
      const quickToggle = screen.getByRole('button', {
        name: '切换到暖棉纸浅色主题',
      })
      expect(quickToggle).toHaveAttribute('aria-pressed', 'true')
      expect(quickToggle.querySelectorAll('svg')).toHaveLength(2)
      fireEvent.click(quickToggle, { clientX: 1120, clientY: 28 })
      expect(document.documentElement.classList.contains('dark')).toBe(false)
      expect(
        screen.getByRole('button', { name: '切换到黑曜石暗色主题' }),
      ).toHaveAttribute('aria-pressed', 'false')
      expect(window.localStorage.getItem('jm-console:theme-mode')).toBe('light')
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

      expect(
        screen.queryByRole('button', { name: '选择主题模式' }),
      ).not.toBeInTheDocument()
      const admin = screen.getByRole('button', { name: '管理员菜单' })
      await user.click(admin)
      const systemBtn = screen.getByRole('button', {
        name: '跟随系统',
        pressed: false,
      })
      await user.click(systemBtn)
      expect(window.localStorage.getItem('jm-console:theme-mode')).toBe('system')
      expect(systemBtn).toHaveAttribute('aria-pressed', 'true')
      await user.keyboard('{Escape}')
      await waitFor(() => expect(admin).toHaveFocus())
      // 测试环境不匹配 prefers-color-scheme: light，跟随系统后解析为暗色。
      expect(document.documentElement).toHaveClass('dark')
      await user.click(
        screen.getByRole('button', { name: '切换到暖棉纸浅色主题' }),
      )
      expect(window.localStorage.getItem('jm-console:theme-mode')).toBe('light')
      await user.click(
        screen.getByRole('button', { name: '切换到黑曜石暗色主题' }),
      )
      expect(window.localStorage.getItem('jm-console:theme-mode')).toBe('dark')
      expect(document.documentElement.classList.contains('dark')).toBe(true)
    } finally {
      document.documentElement.animate = originalAnimate
      Reflect.deleteProperty(document, 'startViewTransition')
    }
  })

  it('多 Tab 页面可在吸顶页头右侧 slot（.dk-seg-page）挂载视图切换控件且与标题并排', () => {
    const { services } = createMockServices()
    renderShell(
      <ConsoleShell
        currentPath="/logs"
        pageTitle="系统日志"
        headerRight={
          <div role="tablist" aria-label="日志视图">
            <button type="button" role="tab" aria-selected="true">
              系统日志
            </button>
          </div>
        }
        onNavigate={vi.fn()}
        onLogout={vi.fn()}
      >
        <div>正文</div>
      </ConsoleShell>,
      services,
    )

    const heading = screen.getByRole('heading', {
      level: 1,
      name: '系统日志',
    })
    const headerRow = heading.closest('.dk-page-header')
    expect(headerRow).not.toBeNull()
    expect(headerRow).toHaveClass('z-[25]')
    expect(headerRow).not.toHaveClass('z-20')
    expect(
      within(headerRow as HTMLElement).getByRole('tablist', {
        name: '日志视图',
      }),
    ).toBeInTheDocument()
  })

  it('真实浏览器风格 ResizeObserver 触发初始回调时，切换路由与折叠侧栏不会抹杀 .dk-nav-pill 的 data-animate="true"', async () => {
    const user = userEvent.setup()
    let currentWidth = 204
    const topByHref: Record<string, number> = {
      '/': 24,
      '/keys': 174,
      '/logs': 286,
    }
    const instances: Array<{
      callback: ResizeObserverCallback
      targets: Set<Element>
    }> = []

    // 模拟真实浏览器：每次 observe() 立即派发一次初始回调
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
                  width: currentWidth,
                  height: 36,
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

    const offsetHeightSpy = vi
      .spyOn(HTMLElement.prototype, 'offsetHeight', 'get')
      .mockImplementation(function (this: HTMLElement) {
        return this.tagName === 'A' && this.hasAttribute('aria-label') ? 36 : 0
      })
    const offsetTopSpy = vi
      .spyOn(HTMLElement.prototype, 'offsetTop', 'get')
      .mockImplementation(function (this: HTMLElement) {
        if (this.tagName === 'A') {
          const href = this.getAttribute('href') ?? ''
          return topByHref[href] ?? 0
        }
        return 0
      })

    try {
      const { services } = createMockServices()
      const { rerender } = renderShell(
        <ConsoleShell
          currentPath="/"
          pageTitle="概览"
          onNavigate={vi.fn()}
          onLogout={vi.fn()}
        >
          <div>正文</div>
        </ConsoleShell>,
        services,
      )

      const nav = screen.getByRole('navigation', { name: '控制台导航' })
      const pill = nav.querySelector<HTMLSpanElement>('.dk-nav-pill')!
      expect(pill).toHaveAttribute('data-animate', 'false')

      const observerCountAfterMount = instances.length

      // 切换路由到 /keys：不得重建 ResizeObserver，且 data-animate 保持 true
      rerender(
        <ConsoleServicesProvider value={services}>
          <TooltipProvider delayDuration={0}>
            <ConsoleShell
              currentPath="/keys"
              pageTitle="API 密钥"
              onNavigate={vi.fn()}
              onLogout={vi.fn()}
            >
              <div>密钥页</div>
            </ConsoleShell>
          </TooltipProvider>
        </ConsoleServicesProvider>,
      )

      expect(instances.length).toBe(observerCountAfterMount)
      expect(pill).toHaveAttribute('data-animate', 'true')
      expect(pill.style.transform).toBe('translate3d(0px, 174px, 0px)')

      // 折叠侧栏（仅宽度收缩，纵轴未变）：data-animate 仍保持 true
      await user.click(screen.getByRole('button', { name: '收起侧栏' }))
      currentWidth = 36
      const sidebarObserver = instances[0]!
      const firstTarget = Array.from(sidebarObserver.targets)[0]!
      act(() => {
        sidebarObserver.callback(
          [
            {
              target: firstTarget,
              contentRect: {
                width: currentWidth,
                height: 36,
              } as DOMRectReadOnly,
            } as ResizeObserverEntry,
          ],
          {} as ResizeObserver,
        )
      })
      expect(pill).toHaveAttribute('data-animate', 'true')

      // 当纵轴位置真正发生布局变化时，ResizeObserver 无动画贴合到新坐标
      topByHref['/keys'] = 190
      act(() => {
        sidebarObserver.callback(
          [
            {
              target: firstTarget,
              contentRect: {
                width: currentWidth,
                height: 44,
              } as DOMRectReadOnly,
            } as ResizeObserverEntry,
          ],
          {} as ResizeObserver,
        )
      })
      expect(pill).toHaveAttribute('data-animate', 'false')
      expect(pill.style.transform).toBe('translate3d(0px, 190px, 0px)')
    } finally {
      offsetHeightSpy.mockRestore()
      offsetTopSpy.mockRestore()
    }
  })

  it('全局快捷键防误触发：拦截 Ctrl+Shift+K、已有业务 dialog 不叠加 Ctrl+K、listbox/menu 等浮层打开时不触发 ?，且帮助弹窗仅列真实快捷键', async () => {
    const user = userEvent.setup()
    const { services } = createMockServices()

    const { rerender } = renderShell(
      <ConsoleShell
        currentPath="/"
        pageTitle="概览"
        onNavigate={vi.fn()}
        onLogout={vi.fn()}
      >
        <input aria-label="页内输入" type="text" />
      </ConsoleShell>,
      services,
    )

    // 1. Ctrl+Shift+K 与 Meta+Shift+K 不误触发命令面板
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true, shiftKey: true })
    fireEvent.keyDown(window, { key: 'k', metaKey: true, shiftKey: true })
    expect(
      screen.queryByRole('combobox', { name: '搜索页面或命令' }),
    ).not.toBeInTheDocument()

    // 2. 聚焦输入元素内按 Ctrl+K 不抢占编辑器快捷键
    const input = screen.getByLabelText('页内输入')
    input.focus()
    fireEvent.keyDown(input, { key: 'k', ctrlKey: true })
    expect(
      screen.queryByRole('combobox', { name: '搜索页面或命令' }),
    ).not.toBeInTheDocument()
    input.blur()

    // 3. 已有业务 role="dialog" 打开时，Ctrl+K 不叠加打开命令面板
    rerender(
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <ConsoleShell
            currentPath="/"
            pageTitle="概览"
            onNavigate={vi.fn()}
            onLogout={vi.fn()}
          >
            <div role="dialog" aria-label="业务确认弹窗">
              业务内容
            </div>
          </ConsoleShell>
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    fireEvent.keyDown(window, { key: 'k', metaKey: true })
    expect(
      screen.queryByRole('combobox', { name: '搜索页面或命令' }),
    ).not.toBeInTheDocument()

    // 4. role="listbox" 打开时按 ? 不误触发帮助弹窗
    rerender(
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <ConsoleShell
            currentPath="/"
            pageTitle="概览"
            onNavigate={vi.fn()}
            onLogout={vi.fn()}
          >
            <div role="listbox" aria-label="下拉选项">
              选项一
            </div>
          </ConsoleShell>
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    fireEvent.keyDown(window, { key: '?', shiftKey: true })
    expect(
      screen.queryByRole('heading', { name: '快捷键与帮助' }),
    ).not.toBeInTheDocument()

    // 4.5 悬停 Tooltip（仅带 data-radix-popper-content-wrapper）不误杀 `[` 折叠侧栏与 `?` 帮助；
    //     但已打开的 popover-content / select-content 精准拦截 `[` 与 `?`
    rerender(
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <ConsoleShell
            currentPath="/"
            pageTitle="概览"
            onNavigate={vi.fn()}
            onLogout={vi.fn()}
          >
            <div data-radix-popper-content-wrapper="">
              <div role="tooltip">纯悬停提示</div>
            </div>
          </ConsoleShell>
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    const asideForShortcut = screen.getByRole('complementary', {
      name: '主导航',
    })
    expect(asideForShortcut).toHaveAttribute('data-collapsed', 'false')
    fireEvent.keyDown(window, { key: '[' })
    expect(asideForShortcut).toHaveAttribute('data-collapsed', 'true')
    fireEvent.keyDown(window, { key: '[' })
    expect(asideForShortcut).toHaveAttribute('data-collapsed', 'false')

    rerender(
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <ConsoleShell
            currentPath="/"
            pageTitle="概览"
            onNavigate={vi.fn()}
            onLogout={vi.fn()}
          >
            <div data-slot="popover-content" data-state="open">
              打开的弹层
            </div>
          </ConsoleShell>
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    fireEvent.keyDown(window, { key: '[' })
    expect(asideForShortcut).toHaveAttribute('data-collapsed', 'false')
    fireEvent.keyDown(window, { key: '?', shiftKey: true })
    expect(
      screen.queryByRole('heading', { name: '快捷键与帮助' }),
    ).not.toBeInTheDocument()

    // 5. 移除外部浮层后按 ? 打开帮助弹窗：核对包含 `[` 折叠侧栏、Alt+↑/↓ 抽屉翻阅与灯箱 ←/→
    rerender(
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <ConsoleShell
            currentPath="/"
            pageTitle="概览"
            onNavigate={vi.fn()}
            onLogout={vi.fn()}
          >
            <div>正常正文</div>
          </ConsoleShell>
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    fireEvent.keyDown(window, { key: '?', shiftKey: true })
    const helpHeading = await screen.findByRole('heading', {
      name: '快捷键与帮助',
    })
    const helpDialog = helpHeading.closest('[role="dialog"]') as HTMLElement
    expect(helpDialog).toHaveTextContent('[')
    expect(helpDialog).toHaveTextContent('折叠或展开桌面侧栏')
    expect(helpDialog).toHaveTextContent('Alt')
    expect(helpDialog).toHaveTextContent('抽屉内切换本页上一条或下一条记录')
    expect(helpDialog).toHaveTextContent('← / →')
    expect(helpDialog).toHaveTextContent('在图片灯箱中切换上一张或下一张图片')

    // 6. 帮助弹窗打开时按 Ctrl+K 关闭帮助并切换为命令面板；候选项具备 tabIndex=-1 且 mousedown 阻止夺焦
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    const searchInput = await screen.findByRole('combobox', {
      name: '搜索页面或命令',
    })
    expect(
      screen.queryByRole('heading', { name: '快捷键与帮助' }),
    ).not.toBeInTheDocument()
    const firstOption = screen.getAllByRole('option')[0]!
    expect(firstOption).toHaveAttribute('tabindex', '-1')
    const mouseDownEvent = new MouseEvent('mousedown', {
      bubbles: true,
      cancelable: true,
    })
    firstOption.dispatchEvent(mouseDownEvent)
    expect(mouseDownEvent.defaultPrevented).toBe(true)
    expect(searchInput).toHaveFocus()

    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(
        screen.queryByRole('combobox', { name: '搜索页面或命令' }),
      ).not.toBeInTheDocument()
    })
  })

  it('A01：全开放 5 组 13 项注册表在桌面展开/折叠、移动抽屉与命令面板中顺序完全一致、仅一处 aria-current 且短屏自动滚动可见', async () => {
    const user = userEvent.setup()
    const viewport = createViewportController(false)
    const fullRegistry = createFullV1ConsoleNavRegistry()
    const onNavigate = vi.fn<(to: ConsoleNavPath) => void>()
    const { services } = createMockServices()
    const scrollIntoViewMock = vi.fn()
    Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', {
      configurable: true,
      writable: true,
      value: scrollIntoViewMock,
    })

    const { rerender } = renderShell(
      <ConsoleShell
        currentPath="/settings/security"
        pageTitle="访问控制"
        registry={fullRegistry}
        onNavigate={onNavigate}
        onLogout={vi.fn()}
      >
        <div>访问控制正文</div>
      </ConsoleShell>,
      services,
    )

    // 1. 桌面展开：5 组 13 项，分组为纯文本不可点击不可折叠
    const nav = screen.getByRole('navigation', { name: '控制台导航' })
    const groups = within(nav).getAllByRole('group')
    expect(groups.map((g) => g.getAttribute('aria-label'))).toEqual([
      '监控',
      '资源',
      '图片',
      '运维',
      '系统',
    ])
    for (const label of ['监控', '资源', '图片', '运维', '系统']) {
      expect(
        within(nav).queryByRole('button', { name: label }),
      ).not.toBeInTheDocument()
    }

    const desktopLinks = within(nav).getAllByRole('link')
    expect(desktopLinks).toHaveLength(13)
    expect(desktopLinks.map((l) => l.getAttribute('aria-label'))).toEqual([
      '概览',
      '实时监控',
      '账号管理',
      'API 密钥',
      '代理管理',
      '图片管理',
      '存储管理',
      '调用日志',
      '任务日志',
      '单图检测',
      '系统设置',
      '备份恢复',
      '接口文档',
    ])
    // 只有一处 aria-current="page"，/settings/security 归属「系统设置」
    const activeLinks = desktopLinks.filter(
      (l) => l.getAttribute('aria-current') === 'page',
    )
    expect(activeLinks).toHaveLength(1)
    expect(activeLinks[0]).toHaveAttribute('aria-label', '系统设置')
    expect(scrollIntoViewMock).toHaveBeenCalledWith({ block: 'nearest' })

    // 面包屑同步为 系统 > 系统设置 > 访问控制
    const breadcrumb = screen.getByRole('navigation', { name: '面包屑' })
    expect(within(breadcrumb).getByText('系统')).toBeInTheDocument()
    expect(
      within(breadcrumb).getByRole('link', { name: '系统设置' }),
    ).toBeInTheDocument()
    expect(within(breadcrumb).getByText('访问控制')).toHaveAttribute(
      'aria-current',
      'page',
    )

    // 2. 桌面折叠态：13 项与 4 条分组分割线完整存在，仍仅 1 处 aria-current
    await user.click(screen.getByRole('button', { name: '收起侧栏' }))
    expect(
      nav.querySelectorAll('[data-slot="sidebar-group-divider"]'),
    ).toHaveLength(4)
    const collapsedLinks = within(nav).getAllByRole('link')
    expect(collapsedLinks).toHaveLength(13)
    expect(
      collapsedLinks.filter((l) => l.getAttribute('aria-current') === 'page'),
    ).toHaveLength(1)

    // 3. 命令面板仅列 13 项，两种日志独立，不含旧日志管理或 /logs/tasks，且子路由 /settings/security 正确高亮「系统设置」
    fireEvent.keyDown(window, { key: 'k', ctrlKey: true })
    await screen.findByRole('combobox', { name: '搜索页面或命令' })
    expect(
      screen.getByRole('option', { name: /系统设置/ }),
    ).toHaveAttribute('aria-current', 'true')
    expect(
      screen.getByRole('option', { name: /调用日志/ }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: /任务日志/ }),
    ).toBeInTheDocument()
    expect(screen.queryByText('日志管理')).not.toBeInTheDocument()
    expect(screen.queryByText('图片任务')).not.toBeInTheDocument()
    await user.click(screen.getByRole('option', { name: /任务日志/ }))
    expect(onNavigate).toHaveBeenCalledWith('/task-logs')

    // 3b. 头像菜单直达「快捷键与帮助」
    await user.click(screen.getByRole('button', { name: '管理员菜单' }))
    const adminDialog = screen.getByRole('dialog', { name: '管理员菜单' })
    await user.click(
      within(adminDialog).getByRole('button', { name: '快捷键与帮助' }),
    )
    expect(
      await screen.findByRole('heading', { name: '快捷键与帮助' }),
    ).toBeInTheDocument()
    await user.keyboard('{Escape}')

    // 4. 窄屏抽屉同序 5 组 13 项
    viewport.setDrawerViewport(true)
    await user.click(screen.getByRole('button', { name: '打开导航菜单' }))
    const mobileNav = await screen.findByRole('navigation', {
      name: '移动导航',
    })
    expect(
      within(mobileNav)
        .getAllByRole('link')
        .map((l) => l.getAttribute('aria-label')),
    ).toEqual([
      '概览',
      '实时监控',
      '账号管理',
      'API 密钥',
      '代理管理',
      '图片管理',
      '存储管理',
      '调用日志',
      '任务日志',
      '单图检测',
      '系统设置',
      '备份恢复',
      '接口文档',
    ])

    // 5. 部分未交付注册表（仅开放 C03 任务日志，尚未开放存储/设置/备份/文档）自动裁剪空组，不渲染空壳
    viewport.setDrawerViewport(false)
    const partialRegistry = createConsoleNavRegistry({
      availabilityOverrides: {
        operations: 'available',
        storage: 'pending',
        settings: 'pending',
        backups: 'pending',
        docs: 'pending',
      },
      legacyLogsSubrouteActive: true,
    })
    rerender(
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <ConsoleShell
            currentPath="/task-logs"
            pageTitle="任务日志"
            registry={partialRegistry}
            onNavigate={onNavigate}
            onLogout={vi.fn()}
          >
            <div>任务日志正文</div>
          </ConsoleShell>
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )
    const partialNav = screen.getByRole('navigation', { name: '控制台导航' })
    expect(within(partialNav).getAllByRole('link')).toHaveLength(9)
    expect(
      within(partialNav).getByRole('link', { name: '任务日志' }),
    ).toHaveAttribute('aria-current', 'page')
    expect(
      within(partialNav).queryByRole('link', { name: '系统设置' }),
    ).not.toBeInTheDocument()
  })
})

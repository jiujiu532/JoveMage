import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it } from 'vitest'
import { TooltipProvider } from '@/components/ui/tooltip'
import { ConsoleServicesProvider } from '@/contracts/context'
import { createDemoServices } from '@/demo/demoServices'
import { createConsoleQueryClient, createConsoleRouter } from './router'

function renderRouterApp(
  initialEntries: string[],
  basepath = '/',
  options?: { initialAuthenticated?: boolean },
) {
  const queryClient = createConsoleQueryClient()
  const services = createDemoServices(queryClient, {
    initialAuthenticated: options?.initialAuthenticated ?? false,
    normalDelayMs: 5,
    slowDelayMs: 120,
    loginDelayMs: 5,
  })
  const history = createMemoryHistory({ initialEntries })
  const router = createConsoleRouter(services, queryClient, basepath, history)

  const utils = render(
    <QueryClientProvider client={queryClient}>
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <RouterProvider router={router} />
        </TooltipProvider>
      </ConsoleServicesProvider>
    </QueryClientProvider>,
  )

  return { ...utils, router, history, services, queryClient }
}

describe('F0 端到端路由集成（A3/A6/A8 与子路径基址）', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  it('走通完整黄金路径：登录 → 概览点 Vivify·限流 1 → 1/2/0 → 详情 → Esc 回焦 → 后退一次回概览 → 退出防回看', async () => {
    const user = userEvent.setup()
    const { router, history, queryClient } = renderRouterApp(['/'])

    // 1. 未登录进入 / 自动重定向至登录页
    const passwordInput = await screen.findByLabelText(/管理员密码/)
    expect(router.state.location.pathname).toBe('/login')

    // 2. 输入 demo 进入概览
    await user.type(passwordInput, 'demo')
    await user.click(screen.getByRole('button', { name: /进入控制台/ }))

    // 3. 概览展示 24 与 Vivify · 限流 1
    const vivifyLimitedBtn = await screen.findByRole('button', {
      name: /Vivify\s*·\s*限流\s*1/,
    })
    expect(router.state.location.pathname).toBe('/')

    // 4. 点击 Vivify · 限流 1 下钻至账号页
    await user.click(vivifyLimitedBtn)

    await waitFor(() => {
      expect(screen.getByText(/筛选\s*1\s*\/\s*渠道\s*2\s*\/\s*已选\s*0/)).toBeInTheDocument()
    })
    expect(router.state.location.pathname).toBe('/accounts')
    expect(router.state.location.search).toEqual({
      channel: 'vivify',
      status: 'limited',
      page_size: 20,
    })

    // 5. 打开账号详情抽屉 → Esc 关闭并精准回焦原行按钮
    const detailTrigger = await screen.findByRole('button', {
      name: /查看\s*vivify-burst-02.*详情/,
    })
    await user.click(detailTrigger)

    expect(
      await screen.findByText(/最近连续高并发出图触发 Vivify 窗口限流/),
    ).toBeInTheDocument()

    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(
        screen.queryByText(/最近连续高并发出图触发 Vivify 窗口限流/),
      ).not.toBeInTheDocument()
    })
    await waitFor(() => {
      expect(document.activeElement).toBe(detailTrigger)
    })

    // 6. 浏览器后退一次直接回到概览（自动补 page_size 与开关详情均未污染历史栈）
    history.back()
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/')
    })
    expect(
      await screen.findByRole('button', { name: /Vivify\s*·\s*限流\s*1/ }),
    ).toBeInTheDocument()

    // 7. 退出后清空缓存且浏览器后退无法看到旧概览快照
    await user.click(screen.getByRole('button', { name: '管理员菜单' }))
    await user.click(screen.getByRole('button', { name: /退出登录/ }))
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/login')
      expect(queryClient.getQueryCache().getAll()).toHaveLength(0)
    })

    history.back()
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/login')
    })
    expect(screen.queryByRole('region', { name: '号池账号统计' })).not.toBeInTheDocument()
  })

  it('受保护深链经登录安全回跳，剥离敏感参数并在 /jovemage/ 子路径基址下无前缀重复', async () => {
    const user = userEvent.setup()
    const { router } = renderRouterApp(
      ['/jovemage/accounts?channel=vivify&status=limited&q=secret&group=g1&password=bad'],
      '/jovemage',
    )

    const passwordInput = await screen.findByLabelText(/管理员密码/)
    expect(router.state.location.pathname).toBe('/login')
    expect(router.state.location.search).toEqual({
      redirect: '/accounts?channel=vivify&status=limited',
    })

    await user.type(passwordInput, 'demo{Enter}')

    await waitFor(() => {
      expect(screen.getByText(/筛选\s*1\s*\/\s*渠道\s*2\s*\/\s*已选\s*0/)).toBeInTheDocument()
    })
    expect(router.state.location.pathname).toBe('/accounts')
    expect(router.state.location.publicHref).toContain('/jovemage/accounts')
    expect(router.state.location.publicHref).not.toContain('/jovemage/jovemage')
  })

  it('已登录直达携带敏感参数 URL、未登录直达 /login?password、双前缀 /jovemage/jovemage 与 ?page=1 分享链均按白名单原位清洗', async () => {
    // 1. 已登录直达 /accounts（即使已有 page_size）也必须从 history.location.href 剥离敏感参数
    const authed = renderRouterApp(
      ['/accounts?channel=vivify&page_size=20&q=secret&group=vip&password=123'],
      '/',
      { initialAuthenticated: true },
    )
    await waitFor(() => {
      expect(authed.history.location.href).toBe(
        '/accounts?channel=vivify&page_size=20',
      )
    })
    authed.unmount()

    // 2. 直达 /login?password=123 立即剥离非白名单参数
    const loginDirty = renderRouterApp(['/login?password=123&foo=bar'], '/')
    await waitFor(() => {
      expect(loginDirty.history.location.href).toBe('/login')
    })
    loginDirty.unmount()

    // 3. 子路径双前缀 /jovemage/jovemage 不出现白屏，安全重定向至登录页
    const doublePrefix = renderRouterApp(['/jovemage/jovemage'], '/jovemage')
    await screen.findByLabelText(/管理员密码/)
    expect(doublePrefix.router.state.location.pathname).toBe('/login')
    doublePrefix.unmount()

    // 4. 显式 ?page=1 分享链不读本地页长偏好（50），固定补默认 20
    window.localStorage.setItem('accounts-page-size', '50')
    const sharedPage1 = renderRouterApp(['/accounts?page=1'], '/', {
      initialAuthenticated: true,
    })
    await waitFor(() => {
      expect(sharedPage1.history.location.href).toBe('/accounts?page_size=20')
    })
    sharedPage1.unmount()
  })

  it('概览切换图表周期（24h → 7d）保持上方号池快照不卸载且保留柱状图样式', async () => {
    const user = userEvent.setup()
    const { history } = renderRouterApp(['/'], '/', { initialAuthenticated: true })

    // 首次加载完成
    expect(
      await screen.findByRole('button', { name: /Vivify\s*·\s*限流\s*1/ }),
    ).toBeInTheDocument()

    // 切换至柱状图，再切到近 7 天
    const barBtn = await screen.findByRole('button', { name: '柱状图' })
    await user.click(barBtn)
    expect(barBtn).toHaveAttribute('aria-pressed', 'true')

    await user.click(screen.getByRole('button', { name: /^日期范围/ }))
    await user.click(screen.getByRole('button', { name: '近 7 天' }))
    await user.click(screen.getByRole('button', { name: '确认' }))
    await waitFor(() => {
      expect(screen.getByText('5,233')).toBeInTheDocument()
    })
    expect(
      screen.getByRole('button', { name: '柱状图' }),
    ).toHaveAttribute('aria-pressed', 'true')
    expect(
      screen.getByRole('button', { name: /Vivify\s*·\s*限流\s*1/ }),
    ).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Vivify · 限流 1' }))
    await screen.findByRole('heading', { name: '账号管理', level: 1 })
    history.back()
    expect(await screen.findByRole('button', { name: /日期范围：2026-12-23/ })).toBeInTheDocument()
    expect(await screen.findByText('5,233')).toBeInTheDocument()
  })
})

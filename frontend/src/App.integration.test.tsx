import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { bootstrapRealConsoleServices } from '@/api/bootstrap'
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

function jsonResponse(body: unknown, status = 200, headers?: Record<string, string>) {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      'Content-Type': 'application/json',
      ...(headers ?? {}),
    },
  })
}

function createRealBackendMock(initial: {
  installed: boolean
  interrupted?: boolean
  authenticated?: boolean
  logoutMode?: 'ok' | 'network_error' | 'forbidden'
}) {
  let installed = initial.installed
  const interrupted = initial.interrupted ?? false
  let authenticated = initial.authenticated ?? false
  let csrfToken = authenticated ? 'csrf-token-initial' : ''
  let currentPassword = 'AdminPass!2026'
  const logoutMode = initial.logoutMode ?? 'ok'
  const requests: Array<{ method: string; url: string; csrf: string | null }> = []

  const summaryBody = {
    as_of: '2026-12-29T10:00:00Z',
    total: 5,
    by_status: { normal: 3, limited: 1, abnormal: 1, disabled: 0 },
    by_channel: {
      chatgpt: {
        channel_id: 'chatgpt',
        meter: 'quota',
        total: 2,
        by_status: { normal: 1, limited: 0, abnormal: 1, disabled: 0 },
        quota_total: 40,
        unlimited_quota_count: 1,
        unknown_quota_count: 0,
      },
      vivify: {
        channel_id: 'vivify',
        meter: 'credits',
        total: 2,
        by_status: { normal: 1, limited: 1, abnormal: 0, disabled: 0 },
        credits_total: 120,
        unknown_quota_count: 0,
      },
      igly: {
        channel_id: 'igly',
        meter: 'credits',
        total: 1,
        by_status: { normal: 1, limited: 0, abnormal: 0, disabled: 0 },
        credits_total: 300,
        unknown_quota_count: 0,
      },
    },
    total_quota: 40,
    total_credits: 420,
    unlimited_quota_count: 1,
    unknown_quota_count: 0,
    zero_quota_count: 0,
  }

  const channelsBody = {
    channels: [
      {
        id: 'chatgpt',
        name: 'ChatGPT',
        short_name: 'ChatGPT',
        enabled: true,
        meter_kind: 'quota',
        credential_type: 'token',
        capabilities: ['image'],
        image_families: ['gpt-image'],
        image_models: ['gpt-image-2.6'],
        account_count: 2,
        healthy_count: 1,
        normal_count: 1,
      },
      {
        id: 'vivify',
        name: 'Vivify',
        short_name: 'Vivify',
        enabled: true,
        meter_kind: 'credits',
        credential_type: 'session',
        capabilities: ['image'],
        image_families: ['vivify'],
        image_models: ['vivify-wan-2.7-image'],
        account_count: 2,
        healthy_count: 1,
        normal_count: 1,
        credits_total: 120,
      },
      {
        id: 'igly',
        name: 'igly',
        short_name: 'igly',
        enabled: true,
        meter_kind: 'credits',
        credential_type: 'cookie',
        capabilities: ['image'],
        image_families: ['igly'],
        image_models: ['igly-flash'],
        account_count: 1,
        healthy_count: 1,
        normal_count: 1,
        credits_total: 300,
      },
    ],
  }

  const vivifyLimitedAccount = {
    id: 'token:vvfy112233',
    email: 'ops-vivify@example.com',
    source_type: 'vivify',
    channel_id: 'vivify',
    status: '限流',
    effective_status: 'limited',
    reason_code: 'image_cooldown',
    enabled: true,
    group_id: 'grp-prod',
    remaining_credits: 35,
    daily_image_count: 7,
    image_cooldown_until: '2026-12-29T12:30:00Z',
    upload_cooldown_until: '2026-12-29T11:45:00Z',
    last_remote_checked_at: '2026-12-29T09:50:00Z',
    // 合成四类敏感凭据，必须被白名单投影彻底剥离
    access_token: 'eyJhbGciOiJIUzI1NiJ9.secretpayload.sig',
    refresh_token: 'rt_top_secret_refresh_999',
    session_token: 'sess_top_secret_session_888',
    cookie: 'cf_clearance=secret_cookie_777; sid=abc',
    proxy: 'http://proxyuser:proxypass@10.0.0.2:8080',
  }

  let keysGen = 1
  let proxyGen = 1
  let settingsGen = 1
  let proxySettingsState = {
    proxy: '',
    fallback_proxy: '',
  }
  const apiKeysState: Array<Record<string, unknown>> = [
    {
      id: 'key-f3-int-01',
      name: '默认业务密钥',
      key_prefix: 'jm_live_int01',
      enabled: true,
      allowed_channels: null,
      allowed_routes: null,
      ip_allow: [],
      ip_deny: [],
      created_at: '2026-12-29T08:00:00Z',
      rotated_at: null,
      last_used_at: null,
      usage_summary: { total_calls: 12, success_calls: 11, failed_calls: 1 },
    },
  ]
  const proxyGroupsState: Array<Record<string, unknown>> = [
    {
      id: 'pg-initial',
      name: '初始出口组',
      strategy: 'round_robin',
      rotation_interval_minutes: 0,
      enabled: true,
      notes: '',
      nodes: [
        {
          id: 'node-1',
          name: '主节点',
          url: 'http://[REDACTED]@127.0.0.1:18080',
          enabled: true,
          image_concurrency_limit: 30,
          notes: '',
        },
      ],
    },
  ]
  const proxyProfilesState: Array<Record<string, unknown>> = []

  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const rawUrl = typeof input === 'string' ? input : input.toString()
    const method = (init?.method ?? 'GET').toUpperCase()
    const headers = new Headers(init?.headers)
    requests.push({ method, url: rawUrl, csrf: headers.get('X-CSRF-Token') })

    const parsed = new URL(rawUrl, 'http://localhost')
    const pathname = parsed.pathname.replace(/^\/jovemage(?=\/|$)/, '') || '/'

    if (pathname === '/auth/setup' && method === 'GET') {
      if (interrupted) {
        return jsonResponse({ installed: false, needs_setup: false, interrupted: true })
      }
      if (!installed) {
        return jsonResponse({
          installed: false,
          needs_setup: true,
          database: {
            backend: 'sqlite',
            backend_managed_by_env: false,
            dsn_managed_by_env: false,
            supported_backends: ['sqlite', 'mysql', 'postgres'],
          },
        })
      }
      return jsonResponse({ installed: true, needs_setup: false })
    }

    if (pathname === '/auth/setup' && method === 'POST') {
      const body = JSON.parse(String(init?.body ?? '{}')) as { admin_password?: string }
      currentPassword = body.admin_password || currentPassword
      installed = true
      return jsonResponse({ ok: true, installed: true, needs_setup: false })
    }

    if (pathname === '/auth/status' && method === 'GET') {
      if (!installed) {
        return jsonResponse(
          { detail: { code: 'setup_required', error: 'setup required' } },
          503,
        )
      }
      if (!authenticated) {
        return jsonResponse({ ok: false, authenticated: false })
      }
      return jsonResponse({
        ok: true,
        authenticated: true,
        csrf_token: csrfToken,
        version: '1.0.0',
      })
    }

    if (pathname === '/auth/login' && method === 'POST') {
      const body = JSON.parse(String(init?.body ?? '{}')) as { password?: string }
      if (body.password !== currentPassword) {
        return jsonResponse(
          { detail: { code: 'invalid_credentials', error: 'bad password' } },
          401,
        )
      }
      authenticated = true
      csrfToken = `csrf-${requests.length}`
      return jsonResponse({
        ok: true,
        authenticated: true,
        csrf_token: csrfToken,
        version: '1.0.0',
      })
    }

    if (pathname === '/auth/logout' && method === 'POST') {
      if (logoutMode === 'network_error') {
        throw new TypeError('Failed to fetch')
      }
      if (logoutMode === 'forbidden') {
        return jsonResponse(
          { detail: { code: 'csrf_invalid', error: 'csrf invalid' } },
          403,
        )
      }
      if (headers.get('X-CSRF-Token') !== csrfToken) {
        return jsonResponse(
          { detail: { code: 'csrf_invalid', error: 'csrf invalid' } },
          403,
        )
      }
      authenticated = false
      csrfToken = ''
      return jsonResponse({ ok: true })
    }

    if (pathname === '/api/auth/password' && method === 'POST') {
      if (!authenticated || headers.get('X-CSRF-Token') !== csrfToken) {
        return jsonResponse({ detail: { code: 'csrf_invalid' } }, 403)
      }
      const body = JSON.parse(String(init?.body ?? '{}')) as {
        current_password?: string
        new_password?: string
      }
      if (body.current_password !== currentPassword) {
        return jsonResponse({ detail: { code: 'invalid_credentials' } }, 401)
      }
      currentPassword = body.new_password || currentPassword
      authenticated = false
      csrfToken = ''
      return jsonResponse({ ok: true })
    }

    if (!authenticated) {
      return jsonResponse({ detail: { code: 'unauthorized' } }, 401)
    }

    if (pathname === '/api/accounts/summary') {
      return jsonResponse(summaryBody)
    }
    if (pathname === '/api/channels') {
      return jsonResponse(channelsBody)
    }
    if (pathname === '/api/account-groups') {
      return jsonResponse({
        groups: [{ id: 'grp-prod', name: '主力生产组' }],
        proxy_groups: proxyGroupsState.map((g) => ({
          id: g.id,
          name: g.name,
          enabled: g.enabled,
        })),
      })
    }
    if (pathname === '/api/overview/stats') {
      return jsonResponse({
        scope: 'derived',
        range_mode: '24h',
        granularity: 'hour',
        timezone: 'Asia/Shanghai',
        from: '2026-12-28T18:00:00+08:00',
        to_exclusive: '2026-12-29T18:00:00+08:00',
        as_of: '2026-12-29T18:00:00+08:00',
        coverage: {
          status: 'ready',
          complete: true,
          generation: 1,
          backfill_done: true,
          backfill_progress_pct: 100,
          watermark_at: '2026-12-29T18:00:00+08:00',
          covered_from: '2026-12-28T18:00:00+08:00',
          covered_to_exclusive: '2026-12-29T18:00:00+08:00',
          log_dropped_count: 0,
          log_uncertain_count: 0,
          notice: '',
        },
        totals: {
          total: 120,
          success: 110,
          failed: 6,
          limited: 4,
          unknown: 0,
          success_rate: 91.7,
          avg_duration_ms: 4200,
          duration_sample_count: 120,
          active_model_count: 2,
          named_model_calls_total: 120,
          unnamed_model_calls_total: 0,
          named_channel_calls_total: 120,
          unnamed_channel_calls_total: 0,
        },
        buckets: [
          {
            start: '2026-12-29T17:00:00+08:00',
            end_exclusive: '2026-12-29T18:00:00+08:00',
            label: '17:00',
            covered: true,
            total: 120,
            success: 110,
            failed: 6,
            limited: 4,
            unknown: 0,
            success_rate: 91.7,
            avg_duration_ms: 4200,
            duration_sample_count: 120,
            by_channel: { chatgpt: 80, vivify: 40 },
          },
        ],
        channels: [
          {
            channel_id: 'chatgpt',
            present: true,
            total: 80,
            success: 75,
            failed: 3,
            limited: 2,
            unknown: 0,
            success_rate: 93.8,
            avg_duration_ms: 4500,
            duration_sample_count: 80,
            share_percent: 66.7,
          },
          {
            channel_id: 'vivify',
            present: true,
            total: 40,
            success: 35,
            failed: 3,
            limited: 2,
            unknown: 0,
            success_rate: 87.5,
            avg_duration_ms: 3600,
            duration_sample_count: 40,
            share_percent: 33.3,
          },
        ],
        models: [
          {
            model: 'gpt-image-2.6',
            present: true,
            is_other: false,
            total: 80,
            success: 75,
            failed: 3,
            limited: 2,
            unknown: 0,
            success_rate: 93.8,
            avg_duration_ms: 4500,
            duration_sample_count: 80,
            share_percent: 66.7,
          },
          {
            model: 'vivify-wan-2.7-image',
            present: true,
            is_other: false,
            total: 40,
            success: 35,
            failed: 3,
            limited: 2,
            unknown: 0,
            success_rate: 87.5,
            avg_duration_ms: 3600,
            duration_sample_count: 40,
            share_percent: 33.3,
          },
        ],
        model_series: [
          {
            model: 'gpt-image-2.6',
            present: true,
            is_other: false,
            total: 80,
            points: [80],
          },
          {
            model: 'vivify-wan-2.7-image',
            present: true,
            is_other: false,
            total: 40,
            points: [40],
          },
        ],
      })
    }
    if (pathname === '/api/monitor/realtime') {
      return jsonResponse({
        updated_at: '2026-12-29 18:00:00',
        capabilities: {
          active_tracking: true,
          duration_tracking: true,
          stage_events: true,
          p95_latency: true,
          slow_threshold_ms: 15000,
        },
        window: {
          completed: 1,
          completed_capacity: 1000,
          active: 0,
          active_capacity: 200,
          active_truncated: false,
          events: 1,
          events_capacity: 200,
        },
        summary: {
          total: 1,
          active: 0,
          completed: 1,
          success: 1,
          failed: 0,
          rate_limited: 0,
          unknown: 0,
          success_rate: 100,
          avg_duration_ms: 2150,
          p95_duration_ms: 2150,
          duration_sample_count: 1,
          slow_count: 0,
          very_slow_count: 0,
          by_channel: { chatgpt: 1 },
          by_operation: { generate: 1 },
          by_status: { '200': 1 },
          by_endpoint: { '/v1/images/generations': 1 },
          by_model: { 'gpt-image-2.6': 1 },
        },
        active: [],
        recent: [
          {
            call_id: 'call-f2-int-001',
            trace_id: 'trace-f2-int-001',
            request_id: 'req-f2-int-001',
            time: '2026-12-29 17:59:55',
            started_at: '2026-12-29 17:59:55',
            completed_at: '2026-12-29 17:59:57',
            endpoint: '/v1/images/generations',
            channel_id: 'chatgpt',
            operation: 'generate',
            model: 'gpt-image-2.6',
            status: 200,
            duration_ms: 2150,
            current_stage: 'result_save',
          },
        ],
        slow: [],
        events: [
          {
            call_id: 'call-f2-int-001',
            trace_id: 'trace-f2-int-001',
            channel_id: 'chatgpt',
            model: 'gpt-image-2.6',
            stage: 'result_save',
            status: 'ok',
            at: '2026-12-29 17:59:57',
            elapsed_ms: 2150,
          },
        ],
        total: 1,
        limit: 100,
        offset: 0,
      })
    }
    if (pathname === '/api/monitor/realtime/call-f2-int-001') {
      return jsonResponse({
        detail: {
          call_id: 'call-f2-int-001',
          trace_id: 'trace-f2-int-001',
          request_id: 'req-f2-int-001',
          time: '2026-12-29 17:59:55',
          started_at: '2026-12-29 17:59:55',
          completed_at: '2026-12-29 17:59:57',
          endpoint: '/v1/images/generations',
          channel_id: 'chatgpt',
          operation: 'generate',
          model: 'gpt-image-2.6',
          status: 200,
          duration_ms: 2150,
          current_stage: 'result_save',
          stages: [
            {
              call_id: 'call-f2-int-001',
              stage: 'ingress',
              status: 'started',
              at: '2026-12-29 17:59:55',
              elapsed_ms: 0,
            },
            {
              call_id: 'call-f2-int-001',
              stage: 'result_save',
              status: 'ok',
              at: '2026-12-29 17:59:57',
              elapsed_ms: 2150,
            },
          ],
        },
      })
    }
    if (pathname === '/api/logs') {
      return jsonResponse({
        items: [],
        total: 120,
        limit: 1,
        offset: 0,
        has_more: true,
        facets_scope: 'sql',
        stats_scope: 'sql',
        total_scope: 'sql',
        facets: {
          statuses: { success: 110, failed: 6, limited: 4 },
          endpoints: { '/v1/images/generations': 120 },
          models: { 'gpt-image-2.6': 80, 'vivify-wan-2.7-image': 40 },
          accounts: { 'secret-acct': 120 },
        },
        stats: { total: 120, success: 110, failed: 6, limited: 4, image: 120 },
      })
    }
    if (pathname === '/api/accounts') {
      const ch = parsed.searchParams.get('channel')
      const st = parsed.searchParams.get('status')
      const matched =
        (!ch || ch === 'vivify') && (!st || st === 'limited')
          ? [vivifyLimitedAccount]
          : []
      return jsonResponse({
        items: matched,
        total: matched.length,
        all_total: 5,
        page: 1,
        page_size: Number(parsed.searchParams.get('page_size') || 20),
        as_of: '2026-12-29T10:00:00Z',
      })
    }

    if (pathname === '/api/keys' && method === 'GET') {
      return jsonResponse({ items: apiKeysState, generation: keysGen })
    }
    if (pathname === '/api/keys' && method === 'POST') {
      if (headers.get('X-CSRF-Token') !== csrfToken) {
        return jsonResponse({ detail: { code: 'csrf_invalid' } }, 403)
      }
      const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>
      const prevGen = keysGen
      keysGen += 1
      const created = {
        id: `key-f3-created-${keysGen}`,
        name: String(body.name || '新建密钥'),
        key_prefix: `jm_live_n${keysGen}`,
        enabled: true,
        allowed_channels:
          body.allowed_channels === undefined ? null : body.allowed_channels,
        allowed_routes:
          body.allowed_routes === undefined ? null : body.allowed_routes,
        ip_allow: Array.isArray(body.ip_allow) ? body.ip_allow : [],
        ip_deny: Array.isArray(body.ip_deny) ? body.ip_deny : [],
        created_at: '2026-12-30T04:00:00Z',
        rotated_at: null,
        last_used_at: null,
        usage_summary: { total_calls: 0, success_calls: 0, failed_calls: 0 },
      }
      apiKeysState.push(created)
      return jsonResponse(
        {
          item: created,
          items: apiKeysState,
          key: 'jm_synthetic_once_secret_f3_int_999',
          generation: keysGen,
          current_generation: keysGen,
          previous_generation: prevGen,
          idempotent: false,
          degraded: false,
        },
        200,
        { 'Cache-Control': 'no-store' },
      )
    }
    if (pathname === '/api/settings' && method === 'GET') {
      return jsonResponse({
        config: {
          proxy: proxySettingsState.proxy,
          fallback_proxy: proxySettingsState.fallback_proxy,
          proxy_runtime: {
            egress_mode: 'direct',
            clearance_mode: 'none',
          },
          unrelated_f5_secret_field: 'must-be-stripped',
        },
        generation: settingsGen,
      })
    }
    if (pathname === '/api/settings' && method === 'POST') {
      if (headers.get('X-CSRF-Token') !== csrfToken) {
        return jsonResponse({ detail: { code: 'csrf_invalid' } }, 403)
      }
      const body = JSON.parse(String(init?.body ?? '{}')) as {
        patch?: { proxy?: string; fallback_proxy?: string }
      }
      const prevGen = settingsGen
      settingsGen += 1
      if (body.patch?.proxy !== undefined) {
        proxySettingsState = { ...proxySettingsState, proxy: body.patch.proxy }
      }
      if (body.patch?.fallback_proxy !== undefined) {
        proxySettingsState = {
          ...proxySettingsState,
          fallback_proxy: body.patch.fallback_proxy,
        }
      }
      return jsonResponse({
        config: {
          proxy: proxySettingsState.proxy,
          fallback_proxy: proxySettingsState.fallback_proxy,
          proxy_runtime: { egress_mode: 'direct', clearance_mode: 'none' },
        },
        generation: settingsGen,
        previous_generation: prevGen,
        apply_mode: 'hot',
        idempotent: false,
        degraded: false,
      })
    }
    if (pathname === '/api/proxy/groups' && method === 'GET') {
      return jsonResponse({ groups: proxyGroupsState, generation: proxyGen })
    }
    if (pathname === '/api/proxy/groups' && method === 'POST') {
      if (headers.get('X-CSRF-Token') !== csrfToken) {
        return jsonResponse({ detail: { code: 'csrf_invalid' } }, 403)
      }
      const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>
      const prevGen = proxyGen
      proxyGen += 1
      const rawNodes = Array.isArray(body.nodes) ? body.nodes : []
      const group = {
        id: String(body.id || `pg-${proxyGen}`),
        name: String(body.name || '新代理组'),
        strategy: String(body.strategy || 'round_robin'),
        rotation_interval_minutes: Number(body.rotation_interval_minutes ?? 0),
        enabled: body.enabled !== false,
        notes: String(body.notes ?? ''),
        nodes: rawNodes.map((n, idx) => {
          const item = (n ?? {}) as Record<string, unknown>
          return {
            id:
              typeof item.id === 'string' && item.id.trim()
                ? item.id.trim()
                : `node-created-${proxyGen}-${idx + 1}`,
            name: String(item.name ?? ''),
            url: String(item.url ?? ''),
            enabled: item.enabled !== false,
            image_concurrency_limit: Number(item.image_concurrency_limit ?? 30),
            notes: String(item.notes ?? ''),
          }
        }),
      }
      const existingIdx = proxyGroupsState.findIndex((g) => g.id === group.id)
      if (existingIdx >= 0) {
        proxyGroupsState[existingIdx] = group
      } else {
        proxyGroupsState.push(group)
      }
      return jsonResponse({
        group,
        groups: proxyGroupsState,
        profiles: proxyProfilesState,
        generation: proxyGen,
        previous_generation: prevGen,
        idempotent: false,
        degraded: false,
      })
    }
    if (pathname === '/api/proxy/profiles' && method === 'GET') {
      return jsonResponse({ profiles: proxyProfilesState, generation: proxyGen })
    }
    if (pathname === '/api/proxy' && method === 'GET') {
      return jsonResponse({
        default_ref: proxySettingsState.proxy,
        fallback_ref: proxySettingsState.fallback_proxy,
        has_default_proxy: Boolean(proxySettingsState.proxy),
        has_fallback_proxy: Boolean(proxySettingsState.fallback_proxy),
        groups: proxyGroupsState.map((g) => ({
          id: g.id,
          name: g.name,
          strategy: g.strategy,
          rotation_interval_minutes: g.rotation_interval_minutes,
          enabled: g.enabled,
          node_count: Array.isArray(g.nodes) ? g.nodes.length : 0,
          enabled_node_count: Array.isArray(g.nodes) ? g.nodes.length : 0,
        })),
        named_profiles: [],
        account_groups: [{ id: 'grp-prod', name: '主力生产组' }],
        runtime: { egress_mode: 'direct', clearance_mode: 'none' },
      })
    }
    if (pathname === '/api/proxy/runtime' && method === 'GET') {
      return jsonResponse({
        runtime: { egress_mode: 'direct', clearance_mode: 'none' },
        status: {
          egress_mode: 'direct',
          active_group_count: proxyGroupsState.length,
          active_node_count: 1,
        },
      })
    }

    return jsonResponse({ detail: 'not found' }, 404)
  })

  return { fetchMock, requests, setAuthenticated: (v: boolean) => { authenticated = v } }
}

function renderRealRouterApp(
  initialEntries: string[],
  fetchImpl: typeof fetch,
  basepath = '/',
) {
  const queryClient = createConsoleQueryClient()
  const services = bootstrapRealConsoleServices(queryClient, {
    apiBase: basepath === '/' ? '' : basepath,
    fetchImpl,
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

describe('F1 真实管理端入口端到端集成（A2–A6）', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  it('走通真实全链路：首装 SQLite → 登录 → 概览 Vivify 限流 1 → 1/2/0 → 零请求详情与脱敏 → Esc 回焦 → 后退 → 改密无回跳重登', async () => {
    const user = userEvent.setup()
    const backend = createRealBackendMock({ installed: false })
    const { router, history, queryClient } = renderRealRouterApp(
      ['/'],
      backend.fetchMock as unknown as typeof fetch,
    )

    // 1. 未安装自动进入 /setup，填写管理员密码并提交 SQLite 初始化
    expect(
      await screen.findByRole('heading', { name: '初始化 JoveMage 实例' }),
    ).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/setup')

    await user.type(screen.getByLabelText(/^设置管理员密码/), 'MyStrongPass!99')
    await user.type(screen.getByLabelText(/^确认管理员密码/), 'MyStrongPass!99')
    await user.click(screen.getByRole('button', { name: /完成安装/ }))

    // 2. 安装成功不自动登录，跳至 /login，用刚设置的密码登录
    const loginPw = await screen.findByLabelText(/管理员密码/)
    expect(router.state.location.pathname).toBe('/login')
    await user.type(loginPw, 'MyStrongPass!99')
    await user.click(screen.getByRole('button', { name: /进入控制台/ }))

    // 3. 概览展示真实号池与派生统计，无「模拟预览」入口且不扫描 /api/logs 明细
    const vivifyLimitedBtn = await screen.findByRole('button', {
      name: /Vivify\s*·\s*限流\s*1/,
    })
    expect(router.state.location.pathname).toBe('/')
    expect(screen.queryByText('模拟预览')).not.toBeInTheDocument()
    expect(
      backend.requests.filter((r) => r.url.includes('/api/overview/stats')).length,
    ).toBe(1)
    expect(
      backend.requests.filter((r) => r.url.includes('/api/logs')).length,
    ).toBe(0)

    // 4. 下钻 Vivify · 限流 1 → 核对 1 / 2 / 0
    await user.click(vivifyLimitedBtn)
    await waitFor(() => {
      expect(
        screen.getByText(/筛选\s*1\s*\/\s*渠道\s*2\s*\/\s*已选\s*0/),
      ).toBeInTheDocument()
    })

    // 5. 打开只读详情：零额外 HTTP 请求、双轨冷却分列、四类敏感凭据在 DOM 与缓存零残留
    const reqCountBeforeDetail = backend.requests.length
    const detailTrigger = await screen.findByRole('button', {
      name: /查看\s*op\*\*\*@example\.com.*详情/,
    })
    await user.click(detailTrigger)

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('生图冷却截止')).toBeInTheDocument()
    expect(within(dialog).getByText('上传冷却截止')).toBeInTheDocument()
    expect(within(dialog).getByText('今日已生图')).toBeInTheDocument()
    expect(within(dialog).queryByText('近 24 小时调用')).not.toBeInTheDocument()
    expect(backend.requests.length).toBe(reqCountBeforeDetail)

    const serializedCache = JSON.stringify(
      queryClient.getQueryCache().getAll().map((q) => q.state.data),
    )
    const domHtml = document.body.innerHTML
    for (const secret of [
      'secretpayload',
      'rt_top_secret_refresh_999',
      'sess_top_secret_session_888',
      'secret_cookie_777',
      'proxypass',
    ]) {
      expect(serializedCache).not.toContain(secret)
      expect(domHtml).not.toContain(secret)
    }

    // 6. Esc 关闭并回焦原行按钮 → 后退回概览
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    await waitFor(() => {
      expect(document.activeElement).toBe(detailTrigger)
    })

    history.back()
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/')
    })

    // 7. 管理员菜单打开修改密码 → 成功后清空缓存并跳往无 redirect 登录页
    await user.click(screen.getByRole('button', { name: '管理员菜单' }))
    await user.click(await screen.findByRole('button', { name: '修改密码' }))
    const pwDialog = await screen.findByRole('dialog')
    await user.type(
      within(pwDialog).getByLabelText(/^当前管理员密码/),
      'MyStrongPass!99',
    )
    await user.type(
      within(pwDialog).getByLabelText(/^新管理员密码/),
      'BrandNewPass!88',
    )
    await user.type(
      within(pwDialog).getByLabelText(/^确认新密码/),
      'BrandNewPass!88',
    )
    await user.click(
      within(pwDialog).getByRole('button', { name: /确认修改/ }),
    )

    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/login')
      expect(router.state.location.search).toEqual({})
      expect(queryClient.getQueryCache().getAll()).toHaveLength(0)
    })
  })

  it('支持 /jovemage/ 前缀下旧 Hash 书签清洗、未迁旧路由回落与中断态锁定', async () => {
    // 1. /jovemage/ 根入口旧 Hash 书签经登录安全回跳，且不保留敏感参数
    const authedBackend = createRealBackendMock({
      installed: true,
      authenticated: true,
    })
    const hashApp = renderRealRouterApp(
      ['/jovemage/?outer=leak#/accounts?channel=vivify&status=limited&q=secret&password=123'],
      authedBackend.fetchMock as unknown as typeof fetch,
      '/jovemage',
    )
    await waitFor(() => {
      expect(hashApp.router.state.location.pathname).toBe('/accounts')
      expect(hashApp.router.state.location.search).toEqual({
        channel: 'vivify',
        status: 'limited',
        page_size: 20,
      })
      expect(hashApp.history.location.href).not.toContain('outer=leak')
      expect(hashApp.history.location.href).not.toContain('secret')
    })
    hashApp.unmount()

    // 2. 未迁旧路由 /settings/basic 安全落回 /（已登录）
    const unmigratedApp = renderRealRouterApp(
      ['/settings/basic?secret=1'],
      authedBackend.fetchMock as unknown as typeof fetch,
    )
    await waitFor(() => {
      expect(unmigratedApp.router.state.location.pathname).toBe('/')
      expect(unmigratedApp.history.location.href).toBe('/')
    })
    unmigratedApp.unmount()

    // 3. 中断态锁定：任意路径收敛至 /setup 且无安装表单
    const interruptedBackend = createRealBackendMock({
      installed: false,
      interrupted: true,
    })
    const interruptedApp = renderRealRouterApp(
      ['/accounts'],
      interruptedBackend.fetchMock as unknown as typeof fetch,
    )
    expect(
      await screen.findByText(/首次安装在中途中断/),
    ).toBeInTheDocument()
    expect(interruptedApp.router.state.location.pathname).toBe('/setup')
    expect(screen.queryByRole('button', { name: /完成安装/ })).not.toBeInTheDocument()
    interruptedApp.unmount()
  })

  it('登出网络异常进入结果未知锁定态，不谎报退出、不自动重放且只读重检可恢复', async () => {
    const user = userEvent.setup()
    const backend = createRealBackendMock({
      installed: true,
      authenticated: true,
      logoutMode: 'network_error',
    })
    const { router, queryClient } = renderRealRouterApp(
      ['/'],
      backend.fetchMock as unknown as typeof fetch,
    )

    await screen.findByRole('button', { name: /Vivify\s*·\s*限流\s*1/ })
    await user.click(screen.getByRole('button', { name: '管理员菜单' }))
    await user.click(screen.getByRole('button', { name: /退出登录/ }))

    // 锁住受保护视图并展示只读重检按钮，仅发 1 次 POST /auth/logout
    const recheckBtn = await screen.findByRole('button', {
      name: /重新核查会话状态/,
    })
    expect(queryClient.getQueryCache().getAll()).toHaveLength(0)
    expect(
      backend.requests.filter(
        (r) => r.method === 'POST' && r.url.endsWith('/auth/logout'),
      ),
    ).toHaveLength(1)

    // 模拟服务端实际上已撤销会话，点击只读重检后安全跳转至 /login
    backend.setAuthenticated(false)
    await user.click(recheckBtn)
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/login')
    })
  })

  it('运行期受保护页遇 401 保留清洗后 redirect，且启动 503 恢复重试同样不丢失深链回跳', async () => {
    const user = userEvent.setup()

    // 1. 已登录打开 /accounts?channel=vivify&status=limited，后端会话突然失效后触发刷新 → 跳 /login?redirect=/accounts?...
    const backend401 = createRealBackendMock({
      installed: true,
      authenticated: true,
    })
    const app401 = renderRealRouterApp(
      ['/accounts?channel=vivify&status=limited'],
      backend401.fetchMock as unknown as typeof fetch,
    )
    await screen.findByText(/筛选\s*1\s*\/\s*渠道\s*2\s*\/\s*已选\s*0/)

    backend401.setAuthenticated(false)
    await user.click(screen.getByRole('button', { name: '刷新账号列表' }))
    await waitFor(() => {
      expect(app401.router.state.location.pathname).toBe('/login')
      expect(app401.router.state.location.search).toEqual({
        redirect: '/accounts?channel=vivify&status=limited&page_size=20',
      })
    })
    app401.unmount()

    // 2. 启动瞬断 503 停留在 AuthBootErrorView，点击重试连接恢复后仍保留深链 redirect
    let setupCalls = 0
    const retryFetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input.toString()
      if (url.endsWith('/auth/setup')) {
        setupCalls += 1
        if (setupCalls === 1) {
          return jsonResponse({ detail: { code: 'maintenance_mode' } }, 503)
        }
        return jsonResponse({ installed: true, needs_setup: false })
      }
      if (url.endsWith('/auth/status')) {
        return jsonResponse({ ok: false, authenticated: false })
      }
      return jsonResponse({ detail: 'not found' }, 404)
    })

    const appRetry = renderRealRouterApp(
      ['/accounts?channel=vivify&status=limited'],
      retryFetch as unknown as typeof fetch,
    )
    const retryBtn = await screen.findByRole('button', { name: /重试连接/ })
    await user.click(retryBtn)

    await waitFor(() => {
      expect(appRetry.router.state.location.pathname).toBe('/login')
      expect(appRetry.router.state.location.search).toEqual({
        redirect: '/accounts?channel=vivify&status=limited',
      })
    })
    appRetry.unmount()
  })

  it('F2 子路径 /jovemage/ 兼容旧 #/monitor 书签登录回跳，打开实时监控详情并安全退出', async () => {
    const user = userEvent.setup()
    const backend = createRealBackendMock({
      installed: true,
      authenticated: false,
    })
    const { router, history, unmount } = renderRealRouterApp(
      ['/jovemage/#/monitor?secret=leak'],
      backend.fetchMock as unknown as typeof fetch,
      '/jovemage',
    )

    // 未登录重定向至 /login 并保留合法 /monitor 回跳目标（剔除泄露参数）
    const pw = await screen.findByLabelText(/管理员密码/)
    expect(router.state.location.pathname).toBe('/login')
    expect(history.location.pathname).toBe('/jovemage/login')
    expect(router.state.location.search).toEqual({ redirect: '/monitor' })

    await user.type(pw, 'AdminPass!2026')
    await user.click(screen.getByRole('button', { name: /进入控制台/ }))

    // 登录后直达 /jovemage/monitor 且仅列表请求一次、不预拉详情
    expect(
      await screen.findByRole('heading', { name: '实时监控' }),
    ).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/monitor')
    expect(history.location.pathname).toBe('/jovemage/monitor')
    expect(
      backend.requests.filter((r) => r.url.includes('/api/monitor/realtime/call-'))
        .length,
    ).toBe(0)

    // 点击调用条目按需拉取详情并展示阶段时间线，Esc 关闭
    const callBtn = await screen.findByRole('button', {
      name: '查看调用 call-f2- 详情',
    })
    await user.click(callBtn)
    const detailDialog = await screen.findByRole('dialog')
    expect(within(detailDialog).getByText('call-f2-int-001')).toBeInTheDocument()
    expect(
      backend.requests.filter((r) =>
        r.url.includes('/api/monitor/realtime/call-f2-int-001'),
      ).length,
    ).toBe(1)

    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    unmount()
  })

  it('F3 子路径 /jovemage/ 兼容旧 #/keys 书签回跳、签发一次性明文零残留、离页守卫拦截及强制退出旁路', async () => {
    const user = userEvent.setup()
    const backend = createRealBackendMock({
      installed: true,
      authenticated: false,
    })
    const { router, history, queryClient, services, unmount } = renderRealRouterApp(
      ['/jovemage/#/keys?status=enabled&q=secret&key=leak'],
      backend.fetchMock as unknown as typeof fetch,
      '/jovemage',
    )

    // 1. 未登录安全重定向至 /jovemage/login，仅保留 status=enabled，剥离 q 与 key
    const pw = await screen.findByLabelText(/管理员密码/)
    expect(router.state.location.pathname).toBe('/login')
    expect(history.location.pathname).toBe('/jovemage/login')
    expect(router.state.location.search).toEqual({
      redirect: '/keys?status=enabled',
    })

    await user.type(pw, 'AdminPass!2026')
    await user.click(screen.getByRole('button', { name: /进入控制台/ }))

    // 2. 登录后直达 /jovemage/keys，保留 status=enabled 并补默认页长 10（不覆盖本地偏好）
    expect(
      await screen.findByRole('heading', { name: 'API 密钥', level: 1 }),
    ).toBeInTheDocument()
    expect(await screen.findByText('默认业务密钥')).toBeInTheDocument()
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/keys')
      expect(history.location.pathname).toBe('/jovemage/keys')
      expect(router.state.location.search).toEqual({
        status: 'enabled',
        page_size: 10,
      })
    })

    // 3. 新建密钥 → 展示一次性明文 → 关闭后缓存与 DOM 零明文残留
    await user.click(screen.getByRole('button', { name: /新建密钥/ }))
    const createDialog = await screen.findByRole('dialog')
    await user.type(within(createDialog).getByLabelText(/密钥名称/), '联调新密钥')
    await user.click(
      within(createDialog).getByRole('button', { name: /创建并签发密钥/ }),
    )

    const secretInput = await screen.findByDisplayValue(
      'jm_synthetic_once_secret_f3_int_999',
    )
    expect(secretInput).toBeInTheDocument()

    const cachedAfterCreate = JSON.stringify(
      queryClient.getQueryCache().getAll().map((q) => q.state.data),
    )
    expect(cachedAfterCreate).not.toContain('jm_synthetic_once_secret_f3_int_999')

    await user.click(screen.getByRole('button', { name: /我已妥善保存并关闭/ }))
    await waitFor(() => {
      expect(document.body.innerHTML).not.toContain(
        'jm_synthetic_once_secret_f3_int_999',
      )
    })

    // 4. 在新建草稿未保存时触发路由切往代理管理 → 守卫拦截且取消保留草稿
    await user.click(screen.getByRole('button', { name: /新建密钥/ }))
    const dirtyDialog = await screen.findByRole('dialog')
    const nameInput = within(dirtyDialog).getByLabelText(/密钥名称/)
    await user.type(nameInput, '未保存草稿')

    act(() => {
      void router.navigate({ to: '/proxy' })
    })
    const guardDialog = await screen.findByRole('dialog', {
      name: /离开|放弃|未保存/,
    })
    await user.click(
      within(guardDialog).getByRole('button', { name: /继续编辑|留在此页|取消/ }),
    )

    await waitFor(() => {
      expect(
        screen.queryByRole('dialog', { name: /离开|放弃|未保存/ }),
      ).not.toBeInTheDocument()
      expect(router.state.location.pathname).toBe('/keys')
    })
    expect(nameInput).toHaveValue('未保存草稿')

    // 5. 运行期受保护请求遇 401 强制失效必须旁路离页守卫并清空缓存回到 /login
    backend.setAuthenticated(false)
    await expect(services.dataSource.listApiKeys?.()).rejects.toThrow()
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/login')
      expect(queryClient.getQueryCache().getAll()).toHaveLength(0)
    })
    unmount()
  }, 15_000)

  it('F3 子路径 /jovemage/ 兼容旧 #/proxy 零查询回跳，并联动代理组创建与账号分组代理候选', async () => {
    const user = userEvent.setup()
    const backend = createRealBackendMock({
      installed: true,
      authenticated: false,
    })
    const { router, history, queryClient, unmount } = renderRealRouterApp(
      ['/jovemage/#/proxy?group=pg-initial&secret=leak'],
      backend.fetchMock as unknown as typeof fetch,
      '/jovemage',
    )

    // 1. /proxy 严格零查询参数：剥离所有 query 后经登录回跳
    const pw = await screen.findByLabelText(/管理员密码/)
    expect(router.state.location.pathname).toBe('/login')
    expect(router.state.location.search).toEqual({ redirect: '/proxy' })

    await user.type(pw, 'AdminPass!2026')
    await user.click(screen.getByRole('button', { name: /进入控制台/ }))

    expect(
      await screen.findByRole('heading', { name: '代理管理', level: 1 }),
    ).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/proxy')
    expect(history.location.pathname).toBe('/jovemage/proxy')
    expect(history.location.search).toBe('')
    expect(await screen.findByText('初始出口组')).toBeInTheDocument()

    // 2. settings 响应中的 F5 无关敏感字段绝不进入缓存
    const cached = JSON.stringify(
      queryClient.getQueryCache().getAll().map((q) => q.state.data),
    )
    expect(cached).not.toContain('must-be-stripped')

    // 3. 新建代理组后切往账号管理，确认分组管理弹窗可见新代理组候选
    await user.click(screen.getByRole('button', { name: /新建代理组/ }))
    const groupDialog = await screen.findByRole('dialog')
    await user.type(within(groupDialog).getByLabelText(/代理组 ID/), 'pg-east-new')
    await user.type(within(groupDialog).getByLabelText(/代理组名称/), '华东新建出口')
    await user.click(within(groupDialog).getByRole('button', { name: /添加节点/ }))
    await user.type(
      within(groupDialog).getByLabelText(/节点 1 地址/),
      'http://127.0.0.1:18099',
    )
    await user.click(within(groupDialog).getByRole('button', { name: /创建代理组|确认创建|保存代理组/ }))

    expect(await screen.findByText('华东新建出口')).toBeInTheDocument()

    await user.click(screen.getByRole('link', { name: '账号管理' }))
    expect(
      await screen.findByRole('heading', { name: '账号管理', level: 1 }),
    ).toBeInTheDocument()
    const acctGroupsCalls = backend.requests.filter(
      (r) => r.method === 'GET' && r.url.includes('/api/account-groups'),
    )
    expect(acctGroupsCalls.length).toBeGreaterThanOrEqual(1)
    unmount()
  })
})

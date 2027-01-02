import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { bootstrapRealConsoleServices } from '@/api/bootstrap'
import {
  getActivePrivateMediaUrlCount,
  revokeAllActivePrivateMediaUrls,
} from '@/api/mediaBinary'
import { TooltipProvider } from '@/components/ui/tooltip'
import { consumeLegacyTasksRedirectNotice } from '@/components/layout/consoleRouteNav'
import { ConsoleServicesProvider } from '@/contracts/context'
import { createDemoServices } from '@/test/fixtures/mockConsoleServices'
import {
  clearOpsHandoff,
  peekOpsHandoffTargetPath,
  setOpsHandoff,
} from '@/lib/opsHandoff'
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
    await user.click(screen.getByRole('button', { name: '近 7 日' }))
    await user.click(screen.getByRole('button', { name: '确认' }))
    await waitFor(() => {
      expect(screen.getAllByText('5,233').length).toBeGreaterThan(0)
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
    expect(await screen.findByRole('button', { name: /日期范围：.*近 7 日/ })).toBeInTheDocument()
    await waitFor(() => {
      expect(screen.getAllByText('5,233').length).toBeGreaterThan(0)
    })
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

/** 最小合法 1×1 透明 PNG 二进制（用于私图与缩略图受控读取集成测试） */
const MINIMAL_1X1_PNG_BYTES = new Uint8Array([
  0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
  0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
  0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
  0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
  0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
  0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
  0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
  0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
  0x42, 0x60, 0x82,
])

function pngImageResponse() {
  return new Response(new Uint8Array(MINIMAL_1X1_PNG_BYTES), {
    status: 200,
    headers: {
      'Content-Type': 'image/png',
      'Cache-Control': 'no-store',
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
  const requests: Array<{
    method: string
    url: string
    csrf: string | null
    body?: string | null
  }> = []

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

  // F4 日志、图片任务、图库与待核验合成内存态
  let logsGen = 1
  let tagsGen = 1
  const systemLogsState: Array<Record<string, unknown>> = [
    {
      id: 'log-f4-int-001',
      time: '2026-12-30T06:00:00Z',
      type: 'call',
      channel: 'chatgpt',
      channel_id: 'chatgpt',
      status: 'success',
      summary: '生成图片成功（gpt-image-2.6）',
      detail: {
        endpoint: '/v1/images/generations',
        model: 'gpt-image-2.6',
        status: 'success',
        status_code: 200,
        duration_ms: 3420,
        task_id: 'task-f4-succeeded-001',
        channel: 'chatgpt',
        channel_id: 'chatgpt',
        line_id: 'web',
        operation: 'generate',
        caller_kind: 'api_key',
        api_key_id: 'key-f3-int-01',
        key_id: 'key-f3-int-01',
        key_name: '默认业务密钥',
        account_id: 'acct-chatgpt-01',
        account_email: 'ops-chatgpt@example.com',
        trace_id: 'trace-f4-int-001',
        request_id: 'req-f4-int-001',
        requested_count: 2,
        succeeded_count: 2,
        started_at: '2026-12-30T06:00:00Z',
        ended_at: '2026-12-30T06:00:03Z',
        timeline: [
          {
            stage: 'ingress',
            status: 'ok',
            at: '2026-12-30T06:00:00Z',
            elapsed_ms: 12,
          },
          {
            stage: 'upstream_generate',
            status: 'ok',
            at: '2026-12-30T06:00:03Z',
            elapsed_ms: 3180,
          },
          {
            stage: 'result_save',
            status: 'ok',
            at: '2026-12-30T06:00:03Z',
            elapsed_ms: 3420,
          },
        ],
      },
    },
    {
      id: 'log-f4-int-002',
      time: '2026-12-30T05:45:00Z',
      type: 'call',
      channel: 'vivify',
      channel_id: 'vivify',
      status: 'limited',
      summary: 'Vivify 窗口限流',
      detail: {
        endpoint: '/v1/images/generations',
        model: 'vivify-wan-2.7-image',
        status: 'limited',
        status_code: 429,
        duration_ms: 680,
        channel: 'vivify',
        channel_id: 'vivify',
        account_id: 'token:vvfy112233',
      },
    },
  ]

  const imageTasksState: Array<Record<string, unknown>> = [
    {
      task_id: 'task-f4-succeeded-001',
      created_at: 1798610400,
      updated_at: 1798610403,
      operation: 'generate',
      channel_id: 'chatgpt',
      line_id: 'web',
      model: 'gpt-image-2.6',
      caller_kind: 'api_key',
      caller_label: '默认业务密钥',
      status: 'succeeded',
      requested_count: 2,
      succeeded_count: 2,
      elapsed_ms: 3420,
      generation_state: 'succeeded',
      settlement_state: 'settled',
      storage_summary: {
        total: 2,
        local_available: 2,
        staging_available: 0,
        webdav_available: 2,
        pending_sync: 0,
        sync_failed: 0,
        expired: 0,
        unavailable: 0,
      },
      recovery_state: 'none',
      recovery_reason_code: '',
    },
    {
      task_id: 'task-f4-pending-002',
      created_at: 1798610100,
      updated_at: 1798610115,
      operation: 'edit',
      channel_id: 'chatgpt',
      line_id: 'codex',
      model: 'gpt-image-2.6',
      caller_kind: 'admin_diagnostic',
      caller_label: '管理员诊断',
      status: 'pending_verification',
      requested_count: 1,
      succeeded_count: 0,
      elapsed_ms: 15200,
      generation_state: 'pending_verification',
      settlement_state: 'not_succeeded',
      storage_summary: {
        total: 0,
        local_available: 0,
        staging_available: 0,
        webdav_available: 0,
        pending_sync: 0,
        sync_failed: 0,
        expired: 0,
        unavailable: 0,
      },
      recovery_state: 'awaiting_manual_verification',
      recovery_reason_code: 'post_accept_disconnect',
    },
  ]

  const imageTaskDetailsMap: Record<string, Record<string, unknown>> = {
    'task-f4-succeeded-001': {
      item: {
        ...imageTasksState[0],
        account_alias: 'ops-chatgpt@example.com',
        error_code: '',
        error_http_status: 0,
      },
      artifacts: [
        {
          image_index: 0,
          rel: '2026-12-30/f4-int-001.png',
          url: '/images/2026-12-30/f4-int-001.png',
          thumbnail_url: '/image-thumbnails/2026-12-30/f4-int-001.png',
          mime_type: 'image/png',
          size: MINIMAL_1X1_PNG_BYTES.byteLength,
          width: 1024,
          height: 1024,
          storage_mode: 'local+webdav',
          replica_status: 'synced',
          local_available: true,
          staging_available: false,
          webdav_available: true,
          webdav_node_id: 'wd-main',
          webdav_node_disabled: false,
          local_expired: false,
          remote_expired: false,
          remote_expires_in_seconds: null,
          last_sync_error: '',
          readable: true,
          status_code: 'available',
        },
        {
          image_index: 1,
          rel: '2026-12-30/f4-int-002.png',
          url: '/images/2026-12-30/f4-int-002.png',
          thumbnail_url: '/image-thumbnails/2026-12-30/f4-int-002.png',
          mime_type: 'image/png',
          size: MINIMAL_1X1_PNG_BYTES.byteLength,
          width: 1024,
          height: 1024,
          storage_mode: 'local+webdav',
          replica_status: 'synced',
          local_available: true,
          staging_available: false,
          webdav_available: true,
          webdav_node_id: 'wd-main',
          webdav_node_disabled: false,
          local_expired: false,
          remote_expired: false,
          remote_expires_in_seconds: null,
          last_sync_error: '',
          readable: true,
          status_code: 'available',
        },
      ],
      settlement: {
        state: 'settled',
        task_usage_recorded: true,
        dedup_usage_settled: true,
        usage_entry_present: true,
        usage_entry_aggregated_or_pruned: false,
        settled_count: 2,
      },
      recovery: {
        state: 'none',
        reason_code: '',
        can_auto_recover: false,
        external_attempts: 0,
        max_external_attempts: 3,
        local_attempts: 0,
        next_attempt_at: 0,
        deadline_at: 0,
        source: '',
      },
      related_logs: {
        items: [
          {
            id: 'log-f4-int-001',
            time: '2026-12-30T06:00:00Z',
            status_code: 200,
            status_bucket: 'success',
            endpoint: '/v1/images/generations',
            channel_id: 'chatgpt',
            model: 'gpt-image-2.6',
            error_code: '',
            summary: '生成图片成功（gpt-image-2.6）',
          },
        ],
        truncated: false,
      },
      as_of: '2026-12-30T06:05:00Z',
    },
    'task-f4-pending-002': {
      item: {
        ...imageTasksState[1],
        account_alias: 'ops-codex@example.com',
        error_code: 'verification_pending',
        error_http_status: 504,
        // 故意在任务详情线缆上夹带敏感令牌，验证解析层彻底剔除、不泄露至 DOM/缓存
        resolution_token: 'rtok_f4_int_secret_999',
      },
      artifacts: [],
      settlement: {
        state: 'not_succeeded',
        task_usage_recorded: false,
        dedup_usage_settled: false,
        usage_entry_present: false,
        usage_entry_aggregated_or_pruned: false,
        settled_count: 0,
      },
      recovery: {
        state: 'awaiting_manual_verification',
        reason_code: 'post_accept_disconnect',
        can_auto_recover: false,
        external_attempts: 3,
        max_external_attempts: 3,
        local_attempts: 2,
        next_attempt_at: 0,
        deadline_at: 0,
        source: 'image_task',
      },
      related_logs: {
        items: [],
        truncated: false,
      },
      as_of: '2026-12-30T06:05:00Z',
    },
  }

  const galleryPage1Items: Array<Record<string, unknown>> = [
    {
      rel: '2026-12-30/f4-int-001.png',
      path: '2026-12-30/f4-int-001.png',
      name: 'f4-int-001.png',
      filename: 'f4-int-001.png',
      type: 'image',
      storage: 'local+webdav',
      created_at: '2026-12-30T06:00:03Z',
      date: '2026-12-30',
      mtime: 1798610403,
      size: MINIMAL_1X1_PNG_BYTES.byteLength,
      width: 1024,
      height: 1024,
      sha256: 'f4intsha001',
      url: '/images/2026-12-30/f4-int-001.png',
      thumbnail_url: '/image-thumbnails/2026-12-30/f4-int-001.png',
      tags: ['联调', '海报'],
      channel_id: 'chatgpt',
      model: 'gpt-image-2.6',
      operation: 'generate',
      task_id: 'task-f4-succeeded-001',
      call_id: 'call-f4-int-001',
      trace_id: 'trace-f4-int-001',
      local: true,
      webdav: true,
      staging_available: false,
      expired: false,
      local_expired: false,
      remote_expired: false,
      expires_in_seconds: 86400,
      remote_expires_in_seconds: null,
      first_verified_at: '2026-12-30T06:01:00Z',
      webdav_node_id: 'wd-main',
      webdav_node_disabled: false,
      replica_status: 'synced',
      last_sync_error: '',
    },
    {
      rel: '2026-12-30/f4-int-002.png',
      path: '2026-12-30/f4-int-002.png',
      name: 'f4-int-002.png',
      filename: 'f4-int-002.png',
      type: 'image',
      storage: 'local+webdav',
      created_at: '2026-12-30T06:00:04Z',
      date: '2026-12-30',
      mtime: 1798610404,
      size: MINIMAL_1X1_PNG_BYTES.byteLength,
      width: 1024,
      height: 1024,
      sha256: 'f4intsha002',
      url: '/images/2026-12-30/f4-int-002.png',
      thumbnail_url: '/image-thumbnails/2026-12-30/f4-int-002.png',
      tags: ['联调'],
      channel_id: 'chatgpt',
      model: 'gpt-image-2.6',
      operation: 'generate',
      task_id: 'task-f4-succeeded-001',
      call_id: 'call-f4-int-001',
      trace_id: 'trace-f4-int-001',
      local: true,
      webdav: true,
      staging_available: false,
      expired: false,
      local_expired: false,
      remote_expired: false,
      expires_in_seconds: 86400,
      remote_expires_in_seconds: null,
      first_verified_at: '2026-12-30T06:01:00Z',
      webdav_node_id: 'wd-main',
      webdav_node_disabled: false,
      replica_status: 'synced',
      last_sync_error: '',
    },
  ]
  const galleryPage2Items: Array<Record<string, unknown>> = [
    {
      rel: '2026-12-29/f4-int-page2.png',
      path: '2026-12-29/f4-int-page2.png',
      name: 'f4-int-page2.png',
      filename: 'f4-int-page2.png',
      type: 'image',
      storage: 'local',
      created_at: '2026-12-29T10:00:00Z',
      date: '2026-12-29',
      mtime: 1798538400,
      size: MINIMAL_1X1_PNG_BYTES.byteLength,
      width: 512,
      height: 512,
      sha256: 'f4intsha003',
      url: '/images/2026-12-29/f4-int-page2.png',
      thumbnail_url: '/image-thumbnails/2026-12-29/f4-int-page2.png',
      tags: ['历史'],
      channel_id: 'vivify',
      model: 'vivify-wan-2.7-image',
      operation: 'generate',
      task_id: 'task-f4-other-003',
      call_id: 'call-f4-int-003',
      trace_id: 'trace-f4-int-003',
      local: true,
      webdav: false,
      staging_available: false,
      expired: false,
      local_expired: false,
      remote_expired: false,
      expires_in_seconds: 86400,
      remote_expires_in_seconds: null,
      first_verified_at: '',
      webdav_node_id: '',
      webdav_node_disabled: false,
      replica_status: 'local_only',
      last_sync_error: '',
    },
  ]
  let galleryTagsState: string[] = ['联调', '海报', '历史']

  const pendingVerificationsState: Array<Record<string, unknown>> = [
    {
      task_id: 'task-f4-pending-002',
      source: 'image_task',
      caller_kind: 'admin_diagnostic',
      caller_label: '管理员诊断',
      operation: 'edit',
      channel_id: 'chatgpt',
      line_id: 'codex',
      model: 'gpt-image-2.6',
      account_alias: 'ops-codex@example.com',
      requested_count: 1,
      outbound_count: 1,
      succeeded_count: 0,
      status: 'pending_verification',
      usage_recorded: false,
      error_http_status: 504,
      error_code: 'verification_pending',
      error_type: 'upstream_timeout',
      error_message: '受理后断连，等待人工核验',
      created_at: 1798610100,
      updated_at: 1798610115,
      elapsed_ms: 15200,
      recovery_state: 'awaiting_manual_verification',
      recovery_reason_code: 'post_accept_disconnect',
      resolution_token: 'rtok_f4_int_secret_999',
    },
  ]

  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const rawUrl = typeof input === 'string' ? input : input.toString()
    const method = (init?.method ?? 'GET').toUpperCase()
    const headers = new Headers(init?.headers)
    requests.push({
      method,
      url: rawUrl,
      csrf: headers.get('X-CSRF-Token'),
      body: typeof init?.body === 'string' ? init.body : null,
    })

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
    if (pathname === '/api/logs' && method === 'GET') {
      const filterType = (parsed.searchParams.get('type') || '').trim().toLowerCase()
      const filterChannel = (parsed.searchParams.get('channel') || '').trim().toLowerCase()
      const filterStatus = (parsed.searchParams.get('status') || '').trim().toLowerCase()
      const limit = Number(parsed.searchParams.get('limit') || 20)
      const offset = Number(parsed.searchParams.get('offset') || 0)

      const filtered = systemLogsState.filter((item) => {
        if (filterType && filterType !== 'all' && String(item.type) !== filterType) {
          return false
        }
        if (filterChannel && filterChannel !== 'all' && String(item.channel) !== filterChannel) {
          return false
        }
        if (filterStatus && filterStatus !== 'all' && String(item.status) !== filterStatus) {
          return false
        }
        return true
      })
      const paged = filtered.slice(offset, offset + limit)
      return jsonResponse({
        items: paged,
        total: filtered.length,
        limit,
        offset,
        has_more: offset + paged.length < filtered.length,
        facets_scope: 'sql',
        stats_scope: 'sql',
        total_scope: 'sql',
        facets: {
          statuses: { success: 1, limited: 1 },
          endpoints: { '/v1/images/generations': filtered.length },
          models: { 'gpt-image-2.6': 1, 'vivify-wan-2.7-image': 1 },
          accounts: { 'acct-chatgpt-01': 1, 'token:vvfy112233': 1 },
        },
        stats: {
          total: filtered.length,
          success: filtered.filter((item) => item.status === 'success').length,
          failed: filtered.filter((item) => item.status === 'failed').length,
          limited: filtered.filter((item) => item.status === 'limited').length,
          image: filtered.length,
        },
      })
    }
    if (pathname === '/api/logs/delete' && method === 'POST') {
      if (headers.get('X-CSRF-Token') !== csrfToken) {
        return jsonResponse({ detail: { code: 'csrf_invalid' } }, 403)
      }
      const body = JSON.parse(String(init?.body ?? '{}')) as { ids?: string[] }
      const targetIds = new Set(Array.isArray(body.ids) ? body.ids : [])
      const prevLen = systemLogsState.length
      for (let i = systemLogsState.length - 1; i >= 0; i -= 1) {
        if (targetIds.has(String(systemLogsState[i]?.id ?? ''))) {
          systemLogsState.splice(i, 1)
        }
      }
      const removed = prevLen - systemLogsState.length
      const prevGen = logsGen
      logsGen += 1
      return jsonResponse({
        removed,
        generation: logsGen,
        current_generation: logsGen,
        previous_generation: prevGen,
        idempotent: false,
        degraded: false,
      })
    }
    if (pathname === '/api/runtime-logs' && method === 'GET') {
      const limit = Number(parsed.searchParams.get('limit') || 500)
      return jsonResponse({
        items: [
          {
            id: 'rt-f4-001',
            time: '2026-12-30T06:01:00Z',
            level: 'info',
            message: 'image gateway ready',
            source: 'memory',
          },
        ],
        total: 1,
        limit,
        offset: 0,
        sources: { memory: true, files: [] },
      })
    }
    if (pathname === '/api/image-tasks' && method === 'GET') {
      const filterChannel = (parsed.searchParams.get('channel') || '').trim().toLowerCase()
      const filterStatus = (parsed.searchParams.get('status') || '').trim().toLowerCase()
      const exactTaskId = (parsed.searchParams.get('task_id') || '').trim()
      const page = Math.max(1, Number(parsed.searchParams.get('page') || 1))
      const rawPageSize = Number(parsed.searchParams.get('page_size') || 20)
      const pageSize = rawPageSize === 50 || rawPageSize === 100 ? rawPageSize : 20

      const matched = imageTasksState.filter((task) => {
        if (exactTaskId && String(task.task_id) !== exactTaskId) return false
        if (filterChannel && filterChannel !== 'all' && String(task.channel_id) !== filterChannel) {
          return false
        }
        if (filterStatus && filterStatus !== 'all' && String(task.status) !== filterStatus) {
          return false
        }
        return true
      })
      const start = (page - 1) * pageSize
      return jsonResponse({
        items: matched.slice(start, start + pageSize),
        total: matched.length,
        page,
        page_size: pageSize,
        as_of: '2026-12-30T06:05:00Z',
      })
    }
    const imageTaskDetailMatch = pathname.match(/^\/api\/image-tasks\/([^/]+)$/)
    if (imageTaskDetailMatch && method === 'GET') {
      const decodedTaskId = decodeURIComponent(imageTaskDetailMatch[1]!)
      const detail = imageTaskDetailsMap[decodedTaskId]
      if (!detail) {
        return jsonResponse({ detail: { code: 'not_found', error: 'task not found' } }, 404)
      }
      return jsonResponse(detail)
    }
    if (pathname === '/api/calls' && method === 'GET') {
      const filterOp = (parsed.searchParams.get('operation') || '').trim().toLowerCase()
      const filterChannel = (parsed.searchParams.get('channel') || '').trim().toLowerCase()
      const filterLine = (parsed.searchParams.get('line') || '').trim().toLowerCase()
      const filterStatus = (parsed.searchParams.get('status') || '').trim().toLowerCase()
      const page = Math.max(1, Number(parsed.searchParams.get('page') || 1))
      const rawPageSize = Number(parsed.searchParams.get('page_size') || 50)
      const pageSize = rawPageSize === 200 || rawPageSize === 500 ? rawPageSize : 50

      const allCalls: Array<Record<string, unknown>> = [
        {
          seq_id: 101,
          call_id: 'call-f4-int-001',
          instance_generation: 1,
          request_id: 'req-f4-int-001',
          trace_id: 'trace-f4-int-001',
          caller_kind: 'api_key',
          api_key_id: 'key-prod',
          api_key_name: '生产应用密钥',
          endpoint: '/v1/images/generations',
          method: 'POST',
          operation: 'generate',
          channel_id: 'chatgpt',
          line_id: 'web',
          model: 'gpt-image-2.6',
          account_id: 'acct-chatgpt-web-01',
          account_label: 'acct-chatgpt-web-01',
          task_id: 'task-f4-succeeded-001',
          idempotency_outcome: 'created',
          http_status: 200,
          final_status: 'succeeded',
          task_final_status: 'succeeded',
          error_code: '',
          error_stage: '',
          summary: '生成图片成功（gpt-image-2.6）',
          started_at_ms: 1798610400000,
          ended_at_ms: 1798610402400,
          duration_ms: 2400,
          requested_count: 2,
          succeeded_count: 2,
          outbound_attempts: 1,
          has_images: true,
          stages_truncated: false,
          snapshot_truncated: false,
        },
        {
          seq_id: 102,
          call_id: 'call-f4-pending-002',
          instance_generation: 1,
          request_id: 'req-f4-pending-002',
          trace_id: 'trace-f4-pending-002',
          caller_kind: 'api_key',
          api_key_id: 'key-prod',
          api_key_name: '生产应用密钥',
          endpoint: '/v1/images/edits',
          method: 'POST',
          operation: 'edit',
          channel_id: 'chatgpt',
          line_id: 'codex',
          model: 'gpt-image-2.6',
          account_id: 'acct-chatgpt-codex-02',
          account_label: 'acct-chatgpt-codex-02',
          task_id: 'task-f4-pending-002',
          idempotency_outcome: 'created',
          http_status: 504,
          final_status: 'pending_verification',
          task_final_status: 'pending_verification',
          error_code: 'verification_pending',
          error_stage: 'upstream_execute',
          summary: '受理后断连，等待人工核验',
          started_at_ms: 1798610100000,
          ended_at_ms: 1798610115200,
          duration_ms: 15200,
          requested_count: 1,
          succeeded_count: 0,
          outbound_attempts: 1,
          has_images: false,
          stages_truncated: false,
          snapshot_truncated: false,
        },
      ]

      const matched = allCalls.filter((c) => {
        if (filterOp === 'image') {
          if (c.operation !== 'generate' && c.operation !== 'edit') return false
        } else if (filterOp && filterOp !== 'all' && c.operation !== filterOp) {
          return false
        }
        if (filterChannel && filterChannel !== 'all' && c.channel_id !== filterChannel) {
          return false
        }
        if (filterLine && filterLine !== 'all' && c.line_id !== filterLine) {
          return false
        }
        if (filterStatus && filterStatus !== 'all' && c.final_status !== filterStatus) {
          return false
        }
        return true
      })

      const start = (page - 1) * pageSize
      return jsonResponse({
        items: matched.slice(start, start + pageSize),
        total: matched.length,
        page,
        page_size: pageSize,
        summary: {
          total: matched.length,
          succeeded: matched.filter((c) => c.final_status === 'succeeded').length,
          partial: matched.filter((c) => c.final_status === 'partial').length,
          pending_verification: matched.filter((c) => c.final_status === 'pending_verification').length,
          rate_limited: matched.filter((c) => c.final_status === 'rate_limited').length,
          failed: matched.filter((c) => c.final_status === 'failed').length,
          cancelled: matched.filter((c) => c.final_status === 'cancelled').length,
          unknown: matched.filter((c) => c.final_status === 'unknown').length,
        },
        capture_health: {
          enqueued: 2,
          flushed: 2,
          dropped_full: 0,
          dropped_write_failed: 0,
          dropped_paused: 0,
          queue_depth: 0,
          queue_capacity: 512,
          degraded: false,
        },
        console_generation: 1,
        as_of: 1798610700000,
      })
    }
    const callDetailMatch = pathname.match(/^\/api\/calls\/([^/]+)$/)
    if (callDetailMatch && method === 'GET') {
      const decodedCallId = decodeURIComponent(callDetailMatch[1]!)
      if (decodedCallId === 'call-f4-int-001') {
        return jsonResponse({
          call: {
            seq_id: 101,
            call_id: 'call-f4-int-001',
            instance_generation: 1,
            request_id: 'req-f4-int-001',
            trace_id: 'trace-f4-int-001',
            caller_kind: 'api_key',
            api_key_id: 'key-prod',
            api_key_name: '生产应用密钥',
            endpoint: '/v1/images/generations',
            method: 'POST',
            operation: 'generate',
            channel_id: 'chatgpt',
            line_id: 'web',
            model: 'gpt-image-2.6',
            account_id: 'acct-chatgpt-web-01',
            account_label: 'acct-chatgpt-web-01',
            task_id: 'task-f4-succeeded-001',
            idempotency_outcome: 'created',
            http_status: 200,
            final_status: 'succeeded',
            task_final_status: 'succeeded',
            error_code: '',
            error_stage: '',
            summary: '生成图片成功（gpt-image-2.6）',
            started_at_ms: 1798610400000,
            ended_at_ms: 1798610402400,
            duration_ms: 2400,
            requested_count: 2,
            succeeded_count: 2,
            outbound_attempts: 1,
            has_images: true,
            stages_truncated: false,
            snapshot_truncated: false,
          },
          request: {
            headers: { 'content-type': 'application/json' },
            client_category: 'openai-sdk',
            idempotency_key_present: true,
            params: {
              model: 'gpt-image-2.6',
              operation: 'generate',
              size: '1024x1024',
              n: 2,
              response_format: 'url',
            },
          },
          response: {
            http_status: 200,
            headers: { 'content-type': 'application/json' },
          },
          trace: {
            spans: [
              { stage: 'ingress', status: 'ok', start_offset_ms: 0, end_offset_ms: 20, duration_ms: 20, incomplete: false, in_progress: false },
              { stage: 'upstream_execute', status: 'ok', start_offset_ms: 20, end_offset_ms: 2200, duration_ms: 2180, incomplete: false, in_progress: false },
              { stage: 'result_save', status: 'ok', start_offset_ms: 2200, end_offset_ms: 2400, duration_ms: 200, incomplete: false, in_progress: false },
            ],
            sub_events: [
              { parent_stage: 'upstream_execute', sub_stage: 'pow', status: 'ok', count: 1, start_offset_ms: 25, end_offset_ms: 185, duration_ms: 160, first_duration_ms: 160, last_duration_ms: 160 },
              { parent_stage: 'upstream_execute', sub_stage: 'stream', status: 'ok', count: 1, start_offset_ms: 185, end_offset_ms: 2200, duration_ms: 2015, first_duration_ms: 2015, last_duration_ms: 2015 },
            ],
            stages_truncated: false,
          },
          meta: {
            proxy_source: 'direct',
            source: 'call_record',
            snapshot_truncated: false,
            stages_truncated: false,
          },
          task_correlation_status: 'linked',
          related_call_ids: [],
          task: {
            task_id: 'task-f4-succeeded-001',
            status: 'succeeded',
            channel_id: 'chatgpt',
            line_id: 'web',
            operation: 'generate',
            model: 'gpt-image-2.6',
            execution_duration_ms: 2380,
            requested_count: 2,
            succeeded_count: 2,
            settlement_status: 'settled',
            pending_verification: false,
            images: [
              {
                rel: '2026-12-30/f4-int-001.png',
                url: '/images/2026-12-30/f4-int-001.png',
                thumbnail_url: '/image-thumbnails/2026-12-30/f4-int-001.png',
                width: 1024,
                height: 1024,
                size_bytes: MINIMAL_1X1_PNG_BYTES.byteLength,
                mime_type: 'image/png',
                replica_status: 'synced',
                local_available: true,
                remote_synced: true,
              },
              {
                rel: '2026-12-30/f4-int-002.png',
                url: '/images/2026-12-30/f4-int-002.png',
                thumbnail_url: '/image-thumbnails/2026-12-30/f4-int-002.png',
                width: 1024,
                height: 1024,
                size_bytes: MINIMAL_1X1_PNG_BYTES.byteLength,
                mime_type: 'image/png',
                replica_status: 'synced',
                local_available: true,
                remote_synced: true,
              },
            ],
            recovery_events: [],
          },
        })
      }
      if (decodedCallId === 'call-f4-pending-002') {
        return jsonResponse({
          call: {
            seq_id: 102,
            call_id: 'call-f4-pending-002',
            instance_generation: 1,
            request_id: 'req-f4-pending-002',
            trace_id: 'trace-f4-pending-002',
            caller_kind: 'api_key',
            api_key_id: 'key-prod',
            api_key_name: '生产应用密钥',
            endpoint: '/v1/images/edits',
            method: 'POST',
            operation: 'edit',
            channel_id: 'chatgpt',
            line_id: 'codex',
            model: 'gpt-image-2.6',
            account_id: 'acct-chatgpt-codex-02',
            account_label: 'acct-chatgpt-codex-02',
            task_id: 'task-f4-pending-002',
            idempotency_outcome: 'created',
            http_status: 504,
            final_status: 'pending_verification',
            task_final_status: 'pending_verification',
            error_code: 'verification_pending',
            error_stage: 'upstream_execute',
            summary: '受理后断连，等待人工核验',
            started_at_ms: 1798610100000,
            ended_at_ms: 1798610115200,
            duration_ms: 15200,
            requested_count: 1,
            succeeded_count: 0,
            outbound_attempts: 1,
            has_images: false,
            stages_truncated: false,
            snapshot_truncated: false,
          },
          request: {
            headers: { 'content-type': 'multipart/form-data' },
            client_category: 'curl',
            idempotency_key_present: true,
            params: {
              model: 'gpt-image-2.6',
              operation: 'edit',
              input_image_count: 1,
              has_mask: false,
            },
          },
          response: {
            http_status: 504,
            headers: { 'content-type': 'application/json' },
            error_code: 'verification_pending',
            error_type: 'upstream_timeout',
            error_message: '受理后断连，等待人工核验',
          },
          trace: {
            spans: [
              { stage: 'ingress', status: 'ok', start_offset_ms: 0, end_offset_ms: 15, duration_ms: 15, incomplete: false, in_progress: false },
              { stage: 'upstream_execute', status: 'error', start_offset_ms: 15, end_offset_ms: 15200, duration_ms: 15185, reason: 'post_accept_disconnect', incomplete: false, in_progress: false },
            ],
            sub_events: [],
            stages_truncated: false,
          },
          meta: {
            proxy_source: 'direct',
            source: 'call_record',
            snapshot_truncated: false,
            stages_truncated: false,
          },
          task_correlation_status: 'linked',
          related_call_ids: [],
          task: {
            task_id: 'task-f4-pending-002',
            status: 'pending_verification',
            channel_id: 'chatgpt',
            line_id: 'codex',
            operation: 'edit',
            model: 'gpt-image-2.6',
            execution_duration_ms: 15200,
            requested_count: 1,
            succeeded_count: 0,
            error_code: 'verification_pending',
            error_message: '受理后断连，等待人工核验',
            settlement_status: 'not_succeeded',
            pending_verification: true,
            images: [],
            recovery_events: [],
          },
        })
      }
      return jsonResponse({ detail: { code: 'not_found', error: 'call not found' } }, 404)
    }
    if (pathname === '/api/calls/delete' && method === 'POST') {
      if (headers.get('X-CSRF-Token') !== csrfToken) {
        return jsonResponse({ detail: { code: 'csrf_invalid' } }, 403)
      }
      return jsonResponse({
        removed: 1,
        scope: 'selected',
        untouched_domains: ['image_tasks', 'usage', 'images', 'admin_audit'],
      })
    }
    if (pathname === '/api/images' && method === 'GET') {
      const limit = Math.max(1, Number(parsed.searchParams.get('limit') || 24))
      const offset = Math.max(0, Number(parsed.searchParams.get('offset') || 0))
      const filterChannel = (parsed.searchParams.get('channel') || '').trim().toLowerCase()
      const page = Math.floor(offset / limit) + 1
      const sourceItems = page >= 2 ? galleryPage2Items : galleryPage1Items
      const filteredItems = sourceItems.filter(
        (it) => !filterChannel || filterChannel === 'all' || String(it.channel_id) === filterChannel,
      )
      const total = filterChannel === 'chatgpt' ? 2 : 26
      const pageCount = Math.max(1, Math.ceil(total / limit))
      return jsonResponse({
        items: filteredItems,
        groups:
          filteredItems.length > 0
            ? [{ date: String(filteredItems[0]!.date), items: filteredItems }]
            : [],
        total,
        total_size: total * MINIMAL_1X1_PNG_BYTES.byteLength,
        counts: { all: total, image: total, video: 0, music: 0 },
        media_type: 'image',
        limit,
        offset,
        has_more: page < pageCount,
        page,
        page_size: limit,
        page_count: pageCount,
        retention_days: 7,
      })
    }
    if (pathname === '/api/images/tags' && method === 'GET') {
      return jsonResponse({ tags: galleryTagsState })
    }
    if (pathname === '/api/images/tags' && method === 'POST') {
      if (headers.get('X-CSRF-Token') !== csrfToken) {
        return jsonResponse({ detail: { code: 'csrf_invalid' } }, 403)
      }
      const body = JSON.parse(String(init?.body ?? '{}')) as {
        path?: string
        tags?: string[]
      }
      const nextTags = Array.isArray(body.tags) ? [...body.tags] : []
      for (const item of [...galleryPage1Items, ...galleryPage2Items]) {
        if (item.rel === body.path) {
          item.tags = nextTags
        }
      }
      galleryTagsState = Array.from(new Set([...galleryTagsState, ...nextTags]))
      const prevGen = tagsGen
      tagsGen += 1
      return jsonResponse({
        ok: true,
        tags: nextTags,
        generation: tagsGen,
        current_generation: tagsGen,
        previous_generation: prevGen,
        idempotent: false,
        degraded: false,
      })
    }
    if (pathname === '/api/images/storage' && method === 'GET') {
      return jsonResponse({
        disk_total_mb: 102400,
        disk_used_mb: 32000,
        disk_free_mb: 70400,
        image_count: 26,
        image_size_mb: 1,
        image_size_bytes: 26 * MINIMAL_1X1_PNG_BYTES.byteLength,
        catalog_count: 26,
      })
    }
    if (pathname === '/api/images/sync/status' && method === 'GET') {
      return jsonResponse({
        paused: false,
        total: 2,
        pending: 0,
        running: 0,
        cleanup_staging: 0,
        succeeded: 2,
        failed: 0,
        paused_node_disabled: 0,
        active_batch_id: '',
        batch_total: 0,
        batch_succeeded: 0,
        batch_failed: 0,
        batch_pending: 0,
        recent_errors: [],
      })
    }
    if (pathname === '/api/model-catalog' && method === 'GET') {
      return jsonResponse({
        object: 'model_catalog',
        openai_models_endpoint: '/v1/models',
        source: { image: 'runtime' },
        lines: [
          {
            channel_id: 'chatgpt',
            line_id: 'web',
            enabled: true,
            wired: true,
            status: 'ready',
            configured_accounts: 1,
            available_accounts: 1,
            supports_image: true,
            supports_edit: true,
            models: ['gpt-image-2.6'],
          },
          {
            channel_id: 'chatgpt',
            line_id: 'codex',
            enabled: true,
            wired: true,
            status: 'ready',
            configured_accounts: 1,
            available_accounts: 1,
            supports_image: true,
            supports_edit: true,
            models: ['gpt-image-2.6'],
          },
          {
            channel_id: 'vivify',
            line_id: 'vivify',
            enabled: true,
            wired: true,
            status: 'ready',
            configured_accounts: 2,
            available_accounts: 1,
            supports_image: true,
            supports_edit: false,
            models: ['vivify-wan-2.7-image'],
          },
          {
            channel_id: 'igly',
            line_id: 'igly',
            enabled: true,
            wired: true,
            status: 'ready',
            configured_accounts: 1,
            available_accounts: 1,
            supports_image: true,
            supports_edit: false,
            models: ['igly-flash'],
          },
        ],
        image_models: ['gpt-image-2.6', 'vivify-wan-2.7-image', 'igly-flash'],
        all_models: ['gpt-image-2.6', 'vivify-wan-2.7-image', 'igly-flash'],
      })
    }
    if (pathname === '/api/diagnostics/images' && method === 'POST') {
      if (headers.get('X-CSRF-Token') !== csrfToken) {
        return jsonResponse({ detail: { code: 'csrf_invalid' } }, 403)
      }
      return jsonResponse({
        task_id: 'task-f4-diag-099',
        created: 1798610900,
        channel_id: 'chatgpt',
        line_id: 'web',
        model: 'gpt-image-2.6',
        operation: 'generate',
        elapsed_ms: 2210,
        replayed: false,
        saved_rels: ['2026-12-30/f4-int-001.png'],
        proxy_source: 'direct',
        caller_kind: 'admin_diagnostic',
        data: [{ url: '/images/2026-12-30/f4-int-001.png' }],
      })
    }
    if (pathname === '/api/diagnostics/pending-verifications' && method === 'GET') {
      const exactTaskId = (parsed.searchParams.get('task_id') || '').trim()
      const filterChannel = (parsed.searchParams.get('channel') || '').trim().toLowerCase()
      const page = Math.max(1, Number(parsed.searchParams.get('page') || 1))
      const rawPageSize = Number(parsed.searchParams.get('page_size') || 50)
      const pageSize = rawPageSize === 20 || rawPageSize === 100 ? rawPageSize : 50
      const matched = pendingVerificationsState.filter((item) => {
        if (exactTaskId && String(item.task_id) !== exactTaskId) return false
        if (filterChannel && filterChannel !== 'all' && String(item.channel_id) !== filterChannel) {
          return false
        }
        return true
      })
      const start = (page - 1) * pageSize
      return jsonResponse(
        {
          items: matched.slice(start, start + pageSize),
          total: matched.length,
          page,
          page_size: pageSize,
          as_of: '2026-12-30T06:06:00Z',
        },
        200,
        { 'Cache-Control': 'no-store' },
      )
    }
    const resolvePendingMatch = pathname.match(
      /^\/api\/diagnostics\/pending-verifications\/([^/]+)\/resolve$/,
    )
    if (resolvePendingMatch && method === 'POST') {
      if (headers.get('X-CSRF-Token') !== csrfToken) {
        return jsonResponse({ detail: { code: 'csrf_invalid' } }, 403)
      }
      const targetTaskId = decodeURIComponent(resolvePendingMatch[1]!)
      const body = JSON.parse(String(init?.body ?? '{}')) as {
        action?: string
        resolution_token?: string
        reason?: string
      }
      const idx = pendingVerificationsState.findIndex(
        (item) => String(item.task_id) === targetTaskId,
      )
      if (idx < 0) {
        return jsonResponse({ detail: { code: 'not_found' } }, 404)
      }
      const target = pendingVerificationsState[idx]!
      if (body.resolution_token !== target.resolution_token) {
        return jsonResponse(
          { detail: { code: 'stale_resolution_token', error: 'token mismatch' } },
          409,
        )
      }
      if (body.action !== 'confirm_failed' && body.action !== 'allow_retry') {
        return jsonResponse({ detail: { code: 'unsupported_operation' } }, 400)
      }
      pendingVerificationsState.splice(idx, 1)
      // 返回无令牌摘要（彻底不含 resolution_token）
      const {
        resolution_token: _omittedToken,
        recovery_state: _omittedRecovery,
        recovery_reason_code: _omittedReason,
        ...summaryWithoutToken
      } = target
      void _omittedToken
      void _omittedRecovery
      void _omittedReason
      return jsonResponse(
        {
          item: {
            ...summaryWithoutToken,
            status: body.action === 'confirm_failed' ? 'failed' : 'pending_verification',
          },
        },
        200,
        { 'Cache-Control': 'no-store' },
      )
    }
    if (
      (pathname.startsWith('/images/') || pathname.startsWith('/image-thumbnails/')) &&
      method === 'GET'
    ) {
      return pngImageResponse()
    }
    if (pathname === '/api/admin-operations' && method === 'GET') {
      return jsonResponse({
        as_of: 1735600000000,
        console_generation: 1,
        items: [],
        page: 1,
        page_size: Number(parsed.searchParams.get('page_size') || 20),
        total: 0,
        summary: {
          total: 0,
          active: 0,
          queued: 0,
          running: 0,
          cancel_requested: 0,
          succeeded: 0,
          partial: 0,
          failed: 0,
          cancelled: 0,
          interrupted: 0,
          rejected: 0,
          uncertain: 0,
        },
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
          image_storage: {
            default_node_id: 'wd-main',
            nodes: [
              { id: 'wd-main', name: '主 WebDAV 节点', enabled: true },
              { id: 'wd-archive', name: '备用归档节点', enabled: false },
            ],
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
      name: /查看\s*ops-vivify@example\.com.*详情/,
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

    // 2. 未知路径安全落回 /（已登录；/docs 已由 C08 正式迁入）
    const unknownApp = renderRealRouterApp(
      ['/unknown-legacy-route?secret=1'],
      authedBackend.fetchMock as unknown as typeof fetch,
    )
    await waitFor(() => {
      expect(unknownApp.router.state.location.pathname).toBe('/')
      expect(unknownApp.history.location.href).toBe('/')
    })
    unknownApp.unmount()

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

describe('F4 跨页路由集成与端到端交接（A1/A3/A4/A7/A8/A9）', () => {
  let blobUrlSeq = 0
  let createdBlobUrls: string[] = []
  let revokedBlobUrls: string[] = []
  const origCreateObjectURL = URL.createObjectURL
  const origRevokeObjectURL = URL.revokeObjectURL

  beforeEach(() => {
    window.localStorage.clear()
    clearOpsHandoff()
    revokeAllActivePrivateMediaUrls()
    blobUrlSeq = 0
    createdBlobUrls = []
    revokedBlobUrls = []
    URL.createObjectURL = vi.fn(() => {
      blobUrlSeq += 1
      const url = `blob:http://localhost/f4-int-media-${blobUrlSeq}`
      createdBlobUrls.push(url)
      return url
    })
    URL.revokeObjectURL = vi.fn((url: string) => {
      revokedBlobUrls.push(url)
    })
  })

  afterEach(() => {
    clearOpsHandoff()
    revokeAllActivePrivateMediaUrls()
    URL.createObjectURL = origCreateObjectURL
    URL.revokeObjectURL = origRevokeObjectURL
  })

  it('用例 1：双基址 /jovemage/ 旧 Hash 书签规范化回跳零泄露，且 /logs/tasks 兼容重定向至 /logs?operation=image（绝不映射 /task-logs）', async () => {
    const user = userEvent.setup()

    // 1. 未登录访问 /jovemage/#/logs?limit=50&startDate=2026-12-01&endDate=2026-12-05&q=secret&key=leak
    const loginBackend = createRealBackendMock({
      installed: true,
      authenticated: false,
    })
    const hashApp = renderRealRouterApp(
      ['/jovemage/#/logs?limit=50&startDate=2026-12-01&endDate=2026-12-05&q=secret&key=leak'],
      loginBackend.fetchMock as unknown as typeof fetch,
      '/jovemage',
    )

    const pw = await screen.findByLabelText(/管理员密码/)
    expect(hashApp.router.state.location.pathname).toBe('/login')
    expect(hashApp.history.location.pathname).toBe('/jovemage/login')
    expect(hashApp.history.location.href).not.toContain('/jovemage/jovemage')
    expect(hashApp.history.location.href).not.toContain('secret')
    expect(hashApp.history.location.href).not.toContain('leak')
    expect(hashApp.router.state.location.search).toEqual({
      redirect: '/logs?start_date=2026-12-01&end_date=2026-12-05&page_size=50',
    })

    // 登录后直达 /jovemage/logs，保留规范化后的日期与 page_size=50 且地址栏零泄露
    await user.type(pw, 'AdminPass!2026')
    await user.click(screen.getByRole('button', { name: /进入控制台/ }))

    expect(await screen.findByTestId('calls-page')).toBeInTheDocument()
    expect(
      await screen.findByRole('button', {
        name: '查看调用详情 call-f4-int-001',
      }),
    ).toBeInTheDocument()
    await waitFor(() => {
      expect(hashApp.router.state.location.pathname).toBe('/logs')
      expect(hashApp.history.location.pathname).toBe('/jovemage/logs')
      expect(hashApp.router.state.location.search).toEqual({
        start_date: '2026-12-01',
        end_date: '2026-12-05',
        page_size: 50,
      })
    })
    expect(hashApp.history.location.href).not.toContain('q=')
    expect(hashApp.history.location.href).not.toContain('secret')
    expect(hashApp.history.location.href).not.toContain('key=')
    expect(hashApp.history.location.href).not.toContain('leak')
    expect(hashApp.history.location.href).not.toContain('startDate')
    expect(hashApp.history.location.href).not.toContain('endDate')
    expect(hashApp.history.location.href).not.toContain('limit=')
    expect(hashApp.history.location.href).not.toContain('/jovemage/jovemage')
    hashApp.unmount()

    // 2. 冷开直达 /jovemage/logs/tasks?status=pending_verification&task_id=task-leak -> replace 重定向至 /jovemage/logs?operation=image&status=pending_verification
    const coldTasksBackend = createRealBackendMock({
      installed: true,
      authenticated: true,
    })
    const coldTasksApp = renderRealRouterApp(
      ['/jovemage/logs/tasks?status=pending_verification&task_id=task-leak'],
      coldTasksBackend.fetchMock as unknown as typeof fetch,
      '/jovemage',
    )

    expect(
      await screen.findByRole('button', {
        name: '查看调用详情 call-f4-pending-002',
      }),
    ).toBeInTheDocument()
    await waitFor(() => {
      expect(coldTasksApp.router.state.location.pathname).toBe('/logs')
      expect(coldTasksApp.router.state.location.pathname).not.toBe('/task-logs')
      expect(coldTasksApp.history.location.pathname).toBe('/jovemage/logs')
      expect(coldTasksApp.router.state.location.search).toEqual({
        operation: 'image',
        status: 'pending_verification',
        page_size: 50,
      })
    })
    expect(coldTasksApp.history.location.href).not.toContain('task_id')
    expect(coldTasksApp.history.location.href).not.toContain('task-leak')
    expect(coldTasksApp.history.location.href).not.toContain('/jovemage/jovemage')

    // 侧栏高亮「调用日志」，且绝无旧日志三页签
    const nav = screen.getByRole('navigation', { name: '控制台导航' })
    const logsNavLink = within(nav).getByRole('link', { name: '调用日志' })
    expect(logsNavLink).toHaveAttribute('aria-current', 'page')
    expect(
      screen.queryByRole('group', { name: '日志管理视图切换' }),
    ).not.toBeInTheDocument()

    // 发出 /api/calls（带 operation=image & status=pending_verification，零 task-leak），零请求旧 /api/logs 与 /api/runtime-logs
    const callsRequests = coldTasksBackend.requests.filter((r) =>
      r.url.includes('/api/calls'),
    )
    expect(callsRequests.length).toBeGreaterThanOrEqual(1)
    expect(
      callsRequests.some(
        (r) =>
          r.url.includes('operation=image') &&
          r.url.includes('status=pending_verification'),
      ),
    ).toBe(true)
    expect(callsRequests.some((r) => r.url.includes('task-leak'))).toBe(false)
    expect(
      coldTasksBackend.requests.filter((r) => r.url.includes('/api/logs')).length,
    ).toBe(0)
    expect(
      coldTasksBackend.requests.filter((r) => r.url.includes('/api/runtime-logs'))
        .length,
    ).toBe(0)

    coldTasksApp.unmount()
  }, 15_000)

  it('用例 2：完整跨页交接链：调用日志统一单抽屉 → 图库 imageIndex=0 精确定位（J11）与一次性销毁', async () => {
    const user = userEvent.setup()
    const backend = createRealBackendMock({
      installed: true,
      authenticated: true,
    })
    const { router, history, unmount } = renderRealRouterApp(
      ['/logs'],
      backend.fetchMock as unknown as typeof fetch,
      '/',
    )

    // 1. 在 /logs 打开统一调用日志单抽屉（取代旧双弹层）
    const callDetailBtn = await screen.findByRole('button', {
      name: '查看调用详情 call-f4-int-001',
    })
    await user.click(callDetailBtn)

    const callDrawer = await screen.findByTestId('call-detail-drawer')
    expect(
      await within(callDrawer).findByText('task-f4-succeeded-001'),
    ).toBeInTheDocument()
    expect(
      within(callDrawer).getByRole('button', { name: '在图库查看第 1 张' }),
    ).toBeInTheDocument()
    expect(
      backend.requests.filter((r) =>
        r.url.includes('/api/calls/call-f4-int-001'),
      ).length,
    ).toBe(1)

    // 2. 点击第 0 张产物「在图库查看第 1 张」经 J11 跳至 /gallery
    await user.click(
      within(callDrawer).getByRole('button', { name: '在图库查看第 1 张' }),
    )

    // 3. 自动消费一次 J11 交接、独立拉取 /api/image-tasks/{id}、展示聚焦产物区并打开灯箱预览
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/gallery')
    })
    const focusedRegion = await screen.findByRole('region', {
      name: '已定位图片任务产物',
    })
    expect(
      await within(focusedRegion).findByText('task-f4-succeeded-001'),
    ).toBeInTheDocument()
    expect(
      await within(focusedRegion).findByText('图 #1'),
    ).toBeInTheDocument()

    const lightbox = await screen.findByRole('dialog')
    expect(within(lightbox).getByText('f4-int-001.png')).toBeInTheDocument()
    expect(within(lightbox).getByText(/任务产物\s*1\s*\/\s*2/)).toBeInTheDocument()

    // 验证独立拉取原任务详情且已读取同源私图原件
    await waitFor(() => {
      expect(
        backend.requests.filter((r) =>
          r.url.includes('/api/image-tasks/task-f4-succeeded-001'),
        ).length,
      ).toBe(1)
      expect(
        backend.requests.some(
          (r) =>
            r.method === 'GET' &&
            r.url.includes('/images/2026-12-30/f4-int-001.png'),
        ),
      ).toBe(true)
    })

    // 交接一次性销毁，且 URL 与 history.state 绝不含 task_id
    expect(peekOpsHandoffTargetPath()).toBeNull()
    expect(history.location.href).not.toContain('task_id')
    expect(history.location.href).not.toContain('task-f4-succeeded-001')
    expect(JSON.stringify(history.location.state ?? null)).not.toContain('task_id')
    expect(JSON.stringify(history.location.state ?? null)).not.toContain(
      'task-f4-succeeded-001',
    )

    // 4. 关闭灯箱并清除定位后，翻页与再次回访绝不重复触发交接
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    await user.click(
      within(focusedRegion).getByRole('button', { name: '清除定位' }),
    )
    await waitFor(() => {
      expect(
        screen.queryByRole('region', { name: '已定位图片任务产物' }),
      ).not.toBeInTheDocument()
    })

    const detailCountBeforePage = backend.requests.filter((r) =>
      r.url.includes('/api/image-tasks/task-f4-succeeded-001'),
    ).length
    expect(detailCountBeforePage).toBe(1)

    const galleryNav = screen.getByRole('navigation', { name: '图库分页导航' })
    await user.click(within(galleryNav).getByRole('button', { name: '下一页' }))
    await waitFor(() => {
      expect(router.state.location.search.page).toBe(2)
    })
    expect(
      screen.queryByRole('region', { name: '已定位图片任务产物' }),
    ).not.toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(
      backend.requests.filter((r) =>
        r.url.includes('/api/image-tasks/task-f4-succeeded-001'),
      ).length,
    ).toBe(detailCountBeforePage)

    // 切离再回访 /gallery 同样绝不重放交接
    await user.click(screen.getByRole('link', { name: '账号管理' }))
    expect(
      await screen.findByRole('heading', { name: '账号管理', level: 1 }),
    ).toBeInTheDocument()
    await user.click(screen.getByRole('link', { name: '图片管理' }))
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/gallery')
    })
    expect(await screen.findByText('f4-int-001.png')).toBeInTheDocument()
    expect(
      screen.queryByRole('region', { name: '已定位图片任务产物' }),
    ).not.toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(
      backend.requests.filter((r) =>
        r.url.includes('/api/image-tasks/task-f4-succeeded-001'),
      ).length,
    ).toBe(detailCountBeforePage)

    unmount()
  }, 15_000)

  it('用例 3：待核验完整交接与条件裁决零泄露（/logs/tasks → /logs 单抽屉 → /debug J12 → confirm_failed → /task-logs J13）', async () => {
    const user = userEvent.setup()
    const backend = createRealBackendMock({
      installed: true,
      authenticated: true,
    })
    const { router, history, queryClient, unmount } = renderRealRouterApp(
      ['/logs/tasks?status=pending_verification'],
      backend.fetchMock as unknown as typeof fetch,
      '/',
    )

    // 1. /logs/tasks 自动重定向至 /logs?operation=image&status=pending_verification，打开单抽屉
    const pendingDetailBtn = await screen.findByRole('button', {
      name: '查看调用详情 call-f4-pending-002',
    })
    expect(router.state.location.pathname).toBe('/logs')
    await user.click(pendingDetailBtn)

    const callDrawer = await screen.findByTestId('call-detail-drawer')
    const goPendingBtns = await within(callDrawer).findAllByRole('button', {
      name: /前往待核验裁决/,
    })
    expect(goPendingBtns.length).toBeGreaterThanOrEqual(1)
    expect(document.body.innerHTML).not.toContain('rtok_f4_int_secret_999')

    // 2. 点击「前往待核验裁决」经 J12 跳至 /debug
    await user.click(goPendingBtns[0]!)
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/debug')
    })

    // 3. 验证自动切换至「待核验」页签并精确查询该 taskId
    const pendingWorkspace = await screen.findByTestId(
      'pending-verifications-workspace',
    )
    expect(
      await within(pendingWorkspace).findByText('task-f4-pending-002'),
    ).toBeInTheDocument()
    const pendingTabBtn = screen.getByRole('button', {
      name: /^待核验/,
    })
    expect(pendingTabBtn).toHaveAttribute('aria-pressed', 'true')
    expect(peekOpsHandoffTargetPath()).toBeNull()

    const initialPendingCalls = backend.requests.filter(
      (r) =>
        r.method === 'GET' &&
        r.url.includes('/api/diagnostics/pending-verifications') &&
        r.url.includes('task_id=task-f4-pending-002'),
    )
    expect(initialPendingCalls.length).toBeGreaterThanOrEqual(1)

    // 4. 严格核验 rtok_f4_int_secret_999 绝不出现在 URL、history.state、QueryClient 缓存或页面可见 DOM
    const assertSecretNotLeaked = () => {
      expect(history.location.href).not.toContain('rtok_f4_int_secret_999')
      expect(history.location.href).not.toContain('task-f4-pending-002')
      expect(JSON.stringify(history.location.state ?? null)).not.toContain(
        'rtok_f4_int_secret_999',
      )
      expect(JSON.stringify(history.location.state ?? null)).not.toContain(
        'task-f4-pending-002',
      )
      const serializedCache = JSON.stringify(
        queryClient.getQueryCache().getAll().map((q) => ({
          key: q.queryKey,
          data: q.state.data,
        })),
      )
      expect(serializedCache).not.toContain('rtok_f4_int_secret_999')
      expect(document.body.innerHTML).not.toContain('rtok_f4_int_secret_999')
    }
    assertSecretNotLeaked()

    // 5. 点击「确认失败」→ 二次确认提交 POST /api/diagnostics/pending-verifications/{id}/resolve
    await user.click(
      within(pendingWorkspace).getByRole('button', {
        name: '确认失败 task-f4-pending-002',
      }),
    )
    const confirmDialog = await screen.findByRole('dialog')
    expect(
      within(confirmDialog).getByText(/二次确认：标记为确认失败/),
    ).toBeInTheDocument()
    assertSecretNotLeaked()

    await user.type(
      within(confirmDialog).getByLabelText(/核验说明/),
      '已核实上游未出图',
    )
    const pendingListCountBeforeResolve = backend.requests.filter(
      (r) =>
        r.method === 'GET' &&
        r.url.includes('/api/diagnostics/pending-verifications'),
    ).length

    await user.click(
      within(confirmDialog).getByRole('button', { name: '确认闭合为失败' }),
    )

    // 6. 验证仅提交 1 次 resolve（携带正确 resolution_token 且绝不触发 /api/diagnostics/images），并自动重读列表
    await waitFor(() => {
      const resolveCalls = backend.requests.filter(
        (r) =>
          r.method === 'POST' &&
          r.url.includes(
            '/api/diagnostics/pending-verifications/task-f4-pending-002/resolve',
          ),
      )
      expect(resolveCalls).toHaveLength(1)
      expect(resolveCalls[0]!.csrf).toBeTruthy()
      const payload = JSON.parse(resolveCalls[0]!.body ?? '{}') as Record<
        string,
        unknown
      >
      expect(payload).toEqual({
        action: 'confirm_failed',
        resolution_token: 'rtok_f4_int_secret_999',
        reason: '已核实上游未出图',
      })
    })

    await waitFor(() => {
      const pendingListCountAfterResolve = backend.requests.filter(
        (r) =>
          r.method === 'GET' &&
          r.url.includes('/api/diagnostics/pending-verifications'),
      ).length
      expect(pendingListCountAfterResolve).toBeGreaterThan(
        pendingListCountBeforeResolve,
      )
    })

    expect(
      await within(pendingWorkspace).findByText('已提交确认失败裁决'),
    ).toBeInTheDocument()
    expect(
      backend.requests.filter((r) =>
        r.url.includes('/api/diagnostics/images'),
      ).length,
    ).toBe(0)
    assertSecretNotLeaked()

    // 7. 经 J13 查看裁决审计记录 → 跳至 /task-logs 且 URL 绝不泄露 task_id 或 resolution_token
    const auditBtn = within(pendingWorkspace).getByRole('button', {
      name: /查看裁决审计记录/,
    })
    await user.click(auditBtn)
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/task-logs')
    })
    expect(history.location.href).not.toContain('rtok_f4_int_secret_999')
    expect(history.location.href).not.toContain('task-f4-pending-002')

    unmount()
  }, 15_000)

  it('用例 4：旧 Hash /gallery 与 /debug 清敏零泄露、非目标导航清交接，以及退出清理缓存、交接与私图 Blob URL', async () => {
    const user = userEvent.setup()

    // 1. /jovemage/#/gallery?channel=chatgpt&status=failed&tag=secret 严格清敏（仅保留 channel=chatgpt 与默认 page_size=24）
    const galleryHashBackend = createRealBackendMock({
      installed: true,
      authenticated: true,
    })
    const galleryHashApp = renderRealRouterApp(
      ['/jovemage/#/gallery?channel=chatgpt&status=failed&tag=secret'],
      galleryHashBackend.fetchMock as unknown as typeof fetch,
      '/jovemage',
    )

    expect(await screen.findByText('f4-int-001.png')).toBeInTheDocument()
    await waitFor(() => {
      expect(galleryHashApp.router.state.location.pathname).toBe('/gallery')
      expect(galleryHashApp.history.location.pathname).toBe('/jovemage/gallery')
      expect(galleryHashApp.router.state.location.search).toEqual({
        channel: 'chatgpt',
        page_size: 24,
      })
    })
    expect(galleryHashApp.history.location.href).not.toContain('status=')
    expect(galleryHashApp.history.location.href).not.toContain('failed')
    expect(galleryHashApp.history.location.href).not.toContain('tag=')
    expect(galleryHashApp.history.location.href).not.toContain('secret')
    expect(galleryHashApp.history.location.href).not.toContain('/jovemage/jovemage')
    galleryHashApp.unmount()

    // 2. /jovemage/#/debug?task_id=leak&resolution_token=tok 严格零查询清敏
    const debugHashBackend = createRealBackendMock({
      installed: true,
      authenticated: true,
    })
    const debugHashApp = renderRealRouterApp(
      ['/jovemage/#/debug?task_id=leak&resolution_token=tok'],
      debugHashBackend.fetchMock as unknown as typeof fetch,
      '/jovemage',
    )

    expect(
      await screen.findByTestId('debug-center-page'),
    ).toBeInTheDocument()
    await waitFor(() => {
      expect(debugHashApp.router.state.location.pathname).toBe('/debug')
      expect(debugHashApp.history.location.pathname).toBe('/jovemage/debug')
      expect(debugHashApp.history.location.search).toBe('')
    })
    expect(debugHashApp.history.location.href).not.toContain('task_id')
    expect(debugHashApp.history.location.href).not.toContain('leak')
    expect(debugHashApp.history.location.href).not.toContain('resolution_token')
    expect(debugHashApp.history.location.href).not.toContain('tok')
    expect(debugHashApp.history.location.href).not.toContain('/jovemage/jovemage')
    debugHashApp.unmount()

    // 3. 挂起交接后导航至非目标页（/accounts）立即清空挂起交接；退出登录后清空 QueryClient、交接与活跃私图 Blob URL
    const cleanupBackend = createRealBackendMock({
      installed: true,
      authenticated: true,
    })
    const cleanupApp = renderRealRouterApp(
      ['/gallery'],
      cleanupBackend.fetchMock as unknown as typeof fetch,
      '/',
    )

    expect(await screen.findByText('f4-int-001.png')).toBeInTheDocument()
    await waitFor(() => {
      expect(getActivePrivateMediaUrlCount()).toBeGreaterThan(0)
    })

    const sessionEpoch = cleanupApp.services.auth.getSession().sessionEpoch
    expect(
      setOpsHandoff(
        { kind: 'pending_task', taskId: 'task-f4-pending-002' },
        { sessionEpoch },
      ),
    ).toBe(true)
    expect(peekOpsHandoffTargetPath()).toBe('/debug')

    // 导航至非目标页 /accounts：立即清空挂起交接，并写入账号查询缓存
    await user.click(screen.getByRole('link', { name: '账号管理' }))
    expect(
      await screen.findByRole('heading', { name: '账号管理', level: 1 }),
    ).toBeInTheDocument()
    expect(peekOpsHandoffTargetPath()).toBeNull()
    await waitFor(() => {
      expect(
        cleanupApp.queryClient.getQueryCache().getAll().length,
      ).toBeGreaterThan(0)
    })

    // 回到 /gallery 使活跃私图 Blob URL 与 QueryClient 缓存同时存在，再写入挂起交接并退出登录
    await user.click(screen.getByRole('link', { name: '图片管理' }))
    expect(await screen.findByText('f4-int-001.png')).toBeInTheDocument()
    await waitFor(() => {
      expect(getActivePrivateMediaUrlCount()).toBeGreaterThan(0)
    })
    expect(
      setOpsHandoff(
        { kind: 'pending_task', taskId: 'task-f4-pending-002' },
        { sessionEpoch: cleanupApp.services.auth.getSession().sessionEpoch },
      ),
    ).toBe(true)
    expect(peekOpsHandoffTargetPath()).toBe('/debug')
    expect(
      cleanupApp.queryClient.getQueryCache().getAll().length,
    ).toBeGreaterThan(0)

    const revokedBeforeLogout = revokedBlobUrls.length
    await user.click(screen.getByRole('button', { name: '管理员菜单' }))
    await user.click(screen.getByRole('button', { name: /退出登录/ }))

    await waitFor(() => {
      expect(cleanupApp.router.state.location.pathname).toBe('/login')
      expect(cleanupApp.queryClient.getQueryCache().getAll()).toHaveLength(0)
      expect(peekOpsHandoffTargetPath()).toBeNull()
      expect(getActivePrivateMediaUrlCount()).toBe(0)
    })
    expect(createdBlobUrls.length).toBeGreaterThan(0)
    expect(revokedBlobUrls.length).toBeGreaterThan(revokedBeforeLogout)

    cleanupApp.unmount()
  }, 15_000)

  it('W1：冷启动直达 /logs/tasks 含归一化参数时，已登录保留旧链接提示条且零敏感泄露；未登录跳 /login 时立即清空提示', async () => {
    // 1. 已登录冷启动直达 /logs/tasks?status=submitting&page_size=abc&task_id=SECRET_TID
    const authedBackend = createRealBackendMock({
      installed: true,
      authenticated: true,
    })
    const authedApp = renderRealRouterApp(
      ['/logs/tasks?status=submitting&page_size=abc&task_id=SECRET_TID'],
      authedBackend.fetchMock as unknown as typeof fetch,
      '/',
    )

    const banner = await screen.findByTestId('calls-legacy-redirect-banner')
    expect(authedApp.router.state.location.pathname).toBe('/logs')
    expect(banner).toHaveTextContent('旧「图片任务」链接已切换')
    expect(banner).toHaveTextContent(
      '旧链接中的每页条数不在支持范围，已回落为默认 50',
    )
    expect(banner).toHaveTextContent('已安全剥离 1 项')
    expect(banner.textContent).not.toContain('abc')
    expect(banner.textContent).not.toContain('SECRET_TID')
    expect(authedApp.history.location.href).not.toContain('SECRET_TID')
    authedApp.unmount()

    // 2. 未登录冷启动直达 /logs/tasks?status=submitting&page_size=abc → 重定向至 /login 并立即清空归一化提示，杜绝跨会话残留
    const guestBackend = createRealBackendMock({
      installed: true,
      authenticated: false,
    })
    const guestApp = renderRealRouterApp(
      ['/logs/tasks?status=submitting&page_size=abc'],
      guestBackend.fetchMock as unknown as typeof fetch,
      '/',
    )

    await waitFor(() => {
      expect(guestApp.router.state.location.pathname).toBe('/login')
    })
    expect(
      consumeLegacyTasksRedirectNotice(
        guestApp.services.auth.getSession().sessionEpoch,
      ),
    ).toBeNull()
    guestApp.unmount()
  }, 15_000)
})

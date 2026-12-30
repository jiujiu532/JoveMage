import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it, vi } from 'vitest'
import { ConsoleServiceError } from '@/contracts/console'
import { bootstrapRealConsoleServices } from './bootstrap'
import { createRealAuthRuntime } from './authService'
import { isAbortError } from './http'
import {
  OVERVIEW_TREND_UNAVAILABLE_REASON,
  UNGROUPED_ACCOUNT_GROUP_ID,
  createRealDataSource,
  getTodayUtc8,
  resolveNaturalDayRange,
  resolveOverviewStatsRange,
} from './realDataSource'

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: new Headers({ 'Content-Type': 'application/json' }),
  })
}

function createQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  })
}

async function createAuthenticatedRuntime(fetchImpl: typeof fetch) {
  const qc = createQueryClient()
  const runtime = createRealAuthRuntime(qc, {
    apiBase: '',
    fetchImpl: async (input, init) => {
      const url = String(input)
      if (url === '/auth/login') {
        return jsonResponse({
          ok: true,
          authenticated: true,
          csrf_token: 'test-csrf-token',
          version: '1.0.0',
        })
      }
      if (url === '/auth/logout') {
        return jsonResponse({ ok: true })
      }
      return fetchImpl(input, init)
    },
  })
  await runtime.auth.login('admin-pass')
  return runtime
}

describe('bootstrapRealConsoleServices isolation', () => {
  it('wires real auth & dataSource without demoControls or getAccountDetail', () => {
    const services = bootstrapRealConsoleServices(createQueryClient(), {
      apiBase: '',
      fetchImpl: vi.fn(async () => jsonResponse({})),
    })

    expect(services.dataSource.mode).toBe('real')
    expect(services.dataSource.getAccountDetail).toBeUndefined()
    expect('demoControls' in services).toBe(false)
    expect(services.auth.getSession().isDemoPreview).toBe(false)
  })
})

describe('createRealDataSource.getAccountPoolSummary & getChannelCatalog', () => {
  it('computes 4-state pool, empty/disabled/attention/degraded/healthy channel statuses, unit isolation, and zeroCount=null', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url === '/api/accounts/summary') {
        return jsonResponse({
          as_of: '2026-12-29T08:30:00Z',
          total: 9,
          by_status: { normal: 3, limited: 1, abnormal: 1, disabled: 4 },
          by_channel: {
            // 故意打乱服务端返回顺序以验证固定顺序 chatgpt, vivify, igly + 额外渠道
            igly: {
              channel_id: 'igly',
              meter: 'credits',
              total: 3,
              by_status: { normal: 0, limited: 0, abnormal: 0, disabled: 3 },
              credits_total: 0,
              unknown_quota_count: 0,
            },
            vivify: {
              channel_id: 'vivify',
              meter: 'credits',
              total: 2,
              by_status: { normal: 1, limited: 1, abnormal: 0, disabled: 0 },
              credits_total: 85,
              quota_total: 9999, // 不应跨单位污染 credits 渠道
              unlimited_quota_count: 2, // credits 渠道不适用，必须为 null
              unknown_quota_count: 1,
            },
            chatgpt: {
              channel_id: 'chatgpt',
              meter: 'quota',
              total: 4,
              by_status: { normal: 2, limited: 0, abnormal: 1, disabled: 1 },
              quota_total: 42,
              credits_total: 7777, // 不应跨单位污染 quota 渠道
              unlimited_quota_count: 1,
              unknown_quota_count: 1,
            },
            future_empty: {
              channel_id: 'future_empty',
              meter: 'quota',
              total: 0,
              by_status: { normal: 0, limited: 0, abnormal: 0, disabled: 0 },
              quota_total: 0,
              unlimited_quota_count: 0,
              unknown_quota_count: 0,
            },
            future_ok: {
              channel_id: 'future_ok',
              meter: 'credits',
              total: 1,
              by_status: { normal: 1, limited: 0, abnormal: 0, disabled: 0 },
              credits_total: 120,
              unknown_quota_count: 0,
            },
          },
          total_quota: 42,
          total_credits: 205,
          unlimited_quota_count: 1,
          unknown_quota_count: 2,
        })
      }
      if (url === '/api/channels') {
        return jsonResponse({
          channels: [
            {
              id: 'chatgpt',
              name: 'ChatGPT',
              short_name: 'ChatGPT',
              enabled: true,
              meter_kind: 'quota',
              credential_type: 'oauth_token',
              capabilities: ['image'],
              image_families: ['gpt-image'],
              image_models: ['gpt-image-2.6'],
              account_count: 4,
              healthy_count: 2,
              normal_count: 2,
            },
            {
              id: 'vivify',
              name: 'Vivify Studio',
              short_name: 'Vivify',
              enabled: true,
              meter_kind: 'credits',
              credential_type: 'cookie',
              capabilities: ['image'],
              image_families: ['vivify'],
              image_models: ['vivify-wan-2.7-image'],
              account_count: 2,
              healthy_count: 1,
              normal_count: 1,
              credits_total: 85,
            },
          ],
        })
      }
      throw new Error(`unexpected ${url}`)
    })

    const runtime = await createAuthenticatedRuntime(fetchMock)
    const ds = createRealDataSource(runtime)

    const summary = await ds.getAccountPoolSummary()
    expect(summary.snapshotAt).toBe('2026-12-29T08:30:00Z')
    expect(summary.pool).toEqual({
      total: 9,
      normal: 3,
      limited: 1,
      abnormal: 1,
      disabled: 4,
    })

    expect(summary.channels.map((c) => c.channel)).toEqual([
      'chatgpt',
      'vivify',
      'igly',
      'future_empty',
      'future_ok',
    ])

    const chatgpt = summary.channels[0]!
    expect(chatgpt.healthStatus).toBe('attention')
    expect(chatgpt.routesLabel).toBe('Web / Codex')
    expect(chatgpt.balance.unit).toBe('images_per_day')
    expect(chatgpt.balance.numericTotal).toBe(42)
    expect(chatgpt.balance.unlimitedCount).toBe(1)
    expect(chatgpt.balance.unknownCount).toBe(1)
    expect(chatgpt.balance.zeroCount).toBeNull()

    const vivify = summary.channels[1]!
    expect(vivify.healthStatus).toBe('degraded')
    expect(vivify.balance.unit).toBe('credits')
    expect(vivify.balance.numericTotal).toBe(85)
    expect(vivify.balance.unlimitedCount).toBeNull()
    expect(vivify.balance.unknownCount).toBe(1)
    expect(vivify.balance.zeroCount).toBeNull()

    // 全禁用渠道绝不能报 healthy
    const igly = summary.channels[2]!
    expect(igly.healthStatus).toBe('disabled')
    expect(igly.balance.numericTotal).toBe(0)
    expect(igly.balance.zeroCount).toBeNull()

    // 空渠道绝不能报 healthy
    const emptyCh = summary.channels[3]!
    expect(emptyCh.healthStatus).toBe('empty')
    expect(emptyCh.balance.zeroCount).toBeNull()

    const healthyCh = summary.channels[4]!
    expect(healthyCh.healthStatus).toBe('healthy')

    const catalog = await ds.getChannelCatalog()
    expect(catalog.channels).toEqual([
      {
        id: 'chatgpt',
        name: 'ChatGPT',
        shortName: 'ChatGPT',
        enabled: true,
        routesLabel: 'Web / Codex',
        meterKind: 'quota',
      },
      {
        id: 'vivify',
        name: 'Vivify Studio',
        shortName: 'Vivify',
        enabled: true,
        routesLabel: 'Vivify',
        meterKind: 'credits',
      },
    ])
  })
})

describe('UTC+8 natural day helpers & createRealDataSource.getOverviewCalls', () => {
  it('computes UTC+8 cross-day, cross-month, and cross-year boundaries independently of host timezone', () => {
    expect(getTodayUtc8(Date.parse('2026-12-31T15:59:59Z'))).toBe('2026-12-31')
    expect(getTodayUtc8(Date.parse('2026-12-31T16:00:00Z'))).toBe('2027-01-01')
    expect(getTodayUtc8(Date.parse('2026-02-28T16:00:00Z'))).toBe('2026-03-01')
    expect(getTodayUtc8(Date.parse('2024-02-28T16:00:00Z'))).toBe('2024-02-29')

    const sevenDaysCrossMonth = resolveNaturalDayRange('7d', '2026-03-02')
    expect(sevenDaysCrossMonth.startDate).toBe('2026-02-24')
    expect(sevenDaysCrossMonth.endDate).toBe('2026-03-02')

    // 真实模式传入 24h 时安全回退今日自然日，绝不称作近 24 小时
    const fallbackToday = resolveNaturalDayRange('24h', '2026-12-29')
    expect(fallbackToday.startDate).toBe('2026-12-29')
    expect(fallbackToday.endDate).toBe('2026-12-29')
    expect(fallbackToday.chartRangeLabel).toBe('今日')
    expect(fallbackToday.chartWindowDescription).not.toContain('24 小时')

    // 反序或非法自然日拒绝
    expect(() =>
      resolveNaturalDayRange({ start: '2026-12-30', end: '2026-12-29' }, '2026-12-30'),
    ).toThrow(ConsoleServiceError)
    expect(() =>
      resolveNaturalDayRange({ start: '2026-02-30', end: '2026-03-01' }, '2026-03-01'),
    ).toThrow(ConsoleServiceError)
  })

  it('issues at most 1 GET /api/logs?limit=1&offset=0 request and handles sql, window, unavailable, zero denominator, and named-model denominator accurately', async () => {
    const requestedUrls: string[] = []
    let nextPayload: unknown = null

    const runtime = await createAuthenticatedRuntime(async (input) => {
      requestedUrls.push(String(input))
      return jsonResponse(nextPayload)
    })

    // 固定时钟在 UTC 2026-03-01T16:30:00Z -> UTC+8 为 2026-03-02
    const fixedClock = () => Date.parse('2026-03-01T16:30:00Z')
    const ds = createRealDataSource(runtime, { nowMs: fixedClock })

    // 1. SQL 口径：stats.total(100) != namedModelCallsTotal(80)，不补差不凑 100%，model.channel === undefined
    nextPayload = {
      items: [{ id: 'log-secret', account: 'secret-acc', prompt: 'private prompt' }],
      total: 100,
      limit: 1,
      offset: 0,
      has_more: true,
      facets_scope: 'sql',
      stats_scope: 'sql',
      total_scope: 'sql',
      facets: {
        accounts: { 'acc-secret-1': 100 },
        models: {
          'gpt-image-2.6': 60,
          'vivify-wan-2.7-image': 20,
          '': 15,
          'igly-zero': 0,
        },
      },
      stats: {
        total: 100,
        success: 85,
        failed: 10,
        limited: 5,
        image: 90,
      },
    }

    const sqlSnap = await ds.getOverviewCalls('7d')
    expect(requestedUrls).toEqual([
      '/api/logs?type=call&start_date=2026-02-24&end_date=2026-03-02&limit=1&offset=0',
    ])
    expect(sqlSnap.scope).toBe('sql')
    expect(sqlSnap.scopeLabel).toBe('所选自然日已记录调用（SQL 汇总）')
    expect(sqlSnap.totalCalls).toBe(100)
    expect(sqlSnap.successCalls).toBe(85)
    expect(sqlSnap.failedCalls).toBe(10)
    expect(sqlSnap.limitedCalls).toBe(5)
    expect(sqlSnap.namedModelCallsTotal).toBe(80)
    expect(sqlSnap.activeModelCount).toBe(2)
    expect(sqlSnap.callTrend).toBeNull()
    expect(sqlSnap.supportsChannelBreakdown).toBe(false)
    expect(sqlSnap.trendUnavailableReason).toBe(OVERVIEW_TREND_UNAVAILABLE_REASON)
    expect(sqlSnap.modelShares).toEqual([
      { model: 'gpt-image-2.6', channel: undefined, calls: 60, sharePercent: 75 },
      { model: 'vivify-wan-2.7-image', channel: undefined, calls: 20, sharePercent: 25 },
    ])
    for (const share of sqlSnap.modelShares ?? []) {
      expect(share.channel).toBeUndefined()
    }
    const sqlSerialized = JSON.stringify(sqlSnap)
    expect(sqlSerialized).not.toContain('acc-secret-1')
    expect(sqlSerialized).not.toContain('private prompt')

    // 2. Window 口径 + 分母为 0（零调用）
    nextPayload = {
      items: [],
      total: 0,
      limit: 1,
      offset: 0,
      facets_scope: 'window',
      stats_scope: 'window',
      total_scope: 'window',
      facets: { models: {} },
      stats: { total: 0, success: 0, failed: 0, limited: 0, image: 0 },
    }
    const windowSnap = await ds.getOverviewCalls({
      start: '2026-03-01',
      end: '2026-03-02',
    })
    expect(requestedUrls).toHaveLength(2)
    expect(requestedUrls[1]).toBe(
      '/api/logs?type=call&start_date=2026-03-01&end_date=2026-03-02&limit=1&offset=0',
    )
    expect(windowSnap.scope).toBe('window')
    expect(windowSnap.scopeLabel).toBe('内存/文件窗口样本（非全区间汇总）')
    expect(windowSnap.totalCalls).toBe(0)
    expect(windowSnap.namedModelCallsTotal).toBe(0)
    expect(windowSnap.activeModelCount).toBe(0)
    expect(windowSnap.modelShares).toEqual([])

    // 3. 混合矛盾 scope -> unavailable，全部统计与 modelShares 为 null
    nextPayload = {
      items: [],
      total: 50,
      facets_scope: 'sql',
      stats_scope: 'window',
      total_scope: 'sql',
      facets: { models: { 'gpt-image-2.6': 50 } },
      stats: { total: 50, success: 50, failed: 0, limited: 0, image: 50 },
    }
    const unavailableSnap = await ds.getOverviewCalls('7d')
    expect(unavailableSnap.scope).toBe('unavailable')
    expect(unavailableSnap.scopeLabel).toBe('日志统计口径未知或不一致，暂不可用')
    expect(unavailableSnap.totalCalls).toBeNull()
    expect(unavailableSnap.successCalls).toBeNull()
    expect(unavailableSnap.failedCalls).toBeNull()
    expect(unavailableSnap.limitedCalls).toBeNull()
    expect(unavailableSnap.namedModelCallsTotal).toBeNull()
    expect(unavailableSnap.activeModelCount).toBeNull()
    expect(unavailableSnap.modelShares).toBeNull()
    expect(unavailableSnap.callTrend).toBeNull()
  })
})

describe('createRealDataSource.listAccounts', () => {
  it('queries status_mode=effective + __ungrouped__, strips all secrets via whitelist projection, separates cooldowns, and avoids recentCalls24h', async () => {
    const SYNTHETIC_JWT =
      'eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1c2VyLTEifQ.fakeSig999'
    const SYNTHETIC_REFRESH = 'rt_super_secret_refresh_token_001'
    const SYNTHETIC_SESSION = 'sess_super_secret_session_token_002'
    const SYNTHETIC_COOKIE =
      '__Secure-next-auth.session-token=secretCookieVal888; cf_clearance=cfSecret999'
    const SYNTHETIC_PROXY = 'socks5://proxy_u:ProxySecretPwd@198.51.100.22:1080'
    const SYNTHETIC_ERR = 'upstream failed: Authorization Bearer rawSecretInErr'
    const SYNTHETIC_NESTED = 'nested-hidden-secret-value'

    const capturedUrls: string[] = []
    const runtime = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      capturedUrls.push(url)

      if (url.startsWith('/api/accounts?')) {
        return jsonResponse({
          items: [
            {
              id: 'acc-vivify-01',
              email: 'vivify.operator@example.test',
              channel_id: 'vivify',
              source_type: 'vivify',
              enabled: true,
              effective_status: 'limited',
              reason_code: 'image_cooldown',
              group_id: '',
              remaining_credits: 12,
              daily_image_count: 9,
              image_cooldown_until: '2026-12-29T10:15:00Z',
              upload_cooldown_until: '2026-12-29T10:45:00Z',
              verification_required: false,
              last_remote_checked_at: '2026-12-29T08:00:00Z',
              last_used_at: '2026-12-29T08:10:00Z',
              // 四类凭据 + 代理 + 原始错误 + 嵌套字段
              access_token: SYNTHETIC_JWT,
              refresh_token: SYNTHETIC_REFRESH,
              session_token: SYNTHETIC_SESSION,
              cookie: SYNTHETIC_COOKIE,
              proxy: SYNTHETIC_PROXY,
              last_error: SYNTHETIC_ERR,
              verification_reason: 'raw html secret reason',
              internal_meta: { secret: SYNTHETIC_NESTED },
            },
          ],
          total: 1,
          all_total: 10,
          page: 1,
          page_size: 20,
          as_of: '2026-12-29T09:00:00Z',
        })
      }
      if (url === '/api/account-groups') {
        return jsonResponse({
          groups: [
            {
              id: 'grp-prod',
              name: '生产组',
              proxy: SYNTHETIC_PROXY,
            },
          ],
        })
      }
      if (url === '/api/accounts/summary') {
        return jsonResponse({
          as_of: '2026-12-29T09:00:00Z',
          total: 10,
          by_status: { normal: 7, limited: 2, abnormal: 1, disabled: 0 },
          by_channel: {
            vivify: {
              channel_id: 'vivify',
              meter: 'credits',
              total: 2,
              by_status: { normal: 1, limited: 1, abnormal: 0, disabled: 0 },
              credits_total: 40,
              unknown_quota_count: 0,
            },
          },
          total_quota: 0,
          total_credits: 40,
          unlimited_quota_count: 0,
          unknown_quota_count: 0,
        })
      }
      throw new Error(`unexpected ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const result = await ds.listAccounts({
      channel: 'vivify',
      status: 'limited',
      group: UNGROUPED_ACCOUNT_GROUP_ID,
      search: 'vivify',
      page: 1,
      pageSize: 20,
      filterRevision: 1,
    })

    expect(capturedUrls).toContain(
      '/api/accounts?status_mode=effective&page=1&page_size=20&channel=vivify&status=limited&group_id=__ungrouped__&keyword=vivify',
    )

    // 复现固定样本下钻计数：筛选 1 / 渠道 2 / 全池 10
    expect(result.filteredTotal).toBe(1)
    expect(result.channelTotal).toBe(2)
    expect(result.totalAll).toBe(10)
    expect(result.totalPages).toBe(1)
    expect(result.summaryDegraded).toBe(false)
    expect(result.availableGroups).toEqual([
      { id: '__ungrouped__', name: '未分组' },
      { id: 'grp-prod', name: '生产组' },
    ])

    const item = result.items[0]!
    expect(item.id).toBe('acc-vivify-01')
    expect(item.identifier).toBe('vi***@example.test')
    expect(item.channel).toBe('vivify')
    expect(item.routeLine).toBe('vivify')
    expect(item.status).toBe('limited')
    expect(item.groupId).toBeNull()
    expect(item.group).toBe('未分组')
    expect(item.imageCooldownUntil).toBe('2026-12-29T10:15:00.000Z')
    expect(item.uploadCooldownUntil).toBe('2026-12-29T10:45:00.000Z')
    expect(item.dailyImageCount).toBe(9)
    expect(item.recentCalls24h).toBeUndefined()
    expect(item.statusReason).toBeTruthy()
    expect(item.lastCheckedAt).toBe('2026-12-29T08:00:00.000Z')
    expect(item.lastUsedAt).toBe('2026-12-29T08:10:00.000Z')

    // 零凭据与零敏感字段断言
    const serialized = JSON.stringify(result)
    for (const forbidden of [
      SYNTHETIC_JWT,
      SYNTHETIC_REFRESH,
      SYNTHETIC_SESSION,
      'secretCookieVal888',
      'cfSecret999',
      'ProxySecretPwd',
      '198.51.100.22',
      'rawSecretInErr',
      'raw html secret reason',
      SYNTHETIC_NESTED,
      'vivify.operator@example.test',
      'access_token',
      'refresh_token',
      'session_token',
      'recentCalls24h',
    ]) {
      expect(serialized).not.toContain(forbidden)
    }
  })

  it('blocks credential-shaped search keywords before sending any HTTP request', async () => {
    const fetchMock = vi.fn(async () => jsonResponse({}))
    const runtime = await createAuthenticatedRuntime(fetchMock)
    const ds = createRealDataSource(runtime)

    const credentialQueries = [
      'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.signatureVal',
      'Bearer secret-api-key-1234',
      'sk-1234567890abcdef',
      '__Secure-next-auth.session-token=abc',
      'a=1; b=2',
      'http://admin:secret@proxy.local:8080',
    ]

    for (const search of credentialQueries) {
      await expect(
        ds.listAccounts({
          channel: 'all',
          status: 'all',
          group: 'all',
          search,
          page: 1,
          pageSize: 20,
          filterRevision: 1,
        }),
      ).rejects.toMatchObject({
        kind: 'validation',
        code: 'credential_search_forbidden',
      })
    }

    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('degrades gracefully when summary or account-groups fails without erasing the successfully loaded account list', async () => {
    const runtime = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      if (url.startsWith('/api/accounts?')) {
        return jsonResponse({
          items: [
            {
              id: 'acc-cgpt-01',
              email: 'ops@example.test',
              channel_id: 'chatgpt',
              source_type: 'codex',
              is_codex: true,
              enabled: true,
              effective_status: 'normal',
              reason_code: 'normal',
              group_id: 'grp-unknown',
              quota: 15,
              daily_image_count: 5,
            },
          ],
          total: 25,
          all_total: 40,
          page: 1,
          page_size: 20,
          as_of: '2026-12-29T09:00:00Z',
        })
      }
      return jsonResponse(
        { detail: { code: 'accounts_read_failed', error: 'db error' } },
        503,
      )
    })

    const ds = createRealDataSource(runtime)
    const result = await ds.listAccounts({
      channel: 'chatgpt',
      status: 'all',
      group: 'all',
      search: '',
      page: 1,
      pageSize: 20,
      filterRevision: 0,
    })

    expect(result.items).toHaveLength(1)
    expect(result.items[0]?.id).toBe('acc-cgpt-01')
    expect(result.items[0]?.group).toBe('grp-unknown')
    expect(result.filteredTotal).toBe(25)
    expect(result.totalAll).toBe(40)
    expect(result.totalPages).toBe(2)
    expect(result.channelTotal).toBeNull()
    expect(result.summaryDegraded).toBe(true)
    expect(result.availableGroups).toEqual([
      { id: '__ungrouped__', name: '未分组' },
    ])
  })

  it('aborts listAccounts when session epoch changes mid-flight', async () => {
    let resolveAccounts!: (res: Response) => void
    const runtime = await createAuthenticatedRuntime((input) => {
      const url = String(input)
      if (url.startsWith('/api/accounts?')) {
        return new Promise<Response>((resolve) => {
          resolveAccounts = resolve
        })
      }
      if (url === '/api/account-groups') {
        return Promise.resolve(jsonResponse({ groups: [] }))
      }
      return Promise.resolve(
        jsonResponse({
          as_of: '2026-12-29T09:00:00Z',
          total: 0,
          by_status: { normal: 0, limited: 0, abnormal: 0, disabled: 0 },
          by_channel: {},
          total_quota: 0,
          total_credits: 0,
          unlimited_quota_count: 0,
          unknown_quota_count: 0,
        }),
      )
    })

    const ds = createRealDataSource(runtime)
    const pendingList = ds.listAccounts({
      channel: 'all',
      status: 'all',
      group: 'all',
      search: '',
      page: 1,
      pageSize: 20,
      filterRevision: 0,
    })

    // 模拟中途登出导致 sessionEpoch 推进
    await runtime.auth.logout()
    resolveAccounts(
      jsonResponse({
        items: [],
        total: 0,
        all_total: 0,
        page: 1,
        page_size: 20,
        as_of: '2026-12-29T09:00:00Z',
      }),
    )

    let caught: unknown
    try {
      await pendingList
    } catch (err) {
      caught = err
    }
    expect(isAbortError(caught)).toBe(true)
  })
})

describe('F2 realDataSource: zero_quota_count、显式计量分类、派生统计、实时监控、账号写路径与凭据按需隔离', () => {
  it('getAccountPoolSummary 透传后端真实 zero_quota_count，listAccounts 优先消费显式 meter_kind/quota_state/quota_value 与安全代理投影', async () => {
    const runtime = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      if (url === '/api/accounts/summary') {
        return jsonResponse({
          as_of: '2026-12-29T09:00:00Z',
          total: 4,
          by_status: { normal: 2, limited: 1, abnormal: 0, disabled: 1 },
          by_channel: {
            chatgpt: {
              channel_id: 'chatgpt',
              meter: 'quota',
              total: 2,
              by_status: { normal: 1, limited: 1, abnormal: 0, disabled: 0 },
              quota_total: 0,
              unlimited_quota_count: 1,
              unknown_quota_count: 0,
              zero_quota_count: 1,
            },
            vivify: {
              channel_id: 'vivify',
              meter: 'credits',
              total: 2,
              by_status: { normal: 1, limited: 0, abnormal: 0, disabled: 1 },
              credits_total: 100,
              unknown_quota_count: 0,
              zero_quota_count: 0,
            },
          },
          total_quota: 0,
          total_credits: 100,
          unlimited_quota_count: 1,
          unknown_quota_count: 0,
          zero_quota_count: 1,
        })
      }
      if (url.startsWith('/api/accounts?')) {
        return jsonResponse({
          items: [
            {
              id: 'acc-unlim',
              email: 'u1@example.test',
              channel_id: 'chatgpt',
              source_type: 'codex',
              type: 'plus',
              status: '正常',
              effective_status: 'normal',
              reason_code: 'normal',
              enabled: true,
              quota: 0,
              meter_kind: 'quota',
              quota_state: 'unlimited',
              quota_value: null,
              proxy: 'direct',
              notes: '主力号',
              access_token: 'eyJhbGciOiJIUzI1NiJ9.payload1.sig1',
              refresh_token: '[REDACTED]',
            },
            {
              id: 'acc-zero',
              email: 'u2@example.test',
              channel_id: 'chatgpt',
              source_type: 'web',
              type: 'free',
              status: '限流',
              effective_status: 'limited',
              reason_code: 'quota_exhausted',
              enabled: true,
              quota: 0,
              meter_kind: 'quota',
              quota_state: 'known',
              quota_value: 0,
              proxy: 'http://[REDACTED]@10.0.0.5:8080',
              access_token: '',
              cookie: 'sid=cookie_raw_secret; cf=1',
            },
          ],
          total: 2,
          all_total: 2,
          page: 1,
          page_size: 20,
          as_of: '2026-12-29T09:00:00Z',
        })
      }
      if (url === '/api/account-groups') {
        return jsonResponse({ groups: [], proxy_groups: [] })
      }
      throw new Error(`unexpected ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const summary = await ds.getAccountPoolSummary()
    expect(summary.channels[0]?.balance.zeroCount).toBe(1)
    expect(summary.channels[0]?.balance.formattedSummary).toContain('零额 1')
    expect(summary.channels[1]?.balance.zeroCount).toBe(0)

    const list = await ds.listAccounts({
      channel: 'all',
      status: 'all',
      group: 'all',
      search: '',
      page: 1,
      pageSize: 20,
      filterRevision: 1,
    })

    const unlim = list.items[0]!
    expect(unlim.quota.kind).toBe('unlimited')
    expect(unlim.quotaState).toBe('unlimited')
    expect(unlim.quotaValue).toBeNull()
    expect(unlim.meterKind).toBe('quota')
    expect(unlim.proxy).toBe('direct')
    expect(unlim.accountType).toBe('plus')
    expect(unlim.rawStatus).toBe('正常')
    expect(unlim.notes).toBe('主力号')
    expect(unlim.hasAccessToken).toBe(true)
    expect(unlim.hasRefreshToken).toBe(false) // [REDACTED] 视为无明文配置
    expect(unlim.hasCookie).toBe(false)

    const zero = list.items[1]!
    expect(zero.quota.kind).toBe('numeric')
    expect(zero.quota.remaining).toBe(0)
    expect(zero.quotaState).toBe('known')
    expect(zero.quotaValue).toBe(0)
    expect(zero.proxy).toBe('http://[REDACTED]@10.0.0.5:8080')
    expect(zero.hasAccessToken).toBe(false)
    expect(zero.hasCookie).toBe(true)
    expect(JSON.stringify(list)).not.toContain('payload1')
    expect(JSON.stringify(list)).not.toContain('cookie_raw_secret')
  })

  it('resolveOverviewStatsRange 与 getOverviewStats 严格按 UTC+8 构造互斥查询并校验派生统计响应', async () => {
    const today = '2026-03-02'
    expect(resolveOverviewStatsRange('24h', today).query).toEqual({
      range: '24h',
    })
    expect(resolveOverviewStatsRange('today', today).query).toEqual({
      start_date: '2026-03-02',
      end_date: '2026-03-02',
    })
    expect(resolveOverviewStatsRange('7d', today).query).toEqual({
      start_date: '2026-02-24',
      end_date: '2026-03-02',
    })
    expect(resolveOverviewStatsRange('30d', today).query).toEqual({
      start_date: '2026-02-01',
      end_date: '2026-03-02',
    })
    expect(resolveOverviewStatsRange('90d', today).query).toEqual({
      start_date: '2025-12-03',
      end_date: '2026-03-02',
    })
    expect(resolveOverviewStatsRange('this_month', today).query).toEqual({
      start_date: '2026-03-01',
      end_date: '2026-03-02',
    })

    // 未来日期与超 365 天本地拦截
    expect(() =>
      resolveOverviewStatsRange(
        { start: '2026-03-01', end: '2026-03-03' },
        today,
      ),
    ).toThrow(ConsoleServiceError)
    expect(() =>
      resolveOverviewStatsRange(
        { start: '2025-03-02', end: '2026-03-02' },
        today,
      ),
    ).toThrow(ConsoleServiceError)

    const urls: string[] = []
    const runtime = await createAuthenticatedRuntime(async (input) => {
      urls.push(String(input))
      return jsonResponse({
        scope: 'derived',
        timezone: 'Asia/Shanghai',
        range_mode: '24h',
        granularity: 'hour',
        from: '2026-03-01T16:00:00+08:00',
        to_exclusive: '2026-03-02T16:00:00+08:00',
        as_of: '2026-03-02T16:00:00+08:00',
        coverage: {
          status: 'ready',
          complete: true,
          generation: 3,
          backfill_done: true,
          backfill_progress_pct: 100,
          watermark_at: '2026-03-02T16:00:00+08:00',
          covered_from: '2026-03-01T16:00:00+08:00',
          covered_to_exclusive: '2026-03-02T16:00:00+08:00',
          log_dropped_count: 0,
          log_uncertain_count: 0,
          notice: '',
        },
        totals: {
          total: 10,
          success: 9,
          failed: 1,
          limited: 0,
          unknown: 0,
          success_rate: 90,
          avg_duration_ms: 1200,
          duration_sample_count: 10,
          active_model_count: 1,
          named_model_calls_total: 10,
          unnamed_model_calls_total: 0,
          named_channel_calls_total: 10,
          unnamed_channel_calls_total: 0,
        },
        buckets: [
          {
            start: '2026-03-02T15:00:00+08:00',
            end_exclusive: '2026-03-02T16:00:00+08:00',
            label: '15:00',
            covered: true,
            total: 10,
            success: 9,
            failed: 1,
            limited: 0,
            unknown: 0,
            success_rate: 90,
            avg_duration_ms: 1200,
            duration_sample_count: 10,
            by_channel: [
              {
                channel_id: 'chatgpt',
                present: true,
                total: 10,
                success: 9,
                failed: 1,
                limited: 0,
                unknown: 0,
                success_rate: 90,
                avg_duration_ms: 1200,
                duration_sample_count: 10,
              },
            ],
          },
        ],
        channels: [
          {
            channel_id: 'chatgpt',
            present: true,
            total: 10,
            success: 9,
            failed: 1,
            limited: 0,
            unknown: 0,
            success_rate: 90,
            avg_duration_ms: 1200,
            duration_sample_count: 10,
            share_percent: 100,
          },
        ],
        models: [
          {
            model: 'gpt-image-2.6',
            present: true,
            is_other: false,
            total: 10,
            success: 9,
            failed: 1,
            limited: 0,
            unknown: 0,
            success_rate: 90,
            avg_duration_ms: 1200,
            duration_sample_count: 10,
            share_percent: 100,
          },
        ],
        model_series: [
          {
            model: 'gpt-image-2.6',
            present: true,
            is_other: false,
            total: 10,
            points: [10],
          },
        ],
      })
    })

    const ds = createRealDataSource(runtime, {
      nowMs: () => Date.parse('2026-03-02T08:00:00Z'),
    })
    const stats = await ds.getOverviewStats!('24h')
    expect(urls).toEqual(['/api/overview/stats?range=24h'])
    expect(stats.coverage.status).toBe('ready')
    expect(stats.totals.successRate).toBe(90)
    expect(stats.buckets[0]?.byChannel).toEqual({ chatgpt: 10 })
    expect(stats.modelSeries[0]?.points).toEqual([10])
  })

  it('getMonitorRealtime 省略 all 筛选参数，getMonitorCallDetail 将 404 映射为窗口淘汰语义错误', async () => {
    const urls: string[] = []
    const runtime = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      urls.push(url)
      if (url.startsWith('/api/monitor/realtime?')) {
        return jsonResponse({
          updated_at: '2026-12-29 14:00:00',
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
            active_capacity: 256,
            active_truncated: false,
            events: 1,
            events_capacity: 500,
          },
          summary: {
            active: 0,
            completed: 1,
            total: 1,
            success: 1,
            failed: 0,
            rate_limited: 0,
            unknown: 0,
            success_rate: 100,
            avg_duration_ms: 2100,
            p95_duration_ms: 2100,
            duration_sample_count: 1,
            slow_count: 0,
            very_slow_count: 0,
            by_channel: { chatgpt: 1 },
            by_operation: { image: 1 },
            by_status: { '200': 1 },
            by_endpoint: { '/v1/images/generations': 1 },
            by_model: { 'gpt-image-2.6': 1 },
          },
          active: [],
          recent: [
            {
              call_id: 'call-1',
              trace_id: 'trace-1',
              request_id: 'req-1',
              endpoint: '/v1/images/generations',
              model: 'gpt-image-2.6',
              channel_id: 'chatgpt',
              status: 200,
              duration_ms: 2100,
            },
          ],
          slow: [],
          events: [
            {
              at: '2026-12-29T06:00:00Z',
              call_id: 'call-1',
              stage: 'upstream_execute',
              status: 'ok',
              elapsed_ms: 2000,
            },
          ],
          total: 1,
          limit: 50,
          offset: 0,
        })
      }
      if (url === '/api/monitor/realtime/evicted-call') {
        return jsonResponse({ detail: { error: 'request not found' } }, 404)
      }
      throw new Error(`unexpected ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const snap = await ds.getMonitorRealtime!({
      channel: 'all',
      status: '200',
      limit: 50,
      offset: 0,
    })
    expect(urls[0]).toBe('/api/monitor/realtime?status=200&limit=50&offset=0')
    expect(snap.summary.p95DurationMs).toBe(2100)
    expect(snap.recent[0]?.callId).toBe('call-1')

    await expect(ds.getMonitorCallDetail!('evicted-call')).rejects.toMatchObject({
      kind: 'validation',
      status: 404,
      code: 'not_found',
      message: '该请求已离开当前内存监控窗口或不存在（不代表持久日志已被删除）',
    })
  })

  it('fetchOpaqueAccountIds 严格拒绝 tokens 字段、非 opaque 模式与疑似凭据 ID，并正确解析合法集合', async () => {
    let nextBody: unknown = null
    const capturedUrls: string[] = []
    const runtime = await createAuthenticatedRuntime(async (input) => {
      capturedUrls.push(String(input))
      return jsonResponse(nextBody)
    })
    const ds = createRealDataSource(runtime)

    // 1. 合法 opaque 响应
    nextBody = {
      id_mode: 'opaque',
      account_ids: ['acc-1', 'acc-2'],
      total: 2,
      as_of: '2026-12-29T10:00:00Z',
    }
    const ok = await ds.fetchOpaqueAccountIds!({
      channel: 'chatgpt',
      status: 'limited',
    })
    expect(capturedUrls[0]).toBe(
      '/api/accounts/ids?id_mode=opaque&status_mode=effective&channel=chatgpt&status=limited',
    )
    expect(ok.accountIds).toEqual(['acc-1', 'acc-2'])

    // 2. 夹带 tokens 字段必须拒绝
    nextBody = {
      id_mode: 'opaque',
      account_ids: ['acc-1'],
      tokens: ['eyJhbGciOiJIUzI1NiJ9.leak.sig'],
      total: 1,
      as_of: '2026-12-29T10:00:00Z',
    }
    await expect(ds.fetchOpaqueAccountIds!({})).rejects.toMatchObject({
      code: 'invalid_response',
    })

    // 3. account_ids 含疑似凭据必须拒绝
    nextBody = {
      id_mode: 'opaque',
      account_ids: ['eyJhbGciOiJIUzI1NiJ9.payload.sig'],
      total: 1,
      as_of: '2026-12-29T10:00:00Z',
    }
    await expect(ds.fetchOpaqueAccountIds!({})).rejects.toMatchObject({
      code: 'invalid_response',
    })

    // 4. 计数不完整必须拒绝
    nextBody = {
      id_mode: 'opaque',
      account_ids: ['acc-1'],
      total: 5,
      as_of: '2026-12-29T10:00:00Z',
    }
    await expect(ds.fetchOpaqueAccountIds!({})).rejects.toMatchObject({
      code: 'invalid_response',
    })
  })

  it('账号与分组写路径拦截空集合/遮罩凭据/空续期目标，ChatGPT 探活顺序汇总三来源，409 generation_conflict 精准映射', async () => {
    const calls: Array<{
      method: string
      url: string
      csrf: string | null
      body: unknown
    }> = []

    const runtime = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      const headers = new Headers(init?.headers)
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      calls.push({ method, url, csrf: headers.get('X-CSRF-Token'), body })

      if (url === '/api/accounts/update') {
        const reqBody = body as Record<string, unknown>
        if (reqBody.expected_generation === 1) {
          return jsonResponse(
            {
              detail: {
                code: 'generation_conflict',
                error: 'stale generation',
                current_generation: 2,
              },
            },
            409,
          )
        }
        return jsonResponse({
          item: null,
          items: [],
          generation: 3,
          current_generation: 3,
          previous_generation: 2,
          idempotent: false,
          degraded: false,
        })
      }
      if (url === '/api/accounts' && method === 'DELETE') {
        return jsonResponse({
          removed: 2,
          items: [],
          generation: 4,
          current_generation: 4,
          previous_generation: 3,
          idempotent: false,
          degraded: false,
        })
      }
      if (url === '/api/accounts/probe') {
        const src = (body as { source_type?: string } | undefined)?.source_type
        return jsonResponse({
          current_available: 3,
          current_quota: 30,
          estimated_available: 3,
          estimated_quota: 30,
          unconfirmed_available: 0,
          unknown_quota_count: 0,
          pool_freshness_seconds: 10,
          pool_last_checked_at: '2026-12-29T10:00:00Z',
          pool_refreshed: src === 'web' ? 2 : 1,
          pool_refresh_errors: [],
          probed: {
            ok: src === 'web' ? 2 : 1,
            exhausted: 0,
            invalid: 0,
            unreachable: 0,
          },
          generation: 5,
          current_generation: 5,
          previous_generation: 4,
          degraded: false,
        })
      }
      throw new Error(`unexpected ${method} ${url}`)
    })

    const ds = createRealDataSource(runtime)

    // 本地拦截：空 accountIds / 空续期目标 / 遮罩凭据替换均零出站
    await expect(ds.deleteAccounts!({ accountIds: [] })).rejects.toMatchObject({
      code: 'empty_account_ids',
    })
    await expect(
      ds.batchUpdateAccounts!({ accountIds: [], action: 'disable' }),
    ).rejects.toMatchObject({ code: 'empty_account_ids' })
    await expect(
      ds.bindAccountsGroup!({ accountIds: [], groupId: 'g1' }),
    ).rejects.toMatchObject({ code: 'empty_account_ids' })
    await expect(
      ds.refreshAccounts!({ accountIds: [] }),
    ).rejects.toMatchObject({ code: 'empty_account_ids' })
    await expect(ds.refreshAccounts!({})).rejects.toMatchObject({
      code: 'empty_refresh_target',
    })
    await expect(
      ds.updateAccount!({
        accountId: 'acc-1',
        newAccessToken: 'eyJh***sig',
      }),
    ).rejects.toMatchObject({
      code: 'masked_value_requires_full_replacement',
    })
    expect(calls).toHaveLength(0)

    // 409 generation_conflict 精准映射
    await expect(
      ds.updateAccount!({
        accountId: 'acc-1',
        newAccessToken: 'fresh_real_token_value',
        expectedGeneration: 1,
      }),
    ).rejects.toMatchObject({
      kind: 'conflict',
      status: 409,
      code: 'generation_conflict',
    })
    expect(calls[0]?.csrf).toBe('test-csrf-token')
    expect(calls[0]?.body).toEqual({
      account_id: 'acc-1',
      new_access_token: 'fresh_real_token_value',
      expected_generation: 1,
    })
    expect('access_token' in (calls[0]?.body as Record<string, unknown>)).toBe(
      false,
    )

    // DELETE /api/accounts 传 account_ids + as_task:false + CSRF
    const delRes = await ds.deleteAccounts!({
      accountIds: ['acc-1', 'acc-2'],
    })
    expect(delRes.removed).toBe(2)
    expect(calls[1]?.body).toEqual({
      account_ids: ['acc-1', 'acc-2'],
      as_task: false,
    })

    // probeAccounts('chatgpt') 顺序探测 web / codex / chatgpt 并汇总
    const probeRes = await ds.probeAccounts!({ sourceType: 'chatgpt' })
    const probeBodies = calls
      .filter((c) => c.url === '/api/accounts/probe')
      .map((c) => (c.body as { source_type?: string }).source_type)
    expect(probeBodies).toEqual(['web', 'codex', 'chatgpt'])
    expect(probeRes.poolRefreshed).toBe(4)
    expect(probeRes.probed.ok).toBe(4)
  })

  it('revealAccountCredentials 按需临时读取单号四类凭据（含回退分页），绝不写入 QueryClient 或存储', async () => {
    const qc = createQueryClient()
    const runtime = createRealAuthRuntime(qc, {
      apiBase: '',
      fetchImpl: async (input) => {
        const url = String(input)
        if (url === '/auth/login') {
          return jsonResponse({
            ok: true,
            authenticated: true,
            csrf_token: 'csrf-reveal',
            version: '1.0.0',
          })
        }
        if (url.includes('keyword=token%3Asynth99')) {
          // 模拟运行期合成 ID 未命中 DB id 列 keyword 检索
          return jsonResponse({
            items: [],
            total: 0,
            all_total: 1,
            page: 1,
            page_size: 100,
            as_of: '2026-12-29T10:00:00Z',
          })
        }
        if (url.includes('page_size=500')) {
          return jsonResponse({
            items: [
              {
                id: 'token:synth99',
                access_token: 'raw_access_secret_99',
                refresh_token: '[REDACTED]',
                session_token: 'raw_session_secret_99',
                cookie: '',
              },
            ],
            total: 1,
            all_total: 1,
            page: 1,
            page_size: 500,
            as_of: '2026-12-29T10:00:00Z',
          })
        }
        throw new Error(`unexpected ${url}`)
      },
    })
    await runtime.auth.login('pwd')
    const ds = createRealDataSource(runtime)

    const revealed = await ds.revealAccountCredentials!('token:synth99', {
      channel: 'chatgpt',
    })
    expect(revealed).toEqual({
      accountId: 'token:synth99',
      accessToken: 'raw_access_secret_99',
      sessionToken: 'raw_session_secret_99',
    })
    // 绝不写入 QueryClient 或 Web Storage
    expect(qc.getQueryCache().getAll()).toHaveLength(0)
    expect(window.localStorage.length).toBe(0)
    expect(window.sessionStorage.length).toBe(0)
  })

  it('[W3] 服务端句子级错误中内嵌的 JWT、Bearer/Basic、密钥前缀、Cookie 与代理密码在解析入缓存前全部脱敏', async () => {
    const embeddedJwt =
      'eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1c2VyOTkifQ.sigSecret99'
    const runtime = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      if (url === '/api/monitor/realtime') {
        return jsonResponse({
          updated_at: '2026-12-29 14:00:00',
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
            active_capacity: 256,
            active_truncated: false,
            events: 0,
            events_capacity: 500,
          },
          summary: {
            active: 0,
            completed: 1,
            total: 1,
            success: 0,
            failed: 1,
            rate_limited: 0,
            unknown: 0,
            success_rate: 0,
            avg_duration_ms: 500,
            p95_duration_ms: 500,
            duration_sample_count: 1,
            slow_count: 0,
            very_slow_count: 0,
            by_channel: { chatgpt: 1 },
            by_operation: { image: 1 },
            by_status: { '500': 1 },
            by_endpoint: { '/v1/images/generations': 1 },
            by_model: { 'gpt-image-2.6': 1 },
          },
          active: [],
          recent: [
            {
              call_id: 'call-leak-1',
              trace_id: 'trace-leak-1',
              request_id: 'req-leak-1',
              endpoint: '/v1/images/generations',
              model: 'gpt-image-2.6',
              channel_id: 'chatgpt',
              status: 500,
              duration_ms: 500,
              error: `dial http://proxyu:ProxyPass99@10.0.0.2:8080 with token ${embeddedJwt} and cf_clearance=cfVal888 failed`,
            },
          ],
          slow: [],
          events: [],
          total: 1,
          limit: 50,
          offset: 0,
        })
      }
      throw new Error(`unexpected ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const snap = await ds.getMonitorRealtime!()
    const errText = snap.recent[0]?.error ?? ''
    expect(errText).not.toContain('ProxyPass99')
    expect(errText).not.toContain('proxyu')
    expect(errText).not.toContain(embeddedJwt)
    expect(errText).not.toContain('cfVal888')
    expect(errText).toContain('http://[REDACTED]@10.0.0.2:8080')
    expect(errText).toContain('[REDACTED]')
  })
})

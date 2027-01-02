import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it, vi } from 'vitest'
import { ConsoleServiceError } from '@/contracts/console'
import { createDemoServices } from '@/test/fixtures/mockConsoleServices'
import { bootstrapRealConsoleServices } from './bootstrap'
import { createRealAuthRuntime } from './authService'
import { isAbortError, toConsoleErrorInfo } from './http'
import {
  isRedactedChangedMarker,
  maskEmbeddedCredentials,
  parseAdminOperationDetailResponse,
} from './schemas'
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

function textResponse(body: string, status = 200): Response {
  return new Response(body, {
    status,
    headers: new Headers({ 'Content-Type': 'text/html; charset=utf-8' }),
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
    // C02 · A06：已认证管理员账号列表展示完整非凭据邮箱原文，同时仍 100% 剥离六类秘密与代理口令
    expect(item.identifier).toBe('vivify.operator@example.test')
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

    // 零凭据与零敏感字段断言（四类凭据 + 代理口令 + 原始错误/嵌套秘密全部剥离）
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

describe('F3 realDataSource: 应用 API 密钥生命周期、三态授权、冲突版本与写入结果未知分类', () => {
  it('listApiKeys 严格保留 allowed_channels 三态（null / 子集 / 历史 []）、generation=0 及白名单剥离敏感字段', async () => {
    let omitGeneration = false
    const runtime = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      if (url === '/api/keys') {
        const body: Record<string, unknown> = {
          items: [
            {
              id: 'key-all-01',
              name: '全渠道密钥',
              key_prefix: 'sk-...a1b2',
              key_hash: 'sha256:should-never-leak-hash-001',
              role: 'admin',
              secret_extra: 'raw-secret-extra-001',
              enabled: true,
              allowed_channels: null,
              allowed_routes: null,
              ip_allow: ['198.51.100.0/24'],
              ip_deny: [],
              created_at: '2026-12-01T00:00:00Z',
              rotated_at: null,
              last_used_at: '2026-12-29T08:00:00Z',
              usage_summary: {
                total_calls: 120,
                success_calls: 115,
                failed_calls: 5,
              },
            },
            {
              id: 'key-subset-02',
              name: '限定渠道密钥',
              key_prefix: 'sk-...c3d4',
              enabled: true,
              allowed_channels: ['ChatGPT', 'vivify', 'chatgpt'],
              allowed_routes: ['codex', 'codex'],
              ip_allow: [],
              ip_deny: ['203.0.113.9'],
              created_at: '2026-12-10T00:00:00Z',
              rotated_at: '2026-12-20T00:00:00Z',
              last_used_at: null,
              usage_summary: {
                total_calls: 30,
                success_calls: 28,
                failed_calls: 2,
              },
            },
            {
              id: 'key-zero-03',
              name: '历史零授权密钥',
              key_prefix: 'sk-...e5f6',
              enabled: false,
              allowed_channels: [],
              allowed_routes: [],
              ip_allow: [],
              ip_deny: [],
              created_at: '2026-11-01T00:00:00Z',
              rotated_at: null,
              last_used_at: null,
              usage_summary: {
                total_calls: 0,
                success_calls: 0,
                failed_calls: 0,
              },
            },
          ],
        }
        if (!omitGeneration) {
          body.generation = 0
        }
        return jsonResponse(body)
      }
      throw new Error(`unexpected ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const snap0 = await ds.listApiKeys!()
    expect(snap0.generation).toBe(0)
    expect(snap0.items).toHaveLength(3)
    expect(snap0.items[0]?.allowedChannels).toBeNull()
    expect(snap0.items[0]?.allowedRoutes).toBeNull()
    expect(snap0.items[0]?.usageSummary).toEqual({
      totalCalls: 120,
      successCalls: 115,
      failedCalls: 5,
    })
    expect(snap0.items[1]?.allowedChannels).toEqual(['chatgpt', 'vivify'])
    expect(snap0.items[1]?.allowedRoutes).toEqual(['codex'])
    // 历史零授权 [] 严禁归一为 null
    expect(snap0.items[2]?.allowedChannels).toEqual([])
    expect(snap0.items[2]?.allowedChannels).not.toBeNull()
    expect(snap0.items[2]?.allowedRoutes).toBeNull()

    const serialized = JSON.stringify(snap0)
    expect(serialized).not.toContain('should-never-leak-hash-001')
    expect(serialized).not.toContain('key_hash')
    expect(serialized).not.toContain('raw-secret-extra-001')
    expect(serialized).not.toContain('"role"')

    omitGeneration = true
    const snapNoGen = await ds.listApiKeys!()
    expect(snapNoGen.generation).toBeNull()
  })

  it('createApiKey / updateApiKey / rotateApiKey / deleteApiKey 严格校验版本、局部 PATCH、单段编码、缺 key 返回 null 与本地阻断', async () => {
    const captured: Array<{
      method: string
      url: string
      csrf: string | null
      body: unknown
    }> = []
    let createMode: 'with-key' | 'missing-key' = 'with-key'

    const baseKeyItem = {
      id: 'key/special?a=1',
      name: '网关密钥 A',
      key_prefix: 'sk-...9988',
      enabled: true,
      allowed_channels: ['chatgpt'],
      allowed_routes: ['web'],
      ip_allow: ['198.51.100.1'],
      ip_deny: [],
      created_at: '2026-12-29T01:00:00Z',
      rotated_at: null,
      last_used_at: null,
    }

    const runtime = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      const headers = new Headers(init?.headers)
      const parsedBody =
        typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
      captured.push({
        method,
        url,
        csrf: headers.get('X-CSRF-Token'),
        body: parsedBody,
      })

      if (url === '/api/keys' && method === 'POST') {
        return jsonResponse({
          ...(createMode === 'with-key'
            ? { key: '  sk-synthetic-once-only-secret-001  ' }
            : {}),
          item: { ...baseKeyItem, usage_summary: undefined },
          items: [
            {
              ...baseKeyItem,
              usage_summary: {
                total_calls: 0,
                success_calls: 0,
                failed_calls: 0,
              },
            },
          ],
          generation: 1,
          current_generation: 1,
          previous_generation: 0,
          idempotent: false,
          degraded: false,
        })
      }

      if (url === '/api/keys/key%2Fspecial%3Fa%3D1' && method === 'PATCH') {
        return jsonResponse({
          item: {
            ...baseKeyItem,
            ip_allow: [],
            usage_summary: {
              total_calls: 3,
              success_calls: 3,
              failed_calls: 0,
            },
          },
          items: [
            {
              ...baseKeyItem,
              ip_allow: [],
              usage_summary: {
                total_calls: 3,
                success_calls: 3,
                failed_calls: 0,
              },
            },
          ],
          generation: 2,
          current_generation: 2,
          previous_generation: 1,
          idempotent: false,
          degraded: false,
        })
      }

      if (
        url === '/api/keys/key%2Fspecial%3Fa%3D1/rotate' &&
        method === 'POST'
      ) {
        return jsonResponse({
          key: 'sk-synthetic-rotated-secret-002',
          item: {
            ...baseKeyItem,
            key_prefix: 'sk-...7766',
            rotated_at: '2026-12-29T05:00:00Z',
          },
          items: [
            {
              ...baseKeyItem,
              key_prefix: 'sk-...7766',
              rotated_at: '2026-12-29T05:00:00Z',
            },
          ],
          generation: 3,
          current_generation: 3,
          previous_generation: 2,
          idempotent: false,
          degraded: false,
        })
      }

      if (url === '/api/keys/key%2Fspecial%3Fa%3D1' && method === 'DELETE') {
        return jsonResponse({
          deleted: 'key/special?a=1',
          items: [],
          generation: 4,
          current_generation: 4,
          previous_generation: 3,
          idempotent: false,
          degraded: false,
        })
      }

      throw new Error(`unexpected ${method} ${url}`)
    })

    const ds = createRealDataSource(runtime)

    // 1. 非法 expectedGeneration / 创建传 [] / 空 PATCH / 空 ID 全部本地阻断（0 出站）
    for (const badGen of [
      Number.NaN,
      -1,
      1.5,
      undefined as unknown as number,
    ]) {
      await expect(
        ds.createApiKey!({
          name: 'test',
          expectedGeneration: badGen,
        }),
      ).rejects.toMatchObject({
        kind: 'validation',
        code: 'invalid_expected_generation',
      })
    }
    await expect(
      ds.createApiKey!({
        name: 'empty-channels',
        allowedChannels: [],
        expectedGeneration: 0,
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'validation_error',
    })
    await expect(
      ds.updateApiKey!('key-1', {
        allowedChannels: [],
        expectedGeneration: 1,
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'validation_error',
      message: '不允许以空渠道数组保存；请选择至少一个渠道或显式设为全部渠道',
      outcomeUnknown: false,
    })
    await expect(
      ds.updateApiKey!('key-1', { expectedGeneration: 1 }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'validation_error',
    })
    await expect(
      ds.deleteApiKey!('   ', { expectedGeneration: 1 }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'invalid_key_id',
    })
    for (const invalidId of ['.', '..', ' . ', ' .. ', 'key\x00id', 'key\nid', '\tkey-1', 'key\x1fid', 'key\x7fid']) {
      await expect(
        ds.updateApiKey!(invalidId, { name: 'new', expectedGeneration: 1 }),
      ).rejects.toMatchObject({
        kind: 'validation',
        code: 'invalid_key_id',
        outcomeUnknown: false,
      })
      await expect(
        ds.rotateApiKey!(invalidId, { expectedGeneration: 1 }),
      ).rejects.toMatchObject({
        kind: 'validation',
        code: 'invalid_key_id',
        outcomeUnknown: false,
      })
      await expect(
        ds.deleteApiKey!(invalidId, { expectedGeneration: 1 }),
      ).rejects.toMatchObject({
        kind: 'validation',
        code: 'invalid_key_id',
        outcomeUnknown: false,
      })
      await expect(
        ds.deleteProxyGroup!(invalidId, { expectedGeneration: 1 }),
      ).rejects.toMatchObject({
        kind: 'validation',
        code: 'invalid_proxy_id',
        outcomeUnknown: false,
      })
      await expect(
        ds.deleteProxyProfile!(invalidId, { expectedGeneration: 1 }),
      ).rejects.toMatchObject({
        kind: 'validation',
        code: 'invalid_proxy_id',
        outcomeUnknown: false,
      })
    }
    expect(captured).toHaveLength(0)

    // 2. 创建密钥（expected_generation: 0 合法）返回一次性顶层明文 key，降级缺 usage_summary 回退全 0
    const created = await ds.createApiKey!({
      name: '网关密钥 A',
      allowedChannels: ['chatgpt'],
      allowedRoutes: ['web'],
      ipAllow: ['198.51.100.1'],
      expectedGeneration: 0,
      idempotencyKey: 'idem-create-1',
    })
    expect(created.key).toBe('sk-synthetic-once-only-secret-001')
    expect(created.generation).toBe(1)
    expect(created.item?.usageSummary).toEqual({
      totalCalls: 0,
      successCalls: 0,
      failedCalls: 0,
    })
    expect(captured[0]).toEqual({
      method: 'POST',
      url: '/api/keys',
      csrf: 'test-csrf-token',
      body: {
        name: '网关密钥 A',
        allowed_channels: ['chatgpt'],
        allowed_routes: ['web'],
        ip_allow: ['198.51.100.1'],
        expected_generation: 0,
        idempotency_key: 'idem-create-1',
      },
    })

    // 3. 创建响应缺失 key 时明确返回 key: null，绝不假造成功明文
    createMode = 'missing-key'
    const createdNoKey = await ds.createApiKey!({
      name: '缺密返回',
      expectedGeneration: 0,
    })
    expect(createdNoKey.key).toBeNull()

    // 4. 局部 PATCH：仅发送显式提供的字段（含清空 ip_allow: []），未触碰字段绝不出现在请求体；ID 单段编码
    const updated = await ds.updateApiKey!('key/special?a=1', {
      ipAllow: [],
      expectedGeneration: 1,
    })
    expect(updated.key).toBeNull()
    expect(updated.generation).toBe(2)
    expect(captured[2]).toEqual({
      method: 'PATCH',
      url: '/api/keys/key%2Fspecial%3Fa%3D1',
      csrf: 'test-csrf-token',
      body: {
        ip_allow: [],
        expected_generation: 1,
      },
    })
    const patchBody = captured[2]!.body as Record<string, unknown>
    expect('name' in patchBody).toBe(false)
    expect('enabled' in patchBody).toBe(false)
    expect('allowed_channels' in patchBody).toBe(false)
    expect('allowed_routes' in patchBody).toBe(false)
    expect('ip_deny' in patchBody).toBe(false)

    // 5. 轮换密钥（单段编码 + 控制体）
    const rotated = await ds.rotateApiKey!('key/special?a=1', {
      expectedGeneration: 2,
      idempotencyKey: 'idem-rot-1',
    })
    expect(rotated.key).toBe('sk-synthetic-rotated-secret-002')
    expect(rotated.item?.keyPrefix).toBe('sk-...7766')
    expect(captured[3]).toEqual({
      method: 'POST',
      url: '/api/keys/key%2Fspecial%3Fa%3D1/rotate',
      csrf: 'test-csrf-token',
      body: {
        expected_generation: 2,
        idempotency_key: 'idem-rot-1',
      },
    })

    // 6. DELETE 附带 JSON 控制体 + 单段编码
    const deleted = await ds.deleteApiKey!('key/special?a=1', {
      expectedGeneration: 3,
      idempotencyKey: 'idem-del-1',
    })
    expect(deleted.deleted).toBe('key/special?a=1')
    expect(deleted.items).toEqual([])
    expect(captured[4]).toEqual({
      method: 'DELETE',
      url: '/api/keys/key%2Fspecial%3Fa%3D1',
      csrf: 'test-csrf-token',
      body: {
        expected_generation: 3,
        idempotency_key: 'idem-del-1',
      },
    })
  })

  it('精确分类三类 409（含 conflictGeneration）、非 JSON 2xx / 502 / 504 写结果未知，以及显式 JSON 业务 500/503 非未知拒绝', async () => {
    let nextResponse: Response = jsonResponse({})
    const runtime = await createAuthenticatedRuntime(async () => nextResponse)
    const ds = createRealDataSource(runtime)

    // 1. 409 generation_conflict 提取安全整数 conflictGeneration（含 0）且文案通用、不透传服务端原文
    nextResponse = jsonResponse(
      {
        detail: {
          code: 'generation_conflict',
          error: 'RAW SECRET: expected 1 got 7 on /etc/config.json',
          generation: 7,
          current_generation: 7,
        },
      },
      409,
    )
    let conflictErr: unknown
    try {
      await ds.updateApiKey!('key-1', { name: '新名', expectedGeneration: 1 })
    } catch (err) {
      conflictErr = err
    }
    expect(conflictErr).toBeInstanceOf(ConsoleServiceError)
    const ce = conflictErr as ConsoleServiceError
    expect(ce.kind).toBe('conflict')
    expect(ce.status).toBe(409)
    expect(ce.code).toBe('generation_conflict')
    expect(ce.conflictGeneration).toBe(7)
    expect(ce.outcomeUnknown).toBe(false)
    expect(ce.message).toContain('数据已被其他操作更新（版本冲突）')
    expect(ce.message).not.toContain('RAW SECRET')
    expect(ce.message).not.toContain('/etc/config.json')
    expect(toConsoleErrorInfo(ce).conflictGeneration).toBe(7)

    // 2. 409 idempotency_conflict
    nextResponse = jsonResponse(
      {
        detail: {
          code: 'idempotency_conflict',
          error: 'idem mismatch',
        },
      },
      409,
    )
    await expect(
      ds.createApiKey!({
        name: 'k1',
        expectedGeneration: 1,
        idempotencyKey: 'dup-key',
      }),
    ).rejects.toMatchObject({
      kind: 'conflict',
      status: 409,
      code: 'idempotency_conflict',
      conflictGeneration: null,
      outcomeUnknown: false,
    })

    // 3. 409 secret_replay_unavailable 独立语义与 conflictGeneration
    nextResponse = jsonResponse(
      {
        detail: {
          code: 'secret_replay_unavailable',
          error: 'raw internal replay detail',
          current_generation: 0,
        },
      },
      409,
    )
    await expect(
      ds.rotateApiKey!('key-1', {
        expectedGeneration: 0,
        idempotencyKey: 'idem-replay',
      }),
    ).rejects.toMatchObject({
      kind: 'conflict',
      status: 409,
      code: 'secret_replay_unavailable',
      conflictGeneration: 0,
      outcomeUnknown: false,
    })

    // 4. 写请求返回非 JSON 2xx（如网关返回 HTML 200）-> outcomeUnknown=true (invalid_write_response)
    nextResponse = textResponse('<html><body>ok proxy page</body></html>', 200)
    await expect(
      ds.createApiKey!({ name: 'k2', expectedGeneration: 1 }),
    ).rejects.toMatchObject({
      kind: 'network_unknown',
      status: 200,
      code: 'invalid_write_response',
      outcomeUnknown: true,
    })

    // 5. 写请求返回 502 / 504 / 非 JSON 500 / 空体 500 & 503 / 无错误码 JSON 500 & 503 -> outcomeUnknown=true
    for (const [status, res] of [
      [502, textResponse('<html>502 Bad Gateway</html>', 502)],
      [504, textResponse('<html>504 Gateway Timeout</html>', 504)],
      [500, textResponse('<html>500 Internal Proxy Error</html>', 500)],
      [500, new Response('', { status: 500 })],
      [503, new Response('   ', { status: 503 })],
      [500, jsonResponse({ detail: { error: 'uncoded failure' } }, 500)],
      [503, jsonResponse({}, 503)],
    ] as const) {
      nextResponse = res
      await expect(
        ds.deleteApiKey!('key-1', { expectedGeneration: 1 }),
      ).rejects.toMatchObject({
        status,
        outcomeUnknown: true,
      })
    }

    // 6. 写请求返回显式 JSON 503 maintenance_mode / 500 api_keys_write_failed -> outcomeUnknown=false
    nextResponse = jsonResponse(
      { detail: { code: 'maintenance_mode', error: 'restoring' } },
      503,
    )
    await expect(
      ds.deleteApiKey!('key-1', { expectedGeneration: 1 }),
    ).rejects.toMatchObject({
      kind: 'maintenance',
      status: 503,
      code: 'maintenance_mode',
      outcomeUnknown: false,
    })

    nextResponse = jsonResponse(
      { detail: { code: 'api_keys_write_failed', error: 'disk error' } },
      500,
    )
    await expect(
      ds.createApiKey!({ name: 'k3', expectedGeneration: 1 }),
    ).rejects.toMatchObject({
      kind: 'server_error',
      status: 500,
      code: 'api_keys_write_failed',
      outcomeUnknown: false,
    })

    // 7. 写请求返回合法 JSON 200 但结构畸形（缺少 items/generation 或非安全整数 generation）-> outcomeUnknown=true
    nextResponse = jsonResponse({ unexpected: true }, 200)
    await expect(
      ds.rotateApiKey!('key-1', { expectedGeneration: 1 }),
    ).rejects.toMatchObject({
      kind: 'network_unknown',
      code: 'invalid_write_response',
      outcomeUnknown: true,
    })

    nextResponse = jsonResponse({ items: [], generation: Number.MAX_SAFE_INTEGER + 1 }, 200)
    await expect(ds.listApiKeys!()).rejects.toMatchObject({
      kind: 'server_error',
      code: 'invalid_response',
      outcomeUnknown: false,
    })
  })
})

describe('F3 realDataSource: 代理组、命名配置、聚合运行态与共享设置代理切片', () => {
  it('listProxyGroups & listProxyProfiles 保留 generation=0 与省略->null，兼容三类历史并发字段并保护遮罩 URL', async () => {
    let omitGen = false
    const runtime = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      if (url === '/api/proxy/groups') {
        return jsonResponse({
          ...(omitGen ? {} : { generation: 0 }),
          groups: [
            {
              id: 'grp-1',
              name: '主力组',
              strategy: 'round_robin',
              rotation_interval_minutes: 10,
              enabled: true,
              notes: '生产出口',
              unknown_extra: 'should-be-dropped',
              nodes: [
                {
                  id: 'n-explicit-zero',
                  name: '不限并发节点',
                  url: 'http://[REDACTED]@node-a.example.test:8080',
                  enabled: true,
                  image_concurrency_limit: 0,
                },
                {
                  id: 'n-legacy-1',
                  name: '旧字段 image_concurrency',
                  url: 'http://node-b.example.test:8080',
                  enabled: true,
                  image_concurrency: 15,
                },
                {
                  id: 'n-legacy-2',
                  name: '旧字段 max_image_concurrency',
                  url: 'socks5://rawUser:RawSecretPwd@node-c.example.test:1080',
                  enabled: false,
                  max_image_concurrency: 25,
                },
                {
                  id: 'n-default-30',
                  name: '缺省并发回退 30',
                  url: 'http://node-d.example.test:8080',
                  enabled: true,
                },
              ],
            },
          ],
        })
      }
      if (url === '/api/proxy/profiles') {
        return jsonResponse({
          ...(omitGen ? {} : { generation: 0 }),
          profiles: [
            {
              id: 'prof-1',
              name: '历史配置',
              proxy: 'http://[REDACTED]@legacy.example.test:3128',
              no_proxy: 'localhost',
              enabled: true,
              notes: '兼容旧配置',
            },
          ],
        })
      }
      throw new Error(`unexpected ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const groupsSnap = await ds.listProxyGroups!()
    expect(groupsSnap.generation).toBe(0)
    expect(groupsSnap.groups).toHaveLength(1)
    const nodes = groupsSnap.groups[0]!.nodes
    expect(nodes.map((n) => n.imageConcurrencyLimit)).toEqual([0, 15, 25, 30])
    expect(nodes[0]?.url).toBe('http://[REDACTED]@node-a.example.test:8080')
    // 若服务端意外泄漏明文口令，前端投影仍强制脱敏
    expect(nodes[2]?.url).toBe('[REDACTED]')
    expect(JSON.stringify(groupsSnap)).not.toContain('RawSecretPwd')
    expect(JSON.stringify(groupsSnap)).not.toContain('should-be-dropped')

    const profilesSnap = await ds.listProxyProfiles!()
    expect(profilesSnap.generation).toBe(0)
    expect(profilesSnap.profiles[0]).toEqual({
      id: 'prof-1',
      name: '历史配置',
      proxy: 'http://[REDACTED]@legacy.example.test:3128',
      noProxy: 'localhost',
      enabled: true,
      notes: '兼容旧配置',
    })

    omitGen = true
    expect((await ds.listProxyGroups!()).generation).toBeNull()
    expect((await ds.listProxyProfiles!()).generation).toBeNull()
  })

  it('saveProxyGroup / deleteProxyGroup / saveProxyProfile / deleteProxyProfile 校验并发边界、create_only、DELETE 控制体与 409/404/503 错误', async () => {
    const calls: Array<{
      method: string
      url: string
      csrf: string | null
      body: unknown
    }> = []
    let deleteGroupMode: 'ok' | 'ref_conflict' | 'not_found' | 'check_failed' =
      'ok'

    const runtime = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      const headers = new Headers(init?.headers)
      const body =
        typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
      calls.push({ method, url, csrf: headers.get('X-CSRF-Token'), body })

      if (url === '/api/proxy/groups' && method === 'POST') {
        return jsonResponse({
          group: {
            id: 'grp-new',
            name: '新建组',
            strategy: 'time_window',
            rotation_interval_minutes: 30,
            enabled: true,
            notes: '说明',
            nodes: [
              {
                id: 'n1',
                name: '默认 30',
                url: 'http://[REDACTED]@p1.example.test:8080',
                enabled: true,
                image_concurrency_limit: 30,
                notes: '',
              },
              {
                id: 'n2',
                name: '不限 0',
                url: 'http://p2.example.test:8080',
                enabled: true,
                image_concurrency_limit: 0,
                notes: '',
              },
              {
                id: 'n3',
                name: '上限 10000',
                url: 'http://p3.example.test:8080',
                enabled: true,
                image_concurrency_limit: 10000,
                notes: '',
              },
            ],
          },
          groups: [],
          profiles: [],
          generation: 1,
          previous_generation: 0,
          idempotent: false,
          degraded: false,
        })
      }

      if (url === '/api/proxy/groups/grp%2Fslash' && method === 'DELETE') {
        if (deleteGroupMode === 'ref_conflict') {
          return jsonResponse(
            {
              detail: {
                code: 'reference_conflict',
                error: 'still referenced by account group',
              },
            },
            409,
          )
        }
        if (deleteGroupMode === 'not_found') {
          return jsonResponse(
            { detail: { code: 'not_found', error: 'missing' } },
            404,
          )
        }
        if (deleteGroupMode === 'check_failed') {
          return jsonResponse(
            {
              detail: {
                code: 'accounts_read_failed',
                error: 'db unreachable',
              },
            },
            503,
          )
        }
        return jsonResponse({
          deleted: 'grp/slash',
          groups: [],
          profiles: [],
          generation: 2,
          previous_generation: 1,
          idempotent: false,
          degraded: false,
        })
      }

      if (url === '/api/proxy/profiles' && method === 'POST') {
        return jsonResponse({
          profile: {
            id: 'prof-new',
            name: '命名出口',
            proxy: 'http://[REDACTED]@p.example.test:8080',
            no_proxy: '',
            enabled: true,
            notes: '',
          },
          profiles: [],
          groups: [],
          generation: 3,
          previous_generation: 2,
          idempotent: false,
          degraded: false,
        })
      }

      if (url === '/api/proxy/profiles/prof-1' && method === 'DELETE') {
        return jsonResponse({
          deleted: 'prof-1',
          profiles: [],
          groups: [],
          generation: 4,
          previous_generation: 3,
          idempotent: false,
          degraded: false,
        })
      }

      throw new Error(`unexpected ${method} ${url}`)
    })

    const ds = createRealDataSource(runtime)

    // 本地校验阻断非法并发与非法 generation（0 出站）
    for (const badLimit of [-1, 10001, 1.5, Number.NaN]) {
      await expect(
        ds.saveProxyGroup!({
          name: 'bad',
          strategy: 'request_random',
          rotationIntervalMinutes: 0,
          enabled: true,
          notes: '',
          expectedGeneration: 0,
          nodes: [
            {
              name: 'n',
              url: 'http://p.example.test:8080',
              enabled: true,
              imageConcurrencyLimit: badLimit,
            },
          ],
        }),
      ).rejects.toMatchObject({ kind: 'validation', code: 'validation_error' })
    }
    await expect(
      ds.saveProxyGroup!({
        name: 'missing-gen',
        strategy: 'request_random',
        rotationIntervalMinutes: 0,
        enabled: true,
        notes: '',
        expectedGeneration: undefined as unknown as number,
        nodes: [],
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'invalid_expected_generation',
    })
    expect(calls).toHaveLength(0)

    // 正常保存代理组：create_only=true，并发 30 / 0（显式保留）/ 10000，遮罩 URL 原样回传
    const savedGroup = await ds.saveProxyGroup!({
      id: 'grp-new',
      name: '新建组',
      strategy: 'time_window',
      rotationIntervalMinutes: 30,
      enabled: true,
      notes: '说明',
      createOnly: true,
      expectedGeneration: 0,
      idempotencyKey: 'idem-grp-1',
      nodes: [
        {
          id: 'n1',
          name: '默认 30',
          url: 'http://[REDACTED]@p1.example.test:8080',
          enabled: true,
          imageConcurrencyLimit: 30,
        },
        {
          id: 'n2',
          name: '不限 0',
          url: 'http://p2.example.test:8080',
          enabled: true,
          imageConcurrencyLimit: 0,
        },
        {
          id: 'n3',
          name: '上限 10000',
          url: 'http://p3.example.test:8080',
          enabled: true,
          imageConcurrencyLimit: 10000,
        },
      ],
    })
    expect(savedGroup.generation).toBe(1)
    expect(savedGroup.group?.nodes.map((n) => n.imageConcurrencyLimit)).toEqual([
      30, 0, 10000,
    ])
    expect(calls[0]?.csrf).toBe('test-csrf-token')
    expect(calls[0]?.body).toEqual({
      id: 'grp-new',
      name: '新建组',
      strategy: 'time_window',
      rotation_interval_minutes: 30,
      enabled: true,
      notes: '说明',
      create_only: true,
      expected_generation: 0,
      idempotency_key: 'idem-grp-1',
      nodes: [
        {
          id: 'n1',
          name: '默认 30',
          url: 'http://[REDACTED]@p1.example.test:8080',
          enabled: true,
          image_concurrency_limit: 30,
          notes: '',
        },
        {
          id: 'n2',
          name: '不限 0',
          url: 'http://p2.example.test:8080',
          enabled: true,
          image_concurrency_limit: 0,
          notes: '',
        },
        {
          id: 'n3',
          name: '上限 10000',
          url: 'http://p3.example.test:8080',
          enabled: true,
          image_concurrency_limit: 10000,
          notes: '',
        },
      ],
    })

    // 删除代理组：409 reference_conflict / 404 not_found / 503 引用检查失败 / 200 成功
    deleteGroupMode = 'ref_conflict'
    await expect(
      ds.deleteProxyGroup!('grp/slash', { expectedGeneration: 1 }),
    ).rejects.toMatchObject({
      kind: 'conflict',
      status: 409,
      code: 'reference_conflict',
      outcomeUnknown: false,
    })

    deleteGroupMode = 'not_found'
    await expect(
      ds.deleteProxyGroup!('grp/slash', { expectedGeneration: 1 }),
    ).rejects.toMatchObject({
      status: 404,
      code: 'not_found',
      outcomeUnknown: false,
    })

    deleteGroupMode = 'check_failed'
    await expect(
      ds.deleteProxyGroup!('grp/slash', { expectedGeneration: 1 }),
    ).rejects.toMatchObject({
      kind: 'unavailable',
      status: 503,
      code: 'accounts_read_failed',
      outcomeUnknown: false,
    })

    deleteGroupMode = 'ok'
    const delGroupRes = await ds.deleteProxyGroup!('grp/slash', {
      expectedGeneration: 1,
      idempotencyKey: 'idem-del-grp',
    })
    expect(delGroupRes.deleted).toBe('grp/slash')
    expect(calls[calls.length - 1]).toEqual({
      method: 'DELETE',
      url: '/api/proxy/groups/grp%2Fslash',
      csrf: 'test-csrf-token',
      body: {
        expected_generation: 1,
        idempotency_key: 'idem-del-grp',
      },
    })

    // 保存与删除命名代理配置
    const savedProfile = await ds.saveProxyProfile!({
      name: '命名出口',
      proxy: 'http://[REDACTED]@p.example.test:8080',
      enabled: true,
      createOnly: true,
      expectedGeneration: 2,
    })
    expect(savedProfile.profile?.id).toBe('prof-new')

    const delProfileRes = await ds.deleteProxyProfile!('prof-1', {
      expectedGeneration: 3,
    })
    expect(delProfileRes.deleted).toBe('prof-1')
  })

  it('getProxySettings 严格白名单剔除所有 F5 非代理与凭据字段，updateProxySettings 仅发送显式变更字段', async () => {
    const postBodies: unknown[] = []
    const runtime = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      if (url === '/api/settings' && method === 'GET') {
        return jsonResponse({
          generation: 5,
          config: {
            proxy: 'group:office',
            fallback_proxy: '',
            has_proxy: true,
            has_fallback_proxy: false,
            basic: {
              base_url: 'https://internal.secret.example',
              proxy: 'http://[REDACTED]@basic.example.test:8080',
            },
            proxy_runtime: {
              enabled: true,
              egress_mode: 'single_proxy',
              has_proxy: true,
              proxy_url: 'http://[REDACTED]@rt.example.test:8080',
              has_resource_proxy: false,
              resource_proxy_url: '',
              skip_ssl_verify: false,
              reset_session_status_codes: [403],
              clearance: {
                enabled: true,
                mode: 'manual',
                has_cf_clearance: true,
                has_cf_cookies: false,
                cf_clearance: 'SECRET_CF_CLEARANCE_MUST_DROP',
                cf_cookies: 'SECRET_CF_COOKIES_MUST_DROP',
                flaresolverr_url: 'http://internal-flaresolverr:8191',
                user_agent: 'CustomSecretUA/1.0',
                refresh_interval: 300,
                timeout_sec: 45,
                warm_up_on_start: true,
              },
            },
            // F5 非代理字段必须被彻底剔除
            admin_password_hash: 'pbkdf2$secret-hash',
            image_storage: {
              nodes: [{ id: 'wd1', password: 'webdav-secret-password' }],
            },
            ip_access: { allow: ['10.0.0.0/8'], deny: [] },
            trusted_proxies: ['127.0.0.1'],
            chatgpt: { image_model_name: 'gpt-image-2.6' },
          },
        })
      }
      if (url === '/api/settings' && method === 'POST') {
        postBodies.push(JSON.parse(String(init?.body)))
        return jsonResponse({
          generation: 6,
          previous_generation: 5,
          apply_mode: 'hot',
          idempotent: false,
          degraded: false,
          config: {
            proxy: 'group:office',
            fallback_proxy: 'direct',
            has_proxy: true,
            has_fallback_proxy: true,
            image_storage: { secret: 'must-not-appear' },
          },
        })
      }
      throw new Error(`unexpected ${method} ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const settings = await ds.getProxySettings!()
    expect(settings).toEqual({
      proxy: 'group:office',
      fallbackProxy: '',
      hasProxy: true,
      hasFallbackProxy: false,
      legacyBasicProxy: 'http://[REDACTED]@basic.example.test:8080',
      proxyRuntime: {
        enabled: true,
        egressMode: 'single_proxy',
        hasProxy: true,
        proxyUrl: 'http://[REDACTED]@rt.example.test:8080',
        hasResourceProxy: false,
        resourceProxyUrl: '',
        skipSslVerify: false,
        resetSessionStatusCodes: [403],
        clearance: {
          enabled: true,
          mode: 'manual',
          hasCfClearance: true,
          hasCfCookies: false,
          refreshInterval: 300,
          timeoutSec: 45,
          warmUpOnStart: true,
        },
      },
      generation: 5,
    })

    const serializedSettings = JSON.stringify(settings)
    for (const forbidden of [
      'admin_password_hash',
      'pbkdf2$secret-hash',
      'webdav-secret-password',
      'image_storage',
      'ip_access',
      'trusted_proxies',
      'chatgpt',
      'internal.secret.example',
      'SECRET_CF_CLEARANCE_MUST_DROP',
      'SECRET_CF_COOKIES_MUST_DROP',
      'internal-flaresolverr',
      'CustomSecretUA',
    ]) {
      expect(serializedSettings).not.toContain(forbidden)
    }

    // 空改动与包含 [REDACTED]@ 遮罩占位符的局部修改均在数据源边界本地拦截（0 出站）
    await expect(
      ds.updateProxySettings!({ expectedGeneration: 5 }),
    ).rejects.toMatchObject({ kind: 'validation', code: 'validation_error' })
    await expect(
      ds.updateProxySettings!({
        proxy: 'http://[REDACTED]@127.0.0.1:8080',
        expectedGeneration: 5,
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'masked_value_requires_full_replacement',
      message: '已遮罩的代理地址不支持局部修改，请保留原值或输入完整新地址',
      outcomeUnknown: false,
    })
    await expect(
      ds.updateProxySettings!({
        fallbackProxy: 'socks5://[REDACTED]@10.0.0.9:1080',
        expectedGeneration: 5,
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'masked_value_requires_full_replacement',
      message: '已遮罩的代理地址不支持局部修改，请保留原值或输入完整新地址',
      outcomeUnknown: false,
    })
    expect(postBodies).toHaveLength(0)

    // 仅更新备用出口：patch 绝不能包含 proxy，防止覆盖未改默认出口
    const updated = await ds.updateProxySettings!({
      fallbackProxy: 'direct',
      expectedGeneration: 5,
      idempotencyKey: 'idem-set-1',
    })
    expect(postBodies).toEqual([
      {
        patch: { fallback_proxy: 'direct' },
        expected_generation: 5,
        idempotency_key: 'idem-set-1',
      },
    ])
    expect(updated.proxy).toBe('group:office')
    expect(updated.fallbackProxy).toBe('direct')
    expect(updated.generation).toBe(6)
    expect(updated.previousGeneration).toBe(5)
    expect(updated.applyMode).toBe('hot')
    expect(JSON.stringify(updated)).not.toContain('must-not-appear')
  })

  it('getProxyAggregate & getProxyRuntime 白名单投影运行态、脱敏节点错误并归零 Go 零值时间戳', async () => {
    const runtime = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      if (url === '/api/proxy') {
        return jsonResponse({
          default_ref: 'group:office',
          fallback_ref: '',
          groups: [
            {
              id: 'office',
              name: '办公出口组',
              enabled: true,
              strategy: 'round_robin',
              rotation_interval_minutes: 0,
              nodes: [
                {
                  id: 'n1',
                  name: '节点 1',
                  enabled: true,
                  has_url: true,
                  masked_url: 'http://[REDACTED]@p1.example.test:8080',
                  image_concurrency_limit: 30,
                  last_latency_ms: 95,
                  fail_count: 1,
                  last_error:
                    'dial http://u:LeakPwd99@p1.example.test:8080 timeout',
                  last_checked_at: '2026-12-29T08:00:00Z',
                  last_error_at: '0001-01-01T00:00:00Z',
                  cooldown_until: '0001-01-01T00:00:00Z',
                },
              ],
            },
          ],
          named_profiles: [],
          account_groups: [
            {
              id: 'ag-1',
              enabled: true,
              has_proxy: true,
              masked_proxy: 'group:office',
              proxy_group_id: 'office',
            },
          ],
          runtime: {
            enabled: false,
            egress_mode: 'direct',
            has_proxy: false,
            masked_proxy_url: '',
            has_resource_proxy: false,
            masked_resource_proxy_url: '',
            skip_ssl_verify: false,
            reset_session_status_codes: [403],
            clearance: {
              enabled: false,
              mode: 'none',
              has_cf_clearance: false,
              has_cf_cookies: false,
              has_flaresolverr_url: false,
              has_user_agent: false,
              refresh_interval: 0,
              timeout_sec: 30,
            },
          },
        })
      }
      if (url === '/api/proxy/runtime') {
        return jsonResponse({
          runtime: {
            enabled: true,
            egress_mode: 'single_proxy',
            has_proxy: true,
            masked_proxy_url: 'http://[REDACTED]@rt.example.test:8080',
            has_resource_proxy: false,
            masked_resource_proxy_url: '',
            skip_ssl_verify: false,
            reset_session_status_codes: [403],
            clearance: {
              enabled: false,
              mode: 'none',
              has_cf_clearance: false,
              has_cf_cookies: false,
              has_flaresolverr_url: false,
              has_user_agent: false,
              refresh_interval: 0,
              timeout_sec: 30,
            },
          },
          status: {
            enabled: true,
            egress_mode: 'single_proxy',
            egress_key: 'group:office',
            egress_label: '办公出口组',
            proxy_source: 'default',
            has_proxy: true,
            image_concurrency_limit: 30,
            skip_ssl_verify: false,
            clearance_enabled: false,
            clearance_mode: 'none',
            has_clearance_bundle: false,
            cached_clearance_hosts: ['chatgpt.com'],
          },
        })
      }
      throw new Error(`unexpected ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const agg = await ds.getProxyAggregate!()
    expect(agg.defaultRef).toBe('group:office')
    expect(agg.hasDefaultProxy).toBe(true)
    expect(agg.hasFallbackProxy).toBe(false)
    const node = agg.groups[0]!.nodes[0]!
    expect(node.lastError).not.toContain('LeakPwd99')
    expect(node.lastError).toContain('http://[REDACTED]@p1.example.test:8080')
    expect(node.lastCheckedAt).toBe('2026-12-29T08:00:00.000Z')
    expect(node.lastErrorAt).toBeNull()
    expect(node.cooldownUntil).toBeNull()

    const rt = await ds.getProxyRuntime!()
    expect(rt.status.egressKey).toBe('group:office')
    expect(rt.status.cachedClearanceHosts).toEqual(['chatgpt.com'])
  })

  it('mockConsoleServices 仅提供 F3 只读样本，绝不虚构任何密钥或代理写入成功方法', async () => {
    const bundle = createDemoServices(createQueryClient(), {
      initialAuthenticated: true,
      normalDelayMs: 0,
    })

    expect(bundle.dataSource.mode).toBe('real')
    const keys = await bundle.dataSource.listApiKeys!()
    expect(keys.items.length).toBeGreaterThanOrEqual(3)
    expect(keys.items.some((k) => k.allowedChannels === null)).toBe(true)
    expect(
      keys.items.some(
        (k) => Array.isArray(k.allowedChannels) && k.allowedChannels.length === 0,
      ),
    ).toBe(true)

    const groups = await bundle.dataSource.listProxyGroups!()
    expect(groups.groups.length).toBeGreaterThan(0)
    const profiles = await bundle.dataSource.listProxyProfiles!()
    expect(profiles.profiles.length).toBeGreaterThan(0)
    const agg = await bundle.dataSource.getProxyAggregate!()
    expect(agg.hasDefaultProxy).toBe(true)
    const rt = await bundle.dataSource.getProxyRuntime!()
    expect(rt.status.proxySource).toBeTruthy()
    const settings = await bundle.dataSource.getProxySettings!()
    expect(settings.proxy).toBe('group:demo-egress-main')

    // 严禁在测试夹具中虚构 F3 写成功
    expect(bundle.dataSource.createApiKey).toBeUndefined()
    expect(bundle.dataSource.updateApiKey).toBeUndefined()
    expect(bundle.dataSource.rotateApiKey).toBeUndefined()
    expect(bundle.dataSource.deleteApiKey).toBeUndefined()
    expect(bundle.dataSource.saveProxyGroup).toBeUndefined()
    expect(bundle.dataSource.deleteProxyGroup).toBeUndefined()
    expect(bundle.dataSource.saveProxyProfile).toBeUndefined()
    expect(bundle.dataSource.deleteProxyProfile).toBeUndefined()
    expect(bundle.dataSource.updateProxySettings).toBeUndefined()
  })
})

describe('F4 数据源契约与安全守卫（日志、图片任务、图库、存储运维、实时目录、诊断与待核验）', () => {
  it('listSystemLogs / deleteSystemLogs / listRuntimeLogs：省略 type=all、区分真实 ID 与缺 ID、脱敏导出体且不虚构 generation', async () => {
    const requests: Array<{ method: string; url: string; body?: unknown }> = []
    const runtime = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      const body =
        typeof init?.body === 'string' && init.body.length > 0
          ? JSON.parse(init.body)
          : undefined
      requests.push({ method, url, body })

      if (url.startsWith('/api/logs?') && method === 'GET') {
        return jsonResponse({
          items: [
            {
              id: 'srv-log-01',
              time: '2026-12-30T10:00:00+08:00',
              type: 'call',
              channel: 'chatgpt',
              summary: '文生图完成 Bearer secret-leak-001',
              detail: {
                endpoint: '/v1/images/generations',
                model: 'gpt-image-2.6',
                status: 'success',
                status_code: 200,
                duration_ms: 3410,
                task_id: 'task-real-001',
                channel: 'chatgpt',
                channel_id: 'vivify',
                caller_kind: 'api_key',
                api_key_id: 'key-a',
                key_id: 'key-b',
                access_token: 'SECRET_TOKEN_MUST_STRIP',
                resolution_token: 'SECRET_RES_TOKEN_MUST_STRIP',
              },
            },
            {
              // 无服务端真实 id 的记录：不可删除
              time: '2026-12-30T09:59:00+08:00',
              type: 'account',
              summary: '无 ID 历史日志',
              detail: { status: 'failed' },
            },
          ],
          total: 2,
          limit: 20,
          offset: 0,
          has_more: false,
          facets_scope: 'sql',
          stats_scope: 'sql',
          total_scope: 'sql',
          facets: {
            statuses: { success: 1, failed: 1 },
            endpoints: { '/v1/images/generations': 1 },
            models: { 'gpt-image-2.6': 1 },
            accounts: { 'acc-1': 1 },
          },
          stats: { total: 2, success: 1, failed: 1, limited: 0, image: 1 },
        })
      }

      if (url === '/api/logs/delete' && method === 'POST') {
        return jsonResponse({
          removed: 1,
          generation: 3,
          current_generation: 3,
          previous_generation: 2,
          idempotent: false,
          degraded: false,
          snapshot_id: 'snap-1',
        })
      }

      if (url.startsWith('/api/runtime-logs') && method === 'GET') {
        return jsonResponse({
          items: [
            {
              id: 'rt-1',
              time: '2026-12-30T10:01:00+08:00',
              level: 'warning',
              source: 'memory',
              message: 'upstream failed with Bearer rt-secret-xyz',
            },
          ],
          total: 1,
          limit: 500,
          offset: 0,
          sources: { memory: true, files: [] },
        })
      }

      throw new Error(`unexpected ${method} ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const logs = await ds.listSystemLogs!({
      type: 'all',
      channel: 'chatgpt',
      status: 'success',
      limit: 20,
      offset: 0,
    })

    // type=all 必须从查询串省略
    expect(requests[0]?.url).not.toContain('type=')
    expect(requests[0]?.url).toContain('channel=chatgpt')
    expect(logs.items).toHaveLength(2)
    expect(logs.items[0]?.id).toBe('srv-log-01')
    expect(logs.items[0]?.hasServerId).toBe(true)
    expect(logs.items[1]?.id).toBeNull()
    expect(logs.items[1]?.hasServerId).toBe(false)
    expect(logs.items[1]?.rowKey).toBe('row-1')

    // 冲突证据字段保持独立未合并，敏感字段全部剥离
    expect(logs.items[0]?.detail.channel).toBe('chatgpt')
    expect(logs.items[0]?.detail.channelId).toBe('vivify')
    expect(logs.items[0]?.detail.apiKeyId).toBe('key-a')
    expect(logs.items[0]?.detail.keyId).toBe('key-b')
    const serialized = JSON.stringify(logs)
    expect(serialized).not.toContain('SECRET_TOKEN_MUST_STRIP')
    expect(serialized).not.toContain('SECRET_RES_TOKEN_MUST_STRIP')
    expect(serialized).not.toContain('secret-leak-001')

    // 空 ID 数组本地阻断（零请求）
    await expect(ds.deleteSystemLogs!({ ids: [] })).rejects.toMatchObject({
      kind: 'validation',
      code: 'empty_log_ids',
    })
    expect(requests.filter((r) => r.url === '/api/logs/delete')).toHaveLength(0)

    // 删除不传 expectedGeneration 时绝不虚构字段
    const delRes = await ds.deleteSystemLogs!({ ids: ['srv-log-01', 'srv-log-01'] })
    expect(delRes.removed).toBe(1)
    expect(delRes.snapshotId).toBe('snap-1')
    const delReq = requests.find((r) => r.url === '/api/logs/delete')
    expect(delReq?.body).toEqual({ ids: ['srv-log-01'] })

    const rt = await ds.listRuntimeLogs!({ level: 'warning', limit: 500 })
    expect(rt.memoryCapacity).toBe(1000)
    expect(rt.sources).toEqual({ memory: true, files: [] })
    expect(rt.items[0]?.message).not.toContain('rt-secret-xyz')
  })

  it('listImageTasks / getImageTaskDetail：拦截非法 taskId、剥离 resolution_token、保留零基稀疏 imageIndex 并拒显错配任务', async () => {
    let detailMismatch = false
    let listMode: 'exact' | 'duplicate' | 'case_mismatch' | 'empty' = 'exact'
    const fetchCalls: string[] = []
    const makeTaskSummary = (taskId: string) => ({
      task_id: taskId,
      created_at: 1798521000,
      updated_at: 1798521010,
      operation: 'generate',
      channel_id: 'chatgpt',
      line_id: 'codex',
      model: 'gpt-image-2.6',
      caller_kind: 'api_key',
      caller_label: 'key-prod',
      status: 'pending_verification',
      requested_count: 1,
      succeeded_count: 0,
      elapsed_ms: 4200,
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
      recovery_state: 'manual_required',
    })
    const runtime = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      fetchCalls.push(url)
      if (url.startsWith('/api/image-tasks?')) {
        const items =
          listMode === 'duplicate'
            ? [makeTaskSummary('Task.Case-01'), makeTaskSummary('Task.Case-01')]
            : listMode === 'case_mismatch'
              ? [makeTaskSummary('task.case-01')]
              : listMode === 'empty'
                ? []
                : [makeTaskSummary('Task.Case-01')]
        return jsonResponse({
          items,
          total: items.length,
          page: 1,
          page_size: 20,
          as_of: '2026-12-30T10:00:00Z',
        })
      }
      if (url === '/api/image-tasks/Task.Case-01') {
        return jsonResponse({
          item: {
            task_id: detailMismatch ? 'WRONG-TASK-999' : 'Task.Case-01',
            created_at: 1798521000,
            updated_at: 1798521010,
            operation: 'generate',
            channel_id: 'chatgpt',
            line_id: 'codex',
            model: 'gpt-image-2.6',
            caller_kind: 'api_key',
            caller_label: 'key-prod',
            status: 'pending_verification',
            requested_count: 2,
            succeeded_count: 2,
            elapsed_ms: 4200,
            generation_state: 'succeeded',
            settlement_state: 'settled',
            storage_summary: {
              total: 2,
              local_available: 1,
              staging_available: 0,
              webdav_available: 2,
              pending_sync: 0,
              sync_failed: 0,
              expired: 0,
              unavailable: 0,
            },
            recovery_state: 'none',
            resolution_token: 'SENSITIVE_DETAIL_TOKEN_MUST_BE_STRIPPED',
          },
          artifacts: [
            {
              image_index: 3,
              rel: '2026-12-30/img-3.png',
              url: '/images/2026-12-30/img-3.png',
              thumbnail_url: '/image-thumbnails/2026-12-30/img-3.png',
              local_available: false,
              staging_available: false,
              webdav_available: true,
              local_expired: true,
              remote_expired: false,
              readable: true,
              status_code: 'remote_only',
              webdav_node_id: 'wd-1',
            },
            {
              image_index: 0,
              rel: '2026-12-30/img-0.png',
              url: '/images/2026-12-30/img-0.png',
              thumbnail_url: '/image-thumbnails/2026-12-30/img-0.png',
              local_available: true,
              staging_available: false,
              webdav_available: true,
              local_expired: false,
              remote_expired: false,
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
            can_auto_recover: false,
            external_attempts: 0,
            max_external_attempts: 0,
            local_attempts: 0,
            next_attempt_at: 0,
            deadline_at: 0,
          },
          related_logs: {
            items: [],
            truncated: true,
          },
          as_of: '2026-12-30T10:00:05Z',
        })
      }
      throw new Error(`unexpected ${url}`)
    })

    const ds = createRealDataSource(runtime)

    // 非法 taskId 本地阻断零请求
    for (const badId of ['.', '..', 'a..b', 'bad/id', 'bad id']) {
      await expect(
        ds.listImageTasks!({ taskId: badId }),
      ).rejects.toMatchObject({ kind: 'validation', code: 'invalid_task_id' })
      await expect(ds.getImageTaskDetail!(badId)).rejects.toMatchObject({
        kind: 'validation',
        code: 'invalid_task_id',
      })
    }
    expect(fetchCalls).toHaveLength(0)

    const list = await ds.listImageTasks!({ taskId: 'Task.Case-01', pageSize: 20 })
    expect(list.items).toHaveLength(1)

    // 精确 taskId 返回 0 条（未命中）放行空列表
    listMode = 'empty'
    const emptyList = await ds.listImageTasks!({
      taskId: 'Task.Case-01',
      pageSize: 20,
    })
    expect(emptyList.items).toEqual([])

    // 精确 taskId 返回重复目标（2 条相同 taskId）或大小写错配必须直接拒显
    listMode = 'duplicate'
    await expect(
      ds.listImageTasks!({ taskId: 'Task.Case-01', pageSize: 20 }),
    ).rejects.toMatchObject({ kind: 'server_error', code: 'task_id_mismatch' })

    listMode = 'case_mismatch'
    await expect(
      ds.listImageTasks!({ taskId: 'Task.Case-01', pageSize: 20 }),
    ).rejects.toMatchObject({ kind: 'server_error', code: 'task_id_mismatch' })
    listMode = 'exact'

    // 详情剥离 resolution_token，保留真实稀疏乱序 imageIndex（3、0）
    const detail = await ds.getImageTaskDetail!('Task.Case-01')
    expect(detail.item.taskId).toBe('Task.Case-01')
    expect('resolutionToken' in detail.item).toBe(false)
    expect('resolution_token' in detail.item).toBe(false)
    expect(JSON.stringify(detail)).not.toContain('SENSITIVE_DETAIL_TOKEN')
    expect(detail.artifacts.map((a) => a.imageIndex)).toEqual([3, 0])
    expect(detail.relatedLogs.truncated).toBe(true)

    // 响应 task_id 与请求目标不一致必须拒显
    detailMismatch = true
    await expect(ds.getImageTaskDetail!('Task.Case-01')).rejects.toMatchObject({
      kind: 'server_error',
      code: 'task_id_mismatch',
    })
  })

  it('图库与存储运维：强制正 limit、独立只读节点白名单切片、不相交重试守卫、120s 核验/清理与缺失远端保持 null', async () => {
    const calls: Array<{ method: string; url: string; body?: unknown }> = []
    const runtime = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      const body =
        typeof init?.body === 'string' && init.body.length > 0
          ? JSON.parse(init.body)
          : undefined
      calls.push({ method, url, body })

      if (url.startsWith('/api/images?') && method === 'GET') {
        return jsonResponse({
          items: [
            {
              rel: '2026-12-30/a.png',
              path: '2026-12-30/a.png',
              name: 'a.png',
              filename: 'a.png',
              type: 'image',
              storage: 'local+webdav',
              created_at: '2026-12-30T10:00:00Z',
              date: '2026-12-30',
              mtime: 1798521600,
              size: 1234,
              local: true,
              webdav: false,
              staging_available: false,
              expired: false,
              local_expired: false,
              remote_expired: false,
              tags: null,
              last_sync_error: 'PUT https://admin:secretPass@dav.internal/img 500',
            },
          ],
          groups: [],
          total: 1,
          total_size: 1234,
          counts: { all: 1, image: 1, video: 0, music: 0 },
          media_type: 'all',
          limit: 24,
          offset: 0,
          has_more: false,
          page: 1,
          page_size: 24,
          page_count: 1,
          retention_days: 15,
        })
      }
      if (url === '/api/images/tags' && method === 'GET') {
        return jsonResponse({ tags: ['海报', '审核'] })
      }
      if (url === '/api/images/tags' && method === 'POST') {
        return jsonResponse({
          ok: true,
          tags: [],
          generation: 2,
          current_generation: 2,
          previous_generation: 1,
          idempotent: false,
          degraded: false,
        })
      }
      if (url === '/api/images/tags/%E6%B5%B7%E6%8A%A5' && method === 'DELETE') {
        return jsonResponse({
          ok: true,
          removed_from: 3,
          generation: 3,
          current_generation: 3,
          previous_generation: 2,
          idempotent: false,
          degraded: false,
        })
      }
      if (url === '/api/images/storage' && method === 'GET') {
        return jsonResponse({
          disk_total_mb: 10000,
          disk_used_mb: 4000,
          disk_free_mb: 6000,
          image_count: 12,
          image_size_mb: 8,
          image_size_bytes: 8_388_608,
          catalog_count: 25,
        })
      }
      if (url === '/api/settings' && method === 'GET') {
        return jsonResponse({
          generation: 9,
          config: {
            proxy: 'group:office',
            admin_password_hash: 'secret-hash',
            image_storage: {
              default_node_id: 'wd-main',
              nodes: [
                {
                  id: 'wd-main',
                  name: '主节点',
                  enabled: true,
                  url: 'https://dav.secret.internal',
                  username: 'root',
                  password: 'WEBDAV_PASSWORD_MUST_NOT_LEAK',
                },
                {
                  id: 'wd-off',
                  name: '冷备节点',
                  enabled: false,
                  password: 'ANOTHER_SECRET_PASSWORD',
                },
              ],
            },
          },
        })
      }
      if (url.startsWith('/api/images/sync/status') && method === 'GET') {
        return jsonResponse({
          paused: false,
          total: 5,
          pending: 1,
          running: 0,
          cleanup_staging: 0,
          succeeded: 3,
          failed: 1,
          paused_node_disabled: 0,
          active_batch_id: 'batch-1',
          batch_total: 2,
          batch_succeeded: 1,
          batch_failed: 0,
          batch_pending: 1,
          recent_errors: [
            {
              job_id: 'job-1',
              rel: '2026-12-30/a.png',
              node_id: 'wd-main',
              source_kind: 'local',
              batch_id: 'batch-1',
              status: 'failed',
              attempts: 3,
              max_attempts: 5,
              last_error: 'https://u:p@dav.internal/fail',
              updated_at: 1798521600,
            },
          ],
        })
      }
      if (url === '/api/images/sync/history' && method === 'POST') {
        return jsonResponse({
          ok: true,
          batch_id: 'batch-2',
          node_id: 'wd-main',
          scanned: 10,
          enqueued: 4,
          skipped_already_synced: 2,
          skipped_already_queued: 1,
          skipped_no_local: 1,
          skipped_unowned: 1,
          skipped_expired: 1,
          skipped_other_node: 0,
        })
      }
      if (url === '/api/images/sync/retry' && method === 'POST') {
        return jsonResponse({ ok: true, retried: 2 })
      }
      if (url === '/api/images/reconcile' && method === 'POST') {
        // 仅返回本地字段，故意省略 staging_* 与 remote_* 以验证保持 null 而非 0
        return jsonResponse({ ok: true, available: 8, missing: 1 })
      }
      if (url === '/api/images/retention/run' && method === 'POST') {
        return jsonResponse({
          ok: true,
          report: {
            run_at: '2026-12-30T10:15:00Z',
            local: {
              scanned: 10,
              removed: 2,
              protected_unsynced: 3,
              skipped_no_timestamp: 0,
              errors: 0,
              freed_bytes: 2048,
            },
            remote: {
              enabled: true,
              scanned: 5,
              candidates: 1,
              removed: 1,
              skipped_disabled: 0,
              skipped_no_verified_at: 0,
              protected_unowned: 0,
              protected_in_flight: 0,
              protected_mismatch: 0,
              errors: 0,
              freed_bytes: 1024,
            },
            thumbnails: {
              scanned: 10,
              removed: 2,
              errors: 0,
              freed_bytes: 512,
            },
          },
        })
      }
      throw new Error(`unexpected ${method} ${url}`)
    })

    const ds = createRealDataSource(runtime)

    // 禁止 limit=0 或负数全量拉取（零请求）
    await expect(ds.listGalleryImages!({ limit: 0 })).rejects.toMatchObject({
      kind: 'validation',
      code: 'invalid_limit',
    })
    await expect(ds.listGalleryImages!({ limit: -1 })).rejects.toMatchObject({
      kind: 'validation',
      code: 'invalid_limit',
    })
    expect(calls).toHaveLength(0)

    const gallery = await ds.listGalleryImages!({ limit: 24, offset: 0 })
    expect(gallery.items[0]?.tags).toEqual([])
    expect(gallery.items[0]?.lastSyncError).not.toContain('secretPass')
    expect(gallery.items[0]?.lastSyncError).not.toContain('dav.internal')

    expect((await ds.listGalleryTags!()).tags).toEqual(['海报', '审核'])
    const clearedTags = await ds.updateGalleryImageTags!({
      path: '2026-12-30/a.png',
      tags: [],
    })
    expect(clearedTags.tags).toEqual([])

    const delGlobalTag = await ds.deleteGalleryGlobalTag!({ tag: '海报' })
    expect(delGlobalTag.removedFrom).toBe(3)

    const summary = await ds.getImageStorageSummary!()
    expect(summary.imageCount).toBe(12)
    expect(summary.catalogCount).toBe(25)

    // 独立节点切片严格脱敏且不影响代理切片隔离
    const nodesSnap = await ds.getImageStorageNodes!()
    expect(nodesSnap).toEqual({
      defaultNodeId: 'wd-main',
      nodes: [
        { id: 'wd-main', name: '主节点', enabled: true },
        { id: 'wd-off', name: '冷备节点', enabled: false },
      ],
      generation: 9,
    })
    const serializedNodes = JSON.stringify(nodesSnap)
    expect(serializedNodes).not.toContain('WEBDAV_PASSWORD_MUST_NOT_LEAK')
    expect(serializedNodes).not.toContain('dav.secret.internal')
    expect(serializedNodes).not.toContain('admin_password_hash')
    expect(serializedNodes).not.toContain('group:office')

    const proxySnap = await ds.getProxySettings!()
    expect(JSON.stringify(proxySnap)).not.toContain('image_storage')
    expect(JSON.stringify(proxySnap)).not.toContain('WEBDAV_PASSWORD')

    const syncStatus = await ds.getStorageSyncStatus!({ batchId: 'batch-1' })
    expect(syncStatus.recentErrors[0]?.lastError).not.toContain('dav.internal')

    const historyRes = await ds.startStorageSyncHistory!({ nodeId: 'wd-main' })
    expect(historyRes.enqueued).toBe(4)
    expect(historyRes.skippedAlreadySynced).toBe(2)

    // retryStorageSync 强制不相交意图守卫：空数组必须本地报错零请求
    const retryCountBefore = calls.filter(
      (c) => c.url === '/api/images/sync/retry',
    ).length
    await expect(
      ds.retryStorageSync!({ mode: 'jobs', jobIds: ['  ', ''] }),
    ).rejects.toMatchObject({ kind: 'validation', code: 'empty_retry_target' })
    await expect(
      ds.retryStorageSync!({ mode: 'rels', rels: [] }),
    ).rejects.toMatchObject({ kind: 'validation', code: 'empty_retry_target' })
    await expect(
      ds.retryStorageSync!({
        mode: 'all',
        confirmAll: false as unknown as true,
      }),
    ).rejects.toMatchObject({ kind: 'validation', code: 'confirm_all_required' })
    expect(
      calls.filter((c) => c.url === '/api/images/sync/retry'),
    ).toHaveLength(retryCountBefore)

    // 三种合法重试负载验证
    await ds.retryStorageSync!({ mode: 'jobs', jobIds: ['job-1'] })
    await ds.retryStorageSync!({ mode: 'rels', rels: ['2026-12-30/a.png'] })
    await ds.retryStorageSync!({ mode: 'all', confirmAll: true })
    const retryBodies = calls
      .filter((c) => c.url === '/api/images/sync/retry')
      .map((c) => c.body)
    expect(retryBodies).toEqual([
      { job_ids: ['job-1'] },
      { rels: ['2026-12-30/a.png'] },
      {},
    ])

    // reconcile 缺失远端/暂存字段必须为 null，绝不伪造 0
    const reconcile = await ds.reconcileImageStorage!({ verifyRemote: false })
    expect(reconcile).toEqual({
      ok: true,
      available: 8,
      missing: 1,
      stagingAvailable: null,
      stagingMissing: null,
      remoteScanned: null,
      remoteVerified: null,
      remoteMissing: null,
      remoteMismatch: null,
      remoteSkippedDisabled: null,
      remoteErrors: null,
    })

    const retention = await ds.runImageRetention!()
    expect(retention.local.protectedUnsynced).toBe(3)
    expect(retention.remote.removed).toBe(1)
    expect(retention.thumbnails.removed).toBe(2)
  })

  it('实时模型目录、单图诊断（JSON 文生图 & 有序多图 FormData 编辑）与待核验精确匹配及裁决守卫', async () => {
    let pendingMode: 'exact' | 'mismatch' | 'duplicate' | 'case_mismatch' | 'empty' =
      'exact'
    const diagCaptures: Array<{
      isFormData: boolean
      contentType: string | null
      idempotencyHeader: string | null
      jsonBody?: unknown
      formEntries?: Array<[string, string]>
    }> = []
    const resolveCaptures: Array<{ url: string; body: unknown }> = []

    const runtime = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      const headers = new Headers(init?.headers)

      if (url === '/api/model-catalog' && method === 'GET') {
        return jsonResponse({
          object: 'model_catalog',
          openai_models_endpoint: '/v1/models',
          source: { image: 'runtime' },
          lines: [
            {
              channel_id: 'chatgpt',
              line_id: 'codex',
              enabled: true,
              wired: true,
              status: 'ready',
              configured_accounts: 2,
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
              configured_accounts: 1,
              available_accounts: 1,
              supports_image: true,
              supports_edit: false,
              models: ['vivify-wan-2.7-image'],
            },
          ],
          image_models: ['gpt-image-2.6', 'vivify-wan-2.7-image'],
          all_models: ['gpt-image-2.6', 'vivify-wan-2.7-image'],
        })
      }

      if (url === '/api/diagnostics/images' && method === 'POST') {
        if (init?.body instanceof FormData) {
          const entries: Array<[string, string]> = []
          init.body.forEach((value, key) => {
            entries.push([
              key,
              value instanceof File ? `FILE:${value.name}` : String(value),
            ])
          })
          diagCaptures.push({
            isFormData: true,
            contentType: headers.get('Content-Type'),
            idempotencyHeader: headers.get('Idempotency-Key'),
            formEntries: entries,
          })
          return jsonResponse({
            task_id: 'diag-edit-001',
            created: 1798521900,
            channel_id: 'chatgpt',
            line_id: 'codex',
            model: 'gpt-image-2.6',
            operation: 'edit',
            elapsed_ms: 8200,
            replayed: false,
            saved_rels: ['2026-12-30/edit-01.png'],
            proxy_source: 'group:office',
            caller_kind: 'admin_diagnostic',
            data: [{ url: '/images/2026-12-30/edit-01.png' }],
          })
        }

        diagCaptures.push({
          isFormData: false,
          contentType: headers.get('Content-Type'),
          idempotencyHeader: headers.get('Idempotency-Key'),
          jsonBody: JSON.parse(String(init?.body)),
        })
        return jsonResponse({
          task_id: 'diag-gen-001',
          created: 1798521800,
          channel_id: 'vivify',
          line_id: 'vivify',
          model: 'vivify-wan-2.7-image',
          operation: 'generate',
          elapsed_ms: 3100,
          replayed: false,
          saved_rels: ['2026-12-30/gen-01.png'],
          proxy_source: 'direct',
          caller_kind: 'admin_diagnostic',
          data: [{ b64_json: 'iVBORw0KGgo=' }],
        })
      }

      if (
        url.startsWith('/api/diagnostics/pending-verifications') &&
        method === 'GET'
      ) {
        const makePendingItem = (taskId: string, token: string) => ({
          task_id: taskId,
          source: 'dedup_fact',
          caller_kind: 'admin_diagnostic',
          caller_label: '管理员单图检测',
          operation: 'generate',
          channel_id: 'vivify',
          model: 'vivify-wan-2.7-image',
          requested_count: 1,
          outbound_count: 1,
          succeeded_count: 0,
          status: 'pending_verification',
          usage_recorded: false,
          created_at: 1798521700,
          updated_at: 1798521720,
          elapsed_ms: 15000,
          recovery_state: 'manual_required',
          resolution_token: token,
        })
        const items =
          pendingMode === 'mismatch'
            ? [makePendingItem('other-task-999', 'tok-live-memory-01')]
            : pendingMode === 'duplicate'
              ? [
                  makePendingItem('pending-task-01', 'tok-live-memory-01'),
                  makePendingItem('pending-task-01', 'tok-live-memory-02'),
                ]
              : pendingMode === 'case_mismatch'
                ? [makePendingItem('PENDING-TASK-01', 'tok-live-memory-01')]
                : pendingMode === 'empty'
                  ? []
                  : [makePendingItem('pending-task-01', 'tok-live-memory-01')]
        return jsonResponse({
          items,
          total: items.length,
          page: 1,
          page_size: 50,
          as_of: '2026-12-30T10:20:00Z',
        })
      }

      if (
        url === '/api/diagnostics/pending-verifications/pending-task-01/resolve' &&
        method === 'POST'
      ) {
        resolveCaptures.push({
          url,
          body: JSON.parse(String(init?.body)),
        })
        return jsonResponse({
          item: {
            task_id: 'pending-task-01',
            source: 'dedup_fact',
            caller_kind: 'admin_diagnostic',
            caller_label: '管理员单图检测',
            operation: 'generate',
            channel_id: 'vivify',
            model: 'vivify-wan-2.7-image',
            requested_count: 1,
            outbound_count: 1,
            succeeded_count: 0,
            status: 'failed',
            usage_recorded: false,
            created_at: 1798521700,
            updated_at: 1798521750,
            elapsed_ms: 15000,
            // 即使恶意/异常响应附带 resolution_token 也必须被解析层剥离
            resolution_token: 'SHOULD_NEVER_SURVIVE_RESOLVE',
          },
        })
      }

      throw new Error(`unexpected ${method} ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const catalog = await ds.getModelCatalog!()
    expect(catalog.lines).toHaveLength(2)
    expect(catalog.imageModels).toEqual([
      'gpt-image-2.6',
      'vivify-wan-2.7-image',
    ])

    const ref1 = new File([new Uint8Array([1, 2, 3, 4])], 'first-ref.png', {
      type: 'image/png',
    })
    const ref2 = new File([new Uint8Array([5, 6, 7, 8])], 'second-ref.webp', {
      type: 'image/webp',
    })
    const mask = new File([new Uint8Array([9, 10, 11, 12])], 'alpha-mask.png', {
      type: 'image/png',
    })

    // 前置阻断：未确认耗额、n!=1、非 chatgpt 编辑、文生图夹带文件均零请求
    await expect(
      ds.runDiagnosticImage!({
        channelId: 'chatgpt',
        model: 'gpt-image-2.6',
        operation: 'generate',
        prompt: 'test',
        n: 1,
        confirmQuotaConsumption: false as unknown as true,
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'quota_confirmation_required',
    })
    await expect(
      ds.runDiagnosticImage!({
        channelId: 'chatgpt',
        model: 'gpt-image-2.6',
        operation: 'generate',
        prompt: 'test',
        n: 2 as unknown as 1,
        confirmQuotaConsumption: true,
      }),
    ).rejects.toMatchObject({ kind: 'validation', code: 'invalid_request' })
    await expect(
      ds.runDiagnosticImage!({
        channelId: 'vivify',
        model: 'vivify-wan-2.7-image',
        operation: 'edit',
        prompt: 'edit vivify',
        n: 1,
        confirmQuotaConsumption: true,
        images: [ref1],
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'unsupported_operation',
    })
    await expect(
      ds.runDiagnosticImage!({
        channelId: 'chatgpt',
        model: 'gpt-image-2.6',
        operation: 'generate',
        prompt: 'gen with file',
        n: 1,
        confirmQuotaConsumption: true,
        images: [ref1],
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'unsupported_operation',
    })
    expect(diagCaptures).toHaveLength(0)

    // 合法文生图：仅发 JSON
    const genRes = await ds.runDiagnosticImage!({
      channelId: 'vivify',
      model: 'vivify-wan-2.7-image',
      operation: 'generate',
      prompt: 'a clean test prompt',
      n: 1,
      confirmQuotaConsumption: true,
      responseFormat: 'b64_json',
      idempotencyKey: 'diag-gen-idem-1',
    })
    expect(genRes.taskId).toBe('diag-gen-001')
    expect(genRes.images[0]?.rel).toBe('2026-12-30/gen-01.png')
    expect(diagCaptures[0]?.isFormData).toBe(false)
    expect(diagCaptures[0]?.contentType).toBe('application/json')
    expect(diagCaptures[0]?.idempotencyHeader).toBe('diag-gen-idem-1')

    // 合法 ChatGPT 编辑：FormData 零手动 Content-Type、按原序重复 append('image') 及可选 mask
    const editRes = await ds.runDiagnosticImage!({
      channelId: 'chatgpt',
      model: 'gpt-image-2.6',
      operation: 'edit',
      prompt: 'blend first and second with mask',
      n: 1,
      confirmQuotaConsumption: true,
      images: [ref1, ref2],
      mask,
      idempotencyKey: 'diag-edit-idem-2',
    })
    expect(editRes.taskId).toBe('diag-edit-001')
    expect(editRes.lineId).toBe('codex')
    expect(diagCaptures[1]?.isFormData).toBe(true)
    expect(diagCaptures[1]?.contentType).toBeNull()
    expect(diagCaptures[1]?.idempotencyHeader).toBe('diag-edit-idem-2')
    const imageOrder = (diagCaptures[1]?.formEntries ?? [])
      .filter(([k]) => k === 'image')
      .map(([, v]) => v)
    expect(imageOrder).toEqual(['FILE:first-ref.png', 'FILE:second-ref.webp'])
    expect(diagCaptures[1]?.formEntries).toContainEqual([
      'mask',
      'FILE:alpha-mask.png',
    ])

    // 待核验列表：非法 taskId 零请求；错配 taskId 拒显
    await expect(
      ds.listPendingVerifications!({ taskId: '../bad' }),
    ).rejects.toMatchObject({ kind: 'validation', code: 'invalid_task_id' })

    const pending = await ds.listPendingVerifications!({
      taskId: 'pending-task-01',
    })
    expect(pending.items[0]?.source).toBe('dedup_fact')
    expect(pending.items[0]?.resolutionToken).toBe('tok-live-memory-01')

    pendingMode = 'empty'
    expect(
      (await ds.listPendingVerifications!({ taskId: 'pending-task-01' })).items,
    ).toEqual([])

    pendingMode = 'mismatch'
    await expect(
      ds.listPendingVerifications!({ taskId: 'pending-task-01' }),
    ).rejects.toMatchObject({ kind: 'server_error', code: 'task_id_mismatch' })

    pendingMode = 'duplicate'
    await expect(
      ds.listPendingVerifications!({ taskId: 'pending-task-01' }),
    ).rejects.toMatchObject({ kind: 'server_error', code: 'task_id_mismatch' })

    pendingMode = 'case_mismatch'
    await expect(
      ds.listPendingVerifications!({ taskId: 'pending-task-01' }),
    ).rejects.toMatchObject({ kind: 'server_error', code: 'task_id_mismatch' })
    pendingMode = 'exact'

    // 裁决守卫：严禁 confirm_succeeded 与空令牌（零请求）
    await expect(
      ds.resolvePendingVerification!({
        taskId: 'pending-task-01',
        action: 'confirm_succeeded' as unknown as 'confirm_failed',
        resolutionToken: 'tok-live-memory-01',
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'unsupported_operation',
    })
    await expect(
      ds.resolvePendingVerification!({
        taskId: 'pending-task-01',
        action: 'confirm_failed',
        resolutionToken: '   ',
      }),
    ).rejects.toMatchObject({
      kind: 'conflict',
      code: 'stale_resolution_token',
    })
    expect(resolveCaptures).toHaveLength(0)

    const resolved = await ds.resolvePendingVerification!({
      taskId: 'pending-task-01',
      action: 'confirm_failed',
      resolutionToken: 'tok-live-memory-01',
      reason: '人工确认上游未受理',
    })
    expect(resolved.item.taskId).toBe('pending-task-01')
    expect('resolutionToken' in resolved.item).toBe(false)
    expect('resolution_token' in resolved.item).toBe(false)
    expect(JSON.stringify(resolved)).not.toContain('SHOULD_NEVER_SURVIVE_RESOLVE')
    expect(resolveCaptures[0]?.body).toEqual({
      action: 'confirm_failed',
      resolution_token: 'tok-live-memory-01',
      reason: '人工确认上游未受理',
    })
  })

  it('getModelCatalog：空号池返回 all_models: null / image_models: [] / line.models: null 时安全归一化为空数组', async () => {
    const runtime = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      if (url === '/api/model-catalog' && method === 'GET') {
        return jsonResponse({
          object: 'model_catalog',
          openai_models_endpoint: '/v1/models',
          source: { image: 'empty' },
          image_models: [],
          all_models: null,
          lines: [
            {
              channel_id: 'chatgpt',
              line_id: 'web',
              enabled: true,
              wired: true,
              status: 'unconfigured',
              configured_accounts: 0,
              available_accounts: 0,
              supports_image: true,
              supports_edit: true,
              models: null,
            },
            {
              channel_id: 'vivify',
              line_id: 'vivify',
              enabled: true,
              wired: true,
              status: 'unconfigured',
              configured_accounts: 0,
              available_accounts: 0,
              supports_image: true,
              supports_edit: false,
              models: ['vivify-wan-2.7-image'],
            },
          ],
        })
      }
      throw new Error(`unexpected ${method} ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const catalog = await ds.getModelCatalog!()
    expect(catalog.source.image).toBe('empty')
    expect(catalog.imageModels).toEqual([])
    expect(catalog.allModels).toEqual([])
    expect(catalog.lines).toHaveLength(2)
    expect(catalog.lines[0]?.models).toEqual([])
    expect(catalog.lines[1]?.models).toEqual(['vivify-wan-2.7-image'])
  })

  it('runDiagnosticImage：数据源闭包级单飞锁拦截并发双调只出站 1 次，结束后释放锁', async () => {
    let outboundCount = 0
    let releaseFirst!: () => void
    let failNext = false
    const firstGate = new Promise<void>((resolve) => {
      releaseFirst = resolve
    })

    const runtime = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      if (url === '/api/diagnostics/images' && method === 'POST') {
        outboundCount += 1
        const seq = outboundCount
        if (seq === 1) {
          await firstGate
        }
        if (failNext) {
          return jsonResponse(
            {
              detail: {
                code: 'upstream_error',
                type: 'server_error',
                elapsed_ms: 120,
              },
            },
            500,
          )
        }
        return jsonResponse({
          task_id: `diag-sf-00${seq}`,
          created: 1798522000 + seq,
          channel_id: 'vivify',
          line_id: 'vivify',
          model: 'vivify-wan-2.7-image',
          operation: 'generate',
          elapsed_ms: 210,
          replayed: false,
          saved_rels: [`2026-12-30/sf-0${seq}.png`],
          proxy_source: 'direct',
          caller_kind: 'admin_diagnostic',
          data: [{ b64_json: 'iVBORw0KGgo=' }],
        })
      }
      throw new Error(`unexpected ${method} ${url}`)
    })

    const ds = createRealDataSource(runtime)
    const input = {
      channelId: 'vivify' as const,
      model: 'vivify-wan-2.7-image',
      operation: 'generate' as const,
      prompt: 'single flight lock test',
      n: 1 as const,
      confirmQuotaConsumption: true as const,
    }

    // 首次请求在途时，第二次并发调用必须零出站直接抛出 request_in_progress
    const firstPromise = ds.runDiagnosticImage!(input)
    await expect(ds.runDiagnosticImage!(input)).rejects.toMatchObject({
      kind: 'conflict',
      code: 'request_in_progress',
      outcomeUnknown: false,
    })
    expect(outboundCount).toBe(1)

    // 放行首次请求完成后，锁已释放，后续调用可正常出站
    releaseFirst()
    const firstRes = await firstPromise
    expect(firstRes.taskId).toBe('diag-sf-001')

    // 失败场景同样在 finally 释放锁
    failNext = true
    await expect(ds.runDiagnosticImage!(input)).rejects.toMatchObject({
      code: 'upstream_error',
    })
    expect(outboundCount).toBe(2)

    failNext = false
    const thirdRes = await ds.runDiagnosticImage!(input)
    expect(thirdRes.taskId).toBe('diag-sf-003')
    expect(outboundCount).toBe(3)
  })

  it('mockConsoleServices 提供 F4 只读样本与合成私图 Blob，并保持全部 F4 写操作为 undefined', async () => {
    const origCreateObjectURL = URL.createObjectURL
    const origRevokeObjectURL = URL.revokeObjectURL
    URL.createObjectURL = vi.fn(() => 'blob:http://localhost/demo-f4-png')
    URL.revokeObjectURL = vi.fn()

    try {
      const bundle = createDemoServices(createQueryClient(), {
        initialAuthenticated: true,
        normalDelayMs: 0,
      })

      expect((await bundle.dataSource.listSystemLogs!()).items.length).toBeGreaterThan(0)
      expect((await bundle.dataSource.listRuntimeLogs!()).memoryCapacity).toBe(1000)
      expect((await bundle.dataSource.listImageTasks!()).items.length).toBeGreaterThan(0)
      expect(
        (await bundle.dataSource.getImageTaskDetail!('demo-task-001')).item.taskId,
      ).toBe('demo-task-001')
      expect(
        (await bundle.dataSource.getImageTaskDetail!('demo-task-pending-002'))
          .item.taskId,
      ).toBe('demo-task-pending-002')
      await expect(
        bundle.dataSource.getImageTaskDetail!('nonexistent-demo-task'),
      ).rejects.toMatchObject({
        kind: 'validation',
        status: 404,
        code: 'task_not_found',
        message: '任务不存在或已被清理',
      })
      expect(
        (await bundle.dataSource.listGalleryImages!({ limit: 24 })).items.length,
      ).toBeGreaterThan(0)
      expect((await bundle.dataSource.listGalleryTags!()).tags.length).toBeGreaterThan(0)
      expect((await bundle.dataSource.getImageStorageSummary!()).imageCount).toBe(1)
      expect((await bundle.dataSource.getImageStorageNodes!()).nodes.length).toBe(2)
      expect((await bundle.dataSource.getStorageSyncStatus!()).paused).toBe(false)
      expect((await bundle.dataSource.getModelCatalog!()).lines).toHaveLength(4)
      expect(
        (await bundle.dataSource.listPendingVerifications!()).items.length,
      ).toBeGreaterThan(0)

      const mediaRes = await bundle.dataSource.fetchPrivateMediaBlob!(
        '/images/2026-12-29/demo-sample-01.png',
      )
      expect(mediaRes.contentType).toBe('image/png')
      expect(mediaRes.size).toBeGreaterThan(0)
      mediaRes.revoke()

      // 只读测试夹具严禁虚构 F4 写操作成功
      expect(bundle.dataSource.deleteSystemLogs).toBeUndefined()
      expect(bundle.dataSource.updateGalleryImageTags).toBeUndefined()
      expect(bundle.dataSource.deleteGalleryGlobalTag).toBeUndefined()
      expect(bundle.dataSource.startStorageSyncHistory).toBeUndefined()
      expect(bundle.dataSource.retryStorageSync).toBeUndefined()
      expect(bundle.dataSource.reconcileImageStorage).toBeUndefined()
      expect(bundle.dataSource.runImageRetention).toBeUndefined()
      expect(bundle.dataSource.runDiagnosticImage).toBeUndefined()
      expect(bundle.dataSource.resolvePendingVerification).toBeUndefined()

      // 实时监控夹具按 view=dashboard 区分新旧形态
      const legacyMonitor = await bundle.dataSource.getMonitorRealtime!({
        limit: 30,
      })
      expect(legacyMonitor.dashboard).toBeUndefined()
      const dashboardMonitor = await bundle.dataSource.getMonitorRealtime!({
        view: 'dashboard',
        rangeSeconds: 300,
      })
      expect(dashboardMonitor.dashboard?.rangeSeconds).toBe(300)
      expect(dashboardMonitor.dashboard?.lines).toHaveLength(4)
      expect(dashboardMonitor.dashboard?.series).toHaveLength(61)
      expect(typeof bundle.dataSource.getMonitorCallDetailWithMeta).toBe('function')
    } finally {
      URL.createObjectURL = origCreateObjectURL
      URL.revokeObjectURL = origRevokeObjectURL
    }
  })

  it('getMonitorRealtime 透传 view/range_seconds 并保持旧调用不附带新参数；新旧响应正确解析且畸形 dashboard 报错', async () => {
    const legacyWire = {
      updated_at: '2026-12-31T10:00:00Z',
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
        active: 0,
        completed: 1,
        total: 1,
        success: 1,
        failed: 0,
        rate_limited: 0,
        unknown: 0,
        success_rate: 100,
        avg_duration_ms: 1200,
        p95_duration_ms: 1200,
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
          call_id: 'call-1',
          trace_id: 'trace-1',
          request_id: 'req-1',
          endpoint: '/v1/images/generations',
          model: 'gpt-image-2.6',
          channel_id: 'chatgpt',
          line_id: 'web',
          status: 200,
          duration_ms: 1200,
          elapsed_ms: 1200,
        },
      ],
      slow: [],
      events: [],
      total: 1,
      limit: 30,
      offset: 0,
    }

    const dashboardWire = {
      epoch: 'ep-live-1',
      as_of: '2026-12-31T10:00:00Z',
      as_of_unix: 1798711200,
      range_seconds: 900,
      window_seconds: 60,
      coverage_seconds: 45,
      complete: false,
      clock_reset: false,
      totals: {
        starts: 42,
        rps: 0.7,
        active: 2,
        completed: 40,
        success: 38,
        failed: 1,
        rate_limited: 1,
        timeout: 1,
        unknown: 0,
        exceptions: 2,
        success_rate: 95,
        avg_duration_ms: 2100,
        p95_duration_ms: 5000,
        p95_approx: true,
        p95_lower_ms: 4700,
        p95_overflow: false,
        p95_degraded: false,
        duration_sample_count: 40,
        slow_count: 0,
        very_slow_count: 0,
      },
      lines: [
        {
          key: 'chatgpt:web',
          channel_id: 'chatgpt',
          line_id: 'web',
          label: 'ChatGPT Web',
          active: 2,
          assigned: 42,
          completed: 40,
          success: 38,
          failed: 1,
          rate_limited: 1,
          timeout: 1,
          unknown: 0,
          exceptions: 2,
          success_rate: 95,
          avg_duration_ms: 2100,
          p95_duration_ms: 5000,
          p95_approx: true,
          p95_lower_ms: 4700,
          p95_overflow: false,
          p95_degraded: false,
          duration_sample_count: 40,
        },
      ],
      unassigned: {
        active: 0,
        completed: 0,
        success: 0,
        failed: 0,
        rate_limited: 0,
        timeout: 0,
        unknown: 0,
        exceptions: 0,
      },
      series: [
        {
          at: '2026-12-31T10:00:00Z',
          at_unix: 1798711200,
          covered: true,
          rpm: 42,
          active: 2,
          p95_duration_ms: 5000,
          p95_overflow: false,
          p95_degraded: false,
          failed_5s: 1,
          rate_limited_5s: 1,
        },
      ],
      detail_scope: {
        active_returned: 0,
        active_total: 2,
        active_capacity: 200,
        active_truncated: false,
        recent_returned: 1,
        recent_retained: 40,
        recent_capacity: 1000,
        exceptions_returned: 0,
        exceptions_retained: 2,
        exceptions_capacity: 50,
        exceptions_truncated: false,
        events_returned: 0,
        events_retained: 0,
        events_capacity: 200,
      },
      exceptions: [],
    }

    const urls: string[] = []
    let mode: 'legacy' | 'dashboard' | 'corrupted' = 'legacy'
    const runtime = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      urls.push(url)
      if (mode === 'legacy') {
        return jsonResponse(legacyWire)
      }
      if (mode === 'dashboard') {
        return jsonResponse({ ...legacyWire, dashboard: dashboardWire })
      }
      return jsonResponse({
        ...legacyWire,
        dashboard: { ...dashboardWire, range_seconds: 600 },
      })
    })
    const ds = createRealDataSource(runtime)

    // 1. 概览 RecentOpsCard 风格轻请求：不传 view，不附带 view/range_seconds
    const recentOpsSnap = await ds.getMonitorRealtime!({ limit: 30 })
    expect(urls[0]).toBe('/api/monitor/realtime?limit=30')
    expect(recentOpsSnap.dashboard).toBeUndefined()
    expect(recentOpsSnap.recent[0]?.lineId).toBe('web')
    expect(recentOpsSnap.recent[0]?.elapsedMs).toBe(1200)

    // 2. 新监控中心请求 view=dashboard&range_seconds=900
    mode = 'dashboard'
    const dashSnap = await ds.getMonitorRealtime!({
      channel: 'chatgpt',
      limit: 50,
      view: 'dashboard',
      rangeSeconds: 900,
    })
    expect(urls[1]).toBe(
      '/api/monitor/realtime?channel=chatgpt&limit=50&view=dashboard&range_seconds=900',
    )
    expect(dashSnap.dashboard?.epoch).toBe('ep-live-1')
    expect(dashSnap.dashboard?.rangeSeconds).toBe(900)
    expect(dashSnap.dashboard?.totals.starts).toBe(42)
    expect(dashSnap.dashboard?.lines[0]?.key).toBe('chatgpt:web')

    // 3. 扩展格式错误时抛 invalid_response，绝不静默伪造空闲
    mode = 'corrupted'
    await expect(
      ds.getMonitorRealtime!({ view: 'dashboard', rangeSeconds: 900 }),
    ).rejects.toMatchObject({
      code: 'invalid_response',
    })
  })

  it('getMonitorRealtime 对旧服务 HTTP 400 仅做一次只读兼容降级，严禁对 401/403/503/网络错回退', async () => {
    const legacyWire = {
      updated_at: '2026-12-31T10:00:00Z',
      capabilities: {
        active_tracking: true,
        duration_tracking: true,
        stage_events: true,
        p95_latency: true,
        slow_threshold_ms: 15000,
      },
      window: {
        completed: 0,
        completed_capacity: 1000,
        active: 0,
        active_capacity: 200,
        active_truncated: false,
        events: 0,
        events_capacity: 200,
      },
      summary: {
        active: 0,
        completed: 0,
        total: 0,
        success: 0,
        failed: 0,
        rate_limited: 0,
        unknown: 0,
        success_rate: null,
        avg_duration_ms: null,
        p95_duration_ms: null,
        duration_sample_count: 0,
        slow_count: 0,
        very_slow_count: 0,
        by_channel: {},
        by_operation: {},
        by_status: {},
        by_endpoint: {},
        by_model: {},
      },
      active: [],
      recent: [],
      slow: [],
      events: [],
      total: 0,
      limit: 50,
      offset: 0,
    }

    // 1. 400 单次降级成功（去 view/range_seconds，保留其他过滤参数）
    const fallbackUrls: string[] = []
    const fallbackRuntime = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      fallbackUrls.push(url)
      if (url.includes('view=dashboard')) {
        return jsonResponse(
          { detail: { code: 'invalid_request', error: 'unknown query view' } },
          400,
        )
      }
      return jsonResponse(legacyWire)
    })
    const fallbackDs = createRealDataSource(fallbackRuntime)
    const degradedSnap = await fallbackDs.getMonitorRealtime!({
      channel: 'vivify',
      limit: 50,
      view: 'dashboard',
      rangeSeconds: 300,
    })
    expect(fallbackUrls).toEqual([
      '/api/monitor/realtime?channel=vivify&limit=50&view=dashboard&range_seconds=300',
      '/api/monitor/realtime?channel=vivify&limit=50',
    ])
    expect(degradedSnap.dashboard).toBeUndefined()

    // 2. 降级后仍返回 400 时，仅重试一次（总共 2 次）即报错
    const double400Urls: string[] = []
    const double400Runtime = await createAuthenticatedRuntime(async (input) => {
      double400Urls.push(String(input))
      return jsonResponse(
        { detail: { code: 'invalid_request', error: 'bad request' } },
        400,
      )
    })
    await expect(
      createRealDataSource(double400Runtime).getMonitorRealtime!({
        view: 'dashboard',
        rangeSeconds: 300,
      }),
    ).rejects.toMatchObject({ status: 400 })
    expect(double400Urls).toEqual([
      '/api/monitor/realtime?view=dashboard&range_seconds=300',
      '/api/monitor/realtime',
    ])

    // 3. 401 / 403 / 503 / 网络错误严禁回退重试（各只发 1 次请求）
    for (const statusCode of [401, 403, 503] as const) {
      const seenUrls: string[] = []
      const rt = await createAuthenticatedRuntime(async (input) => {
        seenUrls.push(String(input))
        return jsonResponse(
          { detail: { code: 'rejected', error: `status ${statusCode}` } },
          statusCode,
        )
      })
      if (statusCode === 401) {
        await expect(
          createRealDataSource(rt).getMonitorRealtime!({
            view: 'dashboard',
            rangeSeconds: 300,
          }),
        ).rejects.toMatchObject({ name: 'AbortError' })
        expect(rt.auth.getSession().authenticated).toBe(false)
      } else {
        await expect(
          createRealDataSource(rt).getMonitorRealtime!({
            view: 'dashboard',
            rangeSeconds: 300,
          }),
        ).rejects.toMatchObject({ status: statusCode })
      }
      expect(seenUrls).toEqual([
        '/api/monitor/realtime?view=dashboard&range_seconds=300',
      ])
    }

    const networkUrls: string[] = []
    const netRt = await createAuthenticatedRuntime(async (input) => {
      networkUrls.push(String(input))
      throw new TypeError('Failed to fetch')
    })
    await expect(
      createRealDataSource(netRt).getMonitorRealtime!({
        view: 'dashboard',
        rangeSeconds: 300,
      }),
    ).rejects.toMatchObject({ kind: 'network_unknown' })
    expect(networkUrls).toEqual([
      '/api/monitor/realtime?view=dashboard&range_seconds=300',
    ])
  })

  it('getMonitorCallDetailWithMeta 解析 stage_breakdown、对 400 单次降级、不回退 401/403/404/503 且拒绝畸形响应', async () => {
    const baseDetail = {
      call_id: 'call-99',
      trace_id: 'trace-99',
      request_id: 'req-99',
      endpoint: '/v1/images/generations',
      model: 'gpt-image-2.6',
      channel_id: 'chatgpt',
      line_id: 'codex',
      elapsed_ms: 8200,
    }

    // 1. 新端返回 epoch + as_of + stage_breakdown
    const metaUrls: string[] = []
    const metaRt = await createAuthenticatedRuntime(async (input) => {
      metaUrls.push(String(input))
      return jsonResponse({
        detail: baseDetail,
        epoch: 'ep-99',
        as_of: '2026-12-31T10:01:00Z',
        stage_breakdown: [
          {
            stage: 'ingress',
            status: 'ok',
            started_at: '2026-12-31T10:00:52Z',
            ended_at: '2026-12-31T10:00:52.015Z',
            start_elapsed_ms: 0,
            end_elapsed_ms: 15,
            duration_ms: 15,
            in_progress: false,
            truncated: false,
          },
          {
            stage: 'upstream_execute',
            status: 'started',
            start_elapsed_ms: 15,
            duration_ms: null,
            in_progress: true,
            truncated: false,
          },
        ],
      })
    })
    const metaDs = createRealDataSource(metaRt)
    const metaResult = await metaDs.getMonitorCallDetailWithMeta!('call-99', {
      view: 'dashboard',
    })
    expect(metaUrls).toEqual(['/api/monitor/realtime/call-99?view=dashboard'])
    expect(metaResult.epoch).toBe('ep-99')
    expect(metaResult.asOf).toBe('2026-12-31T10:01:00Z')
    expect(metaResult.detail.lineId).toBe('codex')
    expect(metaResult.stageBreakdown).toHaveLength(2)
    expect(metaResult.stageBreakdown?.[1]?.inProgress).toBe(true)
    expect(metaResult.stageBreakdown?.[1]?.durationMs).toBeNull()

    // 2. 旧端 400 单次降级去掉 view=dashboard，保留 { detail }
    const fallbackUrls: string[] = []
    const fallbackRt = await createAuthenticatedRuntime(async (input) => {
      const url = String(input)
      fallbackUrls.push(url)
      if (url.includes('view=dashboard')) {
        return jsonResponse({ detail: { error: 'unsupported view' } }, 400)
      }
      return jsonResponse({ detail: baseDetail })
    })
    const fallbackRes = await createRealDataSource(
      fallbackRt,
    ).getMonitorCallDetailWithMeta!('call-99', { view: 'dashboard' })
    expect(fallbackUrls).toEqual([
      '/api/monitor/realtime/call-99?view=dashboard',
      '/api/monitor/realtime/call-99',
    ])
    expect(fallbackRes.detail.callId).toBe('call-99')
    expect(fallbackRes.stageBreakdown).toBeUndefined()

    // 3. 401 / 403 / 404 / 503 与网络错误严禁回退（404 仍映射窗口淘汰语义错误）
    for (const statusCode of [401, 403, 404, 503] as const) {
      const seenUrls: string[] = []
      const rt = await createAuthenticatedRuntime(async (input) => {
        seenUrls.push(String(input))
        return jsonResponse({ detail: { error: `err ${statusCode}` } }, statusCode)
      })
      if (statusCode === 401) {
        await expect(
          createRealDataSource(rt).getMonitorCallDetailWithMeta!('call-99', {
            view: 'dashboard',
          }),
        ).rejects.toMatchObject({ name: 'AbortError' })
        expect(rt.auth.getSession().authenticated).toBe(false)
      } else {
        const expected =
          statusCode === 404
            ? {
                kind: 'validation',
                status: 404,
                code: 'not_found',
                message:
                  '该请求已离开当前内存监控窗口或不存在（不代表持久日志已被删除）',
              }
            : { status: statusCode }
        await expect(
          createRealDataSource(rt).getMonitorCallDetailWithMeta!('call-99', {
            view: 'dashboard',
          }),
        ).rejects.toMatchObject(expected)
      }
      expect(seenUrls).toEqual(['/api/monitor/realtime/call-99?view=dashboard'])
    }

    const detailNetUrls: string[] = []
    const detailNetRt = await createAuthenticatedRuntime(async (input) => {
      detailNetUrls.push(String(input))
      throw new TypeError('Failed to fetch')
    })
    await expect(
      createRealDataSource(detailNetRt).getMonitorCallDetailWithMeta!(
        'call-99',
        { view: 'dashboard' },
      ),
    ).rejects.toMatchObject({ kind: 'network_unknown' })
    expect(detailNetUrls).toEqual([
      '/api/monitor/realtime/call-99?view=dashboard',
    ])

    // 4. 畸形 stage_breakdown 拒绝并抛 invalid_response
    const badRt = await createAuthenticatedRuntime(async () =>
      jsonResponse({
        detail: baseDetail,
        stage_breakdown: [
          {
            stage: 'ingress',
            status: 'bogus_status',
            in_progress: false,
            truncated: false,
          },
        ],
      }),
    )
    await expect(
      createRealDataSource(badRt).getMonitorCallDetailWithMeta!('call-99', {
        view: 'dashboard',
      }),
    ).rejects.toMatchObject({
      code: 'invalid_response',
    })
  })

  it('listAccounts 透传可选 generation、updateAccount 透传 notes（含空串清空）、任务与待核验支持 200/500 分页', async () => {
    const requests: Array<{ url: string; method: string; body?: unknown }> = []
    const rt = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = String(init?.method ?? 'GET')
      const body =
        typeof init?.body === 'string' && init.body.length > 0
          ? JSON.parse(init.body)
          : undefined
      requests.push({ url, method, body })

      if (url.startsWith('/api/accounts/summary')) {
        return jsonResponse({
          as_of: '2026-12-31T10:00:00Z',
          total: 1,
          by_status: { normal: 1, limited: 0, abnormal: 0, disabled: 0 },
          by_channel: {},
        })
      }
      if (url.startsWith('/api/account-groups')) {
        return jsonResponse({ groups: [] })
      }
      if (url.startsWith('/api/accounts/update')) {
        const sentNotes =
          typeof body?.notes === 'string' ? body.notes : undefined
        return jsonResponse({
          item: {
            id: 'acc-notes-1',
            source_type: 'web',
            status: '正常',
            ...(sentNotes !== undefined ? { notes: sentNotes } : {}),
          },
          items: [],
          generation: 12,
          current_generation: 12,
          previous_generation: 11,
          idempotent: false,
          degraded: false,
        })
      }
      if (url.startsWith('/api/accounts')) {
        return jsonResponse({
          items: [
            {
              id: 'acc-notes-1',
              source_type: 'web',
              status: '正常',
              notes: '核心账号',
            },
          ],
          total: 1,
          all_total: 1,
          page: 1,
          page_size: 20,
          as_of: '2026-12-31T10:00:00Z',
          generation: 11,
        })
      }
      if (url.startsWith('/api/image-tasks')) {
        const pageSize = url.includes('page_size=500') ? 500 : 200
        return jsonResponse({
          items: [],
          total: 0,
          page: 1,
          page_size: pageSize,
          as_of: '2026-12-31T10:00:00Z',
        })
      }
      if (url.startsWith('/api/diagnostics/pending-verifications')) {
        const pageSize = url.includes('page_size=500') ? 500 : 200
        return jsonResponse({
          items: [],
          total: 0,
          page: 1,
          page_size: pageSize,
          as_of: '2026-12-31T10:00:00Z',
        })
      }
      return jsonResponse({ detail: { error: 'not found' } }, 404)
    })

    const ds = createRealDataSource(rt)

    const listed = await ds.listAccounts({
      channel: 'all',
      status: 'all',
      group: 'all',
      search: '',
      page: 1,
      pageSize: 20,
      filterRevision: 1,
    })
    expect(listed.generation).toBe(11)
    expect(listed.items[0]?.notes).toBe('核心账号')

    const updated = await ds.updateAccount!({
      accountId: 'acc-notes-1',
      notes: '更新后备注',
      expectedGeneration: 11,
    })
    expect(updated.item?.notes).toBe('更新后备注')
    expect(
      requests.find((r) => r.url === '/api/accounts/update')?.body,
    ).toMatchObject({
      account_id: 'acc-notes-1',
      notes: '更新后备注',
      expected_generation: 11,
    })

    // 传入空串清空 notes
    const cleared = await ds.updateAccount!({
      accountId: 'acc-notes-1',
      notes: '',
      expectedGeneration: 12,
    })
    expect(cleared.item?.notes).toBeUndefined()
    expect(requests.filter((r) => r.url === '/api/accounts/update')[1]?.body).toMatchObject({
      account_id: 'acc-notes-1',
      notes: '',
      expected_generation: 12,
    })

    const tasks200 = await ds.listImageTasks!({ pageSize: 200 })
    const tasks500 = await ds.listImageTasks!({ pageSize: 500 })
    expect(tasks200.pageSize).toBe(200)
    expect(tasks500.pageSize).toBe(500)
    expect(
      requests.some((r) => r.url === '/api/image-tasks?page_size=200'),
    ).toBe(true)
    expect(
      requests.some((r) => r.url === '/api/image-tasks?page_size=500'),
    ).toBe(true)

    const pending200 = await ds.listPendingVerifications!({ pageSize: 200 })
    const pending500 = await ds.listPendingVerifications!({ pageSize: 500 })
    expect(pending200.pageSize).toBe(200)
    expect(pending500.pageSize).toBe(500)
    expect(
      requests.some(
        (r) => r.url === '/api/diagnostics/pending-verifications?page_size=200',
      ),
    ).toBe(true)
    expect(
      requests.some(
        (r) => r.url === '/api/diagnostics/pending-verifications?page_size=500',
      ),
    ).toBe(true)
  })

  it('testProxyConnectivity：校验定位互斥与脱敏占位，请求 POST /api/proxy/test 并脱敏解析响应', async () => {
    const sent: Array<{ url: string; method: string; body: unknown }> = []
    const rt = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = String(init?.method ?? 'GET')
      const body =
        typeof init?.body === 'string' && init.body.length > 0
          ? JSON.parse(init.body)
          : undefined
      sent.push({ url, method, body })

      if (url === '/api/proxy/test' && method === 'POST') {
        if (body?.egress === 'default') {
          return jsonResponse({
            reachable: false,
            status: 0,
            latency_ms: 0,
            masked_proxy: 'direct',
            reason: '当前默认出口为直连模式，未配置代理地址',
            checked_at: '2026-12-31T10:00:00Z',
          })
        }
        return jsonResponse({
          reachable: true,
          status: 204,
          latency_ms: 85,
          masked_proxy: 'http://probe-user:s3cret-pw@127.0.0.1:8080',
          reason: '',
          checked_at: '2026-12-31T10:00:01Z',
        })
      }
      return jsonResponse({ detail: { error: 'not found' } }, 404)
    })

    const ds = createRealDataSource(rt)

    // 1. 缺定位 / 多定位 / 孤立 nodeId / 含 [REDACTED]@ / 越界 timeoutMs 全部本地拦截零出站
    await expect(ds.testProxyConnectivity!({})).rejects.toMatchObject({
      kind: 'validation',
      code: 'invalid_request',
    })
    await expect(
      ds.testProxyConnectivity!({
        profileId: 'office',
        groupId: 'edge',
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'invalid_request',
    })
    await expect(
      ds.testProxyConnectivity!({ nodeId: 'n1' }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'invalid_request',
    })
    await expect(
      ds.testProxyConnectivity!({
        proxyUrl: 'http://[REDACTED]@127.0.0.1:8080',
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'masked_value_requires_full_replacement',
    })
    await expect(
      ds.testProxyConnectivity!({ profileId: 'office', timeoutMs: 500 }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'invalid_request',
    })
    expect(sent).toHaveLength(0)

    // 2. 正常探测代理组指定节点：携带 JSON 负载，响应自动脱敏任何残留凭据
    const groupRes = await ds.testProxyConnectivity!({
      groupId: 'edge',
      nodeId: 'n-live',
      targetUrl: 'https://chatgpt.com',
      timeoutMs: 6000,
    })
    expect(groupRes).toEqual({
      reachable: true,
      status: 204,
      latencyMs: 85,
      maskedProxy: 'http://[REDACTED]@127.0.0.1:8080',
      reason: '',
      checkedAt: '2026-12-31T10:00:01Z',
    })
    expect(sent[0]).toEqual({
      url: '/api/proxy/test',
      method: 'POST',
      body: {
        group_id: 'edge',
        node_id: 'n-live',
        target_url: 'https://chatgpt.com',
        timeout_ms: 6000,
      },
    })

    // 3. 探测默认直连出口
    const defaultRes = await ds.testProxyConnectivity!({ egress: 'default' })
    expect(defaultRes).toEqual({
      reachable: false,
      status: 0,
      latencyMs: 0,
      maskedProxy: 'direct',
      reason: '当前默认出口为直连模式，未配置代理地址',
      checkedAt: '2026-12-31T10:00:00Z',
    })
  })

  it('C02 账号并行作业与管理操作 6 端点：严格校验范围/确认/脱敏并解析 202/200/409', async () => {
    const sent: Array<{
      url: string
      method: string
      csrf: string | null
      body: unknown
    }> = []

    const sampleOpWire = {
      operation_id: 'op-acc-001',
      seq_id: 42,
      kind: 'batch_job',
      module: 'accounts',
      action: 'probe',
      scope_kind: 'filter',
      scope_digest: 'sha256-scope',
      target_type: 'account_batch',
      target_id: 'grp-a',
      target_label: 'A 组账号',
      actor_type: 'admin',
      actor_id: 'admin',
      source_ip: '127.0.0.1',
      status: 'running',
      summary: '按筛选更新额度（120 个）',
      can_cancel: true,
      cancel_requested: false,
      counts: {
        total: 120,
        queued: 100,
        running: 5,
        succeeded: 10,
        skipped: 3,
        failed: 2,
        cancelled: 0,
        unknown: 0,
      },
      revision: 4,
      instance_generation: 2,
      created_at_ms: 1735600000000,
      updated_at_ms: 1735600010000,
    }

    let submitCount = 0
    const rt = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = init?.method ?? 'GET'
      const headers = new Headers(init?.headers)
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      sent.push({
        url,
        method,
        csrf: headers.get('X-CSRF-Token'),
        body,
      })

      if (url === '/api/account-jobs/preview' && method === 'POST') {
        return jsonResponse({
          accounts_generation: 18,
          action: body.action,
          eligible_count: 118,
          is_unfiltered_all_pool: false,
          matched_count: 120,
          preview_digest: 'digest-120',
          requires_confirm_delete: body.action === 'delete',
          requires_confirm_phrase: false,
          sample_targets: [
            {
              account_id: 'acc-1',
              channel_id: 'chatgpt',
              eligible: true,
              group_id: 'grp-a',
              label: 'alice@example.test',
            },
          ],
          scope_kind: body.scope.kind,
          scope_summary: 'filter[group_id=grp-a] (120)',
          skip_reasons: { account_disabled: 2 },
          skipped_count: 2,
        })
      }

      if (url === '/api/account-jobs' && method === 'POST') {
        submitCount += 1
        if (submitCount === 2) {
          return jsonResponse(
            { detail: { code: 'scope_changed', error: 'scope changed' } },
            409,
          )
        }
        return jsonResponse(
          { idempotent_replay: false, operation: sampleOpWire },
          202,
        )
      }

      if (url.startsWith('/api/admin-operations?')) {
        return jsonResponse({
          as_of: 1735600012000,
          console_generation: 2,
          items: [sampleOpWire],
          page: 1,
          page_size: 20,
          total: 1,
          summary: {
            total: 1,
            active: 1,
            queued: 0,
            running: 1,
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

      if (url === '/api/admin-operations/op-acc-001' && method === 'GET') {
        return jsonResponse({
          operation: sampleOpWire,
          events: [
            {
              seq_id: 1,
              operation_id: 'op-acc-001',
              event_type: 'started',
              level: 'info',
              message:
                'bearer token leaked Authorization: Bearer secret_ev_1234',
              created_at_ms: 1735600001000,
            },
          ],
        })
      }

      if (url.startsWith('/api/admin-operations/op-acc-001/items?')) {
        return jsonResponse({
          operation_id: 'op-acc-001',
          revision: 5,
          counts: sampleOpWire.counts,
          items: [
            {
              seq_id: 10,
              operation_id: 'op-acc-001',
              target_index: 0,
              target_type: 'account',
              target_id: 'acc-1',
              target_label: 'alice@example.test',
              status: 'failed',
              attempt_count: 1,
              reason_code: 'proxy_unavailable',
              error_message:
                'proxy dial http://u:superSecretPwd@10.0.0.1:8080 failed',
              updated_at_ms: 1735600011000,
            },
          ],
          total: 2,
          page: 1,
          page_size: 50,
        })
      }

      if (
        url === '/api/admin-operations/op-acc-001/cancel' &&
        method === 'POST'
      ) {
        return jsonResponse({
          operation: {
            ...sampleOpWire,
            status: 'cancel_requested',
            cancel_requested: true,
            revision: 6,
          },
        })
      }

      return jsonResponse({ detail: { error: 'not found' } }, 404)
    })

    const ds = createRealDataSource(rt)

    // 1. 本地安全门禁：空 ids、凭据搜索词、无 confirmDelete 删除全部 0 出站拦截
    await expect(
      ds.previewAccountJob!({
        action: 'probe',
        scope: { kind: 'ids', accountIds: [] },
      }),
    ).rejects.toMatchObject({ kind: 'validation', code: 'empty_account_ids' })

    await expect(
      ds.previewAccountJob!({
        action: 'probe',
        scope: {
          kind: 'filter',
          filter: {
            keyword:
              'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.signatureValShouldBlock',
          },
        },
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'credential_search_forbidden',
    })

    await expect(
      ds.submitAccountJob!({
        action: 'delete',
        scope: { kind: 'single', accountId: 'acc-1' },
        previewDigest: 'digest-1',
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'confirmation_required',
    })

    // NIT-5：全池空 filter 或仅 channel filter 删除缺少 DELETE 短语时在数据源层拦截，合法细分 filter 删除不误拒
    await expect(
      ds.submitAccountJob!({
        action: 'delete',
        scope: { kind: 'filter', filter: {} },
        params: { confirmDelete: true },
        previewDigest: 'digest-all-pool',
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'confirmation_phrase_required',
    })

    await expect(
      ds.submitAccountJob!({
        action: 'delete',
        scope: { kind: 'filter', filter: { channel: 'vivify' } },
        params: { confirmDelete: true },
        previewDigest: 'digest-ch-only',
      }),
    ).rejects.toMatchObject({
      kind: 'validation',
      code: 'confirmation_phrase_required',
    })
    expect(sent).toHaveLength(0)

    // 2. 正常预览（filter）与提交（202）
    const preview = await ds.previewAccountJob!({
      action: 'probe',
      scope: { kind: 'filter', filter: { groupId: 'grp-a', channel: 'all' } },
    })
    expect(preview.matchedCount).toBe(120)
    expect(preview.eligibleCount).toBe(118)
    expect(preview.skippedCount).toBe(2)
    expect(preview.skipReasons).toEqual({ account_disabled: 2 })
    expect(preview.previewDigest).toBe('digest-120')
    expect(sent[0]?.csrf).toBeTruthy()
    expect(sent[0]?.body).toEqual({
      action: 'probe',
      scope: {
        kind: 'filter',
        filter: { status_mode: 'effective', group_id: 'grp-a' },
      },
    })

    const submitted = await ds.submitAccountJob!({
      action: 'probe',
      scope: { kind: 'filter', filter: { groupId: 'grp-a' } },
      previewDigest: preview.previewDigest,
      expectedGeneration: preview.accountsGeneration,
      idempotencyKey: 'idem-key-1',
    })
    expect(submitted.idempotentReplay).toBe(false)
    expect(submitted.operation.operationId).toBe('op-acc-001')
    expect(submitted.operation.revision).toBe(4)

    // 3. 409 scope_changed 正确归类 conflict
    await expect(
      ds.submitAccountJob!({
        action: 'probe',
        scope: { kind: 'filter', filter: { groupId: 'grp-a' } },
        previewDigest: 'stale-digest',
        expectedGeneration: 17,
      }),
    ).rejects.toMatchObject({
      kind: 'conflict',
      status: 409,
      code: 'scope_changed',
    })

    // NIT-5：合法细分 filter 删除（带 groupId）不需要 DELETE 短语，不被误拒
    const narrowedDelete = await ds.submitAccountJob!({
      action: 'delete',
      scope: { kind: 'filter', filter: { groupId: 'grp-a' } },
      params: { confirmDelete: true },
      previewDigest: 'digest-narrow',
    })
    expect(narrowedDelete.operation.operationId).toBe('op-acc-001')

    // 4. 列表 / 详情 / 分页明细（仅异常 + 脱敏）/ 取消
    const listRes = await ds.listAdminOperations!({
      module: 'accounts',
      page: 1,
      pageSize: 20,
    })
    expect(listRes.items).toHaveLength(1)
    expect(listRes.summary.active).toBe(1)

    const detailRes = await ds.getAdminOperationDetail!('op-acc-001')
    expect(detailRes.events[0]?.message).not.toContain('secret_ev_1234')
    expect(detailRes.events[0]?.message).toContain('[REDACTED]')

    const itemsRes = await ds.listAdminOperationItems!('op-acc-001', {
      onlyAbnormal: true,
      page: 1,
      pageSize: 50,
    })
    expect(itemsRes.revision).toBe(5)
    expect(itemsRes.items[0]?.errorMessage).not.toContain('superSecretPwd')
    expect(itemsRes.items[0]?.errorMessage).toContain('[REDACTED]')

    const cancelRes = await ds.cancelAdminOperation!('op-acc-001')
    expect(cancelRes.operation.status).toBe('cancel_requested')
    expect(cancelRes.operation.cancelRequested).toBe(true)
    expect(cancelRes.operation.revision).toBe(6)
  })

  it('C03 listAdminOperations 透传 actor_type / operation_id / idempotency_key、解析 global_active、保留 {changed:true} 脱敏差异并拦截凭据与 jovemage_session= 泄露', async () => {
    let capturedUrl = ''
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      capturedUrl = String(input)
      return new Response(
        JSON.stringify({
          as_of: 1735600099000,
          console_generation: 2,
          global_active: 4,
          page: 1,
          page_size: 50,
          total: 1,
          summary: {
            total: 1,
            active: 0,
            queued: 0,
            running: 0,
            cancel_requested: 0,
            succeeded: 1,
            partial: 0,
            failed: 0,
            cancelled: 0,
            interrupted: 0,
            rejected: 0,
            uncertain: 0,
          },
          items: [
            {
              seq_id: 22,
              operation_id: 'op-sync-c03',
              instance_generation: 2,
              module: 'keys',
              action: 'rotate',
              kind: 'sync',
              status: 'succeeded',
              actor_type: 'admin',
              actor_id: 'admin',
              source_ip: '198.51.100.12',
              target_type: 'api_key',
              target_id: 'key-prod-01',
              target_label: '生产主密钥',
              scope_kind: 'single',
              scope_digest: 'd-sync',
              revision: 1,
              can_cancel: false,
              cancel_requested: false,
              counts: {
                total: 1,
                queued: 0,
                running: 0,
                succeeded: 1,
                skipped: 0,
                failed: 0,
                cancelled: 0,
                unknown: 0,
              },
              summary: '轮换完成 jovemage_session=secret_cookie_val',
              diff: {
                name: { before: '旧名', after: '新名' },
                secret_access_key: { changed: true },
                password: { changed: true },
                access_token: 'eyJhbGciOiJIUzI1NiJ9.payload.sig',
              },
              created_at_ms: 1735600000000,
              updated_at_ms: 1735600000500,
              finished_at_ms: 1735600000500,
            },
          ],
        }),
        {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        },
      )
    })

    const ds = createRealDataSource(await createAuthenticatedRuntime(fetchMock))
    const res = await ds.listAdminOperations!({
      module: 'keys',
      actorType: 'admin',
      operationId: 'op-sync-c03',
      idempotencyKey: 'idem-safe-99',
      page: 1,
      pageSize: 50,
    })

    expect(capturedUrl).toContain('actor_type=admin')
    expect(capturedUrl).toContain('operation_id=op-sync-c03')
    expect(capturedUrl).toContain('idempotency_key=idem-safe-99')
    expect(res.globalActive).toBe(4)
    expect(res.items[0]?.summary).not.toContain('secret_cookie_val')
    expect(res.items[0]?.summary).toContain('[REDACTED]')
    // 保留纯布尔脱敏标记 { changed: true }，同时彻底剔除泄漏的 access_token 原文
    expect(res.items[0]?.diff).toEqual({
      name: { before: '旧名', after: '新名' },
      secret_access_key: { changed: true },
      password: { changed: true },
    })

    // 拒绝凭据形态作为 operationId / idempotencyKey / targetId
    await expect(
      ds.listAdminOperations!({ operationId: 'jm_live_plainsecret123' }),
    ).rejects.toMatchObject({ kind: 'validation' })
    await expect(
      ds.listAdminOperations!({ idempotencyKey: 'jovemage_session=rawcookie' }),
    ).rejects.toMatchObject({ kind: 'validation' })
    await expect(
      ds.listAdminOperations!({
        targetId: 'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.signature123',
      }),
    ).rejects.toMatchObject({ kind: 'validation' })
  })

  it('C1 / W3：载荷脱敏键归一化（含连字符/后缀/二进制/原型污染）、拒收伪造 {changed:true,plaintext}、文本补全 rtok_/四段式代理/data:image 并拦截句子内嵌凭据搜索', async () => {
    // 1. 严格 isRedactedChangedMarker 判定
    expect(isRedactedChangedMarker({ changed: true })).toBe(true)
    expect(isRedactedChangedMarker({ changed: true, redacted: true })).toBe(true)
    expect(
      isRedactedChangedMarker({ changed: true, plaintext: 'jm_live_leak' }),
    ).toBe(false)
    expect(
      isRedactedChangedMarker({ changed: true, before: 'a', after: 'b' }),
    ).toBe(false)
    expect(isRedactedChangedMarker({ changed: false })).toBe(false)

    // 2. maskEmbeddedCredentials 补齐 rtok_、四段式代理凭据与 data:image/...;base64,...（且不误伤已脱敏占位或 IPv6）
    const maskedSentence = maskEmbeddedCredentials(
      'err rtok_secret_999 via proxy.example.com:8080:alice:p4ssw0rd img=data:image/png;base64,iVBORw0KGgoAAAANSUhEUg== keep=proxy.example.com:8080:alice:[REDACTED] ipv6=2001:0db8:85a3:0000:0000:8a2e:0370:7334',
    )
    expect(maskedSentence).not.toContain('rtok_secret_999')
    expect(maskedSentence).not.toContain('p4ssw0rd')
    expect(maskedSentence).not.toContain('iVBORw0KGgoAAAANSUhEUg==')
    expect(maskedSentence).toContain('proxy.example.com:8080:[REDACTED]')
    expect(maskedSentence).toContain('[REDACTED_BINARY]')
    expect(maskedSentence).toContain('proxy.example.com:8080:alice:[REDACTED]')
    expect(maskedSentence).toContain('2001:0db8:85a3:0000:0000:8a2e:0370:7334')

    // 3. parseAdminOperationDetailResponse 全键归一化与伪造标记剔除（含原型污染、二进制键与安全键放行）
    const wire = JSON.parse(`{
      "operation": {
        "seq_id": 88,
        "operation_id": "op-c1-redact",
        "instance_generation": 2,
        "module": "keys",
        "action": "update",
        "kind": "sync",
        "status": "succeeded",
        "actor_type": "admin",
        "actor_id": "admin",
        "source_ip": "198.51.100.12",
        "target_type": "api_key",
        "target_id": "key-prod-01",
        "target_label": "生产主密钥",
        "scope_kind": "single",
        "scope_digest": "d-c1",
        "revision": 1,
        "can_cancel": false,
        "cancel_requested": false,
        "counts": {
          "total": 1, "queued": 0, "running": 0, "succeeded": 1,
          "skipped": 0, "failed": 0, "cancelled": 0, "unknown": 0
        },
        "summary": "处理 rtok_leak_001 代理 10.0.0.9:3128:bob:topsecret data:image/jpeg;base64,/9j/4AAQSkZJRg==",
        "diff": {
          "__proto__": { "polluted": true },
          "constructor": { "bad": true },
          "prototype": { "bad": true },
          "X-API-Key": { "changed": true, "plaintext": "jm_live_forged_secret_123" },
          "api_key": { "changed": true, "redacted": true },
          "apikey": "raw-apikey",
          "raw_key": "raw-key-val",
          "key_plaintext": "plain-key",
          "credential": "cred-1",
          "credentials": { "changed": true, "extra": "leak" },
          "access_key": "ak-1",
          "access_key_id": "akid-1",
          "Authorization": "Bearer secret-auth",
          "bearer": "bearer-raw",
          "token": "raw-tok",
          "id_token": "id-tok",
          "auth_token": "auth-tok",
          "resolution_token": "res-tok",
          "custom_token": "suffix-tok",
          "prompt": "secret user prompt",
          "prompts": ["p1"],
          "image_prompt": "draw secret",
          "passwd": "pw1",
          "cf_clearance": "cf-1",
          "clearance": "cl-1",
          "csrf": "csrf-1",
          "X-Forwarded-For": "1.2.3.4",
          "x_real_ip": "5.6.7.8",
          "forwarded": "for=1.2.3.4",
          "raw_headers": "Cookie: a=1",
          "b64_json": "iVBORw0KGgo=",
          "thumb_base64": "AAAA",
          "has_passphrase": true,
          "has_secret_access_key": false,
          "has_refresh_token": "not-bool-secret",
          "key_prefix": "jm_01",
          "idempotency_key": "idem-safe-01",
          "scope_kind": "single"
        },
        "created_at_ms": 1735600000000,
        "updated_at_ms": 1735600000500,
        "finished_at_ms": 1735600000500
      },
      "events": []
    }`)

    const detail = parseAdminOperationDetailResponse(wire)
    expect(detail.operation.summary).not.toContain('rtok_leak_001')
    expect(detail.operation.summary).not.toContain('topsecret')
    expect(detail.operation.summary).not.toContain('/9j/4AAQSkZJRg==')
    expect(detail.operation.summary).toContain('10.0.0.9:3128:[REDACTED]')
    expect(detail.operation.summary).toContain('[REDACTED_BINARY]')

    expect(detail.operation.diff).toEqual({
      api_key: { changed: true },
      has_passphrase: true,
      has_secret_access_key: false,
      key_prefix: 'jm_01',
      idempotency_key: 'idem-safe-01',
      scope_kind: 'single',
    })
    expect(Object.prototype.hasOwnProperty.call(detail.operation.diff, 'X-API-Key')).toBe(false)
    expect(Object.prototype.hasOwnProperty.call(detail.operation.diff, 'has_refresh_token')).toBe(false)
    expect(({} as Record<string, unknown>).polluted).toBeUndefined()

    // 4. W3：realDataSource 全部搜索与标识入口均拦截句子内嵌凭据（0 出站）
    const fetchMock = vi.fn(async () => jsonResponse({}))
    const ds = createRealDataSource(await createAuthenticatedRuntime(fetchMock))
    fetchMock.mockClear()

    for (const embedded of [
      'search with Bearer sk-secret12345678',
      'error rtok_secret_token_99',
      'proxy 10.0.0.8:8080:alice:s3cr3t',
      'cookie jovemage_session=rawval123',
    ]) {
      await expect(
        ds.listAdminOperations!({ q: embedded }),
      ).rejects.toMatchObject({ kind: 'validation', code: 'credential_search_forbidden' })
      await expect(
        ds.listAccounts({
          channel: 'all',
          status: 'all',
          group: 'all',
          search: embedded,
          page: 1,
          pageSize: 20,
          filterRevision: 0,
        }),
      ).rejects.toMatchObject({ kind: 'validation', code: 'credential_search_forbidden' })
      await expect(
        ds.fetchOpaqueAccountIds!({ search: embedded }),
      ).rejects.toMatchObject({ kind: 'validation', code: 'credential_search_forbidden' })
      await expect(
        ds.previewAccountJob!({
          action: 'probe',
          scope: { kind: 'filter', filter: { keyword: embedded } },
        }),
      ).rejects.toMatchObject({ kind: 'validation', code: 'credential_search_forbidden' })
    }
    expect(fetchMock).not.toHaveBeenCalled()
  })
})

describe('C04 调用日志 API 与深度脱敏解析（/api/calls*）', () => {
  it('listCalls 严格按白名单拼装查询、拦截内嵌凭据搜索词（0 出站）并对返回字段深度脱敏', async () => {
    const capturedUrls: string[] = []
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      capturedUrls.push(url)
      if (url.startsWith('/api/calls')) {
        return jsonResponse({
          items: [
            {
              seq_id: 1,
              call_id: 'call-c04-001',
              instance_generation: 1,
              request_id: 'req-c04-001',
              trace_id: 'trace-c04-001',
              caller_kind: 'api_key',
              api_key_id: 'key-prod-1',
              api_key_name: '生产应用密钥',
              endpoint: '/v1/images/generations',
              method: 'POST',
              operation: 'generate',
              channel_id: 'chatgpt',
              line_id: 'web',
              model: 'gpt-image-2.6',
              account_id: 'acct-opaque-1',
              account_label: 'user@example.com',
              task_id: 'task-c04-001',
              idempotency_outcome: 'created',
              http_status: 200,
              final_status: 'succeeded',
              task_final_status: 'succeeded',
              error_code: '',
              error_stage: '',
              summary:
                'ok\u0007 Cookie: sid=secret123 Authorization: Bearer sk-leak99999999 proxy=http://alice:topsecret@10.0.0.1:8080 prompt="secret prompt" https://cdn.example.com/a.png?X-Amz-Signature=deadbeef data:image/png;base64,iVBORw0KGgo=',
              started_at_ms: 1735600000000,
              ended_at_ms: 1735600002100,
              duration_ms: 2100,
              requested_count: 1,
              succeeded_count: 1,
              outbound_attempts: 1,
              has_images: true,
              stages_truncated: false,
              snapshot_truncated: false,
            },
          ],
          total: 1,
          page: 2,
          page_size: 200,
          summary: {
            total: 1,
            succeeded: 1,
            partial: 0,
            pending_verification: 0,
            rate_limited: 0,
            failed: 0,
            cancelled: 0,
            unknown: 0,
          },
          capture_health: {
            enqueued: 100,
            flushed: 95,
            dropped_full: 5,
            dropped_write_failed: 0,
            dropped_paused: 0,
            queue_depth: 2,
            queue_capacity: 512,
            degraded: true,
            first_degraded_at_ms: 1735599000000,
            last_degraded_at_ms: 1735600000000,
          },
          console_generation: 7,
          as_of: 1735600005000,
        })
      }
      return jsonResponse({})
    })

    const ds = createRealDataSource(await createAuthenticatedRuntime(fetchMock))
    fetchMock.mockClear()
    capturedUrls.length = 0

    // 1. 疑似凭据 / 内嵌凭据搜索词在发包前直接拒绝（0 出站）
    for (const secretQ of [
      'Bearer sk-secret1234567890',
      'rtok_live_leak_token_01',
      'http://bob:pass123@10.0.0.2:8080',
      'jovemage_session=rawcookie',
    ]) {
      await expect(ds.listCalls!({ q: secretQ })).rejects.toMatchObject({
        kind: 'validation',
        code: 'credential_search_forbidden',
      })
    }
    expect(fetchMock).not.toHaveBeenCalled()

    // 2. 合法参数查询 + 深度响应脱敏
    const res = await ds.listCalls!({
      operation: 'image',
      channel: 'chatgpt',
      line: 'web',
      status: 'succeeded',
      httpStatus: 200,
      minDurationMs: 1000,
      startMs: Date.parse('2026-12-01T00:00:00+08:00'),
      endMs: Date.parse('2026-12-10T23:59:59+08:00'),
      apiKeyId: 'key-prod-1',
      accountId: 'acct-opaque-1',
      q: 'gpt-image-2.6',
      page: 2,
      pageSize: 200,
    })

    expect(capturedUrls).toHaveLength(1)
    const reqUrl = new URL(capturedUrls[0]!, 'http://localhost')
    expect(reqUrl.pathname).toBe('/api/calls')
    expect(reqUrl.searchParams.get('operation')).toBe('image')
    expect(reqUrl.searchParams.get('channel')).toBe('chatgpt')
    expect(reqUrl.searchParams.get('line')).toBe('web')
    expect(reqUrl.searchParams.get('status')).toBe('succeeded')
    expect(reqUrl.searchParams.get('http_status')).toBe('200')
    expect(reqUrl.searchParams.get('min_duration_ms')).toBe('1000')
    expect(reqUrl.searchParams.get('api_key_id')).toBe('key-prod-1')
    expect(reqUrl.searchParams.get('account_id')).toBe('acct-opaque-1')
    expect(reqUrl.searchParams.get('q')).toBe('gpt-image-2.6')
    expect(reqUrl.searchParams.get('page')).toBe('2')
    expect(reqUrl.searchParams.get('page_size')).toBe('200')

    expect(res.captureHealth.degraded).toBe(true)
    expect(res.captureHealth.droppedFull).toBe(5)
    expect(res.items).toHaveLength(1)
    const summary = res.items[0]!.summary
    expect(summary).not.toContain('\u0007')
    expect(summary).not.toContain('secret123')
    expect(summary).not.toContain('sk-leak99999999')
    expect(summary).not.toContain('topsecret')
    expect(summary).not.toContain('deadbeef')
    expect(summary).not.toContain('iVBORw0KGgo=')
  })

  it('getCallDetail 拒绝 callId 错配、conflict_rejected 时 fail-closed 置空 task、剥离敏感头与外链签名图', async () => {
    let mode: 'mismatch' | 'conflict' | 'linked' = 'mismatch'
    const fetchMock = vi.fn(async () => {
      const baseCall = {
        seq_id: 2,
        call_id: mode === 'mismatch' ? 'call-other' : 'call-c04-detail',
        instance_generation: 1,
        request_id: 'req-d1',
        trace_id: 'trace-d1',
        caller_kind: 'api_key',
        api_key_id: 'key-1',
        api_key_name: '主密钥',
        endpoint: '/v1/images/edits',
        method: 'POST',
        operation: 'edit',
        channel_id: 'chatgpt',
        line_id: 'codex',
        model: 'gpt-image-2.6',
        account_id: 'acct-1',
        account_label: 'acct-1',
        task_id: 'task-d1',
        idempotency_outcome: 'created',
        http_status: 200,
        final_status: 'succeeded',
        error_code: '',
        error_stage: '',
        summary: 'ok',
        started_at_ms: 1735600000000,
        ended_at_ms: 1735600001000,
        duration_ms: 1000,
        requested_count: 1,
        succeeded_count: 1,
        outbound_attempts: 1,
        has_images: true,
        stages_truncated: false,
        snapshot_truncated: false,
      }
      return jsonResponse({
        call: baseCall,
        request: {
          headers: {
            'content-type': 'multipart/form-data; boundary=----SecretBoundary123',
            accept: 'application/json',
            'content-length': '512',
            'retry-after': '15',
            authorization: 'Bearer sk-must-drop',
            cookie: 'session=must-drop',
            'x-api-key': 'jm_must_drop',
            'idempotency-key': 'idem-secret-must-drop',
            'x-custom-secret-header': 'custom-val-must-drop',
            'x-request-id': 'req-d1',
            'x-trace-id': 'trace-d1',
          },
          client_category: 'openai-sdk',
          idempotency_key_present: true,
          params: {
            model: 'gpt-image-2.6',
            operation: 'edit',
            input_image_count: 2,
            has_mask: true,
          },
        },
        response: {
          http_status: 200,
          headers: {
            'content-type': 'application/json',
            'set-cookie': 'evil=must-drop',
          },
        },
        trace: {
          spans: [],
          sub_events: [],
          stages_truncated: false,
        },
        meta: {
          proxy_source: 'http://user:pw@10.0.0.1:8080',
          source: 'call_record',
          snapshot_truncated: false,
          stages_truncated: false,
        },
        task_correlation_status:
          mode === 'conflict' ? 'conflict_rejected' : 'linked',
        related_call_ids: ['call-peer-1'],
        task: {
          task_id: 'task-d1',
          status: 'succeeded',
          channel_id: 'chatgpt',
          line_id: 'codex',
          operation: 'edit',
          model: 'gpt-image-2.6',
          execution_duration_ms: 980,
          requested_count: 1,
          succeeded_count: 1,
          pending_verification: false,
          images: [
            {
              rel: '2026-12-30/safe.png',
              url: 'https://signed.external.example/leak.png?X-Amz-Signature=123',
              thumbnail_url: '/image-thumbnails/2026-12-30/safe.png',
            },
          ],
          recovery_events: [],
        },
      })
    })

    const ds = createRealDataSource(await createAuthenticatedRuntime(fetchMock))

    // 1. callId 错配拒绝
    mode = 'mismatch'
    await expect(ds.getCallDetail!('call-c04-detail')).rejects.toMatchObject({
      kind: 'server_error',
      code: 'call_id_mismatch',
    })

    // 2. conflict_rejected 时强制置空 task
    mode = 'conflict'
    const conflictDetail = await ds.getCallDetail!('call-c04-detail')
    expect(conflictDetail.taskCorrelationStatus).toBe('conflict_rejected')
    expect(conflictDetail.task).toBeNull()

    // 3. linked 时剥离敏感头、multipart boundary、代理口令与外链签名图
    mode = 'linked'
    const linkedDetail = await ds.getCallDetail!('call-c04-detail')
    expect(linkedDetail.request.headers['authorization']).toBeUndefined()
    expect(linkedDetail.request.headers['cookie']).toBeUndefined()
    expect(linkedDetail.request.headers['x-api-key']).toBeUndefined()
    expect(linkedDetail.request.headers['idempotency-key']).toBeUndefined()
    expect(
      linkedDetail.request.headers['x-custom-secret-header'],
    ).toBeUndefined()
    expect(linkedDetail.request.headers).toEqual({
      'content-type': 'multipart/form-data',
      accept: 'application/json',
      'content-length': '512',
      'retry-after': '15',
      'x-request-id': 'req-d1',
      'x-trace-id': 'trace-d1',
    })
    expect(linkedDetail.response.headers['set-cookie']).toBeUndefined()
    expect(linkedDetail.meta.proxySource).not.toContain('pw')
    expect(linkedDetail.task?.images[0]?.url).toBe('')
    expect(linkedDetail.task?.images[0]?.thumbnailUrl).toBe(
      '/image-thumbnails/2026-12-30/safe.png',
    )
  })

  it('deleteCalls 强制互斥范围校验、携带 CSRF、畸形响应标记 outcomeUnknown', async () => {
    const calls: Array<{ url: string; csrf: string | null; body: unknown }> = []
    let badResponse = false
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const headers = new Headers(init?.headers)
      calls.push({
        url: String(input),
        csrf: headers.get('X-CSRF-Token'),
        body: init?.body ? JSON.parse(String(init.body)) : null,
      })
      if (badResponse) {
        return jsonResponse({ unexpected: true })
      }
      return jsonResponse({
        removed: 2,
        scope: 'selected',
        untouched_domains: ['image_tasks', 'usage', 'images', 'admin_audit'],
      })
    })

    const ds = createRealDataSource(await createAuthenticatedRuntime(fetchMock))
    calls.length = 0

    // 空范围与互斥冲突本地拦截（0 出站）
    await expect(ds.deleteCalls!({})).rejects.toMatchObject({
      kind: 'validation',
    })
    await expect(
      ds.deleteCalls!({ callIds: ['c1'], beforeMs: 1735600000000 }),
    ).rejects.toMatchObject({
      kind: 'validation',
    })
    expect(calls).toHaveLength(0)

    // 正常按勾选清理
    const res = await ds.deleteCalls!({ callIds: ['call-1', 'call-2'] })
    expect(res).toEqual({
      removed: 2,
      scope: 'selected',
      untouchedDomains: ['image_tasks', 'usage', 'images', 'admin_audit'],
    })
    expect(calls[0]).toEqual({
      url: '/api/calls/delete',
      csrf: 'test-csrf-token',
      body: { call_ids: ['call-1', 'call-2'] },
    })

    // 正常按时间清理
    await ds.deleteCalls!({ beforeMs: 1735500000000 })
    expect(calls[1]?.body).toEqual({ before_ms: 1735500000000 })

    // 写接口响应畸形 → outcomeUnknown=true
    badResponse = true
    await expect(
      ds.deleteCalls!({ callIds: ['call-3'] }),
    ).rejects.toMatchObject({
      outcomeUnknown: true,
    })
  })

  it('W3：诊断脱敏严格白名单头、/ 开头与 Base64URL 长串、转义引号/无引号多词 prompt 与裸 token=', async () => {
    const leadingSlashB64 = `/9j/${'A'.repeat(68)}==`
    const base64UrlBlob = `${'aB0_-cD1'.repeat(9)}=`
    const fetchMock = vi.fn(async () =>
      jsonResponse({
        items: [
          {
            seq_id: 9,
            call_id: 'call-w3-redact',
            instance_generation: 1,
            request_id: 'req-w3',
            trace_id: 'trace-w3',
            caller_kind: 'api_key',
            api_key_id: 'key-1',
            api_key_name: '测试密钥',
            endpoint: '/v1/images/generations',
            method: 'POST',
            operation: 'generate',
            channel_id: 'chatgpt',
            line_id: 'web',
            model: 'gpt-image-2.6',
            account_id: 'acct-1',
            account_label: 'acct-1',
            task_id: '',
            idempotency_outcome: 'none',
            http_status: 400,
            final_status: 'failed',
            error_code: 'bad_request',
            error_stage: 'ingress',
            summary: `escaped prompt="draw a \\"topsecret\\" dragon" unquoted prompt=draw a hidden castle in sky, token=bareSecretToken999 token: bareColonTok888 ${leadingSlashB64} img=${leadingSlashB64} urlb64=${base64UrlBlob}`,
            started_at_ms: 1735600000000,
            ended_at_ms: 1735600000500,
            duration_ms: 500,
            requested_count: 1,
            succeeded_count: 0,
            outbound_attempts: 0,
            has_images: false,
            stages_truncated: false,
            snapshot_truncated: false,
          },
        ],
        total: 1,
        page: 1,
        page_size: 50,
        summary: {
          total: 1,
          succeeded: 0,
          partial: 0,
          pending_verification: 0,
          rate_limited: 0,
          failed: 1,
          cancelled: 0,
          unknown: 0,
        },
        capture_health: {
          enqueued: 1,
          flushed: 1,
          dropped_full: 0,
          dropped_write_failed: 0,
          dropped_paused: 0,
          queue_depth: 0,
          queue_capacity: 512,
          degraded: false,
        },
        console_generation: 1,
        as_of: 1735600001000,
      }),
    )

    const ds = createRealDataSource(await createAuthenticatedRuntime(fetchMock))
    const res = await ds.listCalls!({ page: 1, pageSize: 50 })
    const summary = res.items[0]!.summary

    for (const leaked of [
      'topsecret',
      'dragon',
      'hidden castle',
      'bareSecretToken999',
      'bareColonTok888',
      '/9j/AAAA',
      'aB0_-cD1',
    ]) {
      expect(summary).not.toContain(leaked)
    }
    expect(summary).toContain('prompt=[REDACTED]')
    expect(summary).toContain('[AUTH_REDACTED]')
    expect(summary).toContain('[BASE64_REDACTED]')
  })

  it('C05 独立存储管理：getStorageInfo / testWebdavNode / listMediaSyncJobs / get&updateImageStorageSettings（单域白名单 patch、剥离旧 webdav_* 与 has_password、解析 operationId）', async () => {
    const sentRequests: Array<{
      method: string
      url: string
      body?: Record<string, unknown>
    }> = []

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      const parsedBody =
        typeof init?.body === 'string' && init.body.trim().length > 0
          ? (JSON.parse(init.body) as Record<string, unknown>)
          : undefined
      sentRequests.push({ method, url, body: parsedBody })

      if (url === '/api/storage/info' && method === 'GET') {
        return jsonResponse({
          backend: { type: 'postgres' },
          health: {
            ok: true,
            status: 'healthy',
            schema_version: 5,
            server_version: 'PostgreSQL 16.4',
            business_storage_ready: true,
            maintenance: false,
            pool: {
              open_connections: 12,
              in_use: 3,
              idle: 9,
              max_open_connections: 50,
            },
          },
        })
      }

      if (url === '/api/storage/webdav/test' && method === 'POST') {
        return jsonResponse({
          ok: false,
          status_code: 401,
          root_exists: false,
          latency_ms: 42,
          message:
            'unauthorized against https://admin:supersecret@dav.example.com/dav',
        })
      }

      if (url.startsWith('/api/images/sync/jobs') && method === 'GET') {
        return jsonResponse({
          items: [
            {
              job_id: 'job-051',
              rel: '2026-12-30/p2.png',
              node_id: 'wd-main',
              source_kind: 'staging',
              batch_id: 'batch-b',
              status: 'paused_node_disabled',
              attempts: 1,
              max_attempts: 5,
              last_error: 'dial failed https://u:pw@dav.example.com/x',
              created_at: 1735600000,
              updated_at: 1735600100,
            },
          ],
          total: 65,
          page: 2,
          page_size: 50,
          has_more: false,
          summary: {
            total: 65,
            pending: 2,
            running: 0,
            cleanup_staging: 0,
            succeeded: 10,
            failed: 51,
            paused_node_disabled: 2,
          },
          batches: [
            {
              batch_id: 'batch-b',
              node_id: 'wd-main',
              total: 40,
              pending: 2,
              succeeded: 10,
              failed: 26,
              paused_node_disabled: 2,
              latest_updated_at: 1735600100,
            },
          ],
        })
      }

      if (url === '/api/settings' && method === 'GET') {
        return jsonResponse({
          generation: 11,
          config: {
            proxy: 'http://keep-proxy.example:8080',
            fallback_proxy: 'direct',
            backup: { r2_bucket: 'keep-bucket' },
            image_storage: {
              mode: 'both',
              enabled: true,
              default_node_id: 'wd-main',
              public_base_url: 'https://img.example.com',
              local_retention_days: 15,
              webdav_retention_days: 30,
              thumbnail_retention_days: 7,
              webdav_auto_cleanup: false,
              nodes: [
                {
                  id: 'wd-main',
                  name: '主 WebDAV',
                  url: 'https://dav.example.com/dav',
                  root_path: 'jovemage/images',
                  username: 'alice',
                  password: 'LEAKED_IF_NOT_STRIPPED',
                  has_password: true,
                  enabled: true,
                },
              ],
            },
          },
        })
      }

      if (url === '/api/settings' && method === 'POST') {
        return jsonResponse({
          generation: 12,
          previous_generation: 11,
          apply_mode: 'hot',
          idempotent: false,
          degraded: false,
          config: {
            image_storage: {
              mode: 'local',
              enabled: false,
              default_node_id: 'wd-main',
              public_base_url: '',
              local_retention_days: 30,
              webdav_retention_days: 0,
              thumbnail_retention_days: 15,
              webdav_auto_cleanup: false,
              nodes: [
                {
                  id: 'wd-main',
                  name: '主 WebDAV',
                  url: 'https://dav.example.com/dav',
                  root_path: 'jovemage/images',
                  username: 'alice',
                  has_password: true,
                  enabled: true,
                },
              ],
            },
          },
        })
      }

      if (url === '/api/images/sync/history' && method === 'POST') {
        return jsonResponse({
          ok: true,
          batch_id: 'batch-hist-1',
          node_id: 'wd-main',
          scanned: 100,
          enqueued: 25,
          skipped_already_synced: 50,
          skipped_already_queued: 5,
          skipped_no_local: 10,
          skipped_unowned: 2,
          skipped_expired: 3,
          skipped_other_node: 5,
          operation_id: 'op_sync_hist_001',
        })
      }

      if (url === '/api/images/sync/retry' && method === 'POST') {
        return jsonResponse({
          ok: true,
          retried: 3,
          operation_id: 'op_sync_retry_002',
        })
      }

      return jsonResponse({})
    })

    const ds = createRealDataSource(await createAuthenticatedRuntime(fetchMock))

    // 1. getStorageInfo
    const info = await ds.getStorageInfo!()
    expect(info.backendType).toBe('postgres')
    expect(info.ok).toBe(true)
    expect(info.schemaVersion).toBe(5)
    expect(info.pool).toMatchObject({
      openConnections: 12,
      inUse: 3,
      idle: 9,
      maxOpenConnections: 50,
    })

    // 2. testWebdavNode：哨兵密码不发出、返回 message 脱敏
    const testRes = await ds.testWebdavNode!({
      nodeId: 'wd-main',
      url: 'https://dav.example.com/dav/',
      rootPath: '/jovemage/images/',
      username: 'alice',
      password: '********',
    })
    expect(testRes.ok).toBe(false)
    expect(testRes.statusCode).toBe(401)
    expect(testRes.message).not.toContain('supersecret')
    const testReq = sentRequests.find((r) => r.url === '/api/storage/webdav/test')
    expect(testReq?.body).toEqual({
      node_id: 'wd-main',
      url: 'https://dav.example.com/dav',
      root_path: 'jovemage/images',
      username: 'alice',
    })
    expect(testReq?.body).not.toHaveProperty('password')

    // 3. listMediaSyncJobs：支持 >50 分页、batches、rel+node_id、脱敏 lastError、阻断凭据搜索
    await expect(
      ds.listMediaSyncJobs!({ q: 'eyJhbGciOiJIUzI1NiJ9.payload.sig' }),
    ).rejects.toMatchObject({ code: 'credential_search_forbidden' })

    const jobsRes = await ds.listMediaSyncJobs!({
      status: 'failed',
      nodeId: 'wd-main',
      batchId: 'batch-b',
      rel: '2026-12-30/p2.png',
      sourceKind: 'staging',
      page: 2,
      pageSize: 50,
    })
    expect(jobsRes.total).toBe(65)
    expect(jobsRes.page).toBe(2)
    expect(jobsRes.summary.failed).toBe(51)
    expect(jobsRes.summary.pausedNodeDisabled).toBe(2)
    expect(jobsRes.batches).toHaveLength(1)
    expect(jobsRes.items[0]!.lastError).not.toContain('u:pw')

    // 4. getImageStorageSettings：彻底剔除服务端意外下发的明文 password
    const imgSettings = await ds.getImageStorageSettings!()
    expect(imgSettings.generation).toBe(11)
    expect(imgSettings.nodes[0]!.hasPassword).toBe(true)
    expect(JSON.stringify(imgSettings)).not.toContain('LEAKED_IF_NOT_STRIPPED')

    // 5. updateImageStorageSettings：仅发送 { patch: { image_storage }, expected_generation, idempotency_key }，
    //    绝不夹带 proxy / fallback_proxy / backup / 5 个旧 webdav_* 顶层键 / has_password / 哨兵密码
    const updated = await ds.updateImageStorageSettings!({
      mode: 'local',
      enabled: false,
      defaultNodeId: 'wd-main',
      publicBaseUrl: '',
      localRetentionDays: 30,
      webdavRetentionDays: 0,
      thumbnailRetentionDays: 15,
      webdavAutoCleanup: false,
      nodes: [
        {
          id: 'wd-main',
          name: '主 WebDAV',
          url: 'https://dav.example.com/dav/',
          rootPath: '/jovemage/images/',
          username: 'alice',
          password: '[REDACTED]',
          enabled: true,
        },
      ],
      expectedGeneration: 11,
      idempotencyKey: 'idem-storage-1',
    })
    expect(updated.generation).toBe(12)

    const settingsPost = sentRequests.find(
      (r) => r.url === '/api/settings' && r.method === 'POST',
    )
    expect(settingsPost?.body).toEqual({
      patch: {
        image_storage: {
          mode: 'local',
          enabled: false,
          default_node_id: 'wd-main',
          public_base_url: '',
          local_retention_days: 30,
          webdav_retention_days: 0,
          thumbnail_retention_days: 15,
          webdav_auto_cleanup: false,
          nodes: [
            {
              id: 'wd-main',
              name: '主 WebDAV',
              url: 'https://dav.example.com/dav',
              root_path: 'jovemage/images',
              username: 'alice',
              enabled: true,
            },
          ],
        },
      },
      expected_generation: 11,
      idempotency_key: 'idem-storage-1',
    })
    const patchObj = settingsPost?.body?.patch as Record<string, unknown>
    expect(Object.keys(patchObj)).toEqual(['image_storage'])
    const imgPatch = patchObj.image_storage as Record<string, unknown>
    for (const legacyKey of [
      'webdav_url',
      'webdav_root_path',
      'webdav_username',
      'webdav_password',
      'has_webdav_password',
    ]) {
      expect(imgPatch).not.toHaveProperty(legacyKey)
    }
    const wireNode = (imgPatch.nodes as Record<string, unknown>[])[0]!
    expect(wireNode).not.toHaveProperty('has_password')
    expect(wireNode).not.toHaveProperty('password')

    // 6. startStorageSyncHistory & retryStorageSync 解析可选 operation_id -> operationId
    const histRes = await ds.startStorageSyncHistory!({ nodeId: 'wd-main' })
    expect(histRes.operationId).toBe('op_sync_hist_001')

    const retryRes = await ds.retryStorageSync!({
      mode: 'jobs',
      jobIds: ['job-1', 'job-2'],
    })
    expect(retryRes.operationId).toBe('op_sync_retry_002')
  })

  it('C07 备份恢复数据源与受保护下载：覆盖列表、创建/上传、预检、恢复、二进制/JSON 分离与 R2 单域留空沿用', async () => {
    const sent: Array<{
      method: string
      url: string
      contentType: string | null
      isFormData: boolean
      body?: Record<string, unknown>
    }> = []

    const runtime = await createAuthenticatedRuntime(async (input, init) => {
      const url = String(input)
      const method = (init?.method ?? 'GET').toUpperCase()
      const headers = new Headers(init?.headers)
      const isFormData =
        typeof FormData !== 'undefined' && init?.body instanceof FormData
      const parsedBody =
        typeof init?.body === 'string' && init.body.trim().length > 0
          ? (JSON.parse(init.body) as Record<string, unknown>)
          : undefined
      sent.push({
        method,
        url,
        contentType: headers.get('Content-Type'),
        isFormData,
        body: parsedBody,
      })

      if (url === '/api/backups' && method === 'GET') {
        return jsonResponse({
          items: [
            {
              id: 'bak-20261230-01',
              file_name: 'bak-20261230-01.zip.age',
              format_version: 'jovemage-v3',
              created_at: '2026-12-30T08:00:00Z',
              app_version: '1.0.0',
              schema_version: 6,
              source_backend: 'sqlite',
              mode: 'full',
              include_images: true,
              encrypted: true,
              size_bytes: 20480,
              file_count: 14,
              domain_counts: { accounts: 5, auth_keys: 2 },
              domains: ['accounts', 'auth_keys'],
              sha256: 'abc123def456',
              is_safety_snapshot: false,
            },
          ],
          total: 1,
          format_version: 'jovemage-v3',
          mode: 'logic',
        })
      }

      if (url === '/api/backups' && method === 'POST') {
        return jsonResponse({
          ok: true,
          format_version: 'jovemage-v3',
          operation_id: 'op_bak_create_01',
          item: {
            id: 'bak-20261230-02',
            file_name: 'bak-20261230-02.zip.age',
            format_version: 'jovemage-v3',
            created_at: '2026-12-30T09:00:00Z',
            include_images: true,
            encrypted: true,
            size_bytes: 4096,
            domains: ['accounts'],
          },
        })
      }

      if (url === '/api/backups/upload' && method === 'POST') {
        return jsonResponse({
          ok: true,
          operation_id: 'op_bak_upload_01',
          item: {
            id: 'bak-uploaded-01',
            file_name: 'bak-uploaded-01.zip',
            format_version: 'jovemage-v3',
            created_at: '2026-12-30T09:10:00Z',
            include_images: false,
            encrypted: false,
            size_bytes: 1024,
            domains: ['accounts'],
          },
        })
      }

      if (url === '/api/backups/inspect' && method === 'POST') {
        return jsonResponse({
          ok: true,
          archive_sha256: 'deadbeef0123456789',
          target_instance_id: 'inst-target-01',
          target_is_blank: false,
          encrypted: true,
          manifest: {
            format_version: 'jovemage-v3',
            backup_id: 'bak-20261230-01',
            created_at: '2026-12-30T08:00:00Z',
            app_version: '1.0.0',
            schema_version: 6,
            source_backend: 'sqlite',
            mode: 'full',
            include_images: true,
            domain_counts: { accounts: 5 },
          },
          warnings: ['原地覆盖恢复将先创建安全快照'],
          impact_summary: {
            target_backend: 'sqlite',
            overwrite_required: true,
            will_create_safety_snapshot: true,
          },
          operation_id: 'op_bak_inspect_01',
        })
      }

      if (url === '/api/backups/restore' && method === 'POST') {
        return jsonResponse({
          ok: true,
          backup_id: 'bak-20261230-01',
          format_version: 'jovemage-v3',
          created_at: '2026-12-30T08:00:00Z',
          app_version: '1.0.0',
          mode: 'full',
          include_images: true,
          encrypted: true,
          source_backend: 'sqlite',
          target_backend: 'sqlite',
          target_instance_id: 'inst-target-01',
          was_blank_target: false,
          archive_sha256: 'deadbeef0123456789',
          safety_snapshot_id: 'safety-01',
          safety_snapshot_file: 'safety-01.zip',
          restored_counts: { accounts: 5 },
          local_images_available: 3,
          local_images_missing: 0,
          operation_id: 'op_bak_restore_linked_02',
        })
      }

      if (url === '/api/backups/bak-ok.zip/download' && method === 'GET') {
        return new Response(new Uint8Array([0x50, 0x4b, 0x03, 0x04, 0xaa]), {
          status: 200,
          headers: {
            'Content-Type': 'application/zip',
            'Content-Disposition': 'attachment; filename="bak-ok.zip"',
            'Content-Length': '5',
            'Cache-Control': 'no-store',
          },
        })
      }

      if (url === '/api/backups/bak-missing.zip/download' && method === 'GET') {
        return new Response(
          JSON.stringify({
            detail: { code: 'backup_not_found', error: 'missing' },
          }),
          {
            status: 404,
            headers: { 'Content-Type': 'application/json' },
          },
        )
      }

      if (url === '/api/backups/bak-json200.zip/download' && method === 'GET') {
        return new Response(
          JSON.stringify({ detail: { code: 'backup_download_failed' } }),
          {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          },
        )
      }

      if (url === '/api/backups/bak-trunc.zip/download' && method === 'GET') {
        return new Response(new Uint8Array([0x50, 0x4b]), {
          status: 200,
          headers: {
            'Content-Type': 'application/zip',
            'Content-Length': '1024',
          },
        })
      }

      if (url === '/api/backups/bak-text200.zip/download' && method === 'GET') {
        return new Response('reverse proxy error page', {
          status: 200,
          headers: {
            'Content-Type': 'text/plain; charset=utf-8',
          },
        })
      }

      if (url === '/api/settings' && method === 'GET') {
        return jsonResponse({
          generation: 15,
          config: {
            backup: {
              enabled: true,
              provider: 'cloudflare_r2',
              account_id: 'cf-acc-01',
              access_key_id: '[REDACTED]',
              has_access_key_id: true,
              has_secret_access_key: true,
              bucket: 'jm-bak',
              prefix: 'daily',
              interval_minutes: 360,
              rotation_keep: 10,
              encrypt: true,
              has_passphrase: true,
              include: {
                config: true,
                logs: true,
                dashboard_metrics: true,
                image_tasks: true,
                accounts_snapshot: true,
                auth_keys_snapshot: true,
                images: false,
              },
            },
          },
        })
      }

      if (url === '/api/settings' && method === 'POST') {
        return jsonResponse({
          generation: 16,
          previous_generation: 15,
          apply_mode: 'hot',
          idempotent: false,
          degraded: false,
          config: {
            backup: {
              enabled: true,
              provider: 'cloudflare_r2',
              account_id: 'cf-acc-01',
              access_key_id: '',
              has_access_key_id: true,
              has_secret_access_key: true,
              bucket: 'jm-bak',
              prefix: 'daily',
              interval_minutes: 120,
              rotation_keep: 7,
              encrypt: true,
              has_passphrase: true,
              include: {
                config: true,
                logs: true,
                dashboard_metrics: true,
                image_tasks: true,
                accounts_snapshot: true,
                auth_keys_snapshot: true,
                images: false,
              },
            },
          },
        })
      }

      throw new Error(`unexpected ${method} ${url}`)
    })

    const ds = createRealDataSource(runtime)

    // 1. 列表、创建与口令原值保护
    const list = await ds.listBackups!()
    expect(list.total).toBe(1)
    expect(list.items[0]!.encrypted).toBe(true)

    await expect(
      ds.createBackup!({
        includeImages: false,
        encrypt: false,
        passphrase: 'should-reject',
      }),
    ).rejects.toMatchObject({ code: 'validation_error' })

    const created = await ds.createBackup!({
      includeImages: true,
      encrypt: true,
      passphrase: '  raw pass  ',
      confirmPassphrase: '  raw pass  ',
    })
    expect(created.operationId).toBe('op_bak_create_01')
    expect(
      sent.find((r) => r.url === '/api/backups' && r.method === 'POST')?.body,
    ).toEqual({
      include_images: true,
      encrypt: true,
      passphrase: '  raw pass  ',
      confirm_passphrase: '  raw pass  ',
    })

    // 2. FormData 上传：不手设 Content-Type
    const fakeFile = new File([new Uint8Array([1, 2, 3, 4])], 'upload.zip', {
      type: 'application/zip',
    })
    const uploaded = await ds.uploadBackup!(fakeFile)
    expect(uploaded.operationId).toBe('op_bak_upload_01')
    const uploadReq = sent.find((r) => r.url === '/api/backups/upload')
    expect(uploadReq?.isFormData).toBe(true)
    expect(uploadReq?.contentType).toBeNull()

    // 3. 预检与恢复（带绑定摘要与实例 ID）
    const preview = await ds.inspectBackup!({
      id: 'bak-20261230-01',
      passphrase: '  raw pass  ',
    })
    expect(preview.archiveSha256).toBe('deadbeef0123456789')
    expect(preview.operationId).toBe('op_bak_inspect_01')

    const restored = await ds.restoreBackup!({
      id: 'bak-20261230-01',
      passphrase: '  raw pass  ',
      confirmOverwrite: true,
      expectedArchiveSha256: preview.archiveSha256,
      expectedInstanceId: preview.targetInstanceId,
    })
    expect(restored.operationId).toBe('op_bak_restore_linked_02')
    expect(restored.safetySnapshotFile).toBe('safety-01.zip')

    // 4. 受保护下载：二进制成功 vs 路径非法 vs 404 JSON vs 200 JSON 冒充 vs Content-Length 截断
    await expect(ds.downloadBackup!('../evil.zip')).rejects.toMatchObject({
      code: 'archive_security_violation',
    })
    const dl = await ds.downloadBackup!('bak-ok.zip')
    expect(dl.fileName).toBe('bak-ok.zip')
    expect(dl.sizeBytes).toBe(5)

    await expect(ds.downloadBackup!('bak-missing.zip')).rejects.toMatchObject({
      status: 404,
      code: 'backup_not_found',
    })
    await expect(ds.downloadBackup!('bak-json200.zip')).rejects.toMatchObject({
      code: 'backup_download_failed',
    })
    await expect(ds.downloadBackup!('bak-trunc.zip')).rejects.toMatchObject({
      code: 'backup_download_interrupted',
    })
    await expect(ds.downloadBackup!('bak-text200.zip')).rejects.toMatchObject({
      code: 'unexpected_download_content_type',
    })

    // 5. R2 配置单域读写：access_key_id 脱敏按 hasAccessKeyId 建模、留空沿用、拒绝哨兵与纯空白
    const bakSettings = await ds.getBackupSettings!()
    expect(bakSettings.generation).toBe(15)
    expect(bakSettings.config.accessKeyId).toBe('')
    expect(bakSettings.config.hasAccessKeyId).toBe(true)
    expect(bakSettings.config.hasSecretAccessKey).toBe(true)
    expect(bakSettings.config.hasPassphrase).toBe(true)

    await expect(
      ds.updateBackupSettings!({
        backup: {
          ...bakSettings.config,
          secretAccessKey: '  ********  ',
        },
        expectedGeneration: 15,
      }),
    ).rejects.toMatchObject({ code: 'masked_value_requires_full_replacement' })

    await expect(
      ds.updateBackupSettings!({
        backup: {
          ...bakSettings.config,
          accessKeyId: '[REDACTED]',
        },
        expectedGeneration: 15,
      }),
    ).rejects.toMatchObject({ code: 'masked_value_requires_full_replacement' })

    await expect(
      ds.updateBackupSettings!({
        backup: {
          ...bakSettings.config,
          passphrase: '   ',
        },
        expectedGeneration: 15,
      }),
    ).rejects.toMatchObject({ code: 'validation_error' })

    const updatedBak = await ds.updateBackupSettings!({
      backup: {
        ...bakSettings.config,
        intervalMinutes: 120,
        rotationKeep: 7,
        accessKeyId: '',
        secretAccessKey: '',
        passphrase: '',
      },
      expectedGeneration: 15,
      idempotencyKey: 'idem-bak-cfg-1',
    })
    expect(updatedBak.generation).toBe(16)
    const bakPost = sent.find(
      (r) => r.url === '/api/settings' && r.method === 'POST',
    )
    expect(Object.keys((bakPost?.body?.patch as Record<string, unknown>) ?? {})).toEqual([
      'backup',
    ])
    expect(
      (bakPost?.body?.patch as { backup: Record<string, unknown> }).backup,
    ).toMatchObject({
      access_key_id: '',
      has_access_key_id: true,
      secret_access_key: '',
      has_secret_access_key: true,
      passphrase: '',
      has_passphrase: true,
      interval_minutes: 120,
      rotation_keep: 7,
    })
  })
})

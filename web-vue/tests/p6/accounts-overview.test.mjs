import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { registerHooks } from 'node:module'
import { createRenderer, h, nextTick, ref } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { parse as parseSfc, compileTemplate } from '@vue/compiler-sfc'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const webVueRoot = path.resolve(__dirname, '../..')
const srcRoot = path.join(webVueRoot, 'src')

const recordedGetCalls = []
let nextGetResponder = async () => ({})

globalThis.__P6_MOCK_API_CLIENT__ = {
  get: async (url, config) => {
    recordedGetCalls.push({ url, config })
    return nextGetResponder(url, config)
  },
  post: async () => ({}),
  delete: async () => ({}),
  request: async () => ({}),
}

const MOCK_CLIENT_URL = 'p6mock:///api-client'

function resolveTsFile(candidateBase) {
  if (fs.existsSync(candidateBase) && fs.statSync(candidateBase).isFile()) {
    return pathToFileURL(candidateBase).href
  }
  for (const ext of ['.ts', '.js', '.mjs']) {
    const withExt = `${candidateBase}${ext}`
    if (fs.existsSync(withExt) && fs.statSync(withExt).isFile()) {
      return pathToFileURL(withExt).href
    }
  }
  return null
}

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === './client' || specifier === '@/api/client') {
      return { url: MOCK_CLIENT_URL, shortCircuit: true }
    }
    if (specifier.startsWith('@/')) {
      const target = path.join(srcRoot, specifier.slice(2))
      const resolvedUrl = resolveTsFile(target)
      if (resolvedUrl) {
        return { url: resolvedUrl, shortCircuit: true }
      }
    }
    if (
      (specifier.startsWith('./') || specifier.startsWith('../'))
      && context.parentURL?.startsWith('file://')
      && !/\.[a-z0-9]+$/i.test(specifier)
    ) {
      const parentDir = path.dirname(fileURLToPath(context.parentURL))
      const resolvedUrl = resolveTsFile(path.resolve(parentDir, specifier))
      if (resolvedUrl) {
        return { url: resolvedUrl, shortCircuit: true }
      }
    }
    return nextResolve(specifier, context)
  },
  load(url, context, nextLoad) {
    if (url === MOCK_CLIENT_URL) {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export default globalThis.__P6_MOCK_API_CLIENT__;',
      }
    }
    return nextLoad(url, context)
  },
})

const viewUtils = await import('../../src/views/accounts/viewUtils.ts')
const statsMod = await import('../../src/api/stats.ts')
const accountsMod = await import('../../src/api/accounts.ts')
const channelsMod = await import('../../src/config/channels.ts')
const targetMod = await import('../../src/router/target.ts')
const listQueryMod = await import('../../src/views/accounts/useAccountListQuery.ts')
const bulkActionsMod = await import('../../src/views/accounts/useAccountBulkActions.ts')
const globalActionsMod = await import('../../src/views/accounts/useAccountGlobalActions.ts')
const unsavedMod = await import('../../src/composables/useUnsavedGuard.ts')

const headlessRenderer = createRenderer({
  patchProp() {},
  insert() {},
  remove() {},
  createElement: (tag) => ({ tag }),
  createText: (text) => ({ text }),
  createComment: (text) => ({ comment: text }),
  setText() {},
  setElementText() {},
  parentNode: () => null,
  nextSibling: () => null,
})

async function flushAsync(ms = 20) {
  await new Promise((r) => setTimeout(r, ms))
  await nextTick()
  await new Promise((r) => setTimeout(r, ms))
  await nextTick()
}

function baseAccount(overrides = {}) {
  return {
    id: 'acc-1',
    name: 'acc-1',
    cookie: '',
    snlm0e: '',
    push_id: '',
    enabled: true,
    status: 'ready',
    backend_status: '正常',
    source_type: 'web',
    channel_id: 'chatgpt',
    lanes: ['fast', 'thinking', 'pro'],
    model_ids: { fast: '', thinking: '', pro: '' },
    failure_count: 0,
    success_count: 0,
    last_error: '',
    last_used_at: 0,
    created_at: 0,
    updated_at: 0,
    ...overrides,
  }
}

test('viewUtils prioritizes backend effective_status & reason_code and distinguishes 账号待验证', () => {
  // 1. 后端 effective_status=limited + account_verification_required 优先于旧 status=ready
  const verAcc = baseAccount({
    effective_status: 'limited',
    reason_code: 'account_verification_required',
    verification_required: true,
    verification_reason: 'cf challenge',
  })
  assert.equal(viewUtils.statusCategory(verAcc), 'limited')
  assert.equal(viewUtils.statusText(verAcc), '账号待验证')
  assert.notEqual(viewUtils.statusText(verAcc), '待核验')
  assert.match(viewUtils.accountCooldownSummary(verAcc), /账号待验证/)
  assert.equal(viewUtils.hasAccountCooldown(verAcc), true)

  // 2. 生图冷却 / 上传冷却 / 积分不足 / 额度耗尽 / 禁用 / 不完整
  assert.equal(
    viewUtils.statusText(baseAccount({ effective_status: 'limited', reason_code: 'image_cooldown' })),
    '生图冷却',
  )
  assert.equal(
    viewUtils.statusText(baseAccount({ effective_status: 'limited', reason_code: 'upload_cooldown' })),
    '上传冷却',
  )
  assert.equal(
    viewUtils.statusText(baseAccount({ effective_status: 'limited', reason_code: 'credits_insufficient' })),
    '积分不足',
  )
  assert.equal(
    viewUtils.statusText(baseAccount({ effective_status: 'limited', reason_code: 'quota_exhausted' })),
    '额度耗尽',
  )
  assert.equal(
    viewUtils.statusCategory(baseAccount({ effective_status: 'disabled', reason_code: 'account_disabled', enabled: true })),
    'disabled',
  )
  assert.equal(
    viewUtils.statusText(baseAccount({ effective_status: 'abnormal', reason_code: 'account_incomplete' })),
    '不完整',
  )

  // 3. 后端明确返回 normal（例如冷却已到期）时覆盖旧本地判断
  const recovered = baseAccount({
    effective_status: 'normal',
    reason_code: 'normal',
    backend_status: '限流',
  })
  assert.equal(viewUtils.statusCategory(recovered), 'normal')
  assert.equal(viewUtils.statusText(recovered), '正常')

  // 4. 缺失 effective_status 时平滑回退旧逻辑，且仍使用「账号待验证」文案
  const legacyVer = baseAccount({ verification_required: true })
  assert.equal(viewUtils.statusCategory(legacyVer), 'limited')
  assert.equal(viewUtils.statusText(legacyVer), '账号待验证')
})

test('statsApi.overview uses /api/accounts/summary (>1000 accounts), separates units, and never fakes 0 on failure', async () => {
  statsMod.resetAccountsSummaryState()
  recordedGetCalls.length = 0

  nextGetResponder = async (url) => {
    if (url === '/api/accounts/summary') {
      return {
        as_of: '2026-12-28T10:00:00Z',
        total: 1205,
        by_status: { normal: 1100, limited: 60, abnormal: 30, disabled: 15 },
        by_channel: {
          chatgpt: {
            channel_id: 'chatgpt',
            meter: 'quota',
            total: 800,
            by_status: { normal: 750, limited: 25, abnormal: 15, disabled: 10 },
            quota_total: 3200,
            unlimited_quota_count: 5,
            unknown_quota_count: 12,
          },
          vivify: {
            channel_id: 'vivify',
            meter: 'credits',
            total: 205,
            by_status: { normal: 180, limited: 15, abnormal: 8, disabled: 2 },
            credits_total: 4500,
            unknown_quota_count: 3,
          },
          igly: {
            channel_id: 'igly',
            meter: 'credits',
            total: 200,
            by_status: { normal: 170, limited: 20, abnormal: 7, disabled: 3 },
            credits_total: 1800,
            unknown_quota_count: 1,
          },
        },
        total_quota: 3200,
        total_credits: 6300,
        unlimited_quota_count: 5,
        unknown_quota_count: 16,
      }
    }
    if (url === '/api/channels') {
      return {
        channels: [
          { id: 'chatgpt', name: 'ChatGPT', enabled: true, meter_kind: 'quota', account_count: 999, normal_count: 999 },
          { id: 'vivify', name: 'Vivify', enabled: true, meter_kind: 'credits', account_count: 10, credits_total: 99999 },
          { id: 'igly', name: 'igly', enabled: true, meter_kind: 'credits', account_count: 10, credits_total: 99999 },
        ],
      }
    }
    return { items: [], total: 0 }
  }

  const overview = await statsMod.statsApi.overview('24h')

  // 绝不再调用 /api/accounts 分页推算
  assert.equal(recordedGetCalls.some((c) => c.url === '/api/accounts'), false)
  assert.equal(recordedGetCalls.some((c) => c.url === '/api/accounts/summary'), true)

  assert.equal(overview.accounts_summary_error, false)
  assert.equal(overview.accounts_as_of, '2026-12-28T10:00:00Z')
  assert.equal(overview.total_accounts, 1205)
  assert.equal(overview.active_accounts, 1100)
  assert.equal(overview.rate_limited_accounts, 60)
  assert.equal(overview.abnormal_accounts, 30)
  assert.equal(overview.disabled_accounts, 15)
  // quota 与 credits 单位分离，且不被 /api/channels 旧值覆盖
  assert.equal(overview.total_quota, 3200)
  assert.equal(overview.total_credits, 6300)
  assert.equal(overview.channel_quotas?.chatgpt?.value, 3200)
  assert.equal(overview.channel_quotas?.chatgpt?.meter, 'quota')
  assert.equal(overview.channel_quotas?.chatgpt?.unlimited, 5)
  assert.equal(overview.channel_quotas?.vivify?.value, 4500)
  assert.equal(overview.channel_quotas?.vivify?.meter, 'credits')
  assert.equal(overview.channel_quotas?.igly?.value, 1800)
  assert.equal(overview.channel_quotas?.igly?.meter, 'credits')

  const state = statsMod.useAccountsSummaryState()
  assert.equal(state.value.error, false)
  assert.equal(state.value.asOf, '2026-12-28T10:00:00Z')
  assert.equal(state.value.summary?.total, 1205)

  // 读取失败场景：必须显式置 accounts_summary_error=true，绝不回落 /api/channels 伪造数字或泄露 DSN
  recordedGetCalls.length = 0
  nextGetResponder = async (url) => {
    if (url === '/api/accounts/summary') {
      throw {
        response: {
          status: 503,
          data: { detail: { code: 'accounts_read_failed', error: 'dial postgres://admin:secret@db.internal/jm' } },
        },
      }
    }
    if (url === '/api/channels') {
      return {
        channels: [
          { id: 'chatgpt', name: 'ChatGPT', enabled: true, meter_kind: 'quota', account_count: 50, normal_count: 50 },
        ],
      }
    }
    return { items: [], total: 0 }
  }

  const failedOverview = await statsMod.statsApi.overview('24h')
  assert.equal(failedOverview.accounts_summary_error, true)
  assert.ok(failedOverview.accounts_summary_error_message)
  assert.equal(failedOverview.accounts_summary_error_message.includes('secret'), false)
  assert.equal(failedOverview.accounts_summary_error_message.includes('postgres://'), false)
  assert.equal(state.value.error, true)
  assert.equal(state.value.summary, null)
  assert.equal(state.value.asOf, '')

  // 重试成功后恢复
  nextGetResponder = async () => ({
    as_of: '2026-12-28T10:05:00Z',
    total: 3,
    by_status: { normal: 3, limited: 0, abnormal: 0, disabled: 0 },
    by_channel: {},
    total_quota: 30,
    total_credits: 0,
    unlimited_quota_count: 0,
    unknown_quota_count: 0,
  })
  const refreshed = await statsMod.statsApi.refreshAccountsSummary()
  assert.equal(refreshed.error, false)
  assert.equal(refreshed.asOf, '2026-12-28T10:05:00Z')
  assert.equal(refreshed.summary?.total, 3)
})

test('accountsApi.list & fetchAccountIds enforce status_mode=effective and map effective_status/reason_code', async () => {
  recordedGetCalls.length = 0
  nextGetResponder = async (url) => {
    if (url === '/api/accounts') {
      return {
        as_of: '2026-12-28T10:00:00Z',
        total: 1,
        all_total: 5,
        page: 1,
        page_size: 20,
        items: [
          {
            id: 'token:abc1234567',
            access_token: 'tok-abc',
            source_type: 'web',
            channel_id: 'chatgpt',
            status: '正常',
            verification_required: true,
            verification_reason: 'cf challenge',
            effective_status: 'limited',
            reason_code: 'account_verification_required',
          },
        ],
      }
    }
    if (url === '/api/accounts/ids') {
      return {
        as_of: '2026-12-28T10:00:00Z',
        total: 2,
        tokens: ['tok-abc', 'token:viv1234567'],
      }
    }
    return {}
  }

  const listRes = await accountsMod.accountsApi.list({
    page: 1,
    page_size: 20,
    source_type: 'chatgpt',
    status: 'limited',
  })
  assert.equal(recordedGetCalls[0].url, '/api/accounts')
  assert.equal(recordedGetCalls[0].config.params.status_mode, 'effective')
  assert.equal(listRes.as_of, '2026-12-28T10:00:00Z')
  assert.equal(listRes.accounts[0].effective_status, 'limited')
  assert.equal(listRes.accounts[0].reason_code, 'account_verification_required')
  assert.equal(viewUtils.statusCategory(listRes.accounts[0]), 'limited')
  assert.equal(viewUtils.statusText(listRes.accounts[0]), '账号待验证')

  const idsRes = await accountsMod.accountsApi.fetchAccountIds({
    source_type: 'vivify',
    status: 'limited',
  })
  assert.equal(recordedGetCalls[1].url, '/api/accounts/ids')
  assert.equal(recordedGetCalls[1].config.params.status_mode, 'effective')
  assert.equal(recordedGetCalls[1].config.params.source_type, 'vivify')
  assert.equal(recordedGetCalls[1].config.params.status, 'limited')
  assert.deepEqual(idsRes.tokens, ['tok-abc', 'token:viv1234567'])
  assert.equal(idsRes.total, 2)
})

test('buildAccountsTarget builds canonical deep links for overview metric and channel status drills', () => {
  assert.deepEqual(targetMod.buildAccountsTarget({ page: 1 }), {
    name: 'accounts',
    query: {},
    fullPath: '/accounts',
  })
  assert.deepEqual(targetMod.buildAccountsTarget({ status: 'limited', page: 1 }), {
    name: 'accounts',
    query: { status: 'limited' },
    fullPath: '/accounts?status=limited',
  })
  assert.deepEqual(targetMod.buildAccountsTarget({ channel: 'vivify', status: 'abnormal', page: 1 }), {
    name: 'accounts',
    query: { channel: 'vivify', status: 'abnormal' },
    fullPath: '/accounts?channel=vivify&status=abnormal',
  })
  assert.deepEqual(targetMod.buildAccountsTarget({ channel: 'chatgpt', status: 'disabled', page: 1 }), {
    name: 'accounts',
    query: { channel: 'chatgpt', status: 'disabled' },
    fullPath: '/accounts?channel=chatgpt&status=disabled',
  })
})

test('probe scope helpers honestly disclose channel/pool scope expansion and never fake per-selection/per-filter', () => {
  const expandedFilter = globalActionsMod.resolveProbeExecutionScope({
    requestedScope: 'filter',
    sourceFilter: 'vivify',
    channelLabel: 'Vivify',
    channelCount: 205,
    allCount: 1205,
    selectedCount: 3,
  })
  assert.equal(expandedFilter.actualScope, 'channel')
  assert.equal(expandedFilter.sourceHint, 'vivify')
  assert.equal(expandedFilter.actualCount, 205)
  assert.equal(expandedFilter.expanded, true)
  assert.match(expandedFilter.scopeDetail, /渠道\/全池级/)
  assert.match(expandedFilter.scopeDetail, /205/)

  const expandedSelectedAll = globalActionsMod.resolveProbeExecutionScope({
    requestedScope: 'selected',
    sourceFilter: 'all',
    channelLabel: '全部保留渠道',
    channelCount: 1205,
    allCount: 1205,
    selectedCount: 2,
  })
  assert.equal(expandedSelectedAll.actualScope, 'all')
  assert.equal(expandedSelectedAll.sourceHint, 'all')
  assert.equal(expandedSelectedAll.actualCount, 1205)
  assert.equal(expandedSelectedAll.expanded, true)

  const bulkScope = bulkActionsMod.describeBulkProbeScope(
    ['acc-1', 'acc-2'],
    [
      baseAccount({ id: 'acc-1', channel_id: 'chatgpt', source_type: 'web' }),
      baseAccount({ id: 'acc-2', channel_id: 'vivify', source_type: 'vivify' }),
    ],
  )
  assert.equal(bulkScope.expandedFromSelection, true)
  assert.deepEqual(bulkScope.sourceTargets, ['chatgpt', 'vivify'])
  assert.match(bulkScope.confirmMessage, /而非仅所选的 2 个账号/)
})

test('Dashboard.vue and Accounts.vue compile cleanly and uphold P6-01 template contracts', () => {
  const dashboardSrc = fs.readFileSync(path.join(srcRoot, 'views/Dashboard.vue'), 'utf8')
  const dashboardParsed = parseSfc(dashboardSrc, { filename: 'Dashboard.vue' })
  assert.equal(dashboardParsed.errors.length, 0)
  const dashboardCompiled = compileTemplate({
    source: dashboardParsed.descriptor.template.content,
    filename: 'Dashboard.vue',
    id: 'dashboard-p6-test',
  })
  assert.equal(dashboardCompiled.errors.length, 0)

  // Dashboard 必须走 buildAccountsTarget，严禁手拼 /accounts? URL，必须有失败态与重试、采样时间与区分文案
  assert.match(dashboardSrc, /buildAccountsTarget/)
  assert.equal(dashboardSrc.includes('/accounts?'), false)
  assert.match(dashboardSrc, /accounts-summary-error/)
  assert.match(dashboardSrc, /handleRetryAccountsSummary/)
  assert.match(dashboardSrc, /formattedAccountsAsOf/)
  assert.match(dashboardSrc, /待验证/)
  assert.match(dashboardSrc, /待核验/)

  const accountsSrc = fs.readFileSync(path.join(srcRoot, 'views/Accounts.vue'), 'utf8')
  const accountsParsed = parseSfc(accountsSrc, { filename: 'Accounts.vue' })
  assert.equal(accountsParsed.errors.length, 0)
  const accountsCompiled = compileTemplate({
    source: accountsParsed.descriptor.template.content,
    filename: 'Accounts.vue',
    id: 'accounts-p6-test',
  })
  assert.equal(accountsCompiled.errors.length, 0)

  // Accounts 必须在筛选条件变化时清空失效勾选，且菜单不冒充「探活当前筛选」「刷新当前筛选」「刷新已勾选」
  assert.match(accountsSrc, /watch\(\[sourceFilter,\s*statusFilter,\s*groupFilter,\s*keyword\],\s*\(\)\s*=>\s*\{\s*clearSelection\(\)/)
  assert.equal(accountsSrc.includes('探活当前筛选'), false)
  assert.equal(accountsSrc.includes('刷新当前筛选'), false)
  assert.equal(accountsSrc.includes('刷新已勾选'), false)
  assert.equal(accountsSrc.includes('批量探活刷新额度'), false)
})

test('T2-W6: forced session cleanup resets stats accountsSummaryState and clears inflight summary promise immediately', async () => {
  statsMod.resetAccountsSummaryState()
  recordedGetCalls.length = 0

  const makeSummary = (total, asOf) => ({
    as_of: asOf,
    total,
    by_status: { normal: total, limited: 0, abnormal: 0, disabled: 0 },
    by_channel: {},
    total_quota: total * 10,
    total_credits: 0,
    unlimited_quota_count: 0,
    unknown_quota_count: 0,
  })

  // 1. 先写入一份有效汇总快照
  nextGetResponder = async (url) => {
    if (url === '/api/accounts/summary') {
      return makeSummary(1205, '2026-12-28T11:00:00Z')
    }
    return { items: [], total: 0 }
  }
  await statsMod.statsApi.overview('24h')
  const state = statsMod.useAccountsSummaryState()
  assert.equal(state.value.summary?.total, 1205)
  assert.equal(state.value.asOf, '2026-12-28T11:00:00Z')

  // 2. 启动一个挂起中的在途汇总请求
  let resolveOldInflight
  let summaryRequestCount = 0
  let resolveNewInflight
  recordedGetCalls.length = 0
  nextGetResponder = (url) => {
    if (url === '/api/accounts/summary') {
      summaryRequestCount += 1
      if (summaryRequestCount === 1) {
        return new Promise((resolve) => {
          resolveOldInflight = resolve
        })
      }
      return new Promise((resolve) => {
        resolveNewInflight = resolve
      })
    }
    return Promise.resolve({ items: [], total: 0 })
  }

  const staleRefreshPromise = statsMod.statsApi.refreshAccountsSummary()
  assert.equal(state.value.loading, true)
  assert.equal(summaryRequestCount, 1)

  // 3. 触发强制会话清理（登出/改密/401）：立即清空模块级快照与在途请求承诺
  unsavedMod.triggerForcedSessionCleanup()
  assert.equal(state.value.loading, false)
  assert.equal(state.value.asOf, '')
  assert.equal(state.value.summary, null)
  assert.equal(state.value.error, false)
  assert.equal(state.value.errorMessage, '')

  // 4. 在旧请求尚未返回时发起新会话 overview()：不得复用清理前的在途 Promise，必须发出新请求
  const newOverviewPromise = statsMod.statsApi.overview('24h')
  assert.equal(summaryRequestCount, 2, 'inflightSummaryRequest must be cleared so new session issues a fresh request')

  // 5. 迟到的旧会话响应返回后，不得把旧数据写回 accountsSummaryState
  resolveOldInflight(makeSummary(9999, '2026-12-28T10:59:00Z'))
  await staleRefreshPromise
  assert.equal(state.value.summary, null, 'stale pre-cleanup response must never resurrect summary state')

  // 6. 新会话请求完成后正常写入新快照
  resolveNewInflight(makeSummary(7, '2026-12-28T11:05:00Z'))
  const freshOverview = await newOverviewPromise
  assert.equal(freshOverview.total_accounts, 7)
  assert.equal(state.value.summary?.total, 7)
  assert.equal(state.value.asOf, '2026-12-28T11:05:00Z')

  // 7. 再次触发强制清理确认非在途态也完整重置
  unsavedMod.triggerForcedSessionCleanup()
  assert.deepEqual(state.value, {
    loading: false,
    asOf: '',
    summary: null,
    error: false,
    errorMessage: '',
  })
})

test('C-W4: monotonic latestSummaryRequestSeq prevents late overview() or failed refresh from overwriting newer accountsSummaryState', async () => {
  statsMod.resetAccountsSummaryState()
  recordedGetCalls.length = 0

  const makeSummary = (total, asOf) => ({
    as_of: asOf,
    total,
    by_status: { normal: total, limited: 0, abnormal: 0, disabled: 0 },
    by_channel: {
      vivify: {
        channel_id: 'vivify',
        meter: 'credits',
        total,
        by_status: { normal: total, limited: 0, abnormal: 0, disabled: 0 },
        credits_total: total * 10,
        unknown_quota_count: 0,
      },
    },
    total_quota: 0,
    total_credits: total * 10,
    unlimited_quota_count: 0,
    unknown_quota_count: 0,
  })

  // 场景 1：overview() 先发慢请求（seq=1），refreshAccountsSummary() 后发快请求（seq=2）先返回 -> 迟到的 seq=1 绝不能覆盖 seq=2 新快照
  let resolveSlowOverview
  let resolveFastRefresh
  let summaryCallIndex = 0
  nextGetResponder = (url) => {
    if (url === '/api/accounts/summary') {
      summaryCallIndex += 1
      if (summaryCallIndex === 1) {
        return new Promise((resolve) => {
          resolveSlowOverview = resolve
        })
      }
      return new Promise((resolve) => {
        resolveFastRefresh = resolve
      })
    }
    return Promise.resolve({ items: [], total: 0 })
  }

  const slowOverviewPromise = statsMod.statsApi.overview('24h')
  const fastRefreshPromise = statsMod.statsApi.refreshAccountsSummary()
  assert.equal(summaryCallIndex, 2)

  resolveFastRefresh(makeSummary(205, '2026-12-28T12:05:00Z'))
  const refreshed = await fastRefreshPromise
  assert.equal(refreshed.summary?.total, 205)
  assert.equal(refreshed.asOf, '2026-12-28T12:05:00Z')
  assert.equal(refreshed.error, false)

  resolveSlowOverview(makeSummary(99, '2026-12-28T12:00:00Z'))
  await slowOverviewPromise

  const state = statsMod.useAccountsSummaryState()
  assert.equal(state.value.summary?.total, 205, 'stale overview response must NOT overwrite newer summary snapshot')
  assert.equal(state.value.asOf, '2026-12-28T12:05:00Z')
  assert.equal(state.value.loading, false)
  assert.equal(state.value.error, false)

  // 场景 2：旧 refreshAccountsSummary() 慢失败（503）晚于新 refreshAccountsSummary() 成功 -> 绝不能用错误态覆盖新快照
  let rejectOldRefresh
  let resolveNewRefresh
  summaryCallIndex = 0
  nextGetResponder = (url) => {
    if (url === '/api/accounts/summary') {
      summaryCallIndex += 1
      if (summaryCallIndex === 1) {
        return new Promise((_, reject) => {
          rejectOldRefresh = reject
        })
      }
      return new Promise((resolve) => {
        resolveNewRefresh = resolve
      })
    }
    return Promise.resolve({ items: [], total: 0 })
  }

  const oldFailPromise = statsMod.statsApi.refreshAccountsSummary()
  const newOkPromise = statsMod.statsApi.refreshAccountsSummary()
  resolveNewRefresh(makeSummary(300, '2026-12-28T12:10:00Z'))
  await newOkPromise
  assert.equal(state.value.summary?.total, 300)
  assert.equal(state.value.error, false)

  rejectOldRefresh(new Error('503 temporary upstream blip'))
  await oldFailPromise
  assert.equal(state.value.summary?.total, 300, 'late rejection must NOT wipe newer valid summary')
  assert.equal(state.value.asOf, '2026-12-28T12:10:00Z')
  assert.equal(state.value.error, false)
  assert.equal(state.value.loading, false)
})

test('C-C1: filtered channel view never pollutes channelCounts or scopeCount(channel), and live-resolves authoritative count before confirm', async () => {
  statsMod.resetAccountsSummaryState()
  channelsMod.setChannelsFromApi([
    { id: 'chatgpt', name: 'ChatGPT', enabled: true, meter_kind: 'quota' },
    { id: 'vivify', name: 'Vivify', enabled: true, meter_kind: 'credits' },
    { id: 'igly', name: 'igly', enabled: true, meter_kind: 'credits' },
  ])
  recordedGetCalls.length = 0

  const summaryPayload = {
    as_of: '2026-12-28T13:00:00Z',
    total: 1205,
    by_status: { normal: 1100, limited: 60, abnormal: 30, disabled: 15 },
    by_channel: {
      chatgpt: {
        channel_id: 'chatgpt',
        meter: 'quota',
        total: 800,
        by_status: { normal: 750, limited: 25, abnormal: 15, disabled: 10 },
        quota_total: 3200,
        unlimited_quota_count: 5,
        unknown_quota_count: 12,
      },
      vivify: {
        channel_id: 'vivify',
        meter: 'credits',
        total: 205,
        by_status: { normal: 180, limited: 15, abnormal: 8, disabled: 2 },
        credits_total: 4500,
        unknown_quota_count: 3,
      },
      igly: {
        channel_id: 'igly',
        meter: 'credits',
        total: 200,
        by_status: { normal: 170, limited: 20, abnormal: 7, disabled: 3 },
        credits_total: 1800,
        unknown_quota_count: 1,
      },
    },
    total_quota: 3200,
    total_credits: 6300,
    unlimited_quota_count: 5,
    unknown_quota_count: 16,
  }

  // 1. 验证 useAccountListQuery：进入 /accounts?channel=vivify&status=abnormal（筛选子集仅 8 条）时：
  //    - 绝不用 listTotal=8 覆写 channelCounts['vivify']；
  //    - summary 尚未包含 vivify 总数时自动静默拉取 /api/accounts/summary 填充真实渠道总数 205。
  let resolveSummaryWarmup
  nextGetResponder = (url, config) => {
    if (url === '/api/accounts') {
      const isAbnormal = config?.params?.status === 'abnormal'
      return Promise.resolve({
        as_of: '2026-12-28T13:00:00Z',
        total: isAbnormal ? 8 : 205,
        all_total: 1205,
        page: 1,
        page_size: 20,
        items: [],
      })
    }
    if (url === '/api/accounts/summary') {
      return new Promise((resolve) => {
        resolveSummaryWarmup = resolve
      })
    }
    return Promise.resolve({})
  }

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/accounts', name: 'accounts', component: { render: () => null } }],
  })
  await router.push('/accounts?channel=vivify&status=abnormal')
  await router.isReady()

  let queryApi = null
  const app = headlessRenderer.createApp({
    setup() {
      queryApi = listQueryMod.useAccountListQuery({
        setError: () => {},
      })
      return () => null
    },
  })
  app.use(router)
  app.mount({ tag: 'root' })

  try {
    await flushAsync()
    assert.equal(queryApi.sourceFilter.value, 'vivify')
    assert.equal(queryApi.statusFilter.value, 'abnormal')
    assert.equal(queryApi.accountListTotal.value, 8)
    assert.equal(queryApi.accountAllTotal.value, 1205)
    assert.equal(
      queryApi.channelCounts.value.vivify,
      undefined,
      'filtered status=abnormal listTotal(8) must NEVER pollute channelCounts.vivify',
    )
    assert.equal(
      recordedGetCalls.some((c) => c.url === '/api/accounts/summary'),
      true,
      'filtered specific-channel entry must silently warm up /api/accounts/summary',
    )

    // 汇总返回后，Tab 展示的 Vivify 总数为权威 205 而非 8
    resolveSummaryWarmup(summaryPayload)
    await flushAsync()
    const vivifyTab = queryApi.channelTabOptions.value.find((tab) => tab.value === 'vivify')
    assert.equal(vivifyTab?.count, 205)

    // 切回无筛选 /accounts?channel=vivify 时，允许用未筛选 listTotal 更新 channelCounts.vivify
    queryApi.setStatusFilter('all')
    await flushAsync()
    assert.equal(queryApi.channelCounts.value.vivify, 205)
  } finally {
    app.unmount()
  }

  // 2. 验证 useAccountGlobalActions：
  //    - channel=vivify&status=abnormal 时 scopeCount('channel')=205 != scopeCount('filter')=8；
  //    - 异常为 0 时 scopeCount('channel') 仍为 205（绝不因异常为 0 误禁用渠道操作）；
  //    - 权威渠道总数未知时（summary 为空、无未筛选缓存、无注册表计数），scopeCount('channel') 返回 null（绝不回落筛选后的 8）；
  //    - runGlobalDelete('channel') 与 runGlobalRefresh('channel') 执行前实时解析真实总数 205 再弹确认框。
  statsMod.resetAccountsSummaryState()
  const sourceFilter = ref('vivify')
  const statusFilter = ref('abnormal')
  const groupFilter = ref('all')
  const keyword = ref('')
  const channelCounts = ref({})
  const accountListTotal = ref(8)
  const accountAllTotal = ref(1205)
  const selectedIds = ref([])

  const actions = globalActionsMod.useAccountGlobalActions({
    setError: () => {},
    loadData: async () => {},
    keyword,
    statusFilter,
    groupFilter,
    sourceFilter,
    channelCounts,
    accountListTotal,
    accountAllTotal,
    selectedIds,
    clearSelection: () => {},
    refreshAccountsWithProgress: async () => {},
    taskProgress: {
      setLocalBusy: () => {},
    },
  })

  // 2a. 权威总数尚未就绪且存在附加筛选 -> 必须返回 null，绝不等于筛选子集 8
  assert.equal(actions.scopeCount('filter'), 8)
  assert.equal(actions.scopeCount('channel'), null)
  assert.notEqual(actions.scopeCount('channel'), actions.scopeCount('filter'))

  // 2b. 点击「删除当前渠道」前自动实时解析 /api/accounts/summary -> 弹窗数量必须精确为 205 而非 8
  nextGetResponder = async (url) => {
    if (url === '/api/accounts/summary') return summaryPayload
    return {}
  }
  const deletePromise = actions.runGlobalDelete('channel')
  await flushAsync()
  assert.equal(actions.confirm.state.value.open, true)
  assert.equal(actions.confirm.state.value.count, 205, 'delete channel confirm dialog MUST display authoritative 205 instead of filtered 8')
  actions.confirm.cancel()
  await deletePromise

  // 2c. summary 就绪后，即便当前筛选异常数为 0，scopeCount('channel') 仍为 205（不错误禁用渠道级操作）
  accountListTotal.value = 0
  assert.equal(actions.scopeCount('filter'), 0)
  assert.equal(actions.scopeCount('channel'), 205)
  assert.notEqual(actions.scopeCount('channel'), actions.scopeCount('filter'))

  // 2d. summary 失效且未命中缓存时，runGlobalRefresh('channel') 降级 /api/accounts/ids 解析真实渠道总数 205 再弹确认框
  statsMod.resetAccountsSummaryState()
  accountListTotal.value = 8
  nextGetResponder = async (url, config) => {
    if (url === '/api/accounts/summary') {
      throw new Error('503 summary unavailable')
    }
    if (url === '/api/accounts/ids') {
      assert.equal(config?.params?.source_type, 'vivify')
      assert.equal(config?.params?.status, 'all')
      return { total: 205, tokens: Array.from({ length: 205 }, (_, i) => `tok-${i}`) }
    }
    return {}
  }
  const refreshPromise = actions.runGlobalRefresh('channel')
  await flushAsync()
  assert.equal(actions.confirm.state.value.open, true)
  assert.equal(actions.confirm.state.value.count, 205, 'refresh channel confirm dialog MUST resolve authoritative 205 via fallback')
  actions.confirm.cancel()
  await refreshPromise

  // 3. W1 回归：先访问概览缓存旧 summary（chatgpt=5, total=10），随后在本页新增 3 个（变为 8）或全删归零（变为 0）：
  //    - 无附加筛选时 scopeCount('channel') 与 scopeCount('all') 必须优先取实时未筛选总数（8 / 0），绝不被陈旧 summary(5 / 10) 误导；
  //    - 带筛选时 runGlobalDelete('channel') 必须在弹窗前强制拉取最新实时总数（8），绝不短路复用陈旧缓存 5。
  statsMod.resetAccountsSummaryState()
  const staleSummary = {
    as_of: '2026-12-28T13:10:00Z',
    total: 10,
    by_status: { normal: 10, limited: 0, abnormal: 0, disabled: 0 },
    by_channel: {
      chatgpt: {
        channel_id: 'chatgpt',
        meter: 'quota',
        total: 5,
        by_status: { normal: 5, limited: 0, abnormal: 0, disabled: 0 },
        quota_total: 100,
        unlimited_quota_count: 0,
        unknown_quota_count: 0,
      },
    },
    total_quota: 100,
    total_credits: 0,
    unlimited_quota_count: 0,
    unknown_quota_count: 0,
  }
  const freshSummary = {
    ...staleSummary,
    as_of: '2026-12-28T13:15:00Z',
    total: 13,
    by_channel: {
      chatgpt: {
        ...staleSummary.by_channel.chatgpt,
        total: 8,
      },
    },
  }
  nextGetResponder = async (url) => (url === '/api/accounts/summary' ? staleSummary : {})
  await statsMod.statsApi.refreshAccountsSummary()

  const w1Source = ref('chatgpt')
  const w1Status = ref('all')
  const w1Group = ref('all')
  const w1Keyword = ref('')
  const w1ChannelCounts = ref({ chatgpt: 8 })
  const w1ListTotal = ref(8)
  const w1AllTotal = ref(13)
  const w1HasLoadedAllTotal = ref(true)
  const w1Actions = globalActionsMod.useAccountGlobalActions({
    setError: () => {},
    loadData: async () => {},
    keyword: w1Keyword,
    statusFilter: w1Status,
    groupFilter: w1Group,
    sourceFilter: w1Source,
    channelCounts: w1ChannelCounts,
    accountListTotal: w1ListTotal,
    accountAllTotal: w1AllTotal,
    hasLoadedAllTotal: w1HasLoadedAllTotal,
    selectedIds: ref([]),
    clearSelection: () => {},
    refreshAccountsWithProgress: async () => {},
    taskProgress: { setLocalBusy: () => {} },
  })

  // 3a. 无筛选态新增 3 个后，实时未筛选总数 8 优先于旧缓存 summary 5
  assert.equal(w1Actions.scopeCount('channel'), 8, 'unfiltered channel scopeCount must prefer live channelCounts(8) over stale summary(5)')
  assert.equal(w1Actions.scopeCount('all'), 13)

  // 3b. 全部删除归零后，hasLoadedAllTotal=true 下 0 绝不回落陈旧 summary(10 / 5)
  w1ChannelCounts.value = { chatgpt: 0 }
  w1ListTotal.value = 0
  w1AllTotal.value = 0
  assert.equal(w1Actions.scopeCount('channel'), 0, 'zero live unfiltered channel count must NOT fall back to stale summary(5)')
  assert.equal(w1Actions.scopeCount('all'), 0, 'zero live accountAllTotal must NOT fall back to stale summary(10)')

  // 3c. 带筛选态（status=abnormal）但 summary 仍为陈旧 5 时，点击删除当前渠道强制刷新拿到最新 8
  w1Status.value = 'abnormal'
  w1ListTotal.value = 2
  w1AllTotal.value = 13
  let liveSummaryCalls = 0
  nextGetResponder = async (url) => {
    if (url === '/api/accounts/summary') {
      liveSummaryCalls += 1
      return freshSummary
    }
    return {}
  }
  const w1DelPromise = w1Actions.runGlobalDelete('channel')
  await flushAsync()
  assert.equal(liveSummaryCalls, 1, 'runGlobalDelete(channel) must force live count refresh even if stale summary exists')
  assert.equal(w1Actions.confirm.state.value.open, true)
  assert.equal(w1Actions.confirm.state.value.count, 8, 'delete channel confirm dialog MUST display fresh 8 rather than stale summary 5')
  w1Actions.confirm.cancel()
  await w1DelPromise
})

import { useState } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  act,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { TooltipProvider } from '@/components/ui/tooltip'
import type {
  AdminOperationDetailResult,
  AdminOperationHeader,
  AdminOperationItemsResult,
  AdminOperationListQuery,
  AdminOperationListResult,
  AuthSession,
  ConsoleAuthService,
  ConsoleDataSource,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import {
  clearAllConsoleHandoffsAndReturnState,
  publishConsoleHandoff,
  setConsoleHandoffSessionEpochReader,
} from '@/lib/consoleHandoff'
import type { TaskLogsUrlSearch } from '@/lib/routes'
import { TaskLogsPage, type TaskLogsReturnSourcePath } from './TaskLogsPage'
import { dateRangeToUtcMs } from './taskLogFormatters'

function installViewportMock(initialWidth = 1280, initialHeight = 800) {
  let width = initialWidth
  let height = initialHeight
  const originalMatchMedia = window.matchMedia
  const listenersByQuery = new Map<string, Set<() => void>>()

  const evaluate = (query: string, w: number, h: number): boolean => {
    const maxW = query.match(/max-width:\s*(\d+)px/)
    const minW = query.match(/min-width:\s*(\d+)px/)
    const maxH = query.match(/max-height:\s*(\d+)px/)
    if (minW && maxW) return w >= Number(minW[1]) && w <= Number(maxW[1])
    if (maxW && maxH) return w <= Number(maxW[1]) || h <= Number(maxH[1])
    if (maxW) return w <= Number(maxW[1])
    if (minW) return w >= Number(minW[1])
    if (maxH) return h <= Number(maxH[1])
    return false
  }

  window.matchMedia = vi.fn().mockImplementation((query: string) => ({
    get matches() {
      return evaluate(query, width, height)
    },
    media: query,
    onchange: null,
    addListener: vi.fn(),
    removeListener: vi.fn(),
    addEventListener: (_event: string, listener: () => void) => {
      let set = listenersByQuery.get(query)
      if (!set) {
        set = new Set()
        listenersByQuery.set(query, set)
      }
      set.add(listener)
    },
    removeEventListener: (_event: string, listener: () => void) => {
      listenersByQuery.get(query)?.delete(listener)
    },
    dispatchEvent: vi.fn(),
  }))

  return {
    setViewport(w: number, h = 800) {
      width = w
      height = h
      act(() => {
        for (const set of listenersByQuery.values()) {
          for (const fn of set) fn()
        }
      })
    },
    restore() {
      window.matchMedia = originalMatchMedia
    },
  }
}

function makeOp(
  overrides: Partial<AdminOperationHeader> & { operationId: string },
): AdminOperationHeader {
  return {
    seqId: 1,
    kind: 'sync',
    module: 'keys',
    action: 'update',
    scopeKind: 'single',
    scopeDigest: 'digest-1',
    targetType: 'api_key',
    targetId: 'key-prod-01',
    targetLabel: '生产画图主网关',
    actorType: 'admin',
    actorId: 'admin',
    sourceIp: '198.51.100.10',
    status: 'succeeded',
    summary: '更新应用密钥配置',
    canCancel: false,
    cancelRequested: false,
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
    revision: 1,
    instanceGeneration: 1,
    createdAtMs: 1735600000000,
    updatedAtMs: 1735600000350,
    finishedAtMs: 1735600000350,
    ...overrides,
  }
}

function makeListResult(
  items: AdminOperationHeader[],
  overrides?: Partial<AdminOperationListResult>,
): AdminOperationListResult {
  let active = 0
  let succeeded = 0
  let partial = 0
  let failed = 0
  let cancelled = 0
  let interrupted = 0
  let rejected = 0
  let uncertain = 0
  let queued = 0
  let running = 0
  let cancelRequested = 0

  for (const op of items) {
    if (op.status === 'queued') {
      queued += 1
      active += 1
    } else if (op.status === 'running') {
      running += 1
      active += 1
    } else if (op.status === 'cancel_requested') {
      cancelRequested += 1
      active += 1
    } else if (op.status === 'succeeded') succeeded += 1
    else if (op.status === 'partial') partial += 1
    else if (op.status === 'failed') failed += 1
    else if (op.status === 'cancelled') cancelled += 1
    else if (op.status === 'interrupted') interrupted += 1
    else if (op.status === 'rejected') rejected += 1
    else if (op.status === 'uncertain') uncertain += 1
  }

  return {
    asOf: 1735600099000,
    consoleGeneration: 1,
    globalActive: active,
    items,
    page: 1,
    pageSize: 50,
    total: items.length,
    summary: {
      total: items.length,
      active,
      queued,
      running,
      cancelRequested,
      succeeded,
      partial,
      failed,
      cancelled,
      interrupted,
      rejected,
      uncertain,
    },
    ...overrides,
  }
}

function createAuth(initialEpoch = 1) {
  const session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: initialEpoch,
    displayName: '管理员',
    version: '1.0.0',
    setup: { state: 'installed', database: null },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }
  const listeners = new Set<() => void>()
  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: (fn) => {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
    initialize: async () => session,
    recheckSetup: async () => session,
    recheckSession: async () => session,
    login: async () => session,
    logout: async () => ({ status: 'logged_out' }),
  }
  return { auth }
}

interface HarnessOptions {
  initialSearch?: TaskLogsUrlSearch
  listAdminOperations?: (
    query?: AdminOperationListQuery,
    signal?: AbortSignal,
  ) => Promise<AdminOperationListResult>
  getAdminOperationDetail?: (
    operationId: string,
    signal?: AbortSignal,
  ) => Promise<AdminOperationDetailResult>
  listAdminOperationItems?: (
    operationId: string,
    query?: { onlyAbnormal?: boolean; page?: number; pageSize?: number },
    signal?: AbortSignal,
  ) => Promise<AdminOperationItemsResult>
  cancelAdminOperation?: (
    operationId: string,
  ) => Promise<{ operation: AdminOperationHeader }>
  onNavigateBackToSource?: (path: TaskLogsReturnSourcePath) => void
}

function renderTaskLogsHarness(options: HarnessOptions = {}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 } },
  })
  const { auth } = createAuth(1)
  const searchHistory: TaskLogsUrlSearch[] = []

  const listAdminOperations = vi.fn(
    options.listAdminOperations ?? (async () => makeListResult([])),
  )
  const getAdminOperationDetail = vi.fn(
    options.getAdminOperationDetail ??
      (async (opId: string) => ({
        operation: makeOp({ operationId: opId }),
        events: [],
      })),
  )
  const listAdminOperationItems = vi.fn(
    options.listAdminOperationItems ??
      (async (opId: string) => ({
        operationId: opId,
        revision: 1,
        counts: {
          total: 2,
          queued: 1,
          running: 1,
          succeeded: 0,
          skipped: 0,
          failed: 0,
          cancelled: 0,
          unknown: 0,
        },
        items: [],
        total: 0,
        page: 1,
        pageSize: 50,
      })),
  )
  const cancelAdminOperation = vi.fn(
    options.cancelAdminOperation ??
      (async (opId: string) => ({
        operation: makeOp({
          operationId: opId,
          kind: 'batch_job',
          status: 'cancel_requested',
          cancelRequested: true,
          revision: 9,
        }),
      })),
  )

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    listAdminOperations,
    getAdminOperationDetail,
    listAdminOperationItems,
    cancelAdminOperation,
  }

  function Wrapper() {
    const [search, setSearch] = useState<TaskLogsUrlSearch>(
      options.initialSearch ?? { page_size: 50 },
    )
    return (
      <QueryClientProvider client={queryClient}>
        <TooltipProvider delayDuration={0}>
          <ConsoleServicesProvider value={{ auth, dataSource }}>
            <h1 id="console-page-heading" tabIndex={-1}>
              任务日志
            </h1>
            <TaskLogsPage
              urlSearch={search}
              onUpdateUrlSearch={(next) => {
                searchHistory.push(next)
                setSearch(next)
              }}
              onNavigateBackToSource={options.onNavigateBackToSource}
              todayDay="2026-12-30"
            />
          </ConsoleServicesProvider>
        </TooltipProvider>
      </QueryClientProvider>
    )
  }

  const rendered = render(<Wrapper />)
  return {
    ...rendered,
    searchHistory,
    listAdminOperations,
    getAdminOperationDetail,
    listAdminOperationItems,
    cancelAdminOperation,
  }
}

describe('C03 TaskLogsPage 任务日志与管理员操作审计', () => {
  let viewport: ReturnType<typeof installViewportMock>

  beforeEach(() => {
    window.localStorage.clear()
    clearAllConsoleHandoffsAndReturnState()
    setConsoleHandoffSessionEpochReader(() => 1)
    viewport = installViewportMock(1280, 800)
  })

  afterEach(() => {
    viewport.restore()
    clearAllConsoleHandoffsAndReturnState()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('UTC+8 日期边界转换精确对齐东八区自然日首尾毫秒', () => {
    const range = dateRangeToUtcMs('2026-03-01', '2026-03-01')
    expect(range.startMs).toBe(Date.parse('2026-02-28T16:00:00.000Z'))
    expect(range.endMs).toBe(Date.parse('2026-03-01T15:59:59.999Z'))
    expect(dateRangeToUtcMs('2026-03-05', '2026-03-01')).toEqual({})
  })

  it('筛选工具栏、全局 globalActive 独立性、同步 diff、未认证安全事件、共用批次抽屉停止与零原生 select（含窄屏）', async () => {
    const user = userEvent.setup()

    const syncKeyOp = makeOp({
      operationId: 'op-sync-key-01',
      seqId: 101,
      kind: 'sync',
      module: 'keys',
      action: 'rotate',
      targetType: 'api_key',
      targetId: 'key-prod-01',
      targetLabel: '生产画图主网关',
      sourceIp: '198.51.100.21',
      status: 'succeeded',
      summary: '轮换应用 API 密钥',
      diff: {
        name: { before: '旧名称', after: '生产画图主网关' },
        api_key: { changed: true },
      },
      createdAtMs: 1735600000000,
      finishedAtMs: 1735600000450,
    })

    const securityEventOp = makeOp({
      operationId: 'op-sec-auth-02',
      seqId: 102,
      kind: 'security_event',
      module: 'auth',
      action: 'login_failed',
      actorType: 'unauthenticated_security',
      actorId: 'anonymous',
      sourceIp: '203.0.113.55',
      targetType: 'admin_session',
      targetId: 'login',
      targetLabel: '管理员登录入口',
      status: 'rejected',
      reasonCode: 'invalid_password',
      summary: '管理员登录密码校验失败',
      createdAtMs: 1735600010000,
      finishedAtMs: 1735600010080,
    })

    const activeBatchOp = makeOp({
      operationId: 'op-batch-acc-03',
      seqId: 103,
      kind: 'batch_job',
      module: 'accounts',
      action: 'probe',
      scopeKind: 'filter',
      targetType: 'account_batch',
      targetId: 'grp-vip',
      targetLabel: 'VIP 账号分组',
      sourceIp: '198.51.100.21',
      status: 'running',
      canCancel: true,
      cancelRequested: false,
      summary: '按筛选更新额度（20 个）',
      counts: {
        total: 20,
        queued: 12,
        running: 3,
        succeeded: 5,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
      revision: 4,
      createdAtMs: 1735600020000,
      updatedAtMs: 1735600025000,
      finishedAtMs: undefined,
    })

    const harness = renderTaskLogsHarness({
      initialSearch: { module: 'keys', page_size: 50 },
      listAdminOperations: async (query) => {
        if (query?.status === 'active') {
          return makeListResult([activeBatchOp], { globalActive: 3 })
        }
        if (query?.module === 'keys') {
          // 即使当前筛选 module=keys 下 0 条活跃，globalActive 仍独立返回 3
          return makeListResult([syncKeyOp, securityEventOp], {
            globalActive: 3,
          })
        }
        return makeListResult([activeBatchOp, syncKeyOp, securityEventOp], {
          globalActive: 3,
        })
      },
      getAdminOperationDetail: async (opId) => ({
        operation:
          opId === syncKeyOp.operationId ? syncKeyOp : securityEventOp,
        events: [
          {
            seqId: 1,
            operationId: opId,
            eventType: 'recorded',
            level: 'info',
            message: '已安全脱敏入库',
            createdAtMs: 1735600000450,
          },
        ],
      }),
    })

    // 1. 列表呈现同步变更与未认证安全事件，且零原生 <select> / <input type="date">
    await screen.findByText('轮换密钥')
    expect(document.querySelectorAll('select')).toHaveLength(0)
    expect(document.querySelectorAll('input[type="date"]')).toHaveLength(0)
    expect(screen.getByText('未认证安全事件')).toBeInTheDocument()
    expect(screen.getByText('203.0.113.55')).toBeInTheDocument()

    // 2. 全局进行中作业胶囊读取 globalActive=3，不受 module=keys（本范围 active=0）限制
    const globalPill = screen.getByRole('button', {
      name: '查看全局进行中作业（当前 3 项）',
    })
    expect(globalPill).toHaveTextContent('进行中作业 3')
    const statGroup = screen.getByRole('group', {
      name: '当前范围任务日志统计',
    })
    expect(statGroup).toHaveTextContent('总计2')
    expect(statGroup).toHaveTextContent('进行中0')

    // 3. 点击同步操作「详情」打开共用抽屉，渲染脱敏 diff（不泄露明文、不拉取批次明细）
    await user.click(
      screen.getByRole('button', { name: '查看操作详情 op-sync-key-01' }),
    )
    const syncDialog = await screen.findByRole('dialog', {
      name: '操作审计详情',
    })
    expect(harness.listAdminOperationItems).not.toHaveBeenCalled()
    expect(within(syncDialog).getByText('旧名称')).toBeInTheDocument()
    expect(within(syncDialog).getByText('已更改（脱敏保护）')).toBeInTheDocument()
    await user.click(within(syncDialog).getByRole('button', { name: '收起抽屉' }))

    // 4. 点击全局进行中胶囊 -> 清除 module=keys 窄筛选，直达 status=active 列表，并打开批次抽屉执行停止
    await user.click(globalPill)
    await waitFor(() => {
      expect(harness.listAdminOperations).toHaveBeenLastCalledWith(
        expect.objectContaining({ status: 'active' }),
        expect.any(AbortSignal),
      )
    })
    expect(harness.searchHistory.at(-1)).toEqual({
      status: 'active',
      page_size: 50,
    })

    await screen.findByText('VIP 账号分组')
    expect(screen.getByText('5/20')).toBeInTheDocument()

    await user.click(
      screen.getByRole('button', { name: '查看操作详情 op-batch-acc-03' }),
    )
    const batchDialog = await screen.findByRole('dialog', {
      name: '批量作业进度',
    })
    await user.click(within(batchDialog).getByRole('button', { name: '停止任务' }))
    const stopConfirm = screen.getAllByRole('dialog').at(-1)!
    await user.click(
      within(stopConfirm).getByRole('button', { name: '确认停止任务' }),
    )
    await waitFor(() => {
      expect(harness.cancelAdminOperation).toHaveBeenCalledWith(
        'op-batch-acc-03',
      )
    })
    await user.click(
      within(batchDialog).getByRole('button', { name: '收起抽屉' }),
    )

    // 5. 凭据搜索拦截 + 内存搜索绝不写入 URL
    const searchInput = screen.getByLabelText('搜索任务日志')
    await user.type(searchInput, 'jovemage_session=secret_val')
    expect(
      await screen.findByText(/不支持使用令牌、Cookie 或密码等凭据原文检索/),
    ).toBeInTheDocument()
    expect(JSON.stringify(harness.searchHistory)).not.toContain('secret_val')

    // 6. 窄屏移动端切换卡片流且零原生 <select>
    viewport.setViewport(390, 844)
    await waitFor(() => {
      expect(document.querySelectorAll('[data-task-log-card]').length).toBe(1)
    })
    expect(document.querySelectorAll('select')).toHaveLength(0)
  })

  it('J05 与 J07 跨页交接消费与返回：精确定位且绝不将 operation_id / target_id 写入 URL，目标缺失不串条', async () => {
    const user = userEvent.setup()
    const onNavigateBack = vi.fn()

    // 1. J05（来自账号管理）：按 operationId 筛选并自动打开该批次抽屉，支持返回账号管理
    const batchOp = makeOp({
      operationId: 'op-j05-batch',
      kind: 'batch_job',
      module: 'accounts',
      action: 'refresh',
      status: 'running',
      canCancel: true,
      summary: '刷新凭据（5 个）',
      counts: {
        total: 5,
        queued: 2,
        running: 1,
        succeeded: 2,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
    })
    publishConsoleHandoff(
      { flowId: 'J05', operationId: 'op-j05-batch' },
      { sessionEpoch: 1 },
    )

    const j05Harness = renderTaskLogsHarness({
      listAdminOperations: async (query) => {
        if (query?.operationId === 'op-j05-batch') {
          return makeListResult([batchOp])
        }
        return makeListResult([])
      },
      onNavigateBackToSource: onNavigateBack,
    })

    await waitFor(() => {
      expect(j05Harness.listAdminOperations).toHaveBeenCalledWith(
        expect.objectContaining({ operationId: 'op-j05-batch' }),
        expect.any(AbortSignal),
      )
    })
    expect(await screen.findByText('从账号管理定位')).toBeInTheDocument()
    // 自动打开对应批次抽屉
    expect(
      await screen.findByRole('dialog', { name: '批量作业进度' }),
    ).toBeInTheDocument()
    // URL 中严禁出现 operation_id
    expect(JSON.stringify(j05Harness.searchHistory)).not.toContain(
      'op-j05-batch',
    )

    await user.click(screen.getByRole('button', { name: '收起抽屉' }))
    await user.click(screen.getByRole('button', { name: '返回账号管理' }))
    expect(onNavigateBack).toHaveBeenCalledWith('/accounts')
    j05Harness.unmount()

    // 2. J07（来自 API 密钥）：按 targetType='api_key' + targetId 精确过滤，支持返回 API 密钥
    onNavigateBack.mockClear()
    publishConsoleHandoff(
      { flowId: 'J07', targetType: 'api_key', targetId: 'key-prod-01' },
      { sessionEpoch: 1 },
    )

    const j07Harness = renderTaskLogsHarness({
      listAdminOperations: async (query) => {
        if (
          query?.targetType === 'api_key' &&
          query?.targetId === 'key-prod-01'
        ) {
          return makeListResult([
            makeOp({
              operationId: 'op-j07-hist-1',
              module: 'keys',
              action: 'update',
              targetType: 'api_key',
              targetId: 'key-prod-01',
              targetLabel: '生产画图主网关',
            }),
          ])
        }
        return makeListResult([])
      },
      onNavigateBackToSource: onNavigateBack,
    })

    await waitFor(() => {
      expect(j07Harness.listAdminOperations).toHaveBeenCalledWith(
        expect.objectContaining({
          targetType: 'api_key',
          targetId: 'key-prod-01',
        }),
        expect.any(AbortSignal),
      )
    })
    expect(await screen.findByText('从 API 密钥定位')).toBeInTheDocument()
    expect(JSON.stringify(j07Harness.searchHistory)).not.toContain(
      'key-prod-01',
    )
    await user.click(screen.getByRole('button', { name: '返回 API 密钥' }))
    expect(onNavigateBack).toHaveBeenCalledWith('/keys')
    j07Harness.unmount()

    // 3. 目标不存在时清晰提示原因，绝不串条乱开抽屉
    publishConsoleHandoff(
      { flowId: 'J05', operationId: 'op-missing-999' },
      { sessionEpoch: 1 },
    )
    renderTaskLogsHarness({
      listAdminOperations: async () => makeListResult([]),
    })
    expect(
      await screen.findByText('未找到目标操作记录'),
    ).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('温和单轮询在存在活跃作业时按 2s 节奏轮询，全部终结后立即停表，且显隐列支持切换来源 IP / 身份列', async () => {
    const user = userEvent.setup()
    let callCount = 0
    const runningOp = makeOp({
      operationId: 'op-poll-01',
      kind: 'batch_job',
      module: 'accounts',
      action: 'probe',
      status: 'running',
      canCancel: true,
    })
    const doneOp = makeOp({
      operationId: 'op-poll-01',
      kind: 'batch_job',
      module: 'accounts',
      action: 'probe',
      status: 'succeeded',
      canCancel: false,
      revision: 2,
    })

    const harness = renderTaskLogsHarness({
      listAdminOperations: async () => {
        callCount += 1
        return callCount === 1
          ? makeListResult([runningOp], { globalActive: 1 })
          : makeListResult([doneOp], { globalActive: 0 })
      },
    })

    await screen.findByText('执行中')

    // 切换「来源 IP / 身份」列显隐并持久化
    expect(
      screen.getByRole('columnheader', { name: '来源 IP / 身份' }),
    ).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '自定义显示列' }))
    const colDialog = await screen.findByRole('dialog', {
      name: '自定义显示列',
    })
    await user.click(
      within(colDialog).getByRole('checkbox', { name: '来源 IP / 身份' }),
    )
    expect(
      screen.queryByRole('columnheader', { name: '来源 IP / 身份' }),
    ).not.toBeInTheDocument()
    expect(window.localStorage.getItem('jm-console:cols:task-logs')).toContain(
      '"source":false',
    )

    // 等待 2s 轮询自动把运行中状态更新为已完成，且零活跃后停止继续轮询
    await waitFor(
      () => {
        expect(screen.getByText('已完成')).toBeInTheDocument()
      },
      { timeout: 4000 },
    )
    const countAfterDone = harness.listAdminOperations.mock.calls.length
    expect(countAfterDone).toBe(2)
  })

  it('C3：单调 revision 保护不被迟到旧轮询倒退；切批后原批离开 status=active 不串回上一批并自动调用详情收敛终态移除「停止任务」', async () => {
    const user = userEvent.setup()

    const batchA = makeOp({
      operationId: 'op-batch-a',
      seqId: 201,
      kind: 'batch_job',
      module: 'accounts',
      action: 'probe',
      targetType: 'account_batch',
      targetId: 'grp-a',
      targetLabel: '分组 A 批次',
      status: 'running',
      canCancel: true,
      cancelRequested: false,
      summary: 'A 组更新额度',
      counts: {
        total: 10,
        queued: 5,
        running: 2,
        succeeded: 3,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
      revision: 6,
    })
    const batchB = makeOp({
      operationId: 'op-batch-b',
      seqId: 202,
      kind: 'batch_job',
      module: 'accounts',
      action: 'refresh',
      targetType: 'account_batch',
      targetId: 'grp-b',
      targetLabel: '分组 B 批次',
      status: 'running',
      canCancel: true,
      cancelRequested: false,
      summary: 'B 组刷新凭据',
      counts: {
        total: 8,
        queued: 4,
        running: 1,
        succeeded: 3,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
      revision: 4,
    })
    const batchBFinished = makeOp({
      ...batchB,
      status: 'succeeded',
      canCancel: false,
      summary: 'B 组刷新凭据完成',
      counts: {
        total: 8,
        queued: 0,
        running: 0,
        succeeded: 8,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
      revision: 10,
      updatedAtMs: 1735600090000,
      finishedAtMs: 1735600090000,
    })
    const batchAStale = makeOp({
      ...batchA,
      status: 'running',
      summary: '旧回包不应覆盖',
      counts: {
        total: 10,
        queued: 9,
        running: 1,
        succeeded: 0,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
      revision: 3,
    })

    let listCall = 0
    const getDetailSpy = vi.fn(async (opId: string) => ({
      operation: opId === 'op-batch-b' ? batchBFinished : batchA,
      events: [],
    }))

    const harness = renderTaskLogsHarness({
      initialSearch: { status: 'active', page_size: 50 },
      listAdminOperations: async () => {
        listCall += 1
        if (listCall === 1) {
          return makeListResult([batchA, batchB], { globalActive: 2 })
        }
        // 第 2 次刷新：batchA 返回迟到旧 revision=3，同时 batchB 已完成并离开 status=active 列表
        return makeListResult([batchAStale], { globalActive: 1 })
      },
      getAdminOperationDetail: getDetailSpy,
    })

    await screen.findByText('分组 A 批次')
    // 1. 打开 batchA 抽屉并切换到 batchB
    await user.click(
      screen.getByRole('button', { name: '查看操作详情 op-batch-a' }),
    )
    const drawer = await screen.findByRole('dialog', { name: '批量作业进度' })
    const switcher = within(drawer).getByRole('group', { name: '切换并发批次' })
    await user.click(within(switcher).getByRole('button', { name: /刷新凭据/ }))
    expect(within(drawer).getByText('B 组刷新凭据')).toBeInTheDocument()
    expect(
      within(drawer).getByRole('button', { name: '停止任务' }),
    ).toBeInTheDocument()

    // 2. 点击抽屉「刷新」触发第 2 次列表回包：batchB 离开 status=active，batchA 为旧 revision=3
    await user.click(within(drawer).getByRole('button', { name: '刷新操作状态' }))

    // 抽屉停留在 batchB（绝不串回 batchA），自动拉取 batchB 详情收敛至终态并移除「停止任务」
    await waitFor(() => {
      expect(getDetailSpy).toHaveBeenCalledWith('op-batch-b', expect.any(AbortSignal))
    })
    await waitFor(() => {
      expect(within(drawer).getByText('B 组刷新凭据完成')).toBeInTheDocument()
      expect(
        within(drawer).queryByRole('button', { name: '停止任务' }),
      ).not.toBeInTheDocument()
    })
    expect(within(drawer).getByText('已完成')).toBeInTheDocument()

    // 同时列表中的 batchA 绝不被迟到旧 revision=3 的「旧回包不应覆盖」覆写
    expect(screen.queryByText('旧回包不应覆盖')).not.toBeInTheDocument()
    const batchARow = document.querySelector<HTMLElement>(
      '[data-task-log-row="op-batch-a"]',
    )
    expect(batchARow).not.toBeNull()
    expect(within(batchARow!).getByText('3/10')).toBeInTheDocument()
    expect(harness.listAdminOperations).toHaveBeenCalledTimes(2)
  })

  it('C4：越界页码单次 replace 回落至有效末页，避免空页且分页控件锁死', async () => {
    const page2Op = makeOp({
      operationId: 'op-page2-item',
      module: 'keys',
      action: 'update',
      targetLabel: '第 2 页有效记录',
    })

    const harness = renderTaskLogsHarness({
      initialSearch: { page: 99, page_size: 50 },
      listAdminOperations: async (query) => {
        if (query?.page === 99) {
          return makeListResult([], { total: 80, page: 99, pageSize: 50 })
        }
        return makeListResult([page2Op], { total: 80, page: 2, pageSize: 50 })
      },
    })

    expect(await screen.findByText('第 2 页有效记录')).toBeInTheDocument()
    expect(harness.searchHistory).toContainEqual({
      page: 2,
      page_size: 50,
    })
  })

  it('W3 / W6 / W7 / NIT-5：200ms 搜索防抖（回车/清空立即提交）、内嵌凭据拦截、J05/J07 零双发与 pollError 透传抽屉、长标识 break-all、干净 active 态点胶囊直接打开抽屉', async () => {
    const user = userEvent.setup()

    // 1. W6 + W7：J05 交接挂载仅发 1 次带 operationId 的请求（绝不先发无筛选全量请求），且横幅 <code> 含 min-w-0 break-all
    const longOpId =
      'op_j05_very_long_identifier_without_spaces_0123456789abcdef0123456789'
    const j05Op = makeOp({
      operationId: longOpId,
      kind: 'batch_job',
      module: 'accounts',
      action: 'probe',
      targetLabel: 'long_unspaced_target_identifier_for_mobile_card_wrap_check_123456789',
      status: 'running',
      canCancel: true,
      counts: {
        total: 4,
        queued: 2,
        running: 1,
        succeeded: 1,
        skipped: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
    })
    publishConsoleHandoff(
      { flowId: 'J05', operationId: longOpId },
      { sessionEpoch: 1 },
    )

    let failNextRefresh = false
    const j05Harness = renderTaskLogsHarness({
      listAdminOperations: async (query) => {
        if (failNextRefresh) {
          throw new Error('上游轮询临时异常 503')
        }
        if (query?.operationId === longOpId) {
          return makeListResult([j05Op], { globalActive: 1 })
        }
        return makeListResult([j05Op], { globalActive: 1 })
      },
    })

    await screen.findByRole('dialog', { name: '批量作业进度' })
    // 严格仅发出 1 次精确交接请求，零无筛选首帧请求
    expect(j05Harness.listAdminOperations).toHaveBeenCalledTimes(1)
    expect(j05Harness.listAdminOperations).toHaveBeenCalledWith(
      expect.objectContaining({ operationId: longOpId }),
      expect.any(AbortSignal),
    )

    // W7：交接横幅 <code> 具备 min-w-0 break-all
    const handoffBanner = document.querySelector<HTMLElement>(
      '[data-slot="task-logs-handoff-banner"]',
    )
    expect(handoffBanner).not.toBeNull()
    const bannerCode = handoffBanner!.querySelector('code')
    expect(bannerCode?.className).toContain('min-w-0')
    expect(bannerCode?.className).toContain('break-all')

    // W6：同条件刷新失败时向抽屉透传 pollError
    failNextRefresh = true
    const openDialog = screen.getByRole('dialog', { name: '批量作业进度' })
    await user.click(
      within(openDialog).getByRole('button', { name: '刷新操作状态' }),
    )
    await waitFor(() => {
      expect(within(openDialog).getByRole('alert')).toHaveTextContent(
        '上游轮询临时异常 503',
      )
    })
    failNextRefresh = false
    await user.click(
      within(openDialog).getByRole('button', { name: '收起抽屉' }),
    )

    // W7：窄屏卡片标题具备 min-w-0 break-all
    viewport.setViewport(390, 844)
    await waitFor(() => {
      const card = document.querySelector<HTMLElement>('[data-task-log-card]')
      expect(card).not.toBeNull()
      const targetSpan = within(card!).getByText(
        'long_unspaced_target_identifier_for_mobile_card_wrap_check_123456789',
      )
      expect(targetSpan.className).toContain('min-w-0')
      expect(targetSpan.className).toContain('break-all')
    })
    j05Harness.unmount()
    viewport.setViewport(1280, 800)

    // 2. W3 + NIT-5：200ms 搜索防抖、句子内嵌凭据拦截、干净 status=active 下点全局胶囊刷新并打开活跃抽屉
    const activeBatch = makeOp({
      operationId: 'op-clean-active-1',
      kind: 'batch_job',
      module: 'accounts',
      action: 'probe',
      targetLabel: '干净活跃批次',
      status: 'running',
      canCancel: true,
    })

    const activeHarness = renderTaskLogsHarness({
      initialSearch: { status: 'active', page_size: 50 },
      listAdminOperations: async () =>
        makeListResult([activeBatch], { globalActive: 1 }),
    })

    await screen.findByText('干净活跃批次')
    expect(activeHarness.listAdminOperations).toHaveBeenCalledTimes(1)

    // NIT-5：已处于干净 status=active 视图时点击「进行中作业」胶囊 -> 触发刷新并直接打开活跃批次抽屉
    await user.click(
      screen.getByRole('button', { name: '查看全局进行中作业（当前 1 项）' }),
    )
    expect(
      await screen.findByRole('dialog', { name: '批量作业进度' }),
    ).toBeInTheDocument()
    await waitFor(() => {
      expect(activeHarness.listAdminOperations).toHaveBeenCalledTimes(2)
    })
    await user.click(screen.getByRole('button', { name: '收起抽屉' }))

    // W3：句子内嵌凭据（rtok_ / 四段式代理 / Bearer）本地拦截 0 出站
    const searchInput = screen.getByLabelText('搜索任务日志')
    const callsBeforeEmbedded = activeHarness.listAdminOperations.mock.calls.length
    await user.type(searchInput, 'failed with rtok_secret_token_99')
    expect(
      await screen.findByText(/不支持使用令牌、Cookie 或密码等凭据原文检索/),
    ).toBeInTheDocument()
    expect(activeHarness.listAdminOperations).toHaveBeenCalledTimes(
      callsBeforeEmbedded,
    )

    // 清空后输入普通词：回车立即提交，无需等待防抖
    await user.clear(searchInput)
    const callsBeforeTyping = activeHarness.listAdminOperations.mock.calls.length
    await user.type(searchInput, 'vip-batch{Enter}')
    await waitFor(() => {
      expect(activeHarness.listAdminOperations).toHaveBeenLastCalledWith(
        expect.objectContaining({ q: 'vip-batch' }),
        expect.any(AbortSignal),
      )
    })
    expect(activeHarness.listAdminOperations.mock.calls.length).toBe(
      callsBeforeTyping + 1,
    )
  })

  it('W3（防抖定时器）与 NIT-4（连续 5 次轮询失败自动停表并由顶部重试恢复）', async () => {
    vi.useFakeTimers()

    const runningOp = makeOp({
      operationId: 'op-poll-pause-1',
      kind: 'batch_job',
      module: 'accounts',
      action: 'probe',
      targetLabel: '轮询容错批次',
      status: 'running',
      canCancel: true,
    })

    let listCalls = 0
    let shouldFail = false
    const harness = renderTaskLogsHarness({
      listAdminOperations: async () => {
        listCalls += 1
        if (shouldFail) {
          throw new Error('网关不可用 503')
        }
        return makeListResult([runningOp], { globalActive: 1 })
      },
    })

    // 首载完成
    await act(async () => {
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(listCalls).toBe(1)

    // W3：200ms 搜索防抖验证——输入后 150ms 内不发请求，满 200ms 仅发 1 次；清空立即提交；卸载清理在途防抖
    const searchInput = screen.getByLabelText('搜索任务日志') as HTMLInputElement
    const setInputValue = (val: string) => {
      const setter = Object.getOwnPropertyDescriptor(
        HTMLInputElement.prototype,
        'value',
      )?.set
      setter?.call(searchInput, val)
      searchInput.dispatchEvent(new Event('input', { bubbles: true }))
    }

    await act(async () => {
      setInputValue('debounce-q')
      await vi.advanceTimersByTimeAsync(150)
    })
    expect(listCalls).toBe(1)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(60)
      await Promise.resolve()
    })
    expect(listCalls).toBe(2)
    expect(harness.listAdminOperations).toHaveBeenLastCalledWith(
      expect.objectContaining({ q: 'debounce-q' }),
      expect.any(AbortSignal),
    )

    // 点击清空按钮立即提交（无需等待 200ms）
    const clearSearchBtn = screen.getByRole('button', { name: '清空任务日志搜索' })
    await act(async () => {
      clearSearchBtn.click()
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(listCalls).toBe(3)

    // 触发 5 次连续轮询失败（2s, 4s, 8s, 16s, 16s）-> 达到阈值自动停表
    shouldFail = true
    for (const stepMs of [2_000, 4_000, 8_000, 16_000, 16_000]) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(stepMs)
      })
    }
    expect(listCalls).toBe(8) // 3 正常 + 5 次连续失败

    // 继续推进 60s 不再产生任何自动轮询
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000)
    })
    expect(listCalls).toBe(8)
    expect(
      screen.getByText('连续刷新失败，已暂停自动轮询，当前展示为上次缓存记录'),
    ).toBeInTheDocument()

    // 点击顶部「重试」按钮成功恢复后，自动轮询重新启动
    shouldFail = false
    const retryBtn = screen.getByRole('button', { name: '重试' })
    await act(async () => {
      retryBtn.click()
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(listCalls).toBe(9)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000)
    })
    expect(listCalls).toBe(10)

    // 挂起一个待提交搜索后立刻卸载，推进 500ms 绝不再触发额外请求
    await act(async () => {
      setInputValue('unmount-pending')
    })
    harness.unmount()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500)
    })
    expect(listCalls).toBe(10)
  })
})

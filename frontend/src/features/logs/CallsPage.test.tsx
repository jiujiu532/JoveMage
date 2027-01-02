import * as React from 'react'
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
import { setLegacyTasksRedirectNotice } from '@/components/layout/consoleRouteNav'
import { TooltipProvider } from '@/components/ui/tooltip'
import {
  ConsoleServiceError,
  type AuthSession,
  type CallRecordDetail,
  type CallRecordSummary,
  type CallRecordsListQuery,
  type CallRecordsListResult,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type ImageTaskDetailResponse,
} from '@/contracts/console'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import {
  clearAllConsoleHandoffsAndReturnState,
  hasPendingReturnSnapshot,
  publishConsoleHandoff,
  saveConsoleReturnSnapshot,
} from '@/lib/consoleHandoff'
import type { CallsUrlSearch } from '@/lib/routes'
import { CALL_J03_RECHECK_INTERVAL_MS } from './CallDetailDrawer'
import { CallsPage } from './CallsPage'

function makeCallRow(
  overrides?: Partial<CallRecordSummary>,
): CallRecordSummary {
  return {
    seqId: 1,
    callId: 'call_list_001',
    instanceGeneration: 1,
    requestId: 'req_001',
    traceId: 'trace_001',
    endpoint: '/v1/images/generations',
    method: 'POST',
    operation: 'generate',
    callerKind: 'api_key',
    apiKeyId: 'key_prod_1',
    apiKeyName: '主业务网关',
    channelId: 'chatgpt',
    lineId: 'codex',
    model: 'gpt-image-2.6',
    accountId: 'acct_op_1',
    accountLabel: 'acct_op_1',
    taskId: 'task_001',
    idempotencyOutcome: 'created',
    httpStatus: 200,
    finalStatus: 'succeeded',
    errorCode: '',
    errorStage: '',
    summary: '生图完成',
    startedAtMs: Date.parse('2026-04-01T10:00:00Z'),
    endedAtMs: Date.parse('2026-04-01T10:00:03Z'),
    durationMs: 3000,
    requestedCount: 1,
    succeededCount: 1,
    outboundAttempts: 1,
    hasImages: true,
    stagesTruncated: false,
    snapshotTruncated: false,
    ...overrides,
  }
}

function makeListResponse(
  overrides?: Partial<CallRecordsListResult>,
): CallRecordsListResult {
  const items = overrides?.items ?? [makeCallRow()]
  return {
    items,
    total: overrides?.total ?? items.length,
    page: overrides?.page ?? 1,
    pageSize: overrides?.pageSize ?? 50,
    summary: overrides?.summary ?? {
      total: items.length,
      succeeded: items.filter((i) => i.finalStatus === 'succeeded').length,
      partial: items.filter((i) => i.finalStatus === 'partial').length,
      pendingVerification: items.filter(
        (i) => i.finalStatus === 'pending_verification',
      ).length,
      rateLimited: items.filter((i) => i.finalStatus === 'rate_limited').length,
      failed: items.filter((i) => i.finalStatus === 'failed').length,
      cancelled: items.filter((i) => i.finalStatus === 'cancelled').length,
      unknown: items.filter((i) => i.finalStatus === 'unknown').length,
    },
    captureHealth: overrides?.captureHealth ?? {
      enqueued: 100,
      flushed: 100,
      droppedFull: 0,
      droppedWriteFailed: 0,
      droppedPaused: 0,
      queueDepth: 0,
      queueCapacity: 4096,
      degraded: false,
    },
    consoleGeneration: 1,
    asOf: Date.parse('2026-04-01T10:01:00Z'),
    ...overrides,
  }
}

function makeDetail(call: CallRecordSummary): CallRecordDetail {
  return {
    call,
    request: {
      headers: { 'content-type': 'application/json' },
      clientCategory: 'curl',
      idempotencyKeyPresent: false,
      params: { model: call.model, operation: call.operation, n: 1 },
    },
    response: {
      httpStatus: call.httpStatus,
      headers: { 'content-type': 'application/json' },
    },
    trace: {
      spans: [
        {
          stage: 'ingress',
          status: 'ok',
          startOffsetMs: 0,
          endOffsetMs: 10,
          durationMs: 10,
          incomplete: false,
          inProgress: false,
        },
      ],
      subEvents: [],
      stagesTruncated: false,
    },
    meta: {
      source: 'call_record',
      snapshotTruncated: false,
      stagesTruncated: false,
    },
    taskCorrelationStatus: 'none',
    relatedCallIds: [],
    task: null,
  }
}

function renderCallsPage(options?: {
  urlSearch?: CallsUrlSearch
  dataSourceOverrides?: Partial<ConsoleDataSource>
}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 1,
    displayName: '管理员',
    version: __APP_VERSION__,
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
  }

  const listCalls = vi.fn().mockResolvedValue(makeListResponse())
  const getCallDetail = vi
    .fn()
    .mockImplementation(async (id: string) =>
      makeDetail(makeCallRow({ callId: id })),
    )
  const deleteCalls = vi.fn().mockResolvedValue({
    removed: 1,
    scope: 'call_ids',
    untouchedDomains: [
      'image_tasks',
      'idempotency',
      'usage',
      'images',
      'admin_operations',
    ],
  })
  const getImageTaskDetail = vi.fn<
    (taskId: string, signal?: AbortSignal) => Promise<ImageTaskDetailResponse>
  >()

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    listCalls,
    getCallDetail,
    deleteCalls,
    getImageTaskDetail,
    ...options?.dataSourceOverrides,
  }
  const services: ConsoleServices = { auth, dataSource }
  const onUpdateUrlSearch = vi.fn()
  const onHandoffToGallery = vi.fn()
  const onHandoffToDebugPending = vi.fn()
  const onNavigateBackToSource = vi.fn()

  const view = render(
    <QueryClientProvider client={queryClient}>
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <CallsPage
            urlSearch={options?.urlSearch ?? { page_size: 50 }}
            onUpdateUrlSearch={onUpdateUrlSearch}
            onHandoffToGallery={onHandoffToGallery}
            onHandoffToDebugPending={onHandoffToDebugPending}
            onNavigateBackToSource={onNavigateBackToSource}
            todayDay="2026-04-01"
          />
        </TooltipProvider>
      </ConsoleServicesProvider>
    </QueryClientProvider>,
  )

  return {
    ...view,
    listCalls,
    getCallDetail,
    deleteCalls,
    getImageTaskDetail,
    onUpdateUrlSearch,
    onHandoffToGallery,
    onHandoffToDebugPending,
    onNavigateBackToSource,
  }
}

describe('C04 CallsPage（统一调用日志页面）', () => {
  beforeEach(() => {
    window.localStorage.clear()
    clearAllConsoleHandoffsAndReturnState()
  })

  afterEach(() => {
    vi.restoreAllMocks()
    clearAllConsoleHandoffsAndReturnState()
  })

  it('严格遵循 DawmUI v4.4（零原生 select 与 date 输入）、展示同条件统计胶囊、D3 捕获降级警示条与旧 /logs/tasks 迁移提示', async () => {
    setLegacyTasksRedirectNotice(
      {
        unmappedParams: ['status:submitting'],
        normalizedNotes: ['旧任务状态 submitting 无一一对应调用结果，已放宽为全部图片结果'],
        strippedSensitiveCount: 1,
      },
      1,
    )

    const { container } = renderCallsPage({
      urlSearch: { operation: 'image', page_size: 50 },
      dataSourceOverrides: {
        listCalls: vi.fn().mockResolvedValue(
          makeListResponse({
            items: [
              makeCallRow({
                callId: 'call_rec_01',
                httpStatus: 504,
                finalStatus: 'succeeded',
              }),
            ],
            captureHealth: {
              enqueued: 120,
              flushed: 115,
              droppedFull: 3,
              droppedWriteFailed: 2,
              droppedPaused: 0,
              queueDepth: 0,
              queueCapacity: 4096,
              degraded: true,
              firstDegradedAtMs: Date.parse('2026-04-01T09:00:00Z'),
              lastDegradedAtMs: Date.parse('2026-04-01T09:05:00Z'),
            },
          }),
        ),
      },
    })

    // 表格与 D3 降级横幅、旧迁移提示条均正确渲染
    expect(await screen.findByText('主业务网关')).toBeInTheDocument()
    const degradedBanner = screen.getByTestId('calls-capture-degraded-banner')
    expect(degradedBanner).toHaveTextContent('累计丢弃 5 条')
    expect(degradedBanner).toHaveTextContent('队列满 3')

    const legacyBanner = screen.getByTestId('calls-legacy-redirect-banner')
    expect(legacyBanner).toHaveTextContent('旧「图片任务」链接已切换')
    expect(legacyBanner).toHaveTextContent('已安全剥离 1 项')

    // 零原生 select 与 input[type="date"]
    expect(container.querySelectorAll('select')).toHaveLength(0)
    expect(container.querySelectorAll('input[type="date"]')).toHaveLength(0)

    // HTTP 504 + 最终成功标出「已恢复」
    expect(screen.getByText('504')).toBeInTheDocument()
    expect(screen.getByText('已恢复')).toBeInTheDocument()
  })

  it('受控搜索框在本地拦截疑似凭据输入（0 出站，不写 URL），并支持受控「历史执行回查」只读定位', async () => {
    const user = userEvent.setup()
    const getImageTaskDetail = vi.fn().mockResolvedValue({
      item: {
        taskId: 'task_hist_009',
        channelId: 'igly',
        lineId: 'igly',
        model: 'igly-pro',
        operation: 'generate',
        callerKind: 'api_key',
        callerLabel: '旧应用',
        accountAlias: 'acct_old',
        status: 'succeeded',
        requestedCount: 1,
        succeededCount: 1,
        elapsedMs: 4200,
        createdAt: 1775000000,
        updatedAt: 1775000004,
        generationState: 'succeeded',
        settlementState: 'settled',
        recoveryState: 'none',
        errorCode: '',
        errorHttpStatus: null,
        recoveryReasonCode: '',
        storageSummary: {
          total: 0,
          localAvailable: 0,
          stagingAvailable: 0,
          webdavAvailable: 0,
          pendingSync: 0,
          syncFailed: 0,
          expired: 0,
          unavailable: 0,
        },
      },
      artifacts: [],
      settlement: {
        state: 'settled',
        taskUsageRecorded: true,
        dedupUsageSettled: true,
        usageEntryPresent: true,
        usageEntryAggregatedOrPruned: false,
        settledCount: 1,
      },
      recovery: {
        state: 'none',
        reasonCode: '',
        canAutoRecover: false,
        externalAttempts: 0,
        maxExternalAttempts: 3,
        localAttempts: 0,
        nextAttemptAt: 0,
        deadlineAt: 0,
        source: '',
      },
      relatedLogs: { items: [], truncated: false },
      asOf: '2026-04-01T10:00:00Z',
    } satisfies ImageTaskDetailResponse)

    const { listCalls, onUpdateUrlSearch } = renderCallsPage({
      dataSourceOverrides: { getImageTaskDetail },
    })

    await screen.findByText('主业务网关')
    const initialListCalls = listCalls.mock.calls.length

    // 输入疑似 JWT 凭据 -> 本地拦截，0 出站，不写 URL
    const searchInput = screen.getByRole('textbox', { name: '搜索调用日志' })
    await user.type(searchInput, 'eyJhbGciOiJIUzI1NiJ9.payload.sig')
    expect(
      await screen.findByTestId('calls-credential-search-blocked'),
    ).toBeInTheDocument()
    expect(listCalls).toHaveBeenCalledTimes(initialListCalls)
    expect(onUpdateUrlSearch).not.toHaveBeenCalled()

    // 点击「历史执行回查」输入精确 task_id -> 同单抽屉只读展示历史账本
    await user.click(screen.getByRole('button', { name: '历史执行回查' }))
    const dialog = await screen.findByTestId('legacy-task-lookup-dialog')
    await user.type(
      within(dialog).getByLabelText(/精确任务 ID/),
      'task_hist_009',
    )
    await user.click(within(dialog).getByRole('button', { name: '只读定位查看' }))

    expect(
      await screen.findByTestId('call-detail-legacy-banner'),
    ).toHaveTextContent('历史执行账本（无原始 HTTP 入口快照）')
    expect(getImageTaskDetail).toHaveBeenCalledWith(
      'task_hist_009',
      expect.any(AbortSignal),
    )
  })

  it('显式「清理调用日志」强制二次确认并声明不触碰任务账本/防重/用量/产物/审计后调用 deleteCalls', async () => {
    const user = userEvent.setup()
    const { deleteCalls } = renderCallsPage()

    await screen.findByText('主业务网关')
    // 勾选当前行
    await user.click(
      screen.getByRole('checkbox', { name: '选择调用 call_list_001' }),
    )
    await user.click(
      screen.getByRole('button', { name: /清理调用日志 \(1\)/ }),
    )

    const cleanupDialog = await screen.findByTestId('calls-cleanup-dialog')
    expect(cleanupDialog).toHaveTextContent(
      '仅清理调用日志记录，绝不触碰任务账本、防重事实、用量、图片产物与管理审计',
    )
    await user.click(
      within(cleanupDialog).getByRole('button', { name: '下一步：二次确认' }),
    )

    const confirmBtn = await screen.findByRole('button', { name: '确认清理' })
    await user.click(confirmBtn)

    await waitFor(() => {
      expect(deleteCalls).toHaveBeenCalledWith(
        expect.objectContaining({
          callIds: ['call_list_001'],
          idempotencyKey: expect.stringMatching(/^calls-del-/),
        }),
        expect.any(AbortSignal),
      )
    })
  })

  it('消费 J04（不透明账号 ID）与 J06（稳定密钥 ID）内存交接，按精确 ID 检索且绝不写入 URL', async () => {
    publishConsoleHandoff(
      { flowId: 'J04', accountId: 'acct_opaque_999' },
      { sessionEpoch: 1 },
    )

    const { listCalls, onUpdateUrlSearch, unmount } = renderCallsPage()

    const banner = await screen.findByTestId('calls-handoff-banner')
    expect(banner).toHaveTextContent('来自账号管理')
    expect(banner).toHaveTextContent('acct_opaque_999')

    await waitFor(() => {
      expect(listCalls).toHaveBeenCalledWith(
        expect.objectContaining({ accountId: 'acct_opaque_999' }),
        expect.any(AbortSignal),
      )
    })
    expect(onUpdateUrlSearch).not.toHaveBeenCalled()
    unmount()

    // J06 稳定密钥 ID
    publishConsoleHandoff(
      { flowId: 'J06', keyId: 'key_stable_777' },
      { sessionEpoch: 1 },
    )
    const ctx2 = renderCallsPage()
    const banner2 = await screen.findByTestId('calls-handoff-banner')
    expect(banner2).toHaveTextContent('来自API 密钥')
    expect(banner2).toHaveTextContent('key_stable_777')
    await waitFor(() => {
      expect(ctx2.listCalls).toHaveBeenCalledWith(
        expect.objectContaining({ apiKeyId: 'key_stable_777' }),
        expect.any(AbortSignal),
      )
    })
  })

  it('越界页码自动通过 replace 回落至有效末页', async () => {
    const { onUpdateUrlSearch } = renderCallsPage({
      urlSearch: { page: 5, page_size: 50 },
      dataSourceOverrides: {
        listCalls: vi.fn().mockResolvedValue(
          makeListResponse({
            items: [],
            total: 60,
            page: 5,
            pageSize: 50,
          }),
        ),
      },
    })

    await waitFor(() => {
      expect(onUpdateUrlSearch).toHaveBeenCalledWith(
        { page: 2, page_size: 50 },
        { replace: true },
      )
    })
  })

  it('C1：返回快照回写完整筛选与分页至 URL，数据就绪后恢复滚动与焦点且释放恢复锁；末页回落同样不死锁', async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    const session: AuthSession = {
      phase: 'authenticated',
      authenticated: true,
      sessionEpoch: 1,
      displayName: '管理员',
      version: __APP_VERSION__,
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
    }

    const listCalls = vi
      .fn()
      .mockImplementation(async (query?: CallRecordsListQuery) => {
        if (query?.page === 2) {
          return makeListResponse({
            items: [makeCallRow({ callId: 'call_p2_target' })],
            total: 260,
            page: 2,
            pageSize: query.pageSize ?? 200,
          })
        }
        return makeListResponse({
          items: [makeCallRow({ callId: 'call_p1_item' })],
          total: 260,
          page: 1,
          pageSize: query?.pageSize ?? 50,
        })
      })
    const dataSource: ConsoleDataSource = {
      mode: 'real',
      getAccountPoolSummary: vi.fn(),
      getChannelCatalog: vi.fn(),
      getOverviewCalls: vi.fn(),
      listAccounts: vi.fn(),
      listCalls,
      getCallDetail: vi.fn(),
    }

    const onUrlWriteSpy = vi.fn()
    function StatefulCallsHarness({
      initialSearch,
    }: {
      initialSearch: CallsUrlSearch
    }) {
      const [search, setSearch] = React.useState<CallsUrlSearch>(initialSearch)
      return (
        <div>
          <h1 id="console-page-heading" tabIndex={-1}>
            调用日志
          </h1>
          <CallsPage
            urlSearch={search}
            onUpdateUrlSearch={(next, opts) => {
              onUrlWriteSpy(next, opts)
              setSearch(next)
            }}
            onHandoffToGallery={vi.fn()}
            onHandoffToDebugPending={vi.fn()}
            todayDay="2026-04-01"
          />
        </div>
      )
    }

    saveConsoleReturnSnapshot(
      '/logs',
      {
        filters: {
          operation: 'image',
          channel: 'chatgpt',
          line: 'codex',
          status: 'failed',
          http_status: 504,
          min_duration_ms: 1000,
          start_date: '2026-04-01',
          end_date: '2026-04-02',
        },
        page: 2,
        pageSize: 200,
        scrollTop: 185,
        scrollContainerSelector: '[data-slot="table-scroll"]',
        focusTargetId: 'call-detail-trigger:call_p2_target',
      },
      { sessionEpoch: 1 },
    )

    const view1 = render(
      <QueryClientProvider client={queryClient}>
        <ConsoleServicesProvider value={{ auth, dataSource }}>
          <TooltipProvider delayDuration={0}>
            <StatefulCallsHarness initialSearch={{}} />
          </TooltipProvider>
        </ConsoleServicesProvider>
      </QueryClientProvider>,
    )

    await waitFor(() => {
      expect(onUrlWriteSpy).toHaveBeenCalledWith(
        {
          operation: 'image',
          channel: 'chatgpt',
          line: 'codex',
          status: 'failed',
          http_status: 504,
          min_duration_ms: 1000,
          start_date: '2026-04-01',
          end_date: '2026-04-02',
          page: 2,
          page_size: 200,
        },
        { replace: true },
      )
    })

    const targetBtn = await screen.findByRole('button', {
      name: '查看调用详情 call_p2_target',
    })
    await waitFor(() => {
      const scroller = document.querySelector<HTMLElement>(
        '[data-slot="table-scroll"]',
      )
      expect(scroller?.scrollTop).toBe(185)
      expect(document.activeElement).toBe(targetBtn)
      expect(hasPendingReturnSnapshot('/logs', { sessionEpoch: 1 })).toBe(false)
    })
    view1.unmount()

    // 场景 2：J12 裁决后总条数缩短，原第 2 页越界回落至第 1 页，returnDomReady 必须解开且不泄漏恢复锁
    const shrinkQueryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    const shrinkListCalls = vi
      .fn()
      .mockImplementation(async (query?: CallRecordsListQuery) =>
        makeListResponse({
          items:
            (query?.page ?? 1) === 1
              ? [makeCallRow({ callId: 'call_p1_remaining' })]
              : [],
          total: 10,
          page: query?.page ?? 1,
          pageSize: query?.pageSize ?? 50,
        }),
      )
    const shrinkDataSource: ConsoleDataSource = {
      ...dataSource,
      listCalls: shrinkListCalls,
    }
    onUrlWriteSpy.mockClear()

    saveConsoleReturnSnapshot(
      '/logs',
      {
        filters: { status: 'pending_verification' },
        page: 2,
        pageSize: 50,
        scrollTop: 90,
        scrollContainerSelector: '[data-slot="table-scroll"]',
        focusTargetId: 'call-detail-trigger:call_p2_gone',
      },
      { sessionEpoch: 1 },
    )

    render(
      <QueryClientProvider client={shrinkQueryClient}>
        <ConsoleServicesProvider
          value={{ auth, dataSource: shrinkDataSource }}
        >
          <TooltipProvider delayDuration={0}>
            <StatefulCallsHarness initialSearch={{}} />
          </TooltipProvider>
        </ConsoleServicesProvider>
      </QueryClientProvider>,
    )

    await screen.findByRole('button', {
      name: '查看调用详情 call_p1_remaining',
    })
    await waitFor(() => {
      expect(hasPendingReturnSnapshot('/logs', { sessionEpoch: 1 })).toBe(false)
      expect(document.activeElement).toBe(
        document.getElementById('console-page-heading'),
      )
    })
  })

  it('C2：J08 图库「查看来源」仅带 legacyTaskId 时先查 /api/calls?task_id=...，精准区分 1 条 / ≥2 条 / 0 条与管理员诊断', async () => {
    const makeLegacyDetail = (
      taskId: string,
      callerKind: 'api_key' | 'admin_diagnostic' = 'api_key',
    ): ImageTaskDetailResponse => ({
      item: {
        taskId,
        channelId: 'chatgpt',
        lineId: 'web',
        model: 'gpt-image-2.6',
        operation: 'generate',
        callerKind,
        callerLabel: callerKind === 'admin_diagnostic' ? '管理员单图检测' : '旧网关',
        accountAlias: 'acct_1',
        status: 'succeeded',
        requestedCount: 1,
        succeededCount: 1,
        elapsedMs: 3200,
        createdAt: 1775000000,
        updatedAt: 1775000003,
        generationState: 'succeeded',
        settlementState: 'settled',
        recoveryState: 'none',
        errorCode: '',
        errorHttpStatus: null,
        recoveryReasonCode: '',
        storageSummary: {
          total: 0,
          localAvailable: 0,
          stagingAvailable: 0,
          webdavAvailable: 0,
          pendingSync: 0,
          syncFailed: 0,
          expired: 0,
          unavailable: 0,
        },
      },
      artifacts: [],
      settlement: {
        state: 'settled',
        taskUsageRecorded: true,
        dedupUsageSettled: true,
        usageEntryPresent: true,
        usageEntryAggregatedOrPruned: false,
        settledCount: 1,
      },
      recovery: {
        state: 'none',
        reasonCode: '',
        canAutoRecover: false,
        externalAttempts: 0,
        maxExternalAttempts: 3,
        localAttempts: 0,
        nextAttemptAt: 0,
        deadlineAt: 0,
        source: '',
      },
      relatedLogs: { items: [], truncated: false },
      asOf: '2026-04-01T10:00:00Z',
    })

    // 1. 命中恰好 1 条调用 → 自动打开该条 kind: 'call' 统一详情抽屉，不查旧账本
    publishConsoleHandoff(
      {
        flowId: 'J08',
        legacyTaskId: 'task_j08_single',
        sourceKind: 'legacy_task',
      },
      { sessionEpoch: 1 },
    )
    const getCallDetail1 = vi
      .fn()
      .mockResolvedValue(makeDetail(makeCallRow({ callId: 'call_j08_one' })))
    const getImageTaskDetail1 = vi.fn()
    const listCalls1 = vi.fn().mockResolvedValue(
      makeListResponse({
        items: [
          makeCallRow({ callId: 'call_j08_one', taskId: 'task_j08_single' }),
        ],
        total: 1,
      }),
    )
    const v1 = renderCallsPage({
      dataSourceOverrides: {
        listCalls: listCalls1,
        getCallDetail: getCallDetail1,
        getImageTaskDetail: getImageTaskDetail1,
      },
    })
    await waitFor(() => {
      expect(listCalls1).toHaveBeenCalledWith(
        expect.objectContaining({ taskId: 'task_j08_single' }),
        expect.any(AbortSignal),
      )
      expect(getCallDetail1).toHaveBeenCalledWith(
        'call_j08_one',
        expect.any(AbortSignal),
      )
    })
    expect(getImageTaskDetail1).not.toHaveBeenCalled()
    expect(await screen.findByTestId('call-detail-drawer')).toBeInTheDocument()
    v1.unmount()

    // 2. 命中 ≥2 条共享同一任务的调用 → 留列表展示全部关联调用与明确提示，绝不猜测打开其中一条
    publishConsoleHandoff(
      {
        flowId: 'J08',
        legacyTaskId: 'task_j08_shared',
        sourceKind: 'legacy_task',
      },
      { sessionEpoch: 1 },
    )
    const getCallDetail2 = vi.fn()
    const getImageTaskDetail2 = vi.fn()
    const listCalls2 = vi.fn().mockResolvedValue(
      makeListResponse({
        items: [
          makeCallRow({
            callId: 'call_j08_shared_a',
            taskId: 'task_j08_shared',
          }),
          makeCallRow({
            callId: 'call_j08_shared_b',
            taskId: 'task_j08_shared',
          }),
        ],
        total: 2,
      }),
    )
    const v2 = renderCallsPage({
      dataSourceOverrides: {
        listCalls: listCalls2,
        getCallDetail: getCallDetail2,
        getImageTaskDetail: getImageTaskDetail2,
      },
    })
    const banner2 = await screen.findByTestId('calls-handoff-banner')
    await waitFor(() => {
      expect(banner2).toHaveTextContent(
        '共有 2 笔请求关联该图片任务，已全部列出供核对（不猜测唯一发起者）',
      )
    })
    expect(
      screen.getByRole('button', { name: '查看调用详情 call_j08_shared_a' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '查看调用详情 call_j08_shared_b' }),
    ).toBeInTheDocument()
    expect(screen.queryByTestId('call-detail-drawer')).not.toBeInTheDocument()
    expect(getCallDetail2).not.toHaveBeenCalled()
    expect(getImageTaskDetail2).not.toHaveBeenCalled()
    v2.unmount()

    // 3. 命中 0 条调用 → 回退打开 kind: 'legacy_task' 历史执行账本抽屉
    publishConsoleHandoff(
      {
        flowId: 'J08',
        legacyTaskId: 'task_j08_legacy_zero',
        sourceKind: 'legacy_task',
      },
      { sessionEpoch: 1 },
    )
    const getImageTaskDetail3 = vi
      .fn()
      .mockResolvedValue(makeLegacyDetail('task_j08_legacy_zero'))
    const listCalls3 = vi.fn().mockResolvedValue(
      makeListResponse({
        items: [],
        total: 0,
      }),
    )
    const v3 = renderCallsPage({
      dataSourceOverrides: {
        listCalls: listCalls3,
        getImageTaskDetail: getImageTaskDetail3,
      },
    })
    await waitFor(() => {
      expect(listCalls3).toHaveBeenCalledWith(
        expect.objectContaining({ taskId: 'task_j08_legacy_zero' }),
        expect.any(AbortSignal),
      )
      expect(getImageTaskDetail3).toHaveBeenCalledWith(
        'task_j08_legacy_zero',
        expect.any(AbortSignal),
      )
    })
    expect(
      await screen.findByTestId('call-detail-legacy-banner'),
    ).toHaveTextContent('历史执行账本（无原始 HTTP 入口快照）')
    v3.unmount()

    // 4. sourceKind === 'admin_diagnostic' → 直接打开管理员诊断账本抽屉，不以 task_id 查 /api/calls
    publishConsoleHandoff(
      {
        flowId: 'J08',
        legacyTaskId: 'task_j08_diag_only',
        sourceKind: 'admin_diagnostic',
      },
      { sessionEpoch: 1 },
    )
    const getImageTaskDetail4 = vi
      .fn()
      .mockResolvedValue(
        makeLegacyDetail('task_j08_diag_only', 'admin_diagnostic'),
      )
    const listCalls4 = vi.fn().mockResolvedValue(makeListResponse())
    const v4 = renderCallsPage({
      dataSourceOverrides: {
        listCalls: listCalls4,
        getImageTaskDetail: getImageTaskDetail4,
      },
    })
    expect(
      await screen.findByTestId('call-detail-legacy-banner'),
    ).toHaveTextContent('管理员单图检测执行记录')
    expect(getImageTaskDetail4).toHaveBeenCalledWith(
      'task_j08_diag_only',
      expect.any(AbortSignal),
    )
    expect(listCalls4).not.toHaveBeenCalledWith(
      expect.objectContaining({ taskId: 'task_j08_diag_only' }),
      expect.any(AbortSignal),
    )
    v4.unmount()
  })

  it('NIT-2/3/4/5：渠道与线路联动、搜索框 maxLength=128、清理二次确认 Esc 守卫与 J01 有界只读重查', async () => {
    const user = userEvent.setup()

    // 1. 搜索框 maxLength=128 + 渠道与线路下拉联动 + 清理弹层嵌套 Esc 守卫
    const view = renderCallsPage({
      urlSearch: { channel: 'vivify', page_size: 50 },
    })
    await screen.findByText('主业务网关')

    const searchInput = screen.getByRole('textbox', { name: '搜索调用日志' })
    expect(searchInput).toHaveAttribute('maxlength', '128')

    // 已选渠道为 vivify 时，线路下拉仅显示「全部线路」与「Vivify」，不出现无响应的 ChatGPT/igly 选项
    await user.click(screen.getByRole('combobox', { name: '线路筛选' }))
    expect(
      await screen.findByRole('option', { name: '全部线路' }),
    ).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'Vivify' })).toBeInTheDocument()
    expect(
      screen.queryByRole('option', { name: 'ChatGPT Web' }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('option', { name: 'igly' }),
    ).not.toBeInTheDocument()
    await user.keyboard('{Escape}')

    // 打开清理弹窗并进入二次确认弹窗 → 按 Esc 仅关二次确认，外层范围选择弹层保持打开
    await user.click(screen.getByRole('button', { name: /^清理调用日志/ }))
    const cleanupDialog = await screen.findByTestId('calls-cleanup-dialog')
    await user.click(
      within(cleanupDialog).getByRole('button', { name: '下一步：二次确认' }),
    )
    expect(
      await screen.findByRole('button', { name: '确认清理' }),
    ).toBeInTheDocument()

    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(
        screen.queryByRole('button', { name: '确认清理' }),
      ).not.toBeInTheDocument()
    })
    expect(screen.getByTestId('calls-cleanup-dialog')).toBeInTheDocument()
    view.unmount()

    // 2. NIT-3：J01 携带 allowBoundedRecheck: true 遇 404 执行有界只读重查
    vi.useFakeTimers()
    try {
      const notFoundErr = new ConsoleServiceError({
        kind: 'validation',
        status: 404,
        code: 'call_not_found',
        message: '未找到调用记录',
        outcomeUnknown: false,
      })
      const getCallDetail = vi
        .fn()
        .mockRejectedValueOnce(notFoundErr)
        .mockResolvedValueOnce(
          makeDetail(makeCallRow({ callId: 'call_j01_recheck' })),
        )

      publishConsoleHandoff(
        {
          flowId: 'J01',
          callId: 'call_j01_recheck',
          allowBoundedRecheck: true,
        },
        { sessionEpoch: 1 },
      )

      renderCallsPage({
        dataSourceOverrides: { getCallDetail },
      })

      await act(async () => {
        await Promise.resolve()
        await Promise.resolve()
      })
      expect(screen.getByTestId('call-detail-rechecking')).toHaveTextContent(
        '第 1/3 次',
      )

      await act(async () => {
        await vi.advanceTimersByTimeAsync(CALL_J03_RECHECK_INTERVAL_MS)
      })
      expect(getCallDetail).toHaveBeenCalledTimes(2)
      expect(
        screen.getByTestId('call-detail-section-overview'),
      ).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })
})

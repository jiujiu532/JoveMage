import * as React from 'react'
import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router'
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Toaster } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  PENDING_LOGS_SUB_TAB_TTL_MS,
  clearPendingLogsSubTabIfNotTargeting,
  consumePendingLogsSubTab,
  setPendingLogsSubTab,
  setPendingLogsSubTabSessionEpochReader,
} from '@/components/layout/consoleRouteNav'
import { TooltipProvider } from '@/components/ui/tooltip'
import {
  ConsoleServiceError,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type FetchPrivateMediaOptions,
  type ImageTaskDetailResponse,
  type ImageTasksListResponse,
  type PrivateMediaBlobResult,
  type RuntimeLogsResponse,
  type SystemLogItem,
  type SystemLogsDeleteInput,
  type SystemLogsDeleteResult,
  type SystemLogsResponse,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  readRuntimeLogsLimitPreference,
  readSystemLogsPageSizePreference,
  writeRuntimeLogsLimitPreference,
  writeSystemLogsPageSizePreference,
} from '@/lib/preferences'
import type { LogsUrlSearch } from '@/lib/routes'
import { createConsoleQueryClient, createConsoleRouter } from '@/router'
import { LogsPage, type LogsPageProps } from './LogsPage'
import { stripForbiddenTokensDeep } from './logsFormat'
import { resolveCorrelatedImageTask } from './logTaskCorrelation'

interface Deferred<T> {
  promise: Promise<T>
  resolve: (value: T) => void
  reject: (reason?: unknown) => void
}

function createDeferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function createTestAuth(initialEpoch = 1): {
  auth: ConsoleAuthService
  setSession: (patch: Partial<AuthSession>) => void
} {
  let current: AuthSession = {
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
    getSession: () => current,
    subscribe: (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    initialize: vi.fn(async () => current),
    recheckSetup: vi.fn(async () => current),
    recheckSession: vi.fn(async () => current),
    login: vi.fn(async () => current),
    logout: vi.fn(async () => ({ status: 'logged_out' as const })),
  }
  return {
    auth,
    setSession: (patch) => {
      current = { ...current, ...patch }
      listeners.forEach((fn) => fn())
    },
  }
}

function makeSystemLog(
  overrides: Partial<SystemLogItem> & { rowKey: string },
): SystemLogItem {
  const { rowKey, detail, rawWireItem, ...rest } = overrides
  const id = rest.id !== undefined ? rest.id : rowKey
  const hasServerId =
    rest.hasServerId !== undefined ? rest.hasServerId : Boolean(id)
  return {
    id,
    hasServerId,
    rowKey,
    timestamp: '2026-12-30T08:00:00Z',
    type: 'call',
    channel: 'chatgpt',
    status: 'success',
    endpoint: '/v1/images/generations',
    model: 'gpt-image-2.6',
    account: 'acc-01',
    accountId: 'acc-01',
    conversationId: '',
    durationMs: 1450,
    summary: '文生图成功',
    detail: {
      statusCode: 200,
      endpoint: '/v1/images/generations',
      model: 'gpt-image-2.6',
      channel: 'chatgpt',
      callerKind: 'api_key',
      apiKeyId: 'key-prod-01',
      taskId: 'task-chatgpt-001',
      ...detail,
    },
    rawWireItem: rawWireItem ?? {
      id: id ?? undefined,
      type: rest.type ?? 'call',
      channel: rest.channel ?? 'chatgpt',
      status: rest.status ?? 'success',
      summary: rest.summary ?? '文生图成功',
      detail: {
        task_id: detail?.taskId ?? 'task-chatgpt-001',
      },
    },
    ...rest,
  }
}

function makeSystemLogsResponse(
  items: SystemLogItem[],
  overrides?: Partial<SystemLogsResponse>,
): SystemLogsResponse {
  return {
    items,
    total: 128,
    limit: 20,
    offset: 0,
    hasMore: true,
    facets: {
      statuses: { success: 100, failed: 20, limited: 8 },
      endpoints: { '/v1/images/generations': 90, '/v1/images/edits': 38 },
      models: { 'gpt-image-2.6': 95, 'vivify-v2': 33 },
      accounts: { 'acc-id-001': 70, 'acc-id-002': 58 },
    },
    stats: {
      total: 128,
      success: 100,
      failed: 20,
      limited: 8,
      image: 128,
    },
    facetsScope: 'sql',
    statsScope: 'sql',
    totalScope: 'sql',
    ...overrides,
  }
}

function makeRuntimeLogsResponse(
  overrides?: Partial<RuntimeLogsResponse>,
): RuntimeLogsResponse {
  return {
    items: [
      {
        id: 'rt-2',
        time: '2026-12-30 16:00:05',
        level: 'error',
        message: 'upstream timeout on chatgpt web',
        source: 'memory',
      },
      {
        id: 'rt-1',
        time: '2026-12-30 16:00:01',
        level: 'info',
        message: 'server started',
        source: 'memory',
      },
    ],
    total: 2,
    limit: 500,
    offset: 0,
    sources: {
      memory: true,
      files: [],
    },
    memoryCapacity: 1000,
    ...overrides,
  }
}

function makeTaskDetailResponse(
  overrides?: Partial<ImageTaskDetailResponse>,
): ImageTaskDetailResponse {
  return {
    item: {
      taskId: 'task-chatgpt-001',
      createdAt: 1767081600,
      updatedAt: 1767081610,
      operation: 'generate',
      channelId: 'chatgpt',
      lineId: 'web',
      model: 'gpt-image-2.6',
      callerKind: 'api_key',
      callerLabel: '生产网关',
      status: 'succeeded',
      requestedCount: 1,
      succeededCount: 1,
      elapsedMs: 2400,
      generationState: 'succeeded',
      settlementState: 'settled',
      storageSummary: {
        total: 1,
        localAvailable: 1,
        stagingAvailable: 0,
        webdavAvailable: 0,
        pendingSync: 0,
        syncFailed: 0,
        expired: 0,
        unavailable: 0,
      },
      recoveryState: 'none',
      recoveryReasonCode: '',
      accountAlias: 'acc-01',
      errorCode: '',
      errorHttpStatus: null,
    },
    artifacts: [
      {
        imageIndex: 0,
        rel: '2026-12-30/task-chatgpt-001-0.png',
        url: '/images/2026-12-30/task-chatgpt-001-0.png',
        thumbnailUrl: '/image-thumbnails/2026-12-30/task-chatgpt-001-0.png',
        mimeType: 'image/png',
        size: 102400,
        width: 1024,
        height: 1024,
        storageMode: 'local',
        replicaStatus: 'available',
        readable: true,
        statusCode: 'available',
        local: true,
        webdav: false,
        localAvailable: true,
        webdavAvailable: false,
        stagingAvailable: false,
        expired: false,
        localExpired: false,
        remoteExpired: false,
        remoteExpiresInSeconds: null,
        webdavNodeId: '',
        webdavNodeDisabled: false,
        lastSyncError: '',
      },
    ],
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
      maxExternalAttempts: 0,
      localAttempts: 0,
      nextAttemptAt: 0,
      deadlineAt: 0,
      source: '',
    },
    relatedLogs: {
      items: [],
      truncated: false,
    },
    asOf: '2026-12-30T08:05:00Z',
    ...overrides,
  }
}

function makeTasksListResponse(): ImageTasksListResponse {
  return {
    items: [],
    total: 0,
    page: 1,
    pageSize: 20,
    asOf: '2026-12-30T08:05:00Z',
  }
}

function createMockDataSource(
  overrides?: Partial<ConsoleDataSource>,
): ConsoleDataSource {
  return {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    listSystemLogs: vi.fn(async () =>
      makeSystemLogsResponse([
        makeSystemLog({ rowKey: 'log-1', id: 'log-1' }),
        makeSystemLog({
          rowKey: 'log-2',
          id: 'log-2',
          status: 'failed',
          summary: '上游超时',
          detail: {
            statusCode: 504,
            taskId: '',
          },
        }),
      ]),
    ),
    deleteSystemLogs: vi.fn(
      async ({ ids }): Promise<SystemLogsDeleteResult> => ({
        removed: ids.length,
        generation: 2,
        currentGeneration: 2,
        previousGeneration: 1,
        idempotent: false,
        degraded: false,
      }),
    ),
    listRuntimeLogs: vi.fn(async () => makeRuntimeLogsResponse()),
    listImageTasks: vi.fn(async () => makeTasksListResponse()),
    getImageTaskDetail: vi.fn(async () => makeTaskDetailResponse()),
    fetchPrivateMediaBlob: vi.fn(
      async (): Promise<PrivateMediaBlobResult> => ({
        blob: new Blob(['png'], { type: 'image/png' }),
        objectUrl: 'blob:mock-preview',
        contentType: 'image/png',
        size: 3,
        revoke: vi.fn(),
      }),
    ),
    ...overrides,
  }
}

function renderLogsPage(
  propsOverride?: Partial<LogsPageProps>,
  dataSourceOverride?: Partial<ConsoleDataSource>,
) {
  const { auth, setSession } = createTestAuth()
  const dataSource = createMockDataSource(dataSourceOverride)
  const onUpdateLogsUrlSearch = vi.fn()
  const onUpdateTasksUrlSearch = vi.fn()
  const onNavigateToTasks = vi.fn()
  const onNavigateToLogs = vi.fn()
  const onHandoffToGallery = vi.fn()
  const onHandoffToDebugPending = vi.fn()
  const onPageTitleChange = vi.fn()

  const props: LogsPageProps = {
    activeTab: 'system',
    logsUrlSearch: { page_size: 20 },
    onUpdateLogsUrlSearch,
    tasksUrlSearch: { page_size: 20 },
    onUpdateTasksUrlSearch,
    onNavigateToTasks,
    onNavigateToLogs,
    onHandoffToGallery,
    onHandoffToDebugPending,
    onPageTitleChange,
    ...propsOverride,
  }

  const rendered = render(
    <ConsoleServicesProvider value={{ dataSource, auth }}>
      <TooltipProvider>
        <h1 id="console-page-heading" tabIndex={-1}>
          日志管理
        </h1>
        <LogsPage {...props} />
        <Toaster />
      </TooltipProvider>
    </ConsoleServicesProvider>,
  )

  return {
    ...rendered,
    auth,
    setSession,
    dataSource,
    onUpdateLogsUrlSearch,
    onUpdateTasksUrlSearch,
    onNavigateToTasks,
    onNavigateToLogs,
    onHandoffToGallery,
    onHandoffToDebugPending,
    onPageTitleChange,
  }
}

beforeEach(() => {
  window.localStorage.clear()
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

// ---------------------------------------------------------------------------
// 1. resolveCorrelatedImageTask 单元测试（严格按 design.md §3）
// ---------------------------------------------------------------------------

describe('resolveCorrelatedImageTask', () => {
  it('拒绝账号类型日志（type=account）', () => {
    const log = makeSystemLog({
      rowKey: 'acc-log',
      type: 'account',
      rawWireItem: { type: 'account', detail: { task_id: 'task-1' } },
      detail: { taskId: 'task-1', callerKind: 'api_key', apiKeyId: 'k1' },
    })
    const res = resolveCorrelatedImageTask(log)
    expect(res.ok).toBe(false)
    if (!res.ok) expect(res.reason).toBe('not_call_log')
  })

  it('绝不从 summary / traceId / call- 前缀猜测任务号', () => {
    const log = makeSystemLog({
      rowKey: 'call-999',
      id: 'call-999',
      summary: 'task_id=task-guessed-01',
      detail: {
        taskId: '',
        traceId: 'task-trace-01',
        callerKind: 'api_key',
        apiKeyId: 'key-1',
      },
    })
    const res = resolveCorrelatedImageTask(log)
    expect(res.ok).toBe(false)
    if (!res.ok) expect(res.reason).toBe('missing_task_id')
  })

  it('拒绝非法任务号（路径穿越或非法字符）', () => {
    const log = makeSystemLog({
      rowKey: 'bad-id',
      detail: { taskId: '../etc/passwd', callerKind: 'api_key', apiKeyId: 'k1' },
    })
    const res = resolveCorrelatedImageTask(log)
    expect(res.ok).toBe(false)
    if (!res.ok) expect(res.reason).toBe('invalid_task_id')
  })

  it('拒绝非法历史渠道及顶层/明细渠道冲突', () => {
    const invalidCh = makeSystemLog({
      rowKey: 'bad-ch',
      channel: 'firefly',
      detail: {
        taskId: 'task-1',
        channel: 'firefly',
        callerKind: 'api_key',
        apiKeyId: 'k1',
      },
    })
    const r1 = resolveCorrelatedImageTask(invalidCh)
    expect(r1.ok).toBe(false)
    if (!r1.ok) expect(r1.reason).toBe('invalid_channel')

    const mismatchCh = makeSystemLog({
      rowKey: 'mismatch-ch',
      channel: 'chatgpt',
      detail: {
        taskId: 'task-1',
        channel: 'vivify',
        callerKind: 'api_key',
        apiKeyId: 'k1',
      },
    })
    const r2 = resolveCorrelatedImageTask(mismatchCh)
    expect(r2.ok).toBe(false)
    if (!r2.ok) expect(r2.reason).toBe('channel_mismatch')
  })

  it('核验 callerKind 与密钥标识一致性：api_key 缺 ID / 双键冲突 / admin_diagnostic 带键 / 未知类型均拒绝', () => {
    const missingKey = makeSystemLog({
      rowKey: 'm1',
      detail: {
        taskId: 'task-1',
        channel: 'chatgpt',
        callerKind: 'api_key',
        apiKeyId: '',
        keyId: '',
      },
    })
    expect(resolveCorrelatedImageTask(missingKey)).toMatchObject({
      ok: false,
      reason: 'api_key_missing_id',
    })

    const conflictKey = makeSystemLog({
      rowKey: 'm2',
      detail: {
        taskId: 'task-1',
        channel: 'chatgpt',
        callerKind: 'api_key',
        apiKeyId: 'key-a',
        keyId: 'key-b',
      },
    })
    expect(resolveCorrelatedImageTask(conflictKey)).toMatchObject({
      ok: false,
      reason: 'api_key_id_conflict',
    })

    const diagWithKey = makeSystemLog({
      rowKey: 'm3',
      detail: {
        taskId: 'task-1',
        channel: 'chatgpt',
        callerKind: 'admin_diagnostic',
        apiKeyId: 'key-a',
      },
    })
    expect(resolveCorrelatedImageTask(diagWithKey)).toMatchObject({
      ok: false,
      reason: 'admin_diagnostic_with_key_id',
    })

    const unknownCaller = makeSystemLog({
      rowKey: 'm4',
      detail: {
        taskId: 'task-1',
        channel: 'chatgpt',
        callerKind: 'robot_script',
      },
    })
    expect(resolveCorrelatedImageTask(unknownCaller)).toMatchObject({
      ok: false,
      reason: 'unknown_caller_kind',
    })
  })

  it('缺失 callerKind 时允许关联并给出明确未核验密钥归属提示', () => {
    const missingCaller = makeSystemLog({
      rowKey: 'mc',
      channel: 'vivify',
      rawWireItem: {
        type: 'call',
        channel: 'vivify',
        detail: { task_id: 'task-v-1' },
      },
      detail: {
        taskId: 'task-v-1',
        channel: 'vivify',
        callerKind: '',
        apiKeyId: '',
        keyId: '',
      },
    })
    const res = resolveCorrelatedImageTask(missingCaller)
    expect(res).toEqual({
      ok: true,
      taskId: 'task-v-1',
      expectedChannel: 'vivify',
      callerKindMissingWarning: true,
      warningMessage: '调用方信息缺省，未核验密钥归属',
    })
  })
})

// ---------------------------------------------------------------------------
// 2. LogsPage 三段页签与隔离
// ---------------------------------------------------------------------------

describe('LogsPage 页签切换与冷开隔离', () => {
  it('冷开 activeTab="tasks" 时绝不请求 /api/logs 或 /api/runtime-logs', async () => {
    const ctx = renderLogsPage({ activeTab: 'tasks' })

    await waitFor(() => {
      expect(ctx.dataSource.listImageTasks).toHaveBeenCalledTimes(1)
    })
    expect(ctx.dataSource.listSystemLogs).not.toHaveBeenCalled()
    expect(ctx.dataSource.listRuntimeLogs).not.toHaveBeenCalled()
    expect(ctx.onPageTitleChange).toHaveBeenCalledWith('图片任务')
    expect(ctx.container.querySelectorAll('select')).toHaveLength(0)
  })

  it('/logs 页内切换系统日志与运行日志不修改 URL 并联动更新标题', async () => {
    const user = userEvent.setup()
    const ctx = renderLogsPage({ activeTab: 'system' })

    await waitFor(() => {
      expect(ctx.dataSource.listSystemLogs).toHaveBeenCalledTimes(1)
    })
    expect(ctx.onPageTitleChange).toHaveBeenCalledWith('系统日志')
    // 零原生 <select> 与零原生 <input type="date">
    expect(ctx.container.querySelectorAll('select')).toHaveLength(0)
    expect(ctx.container.querySelectorAll('input[type="date"]')).toHaveLength(0)

    await user.click(screen.getByRole('button', { name: '运行日志' }))
    await waitFor(() => {
      expect(ctx.dataSource.listRuntimeLogs).toHaveBeenCalledTimes(1)
    })
    expect(ctx.onUpdateLogsUrlSearch).not.toHaveBeenCalled()
    expect(ctx.onPageTitleChange).toHaveBeenCalledWith('运行日志')

    await user.click(screen.getByRole('button', { name: '图片任务' }))
    expect(ctx.onNavigateToTasks).toHaveBeenCalledTimes(1)
  })
})

// ---------------------------------------------------------------------------
// 3. 系统日志：统计口径、503 诚实报错、导出当前页、删除闭环
// ---------------------------------------------------------------------------

describe('SystemLogsPanel 核心业务约束', () => {
  it('裸进读本地页长偏好、带参链接不覆写偏好；严格展示服务端统计与 scope', async () => {
    writeSystemLogsPageSizePreference(50)
    const bareCtx = renderLogsPage({ logsUrlSearch: {} })
    await waitFor(() => {
      expect(bareCtx.onUpdateLogsUrlSearch).toHaveBeenCalledWith(
        { page_size: 50 },
        { replace: true },
      )
    })
    bareCtx.unmount()

    const sharedCtx = renderLogsPage({
      logsUrlSearch: { channel: 'chatgpt' } as LogsUrlSearch,
    })
    await waitFor(() => {
      expect(sharedCtx.onUpdateLogsUrlSearch).toHaveBeenCalledWith(
        { channel: 'chatgpt', page_size: 20 },
        { replace: true },
      )
    })
    expect(readSystemLogsPageSizePreference()).toBe(50)

    const statsBar = await screen.findByTestId('system-logs-stats')
    expect(statsBar).toHaveTextContent(/共\s*128/)
    expect(statsBar).toHaveTextContent(/成功\s*100/)
    expect(statsBar).toHaveTextContent(/失败\s*20/)
    expect(statsBar).toHaveTextContent(/限流\s*8/)
    expect(statsBar).toHaveTextContent(/生图\s*128/)
    // 已删除 Row 2 统计胶囊后方孤立的 ⓘ 信息按钮
    expect(
      within(statsBar).queryByRole('button', {
        name: '查看统计与分面口径说明',
      }),
    ).not.toBeInTheDocument()
  })

  it('SQL 读取 503 失败诚实展示错误态，绝不显示为空集', async () => {
    renderLogsPage(
      {},
      {
        listSystemLogs: vi.fn(async () => {
          throw new ConsoleServiceError({
            kind: 'unavailable',
            status: 503,
            message: 'SQLite 日志查询暂不可用',
          })
        }),
      },
    )

    expect(await screen.findByText('系统日志读取失败')).toBeInTheDocument()
    expect(screen.getByText('SQLite 日志查询暂不可用')).toBeInTheDocument()
    expect(screen.queryByText('暂无系统日志')).not.toBeInTheDocument()
  })

  it('同条件手动刷新失败保留旧页数据并禁用删除写操作', async () => {
    const user = userEvent.setup()
    let callIdx = 0
    const listMock = vi.fn(async () => {
      callIdx += 1
      if (callIdx === 1) {
        return makeSystemLogsResponse([
          makeSystemLog({ rowKey: 'log-1', id: 'log-1', summary: '第一页旧数据' }),
        ])
      }
      throw new ConsoleServiceError({
        kind: 'unavailable',
        status: 503,
        message: '后端暂时不可用',
      })
    })

    renderLogsPage({}, { listSystemLogs: listMock })
    expect(await screen.findByText('第一页旧数据')).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '删除日志 log-1' }),
    ).not.toBeDisabled()

    await user.click(screen.getByRole('button', { name: '刷新系统日志' }))
    expect(
      await screen.findByText(/刷新失败，当前展示上次成功结果/),
    ).toBeInTheDocument()
    expect(screen.getByText('第一页旧数据')).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '删除日志 log-1' }),
    ).toBeDisabled()
  })

  it('导出当前页脱敏 JSON 与勾选无关、剔除 resolution_token 并立即 revokeObjectURL', async () => {
    const user = userEvent.setup()
    let capturedBlob: Blob | null = null
    const createObjUrlSpy = vi
      .spyOn(URL, 'createObjectURL')
      .mockImplementation((blob: Blob | MediaSource) => {
        capturedBlob = blob as Blob
        return 'blob:export-test'
      })
    const revokeSpy = vi
      .spyOn(URL, 'revokeObjectURL')
      .mockImplementation(() => {})
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})

    renderLogsPage(
      {},
      {
        listSystemLogs: vi.fn(async () =>
          makeSystemLogsResponse([
            makeSystemLog({
              rowKey: 'log-a',
              id: 'log-a',
              rawWireItem: {
                id: 'log-a',
                summary: 'A',
                resolution_token: 'secret-token-must-strip',
              },
            }),
            makeSystemLog({
              rowKey: 'log-b',
              id: 'log-b',
              rawWireItem: { id: 'log-b', summary: 'B' },
            }),
          ]),
        ),
      },
    )

    // 仅勾选 1 条
    const cb = await screen.findByRole('checkbox', { name: '选择日志 log-a' })
    await user.click(cb)

    await user.click(screen.getByRole('button', { name: '导出系统日志' }))
    await user.click(
      await screen.findByRole('button', { name: /导出当前页 JSON/ }),
    )

    expect(createObjUrlSpy).toHaveBeenCalledTimes(1)
    expect(revokeSpy).toHaveBeenCalledWith('blob:export-test')
    expect(capturedBlob).not.toBeNull()

    const text = await new Promise<string>((resolve, reject) => {
      const reader = new FileReader()
      reader.onload = () => resolve(String(reader.result ?? ''))
      reader.onerror = () => reject(reader.error)
      reader.readAsText(capturedBlob!)
    })
    const parsed = JSON.parse(text) as {
      exported_at: string
      page: number
      total: number
      logs: Array<Record<string, unknown>>
    }
    expect(parsed.page).toBe(1)
    expect(parsed.total).toBe(128)
    expect(parsed.logs).toHaveLength(2)
    expect(text).not.toContain('secret-token-must-strip')
  })

  it('缺失服务端真实 ID 的行不可勾选或删除；取消零写；确认仅发 { ids } 并如实汇报 removed=0 与 degraded', async () => {
    const user = userEvent.setup()
    const deleteMock = vi.fn(
      async (
        _input: SystemLogsDeleteInput,
        _signal?: AbortSignal,
      ): Promise<SystemLogsDeleteResult> => ({
        removed: 0,
        generation: 1,
        currentGeneration: 1,
        previousGeneration: 1,
        idempotent: false,
        degraded: true,
      }),
    )

    renderLogsPage(
      {},
      {
        listSystemLogs: vi.fn(async () =>
          makeSystemLogsResponse([
            makeSystemLog({ rowKey: 'real-id-1', id: 'real-id-1', hasServerId: true }),
            makeSystemLog({
              rowKey: 'row-placeholder-2',
              id: null,
              hasServerId: false,
              summary: '无真实ID行',
            }),
          ]),
        ),
        deleteSystemLogs: deleteMock,
      },
    )

    expect(await screen.findByText('无真实ID行')).toBeInTheDocument()
    expect(
      screen.queryByRole('checkbox', { name: /row-placeholder-2/ }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: /删除日志 row-placeholder-2/ }),
    ).not.toBeInTheDocument()

    // 未勾选时绝不常驻红色批量删除按钮
    expect(
      screen.queryByTestId('system-logs-bulk-dock'),
    ).not.toBeInTheDocument()

    // 全选本页只应选中 1 条真实 ID，此时按需浮现固定居中画布的 BulkActionDock（.dk-bulk-dock）
    await user.click(screen.getByRole('checkbox', { name: '全选本页可删日志' }))
    const bulkDock = await screen.findByTestId('system-logs-bulk-dock')
    expect(bulkDock.querySelector('.dk-bulk-dock')).not.toBeNull()
    const batchBtn = within(bulkDock).getByRole('button', {
      name: '删除',
    })
    await user.click(batchBtn)

    // 验证确认框包含非破坏边界说明，点击取消零写
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent(
      '删除日志不会删除图片任务、图库产物或累计计量',
    )
    await user.click(within(dialog).getByRole('button', { name: '取消' }))
    expect(deleteMock).not.toHaveBeenCalled()

    // 再次打开并确认删除
    await user.click(batchBtn)
    const dialog2 = await screen.findByRole('dialog')
    await user.click(within(dialog2).getByRole('button', { name: '确认删除' }))

    await waitFor(() => {
      expect(deleteMock).toHaveBeenCalledTimes(1)
    })
    const firstArg = deleteMock.mock.calls[0]?.[0]
    expect(firstArg).toEqual({ ids: ['real-id-1'] })
    expect(firstArg).not.toHaveProperty('expectedGeneration')

    expect(
      await screen.findByText('删除未命中任何日志记录'),
    ).toBeInTheDocument()
  })

  it('删除遇 409 冲突仅刷新重核绝不自动重放；末页删空自动回退上一页', async () => {
    const user = userEvent.setup()
    const delete409 = vi.fn(async () => {
      throw new ConsoleServiceError({
        kind: 'conflict',
        status: 409,
        code: 'generation_conflict',
        message: '日志版本冲突',
      })
    })
    const listMock = vi.fn(async () =>
      makeSystemLogsResponse([
        makeSystemLog({ rowKey: 'log-c1', id: 'log-c1' }),
      ]),
    )

    const ctx = renderLogsPage(
      { logsUrlSearch: { page: 2, page_size: 20 } },
      { listSystemLogs: listMock, deleteSystemLogs: delete409 },
    )

    await user.click(
      await screen.findByRole('button', { name: '删除日志 log-c1' }),
    )
    await user.click(screen.getByRole('button', { name: '确认删除' }))

    expect(
      await screen.findByText('删除发生并发/版本冲突（409）'),
    ).toBeInTheDocument()
    expect(delete409).toHaveBeenCalledTimes(1)
    expect(listMock).toHaveBeenCalledTimes(2)
    ctx.unmount()

    // 末页删空回退上一页
    const deleteOk = vi.fn(
      async (): Promise<SystemLogsDeleteResult> => ({
        removed: 1,
        generation: 3,
        currentGeneration: 3,
        previousGeneration: 2,
        idempotent: false,
        degraded: false,
      }),
    )
    const ctx2 = renderLogsPage(
      { logsUrlSearch: { page: 2, page_size: 20 } },
      {
        listSystemLogs: vi.fn(async () =>
          makeSystemLogsResponse(
            [makeSystemLog({ rowKey: 'log-last', id: 'log-last' })],
            { total: 21, offset: 20, hasMore: false },
          ),
        ),
        deleteSystemLogs: deleteOk,
      },
    )

    await user.click(
      await screen.findByRole('button', { name: '删除日志 log-last' }),
    )
    await user.click(screen.getByRole('button', { name: '确认删除' }))

    await waitFor(() => {
      expect(ctx2.onUpdateLogsUrlSearch).toHaveBeenCalledWith(
        { page_size: 20 },
        { replace: true },
      )
    })
  })

  it('日志详情抽屉过滤外链仅展示同源私图，并支持关联原任务错配拒绝与逐层 Esc', async () => {
    const user = userEvent.setup()
    const fetchMediaSpy = vi.fn(
      async (
        _rawUrl: string,
        _options?: FetchPrivateMediaOptions,
      ): Promise<PrivateMediaBlobResult> => ({
        blob: new Blob(['ok'], { type: 'image/png' }),
        objectUrl: 'blob:safe-thumb',
        contentType: 'image/png',
        size: 2,
        revoke: vi.fn(),
      }),
    )
    const getDetailSpy = vi.fn(async () =>
      makeTaskDetailResponse({
        item: {
          ...makeTaskDetailResponse().item,
          // 故意返回与日志 channel='chatgpt' 不一致的渠道触发二次核验拒显
          channelId: 'vivify',
        },
      }),
    )

    renderLogsPage(
      {},
      {
        listSystemLogs: vi.fn(async () =>
          makeSystemLogsResponse([
            makeSystemLog({
              rowKey: 'log-img-1',
              id: 'log-img-1',
              channel: 'chatgpt',
              summary:
                '![ok](/images/2026-12-30/a.png) ![evil](https://evil.example.com/b.png)',
              detail: {
                taskId: 'task-chatgpt-001',
                channel: 'chatgpt',
                callerKind: 'api_key',
                apiKeyId: 'key-1',
                urls: [
                  '/images/2026-12-30/a.png',
                  'https://evil.example.com/b.png',
                ],
              },
            }),
          ]),
        ),
        getImageTaskDetail: getDetailSpy,
        fetchPrivateMediaBlob: fetchMediaSpy,
      },
    )

    await user.click(
      await screen.findByRole('button', { name: '查看日志详情 log-img-1' }),
    )
    const drawer = await screen.findByTestId('log-detail-drawer')
    expect(drawer).toBeInTheDocument()

    // 仅请求受控同源私图，不请求外链
    await waitFor(() => {
      expect(fetchMediaSpy).toHaveBeenCalledTimes(1)
    })
    expect(fetchMediaSpy.mock.calls[0]?.[0]).toBe('/images/2026-12-30/a.png')

    // 点击「查看原图片任务」触发二次核验错配拒显
    await user.click(
      within(drawer).getByRole('button', { name: '查看原图片任务' }),
    )
    const modal = await screen.findByTestId('image-task-detail-modal')
    expect(
      await within(modal).findByText('任务归属核验错配，已拒绝展示'),
    ).toBeInTheDocument()

    // 第一次 Esc 仅关闭顶层任务详情弹窗，日志详情抽屉仍开启
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(
        screen.queryByTestId('image-task-detail-modal'),
      ).not.toBeInTheDocument()
    })
    expect(screen.getByTestId('log-detail-drawer')).toBeInTheDocument()

    // 第二次 Esc 关闭日志详情抽屉
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByTestId('log-detail-drawer')).not.toBeInTheDocument()
    })
  })

  it('系统日志空态保留表头并渲染 EmptyState；详情抽屉支持本页翻阅与 CollapsibleErrorBar', async () => {
    const user = userEvent.setup()

    // 1. 空态保留吸顶表头，并居中渲染 EmptyState(variant="table")
    const emptyCtx = renderLogsPage(
      {},
      {
        listSystemLogs: vi.fn(async () =>
          makeSystemLogsResponse([], { total: 0, hasMore: false }),
        ),
      },
    )
    expect(await screen.findByText('暂无系统日志')).toBeInTheDocument()
    expect(
      screen.getByRole('columnheader', { name: '时间（UTC+8）' }),
    ).toBeInTheDocument()
    expect(
      document.querySelector('[data-slot="empty-state"][data-variant="table"]'),
    ).not.toBeNull()
    emptyCtx.unmount()

    // 2. 详情抽屉顶栏 1/2 连续翻阅，切换至失败日志展示 CollapsibleErrorBar
    renderLogsPage()
    await user.click(
      await screen.findByRole('button', { name: '查看日志详情 log-1' }),
    )
    const drawer = await screen.findByTestId('log-detail-drawer')
    expect(within(drawer).getByText('1/2')).toBeInTheDocument()

    await user.click(
      within(drawer).getByRole('button', { name: '下一条 (Alt+↓)' }),
    )
    expect(within(drawer).getByText('2/2')).toBeInTheDocument()
    expect(
      drawer.querySelector('[data-slot="collapsible-error-bar"]'),
    ).not.toBeNull()
  })

  it('DawmUI v4.4 工具栏：零原生日期输入、CalendarDateRangePicker、更多筛选 Popover 与浮动批处理栏 Esc 清选', async () => {
    const user = userEvent.setup()
    const ctx = renderLogsPage()

    expect(await screen.findByText('文生图成功')).toBeInTheDocument()
    expect(ctx.container.querySelectorAll('input[type="date"]')).toHaveLength(0)

    // 1. CalendarDateRangePicker 选「今天」并确认 -> 同步 URL start_date / end_date
    await user.click(screen.getByRole('button', { name: /^日志日期范围/ }))
    await user.click(await screen.findByRole('button', { name: '今天' }))
    await user.click(screen.getByRole('button', { name: '确认' }))
    await waitFor(() => {
      expect(ctx.onUpdateLogsUrlSearch).toHaveBeenCalledWith(
        expect.objectContaining({
          start_date: expect.stringMatching(/^\d{4}-\d{2}-\d{2}$/),
          end_date: expect.stringMatching(/^\d{4}-\d{2}-\d{2}$/),
          page_size: 20,
        }),
      )
    })

    // 2. 更多筛选 Popover 收纳「日志类型 / 接口 / 模型 / 账号 ID」，包含账号编号说明并回显计数徽标
    expect(
      screen.queryByRole('combobox', { name: '筛选日志类型' }),
    ).not.toBeInTheDocument()
    const moreFilterTrigger = screen.getByRole('button', {
      name: '更多筛选条件',
    })
    expect(moreFilterTrigger).toHaveTextContent('更多筛选')
    await user.click(moreFilterTrigger)
    const morePanel = await screen.findByLabelText('更多筛选条件面板')
    expect(
      within(morePanel).getByRole('combobox', { name: '筛选日志类型' }),
    ).toBeInTheDocument()
    expect(
      within(morePanel).getByText('按账号编号匹配（非邮箱）'),
    ).toBeInTheDocument()
    await user.click(
      within(morePanel).getByRole('combobox', { name: '筛选模型' }),
    )
    await user.click(
      await screen.findByRole('option', { name: /gpt-image-2\.6/ }),
    )
    await waitFor(() => {
      expect(ctx.dataSource.listSystemLogs).toHaveBeenLastCalledWith(
        expect.objectContaining({ model: 'gpt-image-2.6' }),
        expect.any(AbortSignal),
      )
    })
    await user.keyboard('{Escape}')
    expect(
      screen.getByTestId('system-logs-more-filter-badge'),
    ).toHaveTextContent('1')

    // 3. 视图列显隐菜单（TableColumnMenu）可隐藏/恢复列，锁定列禁用取消
    await user.click(screen.getByRole('button', { name: '自定义显示列' }))
    const colMenu = await screen.findByRole('dialog', { name: '自定义显示列' })
    expect(within(colMenu).getByRole('checkbox', { name: '时间（UTC+8）' })).toBeDisabled()
    expect(within(colMenu).getByRole('checkbox', { name: '操作' })).toBeDisabled()
    await user.click(within(colMenu).getByRole('checkbox', { name: '摘要' }))
    expect(screen.queryByRole('columnheader', { name: '摘要' })).not.toBeInTheDocument()
    await user.click(within(colMenu).getByRole('button', { name: '恢复默认列' }))
    expect(screen.getByRole('columnheader', { name: '摘要' })).toBeInTheDocument()
    await user.keyboard('{Escape}')

    // 4. 勾选后按需浮现 .dk-bulk-dock；逐层 Esc：打开浮层时先关浮层不穿透清选，无浮层再清选
    expect(
      screen.queryByTestId('system-logs-bulk-dock'),
    ).not.toBeInTheDocument()
    await user.click(screen.getByRole('checkbox', { name: '选择日志 log-1' }))
    expect(await screen.findByTestId('system-logs-bulk-dock')).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: '导出系统日志' }))
    expect(
      await screen.findByRole('button', { name: /导出当前页 JSON/ }),
    ).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(
        screen.queryByRole('button', { name: /导出当前页 JSON/ }),
      ).not.toBeInTheDocument()
    })
    expect(screen.getByTestId('system-logs-bulk-dock')).toBeInTheDocument()

    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(
        screen.queryByTestId('system-logs-bulk-dock'),
      ).not.toBeInTheDocument()
    })
  })
})

// ---------------------------------------------------------------------------
// 4. 运行日志：内存来源、上限 1000、锁定滚动、8s 单飞调度与切页中止
// ---------------------------------------------------------------------------

describe('RuntimeLogsPanel 核心业务约束', () => {
  it('单行工具栏无摆设来源下拉与孤立信息钮；深色终端视口零行号复制、结构化 JSON 展开、复制日志与智能跟随', async () => {
    writeRuntimeLogsLimitPreference(300)
    const user = userEvent.setup()
    const scrollToSpy = vi.fn()
    Element.prototype.scrollTo = scrollToSpy

    const writeTextMock = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: writeTextMock },
    })

    const createObjUrlSpy = vi
      .spyOn(URL, 'createObjectURL')
      .mockReturnValue('blob:rt-export')
    const revokeSpy = vi
      .spyOn(URL, 'revokeObjectURL')
      .mockImplementation(() => {})
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})

    const listRuntimeMock = vi.fn(async () =>
      makeRuntimeLogsResponse({
        items: [
          {
            id: 'rt-2',
            time: '2026-12-30 16:00:05',
            level: 'error',
            message: 'upstream timeout on chatgpt web',
            source: 'memory',
          },
          {
            id: 'rt-json',
            time: '2026-12-30 16:00:03',
            level: 'info',
            message: JSON.stringify({
              event: 'image.generate.done',
              channel: 'chatgpt',
              elapsed_ms: 1840,
            }),
            source: 'memory',
          },
        ],
        total: 2,
      }),
    )
    renderLogsPage(
      { activeTab: 'runtime' },
      { listRuntimeLogs: listRuntimeMock },
    )

    expect(
      await screen.findByText('upstream timeout on chatgpt web'),
    ).toBeInTheDocument()
    expect(listRuntimeMock).toHaveBeenCalledWith(
      expect.objectContaining({ limit: 300, source: 'memory' }),
      expect.any(AbortSignal),
    )
    expect(readRuntimeLogsLimitPreference()).toBe(300)

    // 已删除只有 1 项的摆设下拉 [内存日志 ⌄] 与孤立 ⓘ 提示按钮
    expect(
      screen.queryByRole('combobox', { name: '运行日志来源' }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '查看运行日志窗口说明' }),
    ).not.toBeInTheDocument()

    // 一体化终端工作台 .dk-log-console 整合控制头、正文输出窗口与底部 28px 终端状态脚条
    const consoleBox = screen.getByTestId('runtime-log-console')
    expect(consoleBox).toHaveClass('dk-log-console')
    expect(consoleBox).toHaveAttribute('data-surface', 'paper')
    expect(
      within(consoleBox).getByLabelText('运行日志筛选与控制工具栏'),
    ).toBeInTheDocument()
    expect(
      within(consoleBox).getByRole('region', { name: '运行日志输出窗口' }),
    ).toBeInTheDocument()
    expect(consoleBox.querySelector('footer.dk-log-console-footer')).not.toBeNull()

    const meta = screen.getByTestId('runtime-logs-meta')
    expect(meta).toHaveTextContent(
      '内存环形缓冲 · 命中 2 / 展示 2（上限 1,000）',
    )
    expect(screen.getByTestId('runtime-logs-follow-status')).toHaveTextContent(
      '跟随最新',
    )

    // 工具栏已按 DawmUI 规范移除通用「复制」大按钮，保留自动刷新 StretchSwitch 与单行微复制
    expect(
      screen.getByRole('switch', { name: '自动刷新' }),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '复制运行日志' }),
    ).not.toBeInTheDocument()

    // 校验 .dk-logline 零行号复制结构、级别属性与行内单行微复制
    const firstLine = document.querySelector(
      '[data-runtime-log-id="rt-2"]',
    ) as HTMLElement | null
    expect(firstLine).not.toBeNull()
    expect(firstLine).toHaveClass('dk-logline')
    expect(firstLine).toHaveAttribute('data-line', '1')
    expect(firstLine).toHaveAttribute('data-level', 'error')

    const lineCopyBtn = within(firstLine!).getByRole('button', {
      name: '复制第 1 行运行日志',
    })
    await user.click(lineCopyBtn)
    await waitFor(() => {
      expect(writeTextMock).toHaveBeenCalledTimes(1)
    })
    const copiedPayload = writeTextMock.mock.calls[0]?.[0] as string
    expect(copiedPayload).toContain('upstream timeout on chatgpt web')
    expect(copiedPayload).not.toContain('image.generate.done')
    expect(copiedPayload).not.toMatch(/^1\s/m)

    // 结构化 JSON 日志自动提取 event 与紧凑 key=value，点击可原地展开/收起格式化 JSON，且挂细滚动条
    const jsonLine = document.querySelector(
      '[data-runtime-log-id="rt-json"]',
    ) as HTMLElement | null
    expect(jsonLine).not.toBeNull()
    expect(jsonLine).toHaveAttribute('data-expandable', 'true')
    expect(within(jsonLine!).getByText('image.generate.done')).toBeInTheDocument()
    expect(within(jsonLine!).getByText('channel')).toBeInTheDocument()
    expect(within(jsonLine!).getByText('chatgpt')).toBeInTheDocument()
    expect(
      screen.queryByTestId('runtime-log-json-rt-json'),
    ).not.toBeInTheDocument()

    await user.click(
      within(jsonLine!).getByRole('button', { name: '展开格式化 JSON' }),
    )
    const expandedPre = await screen.findByTestId('runtime-log-json-rt-json')
    expect(expandedPre).toHaveClass('dk-log-json-pre')
    expect(expandedPre).not.toHaveClass('console-scroll')
    expect(expandedPre).toHaveTextContent('"event": "image.generate.done"')
    expect(expandedPre).toHaveTextContent('"elapsed_ms": 1840')

    await user.click(
      within(jsonLine!).getByRole('button', { name: '收起格式化 JSON' }),
    )
    expect(
      screen.queryByTestId('runtime-log-json-rt-json'),
    ).not.toBeInTheDocument()

    // 默认跟随顶部
    expect(scrollToSpy).toHaveBeenCalledWith({ top: 0 })
    scrollToSpy.mockClear()

    // 模拟用户向下滚动查看历史日志（scrollTop > 24）-> 自动暂停跟随并更新底部状态脚条与「回到最新」按钮
    const viewport = screen.getByRole('region', { name: '运行日志输出窗口' })
    Object.defineProperty(viewport, 'scrollTop', {
      configurable: true,
      writable: true,
      value: 120,
    })
    fireEvent.scroll(viewport)
    const jumpBtn = await screen.findByRole('button', {
      name: /回到最新/,
    })
    expect(jumpBtn).toBeInTheDocument()
    expect(screen.getByTestId('runtime-logs-follow-status')).toHaveTextContent(
      '已暂停置顶跟随',
    )

    // 暂停跟随状态下手动刷新：仍然发请求，但不强制滚回顶部
    await user.click(screen.getByRole('button', { name: '刷新运行日志' }))
    await waitFor(() => {
      expect(listRuntimeMock).toHaveBeenCalledTimes(2)
    })
    expect(scrollToSpy).not.toHaveBeenCalled()

    // 点击「回到最新」立即滚回顶部并恢复跟随
    await user.click(jumpBtn)
    expect(scrollToSpy).toHaveBeenCalledWith({ top: 0 })
    expect(screen.getByTestId('runtime-logs-follow-status')).toHaveTextContent(
      '跟随最新',
    )

    // 搜索关键词高亮 <mark>
    const rtSearch = screen.getByLabelText('运行日志关键词搜索')
    await user.type(rtSearch, 'timeout{Enter}')
    await waitFor(() => {
      const mark = document.querySelector('.dk-logline mark')
      expect(mark).not.toBeNull()
      expect(mark?.textContent).toBe('timeout')
    })

    // 导出改为直达单按钮：点击一次即导出当前返回窗口 JSON（无假下拉菜单）
    await user.click(screen.getByRole('button', { name: '导出运行日志' }))
    expect(
      screen.queryByLabelText('运行日志导出菜单'),
    ).not.toBeInTheDocument()
    expect(createObjUrlSpy).toHaveBeenCalledTimes(1)
    expect(revokeSpy).toHaveBeenCalledWith('blob:rt-export')
  })

  it('支持纸面/暗房终端表面轻切换与本地记忆，且行内单行复制支持 execCommand 降级且不误展开 JSON 行', async () => {
    const user = userEvent.setup()

    // 模拟局域网 HTTP 场景：navigator.clipboard 不可用，降级走 document.execCommand('copy')
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: undefined,
    })
    const execCommandMock = vi.fn().mockReturnValue(true)
    Object.defineProperty(document, 'execCommand', {
      configurable: true,
      value: execCommandMock,
    })

    const ctx = renderLogsPage(
      { activeTab: 'runtime' },
      {
        listRuntimeLogs: vi.fn(async () =>
          makeRuntimeLogsResponse({
            items: [
              {
                id: 'rt-struct-1',
                time: '2026-12-30 16:00:08',
                level: 'info',
                message: JSON.stringify({
                  event: 'proxy.check.ok',
                  latency_ms: 42,
                }),
                source: 'memory',
              },
            ],
            total: 1,
          }),
        ),
      },
    )

    expect(await screen.findByText('proxy.check.ok')).toBeInTheDocument()

    // 1. 纸面 -> 暗房切换并写入独立 localStorage 键，且具备粗指针等宽保护
    const consoleBox = screen.getByTestId('runtime-log-console')
    expect(consoleBox).toHaveAttribute('data-surface', 'paper')
    const toDarkroomBtn = screen.getByRole('button', { name: '切换为深色终端' })
    expect(toDarkroomBtn).toHaveAttribute('aria-pressed', 'false')
    expect(toDarkroomBtn).toHaveClass('pointer-coarse:min-w-10')

    await user.click(toDarkroomBtn)
    expect(consoleBox).toHaveAttribute('data-surface', 'darkroom')
    expect(
      window.localStorage.getItem('jm-console:runtime-log-surface'),
    ).toBe('darkroom')
    const toPaperBtn = screen.getByRole('button', { name: '切换为纸面终端' })
    expect(toPaperBtn).toHaveAttribute('aria-pressed', 'true')

    // 2. 点击结构化 JSON 行内微复制按钮：经 execCommand 降级成功且不误触发展开 JSON
    const structLine = document.querySelector(
      '[data-runtime-log-id="rt-struct-1"]',
    ) as HTMLElement
    const copyBtn = within(structLine).getByRole('button', {
      name: '复制第 1 行运行日志',
    })
    await user.click(copyBtn)
    await waitFor(() => {
      expect(execCommandMock).toHaveBeenCalledWith('copy')
    })
    expect(copyBtn).toHaveAttribute('data-copied', 'true')
    expect(
      screen.queryByTestId('runtime-log-json-rt-struct-1'),
    ).not.toBeInTheDocument()

    // 3. 重新挂载仍记忆 darkroom，并可切回 paper
    ctx.unmount()
    renderLogsPage({ activeTab: 'runtime' })
    expect(
      await screen.findByText('upstream timeout on chatgpt web'),
    ).toBeInTheDocument()
    expect(screen.getByTestId('runtime-log-console')).toHaveAttribute(
      'data-surface',
      'darkroom',
    )
    await user.click(screen.getByRole('button', { name: '切换为纸面终端' }))
    expect(screen.getByTestId('runtime-log-console')).toHaveAttribute(
      'data-surface',
      'paper',
    )
    expect(
      window.localStorage.getItem('jm-console:runtime-log-surface'),
    ).toBe('paper')
  })

  it('首载前 150ms 静默留位、150ms 后渲染 dawm-shimmer 骨架；暂停跟随时顶部插入新行自动补偿 scrollTop 防跳行', async () => {
    vi.useFakeTimers()
    const firstDeferred = createDeferred<RuntimeLogsResponse>()
    const secondDeferred = createDeferred<RuntimeLogsResponse>()
    let callIdx = 0
    const listRuntimeMock = vi.fn(() => {
      callIdx += 1
      if (callIdx === 1) return firstDeferred.promise
      return secondDeferred.promise
    })

    const ctx = renderLogsPage(
      { activeTab: 'runtime' },
      { listRuntimeLogs: listRuntimeMock },
    )

    // 0..149ms：静默留位，绝不闪现「正在读取运行日志…」字样与骨架
    expect(screen.queryByText(/正在读取运行日志/)).not.toBeInTheDocument()
    expect(
      screen.queryByTestId('runtime-logs-skeleton'),
    ).not.toBeInTheDocument()

    await act(async () => {
      vi.advanceTimersByTime(149)
    })
    expect(
      screen.queryByTestId('runtime-logs-skeleton'),
    ).not.toBeInTheDocument()

    // 150ms 后展示 .dawm-shimmer 同形骨架（零 animate-pulse）
    await act(async () => {
      vi.advanceTimersByTime(2)
    })
    const skeleton = screen.getByTestId('runtime-logs-skeleton')
    expect(skeleton.querySelectorAll('.dawm-shimmer').length).toBeGreaterThan(0)
    expect(skeleton.querySelector('.animate-pulse')).toBeNull()

    // 首次响应落地
    await act(async () => {
      firstDeferred.resolve(makeRuntimeLogsResponse())
      await Promise.resolve()
    })
    expect(
      screen.getByText('upstream timeout on chatgpt web'),
    ).toBeInTheDocument()

    // 模拟用户向下滚动暂停跟随：scrollHeight 随实际已渲染行数动态计算（2 条 = 400px，新增 1 条 = 460px）
    const viewport = screen.getByRole('region', { name: '运行日志输出窗口' })
    Object.defineProperty(viewport, 'scrollHeight', {
      configurable: true,
      get: () =>
        280 + viewport.querySelectorAll('[data-runtime-log-id]').length * 60,
    })
    Object.defineProperty(viewport, 'scrollTop', {
      configurable: true,
      writable: true,
      value: 120,
    })
    fireEvent.scroll(viewport)
    expect(screen.getByTestId('runtime-logs-follow-status')).toHaveTextContent(
      '已暂停置顶跟随',
    )

    // 暂停跟随时触发手动刷新，顶部新增 1 条日志使 DOM 提交后 scrollHeight 从 400 增至 460 -> 自动回补 scrollTop 至 180
    fireEvent.click(screen.getByRole('button', { name: '刷新运行日志' }))
    await act(async () => {
      secondDeferred.resolve(
        makeRuntimeLogsResponse({
          items: [
            {
              id: 'rt-3',
              time: '2026-12-30 16:00:10',
              level: 'info',
              message: 'new incoming log line',
              source: 'memory',
            },
            ...makeRuntimeLogsResponse().items,
          ],
          total: 3,
        }),
      )
      await Promise.resolve()
    })
    expect(screen.getByText('new incoming log line')).toBeInTheDocument()
    expect(viewport.scrollTop).toBe(180)
    ctx.unmount()
  })

  it('8 秒自动刷新在上一次请求彻底结束后才单飞调度，且切页签立即清定时器并 abort', async () => {
    vi.useFakeTimers()
    const firstPending = createDeferred<RuntimeLogsResponse>()
    const signals: AbortSignal[] = []
    let callCount = 0

    const listRuntimeMock = vi.fn((_q, signal?: AbortSignal) => {
      callCount += 1
      if (signal) signals.push(signal)
      if (callCount === 1) {
        return Promise.resolve(makeRuntimeLogsResponse())
      }
      if (callCount === 2) {
        return firstPending.promise
      }
      return Promise.resolve(makeRuntimeLogsResponse())
    })

    const ctx = renderLogsPage(
      { activeTab: 'runtime' },
      { listRuntimeLogs: listRuntimeMock },
    )

    // 初始加载完成
    await act(async () => {
      await Promise.resolve()
    })
    expect(listRuntimeMock).toHaveBeenCalledTimes(1)

    // 开启 8 秒自动刷新（04-18 StretchSwitch）
    fireEvent.click(screen.getByRole('switch', { name: '自动刷新' }))

    // 推进 8s 触发第 2 次请求（挂起中）
    await act(async () => {
      vi.advanceTimersByTime(8000)
      await Promise.resolve()
    })
    expect(listRuntimeMock).toHaveBeenCalledTimes(2)

    // 第 2 次请求尚未结束时再过 20 秒，绝不叠加第 3 次请求
    await act(async () => {
      vi.advanceTimersByTime(20_000)
      await Promise.resolve()
    })
    expect(listRuntimeMock).toHaveBeenCalledTimes(2)

    // 切回系统日志：立即 abort 在途请求并清除定时器
    fireEvent.click(screen.getByRole('button', { name: '系统日志' }))
    expect(signals[1]?.aborted).toBe(true)

    await act(async () => {
      vi.advanceTimersByTime(30_000)
      await Promise.resolve()
    })
    expect(listRuntimeMock).toHaveBeenCalledTimes(2)
    ctx.unmount()
  })

  it('未装配删除能力时禁用系统日志删除且无演示横幅，运行日志遇 503 维护态立即停止 8 秒自动刷新', async () => {
    // 1. 未装配 deleteSystemLogs 时禁用删除按钮，且不显示历史演示只读提示
    const readonlyCtx = renderLogsPage(
      { activeTab: 'system' },
      { deleteSystemLogs: undefined },
    )
    expect(await screen.findByText('文生图成功')).toBeInTheDocument()
    expect(
      screen.queryByText(/当前处于演示\/只读模式/),
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '删除日志 log-1' }),
    ).toBeDisabled()
    readonlyCtx.unmount()

    // 2. 运行日志遇 503 维护态停止自动刷新
    vi.useFakeTimers()
    let runtimeCalls = 0
    const listRuntime503 = vi.fn(async () => {
      runtimeCalls += 1
      if (runtimeCalls === 1) return makeRuntimeLogsResponse()
      throw new ConsoleServiceError({
        kind: 'maintenance',
        status: 503,
        message: '系统处于维护模式',
      })
    })
    const rtCtx = renderLogsPage(
      { activeTab: 'runtime' },
      { listRuntimeLogs: listRuntime503 },
    )
    await act(async () => {
      await Promise.resolve()
    })
    fireEvent.click(screen.getByRole('switch', { name: '自动刷新' }))
    await act(async () => {
      vi.advanceTimersByTime(8000)
      await Promise.resolve()
    })
    expect(listRuntime503).toHaveBeenCalledTimes(2)

    // 后续推进 24 秒不再触发请求
    await act(async () => {
      vi.advanceTimersByTime(24_000)
      await Promise.resolve()
    })
    expect(listRuntime503).toHaveBeenCalledTimes(2)
    rtCtx.unmount()
  })

  it('运行日志搜索框交由容器宽度自适应防折行（1200×800 有筛选不强行展开），且单行复制卸载后不写状态或遗留定时器', async () => {
    const user = userEvent.setup()
    const writeDeferred = createDeferred<void>()
    const writeTextMock = vi.fn(() => writeDeferred.promise)
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: writeTextMock },
    })

    const ctx = renderLogsPage({ activeTab: 'runtime' })
    expect(
      await screen.findByText('upstream timeout on chatgpt web'),
    ).toBeInTheDocument()

    // 1. 校验搜索框尺寸收敛为标准宽度，交由 ExpandableSearchInput 实测容器空间决定是否展开
    const searchInput = screen.getByLabelText('运行日志关键词搜索')
    const searchSlot = searchInput.closest(
      '[data-slot="expandable-search"]',
    ) as HTMLElement | null
    expect(searchSlot).not.toBeNull()
    expect(searchSlot).toHaveClass(
      'min-[641px]:w-[196px]',
      'xl:w-[216px]',
      'data-[expanded=true]:min-[641px]:w-[256px]',
    )
    expect(searchSlot).not.toHaveClass(
      'data-[expanded=true]:min-[641px]:w-[280px]',
    )

    const filterRow = searchSlot!.parentElement as HTMLElement
    let mockParentWidth = 504
    Object.defineProperty(filterRow, 'clientWidth', {
      configurable: true,
      get: () => mockParentWidth,
    })

    // 模拟 1200×800 左侧过滤区仅 504px：触发 resize 重测，绝不强行展开把右侧按钮挤折行
    act(() => {
      window.dispatchEvent(new Event('resize'))
    })
    expect(searchSlot).toHaveAttribute('data-can-expand', 'false')
    await user.click(searchInput)
    expect(searchSlot).toHaveAttribute('data-expanded', 'false')

    // 模拟宽屏 1440×900 左侧过滤区 740px 且兄弟控件占用可控：允许平滑展开至 256px
    mockParentWidth = 740
    for (const child of Array.from(filterRow.children)) {
      if (child === searchSlot) continue
      vi.spyOn(child, 'getBoundingClientRect').mockReturnValue({
        width: 110,
        height: 32,
        top: 0,
        left: 0,
        right: 110,
        bottom: 32,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      })
    }
    act(() => {
      window.dispatchEvent(new Event('resize'))
    })
    expect(searchSlot).toHaveAttribute('data-can-expand', 'true')
    expect(searchSlot).toHaveAttribute('data-expanded', 'true')

    // 2. 单行复制异步挂起期间卸载组件：resolve 后应被 mountedRef 守卫拦截，不设 timer、不弹成功提示、无 React 告警
    const firstLine = document.querySelector(
      '[data-runtime-log-id="rt-2"]',
    ) as HTMLElement
    const copyBtn = within(firstLine).getByRole('button', {
      name: '复制第 1 行运行日志',
    })
    const consoleErrorSpy = vi
      .spyOn(console, 'error')
      .mockImplementation(() => {})
    const setTimeoutSpy = vi.spyOn(window, 'setTimeout')

    await user.click(copyBtn)
    expect(writeTextMock).toHaveBeenCalledTimes(1)

    setTimeoutSpy.mockClear()
    ctx.unmount()

    await act(async () => {
      writeDeferred.resolve()
      await Promise.resolve()
    })

    const copyResetTimers = setTimeoutSpy.mock.calls.filter(
      (call) => call[1] === 1500,
    )
    expect(copyResetTimers).toHaveLength(0)
    expect(screen.queryByText('已复制该条运行日志')).not.toBeInTheDocument()
    expect(consoleErrorSpy).not.toHaveBeenCalled()
  })
})

// ---------------------------------------------------------------------------
// 5. F4 审查闭环回归：pendingLogsSubTab 生命周期、pagehide 清敏、StrictMode、空末页与深度截断
// ---------------------------------------------------------------------------

describe('F4 审查闭环回归（Logs / Runtime / pendingLogsSubTab）', () => {
  afterEach(() => {
    setPendingLogsSubTab(null)
    setPendingLogsSubTabSessionEpochReader(null)
  })

  it('pendingLogsSubTab 绑定 sessionEpoch、15s TTL、非 /logs 路径清理、强制旁路与 pagehide 清空', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-30T10:00:00Z'))

    // 1. 匹配代次一次性消费即焚
    setPendingLogsSubTab('runtime', 5)
    expect(consumePendingLogsSubTab(5)).toBe('runtime')
    expect(consumePendingLogsSubTab(5)).toBeUndefined()

    // 2. 会话换代不匹配时返回 undefined 且立即清空
    setPendingLogsSubTab('runtime', 5)
    expect(consumePendingLogsSubTab(6)).toBeUndefined()
    expect(consumePendingLogsSubTab(5)).toBeUndefined()

    // 3. 超过 15s TTL 自动失效
    setPendingLogsSubTab('runtime', 7)
    vi.advanceTimersByTime(PENDING_LOGS_SUB_TAB_TTL_MS + 1)
    expect(consumePendingLogsSubTab(7)).toBeUndefined()

    // 4. 目标路径 /logs 保留，非 /logs（含 /logs/tasks、/accounts）立即清空
    setPendingLogsSubTab('runtime', 8)
    clearPendingLogsSubTabIfNotTargeting('/logs')
    clearPendingLogsSubTabIfNotTargeting('/logs/')
    expect(consumePendingLogsSubTab(8)).toBe('runtime')

    setPendingLogsSubTab('runtime', 8)
    clearPendingLogsSubTabIfNotTargeting('/logs/tasks')
    expect(consumePendingLogsSubTab(8)).toBeUndefined()

    // 5. 强制导航旁路自动清空
    setPendingLogsSubTab('runtime', 9)
    await runWithForcedNavigationBypass(() => undefined)
    expect(consumePendingLogsSubTab(9)).toBeUndefined()

    // 6. pagehide 自动清空
    setPendingLogsSubTab('runtime', 10)
    window.dispatchEvent(new Event('pagehide'))
    expect(consumePendingLogsSubTab(10)).toBeUndefined()
  })

  it('LogsPage 收到更新后的 initialLogSubTab 时切换至运行日志，且绝不覆写用户后续手动切换', async () => {
    const user = userEvent.setup()
    const { auth } = createTestAuth()
    const dataSource = createMockDataSource()
    const baseProps: LogsPageProps = {
      activeTab: 'system',
      logsUrlSearch: { page_size: 20 },
      onUpdateLogsUrlSearch: vi.fn(),
      tasksUrlSearch: { page_size: 20 },
      onUpdateTasksUrlSearch: vi.fn(),
      onNavigateToTasks: vi.fn(),
      onNavigateToLogs: vi.fn(),
      onHandoffToGallery: vi.fn(),
      onHandoffToDebugPending: vi.fn(),
      onPageTitleChange: vi.fn(),
    }

    const { rerender } = render(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <LogsPage {...baseProps} initialLogSubTab={undefined} />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    expect(screen.getByTestId('logs-page')).toHaveAttribute(
      'data-active-tab',
      'system',
    )
    expect(await screen.findByText('文生图成功')).toBeInTheDocument()

    // 路由副作用安全消费后更新 initialLogSubTab="runtime" -> 切换至运行日志
    rerender(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <LogsPage {...baseProps} initialLogSubTab="runtime" />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )
    expect(screen.getByTestId('logs-page')).toHaveAttribute(
      'data-active-tab',
      'runtime',
    )
    expect(
      await screen.findByText('upstream timeout on chatgpt web'),
    ).toBeInTheDocument()

    // 用户手动切回系统日志后，即使父组件重渲染或复位 initialLogSubTab，均绝不覆写
    await user.click(screen.getByRole('button', { name: '系统日志' }))
    expect(screen.getByTestId('logs-page')).toHaveAttribute(
      'data-active-tab',
      'system',
    )
    expect(await screen.findByText('文生图成功')).toBeInTheDocument()

    rerender(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <LogsPage
            {...baseProps}
            logsUrlSearch={{ page: 2, page_size: 20 }}
            initialLogSubTab="runtime"
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )
    expect(screen.getByTestId('logs-page')).toHaveAttribute(
      'data-active-tab',
      'system',
    )
    await waitFor(() => {
      expect(dataSource.listSystemLogs).toHaveBeenCalledTimes(3)
    })

    rerender(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <LogsPage {...baseProps} initialLogSubTab={undefined} />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )
    expect(screen.getByTestId('logs-page')).toHaveAttribute(
      'data-active-tab',
      'system',
    )
    expect(await screen.findByText('文生图成功')).toBeInTheDocument()
  })

  it('/logs 路由已切至统一调用日志：未认证不渲染，认证后自动丢弃失效 pendingLogsSubTab 且绝不呈现旧运行日志页签，/logs/tasks 重定向至 /logs?operation=image', async () => {
    const { auth, setSession } = createTestAuth(3)
    // 初始模拟 session_uncertain（未认证），/logs beforeLoad 不跳转且组件返回 null
    setSession({
      phase: 'session_uncertain',
      authenticated: false,
      uncertainReason: '网络波动',
    })
    const listCallsMock = vi.fn(async () => ({
      items: [],
      total: 0,
      page: 1,
      pageSize: 50,
      summary: {
        total: 0,
        succeeded: 0,
        partial: 0,
        pendingVerification: 0,
        rateLimited: 0,
        failed: 0,
        cancelled: 0,
        unknown: 0,
      },
      captureHealth: {
        enqueued: 0,
        flushed: 0,
        droppedFull: 0,
        droppedWriteFailed: 0,
        droppedPaused: 0,
        queueDepth: 0,
        queueCapacity: 512,
        degraded: false,
      },
      consoleGeneration: 1,
      asOf: 1735600000000,
    }))
    const dataSource: ConsoleDataSource = {
      ...createMockDataSource(),
      listCalls: listCallsMock,
    }
    const queryClient = createConsoleQueryClient()
    const history = createMemoryHistory({ initialEntries: ['/logs'] })
    const router = createConsoleRouter(
      { auth, dataSource },
      queryClient,
      '/',
      history,
    )

    setPendingLogsSubTab('runtime', 3)

    const { unmount } = render(
      <QueryClientProvider client={queryClient}>
        <ConsoleServicesProvider value={{ auth, dataSource }}>
          <TooltipProvider>
            <RouterProvider router={router} />
          </TooltipProvider>
        </ConsoleServicesProvider>
      </QueryClientProvider>,
    )

    // 未认证阶段 LogsRouteComponent 不渲染调用日志页
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/logs')
    })
    expect(screen.queryByTestId('calls-page')).not.toBeInTheDocument()

    // 会话恢复已认证（同 epoch=3）后，安全渲染统一调用日志并丢弃失效的 runtime 偏好，绝不展示旧页签或拉取运行日志
    act(() => {
      setSession({
        phase: 'authenticated',
        authenticated: true,
        sessionEpoch: 3,
        uncertainReason: null,
      })
    })

    expect(await screen.findByTestId('calls-page')).toBeInTheDocument()
    expect(
      screen.getByRole('heading', { level: 1, name: '调用日志' }),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('group', { name: '日志管理视图切换' }),
    ).not.toBeInTheDocument()
    expect(dataSource.listRuntimeLogs).not.toHaveBeenCalled()
    expect(listCallsMock).toHaveBeenCalled()

    const breadcrumb = screen.getByRole('navigation', { name: '面包屑' })
    expect(within(breadcrumb).getByText('调用日志')).toHaveAttribute(
      'aria-current',
      'page',
    )
    expect(consumePendingLogsSubTab(3)).toBeUndefined()

    // 访问旧路径 /logs/tasks 时自动 replace 重定向至 /logs?operation=image（绝不映射 /task-logs）
    setPendingLogsSubTab('runtime', 3)
    await act(async () => {
      await router.navigate({ to: '/logs/tasks', search: {} })
    })
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/logs')
      expect(router.state.location.search.operation).toBe('image')
    })
    expect(consumePendingLogsSubTab(3)).toBeUndefined()
    unmount()
  })

  it('stripForbiddenTokensDeep 超过 depth > 8 截断返回 [TRUNCATED]，绝不透出深层未脱敏对象', () => {
    // 构造深度超过 8 层的嵌套对象，最深层藏有 resolution_token
    let deep: Record<string, unknown> = {
      resolution_token: 'rtok_deep_secret',
      secret: 'nested',
    }
    for (let i = 0; i < 10; i += 1) {
      deep = { [`lvl_${i}`]: deep }
    }
    const stripped = stripForbiddenTokensDeep(deep)
    const serialized = JSON.stringify(stripped)
    expect(serialized).toContain('[TRUNCATED]')
    expect(serialized).not.toContain('rtok_deep_secret')
    expect(serialized).not.toContain('resolution_token')
  })

  it('StrictMode 下搜索词变更仅触发一次回首页导航且搜索占位符精简防裁切', async () => {
    const user = userEvent.setup()
    const { auth } = createTestAuth()
    const dataSource = createMockDataSource()
    const onUpdateLogsUrlSearch = vi.fn()
    const consoleErrorSpy = vi
      .spyOn(console, 'error')
      .mockImplementation(() => {})

    render(
      <React.StrictMode>
        <ConsoleServicesProvider value={{ dataSource, auth }}>
          <TooltipProvider>
            <LogsPage
              activeTab="system"
              logsUrlSearch={{ page: 3, page_size: 20 }}
              onUpdateLogsUrlSearch={onUpdateLogsUrlSearch}
              onNavigateToTasks={vi.fn()}
              onNavigateToLogs={vi.fn()}
              onHandoffToGallery={vi.fn()}
              onHandoffToDebugPending={vi.fn()}
            />
          </TooltipProvider>
        </ConsoleServicesProvider>
      </React.StrictMode>,
    )

    const searchInput = await screen.findByLabelText('页内关键词搜索')
    expect(searchInput).toHaveAttribute('placeholder', '搜索摘要、模型、接口…')

    await user.type(searchInput, 'gpt-image{Enter}')

    expect(onUpdateLogsUrlSearch).toHaveBeenCalledTimes(1)
    expect(onUpdateLogsUrlSearch).toHaveBeenCalledWith(
      { page_size: 20 },
      { replace: true },
    )
    expect(consoleErrorSpy).not.toHaveBeenCalled()
  })

  it('系统日志空末页（total=0 与越界 total>0）均自动回正至第 1 页', async () => {
    // 1. page > 1 且 total === 0 自动回正第 1 页
    const ctxZero = renderLogsPage(
      { logsUrlSearch: { page: 2, page_size: 20 } },
      {
        listSystemLogs: vi.fn(async () =>
          makeSystemLogsResponse([], { total: 0, offset: 20, hasMore: false }),
        ),
      },
    )
    await waitFor(() => {
      expect(ctxZero.onUpdateLogsUrlSearch).toHaveBeenCalledWith(
        { page_size: 20 },
        { replace: true },
      )
    })
    ctxZero.unmount()

    // 2. page=3, pageSize=20, total=20（(3-1)*20 >= 20）自动回正第 1 页
    const ctxOverflow = renderLogsPage(
      { logsUrlSearch: { page: 3, page_size: 20 } },
      {
        listSystemLogs: vi.fn(async () =>
          makeSystemLogsResponse([], { total: 20, offset: 40, hasMore: false }),
        ),
      },
    )
    await waitFor(() => {
      expect(ctxOverflow.onUpdateLogsUrlSearch).toHaveBeenCalledWith(
        { page_size: 20 },
        { replace: true },
      )
    })
    ctxOverflow.unmount()
  })

  it('SystemLogsPanel 在 pagehide 时立即 abort 读/删请求、关闭详情抽屉与删除确认框并清空选择与快照', async () => {
    const user = userEvent.setup()

    // 场景 A：在途读请求 + 已打开 LogDetailDrawer -> pagehide 立即 abort 读请求、关闭抽屉并清空快照
    const listSignals: AbortSignal[] = []
    let listCall = 0
    const refreshDeferred = createDeferred<SystemLogsResponse>()
    const ctxRead = renderLogsPage(
      {},
      {
        listSystemLogs: vi.fn((_q, signal?: AbortSignal) => {
          listCall += 1
          if (signal) listSignals.push(signal)
          if (listCall === 1) {
            return Promise.resolve(
              makeSystemLogsResponse([
                makeSystemLog({
                  rowKey: 'log-ph-1',
                  id: 'log-ph-1',
                  summary: '敏感系统日志摘要',
                }),
              ]),
            )
          }
          return refreshDeferred.promise
        }),
      },
    )

    expect(await screen.findByText('敏感系统日志摘要')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '刷新系统日志' }))
    await waitFor(() => {
      expect(listSignals).toHaveLength(2)
    })
    await user.click(
      screen.getByRole('button', { name: '查看日志详情 log-ph-1' }),
    )
    expect(await screen.findByTestId('log-detail-drawer')).toBeInTheDocument()

    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })

    expect(listSignals[1]?.aborted).toBe(true)
    await waitFor(() => {
      expect(screen.queryByTestId('log-detail-drawer')).not.toBeInTheDocument()
      expect(screen.queryByText('敏感系统日志摘要')).not.toBeInTheDocument()
    })
    ctxRead.unmount()

    // 场景 B：已勾选行 + 删除确认弹窗在途删除请求 -> pagehide 立即 abort 删除请求、关闭确认框并清空选择与快照
    const deleteDeferred = createDeferred<SystemLogsDeleteResult>()
    const deleteSignals: AbortSignal[] = []
    const ctxDelete = renderLogsPage(
      {},
      {
        listSystemLogs: vi.fn(async () =>
          makeSystemLogsResponse([
            makeSystemLog({
              rowKey: 'log-ph-2',
              id: 'log-ph-2',
              summary: '待删敏感日志摘要',
            }),
          ]),
        ),
        deleteSystemLogs: vi.fn((_input, signal?: AbortSignal) => {
          if (signal) deleteSignals.push(signal)
          return deleteDeferred.promise
        }),
      },
    )

    expect(await screen.findByText('待删敏感日志摘要')).toBeInTheDocument()
    await user.click(screen.getByRole('checkbox', { name: '选择日志 log-ph-2' }))
    const bulkDock = await screen.findByTestId('system-logs-bulk-dock')
    await user.click(within(bulkDock).getByRole('button', { name: '删除' }))
    const confirmDialog = await screen.findByRole('dialog')
    await user.click(
      within(confirmDialog).getByRole('button', { name: '确认删除' }),
    )
    await waitFor(() => {
      expect(deleteSignals).toHaveLength(1)
    })

    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })

    expect(deleteSignals[0]?.aborted).toBe(true)
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(screen.queryByText('待删敏感日志摘要')).not.toBeInTheDocument()
    })
    expect(
      screen.queryByTestId('system-logs-bulk-dock'),
    ).not.toBeInTheDocument()
    ctxDelete.unmount()
  })

  it('RuntimeLogsPanel 在 pagehide 时立即停表、abort 在途请求并清空内存运行日志', async () => {
    vi.useFakeTimers()
    const pendingSecond = createDeferred<RuntimeLogsResponse>()
    const signals: AbortSignal[] = []
    let calls = 0

    const listRuntimeMock = vi.fn((_q, signal?: AbortSignal) => {
      calls += 1
      if (signal) signals.push(signal)
      if (calls === 1) {
        return Promise.resolve(makeRuntimeLogsResponse())
      }
      return pendingSecond.promise
    })

    const ctx = renderLogsPage(
      { activeTab: 'runtime' },
      { listRuntimeLogs: listRuntimeMock },
    )

    await act(async () => {
      await Promise.resolve()
    })
    expect(
      screen.getByText('upstream timeout on chatgpt web'),
    ).toBeInTheDocument()

    // 开启 8s 自动刷新并进入第 2 次在途请求
    fireEvent.click(screen.getByRole('switch', { name: '自动刷新' }))
    await act(async () => {
      vi.advanceTimersByTime(8000)
      await Promise.resolve()
    })
    expect(listRuntimeMock).toHaveBeenCalledTimes(2)
    expect(signals[1]?.aborted).toBe(false)

    // 派发 pagehide：立刻中止在途请求、清空内存日志并停止后续 8s 定时器
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })

    expect(signals[1]?.aborted).toBe(true)
    expect(
      screen.queryByText('upstream timeout on chatgpt web'),
    ).not.toBeInTheDocument()

    await act(async () => {
      vi.advanceTimersByTime(32_000)
      await Promise.resolve()
    })
    expect(listRuntimeMock).toHaveBeenCalledTimes(2)
    ctx.unmount()
  })

  it('RuntimeLogsPanel 在 pageshow(persisted=true) 时自动重新拉取恢复日志，避免 BFCache 假空态', async () => {
    const listRuntimeMock = vi
      .fn()
      .mockResolvedValueOnce(makeRuntimeLogsResponse())
      .mockResolvedValueOnce(
        makeRuntimeLogsResponse({
          items: [
            {
              id: 'rt-restored',
              time: '2026-12-30 16:05:00',
              level: 'info',
              message: 'bfcache restored log line',
              source: 'memory',
            },
          ],
          total: 1,
        }),
      )

    const ctx = renderLogsPage(
      { activeTab: 'runtime' },
      { listRuntimeLogs: listRuntimeMock },
    )

    expect(
      await screen.findByText('upstream timeout on chatgpt web'),
    ).toBeInTheDocument()
    expect(listRuntimeMock).toHaveBeenCalledTimes(1)

    // 离开页面触发 pagehide 清空内存运行日志
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    expect(
      screen.queryByText('upstream timeout on chatgpt web'),
    ).not.toBeInTheDocument()

    // 非 BFCache 恢复（persisted=false）不误发请求
    act(() => {
      const nonPersisted = new Event('pageshow')
      Object.defineProperty(nonPersisted, 'persisted', { value: false })
      window.dispatchEvent(nonPersisted)
    })
    expect(listRuntimeMock).toHaveBeenCalledTimes(1)

    // BFCache 恢复（persisted=true）立即重新拉取并恢复日志内容
    act(() => {
      const persisted = new Event('pageshow')
      Object.defineProperty(persisted, 'persisted', { value: true })
      window.dispatchEvent(persisted)
    })

    expect(
      await screen.findByText('bfcache restored log line'),
    ).toBeInTheDocument()
    expect(listRuntimeMock).toHaveBeenCalledTimes(2)
    ctx.unmount()
  })
})

import {
  act,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Toaster, toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ImageTaskDetailModal,
  type ImageTaskDetailModalProps,
} from '@/components/console/ImageTaskDetailModal'
import { TooltipProvider } from '@/components/ui/tooltip'
import {
  ConsoleServiceError,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type ImageTaskArtifactItem,
  type ImageTaskDetailResponse,
  type ImageTasksListResponse,
  type ImageTasksQuery,
  type ImageTaskSummaryItem,
  type PrivateMediaBlobResult,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import { LogsPage } from '@/features/logs/LogsPage'
import {
  readImageTasksPageSizePreference,
  writeImageTasksPageSizePreference,
} from '@/lib/preferences'
import type { ImageTasksUrlSearch } from '@/lib/routes'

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

function createTestAuth(initialEpoch = 1): ConsoleAuthService {
  const current: AuthSession = {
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
  return {
    getSession: () => current,
    subscribe: () => () => {},
    initialize: vi.fn(async () => current),
    recheckSetup: vi.fn(async () => current),
    recheckSession: vi.fn(async () => current),
    login: vi.fn(async () => current),
    logout: vi.fn(async () => ({ status: 'logged_out' as const })),
  }
}

function makeTaskSummary(
  overrides: Partial<ImageTaskSummaryItem> & { taskId: string },
): ImageTaskSummaryItem {
  const { taskId, ...rest } = overrides
  return {
    taskId,
    createdAt: 1767081600,
    updatedAt: 1767081615,
    operation: 'generate',
    channelId: 'chatgpt',
    lineId: 'codex',
    model: 'gpt-image-2.6',
    callerKind: 'api_key',
    callerLabel: '生产密钥',
    status: 'succeeded',
    requestedCount: 2,
    succeededCount: 2,
    elapsedMs: 4200,
    generationState: 'succeeded',
    settlementState: 'settled',
    storageSummary: {
      total: 2,
      localAvailable: 2,
      stagingAvailable: 0,
      webdavAvailable: 1,
      pendingSync: 0,
      syncFailed: 0,
      expired: 0,
      unavailable: 0,
    },
    recoveryState: 'none',
    recoveryReasonCode: '',
    ...rest,
  }
}

function makeArtifact(
  overrides: Partial<ImageTaskArtifactItem> & { imageIndex: number },
): ImageTaskArtifactItem {
  const { imageIndex, ...rest } = overrides
  return {
    imageIndex,
    rel: `2026-12-30/img-${imageIndex}.png`,
    url: `/images/2026-12-30/img-${imageIndex}.png`,
    thumbnailUrl: `/image-thumbnails/2026-12-30/img-${imageIndex}.png`,
    mimeType: 'image/png',
    size: 204800,
    width: 1024,
    height: 1024,
    storageMode: 'both',
    replicaStatus: 'synced',
    readable: true,
    statusCode: 'available',
    local: true,
    webdav: true,
    localAvailable: true,
    webdavAvailable: true,
    stagingAvailable: false,
    expired: false,
    localExpired: false,
    remoteExpired: false,
    remoteExpiresInSeconds: null,
    webdavNodeId: 'dav-primary',
    webdavNodeDisabled: false,
    lastSyncError: '',
    ...rest,
  }
}

function makeDetailResponse(
  overrides?: Partial<ImageTaskDetailResponse>,
): ImageTaskDetailResponse {
  return {
    item: {
      ...makeTaskSummary({ taskId: 'Task_Alpha_01' }),
      accountAlias: 'chatgpt-acc-01',
      errorCode: '',
      errorHttpStatus: null,
    },
    artifacts: [
      makeArtifact({ imageIndex: 0 }),
      makeArtifact({
        imageIndex: 2,
        rel: '2026-12-30/img-2.png',
        url: '/images/2026-12-30/img-2.png',
        replicaStatus: 'expired',
        readable: false,
        statusCode: 'expired',
        local: false,
        webdav: false,
        localAvailable: false,
        webdavAvailable: false,
        expired: true,
        localExpired: true,
        remoteExpired: true,
      }),
    ],
    settlement: {
      state: 'settled',
      taskUsageRecorded: true,
      dedupUsageSettled: true,
      usageEntryPresent: false,
      usageEntryAggregatedOrPruned: true,
      settledCount: 2,
    },
    recovery: {
      state: 'recovered_upstream',
      reasonCode: 'upstream_poll_recovered',
      canAutoRecover: false,
      externalAttempts: 2,
      maxExternalAttempts: 5,
      localAttempts: 1,
      nextAttemptAt: 0,
      deadlineAt: 0,
      source: 'startup_recovery',
    },
    relatedLogs: {
      items: [
        {
          id: 'log-rel-1',
          time: '2026-12-30T08:00:05Z',
          statusCode: 200,
          statusBucket: 'success',
          endpoint: '/v1/images/generations',
          channelId: 'chatgpt',
          model: 'gpt-image-2.6',
          errorCode: '',
          summary: '生成成功并保存',
        },
      ],
      truncated: true,
    },
    asOf: '2026-12-30T08:10:00Z',
    ...overrides,
  }
}

function createMockDataSource(
  overrides?: Partial<ConsoleDataSource>,
): ConsoleDataSource {
  const defaultList: ImageTasksListResponse = {
    items: [
      makeTaskSummary({
        taskId: 'Task_Alpha_01',
        status: 'succeeded',
        settlementState: 'settled',
      }),
      makeTaskSummary({
        taskId: 'Task_Pending_02',
        channelId: 'vivify',
        lineId: 'vivify',
        model: 'vivify-v2',
        status: 'pending_verification',
        generationState: 'pending_verification',
        settlementState: 'not_succeeded',
        recoveryState: 'exhausted_manual',
        recoveryReasonCode: 'recovery_budget_exhausted',
        succeededCount: 0,
        requestedCount: 1,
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
      }),
    ],
    total: 42,
    page: 1,
    pageSize: 20,
    asOf: '2026-12-30T08:10:00Z',
  }

  return {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    listImageTasks: vi.fn(async () => defaultList),
    getImageTaskDetail: vi.fn(async () => makeDetailResponse()),
    fetchPrivateMediaBlob: vi.fn(
      async (): Promise<PrivateMediaBlobResult> => ({
        blob: new Blob(['img'], { type: 'image/png' }),
        objectUrl: 'blob:task-original',
        contentType: 'image/png',
        size: 3,
        revoke: vi.fn(),
      }),
    ),
    ...overrides,
  }
}

beforeEach(() => {
  window.localStorage.clear()
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('ImageTasksPanel 列表、精确任务号校验与偏好隔离', () => {
  it('裸进读本地页长偏好、带参不覆写偏好；仅保留服务端真实总任务统计与精简 HH:mm:ss 快照时间，无孤立信息按钮', async () => {
    writeImageTasksPageSizePreference(50)
    const auth = createTestAuth()
    const dataSource = createMockDataSource()
    const onUpdateTasksUrlSearch = vi.fn()

    const { unmount } = render(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <LogsPage
            activeTab="tasks"
            tasksUrlSearch={{}}
            onUpdateTasksUrlSearch={onUpdateTasksUrlSearch}
            onNavigateToTasks={vi.fn()}
            onNavigateToLogs={vi.fn()}
            onHandoffToGallery={vi.fn()}
            onHandoffToDebugPending={vi.fn()}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    await waitFor(() => {
      expect(onUpdateTasksUrlSearch).toHaveBeenCalledWith(
        { page_size: 50 },
        { replace: true },
      )
    })
    unmount()

    const onUpdateShared = vi.fn()
    const { container } = render(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider delayDuration={0}>
          <LogsPage
            activeTab="tasks"
            tasksUrlSearch={{ channel: 'chatgpt' } as ImageTasksUrlSearch}
            onUpdateTasksUrlSearch={onUpdateShared}
            onNavigateToTasks={vi.fn()}
            onNavigateToLogs={vi.fn()}
            onHandoffToGallery={vi.fn()}
            onHandoffToDebugPending={vi.fn()}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    await waitFor(() => {
      expect(onUpdateShared).toHaveBeenCalledWith(
        { channel: 'chatgpt', page_size: 20 },
        { replace: true },
      )
    })
    expect(readImageTasksPageSizePreference()).toBe(50)

    const stats = await screen.findByTestId('image-tasks-stats')
    expect(stats).toHaveTextContent(/总任务\s*42/)
    // 已彻底移除 4 枚仅统计本页的误导性胶囊
    expect(stats).not.toHaveTextContent('本页成功')
    expect(stats).not.toHaveTextContent('本页待核验')
    expect(stats).not.toHaveTextContent('本页待结算')
    expect(stats).not.toHaveTextContent('本页失败')

    // 右侧维护簇呈现精简 HH:mm:ss 快照时间（无 YYYY-MM-DD 日期前缀）且无孤立 ⓘ 按钮
    const snapshotEl = screen.getByTestId('image-tasks-snapshot-time')
    expect(snapshotEl.textContent?.trim()).toMatch(/^快照 \d{2}:\d{2}:\d{2}$/)
    expect(snapshotEl.textContent).not.toMatch(/\d{4}-\d{2}-\d{2}/)
    expect(
      screen.queryByRole('button', { name: '查看图片任务口径说明' }),
    ).not.toBeInTheDocument()

    // 视图列显隐按钮位于 Row 2 右侧维护簇
    expect(
      screen.getByRole('button', { name: '自定义显示列' }),
    ).toBeInTheDocument()
    // 零原生 <select>、零原生 <input type="date">、无导出和日志删除按钮
    expect(container.querySelectorAll('select')).toHaveLength(0)
    expect(container.querySelectorAll('input[type="date"]')).toHaveLength(0)
    expect(screen.queryByRole('button', { name: /导出/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /删除/ })).not.toBeInTheDocument()
  })

  it('使用 CalendarDateRangePicker 选日且零原生日期输入框；状态选项为纯净中文标签', async () => {
    const user = userEvent.setup()
    const auth = createTestAuth()
    const dataSource = createMockDataSource()
    const onUpdateTasksUrlSearch = vi.fn()

    const { container } = render(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider delayDuration={0}>
          <LogsPage
            activeTab="tasks"
            tasksUrlSearch={{ page_size: 20 }}
            onUpdateTasksUrlSearch={onUpdateTasksUrlSearch}
            onNavigateToTasks={vi.fn()}
            onNavigateToLogs={vi.fn()}
            onHandoffToGallery={vi.fn()}
            onHandoffToDebugPending={vi.fn()}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    expect(await screen.findByText('Task_Alpha_01')).toBeInTheDocument()
    expect(container.querySelectorAll('input[type="date"]')).toHaveLength(0)

    // 视图列显隐菜单可切换计量状态列并恢复默认，任务 ID 与操作列锁定
    await user.click(screen.getByRole('button', { name: '自定义显示列' }))
    const colMenu = await screen.findByRole('dialog', { name: '自定义显示列' })
    expect(
      within(colMenu).getByRole('checkbox', { name: '任务 ID / 渠道与模型' }),
    ).toBeDisabled()
    expect(
      within(colMenu).getByRole('checkbox', { name: '操作' }),
    ).toBeDisabled()
    await user.click(within(colMenu).getByRole('checkbox', { name: '计量状态' }))
    expect(
      screen.queryByRole('columnheader', { name: '计量状态' }),
    ).not.toBeInTheDocument()
    await user.click(within(colMenu).getByRole('button', { name: '恢复默认列' }))
    expect(
      screen.getByRole('columnheader', { name: '计量状态' }),
    ).toBeInTheDocument()
    await user.keyboard('{Escape}')

    await user.click(screen.getByRole('button', { name: /^任务创建日期范围/ }))
    await user.click(await screen.findByRole('button', { name: '今天' }))
    await user.click(screen.getByRole('button', { name: '确认' }))

    await waitFor(() => {
      expect(onUpdateTasksUrlSearch).toHaveBeenCalledWith(
        expect.objectContaining({
          start_date: expect.stringMatching(/^\d{4}-\d{2}-\d{2}$/),
          end_date: expect.stringMatching(/^\d{4}-\d{2}-\d{2}$/),
          page_size: 20,
        }),
      )
    })
  })

  it('非法精确任务号立即行内报错且零请求；合法大小写精确查询不写入 URL', async () => {
    const user = userEvent.setup()
    const auth = createTestAuth()
    const listTasksMock = vi.fn(
      async (
        _query?: ImageTasksQuery,
        _signal?: AbortSignal,
      ): Promise<ImageTasksListResponse> => ({
        items: [makeTaskSummary({ taskId: 'Task_Case_01' })],
        total: 1,
        page: 1,
        pageSize: 20 as const,
        asOf: '2026-12-30T08:10:00Z',
      }),
    )
    const dataSource = createMockDataSource({ listImageTasks: listTasksMock })
    const onUpdateTasksUrlSearch = vi.fn()

    render(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <LogsPage
            activeTab="tasks"
            tasksUrlSearch={{ page_size: 20 }}
            onUpdateTasksUrlSearch={onUpdateTasksUrlSearch}
            onNavigateToTasks={vi.fn()}
            onNavigateToLogs={vi.fn()}
            onHandoffToGallery={vi.fn()}
            onHandoffToDebugPending={vi.fn()}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    await waitFor(() => {
      expect(listTasksMock).toHaveBeenCalledTimes(1)
    })

    const input = screen.getByLabelText('精确任务号查询')
    // 1. 含 .. 的非法任务号 -> 回车即查行内报错且零新请求（已移除独立查询方块按钮）
    await user.type(input, 'bad..task{Enter}')
    expect(await screen.findByText(/不能为 "\." 或包含 "\.\."/)).toBeInTheDocument()
    expect(listTasksMock).toHaveBeenCalledTimes(1)

    // 2. 含斜杠的非法任务号 -> 行内报错且零新请求
    await user.clear(input)
    await user.type(input, 'task/slash{Enter}')
    expect(
      await screen.findByText(/仅支持大小写字母、数字及/),
    ).toBeInTheDocument()
    expect(listTasksMock).toHaveBeenCalledTimes(1)

    // 3. 合法大小写精确任务号 -> 回车触发精确查询，且不写入 URL
    await user.clear(input)
    await user.type(input, 'Task_Case_01{Enter}')

    await waitFor(() => {
      expect(listTasksMock).toHaveBeenCalledTimes(2)
    })
    expect(listTasksMock.mock.calls[1]?.[0]).toMatchObject({
      taskId: 'Task_Case_01',
    })
    expect(onUpdateTasksUrlSearch).not.toHaveBeenCalled()

    // 4. 清空撤销过滤
    await user.click(screen.getByRole('button', { name: '清空精确任务号' }))
    await waitFor(() => {
      expect(listTasksMock).toHaveBeenCalledTimes(3)
    })
    expect(listTasksMock.mock.calls[2]?.[0]?.taskId).toBeUndefined()
  })
})

describe('ImageTaskDetailModal 共享任务详情弹窗契约', () => {
  function renderModal(
    propsOverride?: Partial<ImageTaskDetailModalProps>,
    dataSourceOverride?: Partial<ConsoleDataSource>,
  ) {
    const auth = createTestAuth()
    const dataSource = createMockDataSource(dataSourceOverride)
    const onOpenChange = vi.fn()
    const onOpenInGallery = vi.fn()
    const onOpenInPendingVerification = vi.fn()

    const rendered = render(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <h1 id="console-page-heading" tabIndex={-1}>
            页面标题
          </h1>
          <ImageTaskDetailModal
            open={true}
            taskId="Task_Alpha_01"
            onOpenChange={onOpenChange}
            onOpenInGallery={onOpenInGallery}
            onOpenInPendingVerification={onOpenInPendingVerification}
            {...propsOverride}
          />
          <Toaster />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    return {
      ...rendered,
      dataSource,
      onOpenChange,
      onOpenInGallery,
      onOpenInPendingVerification,
    }
  }

  it('独立呈现生成/计量/恢复/逐图副本与截断关联日志；传递真实零基 imageIndex=0 与 2；仅 pending_verification 显示待核验入口', async () => {
    const user = userEvent.setup()
    const ctx = renderModal()

    const modal = await screen.findByTestId('image-task-detail-modal')
    expect(
      await within(modal).findByRole('heading', { name: '计量结算状态' }),
    ).toBeInTheDocument()
    expect(
      within(modal).getByRole('heading', { name: '恢复尝试记录' }),
    ).toBeInTheDocument()
    expect(
      within(modal).getByText('文件过期不抹掉生成成功，补传失败不改生成状态'),
    ).toBeInTheDocument()
    expect(
      within(modal).getByText(/已截断 · 仅展示最近部分已核验记录/),
    ).toBeInTheDocument()
    expect(modal.textContent).not.toContain('resolution_token')

    // 非 pending_verification 隐藏「前往待核验处理」
    expect(
      within(modal).queryByRole('button', { name: '前往待核验处理' }),
    ).not.toBeInTheDocument()

    // 校验零基 index: 0 与稀疏 index: 2，以及不可读图禁用预览与下载
    const art0 = modal.querySelector('[data-artifact-index="0"]') as HTMLElement
    const art2 = modal.querySelector('[data-artifact-index="2"]') as HTMLElement
    expect(art0).not.toBeNull()
    expect(art2).not.toBeNull()
    expect(
      within(art2).getByRole('button', { name: '预览原图' }),
    ).toBeDisabled()
    expect(
      within(art2).getByRole('button', { name: '下载原图' }),
    ).toBeDisabled()

    // 打开内层原图预览并测试逐层 Esc
    await user.click(within(art0).getByRole('button', { name: '预览原图' }))
    const previewModal = await screen.findByTestId(
      'image-task-artifact-preview-modal',
    )
    expect(previewModal).toBeInTheDocument()
    await waitFor(() => {
      expect(ctx.dataSource.fetchPrivateMediaBlob).toHaveBeenCalledTimes(1)
    })

    // Esc #1 仅关闭内层预览弹窗，不调用外层 onOpenChange(false)
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(
        screen.queryByTestId('image-task-artifact-preview-modal'),
      ).not.toBeInTheDocument()
    })
    expect(ctx.onOpenChange).not.toHaveBeenCalled()

    // 点击图 #0 的「在图库定位此图」必须精确传 imageIndex = 0
    await user.click(
      within(art0).getByRole('button', { name: '在图库定位此图' }),
    )
    expect(ctx.onOpenInGallery).toHaveBeenCalledWith('Task_Alpha_01', 0)

    // 点击顶栏「在图库查看此任务」传 taskId（不带 imageIndex）
    await user.click(
      within(modal).getByRole('button', { name: '在图库查看此任务' }),
    )
    expect(ctx.onOpenInGallery).toHaveBeenCalledWith('Task_Alpha_01')
  })

  it('pending_verification 状态显示「前往待核验处理」并正确回调 taskId', async () => {
    const user = userEvent.setup()
    const ctx = renderModal(
      { taskId: 'Task_Pending_02' },
      {
        getImageTaskDetail: vi.fn(async () =>
          makeDetailResponse({
            item: {
              ...makeTaskSummary({
                taskId: 'Task_Pending_02',
                status: 'pending_verification',
                generationState: 'pending_verification',
              }),
              accountAlias: 'acc-p',
              errorCode: 'upstream_timeout',
              errorHttpStatus: 504,
            },
            artifacts: [],
            relatedLogs: { items: [], truncated: false },
          }),
        ),
      },
    )

    const btn = await screen.findByRole('button', { name: '前往待核验处理' })
    await user.click(btn)
    expect(ctx.onOpenInPendingVerification).toHaveBeenCalledWith(
      'Task_Pending_02',
    )
  })

  it('分别清晰展示 404 不存在、503 读取失败，以及切换 taskId 时 abort 迟到响应', async () => {
    const ctx404 = renderModal(
      { taskId: 'Task_Missing' },
      {
        getImageTaskDetail: vi.fn(async () => {
          throw new ConsoleServiceError({
            kind: 'unknown',
            status: 404,
            message: 'not found',
          })
        }),
      },
    )
    expect(await screen.findByText('未找到对应图片任务')).toBeInTheDocument()
    ctx404.unmount()

    const ctx503 = renderModal(
      { taskId: 'Task_Down' },
      {
        getImageTaskDetail: vi.fn(async () => {
          throw new ConsoleServiceError({
            kind: 'unavailable',
            status: 503,
            message: '存储服务维护中',
          })
        }),
      },
    )
    expect(await screen.findByText('图片任务查询暂不可用')).toBeInTheDocument()
    expect(screen.getByText('存储服务维护中')).toBeInTheDocument()
    ctx503.unmount()

    // 切换 taskId 立即 abort 旧请求，丢弃迟到响应
    const deferredA = createDeferred<ImageTaskDetailResponse>()
    const signals: AbortSignal[] = []
    const getDetailMock = vi.fn((taskId: string, signal?: AbortSignal) => {
      if (signal) signals.push(signal)
      if (taskId === 'Task_Slow_A') return deferredA.promise
      return Promise.resolve(
        makeDetailResponse({
          item: {
            ...makeDetailResponse().item,
            taskId: 'Task_Fast_B',
          },
        }),
      )
    })

    const auth = createTestAuth()
    const dataSource = createMockDataSource({
      getImageTaskDetail: getDetailMock,
    })
    const { rerender } = render(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <ImageTaskDetailModal
            open={true}
            taskId="Task_Slow_A"
            onOpenChange={vi.fn()}
            onOpenInGallery={vi.fn()}
            onOpenInPendingVerification={vi.fn()}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    rerender(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <ImageTaskDetailModal
            open={true}
            taskId="Task_Fast_B"
            onOpenChange={vi.fn()}
            onOpenInGallery={vi.fn()}
            onOpenInPendingVerification={vi.fn()}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    expect(signals[0]?.aborted).toBe(true)
    // 即使旧请求随后 resolve，也不得覆写当前展示的 Task_Fast_B
    deferredA.resolve(
      makeDetailResponse({
        item: {
          ...makeDetailResponse().item,
          taskId: 'Task_Slow_A',
        },
      }),
    )

    expect(await screen.findByText('Task_Fast_B')).toBeInTheDocument()
    expect(screen.queryByText('Task_Slow_A')).not.toBeInTheDocument()
  })

  it('响应复核：expectedCallerKind 错配时拒显且不渲染错误任务内容', async () => {
    renderModal(
      {
        taskId: 'Task_Alpha_01',
        expectedChannel: 'chatgpt',
        expectedCallerKind: 'admin_diagnostic',
      },
      {
        getImageTaskDetail: vi.fn(async () =>
          makeDetailResponse({
            item: {
              ...makeDetailResponse().item,
              taskId: 'Task_Alpha_01',
              channelId: 'chatgpt',
              callerKind: 'api_key',
            },
          }),
        ),
      },
    )

    expect(
      await screen.findByText('任务归属核验错配，已拒绝展示'),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('heading', { name: '计量结算状态' }),
    ).not.toBeInTheDocument()
  })

  it('响应复核：返回 taskId 与请求大小写不一致时清除详情并拒绝展示', async () => {
    renderModal(
      { taskId: 'Task_Case_Exact' },
      {
        getImageTaskDetail: vi.fn(async () =>
          makeDetailResponse({
            item: {
              ...makeDetailResponse().item,
              taskId: 'task_case_exact',
            },
          }),
        ),
      },
    )

    expect(
      await screen.findByText('任务号核验错配，已拒绝展示'),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('heading', { name: '计量结算状态' }),
    ).not.toBeInTheDocument()
  })

  it('响应复核：传入 expectedChannel / expectedCallerKind 时空字符串响应同样拒显，杜绝绕过', async () => {
    // 1. 预期 chatgpt 但响应 channelId=""
    const ctxEmptyChannel = renderModal(
      {
        taskId: 'Task_Alpha_01',
        expectedChannel: 'chatgpt',
      },
      {
        getImageTaskDetail: vi.fn(async () =>
          makeDetailResponse({
            item: {
              ...makeDetailResponse().item,
              taskId: 'Task_Alpha_01',
              channelId: '',
              callerKind: 'api_key',
            },
          }),
        ),
      },
    )
    expect(
      await screen.findByText('任务归属核验错配，已拒绝展示'),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('heading', { name: '计量结算状态' }),
    ).not.toBeInTheDocument()
    ctxEmptyChannel.unmount()

    // 2. 预期 api_key 但响应 callerKind=""
    const ctxEmptyCaller = renderModal(
      {
        taskId: 'Task_Alpha_01',
        expectedCallerKind: 'api_key',
      },
      {
        getImageTaskDetail: vi.fn(async () =>
          makeDetailResponse({
            item: {
              ...makeDetailResponse().item,
              taskId: 'Task_Alpha_01',
              channelId: 'chatgpt',
              callerKind: '',
            },
          }),
        ),
      },
    )
    expect(
      await screen.findByText('任务归属核验错配，已拒绝展示'),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('heading', { name: '计量结算状态' }),
    ).not.toBeInTheDocument()
    ctxEmptyCaller.unmount()
  })

  it('pagehide 立即中止详情与原图下载请求、关闭内层预览与外层弹窗、清空内存详情且跳过关闭后 toast', async () => {
    const user = userEvent.setup()
    const toastSuccessSpy = vi.spyOn(toast, 'success')
    const toastErrorSpy = vi.spyOn(toast, 'error')
    const downloadDeferred = createDeferred<PrivateMediaBlobResult>()
    let downloadSignal: AbortSignal | undefined
    let blobCalls = 0

    const fetchMediaMock = vi.fn(
      (
        _rawUrl: string,
        opts?: { kind?: string; signal?: AbortSignal },
      ): Promise<PrivateMediaBlobResult> => {
        blobCalls += 1
        // 首次来自预览原图，第二次来自点击「下载原图」
        if (blobCalls === 1) {
          return Promise.resolve({
            blob: new Blob(['img'], { type: 'image/png' }),
            objectUrl: 'blob:preview-ok',
            contentType: 'image/png',
            size: 3,
            revoke: vi.fn(),
          })
        }
        downloadSignal = opts?.signal
        return downloadDeferred.promise
      },
    )

    const ctx = renderModal({}, { fetchPrivateMediaBlob: fetchMediaMock })
    const modal = await screen.findByTestId('image-task-detail-modal')
    expect(
      await within(modal).findByRole('heading', { name: '计量结算状态' }),
    ).toBeInTheDocument()

    // 打开内层原图预览弹窗
    const art0 = modal.querySelector('[data-artifact-index="0"]') as HTMLElement
    await user.click(within(art0).getByRole('button', { name: '预览原图' }))
    const previewModal = await screen.findByTestId(
      'image-task-artifact-preview-modal',
    )

    // 点击下载原图（保持挂起中）
    await user.click(
      within(previewModal).getByRole('button', { name: '下载原图' }),
    )
    await waitFor(() => {
      expect(downloadSignal).toBeDefined()
    })
    expect(downloadSignal?.aborted).toBe(false)

    // 触发 pagehide：中止下载、关闭内层预览、通知关闭外层弹窗并清空内存详情
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })

    expect(downloadSignal?.aborted).toBe(true)
    expect(ctx.onOpenChange).toHaveBeenCalledWith(false)
    await waitFor(() => {
      expect(
        screen.queryByTestId('image-task-artifact-preview-modal'),
      ).not.toBeInTheDocument()
      expect(
        screen.queryByRole('heading', { name: '计量结算状态' }),
      ).not.toBeInTheDocument()
    })

    // 即使挂起的下载随后 resolve/reject，已关闭后绝不弹出 toast
    await act(async () => {
      downloadDeferred.reject(new Error('network broken after close'))
      await Promise.resolve()
    })
    expect(toastSuccessSpy).not.toHaveBeenCalled()
    expect(toastErrorSpy).not.toHaveBeenCalled()
    ctx.unmount()

    // 补充验证：挂起中的详情读取在 pagehide 时亦立即 abort
    const detailDeferred = createDeferred<ImageTaskDetailResponse>()
    let detailSignal: AbortSignal | undefined
    const ctxPendingDetail = renderModal(
      { taskId: 'Task_Pending_PageHide' },
      {
        getImageTaskDetail: vi.fn((_id, signal?: AbortSignal) => {
          detailSignal = signal
          return detailDeferred.promise
        }),
      },
    )
    await waitFor(() => {
      expect(detailSignal).toBeDefined()
    })
    expect(detailSignal?.aborted).toBe(false)
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    expect(detailSignal?.aborted).toBe(true)
    expect(ctxPendingDetail.onOpenChange).toHaveBeenCalledWith(false)
    ctxPendingDetail.unmount()
  })
})

describe('ImageTasksPanel 精确任务号响应二次核验与空末页回正回归', () => {
  it('精确 taskId 查询返回多条重复记录或 ID 错配时拒显并给出告警', async () => {
    const user = userEvent.setup()
    const auth = createTestAuth()
    const listMock = vi.fn(
      async (query?: ImageTasksQuery): Promise<ImageTasksListResponse> => {
        if (query?.taskId === 'Task_Dup_01') {
          return {
            items: [
              makeTaskSummary({ taskId: 'Task_Dup_01' }),
              makeTaskSummary({ taskId: 'Task_Dup_01' }),
            ],
            total: 2,
            page: 1,
            pageSize: 20,
            asOf: '2026-12-30T08:10:00Z',
          }
        }
        if (query?.taskId === 'Task_Case_01') {
          return {
            items: [makeTaskSummary({ taskId: 'task_case_01' })],
            total: 1,
            page: 1,
            pageSize: 20,
            asOf: '2026-12-30T08:10:00Z',
          }
        }
        return {
          items: [makeTaskSummary({ taskId: 'Task_Alpha_01' })],
          total: 1,
          page: 1,
          pageSize: 20,
          asOf: '2026-12-30T08:10:00Z',
        }
      },
    )
    const dataSource = createMockDataSource({ listImageTasks: listMock })

    render(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <LogsPage
            activeTab="tasks"
            tasksUrlSearch={{ page_size: 20 }}
            onUpdateTasksUrlSearch={vi.fn()}
            onNavigateToTasks={vi.fn()}
            onNavigateToLogs={vi.fn()}
            onHandoffToGallery={vi.fn()}
            onHandoffToDebugPending={vi.fn()}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    expect(await screen.findByText('Task_Alpha_01')).toBeInTheDocument()

    // 1. 返回 2 条重复记录 -> 回车提交后拒显并告警
    const input = screen.getByLabelText('精确任务号查询')
    await user.type(input, 'Task_Dup_01{Enter}')

    expect(
      await screen.findByText('精确任务号查询返回重复记录，已拒绝展示'),
    ).toBeInTheDocument()
    expect(document.querySelectorAll('[data-task-row]')).toHaveLength(0)

    // 2. 返回大小写错配记录 -> 回车提交后拒显并告警
    await user.clear(input)
    await user.type(input, 'Task_Case_01{Enter}')

    expect(
      await screen.findByText('精确任务号核验错配，已拒绝展示'),
    ).toBeInTheDocument()
    expect(document.querySelectorAll('[data-task-row]')).toHaveLength(0)
  })

  it('page > 1 且 items.length === 0 且 total === 0 时自动无痕回正第 1 页', async () => {
    const auth = createTestAuth()
    const onUpdateTasksUrlSearch = vi.fn()
    const dataSource = createMockDataSource({
      listImageTasks: vi.fn(
        async (): Promise<ImageTasksListResponse> => ({
          items: [],
          total: 0,
          page: 2,
          pageSize: 20,
          asOf: '2026-12-30T08:10:00Z',
        }),
      ),
    })

    render(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <LogsPage
            activeTab="tasks"
            tasksUrlSearch={{ page: 2, page_size: 20 }}
            onUpdateTasksUrlSearch={onUpdateTasksUrlSearch}
            onNavigateToTasks={vi.fn()}
            onNavigateToLogs={vi.fn()}
            onHandoffToGallery={vi.fn()}
            onHandoffToDebugPending={vi.fn()}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    await waitFor(() => {
      expect(onUpdateTasksUrlSearch).toHaveBeenCalledWith(
        { page_size: 20 },
        { replace: true },
      )
    })
  })

  it('从图片任务台账打开详情弹窗支持 DrawerPagerNav 本页连续翻阅，空态保留表头并渲染 EmptyState', async () => {
    const user = userEvent.setup()
    const auth = createTestAuth()
    const getDetailMock = vi.fn(async (taskId: string) =>
      makeDetailResponse({
        item: {
          ...makeDetailResponse().item,
          taskId,
        },
      }),
    )
    const dataSource = createMockDataSource({
      getImageTaskDetail: getDetailMock,
    })

    const { unmount } = render(
      <ConsoleServicesProvider value={{ dataSource, auth }}>
        <TooltipProvider>
          <LogsPage
            activeTab="tasks"
            tasksUrlSearch={{ page_size: 20 }}
            onUpdateTasksUrlSearch={vi.fn()}
            onNavigateToTasks={vi.fn()}
            onNavigateToLogs={vi.fn()}
            onHandoffToGallery={vi.fn()}
            onHandoffToDebugPending={vi.fn()}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    await user.click(
      await screen.findByRole('button', { name: '查看任务详情 Task_Alpha_01' }),
    )
    const modal = await screen.findByTestId('image-task-detail-modal')
    expect(within(modal).getByText('1/2')).toBeInTheDocument()
    await user.click(
      within(modal).getByRole('button', { name: '下一条 (Alt+↓)' }),
    )
    expect(within(modal).getByText('2/2')).toBeInTheDocument()
    await waitFor(() => {
      expect(getDetailMock).toHaveBeenCalledWith(
        'Task_Pending_02',
        expect.any(AbortSignal),
      )
    })
    unmount()

    // 空态保留吸顶表头并渲染表内 EmptyState
    const emptyDs = createMockDataSource({
      listImageTasks: vi.fn(async () => ({
        items: [],
        total: 0,
        page: 1,
        pageSize: 20 as const,
        asOf: '2026-12-30T08:10:00Z',
      })),
    })
    render(
      <ConsoleServicesProvider value={{ dataSource: emptyDs, auth }}>
        <TooltipProvider>
          <LogsPage
            activeTab="tasks"
            tasksUrlSearch={{ page_size: 20 }}
            onUpdateTasksUrlSearch={vi.fn()}
            onNavigateToTasks={vi.fn()}
            onNavigateToLogs={vi.fn()}
            onHandoffToGallery={vi.fn()}
            onHandoffToDebugPending={vi.fn()}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )
    expect(await screen.findByText('暂无图片生成任务')).toBeInTheDocument()
    expect(
      screen.getByText(
        '发起图片生成或编辑请求后，任务状态与结算记录将显示在此处',
      ),
    ).toBeInTheDocument()
    expect(
      screen.queryByText(/孤立防重记录/),
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('columnheader', { name: '生成状态' }),
    ).toBeInTheDocument()
    expect(
      document.querySelector('[data-slot="empty-state"][data-variant="table"]'),
    ).not.toBeNull()
  })
})

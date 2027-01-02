import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router'
import { Toaster } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ConsoleServiceError,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type ImageStorageSettingsSnapshot,
  type ImageStorageSettingsUpdateInput,
  type ImageStorageSummary,
  type MediaSyncJobItem,
  type MediaSyncJobsListResult,
  type StorageInfoSnapshot,
  type StorageReconcileResult,
  type StorageRetentionRunResult,
  type StorageSyncStatusSnapshot,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import {
  clearAllConsoleHandoffsAndReturnState,
  consumeConsoleHandoff,
  publishConsoleHandoff,
  saveConsoleReturnSnapshot,
} from '@/lib/consoleHandoff'
import { parseApiErrorEnvelope } from '@/api/schemas'
import { useState } from 'react'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import type { StorageSyncUrlSearch } from '@/lib/routes'
import { TooltipProvider } from '@/components/ui/tooltip'
import { StorageMaintenancePage } from './StorageMaintenancePage'
import { StorageNodesPage } from './StorageNodesPage'
import { StorageSyncPage } from './StorageSyncPage'

function createTestAuth(initialEpoch = 1) {
  let session: AuthSession = {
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
    subscribe: (listener) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    initialize: vi.fn(async () => session),
    recheckSetup: vi.fn(async () => session),
    recheckSession: vi.fn(async () => session),
    login: vi.fn(async () => session),
    logout: vi.fn(async () => ({ status: 'logged_out' as const })),
  }
  return {
    auth,
    setSession: (patch: Partial<AuthSession>) => {
      session = { ...session, ...patch }
      listeners.forEach((fn) => fn())
    },
  }
}

const DEFAULT_STORAGE_INFO: StorageInfoSnapshot = {
  backendType: 'sqlite',
  ok: true,
  status: 'healthy',
  reason: null,
  schemaVersion: 5,
  serverVersion: 'SQLite 3.45',
  businessStorageReady: true,
  maintenance: false,
  maintenanceReason: null,
  unreadyDomains: [],
  pool: {
    openConnections: 4,
    inUse: 1,
    idle: 3,
    maxOpenConnections: 10,
    waitCount: 0,
    waitDurationMs: 0,
  },
}

const DEFAULT_DISK_SUMMARY: ImageStorageSummary = {
  diskTotalMb: 102400,
  diskUsedMb: 20480,
  diskFreeMb: 81920,
  imageCount: 42,
  imageSizeMb: 120,
  imageSizeBytes: 125_829_120,
  catalogCount: 58,
}

const DEFAULT_IMAGE_STORAGE_SETTINGS: ImageStorageSettingsSnapshot = {
  mode: 'both',
  enabled: true,
  defaultNodeId: 'wd-main',
  publicBaseUrl: 'https://cdn.example.com',
  localRetentionDays: 15,
  webdavRetentionDays: 30,
  thumbnailRetentionDays: 7,
  webdavAutoCleanup: true,
  nodes: [
    {
      id: 'wd-main',
      name: '主 WebDAV',
      url: 'https://dav-a.example.com/dav',
      rootPath: 'jovemage/images',
      username: 'alice',
      hasPassword: true,
      enabled: true,
    },
    {
      id: 'wd-backup',
      name: '备用 WebDAV',
      url: 'https://dav-b.example.com/dav',
      rootPath: 'jovemage/backup',
      username: 'bob',
      hasPassword: true,
      enabled: false,
    },
  ],
  generation: 7,
}

const DEFAULT_SYNC_STATUS: StorageSyncStatusSnapshot = {
  paused: false,
  total: 120,
  pending: 4,
  running: 1,
  cleanupStaging: 0,
  succeeded: 50,
  failed: 60,
  pausedNodeDisabled: 5,
  activeBatchId: 'batch-2',
  batchTotal: 60,
  batchSucceeded: 20,
  batchFailed: 35,
  batchPending: 5,
  recentErrors: [],
}

function makeSyncJob(overrides: Partial<MediaSyncJobItem>): MediaSyncJobItem {
  return {
    jobId: 'job-001',
    rel: '2026-12-30/img-001.png',
    nodeId: 'wd-main',
    sourceKind: 'local',
    batchId: 'batch-1',
    status: 'failed',
    attempts: 3,
    maxAttempts: 5,
    lastError: 'HTTP 503 upstream busy',
    createdAt: 1735600000,
    updatedAt: 1735600500,
    ...overrides,
  }
}

function makeSyncJobsResponse(
  overrides?: Partial<MediaSyncJobsListResult>,
): MediaSyncJobsListResult {
  return {
    items: [
      makeSyncJob({ jobId: 'job-001', rel: '2026-12-30/fail-1.png', status: 'failed' }),
      makeSyncJob({
        jobId: 'job-002',
        rel: '2026-12-30/paused-1.png',
        nodeId: 'wd-backup',
        sourceKind: 'staging',
        batchId: 'batch-2',
        status: 'paused_node_disabled',
        lastError: '节点已停用，等待恢复',
      }),
    ],
    total: 65,
    page: 1,
    pageSize: 50,
    hasMore: true,
    summary: {
      total: 65,
      pending: 0,
      running: 0,
      cleanupStaging: 0,
      succeeded: 0,
      failed: 60,
      pausedNodeDisabled: 5,
    },
    batches: [
      {
        batchId: 'batch-1',
        nodeId: 'wd-main',
        total: 35,
        pending: 0,
        succeeded: 5,
        failed: 30,
        pausedNodeDisabled: 0,
        latestUpdatedAt: 1735600400,
      },
      {
        batchId: 'batch-2',
        nodeId: 'wd-backup',
        total: 30,
        pending: 0,
        succeeded: 0,
        failed: 25,
        pausedNodeDisabled: 5,
        latestUpdatedAt: 1735600500,
      },
    ],
    ...overrides,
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
    getStorageInfo: vi.fn(async () => DEFAULT_STORAGE_INFO),
    getImageStorageSummary: vi.fn(async () => DEFAULT_DISK_SUMMARY),
    getImageStorageSettings: vi.fn(async () => DEFAULT_IMAGE_STORAGE_SETTINGS),
    updateImageStorageSettings: vi.fn(
      async (input: ImageStorageSettingsUpdateInput) => ({
        mode: input.mode,
        enabled: input.enabled,
        defaultNodeId: input.defaultNodeId,
        publicBaseUrl: input.publicBaseUrl,
        localRetentionDays: input.localRetentionDays,
        webdavRetentionDays: input.webdavRetentionDays,
        thumbnailRetentionDays: input.thumbnailRetentionDays,
        webdavAutoCleanup: input.webdavAutoCleanup,
        nodes: input.nodes.map((n) => ({
          id: n.id,
          name: n.name,
          url: n.url,
          rootPath: n.rootPath,
          username: n.username,
          hasPassword: true,
          enabled: n.enabled,
        })),
        generation: input.expectedGeneration + 1,
        previousGeneration: input.expectedGeneration,
        applyMode: 'hot' as const,
        idempotent: false,
        degraded: false,
      }),
    ),
    testWebdavNode: vi.fn(async () => ({
      ok: true,
      statusCode: 207,
      rootExists: true,
      latencyMs: 38,
      message: 'WebDAV 连接测试成功',
    })),
    getImageStorageNodes: vi.fn(async () => ({
      defaultNodeId: 'wd-main',
      nodes: [
        { id: 'wd-main', name: '主 WebDAV', enabled: true },
        { id: 'wd-backup', name: '备用 WebDAV', enabled: false },
      ],
      generation: 7,
    })),
    getStorageSyncStatus: vi.fn(async () => DEFAULT_SYNC_STATUS),
    listMediaSyncJobs: vi.fn(async () => makeSyncJobsResponse()),
    startStorageSyncHistory: vi.fn(async () => ({
      ok: true as const,
      batchId: 'batch-new-99',
      nodeId: 'wd-main',
      scanned: 80,
      enqueued: 12,
      skippedAlreadySynced: 40,
      skippedAlreadyQueued: 4,
      skippedNoLocal: 10,
      skippedUnowned: 3,
      skippedExpired: 6,
      skippedOtherNode: 5,
      operationId: 'op_hist_99',
    })),
    retryStorageSync: vi.fn(async () => ({
      ok: true as const,
      retried: 2,
      operationId: 'op_retry_77',
    })),
    reconcileImageStorage: vi.fn(
      async (input): Promise<StorageReconcileResult> => ({
        ok: true,
        available: 40,
        missing: 2,
        stagingAvailable: 3,
        stagingMissing: 0,
        remoteScanned: input.verifyRemote ? 40 : null,
        remoteVerified: input.verifyRemote ? 39 : null,
        remoteMissing: input.verifyRemote ? 1 : null,
        remoteMismatch: input.verifyRemote ? 0 : null,
        remoteSkippedDisabled: input.verifyRemote ? 5 : null,
        remoteErrors: input.verifyRemote ? 0 : null,
      }),
    ),
    runImageRetention: vi.fn(
      async (): Promise<StorageRetentionRunResult> => ({
        ok: true,
        runAt: '2026-12-30T10:00:00+08:00',
        local: {
          scanned: 50,
          removed: 4,
          protectedUnsynced: 2,
          skippedNoTimestamp: 0,
          errors: 0,
          freedBytes: 4_194_304,
        },
        remote: {
          enabled: true,
          scanned: 30,
          candidates: 3,
          removed: 2,
          skippedDisabled: 1,
          skippedNoVerifiedAt: 0,
          protectedUnowned: 0,
          protectedInFlight: 0,
          protectedMismatch: 0,
          errors: 0,
          freedBytes: 2_097_152,
        },
        thumbnails: {
          scanned: 50,
          removed: 6,
          errors: 0,
          freedBytes: 524_288,
        },
      }),
    ),
    ...overrides,
  }
}

function renderNodesWithRouter(dataSource: ConsoleDataSource) {
  const { auth } = createTestAuth(1)
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const rootRoute = createRootRoute()
  const storageRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/storage',
    component: () => <StorageNodesPage />,
  })
  const otherRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/storage/sync',
    component: () => <div>SYNC_TARGET_PAGE</div>,
  })
  const router = createRouter({
    routeTree: rootRoute.addChildren([storageRoute, otherRoute]),
    history: createMemoryHistory({ initialEntries: ['/storage'] }),
  })

  const view = render(
    <QueryClientProvider client={queryClient}>
      <ConsoleServicesProvider value={{ auth, dataSource }}>
        <TooltipProvider delayDuration={0}>
          <Toaster />
          <RouterProvider router={router} />
        </TooltipProvider>
      </ConsoleServicesProvider>
    </QueryClientProvider>,
  )
  return { ...view, router, auth }
}

function renderMaintenanceWithRouter(dataSource: ConsoleDataSource) {
  const { auth } = createTestAuth(1)
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const rootRoute = createRootRoute()
  const maintenanceRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/storage/maintenance',
    component: () => <StorageMaintenancePage />,
  })
  const syncRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/storage/sync',
    component: () => <div>SYNC_TARGET_PAGE</div>,
  })
  const router = createRouter({
    routeTree: rootRoute.addChildren([maintenanceRoute, syncRoute]),
    history: createMemoryHistory({ initialEntries: ['/storage/maintenance'] }),
  })

  const view = render(
    <QueryClientProvider client={queryClient}>
      <ConsoleServicesProvider value={{ auth, dataSource }}>
        <TooltipProvider delayDuration={0}>
          <Toaster />
          <RouterProvider router={router} />
        </TooltipProvider>
      </ConsoleServicesProvider>
    </QueryClientProvider>,
  )
  return { ...view, router, auth }
}

function ControlledStorageSyncHarness({
  initialSearch,
  onUrlChangeSpy,
  onReturnToGallery,
  onOpenOperationInTaskLogs,
}: {
  initialSearch: StorageSyncUrlSearch
  onUrlChangeSpy?: (next: StorageSyncUrlSearch, options?: { replace?: boolean }) => void
  onReturnToGallery?: () => void
  onOpenOperationInTaskLogs?: () => void
}) {
  const [urlSearch, setUrlSearch] = useState<StorageSyncUrlSearch>(initialSearch)
  return (
    <div data-slot="app-canvas">
      <StorageSyncPage
        urlSearch={urlSearch}
        onUpdateUrlSearch={(next, options) => {
          onUrlChangeSpy?.(next, options)
          setUrlSearch(next)
        }}
        onReturnToGallery={onReturnToGallery}
        onOpenOperationInTaskLogs={onOpenOperationInTaskLogs}
      />
    </div>
  )
}

describe('C05 独立存储管理工作区（/storage · /storage/sync · /storage/maintenance）', () => {
  beforeEach(() => {
    window.localStorage.clear()
    clearAllConsoleHandoffsAndReturnState()
    vi.restoreAllMocks()
  })

  afterEach(() => {
    clearAllConsoleHandoffsAndReturnState()
    vi.useRealTimers()
  })

  it('子页 1（/storage）：分离数据库与磁盘真实状态、切回 local 保留节点、跨源改址强制新密码、测试连接、409 node_in_use 与 generation_conflict 保稿、pagehide 清明文、零原生 select', async () => {
    let saveAttempt = 0
    const updateImageStorageSettings = vi.fn(async (input) => {
      saveAttempt += 1
      if (saveAttempt === 1) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'node_in_use',
          message: '节点 wd-backup 仍有 5 条关联同步作业，禁止删除',
          outcomeUnknown: false,
        })
      }
      if (saveAttempt === 2) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: '配置版本已过期',
          conflictGeneration: 9,
          outcomeUnknown: false,
        })
      }
      return {
        ...DEFAULT_IMAGE_STORAGE_SETTINGS,
        mode: input.mode,
        enabled: input.enabled,
        localRetentionDays: input.localRetentionDays,
        generation: input.expectedGeneration + 1,
        previousGeneration: input.expectedGeneration,
        applyMode: 'hot' as const,
        idempotent: false,
        degraded: false,
      }
    })

    let settingsReadCount = 0
    const getImageStorageSettings = vi.fn(async () => {
      settingsReadCount += 1
      return {
        ...DEFAULT_IMAGE_STORAGE_SETTINGS,
        generation: settingsReadCount >= 2 ? 9 : 7,
      }
    })

    const ds = createMockDataSource({
      getImageStorageSettings,
      updateImageStorageSettings,
    })
    const { router } = renderNodesWithRouter(ds)

    // 1. 顶部紧凑双卡：真实后端 SQLite v5 + 真实本地磁盘 42 张，零原生 select/date
    expect(await screen.findByText('SQLite')).toBeInTheDocument()
    expect(screen.getByText('v5')).toBeInTheDocument()
    expect(screen.getByText(/42 张/)).toBeInTheDocument()
    expect(document.querySelectorAll('select')).toHaveLength(0)
    expect(document.querySelectorAll('input[type="date"]')).toHaveLength(0)

    // 2. 密码展示「已保存密码」徽章，无 ******** 或 [REDACTED]
    expect(screen.getAllByText('已保存密码').length).toBeGreaterThanOrEqual(1)
    expect(document.body.textContent).not.toContain('********')
    expect(document.body.textContent).not.toContain('[REDACTED]')

    // 3. 切回「仅本地」模式绝不清空已有节点列表
    fireEvent.click(screen.getByRole('button', { name: '仅本地' }))
    expect(screen.getByTestId('webdav-node-card-wd-main')).toBeInTheDocument()
    expect(screen.getByTestId('webdav-node-card-wd-backup')).toBeInTheDocument()

    // 底部出现唯一 .dk-dirty-bar 保存条
    const dirtyBars = document.querySelectorAll('.dk-dirty-bar')
    expect(dirtyBars).toHaveLength(1)

    // 4. 显式点击节点「测试连接」
    const mainCard = screen.getByTestId('webdav-node-card-wd-main')
    fireEvent.click(within(mainCard).getByRole('button', { name: '测试连接' }))
    expect(await within(mainCard).findByText('连接测试成功')).toBeInTheDocument()
    expect(ds.testWebdavNode).toHaveBeenCalledWith(
      expect.objectContaining({
        nodeId: 'wd-main',
        url: 'https://dav-a.example.com/dav',
      }),
      expect.any(AbortSignal),
    )

    // 5. 跨源修改 URL 但留空密码 -> 前端拦截并提示，pagehide 清零明文密码
    fireEvent.click(within(mainCard).getByRole('button', { name: '编辑' }))
    const dialog = await screen.findByRole('dialog')
    const urlInput = within(dialog).getByLabelText('WebDAV 服务地址（URL）')
    const pwdInput = within(dialog).getByLabelText('密码') as HTMLInputElement
    expect(pwdInput.value).toBe('')
    fireEvent.change(urlInput, {
      target: { value: 'https://other-origin.example.com/dav' },
    })
    expect(
      within(dialog).getByText(/检测到跨源变更 WebDAV 地址，必须输入明文新密码/),
    ).toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole('button', { name: '更新节点草稿' }))
    expect(
      within(dialog).getByText(/跨源变更 WebDAV 服务地址后必须重新输入明文密码/),
    ).toBeInTheDocument()

    // 输入明文密码后触发 pagehide / 强制旁路 -> 立即清零密码输入
    fireEvent.change(pwdInput, { target: { value: 'TempPlainSecret123!' } })
    expect(pwdInput.value).toBe('TempPlainSecret123!')
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    // 6. 离页守卫拦截脏草稿跳转
    await act(async () => {
      void router.navigate({ to: '/storage/sync' })
    })
    expect(
      await screen.findByText('放弃未保存的存储配置更改？'),
    ).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '继续编辑' }))
    await waitFor(() => {
      expect(
        screen.queryByText('放弃未保存的存储配置更改？'),
      ).not.toBeInTheDocument()
    })

    // 7. 第一次保存命中 409 node_in_use -> 保留用户草稿并展示冲突横幅
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    const conflictBanner = await screen.findByTestId('storage-conflict-banner')
    expect(conflictBanner).toHaveTextContent('409 node_in_use')
    expect(document.querySelector('.dk-dirty-bar')).not.toBeNull()

    // 8. 第二次保存命中 409 generation_conflict -> 保留草稿并支持刷新版本号后重新提交
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => {
      expect(screen.getByTestId('storage-conflict-banner')).toHaveTextContent(
        '409 generation_conflict',
      )
    })
    fireEvent.click(screen.getByRole('button', { name: '刷新版本（保留草稿）' }))
    await waitFor(() => {
      expect(screen.getByText('配置版本 v9')).toBeInTheDocument()
    })
    // 草稿仍保留，点击保存使用新版本号 9 成功提交
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => {
      expect(updateImageStorageSettings).toHaveBeenLastCalledWith(
        expect.objectContaining({
          mode: 'local',
          expectedGeneration: 9,
        }),
        expect.any(AbortSignal),
      )
    })

    // 强制旁路验证不抛出
    await act(async () => {
      await runWithForcedNavigationBypass(() => {})
    })
  })

  it('子页 2（/storage/sync · A20 & J09 & J10）：>50 失败分页、节点停用暂停不算成功、空选禁扩全量、跨批切换、历史补传入队与 J10、J09 消费与移出队列现态提示', async () => {
    const ds = createMockDataSource()
    const { auth } = createTestAuth(1)
    const onUpdateUrlSearch = vi.fn()
    const onReturnToGallery = vi.fn()
    const onOpenOperationInTaskLogs = vi.fn()

    const view = render(
      <ConsoleServicesProvider value={{ auth, dataSource: ds }}>
        <TooltipProvider delayDuration={0}>
          <Toaster />
          <StorageSyncPage
            urlSearch={{ page_size: 50 }}
            onUpdateUrlSearch={onUpdateUrlSearch}
            onReturnToGallery={onReturnToGallery}
            onOpenOperationInTaskLogs={onOpenOperationInTaskLogs}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    // 1. >50 失败作业分页（total=65, 50/100/200 页长，零原生 select）
    expect(await screen.findByText('2026-12-30/fail-1.png')).toBeInTheDocument()
    expect(screen.getByText('2026-12-30/paused-1.png')).toBeInTheDocument()
    expect(document.querySelectorAll('select')).toHaveLength(0)

    // 2. paused_node_disabled 独立展示且绝不可勾选重试
    const pausedCheckbox = screen.getByRole('checkbox', {
      name: '选择作业 job-002',
    })
    expect(pausedCheckbox).toBeDisabled()
    expect(screen.getAllByText('节点已停用暂停').length).toBeGreaterThanOrEqual(
      1,
    )

    // 3. 空选时「重试已选（0）」按钮禁用，点击零出站请求（绝不扩大为全量！）
    const retrySelectedBtn = screen.getByRole('button', {
      name: '重试已选（0）',
    })
    expect(retrySelectedBtn).toBeDisabled()
    fireEvent.click(retrySelectedBtn)
    expect(ds.retryStorageSync).not.toHaveBeenCalled()

    // 4. 勾选失败作业 job-001 -> 重试已选仅发 mode='jobs', jobIds=['job-001']，返回 operationId 提供 J10 入口
    fireEvent.click(
      screen.getByRole('checkbox', { name: '选择作业 job-001' }),
    )
    fireEvent.click(screen.getByRole('button', { name: '重试已选（1）' }))
    await waitFor(() => {
      expect(ds.retryStorageSync).toHaveBeenCalledWith(
        { mode: 'jobs', jobIds: ['job-001'] },
        expect.any(AbortSignal),
      )
    })
    const j10RetryBtn = await screen.findByTestId('j10-retry-task-log-btn')
    fireEvent.click(j10RetryBtn)
    expect(onOpenOperationInTaskLogs).toHaveBeenCalledTimes(1)
    const j10RetryHandoff = consumeConsoleHandoff(['J10'], { sessionEpoch: 1 })
    expect(j10RetryHandoff?.payload).toEqual({
      flowId: 'J10',
      operationId: 'op_retry_77',
    })

    // 5. 跨批汇总展示 batch-1 与 batch-2，点击切换单批仅走内存筛选（绝不写进 URL！）
    expect(screen.getAllByText('batch-1').length).toBeGreaterThanOrEqual(1)
    expect(screen.getAllByText('batch-2').length).toBeGreaterThanOrEqual(1)
    fireEvent.click(screen.getByRole('button', { name: /batch-2/ }))
    await waitFor(() => {
      expect(ds.listMediaSyncJobs).toHaveBeenCalledWith(
        expect.objectContaining({ batchId: 'batch-2' }),
        expect.any(AbortSignal),
      )
    })
    // onUpdateUrlSearch 绝不携带 batch_id / rel / q
    for (const [callArg] of onUpdateUrlSearch.mock.calls as Array<
      [StorageSyncUrlSearch]
    >) {
      expect(callArg).not.toHaveProperty('batch_id')
      expect(callArg).not.toHaveProperty('rel')
      expect(callArg).not.toHaveProperty('q')
    }

    // 6. 历史图片补传二次确认 -> 入队与完成语义分离 + 6 类跳过统计 + J10 跳转
    fireEvent.click(screen.getByRole('button', { name: '历史图片补传' }))
    const histDialog = await screen.findByRole('dialog')
    fireEvent.click(
      within(histDialog).getByRole('button', { name: '确认发起补传' }),
    )
    const histBanner = await screen.findByTestId('history-sync-result-banner')
    expect(histBanner).toHaveTextContent('历史补传已入队 12 项（非已完成同步）')
    expect(histBanner).toHaveTextContent('已同步跳过')
    expect(histBanner).toHaveTextContent('归属其他节点')
    fireEvent.click(screen.getByTestId('j10-history-task-log-btn'))
    expect(onOpenOperationInTaskLogs).toHaveBeenCalledTimes(2)
    const j10HistHandoff = consumeConsoleHandoff(['J10'], { sessionEpoch: 1 })
    expect(j10HistHandoff?.payload).toEqual({
      flowId: 'J10',
      operationId: 'op_hist_99',
    })

    // 7. 独立高危「重试全部失败任务」二次确认后才发 mode='all', confirmAll=true
    fireEvent.click(screen.getByRole('button', { name: '重试全部失败任务' }))
    const retryAllDialog = await screen.findByRole('dialog')
    expect(retryAllDialog).toHaveTextContent('节点停用暂停任务（本次不重试）')
    fireEvent.click(
      within(retryAllDialog).getByRole('button', { name: '确认全部重试' }),
    )
    await waitFor(() => {
      expect(ds.retryStorageSync).toHaveBeenCalledWith(
        { mode: 'all', confirmAll: true },
        expect.any(AbortSignal),
      )
    })

    view.unmount()

    // 8. 消费 J09：图片已移出同步队列时清晰提示现态（不报 404、不造假行）并提供「返回图片管理」
    const emptyJ09Ds = createMockDataSource({
      listMediaSyncJobs: vi.fn(async () =>
        makeSyncJobsResponse({ items: [], total: 0, hasMore: false }),
      ),
    })
    publishConsoleHandoff(
      {
        flowId: 'J09',
        rel: '2026-12-30/already-synced.png',
        nodeId: 'wd-main',
      },
      { sessionEpoch: 1 },
    )

    render(
      <ConsoleServicesProvider value={{ auth, dataSource: emptyJ09Ds }}>
        <TooltipProvider delayDuration={0}>
          <StorageSyncPage
            urlSearch={{ page_size: 50 }}
            onUpdateUrlSearch={vi.fn()}
            onReturnToGallery={onReturnToGallery}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    expect(
      await screen.findByTestId('j09-focus-banner'),
    ).toHaveTextContent('2026-12-30/already-synced.png')
    expect(
      await screen.findByTestId('j09-empty-present-state'),
    ).toHaveTextContent('该图片当前已不在同步队列中')
    expect(emptyJ09Ds.listMediaSyncJobs).toHaveBeenCalledWith(
      expect.objectContaining({
        rel: '2026-12-30/already-synced.png',
        nodeId: 'wd-main',
      }),
      expect.any(AbortSignal),
    )

    fireEvent.click(
      within(screen.getByTestId('j09-empty-present-state')).getByRole(
        'button',
        { name: '返回图片管理' },
      ),
    )
    expect(onReturnToGallery).toHaveBeenCalledTimes(1)
  })

  it('子页 3（/storage/maintenance · A21）：默认 verify_remote=false 远端零请求、清理二次强确认列真实范围、取消零写、超时不自动重试', async () => {
    const runImageRetention = vi
      .fn()
      .mockRejectedValueOnce(
        new ConsoleServiceError({
          kind: 'network_unknown',
          code: 'request_timeout',
          message: '保留期清理超时，无法确认结果',
          outcomeUnknown: true,
        }),
      )
      .mockResolvedValueOnce({
        ok: true as const,
        runAt: '2026-12-30T10:00:00+08:00',
        local: {
          scanned: 10,
          removed: 2,
          protectedUnsynced: 1,
          skippedNoTimestamp: 0,
          errors: 0,
          freedBytes: 1048576,
        },
        remote: {
          enabled: true,
          scanned: 10,
          candidates: 1,
          removed: 1,
          skippedDisabled: 0,
          skippedNoVerifiedAt: 0,
          protectedUnowned: 0,
          protectedInFlight: 0,
          protectedMismatch: 0,
          errors: 0,
          freedBytes: 524288,
        },
        thumbnails: {
          scanned: 10,
          removed: 3,
          errors: 0,
          freedBytes: 131072,
        },
      })

    const ds = createMockDataSource({ runImageRetention })
    renderMaintenanceWithRouter(ds)

    // 1. 副本一致性核验默认 verify_remote=false（远端零请求）
    const reconcileBtn = await screen.findByRole('button', {
      name: '执行本地与暂存核验',
    })
    fireEvent.click(reconcileBtn)
    await waitFor(() => {
      expect(ds.reconcileImageStorage).toHaveBeenCalledWith(
        { verifyRemote: false },
        expect.any(AbortSignal),
      )
    })
    const reconcileBox = await screen.findByTestId('reconcile-result-box')
    expect(reconcileBox).toHaveTextContent('未执行远端核验')

    // 显式开启远端核验开关 -> 发送 verifyRemote: true
    fireEvent.click(
      screen.getByRole('switch', { name: '同时核验远端 WebDAV 副本' }),
    )
    fireEvent.click(
      screen.getByRole('button', { name: '执行本地 + 远端核验' }),
    )
    await waitFor(() => {
      expect(ds.reconcileImageStorage).toHaveBeenCalledWith(
        { verifyRemote: true },
        expect.any(AbortSignal),
      )
    })

    // 2. 手动执行保留期清理：弹出高危二次确认列示当前已保存真实清理范围，取消=零写入
    fireEvent.click(screen.getByRole('button', { name: '手动执行保留期清理' }))
    const confirmDialog = await screen.findByRole('dialog')
    expect(confirmDialog).toHaveTextContent('清理超过 15 天的已到期本地原图')
    expect(confirmDialog).toHaveTextContent('清理超过 7 天的缩略图缓存')
    expect(confirmDialog).toHaveTextContent('删除超过 30 天的已核验归属远端副本')

    fireEvent.click(within(confirmDialog).getByRole('button', { name: '取消' }))
    expect(runImageRetention).not.toHaveBeenCalled()

    // 3. 确认后遇超时/outcomeUnknown -> 仅调用 1 次绝不自动重试，清晰告警
    fireEvent.click(screen.getByRole('button', { name: '手动执行保留期清理' }))
    const confirmDialog2 = await screen.findByRole('dialog')
    fireEvent.click(
      within(confirmDialog2).getByRole('button', { name: '确认立即清理' }),
    )
    const errBanner = await screen.findByTestId('retention-error-banner')
    expect(errBanner).toHaveTextContent('保留期清理结果未知（绝不自动重试）')
    expect(runImageRetention).toHaveBeenCalledTimes(1)

    // 4. 管理员手动确认再执行成功 -> 展示三通道清理报告并标明已写审计
    fireEvent.click(screen.getByRole('button', { name: '手动执行保留期清理' }))
    const confirmDialog3 = await screen.findByRole('dialog')
    fireEvent.click(
      within(confirmDialog3).getByRole('button', { name: '确认立即清理' }),
    )
    const reportBox = await screen.findByTestId('retention-result-box')
    expect(reportBox).toHaveTextContent('三通道清理报告')
    expect(reportBox).toHaveTextContent('已写审计')
    expect(runImageRetention).toHaveBeenCalledTimes(2)
  })

  it('[CRITICAL-1] 同步队列在途任务持续单飞轮询，且监听 visibilitychange 在隐藏时暂停、切回可见后恢复', async () => {
    vi.useFakeTimers()
    const origVisibility = Object.getOwnPropertyDescriptor(
      document,
      'visibilityState',
    )
    const setVisibility = (state: DocumentVisibilityState) => {
      Object.defineProperty(document, 'visibilityState', {
        configurable: true,
        get: () => state,
      })
      document.dispatchEvent(new Event('visibilitychange'))
    }

    try {
      setVisibility('visible')
      const activeJobsRes = makeSyncJobsResponse({
        summary: {
          total: 10,
          pending: 2,
          running: 1,
          cleanupStaging: 0,
          succeeded: 5,
          failed: 2,
          pausedNodeDisabled: 0,
        },
      })
      const listMediaSyncJobs = vi.fn(async () => activeJobsRes)
      const getStorageSyncStatus = vi.fn(async () => ({
        ...DEFAULT_SYNC_STATUS,
        pending: 2,
        running: 1,
      }))
      const ds = createMockDataSource({
        listMediaSyncJobs,
        getStorageSyncStatus,
      })
      const { auth } = createTestAuth(1)

      const view = render(
        <ConsoleServicesProvider value={{ auth, dataSource: ds }}>
          <TooltipProvider delayDuration={0}>
            <StorageSyncPage
              urlSearch={{ page_size: 50 }}
              onUpdateUrlSearch={vi.fn()}
            />
          </TooltipProvider>
        </ConsoleServicesProvider>,
      )

      // 首轮微任务加载完成
      await act(async () => {
        await Promise.resolve()
        await Promise.resolve()
        await Promise.resolve()
      })
      expect(listMediaSyncJobs).toHaveBeenCalledTimes(1)

      // 第 1 次 5s 轮询触发
      await act(async () => {
        await vi.advanceTimersByTimeAsync(5000)
      })
      expect(listMediaSyncJobs).toHaveBeenCalledTimes(2)

      // 第 2 次 5s 轮询继续触发（证明不会在 1 次后永久停摆）
      await act(async () => {
        await vi.advanceTimersByTimeAsync(5000)
      })
      expect(listMediaSyncJobs).toHaveBeenCalledTimes(3)

      // 标签页隐藏 -> 暂停轮询
      act(() => {
        setVisibility('hidden')
      })
      await act(async () => {
        await vi.advanceTimersByTimeAsync(15000)
      })
      expect(listMediaSyncJobs).toHaveBeenCalledTimes(3)

      // 切回可见 -> 重新调度轮询
      act(() => {
        setVisibility('visible')
      })
      await act(async () => {
        await vi.advanceTimersByTimeAsync(5000)
      })
      expect(listMediaSyncJobs).toHaveBeenCalledTimes(4)

      // 卸载后彻底停止
      view.unmount()
      await act(async () => {
        await vi.advanceTimersByTimeAsync(15000)
      })
      expect(listMediaSyncJobs).toHaveBeenCalledTimes(4)
    } finally {
      if (origVisibility) {
        Object.defineProperty(document, 'visibilityState', origVisibility)
      } else {
        delete (document as unknown as Record<string, unknown>).visibilityState
      }
      vi.useRealTimers()
    }
  })

  it('[CRITICAL-2] J09 带 nodeId 进入同步队列后，可切回全部节点、清除单图定位同步清空 node_id、空态按钮同步清除 URL node_id', async () => {
    const listMediaSyncJobs = vi.fn<
      NonNullable<ConsoleDataSource['listMediaSyncJobs']>
    >(async () => makeSyncJobsResponse())
    const ds = createMockDataSource({ listMediaSyncJobs })
    const { auth } = createTestAuth(1)
    const urlSpy = vi.fn()

    // 场景 A：带 rel + nodeId 进入，节点下拉切回「全部节点」不再卡死
    publishConsoleHandoff(
      {
        flowId: 'J09',
        rel: '2026-12-30/focus-a.png',
        nodeId: 'wd-main',
      },
      { sessionEpoch: 1 },
    )
    const viewA = render(
      <ConsoleServicesProvider value={{ auth, dataSource: ds }}>
        <TooltipProvider delayDuration={0}>
          <ControlledStorageSyncHarness
            initialSearch={{ page_size: 50 }}
            onUrlChangeSpy={urlSpy}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    expect(await screen.findByTestId('j09-focus-banner')).toHaveTextContent(
      '2026-12-30/focus-a.png',
    )
    await waitFor(() => {
      expect(listMediaSyncJobs).toHaveBeenLastCalledWith(
        expect.objectContaining({
          rel: '2026-12-30/focus-a.png',
          nodeId: 'wd-main',
        }),
        expect.any(AbortSignal),
      )
    })

    // 通过节点下拉切回「全部节点」：保留 rel 定位但彻底解除 nodeId 锁定
    fireEvent.click(screen.getByRole('combobox', { name: '按目标节点筛选' }))
    fireEvent.click(await screen.findByRole('option', { name: '全部节点' }))
    await waitFor(() => {
      const lastCall = listMediaSyncJobs.mock.calls.at(-1)?.[0]
      expect(lastCall).toMatchObject({ rel: '2026-12-30/focus-a.png' })
      expect(lastCall).not.toHaveProperty('nodeId')
    })
    expect(
      screen.getByRole('combobox', { name: '按目标节点筛选' }),
    ).toHaveTextContent('全部节点')
    viewA.unmount()

    // 场景 B：点击 J09 横幅「清除单图定位」一并清空 URL node_id
    listMediaSyncJobs.mockClear()
    urlSpy.mockClear()
    publishConsoleHandoff(
      {
        flowId: 'J09',
        rel: '2026-12-30/focus-b.png',
        nodeId: 'wd-main',
      },
      { sessionEpoch: 1 },
    )
    const viewB = render(
      <ConsoleServicesProvider value={{ auth, dataSource: ds }}>
        <TooltipProvider delayDuration={0}>
          <ControlledStorageSyncHarness
            initialSearch={{ page_size: 50 }}
            onUrlChangeSpy={urlSpy}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    expect(await screen.findByTestId('j09-focus-banner')).toBeInTheDocument()
    await waitFor(() => {
      expect(listMediaSyncJobs).toHaveBeenLastCalledWith(
        expect.objectContaining({ nodeId: 'wd-main' }),
        expect.any(AbortSignal),
      )
    })
    fireEvent.click(screen.getByRole('button', { name: '清除单图定位' }))
    await waitFor(() => {
      expect(screen.queryByTestId('j09-focus-banner')).not.toBeInTheDocument()
      const lastCall = listMediaSyncJobs.mock.calls.at(-1)?.[0]
      expect(lastCall).not.toHaveProperty('rel')
      expect(lastCall).not.toHaveProperty('nodeId')
    })
    const lastUrlB = urlSpy.mock.calls.at(-1)?.[0] as StorageSyncUrlSearch
    expect(lastUrlB.node_id).toBeUndefined()
    viewB.unmount()

    // 场景 C：J09 空态「查看全部同步队列」调用 handleClearFilters 清空 URL node_id 与焦点
    const emptyDs = createMockDataSource({
      listMediaSyncJobs: vi.fn(async () =>
        makeSyncJobsResponse({ items: [], total: 0, hasMore: false }),
      ),
    })
    urlSpy.mockClear()
    publishConsoleHandoff(
      {
        flowId: 'J09',
        rel: '2026-12-30/already-gone.png',
        nodeId: 'wd-main',
      },
      { sessionEpoch: 1 },
    )
    render(
      <ConsoleServicesProvider value={{ auth, dataSource: emptyDs }}>
        <TooltipProvider delayDuration={0}>
          <ControlledStorageSyncHarness
            initialSearch={{ page_size: 50 }}
            onUrlChangeSpy={urlSpy}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    const emptyBox = await screen.findByTestId('j09-empty-present-state')
    fireEvent.click(
      within(emptyBox).getByRole('button', { name: '查看全部同步队列' }),
    )
    await waitFor(() => {
      expect(screen.queryByTestId('j09-focus-banner')).not.toBeInTheDocument()
      const lastUrlC = urlSpy.mock.calls.at(-1)?.[0] as StorageSyncUrlSearch
      expect(lastUrlC.node_id).toBeUndefined()
    })
  })

  it('[CRITICAL-3] J10 返回 /storage/sync 时不与首次 page_size 规范化竞态，且等待目标页加载完成后再恢复滚动快照', async () => {
    let resolvePage2!: (res: MediaSyncJobsListResult) => void
    const page2Promise = new Promise<MediaSyncJobsListResult>((resolve) => {
      resolvePage2 = resolve
    })

    const listMediaSyncJobs = vi.fn(async (query) => {
      if (
        query?.status === 'failed' &&
        query?.nodeId === 'wd-main' &&
        query?.page === 2 &&
        query?.pageSize === 100
      ) {
        return page2Promise
      }
      return makeSyncJobsResponse({
        total: 180,
        page: 1,
        pageSize: 50,
      })
    })
    const ds = createMockDataSource({ listMediaSyncJobs })
    const { auth } = createTestAuth(1)
    const urlSpy = vi.fn()

    // 预存 J10 返回快照（目标：failed + wd-main + 第 2 页 + 100/页 + scrollTop 360）
    saveConsoleReturnSnapshot(
      '/storage/sync',
      {
        filters: { status: 'failed', node_id: 'wd-main' },
        page: 2,
        pageSize: 100,
        scrollTop: 360,
        scrollContainerSelector: '[data-slot="app-canvas"]',
      },
      { sessionEpoch: 1 },
    )

    render(
      <ConsoleServicesProvider value={{ auth, dataSource: ds }}>
        <TooltipProvider delayDuration={0}>
          <ControlledStorageSyncHarness
            initialSearch={{}}
            onUrlChangeSpy={urlSpy}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    // 1. page_size 规范化不得抢先下发 { page_size: 50 }，而是由返回快照一次性恢复目标 URL
    await waitFor(() => {
      expect(urlSpy).toHaveBeenCalledWith(
        {
          status: 'failed',
          node_id: 'wd-main',
          page: 2,
          page_size: 100,
        },
        { replace: true },
      )
    })
    expect(urlSpy).not.toHaveBeenCalledWith(
      { page_size: 50 },
      { replace: true },
    )

    // 2. 在目标第 2 页数据尚未返回前，绝不提前消费滚动快照
    await act(async () => {
      await new Promise((r) => setTimeout(r, 30))
    })
    const canvas = document.querySelector<HTMLElement>(
      '[data-slot="app-canvas"]',
    )
    expect(canvas).not.toBeNull()
    expect(canvas?.scrollTop).toBe(0)

    // 3. 目标第 2 页数据返回渲染完成后，精确恢复滚动位置 360
    await act(async () => {
      resolvePage2(
        makeSyncJobsResponse({
          items: [
            makeSyncJob({
              jobId: 'job-p2-001',
              rel: '2026-12-30/page2-item.png',
              nodeId: 'wd-main',
              status: 'failed',
            }),
          ],
          total: 180,
          page: 2,
          pageSize: 100,
        }),
      )
    })
    expect(
      await screen.findByText('2026-12-30/page2-item.png'),
    ).toBeInTheDocument()
    await waitFor(() => {
      expect(canvas?.scrollTop).toBe(360)
    })
  })

  it('[WARNING-1 & WARNING-2] 保留期清理策略加载失败时禁用清理，执行期间启用离页守卫，且三通道报告完整展示错误计数与告警态', async () => {
    // 1. 策略读取失败 -> 触发按钮禁用，禁止无真实策略预览下误触发清理
    const failedSettingsDs = createMockDataSource({
      getImageStorageSettings: vi.fn(async () => {
        throw new ConsoleServiceError({
          kind: 'unavailable',
          status: 503,
          code: 'business_storage_not_ready',
          message: '配置读取失败',
          outcomeUnknown: false,
        })
      }),
    })
    const failedView = renderMaintenanceWithRouter(failedSettingsDs)
    expect(
      await screen.findByText(/读取已保存保留策略失败/),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '手动执行保留期清理' }),
    ).toBeDisabled()
    failedView.unmount()

    // 2. 清理运行中离页守卫 + 错误计数与告警态展示
    let resolveRetention!: (res: StorageRetentionRunResult) => void
    const retentionPromise = new Promise<StorageRetentionRunResult>(
      (resolve) => {
        resolveRetention = resolve
      },
    )
    const ds = createMockDataSource({
      runImageRetention: vi.fn(() => retentionPromise),
    })
    const { router } = renderMaintenanceWithRouter(ds)

    const triggerBtn = await screen.findByRole('button', {
      name: '手动执行保留期清理',
    })
    await waitFor(() => expect(triggerBtn).toBeEnabled())
    fireEvent.click(triggerBtn)
    const confirmDialog = await screen.findByRole('dialog')
    fireEvent.click(
      within(confirmDialog).getByRole('button', { name: '确认立即清理' }),
    )

    // 清理执行中触发路由离开 -> 被 useUnsavedGuard 拦截
    await act(async () => {
      void router.navigate({ to: '/storage/sync' })
    })
    expect(
      await screen.findByText('保留期清理仍在执行中，确认离开？'),
    ).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '继续等待结果' }))
    await waitFor(() => {
      expect(
        screen.queryByText('保留期清理仍在执行中，确认离开？'),
      ).not.toBeInTheDocument()
    })

    // 返回带局部错误的清理报告 -> 头部切告警语义，展示本地/远端/缩略图全部错误与保护统计
    await act(async () => {
      resolveRetention({
        ok: true,
        runAt: '2026-12-30T11:30:00+08:00',
        local: {
          scanned: 25,
          removed: 3,
          protectedUnsynced: 4,
          skippedNoTimestamp: 2,
          errors: 2,
          freedBytes: 1_048_576,
        },
        remote: {
          enabled: true,
          scanned: 20,
          candidates: 6,
          removed: 1,
          skippedDisabled: 3,
          skippedNoVerifiedAt: 1,
          protectedUnowned: 2,
          protectedInFlight: 1,
          protectedMismatch: 1,
          errors: 3,
          freedBytes: 524_288,
        },
        thumbnails: {
          scanned: 30,
          removed: 5,
          errors: 1,
          freedBytes: 262_144,
        },
      })
    })

    const reportBox = await screen.findByTestId('retention-result-box')
    expect(reportBox).toHaveAttribute('data-has-errors', 'true')
    expect(reportBox).toHaveTextContent('存在 6 项错误')
    expect(reportBox).toHaveTextContent('部分失败 · 6 项错误')
    expect(reportBox).toHaveTextContent('无时间戳跳过 2')
    expect(reportBox).toHaveTextContent('停用跳过 3')
    expect(reportBox).toHaveTextContent('非归属 2 / 在途 1 / 校验不符 1')
  })

  it('[WARNING-3 & WARNING-4 & NIT-13] 历史补传/全量重试超时或维护态关闭弹窗并持久化告警；搜索清空取消防抖归位页码；切批次归 1 且不重复请求 /api/settings；运行/维护态禁复选框', async () => {
    const getImageStorageNodes = vi.fn(async () => ({
      defaultNodeId: 'wd-main',
      nodes: [
        { id: 'wd-main', name: '主 WebDAV', enabled: true },
        { id: 'wd-backup', name: '备用 WebDAV', enabled: false },
      ],
      generation: 7,
    }))
    const listMediaSyncJobs = vi.fn<
      NonNullable<ConsoleDataSource['listMediaSyncJobs']>
    >(async () =>
      makeSyncJobsResponse({ total: 120, page: 1, pageSize: 50 }),
    )
    const getStorageSyncStatus = vi.fn(async () => DEFAULT_SYNC_STATUS)
    const startStorageSyncHistory = vi.fn(async () => {
      throw new ConsoleServiceError({
        kind: 'network_unknown',
        code: 'request_timeout',
        message: '历史补传请求超时，结果未知',
        outcomeUnknown: true,
      })
    })
    const retryStorageSync = vi.fn<
      NonNullable<ConsoleDataSource['retryStorageSync']>
    >(async () => {
      throw new ConsoleServiceError({
        kind: 'maintenance',
        status: 503,
        code: 'maintenance_mode',
        message: '系统处于维护态，禁止重试写入',
        outcomeUnknown: false,
      })
    })

    const ds = createMockDataSource({
      getImageStorageNodes,
      listMediaSyncJobs,
      getStorageSyncStatus,
      startStorageSyncHistory,
      retryStorageSync,
    })
    const { auth } = createTestAuth(1)
    const urlSpy = vi.fn()

    render(
      <ConsoleServicesProvider value={{ auth, dataSource: ds }}>
        <TooltipProvider delayDuration={0}>
          <Toaster />
          <ControlledStorageSyncHarness
            initialSearch={{ page: 2, page_size: 50 }}
            onUrlChangeSpy={urlSpy}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    expect(await screen.findByText('2026-12-30/fail-1.png')).toBeInTheDocument()
    expect(getImageStorageNodes).toHaveBeenCalledTimes(1)

    // 1. 批次芯片切换：页码从第 2 页归位第 1 页，且绝不重复请求 /api/settings（NIT-13）
    fireEvent.click(screen.getByRole('button', { name: /batch-2/ }))
    await waitFor(() => {
      const lastUrl = urlSpy.mock.calls.at(-1)?.[0] as StorageSyncUrlSearch
      expect(lastUrl.page).toBeUndefined()
    })
    expect(getImageStorageNodes).toHaveBeenCalledTimes(1)

    // 切回第 2 页后测试搜索清空：取消 200ms 防抖并归位第 1 页
    fireEvent.click(screen.getByRole('button', { name: '下一页' }))
    await waitFor(() => {
      const lastUrl = urlSpy.mock.calls.at(-1)?.[0] as StorageSyncUrlSearch
      expect(lastUrl.page).toBe(2)
    })
    const searchInput = screen.getByLabelText('搜索同步作业')
    listMediaSyncJobs.mockClear()
    fireEvent.change(searchInput, { target: { value: 'stale-query' } })
    fireEvent.click(screen.getByRole('button', { name: '清空搜索' }))
    await waitFor(() => {
      const lastUrl = urlSpy.mock.calls.at(-1)?.[0] as StorageSyncUrlSearch
      expect(lastUrl.page).toBeUndefined()
    })
    await act(async () => {
      await new Promise((r) => setTimeout(r, 260))
    })
    for (const [callArg] of listMediaSyncJobs.mock.calls) {
      expect(callArg?.q).not.toBe('stale-query')
    }

    // 1.5 单条重试在途期间禁用行复选框与全选复选框（NIT-13）
    let resolveSingleRetry!: () => void
    retryStorageSync.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveSingleRetry = () =>
            resolve({ ok: true as const, retried: 1, operationId: 'op_single_1' })
        }),
    )
    fireEvent.click(screen.getByRole('button', { name: '重试' }))
    await waitFor(() => {
      expect(
        screen.getByRole('checkbox', { name: '选择作业 job-001' }),
      ).toBeDisabled()
      expect(
        screen.getByRole('checkbox', { name: '全选当前页失败作业' }),
      ).toBeDisabled()
    })
    await act(async () => {
      resolveSingleRetry()
    })
    await waitFor(() => {
      expect(
        screen.getByRole('checkbox', { name: '选择作业 job-001' }),
      ).toBeEnabled()
    })

    // 2. 历史补传遇 outcomeUnknown -> 立即关闭确认弹窗并展示持久化告警横幅与刷新按钮
    fireEvent.click(screen.getByRole('button', { name: '历史图片补传' }))
    const histDialog = await screen.findByRole('dialog')
    fireEvent.click(
      within(histDialog).getByRole('button', { name: '确认发起补传' }),
    )
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    const alertBanner = await screen.findByTestId('sync-write-alert-banner')
    expect(alertBanner).toHaveTextContent('历史图片补传结果未知')
    listMediaSyncJobs.mockClear()
    fireEvent.click(within(alertBanner).getByRole('button', { name: '刷新队列核对' }))
    await waitFor(() => {
      expect(listMediaSyncJobs).toHaveBeenCalledTimes(1)
    })

    // 3. 全量重试遇维护态 -> 关闭弹窗、持久化告警横幅，且行复选框被禁用（NIT-13）
    fireEvent.click(screen.getByRole('button', { name: '重试全部失败任务' }))
    const retryAllDialog = await screen.findByRole('dialog')
    fireEvent.click(
      within(retryAllDialog).getByRole('button', { name: '确认全部重试' }),
    )
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(screen.getByTestId('sync-write-alert-banner')).toHaveTextContent(
      '全量重试失败任务未执行',
    )
    expect(
      screen.getByRole('checkbox', { name: '选择作业 job-001' }),
    ).toBeDisabled()
  })

  it('[WARNING-5 & WARNING-6 & NIT-14 & NIT-10] 改节点连接字段清除旧测试缓存、远端保留天数非法输入不渲染 NaN、哨兵密码显式报错且卸载清零密码 DOM、media_sync_jobs_failed 错误码映射', async () => {
    // NIT-10: SAFE_ERROR_CATALOG 映射 media_sync_jobs_failed
    const parsedErr = parseApiErrorEnvelope(503, {
      detail: { code: 'media_sync_jobs_failed', message: 'raw backend detail' },
    })
    expect(parsedErr.code).toBe('media_sync_jobs_failed')
    expect(parsedErr.kind).toBe('unavailable')
    expect(parsedErr.message).toBe('同步作业列表读取失败，请稍后重试')

    const ds = createMockDataSource()
    renderNodesWithRouter(ds)

    const mainCard = await screen.findByTestId('webdav-node-card-wd-main')

    // WARNING-5: 先测试连接得到绿色成功缓存，编辑节点改路径后未重测 -> 旧成功缓存被清除
    fireEvent.click(within(mainCard).getByRole('button', { name: '测试连接' }))
    expect(await within(mainCard).findByText('连接测试成功')).toBeInTheDocument()

    fireEvent.click(within(mainCard).getByRole('button', { name: '编辑' }))
    const editDialog = await screen.findByRole('dialog')

    // NIT-14: 输入哨兵占位符 ******** 或 [REDACTED] 直接校验报错，不静默置空
    const pwdInput = within(editDialog).getByLabelText(
      '密码',
    ) as HTMLInputElement
    fireEvent.change(pwdInput, { target: { value: '********' } })
    fireEvent.click(
      within(editDialog).getByRole('button', { name: '更新节点草稿' }),
    )
    expect(
      within(editDialog).getByText(/请勿输入占位符/),
    ).toBeInTheDocument()
    fireEvent.change(pwdInput, { target: { value: '[REDACTED]' } })
    fireEvent.click(
      within(editDialog).getByRole('button', { name: '更新节点草稿' }),
    )
    expect(
      within(editDialog).getByText(/请勿输入占位符/),
    ).toBeInTheDocument()

    // 同源改路径并输入真实临时密码，提交后验证旧测试缓存已清除且弹窗卸载时清零密码 DOM 值
    const urlInput = within(editDialog).getByLabelText('WebDAV 服务地址（URL）')
    fireEvent.change(urlInput, {
      target: { value: 'https://dav-a.example.com/dav-v2' },
    })
    fireEvent.change(pwdInput, { target: { value: 'RealNewPass2026!' } })
    fireEvent.click(
      within(editDialog).getByRole('button', { name: '更新节点草稿' }),
    )
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    // 卸载 cleanup 显式清零原密码 input DOM value
    expect(pwdInput.value).toBe('')
    // 卡片上旧的绿色「连接测试成功」已清除
    expect(
      within(screen.getByTestId('webdav-node-card-wd-main')).queryByText(
        '连接测试成功',
      ),
    ).not.toBeInTheDocument()

    // WARNING-6: 远端保留天数输入非法字符或空值时，自动清理提示条绝不输出 NaN
    const webdavRetentionInput = screen.getByLabelText('WebDAV 远端（天）')
    fireEvent.change(webdavRetentionInput, { target: { value: '' } })
    const noticeEmpty = screen.getByTestId('webdav-auto-cleanup-notice')
    expect(noticeEmpty.textContent).not.toContain('NaN')
    expect(noticeEmpty).toHaveTextContent('请先输入有效的非负整数远端保留天数')

    fireEvent.change(webdavRetentionInput, { target: { value: '-5' } })
    const noticeNeg = screen.getByTestId('webdav-auto-cleanup-notice')
    expect(noticeNeg.textContent).not.toContain('NaN')
    expect(noticeNeg).toHaveTextContent('请先输入有效的非负整数远端保留天数')

    fireEvent.change(webdavRetentionInput, { target: { value: '1.5' } })
    const noticeFloat = screen.getByTestId('webdav-auto-cleanup-notice')
    expect(noticeFloat.textContent).not.toContain('NaN')
    expect(noticeFloat).toHaveTextContent('请先输入有效的非负整数远端保留天数')
  })
})

import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import { Toaster } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ConsoleServiceError,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type ImageStorageNodesSnapshot,
  type ImageStorageSummary,
  type StorageReconcileResult,
  type StorageRetentionRunResult,
  type StorageSyncHistoryResult,
  type StorageSyncStatusSnapshot,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import { TooltipProvider } from '@/components/ui/tooltip'
import { GalleryStorageModal } from './GalleryStorageModal'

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
    setSession: (patch) => {
      session = { ...session, ...patch }
      listeners.forEach((fn) => fn())
    },
  }
}

const DEFAULT_SUMMARY: ImageStorageSummary = {
  diskTotalMb: 102400,
  diskUsedMb: 40960,
  diskFreeMb: 61440,
  imageCount: 120,
  imageSizeMb: 512,
  imageSizeBytes: 536870912,
  catalogCount: 185,
}

const DEFAULT_NODES: ImageStorageNodesSnapshot = {
  defaultNodeId: 'wd-main',
  nodes: [
    { id: 'wd-main', name: '主 WebDAV 节点', enabled: true },
    { id: 'wd-bak', name: '备用 WebDAV 节点', enabled: true },
    { id: 'wd-off', name: '已停用节点', enabled: false },
  ],
  generation: 3,
}

function makeSyncStatus(
  overrides?: Partial<StorageSyncStatusSnapshot>,
): StorageSyncStatusSnapshot {
  return {
    paused: false,
    total: 20,
    pending: 0,
    running: 0,
    cleanupStaging: 0,
    succeeded: 18,
    failed: 1,
    pausedNodeDisabled: 1,
    activeBatchId: 'batch-2026-01',
    batchTotal: 10,
    batchSucceeded: 9,
    batchFailed: 1,
    batchPending: 0,
    recentErrors: [
      {
        jobId: 'job-fail-01',
        rel: '2026-12-29/fail-01.png',
        nodeId: 'wd-main',
        sourceKind: 'staging',
        batchId: 'batch-2026-01',
        status: 'failed',
        attempts: 3,
        maxAttempts: 3,
        lastError: 'upload failed https://user:secret@dav.example.com/path',
        updatedAt: 1798521495,
      },
      {
        jobId: '',
        rel: '2026-12-29/no-jobid.png',
        nodeId: 'wd-main',
        sourceKind: 'history',
        batchId: 'batch-2026-01',
        status: 'failed',
        attempts: 2,
        maxAttempts: 3,
        lastError: 'temporary timeout',
        updatedAt: 1798521490,
      },
      {
        jobId: 'job-disabled-02',
        rel: '2026-12-29/disabled-node.png',
        nodeId: 'wd-off',
        sourceKind: 'local',
        batchId: '',
        status: 'paused_node_disabled',
        attempts: 1,
        maxAttempts: 3,
        lastError: 'node wd-off is disabled',
        updatedAt: 1798521480,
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
    getImageStorageSummary: vi.fn(async () => DEFAULT_SUMMARY),
    getImageStorageNodes: vi.fn(async () => DEFAULT_NODES),
    getStorageSyncStatus: vi.fn(async () => makeSyncStatus()),
    startStorageSyncHistory: vi.fn(
      async (): Promise<StorageSyncHistoryResult> => ({
        ok: true,
        batchId: 'batch-hist-99',
        nodeId: 'wd-main',
        scanned: 50,
        enqueued: 12,
        skippedAlreadySynced: 20,
        skippedAlreadyQueued: 5,
        skippedNoLocal: 4,
        skippedUnowned: 3,
        skippedExpired: 4,
        skippedOtherNode: 2,
      }),
    ),
    retryStorageSync: vi.fn(async () => ({ ok: true as const, retried: 2 })),
    reconcileImageStorage: vi.fn(
      async (): Promise<StorageReconcileResult> => ({
        ok: true,
        available: 118,
        missing: 2,
        stagingAvailable: null,
        stagingMissing: null,
        remoteScanned: null,
        remoteVerified: null,
        remoteMissing: null,
        remoteMismatch: null,
        remoteSkippedDisabled: null,
        remoteErrors: null,
      }),
    ),
    runImageRetention: vi.fn(
      async (): Promise<StorageRetentionRunResult> => ({
        ok: true,
        runAt: '2026-12-30T10:00:00Z',
        local: {
          scanned: 120,
          removed: 10,
          protectedUnsynced: 3,
          skippedNoTimestamp: 1,
          errors: 0,
          freedBytes: 10_485_760,
        },
        remote: {
          enabled: true,
          scanned: 80,
          candidates: 5,
          removed: 4,
          skippedDisabled: 1,
          skippedNoVerifiedAt: 0,
          protectedUnowned: 1,
          protectedInFlight: 2,
          protectedMismatch: 0,
          errors: 0,
          freedBytes: 4_194_304,
        },
        thumbnails: {
          scanned: 100,
          removed: 8,
          errors: 0,
          freedBytes: 524_288,
        },
      }),
    ),
    ...overrides,
  }
}

function renderStorageModal(options?: {
  open?: boolean
  dataSource?: ConsoleDataSource
  storageSummary?: ImageStorageSummary | null
  onOpenChange?: (open: boolean) => void
  onStorageSummaryUpdated?: (summary: ImageStorageSummary | null) => void
  onSyncStatusUpdated?: (status: StorageSyncStatusSnapshot | null) => void
  onGalleryChanged?: () => void
}) {
  const { auth, setSession } = createTestAuth()
  const dataSource = options?.dataSource ?? createMockDataSource()
  const onOpenChange = options?.onOpenChange ?? vi.fn()
  const onStorageSummaryUpdated = options?.onStorageSummaryUpdated ?? vi.fn()
  const onSyncStatusUpdated = options?.onSyncStatusUpdated ?? vi.fn()
  const onGalleryChanged = options?.onGalleryChanged ?? vi.fn()

  const view = render(
    <ConsoleServicesProvider value={{ auth, dataSource }}>
      <TooltipProvider>
        <Toaster />
        <GalleryStorageModal
          open={options?.open ?? true}
          onOpenChange={onOpenChange}
          storageSummary={
            options?.storageSummary !== undefined
              ? options.storageSummary
              : DEFAULT_SUMMARY
          }
          filteredTotal={24}
          filteredTotalSize={12_582_912}
          onStorageSummaryUpdated={onStorageSummaryUpdated}
          onSyncStatusUpdated={onSyncStatusUpdated}
          onGalleryChanged={onGalleryChanged}
        />
      </TooltipProvider>
    </ConsoleServicesProvider>,
  )

  return {
    ...view,
    auth,
    setSession,
    dataSource,
    onOpenChange,
    onStorageSummaryUpdated,
    onSyncStatusUpdated,
    onGalleryChanged,
  }
}

describe('GalleryStorageModal', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('打开时并行独立读取同步状态（省略 batchId）、节点切片与磁盘摘要，且零原生 select', async () => {
    const { dataSource } = renderStorageModal()

    await waitFor(() => {
      expect(dataSource.getStorageSyncStatus).toHaveBeenCalledTimes(1)
      expect(dataSource.getImageStorageNodes).toHaveBeenCalledTimes(1)
      expect(dataSource.getImageStorageSummary).toHaveBeenCalledTimes(1)
    })

    // 首次打开省略 batchId 恢复最近活跃批次
    expect(dataSource.getStorageSyncStatus).toHaveBeenCalledWith(
      undefined,
      expect.any(AbortSignal),
    )

    // 独立展示本地磁盘计数、SQL 全目录计数与当前筛选数
    expect(await screen.findByText('120 张')).toBeInTheDocument()
    expect(screen.getByText('185 条')).toBeInTheDocument()
    expect(screen.getByText(/24 张/)).toBeInTheDocument()

    // 脱敏错误：隐藏明文 URL 凭据
    expect(screen.queryByText(/user:secret/)).not.toBeInTheDocument()
    expect(screen.getByText(/\[已脱敏远端地址\]/)).toBeInTheDocument()

    // 零原生 <select> 与零原生 <input type="date">
    expect(document.querySelectorAll('select')).toHaveLength(0)
    expect(document.querySelectorAll('input[type="date"]')).toHaveLength(0)

    // DawmUI aesthetics #2：数值型磁盘与同步计数不使用 font-mono-tech，仅技术标识保留 font-mono-tech
    expect(screen.getByText('100.00 GB')).not.toHaveClass('font-mono-tech')
    expect(screen.getByText('40.0%')).not.toHaveClass('font-mono-tech')
    expect(screen.getByText('18')).not.toHaveClass('font-mono-tech')
    expect(screen.getByText('batch-2026-01')).toHaveClass('font-mono-tech')
    expect(screen.getByText('2026-12-29/fail-01.png')).toHaveClass(
      'font-mono-tech',
    )
  })

  it('节点读取失败时清空旧节点并仅禁用历史补传，不拖垮磁盘与同步状态；默认节点停用时自动预选首个启用节点', async () => {
    // 1. 先测试默认节点已停用 -> 自动预选首个 enabled 节点
    const dsFallback = createMockDataSource({
      getImageStorageNodes: vi.fn(async () => ({
        defaultNodeId: 'wd-off',
        nodes: [
          { id: 'wd-off', name: '停用主节点', enabled: false },
          { id: 'wd-alt', name: '可用节点 Alpha', enabled: true },
        ],
        generation: 1,
      })),
    })
    const view1 = renderStorageModal({ dataSource: dsFallback })

    expect(
      await screen.findByText(/默认写入节点未配置或已停用，已自动预选启用节点/),
    ).toBeInTheDocument()
    expect(screen.getAllByText(/可用节点 Alpha/).length).toBeGreaterThan(0)
    expect(
      screen.getByRole('button', { name: '同步历史图片' }),
    ).toBeEnabled()
    view1.unmount()

    // 2. 节点读取失败 -> 仅禁用历史补传，磁盘与同步状态仍正常展示
    const dsNodeErr = createMockDataSource({
      getImageStorageNodes: vi.fn(async () => {
        throw new ConsoleServiceError({
          kind: 'server_error',
          status: 500,
          message: 'settings slice read error',
        })
      }),
    })
    renderStorageModal({ dataSource: dsNodeErr })

    expect(
      await screen.findByText(/已清空旧节点列表并仅禁用历史补传提交/),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '同步历史图片' }),
    ).toBeDisabled()
    // 磁盘与核验等其余功能仍正常可用
    expect(screen.getByText('120 张')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '核验本地副本' })).toBeEnabled()
  })

  it('无任何启用节点时禁用历史补传并提示前往系统设置启用', async () => {
    const dsNoEnabled = createMockDataSource({
      getImageStorageNodes: vi.fn(async () => ({
        defaultNodeId: '',
        nodes: [{ id: 'wd-off', name: '停用节点', enabled: false }],
        generation: 1,
      })),
    })
    renderStorageModal({ dataSource: dsNoEnabled })

    expect(
      await screen.findByText(/当前暂无已启用的 WebDAV 节点/),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '同步历史图片' }),
    ).toBeDisabled()
  })

  it('单飞 setTimeout(3000) 轮询：进行中每 3 秒请求一次，收尾自动刷新图库与磁盘摘要；关闭/暂停/错误/503 立即停表', async () => {
    vi.useFakeTimers()
    const secondPoll = createDeferred<StorageSyncStatusSnapshot>()
    const getStorageSyncStatus = vi
      .fn()
      .mockResolvedValueOnce(
        makeSyncStatus({ pending: 2, running: 1, batchPending: 2 }),
      )
      .mockImplementationOnce(() => secondPoll.promise)

    const dataSource = createMockDataSource({ getStorageSyncStatus })
    const onGalleryChanged = vi.fn()
    renderStorageModal({ dataSource, onGalleryChanged })

    // 完成初始微任务
    await act(async () => {
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(getStorageSyncStatus).toHaveBeenCalledTimes(1)

    // 推进 3000ms -> 触发第二次单飞轮询
    await act(async () => {
      vi.advanceTimersByTime(3000)
      await Promise.resolve()
    })
    expect(getStorageSyncStatus).toHaveBeenCalledTimes(2)

    // 第二次尚未返回，即便推进 9000ms 也绝不并发发起第三次（严格单飞）
    await act(async () => {
      vi.advanceTimersByTime(9000)
      await Promise.resolve()
    })
    expect(getStorageSyncStatus).toHaveBeenCalledTimes(2)

    // 第二次返回任务收尾（全 0）-> 停表并触发 onGalleryChanged 与刷新磁盘摘要
    const summaryBefore = (
      dataSource.getImageStorageSummary as ReturnType<typeof vi.fn>
    ).mock.calls.length
    await act(async () => {
      secondPoll.resolve(
        makeSyncStatus({
          pending: 0,
          running: 0,
          cleanupStaging: 0,
          batchPending: 0,
        }),
      )
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(onGalleryChanged).toHaveBeenCalledTimes(1)
    expect(
      (dataSource.getImageStorageSummary as ReturnType<typeof vi.fn>).mock.calls
        .length,
    ).toBeGreaterThan(summaryBefore)

    // 继续推进时间不再轮询
    await act(async () => {
      vi.advanceTimersByTime(10000)
      await Promise.resolve()
    })
    expect(getStorageSyncStatus).toHaveBeenCalledTimes(2)
  })

  it('严格区分 503 全局维护态（禁写停轮询）与队列暂停态（paused）', async () => {
    vi.useFakeTimers()

    // 场景 A：队列暂停 paused=true（即使 pending>0 也不轮询）
    const pausedGetStatus = vi.fn(async () =>
      makeSyncStatus({ paused: true, pending: 4, running: 0 }),
    )
    const viewPaused = renderStorageModal({
      dataSource: createMockDataSource({
        getStorageSyncStatus: pausedGetStatus,
      }),
    })
    await act(async () => {
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(screen.getByText(/同步队列已暂停（paused）/)).toBeInTheDocument()
    await act(async () => {
      vi.advanceTimersByTime(6000)
      await Promise.resolve()
    })
    expect(pausedGetStatus).toHaveBeenCalledTimes(1)
    viewPaused.unmount()

    // 场景 B：503 maintenance_mode -> 展示全局维护横幅、停轮询并禁用全部写操作
    const maintGetStatus = vi.fn(async () => {
      throw new ConsoleServiceError({
        kind: 'maintenance',
        status: 503,
        code: 'maintenance_mode',
        message: 'maintenance mode active',
      })
    })
    renderStorageModal({
      dataSource: createMockDataSource({
        getStorageSyncStatus: maintGetStatus,
      }),
    })
    await act(async () => {
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(
      screen.getByText(/全局维护模式（503 maintenance_mode）/),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '同步历史图片' }),
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: '执行保留期清理' }),
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: '核验本地副本' }),
    ).toBeDisabled()
  })

  it('历史补传须二次确认目标节点，展示 6 类跳过统计并明示“已入队，非已完成同步”', async () => {
    const { dataSource } = renderStorageModal()
    await screen.findByText('120 张')
    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: '同步历史图片' }),
      ).not.toBeDisabled()
    })

    fireEvent.click(screen.getByRole('button', { name: '同步历史图片' }))
    const confirmDialog = await screen.findByRole('dialog', {
      name: '确认发起历史图片补传',
    })
    expect(within(confirmDialog).getByText(/主 WebDAV 节点/)).toBeInTheDocument()

    // 取消零请求
    fireEvent.click(within(confirmDialog).getByRole('button', { name: '取消' }))
    expect(dataSource.startStorageSyncHistory).not.toHaveBeenCalled()

    // 再次点击并确认提交
    fireEvent.click(screen.getByRole('button', { name: '同步历史图片' }))
    const confirmDialog2 = await screen.findByRole('dialog', {
      name: '确认发起历史图片补传',
    })
    fireEvent.click(
      within(confirmDialog2).getByRole('button', { name: '确认加入补传队列' }),
    )

    await waitFor(() => {
      expect(dataSource.startStorageSyncHistory).toHaveBeenCalledWith(
        { nodeId: 'wd-main' },
        expect.any(AbortSignal),
      )
    })

    expect(
      (await screen.findAllByText(/已入队（非已完成同步）/)).length,
    ).toBeGreaterThanOrEqual(1)
    expect(screen.getByText(/已同步跳过：/)).toBeInTheDocument()
    expect(screen.getByText(/已排队跳过：/)).toBeInTheDocument()
    expect(screen.getByText(/无本地跳过：/)).toBeInTheDocument()
    expect(screen.getByText(/无归属跳过：/)).toBeInTheDocument()
    expect(screen.getByText(/已过期跳过：/)).toBeInTheDocument()
    expect(screen.getByText(/其他节点跳过：/)).toBeInTheDocument()
  })

  it('补传重试三种不相交意图：缺 jobId 禁单作业重试；全量重试须二次确认；retried=0 警示不报成功', async () => {
    const retryStorageSync = vi
      .fn()
      .mockResolvedValueOnce({ ok: true as const, retried: 0 })
      .mockResolvedValueOnce({ ok: true as const, retried: 3 })
    const dataSource = createMockDataSource({ retryStorageSync })
    renderStorageModal({ dataSource })

    await screen.findByText('2026-12-29/fail-01.png')

    // 缺 jobId 的失败记录按钮直接禁用，绝不降级全量
    const missingJobBtn = screen.getByRole('button', { name: '缺作业 ID' })
    expect(missingJobBtn).toBeDisabled()

    // 节点停用记录独立分区且按钮禁用
    expect(
      screen.getByRole('button', { name: '需先启用节点' }),
    ).toBeDisabled()

    // 有 jobId 的单作业重试 -> mode: 'jobs'；retried=0 显示警示不报成功
    fireEvent.click(screen.getByRole('button', { name: '重试此作业' }))
    await waitFor(() => {
      expect(retryStorageSync).toHaveBeenCalledWith(
        { mode: 'jobs', jobIds: ['job-fail-01'] },
        expect.any(AbortSignal),
      )
    })
    expect(
      await screen.findByText(/未重新入队任务（retried = 0）/),
    ).toBeInTheDocument()

    // 全量重试须经独立 ConfirmActionDialog；取消零请求，确认才传 mode: 'all', confirmAll: true
    fireEvent.click(screen.getByRole('button', { name: /重试全部失败任务/ }))
    const confirmAll = await screen.findByRole('dialog', {
      name: '确认重试全部失败补传任务',
    })
    fireEvent.click(within(confirmAll).getByRole('button', { name: '取消' }))
    expect(retryStorageSync).toHaveBeenCalledTimes(1)

    fireEvent.click(screen.getByRole('button', { name: /重试全部失败任务/ }))
    const confirmAll2 = await screen.findByRole('dialog', {
      name: '确认重试全部失败补传任务',
    })
    fireEvent.click(
      within(confirmAll2).getByRole('button', { name: '确认重试全部失败任务' }),
    )
    await waitFor(() => {
      expect(retryStorageSync).toHaveBeenLastCalledWith(
        { mode: 'all', confirmAll: true },
        expect.any(AbortSignal),
      )
    })
    expect(
      (await screen.findAllByText(/已重新入队 3 个任务（不改绑节点/)).length,
    ).toBeGreaterThanOrEqual(1)
  })

  it('副本核验默认 verifyRemote=false 且 null 字段明确标为“未执行/未返回”，勾选后才传 verifyRemote=true', async () => {
    const { dataSource } = renderStorageModal()
    await screen.findByText('120 张')

    // 默认未勾选远端核验
    fireEvent.click(screen.getByRole('button', { name: '核验本地副本' }))
    await waitFor(() => {
      expect(dataSource.reconcileImageStorage).toHaveBeenCalledWith(
        { verifyRemote: false },
        expect.any(AbortSignal),
      )
    })
    expect(
      (await screen.findAllByText('未执行/未返回')).length,
    ).toBeGreaterThanOrEqual(4)

    // 显式勾选远端核验后再触发
    fireEvent.click(
      screen.getByRole('checkbox', { name: /同时核验 WebDAV 远端副本/ }),
    )
    fireEvent.click(screen.getByRole('button', { name: '核验本地与远端副本' }))
    await waitFor(() => {
      expect(dataSource.reconcileImageStorage).toHaveBeenLastCalledWith(
        { verifyRemote: true },
        expect.any(AbortSignal),
      )
    })
  })

  it('实际保留清理必须经强提示确认：取消零请求，确认后展示本地/远端/缩略图三通道报告并刷新图库', async () => {
    const onGalleryChanged = vi.fn()
    const { dataSource } = renderStorageModal({ onGalleryChanged })
    await screen.findByText('120 张')

    fireEvent.click(screen.getByRole('button', { name: '执行保留期清理' }))
    const confirmDlg = await screen.findByRole('dialog', {
      name: '确认按已保存策略执行实际保留清理',
    })
    expect(
      within(confirmDlg).getByText(/实际删除到期文件（非预演模式）/),
    ).toBeInTheDocument()

    // 取消 -> 零请求
    fireEvent.click(within(confirmDlg).getByRole('button', { name: '取消' }))
    expect(dataSource.runImageRetention).not.toHaveBeenCalled()

    // 确认 -> 实际执行并分列三通道报告
    fireEvent.click(screen.getByRole('button', { name: '执行保留期清理' }))
    const confirmDlg2 = await screen.findByRole('dialog', {
      name: '确认按已保存策略执行实际保留清理',
    })
    fireEvent.click(
      within(confirmDlg2).getByRole('button', { name: '确认实际执行清理' }),
    )

    await waitFor(() => {
      expect(dataSource.runImageRetention).toHaveBeenCalledTimes(1)
    })
    expect(await screen.findByText('保留期实际清理报告')).toBeInTheDocument()
    expect(screen.getAllByText(/保护未同步/).length).toBeGreaterThanOrEqual(1)
    expect(screen.getByText('本地缩略图缓存')).toBeInTheDocument()
    expect(onGalleryChanged).toHaveBeenCalled()
  })

  it('未装配运维写接口时全部写操作按钮禁用且不显示历史演示只读提示', async () => {
    const readonlyDataSource = createMockDataSource({
      startStorageSyncHistory: undefined,
      retryStorageSync: undefined,
      reconcileImageStorage: undefined,
      runImageRetention: undefined,
    })
    renderStorageModal({ dataSource: readonlyDataSource })

    await waitFor(() => {
      expect(readonlyDataSource.getStorageSyncStatus).toHaveBeenCalledTimes(1)
    })
    expect(screen.queryByText('演示只读')).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '同步历史图片' }),
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: /重试全部失败任务/ }),
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: '重试此作业' }),
    ).toBeDisabled()
    expect(screen.getByRole('button', { name: '核验本地副本' })).toBeDisabled()
    expect(
      screen.getByRole('button', { name: '执行保留期清理' }),
    ).toBeDisabled()
  })

  it('关闭弹层立即停表并中止在途轮询；刷新节点失败立即清空旧节点并仅禁用历史补传', async () => {
    vi.useFakeTimers()
    const inFlightPoll = createDeferred<StorageSyncStatusSnapshot>()
    const signals: AbortSignal[] = []
    const getStorageSyncStatus = vi
      .fn()
      .mockResolvedValueOnce(
        makeSyncStatus({ pending: 3, running: 1, batchPending: 3 }),
      )
      .mockImplementationOnce((_opts, signal?: AbortSignal) => {
        if (signal) signals.push(signal)
        return inFlightPoll.promise
      })

    const getImageStorageNodes = vi
      .fn()
      .mockResolvedValueOnce(DEFAULT_NODES)
      .mockRejectedValueOnce(new Error('node slice reload failed'))

    const dataSource = createMockDataSource({
      getStorageSyncStatus,
      getImageStorageNodes,
    })
    const { auth, rerender } = renderStorageModal({ dataSource })

    await act(async () => {
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(
      screen.getByRole('button', { name: '同步历史图片' }),
    ).toBeEnabled()

    // 点击「刷新全部状态」且节点读取失败 -> 清空旧节点并仅禁用历史补传
    fireEvent.click(screen.getByRole('button', { name: '刷新全部状态' }))
    await act(async () => {
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(
      screen.getByRole('button', { name: '同步历史图片' }),
    ).toBeDisabled()
    expect(screen.getByRole('button', { name: '核验本地副本' })).toBeEnabled()

    // 关闭弹层 -> 立即中止在途轮询并停止后续定时器
    rerender(
      <ConsoleServicesProvider value={{ auth, dataSource }}>
        <TooltipProvider>
          <Toaster />
          <GalleryStorageModal
            open={false}
            onOpenChange={vi.fn()}
            storageSummary={DEFAULT_SUMMARY}
            filteredTotal={24}
            filteredTotalSize={12_582_912}
            onStorageSummaryUpdated={vi.fn()}
            onSyncStatusUpdated={vi.fn()}
            onGalleryChanged={vi.fn()}
          />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    expect(signals[0]?.aborted).toBe(true)
    const callsAfterClose = getStorageSyncStatus.mock.calls.length
    await act(async () => {
      vi.advanceTimersByTime(10_000)
      await Promise.resolve()
    })
    expect(getStorageSyncStatus).toHaveBeenCalledTimes(callsAfterClose)
  })

  it('【R2-W4】页面不可见时停止 3s 轮询并中止同步读，切回可见按需单飞恢复；后台收尾静默刷新不转手动按钮图标', async () => {
    vi.useFakeTimers()
    let visibilityState: DocumentVisibilityState = 'visible'
    Object.defineProperty(document, 'visibilityState', {
      configurable: true,
      get: () => visibilityState,
    })

    const inFlightHiddenRead = createDeferred<StorageSyncStatusSnapshot>()
    const finishSummaryDeferred = createDeferred<ImageStorageSummary>()
    const syncSignals: AbortSignal[] = []

    const getStorageSyncStatus = vi
      .fn()
      // 1. 首次打开 -> 有进行中任务，排期 3s 定时器
      .mockResolvedValueOnce(
        makeSyncStatus({ pending: 2, running: 1, batchPending: 2 }),
      )
      // 2. 3s 触发单飞读（期间切至 hidden 被 abort）
      .mockImplementationOnce((_opts, signal?: AbortSignal) => {
        if (signal) syncSignals.push(signal)
        return inFlightHiddenRead.promise
      })
      // 3. 切回 visible 按需恢复单飞读 -> 返回收尾（全 0）
      .mockResolvedValueOnce(
        makeSyncStatus({
          pending: 0,
          running: 0,
          cleanupStaging: 0,
          batchPending: 0,
        }),
      )

    const getImageStorageSummary = vi
      .fn()
      .mockResolvedValueOnce(DEFAULT_SUMMARY)
      .mockImplementationOnce(() => finishSummaryDeferred.promise)

    const dataSource = createMockDataSource({
      getStorageSyncStatus,
      getImageStorageSummary,
    })

    try {
      renderStorageModal({ dataSource })

      await act(async () => {
        await Promise.resolve()
        await Promise.resolve()
      })
      expect(getStorageSyncStatus).toHaveBeenCalledTimes(1)

      // 首次自动加载完成后，「刷新全部状态」按钮绝不旋转
      const refreshAllBtn = screen.getByRole('button', { name: '刷新全部状态' })
      expect(refreshAllBtn.querySelector('.animate-spin')).toBeNull()

      // 推进 3000ms -> 发起第 2 次后台同步读
      await act(async () => {
        vi.advanceTimersByTime(3000)
        await Promise.resolve()
      })
      expect(getStorageSyncStatus).toHaveBeenCalledTimes(2)
      expect(syncSignals[0]?.aborted).toBe(false)

      // 切至 hidden -> 立即中止在途同步读并停表，推进 10s 零新请求
      visibilityState = 'hidden'
      act(() => {
        document.dispatchEvent(new Event('visibilitychange'))
      })
      expect(syncSignals[0]?.aborted).toBe(true)

      await act(async () => {
        vi.advanceTimersByTime(10_000)
        await Promise.resolve()
      })
      expect(getStorageSyncStatus).toHaveBeenCalledTimes(2)

      // 切回 visible -> 按需恢复单飞读，返回收尾并静默刷新磁盘摘要（不转手动按钮图标）
      visibilityState = 'visible'
      await act(async () => {
        document.dispatchEvent(new Event('visibilitychange'))
        await Promise.resolve()
        await Promise.resolve()
      })
      expect(getStorageSyncStatus).toHaveBeenCalledTimes(3)
      expect(getImageStorageSummary).toHaveBeenCalledTimes(2)
      expect(refreshAllBtn).toHaveAttribute('aria-busy', 'false')
      expect(refreshAllBtn.querySelector('.animate-spin')).toBeNull()

      await act(async () => {
        finishSummaryDeferred.resolve(DEFAULT_SUMMARY)
        await Promise.resolve()
      })
    } finally {
      Object.defineProperty(document, 'visibilityState', {
        configurable: true,
        get: () => 'visible',
      })
    }
  })

  it('【R2-W6/R2-W10】二次确认框始终挂载支持 Esc 关闭且保外层不关并回焦；队列刷新失败锁定重试直至恢复', async () => {
    const getStorageSyncStatus = vi
      .fn()
      .mockResolvedValueOnce(makeSyncStatus())
      .mockRejectedValueOnce(new Error('sync queue unavailable'))
      .mockResolvedValueOnce(makeSyncStatus())

    const dataSource = createMockDataSource({ getStorageSyncStatus })
    const onOpenChange = vi.fn()
    renderStorageModal({ dataSource, onOpenChange })

    await screen.findByText('2026-12-29/fail-01.png')

    // 1. 打开保留清理二次确认后按 Esc：仅关闭确认框、外层弹层保持打开、焦点回到原触发按钮
    const retentionTrigger = screen.getByRole('button', {
      name: '执行保留期清理',
    })
    retentionTrigger.focus()
    fireEvent.click(retentionTrigger)
    const confirmDlg = await screen.findByRole('dialog', {
      name: '确认按已保存策略执行实际保留清理',
    })
    fireEvent.keyDown(confirmDlg, { key: 'Escape' })

    await waitFor(() => {
      expect(
        screen.queryByRole('dialog', {
          name: '确认按已保存策略执行实际保留清理',
        }),
      ).not.toBeInTheDocument()
    })
    expect(onOpenChange).not.toHaveBeenCalledWith(false)
    expect(document.activeElement).toBe(retentionTrigger)

    // 2. 刷新队列失败 -> 锁定「重试全部失败任务」与「重试此作业」
    fireEvent.click(screen.getByRole('button', { name: '刷新队列' }))
    expect(
      await screen.findByText(/已锁定依赖旧队列快照的重试操作/),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: /重试全部失败任务/ }),
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: '重试此作业' }),
    ).toBeDisabled()

    // 3. 再次刷新队列恢复 -> 解锁重试按钮
    fireEvent.click(screen.getByRole('button', { name: '刷新队列' }))
    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: /重试全部失败任务/ }),
      ).toBeEnabled()
      expect(
        screen.getByRole('button', { name: '重试此作业' }),
      ).toBeEnabled()
    })
  })
})

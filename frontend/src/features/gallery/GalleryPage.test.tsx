import * as React from 'react'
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
  type FetchPrivateMediaOptions,
  type GalleryImageItem,
  type GalleryImagesResponse,
  type ImageStorageSummary,
  type ImageTaskDetailResponse,
  type PrivateMediaBlobResult,
  type StorageSyncStatusSnapshot,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import {
  clearAllConsoleHandoffsAndReturnState,
  clearConsoleHandoff,
  consumeConsoleHandoff,
  consumeConsoleReturnSnapshot,
  hasPendingReturnSnapshot,
  saveConsoleReturnSnapshot,
} from '@/lib/consoleHandoff'
import { clearOpsHandoff, setOpsHandoff } from '@/lib/opsHandoff'
import {
  readGalleryPageSizePreference,
  writeGalleryPageSizePreference,
} from '@/lib/preferences'
import type { GalleryUrlSearch } from '@/lib/routes'
import { TooltipProvider } from '@/components/ui/tooltip'
import { resolveSafeThumbnailMediaUrl } from './galleryHelpers'
import { GalleryPage } from './GalleryPage'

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

function makeGalleryItem(
  overrides: Partial<GalleryImageItem> & { rel: string; name: string },
): GalleryImageItem {
  const { rel, name, ...rest } = overrides
  return {
    rel,
    path: rel,
    name,
    filename: name,
    type: 'image',
    storage: 'local+webdav',
    createdAt: '2026-12-29T12:00:00+08:00',
    date: '2026-12-29',
    mtime: 1798516800,
    size: 204800,
    width: 1024,
    height: 1024,
    sha256: 'abc123',
    url: `/images/${rel}`,
    thumbnailUrl: `/image-thumbnails/${rel}`,
    tags: ['海报'],
    channelId: 'chatgpt',
    model: 'gpt-image-2.6',
    operation: 'generate',
    taskId: 'task-001',
    callId: 'call-001',
    traceId: 'trace-001',
    local: true,
    webdav: true,
    stagingAvailable: false,
    expired: false,
    localExpired: false,
    remoteExpired: false,
    expiresInSeconds: 86400,
    remoteExpiresInSeconds: null,
    firstVerifiedAt: '2026-12-29T12:01:00+08:00',
    webdavNodeId: 'wd-main',
    webdavNodeDisabled: false,
    replicaStatus: 'synced',
    lastSyncError: '',
    ...rest,
  }
}

const SAMPLE_ITEMS: GalleryImageItem[] = [
  makeGalleryItem({
    rel: '2026-12-29/photo.webp',
    name: 'photo.webp',
    tags: ['海报', '风景'],
    channelId: 'chatgpt',
    replicaStatus: 'synced',
  }),
  makeGalleryItem({
    rel: '2026-12-29/remote-only.png',
    name: 'remote-only.png',
    tags: ['远端'],
    channelId: 'vivify',
    model: 'vivify-wan-2.7-image',
    local: false,
    localExpired: true,
    webdav: true,
    remoteExpired: false,
    replicaStatus: 'synced',
  }),
  makeGalleryItem({
    rel: '2026-12-29/sync-failed.png',
    name: 'sync-failed.png',
    tags: [],
    channelId: 'igly',
    model: 'igly-flux-pro',
    local: true,
    webdav: false,
    replicaStatus: 'sync_failed',
    lastSyncError: 'upload failed https://admin:pw@dav.example.com/img',
  }),
  makeGalleryItem({
    rel: '2026-12-29/node-disabled.png',
    name: 'node-disabled.png',
    tags: [],
    local: false,
    webdav: true,
    webdavNodeDisabled: true,
    replicaStatus: 'available',
  }),
]

function makeGalleryResponse(
  items: GalleryImageItem[] = SAMPLE_ITEMS,
  overrides?: Partial<GalleryImagesResponse>,
): GalleryImagesResponse {
  return {
    items,
    groups: [],
    total: items.length,
    totalSize: items.reduce((acc, it) => acc + it.size, 0),
    counts: { all: items.length, image: items.length, video: 0, music: 0 },
    mediaType: 'all',
    limit: 24,
    offset: 0,
    hasMore: false,
    page: 1,
    pageSize: 24,
    pageCount: 1,
    retentionDays: 14,
    ...overrides,
  }
}

const DEFAULT_STORAGE_SUMMARY: ImageStorageSummary = {
  diskTotalMb: 102400,
  diskUsedMb: 20480,
  diskFreeMb: 81920,
  imageCount: 95,
  imageSizeMb: 400,
  imageSizeBytes: 419_430_400,
  catalogCount: 142,
}

const DEFAULT_SYNC_STATUS: StorageSyncStatusSnapshot = {
  paused: false,
  total: 10,
  pending: 0,
  running: 0,
  cleanupStaging: 0,
  succeeded: 9,
  failed: 1,
  pausedNodeDisabled: 0,
  activeBatchId: '',
  batchTotal: 0,
  batchSucceeded: 0,
  batchFailed: 0,
  batchPending: 0,
  recentErrors: [],
}

function createMockMediaFetcher() {
  const revokes: Array<ReturnType<typeof vi.fn>> = []
  const fetcher = vi.fn(
    async (
      rawUrl: string,
      _options?: FetchPrivateMediaOptions,
    ): Promise<PrivateMediaBlobResult> => {
      const revoke = vi.fn()
      revokes.push(revoke)
      return {
        blob: new Blob(['fake-img'], { type: 'image/png' }),
        objectUrl: `blob:mock/${encodeURIComponent(rawUrl)}`,
        contentType: 'image/png',
        size: 8,
        revoke,
      }
    },
  )
  return { fetcher, revokes }
}

function createMockDataSource(
  overrides?: Partial<ConsoleDataSource>,
): {
  dataSource: ConsoleDataSource
  revokes: Array<ReturnType<typeof vi.fn>>
} {
  const { fetcher, revokes } = createMockMediaFetcher()
  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    listGalleryImages: vi.fn(async () => makeGalleryResponse()),
    listGalleryTags: vi.fn(async () => ({ tags: ['海报', '风景', '远端'] })),
    updateGalleryImageTags: vi.fn(async (input) => ({
      ok: true as const,
      tags: input.tags,
      generation: 1,
      currentGeneration: 1,
      previousGeneration: 0,
      idempotent: false,
      degraded: false,
    })),
    deleteGalleryGlobalTag: vi.fn(),
    getImageStorageSummary: vi.fn(async () => DEFAULT_STORAGE_SUMMARY),
    getImageStorageNodes: vi.fn(async () => ({
      defaultNodeId: 'wd-main',
      nodes: [{ id: 'wd-main', name: '主节点', enabled: true }],
      generation: 1,
    })),
    getStorageSyncStatus: vi.fn(async () => DEFAULT_SYNC_STATUS),
    retryStorageSync: vi.fn(async () => ({ ok: true as const, retried: 1 })),
    getImageTaskDetail: vi.fn(),
    fetchPrivateMediaBlob: fetcher,
    ...overrides,
  }
  return { dataSource, revokes }
}

function renderGalleryPage(options?: {
  urlSearch?: GalleryUrlSearch
  onUpdateUrlSearch?: (
    next: GalleryUrlSearch,
    opts?: { replace?: boolean },
  ) => void
  onOpenTaskInPending?: (taskId: string) => void
  onViewImageSource?: () => void
  onOpenStorage?: () => void
  onInspectStorageSync?: () => void
  dataSource?: ConsoleDataSource
  sessionEpoch?: number
}) {
  const { auth, setSession } = createTestAuth(options?.sessionEpoch ?? 1)
  const mock = createMockDataSource()
  const dataSource = options?.dataSource ?? mock.dataSource
  const onUpdateUrlSearch = options?.onUpdateUrlSearch ?? vi.fn()
  const onOpenTaskInPending = options?.onOpenTaskInPending
  const onViewImageSource = options?.onViewImageSource
  const onOpenStorage = options?.onOpenStorage ?? vi.fn()
  const onInspectStorageSync = options?.onInspectStorageSync ?? vi.fn()
  const initialSearch = options?.urlSearch ?? { page_size: 24 }

  const view = render(
    <ConsoleServicesProvider value={{ auth, dataSource }}>
      <TooltipProvider>
        <Toaster />
        <h1 id="console-page-heading" tabIndex={-1}>
          图库管理
        </h1>
        <GalleryPage
          urlSearch={initialSearch}
          onUpdateUrlSearch={onUpdateUrlSearch}
          onOpenTaskInPending={onOpenTaskInPending}
          onViewImageSource={onViewImageSource}
          onOpenStorage={onOpenStorage}
          onInspectStorageSync={onInspectStorageSync}
        />
      </TooltipProvider>
    </ConsoleServicesProvider>,
  )

  return {
    ...view,
    auth,
    setSession,
    dataSource,
    revokes: mock.revokes,
    onUpdateUrlSearch,
    onOpenStorage,
    onInspectStorageSync,
    rerenderWithSearch: (nextSearch: GalleryUrlSearch) =>
      view.rerender(
        <ConsoleServicesProvider value={{ auth, dataSource }}>
          <TooltipProvider>
            <Toaster />
            <h1 id="console-page-heading" tabIndex={-1}>
              图库管理
            </h1>
            <GalleryPage
              urlSearch={nextSearch}
              onUpdateUrlSearch={onUpdateUrlSearch}
              onOpenTaskInPending={onOpenTaskInPending}
              onViewImageSource={onViewImageSource}
              onOpenStorage={onOpenStorage}
              onInspectStorageSync={onInspectStorageSync}
            />
          </TooltipProvider>
        </ConsoleServicesProvider>,
      ),
  }
}

describe('GalleryPage', () => {
  beforeEach(() => {
    window.localStorage.clear()
    clearOpsHandoff()
    vi.restoreAllMocks()
  })

  afterEach(() => {
    clearOpsHandoff()
    vi.useRealTimers()
  })

  it('强制正整数 limit 查询、三类统计口径严格分列、副查询失败绝不清空主列表且缩略图不追加 .png', async () => {
    const { dataSource } = createMockDataSource({
      listGalleryTags: vi.fn(async () => {
        throw new Error('tags unavailable')
      }),
      getImageStorageSummary: vi.fn(async () => {
        throw new Error('disk stats unavailable')
      }),
      getStorageSyncStatus: vi.fn(async () => {
        throw new Error('sync summary unavailable')
      }),
    })

    renderGalleryPage({ dataSource })

    // 主图库正常渲染，绝不被副查询失败清空
    expect(await screen.findByText('photo.webp')).toBeInTheDocument()
    expect(screen.getByText('remote-only.png')).toBeInTheDocument()
    expect(screen.getByText('sync-failed.png')).toBeInTheDocument()

    // 显式正 limit=24，offset=0
    expect(dataSource.listGalleryImages).toHaveBeenCalledWith(
      expect.objectContaining({ limit: 24, offset: 0 }),
      expect.any(AbortSignal),
    )

    // 副查询各自独立降级提示
    expect(screen.getByText('磁盘摘要暂不可用')).toBeInTheDocument()
    expect(screen.getByText('同步摘要暂不可用')).toBeInTheDocument()
    expect(screen.getByText(/标签候选读取降级/)).toBeInTheDocument()

    // 副本语义：本地过期但远端可读绝不误报不可用；补传失败独立提示且脱敏
    expect(screen.getByText('仅远端')).toBeInTheDocument()
    expect(screen.getByText('补传失败')).toBeInTheDocument()
    expect(screen.getAllByText('节点已停用').length).toBeGreaterThanOrEqual(1)
    expect(screen.queryByText(/admin:pw/)).not.toBeInTheDocument()

    // 缩略图沿用原始 .webp 相对路径，绝不追加 .png
    await waitFor(() => {
      expect(dataSource.fetchPrivateMediaBlob).toHaveBeenCalledWith(
        '/image-thumbnails/2026-12-29/photo.webp',
        expect.objectContaining({
          kind: 'thumbnail',
          fallbackLogicalPath: '/image-thumbnails/2026-12-29/photo.webp',
        }),
      )
    })

    // 零原生 <select> 与零原生 <input type="date">
    expect(document.querySelectorAll('select')).toHaveLength(0)
    expect(document.querySelectorAll('input[type="date"]')).toHaveLength(0)
  })

  it('裸进读本地页长偏好，带参分享链不覆写偏好；搜索防抖 250ms 仅内存、前进后退复位内存筛选', async () => {
    vi.useFakeTimers()
    writeGalleryPageSizePreference(48)

    // 1. 裸进读偏好 48
    const onBareUpdate = vi.fn()
    const bareView = renderGalleryPage({
      urlSearch: {},
      onUpdateUrlSearch: onBareUpdate,
    })
    await act(async () => {
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(onBareUpdate).toHaveBeenCalledWith(
      { page_size: 48 },
      { replace: true },
    )
    bareView.unmount()

    // 2. 带参分享链 { channel: 'chatgpt' } -> 补默认 24，绝不改写本地偏好 48
    const onSharedUpdate = vi.fn()
    const sharedView = renderGalleryPage({
      urlSearch: { channel: 'chatgpt' },
      onUpdateUrlSearch: onSharedUpdate,
    })
    await act(async () => {
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(onSharedUpdate).toHaveBeenCalledWith(
      { channel: 'chatgpt', page_size: 24 },
      { replace: true },
    )
    expect(readGalleryPageSizePreference()).toBe(48)
    sharedView.unmount()

    // 3. 内存搜索 250ms 防抖与前进/后退复位
    const { dataSource } = createMockDataSource()
    const onUpdateUrlSearch = vi.fn()
    const view = renderGalleryPage({
      urlSearch: { page: 2, page_size: 24 },
      onUpdateUrlSearch,
      dataSource,
    })

    await act(async () => {
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(dataSource.listGalleryImages).toHaveBeenCalledTimes(1)

    const searchInput = screen.getByRole('textbox', { name: '搜索图库' })
    fireEvent.change(searchInput, { target: { value: 'cat' } })

    // 未满 250ms 不发搜索请求
    await act(async () => {
      vi.advanceTimersByTime(150)
      await Promise.resolve()
    })
    expect(dataSource.listGalleryImages).toHaveBeenCalledTimes(1)

    // 满 250ms 触发搜索并回第 1 页（且 search 不进 URL）
    await act(async () => {
      vi.advanceTimersByTime(150)
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(onUpdateUrlSearch).toHaveBeenCalledWith({ page_size: 24 }, undefined)
    expect(
      (dataSource.listGalleryImages as ReturnType<typeof vi.fn>).mock.calls.some(
        ([q]) => q.search === 'cat',
      ),
    ).toBe(true)

    // 模拟浏览器后退（外部改变 urlSearch）-> 复位内存搜索框
    await act(async () => {
      view.rerenderWithSearch({ channel: 'vivify', page_size: 24 })
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(screen.getByRole('textbox', { name: '搜索图库' })).toHaveValue('')
  })

  it('取消过期请求并丢弃乱序响应；单图补传重试发送 mode=rels', async () => {
    const req1 = createDeferred<GalleryImagesResponse>()
    const req2 = createDeferred<GalleryImagesResponse>()
    const signals: AbortSignal[] = []
    const listGalleryImages = vi
      .fn()
      .mockImplementationOnce((_q, signal?: AbortSignal) => {
        if (signal) signals.push(signal)
        return req1.promise
      })
      .mockImplementationOnce((_q, signal?: AbortSignal) => {
        if (signal) signals.push(signal)
        return req2.promise
      })

    const { dataSource } = createMockDataSource({ listGalleryImages })
    const view = renderGalleryPage({
      urlSearch: { page_size: 24 },
      dataSource,
    })

    await waitFor(() => {
      expect(listGalleryImages).toHaveBeenCalledTimes(1)
    })

    // 切换渠道 -> 取消旧请求并发起新请求
    view.rerenderWithSearch({ channel: 'igly', page_size: 24 })
    await waitFor(() => {
      expect(listGalleryImages).toHaveBeenCalledTimes(2)
    })
    expect(signals[0]?.aborted).toBe(true)

    // 先返回新请求，再迟到返回旧请求 -> 必须展示新请求内容并丢弃旧响应
    await act(async () => {
      req2.resolve(
        makeGalleryResponse([
          makeGalleryItem({
            rel: '2026-12-29/fresh-igly.png',
            name: 'fresh-igly.png',
            channelId: 'igly',
            replicaStatus: 'sync_failed',
            local: true,
            webdav: false,
          }),
        ]),
      )
      await Promise.resolve()
    })
    expect(await screen.findByText('fresh-igly.png')).toBeInTheDocument()

    await act(async () => {
      req1.resolve(
        makeGalleryResponse([
          makeGalleryItem({
            rel: '2026-12-29/stale-old.png',
            name: 'stale-old.png',
          }),
        ]),
      )
      await Promise.resolve()
    })
    expect(screen.getByText('fresh-igly.png')).toBeInTheDocument()
    expect(screen.queryByText('stale-old.png')).not.toBeInTheDocument()

    // 单图重试补传发送 mode: 'rels'
    fireEvent.click(screen.getByRole('button', { name: '重试补传' }))
    await waitFor(() => {
      expect(dataSource.retryStorageSync).toHaveBeenCalledWith(
        { mode: 'rels', rels: ['2026-12-29/fresh-igly.png'] },
        expect.any(AbortSignal),
      )
    })
  })

  it('跨页精确定位（gallery_task）：严格按 imageIndex=0 匹配（非数组下标）并自动打开受控灯箱，且仅消费一次', async () => {
    setOpsHandoff(
      { kind: 'gallery_task', taskId: 'task-sparse-01', imageIndex: 0 },
      { sessionEpoch: 1 },
    )

    const detail: ImageTaskDetailResponse = {
      item: {
        taskId: 'task-sparse-01',
        createdAt: 1798521490,
        updatedAt: 1798521495,
        operation: 'generate',
        channelId: 'chatgpt',
        lineId: 'codex',
        model: 'gpt-image-2.6',
        callerKind: 'api_key',
        callerLabel: '应用密钥',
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
          webdavAvailable: 2,
          pendingSync: 0,
          syncFailed: 0,
          expired: 0,
          unavailable: 0,
        },
        recoveryState: 'none',
        recoveryReasonCode: '',
        accountAlias: 'cg***@example.com',
        errorCode: '',
        errorHttpStatus: null,
      },
      // 故意乱序：数组下标 0 是 imageIndex=2，数组下标 1 才是 imageIndex=0！
      artifacts: [
        {
          imageIndex: 2,
          rel: '2026-12-29/wrong-index-2.png',
          url: '/images/2026-12-29/wrong-index-2.png',
          thumbnailUrl: '/image-thumbnails/2026-12-29/wrong-index-2.png',
          mimeType: 'image/png',
          size: 1000,
          width: 512,
          height: 512,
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
        {
          imageIndex: 0,
          rel: '2026-12-29/target-index-0.png',
          url: '/images/2026-12-29/target-index-0.png',
          thumbnailUrl: '/image-thumbnails/2026-12-29/target-index-0.png',
          mimeType: 'image/png',
          size: 2048,
          width: 1024,
          height: 1024,
          storageMode: 'local+webdav',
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
          webdavNodeId: 'wd-main',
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
        settledCount: 2,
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
      relatedLogs: { items: [], truncated: false },
      asOf: '2026-12-29T12:00:00Z',
    }

    const { dataSource } = createMockDataSource({
      getImageTaskDetail: vi.fn(async () => detail),
    })

    renderGalleryPage({ dataSource, sessionEpoch: 1 })

    // 聚焦区展示，并自动打开 imageIndex=0 的灯箱（绝不是 wrong-index-2.png）
    const focusSection = await screen.findByRole('region', {
      name: '已定位图片任务产物',
    })
    expect(within(focusSection).getByText('task-sparse-01')).toBeInTheDocument()

    const lightbox = await screen.findByRole('dialog')
    expect(within(lightbox).getByText('target-index-0.png')).toBeInTheDocument()
    expect(
      within(lightbox).queryByText('wrong-index-2.png'),
    ).not.toBeInTheDocument()
    // 未命中当前页完整图库对象 -> 只读展示，不开放标签编辑按钮
    expect(
      within(lightbox).queryByRole('button', { name: '编辑标签' }),
    ).not.toBeInTheDocument()
  })

  it('跨页精确定位反例：任务号错配或目标不可读/无合法 URL 时绝不换图冒充，且不自动打开灯箱', async () => {
    // 场景 A：目标 imageIndex=1 不可读，即使 imageIndex=0 可读也绝不替代
    setOpsHandoff(
      { kind: 'gallery_task', taskId: 'task-unreadable', imageIndex: 1 },
      { sessionEpoch: 1 },
    )
    const { dataSource: dsA } = createMockDataSource({
      getImageTaskDetail: vi.fn(async () => ({
        item: {
          taskId: 'task-unreadable',
          createdAt: 1798521490,
          updatedAt: 1798521495,
          operation: 'generate',
          channelId: 'chatgpt',
          lineId: 'web',
          model: 'gpt-image-2.6',
          callerKind: 'api_key',
          callerLabel: 'Key',
          status: 'succeeded',
          requestedCount: 2,
          succeededCount: 2,
          elapsedMs: 3000,
          generationState: 'succeeded',
          settlementState: 'settled',
          storageSummary: {
            total: 2,
            localAvailable: 1,
            stagingAvailable: 0,
            webdavAvailable: 0,
            pendingSync: 0,
            syncFailed: 0,
            expired: 1,
            unavailable: 1,
          },
          recoveryState: 'none',
          recoveryReasonCode: '',
          accountAlias: 'a***',
          errorCode: '',
          errorHttpStatus: null,
        },
        artifacts: [
          {
            imageIndex: 0,
            rel: '2026-12-29/other-readable.png',
            url: '/images/2026-12-29/other-readable.png',
            thumbnailUrl: '/image-thumbnails/2026-12-29/other-readable.png',
            mimeType: 'image/png',
            size: 1024,
            width: 512,
            height: 512,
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
          {
            imageIndex: 1,
            rel: '2026-12-29/expired-target.png',
            url: '/images/2026-12-29/expired-target.png',
            thumbnailUrl: '/image-thumbnails/2026-12-29/expired-target.png',
            mimeType: 'image/png',
            size: 1024,
            width: 512,
            height: 512,
            storageMode: 'local',
            replicaStatus: 'expired',
            readable: false,
            statusCode: 'expired',
            local: false,
            webdav: false,
            localAvailable: false,
            webdavAvailable: false,
            stagingAvailable: false,
            expired: true,
            localExpired: true,
            remoteExpired: false,
            remoteExpiresInSeconds: null,
            webdavNodeId: '',
            webdavNodeDisabled: false,
            lastSyncError: '',
          },
        ],
        settlement: {
          state: 'settled' as const,
          taskUsageRecorded: true,
          dedupUsageSettled: true,
          usageEntryPresent: true,
          usageEntryAggregatedOrPruned: false,
          settledCount: 2,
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
        relatedLogs: { items: [], truncated: false },
        asOf: '2026-12-29T12:00:00Z',
      })),
    })

    const viewA = renderGalleryPage({ dataSource: dsA, sessionEpoch: 1 })
    expect(
      await screen.findByText(/目标产物 #2 当前不可读.*未以其他图片替代/),
    ).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    viewA.unmount()

    // 场景 B：返回 taskId 错配 -> 丢弃并拒绝展示
    setOpsHandoff(
      { kind: 'gallery_task', taskId: 'task-expected' },
      { sessionEpoch: 1 },
    )
    const { dataSource: dsB } = createMockDataSource({
      getImageTaskDetail: vi.fn(async () => ({
        item: {
          taskId: 'task-MISMATCH',
          createdAt: 1798521490,
          updatedAt: 1798521495,
          operation: 'generate',
          channelId: 'chatgpt',
          lineId: 'web',
          model: 'gpt-image-2.6',
          callerKind: 'api_key',
          callerLabel: 'Key',
          status: 'succeeded',
          requestedCount: 1,
          succeededCount: 1,
          elapsedMs: 1000,
          generationState: 'succeeded',
          settlementState: 'settled',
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
          recoveryState: 'none',
          recoveryReasonCode: '',
          accountAlias: 'a***',
          errorCode: '',
          errorHttpStatus: null,
        },
        artifacts: [],
        settlement: {
          state: 'settled' as const,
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
        relatedLogs: { items: [], truncated: false },
        asOf: '2026-12-29T12:00:00Z',
      })),
    })

    renderGalleryPage({ dataSource: dsB, sessionEpoch: 1 })
    expect(
      await screen.findByText(/返回的任务号与目标定位任务不一致/),
    ).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('单图标签编辑：支持多分隔符去重保存、一键清空全部标签、无全局删标签入口，并妥善处理写成功但随访刷新失败与结果未知', async () => {
    const listGalleryTags = vi
      .fn()
      .mockResolvedValueOnce({ tags: ['海报', '风景'] })
      .mockResolvedValueOnce({ tags: ['海报', '风景', '新品'] })
      .mockRejectedValueOnce(new Error('followup tags reload failed'))

    const updateGalleryImageTags = vi
      .fn()
      .mockResolvedValueOnce({
        ok: true as const,
        tags: ['海报', '新品', '竖图'],
        generation: 1,
        currentGeneration: 1,
        previousGeneration: 0,
        idempotent: false,
        degraded: false,
      })
      .mockResolvedValueOnce({
        ok: true as const,
        tags: [],
        generation: 2,
        currentGeneration: 2,
        previousGeneration: 1,
        idempotent: false,
        degraded: false,
      })
      .mockRejectedValueOnce(
        new ConsoleServiceError({
          kind: 'network_unknown',
          code: 'request_timeout',
          message: '请求超时',
          outcomeUnknown: true,
        }),
      )

    const { dataSource } = createMockDataSource({
      listGalleryTags,
      updateGalleryImageTags,
    })

    renderGalleryPage({ dataSource })
    await screen.findByText('photo.webp')

    // 打开单图标签编辑弹窗
    fireEvent.click(screen.getByRole('button', { name: '编辑标签 photo.webp' }))
    const dialog = await screen.findByRole('dialog', { name: '编辑单图标签' })

    // 严禁存在全局删除标签按钮
    expect(
      within(dialog).queryByRole('button', { name: /全局删除/ }),
    ).not.toBeInTheDocument()

    // 混合逗号、空格、中文逗号、顿号输入 -> 自动去重保序且不伪造 expectedGeneration
    const input = within(dialog).getByLabelText('标签输入')
    fireEvent.change(input, {
      target: { value: '海报, 新品，海报、竖图 新品' },
    })
    fireEvent.click(within(dialog).getByRole('button', { name: '保存标签' }))

    await waitFor(() => {
      expect(updateGalleryImageTags).toHaveBeenNthCalledWith(
        1,
        {
          path: '2026-12-29/photo.webp',
          tags: ['海报', '新品', '竖图'],
        },
        expect.any(AbortSignal),
      )
    })
    expect(dataSource.deleteGalleryGlobalTag).not.toHaveBeenCalled()

    // 再次打开测试一键「清空全部标签」且随访 listGalleryTags 失败 -> 明确提示已保存但刷新失败，绝不引导重发
    await waitFor(() => {
      expect(
        screen.queryByRole('dialog', { name: '编辑单图标签' }),
      ).not.toBeInTheDocument()
    })
    fireEvent.click(screen.getByRole('button', { name: '编辑标签 photo.webp' }))
    const dialog2 = await screen.findByRole('dialog', { name: '编辑单图标签' })
    fireEvent.click(
      within(dialog2).getByRole('button', { name: '清空全部标签' }),
    )

    await waitFor(() => {
      expect(updateGalleryImageTags).toHaveBeenNthCalledWith(
        2,
        {
          path: '2026-12-29/photo.webp',
          tags: [],
        },
        expect.any(AbortSignal),
      )
    })
    expect(
      await within(dialog2).findByText(/已清空该图全部标签，但随访刷新失败/),
    ).toBeInTheDocument()
    // 随访刷新失败时必须禁用保存与清空，禁止重复提交
    expect(
      within(dialog2).getByRole('button', { name: '保存标签' }),
    ).toBeDisabled()
    expect(
      within(dialog2).getByRole('button', { name: '清空全部标签' }),
    ).toBeDisabled()
    expect(within(dialog2).getByLabelText('标签输入')).toBeDisabled()
    fireEvent.click(
      within(dialog2).getByRole('button', { name: '关闭并刷新核对' }),
    )

    // 再次打开测试 outcomeUnknown -> 锁定重复提交并提示先刷新核实
    fireEvent.click(screen.getByRole('button', { name: '编辑标签 photo.webp' }))
    const dialog3 = await screen.findByRole('dialog', { name: '编辑单图标签' })
    fireEvent.click(within(dialog3).getByRole('button', { name: '保存标签' }))
    expect(
      await within(dialog3).findByText(/标签写入结果未知，请勿直接重发/),
    ).toBeInTheDocument()
    expect(
      within(dialog3).getByRole('button', { name: '保存标签' }),
    ).toBeDisabled()
  })

  it('灯箱加载受控原图并在失败时绝不以缩略图冒充，关闭时销毁 Blob URL，支持方向键切图', async () => {
    const revokes: Array<ReturnType<typeof vi.fn>> = []
    const fetchPrivateMediaBlob = vi.fn(
      async (
        rawUrl: string,
        opts?: FetchPrivateMediaOptions,
      ): Promise<PrivateMediaBlobResult> => {
        if (opts?.kind === 'original' && rawUrl.includes('remote-only.png')) {
          throw new Error('503 remote error')
        }
        const revoke = vi.fn()
        revokes.push(revoke)
        return {
          blob: new Blob(['img'], { type: 'image/png' }),
          objectUrl: `blob:mock/${rawUrl}`,
          contentType: 'image/png',
          size: 3,
          revoke,
        }
      },
    )

    const { dataSource } = createMockDataSource({ fetchPrivateMediaBlob })
    renderGalleryPage({ dataSource })
    await screen.findByText('photo.webp')

    // 打开第一张图灯箱
    fireEvent.click(
      screen.getByRole('button', { name: '打开灯箱预览 photo.webp' }),
    )
    const lightbox = await screen.findByRole('dialog')
    expect(within(lightbox).getByText('photo.webp')).toBeInTheDocument()

    await waitFor(() => {
      expect(fetchPrivateMediaBlob).toHaveBeenCalledWith(
        '/images/2026-12-29/photo.webp',
        expect.objectContaining({ kind: 'original' }),
      )
    })

    // 按右方向键切到第二张（remote-only.png 原图请求失败 -> 显示原图失败，绝不以缩略图替代）
    fireEvent.keyDown(window, { key: 'ArrowRight' })
    expect(
      await within(lightbox).findByText('原图加载失败，未以缩略图替代原件'),
    ).toBeInTheDocument()

    // 关闭灯箱后销毁已分配的 Blob URL
    fireEvent.click(within(lightbox).getByRole('button', { name: '关闭弹窗' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(revokes.some((fn) => fn.mock.calls.length > 0)).toBe(true)
  })

  it('缺 rel 禁用补传重试与标签编辑；点选标签即时筛选且不进 URL；RefreshButton 仅手动点击旋转', async () => {
    const manualDeferred = createDeferred<GalleryImagesResponse>()
    const listGalleryImages = vi
      .fn()
      .mockResolvedValueOnce(
        makeGalleryResponse([
          makeGalleryItem({
            rel: '2026-12-29/tagged.png',
            name: 'tagged.png',
            tags: ['特写'],
          }),
          makeGalleryItem({
            rel: '',
            path: '',
            name: 'missing-rel.png',
            tags: [],
            local: true,
            webdav: false,
            replicaStatus: 'sync_failed',
          }),
        ]),
      )
      .mockResolvedValueOnce(makeGalleryResponse([]))
      .mockImplementationOnce(() => manualDeferred.promise)

    const { dataSource } = createMockDataSource({ listGalleryImages })
    const onUpdateUrlSearch = vi.fn()
    renderGalleryPage({
      urlSearch: { page: 2, page_size: 24 },
      onUpdateUrlSearch,
      dataSource,
    })

    expect(await screen.findByText('missing-rel.png')).toBeInTheDocument()

    // 缺 rel：重试补传与编辑标签均禁用
    expect(screen.getByRole('button', { name: '重试补传' })).toBeDisabled()
    expect(
      screen.getByRole('button', { name: '编辑标签 missing-rel.png' }),
    ).toBeDisabled()

    // RefreshIconButton 在非手动刷新时 data-state="idle" 且不标 aria-busy
    const refreshBtn = screen.getByRole('button', { name: '刷新图库' })
    expect(refreshBtn).toHaveAttribute('data-state', 'idle')
    expect(refreshBtn).not.toHaveAttribute('aria-busy', 'true')

    // 点击卡片标签即时筛选（不写入 URL，且回第 1 页）
    fireEvent.click(screen.getByRole('button', { name: '特写' }))
    await waitFor(() => {
      expect(listGalleryImages).toHaveBeenCalledWith(
        expect.objectContaining({ tag: '特写', limit: 24 }),
        expect.any(AbortSignal),
      )
    })
    expect(onUpdateUrlSearch).toHaveBeenCalledWith({ page_size: 24 }, undefined)
    expect(refreshBtn).toHaveAttribute('data-state', 'idle')
    // 筛选空态严格零按钮（清除筛选由工具栏 FunnelX 承担）
    expect(
      screen.queryByRole('button', { name: '清除筛选条件' }),
    ).not.toBeInTheDocument()
    expect(
      document.querySelector('[data-slot="empty-state"][data-variant="table"]'),
    ).not.toBeNull()

    // 手动点击 RefreshIconButton -> 仅在手动刷新期间 aria-busy="true"
    fireEvent.click(refreshBtn)
    await waitFor(() => {
      expect(refreshBtn).toHaveAttribute('aria-busy', 'true')
      expect(refreshBtn).toHaveAttribute('data-state', 'busy')
    })
    await act(async () => {
      manualDeferred.resolve(makeGalleryResponse([]))
      await Promise.resolve()
    })
    await waitFor(() => {
      expect(refreshBtn).not.toHaveAttribute('aria-busy', 'true')
      expect(refreshBtn).toHaveAttribute('data-state', 'idle')
    })
  })

  it('跨页定位遇到非法外站 URL 拒绝打开灯箱且不换图冒充；清除定位不影响普通图库列表', async () => {
    setOpsHandoff(
      { kind: 'gallery_task', taskId: 'task-evil-url', imageIndex: 0 },
      { sessionEpoch: 1 },
    )
    const { dataSource } = createMockDataSource({
      getImageTaskDetail: vi.fn(async () => ({
        item: {
          taskId: 'task-evil-url',
          createdAt: 1798521490,
          updatedAt: 1798521495,
          operation: 'generate',
          channelId: 'chatgpt',
          lineId: 'web',
          model: 'gpt-image-2.6',
          callerKind: 'api_key',
          callerLabel: 'Key',
          status: 'succeeded',
          requestedCount: 2,
          succeededCount: 2,
          elapsedMs: 1200,
          generationState: 'succeeded',
          settlementState: 'settled',
          storageSummary: {
            total: 2,
            localAvailable: 2,
            stagingAvailable: 0,
            webdavAvailable: 0,
            pendingSync: 0,
            syncFailed: 0,
            expired: 0,
            unavailable: 0,
          },
          recoveryState: 'none',
          recoveryReasonCode: '',
          accountAlias: 'a***',
          errorCode: '',
          errorHttpStatus: null,
        },
        artifacts: [
          {
            imageIndex: 0,
            rel: '2026-12-29/a.png',
            url: 'https://evil.example/steal.png',
            thumbnailUrl: 'https://evil.example/thumb.png',
            mimeType: 'image/png',
            size: 1024,
            width: 512,
            height: 512,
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
          {
            imageIndex: 1,
            rel: '2026-12-29/good.png',
            url: '/images/2026-12-29/good.png',
            thumbnailUrl: '/image-thumbnails/2026-12-29/good.png',
            mimeType: 'image/png',
            size: 1024,
            width: 512,
            height: 512,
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
          state: 'settled' as const,
          taskUsageRecorded: true,
          dedupUsageSettled: true,
          usageEntryPresent: true,
          usageEntryAggregatedOrPruned: false,
          settledCount: 2,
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
        relatedLogs: { items: [], truncated: false },
        asOf: '2026-12-29T12:00:00Z',
      })),
    })

    renderGalleryPage({ dataSource, sessionEpoch: 1 })
    expect(
      await screen.findByText(/缺少合法同源私有图片地址，已拒绝预览且未以其他图片替代/),
    ).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    // 清除定位后聚焦区移除，普通图库列表仍保留
    fireEvent.click(screen.getByRole('button', { name: '清除定位' }))
    expect(
      screen.queryByRole('region', { name: '已定位图片任务产物' }),
    ).not.toBeInTheDocument()
    expect(screen.getByText('photo.webp')).toBeInTheDocument()
  })

  it('单图标签编辑错误矩阵：准确区分 404、409、413 与 503 维护态', async () => {
    const updateGalleryImageTags = vi
      .fn()
      .mockRejectedValueOnce(
        new ConsoleServiceError({
          kind: 'unavailable',
          status: 404,
          code: 'not_found',
          message: '图片不存在',
        }),
      )
      .mockRejectedValueOnce(
        new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: '版本冲突',
        }),
      )
      .mockRejectedValueOnce(
        new ConsoleServiceError({
          kind: 'validation',
          status: 413,
          code: 'payload_too_large',
          message: '标签数量超限',
        }),
      )
      .mockRejectedValueOnce(
        new ConsoleServiceError({
          kind: 'maintenance',
          status: 503,
          code: 'maintenance_mode',
          message: '维护中',
        }),
      )

    const { dataSource } = createMockDataSource({ updateGalleryImageTags })
    renderGalleryPage({ dataSource })
    await screen.findByText('photo.webp')

    fireEvent.click(screen.getByRole('button', { name: '编辑标签 photo.webp' }))
    const dialog = await screen.findByRole('dialog', { name: '编辑单图标签' })
    const saveBtn = within(dialog).getByRole('button', { name: '保存标签' })

    fireEvent.click(saveBtn)
    expect(
      await within(dialog).findByText('图片记录不存在（404）'),
    ).toBeInTheDocument()

    fireEvent.click(saveBtn)
    expect(
      await within(dialog).findByText('标签写入冲突（409）'),
    ).toBeInTheDocument()

    fireEvent.click(saveBtn)
    expect(
      await within(dialog).findByText('标签内容超限（413）'),
    ).toBeInTheDocument()

    fireEvent.click(saveBtn)
    expect(
      await within(dialog).findByText('系统处于维护模式'),
    ).toBeInTheDocument()
    expect(saveBtn).toBeDisabled()
  })

  it('【R1-W2】resolveSafeThumbnailMediaUrl 遇非法/跨源/穿越/非图扩展名严格 fail-closed，且绝不回落至原图', () => {
    // 1. 跨源、协议相对、路径穿越、反斜杠、非图扩展名、混入 /images/ 均必须 fail-closed（即使 rel 与 originalUrl 合法）
    const evilCases = [
      'https://evil.example/thumb.png',
      'http://evil.example/thumb.png',
      '//evil.example/thumb.png',
      'javascript:alert(1)',
      '/image-thumbnails/../secret.png',
      '/image-thumbnails/2026-12-29\\photo.png',
      '/image-thumbnails/2026-12-29/evil.svg',
      '/image-thumbnails/2026-12-29/evil#1.svg',
      '/image-thumbnails/2026-12-29/noext',
      '/images/2026-12-29/photo.png',
    ]
    for (const badThumb of evilCases) {
      expect(
        resolveSafeThumbnailMediaUrl(
          badThumb,
          '/images/2026-12-29/photo.png',
          '2026-12-29/photo.png',
        ),
      ).toEqual({ src: '', fallbackLogicalPath: '' })
    }

    // 2. 缺省 thumbnailUrl 且缺 rel 时绝不回落到 originalUrl
    expect(
      resolveSafeThumbnailMediaUrl('', '/images/2026-12-29/photo.png', ''),
    ).toEqual({ src: '', fallbackLogicalPath: '' })

    // 3. 缺省 thumbnailUrl 但有合法 rel -> 构造 /image-thumbnails/<rel>
    expect(
      resolveSafeThumbnailMediaUrl(
        '',
        '/images/2026-12-29/photo.webp',
        '2026-12-29/photo.webp',
      ),
    ).toEqual({
      src: '/image-thumbnails/2026-12-29/photo.webp',
      fallbackLogicalPath: '/image-thumbnails/2026-12-29/photo.webp',
    })

    // 4. 无协议的 /image-thumbnails/ 含未编码 # 或 ? -> 按 rel 安全编码重建
    expect(
      resolveSafeThumbnailMediaUrl(
        '/image-thumbnails/2026-12-29/cat#1.png',
        '/images/2026-12-29/cat#1.png',
        '2026-12-29/cat#1.png',
      ),
    ).toEqual({
      src: '/image-thumbnails/2026-12-29/cat%231.png',
      fallbackLogicalPath: '/image-thumbnails/2026-12-29/cat%231.png',
    })
    expect(
      resolveSafeThumbnailMediaUrl(
        '/image-thumbnails/2026-12-29/cat?1.png',
        '/images/2026-12-29/cat?1.png',
        '2026-12-29/cat?1.png',
      ),
    ).toEqual({
      src: '/image-thumbnails/2026-12-29/cat%3F1.png',
      fallbackLogicalPath: '/image-thumbnails/2026-12-29/cat%3F1.png',
    })
  })

  it('【R2-W1】灯箱仅在 focused 且任务状态为 pending_verification 时开放待核验跳转入口', async () => {
    const onOpenTaskInPending = vi.fn()

    // 1. 普通图库卡片打开灯箱 -> 不显示待核验跳转按钮
    const view1 = renderGalleryPage({ onOpenTaskInPending })
    await screen.findByText('photo.webp')
    fireEvent.click(
      screen.getByRole('button', { name: '打开灯箱预览 photo.webp' }),
    )
    const galleryLightbox = await screen.findByRole('dialog')
    expect(
      within(galleryLightbox).queryByRole('button', {
        name: '在待核验工作区查看该任务',
      }),
    ).not.toBeInTheDocument()
    view1.unmount()

    const makeFocusedDetail = (status: string): ImageTaskDetailResponse => ({
      item: {
        taskId: `task-lb-${status}`,
        createdAt: 1798521490,
        updatedAt: 1798521495,
        operation: 'generate',
        channelId: 'chatgpt',
        lineId: 'codex',
        model: 'gpt-image-2.6',
        callerKind: 'api_key',
        callerLabel: 'Key',
        status,
        requestedCount: 1,
        succeededCount: 1,
        elapsedMs: 1200,
        generationState: status,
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
        accountAlias: 'a***',
        errorCode: '',
        errorHttpStatus: null,
      },
      artifacts: [
        {
          imageIndex: 0,
          rel: '2026-12-29/focused.png',
          url: '/images/2026-12-29/focused.png',
          thumbnailUrl: '/image-thumbnails/2026-12-29/focused.png',
          mimeType: 'image/png',
          size: 1024,
          width: 512,
          height: 512,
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
      relatedLogs: { items: [], truncated: false },
      asOf: '2026-12-29T12:00:00Z',
    })

    // 2. 聚焦任务状态为 succeeded -> 不显示待核验跳转按钮
    setOpsHandoff(
      { kind: 'gallery_task', taskId: 'task-lb-succeeded', imageIndex: 0 },
      { sessionEpoch: 1 },
    )
    const { dataSource: dsOk } = createMockDataSource({
      getImageTaskDetail: vi.fn(async () => makeFocusedDetail('succeeded')),
    })
    const view2 = renderGalleryPage({
      dataSource: dsOk,
      onOpenTaskInPending,
      sessionEpoch: 1,
    })
    const succeededLightbox = await screen.findByRole('dialog')
    expect(
      within(succeededLightbox).queryByRole('button', {
        name: '在待核验工作区查看该任务',
      }),
    ).not.toBeInTheDocument()
    view2.unmount()

    // 3. 聚焦任务状态为 pending_verification -> 开放跳转按钮并触发回调
    setOpsHandoff(
      {
        kind: 'gallery_task',
        taskId: 'task-lb-pending_verification',
        imageIndex: 0,
      },
      { sessionEpoch: 1 },
    )
    const { dataSource: dsPending } = createMockDataSource({
      getImageTaskDetail: vi.fn(async () =>
        makeFocusedDetail('pending_verification'),
      ),
    })
    renderGalleryPage({
      dataSource: dsPending,
      onOpenTaskInPending,
      sessionEpoch: 1,
    })
    const pendingLightbox = await screen.findByRole('dialog')
    const jumpBtn = within(pendingLightbox).getByRole('button', {
      name: '在待核验工作区查看该任务',
    })
    fireEvent.click(jumpBtn)
    expect(onOpenTaskInPending).toHaveBeenCalledWith(
      'task-lb-pending_verification',
    )
  })

  it('【R2-W3/W8/N2】并发单图补传按 rel 独立 AbortController 互不误杀；命中聚焦产物静默刷新不重开灯箱', async () => {
    const retryA = createDeferred<{ ok: true; retried: number }>()
    const retryB = createDeferred<{ ok: true; retried: number }>()
    const retrySignals: Record<string, AbortSignal | undefined> = {}

    const retryStorageSync = vi.fn((input, signal?: AbortSignal) => {
      if (input.mode === 'rels') {
        const rel = input.rels[0]!
        retrySignals[rel] = signal
        if (rel === '2026-12-29/fail-a.png') return retryA.promise
        if (rel === '2026-12-29/fail-b.png') return retryB.promise
      }
      return Promise.resolve({ ok: true as const, retried: 1 })
    })

    const focusedDetail: ImageTaskDetailResponse = {
      item: {
        taskId: 'task-focus-retry',
        createdAt: 1798521490,
        updatedAt: 1798521495,
        operation: 'generate',
        channelId: 'chatgpt',
        lineId: 'web',
        model: 'gpt-image-2.6',
        callerKind: 'api_key',
        callerLabel: 'Key',
        status: 'succeeded',
        requestedCount: 1,
        succeededCount: 1,
        elapsedMs: 1200,
        generationState: 'succeeded',
        settlementState: 'settled',
        storageSummary: {
          total: 1,
          localAvailable: 1,
          stagingAvailable: 0,
          webdavAvailable: 0,
          pendingSync: 0,
          syncFailed: 1,
          expired: 0,
          unavailable: 0,
        },
        recoveryState: 'none',
        recoveryReasonCode: '',
        accountAlias: 'a***',
        errorCode: '',
        errorHttpStatus: null,
      },
      artifacts: [
        {
          imageIndex: 0,
          rel: '2026-12-29/fail-a.png',
          url: '/images/2026-12-29/fail-a.png',
          thumbnailUrl: '/image-thumbnails/2026-12-29/fail-a.png',
          mimeType: 'image/png',
          size: 1024,
          width: 512,
          height: 512,
          storageMode: 'local+webdav',
          replicaStatus: 'sync_failed',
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
          webdavNodeId: 'wd-main',
          webdavNodeDisabled: false,
          lastSyncError: 'upload failed',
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
      relatedLogs: { items: [], truncated: false },
      asOf: '2026-12-29T12:00:00Z',
    }

    const silentDetailDeferred = createDeferred<ImageTaskDetailResponse>()
    const getImageTaskDetail = vi
      .fn()
      .mockResolvedValueOnce(focusedDetail)
      .mockImplementationOnce(() => silentDetailDeferred.promise)

    setOpsHandoff(
      { kind: 'gallery_task', taskId: 'task-focus-retry', imageIndex: 0 },
      { sessionEpoch: 1 },
    )

    const { dataSource } = createMockDataSource({
      listGalleryImages: vi.fn(async () =>
        makeGalleryResponse([
          makeGalleryItem({
            rel: '2026-12-29/fail-a.png',
            name: 'fail-a.png',
            local: true,
            webdav: false,
            replicaStatus: 'sync_failed',
          }),
          makeGalleryItem({
            rel: '2026-12-29/fail-b.png',
            name: 'fail-b.png',
            local: true,
            webdav: false,
            replicaStatus: 'sync_failed',
          }),
        ]),
      ),
      retryStorageSync,
      getImageTaskDetail,
    })

    renderGalleryPage({ dataSource, sessionEpoch: 1 })
    // 关闭自动打开的聚焦灯箱，验证后续静默刷新绝不强行重开灯箱
    const initialLightbox = await screen.findByRole('dialog')
    fireEvent.click(
      within(initialLightbox).getByRole('button', { name: '关闭弹窗' }),
    )
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    // 并发点击两个不同卡片的「重试补传」
    const gallerySection = screen.getByRole('region', { name: '图库图片列表' })
    const retryBtns = within(gallerySection).getAllByRole('button', {
      name: '重试补传',
    })
    fireEvent.click(retryBtns[0]!)
    fireEvent.click(retryBtns[1]!)

    await waitFor(() => {
      expect(retryStorageSync).toHaveBeenCalledTimes(2)
    })
    // 两条并发单图重试互不 abort
    expect(retrySignals['2026-12-29/fail-a.png']?.aborted).toBe(false)
    expect(retrySignals['2026-12-29/fail-b.png']?.aborted).toBe(false)

    // 先完成非聚焦产物 fail-b -> 不触发 getImageTaskDetail
    await act(async () => {
      retryB.resolve({ ok: true, retried: 1 })
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(getImageTaskDetail).toHaveBeenCalledTimes(1)

    // 再完成命中聚焦产物的 fail-a -> 触发静默刷新，旧聚焦详情仍在且不强行重开灯箱
    await act(async () => {
      retryA.resolve({ ok: true, retried: 1 })
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(getImageTaskDetail).toHaveBeenCalledTimes(2)
    const focusRegion = screen.getByRole('region', { name: '已定位图片任务产物' })
    expect(within(focusRegion).getByText('task-focus-retry')).toBeInTheDocument()

    await act(async () => {
      silentDetailDeferred.resolve({
        ...focusedDetail,
        artifacts: [
          { ...focusedDetail.artifacts[0]!, replicaStatus: 'pending_sync' },
        ],
      })
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('【R2-W6/N1/N3/N5】同范围刷新失败锁写、换页清标签编辑、子弹窗 Esc 防护、pagehide 清态与卸载中止下载', async () => {
    const downloadDeferred = createDeferred<PrivateMediaBlobResult>()
    let downloadSignal: AbortSignal | undefined

    const listGalleryImages = vi
      .fn()
      .mockResolvedValueOnce(makeGalleryResponse())
      .mockRejectedValueOnce(new Error('network blip on refresh'))
      .mockResolvedValue(makeGalleryResponse())

    const fetchPrivateMediaBlob = vi.fn(
      (rawUrl: string, opts?: FetchPrivateMediaOptions) => {
        if (opts?.kind === 'original') {
          downloadSignal = opts.signal
          return downloadDeferred.promise
        }
        return Promise.resolve({
          blob: new Blob(['thumb'], { type: 'image/png' }),
          objectUrl: `blob:mock/${rawUrl}`,
          contentType: 'image/png',
          size: 5,
          revoke: vi.fn(),
        })
      },
    )

    const { dataSource } = createMockDataSource({
      listGalleryImages,
      fetchPrivateMediaBlob,
    })

    const view = renderGalleryPage({
      urlSearch: { page: 1, page_size: 24 },
      dataSource,
    })
    await screen.findByText('photo.webp')

    // 1. 灯箱打开标签编辑子弹窗期间，Esc 仅关闭标签弹窗而不关闭底层灯箱
    fireEvent.click(
      screen.getByRole('button', { name: '打开灯箱预览 photo.webp' }),
    )
    const lightbox = await screen.findByRole('dialog')
    fireEvent.click(within(lightbox).getByRole('button', { name: '编辑标签' }))
    const tagDialog = await screen.findByRole('dialog', { name: '编辑单图标签' })
    fireEvent.keyDown(tagDialog, { key: 'Escape' })
    await waitFor(() => {
      expect(
        screen.queryByRole('dialog', { name: '编辑单图标签' }),
      ).not.toBeInTheDocument()
    })
    // 底层灯箱依然开启
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    fireEvent.click(
      within(screen.getByRole('dialog')).getByRole('button', {
        name: '关闭弹窗',
      }),
    )
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    // 2. 同范围刷新失败：保留旧页并锁定标签编辑与单图补传重试
    fireEvent.click(screen.getByRole('button', { name: '刷新图库' }))
    expect(
      await screen.findByText(/已锁定标签编辑与单图补传重试/),
    ).toBeInTheDocument()
    expect(screen.getByText('photo.webp')).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '编辑标签 photo.webp' }),
    ).toBeDisabled()
    expect(screen.getByRole('button', { name: '重试补传' })).toBeDisabled()

    // 点击「重试加载」恢复后解锁
    fireEvent.click(screen.getByRole('button', { name: '重试加载' }))
    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: '编辑标签 photo.webp' }),
      ).toBeEnabled()
    })

    // 3. 打开标签编辑后换页（scopeKey 变化）-> 自动清空并关闭旧 tagEditorItem
    fireEvent.click(screen.getByRole('button', { name: '编辑标签 photo.webp' }))
    expect(
      await screen.findByRole('dialog', { name: '编辑单图标签' }),
    ).toBeInTheDocument()
    view.rerenderWithSearch({ page: 2, page_size: 24 })
    await waitFor(() => {
      expect(
        screen.queryByRole('dialog', { name: '编辑单图标签' }),
      ).not.toBeInTheDocument()
    })

    // 4. pagehide 同步清空 galleryData 并关闭弹层
    await screen.findByText('photo.webp')
    fireEvent.click(
      screen.getByRole('button', { name: '打开灯箱预览 photo.webp' }),
    )
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(screen.queryByText('photo.webp')).not.toBeInTheDocument()
    })

    // 5. 原图下载绑定组件卸载 AbortSignal，卸载后 abort 且不弹 toast
    view.rerenderWithSearch({ page: 1, page_size: 24 })
    await screen.findByText('photo.webp')
    fireEvent.click(screen.getByRole('button', { name: '下载原图 photo.webp' }))
    await waitFor(() => {
      expect(downloadSignal).toBeDefined()
    })
    expect(downloadSignal?.aborted).toBe(false)

    view.unmount()
    expect(downloadSignal?.aborted).toBe(true)

    await act(async () => {
      downloadDeferred.resolve({
        blob: new Blob(['orig'], { type: 'image/png' }),
        objectUrl: 'blob:mock/orig',
        contentType: 'image/png',
        size: 4,
        revoke: vi.fn(),
      })
      await Promise.resolve()
    })
    expect(screen.queryByText(/已开始下载原图/)).not.toBeInTheDocument()
  })

  it('【DawmUI v4.4】零原生 date input、CalendarDateRangePicker 确认提交区间、统一紧凑 KPI 禁滥用等宽字体与灯箱排版', async () => {
    const onUpdateUrlSearch = vi.fn()
    const { dataSource } = createMockDataSource({
      listGalleryImages: vi.fn(async () =>
        makeGalleryResponse(SAMPLE_ITEMS, {
          total: 48,
          page: 2,
          pageCount: 2,
        }),
      ),
    })
    const { container } = renderGalleryPage({
      urlSearch: { channel: 'chatgpt', page: 2, page_size: 24 },
      onUpdateUrlSearch,
      dataSource,
    })

    await screen.findByText('photo.webp')

    // 1. DOM 全程零原生 <input type="date"> 与零原生 <select>
    expect(container.querySelectorAll('input[type="date"]')).toHaveLength(0)
    expect(document.querySelectorAll('input[type="date"]')).toHaveLength(0)
    expect(document.querySelectorAll('select')).toHaveLength(0)

    // 2. 单张 .dk-toolbar-box Row 2 只读 StatPills：四类口径独立且数值不带 font-mono-tech
    const toolbarRegion = screen.getByRole('region', { name: '图库筛选工具栏' })
    const toolbarBox = toolbarRegion.querySelector('.dk-toolbar-box')
    expect(toolbarBox).not.toBeNull()
    expect(
      screen.queryByRole('region', { name: '图库与存储摘要' }),
    ).not.toBeInTheDocument()
    const kpiGroup = within(toolbarRegion).getByRole('group', {
      name: '图库统计摘要',
    })
    const filteredCountEl = within(kpiGroup).getByText('48 张')
    const diskCountEl = within(kpiGroup).getByText('95 张')
    const catalogCountEl = within(kpiGroup).getByText('142 条')
    for (const el of [filteredCountEl, diskCountEl, catalogCountEl]) {
      expect(el).toHaveClass('num-tabular')
      expect(el).not.toHaveClass('font-mono-tech')
    }

    // 3. CalendarDateRangePicker 打开、填起止日期、确认后以 page=1 提交
    fireEvent.click(screen.getByRole('button', { name: '日期范围：全部时间' }))
    const pickerDialog = await screen.findByRole('dialog', {
      name: '选择日期范围',
    })
    expect(container.querySelectorAll('input[type="date"]')).toHaveLength(0)
    expect(document.querySelectorAll('input[type="date"]')).toHaveLength(0)

    fireEvent.change(within(pickerDialog).getByLabelText('开始日期'), {
      target: { value: '2026-12-01' },
    })
    fireEvent.change(within(pickerDialog).getByLabelText('结束日期'), {
      target: { value: '2026-12-29' },
    })
    // 确认前绝不提交 URL 变更
    expect(onUpdateUrlSearch).not.toHaveBeenCalled()

    fireEvent.click(within(pickerDialog).getByRole('button', { name: '确认' }))
    await waitFor(() => {
      expect(onUpdateUrlSearch).toHaveBeenCalledWith(
        {
          channel: 'chatgpt',
          start_date: '2026-12-01',
          end_date: '2026-12-29',
          page_size: 24,
        },
        undefined,
      )
    })

    // 4. 灯箱排版：中性深暗房视口 (#14171d) + 序号/分辨率/字节大小用无衬线 num-tabular，技术标识保留 font-mono-tech
    fireEvent.click(
      screen.getByRole('button', { name: '打开灯箱预览 photo.webp' }),
    )
    const lightbox = await screen.findByRole('dialog')
    const darkroom = lightbox.querySelector(
      '[data-slot="lightbox-darkroom"]',
    ) as HTMLElement | null
    expect(darkroom).not.toBeNull()
    expect(darkroom?.className).toContain('bg-[#14171d]')
    const posEl = within(lightbox).getByText('1 / 3')
    const dimEl = within(lightbox).getByText('1024 × 1024')
    const sizeEl = within(lightbox).getByText('200.0 KB')
    expect(posEl).not.toHaveClass('font-mono-tech')
    expect(dimEl).not.toHaveClass('font-mono-tech')
    expect(sizeEl).not.toHaveClass('font-mono-tech')
    expect(within(lightbox).getByText('2026-12-29/photo.webp')).toHaveClass(
      'font-mono-tech',
    )
    expect(within(lightbox).getByText('task-001')).toHaveClass('font-mono-tech')
  })

  it('【DawmUI v4.4】标签 SearchableSelect 按 >=8 门槛启用搜索；移动端切换单行工具栏与底部筛选 Sheet', async () => {
    // 1. 少于 8 个业务标签时无内置搜索框
    const viewFew = renderGalleryPage()
    await screen.findByText('photo.webp')

    fireEvent.click(screen.getByRole('combobox', { name: '按标签筛选图库' }))
    expect(
      screen.queryByRole('textbox', { name: '搜索按标签筛选图库' }),
    ).not.toBeInTheDocument()
    viewFew.unmount()

    // 2. 达到 >=8 个业务标签时展示搜索框，可检索并仅驻留内存筛选
    const nineTags = [
      '海报',
      '风景',
      '远端',
      '人物',
      '产品',
      '竖图',
      '横图',
      '极简',
      '赛博夜景',
    ]
    const listGalleryImages = vi.fn(async () => makeGalleryResponse())
    const { dataSource: dsMany } = createMockDataSource({
      listGalleryTags: vi.fn(async () => ({ tags: nineTags })),
      listGalleryImages,
    })
    const onUpdateMany = vi.fn()
    const viewMany = renderGalleryPage({
      dataSource: dsMany,
      onUpdateUrlSearch: onUpdateMany,
    })
    await screen.findByText('photo.webp')

    fireEvent.click(screen.getByRole('combobox', { name: '按标签筛选图库' }))
    const tagSearchInput = await screen.findByRole('textbox', {
      name: '搜索按标签筛选图库',
    })
    fireEvent.change(tagSearchInput, { target: { value: '赛博' } })
    fireEvent.click(screen.getByRole('option', { name: '赛博夜景' }))

    await waitFor(() => {
      expect(listGalleryImages).toHaveBeenCalledWith(
        expect.objectContaining({ tag: '赛博夜景', limit: 24 }),
        expect.any(AbortSignal),
      )
    })
    expect(onUpdateMany).not.toHaveBeenCalled()
    viewMany.unmount()

    // 3. 移动端（<=640px）：1 行紧凑工具栏 + 计数筛选钮打开底部 Sheet（含重置与完成）
    const originalMatchMedia = window.matchMedia
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      writable: true,
      value: vi.fn((query: string) => ({
        matches: query.includes('max-width: 640px'),
        media: query,
        onchange: null,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        addListener: vi.fn(),
        removeListener: vi.fn(),
        dispatchEvent: vi.fn(),
      })),
    })

    try {
      const onMobileUrlUpdate = vi.fn()
      const { container } = renderGalleryPage({
        urlSearch: {
          channel: 'chatgpt',
          start_date: '2026-12-01',
          end_date: '2026-12-29',
          page_size: 24,
        },
        onUpdateUrlSearch: onMobileUrlUpdate,
      })
      await screen.findByText('photo.webp')

      expect(container.querySelectorAll('input[type="date"]')).toHaveLength(0)

      // 移动端工具栏收纳渠道/日期/标签进底部 Sheet，仅保留搜索 + 计数筛选钮 + 刷新
      const filterTrigger = screen.getByRole('button', {
        name: '筛选（已选 2 项）',
      })
      expect(within(filterTrigger).getByText('2')).toBeInTheDocument()
      expect(
        screen.queryByRole('combobox', { name: '按标签筛选图库' }),
      ).not.toBeInTheDocument()

      fireEvent.click(filterTrigger)
      const sheet = await screen.findByRole('dialog', { name: '筛选图库' })
      expect(
        within(sheet).getByRole('button', {
          name: '日期范围：2026-12-01 ~ 2026-12-29',
        }),
      ).toBeInTheDocument()
      expect(
        within(sheet).getByRole('combobox', { name: '按渠道筛选图库' }),
      ).toBeInTheDocument()
      expect(
        within(sheet).getByRole('combobox', { name: '按标签筛选图库' }),
      ).toBeInTheDocument()

      // 点击「重置」清空渠道与日期条件，点击「完成」关闭底部 Sheet
      fireEvent.click(within(sheet).getByRole('button', { name: '重置' }))
      expect(onMobileUrlUpdate).toHaveBeenCalledWith(
        { page_size: 24 },
        undefined,
      )

      fireEvent.click(within(sheet).getByRole('button', { name: '完成' }))
      await waitFor(() => {
        expect(
          screen.queryByRole('dialog', { name: '筛选图库' }),
        ).not.toBeInTheDocument()
      })
    } finally {
      Object.defineProperty(window, 'matchMedia', {
        configurable: true,
        writable: true,
        value: originalMatchMedia,
      })
    }
  })

  it('【方案 A 对齐】单张 .dk-toolbar-box 两行结构、存储管理同步指示点、主画布空态与 total=0 固定底部分页栏', async () => {
    // 1. 无筛选且 total=0：单张 .dk-toolbar-box 两行结构 + 同步中指示点 + 主画布居中空态 + 底部固定分页器
    const { dataSource: dsEmpty } = createMockDataSource({
      listGalleryImages: vi.fn(async () => makeGalleryResponse([], { total: 0 })),
      getStorageSyncStatus: vi.fn(async () => ({
        ...DEFAULT_SYNC_STATUS,
        pending: 2,
        running: 1,
        failed: 0,
      })),
    })
    const emptyView = renderGalleryPage({ dataSource: dsEmpty })

    // 主画布舞台（gallery-stage）内双轴居中展示无筛选空态
    const stageSection = await screen.findByRole('region', {
      name: '图库图片列表',
    })
    expect(stageSection).toHaveAttribute('data-slot', 'gallery-stage')
    expect(
      await within(stageSection).findByText('暂无图片记录'),
    ).toBeInTheDocument()
    expect(
      within(stageSection).getByText(
        '通过接口或单图检测生成图片后，将在此处展示并支持管理',
      ),
    ).toBeInTheDocument()

    // 单张 .dk-toolbar-box 两行四象限结构
    const toolbarRegion = screen.getByRole('region', { name: '图库筛选工具栏' })
    const toolbarBox = toolbarRegion.querySelector('.dk-toolbar-box')
    expect(toolbarBox).not.toBeNull()
    expect(toolbarBox?.querySelector('.dk-tb-filters')).not.toBeNull()
    const tbActions = toolbarBox?.querySelector('.dk-tb-actions') as HTMLElement
    expect(tbActions).not.toBeNull()
    const storageBtn = within(tbActions).getByRole('button', {
      name: '存储管理（当前有 3 项同步中）',
    })
    expect(
      storageBtn.querySelector('[data-slot="storage-sync-indicator"]'),
    ).not.toBeNull()

    const tbMaint = toolbarBox?.querySelector('.dk-toolbar-maint') as HTMLElement
    expect(tbMaint).not.toBeNull()
    expect(
      within(tbMaint).getByRole('button', { name: '刷新图库' }),
    ).toBeInTheDocument()

    // 即使 total === 0，底部固定渲染统一 DataTablePagination（共 0 条 + 24/48/96 + 翻页控件）
    const pagination = screen.getByRole('contentinfo', { name: '图库分页' })
    expect(pagination).toHaveTextContent('共 0 条')
    expect(
      within(pagination).getByRole('combobox', { name: '每页显示条数' }),
    ).toHaveTextContent('24')
    expect(
      within(pagination).getByRole('button', { name: '上一页' }),
    ).toBeDisabled()
    expect(
      within(pagination).getByRole('button', { name: '下一页' }),
    ).toBeDisabled()
    emptyView.unmount()

    // 2. 有筛选命中 0：展示「没有符合条件的图片」且同步空闲时无脉冲指示点，底部仍稳定保留分页器
    const { dataSource: dsFilteredEmpty } = createMockDataSource({
      listGalleryImages: vi.fn(async () => makeGalleryResponse([], { total: 0 })),
      getStorageSyncStatus: vi.fn(async () => ({
        ...DEFAULT_SYNC_STATUS,
        pending: 0,
        running: 0,
        cleanupStaging: 0,
        failed: 0,
      })),
    })
    renderGalleryPage({
      urlSearch: { channel: 'chatgpt', page_size: 24 },
      dataSource: dsFilteredEmpty,
    })

    expect(
      await screen.findByText('没有符合条件的图片'),
    ).toBeInTheDocument()
    const idleStorageBtn = screen.getByRole('button', { name: '存储管理' })
    expect(
      idleStorageBtn.querySelector('[data-slot="storage-sync-indicator"]'),
    ).toBeNull()
    expect(
      screen.getByRole('button', { name: '清除全部筛选' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('contentinfo', { name: '图库分页' }),
    ).toHaveTextContent('共 0 条')
  })

  it('C04 · J08：图库灯箱「查看来源」发布 J08 交接（优先 callId / 兼容 legacyTaskId）跳往 /logs 精确定位', async () => {
    clearConsoleHandoff()
    const onViewImageSource = vi.fn()
    const { dataSource } = createMockDataSource({
      listGalleryImages: vi.fn(async () =>
        makeGalleryResponse([
          makeGalleryItem({
            rel: '2026-12-30/j08-src.png',
            name: 'j08-src.png',
            callId: 'call-j08-exact-1',
            taskId: 'task-j08-exact-1',
          }),
        ]),
      ),
    })

    renderGalleryPage({
      urlSearch: { page_size: 24 },
      dataSource,
      onViewImageSource,
      sessionEpoch: 1,
    })

    await screen.findByText('j08-src.png')
    fireEvent.click(
      screen.getByRole('button', { name: '打开灯箱预览 j08-src.png' }),
    )
    const lightbox = await screen.findByRole('dialog')
    fireEvent.click(within(lightbox).getByRole('button', { name: '查看来源' }))

    expect(onViewImageSource).toHaveBeenCalledTimes(1)
    const handoff = consumeConsoleHandoff(['J08'], { sessionEpoch: 1 })
    expect(handoff?.payload).toEqual({
      flowId: 'J08',
      callId: 'call-j08-exact-1',
      legacyTaskId: 'task-j08-exact-1',
      sourceKind: 'call',
    })
  })

  it('W7：图库桌面端使用 [data-slot="table-scroll"] 保存并恢复滚动位，且返回门禁等待目标渠道与页码数据就绪', async () => {
    clearAllConsoleHandoffsAndReturnState()

    // 1. 桌面端触发 J08 保存 [data-slot="table-scroll"] 的 scrollTop、筛选与页码
    const onViewImageSource = vi.fn()
    const { dataSource: dsSave } = createMockDataSource({
      listGalleryImages: vi.fn(async () =>
        makeGalleryResponse([
          makeGalleryItem({
            rel: '2026-12-30/scroll-card.png',
            name: 'scroll-card.png',
            callId: 'call-scroll-1',
            taskId: 'task-scroll-1',
          }),
        ]),
      ),
    })

    const v1 = renderGalleryPage({
      urlSearch: { channel: 'chatgpt', page: 2, page_size: 24 },
      dataSource: dsSave,
      onViewImageSource,
      sessionEpoch: 1,
    })

    await screen.findByText('scroll-card.png')
    const scroller = document.querySelector<HTMLElement>(
      '[data-slot="table-scroll"]',
    )
    expect(scroller).not.toBeNull()
    scroller!.scrollTop = 260

    fireEvent.click(
      screen.getByRole('button', { name: '查看来源 scroll-card.png' }),
    )
    expect(onViewImageSource).toHaveBeenCalledTimes(1)

    const savedSnap = consumeConsoleReturnSnapshot('/gallery', {
      sessionEpoch: 1,
    })
    expect(savedSnap).not.toBeNull()
    expect(savedSnap?.scrollContainerSelector).toBe('[data-slot="table-scroll"]')
    expect(savedSnap?.scrollTop).toBe(260)
    expect(savedSnap?.page).toBe(2)
    expect(savedSnap?.pageSize).toBe(24)
    expect(savedSnap?.filters).toEqual({ channel: 'chatgpt' })
    v1.unmount()

    // 2. 返回 /gallery 时还原目标渠道与第 2 页，待第 2 页渲染后再恢复滚动位与焦点并释放恢复锁
    saveConsoleReturnSnapshot(
      '/gallery',
      {
        filters: { channel: 'chatgpt' },
        page: 2,
        pageSize: 24,
        scrollTop: 260,
        scrollContainerSelector: '[data-slot="table-scroll"]',
        focusTargetId: 'gallery-source:call-scroll-p2',
      },
      { sessionEpoch: 1 },
    )

    const { dataSource: dsRestore } = createMockDataSource({
      listGalleryImages: vi.fn(async (query) => {
        if (query?.channel === 'chatgpt' && (query?.offset ?? 0) === 24) {
          return makeGalleryResponse(
            [
              makeGalleryItem({
                rel: '2026-12-30/p2-card.png',
                name: 'p2-card.png',
                callId: 'call-scroll-p2',
                taskId: 'task-scroll-p2',
              }),
            ],
            { total: 40, page: 2, pageSize: 24, pageCount: 2 },
          )
        }
        return makeGalleryResponse(
          [
            makeGalleryItem({
              rel: '2026-12-30/p1-card.png',
              name: 'p1-card.png',
              callId: 'call-scroll-p1',
              taskId: 'task-scroll-p1',
            }),
          ],
          { total: 40, page: 1, pageSize: 24, pageCount: 2 },
        )
      }),
    })

    const { auth } = createTestAuth(1)
    function StatefulGalleryHarness() {
      const [search, setSearch] = React.useState<GalleryUrlSearch>({})
      return (
        <GalleryPage
          urlSearch={search}
          onUpdateUrlSearch={(next) => setSearch(next)}
          onViewImageSource={vi.fn()}
        />
      )
    }

    const v2 = render(
      <ConsoleServicesProvider value={{ auth, dataSource: dsRestore }}>
        <TooltipProvider delayDuration={0}>
          <StatefulGalleryHarness />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    const p2SourceBtn = await screen.findByRole('button', {
      name: '查看来源 p2-card.png',
    })
    await waitFor(() => {
      const restoredScroller = document.querySelector<HTMLElement>(
        '[data-slot="table-scroll"]',
      )
      expect(restoredScroller?.scrollTop).toBe(260)
      expect(document.activeElement).toBe(p2SourceBtn)
      expect(hasPendingReturnSnapshot('/gallery', { sessionEpoch: 1 })).toBe(
        false,
      )
    })

    v2.unmount()
    clearAllConsoleHandoffsAndReturnState()
  })

  it('C05 · A19 & J09：瘦身工具栏直达 /storage（不再弹旧大弹窗）、空 rel 严格零请求拦截补传、同步异常卡片与灯箱发布 J09 并保存滚动返回快照', async () => {
    clearAllConsoleHandoffsAndReturnState()
    const onOpenStorage = vi.fn()
    const onInspectStorageSync = vi.fn()
    const retryStorageSync = vi.fn(async () => ({ ok: true as const, retried: 1 }))

    const { dataSource } = createMockDataSource({
      retryStorageSync,
      listGalleryImages: vi.fn(async () =>
        makeGalleryResponse([
          makeGalleryItem({
            rel: '2026-12-30/j09-fail.png',
            name: 'j09-fail.png',
            webdavNodeId: 'wd-main',
            local: true,
            webdav: false,
            replicaStatus: 'sync_failed',
            lastSyncError: 'upload timeout',
          }),
          makeGalleryItem({
            rel: '',
            path: '',
            name: 'empty-rel-fail.png',
            url: '/images/2026-12-30/empty-rel-fail.png',
            thumbnailUrl: '/image-thumbnails/2026-12-30/empty-rel-fail.png',
            local: true,
            webdav: false,
            replicaStatus: 'sync_failed',
            lastSyncError: 'missing rel test',
          }),
        ]),
      ),
    })

    renderGalleryPage({
      urlSearch: { channel: 'chatgpt', page: 2, page_size: 24 },
      dataSource,
      onOpenStorage,
      onInspectStorageSync,
      sessionEpoch: 1,
    })

    expect(await screen.findByText('j09-fail.png')).toBeInTheDocument()
    expect(screen.getByText('empty-rel-fail.png')).toBeInTheDocument()

    // 1. 点击工具栏「存储管理」直达 /storage，绝不打开旧大弹窗
    fireEvent.click(screen.getByRole('button', { name: '存储管理' }))
    expect(onOpenStorage).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    // 2. 空 rel 图片的「重试补传」按钮禁用且点击零出站请求，且不渲染 J09 入口
    const emptyRelCard = screen
      .getByText('empty-rel-fail.png')
      .closest('article') as HTMLElement
    const emptyRetryBtn = within(emptyRelCard).getByRole('button', {
      name: '重试补传',
    })
    expect(emptyRetryBtn).toBeDisabled()
    fireEvent.click(emptyRetryBtn)
    expect(retryStorageSync).not.toHaveBeenCalled()
    expect(
      within(emptyRelCard).queryByRole('button', { name: /查看同步队列/ }),
    ).not.toBeInTheDocument()

    // 3. 同步异常卡片点击「查看同步队列」发布 J09（含精确 rel + nodeId）并保存 [data-slot="table-scroll"] 返回快照
    const scroller = document.querySelector<HTMLElement>(
      '[data-slot="table-scroll"]',
    )
    expect(scroller).not.toBeNull()
    scroller!.scrollTop = 180

    fireEvent.click(
      screen.getByRole('button', { name: '查看同步队列 j09-fail.png' }),
    )
    expect(onInspectStorageSync).toHaveBeenCalledTimes(1)

    const j09 = consumeConsoleHandoff(['J09'], { sessionEpoch: 1 })
    expect(j09?.payload).toEqual({
      flowId: 'J09',
      rel: '2026-12-30/j09-fail.png',
      nodeId: 'wd-main',
      taskId: 'task-001',
    })

    const snap = consumeConsoleReturnSnapshot('/gallery', { sessionEpoch: 1 })
    expect(snap).not.toBeNull()
    expect(snap?.scrollContainerSelector).toBe('[data-slot="table-scroll"]')
    expect(snap?.scrollTop).toBe(180)
    expect(snap?.page).toBe(2)
    expect(snap?.filters).toEqual({ channel: 'chatgpt' })

    // 4. 灯箱内同步异常图片也提供 J09「查看同步队列」入口
    fireEvent.click(
      screen.getByRole('button', { name: '打开灯箱预览 j09-fail.png' }),
    )
    const lightbox = await screen.findByRole('dialog')
    fireEvent.click(
      within(lightbox).getByTestId('gallery-lightbox-inspect-sync'),
    )
    expect(onInspectStorageSync).toHaveBeenCalledTimes(2)
    const lightboxJ09 = consumeConsoleHandoff(['J09'], { sessionEpoch: 1 })
    expect(lightboxJ09?.payload.rel).toBe('2026-12-30/j09-fail.png')
    expect(lightboxJ09?.payload.nodeId).toBe('wd-main')
  })
})

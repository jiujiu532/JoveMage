import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  Link,
  Outlet,
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  useNavigate,
} from '@tanstack/react-router'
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
  ConsoleServiceError,
  type ApiKeyCreateInput,
  type ApiKeyDeleteResult,
  type ApiKeyListSnapshot,
  type ApiKeyMutationResult,
  type ApiKeyRecord,
  type ApiKeyUpdateInput,
  type ApiKeyWriteControlInput,
  type AuthSession,
  type ChannelCatalogSnapshot,
  type ConsoleAuthService,
  type ConsoleDataSource,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import {
  clearAllConsoleHandoffsAndReturnState,
  consumeConsoleHandoff,
  consumeConsoleReturnSnapshot,
  setConsoleHandoffSessionEpochReader,
} from '@/lib/consoleHandoff'
import {
  readKeysPageSizePreference,
  writeKeysPageSizePreference,
} from '@/lib/preferences'
import { parseKeysSearch, type KeysUrlSearch } from '@/lib/routes'
import { TooltipProvider } from '@/components/ui/tooltip'
import { KeysPage } from './KeysPage'
import {
  FALLBACK_CHANNEL_CATALOG,
  buildChannelLabelMap,
  buildConflictDiffRows,
  buildReapplyPatchForLatest,
} from './keysHelpers'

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

interface ViewportMock {
  setViewport: (width: number, height?: number) => void
  restore: () => void
}

function installViewportMock(
  initialWidth = 1280,
  initialHeight = 800,
): ViewportMock {
  let width = initialWidth
  let height = initialHeight
  const originalMatchMedia = window.matchMedia
  const listenersByQuery = new Map<
    string,
    Set<(event: MediaQueryListEvent) => void>
  >()

  const evaluate = (query: string, w: number, h: number): boolean => {
    const maxW = query.match(/max-width:\s*(\d+)px/)
    const minW = query.match(/min-width:\s*(\d+)px/)
    const maxH = query.match(/max-height:\s*(\d+)px/)
    if (minW && maxW) {
      return w >= Number(minW[1]) && w <= Number(maxW[1])
    }
    if (maxW && maxH) {
      return w <= Number(maxW[1]) || h <= Number(maxH[1])
    }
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
    addEventListener: (
      event: string,
      listener: EventListenerOrEventListenerObject,
    ) => {
      if (event !== 'change' || typeof listener !== 'function') return
      let set = listenersByQuery.get(query)
      if (!set) {
        set = new Set()
        listenersByQuery.set(query, set)
      }
      set.add(listener as (e: MediaQueryListEvent) => void)
    },
    removeEventListener: (
      event: string,
      listener: EventListenerOrEventListenerObject,
    ) => {
      if (event !== 'change' || typeof listener !== 'function') return
      listenersByQuery
        .get(query)
        ?.delete(listener as (e: MediaQueryListEvent) => void)
    },
    dispatchEvent: vi.fn(() => true),
  }))

  return {
    setViewport: (nextW: number, nextH = 800) => {
      const prevW = width
      const prevH = height
      width = nextW
      height = nextH
      listenersByQuery.forEach((listeners, query) => {
        const prev = evaluate(query, prevW, prevH)
        const next = evaluate(query, nextW, nextH)
        if (prev !== next) {
          const ev = { matches: next, media: query } as MediaQueryListEvent
          listeners.forEach((fn) => fn(ev))
        }
      })
    },
    restore: () => {
      window.matchMedia = originalMatchMedia
    },
  }
}

function makeKey(
  overrides: Partial<ApiKeyRecord> & { id: string; name: string },
): ApiKeyRecord {
  const { id, name, ...rest } = overrides
  return {
    id,
    name,
    keyPrefix: `sk-...${id.slice(-4)}`,
    enabled: true,
    allowedChannels: null,
    allowedRoutes: null,
    ipAllow: [],
    ipDeny: [],
    createdAt: '2026-12-10T02:00:00Z',
    rotatedAt: null,
    lastUsedAt: '2026-12-28T09:00:00Z',
    usageSummary: {
      totalCalls: 42,
      successCalls: 40,
      failedCalls: 2,
    },
    ...rest,
  }
}

const DEFAULT_CATALOG: ChannelCatalogSnapshot = {
  channels: [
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
      name: 'Vivify',
      shortName: 'Vivify',
      enabled: true,
      routesLabel: 'Vivify',
      meterKind: 'credits',
    },
    {
      id: 'igly',
      name: 'igly',
      shortName: 'igly',
      enabled: true,
      routesLabel: 'igly',
      meterKind: 'credits',
    },
  ],
}

const SAMPLE_KEYS: ApiKeyRecord[] = [
  makeKey({
    id: 'key-prod-01',
    name: '生产画图主网关',
    keyPrefix: 'sk-...a1b2',
    enabled: true,
    allowedChannels: null,
    allowedRoutes: null,
    ipAllow: ['198.51.100.0/24'],
    ipDeny: [],
    usageSummary: { totalCalls: 310, successCalls: 300, failedCalls: 10 },
  }),
  makeKey({
    id: 'key-codex-02',
    name: '设计协作端',
    keyPrefix: 'sk-...c3d4',
    enabled: true,
    allowedChannels: ['chatgpt', 'vivify'],
    allowedRoutes: ['codex'],
    ipAllow: ['2001:db8:10::/48'],
    ipDeny: ['203.0.113.42'],
    usageSummary: { totalCalls: 88, successCalls: 85, failedCalls: 3 },
  }),
  makeKey({
    id: 'key-legacy-03',
    name: '旧渠道零授权密钥',
    keyPrefix: 'sk-...e5f6',
    enabled: false,
    allowedChannels: [],
    allowedRoutes: ['web'],
    ipAllow: ['10.0.0.1'],
    ipDeny: [],
    rotatedAt: '2026-12-20T05:00:00Z',
    lastUsedAt: null,
    usageSummary: { totalCalls: 12, successCalls: 10, failedCalls: 2 },
  }),
]

interface TestAuthController {
  auth: ConsoleAuthService
  recheckSession: ReturnType<typeof vi.fn>
  setSession: (patch: Partial<AuthSession>) => void
}

function createMockAuth(initialEpoch = 1): TestAuthController {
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
  const recheckSession = vi.fn(async () => session)

  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: (listener) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    initialize: async () => session,
    recheckSetup: async () => session,
    recheckSession,
    login: async () => session,
    logout: async () => ({ status: 'logged_out' }),
  }

  return {
    auth,
    recheckSession,
    setSession: (patch) => {
      session = { ...session, ...patch }
      listeners.forEach((fn) => fn())
    },
  }
}

interface HarnessOptions {
  initialPath?: string
  readOnly?: boolean
  listApiKeys?: (signal?: AbortSignal) => Promise<ApiKeyListSnapshot>
  createApiKey?: (
    input: ApiKeyCreateInput,
    signal?: AbortSignal,
  ) => Promise<ApiKeyMutationResult>
  updateApiKey?: (
    id: string,
    input: ApiKeyUpdateInput,
    signal?: AbortSignal,
  ) => Promise<ApiKeyMutationResult>
  rotateApiKey?: (
    id: string,
    input: ApiKeyWriteControlInput,
    signal?: AbortSignal,
  ) => Promise<ApiKeyMutationResult>
  deleteApiKey?: (
    id: string,
    input: ApiKeyWriteControlInput,
    signal?: AbortSignal,
  ) => Promise<ApiKeyDeleteResult>
  onViewKeyHistory?: (keyId: string) => void
  onViewKeyCalls?: (keyId: string) => void
}

function renderKeysHarness(options: HarnessOptions = {}) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false, gcTime: 0 },
    },
  })
  const authCtrl = createMockAuth(1)
  const readOnly = options.readOnly ?? false

  let mockGeneration = 5
  let mockItems: ApiKeyRecord[] = SAMPLE_KEYS.map((item) => ({
    ...item,
    allowedChannels:
      item.allowedChannels === null ? null : [...item.allowedChannels],
    allowedRoutes:
      item.allowedRoutes === null ? null : [...item.allowedRoutes],
    ipAllow: [...item.ipAllow],
    ipDeny: [...item.ipDeny],
    usageSummary: { ...item.usageSummary },
  }))

  const listApiKeys = vi.fn(
    options.listApiKeys ??
      (async () => ({
        generation: mockGeneration,
        items: mockItems.map((item) => ({
          ...item,
          allowedChannels:
            item.allowedChannels === null ? null : [...item.allowedChannels],
          allowedRoutes:
            item.allowedRoutes === null ? null : [...item.allowedRoutes],
          ipAllow: [...item.ipAllow],
          ipDeny: [...item.ipDeny],
          usageSummary: { ...item.usageSummary },
        })),
      })),
  )

  const createApiKey = vi.fn(
    options.createApiKey ??
      (async (input: ApiKeyCreateInput) => {
        const created = makeKey({
          id: 'key-new-99',
          name: input.name ?? '新建密钥',
          keyPrefix: 'sk-...9999',
          enabled: input.enabled ?? true,
          allowedChannels: input.allowedChannels ?? null,
          allowedRoutes: input.allowedRoutes ?? null,
          ipAllow: input.ipAllow ?? [],
          ipDeny: input.ipDeny ?? [],
          usageSummary: { totalCalls: 0, successCalls: 0, failedCalls: 0 },
        })
        mockItems = [created, ...mockItems]
        mockGeneration = input.expectedGeneration + 1
        return {
          item: created,
          items: mockItems,
          key: 'sk-live-secret-plain-999988887777',
          generation: mockGeneration,
          currentGeneration: mockGeneration,
          previousGeneration: input.expectedGeneration,
          idempotent: false,
          degraded: false,
        }
      }),
  )

  const updateApiKey = vi.fn(
    options.updateApiKey ??
      (async (id: string, input: ApiKeyUpdateInput) => {
        mockItems = mockItems.map((k) => {
          if (k.id !== id) return k
          return {
            ...k,
            name: input.name ?? k.name,
            enabled: input.enabled ?? k.enabled,
            allowedChannels:
              input.allowedChannels !== undefined
                ? input.allowedChannels
                : k.allowedChannels,
            allowedRoutes:
              input.allowedRoutes !== undefined
                ? input.allowedRoutes
                : k.allowedRoutes,
            ipAllow: input.ipAllow ?? k.ipAllow,
            ipDeny: input.ipDeny ?? k.ipDeny,
          }
        })
        mockGeneration = input.expectedGeneration + 1
        return {
          item: mockItems.find((k) => k.id === id) ?? null,
          items: mockItems,
          key: null,
          generation: mockGeneration,
          currentGeneration: mockGeneration,
          previousGeneration: input.expectedGeneration,
          idempotent: false,
          degraded: false,
        }
      }),
  )

  const rotateApiKey = vi.fn(
    options.rotateApiKey ??
      (async (id: string, input: ApiKeyWriteControlInput) => {
        mockItems = mockItems.map((k) =>
          k.id === id
            ? {
                ...k,
                keyPrefix: 'sk-...rot1',
                rotatedAt: '2026-12-30T04:00:00Z',
              }
            : k,
        )
        mockGeneration = input.expectedGeneration + 1
        return {
          item: mockItems.find((k) => k.id === id) ?? null,
          items: mockItems,
          key: 'sk-live-rotated-secret-111122223333',
          generation: mockGeneration,
          currentGeneration: mockGeneration,
          previousGeneration: input.expectedGeneration,
          idempotent: false,
          degraded: false,
        }
      }),
  )

  const deleteApiKey = vi.fn(
    options.deleteApiKey ??
      (async (id: string, input: ApiKeyWriteControlInput) => {
        mockItems = mockItems.filter((k) => k.id !== id)
        mockGeneration = input.expectedGeneration + 1
        return {
          deleted: id,
          items: mockItems,
          generation: mockGeneration,
          currentGeneration: mockGeneration,
          previousGeneration: input.expectedGeneration,
          idempotent: false,
          degraded: false,
        }
      }),
  )

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(async () => ({
      snapshotAt: '2026-12-30T00:00:00Z',
      pool: { total: 0, normal: 0, limited: 0, abnormal: 0, disabled: 0 },
      channels: [],
    })),
    getChannelCatalog: vi.fn(async () => DEFAULT_CATALOG),
    getOverviewCalls: vi.fn(async () => ({
      fetchedAt: '2026-12-30T00:00:00Z',
      chartRange: '7d' as const,
      chartRangeLabel: '近 7 日',
      chartWindowDescription: '',
      scope: 'unavailable' as const,
      scopeLabel: '',
      totalCalls: null,
      successCalls: null,
      failedCalls: null,
      limitedCalls: null,
      namedModelCallsTotal: null,
      activeModelCount: null,
      callTrend: null,
      supportsChannelBreakdown: false,
      modelShares: null,
    })),
    listAccounts: vi.fn(async () => ({
      items: [],
      filteredTotal: 0,
      channelTotal: 0,
      totalAll: 0,
      page: 1,
      pageSize: 20 as const,
      totalPages: 1,
      availableGroups: [],
      snapshotAt: '2026-12-30T00:00:00Z',
    })),
    listApiKeys,
    ...(!readOnly
      ? {
          createApiKey,
          updateApiKey,
          rotateApiKey,
          deleteApiKey,
        }
      : {}),
  }

  const history = createMemoryHistory({
    initialEntries: [options.initialPath ?? '/keys'],
  })

  const rootRoute = createRootRoute({
    component: () => (
      <div className="flex h-screen flex-col">
        <h1 id="console-page-heading" tabIndex={-1}>
          API 密钥
        </h1>
        <Link to={'/other' as never}>离开前往其他页</Link>
        <Outlet />
      </div>
    ),
  })

  function KeysRouteView() {
    const search = keysRoute.useSearch() as KeysUrlSearch
    const navigate = useNavigate()
    return (
      <KeysPage
        urlSearch={search}
        onUpdateUrlSearch={(next, navOpts) =>
          navigate({
            to: '/keys' as never,
            search: next as never,
            replace: navOpts?.replace ?? false,
          })
        }
        onViewKeyHistory={options.onViewKeyHistory}
        onViewKeyCalls={options.onViewKeyCalls}
      />
    )
  }

  const keysRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/keys',
    validateSearch: (raw) => parseKeysSearch(raw),
    component: KeysRouteView,
  })

  const otherRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/other',
    component: () => <div>已离开密钥页面</div>,
  })

  const routeTree = rootRoute.addChildren([keysRoute, otherRoute])
  const router = createRouter({
    routeTree,
    history,
  })

  const renderResult = render(
    <QueryClientProvider client={queryClient}>
      <ConsoleServicesProvider value={{ auth: authCtrl.auth, dataSource }}>
        <TooltipProvider>
          <RouterProvider router={router as never} />
          <Toaster />
        </TooltipProvider>
      </ConsoleServicesProvider>
    </QueryClientProvider>,
  )

  return {
    ...renderResult,
    router,
    history,
    queryClient,
    authCtrl,
    mocks: {
      listApiKeys,
      createApiKey,
      updateApiKey,
      rotateApiKey,
      deleteApiKey,
    },
  }
}

function createPageShowEvent(persisted: boolean): Event {
  const event = new Event('pageshow')
  Object.defineProperty(event, 'persisted', {
    value: persisted,
    configurable: true,
  })
  return event
}

describe('KeysPage (F3 W3)', () => {
  let viewport: ViewportMock

  beforeEach(() => {
    window.localStorage.clear()
    window.sessionStorage.clear()
    viewport = installViewportMock(1280, 800)
    // JSDOM pointer capture polyfill for Radix Select
    if (!HTMLElement.prototype.hasPointerCapture) {
      HTMLElement.prototype.hasPointerCapture = () => false
    }
    if (!HTMLElement.prototype.scrollIntoView) {
      HTMLElement.prototype.scrollIntoView = () => {}
    }
  })

  afterEach(() => {
    viewport.restore()
    vi.restoreAllMocks()
  })

  it('A1: 裸 /keys 规范化默认页长 10，分页选项严格 10/20/50，无原生 select，分享链接不覆写个人偏好', async () => {
    const user = userEvent.setup()
    writeKeysPageSizePreference(20)

    // 1. 携带 status 但无 page_size 的分享链接：默认使用 10，绝不覆写个人偏好（仍保持 20）
    const shared = renderKeysHarness({ initialPath: '/keys?status=enabled' })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })
    expect(screen.queryByText('旧渠道零授权密钥')).not.toBeInTheDocument()
    expect(shared.router.state.location.searchStr).toContain('page_size=10')
    expect(readKeysPageSizePreference()).toBe(20)
    expect(document.querySelectorAll('select').length).toBe(0)

    // 检查分页器下拉选项为 10 / 20 / 50（绝不含 100）
    const pageSizeTrigger = screen.getByRole('combobox', {
      name: '每页显示条数',
    })
    await user.click(pageSizeTrigger)
    expect(screen.getByRole('option', { name: '每页 10 条' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '每页 20 条' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '每页 50 条' })).toBeInTheDocument()
    expect(
      screen.queryByRole('option', { name: '每页 100 条' }),
    ).not.toBeInTheDocument()

    // 显式选择每页 50 条 -> 写入偏好并更新 URL
    await user.click(screen.getByRole('option', { name: '每页 50 条' }))
    await waitFor(() => {
      expect(readKeysPageSizePreference()).toBe(50)
      expect(shared.router.state.location.searchStr).toContain('page_size=50')
    })

    shared.unmount()

    // 2. 裸 /keys 自动读取已保存偏好（50）并 replace 规范化
    const bare = renderKeysHarness({ initialPath: '/keys' })
    await waitFor(() => {
      expect(bare.router.state.location.searchStr).toContain('page_size=50')
    })
  })

  it('A1: 私有内存搜索支持名称/前缀/ID/渠道/线路/IP 且绝不进 URL，末页删除自动回正页码', async () => {
    const user = userEvent.setup()
    const elevenKeys = Array.from({ length: 11 }, (_, idx) =>
      makeKey({
        id: `key-bulk-${String(idx + 1).padStart(2, '0')}`,
        name: `批量密钥 ${idx + 1}`,
        ipAllow: idx === 10 ? ['198.51.100.77'] : [],
      }),
    )
    let currentList = [...elevenKeys]
    let currentGen = 3

    const harness = renderKeysHarness({
      initialPath: '/keys?page=2&page_size=10',
      listApiKeys: async () => ({
        generation: currentGen,
        items: [...currentList],
      }),
      deleteApiKey: async (id, input) => {
        currentList = currentList.filter((k) => k.id !== id)
        currentGen = input.expectedGeneration + 1
        return {
          deleted: id,
          items: [...currentList],
          generation: currentGen,
          currentGeneration: currentGen,
          previousGeneration: input.expectedGeneration,
          idempotent: false,
          degraded: false,
        }
      },
    })

    await waitFor(() => {
      expect(screen.getByText('批量密钥 11')).toBeInTheDocument()
    })

    // 私有搜索（按 IP 检索）不写入 URL 或 history.state
    const searchBox = screen.getByRole('textbox', { name: '搜索应用密钥' })
    await user.type(searchBox, '198.51.100.77')
    expect(screen.getByText('批量密钥 11')).toBeInTheDocument()
    expect(harness.router.state.location.href).not.toContain('198.51.100.77')
    await user.click(screen.getByRole('button', { name: '清空搜索关键词' }))

    // 删除第 2 页唯一一条记录（经 ⋮ 更多菜单触发）-> 自动回正至第 1 页（replace: true）
    await user.click(screen.getByRole('button', { name: '更多操作 批量密钥 11' }))
    await user.click(screen.getByRole('button', { name: '删除密钥' }))
    const dialog = screen.getByRole('dialog')
    expect(
      within(dialog).getByText(/即使新建同名应用密钥，也不会继承原密钥的历史图片/),
    ).toBeInTheDocument()
    await user.click(within(dialog).getByRole('button', { name: '确认永久删除' }))

    await waitFor(() => {
      expect(harness.mocks.deleteApiKey).toHaveBeenCalledTimes(1)
      expect(screen.getByText('批量密钥 1')).toBeInTheDocument()
      expect(harness.router.state.location.searchStr).not.toContain('page=2')
    })
  })

  it('A2 & A6: 允许合法 0 版本创建密钥、仅当次展示明文、复制成功/失败、零缓存泄露及 pagehide/BFCache 清理', async () => {
    const user = userEvent.setup()
    const secretPlain = 'sk-live-onetime-secret-alpha-778899'
    const writeText = vi
      .fn<(text: string) => Promise<void>>()
      .mockRejectedValueOnce(new Error('permission denied'))
      .mockResolvedValueOnce(undefined)

    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    })

    const harness = renderKeysHarness({
      listApiKeys: async () => ({
        generation: 0,
        items: SAMPLE_KEYS,
      }),
      createApiKey: async (input) => {
        const created = makeKey({
          id: 'key-created-zero',
          name: input.name ?? '零版本密钥',
          keyPrefix: 'sk-...7788',
        })
        return {
          item: created,
          items: [created, ...SAMPLE_KEYS],
          key: secretPlain,
          generation: 1,
          currentGeneration: 1,
          previousGeneration: 0,
          idempotent: false,
          degraded: false,
        }
      },
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: '新建密钥' })).toBeEnabled()
    })
    // 工具栏不渲染噪声版本标签，使用独立 28px 统计胶囊
    expect(screen.queryByText('版本 #0')).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: '新建密钥' }))
    const nameInput = screen.getByLabelText(/密钥名称/)
    await user.type(nameInput, '零版本新网关')
    await user.click(screen.getByRole('button', { name: '创建并签发密钥' }))

    await waitFor(() => {
      expect(harness.mocks.createApiKey).toHaveBeenCalledTimes(1)
    })
    expect(harness.mocks.createApiKey.mock.calls[0]![0]).toMatchObject({
      name: '零版本新网关',
      expectedGeneration: 0,
      allowedChannels: null,
      allowedRoutes: null,
    })

    // 明文弹窗开启：采用 DawmUI .dk-secret-receipt 单层平铺质感，包含无框琥珀提醒行与只读明文凹槽
    expect(
      document.querySelector('[data-slot="secret-receipt"]'),
    ).not.toBeNull()
    const secretInput = screen.getByLabelText('一次性完整密钥明文') as HTMLInputElement
    expect(secretInput.value).toBe(secretPlain)
    expect(
      screen.getByText(/关闭后无法再次查看完整密钥，若遗失只能通过轮换生成新密钥/),
    ).toBeInTheDocument()

    // 严格核查：QueryClient、localStorage、sessionStorage、URL 绝不含明文
    const cachedData = JSON.stringify(harness.queryClient.getQueryCache().getAll().map((q) => q.state.data))
    expect(cachedData).not.toContain(secretPlain)
    expect(JSON.stringify(window.localStorage)).not.toContain(secretPlain)
    expect(JSON.stringify(window.sessionStorage)).not.toContain(secretPlain)
    expect(harness.router.state.location.href).not.toContain(secretPlain)

    // 第一次复制失败 -> 保持弹窗打开并给出手动复制提示
    await user.click(screen.getByRole('button', { name: '复制完整密钥' }))
    await waitFor(() => {
      expect(
        screen.getByText(/自动复制失败，请手动选中上方密钥复制后再关闭/),
      ).toBeInTheDocument()
    })
    expect(screen.getByLabelText('一次性完整密钥明文')).toBeInTheDocument()

    // 第二次复制成功 -> 给出中性反馈，Toast 不含明文
    await user.click(screen.getByRole('button', { name: '复制完整密钥' }))
    await waitFor(() => {
      expect(screen.getAllByText('已复制到剪贴板').length).toBeGreaterThanOrEqual(1)
    })

    // pagehide 立即清空明文；pageshow(persisted=true) 触发 recheckSession 且绝不复现明文
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    await waitFor(() => {
      expect(
        screen.queryByLabelText('一次性完整密钥明文'),
      ).not.toBeInTheDocument()
    })
    expect(document.body.textContent).not.toContain(secretPlain)

    act(() => {
      window.dispatchEvent(createPageShowEvent(true))
    })
    expect(harness.authCtrl.recheckSession).toHaveBeenCalledTimes(1)
    expect(
      screen.queryByLabelText('一次性完整密钥明文'),
    ).not.toBeInTheDocument()
  })

  it('A2 & A6: 签发成功但返回 key=null 不假报展示明文；迟到/跨代响应丢弃且防重复点击', async () => {
    const user = userEvent.setup()

    // 1. 返回 key === null -> 诚实警告，绝不弹明文弹窗
    const nullKeyHarness = renderKeysHarness({
      createApiKey: async (input) => ({
        item: makeKey({ id: 'key-nokey', name: input.name ?? '无明文密钥' }),
        items: SAMPLE_KEYS,
        key: null,
        generation: 6,
        currentGeneration: 6,
        previousGeneration: 5,
        idempotent: false,
        degraded: false,
      }),
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })

    await user.click(screen.getByRole('button', { name: '新建密钥' }))
    await user.type(screen.getByLabelText(/密钥名称/), '缺明文测试')
    await user.click(screen.getByRole('button', { name: '创建并签发密钥' }))

    await waitFor(() => {
      expect(
        screen.getByText(/密钥已创建，但响应未返回一次性明文/),
      ).toBeInTheDocument()
    })
    expect(
      screen.queryByLabelText('一次性完整密钥明文'),
    ).not.toBeInTheDocument()
    nullKeyHarness.unmount()

    // 2. 防双击 + 跨代迟到响应丢弃明文
    const deferredCreate = createDeferred<ApiKeyMutationResult>()
    const lateSecret = 'sk-live-stale-epoch-secret-000111'
    const lateHarness = renderKeysHarness({
      createApiKey: () => deferredCreate.promise,
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })

    await user.click(screen.getByRole('button', { name: '新建密钥' }))
    await user.type(screen.getByLabelText(/密钥名称/), '迟到响应测试')
    const submitBtn = screen.getByRole('button', { name: '创建并签发密钥' })
    fireEvent.click(submitBtn)
    fireEvent.click(submitBtn)
    expect(lateHarness.mocks.createApiKey).toHaveBeenCalledTimes(1)

    // 会话切代
    act(() => {
      lateHarness.authCtrl.setSession({ sessionEpoch: 2 })
    })

    await act(async () => {
      deferredCreate.resolve({
        item: makeKey({ id: 'key-stale', name: '迟到响应测试' }),
        items: SAMPLE_KEYS,
        key: lateSecret,
        generation: 6,
        currentGeneration: 6,
        previousGeneration: 5,
        idempotent: false,
        degraded: false,
      })
      await Promise.resolve()
    })

    expect(
      screen.queryByLabelText('一次性完整密钥明文'),
    ).not.toBeInTheDocument()
    expect(document.body.textContent).not.toContain(lateSecret)
  })

  it('A3: 渠道三态（历史零授权不误扩权、空勾选阻断）、移除 ChatGPT 同步清线路、IP 逐行校验与显式清空 []', async () => {
    const user = userEvent.setup()
    const harness = renderKeysHarness()

    await waitFor(() => {
      expect(screen.getByText('旧渠道零授权密钥')).toBeInTheDocument()
    })

    // 1. 新建模式选择“指定渠道”但 0 勾选 -> 校验阻断且 0 出站
    await user.click(screen.getByRole('button', { name: '新建密钥' }))
    await user.type(screen.getByLabelText(/密钥名称/), '非法空渠道测试')
    await user.click(screen.getByRole('button', { name: '指定渠道' }))
    await user.click(screen.getByRole('button', { name: '创建并签发密钥' }))

    expect(
      screen.getByText(/请至少选择一个允许渠道，或切换为“全部渠道”/),
    ).toBeInTheDocument()
    expect(harness.mocks.createApiKey).not.toHaveBeenCalled()

    // 测试 IP 逐行校验错误（内部空行、zone、越界前缀、映射 IPv6 <96）
    await user.click(screen.getByRole('button', { name: '全部渠道' }))
    const allowArea = screen.getByLabelText(/IP 允许名单/)
    await user.type(
      allowArea,
      '198.51.100.1\nfe80::1%eth0\n::ffff:192.0.2.1/95',
    )
    await user.click(screen.getByRole('button', { name: '创建并签发密钥' }))
    expect(screen.getByText(/允许名单 第 2 行/)).toBeInTheDocument()
    expect(screen.getByText(/允许名单 第 3 行/)).toBeInTheDocument()
    expect(harness.mocks.createApiKey).not.toHaveBeenCalled()

    // 取消新建并确认丢弃草稿
    await user.click(screen.getByRole('button', { name: '取消' }))
    await user.click(screen.getByRole('button', { name: '放弃并继续' }))

    // 2. 编辑历史零授权密钥（allowedChannels: [], allowedRoutes: ['web'], ipAllow: ['10.0.0.1']）：
    //    仅改名并清空 ipAllow -> 必须省略 allowedChannels 与 allowedRoutes，且显式发送 ipAllow: []
    await user.click(
      screen.getByRole('button', { name: '编辑密钥 旧渠道零授权密钥' }),
    )
    expect(
      screen.getByText(/历史零授权（原授权渠道已全部下线，当前不可调用任何渠道）/),
    ).toBeInTheDocument()
    expect(
      screen.getByText(/黑名单优先；若全局白名单与单密钥白名单均非空/),
    ).toBeInTheDocument()

    const editNameInput = screen.getByLabelText(/密钥名称/)
    await user.clear(editNameInput)
    await user.type(editNameInput, '旧渠道改名')
    const editAllowArea = screen.getByLabelText(/IP 允许名单/)
    await user.clear(editAllowArea)

    await user.click(screen.getByRole('button', { name: '保存修改' }))

    await waitFor(() => {
      expect(harness.mocks.updateApiKey).toHaveBeenCalledTimes(1)
    })
    const [legacyId, legacyPatch] = harness.mocks.updateApiKey.mock.calls[0]!
    expect(legacyId).toBe('key-legacy-03')
    expect(legacyPatch).toEqual({
      name: '旧渠道改名',
      ipAllow: [],
      expectedGeneration: 5,
      idempotencyKey: expect.any(String),
    })
    expect('allowedChannels' in legacyPatch).toBe(false)
    expect('allowedRoutes' in legacyPatch).toBe(false)
    expect('ipDeny' in legacyPatch).toBe(false)
    expect('enabled' in legacyPatch).toBe(false)

    // 3. 编辑含 ChatGPT + codex 线路的密钥，移除 ChatGPT 仅留 Vivify -> 显式发送 allowedRoutes: null
    await user.click(
      screen.getByRole('button', { name: '编辑密钥 设计协作端' }),
    )
    await user.click(screen.getByRole('checkbox', { name: '允许渠道 ChatGPT' }))
    expect(
      screen.getByText(/已移除 ChatGPT 渠道授权，保存时将同步清空原有 ChatGPT 线路限制/),
    ).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '保存修改' }))

    await waitFor(() => {
      expect(harness.mocks.updateApiKey).toHaveBeenCalledTimes(2)
    })
    const [, routeClearPatch] = harness.mocks.updateApiKey.mock.calls[1]!
    expect(routeClearPatch).toEqual({
      allowedChannels: ['vivify'],
      allowedRoutes: null,
      expectedGeneration: 6,
      idempotencyKey: expect.any(String),
    })
  })

  it('A3 & A6: 409 generation_conflict 保留草稿、重读比对并仅重提主动修改字段；不覆盖他人变更；重读失败/目标消失禁重提', async () => {
    const user = userEvent.setup()

    const latestByOtherAdmin = makeKey({
      ...SAMPLE_KEYS[0]!,
      enabled: false,
      ipDeny: ['203.0.113.99'],
    })

    let listCallCount = 0
    let updateCallCount = 0

    const harness = renderKeysHarness({
      listApiKeys: async () => {
        listCallCount += 1
        if (listCallCount === 1) {
          return { generation: 5, items: SAMPLE_KEYS }
        }
        return {
          generation: 6,
          items: [latestByOtherAdmin, SAMPLE_KEYS[1]!, SAMPLE_KEYS[2]!],
        }
      },
      updateApiKey: async (_id, input) => {
        updateCallCount += 1
        if (updateCallCount === 1) {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'generation_conflict',
            message: '版本冲突',
            conflictGeneration: 6,
          })
        }
        const merged = {
          ...latestByOtherAdmin,
          name: input.name ?? latestByOtherAdmin.name,
        }
        return {
          item: merged,
          items: [merged, SAMPLE_KEYS[1]!, SAMPLE_KEYS[2]!],
          key: null,
          generation: 7,
          currentGeneration: 7,
          previousGeneration: 6,
          idempotent: false,
          degraded: false,
        }
      },
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })

    // 管理员 1 仅修改名称（未触碰 enabled 与 ipDeny）
    await user.click(
      screen.getByRole('button', { name: '编辑密钥 生产画图主网关' }),
    )
    const nameInput = screen.getByLabelText(/密钥名称/)
    await user.clear(nameInput)
    await user.type(nameInput, '生产画图主网关-V2')
    await user.click(screen.getByRole('button', { name: '保存修改' }))

    // 弹出冲突差异比对弹窗，展示他人改动与我的待提交修改
    await waitFor(() => {
      expect(screen.getByText('配置版本冲突')).toBeInTheDocument()
      expect(screen.getByText('203.0.113.99')).toBeInTheDocument()
      expect(screen.getByText('生产画图主网关-V2')).toBeInTheDocument()
    })

    // 确认仅重提主动修改 -> 只发 name + expectedGeneration: 6，绝不含他人修改的 ipDeny/enabled
    await user.click(
      screen.getByRole('button', { name: '按最新版本仅重提我的修改' }),
    )

    await waitFor(() => {
      expect(harness.mocks.updateApiKey).toHaveBeenCalledTimes(2)
    })
    const [, secondPatch] = harness.mocks.updateApiKey.mock.calls[1]!
    expect(secondPatch).toEqual({
      name: '生产画图主网关-V2',
      expectedGeneration: 6,
      idempotencyKey: expect.any(String),
    })
    expect('ipDeny' in secondPatch).toBe(false)
    expect('enabled' in secondPatch).toBe(false)

    harness.unmount()

    // 目标在冲突后已消失 -> 禁止重提
    let missingCalls = 0
    renderKeysHarness({
      listApiKeys: async () => {
        missingCalls += 1
        if (missingCalls === 1) {
          return { generation: 5, items: SAMPLE_KEYS }
        }
        return { generation: 6, items: [SAMPLE_KEYS[1]!] }
      },
      updateApiKey: async () => {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: '版本冲突',
        })
      },
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })
    await user.click(
      screen.getByRole('button', { name: '编辑密钥 生产画图主网关' }),
    )
    await user.type(screen.getByLabelText(/密钥名称/), '-X')
    await user.click(screen.getByRole('button', { name: '保存修改' }))

    await waitFor(() => {
      expect(screen.getByText(/在服务端已不存在/)).toBeInTheDocument()
    })
    expect(
      screen.queryByRole('button', { name: '按最新版本仅重提我的修改' }),
    ).not.toBeInTheDocument()
  })

  it('A6: 409 idempotency_conflict、secret_replay_unavailable、outcomeUnknown 与写后重读失败各自准确分流且零自动重放', async () => {
    const user = userEvent.setup()

    // 1. 409 idempotency_conflict（不视作版本冲突，不自动重发）
    const idemHarness = renderKeysHarness({
      createApiKey: async () => {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'idempotency_conflict',
          message: '幂等键冲突',
        })
      },
    })
    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })
    await user.click(screen.getByRole('button', { name: '新建密钥' }))
    await user.type(screen.getByLabelText(/密钥名称/), '幂等冲突测试')
    await user.click(screen.getByRole('button', { name: '创建并签发密钥' }))
    await waitFor(() => {
      expect(
        screen.getByText(/该请求已处理或与此前提交参数不一致/),
      ).toBeInTheDocument()
    })
    expect(idemHarness.mocks.createApiKey).toHaveBeenCalledTimes(1)
    idemHarness.unmount()

    // 2. 409 secret_replay_unavailable（轮换场景，不弹明文窗、自动只读刷新列表）
    const replayHarness = renderKeysHarness({
      rotateApiKey: async () => {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'secret_replay_unavailable',
          message: '一次性明文不可重放',
        })
      },
    })
    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })
    await user.click(
      screen.getByRole('button', { name: '更多操作 生产画图主网关' }),
    )
    await user.click(screen.getByRole('button', { name: '轮换密钥' }))
    await user.click(
      screen.getByRole('button', { name: '确认轮换并签发新密钥' }),
    )
    await waitFor(() => {
      expect(
        screen.getByText(/轮换请求已处理，但一次性明文不可重放/),
      ).toBeInTheDocument()
    })
    expect(replayHarness.mocks.rotateApiKey).toHaveBeenCalledTimes(1)
    expect(
      screen.queryByLabelText('一次性完整密钥明文'),
    ).not.toBeInTheDocument()
    await waitFor(() => {
      expect(replayHarness.mocks.listApiKeys.mock.calls.length).toBeGreaterThanOrEqual(2)
    })
    replayHarness.unmount()

    // 3. outcomeUnknown === true（超时/断连：锁定提交按钮并给出核验提示，零重试）
    const unknownHarness = renderKeysHarness({
      createApiKey: async () => {
        throw new ConsoleServiceError({
          kind: 'network_unknown',
          message: '请求超时',
          outcomeUnknown: true,
        })
      },
    })
    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })
    await user.click(screen.getByRole('button', { name: '新建密钥' }))
    await user.type(screen.getByLabelText(/密钥名称/), '超时未知测试')
    await user.click(screen.getByRole('button', { name: '创建并签发密钥' }))
    await waitFor(() => {
      expect(
        screen.getByText(/无法确认操作是否已在服务端生效/),
      ).toBeInTheDocument()
    })
    expect(
      screen.getByRole('button', { name: '创建并签发密钥' }),
    ).toBeDisabled()
    expect(unknownHarness.mocks.createApiKey).toHaveBeenCalledTimes(1)
    unknownHarness.unmount()

    // 4. 写成功但写后重读失败 -> 非破坏性提示，保留成功态且不重发写请求
    let reloadCount = 0
    const reloadFailHarness = renderKeysHarness({
      listApiKeys: async () => {
        reloadCount += 1
        if (reloadCount === 1) {
          return { generation: 5, items: SAMPLE_KEYS }
        }
        throw new Error('database busy')
      },
    })
    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })
    await user.click(
      screen.getByRole('button', { name: '禁用密钥 生产画图主网关' }),
    )
    await user.click(screen.getByRole('button', { name: '确认禁用' }))

    await waitFor(() => {
      expect(
        screen.getByText(
          /操作已生效，但刷新最新列表与累计用量失败，请稍后手动刷新核实，切勿误判历史用量清零或重复提交/,
        ),
      ).toBeInTheDocument()
    })
    expect(reloadFailHarness.mocks.updateApiKey).toHaveBeenCalledTimes(1)
    expect(reloadFailHarness.mocks.updateApiKey.mock.calls[0]![1]).toEqual({
      enabled: false,
      expectedGeneration: 5,
      idempotencyKey: expect.any(String),
    })
  })

  it('A6 & A8: 未保存守卫（站内关抽屉与路由离页共用确认）、顶层 Esc、缺版本禁写、演示只读及移动端卡片流', async () => {
    const user = userEvent.setup()

    // 1. 脏表单关抽屉与站内导航共用确认；Esc 仅关闭最顶层确认框
    const guardHarness = renderKeysHarness()
    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })
    await user.click(
      screen.getByRole('button', { name: '编辑密钥 生产画图主网关' }),
    )
    await user.type(screen.getByLabelText(/密钥名称/), '-未保存')

    // 触发路由级离页导航（如浏览器后退或侧栏跳转）-> 弹出统一未保存确认
    act(() => {
      void guardHarness.router.navigate({ to: '/other' as never })
    })
    await waitFor(() => {
      expect(screen.getByText('放弃未保存的密钥修改？')).toBeInTheDocument()
    })
    // 按 Esc 仅关闭最顶层确认框，抽屉与草稿仍完好保留
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(
        screen.queryByText('放弃未保存的密钥修改？'),
      ).not.toBeInTheDocument()
    })
    expect(
      (screen.getByLabelText(/密钥名称/) as HTMLInputElement).value,
    ).toBe('生产画图主网关-未保存')

    // 关闭脏抽屉共用同一确认框；取消保稿
    await user.click(screen.getByRole('button', { name: '取消' }))
    await waitFor(() => {
      expect(screen.getByText('放弃未保存的密钥修改？')).toBeInTheDocument()
    })
    await user.click(screen.getByRole('button', { name: '继续编辑' }))
    expect(
      (screen.getByLabelText(/密钥名称/) as HTMLInputElement).value,
    ).toBe('生产画图主网关-未保存')

    // 再次发起路由离开并确认 -> 到达目标页
    act(() => {
      void guardHarness.router.navigate({ to: '/other' as never })
    })
    await waitFor(() => {
      expect(screen.getByText('放弃未保存的密钥修改？')).toBeInTheDocument()
    })
    await user.click(screen.getByRole('button', { name: '放弃并继续' }))
    await waitFor(() => {
      expect(screen.getByText('已离开密钥页面')).toBeInTheDocument()
    })
    guardHarness.unmount()

    // 2. 缺少 generation 时锁定写入操作
    const noGenHarness = renderKeysHarness({
      listApiKeys: async () => ({ generation: null, items: SAMPLE_KEYS }),
    })
    await waitFor(() => {
      expect(
        screen.getByText(/当前密钥列表缺少有效同步版本/),
      ).toBeInTheDocument()
    })
    expect(screen.getByRole('button', { name: '新建密钥' })).toBeDisabled()
    expect(
      screen.getByRole('button', { name: '更多操作 生产画图主网关' }),
    ).toBeDisabled()
    noGenHarness.unmount()

    // 3. 移动端卡片流（<=640px 与短屏 <=400px）且无只读演示横幅
    viewport.setViewport(390, 844)
    const mobileReadOnly = renderKeysHarness({ readOnly: true })
    await waitFor(() => {
      expect(document.querySelectorAll('[data-key-card]').length).toBe(3)
    })
    expect(
      screen.queryByText(/当前数据源仅提供只读展示/),
    ).not.toBeInTheDocument()
    expect(document.querySelector('table')).toBeNull()
    expect(screen.getByRole('button', { name: '新建密钥' })).toBeDisabled()

    // 点击“查看”打开抽屉，只读模式隐藏底栏（无保存按钮、无孤立关闭按钮与“未修改任何字段”）
    await user.click(
      screen.getByRole('button', { name: '查看密钥 生产画图主网关' }),
    )
    expect(screen.getByText('查看应用 API 密钥')).toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '保存修改' }),
    ).not.toBeInTheDocument()
    expect(screen.queryByText('未修改任何字段')).not.toBeInTheDocument()
    mobileReadOnly.unmount()

    // 短横屏（667x320，高 <=400px）也切换为卡片流
    viewport.setViewport(667, 320)
    const shortLandscape = renderKeysHarness()
    await waitFor(() => {
      expect(document.querySelectorAll('[data-key-card]').length).toBe(3)
    })
    expect(document.querySelector('table')).toBeNull()
    shortLandscape.unmount()
  })

  it('A2 & A3 & A8: 轮换完整明文弹窗与归属说明、后台刷新不覆盖打开抽屉基线、IME 合成搜索与抽屉关闭回焦', async () => {
    const user = userEvent.setup()
    let bgCalls = 0
    const harness = renderKeysHarness({
      listApiKeys: async () => {
        bgCalls += 1
        if (bgCalls === 1) {
          return { generation: 5, items: SAMPLE_KEYS }
        }
        return {
          generation: 9,
          items: SAMPLE_KEYS.map((k) =>
            k.id === 'key-prod-01' ? { ...k, name: '后台已更新的名称' } : k,
          ),
        }
      },
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })

    // 1. IME 合成中不提前过滤，compositionEnd 后生效
    const searchBox = screen.getByRole('textbox', { name: '搜索应用密钥' })
    fireEvent.compositionStart(searchBox)
    fireEvent.change(searchBox, { target: { value: 'codex' } })
    expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    fireEvent.compositionEnd(searchBox, { target: { value: 'codex' } })
    expect(screen.queryByText('生产画图主网关')).not.toBeInTheDocument()
    expect(screen.getByText('设计协作端')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '清空搜索关键词' }))

    // 2. 轮换确认框明确说明旧凭据失效与历史图片/用量归属不变，确认后弹出一次性明文并可在关闭后销毁
    await user.click(
      screen.getByRole('button', { name: '更多操作 生产画图主网关' }),
    )
    await user.click(screen.getByRole('button', { name: '轮换密钥' }))
    const confirmDialog = screen.getByRole('dialog')
    expect(
      within(confirmDialog).getByText(/保留归属（新凭据可读历史原图与缩略图）/),
    ).toBeInTheDocument()
    await user.click(
      within(confirmDialog).getByRole('button', { name: '确认轮换并签发新密钥' }),
    )

    await waitFor(() => {
      expect(
        (screen.getByLabelText('一次性完整密钥明文') as HTMLInputElement).value,
      ).toBe('sk-live-rotated-secret-111122223333')
    })
    await user.click(screen.getByRole('button', { name: '我已妥善保存并关闭' }))
    await waitFor(() => {
      expect(
        screen.queryByLabelText('一次性完整密钥明文'),
      ).not.toBeInTheDocument()
    })
    expect(document.body.textContent).not.toContain(
      'sk-live-rotated-secret-111122223333',
    )

    // 3. 打开编辑抽屉后触发后台刷新 -> 绝不覆盖草稿与冻结基线版本，且关闭后焦点回到触发按钮
    const editTrigger = screen.getByRole('button', {
      name: '编辑密钥 后台已更新的名称',
    })
    await user.click(editTrigger)
    const nameInput = screen.getByLabelText(/密钥名称/) as HTMLInputElement
    expect(nameInput.value).toBe('后台已更新的名称')
    await user.type(nameInput, '-我的草稿')

    await act(async () => {
      await harness.queryClient.invalidateQueries({ queryKey: ['api-keys'] })
    })
    expect(
      (screen.getByLabelText(/密钥名称/) as HTMLInputElement).value,
    ).toBe('后台已更新的名称-我的草稿')

    // 放弃并关闭抽屉 -> 焦点恢复至触发按钮
    await user.click(screen.getByRole('button', { name: '取消' }))
    await user.click(screen.getByRole('button', { name: '放弃并继续' }))
    await waitFor(() => {
      expect(document.activeElement).toBe(
        document.querySelector('[data-key-trigger="key-prod-01"]'),
      )
    })
  })

  it('A3 & A6: 409 generation_conflict 重读失败禁重提；新建遇到 409 保留草稿并按最新版本确认重提', async () => {
    const user = userEvent.setup()

    // 1. 编辑 409 且重读失败 -> 禁重提并允许手动再次拉取
    let editReloads = 0
    const reloadFailEdit = renderKeysHarness({
      listApiKeys: async () => {
        editReloads += 1
        if (editReloads === 1) {
          return { generation: 5, items: SAMPLE_KEYS }
        }
        throw new Error('storage read failed')
      },
      updateApiKey: async () => {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: '版本冲突',
        })
      },
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })
    await user.click(
      screen.getByRole('button', { name: '编辑密钥 生产画图主网关' }),
    )
    await user.type(screen.getByLabelText(/密钥名称/), '-冲突')
    await user.click(screen.getByRole('button', { name: '保存修改' }))

    await waitFor(() => {
      expect(
        screen.getByText(/发生版本冲突，但拉取最新密钥列表失败，已安全禁用重提/),
      ).toBeInTheDocument()
    })
    expect(
      screen.queryByRole('button', { name: '按最新版本仅重提我的修改' }),
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: '重新拉取最新版本' }),
    ).toBeInTheDocument()
    reloadFailEdit.unmount()

    // 2. 新建遇到 409 -> 保留草稿、拉取新版本 #8，确认后以 expectedGeneration=8 创建并弹出一次性明文
    let createCalls = 0
    let listCalls = 0
    const createConflict = renderKeysHarness({
      listApiKeys: async () => {
        listCalls += 1
        if (listCalls === 1) {
          return { generation: 5, items: SAMPLE_KEYS }
        }
        return { generation: 8, items: SAMPLE_KEYS }
      },
      createApiKey: async (input) => {
        createCalls += 1
        if (createCalls === 1) {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'generation_conflict',
            message: '版本冲突',
            conflictGeneration: 8,
          })
        }
        const created = makeKey({
          id: 'key-retry-ok',
          name: input.name ?? '重试新建密钥',
        })
        return {
          item: created,
          items: [created, ...SAMPLE_KEYS],
          key: 'sk-live-after-409-create-secret-4455',
          generation: 9,
          currentGeneration: 9,
          previousGeneration: 8,
          idempotent: false,
          degraded: false,
        }
      },
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })
    await user.click(screen.getByRole('button', { name: '新建密钥' }))
    await user.type(screen.getByLabelText(/密钥名称/), '冲突保稿创建')
    await user.click(screen.getByRole('button', { name: '创建并签发密钥' }))

    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: '按最新版本重新提交创建' }),
      ).toBeInTheDocument()
    })
    await user.click(
      screen.getByRole('button', { name: '按最新版本重新提交创建' }),
    )

    await waitFor(() => {
      expect(createConflict.mocks.createApiKey).toHaveBeenCalledTimes(2)
      expect(
        (screen.getByLabelText('一次性完整密钥明文') as HTMLInputElement).value,
      ).toBe('sk-live-after-409-create-secret-4455')
    })
    expect(createConflict.mocks.createApiKey.mock.calls[1]![0]).toMatchObject({
      name: '冲突保稿创建',
      expectedGeneration: 8,
    })
  })

  it('R2-W1 & R2-Nit3: pagehide 释放进行中写锁并同步擦除明文 DOM 输入，同会话 BFCache 恢复后页面仍可写', async () => {
    const user = userEvent.setup()

    // 1. 进行中写请求遭遇 pagehide + 同会话 BFCache 恢复 -> 立即释放 isWriting/writeLocked，后续操作可用
    const deferredCreate = createDeferred<ApiKeyMutationResult>()
    let callIdx = 0
    const harness = renderKeysHarness({
      createApiKey: async (input) => {
        callIdx += 1
        if (callIdx === 1) {
          return deferredCreate.promise
        }
        const created = makeKey({
          id: 'key-after-bfcache',
          name: input.name ?? '恢复后新建',
          keyPrefix: 'sk-...bf01',
        })
        return {
          item: created,
          items: [created, ...SAMPLE_KEYS],
          key: 'sk-live-after-bfcache-secret-1234',
          generation: 6,
          currentGeneration: 6,
          previousGeneration: 5,
          idempotent: false,
          degraded: false,
        }
      },
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })

    // 桌面搜索框完整可见占位符（避免 208px 宽度裁切）
    expect(
      screen.getByRole('textbox', { name: '搜索应用密钥' }),
    ).toHaveAttribute('placeholder', '搜索名称、前缀、ID 或 IP…')

    await user.click(screen.getByRole('button', { name: '新建密钥' }))
    await user.type(screen.getByLabelText(/密钥名称/), '中断前的创建')
    await user.click(screen.getByRole('button', { name: '创建并签发密钥' }))

    expect(harness.mocks.createApiKey).toHaveBeenCalledTimes(1)
    expect(screen.getByRole('button', { name: '提交中…' })).toBeDisabled()

    // 触发 pagehide 与同会话 BFCache 恢复（sessionEpoch 保持 1 且 authenticated=true）
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    act(() => {
      window.dispatchEvent(createPageShowEvent(true))
    })

    // 写锁已释放：提交按钮恢复可点击，可重新提交并在当前会话弹出一次性明文
    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: '创建并签发密钥' }),
      ).not.toBeDisabled()
    })

    await user.click(screen.getByRole('button', { name: '创建并签发密钥' }))
    await waitFor(() => {
      expect(harness.mocks.createApiKey).toHaveBeenCalledTimes(2)
      expect(
        (screen.getByLabelText('一次性完整密钥明文') as HTMLInputElement).value,
      ).toBe('sk-live-after-bfcache-secret-1234')
    })

    // 2. pagehide 同步擦除 #one-time-secret-input 的 DOM .value（先于 React 提交卸载）
    const secretInput = document.getElementById(
      'one-time-secret-input',
    ) as HTMLInputElement
    expect(secretInput).not.toBeNull()
    expect(secretInput.value).toBe('sk-live-after-bfcache-secret-1234')

    let observedDomValueDuringPageHide: string | null = null
    const probeListener = () => {
      observedDomValueDuringPageHide = secretInput.value
    }
    window.addEventListener('pagehide', probeListener)
    try {
      act(() => {
        window.dispatchEvent(new Event('pagehide'))
      })
    } finally {
      window.removeEventListener('pagehide', probeListener)
    }
    expect(observedDomValueDuringPageHide).toBe('')
    expect(
      screen.queryByLabelText('一次性完整密钥明文'),
    ).not.toBeInTheDocument()
  })

  it('R2-W2: 写响应返回零 usageSummary 且写后重读失败时保留既有历史累计统计；陈旧幂等命中不将旧 items 贴上最新版本号', async () => {
    const user = userEvent.setup()

    // 1. 写响应返回全零 usageSummary + 后续 listApiKeys 失败 -> 保留既有非零 310 次统计
    let listCalls1 = 0
    const usageHarness = renderKeysHarness({
      listApiKeys: async () => {
        listCalls1 += 1
        if (listCalls1 === 1) {
          return { generation: 5, items: SAMPLE_KEYS }
        }
        throw new Error('usage summary lookup unavailable')
      },
      updateApiKey: async (_id, input) => ({
        item: {
          ...SAMPLE_KEYS[0]!,
          enabled: input.enabled ?? false,
          usageSummary: { totalCalls: 0, successCalls: 0, failedCalls: 0 },
        },
        items: SAMPLE_KEYS.map((k) =>
          k.id === 'key-prod-01'
            ? {
                ...k,
                enabled: input.enabled ?? false,
                usageSummary: { totalCalls: 0, successCalls: 0, failedCalls: 0 },
              }
            : {
                ...k,
                usageSummary: { totalCalls: 0, successCalls: 0, failedCalls: 0 },
              },
        ),
        key: null,
        generation: 6,
        currentGeneration: 6,
        previousGeneration: 5,
        idempotent: false,
        degraded: false,
      }),
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
      expect(screen.getByText('310 次')).toBeInTheDocument()
    })

    await user.click(
      screen.getByRole('button', { name: '禁用密钥 生产画图主网关' }),
    )
    await user.click(screen.getByRole('button', { name: '确认禁用' }))

    await waitFor(() => {
      expect(
        screen.getByText(/操作已生效，但刷新最新列表与累计用量失败/),
      ).toBeInTheDocument()
    })
    const cachedAfterZero = usageHarness.queryClient.getQueryData<ApiKeyListSnapshot>(
      ['api-keys', 1],
    )
    expect(
      cachedAfterZero?.items.find((k) => k.id === 'key-prod-01')?.usageSummary,
    ).toEqual({ totalCalls: 310, successCalls: 300, failedCalls: 10 })
    expect(screen.getByText('310 次')).toBeInTheDocument()
    expect(screen.queryByText('0 次')).not.toBeInTheDocument()
    usageHarness.unmount()

    // 2. 陈旧幂等命中（idempotent=true 且 generation !== currentGeneration）+ 重读失败：
    //    绝不写入旧 items + currentGeneration 错配缓存，并将缓存 generation 置空锁定写操作
    let listCalls2 = 0
    const staleIdemHarness = renderKeysHarness({
      listApiKeys: async () => {
        listCalls2 += 1
        if (listCalls2 === 1) {
          return { generation: 5, items: SAMPLE_KEYS }
        }
        throw new Error('follow-up read failed')
      },
      updateApiKey: async () => ({
        item: makeKey({ id: 'key-prod-01', name: '陈旧幂等快照名' }),
        items: [makeKey({ id: 'key-prod-01', name: '陈旧幂等快照名' })],
        key: null,
        generation: 5,
        currentGeneration: 9,
        previousGeneration: 4,
        idempotent: true,
        degraded: false,
      }),
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })

    await user.click(
      screen.getByRole('button', { name: '禁用密钥 生产画图主网关' }),
    )
    await user.click(screen.getByRole('button', { name: '确认禁用' }))

    await waitFor(() => {
      expect(
        screen.getByText(/操作已生效，但刷新最新列表与累计用量失败/),
      ).toBeInTheDocument()
      expect(
        screen.getByText(/当前密钥列表缺少有效同步版本/),
      ).toBeInTheDocument()
    })

    const cachedStale =
      staleIdemHarness.queryClient.getQueryData<ApiKeyListSnapshot>([
        'api-keys',
        1,
      ])
    expect(cachedStale?.generation).toBeNull()
    expect(screen.queryByText('陈旧幂等快照名')).not.toBeInTheDocument()
    expect(screen.queryByText('版本 #9')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: '新建密钥' })).toBeDisabled()
  })

  it('R2-Nit1: 冲突重载进行中关闭冲突弹窗后，迟到列表响应绝不重新弹出冲突框', async () => {
    const user = userEvent.setup()
    const deferredReload = createDeferred<ApiKeyListSnapshot>()
    let listCalls = 0

    renderKeysHarness({
      listApiKeys: async () => {
        listCalls += 1
        if (listCalls === 1) {
          return { generation: 5, items: SAMPLE_KEYS }
        }
        return deferredReload.promise
      },
      updateApiKey: async () => {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: '版本冲突',
          conflictGeneration: 6,
        })
      },
    })

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })

    await user.click(
      screen.getByRole('button', { name: '编辑密钥 生产画图主网关' }),
    )
    await user.type(screen.getByLabelText(/密钥名称/), '-迟到测试')
    await user.click(screen.getByRole('button', { name: '保存修改' }))

    // 冲突框进入 reloading 状态
    await waitFor(() => {
      expect(
        screen.getByText(/正在拉取服务端最新密钥版本并比对字段差异/),
      ).toBeInTheDocument()
    })

    // 重载期间按 Esc 关闭冲突框，草稿继续保留
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByText('配置版本冲突')).not.toBeInTheDocument()
    })

    // 迟到的冲突重载响应结算 -> 绝不重新弹出冲突框
    await act(async () => {
      deferredReload.resolve({
        generation: 6,
        items: SAMPLE_KEYS.map((k) =>
          k.id === 'key-prod-01' ? { ...k, enabled: false } : k,
        ),
      })
      await Promise.resolve()
    })

    expect(screen.queryByText('配置版本冲突')).not.toBeInTheDocument()
    expect(
      (screen.getByLabelText(/密钥名称/) as HTMLInputElement).value,
    ).toBe('生产画图主网关-迟到测试')
  })

  it('R2-Nit2: buildConflictDiffRows 在移除 chatgpt 且他人并发设置 codex 时准确预览 allowedRoutes 将被清空', () => {
    const channelLabelMap = buildChannelLabelMap(FALLBACK_CHANNEL_CATALOG)
    const baseItem = makeKey({
      id: 'key-route-diff',
      name: '路由冲突预览密钥',
      allowedChannels: ['chatgpt', 'vivify'],
      allowedRoutes: null,
    })
    const latestItem = makeKey({
      id: 'key-route-diff',
      name: '路由冲突预览密钥',
      allowedChannels: ['chatgpt', 'vivify'],
      allowedRoutes: ['codex'],
    })
    const originalPatch = {
      allowedChannels: ['vivify'],
    }

    const reapplyPatch = buildReapplyPatchForLatest(originalPatch, latestItem)
    expect(reapplyPatch).toEqual({
      allowedChannels: ['vivify'],
      allowedRoutes: null,
    })

    const rows = buildConflictDiffRows(
      baseItem,
      latestItem,
      originalPatch,
      channelLabelMap,
    )
    const routeRow = rows.find((r) => r.field === 'allowedRoutes')
    expect(routeRow).toBeDefined()
    expect(routeRow?.changedByOther).toBe(true)
    expect(routeRow?.serverLatestText).toBe('仅 Codex')
    expect(routeRow?.editedByUser).toBe(true)
    expect(routeRow?.userPendingText).toContain('自动分流')
    expect(routeRow?.userPendingText).toContain('清空线路限制')
  })

  it('DawmUI v4.4: 四象限工具栏（Row1 新建密钥、Row2 独立 StatPills + 视图列显隐）、操作列 ≤3 图标与去套卡抽屉', async () => {
    const user = userEvent.setup()
    const { container } = renderKeysHarness()

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })

    // 1. Row 1 Right (.dk-tb-actions) 承接唯一实心主 CTA「新建密钥」，Row 2 Right (.dk-toolbar-maint) 仅维护簇
    const tbActions = container.querySelector('.dk-tb-actions')
    const tbMaint = container.querySelector('.dk-toolbar-maint')
    expect(tbActions).not.toBeNull()
    expect(tbMaint).not.toBeNull()
    expect(
      within(tbActions as HTMLElement).getByRole('button', { name: '新建密钥' }),
    ).toBeInTheDocument()
    expect(
      within(tbMaint as HTMLElement).queryByRole('button', { name: '新建密钥' }),
    ).not.toBeInTheDocument()
    expect(
      within(tbMaint as HTMLElement).getByRole('button', { name: '刷新密钥列表' }),
    ).toBeInTheDocument()
    expect(
      within(tbMaint as HTMLElement).getByRole('button', { name: '自定义显示列' }),
    ).toBeInTheDocument()

    // 2. Row 2 Left 独立 StatPills（共 3 / 启用 2 / 禁用 1），绝不含噪声「版本 #N」
    const statPills = container.querySelectorAll('.dk-stat-pill')
    expect(statPills).toHaveLength(3)
    expect(statPills[0]?.textContent).toBe('共3')
    expect(statPills[1]?.textContent).toBe('启用2')
    expect(statPills[2]?.textContent).toBe('禁用1')
    expect(container.textContent).not.toContain('版本 #5')

    // 3. 操作列每行严格 3 个图标按钮（编辑 + 启停 + 更多操作），首列配备 MicroCopyButton 原位微复制
    const firstRow = container.querySelector('[data-key-row="key-prod-01"]')
    expect(firstRow).not.toBeNull()
    expect(
      within(firstRow as HTMLElement).getByRole('button', {
        name: '复制密钥 ID key-prod-01',
      }),
    ).toHaveAttribute('data-slot', 'micro-copy-button')
    const actionCell = firstRow?.lastElementChild as HTMLElement
    expect(within(actionCell).getAllByRole('button')).toHaveLength(3)

    // 4. 视图（TableColumnMenu）可隐藏/恢复可选列并持久化到 jm-console:cols:keys
    await user.click(screen.getByRole('button', { name: '自定义显示列' }))
    const colMenu = await screen.findByRole('dialog', { name: '自定义显示列' })
    expect(
      within(colMenu).getByRole('checkbox', { name: '密钥名称 / 前缀' }),
    ).toBeDisabled()
    expect(
      within(colMenu).getByRole('checkbox', { name: '操作' }),
    ).toBeDisabled()

    await user.click(
      within(colMenu).getByRole('checkbox', { name: '单钥 IP 限制' }),
    )
    expect(
      screen.queryByRole('columnheader', { name: '单钥 IP 限制' }),
    ).not.toBeInTheDocument()
    expect(window.localStorage.getItem('jm-console:cols:keys')).toContain(
      '"ip":false',
    )

    await user.click(within(colMenu).getByRole('button', { name: '恢复默认列' }))
    expect(
      screen.getByRole('columnheader', { name: '单钥 IP 限制' }),
    ).toBeInTheDocument()
    expect(window.localStorage.getItem('jm-console:cols:keys')).toBeNull()
    await user.keyboard('{Escape}')

    // 5. KeyFormDrawer 去套卡、换装真版 StretchSwitch、清扫协议术语，并支持 DrawerPagerNav 连续翻阅与脏态守卫
    await user.click(
      screen.getByRole('button', { name: '编辑密钥 生产画图主网关' }),
    )
    const drawer = await screen.findByRole('dialog')
    const statusSwitch = within(drawer).getByRole('switch', {
      name: '密钥启用状态',
    })
    expect(statusSwitch.className).toContain('dk-stretch-sw')
    expect(statusSwitch).toHaveAttribute('aria-checked', 'true')
    // 彻底清扫后端协议废话：不暴露「基线版本 #N」「向后端提交 null」与「口径说明：」说明书文字
    expect(drawer.textContent).not.toContain('基线版本 #')
    expect(drawer.textContent).not.toContain('向后端提交 null')
    expect(drawer.textContent).not.toContain('口径说明：')
    expect(drawer.textContent).not.toContain('当前数据源仅提供只读展示')

    // 本页连续翻阅（干净态直接切往下一条；脏态切条先经离页守卫拦截）
    expect(within(drawer).getByText('1/3')).toBeInTheDocument()
    await user.click(
      within(drawer).getByRole('button', { name: '下一条 (Alt+↓)' }),
    )
    expect(within(drawer).getByText('2/3')).toBeInTheDocument()
    expect(
      (within(drawer).getByLabelText(/密钥名称/) as HTMLInputElement).value,
    ).toBe('设计协作端')

    // 修改开关变为脏态，再点上一条 -> 先弹出未保存守卫确认框
    await user.click(
      within(drawer).getByRole('switch', { name: '密钥启用状态' }),
    )
    await user.click(
      within(drawer).getByRole('button', { name: '上一条 (Alt+↑)' }),
    )
    expect(
      await screen.findByText('放弃未保存的密钥修改？'),
    ).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '继续编辑' }))
    expect(within(drawer).getByText('2/3')).toBeInTheDocument()
    await user.click(
      within(drawer).getByRole('button', { name: '上一条 (Alt+↑)' }),
    )
    await user.click(screen.getByRole('button', { name: '放弃并继续' }))
    expect(within(drawer).getByText('1/3')).toBeInTheDocument()
    await user.keyboard('{Escape}')

    // 6. 空态保留表头并居中渲染 EmptyState variant="table"（零按钮零虚线框），状态下拉传递 data-filtered
    await user.type(
      screen.getByRole('textbox', { name: '搜索应用密钥' }),
      '不存在的密钥关键词',
    )
    expect(await screen.findByText('没有符合条件的密钥')).toBeInTheDocument()
    expect(
      screen.getByRole('columnheader', { name: '密钥名称 / 前缀' }),
    ).toBeInTheDocument()
    const emptyEl = container.querySelector('[data-slot="empty-state"]')
    expect(emptyEl).toHaveAttribute('data-variant', 'table')
    expect(within(emptyEl as HTMLElement).queryAllByRole('button')).toHaveLength(0)
  })

  it('T2-W1: 更多操作 Popover 打开删除/轮换确认框无焦点竞争，取消回焦该行更多操作按钮，删除后安全回退', async () => {
    const user = userEvent.setup()
    renderKeysHarness()

    await waitFor(() => {
      expect(screen.getByText('生产画图主网关')).toBeInTheDocument()
    })

    const moreTriggerProd = document.querySelector<HTMLElement>(
      '[data-key-more-trigger="key-prod-01"]',
    )
    expect(moreTriggerProd).not.toBeNull()

    // 1. 经「更多操作」打开「删除密钥」确认框：焦点留在确认框内（不被 Popover 抢回），点击「取消」精准回焦该行「更多操作」按钮
    await user.click(moreTriggerProd!)
    await user.click(screen.getByRole('button', { name: '删除密钥' }))
    const deleteDialog = await screen.findByRole('dialog')
    expect(within(deleteDialog).getByText('确认永久删除应用密钥')).toBeInTheDocument()
    // 等待宏任务，确认 Popover 关闭不会抢走确认框内焦点
    await new Promise((resolve) => window.setTimeout(resolve, 10))
    expect(deleteDialog.contains(document.activeElement)).toBe(true)

    await user.click(within(deleteDialog).getByRole('button', { name: '取消' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(document.activeElement).toBe(moreTriggerProd)
    })
    expect(document.activeElement).not.toBe(document.body)

    // 2. 经「更多操作」打开「轮换密钥」确认框并按 Esc 取消：同样精准回焦该行「更多操作」按钮
    await user.click(moreTriggerProd!)
    await user.click(screen.getByRole('button', { name: '轮换密钥' }))
    const rotateDialog = await screen.findByRole('dialog')
    expect(within(rotateDialog).getByText('确认轮换应用密钥')).toBeInTheDocument()
    await new Promise((resolve) => window.setTimeout(resolve, 10))
    expect(rotateDialog.contains(document.activeElement)).toBe(true)

    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(document.activeElement).toBe(moreTriggerProd)
    })
    expect(document.activeElement).not.toBe(document.body)

    // 3. 确认永久删除行后原触发按钮被卸载：焦点安全回退至列表页标题（#console-page-heading），绝不落回 body
    const moreTriggerCodex = document.querySelector<HTMLElement>(
      '[data-key-more-trigger="key-codex-02"]',
    )
    expect(moreTriggerCodex).not.toBeNull()
    await user.click(moreTriggerCodex!)
    await user.click(screen.getByRole('button', { name: '删除密钥' }))
    const confirmDeleteDialog = await screen.findByRole('dialog')
    await user.click(
      within(confirmDeleteDialog).getByRole('button', { name: '确认永久删除' }),
    )

    await waitFor(() => {
      expect(screen.queryByText('设计协作端')).not.toBeInTheDocument()
      expect(document.activeElement).toBe(
        document.getElementById('console-page-heading'),
      )
    })
    expect(document.activeElement).not.toBe(document.body)
  })

  it('C03 J07：从行更多操作与密钥详情抽屉触发「修改历史」仅传稳定 key.id，绝不携带明文或前缀并保存返回快照', async () => {
    const user = userEvent.setup()
    clearAllConsoleHandoffsAndReturnState()
    setConsoleHandoffSessionEpochReader(() => 1)
    const onViewKeyHistory = vi.fn()

    renderKeysHarness({ onViewKeyHistory })
    await screen.findByText('生产画图主网关')

    // 1. 从行「更多操作」触发「修改历史」
    const moreTrigger = document.querySelector<HTMLElement>(
      '[data-key-more-trigger="key-prod-01"]',
    )
    expect(moreTrigger).not.toBeNull()
    await user.click(moreTrigger!)
    await user.click(screen.getByRole('button', { name: '修改历史' }))

    expect(onViewKeyHistory).toHaveBeenCalledTimes(1)
    expect(onViewKeyHistory).toHaveBeenCalledWith('key-prod-01')

    const handoff1 = consumeConsoleHandoff(['J07'], { sessionEpoch: 1 })
    expect(handoff1).not.toBeNull()
    expect(handoff1?.payload).toEqual({
      flowId: 'J07',
      targetType: 'api_key',
      targetId: 'key-prod-01',
    })
    expect(JSON.stringify(handoff1)).not.toContain('sk-...a1b2')
    const snap1 = consumeConsoleReturnSnapshot('/keys', { sessionEpoch: 1 })
    expect(snap1).not.toBeNull()

    // 2. 从密钥详情抽屉内触发「修改历史」
    await user.click(
      screen.getByRole('button', { name: '编辑密钥 设计协作端' }),
    )
    const drawer = await screen.findByRole('dialog')
    await user.click(within(drawer).getByRole('button', { name: '修改历史' }))

    expect(onViewKeyHistory).toHaveBeenCalledTimes(2)
    expect(onViewKeyHistory).toHaveBeenLastCalledWith('key-codex-02')

    const handoff2 = consumeConsoleHandoff(['J07'], { sessionEpoch: 1 })
    expect(handoff2?.payload).toEqual({
      flowId: 'J07',
      targetType: 'api_key',
      targetId: 'key-codex-02',
    })
    expect(JSON.stringify(handoff2)).not.toContain('sk-...c3d4')
    clearAllConsoleHandoffsAndReturnState()
  })

  it('C03 W1：J07 离开与返回 /keys 精准读写 [data-slot="table-scroll"]（不误选侧栏 .console-scroll），等待目标分页落地后恢复滚动位与触发行焦点', async () => {
    const user = userEvent.setup()
    clearAllConsoleHandoffsAndReturnState()
    setConsoleHandoffSessionEpochReader(() => 1)

    const twelveKeys: ApiKeyRecord[] = Array.from({ length: 12 }, (_, idx) =>
      makeKey({
        id: `key-page-item-${idx + 1}`,
        name: `分页密钥 ${idx + 1}`,
        keyPrefix: `sk-...p${String(idx + 1).padStart(2, '0')}`,
        enabled: true,
      }),
    )

    // 模拟先于表格挂载的左侧导航栏 .console-scroll
    const sidebarNav = document.createElement('nav')
    sidebarNav.className = 'console-scroll'
    sidebarNav.scrollTop = 999
    document.body.prepend(sidebarNav)

    const onViewKeyHistory = vi.fn()
    const firstVisit = renderKeysHarness({
      initialPath: '/keys?status=enabled&page=2&page_size=10',
      listApiKeys: async () => ({ generation: 8, items: twelveKeys }),
      onViewKeyHistory,
    })

    await screen.findByText('分页密钥 11')
    const firstTableScroll = document.querySelector<HTMLElement>(
      '[data-slot="table-scroll"]',
    )
    expect(firstTableScroll).not.toBeNull()
    firstTableScroll!.scrollTop = 260

    // 从第 2 页行「更多操作」触发 J07
    const moreTrigger = document.querySelector<HTMLElement>(
      '[data-key-more-trigger="key-page-item-11"]',
    )
    expect(moreTrigger).not.toBeNull()
    await user.click(moreTrigger!)
    await user.click(screen.getByRole('button', { name: '修改历史' }))
    expect(onViewKeyHistory).toHaveBeenCalledWith('key-page-item-11')

    firstVisit.unmount()
    sidebarNav.scrollTop = 0

    // 返回裸 /keys：等待 status=enabled + page=2 + 数据就绪后再恢复 [data-slot="table-scroll"].scrollTop 与行按钮焦点
    const secondVisit = renderKeysHarness({
      initialPath: '/keys',
      listApiKeys: async () => ({ generation: 8, items: twelveKeys }),
      onViewKeyHistory,
    })

    await screen.findByText('分页密钥 11')
    const restoredTableScroll = document.querySelector<HTMLElement>(
      '[data-slot="table-scroll"]',
    )
    expect(restoredTableScroll).not.toBeNull()
    const expectedTrigger = document.querySelector<HTMLElement>(
      '[data-return-focus-id="key-history-trigger:key-page-item-11"]',
    )
    expect(expectedTrigger).not.toBeNull()

    await waitFor(() => {
      expect(restoredTableScroll!.scrollTop).toBe(260)
      expect(document.activeElement).toBe(expectedTrigger)
    })
    expect(sidebarNav.scrollTop).toBe(0)

    secondVisit.unmount()
    sidebarNav.remove()
    clearAllConsoleHandoffsAndReturnState()
  })

  it('C04 · J06：密钥行菜单「查看请求」仅发布稳定 keyId 交接跳往 /logs，绝不传明文 Key', async () => {
    clearAllConsoleHandoffsAndReturnState()
    const user = userEvent.setup()
    const onViewKeyCalls = vi.fn()
    const view = renderKeysHarness({
      initialPath: '/keys?page_size=10',
      onViewKeyCalls,
    })

    await screen.findByText('生产画图主网关')
    const moreTrigger = document.querySelector<HTMLElement>(
      '[data-key-more-trigger="key-prod-01"]',
    )
    expect(moreTrigger).not.toBeNull()
    await user.click(moreTrigger!)
    await user.click(screen.getByRole('button', { name: '查看请求' }))

    expect(onViewKeyCalls).toHaveBeenCalledWith('key-prod-01')
    const handoff = consumeConsoleHandoff(['J06'], { sessionEpoch: 1 })
    expect(handoff?.payload).toEqual({
      flowId: 'J06',
      keyId: 'key-prod-01',
    })
    expect(JSON.stringify(handoff)).not.toContain('sk-live')
    view.unmount()
    clearAllConsoleHandoffsAndReturnState()
  })
})

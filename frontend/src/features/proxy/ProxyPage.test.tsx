import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  Link,
  Outlet,
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  type AnyRouter,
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
import { describe, expect, it, vi } from 'vitest'
import {
  ConsoleServiceError,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type ProxyAggregateSnapshot,
  type ProxyGroupDeleteResult,
  type ProxyGroupRecord,
  type ProxyGroupSaveInput,
  type ProxyGroupSaveResult,
  type ProxyGroupsListSnapshot,
  type ProxyProfileDeleteResult,
  type ProxyProfileRecord,
  type ProxyProfileSaveInput,
  type ProxyProfileSaveResult,
  type ProxyProfilesListSnapshot,
  type ProxyRuntimeSnapshot,
  type ProxySettingsSnapshot,
  type ProxySettingsUpdateInput,
  type ProxySettingsUpdateResult,
} from '@/contracts/console'
import {
  ConsoleServicesProvider,
  type ConsoleServices,
} from '@/contracts/context'
import { TooltipProvider } from '@/components/ui/tooltip'
import { runWithForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { ProxyPage } from './ProxyPage'
import {
  MASKED_URL_VALIDATION_ERROR,
  buildEgressDeltaPatch,
  maskProxyUrlForDisplay,
  parseStrictConcurrencyLimit,
  verifyProxySettingsReadBack,
} from './proxyHelpers'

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

function createPageShowEvent(persisted: boolean): Event {
  const event = new Event('pageshow')
  Object.defineProperty(event, 'persisted', {
    value: persisted,
    configurable: true,
  })
  return event
}

function createMockAuth(initialOverrides?: Partial<AuthSession>) {
  const listeners = new Set<() => void>()
  let session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 1,
    displayName: '管理员',
    version: '1.0.0',
    setup: { state: 'installed', database: null },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
    ...initialOverrides,
  }

  const recheckSession = vi.fn(async () => session)

  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    initialize: vi.fn(async () => session),
    recheckSetup: vi.fn(async () => session),
    recheckSession,
    login: vi.fn(async () => session),
    logout: vi.fn(async () => ({ status: 'logged_out' as const })),
  }

  const updateSession = (patch: Partial<AuthSession>) => {
    session = { ...session, ...patch }
    for (const listener of listeners) {
      listener()
    }
  }

  return { auth, updateSession, recheckSession }
}

function makeDefaultSettings(
  overrides?: Partial<ProxySettingsSnapshot>,
): ProxySettingsSnapshot {
  return {
    proxy: '',
    fallbackProxy: '',
    hasProxy: false,
    hasFallbackProxy: false,
    legacyBasicProxy: '',
    proxyRuntime: null,
    generation: 5,
    ...overrides,
  }
}

function makeDefaultGroups(
  overrides?: Partial<ProxyGroupsListSnapshot>,
): ProxyGroupsListSnapshot {
  return {
    generation: 2,
    groups: [
      {
        id: 'egress-window',
        name: '时间窗出口组',
        strategy: 'time_window',
        rotationIntervalMinutes: 15,
        enabled: true,
        notes: '保留轮换策略备注',
        nodes: [
          {
            id: 'node-masked',
            name: '带口令节点',
            url: 'http://[REDACTED]@proxy-a.example.com:8080',
            enabled: true,
            imageConcurrencyLimit: 30,
            notes: '主力节点',
          },
          {
            id: 'node-unlimited',
            name: '不限并发节点',
            url: 'socks5h://proxy-b.example.com:1080',
            enabled: false,
            imageConcurrencyLimit: 0,
            notes: '0 不限',
          },
        ],
      },
    ],
    ...overrides,
  }
}

function makeDefaultProfiles(
  overrides?: Partial<ProxyProfilesListSnapshot>,
): ProxyProfilesListSnapshot {
  return {
    generation: 2,
    profiles: [
      {
        id: 'legacy-corp',
        name: '历史公司出口',
        proxy: 'http://[REDACTED]@corp.example.com:3128',
        noProxy: 'localhost,127.0.0.1',
        enabled: true,
        notes: '保留 profile 引用',
      },
    ],
    ...overrides,
  }
}

function makeDefaultAggregate(
  overrides?: Partial<ProxyAggregateSnapshot>,
): ProxyAggregateSnapshot {
  return {
    defaultRef: '',
    fallbackRef: '',
    hasDefaultProxy: false,
    hasFallbackProxy: false,
    groups: [
      {
        id: 'egress-window',
        name: '时间窗出口组',
        enabled: true,
        strategy: 'time_window',
        rotationIntervalMinutes: 15,
        notes: '保留轮换策略备注',
        nodes: [
          {
            id: 'node-masked',
            name: '带口令节点',
            enabled: true,
            hasUrl: true,
            maskedUrl: 'http://[REDACTED]@proxy-a.example.com:8080',
            imageConcurrencyLimit: 30,
            lastLatencyMs: 120,
            failCount: 0,
            lastError: null,
            lastCheckedAt: null,
            lastErrorAt: null,
            cooldownUntil: null,
          },
        ],
      },
    ],
    namedProfiles: [
      {
        id: 'legacy-corp',
        name: '历史公司出口',
        enabled: true,
        hasProxy: true,
        maskedUrl: 'http://[REDACTED]@corp.example.com:3128',
        notes: '保留 profile 引用',
      },
    ],
    accountGroups: [],
    runtime: {
      enabled: false,
      egressMode: 'direct',
      hasProxy: false,
      maskedProxyUrl: '',
      hasResourceProxy: false,
      maskedResourceProxyUrl: '',
      skipSslVerify: false,
      resetSessionStatusCodes: [403],
      clearance: {
        enabled: false,
        mode: 'none',
        hasCfClearance: false,
        hasCfCookies: false,
        hasFlaresolverrUrl: false,
        hasUserAgent: false,
        refreshInterval: 0,
        timeoutSec: 30,
      },
    },
    ...overrides,
  }
}

function makeDefaultRuntime(
  overrides?: Partial<ProxyRuntimeSnapshot>,
): ProxyRuntimeSnapshot {
  return {
    runtime: makeDefaultAggregate().runtime,
    status: {
      enabled: false,
      egressMode: 'direct',
      egressKey: 'direct',
      egressLabel: '直连',
      proxySource: 'default',
      hasProxy: false,
      imageConcurrencyLimit: 30,
      skipSslVerify: false,
      clearanceEnabled: false,
      clearanceMode: 'none',
      hasClearanceBundle: false,
      cachedClearanceHosts: [],
    },
    ...overrides,
  }
}

interface HarnessOptions {
  readOnlyDataSource?: boolean
  settings?: ProxySettingsSnapshot
  groups?: ProxyGroupsListSnapshot
  profiles?: ProxyProfilesListSnapshot
  aggregate?: ProxyAggregateSnapshot
  runtime?: ProxyRuntimeSnapshot
  overrides?: Partial<ConsoleDataSource>
}

function renderProxyHarness(options?: HarnessOptions) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  })

  const { auth, updateSession, recheckSession } = createMockAuth()

  let currentSettings = options?.settings ?? makeDefaultSettings()
  let currentGroups = options?.groups ?? makeDefaultGroups()
  let currentProfiles = options?.profiles ?? makeDefaultProfiles()
  const currentAggregate = options?.aggregate ?? makeDefaultAggregate()
  const currentRuntime = options?.runtime ?? makeDefaultRuntime()

  const getProxySettings = vi.fn(async () => currentSettings)
  const listProxyGroups = vi.fn(async () => currentGroups)
  const listProxyProfiles = vi.fn(async () => currentProfiles)
  const getProxyAggregate = vi.fn(async () => currentAggregate)
  const getProxyRuntime = vi.fn(async () => currentRuntime)

  const updateProxySettings = vi.fn(
    async (
      input: ProxySettingsUpdateInput,
    ): Promise<ProxySettingsUpdateResult> => {
      const prevGen = currentSettings.generation ?? 0
      const nextGen = prevGen + 1
      const nextProxy =
        input.proxy !== undefined
          ? maskProxyUrlForDisplay(input.proxy)
          : currentSettings.proxy
      const nextFallback =
        input.fallbackProxy !== undefined
          ? maskProxyUrlForDisplay(input.fallbackProxy)
          : currentSettings.fallbackProxy
      currentSettings = {
        ...currentSettings,
        proxy: nextProxy,
        fallbackProxy: nextFallback,
        hasProxy: nextProxy.length > 0,
        hasFallbackProxy: nextFallback.length > 0,
        generation: nextGen,
      }
      return {
        proxy: currentSettings.proxy,
        fallbackProxy: currentSettings.fallbackProxy,
        hasProxy: currentSettings.hasProxy,
        hasFallbackProxy: currentSettings.hasFallbackProxy,
        legacyBasicProxy: currentSettings.legacyBasicProxy,
        proxyRuntime: currentSettings.proxyRuntime,
        generation: nextGen,
        previousGeneration: prevGen,
        applyMode: 'hot',
        idempotent: false,
        degraded: false,
      }
    },
  )

  const saveProxyGroup = vi.fn(
    async (input: ProxyGroupSaveInput): Promise<ProxyGroupSaveResult> => {
      const prevGen = currentGroups.generation ?? 0
      const nextGen = prevGen + 1
      const savedGroup: ProxyGroupRecord = {
        id: input.id || 'created-group',
        name: input.name,
        strategy: input.strategy,
        rotationIntervalMinutes: input.rotationIntervalMinutes,
        enabled: input.enabled,
        notes: input.notes,
        nodes: input.nodes.map((n, idx) => ({
          id: n.id || `node-${idx + 1}`,
          name: n.name || `node-${idx + 1}`,
          url: maskProxyUrlForDisplay(n.url),
          enabled: n.enabled,
          imageConcurrencyLimit: n.imageConcurrencyLimit,
          notes: n.notes || '',
        })),
      }
      const nextList = [
        ...currentGroups.groups.filter((g) => g.id !== savedGroup.id),
        savedGroup,
      ]
      currentGroups = { groups: nextList, generation: nextGen }
      currentProfiles = { ...currentProfiles, generation: nextGen }
      return {
        group: savedGroup,
        groups: nextList,
        profiles: currentProfiles.profiles,
        generation: nextGen,
        previousGeneration: prevGen,
        idempotent: false,
        degraded: false,
      }
    },
  )

  const deleteProxyGroup = vi.fn(
    async (
      groupId: string,
      _input: { expectedGeneration: number; idempotencyKey?: string },
    ): Promise<ProxyGroupDeleteResult> => {
      const prevGen = currentGroups.generation ?? 0
      const nextGen = prevGen + 1
      const nextList = currentGroups.groups.filter((g) => g.id !== groupId)
      currentGroups = { groups: nextList, generation: nextGen }
      currentProfiles = { ...currentProfiles, generation: nextGen }
      return {
        deleted: groupId,
        groups: nextList,
        profiles: currentProfiles.profiles,
        generation: nextGen,
        previousGeneration: prevGen,
        idempotent: false,
        degraded: false,
      }
    },
  )

  const saveProxyProfile = vi.fn(
    async (input: ProxyProfileSaveInput): Promise<ProxyProfileSaveResult> => {
      const prevGen = currentProfiles.generation ?? 0
      const nextGen = prevGen + 1
      const savedProfile: ProxyProfileRecord = {
        id: input.id || 'created-profile',
        name: input.name,
        proxy: maskProxyUrlForDisplay(input.proxy),
        noProxy: input.noProxy || '',
        enabled: input.enabled,
        notes: input.notes || '',
      }
      const nextList = [
        ...currentProfiles.profiles.filter((p) => p.id !== savedProfile.id),
        savedProfile,
      ]
      currentProfiles = { profiles: nextList, generation: nextGen }
      currentGroups = { ...currentGroups, generation: nextGen }
      return {
        profile: savedProfile,
        profiles: nextList,
        groups: currentGroups.groups,
        generation: nextGen,
        previousGeneration: prevGen,
        idempotent: false,
        degraded: false,
      }
    },
  )

  const deleteProxyProfile = vi.fn(
    async (
      profileId: string,
      _input: { expectedGeneration: number; idempotencyKey?: string },
    ): Promise<ProxyProfileDeleteResult> => {
      const prevGen = currentProfiles.generation ?? 0
      const nextGen = prevGen + 1
      const nextList = currentProfiles.profiles.filter(
        (p) => p.id !== profileId,
      )
      currentProfiles = { profiles: nextList, generation: nextGen }
      currentGroups = { ...currentGroups, generation: nextGen }
      return {
        deleted: profileId,
        profiles: nextList,
        groups: currentGroups.groups,
        generation: nextGen,
        previousGeneration: prevGen,
        idempotent: false,
        degraded: false,
      }
    },
  )

  const readOnlyDataSource = options?.readOnlyDataSource === true

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    getProxySettings,
    listProxyGroups,
    listProxyProfiles,
    getProxyAggregate,
    getProxyRuntime,
    ...(readOnlyDataSource
      ? {}
      : {
          updateProxySettings,
          saveProxyGroup,
          deleteProxyGroup,
          saveProxyProfile,
          deleteProxyProfile,
        }),
    ...options?.overrides,
  }

  const services: ConsoleServices = { auth, dataSource }

  const rootRoute = createRootRoute({
    component: () => (
      <QueryClientProvider client={queryClient}>
        <ConsoleServicesProvider value={services}>
          <TooltipProvider>
            <h1 id="console-page-heading" tabIndex={-1}>
              代理管理
            </h1>
            <nav>
              <Link to={'/other' as never}>前往其他页</Link>
            </nav>
            <Outlet />
          </TooltipProvider>
        </ConsoleServicesProvider>
      </QueryClientProvider>
    ),
  })
  const proxyRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/proxy',
    component: ProxyPage,
  })
  const otherRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/other',
    component: () => <div>已离开代理管理页</div>,
  })

  const router = createRouter({
    routeTree: rootRoute.addChildren([proxyRoute, otherRoute]),
    history: createMemoryHistory({ initialEntries: ['/proxy'] }),
    defaultPreload: false,
  })

  const view = render(<RouterProvider router={router as AnyRouter as never} />)

  return {
    ...view,
    router,
    queryClient,
    auth,
    updateSession,
    recheckSession,
    setServerSettings: (next: ProxySettingsSnapshot) => {
      currentSettings = next
    },
    setServerGroups: (next: ProxyGroupsListSnapshot) => {
      currentGroups = next
    },
    setServerProfiles: (next: ProxyProfilesListSnapshot) => {
      currentProfiles = next
    },
    spies: {
      getProxySettings,
      updateProxySettings,
      listProxyGroups,
      saveProxyGroup,
      deleteProxyGroup,
      listProxyProfiles,
      saveProxyProfile,
      deleteProxyProfile,
      getProxyAggregate,
      getProxyRuntime,
    },
  }
}

async function openMoreMenuAndDelete(
  user: ReturnType<typeof userEvent.setup>,
  moreButtonName: string,
  deleteItemName: string,
) {
  await user.click(screen.getByRole('button', { name: moreButtonName }))
  const deleteItem = await screen.findByRole('button', {
    name: deleteItemName,
  })
  await user.click(deleteItem)
}

async function selectRadixOption(
  user: ReturnType<typeof userEvent.setup>,
  triggerLabel: string,
  optionName: string | RegExp,
) {
  const trigger = screen.getByRole('combobox', { name: triggerLabel })
  await user.click(trigger)
  const option = await screen.findByRole('option', { name: optionName })
  await user.click(option)
}

async function switchProxyListTab(
  user: ReturnType<typeof userEvent.setup>,
  tab: 'groups' | 'profiles',
) {
  const seg = screen.getByRole('group', { name: '代理列表分类' })
  const pattern = tab === 'groups' ? /^代理组与节点/ : /^命名代理配置/
  await user.click(within(seg).getByRole('button', { name: pattern }))
}

describe('proxyHelpers pure validations', () => {
  it('并发上限严格校验 0–10000（拒绝负数、小数、超上限、非数字与空串）', () => {
    expect(parseStrictConcurrencyLimit('0')).toEqual({ ok: true, value: 0 })
    expect(parseStrictConcurrencyLimit('30')).toEqual({ ok: true, value: 30 })
    expect(parseStrictConcurrencyLimit('10000')).toEqual({
      ok: true,
      value: 10000,
    })
    expect(parseStrictConcurrencyLimit('-1').ok).toBe(false)
    expect(parseStrictConcurrencyLimit('1.5').ok).toBe(false)
    expect(parseStrictConcurrencyLimit('10001').ok).toBe(false)
    expect(parseStrictConcurrencyLimit('abc').ok).toBe(false)
    expect(parseStrictConcurrencyLimit('').ok).toBe(false)
  })

  it('出口差量构建严禁将未改的原始空默认出口写成 direct，且保护未改遮罩值', () => {
    const base = makeDefaultSettings({
      proxy: '',
      fallbackProxy: '',
    })
    const res = buildEgressDeltaPatch(base, {
      defaultEgress: { mode: 'unset', groupId: '', profileId: '', customUrl: '' },
      fallbackEgress: {
        mode: 'direct',
        groupId: '',
        profileId: '',
        customUrl: '',
      },
    })
    expect(res.ok).toBe(true)
    expect(res.patch).toEqual({ fallbackProxy: 'direct' })
    expect(res.patch.proxy).toBeUndefined()

    const maskedBase = makeDefaultSettings({
      proxy: 'http://[REDACTED]@proxy.example.com:8080',
      fallbackProxy: '',
    })
    const untouchedMasked = buildEgressDeltaPatch(maskedBase, {
      defaultEgress: {
        mode: 'custom',
        groupId: '',
        profileId: '',
        customUrl: 'http://[REDACTED]@proxy.example.com:8080',
      },
      fallbackEgress: {
        mode: 'direct',
        groupId: '',
        profileId: '',
        customUrl: '',
      },
    })
    expect(untouchedMasked.ok).toBe(true)
    expect(untouchedMasked.patch).toEqual({ fallbackProxy: 'direct' })

    const partialMasked = buildEgressDeltaPatch(maskedBase, {
      defaultEgress: {
        mode: 'custom',
        groupId: '',
        profileId: '',
        customUrl: 'http://[REDACTED]@other.example.com:8080',
      },
      fallbackEgress: {
        mode: 'disabled',
        groupId: '',
        profileId: '',
        customUrl: '',
      },
    })
    expect(partialMasked.ok).toBe(false)
    expect(partialMasked.errors.proxy).toBe(MASKED_URL_VALIDATION_ERROR)
  })

  it('HTTP 200 回读核对可识别非敏感字段未生效与凭据不回显诚实提示', () => {
    const base = makeDefaultSettings({
      proxy: '',
      fallbackProxy: '',
      generation: 3,
    })
    const writeResult: ProxySettingsUpdateResult = {
      proxy: '',
      fallbackProxy: '',
      hasProxy: false,
      hasFallbackProxy: false,
      legacyBasicProxy: '',
      proxyRuntime: null,
      generation: 4,
      previousGeneration: 3,
      applyMode: 'hot',
      idempotent: false,
      degraded: false,
    }
    const mismatch = verifyProxySettingsReadBack(
      { proxy: 'direct' },
      base,
      writeResult,
      { ...base, proxy: '', generation: 4 },
    )
    expect(mismatch.verified).toBe(false)
    expect(mismatch.mismatchedFields).toContain('默认出口')

    const credWrite = verifyProxySettingsReadBack(
      { proxy: 'http://alice:secret@proxy.example.com:8080' },
      base,
      { ...writeResult, proxy: 'http://[REDACTED]@proxy.example.com:8080' },
      {
        ...base,
        proxy: 'http://[REDACTED]@proxy.example.com:8080',
        generation: 4,
      },
    )
    expect(credWrite.verified).toBe(true)
    expect(credWrite.hasCredentials).toBe(true)
    expect(credWrite.message).toContain('凭据本身不回显')
  })
})

describe('ProxyPage', () => {
  it('方案 A：全宽左对齐 + 顶部紧凑出口卡（2 列并排+卡头 StatPills）+ 下方 2-Tab 唯一主列表卡，缺写方法时禁用写控件', async () => {
    const user = userEvent.setup()
    const { container, spies } = renderProxyHarness({
      readOnlyDataSource: true,
    })

    await screen.findByText('时间窗出口组')
    expect(
      screen.getByRole('heading', { name: '默认与备用出口配置', level: 2 }),
    ).toBeInTheDocument()
    // 彻底移除演示/只读预览横幅、顶部裸飘状态操作栏、4 格运行态条与孤立 InfoTip
    expect(screen.queryByText(/只读预览模式/)).not.toBeInTheDocument()
    expect(
      screen.queryByLabelText('代理状态摘要与操作栏'),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByLabelText('代理运行态只读状态条'),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '出口配置说明' }),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '备用出口说明' }),
    ).not.toBeInTheDocument()

    // 修复中轴错位：全宽左对齐，不再使用 max-w-[920px] mx-auto 居中容器
    const workspace = screen.getByLabelText('代理管理工作区')
    expect(workspace.className).not.toContain('max-w-[920px]')
    expect(workspace.className).not.toContain('mx-auto')

    // 清理底层 JSON/协议字段名与内部实现话术
    expect(screen.queryByText(/（proxy）/)).not.toBeInTheDocument()
    expect(screen.queryByText(/（fallback_proxy）/)).not.toBeInTheDocument()
    expect(screen.queryByText(/profile:legacy-corp/)).not.toBeInTheDocument()
    expect(screen.queryByText(/no_proxy:/)).not.toBeInTheDocument()
    expect(screen.queryByText(/按完整代理组原子维护/)).not.toBeInTheDocument()

    // 上半部卡头右侧紧凑只读 StatPills（当前生效 / 参考并发 / 代理池）
    const statGroup = screen.getByRole('group', { name: '代理状态汇总' })
    expect(within(statGroup).getByText('当前生效')).toBeInTheDocument()
    expect(within(statGroup).getByText('直连')).toBeInTheDocument()
    expect(within(statGroup).getByText('参考并发')).toBeInTheDocument()
    expect(within(statGroup).getByText('30 并发')).toBeInTheDocument()
    expect(within(statGroup).getByText('代理池')).toBeInTheDocument()
    expect(within(statGroup).getByText('1 组 · 1 命名')).toBeInTheDocument()
    expect(statGroup.querySelectorAll('.font-mono-tech').length).toBe(0)

    // 出口表单采用 2 列并排网格（grid-cols-1 lg:grid-cols-2）
    const egressForm = screen.getByRole('form', {
      name: '默认与备用出口设置表单',
    })
    expect(egressForm.querySelector('.lg\\:grid-cols-2')).not.toBeNull()

    // 下半部唯一主列表卡：左侧 .dk-seg 2-Tab 分段切换，右侧仅放当前 Tab 主按钮 + 刷新图标
    const listSeg = screen.getByRole('group', { name: '代理列表分类' })
    expect(listSeg).toHaveAttribute('data-slot', 'segmented-control')
    expect(
      within(listSeg).getByRole('button', { name: '代理组与节点 1' }),
    ).toHaveAttribute('aria-pressed', 'true')
    expect(
      within(listSeg).getByRole('button', { name: '命名代理配置 1' }),
    ).toHaveAttribute('aria-pressed', 'false')

    expect(
      screen.getByRole('button', { name: '刷新代理配置' }),
    ).toHaveAttribute('data-slot', 'refresh-icon-button')
    expect(
      screen.getByRole('button', { name: /新建代理组/ }),
    ).toBeDisabled()
    expect(
      screen.queryByRole('button', { name: /新建命名配置/ }),
    ).not.toBeInTheDocument()

    // 反嵌套结构断言：代理组列表与节点子清单均无嵌套圆角边框盒与粉红 destructive 按钮墙
    const groupsList = screen.getByRole('list', { name: '代理组列表' })
    expect(groupsList.classList.contains('rounded-xl')).toBe(false)
    expect(groupsList.classList.contains('border')).toBe(false)
    expect(groupsList.querySelector('.rounded-lg.border')).toBeNull()
    expect(groupsList.querySelector('[data-variant="destructive"]')).toBeNull()

    // 零可见原生 <select>（Radix Select 仅在 <form> 内挂 aria-hidden 隐藏桥接节点）
    expect(
      container.querySelectorAll('select:not([aria-hidden="true"])').length,
    ).toBe(0)
    expect(
      screen.getByRole('combobox', { name: '默认出口模式' }),
    ).toBeDisabled()
    expect(
      screen.getByRole('combobox', { name: '备用出口模式' }),
    ).toBeDisabled()

    // 无未保存改动时不挂载底部 DirtySaveBar
    expect(
      screen.queryByRole('button', { name: /保存出口配置/ }),
    ).not.toBeInTheDocument()

    // 代理组 Tab 全部写入口安全禁用
    expect(
      screen.getByRole('switch', { name: /停用代理组 时间窗出口组/ }),
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: /编辑代理组 时间窗出口组/ }),
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: /代理组 时间窗出口组 更多操作/ }),
    ).toBeDisabled()

    // 切换至「命名代理配置」Tab：主按钮切为「新建命名配置」且禁用，展示命名配置列表
    await switchProxyListTab(user, 'profiles')
    expect(
      screen.queryByRole('button', { name: /新建代理组/ }),
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: /新建命名配置/ }),
    ).toBeDisabled()

    const profilesList = screen.getByRole('list', { name: '命名代理配置列表' })
    expect(profilesList.classList.contains('rounded-xl')).toBe(false)
    expect(profilesList.classList.contains('border')).toBe(false)
    expect(
      profilesList.querySelector('[data-variant="destructive"]'),
    ).toBeNull()
    expect(
      screen.getByRole('switch', { name: /停用命名配置 历史公司出口/ }),
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: /编辑命名配置 历史公司出口/ }),
    ).toBeDisabled()

    expect(spies.updateProxySettings).not.toHaveBeenCalled()
    expect(spies.saveProxyGroup).not.toHaveBeenCalled()
    expect(spies.deleteProxyGroup).not.toHaveBeenCalled()
  })

  it('双版本域隔离与合法 0 版本：settings v0 与 proxy v0 可写，generation=null 禁写绝不伪造 0', async () => {
    const user = userEvent.setup()
    const { spies } = renderProxyHarness({
      settings: makeDefaultSettings({ generation: 0 }),
      groups: makeDefaultGroups({ generation: 0 }),
      profiles: makeDefaultProfiles({ generation: null }),
    })

    await screen.findByText('时间窗出口组')
    // 主卡片头不展示冗余版本胶囊；当前代理组 Tab 版本正常故无版本缺失告警
    expect(screen.queryByText('settings 域 · v0')).not.toBeInTheDocument()
    expect(screen.queryByText('proxy 域 · v0')).not.toBeInTheDocument()
    expect(
      screen.queryByText(/服务端未返回有效的出口配置版本号/),
    ).not.toBeInTheDocument()
    expect(
      screen.queryByText(/已暂停代理组写操作/),
    ).not.toBeInTheDocument()

    // 切至命名代理配置 Tab：generation=null 展示告警并禁写，绝不伪造 0
    await switchProxyListTab(user, 'profiles')
    expect(
      screen.getByText(
        /服务端未返回有效的代理配置版本号，已暂停命名配置写操作/,
      ),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: /新建命名配置/ }),
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: /编辑命名配置 历史公司出口/ }),
    ).toBeDisabled()

    // 切回代理组 Tab：generation=0 允许写入并通过 StretchSwitch 发送 expectedGeneration=0
    await switchProxyListTab(user, 'groups')
    await user.click(
      screen.getByRole('switch', { name: '停用代理组 时间窗出口组' }),
    )
    await waitFor(() => {
      expect(spies.saveProxyGroup).toHaveBeenCalledTimes(1)
    })
    expect(spies.saveProxyGroup.mock.calls[0]![0]).toMatchObject({
      id: 'egress-window',
      expectedGeneration: 0,
      enabled: false,
      strategy: 'time_window',
      rotationIntervalMinutes: 15,
    })

    // settings generation=0 允许单独写入备用出口（通过底部悬浮 DirtySaveBar 提交），不混用 proxy 域版本
    await selectRadixOption(user, '备用出口模式', '明确直连')
    expect(screen.getByText('有 1 项出口配置未保存')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('settings v0')).toBeInTheDocument()
    await user.click(within(dialog).getByRole('button', { name: '确认保存' }))

    await waitFor(() => {
      expect(spies.updateProxySettings).toHaveBeenCalledTimes(1)
    })
    const patchArg = spies.updateProxySettings.mock.calls[0]![0]
    expect(patchArg.expectedGeneration).toBe(0)
    expect(patchArg.fallbackProxy).toBe('direct')
    // 原始 proxy 为 "" 且未修改 -> 严禁写成 direct！
    expect(patchArg.proxy).toBeUndefined()
  })

  it('Layer 1 遮罩保护与明文不回显：修改带 [REDACTED] 局部阻断，完整新凭据提交后回读核对并清除明文', async () => {
    const user = userEvent.setup()
    const { spies } = renderProxyHarness({
      settings: makeDefaultSettings({
        proxy: 'http://[REDACTED]@old.example.com:8080',
        fallbackProxy: '',
        generation: 7,
      }),
    })

    const defaultInput = await screen.findByLabelText('默认出口自定义代理地址')
    expect(defaultInput).toHaveValue('http://[REDACTED]@old.example.com:8080')

    // 1. 修改带 [REDACTED] 的主机名 -> 本地阻断，0 请求（使用 fireEvent.change 避免 userEvent 解析方括号按键语法）
    fireEvent.change(defaultInput, {
      target: { value: 'http://[REDACTED]@new.example.com:8080' },
    })
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
    expect(
      await screen.findByText(MASKED_URL_VALIDATION_ERROR),
    ).toBeInTheDocument()
    expect(spies.updateProxySettings).not.toHaveBeenCalled()

    // 2. 输入完整含口令新地址 -> 确认框脱敏展示、保存后即时回读并诚实提示凭据不回显
    const secretPassword = 'top-secret-password-98765'
    await user.clear(defaultInput)
    await user.type(
      defaultInput,
      `http://alice:${secretPassword}@new.example.com:8080`,
    )
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))

    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).not.toContain(secretPassword)
    expect(dialog.textContent).toContain('http://[REDACTED]@new.example.com:8080')
    expect(dialog.textContent).toContain('不代表请求出错时会自动故障切换重试')

    await user.click(within(dialog).getByRole('button', { name: '确认保存' }))

    await waitFor(() => {
      expect(spies.updateProxySettings).toHaveBeenCalledTimes(1)
    })
    expect(
      await screen.findByText(/凭据本身不回显且不代表已通过连通性测试/),
    ).toBeInTheDocument()
    expect(document.body.textContent).not.toContain(secretPassword)
    expect(screen.getByLabelText('默认出口自定义代理地址')).toHaveValue(
      'http://[REDACTED]@new.example.com:8080',
    )
  })

  it('Layer 1 HTTP 200 回读未生效报警，绝不误报成功', async () => {
    const user = userEvent.setup()
    const frozenOriginal = makeDefaultSettings({
      proxy: '',
      fallbackProxy: '',
      generation: 3,
    })
    const getSpy = vi.fn(async () => frozenOriginal)
    renderProxyHarness({
      settings: frozenOriginal,
      overrides: {
        // 服务端返回 HTTP 200 但实际保留原空值
        updateProxySettings: vi.fn(async () => ({
          proxy: '',
          fallbackProxy: '',
          hasProxy: false,
          hasFallbackProxy: false,
          legacyBasicProxy: '',
          proxyRuntime: null,
          generation: 4,
          previousGeneration: 3,
          applyMode: 'hot' as const,
          idempotent: false,
          degraded: false,
        })),
        getProxySettings: getSpy,
      },
    })

    await screen.findByRole('combobox', { name: '默认出口模式' })
    await selectRadixOption(user, '默认出口模式', '明确直连')
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: '确认保存' }))

    await waitFor(() => {
      expect(
        screen.getByText(/回读核对发现以下字段未按预期生效：默认出口/),
      ).toBeInTheDocument()
    })
    // 初始加载 1 次 + HTTP 200 后立即回读 1 次
    expect(getSpy.mock.calls.length).toBeGreaterThanOrEqual(2)
  })

  it('Layer 1 409 generation_conflict：保留草稿、重载展示差异并仅以新版本重提己方修改字段', async () => {
    const user = userEvent.setup()
    let callCount = 0
    const initial = makeDefaultSettings({
      proxy: '',
      fallbackProxy: '',
      generation: 1,
    })
    const serverUpdated = makeDefaultSettings({
      proxy: 'group:egress-window',
      fallbackProxy: '',
      hasProxy: true,
      generation: 2,
    })

    const updateSpy = vi.fn(async (input: ProxySettingsUpdateInput) => {
      callCount += 1
      if (callCount === 1) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: 'version mismatch',
          conflictGeneration: 2,
        })
      }
      return {
        proxy: 'group:egress-window',
        fallbackProxy: input.fallbackProxy ?? '',
        hasProxy: true,
        hasFallbackProxy: Boolean(input.fallbackProxy),
        legacyBasicProxy: '',
        proxyRuntime: null,
        generation: 3,
        previousGeneration: 2,
        applyMode: 'hot' as const,
        idempotent: false,
        degraded: false,
      }
    })

    let readCount = 0
    const getSpy = vi.fn(async () => {
      readCount += 1
      if (readCount === 1) return initial
      if (readCount === 2) return serverUpdated
      return { ...serverUpdated, fallbackProxy: 'direct', hasFallbackProxy: true, generation: 3 }
    })

    renderProxyHarness({
      settings: initial,
      overrides: {
        getProxySettings: getSpy,
        updateProxySettings: updateSpy,
      },
    })

    await screen.findByText('时间窗出口组')
    // 管理员仅修改备用出口为 direct
    await selectRadixOption(user, '备用出口模式', '明确直连')
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
    const dialog1 = await screen.findByRole('dialog')
    await user.click(within(dialog1).getByRole('button', { name: '确认保存' }))

    // 出现冲突对比面板，展示对方修改的 proxy=group:egress-window，且己方草稿保留
    const conflictRegion = await screen.findByLabelText('出口配置版本冲突对比')
    expect(within(conflictRegion).getByText(/服务端最新 v2/)).toBeInTheDocument()
    expect(
      within(conflictRegion).getByText(/代理组：时间窗出口组/),
    ).toBeInTheDocument()
    expect(
      within(conflictRegion).getByText(/未改动（重提时省略，保留服务端最新）/),
    ).toBeInTheDocument()

    // 确认以最新版本重新应用己方改动
    await user.click(
      within(conflictRegion).getByRole('button', {
        name: '以最新版本重新应用我的改动',
      }),
    )
    const dialog2 = await screen.findByRole('dialog')
    await user.click(within(dialog2).getByRole('button', { name: '确认保存' }))

    await waitFor(() => {
      expect(updateSpy).toHaveBeenCalledTimes(2)
    })
    const secondPayload = updateSpy.mock.calls[1]![0]
    expect(secondPayload.expectedGeneration).toBe(2)
    expect(secondPayload.fallbackProxy).toBe('direct')
    // 严禁覆盖对方已保存的 default proxy
    expect(secondPayload.proxy).toBeUndefined()
  })

  it('Layer 2 新建代理组：默认并发 30、支持 0 不限、拦截非法并发与遮罩地址、400 重复 ID 保留草稿、成功后联动失效 F2 account-groups-catalog 且不覆盖 Layer 1 草稿', async () => {
    const user = userEvent.setup()
    let saveAttempt = 0
    const saveSpy = vi.fn(async (input: ProxyGroupSaveInput) => {
      saveAttempt += 1
      if (saveAttempt === 1) {
        throw new ConsoleServiceError({
          kind: 'validation',
          status: 400,
          code: 'validation_error',
          message: 'proxy group already exists',
        })
      }
      return {
        group: {
          id: input.id || 'group-new',
          name: input.name,
          strategy: input.strategy,
          rotationIntervalMinutes: input.rotationIntervalMinutes,
          enabled: input.enabled,
          notes: input.notes,
          nodes: input.nodes.map((n, i) => ({
            id: n.id || `node-${i + 1}`,
            name: n.name || `node-${i + 1}`,
            url: maskProxyUrlForDisplay(n.url),
            enabled: n.enabled,
            imageConcurrencyLimit: n.imageConcurrencyLimit,
            notes: n.notes || '',
          })),
        },
        groups: [],
        profiles: [],
        generation: 3,
        previousGeneration: 2,
        idempotent: false,
        degraded: false,
      }
    })

    const { queryClient } = renderProxyHarness({
      overrides: { saveProxyGroup: saveSpy },
    })
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    await screen.findByText('时间窗出口组')

    // 先在 Layer 1 制造未保存草稿，验证代理组保存不会覆盖 Layer 1 草稿
    await selectRadixOption(user, '备用出口模式', '明确直连')
    expect(screen.getByText('有 1 项出口配置未保存')).toBeInTheDocument()

    // 打开新建代理组弹窗
    await user.click(screen.getByRole('button', { name: /新建代理组/ }))
    const dialog = await screen.findByRole('dialog')
    // 弹窗内启用开关升级为 StretchSwitch（role="switch"）
    expect(
      within(dialog).getByRole('switch', { name: '启用该代理组' }),
    ).toHaveAttribute('aria-checked', 'true')

    await user.type(within(dialog).getByLabelText('代理组 ID'), 'egress-window')
    await user.type(within(dialog).getByLabelText('代理组名称'), '测试新建组')

    // 添加节点 -> 默认并发显式为 30，节点启用开关为 StretchSwitch
    await user.click(within(dialog).getByRole('button', { name: '添加节点' }))
    const concInput1 = within(dialog).getByLabelText('节点 1 并发上限')
    expect(concInput1).toHaveValue('30')
    expect(
      within(dialog).getByRole('switch', { name: '启用节点 1' }),
    ).toHaveAttribute('aria-checked', 'true')

    // 输入含 [REDACTED] 的新节点地址 + 非法并发 10001 -> 本地拦截，0 提交
    const urlInput1 = within(dialog).getByLabelText('节点 1 地址')
    fireEvent.change(urlInput1, {
      target: { value: 'http://[REDACTED]@bad.example.com:8080' },
    })
    await user.clear(concInput1)
    await user.type(concInput1, '10001')
    await user.click(within(dialog).getByRole('button', { name: '创建代理组' }))

    expect(
      within(dialog).getByText(MASKED_URL_VALIDATION_ERROR),
    ).toBeInTheDocument()
    expect(within(dialog).getByText(/并发上限必须在 0–10000/)).toBeInTheDocument()
    expect(saveSpy).not.toHaveBeenCalled()

    // 修正为合法地址与 0（不限并发），首次提交触发 400 重复 ID -> 保留全部草稿
    await user.clear(urlInput1)
    await user.type(urlInput1, 'http://node1.example.com:8080')
    await user.clear(concInput1)
    await user.type(concInput1, '0')
    expect(within(dialog).getByText('0（不限并发）')).toBeInTheDocument()

    await user.click(within(dialog).getByRole('button', { name: '创建代理组' }))
    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledTimes(1)
    })
    expect(saveSpy.mock.calls[0]![0]).toMatchObject({
      id: 'egress-window',
      createOnly: true,
      expectedGeneration: 2,
    })
    expect(saveSpy.mock.calls[0]![0].nodes[0]).toMatchObject({
      url: 'http://node1.example.com:8080',
      imageConcurrencyLimit: 0,
    })
    // 400 后弹窗与草稿均保留
    expect(within(dialog).getByLabelText('代理组名称')).toHaveValue('测试新建组')
    expect(within(dialog).getByLabelText('节点 1 并发上限')).toHaveValue('0')

    // 更换 ID 后二次提交成功
    const idInput = within(dialog).getByLabelText('代理组 ID')
    await user.clear(idInput)
    await user.type(idInput, 'egress-fresh')
    await user.click(within(dialog).getByRole('button', { name: '创建代理组' }))

    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    // 联动刷新 F2 账号分组代理候选
    expect(invalidateSpy).toHaveBeenCalledWith({
      queryKey: ['account-groups-catalog'],
    })
    // Layer 1 未保存草稿仍然完整保留！
    expect(screen.getByText('有 1 项出口配置未保存')).toBeInTheDocument()
  })

  it('Layer 2 编辑既有代理组：未改遮罩节点保留 ID 与原值，409 版本冲突保稿对比并允许显式按新版本重提', async () => {
    const user = userEvent.setup()
    let attempt = 0
    const initialGroups = makeDefaultGroups({ generation: 2 })
    const serverUpdatedGroups: ProxyGroupsListSnapshot = {
      generation: 3,
      groups: [
        {
          ...initialGroups.groups[0]!,
          name: '其他窗口已改名',
          strategy: 'round_robin',
        },
      ],
    }

    let readCount = 0
    const listSpy = vi.fn(async () => {
      readCount += 1
      return readCount === 1 ? initialGroups : serverUpdatedGroups
    })
    const saveSpy = vi.fn(async (_input: ProxyGroupSaveInput) => {
      attempt += 1
      if (attempt === 1) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: 'proxy generation conflict',
          conflictGeneration: 3,
        })
      }
      return {
        group: null,
        groups: serverUpdatedGroups.groups,
        profiles: [],
        generation: 4,
        previousGeneration: 3,
        idempotent: false,
        degraded: false,
      }
    })

    renderProxyHarness({
      groups: initialGroups,
      overrides: {
        listProxyGroups: listSpy,
        saveProxyGroup: saveSpy,
      },
    })

    await screen.findByText('时间窗出口组')
    await user.click(
      screen.getByRole('button', { name: '编辑代理组 时间窗出口组' }),
    )
    const dialog = await screen.findByRole('dialog')

    // 修改组名，保留带 [REDACTED]@ 的节点 1 原值与 0 并发节点 2 原值
    const nameInput = within(dialog).getByLabelText('代理组名称')
    await user.clear(nameInput)
    await user.type(nameInput, '我的新组名')

    await user.click(within(dialog).getByRole('button', { name: '保存代理组' }))

    // 409 冲突对比面板出现，草稿未丢失，且未静默自动合并策略
    const conflictBox = await within(dialog).findByLabelText('代理组版本冲突对比')
    expect(within(conflictBox).getByText(/服务端最新 v3/)).toBeInTheDocument()
    expect(within(conflictBox).getByText(/其他窗口已改名/)).toBeInTheDocument()
    expect(within(dialog).getByLabelText('代理组名称')).toHaveValue('我的新组名')

    // 显式以最新版本重新提交
    await user.click(
      within(conflictBox).getByRole('button', {
        name: '以最新版本重新提交我的草稿',
      }),
    )

    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledTimes(2)
    })
    const secondCall = saveSpy.mock.calls[1]![0]
    expect(secondCall.expectedGeneration).toBe(3)
    expect(secondCall.strategy).toBe('time_window')
    expect(secondCall.rotationIntervalMinutes).toBe(15)
    expect(secondCall.nodes[0]).toMatchObject({
      id: 'node-masked',
      url: 'http://[REDACTED]@proxy-a.example.com:8080',
      imageConcurrencyLimit: 30,
    })
    expect(secondCall.nodes[1]).toMatchObject({
      id: 'node-unlimited',
      imageConcurrencyLimit: 0,
    })
  })

  it('Layer 2 删除代理组：409 reference_conflict 与 503 reference_check_failed 均保留行不自动解绑；404 刷新列表', async () => {
    const user = userEvent.setup()
    let deleteStep = 0
    const deleteSpy = vi.fn(async () => {
      deleteStep += 1
      if (deleteStep === 1) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'reference_conflict',
          message: 'group still referenced by default proxy',
        })
      }
      if (deleteStep === 2) {
        throw new ConsoleServiceError({
          kind: 'unavailable',
          status: 503,
          code: 'accounts_read_failed',
          message: 'accounts db error',
        })
      }
      throw new ConsoleServiceError({
        kind: 'validation',
        status: 404,
        code: 'not_found',
        message: 'not found',
      })
    })

    const { spies } = renderProxyHarness({
      overrides: { deleteProxyGroup: deleteSpy },
    })

    await screen.findByText('时间窗出口组')

    // 1. 409 reference_conflict -> 提示先解绑，保留行
    await openMoreMenuAndDelete(
      user,
      '代理组 时间窗出口组 更多操作',
      '删除代理组 时间窗出口组',
    )
    const dlg1 = await screen.findByRole('dialog')
    await user.click(within(dlg1).getByRole('button', { name: '确认删除' }))
    expect(await screen.findByText(/仍被.*引用，无法删除/)).toBeInTheDocument()
    expect(screen.getByText('时间窗出口组')).toBeInTheDocument()

    // 2. 503 reference_check_failed -> 中止删除并保留行
    await openMoreMenuAndDelete(
      user,
      '代理组 时间窗出口组 更多操作',
      '删除代理组 时间窗出口组',
    )
    const dlg2 = await screen.findByRole('dialog')
    await user.click(within(dlg2).getByRole('button', { name: '确认删除' }))
    expect(await screen.findByText(/关联引用检查失败（503）/)).toBeInTheDocument()
    expect(screen.getByText('时间窗出口组')).toBeInTheDocument()

    // 3. 404 not_found -> 提示已不存在并刷新列表
    const callsBefore404 = spies.listProxyGroups.mock.calls.length
    await openMoreMenuAndDelete(
      user,
      '代理组 时间窗出口组 更多操作',
      '删除代理组 时间窗出口组',
    )
    const dlg3 = await screen.findByRole('dialog')
    await user.click(within(dlg3).getByRole('button', { name: '确认删除' }))
    expect(await screen.findByText(/在服务端已不存在（404）/)).toBeInTheDocument()
    await waitFor(() => {
      expect(spies.listProxyGroups.mock.calls.length).toBeGreaterThan(
        callsBefore404,
      )
    })
  })

  it('Layer 3 命名代理配置：保留未改遮罩、拦截遮罩改址、引用拒删保留原条目', async () => {
    const user = userEvent.setup()
    const deleteProfileSpy = vi.fn(async () => {
      throw new ConsoleServiceError({
        kind: 'conflict',
        status: 409,
        code: 'reference_conflict',
        message: 'profile still referenced',
      })
    })
    const { spies } = renderProxyHarness({
      overrides: { deleteProxyProfile: deleteProfileSpy },
    })

    await screen.findByText('时间窗出口组')
    await switchProxyListTab(user, 'profiles')
    await screen.findByText('历史公司出口')

    // 编辑命名配置：修改含 [REDACTED] URL 本地拦截
    await user.click(
      screen.getByRole('button', { name: '编辑命名配置 历史公司出口' }),
    )
    const dialog = await screen.findByRole('dialog')
    const urlInput = within(dialog).getByLabelText('命名配置代理地址')
    fireEvent.change(urlInput, {
      target: { value: 'http://[REDACTED]@changed.example.com:3128' },
    })
    await user.click(within(dialog).getByRole('button', { name: '保存命名配置' }))
    expect(
      within(dialog).getByText(MASKED_URL_VALIDATION_ERROR),
    ).toBeInTheDocument()
    expect(spies.saveProxyProfile).not.toHaveBeenCalled()

    // 恢复原遮罩值并修改备注 -> 放行提交，保留原稳定 ID 与脱敏值
    fireEvent.change(urlInput, {
      target: { value: 'http://[REDACTED]@corp.example.com:3128' },
    })
    const notesInput = within(dialog).getByLabelText('命名配置备注')
    await user.clear(notesInput)
    await user.type(notesInput, '更新备注')
    await user.click(within(dialog).getByRole('button', { name: '保存命名配置' }))

    await waitFor(() => {
      expect(spies.saveProxyProfile).toHaveBeenCalledTimes(1)
    })
    expect(spies.saveProxyProfile.mock.calls[0]![0]).toMatchObject({
      id: 'legacy-corp',
      proxy: 'http://[REDACTED]@corp.example.com:3128',
      noProxy: 'localhost,127.0.0.1',
      notes: '更新备注',
      expectedGeneration: 2,
    })

    // 删除命中 409 reference_conflict -> 保留条目
    await openMoreMenuAndDelete(
      user,
      '命名配置 历史公司出口 更多操作',
      '删除命名配置 历史公司出口',
    )
    const confirmDlg = await screen.findByRole('dialog')
    await user.click(within(confirmDlg).getByRole('button', { name: '确认删除' }))
    expect(await screen.findByText(/无法删除命名配置「历史公司出口」/)).toBeInTheDocument()
    expect(screen.getByText('历史公司出口')).toBeInTheDocument()
  })

  it('离页守卫、Esc 分层关闭、强制登出放行、pagehide 清明文与 BFCache 重核会话', async () => {
    const user = userEvent.setup()
    const { router, recheckSession } = renderProxyHarness()

    await screen.findByText('时间窗出口组')

    // 1. 脏态路由离开被拦截：取消停留 /proxy 并保留草稿
    await selectRadixOption(user, '默认出口模式', '自定义代理地址')
    const customInput = screen.getByLabelText('默认出口自定义代理地址')
    const typedSecret = 'http://bob:leakguard-pass@proxy.example.com:8080'
    await user.type(customInput, typedSecret)

    await user.click(screen.getByRole('link', { name: '前往其他页' }))
    const guardDlg = await screen.findByRole('dialog')
    expect(within(guardDlg).getByText('离开当前代理编辑？')).toBeInTheDocument()
    await user.click(within(guardDlg).getByRole('button', { name: '继续编辑' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(router.state.location.pathname).toBe('/proxy')
    expect(screen.getByLabelText('默认出口自定义代理地址')).toHaveValue(
      typedSecret,
    )

    // 2. pagehide 立即清空输入的含口令代理地址
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    await waitFor(() => {
      expect(screen.getByLabelText('默认出口自定义代理地址')).toHaveValue('')
    })

    // 3. BFCache pageshow(persisted=true) 触发 recheckSession
    act(() => {
      window.dispatchEvent(createPageShowEvent(true))
    })
    expect(recheckSession).toHaveBeenCalledTimes(1)

    // 4. 强制退出旁路立即放行导航并清空未保存状态
    await user.type(
      screen.getByLabelText('默认出口自定义代理地址'),
      'http://plain.example.com:8080',
    )
    await act(async () => {
      await runWithForcedNavigationBypass(() =>
        router.navigate({ to: '/other' as never }),
      )
    })
    expect(await screen.findByText('已离开代理管理页')).toBeInTheDocument()
  })

  it('outcomeUnknown 锁定重复提交且禁止自动重试；双击快捷启停仅发 1 次请求', async () => {
    const deferred = createDeferred<ProxyGroupSaveResult>()
    const saveSpy = vi.fn(() => deferred.promise)

    renderProxyHarness({
      overrides: { saveProxyGroup: saveSpy },
    })

    await screen.findByText('时间窗出口组')
    const toggleSwitch = screen.getByRole('switch', {
      name: '停用代理组 时间窗出口组',
    })

    // 连续快速点击两次 -> 仅 1 次请求
    fireEvent.click(toggleSwitch)
    fireEvent.click(toggleSwitch)
    expect(saveSpy).toHaveBeenCalledTimes(1)

    // 结算为 outcomeUnknown -> 锁定组写操作并提示刷新核对
    await act(async () => {
      deferred.reject(
        new ConsoleServiceError({
          kind: 'network_unknown',
          code: 'request_timeout',
          message: 'timeout',
          outcomeUnknown: true,
        }),
      )
    })

    expect(
      await screen.findByText(/无法确认服务端是否已写入；已锁定重复提交/),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('switch', { name: '停用代理组 时间窗出口组' }),
    ).toBeDisabled()
    expect(saveSpy).toHaveBeenCalledTimes(1)
  })

  it('脏弹窗关闭走统一离页守卫、Esc 仅关闭顶层确认框、后台刷新不覆盖未保存草稿、idempotency_conflict 不自动重放', async () => {
    const user = userEvent.setup()
    const updateSpy = vi.fn(async (_input: ProxySettingsUpdateInput) => {
      throw new ConsoleServiceError({
        kind: 'conflict',
        status: 409,
        code: 'idempotency_conflict',
        message: 'idempotency key reused with different payload',
      })
    })
    const { setServerSettings, spies } = renderProxyHarness({
      settings: makeDefaultSettings({
        proxy: '',
        fallbackProxy: '',
        generation: 10,
      }),
      overrides: {
        updateProxySettings: updateSpy,
      },
    })

    await screen.findByText('时间窗出口组')

    // 1. Layer 1 进入脏态后手动刷新，服务端数据已变化但绝不覆写草稿与冻结基线
    await selectRadixOption(user, '备用出口模式', '明确直连')
    expect(screen.getByText('有 1 项出口配置未保存')).toBeInTheDocument()
    setServerSettings(
      makeDefaultSettings({
        proxy: 'direct',
        fallbackProxy: '',
        hasProxy: true,
        generation: 11,
      }),
    )
    await user.click(screen.getByRole('button', { name: '刷新代理配置' }))
    await waitFor(() => {
      expect(spies.getProxySettings.mock.calls.length).toBeGreaterThanOrEqual(2)
    })
    // 仍保留未保存草稿，且提交确认弹窗仍携带冻结的 v10 基线而非后台新读到的 v11
    expect(screen.getByText('有 1 项出口配置未保存')).toBeInTheDocument()

    // 2. 提交命中 409 idempotency_conflict -> 明确提示且绝不自动换键重放
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
    const confirmSave = await screen.findByRole('dialog')
    expect(within(confirmSave).getByText('settings v10')).toBeInTheDocument()
    await user.click(
      within(confirmSave).getByRole('button', { name: '确认保存' }),
    )
    expect(
      await screen.findByText(/请求已处理或与此前提交内容不一致/),
    ).toBeInTheDocument()
    expect(updateSpy).toHaveBeenCalledTimes(1)
    expect(updateSpy.mock.calls[0]![0]).toMatchObject({
      expectedGeneration: 10,
      fallbackProxy: 'direct',
    })

    // 放弃 Layer 1 草稿后测试 Layer 2 脏弹窗关闭与顶层 Esc 分层处理
    await user.click(screen.getByRole('button', { name: '放弃更改' }))

    const editBtn = screen.getByRole('button', {
      name: '编辑代理组 时间窗出口组',
    })
    await user.click(editBtn)
    const editorDialog = await screen.findByRole('dialog')
    const nameInput = within(editorDialog).getByLabelText('代理组名称')
    await user.type(nameInput, '-已改')

    // 点击取消触发未保存确认弹窗（顶层确认框打开，底层编辑弹窗仍挂载但由 Radix 置 aria-hidden）
    await user.click(within(editorDialog).getByRole('button', { name: '取消' }))
    expect(
      await screen.findByText('放弃未保存的代理组修改？'),
    ).toBeInTheDocument()
    expect(document.querySelectorAll('[role="dialog"]').length).toBe(2)

    // 按 Esc 仅关闭顶层确认框，底层编辑弹窗及其草稿保持打开
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(
        screen.queryByText('放弃未保存的代理组修改？'),
      ).not.toBeInTheDocument()
    })
    expect(screen.getByLabelText('代理组名称')).toHaveValue('时间窗出口组-已改')

    // 再次点取消并确认放弃 -> 关闭编辑弹窗并回焦原编辑按钮
    await user.click(within(editorDialog).getByRole('button', { name: '取消' }))
    const discardBtn = await screen.findByRole('button', {
      name: '放弃并关闭',
    })
    await user.click(discardBtn)
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    await waitFor(() => {
      expect(editBtn).toHaveFocus()
    })
  })

  it('Layer 1 保存成功但回读失败给出明确警告，会话换代后迟到响应不污染新会话', async () => {
    const user = userEvent.setup()
    const writeDeferred = createDeferred<ProxySettingsUpdateResult>()
    const updateSpy = vi.fn(() => writeDeferred.promise)

    const { updateSession } = renderProxyHarness({
      settings: makeDefaultSettings({
        proxy: '',
        fallbackProxy: '',
        generation: 1,
      }),
      overrides: {
        updateProxySettings: updateSpy,
      },
    })

    await screen.findByRole('combobox', { name: '默认出口模式' })
    await selectRadixOption(user, '默认出口模式', '明确直连')
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
    const dlg = await screen.findByRole('dialog')
    await user.click(within(dlg).getByRole('button', { name: '确认保存' }))

    // 在途期间切换 sessionEpoch -> 旧工作区卸载并重置，迟到响应绝不污染新会话
    act(() => {
      updateSession({ sessionEpoch: 2 })
    })

    await act(async () => {
      writeDeferred.resolve({
        proxy: 'direct',
        fallbackProxy: '',
        hasProxy: true,
        hasFallbackProxy: false,
        legacyBasicProxy: '',
        proxyRuntime: null,
        generation: 2,
        previousGeneration: 1,
        applyMode: 'hot',
        idempotent: false,
        degraded: false,
      })
    })

    // 新会话干净无脏态标记
    await screen.findByRole('combobox', { name: '默认出口模式' })
    expect(
      screen.queryByText(/有 \d+ 项出口配置未保存/),
    ).not.toBeInTheDocument()
  })

  it('Layer 1 HTTP 200 后回读读取失败显示独立警告且不自动重发', async () => {
    const user = userEvent.setup()
    let readAttempt = 0
    const getSpy = vi.fn(async () => {
      readAttempt += 1
      if (readAttempt === 1) {
        return makeDefaultSettings({
          proxy: '',
          fallbackProxy: '',
          generation: 4,
        })
      }
      throw new ConsoleServiceError({
        kind: 'unavailable',
        status: 503,
        code: 'config_unavailable',
        message: 'read back failed',
      })
    })
    const updateSpy = vi.fn(async () => ({
      proxy: 'direct',
      fallbackProxy: '',
      hasProxy: true,
      hasFallbackProxy: false,
      legacyBasicProxy: '',
      proxyRuntime: null,
      generation: 5,
      previousGeneration: 4,
      applyMode: 'hot' as const,
      idempotent: false,
      degraded: false,
    }))

    renderProxyHarness({
      overrides: {
        getProxySettings: getSpy,
        updateProxySettings: updateSpy,
      },
    })

    await screen.findByRole('combobox', { name: '默认出口模式' })
    await selectRadixOption(user, '默认出口模式', '明确直连')
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
    const dlg = await screen.findByRole('dialog')
    await user.click(within(dlg).getByRole('button', { name: '确认保存' }))

    expect(
      await screen.findByText(/即时回读确认失败；请点击页面刷新核对最新生效状态/),
    ).toBeInTheDocument()
    expect(updateSpy).toHaveBeenCalledTimes(1)
  })

  it('R2-W3: 代理组与命名配置 409 重提遇到 400 validation_error / 409 idempotency_conflict 时显式展示错误并解锁底部保存按钮，且直接改稿推进版本号', async () => {
    const user = userEvent.setup()

    // 1. 代理组：409 generation_conflict -> 重提命中 400 validation_error -> 清冲突面板、可见 formAlert、底部保存解锁并按 v3 再次提交成功
    const initialGroups = makeDefaultGroups({ generation: 2 })
    const latestGroups: ProxyGroupsListSnapshot = {
      generation: 3,
      groups: [
        {
          ...initialGroups.groups[0]!,
          name: '服务端已更新组名',
        },
      ],
    }
    let groupListCount = 0
    let groupSaveCount = 0
    const saveGroupSpy = vi.fn(async (input: ProxyGroupSaveInput) => {
      groupSaveCount += 1
      if (groupSaveCount === 1) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: 'version conflict',
          conflictGeneration: 3,
        })
      }
      if (groupSaveCount === 2) {
        throw new ConsoleServiceError({
          kind: 'validation',
          status: 400,
          code: 'validation_error',
          message: 'proxy group name rejected by validator',
        })
      }
      return {
        group: {
          ...initialGroups.groups[0]!,
          name: input.name,
        },
        groups: [{ ...initialGroups.groups[0]!, name: input.name }],
        profiles: [],
        generation: 4,
        previousGeneration: 3,
        idempotent: false,
        degraded: false,
      }
    })

    const groupHarness = renderProxyHarness({
      groups: initialGroups,
      overrides: {
        listProxyGroups: vi.fn(async () => {
          groupListCount += 1
          return groupListCount === 1 ? initialGroups : latestGroups
        }),
        saveProxyGroup: saveGroupSpy,
      },
    })

    await screen.findByText('时间窗出口组')
    await user.click(
      screen.getByRole('button', { name: '编辑代理组 时间窗出口组' }),
    )
    const groupDialog = await screen.findByRole('dialog')
    const groupNameInput = within(groupDialog).getByLabelText('代理组名称')
    await user.clear(groupNameInput)
    await user.type(groupNameInput, '冲突后非法名')
    await user.click(within(groupDialog).getByRole('button', { name: '保存代理组' }))

    const groupConflictBox = await within(groupDialog).findByLabelText(
      '代理组版本冲突对比',
    )
    await user.click(
      within(groupConflictBox).getByRole('button', {
        name: '以最新版本重新提交我的草稿',
      }),
    )

    // 400 失败后：冲突面板关闭、formAlert 可见、底部保存按钮解锁且携带更新后的 v3
    expect(
      await within(groupDialog).findByText(
        'proxy group name rejected by validator',
      ),
    ).toBeInTheDocument()
    expect(
      within(groupDialog).queryByLabelText('代理组版本冲突对比'),
    ).not.toBeInTheDocument()
    expect(within(groupDialog).getByText('v3')).toBeInTheDocument()
    const saveGroupBtn = within(groupDialog).getByRole('button', {
      name: '保存代理组',
    })
    expect(saveGroupBtn).not.toBeDisabled()

    await user.clear(groupNameInput)
    await user.type(groupNameInput, '修正后的合法组名')
    await user.click(saveGroupBtn)

    await waitFor(() => {
      expect(saveGroupSpy).toHaveBeenCalledTimes(3)
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(saveGroupSpy.mock.calls[2]![0].expectedGeneration).toBe(3)
    groupHarness.unmount()

    // 2. 命名配置：409 generation_conflict -> 重提命中 409 idempotency_conflict -> 清冲突面板、可见告警、底部保存解锁；
    //    并且若在冲突面板打开期间直接改稿，也会推进 activeGeneration 并解锁底部保存按钮
    const initialProfiles = makeDefaultProfiles({ generation: 2 })
    const latestProfiles: ProxyProfilesListSnapshot = {
      generation: 4,
      profiles: [
        {
          ...initialProfiles.profiles[0]!,
          name: '服务端最新命名配置',
        },
      ],
    }
    let profileListCount = 0
    let profileSaveCount = 0
    const saveProfileSpy = vi.fn(async (input: ProxyProfileSaveInput) => {
      profileSaveCount += 1
      if (profileSaveCount === 1) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: 'version conflict',
          conflictGeneration: 4,
        })
      }
      if (profileSaveCount === 2) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'idempotency_conflict',
          message: 'idempotency key reused',
        })
      }
      return {
        profile: { ...initialProfiles.profiles[0]!, name: input.name },
        profiles: [{ ...initialProfiles.profiles[0]!, name: input.name }],
        groups: [],
        generation: 5,
        previousGeneration: 4,
        idempotent: false,
        degraded: false,
      }
    })

    const profileHarness = renderProxyHarness({
      profiles: initialProfiles,
      overrides: {
        listProxyProfiles: vi.fn(async () => {
          profileListCount += 1
          return profileListCount === 1 ? initialProfiles : latestProfiles
        }),
        saveProxyProfile: saveProfileSpy,
      },
    })

    await screen.findByText('时间窗出口组')
    await switchProxyListTab(user, 'profiles')
    await screen.findByText('历史公司出口')
    await user.click(
      screen.getByRole('button', { name: '编辑命名配置 历史公司出口' }),
    )
    const profileDialog = await screen.findByRole('dialog')
    const profileNameInput = within(profileDialog).getByLabelText('命名配置名称')
    await user.clear(profileNameInput)
    await user.type(profileNameInput, '命名配置改名')
    await user.click(
      within(profileDialog).getByRole('button', { name: '保存命名配置' }),
    )

    const profileConflictBox = await within(profileDialog).findByLabelText(
      '命名代理配置版本冲突对比',
    )
    await user.click(
      within(profileConflictBox).getByRole('button', {
        name: '以最新版本重新提交我的草稿',
      }),
    )

    expect(
      await within(profileDialog).findByText(/请求已处理或与此前提交内容不一致/),
    ).toBeInTheDocument()
    expect(
      within(profileDialog).queryByLabelText('命名代理配置版本冲突对比'),
    ).not.toBeInTheDocument()
    expect(within(profileDialog).getByText('v4')).toBeInTheDocument()
    expect(
      within(profileDialog).getByRole('button', { name: '保存命名配置' }),
    ).not.toBeDisabled()
    profileHarness.unmount()

    // 3. 冲突面板打开期间用户直接修改表单 -> 自动推进 activeGeneration 至最新并清冲突面板，可直接点底部保存
    let editOnConflictReads = 0
    let editOnConflictSaves = 0
    const saveAfterEditSpy = vi.fn(async (input: ProxyGroupSaveInput) => {
      editOnConflictSaves += 1
      if (editOnConflictSaves === 1) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: 'version conflict',
          conflictGeneration: 6,
        })
      }
      return {
        group: { ...initialGroups.groups[0]!, name: input.name },
        groups: [{ ...initialGroups.groups[0]!, name: input.name }],
        profiles: [],
        generation: 7,
        previousGeneration: 6,
        idempotent: false,
        degraded: false,
      }
    })
    renderProxyHarness({
      groups: initialGroups,
      overrides: {
        listProxyGroups: vi.fn(async () => {
          editOnConflictReads += 1
          return editOnConflictReads === 1
            ? initialGroups
            : { ...latestGroups, generation: 6 }
        }),
        saveProxyGroup: saveAfterEditSpy,
      },
    })

    await screen.findByText('时间窗出口组')
    await user.click(
      screen.getByRole('button', { name: '编辑代理组 时间窗出口组' }),
    )
    const editDlg = await screen.findByRole('dialog')
    await user.type(within(editDlg).getByLabelText('代理组名称'), '-初改')
    await user.click(within(editDlg).getByRole('button', { name: '保存代理组' }))
    await within(editDlg).findByLabelText('代理组版本冲突对比')

    // 直接继续编辑名称 -> 冲突面板自动收起，版本推进至 v6，底部保存按钮立即可用
    await user.type(within(editDlg).getByLabelText('代理组名称'), '-再改')
    expect(
      within(editDlg).queryByLabelText('代理组版本冲突对比'),
    ).not.toBeInTheDocument()
    expect(within(editDlg).getByText('v6')).toBeInTheDocument()
    const unlockedSaveBtn = within(editDlg).getByRole('button', {
      name: '保存代理组',
    })
    expect(unlockedSaveBtn).not.toBeDisabled()
    await user.click(unlockedSaveBtn)

    await waitFor(() => {
      expect(saveAfterEditSpy).toHaveBeenCalledTimes(2)
    })
    expect(saveAfterEditSpy.mock.calls[1]![0].expectedGeneration).toBe(6)
  })

  it('R2-Nit6: 编辑模式 409 重载发现目标已被服务端删除且草稿仍含 [REDACTED]@ 时，明确告警并禁用盲目重提直至替换为完整新地址', async () => {
    const user = userEvent.setup()

    // 1. 代理组编辑：服务端已删组 + 节点 1 仍含 [REDACTED]@ -> 告警并禁重提，替换完整新 URL 后可按新版本提交
    const initialGroups = makeDefaultGroups({ generation: 2 })
    let gRead = 0
    let gSave = 0
    const saveGroupSpy = vi.fn(async (input: ProxyGroupSaveInput) => {
      gSave += 1
      if (gSave === 1) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: 'version conflict',
          conflictGeneration: 5,
        })
      }
      return {
        group: {
          ...initialGroups.groups[0]!,
          name: input.name,
        },
        groups: [],
        profiles: [],
        generation: 6,
        previousGeneration: 5,
        idempotent: false,
        degraded: false,
      }
    })

    const gHarness = renderProxyHarness({
      groups: initialGroups,
      overrides: {
        listProxyGroups: vi.fn(async () => {
          gRead += 1
          return gRead === 1 ? initialGroups : { generation: 5, groups: [] }
        }),
        saveProxyGroup: saveGroupSpy,
      },
    })

    await screen.findByText('时间窗出口组')
    await user.click(
      screen.getByRole('button', { name: '编辑代理组 时间窗出口组' }),
    )
    const gDlg = await screen.findByRole('dialog')
    await user.type(within(gDlg).getByLabelText('代理组名称'), '-续存')
    await user.click(within(gDlg).getByRole('button', { name: '保存代理组' }))

    const gConflict = await within(gDlg).findByLabelText('代理组版本冲突对比')
    expect(
      within(gConflict).getByText(/删除后已遮罩凭据无法再保留/),
    ).toBeInTheDocument()
    expect(
      within(gConflict).getByRole('button', {
        name: '以最新版本重新提交我的草稿',
      }),
    ).toBeDisabled()
    expect(
      within(gDlg).getByRole('button', { name: '保存代理组' }),
    ).toBeDisabled()

    // 仅改组名但不替换遮罩节点 URL -> 仍持久告警并禁用底部保存按钮，阻断盲目提交
    await user.type(within(gDlg).getByLabelText('代理组名称'), '-仍含遮罩')
    expect(
      within(gDlg).getByText(/删除后已遮罩凭据无法再保留/),
    ).toBeInTheDocument()
    expect(
      within(gDlg).getByRole('button', { name: '保存代理组' }),
    ).toBeDisabled()

    // 将节点 1 替换为完整新代理地址 -> 解除阻断并按 v5 成功提交
    const node1Url = within(gDlg).getByLabelText('节点 1 地址')
    await user.clear(node1Url)
    await user.type(
      node1Url,
      'http://alice:newcred@proxy-a.example.com:8080',
    )
    const gSaveBtn = within(gDlg).getByRole('button', { name: '保存代理组' })
    expect(gSaveBtn).not.toBeDisabled()
    await user.click(gSaveBtn)

    await waitFor(() => {
      expect(saveGroupSpy).toHaveBeenCalledTimes(2)
    })
    expect(saveGroupSpy.mock.calls[1]![0].expectedGeneration).toBe(5)
    expect(saveGroupSpy.mock.calls[1]![0].nodes[0]?.url).toBe(
      'http://alice:newcred@proxy-a.example.com:8080',
    )
    gHarness.unmount()

    // 2. 命名代理配置编辑：服务端已删配置 + proxy 仍含 [REDACTED]@ -> 告警并禁用重提直至替换完整 URL
    const initialProfiles = makeDefaultProfiles({ generation: 2 })
    let pRead = 0
    let pSave = 0
    const saveProfileSpy = vi.fn(async (input: ProxyProfileSaveInput) => {
      pSave += 1
      if (pSave === 1) {
        throw new ConsoleServiceError({
          kind: 'conflict',
          status: 409,
          code: 'generation_conflict',
          message: 'version conflict',
          conflictGeneration: 7,
        })
      }
      return {
        profile: { ...initialProfiles.profiles[0]!, proxy: maskProxyUrlForDisplay(input.proxy) },
        profiles: [],
        groups: [],
        generation: 8,
        previousGeneration: 7,
        idempotent: false,
        degraded: false,
      }
    })

    renderProxyHarness({
      profiles: initialProfiles,
      overrides: {
        listProxyProfiles: vi.fn(async () => {
          pRead += 1
          return pRead === 1 ? initialProfiles : { generation: 7, profiles: [] }
        }),
        saveProxyProfile: saveProfileSpy,
      },
    })

    await screen.findByText('时间窗出口组')
    await switchProxyListTab(user, 'profiles')
    await screen.findByText('历史公司出口')
    await user.click(
      screen.getByRole('button', { name: '编辑命名配置 历史公司出口' }),
    )
    const pDlg = await screen.findByRole('dialog')
    await user.type(within(pDlg).getByLabelText('命名配置备注'), '-更新')
    await user.click(within(pDlg).getByRole('button', { name: '保存命名配置' }))

    const pConflict = await within(pDlg).findByLabelText(
      '命名代理配置版本冲突对比',
    )
    expect(
      within(pConflict).getByText(/删除后已遮罩凭据无法再保留/),
    ).toBeInTheDocument()
    expect(
      within(pConflict).getByRole('button', {
        name: '以最新版本重新提交我的草稿',
      }),
    ).toBeDisabled()

    const pUrlInput = within(pDlg).getByLabelText('命名配置代理地址')
    await user.clear(pUrlInput)
    await user.type(pUrlInput, 'http://bob:freshpass@corp.example.com:3128')
    const pSaveBtn = within(pDlg).getByRole('button', { name: '保存命名配置' })
    expect(pSaveBtn).not.toBeDisabled()
    await user.click(pSaveBtn)

    await waitFor(() => {
      expect(saveProfileSpy).toHaveBeenCalledTimes(2)
    })
    expect(saveProfileSpy.mock.calls[1]![0].expectedGeneration).toBe(7)
    expect(saveProfileSpy.mock.calls[1]![0].proxy).toBe(
      'http://bob:freshpass@corp.example.com:3128',
    )
  })

  it('R2-W4: EgressSettingsSection 在 409 冲突面板激活期间锁定出口下拉与自定义地址输入，防止草稿差量失配', async () => {
    const user = userEvent.setup()
    const initial = makeDefaultSettings({
      proxy: 'http://old.example.com:8080',
      fallbackProxy: '',
      hasProxy: true,
      generation: 1,
    })
    const serverLatest = makeDefaultSettings({
      proxy: 'http://old.example.com:8080',
      fallbackProxy: 'group:egress-window',
      hasProxy: true,
      hasFallbackProxy: true,
      generation: 2,
    })

    let readCount = 0
    renderProxyHarness({
      settings: initial,
      overrides: {
        getProxySettings: vi.fn(async () => {
          readCount += 1
          return readCount === 1 ? initial : serverLatest
        }),
        updateProxySettings: vi.fn(async () => {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'generation_conflict',
            message: 'version mismatch',
            conflictGeneration: 2,
          })
        }),
      },
    })

    const customInput = await screen.findByLabelText('默认出口自定义代理地址')
    await user.clear(customInput)
    await user.type(customInput, 'http://draft.example.com:8080')
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
    const dlg = await screen.findByRole('dialog')
    await user.click(within(dlg).getByRole('button', { name: '确认保存' }))

    const conflictRegion = await screen.findByLabelText('出口配置版本冲突对比')
    expect(
      within(conflictRegion).getByText(/冲突处理期间下方出口选项已暂时锁定/),
    ).toBeInTheDocument()

    // 所有 Layer 1 出口控件与底部保存按钮均已锁定
    expect(
      screen.getByRole('combobox', { name: '默认出口模式' }),
    ).toBeDisabled()
    expect(
      screen.getByRole('combobox', { name: '备用出口模式' }),
    ).toBeDisabled()
    expect(screen.getByLabelText('默认出口自定义代理地址')).toBeDisabled()
    expect(
      screen.getByRole('button', { name: /保存出口配置/ }),
    ).toBeDisabled()

    // 选择“放弃草稿并加载最新”后解除锁定
    await user.click(
      within(conflictRegion).getByRole('button', { name: '放弃草稿并加载最新' }),
    )
    await waitFor(() => {
      expect(
        screen.queryByLabelText('出口配置版本冲突对比'),
      ).not.toBeInTheDocument()
    })
    expect(
      screen.getByRole('combobox', { name: '默认出口模式' }),
    ).not.toBeDisabled()
    expect(screen.getByLabelText('默认出口自定义代理地址')).not.toBeDisabled()
  })

  it('R2-W5: 出口重试读取与三处 outcomeUnknown 刷新核对网络失败时展示脱敏错误并保留草稿/锁定，零 Unhandled Promise Rejection', async () => {
    const user = userEvent.setup()
    const unhandledRejections: unknown[] = []
    const onUnhandledRejection = (reason: unknown) => {
      unhandledRejections.push(reason)
    }
    process.on('unhandledRejection', onUnhandledRejection)

    try {
      // 1. EgressSettingsSection 顶部“重试读取”失败 -> 零未处理拒绝、展示脱敏错误
      const retryHarness = renderProxyHarness({
        overrides: {
          getProxySettings: vi.fn(async () => {
            throw new ConsoleServiceError({
              kind: 'unavailable',
              status: 503,
              code: 'config_unavailable',
              message:
                'proxy upstream http://admin:retrysecret@10.0.0.1:8080 unavailable',
            })
          }),
        },
      })

      const retryBtn = await screen.findByRole('button', { name: '重试读取' })
      await user.click(retryBtn)

      await waitFor(() => {
        expect(screen.getAllByText(/\[REDACTED\]@10\.0\.0\.1:8080/).length).toBeGreaterThanOrEqual(1)
      })
      expect(document.body.textContent).not.toContain('retrysecret')
      retryHarness.unmount()

      // 2. EgressSettingsSection outcomeUnknown 后“刷新并核对状态”失败 -> 保留锁定与草稿，零未处理拒绝
      let egressReads = 0
      const egressUnknownHarness = renderProxyHarness({
        overrides: {
          getProxySettings: vi.fn(async () => {
            egressReads += 1
            if (egressReads === 1) {
              return makeDefaultSettings({ generation: 4 })
            }
            throw new ConsoleServiceError({
              kind: 'unavailable',
              status: 503,
              code: 'config_unavailable',
              message: 'settings refresh failed http://u:egresspass@bad:8080',
            })
          }),
          updateProxySettings: vi.fn(async () => {
            throw new ConsoleServiceError({
              kind: 'network_unknown',
              code: 'request_timeout',
              message: 'timeout',
              outcomeUnknown: true,
            })
          }),
        },
      })

      await screen.findByRole('combobox', { name: '备用出口模式' })
      await selectRadixOption(user, '备用出口模式', '明确直连')
      await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
      const egressDlg = await screen.findByRole('dialog')
      await user.click(within(egressDlg).getByRole('button', { name: '确认保存' }))

      const egressRefreshBtn = await screen.findByRole('button', {
        name: '刷新并核对状态',
      })
      await user.click(egressRefreshBtn)

      expect(
        await screen.findByText(/settings refresh failed/),
      ).toBeInTheDocument()
      expect(document.body.textContent).not.toContain('egresspass')
      expect(
        screen.getByText('出口提交结果未知，已锁定保存，请先刷新核对'),
      ).toBeInTheDocument()
      expect(
        screen.getByRole('button', { name: /保存出口配置/ }),
      ).toBeDisabled()
      expect(
        screen.getByRole('button', { name: '放弃更改' }),
      ).toBeDisabled()
      egressUnknownHarness.unmount()

      // 3. ProxyGroupEditorModal outcomeUnknown 后“刷新列表核对”失败 -> 模态内可见脱敏错误、保持打开与锁定
      let groupReads = 0
      const groupUnknownHarness = renderProxyHarness({
        overrides: {
          listProxyGroups: vi.fn(async () => {
            groupReads += 1
            if (groupReads === 1) return makeDefaultGroups({ generation: 2 })
            throw new ConsoleServiceError({
              kind: 'unavailable',
              status: 503,
              code: 'config_unavailable',
              message: 'groups refresh failed http://u:grouppass@bad:8080',
            })
          }),
          saveProxyGroup: vi.fn(async () => {
            throw new ConsoleServiceError({
              kind: 'network_unknown',
              code: 'request_timeout',
              message: 'timeout',
              outcomeUnknown: true,
            })
          }),
        },
      })

      await screen.findByText('时间窗出口组')
      await user.click(
        screen.getByRole('button', { name: '编辑代理组 时间窗出口组' }),
      )
      const gModal = await screen.findByRole('dialog')
      await user.type(within(gModal).getByLabelText('代理组名称'), '-未知')
      await user.click(within(gModal).getByRole('button', { name: '保存代理组' }))

      const gRefreshBtn = await within(gModal).findByRole('button', {
        name: '刷新列表核对',
      })
      await user.click(gRefreshBtn)

      expect(
        await within(gModal).findByText(/groups refresh failed/),
      ).toBeInTheDocument()
      expect(gModal.textContent).not.toContain('grouppass')
      expect(
        within(gModal).getByRole('button', { name: '保存代理组' }),
      ).toBeDisabled()
      expect(within(gModal).getByLabelText('代理组名称')).toHaveValue(
        '时间窗出口组-未知',
      )
      groupUnknownHarness.unmount()

      // 4. ProxyProfileEditorModal outcomeUnknown 后“刷新列表核对”失败 -> 模态内可见脱敏错误、保持打开与锁定
      let profileReads = 0
      const profileUnknownHarness = renderProxyHarness({
        overrides: {
          listProxyProfiles: vi.fn(async () => {
            profileReads += 1
            if (profileReads === 1) {
              return makeDefaultProfiles({ generation: 2 })
            }
            throw new ConsoleServiceError({
              kind: 'unavailable',
              status: 503,
              code: 'config_unavailable',
              message: 'profiles refresh failed http://u:profilepass@bad:8080',
            })
          }),
          saveProxyProfile: vi.fn(async () => {
            throw new ConsoleServiceError({
              kind: 'network_unknown',
              code: 'request_timeout',
              message: 'timeout',
              outcomeUnknown: true,
            })
          }),
        },
      })

      await screen.findByText('时间窗出口组')
      await switchProxyListTab(user, 'profiles')
      await screen.findByText('历史公司出口')
      await user.click(
        screen.getByRole('button', { name: '编辑命名配置 历史公司出口' }),
      )
      const pModal = await screen.findByRole('dialog')
      await user.type(within(pModal).getByLabelText('命名配置名称'), '-未知')
      await user.click(
        within(pModal).getByRole('button', { name: '保存命名配置' }),
      )

      const pRefreshBtn = await within(pModal).findByRole('button', {
        name: '刷新列表核对',
      })
      await user.click(pRefreshBtn)

      expect(
        await within(pModal).findByText(/profiles refresh failed/),
      ).toBeInTheDocument()
      expect(pModal.textContent).not.toContain('profilepass')
      expect(
        within(pModal).getByRole('button', { name: '保存命名配置' }),
      ).toBeDisabled()
      expect(within(pModal).getByLabelText('命名配置名称')).toHaveValue(
        '历史公司出口-未知',
      )
      profileUnknownHarness.unmount()

      // 等待宏任务队列排空后确认全程 0 Unhandled Promise Rejection
      await new Promise((resolve) => setTimeout(resolve, 20))
      expect(unhandledRejections).toEqual([])
    } finally {
      process.off('unhandledRejection', onUnhandledRejection)
    }
  })

  it('DawmUI v4.4 升级校验：2-Tab 唯一居中空态（消除多空卡堆叠），MicroCopyButton 仅复制脱敏地址，弹窗内 StretchSwitch 真实联动提交', async () => {
    const user = userEvent.setup()

    // 1. 两个列表皆空时，当前仅渲染唯一一个 EmptyState variant="table" tone="neutral"，切换 Tab 后同样唯一
    const emptyHarness = renderProxyHarness({
      groups: { generation: 1, groups: [] },
      profiles: { generation: 1, profiles: [] },
    })
    await screen.findByText('暂无代理组')
    expect(screen.queryByText('暂无命名代理配置')).not.toBeInTheDocument()
    let emptyStates = emptyHarness.container.querySelectorAll(
      '[data-slot="empty-state"]',
    )
    expect(emptyStates.length).toBe(1)
    expect(emptyStates[0]).toHaveAttribute('data-variant', 'table')
    expect(emptyStates[0]).toHaveAttribute('data-tone', 'neutral')
    expect(emptyStates[0]!.className).not.toContain('border-dashed')

    await switchProxyListTab(user, 'profiles')
    await screen.findByText('暂无命名代理配置')
    expect(screen.queryByText('暂无代理组')).not.toBeInTheDocument()
    emptyStates = emptyHarness.container.querySelectorAll(
      '[data-slot="empty-state"]',
    )
    expect(emptyStates.length).toBe(1)
    expect(emptyStates[0]).toHaveAttribute('data-variant', 'table')
    expect(emptyStates[0]).toHaveAttribute('data-tone', 'neutral')
    emptyHarness.unmount()

    // 2. MicroCopyButton 仅复制脱敏地址；弹窗内 StretchSwitch 切换可真实提交 enabled=false
    const writeText = vi.fn(async () => {})
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    })
    const { spies } = renderProxyHarness()
    await screen.findByText('时间窗出口组')

    await user.click(
      screen.getByRole('button', { name: '复制节点 带口令节点 脱敏地址' }),
    )
    expect(writeText).toHaveBeenCalledWith(
      'http://[REDACTED]@proxy-a.example.com:8080',
    )

    await switchProxyListTab(user, 'profiles')
    await screen.findByText('历史公司出口')
    await user.click(
      screen.getByRole('button', { name: '编辑命名配置 历史公司出口' }),
    )
    const profileDialog = await screen.findByRole('dialog')
    const profileSwitch = within(profileDialog).getByRole('switch', {
      name: '启用该命名配置',
    })
    expect(profileSwitch).toHaveAttribute('aria-checked', 'true')
    await user.click(profileSwitch)
    expect(profileSwitch).toHaveAttribute('aria-checked', 'false')

    await user.click(
      within(profileDialog).getByRole('button', { name: '保存命名配置' }),
    )
    await waitFor(() => {
      expect(spies.saveProxyProfile).toHaveBeenCalledTimes(1)
    })
    expect(spies.saveProxyProfile.mock.calls[0]![0]).toMatchObject({
      id: 'legacy-corp',
      enabled: false,
      expectedGeneration: 2,
    })
  })

  it('T2-W1 / T2-W2 / T2-W3 / T2-N3: 未知结果锁禁用放弃更改、校验错禁保存与拦截 Ctrl+S、409 重载失败显「放弃草稿」、更多菜单去 role=menu', async () => {
    const user = userEvent.setup()

    // 1. T2-W2: 校验错误态禁用 DirtySaveBar 保存按钮、显示校验错误文案并拦截 Ctrl+S，同时 Ctrl+Shift+S 不触发保存
    const valHarness = renderProxyHarness()
    await screen.findByRole('combobox', { name: '默认出口模式' })
    await selectRadixOption(user, '默认出口模式', '自定义代理地址')
    const customInput = await screen.findByLabelText('默认出口自定义代理地址')
    await user.clear(customInput)
    await user.type(customInput, 'not-a-valid-proxy-url')

    // Ctrl+Shift+S 不触发保存确认弹窗
    await user.keyboard('{Control>}{Shift>}s{/Shift}{/Control}')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    // 点击保存触发本地校验错误 -> DirtySaveBar 保存按钮禁用并切换错误文案
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
    expect(
      await screen.findByText('存在代理校验错误，请修正后再保存'),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: /保存出口配置/ }),
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: '放弃更改' }),
    ).not.toBeDisabled()

    // 存在校验错误时 Ctrl+S 被拦截，不弹出确认保存弹窗
    await user.keyboard('{Control>}s{/Control}')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()

    // 修正为合法地址后错误清除、保存钮恢复可用
    await user.clear(customInput)
    await user.type(customInput, 'http://127.0.0.1:7890')
    expect(
      screen.getByRole('button', { name: /保存出口配置/ }),
    ).not.toBeDisabled()

    // T2-W3: 代理组与命名配置更多菜单不使用 role="menu" / role="menuitem"
    await user.click(
      screen.getByRole('button', { name: '代理组 时间窗出口组 更多操作' }),
    )
    expect(screen.queryByRole('menu')).not.toBeInTheDocument()
    expect(screen.queryByRole('menuitem')).not.toBeInTheDocument()
    expect(
      await screen.findByRole('button', { name: '删除代理组 时间窗出口组' }),
    ).toBeInTheDocument()
    await user.keyboard('{Escape}')
    valHarness.unmount()

    // 2. T2-W1: 结果未知锁定时「放弃更改」同样禁用，禁止绕过未核验锁，须先点「刷新并核对状态」
    let unknownReads = 0
    const unknownHarness = renderProxyHarness({
      overrides: {
        getProxySettings: vi.fn(async () => {
          unknownReads += 1
          return makeDefaultSettings({
            generation: 4 + (unknownReads > 1 ? 1 : 0),
          })
        }),
        updateProxySettings: vi.fn(async () => {
          throw new ConsoleServiceError({
            kind: 'network_unknown',
            code: 'request_timeout',
            message: 'timeout',
            outcomeUnknown: true,
          })
        }),
      },
    })
    await screen.findByRole('combobox', { name: '备用出口模式' })
    await selectRadixOption(user, '备用出口模式', '明确直连')
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
    const confirmDlg = await screen.findByRole('dialog')
    await user.click(
      within(confirmDlg).getByRole('button', { name: '确认保存' }),
    )

    await screen.findByRole('button', { name: '刷新并核对状态' })
    expect(
      screen.getByRole('button', { name: /保存出口配置/ }),
    ).toBeDisabled()
    expect(
      screen.getByRole('button', { name: '放弃更改' }),
    ).toBeDisabled()

    await user.click(screen.getByRole('button', { name: '刷新并核对状态' }))
    await waitFor(() => {
      expect(
        screen.queryByRole('button', { name: '刷新并核对状态' }),
      ).not.toBeInTheDocument()
    })
    unknownHarness.unmount()

    // 3. T2-N3: 409 冲突且重载失败时，按钮文案为「放弃草稿」而非「放弃草稿并加载最新」
    let conflictReads = 0
    const reloadFailHarness = renderProxyHarness({
      overrides: {
        getProxySettings: vi.fn(async () => {
          conflictReads += 1
          if (conflictReads === 1) return makeDefaultSettings({ generation: 4 })
          throw new ConsoleServiceError({
            kind: 'unavailable',
            status: 503,
            code: 'config_unavailable',
            message: 'reload failed',
          })
        }),
        updateProxySettings: vi.fn(async () => {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'generation_conflict',
            message: 'conflict',
            conflictGeneration: 5,
          })
        }),
      },
    })
    await screen.findByRole('combobox', { name: '备用出口模式' })
    await selectRadixOption(user, '备用出口模式', '明确直连')
    await user.click(screen.getByRole('button', { name: /保存出口配置/ }))
    const cDlg = await screen.findByRole('dialog')
    await user.click(within(cDlg).getByRole('button', { name: '确认保存' }))

    const conflictBox = await screen.findByLabelText('出口配置版本冲突对比')
    expect(
      within(conflictBox).getByRole('button', { name: '放弃草稿' }),
    ).toBeInTheDocument()
    expect(
      within(conflictBox).queryByRole('button', { name: '放弃草稿并加载最新' }),
    ).not.toBeInTheDocument()
    reloadFailHarness.unmount()
  })
})

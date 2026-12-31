import { useCallback, useState } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Toaster } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createAbortError } from '@/api/http'
import { sanitizeSafeErrorText } from '@/api/schemas'
import {
  ConsoleServiceError,
  type AccountBatchUpdateInput,
  type AccountBatchUpdateResult,
  type AccountClearCooldownResult,
  type AccountCreateBatchInput,
  type AccountCreateBatchResult,
  type AccountDeleteInput,
  type AccountDeleteResult,
  type AccountGroupBindInput,
  type AccountGroupBindResult,
  type AccountGroupDeleteResult,
  type AccountGroupDetail,
  type AccountGroupsCatalog,
  type AccountGroupSaveInput,
  type AccountGroupSaveResult,
  type AccountListQuery,
  type AccountListResult,
  type AccountProbeInput,
  type AccountProbeResult,
  type AccountRecord,
  type AccountRefreshInput,
  type AccountRefreshResult,
  type AccountUpdateInput,
  type AccountUpdateResult,
  type AccountUsageSnapshot,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type OpaqueAccountIdsQuery,
  type OpaqueAccountIdsResult,
  type RevealedAccountCredentials,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import type { AccountsUrlSearch } from '@/lib/routes'
import { TooltipProvider } from '@/components/ui/tooltip'
import { AccountsPage } from './AccountsPage'
import {
  resolveSafeMutationErrorMessage,
  serializeProxyConfig,
} from './accountFormUtils'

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

const DEFAULT_WRITE_META = {
  generation: 10,
  currentGeneration: 10,
  previousGeneration: 9,
  idempotent: false,
  degraded: false,
}

const SAMPLE_ACCOUNTS: AccountRecord[] = [
  {
    id: 'acc-opaque-cgpt-01',
    identifier: 'cg***@example.com',
    channel: 'chatgpt',
    routeLine: 'codex',
    sourceType: 'codex',
    accountType: 'plus',
    rawStatus: '限流',
    status: 'limited',
    reasonCode: 'image_cooldown',
    statusSummary: '生图冷却中',
    statusReason: '账号处于生图冷却窗口',
    groupId: 'grp-prod',
    group: '生产主力组',
    proxy: 'http://user:[REDACTED]@proxy.internal:8080',
    notes: '核心生图号',
    hasAccessToken: true,
    hasRefreshToken: true,
    hasSessionToken: false,
    hasCookie: false,
    meterKind: 'quota',
    quotaState: 'unlimited',
    quotaValue: null,
    quota: { kind: 'unlimited', unit: 'images_per_day', label: '不限' },
    lastCheckedAt: '2026-12-28T10:00:00.000Z',
    lastUsedAt: '2026-12-28T09:50:00.000Z',
    imageCooldownUntil: '2026-12-28T11:00:00.000Z',
    uploadCooldownUntil: null,
    dailyImageCount: 5,
  },
  {
    id: 'acc-opaque-vvfy-02',
    identifier: 'vv***@example.com',
    channel: 'vivify',
    routeLine: 'vivify',
    sourceType: 'vivify',
    accountType: 'vivify',
    rawStatus: '正常',
    status: 'normal',
    reasonCode: 'normal',
    statusSummary: '正常可用',
    statusReason: '账号有效',
    groupId: null,
    group: '未分组',
    proxy: 'direct',
    notes: '',
    hasAccessToken: false,
    hasRefreshToken: false,
    hasSessionToken: true,
    hasCookie: true,
    meterKind: 'credits',
    quotaState: 'known',
    quotaValue: 0,
    quota: { kind: 'numeric', unit: 'credits', remaining: 0, label: '0 积分' },
    lastCheckedAt: '2026-12-28T10:05:00.000Z',
    lastUsedAt: null,
    imageCooldownUntil: null,
    uploadCooldownUntil: null,
    dailyImageCount: 0,
  },
]

function createControllableAuth(initialEpoch = 1) {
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
  const emit = () => listeners.forEach((fn) => fn())

  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    initialize: async () => session,
    recheckSetup: async () => session,
    recheckSession: async () => session,
    login: async () => session,
    logout: async () => ({ status: 'logged_out' }),
  }

  return {
    auth,
    bumpEpoch: () => {
      session = { ...session, sessionEpoch: session.sessionEpoch + 1 }
      emit()
    },
    logoutNow: () => {
      session = {
        ...session,
        phase: 'unauthenticated',
        authenticated: false,
        sessionEpoch: session.sessionEpoch + 1,
      }
      emit()
    },
  }
}

function createF2AccountsHarness(options?: {
  initialSearch?: AccountsUrlSearch
  items?: AccountRecord[]
  totalAll?: number
  channelTotal?: number | null
  filteredTotal?: number
  summaryDegraded?: boolean
  groupsCatalog?: AccountGroupsCatalog
  createAccounts?: (
    input: AccountCreateBatchInput,
  ) => Promise<AccountCreateBatchResult>
  updateAccount?: (input: AccountUpdateInput) => Promise<AccountUpdateResult>
  deleteAccounts?: (input: AccountDeleteInput) => Promise<AccountDeleteResult>
  batchUpdateAccounts?: (
    input: AccountBatchUpdateInput,
  ) => Promise<AccountBatchUpdateResult>
  bindAccountsGroup?: (
    input: AccountGroupBindInput,
  ) => Promise<AccountGroupBindResult>
  clearAccountCooldown?: (
    accountId: string,
  ) => Promise<AccountClearCooldownResult>
  refreshAccounts?: (
    input: AccountRefreshInput,
  ) => Promise<AccountRefreshResult>
  probeAccounts?: (input?: AccountProbeInput) => Promise<AccountProbeResult>
  fetchOpaqueAccountIds?: (
    query: OpaqueAccountIdsQuery,
  ) => Promise<OpaqueAccountIdsResult>
  saveAccountGroup?: (
    input: AccountGroupSaveInput,
  ) => Promise<AccountGroupSaveResult>
  deleteAccountGroup?: (groupId: string) => Promise<AccountGroupDeleteResult>
  revealAccountCredentials?: (
    accountId: string,
  ) => Promise<RevealedAccountCredentials>
  getAccountUsage?: (accountId: string) => Promise<AccountUsageSnapshot>
}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const authCtrl = createControllableAuth(1)
  let currentGroups: AccountGroupDetail[] = options?.groupsCatalog?.groups ?? [
    {
      id: 'grp-prod',
      name: '生产主力组',
      proxy: 'group:pg-hk',
      proxyGroupId: 'pg-hk',
      enabled: true,
      notes: '核心分组',
      accountCount: 3,
    },
  ]
  const proxyGroups = options?.groupsCatalog?.proxyGroups ?? [
    { id: 'pg-hk', name: '香港高优代理组', enabled: true, memberCount: 4 },
  ]
  const listItems = options?.items ?? SAMPLE_ACCOUNTS

  const spies = {
    listAccounts: vi.fn(
      async (query: AccountListQuery): Promise<AccountListResult> => ({
        items: listItems,
        filteredTotal: options?.filteredTotal ?? listItems.length,
        channelTotal:
          options?.channelTotal !== undefined
            ? options.channelTotal
            : listItems.length,
        totalAll: options?.totalAll ?? 24,
        page: query.page,
        pageSize: query.pageSize,
        totalPages: 1,
        availableGroups: [
          { id: '__ungrouped__', name: '未分组' },
          ...currentGroups.map((g) => ({ id: g.id, name: g.name })),
        ],
        snapshotAt: '2026-12-28T10:10:00.000Z',
        summarySnapshotAt: '2026-12-28T10:10:00.000Z',
        summaryDegraded: options?.summaryDegraded ?? false,
      }),
    ),
    getAccountGroupsCatalog: vi.fn(
      async (): Promise<AccountGroupsCatalog> => ({
        groups: [...currentGroups],
        proxyGroups: [...proxyGroups],
        generation: 10,
      }),
    ),
    saveAccountGroup: vi.fn(
      options?.saveAccountGroup ??
        (async (input: AccountGroupSaveInput): Promise<AccountGroupSaveResult> => {
          const nextGroup: AccountGroupDetail = {
            id: input.id || 'grp-new',
            name: input.name,
            proxy: input.proxy ?? '',
            proxyGroupId: input.proxyGroupId ?? '',
            enabled: input.enabled ?? true,
            notes: input.notes ?? '',
            accountCount: 0,
          }
          const idx = currentGroups.findIndex((g) => g.id === nextGroup.id)
          if (idx >= 0) {
            currentGroups = currentGroups.map((g) =>
              g.id === nextGroup.id
                ? { ...nextGroup, accountCount: g.accountCount }
                : g,
            )
          } else {
            currentGroups = [...currentGroups, nextGroup]
          }
          return {
            ...DEFAULT_WRITE_META,
            group: nextGroup,
            groups: [...currentGroups],
            proxyGroups: [...proxyGroups],
          }
        }),
    ),
    deleteAccountGroup: vi.fn(
      options?.deleteAccountGroup ??
        (async (groupId: string): Promise<AccountGroupDeleteResult> => {
          currentGroups = currentGroups.filter((g) => g.id !== groupId)
          return {
            ...DEFAULT_WRITE_META,
            deleted: groupId,
            groups: [...currentGroups],
            proxyGroups: [...proxyGroups],
            items: [],
          }
        }),
    ),
    createAccounts: vi.fn(
      options?.createAccounts ??
        (async (input: AccountCreateBatchInput): Promise<AccountCreateBatchResult> => ({
          ...DEFAULT_WRITE_META,
          added: input.accounts?.length ?? 0,
          skipped: 0,
          refreshed: input.refresh ? (input.accounts?.length ?? 0) : 0,
          refreshDeferred: false,
          errors: [],
          items: [],
        })),
    ),
    updateAccount: vi.fn(
      options?.updateAccount ??
        (async (): Promise<AccountUpdateResult> => ({
          ...DEFAULT_WRITE_META,
          item: listItems[0] ?? null,
          items: [],
        })),
    ),
    deleteAccounts: vi.fn(
      options?.deleteAccounts ??
        (async (input: AccountDeleteInput): Promise<AccountDeleteResult> => ({
          ...DEFAULT_WRITE_META,
          removed: input.accountIds.length,
          items: [],
        })),
    ),
    batchUpdateAccounts: vi.fn(
      options?.batchUpdateAccounts ??
        (async (input: AccountBatchUpdateInput): Promise<AccountBatchUpdateResult> => ({
          ...DEFAULT_WRITE_META,
          updated: input.accountIds.length,
          errors: [],
          items: [],
        })),
    ),
    bindAccountsGroup: vi.fn(
      options?.bindAccountsGroup ??
        (async (input: AccountGroupBindInput): Promise<AccountGroupBindResult> => ({
          ...DEFAULT_WRITE_META,
          updated: input.accountIds.length,
          errors: [],
          groupId: input.groupId,
          groups: [...currentGroups],
          proxyGroups: [...proxyGroups],
          items: [],
        })),
    ),
    clearAccountCooldown: vi.fn(
      options?.clearAccountCooldown ??
        (async (accountId: string): Promise<AccountClearCooldownResult> => ({
          cleared: true,
          accountId,
          channelId: 'chatgpt',
          isCodex: true,
          clearedDisk: true,
          clearedPool: true,
          clearedTracker: true,
          item: null,
        })),
    ),
    refreshAccounts: vi.fn(
      options?.refreshAccounts ??
        (async (): Promise<AccountRefreshResult> => ({
          status: 'success',
          total: 1,
          updated: 1,
          skipped: 0,
          conflict: 0,
          invalidated: 0,
          temporaryError: 0,
          results: [{ accountId: 'acc-opaque-cgpt-01', outcome: 'updated' }],
        })),
    ),
    probeAccounts: vi.fn(
      options?.probeAccounts ??
        (async (): Promise<AccountProbeResult> => ({
          currentAvailable: 10,
          currentQuota: 100,
          estimatedAvailable: 10,
          estimatedQuota: 100,
          unconfirmedAvailable: 0,
          unknownQuotaCount: 0,
          poolFreshnessSeconds: 0,
          poolLastCheckedAt: '2026-12-28T10:20:00.000Z',
          poolRefreshed: 5,
          poolRefreshErrors: ['临时上游限流'],
          probed: { ok: 4, exhausted: 1, invalid: 1, unreachable: 2 },
          generation: 11,
          currentGeneration: 11,
          previousGeneration: 10,
          degraded: false,
        })),
    ),
    fetchOpaqueAccountIds: vi.fn(
      options?.fetchOpaqueAccountIds ??
        (async (): Promise<OpaqueAccountIdsResult> => ({
          idMode: 'opaque',
          accountIds: ['acc-opaque-cgpt-01', 'acc-opaque-vvfy-02'],
          total: 2,
          asOf: '2026-12-28T10:15:00.000Z',
        })),
    ),
    revealAccountCredentials: vi.fn(
      options?.revealAccountCredentials ??
        (async (accountId: string): Promise<RevealedAccountCredentials> => ({
          accountId,
          accessToken: 'at_full_secret_access_marker_8811',
          refreshToken: 'rt_12chars!!',
          sessionToken: 'sess_full_secret_marker_8822',
          cookie: 'cf_clearance=cookie_secret_marker_8833; sid=1',
        })),
    ),
    getAccountUsage: vi.fn(
      options?.getAccountUsage ??
        (async (): Promise<AccountUsageSnapshot> => ({
          items: [
            {
              id: 'use-1',
              ts: 1735380000,
              traceId: 'trace-safe-001',
              channel: 'chatgpt',
              accountId: 'acc-opaque-cgpt-01',
              action: 'generate',
              model: 'gpt-image-2.6',
              result: 'ok',
              upstreamId: 'up-01',
              elapsedMs: 1450,
              cost: { kind: 'quota', quota: 1 },
            },
          ],
          total: 1,
          limit: 200,
          offset: 0,
        })),
    ),
  }

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: async () => {
      throw new Error('unused')
    },
    getChannelCatalog: async () => {
      throw new Error('unused')
    },
    getOverviewCalls: async () => {
      throw new Error('unused')
    },
    listAccounts: spies.listAccounts,
    getAccountGroupsCatalog: spies.getAccountGroupsCatalog,
    saveAccountGroup: spies.saveAccountGroup,
    deleteAccountGroup: spies.deleteAccountGroup,
    createAccounts: spies.createAccounts,
    updateAccount: spies.updateAccount,
    deleteAccounts: spies.deleteAccounts,
    batchUpdateAccounts: spies.batchUpdateAccounts,
    bindAccountsGroup: spies.bindAccountsGroup,
    clearAccountCooldown: spies.clearAccountCooldown,
    refreshAccounts: spies.refreshAccounts,
    probeAccounts: spies.probeAccounts,
    fetchOpaqueAccountIds: spies.fetchOpaqueAccountIds,
    revealAccountCredentials: spies.revealAccountCredentials,
    getAccountUsage: spies.getAccountUsage,
  }

  function Harness() {
    const [urlSearch, setUrlSearch] = useState<AccountsUrlSearch>(
      () => options?.initialSearch ?? { page_size: 20 },
    )
    const handleUpdateUrlSearch = useCallback((next: AccountsUrlSearch) => {
      setUrlSearch(next)
    }, [])
    return (
      <QueryClientProvider client={queryClient}>
        <ConsoleServicesProvider value={{ auth: authCtrl.auth, dataSource }}>
          <Toaster />
          <h1 id="console-page-heading" tabIndex={-1}>
            账号管理
          </h1>
          <AccountsPage
            urlSearch={urlSearch}
            onUpdateUrlSearch={handleUpdateUrlSearch}
          />
        </ConsoleServicesProvider>
      </QueryClientProvider>
    )
  }

  const utils = render(
    <main>
      <Harness />
    </main>,
    { wrapper: TooltipProvider },
  )

  return {
    ...utils,
    queryClient,
    spies,
    authCtrl,
  }
}

describe('F2 账号管理全功能与安全不变量测试', () => {
  beforeEach(() => {
    window.localStorage.clear()
    window.sessionStorage.clear()
    window.matchMedia = vi.fn().mockImplementation(() => ({
      matches: false,
      media: '',
      onchange: null,
      addListener: vi.fn(),
      removeListener: vi.fn(),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      dispatchEvent: vi.fn(() => true),
    }))
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('四线路手动新增：严格区分空额度与明确 0、支持显式 direct 代理、ChatGPT(refresh=true) 与 Vivify(refresh=false) 独立提交', async () => {
    const user = userEvent.setup()
    const { spies } = createF2AccountsHarness({
      createAccounts: async (input) => ({
        ...DEFAULT_WRITE_META,
        added: 1,
        skipped: 0,
        refreshed: 0,
        refreshDeferred: Boolean(input.refresh),
        errors: [],
        items: [],
      }),
    })

    await screen.findByText('cg***@example.com')

    // 打开添加账号弹窗
    await user.click(screen.getByRole('button', { name: '添加账号' }))
    const dialog = await screen.findByRole('dialog')

    // 切换至 Codex：自动预填 accountType='plus'，输入明确 0 额度与显式 direct 代理
    await user.click(within(dialog).getByRole('radio', { name: /Codex 线路/ }))
    expect(within(dialog).getByLabelText('套餐 / 类型')).toHaveValue('plus')

    await user.type(
      within(dialog).getByLabelText('Access Token（必填）'),
      'at_codex_manual_001',
    )
    await user.type(
      within(dialog).getByLabelText('初始额度（可选，0 明确表示零额）'),
      '0',
    )
    await user.click(
      within(dialog).getByRole('combobox', { name: '新增账号代理模式' }),
    )
    await user.click(
      screen.getByRole('option', { name: '显式直连' }),
    )

    await user.click(within(dialog).getByRole('button', { name: '确认添加' }))

    await waitFor(() => {
      expect(spies.createAccounts).toHaveBeenCalledTimes(1)
    })
    expect(spies.createAccounts).toHaveBeenLastCalledWith({
      accounts: [
        expect.objectContaining({
          channelId: 'chatgpt',
          sourceType: 'codex',
          accountType: 'plus',
          accessToken: 'at_codex_manual_001',
          quota: 0,
          proxy: 'direct',
        }),
      ],
      tokens: [],
      refresh: true,
      returnItems: true,
    })
    expect(
      await within(dialog).findByText(/刷新已延后/),
    ).toBeInTheDocument()

    // 切换至 Vivify：不填凭据校验拦截 0 请求；填 Session + 留空额度提交 refresh=false 且省略 quota
    await user.click(within(dialog).getByRole('radio', { name: /^Vivify/ }))
    await user.clear(
      within(dialog).getByLabelText('初始积分（可选，0 明确表示零额）'),
    )
    await user.click(within(dialog).getByRole('button', { name: '确认添加' }))
    expect(spies.createAccounts).toHaveBeenCalledTimes(1)
    expect(
      await within(dialog).findByRole('alert'),
    ).toHaveTextContent('至少需要填写 Session Token 或 Cookie')

    await user.type(
      within(dialog).getByLabelText('Session Token（与 Cookie 至少填一项）'),
      'sess_vivify_manual_002',
    )
    await user.click(within(dialog).getByRole('button', { name: '确认添加' }))

    await waitFor(() => {
      expect(spies.createAccounts).toHaveBeenCalledTimes(2)
    })
    const secondPayload = spies.createAccounts.mock.calls[1]![0]
    expect(secondPayload.refresh).toBe(false)
    expect(secondPayload.accounts?.[0]).toMatchObject({
      channelId: 'vivify',
      sourceType: 'vivify',
      sessionToken: 'sess_vivify_manual_002',
    })
    expect(secondPayload.accounts?.[0]).not.toHaveProperty('quota')
  })

  it('编辑原地提交：不改凭据省略替换字段、未改遮罩代理省略 proxy；404/409 诚实提示且绝不误走新增', async () => {
    const user = userEvent.setup()
    let mode: 'ok' | 'not_found' | 'conflict' = 'ok'
    const { spies } = createF2AccountsHarness({
      updateAccount: async () => {
        if (mode === 'not_found') {
          throw new ConsoleServiceError({
            kind: 'validation',
            status: 404,
            code: 'not_found',
            message: 'account not found',
          })
        }
        if (mode === 'conflict') {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'generation_conflict',
            message: 'generation mismatch',
          })
        }
        return { ...DEFAULT_WRITE_META, item: SAMPLE_ACCOUNTS[0]!, items: [] }
      },
    })

    await user.click(
      await screen.findByRole('button', { name: '查看 cg***@example.com 详情' }),
    )
    const drawer = await screen.findByRole('dialog')

    // 切到「编辑与凭据」页签：不再提供与 OpenAPI AccountUpdateRequest 不兼容的备注输入框
    await user.click(within(drawer).getByRole('button', { name: '编辑与凭据' }))
    expect(within(drawer).queryByLabelText('备注')).not.toBeInTheDocument()

    const typeInput = await within(drawer).findByLabelText('套餐 / 类型标识')
    await user.clear(typeInput)
    await user.type(typeInput, 'team')

    await user.click(within(drawer).getByRole('button', { name: '保存修改' }))

    await waitFor(() => {
      expect(spies.updateAccount).toHaveBeenCalledTimes(1)
    })
    const sent = spies.updateAccount.mock.calls[0]![0]
    expect(sent.accountId).toBe('acc-opaque-cgpt-01')
    expect(sent.accountType).toBe('team')
    expect(sent).not.toHaveProperty('notes')
    expect(sent).not.toHaveProperty('proxy')
    expect(sent).not.toHaveProperty('newAccessToken')
    expect(sent).not.toHaveProperty('refreshToken')
    expect(spies.createAccounts).toHaveBeenCalledTimes(0)

    // 404 未找到明确提示不误走新增
    mode = 'not_found'
    await user.click(within(drawer).getByRole('button', { name: '保存修改' }))
    expect(await within(drawer).findByRole('alert')).toHaveTextContent(
      /未找到该账号（404）/,
    )
    expect(spies.createAccounts).toHaveBeenCalledTimes(0)

    // 409 版本冲突清晰提示先刷新重读
    mode = 'conflict'
    await user.click(within(drawer).getByRole('button', { name: '保存修改' }))
    expect(await within(drawer).findByRole('alert')).toHaveTextContent(
      /版本冲突 409/,
    )
  })

  it('分组管理增删不删账号与底栏勾选绑定/解绑（__ungrouped__ 转空串）及启禁/删除', async () => {
    const user = userEvent.setup()
    const { spies } = createF2AccountsHarness()

    await screen.findByText('cg***@example.com')

    // 1. 通过「更多管理操作」打开分组管理：新建分组（createOnly=true）+ StretchSwitch + 重名拦截 + 删除分组确认显示受影响账号数
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(await screen.findByRole('button', { name: '分组管理' }))
    const modal = await screen.findByRole('dialog')

    // 确认启用开关换装为真正的 StretchSwitch (role="switch" + .dk-stretch-sw)
    const groupEnableSwitch = within(modal).getByRole('switch', {
      name: '启用该分组',
    })
    expect(groupEnableSwitch.className).toContain('dk-stretch-sw')
    expect(groupEnableSwitch).toHaveAttribute('aria-checked', 'true')

    // 重名校验（忽略空白与大小写）拦截 0 请求
    await user.type(within(modal).getByLabelText('分组名称（必填）'), '  生产主力组 ')
    await user.click(within(modal).getByRole('button', { name: '新建分组' }))
    expect(await within(modal).findByRole('alert')).toHaveTextContent(
      '分组名称已存在',
    )
    expect(spies.saveAccountGroup).toHaveBeenCalledTimes(0)

    // 新建唯一名称分组 + 显式直连代理
    await user.clear(within(modal).getByLabelText('分组名称（必填）'))
    await user.type(within(modal).getByLabelText('分组名称（必填）'), '实验备用组')
    await user.click(
      within(modal).getByRole('combobox', { name: '分组代理模式' }),
    )
    await user.click(
      screen.getByRole('option', { name: '显式直连' }),
    )
    await user.click(within(modal).getByRole('button', { name: '新建分组' }))

    await waitFor(() => {
      expect(spies.saveAccountGroup).toHaveBeenCalledWith(
        expect.objectContaining({
          name: '实验备用组',
          proxy: 'direct',
          createOnly: true,
        }),
      )
    })

    // 删除「生产主力组」：确认弹窗明确展示 3 个受影响账号且不删除账号
    await user.click(
      within(modal).getByRole('button', { name: '删除分组 生产主力组' }),
    )
    const dialogs = screen.getAllByRole('dialog')
    const confirmDialog = dialogs[dialogs.length - 1]!
    expect(confirmDialog).toHaveTextContent('3 个')
    expect(confirmDialog).toHaveTextContent('仅解散分组，保留账号变为未分组')
    await user.click(
      within(confirmDialog).getByRole('button', { name: '确认解散分组' }),
    )

    await waitFor(() => {
      expect(spies.deleteAccountGroup).toHaveBeenCalledWith('grp-prod')
    })
    expect(spies.deleteAccounts).toHaveBeenCalledTimes(0)

    await user.click(within(modal).getByRole('button', { name: '关闭' }))

    // 2. BulkActionDock 勾选解绑分组（__ungrouped__ -> ''）与禁用
    await user.click(
      screen.getByRole('checkbox', { name: '选择账号 cg***@example.com' }),
    )
    const bulkBar = screen.getByRole('region', { name: '本页批量选择栏' })
    expect(bulkBar).toHaveAttribute('data-slot', 'bulk-action-dock')
    await user.click(within(bulkBar).getByRole('button', { name: '分组' }))
    await user.click(
      await screen.findByRole('button', { name: '取消分组（变为未分组）' }),
    )

    await waitFor(() => {
      expect(spies.bindAccountsGroup).toHaveBeenCalledWith({
        accountIds: ['acc-opaque-cgpt-01'],
        groupId: '',
      })
    })

    await user.click(within(bulkBar).getByRole('button', { name: '禁用' }))
    await waitFor(() => {
      expect(spies.batchUpdateAccounts).toHaveBeenCalledWith({
        accountIds: ['acc-opaque-cgpt-01'],
        action: 'disable',
        status: '禁用',
      })
    })
  })

  it('41 条批量导入（20+20+1）：Vivify/igly 输入隔离；中途停止仅发 1 批；第 2 批失败仍继续第 3 批并支持人工重试；收起不中断；超时立即停止禁重放', async () => {
    const user = userEvent.setup()

    // 1. 测试中途停止：41 条导入，首批挂起时点停止 → 仅发 1 批，剩 21 条未执行
    const firstBatchGate = createDeferred<AccountCreateBatchResult>()
    const stopHarness = createF2AccountsHarness({
      createAccounts: async () => firstBatchGate.promise,
    })

    await screen.findByText('cg***@example.com')
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(await screen.findByRole('button', { name: '批量导入' }))
    const importDialog = await screen.findByRole('dialog')

    // 先验证 Vivify 与 igly 切换不串数据
    await user.click(within(importDialog).getByRole('tab', { name: /Vivify/ }))
    await user.type(
      within(importDialog).getByLabelText('粘贴多行 Vivify 凭据'),
      'sess_only_vivify_111',
    )
    await user.click(within(importDialog).getByRole('tab', { name: /igly/ }))
    expect(
      within(importDialog).getByLabelText('粘贴多行 igly 凭据'),
    ).toHaveValue('')
    await user.type(
      within(importDialog).getByLabelText('粘贴多行 igly 凭据'),
      'sess_only_igly_222',
    )
    await user.click(within(importDialog).getByRole('tab', { name: /Vivify/ }))
    expect(
      within(importDialog).getByLabelText('粘贴多行 Vivify 凭据'),
    ).toHaveValue('sess_only_vivify_111')

    // 切回 Access Token 粘贴 41 条
    await user.click(
      within(importDialog).getByRole('tab', { name: /Access Token/ }),
    )
    const tokens41 = Array.from(
      { length: 41 },
      (_, idx) => `at_batch_item_${String(idx + 1).padStart(3, '0')}`,
    ).join('\n')
    const tokenArea = within(importDialog).getByLabelText(/粘贴多行 Access Token/)
    await user.click(tokenArea)
    await user.paste(tokens41)

    await user.click(
      within(importDialog).getByRole('button', { name: '下一步确认导入' }),
    )
    const confirmImport = screen.getAllByRole('dialog').at(-1)!
    expect(confirmImport).toHaveTextContent('41 条')
    expect(confirmImport).toHaveTextContent('3 批（每批 20 条）')
    await user.click(
      within(confirmImport).getByRole('button', { name: '确认开始导入' }),
    )

    // 第 1 批在途时点「停止」
    const progressDialog = await screen.findByRole('dialog')
    await waitFor(() => {
      expect(stopHarness.spies.createAccounts).toHaveBeenCalledTimes(1)
    })
    expect(
      stopHarness.spies.createAccounts.mock.calls[0]![0].accounts,
    ).toHaveLength(20)

    await user.click(within(progressDialog).getByRole('button', { name: '停止' }))
    await act(async () => {
      firstBatchGate.resolve({
        ...DEFAULT_WRITE_META,
        added: 18,
        skipped: 2,
        refreshed: 18,
        refreshDeferred: false,
        errors: [],
        items: [],
      })
    })

    await waitFor(() => {
      expect(progressDialog).toHaveTextContent('已手动停止')
    })
    expect(stopHarness.spies.createAccounts).toHaveBeenCalledTimes(1)
    expect(progressDialog).toHaveTextContent('21 条') // 未执行 21 条
    stopHarness.unmount()

    // 2. 测试 41 条导入（20+20+1）：第 2 批明确失败仍继续第 3 批，收起不中断，并支持人工重试第 2 批
    const batch1Gate = createDeferred<AccountCreateBatchResult>()
    let callNum = 0
    const retryHarness = createF2AccountsHarness({
      createAccounts: async (input) => {
        callNum += 1
        if (callNum === 1) return batch1Gate.promise
        if (callNum === 2) {
          throw new ConsoleServiceError({
            kind: 'server_error',
            status: 500,
            message: '临时写入失败',
          })
        }
        return {
          ...DEFAULT_WRITE_META,
          added: input.accounts?.length ?? 0,
          skipped: 0,
          refreshed: 0,
          refreshDeferred: false,
          errors: [],
          items: [],
        }
      },
    })

    await screen.findByText('cg***@example.com')
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(await screen.findByRole('button', { name: '批量导入' }))
    const importDialog2 = await screen.findByRole('dialog')
    const area2 = within(importDialog2).getByLabelText(/粘贴多行 Access Token/)
    await user.click(area2)
    await user.paste(tokens41)
    await user.click(
      within(importDialog2).getByRole('button', { name: '下一步确认导入' }),
    )
    await user.click(
      within(screen.getAllByRole('dialog').at(-1)!).getByRole('button', {
        name: '确认开始导入',
      }),
    )

    // 第 1 批在途时点击「收起」：弹窗隐藏但继续跑完 3 批
    const prog2 = await screen.findByRole('dialog')
    await user.click(within(prog2).getByRole('button', { name: '收起' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    await act(async () => {
      batch1Gate.resolve({
        ...DEFAULT_WRITE_META,
        added: 20,
        skipped: 0,
        refreshed: 20,
        refreshDeferred: false,
        errors: [],
        items: [],
      })
    })

    await waitFor(() => {
      expect(retryHarness.spies.createAccounts).toHaveBeenCalledTimes(3)
    })
    expect(
      retryHarness.spies.createAccounts.mock.calls.map(
        (c) => c[0].accounts?.length,
      ),
    ).toEqual([20, 20, 1])

    // 通过工具栏迷你进度胶囊重新展开并人工重试明确失败批（仅重发失败的第 2 批 20 条）
    await user.click(screen.getByRole('button', { name: '展开批处理进度' }))
    const restoredProg = await screen.findByRole('dialog')
    expect(restoredProg).toHaveTextContent('1 批（20 条）')

    await user.click(
      within(restoredProg).getByRole('button', { name: /重试失败批次/ }),
    )
    await waitFor(() => {
      expect(retryHarness.spies.createAccounts).toHaveBeenCalledTimes(4)
    })
    expect(
      retryHarness.spies.createAccounts.mock.calls[3]![0].accounts,
    ).toHaveLength(20)
    await waitFor(() => {
      expect(restoredProg).toHaveTextContent('全部批次处理完成')
    })
    retryHarness.unmount()

    // 3. 测试遇超时/结果未知（outcomeUnknown=true）：立即停止后续批次，严禁自动重放
    let unknownCall = 0
    const unknownHarness = createF2AccountsHarness({
      createAccounts: async () => {
        unknownCall += 1
        throw new ConsoleServiceError({
          kind: 'network_unknown',
          message: '请求超时',
          outcomeUnknown: true,
        })
      },
    })
    await screen.findByText('cg***@example.com')
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(await screen.findByRole('button', { name: '批量导入' }))
    const importDialog3 = await screen.findByRole('dialog')
    const area3 = within(importDialog3).getByLabelText(/粘贴多行 Access Token/)
    await user.click(area3)
    await user.paste(tokens41)
    await user.click(
      within(importDialog3).getByRole('button', { name: '下一步确认导入' }),
    )
    await user.click(
      within(screen.getAllByRole('dialog').at(-1)!).getByRole('button', {
        name: '确认开始导入',
      }),
    )

    const prog3 = await screen.findByRole('dialog')
    await waitFor(() => {
      expect(prog3).toHaveTextContent('结果未知')
    })
    expect(unknownCall).toBe(1)
    expect(prog3).toHaveTextContent('切勿自动重放')
    expect(prog3).toHaveTextContent('21 条') // 后 21 条未执行
    expect(
      within(prog3).queryByRole('button', { name: /重试失败批次/ }),
    ).not.toBeInTheDocument()
    unknownHarness.unmount()
  })

  it('101 条顶栏范围删除（50+50+1）：先取 opaque IDs、渠道/无筛选升级强确认 DELETE、中批失败诚实展示批与条数且不传 as_task=true', async () => {
    const user = userEvent.setup()
    const ids101 = Array.from(
      { length: 101 },
      (_, idx) => `acc-opaque-del-${String(idx + 1).padStart(3, '0')}`,
    )

    let deleteCallCount = 0
    const { spies } = createF2AccountsHarness({
      initialSearch: { page_size: 20 },
      fetchOpaqueAccountIds: async () => ({
        idMode: 'opaque',
        accountIds: ids101,
        total: 101,
        asOf: '2026-12-28T10:30:00.000Z',
      }),
      deleteAccounts: async (input) => {
        deleteCallCount += 1
        if (deleteCallCount === 2) {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            message: 'generation mismatch',
          })
        }
        return {
          ...DEFAULT_WRITE_META,
          removed: input.accountIds.length,
          items: [],
        }
      },
    })

    await screen.findByText('cg***@example.com')

    // 1. 当前无任何筛选条件点击「删除当前筛选」→ 等价全池，自动升级强制输入 DELETE
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(
      await screen.findByRole('button', { name: '删除当前筛选' }),
    )

    await waitFor(() => {
      expect(spies.fetchOpaqueAccountIds).toHaveBeenCalledTimes(1)
    })
    const confirmDialog = await screen.findByRole('dialog')
    expect(confirmDialog).toHaveTextContent('101 条')
    expect(confirmDialog).toHaveTextContent('3 批（每批 50 条）')
    expect(confirmDialog).toHaveTextContent('等价全池删除')

    const confirmBtn = within(confirmDialog).getByRole('button', {
      name: '确认开始删除',
    })
    expect(confirmBtn).toBeDisabled()

    // 未输入正确 DELETE 前无法提交；输入错误短语仍禁用
    const phraseInput = within(confirmDialog).getByPlaceholderText('DELETE')
    await user.type(phraseInput, 'delete')
    expect(confirmBtn).toBeDisabled()
    expect(spies.deleteAccounts).toHaveBeenCalledTimes(0)

    // 精确输入 DELETE 后启用并提交 → 50 + 50 + 1 三批串行
    await user.clear(phraseInput)
    await user.type(phraseInput, 'DELETE')
    expect(confirmBtn).toBeEnabled()
    await user.click(confirmBtn)

    await waitFor(() => {
      expect(spies.deleteAccounts).toHaveBeenCalledTimes(3)
    })
    expect(
      spies.deleteAccounts.mock.calls.map((c) => c[0].accountIds.length),
    ).toEqual([50, 50, 1])

    // 第 2 批 409 失败仍继续第 3 批，诚实展示「1 批（50 条）」与 409 冲突提示
    const progressDialog = await screen.findByRole('dialog')
    await waitFor(() => {
      expect(progressDialog).toHaveTextContent('执行结束，存在明确失败项')
    })
    expect(progressDialog).toHaveTextContent('51 条') // 已删除 50 + 1
    expect(progressDialog).toHaveTextContent('1 批（50 条）')
    expect(progressDialog).toHaveTextContent('409')
  })

  it('四类凭据安全生命周期：打开详情 0 请求、默认遮罩、按需查看/复制、切行/关抽屉/换会话立即清零且全域零残留', async () => {
    const user = userEvent.setup()
    const writeTextMock = vi.fn(async () => {})
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText: writeTextMock },
      configurable: true,
    })

    const secretAccess = 'at_full_secret_access_marker_8811'
    const secretRefreshShort = 'rt_12chars!!'
    const secretSession = 'sess_full_secret_marker_8822'
    const secretCookie = 'cf_clearance=cookie_secret_marker_8833; sid=1'

    const { queryClient, spies, authCtrl } = createF2AccountsHarness({
      revealAccountCredentials: async (accountId) => ({
        accountId,
        accessToken: secretAccess,
        refreshToken: secretRefreshShort,
        sessionToken: secretSession,
        cookie: secretCookie,
      }),
    })

    await screen.findByText('cg***@example.com')

    // 1. 打开详情抽屉默认概览页：0 次凭据读取、0 次用量读取
    await user.click(
      screen.getByRole('button', { name: '查看 cg***@example.com 详情' }),
    )
    const drawer = await screen.findByRole('dialog')
    expect(spies.revealAccountCredentials).toHaveBeenCalledTimes(0)
    expect(spies.getAccountUsage).toHaveBeenCalledTimes(0)

    // 2. 切到「编辑与凭据」页签：默认全遮罩且未调用 revealAccountCredentials；未配置项禁用
    await user.click(within(drawer).getByRole('button', { name: '编辑与凭据' }))
    expect(spies.revealAccountCredentials).toHaveBeenCalledTimes(0)
    expect(
      within(drawer).getByRole('button', { name: '查看 Session Token' }),
    ).toBeDisabled()
    expect(
      within(drawer).getByRole('button', { name: '复制 Cookie' }),
    ).toBeDisabled()

    // 扫描默认态 DOM、QueryClient、localStorage、sessionStorage 与 URL：四类明文均为 0 残留
    const scanNoSecrets = () => {
      const dom = `${document.body.innerHTML}\n${document.body.textContent ?? ''}`
      const cache = JSON.stringify(
        queryClient.getQueryCache().getAll().map((q) => ({
          k: q.queryKey,
          d: q.state.data,
          e: q.state.error,
        })),
      )
      const ls = JSON.stringify(window.localStorage)
      const ss = JSON.stringify(window.sessionStorage)
      const href = window.location.href
      for (const secret of [
        secretAccess,
        secretRefreshShort,
        secretSession,
        secretCookie,
      ]) {
        expect(dom).not.toContain(secret)
        expect(cache).not.toContain(secret)
        expect(ls).not.toContain(secret)
        expect(ss).not.toContain(secret)
        expect(href).not.toContain(secret)
      }
    }
    scanNoSecrets()

    // 3. 管理员点击「查看 Access Token」按需读取并展示明文；未展开的 Refresh Token（<=12）仅显圆点
    await user.click(
      within(drawer).getByRole('button', { name: '查看 Access Token' }),
    )
    await waitFor(() => {
      expect(spies.revealAccountCredentials).toHaveBeenCalledTimes(1)
    })
    expect(within(drawer).getByText(secretAccess)).toBeInTheDocument()
    // Refresh Token 长度为 12 -> 仅圆点，不泄露原文
    const refreshValEl = drawer.querySelector(
      '[data-credential-value="refreshToken"]',
    )
    expect(refreshValEl?.textContent).toBe('••••••••')
    expect(drawer.textContent).not.toContain(secretRefreshShort)

    // 核查 QueryClient 缓存与存储依旧 0 凭据残留（凭据仅存组件私有内存）
    const cacheAfterReveal = JSON.stringify(
      queryClient.getQueryCache().getAll().map((q) => q.state.data),
    )
    expect(cacheAfterReveal).not.toContain(secretAccess)
    expect(JSON.stringify(window.localStorage)).not.toContain(secretAccess)
    expect(JSON.stringify(window.sessionStorage)).not.toContain(secretAccess)

    // 4. 点击「复制 Refresh Token」写入剪贴板，提示仅含字段名
    await user.click(
      within(drawer).getByRole('button', { name: '复制 Refresh Token' }),
    )
    expect(writeTextMock).toHaveBeenCalledWith(secretRefreshShort)
    expect(await screen.findByText('已复制 Refresh Token')).toBeInTheDocument()

    // 5. 切离「编辑与凭据」页签（切到概览）→ 明文立即清除，再次切回时须重新遮罩并重新按需读取
    await user.click(within(drawer).getByRole('button', { name: '概览与状态' }))
    scanNoSecrets()
    await user.click(within(drawer).getByRole('button', { name: '编辑与凭据' }))
    scanNoSecrets()

    // 再次查看，然后触发 sessionEpoch 变化 → 明文立即销毁清零
    await user.click(
      within(drawer).getByRole('button', { name: '查看 Access Token' }),
    )
    await waitFor(() => {
      expect(spies.revealAccountCredentials).toHaveBeenCalledTimes(2)
    })
    expect(within(drawer).getByText(secretAccess)).toBeInTheDocument()

    act(() => {
      authCtrl.bumpEpoch()
    })
    await waitFor(() => {
      expect(document.body.textContent).not.toContain(secretAccess)
    })
    scanNoSecrets()
  })

  it('用量页签仅激活时请求、探活严格仅渠道或全池并如实区分结果、解除冷却处理 cleared=false', async () => {
    const user = userEvent.setup()
    const { spies } = createF2AccountsHarness({
      initialSearch: { page_size: 20 },
      totalAll: 24,
      channelTotal: 24,
      clearAccountCooldown: async (accountId) => ({
        cleared: false,
        accountId,
        channelId: 'chatgpt',
        isCodex: true,
        clearedDisk: false,
        clearedPool: false,
        clearedTracker: false,
        item: null,
      }),
    })

    await screen.findByText('cg***@example.com')

    // 1. 全部渠道视图下，管理操作菜单严格仅提供「探活全池账号」，绝不伪装筛选/勾选/当前渠道探活
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    const globalMenu = await screen.findByRole('dialog', {
      name: '账号管理与批量操作菜单',
    })
    expect(
      within(globalMenu).getByRole('button', { name: '探活全池账号' }),
    ).toBeInTheDocument()
    expect(
      within(globalMenu).queryByRole('button', { name: /探活当前渠道/ }),
    ).not.toBeInTheDocument()
    expect(
      within(globalMenu).queryByRole('button', { name: /探活.*筛选|探活.*已选/ }),
    ).not.toBeInTheDocument()

    // 触发全池探活 → 确认弹框展示真实 totalAll (24 个账号) → 确认后展示结构化结果
    await user.click(
      within(globalMenu).getByRole('button', { name: '探活全池账号' }),
    )
    const probeConfirmDialog = await screen.findByRole('dialog')
    expect(probeConfirmDialog).toHaveTextContent('24 个账号')
    await user.click(
      within(probeConfirmDialog).getByRole('button', { name: '确认开始探活' }),
    )

    await waitFor(() => {
      expect(spies.probeAccounts).toHaveBeenCalledWith({ sourceType: 'all' })
    })
    const probeResultDialog = await screen.findByRole('dialog')
    expect(probeResultDialog).toHaveTextContent('额度探测与巡检结果')
    expect(probeResultDialog).toHaveTextContent('临时上游限流')
    expect(probeResultDialog).toHaveTextContent('探测正常 (ok)')
    expect(probeResultDialog).toHaveTextContent('已耗尽 (exhausted)')
    expect(probeResultDialog).toHaveTextContent('已失效 (invalid)')
    expect(probeResultDialog).toHaveTextContent('不可达 (unreachable)')
    await user.click(
      within(probeResultDialog).getByRole('button', { name: '关闭' }),
    )

    // 2. 打开详情：默认不请求用量；底栏点击「解除冷却」正确处理无生效冷却；底栏无多余「关闭」按钮；删除按钮采用 danger-ghost；切到「用量记录」才发 1 次请求
    await user.click(
      screen.getByRole('button', { name: '查看 cg***@example.com 详情' }),
    )
    const drawer = await screen.findByRole('dialog')
    expect(spies.getAccountUsage).toHaveBeenCalledTimes(0)
    expect(
      within(drawer).queryByRole('button', { name: '关闭' }),
    ).not.toBeInTheDocument()
    expect(
      within(drawer).getByRole('button', { name: '删除账号' }),
    ).toHaveAttribute('data-variant', 'danger-ghost')

    await user.click(within(drawer).getByRole('button', { name: '解除冷却' }))
    await waitFor(() => {
      expect(spies.clearAccountCooldown).toHaveBeenCalledWith(
        'acc-opaque-cgpt-01',
      )
    })
    expect(
      await within(drawer).findByText(/当前无生效冷却或待验证暂停状态/),
    ).toBeInTheDocument()

    // 切到用量记录页签 -> 触发懒加载，时间严格按 UTC+8 展示并标注 (UTC+8)
    await user.click(within(drawer).getByRole('button', { name: '用量记录' }))
    await waitFor(() => {
      expect(spies.getAccountUsage).toHaveBeenCalledTimes(1)
    })
    expect(await within(drawer).findByText('gpt-image-2.6')).toBeInTheDocument()
    expect(within(drawer).getByText(/trace-safe-001/)).toBeInTheDocument()
    // 1735380000 = 2024-12-28T10:00:00Z = 2024-12-28 18:00:00 (UTC+8)
    expect(
      within(drawer).getByText(/2024-12-28 18:00:00 \(UTC\+8\)/),
    ).toBeInTheDocument()
  })

  it('附加筛选下（筛选 2 / 渠道 16）：探活与渠道删除均以渠道真实规模为准，空范围与取消 0 请求，底栏续期与删选一次提交', async () => {
    const user = userEvent.setup()
    let emptyIds = true
    const { spies } = createF2AccountsHarness({
      initialSearch: { channel: 'chatgpt', status: 'limited', page_size: 20 },
      filteredTotal: 2,
      channelTotal: 16,
      totalAll: 50,
      fetchOpaqueAccountIds: async () =>
        emptyIds
          ? {
              idMode: 'opaque',
              accountIds: [],
              total: 0,
              asOf: '2026-12-28T10:35:00.000Z',
            }
          : {
              idMode: 'opaque',
              accountIds: Array.from(
                { length: 16 },
                (_, idx) => `acc-cgpt-ch-${idx + 1}`,
              ),
              total: 16,
              asOf: '2026-12-28T10:36:00.000Z',
            },
    })

    expect(
      await screen.findByText('筛选 2 / 渠道 16 / 已选 0'),
    ).toBeInTheDocument()

    // 1. 渠道探活确认显示渠道真实数 16 个账号（绝非筛选 2），点取消 0 请求
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(
      await screen.findByRole('button', { name: '探活当前渠道（ChatGPT）' }),
    )
    const probeConfirm = await screen.findByRole('dialog')
    expect(probeConfirm).toHaveTextContent('16 个账号')
    await user.click(within(probeConfirm).getByRole('button', { name: '取消' }))
    expect(spies.probeAccounts).toHaveBeenCalledTimes(0)

    // 2. 渠道删除返回空集合 -> 0 次删除请求；非空集合调用仅传 { channel: 'chatgpt' } 且强制输入 DELETE，点取消 0 请求
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(
      await screen.findByRole('button', { name: '删除当前渠道（ChatGPT）' }),
    )
    await waitFor(() => {
      expect(spies.fetchOpaqueAccountIds).toHaveBeenCalledWith({
        channel: 'chatgpt',
      })
    })
    expect(spies.deleteAccounts).toHaveBeenCalledTimes(0)

    emptyIds = false
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(
      await screen.findByRole('button', { name: '删除当前渠道（ChatGPT）' }),
    )
    const chDelConfirm = await screen.findByRole('dialog')
    expect(chDelConfirm).toHaveTextContent('16 条')
    expect(
      within(chDelConfirm).getByPlaceholderText('DELETE'),
    ).toBeInTheDocument()
    await user.click(within(chDelConfirm).getByRole('button', { name: '取消' }))
    expect(spies.deleteAccounts).toHaveBeenCalledTimes(0)

    // 3. BulkActionDock 勾选 2 条：经「更多」弹窗确认刷新授权凭据，经「删除」一次提交删除所选
    await user.click(screen.getByRole('checkbox', { name: '全选本页账号' }))
    const bulkBar = screen.getByRole('region', { name: '本页批量选择栏' })
    await user.click(within(bulkBar).getByRole('button', { name: '更多' }))
    const moreDialog = await screen.findByRole('dialog')
    await user.click(
      within(moreDialog).getByRole('button', { name: /刷新凭据/ }),
    )
    const bulkRefreshConfirm = await screen.findByRole('dialog')
    await user.click(
      within(bulkRefreshConfirm).getByRole('button', { name: '确认刷新凭据' }),
    )
    await waitFor(() => {
      expect(spies.refreshAccounts).toHaveBeenCalledWith({
        accountIds: ['acc-opaque-cgpt-01', 'acc-opaque-vvfy-02'],
      })
    })

    await user.click(within(bulkBar).getByRole('button', { name: '删除' }))
    const bulkDeleteConfirm = await screen.findByRole('dialog')
    await user.click(
      within(bulkDeleteConfirm).getByRole('button', { name: '确认删除所选' }),
    )
    await waitFor(() => {
      expect(spies.deleteAccounts).toHaveBeenCalledTimes(1)
    })
    expect(spies.deleteAccounts).toHaveBeenLastCalledWith({
      accountIds: ['acc-opaque-cgpt-01', 'acc-opaque-vvfy-02'],
    })
  })

  it('切行与关闭抽屉立即清除上条账号明文；CPA 多文件含坏 JSON 立即整次报错停止且 0 出站', async () => {
    const user = userEvent.setup()
    const secretA = 'at_secret_row_a_marker_5511'
    const secretB = 'sess_secret_row_b_marker_6622'

    const { spies } = createF2AccountsHarness({
      revealAccountCredentials: async (accountId) =>
        accountId === 'acc-opaque-cgpt-01'
          ? { accountId, accessToken: secretA }
          : { accountId, sessionToken: secretB },
    })

    await screen.findByText('cg***@example.com')

    // 打开第 1 行查看明文
    await user.click(
      screen.getByRole('button', { name: '查看 cg***@example.com 详情' }),
    )
    const drawer1 = await screen.findByRole('dialog')
    await user.click(within(drawer1).getByRole('button', { name: '编辑与凭据' }))
    await user.click(
      within(drawer1).getByRole('button', { name: '查看 Access Token' }),
    )
    expect(await within(drawer1).findByText(secretA)).toBeInTheDocument()

    // 关闭抽屉 -> 明文彻底清除；打开第 2 行账号 -> 不残留第 1 行明文且默认不展示第 2 行明文
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(document.body.textContent).not.toContain(secretA)

    await user.click(
      screen.getByRole('button', { name: '查看 vv***@example.com 详情' }),
    )
    const drawer2 = await screen.findByRole('dialog')
    await user.click(within(drawer2).getByRole('button', { name: '编辑与凭据' }))
    expect(document.body.textContent).not.toContain(secretA)
    expect(document.body.textContent).not.toContain(secretB)
    await user.keyboard('{Escape}')

    // CPA JSON 多文件含坏 JSON：本地直接报错停止且 0 次 createAccounts 调用，错误信息不回显凭据
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(await screen.findByRole('button', { name: '批量导入' }))
    const importDialog = await screen.findByRole('dialog')
    await user.click(
      within(importDialog).getByRole('tab', { name: /CPA JSON 文件/ }),
    )
    const fileInput = within(importDialog).getByLabelText('选择 CPA JSON 文件')
    const goodFile = new File(
      [JSON.stringify({ access_token: 'at_good_secret_should_not_send' })],
      'good.json',
      { type: 'application/json' },
    )
    const badFile = new File(
      ['{"access_token": "at_bad_secret_no_echo"'],
      'bad.json',
      { type: 'application/json' },
    )
    await user.upload(fileInput, [goodFile, badFile])

    const alertEl = await within(importDialog).findByRole('alert')
    expect(alertEl).toHaveTextContent('第 2 个文件（bad.json）')
    expect(alertEl.textContent).not.toContain('at_bad_secret_no_echo')
    expect(alertEl.textContent).not.toContain('at_good_secret_should_not_send')
    expect(spies.createAccounts).toHaveBeenCalledTimes(0)
  })

  it('[C1] 批处理进行中组件卸载立即置停止标志：等待当前已发批落定即中止后续批次，绝不再发第 2 批', async () => {
    const user = userEvent.setup()
    const batch1Gate = createDeferred<AccountCreateBatchResult>()
    const { spies, unmount } = createF2AccountsHarness({
      createAccounts: async () => batch1Gate.promise,
    })

    await screen.findByText('cg***@example.com')
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(await screen.findByRole('button', { name: '批量导入' }))
    const importDialog = await screen.findByRole('dialog')
    const tokens41 = Array.from(
      { length: 41 },
      (_, idx) => `at_unmount_item_${String(idx + 1).padStart(3, '0')}`,
    ).join('\n')
    const area = within(importDialog).getByLabelText(/粘贴多行 Access Token/)
    await user.click(area)
    await user.paste(tokens41)
    await user.click(
      within(importDialog).getByRole('button', { name: '下一步确认导入' }),
    )
    await user.click(
      within(screen.getAllByRole('dialog').at(-1)!).getByRole('button', {
        name: '确认开始导入',
      }),
    )

    await waitFor(() => {
      expect(spies.createAccounts).toHaveBeenCalledTimes(1)
    })

    // 收起后直接切离页面（组件卸载）
    const progressDialog = await screen.findByRole('dialog')
    await user.click(within(progressDialog).getByRole('button', { name: '收起' }))
    unmount()

    // 当前在途第 1 批落定后，不得再发出第 2/3 批，也不抛出卸载后 setState 异常
    await act(async () => {
      batch1Gate.resolve({
        ...DEFAULT_WRITE_META,
        added: 20,
        skipped: 0,
        refreshed: 0,
        refreshDeferred: false,
        errors: [],
        items: [],
      })
      await Promise.resolve()
    })
    expect(spies.createAccounts).toHaveBeenCalledTimes(1)
  })

  it('[C2] 仅选渠道筛选时执行「删除当前筛选」等价删除整渠道，必须强制输入 DELETE 确认短语', async () => {
    const user = userEvent.setup()
    const { spies } = createF2AccountsHarness({
      initialSearch: { channel: 'chatgpt', page_size: 20 },
      filteredTotal: 12,
      channelTotal: 12,
      totalAll: 24,
      fetchOpaqueAccountIds: async () => ({
        idMode: 'opaque',
        accountIds: Array.from({ length: 12 }, (_, idx) => `acc-cgpt-${idx + 1}`),
        total: 12,
        asOf: '2026-12-28T10:40:00.000Z',
      }),
    })

    await screen.findByText('cg***@example.com')

    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(
      await screen.findByRole('button', { name: '删除当前筛选' }),
    )

    await waitFor(() => {
      expect(spies.fetchOpaqueAccountIds).toHaveBeenCalledTimes(1)
    })
    const confirmDialog = await screen.findByRole('dialog')
    expect(confirmDialog).toHaveTextContent('等价删除整条渠道全部账号')

    const confirmBtn = within(confirmDialog).getByRole('button', {
      name: '确认开始删除',
    })
    expect(confirmBtn).toBeDisabled()

    const phraseInput = within(confirmDialog).getByPlaceholderText('DELETE')
    await user.type(phraseInput, 'DELETE')
    expect(confirmBtn).toBeEnabled()
    await user.click(confirmBtn)

    await waitFor(() => {
      expect(spies.deleteAccounts).toHaveBeenCalledTimes(1)
    })
  })

  it('[W1] 原地保存替换凭据后立即清零私有明文缓存，防止继续显示或复制旧凭据', async () => {
    const user = userEvent.setup()
    const oldAccess = 'at_old_secret_credential_1111'
    const newAccess = 'at_new_secret_credential_9999'
    let currentAccess = oldAccess

    const { spies } = createF2AccountsHarness({
      revealAccountCredentials: async (accountId) => ({
        accountId,
        accessToken: currentAccess,
        refreshToken: 'rt_current_secret_2222',
      }),
      updateAccount: async (input) => {
        if (input.newAccessToken) {
          currentAccess = input.newAccessToken
        }
        return { ...DEFAULT_WRITE_META, item: SAMPLE_ACCOUNTS[0]!, items: [] }
      },
    })

    await user.click(
      await screen.findByRole('button', { name: '查看 cg***@example.com 详情' }),
    )
    const drawer = await screen.findByRole('dialog')
    await user.click(within(drawer).getByRole('button', { name: '编辑与凭据' }))

    // 1. 先按需查看旧 Access Token 明文
    await user.click(
      within(drawer).getByRole('button', { name: '查看 Access Token' }),
    )
    expect(await within(drawer).findByText(oldAccess)).toBeInTheDocument()
    expect(spies.revealAccountCredentials).toHaveBeenCalledTimes(1)

    // 2. 在编辑表单输入新 Access Token 并保存修改 -> 旧明文缓存必须立即卸载清零
    await user.type(
      within(drawer).getByLabelText('新 Access Token'),
      newAccess,
    )
    await user.click(within(drawer).getByRole('button', { name: '保存修改' }))

    await waitFor(() => {
      expect(spies.updateAccount).toHaveBeenCalledTimes(1)
    })
    expect(drawer.textContent).not.toContain(oldAccess)
    expect(within(drawer).getByLabelText('新 Access Token')).toHaveValue('')

    // 3. 再次点击「查看 Access Token」必须重新按需请求并展示最新凭据，绝不复用旧缓存
    await user.click(
      within(drawer).getByRole('button', { name: '查看 Access Token' }),
    )
    await waitFor(() => {
      expect(spies.revealAccountCredentials).toHaveBeenCalledTimes(2)
    })
    expect(await within(drawer).findByText(newAccess)).toBeInTheDocument()
    expect(drawer.textContent).not.toContain(oldAccess)
  })

  it('[W2] 会话切换或请求中止立即销毁 batchProgress 且绝不将含凭据批次压入 failedBatches', async () => {
    const user = userEvent.setup()
    const batch1Gate = createDeferred<AccountCreateBatchResult>()
    const secretToken = 'at_session_switch_secret_0001'
    const { spies, authCtrl } = createF2AccountsHarness({
      createAccounts: async () => batch1Gate.promise,
    })

    await screen.findByText('cg***@example.com')
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(await screen.findByRole('button', { name: '批量导入' }))
    const importDialog = await screen.findByRole('dialog')
    const tokens25 = [
      secretToken,
      ...Array.from(
        { length: 24 },
        (_, idx) => `at_session_switch_secret_${String(idx + 2).padStart(4, '0')}`,
      ),
    ].join('\n')
    const area = within(importDialog).getByLabelText(/粘贴多行 Access Token/)
    await user.click(area)
    await user.paste(tokens25)
    await user.click(
      within(importDialog).getByRole('button', { name: '下一步确认导入' }),
    )
    await user.click(
      within(screen.getAllByRole('dialog').at(-1)!).getByRole('button', {
        name: '确认开始导入',
      }),
    )

    await waitFor(() => {
      expect(spies.createAccounts).toHaveBeenCalledTimes(1)
    })
    expect(await screen.findByRole('dialog')).toBeInTheDocument()

    // 会话切换同时当前请求因中止抛出 AbortError -> 进度弹框立刻销毁、不发第 2 批、无失败重试按钮残留
    await act(async () => {
      authCtrl.bumpEpoch()
      batch1Gate.reject(createAbortError('会话已切换'))
      await Promise.resolve()
    })

    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    expect(
      screen.queryByRole('button', { name: '展开批处理进度' }),
    ).not.toBeInTheDocument()
    expect(spies.createAccounts).toHaveBeenCalledTimes(1)
    expect(document.body.textContent).not.toContain(secretToken)
  })

  it('[W3 & Nit 2] 句子中内嵌 JWT/令牌/Cookie/代理密码强制脱敏，自定义代理允许 socks5:// 与 socks://', () => {
    const jwt = 'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyXzEyMyJ9.sigToken99'
    const proxyErr =
      'dial proxy socks5://alice:SuperSecretPwd@198.51.100.10:1080 failed'
    const bearerErr =
      'upstream 401 with Authorization: Bearer rawBearerSecret9988'
    const cookieErr =
      'cookie cf_clearance=secret_cf_7788 and __Secure-next-auth.session-token=next_sec_9911 and session_token=st_secret_1122 rejected'
    const prefixErr =
      'keys sk-proj1234567890 / sess_abc12345 / rt_ref12345 / at_acc12345 invalid'

    const sanitizedJwt = sanitizeSafeErrorText(`token ${jwt} expired`)
    expect(sanitizedJwt).not.toContain(jwt)
    expect(sanitizedJwt).toContain('[REDACTED]')

    const sanitizedProxy = sanitizeSafeErrorText(proxyErr)
    expect(sanitizedProxy).not.toContain('SuperSecretPwd')
    expect(sanitizedProxy).not.toContain('alice')
    expect(sanitizedProxy).toContain('socks5://[REDACTED]@198.51.100.10:1080')

    const sanitizedBearer = resolveSafeMutationErrorMessage(
      new Error(bearerErr),
      'fallback',
    )
    expect(sanitizedBearer).not.toContain('rawBearerSecret9988')
    expect(sanitizedBearer).toContain('[REDACTED]')

    const sanitizedCookie = resolveSafeMutationErrorMessage(
      new ConsoleServiceError({
        kind: 'server_error',
        status: 500,
        message: cookieErr,
      }),
      'fallback',
    )
    expect(sanitizedCookie).not.toContain('secret_cf_7788')
    expect(sanitizedCookie).not.toContain('next_sec_9911')
    expect(sanitizedCookie).not.toContain('st_secret_1122')

    const sanitizedPrefix = resolveSafeMutationErrorMessage(
      new Error(prefixErr),
      'fallback',
    )
    expect(sanitizedPrefix).not.toContain('sk-proj1234567890')
    expect(sanitizedPrefix).not.toContain('sess_abc12345')
    expect(sanitizedPrefix).not.toContain('rt_ref12345')
    expect(sanitizedPrefix).not.toContain('at_acc12345')

    // 非敏感普通字段名（如 start_date / created_at_ms）不受误伤
    expect(
      sanitizeSafeErrorText('invalid start_date or created_at_ms parameter'),
    ).toBe('invalid start_date or created_at_ms parameter')

    // Nit 2: 自定义代理协议允许 socks5:// 与 socks://（与 Go internal/proxy/url.go 一致）
    expect(
      serializeProxyConfig('custom', '', 'socks5://127.0.0.1:1080'),
    ).toEqual({
      proxy: 'socks5://127.0.0.1:1080',
      proxyGroupId: '',
    })
    expect(
      serializeProxyConfig('custom', '', 'socks://127.0.0.1:1080'),
    ).toEqual({
      proxy: 'socks://127.0.0.1:1080',
      proxyGroupId: '',
    })
    expect(
      serializeProxyConfig('custom', '', 'ftp://127.0.0.1:21').error,
    ).toContain('自定义代理协议仅支持')
  })

  it('[W7 & Nit 1] 删除拉取 ID 期间变更分组筛选自动丢弃旧集合；汇总降级或目标为 0 时阻断探活确认', async () => {
    const user = userEvent.setup()
    const idsGate = createDeferred<OpaqueAccountIdsResult>()
    const { spies } = createF2AccountsHarness({
      initialSearch: { channel: 'chatgpt', page_size: 20 },
      channelTotal: 0,
      totalAll: 0,
      summaryDegraded: true,
      fetchOpaqueAccountIds: async () => idsGate.promise,
    })

    await screen.findByText('cg***@example.com')

    // Nit 1: 汇总降级时探活确认框阻断提交，确认按钮禁用且 0 次 probeAccounts 调用
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(
      await screen.findByRole('button', { name: '探活当前渠道（ChatGPT）' }),
    )
    const degradedProbeDialog = await screen.findByRole('dialog')
    expect(degradedProbeDialog).toHaveTextContent('请先刷新汇总')
    expect(
      within(degradedProbeDialog).getByRole('button', { name: '确认开始探活' }),
    ).toBeDisabled()
    await user.click(
      within(degradedProbeDialog).getByRole('button', { name: '取消' }),
    )
    expect(spies.probeAccounts).toHaveBeenCalledTimes(0)

    // W7: 发起「删除当前筛选」并在拉取 IDs 期间切换分组筛选 -> groupRef 校对检出变化并丢弃旧集合
    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    await user.click(
      await screen.findByRole('button', { name: '删除当前筛选' }),
    )
    await waitFor(() => {
      expect(spies.fetchOpaqueAccountIds).toHaveBeenCalledTimes(1)
    })

    // 拉取期间把分组切为「生产主力组」
    await user.click(screen.getByRole('combobox', { name: '筛选分组' }))
    await user.click(screen.getByRole('option', { name: '生产主力组' }))

    await act(async () => {
      idsGate.resolve({
        idMode: 'opaque',
        accountIds: ['acc-stale-1', 'acc-stale-2'],
        total: 2,
        asOf: '2026-12-28T10:50:00.000Z',
      })
      await Promise.resolve()
    })

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(spies.deleteAccounts).toHaveBeenCalledTimes(0)
  })

  it('[Nit 1] 汇总未降级但目标账号数为 0 时阻断探活确认提交', async () => {
    const user = userEvent.setup()
    const { spies } = createF2AccountsHarness({
      initialSearch: { channel: 'chatgpt', page_size: 20 },
      items: [],
      filteredTotal: 0,
      channelTotal: 0,
      totalAll: 0,
      summaryDegraded: false,
    })

    expect(
      await screen.findByText('筛选 0 / 渠道 0 / 已选 0'),
    ).toBeInTheDocument()

    // 验证 Row 1 .dk-tb-actions 收紧为克制「更多管理操作」菜单 + 唯一实心赤陶主 CTA「添加账号」，Row 2 仅保留维护簇
    const actionsCluster = document.querySelector('.dk-tb-actions')
    const maintCluster = document.querySelector('.dk-toolbar-maint')
    expect(actionsCluster).not.toBeNull()
    expect(maintCluster).not.toBeNull()
    expect(
      within(actionsCluster as HTMLElement).getByRole('button', {
        name: '添加账号',
      }),
    ).toBeInTheDocument()
    expect(
      within(actionsCluster as HTMLElement).getByRole('button', {
        name: '更多管理操作',
      }),
    ).toBeInTheDocument()
    expect(
      within(maintCluster as HTMLElement).queryByRole('button', {
        name: '添加账号',
      }),
    ).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: '更多管理操作' }))
    const moreMenu = await screen.findByRole('dialog', {
      name: '账号管理与批量操作菜单',
    })
    expect(
      within(moreMenu).getByRole('button', { name: '批量导入' }),
    ).toBeInTheDocument()
    expect(
      within(moreMenu).getByRole('button', { name: '分组管理' }),
    ).toBeInTheDocument()
    await user.click(
      within(moreMenu).getByRole('button', { name: '探活当前渠道（ChatGPT）' }),
    )
    const zeroProbeDialog = await screen.findByRole('dialog')
    expect(zeroProbeDialog).toHaveTextContent('暂无可用账号，无需发起探活')
    expect(
      within(zeroProbeDialog).getByRole('button', { name: '确认开始探活' }),
    ).toBeDisabled()
    await user.click(
      within(zeroProbeDialog).getByRole('button', { name: '取消' }),
    )
    expect(spies.probeAccounts).toHaveBeenCalledTimes(0)
  })

  it('DawmUI v4.4: 粘滞操作列升级 3 枚线性图标（详情 + 启停 + 更多菜单直达编辑/解除冷却）', async () => {
    const user = userEvent.setup()
    const { spies } = createF2AccountsHarness()

    await screen.findByText('cg***@example.com')

    const firstRow = document.querySelector<HTMLElement>(
      '[data-account-row="acc-opaque-cgpt-01"]',
    )
    expect(firstRow).not.toBeNull()
    const actionCell = firstRow!.lastElementChild as HTMLElement
    expect(actionCell.className).toContain('dk-col-pin')
    expect(within(actionCell).getAllByRole('button')).toHaveLength(3)

    // 1. 行内直达禁用账号
    await user.click(
      within(actionCell).getByRole('button', {
        name: '禁用账号 cg***@example.com',
      }),
    )
    await waitFor(() => {
      expect(spies.updateAccount).toHaveBeenCalledWith({
        accountId: 'acc-opaque-cgpt-01',
        status: '禁用',
      })
    })

    // 2. 更多菜单直达「解除冷却」
    await user.click(
      within(actionCell).getByRole('button', {
        name: '更多操作 cg***@example.com',
      }),
    )
    await user.click(await screen.findByRole('button', { name: '解除冷却' }))
    await waitFor(() => {
      expect(spies.clearAccountCooldown).toHaveBeenCalledWith(
        'acc-opaque-cgpt-01',
      )
    })

    // 3. 更多菜单直达「编辑与凭据」页签
    await user.click(
      within(actionCell).getByRole('button', {
        name: '更多操作 cg***@example.com',
      }),
    )
    await user.click(await screen.findByRole('button', { name: '编辑与凭据' }))
    const drawer = await screen.findByRole('dialog')
    expect(
      await within(drawer).findByLabelText('套餐 / 类型标识'),
    ).toBeInTheDocument()
  })
})

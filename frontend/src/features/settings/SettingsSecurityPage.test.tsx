import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createRealDataSource } from '@/api/realDataSource'
import { parseSecurityIpPolicyResponse } from '@/api/schemas'
import { TooltipProvider } from '@/components/ui/tooltip'
import {
  ConsoleServiceError,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type SecurityIpPolicySnapshot,
  type SecurityIpPolicyUpdateInput,
  type SecurityIpPolicyUpdateResult,
  type SystemSettingsSnapshot,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import { createConsoleQueryClient, createConsoleRouter } from '@/router'
import { DEFAULT_C06_IMAGE_ERROR_MESSAGES } from '@/api/schemas'

function createDefaultPolicy(
  overrides?: Partial<SecurityIpPolicySnapshot>,
): SecurityIpPolicySnapshot {
  return {
    ipAccess: {
      allow: ['192.168.1.0/24'],
      deny: ['203.0.113.5'],
    },
    trustedProxies: ['127.0.0.1', '::1'],
    globalGeneration: 3,
    trustedProxiesGeneration: 2,
    ...overrides,
  }
}

function createMinimalSystemSettings(): SystemSettingsSnapshot {
  return {
    generation: 1,
    baseUrl: '',
    logRetentionDays: 30,
    imageAccountConcurrency: 3,
    imageUpscaleEnabled: false,
    imageUpscaleEngine: 'sharp_lanczos3',
    autoRemoveInvalidAccounts: false,
    autoRemoveRateLimitedAccounts: false,
    logLevels: ['info', 'warning', 'error'],
    globalSystemPrompt: '',
    sensitiveWords: [],
    imageModelName: 'gpt-image-2.6',
    defaultUpstreamModelName: 'auto',
    imageCodexModel: 'gpt-6-luna',
    imageCodexImageModel: 'gpt-image-2.6',
    imageCodexTimeoutSecs: 1200,
    imageAccountDailyLimit: 0,
    refreshAccountIntervalMinute: 5,
    imagePollInitialWaitSecs: 10,
    imagePollIntervalSecs: 5,
    imagePollTimeoutSecs: 300,
    imageStreamTimeoutSecs: 300,
    imageTimeoutRetrySecs: 30,
    imageSettleEnabled: false,
    imageSettleSecs: 5,
    imageRemoveConversationAfterResult: false,
    channels: {
      chatgpt: {
        autoRemoveInvalid: null,
        autoRemoveExhausted: null,
        probeIntervalMinutes: 5,
      },
      vivify: {
        enabled: false,
        genTimeoutSec: 180,
        pollIntervalSec: 2,
        retryMaxAttempts: 3,
        defaultModel: 'vivify-gpt-image-2',
        baseUrl: 'https://vivify.video',
        creditsTtlMinutes: 30,
        autoRemoveInvalid: null,
        autoRemoveExhausted: null,
        probeIntervalMinutes: 30,
      },
      igly: {
        enabled: false,
        genTimeoutSec: 180,
        pollIntervalSec: 2,
        retryMaxAttempts: 3,
        defaultModel: 'igly-nano-banana-2',
        baseUrl: 'https://igly.ai',
        creditsTtlMinutes: 30,
        autoRemoveInvalid: null,
        autoRemoveExhausted: null,
        probeIntervalMinutes: 30,
      },
    },
    imageErrorFriendlyEnabled: false,
    imageErrorMessages: { ...DEFAULT_C06_IMAGE_ERROR_MESSAGES },
    summaries: {
      proxyDisplay: '',
      hasProxy: false,
      fallbackProxyDisplay: '',
      hasFallbackProxy: false,
      imageStorageMode: 'local',
      localRetentionDays: 15,
      webdavRetentionDays: 0,
      thumbnailRetentionDays: 15,
      ipAllowCount: 1,
      ipDenyCount: 1,
      trustedProxiesCount: 2,
    },
  }
}

function createSecurityHarness(options?: {
  getSecurityIpPolicy?: ConsoleDataSource['getSecurityIpPolicy']
  updateSecurityIpPolicy?: ConsoleDataSource['updateSecurityIpPolicy']
}) {
  const defaultPolicy = createDefaultPolicy()
  const session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 1,
    displayName: '管理员',
    version: '1.0.0',
    setup: { state: 'installed', database: null },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
  }

  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: () => () => {},
    initialize: vi.fn(async () => session),
    recheckSetup: vi.fn(async () => session),
    recheckSession: vi.fn(async () => session),
    login: vi.fn(async () => session),
    logout: vi.fn(async () => ({ status: 'logged_out' as const })),
  }

  const getSystemSettingsMock = vi.fn(async () => createMinimalSystemSettings())
  const updateSystemSettingsMock = vi.fn()
  const getSecurityIpPolicyMock = vi.fn(
    options?.getSecurityIpPolicy ?? (async () => defaultPolicy),
  )
  const updateSecurityIpPolicyMock = vi.fn(
    options?.updateSecurityIpPolicy ??
      (async (
        input: SecurityIpPolicyUpdateInput,
      ): Promise<SecurityIpPolicyUpdateResult> => ({
        ok: true,
        ipAccess: input.ipAccess ?? defaultPolicy.ipAccess,
        trustedProxies: input.trustedProxies ?? defaultPolicy.trustedProxies,
        globalGeneration:
          input.ipAccess !== undefined
            ? (input.expectedGlobalGeneration ??
                defaultPolicy.globalGeneration ??
                0) + 1
            : (defaultPolicy.globalGeneration ?? 0),
        trustedProxiesGeneration:
          input.trustedProxies !== undefined
            ? (input.expectedTrustedProxiesGeneration ??
                defaultPolicy.trustedProxiesGeneration ??
                0) + 1
            : (defaultPolicy.trustedProxiesGeneration ?? 0),
      })),
  )

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    getSystemSettings: getSystemSettingsMock,
    updateSystemSettings: updateSystemSettingsMock,
    getSecurityIpPolicy: getSecurityIpPolicyMock,
    updateSecurityIpPolicy: updateSecurityIpPolicyMock,
  }

  const services = { auth, dataSource }
  const queryClient = createConsoleQueryClient()
  const history = createMemoryHistory({
    initialEntries: ['/settings/security'],
  })
  const router = createConsoleRouter(services, queryClient, '/', history)

  const rendered = render(
    <QueryClientProvider client={queryClient}>
      <ConsoleServicesProvider value={services}>
        <TooltipProvider delayDuration={0}>
          <RouterProvider router={router} />
        </TooltipProvider>
      </ConsoleServicesProvider>
    </QueryClientProvider>,
  )

  return {
    ...rendered,
    router,
    getSystemSettingsMock,
    updateSystemSettingsMock,
    getSecurityIpPolicyMock,
    updateSecurityIpPolicyMock,
  }
}

describe('C06 访问控制（A23：独立 /api/security/ip-policy、行级校验、版本防呆、409 冲突与 outcomeUnknown）', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('schema 与 realDataSource 严格校验非负整数版本号，缺版本保持 null 绝不伪造 0，写请求仅发 /api/security/ip-policy', async () => {
    const missingGen = parseSecurityIpPolicyResponse({
      ip_access: { allow: ['10.0.0.1'], deny: [] },
      trusted_proxies: ['127.0.0.1'],
    })
    expect(missingGen.globalGeneration).toBeNull()
    expect(missingGen.trustedProxiesGeneration).toBeNull()

    const zeroGen = parseSecurityIpPolicyResponse({
      ip_access: { allow: [], deny: [] },
      trusted_proxies: [],
      global_generation: 0,
      trusted_proxies_generation: 0,
    })
    expect(zeroGen.globalGeneration).toBe(0)
    expect(zeroGen.trustedProxiesGeneration).toBe(0)

    const protectedPost = vi.fn(async () => ({
      data: {
        ok: true,
        ip_access: { allow: ['10.0.0.0/8'], deny: [] },
        trusted_proxies: ['127.0.0.1'],
        global_generation: 1,
        trusted_proxies_generation: 1,
      },
    }))
    const realDs = createRealDataSource({
      protectedGet: vi.fn(),
      protectedPost,
    } as never)

    await expect(
      realDs.updateSecurityIpPolicy!({
        ipAccess: { allow: ['10.0.0.1'], deny: [] },
        trustedProxies: ['127.0.0.1'],
        expectedGlobalGeneration: -1,
        expectedTrustedProxiesGeneration: 0,
      }),
    ).rejects.toThrow(/非负整数/)

    await expect(
      realDs.updateSecurityIpPolicy!({
        ipAccess: { allow: ['fe80::1%eth0'], deny: [] },
        trustedProxies: [],
        expectedGlobalGeneration: 0,
        expectedTrustedProxiesGeneration: 0,
      }),
    ).rejects.toThrow(/第 1 行.*%zone/)

    const saved = await realDs.updateSecurityIpPolicy!({
      ipAccess: { allow: ['10.0.0.0/8'], deny: [] },
      trustedProxies: ['127.0.0.1'],
      expectedGlobalGeneration: 0,
      expectedTrustedProxiesGeneration: 0,
    })
    expect(saved.globalGeneration).toBe(1)
    expect(protectedPost).toHaveBeenCalledTimes(1)
    expect(protectedPost).toHaveBeenCalledWith(
      '/api/security/ip-policy',
      expect.objectContaining({
        body: {
          ip_access: { allow: ['10.0.0.0/8'], deny: [] },
          trusted_proxies: ['127.0.0.1'],
          expected_global_generation: 0,
          expected_trusted_proxies_generation: 0,
        },
      }),
    )
  })

  it('独立读写 /api/security/ip-policy（零调用 /api/settings），精确报告非法行号并拦截保存', async () => {
    const user = userEvent.setup()
    const {
      getSystemSettingsMock,
      updateSystemSettingsMock,
      getSecurityIpPolicyMock,
      updateSecurityIpPolicyMock,
    } = createSecurityHarness()

    await screen.findByRole('heading', { level: 1, name: '访问控制' })
    const allowBox = await screen.findByLabelText('全局允许名单')
    expect(allowBox).toHaveValue('192.168.1.0/24')
    expect(getSecurityIpPolicyMock).toHaveBeenCalledTimes(1)
    expect(getSystemSettingsMock).not.toHaveBeenCalled()
    expect(updateSystemSettingsMock).not.toHaveBeenCalled()

    // 注入非法行（空行、首尾空格、%zone、越界 CIDR）-> 精确定位 1-based 行号并禁用保存按钮
    await user.clear(allowBox)
    await user.type(
      allowBox,
      '10.0.0.1{enter}{enter} 10.0.0.2{enter}fe80::1%eth0{enter}10.0.0.0/33',
    )
    expect(
      await screen.findByText(/全局允许名单（ip_access\.allow） 第 2 行/),
    ).toBeInTheDocument()
    expect(
      screen.getByText(/全局允许名单（ip_access\.allow） 第 3 行.*首尾空白/),
    ).toBeInTheDocument()
    expect(
      screen.getByText(/全局允许名单（ip_access\.allow） 第 4 行.*%zone/),
    ).toBeInTheDocument()
    expect(
      screen.getByText(/全局允许名单（ip_access\.allow） 第 5 行.*0–32/),
    ).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '保存访问控制' })).toBeDisabled()
    expect(updateSecurityIpPolicyMock).not.toHaveBeenCalled()

    // 修正为合法 IPv4/IPv6/CIDR 后保存
    await user.clear(allowBox)
    await user.type(allowBox, '10.0.0.0/8{enter}2001:db8::/32')
    const saveBtn = screen.getByRole('button', { name: '保存访问控制' })
    expect(saveBtn).toBeEnabled()
    await user.click(saveBtn)

    await waitFor(() =>
      expect(updateSecurityIpPolicyMock).toHaveBeenCalledTimes(1),
    )
    // C1：仅修改了全局允许名单，必须仅提交 ipAccess + expectedGlobalGeneration，不得顺带重提交未改动的 trustedProxies
    expect(updateSecurityIpPolicyMock).toHaveBeenCalledWith(
      {
        ipAccess: {
          allow: ['10.0.0.0/8', '2001:db8::/32'],
          deny: ['203.0.113.5'],
        },
        expectedGlobalGeneration: 3,
      },
      expect.any(AbortSignal),
    )
    expect(updateSystemSettingsMock).not.toHaveBeenCalled()
    await waitFor(() => {
      const fb = document.querySelector('[data-slot="security-save-feedback"]')
      expect(fb?.textContent).toMatch(
        /访问控制策略已保存并立即生效（全局名单 v4 · 可信反代 v2）/,
      )
    })
  })

  it('加载失败不渲染可保存空表单；缺少合法版本号禁用编辑与保存（绝不伪造 0）', async () => {
    const failedHarness = createSecurityHarness({
      getSecurityIpPolicy: async () => {
        throw new ConsoleServiceError({
          kind: 'unavailable',
          status: 503,
          code: 'access_policy_unavailable',
          message: '访问控制策略存储暂不可用',
          outcomeUnknown: false,
        })
      },
    })
    expect(
      await screen.findByText('访问控制策略加载失败'),
    ).toBeInTheDocument()
    expect(screen.queryByLabelText('全局允许名单')).not.toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '保存访问控制' }),
    ).not.toBeInTheDocument()
    failedHarness.unmount()

    const noGenHarness = createSecurityHarness({
      getSecurityIpPolicy: async () =>
        createDefaultPolicy({
          globalGeneration: null,
          trustedProxiesGeneration: 2,
        }),
    })
    expect(
      await screen.findByText('缺少合法策略版本号，已禁用编辑与保存'),
    ).toBeInTheDocument()
    expect(screen.getByLabelText('全局允许名单')).toBeDisabled()
    expect(screen.getByLabelText('全局拒绝名单')).toBeDisabled()
    expect(screen.getByLabelText('可信反向代理列表')).toBeDisabled()
    noGenHarness.unmount()
  })

  it('409 generation_conflict 保留草稿并拉取三列最新摘要，支持放弃加载最新或基于最新版本号再次提交', async () => {
    const user = userEvent.setup()
    const initial = createDefaultPolicy({
      globalGeneration: 3,
      trustedProxiesGeneration: 2,
    })
    const latest = createDefaultPolicy({
      ipAccess: {
        allow: ['172.16.0.0/12'],
        deny: ['198.51.100.9'],
      },
      trustedProxies: ['10.1.0.1'],
      globalGeneration: 4,
      trustedProxiesGeneration: 5,
    })

    let getCount = 0
    let postCount = 0
    const { updateSecurityIpPolicyMock } = createSecurityHarness({
      getSecurityIpPolicy: async () => {
        getCount += 1
        return getCount === 1 ? initial : latest
      },
      updateSecurityIpPolicy: async (input) => {
        postCount += 1
        if (postCount === 1) {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'generation_conflict',
            message: '访问控制策略版本号已更新',
            conflictGeneration: 4,
            outcomeUnknown: false,
          })
        }
        return {
          ok: true,
          ipAccess: input.ipAccess ?? latest.ipAccess,
          trustedProxies: input.trustedProxies ?? latest.trustedProxies,
          globalGeneration:
            (input.expectedGlobalGeneration ?? latest.globalGeneration ?? 0) + 1,
          trustedProxiesGeneration:
            input.trustedProxies !== undefined
              ? (input.expectedTrustedProxiesGeneration ??
                  latest.trustedProxiesGeneration ??
                  0) + 1
              : (latest.trustedProxiesGeneration ?? 0),
        }
      },
    })

    const denyBox = await screen.findByLabelText('全局拒绝名单')
    await user.clear(denyBox)
    await user.type(denyBox, '203.0.113.99')
    await user.click(screen.getByRole('button', { name: '保存访问控制' }))

    // 409 保稿 + 三列摘要展示
    expect(
      await screen.findByText(/检测到并发版本冲突（409 generation_conflict）/),
    ).toBeInTheDocument()
    expect(denyBox).toHaveValue('203.0.113.99')
    expect(await screen.findByText('172.16.0.0/12')).toBeInTheDocument()
    expect(screen.getByText('198.51.100.9')).toBeInTheDocument()
    expect(screen.getByText('10.1.0.1')).toBeInTheDocument()
    expect(updateSecurityIpPolicyMock).toHaveBeenCalledTimes(1)

    // 冲突期间底栏「放弃更改」应被禁用，避免误回退到过期旧基线
    expect(screen.getByRole('button', { name: '放弃更改' })).toBeDisabled()

    // 基于最新版本号（v4）再次提交：必须保留他人新增的 allow=172.16.0.0/12，不顺带盲覆盖未触碰的 trustedProxies（C1）
    await user.click(
      screen.getByRole('button', { name: '基于最新版本号再次提交' }),
    )
    await waitFor(() =>
      expect(updateSecurityIpPolicyMock).toHaveBeenCalledTimes(2),
    )
    expect(updateSecurityIpPolicyMock.mock.calls[1]?.[0]).toEqual({
      expectedGlobalGeneration: 4,
      ipAccess: {
        allow: ['172.16.0.0/12'],
        deny: ['203.0.113.99'],
      },
    })
  })

  it('outcomeUnknown 展示持久化核对横幅且不自动重发，离开未保存页面弹出三选一离页确认', async () => {
    const user = userEvent.setup()
    const { router, updateSecurityIpPolicyMock } = createSecurityHarness({
      updateSecurityIpPolicy: async () => {
        throw new ConsoleServiceError({
          kind: 'network_unknown',
          code: 'timeout',
          message: '网络超时，无法确认策略是否已保存',
          outcomeUnknown: true,
        })
      },
    })

    const trustedBox = await screen.findByLabelText('可信反向代理列表')
    await user.clear(trustedBox)
    await user.type(trustedBox, '10.0.0.1')
    await user.click(screen.getByRole('button', { name: '保存访问控制' }))

    expect(
      await screen.findByText(/保存结果待确认，未自动重发/),
    ).toBeInTheDocument()
    expect(updateSecurityIpPolicyMock).toHaveBeenCalledTimes(1)

    // 点击顶栏「基础配置」尝试离开 -> 触发三选一离页守卫
    await user.click(screen.getByRole('button', { name: '基础配置' }))
    const dialog = await screen.findByRole('dialog')
    expect(
      within(dialog).getByText('访问控制策略存在未保存更改'),
    ).toBeInTheDocument()
    // outcomeUnknown 状态下「保存并离开」应被禁用
    expect(
      within(dialog).getByRole('button', { name: '保存并离开' }),
    ).toBeDisabled()
    await user.click(within(dialog).getByRole('button', { name: '放弃并离开' }))
    await waitFor(() =>
      expect(router.state.location.pathname).toBe('/settings/basic'),
    )
  })
})

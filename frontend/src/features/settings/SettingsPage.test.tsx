import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router'
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createRealDataSource } from '@/api/realDataSource'
import {
  DEFAULT_C06_IMAGE_ERROR_MESSAGES,
  parseSystemSettingsResponse,
} from '@/api/schemas'
import { TooltipProvider } from '@/components/ui/tooltip'
import {
  ConsoleServiceError,
  type AuthSession,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type SecurityIpPolicySnapshot,
  type SystemSettingsSnapshot,
  type SystemSettingsUpdateInput,
  type SystemSettingsUpdateResult,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import { createConsoleQueryClient, createConsoleRouter } from '@/router'
import {
  buildSettingsDeltaPatch,
  createSettingsDraftFromSnapshot,
  validateSettingsDraft,
} from './settingsHelpers'

function createDefaultSnapshot(
  overrides?: Partial<SystemSettingsSnapshot>,
): SystemSettingsSnapshot {
  return {
    generation: 5,
    baseUrl: 'https://img.example.com',
    logRetentionDays: 30,
    imageAccountConcurrency: 3,
    imageUpscaleEnabled: false,
    imageUpscaleEngine: 'sharp_lanczos3',
    autoRemoveInvalidAccounts: false,
    autoRemoveRateLimitedAccounts: false,
    logLevels: ['info', 'warning', 'error'],
    globalSystemPrompt: '保持构图整洁',
    sensitiveWords: ['违禁词A'],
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
        enabled: true,
        genTimeoutSec: 180,
        pollIntervalSec: 2,
        retryMaxAttempts: 3,
        defaultModel: 'vivify-gpt-image-2',
        baseUrl: 'https://vivify.video',
        creditsTtlMinutes: 30,
        autoRemoveInvalid: null,
        autoRemoveExhausted: false,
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
        autoRemoveInvalid: true,
        autoRemoveExhausted: null,
        probeIntervalMinutes: 30,
      },
    },
    imageErrorFriendlyEnabled: false,
    imageErrorMessages: { ...DEFAULT_C06_IMAGE_ERROR_MESSAGES },
    summaries: {
      proxyDisplay: 'http://[REDACTED]@127.0.0.1:7890',
      hasProxy: true,
      fallbackProxyDisplay: '',
      hasFallbackProxy: false,
      imageStorageMode: 'both',
      localRetentionDays: 15,
      webdavRetentionDays: 30,
      thumbnailRetentionDays: 7,
      ipAllowCount: 1,
      ipDenyCount: 0,
      trustedProxiesCount: 2,
    },
    ...overrides,
  }
}

function createDefaultSecurityPolicy(): SecurityIpPolicySnapshot {
  return {
    ipAccess: { allow: ['10.0.0.0/8'], deny: [] },
    trustedProxies: ['127.0.0.1'],
    globalGeneration: 1,
    trustedProxiesGeneration: 1,
  }
}

function createSettingsTestHarness(options?: {
  initialPath?: string
  basepath?: string
  snapshot?: SystemSettingsSnapshot
  getSystemSettings?: ConsoleDataSource['getSystemSettings']
  updateSystemSettings?: ConsoleDataSource['updateSystemSettings']
  getSecurityIpPolicy?: ConsoleDataSource['getSecurityIpPolicy']
  changePassword?: ConsoleAuthService['changePassword']
}) {
  const initialSnapshot = options?.snapshot ?? createDefaultSnapshot()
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

  const changePasswordMock = vi.fn(
    options?.changePassword ?? (async () => undefined),
  )
  const auth: ConsoleAuthService = {
    getSession: () => session,
    subscribe: () => () => {},
    initialize: vi.fn(async () => session),
    recheckSetup: vi.fn(async () => session),
    recheckSession: vi.fn(async () => session),
    login: vi.fn(async () => session),
    logout: vi.fn(async () => ({ status: 'logged_out' as const })),
    changePassword: changePasswordMock,
  }

  const getSystemSettingsMock = vi.fn(
    options?.getSystemSettings ?? (async () => initialSnapshot),
  )
  const updateSystemSettingsMock = vi.fn(
    options?.updateSystemSettings ??
      (async (
        input: SystemSettingsUpdateInput,
      ): Promise<SystemSettingsUpdateResult> => ({
        config: {
          ...initialSnapshot,
          generation: input.expectedGeneration + 1,
        },
        generation: input.expectedGeneration + 1,
        previousGeneration: input.expectedGeneration,
        applyMode: 'hot',
        idempotent: false,
        degraded: false,
      })),
  )
  const getSecurityIpPolicyMock = vi.fn(
    options?.getSecurityIpPolicy ?? (async () => createDefaultSecurityPolicy()),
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
    updateSecurityIpPolicy: vi.fn(),
  }

  const services = { auth, dataSource }
  const queryClient = createConsoleQueryClient()
  const basepath = options?.basepath ?? '/'
  const initialPath = options?.initialPath ?? '/settings/basic'
  const history = createMemoryHistory({
    initialEntries: [initialPath],
  })
  const router = createConsoleRouter(services, queryClient, basepath, history)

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
    history,
    getSystemSettingsMock,
    updateSystemSettingsMock,
    getSecurityIpPolicyMock,
    changePasswordMock,
  }
}

describe('C06 系统设置（A22：基础 / 三渠道 / 图片错误 / 接口接入 / 域隔离 / 冲突 / 守卫）', () => {
  beforeEach(() => {
    window.localStorage.clear()
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('纯函数与数据源域隔离守卫：仅提交变更的 C06 字段，绝不触碰 proxy/image_storage/backup/ip_access、已删四渠道或平铺旧键', async () => {
    const base = createDefaultSnapshot()
    const draft = createSettingsDraftFromSnapshot(base)
    draft.imageAccountConcurrencyInput = '6'
    draft.chatgptProbeIntervalInput = '12'
    draft.vivify.genTimeoutSecInput = '240'
    draft.igly.enabled = true
    draft.igly.defaultModel = 'igly-pro'
    draft.imageErrorFriendlyEnabled = true
    draft.imageErrorMessages.quota = '自定义额度耗尽文案'

    const validation = validateSettingsDraft(draft)
    expect(validation.valid).toBe(true)

    const delta = buildSettingsDeltaPatch(draft, base)
    expect(delta.dirtyCount).toBe(7)
    expect(delta.patch).toEqual({
      image_account_concurrency: 6,
      refresh_account_interval_minute: 12,
      image_error_friendly_enabled: true,
      image_error_messages: {
        ...DEFAULT_C06_IMAGE_ERROR_MESSAGES,
        quota: '自定义额度耗尽文案',
      },
      channels: {
        chatgpt: { probe_interval_minutes: 12 },
        vivify: { gen_timeout_sec: 240 },
        igly: { enabled: true, default_model: 'igly-pro' },
      },
    })

    // 严禁包含任何他域、已删四渠道或平铺 vivify_* / igly_* 键
    const topKeys = Object.keys(delta.patch)
    for (const forbidden of [
      'proxy',
      'fallback_proxy',
      'proxy_runtime',
      'image_storage',
      'image_retention_days',
      'backup',
      'ai_review',
      'ip_access',
      'trusted_proxies',
      'firefly',
      'gptimage2',
      'elss',
      'tokshub',
      'vivify_gen_timeout_sec',
      'igly_enabled',
      'igly_default_model',
    ]) {
      expect(topKeys).not.toContain(forbidden)
    }

    // 校验 ChatGPT 模型名前缀拦截（vivify-/igly-/firefly-/空白）
    const badDraft = createSettingsDraftFromSnapshot(base)
    badDraft.imageModelName = 'vivify-gpt-image-2'
    const badRes = validateSettingsDraft(badDraft)
    expect(badRes.valid).toBe(false)
    expect(badRes.fieldErrors.imageModelName).toMatch(/vivify-/)

    badDraft.imageModelName = 'firefly-v1'
    expect(validateSettingsDraft(badDraft).fieldErrors.imageModelName).toMatch(
      /firefly-/,
    )

    badDraft.imageModelName = 'gpt image'
    expect(validateSettingsDraft(badDraft).fieldErrors.imageModelName).toMatch(
      /空白/,
    )

    // realDataSource 硬拦截跨域字段与已删渠道
    const protectedPost = vi.fn()
    const realDs = createRealDataSource({
      protectedGet: vi.fn(),
      protectedPost,
    } as never)

    await expect(
      realDs.updateSystemSettings!({
        patch: { proxy: 'http://127.0.0.1:7890' } as never,
        expectedGeneration: 1,
        idempotencyKey: 'idem-1',
      }),
    ).rejects.toThrow(/不允许跨域或已移除/)
    await expect(
      realDs.updateSystemSettings!({
        patch: { channels: { firefly: { enabled: true } } } as never,
        expectedGeneration: 1,
        idempotencyKey: 'idem-2',
      }),
    ).rejects.toThrow(/已移除渠道/)
    expect(protectedPost).not.toHaveBeenCalled()

    // schema 解析缺失 generation 时保持 null（绝不伪造 0）
    const parsedNoGen = parseSystemSettingsResponse({ config: {} })
    expect(parsedNoGen.generation).toBeNull()
  })

  it('/settings 在 / 与 /jovemage/ 双基址单次重定向至 /settings/basic，7 条子路由高亮「系统设置」且零原生 <select>', async () => {
    const rootHarness = createSettingsTestHarness({
      initialPath: '/settings',
      basepath: '/',
    })
    await screen.findByRole('heading', { level: 1, name: '基础配置' })
    expect(rootHarness.router.state.location.pathname).toBe('/settings/basic')
    const nav = screen.getByRole('navigation', { name: '控制台导航' })
    expect(within(nav).getByRole('link', { name: '系统设置' })).toHaveAttribute(
      'aria-current',
      'page',
    )
    const breadcrumb = screen.getByRole('navigation', { name: '面包屑' })
    expect(within(breadcrumb).getByText('系统')).toBeInTheDocument()
    expect(within(breadcrumb).getByText('系统设置')).toBeInTheDocument()
    expect(within(breadcrumb).getByText('基础配置')).toHaveAttribute(
      'aria-current',
      'page',
    )
    expect(document.querySelectorAll('select')).toHaveLength(0)
    expect(document.querySelectorAll('input[type="date"]')).toHaveLength(0)
    rootHarness.unmount()

    const subBaseHarness = createSettingsTestHarness({
      initialPath: '/jovemage/settings',
      basepath: '/jovemage',
    })
    await screen.findByRole('heading', { level: 1, name: '基础配置' })
    expect(subBaseHarness.router.state.location.pathname).toBe('/settings/basic')
    expect(subBaseHarness.history.location.href).toBe(
      '/jovemage/settings/basic',
    )
    subBaseHarness.unmount()
  })

  it('基础/三渠道/图片错误编辑支持配置域 5 子页无弹窗切页保稿，提交最小 delta 并如实区分 hot / restart_required / degraded', async () => {
    const user = userEvent.setup()
    let saveStep = 0
    const base = createDefaultSnapshot()

    const { updateSystemSettingsMock } = createSettingsTestHarness({
      initialPath: '/settings/basic',
      snapshot: base,
      updateSystemSettings: async () => {
        saveStep += 1
        if (saveStep === 1) {
          return {
            config: {
              ...base,
              generation: 6,
              imageAccountConcurrency: 5,
              imageModelName: 'gpt-image-3',
              channels: {
                ...base.channels,
                igly: { ...base.channels.igly, enabled: true },
              },
            },
            generation: 6,
            previousGeneration: 5,
            applyMode: 'hot',
            idempotent: false,
            degraded: false,
          }
        }
        if (saveStep === 2) {
          return {
            config: {
              ...base,
              generation: 7,
              logRetentionDays: 45,
            },
            generation: 7,
            previousGeneration: 6,
            applyMode: 'restart_required',
            idempotent: false,
            degraded: false,
          }
        }
        return {
          config: {
            ...base,
            generation: 8,
            imageErrorFriendlyEnabled: true,
          },
          generation: 8,
          previousGeneration: 7,
          applyMode: 'degraded',
          idempotent: false,
          degraded: true,
        }
      },
    })

    // 1. 在基础页修改单账号并发
    const concInput = await screen.findByLabelText(/单账号图片并发上限/)
    await user.clear(concInput)
    await user.type(concInput, '5')
    expect(screen.getByText('有 1 项未保存的更改')).toBeInTheDocument()

    // 2. 切至「渠道设置」→ ChatGPT（配置域内切页不弹离页打断，保留草稿）
    await user.click(screen.getByRole('button', { name: '渠道设置' }))
    await screen.findByRole('heading', { level: 1, name: 'ChatGPT 渠道' })
    expect(screen.queryByText('系统设置存在未保存更改')).not.toBeInTheDocument()
    const modelInput = await screen.findByLabelText(/对外生图模型名称/)
    await user.clear(modelInput)
    await user.type(modelInput, 'gpt-image-3')
    expect(screen.getByText('有 2 项未保存的更改')).toBeInTheDocument()

    // 3. 切至 igly 子页开启渠道（仍不弹离页）
    await user.click(screen.getByRole('button', { name: 'igly' }))
    await screen.findByRole('heading', { level: 1, name: 'igly 渠道' })
    await user.click(await screen.findByRole('switch', { name: '启用 igly 渠道' }))
    expect(screen.getByText('有 3 项未保存的更改')).toBeInTheDocument()

    // 4. 点击底部唯一保存按钮 -> 校验最小 patch 且展示 hot 反馈
    await user.click(screen.getByRole('button', { name: '保存更改' }))
    await waitFor(() => expect(updateSystemSettingsMock).toHaveBeenCalledTimes(1))
    const firstCall = updateSystemSettingsMock.mock.calls[0]?.[0]
    expect(firstCall?.expectedGeneration).toBe(5)
    expect(firstCall?.patch).toEqual({
      image_account_concurrency: 5,
      image_model_name: 'gpt-image-3',
      channels: { igly: { enabled: true } },
    })
    await waitFor(() => {
      const fb = document.querySelector('[data-slot="settings-save-feedback"]')
      expect(fb?.textContent).toMatch(/已保存并立即生效（v6）/)
    })

    // 5. 返回基础页修改需重启字段 log_retention_days -> 展示 restart_required 反馈
    await user.click(screen.getByRole('button', { name: '基础配置' }))
    const logRetInput = await screen.findByLabelText(/日志自动清理/)
    await user.clear(logRetInput)
    await user.type(logRetInput, '45')
    await user.click(screen.getByRole('button', { name: '保存更改' }))
    await waitFor(() => {
      const fb = document.querySelector('[data-slot="settings-save-feedback"]')
      expect(fb?.textContent).toMatch(/已保存（v7），重启服务后生效/)
      expect(fb?.textContent).toMatch(/涉及需重启项：日志自动清理天数/)
    })

    // 6. 切至图片错误提示页开启友好化 -> 触发 degraded 反馈
    await user.click(screen.getByRole('button', { name: '图片错误提示' }))
    await screen.findByRole('heading', { level: 1, name: '图片错误提示' })
    const quotaBox = await screen.findByLabelText('额度耗尽')
    expect(quotaBox).toBeDisabled()
    await user.click(
      screen.getByRole('switch', { name: '启用图片错误提示友好化' }),
    )
    expect(quotaBox).not.toBeDisabled()
    await user.click(screen.getByRole('button', { name: '保存更改' }))
    await waitFor(() => {
      const fb = document.querySelector('[data-slot="settings-save-feedback"]')
      expect(fb?.textContent).toMatch(/主配置已保存（v8），但 \.bak 降级，请核查磁盘/)
    })
  })

  it('409 generation_conflict：保留草稿不清空、无强制覆盖按钮，拉取最新差异后支持重新应用或放弃草稿', async () => {
    const user = userEvent.setup()
    const base = createDefaultSnapshot({
      generation: 5,
      imageAccountConcurrency: 3,
      globalSystemPrompt: '旧提示词',
    })
    const latestFromServer = createDefaultSnapshot({
      generation: 6,
      imageAccountConcurrency: 3,
      globalSystemPrompt: '其他管理员写入的新提示词',
    })

    let getCount = 0
    let postCount = 0
    const { updateSystemSettingsMock } = createSettingsTestHarness({
      initialPath: '/settings/basic',
      getSystemSettings: async () => {
        getCount += 1
        return getCount === 1 ? base : latestFromServer
      },
      updateSystemSettings: async (input) => {
        postCount += 1
        if (postCount === 1) {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'generation_conflict',
            message: '配置版本已过期',
            conflictGeneration: 6,
            outcomeUnknown: false,
          })
        }
        return {
          config: {
            ...latestFromServer,
            generation: 7,
            imageAccountConcurrency: 9,
          },
          generation: 7,
          previousGeneration: input.expectedGeneration,
          applyMode: 'hot',
          idempotent: false,
          degraded: false,
        }
      },
    })

    const concInput = await screen.findByLabelText(/单账号图片并发上限/)
    await user.clear(concInput)
    await user.type(concInput, '9')
    await user.click(screen.getByRole('button', { name: '保存更改' }))

    // 409 后绝不静默重试、绝不提供强制覆盖、本地草稿仍保留 9，且展示最新服务端差异
    const banner = await screen.findByText(/检测到配置版本冲突（409 generation_conflict）/)
    expect(banner).toBeInTheDocument()
    expect(updateSystemSettingsMock).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('button', { name: /强制覆盖/ })).not.toBeInTheDocument()
    expect(concInput).toHaveValue(9)
    expect(await screen.findByText('其他管理员写入的新提示词')).toBeInTheDocument()

    // 点击「基于最新版本重新应用改动」：仅提交本地修改字段且携带 v6，不覆盖他人修改的 global_system_prompt
    await user.click(
      screen.getByRole('button', { name: '基于最新版本重新应用改动' }),
    )
    await waitFor(() => expect(updateSystemSettingsMock).toHaveBeenCalledTimes(2))
    const reapplyCall = updateSystemSettingsMock.mock.calls[1]?.[0]
    expect(reapplyCall?.expectedGeneration).toBe(6)
    expect(reapplyCall?.patch).toEqual({ image_account_concurrency: 9 })
    await waitFor(() => {
      const fb = document.querySelector('[data-slot="settings-save-feedback"]')
      expect(fb?.textContent).toMatch(/已保存并立即生效（v7）/)
    })
    // 表单已同步保留服务端最新的全局提示词
    expect(screen.getByLabelText(/全局附加提示词/)).toHaveValue(
      '其他管理员写入的新提示词',
    )
  })

  it('outcomeUnknown（超时/断连）绝不自动重发，展示持久化核对告警并支持刷新恢复', async () => {
    const user = userEvent.setup()
    const base = createDefaultSnapshot({ generation: 5 })
    const { updateSystemSettingsMock, getSystemSettingsMock } =
      createSettingsTestHarness({
        initialPath: '/settings/basic',
        snapshot: base,
        updateSystemSettings: async () => {
          throw new ConsoleServiceError({
            kind: 'network_unknown',
            code: 'timeout',
            message: '请求超时，无法确认是否已落盘',
            outcomeUnknown: true,
          })
        },
      })

    const concInput = await screen.findByLabelText(/单账号图片并发上限/)
    await user.clear(concInput)
    await user.type(concInput, '8')
    await user.click(screen.getByRole('button', { name: '保存更改' }))

    expect(
      await screen.findByText(/保存结果待确认，已停止自动重发/),
    ).toBeInTheDocument()
    expect(updateSystemSettingsMock).toHaveBeenCalledTimes(1)
    expect(screen.getByRole('button', { name: '保存更改' })).toBeDisabled()

    await user.click(screen.getByRole('button', { name: '刷新核对最新配置' }))
    await waitFor(() => expect(getSystemSettingsMock).toHaveBeenCalledTimes(2))
    expect(
      screen.queryByText(/保存结果待确认，已停止自动重发/),
    ).not.toBeInTheDocument()
  })

  it('离开配置域弹出三选一确认 Modal（继续编辑 / 放弃并离开 / 保存并离开），且修改密码独立弹窗不进脏栏', async () => {
    const user = userEvent.setup()
    const base = createDefaultSnapshot({ generation: 5 })
    const { router, updateSystemSettingsMock, changePasswordMock } =
      createSettingsTestHarness({
        initialPath: '/settings/basic',
        snapshot: base,
        updateSystemSettings: async (input) => ({
          config: {
            ...base,
            generation: 6,
            imageAccountConcurrency: 7,
          },
          generation: 6,
          previousGeneration: input.expectedGeneration,
          applyMode: 'hot',
          idempotent: false,
          degraded: false,
        }),
      })

    // 1. 独立修改管理员密码弹窗不进入 .dk-dirty-bar，也不触碰设置保存
    await screen.findByRole('heading', { level: 1, name: '基础配置' })
    await user.click(screen.getByRole('button', { name: '修改管理员密码' }))
    const pwdDialog = await screen.findByRole('dialog')
    expect(within(pwdDialog).getByText('修改管理员密码')).toBeInTheDocument()
    expect(screen.queryByText(/未保存的更改/)).not.toBeInTheDocument()
    await user.type(
      within(pwdDialog).getByLabelText('当前管理员密码'),
      'old-pass-123',
    )
    // 弹窗打开期间 Ctrl+S 不穿透触发设置保存
    fireEvent.keyDown(window, { key: 's', ctrlKey: true })
    expect(updateSystemSettingsMock).not.toHaveBeenCalled()
    await user.click(within(pwdDialog).getByRole('button', { name: '取消' }))
    expect(changePasswordMock).not.toHaveBeenCalled()

    // 2. 产生设置脏改动，切至「访问控制」（离开配置域）-> 弹三选一 Modal
    const concInput = screen.getByLabelText(/单账号图片并发上限/)
    await user.clear(concInput)
    await user.type(concInput, '7')
    await user.click(screen.getByRole('button', { name: '访问控制' }))

    const leaveDialog = await screen.findByRole('dialog')
    expect(within(leaveDialog).getByText('系统设置存在未保存更改')).toBeInTheDocument()
    expect(
      within(leaveDialog).getByRole('button', { name: '继续编辑' }),
    ).toBeInTheDocument()
    expect(
      within(leaveDialog).getByRole('button', { name: '放弃并离开' }),
    ).toBeInTheDocument()
    expect(
      within(leaveDialog).getByRole('button', { name: '保存并离开' }),
    ).toBeInTheDocument()

    // 2a. 点击「继续编辑」停留在 /settings/basic 且草稿保留
    await user.click(
      within(leaveDialog).getByRole('button', { name: '继续编辑' }),
    )
    expect(router.state.location.pathname).toBe('/settings/basic')
    expect(concInput).toHaveValue(7)

    // 2b. 再次切至「访问控制」并点击「保存并离开」-> 保存成功后跳转至 /settings/security
    await user.click(screen.getByRole('button', { name: '访问控制' }))
    const leaveDialog2 = await screen.findByRole('dialog')
    await user.click(
      within(leaveDialog2).getByRole('button', { name: '保存并离开' }),
    )
    await waitFor(() => expect(updateSystemSettingsMock).toHaveBeenCalledTimes(1))
    await waitFor(() =>
      expect(router.state.location.pathname).toBe('/settings/security'),
    )
  })

  it('/settings/api-docs 纯只读：动态展示 ChatGPT 模型、对外 base_url 与仅 3 条 /v1 接口，绝无真实密钥或写按钮', async () => {
    const base = createDefaultSnapshot({
      baseUrl: 'https://img.example.test',
      imageModelName: 'gpt-image-custom-x',
    })
    createSettingsTestHarness({
      initialPath: '/settings/api-docs',
      snapshot: base,
    })

    await screen.findByRole('heading', { level: 1, name: '接口接入' })
    await waitFor(() => {
      const modelCode = document.querySelector(
        '[data-slot="api-docs-chatgpt-model"]',
      )
      expect(modelCode?.textContent).toBe('gpt-image-custom-x')
    })
    expect(screen.getByText('https://img.example.test/v1')).toBeInTheDocument()
    expect(screen.getByText('/v1/models')).toBeInTheDocument()
    expect(screen.getByText('/v1/images/generations')).toBeInTheDocument()
    expect(screen.getByText('/v1/images/edits')).toBeInTheDocument()
    expect(screen.getAllByText(/<YOUR_API_KEY>/).length).toBeGreaterThanOrEqual(
      1,
    )
    expect(screen.getAllByText(/b64_json/).length).toBeGreaterThanOrEqual(1)
    expect(
      screen.getAllByText(/Vivify 与 igly 仅支持文生图/).length,
    ).toBeGreaterThanOrEqual(1)
    expect(
      screen.getByRole('button', { name: /完整接口文档/ }),
    ).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /保存/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('switch')).not.toBeInTheDocument()
  })
})

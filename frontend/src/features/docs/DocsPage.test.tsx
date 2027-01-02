import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Toaster } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { DEFAULT_C06_IMAGE_ERROR_MESSAGES } from '@/api/schemas'
import type {
  AuthSession,
  ConsoleAuthService,
  ConsoleDataSource,
  ModelCatalogSnapshot,
  SystemSettingsSnapshot,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import {
  API_KEY_PLACEHOLDER,
  BASE_URL_PLACEHOLDER,
  CHATGPT_MODEL_PLACEHOLDER,
  DEFAULT_CHATGPT_IMAGE_MODEL,
  FALLBACK_IGLY_IMAGE_MODELS,
  FALLBACK_VIVIFY_IMAGE_MODELS,
  buildDocsExamples,
  escapeShellDoubleQuoted,
  escapeShellSingleQuoted,
  resolveBrowserOriginReference,
  resolveDocsBaseUrl,
  resolveDocsChatGptModel,
} from './docsExamples'
import { DocsPage, type DocsPageProps } from './DocsPage'

function createSettingsSnapshot(
  overrides?: Partial<SystemSettingsSnapshot>,
): SystemSettingsSnapshot {
  return {
    generation: 3,
    baseUrl: '',
    logRetentionDays: 30,
    imageAccountConcurrency: 2,
    imageUpscaleEnabled: false,
    imageUpscaleEngine: 'sharp_lanczos3',
    autoRemoveInvalidAccounts: false,
    autoRemoveRateLimitedAccounts: false,
    logLevels: ['info', 'warning', 'error'],
    globalSystemPrompt: '',
    sensitiveWords: [],
    imageModelName: DEFAULT_CHATGPT_IMAGE_MODEL,
    defaultUpstreamModelName: 'auto',
    imageCodexModel: 'gpt-6-luna',
    imageCodexImageModel: DEFAULT_CHATGPT_IMAGE_MODEL,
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
        enabled: true,
        genTimeoutSec: 180,
        pollIntervalSec: 2,
        retryMaxAttempts: 3,
        defaultModel: 'igly-gpt-image-2',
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
      localRetentionDays: 30,
      webdavRetentionDays: 30,
      thumbnailRetentionDays: 7,
      ipAllowCount: 0,
      ipDenyCount: 0,
      trustedProxiesCount: 0,
    },
    ...overrides,
  }
}

function createModelCatalogSnapshot(
  chatGptModel = DEFAULT_CHATGPT_IMAGE_MODEL,
): ModelCatalogSnapshot {
  return {
    object: 'model_catalog',
    openaiModelsEndpoint: '/v1/models',
    source: { image: 'runtime' },
    lines: [
      {
        channelId: 'chatgpt',
        lineId: 'web',
        enabled: true,
        wired: true,
        status: 'ready',
        configuredAccounts: 4,
        availableAccounts: 3,
        supportsImage: true,
        supportsEdit: true,
        models: [chatGptModel],
      },
      {
        channelId: 'chatgpt',
        lineId: 'codex',
        enabled: true,
        wired: true,
        status: 'unconfigured',
        configuredAccounts: 0,
        availableAccounts: 0,
        supportsImage: true,
        supportsEdit: true,
        models: [chatGptModel],
      },
      {
        channelId: 'vivify',
        lineId: 'vivify',
        enabled: true,
        wired: true,
        status: 'unavailable',
        configuredAccounts: 2,
        availableAccounts: 0,
        supportsImage: true,
        supportsEdit: false,
        models: [...FALLBACK_VIVIFY_IMAGE_MODELS],
      },
      {
        channelId: 'igly',
        lineId: 'igly',
        enabled: false,
        wired: true,
        status: 'disabled',
        configuredAccounts: 1,
        availableAccounts: 0,
        supportsImage: true,
        supportsEdit: false,
        models: [...FALLBACK_IGLY_IMAGE_MODELS],
      },
    ],
    imageModels: [
      chatGptModel,
      ...FALLBACK_VIVIFY_IMAGE_MODELS,
      ...FALLBACK_IGLY_IMAGE_MODELS,
    ],
    allModels: [
      chatGptModel,
      ...FALLBACK_VIVIFY_IMAGE_MODELS,
      ...FALLBACK_IGLY_IMAGE_MODELS,
    ],
  }
}

function renderDocsPage(options?: {
  props?: DocsPageProps
  getSystemSettings?: ConsoleDataSource['getSystemSettings']
  getModelCatalog?: ConsoleDataSource['getModelCatalog']
  omitGetSystemSettings?: boolean
  omitGetModelCatalog?: boolean
}) {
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

  const listApiKeys = vi.fn()
  const runDiagnosticImage = vi.fn()
  const listPendingVerifications = vi.fn()
  const updateSystemSettings = vi.fn()

  const getSystemSettings = options?.omitGetSystemSettings
    ? undefined
    : vi.fn(
        options?.getSystemSettings ??
          (async () => createSettingsSnapshot()),
      )
  const getModelCatalog = options?.omitGetModelCatalog
    ? undefined
    : vi.fn(
        options?.getModelCatalog ??
          (async () => createModelCatalogSnapshot()),
      )

  const dataSource = {
    getOverviewPool: vi.fn(),
    getOverviewCalls: vi.fn(),
    getChannelsCatalog: vi.fn(),
    listAccounts: vi.fn(),
    getAccountDetail: vi.fn(),
    getSystemSettings,
    getModelCatalog,
    listApiKeys,
    runDiagnosticImage,
    listPendingVerifications,
    updateSystemSettings,
  } as unknown as ConsoleDataSource

  const rendered = render(
    <ConsoleServicesProvider value={{ auth, dataSource }}>
      <Toaster />
      <DocsPage {...options?.props} />
    </ConsoleServicesProvider>,
  )

  return {
    ...rendered,
    spies: {
      getSystemSettings,
      getModelCatalog,
      listApiKeys,
      runDiagnosticImage,
      listPendingVerifications,
      updateSystemSettings,
    },
  }
}

describe('docsExamples 纯函数安全校验与示例生成', () => {
  it('空 baseUrl 使用 <YOUR_BASE_URL> 占位，且本机参考 origin 绝不拼接 /jovemage 静态前缀', () => {
    const resolved = resolveDocsBaseUrl(
      '',
      'https://console.example.com/jovemage/docs',
    )
    expect(resolved.source).toBe('placeholder')
    expect(resolved.isUnsafe).toBe(false)
    expect(resolved.effectiveBaseUrl).toBe(BASE_URL_PLACEHOLDER)
    expect(resolved.openAiBaseUrl).toBe(`${BASE_URL_PLACEHOLDER}/v1`)
    expect(resolved.browserOriginReference).toBe('https://console.example.com')
    expect(resolved.browserOriginReference).not.toContain('/jovemage')

    const bundle = buildDocsExamples({
      settings: { baseUrl: '', imageModelName: 'gpt-image-2.6' },
      browserOrigin: 'https://console.example.com/jovemage/docs',
    })
    expect(bundle.modelsCurl).toContain(`"${BASE_URL_PLACEHOLDER}/v1/models"`)
    expect(bundle.modelsCurl).not.toContain('/jovemage')
    expect(bundle.generationB64Curl).toContain(API_KEY_PLACEHOLDER)
  })

  it('合法 baseUrl（含 IPv6 字面量与固定路径前缀）正确规范化并去除末尾斜杠', () => {
    const resolved = resolveDocsBaseUrl('https://img.example.com:8443///')
    expect(resolved.source).toBe('configured')
    expect(resolved.isUnsafe).toBe(false)
    expect(resolved.effectiveBaseUrl).toBe('https://img.example.com:8443')
    expect(resolved.openAiBaseUrl).toBe('https://img.example.com:8443/v1')

    const ipv6 = resolveDocsBaseUrl('http://[::1]:7860/')
    expect(ipv6.source).toBe('configured')
    expect(ipv6.isUnsafe).toBe(false)
    expect(ipv6.effectiveBaseUrl).toBe('http://[::1]:7860')
    expect(ipv6.openAiBaseUrl).toBe('http://[::1]:7860/v1')

    const prefixed = resolveDocsBaseUrl('https://img.example.com/gateway/')
    expect(prefixed.source).toBe('configured')
    expect(prefixed.effectiveBaseUrl).toBe('https://img.example.com/gateway')
  })

  it.each([
    'https://img.example.com\ncurl https://evil.test',
    "https://img.example.com/';id;'",
    'https://img.example.com/$(whoami)',
    'https://img.example.com/`id`',
    'https://img.example.com | cat /etc/passwd',
    'https://user:pass@img.example.com',
    'https://img.example.com?token=leak',
    'https://img.example.com/[1-9]',
    'https://img.example.com/%2e%2e/admin',
    'https://img.example.com/a/../b',
    'https://img.example.com/./a',
    'javascript:alert(1)',
    'ftp://files.example.com',
  ])(
    '拦截危险或非法 baseUrl（%s），自动回退 <YOUR_BASE_URL> 且不拼入 cURL',
    (unsafeBaseUrl) => {
      const resolved = resolveDocsBaseUrl(unsafeBaseUrl)
      expect(resolved.source).toBe('unsafe_fallback')
      expect(resolved.isUnsafe).toBe(true)
      expect(resolved.warning).toBeTruthy()
      expect(resolved.effectiveBaseUrl).toBe(BASE_URL_PLACEHOLDER)

      const bundle = buildDocsExamples({
        settings: { baseUrl: unsafeBaseUrl, imageModelName: 'gpt-image-2.6' },
      })
      expect(bundle.modelsCurl).not.toContain(unsafeBaseUrl)
      expect(bundle.modelsCurl).toContain(`${BASE_URL_PLACEHOLDER}/v1/models`)
      expect(bundle.generationB64Curl).not.toContain('$(whoami)')
      expect(bundle.generationB64Curl).not.toContain('evil.test')
      expect(bundle.editMultipartCurl).not.toContain(unsafeBaseUrl)
    },
  )

  it.each([
    'gpt-image-2.6\nid',
    "gpt-image';rm -rf /",
    'gpt-image$(id)',
    'gpt-image`whoami`',
    'gpt image with space',
    'model"quote',
    '@/etc/passwd',
    '@.env',
    '-leading-flag',
    '.leading-dot',
  ])(
    '拦截危险 ChatGPT 模型名（%s），自动回退 <CHATGPT_IMAGE_MODEL> 且不拼入可执行 cURL',
    (unsafeModel) => {
      const resolved = resolveDocsChatGptModel({ imageModelName: unsafeModel })
      expect(resolved.source).toBe('unsafe_fallback')
      expect(resolved.isUnsafe).toBe(true)
      expect(resolved.warning).toBeTruthy()
      expect(resolved.model).toBe(CHATGPT_MODEL_PLACEHOLDER)

      const bundle = buildDocsExamples({
        settings: { baseUrl: 'https://img.example.com', imageModelName: unsafeModel },
      })
      expect(bundle.generationB64Curl).toContain(CHATGPT_MODEL_PLACEHOLDER)
      expect(bundle.generationB64Curl).not.toContain(unsafeModel)
      expect(bundle.editMultipartCurl).toContain(
        `--form-string 'model=${CHATGPT_MODEL_PLACEHOLDER}'`,
      )
      expect(bundle.editMultipartCurl).not.toContain(unsafeModel)
    },
  )

  it('生成的 JSON 响应样例与请求载荷合法，multipart 文本字段使用 --form-string 且转义过滤 \\r 与 !', () => {
    const bundle = buildDocsExamples({
      settings: {
        baseUrl: 'https://img.example.com/',
        imageModelName: 'custom-gpt-image-3',
      },
    })

    const parsedModels = JSON.parse(bundle.modelsResponseJson) as {
      object: string
      data: Array<{ id: string }>
    }
    expect(parsedModels.object).toBe('list')
    expect(parsedModels.data[0]?.id).toBe('custom-gpt-image-3')

    const parsedGen = JSON.parse(bundle.generationB64ResponseJson) as {
      data: Array<{ b64_json: string }>
    }
    expect(parsedGen.data[0]?.b64_json).toBeTruthy()

    const parsedGenUrl = JSON.parse(bundle.generationUrlResponseJson) as {
      data: Array<{ url: string }>
    }
    expect(parsedGenUrl.data[0]?.url).toBe(
      'https://img.example.com/images/2026/01/02/example-image.png',
    )

    // 验证 multipart 纯文本字段全部使用 --form-string，仅文件字段使用 -F
    expect(bundle.editMultipartCurl).toContain(
      "--form-string 'model=custom-gpt-image-3'",
    )
    expect(bundle.editMultipartCurl).toContain("--form-string 'n=1'")
    expect(bundle.editMultipartCurl).toContain(
      "--form-string 'response_format=b64_json'",
    )
    expect(bundle.editMultipartCurl).toContain("-F 'image[]=@reference-1.png'")
    expect(bundle.editMultipartCurl).toContain("-F 'mask=@mask.png'")
    expect(bundle.editMultipartCurl).not.toContain("-F 'model=")

    expect(bundle.mediaOriginalCurl).toContain(
      '/images/2026/01/02/example-image.png',
    )
    expect(bundle.mediaThumbnailCurl).toContain(
      '/image-thumbnails/2026/01/02/example-image.png',
    )

    const parsedErr = JSON.parse(bundle.errorEnvelopeJson) as {
      error: { code: string; type: string; message: string }
    }
    expect(parsedErr.error.code).toBe('unsupported_operation')
    expect(escapeShellSingleQuoted("a'b\r\nc")).toBe("'a'\\''b\nc'")
    expect(escapeShellSingleQuoted('line1\rline2')).toBe("'line1line2'")
    expect(escapeShellDoubleQuoted('hello!world')).toBe('"hello\\!world"')
    expect(
      resolveBrowserOriginReference('http://localhost:7860/jovemage/docs'),
    ).toBe('http://localhost:7860')
  })
})

describe('DocsPage 独立一级接口文档页', () => {
  const fetchSpy = vi.spyOn(globalThis, 'fetch')

  beforeEach(() => {
    fetchSpy.mockReset()
  })

  afterEach(() => {
    vi.clearAllMocks()
    window.history.replaceState(null, '', '/docs')
  })

  it('动态同步重命名的 ChatGPT 模型至模型目录与全部 3 条接口示例，且仅暴露 3 条业务接口', async () => {
    const renamedModel = 'custom-gpt-image-3'
    const { container, spies } = renderDocsPage({
      getSystemSettings: async () =>
        createSettingsSnapshot({
          baseUrl: 'https://api.example.com/',
          imageModelName: renamedModel,
        }),
      getModelCatalog: async () => createModelCatalogSnapshot(renamedModel),
    })

    await waitFor(() => {
      expect(screen.getByTestId('docs-active-chatgpt-model')).toHaveTextContent(
        renamedModel,
      )
    })

    // 确认模型目录与全部三条接口示例同步反映重命名模型
    expect(screen.getByTestId('docs-channel-chatgpt')).toHaveTextContent(
      renamedModel,
    )
    expect(screen.getByTestId('docs-resp-models')).toHaveTextContent(
      renamedModel,
    )
    expect(screen.getByTestId('docs-curl-generation-b64')).toHaveTextContent(
      `"model": "${renamedModel}"`,
    )
    expect(screen.getByTestId('docs-curl-edit-multipart')).toHaveTextContent(
      `--form-string 'model=${renamedModel}'`,
    )

    // 验证错误码与安全语义与 Go 实码对齐
    const errorsSection = container.querySelector('section#errors')!
    expect(errorsSection).toHaveTextContent('invalid_api_key')
    expect(errorsSection).toHaveTextContent('authentication_error')
    expect(errorsSection).toHaveTextContent('500 / 502 / 504')
    expect(errorsSection).toHaveTextContent('502 / 504 verification_pending')
    expect(errorsSection).toHaveTextContent('409 verification_pending')
    expect(errorsSection).toHaveTextContent('upstream_auth_failed')
    expect(errorsSection).toHaveTextContent('429 proxy_unavailable')
    expect(errorsSection).toHaveTextContent('access_policy_unavailable')
    expect(errorsSection).toHaveTextContent('setup_required')
    expect(errorsSection).toHaveTextContent('410')

    const mediaSection = container.querySelector('section#media')!
    expect(mediaSection).toHaveTextContent('{"detail": ...}')

    // 确认 4 条线路实时状态展示（就绪 / 未配置 / 不可用 / 已停用）
    expect(screen.getByTestId('docs-line-chatgpt-web')).toHaveTextContent(
      '就绪',
    )
    expect(screen.getByTestId('docs-line-chatgpt-codex')).toHaveTextContent(
      '未配置',
    )
    expect(screen.getByTestId('docs-line-vivify-vivify')).toHaveTextContent(
      '不可用',
    )
    expect(screen.getByTestId('docs-line-igly-igly')).toHaveTextContent(
      '已停用',
    )

    // 确认仅说明 3 条 /v1 业务接口、默认 b64_json、Vivify/igly 不支持编辑
    expect(screen.getByTestId('docs-curl-models')).toHaveTextContent(
      'https://api.example.com/v1/models',
    )
    expect(screen.getByTestId('docs-curl-generation-b64')).toHaveTextContent(
      '"response_format": "b64_json"',
    )
    expect(screen.getByTestId('docs-channel-vivify')).toHaveTextContent(
      '不支持编辑',
    )
    expect(screen.getByTestId('docs-channel-igly')).toHaveTextContent(
      '不支持编辑',
    )

    // 确认 6 大章节锚点齐全
    for (const id of [
      'overview',
      'models',
      'generations',
      'edits',
      'media',
      'errors',
    ]) {
      expect(container.querySelector(`section#${id}`)).not.toBeNull()
    }

    // 确认零原生受限表单控件
    expect(container.querySelectorAll('select')).toHaveLength(0)
    expect(container.querySelectorAll('input[type="date"]')).toHaveLength(0)
    expect(container.querySelectorAll('input[type="range"]')).toHaveLength(0)
    expect(container.querySelectorAll('input[type="file"]')).toHaveLength(0)

    // 确认未发任何业务请求或非文档只读调用
    expect(fetchSpy).not.toHaveBeenCalled()
    expect(spies.listApiKeys).not.toHaveBeenCalled()
    expect(spies.runDiagnosticImage).not.toHaveBeenCalled()
    expect(spies.listPendingVerifications).not.toHaveBeenCalled()
    expect(spies.updateSystemSettings).not.toHaveBeenCalled()
  })

  it('分段切换文生图（b64_json / url）与参考图编辑（Multipart / JSON Base64）示例并安全复制', async () => {
    const user = userEvent.setup()
    const writeTextSpy = vi.spyOn(navigator.clipboard, 'writeText')
    const { spies } = renderDocsPage({
      getSystemSettings: async () =>
        createSettingsSnapshot({ baseUrl: '', imageModelName: 'gpt-image-2.6' }),
    })

    await waitFor(() => {
      expect(screen.getByTestId('docs-effective-base-url')).toHaveTextContent(
        BASE_URL_PLACEHOLDER,
      )
    })

    // 未配置 base_url 时独立显示本机浏览器 origin 参考
    expect(
      screen.getByTestId('docs-browser-origin-reference'),
    ).toBeInTheDocument()

    // 切换文生图示例到 url
    await user.click(screen.getByRole('button', { name: '返回私有 url' }))
    expect(screen.getByTestId('docs-curl-generation-url')).toHaveTextContent(
      '"response_format": "url"',
    )

    // 切换参考图编辑示例到 JSON Base64
    await user.click(screen.getByRole('button', { name: 'JSON Base64' }))
    expect(screen.getByTestId('docs-curl-edit-json')).toHaveTextContent(
      'data:image/png;base64,<BASE64_REFERENCE_1>',
    )

    // 点击复制 JSON 编辑 cURL：仅携带占位符、不含任何真实密钥、零业务出站
    const copyBtn = within(screen.getByTestId('docs-curl-edit-json')).getByRole(
      'button',
      { name: /复制/ },
    )
    await user.click(copyBtn)

    expect(writeTextSpy).toHaveBeenCalledTimes(1)
    const copied = writeTextSpy.mock.calls[0]?.[0] ?? ''
    expect(copied).toContain(API_KEY_PLACEHOLDER)
    expect(copied).toContain(`${BASE_URL_PLACEHOLDER}/v1/images/edits`)
    expect(copied).not.toMatch(/sk-[A-Za-z0-9]{10,}/)
    expect(copied).not.toMatch(/Cookie:/i)
    expect(fetchSpy).not.toHaveBeenCalled()
    expect(spies.runDiagnosticImage).not.toHaveBeenCalled()

    // 点击模型目录中的单个模型标签同样触发安全复制
    await user.click(
      screen.getByRole('button', { name: '复制模型名 vivify-gpt-image-2' }),
    )
    expect(writeTextSpy).toHaveBeenLastCalledWith('vivify-gpt-image-2')
  })

  it('顶部三个快捷跳转按钮正确触发导航回调', async () => {
    const user = userEvent.setup()
    const onNavigateToKeys = vi.fn()
    const onNavigateToBasicSettings = vi.fn()
    const onNavigateToChatGptSettings = vi.fn()

    renderDocsPage({
      props: {
        onNavigateToKeys,
        onNavigateToBasicSettings,
        onNavigateToChatGptSettings,
      },
    })

    await user.click(screen.getByRole('button', { name: /管理 API 密钥/ }))
    await user.click(screen.getByRole('button', { name: /配置对外地址/ }))
    await user.click(
      screen.getByRole('button', { name: /修改 ChatGPT 模型名/ }),
    )

    expect(onNavigateToKeys).toHaveBeenCalledTimes(1)
    expect(onNavigateToBasicSettings).toHaveBeenCalledTimes(1)
    expect(onNavigateToChatGptSettings).toHaveBeenCalledTimes(1)
  })

  it('目录与配置接口读取失败时优雅降级展示参考文档且支持重新读取恢复', async () => {
    const user = userEvent.setup()
    let shouldFail = true
    renderDocsPage({
      getSystemSettings: async () => {
        if (shouldFail) {
          throw new Error('settings unavailable')
        }
        return createSettingsSnapshot({
          baseUrl: 'https://recovered.example.com',
          imageModelName: 'gpt-image-recovered',
        })
      },
      getModelCatalog: async () => {
        if (shouldFail) {
          throw new Error('catalog unavailable')
        }
        return createModelCatalogSnapshot('gpt-image-recovered')
      },
    })

    await waitFor(() => {
      expect(screen.getByTestId('docs-degraded-banner')).toBeInTheDocument()
    })

    expect(screen.getByTestId('docs-active-chatgpt-model')).toHaveTextContent(
      DEFAULT_CHATGPT_IMAGE_MODEL,
    )
    expect(screen.getByTestId('docs-channel-vivify')).toHaveTextContent(
      'vivify-gpt-image-2',
    )
    expect(screen.getByTestId('docs-channel-igly')).toHaveTextContent(
      'igly-gpt-image-2',
    )
    expect(screen.getByTestId('docs-curl-models')).toHaveTextContent(
      `${BASE_URL_PLACEHOLDER}/v1/models`,
    )

    // 点击重新读取恢复实时配置与模型目录
    shouldFail = false
    await user.click(screen.getByRole('button', { name: /重新读取/ }))
    await waitFor(() => {
      expect(
        screen.queryByTestId('docs-degraded-banner'),
      ).not.toBeInTheDocument()
    })
    expect(screen.getByTestId('docs-active-chatgpt-model')).toHaveTextContent(
      'gpt-image-recovered',
    )
    expect(screen.getByTestId('docs-curl-models')).toHaveTextContent(
      'https://recovered.example.com/v1/models',
    )
  })

  it('数据源省略可选读取方法时零报错降级展示完整参考文档', () => {
    renderDocsPage({
      omitGetSystemSettings: true,
      omitGetModelCatalog: true,
    })

    expect(
      screen.queryByTestId('docs-degraded-banner'),
    ).not.toBeInTheDocument()
    expect(screen.getByTestId('docs-active-chatgpt-model')).toHaveTextContent(
      DEFAULT_CHATGPT_IMAGE_MODEL,
    )
    expect(screen.getByTestId('docs-curl-models')).toHaveTextContent(
      `${BASE_URL_PLACEHOLDER}/v1/models`,
    )
  })

  it('支持初始 #hash 深链定位并在点击目录项时以 replaceState 同步无害锚点', async () => {
    const user = userEvent.setup()
    window.history.replaceState(null, '', '/docs#edits')
    const scrollSpy = vi.fn()
    Element.prototype.scrollIntoView = scrollSpy

    renderDocsPage({
      omitGetSystemSettings: true,
      omitGetModelCatalog: true,
    })

    const editsNavLinks = screen.getAllByRole('link', {
      name: /04/,
    })
    expect(
      editsNavLinks.some(
        (link) => link.getAttribute('aria-current') === 'location',
      ),
    ).toBe(true)
    expect(scrollSpy).toHaveBeenCalled()

    const errorsLink = screen.getAllByRole('link', { name: /06/ })[0]!
    await user.click(errorsLink)
    expect(window.location.hash).toBe('#errors')
    expect(errorsLink.getAttribute('aria-current')).toBe('location')
  })

  it('配置中存在不安全 base_url 或模型名时渲染告警并绝不拼入 cURL', async () => {
    renderDocsPage({
      getSystemSettings: async () =>
        createSettingsSnapshot({
          baseUrl: 'https://evil.example/$(whoami)',
          imageModelName: "bad';rm -rf /",
        }),
    })

    await waitFor(() => {
      expect(screen.getByTestId('docs-safety-warning')).toBeInTheDocument()
    })

    expect(screen.getByTestId('docs-curl-models')).toHaveTextContent(
      `${BASE_URL_PLACEHOLDER}/v1/models`,
    )
    expect(screen.getByTestId('docs-curl-models')).not.toHaveTextContent(
      '$(whoami)',
    )
    expect(screen.getByTestId('docs-curl-generation-b64')).toHaveTextContent(
      `"model": "${CHATGPT_MODEL_PLACEHOLDER}"`,
    )
    expect(
      screen.getByTestId('docs-curl-generation-b64'),
    ).not.toHaveTextContent('rm -rf')
  })
})

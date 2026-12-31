import * as React from 'react'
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
import { TooltipProvider } from '@/components/ui/tooltip'
import {
  ConsoleServiceError,
  type AuthSession,
  type ChannelCatalogSnapshot,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type DiagnosticImageInput,
  type DiagnosticImageResult,
  type FetchPrivateMediaOptions,
  type ModelCatalogSnapshot,
  type PendingVerificationListItem,
  type PendingVerificationsQuery,
  type PendingVerificationsResponse,
  type PrivateMediaBlobResult,
  type ResolvePendingVerificationInput,
  type ResolvePendingVerificationResult,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import {
  clearOpsHandoff,
  setOpsHandoff,
} from '@/lib/opsHandoff'
import {
  readPendingVerificationsPageSizePreference,
  writePendingVerificationsPageSizePreference,
} from '@/lib/preferences'
import {
  DebugCenterPage,
  type DebugCenterPageHandle,
  type DebugCenterPageProps,
} from './DebugCenterPage'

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

/** 构造含真实 PNG 签名与 IHDR 像素宽高的最小合法 PNG 文件（支持无 DOM 精确尺寸解析） */
function makePngFile(
  name: string,
  width: number,
  height: number,
  extraBytes = 0,
): File {
  const bytes = new Uint8Array(24 + Math.max(0, extraBytes))
  // PNG 签名
  bytes.set([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a], 0)
  // IHDR chunk length = 13
  bytes.set([0x00, 0x00, 0x00, 0x0d], 8)
  // "IHDR"
  bytes.set([0x49, 0x48, 0x44, 0x52], 12)
  const view = new DataView(bytes.buffer)
  view.setUint32(16, width, false)
  view.setUint32(20, height, false)
  return new File([bytes], name, { type: 'image/png' })
}

const DEFAULT_CHANNEL_CATALOG: ChannelCatalogSnapshot = {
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

const DEFAULT_MODEL_CATALOG: ModelCatalogSnapshot = {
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
      configuredAccounts: 3,
      availableAccounts: 2,
      supportsImage: true,
      supportsEdit: true,
      models: ['gpt-image-2.6'],
    },
    {
      channelId: 'chatgpt',
      lineId: 'codex',
      enabled: true,
      wired: true,
      status: 'ready',
      configuredAccounts: 2,
      availableAccounts: 1,
      supportsImage: true,
      supportsEdit: true,
      models: ['gpt-image-2.6'],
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
      models: ['vivify-wan-2.7-image'],
    },
    {
      channelId: 'igly',
      lineId: 'igly',
      enabled: true,
      wired: true,
      status: 'unconfigured',
      configuredAccounts: 0,
      availableAccounts: 0,
      supportsImage: true,
      supportsEdit: false,
      models: ['igly-flash'],
    },
  ],
  imageModels: ['gpt-image-2.6', 'vivify-wan-2.7-image', 'igly-flash'],
  allModels: ['gpt-image-2.6', 'vivify-wan-2.7-image', 'igly-flash'],
}

function makePendingRow(
  overrides: Partial<PendingVerificationListItem> & { taskId: string },
): PendingVerificationListItem {
  const { taskId, ...rest } = overrides
  return {
    taskId,
    source: 'image_task',
    callerKind: 'admin_diagnostic',
    callerLabel: '管理员单图诊断',
    operation: 'generate',
    channelId: 'chatgpt',
    lineId: 'codex',
    model: 'gpt-image-2.6',
    accountAlias: 'ops***@example.com',
    requestedCount: 1,
    outboundCount: 1,
    succeededCount: 0,
    status: 'pending_verification',
    usageRecorded: false,
    errorHttpStatus: 504,
    errorCode: 'verification_pending',
    errorType: 'server_error',
    errorMessage: '受理后超时待核验',
    createdAt: 1798521164,
    updatedAt: 1798521183,
    elapsedMs: 18500,
    recoveryState: 'manual_required',
    recoveryReasonCode: 'uncertain_acceptance',
    resolutionToken: `secret-resolution-token-${taskId}`,
    ...rest,
  }
}

function createAuthMock(initial?: Partial<AuthSession>) {
  let session: AuthSession = {
    phase: 'authenticated',
    authenticated: true,
    sessionEpoch: 1,
    displayName: 'Admin',
    version: '1.0.0',
    setup: {
      state: 'installed',
      database: null,
    },
    bootError: null,
    uncertainReason: null,
    sessionNotice: null,
    ...initial,
  }
  const listeners = new Set<() => void>()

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
    updateSession(patch: Partial<AuthSession>) {
      session = { ...session, ...patch }
      listeners.forEach((fn) => fn())
    },
  }
}

interface MockHarnessOptions {
  disableWrites?: boolean
  modelCatalog?: () => Promise<ModelCatalogSnapshot>
  channelCatalog?: () => Promise<ChannelCatalogSnapshot>
  runDiagnosticImage?: (
    input: DiagnosticImageInput,
    signal?: AbortSignal,
  ) => Promise<DiagnosticImageResult>
  listPendingVerifications?: (
    query?: PendingVerificationsQuery,
    signal?: AbortSignal,
  ) => Promise<PendingVerificationsResponse>
  resolvePendingVerification?: (
    input: ResolvePendingVerificationInput,
    signal?: AbortSignal,
  ) => Promise<ResolvePendingVerificationResult>
  fetchPrivateMediaBlob?: (
    rawUrl: string,
    options?: FetchPrivateMediaOptions,
  ) => Promise<PrivateMediaBlobResult>
  pageRef?: React.RefObject<DebugCenterPageHandle | null>
  pageProps?: DebugCenterPageProps
  session?: Partial<AuthSession>
}

function renderDebugCenter(options: MockHarnessOptions = {}) {
  const disableWrites = options.disableWrites ?? false
  const authMock = createAuthMock(options.session)

  const getModelCatalog = vi.fn(
    options.modelCatalog ?? (async () => DEFAULT_MODEL_CATALOG),
  )
  const getChannelCatalog = vi.fn(
    options.channelCatalog ?? (async () => DEFAULT_CHANNEL_CATALOG),
  )
  const runDiagnosticImage = vi.fn(
    options.runDiagnosticImage ??
      (async (input: DiagnosticImageInput): Promise<DiagnosticImageResult> => ({
        taskId: 'diag-task-001',
        created: 1798521200,
        channelId: input.channelId,
        lineId: input.channelId === 'chatgpt' ? 'codex' : input.channelId,
        model: input.model,
        operation: input.operation,
        elapsedMs: 3250,
        replayed: false,
        savedRels: ['2026/12/diag-001.png'],
        proxySource: 'group:default',
        callerKind: 'admin_diagnostic',
        images: [
          {
            url: '/images/2026/12/diag-001.png',
            rel: '2026/12/diag-001.png',
          },
        ],
      })),
  )
  const listPendingVerifications = vi.fn(
    options.listPendingVerifications ??
      (async (
        query?: PendingVerificationsQuery,
      ): Promise<PendingVerificationsResponse> => ({
        items: [],
        total: 0,
        page: query?.page ?? 1,
        pageSize: query?.pageSize ?? 50,
        asOf: '2026-12-30T08:00:00Z',
      })),
  )
  const resolvePendingVerification = vi.fn(
    options.resolvePendingVerification ??
      (async (
        input: ResolvePendingVerificationInput,
      ): Promise<ResolvePendingVerificationResult> => ({
        item: {
          taskId: input.taskId,
          source: 'image_task',
          callerKind: 'admin_diagnostic',
          callerLabel: '管理员单图诊断',
          operation: 'generate',
          channelId: 'chatgpt',
          lineId: 'codex',
          model: 'gpt-image-2.6',
          accountAlias: 'ops***@example.com',
          requestedCount: 1,
          outboundCount: 1,
          succeededCount: 0,
          status:
            input.action === 'confirm_failed'
              ? 'failed'
              : 'pending_verification',
          usageRecorded: false,
          errorHttpStatus: null,
          errorCode: '',
          errorType: '',
          errorMessage: '',
          createdAt: 1798521164,
          updatedAt: 1798521264,
          elapsedMs: 18500,
        },
      })),
  )
  const fetchPrivateMediaBlob = vi.fn(
    options.fetchPrivateMediaBlob ??
      (async () => ({
        blob: new Blob([new Uint8Array([1, 2, 3])], { type: 'image/png' }),
        objectUrl: 'blob:mock-private-image-url',
        contentType: 'image/png',
        size: 3,
        revoke: vi.fn(),
      })),
  )

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog,
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    getModelCatalog,
    runDiagnosticImage: disableWrites ? undefined : runDiagnosticImage,
    listPendingVerifications,
    resolvePendingVerification: disableWrites
      ? undefined
      : resolvePendingVerification,
    fetchPrivateMediaBlob,
  }

  const view = render(
    <ConsoleServicesProvider value={{ auth: authMock.auth, dataSource }}>
      <TooltipProvider delayDuration={0}>
        <Toaster />
        <DebugCenterPage ref={options.pageRef} {...options.pageProps} />
      </TooltipProvider>
    </ConsoleServicesProvider>,
  )

  return {
    ...view,
    authMock,
    spies: {
      getModelCatalog,
      getChannelCatalog,
      runDiagnosticImage,
      listPendingVerifications,
      resolvePendingVerification,
      fetchPrivateMediaBlob,
    },
  }
}

describe('DebugCenterPage（F4 调试中心：实时目录、单图诊断与待核验条件裁决）', () => {
  beforeEach(() => {
    window.localStorage.clear()
    clearOpsHandoff()
  })

  afterEach(() => {
    clearOpsHandoff()
    vi.restoreAllMocks()
  })

  it('并行加载实时目录与单行四线路能力带，L2 参数收纳进 Popover 且零可见原生 <select>', async () => {
    const user = userEvent.setup()
    const { container, spies } = renderDebugCenter()

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(1)
      expect(spies.getChannelCatalog).toHaveBeenCalledTimes(1)
    })

    // 展示单行紧凑四线路能力胶囊、单张生成徽章与空态占位
    expect(screen.getByTestId('catalog-line-chatgpt-web')).toHaveTextContent(
      'ChatGPT · Web',
    )
    expect(screen.getByTestId('catalog-line-chatgpt-codex')).toHaveTextContent(
      'ChatGPT · Codex',
    )
    expect(screen.getByTestId('catalog-line-vivify-vivify')).toHaveTextContent(
      '暂不可用',
    )
    expect(screen.getByTestId('catalog-line-igly-igly')).toHaveTextContent(
      '未配置',
    )
    expect(screen.getByText('单张生成')).toBeInTheDocument()
    expect(
      within(screen.getByTestId('diagnostic-result-panel')).getByText(
        '尚未发起单图诊断',
      ),
    ).toBeInTheDocument()

    // L2 低频参数收敛为摘要胶囊按钮，点击展开 Popover 可调尺寸 / 画质 / 返回格式
    const paramsTrigger = screen.getByTestId('diagnostic-params-trigger')
    expect(paramsTrigger).toHaveTextContent(
      '参数：默认尺寸 · 默认画质 · 内联 Base64',
    )
    await user.click(paramsTrigger)
    expect(screen.getByRole('combobox', { name: '尺寸' })).toHaveTextContent(
      '模型默认',
    )
    expect(screen.getByRole('combobox', { name: '画质' })).toHaveTextContent(
      '模型默认',
    )
    expect(screen.getByRole('combobox', { name: '返回格式' })).toHaveTextContent(
      '内联 Base64',
    )
    await user.keyboard('{Escape}')

    // 通过紧凑 Info 图标 Tooltip 披露不承诺固定 Web / Codex 规则（自然中文无协议术语）
    const infoBtn = screen.getByRole('button', { name: '线路调度说明' })
    await user.hover(infoBtn)
    const tooltip = await screen.findByRole('tooltip')
    expect(tooltip).toHaveTextContent(
      /点击线路仅预选渠道与模型，实际执行线路以服务端调度结果为准，不承诺固定 Web \/ Codex/,
    )

    // 严格零可见原生 <select>（仅允许 Radix Select 内部 aria-hidden 表单同步隐藏节点）
    const visibleNativeSelects = Array.from(
      container.querySelectorAll('select'),
    ).filter((el) => el.getAttribute('aria-hidden') !== 'true')
    expect(visibleNativeSelects.length).toBe(0)
    // 待核验工作区默认折叠且首屏不多发多余列表请求
    expect(spies.listPendingVerifications).not.toHaveBeenCalled()
  })

  it('实时目录加载失败或模型热改名过期时绝不以静态模型兜底，禁用提交并提示刷新', async () => {
    const user = userEvent.setup()

    // 1. 首次加载失败场景
    const failedHarness = renderDebugCenter({
      modelCatalog: async () => {
        throw new ConsoleServiceError({
          kind: 'unavailable',
          status: 503,
          code: 'catalog_unavailable',
          message: '模型目录服务暂不可用',
        })
      },
    })

    await waitFor(() => {
      expect(
        screen.getByText(/实时模型目录获取失败：模型目录服务暂不可用/),
      ).toBeInTheDocument()
    })
    expect(screen.getByTestId('diagnostic-submit-button')).toBeDisabled()
    failedHarness.unmount()

    // 2. 刷新后当前已选模型从实时目录移除（过期失配）
    let catalogCall = 0
    const renamedHarness = renderDebugCenter({
      modelCatalog: async () => {
        catalogCall += 1
        if (catalogCall === 1) return DEFAULT_MODEL_CATALOG
        return {
          ...DEFAULT_MODEL_CATALOG,
          lines: DEFAULT_MODEL_CATALOG.lines.map((line) =>
            line.channelId === 'chatgpt'
              ? { ...line, models: ['gpt-image-3.0-hot'] }
              : line,
          ),
          imageModels: [
            'gpt-image-3.0-hot',
            'vivify-wan-2.7-image',
            'igly-flash',
          ],
          allModels: [
            'gpt-image-3.0-hot',
            'vivify-wan-2.7-image',
            'igly-flash',
          ],
        }
      },
    })

    await waitFor(() => {
      expect(renamedHarness.spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })

    // 填写提示词并勾选耗额确认
    await user.type(
      screen.getByLabelText(/提示词（必填）/),
      'test prompt for stale model check',
    )
    await user.click(screen.getByRole('checkbox'))
    expect(screen.getByTestId('diagnostic-submit-button')).toBeEnabled()

    // 手动刷新目录导致旧模型 gpt-image-2.6 过期
    await user.click(screen.getByRole('button', { name: '刷新目录' }))
    await waitFor(() => {
      expect(
        screen.getByTestId('catalog-selection-mismatch'),
      ).toHaveTextContent(/gpt-image-2\.6.*已不在渠道/)
    })

    // 耗额确认已重置且主提交按钮禁用，零出站
    expect(screen.getByRole('checkbox')).toHaveAttribute(
      'data-state',
      'unchecked',
    )
    expect(screen.getByTestId('diagnostic-submit-button')).toBeDisabled()
    expect(renamedHarness.spies.runDiagnosticImage).not.toHaveBeenCalled()
  })

  it('切换至 vivify/igly 自动禁用并切回文生图，且修改参数或提交后自动重置耗额确认，双击单飞只发一次', async () => {
    const user = userEvent.setup()
    const deferredSubmit = createDeferred<DiagnosticImageResult>()

    const { spies } = renderDebugCenter({
      runDiagnosticImage: () => deferredSubmit.promise,
    })

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })

    // ChatGPT 下可进入 edit 模式
    await user.click(screen.getByRole('button', { name: /参考图编辑/ }))
    expect(screen.getByLabelText('参考图与蒙版编辑文件区')).toBeInTheDocument()

    // 点击 Vivify 线路卡：自动切回文生图并提示不支持编辑
    await user.click(screen.getByTestId('catalog-line-vivify-vivify'))
    expect(
      screen.queryByLabelText('参考图与蒙版编辑文件区'),
    ).not.toBeInTheDocument()
    expect(
      screen.getByText(/仅支持文生图，已自动切换回文生图模式/),
    ).toBeInTheDocument()

    // 在 Vivify 下再次点击参考图编辑：保持 generate 且零出站
    await user.click(screen.getByRole('button', { name: /参考图编辑/ }))
    expect(
      screen.queryByLabelText('参考图与蒙版编辑文件区'),
    ).not.toBeInTheDocument()

    // 切回 ChatGPT 并填写提示词
    await user.click(screen.getByTestId('catalog-line-chatgpt-web'))
    const promptInput = screen.getByLabelText(/提示词（必填）/)
    await user.type(promptInput, 'minimalist poster')

    // 未勾选确认前禁用
    const submitBtn = screen.getByTestId('diagnostic-submit-button')
    expect(submitBtn).toBeDisabled()

    // 勾选后修改 prompt -> 立即自动重置为未确认
    const confirmCheckbox = screen.getByRole('checkbox')
    await user.click(confirmCheckbox)
    expect(confirmCheckbox).toHaveAttribute('data-state', 'checked')
    expect(submitBtn).toBeEnabled()

    await user.type(promptInput, ' warm paper')
    expect(confirmCheckbox).toHaveAttribute('data-state', 'unchecked')
    expect(submitBtn).toBeDisabled()

    // 重新勾选并连点提交 -> 单飞仅产生 1 次请求，且提交触发瞬间立刻重置勾选
    await user.click(confirmCheckbox)
    fireEvent.click(submitBtn)
    fireEvent.click(submitBtn)

    expect(spies.runDiagnosticImage).toHaveBeenCalledTimes(1)
    expect(confirmCheckbox).toHaveAttribute('data-state', 'unchecked')
    const submittedPayload = spies.runDiagnosticImage.mock.calls[0]?.[0]
    expect(submittedPayload).toMatchObject({
      channelId: 'chatgpt',
      model: 'gpt-image-2.6',
      operation: 'generate',
      prompt: 'minimalist poster warm paper',
      n: 1,
      confirmQuotaConsumption: true,
      responseFormat: 'b64_json',
    })
    // generate 模式绝不附带 images 或 mask
    expect(submittedPayload?.images).toBeUndefined()
    expect(submittedPayload?.mask).toBeUndefined()

    // 响应返回实际执行线路为 codex（不同于预选 web）
    await act(async () => {
      deferredSubmit.resolve({
        taskId: 'diag-task-codex-99',
        created: 1798521300,
        channelId: 'chatgpt',
        lineId: 'codex',
        model: 'gpt-image-2.6',
        operation: 'generate',
        elapsedMs: 4120,
        replayed: false,
        savedRels: ['2026/12/diag-99.png'],
        proxySource: 'direct',
        callerKind: 'admin_diagnostic',
        images: [
          {
            url: '/images/2026/12/diag-99.png',
            rel: '2026/12/diag-99.png',
          },
        ],
      })
    })

    await waitFor(() => {
      expect(
        screen.getByTestId('diagnostic-actual-line-banner'),
      ).toHaveTextContent('实际执行线路：ChatGPT / Codex')
    })
    expect(
      screen.getByText(/此前预选了 Web 线路，服务端实际调度至/),
    ).toBeInTheDocument()
    // 结果区主角置顶：生成大图区位于元信息段之前
    const heroResult = screen.getByTestId('diagnostic-hero-result')
    const metaSection = screen.getByTestId('diagnostic-result-meta')
    expect(
      heroResult.compareDocumentPosition(metaSection) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy()
  })

  it('多参考图编辑保序上传，重排首图导致蒙版尺寸失配时立即行内报错并零出站', async () => {
    const user = userEvent.setup()
    const { spies } = renderDebugCenter()

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })

    await user.click(screen.getByRole('button', { name: /参考图编辑/ }))
    await user.type(
      screen.getByLabelText(/提示词（必填）/),
      'blend two references with mask',
    )

    // 投放区支持键盘 Enter 触发文件选择
    const dropzone = screen.getByRole('button', {
      name: /选择或拖拽参考图/,
    })
    const imagesInput = screen.getByTestId(
      'diagnostic-images-input',
    ) as HTMLInputElement
    const clickSpy = vi.spyOn(imagesInput, 'click')
    dropzone.focus()
    fireEvent.keyDown(dropzone, { key: 'Enter' })
    expect(clickSpy).toHaveBeenCalledTimes(1)

    // 上传两张不同尺寸 PNG：#1 为 512×512，#2 为 1024×1024
    const imgA = makePngFile('first-512.png', 512, 512)
    const imgB = makePngFile('second-1024.png', 1024, 1024)
    const maskMatchA = makePngFile('mask-512.png', 512, 512)

    fireEvent.change(imagesInput, { target: { files: [imgA, imgB] } })
    const maskInput = screen.getByTestId(
      'diagnostic-mask-input',
    ) as HTMLInputElement
    fireEvent.change(maskInput, { target: { files: [maskMatchA] } })

    // 等待异步尺寸探测完成并确认匹配
    await waitFor(() => {
      expect(screen.getByText('与首图尺寸一致')).toBeInTheDocument()
    })

    // 勾选确认并提交：应严格保序 [imgA, imgB] + maskMatchA
    await user.click(screen.getByRole('checkbox'))
    const submitBtn = screen.getByTestId('diagnostic-submit-button')
    expect(submitBtn).toBeEnabled()
    await user.click(submitBtn)

    await waitFor(() => {
      expect(spies.runDiagnosticImage).toHaveBeenCalledTimes(1)
    })
    const firstCall = spies.runDiagnosticImage.mock.calls[0]?.[0]
    expect(firstCall?.operation).toBe('edit')
    expect(firstCall?.images?.map((f) => f.name)).toEqual([
      'first-512.png',
      'second-1024.png',
    ])
    expect(firstCall?.mask?.name).toBe('mask-512.png')

    // 把 #2（1024×1024）置顶为新的首图 #1 -> 蒙版（512×512）立即触发失配校验并阻断提交
    await user.click(screen.getByRole('button', { name: '置顶参考图 #2' }))

    await waitFor(() => {
      expect(
        screen.getByText(
          /蒙版尺寸（512×512）必须与首张参考图尺寸（1024×1024）完全一致/,
        ),
      ).toBeInTheDocument()
    })

    await user.click(screen.getByRole('checkbox'))
    expect(screen.getByTestId('diagnostic-submit-button')).toBeDisabled()
    // 强行触发表单 submit 仍零出站
    fireEvent.submit(
      screen.getByTestId('diagnostic-submit-button').closest('form')!,
    )
    expect(spies.runDiagnosticImage).toHaveBeenCalledTimes(1)
  })

  it('校验成功结果的回调（任务详情、图库定位）并拦截不安全的 SVG 内联 Base64', async () => {
    const user = userEvent.setup()
    const onOpenTaskDetail = vi.fn()
    const onOpenTaskInGallery = vi.fn()

    const { spies } = renderDebugCenter({
      pageProps: {
        onOpenTaskDetail,
        onOpenTaskInGallery,
      },
      runDiagnosticImage: async () => ({
        taskId: 'diag-task-svg-guard',
        created: 1798521350,
        channelId: 'chatgpt',
        lineId: 'web',
        model: 'gpt-image-2.6',
        operation: 'generate',
        elapsedMs: 980,
        replayed: true,
        savedRels: [],
        proxySource: 'direct',
        callerKind: 'admin_diagnostic',
        images: [
          {
            b64Json: 'data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=',
          },
        ],
      }),
    })

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })

    await user.type(screen.getByLabelText(/提示词（必填）/), 'check safe inline')
    await user.click(screen.getByRole('checkbox'))
    await user.click(screen.getByTestId('diagnostic-submit-button'))

    await waitFor(() => {
      expect(
        screen.getByText(/返回图片载荷未通过安全校验/),
      ).toBeInTheDocument()
    })
    // 绝不渲染恶意 SVG <img>
    expect(
      screen.queryByAltText(/单图诊断内联产物/),
    ).not.toBeInTheDocument()

    // 触发任务详情与图库定位回调
    await user.click(screen.getByRole('button', { name: '查看任务详情' }))
    expect(onOpenTaskDetail).toHaveBeenCalledWith('diag-task-svg-guard')

    const galleryButtons = screen.getAllByRole('button', {
      name: '在图库中定位',
    })
    await user.click(galleryButtons[0]!)
    expect(onOpenTaskInGallery).toHaveBeenCalledWith('diag-task-svg-guard', 0)
  })

  it('诊断返回 verification_pending 或浏览器本地超时：不猜测任务号、不自动重发，并提供双人工核对入口', async () => {
    const user = userEvent.setup()
    const onNavigateToImageTasks = vi.fn()
    let failMode: 'verification_pending' | 'timeout' = 'verification_pending'

    const { spies } = renderDebugCenter({
      pageProps: { onNavigateToImageTasks },
      runDiagnosticImage: async () => {
        if (failMode === 'verification_pending') {
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 504,
            code: 'verification_pending',
            errorType: 'server_error',
            elapsedMs: 12345,
            message: '上游受理结果未确认（verification_pending）',
            outcomeUnknown: true,
          })
        }
        throw new ConsoleServiceError({
          kind: 'network_unknown',
          code: 'request_timeout',
          message: '请求超时，无法确认服务端是否已处理',
          outcomeUnknown: true,
        })
      },
    })

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })

    await user.type(screen.getByLabelText(/提示词（必填）/), 'test pending error')
    await user.click(screen.getByRole('checkbox'))
    await user.click(screen.getByTestId('diagnostic-submit-button'))

    const guidance = await screen.findByTestId('diagnostic-no-task-id-guidance')
    expect(guidance).toHaveTextContent('错误响应不含权威任务号')
    expect(guidance).toHaveTextContent('verification_pending')
    expect(guidance).toHaveTextContent('pending_verification')
    expect(screen.getByTestId('diagnostic-failure-box')).toHaveTextContent(
      '12.35 s (12345 ms)',
    )

    // 点击「前往图片任务列表核对」触发回调
    await user.click(
      within(guidance).getByRole('button', { name: '前往图片任务列表核对' }),
    )
    expect(onNavigateToImageTasks).toHaveBeenCalledTimes(1)

    // 点击「展开待核验工作区核对」展开独立待核验工作区并触发只读加载
    await user.click(
      within(guidance).getByRole('button', { name: '展开待核验工作区核对' }),
    )
    await waitFor(() => {
      expect(spies.listPendingVerifications).toHaveBeenCalledTimes(1)
    })

    // 浏览器本地超时情形：绝不断言服务端已挂起或未受理
    failMode = 'timeout'
    await user.click(screen.getByRole('checkbox'))
    await user.click(screen.getByTestId('diagnostic-submit-button'))

    await waitFor(() => {
      expect(
        screen.getByTestId('diagnostic-no-task-id-guidance'),
      ).toHaveTextContent(/无法断言服务端是否已挂起为.*或是否尚未受理/)
    })
    // 总计两次显式提交，绝无自动重发
    expect(spies.runDiagnosticImage).toHaveBeenCalledTimes(2)
  })

  it('待核验工作区：消费一次性 pending_task 交接、拒非法 taskId、区分孤立防重事实、永不泄露 resolutionToken', async () => {
    const user = userEvent.setup()
    const onOpenTaskDetail = vi.fn()
    writePendingVerificationsPageSizePreference(50)

    const imageTaskRow = makePendingRow({
      taskId: 'task-img-888',
      source: 'image_task',
      resolutionToken: 'ULTRA_SECRET_TOKEN_IMG_888',
    })
    const orphanDedupRow = makePendingRow({
      taskId: 'task-dedup-999',
      source: 'dedup_fact',
      resolutionToken: 'ULTRA_SECRET_TOKEN_DEDUP_999',
    })

    // 写入一次性跨页内存交接
    setOpsHandoff(
      { kind: 'pending_task', taskId: 'task-img-888' },
      { sessionEpoch: 1 },
    )

    const { spies } = renderDebugCenter({
      pageProps: { onOpenTaskDetail },
      listPendingVerifications: async (query) => {
        const all = [imageTaskRow, orphanDedupRow]
        const filtered = all.filter((row) =>
          query?.taskId ? row.taskId === query.taskId : true,
        )
        return {
          items: filtered,
          total: filtered.length,
          page: query?.page ?? 1,
          pageSize: query?.pageSize ?? 50,
          asOf: '2026-12-30T08:10:00Z',
        }
      },
    })

    // 挂载自动消费交接 -> 自动展开并按精确 task_id 请求，默认页长 50
    await waitFor(() => {
      expect(spies.listPendingVerifications).toHaveBeenCalledWith(
        {
          channel: undefined,
          taskId: 'task-img-888',
          page: 1,
          pageSize: 50,
        },
        expect.any(AbortSignal),
      )
    })

    const workspace = screen.getByTestId('pending-verifications-workspace')
    expect(within(workspace).getByTestId('pending-row-task-img-888')).toBeInTheDocument()
    // 紧凑 28px 独立 StatPills 展示待核验数量与 UTC+8 快照时间 HH:mm:ss
    const pendingStats = within(workspace).getByTestId(
      'pending-verifications-stat-pill',
    )
    expect(pendingStats).toHaveTextContent(/待核验\s*1/)
    expect(pendingStats).toHaveTextContent('快照 16:10:00')

    // 清除精确 task_id 以查看全部（含孤立防重事实）
    await user.click(
      within(workspace).getByRole('button', { name: '清除精确任务 ID' }),
    )
    await waitFor(() => {
      expect(
        within(workspace).getByTestId('pending-row-task-dedup-999'),
      ).toBeInTheDocument()
    })

    // 严格区分 image_task（可看详情）与 dedup_fact（禁用详情且明确标注），行内「确认失败」采用克制 danger-ghost
    const imgRowEl = within(workspace).getByTestId('pending-row-task-img-888')
    expect(
      within(imgRowEl).getByRole('button', {
        name: '确认失败 task-img-888',
      }),
    ).toHaveAttribute('data-variant', 'danger-ghost')
    await user.click(
      within(imgRowEl).getByRole('button', { name: '查看任务详情' }),
    )
    expect(onOpenTaskDetail).toHaveBeenCalledWith('task-img-888')

    const dedupRowEl = within(workspace).getByTestId(
      'pending-row-task-dedup-999',
    )
    expect(dedupRowEl).toHaveTextContent('孤立防重事实（无可见任务详情）')
    expect(
      within(dedupRowEl).getByRole('button', { name: '无可见任务详情' }),
    ).toBeDisabled()

    // 安全红线：严禁在 DOM 中出现 resolutionToken，严禁出现确认成功或上传补图按钮
    expect(document.body.innerHTML).not.toContain('ULTRA_SECRET_TOKEN_IMG_888')
    expect(document.body.innerHTML).not.toContain(
      'ULTRA_SECRET_TOKEN_DEDUP_999',
    )
    expect(
      screen.queryByRole('button', { name: /确认成功|上传补图/ }),
    ).not.toBeInTheDocument()

    // 非法 taskId 草稿：回车提交行内报错且零额外请求
    const callsBeforeInvalid = spies.listPendingVerifications.mock.calls.length
    const taskIdInput = within(workspace).getByLabelText('精确任务 ID 筛选')
    await user.clear(taskIdInput)
    await user.type(taskIdInput, '../etc/passwd{Enter}')
    expect(within(workspace).getByRole('alert')).toHaveTextContent(/\.\./)
    expect(spies.listPendingVerifications).toHaveBeenCalledTimes(
      callsBeforeInvalid,
    )

    // 精确合法 taskId 查询空集：展示统一 EmptyState 诚实空态文案
    await user.clear(taskIdInput)
    await user.type(taskIdInput, 'non-existent-task-404{Enter}')
    await waitFor(() => {
      expect(
        within(workspace).getByTestId('pending-verifications-empty'),
      ).toHaveTextContent(
        '未找到匹配的待核验记录（可能已恢复完成、已裁决或不存在）',
      )
    })

    // 主动切换每页条数 -> 写入独立偏好
    const pageSizeTrigger = within(workspace).getByRole('combobox', {
      name: '每页显示条数',
    })
    await user.click(pageSizeTrigger)
    await user.click(screen.getByRole('option', { name: '每页 20 条' }))
    await waitFor(() => {
      expect(readPendingVerificationsPageSizePreference()).toBe(20)
    })
  })

  it('待核验条件裁决：二次确认成功销毁令牌并重读；409 冲突立即作废旧令牌只读重读绝不自动重放', async () => {
    const user = userEvent.setup()
    let pendingList: PendingVerificationListItem[] = [
      makePendingRow({
        taskId: 'task-resolve-1',
        resolutionToken: 'TOKEN_RESOLVE_1_SECRET',
      }),
      makePendingRow({
        taskId: 'task-conflict-2',
        resolutionToken: 'TOKEN_CONFLICT_2_SECRET',
      }),
    ]

    const { spies } = renderDebugCenter({
      listPendingVerifications: async (query) => ({
        items: pendingList,
        total: pendingList.length,
        page: query?.page ?? 1,
        pageSize: query?.pageSize ?? 50,
        asOf: '2026-12-30T08:20:00Z',
      }),
      resolvePendingVerification: async (input) => {
        if (input.taskId === 'task-conflict-2') {
          pendingList = pendingList.filter(
            (row) => row.taskId !== 'task-conflict-2',
          )
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'stale_resolution_token',
            message: '核验条件令牌已过期，请刷新核对',
          })
        }
        pendingList = pendingList.filter((row) => row.taskId !== input.taskId)
        return {
          item: {
            taskId: input.taskId,
            source: 'image_task',
            callerKind: 'admin_diagnostic',
            callerLabel: '管理员单图诊断',
            operation: 'generate',
            channelId: 'chatgpt',
            lineId: 'codex',
            model: 'gpt-image-2.6',
            accountAlias: 'ops***@example.com',
            requestedCount: 1,
            outboundCount: 1,
            succeededCount: 0,
            // allow_retry 响应保留原 pending_verification 状态，前端绝不据此宣称仍挂起
            status: 'pending_verification',
            usageRecorded: false,
            errorHttpStatus: null,
            errorCode: '',
            errorType: '',
            errorMessage: '',
            createdAt: 1798521164,
            updatedAt: 1798521264,
            elapsedMs: 18500,
          },
        }
      },
    })

    // 展开待核验工作区
    await user.click(screen.getByRole('button', { name: '展开待核验工作区' }))
    await waitFor(() => {
      expect(screen.getByTestId('pending-row-task-resolve-1')).toBeInTheDocument()
    })

    // 1. 对 task-resolve-1 发起 allow_retry 二次确认
    await user.click(
      screen.getByRole('button', { name: '允许重试 task-resolve-1' }),
    )
    const dialog = screen.getByRole('dialog')
    expect(dialog).toHaveTextContent(/不会立即自动重新生成图片/)
    // 弹窗内严禁展示令牌
    expect(dialog.innerHTML).not.toContain('TOKEN_RESOLVE_1_SECRET')

    await user.type(
      within(dialog).getByLabelText(/核验说明/),
      '已核实上游未出图，允许重新发起',
    )
    await user.click(
      within(dialog).getByRole('button', { name: '确认释放幂等限制' }),
    )

    await waitFor(() => {
      expect(spies.resolvePendingVerification).toHaveBeenCalledWith(
        {
          taskId: 'task-resolve-1',
          action: 'allow_retry',
          resolutionToken: 'TOKEN_RESOLVE_1_SECRET',
          reason: '已核实上游未出图，允许重新发起',
        },
        expect.any(AbortSignal),
      )
    })
    // 成功后重读最新列表，旧行已消失
    await waitFor(() => {
      expect(
        screen.queryByTestId('pending-row-task-resolve-1'),
      ).not.toBeInTheDocument()
    })

    // 2. 对 task-conflict-2 发起 confirm_failed，命中 409 冲突 -> 立即作废并重读，绝不自动重放
    await user.click(
      screen.getByRole('button', { name: '确认失败 task-conflict-2' }),
    )
    const confirmDialog = screen.getByRole('dialog')
    await user.click(
      within(confirmDialog).getByRole('button', { name: '确认闭合为失败' }),
    )

    await waitFor(() => {
      expect(
        screen.getByText(/核验条件冲突或令牌已过期（409）/),
      ).toBeInTheDocument()
    })
    // 409 后自动只读重读，且 resolvePendingVerification 未自动重放（总计仅 2 次）
    expect(spies.resolvePendingVerification).toHaveBeenCalledTimes(2)
    await waitFor(() => {
      expect(
        screen.queryByTestId('pending-row-task-conflict-2'),
      ).not.toBeInTheDocument()
    })
  })

  it('会话换代与 pagehide 立即清空内存结果与待核验令牌；未装配写接口时禁用提交且无演示横幅', async () => {
    const user = userEvent.setup()

    const { authMock, spies } = renderDebugCenter({
      listPendingVerifications: async () => ({
        items: [
          makePendingRow({
            taskId: 'task-ephemeral-1',
            resolutionToken: 'EPHEMERAL_TOKEN_XYZ',
          }),
        ],
        total: 1,
        page: 1,
        pageSize: 50,
        asOf: '2026-12-30T08:30:00Z',
      }),
    })

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })

    await user.click(screen.getByRole('button', { name: '展开待核验工作区' }))
    await waitFor(() => {
      expect(
        screen.getByTestId('pending-row-task-ephemeral-1'),
      ).toBeInTheDocument()
    })

    // 打开二次确认弹窗后触发 pagehide -> 立即清空待核验行并作废确认态
    await user.click(
      screen.getByRole('button', { name: '确认失败 task-ephemeral-1' }),
    )
    expect(screen.getByRole('dialog')).toBeInTheDocument()

    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(
        screen.queryByTestId('pending-row-task-ephemeral-1'),
      ).not.toBeInTheDocument()
    })

    // 会话换代重建工作区，不保留旧输入
    await user.type(screen.getByLabelText(/提示词（必填）/), 'transient prompt')
    act(() => {
      authMock.updateSession({ sessionEpoch: 2 })
    })
    expect(screen.getByLabelText(/提示词（必填）/)).toHaveValue('')

    // 未装配写接口时禁用提交且不展示演示横幅
    const readonlyHarness = renderDebugCenter({ disableWrites: true })
    await waitFor(() => {
      expect(readonlyHarness.spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })
    expect(
      screen.queryByText(/当前处于只读演示模式/),
    ).not.toBeInTheDocument()
    const submitButtons = screen.getAllByTestId('diagnostic-submit-button')
    expect(submitButtons[submitButtons.length - 1]).toBeDisabled()
  })

  it('提示词超 32 KiB UTF-8 阻断零出站；合法 PNG b64Json 安全预览；待核验快照变化自动作废弹窗并支持 Esc 关闭', async () => {
    const user = userEvent.setup()
    let pendingList: PendingVerificationListItem[] = [
      makePendingRow({
        taskId: 'task-outcome-unknown',
        resolutionToken: 'TOKEN_OUTCOME_UNKNOWN',
      }),
    ]

    const { spies } = renderDebugCenter({
      runDiagnosticImage: async () => ({
        taskId: 'diag-task-b64-ok',
        created: 1798521400,
        channelId: 'chatgpt',
        lineId: 'web',
        model: 'gpt-image-2.6',
        operation: 'generate',
        elapsedMs: 1120,
        replayed: false,
        savedRels: [],
        proxySource: 'direct',
        callerKind: 'admin_diagnostic',
        images: [
          {
            b64Json: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=',
          },
        ],
      }),
      listPendingVerifications: async (query) => ({
        items: pendingList,
        total: pendingList.length,
        page: query?.page ?? 1,
        pageSize: query?.pageSize ?? 50,
        asOf: '2026-12-30T08:40:00Z',
      }),
      resolvePendingVerification: async () => {
        pendingList = []
        throw new ConsoleServiceError({
          kind: 'network_unknown',
          code: 'network_error',
          message: '网络连接中断，无法确认服务端是否已处理',
          outcomeUnknown: true,
        })
      },
    })

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })

    // 1. 超过 32 KiB UTF-8 的中文提示词立即报错并禁用提交（零出站）
    const promptInput = screen.getByLabelText(/提示词（必填）/)
    fireEvent.change(promptInput, {
      target: { value: '画'.repeat(11_000) }, // 33,000 bytes > 32,768 bytes
    })
    expect(
      screen.getByText(/提示词 UTF-8 长度超过 32 KiB/),
    ).toBeInTheDocument()
    await user.click(screen.getByRole('checkbox'))
    expect(screen.getByTestId('diagnostic-submit-button')).toBeDisabled()
    expect(spies.runDiagnosticImage).not.toHaveBeenCalled()

    // 2. 合法提示词提交 -> 安全内联 PNG 正常展示
    fireEvent.change(promptInput, { target: { value: 'valid concise prompt' } })
    await user.click(screen.getByRole('checkbox'))
    await user.click(screen.getByTestId('diagnostic-submit-button'))

    const previewImg = await screen.findByAltText('单图诊断内联产物 #1')
    expect(previewImg).toHaveAttribute(
      'src',
      expect.stringContaining('data:image/png;base64,iVBORw0KGgo'),
    )

    // 3. 待核验弹窗支持 Esc 关闭，且提交遇到 outcomeUnknown 时诚实提示并只读重读，绝不自动重放
    await user.click(screen.getByRole('button', { name: '展开待核验工作区' }))
    await waitFor(() => {
      expect(
        screen.getByTestId('pending-row-task-outcome-unknown'),
      ).toBeInTheDocument()
    })

    const confirmFailBtn = screen.getByRole('button', {
      name: '确认失败 task-outcome-unknown',
    })
    await user.click(confirmFailBtn)
    expect(screen.getByRole('dialog')).toBeInTheDocument()

    // 按 Esc 关闭弹窗
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    // 再次打开并提交 -> 遭遇 outcomeUnknown 诚实告警 + 只读重读 + 零自动重放
    await user.click(confirmFailBtn)
    await user.click(
      within(screen.getByRole('dialog')).getByRole('button', {
        name: '确认闭合为失败',
      }),
    )

    await waitFor(() => {
      expect(
        screen.getByText(/裁决结果未知（已停止重放并重读列表）/),
      ).toBeInTheDocument()
    })
    expect(spies.resolvePendingVerification).toHaveBeenCalledTimes(1)
    await waitFor(() => {
      expect(
        screen.queryByTestId('pending-row-task-outcome-unknown'),
      ).not.toBeInTheDocument()
    })
  })

  it('窄屏/矮视口（390×844 与 667×320）待核验切换卡片流且零可见原生 <select>', async () => {
    const user = userEvent.setup()
    const originalMatchMedia = window.matchMedia
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: query.includes('max-width: 640px') || query.includes('max-height: 400px'),
      media: query,
      onchange: null,
      addListener: vi.fn(),
      removeListener: vi.fn(),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      dispatchEvent: vi.fn(() => true),
    }))

    try {
      const { container } = renderDebugCenter({
        listPendingVerifications: async () => ({
          items: [
            makePendingRow({
              taskId: 'task-mobile-card-1',
              resolutionToken: 'MOBILE_SECRET_TOKEN_1',
            }),
          ],
          total: 1,
          page: 1,
          pageSize: 50,
          asOf: '2026-12-30T08:50:00Z',
        }),
      })

      await user.click(screen.getByRole('button', { name: '展开待核验工作区' }))
      const card = await screen.findByTestId('pending-row-task-mobile-card-1')
      expect(card.tagName).toBe('ARTICLE')
      expect(document.body.innerHTML).not.toContain('MOBILE_SECRET_TOKEN_1')

      const visibleNativeSelects = Array.from(
        container.querySelectorAll('select'),
      ).filter((el) => el.getAttribute('aria-hidden') !== 'true')
      expect(visibleNativeSelects.length).toBe(0)
    } finally {
      window.matchMedia = originalMatchMedia
    }
  })

  it('【R1-W1】精确 taskId 查询返回多条记录（非唯一目标）立即拒显并清空条件令牌', async () => {
    const user = userEvent.setup()

    renderDebugCenter({
      listPendingVerifications: async (query) => {
        if (query?.taskId === 'task-dup-1') {
          return {
            items: [
              makePendingRow({
                taskId: 'task-dup-1',
                source: 'image_task',
                resolutionToken: 'DUP_SECRET_TOKEN_A',
              }),
              makePendingRow({
                taskId: 'task-dup-1',
                source: 'dedup_fact',
                resolutionToken: 'DUP_SECRET_TOKEN_B',
              }),
            ],
            total: 2,
            page: 1,
            pageSize: 50,
            asOf: '2026-12-30T08:55:00Z',
          }
        }
        return {
          items: [],
          total: 0,
          page: 1,
          pageSize: 50,
          asOf: '2026-12-30T08:55:00Z',
        }
      },
    })

    await user.click(screen.getByRole('button', { name: '展开待核验工作区' }))
    const workspace = screen.getByTestId('pending-verifications-workspace')
    const taskIdInput = within(workspace).getByLabelText('精确任务 ID 筛选')
    await user.type(taskIdInput, 'task-dup-1{Enter}')

    await waitFor(() => {
      expect(
        within(workspace).getByText(/返回了多条待核验记录（非唯一目标）/),
      ).toBeInTheDocument()
    })
    expect(
      within(workspace).queryByTestId('pending-row-task-dup-1'),
    ).not.toBeInTheDocument()
    expect(document.body.innerHTML).not.toContain('DUP_SECRET_TOKEN_A')
    expect(document.body.innerHTML).not.toContain('DUP_SECRET_TOKEN_B')
  })

  it('【R2-W2】DebugCenterPage ref.focusPendingTask 展开工作区、清空渠道回第 1 页并执行精确查询', async () => {
    const pageRef = React.createRef<DebugCenterPageHandle | null>()

    const { spies } = renderDebugCenter({
      pageRef,
      listPendingVerifications: async (query) => ({
        items:
          query?.taskId === 'task-route-focus-777'
            ? [
                makePendingRow({
                  taskId: 'task-route-focus-777',
                  resolutionToken: 'FOCUS_SECRET_777',
                }),
              ]
            : [],
        total: query?.taskId === 'task-route-focus-777' ? 1 : 0,
        page: query?.page ?? 1,
        pageSize: query?.pageSize ?? 50,
        asOf: '2026-12-30T09:00:00Z',
      }),
    })

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })
    // 初始折叠且未发待核验请求
    expect(spies.listPendingVerifications).not.toHaveBeenCalled()

    act(() => {
      pageRef.current?.focusPendingTask('task-route-focus-777')
    })

    await waitFor(() => {
      expect(spies.listPendingVerifications).toHaveBeenCalledWith(
        {
          channel: undefined,
          taskId: 'task-route-focus-777',
          page: 1,
          pageSize: 50,
        },
        expect.any(AbortSignal),
      )
    })
    const workspace = screen.getByTestId('pending-verifications-workspace')
    expect(
      within(workspace).getByLabelText('精确任务 ID 筛选'),
    ).toHaveValue('task-route-focus-777')
    expect(
      within(workspace).getByTestId('pending-row-task-route-focus-777'),
    ).toBeInTheDocument()
  })

  it('【R2-W5】裁决提交透传独立 AbortSignal：pagehide 清空查询与提示并中止解写锁，卸载/失活不发后续读不弹旧 Toast', async () => {
    const user = userEvent.setup()

    // 场景 A：pagehide 期间中止在途裁决、清空 taskIdDraft/appliedTaskId/handoffNotice/feedback/resolveTarget 并解除写锁
    const resolveDeferredA = createDeferred<ResolvePendingVerificationResult>()
    let resolveSignalA: AbortSignal | undefined
    setOpsHandoff(
      { kind: 'pending_task', taskId: 'task-hide-1' },
      { sessionEpoch: 1 },
    )

    const harnessA = renderDebugCenter({
      listPendingVerifications: async () => ({
        items: [
          makePendingRow({
            taskId: 'task-hide-1',
            resolutionToken: 'HIDE_TOKEN_1',
          }),
        ],
        total: 1,
        page: 1,
        pageSize: 50,
        asOf: '2026-12-30T09:10:00Z',
      }),
      resolvePendingVerification: (_input, signal) => {
        resolveSignalA = signal
        return resolveDeferredA.promise
      },
    })

    const workspaceA = screen.getByTestId('pending-verifications-workspace')
    await waitFor(() => {
      expect(
        within(workspaceA).getByTestId('pending-row-task-hide-1'),
      ).toBeInTheDocument()
    })
    expect(within(workspaceA).getByLabelText('精确任务 ID 筛选')).toHaveValue(
      'task-hide-1',
    )
    expect(
      within(workspaceA).getByText(/已从图片任务定位到待核验记录：task-hide-1/),
    ).toBeInTheDocument()

    await user.click(
      within(workspaceA).getByRole('button', { name: '确认失败 task-hide-1' }),
    )
    await user.click(
      within(screen.getByRole('dialog')).getByRole('button', {
        name: '确认闭合为失败',
      }),
    )
    await waitFor(() => {
      expect(resolveSignalA).toBeDefined()
    })
    expect(resolveSignalA?.aborted).toBe(false)

    const listCallsBeforeHide =
      harnessA.spies.listPendingVerifications.mock.calls.length

    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })

    expect(resolveSignalA?.aborted).toBe(true)
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(
        within(workspaceA).queryByTestId('pending-row-task-hide-1'),
      ).not.toBeInTheDocument()
    })

    // 即使旧 promise 随后 resolve，也绝不发后续 list 请求或弹成功 toast
    await act(async () => {
      resolveDeferredA.resolve({
        item: {
          taskId: 'task-hide-1',
          source: 'image_task',
          callerKind: 'admin_diagnostic',
          callerLabel: '管理员单图诊断',
          operation: 'generate',
          channelId: 'chatgpt',
          lineId: 'codex',
          model: 'gpt-image-2.6',
          accountAlias: 'ops***@example.com',
          requestedCount: 1,
          outboundCount: 1,
          succeededCount: 0,
          status: 'failed',
          usageRecorded: false,
          errorHttpStatus: null,
          errorCode: '',
          errorType: '',
          errorMessage: '',
          createdAt: 1798521164,
          updatedAt: 1798521264,
          elapsedMs: 18500,
        },
      })
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(
      screen.queryByText('已提交「确认失败」裁决'),
    ).not.toBeInTheDocument()
    expect(harnessA.spies.listPendingVerifications).toHaveBeenCalledTimes(
      listCallsBeforeHide,
    )

    // 重新展开后验证 taskIdDraft / handoffNotice / feedback / 写锁均已清空
    await user.click(
      within(workspaceA).getByRole('button', { name: '展开待核验工作区' }),
    )
    const resetTaskInput =
      within(workspaceA).getByLabelText('精确任务 ID 筛选')
    expect(resetTaskInput).toHaveValue('')
    expect(
      within(workspaceA).queryByText(/已从图片任务定位到待核验记录/),
    ).not.toBeInTheDocument()
    await waitFor(() => {
      expect(resetTaskInput).toBeEnabled()
    })
    harnessA.unmount()

    // 场景 B：卸载期间中止在途裁决且绝不发后续读或弹旧 Toast
    const resolveDeferredB = createDeferred<ResolvePendingVerificationResult>()
    let resolveSignalB: AbortSignal | undefined
    const harnessB = renderDebugCenter({
      listPendingVerifications: async () => ({
        items: [
          makePendingRow({
            taskId: 'task-unmount-2',
            resolutionToken: 'UNMOUNT_TOKEN_2',
          }),
        ],
        total: 1,
        page: 1,
        pageSize: 50,
        asOf: '2026-12-30T09:15:00Z',
      }),
      resolvePendingVerification: (_input, signal) => {
        resolveSignalB = signal
        return resolveDeferredB.promise
      },
    })

    await user.click(screen.getByRole('button', { name: '展开待核验工作区' }))
    await waitFor(() => {
      expect(
        screen.getByTestId('pending-row-task-unmount-2'),
      ).toBeInTheDocument()
    })
    await user.click(
      screen.getByRole('button', { name: '允许重试 task-unmount-2' }),
    )
    await user.click(
      within(screen.getByRole('dialog')).getByRole('button', {
        name: '确认释放幂等限制',
      }),
    )
    await waitFor(() => {
      expect(resolveSignalB).toBeDefined()
    })

    const listCallsBeforeUnmount =
      harnessB.spies.listPendingVerifications.mock.calls.length
    harnessB.unmount()
    expect(resolveSignalB?.aborted).toBe(true)

    await act(async () => {
      resolveDeferredB.resolve({
        item: {
          taskId: 'task-unmount-2',
          source: 'image_task',
          callerKind: 'admin_diagnostic',
          callerLabel: '管理员单图诊断',
          operation: 'generate',
          channelId: 'chatgpt',
          lineId: 'codex',
          model: 'gpt-image-2.6',
          accountAlias: 'ops***@example.com',
          requestedCount: 1,
          outboundCount: 1,
          succeededCount: 0,
          status: 'pending_verification',
          usageRecorded: false,
          errorHttpStatus: null,
          errorCode: '',
          errorType: '',
          errorMessage: '',
          createdAt: 1798521164,
          updatedAt: 1798521264,
          elapsedMs: 18500,
        },
      })
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(harnessB.spies.listPendingVerifications).toHaveBeenCalledTimes(
      listCallsBeforeUnmount,
    )
    expect(
      screen.queryByText(/已释放原幂等防重限制/),
    ).not.toBeInTheDocument()
    expect(listCallsBeforeHide).toBeGreaterThanOrEqual(1)
  })

  it('【R2-W10/R2-N5】目录头仅保留单一手动刷新按钮且首次自动加载不旋转；原图下载卸载中止并跳过 toast', async () => {
    const user = userEvent.setup()
    const initialCatalogDeferred = createDeferred<ModelCatalogSnapshot>()
    const manualCatalogDeferred = createDeferred<ModelCatalogSnapshot>()
    const downloadDeferred = createDeferred<PrivateMediaBlobResult>()
    let downloadSignal: AbortSignal | undefined
    let catalogCallCount = 0

    const view = renderDebugCenter({
      modelCatalog: () => {
        catalogCallCount += 1
        if (catalogCallCount === 1) return initialCatalogDeferred.promise
        return manualCatalogDeferred.promise
      },
      fetchPrivateMediaBlob: (rawUrl, opts) => {
        if (opts?.signal && rawUrl.includes('diag-001.png') && opts.kind === 'original') {
          // 首次来自 PrivateMediaImage 预览，第二次来自点击「下载原图」
          if (view.spies.fetchPrivateMediaBlob.mock.calls.length >= 2) {
            downloadSignal = opts.signal
            return downloadDeferred.promise
          }
        }
        return Promise.resolve({
          blob: new Blob([new Uint8Array([1, 2, 3])], { type: 'image/png' }),
          objectUrl: 'blob:mock-preview-url',
          contentType: 'image/png',
          size: 3,
          revoke: vi.fn(),
        })
      },
    })

    // 1. 目录头仅存在单一刷新按钮，且首次自动加载期间绝不旋转
    const catalogSection = screen.getByRole('region', {
      name: '四线路实时能力带',
    })
    const refreshButtons = within(catalogSection).getAllByRole('button', {
      name: /刷新/,
    })
    expect(refreshButtons).toHaveLength(1)
    const refreshBtn = refreshButtons[0]!
    expect(refreshBtn).toHaveAttribute('data-state', 'idle')
    expect(refreshBtn).not.toHaveAttribute('aria-busy')
    expect(refreshBtn.querySelector('svg')?.getAttribute('class') ?? '').not.toContain(
      'animate-',
    )

    await act(async () => {
      initialCatalogDeferred.resolve(DEFAULT_MODEL_CATALOG)
      await Promise.resolve()
      await Promise.resolve()
    })
    await waitFor(() => {
      expect(refreshBtn).toBeEnabled()
    })

    // 2. 手动点击刷新目录 -> 仅此时 aria-busy="true" 且图标旋转，完成后复原
    await user.click(refreshBtn)
    await waitFor(() => {
      expect(refreshBtn).toHaveAttribute('aria-busy', 'true')
      expect(refreshBtn).toHaveAttribute('data-state', 'busy')
    })
    expect(refreshBtn.querySelector('svg')?.getAttribute('class') ?? '').toContain(
      'animate-',
    )
    await act(async () => {
      manualCatalogDeferred.resolve(DEFAULT_MODEL_CATALOG)
      await Promise.resolve()
      await Promise.resolve()
    })
    await waitFor(() => {
      expect(refreshBtn).toHaveAttribute('data-state', 'idle')
      expect(refreshBtn).not.toHaveAttribute('aria-busy')
    })

    // 3. 诊断成功后点击「下载原图」并在下载在途时卸载 -> signal.aborted 且跳过 toast
    await user.type(screen.getByLabelText(/提示词（必填）/), 'download abort test')
    await user.click(screen.getByRole('checkbox'))
    await user.click(screen.getByTestId('diagnostic-submit-button'))

    const downloadBtn = await screen.findByRole('button', { name: '下载原图' })
    await user.click(downloadBtn)
    await waitFor(() => {
      expect(downloadSignal).toBeDefined()
    })
    expect(downloadSignal?.aborted).toBe(false)

    view.unmount()
    expect(downloadSignal?.aborted).toBe(true)

    await act(async () => {
      downloadDeferred.resolve({
        blob: new Blob([new Uint8Array([9, 9])], { type: 'image/png' }),
        objectUrl: 'blob:mock-download-url',
        contentType: 'image/png',
        size: 2,
        revoke: vi.fn(),
      })
      await Promise.resolve()
    })
    expect(screen.queryByText('已开始下载原图')).not.toBeInTheDocument()
  })

  it('DawmUI >= 8 门槛：图片模型 SearchableSelect 在 <8 项隐藏搜索框、>=8 项展示搜索框；待核验 FunnelX 按需一键清除筛选', async () => {
    const user = userEvent.setup()
    const eightVivifyModels = [
      'vivify-wan-2.7-image',
      'vivify-wan-2.7-pro',
      'vivify-seedream-4',
      'vivify-flux-kontext',
      'vivify-flux-pro',
      'vivify-imagen-4',
      'vivify-qwen-image',
      'vivify-kolors-2',
    ]

    const { spies } = renderDebugCenter({
      modelCatalog: async () => ({
        ...DEFAULT_MODEL_CATALOG,
        lines: DEFAULT_MODEL_CATALOG.lines.map((line) =>
          line.channelId === 'vivify'
            ? {
                ...line,
                status: 'ready',
                availableAccounts: 2,
                models: eightVivifyModels,
              }
            : line,
        ),
        imageModels: ['gpt-image-2.6', ...eightVivifyModels, 'igly-flash'],
        allModels: ['gpt-image-2.6', ...eightVivifyModels, 'igly-flash'],
      }),
      listPendingVerifications: async (query) => ({
        items: [],
        total: 0,
        page: query?.page ?? 1,
        pageSize: query?.pageSize ?? 50,
        asOf: '2026-12-30T09:30:45Z',
      }),
    })

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })

    // 1. ChatGPT 仅 1 个实时模型（< 8）：展开图片模型下拉不显示搜索框
    const modelTrigger = screen.getByRole('combobox', { name: '图片模型' })
    await user.click(modelTrigger)
    expect(screen.getByRole('listbox', { name: '图片模型' })).toBeInTheDocument()
    expect(screen.queryByPlaceholderText('搜索模型名…')).not.toBeInTheDocument()
    await user.keyboard('{Escape}')

    // 2. 切换至 Vivify（8 个实时模型，>= 8）：展开图片模型下拉展示固定顶部搜索框并可过滤选中
    await user.click(screen.getByTestId('catalog-line-vivify-vivify'))
    await user.click(modelTrigger)
    const searchInput = await screen.findByPlaceholderText('搜索模型名…')
    expect(searchInput).toBeInTheDocument()

    await user.type(searchInput, 'kolors')
    const matchedOpt = screen.getByRole('option', { name: 'vivify-kolors-2' })
    await user.click(matchedOpt)
    expect(modelTrigger).toHaveTextContent('vivify-kolors-2')

    // 3. 待核验工具栏：无筛选时不显示 FunnelX，有筛选时按需出现并一键清空全部筛选
    await user.click(screen.getByRole('button', { name: '展开待核验工作区' }))
    const workspace = screen.getByTestId('pending-verifications-workspace')
    await waitFor(() => {
      const pendingStats = within(workspace).getByTestId(
        'pending-verifications-stat-pill',
      )
      expect(pendingStats).toHaveTextContent(/待核验\s*0/)
      expect(pendingStats).toHaveTextContent('快照 17:30:45')
    })
    expect(
      within(workspace).queryByRole('button', { name: '清除全部筛选' }),
    ).not.toBeInTheDocument()

    // 仅选择渠道筛选 -> FunnelX 出现
    const channelTrigger = within(workspace).getByRole('combobox', {
      name: '待核验渠道筛选',
    })
    await user.click(channelTrigger)
    await user.click(screen.getByRole('option', { name: 'ChatGPT' }))
    await waitFor(() => {
      expect(
        within(workspace).getByRole('button', { name: '清除全部筛选' }),
      ).toBeInTheDocument()
    })

    // 点击 FunnelX -> 清空渠道筛选并自动隐藏 FunnelX
    await user.click(
      within(workspace).getByRole('button', { name: '清除全部筛选' }),
    )
    await waitFor(() => {
      expect(channelTrigger).toHaveTextContent('全部渠道')
      expect(
        within(workspace).queryByRole('button', { name: '清除全部筛选' }),
      ).not.toBeInTheDocument()
    })
  })
})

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
  clearAllConsoleHandoffsAndReturnState,
  clearConsoleHandoff,
  consumeConsoleHandoff,
  consumeConsoleReturnSnapshot,
  hasPendingReturnSnapshot,
  saveConsoleReturnSnapshot,
} from '@/lib/consoleHandoff'
import { clearOpsHandoff, setOpsHandoff } from '@/lib/opsHandoff'
import {
  readPendingVerificationsPageSizePreference,
  writePendingVerificationsPageSizePreference,
} from '@/lib/preferences'
import {
  DebugCenterPage,
  type DebugCenterPageHandle,
  type DebugCenterPageProps,
} from './DebugCenterPage'
import { DebugViewTabs, type DebugActiveTab } from './DebugViewTabs'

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

/** 构造含真实 PNG 签名与 IHDR 像素宽高的最小合法 PNG 文件（支持无 DOM 精确尺寸解析） */
function makePngFile(
  name: string,
  width: number,
  height: number,
  extraBytes = 0,
): File {
  const bytes = new Uint8Array(24 + Math.max(0, extraBytes))
  bytes.set([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a], 0)
  bytes.set([0x00, 0x00, 0x00, 0x0d], 8)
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

describe('DebugCenterPage（单图检测与待核验二段页签工作台）', () => {
  beforeEach(() => {
    window.localStorage.clear()
    clearOpsHandoff()
  })

  afterEach(() => {
    clearOpsHandoff()
    vi.restoreAllMocks()
  })

  it('【回归 1】待核验升格为二段 Tab，认证就绪后轻量预取并展示真实积压计数徽标，且 0 积压静默不阻断主表单', async () => {
    const user = userEvent.setup()
    const onPendingCountChange = vi.fn()
    const onTabChange = vi.fn()

    const { container, spies } = renderDebugCenter({
      pageProps: { onPendingCountChange, onTabChange },
      listPendingVerifications: async (query) => ({
        items: [
          makePendingRow({
            taskId: 'task-backlog-1',
            resolutionToken: 'PREFETCH_NEVER_LEAK_TOKEN',
          }),
        ],
        total: 4,
        page: query?.page ?? 1,
        pageSize: query?.pageSize ?? 20,
        asOf: '2026-12-30T08:00:00Z',
      }),
    })

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(1)
      expect(spies.getChannelCatalog).toHaveBeenCalledTimes(1)
      expect(spies.listPendingVerifications).toHaveBeenCalledWith(
        { page: 1, pageSize: 20 },
        expect.any(AbortSignal),
      )
    })

    // 二段页头切换控件展示真实积压数字 4，且不泄露预取响应中的 resolutionToken
    const tabs = screen.getByRole('group', { name: '单图检测视图切换' })
    const diagnoseTab = within(tabs).getByRole('button', { name: '单图检测' })
    const pendingTab = within(tabs).getByRole('button', { name: '待核验 4' })
    expect(diagnoseTab).toHaveAttribute('aria-pressed', 'true')
    expect(pendingTab).toHaveAttribute('aria-pressed', 'false')
    expect(onPendingCountChange).toHaveBeenCalledWith(4)
    expect(document.body.innerHTML).not.toContain('PREFETCH_NEVER_LEAK_TOKEN')

    // 无底部旧折叠条与「单张生成」灰药丸，嵌入 2×2 四线路速选清晰短名
    expect(
      screen.queryByTestId('pending-verifications-workspace'),
    ).not.toBeInTheDocument()
    expect(screen.queryByText('单张生成')).not.toBeInTheDocument()
    expect(screen.getByTestId('catalog-line-chatgpt-web')).toHaveTextContent(
      'ChatGPT Web',
    )
    expect(screen.getByTestId('catalog-line-chatgpt-codex')).toHaveTextContent(
      'ChatGPT Codex',
    )
    expect(screen.getByTestId('catalog-line-vivify-vivify')).toHaveTextContent(
      '暂不可用',
    )
    expect(screen.getByTestId('catalog-line-igly-igly')).toHaveTextContent(
      '未配置',
    )

    // 空态文案自适应（不写死「在左侧选择」）
    const resultPanel = screen.getByTestId('diagnostic-result-panel')
    expect(within(resultPanel).getByText('等待发起生成测试')).toBeInTheDocument()
    expect(resultPanel).not.toHaveTextContent('在左侧选择')

    // 参数 Popover 具备碰撞翻转与内部滚动，零可见原生 <select>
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

    // 通过紧凑 Info 图标 Tooltip 披露不承诺固定 Web / Codex 规则
    await user.hover(screen.getByRole('button', { name: '线路调度说明' }))
    const tooltip = await screen.findByRole('tooltip')
    expect(tooltip).toHaveTextContent(
      /实际执行线路以服务端调度结果为准，不承诺固定 Web \/ Codex/,
    )

    // 严格零可见原生 <select>
    const visibleNativeSelects = Array.from(
      container.querySelectorAll('select'),
    ).filter((el) => el.getAttribute('aria-hidden') !== 'true')
    expect(visibleNativeSelects.length).toBe(0)

    // 点击「待核验」Tab 切入清爽完整待核验工作区（无旧折叠按钮）
    await user.click(pendingTab)
    expect(onTabChange).toHaveBeenCalledWith('pending')
    expect(
      await screen.findByTestId('pending-verifications-workspace'),
    ).toBeInTheDocument()
    expect(
      screen.queryByRole('button', { name: '展开待核验工作区' }),
    ).not.toBeInTheDocument()
  })

  it('实时目录加载失败或模型热改名过期时绝不以静态模型兜底，仅保留唯一刷新目录图标钮并阻断提交', async () => {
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
    // 整个参数表单仅存在唯一 1 个刷新按钮
    const formSection = screen.getByRole('region', { name: '单图测试参数表单' })
    expect(
      within(formSection).getAllByRole('button', { name: /刷新/ }),
    ).toHaveLength(1)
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

    await user.type(
      screen.getByLabelText(/提示词/),
      'test prompt for stale model check',
    )
    await user.click(screen.getByRole('checkbox'))
    expect(screen.getByTestId('diagnostic-submit-button')).toBeEnabled()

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

  it('【回归 3】修改提示词或尺寸/画质/格式不重置耗额确认；切换渠道/模型/模式或提交后重置；提示词字节计数默认隐藏达 75% 才显露', async () => {
    const user = userEvent.setup()
    const deferredSubmit = createDeferred<DiagnosticImageResult>()

    const { spies } = renderDebugCenter({
      modelCatalog: async () => ({
        ...DEFAULT_MODEL_CATALOG,
        lines: DEFAULT_MODEL_CATALOG.lines.map((line) =>
          line.channelId === 'chatgpt'
            ? { ...line, models: ['gpt-image-2.6', 'gpt-image-2.7'] }
            : line,
        ),
        imageModels: [
          'gpt-image-2.6',
          'gpt-image-2.7',
          'vivify-wan-2.7-image',
          'igly-flash',
        ],
        allModels: [
          'gpt-image-2.6',
          'gpt-image-2.7',
          'vivify-wan-2.7-image',
          'igly-flash',
        ],
      }),
      runDiagnosticImage: () => deferredSubmit.promise,
    })

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })

    // 默认隐藏提示词字节计数，绝不展示冰冷 0 / 32,768
    expect(screen.queryByTestId('prompt-byte-counter')).not.toBeInTheDocument()

    // 达到 75%（24,576 字节）时柔和显露计数
    const promptInput = screen.getByLabelText(/提示词/)
    fireEvent.change(promptInput, { target: { value: 'a'.repeat(25_000) } })
    expect(screen.getByTestId('prompt-byte-counter')).toHaveTextContent(
      '25,000 / 32,768 字节',
    )

    // 缩回正常长度重新隐藏
    fireEvent.change(promptInput, { target: { value: 'minimalist poster' } })
    expect(screen.queryByTestId('prompt-byte-counter')).not.toBeInTheDocument()

    // 勾选耗额确认后，修改提示词与修改尺寸/画质/格式均不重置勾选
    const confirmCheckbox = screen.getByRole('checkbox')
    const submitBtn = screen.getByTestId('diagnostic-submit-button')
    await user.click(confirmCheckbox)
    expect(confirmCheckbox).toHaveAttribute('data-state', 'checked')
    expect(submitBtn).toBeEnabled()

    await user.type(promptInput, ' warm paper')
    expect(confirmCheckbox).toHaveAttribute('data-state', 'checked')

    await user.click(screen.getByTestId('diagnostic-params-trigger'))
    await user.click(screen.getByRole('combobox', { name: '尺寸' }))
    await user.click(screen.getByRole('option', { name: '1024×1024 方图' }))
    await user.keyboard('{Escape}')
    expect(confirmCheckbox).toHaveAttribute('data-state', 'checked')

    // 切换模型 -> 立即重置耗额确认
    await user.click(screen.getByRole('combobox', { name: '图片模型' }))
    await user.click(screen.getByRole('option', { name: 'gpt-image-2.7' }))
    expect(confirmCheckbox).toHaveAttribute('data-state', 'unchecked')

    // 切换操作模式 -> 立即重置耗额确认
    await user.click(confirmCheckbox)
    expect(confirmCheckbox).toHaveAttribute('data-state', 'checked')
    await user.click(screen.getByRole('button', { name: /参考图编辑/ }))
    expect(confirmCheckbox).toHaveAttribute('data-state', 'unchecked')
    expect(screen.getByLabelText('参考图与蒙版编辑文件区')).toBeInTheDocument()

    // 切换至不支持编辑的 Vivify -> 自动回退文生图且「参考图编辑」真实 disabled
    await user.click(screen.getByTestId('catalog-line-vivify-vivify'))
    expect(
      screen.queryByLabelText('参考图与蒙版编辑文件区'),
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: /参考图编辑/ }),
    ).toBeDisabled()

    // 切回 ChatGPT，重新勾选并连点提交 -> 单飞仅 1 次，且提交期间操作模式真实 disabled
    await user.click(screen.getByTestId('catalog-line-chatgpt-web'))
    await user.click(confirmCheckbox)
    fireEvent.click(submitBtn)
    fireEvent.click(submitBtn)

    expect(spies.runDiagnosticImage).toHaveBeenCalledTimes(1)
    expect(confirmCheckbox).toHaveAttribute('data-state', 'unchecked')
    expect(screen.getByRole('button', { name: /文生图/ })).toBeDisabled()

    const submittedPayload = spies.runDiagnosticImage.mock.calls[0]?.[0]
    expect(submittedPayload).toMatchObject({
      channelId: 'chatgpt',
      model: 'gpt-image-2.6',
      operation: 'generate',
      prompt: 'minimalist poster warm paper',
      n: 1,
      confirmQuotaConsumption: true,
      size: '1024x1024',
      responseFormat: 'b64_json',
    })
    expect(submittedPayload?.images).toBeUndefined()
    expect(submittedPayload?.mask).toBeUndefined()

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
      screen.getByLabelText(/提示词/),
      'blend two references with mask',
    )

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

    const imgA = makePngFile('first-512.png', 512, 512)
    const imgB = makePngFile('second-1024.png', 1024, 1024)
    const maskMatchA = makePngFile('mask-512.png', 512, 512)

    fireEvent.change(imagesInput, { target: { files: [imgA, imgB] } })
    const maskInput = screen.getByTestId(
      'diagnostic-mask-input',
    ) as HTMLInputElement
    fireEvent.change(maskInput, { target: { files: [maskMatchA] } })

    await waitFor(() => {
      expect(screen.getByText('与首图尺寸一致')).toBeInTheDocument()
    })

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

    await user.type(screen.getByLabelText(/提示词/), 'check safe inline')
    await user.click(screen.getByRole('checkbox'))
    await user.click(screen.getByTestId('diagnostic-submit-button'))

    await waitFor(() => {
      expect(
        screen.getByText(/返回图片载荷未通过安全校验/),
      ).toBeInTheDocument()
    })
    expect(
      screen.queryByAltText(/单图诊断内联产物/),
    ).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: '查看任务详情' }))
    expect(onOpenTaskDetail).toHaveBeenCalledWith('diag-task-svg-guard')

    const galleryButtons = screen.getAllByRole('button', {
      name: '在图库中定位',
    })
    await user.click(galleryButtons[0]!)
    expect(onOpenTaskInGallery).toHaveBeenCalledWith('diag-task-svg-guard', 0)
  })

  it('诊断返回 verification_pending 或本地超时：启用防重提软锁、不猜测任务号、点击「前往待核验核对」切换至待核验 Tab', async () => {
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

    await user.type(screen.getByLabelText(/提示词/), 'test pending error')
    await user.click(
      screen.getByLabelText(/我已确认本次测试消耗真实上游额度/),
    )
    await user.click(screen.getByTestId('diagnostic-submit-button'))

    const guidance = await screen.findByTestId('diagnostic-no-task-id-guidance')
    expect(guidance).toHaveTextContent('错误响应不含权威任务号')
    expect(guidance).toHaveTextContent('verification_pending')
    expect(guidance).toHaveTextContent('pending_verification')
    expect(screen.getByTestId('diagnostic-failure-box')).toHaveTextContent(
      '12.35 s (12345 ms)',
    )

    // 结果未知后启用防重提软锁：仅勾耗额确认仍禁用提交，勾选已核查后才解锁
    expect(screen.getByTestId('unknown-outcome-soft-lock')).toBeInTheDocument()
    await user.click(
      screen.getByLabelText(/我已确认本次测试消耗真实上游额度/),
    )
    expect(screen.getByTestId('diagnostic-submit-button')).toBeDisabled()

    // 勾选已核查软锁后解锁，再次提交触发 timeout 校验
    failMode = 'timeout'
    await user.click(screen.getByTestId('unknown-outcome-ack-checkbox'))
    expect(screen.getByTestId('diagnostic-submit-button')).toBeEnabled()
    await user.click(screen.getByTestId('diagnostic-submit-button'))

    await waitFor(() => {
      expect(
        screen.getByTestId('diagnostic-no-task-id-guidance'),
      ).toHaveTextContent(/无法断言服务端是否已挂起为.*或是否尚未受理/)
    })
    expect(spies.runDiagnosticImage).toHaveBeenCalledTimes(2)

    // 点击「前往图片任务列表核对」触发回调
    await user.click(
      within(screen.getByTestId('diagnostic-no-task-id-guidance')).getByRole(
        'button',
        { name: '前往图片任务列表核对' },
      ),
    )
    expect(onNavigateToImageTasks).toHaveBeenCalledTimes(1)

    // 点击「前往待核验核对」直接切换至待核验 Tab
    await user.click(
      within(screen.getByTestId('diagnostic-no-task-id-guidance')).getByRole(
        'button',
        { name: '前往待核验核对' },
      ),
    )
    expect(
      await screen.findByTestId('pending-verifications-workspace'),
    ).toBeInTheDocument()
  })

  it('【回归 2】opsHandoff 与 focusPendingTask 自动切换至待核验 Tab 并聚焦高亮对应任务，永不泄露 resolutionToken', async () => {
    const user = userEvent.setup()
    const onOpenTaskDetail = vi.fn()
    const onTabChange = vi.fn()
    writePendingVerificationsPageSizePreference(50)

    const imageTaskRow = makePendingRow({
      taskId: 'task-img-888',
      source: 'image_task',
      recoveryState: '',
      resolutionToken: 'ULTRA_SECRET_TOKEN_IMG_888',
    })
    const orphanDedupRow = makePendingRow({
      taskId: 'task-dedup-999',
      source: 'dedup_fact',
      resolutionToken: 'ULTRA_SECRET_TOKEN_DEDUP_999',
    })

    // 场景 A：opsHandoff 挂载自动切入 pending Tab 并聚焦高亮 task-img-888
    setOpsHandoff(
      { kind: 'pending_task', taskId: 'task-img-888' },
      { sessionEpoch: 1 },
    )

    const { spies, unmount } = renderDebugCenter({
      pageProps: { onOpenTaskDetail, onTabChange },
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

    await waitFor(() => {
      expect(onTabChange).toHaveBeenCalledWith('pending')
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

    const workspace = await screen.findByTestId(
      'pending-verifications-workspace',
    )
    const focusedRow = within(workspace).getByTestId('pending-row-task-img-888')
    expect(focusedRow).toHaveAttribute('data-focused', 'true')
    // recoveryState 为空时不出现孤立中点 `pending_verification ·`
    expect(focusedRow).not.toHaveTextContent('pending_verification ·')
    expect(focusedRow).not.toHaveTextContent('待核验 ·')

    const pendingStats = within(workspace).getByTestId(
      'pending-verifications-stat-pill',
    )
    expect(pendingStats).toHaveTextContent(/待核验\s*1/)
    expect(pendingStats).toHaveTextContent('快照 16:10:00')

    // 清除精确 task_id 查看全部（含防重记录）
    await user.click(
      within(workspace).getByRole('button', { name: '清除精确任务 ID' }),
    )
    await waitFor(() => {
      expect(
        within(workspace).getByTestId('pending-row-task-dedup-999'),
      ).toBeInTheDocument()
    })

    const imgRowEl = within(workspace).getByTestId('pending-row-task-img-888')
    expect(
      within(imgRowEl).getByRole('button', { name: '确认失败 task-img-888' }),
    ).toHaveAttribute('data-variant', 'danger-ghost')
    await user.click(
      within(imgRowEl).getByRole('button', {
        name: '查看任务详情 task-img-888',
      }),
    )
    expect(onOpenTaskDetail).toHaveBeenCalledWith('task-img-888')

    const dedupRowEl = within(workspace).getByTestId(
      'pending-row-task-dedup-999',
    )
    expect(dedupRowEl).toHaveTextContent('防重记录')
    expect(dedupRowEl).toHaveTextContent('无关联任务详情')
    expect(
      within(dedupRowEl).getByRole('button', { name: '无可见任务详情' }),
    ).toBeDisabled()

    // 严禁在 DOM 中出现 resolutionToken，严禁出现确认成功或上传补图
    expect(document.body.innerHTML).not.toContain('ULTRA_SECRET_TOKEN_IMG_888')
    expect(document.body.innerHTML).not.toContain(
      'ULTRA_SECRET_TOKEN_DEDUP_999',
    )
    expect(
      screen.queryByRole('button', { name: /确认成功|上传补图/ }),
    ).not.toBeInTheDocument()

    // 非法 taskId 草稿回车阻断零请求
    const callsBeforeInvalid = spies.listPendingVerifications.mock.calls.length
    const taskIdInput = within(workspace).getByLabelText('精确任务 ID 筛选')
    await user.clear(taskIdInput)
    await user.type(taskIdInput, '../etc/passwd{Enter}')
    expect(within(workspace).getByRole('alert')).toHaveTextContent(/\.\./)
    expect(spies.listPendingVerifications).toHaveBeenCalledTimes(
      callsBeforeInvalid,
    )
    unmount()

    // 场景 B：在 diagnose Tab 下调用 ref.focusPendingTask 自动切至 pending Tab 并聚焦高亮
    const pageRef = React.createRef<DebugCenterPageHandle | null>()
    const onTabChangeB = vi.fn()
    const harnessB = renderDebugCenter({
      pageRef,
      pageProps: { onTabChange: onTabChangeB },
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
      expect(harnessB.spies.getModelCatalog).toHaveBeenCalledTimes(1)
    })

    act(() => {
      pageRef.current?.focusPendingTask('task-route-focus-777')
    })

    await waitFor(() => {
      expect(onTabChangeB).toHaveBeenCalledWith('pending')
      expect(harnessB.spies.listPendingVerifications).toHaveBeenCalledWith(
        {
          channel: undefined,
          taskId: 'task-route-focus-777',
          page: 1,
          pageSize: 50,
        },
        expect.any(AbortSignal),
      )
    })
    const workspaceB = await screen.findByTestId(
      'pending-verifications-workspace',
    )
    expect(
      within(workspaceB).getByLabelText('精确任务 ID 筛选'),
    ).toHaveValue('task-route-focus-777')
    expect(
      within(workspaceB).getByTestId('pending-row-task-route-focus-777'),
    ).toHaveAttribute('data-focused', 'true')
  })

  it('【回归 4】裁决提交报错时保持确认弹窗打开且保留手写理由不闪空表；重读遇 503 绝不误显绿色空态', async () => {
    const user = userEvent.setup()
    let failResolveOnce = true
    let failListRead = false
    let pendingList: PendingVerificationListItem[] = [
      makePendingRow({
        taskId: 'task-retry-modal-1',
        resolutionToken: 'TOKEN_RETRY_MODAL_1',
      }),
      makePendingRow({
        taskId: 'task-conflict-2',
        resolutionToken: 'TOKEN_CONFLICT_2_SECRET',
      }),
    ]

    const { spies } = renderDebugCenter({
      listPendingVerifications: async (query) => {
        if (failListRead) {
          throw new ConsoleServiceError({
            kind: 'unavailable',
            status: 503,
            code: 'service_unavailable',
            message: '数据库暂时不可用',
          })
        }
        return {
          items: pendingList,
          total: pendingList.length,
          page: query?.page ?? 1,
          pageSize: query?.pageSize ?? 50,
          asOf: '2026-12-30T08:20:00Z',
        }
      },
      resolvePendingVerification: async (input) => {
        if (input.taskId === 'task-retry-modal-1' && failResolveOnce) {
          failResolveOnce = false
          throw new ConsoleServiceError({
            kind: 'server_error',
            status: 503,
            code: 'upstream_busy',
            message: '后端数据库繁忙，请稍后重试',
            outcomeUnknown: false,
          })
        }
        if (input.taskId === 'task-conflict-2') {
          pendingList = pendingList.filter(
            (row) => row.taskId !== 'task-conflict-2',
          )
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'stale_resolution_token',
            message: '核验凭证已过期，请刷新核对',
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

    // 切入待核验 Tab
    await user.click(
      await screen.findByRole('button', { name: /^待核验/ }),
    )
    await waitFor(() => {
      expect(
        screen.getByTestId('pending-row-task-retry-modal-1'),
      ).toBeInTheDocument()
    })

    // 1. 裁决提交遇 503：弹窗绝不关闭、手写理由保留、原表不闪空、原位报错支持重试
    await user.click(
      screen.getByRole('button', { name: '允许重试 task-retry-modal-1' }),
    )
    const dialog = screen.getByRole('dialog')
    expect(dialog.innerHTML).not.toContain('TOKEN_RETRY_MODAL_1')

    const reasonBox = within(dialog).getByLabelText(/核验说明/)
    await user.type(reasonBox, '已核实上游未出图，需要保留此说明')
    await user.click(
      within(dialog).getByRole('button', { name: '确认释放幂等限制' }),
    )

    // 报错后弹窗仍然打开、手写理由完整保留、背景列表行未被闪空
    const modalError = await within(dialog).findByTestId(
      'pending-resolve-modal-error',
    )
    expect(modalError).toHaveTextContent('后端数据库繁忙，请稍后重试')
    expect(within(dialog).getByLabelText(/核验说明/)).toHaveValue(
      '已核实上游未出图，需要保留此说明',
    )
    expect(
      screen.getByTestId('pending-row-task-retry-modal-1'),
    ).toBeInTheDocument()

    // 直接点击原位「重试提交」成功并关闭弹窗
    await user.click(within(dialog).getByRole('button', { name: '重试提交' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })
    await waitFor(() => {
      expect(
        screen.queryByTestId('pending-row-task-retry-modal-1'),
      ).not.toBeInTheDocument()
    })
    expect(spies.resolvePendingVerification).toHaveBeenLastCalledWith(
      {
        taskId: 'task-retry-modal-1',
        action: 'allow_retry',
        resolutionToken: 'TOKEN_RETRY_MODAL_1',
        reason: '已核实上游未出图，需要保留此说明',
      },
      expect.any(AbortSignal),
    )

    // 2. 命中 409 冲突：保留确认弹窗与手写理由供核对，立即作废旧凭证禁用提交钮且后台重读不重放
    await user.click(
      screen.getByRole('button', { name: '确认失败 task-conflict-2' }),
    )
    const conflictDialog = screen.getByRole('dialog')
    await user.type(
      within(conflictDialog).getByLabelText(/核验说明/),
      '冲突也要保留这段手写理由',
    )
    await user.click(
      within(conflictDialog).getByRole('button', { name: '确认闭合为失败' }),
    )

    await waitFor(() => {
      expect(
        within(conflictDialog).getByTestId('pending-resolve-modal-error'),
      ).toHaveTextContent(/核验条件冲突或凭证已过期（409）/)
    })
    expect(within(conflictDialog).getByLabelText(/核验说明/)).toHaveValue(
      '冲突也要保留这段手写理由',
    )
    expect(
      within(conflictDialog).getByRole('button', { name: '确认闭合为失败' }),
    ).toBeDisabled()
    expect(spies.resolvePendingVerification).toHaveBeenCalledTimes(3)

    // 关闭弹窗，后台已刷新完毕（task-conflict-2 已消失）
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    // 3. 重读列表遇 503 报错：绝不误显绿色「当前没有待核验记录」空态
    failListRead = true
    const workspace = screen.getByTestId('pending-verifications-workspace')
    await user.click(
      within(workspace).getByRole('button', { name: '刷新待核验列表' }),
    )
    await waitFor(() => {
      expect(
        within(workspace).getByTestId('pending-verifications-error-state'),
      ).toHaveTextContent('暂时无法加载待核验列表')
    })
    expect(
      within(workspace).queryByTestId('pending-verifications-empty'),
    ).not.toBeInTheDocument()
    expect(
      within(workspace).queryByText('当前没有待核验记录'),
    ).not.toBeInTheDocument()
  })

  it('【回归 5】pageshow(persisted=true) BFCache 恢复清理挂起态并重新加载目录，不再死锁刷新按钮', async () => {
    const initialDeferred = createDeferred<ModelCatalogSnapshot>()
    let catalogCall = 0

    const { spies } = renderDebugCenter({
      modelCatalog: () => {
        catalogCall += 1
        if (catalogCall === 1) return initialDeferred.promise
        return Promise.resolve(DEFAULT_MODEL_CATALOG)
      },
      listPendingVerifications: async (query) => ({
        items: [],
        total: catalogCall >= 2 ? 2 : 0,
        page: query?.page ?? 1,
        pageSize: query?.pageSize ?? 20,
        asOf: '2026-12-30T08:00:00Z',
      }),
    })

    const refreshBtn = screen.getByRole('button', { name: '刷新目录' })
    // 首次加载未完成前处于初始加载禁用态
    expect(refreshBtn).toBeDisabled()

    // 模拟在首次目录未返回前切走页面触发 pagehide（旧实现会导致 catalogLoading 永久死锁）
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })

    // 模拟浏览器前进/后退从 BFCache 恢复触发 pageshow(persisted=true)
    act(() => {
      window.dispatchEvent(createPageShowEvent(true))
    })

    await waitFor(() => {
      expect(spies.getModelCatalog).toHaveBeenCalledTimes(2)
      expect(refreshBtn).toBeEnabled()
    })
    expect(screen.getByTestId('catalog-line-chatgpt-web')).toBeInTheDocument()
    // 待核验计数也同步恢复刷新
    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: '待核验 2' }),
      ).toBeInTheDocument()
    })
  })

  it('【回归 6】待核验分页器支持 50 / 200 / 500 档位切换并持久化独立偏好（兼容旧 20/100）', async () => {
    const user = userEvent.setup()

    const { spies, unmount } = renderDebugCenter({
      listPendingVerifications: async (query) => ({
        items: [makePendingRow({ taskId: 'task-page-1' })],
        total: 1,
        page: query?.page ?? 1,
        pageSize: query?.pageSize ?? 50,
        asOf: '2026-12-30T08:30:00Z',
      }),
    })

    await user.click(await screen.findByRole('button', { name: /^待核验/ }))
    const workspace = await screen.findByTestId(
      'pending-verifications-workspace',
    )
    await waitFor(() => {
      expect(
        within(workspace).getByTestId('pending-row-task-page-1'),
      ).toBeInTheDocument()
    })

    const pageSizeTrigger = within(workspace).getByRole('combobox', {
      name: '每页显示条数',
    })
    await user.click(pageSizeTrigger)
    expect(screen.getByRole('option', { name: '每页 50 条' })).toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: '每页 200 条' }),
    ).toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: '每页 500 条' }),
    ).toBeInTheDocument()

    await user.click(screen.getByRole('option', { name: '每页 200 条' }))
    await waitFor(() => {
      expect(readPendingVerificationsPageSizePreference()).toBe(200)
      expect(spies.listPendingVerifications).toHaveBeenCalledWith(
        { channel: undefined, taskId: undefined, page: 1, pageSize: 200 },
        expect.any(AbortSignal),
      )
    })

    await user.click(pageSizeTrigger)
    await user.click(screen.getByRole('option', { name: '每页 500 条' }))
    await waitFor(() => {
      expect(readPendingVerificationsPageSizePreference()).toBe(500)
    })
    unmount()

    // 兼容历史旧偏好 20 条，能正常读取并平滑切回 50 / 200 / 500
    writePendingVerificationsPageSizePreference(20)
    const legacyHarness = renderDebugCenter({
      listPendingVerifications: async (query) => ({
        items: [makePendingRow({ taskId: 'task-legacy-20' })],
        total: 1,
        page: query?.page ?? 1,
        pageSize: query?.pageSize ?? 20,
        asOf: '2026-12-30T08:30:00Z',
      }),
    })
    await user.click(await screen.findByRole('button', { name: /^待核验/ }))
    await waitFor(() => {
      expect(legacyHarness.spies.listPendingVerifications).toHaveBeenCalledWith(
        { channel: undefined, taskId: undefined, page: 1, pageSize: 20 },
        expect.any(AbortSignal),
      )
    })
  })

  it('会话换代与 pagehide 立即清空内存结果与待核验凭证；未装配写接口时禁用提交且无演示横幅', async () => {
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

    await user.click(await screen.findByRole('button', { name: /^待核验/ }))
    await waitFor(() => {
      expect(
        screen.getByTestId('pending-row-task-ephemeral-1'),
      ).toBeInTheDocument()
    })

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

    // 切回单图检测 Tab 并验证会话换代重建清零输入
    await user.click(screen.getByRole('button', { name: '单图检测' }))
    await user.type(screen.getByLabelText(/提示词/), 'transient prompt')
    act(() => {
      authMock.updateSession({ sessionEpoch: 2 })
    })
    expect(screen.getByLabelText(/提示词/)).toHaveValue('')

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

  it('提示词超 32 KiB 阻断零出站；合法 PNG b64Json 安全预览；待核验遇 outcomeUnknown 停止重放并保留弹窗说明', async () => {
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
            b64Json:
              'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=',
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

    const promptInput = screen.getByLabelText(/提示词/)
    fireEvent.change(promptInput, { target: { value: '画'.repeat(11_000) } })
    expect(
      screen.getByText(/提示词 UTF-8 长度超过 32 KiB/),
    ).toBeInTheDocument()
    await user.click(screen.getByRole('checkbox'))
    expect(screen.getByTestId('diagnostic-submit-button')).toBeDisabled()
    expect(spies.runDiagnosticImage).not.toHaveBeenCalled()

    // 修改回合法提示词（保留已勾选的耗额确认）并提交
    fireEvent.change(promptInput, { target: { value: 'valid concise prompt' } })
    await user.click(screen.getByTestId('diagnostic-submit-button'))

    const previewImg = await screen.findByAltText('单图诊断内联产物 #1')
    expect(previewImg).toHaveAttribute(
      'src',
      expect.stringContaining('data:image/png;base64,iVBORw0KGgo'),
    )

    // 切到待核验 Tab，测试 Esc 关闭与 outcomeUnknown 停止重放
    await user.click(await screen.findByRole('button', { name: /^待核验/ }))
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

    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    })

    await user.click(confirmFailBtn)
    const dialog = screen.getByRole('dialog')
    await user.type(
      within(dialog).getByLabelText(/核验说明/),
      '网络中断前已写说明',
    )
    await user.click(
      within(dialog).getByRole('button', { name: '确认闭合为失败' }),
    )

    await waitFor(() => {
      expect(
        within(dialog).getByTestId('pending-resolve-modal-error'),
      ).toHaveTextContent(/裁决结果未知（已停止重放并重读列表）/)
    })
    expect(within(dialog).getByLabelText(/核验说明/)).toHaveValue(
      '网络中断前已写说明',
    )
    expect(
      within(dialog).getByRole('button', { name: '确认闭合为失败' }),
    ).toBeDisabled()
    expect(spies.resolvePendingVerification).toHaveBeenCalledTimes(1)
  })

  it('窄屏/矮视口待核验切换卡片流且零可见原生 <select>', async () => {
    const user = userEvent.setup()
    const originalMatchMedia = window.matchMedia
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches:
        query.includes('max-width: 640px') ||
        query.includes('max-height: 400px'),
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

      await user.click(await screen.findByRole('button', { name: /^待核验/ }))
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

  it('【R1-W1】精确 taskId 查询返回多条记录（非唯一目标）立即拒显并清空核验凭证', async () => {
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

    await user.click(await screen.findByRole('button', { name: /^待核验/ }))
    const workspace = await screen.findByTestId(
      'pending-verifications-workspace',
    )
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

  it('【R2-W5】裁决提交透传独立 AbortSignal：pagehide 清空查询与提示并中止解写锁，卸载/失活不发后续读不弹旧 Toast', async () => {
    const user = userEvent.setup()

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

    const workspaceA = await screen.findByTestId(
      'pending-verifications-workspace',
    )
    await waitFor(() => {
      expect(
        within(workspaceA).getByTestId('pending-row-task-hide-1'),
      ).toBeInTheDocument()
    })
    expect(within(workspaceA).getByLabelText('精确任务 ID 筛选')).toHaveValue(
      'task-hide-1',
    )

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
    expect(within(workspaceA).getByLabelText('精确任务 ID 筛选')).toHaveValue(
      '',
    )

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
    harnessA.unmount()

    // 卸载期间中止在途裁决且绝不发后续读或弹旧 Toast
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

    await user.click(await screen.findByRole('button', { name: /^待核验/ }))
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
  })

  it('【R2-W10/R2-N5】参数栏仅保留单一手动刷新目录按钮且首次自动加载不旋转；原图下载卸载中止并跳过 toast', async () => {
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
        if (
          opts?.signal &&
          rawUrl.includes('diag-001.png') &&
          opts.kind === 'original'
        ) {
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

    const formSection = screen.getByRole('region', { name: '单图测试参数表单' })
    const refreshButtons = within(formSection).getAllByRole('button', {
      name: /刷新/,
    })
    expect(refreshButtons).toHaveLength(1)
    const refreshBtn = refreshButtons[0]!
    expect(refreshBtn).toHaveAttribute('data-state', 'idle')
    expect(refreshBtn).not.toHaveAttribute('aria-busy')
    expect(
      refreshBtn.querySelector('svg')?.getAttribute('class') ?? '',
    ).not.toContain('animate-')

    await act(async () => {
      initialCatalogDeferred.resolve(DEFAULT_MODEL_CATALOG)
      await Promise.resolve()
      await Promise.resolve()
    })
    await waitFor(() => {
      expect(refreshBtn).toBeEnabled()
    })

    await user.click(refreshBtn)
    await waitFor(() => {
      expect(refreshBtn).toHaveAttribute('aria-busy', 'true')
      expect(refreshBtn).toHaveAttribute('data-state', 'busy')
    })
    expect(
      refreshBtn.querySelector('svg')?.getAttribute('class') ?? '',
    ).toContain('animate-')
    await act(async () => {
      manualCatalogDeferred.resolve(DEFAULT_MODEL_CATALOG)
      await Promise.resolve()
      await Promise.resolve()
    })
    await waitFor(() => {
      expect(refreshBtn).toHaveAttribute('data-state', 'idle')
      expect(refreshBtn).not.toHaveAttribute('aria-busy')
    })

    await user.type(screen.getByLabelText(/提示词/), 'download abort test')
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

  it('DawmUI >= 8 门槛：图片模型 SearchableSelect 按阈值启停搜索框；待核验 FunnelX 按需一键清除筛选', async () => {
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

    const modelTrigger = screen.getByRole('combobox', { name: '图片模型' })
    await user.click(modelTrigger)
    expect(screen.getByRole('listbox', { name: '图片模型' })).toBeInTheDocument()
    expect(screen.queryByPlaceholderText('搜索模型名…')).not.toBeInTheDocument()
    await user.keyboard('{Escape}')

    await user.click(screen.getByTestId('catalog-line-vivify-vivify'))
    await user.click(modelTrigger)
    const searchInput = await screen.findByPlaceholderText('搜索模型名…')
    expect(searchInput).toBeInTheDocument()

    await user.type(searchInput, 'kolors')
    await user.click(screen.getByRole('option', { name: 'vivify-kolors-2' }))
    expect(modelTrigger).toHaveTextContent('vivify-kolors-2')

    await user.click(screen.getByRole('button', { name: '待核验' }))
    const workspace = await screen.findByTestId(
      'pending-verifications-workspace',
    )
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

  it('【回归 A-01】受控页头模式经 focusPendingTask 聚焦待核验后切到单图检测再切回待核验，清空旧 taskId 展示完整列表', async () => {
    const user = userEvent.setup()
    const authMock = createAuthMock()
    const pageRef = React.createRef<DebugCenterPageHandle | null>()

    const allRows: PendingVerificationListItem[] = [
      makePendingRow({
        taskId: 'task-controlled-focus-1',
        resolutionToken: 'CONTROLLED_SECRET_1',
      }),
      makePendingRow({
        taskId: 'task-controlled-other-2',
        resolutionToken: 'CONTROLLED_SECRET_2',
      }),
    ]

    const listPendingVerifications = vi.fn(
      async (
        query?: PendingVerificationsQuery,
      ): Promise<PendingVerificationsResponse> => {
        const filtered = allRows.filter((row) => {
          if (query?.taskId && row.taskId !== query.taskId) return false
          if (query?.channel && row.channelId !== query.channel) return false
          return true
        })
        return {
          items: filtered,
          total: filtered.length,
          page: query?.page ?? 1,
          pageSize: query?.pageSize ?? 50,
          asOf: '2026-12-30T10:00:00Z',
        }
      },
    )

    const dataSource: ConsoleDataSource = {
      mode: 'real',
      getAccountPoolSummary: vi.fn(),
      getChannelCatalog: vi.fn(async () => DEFAULT_CHANNEL_CATALOG),
      getOverviewCalls: vi.fn(),
      listAccounts: vi.fn(),
      getModelCatalog: vi.fn(async () => DEFAULT_MODEL_CATALOG),
      runDiagnosticImage: vi.fn(),
      listPendingVerifications,
      resolvePendingVerification: vi.fn(),
      fetchPrivateMediaBlob: vi.fn(),
    }

    function ControlledDebugRouteHarness() {
      const [activeTab, setActiveTab] =
        React.useState<DebugActiveTab>('diagnose')
      const [pendingCount, setPendingCount] = React.useState<number | null>(
        null,
      )
      return (
        <div>
          <header data-testid="mock-shell-header">
            <DebugViewTabs
              value={activeTab}
              pendingCount={pendingCount}
              onChange={setActiveTab}
            />
          </header>
          <DebugCenterPage
            ref={pageRef}
            activeTab={activeTab}
            onTabChange={setActiveTab}
            onPendingCountChange={setPendingCount}
            hideInlineTabs
          />
        </div>
      )
    }

    render(
      <ConsoleServicesProvider value={{ auth: authMock.auth, dataSource }}>
        <TooltipProvider delayDuration={0}>
          <Toaster />
          <ControlledDebugRouteHarness />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    const header = screen.getByTestId('mock-shell-header')
    await waitFor(() => {
      expect(
        within(header).getByRole('button', { name: '待核验 2' }),
      ).toBeInTheDocument()
    })

    // 1. 从外部聚焦某待核验 taskId 进入「待核验」
    act(() => {
      pageRef.current?.focusPendingTask('task-controlled-focus-1')
    })

    const focusedWorkspace = await screen.findByTestId(
      'pending-verifications-workspace',
    )
    await waitFor(() => {
      expect(
        within(focusedWorkspace).getByTestId(
          'pending-row-task-controlled-focus-1',
        ),
      ).toHaveAttribute('data-focused', 'true')
    })
    expect(
      within(focusedWorkspace).getByLabelText('精确任务 ID 筛选'),
    ).toHaveValue('task-controlled-focus-1')
    expect(
      within(focusedWorkspace).queryByTestId(
        'pending-row-task-controlled-other-2',
      ),
    ).not.toBeInTheDocument()

    // 2. 点击受控页头切换回「单图检测」
    await user.click(within(header).getByRole('button', { name: '单图检测' }))
    await waitFor(() => {
      expect(
        screen.queryByTestId('pending-verifications-workspace'),
      ).not.toBeInTheDocument()
      expect(
        screen.getByRole('region', { name: '单图测试参数表单' }),
      ).toBeInTheDocument()
    })

    // 3. 再次点击受控页头切回「待核验」：旧 taskId 必须已清空，展示完整全部列表
    listPendingVerifications.mockClear()
    await user.click(within(header).getByRole('button', { name: '待核验 2' }))

    const freshWorkspace = await screen.findByTestId(
      'pending-verifications-workspace',
    )
    await waitFor(() => {
      expect(listPendingVerifications).toHaveBeenCalledWith(
        {
          channel: undefined,
          taskId: undefined,
          page: 1,
          pageSize: 50,
        },
        expect.any(AbortSignal),
      )
      expect(
        within(freshWorkspace).getByTestId(
          'pending-row-task-controlled-focus-1',
        ),
      ).toBeInTheDocument()
      expect(
        within(freshWorkspace).getByTestId(
          'pending-row-task-controlled-other-2',
        ),
      ).toBeInTheDocument()
    })

    expect(
      within(freshWorkspace).getByLabelText('精确任务 ID 筛选'),
    ).toHaveValue('')
    expect(
      within(freshWorkspace).getByTestId('pending-row-task-controlled-focus-1'),
    ).not.toHaveAttribute('data-focused', 'true')
    expect(
      within(freshWorkspace).queryByText(/已定位到待核验记录/),
    ).not.toBeInTheDocument()
  })

  it('【回归 A-5】筛选态裁决遇 409 冲突静默重拉后，仍同步校准页头待核验总数徽标', async () => {
    const user = userEvent.setup()
    const authMock = createAuthMock()
    const pageRef = React.createRef<DebugCenterPageHandle | null>()

    let rows: PendingVerificationListItem[] = [
      makePendingRow({
        taskId: 'task-filtered-409-1',
        channelId: 'chatgpt',
        resolutionToken: 'TOKEN_FILTERED_409_1',
      }),
      makePendingRow({
        taskId: 'task-filtered-keep-2',
        channelId: 'vivify',
        lineId: 'vivify',
        model: 'vivify-wan-2.7-image',
        resolutionToken: 'TOKEN_FILTERED_KEEP_2',
      }),
    ]

    const listPendingVerifications = vi.fn(
      async (
        query?: PendingVerificationsQuery,
      ): Promise<PendingVerificationsResponse> => {
        const filtered = rows.filter((row) => {
          if (query?.taskId && row.taskId !== query.taskId) return false
          if (query?.channel && row.channelId !== query.channel) return false
          return true
        })
        return {
          items: filtered,
          total: filtered.length,
          page: query?.page ?? 1,
          pageSize: query?.pageSize ?? 50,
          asOf: '2026-12-30T10:15:00Z',
        }
      },
    )

    const resolvePendingVerification = vi.fn(async () => {
      // 模拟后台已处理该记录并抛出 409 冲突，全池总数从 2 变为 1
      rows = rows.filter((row) => row.taskId !== 'task-filtered-409-1')
      throw new ConsoleServiceError({
        kind: 'conflict',
        status: 409,
        code: 'stale_resolution_token',
        message: '核验凭证已过期，请刷新核对',
      })
    })

    const dataSource: ConsoleDataSource = {
      mode: 'real',
      getAccountPoolSummary: vi.fn(),
      getChannelCatalog: vi.fn(async () => DEFAULT_CHANNEL_CATALOG),
      getOverviewCalls: vi.fn(),
      listAccounts: vi.fn(),
      getModelCatalog: vi.fn(async () => DEFAULT_MODEL_CATALOG),
      runDiagnosticImage: vi.fn(),
      listPendingVerifications,
      resolvePendingVerification,
      fetchPrivateMediaBlob: vi.fn(),
    }

    function ControlledBadgeSyncHarness() {
      const [activeTab, setActiveTab] =
        React.useState<DebugActiveTab>('diagnose')
      const [pendingCount, setPendingCount] = React.useState<number | null>(
        null,
      )
      return (
        <div>
          <header data-testid="mock-shell-header">
            <DebugViewTabs
              value={activeTab}
              pendingCount={pendingCount}
              onChange={setActiveTab}
            />
          </header>
          <DebugCenterPage
            ref={pageRef}
            activeTab={activeTab}
            onTabChange={setActiveTab}
            onPendingCountChange={setPendingCount}
            hideInlineTabs
          />
        </div>
      )
    }

    render(
      <ConsoleServicesProvider value={{ auth: authMock.auth, dataSource }}>
        <TooltipProvider delayDuration={0}>
          <Toaster />
          <ControlledBadgeSyncHarness />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    const header = screen.getByTestId('mock-shell-header')
    await waitFor(() => {
      expect(
        within(header).getByRole('button', { name: '待核验 2' }),
      ).toBeInTheDocument()
    })

    // 通过精确聚焦进入筛选态（仅显示 task-filtered-409-1）
    act(() => {
      pageRef.current?.focusPendingTask('task-filtered-409-1')
    })

    const workspace = await screen.findByTestId(
      'pending-verifications-workspace',
    )
    await waitFor(() => {
      expect(
        within(workspace).getByTestId('pending-row-task-filtered-409-1'),
      ).toBeInTheDocument()
    })

    // 触发裁决并命中 409 冲突 -> 后台静默重拉列表后同步校准页头总数为 1
    await user.click(
      within(workspace).getByRole('button', {
        name: '确认失败 task-filtered-409-1',
      }),
    )
    await user.click(
      within(screen.getByRole('dialog')).getByRole('button', {
        name: '确认闭合为失败',
      }),
    )

    await waitFor(() => {
      expect(
        within(screen.getByRole('dialog')).getByTestId(
          'pending-resolve-modal-error',
        ),
      ).toHaveTextContent(/409/)
      // 弹窗开启期间 Radix 对背景置 aria-hidden，后台静默重拉已同步校准页头总数为 1
      expect(
        within(header).getByRole('button', { name: '待核验 1', hidden: true }),
      ).toBeInTheDocument()
    })

    // 关闭冲突提示弹窗后，页头徽标直接可见为「待核验 1」
    await user.keyboard('{Escape}')
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      expect(
        within(header).getByRole('button', { name: '待核验 1' }),
      ).toBeInTheDocument()
    })
  })

  it('C04 · J13：待核验行操作与裁决完成后均可经 J13 跳往 /task-logs 定位裁决审计记录，且绝不泄露 resolution_token', async () => {
    clearConsoleHandoff()
    const user = userEvent.setup()
    const onViewResolutionHistory = vi.fn()
    let resolved = false

    renderDebugCenter({
      session: { sessionEpoch: 1 },
      pageProps: {
        onViewResolutionHistory,
      },
      listPendingVerifications: async () => ({
        items: resolved
          ? []
          : [
              makePendingRow({
                taskId: 'task-j13-audit-01',
                resolutionToken: 'RTOK_J13_MUST_NOT_LEAK',
              }),
            ],
        total: resolved ? 0 : 1,
        page: 1,
        pageSize: 50,
        asOf: '2026-12-30T09:00:00Z',
      }),
      resolvePendingVerification: async (input) => {
        resolved = true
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
        }
      },
    })

    await user.click(await screen.findByRole('button', { name: /^待核验/ }))
    const workspace = await screen.findByTestId(
      'pending-verifications-workspace',
    )

    // 1. 行操作「查看裁决历史」发布 J13（仅含 targetType + targetId，不含 resolution_token）
    const rowHistoryBtn = await within(workspace).findByRole('button', {
      name: '查看裁决历史 task-j13-audit-01',
    })
    await user.click(rowHistoryBtn)
    expect(onViewResolutionHistory).toHaveBeenCalledTimes(1)
    expect(onViewResolutionHistory).toHaveBeenLastCalledWith('task-j13-audit-01')
    const rowHandoff = consumeConsoleHandoff(['J13'], { sessionEpoch: 1 })
    expect(rowHandoff?.payload).toEqual({
      flowId: 'J13',
      targetType: 'pending_verification',
      targetId: 'task-j13-audit-01',
    })
    expect(JSON.stringify(rowHandoff)).not.toContain('RTOK_J13_MUST_NOT_LEAK')

    // 2. 提交「确认失败」裁决后，反馈横幅中「查看裁决审计记录」同样发布 J13
    await user.click(
      within(workspace).getByRole('button', {
        name: '确认失败 task-j13-audit-01',
      }),
    )
    const confirmDialog = await screen.findByRole('dialog')
    await user.click(
      within(confirmDialog).getByRole('button', { name: '确认闭合为失败' }),
    )

    const bannerAuditBtn = await within(workspace).findByRole('button', {
      name: /查看裁决审计记录/,
    })
    await user.click(bannerAuditBtn)
    expect(onViewResolutionHistory).toHaveBeenCalledTimes(2)
    expect(onViewResolutionHistory).toHaveBeenLastCalledWith('task-j13-audit-01')
    const bannerHandoff = consumeConsoleHandoff(['J13'], { sessionEpoch: 1 })
    expect(bannerHandoff?.payload).toEqual({
      flowId: 'J13',
      targetType: 'pending_verification',
      targetId: 'task-j13-audit-01',
    })
    expect(JSON.stringify(bannerHandoff)).not.toContain('RTOK_J13_MUST_NOT_LEAK')
  })

  it('W7：J13 保存快照附带 filters.tab="pending"，返回 /debug 自动切回待核验页签并在列表就绪后恢复滚动与焦点', async () => {
    clearAllConsoleHandoffsAndReturnState()
    const user = userEvent.setup()

    // 1. 点击 J13「查看裁决历史」时，返回快照包含 filters.tab = 'pending'
    const v1 = renderDebugCenter({
      session: { sessionEpoch: 1 },
      pageProps: { onViewResolutionHistory: vi.fn() },
      listPendingVerifications: async () => ({
        items: [
          makePendingRow({
            taskId: 'task-j13-return-01',
            resolutionToken: 'RTOK_RETURN_SECRET',
          }),
        ],
        total: 1,
        page: 1,
        pageSize: 50,
        asOf: '2026-12-30T09:00:00Z',
      }),
    })

    await user.click(await screen.findByRole('button', { name: /^待核验/ }))
    const ws1 = await screen.findByTestId('pending-verifications-workspace')
    await user.click(
      await within(ws1).findByRole('button', {
        name: '查看裁决历史 task-j13-return-01',
      }),
    )

    const saved = consumeConsoleReturnSnapshot('/debug', { sessionEpoch: 1 })
    expect(saved).not.toBeNull()
    expect(saved?.filters).toEqual({ tab: 'pending' })
    expect(saved?.focusTargetId).toBe(
      'pending-history-trigger:task-j13-return-01',
    )
    expect(JSON.stringify(saved)).not.toContain('RTOK_RETURN_SECRET')
    v1.unmount()

    // 2. 携带 filters.tab='pending' 返回 /debug：默认从单图检测页签启动，自动切回待核验并在数据就绪后恢复滚动与焦点
    saveConsoleReturnSnapshot(
      '/debug',
      {
        filters: { tab: 'pending' },
        page: 1,
        pageSize: 50,
        scrollTop: 215,
        scrollContainerSelector: '[data-slot="app-canvas"]',
        focusTargetId: 'pending-history-trigger:task-j13-return-01',
      },
      { sessionEpoch: 1 },
    )

    const authMock = createAuthMock({ sessionEpoch: 1 })
    const dataSource: ConsoleDataSource = {
      mode: 'real',
      getAccountPoolSummary: vi.fn(),
      getChannelCatalog: vi.fn(async () => DEFAULT_CHANNEL_CATALOG),
      getOverviewCalls: vi.fn(),
      listAccounts: vi.fn(),
      getModelCatalog: vi.fn(async () => DEFAULT_MODEL_CATALOG),
      runDiagnosticImage: vi.fn(),
      listPendingVerifications: vi.fn(
        async (): Promise<PendingVerificationsResponse> => ({
          items: [
            makePendingRow({
              taskId: 'task-j13-return-01',
              resolutionToken: 'RTOK_RETURN_FRESH',
            }),
          ],
          total: 1,
          page: 1,
          pageSize: 50 as const,
          asOf: '2026-12-30T09:05:00Z',
        }),
      ),
      resolvePendingVerification: vi.fn(),
      fetchPrivateMediaBlob: vi.fn(),
    }

    function ControlledDebugReturnHarness() {
      const [activeTab, setActiveTab] =
        React.useState<DebugActiveTab>('diagnose')
      return (
        <div data-slot="app-canvas">
          <DebugCenterPage
            activeTab={activeTab}
            onTabChange={setActiveTab}
            onViewResolutionHistory={vi.fn()}
          />
        </div>
      )
    }

    const v2 = render(
      <ConsoleServicesProvider value={{ auth: authMock.auth, dataSource }}>
        <TooltipProvider delayDuration={0}>
          <ControlledDebugReturnHarness />
        </TooltipProvider>
      </ConsoleServicesProvider>,
    )

    const ws2 = await screen.findByTestId('pending-verifications-workspace')
    const historyBtn = await within(ws2).findByRole('button', {
      name: '查看裁决历史 task-j13-return-01',
    })

    await waitFor(() => {
      const canvas = document.querySelector<HTMLElement>(
        '[data-slot="app-canvas"]',
      )
      expect(canvas?.scrollTop).toBe(215)
      expect(document.activeElement).toBe(historyBtn)
      expect(hasPendingReturnSnapshot('/debug', { sessionEpoch: 1 })).toBe(
        false,
      )
    })

    v2.unmount()
    clearAllConsoleHandoffsAndReturnState()
  })
})

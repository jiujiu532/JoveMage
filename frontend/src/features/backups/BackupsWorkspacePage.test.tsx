import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router'
import { Toaster } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { TooltipProvider } from '@/components/ui/tooltip'
import {
  ConsoleServiceError,
  type AuthSession,
  type BackupCreateInput,
  type BackupCreateResult,
  type BackupDownloadResult,
  type BackupInspectInput,
  type BackupInspectPreview,
  type BackupListSnapshot,
  type BackupRestoreInput,
  type BackupRestoreResult,
  type BackupSettingsSnapshot,
  type BackupSettingsUpdateInput,
  type BackupSettingsUpdateResult,
  type BackupSummaryItem,
  type BackupUploadResult,
  type ConsoleAuthService,
  type ConsoleDataSource,
  type StorageInfoSnapshot,
} from '@/contracts/console'
import { ConsoleServicesProvider } from '@/contracts/context'
import { BackupsWorkspacePage } from './BackupsWorkspacePage'
import { MAX_BACKUP_UPLOAD_BYTES } from './backupsHelpers'

function createTestAuth(initialEpoch = 1) {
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
    setSession: (patch: Partial<AuthSession>) => {
      session = { ...session, ...patch }
      listeners.forEach((fn) => fn())
    },
  }
}

const DEFAULT_STORAGE_INFO: StorageInfoSnapshot = {
  backendType: 'sqlite',
  ok: true,
  status: 'healthy',
  reason: null,
  schemaVersion: 5,
  serverVersion: 'SQLite 3.45',
  businessStorageReady: true,
  maintenance: false,
  maintenanceReason: null,
  unreadyDomains: [],
  pool: null,
}

const FULL_BACKUP_ITEM: BackupSummaryItem = {
  id: 'bkp-full-001',
  fileName: 'jovemage-20261231-full.zip.age',
  formatVersion: 'jovemage-v3',
  createdAt: '2026-12-31T08:00:00Z',
  appVersion: '1.0.0',
  schemaVersion: 5,
  sourceBackend: 'sqlite',
  mode: 'full',
  includeImages: true,
  encrypted: true,
  sizeBytes: 4 * 1024 * 1024,
  fileCount: 28,
  domainCounts: { accounts: 12, auth_keys: 3, gallery_items: 20 },
  domains: ['accounts', 'auth_keys', 'gallery_items'],
  sha256:
    'abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789',
  isSafetySnapshot: true,
}

const SPARSE_BACKUP_ITEM: BackupSummaryItem = {
  id: 'bkp-sparse-002',
  fileName: 'jovemage-20261230-min.zip',
  formatVersion: 'jovemage-v3',
  createdAt: '2026-12-30T10:30:00Z',
  appVersion: null,
  schemaVersion: null,
  sourceBackend: null,
  mode: null,
  includeImages: false,
  encrypted: false,
  sizeBytes: 128 * 1024,
  fileCount: null,
  domainCounts: null,
  domains: [],
  sha256: null,
  isSafetySnapshot: false,
}

const DEFAULT_BACKUP_LIST: BackupListSnapshot = {
  items: [FULL_BACKUP_ITEM, SPARSE_BACKUP_ITEM],
  total: 2,
  formatVersion: 'jovemage-v3',
  mode: 'logic',
}

const DEFAULT_BACKUP_SETTINGS: BackupSettingsSnapshot = {
  generation: 4,
  config: {
    enabled: false,
    provider: 'cloudflare_r2',
    accountId: 'cf-acc-001',
    accessKeyId: '',
    hasAccessKeyId: true,
    hasSecretAccessKey: true,
    bucket: 'jm-backups',
    prefix: 'backups',
    intervalMinutes: 1440,
    rotationKeep: 10,
    encrypt: true,
    hasPassphrase: true,
    include: {
      config: true,
      logs: true,
      dashboard_metrics: true,
      image_tasks: true,
      accounts_snapshot: true,
      auth_keys_snapshot: true,
      images: false,
    },
  },
}

function makeInspectPreview(
  overrides?: Partial<BackupInspectPreview>,
): BackupInspectPreview {
  return {
    ok: true,
    archiveSha256:
      '11223344556677889900aabbccddeeff11223344556677889900aabbccddeeff',
    targetInstanceId: 'inst-target-01',
    targetIsBlank: false,
    encrypted: true,
    manifest: {
      formatVersion: 'jovemage-v3',
      backupId: 'bkp-full-001',
      createdAt: '2026-12-31T08:00:00Z',
      appVersion: '1.0.0',
      schemaVersion: 5,
      sourceBackend: 'sqlite',
      mode: 'full',
      includeImages: true,
      isSafetySnapshot: false,
      domainCounts: { accounts: 12, auth_keys: 3 },
      imageCount: 20,
      imageBytes: 3 * 1024 * 1024,
    },
    warnings: ['恢复将短暂中断对外生图请求', '请核对目标库数据覆盖影响'],
    impactSummary: {
      targetBackend: 'postgres',
      sourceBackend: 'sqlite',
      targetIsBlank: false,
      overwriteRequired: true,
      preservesIdentity: true,
      preservesAdminPassword: true,
      preservesDatabaseConfig: true,
      willCreateSafetySnapshot: true,
      targetExistingCounts: { accounts: 5 },
      sourceDomainCounts: { accounts: 12, auth_keys: 3 },
      missingImagesHint: '目标磁盘缺失 2 张历史原图，恢复后可按需从 WebDAV 同步。',
      raw: {},
    },
    operationId: 'op-inspect-1',
    ...overrides,
  }
}

function makeRestoreResult(
  overrides?: Partial<BackupRestoreResult>,
): BackupRestoreResult {
  return {
    ok: true,
    backupId: 'bkp-full-001',
    formatVersion: 'jovemage-v3',
    createdAt: '2026-12-31T08:00:00Z',
    appVersion: '1.0.0',
    mode: 'full',
    includeImages: true,
    encrypted: true,
    sourceBackend: 'sqlite',
    targetBackend: 'postgres',
    targetInstanceId: 'inst-target-01',
    wasBlankTarget: false,
    archiveSha256:
      '11223344556677889900aabbccddeeff11223344556677889900aabbccddeeff',
    safetySnapshotId: 'safety-001',
    safetySnapshotFile: 'safety-pre-restore-20261231.zip',
    restoredCounts: { accounts: 12, auth_keys: 3 },
    localImagesAvailable: 18,
    localImagesMissing: 2,
    operationId: 'op-restore-999',
    ...overrides,
  }
}

function renderBackupsWorkspace(options?: {
  listBackups?: ConsoleDataSource['listBackups']
  createBackup?: ConsoleDataSource['createBackup']
  uploadBackup?: ConsoleDataSource['uploadBackup']
  inspectBackup?: ConsoleDataSource['inspectBackup']
  restoreBackup?: ConsoleDataSource['restoreBackup']
  downloadBackup?: ConsoleDataSource['downloadBackup']
  getBackupSettings?: ConsoleDataSource['getBackupSettings']
  updateBackupSettings?: ConsoleDataSource['updateBackupSettings']
  getStorageInfo?: ConsoleDataSource['getStorageInfo']
  onJumpToOperation?: (operationId: string) => void
  seedCache?: (queryClient: QueryClient) => void
}) {
  const { auth, setSession } = createTestAuth()
  const onJumpToOperation = options?.onJumpToOperation ?? vi.fn()

  const listBackupsMock = vi.fn(
    options?.listBackups ?? (async () => DEFAULT_BACKUP_LIST),
  )
  const createBackupMock = vi.fn(
    options?.createBackup ??
      (async (input: BackupCreateInput): Promise<BackupCreateResult> => ({
        ok: true,
        formatVersion: 'jovemage-v3',
        item: {
          ...SPARSE_BACKUP_ITEM,
          id: 'bkp-created-1',
          fileName: input.encrypt
            ? 'jovemage-created.zip.age'
            : 'jovemage-created.zip',
          includeImages: input.includeImages,
          encrypted: input.encrypt,
        },
        operationId: 'op-create-777',
      })),
  )
  const uploadBackupMock = vi.fn(
    options?.uploadBackup ??
      (async (file: File): Promise<BackupUploadResult> => ({
        ok: true,
        item: {
          ...FULL_BACKUP_ITEM,
          id: 'bkp-uploaded-1',
          fileName: file.name,
          sizeBytes: file.size,
          encrypted: file.name.endsWith('.age'),
          isSafetySnapshot: false,
        },
        operationId: 'op-upload-555',
      })),
  )
  const inspectBackupMock = vi.fn(
    options?.inspectBackup ??
      (async (_input: BackupInspectInput) => makeInspectPreview()),
  )
  const restoreBackupMock = vi.fn(
    options?.restoreBackup ??
      (async (_input: BackupRestoreInput) => makeRestoreResult()),
  )
  const downloadBackupMock = vi.fn(
    options?.downloadBackup ??
      (async (idOrFileName: string): Promise<BackupDownloadResult> => ({
        blob: new Blob(['PK-fake-zip'], { type: 'application/zip' }),
        fileName: idOrFileName,
        contentType: 'application/zip',
        sizeBytes: 11,
      })),
  )
  const getBackupSettingsMock = vi.fn(
    options?.getBackupSettings ?? (async () => DEFAULT_BACKUP_SETTINGS),
  )
  const updateBackupSettingsMock = vi.fn(
    options?.updateBackupSettings ??
      (async (
        input: BackupSettingsUpdateInput,
      ): Promise<BackupSettingsUpdateResult> => ({
        config: {
          ...DEFAULT_BACKUP_SETTINGS.config,
          enabled: input.backup.enabled,
          encrypt: input.backup.encrypt,
          accountId: input.backup.accountId,
          accessKeyId: input.backup.accessKeyId,
          bucket: input.backup.bucket,
          prefix: input.backup.prefix,
          intervalMinutes: input.backup.intervalMinutes,
          rotationKeep: input.backup.rotationKeep,
          hasSecretAccessKey:
            Boolean(input.backup.secretAccessKey) ||
            Boolean(input.backup.hasSecretAccessKey),
          hasPassphrase:
            Boolean(input.backup.passphrase) ||
            Boolean(input.backup.hasPassphrase),
          include: { ...input.backup.include },
        },
        generation: input.expectedGeneration + 1,
        previousGeneration: input.expectedGeneration,
        applyMode: 'hot',
        idempotent: false,
        degraded: false,
      })),
  )
  const getStorageInfoMock = vi.fn(
    options?.getStorageInfo ?? (async () => DEFAULT_STORAGE_INFO),
  )

  const dataSource: ConsoleDataSource = {
    mode: 'real',
    getAccountPoolSummary: vi.fn(),
    getChannelCatalog: vi.fn(),
    getOverviewCalls: vi.fn(),
    listAccounts: vi.fn(),
    listBackups: listBackupsMock,
    createBackup: createBackupMock,
    uploadBackup: uploadBackupMock,
    inspectBackup: inspectBackupMock,
    restoreBackup: restoreBackupMock,
    downloadBackup: downloadBackupMock,
    getBackupSettings: getBackupSettingsMock,
    updateBackupSettings: updateBackupSettingsMock,
    getStorageInfo: getStorageInfoMock,
  }

  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  options?.seedCache?.(queryClient)

  const rootRoute = createRootRoute()
  const backupsRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/backups',
    component: () => (
      <BackupsWorkspacePage onJumpToOperation={onJumpToOperation} />
    ),
  })
  const otherRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: '/storage',
    component: () => <div data-testid="other-page">其他页面</div>,
  })
  const routeTree = rootRoute.addChildren([backupsRoute, otherRoute])
  const history = createMemoryHistory({ initialEntries: ['/backups'] })
  const router = createRouter({ routeTree, history })

  const rendered = render(
    <QueryClientProvider client={queryClient}>
      <ConsoleServicesProvider value={{ auth, dataSource }}>
        <TooltipProvider delayDuration={0}>
          <RouterProvider router={router} />
          <Toaster position="top-center" />
        </TooltipProvider>
      </ConsoleServicesProvider>
    </QueryClientProvider>,
  )

  return {
    ...rendered,
    router,
    queryClient,
    setSession,
    onJumpToOperation,
    listBackupsMock,
    createBackupMock,
    uploadBackupMock,
    inspectBackupMock,
    restoreBackupMock,
    downloadBackupMock,
    getBackupSettingsMock,
    updateBackupSettingsMock,
    getStorageInfoMock,
  }
}

describe('C07 备份恢复独立工作区（BackupsWorkspacePage）', () => {
  beforeEach(() => {
    window.localStorage.clear()
    window.sessionStorage.clear()
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('列表渲染仅展示服务端真实返回字段、缺字段不推断、严禁删除按钮', async () => {
    renderBackupsWorkspace()

    await waitFor(() => {
      expect(
        screen.getByText('jovemage-20261231-full.zip.age'),
      ).toBeInTheDocument()
    })

    const archiveSection = document.querySelector(
      '[data-slot="backup-archive-list"]',
    ) as HTMLElement
    expect(archiveSection).not.toBeNull()

    // 严禁存在任何删除归档按钮
    expect(
      within(archiveSection).queryByRole('button', { name: /删除/ }),
    ).toBeNull()

    // 完整字段归档行：展示来源库、应用版本、安全快照、计数、SHA-256
    const fullRow = archiveSection.querySelector(
      '[data-backup-id="bkp-full-001"]',
    ) as HTMLElement
    expect(within(fullRow).getByText('SQLite')).toBeInTheDocument()
    expect(within(fullRow).getByText('v1.0.0')).toBeInTheDocument()
    expect(within(fullRow).getByText('安全快照')).toBeInTheDocument()
    expect(within(fullRow).getByText('已加密')).toBeInTheDocument()
    expect(within(fullRow).getByText('完整备份')).toBeInTheDocument()
    expect(within(fullRow).getByText(/账号 12/)).toBeInTheDocument()
    expect(within(fullRow).getByText(/SHA-256 abcdef0123456789/)).toBeInTheDocument()
    expect(within(fullRow).getByText(/28 个条目/)).toBeInTheDocument()

    // 缺字段归档行：绝不虚构 sourceBackend / appVersion / SHA-256 / fileCount / domainCounts
    const sparseRow = archiveSection.querySelector(
      '[data-backup-id="bkp-sparse-002"]',
    ) as HTMLElement
    expect(within(sparseRow).getByText('明文')).toBeInTheDocument()
    expect(within(sparseRow).queryByText('SQLite')).toBeNull()
    expect(within(sparseRow).queryByText('MySQL')).toBeNull()
    expect(within(sparseRow).queryByText('PostgreSQL')).toBeNull()
    expect(within(sparseRow).queryByText(/^v\d/)).toBeNull()
    expect(within(sparseRow).queryByText(/SHA-256/)).toBeNull()
    expect(within(sparseRow).queryByText(/个条目/)).toBeNull()
    expect(within(sparseRow).queryByText(/数据域/)).toBeNull()
  })

  it('创建明文含图与加密备份：密码校验、提交后与 pagehide 自动清零、零持久化缓存及 J14 跳转', async () => {
    const { createBackupMock, onJumpToOperation } = renderBackupsWorkspace()

    await waitFor(() => {
      expect(screen.getByText('创建新备份')).toBeInTheDocument()
    })

    // 1. 创建含图明文备份并点击 J14 查看操作记录
    const includeImagesCheckbox = screen.getByLabelText(/包含本地原图/)
    fireEvent.click(includeImagesCheckbox)
    fireEvent.click(screen.getByRole('button', { name: '创建逻辑备份' }))

    await waitFor(() => {
      expect(createBackupMock).toHaveBeenCalledWith(
        { includeImages: true, encrypt: false },
        expect.any(AbortSignal),
      )
    })

    const jumpBtn = await screen.findByRole('button', { name: '查看操作记录' })
    fireEvent.click(jumpBtn)
    expect(onJumpToOperation).toHaveBeenCalledWith('op-create-777')

    // 2. 开启加密：先校验空密码与两次密码不一致（0 出站）
    const encryptCheckbox = screen.getByLabelText(/使用独立密码流式加密/)
    fireEvent.click(encryptCheckbox)

    fireEvent.click(screen.getByRole('button', { name: '创建逻辑备份' }))
    expect(
      await screen.findByText(/开启密码加密时必须填写非空备份密码/),
    ).toBeInTheDocument()
    expect(createBackupMock).toHaveBeenCalledTimes(1)

    const passInput = screen.getByLabelText('备份密码') as HTMLInputElement
    const confirmInput = screen.getByLabelText(
      '确认备份密码',
    ) as HTMLInputElement
    fireEvent.change(passInput, { target: { value: 'TopSecret#123' } })
    fireEvent.change(confirmInput, { target: { value: 'Mismatch#456' } })
    fireEvent.click(screen.getByRole('button', { name: '创建逻辑备份' }))
    expect(await screen.findByText(/两次输入的备份密码不一致/)).toBeInTheDocument()
    expect(createBackupMock).toHaveBeenCalledTimes(1)

    // 3. pagehide 立即清零未提交密码
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    expect(passInput.value).toBe('')
    expect(confirmInput.value).toBe('')

    // 4. 填写一致密码提交，成功后立即清零内存与 DOM，且绝不写入 Web Storage
    fireEvent.change(passInput, { target: { value: 'TopSecret#123' } })
    fireEvent.change(confirmInput, { target: { value: 'TopSecret#123' } })
    fireEvent.click(screen.getByRole('button', { name: '创建逻辑备份' }))

    await waitFor(() => {
      expect(createBackupMock).toHaveBeenCalledTimes(2)
    })
    expect(createBackupMock).toHaveBeenLastCalledWith(
      {
        includeImages: true,
        encrypt: true,
        passphrase: 'TopSecret#123',
        confirmPassphrase: 'TopSecret#123',
      },
      expect.any(AbortSignal),
    )
    expect(passInput.value).toBe('')
    expect(confirmInput.value).toBe('')
    expect(JSON.stringify(window.localStorage)).not.toContain('TopSecret#123')
    expect(JSON.stringify(window.sessionStorage)).not.toContain('TopSecret#123')
  })

  it('上传归档使用 .dk-dropzone：拦截空文件与超 512 MiB 文件，合法上传后支持快捷预检且绝不自动恢复', async () => {
    const { uploadBackupMock, restoreBackupMock } = renderBackupsWorkspace()

    await waitFor(() => {
      expect(screen.getByText('上传归档')).toBeInTheDocument()
    })

    const dropzone = document.querySelector(
      '.dk-dropzone[data-slot="backup-upload-dropzone"]',
    ) as HTMLElement
    expect(dropzone).not.toBeNull()
    const fileInput = screen.getByTestId(
      'backup-upload-input',
    ) as HTMLInputElement
    expect(fileInput.className).toContain('sr-only')

    // 键盘 Enter 唤起文件选择器
    const clickSpy = vi.spyOn(fileInput, 'click')
    fireEvent.keyDown(dropzone, { key: 'Enter' })
    expect(clickSpy).toHaveBeenCalledTimes(1)

    // 1. 拦截空文件（0 字节）
    const emptyFile = new File([], 'empty.zip', { type: 'application/zip' })
    fireEvent.change(fileInput, { target: { files: [emptyFile] } })
    expect(await screen.findByText(/所选文件为空/)).toBeInTheDocument()
    expect(uploadBackupMock).not.toHaveBeenCalled()

    // 2. 拦截超过 512 MiB 文件
    const oversizedFile = new File(['x'], 'huge.zip', {
      type: 'application/zip',
    })
    Object.defineProperty(oversizedFile, 'size', {
      value: MAX_BACKUP_UPLOAD_BYTES + 1,
    })
    fireEvent.change(fileInput, { target: { files: [oversizedFile] } })
    expect(await screen.findByText(/超过 512 MiB 上传上限/)).toBeInTheDocument()
    expect(uploadBackupMock).not.toHaveBeenCalled()

    // 3. 合法上传 .zip.age 归档，展示结果卡并点击「立即预检此归档」打开弹窗，绝不自动恢复
    const validFile = new File(['age-encrypted-bytes'], 'remote-snap.zip.age', {
      type: 'application/octet-stream',
    })
    fireEvent.change(fileInput, { target: { files: [validFile] } })

    await waitFor(() => {
      expect(uploadBackupMock).toHaveBeenCalledWith(
        validFile,
        expect.any(AbortSignal),
      )
    })

    const quickInspectBtn = await screen.findByRole('button', {
      name: '立即预检此归档',
    })
    expect(restoreBackupMock).not.toHaveBeenCalled()

    fireEvent.click(quickInspectBtn)
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('归档预检与受控恢复')).toBeInTheDocument()
    expect(within(dialog).getByText('remote-snap.zip.age')).toBeInTheDocument()
    expect(restoreBackupMock).not.toHaveBeenCalled()
  })

  it('受保护下载：成功触发 Blob 下载并异步 revokeObjectURL；返回 JSON 报错或中断时不创建下载链接', async () => {
    const createUrlSpy = vi
      .spyOn(URL, 'createObjectURL')
      .mockReturnValue('blob:http://localhost/backup-blob-1')
    const revokeUrlSpy = vi
      .spyOn(URL, 'revokeObjectURL')
      .mockImplementation(() => {})
    const anchorClickSpy = vi
      .spyOn(HTMLAnchorElement.prototype, 'click')
      .mockImplementation(() => {})

    let shouldFail = false
    const { downloadBackupMock } = renderBackupsWorkspace({
      downloadBackup: async (idOrFileName) => {
        if (shouldFail) {
          throw new ConsoleServiceError({
            kind: 'server_error',
            status: 500,
            code: 'unexpected_download_content_type',
            message: '服务端返回了非归档响应（JSON/HTML），已拦截保存以防生成损坏压缩包。',
            outcomeUnknown: false,
          })
        }
        return {
          blob: new Blob(['PK-content'], { type: 'application/zip' }),
          fileName: idOrFileName,
          contentType: 'application/zip',
          sizeBytes: 10,
        }
      },
    })

    await waitFor(() => {
      expect(
        screen.getByText('jovemage-20261231-full.zip.age'),
      ).toBeInTheDocument()
    })

    // 1. 成功下载
    const fullRow = document.querySelector(
      '[data-backup-id="bkp-full-001"]',
    ) as HTMLElement
    fireEvent.click(within(fullRow).getByRole('button', { name: '下载' }))

    await waitFor(() => {
      expect(downloadBackupMock).toHaveBeenCalledWith(
        'jovemage-20261231-full.zip.age',
        expect.any(AbortSignal),
      )
      expect(createUrlSpy).toHaveBeenCalledTimes(1)
      expect(anchorClickSpy).toHaveBeenCalledTimes(1)
    })
    await waitFor(() => {
      expect(revokeUrlSpy).toHaveBeenCalledWith(
        'blob:http://localhost/backup-blob-1',
      )
    })

    // 2. 服务端返回非归档 JSON 错误时只提示错误，绝不创建 ObjectURL 或保存文件
    shouldFail = true
    fireEvent.click(within(fullRow).getByRole('button', { name: '下载' }))

    await waitFor(() => {
      const errBanner = document.querySelector(
        '[data-slot="backup-download-error"]',
      )
      expect(errBanner).not.toBeNull()
      expect(errBanner?.textContent).toContain('服务端返回了非归档响应')
    })
    expect(createUrlSpy).toHaveBeenCalledTimes(1)
    expect(anchorClickSpy).toHaveBeenCalledTimes(1)
  })

  it('两步预检与恢复：修改密码立即作废预检、非空需勾选确认、成功清缓存并展示安全快照与 J14 跳转', async () => {
    const {
      queryClient,
      inspectBackupMock,
      restoreBackupMock,
      onJumpToOperation,
    } = renderBackupsWorkspace({
      seedCache: (qc) => {
        qc.setQueryData(['accounts', 'cached-before-restore'], { items: ['old'] })
      },
    })

    expect(
      queryClient.getQueryData(['accounts', 'cached-before-restore']),
    ).toBeDefined()

    await waitFor(() => {
      expect(
        screen.getByText('jovemage-20261231-full.zip.age'),
      ).toBeInTheDocument()
    })

    const fullRow = document.querySelector(
      '[data-backup-id="bkp-full-001"]',
    ) as HTMLElement
    fireEvent.click(
      within(fullRow).getByRole('button', { name: '预检与恢复' }),
    )

    const dialog = await screen.findByRole('dialog')
    const passInput = within(dialog).getByLabelText(
      '备份解密密码',
    ) as HTMLInputElement
    fireEvent.change(passInput, { target: { value: 'DecryptPass#1' } })
    fireEvent.click(within(dialog).getByRole('button', { name: '执行预检' }))

    await waitFor(() => {
      expect(inspectBackupMock).toHaveBeenCalledWith(
        {
          id: 'bkp-full-001',
          fileName: 'jovemage-20261231-full.zip.age',
          passphrase: 'DecryptPass#1',
        },
        expect.any(AbortSignal),
      )
    })

    expect(within(dialog).getByText('原地覆盖恢复')).toBeInTheDocument()
    expect(within(dialog).getByText(/SQLite → PostgreSQL/)).toBeInTheDocument()
    expect(within(dialog).getByText(/目标磁盘缺失 2 张历史原图/)).toBeInTheDocument()

    // 非空目标未勾选覆写确认前，恢复按钮必须禁用
    const confirmRestoreBtn = within(dialog).getByRole('button', {
      name: '确认执行恢复',
    })
    expect(confirmRestoreBtn).toBeDisabled()

    // 修改解密密码 -> 立即作废既有预检与勾选确认，强制重新预检
    fireEvent.change(passInput, { target: { value: 'DecryptPass#2' } })
    expect(within(dialog).queryByText('预检通过 · 影响范围摘要')).toBeNull()
    expect(
      within(dialog).getByRole('button', { name: '确认执行恢复' }),
    ).toBeDisabled()

    // 重新预检后勾选确认并执行恢复
    fireEvent.click(within(dialog).getByRole('button', { name: '执行预检' }))
    await within(dialog).findByText('预检通过 · 影响范围摘要')

    const overwriteCheckbox = within(dialog).getByLabelText(
      /我已核对归档摘要与影响范围/,
    )
    fireEvent.click(overwriteCheckbox)
    const enabledRestoreBtn = within(dialog).getByRole('button', {
      name: '确认执行恢复',
    })
    expect(enabledRestoreBtn).toBeEnabled()

    fireEvent.click(enabledRestoreBtn)

    await waitFor(() => {
      expect(restoreBackupMock).toHaveBeenCalledWith(
        {
          id: 'bkp-full-001',
          fileName: 'jovemage-20261231-full.zip.age',
          passphrase: 'DecryptPass#2',
          confirmOverwrite: true,
          expectedArchiveSha256:
            '11223344556677889900aabbccddeeff11223344556677889900aabbccddeeff',
          expectedInstanceId: 'inst-target-01',
        },
        expect.any(AbortSignal),
      )
    })

    // 恢复成功后清空 QueryClient 缓存并渲染最近恢复结果摘要卡（含安全快照与 J14 按钮）
    await waitFor(() => {
      expect(
        queryClient.getQueryData(['accounts', 'cached-before-restore']),
      ).toBeUndefined()
    })

    const summaryCard = document.querySelector(
      '[data-slot="backup-last-restore-card"]',
    ) as HTMLElement
    expect(summaryCard).not.toBeNull()
    expect(
      within(summaryCard).getByText('safety-pre-restore-20261231.zip'),
    ).toBeInTheDocument()
    expect(within(summaryCard).getByText(/可用 18 \/ 缺失 2/)).toBeInTheDocument()

    const jumpRestoreBtn = within(summaryCard).getByRole('button', {
      name: '在任务日志中查看此次恢复',
    })
    fireEvent.click(jumpRestoreBtn)
    expect(onJumpToOperation).toHaveBeenCalledWith('op-restore-999')
  })

  it('故障矩阵 UI：409 confirmation_mismatch 作废预检、503 drain_timeout 与 500 safety_snapshot_failed 标未改原数据、500 rollback_failed 锁维护态且无解锁按钮、outcomeUnknown 禁自动重试', async () => {
    let storageState: StorageInfoSnapshot = { ...DEFAULT_STORAGE_INFO }
    let nextRestoreError: ConsoleServiceError | null = null

    const { restoreBackupMock, getStorageInfoMock } = renderBackupsWorkspace({
      getStorageInfo: async () => storageState,
      inspectBackup: async () =>
        makeInspectPreview({
          encrypted: false,
          targetIsBlank: true,
        }),
      restoreBackup: async () => {
        if (nextRestoreError) {
          throw nextRestoreError
        }
        return makeRestoreResult({ wasBlankTarget: true })
      },
    })

    await waitFor(() => {
      expect(
        screen.getByText('jovemage-20261230-min.zip'),
      ).toBeInTheDocument()
    })

    const openAndInspectSparse = async () => {
      const sparseRow = document.querySelector(
        '[data-backup-id="bkp-sparse-002"]',
      ) as HTMLElement
      fireEvent.click(
        within(sparseRow).getByRole('button', { name: '预检与恢复' }),
      )
      const dialog = await screen.findByRole('dialog')
      fireEvent.click(within(dialog).getByRole('button', { name: '执行预检' }))
      await within(dialog).findByText('空白实例导入')
      return dialog
    }

    // 1. 409 confirmation_mismatch -> 自动作废预检，要求重新预检
    nextRestoreError = new ConsoleServiceError({
      kind: 'conflict',
      status: 409,
      code: 'confirmation_mismatch',
      message: '归档摘要与当前实例标识不匹配',
      outcomeUnknown: false,
    })
    let dialog = await openAndInspectSparse()
    fireEvent.click(within(dialog).getByRole('button', { name: '确认执行导入' }))

    await waitFor(() => {
      expect(
        within(dialog).getByText(/预检绑定已失效（409 confirmation_mismatch）/),
      ).toBeInTheDocument()
    })
    expect(within(dialog).queryByText('预检通过 · 影响范围摘要')).toBeNull()
    expect(
      within(dialog).getByRole('button', { name: '重新预检' }),
    ).toBeEnabled()
    expect(restoreBackupMock).toHaveBeenCalledTimes(1)

    // 2. 503 drain_timeout -> 明确提示未修改原数据，刷新维护态，不重试
    nextRestoreError = new ConsoleServiceError({
      kind: 'unavailable',
      status: 503,
      code: 'drain_timeout',
      message: '等待在途生图任务排空超时',
      outcomeUnknown: false,
    })
    fireEvent.click(within(dialog).getByRole('button', { name: '重新预检' }))
    await within(dialog).findByText('空白实例导入')
    fireEvent.click(within(dialog).getByRole('button', { name: '确认执行导入' }))

    await waitFor(() => {
      expect(
        within(dialog).getByText(/未修改原数据：排空在途任务\/日志超时已安全中止/),
      ).toBeInTheDocument()
    })
    expect(restoreBackupMock).toHaveBeenCalledTimes(2)

    // 3. 500 safety_snapshot_failed -> 明确提示未修改原数据，不重试
    nextRestoreError = new ConsoleServiceError({
      kind: 'server_error',
      status: 500,
      code: 'safety_snapshot_failed',
      message: '安全快照写入失败',
      outcomeUnknown: false,
    })
    fireEvent.click(within(dialog).getByRole('button', { name: '重新预检' }))
    await within(dialog).findByText('空白实例导入')
    fireEvent.click(within(dialog).getByRole('button', { name: '确认执行导入' }))

    await waitFor(() => {
      expect(
        within(dialog).getByText(/未修改原数据：恢复前安全快照创建\/校验失败已安全中止/),
      ).toBeInTheDocument()
    })
    expect(restoreBackupMock).toHaveBeenCalledTimes(3)

    // 3b. 500 backup_restore_failed -> 明确标注已尝试自动回滚并清空旧预检，不重试
    nextRestoreError = new ConsoleServiceError({
      kind: 'server_error',
      status: 500,
      code: 'backup_restore_failed',
      message: 'SQL 恢复写入失败并已回滚',
      outcomeUnknown: false,
    })
    fireEvent.click(within(dialog).getByRole('button', { name: '重新预检' }))
    await within(dialog).findByText('空白实例导入')
    fireEvent.click(within(dialog).getByRole('button', { name: '确认执行导入' }))

    await waitFor(() => {
      expect(
        within(dialog).getByText(/恢复失败（服务端已尝试自动回滚）/),
      ).toBeInTheDocument()
      expect(within(dialog).getByText('已尝试自动回滚')).toBeInTheDocument()
    })
    expect(within(dialog).queryByText('预检通过 · 影响范围摘要')).toBeNull()
    expect(restoreBackupMock).toHaveBeenCalledTimes(4)

    // 4. outcomeUnknown -> 锁定告警、严禁自动重试、提供「刷新核查状态」并清空旧预检
    nextRestoreError = new ConsoleServiceError({
      kind: 'network_unknown',
      code: 'network_timeout',
      message: '请求超时',
      outcomeUnknown: true,
    })
    fireEvent.click(within(dialog).getByRole('button', { name: '重新预检' }))
    await within(dialog).findByText('空白实例导入')
    fireEvent.click(within(dialog).getByRole('button', { name: '确认执行导入' }))

    await waitFor(() => {
      expect(
        within(dialog).getByText(/恢复请求超时或连接中断，结果未知，严禁自动重试/),
      ).toBeInTheDocument()
    })
    expect(within(dialog).queryByText('预检通过 · 影响范围摘要')).toBeNull()
    expect(
      within(dialog).getByRole('button', { name: '刷新核查状态' }),
    ).toBeInTheDocument()
    expect(
      within(dialog).getByRole('button', { name: '确认执行恢复' }),
    ).toBeDisabled()
    expect(restoreBackupMock).toHaveBeenCalledTimes(5)

    // 关闭再重开，测 500 rollback_failed -> 激活顶置回滚失败维护锁并禁用创建与 R2 保存，绝无解锁按钮
    fireEvent.click(within(dialog).getByRole('button', { name: '取消' }))
    storageState = {
      ...DEFAULT_STORAGE_INFO,
      maintenance: true,
      maintenanceReason: 'rollback_failed: 数据库事务回滚确认失败',
    }
    nextRestoreError = new ConsoleServiceError({
      kind: 'server_error',
      status: 500,
      code: 'rollback_failed',
      message: '自动回滚未能确认完整',
      outcomeUnknown: false,
    })
    dialog = await openAndInspectSparse()
    const storageCallsBefore = getStorageInfoMock.mock.calls.length
    fireEvent.click(within(dialog).getByRole('button', { name: '确认执行导入' }))

    await waitFor(() => {
      expect(
        within(dialog).getByText(
          /恢复失败且自动回滚未能确认完整，系统已锁定维护模式，严禁自动解锁/,
        ),
      ).toBeInTheDocument()
      expect(getStorageInfoMock.mock.calls.length).toBeGreaterThan(
        storageCallsBefore,
      )
    })

    // 关闭弹窗，核对页面顶置维护锁横幅、操作边界禁用与零解锁按钮
    fireEvent.click(within(dialog).getByRole('button', { name: '取消' }))

    const banner = document.querySelector(
      '[data-slot="backup-maintenance-banner"]',
    ) as HTMLElement
    expect(banner).not.toBeNull()
    expect(banner.getAttribute('data-rollback-lock')).toBe('true')
    expect(
      within(banner).getByText(
        /回滚失败维护锁 · 需使用安全快照恢复或人工介入，严禁自动解锁/,
      ),
    ).toBeInTheDocument()
    expect(
      within(banner).getByRole('button', { name: '刷新维护状态' }),
    ).toBeInTheDocument()
    expect(
      within(banner).queryByRole('button', { name: /解锁|解除维护/ }),
    ).toBeNull()

    // 维护态禁止创建新备份与保存 R2 配置
    expect(
      screen.getByRole('button', { name: '创建逻辑备份' }),
    ).toBeDisabled()
    const r2BucketInput = screen.getByLabelText(
      'Bucket 名称',
    ) as HTMLInputElement
    expect(r2BucketInput).toBeDisabled()
  })

  it('远端 R2 定时配置：已保存密钥留空沿用、拒绝 ********、.dk-dirty-bar 脏改保存、409 保稿差分重放与 pagehide 清空临时密钥', async () => {
    let settingsSnapshot: BackupSettingsSnapshot = {
      generation: 4,
      config: { ...DEFAULT_BACKUP_SETTINGS.config },
    }
    let triggerConflictOnce = false

    const { updateBackupSettingsMock } = renderBackupsWorkspace({
      getBackupSettings: async () => settingsSnapshot,
      updateBackupSettings: async (input) => {
        if (triggerConflictOnce) {
          triggerConflictOnce = false
          settingsSnapshot = {
            generation: 9,
            config: {
              ...DEFAULT_BACKUP_SETTINGS.config,
              prefix: 'server-updated-prefix',
            },
          }
          throw new ConsoleServiceError({
            kind: 'conflict',
            status: 409,
            code: 'generation_conflict',
            message: '远端配置已更新至 v9',
            conflictGeneration: 9,
            outcomeUnknown: false,
          })
        }
        settingsSnapshot = {
          generation: input.expectedGeneration + 1,
          config: {
            ...settingsSnapshot.config,
            enabled: input.backup.enabled,
            encrypt: input.backup.encrypt,
            accountId: input.backup.accountId,
            accessKeyId: input.backup.accessKeyId,
            bucket: input.backup.bucket,
            prefix: input.backup.prefix,
            intervalMinutes: input.backup.intervalMinutes,
            rotationKeep: input.backup.rotationKeep,
            hasSecretAccessKey:
              Boolean(input.backup.secretAccessKey) ||
              Boolean(input.backup.hasSecretAccessKey),
            hasPassphrase:
              Boolean(input.backup.passphrase) ||
              Boolean(input.backup.hasPassphrase),
            include: { ...input.backup.include },
          },
        }
        return {
          config: settingsSnapshot.config,
          generation: settingsSnapshot.generation!,
          previousGeneration: input.expectedGeneration,
          applyMode: 'hot',
          idempotent: false,
          degraded: false,
        }
      },
    })

    await waitFor(() => {
      expect(screen.getByLabelText('Bucket 名称')).toHaveValue('jm-backups')
    })

    // 1. 已保存 Access Key ID / 密钥 / 口令均初始留空且 placeholder 提示留空沿用（绝不回填 [REDACTED]）
    const accessKeyInput = screen.getByLabelText(
      'Access Key ID',
    ) as HTMLInputElement
    const secretInput = screen.getByLabelText(
      'Secret Access Key',
    ) as HTMLInputElement
    const r2PassInput = screen.getByLabelText(
      '定时备份加密口令',
    ) as HTMLInputElement
    expect(accessKeyInput.value).toBe('')
    expect(accessKeyInput.placeholder).toContain('已保存，留空沿用原 Access Key ID')
    expect(secretInput.placeholder).toContain('已保存，留空沿用原密钥')
    expect(r2PassInput.placeholder).toContain('已保存，留空沿用原口令')

    // 未改动时不显示 .dk-dirty-bar
    expect(document.querySelector('[data-slot="dirty-save-bar"]')).toBeNull()

    // 2. 输入 ******** 哨兵立即校验报错并禁用保存
    fireEvent.change(secretInput, { target: { value: '********' } })
    await waitFor(() => {
      const alerts = screen.getAllByRole('alert')
      expect(
        alerts.some((el) => /不可填写打码占位符/.test(el.textContent ?? '')),
      ).toBe(true)
    })
    const dirtyBar = document.querySelector(
      '[data-slot="dirty-save-bar"]',
    ) as HTMLElement
    expect(dirtyBar).not.toBeNull()
    expect(
      within(dirtyBar).getByRole('button', { name: '保存备份配置' }),
    ).toBeDisabled()
    expect(updateBackupSettingsMock).not.toHaveBeenCalled()

    // 3. pagehide 立即清空临时密钥输入
    act(() => {
      window.dispatchEvent(new Event('pagehide'))
    })
    expect(secretInput.value).toBe('')

    // 4. 修改 Bucket（保留秘密留空沿用）-> 触发 409 generation_conflict -> 保稿差分 -> 重放我的改动
    triggerConflictOnce = true
    const bucketInput = screen.getByLabelText(
      'Bucket 名称',
    ) as HTMLInputElement
    fireEvent.change(bucketInput, { target: { value: 'jm-backups-prod' } })

    const activeBar = document.querySelector(
      '[data-slot="dirty-save-bar"]',
    ) as HTMLElement
    fireEvent.click(
      within(activeBar).getByRole('button', { name: '保存备份配置' }),
    )

    // 展示 409 冲突横幅与差异表格，且保留用户未提交的 bucket 草稿
    const conflictBanner = (await waitFor(() => {
      const el = document.querySelector('[data-slot="backup-r2-conflict-banner"]')
      expect(el).not.toBeNull()
      return el
    })) as HTMLElement
    await within(conflictBanner).findByText(/v4 → v9/)
    expect(bucketInput.value).toBe('jm-backups-prod')

    // 点击「基于最新版本重放我的改动」-> 仅重放 bucket 改动并保留服务端最新的 prefix，用 v9 提交
    fireEvent.click(
      within(conflictBanner).getByRole('button', {
        name: '基于最新版本重放我的改动',
      }),
    )

    await waitFor(() => {
      expect(updateBackupSettingsMock).toHaveBeenCalledTimes(2)
    })
    const secondCall = updateBackupSettingsMock.mock.calls[1]?.[0]
    expect(secondCall?.expectedGeneration).toBe(9)
    expect(secondCall?.backup.bucket).toBe('jm-backups-prod')
    expect(secondCall?.backup.prefix).toBe('server-updated-prefix')
    expect(secondCall?.backup.secretAccessKey).toBe('')
    expect(secondCall?.backup.hasSecretAccessKey).toBe(true)

    // 5. 填入新密钥并保存，成功后临时密钥输入框立即清空不残留
    fireEvent.change(secretInput, { target: { value: 'new-r2-secret-xyz' } })
    const dirtyAfterSecret = document.querySelector(
      '[data-slot="dirty-save-bar"]',
    ) as HTMLElement
    fireEvent.click(
      within(dirtyAfterSecret).getByRole('button', { name: '保存备份配置' }),
    )
    await waitFor(() => {
      expect(updateBackupSettingsMock).toHaveBeenCalledTimes(3)
    })
    expect(secretInput.value).toBe('')
  })

  it('更换恢复目标归档立即作废既有预检；R2 缺少 generation 禁用保存；创建 outcomeUnknown 禁止自动重试', async () => {
    const { createBackupMock } = renderBackupsWorkspace({
      getBackupSettings: async () => ({
        generation: null,
        config: { ...DEFAULT_BACKUP_SETTINGS.config },
      }),
      createBackup: async () => {
        throw new ConsoleServiceError({
          kind: 'network_unknown',
          code: 'network_timeout',
          message: '创建备份连接超时',
          outcomeUnknown: true,
        })
      },
      inspectBackup: async (input) =>
        makeInspectPreview({
          encrypted: false,
          targetIsBlank: true,
          archiveSha256:
            input.id === 'bkp-full-001'
              ? 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
              : 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
        }),
    })

    await waitFor(() => {
      expect(
        screen.getByText('jovemage-20261231-full.zip.age'),
      ).toBeInTheDocument()
    })

    // 1. R2 generation === null 时展示警告并禁用输入框
    expect(
      document.querySelector('[data-slot="backup-r2-invalid-generation"]'),
    ).not.toBeNull()
    expect(screen.getByLabelText('Bucket 名称')).toBeDisabled()

    // 2. 创建备份遇到 outcomeUnknown 展示持久告警且禁用继续创建，不自动重试
    const createBtn = screen.getByRole('button', { name: '创建逻辑备份' })
    fireEvent.click(createBtn)
    await waitFor(() => {
      expect(
        document.querySelector('[data-slot="backup-create-outcome-unknown"]'),
      ).not.toBeNull()
    })
    expect(createBtn).toBeDisabled()
    expect(createBackupMock).toHaveBeenCalledTimes(1)

    // 3. 切换恢复目标归档（A 预检 -> 关弹窗换 B）必须清空 A 的预检摘要
    const sparseRow = document.querySelector(
      '[data-backup-id="bkp-sparse-002"]',
    ) as HTMLElement
    fireEvent.click(
      within(sparseRow).getByRole('button', { name: '预检与恢复' }),
    )
    let dialog = await screen.findByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: '执行预检' }))
    await within(dialog).findByText('预检通过 · 影响范围摘要')
    fireEvent.click(within(dialog).getByRole('button', { name: '取消' }))

    const fullRow = document.querySelector(
      '[data-backup-id="bkp-full-001"]',
    ) as HTMLElement
    fireEvent.click(
      within(fullRow).getByRole('button', { name: '预检与恢复' }),
    )
    dialog = await screen.findByRole('dialog')
    expect(within(dialog).queryByText('预检通过 · 影响范围摘要')).toBeNull()
    expect(
      within(dialog).getByRole('button', { name: '确认执行恢复' }),
    ).toBeDisabled()
  })

  it('R2 脏改离开触发 useUnsavedGuard 确认弹窗；R2 保存遇到 outcomeUnknown 锁定重发并可手动刷新核对', async () => {
    const { router, updateBackupSettingsMock, getBackupSettingsMock } =
      renderBackupsWorkspace({
        updateBackupSettings: async () => {
          throw new ConsoleServiceError({
            kind: 'network_unknown',
            code: 'network_timeout',
            message: 'R2 保存请求超时',
            outcomeUnknown: true,
          })
        },
      })

    await waitFor(() => {
      expect(screen.getByLabelText('Bucket 名称')).toHaveValue('jm-backups')
    })

    // 1. 脏改后尝试导航离页 -> 被 useUnsavedGuard 拦截弹出三选一确认框，点击「继续编辑」保留草稿
    const bucketInput = screen.getByLabelText(
      'Bucket 名称',
    ) as HTMLInputElement
    fireEvent.change(bucketInput, { target: { value: 'jm-backups-dirty' } })

    act(() => {
      void router.navigate({ to: '/storage' })
    })
    const leaveDialog = await screen.findByRole('dialog')
    expect(
      within(leaveDialog).getByText('远端 R2 备份配置存在未保存更改'),
    ).toBeInTheDocument()
    fireEvent.click(within(leaveDialog).getByRole('button', { name: '继续编辑' }))

    await waitFor(() => {
      expect(screen.queryByRole('dialog')).toBeNull()
    })
    expect(bucketInput.value).toBe('jm-backups-dirty')

    // 2. 点击保存遇到 outcomeUnknown -> 显示持久告警且锁定保存按钮，点击「刷新核对最新配置」重新拉取
    const dirtyBar = document.querySelector(
      '[data-slot="dirty-save-bar"]',
    ) as HTMLElement
    fireEvent.click(
      within(dirtyBar).getByRole('button', { name: '保存备份配置' }),
    )

    const unknownBanner = (await waitFor(() => {
      const el = document.querySelector(
        '[data-slot="backup-r2-outcome-unknown"]',
      )
      expect(el).not.toBeNull()
      return el
    })) as HTMLElement
    expect(updateBackupSettingsMock).toHaveBeenCalledTimes(1)
    expect(
      within(dirtyBar).getByRole('button', { name: '保存备份配置' }),
    ).toBeDisabled()

    const reloadCountBefore = getBackupSettingsMock.mock.calls.length
    fireEvent.click(
      within(unknownBanner).getByRole('button', { name: '刷新核对最新配置' }),
    )
    await waitFor(() => {
      expect(getBackupSettingsMock.mock.calls.length).toBeGreaterThan(
        reloadCountBefore,
      )
      expect(
        document.querySelector('[data-slot="backup-r2-outcome-unknown"]'),
      ).toBeNull()
    })
  })

  it('R2 刷新配置：无改动时同步更新草稿不产生假脏改，有脏改时弹二次确认防静默升级 generation', async () => {
    let remoteSnapshot: BackupSettingsSnapshot = {
      generation: 4,
      config: { ...DEFAULT_BACKUP_SETTINGS.config },
    }
    renderBackupsWorkspace({
      getBackupSettings: async () => remoteSnapshot,
    })

    await waitFor(() => {
      expect(screen.getByLabelText('Bucket 名称')).toHaveValue('jm-backups')
    })

    // 1. 服务端远端更新到 v7；在无本地草稿状态下点击「刷新配置」必须同步更新输入框且保持干净
    remoteSnapshot = {
      generation: 7,
      config: {
        ...DEFAULT_BACKUP_SETTINGS.config,
        bucket: 'jm-backups-v7',
      },
    }
    fireEvent.click(screen.getByRole('button', { name: '刷新配置' }))
    await waitFor(() => {
      expect(screen.getByLabelText('Bucket 名称')).toHaveValue('jm-backups-v7')
    })
    expect(document.querySelector('[data-slot="dirty-save-bar"]')).toBeNull()

    // 2. 编辑形成脏改后点击「刷新配置」：必须经二次确认拦截，点「继续编辑」绝不覆写本地草稿
    const bucketInput = screen.getByLabelText(
      'Bucket 名称',
    ) as HTMLInputElement
    fireEvent.change(bucketInput, { target: { value: 'jm-backups-local-draft' } })
    remoteSnapshot = {
      generation: 8,
      config: {
        ...DEFAULT_BACKUP_SETTINGS.config,
        bucket: 'jm-backups-v8',
      },
    }

    fireEvent.click(screen.getByRole('button', { name: '刷新配置' }))
    const guardDialog = await screen.findByRole('dialog')
    expect(
      within(guardDialog).getByText('远端 R2 备份配置存在未保存更改'),
    ).toBeInTheDocument()
    fireEvent.click(within(guardDialog).getByRole('button', { name: '继续编辑' }))
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).toBeNull()
    })
    expect(bucketInput.value).toBe('jm-backups-local-draft')
  })
})

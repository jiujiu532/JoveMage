import * as React from 'react'
import {
  AlertTriangle,
  Archive,
  CheckCircle2,
  Download,
  ExternalLink,
  FileArchive,
  FileUp,
  Loader2,
  Lock,
  PlusCircle,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  Upload,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError } from '@/api/http'
import { EmptyState } from '@/components/console/EmptyState'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { PasswordEyeButton } from '@/components/ui/password-eye-button'
import type {
  BackupCreateResult,
  BackupListSnapshot,
  BackupRestoreResult,
  BackupSettingsSnapshot,
  BackupSummaryItem,
  BackupUploadResult,
  StorageInfoSnapshot,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { cn } from '@/lib/utils'
import { BackupR2ConfigSection } from './BackupR2ConfigSection'
import { BackupRestoreDialog } from './BackupRestoreDialog'
import {
  BACKUP_UPLOAD_ACCEPT,
  classifyBackupError,
  clearBackupSecretInputsInDom,
  formatBackendLabel,
  formatBackupBytes,
  formatBackupDateTime,
  formatDomainCountsList,
  formatDomainLabel,
  isRollbackLockReason,
  triggerSafeBlobDownload,
  truncateSha256,
  validateUploadBackupFile,
} from './backupsHelpers'

export interface BackupsWorkspacePageProps {
  onJumpToOperation?: (operationId: string) => void
}

/**
 * C07 备份恢复独立工作区（`/backups`）：
 * - 顶置维护态与回滚锁感知（只读重检，绝不提供自动解锁按钮）；
 * - 分区 1：逻辑备份归档管理（创建与上传明确分离、受保护下载与损坏拦截、严格不推断缺字段、无删除按钮）；
 * - 两步预检与受控恢复弹窗（真实状态机、预检绑定与改密失效、5 类故障精细反馈、成功后清缓存与跨页瞬态）；
 * - 分区 2：远端 R2 定时备份配置（独立 `.dk-dirty-bar`、离页守卫、409 保稿重放、临时密钥清零）。
 */
export function BackupsWorkspacePage({
  onJumpToOperation,
}: BackupsWorkspacePageProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()

  // --- 维护态 / 数据库后端状态 ---
  const [storageInfo, setStorageInfo] =
    React.useState<StorageInfoSnapshot | null>(null)
  const [storageInfoLoading, setStorageInfoLoading] = React.useState(false)
  const [storageInfoError, setStorageInfoError] = React.useState('')

  // --- 归档列表状态 ---
  const [backupList, setBackupList] = React.useState<BackupListSnapshot | null>(
    null,
  )
  const [listLoading, setListLoading] = React.useState(false)
  const [listError, setListError] = React.useState('')

  // --- 远端 R2 备份配置快照 ---
  const [backupSettings, setBackupSettings] =
    React.useState<BackupSettingsSnapshot | null>(null)
  const [settingsLoading, setSettingsLoading] = React.useState(false)
  const [settingsError, setSettingsError] = React.useState('')
  const [settingsResetToken, setSettingsResetToken] = React.useState(0)

  // --- 创建新备份表单瞬态（口令绝不落盘、绝不缓存） ---
  const [includeImages, setIncludeImages] = React.useState(false)
  const [encryptCreate, setEncryptCreate] = React.useState(false)
  const [createPassphrase, setCreatePassphrase] = React.useState('')
  const [createConfirmPassphrase, setCreateConfirmPassphrase] =
    React.useState('')
  const [createPassRevealed, setCreatePassRevealed] = React.useState(false)
  const [createConfirmRevealed, setCreateConfirmRevealed] =
    React.useState(false)
  const [creating, setCreating] = React.useState(false)
  const [createError, setCreateError] = React.useState('')
  const [createOutcomeUnknown, setCreateOutcomeUnknown] = React.useState('')
  const [lastCreateResult, setLastCreateResult] =
    React.useState<BackupCreateResult | null>(null)

  // --- 上传归档独立状态（.dk-dropzone + sr-only input） ---
  const [uploading, setUploading] = React.useState(false)
  const [draggingFile, setDraggingFile] = React.useState(false)
  const [uploadError, setUploadError] = React.useState('')
  const [uploadOutcomeUnknown, setUploadOutcomeUnknown] = React.useState('')
  const [lastUploadResult, setLastUploadResult] =
    React.useState<BackupUploadResult | null>(null)

  // --- 受保护下载状态 ---
  const [downloadingKey, setDownloadingKey] = React.useState('')
  const [downloadError, setDownloadError] = React.useState('')

  // --- 两步预检与受控恢复弹窗 & 最近一次恢复结果 ---
  const [restoreTarget, setRestoreTarget] =
    React.useState<BackupSummaryItem | null>(null)
  const [restoreDialogOpen, setRestoreDialogOpen] = React.useState(false)
  const [lastRestoreResult, setLastRestoreResult] =
    React.useState<BackupRestoreResult | null>(null)

  const mountedRef = React.useRef(true)
  const sessionEpochRef = React.useRef(session.sessionEpoch)
  const storageAbortRef = React.useRef<AbortController | null>(null)
  const listAbortRef = React.useRef<AbortController | null>(null)
  const settingsAbortRef = React.useRef<AbortController | null>(null)
  const createAbortRef = React.useRef<AbortController | null>(null)
  const uploadAbortRef = React.useRef<AbortController | null>(null)
  const downloadAbortRef = React.useRef<AbortController | null>(null)
  const uploadInputRef = React.useRef<HTMLInputElement | null>(null)
  const dragDepthRef = React.useRef(0)

  React.useLayoutEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
  })

  const wipeCreateSecrets = React.useCallback(() => {
    clearBackupSecretInputsInDom('create')
    if (mountedRef.current) {
      setCreatePassphrase('')
      setCreateConfirmPassphrase('')
      setCreatePassRevealed(false)
      setCreateConfirmRevealed(false)
    }
  }, [])

  const loadStorageInfo = React.useCallback(async () => {
    if (
      !auth.getSession().authenticated ||
      typeof dataSource.getStorageInfo !== 'function'
    ) {
      return null
    }
    const startEpoch = sessionEpochRef.current
    storageAbortRef.current?.abort()
    const controller = new AbortController()
    storageAbortRef.current = controller
    setStorageInfoLoading(true)
    setStorageInfoError('')
    try {
      const info = await dataSource.getStorageInfo(controller.signal)
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return null
      }
      setStorageInfo(info)
      return info
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return null
      }
      setStorageInfoError(
        classifyBackupError(err, '读取系统维护与存储状态失败。').message,
      )
      return null
    } finally {
      if (storageAbortRef.current === controller) {
        storageAbortRef.current = null
      }
      if (mountedRef.current) {
        setStorageInfoLoading(false)
      }
    }
  }, [auth, dataSource])

  const loadBackups = React.useCallback(async () => {
    if (
      !auth.getSession().authenticated ||
      typeof dataSource.listBackups !== 'function'
    ) {
      return null
    }
    const startEpoch = sessionEpochRef.current
    listAbortRef.current?.abort()
    const controller = new AbortController()
    listAbortRef.current = controller
    setListLoading(true)
    setListError('')
    try {
      const snapshot = await dataSource.listBackups(controller.signal)
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return null
      }
      setBackupList(snapshot)
      return snapshot
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return null
      }
      const msg = classifyBackupError(
        err,
        '读取备份归档列表失败，请稍后重试。',
      ).message
      setListError(msg)
      return null
    } finally {
      if (listAbortRef.current === controller) {
        listAbortRef.current = null
      }
      if (mountedRef.current) {
        setListLoading(false)
      }
    }
  }, [auth, dataSource])

  const loadBackupSettings = React.useCallback(
    async (options?: { resetChildDraft?: boolean }) => {
      if (
        !auth.getSession().authenticated ||
        typeof dataSource.getBackupSettings !== 'function'
      ) {
        return null
      }
      const startEpoch = sessionEpochRef.current
      settingsAbortRef.current?.abort()
      const controller = new AbortController()
      settingsAbortRef.current = controller
      setSettingsLoading(true)
      setSettingsError('')
      try {
        const snapshot = await dataSource.getBackupSettings(controller.signal)
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current
        ) {
          return null
        }
        setBackupSettings(snapshot)
        if (options?.resetChildDraft) {
          setSettingsResetToken((prev) => prev + 1)
        }
        return snapshot
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          startEpoch !== sessionEpochRef.current
        ) {
          return null
        }
        setSettingsError(
          classifyBackupError(err, '读取远端 R2 备份配置失败，请稍后重试。')
            .message,
        )
        return null
      } finally {
        if (settingsAbortRef.current === controller) {
          settingsAbortRef.current = null
        }
        if (mountedRef.current) {
          setSettingsLoading(false)
        }
      }
    },
    [auth, dataSource],
  )

  // 挂载时并行加载归档列表、远端 R2 配置与系统维护状态
  React.useEffect(() => {
    if (!session.authenticated) return
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      void Promise.allSettled([
        loadBackups(),
        loadBackupSettings({ resetChildDraft: true }),
        loadStorageInfo(),
      ])
    })
    return () => {
      cancelled = true
    }
  }, [
    session.authenticated,
    session.sessionEpoch,
    loadBackups,
    loadBackupSettings,
    loadStorageInfo,
  ])

  // 监听 pagehide、强制导航旁路、会话换代与卸载，立即清零所有创建口令并中止在途请求
  React.useEffect(() => {
    mountedRef.current = true
    const abortAll = () => {
      storageAbortRef.current?.abort()
      storageAbortRef.current = null
      listAbortRef.current?.abort()
      listAbortRef.current = null
      settingsAbortRef.current?.abort()
      settingsAbortRef.current = null
      createAbortRef.current?.abort()
      createAbortRef.current = null
      uploadAbortRef.current?.abort()
      uploadAbortRef.current = null
      downloadAbortRef.current?.abort()
      downloadAbortRef.current = null
    }

    const handlePageHide = () => {
      clearBackupSecretInputsInDom('all')
      wipeCreateSecrets()
    }
    window.addEventListener('pagehide', handlePageHide)

    const unsubBypass = onForcedNavigationBypass(() => {
      clearBackupSecretInputsInDom('all')
      wipeCreateSecrets()
    })

    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        abortAll()
        clearBackupSecretInputsInDom('all')
        if (mountedRef.current) {
          setStorageInfo(null)
          setBackupList(null)
          setBackupSettings(null)
          setCreatePassphrase('')
          setCreateConfirmPassphrase('')
          setCreatePassRevealed(false)
          setCreateConfirmRevealed(false)
          setLastCreateResult(null)
          setLastUploadResult(null)
          setLastRestoreResult(null)
          setRestoreTarget(null)
          setRestoreDialogOpen(false)
          setCreateError('')
          setCreateOutcomeUnknown('')
          setUploadError('')
          setUploadOutcomeUnknown('')
          setDownloadError('')
          setDownloadingKey('')
          setCreating(false)
          setUploading(false)
        }
      }
    })

    return () => {
      mountedRef.current = false
      window.removeEventListener('pagehide', handlePageHide)
      unsubBypass()
      unsubAuth()
      abortAll()
      clearBackupSecretInputsInDom('all')
    }
  }, [auth, wipeCreateSecrets])

  const maintenanceLocked = storageInfo?.maintenance === true
  const maintenanceReason = storageInfo?.maintenanceReason ?? null
  const isRollbackLock =
    maintenanceLocked && isRollbackLockReason(maintenanceReason)

  // --- 创建新备份 ---
  const handleToggleEncryptCreate = (checked: boolean) => {
    setEncryptCreate(checked)
    setCreateError('')
    setCreateOutcomeUnknown('')
    if (!checked) {
      wipeCreateSecrets()
    }
  }

  const handleCreateBackup = async (event: React.FormEvent) => {
    event.preventDefault()
    if (
      creating ||
      maintenanceLocked ||
      createOutcomeUnknown !== '' ||
      typeof dataSource.createBackup !== 'function'
    ) {
      return
    }
    setCreateError('')
    setCreateOutcomeUnknown('')

    if (encryptCreate) {
      if (!createPassphrase.trim()) {
        setCreateError('开启密码加密时必须填写非空备份密码。')
        return
      }
      if (createPassphrase !== createConfirmPassphrase) {
        setCreateError('两次输入的备份密码不一致，请核对后重试。')
        return
      }
    }

    const startEpoch = sessionEpochRef.current
    createAbortRef.current?.abort()
    const controller = new AbortController()
    createAbortRef.current = controller
    setCreating(true)

    try {
      const result = await dataSource.createBackup(
        {
          includeImages,
          encrypt: encryptCreate,
          ...(encryptCreate
            ? {
                passphrase: createPassphrase,
                confirmPassphrase: createConfirmPassphrase,
              }
            : {}),
        },
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      // 提交成功后立即清空临时加密密码（内存 + DOM）
      wipeCreateSecrets()
      setLastCreateResult(result)
      setCreateError('')
      toast.success(
        `备份归档已创建：${result.item.fileName || result.item.id}`,
      )
      void loadBackups()
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      const classified = classifyBackupError(
        err,
        '创建逻辑备份归档失败，请稍后重试。',
      )
      if (classified.outcomeUnknown) {
        wipeCreateSecrets()
        setCreateOutcomeUnknown(
          '创建备份请求超时或连接中断，结果未知且未自动重试；请先刷新归档列表核实是否已生成新归档。',
        )
        toast.error('创建备份结果未知，已阻止自动重试，请刷新列表核实')
        return
      }
      if (classified.kind === 'maintenance_mode') {
        void loadStorageInfo()
      }
      setCreateError(classified.message)
      toast.error(classified.message)
    } finally {
      if (createAbortRef.current === controller) {
        createAbortRef.current = null
      }
      if (mountedRef.current) {
        setCreating(false)
      }
    }
  }

  // --- 上传归档（独立分栏，.dk-dropzone + sr-only input） ---
  const processSelectedUploadFile = async (file: File | null | undefined) => {
    if (uploading || typeof dataSource.uploadBackup !== 'function') return
    setUploadError('')
    setUploadOutcomeUnknown('')

    const check = validateUploadBackupFile(file)
    if (!check.valid) {
      setUploadError(check.message)
      toast.error(check.message)
      return
    }
    if (!file) return

    const startEpoch = sessionEpochRef.current
    uploadAbortRef.current?.abort()
    const controller = new AbortController()
    uploadAbortRef.current = controller
    setUploading(true)

    try {
      const result = await dataSource.uploadBackup(file, controller.signal)
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setLastUploadResult(result)
      setUploadError('')
      toast.success(
        `备份归档已上传：${result.item.fileName || result.item.id}`,
      )
      void loadBackups()
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      const classified = classifyBackupError(
        err,
        '上传备份归档失败，请确认文件为合法的 jovemage-v3 归档。',
      )
      if (classified.outcomeUnknown) {
        setUploadOutcomeUnknown(
          '上传备份请求超时或连接中断，结果未知且未自动重试；请先刷新归档列表核实是否已落盘。',
        )
        toast.error('上传归档结果未知，已阻止自动重试，请刷新列表核实')
        return
      }
      setUploadError(classified.message)
      toast.error(classified.message)
    } finally {
      if (uploadAbortRef.current === controller) {
        uploadAbortRef.current = null
      }
      if (mountedRef.current) {
        setUploading(false)
      }
    }
  }

  const openUploadFilePicker = () => {
    if (uploading) return
    uploadInputRef.current?.click()
  }

  const handleDropzoneKeyDown = (
    event: React.KeyboardEvent<HTMLDivElement>,
  ) => {
    if (uploading || event.nativeEvent.isComposing || event.keyCode === 229) {
      return
    }
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault()
      openUploadFilePicker()
    }
  }

  const handleUploadInputChange = (
    event: React.ChangeEvent<HTMLInputElement>,
  ) => {
    const file = event.target.files?.[0] ?? null
    // 重置 value，允许再次选择同名文件
    event.target.value = ''
    if (file) {
      void processSelectedUploadFile(file)
    }
  }

  const handleDropzoneDragEnter = (
    event: React.DragEvent<HTMLDivElement>,
  ) => {
    event.preventDefault()
    if (uploading) return
    dragDepthRef.current += 1
    setDraggingFile(true)
  }

  const handleDropzoneDragOver = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    if (!uploading && !draggingFile) {
      setDraggingFile(true)
    }
  }

  const handleDropzoneDragLeave = (
    event: React.DragEvent<HTMLDivElement>,
  ) => {
    event.preventDefault()
    dragDepthRef.current = Math.max(0, dragDepthRef.current - 1)
    if (dragDepthRef.current === 0) {
      setDraggingFile(false)
    }
  }

  const handleDropzoneDrop = (event: React.DragEvent<HTMLDivElement>) => {
    event.preventDefault()
    dragDepthRef.current = 0
    setDraggingFile(false)
    if (uploading) return
    const file = event.dataTransfer.files?.[0] ?? null
    if (file) {
      void processSelectedUploadFile(file)
    }
  }

  // --- 受保护二进制下载 ---
  const handleDownloadArchive = async (item: BackupSummaryItem) => {
    const targetId = item.fileName || item.id
    if (
      !targetId ||
      downloadingKey !== '' ||
      typeof dataSource.downloadBackup !== 'function'
    ) {
      return
    }
    const startEpoch = sessionEpochRef.current
    downloadAbortRef.current?.abort()
    const controller = new AbortController()
    downloadAbortRef.current = controller
    setDownloadingKey(targetId)
    setDownloadError('')

    try {
      const result = await dataSource.downloadBackup(
        targetId,
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      triggerSafeBlobDownload(result)
      toast.success(`已开始下载归档：${result.fileName}`)
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      const classified = classifyBackupError(
        err,
        '下载备份归档失败或返回了非归档错误响应，已阻止保存损坏文件。',
      )
      setDownloadError(classified.message)
      toast.error(classified.message)
    } finally {
      if (downloadAbortRef.current === controller) {
        downloadAbortRef.current = null
      }
      if (mountedRef.current) {
        setDownloadingKey('')
      }
    }
  }

  // --- 打开两步预检与恢复弹窗 ---
  const handleOpenRestoreDialog = (item: BackupSummaryItem) => {
    setRestoreTarget(item)
    setRestoreDialogOpen(true)
  }

  // --- 恢复成功 / 维护态变化回调 ---
  const handleRestoreSuccess = (result: BackupRestoreResult) => {
    // 同步清理恢复前旧代次残留的创建/上传回执、报错及临时密码，避免旧代次 J14 失配或旧草稿拦截离页
    wipeCreateSecrets()
    setLastCreateResult(null)
    setLastUploadResult(null)
    setCreateError('')
    setUploadError('')
    setDownloadError('')
    setCreateOutcomeUnknown('')
    setUploadOutcomeUnknown('')
    setLastRestoreResult(result)
    setRestoreTarget(null)
    setRestoreDialogOpen(false)
    setSettingsResetToken((n) => n + 1)
    // 恢复完成后重新拉取全部 3 路权威数据
    void Promise.allSettled([
      loadBackups(),
      loadBackupSettings({ resetChildDraft: true }),
      loadStorageInfo(),
    ])
  }

  const handleMaintenancePossiblyChanged = React.useCallback(() => {
    void Promise.allSettled([loadStorageInfo(), loadBackups()])
  }, [loadBackups, loadStorageInfo])

  const handleRefreshAfterCreateOrUploadUnknown = async () => {
    const res = await loadBackups()
    if (res && mountedRef.current) {
      setCreateOutcomeUnknown('')
      setUploadOutcomeUnknown('')
      toast.info('已刷新归档列表，请核对最新归档记录')
    }
  }

  const showListSkeleton = useDelayedLoading(
    listLoading && backupList === null,
    150,
  )
  const items = backupList?.items ?? []

  const lastRestoreCounts = React.useMemo(
    () => formatDomainCountsList(lastRestoreResult?.restoredCounts),
    [lastRestoreResult],
  )
  const lastRestoreSourceLabel = formatBackendLabel(
    lastRestoreResult?.sourceBackend,
  )
  const lastRestoreTargetLabel = formatBackendLabel(
    lastRestoreResult?.targetBackend,
  )
  const storageBackendLabel = formatBackendLabel(storageInfo?.backendType)

  return (
    <div
      data-slot="backups-workspace-page"
      className="w-full max-w-[1040px] space-y-5 pb-24"
    >
      {/* ================================================================== */}
      {/* 0. 顶置维护态与回滚锁告警（最高优先级；绝不提供自动解锁按钮）        */}
      {/* ================================================================== */}
      {maintenanceLocked && (
        <section
          role="alert"
          aria-label="系统维护模式与操作边界"
          data-slot="backup-maintenance-banner"
          data-rollback-lock={isRollbackLock ? 'true' : 'false'}
          className={cn(
            'space-y-3 rounded-xl border px-5 py-4 shadow-[var(--shadow-sm)]',
            isRollbackLock
              ? 'border-[var(--status-abnormal)] bg-[var(--status-abnormal-bg)]/75'
              : 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60',
          )}
        >
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div className="flex min-w-0 flex-1 items-start gap-3">
              <span
                aria-hidden="true"
                className={cn(
                  'mt-0.5 grid size-8 shrink-0 place-items-center rounded-lg',
                  isRollbackLock
                    ? 'bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]'
                    : 'bg-[var(--status-limited-bg)] text-[var(--status-limited)]',
                )}
              >
                <ShieldAlert className="size-4" strokeWidth={1.75} />
              </span>
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <h2 className="text-[14.5px] font-semibold text-[var(--foreground)]">
                    {isRollbackLock
                      ? '回滚失败维护锁 · 需使用安全快照恢复或人工介入，严禁自动解锁'
                      : '系统当前处于维护模式'}
                  </h2>
                  <Badge variant={isRollbackLock ? 'abnormal' : 'limited'}>
                    {isRollbackLock ? '回滚失败维护锁' : '维护模式'}
                  </Badge>
                  {storageBackendLabel && (
                    <Badge variant="neutral">
                      {storageBackendLabel}
                      {storageInfo?.schemaVersion !== null &&
                      storageInfo?.schemaVersion !== undefined
                        ? ` · Schema v${storageInfo.schemaVersion}`
                        : ''}
                    </Badge>
                  )}
                </div>
                {maintenanceReason && (
                  <p className="break-words text-[12.5px] text-[var(--foreground)]">
                    维护原因：{maintenanceReason}
                  </p>
                )}
              </div>
            </div>

            {/* 仅提供只读刷新维护状态，严禁提供任何“解除维护/自动解锁”按钮 */}
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={storageInfoLoading}
              onClick={() => void loadStorageInfo()}
            >
              <RefreshCw
                className={cn('size-3.5', storageInfoLoading && 'animate-spin')}
                aria-hidden="true"
              />
              <span>刷新维护状态</span>
            </Button>
          </div>

          <div className="grid grid-cols-1 gap-2.5 text-[12px] sm:grid-cols-2 sm:pl-11">
            <div className="rounded-lg border border-[var(--status-normal-border)] bg-[var(--card)]/90 px-3 py-2">
              <p className="font-semibold text-[var(--status-normal)]">
                当前允许操作
              </p>
              <p className="mt-0.5 text-[var(--muted-foreground)]">
                查看归档列表、受保护下载归档、上传归档、预检归档、执行恢复（含使用安全快照回退）
              </p>
            </div>
            <div className="rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--card)]/90 px-3 py-2">
              <p className="font-semibold text-[var(--status-abnormal)]">
                当前已禁止操作
              </p>
              <p className="mt-0.5 text-[var(--muted-foreground)]">
                创建新备份、保存远端 R2 定时配置
              </p>
            </div>
          </div>
        </section>
      )}

      {/* 若非维护态但读取维护状态失败，温和提示可手动重查 */}
      {!maintenanceLocked && storageInfoError && (
        <div
          role="note"
          data-slot="backup-storage-info-error"
          className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-4 py-2.5 text-[12.5px]"
        >
          <span className="text-[var(--foreground)]">
            维护与存储状态暂不可用：{storageInfoError}
          </span>
          <Button
            type="button"
            variant="outline"
            size="xs"
            disabled={storageInfoLoading}
            onClick={() => void loadStorageInfo()}
          >
            <RefreshCw
              className={cn('size-3', storageInfoLoading && 'animate-spin')}
              aria-hidden="true"
            />
            <span>刷新维护状态</span>
          </Button>
        </div>
      )}

      {/* ================================================================== */}
      {/* 1. 最近一次恢复结果摘要卡（含安全快照回退提示与 J14 跳转任务日志）   */}
      {/* ================================================================== */}
      {lastRestoreResult && (
        <section
          aria-label="最近一次恢复结果"
          data-slot="backup-last-restore-card"
          className="space-y-3 rounded-xl border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/40 px-5 py-4 shadow-[var(--shadow-sm)]"
        >
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div className="flex min-w-0 items-start gap-2.5">
              <CheckCircle2
                className="mt-0.5 size-4 shrink-0 text-[var(--status-normal)]"
                aria-hidden="true"
              />
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <h2 className="text-[14px] font-semibold text-[var(--foreground)]">
                    归档{' '}
                    <code className="font-mono-tech break-all">
                      {lastRestoreResult.backupId}
                    </code>{' '}
                    已恢复完成
                  </h2>
                  <Badge
                    variant={
                      lastRestoreResult.wasBlankTarget ? 'info' : 'normal'
                    }
                  >
                    {lastRestoreResult.wasBlankTarget
                      ? '空白实例导入'
                      : '原地覆盖恢复'}
                  </Badge>
                  {lastRestoreResult.formatVersion && (
                    <Badge variant="neutral">
                      {lastRestoreResult.formatVersion}
                    </Badge>
                  )}
                </div>

                <p className="text-[12px] text-[var(--muted-foreground)] num-tabular">
                  {lastRestoreSourceLabel && lastRestoreTargetLabel
                    ? `数据库：${lastRestoreSourceLabel} → ${lastRestoreTargetLabel}`
                    : (lastRestoreSourceLabel ?? lastRestoreTargetLabel ?? '')}
                  {(lastRestoreResult.localImagesAvailable !== null ||
                    lastRestoreResult.localImagesMissing !== null) && (
                    <>
                      {(lastRestoreSourceLabel || lastRestoreTargetLabel) &&
                        ' · '}
                      本地原图：可用{' '}
                      {lastRestoreResult.localImagesAvailable ?? 0} / 缺失{' '}
                      {lastRestoreResult.localImagesMissing ?? 0}
                    </>
                  )}
                </p>
              </div>
            </div>

            {lastRestoreResult.operationId && onJumpToOperation && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() =>
                  onJumpToOperation(lastRestoreResult.operationId!)
                }
              >
                <ExternalLink className="size-3.5" aria-hidden="true" />
                <span>在任务日志中查看此次恢复</span>
              </Button>
            )}
          </div>

          {lastRestoreCounts.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5 pl-6">
              <span className="text-[11.5px] text-[var(--muted-foreground)]">
                已恢复数据域：
              </span>
              {lastRestoreCounts.map((entry) => (
                <Badge
                  key={entry.key}
                  variant="neutral"
                  className="num-tabular"
                >
                  {entry.label} {entry.count}
                </Badge>
              ))}
            </div>
          )}

          {lastRestoreResult.safetySnapshotFile && (
            <div className="rounded-lg border border-[var(--border)] bg-[var(--card)] px-3.5 py-2 text-[12px] text-[var(--foreground)]">
              <span className="font-medium">恢复前安全快照：</span>
              <code className="font-mono-tech break-all">
                {lastRestoreResult.safetySnapshotFile}
              </code>
              <span className="text-[var(--muted-foreground)]">
                （误恢复时可直接使用此快照预检回退）
              </span>
            </div>
          )}
        </section>
      )}

      {/* ================================================================== */}
      {/* 2. 分区 1：逻辑备份归档管理（创建与上传明确分离 + 归档列表）          */}
      {/* ================================================================== */}
      <section
        aria-label="逻辑备份归档管理"
        data-slot="backup-archive-workspace"
        className="space-y-4"
      >
        {/* 2.1 创建新备份 与 上传归档 明确双卡分离 */}
        <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
          {/* 卡片 A：创建新备份 */}
          <section
            aria-label="创建新备份"
            data-slot="backup-create-card"
            className="flex flex-col justify-between rounded-xl border border-[var(--border)] bg-[var(--card)] p-5 shadow-[var(--shadow-sm)]"
          >
            <form onSubmit={handleCreateBackup} className="space-y-4">
              <header className="flex items-start gap-2.5">
                <span
                  aria-hidden="true"
                  className="mt-0.5 grid size-8 shrink-0 place-items-center rounded-lg bg-[var(--primary-soft)] text-[var(--primary-text)]"
                >
                  <PlusCircle className="size-4" strokeWidth={1.75} />
                </span>
                <div className="min-w-0 space-y-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <h2 className="text-[14.5px] font-semibold text-[var(--foreground)]">
                      创建新备份
                    </h2>
                    {backupList?.formatVersion && (
                      <Badge variant="neutral">
                        {backupList.formatVersion}
                      </Badge>
                    )}
                  </div>
                  <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                    导出当前实例业务配置、数据库记录及可选本地原图；不含数据库连接串、实例标识与管理员会话。
                  </p>
                </div>
              </header>

              <div className="space-y-2.5">
                <label
                  htmlFor="backup-create-include-images"
                  className={cn(
                    'flex cursor-pointer items-start gap-2.5 rounded-lg border px-3 py-2.5 transition-colors',
                    includeImages
                      ? 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/45'
                      : 'border-[var(--border)] bg-[var(--canvas)]/55 hover:bg-[var(--hover)]',
                    (creating || maintenanceLocked) &&
                      'cursor-not-allowed opacity-60',
                  )}
                >
                  <Checkbox
                    id="backup-create-include-images"
                    checked={includeImages}
                    disabled={creating || maintenanceLocked}
                    onCheckedChange={(state) =>
                      setIncludeImages(state === true)
                    }
                    className="mt-0.5"
                  />
                  <span className="min-w-0 space-y-0.5">
                    <span className="block text-[13px] font-medium text-[var(--foreground)]">
                      包含本地原图（完整备份）
                    </span>
                    <span className="block text-[11.5px] text-[var(--muted-foreground)]">
                      同时打包本地暂存/正式原图文件；不勾选时仅导出数据库与业务配置。
                    </span>
                  </span>
                </label>

                <label
                  htmlFor="backup-create-encrypt"
                  className={cn(
                    'flex cursor-pointer items-start gap-2.5 rounded-lg border px-3 py-2.5 transition-colors',
                    encryptCreate
                      ? 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/45'
                      : 'border-[var(--border)] bg-[var(--canvas)]/55 hover:bg-[var(--hover)]',
                    (creating || maintenanceLocked) &&
                      'cursor-not-allowed opacity-60',
                  )}
                >
                  <Checkbox
                    id="backup-create-encrypt"
                    checked={encryptCreate}
                    disabled={creating || maintenanceLocked}
                    onCheckedChange={(state) =>
                      handleToggleEncryptCreate(state === true)
                    }
                    className="mt-0.5"
                  />
                  <span className="min-w-0 space-y-0.5">
                    <span className="block text-[13px] font-medium text-[var(--foreground)]">
                      使用独立密码流式加密（age）
                    </span>
                    <span className="block text-[11.5px] text-[var(--muted-foreground)]">
                      生成 <code className="font-mono-tech">.zip.age</code>{' '}
                      加密归档，跨机传输或离线保存更安全。
                    </span>
                  </span>
                </label>
              </div>

              {!encryptCreate ? (
                <p
                  role="note"
                  className="rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-3 py-2 text-[12px] leading-relaxed text-[var(--foreground)]"
                >
                  安全提示：备份包含上游账号凭据、应用 API Key 与代理密码等敏感内容；如需跨机迁移或外传，建议开启密码加密。
                </p>
              ) : (
                <div className="space-y-3 rounded-lg border border-[var(--border)] bg-[var(--canvas)]/55 p-3.5">
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <div className="space-y-1.5">
                      <label
                        htmlFor="backup-create-passphrase"
                        className="block text-[12.5px] font-medium text-[var(--foreground)]"
                      >
                        备份密码
                      </label>
                      <div className="relative">
                        <Input
                          id="backup-create-passphrase"
                          type={createPassRevealed ? 'text' : 'password'}
                          autoComplete="new-password"
                          data-backup-secret="create"
                          value={createPassphrase}
                          disabled={creating || maintenanceLocked}
                          placeholder="输入独立备份密码"
                          className="pr-10"
                          onChange={(e) => {
                            setCreatePassphrase(e.target.value)
                            setCreateError('')
                          }}
                        />
                        <PasswordEyeButton
                          revealed={createPassRevealed}
                          disabled={creating || maintenanceLocked}
                          showLabel="显示备份密码"
                          hideLabel="隐藏备份密码"
                          onToggle={() =>
                            setCreatePassRevealed((prev) => !prev)
                          }
                          className="absolute right-1.5 top-1/2 -translate-y-1/2"
                        />
                      </div>
                    </div>

                    <div className="space-y-1.5">
                      <label
                        htmlFor="backup-create-confirm-passphrase"
                        className="block text-[12.5px] font-medium text-[var(--foreground)]"
                      >
                        确认备份密码
                      </label>
                      <div className="relative">
                        <Input
                          id="backup-create-confirm-passphrase"
                          type={createConfirmRevealed ? 'text' : 'password'}
                          autoComplete="new-password"
                          data-backup-secret="create"
                          value={createConfirmPassphrase}
                          disabled={creating || maintenanceLocked}
                          placeholder="再次输入备份密码"
                          className="pr-10"
                          onChange={(e) => {
                            setCreateConfirmPassphrase(e.target.value)
                            setCreateError('')
                          }}
                        />
                        <PasswordEyeButton
                          revealed={createConfirmRevealed}
                          disabled={creating || maintenanceLocked}
                          showLabel="显示确认备份密码"
                          hideLabel="隐藏确认备份密码"
                          onToggle={() =>
                            setCreateConfirmRevealed((prev) => !prev)
                          }
                          className="absolute right-1.5 top-1/2 -translate-y-1/2"
                        />
                      </div>
                    </div>
                  </div>
                  <p className="text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
                    独立密码仅在本次打包时使用，系统绝不保存、记录或提供找回；提交完成或离开页面将立即清零。
                  </p>
                </div>
              )}

              {createError && (
                <div
                  role="alert"
                  data-slot="backup-create-error"
                  className="rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-3 py-2 text-[12px] text-[var(--foreground)]"
                >
                  {createError}
                </div>
              )}

              {createOutcomeUnknown && (
                <div
                  role="alert"
                  data-slot="backup-create-outcome-unknown"
                  className="space-y-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60 px-3 py-2.5 text-[12px]"
                >
                  <p className="font-medium text-[var(--foreground)]">
                    {createOutcomeUnknown}
                  </p>
                  <Button
                    type="button"
                    variant="outline"
                    size="xs"
                    onClick={() => void handleRefreshAfterCreateOrUploadUnknown()}
                  >
                    <RefreshCw className="size-3" aria-hidden="true" />
                    <span>刷新列表核实</span>
                  </Button>
                </div>
              )}

              {lastCreateResult && !createError && !createOutcomeUnknown && (
                <div
                  role="status"
                  data-slot="backup-create-success"
                  className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/50 px-3 py-2 text-[12px]"
                >
                  <span className="min-w-0 truncate text-[var(--foreground)]">
                    已创建归档：
                    <code className="font-mono-tech">
                      {lastCreateResult.item.fileName ||
                        lastCreateResult.item.id}
                    </code>
                  </span>
                  {lastCreateResult.operationId && onJumpToOperation && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="xs"
                      onClick={() =>
                        onJumpToOperation(lastCreateResult.operationId!)
                      }
                    >
                      <ExternalLink className="size-3" aria-hidden="true" />
                      <span>查看操作记录</span>
                    </Button>
                  )}
                </div>
              )}

              <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                {maintenanceLocked ? (
                  <span className="inline-flex items-center gap-1 text-[12px] text-[var(--status-abnormal)]">
                    <Lock className="size-3.5" aria-hidden="true" />
                    <span>维护模式下已禁止创建新备份</span>
                  </span>
                ) : (
                  <span className="text-[11.5px] text-[var(--subtle-foreground)]">
                    生成后存放于实例私有备份目录
                  </span>
                )}
                <Button
                  type="submit"
                  variant="primary"
                  size="sm"
                  disabled={
                    creating ||
                    maintenanceLocked ||
                    createOutcomeUnknown !== '' ||
                    typeof dataSource.createBackup !== 'function'
                  }
                  aria-busy={creating || undefined}
                >
                  {creating && (
                    <Loader2
                      className="size-3.5 animate-spin"
                      aria-hidden="true"
                    />
                  )}
                  <span>{creating ? '正在打包归档…' : '创建逻辑备份'}</span>
                </Button>
              </div>
            </form>
          </section>

          {/* 卡片 B：上传归档（独立意图，.dk-dropzone + sr-only input） */}
          <section
            aria-label="上传归档"
            data-slot="backup-upload-card"
            className="flex flex-col justify-between gap-4 rounded-xl border border-[var(--border)] bg-[var(--card)] p-5 shadow-[var(--shadow-sm)]"
          >
            <div className="space-y-4">
              <header className="flex items-start gap-2.5">
                <span
                  aria-hidden="true"
                  className="mt-0.5 grid size-8 shrink-0 place-items-center rounded-lg bg-[var(--elevated)] text-[var(--foreground)]"
                >
                  <FileUp className="size-4" strokeWidth={1.75} />
                </span>
                <div className="min-w-0 space-y-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <h2 className="text-[14.5px] font-semibold text-[var(--foreground)]">
                      上传归档
                    </h2>
                    <Badge variant="neutral">上限 512 MiB</Badge>
                  </div>
                  <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                    导入来自其他同版本实例的逻辑归档文件（仅上传入库，绝不自动覆盖恢复；维护态下仍允许上传以供恢复）。
                  </p>
                </div>
              </header>

              {/* DawmUI .dk-dropzone 拖拽与键盘可达投放区 */}
              <div
                role="button"
                tabIndex={uploading ? -1 : 0}
                aria-disabled={uploading || undefined}
                aria-label="点击或拖拽上传逻辑备份归档文件（支持 .zip、.age、.zip.age，按 Enter 或 Space 选择文件）"
                data-slot="backup-upload-dropzone"
                data-dragging={draggingFile ? 'true' : 'false'}
                onClick={openUploadFilePicker}
                onKeyDown={handleDropzoneKeyDown}
                onDragEnter={handleDropzoneDragEnter}
                onDragOver={handleDropzoneDragOver}
                onDragLeave={handleDropzoneDragLeave}
                onDrop={handleDropzoneDrop}
                className={cn(
                  'dk-dropzone flex min-h-[146px] flex-col items-center justify-center gap-2 rounded-xl border border-dashed px-4 py-6 text-center transition-colors outline-none',
                  'focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]',
                  uploading
                    ? 'cursor-not-allowed border-[var(--border)] bg-[var(--canvas)]/45 opacity-65'
                    : draggingFile
                      ? 'cursor-pointer border-[var(--primary)] bg-[var(--primary-soft)]/55'
                      : 'cursor-pointer border-[var(--border-strong)] bg-[var(--canvas)]/55 hover:border-[var(--primary)] hover:bg-[var(--canvas)]',
                )}
              >
                <span
                  aria-hidden="true"
                  className="grid size-10 place-items-center rounded-full bg-[var(--elevated)] text-[var(--foreground)]"
                >
                  {uploading ? (
                    <Loader2 className="size-4 animate-spin text-[var(--primary)]" />
                  ) : (
                    <Upload className="size-4" strokeWidth={1.75} />
                  )}
                </span>
                <div className="space-y-1">
                  <p className="text-[13px] font-medium text-[var(--foreground)]">
                    {uploading
                      ? '正在流式上传归档文件，请勿重复提交…'
                      : '点击选择或将归档文件拖拽到此处'}
                  </p>
                  <p className="text-[11.5px] text-[var(--muted-foreground)]">
                    支持{' '}
                    <code className="font-mono-tech text-[var(--foreground)]">
                      .zip
                    </code>{' '}
                    /{' '}
                    <code className="font-mono-tech text-[var(--foreground)]">
                      .zip.age
                    </code>{' '}
                    · 单个文件须非空且 ≤ 512 MiB
                  </p>
                </div>
              </div>

              <input
                ref={uploadInputRef}
                type="file"
                accept={BACKUP_UPLOAD_ACCEPT}
                disabled={uploading}
                aria-label="选择要上传的备份归档文件"
                data-testid="backup-upload-input"
                className="sr-only"
                onChange={handleUploadInputChange}
              />

              {uploadError && (
                <div
                  role="alert"
                  data-slot="backup-upload-error"
                  className="rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-3 py-2 text-[12px] text-[var(--foreground)]"
                >
                  {uploadError}
                </div>
              )}

              {uploadOutcomeUnknown && (
                <div
                  role="alert"
                  data-slot="backup-upload-outcome-unknown"
                  className="space-y-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60 px-3 py-2.5 text-[12px]"
                >
                  <p className="font-medium text-[var(--foreground)]">
                    {uploadOutcomeUnknown}
                  </p>
                  <Button
                    type="button"
                    variant="outline"
                    size="xs"
                    onClick={() => void handleRefreshAfterCreateOrUploadUnknown()}
                  >
                    <RefreshCw className="size-3" aria-hidden="true" />
                    <span>刷新列表核实</span>
                  </Button>
                </div>
              )}

              {lastUploadResult && !uploadError && !uploadOutcomeUnknown && (
                <div
                  role="status"
                  data-slot="backup-upload-result"
                  className="space-y-2.5 rounded-lg border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/50 px-3.5 py-3 text-[12px]"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="min-w-0">
                      <p className="font-medium text-[var(--foreground)]">
                        上传完成：
                        <code className="font-mono-tech break-all">
                          {lastUploadResult.item.fileName ||
                            lastUploadResult.item.id}
                        </code>
                      </p>
                      <p className="mt-0.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                        {formatBackupBytes(lastUploadResult.item.sizeBytes)} ·{' '}
                        {lastUploadResult.item.encrypted ? '已加密' : '明文'}
                        （未自动恢复，需经预检与人工确认）
                      </p>
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      type="button"
                      variant="secondary"
                      size="xs"
                      onClick={() =>
                        handleOpenRestoreDialog(lastUploadResult.item)
                      }
                    >
                      <ShieldCheck className="size-3.5" aria-hidden="true" />
                      <span>立即预检此归档</span>
                    </Button>
                    {lastUploadResult.operationId && onJumpToOperation && (
                      <Button
                        type="button"
                        variant="ghost"
                        size="xs"
                        onClick={() =>
                          onJumpToOperation(lastUploadResult.operationId!)
                        }
                      >
                        <ExternalLink className="size-3" aria-hidden="true" />
                        <span>查看上传记录</span>
                      </Button>
                    )}
                  </div>
                </div>
              )}
            </div>
          </section>
        </div>

        {/* 2.2 归档列表（只呈现真实返回字段；严禁删除按钮） */}
        <section
          aria-label="归档列表"
          data-slot="backup-archive-list"
          className="rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]"
        >
          <header className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border)] px-5 py-3.5">
            <div className="flex min-w-0 items-center gap-2.5">
              <span
                aria-hidden="true"
                className="grid size-8 shrink-0 place-items-center rounded-lg bg-[var(--elevated)] text-[var(--foreground)]"
              >
                <Archive className="size-4" strokeWidth={1.75} />
              </span>
              <div className="min-w-0">
                <div className="flex flex-wrap items-center gap-2">
                  <h2 className="text-[14.5px] font-semibold text-[var(--foreground)]">
                    逻辑备份归档列表
                  </h2>
                  {backupList && (
                    <Badge variant="neutral" className="num-tabular">
                      共 {backupList.total} 份
                    </Badge>
                  )}
                </div>
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  归档受管理员会话保护，仅支持受保护下载与两步预检恢复，不提供线上删除归档。
                </p>
              </div>
            </div>
            <RefreshIconButton
              fetching={listLoading}
              stale={listError !== '' && backupList !== null}
              label="刷新归档列表"
              onRefresh={() => loadBackups()}
            />
          </header>

          <div className="p-4 sm:px-5">
            {/* 下载错误提示（绝不触发损坏文件保存） */}
            {downloadError && (
              <div
                role="alert"
                data-slot="backup-download-error"
                className="mb-3 flex flex-wrap items-start justify-between gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-3.5 py-2.5 text-[12.5px]"
              >
                <div className="flex min-w-0 items-start gap-2">
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                    aria-hidden="true"
                  />
                  <span className="break-words text-[var(--foreground)]">
                    下载失败：{downloadError}
                  </span>
                </div>
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  onClick={() => setDownloadError('')}
                >
                  知道了
                </Button>
              </div>
            )}

            {/* 列表刷新错误（有缓存时保留旧行并提示） */}
            {listError && (
              <div
                role="alert"
                data-slot="backup-list-error"
                className="mb-3 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-3.5 py-2.5 text-[12.5px]"
              >
                <span className="text-[var(--foreground)]">{listError}</span>
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  disabled={listLoading}
                  onClick={() => void loadBackups()}
                >
                  重新加载
                </Button>
              </div>
            )}

            {showListSkeleton ? (
              <div
                aria-label="正在加载备份归档列表"
                className="space-y-2.5"
              >
                <div className="console-skeleton h-16 rounded-lg" />
                <div className="console-skeleton h-16 rounded-lg" />
              </div>
            ) : items.length === 0 && !listError ? (
              <EmptyState
                variant="table"
                tone="neutral"
                framed={false}
                icon={<FileArchive strokeWidth={1.75} />}
                title="暂无逻辑备份归档"
                description="可在上方创建当前实例的逻辑备份，或上传同版本归档包进行预检与恢复。"
              />
            ) : (
              <ul className="divide-y divide-[var(--border)]/75">
                {items.map((item) => {
                  const rowKey = item.fileName || item.id
                  const backendLabel = formatBackendLabel(item.sourceBackend)
                  const counts = formatDomainCountsList(item.domainCounts)
                  const isDownloading = downloadingKey === rowKey
                  const hasModeLabel =
                    item.includeImages || item.mode !== null
                  const modeLabel =
                    item.includeImages || item.mode === 'full'
                      ? '完整备份'
                      : '仅业务数据'

                  return (
                    <li
                      key={rowKey}
                      data-slot="backup-archive-item"
                      data-backup-id={item.id}
                      className="flex flex-col gap-3 py-3.5 first:pt-1 last:pb-1 sm:flex-row sm:items-center sm:justify-between"
                    >
                      <div className="min-w-0 flex-1 space-y-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="break-all font-mono-tech text-[13px] font-semibold text-[var(--foreground)]">
                            {rowKey}
                          </span>
                          {item.formatVersion && (
                            <Badge variant="neutral">
                              {item.formatVersion}
                            </Badge>
                          )}
                          {hasModeLabel && (
                            <Badge variant="neutral">{modeLabel}</Badge>
                          )}
                          <Badge
                            variant={item.encrypted ? 'primary' : 'neutral'}
                          >
                            {item.encrypted ? '已加密' : '明文'}
                          </Badge>
                          {item.isSafetySnapshot && (
                            <Badge variant="info">安全快照</Badge>
                          )}
                          {backendLabel && (
                            <Badge variant="neutral">{backendLabel}</Badge>
                          )}
                          {item.appVersion && (
                            <Badge variant="neutral">v{item.appVersion}</Badge>
                          )}
                        </div>

                        <p className="text-[12px] text-[var(--muted-foreground)] num-tabular">
                          {formatBackupBytes(item.sizeBytes)}
                          {item.fileCount !== null
                            ? ` · ${item.fileCount} 个条目`
                            : ''}
                          {item.createdAt
                            ? ` · ${formatBackupDateTime(item.createdAt)}`
                            : ''}
                          {item.sha256 ? (
                            <>
                              {' · '}
                              <span
                                title={item.sha256}
                                className="font-mono-tech text-[11.5px]"
                              >
                                SHA-256 {truncateSha256(item.sha256, 16)}
                              </span>
                            </>
                          ) : null}
                        </p>

                        {counts.length > 0 ? (
                          <p className="text-[11.5px] text-[var(--subtle-foreground)] num-tabular">
                            {counts
                              .map((entry) => `${entry.label} ${entry.count}`)
                              .join(' · ')}
                          </p>
                        ) : item.domains.length > 0 ? (
                          <p className="text-[11.5px] text-[var(--subtle-foreground)]">
                            数据域：
                            {item.domains.map(formatDomainLabel).join(' · ')}
                          </p>
                        ) : null}
                      </div>

                      <div className="flex shrink-0 flex-wrap items-center gap-2">
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          disabled={
                            downloadingKey !== '' ||
                            typeof dataSource.downloadBackup !== 'function'
                          }
                          aria-busy={isDownloading || undefined}
                          onClick={() => void handleDownloadArchive(item)}
                        >
                          {isDownloading ? (
                            <Loader2
                              className="size-3.5 animate-spin"
                              aria-hidden="true"
                            />
                          ) : (
                            <Download
                              className="size-3.5"
                              aria-hidden="true"
                            />
                          )}
                          <span>{isDownloading ? '下载中…' : '下载'}</span>
                        </Button>
                        <Button
                          type="button"
                          variant="secondary"
                          size="sm"
                          disabled={
                            typeof dataSource.inspectBackup !== 'function'
                          }
                          onClick={() => handleOpenRestoreDialog(item)}
                        >
                          <ShieldCheck
                            className="size-3.5"
                            aria-hidden="true"
                          />
                          <span>预检与恢复</span>
                        </Button>
                      </div>
                    </li>
                  )
                })}
              </ul>
            )}
          </div>
        </section>
      </section>

      {/* ================================================================== */}
      {/* 3. 分区 2：远端 R2 定时备份配置（独立域、脏改条、离页守卫、409 重放） */}
      {/* ================================================================== */}
      <BackupR2ConfigSection
        snapshot={backupSettings}
        loading={settingsLoading}
        loadError={settingsError}
        resetToken={settingsResetToken}
        maintenanceLocked={maintenanceLocked}
        maintenanceReason={maintenanceReason}
        onReloadSettings={() => loadBackupSettings({ resetChildDraft: false })}
        onSnapshotUpdated={(next) => setBackupSettings(next)}
      />

      {/* ================================================================== */}
      {/* 4. 两步预检与受控恢复弹窗                                           */}
      {/* ================================================================== */}
      <BackupRestoreDialog
        target={restoreTarget}
        open={restoreDialogOpen}
        onOpenChange={setRestoreDialogOpen}
        onRestoreSuccess={handleRestoreSuccess}
        onMaintenanceStatePossiblyChanged={handleMaintenancePossiblyChanged}
        onRefreshAfterUnknown={async () => {
          await Promise.allSettled([loadStorageInfo(), loadBackups()])
        }}
      />
    </div>
  )
}

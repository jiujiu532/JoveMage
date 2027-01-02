import * as React from 'react'
import {
  AlertTriangle,
  CheckCircle2,
  CloudCog,
  Loader2,
  LockKeyhole,
  RefreshCw,
  ShieldAlert,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError } from '@/api/http'
import { DirtySaveBar } from '@/components/console/DirtySaveBar'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { PasswordEyeButton } from '@/components/ui/password-eye-button'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import type {
  BackupIncludeKey,
  BackupSettingsSnapshot,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import {
  onForcedNavigationBypass,
  useUnsavedGuard,
} from '@/hooks/useUnsavedGuard'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { cn } from '@/lib/utils'
import {
  BACKUP_INCLUDE_OPTIONS,
  buildBackupR2ConflictDiff,
  buildBackupR2Patch,
  classifyBackupError,
  clearBackupR2DraftSecrets,
  clearBackupSecretInputsInDom,
  countBackupR2Changes,
  createBackupIdempotencyKey,
  createBackupR2Draft,
  formatGenerationTag,
  mergeBackupR2DraftOntoLatest,
  validateBackupR2Draft,
  type BackupR2Draft,
} from './backupsHelpers'

interface R2ConflictState {
  readonly message: string
  readonly oldSnapshot: BackupSettingsSnapshot
  readonly previousGeneration: number
  readonly loadingLatest: boolean
  readonly latestSnapshot: BackupSettingsSnapshot | null
  readonly latestLoadError: string
}

export interface BackupR2ConfigSectionProps {
  readonly snapshot: BackupSettingsSnapshot | null
  readonly loading: boolean
  readonly loadError: string
  /** 父级显式重置令牌（如逻辑恢复完成强制重拉最新配置） */
  readonly resetToken: number
  readonly maintenanceLocked: boolean
  readonly maintenanceReason: string | null
  readonly onReloadSettings: () => Promise<BackupSettingsSnapshot | null>
  readonly onSnapshotUpdated: (next: BackupSettingsSnapshot) => void
}

/**
 * C07 分区 2：远端 R2 定时备份配置。
 * - 明确归属备份域，与图片多副本 WebDAV 存储彻底独立，保存仅通过 `updateBackupSettings` 提交 `patch: { backup }`；
 * - 完整脏改管理：唯一底部 `.dk-dirty-bar`、`useUnsavedGuard` 三选一离页确认、409 `generation_conflict` 保稿差分重放、`outcomeUnknown` 持久核对；
 * - `generation === null` 或维护模式下禁用保存；保存成功、卸载或 `pagehide` 立即清空临时明文密钥与口令。
 */
export function BackupR2ConfigSection({
  snapshot,
  loading,
  loadError,
  resetToken,
  maintenanceLocked,
  maintenanceReason,
  onReloadSettings,
  onSnapshotUpdated,
}: BackupR2ConfigSectionProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()

  const [draft, setDraft] = React.useState<BackupR2Draft | null>(() =>
    snapshot ? createBackupR2Draft(snapshot.config) : null,
  )
  const [trackedResetToken, setTrackedResetToken] = React.useState(resetToken)
  const [hasInitializedDraft, setHasInitializedDraft] = React.useState(
    snapshot !== null,
  )

  const [accessKeyRevealed, setAccessKeyRevealed] = React.useState(false)
  const [secretRevealed, setSecretRevealed] = React.useState(false)
  const [passphraseRevealed, setPassphraseRevealed] = React.useState(false)
  const [saving, setSaving] = React.useState(false)
  const [saveError, setSaveError] = React.useState('')
  const [saveSuccess, setSaveSuccess] = React.useState('')
  const [conflictState, setConflictState] =
    React.useState<R2ConflictState | null>(null)
  const [outcomeUnknownMessage, setOutcomeUnknownMessage] = React.useState<
    string | null
  >(null)

  // 首次拿到服务端配置或收到父级显式重置（如恢复完成）时同步初始化草稿
  if (snapshot !== null && (!hasInitializedDraft || resetToken !== trackedResetToken)) {
    setHasInitializedDraft(true)
    setTrackedResetToken(resetToken)
    setDraft(createBackupR2Draft(snapshot.config))
    setAccessKeyRevealed(false)
    setSecretRevealed(false)
    setPassphraseRevealed(false)
    setSaveError('')
    setSaveSuccess('')
    setConflictState(null)
    setOutcomeUnknownMessage(null)
  } else if (snapshot === null && hasInitializedDraft) {
    setHasInitializedDraft(false)
    setDraft(null)
    setConflictState(null)
    setOutcomeUnknownMessage(null)
  }

  const mountedRef = React.useRef(true)
  const sessionEpochRef = React.useRef(session.sessionEpoch)
  const draftRevisionRef = React.useRef(0)
  const savingRef = React.useRef(false)
  const saveAbortRef = React.useRef<AbortController | null>(null)
  const latestAbortRef = React.useRef<AbortController | null>(null)
  const snapshotRef = React.useRef<BackupSettingsSnapshot | null>(snapshot)
  const draftRef = React.useRef<BackupR2Draft | null>(draft)
  const conflictRef = React.useRef<R2ConflictState | null>(conflictState)

  React.useLayoutEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
    snapshotRef.current = snapshot
    draftRef.current = draft
    conflictRef.current = conflictState
  })

  const wipeTempSecrets = React.useCallback(() => {
    clearBackupSecretInputsInDom('r2')
    if (mountedRef.current) {
      setDraft((prev) => (prev ? clearBackupR2DraftSecrets(prev) : prev))
      setAccessKeyRevealed(false)
      setSecretRevealed(false)
      setPassphraseRevealed(false)
    }
  }, [])

  // pagehide、强制旁路、会话切代与组件卸载时立即清零临时密钥输入
  React.useEffect(() => {
    mountedRef.current = true
    const handlePageHide = () => {
      saveAbortRef.current?.abort()
      saveAbortRef.current = null
      latestAbortRef.current?.abort()
      latestAbortRef.current = null
      savingRef.current = false
      wipeTempSecrets()
      if (mountedRef.current) {
        setSaving(false)
      }
    }
    window.addEventListener('pagehide', handlePageHide)

    const unsubBypass = onForcedNavigationBypass(() => {
      saveAbortRef.current?.abort()
      saveAbortRef.current = null
      latestAbortRef.current?.abort()
      latestAbortRef.current = null
      savingRef.current = false
      wipeTempSecrets()
      if (mountedRef.current) {
        setSaving(false)
        setConflictState(null)
        setOutcomeUnknownMessage(null)
      }
    })

    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        saveAbortRef.current?.abort()
        saveAbortRef.current = null
        latestAbortRef.current?.abort()
        latestAbortRef.current = null
        savingRef.current = false
        clearBackupSecretInputsInDom('r2')
        if (mountedRef.current) {
          setDraft(null)
          setSecretRevealed(false)
          setPassphraseRevealed(false)
          setSaving(false)
          setSaveError('')
          setSaveSuccess('')
          setConflictState(null)
          setOutcomeUnknownMessage(null)
        }
      }
    })

    return () => {
      mountedRef.current = false
      window.removeEventListener('pagehide', handlePageHide)
      unsubBypass()
      unsubAuth()
      saveAbortRef.current?.abort()
      saveAbortRef.current = null
      latestAbortRef.current?.abort()
      latestAbortRef.current = null
      clearBackupSecretInputsInDom('r2')
    }
  }, [auth, wipeTempSecrets])

  const hasValidGeneration = Boolean(
    snapshot && isValidGeneration(snapshot.generation),
  )

  const dirtyCount = React.useMemo(() => {
    if (!draft || !snapshot) return 0
    return countBackupR2Changes(draft, snapshot.config)
  }, [draft, snapshot])

  const isDirty = dirtyCount > 0

  const validation = React.useMemo(() => {
    if (!draft) return null
    return validateBackupR2Draft(draft)
  }, [draft])

  const hasValidationErrors = Boolean(validation && !validation.valid)

  const guard = useUnsavedGuard({
    active:
      isDirty ||
      saving ||
      conflictState !== null ||
      outcomeUnknownMessage !== null,
    bypass: !session.authenticated,
    shouldBypass: () => !auth.getSession().authenticated,
    onPageHide: () => {
      wipeTempSecrets()
    },
    onForcedBypass: () => {
      wipeTempSecrets()
    },
    onDiscard: () => {
      clearBackupSecretInputsInDom('r2')
      if (snapshotRef.current) {
        draftRevisionRef.current += 1
        setDraft(createBackupR2Draft(snapshotRef.current.config))
      }
      setAccessKeyRevealed(false)
      setSecretRevealed(false)
      setPassphraseRevealed(false)
      setConflictState(null)
      setOutcomeUnknownMessage(null)
      setSaveError('')
    },
    dialog: {
      title: '远端 R2 备份配置存在未保存更改',
      description:
        '当前远端 R2 定时备份配置草稿尚未保存，离开后将丢失这些改动并清空所有临时输入的密钥与口令。',
    },
  })

  // 安全刷新配置：无脏改/冲突/结果未知时重载并同步重建 draft；有未保存内容时经二次确认放弃草稿后再刷新，绝不静默升级 generation 绕过 409
  const executeReloadAndResetDraft = React.useCallback(async () => {
    const startEpoch = sessionEpochRef.current
    const next = await onReloadSettings()
    if (!mountedRef.current || startEpoch !== sessionEpochRef.current) {
      return
    }
    if (next) {
      clearBackupSecretInputsInDom('r2')
      draftRevisionRef.current += 1
      setDraft(createBackupR2Draft(next.config))
      setAccessKeyRevealed(false)
      setSecretRevealed(false)
      setPassphraseRevealed(false)
      setSaveError('')
      setSaveSuccess('')
      setConflictState(null)
      setOutcomeUnknownMessage(null)
    }
  }, [onReloadSettings])

  const handleReloadSettingsClick = React.useCallback(() => {
    if (loading || saving) return
    if (isDirty || conflictState !== null || outcomeUnknownMessage !== null) {
      guard.requestGuardedAction(() => {
        void executeReloadAndResetDraft()
      })
      return
    }
    void executeReloadAndResetDraft()
  }, [
    conflictState,
    executeReloadAndResetDraft,
    guard,
    isDirty,
    loading,
    outcomeUnknownMessage,
    saving,
  ])

  const fetchLatestForConflict = React.useCallback(
    async (
      message: string,
      oldSnapshot: BackupSettingsSnapshot,
      previousGeneration: number,
    ) => {
      const startEpoch = sessionEpochRef.current
      setConflictState({
        message,
        oldSnapshot,
        previousGeneration,
        loadingLatest: true,
        latestSnapshot: null,
        latestLoadError: '',
      })

      if (typeof dataSource.getBackupSettings !== 'function') {
        setConflictState((prev) =>
          prev
            ? {
                ...prev,
                loadingLatest: false,
                latestLoadError: '当前数据源不支持拉取最新备份配置。',
              }
            : null,
        )
        return
      }

      latestAbortRef.current?.abort()
      const controller = new AbortController()
      latestAbortRef.current = controller

      try {
        const latest = await dataSource.getBackupSettings(controller.signal)
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current
        ) {
          return
        }
        setConflictState((prev) =>
          prev
            ? {
                ...prev,
                loadingLatest: false,
                latestSnapshot: latest,
                latestLoadError: '',
              }
            : null,
        )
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
          '拉取服务端最新备份配置失败，请稍后重试。',
        )
        setConflictState((prev) =>
          prev
            ? {
                ...prev,
                loadingLatest: false,
                latestSnapshot: null,
                latestLoadError: classified.message,
              }
            : null,
        )
      } finally {
        if (latestAbortRef.current === controller) {
          latestAbortRef.current = null
        }
      }
    },
    [dataSource],
  )

  const submitR2Settings = React.useCallback(
    async (options: {
      baseSnapshot: BackupSettingsSnapshot
      targetDraft: BackupR2Draft
      expectedGeneration: number
      fromLeaveModal: boolean
    }): Promise<boolean> => {
      if (
        savingRef.current ||
        maintenanceLocked ||
        typeof dataSource.updateBackupSettings !== 'function'
      ) {
        if (options.fromLeaveModal) {
          guard.cancelBlock()
        }
        return false
      }

      const check = validateBackupR2Draft(options.targetDraft)
      if (!check.valid) {
        const msg = check.errors[0] ?? '请先修正远端 R2 备份配置中的校验错误。'
        setSaveError(msg)
        toast.error(msg)
        if (options.fromLeaveModal) {
          guard.cancelBlock()
        }
        return false
      }

      if (!isValidGeneration(options.expectedGeneration)) {
        const msg = '缺少合法配置版本号，已禁止保存，请先刷新备份配置。'
        setSaveError(msg)
        toast.error(msg)
        if (options.fromLeaveModal) {
          guard.cancelBlock()
        }
        return false
      }

      const patch = buildBackupR2Patch(
        options.targetDraft,
        options.baseSnapshot.config,
      )
      const savedRevision = draftRevisionRef.current
      const startEpoch = sessionEpochRef.current
      saveAbortRef.current?.abort()
      const controller = new AbortController()
      saveAbortRef.current = controller

      savingRef.current = true
      setSaving(true)
      setSaveError('')
      setSaveSuccess('')

      try {
        const res = await dataSource.updateBackupSettings(
          {
            backup: patch,
            expectedGeneration: options.expectedGeneration,
            idempotencyKey: createBackupIdempotencyKey('backup_r2'),
          },
          controller.signal,
        )

        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current
        ) {
          return false
        }

        const nextSnapshot: BackupSettingsSnapshot = {
          config: res.config,
          generation: res.generation,
        }
        // 保存成功立即清空临时密钥与口令输入，绝不残留明文
        clearBackupSecretInputsInDom('r2')
        setSecretRevealed(false)
        setPassphraseRevealed(false)
        setConflictState(null)
        setOutcomeUnknownMessage(null)

        onSnapshotUpdated(nextSnapshot)

        const editedInFlight = draftRevisionRef.current !== savedRevision
        if (!editedInFlight) {
          draftRevisionRef.current += 1
          setDraft(createBackupR2Draft(nextSnapshot.config))
        } else {
          setDraft((prev) => (prev ? clearBackupR2DraftSecrets(prev) : prev))
        }

        const applyNote =
          res.applyMode === 'restart_required'
            ? '（部分配置需重启生效）'
            : '（已生效）'
        const note = `远端 R2 定时备份配置已保存${applyNote}，当前版本 v${res.generation}。`
        setSaveSuccess(note)
        toast.success(note)

        if (options.fromLeaveModal) {
          if (editedInFlight) {
            guard.cancelBlock()
          } else {
            guard.proceedAfterSave?.()
          }
        }
        return true
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          startEpoch !== sessionEpochRef.current
        ) {
          return false
        }

        if (options.fromLeaveModal) {
          guard.cancelBlock()
        }

        const classified = classifyBackupError(
          err,
          '保存远端 R2 定时备份配置失败，请检查参数后重试。',
        )

        if (classified.kind === 'outcome_unknown') {
          setConflictState(null)
          setOutcomeUnknownMessage(
            classified.message ||
              '保存请求超时或连接中断，结果未知且未自动重发；请先刷新核对最新配置。',
          )
          setSaveError('')
          toast.error('保存结果未知，已锁定重复提交，请先刷新核对最新配置')
          return false
        }

        if (classified.kind === 'generation_conflict') {
          setSaveError('')
          toast.warning('检测到配置版本冲突（409），已保留草稿并拉取最新配置')
          void fetchLatestForConflict(
            classified.message,
            options.baseSnapshot,
            options.expectedGeneration,
          )
          return false
        }

        setSaveError(classified.message)
        toast.error(classified.message)
        return false
      } finally {
        if (saveAbortRef.current === controller) {
          saveAbortRef.current = null
          savingRef.current = false
          if (mountedRef.current) {
            setSaving(false)
          }
        }
      }
    },
    [
      dataSource,
      fetchLatestForConflict,
      guard,
      maintenanceLocked,
      onSnapshotUpdated,
    ],
  )

  const handleSave = React.useCallback(async () => {
    const snap = snapshotRef.current
    const curDraft = draftRef.current
    if (
      !snap ||
      !curDraft ||
      maintenanceLocked ||
      !isValidGeneration(snap.generation) ||
      conflictRef.current !== null ||
      outcomeUnknownMessage !== null
    ) {
      return
    }
    await submitR2Settings({
      baseSnapshot: snap,
      targetDraft: curDraft,
      expectedGeneration: snap.generation,
      fromLeaveModal: false,
    })
  }, [maintenanceLocked, outcomeUnknownMessage, submitR2Settings])

  const handleSaveAndLeave = React.useCallback(async () => {
    const snap = snapshotRef.current
    const curDraft = draftRef.current
    if (
      !snap ||
      !curDraft ||
      maintenanceLocked ||
      !isValidGeneration(snap.generation)
    ) {
      guard.cancelBlock()
      return
    }
    await submitR2Settings({
      baseSnapshot: snap,
      targetDraft: curDraft,
      expectedGeneration: snap.generation,
      fromLeaveModal: true,
    })
  }, [guard, maintenanceLocked, submitR2Settings])

  const handleResetDraft = () => {
    if (!snapshot || saving || conflictState !== null) return
    clearBackupSecretInputsInDom('r2')
    draftRevisionRef.current += 1
    setDraft(createBackupR2Draft(snapshot.config))
    setSecretRevealed(false)
    setPassphraseRevealed(false)
    setSaveError('')
    setSaveSuccess('')
    setConflictState(null)
  }

  const handleDiscardAndLoadLatest = () => {
    const latest = conflictState?.latestSnapshot
    if (!latest || saving) return
    clearBackupSecretInputsInDom('r2')
    draftRevisionRef.current += 1
    onSnapshotUpdated(latest)
    setDraft(createBackupR2Draft(latest.config))
    setSecretRevealed(false)
    setPassphraseRevealed(false)
    setConflictState(null)
    setSaveError('')
    toast.info(
      `已放弃草稿并加载服务端最新备份配置（${formatGenerationTag(latest.generation)}）`,
    )
  }

  const handleReplayOntoLatest = async () => {
    const cs = conflictRef.current
    const latest = cs?.latestSnapshot
    const curDraft = draftRef.current
    if (
      !cs ||
      !latest ||
      !curDraft ||
      saving ||
      maintenanceLocked ||
      !isValidGeneration(latest.generation)
    ) {
      return
    }
    const mergedDraft = mergeBackupR2DraftOntoLatest(
      curDraft,
      cs.oldSnapshot.config,
      latest.config,
    )
    const check = validateBackupR2Draft(mergedDraft)
    if (!check.valid) {
      toast.error(check.errors[0] ?? '请先修正配置中的校验错误后再重放')
      return
    }

    draftRevisionRef.current += 1
    onSnapshotUpdated(latest)
    setDraft(mergedDraft)
    setConflictState(null)

    if (countBackupR2Changes(mergedDraft, latest.config) === 0) {
      const msg = `本地改动已与服务端最新配置一致（版本 ${formatGenerationTag(latest.generation)}）。`
      setSaveSuccess(msg)
      toast.info(msg)
      return
    }

    await submitR2Settings({
      baseSnapshot: latest,
      targetDraft: mergedDraft,
      expectedGeneration: latest.generation,
      fromLeaveModal: false,
    })
  }

  const handleRefreshAfterUnknown = async () => {
    const next = await onReloadSettings()
    if (next && mountedRef.current) {
      clearBackupSecretInputsInDom('r2')
      draftRevisionRef.current += 1
      setDraft(createBackupR2Draft(next.config))
      setOutcomeUnknownMessage(null)
      setConflictState(null)
      setSaveError('')
      toast.info(`已刷新最新备份配置（${formatGenerationTag(next.generation)}）`)
    }
  }

  const updateDraft = (updater: (prev: BackupR2Draft) => BackupR2Draft) => {
    draftRevisionRef.current += 1
    setSaveError('')
    setSaveSuccess('')
    setDraft((prev) => (prev ? updater(prev) : prev))
  }

  const toggleIncludeDomain = (key: BackupIncludeKey, checked: boolean) => {
    updateDraft((prev) => ({
      ...prev,
      include: {
        ...prev.include,
        [key]: checked,
      },
    }))
  }

  const showSkeleton = useDelayedLoading(loading && snapshot === null, 150)

  const conflictDiffItems = React.useMemo(() => {
    if (!conflictState?.latestSnapshot || !draft) return []
    return buildBackupR2ConflictDiff(
      draft,
      conflictState.oldSnapshot.config,
      conflictState.latestSnapshot.config,
    )
  }, [conflictState, draft])

  const fieldErrors = validation?.fieldErrors ?? {}
  const controlsDisabled =
    saving ||
    maintenanceLocked ||
    !hasValidGeneration ||
    outcomeUnknownMessage !== null

  const canSaveFromModal = Boolean(
    snapshot &&
      draft &&
      !maintenanceLocked &&
      hasValidGeneration &&
      !hasValidationErrors &&
      conflictState === null &&
      outcomeUnknownMessage === null,
  )

  const modalSaveDisabledReason = maintenanceLocked
    ? '当前系统处于维护模式，已禁止保存远端 R2 定时配置。'
    : outcomeUnknownMessage
      ? '上次保存结果未知，请先返回页面点击「刷新核对最新配置」。'
      : conflictState
        ? '存在未处理的 409 版本冲突，请返回页面核对差异后再提交。'
        : !hasValidGeneration
          ? '缺少合法配置版本号，暂不可保存。'
          : hasValidationErrors
            ? validation?.errors[0]
            : undefined

  return (
    <section
      aria-label="远端 R2 定时备份配置"
      data-slot="backup-r2-section"
      className="rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]"
    >
      <header className="flex flex-wrap items-start justify-between gap-3 border-b border-[var(--border)] px-5 py-4">
        <div className="flex min-w-0 items-start gap-2.5">
          <span
            aria-hidden="true"
            className="mt-0.5 grid size-8 shrink-0 place-items-center rounded-lg bg-[var(--primary-soft)] text-[var(--primary-text)]"
          >
            <CloudCog className="size-4" strokeWidth={1.75} />
          </span>
          <div className="min-w-0 space-y-0.5">
            <div className="flex flex-wrap items-center gap-2">
              <h2 className="text-[15px] font-semibold tracking-[-0.01em] text-[var(--foreground)]">
                远端 R2 定时备份配置
              </h2>
              <Badge variant="neutral">Cloudflare R2</Badge>
              {snapshot && (
                <Badge
                  variant={hasValidGeneration ? 'neutral' : 'abnormal'}
                  className="num-tabular"
                >
                  配置 {formatGenerationTag(snapshot.generation)}
                </Badge>
              )}
            </div>
            <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
              归属备份域，与图片多副本 WebDAV 存储彼此独立；保存仅提交{' '}
              <code className="font-mono-tech text-[var(--foreground)]">
                backup
              </code>{' '}
              配置段，不影响代理、渠道或图片存储配置。
            </p>
          </div>
        </div>
        <Button
          type="button"
          variant="outline"
          size="xs"
          disabled={loading || saving}
          onClick={handleReloadSettingsClick}
        >
          <RefreshCw
            className={cn('size-3.5', loading && 'animate-spin')}
            aria-hidden="true"
          />
          <span>刷新配置</span>
        </Button>
      </header>

      <div className="space-y-4 px-5 py-4">
        {showSkeleton ? (
          <div aria-label="正在加载远端 R2 备份配置" className="space-y-3">
            <div className="console-skeleton h-12 rounded-lg" />
            <div className="console-skeleton h-40 rounded-lg" />
          </div>
        ) : loadError && !snapshot ? (
          maintenanceLocked ? (
            <div
              role="note"
              data-slot="backup-r2-maintenance-unavailable"
              className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-4 py-3 text-[12.5px]"
            >
              <div className="flex min-w-0 items-start gap-2.5">
                <LockKeyhole
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                  aria-hidden="true"
                />
                <div className="space-y-0.5">
                  <p className="font-semibold text-[var(--foreground)]">
                    维护模式下暂不可读取或修改远端 R2 备份配置
                  </p>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    当前实例已进入维护态，配置接口已临时保护；待恢复完成解除维护后再刷新查看或调整 R2 定时配置。
                  </p>
                </div>
              </div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={handleReloadSettingsClick}
              >
                重试读取
              </Button>
            </div>
          ) : (
            <div
              role="alert"
              data-slot="backup-r2-load-error"
              className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-4 py-3 text-[12.5px]"
            >
              <div className="flex min-w-0 items-start gap-2.5">
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                  aria-hidden="true"
                />
                <div className="space-y-0.5">
                  <p className="font-semibold text-[var(--foreground)]">
                    加载远端 R2 备份配置失败
                  </p>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    {loadError}
                  </p>
                </div>
              </div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={handleReloadSettingsClick}
              >
                重新加载
              </Button>
            </div>
          )
        ) : snapshot && draft ? (
          <>
            {/* 维护态禁止保存横幅 */}
            {maintenanceLocked && (
              <div
                role="note"
                data-slot="backup-r2-maintenance-lock"
                className="flex items-start gap-2.5 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/50 px-3.5 py-2.5 text-[12.5px]"
              >
                <LockKeyhole
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                  aria-hidden="true"
                />
                <p className="text-[var(--foreground)]">
                  当前处于维护模式
                  {maintenanceReason ? `（${maintenanceReason}）` : ''}
                  ，已禁止保存远端 R2 定时配置，仅允许只读查看。
                </p>
              </div>
            )}

            {/* 缺少有效 generation 禁用保存告警 */}
            {!hasValidGeneration && (
              <div
                role="alert"
                data-slot="backup-r2-invalid-generation"
                className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-4 py-3 text-[12.5px]"
              >
                <div className="flex min-w-0 items-start gap-2.5">
                  <ShieldAlert
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                    aria-hidden="true"
                  />
                  <div className="space-y-0.5">
                    <p className="font-semibold text-[var(--foreground)]">
                      缺少有效配置版本号，已禁用保存远端 R2 备份配置
                    </p>
                    <p className="text-[12px] text-[var(--muted-foreground)]">
                      服务端未返回合法的非负整数 generation（绝不自动补 0），请刷新配置后再试。
                    </p>
                  </div>
                </div>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={handleReloadSettingsClick}
                >
                  重新刷新
                </Button>
              </div>
            )}

            {/* outcomeUnknown 持久告警（禁自动重试） */}
            {outcomeUnknownMessage && (
              <div
                role="alert"
                data-slot="backup-r2-outcome-unknown"
                className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60 px-4 py-3 text-[12.5px]"
              >
                <div className="flex min-w-0 flex-1 items-start gap-2.5">
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                    aria-hidden="true"
                  />
                  <div className="space-y-0.5">
                    <p className="font-semibold text-[var(--foreground)]">
                      备份配置保存结果未知，严禁自动重发
                    </p>
                    <p className="break-words text-[12px] text-[var(--muted-foreground)]">
                      {outcomeUnknownMessage}
                    </p>
                  </div>
                </div>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => void handleRefreshAfterUnknown()}
                >
                  <RefreshCw className="size-3.5" aria-hidden="true" />
                  <span>刷新核对最新配置</span>
                </Button>
              </div>
            )}

            {/* 409 generation_conflict 保稿差异对比与双按钮恢复 */}
            {conflictState && (
              <div
                role="alert"
                data-slot="backup-r2-conflict-banner"
                className="space-y-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-4 py-3.5 text-[12.5px]"
              >
                <div className="flex items-start gap-2.5">
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                    aria-hidden="true"
                  />
                  <div className="min-w-0 space-y-1">
                    <p className="font-semibold text-[var(--foreground)]">
                      检测到配置版本冲突（409 generation_conflict），已保留您的当前草稿
                    </p>
                    <p className="text-[12px] text-[var(--muted-foreground)]">
                      {conflictState.message}
                    </p>
                  </div>
                </div>

                {conflictState.loadingLatest ? (
                  <div className="flex items-center gap-2 pl-6 text-[12px] text-[var(--muted-foreground)]">
                    <Loader2
                      className="size-3.5 animate-spin"
                      aria-hidden="true"
                    />
                    <span>正在拉取服务端最新备份配置用于差异比对…</span>
                  </div>
                ) : conflictState.latestLoadError ? (
                  <div className="flex flex-wrap items-center gap-2 pl-6 text-[12px]">
                    <span className="text-[var(--status-abnormal)]">
                      拉取最新配置失败：{conflictState.latestLoadError}
                    </span>
                    <Button
                      type="button"
                      variant="outline"
                      size="xs"
                      onClick={() =>
                        void fetchLatestForConflict(
                          conflictState.message,
                          conflictState.oldSnapshot,
                          conflictState.previousGeneration,
                        )
                      }
                    >
                      重试拉取
                    </Button>
                  </div>
                ) : conflictState.latestSnapshot ? (
                  <div className="space-y-2.5 pl-6">
                    <p className="text-[12px] font-medium text-[var(--foreground)] num-tabular">
                      版本变化：{formatGenerationTag(conflictState.previousGeneration)}{' '}
                      →{' '}
                      {formatGenerationTag(conflictState.latestSnapshot.generation)}
                      ；「基于最新版本重放我的改动」仅重放您主动修改过的字段，不会覆盖他人未冲突改动。
                    </p>
                    {conflictDiffItems.length > 0 && (
                      <div className="overflow-x-auto rounded-lg border border-[var(--border)] bg-[var(--card)]">
                        <table className="w-full border-collapse text-left text-[12px]">
                          <thead>
                            <tr className="border-b border-[var(--border)] bg-[var(--canvas)]/70 text-[var(--muted-foreground)]">
                              <th className="px-3 py-1.5 font-medium">配置项</th>
                              <th className="px-3 py-1.5 font-medium">当前草稿</th>
                              <th className="px-3 py-1.5 font-medium">服务端最新</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-[var(--border)]/70">
                            {conflictDiffItems.map((row) => (
                              <tr key={row.label}>
                                <td className="px-3 py-1.5 font-medium text-[var(--foreground)]">
                                  {row.label}
                                </td>
                                <td className="px-3 py-1.5 font-mono-tech text-[var(--primary-text)]">
                                  {row.yours}
                                </td>
                                <td className="px-3 py-1.5 font-mono-tech text-[var(--muted-foreground)]">
                                  {row.latest}
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    )}
                  </div>
                ) : null}

                <div className="flex flex-wrap items-center gap-2 pl-6">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={
                      saving ||
                      conflictState.loadingLatest ||
                      !conflictState.latestSnapshot
                    }
                    onClick={handleDiscardAndLoadLatest}
                  >
                    放弃草稿加载最新
                  </Button>
                  <Button
                    type="button"
                    variant="primary"
                    size="sm"
                    disabled={
                      saving ||
                      maintenanceLocked ||
                      conflictState.loadingLatest ||
                      !conflictState.latestSnapshot ||
                      !isValidGeneration(conflictState.latestSnapshot.generation) ||
                      hasValidationErrors
                    }
                    onClick={() => void handleReplayOntoLatest()}
                  >
                    {saving ? '提交中…' : '基于最新版本重放我的改动'}
                  </Button>
                </div>
              </div>
            )}

            {/* 常规保存错误 / 成功回执 */}
            {saveError && (
              <div
                role="alert"
                data-slot="backup-r2-save-error"
                className="flex items-start gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-3.5 py-2.5 text-[12.5px] text-[var(--foreground)]"
              >
                <ShieldAlert
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                  aria-hidden="true"
                />
                <span className="min-w-0 break-words">{saveError}</span>
              </div>
            )}

            {saveSuccess && !isDirty && (
              <div
                role="status"
                data-slot="backup-r2-save-success"
                className="flex items-center gap-2 rounded-xl border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/55 px-3.5 py-2.5 text-[12.5px] text-[var(--foreground)]"
              >
                <CheckCircle2
                  className="size-4 shrink-0 text-[var(--status-normal)]"
                  aria-hidden="true"
                />
                <span>{saveSuccess}</span>
              </div>
            )}

            {/* 1. 开关行：定时备份 & 备份加密 */}
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div className="flex items-center justify-between gap-3 rounded-lg border border-[var(--border)] bg-[var(--canvas)]/55 px-3.5 py-3">
                <div className="min-w-0 space-y-0.5">
                  <label
                    htmlFor="backup-r2-enabled"
                    className="block text-[13px] font-medium text-[var(--foreground)]"
                  >
                    启用定时备份
                  </label>
                  <p className="text-[11.5px] text-[var(--muted-foreground)]">
                    按设定间隔自动打包并上传至远端 R2 存储桶
                  </p>
                </div>
                <StretchSwitch
                  id="backup-r2-enabled"
                  aria-label="启用定时备份"
                  checked={draft.enabled}
                  disabled={controlsDisabled}
                  onCheckedChange={(checked) =>
                    updateDraft((prev) => ({ ...prev, enabled: checked }))
                  }
                />
              </div>

              <div className="flex items-center justify-between gap-3 rounded-lg border border-[var(--border)] bg-[var(--canvas)]/55 px-3.5 py-3">
                <div className="min-w-0 space-y-0.5">
                  <label
                    htmlFor="backup-r2-encrypt"
                    className="block text-[13px] font-medium text-[var(--foreground)]"
                  >
                    启用备份加密
                  </label>
                  <p className="text-[11.5px] text-[var(--muted-foreground)]">
                    上传前使用下方独立口令执行流式加密
                  </p>
                </div>
                <StretchSwitch
                  id="backup-r2-encrypt"
                  aria-label="启用备份加密"
                  checked={draft.encrypt}
                  disabled={controlsDisabled}
                  onCheckedChange={(checked) =>
                    updateDraft((prev) => ({ ...prev, encrypt: checked }))
                  }
                />
              </div>
            </div>

            {/* 2. R2 连接参数、轮转策略与加密口令 */}
            <div className="grid grid-cols-1 gap-x-4 gap-y-3.5 sm:grid-cols-2">
              <div className="space-y-1.5">
                <label
                  htmlFor="backup-r2-account-id"
                  className="block text-[13px] font-medium text-[var(--foreground)]"
                >
                  Cloudflare Account ID
                </label>
                <Input
                  id="backup-r2-account-id"
                  value={draft.accountId}
                  disabled={controlsDisabled}
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="例如：a1b2c3d4e5f6..."
                  onChange={(e) =>
                    updateDraft((prev) => ({
                      ...prev,
                      accountId: e.target.value,
                    }))
                  }
                />
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="backup-r2-bucket"
                  className="block text-[13px] font-medium text-[var(--foreground)]"
                >
                  Bucket 名称
                </label>
                <Input
                  id="backup-r2-bucket"
                  value={draft.bucket}
                  disabled={controlsDisabled}
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="例如：jovemage-backups"
                  onChange={(e) =>
                    updateDraft((prev) => ({
                      ...prev,
                      bucket: e.target.value,
                    }))
                  }
                />
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="backup-r2-access-key-id"
                  className="block text-[13px] font-medium text-[var(--foreground)]"
                >
                  Access Key ID
                </label>
                <div className="relative">
                  <Input
                    id="backup-r2-access-key-id"
                    type={accessKeyRevealed ? 'text' : 'password'}
                    autoComplete="off"
                    data-backup-secret="r2"
                    value={draft.accessKeyId}
                    disabled={controlsDisabled}
                    aria-invalid={
                      fieldErrors.accessKeyId ? 'true' : undefined
                    }
                    spellCheck={false}
                    placeholder={
                      snapshot.config.hasAccessKeyId
                        ? '已保存，留空沿用原 Access Key ID'
                        : '请输入 R2 API Access Key ID'
                    }
                    className="pr-10"
                    onChange={(e) =>
                      updateDraft((prev) => ({
                        ...prev,
                        accessKeyId: e.target.value,
                      }))
                    }
                  />
                  <PasswordEyeButton
                    revealed={accessKeyRevealed}
                    disabled={controlsDisabled}
                    showLabel="显示 Access Key ID"
                    hideLabel="隐藏 Access Key ID"
                    onToggle={() => setAccessKeyRevealed((prev) => !prev)}
                    className="absolute right-1.5 top-1/2 -translate-y-1/2"
                  />
                </div>
                {fieldErrors.accessKeyId && (
                  <p
                    role="alert"
                    className="text-[12px] text-[var(--status-abnormal)]"
                  >
                    {fieldErrors.accessKeyId}
                  </p>
                )}
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="backup-r2-secret-access-key"
                  className="block text-[13px] font-medium text-[var(--foreground)]"
                >
                  Secret Access Key
                </label>
                <div className="relative">
                  <Input
                    id="backup-r2-secret-access-key"
                    type={secretRevealed ? 'text' : 'password'}
                    autoComplete="new-password"
                    data-backup-secret="r2"
                    value={draft.secretAccessKey}
                    disabled={controlsDisabled}
                    aria-invalid={
                      fieldErrors.secretAccessKey ? 'true' : undefined
                    }
                    placeholder={
                      snapshot.config.hasSecretAccessKey
                        ? '已保存，留空沿用原密钥'
                        : '请输入 R2 Secret Access Key'
                    }
                    className="pr-10"
                    onChange={(e) =>
                      updateDraft((prev) => ({
                        ...prev,
                        secretAccessKey: e.target.value,
                      }))
                    }
                  />
                  <PasswordEyeButton
                    revealed={secretRevealed}
                    disabled={controlsDisabled}
                    showLabel="显示 Secret Access Key"
                    hideLabel="隐藏 Secret Access Key"
                    onToggle={() => setSecretRevealed((prev) => !prev)}
                    className="absolute right-1.5 top-1/2 -translate-y-1/2"
                  />
                </div>
                {fieldErrors.secretAccessKey && (
                  <p
                    role="alert"
                    className="text-[12px] text-[var(--status-abnormal)]"
                  >
                    {fieldErrors.secretAccessKey}
                  </p>
                )}
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="backup-r2-prefix"
                  className="block text-[13px] font-medium text-[var(--foreground)]"
                >
                  对象前缀
                </label>
                <Input
                  id="backup-r2-prefix"
                  value={draft.prefix}
                  disabled={controlsDisabled}
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="backups"
                  onChange={(e) =>
                    updateDraft((prev) => ({
                      ...prev,
                      prefix: e.target.value,
                    }))
                  }
                />
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="backup-r2-passphrase"
                  className="block text-[13px] font-medium text-[var(--foreground)]"
                >
                  定时备份加密口令
                </label>
                <div className="relative">
                  <Input
                    id="backup-r2-passphrase"
                    type={passphraseRevealed ? 'text' : 'password'}
                    autoComplete="new-password"
                    data-backup-secret="r2"
                    value={draft.passphrase}
                    disabled={controlsDisabled}
                    aria-invalid={fieldErrors.passphrase ? 'true' : undefined}
                    placeholder={
                      snapshot.config.hasPassphrase
                        ? '已保存，留空沿用原口令'
                        : '开启备份加密时填写独立口令'
                    }
                    className="pr-10"
                    onChange={(e) =>
                      updateDraft((prev) => ({
                        ...prev,
                        passphrase: e.target.value,
                      }))
                    }
                  />
                  <PasswordEyeButton
                    revealed={passphraseRevealed}
                    disabled={controlsDisabled}
                    showLabel="显示定时备份加密口令"
                    hideLabel="隐藏定时备份加密口令"
                    onToggle={() => setPassphraseRevealed((prev) => !prev)}
                    className="absolute right-1.5 top-1/2 -translate-y-1/2"
                  />
                </div>
                {fieldErrors.passphrase && (
                  <p
                    role="alert"
                    className="text-[12px] text-[var(--status-abnormal)]"
                  >
                    {fieldErrors.passphrase}
                  </p>
                )}
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="backup-r2-interval-minutes"
                  className="block text-[13px] font-medium text-[var(--foreground)]"
                >
                  备份间隔（分钟）
                </label>
                <Input
                  id="backup-r2-interval-minutes"
                  type="number"
                  inputMode="numeric"
                  min={1}
                  step={1}
                  value={draft.intervalMinutesInput}
                  disabled={controlsDisabled}
                  aria-invalid={
                    fieldErrors.intervalMinutes ? 'true' : undefined
                  }
                  className="dawm-no-spinner num-tabular"
                  onChange={(e) =>
                    updateDraft((prev) => ({
                      ...prev,
                      intervalMinutesInput: e.target.value,
                    }))
                  }
                />
                {fieldErrors.intervalMinutes && (
                  <p
                    role="alert"
                    className="text-[12px] text-[var(--status-abnormal)]"
                  >
                    {fieldErrors.intervalMinutes}
                  </p>
                )}
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="backup-r2-rotation-keep"
                  className="block text-[13px] font-medium text-[var(--foreground)]"
                >
                  保留份数（0 表示不自动轮转删除）
                </label>
                <Input
                  id="backup-r2-rotation-keep"
                  type="number"
                  inputMode="numeric"
                  min={0}
                  step={1}
                  value={draft.rotationKeepInput}
                  disabled={controlsDisabled}
                  aria-invalid={fieldErrors.rotationKeep ? 'true' : undefined}
                  className="dawm-no-spinner num-tabular"
                  onChange={(e) =>
                    updateDraft((prev) => ({
                      ...prev,
                      rotationKeepInput: e.target.value,
                    }))
                  }
                />
                {fieldErrors.rotationKeep && (
                  <p
                    role="alert"
                    className="text-[12px] text-[var(--status-abnormal)]"
                  >
                    {fieldErrors.rotationKeep}
                  </p>
                )}
              </div>
            </div>

            {/* 3. 7 个数据域包含勾选 */}
            <div className="space-y-2 border-t border-[var(--border)]/75 pt-4">
              <div>
                <h3 className="text-[13.5px] font-semibold text-[var(--foreground)]">
                  定时备份包含范围
                </h3>
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  勾选定时上传至远端 R2 时包含的 7 类业务数据域。
                </p>
              </div>
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3">
                {BACKUP_INCLUDE_OPTIONS.map((opt) => {
                  const checked = draft.include[opt.key]
                  const fieldId = `backup-r2-include-${opt.key}`
                  return (
                    <label
                      key={opt.key}
                      htmlFor={fieldId}
                      className={cn(
                        'flex cursor-pointer items-start gap-2.5 rounded-lg border px-3 py-2.5 transition-colors',
                        checked
                          ? 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/45'
                          : 'border-[var(--border)] bg-[var(--canvas)]/55 hover:bg-[var(--hover)]',
                        controlsDisabled && 'cursor-not-allowed opacity-60',
                      )}
                    >
                      <Checkbox
                        id={fieldId}
                        checked={checked}
                        disabled={controlsDisabled}
                        onCheckedChange={(state) =>
                          toggleIncludeDomain(opt.key, state === true)
                        }
                        className="mt-0.5"
                      />
                      <span className="min-w-0 space-y-0.5">
                        <span className="block text-[12.5px] font-medium text-[var(--foreground)]">
                          {opt.label}
                        </span>
                        <span className="block text-[11px] leading-snug text-[var(--muted-foreground)]">
                          {opt.description}
                        </span>
                      </span>
                    </label>
                  )
                })}
              </div>
            </div>
          </>
        ) : null}
      </div>

      {/* 唯一底部 .dk-dirty-bar（仅在配置有改动、冲突或结果未知时显示） */}
      <DirtySaveBar
        dirty={
          snapshot !== null &&
          draft !== null &&
          (isDirty || conflictState !== null || outcomeUnknownMessage !== null)
        }
        count={dirtyCount}
        pending={saving}
        disabled={
          maintenanceLocked ||
          !hasValidGeneration ||
          hasValidationErrors ||
          conflictState !== null ||
          outcomeUnknownMessage !== null
        }
        resetDisabled={
          outcomeUnknownMessage !== null || conflictState !== null
        }
        tone={
          maintenanceLocked ||
          hasValidationErrors ||
          conflictState !== null ||
          outcomeUnknownMessage !== null
            ? 'danger'
            : 'warning'
        }
        message={
          maintenanceLocked
            ? '维护模式下已禁止保存远端 R2 定时配置'
            : outcomeUnknownMessage
              ? '上次保存结果未知，请先刷新核对最新配置'
              : conflictState
                ? '检测到配置版本冲突，请在上方选择处理方式'
                : hasValidationErrors
                  ? (validation?.errors[0] ?? '存在配置校验错误，请修正后再保存')
                  : undefined
        }
        resetLabel="放弃更改"
        submitLabel={saving ? '保存中…' : '保存备份配置'}
        onReset={handleResetDraft}
        onSubmit={() => void handleSave()}
      />

      {/* 离页三选一确认弹窗（与全局设置页保持一致） */}
      <Dialog
        open={guard.isBlocked}
        onOpenChange={(nextOpen) => {
          if (!nextOpen && !saving) {
            guard.cancelBlock()
          }
        }}
      >
        <DialogContent
          side="center"
          hideCloseButton={saving}
          onEscapeKeyDown={(event) => {
            if (saving) event.preventDefault()
          }}
          onPointerDownOutside={(event) => {
            if (saving) event.preventDefault()
          }}
          className="w-[min(460px,calc(100vw-24px))] space-y-4 p-6"
        >
          <div className="space-y-1.5 pr-7">
            <DialogTitle className="text-[16px]">
              远端 R2 备份配置存在未保存更改
            </DialogTitle>
            <DialogDescription className="text-[13px] leading-relaxed">
              您即将离开「备份恢复」工作区。您可以继续编辑、放弃未保存草稿并离开（同时清空临时密钥与口令），或立即保存后再离开。
            </DialogDescription>
          </div>

          {!canSaveFromModal && modalSaveDisabledReason && (
            <p
              role="note"
              className="rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3 py-2 text-[12px] leading-relaxed text-[var(--foreground)]"
            >
              {modalSaveDisabledReason}
            </p>
          )}

          <div className="flex flex-wrap items-center justify-end gap-2 pt-1">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={saving}
              onClick={guard.cancelBlock}
            >
              继续编辑
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={saving}
              onClick={guard.confirmProceed}
              className="text-[var(--status-abnormal)] hover:text-[var(--status-abnormal)]"
            >
              放弃并离开
            </Button>
            <Button
              type="button"
              variant="primary"
              size="sm"
              disabled={saving || !canSaveFromModal}
              aria-busy={saving || undefined}
              onClick={() => void handleSaveAndLeave()}
            >
              {saving && (
                <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
              )}
              <span>{saving ? '保存中…' : '保存并离开'}</span>
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </section>
  )
}

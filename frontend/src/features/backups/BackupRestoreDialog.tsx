import * as React from 'react'
import { useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  CheckCircle2,
  FileArchive,
  KeyRound,
  Loader2,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError } from '@/api/http'
import { clearConsoleSessionEphemeralState } from '@/components/layout/consoleRouteNav'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { PasswordEyeButton } from '@/components/ui/password-eye-button'
import type {
  BackupInspectPreview,
  BackupRestoreResult,
  BackupSummaryItem,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { cn } from '@/lib/utils'
import {
  classifyBackupError,
  clearBackupSecretInputsInDom,
  formatBackendLabel,
  formatBackupBytes,
  formatBackupDateTime,
  formatDomainCountsList,
  truncateSha256,
  type BackupErrorKind,
} from './backupsHelpers'

export type RestoreDialogPhase =
  | 'idle'
  | 'inspecting'
  | 'preview_ready'
  | 'restoring'
  | 'succeeded'
  | 'failed'
  | 'outcome_unknown'

type RestoreFailureStateKind =
  | 'untouched'
  | 'rolled_back'
  | 'maintenance_locked'
  | 'failed'

interface RestoreFailureNotice {
  readonly kind: BackupErrorKind
  readonly stateKind: RestoreFailureStateKind
  readonly headline: string
  readonly detail: string
  readonly dataUntouched: boolean
  readonly maintenanceLocked: boolean
  readonly requiresReinspect: boolean
}

export interface BackupRestoreDialogProps {
  readonly target: BackupSummaryItem | null
  readonly open: boolean
  readonly onOpenChange: (open: boolean) => void
  readonly onRestoreSuccess: (result: BackupRestoreResult) => void
  readonly onMaintenanceStatePossiblyChanged: () => void
  readonly onRefreshAfterUnknown?: () => Promise<void> | void
}

function buildTargetKey(target: BackupSummaryItem | null): string {
  if (!target) return ''
  return `${target.id}::${target.fileName}::${target.sha256 ?? ''}`
}

function buildFailureNotice(
  kind: BackupErrorKind,
  rawMessage: string,
  stage: 'inspect' | 'restore',
): RestoreFailureNotice {
  if (stage === 'inspect') {
    if (kind === 'password_required') {
      return {
        kind,
        stateKind: 'untouched',
        headline: '该归档已加密，请输入备份解密密码',
        detail: rawMessage,
        dataUntouched: true,
        maintenanceLocked: false,
        requiresReinspect: true,
      }
    }
    if (kind === 'invalid_password') {
      return {
        kind,
        stateKind: 'untouched',
        headline: '备份解密密码错误，无法解密归档',
        detail: rawMessage,
        dataUntouched: true,
        maintenanceLocked: false,
        requiresReinspect: true,
      }
    }
    if (kind === 'integrity_check_failed') {
      return {
        kind,
        stateKind: 'untouched',
        headline: '归档完整性或结构校验未通过',
        detail: rawMessage,
        dataUntouched: true,
        maintenanceLocked: false,
        requiresReinspect: true,
      }
    }
    if (kind === 'incompatible_format') {
      return {
        kind,
        stateKind: 'untouched',
        headline: '归档格式或版本不兼容',
        detail: rawMessage,
        dataUntouched: true,
        maintenanceLocked: false,
        requiresReinspect: true,
      }
    }
    return {
      kind,
      stateKind: 'untouched',
      headline: '归档预检未通过（未执行任何恢复）',
      detail: rawMessage,
      dataUntouched: true,
      maintenanceLocked: false,
      requiresReinspect: true,
    }
  }

  switch (kind) {
    case 'confirmation_mismatch':
      return {
        kind,
        stateKind: 'untouched',
        headline: '预检绑定已失效（409 confirmation_mismatch），请重新预检',
        detail:
          rawMessage ||
          '归档摘要或目标实例状态已发生变更，系统已拒绝本次恢复且已作废当前预检结果，请重新预检并核对确认。',
        dataUntouched: true,
        maintenanceLocked: false,
        requiresReinspect: true,
      }
    case 'drain_timeout':
      return {
        kind,
        stateKind: 'untouched',
        headline: '未修改原数据：排空在途任务/日志超时已安全中止',
        detail:
          rawMessage ||
          '等待在途生图任务或异步日志排空超时，服务端已安全中止恢复流程且未修改原业务数据，请在负载平稳后重新预检。',
        dataUntouched: true,
        maintenanceLocked: false,
        requiresReinspect: true,
      }
    case 'safety_snapshot_failed':
      return {
        kind,
        stateKind: 'untouched',
        headline: '未修改原数据：恢复前安全快照创建/校验失败已安全中止',
        detail:
          rawMessage ||
          '恢复前安全快照未能通过创建或校验，服务端已安全中止恢复流程且未修改原业务数据，请检查存储后重新预检。',
        dataUntouched: true,
        maintenanceLocked: false,
        requiresReinspect: true,
      }
    case 'backup_restore_failed':
      return {
        kind,
        stateKind: 'rolled_back',
        headline: '恢复失败（服务端已尝试自动回滚），请核查维护状态后重新预检',
        detail:
          rawMessage ||
          '本次恢复在中途失败并已触发服务端自动回滚流程；请以刷新后的维护状态为准确认已解除维护，确认无误后再决定是否重新预检。',
        dataUntouched: false,
        maintenanceLocked: false,
        requiresReinspect: true,
      }
    case 'rollback_failed':
      return {
        kind,
        stateKind: 'maintenance_locked',
        headline:
          '恢复失败且自动回滚未能确认完整，系统已锁定维护模式，严禁自动解锁，请使用安全快照恢复或人工介入',
        detail:
          rawMessage ||
          '业务数据可能处于不一致状态，维护锁将持续生效直至管理员通过安全快照恢复或人工排查处置。',
        dataUntouched: false,
        maintenanceLocked: true,
        requiresReinspect: true,
      }
    case 'restore_in_progress':
      return {
        kind,
        stateKind: 'untouched',
        headline: '已有另一项备份恢复任务正在执行中（409 restore_in_progress）',
        detail:
          rawMessage ||
          '请勿并发发起恢复操作，请先刷新检查当前维护状态与任务日志。',
        dataUntouched: true,
        maintenanceLocked: false,
        requiresReinspect: true,
      }
    default:
      return {
        kind,
        stateKind: 'failed',
        headline: '备份恢复未成功完成',
        detail: rawMessage || '服务端执行恢复失败，请先刷新核查系统维护状态与归档列表。',
        dataUntouched: false,
        maintenanceLocked: false,
        requiresReinspect: true,
      }
  }
}

/**
 * C07 两步预检与受控恢复弹窗：
 * - 真实信号驱动状态机（idle -> inspecting -> preview_ready -> restoring -> succeeded / failed / outcome_unknown），绝不造假进度条；
 * - 切换目标归档或修改解密密码输入值立即作废既有预检与勾选确认，强制重新预检；
 * - 5 类故障与 outcomeUnknown 精细反馈，严禁任何自动重试；
 * - 恢复成功后立即清零口令、调用 clearConsoleSessionEphemeralState() 与 queryClient.clear()。
 */
export function BackupRestoreDialog({
  target,
  open,
  onOpenChange,
  onRestoreSuccess,
  onMaintenanceStatePossiblyChanged,
  onRefreshAfterUnknown,
}: BackupRestoreDialogProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()

  const targetKey = buildTargetKey(target)
  const [trackedTargetKey, setTrackedTargetKey] = React.useState(targetKey)
  const [trackedOpen, setTrackedOpen] = React.useState(open)

  const [phase, setPhase] = React.useState<RestoreDialogPhase>('idle')
  const [passphrase, setPassphrase] = React.useState('')
  const [passphraseRevealed, setPassphraseRevealed] = React.useState(false)
  const [inspectPreview, setInspectPreview] =
    React.useState<BackupInspectPreview | null>(null)
  const [confirmOverwrite, setConfirmOverwrite] = React.useState(false)
  const [failure, setFailure] = React.useState<RestoreFailureNotice | null>(null)
  const [unknownMessage, setUnknownMessage] = React.useState('')
  const [checkingAfterUnknown, setCheckingAfterUnknown] = React.useState(false)

  // 目标归档切换或重新打开时同步重置预检、勾选、口令与错误状态（硬失效约束）
  if (targetKey !== trackedTargetKey || open !== trackedOpen) {
    setTrackedTargetKey(targetKey)
    setTrackedOpen(open)
    setPhase('idle')
    setPassphrase('')
    setPassphraseRevealed(false)
    setInspectPreview(null)
    setConfirmOverwrite(false)
    setFailure(null)
    setUnknownMessage('')
    setCheckingAfterUnknown(false)
  }

  const mountedRef = React.useRef(true)
  const sessionEpochRef = React.useRef(session.sessionEpoch)
  const inspectAbortRef = React.useRef<AbortController | null>(null)
  const restoreAbortRef = React.useRef<AbortController | null>(null)

  React.useLayoutEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
  })

  const wipeSecretsAndAbort = React.useCallback(() => {
    inspectAbortRef.current?.abort()
    inspectAbortRef.current = null
    restoreAbortRef.current?.abort()
    restoreAbortRef.current = null
    clearBackupSecretInputsInDom('restore')
    if (mountedRef.current) {
      setPassphrase('')
      setPassphraseRevealed(false)
      setConfirmOverwrite(false)
    }
  }, [])

  // 目标变化或关闭时中止在途请求并清空 DOM 密码残留
  React.useEffect(() => {
    if (!open) {
      inspectAbortRef.current?.abort()
      inspectAbortRef.current = null
      restoreAbortRef.current?.abort()
      restoreAbortRef.current = null
      clearBackupSecretInputsInDom('restore')
    }
  }, [open, targetKey])

  // 监听 pagehide、强制导航旁路、会话换代与卸载，确保口令零残留
  React.useEffect(() => {
    mountedRef.current = true
    const handlePageHide = () => {
      wipeSecretsAndAbort()
    }
    window.addEventListener('pagehide', handlePageHide)

    const unsubBypass = onForcedNavigationBypass(() => {
      wipeSecretsAndAbort()
    })

    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        wipeSecretsAndAbort()
        if (mountedRef.current) {
          setInspectPreview(null)
          setFailure(null)
          setUnknownMessage('')
          setPhase('idle')
        }
      }
    })

    return () => {
      mountedRef.current = false
      window.removeEventListener('pagehide', handlePageHide)
      unsubBypass()
      unsubAuth()
      inspectAbortRef.current?.abort()
      inspectAbortRef.current = null
      restoreAbortRef.current?.abort()
      restoreAbortRef.current = null
      clearBackupSecretInputsInDom('restore')
    }
  }, [auth, wipeSecretsAndAbort])

  const isBusy = phase === 'inspecting' || phase === 'restoring'

  const handleRequestClose = (nextOpen: boolean) => {
    if (!nextOpen && isBusy) return
    if (!nextOpen) {
      wipeSecretsAndAbort()
      setInspectPreview(null)
      setFailure(null)
      setUnknownMessage('')
      setPhase('idle')
    }
    onOpenChange(nextOpen)
  }

  const handlePassphraseChange = (nextValue: string) => {
    setPassphrase(nextValue)
    // 预检失效硬约束：只要修改解密密码输入值，立即作废既有预检与覆写确认
    if (
      inspectPreview !== null ||
      confirmOverwrite ||
      phase !== 'idle' ||
      failure !== null ||
      unknownMessage !== ''
    ) {
      setInspectPreview(null)
      setConfirmOverwrite(false)
      setFailure(null)
      setUnknownMessage('')
      setPhase('idle')
    }
  }

  const handleRunInspect = async () => {
    if (!target || isBusy || typeof dataSource.inspectBackup !== 'function') {
      return
    }
    if (target.encrypted && !passphrase.trim()) {
      setFailure({
        kind: 'password_required',
        stateKind: 'untouched',
        headline: '请输入备份解密密码后再执行预检',
        detail: '该备份归档已使用独立密码加密，需要提供正确密码以在隔离暂存区校验清单与摘要。',
        dataUntouched: true,
        maintenanceLocked: false,
        requiresReinspect: true,
      })
      setPhase('failed')
      return
    }

    const startEpoch = sessionEpochRef.current
    inspectAbortRef.current?.abort()
    const controller = new AbortController()
    inspectAbortRef.current = controller

    setPhase('inspecting')
    setInspectPreview(null)
    setConfirmOverwrite(false)
    setFailure(null)
    setUnknownMessage('')

    try {
      const preview = await dataSource.inspectBackup(
        {
          ...(target.id ? { id: target.id } : {}),
          ...(target.fileName ? { fileName: target.fileName } : {}),
          ...(passphrase.length > 0 ? { passphrase } : {}),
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
      setInspectPreview(preview)
      setConfirmOverwrite(false)
      setFailure(null)
      setPhase('preview_ready')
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
        '归档预检失败，请确认归档完整性或备份密码。',
      )
      setInspectPreview(null)
      setConfirmOverwrite(false)
      setFailure(buildFailureNotice(classified.kind, classified.message, 'inspect'))
      setPhase('failed')
    } finally {
      if (inspectAbortRef.current === controller) {
        inspectAbortRef.current = null
      }
    }
  }

  const canConfirmRestore = Boolean(
    target &&
      inspectPreview &&
      phase === 'preview_ready' &&
      (inspectPreview.targetIsBlank || confirmOverwrite) &&
      typeof dataSource.restoreBackup === 'function',
  )

  const handleConfirmRestore = async () => {
    if (
      !target ||
      !inspectPreview ||
      !canConfirmRestore ||
      typeof dataSource.restoreBackup !== 'function'
    ) {
      return
    }

    const startEpoch = sessionEpochRef.current
    restoreAbortRef.current?.abort()
    const controller = new AbortController()
    restoreAbortRef.current = controller

    setPhase('restoring')
    setFailure(null)
    setUnknownMessage('')

    try {
      const result = await dataSource.restoreBackup(
        {
          ...(target.id ? { id: target.id } : {}),
          ...(target.fileName ? { fileName: target.fileName } : {}),
          ...(passphrase.length > 0 ? { passphrase } : {}),
          confirmOverwrite: inspectPreview.targetIsBlank
            ? false
            : confirmOverwrite,
          expectedArchiveSha256: inspectPreview.archiveSha256,
          expectedInstanceId: inspectPreview.targetInstanceId,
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

      // 恢复成功收尾：立即清零口令与状态，清空跨页瞬态与全部 Query 缓存，绝不复活旧会话数据
      clearBackupSecretInputsInDom('restore')
      setPassphrase('')
      setPassphraseRevealed(false)
      setConfirmOverwrite(false)
      setInspectPreview(null)
      setFailure(null)
      setUnknownMessage('')
      setPhase('succeeded')

      clearConsoleSessionEphemeralState()
      queryClient.clear()

      toast.success(
        `逻辑备份 ${result.backupId} 恢复完成（${result.wasBlankTarget ? '空白实例导入' : '原地覆盖恢复'}）`,
      )
      onRestoreSuccess(result)
      onOpenChange(false)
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
        '执行备份恢复失败，请先刷新核查系统维护状态。',
      )

      if (classified.outcomeUnknown) {
        // 进入结果未知锁定态后立即清零口令并作废预检，避免旧预检卡片误导与明文残留
        clearBackupSecretInputsInDom('restore')
        setPassphrase('')
        setPassphraseRevealed(false)
        setInspectPreview(null)
        setConfirmOverwrite(false)
        setPhase('outcome_unknown')
        setUnknownMessage(
          '恢复请求超时或连接中断，结果未知，严禁自动重试！请先刷新核查系统维护状态与操作日志。',
        )
        setFailure(null)
        toast.error('恢复结果未知，已锁定重试，请先刷新核查维护状态与操作日志')
        onMaintenanceStatePossiblyChanged()
        return
      }

      const notice = buildFailureNotice(
        classified.kind,
        classified.message,
        'restore',
      )
      // 任何恢复失败统一作废本次预检与覆写确认，确保必须先核查维护态再重新预检，杜绝状态自相矛盾
      setInspectPreview(null)
      setConfirmOverwrite(false)
      setFailure(notice)
      setPhase('failed')

      if (classified.kind === 'confirmation_mismatch') {
        toast.warning('预检摘要或目标实例已变更（409），已作废本次预检，请重新预检')
        return
      }

      if (classified.kind === 'rollback_failed') {
        toast.error('恢复失败且自动回滚未能确认完整，系统已锁定维护模式')
        onMaintenanceStatePossiblyChanged()
        return
      }

      // drain_timeout / safety_snapshot_failed / backup_restore_failed / restore_in_progress 均回调刷新维护态
      toast.error(notice.headline)
      onMaintenanceStatePossiblyChanged()
    } finally {
      if (restoreAbortRef.current === controller) {
        restoreAbortRef.current = null
      }
    }
  }

  const handleRefreshUnknownStatus = async () => {
    if (checkingAfterUnknown) return
    setCheckingAfterUnknown(true)
    try {
      await Promise.resolve(
        onRefreshAfterUnknown
          ? onRefreshAfterUnknown()
          : onMaintenanceStatePossiblyChanged(),
      )
    } finally {
      if (mountedRef.current) {
        setCheckingAfterUnknown(false)
      }
    }
  }

  const targetBackendLabel = formatBackendLabel(
    inspectPreview?.impactSummary.targetBackend,
  )
  const sourceBackendLabel = formatBackendLabel(
    inspectPreview?.manifest.sourceBackend ??
      inspectPreview?.impactSummary.sourceBackend,
  )
  const previewDomainCounts = React.useMemo(
    () => formatDomainCountsList(inspectPreview?.manifest.domainCounts),
    [inspectPreview],
  )
  const targetSourceBackendLabel = formatBackendLabel(target?.sourceBackend)

  const phaseBadge = React.useMemo(() => {
    switch (phase) {
      case 'inspecting':
        return { label: '正在隔离预检…', variant: 'info' as const }
      case 'preview_ready':
        return { label: '预检已通过 · 待确认', variant: 'normal' as const }
      case 'restoring':
        return { label: '服务端受控恢复中…', variant: 'info' as const }
      case 'outcome_unknown':
        return { label: '结果未知 · 已锁重试', variant: 'limited' as const }
      case 'failed':
        return {
          label:
            failure?.stateKind === 'maintenance_locked'
              ? '维护锁待人工介入'
              : failure?.stateKind === 'rolled_back'
                ? '恢复失败 · 已尝试回滚'
                : failure?.stateKind === 'untouched'
                  ? '已中止 · 未改原数据'
                  : '执行失败',
          variant: 'abnormal' as const,
        }
      case 'succeeded':
        return { label: '恢复已完成', variant: 'normal' as const }
      default:
        return { label: '待执行预检', variant: 'neutral' as const }
    }
  }, [failure, phase])

  return (
    <Dialog open={open} onOpenChange={handleRequestClose}>
      <DialogContent
        side="center"
        hideCloseButton={isBusy}
        data-slot="backup-restore-dialog"
        data-phase={phase}
        onEscapeKeyDown={(event) => {
          if (isBusy) event.preventDefault()
        }}
        onPointerDownOutside={(event) => {
          if (isBusy) event.preventDefault()
        }}
        className="flex max-h-[88dvh] w-[min(640px,calc(100vw-24px))] flex-col gap-0 overflow-hidden p-0"
      >
        <DialogHeader className="border-b border-[var(--border)] px-5 py-4 pr-11">
          <div className="flex flex-wrap items-center gap-2">
            <DialogTitle>归档预检与受控恢复</DialogTitle>
            <Badge variant={phaseBadge.variant}>{phaseBadge.label}</Badge>
          </div>
          <DialogDescription>
            先在隔离暂存区只读校验完整性、版本与影响范围，再显式确认执行恢复。预检阶段绝不修改当前业务数据。
          </DialogDescription>
        </DialogHeader>

        <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
          {/* 1. 目标归档元信息（严格只展示服务端实际返回字段） */}
          {target && (
            <section
              aria-label="目标归档信息"
              className="rounded-xl border border-[var(--border)] bg-[var(--canvas)]/65 px-3.5 py-3 text-[12.5px]"
            >
              <div className="flex flex-wrap items-center gap-1.5">
                <FileArchive
                  className="size-4 shrink-0 text-[var(--primary)]"
                  aria-hidden="true"
                />
                <span className="break-all font-mono-tech font-semibold text-[var(--foreground)]">
                  {target.fileName || target.id}
                </span>
                {target.formatVersion && (
                  <Badge variant="neutral">{target.formatVersion}</Badge>
                )}
                <Badge variant={target.encrypted ? 'primary' : 'neutral'}>
                  {target.encrypted ? '已加密' : '明文'}
                </Badge>
                {target.isSafetySnapshot && (
                  <Badge variant="info">安全快照</Badge>
                )}
                {targetSourceBackendLabel && (
                  <Badge variant="neutral">{targetSourceBackendLabel}</Badge>
                )}
                {target.appVersion && (
                  <Badge variant="neutral">v{target.appVersion}</Badge>
                )}
              </div>
              <p className="mt-1.5 text-[12px] text-[var(--muted-foreground)] num-tabular">
                大小 {formatBackupBytes(target.sizeBytes)}
                {target.fileCount !== null ? ` · ${target.fileCount} 个条目` : ''}
                {target.createdAt
                  ? ` · ${formatBackupDateTime(target.createdAt)}`
                  : ''}
              </p>
            </section>
          )}

          {/* 2. 加密归档解密密码（含列表滞后触发 password_required 兜底；改密立即作废预检） */}
          {(target?.encrypted ||
            failure?.kind === 'password_required' ||
            failure?.kind === 'invalid_password') && (
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <label
                  htmlFor="backup-restore-passphrase"
                  className="inline-flex items-center gap-1.5 text-[13px] font-medium text-[var(--foreground)]"
                >
                  <KeyRound
                    className="size-3.5 text-[var(--muted-foreground)]"
                    aria-hidden="true"
                  />
                  <span>备份解密密码</span>
                </label>
                <span className="text-[11.5px] text-[var(--muted-foreground)]">
                  修改密码将自动作废当前预检结果
                </span>
              </div>
              <div className="relative">
                <Input
                  id="backup-restore-passphrase"
                  type={passphraseRevealed ? 'text' : 'password'}
                  autoComplete="off"
                  data-backup-secret="restore"
                  value={passphrase}
                  disabled={isBusy || phase === 'outcome_unknown'}
                  placeholder="请输入创建该加密归档时设置的独立密码"
                  className="pr-10"
                  onChange={(e) => handlePassphraseChange(e.target.value)}
                />
                <PasswordEyeButton
                  revealed={passphraseRevealed}
                  disabled={isBusy || phase === 'outcome_unknown'}
                  showLabel="显示解密密码"
                  hideLabel="隐藏解密密码"
                  onToggle={() => setPassphraseRevealed((prev) => !prev)}
                  className="absolute right-1.5 top-1/2 -translate-y-1/2"
                />
              </div>
              <p className="text-[11.5px] text-[var(--subtle-foreground)]">
                密码仅在当前弹窗内存中临时透传，关闭、恢复完成或离开页面时立即清零，绝不缓存或写入日志。
              </p>
            </div>
          )}

          {/* 3. 在途真实状态说明（无虚假进度条） */}
          {phase === 'inspecting' && (
            <div
              role="status"
              data-slot="backup-restore-inspecting"
              className="flex items-center gap-2.5 rounded-xl border border-[var(--status-info-border)] bg-[var(--status-info-bg)]/55 px-3.5 py-3 text-[12.5px] text-[var(--foreground)]"
            >
              <Loader2
                className="size-4 shrink-0 animate-spin text-[var(--status-info)]"
                aria-hidden="true"
              />
              <span>
                正在服务端隔离暂存区执行归档解密、格式与 SHA-256 校验，请等待服务端返回预检摘要…
              </span>
            </div>
          )}

          {phase === 'restoring' && (
            <div
              role="status"
              data-slot="backup-restore-running"
              className="flex items-start gap-2.5 rounded-xl border border-[var(--status-info-border)] bg-[var(--status-info-bg)]/55 px-3.5 py-3 text-[12.5px] text-[var(--foreground)]"
            >
              <Loader2
                className="mt-0.5 size-4 shrink-0 animate-spin text-[var(--status-info)]"
                aria-hidden="true"
              />
              <div className="space-y-0.5">
                <p className="font-medium">
                  服务端正在按顺序执行维护排空、恢复前安全快照与事务恢复…
                </p>
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  请勿关闭页面或重复提交，最终状态以服务端回执与维护状态接口为准。
                </p>
              </div>
            </div>
          )}

          {/* 4. outcomeUnknown 持久锁定告警（绝不自动重试） */}
          {phase === 'outcome_unknown' && (
            <div
              role="alert"
              data-slot="backup-restore-outcome-unknown"
              className="space-y-2.5 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/65 px-4 py-3.5 text-[12.5px]"
            >
              <div className="flex items-start gap-2.5">
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                  aria-hidden="true"
                />
                <div className="min-w-0 space-y-1">
                  <p className="font-semibold text-[var(--foreground)]">
                    {unknownMessage}
                  </p>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    恢复属于高风险非幂等操作：在确认系统当前维护态与操作日志前，已锁定「确认执行恢复」以防止二次写入。
                  </p>
                </div>
              </div>
              <div className="pl-6">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={checkingAfterUnknown}
                  onClick={() => void handleRefreshUnknownStatus()}
                >
                  <RefreshCw
                    className={cn(
                      'size-3.5',
                      checkingAfterUnknown && 'animate-spin',
                    )}
                    aria-hidden="true"
                  />
                  <span>刷新核查状态</span>
                </Button>
              </div>
            </div>
          )}

          {/* 5. 五类故障与预检失败精细反馈 */}
          {failure && (
            <div
              role="alert"
              data-slot="backup-restore-error"
              data-error-kind={failure.kind}
              className={cn(
                'space-y-2 rounded-xl border px-4 py-3.5 text-[12.5px]',
                failure.maintenanceLocked
                  ? 'border-[var(--status-abnormal)] bg-[var(--status-abnormal-bg)]/80'
                  : 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55',
              )}
            >
              <div className="flex items-start gap-2.5">
                <ShieldAlert
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                  aria-hidden="true"
                />
                <div className="min-w-0 space-y-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <p className="font-semibold text-[var(--foreground)]">
                      {failure.headline}
                    </p>
                    {failure.stateKind === 'untouched' && (
                      <Badge variant="normal">原业务数据未修改</Badge>
                    )}
                    {failure.stateKind === 'rolled_back' && (
                      <Badge variant="limited">已尝试自动回滚</Badge>
                    )}
                    {failure.stateKind === 'maintenance_locked' && (
                      <Badge variant="abnormal">维护锁已激活</Badge>
                    )}
                  </div>
                  <p className="break-words text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                    {failure.detail}
                  </p>
                </div>
              </div>
            </div>
          )}

          {/* 6. 预检通过摘要卡与显式确认门禁 */}
          {inspectPreview && (
            <section
              aria-label="预检摘要与影响范围"
              data-slot="backup-inspect-preview"
              className="space-y-3 rounded-xl border border-[var(--border-strong)] bg-[var(--card)] p-4 text-[12.5px]"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-1.5 font-semibold text-[var(--foreground)]">
                  <ShieldCheck
                    className="size-4 text-[var(--status-normal)]"
                    aria-hidden="true"
                  />
                  <span>预检通过 · 影响范围摘要</span>
                </div>
                <Badge
                  variant={inspectPreview.targetIsBlank ? 'info' : 'limited'}
                >
                  {inspectPreview.targetIsBlank
                    ? '空白实例导入'
                    : '原地覆盖恢复'}
                </Badge>
              </div>

              <dl className="grid grid-cols-1 gap-x-4 gap-y-2 text-[12px] sm:grid-cols-2">
                <div>
                  <dt className="text-[var(--muted-foreground)]">归档格式</dt>
                  <dd className="font-mono-tech font-medium text-[var(--foreground)]">
                    {inspectPreview.manifest.formatVersion}
                  </dd>
                </div>

                {inspectPreview.manifest.appVersion && (
                  <div>
                    <dt className="text-[var(--muted-foreground)]">归档应用版本</dt>
                    <dd className="font-mono-tech font-medium text-[var(--foreground)]">
                      v{inspectPreview.manifest.appVersion}
                    </dd>
                  </div>
                )}

                {(sourceBackendLabel || targetBackendLabel) && (
                  <div>
                    <dt className="text-[var(--muted-foreground)]">数据库方向</dt>
                    <dd className="font-medium text-[var(--foreground)]">
                      {sourceBackendLabel && targetBackendLabel
                        ? `${sourceBackendLabel} → ${targetBackendLabel}`
                        : (sourceBackendLabel ?? targetBackendLabel)}
                    </dd>
                  </div>
                )}

                <div>
                  <dt className="text-[var(--muted-foreground)]">内容模式</dt>
                  <dd className="font-medium text-[var(--foreground)]">
                    {inspectPreview.manifest.includeImages
                      ? '完整备份（含本地原图）'
                      : '仅业务数据'}
                  </dd>
                </div>

                {inspectPreview.manifest.createdAt && (
                  <div>
                    <dt className="text-[var(--muted-foreground)]">归档创建时间</dt>
                    <dd className="num-tabular text-[var(--foreground)]">
                      {formatBackupDateTime(inspectPreview.manifest.createdAt)}
                    </dd>
                  </div>
                )}

                {(inspectPreview.manifest.imageCount !== null ||
                  inspectPreview.manifest.imageBytes !== null) && (
                  <div>
                    <dt className="text-[var(--muted-foreground)]">归档内图片</dt>
                    <dd className="num-tabular font-medium text-[var(--foreground)]">
                      {inspectPreview.manifest.imageCount !== null
                        ? `${inspectPreview.manifest.imageCount} 张`
                        : ''}
                      {inspectPreview.manifest.imageCount !== null &&
                      inspectPreview.manifest.imageBytes !== null
                        ? ' · '
                        : ''}
                      {inspectPreview.manifest.imageBytes !== null
                        ? formatBackupBytes(inspectPreview.manifest.imageBytes)
                        : ''}
                    </dd>
                  </div>
                )}

                <div className="sm:col-span-2">
                  <dt className="text-[var(--muted-foreground)]">
                    归档 SHA-256 摘要（悬停查看完整值）
                  </dt>
                  <dd
                    title={inspectPreview.archiveSha256}
                    data-sha256={inspectPreview.archiveSha256}
                    className="break-all font-mono-tech text-[11.5px] text-[var(--foreground)]"
                  >
                    {truncateSha256(inspectPreview.archiveSha256, 24)}
                  </dd>
                </div>

                <div className="sm:col-span-2">
                  <dt className="text-[var(--muted-foreground)]">
                    目标实例标识（target_instance_id）
                  </dt>
                  <dd className="break-all font-mono-tech text-[11.5px] text-[var(--foreground)]">
                    {inspectPreview.targetInstanceId}
                  </dd>
                </div>
              </dl>

              {previewDomainCounts.length > 0 && (
                <div className="space-y-1 border-t border-[var(--border)]/75 pt-2.5">
                  <p className="text-[11.5px] font-medium text-[var(--muted-foreground)]">
                    归档内数据域记录数
                  </p>
                  <div className="flex flex-wrap gap-1.5">
                    {previewDomainCounts.map((entry) => (
                      <Badge
                        key={entry.key}
                        variant="neutral"
                        className="num-tabular"
                      >
                        {entry.label} {entry.count}
                      </Badge>
                    ))}
                  </div>
                </div>
              )}

              {inspectPreview.impactSummary.missingImagesHint && (
                <div
                  role="note"
                  className="rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3 py-2 text-[12px] text-[var(--foreground)]"
                >
                  <span className="font-semibold">缺图提示：</span>
                  {inspectPreview.impactSummary.missingImagesHint}
                </div>
              )}

              {inspectPreview.warnings.length > 0 && (
                <div className="space-y-1 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-3 py-2 text-[12px] text-[var(--foreground)]">
                  <p className="font-semibold text-[var(--status-limited)]">
                    风险与回退提示
                  </p>
                  <ul className="list-disc space-y-0.5 pl-4 text-[var(--muted-foreground)]">
                    {inspectPreview.warnings.map((warn, idx) => (
                      <li key={idx}>{warn}</li>
                    ))}
                  </ul>
                </div>
              )}

              <p className="rounded-lg border border-[var(--border)] bg-[var(--canvas)]/60 px-3 py-2 text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
                恢复保障说明：恢复保留当前实例数据库连接、实例标识与管理员密码；非空覆盖会自动进入维护模式并先创建恢复前安全快照；恢复不是常规 UI 撤销。
              </p>

              {/* 非空目标强制勾选覆写确认门禁 */}
              {!inspectPreview.targetIsBlank ? (
                <label
                  htmlFor="backup-restore-confirm-overwrite"
                  className={cn(
                    'flex cursor-pointer items-start gap-2.5 rounded-lg border px-3 py-2.5 transition-colors',
                    confirmOverwrite
                      ? 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/50'
                      : 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/35',
                    isBusy && 'cursor-not-allowed opacity-60',
                  )}
                >
                  <Checkbox
                    id="backup-restore-confirm-overwrite"
                    checked={confirmOverwrite}
                    disabled={isBusy}
                    onCheckedChange={(state) =>
                      setConfirmOverwrite(state === true)
                    }
                    className="mt-0.5"
                  />
                  <span className="text-[12.5px] leading-relaxed font-medium text-[var(--foreground)]">
                    我已核对归档摘要与影响范围，确认进入维护模式、先创建安全快照并原地覆盖当前业务数据
                  </span>
                </label>
              ) : (
                <div className="flex items-center gap-2 rounded-lg border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/45 px-3 py-2 text-[12px] text-[var(--foreground)]">
                  <CheckCircle2
                    className="size-4 shrink-0 text-[var(--status-normal)]"
                    aria-hidden="true"
                  />
                  <span>
                    当前目标为空白实例，无需覆盖现有业务数据；请核对上方摘要后点击「确认执行导入」。
                  </span>
                </div>
              )}
            </section>
          )}
        </div>

        <DialogFooter className="border-t border-[var(--border)] px-5 py-3.5">
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={isBusy}
            onClick={() => handleRequestClose(false)}
          >
            取消
          </Button>
          <Button
            type="button"
            variant="secondary"
            size="sm"
            disabled={
              !target ||
              isBusy ||
              phase === 'outcome_unknown' ||
              typeof dataSource.inspectBackup !== 'function'
            }
            onClick={() => void handleRunInspect()}
          >
            {phase === 'inspecting' && (
              <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
            )}
            <span>
              {phase === 'inspecting'
                ? '预检校验中…'
                : inspectPreview || failure?.requiresReinspect
                  ? '重新预检'
                  : '执行预检'}
            </span>
          </Button>
          <Button
            type="button"
            variant={inspectPreview?.targetIsBlank ? 'primary' : 'destructive'}
            size="sm"
            disabled={!canConfirmRestore}
            aria-busy={phase === 'restoring' || undefined}
            onClick={() => void handleConfirmRestore()}
          >
            {phase === 'restoring' && (
              <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
            )}
            <span>
              {phase === 'restoring'
                ? '正在执行恢复…'
                : inspectPreview?.targetIsBlank
                  ? '确认执行导入'
                  : '确认执行恢复'}
            </span>
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

import * as React from 'react'
import {
  AlertTriangle,
  CheckCircle2,
  Info,
  Loader2,
  RefreshCw,
  RotateCcw,
  Save,
  ShieldAlert,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  ProxyAggregateSnapshot,
  ProxyGroupRecord,
  ProxyProfileRecord,
  ProxyRuntimeSnapshot,
  ProxySettingsSnapshot,
  ProxySettingsUpdateInput,
  ProxySettingsUpdateResult,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import {
  ConfirmActionDialog,
  type ConfirmActionSummaryItem,
} from '@/components/console/ConfirmActionDialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { ProxyRuntimeStrip } from './ProxyRuntimeStrip'
import {
  HONEST_FALLBACK_NOTICE,
  buildEgressDeltaPatch,
  classifyProxyError,
  containsMaskedProxyToken,
  createProxyIdempotencyKey,
  formatEgressDisplayLabel,
  hasProxyCredentials,
  isEgressFormDirty,
  maskProxyUrlForDisplay,
  parseEgressFormDraft,
  verifyProxySettingsReadBack,
  type DefaultEgressMode,
  type EgressFieldDraft,
  type EgressFormDraft,
  type FallbackEgressMode,
} from './proxyHelpers'

export interface EgressSettingsSectionHandle {
  resetDraft: () => void
  clearSensitiveInputs: () => void
}

export interface EgressSettingsSectionProps {
  settings: ProxySettingsSnapshot | undefined
  settingsLoading: boolean
  settingsError: string | null
  groups: readonly ProxyGroupRecord[]
  profiles: readonly ProxyProfileRecord[]
  runtime: ProxyRuntimeSnapshot | undefined
  aggregate: ProxyAggregateSnapshot | undefined
  runtimeError: boolean
  aggregateError: boolean
  runtimeLoading: boolean
  canWrite: boolean
  isDemoMode: boolean
  sessionEpoch: number
  onRetryReadSettings: () => Promise<ProxySettingsSnapshot | null>
  onSubmitSettings: (
    input: ProxySettingsUpdateInput,
  ) => Promise<ProxySettingsUpdateResult>
  onAfterSettingsSaved: (
    readBack: ProxySettingsSnapshot | null,
    writeResult: ProxySettingsUpdateResult,
  ) => Promise<void>
  onDirtyChange: (dirty: boolean) => void
  onSavingChange: (saving: boolean) => void
}

interface EgressDraftSession {
  /** 冻结的设置基线，后台刷新不得覆盖 */
  base: ProxySettingsSnapshot
  /** 冻结的 settings 域版本号（0 合法） */
  frozenGeneration: number
  /** 当前草稿 */
  draft: EgressFormDraft
}

interface EgressConflictState {
  previousGeneration: number
  latestSettings: ProxySettingsSnapshot | null
  reloadError: string | null
  /** 仅记录管理员主动改动的字段，冲突确认重提时绝不覆盖对方已改的未触碰字段 */
  requestedPatch: { proxy?: string; fallbackProxy?: string }
  conflictGenerationHint: number | null
}

interface PendingConfirmPayload {
  patch: { proxy?: string; fallbackProxy?: string }
  expectedGeneration: number
  baseForCompare: ProxySettingsSnapshot
  isConflictReapply: boolean
}

type FeedbackNotice =
  | { tone: 'success'; message: string; details?: string[] }
  | { tone: 'warning'; message: string; details?: string[] }
  | { tone: 'error'; message: string; details?: string[] }

const EMPTY_SELECT_SENTINEL = '__none__'

export const EgressSettingsSection = React.forwardRef<
  EgressSettingsSectionHandle,
  EgressSettingsSectionProps
>(function EgressSettingsSection(
  {
    settings,
    settingsLoading,
    settingsError,
    groups,
    profiles,
    runtime,
    aggregate,
    runtimeError,
    aggregateError,
    runtimeLoading,
    canWrite,
    isDemoMode,
    sessionEpoch,
    onRetryReadSettings,
    onSubmitSettings,
    onAfterSettingsSaved,
    onDirtyChange,
    onSavingChange,
  },
  ref,
) {
  const [draftSession, setDraftSession] =
    React.useState<EgressDraftSession | null>(null)
  const [validationErrors, setValidationErrors] = React.useState<{
    proxy?: string
    fallbackProxy?: string
  }>({})
  const [feedback, setFeedback] = React.useState<FeedbackNotice | null>(null)
  const [conflictState, setConflictState] =
    React.useState<EgressConflictState | null>(null)
  const [outcomeUnknownLocked, setOutcomeUnknownLocked] = React.useState(false)
  const [retryingRead, setRetryingRead] = React.useState(false)
  const [saving, setSaving] = React.useState(false)
  const [confirmPayload, setConfirmPayload] =
    React.useState<PendingConfirmPayload | null>(null)

  const savingRef = React.useRef(false)
  const opSeqRef = React.useRef(0)
  const mountedRef = React.useRef(true)
  const epochRef = React.useRef(sessionEpoch)
  const draftSessionRef = React.useRef<EgressDraftSession | null>(draftSession)

  React.useLayoutEffect(() => {
    epochRef.current = sessionEpoch
    draftSessionRef.current = draftSession
  })

  React.useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const applyDraftSession = React.useCallback(
    (next: EgressDraftSession | null) => {
      draftSessionRef.current = next
      setDraftSession(next)
      const dirty =
        next !== null && isEgressFormDirty(next.base, next.draft)
      onDirtyChange(dirty)
    },
    [onDirtyChange],
  )

  const applySaving = React.useCallback(
    (next: boolean) => {
      savingRef.current = next
      setSaving(next)
      onSavingChange(next)
    },
    [onSavingChange],
  )

  const clearSensitiveInputs = React.useCallback(() => {
    setConfirmPayload(null)
    const cur = draftSessionRef.current
    if (!cur) return
    const nextDefault = hasProxyCredentials(cur.draft.defaultEgress.customUrl)
      ? { ...cur.draft.defaultEgress, customUrl: '' }
      : cur.draft.defaultEgress
    const nextFallback = hasProxyCredentials(cur.draft.fallbackEgress.customUrl)
      ? { ...cur.draft.fallbackEgress, customUrl: '' }
      : cur.draft.fallbackEgress
    if (
      nextDefault !== cur.draft.defaultEgress ||
      nextFallback !== cur.draft.fallbackEgress
    ) {
      applyDraftSession({
        ...cur,
        draft: {
          defaultEgress: nextDefault,
          fallbackEgress: nextFallback,
        },
      })
    }
  }, [applyDraftSession])

  const resetDraft = React.useCallback(() => {
    setConfirmPayload(null)
    setValidationErrors({})
    setConflictState(null)
    setOutcomeUnknownLocked(false)
    applyDraftSession(null)
  }, [applyDraftSession])

  React.useImperativeHandle(
    ref,
    () => ({
      resetDraft,
      clearSensitiveInputs,
    }),
    [resetDraft, clearSensitiveInputs],
  )

  const settingsGeneration = settings?.generation ?? null
  const hasValidSettingsGeneration = isValidGeneration(settingsGeneration)

  // 未进入编辑时直接展示最新权威 settings；一旦开始编辑则冻结 base 与 frozenGeneration
  const effectiveBase = draftSession?.base ?? settings ?? null
  const effectiveDraft: EgressFormDraft = React.useMemo(() => {
    if (draftSession) return draftSession.draft
    if (settings) return parseEgressFormDraft(settings)
    return {
      defaultEgress: { mode: 'unset', groupId: '', profileId: '', customUrl: '' },
      fallbackEgress: {
        mode: 'disabled',
        groupId: '',
        profileId: '',
        customUrl: '',
      },
    }
  }, [draftSession, settings])

  const isDirty = React.useMemo(() => {
    if (!draftSession) return false
    return isEgressFormDirty(draftSession.base, draftSession.draft)
  }, [draftSession])

  const writesDisabledReason: string | null = React.useMemo(() => {
    if (isDemoMode) return '只读预览模式下出口配置不可修改。'
    if (!canWrite) return '当前数据源未启用出口设置写入能力。'
    if (settingsError) return '出口设置读取失败，已禁用写入；请先刷新读取。'
    if (!settings) return '正在读取出口配置与 settings 版本号…'
    if (!hasValidSettingsGeneration) {
      return '服务端未返回有效的 settings 版本号（generation），已阻止保存以防止盲覆盖，请先刷新核对。'
    }
    return null
  }, [
    isDemoMode,
    canWrite,
    settingsError,
    settings,
    hasValidSettingsGeneration,
  ])

  const isWriteAllowed = writesDisabledReason === null
  const egressControlsDisabled =
    !isWriteAllowed || saving || outcomeUnknownLocked || conflictState !== null

  const updateDraft = (updater: (prev: EgressFormDraft) => EgressFormDraft) => {
    if (
      !settings ||
      !hasValidSettingsGeneration ||
      !canWrite ||
      isDemoMode ||
      conflictState !== null ||
      outcomeUnknownLocked
    ) {
      return
    }
    setFeedback(null)
    setValidationErrors({})

    const currentSession: EgressDraftSession = draftSession ?? {
      base: settings,
      frozenGeneration: settings.generation as number,
      draft: parseEgressFormDraft(settings),
    }
    const nextDraft = updater(currentSession.draft)
    applyDraftSession({
      ...currentSession,
      draft: nextDraft,
    })
  }

  const updateDefaultField = (
    patch: Partial<EgressFieldDraft<DefaultEgressMode>>,
  ) => {
    updateDraft((prev) => ({
      ...prev,
      defaultEgress: { ...prev.defaultEgress, ...patch },
    }))
  }

  const updateFallbackField = (
    patch: Partial<EgressFieldDraft<FallbackEgressMode>>,
  ) => {
    updateDraft((prev) => ({
      ...prev,
      fallbackEgress: { ...prev.fallbackEgress, ...patch },
    }))
  }

  const handleRequestSave = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!isWriteAllowed || savingRef.current || outcomeUnknownLocked) return
    if (!draftSession || !isDirty) return

    const delta = buildEgressDeltaPatch(draftSession.base, draftSession.draft)
    if (!delta.ok) {
      setValidationErrors(delta.errors)
      setFeedback(null)
      return
    }
    if (delta.changedCount === 0) {
      setValidationErrors({})
      return
    }

    setValidationErrors({})
    setConfirmPayload({
      patch: delta.patch,
      expectedGeneration: draftSession.frozenGeneration,
      baseForCompare: draftSession.base,
      isConflictReapply: false,
    })
  }

  const handleRequestConflictReapply = () => {
    if (
      !conflictState ||
      !conflictState.latestSettings ||
      !isValidGeneration(conflictState.latestSettings.generation) ||
      savingRef.current ||
      outcomeUnknownLocked
    ) {
      return
    }
    if (
      conflictState.requestedPatch.proxy === undefined &&
      conflictState.requestedPatch.fallbackProxy === undefined
    ) {
      return
    }
    setConfirmPayload({
      patch: conflictState.requestedPatch,
      expectedGeneration: conflictState.latestSettings.generation,
      baseForCompare: conflictState.latestSettings,
      isConflictReapply: true,
    })
  }

  const executeSettingsSave = async () => {
    const payload = confirmPayload
    if (!payload || savingRef.current) return

    const opSeq = ++opSeqRef.current
    const startEpoch = epochRef.current
    const idempotencyKey = createProxyIdempotencyKey('settings')
    applySaving(true)
    setFeedback(null)

    try {
      const writeResult = await onSubmitSettings({
        ...payload.patch,
        expectedGeneration: payload.expectedGeneration,
        idempotencyKey,
      })

      if (
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== opSeqRef.current
      ) {
        return
      }

      setConfirmPayload(null)

      // HTTP 200 后立即回读权威 settings 核对公开字段与版本变化
      let readBack: ProxySettingsSnapshot | null = null
      let readBackFailed = false
      try {
        readBack = await onRetryReadSettings()
      } catch {
        readBackFailed = true
      }

      if (
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== opSeqRef.current
      ) {
        return
      }

      await onAfterSettingsSaved(readBack, writeResult)

      if (
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== opSeqRef.current
      ) {
        return
      }

      setConflictState(null)
      setOutcomeUnknownLocked(false)
      // 保存完成后立即释放草稿与任何已输入的明文口令
      applyDraftSession(null)

      if (readBackFailed || !readBack) {
        const msg =
          '出口配置已提交返回成功，但即时回读确认失败；请点击页面刷新核对最新生效状态，切勿重复提交。'
        setFeedback({ tone: 'warning', message: msg })
        toast.warning('出口配置已提交，但回读刷新失败，请手动刷新核对')
        return
      }

      const verification = verifyProxySettingsReadBack(
        payload.patch,
        payload.baseForCompare,
        writeResult,
        readBack,
      )

      if (!verification.verified) {
        setFeedback({
          tone: 'error',
          message: verification.message,
          details: verification.detailNotes,
        })
        toast.error('回读核对发现配置未按预期生效，请查看页面提示')
        return
      }

      setFeedback({
        tone: verification.detailNotes.length > 0 ? 'warning' : 'success',
        message: verification.message,
        details: verification.detailNotes,
      })
      if (verification.hasCredentials) {
        toast.success(
          '设置已提交并核对公开字段与版本变化（凭据不回显）',
        )
      } else {
        toast.success('出口配置已保存并回读确认')
      }
    } catch (error) {
      if (
        isAbortError(error) ||
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== opSeqRef.current
      ) {
        return
      }

      setConfirmPayload(null)
      const classified = classifyProxyError(
        error,
        '保存默认/备用出口配置失败，请检查配置后重试。',
      )

      if (classified.kind === 'outcome_unknown') {
        setConflictState(null)
        setOutcomeUnknownLocked(true)
        setFeedback({
          tone: 'error',
          message: classified.message,
        })
        toast.error('提交结果未知，已锁定重复提交，请先刷新核对')
        return
      }

      if (classified.kind === 'idempotency_conflict') {
        setFeedback({
          tone: 'error',
          message: classified.message,
        })
        toast.error('幂等键冲突，已中止重放，请先刷新核对状态')
        return
      }

      if (classified.kind === 'generation_conflict') {
        // 保留草稿，立即重载权威 settings，展示字段差异供管理员确认仅重提自己修改的字段
        let latest: ProxySettingsSnapshot | null = null
        let reloadErrMsg: string | null = null
        try {
          latest = await onRetryReadSettings()
          if (!latest) {
            reloadErrMsg = '未能读取服务端最新出口设置，请手动刷新后再处理。'
          }
        } catch (reloadErr) {
          reloadErrMsg = classifyProxyError(
            reloadErr,
            '重新读取最新出口设置失败，请手动刷新后再试。',
          ).message
        }

        if (
          !mountedRef.current ||
          epochRef.current !== startEpoch ||
          opSeq !== opSeqRef.current
        ) {
          return
        }

        setConflictState({
          previousGeneration: payload.expectedGeneration,
          latestSettings: latest,
          reloadError: reloadErrMsg,
          requestedPatch: payload.patch,
          conflictGenerationHint: classified.conflictGeneration,
        })
        setFeedback({
          tone: 'warning',
          message: classified.message,
        })
        toast.warning('出口设置版本冲突（409），已保留草稿并加载服务端差异')
        return
      }

      setFeedback({
        tone: 'error',
        message: classified.message,
      })
      toast.error(classified.message)
    } finally {
      if (mountedRef.current && opSeq === opSeqRef.current) {
        applySaving(false)
      }
    }
  }

  const handleRetryReadSettings = async () => {
    if (retryingRead) return
    const startEpoch = epochRef.current
    setRetryingRead(true)
    setFeedback(null)
    try {
      const latest = await onRetryReadSettings()
      if (!mountedRef.current || epochRef.current !== startEpoch) return
      if (latest) {
        toast.info('已重新读取出口配置')
      } else {
        const msg = '未能读取最新出口配置，请稍后重试。'
        setFeedback({ tone: 'error', message: msg })
        toast.error(msg)
      }
    } catch (error) {
      if (
        isAbortError(error) ||
        !mountedRef.current ||
        epochRef.current !== startEpoch
      ) {
        return
      }
      const classified = classifyProxyError(
        error,
        '重新读取出口配置失败，请稍后重试。',
      )
      setFeedback({ tone: 'error', message: classified.message })
      toast.error(classified.message)
    } finally {
      if (mountedRef.current && epochRef.current === startEpoch) {
        setRetryingRead(false)
      }
    }
  }

  const handleRefreshAfterUnknown = async () => {
    if (retryingRead) return
    const startEpoch = epochRef.current
    setRetryingRead(true)
    setFeedback(null)
    try {
      const latest = await onRetryReadSettings()
      if (!mountedRef.current || epochRef.current !== startEpoch) return
      if (latest) {
        setOutcomeUnknownLocked(false)
        setConflictState(null)
        applyDraftSession(null)
        toast.info('已刷新出口配置，请核对当前最新状态')
      } else {
        const msg =
          '未能读取最新出口配置，当前锁定状态与草稿已保留，请稍后重试。'
        setFeedback({ tone: 'error', message: msg })
        toast.error(msg)
      }
    } catch (error) {
      if (
        isAbortError(error) ||
        !mountedRef.current ||
        epochRef.current !== startEpoch
      ) {
        return
      }
      const classified = classifyProxyError(
        error,
        '刷新出口配置失败，当前锁定状态与草稿已保留，请稍后重试。',
      )
      setFeedback({ tone: 'error', message: classified.message })
      toast.error(classified.message)
    } finally {
      if (mountedRef.current && epochRef.current === startEpoch) {
        setRetryingRead(false)
      }
    }
  }

  const confirmSummaryItems = React.useMemo<ConfirmActionSummaryItem[]>(() => {
    if (!confirmPayload) return []
    const items: ConfirmActionSummaryItem[] = []
    if (confirmPayload.patch.proxy !== undefined) {
      items.push({
        label: '默认出口（原值）',
        value: formatEgressDisplayLabel(
          confirmPayload.baseForCompare.proxy,
          'default',
          groups,
          profiles,
        ),
      })
      items.push({
        label: '默认出口（新值）',
        value: formatEgressDisplayLabel(
          confirmPayload.patch.proxy,
          'default',
          groups,
          profiles,
        ),
        tone: 'warning',
      })
    }
    if (confirmPayload.patch.fallbackProxy !== undefined) {
      items.push({
        label: '备用出口（原值）',
        value: formatEgressDisplayLabel(
          confirmPayload.baseForCompare.fallbackProxy,
          'fallback',
          groups,
          profiles,
        ),
      })
      items.push({
        label: '备用出口（新值）',
        value: formatEgressDisplayLabel(
          confirmPayload.patch.fallbackProxy,
          'fallback',
          groups,
          profiles,
        ),
        tone: 'warning',
      })
    }
    items.push({
      label: '校验域与版本号',
      value: `settings v${confirmPayload.expectedGeneration}`,
    })
    return items
  }, [confirmPayload, groups, profiles])

  const defaultOriginalMasked = containsMaskedProxyToken(effectiveBase?.proxy)
  const fallbackOriginalMasked = containsMaskedProxyToken(
    effectiveBase?.fallbackProxy,
  )

  const defaultGroupOrphan =
    effectiveDraft.defaultEgress.mode === 'group' &&
    effectiveDraft.defaultEgress.groupId.length > 0 &&
    !groups.some((g) => g.id === effectiveDraft.defaultEgress.groupId)

  const defaultProfileOrphan =
    effectiveDraft.defaultEgress.mode === 'profile' &&
    effectiveDraft.defaultEgress.profileId.length > 0 &&
    !profiles.some((p) => p.id === effectiveDraft.defaultEgress.profileId)

  const fallbackGroupOrphan =
    effectiveDraft.fallbackEgress.mode === 'group' &&
    effectiveDraft.fallbackEgress.groupId.length > 0 &&
    !groups.some((g) => g.id === effectiveDraft.fallbackEgress.groupId)

  const fallbackProfileOrphan =
    effectiveDraft.fallbackEgress.mode === 'profile' &&
    effectiveDraft.fallbackEgress.profileId.length > 0 &&
    !profiles.some((p) => p.id === effectiveDraft.fallbackEgress.profileId)

  return (
    <Card
      aria-labelledby="proxy-egress-heading"
      className="min-w-0 overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)] px-4 py-3">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <h2
              id="proxy-egress-heading"
              className="text-[14px] font-semibold tracking-[-0.01em] text-[var(--foreground)]"
            >
              默认与备用出口配置
            </h2>
            <Badge variant="info" className="h-5 px-1.5 text-[11px]">
              settings 域
              {hasValidSettingsGeneration
                ? ` · v${draftSession?.frozenGeneration ?? settingsGeneration}`
                : ' · 版本未知'}
            </Badge>
            {isDirty && (
              <Badge variant="limited" className="h-5 px-1.5 text-[11px]">
                未保存改动
              </Badge>
            )}
          </div>
          <p className="mt-0.5 text-[12px] text-[var(--muted-foreground)]">
            独立读写全局默认出口与备用出口配置，仅提交实际变更字段，不与代理组域版本号混用。
          </p>
        </div>

        {settingsError && (
          <Button
            variant="outline"
            size="sm"
            disabled={retryingRead}
            onClick={() => void handleRetryReadSettings()}
          >
            <RefreshCw
              className={retryingRead ? 'size-3.5 animate-spin' : 'size-3.5'}
              aria-hidden="true"
            />
            <span>{retryingRead ? '读取中…' : '重试读取'}</span>
          </Button>
        )}
      </div>

      <div className="space-y-4 px-4 py-4">
        {/* 只读运行态与聚合视图状态条 */}
        <ProxyRuntimeStrip
          runtime={runtime}
          aggregate={aggregate}
          runtimeError={runtimeError}
          aggregateError={aggregateError}
          loading={runtimeLoading}
        />

        {/* 读取失败或版本缺失阻断写入提示 */}
        {writesDisabledReason && !isDemoMode && (
          <div
            role="alert"
            className="flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55 px-3 py-2 text-[12px] text-[var(--foreground)]"
          >
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
            <span>{writesDisabledReason}</span>
          </div>
        )}

        {/* 未知结果锁定横幅 */}
        {outcomeUnknownLocked && (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2.5 text-[12px] text-[var(--foreground)]"
          >
            <div className="flex min-w-0 items-start gap-2">
              <ShieldAlert
                className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                aria-hidden="true"
              />
              <span>
                上次出口配置写入结果未知，已锁定再次提交以避免重复写入。请先刷新核对当前服务端配置。
              </span>
            </div>
            <Button
              variant="outline"
              size="sm"
              disabled={retryingRead}
              onClick={() => void handleRefreshAfterUnknown()}
            >
              <RefreshCw
                className={retryingRead ? 'size-3.5 animate-spin' : 'size-3.5'}
                aria-hidden="true"
              />
              <span>{retryingRead ? '刷新中…' : '刷新并核对状态'}</span>
            </Button>
          </div>
        )}

        {/* 409 版本冲突差异对比面板 */}
        {conflictState && (
          <div
            role="alert"
            aria-label="出口配置版本冲突对比"
            className="space-y-3 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 p-3.5 text-[12.5px]"
          >
            <div className="flex items-start gap-2">
              <AlertTriangle
                className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                aria-hidden="true"
              />
              <div className="min-w-0 space-y-0.5">
                <p className="font-medium text-[var(--foreground)]">
                  检测到 settings 域版本冲突（原基线 v
                  {conflictState.previousGeneration}
                  {conflictState.latestSettings &&
                  isValidGeneration(conflictState.latestSettings.generation)
                    ? ` → 服务端最新 v${conflictState.latestSettings.generation}`
                    : conflictState.conflictGenerationHint !== null
                      ? ` → 服务端 v${conflictState.conflictGenerationHint}`
                      : ''}
                  ）
                </p>
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  您的草稿已保留；冲突处理期间下方出口选项已暂时锁定，避免与待重提差量失配。请选择「以最新版本重新应用我的改动」（仅提交您主动改动的字段，不覆盖对方已更新的未触碰字段）或「放弃草稿并加载最新」。
                </p>
              </div>
            </div>

            {conflictState.reloadError ? (
              <div className="rounded-md border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px]">
                {conflictState.reloadError}
              </div>
            ) : conflictState.latestSettings ? (
              <dl className="divide-y divide-[var(--border)] rounded-md border border-[var(--border)] bg-[var(--card)] px-3 text-[12px]">
                <div className="grid grid-cols-1 gap-1 py-2 sm:grid-cols-3 sm:gap-3">
                  <dt className="font-medium text-[var(--muted-foreground)]">
                    默认出口
                  </dt>
                  <dd className="text-[var(--foreground)]">
                    服务端最新：
                    {formatEgressDisplayLabel(
                      conflictState.latestSettings.proxy,
                      'default',
                      groups,
                      profiles,
                    )}
                  </dd>
                  <dd className="text-[var(--foreground)]">
                    {conflictState.requestedPatch.proxy !== undefined ? (
                      <span className="font-medium text-[var(--primary-text)]">
                        你的改动：
                        {formatEgressDisplayLabel(
                          conflictState.requestedPatch.proxy,
                          'default',
                          groups,
                          profiles,
                        )}
                      </span>
                    ) : (
                      <span className="text-[var(--muted-foreground)]">
                        未改动（重提时省略，保留服务端最新）
                      </span>
                    )}
                  </dd>
                </div>

                <div className="grid grid-cols-1 gap-1 py-2 sm:grid-cols-3 sm:gap-3">
                  <dt className="font-medium text-[var(--muted-foreground)]">
                    备用出口
                  </dt>
                  <dd className="text-[var(--foreground)]">
                    服务端最新：
                    {formatEgressDisplayLabel(
                      conflictState.latestSettings.fallbackProxy,
                      'fallback',
                      groups,
                      profiles,
                    )}
                  </dd>
                  <dd className="text-[var(--foreground)]">
                    {conflictState.requestedPatch.fallbackProxy !==
                    undefined ? (
                      <span className="font-medium text-[var(--primary-text)]">
                        你的改动：
                        {formatEgressDisplayLabel(
                          conflictState.requestedPatch.fallbackProxy,
                          'fallback',
                          groups,
                          profiles,
                        )}
                      </span>
                    ) : (
                      <span className="text-[var(--muted-foreground)]">
                        未改动（重提时省略，保留服务端最新）
                      </span>
                    )}
                  </dd>
                </div>
              </dl>
            ) : null}

            <div className="flex flex-wrap items-center justify-end gap-2">
              <Button
                variant="outline"
                size="sm"
                disabled={saving}
                onClick={resetDraft}
              >
                放弃草稿并加载最新
              </Button>
              <Button
                variant="primary"
                size="sm"
                disabled={
                  saving ||
                  outcomeUnknownLocked ||
                  !conflictState.latestSettings ||
                  !isValidGeneration(conflictState.latestSettings.generation)
                }
                onClick={handleRequestConflictReapply}
              >
                以最新版本重新应用我的改动
              </Button>
            </div>
          </div>
        )}

        {/* 操作结果反馈条 */}
        {feedback && (
          <div
            role={feedback.tone === 'error' ? 'alert' : 'status'}
            className={
              feedback.tone === 'error'
                ? 'flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] text-[var(--foreground)]'
                : feedback.tone === 'warning'
                  ? 'flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55 px-3 py-2 text-[12px] text-[var(--foreground)]'
                  : 'flex items-start gap-2 rounded-lg border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)] px-3 py-2 text-[12px] text-[var(--foreground)]'
            }
          >
            {feedback.tone === 'success' ? (
              <CheckCircle2
                className="mt-0.5 size-4 shrink-0 text-[var(--status-normal)]"
                aria-hidden="true"
              />
            ) : (
              <AlertTriangle
                className={
                  feedback.tone === 'error'
                    ? 'mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]'
                    : 'mt-0.5 size-4 shrink-0 text-[var(--status-limited)]'
                }
                aria-hidden="true"
              />
            )}
            <div className="min-w-0 space-y-1">
              <p>{feedback.message}</p>
              {feedback.details && feedback.details.length > 0 && (
                <ul className="list-disc pl-4 text-[11.5px] text-[var(--muted-foreground)]">
                  {feedback.details.map((note) => (
                    <li key={note}>{note}</li>
                  ))}
                </ul>
              )}
            </div>
          </div>
        )}

        {settingsLoading && !settings ? (
          <div
            className="grid grid-cols-1 gap-4 md:grid-cols-2"
            aria-busy="true"
            aria-label="正在加载出口配置"
          >
            <div className="console-skeleton h-28 rounded-lg" />
            <div className="console-skeleton h-28 rounded-lg" />
          </div>
        ) : (
          <form
            aria-label="默认与备用出口设置表单"
            onSubmit={handleRequestSave}
            className="space-y-4"
          >
            <div className="grid grid-cols-1 gap-4 divide-y divide-[var(--border)] md:grid-cols-2 md:divide-x md:divide-y-0">
              {/* 默认出口（proxy） */}
              <div className="min-w-0 space-y-2.5 md:pr-4">
                <div className="space-y-0.5">
                  <label
                    htmlFor="default-egress-mode"
                    className="block text-[13px] font-medium text-[var(--foreground)]"
                  >
                    默认出口（proxy）
                  </label>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    未绑定独立代理的账号默认使用此出口；“未显式设置”与“明确直连”语义严格区分。
                  </p>
                </div>

                <Select
                  value={effectiveDraft.defaultEgress.mode}
                  disabled={egressControlsDisabled}
                  onValueChange={(value) => {
                    const nextMode = value as DefaultEgressMode
                    updateDefaultField({
                      mode: nextMode,
                      groupId:
                        nextMode === 'group'
                          ? effectiveDraft.defaultEgress.groupId ||
                            groups[0]?.id ||
                            ''
                          : effectiveDraft.defaultEgress.groupId,
                      profileId:
                        nextMode === 'profile'
                          ? effectiveDraft.defaultEgress.profileId ||
                            profiles[0]?.id ||
                            ''
                          : effectiveDraft.defaultEgress.profileId,
                    })
                  }}
                >
                  <SelectTrigger
                    id="default-egress-mode"
                    aria-label="默认出口模式"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="unset">
                      未显式设置（沿用默认/运行配置）
                    </SelectItem>
                    <SelectItem value="direct">明确直连 (direct)</SelectItem>
                    <SelectItem value="group">绑定代理组 (group:)</SelectItem>
                    <SelectItem value="profile">
                      历史命名配置 (profile:)
                    </SelectItem>
                    <SelectItem value="custom">自定义代理地址</SelectItem>
                  </SelectContent>
                </Select>

                {effectiveDraft.defaultEgress.mode === 'unset' &&
                  settings?.legacyBasicProxy && (
                    <p className="text-[11.5px] text-[var(--muted-foreground)]">
                      当前未显式设置顶层默认出口，系统存在历史{' '}
                      <code className="font-mono-tech">basic.proxy</code>：
                      <span className="font-mono-tech break-all">
                        {maskProxyUrlForDisplay(settings.legacyBasicProxy)}
                      </span>
                    </p>
                  )}

                {effectiveDraft.defaultEgress.mode === 'group' && (
                  <div className="space-y-1">
                    <label
                      htmlFor="default-egress-group"
                      className="block text-[12px] text-[var(--muted-foreground)]"
                    >
                      选择默认代理组
                    </label>
                    <Select
                      value={
                        effectiveDraft.defaultEgress.groupId ||
                        EMPTY_SELECT_SENTINEL
                      }
                      disabled={egressControlsDisabled}
                      onValueChange={(value) =>
                        updateDefaultField({
                          groupId:
                            value === EMPTY_SELECT_SENTINEL ? '' : value,
                        })
                      }
                    >
                      <SelectTrigger
                        id="default-egress-group"
                        aria-label="默认出口代理组"
                        className="w-full"
                      >
                        <SelectValue placeholder="请选择代理组" />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value={EMPTY_SELECT_SENTINEL}>
                          请选择代理组
                        </SelectItem>
                        {groups.map((g) => (
                          <SelectItem key={g.id} value={g.id}>
                            {g.enabled ? g.name : `停用 · ${g.name}`}（{g.id}）
                          </SelectItem>
                        ))}
                        {defaultGroupOrphan && (
                          <SelectItem
                            value={effectiveDraft.defaultEgress.groupId}
                          >
                            已保存引用（当前未找到）：
                            {effectiveDraft.defaultEgress.groupId}
                          </SelectItem>
                        )}
                      </SelectContent>
                    </Select>
                  </div>
                )}

                {effectiveDraft.defaultEgress.mode === 'profile' && (
                  <div className="space-y-1">
                    <label
                      htmlFor="default-egress-profile"
                      className="block text-[12px] text-[var(--muted-foreground)]"
                    >
                      选择命名代理配置
                    </label>
                    <Select
                      value={
                        effectiveDraft.defaultEgress.profileId ||
                        EMPTY_SELECT_SENTINEL
                      }
                      disabled={egressControlsDisabled}
                      onValueChange={(value) =>
                        updateDefaultField({
                          profileId:
                            value === EMPTY_SELECT_SENTINEL ? '' : value,
                        })
                      }
                    >
                      <SelectTrigger
                        id="default-egress-profile"
                        aria-label="默认出口命名配置"
                        className="w-full"
                      >
                        <SelectValue placeholder="请选择命名配置" />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value={EMPTY_SELECT_SENTINEL}>
                          请选择命名配置
                        </SelectItem>
                        {profiles.map((p) => (
                          <SelectItem key={p.id} value={p.id}>
                            {p.enabled ? p.name : `停用 · ${p.name}`}（{p.id}）
                          </SelectItem>
                        ))}
                        {defaultProfileOrphan && (
                          <SelectItem
                            value={effectiveDraft.defaultEgress.profileId}
                          >
                            历史命名引用：
                            {effectiveDraft.defaultEgress.profileId}
                          </SelectItem>
                        )}
                      </SelectContent>
                    </Select>
                  </div>
                )}

                {effectiveDraft.defaultEgress.mode === 'custom' && (
                  <div className="space-y-1">
                    <label
                      htmlFor="default-egress-custom"
                      className="block text-[12px] text-[var(--muted-foreground)]"
                    >
                      默认出口自定义代理地址
                    </label>
                    <Input
                      id="default-egress-custom"
                      aria-label="默认出口自定义代理地址"
                      value={effectiveDraft.defaultEgress.customUrl}
                      disabled={egressControlsDisabled}
                      autoComplete="off"
                      spellCheck={false}
                      placeholder="http://127.0.0.1:7890 或 socks5h://user:pass@host:1080"
                      className="font-mono-tech text-[12.5px]"
                      onChange={(event) =>
                        updateDefaultField({ customUrl: event.target.value })
                      }
                    />
                    {defaultOriginalMasked && (
                      <p className="text-[11.5px] text-[var(--muted-foreground)]">
                        当前包含已遮罩口令：不改动此项时保存将自动省略以保留原凭据；如需修改请完整输入新地址。
                      </p>
                    )}
                  </div>
                )}

                {validationErrors.proxy && (
                  <p
                    role="alert"
                    className="text-[12px] text-[var(--status-abnormal)]"
                  >
                    {validationErrors.proxy}
                  </p>
                )}
              </div>

              {/* 备用出口（fallback_proxy） */}
              <div className="min-w-0 space-y-2.5 pt-4 md:pt-0 md:pl-4">
                <div className="space-y-0.5">
                  <label
                    htmlFor="fallback-egress-mode"
                    className="block text-[13px] font-medium text-[var(--foreground)]"
                  >
                    备用出口（fallback_proxy）
                  </label>
                  <p className="text-[12px] text-[var(--muted-foreground)]">
                    “关闭备用出口（空）”与“明确直连（direct）”独立存储；修改备用出口不会改写默认出口。
                  </p>
                </div>

                <Select
                  value={effectiveDraft.fallbackEgress.mode}
                  disabled={egressControlsDisabled}
                  onValueChange={(value) => {
                    const nextMode = value as FallbackEgressMode
                    updateFallbackField({
                      mode: nextMode,
                      groupId:
                        nextMode === 'group'
                          ? effectiveDraft.fallbackEgress.groupId ||
                            groups[0]?.id ||
                            ''
                          : effectiveDraft.fallbackEgress.groupId,
                      profileId:
                        nextMode === 'profile'
                          ? effectiveDraft.fallbackEgress.profileId ||
                            profiles[0]?.id ||
                            ''
                          : effectiveDraft.fallbackEgress.profileId,
                    })
                  }}
                >
                  <SelectTrigger
                    id="fallback-egress-mode"
                    aria-label="备用出口模式"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="disabled">关闭备用出口</SelectItem>
                    <SelectItem value="direct">明确直连 (direct)</SelectItem>
                    <SelectItem value="group">绑定代理组 (group:)</SelectItem>
                    <SelectItem value="profile">
                      历史命名配置 (profile:)
                    </SelectItem>
                    <SelectItem value="custom">自定义代理地址</SelectItem>
                  </SelectContent>
                </Select>

                {effectiveDraft.fallbackEgress.mode === 'group' && (
                  <div className="space-y-1">
                    <label
                      htmlFor="fallback-egress-group"
                      className="block text-[12px] text-[var(--muted-foreground)]"
                    >
                      选择备用代理组
                    </label>
                    <Select
                      value={
                        effectiveDraft.fallbackEgress.groupId ||
                        EMPTY_SELECT_SENTINEL
                      }
                      disabled={egressControlsDisabled}
                      onValueChange={(value) =>
                        updateFallbackField({
                          groupId:
                            value === EMPTY_SELECT_SENTINEL ? '' : value,
                        })
                      }
                    >
                      <SelectTrigger
                        id="fallback-egress-group"
                        aria-label="备用出口代理组"
                        className="w-full"
                      >
                        <SelectValue placeholder="请选择代理组" />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value={EMPTY_SELECT_SENTINEL}>
                          请选择代理组
                        </SelectItem>
                        {groups.map((g) => (
                          <SelectItem key={g.id} value={g.id}>
                            {g.enabled ? g.name : `停用 · ${g.name}`}（{g.id}）
                          </SelectItem>
                        ))}
                        {fallbackGroupOrphan && (
                          <SelectItem
                            value={effectiveDraft.fallbackEgress.groupId}
                          >
                            已保存引用（当前未找到）：
                            {effectiveDraft.fallbackEgress.groupId}
                          </SelectItem>
                        )}
                      </SelectContent>
                    </Select>
                  </div>
                )}

                {effectiveDraft.fallbackEgress.mode === 'profile' && (
                  <div className="space-y-1">
                    <label
                      htmlFor="fallback-egress-profile"
                      className="block text-[12px] text-[var(--muted-foreground)]"
                    >
                      选择备用命名代理配置
                    </label>
                    <Select
                      value={
                        effectiveDraft.fallbackEgress.profileId ||
                        EMPTY_SELECT_SENTINEL
                      }
                      disabled={egressControlsDisabled}
                      onValueChange={(value) =>
                        updateFallbackField({
                          profileId:
                            value === EMPTY_SELECT_SENTINEL ? '' : value,
                        })
                      }
                    >
                      <SelectTrigger
                        id="fallback-egress-profile"
                        aria-label="备用出口命名配置"
                        className="w-full"
                      >
                        <SelectValue placeholder="请选择命名配置" />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value={EMPTY_SELECT_SENTINEL}>
                          请选择命名配置
                        </SelectItem>
                        {profiles.map((p) => (
                          <SelectItem key={p.id} value={p.id}>
                            {p.enabled ? p.name : `停用 · ${p.name}`}（{p.id}）
                          </SelectItem>
                        ))}
                        {fallbackProfileOrphan && (
                          <SelectItem
                            value={effectiveDraft.fallbackEgress.profileId}
                          >
                            历史命名引用：
                            {effectiveDraft.fallbackEgress.profileId}
                          </SelectItem>
                        )}
                      </SelectContent>
                    </Select>
                  </div>
                )}

                {effectiveDraft.fallbackEgress.mode === 'custom' && (
                  <div className="space-y-1">
                    <label
                      htmlFor="fallback-egress-custom"
                      className="block text-[12px] text-[var(--muted-foreground)]"
                    >
                      备用出口自定义代理地址
                    </label>
                    <Input
                      id="fallback-egress-custom"
                      aria-label="备用出口自定义代理地址"
                      value={effectiveDraft.fallbackEgress.customUrl}
                      disabled={egressControlsDisabled}
                      autoComplete="off"
                      spellCheck={false}
                      placeholder="http://127.0.0.1:7891 或 socks5h://user:pass@host:1080"
                      className="font-mono-tech text-[12.5px]"
                      onChange={(event) =>
                        updateFallbackField({ customUrl: event.target.value })
                      }
                    />
                    {fallbackOriginalMasked && (
                      <p className="text-[11.5px] text-[var(--muted-foreground)]">
                        当前包含已遮罩口令：不改动此项时保存将自动省略以保留原凭据；如需修改请完整输入新地址。
                      </p>
                    )}
                  </div>
                )}

                {validationErrors.fallbackProxy && (
                  <p
                    role="alert"
                    className="text-[12px] text-[var(--status-abnormal)]"
                  >
                    {validationErrors.fallbackProxy}
                  </p>
                )}
              </div>
            </div>

            {/* 诚实说明与操作底栏 */}
            <div className="flex flex-col gap-3 border-t border-[var(--border)] pt-3 sm:flex-row sm:items-center sm:justify-between">
              <p className="flex min-w-0 items-start gap-1.5 text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
                <Info
                  className="mt-0.5 size-3.5 shrink-0 text-[var(--subtle-foreground)]"
                  aria-hidden="true"
                />
                <span>{HONEST_FALLBACK_NOTICE}</span>
              </p>

              <div className="flex shrink-0 items-center justify-end gap-2">
                {isDirty && (
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={saving}
                    onClick={resetDraft}
                  >
                    <RotateCcw className="size-3.5" aria-hidden="true" />
                    <span>重置草稿</span>
                  </Button>
                )}
                <Button
                  type="submit"
                  variant="secondary"
                  size="sm"
                  disabled={
                    !isWriteAllowed ||
                    !isDirty ||
                    saving ||
                    outcomeUnknownLocked ||
                    conflictState !== null
                  }
                  aria-busy={saving}
                >
                  {saving ? (
                    <Loader2
                      className="size-3.5 animate-spin"
                      aria-hidden="true"
                    />
                  ) : (
                    <Save className="size-3.5" aria-hidden="true" />
                  )}
                  <span>{saving ? '保存中…' : '保存出口配置'}</span>
                </Button>
              </div>
            </div>
          </form>
        )}
      </div>

      {/* 保存出口配置二次确认弹窗 */}
      <ConfirmActionDialog
        open={confirmPayload !== null}
        onOpenChange={(nextOpen) => {
          if (!nextOpen && !saving) {
            setConfirmPayload(null)
          }
        }}
        title={
          confirmPayload?.isConflictReapply
            ? '确认以最新版本重新应用出口改动'
            : '确认保存代理出口配置'
        }
        description="本次仅向 /api/settings 提交以下发生变化的字段，未修改字段将被省略并保留服务端当前值。"
        summaryItems={confirmSummaryItems}
        warningNote={HONEST_FALLBACK_NOTICE}
        confirmLabel="确认保存"
        submittingLabel="保存并核对中…"
        confirmVariant="primary"
        submitting={saving}
        onConfirm={executeSettingsSave}
      />
    </Card>
  )
})

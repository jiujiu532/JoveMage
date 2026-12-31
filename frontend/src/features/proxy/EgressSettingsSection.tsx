import * as React from 'react'
import {
  AlertTriangle,
  CheckCircle2,
  Info,
  RefreshCw,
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
import { DirtySaveBar } from '@/components/console/DirtySaveBar'
import { StatPills, type StatPillItem } from '@/components/console/StatPills'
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
import {
  HONEST_FALLBACK_NOTICE,
  buildEgressDeltaPatch,
  classifyProxyError,
  containsMaskedProxyToken,
  countEgressDirtyFields,
  createProxyIdempotencyKey,
  formatConcurrencyLabel,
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

function compactPillValue(value: string, maxLen = 24): string {
  return value.length > maxLen ? `${value.slice(0, maxLen - 1)}…` : value
}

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

  const dirtyCount = React.useMemo(() => {
    if (!draftSession) return 0
    return countEgressDirtyFields(draftSession.base, draftSession.draft)
  }, [draftSession])

  const isDirty = dirtyCount > 0

  const isWriteAllowed =
    canWrite &&
    !settingsError &&
    Boolean(settings) &&
    hasValidSettingsGeneration

  const writesDisabledAlert: string | null = React.useMemo(() => {
    if (!canWrite) return null
    if (settingsError) return '出口配置读取失败，已暂停保存，请先刷新读取。'
    if (!settingsLoading && !hasValidSettingsGeneration) {
      return '服务端未返回有效的出口配置版本号，已阻止保存以防止盲覆盖，请先刷新核对。'
    }
    return null
  }, [canWrite, settingsError, settingsLoading, hasValidSettingsGeneration])

  const egressControlsDisabled =
    !isWriteAllowed || saving || outcomeUnknownLocked || conflictState !== null

  const updateDraft = (updater: (prev: EgressFormDraft) => EgressFormDraft) => {
    if (
      !settings ||
      !hasValidSettingsGeneration ||
      !canWrite ||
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

  const triggerRequestSave = React.useCallback(() => {
    if (
      !isWriteAllowed ||
      savingRef.current ||
      outcomeUnknownLocked ||
      conflictState !== null
    ) {
      return
    }
    const current = draftSessionRef.current
    if (!current || !isEgressFormDirty(current.base, current.draft)) return

    const delta = buildEgressDeltaPatch(current.base, current.draft)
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
      expectedGeneration: current.frozenGeneration,
      baseForCompare: current.base,
      isConflictReapply: false,
    })
  }, [conflictState, isWriteAllowed, outcomeUnknownLocked])

  const handleRequestSave = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    triggerRequestSave()
  }

  const hasValidationErrors = Boolean(
    validationErrors.proxy || validationErrors.fallbackProxy,
  )

  // 支持 Ctrl/⌘+S 快捷触发出口配置保存（仅在无弹窗打开、无校验错误且存在未保存更改时响应）
  React.useEffect(() => {
    if (
      !isDirty ||
      !isWriteAllowed ||
      saving ||
      outcomeUnknownLocked ||
      conflictState !== null ||
      confirmPayload !== null ||
      hasValidationErrors
    ) {
      return
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      if (
        (event.metaKey || event.ctrlKey) &&
        !event.altKey &&
        !event.shiftKey &&
        !event.isComposing &&
        event.key.toLowerCase() === 's'
      ) {
        if (document.querySelector('[role="dialog"], [role="alertdialog"]')) {
          return
        }
        event.preventDefault()
        triggerRequestSave()
      }
    }
    window.addEventListener('keydown', handleKeyDown)
    return () => window.removeEventListener('keydown', handleKeyDown)
  }, [
    confirmPayload,
    conflictState,
    hasValidationErrors,
    isDirty,
    isWriteAllowed,
    outcomeUnknownLocked,
    saving,
    triggerRequestSave,
  ])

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
      label: '校验版本',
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

  const dirtyBarMessage = conflictState
    ? '出口配置存在版本冲突，请在上方确认处理'
    : outcomeUnknownLocked
      ? '出口提交结果未知，已锁定保存，请先刷新核对'
      : hasValidationErrors
        ? '存在代理校验错误，请修正后再保存'
        : `有 ${dirtyCount} 项出口配置未保存`

  const headerStatPills = React.useMemo<readonly StatPillItem[]>(() => {
    const status = runtime?.status
    const rawEffectiveEgress =
      status?.egressLabel ||
      (status?.egressKey ? maskProxyUrlForDisplay(status.egressKey) : '') ||
      (aggregate?.defaultRef
        ? maskProxyUrlForDisplay(aggregate.defaultRef)
        : '') ||
      (settings
        ? settings.proxy
          ? formatEgressDisplayLabel(settings.proxy, 'default', groups, profiles)
          : 'direct'
        : settingsError && runtimeError
          ? '读取失败'
          : '—')

    const concurrencyText = status
      ? formatConcurrencyLabel(status.imageConcurrencyLimit)
      : runtimeError
        ? '暂不可用'
        : '—'

    const enabledGroupsCount = groups.filter((g) => g.enabled).length
    const accountGroupBindings = aggregate
      ? aggregate.accountGroups.filter(
          (ag) => ag.proxyGroupId.length > 0 || ag.hasProxy,
        ).length
      : null

    return [
      {
        id: 'effective-egress',
        label: '当前生效',
        value: compactPillValue(rawEffectiveEgress),
        tone:
          settingsError && runtimeError
            ? 'err'
            : runtimeError
              ? 'warn'
              : status?.hasProxy || settings?.hasProxy
                ? 'primary'
                : 'neutral',
        title: runtimeError
          ? `运行态读取失败，展示配置回退值：${rawEffectiveEgress}`
          : `当前生效出口：${rawEffectiveEgress}`,
      },
      {
        id: 'reference-concurrency',
        label: '参考并发',
        value: concurrencyText,
        tone: runtimeError
          ? 'warn'
          : status && status.imageConcurrencyLimit === 0
            ? 'info'
            : 'neutral',
        title: runtimeError
          ? '运行态状态读取失败'
          : `参考生图并发上限：${concurrencyText}`,
      },
      {
        id: 'pool-summary',
        label: '代理池',
        value: `${groups.length} 组 · ${profiles.length} 命名`,
        tone: aggregateError
          ? 'warn'
          : enabledGroupsCount > 0 || profiles.length > 0
            ? 'ok'
            : 'neutral',
        title:
          accountGroupBindings !== null
            ? `已启用代理组 ${enabledGroupsCount}/${groups.length} · 命名配置 ${profiles.length} · 绑定账号组 ${accountGroupBindings}`
            : `已启用代理组 ${enabledGroupsCount}/${groups.length} · 命名配置 ${profiles.length}`,
      },
    ]
  }, [
    aggregate,
    aggregateError,
    groups,
    profiles,
    runtime,
    runtimeError,
    settings,
    settingsError,
  ])

  const headerPillsLoading =
    runtimeLoading && !runtime && !aggregate && !settings && !settingsError

  return (
    <>
      <Card
        aria-labelledby="proxy-egress-heading"
        data-dirty={isDirty ? 'true' : undefined}
        className="min-w-0 overflow-hidden"
      >
        <div className="flex min-h-[54px] flex-wrap items-center justify-between gap-2.5 border-b border-[var(--border)] px-5 py-2.5">
          <h2
            id="proxy-egress-heading"
            className="shrink-0 text-[14px] font-semibold tracking-[-0.01em] text-[var(--foreground)]"
          >
            默认与备用出口配置
          </h2>

          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <StatPills
              loading={headerPillsLoading}
              ariaLabel="代理状态汇总"
              items={headerStatPills}
            />

            {settingsError && (
              <Button
                variant="outline"
                size="sm"
                disabled={retryingRead}
                onClick={() => void handleRetryReadSettings()}
              >
                <RefreshCw
                  className={retryingRead ? 'size-3.5 animate-spin' : 'size-3.5'}
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>{retryingRead ? '读取中…' : '重试读取'}</span>
              </Button>
            )}
          </div>
        </div>

        {/* 读取失败或版本缺失阻断写入提示（仅异常时出现） */}
        {writesDisabledAlert && (
          <div
            role="alert"
            className="flex items-start gap-2 border-b border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-5 py-2.5 text-[12px] text-[var(--foreground)]"
          >
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>{writesDisabledAlert}</span>
          </div>
        )}

        {/* 未知结果锁定横幅 */}
        {outcomeUnknownLocked && (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-5 py-2.5 text-[12px] text-[var(--foreground)]"
          >
            <div className="flex min-w-0 items-start gap-2">
              <ShieldAlert
                className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                strokeWidth={1.75}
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
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>{retryingRead ? '刷新中…' : '刷新并核对状态'}</span>
            </Button>
          </div>
        )}

        {/* 409 版本冲突差异对比条 */}
        {conflictState && (
          <div
            role="alert"
            aria-label="出口配置版本冲突对比"
            className="space-y-3 border-b border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/40 px-5 py-3.5 text-[12.5px]"
          >
            <div className="flex items-start gap-2">
              <AlertTriangle
                className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <div className="min-w-0 space-y-0.5">
                <p className="font-medium text-[var(--foreground)] tabular-nums">
                  检测到出口配置版本冲突（原基线 v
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
              <div className="border-l-2 border-[var(--status-abnormal)] pl-3 text-[12px] text-[var(--status-abnormal)]">
                {conflictState.reloadError}
              </div>
            ) : conflictState.latestSettings ? (
              <dl className="divide-y divide-[var(--border)] border-y border-[var(--border)] bg-[var(--card)]/80 px-3 text-[12px]">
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
                {conflictState.reloadError !== null
                  ? '放弃草稿'
                  : '放弃草稿并加载最新'}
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
                ? 'flex items-start gap-2 border-b border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-5 py-2.5 text-[12px] text-[var(--foreground)]'
                : feedback.tone === 'warning'
                  ? 'flex items-start gap-2 border-b border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-5 py-2.5 text-[12px] text-[var(--foreground)]'
                  : 'flex items-start gap-2 border-b border-[var(--status-normal-border)] bg-[var(--status-normal-bg)] px-5 py-2.5 text-[12px] text-[var(--foreground)]'
            }
          >
            {feedback.tone === 'success' ? (
              <CheckCircle2
                className="mt-0.5 size-4 shrink-0 text-[var(--status-normal)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
            ) : (
              <AlertTriangle
                className={
                  feedback.tone === 'error'
                    ? 'mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]'
                    : 'mt-0.5 size-4 shrink-0 text-[var(--status-limited)]'
                }
                strokeWidth={1.75}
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
            className="space-y-3 px-5 py-4"
            aria-busy="true"
            aria-label="正在加载出口配置"
          >
            <div className="console-skeleton h-12 rounded-lg" />
            <div className="console-skeleton h-12 rounded-lg" />
          </div>
        ) : (
          <form
            aria-label="默认与备用出口设置表单"
            onSubmit={handleRequestSave}
          >
            {/* 宽屏 2 列并排布局：左默认出口，右备用出口 */}
            <div className="grid grid-cols-1 gap-4 px-5 py-4 lg:grid-cols-2">
              {/* 默认出口 */}
              <div className="flex min-w-0 flex-col gap-2">
                <label
                  htmlFor="default-egress-mode"
                  className="text-[13px] font-medium text-[var(--foreground)]"
                >
                  默认出口
                </label>

                <div className="flex min-w-0 w-full flex-col items-start gap-2">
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
                        未显式设置（沿用默认运行配置）
                      </SelectItem>
                      <SelectItem value="direct">明确直连</SelectItem>
                      <SelectItem value="group">绑定代理组</SelectItem>
                      <SelectItem value="profile">命名代理配置</SelectItem>
                      <SelectItem value="custom">自定义代理地址</SelectItem>
                    </SelectContent>
                  </Select>

                  {effectiveDraft.defaultEgress.mode === 'unset' &&
                    settings?.legacyBasicProxy && (
                      <p className="text-[11.5px] text-[var(--muted-foreground)]">
                        当前沿用历史基础代理：
                        <span className="font-mono break-all">
                          {maskProxyUrlForDisplay(settings.legacyBasicProxy)}
                        </span>
                      </p>
                    )}

                  {effectiveDraft.defaultEgress.mode === 'group' && (
                    <div className="w-full space-y-1">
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
                              {g.enabled ? g.name : `${g.name}（已停用）`}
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
                    <div className="w-full space-y-1">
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
                              {p.enabled ? p.name : `${p.name}（已停用）`}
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
                    <div className="w-full space-y-1">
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
                        className="font-mono text-[12.5px]"
                        onChange={(event) =>
                          updateDefaultField({ customUrl: event.target.value })
                        }
                      />
                      {defaultOriginalMasked && (
                        <p className="text-[11.5px] text-[var(--muted-foreground)]">
                          保留原脱敏地址将沿用已存口令；如需修改请完整输入新地址。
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
              </div>

              {/* 备用出口 */}
              <div className="flex min-w-0 flex-col gap-2">
                <label
                  htmlFor="fallback-egress-mode"
                  className="text-[13px] font-medium text-[var(--foreground)]"
                >
                  备用出口
                </label>

                <div className="flex min-w-0 w-full flex-col items-start gap-2">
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
                      <SelectItem value="direct">明确直连</SelectItem>
                      <SelectItem value="group">绑定代理组</SelectItem>
                      <SelectItem value="profile">命名代理配置</SelectItem>
                      <SelectItem value="custom">自定义代理地址</SelectItem>
                    </SelectContent>
                  </Select>

                  {effectiveDraft.fallbackEgress.mode === 'group' && (
                    <div className="w-full space-y-1">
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
                              {g.enabled ? g.name : `${g.name}（已停用）`}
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
                    <div className="w-full space-y-1">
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
                              {p.enabled ? p.name : `${p.name}（已停用）`}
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
                    <div className="w-full space-y-1">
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
                        className="font-mono text-[12.5px]"
                        onChange={(event) =>
                          updateFallbackField({ customUrl: event.target.value })
                        }
                      />
                      {fallbackOriginalMasked && (
                        <p className="text-[11.5px] text-[var(--muted-foreground)]">
                          保留原脱敏地址将沿用已存口令；如需修改请完整输入新地址。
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
            </div>

            {/* 1 行简洁诚实提示（保存统一交由底部 DirtySaveBar） */}
            <div className="border-t border-[var(--border)] px-5 py-2.5">
              <p className="flex min-w-0 items-center gap-1.5 text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
                <Info
                  className="size-3.5 shrink-0 text-[var(--subtle-foreground)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>{HONEST_FALLBACK_NOTICE}</span>
              </p>
            </div>
          </form>
        )}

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
          description="本次仅提交以下发生变化的出口字段，未修改的字段将保持服务端当前值。"
          summaryItems={confirmSummaryItems}
          warningNote={HONEST_FALLBACK_NOTICE}
          confirmLabel="确认保存"
          submittingLabel="保存并核对中…"
          confirmVariant="primary"
          submitting={saving}
          onConfirm={executeSettingsSave}
        />
      </Card>

      {/* 画布底部唯一微磨砂未保存条（.dk-dirty-bar） */}
      <DirtySaveBar
        dirty={isDirty}
        count={dirtyCount}
        pending={saving}
        resetDisabled={outcomeUnknownLocked}
        disabled={
          !isWriteAllowed ||
          outcomeUnknownLocked ||
          conflictState !== null ||
          hasValidationErrors
        }
        tone={
          hasValidationErrors || conflictState !== null || outcomeUnknownLocked
            ? 'danger'
            : 'warning'
        }
        message={dirtyBarMessage}
        resetLabel="放弃更改"
        submitLabel={saving ? '保存中…' : '保存出口配置'}
        onReset={resetDraft}
        onSubmit={triggerRequestSave}
      />
    </>
  )
})

import * as React from 'react'
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  Info,
  Loader2,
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
  ProxyTestInput,
  ProxyTestResult,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { cn } from '@/lib/utils'
import {
  ConfirmActionDialog,
  type ConfirmActionSummaryItem,
} from '@/components/console/ConfirmActionDialog'
import { DirtySaveBar } from '@/components/console/DirtySaveBar'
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
  HONEST_FALLBACK_SHORT_NOTICE,
  MASKED_PROXY_TEST_ERROR,
  areEgressFieldsEqual,
  buildEgressDeltaPatch,
  classifyProxyError,
  containsMaskedProxyToken,
  countEgressDirtyFields,
  createProxyIdempotencyKey,
  formatConcurrencyLabel,
  formatEgressDisplayLabel,
  formatProxyTestError,
  formatProxyTestResult,
  hasProxyCredentials,
  isEgressFormDirty,
  maskProxyUrlForDisplay,
  parseEgressFormDraft,
  validateCustomProxyUrl,
  verifyProxySettingsReadBack,
  type DefaultEgressMode,
  type EgressFieldDraft,
  type EgressFormDraft,
  type FallbackEgressMode,
  type ProxyConnectivityFeedback,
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
  groupsError: boolean
  profilesError: boolean
  groupsLoading?: boolean
  profilesLoading?: boolean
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
  onTestConnectivity?: (
    input: ProxyTestInput,
    signal?: AbortSignal,
  ) => Promise<ProxyTestResult>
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

function compactSummaryValue(value: string, maxLen = 22): string {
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
    groupsError,
    profilesError,
    groupsLoading = false,
    profilesLoading = false,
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
    onTestConnectivity,
    onDirtyChange,
    onSavingChange,
  },
  ref,
) {
  const fallbackPanelId = React.useId()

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

  // 备用出口折叠状态：null 表示跟随自动策略，布尔值表示用户手动显式切换
  const [userToggledFallback, setUserToggledFallback] = React.useState<
    boolean | null
  >(null)

  // 默认出口实时连通性探测状态
  const [testingDefault, setTestingDefault] = React.useState(false)
  const [defaultTestFeedback, setDefaultTestFeedback] =
    React.useState<ProxyConnectivityFeedback | null>(null)

  const savingRef = React.useRef(false)
  const testingDefaultRef = React.useRef(false)
  const testAbortRef = React.useRef<AbortController | null>(null)
  const opSeqRef = React.useRef(0)
  const testSeqRef = React.useRef(0)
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
      testSeqRef.current += 1
      testAbortRef.current?.abort()
      testAbortRef.current = null
    }
  }, [])

  const abortDefaultTest = React.useCallback(() => {
    testSeqRef.current += 1
    testAbortRef.current?.abort()
    testAbortRef.current = null
    testingDefaultRef.current = false
    setTestingDefault(false)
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
    abortDefaultTest()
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
  }, [abortDefaultTest, applyDraftSession])

  const resetDraft = React.useCallback(() => {
    setConfirmPayload(null)
    setValidationErrors({})
    setConflictState(null)
    setOutcomeUnknownLocked(false)
    setUserToggledFallback(null)
    setDefaultTestFeedback(null)
    abortDefaultTest()
    applyDraftSession(null)
  }, [abortDefaultTest, applyDraftSession])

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

  const isDefaultDirty = React.useMemo(() => {
    if (!draftSession) return false
    const baseDraft = parseEgressFormDraft(draftSession.base)
    return !areEgressFieldsEqual(
      baseDraft.defaultEgress,
      draftSession.draft.defaultEgress,
    )
  }, [draftSession])

  const isFallbackDirty = React.useMemo(() => {
    if (!draftSession) return false
    const baseDraft = parseEgressFormDraft(draftSession.base)
    return !areEgressFieldsEqual(
      baseDraft.fallbackEgress,
      draftSession.draft.fallbackEgress,
    )
  }, [draftSession])

  const hasSavedFallback = Boolean(settings?.fallbackProxy?.trim())
  const hasConfiguredFallback =
    effectiveDraft.fallbackEgress.mode !== 'disabled'
  const hasFallbackValidationError = Boolean(validationErrors.fallbackProxy)
  const hasFallbackConflict = Boolean(
    conflictState &&
      (conflictState.requestedPatch.fallbackProxy !== undefined ||
        Boolean(conflictState.latestSettings?.fallbackProxy?.trim())),
  )

  // 存在未保存备用出口改动、校验错或 409 涉及备用出口时强制保持展开，绝不隐藏原因
  const forceExpandFallback =
    isFallbackDirty || hasFallbackValidationError || hasFallbackConflict
  const autoExpandFallback = hasSavedFallback || forceExpandFallback
  const fallbackExpanded = forceExpandFallback
    ? true
    : (userToggledFallback ?? autoExpandFallback)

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
    setDefaultTestFeedback(null)
    abortDefaultTest()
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

  const focusFirstValidationError = React.useCallback(
    (errors: { proxy?: string; fallbackProxy?: string }) => {
      const targetId = errors.proxy
        ? effectiveDraft.defaultEgress.mode === 'custom'
          ? 'default-egress-custom'
          : effectiveDraft.defaultEgress.mode === 'group'
            ? 'default-egress-group'
            : effectiveDraft.defaultEgress.mode === 'profile'
              ? 'default-egress-profile'
              : 'default-egress-mode'
        : errors.fallbackProxy
          ? effectiveDraft.fallbackEgress.mode === 'custom'
            ? 'fallback-egress-custom'
            : effectiveDraft.fallbackEgress.mode === 'group'
              ? 'fallback-egress-group'
              : effectiveDraft.fallbackEgress.mode === 'profile'
                ? 'fallback-egress-profile'
                : 'fallback-egress-mode'
          : null
      if (!targetId) return
      window.setTimeout(() => {
        document.getElementById(targetId)?.focus()
      }, 0)
    },
    [effectiveDraft.defaultEgress.mode, effectiveDraft.fallbackEgress.mode],
  )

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
      focusFirstValidationError(delta.errors)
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
  }, [
    conflictState,
    focusFirstValidationError,
    isWriteAllowed,
    outcomeUnknownLocked,
  ])

  const handleRequestSave = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    triggerRequestSave()
  }

  const hasValidationErrors = Boolean(
    validationErrors.proxy || validationErrors.fallbackProxy,
  )

  // 无弹窗打开时全程拦住 Ctrl/⌘+S 防止穿透触发浏览器「另存为」：
  // 存在脏改动且无校验错时触发保存；未改动、只读或有校验错时给出清晰提示不穿透
  React.useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (
        !(event.metaKey || event.ctrlKey) ||
        event.altKey ||
        event.shiftKey ||
        event.isComposing ||
        event.key.toLowerCase() !== 's'
      ) {
        return
      }
      if (document.querySelector('[role="dialog"], [role="alertdialog"]')) {
        return
      }

      event.preventDefault()

      if (savingRef.current || confirmPayload !== null) {
        return
      }
      if (!canWrite) {
        toast.info('当前为只读模式，不支持保存出口配置')
        return
      }
      if (outcomeUnknownLocked) {
        toast.warning('上次提交结果未知，请先刷新核对当前状态')
        return
      }
      if (conflictState !== null) {
        toast.warning('出口配置存在版本冲突，请先在上方冲突条中选择处理方式')
        return
      }
      if (!isWriteAllowed) {
        toast.warning('出口配置暂不可保存，请先刷新核对')
        return
      }
      if (!isDirty) {
        toast.info('出口配置暂无未保存改动')
        return
      }
      if (hasValidationErrors) {
        focusFirstValidationError(validationErrors)
        toast.error('存在代理校验错误，请修正后再保存')
        return
      }
      triggerRequestSave()
    }
    window.addEventListener('keydown', handleKeyDown)
    return () => window.removeEventListener('keydown', handleKeyDown)
  }, [
    canWrite,
    confirmPayload,
    conflictState,
    focusFirstValidationError,
    hasValidationErrors,
    isDirty,
    isWriteAllowed,
    outcomeUnknownLocked,
    triggerRequestSave,
    validationErrors,
  ])

  // 默认出口连通性探测按钮显隐条件：已装配探测接口，且当前默认出口非 direct / 非纯空未配置
  const canShowDefaultTestButton = React.useMemo(() => {
    if (typeof onTestConnectivity !== 'function') return false
    const mode = effectiveDraft.defaultEgress.mode
    if (mode === 'direct') return false
    if (mode === 'group') {
      return effectiveDraft.defaultEgress.groupId.trim().length > 0
    }
    if (mode === 'profile') {
      return effectiveDraft.defaultEgress.profileId.trim().length > 0
    }
    if (mode === 'custom') {
      return effectiveDraft.defaultEgress.customUrl.trim().length > 0
    }
    // unset 仅在服务端存在生效代理或历史基础代理时展示测速
    return Boolean(
      settings?.legacyBasicProxy?.trim() || runtime?.status?.hasProxy,
    )
  }, [
    effectiveDraft.defaultEgress,
    onTestConnectivity,
    runtime?.status?.hasProxy,
    settings?.legacyBasicProxy,
  ])

  const handleTestDefaultEgress = async () => {
    if (!onTestConnectivity || testingDefaultRef.current || savingRef.current) {
      return
    }

    const field = effectiveDraft.defaultEgress
    let testInput: ProxyTestInput | null = null

    if (
      !isDefaultDirty &&
      (settings?.hasProxy ||
        (field.mode === 'unset' &&
          Boolean(
            settings?.legacyBasicProxy?.trim() || runtime?.status?.hasProxy,
          )))
    ) {
      // 未修改当前默认出口时走 egress: 'default'，服务端可直接沿用已加密保存的凭据探测
      testInput = { egress: 'default' }
    } else if (field.mode === 'group') {
      const gid = field.groupId.trim()
      if (!gid) {
        setDefaultTestFeedback({
          ok: false,
          status: 0,
          latencyMs: null,
          maskedProxy: '',
          summary: '无法测试',
          reason: '请先选择目标代理组后再测试连通性。',
          checkedAt: null,
        })
        return
      }
      testInput = { groupId: gid }
    } else if (field.mode === 'profile') {
      const pid = field.profileId.trim()
      if (!pid) {
        setDefaultTestFeedback({
          ok: false,
          status: 0,
          latencyMs: null,
          maskedProxy: '',
          summary: '无法测试',
          reason: '请先选择目标命名代理配置后再测试连通性。',
          checkedAt: null,
        })
        return
      }
      testInput = { profileId: pid }
    } else if (field.mode === 'custom') {
      const trimmed = field.customUrl.trim()
      if (!trimmed) {
        setDefaultTestFeedback({
          ok: false,
          status: 0,
          latencyMs: null,
          maskedProxy: '',
          summary: '无法测试',
          reason: '请先填写自定义代理地址后再测试连通性。',
          checkedAt: null,
        })
        return
      }
      if (containsMaskedProxyToken(trimmed)) {
        setDefaultTestFeedback({
          ok: false,
          status: 0,
          latencyMs: null,
          maskedProxy: '',
          summary: '需完整地址',
          reason: MASKED_PROXY_TEST_ERROR,
          checkedAt: null,
        })
        return
      }
      const urlErr = validateCustomProxyUrl(trimmed, '默认出口自定义代理地址')
      if (urlErr) {
        setDefaultTestFeedback({
          ok: false,
          status: 0,
          latencyMs: null,
          maskedProxy: '',
          summary: '地址无效',
          reason: urlErr,
          checkedAt: null,
        })
        return
      }
      testInput = { proxyUrl: trimmed }
    }

    if (!testInput) return

    testAbortRef.current?.abort()
    const controller = new AbortController()
    testAbortRef.current = controller
    const seq = ++testSeqRef.current
    const startEpoch = epochRef.current

    testingDefaultRef.current = true
    setTestingDefault(true)
    setDefaultTestFeedback(null)

    try {
      const result = await onTestConnectivity(testInput, controller.signal)
      if (
        controller.signal.aborted ||
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        seq !== testSeqRef.current
      ) {
        return
      }
      setDefaultTestFeedback(formatProxyTestResult(result))
    } catch (error) {
      if (
        controller.signal.aborted ||
        isAbortError(error) ||
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        seq !== testSeqRef.current
      ) {
        return
      }
      setDefaultTestFeedback(formatProxyTestError(error))
    } finally {
      if (testAbortRef.current === controller) {
        testAbortRef.current = null
      }
      if (mountedRef.current && seq === testSeqRef.current) {
        testingDefaultRef.current = false
        setTestingDefault(false)
      }
    }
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

  const handleConflictContinueEditing = () => {
    const latest = conflictState?.latestSettings ?? null
    if (
      !conflictState ||
      !latest ||
      !isValidGeneration(latest.generation) ||
      savingRef.current ||
      outcomeUnknownLocked
    ) {
      return
    }
    const latestGeneration = latest.generation
    const latestDraft = parseEgressFormDraft(latest)
    const curDraft = draftSessionRef.current?.draft ?? latestDraft
    // 以服务端最新基线保留用户已改动字段的草稿，未改动字段同步为最新服务端值，确保后续差量准确
    const mergedDraft: EgressFormDraft = {
      defaultEgress:
        conflictState.requestedPatch.proxy !== undefined
          ? curDraft.defaultEgress
          : latestDraft.defaultEgress,
      fallbackEgress:
        conflictState.requestedPatch.fallbackProxy !== undefined
          ? curDraft.fallbackEgress
          : latestDraft.fallbackEgress,
    }
    setConflictState(null)
    setFeedback(null)
    setValidationErrors({})
    setDefaultTestFeedback(null)
    abortDefaultTest()
    applyDraftSession({
      base: latest,
      frozenGeneration: latestGeneration,
      draft: mergedDraft,
    })
    toast.info(`已切换至最新基线 v${latestGeneration}，可继续编辑草稿`)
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
      setDefaultTestFeedback(null)
      abortDefaultTest()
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
        toast.success('设置已提交并核对公开字段与版本变化（凭据不回显）')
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
        setFeedback(null)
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
        // 保留草稿，立即重载权威 settings，展示单一冲突对比条（不叠加重复 feedback 横幅）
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

        setFeedback(null)
        setConflictState({
          previousGeneration: payload.expectedGeneration,
          latestSettings: latest,
          reloadError: reloadErrMsg,
          requestedPatch: payload.patch,
          conflictGenerationHint: classified.conflictGeneration,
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

  // 列表加载失败或加载中时严禁将已保存引用误报为「未找到 / 已被删除」
  const defaultGroupMissing =
    effectiveDraft.defaultEgress.mode === 'group' &&
    effectiveDraft.defaultEgress.groupId.length > 0 &&
    !groups.some((g) => g.id === effectiveDraft.defaultEgress.groupId)
  const defaultGroupOrphan =
    defaultGroupMissing && !groupsError && !groupsLoading
  const defaultGroupDeferred =
    defaultGroupMissing && (groupsError || groupsLoading)

  const defaultProfileMissing =
    effectiveDraft.defaultEgress.mode === 'profile' &&
    effectiveDraft.defaultEgress.profileId.length > 0 &&
    !profiles.some((p) => p.id === effectiveDraft.defaultEgress.profileId)
  const defaultProfileOrphan =
    defaultProfileMissing && !profilesError && !profilesLoading
  const defaultProfileDeferred =
    defaultProfileMissing && (profilesError || profilesLoading)

  const fallbackGroupMissing =
    effectiveDraft.fallbackEgress.mode === 'group' &&
    effectiveDraft.fallbackEgress.groupId.length > 0 &&
    !groups.some((g) => g.id === effectiveDraft.fallbackEgress.groupId)
  const fallbackGroupOrphan =
    fallbackGroupMissing && !groupsError && !groupsLoading
  const fallbackGroupDeferred =
    fallbackGroupMissing && (groupsError || groupsLoading)

  const fallbackProfileMissing =
    effectiveDraft.fallbackEgress.mode === 'profile' &&
    effectiveDraft.fallbackEgress.profileId.length > 0 &&
    !profiles.some((p) => p.id === effectiveDraft.fallbackEgress.profileId)
  const fallbackProfileOrphan =
    fallbackProfileMissing && !profilesError && !profilesLoading
  const fallbackProfileDeferred =
    fallbackProfileMissing && (profilesError || profilesLoading)

  const dirtyBarMessage = conflictState
    ? '出口配置存在版本冲突，请在上方确认处理'
    : outcomeUnknownLocked
      ? '出口提交结果未知，已锁定保存，请先刷新核对'
      : hasValidationErrors
        ? '存在代理校验错误，请修正后再保存'
        : `有 ${dirtyCount} 项出口配置未保存`

  // 右侧运行态精炼摘要（统一无衬线 tabular-nums）
  const runtimeSummary = React.useMemo(() => {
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

    const egressDotClass =
      settingsError && runtimeError
        ? 'bg-[var(--status-abnormal-bar)]'
        : runtimeError
          ? 'bg-[var(--status-limited-bar)]'
          : status?.hasProxy || settings?.hasProxy
            ? 'bg-[var(--primary)]'
            : 'bg-[var(--status-normal-bar)]'

    const concurrencyCompact = status
      ? status.imageConcurrencyLimit === 0
        ? '不限'
        : String(status.imageConcurrencyLimit)
      : runtimeError
        ? '暂不可用'
        : '—'

    const concurrencyTitle = status
      ? `参考生图并发上限：${formatConcurrencyLabel(status.imageConcurrencyLimit)}`
      : runtimeError
        ? '运行态状态读取失败'
        : '参考生图并发上限'

    const enabledGroupsCount = groups.filter((g) => g.enabled).length
    const accountGroupBindings = aggregate
      ? aggregate.accountGroups.filter(
          (ag) => ag.proxyGroupId.length > 0 || ag.hasProxy,
        ).length
      : null

    const poolTitle =
      accountGroupBindings !== null
        ? `已启用代理组 ${enabledGroupsCount}/${groups.length} · 命名配置 ${profiles.length} · 绑定账号组 ${accountGroupBindings}`
        : `已启用代理组 ${enabledGroupsCount}/${groups.length} · 命名配置 ${profiles.length}`

    return {
      egressText: compactSummaryValue(rawEffectiveEgress),
      egressTitle: runtimeError
        ? `运行态读取失败，展示配置回退值：${rawEffectiveEgress}`
        : `当前生效出口：${rawEffectiveEgress}`,
      egressDotClass,
      poolText: `${groups.length} 组 · ${profiles.length} 命名`,
      poolTitle: aggregateError ? `${poolTitle}（聚合视图加载失败）` : poolTitle,
      concurrencyCompact,
      concurrencyTitle,
    }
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

  const summaryLoading =
    runtimeLoading && !runtime && !aggregate && !settings && !settingsError

  const canContinueEditingAfterConflict = Boolean(
    conflictState?.latestSettings &&
      isValidGeneration(conflictState.latestSettings.generation),
  )

  const fallbackToggleTitle = forceExpandFallback
    ? hasFallbackConflict
      ? '存在涉及备用出口的版本冲突，暂保持展开'
      : hasFallbackValidationError
        ? '备用出口存在校验错误，暂保持展开'
        : '存在未保存的备用出口改动，暂保持展开'
    : fallbackExpanded
      ? '收起备用出口配置'
      : '展开备用出口配置'

  return (
    <>
      <Card
        aria-labelledby="proxy-egress-heading"
        data-dirty={isDirty ? 'true' : undefined}
        className="min-w-0 shrink-0 overflow-hidden"
      >
        {/* 读取失败或版本缺失阻断写入提示（仅异常时出现） */}
        {(writesDisabledAlert || settingsError) && (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-5 py-2.5 text-[12px] text-[var(--foreground)]"
          >
            <div className="flex min-w-0 items-start gap-2">
              <AlertTriangle
                className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>{writesDisabledAlert ?? settingsError}</span>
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
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>{retryingRead ? '读取中…' : '重试读取'}</span>
              </Button>
            )}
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

        {/* 409 版本冲突单一对比条（不叠加重复告警框，支持三操作闭环） */}
        {conflictState && (
          <div
            role="alert"
            aria-label="出口配置版本冲突对比"
            className="space-y-3 border-b border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/40 px-5 py-3 text-[12.5px]"
          >
            <div className="flex items-start gap-2">
              <AlertTriangle
                className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <div className="min-w-0 space-y-0.5">
                <p className="font-medium text-[var(--foreground)] tabular-nums">
                  出口配置版本已变更（原基线 v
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
                  您的草稿已保留。请核对下方差异后直接以最新基线应用改动、返回继续编辑，或放弃草稿加载最新。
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
                        未改动（保留服务端最新）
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
                        未改动（保留服务端最新）
                      </span>
                    )}
                  </dd>
                </div>
              </dl>
            ) : null}

            <div className="flex flex-wrap items-center justify-end gap-2">
              <Button
                variant="ghost"
                size="sm"
                disabled={saving}
                onClick={resetDraft}
              >
                {conflictState.reloadError !== null
                  ? '放弃草稿'
                  : '放弃草稿加载最新'}
              </Button>
              {canContinueEditingAfterConflict && (
                <Button
                  variant="outline"
                  size="sm"
                  disabled={saving || outcomeUnknownLocked}
                  title="以服务端最新基线保留当前草稿并解锁编辑"
                  onClick={handleConflictContinueEditing}
                >
                  返回继续编辑
                </Button>
              )}
              <Button
                variant="primary"
                size="sm"
                disabled={
                  saving ||
                  outcomeUnknownLocked ||
                  !canContinueEditingAfterConflict
                }
                onClick={handleRequestConflictReapply}
              >
                以最新基线应用我的改动
              </Button>
            </div>
          </div>
        )}

        {/* 单条操作结果反馈（冲突面板激活期间隐藏以避免告警堆叠） */}
        {feedback && !conflictState && (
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
            className="px-5 py-3.5"
            aria-busy="true"
            aria-label="正在加载出口配置"
          >
            <div className="console-skeleton h-9 rounded-lg" />
          </div>
        ) : (
          <form
            aria-label="默认与备用出口设置表单"
            onSubmit={handleRequestSave}
          >
            {/* 单行紧凑默认出口策略带 */}
            <div className="px-5 py-3.5">
              <div className="flex flex-col gap-3 xl:flex-row xl:items-center xl:justify-between">
                {/* 左侧：标题 + 紧凑宽度默认出口控件 + 连通性测速 */}
                <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2.5 gap-y-2">
                  <h2
                    id="proxy-egress-heading"
                    className="shrink-0 text-[14px] font-semibold tracking-[-0.01em] text-[var(--foreground)]"
                  >
                    <label
                      htmlFor="default-egress-mode"
                      className="cursor-pointer"
                    >
                      默认出口
                    </label>
                  </h2>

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
                      size="sm"
                      className="w-full sm:w-[260px]"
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

                  {effectiveDraft.defaultEgress.mode === 'group' && (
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
                        size="sm"
                        className="w-full sm:w-[240px]"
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
                        {defaultGroupDeferred && (
                          <SelectItem
                            value={effectiveDraft.defaultEgress.groupId}
                          >
                            已保存代理组：{effectiveDraft.defaultEgress.groupId}
                            （列表暂未加载）
                          </SelectItem>
                        )}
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
                  )}

                  {effectiveDraft.defaultEgress.mode === 'profile' && (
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
                        size="sm"
                        className="w-full sm:w-[240px]"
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
                        {defaultProfileDeferred && (
                          <SelectItem
                            value={effectiveDraft.defaultEgress.profileId}
                          >
                            已保存命名配置：
                            {effectiveDraft.defaultEgress.profileId}
                            （列表暂未加载）
                          </SelectItem>
                        )}
                        {defaultProfileOrphan && (
                          <SelectItem
                            value={effectiveDraft.defaultEgress.profileId}
                          >
                            已保存引用（当前未找到）：
                            {effectiveDraft.defaultEgress.profileId}
                          </SelectItem>
                        )}
                      </SelectContent>
                    </Select>
                  )}

                  {effectiveDraft.defaultEgress.mode === 'custom' && (
                    <Input
                      id="default-egress-custom"
                      aria-label="默认出口自定义代理地址"
                      value={effectiveDraft.defaultEgress.customUrl}
                      disabled={egressControlsDisabled}
                      autoComplete="off"
                      spellCheck={false}
                      placeholder="http://127.0.0.1:7890 或 socks5h://user:pass@host:1080"
                      className="h-8 w-full font-mono text-[12.5px] sm:w-[300px]"
                      onChange={(event) =>
                        updateDefaultField({ customUrl: event.target.value })
                      }
                    />
                  )}

                  {canShowDefaultTestButton && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={testingDefault || saving}
                      aria-busy={testingDefault || undefined}
                      onClick={() => void handleTestDefaultEgress()}
                    >
                      {testingDefault ? (
                        <Loader2
                          className="size-3.5 animate-spin"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                      ) : (
                        <Activity
                          className="size-3.5"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                      )}
                      <span>{testingDefault ? '测试中…' : '测试连通性'}</span>
                    </Button>
                  )}

                  {defaultTestFeedback && (
                    <span
                      role="status"
                      title={
                        defaultTestFeedback.ok
                          ? defaultTestFeedback.maskedProxy
                            ? `${defaultTestFeedback.summary}（${defaultTestFeedback.maskedProxy}）`
                            : defaultTestFeedback.summary
                          : defaultTestFeedback.reason
                      }
                      className={cn(
                        'inline-flex max-w-full items-center gap-1.5 rounded-md px-2 py-1 text-[12px] leading-none font-medium tabular-nums',
                        defaultTestFeedback.ok
                          ? 'bg-[var(--status-normal-bg)] text-[var(--status-normal)]'
                          : 'bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]',
                      )}
                    >
                      <span
                        aria-hidden="true"
                        className={cn(
                          'size-1.5 shrink-0 rounded-full',
                          defaultTestFeedback.ok
                            ? 'bg-[var(--status-normal-bar)]'
                            : 'bg-[var(--status-abnormal-bar)]',
                        )}
                      />
                      <span className="truncate max-w-[260px]">
                        {defaultTestFeedback.ok
                          ? defaultTestFeedback.summary
                          : `${defaultTestFeedback.summary}：${defaultTestFeedback.reason}`}
                      </span>
                    </span>
                  )}
                </div>

                {/* 右侧：精炼对齐运行态摘要 + 备用出口折叠开关 */}
                <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2 xl:shrink-0 xl:justify-end">
                  <div
                    role="group"
                    aria-label="代理状态汇总"
                    className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5 text-[12.5px] leading-none text-[var(--muted-foreground)] tabular-nums"
                  >
                    {summaryLoading ? (
                      <span
                        aria-hidden="true"
                        className="console-skeleton inline-block h-5 w-44 rounded-md"
                      />
                    ) : (
                      <>
                        <span
                          className="inline-flex min-w-0 items-center gap-1.5"
                          title={runtimeSummary.egressTitle}
                        >
                          <span
                            aria-hidden="true"
                            className={cn(
                              'size-2 shrink-0 rounded-full',
                              runtimeSummary.egressDotClass,
                            )}
                          />
                          <span className="shrink-0">当前生效</span>
                          <span className="truncate font-semibold text-[var(--foreground)]">
                            {runtimeSummary.egressText}
                          </span>
                        </span>

                        <span
                          aria-hidden="true"
                          className="hidden h-3 w-px bg-[var(--border)] sm:inline-block"
                        />

                        <span
                          className="inline-flex shrink-0 items-center gap-1.5"
                          title={runtimeSummary.poolTitle}
                        >
                          <span>代理池</span>
                          <span className="font-semibold text-[var(--foreground)]">
                            {runtimeSummary.poolText}
                          </span>
                        </span>

                        <span
                          aria-hidden="true"
                          className="hidden h-3 w-px bg-[var(--border)] sm:inline-block"
                        />

                        <span
                          className="inline-flex shrink-0 items-center gap-1.5"
                          title={runtimeSummary.concurrencyTitle}
                        >
                          <span>并发</span>
                          <span className="font-semibold text-[var(--foreground)]">
                            {runtimeSummary.concurrencyCompact}
                          </span>
                        </span>
                      </>
                    )}
                  </div>

                  {/* 低调备用出口折叠触发按钮 */}
                  <button
                    type="button"
                    disabled={forceExpandFallback}
                    title={fallbackToggleTitle}
                    aria-expanded={fallbackExpanded}
                    aria-controls={fallbackExpanded ? fallbackPanelId : undefined}
                    onClick={() => {
                      if (forceExpandFallback) return
                      setUserToggledFallback((prev) => !(prev ?? autoExpandFallback))
                    }}
                    className={cn(
                      'inline-flex h-8 shrink-0 cursor-pointer items-center gap-1.5 rounded-md border px-2.5 text-[12px] font-medium transition-colors outline-none focus-visible:border-[var(--ring)] focus-visible:ring-[3px] focus-visible:ring-[var(--focus-soft)] disabled:cursor-not-allowed disabled:opacity-70',
                      fallbackExpanded
                        ? 'border-[var(--border-strong)] bg-[var(--elevated)] text-[var(--foreground)]'
                        : 'border-[var(--border)] bg-[var(--card)] text-[var(--muted-foreground)] hover:border-[var(--border-strong)] hover:bg-[var(--elevated)] hover:text-[var(--foreground)]',
                    )}
                  >
                    {hasConfiguredFallback && (
                      <span
                        aria-hidden="true"
                        className="size-1.5 shrink-0 rounded-full bg-[var(--primary)]"
                      />
                    )}
                    <span>备用出口</span>
                    <ChevronDown
                      className={cn(
                        'size-3.5 shrink-0 transition-transform duration-180',
                        fallbackExpanded && 'rotate-180',
                      )}
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  </button>
                </div>
              </div>

              {/* 默认出口按需辅助提示与校验错 */}
              {effectiveDraft.defaultEgress.mode === 'unset' &&
                settings?.legacyBasicProxy && (
                  <p className="mt-2 text-[11.5px] text-[var(--muted-foreground)]">
                    当前沿用历史基础代理：
                    <span className="font-mono break-all">
                      {maskProxyUrlForDisplay(settings.legacyBasicProxy)}
                    </span>
                  </p>
                )}

              {effectiveDraft.defaultEgress.mode === 'custom' &&
                defaultOriginalMasked && (
                  <p className="mt-2 text-[11.5px] text-[var(--muted-foreground)]">
                    保留原脱敏地址将沿用已存口令；如需修改请完整输入新地址。
                  </p>
                )}

              {validationErrors.proxy && (
                <p
                  role="alert"
                  className="mt-2 text-[12px] text-[var(--status-abnormal)]"
                >
                  {validationErrors.proxy}
                </p>
              )}
            </div>

            {/* 折叠披露区：备用出口（默认收起，不占首屏空间） */}
            {fallbackExpanded && (
              <div
                id={fallbackPanelId}
                aria-label="备用出口配置区"
                className="space-y-2 border-t border-[var(--border)] bg-[var(--canvas)]/35 px-5 py-3"
              >
                <div className="flex flex-wrap items-center gap-x-2.5 gap-y-2">
                  <label
                    htmlFor="fallback-egress-mode"
                    className="shrink-0 text-[13px] font-medium text-[var(--foreground)]"
                  >
                    备用出口
                  </label>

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
                      size="sm"
                      className="w-full sm:w-[260px]"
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
                        size="sm"
                        className="w-full sm:w-[240px]"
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
                        {fallbackGroupDeferred && (
                          <SelectItem
                            value={effectiveDraft.fallbackEgress.groupId}
                          >
                            已保存代理组：
                            {effectiveDraft.fallbackEgress.groupId}
                            （列表暂未加载）
                          </SelectItem>
                        )}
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
                  )}

                  {effectiveDraft.fallbackEgress.mode === 'profile' && (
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
                        size="sm"
                        className="w-full sm:w-[240px]"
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
                        {fallbackProfileDeferred && (
                          <SelectItem
                            value={effectiveDraft.fallbackEgress.profileId}
                          >
                            已保存命名配置：
                            {effectiveDraft.fallbackEgress.profileId}
                            （列表暂未加载）
                          </SelectItem>
                        )}
                        {fallbackProfileOrphan && (
                          <SelectItem
                            value={effectiveDraft.fallbackEgress.profileId}
                          >
                            已保存引用（当前未找到）：
                            {effectiveDraft.fallbackEgress.profileId}
                          </SelectItem>
                        )}
                      </SelectContent>
                    </Select>
                  )}

                  {effectiveDraft.fallbackEgress.mode === 'custom' && (
                    <Input
                      id="fallback-egress-custom"
                      aria-label="备用出口自定义代理地址"
                      value={effectiveDraft.fallbackEgress.customUrl}
                      disabled={egressControlsDisabled}
                      autoComplete="off"
                      spellCheck={false}
                      placeholder="http://127.0.0.1:7891 或 socks5h://user:pass@host:1080"
                      className="h-8 w-full font-mono text-[12.5px] sm:w-[300px]"
                      onChange={(event) =>
                        updateFallbackField({ customUrl: event.target.value })
                      }
                    />
                  )}
                </div>

                {effectiveDraft.fallbackEgress.mode === 'custom' &&
                  fallbackOriginalMasked && (
                    <p className="text-[11.5px] text-[var(--muted-foreground)]">
                      保留原脱敏地址将沿用已存口令；如需修改请完整输入新地址。
                    </p>
                  )}

                {validationErrors.fallbackProxy && (
                  <p
                    role="alert"
                    className="text-[12px] text-[var(--status-abnormal)]"
                  >
                    {validationErrors.fallbackProxy}
                  </p>
                )}

                <p className="flex min-w-0 items-center gap-1.5 text-[11.5px] text-[var(--muted-foreground)]">
                  <Info
                    className="size-3.5 shrink-0 text-[var(--subtle-foreground)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>{HONEST_FALLBACK_SHORT_NOTICE}</span>
                </p>
              </div>
            )}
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
              ? '确认以最新基线应用出口改动'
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

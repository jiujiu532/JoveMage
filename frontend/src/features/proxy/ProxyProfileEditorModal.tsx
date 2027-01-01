import * as React from 'react'
import {
  Activity,
  AlertTriangle,
  Loader2,
  RefreshCw,
  ShieldAlert,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  ProxyProfileRecord,
  ProxyProfileSaveInput,
  ProxyProfileSaveResult,
  ProxyProfilesListSnapshot,
  ProxyTestInput,
  ProxyTestResult,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { cn } from '@/lib/utils'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import {
  MASKED_PROXY_TEST_ERROR,
  MASKED_URL_VALIDATION_ERROR,
  classifyProxyError,
  containsMaskedProxyToken,
  createProxyIdempotencyKey,
  formatProxyTestError,
  formatProxyTestResult,
  hasAsciiSlugChar,
  hasProxyCredentials,
  maskProxyUrlForDisplay,
  restoreProxyFocus,
  validateCustomProxyUrl,
  type ProxyConnectivityFeedback,
} from './proxyHelpers'

export interface ProxyProfileEditorModalHandle {
  clearSensitiveInputs: () => void
}

export interface ProxyProfileEditorSession {
  mode: 'create' | 'edit'
  baseProfile: ProxyProfileRecord | null
  /** 冻结打开时的 proxy 域版本号（来自 listProxyProfiles） */
  frozenGeneration: number
  openSeq: number
}

export interface ProxyProfileEditorModalProps {
  editorSession: ProxyProfileEditorSession | null
  sessionEpoch: number
  overlayBlocked: boolean
  returnFocusTo: HTMLElement | null
  onSaveProfile: (
    input: ProxyProfileSaveInput,
  ) => Promise<ProxyProfileSaveResult>
  onReloadProfiles: () => Promise<ProxyProfilesListSnapshot | null>
  onSavedSuccess: (result: ProxyProfileSaveResult) => Promise<void>
  onTestConnectivity?: (
    input: ProxyTestInput,
    signal?: AbortSignal,
  ) => Promise<ProxyTestResult>
  onRequestClose: () => void
  onForceClose: () => void
  onDirtyChange: (dirty: boolean) => void
  onSavingChange: (saving: boolean) => void
}

interface ProfileFormDraft {
  id: string
  name: string
  proxy: string
  originalProxy: string | null
  noProxy: string
  enabled: boolean
  notes: string
}

interface ProfileConflictState {
  previousGeneration: number
  latestSnapshot: ProxyProfilesListSnapshot | null
  serverProfile: ProxyProfileRecord | null
  reloadError: string | null
  conflictGenerationHint: number | null
}

function buildInitialProfileDraft(
  baseProfile: ProxyProfileRecord | null,
): ProfileFormDraft {
  if (!baseProfile) {
    return {
      id: '',
      name: '',
      proxy: '',
      originalProxy: null,
      noProxy: '',
      enabled: true,
      notes: '',
    }
  }
  return {
    id: baseProfile.id,
    name: baseProfile.name,
    proxy: baseProfile.proxy,
    originalProxy: baseProfile.proxy,
    noProxy: baseProfile.noProxy,
    enabled: baseProfile.enabled,
    notes: baseProfile.notes,
  }
}

function isProfileDraftDirty(
  baseline: ProfileFormDraft,
  current: ProfileFormDraft,
): boolean {
  return (
    baseline.id !== current.id ||
    baseline.name !== current.name ||
    baseline.proxy !== current.proxy ||
    baseline.noProxy !== current.noProxy ||
    baseline.enabled !== current.enabled ||
    baseline.notes !== current.notes
  )
}

interface ValidatedProfileSubmission {
  valid: boolean
  errors: { id?: string; name?: string; proxy?: string }
  payload: Omit<ProxyProfileSaveInput, 'expectedGeneration' | 'idempotencyKey'>
}

function validateProfileDraft(
  draft: ProfileFormDraft,
  mode: 'create' | 'edit',
  options?: { targetDeletedOnServer?: boolean },
): ValidatedProfileSubmission {
  const errors: ValidatedProfileSubmission['errors'] = {}
  const targetDeletedOnServer = options?.targetDeletedOnServer === true
  const trimmedName = draft.name.trim()
  const trimmedId = draft.id.trim()
  const trimmedProxy = draft.proxy.trim()

  if (!trimmedName) {
    errors.name = '请填写命名配置名称。'
  }
  if (
    mode === 'create' &&
    trimmedName.length > 0 &&
    !hasAsciiSlugChar(trimmedId) &&
    !hasAsciiSlugChar(trimmedName)
  ) {
    errors.id = '纯非英文名称请填写包含英文或数字的配置 ID（例如 legacy-us）。'
  }

  const isUnchangedExistingProxy =
    !targetDeletedOnServer &&
    draft.originalProxy !== null &&
    trimmedProxy === draft.originalProxy.trim()

  if (!isUnchangedExistingProxy) {
    if (!trimmedProxy) {
      errors.proxy = '请填写代理地址。'
    } else if (containsMaskedProxyToken(trimmedProxy)) {
      errors.proxy = targetDeletedOnServer
        ? '原命名配置已在服务端被删除，已遮罩口令无法复用，请重新输入完整代理地址。'
        : MASKED_URL_VALIDATION_ERROR
    } else {
      const urlErr = validateCustomProxyUrl(trimmedProxy, '命名配置代理地址')
      if (urlErr) {
        errors.proxy = urlErr
      }
    }
  } else if (!trimmedProxy) {
    errors.proxy = '请填写代理地址。'
  }

  const hasErrors = Boolean(errors.id || errors.name || errors.proxy)
  return {
    valid: !hasErrors,
    errors,
    payload: {
      ...(mode === 'edit'
        ? { id: draft.id.trim() }
        : trimmedId.length > 0
          ? { id: trimmedId }
          : {}),
      name: trimmedName,
      proxy: trimmedProxy,
      noProxy: draft.noProxy.trim(),
      enabled: draft.enabled,
      notes: draft.notes.trim(),
      createOnly: mode === 'create',
    },
  }
}

interface ProxyProfileEditorModalBodyProps {
  editorSession: ProxyProfileEditorSession
  sessionEpoch: number
  onSaveProfile: (
    input: ProxyProfileSaveInput,
  ) => Promise<ProxyProfileSaveResult>
  onReloadProfiles: () => Promise<ProxyProfilesListSnapshot | null>
  onSavedSuccess: (result: ProxyProfileSaveResult) => Promise<void>
  onTestConnectivity?: (
    input: ProxyTestInput,
    signal?: AbortSignal,
  ) => Promise<ProxyTestResult>
  onRequestClose: () => void
  onForceClose: () => void
  onDirtyChange: (dirty: boolean) => void
  onSavingChange: (saving: boolean) => void
}

const ProxyProfileEditorModalBody = React.forwardRef<
  ProxyProfileEditorModalHandle,
  ProxyProfileEditorModalBodyProps
>(function ProxyProfileEditorModalBody(
  {
    editorSession,
    sessionEpoch,
    onSaveProfile,
    onReloadProfiles,
    onSavedSuccess,
    onTestConnectivity,
    onRequestClose,
    onForceClose,
    onDirtyChange,
    onSavingChange,
  },
  ref,
) {
  const [baseline, setBaseline] = React.useState<ProfileFormDraft>(() =>
    buildInitialProfileDraft(editorSession.baseProfile),
  )
  const [draft, setDraft] = React.useState<ProfileFormDraft>(() =>
    buildInitialProfileDraft(editorSession.baseProfile),
  )
  const [activeGeneration, setActiveGeneration] = React.useState<number>(
    editorSession.frozenGeneration,
  )
  const [fieldErrors, setFieldErrors] = React.useState<
    ValidatedProfileSubmission['errors']
  >({})
  const [formAlert, setFormAlert] = React.useState<string | null>(null)
  const [conflictState, setConflictState] =
    React.useState<ProfileConflictState | null>(null)
  const [serverTargetDeleted, setServerTargetDeleted] = React.useState(false)
  const [outcomeUnknownLocked, setOutcomeUnknownLocked] = React.useState(false)
  const [refreshingUnknown, setRefreshingUnknown] = React.useState(false)
  const [unknownRefreshError, setUnknownRefreshError] = React.useState<
    string | null
  >(null)
  const [saving, setSaving] = React.useState(false)
  const [testingUrl, setTestingUrl] = React.useState(false)
  const [testFeedback, setTestFeedback] =
    React.useState<ProxyConnectivityFeedback | null>(null)

  const savingRef = React.useRef(false)
  const testingRef = React.useRef(false)
  const testAbortRef = React.useRef<AbortController | null>(null)
  const testSeqRef = React.useRef(0)
  const opSeqRef = React.useRef(0)
  const mountedRef = React.useRef(true)
  const epochRef = React.useRef(sessionEpoch)
  const baselineRef = React.useRef(baseline)
  const conflictStateRef = React.useRef<ProfileConflictState | null>(
    conflictState,
  )

  React.useLayoutEffect(() => {
    epochRef.current = sessionEpoch
    baselineRef.current = baseline
    conflictStateRef.current = conflictState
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

  const abortProfileUrlTest = React.useCallback((clearFeedback = false) => {
    testSeqRef.current += 1
    testAbortRef.current?.abort()
    testAbortRef.current = null
    testingRef.current = false
    setTestingUrl(false)
    if (clearFeedback) {
      setTestFeedback(null)
    }
  }, [])

  const updateConflictState = React.useCallback(
    (next: ProfileConflictState | null) => {
      conflictStateRef.current = next
      setConflictState(next)
    },
    [],
  )

  const applyDraft = React.useCallback(
    (next: ProfileFormDraft, nextBaseline?: ProfileFormDraft) => {
      const compareBase = nextBaseline ?? baselineRef.current
      if (nextBaseline) {
        baselineRef.current = nextBaseline
        setBaseline(nextBaseline)
      } else {
        const curConflict = conflictStateRef.current
        if (
          curConflict?.latestSnapshot &&
          isValidGeneration(curConflict.latestSnapshot.generation)
        ) {
          setActiveGeneration(curConflict.latestSnapshot.generation)
          updateConflictState(null)
          setFormAlert(null)
        }
      }
      setDraft(next)
      onDirtyChange(isProfileDraftDirty(compareBase, next))
    },
    [onDirtyChange, updateConflictState],
  )

  const applySaving = React.useCallback(
    (next: boolean) => {
      savingRef.current = next
      setSaving(next)
      onSavingChange(next)
    },
    [onSavingChange],
  )

  React.useImperativeHandle(
    ref,
    () => ({
      clearSensitiveInputs: () => {
        abortProfileUrlTest(true)
        setDraft((prev) =>
          hasProxyCredentials(prev.proxy) ? { ...prev, proxy: '' } : prev,
        )
      },
    }),
    [abortProfileUrlTest],
  )

  const hasMaskedProfileUrl = containsMaskedProxyToken(draft.proxy)
  const isTargetDeletedOnServer =
    editorSession.mode === 'edit' &&
    (serverTargetDeleted ||
      (conflictState !== null &&
        conflictState.latestSnapshot !== null &&
        conflictState.serverProfile === null))
  const deletedTargetMaskedUrlBlocked =
    isTargetDeletedOnServer && hasMaskedProfileUrl

  const submitWithGeneration = async (targetGeneration: number) => {
    if (savingRef.current || outcomeUnknownLocked) return
    if (!isValidGeneration(targetGeneration)) {
      setFormAlert('缺少有效的 proxy 域版本号，已阻止提交，请刷新列表后重试。')
      return
    }

    const validation = validateProfileDraft(draft, editorSession.mode, {
      targetDeletedOnServer: isTargetDeletedOnServer,
    })
    setFieldErrors(validation.errors)
    if (!validation.valid) {
      setFormAlert('请先修正表单中的校验错误。')
      return
    }

    updateConflictState(null)
    setFormAlert(null)
    const opSeq = ++opSeqRef.current
    const startEpoch = epochRef.current
    const idempotencyKey = createProxyIdempotencyKey('proxy-profile')
    applySaving(true)

    try {
      const result = await onSaveProfile({
        ...validation.payload,
        expectedGeneration: targetGeneration,
        idempotencyKey,
      })

      if (
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== opSeqRef.current
      ) {
        return
      }

      if (result.degraded) {
        toast.warning('命名代理配置已保存，但备份文件写入降级，请检查磁盘与权限')
      } else {
        toast.success(
          editorSession.mode === 'create'
            ? '命名代理配置已创建'
            : '命名代理配置已更新',
        )
      }

      onDirtyChange(false)
      applySaving(false)
      await onSavedSuccess(result)
      if (mountedRef.current && epochRef.current === startEpoch) {
        onForceClose()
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

      const classified = classifyProxyError(
        error,
        editorSession.mode === 'create'
          ? '创建命名代理配置失败，请检查输入后重试。'
          : '保存命名代理配置失败，请检查输入后重试。',
      )

      if (classified.kind === 'outcome_unknown') {
        updateConflictState(null)
        setUnknownRefreshError(null)
        setOutcomeUnknownLocked(true)
        setFormAlert(classified.message)
        toast.error('保存结果未知，已锁定提交，请刷新列表核对')
        return
      }

      if (classified.kind === 'idempotency_conflict') {
        updateConflictState(null)
        setFormAlert(classified.message)
        toast.error('幂等键冲突，系统不会自动重放，请先核对状态')
        return
      }

      if (classified.kind === 'generation_conflict') {
        let latestSnapshot: ProxyProfilesListSnapshot | null = null
        let reloadErrMsg: string | null = null
        try {
          latestSnapshot = await onReloadProfiles()
          if (!latestSnapshot) {
            reloadErrMsg = '未能读取服务端最新命名代理配置列表，请刷新后重试。'
          }
        } catch (reloadErr) {
          reloadErrMsg = classifyProxyError(
            reloadErr,
            '读取服务端最新命名代理配置列表失败，请手动刷新后再试。',
          ).message
        }

        if (
          !mountedRef.current ||
          epochRef.current !== startEpoch ||
          opSeq !== opSeqRef.current
        ) {
          return
        }

        const lookupId =
          editorSession.mode === 'edit'
            ? editorSession.baseProfile?.id ?? draft.id.trim()
            : draft.id.trim()
        const serverProfile =
          latestSnapshot && lookupId
            ? (latestSnapshot.profiles.find((p) => p.id === lookupId) ?? null)
            : null

        setServerTargetDeleted(
          editorSession.mode === 'edit' &&
            latestSnapshot !== null &&
            serverProfile === null,
        )

        updateConflictState({
          previousGeneration: targetGeneration,
          latestSnapshot,
          serverProfile,
          reloadError: reloadErrMsg,
          conflictGenerationHint: classified.conflictGeneration,
        })
        setFormAlert(classified.message)
        toast.warning('命名代理配置版本冲突（409），已保留草稿')
        return
      }

      updateConflictState(null)
      setFormAlert(classified.message)
      toast.error(classified.message)
    } finally {
      if (mountedRef.current && opSeq === opSeqRef.current) {
        applySaving(false)
      }
    }
  }

  const handleDiscardAndLoadLatest = () => {
    if (!conflictState) return
    abortProfileUrlTest(true)
    if (
      editorSession.mode === 'edit' &&
      conflictState.latestSnapshot &&
      !conflictState.serverProfile
    ) {
      toast.info('该命名代理配置已在服务端被删除，已关闭编辑器')
      onDirtyChange(false)
      onForceClose()
      return
    }
    if (
      conflictState.serverProfile &&
      conflictState.latestSnapshot &&
      isValidGeneration(conflictState.latestSnapshot.generation)
    ) {
      const nextInitial = buildInitialProfileDraft(conflictState.serverProfile)
      setActiveGeneration(conflictState.latestSnapshot.generation)
      setServerTargetDeleted(false)
      updateConflictState(null)
      setFormAlert(null)
      setFieldErrors({})
      applyDraft(nextInitial, nextInitial)
      toast.info('已放弃草稿并载入服务端最新配置')
      return
    }
    if (
      conflictState.latestSnapshot &&
      isValidGeneration(conflictState.latestSnapshot.generation)
    ) {
      setActiveGeneration(conflictState.latestSnapshot.generation)
      setServerTargetDeleted(false)
      updateConflictState(null)
      setFormAlert(null)
      setFieldErrors({})
      const resetBase = buildInitialProfileDraft(editorSession.baseProfile)
      applyDraft(resetBase, resetBase)
      toast.info('已放弃本地草稿并重置为最新基线')
      return
    }
    // 兜底：409 重载列表失败（latestSnapshot === null）时恢复至打开前初始基线并解除冲突禁用态
    setActiveGeneration(editorSession.frozenGeneration)
    setServerTargetDeleted(false)
    updateConflictState(null)
    setFormAlert(null)
    setFieldErrors({})
    const fallbackBase = buildInitialProfileDraft(editorSession.baseProfile)
    applyDraft(fallbackBase, fallbackBase)
    toast.info('已放弃本地草稿，恢复至打开前的初始内容')
  }

  const handleTestProfileUrl = async () => {
    if (!onTestConnectivity || testingRef.current) return
    const trimmedProxy = draft.proxy.trim()
    if (!trimmedProxy) {
      setTestFeedback({
        ok: false,
        status: 0,
        latencyMs: null,
        maskedProxy: '',
        summary: '无法测试',
        reason: '请先填写代理地址后再测试连通性。',
        checkedAt: null,
      })
      return
    }
    if (containsMaskedProxyToken(trimmedProxy)) {
      setTestFeedback({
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
    const urlErr = validateCustomProxyUrl(trimmedProxy, '命名配置代理地址')
    if (urlErr) {
      setTestFeedback({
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

    testAbortRef.current?.abort()
    const controller = new AbortController()
    testAbortRef.current = controller
    const seq = ++testSeqRef.current
    const startEpoch = epochRef.current

    testingRef.current = true
    setTestingUrl(true)
    setTestFeedback(null)

    try {
      const result = await onTestConnectivity(
        { proxyUrl: trimmedProxy },
        controller.signal,
      )
      if (
        controller.signal.aborted ||
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        seq !== testSeqRef.current
      ) {
        return
      }
      setTestFeedback(formatProxyTestResult(result))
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
      setTestFeedback(formatProxyTestError(error))
    } finally {
      if (testAbortRef.current === controller) {
        testAbortRef.current = null
      }
      if (mountedRef.current && seq === testSeqRef.current) {
        testingRef.current = false
        setTestingUrl(false)
      }
    }
  }

  const handleConflictContinueEditing = () => {
    if (
      !conflictState?.latestSnapshot ||
      !isValidGeneration(conflictState.latestSnapshot.generation)
    ) {
      return
    }
    const nextGen = conflictState.latestSnapshot.generation
    setActiveGeneration(nextGen)
    updateConflictState(null)
    setFormAlert(null)
    toast.info(`已切换至最新基线 v${nextGen}，可继续核对与编辑草稿`)
  }

  const handleConflictResubmit = () => {
    if (
      deletedTargetMaskedUrlBlocked ||
      !conflictState?.latestSnapshot ||
      !isValidGeneration(conflictState.latestSnapshot.generation)
    ) {
      return
    }
    const nextGen = conflictState.latestSnapshot.generation
    setActiveGeneration(nextGen)
    updateConflictState(null)
    void submitWithGeneration(nextGen)
  }

  const handleRefreshAfterUnknown = async () => {
    if (refreshingUnknown) return
    const startEpoch = epochRef.current
    setRefreshingUnknown(true)
    setUnknownRefreshError(null)
    try {
      const latest = await onReloadProfiles()
      if (!mountedRef.current || epochRef.current !== startEpoch) return
      if (latest) {
        toast.info('已刷新命名代理配置列表，请核对当前状态')
        onDirtyChange(false)
        onForceClose()
      } else {
        const msg =
          '未能读取最新命名代理配置列表，当前锁定状态与草稿已保留，请稍后重试。'
        setUnknownRefreshError(msg)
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
        '刷新命名代理配置列表失败，当前锁定状态与草稿已保留，请稍后重试。',
      )
      setUnknownRefreshError(classified.message)
      toast.error(classified.message)
    } finally {
      if (mountedRef.current && epochRef.current === startEpoch) {
        setRefreshingUnknown(false)
      }
    }
  }

  const isMaskedExisting =
    draft.originalProxy !== null &&
    containsMaskedProxyToken(draft.originalProxy)

  return (
    <>
      <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
        <div className="flex flex-wrap items-center gap-2">
          <DialogTitle>
            {editorSession.mode === 'create'
              ? '新建命名代理配置'
              : `编辑命名代理配置 · ${editorSession.baseProfile?.name ?? draft.id}`}
          </DialogTitle>
          <Badge
            variant="neutral"
            data-generation={activeGeneration}
            className="h-5 px-1.5 text-[11px] tabular-nums"
          >
            v{activeGeneration}
          </Badge>
        </div>
        <DialogDescription className="mt-1">
          维护可复用的单地址命名代理条目；保留原脱敏地址将沿用已存口令。
        </DialogDescription>
      </div>

      <form
        id="proxy-profile-editor-form"
        aria-label={
          editorSession.mode === 'create'
            ? '新建命名代理配置表单'
            : '编辑命名代理配置表单'
        }
        onSubmit={(event) => {
          event.preventDefault()
          void submitWithGeneration(activeGeneration)
        }}
        className="console-scroll flex-1 divide-y divide-[var(--border)] overflow-y-auto px-5"
      >
        {(outcomeUnknownLocked ||
          conflictState ||
          (deletedTargetMaskedUrlBlocked &&
            !conflictState &&
            !outcomeUnknownLocked) ||
          (formAlert && !conflictState && !outcomeUnknownLocked)) && (
          <div className="space-y-3 py-4">
            {outcomeUnknownLocked && (
              <div
                role="alert"
                className="space-y-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-2.5 text-[12px]"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex min-w-0 items-start gap-2">
                    <ShieldAlert
                      className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>
                      本次保存结果未知，已锁定再次提交；请先刷新列表核对是否已落盘。
                    </span>
                  </div>
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={refreshingUnknown}
                    onClick={() => void handleRefreshAfterUnknown()}
                  >
                    <RefreshCw
                      className={
                        refreshingUnknown ? 'size-3.5 animate-spin' : 'size-3.5'
                      }
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>{refreshingUnknown ? '刷新中…' : '刷新列表核对'}</span>
                  </Button>
                </div>
                {unknownRefreshError && (
                  <p className="border-t border-[var(--status-abnormal-border)]/70 pt-2 text-[var(--status-abnormal)]">
                    {unknownRefreshError}
                  </p>
                )}
              </div>
            )}

            {conflictState && (
              <div
                role="alert"
                aria-label="命名代理配置版本冲突对比"
                className="space-y-2.5 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/40 p-3 text-[12px]"
              >
                <div className="flex items-start gap-2">
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <div className="min-w-0 space-y-0.5">
                    <p className="font-medium text-[var(--foreground)] tabular-nums">
                      命名配置版本已变更（原基线 v
                      {conflictState.previousGeneration}
                      {conflictState.latestSnapshot &&
                      isValidGeneration(conflictState.latestSnapshot.generation)
                        ? ` → 服务端最新 v${conflictState.latestSnapshot.generation}`
                        : conflictState.conflictGenerationHint !== null
                          ? ` → 服务端 v${conflictState.conflictGenerationHint}`
                          : ''}
                      ）
                    </p>
                    <p className="text-[var(--muted-foreground)]">
                      草稿已保留；可刷新基线继续编辑核对，或确认后按最新基线提交。
                    </p>
                  </div>
                </div>

                {conflictState.reloadError ? (
                  <div className="border-l-2 border-[var(--status-abnormal)] pl-3 text-[var(--status-abnormal)]">
                    {conflictState.reloadError}
                  </div>
                ) : conflictState.serverProfile ? (
                  <div className="grid grid-cols-1 gap-2 border-y border-[var(--border)] bg-[var(--card)]/75 px-3 py-2 sm:grid-cols-2">
                    <div className="space-y-0.5">
                      <p className="text-[11.5px] font-semibold text-[var(--muted-foreground)]">
                        服务端最新
                      </p>
                      <p className="truncate">
                        {conflictState.serverProfile.name}（
                        {conflictState.serverProfile.enabled
                          ? '已启用'
                          : '已停用'}
                        ）
                      </p>
                      <p className="font-mono break-all text-[11.5px] text-[var(--muted-foreground)]">
                        {maskProxyUrlForDisplay(
                          conflictState.serverProfile.proxy,
                        ) || '—'}
                      </p>
                    </div>
                    <div className="space-y-0.5 border-t border-[var(--border)] pt-2 sm:border-t-0 sm:border-l sm:pt-0 sm:pl-3">
                      <p className="text-[11.5px] font-semibold text-[var(--primary-text)]">
                        你的草稿
                      </p>
                      <p className="truncate">
                        {draft.name || '—'}（
                        {draft.enabled ? '已启用' : '已停用'}）
                      </p>
                      <p className="font-mono break-all text-[11.5px] text-[var(--muted-foreground)]">
                        {maskProxyUrlForDisplay(draft.proxy) || '—'}
                      </p>
                    </div>
                  </div>
                ) : (
                  <div className="space-y-1.5">
                    <p className="border-y border-[var(--border)] bg-[var(--card)]/75 px-3 py-2 text-[var(--muted-foreground)]">
                      {editorSession.mode === 'edit'
                        ? '该命名代理配置已在服务端被删除；确认提交将按当前草稿新建，或放弃并关闭。'
                        : '服务端代理配置版本号已更新，可刷新基线继续编辑或按最新基线提交。'}
                    </p>
                    {deletedTargetMaskedUrlBlocked && (
                      <p className="border-l-2 border-[var(--status-abnormal)] pl-3 text-[var(--status-abnormal)]">
                        原命名配置已在服务端被删除，当前代理地址仍包含已遮罩口令（[REDACTED]@）；删除后已遮罩凭据无法再保留，请刷新基线后输入完整新代理地址再提交，或放弃并关闭。
                      </p>
                    )}
                  </div>
                )}

                <div className="flex flex-wrap items-center justify-end gap-2">
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={saving}
                    onClick={handleDiscardAndLoadLatest}
                  >
                    {conflictState.reloadError !== null
                      ? '放弃草稿'
                      : '放弃草稿加载最新'}
                  </Button>
                  {conflictState.latestSnapshot &&
                    isValidGeneration(conflictState.latestSnapshot.generation) && (
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={saving || outcomeUnknownLocked}
                        onClick={handleConflictContinueEditing}
                      >
                        以最新基线继续编辑
                      </Button>
                    )}
                  <Button
                    variant="primary"
                    size="sm"
                    disabled={
                      saving ||
                      outcomeUnknownLocked ||
                      deletedTargetMaskedUrlBlocked ||
                      !conflictState.latestSnapshot ||
                      !isValidGeneration(conflictState.latestSnapshot.generation)
                    }
                    onClick={handleConflictResubmit}
                  >
                    以最新基线提交草稿
                  </Button>
                </div>
              </div>
            )}

            {deletedTargetMaskedUrlBlocked &&
              !conflictState &&
              !outcomeUnknownLocked && (
                <div
                  role="alert"
                  className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-2.5 text-[12px]"
                >
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>
                    原命名配置已在服务端被删除，当前代理地址仍包含已遮罩口令（[REDACTED]@）；删除后已遮罩凭据无法再保留，请输入完整新代理地址后再保存，或取消关闭。
                  </span>
                </div>
              )}

            {formAlert && !conflictState && !outcomeUnknownLocked && (
              <div
                role="alert"
                className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-2.5 text-[12px]"
              >
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>{formAlert}</span>
              </div>
            )}
          </div>
        )}

        {/* 基础标识与地址 */}
        <div className="space-y-4 py-4">
          <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2">
            <div className="space-y-1.5">
              <label
                htmlFor="proxy-profile-id"
                className="block text-[12.5px] font-medium text-[var(--foreground)]"
              >
                配置 ID
                <span className="ml-1 font-normal text-[var(--muted-foreground)]">
                  {editorSession.mode === 'create' ? '（可选）' : '（只读）'}
                </span>
              </label>
              <Input
                id="proxy-profile-id"
                aria-label="命名配置 ID"
                value={draft.id}
                disabled={editorSession.mode === 'edit' || saving}
                autoComplete="off"
                spellCheck={false}
                placeholder="留空按名称生成，例如 corp-proxy"
                className="font-mono text-[12.5px]"
                onChange={(event) => {
                  setFormAlert(null)
                  setFieldErrors((prev) => ({ ...prev, id: undefined }))
                  applyDraft({ ...draft, id: event.target.value })
                }}
              />
              {fieldErrors.id && (
                <p
                  role="alert"
                  className="text-[11.5px] text-[var(--status-abnormal)]"
                >
                  {fieldErrors.id}
                </p>
              )}
            </div>

            <div className="space-y-1.5">
              <label
                htmlFor="proxy-profile-name"
                className="block text-[12.5px] font-medium text-[var(--foreground)]"
              >
                配置名称
              </label>
              <Input
                id="proxy-profile-name"
                aria-label="命名配置名称"
                value={draft.name}
                disabled={saving}
                placeholder="例如：公司出口代理"
                onChange={(event) => {
                  setFormAlert(null)
                  setFieldErrors((prev) => ({ ...prev, name: undefined }))
                  applyDraft({ ...draft, name: event.target.value })
                }}
              />
              {fieldErrors.name && (
                <p
                  role="alert"
                  className="text-[11.5px] text-[var(--status-abnormal)]"
                >
                  {fieldErrors.name}
                </p>
              )}
            </div>
          </div>

          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <label
                htmlFor="proxy-profile-url"
                className="block text-[12.5px] font-medium text-[var(--foreground)]"
              >
                代理地址
              </label>
              {onTestConnectivity && (
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  disabled={saving || testingUrl}
                  aria-busy={testingUrl || undefined}
                  aria-label="测试当前代理地址连通性"
                  onClick={() => void handleTestProfileUrl()}
                  className="h-7 px-2 text-[11.5px]"
                >
                  {testingUrl ? (
                    <Loader2
                      className="size-3 animate-spin"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  ) : (
                    <Activity
                      className="size-3"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  )}
                  <span>{testingUrl ? '测试中…' : '测试连通性'}</span>
                </Button>
              )}
            </div>
            <Input
              id="proxy-profile-url"
              aria-label="命名配置代理地址"
              value={draft.proxy}
              disabled={saving}
              autoComplete="off"
              spellCheck={false}
              placeholder="http://host:3128 或 socks5h://user:pass@host:1080"
              className="font-mono text-[12.5px]"
              onChange={(event) => {
                abortProfileUrlTest(true)
                setFormAlert(null)
                setFieldErrors((prev) => ({ ...prev, proxy: undefined }))
                applyDraft({ ...draft, proxy: event.target.value })
              }}
            />
            {testFeedback && (
              <div
                role="status"
                className={cn(
                  'flex flex-wrap items-center gap-x-2 gap-y-1 rounded-md px-2.5 py-1.5 text-[11.5px] tabular-nums',
                  testFeedback.ok
                    ? 'bg-[var(--status-normal-bg)] text-[var(--status-normal)]'
                    : 'bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]',
                )}
              >
                <span
                  aria-hidden="true"
                  className={cn(
                    'size-1.5 shrink-0 rounded-full',
                    testFeedback.ok
                      ? 'bg-[var(--status-normal-bar)]'
                      : 'bg-[var(--status-abnormal-bar)]',
                  )}
                />
                <span className="font-medium">
                  {testFeedback.ok
                    ? testFeedback.summary
                    : `${testFeedback.summary}：${testFeedback.reason}`}
                </span>
                {testFeedback.maskedProxy && (
                  <span className="font-mono text-[11px] opacity-85">
                    {testFeedback.maskedProxy}
                  </span>
                )}
              </div>
            )}
            {isMaskedExisting &&
              !isTargetDeletedOnServer &&
              draft.proxy.trim() === draft.originalProxy?.trim() && (
                <p className="text-[11.5px] text-[var(--muted-foreground)]">
                  保留原脱敏地址将沿用已存口令；如需更改请完整输入新代理地址。
                </p>
              )}
            {isTargetDeletedOnServer &&
              containsMaskedProxyToken(draft.proxy) &&
              !fieldErrors.proxy && (
                <p
                  role="alert"
                  className="text-[11.5px] text-[var(--status-abnormal)]"
                >
                  原命名配置已在服务端被删除，已遮罩口令无法复用，请输入完整新代理地址。
                </p>
              )}
            {fieldErrors.proxy && (
              <p
                role="alert"
                className="text-[11.5px] text-[var(--status-abnormal)]"
              >
                {fieldErrors.proxy}
              </p>
            )}
          </div>
        </div>

        {/* 附加选项与启用状态 */}
        <div className="space-y-4 py-4">
          <div className="space-y-1.5">
            <label
              htmlFor="proxy-profile-noproxy"
              className="block text-[12.5px] font-medium text-[var(--foreground)]"
            >
              直连跳过地址
              <span className="ml-1 font-normal text-[var(--muted-foreground)]">
                （可选）
              </span>
            </label>
            <Input
              id="proxy-profile-noproxy"
              aria-label="命名配置跳过列表"
              value={draft.noProxy}
              disabled={saving}
              autoComplete="off"
              spellCheck={false}
              placeholder="localhost,127.0.0.1"
              className="font-mono text-[12.5px]"
              onChange={(event) =>
                applyDraft({ ...draft, noProxy: event.target.value })
              }
            />
          </div>

          <div className="space-y-1.5">
            <label
              htmlFor="proxy-profile-notes"
              className="block text-[12.5px] font-medium text-[var(--foreground)]"
            >
              备注
              <span className="ml-1 font-normal text-[var(--muted-foreground)]">
                （可选）
              </span>
            </label>
            <Input
              id="proxy-profile-notes"
              aria-label="命名配置备注"
              value={draft.notes}
              disabled={saving}
              placeholder="说明用途或线路备注"
              onChange={(event) =>
                applyDraft({ ...draft, notes: event.target.value })
              }
            />
          </div>

          <div className="flex items-center justify-between gap-4 pt-1">
            <div className="min-w-0">
              <label
                htmlFor="proxy-profile-enabled"
                className="block cursor-pointer text-[13px] font-medium text-[var(--foreground)]"
              >
                启用该命名配置
              </label>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                停用后不会作为活跃出口使用。
              </p>
            </div>
            <StretchSwitch
              id="proxy-profile-enabled"
              checked={draft.enabled}
              disabled={saving}
              aria-label="启用该命名配置"
              onCheckedChange={(checked) =>
                applyDraft({ ...draft, enabled: checked })
              }
            />
          </div>
        </div>
      </form>

      <div className="flex flex-wrap items-center justify-end gap-2 border-t border-[var(--border)] px-5 py-3">
        <Button
          variant="ghost"
          size="sm"
          disabled={saving}
          onClick={onRequestClose}
        >
          取消
        </Button>
        <Button
          type="submit"
          form="proxy-profile-editor-form"
          variant="primary"
          size="sm"
          disabled={
            saving ||
            outcomeUnknownLocked ||
            conflictState !== null ||
            deletedTargetMaskedUrlBlocked
          }
          aria-busy={saving}
        >
          {saving && (
            <Loader2
              className="size-3.5 animate-spin"
              strokeWidth={1.75}
              aria-hidden="true"
            />
          )}
          <span>
            {saving
              ? '保存中…'
              : editorSession.mode === 'create'
                ? '创建命名配置'
                : '保存命名配置'}
          </span>
        </Button>
      </div>
    </>
  )
})

export const ProxyProfileEditorModal = React.forwardRef<
  ProxyProfileEditorModalHandle,
  ProxyProfileEditorModalProps
>(function ProxyProfileEditorModal(
  {
    editorSession,
    sessionEpoch,
    overlayBlocked,
    returnFocusTo,
    onSaveProfile,
    onReloadProfiles,
    onSavedSuccess,
    onTestConnectivity,
    onRequestClose,
    onForceClose,
    onDirtyChange,
    onSavingChange,
  },
  ref,
) {
  const open = editorSession !== null
  const [isSaving, setIsSaving] = React.useState(false)
  const savingRef = React.useRef(false)
  const openRef = React.useRef(open)
  const mountedRef = React.useRef(true)
  const wasOpenRef = React.useRef(false)
  const handledCloseFocusRef = React.useRef(false)
  const focusTimerRef = React.useRef<number | null>(null)

  React.useLayoutEffect(() => {
    openRef.current = open
  })

  React.useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      if (focusTimerRef.current !== null) {
        window.clearTimeout(focusTimerRef.current)
        focusTimerRef.current = null
      }
    }
  }, [])

  const scheduleFocusRestore = React.useCallback(
    (target: HTMLElement | null) => {
      restoreProxyFocus(target)
      if (focusTimerRef.current !== null) {
        window.clearTimeout(focusTimerRef.current)
      }
      focusTimerRef.current = window.setTimeout(() => {
        focusTimerRef.current = null
        if (!mountedRef.current || openRef.current) return
        const active = document.activeElement
        if (
          active === null ||
          active === document.body ||
          active.id === 'console-page-heading'
        ) {
          restoreProxyFocus(target)
        }
      }, 0)
    },
    [],
  )

  React.useEffect(() => {
    if (open) {
      if (focusTimerRef.current !== null) {
        window.clearTimeout(focusTimerRef.current)
        focusTimerRef.current = null
      }
      wasOpenRef.current = true
      handledCloseFocusRef.current = false
      return
    }
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      if (!handledCloseFocusRef.current) {
        handledCloseFocusRef.current = true
        scheduleFocusRestore(returnFocusTo)
      }
    }
  }, [open, returnFocusTo, scheduleFocusRestore])

  const handleSavingChange = React.useCallback(
    (next: boolean) => {
      savingRef.current = next
      setIsSaving(next)
      onSavingChange(next)
    },
    [onSavingChange],
  )

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) {
          if (savingRef.current || overlayBlocked) return
          onRequestClose()
        }
      }}
    >
      <DialogContent
        side="center"
        hideCloseButton={isSaving}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          handledCloseFocusRef.current = true
          scheduleFocusRestore(returnFocusTo)
        }}
        onEscapeKeyDown={(event) => {
          if (savingRef.current || overlayBlocked) {
            event.preventDefault()
          }
        }}
        onPointerDownOutside={(event) => {
          if (savingRef.current || overlayBlocked) {
            event.preventDefault()
          }
        }}
        onInteractOutside={(event) => {
          if (savingRef.current || overlayBlocked) {
            event.preventDefault()
          }
        }}
        className="flex max-h-[86dvh] w-[min(600px,calc(100vw-24px))] flex-col p-0"
      >
        {editorSession ? (
          <ProxyProfileEditorModalBody
            ref={ref}
            key={`${editorSession.mode}|${editorSession.baseProfile?.id ?? 'new'}|${editorSession.openSeq}|${sessionEpoch}`}
            editorSession={editorSession}
            sessionEpoch={sessionEpoch}
            onSaveProfile={onSaveProfile}
            onReloadProfiles={onReloadProfiles}
            onSavedSuccess={onSavedSuccess}
            onTestConnectivity={onTestConnectivity}
            onRequestClose={onRequestClose}
            onForceClose={onForceClose}
            onDirtyChange={onDirtyChange}
            onSavingChange={handleSavingChange}
          />
        ) : null}
      </DialogContent>
    </Dialog>
  )
})

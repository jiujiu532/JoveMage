import * as React from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { toast } from 'sonner'
import { isAbortError } from '@/api/http'
import { DirtySaveBar } from '@/components/console/DirtySaveBar'
import type { SystemSettingsSnapshot } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import {
  onForcedNavigationBypass,
  useUnsavedGuard,
} from '@/hooks/useUnsavedGuard'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import {
  SettingsConfigDomainContext,
  type SettingsConfigDomainContextValue,
  type SettingsConflictState,
  type SettingsSaveFeedback,
} from './settingsConfigDomainStore'
import {
  buildSettingsConflictDiffs,
  buildSettingsDeltaPatch,
  classifySettingsError,
  createSettingsDraftFromSnapshot,
  createSettingsIdempotencyKey,
  isSettingsConfigDomainPath,
  mergeDraftOntoLatestBaseline,
  validateSettingsDraft,
  type SettingsDraft,
  type SettingsSubRoutePath,
} from './settingsHelpers'
import { SettingsUnsavedDialog } from './SettingsUnsavedDialog'

export interface SettingsConfigDomainProviderProps {
  readonly activeSubPath: SettingsSubRoutePath
  readonly children: React.ReactNode
}

/**
 * C06 配置域（基础配置 / ChatGPT / Vivify / igly / 图片错误提示）共享草稿上下文：
 * - 在 5 个配置子页间切换保留草稿且不弹离页打断；
 * - 离开配置域（切至 `/settings/security`、`/settings/api-docs`、侧栏他页或浏览器后退/刷新）时由
 *   `useUnsavedGuard` 触发三选一确认弹窗（继续编辑 / 放弃并离开 / 保存并离开）；
 * - 画布底部唯一 `.dk-dirty-bar` 与 `Ctrl/⌘+S` 快捷键共用同一校验与增量补丁提交流程；
 * - 停留在 `/settings/security` 时绝不向 `/api/settings` 发起请求，保持两域彻底隔离。
 */
export function SettingsConfigDomainProvider({
  activeSubPath,
  children,
}: SettingsConfigDomainProviderProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()
  const navigate = useNavigate()

  const isConfigDomainRoute = isSettingsConfigDomainPath(activeSubPath)
  const needsSettingsRead = activeSubPath !== '/settings/security'

  const [baseline, setBaseline] = React.useState<SystemSettingsSnapshot | null>(
    null,
  )
  const [draft, setDraft] = React.useState<SettingsDraft | null>(null)
  const [loading, setLoading] = React.useState(false)
  const [loadError, setLoadError] = React.useState('')
  const [saving, setSaving] = React.useState(false)
  const [saveFeedback, setSaveFeedback] =
    React.useState<SettingsSaveFeedback | null>(null)
  const [conflictState, setConflictState] =
    React.useState<SettingsConflictState | null>(null)
  const [outcomeUnknownMessage, setOutcomeUnknownMessage] = React.useState<
    string | null
  >(null)
  const [showValidationSummary, setShowValidationSummary] =
    React.useState(false)

  const mountedRef = React.useRef(true)
  const sessionEpochRef = React.useRef(session.sessionEpoch)
  const draftRevisionRef = React.useRef(0)
  const loadedForEpochRef = React.useRef<number | null>(null)
  const readAbortRef = React.useRef<AbortController | null>(null)
  const saveAbortRef = React.useRef<AbortController | null>(null)
  const savingRef = React.useRef(false)
  const baselineRef = React.useRef<SystemSettingsSnapshot | null>(null)
  const draftRef = React.useRef<SettingsDraft | null>(null)
  const conflictStateRef = React.useRef<SettingsConflictState | null>(null)

  React.useLayoutEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
    baselineRef.current = baseline
    draftRef.current = draft
    conflictStateRef.current = conflictState
  })

  const reloadSettings = React.useCallback(
    async (options?: {
      preserveDraft?: boolean
    }): Promise<SystemSettingsSnapshot | null> => {
      if (
        !auth.getSession().authenticated ||
        typeof dataSource.getSystemSettings !== 'function'
      ) {
        return null
      }
      const startEpoch = sessionEpochRef.current
      readAbortRef.current?.abort()
      const controller = new AbortController()
      readAbortRef.current = controller
      setLoading(true)
      setLoadError('')
      try {
        const snapshot = await dataSource.getSystemSettings(controller.signal)
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current
        ) {
          return null
        }
        loadedForEpochRef.current = startEpoch
        setBaseline(snapshot)
        if (!options?.preserveDraft) {
          draftRevisionRef.current += 1
          setDraft(createSettingsDraftFromSnapshot(snapshot))
          setConflictState(null)
          setOutcomeUnknownMessage(null)
          setShowValidationSummary(false)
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
        const classified = classifySettingsError(
          err,
          '加载系统设置失败，请稍后重试。',
        )
        setLoadError(classified.message)
        if (baselineRef.current) {
          toast.error(classified.message)
        }
        return null
      } finally {
        if (readAbortRef.current === controller) {
          readAbortRef.current = null
          if (mountedRef.current) {
            setLoading(false)
          }
        }
      }
    },
    [auth, dataSource],
  )

  // 按需加载：仅当已登录且当前在配置域或接口接入页（非 /settings/security）且本代次尚未载入时读取
  React.useEffect(() => {
    if (!session.authenticated || !needsSettingsRead) return
    if (loadedForEpochRef.current === session.sessionEpoch && baselineRef.current) {
      return
    }
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      void reloadSettings()
    })
    return () => {
      cancelled = true
    }
  }, [
    session.authenticated,
    session.sessionEpoch,
    needsSettingsRead,
    reloadSettings,
  ])

  // 会话切换、401/改密/登出强制旁路与卸载清理
  React.useEffect(() => {
    mountedRef.current = true
    const abortAll = () => {
      readAbortRef.current?.abort()
      readAbortRef.current = null
      saveAbortRef.current?.abort()
      saveAbortRef.current = null
    }
    const clearAllState = () => {
      abortAll()
      savingRef.current = false
      loadedForEpochRef.current = null
      draftRevisionRef.current += 1
      if (mountedRef.current) {
        setBaseline(null)
        setDraft(null)
        setLoading(false)
        setLoadError('')
        setSaving(false)
        setSaveFeedback(null)
        setConflictState(null)
        setOutcomeUnknownMessage(null)
        setShowValidationSummary(false)
      }
    }

    const unsubBypass = onForcedNavigationBypass(() => {
      abortAll()
      savingRef.current = false
      if (mountedRef.current) {
        setSaving(false)
        if (baselineRef.current) {
          draftRevisionRef.current += 1
          setDraft(createSettingsDraftFromSnapshot(baselineRef.current))
        }
        setConflictState(null)
        setOutcomeUnknownMessage(null)
        setShowValidationSummary(false)
      }
    })

    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        clearAllState()
      }
    })

    return () => {
      mountedRef.current = false
      unsubBypass()
      unsubAuth()
      abortAll()
    }
  }, [auth])

  const hasValidGeneration = Boolean(
    baseline && isValidGeneration(baseline.generation),
  )

  const validation = React.useMemo(
    () => (draft ? validateSettingsDraft(draft) : null),
    [draft],
  )

  const delta = React.useMemo(
    () => (draft && baseline ? buildSettingsDeltaPatch(draft, baseline) : null),
    [draft, baseline],
  )

  const dirtyCount = delta?.dirtyCount ?? 0
  const isDirty = dirtyCount > 0

  const updateDraft = React.useCallback(
    (updater: (prev: SettingsDraft) => SettingsDraft) => {
      if (outcomeUnknownMessage !== null) return
      setDraft((prev) => {
        if (!prev) return prev
        const next = updater(prev)
        if (next !== prev) {
          draftRevisionRef.current += 1
        }
        return next
      })
      setSaveFeedback(null)
    },
    [outcomeUnknownMessage],
  )

  const resetDraft = React.useCallback(() => {
    if (!baselineRef.current || savingRef.current) return
    draftRevisionRef.current += 1
    setDraft(createSettingsDraftFromSnapshot(baselineRef.current))
    setConflictState(null)
    setOutcomeUnknownMessage(null)
    setSaveFeedback(null)
    setShowValidationSummary(false)
  }, [])

  const fetchLatestForConflict = React.useCallback(
    async (
      oldBase: SystemSettingsSnapshot,
      currentDraft: SettingsDraft,
      previousGeneration: number,
      message: string,
      conflictGenerationHint: number | null,
    ) => {
      const startEpoch = sessionEpochRef.current
      setConflictState({
        message,
        previousGeneration,
        conflictGenerationHint,
        oldBaseline: oldBase,
        loadingLatest: true,
        latestSnapshot: null,
        latestLoadError: '',
        diffs: [],
      })

      if (typeof dataSource.getSystemSettings !== 'function') {
        setConflictState((prev) =>
          prev
            ? {
                ...prev,
                loadingLatest: false,
                latestLoadError: '当前数据源不支持重新拉取配置。',
              }
            : null,
        )
        return
      }

      readAbortRef.current?.abort()
      const controller = new AbortController()
      readAbortRef.current = controller
      try {
        const latest = await dataSource.getSystemSettings(controller.signal)
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current
        ) {
          return
        }
        const latestDiffs = buildSettingsConflictDiffs(
          currentDraft,
          oldBase,
          latest,
        )
        setConflictState((prev) =>
          prev
            ? {
                ...prev,
                loadingLatest: false,
                latestSnapshot: latest,
                latestLoadError: '',
                diffs: latestDiffs,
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
        const classified = classifySettingsError(
          err,
          '拉取最新服务端配置失败，请稍后重试。',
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
        if (readAbortRef.current === controller) {
          readAbortRef.current = null
        }
      }
    },
    [dataSource],
  )

  const retryLoadConflictLatest = React.useCallback(async () => {
    const cs = conflictStateRef.current
    const curDraft = draftRef.current
    if (!cs || !curDraft || savingRef.current) return
    await fetchLatestForConflict(
      cs.oldBaseline,
      curDraft,
      cs.previousGeneration,
      cs.message,
      cs.conflictGenerationHint,
    )
  }, [fetchLatestForConflict])

  const discardDraftAndLoadLatest = React.useCallback(() => {
    const cs = conflictStateRef.current
    if (!cs?.latestSnapshot || savingRef.current) return
    draftRevisionRef.current += 1
    setBaseline(cs.latestSnapshot)
    setDraft(createSettingsDraftFromSnapshot(cs.latestSnapshot))
    setConflictState(null)
    setOutcomeUnknownMessage(null)
    setSaveFeedback(null)
    setShowValidationSummary(false)
    toast.info(`已放弃草稿并加载服务端最新配置（v${cs.latestSnapshot.generation ?? '未知'}）`)
  }, [])

  const guard = useUnsavedGuard({
    active:
      isConfigDomainRoute &&
      (isDirty ||
        saving ||
        conflictState !== null ||
        outcomeUnknownMessage !== null),
    bypass: !session.authenticated,
    shouldBypass: () => !auth.getSession().authenticated,
    allowNavigation: ({ currentPathname, nextPathname }) =>
      isSettingsConfigDomainPath(currentPathname) &&
      isSettingsConfigDomainPath(nextPathname),
    onPageHide: () => {
      readAbortRef.current?.abort()
      readAbortRef.current = null
      saveAbortRef.current?.abort()
      saveAbortRef.current = null
      savingRef.current = false
      if (mountedRef.current) {
        setSaving(false)
        setLoading(false)
      }
    },
    onBFCacheRestore: () => {
      if (
        mountedRef.current &&
        auth.getSession().authenticated &&
        needsSettingsRead &&
        !isDirty &&
        !savingRef.current &&
        conflictStateRef.current === null &&
        outcomeUnknownMessage === null
      ) {
        void reloadSettings({ preserveDraft: false })
      }
    },
    onDiscard: () => {
      if (baselineRef.current) {
        draftRevisionRef.current += 1
        setDraft(createSettingsDraftFromSnapshot(baselineRef.current))
      }
      setConflictState(null)
      setOutcomeUnknownMessage(null)
      setSaveFeedback(null)
      setShowValidationSummary(false)
    },
    dialog: {
      title: '系统设置存在未保存更改',
      description:
        '您即将离开系统设置配置域。请选择继续编辑、放弃未保存更改并离开，或立即校验并保存后离开。',
    },
  })

  const jumpToValidationIssue = React.useCallback(
    (section: SettingsSubRoutePath, fieldId: string) => {
      const focusTarget = () => {
        window.setTimeout(() => {
          document.getElementById(fieldId)?.focus()
        }, 40)
      }
      if (activeSubPath !== section) {
        void navigate({ to: section }).then(focusTarget)
      } else {
        focusTarget()
      }
    },
    [activeSubPath, navigate],
  )

  const submitDraftAgainstBaseline = React.useCallback(
    async (options: {
      targetDraft: SettingsDraft
      targetBaseline: SystemSettingsSnapshot
      fromLeaveModal: boolean
      idempotencyScope: string
    }): Promise<boolean> => {
      if (
        savingRef.current ||
        typeof dataSource.updateSystemSettings !== 'function'
      ) {
        return false
      }

      const check = validateSettingsDraft(options.targetDraft)
      if (!check.valid) {
        setShowValidationSummary(true)
        const first = check.issues[0]
        if (first) {
          toast.error(first.message)
          if (options.fromLeaveModal) {
            guard.cancelBlock()
          }
          jumpToValidationIssue(first.section, first.fieldId)
        }
        return false
      }

      if (!isValidGeneration(options.targetBaseline.generation)) {
        const msg =
          '当前缺少有效的系统配置版本号，已阻止保存以防止盲覆盖，请先刷新核对。'
        setSaveFeedback({ tone: 'error', message: msg })
        toast.error(msg)
        if (options.fromLeaveModal) {
          guard.cancelBlock()
        }
        return false
      }

      const computed = buildSettingsDeltaPatch(
        options.targetDraft,
        options.targetBaseline,
      )
      if (Object.keys(computed.patch).length === 0) {
        if (options.fromLeaveModal) {
          guard.proceedAfterSave?.()
        }
        return true
      }

      const savedRevision = draftRevisionRef.current
      const startEpoch = sessionEpochRef.current
      saveAbortRef.current?.abort()
      const controller = new AbortController()
      saveAbortRef.current = controller

      savingRef.current = true
      setSaving(true)
      setSaveFeedback(null)
      setShowValidationSummary(false)

      try {
        const result = await dataSource.updateSystemSettings(
          {
            patch: computed.patch,
            expectedGeneration: options.targetBaseline.generation,
            idempotencyKey: createSettingsIdempotencyKey(
              options.idempotencyScope,
            ),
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

        const nextBaseline = result.config
        setBaseline(nextBaseline)
        setConflictState(null)
        setOutcomeUnknownMessage(null)

        // 通知关联读缓存（渠道目录与模型目录）在下一次使用时刷新
        void queryClient.invalidateQueries({ queryKey: ['channels-catalog'] })
        void queryClient.invalidateQueries({ queryKey: ['model-catalog'] })

        const editedInFlight = draftRevisionRef.current !== savedRevision
        if (!editedInFlight) {
          draftRevisionRef.current += 1
          setDraft(createSettingsDraftFromSnapshot(nextBaseline))
        }

        // 如实反馈 apply_mode 与 degraded 状态（A22）
        let feedback: SettingsSaveFeedback
        if (result.degraded || result.applyMode === 'degraded') {
          const details: string[] = [
            '主配置文件已写入并校验通过，但 .bak 备份文件更新失败，请尽快核查磁盘权限与可用空间。',
          ]
          if (computed.restartRequiredLabels.length > 0) {
            details.push(
              `本次变更包含需重启生效项：${computed.restartRequiredLabels.join('、')}。`,
            )
          }
          feedback = {
            tone: 'warning',
            applyMode: result.applyMode,
            degraded: true,
            message: `主配置已保存（v${result.generation}），但 .bak 降级，请核查磁盘`,
            details,
          }
          toast.warning(feedback.message)
        } else if (result.applyMode === 'restart_required') {
          const restartDetail =
            computed.restartRequiredLabels.length > 0
              ? `涉及需重启项：${computed.restartRequiredLabels.join('、')}。其余热配置已立即生效。`
              : '部分后台调度或保留期配置需要重启服务后才能生效。'
          feedback = {
            tone: 'warning',
            applyMode: 'restart_required',
            degraded: false,
            message: `已保存（v${result.generation}），重启服务后生效`,
            details: [restartDetail],
          }
          toast.success(feedback.message)
        } else {
          feedback = {
            tone: 'success',
            applyMode: 'hot',
            degraded: false,
            message: `已保存并立即生效（v${result.generation}）`,
          }
          toast.success(feedback.message)
        }
        setSaveFeedback(feedback)

        if (options.fromLeaveModal) {
          if (editedInFlight) {
            guard.cancelBlock()
            toast.info('保存期间检测到新的编辑内容，已为您保留在当前页面继续核对')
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

        const classified = classifySettingsError(
          err,
          '保存系统设置失败，请检查表单后重试。',
        )

        if (classified.kind === 'outcome_unknown') {
          setConflictState(null)
          setOutcomeUnknownMessage(classified.message)
          setSaveFeedback(null)
          toast.error('保存结果未知，已锁定重复提交，请先刷新核对最新配置')
          return false
        }

        if (classified.kind === 'generation_conflict') {
          setSaveFeedback(null)
          toast.warning('配置版本冲突（409），已保留草稿并正在拉取最新配置差异')
          void fetchLatestForConflict(
            options.targetBaseline,
            options.targetDraft,
            options.targetBaseline.generation,
            classified.message,
            classified.conflictGeneration,
          )
          return false
        }

        if (classified.kind === 'idempotency_conflict') {
          setSaveFeedback({
            tone: 'error',
            message: classified.message,
          })
          toast.error('幂等键冲突，已中止重放，请刷新核对最新配置')
          return false
        }

        setSaveFeedback({
          tone: 'error',
          message: classified.message,
        })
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
    [dataSource, fetchLatestForConflict, guard, jumpToValidationIssue, queryClient],
  )

  const saveSettings = React.useCallback(async (): Promise<boolean> => {
    const curDraft = draftRef.current
    const curBaseline = baselineRef.current
    if (!curDraft || !curBaseline) return false
    if (outcomeUnknownMessage !== null || conflictStateRef.current !== null) {
      return false
    }
    return submitDraftAgainstBaseline({
      targetDraft: curDraft,
      targetBaseline: curBaseline,
      fromLeaveModal: false,
      idempotencyScope: 'settings',
    })
  }, [outcomeUnknownMessage, submitDraftAgainstBaseline])

  const reapplyChangesOnLatest = React.useCallback(async (): Promise<boolean> => {
    const cs = conflictStateRef.current
    const curDraft = draftRef.current
    if (!cs?.latestSnapshot || !curDraft || savingRef.current) return false
    const check = validateSettingsDraft(curDraft)
    if (!check.valid) {
      setShowValidationSummary(true)
      const first = check.issues[0]
      if (first) {
        toast.error(first.message)
        jumpToValidationIssue(first.section, first.fieldId)
      }
      return false
    }
    if (!isValidGeneration(cs.latestSnapshot.generation)) {
      toast.error('最新服务端配置缺少合法版本号，暂无法重新应用改动。')
      return false
    }
    // 合并策略：用户主动改动的字段保留草稿，未改动字段采纳服务端最新值
    const mergedDraft = mergeDraftOntoLatestBaseline(
      curDraft,
      cs.oldBaseline,
      cs.latestSnapshot,
    )
    const mergedDelta = buildSettingsDeltaPatch(mergedDraft, cs.latestSnapshot)
    draftRevisionRef.current += 1
    setBaseline(cs.latestSnapshot)
    setDraft(mergedDraft)
    setConflictState(null)

    if (Object.keys(mergedDelta.patch).length === 0) {
      const msg = `本地改动与服务端最新配置一致，已同步至 v${cs.latestSnapshot.generation}`
      setSaveFeedback({
        tone: 'success',
        applyMode: 'hot',
        degraded: false,
        message: msg,
      })
      toast.info(msg)
      return true
    }

    return submitDraftAgainstBaseline({
      targetDraft: mergedDraft,
      targetBaseline: cs.latestSnapshot,
      fromLeaveModal: false,
      idempotencyScope: 'settings_reapply',
    })
  }, [jumpToValidationIssue, submitDraftAgainstBaseline])

  const refreshAfterOutcomeUnknown = React.useCallback(async () => {
    const latest = await reloadSettings({ preserveDraft: false })
    if (latest) {
      toast.info(`已刷新最新系统配置（v${latest.generation ?? '未知'}），请核对当前状态`)
    }
  }, [reloadSettings])

  // 配置域内 Ctrl/⌘+S 快捷键：尊重 IME 组词与顶层模态框，不穿透浏览器另存为
  React.useEffect(() => {
    if (!isConfigDomainRoute) return
    const handleKeyDown = (event: KeyboardEvent) => {
      if (
        !(event.metaKey || event.ctrlKey) ||
        event.altKey ||
        event.shiftKey ||
        event.isComposing ||
        event.keyCode === 229 ||
        event.key.toLowerCase() !== 's'
      ) {
        return
      }
      if (document.querySelector('[role="dialog"], [role="alertdialog"]')) {
        return
      }
      event.preventDefault()

      if (savingRef.current) return
      if (outcomeUnknownMessage !== null) {
        toast.warning('上次保存结果未知，请先刷新核对最新配置')
        return
      }
      if (conflictStateRef.current !== null) {
        toast.warning('检测到版本冲突，请在上方冲突提示条中选择处理方式')
        return
      }
      if (!hasValidGeneration) {
        toast.warning('当前缺少有效配置版本号，请先刷新核对')
        return
      }
      if (!isDirty) {
        toast.info('当前系统设置暂无未保存更改')
        return
      }
      void saveSettings()
    }
    window.addEventListener('keydown', handleKeyDown)
    return () => window.removeEventListener('keydown', handleKeyDown)
  }, [
    hasValidGeneration,
    isConfigDomainRoute,
    isDirty,
    outcomeUnknownMessage,
    saveSettings,
  ])

  const canSaveFromModal =
    Boolean(draft && baseline && hasValidGeneration) &&
    outcomeUnknownMessage === null &&
    conflictState === null &&
    Boolean(validation?.valid)

  const modalSaveDisabledReason = outcomeUnknownMessage
    ? '上次保存结果未知，请先返回页面点击「刷新核对最新配置」。'
    : conflictState
      ? '存在未处理的 409 版本冲突，请返回页面核对服务端差异后再保存。'
      : !hasValidGeneration
        ? '缺少合法配置版本号，暂不可保存，请返回页面刷新后重试。'
        : validation && !validation.valid
          ? `当前存在 ${validation.issues.length} 项校验错误（如：${validation.issues[0]?.message ?? ''}），请返回修正后再保存。`
          : undefined

  const handleSaveAndLeave = React.useCallback(async () => {
    const curDraft = draftRef.current
    const curBaseline = baselineRef.current
    if (!curDraft || !curBaseline) return
    await submitDraftAgainstBaseline({
      targetDraft: curDraft,
      targetBaseline: curBaseline,
      fromLeaveModal: true,
      idempotencyScope: 'settings_leave',
    })
  }, [submitDraftAgainstBaseline])

  const dirtyBarMessage = outcomeUnknownMessage
    ? '上次保存结果未知，请先刷新核对最新配置'
    : conflictState
      ? '检测到版本冲突，请在上方核对差异后处理'
      : validation && !validation.valid
        ? `存在 ${validation.issues.length} 项校验错误，请修正后再保存`
        : undefined

  // 冲突态下基于当前 draft 与最新服务端快照实时派生差异，避免用户继续编辑时差异表陈旧
  const effectiveConflictState = React.useMemo<SettingsConflictState | null>(() => {
    if (!conflictState) return null
    if (!draft || !conflictState.latestSnapshot) return conflictState
    return {
      ...conflictState,
      diffs: buildSettingsConflictDiffs(
        draft,
        conflictState.oldBaseline,
        conflictState.latestSnapshot,
      ),
    }
  }, [conflictState, draft])

  const contextValue = React.useMemo<SettingsConfigDomainContextValue>(
    () => ({
      baseline,
      draft,
      loading,
      loadError,
      saving,
      hasValidGeneration,
      validation,
      delta,
      dirtyCount,
      isDirty,
      saveFeedback,
      conflictState: effectiveConflictState,
      outcomeUnknownMessage,
      showValidationSummary,
      updateDraft,
      resetDraft,
      reloadSettings,
      saveSettings,
      retryLoadConflictLatest,
      discardDraftAndLoadLatest,
      reapplyChangesOnLatest,
      refreshAfterOutcomeUnknown,
      jumpToValidationIssue,
    }),
    [
      baseline,
      draft,
      loading,
      loadError,
      saving,
      hasValidGeneration,
      validation,
      delta,
      dirtyCount,
      isDirty,
      saveFeedback,
      effectiveConflictState,
      outcomeUnknownMessage,
      showValidationSummary,
      updateDraft,
      resetDraft,
      reloadSettings,
      saveSettings,
      retryLoadConflictLatest,
      discardDraftAndLoadLatest,
      reapplyChangesOnLatest,
      refreshAfterOutcomeUnknown,
      jumpToValidationIssue,
    ],
  )

  return (
    <SettingsConfigDomainContext.Provider value={contextValue}>
      {children}

      {/* 配置域 5 子页共享底部唯一 .dk-dirty-bar */}
      {isConfigDomainRoute && (
        <DirtySaveBar
          dirty={
            isDirty ||
            conflictState !== null ||
            outcomeUnknownMessage !== null
          }
          count={dirtyCount}
          pending={saving}
          disabled={
            !hasValidGeneration ||
            Boolean(loadError) ||
            conflictState !== null ||
            outcomeUnknownMessage !== null ||
            Boolean(validation && !validation.valid)
          }
          resetDisabled={
            outcomeUnknownMessage !== null || conflictState !== null
          }
          tone={
            outcomeUnknownMessage ||
            conflictState ||
            (validation && !validation.valid)
              ? 'danger'
              : 'warning'
          }
          message={dirtyBarMessage}
          resetLabel="放弃更改"
          submitLabel={saving ? '保存中…' : '保存更改'}
          onReset={resetDraft}
          onSubmit={() => void saveSettings()}
        />
      )}

      {/* 跨模块离页三选一确认弹窗 */}
      <SettingsUnsavedDialog
        open={guard.isBlocked}
        title="系统设置存在未保存更改"
        description="您即将离开系统设置配置域。未保存的更改将在离开后丢失，您可以继续编辑、放弃更改或立即保存并离开。"
        saving={saving}
        canSave={canSaveFromModal}
        saveDisabledReason={modalSaveDisabledReason}
        onContinueEditing={guard.cancelBlock}
        onDiscardAndLeave={guard.confirmProceed}
        onSaveAndLeave={handleSaveAndLeave}
      />
    </SettingsConfigDomainContext.Provider>
  )
}

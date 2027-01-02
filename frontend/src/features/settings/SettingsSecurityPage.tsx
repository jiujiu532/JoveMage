import * as React from 'react'
import { useNavigate } from '@tanstack/react-router'
import {
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  KeyRound,
  Loader2,
  RefreshCw,
  ShieldAlert,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError } from '@/api/http'
import { DirtySaveBar } from '@/components/console/DirtySaveBar'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import type {
  SecurityIpPolicySnapshot,
  SecurityIpPolicyUpdateInput,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import {
  onForcedNavigationBypass,
  useUnsavedGuard,
} from '@/hooks/useUnsavedGuard'
import {
  formatIpListToText,
  isValidGeneration,
  normalizeIpTextareaForCompare,
  parseAndValidateIpListText,
  type IpListParseResult,
} from '@/lib/ipPolicyValidation'
import { cn } from '@/lib/utils'
import { classifySettingsError } from './settingsHelpers'
import { SettingsSection } from './SettingsSectionPrimitives'
import { SettingsUnsavedDialog } from './SettingsUnsavedDialog'

interface SecurityPolicyDraft {
  allowText: string
  denyText: string
  trustedProxiesText: string
}

interface SecurityConflictState {
  readonly message: string
  readonly oldPolicy: SecurityIpPolicySnapshot
  readonly previousGlobalGeneration: number
  readonly previousTrustedProxiesGeneration: number
  readonly loadingLatest: boolean
  readonly latestPolicy: SecurityIpPolicySnapshot | null
  readonly latestLoadError: string
}

function mergeSecurityDraftOntoLatest(
  curDraft: SecurityPolicyDraft,
  oldPolicy: SecurityIpPolicySnapshot,
  latestPolicy: SecurityIpPolicySnapshot,
): SecurityPolicyDraft {
  const allowEdited =
    normalizeIpTextareaForCompare(curDraft.allowText) !==
    formatIpListToText(oldPolicy.ipAccess.allow)
  const denyEdited =
    normalizeIpTextareaForCompare(curDraft.denyText) !==
    formatIpListToText(oldPolicy.ipAccess.deny)
  const trustedEdited =
    normalizeIpTextareaForCompare(curDraft.trustedProxiesText) !==
    formatIpListToText(oldPolicy.trustedProxies)
  return {
    allowText: allowEdited
      ? curDraft.allowText
      : formatIpListToText(latestPolicy.ipAccess.allow),
    denyText: denyEdited
      ? curDraft.denyText
      : formatIpListToText(latestPolicy.ipAccess.deny),
    trustedProxiesText: trustedEdited
      ? curDraft.trustedProxiesText
      : formatIpListToText(latestPolicy.trustedProxies),
  }
}

function createSecurityDraft(
  policy: SecurityIpPolicySnapshot,
): SecurityPolicyDraft {
  return {
    allowText: formatIpListToText(policy.ipAccess.allow),
    denyText: formatIpListToText(policy.ipAccess.deny),
    trustedProxiesText: formatIpListToText(policy.trustedProxies),
  }
}

function formatGenerationDisplay(value: number | null | undefined): string {
  return isValidGeneration(value) ? `v${value}` : '未知'
}

function formatPreviewList(items: readonly string[]): string {
  if (items.length === 0) return '（空列表）'
  if (items.length <= 5) return items.join('\n')
  return `${items.slice(0, 5).join('\n')}\n… 另有 ${items.length - 5} 条`
}

interface IpRuleTextareaBlockProps {
  readonly id: string
  readonly label: string
  readonly fieldKey: string
  readonly description: string
  readonly emptyHint: string
  readonly placeholder: string
  readonly rows: number
  readonly value: string
  readonly disabled: boolean
  readonly validation: IpListParseResult
  readonly onChange: (next: string) => void
}

function IpRuleTextareaBlock({
  id,
  label,
  fieldKey,
  description,
  emptyHint,
  placeholder,
  rows,
  value,
  disabled,
  validation,
  onChange,
}: IpRuleTextareaBlockProps) {
  const validCount = validation.valid ? validation.entries.length : 0
  const errorCount = validation.errors.length

  return (
    <div className="space-y-2 py-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <label
            htmlFor={id}
            className="text-[13.5px] font-medium text-[var(--foreground)]"
          >
            {label}
          </label>
          <code className="font-mono-tech text-[11px] text-[var(--subtle-foreground)]">
            {fieldKey}
          </code>
        </div>
        {errorCount > 0 ? (
          <Badge variant="abnormal" className="num-tabular">
            {errorCount} 处行错误
          </Badge>
        ) : (
          <Badge variant="neutral" className="num-tabular">
            {validCount} 条规则
          </Badge>
        )}
      </div>

      <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
        {description}
      </p>

      <textarea
        id={id}
        rows={rows}
        value={value}
        disabled={disabled}
        placeholder={placeholder}
        spellCheck={false}
        aria-invalid={errorCount > 0 ? 'true' : undefined}
        onChange={(e) => onChange(e.target.value)}
        className={cn(
          'w-full rounded-lg border bg-[var(--canvas)] px-3 py-2 font-mono-tech text-[12.5px] leading-relaxed text-[var(--foreground)] placeholder:text-[var(--subtle-foreground)] focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] disabled:cursor-not-allowed disabled:opacity-55',
          errorCount > 0
            ? 'border-[var(--status-abnormal)] focus:border-[var(--status-abnormal)]'
            : 'border-[var(--border-strong)] focus:border-[var(--primary)]',
        )}
      />

      {errorCount > 0 ? (
        <div
          role="alert"
          className="space-y-1 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/50 px-3 py-2 text-[12px]"
        >
          <p className="font-semibold text-[var(--foreground)]">
            共检测到 {errorCount} 行非法规则（请修正后再保存）：
          </p>
          <ul className="space-y-0.5 pl-4 text-[var(--status-abnormal)]">
            {validation.errors.map((err) => (
              <li key={`${err.field}-${err.line}`} className="list-disc">
                {err.message}
              </li>
            ))}
          </ul>
        </div>
      ) : (
        <p className="text-[11.5px] text-[var(--subtle-foreground)]">
          {validCount === 0
            ? emptyHint
            : `已通过前端 IPv4/IPv6/CIDR 格式校验（共 ${validCount} 条）；保存后将按服务端归一化结果回显。`}
        </p>
      )}
    </div>
  )
}

/**
 * C06 子页 7：访问控制（`/settings/security`）。
 * - 独立读写 `GET / POST /api/security/ip-policy`，绝不借道 `/api/settings`；
 * - 严格校验非负整数 `global_generation` 与 `trusted_proxies_generation`，缺失或加载失败严禁编辑与保存；
 * - 实时逐行 IPv4/IPv6/CIDR 预校验，精确报告 1-based 行号与错误总数；
 * - 独立底部 `.dk-dirty-bar`、`Ctrl/⌘+S`、`useUnsavedGuard`（三选一弹窗）、409 冲突三列摘要保稿重提与 `outcomeUnknown` 持久告警。
 */
export function SettingsSecurityPage() {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const navigate = useNavigate()

  const [loadState, setLoadState] = React.useState<'loading' | 'ready' | 'error'>(
    'loading',
  )
  const [refreshing, setRefreshing] = React.useState(false)
  const [loadError, setLoadError] = React.useState('')
  const [refreshError, setRefreshError] = React.useState('')
  const [confirmRefreshOpen, setConfirmRefreshOpen] = React.useState(false)
  const [serverPolicy, setServerPolicy] =
    React.useState<SecurityIpPolicySnapshot | null>(null)
  const [draft, setDraft] = React.useState<SecurityPolicyDraft>({
    allowText: '',
    denyText: '',
    trustedProxiesText: '',
  })
  const [saving, setSaving] = React.useState(false)
  const [saveError, setSaveError] = React.useState('')
  const [saveSuccess, setSaveSuccess] = React.useState('')
  const [conflictState, setConflictState] =
    React.useState<SecurityConflictState | null>(null)
  const [outcomeUnknownMessage, setOutcomeUnknownMessage] = React.useState<
    string | null
  >(null)

  const mountedRef = React.useRef(true)
  const sessionEpochRef = React.useRef(session.sessionEpoch)
  const draftRevisionRef = React.useRef(0)
  const readAbortRef = React.useRef<AbortController | null>(null)
  const saveAbortRef = React.useRef<AbortController | null>(null)
  const savingRef = React.useRef(false)
  const serverPolicyRef = React.useRef<SecurityIpPolicySnapshot | null>(null)
  const draftRef = React.useRef<SecurityPolicyDraft>(draft)
  const conflictStateRef = React.useRef<SecurityConflictState | null>(null)

  React.useLayoutEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
    serverPolicyRef.current = serverPolicy
    draftRef.current = draft
    conflictStateRef.current = conflictState
  })

  const loadPolicy = React.useCallback(
    async (options?: {
      resetDraft?: boolean
    }): Promise<SecurityIpPolicySnapshot | null> => {
      if (
        !auth.getSession().authenticated ||
        typeof dataSource.getSecurityIpPolicy !== 'function'
      ) {
        return null
      }
      const startEpoch = sessionEpochRef.current
      readAbortRef.current?.abort()
      const controller = new AbortController()
      readAbortRef.current = controller
      const hasExistingPolicy = serverPolicyRef.current !== null
      if (hasExistingPolicy) {
        setRefreshing(true)
      } else {
        setLoadState('loading')
      }
      setLoadError('')
      setRefreshError('')
      setSaveError('')
      setConflictState(null)

      try {
        const policy = await dataSource.getSecurityIpPolicy(controller.signal)
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current
        ) {
          return null
        }
        setServerPolicy(policy)
        setRefreshError('')
        if (options?.resetDraft !== false) {
          draftRevisionRef.current += 1
          setDraft(createSecurityDraft(policy))
          setOutcomeUnknownMessage(null)
        }
        setLoadState('ready')
        return policy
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
          '加载访问控制策略失败，请稍后重试。',
        )
        if (hasExistingPolicy && serverPolicyRef.current) {
          // 同范围二次刷新失败：保留既有策略与草稿，锁定保存并提示重读
          setRefreshError(classified.message)
          toast.error(classified.message)
        } else {
          // 首载失败严禁展示可保存空表单以防误清空线上规则
          setServerPolicy(null)
          setLoadState('error')
          setLoadError(classified.message)
        }
        return null
      } finally {
        if (readAbortRef.current === controller) {
          readAbortRef.current = null
          if (mountedRef.current) {
            setRefreshing(false)
          }
        }
      }
    },
    [auth, dataSource],
  )

  React.useEffect(() => {
    if (!session.authenticated) return
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      void loadPolicy({ resetDraft: true })
    })
    return () => {
      cancelled = true
    }
  }, [session.authenticated, session.sessionEpoch, loadPolicy])

  // 会话切换、强制旁路与卸载清理
  React.useEffect(() => {
    mountedRef.current = true
    const abortAll = () => {
      readAbortRef.current?.abort()
      readAbortRef.current = null
      saveAbortRef.current?.abort()
      saveAbortRef.current = null
    }
    const clearAll = () => {
      abortAll()
      savingRef.current = false
      if (mountedRef.current) {
        setServerPolicy(null)
        setDraft({ allowText: '', denyText: '', trustedProxiesText: '' })
        setLoadError('')
        setRefreshError('')
        setRefreshing(false)
        setConfirmRefreshOpen(false)
        setSaveError('')
        setSaveSuccess('')
        setConflictState(null)
        setOutcomeUnknownMessage(null)
        setSaving(false)
      }
    }

    const unsubBypass = onForcedNavigationBypass(() => {
      abortAll()
      savingRef.current = false
      if (mountedRef.current) {
        setSaving(false)
        setConflictState(null)
        setOutcomeUnknownMessage(null)
        if (serverPolicyRef.current) {
          setDraft(createSecurityDraft(serverPolicyRef.current))
        }
      }
    })

    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        clearAll()
      }
    })

    return () => {
      mountedRef.current = false
      unsubBypass()
      unsubAuth()
      abortAll()
    }
  }, [auth])

  const allowValidation = React.useMemo(
    () =>
      parseAndValidateIpListText(
        draft.allowText,
        '全局允许名单（ip_access.allow）',
      ),
    [draft.allowText],
  )
  const denyValidation = React.useMemo(
    () =>
      parseAndValidateIpListText(
        draft.denyText,
        '全局拒绝名单（ip_access.deny）',
      ),
    [draft.denyText],
  )
  const trustedProxiesValidation = React.useMemo(
    () =>
      parseAndValidateIpListText(
        draft.trustedProxiesText,
        '可信反向代理（trusted_proxies）',
      ),
    [draft.trustedProxiesText],
  )

  const totalValidationErrors =
    allowValidation.errors.length +
    denyValidation.errors.length +
    trustedProxiesValidation.errors.length
  const hasValidationErrors = totalValidationErrors > 0

  const hasValidGenerations = Boolean(
    serverPolicy &&
      isValidGeneration(serverPolicy.globalGeneration) &&
      isValidGeneration(serverPolicy.trustedProxiesGeneration),
  )

  const dirtyCount = React.useMemo(() => {
    if (loadState !== 'ready' || !serverPolicy) return 0
    let count = 0
    if (
      normalizeIpTextareaForCompare(draft.allowText) !==
      formatIpListToText(serverPolicy.ipAccess.allow)
    ) {
      count += 1
    }
    if (
      normalizeIpTextareaForCompare(draft.denyText) !==
      formatIpListToText(serverPolicy.ipAccess.deny)
    ) {
      count += 1
    }
    if (
      normalizeIpTextareaForCompare(draft.trustedProxiesText) !==
      formatIpListToText(serverPolicy.trustedProxies)
    ) {
      count += 1
    }
    return count
  }, [draft, loadState, serverPolicy])

  const isDirty = dirtyCount > 0

  const guard = useUnsavedGuard({
    active:
      isDirty ||
      saving ||
      conflictState !== null ||
      outcomeUnknownMessage !== null,
    bypass: !session.authenticated,
    shouldBypass: () => !auth.getSession().authenticated,
    onPageHide: () => {
      readAbortRef.current?.abort()
      readAbortRef.current = null
      saveAbortRef.current?.abort()
      saveAbortRef.current = null
      savingRef.current = false
      if (mountedRef.current) {
        setSaving(false)
        setRefreshing(false)
      }
    },
    onBFCacheRestore: () => {
      if (
        mountedRef.current &&
        auth.getSession().authenticated &&
        !isDirty &&
        !savingRef.current &&
        conflictStateRef.current === null &&
        outcomeUnknownMessage === null
      ) {
        void loadPolicy({ resetDraft: true })
      }
    },
    onDiscard: () => {
      if (serverPolicyRef.current) {
        draftRevisionRef.current += 1
        setDraft(createSecurityDraft(serverPolicyRef.current))
      }
      setConflictState(null)
      setOutcomeUnknownMessage(null)
      setSaveError('')
    },
    dialog: {
      title: '访问控制策略存在未保存更改',
      description:
        '全局 IP/CIDR 名单或可信反向代理草稿尚未保存，离开后将丢失这些改动。',
    },
  })

  const fetchLatestForConflict = React.useCallback(
    async (
      message: string,
      oldPolicy: SecurityIpPolicySnapshot,
      prevGlobalGen: number,
      prevTrustedGen: number,
    ) => {
      const startEpoch = sessionEpochRef.current
      setConflictState({
        message,
        oldPolicy,
        previousGlobalGeneration: prevGlobalGen,
        previousTrustedProxiesGeneration: prevTrustedGen,
        loadingLatest: true,
        latestPolicy: null,
        latestLoadError: '',
      })

      if (typeof dataSource.getSecurityIpPolicy !== 'function') {
        setConflictState((prev) =>
          prev
            ? {
                ...prev,
                loadingLatest: false,
                latestLoadError: '当前数据源不支持拉取最新策略。',
              }
            : null,
        )
        return
      }

      readAbortRef.current?.abort()
      const controller = new AbortController()
      readAbortRef.current = controller
      try {
        const latest = await dataSource.getSecurityIpPolicy(controller.signal)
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
                latestPolicy: latest,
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
        const classified = classifySettingsError(
          err,
          '拉取最新服务端访问控制策略失败，请稍后重试。',
        )
        setConflictState((prev) =>
          prev
            ? {
                ...prev,
                loadingLatest: false,
                latestPolicy: null,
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

  const submitPolicy = React.useCallback(
    async (options: {
      basePolicy: SecurityIpPolicySnapshot
      targetDraft: SecurityPolicyDraft
      expectedGlobalGeneration: number
      expectedTrustedProxiesGeneration: number
      fromLeaveModal: boolean
    }): Promise<boolean> => {
      if (
        savingRef.current ||
        typeof dataSource.updateSecurityIpPolicy !== 'function'
      ) {
        return false
      }

      const curDraft = options.targetDraft
      const allowRes = parseAndValidateIpListText(
        curDraft.allowText,
        '全局允许名单（ip_access.allow）',
      )
      const denyRes = parseAndValidateIpListText(
        curDraft.denyText,
        '全局拒绝名单（ip_access.deny）',
      )
      const trustedRes = parseAndValidateIpListText(
        curDraft.trustedProxiesText,
        '可信反向代理（trusted_proxies）',
      )
      if (!allowRes.valid || !denyRes.valid || !trustedRes.valid) {
        const firstErr =
          allowRes.errors[0] ?? denyRes.errors[0] ?? trustedRes.errors[0]
        const msg =
          firstErr?.message ?? '输入包含非法 IP/CIDR 规则，请核对行号后修正。'
        setSaveError(msg)
        toast.error(msg)
        if (options.fromLeaveModal) {
          guard.cancelBlock()
        }
        return false
      }

      const ipAccessChanged =
        normalizeIpTextareaForCompare(curDraft.allowText) !==
          formatIpListToText(options.basePolicy.ipAccess.allow) ||
        normalizeIpTextareaForCompare(curDraft.denyText) !==
          formatIpListToText(options.basePolicy.ipAccess.deny)
      const trustedProxiesChanged =
        normalizeIpTextareaForCompare(curDraft.trustedProxiesText) !==
        formatIpListToText(options.basePolicy.trustedProxies)

      if (!ipAccessChanged && !trustedProxiesChanged) {
        if (options.fromLeaveModal) {
          guard.proceedAfterSave?.()
        }
        return true
      }

      if (
        (ipAccessChanged &&
          !isValidGeneration(options.expectedGlobalGeneration)) ||
        (trustedProxiesChanged &&
          !isValidGeneration(options.expectedTrustedProxiesGeneration))
      ) {
        const msg = '缺少合法策略版本号（须为非负整数），已禁止保存。'
        setSaveError(msg)
        toast.error(msg)
        if (options.fromLeaveModal) {
          guard.cancelBlock()
        }
        return false
      }

      const payload: SecurityIpPolicyUpdateInput = {}
      if (ipAccessChanged) {
        payload.ipAccess = {
          allow: allowRes.entries,
          deny: denyRes.entries,
        }
        payload.expectedGlobalGeneration = options.expectedGlobalGeneration
      }
      if (trustedProxiesChanged) {
        payload.trustedProxies = trustedRes.entries
        payload.expectedTrustedProxiesGeneration =
          options.expectedTrustedProxiesGeneration
      }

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
        const res = await dataSource.updateSecurityIpPolicy(
          payload,
          controller.signal,
        )

        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current
        ) {
          return false
        }

        const nextSnapshot: SecurityIpPolicySnapshot = {
          ipAccess: res.ipAccess,
          trustedProxies: res.trustedProxies,
          globalGeneration: res.globalGeneration,
          trustedProxiesGeneration: res.trustedProxiesGeneration,
        }
        setServerPolicy(nextSnapshot)
        setConflictState(null)
        setOutcomeUnknownMessage(null)
        setRefreshError('')

        const editedInFlight = draftRevisionRef.current !== savedRevision
        if (!editedInFlight) {
          draftRevisionRef.current += 1
          setDraft(createSecurityDraft(nextSnapshot))
        }

        const note = `访问控制策略已保存并立即生效（全局名单 v${res.globalGeneration} · 可信反代 v${res.trustedProxiesGeneration}）。`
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

        const classified = classifySettingsError(
          err,
          '保存访问控制策略失败，请检查输入后重试。',
        )

        if (classified.kind === 'outcome_unknown') {
          setConflictState(null)
          setOutcomeUnknownMessage(classified.message)
          setSaveError('')
          toast.error('保存结果未知，已锁定重复提交，请先刷新核对最新策略')
          return false
        }

        if (classified.kind === 'generation_conflict') {
          setSaveError('')
          toast.warning('检测到访问控制版本冲突（409），已保留草稿并拉取最新策略')
          void fetchLatestForConflict(
            classified.message,
            options.basePolicy,
            options.expectedGlobalGeneration,
            options.expectedTrustedProxiesGeneration,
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
    [dataSource, fetchLatestForConflict, guard],
  )

  const handleSave = React.useCallback(async () => {
    const policy = serverPolicyRef.current
    if (
      !policy ||
      refreshError !== '' ||
      !isValidGeneration(policy.globalGeneration) ||
      !isValidGeneration(policy.trustedProxiesGeneration) ||
      conflictStateRef.current !== null ||
      outcomeUnknownMessage !== null
    ) {
      return
    }
    await submitPolicy({
      basePolicy: policy,
      targetDraft: draftRef.current,
      expectedGlobalGeneration: policy.globalGeneration,
      expectedTrustedProxiesGeneration: policy.trustedProxiesGeneration,
      fromLeaveModal: false,
    })
  }, [outcomeUnknownMessage, refreshError, submitPolicy])

  const handleSaveAndLeave = React.useCallback(async () => {
    const policy = serverPolicyRef.current
    if (
      !policy ||
      refreshError !== '' ||
      !isValidGeneration(policy.globalGeneration) ||
      !isValidGeneration(policy.trustedProxiesGeneration)
    ) {
      guard.cancelBlock()
      return
    }
    await submitPolicy({
      basePolicy: policy,
      targetDraft: draftRef.current,
      expectedGlobalGeneration: policy.globalGeneration,
      expectedTrustedProxiesGeneration: policy.trustedProxiesGeneration,
      fromLeaveModal: true,
    })
  }, [guard, refreshError, submitPolicy])

  const handleResetDraft = () => {
    if (!serverPolicy || saving || conflictState !== null) return
    draftRevisionRef.current += 1
    setDraft(createSecurityDraft(serverPolicy))
    setSaveError('')
    setSaveSuccess('')
    setConflictState(null)
  }

  const applyLatestAndDiscardDraft = () => {
    const latest = conflictState?.latestPolicy
    if (!latest || saving) return
    draftRevisionRef.current += 1
    setServerPolicy(latest)
    setDraft(createSecurityDraft(latest))
    setConflictState(null)
    setSaveError('')
    toast.info(
      `已放弃草稿并加载服务端最新策略（全局 ${formatGenerationDisplay(latest.globalGeneration)} · 可信反代 ${formatGenerationDisplay(latest.trustedProxiesGeneration)}）`,
    )
  }

  const resubmitWithLatestGenerations = async () => {
    const cs = conflictStateRef.current
    const latest = cs?.latestPolicy
    if (
      !cs ||
      !latest ||
      saving ||
      !isValidGeneration(latest.globalGeneration) ||
      !isValidGeneration(latest.trustedProxiesGeneration)
    ) {
      return
    }
    const curDraft = draftRef.current
    const allowRes = parseAndValidateIpListText(
      curDraft.allowText,
      '全局允许名单（ip_access.allow）',
    )
    const denyRes = parseAndValidateIpListText(
      curDraft.denyText,
      '全局拒绝名单（ip_access.deny）',
    )
    const trustedRes = parseAndValidateIpListText(
      curDraft.trustedProxiesText,
      '可信反向代理（trusted_proxies）',
    )
    if (!allowRes.valid || !denyRes.valid || !trustedRes.valid) {
      const firstErr =
        allowRes.errors[0] ?? denyRes.errors[0] ?? trustedRes.errors[0]
      toast.error(firstErr?.message ?? '请先修正 IP/CIDR 格式错误后再重新应用')
      return
    }

    // 仅保留用户主动修改过的列表，未触碰列表继承服务端最新策略，杜绝旧快照盲覆盖他人改动（C1）
    const mergedDraft = mergeSecurityDraftOntoLatest(
      curDraft,
      cs.oldPolicy,
      latest,
    )
    draftRevisionRef.current += 1
    setServerPolicy(latest)
    setDraft(mergedDraft)
    setConflictState(null)

    const stillChanged =
      normalizeIpTextareaForCompare(mergedDraft.allowText) !==
        formatIpListToText(latest.ipAccess.allow) ||
      normalizeIpTextareaForCompare(mergedDraft.denyText) !==
        formatIpListToText(latest.ipAccess.deny) ||
      normalizeIpTextareaForCompare(mergedDraft.trustedProxiesText) !==
        formatIpListToText(latest.trustedProxies)

    if (!stillChanged) {
      const msg = `本地改动与服务端最新策略一致，已同步至最新策略（全局名单 v${latest.globalGeneration} · 可信反代 v${latest.trustedProxiesGeneration}）。`
      setSaveSuccess(msg)
      toast.info(msg)
      return
    }

    await submitPolicy({
      basePolicy: latest,
      targetDraft: mergedDraft,
      expectedGlobalGeneration: latest.globalGeneration,
      expectedTrustedProxiesGeneration: latest.trustedProxiesGeneration,
      fromLeaveModal: false,
    })
  }

  // Ctrl/⌘+S 快捷键（尊重 IME 组词与顶层模态框）
  React.useEffect(() => {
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
        toast.warning('上次保存结果未知，请先刷新核对最新策略')
        return
      }
      if (conflictStateRef.current !== null) {
        toast.warning('检测到版本冲突，请在上方冲突提示条中选择处理方式')
        return
      }
      if (loadState !== 'ready' || !hasValidGenerations) {
        toast.warning('当前缺少有效策略版本号，暂不可保存')
        return
      }
      if (!isDirty) {
        toast.info('访问控制策略暂无未保存改动')
        return
      }
      if (hasValidationErrors) {
        toast.error(`存在 ${totalValidationErrors} 行 IP/CIDR 格式错误，请修正后再保存`)
        return
      }
      void handleSave()
    }
    window.addEventListener('keydown', handleKeyDown)
    return () => window.removeEventListener('keydown', handleKeyDown)
  }, [
    handleSave,
    hasValidGenerations,
    hasValidationErrors,
    isDirty,
    loadState,
    outcomeUnknownMessage,
    totalValidationErrors,
  ])

  const showSkeleton = useDelayedLoading(loadState === 'loading' && !serverPolicy)
  const inputsDisabled =
    saving || !hasValidGenerations || outcomeUnknownMessage !== null

  const canResubmitConflict = Boolean(
    conflictState?.latestPolicy &&
      !conflictState.loadingLatest &&
      isValidGeneration(conflictState.latestPolicy.globalGeneration) &&
      isValidGeneration(conflictState.latestPolicy.trustedProxiesGeneration) &&
      !hasValidationErrors &&
      !saving,
  )

  const canSaveFromModal =
    loadState === 'ready' &&
    refreshError === '' &&
    hasValidGenerations &&
    !hasValidationErrors &&
    conflictState === null &&
    outcomeUnknownMessage === null

  const modalSaveDisabledReason = outcomeUnknownMessage
    ? '上次保存结果未知，请返回点击「刷新核对最新策略」。'
    : refreshError
      ? '最近一次刷新策略失败，请返回页面重新刷新核对后再保存。'
      : conflictState
        ? '存在未处理的 409 版本冲突，请返回核对最新策略摘要后再提交。'
        : !hasValidGenerations
          ? '缺少合法策略版本号，暂不可保存。'
          : hasValidationErrors
            ? `当前存在 ${totalValidationErrors} 行 IP/CIDR 校验错误，请返回修正后再保存。`
            : undefined

  const handleRequestRefresh = () => {
    if (isDirty || conflictState !== null) {
      setConfirmRefreshOpen(true)
      return
    }
    void loadPolicy({ resetDraft: true })
  }

  return (
    <div className="w-full max-w-[840px] space-y-5 pb-20">
      {/* 1. 访问控制生效规则与安全边界说明 */}
      <section
        aria-label="访问控制生效规则与边界"
        className="space-y-2.5 rounded-xl border border-[var(--border)] bg-[var(--card)] px-5 py-4 shadow-[var(--shadow-sm)]"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="space-y-0.5">
            <h2 className="text-[14px] font-semibold text-[var(--foreground)]">
              访问控制生效规则与安全边界
            </h2>
            <p className="text-[12px] text-[var(--muted-foreground)]">
              独立经 SQL 接口 <code className="font-mono-tech">/api/security/ip-policy</code> 原子提交，不与普通系统设置混写。
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              variant="outline"
              size="xs"
              disabled={loadState === 'loading' || refreshing || saving}
              onClick={handleRequestRefresh}
            >
              <RefreshCw
                className={cn(
                  'size-3.5',
                  (loadState === 'loading' || refreshing) && 'animate-spin',
                )}
                aria-hidden="true"
              />
              <span>刷新策略</span>
            </Button>
            <Button
              type="button"
              variant="outline"
              size="xs"
              onClick={() => void navigate({ to: '/keys', search: {} })}
            >
              <KeyRound className="size-3.5" aria-hidden="true" />
              <span>配置单密钥 IP 名单</span>
              <ArrowRight className="size-3" aria-hidden="true" />
            </Button>
          </div>
        </div>

        <ul className="list-disc space-y-1 pl-4 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
          <li>
            <strong className="text-[var(--foreground)]">黑名单优先：</strong>
            全局拒绝名单或单密钥拒绝名单中任一层命中来源 IP 即直接拒绝。
          </li>
          <li>
            <strong className="text-[var(--foreground)]">双层白名单分别约束：</strong>
            全局允许名单与单密钥允许名单各自非空时，来源 IP 必须同时通过两层校验；留空表示该层不额外限制来源。
          </li>
          <li>
            <strong className="text-[var(--foreground)]">可信反向代理链语义：</strong>
            仅填写受控反代或负载均衡出口 IP/CIDR；对端命中本列表时从右向左解析{' '}
            <code className="font-mono-tech text-[var(--foreground)]">X-Forwarded-For</code>（缺失时回退单值{' '}
            <code className="font-mono-tech text-[var(--foreground)]">X-Real-IP</code>），不采信 RFC 7239{' '}
            <code className="font-mono-tech text-[var(--foreground)]">Forwarded</code>；列表为空时不采信任何转发头，仅使用直连对端地址。保存后立即热更新生效。
          </li>
          <li>
            <strong className="text-[var(--foreground)]">作用域边界：</strong>
            仅作用于 <code className="font-mono-tech text-[var(--foreground)]">/v1/*</code> 与受保护媒体访问，不替代 API Key 鉴权，也不影响管理员后台登录。
          </li>
        </ul>
      </section>

      {/* 2. 加载骨架 / 加载失败（绝不展示可保存的空表单） */}
      {showSkeleton ? (
        <div
          aria-label="正在加载访问控制策略"
          className="space-y-4"
        >
          <div className="console-skeleton h-14 rounded-xl" />
          <div className="console-skeleton h-56 rounded-xl" />
          <div className="console-skeleton h-48 rounded-xl" />
        </div>
      ) : loadState === 'error' ? (
        <div
          role="alert"
          data-slot="security-load-error"
          className="flex flex-col items-center justify-center gap-3 rounded-xl border border-[var(--border)] bg-[var(--card)] px-6 py-12 text-center"
        >
          <AlertTriangle
            className="size-8 text-[var(--status-abnormal)]"
            aria-hidden="true"
          />
          <div className="space-y-1">
            <p className="text-[14.5px] font-semibold text-[var(--foreground)]">
              访问控制策略加载失败
            </p>
            <p className="text-[12.5px] text-[var(--muted-foreground)]">
              {loadError || '无法读取当前访问控制策略，为避免误清空线上规则已禁用编辑与保存。'}
            </p>
          </div>
          <Button
            type="button"
            variant="primary"
            size="sm"
            onClick={() => void loadPolicy({ resetDraft: true })}
          >
            <RefreshCw className="size-3.5" aria-hidden="true" />
            <span>重新加载</span>
          </Button>
        </div>
      ) : loadState === 'ready' && serverPolicy ? (
        <div className="space-y-4">
          {/* 版本元数据条 */}
          <div className="flex flex-wrap items-center gap-2 text-[12px]">
            <Badge variant="neutral" className="num-tabular">
              全局名单版本：{formatGenerationDisplay(serverPolicy.globalGeneration)}
            </Badge>
            <Badge variant="neutral" className="num-tabular">
              可信反代版本：
              {formatGenerationDisplay(serverPolicy.trustedProxiesGeneration)}
            </Badge>
            {hasValidationErrors && (
              <Badge variant="abnormal" className="num-tabular">
                共 {totalValidationErrors} 处行校验错误
              </Badge>
            )}
          </div>

          {/* 同范围二次刷新失败的非破坏性横幅（保留既有策略并暂锁保存） */}
          {refreshError && (
            <div
              role="alert"
              data-slot="security-refresh-error-banner"
              className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-4 py-3 text-[12.5px]"
            >
              <div className="flex min-w-0 flex-1 items-start gap-2.5">
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                  aria-hidden="true"
                />
                <div className="min-w-0 space-y-0.5">
                  <p className="font-semibold text-[var(--foreground)]">
                    刷新访问控制策略失败，已保留当前展示数据并暂锁保存
                  </p>
                  <p className="break-words text-[var(--muted-foreground)]">
                    {refreshError}
                  </p>
                </div>
              </div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={refreshing}
                onClick={() => void loadPolicy({ resetDraft: false })}
              >
                <RefreshCw
                  className={cn('size-3.5', refreshing && 'animate-spin')}
                  aria-hidden="true"
                />
                <span>重试刷新</span>
              </Button>
            </div>
          )}

          {/* 缺少合法非负整数版本号：禁编辑与禁保存 */}
          {!hasValidGenerations && (
            <div
              role="alert"
              data-slot="security-invalid-generation-banner"
              className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-4 py-3 text-[12.5px]"
            >
              <div className="flex min-w-0 items-start gap-2.5">
                <ShieldAlert
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                  aria-hidden="true"
                />
                <div className="space-y-0.5">
                  <p className="font-semibold text-[var(--foreground)]">
                    缺少合法策略版本号，已禁用编辑与保存
                  </p>
                  <p className="text-[var(--muted-foreground)]">
                    服务端未返回有效的非负整数 global_generation 或 trusted_proxies_generation（绝不自动补 0），请先刷新策略后再编辑。
                  </p>
                </div>
              </div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => void loadPolicy({ resetDraft: true })}
              >
                <RefreshCw className="size-3.5" aria-hidden="true" />
                <span>重新刷新</span>
              </Button>
            </div>
          )}

          {/* outcomeUnknown 持久化核对横幅 */}
          {outcomeUnknownMessage && (
            <div
              role="alert"
              data-slot="security-outcome-unknown-banner"
              className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/60 px-4 py-3 text-[12.5px]"
            >
              <div className="flex min-w-0 flex-1 items-start gap-2.5">
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                  aria-hidden="true"
                />
                <div className="min-w-0 space-y-0.5">
                  <p className="font-semibold text-[var(--foreground)]">
                    保存结果待确认，未自动重发
                  </p>
                  <p className="break-words text-[var(--muted-foreground)]">
                    {outcomeUnknownMessage}
                  </p>
                </div>
              </div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => void loadPolicy({ resetDraft: true })}
              >
                <RefreshCw className="size-3.5" aria-hidden="true" />
                <span>刷新核对最新策略</span>
              </Button>
            </div>
          )}

          {/* 409 generation_conflict 保稿 + 三列服务端摘要（绝不静默覆盖） */}
          {conflictState && (
            <div
              role="alert"
              data-slot="security-conflict-banner"
              className="space-y-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-4 py-3.5 text-[12.5px]"
            >
              <div className="flex items-start gap-2.5">
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                  aria-hidden="true"
                />
                <div className="min-w-0 flex-1 space-y-1">
                  <p className="font-semibold text-[var(--foreground)]">
                    检测到并发版本冲突（409 generation_conflict），已保留您的当前草稿
                  </p>
                  <p className="text-[var(--muted-foreground)]">
                    {conflictState.message}
                  </p>
                </div>
              </div>

              {conflictState.loadingLatest ? (
                <div className="flex items-center gap-2 pl-6 text-[12px] text-[var(--muted-foreground)]">
                  <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                  <span>正在拉取最新服务端策略摘要…</span>
                </div>
              ) : conflictState.latestLoadError ? (
                <div className="flex flex-wrap items-center gap-2 pl-6">
                  <span className="text-[12px] text-[var(--status-abnormal)]">
                    拉取最新服务端策略失败：{conflictState.latestLoadError}
                  </span>
                  <Button
                    type="button"
                    variant="outline"
                    size="xs"
                    onClick={() =>
                      void fetchLatestForConflict(
                        conflictState.message,
                        conflictState.oldPolicy,
                        conflictState.previousGlobalGeneration,
                        conflictState.previousTrustedProxiesGeneration,
                      )
                    }
                  >
                    重新拉取最新策略
                  </Button>
                </div>
              ) : conflictState.latestPolicy ? (
                <div className="space-y-3 pl-6">
                  <p className="text-[12px] font-medium text-[var(--foreground)] num-tabular">
                    版本变化：全局名单{' '}
                    {formatGenerationDisplay(
                      conflictState.previousGlobalGeneration,
                    )}{' '}
                    →{' '}
                    {formatGenerationDisplay(
                      conflictState.latestPolicy.globalGeneration,
                    )}
                    {conflictState.latestPolicy.globalGeneration !==
                    conflictState.previousGlobalGeneration
                      ? '（已变更）'
                      : '（未变）'}
                    {' · '}可信反代{' '}
                    {formatGenerationDisplay(
                      conflictState.previousTrustedProxiesGeneration,
                    )}{' '}
                    →{' '}
                    {formatGenerationDisplay(
                      conflictState.latestPolicy.trustedProxiesGeneration,
                    )}
                    {conflictState.latestPolicy.trustedProxiesGeneration !==
                    conflictState.previousTrustedProxiesGeneration
                      ? '（已变更）'
                      : '（未变）'}
                  </p>
                  <p className="text-[11.5px] text-[var(--muted-foreground)]">
                    「基于最新版本号再次提交」将仅重新应用您主动编辑过的列表，未触碰的列表自动继承下方服务端最新值。
                  </p>
                  <div className="grid grid-cols-1 gap-2.5 md:grid-cols-3">
                    <div className="rounded-lg border border-[var(--border)] bg-[var(--card)] p-3">
                      <p className="text-[11.5px] font-medium text-[var(--muted-foreground)] num-tabular">
                        全局允许名单（
                        {conflictState.latestPolicy.ipAccess.allow.length} 条）
                      </p>
                      <pre className="mt-1.5 whitespace-pre-wrap break-all font-mono-tech text-[11.5px] text-[var(--foreground)]">
                        {formatPreviewList(
                          conflictState.latestPolicy.ipAccess.allow,
                        )}
                      </pre>
                    </div>
                    <div className="rounded-lg border border-[var(--border)] bg-[var(--card)] p-3">
                      <p className="text-[11.5px] font-medium text-[var(--muted-foreground)] num-tabular">
                        全局拒绝名单（
                        {conflictState.latestPolicy.ipAccess.deny.length} 条）
                      </p>
                      <pre className="mt-1.5 whitespace-pre-wrap break-all font-mono-tech text-[11.5px] text-[var(--foreground)]">
                        {formatPreviewList(
                          conflictState.latestPolicy.ipAccess.deny,
                        )}
                      </pre>
                    </div>
                    <div className="rounded-lg border border-[var(--border)] bg-[var(--card)] p-3">
                      <p className="text-[11.5px] font-medium text-[var(--muted-foreground)] num-tabular">
                        可信反向代理（
                        {conflictState.latestPolicy.trustedProxies.length} 条）
                      </p>
                      <pre className="mt-1.5 whitespace-pre-wrap break-all font-mono-tech text-[11.5px] text-[var(--foreground)]">
                        {formatPreviewList(
                          conflictState.latestPolicy.trustedProxies,
                        )}
                      </pre>
                    </div>
                  </div>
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
                    !conflictState.latestPolicy
                  }
                  onClick={applyLatestAndDiscardDraft}
                >
                  放弃草稿并加载最新配置
                </Button>
                <Button
                  type="button"
                  variant="primary"
                  size="sm"
                  disabled={!canResubmitConflict}
                  onClick={() => void resubmitWithLatestGenerations()}
                >
                  {saving ? '提交中…' : '基于最新版本号再次提交'}
                </Button>
              </div>
            </div>
          )}

          {/* 明确错误 / 成功提示 */}
          {saveError && (
            <div
              role="alert"
              className="flex items-start gap-2.5 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/55 px-4 py-3 text-[12.5px] text-[var(--foreground)]"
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
              data-slot="security-save-feedback"
              className="flex items-center gap-2 rounded-xl border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/55 px-4 py-3 text-[12.5px] text-[var(--foreground)]"
            >
              <CheckCircle2
                className="size-4 shrink-0 text-[var(--status-normal)]"
                aria-hidden="true"
              />
              <span>{saveSuccess}</span>
            </div>
          )}

          {/* 3. 全局业务 IP / CIDR 黑白名单 */}
          <SettingsSection
            title="全局业务 IP / CIDR 黑白名单"
            description="每行一条 IPv4、IPv6 或 CIDR；整框留空代表清空对应名单，禁止空行、首尾空白与 %zone 区域标识。"
          >
            <IpRuleTextareaBlock
              id="security-ip-allow"
              label="全局允许名单"
              fieldKey="ip_access.allow"
              description="非空时仅允许命中本名单的来源 IP 访问业务接口；若同时配置单密钥允许名单，需两层同时通过。"
              emptyHint="当前为空列表：全局层不限制来源 IP（仍受拒绝名单与单密钥规则约束）。"
              placeholder={'每行一条 IPv4 / IPv6 / CIDR，例如：\n192.168.1.0/24\n2001:db8::/32'}
              rows={5}
              value={draft.allowText}
              disabled={inputsDisabled}
              validation={allowValidation}
              onChange={(next) => {
                draftRevisionRef.current += 1
                setSaveSuccess('')
                setSaveError('')
                setDraft((prev) => ({ ...prev, allowText: next }))
              }}
            />

            <IpRuleTextareaBlock
              id="security-ip-deny"
              label="全局拒绝名单"
              fieldKey="ip_access.deny"
              description="黑名单优先级高于任何允许名单；命中任意条目即直接拒绝业务访问。"
              emptyHint="当前为空列表：全局层未配置拒绝规则。"
              placeholder={'每行一条 IPv4 / IPv6 / CIDR，例如：\n203.0.113.5\n198.51.100.0/24'}
              rows={5}
              value={draft.denyText}
              disabled={inputsDisabled}
              validation={denyValidation}
              onChange={(next) => {
                draftRevisionRef.current += 1
                setSaveSuccess('')
                setSaveError('')
                setDraft((prev) => ({ ...prev, denyText: next }))
              }}
            />
          </SettingsSection>

          {/* 4. 可信反向代理列表 */}
          <SettingsSection
            title="可信反向代理（trusted_proxies）"
            description="声明受控反向代理入口 IP 或 CIDR；保存后立即热更新客户端真实 IP 解析器。"
          >
            <IpRuleTextareaBlock
              id="security-trusted-proxies"
              label="可信反向代理列表"
              fieldKey="trusted_proxies"
              description="仅当直连对端地址命中本列表时，才从右侧可信链解析 X-Forwarded-For（缺失时回退单值 X-Real-IP），绝不采信 RFC 7239 Forwarded；切勿填入 0.0.0.0/0 或公网不可信网段。"
              emptyHint="当前为空列表：不采信任何转发头，直接以 TCP 对端地址判定业务来源 IP。"
              placeholder={'每行填写一个受控反代 IP 或 CIDR，例如：\n127.0.0.1\n::1\n10.0.0.0/8'}
              rows={6}
              value={draft.trustedProxiesText}
              disabled={inputsDisabled}
              validation={trustedProxiesValidation}
              onChange={(next) => {
                draftRevisionRef.current += 1
                setSaveSuccess('')
                setSaveError('')
                setDraft((prev) => ({ ...prev, trustedProxiesText: next }))
              }}
            />
          </SettingsSection>
        </div>
      ) : null}

      {/* 独立底部 .dk-dirty-bar */}
      <DirtySaveBar
        dirty={
          loadState === 'ready' &&
          (isDirty || conflictState !== null || outcomeUnknownMessage !== null)
        }
        count={dirtyCount}
        pending={saving}
        disabled={
          !hasValidGenerations ||
          refreshError !== '' ||
          hasValidationErrors ||
          conflictState !== null ||
          outcomeUnknownMessage !== null
        }
        resetDisabled={
          outcomeUnknownMessage !== null || conflictState !== null
        }
        tone={
          hasValidationErrors ||
          conflictState !== null ||
          outcomeUnknownMessage !== null
            ? 'danger'
            : 'warning'
        }
        message={
          outcomeUnknownMessage
            ? '上次保存结果未知，请先刷新核对最新策略'
            : conflictState
              ? '检测到版本冲突，请在上方确认处理方式'
              : hasValidationErrors
                ? `存在 ${totalValidationErrors} 行 IP/CIDR 格式错误，请修正后再保存`
                : undefined
        }
        resetLabel="放弃更改"
        submitLabel={saving ? '保存中…' : '保存访问控制'}
        onReset={handleResetDraft}
        onSubmit={() => void handleSave()}
      />

      {/* 独立离页三选一确认弹窗 */}
      <SettingsUnsavedDialog
        open={guard.isBlocked}
        title="访问控制策略存在未保存更改"
        description="您即将离开「访问控制」页面。您可以继续编辑、放弃未保存草稿并离开，或立即保存策略后再离开。"
        saving={saving}
        canSave={canSaveFromModal}
        saveDisabledReason={modalSaveDisabledReason}
        onContinueEditing={guard.cancelBlock}
        onDiscardAndLeave={guard.confirmProceed}
        onSaveAndLeave={handleSaveAndLeave}
      />

      {/* 脏态刷新二次确认弹窗（防止无提示丢弃未保存 IP 草稿） */}
      <Dialog open={confirmRefreshOpen} onOpenChange={setConfirmRefreshOpen}>
        <DialogContent className="w-[min(420px,calc(100vw-24px))] p-6">
          <DialogTitle className="text-[16px] font-semibold text-[var(--foreground)]">
            确认重新加载访问控制策略？
          </DialogTitle>
          <DialogDescription className="mt-2 text-[13px] leading-relaxed text-[var(--muted-foreground)]">
            当前存在未保存的 IP/CIDR 或可信代理草稿，重新加载将覆盖这些本地改动。
          </DialogDescription>
          <div className="mt-5 flex justify-end gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => setConfirmRefreshOpen(false)}
            >
              取消
            </Button>
            <Button
              type="button"
              variant="destructive"
              size="sm"
              onClick={() => {
                setConfirmRefreshOpen(false)
                void loadPolicy({ resetDraft: true })
              }}
            >
              放弃草稿并刷新
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </div>
  )
}

import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type MutableRefObject,
} from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useRouter } from '@tanstack/react-router'
import {
  AlertTriangle,
  CheckCircle2,
  Loader2,
  RefreshCw,
} from 'lucide-react'
import { toast } from 'sonner'
import {
  ConsoleServiceError,
  type AccountCreateItemInput,
  type AccountGroupOption,
  type AccountJobAction,
  type AccountJobParams,
  type AccountJobPreviewResult,
  type AccountJobScope,
  type AccountJobScopeFilter,
  type AccountListResult,
  type AccountProbeResult,
  type AccountRecord,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import {
  looksLikeCredentialString,
  maskEmbeddedCredentials,
  sanitizeSafeErrorText,
} from '@/api/schemas'
import { useConsoleServices } from '@/contracts/context'
import {
  formatAccountJobReasonLabel,
  formatAdminActionLabel,
  useAdminAccountJobs,
} from '@/hooks/useAdminAccountJobs'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useDrawerPager } from '@/hooks/useDrawerPager'
import {
  useIsMidNarrowViewport,
  useIsMobileViewport,
} from '@/hooks/useMediaQuery'
import {
  isForcedNavigationBypassActive,
  onForcedNavigationBypass,
  useUnsavedGuard,
  type UnsavedGuardDialogCopy,
  type UseUnsavedGuardOptions,
  type UseUnsavedGuardResult,
} from '@/hooks/useUnsavedGuard'
import {
  canTriggerConsoleHandoff,
  hasPendingReturnSnapshot,
  publishConsoleHandoff,
  saveConsoleReturnSnapshot,
  useConsoleReturnRestore,
} from '@/lib/consoleHandoff'
import { formatChannelLabel, formatRouteLineLabel } from '@/lib/formatters'
import {
  ALLOWED_ACCOUNT_PAGE_SIZES,
  parseAccountsPageSize,
  writeAccountsPageSizePreference,
  type AccountsPageSize,
} from '@/lib/preferences'
import {
  buildAccountsSearch,
  resolveNormalizedAccountsSearch,
  type AccountChannelFilter,
  type AccountStatusFilter,
  type AccountsUrlSearch,
} from '@/lib/routes'
import { cn } from '@/lib/utils'
import { AdminOperationDrawer } from '@/components/console/AdminOperationDrawer'
import {
  ConfirmActionDialog,
  type ConfirmActionSummaryItem,
} from '@/components/console/ConfirmActionDialog'
import { DataTablePagination } from '@/components/console/DataTablePagination'
import { EmptyState } from '@/components/console/EmptyState'
import type { StatPillItem } from '@/components/console/StatPills'
import {
  usePersistedColumnVisibility,
  type TableColumnMenuOption,
} from '@/components/console/TableColumnMenu'
import { useTableSelection } from '@/components/console/useTableSelection'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { AccountAddModal } from './AccountAddModal'
import {
  AccountBatchProgressModal,
  type BatchFailureEntry,
  type BatchProgressState,
} from './AccountBatchProgressModal'
import {
  AccountDetailDrawer,
  type AccountDrawerTab,
} from './AccountDetailDrawer'
import { AccountGroupsModal } from './AccountGroupsModal'
import {
  AccountImportModal,
  type ImportStartPayload,
} from './AccountImportModal'
import { AccountsCards } from './AccountsCards'
import { AccountsTable } from './AccountsTable'
import {
  AccountsToolbar,
  type GlobalDeleteScope,
  type GlobalProbeScope,
} from './AccountsToolbar'
import { BulkActionBar } from './BulkActionBar'
import {
  MobileFilterSheet,
  type MobileFilterDraft,
} from './MobileFilterSheet'
import {
  UNGROUPED_OPTION_VALUE,
  isConflictError,
  isUnknownOutcomeError,
  resolveSafeMutationErrorMessage,
} from './accountFormUtils'

export interface AccountsPageProps {
  urlSearch: AccountsUrlSearch
  onUpdateUrlSearch: (
    next: AccountsUrlSearch,
    options?: { replace?: boolean },
  ) => void | Promise<unknown>
  /** C03 J05 跨页跳转回调：查看全部任务日志并定位当前批次 */
  onViewOperationInTaskLogs?: (operationId: string) => void | Promise<unknown>
  /** C04 J04 跨页跳转回调：按不透明账号 ID 跳转调用日志查看该账号全部请求 */
  onViewAccountCalls?: (accountId: string) => void | Promise<unknown>
}

const EMPTY_ITEMS: readonly AccountRecord[] = []
const IMPORT_BATCH_SIZE = 20
const DELETE_BATCH_SIZE = 50

const ACCOUNTS_DEFAULT_COLUMNS: Record<string, boolean> = {
  quota: true,
  group: true,
  lastCheckedAt: true,
}

const ACCOUNTS_COLUMN_OPTIONS: readonly TableColumnMenuOption[] = [
  { id: 'identifier', label: '账号', locked: true },
  { id: 'channelRoute', label: '渠道 / 线路', locked: true },
  { id: 'status', label: '状态', locked: true },
  { id: 'quota', label: '额度 / 积分' },
  { id: 'group', label: '分组' },
  { id: 'lastCheckedAt', label: '上次检测' },
  { id: 'actions', label: '操作', locked: true },
]

interface JobGroupPickerState {
  epoch: number
  scope: AccountJobScope
  scopeLabel: string
}

interface JobPreviewFlowState {
  epoch: number
  action: AccountJobAction
  scope: AccountJobScope
  scopeLabel: string
  params?: AccountJobParams
  groupDisplayName?: string
  loading: boolean
  preview: AccountJobPreviewResult | null
  previewError: string | null
  idempotencyKey: string
  submitError: string | null
  scopeChanged: boolean
  idempotencyConflict: boolean
  outcomeUnknown: boolean
  submitting: boolean
}

const ACCOUNTS_UNSAVED_DIALOG_COPY: UnsavedGuardDialogCopy = {
  title: '未保存的更改',
  description:
    '当前账号抽屉存在未保存的修改，切换页签、切换账号、关闭抽屉或离开页面将丢弃未保存草稿，是否继续？',
  confirmLabel: '放弃并离开',
  cancelLabel: '继续编辑',
  confirmVariant: 'destructive',
}

interface AccountsPageGuardCallbacks {
  onDiscard: () => void
  onForcedBypass: () => void
  onPageHide: () => void
}

interface StandalonePendingAction {
  readonly action: () => void
  readonly dialog?: UnsavedGuardDialogCopy
}

/**
 * 无 TanStack Router 上下文（仅限独立单测直渲染 AccountsPage）时的轻量兜底守卫，
 * 保持与共享 `useUnsavedGuard` 一致的接口、beforeunload 强制旁路检查与站内确认语义。
 */
function useStandaloneUnsavedGuard(
  options: UseUnsavedGuardOptions,
): UseUnsavedGuardResult {
  const {
    active,
    bypass = false,
    shouldBypass,
    onForcedBypass,
    onPageHide,
    dialog,
  } = options
  const effectiveActive = active && !bypass

  const [pendingStore] = useState(() => {
    let current: StandalonePendingAction | null = null
    const listeners = new Set<() => void>()
    const emit = () => {
      for (const listener of Array.from(listeners)) listener()
    }
    return {
      subscribe(listener: () => void) {
        listeners.add(listener)
        return () => {
          listeners.delete(listener)
        }
      },
      getSnapshot: () => current,
      set(next: StandalonePendingAction | null) {
        if (current === next) return
        current = next
        emit()
      },
      clear() {
        if (current === null) return
        current = null
        emit()
      },
    }
  })

  const pendingAction = useSyncExternalStore(
    pendingStore.subscribe,
    pendingStore.getSnapshot,
    pendingStore.getSnapshot,
  )

  const activeRef = useRef(active)
  const bypassRef = useRef(bypass)
  const shouldBypassRef = useRef(shouldBypass)
  const onForcedBypassRef = useRef(onForcedBypass)
  const onPageHideRef = useRef(onPageHide)

  useLayoutEffect(() => {
    activeRef.current = active
    bypassRef.current = bypass
    shouldBypassRef.current = shouldBypass
    onForcedBypassRef.current = onForcedBypass
    onPageHideRef.current = onPageHide
  }, [active, bypass, shouldBypass, onForcedBypass, onPageHide])

  const isEffectivelyActiveNow = useCallback((): boolean => {
    if (!activeRef.current) return false
    if (bypassRef.current) return false
    if (isForcedNavigationBypassActive()) return false
    if (shouldBypassRef.current?.()) return false
    return true
  }, [])

  useEffect(() => {
    if (!effectiveActive) {
      pendingStore.clear()
    }
  }, [effectiveActive, pendingStore])

  useEffect(() => {
    return onForcedNavigationBypass(() => {
      pendingStore.clear()
      onForcedBypassRef.current?.()
    })
  }, [pendingStore])

  useEffect(() => {
    if (!effectiveActive || typeof window === 'undefined') return
    const handleBeforeUnload = (event: BeforeUnloadEvent) => {
      if (!isEffectivelyActiveNow()) return
      event.preventDefault()
      event.returnValue = ''
    }
    window.addEventListener('beforeunload', handleBeforeUnload)
    return () => {
      window.removeEventListener('beforeunload', handleBeforeUnload)
    }
  }, [effectiveActive, isEffectivelyActiveNow])

  useEffect(() => {
    if (typeof window === 'undefined') return
    const handlePageHide = () => {
      pendingStore.clear()
      onPageHideRef.current?.()
    }
    window.addEventListener('pagehide', handlePageHide)
    return () => {
      window.removeEventListener('pagehide', handlePageHide)
    }
  }, [pendingStore])

  const cancelBlock = useCallback(() => {
    pendingStore.clear()
  }, [pendingStore])

  const confirmProceed = useCallback(() => {
    const pending = pendingStore.getSnapshot()
    if (!pending) return
    pendingStore.clear()
    pending.action()
  }, [pendingStore])

  const requestGuardedAction = useCallback(
    (action: () => void, dialogOverride?: UnsavedGuardDialogCopy): boolean => {
      if (!isEffectivelyActiveNow()) {
        action()
        return true
      }
      pendingStore.set({ action, dialog: dialogOverride })
      return false
    },
    [isEffectivelyActiveNow, pendingStore],
  )

  const runWithoutGuard = useCallback(
    async <T,>(action: () => Promise<T> | T): Promise<T> => action(),
    [],
  )

  const isBlocked = effectiveActive && pendingAction !== null
  const activeCopy = pendingAction?.dialog ?? dialog
  const dialogProps = useMemo(
    () => ({
      open: isBlocked,
      onOpenChange: (nextOpen: boolean) => {
        if (!nextOpen) cancelBlock()
      },
      title: activeCopy?.title ?? ACCOUNTS_UNSAVED_DIALOG_COPY.title!,
      description:
        activeCopy?.description ?? ACCOUNTS_UNSAVED_DIALOG_COPY.description!,
      warningNote: activeCopy?.warningNote,
      confirmLabel:
        activeCopy?.confirmLabel ?? ACCOUNTS_UNSAVED_DIALOG_COPY.confirmLabel!,
      cancelLabel:
        activeCopy?.cancelLabel ?? ACCOUNTS_UNSAVED_DIALOG_COPY.cancelLabel!,
      confirmVariant:
        activeCopy?.confirmVariant ??
        ACCOUNTS_UNSAVED_DIALOG_COPY.confirmVariant,
      onConfirm: () => {
        confirmProceed()
      },
    }),
    [isBlocked, activeCopy, cancelBlock, confirmProceed],
  )

  return {
    isActive: effectiveActive,
    isBlocked,
    blockSource: isBlocked ? 'action' : null,
    hasPendingAction: isBlocked,
    confirmProceed,
    cancelBlock,
    requestGuardedAction,
    runWithoutGuard,
    dialogProps,
  }
}

let clientJobIdemCounter = 0

function createClientJobIdempotencyKey(action: AccountJobAction): string {
  clientJobIdemCounter += 1
  if (
    typeof crypto !== 'undefined' &&
    typeof crypto.randomUUID === 'function'
  ) {
    return `accjob-${action}-${crypto.randomUUID()}`
  }
  return `accjob-${action}-${Date.now().toString(36)}-${clientJobIdemCounter.toString(36)}`
}

function isChannelOnlyFilterScope(filter: AccountJobScopeFilter): boolean {
  const hasChannel = Boolean(
    (filter.channel && filter.channel !== 'all') ||
      (filter.channelId && filter.channelId !== 'all') ||
      (filter.sourceType && filter.sourceType !== 'all'),
  )
  const hasOther = Boolean(
    (filter.status && filter.status !== 'all') ||
      (filter.groupId && filter.groupId !== 'all') ||
      (filter.keyword && filter.keyword.trim().length > 0),
  )
  return hasChannel && !hasOther
}

type BatchRetryPayload =
  | { kind: 'import'; refresh: boolean; items: AccountCreateItemInput[] }
  | { kind: 'delete'; accountIds: string[] }

interface DeleteConfirmState {
  scope: GlobalDeleteScope
  scopeLabel: string
  accountIds: string[]
  total: number
  asOf: string | null
  snapshotSig: string
  requiresPhrase: boolean
  equivalentToAll: boolean
  equivalentToChannel: boolean
}

interface ProbeConfirmState {
  scope: GlobalProbeScope
  scopeLabel: string
  sourceType: 'all' | Exclude<AccountChannelFilter, 'all'>
  countDisplay: string
  blockedReason: string | null
}

interface ProbeOutcomeDialogState {
  scopeLabel: string
  result: AccountProbeResult
}

interface RowConfirmState {
  kind: 'refresh' | 'delete'
  item: AccountRecord
}

function resolveSafeQueryErrorMessage(
  error: unknown,
  privateKeyword: string,
): string {
  const fallback = '未能读取账号列表，请重试。'
  if (!(error instanceof Error)) return fallback
  const message = error.message.trim()
  if (!message) return fallback
  // 防止任何原始凭据或疑似凭据搜索词被原样回显到错误提示中
  if (
    looksLikeCredentialString(message) ||
    (privateKeyword.length >= 6 &&
      looksLikeCredentialString(privateKeyword) &&
      message.includes(privateKeyword))
  ) {
    return '不支持使用凭据或敏感令牌作为搜索关键词，请改用账号标识或分组名称。'
  }
  return maskEmbeddedCredentials(message)
}

function sanitizeServerErrors(rawErrors: readonly string[]): string[] {
  const out: string[] = []
  for (const raw of rawErrors) {
    const clean = sanitizeSafeErrorText(raw)
    if (clean) out.push(clean)
  }
  return out
}

function chunkArray<T>(items: readonly T[], chunkSize: number): T[][] {
  const out: T[][] = []
  for (let idx = 0; idx < items.length; idx += chunkSize) {
    out.push(items.slice(idx, idx + chunkSize))
  }
  return out
}

function buildDeleteScopeSignature(
  scope: GlobalDeleteScope,
  ctx: {
    sessionEpoch: number
    channel: AccountChannelFilter
    status: AccountStatusFilter
    group: string
    committedSearch: string
    selectedIds: readonly string[]
  },
): string {
  if (scope === 'selected') {
    return `selected|${ctx.sessionEpoch}|${ctx.selectedIds.join(',')}`
  }
  if (scope === 'channel') {
    return `channel|${ctx.sessionEpoch}|${ctx.channel}`
  }
  if (scope === 'all') {
    return `all|${ctx.sessionEpoch}`
  }
  return `filter|${ctx.sessionEpoch}|${ctx.channel}|${ctx.status}|${ctx.group}|${ctx.committedSearch}`
}

interface AccountsPageContentProps extends AccountsPageProps {
  unsavedGuard: UseUnsavedGuardResult
  hasRouterGuard: boolean
  detailDirty: boolean
  onDetailDirtyChange: (dirty: boolean) => void
  guardCallbacksRef: MutableRefObject<AccountsPageGuardCallbacks>
}

function AccountsPageContent({
  urlSearch,
  onUpdateUrlSearch,
  onViewOperationInTaskLogs,
  onViewAccountCalls,
  unsavedGuard,
  hasRouterGuard,
  detailDirty,
  onDetailDirtyChange,
  guardCallbacksRef,
}: AccountsPageContentProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()
  const hasAccountJobs = Boolean(
    typeof dataSource.previewAccountJob === 'function' &&
      typeof dataSource.submitAccountJob === 'function',
  )
  const canManage = Boolean(
    hasAccountJobs ||
      dataSource.createAccounts ||
      dataSource.updateAccount ||
      dataSource.deleteAccounts ||
      dataSource.batchUpdateAccounts ||
      dataSource.bindAccountsGroup ||
      dataSource.clearAccountCooldown ||
      dataSource.refreshAccounts ||
      dataSource.probeAccounts ||
      dataSource.revealAccountCredentials ||
      dataSource.saveAccountGroup,
  )

  const isMobile = useIsMobileViewport()
  const isMidNarrow = useIsMidNarrowViewport()
  const [privacyMasked, setPrivacyMasked] = useState(false)
  const columnVisibility = usePersistedColumnVisibility(
    'accounts',
    ACCOUNTS_DEFAULT_COLUMNS,
  )

  // 1. 解析 URL 白名单查询参数并计算有效页长（不覆盖已有页长偏好）
  const channel: AccountChannelFilter = urlSearch.channel ?? 'all'
  const status: AccountStatusFilter = urlSearch.status ?? 'all'
  const page = urlSearch.page ?? 1
  const normalizedResolution = resolveNormalizedAccountsSearch(urlSearch)
  const pageSize: AccountsPageSize =
    urlSearch.page_size ?? normalizedResolution.normalized.page_size ?? 20

  const unsavedGuardRef = useRef(unsavedGuard)
  const detailDirtyRef = useRef(detailDirty)

  const lastNormalizedSigRef = useRef<string | null>(null)
  useEffect(() => {
    if (urlSearch.page_size !== undefined) {
      lastNormalizedSigRef.current = null
      return
    }
    const sig = `${urlSearch.channel ?? ''}|${urlSearch.status ?? ''}|${urlSearch.page ?? ''}`
    if (lastNormalizedSigRef.current === sig) return
    const { normalized, needsReplace } =
      resolveNormalizedAccountsSearch(urlSearch)
    if (needsReplace) {
      lastNormalizedSigRef.current = sig
      void unsavedGuardRef.current.runWithoutGuard(() =>
        onUpdateUrlSearch(normalized, { replace: true }),
      )
    }
  }, [urlSearch, onUpdateUrlSearch])

  // 2. 私有筛选状态（仅留内存，绝不写入 URL、history.state 或缓存键原文）
  const [group, setGroup] = useState<string>('all')
  const [searchInput, setSearchInput] = useState<string>('')
  const [committedSearch, setCommittedSearch] = useState<string>('')
  const [filterRevision, setFilterRevision] = useState<number>(0)

  const mountedRef = useRef(true)
  const batchStopRequestedRef = useRef(false)
  const batchRunningRef = useRef(false)
  const committedSearchRef = useRef(committedSearch)
  const groupRef = useRef(group)
  const isComposingRef = useRef(false)
  const debounceTimerRef = useRef<number | null>(null)
  const urlStateRef = useRef({ channel, status, page, pageSize })
  const sessionEpochRef = useRef(session.sessionEpoch)
  const authenticatedRef = useRef(session.authenticated)
  const selectedListRef = useRef<readonly string[]>([])

  useLayoutEffect(() => {
    committedSearchRef.current = committedSearch
    groupRef.current = group
    urlStateRef.current = { channel, status, page, pageSize }
    sessionEpochRef.current = session.sessionEpoch
    authenticatedRef.current = session.authenticated
    unsavedGuardRef.current = unsavedGuard
    detailDirtyRef.current = detailDirty
  })

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      batchStopRequestedRef.current = true
      if (debounceTimerRef.current !== null) {
        window.clearTimeout(debounceTimerRef.current)
      }
    }
  }, [])

  // 3. 移动底部筛选面板：跨断点 >640px 自动关闭并丢弃未应用草稿
  const [mobileFilterOpen, setMobileFilterOpen] = useState(false)
  useEffect(() => {
    if (typeof window === 'undefined' || !window.matchMedia) return
    const mql = window.matchMedia('(max-width: 640px), (max-height: 400px)')
    const handleViewportChange = (event: MediaQueryListEvent) => {
      if (!event.matches) {
        setMobileFilterOpen(false)
      }
    }
    mql.addEventListener('change', handleViewportChange)
    return () => mql.removeEventListener('change', handleViewportChange)
  }, [])
  const effectiveMobileFilterOpen = mobileFilterOpen && isMobile

  const selectionScopeKey = `${session.sessionEpoch}|${channel}|${status}|${page}|${pageSize}|${filterRevision}`
  const fallbackScopeKey = `${session.sessionEpoch}|${channel}|${status}|${pageSize}|${filterRevision}`
  const accountsQueryKey = useMemo(
    () =>
      [
        'accounts',
        session.sessionEpoch,
        channel,
        status,
        page,
        pageSize,
        filterRevision,
      ] as const,
    [session.sessionEpoch, channel, status, page, pageSize, filterRevision],
  )
  const selectionScopeKeyRef = useRef(selectionScopeKey)
  const accountsQueryKeyRef = useRef(accountsQueryKey)
  useEffect(() => {
    selectionScopeKeyRef.current = selectionScopeKey
    accountsQueryKeyRef.current = accountsQueryKey
  }, [selectionScopeKey, accountsQueryKey])

  // 5. 抽屉与业务弹窗状态
  const [detailTarget, setDetailTarget] = useState<{
    id: string | null
    revision: number
    scopeKey: string
    initialTab: AccountDrawerTab
  }>({ id: null, revision: 0, scopeKey: selectionScopeKey, initialTab: 'overview' })
  const [addModalEpoch, setAddModalEpoch] = useState<number | null>(null)
  const [importModalEpoch, setImportModalEpoch] = useState<number | null>(null)
  const [groupsModalEpoch, setGroupsModalEpoch] = useState<number | null>(null)
  const [busyAccountIds, setBusyAccountIds] = useState<ReadonlySet<string>>(
    () => new Set(),
  )
  const [rowActionBusy, setRowActionBusy] = useState(false)
  const [rowConfirmState, setRowConfirmState] = useState<
    (RowConfirmState & { epoch: number }) | null
  >(null)

  // C02 多批次作业抽屉与统一预览/分组/提交弹窗状态（严格按 sessionEpoch 隔离）
  const [jobsDrawerEpoch, setJobsDrawerEpoch] = useState<number | null>(null)
  const [selectedJobId, setSelectedJobId] = useState<string | null>(null)
  const [jobGroupPickerState, setJobGroupPickerState] =
    useState<JobGroupPickerState | null>(null)
  const [jobPreviewState, setJobPreviewState] =
    useState<JobPreviewFlowState | null>(null)
  const previewAbortRef = useRef<AbortController | null>(null)

  const jobsDrawerOpen =
    session.authenticated && jobsDrawerEpoch === session.sessionEpoch
  const jobGroupPicker =
    session.authenticated && jobGroupPickerState?.epoch === session.sessionEpoch
      ? jobGroupPickerState
      : null
  const jobPreview =
    session.authenticated && jobPreviewState?.epoch === session.sessionEpoch
      ? jobPreviewState
      : null

  const setJobsDrawerOpen = useCallback(
    (open: boolean) => {
      setJobsDrawerEpoch(open ? session.sessionEpoch : null)
    },
    [session.sessionEpoch],
  )

  useEffect(() => {
    return () => {
      previewAbortRef.current?.abort()
      previewAbortRef.current = null
    }
  }, [])

  const rowConfirm =
    session.authenticated && rowConfirmState?.epoch === session.sessionEpoch
      ? rowConfirmState
      : null

  const setRowConfirm = useCallback(
    (next: RowConfirmState | null) => {
      setRowConfirmState(
        next ? { ...next, epoch: session.sessionEpoch } : null,
      )
    },
    [session.sessionEpoch],
  )

  const addModalOpen =
    session.authenticated && addModalEpoch === session.sessionEpoch
  const importModalOpen =
    session.authenticated && importModalEpoch === session.sessionEpoch
  const groupsModalOpen =
    session.authenticated && groupsModalEpoch === session.sessionEpoch

  const setAddModalOpen = useCallback(
    (open: boolean) => {
      setAddModalEpoch(open ? session.sessionEpoch : null)
    },
    [session.sessionEpoch],
  )
  const setImportModalOpen = useCallback(
    (open: boolean) => {
      setImportModalEpoch(open ? session.sessionEpoch : null)
    },
    [session.sessionEpoch],
  )
  const setGroupsModalOpen = useCallback(
    (open: boolean) => {
      setGroupsModalEpoch(open ? session.sessionEpoch : null)
    },
    [session.sessionEpoch],
  )

  // 全局探活 / 范围删除确认与批处理进度状态（按 sessionEpoch 自动失效）
  const [probeConfirmState, setProbeConfirmState] = useState<
    (ProbeConfirmState & { epoch: number }) | null
  >(null)
  const [probeRunning, setProbeRunning] = useState(false)
  const [probeOutcomeState, setProbeOutcomeState] = useState<
    (ProbeOutcomeDialogState & { epoch: number }) | null
  >(null)

  const [fetchingDeleteIds, setFetchingDeleteIds] = useState(false)
  const [deleteConfirmState, setDeleteConfirmState] = useState<
    (DeleteConfirmState & { epoch: number }) | null
  >(null)

  const probeConfirm =
    session.authenticated && probeConfirmState?.epoch === session.sessionEpoch
      ? probeConfirmState
      : null
  const probeOutcome =
    session.authenticated && probeOutcomeState?.epoch === session.sessionEpoch
      ? probeOutcomeState
      : null
  const deleteConfirm =
    session.authenticated && deleteConfirmState?.epoch === session.sessionEpoch
      ? deleteConfirmState
      : null

  const setProbeConfirm = useCallback(
    (next: ProbeConfirmState | null) => {
      setProbeConfirmState(
        next ? { ...next, epoch: session.sessionEpoch } : null,
      )
    },
    [session.sessionEpoch],
  )
  const setProbeOutcome = useCallback(
    (next: ProbeOutcomeDialogState | null) => {
      setProbeOutcomeState(
        next ? { ...next, epoch: session.sessionEpoch } : null,
      )
    },
    [session.sessionEpoch],
  )
  const setDeleteConfirm = useCallback(
    (next: DeleteConfirmState | null) => {
      setDeleteConfirmState(
        next ? { ...next, epoch: session.sessionEpoch } : null,
      )
    },
    [session.sessionEpoch],
  )

  const [batchProgressState, setBatchProgressState] = useState<{
    epoch: number
    state: BatchProgressState<BatchRetryPayload>
  } | null>(null)
  const batchProgress =
    session.authenticated && batchProgressState?.epoch === session.sessionEpoch
      ? batchProgressState.state
      : null

  const [isSyncingUrl, setIsSyncingUrl] = useState(false)
  const urlSyncTokenRef = useRef(0)

  const handleOpenDetail = useCallback(
    (id: string) => {
      setDetailTarget((prev) => ({
        id,
        revision: prev.revision + 1,
        scopeKey: selectionScopeKey,
        initialTab: 'overview',
      }))
    },
    [selectionScopeKey],
  )

  const handleOpenSettingsTab = useCallback(
    (id: string) => {
      setDetailTarget((prev) => ({
        id,
        revision: prev.revision + 1,
        scopeKey: selectionScopeKey,
        initialTab: 'settings',
      }))
    },
    [selectionScopeKey],
  )

  const handleOpenCredentialsTab = useCallback(
    (id: string) => {
      setDetailTarget((prev) => ({
        id,
        revision: prev.revision + 1,
        scopeKey: selectionScopeKey,
        initialTab: 'credentials',
      }))
    },
    [selectionScopeKey],
  )

  const handleCloseDetail = useCallback(() => {
    setDetailTarget((prev) =>
      prev.id === null
        ? prev
        : {
            id: null,
            revision: prev.revision,
            scopeKey: prev.scopeKey,
            initialTab: 'overview',
          },
    )
  }, [])

  // 会话代次变更或登出时立即中止在途批处理循环并销毁内存中的导入凭据载荷
  useEffect(() => {
    return auth.subscribe(() => {
      const next = auth.getSession()
      if (
        !next.authenticated ||
        next.sessionEpoch !== sessionEpochRef.current
      ) {
        batchStopRequestedRef.current = true
      }
      if (!mountedRef.current) return
      setBatchProgressState((prev) =>
        prev && next.authenticated && prev.epoch === next.sessionEpoch
          ? prev
          : null,
      )
    })
  }, [auth])

  // 监听当前列表缓存更新：若已打开详情行在刷新后消失或作用域变化，永久关闭抽屉防后续误重开
  useEffect(() => {
    return queryClient.getQueryCache().subscribe((event) => {
      if (event.type !== 'updated') return
      const latest = queryClient.getQueryData<AccountListResult>(
        accountsQueryKeyRef.current,
      )
      if (!latest) return
      setDetailTarget((prev) => {
        if (!prev.id) return prev
        if (prev.scopeKey !== selectionScopeKeyRef.current) {
          return {
            id: null,
            revision: prev.revision,
            scopeKey: selectionScopeKeyRef.current,
            initialTab: 'overview',
          }
        }
        if (latest.items.some((item) => item.id === prev.id)) return prev
        return {
          id: null,
          revision: prev.revision,
          scopeKey: prev.scopeKey,
          initialTab: 'overview',
        }
      })
    })
  }, [queryClient])

  // 协调私有筛选与异步路由切换：当两者同时变化时等待路由落定再一次性发请求，杜绝中间态双发
  const runCoordinatedUrlUpdate = useCallback(
    (next: AccountsUrlSearch, options?: { replace?: boolean }) => {
      const result = onUpdateUrlSearch(next, options)
      if (result && typeof (result as Promise<unknown>).then === 'function') {
        const token = ++urlSyncTokenRef.current
        setIsSyncingUrl(true)
        void (result as Promise<unknown>).finally(() => {
          if (mountedRef.current && urlSyncTokenRef.current === token) {
            setIsSyncingUrl(false)
          }
        })
      }
    },
    [onUpdateUrlSearch],
  )

  const resetPrivateFiltersAndCloseDetail = useCallback(() => {
    if (debounceTimerRef.current !== null) {
      window.clearTimeout(debounceTimerRef.current)
      debounceTimerRef.current = null
    }
    setSearchInput('')
    committedSearchRef.current = ''
    setCommittedSearch('')
    setGroup('all')
    setFilterRevision((rev) => rev + 1)
    onDetailDirtyChange(false)
    handleCloseDetail()
  }, [handleCloseDetail, onDetailDirtyChange])

  useLayoutEffect(() => {
    guardCallbacksRef.current = {
      onDiscard: () => {
        resetPrivateFiltersAndCloseDetail()
      },
      onForcedBypass: () => {
        onDetailDirtyChange(false)
        handleCloseDetail()
      },
      onPageHide: () => {
        onDetailDirtyChange(false)
      },
    }
  }, [
    guardCallbacksRef,
    handleCloseDetail,
    onDetailDirtyChange,
    resetPrivateFiltersAndCloseDetail,
  ])

  // 历史回放（浏览器前进/后退 popstate）时复位私有关键词与分组筛选；
  // 存在未保存修改且非强制旁路时绝不无条件关闭详情抽屉，严格尊重离页守卫
  useEffect(() => {
    if (typeof window === 'undefined') return
    const handlePopState = () => {
      if (detailDirtyRef.current && !isForcedNavigationBypassActive()) {
        if (!hasRouterGuard) {
          unsavedGuardRef.current.requestGuardedAction(
            resetPrivateFiltersAndCloseDetail,
          )
        }
        return
      }
      resetPrivateFiltersAndCloseDetail()
    }
    window.addEventListener('popstate', handlePopState)
    return () => window.removeEventListener('popstate', handlePopState)
  }, [hasRouterGuard, resetPrivateFiltersAndCloseDetail])

  // 6. 可取消异步列表查询（严格不含 search/group 原文，仅以 filterRevision 隔离）
  const accountsQuery = useQuery({
    queryKey: accountsQueryKey,
    queryFn: ({ signal }) =>
      dataSource.listAccounts(
        {
          channel,
          status,
          group,
          search: committedSearch,
          page,
          pageSize,
          filterRevision,
        },
        signal,
      ),
    enabled: session.authenticated && !isSyncingUrl,
    retry: false,
    staleTime: 30_000,
    refetchOnWindowFocus: false,
  })

  const isFetching = accountsQuery.isFetching || isSyncingUrl
  const data = accountsQuery.data
  const items = data?.items ?? EMPTY_ITEMS
  const isInitialLoading = !data && accountsQuery.isPending
  const isInitialError = !data && accountsQuery.isError
  const isRefreshError = Boolean(data) && accountsQuery.isError
  const showInitialSkeleton = useDelayedLoading(isInitialLoading, 150)

  // 按当前页已投影记录定位详情；刷新/翻页/筛选导致行离开当前页时立即关闭
  const activeDetailId =
    detailTarget.scopeKey !== selectionScopeKey ? null : detailTarget.id
  const selectedDetailRecord = useMemo<AccountRecord | null>(() => {
    if (!activeDetailId) return null
    return items.find((item) => item.id === activeDetailId) ?? null
  }, [activeDetailId, items])
  const effectiveDetailId =
    activeDetailId !== null && selectedDetailRecord === null
      ? null
      : activeDetailId

  // 详情抽屉关闭或当前记录离页时同步清空脏态，避免残留守卫阻断后续导航
  useEffect(() => {
    if (effectiveDetailId === null) {
      onDetailDirtyChange(false)
    }
  }, [effectiveDetailId, onDetailDirtyChange])

  // 越界页码自动回落至有效末页：同一筛选作用域内最多自动 replace 回落一次，防后端总数持续变化造成死循环
  const lastFallbackScopeRef = useRef<string | null>(null)
  useEffect(() => {
    if (!data || data.pageSize !== pageSize) return
    const safeTotalPages = Math.max(1, data.totalPages)
    const targetPage = Math.min(Math.max(1, data.page), safeTotalPages)
    const isOutOfBounds = page > safeTotalPages || data.page !== page
    if (!isOutOfBounds || targetPage === page) return
    if (lastFallbackScopeRef.current === fallbackScopeKey) return

    lastFallbackScopeRef.current = fallbackScopeKey
    if (data.page === targetPage) {
      queryClient.setQueryData(
        [
          'accounts',
          session.sessionEpoch,
          channel,
          status,
          targetPage,
          pageSize,
          filterRevision,
        ],
        data,
      )
    }
    void unsavedGuardRef.current.runWithoutGuard(() =>
      onUpdateUrlSearch(
        buildAccountsSearch({
          channel,
          status,
          page: targetPage,
          pageSize,
        }),
        { replace: true },
      ),
    )
  }, [
    data,
    page,
    pageSize,
    channel,
    status,
    filterRevision,
    fallbackScopeKey,
    session.sessionEpoch,
    queryClient,
    onUpdateUrlSearch,
  ])

  // 7. 本页受控选择（复用共享 useTableSelection 原语：按作用域隔离、刷新自动取交集剪枝、支持 Shift 连选）
  const listRef = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (
      hasPendingReturnSnapshot('/accounts', {
        sessionEpoch: sessionEpochRef.current,
      })
    ) {
      return
    }
    const list = listRef.current
    if (!list) return
    const scroller = isMobile
      ? (document.querySelector<HTMLElement>('[data-slot="app-canvas"]') ??
          list.closest('main'))
      : list
    if (scroller) {
      scroller.scrollTop = 0
      scroller.scrollLeft = 0
    }
  }, [selectionScopeKey, isMobile])

  const visibleIds = useMemo(() => items.map((item) => item.id), [items])
  const selection = useTableSelection({
    visibleIds,
    resetKey: selectionScopeKey,
  })
  useLayoutEffect(() => {
    selectedListRef.current = selection.selectedList
  }, [selection.selectedList])
  const effectiveSelectedIds = selection.selectedIds
  const selectedItems = useMemo(
    () => items.filter((item) => effectiveSelectedIds.has(item.id)),
    [items, effectiveSelectedIds],
  )

  const detailPager = useDrawerPager({
    open: effectiveDetailId !== null,
    activeId: effectiveDetailId,
    orderedIds: visibleIds,
    onSelect: (nextId) => {
      // 快捷键 Alt+↑/↓ 与分页按钮统一经过同一未保存离页守卫
      unsavedGuard.requestGuardedAction(() => {
        onDetailDirtyChange(false)
        setDetailTarget((prev) => ({
          id: nextId,
          revision: prev.revision + 1,
          scopeKey: selectionScopeKey,
          initialTab: 'overview',
        }))
      })
    },
    shortcutDisabled:
      unsavedGuard.isBlocked ||
      addModalOpen ||
      importModalOpen ||
      groupsModalOpen ||
      jobsDrawerOpen ||
      Boolean(jobGroupPicker) ||
      Boolean(jobPreview) ||
      Boolean(rowConfirm) ||
      Boolean(probeConfirm) ||
      Boolean(probeOutcome) ||
      Boolean(deleteConfirm) ||
      Boolean(batchProgress && !batchProgress.minimized),
  })

  const handleClearSelection = useCallback(() => {
    selection.clearSelection()
  }, [selection])

  const handleToggleRow = useCallback(
    (id: string, checked: boolean, shiftKey: boolean) => {
      selection.toggleOne(id, checked, shiftKey)
    },
    [selection],
  )

  const handleToggleAllPage = useCallback(
    (checked: boolean) => {
      selection.toggleAllVisible(checked)
    },
    [selection],
  )

  // 8. 筛选、分页与视图变更事件处理
  const commitSearchValue = useCallback(
    (rawValue: string) => {
      if (debounceTimerRef.current !== null) {
        window.clearTimeout(debounceTimerRef.current)
        debounceTimerRef.current = null
      }
      const normalized = rawValue.trim()
      if (normalized === committedSearchRef.current) return
      committedSearchRef.current = normalized
      setCommittedSearch(normalized)
      setFilterRevision((rev) => rev + 1)
      handleClearSelection()
      handleCloseDetail()
      const currentUrl = urlStateRef.current
      if (currentUrl.page > 1) {
        runCoordinatedUrlUpdate(
          buildAccountsSearch({
            channel: currentUrl.channel,
            status: currentUrl.status,
            page: 1,
            pageSize: currentUrl.pageSize,
          }),
        )
      }
    },
    [handleClearSelection, handleCloseDetail, runCoordinatedUrlUpdate],
  )

  const scheduleSearchCommit = useCallback(
    (nextValue: string) => {
      if (debounceTimerRef.current !== null) {
        window.clearTimeout(debounceTimerRef.current)
      }
      debounceTimerRef.current = window.setTimeout(() => {
        debounceTimerRef.current = null
        commitSearchValue(nextValue)
      }, 200)
    },
    [commitSearchValue],
  )

  const handleChannelChange = (nextChannel: AccountChannelFilter) => {
    if (nextChannel === channel) return
    unsavedGuard.requestGuardedAction(() => {
      onDetailDirtyChange(false)
      handleClearSelection()
      handleCloseDetail()
      void unsavedGuard.runWithoutGuard(() =>
        onUpdateUrlSearch(
          buildAccountsSearch({
            channel: nextChannel,
            status,
            page: 1,
            pageSize,
          }),
        ),
      )
    })
  }

  const handleStatusChange = (nextStatus: AccountStatusFilter) => {
    if (nextStatus === status) return
    unsavedGuard.requestGuardedAction(() => {
      onDetailDirtyChange(false)
      handleClearSelection()
      handleCloseDetail()
      void unsavedGuard.runWithoutGuard(() =>
        onUpdateUrlSearch(
          buildAccountsSearch({
            channel,
            status: nextStatus,
            page: 1,
            pageSize,
          }),
        ),
      )
    })
  }

  const handleGroupChange = (nextGroup: string) => {
    if (nextGroup === group) return
    unsavedGuard.requestGuardedAction(() => {
      onDetailDirtyChange(false)
      setGroup(nextGroup)
      setFilterRevision((rev) => rev + 1)
      handleClearSelection()
      handleCloseDetail()
      if (page > 1) {
        void unsavedGuard.runWithoutGuard(() =>
          runCoordinatedUrlUpdate(
            buildAccountsSearch({
              channel,
              status,
              page: 1,
              pageSize,
            }),
          ),
        )
      }
    })
  }

  const handleApplyMobileFilters = (draft: MobileFilterDraft) => {
    const channelChanged = draft.channel !== channel
    const statusChanged = draft.status !== status
    const groupChanged = draft.group !== group
    if (!channelChanged && !statusChanged && !groupChanged) return

    unsavedGuard.requestGuardedAction(() => {
      onDetailDirtyChange(false)
      handleClearSelection()
      handleCloseDetail()
      if (groupChanged) {
        setGroup(draft.group)
        setFilterRevision((rev) => rev + 1)
      }
      if (channelChanged || statusChanged || page > 1) {
        void unsavedGuard.runWithoutGuard(() =>
          runCoordinatedUrlUpdate(
            buildAccountsSearch({
              channel: draft.channel,
              status: draft.status,
              page: 1,
              pageSize,
            }),
          ),
        )
      }
    })
  }

  const handleClearAllFilters = () => {
    unsavedGuard.requestGuardedAction(() => {
      if (debounceTimerRef.current !== null) {
        window.clearTimeout(debounceTimerRef.current)
        debounceTimerRef.current = null
      }
      const privateChanged = group !== 'all' || committedSearch !== ''
      const urlChanged = channel !== 'all' || status !== 'all' || page !== 1

      onDetailDirtyChange(false)
      setSearchInput('')
      committedSearchRef.current = ''
      setCommittedSearch('')
      setGroup('all')
      if (privateChanged) {
        setFilterRevision((rev) => rev + 1)
      }
      handleClearSelection()
      handleCloseDetail()

      if (urlChanged) {
        void unsavedGuard.runWithoutGuard(() =>
          runCoordinatedUrlUpdate(
            buildAccountsSearch({
              channel: 'all',
              status: 'all',
              page: 1,
              pageSize,
            }),
          ),
        )
      }
    })
  }

  const refreshAfterMutation = useCallback(async () => {
    await queryClient.invalidateQueries({ queryKey: ['accounts'] })
    await queryClient.invalidateQueries({
      queryKey: ['account-groups-catalog'],
    })
    await queryClient.invalidateQueries({ queryKey: ['overview'] })
  }, [queryClient])

  // 409 冲突刷新专用严格重拉：仅当活跃账号查询真实重拉成功时才 resolve，失败显式抛错以保留冲突态
  const refreshAfterConflict = useCallback(async () => {
    await queryClient.refetchQueries(
      { queryKey: accountsQueryKeyRef.current, type: 'active' },
      { throwOnError: true },
    )
    await Promise.allSettled([
      queryClient.invalidateQueries({ queryKey: ['account-groups-catalog'] }),
      queryClient.invalidateQueries({ queryKey: ['overview'] }),
    ])
  }, [queryClient])

  // C02 共享多批次作业缓存与单一可见性感知轮询器（终态合并静默刷新当前台账）
  const accountJobs = useAdminAccountJobs({
    autoLoad: hasAccountJobs,
    onAnyJobFinished: () => {
      void refreshAfterMutation()
    },
  })

  const handleOpenJobsDrawer = useCallback(
    (operationId?: string) => {
      if (operationId) {
        setSelectedJobId(operationId)
        accountJobs.markRead(operationId)
      } else if (!selectedJobId && accountJobs.operations.length > 0) {
        setSelectedJobId(accountJobs.operations[0]!.operationId)
      }
      setJobsDrawerOpen(true)
    },
    [accountJobs, selectedJobId, setJobsDrawerOpen],
  )

  // ---------------------------------------------------------------------------
  // C02 统一三范围（filter / ids / single）× 六动作（probe / refresh / enable / disable / group / delete）
  // 预览 → 分组选择 → 确认 → 异步并行提交（零全局忙锁，支持多批次并发提交）
  // ---------------------------------------------------------------------------

  const runAccountJobPreview = useCallback(
    async (
      action: AccountJobAction,
      scope: AccountJobScope,
      scopeLabel: string,
      params?: AccountJobParams,
      groupDisplayName?: string,
    ) => {
      if (typeof dataSource.previewAccountJob !== 'function') return
      previewAbortRef.current?.abort()
      const controller = new AbortController()
      previewAbortRef.current = controller

      const startEpoch = sessionEpochRef.current
      const freshIdemKey = createClientJobIdempotencyKey(action)

      setJobPreviewState({
        epoch: startEpoch,
        action,
        scope,
        scopeLabel,
        params,
        groupDisplayName,
        loading: true,
        preview: null,
        previewError: null,
        idempotencyKey: freshIdemKey,
        submitError: null,
        scopeChanged: false,
        idempotencyConflict: false,
        outcomeUnknown: false,
        submitting: false,
      })

      try {
        const previewRes = await dataSource.previewAccountJob(
          {
            action,
            scope,
            ...(params ? { params } : {}),
          },
          controller.signal,
        )
        if (
          controller.signal.aborted ||
          !mountedRef.current ||
          sessionEpochRef.current !== startEpoch
        ) {
          return
        }
        setJobPreviewState((prev) => {
          if (
            !prev ||
            prev.epoch !== startEpoch ||
            prev.idempotencyKey !== freshIdemKey
          ) {
            return prev
          }
          return {
            ...prev,
            loading: false,
            preview: previewRes,
            previewError: null,
          }
        })
      } catch (err) {
        if (
          controller.signal.aborted ||
          isAbortError(err) ||
          !mountedRef.current ||
          sessionEpochRef.current !== startEpoch
        ) {
          return
        }
        setJobPreviewState((prev) => {
          if (
            !prev ||
            prev.epoch !== startEpoch ||
            prev.idempotencyKey !== freshIdemKey
          ) {
            return prev
          }
          return {
            ...prev,
            loading: false,
            preview: null,
            previewError: resolveSafeMutationErrorMessage(
              err,
              '预览作业影响范围失败，请稍后重试。',
            ),
          }
        })
      } finally {
        if (previewAbortRef.current === controller) {
          previewAbortRef.current = null
        }
      }
    },
    [dataSource],
  )

  const handleRequestAccountJob = useCallback(
    (
      action: AccountJobAction,
      scope: AccountJobScope,
      scopeLabel: string,
    ) => {
      if (!hasAccountJobs) return
      if (scope.kind === 'ids' && scope.accountIds.length === 0) {
        toast.warning('当前页未勾选任何账号，无法提交批量作业。')
        return
      }
      if (action === 'group') {
        setJobGroupPickerState({
          epoch: sessionEpochRef.current,
          scope,
          scopeLabel,
        })
        return
      }
      void runAccountJobPreview(action, scope, scopeLabel)
    },
    [hasAccountJobs, runAccountJobPreview],
  )

  // Scope 1 筛选动作触发前：若存在 200ms 防抖窗口内尚未提交的关键词，先取消防抖、校验非凭据并同步对齐
  const alignPendingSearchBeforeFilterScope = useCallback((): {
    ok: boolean
    keyword: string
  } => {
    const pendingKeyword = searchInput.trim()
    if (pendingKeyword !== committedSearchRef.current) {
      if (debounceTimerRef.current !== null) {
        window.clearTimeout(debounceTimerRef.current)
        debounceTimerRef.current = null
      }
      if (
        pendingKeyword.length > 0 &&
        looksLikeCredentialString(pendingKeyword)
      ) {
        toast.error(
          '不支持使用凭据原文作为筛选关键词，请改用账号邮箱、ID 或分组。',
        )
        return { ok: false, keyword: '' }
      }
      commitSearchValue(pendingKeyword)
    } else if (
      pendingKeyword.length > 0 &&
      looksLikeCredentialString(pendingKeyword)
    ) {
      toast.error(
        '不支持使用凭据原文作为筛选关键词，请改用账号邮箱、ID 或分组。',
      )
      return { ok: false, keyword: '' }
    }
    return { ok: true, keyword: pendingKeyword }
  }, [searchInput, commitSearchValue])

  const handleRequestFilterJob = useCallback(
    (action: AccountJobAction) => {
      const aligned = alignPendingSearchBeforeFilterScope()
      if (!aligned.ok) return
      const effectiveKeyword = aligned.keyword

      const filterPayload: AccountJobScopeFilter = {
        statusMode: 'effective',
      }
      if (channel !== 'all') filterPayload.channel = channel
      if (status !== 'all') filterPayload.status = status
      if (group !== 'all') filterPayload.groupId = group
      if (effectiveKeyword.length > 0) {
        filterPayload.keyword = effectiveKeyword
      }

      const scopeLabel =
        channel === 'all' &&
        status === 'all' &&
        group === 'all' &&
        effectiveKeyword.length === 0
          ? '按当前筛选（全池账号）'
          : '按当前筛选全部账号'

      handleRequestAccountJob(
        action,
        { kind: 'filter', filter: filterPayload },
        scopeLabel,
      )
    },
    [
      alignPendingSearchBeforeFilterScope,
      channel,
      status,
      group,
      handleRequestAccountJob,
    ],
  )

  const handleRequestIdsJob = useCallback(
    (action: AccountJobAction, targetItems: readonly AccountRecord[]) => {
      const accountIds = targetItems.map((item) => item.id)
      handleRequestAccountJob(
        action,
        { kind: 'ids', accountIds },
        `当前页已选 ${accountIds.length} 个账号`,
      )
    },
    [handleRequestAccountJob],
  )

  const handleRequestSingleJob = useCallback(
    (action: AccountJobAction, item: AccountRecord) => {
      handleRequestAccountJob(
        action,
        { kind: 'single', accountId: item.id },
        `单个账号（${item.identifier}）`,
      )
    },
    [handleRequestAccountJob],
  )

  const handleConfirmAccountJobSubmit = useCallback(async () => {
    if (
      !jobPreview ||
      jobPreview.loading ||
      !jobPreview.preview ||
      jobPreview.submitting ||
      jobPreview.scopeChanged ||
      jobPreview.idempotencyConflict ||
      typeof dataSource.submitAccountJob !== 'function'
    ) {
      return
    }
    const current = jobPreview
    const preview = current.preview
    if (!preview || preview.matchedCount === 0 || preview.eligibleCount === 0) {
      return
    }

    const startEpoch = sessionEpochRef.current
    const requiresPhrase =
      current.action === 'delete' &&
      (preview.requiresConfirmPhrase ||
        (current.scope.kind === 'filter' &&
          (preview.isUnfilteredAllPool ||
            isChannelOnlyFilterScope(current.scope.filter))))

    const submitParams: AccountJobParams | undefined =
      current.action === 'delete'
        ? {
            confirmDelete: true,
            ...(requiresPhrase ? { confirmPhrase: 'DELETE' } : {}),
          }
        : current.params

    setJobPreviewState((prev) =>
      prev && prev.idempotencyKey === current.idempotencyKey
        ? { ...prev, submitting: true, submitError: null, outcomeUnknown: false }
        : prev,
    )

    try {
      const result = await dataSource.submitAccountJob({
        action: current.action,
        scope: current.scope,
        ...(submitParams ? { params: submitParams } : {}),
        previewDigest: preview.previewDigest,
        expectedGeneration: preview.accountsGeneration,
        idempotencyKey: current.idempotencyKey,
      })

      if (!mountedRef.current || sessionEpochRef.current !== startEpoch) {
        return
      }

      setJobPreviewState(null)
      accountJobs.trackOperation(result.operation)

      if (current.scope.kind === 'ids' && current.action === 'delete') {
        handleClearSelection()
      }
      if (
        current.scope.kind === 'single' &&
        current.action === 'delete' &&
        effectiveDetailId === current.scope.accountId
      ) {
        handleCloseDetail()
      }

      const actionLabel = formatAdminActionLabel(current.action)
      toast.success(
        result.idempotentReplay
          ? `已复用同意图批次：${actionLabel}`
          : `已提交批量作业：${actionLabel}`,
        {
          action: {
            label: '查看进度',
            onClick: () => handleOpenJobsDrawer(result.operation.operationId),
          },
        },
      )
    } catch (err) {
      if (!mountedRef.current || sessionEpochRef.current !== startEpoch) {
        return
      }
      const isScopeChanged =
        err instanceof ConsoleServiceError && err.code === 'scope_changed'
      const isIdempotencyConflict =
        err instanceof ConsoleServiceError &&
        err.code === 'idempotency_conflict'
      const isUnknown = isUnknownOutcomeError(err)
      const safeMsg = isScopeChanged
        ? '目标范围自预览后已发生变化（账号数据已被更新），请重新预览核对最新范围后再提交。'
        : isIdempotencyConflict
          ? '幂等键冲突（409）：当前请求键已关联其他载荷，已禁用原键重试；请点击「重新预览」生成新请求键后再提交。'
          : isUnknown
            ? '提交请求超时或连接中断，无法确认服务端是否已受理；请先打开作业抽屉刷新核查，切勿重复提交。'
            : resolveSafeMutationErrorMessage(
                err,
                '提交批量作业失败，请核对条件后重试。',
              )

      setJobPreviewState((prev) =>
        prev && prev.idempotencyKey === current.idempotencyKey
          ? {
              ...prev,
              submitting: false,
              scopeChanged: isScopeChanged,
              idempotencyConflict: isIdempotencyConflict,
              outcomeUnknown: isUnknown,
              submitError: safeMsg,
            }
          : prev,
      )
      if (isUnknown) {
        void accountJobs.refreshNow()
      }
    }
  }, [
    jobPreview,
    dataSource,
    accountJobs,
    handleClearSelection,
    effectiveDetailId,
    handleCloseDetail,
    handleOpenJobsDrawer,
  ])

  const handleManualRefresh = async () => {
    if (isFetching) return
    const result = await accountsQuery.refetch()
    if (!result.data) return
    const presentIds = new Set(result.data.items.map((item) => item.id))
    setDetailTarget((prev) =>
      prev.id && !presentIds.has(prev.id)
        ? {
            id: null,
            revision: prev.revision,
            scopeKey: prev.scopeKey,
            initialTab: 'overview',
          }
        : prev,
    )
  }

  // 行内快捷运维动作（按账号 ID 隔离局部忙态，绝不锁死其他行或并发作业）
  const handleRowToggleStatus = useCallback(
    async (item: AccountRecord) => {
      if (
        busyAccountIds.has(item.id) ||
        typeof dataSource.updateAccount !== 'function'
      ) {
        return
      }
      const nextDisabled = item.status !== 'disabled'
      setBusyAccountIds((prev) => {
        const next = new Set(prev)
        next.add(item.id)
        return next
      })
      try {
        await dataSource.updateAccount({
          accountId: item.id,
          status: nextDisabled ? '禁用' : '正常',
          ...(data?.generation !== undefined
            ? { expectedGeneration: data.generation }
            : {}),
        })
        toast.success(nextDisabled ? '已禁用该账号' : '已启用该账号')
        await refreshAfterMutation()
      } catch (err) {
        toast.error(
          resolveSafeMutationErrorMessage(
            err,
            nextDisabled ? '禁用账号失败，请重试。' : '启用账号失败，请重试。',
          ),
        )
      } finally {
        if (mountedRef.current) {
          setBusyAccountIds((prev) => {
            if (!prev.has(item.id)) return prev
            const next = new Set(prev)
            next.delete(item.id)
            return next
          })
        }
      }
    },
    [busyAccountIds, data?.generation, dataSource, refreshAfterMutation],
  )

  const handleRowClearCooldown = useCallback(
    async (item: AccountRecord) => {
      if (
        busyAccountIds.has(item.id) ||
        typeof dataSource.clearAccountCooldown !== 'function'
      ) {
        return
      }
      setBusyAccountIds((prev) => {
        const next = new Set(prev)
        next.add(item.id)
        return next
      })
      try {
        const res = await dataSource.clearAccountCooldown(item.id)
        if (res.cleared) {
          toast.success('已解除账号冷却与待验证暂停状态')
        } else {
          toast.info('该账号当前无生效冷却或暂停状态，无需变更')
        }
        await refreshAfterMutation()
      } catch (err) {
        toast.error(
          resolveSafeMutationErrorMessage(err, '解除冷却失败，请稍后重试。'),
        )
      } finally {
        if (mountedRef.current) {
          setBusyAccountIds((prev) => {
            if (!prev.has(item.id)) return prev
            const next = new Set(prev)
            next.delete(item.id)
            return next
          })
        }
      }
    },
    [busyAccountIds, dataSource, refreshAfterMutation],
  )

  const handleConfirmRowAction = useCallback(async () => {
    if (!rowConfirm || rowActionBusy) return
    const { kind, item } = rowConfirm
    setRowActionBusy(true)
    try {
      if (kind === 'refresh') {
        if (typeof dataSource.refreshAccounts !== 'function') return
        const res = await dataSource.refreshAccounts({ accountId: item.id })
        setRowConfirm(null)
        const summary = `更新 ${res.updated} · 跳过 ${res.skipped} · 冲突 ${res.conflict} · 失效 ${res.invalidated} · 临时错误 ${res.temporaryError}`
        if (res.invalidated > 0 || res.temporaryError > 0 || res.conflict > 0) {
          toast.warning(`授权凭据刷新存在异常：${summary}`)
        } else {
          toast.success(`授权凭据刷新完成：${summary}`)
        }
        await refreshAfterMutation()
        return
      }
      if (typeof dataSource.deleteAccounts !== 'function') return
      const res = await dataSource.deleteAccounts({ accountIds: [item.id] })
      setRowConfirm(null)
      toast.success(`已删除账号（移除 ${res.removed} 条）`)
      if (effectiveDetailId === item.id) {
        handleCloseDetail()
      }
      await refreshAfterMutation()
    } catch (err) {
      setRowConfirm(null)
      toast.error(
        resolveSafeMutationErrorMessage(
          err,
          kind === 'refresh'
            ? '刷新授权凭据失败，请稍后重试。'
            : '删除账号失败，请稍后重试。',
        ),
      )
    } finally {
      if (mountedRef.current) setRowActionBusy(false)
    }
  }, [
    dataSource,
    effectiveDetailId,
    handleCloseDetail,
    refreshAfterMutation,
    rowActionBusy,
    rowConfirm,
    setRowConfirm,
  ])

  const handlePageSizeChange = (nextSizeNum: number) => {
    const nextSize = parseAccountsPageSize(nextSizeNum) ?? 20
    if (nextSize === pageSize && page === 1) return
    unsavedGuard.requestGuardedAction(() => {
      onDetailDirtyChange(false)
      writeAccountsPageSizePreference(nextSize)
      handleClearSelection()
      handleCloseDetail()
      void unsavedGuard.runWithoutGuard(() =>
        onUpdateUrlSearch(
          buildAccountsSearch({
            channel,
            status,
            page: 1,
            pageSize: nextSize,
          }),
        ),
      )
    })
  }

  const handlePageChange = (nextPage: number) => {
    if (!data) return
    const safeNext = Math.min(
      Math.max(1, nextPage),
      Math.max(1, data.totalPages),
    )
    if (safeNext === page) return
    unsavedGuard.requestGuardedAction(() => {
      onDetailDirtyChange(false)
      handleClearSelection()
      handleCloseDetail()
      void unsavedGuard.runWithoutGuard(() =>
        onUpdateUrlSearch(
          buildAccountsSearch({
            channel,
            status,
            page: safeNext,
            pageSize,
          }),
        ),
      )
    })
  }

  // ---------------------------------------------------------------------------
  // 9. F2 串行批处理执行器（导入 20 条/批、顶栏删除 50 条/批）
  // ---------------------------------------------------------------------------

  const executeSerialImportChunks = useCallback(
    async (
      chunks: readonly (readonly AccountCreateItemInput[])[],
      meta: { title: string; scopeLabel: string; refresh: boolean },
    ) => {
      if (
        batchRunningRef.current ||
        chunks.length === 0 ||
        !mountedRef.current ||
        !authenticatedRef.current ||
        typeof dataSource.createAccounts !== 'function'
      ) {
        return
      }
      const total = chunks.reduce((sum, c) => sum + c.length, 0)
      const startEpoch = sessionEpochRef.current
      batchRunningRef.current = true
      batchStopRequestedRef.current = false

      const isBatchStale = () => {
        if (!mountedRef.current) return true
        const live = auth.getSession()
        return (
          !live.authenticated ||
          live.sessionEpoch !== startEpoch ||
          !authenticatedRef.current ||
          sessionEpochRef.current !== startEpoch
        )
      }

      const updateEpochBatchProgress = (
        updater: (
          prev: BatchProgressState<BatchRetryPayload>,
        ) => BatchProgressState<BatchRetryPayload>,
      ) => {
        if (isBatchStale()) return
        setBatchProgressState((prev) => {
          if (!prev || prev.epoch !== startEpoch) return prev
          return { epoch: startEpoch, state: updater(prev.state) }
        })
      }

      let processed = 0
      let added = 0
      let skipped = 0
      let refreshed = 0
      let refreshDeferred = false
      const failedBatches: BatchFailureEntry<BatchRetryPayload>[] = []
      const itemErrors: string[] = []
      let unknownCount = 0
      let unknownBatchIndex: number | null = null
      let unknownMessage: string | null = null
      let stopped = false

      setBatchProgressState({
        epoch: startEpoch,
        state: {
          kind: 'import',
          title: meta.title,
          scopeLabel: meta.scopeLabel,
          batchSize: IMPORT_BATCH_SIZE,
          total,
          processed: 0,
          added: 0,
          skipped: 0,
          refreshed: 0,
          refreshDeferred: false,
          removed: 0,
          failedBatches: [],
          itemErrors: [],
          unknownCount: 0,
          unknownBatchIndex: null,
          unknownMessage: null,
          unattempted: 0,
          running: true,
          stopRequested: false,
          stopped: false,
          done: false,
          minimized: false,
        },
      })

      try {
        for (let idx = 0; idx < chunks.length; idx += 1) {
          if (batchStopRequestedRef.current || isBatchStale()) {
            stopped = true
            break
          }

          const batchItems = [...chunks[idx]!]
          const batchIndex = idx + 1

          try {
            const res = await dataSource.createAccounts({
              accounts: batchItems,
              tokens: [],
              refresh: meta.refresh,
              returnItems: false,
            })
            if (isBatchStale()) {
              stopped = true
              break
            }
            added += res.added
            skipped += res.skipped
            refreshed += res.refreshed
            if (res.refreshDeferred) refreshDeferred = true
            if (res.errors.length > 0) {
              itemErrors.push(...sanitizeServerErrors(res.errors))
            }
            processed = Math.min(total, processed + batchItems.length)
            updateEpochBatchProgress((prev) => ({
              ...prev,
              processed,
              added,
              skipped,
              refreshed,
              refreshDeferred,
              itemErrors: [...itemErrors],
            }))
          } catch (err) {
            // 会话切换、登出、卸载或请求中止绝不将含凭据的 batchItems 压入 failedBatches
            if (isAbortError(err) || isBatchStale()) {
              stopped = true
              break
            }
            processed = Math.min(total, processed + batchItems.length)
            const safeReason = resolveSafeMutationErrorMessage(
              err,
              '本批次导入失败，请核对数据后重试。',
            )
            if (isUnknownOutcomeError(err)) {
              unknownCount = batchItems.length
              unknownBatchIndex = batchIndex
              unknownMessage = safeReason
              const remaining = Math.max(0, total - processed)
              updateEpochBatchProgress((prev) => ({
                ...prev,
                processed,
                unknownCount,
                unknownBatchIndex,
                unknownMessage,
                unattempted: remaining,
              }))
              // 严禁在超时/结果未知后继续或自动重放
              break
            }

            failedBatches.push({
              batchIndex,
              itemCount: batchItems.length,
              reason: safeReason,
              isConflict: isConflictError(err),
              payload: {
                kind: 'import',
                refresh: meta.refresh,
                items: batchItems,
              },
            })
            updateEpochBatchProgress((prev) => ({
              ...prev,
              processed,
              failedBatches: [...failedBatches],
            }))
          }
        }
      } finally {
        const unattempted = Math.max(0, total - processed)
        batchRunningRef.current = false
        if (isBatchStale()) {
          if (mountedRef.current) {
            setBatchProgressState((prev) =>
              prev && prev.epoch === startEpoch ? null : prev,
            )
          }
        } else {
          updateEpochBatchProgress((prev) => ({
            ...prev,
            processed,
            added,
            skipped,
            refreshed,
            refreshDeferred,
            failedBatches: [...failedBatches],
            itemErrors: [...itemErrors],
            unknownCount,
            unknownBatchIndex,
            unknownMessage,
            unattempted,
            stopped: stopped && unattempted > 0,
            running: false,
            done: true,
          }))
          await refreshAfterMutation()
        }
      }
    },
    [auth, dataSource, refreshAfterMutation],
  )

  const executeSerialDeleteChunks = useCallback(
    async (
      chunks: readonly (readonly string[])[],
      meta: { title: string; scopeLabel: string },
    ) => {
      if (
        batchRunningRef.current ||
        chunks.length === 0 ||
        !mountedRef.current ||
        !authenticatedRef.current ||
        typeof dataSource.deleteAccounts !== 'function'
      ) {
        return
      }
      const total = chunks.reduce((sum, c) => sum + c.length, 0)
      const startEpoch = sessionEpochRef.current
      batchRunningRef.current = true
      batchStopRequestedRef.current = false

      const isBatchStale = () => {
        if (!mountedRef.current) return true
        const live = auth.getSession()
        return (
          !live.authenticated ||
          live.sessionEpoch !== startEpoch ||
          !authenticatedRef.current ||
          sessionEpochRef.current !== startEpoch
        )
      }

      const updateEpochBatchProgress = (
        updater: (
          prev: BatchProgressState<BatchRetryPayload>,
        ) => BatchProgressState<BatchRetryPayload>,
      ) => {
        if (isBatchStale()) return
        setBatchProgressState((prev) => {
          if (!prev || prev.epoch !== startEpoch) return prev
          return { epoch: startEpoch, state: updater(prev.state) }
        })
      }

      let processed = 0
      let removed = 0
      const failedBatches: BatchFailureEntry<BatchRetryPayload>[] = []
      let unknownCount = 0
      let unknownBatchIndex: number | null = null
      let unknownMessage: string | null = null
      let stopped = false

      setBatchProgressState({
        epoch: startEpoch,
        state: {
          kind: 'delete',
          title: meta.title,
          scopeLabel: meta.scopeLabel,
          batchSize: DELETE_BATCH_SIZE,
          total,
          processed: 0,
          added: 0,
          skipped: 0,
          refreshed: 0,
          refreshDeferred: false,
          removed: 0,
          failedBatches: [],
          itemErrors: [],
          unknownCount: 0,
          unknownBatchIndex: null,
          unknownMessage: null,
          unattempted: 0,
          running: true,
          stopRequested: false,
          stopped: false,
          done: false,
          minimized: false,
        },
      })

      try {
        for (let idx = 0; idx < chunks.length; idx += 1) {
          if (batchStopRequestedRef.current || isBatchStale()) {
            stopped = true
            break
          }

          const batchIds = [...chunks[idx]!]
          const batchIndex = idx + 1

          try {
            const res = await dataSource.deleteAccounts({
              accountIds: batchIds,
            })
            if (isBatchStale()) {
              stopped = true
              break
            }
            removed += res.removed
            processed = Math.min(total, processed + batchIds.length)
            updateEpochBatchProgress((prev) => ({
              ...prev,
              processed,
              removed,
            }))
          } catch (err) {
            // 会话切换、登出、卸载或请求中止绝不压入 failedBatches 或回写过期状态
            if (isAbortError(err) || isBatchStale()) {
              stopped = true
              break
            }
            processed = Math.min(total, processed + batchIds.length)
            const safeReason = resolveSafeMutationErrorMessage(
              err,
              '本批次删除失败，请刷新列表后核对。',
            )
            if (isUnknownOutcomeError(err)) {
              unknownCount = batchIds.length
              unknownBatchIndex = batchIndex
              unknownMessage = safeReason
              const remaining = Math.max(0, total - processed)
              updateEpochBatchProgress((prev) => ({
                ...prev,
                processed,
                unknownCount,
                unknownBatchIndex,
                unknownMessage,
                unattempted: remaining,
              }))
              // 遇超时/结果未知立即停止后续批次，绝不自动重放
              break
            }

            failedBatches.push({
              batchIndex,
              itemCount: batchIds.length,
              reason: safeReason,
              isConflict: isConflictError(err),
              payload: {
                kind: 'delete',
                accountIds: batchIds,
              },
            })
            updateEpochBatchProgress((prev) => ({
              ...prev,
              processed,
              failedBatches: [...failedBatches],
            }))
          }
        }
      } finally {
        const unattempted = Math.max(0, total - processed)
        batchRunningRef.current = false
        if (isBatchStale()) {
          if (mountedRef.current) {
            setBatchProgressState((prev) =>
              prev && prev.epoch === startEpoch ? null : prev,
            )
          }
        } else {
          updateEpochBatchProgress((prev) => ({
            ...prev,
            processed,
            removed,
            failedBatches: [...failedBatches],
            unknownCount,
            unknownBatchIndex,
            unknownMessage,
            unattempted,
            stopped: stopped && unattempted > 0,
            running: false,
            done: true,
          }))
          handleClearSelection()
          await refreshAfterMutation()
        }
      }
    },
    [auth, dataSource, handleClearSelection, refreshAfterMutation],
  )

  const handleStartBatchImport = useCallback(
    (payload: ImportStartPayload) => {
      if (payload.items.length === 0) return
      const chunks = chunkArray(payload.items, IMPORT_BATCH_SIZE)
      void executeSerialImportChunks(chunks, {
        title: payload.title,
        scopeLabel: payload.scopeLabel,
        refresh: payload.refresh,
      })
    },
    [executeSerialImportChunks],
  )

  const handleRetryFailedBatches = useCallback(() => {
    if (!batchProgress || batchProgress.running || batchProgress.failedBatches.length === 0) {
      return
    }
    if (batchProgress.kind === 'import') {
      const retryChunks: AccountCreateItemInput[][] = []
      let refresh = true
      for (const entry of batchProgress.failedBatches) {
        if (entry.payload.kind === 'import') {
          refresh = entry.payload.refresh
          retryChunks.push(entry.payload.items)
        }
      }
      if (retryChunks.length === 0) return
      void executeSerialImportChunks(retryChunks, {
        title: `重试失败批次 · ${batchProgress.title}`,
        scopeLabel: batchProgress.scopeLabel,
        refresh,
      })
      return
    }

    const retryDeleteChunks: string[][] = []
    for (const entry of batchProgress.failedBatches) {
      if (entry.payload.kind === 'delete') {
        retryDeleteChunks.push(entry.payload.accountIds)
      }
    }
    if (retryDeleteChunks.length === 0) return
    void executeSerialDeleteChunks(retryDeleteChunks, {
      title: `重试失败批次 · ${batchProgress.title}`,
      scopeLabel: batchProgress.scopeLabel,
    })
  }, [batchProgress, executeSerialImportChunks, executeSerialDeleteChunks])

  // ---------------------------------------------------------------------------
  // 10. 顶栏全局探活 & 范围删除确认流
  // ---------------------------------------------------------------------------

  const hasActiveFilters =
    channel !== 'all' ||
    status !== 'all' ||
    group !== 'all' ||
    committedSearch !== ''

  const handleRequestGlobalProbe = (scope: GlobalProbeScope) => {
    if (typeof dataSource.probeAccounts !== 'function') return
    if (scope === 'all') {
      if (!data || data.summaryDegraded) {
        setProbeConfirm({
          scope: 'all',
          scopeLabel: '全池账号（ChatGPT / Vivify / igly）',
          sourceType: 'all',
          countDisplay: !data
            ? '暂未知（列表未加载）'
            : '暂不可用（汇总降级）',
          blockedReason:
            '当前全池汇总暂不可用，无法确认待探活账号数量；请先刷新汇总后再发起探活。',
        })
        return
      }
      if (data.totalAll <= 0) {
        setProbeConfirm({
          scope: 'all',
          scopeLabel: '全池账号（ChatGPT / Vivify / igly）',
          sourceType: 'all',
          countDisplay: '0 个账号',
          blockedReason: '当前全池暂无可用账号，无需发起探活。',
        })
        return
      }
      setProbeConfirm({
        scope: 'all',
        scopeLabel: '全池账号（ChatGPT / Vivify / igly）',
        sourceType: 'all',
        countDisplay: `${data.totalAll} 个账号`,
        blockedReason: null,
      })
      return
    }
    if (channel === 'all') {
      return
    }
    const chLabel = formatChannelLabel(channel)
    if (!data || data.summaryDegraded || data.channelTotal === null) {
      setProbeConfirm({
        scope: 'channel',
        scopeLabel: `${chLabel} 渠道全部账号`,
        sourceType: channel,
        countDisplay: '暂不可用（渠道汇总降级）',
        blockedReason:
          '当前渠道汇总暂不可用，无法确认待探活账号数量；请先刷新汇总后再发起探活。',
      })
      return
    }
    if (data.channelTotal <= 0) {
      setProbeConfirm({
        scope: 'channel',
        scopeLabel: `${chLabel} 渠道全部账号`,
        sourceType: channel,
        countDisplay: '0 个账号',
        blockedReason: `${chLabel} 渠道下暂无可用账号，无需发起探活。`,
      })
      return
    }
    setProbeConfirm({
      scope: 'channel',
      scopeLabel: `${chLabel} 渠道全部账号`,
      sourceType: channel,
      countDisplay: `${data.channelTotal} 个账号`,
      blockedReason: null,
    })
  }

  const handleConfirmGlobalProbe = async () => {
    if (
      !probeConfirm ||
      probeConfirm.blockedReason !== null ||
      probeRunning ||
      typeof dataSource.probeAccounts !== 'function'
    ) {
      return
    }
    const target = probeConfirm
    const startEpoch = sessionEpochRef.current
    setProbeRunning(true)
    try {
      const result = await dataSource.probeAccounts({
        sourceType: target.sourceType,
      })
      if (!mountedRef.current || sessionEpochRef.current !== startEpoch) return
      setProbeConfirm(null)
      setProbeOutcome({
        scopeLabel: target.scopeLabel,
        result,
      })
      await refreshAfterMutation()
    } catch (err) {
      if (!mountedRef.current || sessionEpochRef.current !== startEpoch) return
      setProbeConfirm(null)
      toast.error(
        resolveSafeMutationErrorMessage(
          err,
          '账号额度探活请求失败，请稍后重试。',
        ),
      )
    } finally {
      if (mountedRef.current) {
        setProbeRunning(false)
      }
    }
  }

  const handleRequestGlobalDelete = async (scope: GlobalDeleteScope) => {
    if (
      fetchingDeleteIds ||
      batchRunningRef.current ||
      typeof dataSource.deleteAccounts !== 'function'
    ) {
      return
    }

    if (scope === 'selected') {
      if (selection.selectedList.length === 0) {
        toast.warning('当前页未勾选任何账号，无法执行所选删除。')
        return
      }
      const frozenIds = [...selection.selectedList]
      const sig = buildDeleteScopeSignature('selected', {
        sessionEpoch: session.sessionEpoch,
        channel,
        status,
        group,
        committedSearch,
        selectedIds: frozenIds,
      })
      setDeleteConfirm({
        scope: 'selected',
        scopeLabel: '当前页已勾选账号',
        accountIds: frozenIds,
        total: frozenIds.length,
        asOf: data?.snapshotAt ?? null,
        snapshotSig: sig,
        requiresPhrase: false,
        equivalentToAll: false,
        equivalentToChannel: false,
      })
      return
    }

    if (scope === 'channel' && channel === 'all') {
      toast.warning('请先选择具体渠道后再按渠道删除。')
      return
    }

    if (typeof dataSource.fetchOpaqueAccountIds !== 'function') {
      toast.error('当前数据源不支持按范围获取稳定不透明账号 ID 集合。')
      return
    }

    let effectiveSearchForDelete = committedSearch
    if (scope === 'filter') {
      const aligned = alignPendingSearchBeforeFilterScope()
      if (!aligned.ok) return
      effectiveSearchForDelete = aligned.keyword
    }

    const sigAtFetch = buildDeleteScopeSignature(scope, {
      sessionEpoch: session.sessionEpoch,
      channel,
      status,
      group,
      committedSearch: effectiveSearchForDelete,
      selectedIds: selection.selectedList,
    })

    setFetchingDeleteIds(true)
    try {
      const query =
        scope === 'filter'
          ? {
              channel,
              status,
              group,
              search: effectiveSearchForDelete,
            }
          : scope === 'channel'
            ? { channel }
            : {}

      const fetched = await dataSource.fetchOpaqueAccountIds(query)
      if (!mountedRef.current || !authenticatedRef.current) {
        return
      }

      // 校验条件与会话在拉取期间是否已变动（全部使用最新 ref 校对，防止闭包读旧值）
      const latestSig = buildDeleteScopeSignature(scope, {
        sessionEpoch: sessionEpochRef.current,
        channel: urlStateRef.current.channel,
        status: urlStateRef.current.status,
        group: groupRef.current,
        committedSearch: committedSearchRef.current,
        selectedIds: selectedListRef.current,
      })
      if (latestSig !== sigAtFetch) {
        toast.warning('筛选条件或会话已变更，已丢弃旧的目标集合，请重新操作。')
        return
      }

      if (fetched.total === 0 || fetched.accountIds.length === 0) {
        toast.info('目标范围内没有符合条件的账号，无需删除。')
        return
      }

      const hasEffectiveFilters =
        channel !== 'all' ||
        status !== 'all' ||
        group !== 'all' ||
        effectiveSearchForDelete !== ''
      const equivalentToAll = scope === 'filter' && !hasEffectiveFilters
      const equivalentToChannel =
        scope === 'filter' &&
        channel !== 'all' &&
        status === 'all' &&
        group === 'all' &&
        effectiveSearchForDelete === ''
      const requiresPhrase =
        scope === 'channel' ||
        scope === 'all' ||
        equivalentToAll ||
        equivalentToChannel
      const channelDisplayName =
        channel !== 'all' ? formatChannelLabel(channel) : ''
      const scopeLabel =
        scope === 'all'
          ? '全池全部账号'
          : scope === 'channel'
            ? `${channelDisplayName} 渠道全部账号（忽略附加筛选）`
            : equivalentToAll
              ? '当前筛选（未设任何条件，实际覆盖全池）'
              : equivalentToChannel
                ? `当前筛选（仅限定 ${channelDisplayName} 渠道，等价删除该渠道全部账号）`
                : '当前筛选命中的全部跨页账号'

      setDeleteConfirm({
        scope,
        scopeLabel,
        accountIds: [...fetched.accountIds],
        total: fetched.total,
        asOf: fetched.asOf,
        snapshotSig: sigAtFetch,
        requiresPhrase,
        equivalentToAll,
        equivalentToChannel,
      })
    } catch (err) {
      if (!mountedRef.current || isAbortError(err)) return
      toast.error(
        resolveSafeMutationErrorMessage(
          err,
          '拉取待删除账号稳定 ID 集合失败，已中止删除。',
        ),
      )
    } finally {
      if (mountedRef.current) {
        setFetchingDeleteIds(false)
      }
    }
  }

  const currentDeleteConfirmSignature = deleteConfirm
    ? buildDeleteScopeSignature(deleteConfirm.scope, {
        sessionEpoch: session.sessionEpoch,
        channel,
        status,
        group,
        committedSearch,
        selectedIds: selection.selectedList,
      })
    : null
  const isDeleteConfirmStale = Boolean(
    deleteConfirm &&
      currentDeleteConfirmSignature !== deleteConfirm.snapshotSig,
  )

  const handleConfirmGlobalDelete = () => {
    if (!deleteConfirm || isDeleteConfirmStale || deleteConfirm.accountIds.length === 0) {
      return
    }
    const frozen = deleteConfirm
    setDeleteConfirm(null)
    const chunks = chunkArray(frozen.accountIds, DELETE_BATCH_SIZE)
    void executeSerialDeleteChunks(chunks, {
      title: '批量删除账号',
      scopeLabel: frozen.scopeLabel,
    })
  }

  const activeSheetFilterCount =
    (channel !== 'all' ? 1 : 0) +
    (status !== 'all' ? 1 : 0) +
    (group !== 'all' ? 1 : 0)

  const availableGroups = useMemo<AccountGroupOption[]>(() => {
    const base = data?.availableGroups ?? []
    if (group !== 'all' && !base.some((option) => option.id === group)) {
      return [
        {
          id: group,
          name: group === '__ungrouped__' ? '未分组' : group,
        },
        ...base,
      ]
    }
    return base
  }, [data?.availableGroups, group])

  const selectedGroupName = useMemo(() => {
    if (group === 'all') return '全部分组'
    const matched = availableGroups.find((option) => option.id === group)
    if (matched) return matched.name
    return group === '__ungrouped__' ? '未分组' : group
  }, [availableGroups, group])

  const mobileAllChecked: boolean | 'indeterminate' =
    selection.allVisibleSelected
      ? true
      : selection.someVisibleSelected
        ? 'indeterminate'
        : false

  const isValidationError =
    accountsQuery.error instanceof ConsoleServiceError &&
    accountsQuery.error.kind === 'validation'
  const safeErrorMessage = resolveSafeQueryErrorMessage(
    accountsQuery.error,
    committedSearch,
  )

  const isSummaryDegraded = Boolean(
    data && (data.summaryDegraded || data.channelTotal === null),
  )
  const channelTotalDisplay: string | number =
    !data || isSummaryDegraded || data.channelTotal === null
      ? '—'
      : data.channelTotal

  const scopePillText = data
    ? `筛选 ${data.filteredTotal} / 渠道 ${channelTotalDisplay} / 已选 ${effectiveSelectedIds.size}`
    : isInitialError
      ? isValidationError
        ? '筛选条件未通过校验'
        : '范围读取失败'
      : '加载范围中…'

  const scopePillTitle = isSummaryDegraded
    ? '渠道汇总暂不可用，不影响当前列表'
    : undefined

  // DawmUI 独立 28px 竖条只读统计胶囊：仅保留结果集统计（筛选 / 渠道），绝不混入勾选计数
  const statPillItems = useMemo<readonly StatPillItem[]>(() => {
    if (!data) {
      if (isInitialError) {
        return [
          {
            id: 'state',
            label: '状态',
            value: isValidationError ? '筛选条件未通过校验' : '范围读取失败',
            tone: 'err',
          },
        ]
      }
      return [
        {
          id: 'filtered',
          label: '筛选',
          value: undefined,
          tone: 'primary',
        },
        {
          id: 'channel',
          label: '渠道',
          value: undefined,
          tone: 'info',
        },
      ]
    }
    return [
      {
        id: 'filtered',
        label: '筛选',
        value: data.filteredTotal,
        tone: 'primary',
      },
      {
        id: 'channel',
        label: '渠道',
        value: channelTotalDisplay,
        tone: isSummaryDegraded ? 'warn' : 'info',
        title: scopePillTitle,
      },
    ]
  }, [
    data,
    isInitialError,
    isValidationError,
    channelTotalDisplay,
    isSummaryDegraded,
    scopePillTitle,
  ])

  const paginationSummaryText = (() => {
    if (!data) {
      return isInitialError ? '分页暂不可用' : '正在统计分页…'
    }
    if (data.filteredTotal === 0) {
      return '共 0 条'
    }
    if (data.items.length === 0) {
      return `当前页无记录，共 ${data.filteredTotal} 条`
    }
    const start = (data.page - 1) * data.pageSize + 1
    const end = Math.min(data.filteredTotal, start + data.items.length - 1)
    return `第 ${start}–${end} 条，共 ${data.filteredTotal} 条`
  })()

  const currentPage = data?.page ?? page
  // 桌面端始终固定渲染数据表格；手机端（≤640px）自动渲染单列卡片流
  const showTable = !isMobile && !isInitialError
  const isEmpty = Boolean(data) && items.length === 0
  // C02 启用并行作业流后移除全页 globalBusy 冻结；仅本地串行导入/旧回退流保持局部忙态
  const legacySyncBusy =
    !hasAccountJobs && (probeRunning || fetchingDeleteIds || rowActionBusy)
  const globalBusy = legacySyncBusy || Boolean(batchProgress?.running)

  const jobNamedGroups = useMemo(
    () => availableGroups.filter((g) => g.id !== UNGROUPED_OPTION_VALUE),
    [availableGroups],
  )

  const jobPreviewRequiresPhrase = Boolean(
    jobPreview &&
      jobPreview.action === 'delete' &&
      jobPreview.preview &&
      (jobPreview.preview.requiresConfirmPhrase ||
        (jobPreview.scope.kind === 'filter' &&
          (jobPreview.preview.isUnfilteredAllPool ||
            isChannelOnlyFilterScope(jobPreview.scope.filter)))),
  )

  const jobPreviewSummaryItems = useMemo<ConfirmActionSummaryItem[]>(() => {
    if (!jobPreview) return []
    const itemsList: ConfirmActionSummaryItem[] = [
      { label: '作用范围', value: jobPreview.scopeLabel },
    ]
    if (jobPreview.action === 'group' && jobPreview.groupDisplayName) {
      itemsList.push({ label: '目标分组', value: jobPreview.groupDisplayName })
    }
    if (jobPreview.preview) {
      const p = jobPreview.preview
      itemsList.push(
        { label: '范围摘要', value: p.scopeSummary },
        { label: '命中账号数', value: `${p.matchedCount} 个` },
        {
          label: '预计执行数',
          value: `${p.eligibleCount} 个`,
          tone:
            jobPreview.action === 'delete' && p.eligibleCount > 0
              ? 'danger'
              : 'default',
        },
        {
          label: '预计跳过数',
          value: `${p.skippedCount} 个`,
          tone: p.skippedCount > 0 ? 'warning' : 'default',
        },
      )
    }
    return itemsList
  }, [jobPreview])

  const jobPreviewConfirmDisabled = Boolean(
    !jobPreview ||
      jobPreview.loading ||
      Boolean(jobPreview.previewError) ||
      !jobPreview.preview ||
      jobPreview.preview.matchedCount === 0 ||
      jobPreview.preview.eligibleCount === 0 ||
      jobPreview.scopeChanged ||
      jobPreview.idempotencyConflict ||
      jobPreview.outcomeUnknown,
  )

  const [pendingReturnTarget, setPendingReturnTarget] = useState<{
    epoch: number
    channel: AccountChannelFilter
    status: AccountStatusFilter
    group: string
    page: number
    pageSize: AccountsPageSize
  } | null>(null)

  const handleViewAllTaskLogs = useCallback(
    (operationId: string) => {
      if (!onViewOperationInTaskLogs || !canTriggerConsoleHandoff('J05')) {
        return
      }
      const runJump = () => {
        const scrollContainerSelector = isMobile
          ? '[data-slot="app-canvas"]'
          : '[data-slot="table-scroll"]'
        const scrollTop = isMobile
          ? (document.querySelector<HTMLElement>('[data-slot="app-canvas"]')
              ?.scrollTop ??
              listRef.current?.closest('main')?.scrollTop ??
              0)
          : (listRef.current?.scrollTop ?? 0)
        saveConsoleReturnSnapshot(
          '/accounts',
          {
            filters: {
              channel: urlStateRef.current.channel,
              status: urlStateRef.current.status,
              ...(groupRef.current && groupRef.current !== 'all'
                ? { group: groupRef.current }
                : {}),
            },
            page: urlStateRef.current.page,
            pageSize: urlStateRef.current.pageSize,
            scrollTop,
            scrollContainerSelector,
          },
          { sessionEpoch: sessionEpochRef.current },
        )
        const published = publishConsoleHandoff(
          { flowId: 'J05', operationId },
          { sessionEpoch: sessionEpochRef.current },
        )
        if (!published) return
        setJobsDrawerOpen(false)
        void onViewOperationInTaskLogs(operationId)
      }
      unsavedGuardRef.current.requestGuardedAction(runJump)
    },
    [onViewOperationInTaskLogs, setJobsDrawerOpen, isMobile],
  )

  const canTriggerJ04 =
    Boolean(onViewAccountCalls) && canTriggerConsoleHandoff('J04')

  const handleViewAccountCalls = useCallback(
    (item: AccountRecord) => {
      if (!onViewAccountCalls || !canTriggerConsoleHandoff('J04')) {
        return
      }
      const runJump = () => {
        const scrollContainerSelector = isMobile
          ? '[data-slot="app-canvas"]'
          : '[data-slot="table-scroll"]'
        const scrollTop = isMobile
          ? (document.querySelector<HTMLElement>('[data-slot="app-canvas"]')
              ?.scrollTop ??
              listRef.current?.closest('main')?.scrollTop ??
              0)
          : (listRef.current?.scrollTop ?? 0)
        saveConsoleReturnSnapshot(
          '/accounts',
          {
            filters: {
              channel: urlStateRef.current.channel,
              status: urlStateRef.current.status,
              ...(groupRef.current && groupRef.current !== 'all'
                ? { group: groupRef.current }
                : {}),
            },
            page: urlStateRef.current.page,
            pageSize: urlStateRef.current.pageSize,
            scrollTop,
            scrollContainerSelector,
            focusTargetId: `account-detail-trigger:${item.id}`,
          },
          { sessionEpoch: sessionEpochRef.current },
        )
        // J04 严禁传邮箱或可读标识，仅传递稳定不透明 accountId
        const published = publishConsoleHandoff(
          { flowId: 'J04', accountId: item.id },
          { sessionEpoch: sessionEpochRef.current },
        )
        if (!published) return
        handleCloseDetail()
        void onViewAccountCalls(item.id)
      }
      unsavedGuardRef.current.requestGuardedAction(runJump)
    },
    [onViewAccountCalls, isMobile, handleCloseDetail],
  )

  const activeReturnTarget =
    pendingReturnTarget && pendingReturnTarget.epoch === session.sessionEpoch
      ? pendingReturnTarget
      : null
  const maxAvailablePageForReturn = data ? Math.max(1, data.totalPages) : null
  const returnPageMatched =
    !activeReturnTarget ||
    page === activeReturnTarget.page ||
    (maxAvailablePageForReturn !== null &&
      activeReturnTarget.page > maxAvailablePageForReturn &&
      page === maxAvailablePageForReturn)
  const returnTargetMatched =
    !activeReturnTarget ||
    (channel === activeReturnTarget.channel &&
      status === activeReturnTarget.status &&
      group === activeReturnTarget.group &&
      pageSize === activeReturnTarget.pageSize &&
      returnPageMatched)
  const accountsReturnDomReady =
    Boolean(data) && !isFetching && returnTargetMatched

  useConsoleReturnRestore('/accounts', {
    sessionEpoch: session.sessionEpoch,
    ready: session.authenticated,
    domReady: accountsReturnDomReady,
    onRestoreSnapshot: (snapshot) => {
      const nextChannel: AccountChannelFilter =
        snapshot.filters.channel === 'chatgpt' ||
        snapshot.filters.channel === 'vivify' ||
        snapshot.filters.channel === 'igly'
          ? snapshot.filters.channel
          : 'all'
      const nextStatus: AccountStatusFilter =
        snapshot.filters.status === 'normal' ||
        snapshot.filters.status === 'limited' ||
        snapshot.filters.status === 'abnormal' ||
        snapshot.filters.status === 'disabled'
          ? snapshot.filters.status
          : 'all'
      const nextGroup =
        typeof snapshot.filters.group === 'string' &&
        snapshot.filters.group.trim()
          ? snapshot.filters.group.trim()
          : 'all'
      const nextPageSize =
        parseAccountsPageSize(snapshot.pageSize) ??
        urlStateRef.current.pageSize
      const nextPage =
        typeof snapshot.page === 'number' && snapshot.page >= 1
          ? snapshot.page
          : 1

      setPendingReturnTarget({
        epoch: sessionEpochRef.current,
        channel: nextChannel,
        status: nextStatus,
        group: nextGroup,
        page: nextPage,
        pageSize: nextPageSize,
      })

      if (nextGroup !== groupRef.current) {
        groupRef.current = nextGroup
        setGroup(nextGroup)
        setFilterRevision((rev) => rev + 1)
      }
      void unsavedGuardRef.current.runWithoutGuard(() =>
        onUpdateUrlSearch(
          buildAccountsSearch({
            channel: nextChannel,
            status: nextStatus,
            page: nextPage,
            pageSize: nextPageSize,
          }),
          { replace: true },
        ),
      )
    },
  })

  return (
    <div
      className={cn(
        'flex w-full min-w-0 flex-col gap-3',
        !isMobile && 'min-h-0 flex-1 [@media(max-height:480px)]:gap-1.5',
      )}
    >
      {/* 工具栏：桌面双行四象限；移动紧凑栏 + 底部筛选面板 */}
      <AccountsToolbar
        isMobile={isMobile}
        searchInput={searchInput}
        status={status}
        channel={channel}
        group={group}
        selectedGroupName={selectedGroupName}
        availableGroups={availableGroups}
        hasActiveFilters={hasActiveFilters}
        activeSheetFilterCount={activeSheetFilterCount}
        scopePillText={scopePillText}
        scopePillTitle={scopePillTitle}
        statPillItems={statPillItems}
        statsLoading={isInitialLoading}
        hasLoadedData={Boolean(data)}
        mobileAllChecked={mobileAllChecked}
        mobileSelectDisabled={items.length === 0 || isInitialLoading}
        privacyMasked={privacyMasked}
        columnOptions={ACCOUNTS_COLUMN_OPTIONS}
        columnVisibility={columnVisibility.visible}
        defaultColumnVisibility={ACCOUNTS_DEFAULT_COLUMNS}
        isFetching={isFetching}
        refreshStale={isRefreshError}
        canManage={canManage}
        selectedCount={selection.selectedCount}
        globalBusy={globalBusy}
        hasAccountJobs={hasAccountJobs}
        activeJobsCount={accountJobs.activeCount}
        totalJobsCount={accountJobs.operations.length}
        unreadJobsCount={accountJobs.unreadCount}
        jobsPollError={accountJobs.lastPollError}
        minimizedProgress={
          batchProgress && batchProgress.minimized ? batchProgress : null
        }
        isComposingRef={isComposingRef}
        debounceTimerRef={debounceTimerRef}
        onSearchInputChange={setSearchInput}
        onScheduleSearchCommit={scheduleSearchCommit}
        onCommitSearchValue={commitSearchValue}
        onStatusChange={handleStatusChange}
        onChannelChange={handleChannelChange}
        onGroupChange={handleGroupChange}
        onClearAllFilters={handleClearAllFilters}
        onOpenMobileFilter={() => setMobileFilterOpen(true)}
        onToggleAllPage={handleToggleAllPage}
        onManualRefresh={handleManualRefresh}
        onTogglePrivacyMask={() => setPrivacyMasked((prev) => !prev)}
        onToggleColumn={columnVisibility.setColumnVisible}
        onResetColumns={columnVisibility.reset}
        onOpenAddModal={() => setAddModalOpen(true)}
        onOpenImportModal={() => setImportModalOpen(true)}
        onOpenGroupsModal={() => setGroupsModalOpen(true)}
        onRequestFilterJob={hasAccountJobs ? handleRequestFilterJob : undefined}
        onOpenJobsDrawer={
          hasAccountJobs ? () => handleOpenJobsDrawer() : undefined
        }
        onRequestGlobalProbe={handleRequestGlobalProbe}
        onRequestGlobalDelete={(scope) => void handleRequestGlobalDelete(scope)}
        onRestoreMinimizedProgress={() =>
          setBatchProgressState((prev) =>
            prev && prev.epoch === sessionEpochRef.current
              ? { epoch: prev.epoch, state: { ...prev.state, minimized: false } }
              : prev,
          )
        }
      />

      {/* 刷新失败过期横幅：保留同范围旧数据，明确提示已过期并提供重试 */}
      {isRefreshError && (
        <div
          role="alert"
          className="flex shrink-0 items-center justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-1.5 text-[13px]"
        >
          <div className="flex min-w-0 flex-1 items-start gap-2.5">
            <AlertTriangle
              className="mt-0.5 h-4 w-4 shrink-0 text-[var(--status-limited)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <div className="min-w-0 space-y-0.5">
              <p className="font-medium text-[var(--foreground)]">
                刷新失败，当前展示为上次缓存数据（可能已过期）
              </p>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                {safeErrorMessage}
              </p>
            </div>
          </div>
          <Button
            variant="outline"
            size="sm"
            disabled={isFetching}
            onClick={() => void handleManualRefresh()}
          >
            重试
          </Button>
        </div>
      )}

      {/* 主体：首次失败行内错误卡片 | 紧凑表格 | 响应式卡片（容器承载 data-privacy 脱敏作用域） */}
      <div
        className={cn(
          'relative min-w-0',
          !isMobile && 'flex min-h-0 flex-1 flex-col',
        )}
      >
        <div
          ref={listRef}
          data-slot="table-scroll"
          role="region"
          aria-label="账号列表内容"
          aria-busy={isInitialLoading}
          data-privacy={privacyMasked ? 'masked' : undefined}
          className={cn(
            'flex min-w-0 flex-col',
            !isMobile &&
              'console-scroll min-h-0 flex-1 overflow-auto overscroll-contain',
            showTable && 'table-scroll-container scroll-pt-9',
            (showTable || isEmpty) &&
              'rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]',
          )}
        >
          {isInitialError ? (
            <div
              role="alert"
              className="flex flex-1 flex-col items-center justify-center gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--card)] px-6 py-4 text-center shadow-[var(--shadow-sm)]"
            >
              <div className="inline-flex h-10 w-10 items-center justify-center rounded-full bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]">
                <AlertTriangle className="h-5 w-5" strokeWidth={1.75} aria-hidden="true" />
              </div>
              <div className="space-y-1">
                <h2 className="text-[15px] font-semibold text-[var(--foreground)]">
                  {isValidationError ? '筛选条件未通过校验' : '账号列表读取失败'}
                </h2>
                <p className="max-w-md text-[12px] text-[var(--muted-foreground)]">
                  {safeErrorMessage}
                </p>
              </div>
              <div className="flex flex-wrap items-center justify-center gap-2">
                {isValidationError && committedSearch.length > 0 && (
                  <Button
                    variant="primary"
                    size="sm"
                    onClick={() => {
                      setSearchInput('')
                      commitSearchValue('')
                    }}
                  >
                    清空搜索
                  </Button>
                )}
                <Button
                  variant={
                    isValidationError && committedSearch.length > 0
                      ? 'outline'
                      : 'primary'
                  }
                  size="sm"
                  disabled={isFetching}
                  onClick={() => void handleManualRefresh()}
                >
                  重试
                </Button>
              </div>
            </div>
          ) : showTable ? (
            <AccountsTable
              items={items}
              selectedIds={effectiveSelectedIds}
              isMidNarrow={isMidNarrow}
              isInitialLoading={isInitialLoading}
              showSkeleton={showInitialSkeleton}
              privacyMasked={privacyMasked}
              canManage={canManage}
              busyAccountIds={busyAccountIds}
              rowBusy={legacySyncBusy}
              columnVisibility={columnVisibility.visible}
              onToggleRow={handleToggleRow}
              onToggleAllPage={handleToggleAllPage}
              onOpenDetail={handleOpenDetail}
              onOpenSettings={canManage ? handleOpenSettingsTab : undefined}
              onOpenCredentials={
                canManage ? handleOpenCredentialsTab : undefined
              }
              onToggleStatus={
                canManage && typeof dataSource.updateAccount === 'function'
                  ? (item) => void handleRowToggleStatus(item)
                  : undefined
              }
              onClearCooldown={
                canManage && typeof dataSource.clearAccountCooldown === 'function'
                  ? (item) => void handleRowClearCooldown(item)
                  : undefined
              }
              onRequestSingleJob={
                canManage && hasAccountJobs ? handleRequestSingleJob : undefined
              }
              onRequestRefresh={
                canManage &&
                !hasAccountJobs &&
                typeof dataSource.refreshAccounts === 'function'
                  ? (item) => setRowConfirm({ kind: 'refresh', item })
                  : undefined
              }
              onRequestDelete={
                canManage &&
                !hasAccountJobs &&
                typeof dataSource.deleteAccounts === 'function'
                  ? (item) => setRowConfirm({ kind: 'delete', item })
                  : undefined
              }
            />
          ) : !isEmpty ? (
            <AccountsCards
              items={items}
              selectedIds={effectiveSelectedIds}
              cardDensity="single"
              isInitialLoading={isInitialLoading}
              showSkeleton={showInitialSkeleton}
              privacyMasked={privacyMasked}
              onToggleRow={handleToggleRow}
              onOpenDetail={handleOpenDetail}
            />
          ) : null}
          {isEmpty && (
            <EmptyState
              variant="table"
              tone="neutral"
              title="没有符合条件的账号"
              description="请调整或清除上方筛选条件后重试"
              className="[@media(max-width:640px)]:min-h-[35dvh]"
            />
          )}
        </div>
      </div>

      {/* DawmUI 居中微磨砂浮岛批量操作栏（0px 挤压表体，直露六项无更多） */}
      <BulkActionBar
        selectedItems={selectedItems}
        availableGroups={availableGroups}
        canManage={canManage}
        busy={legacySyncBusy}
        onRequestJobAction={hasAccountJobs ? handleRequestIdsJob : undefined}
        onClearSelection={handleClearSelection}
        onMutated={async () => {
          await refreshAfterMutation()
        }}
      />

      {/* DawmUI 扁平分页器（复用共享 DataTablePagination 原语） */}
      <DataTablePagination
        page={currentPage}
        pageSize={pageSize}
        total={data?.filteredTotal ?? 0}
        itemCount={items.length}
        pageSizes={ALLOWED_ACCOUNT_PAGE_SIZES}
        disabled={!data}
        summaryText={paginationSummaryText}
        ariaLabel="账号列表分页"
        navAriaLabel="分页导航"
        onPageChange={handlePageChange}
        onPageSizeChange={handlePageSizeChange}
      />

      {/* 移动端底部筛选草稿面板 */}
      <MobileFilterSheet
        open={effectiveMobileFilterOpen}
        activeFilters={{ channel, status, group }}
        availableGroups={availableGroups}
        onOpenChange={setMobileFilterOpen}
        onApply={handleApplyMobileFilters}
      />

      {/* 账号详情与管理抽屉（四页签职责分离；支持本页连续翻阅；默认账号详情页零额外请求） */}
      <AccountDetailDrawer
        accountId={effectiveDetailId}
        openRevision={detailTarget.revision}
        initialTab={detailTarget.initialTab}
        selectedRecord={selectedDetailRecord}
        availableGroups={availableGroups}
        accountsGeneration={data?.generation}
        canManage={canManage}
        isMobile={isMobile}
        pager={detailPager}
        unsavedGuard={unsavedGuard}
        onDirtyChange={onDetailDirtyChange}
        onClose={handleCloseDetail}
        onAccountMutated={refreshAfterMutation}
        onRefreshConflict={refreshAfterConflict}
        onRequestSingleAccountJob={
          canManage && hasAccountJobs ? handleRequestSingleJob : undefined
        }
        onViewAccountCalls={canTriggerJ04 ? handleViewAccountCalls : undefined}
      />

      {/* 账号抽屉统一未保存离页守卫确认框（覆盖路由跳转、浏览器后退/前进、Alt+↑/↓ 翻阅、切页签与关抽屉） */}
      <ConfirmActionDialog {...unsavedGuard.dialogProps} />

      {/* C02 多批次并行作业共享抽屉（关闭绝不取消后台任务） */}
      {canManage && hasAccountJobs && (
        <>
          <AdminOperationDrawer
            open={jobsDrawerOpen}
            onOpenChange={setJobsDrawerOpen}
            operations={accountJobs.operations}
            selectedOperationId={selectedJobId}
            onSelectOperation={(opId) => setSelectedJobId(opId)}
            unreadIds={accountJobs.unreadIds}
            onMarkRead={accountJobs.markRead}
            onOperationUpdated={accountJobs.updateOperation}
            onRefreshOperations={accountJobs.refreshNow}
            pollError={accountJobs.lastPollError}
            onViewAllTaskLogs={
              onViewOperationInTaskLogs ? handleViewAllTaskLogs : undefined
            }
            isMobile={isMobile}
          />

          {/* C02 分组动作前置分组选择弹窗 */}
          <Dialog
            open={Boolean(jobGroupPicker)}
            onOpenChange={(nextOpen) => {
              if (!nextOpen) setJobGroupPickerState(null)
            }}
          >
            <DialogContent
              side="center"
              className="w-[min(420px,calc(100vw-24px))] space-y-3.5"
            >
              <div className="pr-8">
                <DialogTitle>选择目标账号分组</DialogTitle>
                <DialogDescription className="mt-1">
                  {jobGroupPicker?.scopeLabel} · 选择目标分组后将先执行只读预览再确认提交。
                </DialogDescription>
              </div>

              <div className="console-scroll max-h-60 space-y-1 overflow-y-auto">
                {jobNamedGroups.length === 0 ? (
                  <p className="py-3 text-center text-[12.5px] text-[var(--muted-foreground)]">
                    暂无自定义分组，可先在「更多 → 分组管理」中创建。
                  </p>
                ) : (
                  jobNamedGroups.map((opt) => (
                    <button
                      key={opt.id}
                      type="button"
                      onClick={() => {
                        if (!jobGroupPicker) return
                        const picker = jobGroupPicker
                        setJobGroupPickerState(null)
                        void runAccountJobPreview(
                          'group',
                          picker.scope,
                          picker.scopeLabel,
                          { groupId: opt.id },
                          opt.name,
                        )
                      }}
                      className="flex w-full cursor-pointer items-center justify-between rounded-lg border border-transparent px-3 py-2 text-left text-[13px] text-[var(--foreground)] transition-colors hover:border-[var(--border)] hover:bg-[var(--elevated)]"
                    >
                      <span className="truncate font-medium">{opt.name}</span>
                    </button>
                  ))
                )}

                <div className="my-1.5 border-t border-[var(--border)]" />
                <button
                  type="button"
                  onClick={() => {
                    if (!jobGroupPicker) return
                    const picker = jobGroupPicker
                    setJobGroupPickerState(null)
                    void runAccountJobPreview(
                      'group',
                      picker.scope,
                      picker.scopeLabel,
                      { clearGroup: true },
                      '取消分组（未分组）',
                    )
                  }}
                  className="flex w-full cursor-pointer items-center rounded-lg px-3 py-2 text-left text-[12.5px] text-[var(--status-limited)] transition-colors hover:bg-[var(--elevated)]"
                >
                  取消分组（变为未分组）
                </button>
              </div>

              <div className="flex justify-end border-t border-[var(--border)] pt-3">
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => setJobGroupPickerState(null)}
                >
                  取消
                </Button>
              </div>
            </DialogContent>
          </Dialog>

          {/* C02 统一作业预览与确认对话框 */}
          <ConfirmActionDialog
            open={Boolean(jobPreview)}
            onOpenChange={(nextOpen) => {
              if (!nextOpen && !jobPreview?.submitting) {
                previewAbortRef.current?.abort()
                setJobPreviewState(null)
              }
            }}
            title={
              jobPreview
                ? `确认批量作业：${formatAdminActionLabel(jobPreview.action)}`
                : '确认批量作业'
            }
            description={
              jobPreview?.action === 'delete'
                ? '删除操作不可撤销，提交后服务端将原子冻结目标集合并异步执行；如范围内有账号不符合资格将被跳过。'
                : '提交后服务端将原子冻结当前预览目标集合并在后台异步执行，支持多批次并发运行，不阻塞页面继续操作。'
            }
            summaryItems={jobPreviewSummaryItems}
            warningNote={
              jobPreview?.preview?.isUnfilteredAllPool
                ? jobPreview.action === 'delete'
                  ? '高危警告：当前未设置任何筛选条件，本次删除将覆盖全池所有账号！必须输入 DELETE 确认后才可执行。'
                  : '注意：当前未设置任何筛选条件，本次作业将覆盖全池所有账号，请核对数量后再提交。'
                : jobPreviewRequiresPhrase
                  ? '高危警告：当前范围等价于删除整条渠道全部账号，必须输入 DELETE 确认后才可执行。'
                  : undefined
            }
            confirmPhrase={jobPreviewRequiresPhrase ? 'DELETE' : undefined}
            confirmVariant={
              jobPreview?.action === 'delete' ? 'destructive' : 'primary'
            }
            confirmLabel={
              jobPreview?.action === 'delete' ? '确认提交删除作业' : '确认提交作业'
            }
            submittingLabel="正在提交作业…"
            submitting={Boolean(jobPreview?.submitting)}
            confirmDisabled={jobPreviewConfirmDisabled}
            onConfirm={handleConfirmAccountJobSubmit}
          >
            {jobPreview?.loading && (
              <div className="flex items-center gap-2 rounded-lg border border-[var(--border)] bg-[var(--canvas)] px-3 py-2.5 text-[12.5px] text-[var(--muted-foreground)]">
                <Loader2
                  className="size-4 animate-spin text-[var(--primary-text)]"
                  aria-hidden="true"
                />
                <span>正在预览目标范围与执行资格…</span>
              </div>
            )}

            {jobPreview?.previewError && (
              <div
                role="alert"
                className="flex items-center justify-between gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] text-[var(--foreground)]"
              >
                <span>{jobPreview.previewError}</span>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() =>
                    void runAccountJobPreview(
                      jobPreview.action,
                      jobPreview.scope,
                      jobPreview.scopeLabel,
                      jobPreview.params,
                      jobPreview.groupDisplayName,
                    )
                  }
                  className="h-7 shrink-0 px-2 text-[11.5px]"
                >
                  重新预览
                </Button>
              </div>
            )}

            {jobPreview?.preview && jobPreview.preview.matchedCount === 0 && (
              <div
                role="alert"
                className="rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12px] text-[var(--foreground)]"
              >
                当前范围未匹配任何账号，无法提交作业。
              </div>
            )}

            {jobPreview?.preview &&
              jobPreview.preview.matchedCount > 0 &&
              jobPreview.preview.eligibleCount === 0 && (
                <div
                  role="alert"
                  className="rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12px] text-[var(--foreground)]"
                >
                  命中的 {jobPreview.preview.matchedCount} 个账号均不符合本次动作资格，无需提交作业。
                </div>
              )}

            {jobPreview?.preview &&
              jobPreview.preview.skippedCount > 0 &&
              Object.keys(jobPreview.preview.skipReasons).length > 0 && (
                <div className="space-y-1 rounded-lg border border-[var(--border)] bg-[var(--canvas)]/70 px-3 py-2 text-[12px]">
                  <div className="font-medium text-[var(--muted-foreground)]">
                    跳过原因分布
                  </div>
                  <ul className="space-y-0.5 text-[var(--foreground)] num-tabular">
                    {Object.entries(jobPreview.preview.skipReasons).map(
                      ([reason, count]) => (
                        <li
                          key={reason}
                          className="flex items-center justify-between gap-2"
                        >
                          <span>{formatAccountJobReasonLabel(reason)}</span>
                          <span className="font-medium">{count} 个</span>
                        </li>
                      ),
                    )}
                  </ul>
                </div>
              )}

            {jobPreview?.preview &&
              jobPreview.preview.sampleTargets.length > 0 && (
                <div className="space-y-1 rounded-lg border border-[var(--border)] bg-[var(--canvas)]/50 px-3 py-2 text-[11.5px]">
                  <div className="font-medium text-[var(--muted-foreground)]">
                    目标抽样（前{' '}
                    {Math.min(5, jobPreview.preview.sampleTargets.length)} 项）
                  </div>
                  <ul className="space-y-1">
                    {jobPreview.preview.sampleTargets
                      .slice(0, 5)
                      .map((sample) => (
                        <li
                          key={sample.accountId}
                          className="flex items-center justify-between gap-2"
                        >
                          <span className="min-w-0 truncate text-[var(--foreground)]">
                            {sample.label}
                          </span>
                          <span
                            className={cn(
                              'shrink-0 text-[11px]',
                              sample.eligible
                                ? 'text-[var(--status-normal)]'
                                : 'text-[var(--muted-foreground)]',
                            )}
                          >
                            {sample.eligible
                              ? '将执行'
                              : `跳过：${formatAccountJobReasonLabel(sample.skipReason)}`}
                          </span>
                        </li>
                      ))}
                  </ul>
                </div>
              )}

            {jobPreview?.submitError && (
              <div
                role="alert"
                className="flex flex-col gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] text-[var(--foreground)]"
              >
                <div className="flex items-start gap-2">
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                    aria-hidden="true"
                  />
                  <span>{jobPreview.submitError}</span>
                </div>
                {(jobPreview.scopeChanged || jobPreview.idempotencyConflict) && (
                  <div className="flex justify-end">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() =>
                        void runAccountJobPreview(
                          jobPreview.action,
                          jobPreview.scope,
                          jobPreview.scopeLabel,
                          jobPreview.params,
                          jobPreview.groupDisplayName,
                        )
                      }
                      className="h-7 gap-1 px-2.5 text-[11.5px]"
                    >
                      <RefreshCw className="size-3.5" aria-hidden="true" />
                      <span>重新预览</span>
                    </Button>
                  </div>
                )}
                {jobPreview.outcomeUnknown && (
                  <div className="flex justify-end">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => {
                        setJobPreviewState(null)
                        handleOpenJobsDrawer()
                      }}
                      className="h-7 px-2.5 text-[11.5px]"
                    >
                      打开作业抽屉核查
                    </Button>
                  </div>
                )}
              </div>
            )}
          </ConfirmActionDialog>
        </>
      )}

      {/* 行级快捷操作二次确认（刷新授权凭据 / 删除账号） */}
      {canManage && rowConfirm && (
        <ConfirmActionDialog
          open={Boolean(rowConfirm)}
          onOpenChange={(nextOpen) => {
            if (!nextOpen && !rowActionBusy) setRowConfirm(null)
          }}
          title={
            rowConfirm.kind === 'refresh'
              ? '确认刷新该账号授权凭据'
              : '确认删除该账号'
          }
          description={
            rowConfirm.kind === 'refresh'
              ? '将向对应渠道上游发起单号 OAuth / 会话续期请求，不会扩大至其他账号，亦非额度探活。'
              : '删除操作不可撤销，该账号及其保存的凭据将立即从号池移除。'
          }
          summaryItems={[
            { label: '目标账号标识', value: rowConfirm.item.identifier },
            { label: '稳定不透明 ID', value: rowConfirm.item.id },
            {
              label: '渠道 / 线路',
              value:
                rowConfirm.item.channel === 'chatgpt'
                  ? `${formatChannelLabel(rowConfirm.item.channel)} · ${formatRouteLineLabel(rowConfirm.item.routeLine)}`
                  : formatChannelLabel(rowConfirm.item.channel),
            },
          ]}
          confirmVariant={rowConfirm.kind === 'delete' ? 'destructive' : 'primary'}
          confirmLabel={
            rowConfirm.kind === 'refresh' ? '确认刷新凭据' : '确认删除'
          }
          submitting={rowActionBusy}
          onConfirm={handleConfirmRowAction}
        />
      )}

      {/* F2 业务弹窗（仅具备管理写能力时挂载） */}
      {canManage && (
        <>
          <AccountAddModal
            open={addModalOpen}
            availableGroups={availableGroups}
            onOpenChange={setAddModalOpen}
            onCreated={refreshAfterMutation}
          />

          <AccountImportModal
            open={importModalOpen}
            busy={Boolean(batchProgress?.running)}
            onOpenChange={setImportModalOpen}
            onStartBatchImport={handleStartBatchImport}
          />

          <AccountGroupsModal
            open={groupsModalOpen}
            onOpenChange={setGroupsModalOpen}
            onGroupsChanged={async (deletedGroupId) => {
              if (deletedGroupId && group === deletedGroupId) {
                setGroup('all')
                setFilterRevision((rev) => rev + 1)
              }
              await refreshAfterMutation()
            }}
          />

          {/* 探活确认对话框（仅具体渠道或全池） */}
          <ConfirmActionDialog
            open={Boolean(probeConfirm)}
            onOpenChange={(nextOpen) => {
              if (!nextOpen) setProbeConfirm(null)
            }}
            title="确认执行上游额度探测与巡检"
            description="探活仅面向具体渠道或全池（不支持按勾选、状态、分组或关键词探活），将向对应渠道上游发起真实查询请求。"
            summaryItems={
              probeConfirm
                ? [
                    { label: '探测范围', value: probeConfirm.scopeLabel },
                    { label: '目标账号规模', value: probeConfirm.countDisplay },
                    { label: '账号删除行为', value: '不会自动删除任何账号' },
                  ]
                : []
            }
            warningNote="此操作会触发上游接口探测；如渠道包含多个来源（ChatGPT Web/Codex），将按序探测并汇总，中途异常将立即停止且不自动重放。"
            confirmLabel="确认开始探活"
            submittingLabel="正在探活…"
            submitting={probeRunning}
            confirmDisabled={Boolean(probeConfirm?.blockedReason)}
            onConfirm={handleConfirmGlobalProbe}
          >
            {probeConfirm?.blockedReason && (
              <div
                role="alert"
                className="rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] text-[var(--status-abnormal)]"
              >
                {probeConfirm.blockedReason}
              </div>
            )}
          </ConfirmActionDialog>

          {/* 探活结果弹窗：区分 poolRefreshed / poolRefreshErrors / probed 四态 */}
          <Dialog
            open={Boolean(probeOutcome)}
            onOpenChange={(nextOpen) => {
              if (!nextOpen) setProbeOutcome(null)
            }}
          >
            <DialogContent
              side="center"
              className="w-[min(520px,calc(100vw-24px))] space-y-4"
            >
              <div className="space-y-1 pr-8">
                <DialogTitle className="flex items-center gap-2">
                  <CheckCircle2
                    className="size-4 shrink-0 text-[var(--status-normal)]"
                    aria-hidden="true"
                  />
                  <span>额度探测与巡检结果</span>
                </DialogTitle>
                <DialogDescription>
                  {probeOutcome?.scopeLabel}
                </DialogDescription>
              </div>

              {probeOutcome && (
                <>
                  <dl className="grid grid-cols-2 gap-2 sm:grid-cols-3">
                    <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        号池刷新成功
                      </dt>
                      <dd className="mt-0.5 text-[15px] font-semibold num-tabular">
                        {probeOutcome.result.poolRefreshed}
                      </dd>
                    </div>
                    <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        探测正常 (ok)
                      </dt>
                      <dd className="mt-0.5 text-[15px] font-semibold text-[var(--status-normal)] num-tabular">
                        {probeOutcome.result.probed.ok}
                      </dd>
                    </div>
                    <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        已耗尽 (exhausted)
                      </dt>
                      <dd className="mt-0.5 text-[15px] font-semibold text-[var(--status-limited)] num-tabular">
                        {probeOutcome.result.probed.exhausted}
                      </dd>
                    </div>
                    <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        已失效 (invalid)
                      </dt>
                      <dd className="mt-0.5 text-[15px] font-semibold text-[var(--status-abnormal)] num-tabular">
                        {probeOutcome.result.probed.invalid}
                      </dd>
                    </div>
                    <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        不可达 (unreachable)
                      </dt>
                      <dd className="mt-0.5 text-[15px] font-semibold num-tabular">
                        {probeOutcome.result.probed.unreachable}
                      </dd>
                    </div>
                    <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
                      <dt className="text-[11px] text-[var(--muted-foreground)]">
                        刷新错误数
                      </dt>
                      <dd
                        className={cn(
                          'mt-0.5 text-[15px] font-semibold num-tabular',
                          probeOutcome.result.poolRefreshErrors.length > 0 &&
                            'text-[var(--status-abnormal)]',
                        )}
                      >
                        {probeOutcome.result.poolRefreshErrors.length}
                      </dd>
                    </div>
                  </dl>

                  {probeOutcome.result.poolRefreshErrors.length > 0 && (
                    <div className="space-y-1">
                      <div className="text-[12px] font-medium text-[var(--status-abnormal)]">
                        号池刷新错误明细
                      </div>
                      <ul className="console-scroll max-h-32 list-disc space-y-1 overflow-y-auto rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/40 py-2 pl-6 pr-3 text-[12px] text-[var(--foreground)]">
                        {probeOutcome.result.poolRefreshErrors.map(
                          (msg, idx) => (
                            <li key={`probe-err-${idx}`}>{msg}</li>
                          ),
                        )}
                      </ul>
                    </div>
                  )}
                </>
              )}

              <div className="flex justify-end">
                <Button
                  variant="primary"
                  size="sm"
                  onClick={() => setProbeOutcome(null)}
                >
                  关闭
                </Button>
              </div>
            </DialogContent>
          </Dialog>

          {/* 顶栏范围删除确认框（渠道/全池及等价全池/整渠道筛选强制输入 DELETE） */}
          <ConfirmActionDialog
            open={Boolean(deleteConfirm)}
            onOpenChange={(nextOpen) => {
              if (!nextOpen) setDeleteConfirm(null)
            }}
            title="确认范围批量删除账号"
            description="目标集合已基于后端稳定不透明 ID 冻结；确认后将按每批 50 条串行删除，已删除批次不可撤销。"
            summaryItems={
              deleteConfirm
                ? [
                    { label: '目标范围', value: deleteConfirm.scopeLabel },
                    {
                      label: '权威待删除数量',
                      value: `${deleteConfirm.total} 条`,
                      tone: 'danger',
                    },
                    {
                      label: '预计串行批次数',
                      value: `${Math.ceil(deleteConfirm.total / DELETE_BATCH_SIZE)} 批（每批 50 条）`,
                    },
                    ...(deleteConfirm.asOf
                      ? [{ label: '集合快照时点', value: deleteConfirm.asOf }]
                      : []),
                  ]
                : []
            }
            warningNote={
              deleteConfirm?.equivalentToAll
                ? '警告：当前未设置任何筛选条件，「当前筛选」实际等价全池删除，已自动升级为强确认（需输入 DELETE）。'
                : deleteConfirm?.equivalentToChannel
                  ? '警告：当前筛选仅限定单一渠道，实际等价删除整条渠道全部账号，已自动升级为强确认（需输入 DELETE）。'
                  : '删除后账号与凭据将被永久移除；如中途超时或断连，将立即停止后续批次并要求刷新核验，绝不自动重放。'
            }
            confirmPhrase={deleteConfirm?.requiresPhrase ? 'DELETE' : undefined}
            confirmVariant="destructive"
            confirmLabel="确认开始删除"
            confirmDisabled={isDeleteConfirmStale}
            onConfirm={handleConfirmGlobalDelete}
          >
            {isDeleteConfirmStale && (
              <div
                role="alert"
                className="rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] text-[var(--status-abnormal)]"
              >
                当前筛选条件、勾选集或会话已发生变化，已冻结的目标集合已失效，请关闭本弹窗后重新发起。
              </div>
            )}
          </ConfirmActionDialog>

          {/* 批处理进度弹框（导入 20 条/批、顶栏删除 50 条/批） */}
          <AccountBatchProgressModal
            state={batchProgress}
            onMinimize={() =>
              setBatchProgressState((prev) =>
                prev && prev.epoch === sessionEpochRef.current
                  ? {
                      epoch: prev.epoch,
                      state: { ...prev.state, minimized: true },
                    }
                  : prev,
              )
            }
            onRequestStop={() => {
              batchStopRequestedRef.current = true
              setBatchProgressState((prev) =>
                prev && prev.epoch === sessionEpochRef.current
                  ? {
                      epoch: prev.epoch,
                      state: { ...prev.state, stopRequested: true },
                    }
                  : prev,
              )
            }}
            onClose={() => {
              if (!batchProgress?.running) {
                setBatchProgressState(null)
              }
            }}
            onRetryFailedBatches={handleRetryFailedBatches}
            onRefreshList={() => void refreshAfterMutation()}
          />
        </>
      )}
    </div>
  )
}

function AccountsPageWithRouterGuard(props: AccountsPageProps) {
  const { auth } = useConsoleServices()
  const session = useAuthSession()
  const [detailDirty, setDetailDirty] = useState(false)
  const callbacksRef = useRef<AccountsPageGuardCallbacks>({
    onDiscard: () => {},
    onForcedBypass: () => {},
    onPageHide: () => {},
  })

  const unsavedGuard = useUnsavedGuard({
    active: detailDirty,
    bypass: !session.authenticated,
    shouldBypass: () => !auth.getSession().authenticated,
    guardSearchChange: true,
    onDiscard: () => {
      setDetailDirty(false)
      callbacksRef.current.onDiscard()
    },
    onForcedBypass: () => {
      setDetailDirty(false)
      callbacksRef.current.onForcedBypass()
    },
    onPageHide: () => {
      setDetailDirty(false)
      callbacksRef.current.onPageHide()
    },
    dialog: ACCOUNTS_UNSAVED_DIALOG_COPY,
  })

  return (
    <AccountsPageContent
      {...props}
      unsavedGuard={unsavedGuard}
      hasRouterGuard={true}
      detailDirty={detailDirty}
      onDetailDirtyChange={setDetailDirty}
      guardCallbacksRef={callbacksRef}
    />
  )
}

function AccountsPageStandaloneGuard(props: AccountsPageProps) {
  const { auth } = useConsoleServices()
  const session = useAuthSession()
  const [detailDirty, setDetailDirty] = useState(false)
  const callbacksRef = useRef<AccountsPageGuardCallbacks>({
    onDiscard: () => {},
    onForcedBypass: () => {},
    onPageHide: () => {},
  })

  const unsavedGuard = useStandaloneUnsavedGuard({
    active: detailDirty,
    bypass: !session.authenticated,
    shouldBypass: () => !auth.getSession().authenticated,
    guardSearchChange: true,
    onDiscard: () => {
      setDetailDirty(false)
      callbacksRef.current.onDiscard()
    },
    onForcedBypass: () => {
      setDetailDirty(false)
      callbacksRef.current.onForcedBypass()
    },
    onPageHide: () => {
      setDetailDirty(false)
      callbacksRef.current.onPageHide()
    },
    dialog: ACCOUNTS_UNSAVED_DIALOG_COPY,
  })

  return (
    <AccountsPageContent
      {...props}
      unsavedGuard={unsavedGuard}
      hasRouterGuard={false}
      detailDirty={detailDirty}
      onDetailDirtyChange={setDetailDirty}
      guardCallbacksRef={callbacksRef}
    />
  )
}

export function AccountsPage(props: AccountsPageProps) {
  const router = useRouter({ warn: false })
  if (router) {
    return <AccountsPageWithRouterGuard {...props} />
  }
  return <AccountsPageStandaloneGuard {...props} />
}

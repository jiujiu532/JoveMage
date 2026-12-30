import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { AlertTriangle, CheckCircle2, Inbox } from 'lucide-react'
import { toast } from 'sonner'
import {
  ConsoleServiceError,
  type AccountCreateItemInput,
  type AccountGroupOption,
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
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import {
  useIsMidNarrowViewport,
  useIsMobileViewport,
  useMediaQuery,
} from '@/hooks/useMediaQuery'
import { formatChannelLabel } from '@/lib/formatters'
import {
  ALLOWED_ACCOUNT_PAGE_SIZES,
  parseAccountsPageSize,
  readAccountsViewPreference,
  writeAccountsPageSizePreference,
  writeAccountsViewPreference,
  type AccountsPageSize,
  type AccountsViewMode,
  type ResolvedAccountsViewPref,
} from '@/lib/preferences'
import {
  buildAccountsSearch,
  resolveNormalizedAccountsSearch,
  type AccountChannelFilter,
  type AccountStatusFilter,
  type AccountsUrlSearch,
} from '@/lib/routes'
import { cn } from '@/lib/utils'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { DataTablePagination } from '@/components/console/DataTablePagination'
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
import { AccountDetailDrawer } from './AccountDetailDrawer'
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
  { id: 'identifier', label: '账号标识', locked: true },
  { id: 'channelRoute', label: '渠道 / 线路', locked: true },
  { id: 'status', label: '状态', locked: true },
  { id: 'quota', label: '额度 / 积分' },
  { id: 'group', label: '分组' },
  { id: 'lastCheckedAt', label: '最近核检' },
  { id: 'actions', label: '操作', locked: true },
]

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

export function AccountsPage({
  urlSearch,
  onUpdateUrlSearch,
}: AccountsPageProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()
  const canManage = Boolean(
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
  const isShortViewport = useMediaQuery('(max-height: 440px)')
  const inlineBulk = !isMobile && isShortViewport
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
      onUpdateUrlSearch(normalized, { replace: true })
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

  // 3. 桌面视图偏好：初始化读取旧键兼容，绝不在挂载或窄屏切换时覆写
  const [desktopViewPref, setDesktopViewPref] =
    useState<ResolvedAccountsViewPref>(() => readAccountsViewPreference())

  const effectiveView: AccountsViewMode = isMobile
    ? 'cards'
    : desktopViewPref.view
  const effectiveCardDensity = isMobile
    ? 'single'
    : desktopViewPref.cardDensity

  // 4. 移动底部筛选面板：跨断点 >640px 自动关闭并丢弃未应用草稿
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
  }>({ id: null, revision: 0, scopeKey: selectionScopeKey })
  const [scopeDialogOpen, setScopeDialogOpen] = useState(false)
  const [addModalEpoch, setAddModalEpoch] = useState<number | null>(null)
  const [importModalEpoch, setImportModalEpoch] = useState<number | null>(null)
  const [groupsModalEpoch, setGroupsModalEpoch] = useState<number | null>(null)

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
      }))
    },
    [selectionScopeKey],
  )

  const handleCloseDetail = useCallback(() => {
    setDetailTarget((prev) =>
      prev.id === null
        ? prev
        : { id: null, revision: prev.revision, scopeKey: prev.scopeKey },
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
          }
        }
        if (latest.items.some((item) => item.id === prev.id)) return prev
        return { id: null, revision: prev.revision, scopeKey: prev.scopeKey }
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

  // 历史回放（浏览器前进/后退 popstate）时复位私有关键词与分组筛选（兼容基线要求）
  useEffect(() => {
    if (typeof window === 'undefined') return
    const handlePopState = () => {
      if (debounceTimerRef.current !== null) {
        window.clearTimeout(debounceTimerRef.current)
        debounceTimerRef.current = null
      }
      setSearchInput('')
      committedSearchRef.current = ''
      setCommittedSearch('')
      setGroup('all')
      setFilterRevision((rev) => rev + 1)
      handleCloseDetail()
    }
    window.addEventListener('popstate', handlePopState)
    return () => window.removeEventListener('popstate', handlePopState)
  }, [handleCloseDetail])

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
    onUpdateUrlSearch(
      buildAccountsSearch({
        channel,
        status,
        page: targetPage,
        pageSize,
      }),
      { replace: true },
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
    const list = listRef.current
    if (!list) return
    const scroller = isMobile ? list.closest('main') : list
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

  const effectiveScopeDialogOpen = scopeDialogOpen && selectedItems.length > 0
  const floatingBulk = !isMobile && !inlineBulk && selectedItems.length > 0
  useLayoutEffect(() => {
    // 原本已看到末行时，第一次勾选后仍让末行完整露在浮栏上方。
    const list = listRef.current
    const content = list?.lastElementChild
    if (
      !floatingBulk ||
      !list ||
      !content ||
      list.scrollHeight <= list.clientHeight
    ) {
      return
    }
    if (
      content.getBoundingClientRect().bottom <=
      list.getBoundingClientRect().bottom
    ) {
      list.scrollTop = list.scrollHeight - list.clientHeight
    }
  }, [floatingBulk])

  const handleClearSelection = useCallback(() => {
    selection.clearSelection()
    setScopeDialogOpen(false)
  }, [selection])

  // 无顶层浮层打开时，按 Esc 清除当前页勾选
  useEffect(() => {
    if (effectiveSelectedIds.size === 0) return
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented) return
      if (
        effectiveDetailId !== null ||
        effectiveMobileFilterOpen ||
        effectiveScopeDialogOpen ||
        addModalOpen ||
        importModalOpen ||
        groupsModalOpen ||
        Boolean(probeConfirm) ||
        Boolean(probeOutcome) ||
        Boolean(deleteConfirm) ||
        Boolean(batchProgress && !batchProgress.minimized)
      ) {
        return
      }
      const openOverlay = document.querySelector(
        '[role="dialog"], [role="listbox"], [data-radix-popper-content-wrapper], [data-state="open"][role="menu"]',
      )
      if (openOverlay) return
      handleClearSelection()
    }
    window.addEventListener('keydown', handleKeyDown)
    return () => window.removeEventListener('keydown', handleKeyDown)
  }, [
    effectiveSelectedIds.size,
    effectiveDetailId,
    effectiveMobileFilterOpen,
    effectiveScopeDialogOpen,
    addModalOpen,
    importModalOpen,
    groupsModalOpen,
    probeConfirm,
    probeOutcome,
    deleteConfirm,
    batchProgress,
    handleClearSelection,
  ])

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
    handleClearSelection()
    handleCloseDetail()
    onUpdateUrlSearch(
      buildAccountsSearch({
        channel: nextChannel,
        status,
        page: 1,
        pageSize,
      }),
    )
  }

  const handleStatusChange = (nextStatus: AccountStatusFilter) => {
    if (nextStatus === status) return
    handleClearSelection()
    handleCloseDetail()
    onUpdateUrlSearch(
      buildAccountsSearch({
        channel,
        status: nextStatus,
        page: 1,
        pageSize,
      }),
    )
  }

  const handleGroupChange = (nextGroup: string) => {
    if (nextGroup === group) return
    setGroup(nextGroup)
    setFilterRevision((rev) => rev + 1)
    handleClearSelection()
    handleCloseDetail()
    if (page > 1) {
      runCoordinatedUrlUpdate(
        buildAccountsSearch({
          channel,
          status,
          page: 1,
          pageSize,
        }),
      )
    }
  }

  const handleApplyMobileFilters = (draft: MobileFilterDraft) => {
    const channelChanged = draft.channel !== channel
    const statusChanged = draft.status !== status
    const groupChanged = draft.group !== group
    if (!channelChanged && !statusChanged && !groupChanged) return

    handleClearSelection()
    handleCloseDetail()
    if (groupChanged) {
      setGroup(draft.group)
      setFilterRevision((rev) => rev + 1)
    }
    if (channelChanged || statusChanged || page > 1) {
      runCoordinatedUrlUpdate(
        buildAccountsSearch({
          channel: draft.channel,
          status: draft.status,
          page: 1,
          pageSize,
        }),
      )
    }
  }

  const handleClearAllFilters = () => {
    if (debounceTimerRef.current !== null) {
      window.clearTimeout(debounceTimerRef.current)
      debounceTimerRef.current = null
    }
    const privateChanged = group !== 'all' || committedSearch !== ''
    const urlChanged = channel !== 'all' || status !== 'all' || page !== 1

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
      runCoordinatedUrlUpdate(
        buildAccountsSearch({
          channel: 'all',
          status: 'all',
          page: 1,
          pageSize,
        }),
      )
    }
  }

  const refreshAfterMutation = useCallback(async () => {
    await queryClient.invalidateQueries({ queryKey: ['accounts'] })
    await queryClient.invalidateQueries({
      queryKey: ['account-groups-catalog'],
    })
    await queryClient.invalidateQueries({ queryKey: ['overview'] })
  }, [queryClient])

  const handleManualRefresh = async () => {
    if (isFetching) return
    const result = await accountsQuery.refetch()
    if (!result.data) return
    const presentIds = new Set(result.data.items.map((item) => item.id))
    setDetailTarget((prev) =>
      prev.id && !presentIds.has(prev.id)
        ? { id: null, revision: prev.revision, scopeKey: prev.scopeKey }
        : prev,
    )
  }

  const handleDesktopViewChange = (nextView: AccountsViewMode) => {
    if (desktopViewPref.view === nextView) return
    setDesktopViewPref((prev) => ({
      ...prev,
      view: nextView,
      rawValue: nextView,
    }))
    writeAccountsViewPreference(nextView)
  }

  const handlePageSizeChange = (nextSizeNum: number) => {
    const nextSize = parseAccountsPageSize(nextSizeNum) ?? 20
    if (nextSize === pageSize && page === 1) return
    writeAccountsPageSizePreference(nextSize)
    handleClearSelection()
    handleCloseDetail()
    onUpdateUrlSearch(
      buildAccountsSearch({
        channel,
        status,
        page: 1,
        pageSize: nextSize,
      }),
    )
  }

  const handlePageChange = (nextPage: number) => {
    if (!data) return
    const safeNext = Math.min(
      Math.max(1, nextPage),
      Math.max(1, data.totalPages),
    )
    if (safeNext === page) return
    handleClearSelection()
    handleCloseDetail()
    onUpdateUrlSearch(
      buildAccountsSearch({
        channel,
        status,
        page: safeNext,
        pageSize,
      }),
    )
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

    const sigAtFetch = buildDeleteScopeSignature(scope, {
      sessionEpoch: session.sessionEpoch,
      channel,
      status,
      group,
      committedSearch,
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
              search: committedSearch,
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

      const equivalentToAll = scope === 'filter' && !hasActiveFilters
      const equivalentToChannel =
        scope === 'filter' &&
        channel !== 'all' &&
        status === 'all' &&
        group === 'all' &&
        committedSearch === ''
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

  // DawmUI 独立 28px 竖条只读统计胶囊：严守口径隔离（筛选 / 渠道 / 已选各自独立）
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
          id: 'loading',
          label: '范围',
          value: '加载范围中…',
          tone: 'neutral',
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
      {
        id: 'selected',
        label: '已选',
        value: effectiveSelectedIds.size,
        tone: effectiveSelectedIds.size > 0 ? 'ok' : 'neutral',
      },
    ]
  }, [
    data,
    isInitialError,
    isValidationError,
    channelTotalDisplay,
    isSummaryDegraded,
    scopePillTitle,
    effectiveSelectedIds.size,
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
  const showTable = effectiveView === 'compact' && !isInitialError
  const isEmpty = Boolean(data) && items.length === 0
  const globalBusy =
    probeRunning || fetchingDeleteIds || Boolean(batchProgress?.running)

  const bulkBar = (
    <BulkActionBar
      inline={inlineBulk}
      selectedItems={selectedItems}
      availableGroups={availableGroups}
      canManage={canManage}
      busy={globalBusy}
      scopeDialogOpen={effectiveScopeDialogOpen}
      onScopeDialogOpenChange={setScopeDialogOpen}
      onClearSelection={handleClearSelection}
      onMutated={async () => {
        await refreshAfterMutation()
      }}
    />
  )

  return (
    <div
      className={cn(
        'flex w-full min-w-0 flex-col gap-3',
        !isMobile && 'min-h-0 flex-1 [@media(max-height:480px)]:gap-1.5',
      )}
    >
      {/* 工具栏：桌面双行无横线；移动紧凑栏 + 底部筛选面板 */}
      <AccountsToolbar
        isMobile={isMobile}
        inlineBulk={inlineBulk}
        bulkBar={bulkBar}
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
        hasLoadedData={Boolean(data)}
        mobileAllChecked={mobileAllChecked}
        mobileSelectDisabled={items.length === 0 || isInitialLoading}
        desktopView={desktopViewPref.view}
        columnOptions={ACCOUNTS_COLUMN_OPTIONS}
        columnVisibility={columnVisibility.visible}
        defaultColumnVisibility={ACCOUNTS_DEFAULT_COLUMNS}
        isFetching={isFetching}
        canManage={canManage}
        selectedCount={selection.selectedCount}
        globalBusy={globalBusy}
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
        onDesktopViewChange={handleDesktopViewChange}
        onToggleColumn={columnVisibility.setColumnVisible}
        onResetColumns={columnVisibility.reset}
        onOpenAddModal={() => setAddModalOpen(true)}
        onOpenImportModal={() => setImportModalOpen(true)}
        onOpenGroupsModal={() => setGroupsModalOpen(true)}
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

      {/* 主体：首次失败行内错误卡片 | 紧凑表格 | 响应式卡片 */}
      <div
        className={cn(
          'relative min-w-0',
          !isMobile && 'flex min-h-0 flex-1 flex-col',
        )}
      >
        <div
          ref={listRef}
          role="region"
          aria-label="账号列表内容"
          aria-busy={isInitialLoading}
          className={cn(
            'flex min-w-0 flex-col',
            !isMobile &&
              'console-scroll min-h-0 flex-1 overflow-auto overscroll-contain',
            showTable && 'table-scroll-container scroll-pt-9',
            (showTable || isEmpty) &&
              'rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]',
            floatingBulk && 'scroll-pb-16 pb-16',
          )}
        >
          {isInitialError ? (
            <div
              role="alert"
              className="flex flex-1 flex-col items-center justify-center gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--card)] px-6 py-4 text-center shadow-[var(--shadow-sm)]"
            >
              <div className="inline-flex h-10 w-10 items-center justify-center rounded-full bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]">
                <AlertTriangle className="h-5 w-5" aria-hidden="true" />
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
              columnVisibility={columnVisibility.visible}
              onToggleRow={handleToggleRow}
              onToggleAllPage={handleToggleAllPage}
              onOpenDetail={handleOpenDetail}
            />
          ) : !isEmpty ? (
            <AccountsCards
              items={items}
              selectedIds={effectiveSelectedIds}
              cardDensity={effectiveCardDensity}
              isInitialLoading={isInitialLoading}
              showSkeleton={showInitialSkeleton}
              onToggleRow={handleToggleRow}
              onOpenDetail={handleOpenDetail}
            />
          ) : null}
          {isEmpty && (
            <div className="flex flex-1 flex-col items-center justify-center gap-1.5 px-3 text-center [@media(max-width:640px)]:min-h-[35dvh]">
              <Inbox
                className="size-8 text-[var(--subtle-foreground)] [@media(max-height:440px)]:hidden"
                aria-hidden="true"
              />
              <p className="text-[14px] font-medium text-[var(--foreground)]">
                没有符合条件的账号
              </p>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                请调整或清除上方筛选条件后重试
              </p>
            </div>
          )}
        </div>

        {/* 矮屏把批量操作放在工具栏中间，避免浮栏挡住唯一可见行。 */}
        {!inlineBulk && bulkBar}
      </div>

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

      {/* 账号详情与管理抽屉（默认概览页零额外请求；支持编辑/按需凭据/用量懒加载） */}
      <AccountDetailDrawer
        accountId={effectiveDetailId}
        selectedRecord={selectedDetailRecord}
        availableGroups={availableGroups}
        canManage={canManage}
        isMobile={isMobile}
        onClose={handleCloseDetail}
        onAccountMutated={refreshAfterMutation}
      />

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

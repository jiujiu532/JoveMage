import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ChevronLeft,
  ChevronRight,
  FunnelX,
  Inbox,
  LayoutGrid,
  Search,
  SlidersHorizontal,
  Table2,
  X,
} from 'lucide-react'
import type { AccountRecord } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import {
  useIsMidNarrowViewport,
  useIsMobileViewport,
  useMediaQuery,
} from '@/hooks/useMediaQuery'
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
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { RefreshButton } from '@/components/ui/refresh-button'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { AccountDetailDrawer } from './AccountDetailDrawer'
import { AccountsCards } from './AccountsCards'
import { AccountsTable } from './AccountsTable'
import { BulkActionBar } from './BulkActionBar'
import {
  MobileFilterSheet,
  type MobileFilterDraft,
} from './MobileFilterSheet'

export interface AccountsPageProps {
  urlSearch: AccountsUrlSearch
  onUpdateUrlSearch: (
    next: AccountsUrlSearch,
    options?: { replace?: boolean },
  ) => void | Promise<unknown>
}

const EMPTY_ID_SET: ReadonlySet<string> = new Set<string>()
const EMPTY_ITEMS: readonly AccountRecord[] = []

type PageToken = number | 'ellipsis-left' | 'ellipsis-right'

function buildPageTokens(currentPage: number, totalPages: number): PageToken[] {
  if (totalPages <= 7) {
    return Array.from({ length: totalPages }, (_, idx) => idx + 1)
  }
  const tokens: PageToken[] = [1]
  const start = Math.max(2, currentPage - 1)
  const end = Math.min(totalPages - 1, currentPage + 1)
  if (start > 2) tokens.push('ellipsis-left')
  for (let p = start; p <= end; p += 1) {
    tokens.push(p)
  }
  if (end < totalPages - 1) tokens.push('ellipsis-right')
  tokens.push(totalPages)
  return tokens
}

export function AccountsPage({
  urlSearch,
  onUpdateUrlSearch,
}: AccountsPageProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()
  const isMobile = useIsMobileViewport()
  const isMidNarrow = useIsMidNarrowViewport()
  const isShortViewport = useMediaQuery('(max-height: 440px)')
  const inlineBulk = !isMobile && isShortViewport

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

  const committedSearchRef = useRef(committedSearch)
  const isComposingRef = useRef(false)
  const debounceTimerRef = useRef<number | null>(null)
  const urlStateRef = useRef({ channel, status, page, pageSize })

  useEffect(() => {
    committedSearchRef.current = committedSearch
  }, [committedSearch])

  useEffect(() => {
    urlStateRef.current = { channel, status, page, pageSize }
  }, [channel, status, page, pageSize])

  useEffect(() => {
    return () => {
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

  // 5. 只读详情抽屉（不写入或修改浏览器历史，以短期修订号隔离缓存键）
  const [detailTarget, setDetailTarget] = useState<{
    id: string | null
    revision: number
  }>({ id: null, revision: 0 })
  const [scopeDialogOpen, setScopeDialogOpen] = useState(false)
  const [isSyncingUrl, setIsSyncingUrl] = useState(false)
  const urlSyncTokenRef = useRef(0)

  const handleOpenDetail = useCallback((id: string) => {
    setDetailTarget((prev) => ({ id, revision: prev.revision + 1 }))
  }, [])

  const handleCloseDetail = useCallback(() => {
    setDetailTarget((prev) => ({ id: null, revision: prev.revision }))
  }, [])

  // 协调私有筛选与异步路由切换：当两者同时变化时等待路由落定再一次性发请求，杜绝中间态双发
  const runCoordinatedUrlUpdate = useCallback(
    (next: AccountsUrlSearch, options?: { replace?: boolean }) => {
      const result = onUpdateUrlSearch(next, options)
      if (result && typeof (result as Promise<unknown>).then === 'function') {
        const token = ++urlSyncTokenRef.current
        setIsSyncingUrl(true)
        void (result as Promise<unknown>).finally(() => {
          if (urlSyncTokenRef.current === token) {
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
    }
    window.addEventListener('popstate', handlePopState)
    return () => window.removeEventListener('popstate', handlePopState)
  }, [])

  // 6. 可取消异步列表查询（严格不含 search/group 原文，仅以 filterRevision 隔离）
  const accountsQuery = useQuery({
    queryKey: [
      'accounts',
      session.sessionEpoch,
      channel,
      status,
      page,
      pageSize,
      filterRevision,
    ],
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

  // 越界页码自动回落至数据源返回的有效页（同步写入有效页缓存 + replace，无闪烁无重复请求）
  useEffect(() => {
    if (!data) return
    if (data.page !== page && data.pageSize === pageSize) {
      queryClient.setQueryData(
        [
          'accounts',
          session.sessionEpoch,
          channel,
          status,
          data.page,
          pageSize,
          filterRevision,
        ],
        data,
      )
      onUpdateUrlSearch(
        buildAccountsSearch({
          channel,
          status,
          page: data.page,
          pageSize,
        }),
        { replace: true },
      )
    }
  }, [
    data,
    page,
    pageSize,
    channel,
    status,
    filterRevision,
    session.sessionEpoch,
    queryClient,
    onUpdateUrlSearch,
  ])

  // 7. 本页选择集：按查询作用域自然隔离（不含关键词/分组原文），视图切换保留，刷新后自动与当页取交集
  const selectionScopeKey = `${session.sessionEpoch}|${channel}|${status}|${page}|${pageSize}|${filterRevision}`
  // 仅已提交的查询范围变化时回顶；刷新、勾选、开关抽屉不改变滚动位置。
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

  const [selectionState, setSelectionState] = useState<{
    scopeKey: string
    ids: Set<string>
    anchorId: string | null
  }>({
    scopeKey: selectionScopeKey,
    ids: new Set(),
    anchorId: null,
  })

  const scopedRawIds =
    selectionState.scopeKey === selectionScopeKey
      ? selectionState.ids
      : EMPTY_ID_SET
  const scopedAnchorId =
    selectionState.scopeKey === selectionScopeKey
      ? selectionState.anchorId
      : null

  const effectiveSelectedIds = useMemo<ReadonlySet<string>>(() => {
    if (!data || scopedRawIds.size === 0) return EMPTY_ID_SET
    const present = new Set(data.items.map((item) => item.id))
    const intersection = new Set<string>()
    scopedRawIds.forEach((id) => {
      if (present.has(id)) {
        intersection.add(id)
      }
    })
    return intersection
  }, [data, scopedRawIds])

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
    if (!floatingBulk || !list || !content || list.scrollHeight <= list.clientHeight) return
    if (content.getBoundingClientRect().bottom <= list.getBoundingClientRect().bottom) {
      list.scrollTop = list.scrollHeight - list.clientHeight
    }
  }, [floatingBulk])

  const handleClearSelection = useCallback(() => {
    setSelectionState({
      scopeKey: selectionScopeKey,
      ids: new Set(),
      anchorId: null,
    })
    setScopeDialogOpen(false)
  }, [selectionScopeKey])

  // 无顶层浮层打开时，按 Esc 清除当前页勾选
  useEffect(() => {
    if (effectiveSelectedIds.size === 0) return
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented) return
      if (
        detailTarget.id !== null ||
        effectiveMobileFilterOpen ||
        effectiveScopeDialogOpen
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
    detailTarget.id,
    effectiveMobileFilterOpen,
    effectiveScopeDialogOpen,
    handleClearSelection,
  ])

  const handleToggleRow = useCallback(
    (id: string, checked: boolean, shiftKey: boolean) => {
      const nextIds = new Set(effectiveSelectedIds)
      if (shiftKey && scopedAnchorId) {
        const anchorIdx = items.findIndex((item) => item.id === scopedAnchorId)
        const currentIdx = items.findIndex((item) => item.id === id)
        if (anchorIdx >= 0 && currentIdx >= 0) {
          const [start, end] =
            anchorIdx < currentIdx
              ? [anchorIdx, currentIdx]
              : [currentIdx, anchorIdx]
          for (let idx = start; idx <= end; idx += 1) {
            const row = items[idx]
            if (!row) continue
            if (checked) {
              nextIds.add(row.id)
            } else {
              nextIds.delete(row.id)
            }
          }
          setSelectionState({
            scopeKey: selectionScopeKey,
            ids: nextIds,
            anchorId: scopedAnchorId,
          })
          return
        }
      }

      if (checked) {
        nextIds.add(id)
      } else {
        nextIds.delete(id)
      }
      setSelectionState({
        scopeKey: selectionScopeKey,
        ids: nextIds,
        anchorId: id,
      })
    },
    [effectiveSelectedIds, items, scopedAnchorId, selectionScopeKey],
  )

  const handleToggleAllPage = useCallback(
    (checked: boolean) => {
      setSelectionState({
        scopeKey: selectionScopeKey,
        ids: checked ? new Set(items.map((item) => item.id)) : new Set(),
        anchorId: null,
      })
    },
    [items, selectionScopeKey],
  )

  // 8. 筛选、分页与视图变更事件处理（直接清空选择，避免副作用级联）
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
    [handleClearSelection, runCoordinatedUrlUpdate],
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

  const handleManualRefresh = async () => {
    if (isFetching) return
    const result = await accountsQuery.refetch()
    if (!result.data) return
    const presentIds = new Set(result.data.items.map((item) => item.id))
    setSelectionState((prev) => {
      if (prev.scopeKey !== selectionScopeKey || prev.ids.size === 0) return prev
      const pruned = new Set([...prev.ids].filter((id) => presentIds.has(id)))
      if (pruned.size === prev.ids.size) return prev
      return {
        scopeKey: prev.scopeKey,
        ids: pruned,
        anchorId: prev.anchorId && presentIds.has(prev.anchorId) ? prev.anchorId : null,
      }
    })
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

  const handlePageSizeChange = (rawValue: string) => {
    const nextSize = parseAccountsPageSize(rawValue) ?? 20
    if (nextSize === pageSize && page === 1) return
    writeAccountsPageSizePreference(nextSize)
    handleClearSelection()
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
    const safeNext = Math.min(Math.max(1, nextPage), data.totalPages)
    if (safeNext === page) return
    handleClearSelection()
    onUpdateUrlSearch(
      buildAccountsSearch({
        channel,
        status,
        page: safeNext,
        pageSize,
      }),
    )
  }

  const hasActiveFilters =
    channel !== 'all' ||
    status !== 'all' ||
    group !== 'all' ||
    committedSearch !== ''

  const activeSheetFilterCount =
    (channel !== 'all' ? 1 : 0) +
    (status !== 'all' ? 1 : 0) +
    (group !== 'all' ? 1 : 0)

  const availableGroups = useMemo(() => {
    const base = data?.availableGroups ?? []
    if (group !== 'all' && !base.includes(group)) {
      return [group, ...base]
    }
    return base
  }, [data?.availableGroups, group])

  const allOnPageSelected =
    items.length > 0 && effectiveSelectedIds.size === items.length
  const someOnPageSelected =
    effectiveSelectedIds.size > 0 && !allOnPageSelected
  const mobileAllChecked: boolean | 'indeterminate' = allOnPageSelected
    ? true
    : someOnPageSelected
      ? 'indeterminate'
      : false

  const scopePillText = data
    ? `筛选 ${data.filteredTotal} / 渠道 ${data.channelTotal} / 已选 ${effectiveSelectedIds.size}`
    : isInitialError
      ? '范围读取失败'
      : '加载范围中…'

  const paginationSummaryText = (() => {
    if (!data) {
      return isInitialError ? '分页暂不可用' : '正在统计分页…'
    }
    if (data.filteredTotal === 0) {
      return '共 0 条'
    }
    const start = (data.page - 1) * data.pageSize + 1
    const end = Math.min(data.filteredTotal, start + data.items.length - 1)
    return `第 ${start}–${end} 条，共 ${data.filteredTotal} 条`
  })()

  const totalPages = data?.totalPages ?? 1
  const currentPage = data?.page ?? page
  const pageTokens = buildPageTokens(currentPage, totalPages)
  const showTable = effectiveView === 'compact' && !isInitialError
  const isEmpty = Boolean(data) && items.length === 0
  const bulkBar = (
    <BulkActionBar
      inline={inlineBulk}
      selectedItems={selectedItems}
      scopeDialogOpen={effectiveScopeDialogOpen}
      onScopeDialogOpenChange={setScopeDialogOpen}
      onClearSelection={handleClearSelection}
    />
  )
  const refreshButton = (
    <RefreshButton label="刷新账号列表" disabled={isFetching} onRefresh={handleManualRefresh} />
  )
  const clearFilters = hasActiveFilters && (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="清除全部筛选"
          onClick={handleClearAllFilters}
          className="shrink-0 text-[var(--primary-text)] hover:bg-[var(--primary-soft)] hover:text-[var(--primary-text)]"
        >
          <FunnelX className="size-4" aria-hidden="true" />
        </Button>
      </TooltipTrigger>
      <TooltipContent side="bottom">清除全部筛选</TooltipContent>
    </Tooltip>
  )

  return (
    <div
      className={cn(
        'flex w-full min-w-0 flex-col gap-3',
        !isMobile && 'min-h-0 flex-1 [@media(max-height:480px)]:gap-1.5',
      )}
    >
      {/* 工具栏：桌面双行无横线；移动紧凑栏 + 底部筛选面板 */}
      <section aria-label="账号筛选与工具栏" className="flex shrink-0 flex-col gap-2">
        {isMobile ? (
          <>
            <div className="flex items-center gap-2">
              <div className="relative min-w-0 flex-1">
                <Search
                  className="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                  aria-hidden="true"
                />
                <Input
                  value={searchInput}
                  aria-label="搜索账号"
                  placeholder="搜索账号标识、ID 或分组..."
                  className="pl-8 pr-8"
                  onCompositionStart={() => {
                    isComposingRef.current = true
                    if (debounceTimerRef.current !== null) {
                      window.clearTimeout(debounceTimerRef.current)
                      debounceTimerRef.current = null
                    }
                  }}
                  onCompositionEnd={(event) => {
                    isComposingRef.current = false
                    scheduleSearchCommit(event.currentTarget.value)
                  }}
                  onChange={(event) => {
                    const nextVal = event.target.value
                    setSearchInput(nextVal)
                    if (!isComposingRef.current) {
                      scheduleSearchCommit(nextVal)
                    }
                  }}
                  onKeyDown={(event) => {
                    if (
                      event.key === 'Enter' &&
                      !isComposingRef.current &&
                      !event.nativeEvent.isComposing
                    ) {
                      event.preventDefault()
                      commitSearchValue(searchInput)
                    }
                  }}
                />
                {searchInput.length > 0 && (
                  <button
                    type="button"
                    aria-label="清空搜索关键词"
                    onClick={() => {
                      setSearchInput('')
                      commitSearchValue('')
                    }}
                    className="absolute right-1.5 top-1/2 inline-flex h-6 w-6 -translate-y-1/2 items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--elevated)] hover:text-[var(--foreground)] cursor-pointer"
                  >
                    <X className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                )}
              </div>

              <Button
                variant={activeSheetFilterCount > 0 ? 'subtle' : 'secondary'}
                size="md"
                onClick={() => setMobileFilterOpen(true)}
                aria-label={
                  activeSheetFilterCount > 0
                    ? `筛选（已选 ${activeSheetFilterCount} 项）`
                    : '筛选'
                }
                className="shrink-0 px-3"
              >
                <SlidersHorizontal className="h-3.5 w-3.5" aria-hidden="true" />
                <span>筛选</span>
                {activeSheetFilterCount > 0 && (
                  <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-[var(--primary-solid)] px-1 text-[11px] font-semibold text-[var(--primary-solid-foreground)] num-tabular">
                    {activeSheetFilterCount}
                  </span>
                )}
              </Button>

              {refreshButton}
            </div>

            <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2">
              <label className="inline-flex items-center gap-2 text-[12px] font-medium text-[var(--foreground)] cursor-pointer select-none">
                <Checkbox
                  checked={mobileAllChecked}
                  disabled={items.length === 0 || isInitialLoading}
                  aria-label="全选本页"
                  onCheckedChange={(checked) =>
                    handleToggleAllPage(checked === true)
                  }
                />
                <span>全选本页</span>
              </label>

              <div className="flex flex-wrap items-center gap-2">
                <span
                  role="status"
                  aria-live="polite"
                  className="inline-flex items-center rounded-md border border-[var(--border)] bg-[var(--elevated)] px-2 py-0.5 text-[12px] text-[var(--muted-foreground)] num-tabular"
                >
                  {scopePillText}
                </span>

                {clearFilters}
              </div>
            </div>
          </>
        ) : (
          <div className="space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2.5 shadow-[var(--shadow-sm)] [@media(max-height:480px)]:space-y-1 [@media(max-height:480px)]:py-1">
            {/* DawmUI 四象限工具栏 Row 1：弹性搜索 + 32px 自定义下拉 + 按需 FunnelX */}
            <div className="flex items-center gap-2">
              <div className="relative w-[220px] min-w-0 transition-[width] duration-200 ease-out focus-within:w-[272px]">
                <Search
                  className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                  aria-hidden="true"
                />
                <Input
                  value={searchInput}
                  aria-label="搜索账号"
                  placeholder="搜索账号标识、ID 或分组..."
                  className="h-8 pl-8 pr-7 text-[13px]"
                  onCompositionStart={() => {
                    isComposingRef.current = true
                    if (debounceTimerRef.current !== null) {
                      window.clearTimeout(debounceTimerRef.current)
                      debounceTimerRef.current = null
                    }
                  }}
                  onCompositionEnd={(event) => {
                    isComposingRef.current = false
                    scheduleSearchCommit(event.currentTarget.value)
                  }}
                  onChange={(event) => {
                    const nextVal = event.target.value
                    setSearchInput(nextVal)
                    if (!isComposingRef.current) {
                      scheduleSearchCommit(nextVal)
                    }
                  }}
                  onKeyDown={(event) => {
                    if (
                      event.key === 'Enter' &&
                      !isComposingRef.current &&
                      !event.nativeEvent.isComposing
                    ) {
                      event.preventDefault()
                      commitSearchValue(searchInput)
                    }
                  }}
                />
                {searchInput.length > 0 && (
                  <button
                    type="button"
                    aria-label="清空搜索关键词"
                    onClick={() => {
                      setSearchInput('')
                      commitSearchValue('')
                    }}
                    className="absolute right-1 top-1/2 inline-flex h-6 w-6 -translate-y-1/2 items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)] cursor-pointer"
                  >
                    <X className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                )}
              </div>

              <Select
                value={status}
                onValueChange={(value) =>
                  handleStatusChange(value as AccountStatusFilter)
                }
              >
                <SelectTrigger aria-label="筛选状态" className="h-8 w-[96px] shrink-0 px-2 text-[12.5px] lg:w-[112px]">
                  <SelectValue placeholder="全部状态" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部状态</SelectItem>
                  <SelectItem value="normal">正常</SelectItem>
                  <SelectItem value="limited">限流</SelectItem>
                  <SelectItem value="abnormal">异常</SelectItem>
                  <SelectItem value="disabled">禁用</SelectItem>
                </SelectContent>
              </Select>

              <Select
                value={channel}
                onValueChange={(value) =>
                  handleChannelChange(value as AccountChannelFilter)
                }
              >
                <SelectTrigger aria-label="筛选渠道" className="h-8 w-[100px] shrink-0 px-2 text-[12.5px] lg:w-[120px]">
                  <SelectValue placeholder="全部渠道" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部渠道</SelectItem>
                  <SelectItem value="chatgpt">ChatGPT</SelectItem>
                  <SelectItem value="vivify">Vivify</SelectItem>
                  <SelectItem value="igly">igly</SelectItem>
                </SelectContent>
              </Select>

              <Select value={group} onValueChange={handleGroupChange}>
                <SelectTrigger
                  aria-label="筛选分组"
                  title={group === 'all' ? '全部分组' : group}
                  className="h-8 w-[124px] shrink-0 px-2 text-[12.5px] lg:w-[164px]"
                >
                  <SelectValue placeholder="全部分组" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部分组</SelectItem>
                  {availableGroups.map((groupName) => (
                    <SelectItem
                      key={groupName}
                      value={groupName}
                      title={groupName}
                    >
                      <span className="block max-w-[260px] truncate">
                        {groupName}
                      </span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <div className="size-8 shrink-0">{clearFilters}</div>
            </div>

            {/* DawmUI 四象限工具栏 Row 2：无横线，左 28px 竖条只读统计胶囊，右齐高维护簇 */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div
                role="status"
                aria-live="polite"
                className="inline-flex h-7 items-center gap-2 rounded-full border border-[var(--border)] bg-[var(--canvas)]/65 px-3 text-[12px] text-[var(--muted-foreground)] num-tabular"
              >
                <span
                  className="h-3 w-[2.5px] shrink-0 rounded-full bg-[var(--primary)]"
                  aria-hidden="true"
                />
                <span>{scopePillText}</span>
              </div>

              {inlineBulk && bulkBar}
              <div className="flex items-center gap-1">
                {refreshButton}
                <Select
                  value={desktopViewPref.view}
                  onValueChange={(value) => handleDesktopViewChange(value as AccountsViewMode)}
                >
                  <SelectTrigger
                    aria-label="切换桌面展示视图"
                    title={desktopViewPref.view === 'compact' ? '视图：表格' : '视图：卡片'}
                    className="h-[30px] gap-1 rounded-md border-0 bg-transparent px-1.5 text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                  >
                    {desktopViewPref.view === 'compact' ? (
                      <Table2 className="size-4" aria-hidden="true" />
                    ) : (
                      <LayoutGrid className="size-4" aria-hidden="true" />
                    )}
                    <span className="sr-only"><SelectValue /></span>
                  </SelectTrigger>
                  <SelectContent className="min-w-32" align="end">
                    <SelectItem value="compact">表格</SelectItem>
                    <SelectItem value="cards">卡片</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
          </div>
        )}
      </section>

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
                {accountsQuery.error instanceof Error
                  ? accountsQuery.error.message
                  : '请稍后重试读取当前筛选范围。'}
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
      <div className={cn('relative min-w-0', !isMobile && 'flex min-h-0 flex-1 flex-col')}>
        <div
          ref={listRef}
          role="region"
          aria-label="账号列表内容"
          aria-busy={isInitialLoading}
          className={cn(
            'flex min-w-0 flex-col',
            !isMobile && 'console-scroll min-h-0 flex-1 overflow-auto overscroll-contain',
            showTable && 'table-scroll-container scroll-pt-9',
            (showTable || isEmpty) && 'rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]',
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
                  账号列表读取失败
                </h2>
                <p className="max-w-md text-[12px] text-[var(--muted-foreground)]">
                  {accountsQuery.error instanceof Error
                    ? accountsQuery.error.message
                    : '未能读取模拟账号列表，请重试。'}
                </p>
              </div>
              <Button
                variant="primary"
                size="sm"
                disabled={isFetching}
                onClick={() => void handleManualRefresh()}
              >
                重试
              </Button>
            </div>
          ) : showTable ? (
            <AccountsTable
              items={items}
              selectedIds={effectiveSelectedIds}
              isMidNarrow={isMidNarrow}
              isInitialLoading={isInitialLoading}
              showSkeleton={showInitialSkeleton}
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
              <Inbox className="size-8 text-[var(--subtle-foreground)] [@media(max-height:440px)]:hidden" aria-hidden="true" />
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

      {/* DawmUI 扁平分页器（.dk-pager-bar）：不另包卡片，以贯通细线与表体呼吸分隔 */}
      <footer
        aria-label="账号列表分页"
        className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] py-3 text-[12.5px] [@media(max-height:480px)]:py-1"
      >
        <div className="text-[var(--muted-foreground)] num-tabular">
          {paginationSummaryText}
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <Select
            value={String(pageSize)}
            onValueChange={handlePageSizeChange}
          >
            <SelectTrigger
              aria-label="每页显示条数"
              className="h-8 w-[108px] px-2.5 text-[12px]"
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {ALLOWED_ACCOUNT_PAGE_SIZES.map((size) => (
                <SelectItem key={size} value={String(size)}>
                  每页 {size} 条
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <nav aria-label="分页导航" className="flex items-center gap-1.5">
            <Button
              variant="outline"
              size="sm"
              aria-label="上一页"
              disabled={!data || currentPage <= 1}
              onClick={() => handlePageChange(currentPage - 1)}
              className="size-8 bg-[var(--card)] p-0 shadow-[var(--shadow-sm)]"
            >
              <ChevronLeft className="h-3.5 w-3.5" aria-hidden="true" />
            </Button>

            {pageTokens.map((token) =>
              typeof token === 'number' ? (
                <Button
                  key={token}
                  variant={token === currentPage ? 'primary' : 'outline'}
                  size="sm"
                  aria-label={`第 ${token} 页`}
                  aria-current={token === currentPage ? 'page' : undefined}
                  disabled={!data}
                  onClick={() => handlePageChange(token)}
                  className={cn(
                    'h-8 min-w-8 px-2 num-tabular shadow-[var(--shadow-sm)]',
                    token !== currentPage && 'bg-[var(--card)]',
                  )}
                >
                  {token}
                </Button>
              ) : (
                <span
                  key={token}
                  aria-hidden="true"
                  className="px-1 text-[12px] text-[var(--muted-foreground)]"
                >
                  …
                </span>
              ),
            )}

            <Button
              variant="outline"
              size="sm"
              aria-label="下一页"
              disabled={!data || currentPage >= totalPages}
              onClick={() => handlePageChange(currentPage + 1)}
              className="size-8 bg-[var(--card)] p-0 shadow-[var(--shadow-sm)]"
            >
              <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
            </Button>
          </nav>
        </div>
      </footer>

      {/* 移动端底部筛选草稿面板 */}
      <MobileFilterSheet
        open={effectiveMobileFilterOpen}
        activeFilters={{ channel, status, group }}
        availableGroups={availableGroups}
        onOpenChange={setMobileFilterOpen}
        onApply={handleApplyMobileFilters}
      />

      {/* 只读详情抽屉（桌面右侧 / 移动底部，关闭精准回焦触发按钮或列表标题） */}
      <AccountDetailDrawer
        accountId={detailTarget.id}
        requestRevision={detailTarget.revision}
        isMobile={isMobile}
        onClose={handleCloseDetail}
      />
    </div>
  )
}

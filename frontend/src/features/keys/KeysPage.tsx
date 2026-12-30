import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  FunnelX,
  Inbox,
  Plus,
  RefreshCw,
  Search,
  ShieldAlert,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  ApiKeyDeleteResult,
  ApiKeyListSnapshot,
  ApiKeyMutationResult,
  ApiKeyRecord,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import {
  useIsMidNarrowViewport,
  useIsMobileViewport,
} from '@/hooks/useMediaQuery'
import { useUnsavedGuard } from '@/hooks/useUnsavedGuard'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import {
  ALLOWED_KEYS_PAGE_SIZES,
  DEFAULT_KEYS_PAGE_SIZE,
  parseKeysPageSize,
  writeKeysPageSizePreference,
  type KeysPageSize,
} from '@/lib/preferences'
import {
  buildKeysSearch,
  resolveNormalizedKeysSearch,
  type KeysStatusFilter,
  type KeysUrlSearch,
} from '@/lib/routes'
import { cn } from '@/lib/utils'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { DataTablePagination } from '@/components/console/DataTablePagination'
import { StatPills, type StatPillItem } from '@/components/console/StatPills'
import {
  TableColumnMenu,
  usePersistedColumnVisibility,
  type TableColumnMenuOption,
} from '@/components/console/TableColumnMenu'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { RefreshButton } from '@/components/ui/refresh-button'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import {
  KeyConflictDiffDialog,
  type KeyConflictState,
} from './KeyConflictDiffDialog'
import {
  KeyFormDrawer,
  type KeyDrawerErrorBanner,
  type KeyDrawerSession,
} from './KeyFormDrawer'
import {
  KeySecretModal,
  type OneTimeSecretModalState,
} from './KeySecretModal'
import { KeysCards } from './KeysCards'
import { KeysTable } from './KeysTable'
import {
  FALLBACK_CHANNEL_CATALOG,
  POST_WRITE_RELOAD_FAILED_NOTICE,
  SECRET_ONE_TIME_WARNING,
  buildApiKeyCreateInput,
  buildChannelLabelMap,
  classifyKeyWriteError,
  filterApiKeys,
  generateKeyIdempotencyKey,
  mergeApiKeyUsageFromPrevious,
  resolveSafeKeyReadErrorMessage,
  restoreKeyOverlayFocus,
  sliceApiKeysPage,
  type ApiKeyPatchFields,
  type KeyFormDraft,
  type KeyWriteErrorKind,
} from './keysHelpers'

export interface KeysPageProps {
  urlSearch: KeysUrlSearch
  onUpdateUrlSearch: (
    next: KeysUrlSearch,
    options?: { replace?: boolean },
  ) => void | Promise<unknown>
}

interface ScopedState<T> {
  readonly epoch: number
  readonly data: T
}

type RowConfirmAction =
  | {
      readonly kind: 'toggle'
      readonly item: ApiKeyRecord
      readonly targetEnabled: boolean
      readonly baseGeneration: number
    }
  | {
      readonly kind: 'rotate'
      readonly item: ApiKeyRecord
      readonly baseGeneration: number
    }
  | {
      readonly kind: 'delete'
      readonly item: ApiKeyRecord
      readonly baseGeneration: number
    }

interface PageWriteNotice {
  readonly kind: KeyWriteErrorKind | 'missing_key'
  readonly title: string
  readonly message: string
}

const EMPTY_KEYS: readonly ApiKeyRecord[] = []

function escapeKeySelectorAttr(value: string): string {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') {
    return CSS.escape(value)
  }
  return value.replace(/["\\]/g, '\\$&')
}

function isKeyFocusTargetAvailable(el: HTMLElement): boolean {
  if (!el.isConnected) return false
  if (
    el.hasAttribute('disabled') ||
    el.getAttribute('aria-disabled') === 'true'
  ) {
    return false
  }
  if (
    el.hidden ||
    el.closest('[hidden]') ||
    el.getAttribute('aria-hidden') === 'true'
  ) {
    return false
  }
  if (
    typeof window !== 'undefined' &&
    typeof window.getComputedStyle === 'function'
  ) {
    const style = window.getComputedStyle(el)
    if (style.display === 'none' || style.visibility === 'hidden') {
      return false
    }
  }
  return true
}

const KEYS_DEFAULT_COLUMNS: Record<string, boolean> = {
  auth: true,
  ip: true,
  usage: true,
  activity: true,
}

const KEYS_COLUMN_OPTIONS: readonly TableColumnMenuOption[] = [
  { id: 'name', label: '密钥名称 / 前缀', locked: true },
  { id: 'status', label: '状态', locked: true },
  { id: 'auth', label: '渠道 / 线路授权' },
  { id: 'ip', label: '单钥 IP 限制' },
  { id: 'usage', label: '累计调用统计' },
  { id: 'activity', label: '最近使用 / 轮换' },
  { id: 'actions', label: '操作', locked: true },
]

export function KeysPage({ urlSearch, onUpdateUrlSearch }: KeysPageProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()

  const isMobile = useIsMobileViewport()
  const isMidNarrow = useIsMidNarrowViewport()
  const columnVisibility = usePersistedColumnVisibility(
    'keys',
    KEYS_DEFAULT_COLUMNS,
  )

  const canManage =
    dataSource.mode === 'real' &&
    typeof dataSource.createApiKey === 'function' &&
    typeof dataSource.updateApiKey === 'function' &&
    typeof dataSource.rotateApiKey === 'function' &&
    typeof dataSource.deleteApiKey === 'function'

  // 1. URL 白名单查询参数与页长偏好规范化（共享链接不覆写本地页长偏好）
  const status: KeysStatusFilter = urlSearch.status ?? 'all'
  const urlPage = urlSearch.page ?? 1
  const normalizedResolution = resolveNormalizedKeysSearch(urlSearch)
  const pageSize: KeysPageSize =
    urlSearch.page_size ??
    normalizedResolution.normalized.page_size ??
    DEFAULT_KEYS_PAGE_SIZE

  // 2. 私有内存搜索状态（IME 安全，绝不进入 URL、history.state 或 Query 缓存键）
  const [searchInput, setSearchInput] = useState('')
  const [committedSearch, setCommittedSearch] = useState('')
  const isComposingRef = useRef(false)
  const listScrollRef = useRef<HTMLDivElement | null>(null)

  // 3. 受会话代次隔离的业务与敏感状态
  const [drawerScoped, setDrawerScoped] =
    useState<ScopedState<KeyDrawerSession> | null>(null)
  const [drawerDirty, setDrawerDirty] = useState(false)
  const [drawerError, setDrawerError] = useState<KeyDrawerErrorBanner | null>(
    null,
  )
  const [outcomeUnknownLocked, setOutcomeUnknownLocked] = useState(false)
  const [secretModalScoped, setSecretModalScoped] =
    useState<ScopedState<OneTimeSecretModalState> | null>(null)
  const [conflictScoped, setConflictScoped] =
    useState<ScopedState<KeyConflictState> | null>(null)
  const [rowConfirmScoped, setRowConfirmScoped] =
    useState<ScopedState<RowConfirmAction> | null>(null)
  const [isWriting, setIsWriting] = useState(false)
  const [postWriteReloadFailed, setPostWriteReloadFailed] = useState(false)
  const [pageWriteNotice, setPageWriteNotice] =
    useState<PageWriteNotice | null>(null)

  const drawerSeqRef = useRef(0)
  const opSeqRef = useRef(0)
  const conflictSeqRef = useRef(0)
  const submittingRef = useRef(false)
  const mountedRef = useRef(true)
  const activeWriteAbortRef = useRef<AbortController | null>(null)
  const currentDraftRef = useRef<KeyFormDraft | null>(null)
  const sessionEpochRef = useRef(session.sessionEpoch)
  const authenticatedRef = useRef(session.authenticated)

  useLayoutEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
    authenticatedRef.current = session.authenticated
  })

  const abortActiveWrite = useCallback(() => {
    if (activeWriteAbortRef.current) {
      activeWriteAbortRef.current.abort()
      activeWriteAbortRef.current = null
    }
  }, [])

  // 在 pagehide / 会话清理当帧同步擦除 DOM 中一次性明文输入框，避免 BFCache 在 React 提交前截获明文快照
  const clearDomSecretInput = useCallback(() => {
    if (typeof document === 'undefined') return
    const byId = document.getElementById('one-time-secret-input')
    const secretEl =
      byId instanceof HTMLInputElement
        ? byId
        : document.querySelector<HTMLInputElement>(
            'input[aria-label="一次性完整密钥明文"]',
          )
    if (secretEl) {
      secretEl.value = ''
      secretEl.defaultValue = ''
    }
  }, [])

  const wipeAllSensitiveAndDraftState = useCallback(() => {
    opSeqRef.current += 1
    conflictSeqRef.current += 1
    abortActiveWrite()
    submittingRef.current = false
    currentDraftRef.current = null
    clearDomSecretInput()
    setIsWriting(false)
    setSecretModalScoped(null)
    setDrawerScoped(null)
    setDrawerDirty(false)
    setDrawerError(null)
    setOutcomeUnknownLocked(false)
    setConflictScoped(null)
    setRowConfirmScoped(null)
  }, [abortActiveWrite, clearDomSecretInput])

  // 订阅认证会话变化：一旦 sessionEpoch 切换或登出/失效，立即清空敏感状态并中止在途写请求
  useEffect(() => {
    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    return auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        wipeAllSensitiveAndDraftState()
        setPostWriteReloadFailed(false)
        setPageWriteNotice(null)
      }
    })
  }, [auth, wipeAllSensitiveAndDraftState])

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      opSeqRef.current += 1
      conflictSeqRef.current += 1
      abortActiveWrite()
    }
  }, [abortActiveWrite])

  // 当前会话有效的视图状态（即便 React 仍在渲染会话切换当帧，也绝不泄出旧代敏感内容）
  const activeDrawer =
    session.authenticated && drawerScoped?.epoch === session.sessionEpoch
      ? drawerScoped.data
      : null
  const activeSecretModal =
    session.authenticated && secretModalScoped?.epoch === session.sessionEpoch
      ? secretModalScoped.data
      : null
  const activeConflict =
    session.authenticated && conflictScoped?.epoch === session.sessionEpoch
      ? conflictScoped.data
      : null
  const activeRowConfirm =
    session.authenticated && rowConfirmScoped?.epoch === session.sessionEpoch
      ? rowConfirmScoped.data
      : null

  const lastRowConfirmRef = useRef<{
    keyId: string
    kind: RowConfirmAction['kind']
  } | null>(null)
  const wasRowConfirmOpenRef = useRef(false)

  useLayoutEffect(() => {
    if (activeRowConfirm) {
      lastRowConfirmRef.current = {
        keyId: activeRowConfirm.item.id,
        kind: activeRowConfirm.kind,
      }
    }
  }, [activeRowConfirm])

  // 4. 统一离页与草稿守卫（脏表单 / 一次性明文弹窗 / 在途写操作）
  const guardActive =
    (activeDrawer !== null && drawerDirty) ||
    activeSecretModal !== null ||
    isWriting

  const guardDialogCopy = useMemo(() => {
    if (activeSecretModal !== null) {
      return {
        title: '尚未关闭一次性密钥弹窗',
        description:
          '离开当前页面将立即清空一次性完整密钥明文，且之后无法再次查看。',
        warningNote: SECRET_ONE_TIME_WARNING,
        confirmLabel: '确认清空并离开',
        cancelLabel: '留在当前弹窗',
        confirmVariant: 'destructive' as const,
      }
    }
    if (isWriting) {
      return {
        title: '密钥写入操作正在处理中',
        description:
          '离开页面不会撤销已提交至服务端的请求，且无法继续展示本次返回的一次性密钥。',
        confirmLabel: '仍要离开',
        cancelLabel: '等待完成',
        confirmVariant: 'destructive' as const,
      }
    }
    return {
      title: '放弃未保存的密钥修改？',
      description: '当前表单存在尚未保存的更改，继续操作将丢弃这些未保存内容。',
      confirmLabel: '放弃并继续',
      cancelLabel: '继续编辑',
      confirmVariant: 'destructive' as const,
    }
  }, [activeSecretModal, isWriting])

  const guard = useUnsavedGuard({
    active: guardActive,
    bypass: !session.authenticated,
    shouldBypass: () => !auth.getSession().authenticated,
    guardSearchChange: true,
    onDiscard: wipeAllSensitiveAndDraftState,
    onForcedBypass: wipeAllSensitiveAndDraftState,
    onPageHide: () => {
      opSeqRef.current += 1
      conflictSeqRef.current += 1
      abortActiveWrite()
      submittingRef.current = false
      setIsWriting(false)
      clearDomSecretInput()
      setSecretModalScoped(null)
    },
    onBFCacheRestore: () => {
      opSeqRef.current += 1
      conflictSeqRef.current += 1
      abortActiveWrite()
      submittingRef.current = false
      setIsWriting(false)
      clearDomSecretInput()
      setSecretModalScoped(null)
      void auth.recheckSession()
    },
    dialog: guardDialogCopy,
  })

  const runWithoutGuardRef = useRef(guard.runWithoutGuard)
  useLayoutEffect(() => {
    runWithoutGuardRef.current = guard.runWithoutGuard
  })

  // 裸 /keys 或未显式传 page_size 时，用 replace: true 规范化当前历史项（不触发未保存守卫）
  const lastNormalizedSigRef = useRef<string | null>(null)
  useEffect(() => {
    if (urlSearch.page_size !== undefined) {
      lastNormalizedSigRef.current = null
      return
    }
    const sig = `${urlSearch.status ?? ''}|${urlSearch.page ?? ''}`
    if (lastNormalizedSigRef.current === sig) return
    const { normalized, needsReplace } = resolveNormalizedKeysSearch(urlSearch)
    if (needsReplace) {
      lastNormalizedSigRef.current = sig
      void runWithoutGuardRef.current(() =>
        onUpdateUrlSearch(normalized, { replace: true }),
      )
    }
  }, [urlSearch, onUpdateUrlSearch])

  // 5. 数据查询（TanStack Query 仅保存安全投影，绝不缓存明文 key）
  const keysQueryKey = useMemo(
    () => ['api-keys', session.sessionEpoch] as const,
    [session.sessionEpoch],
  )

  const keysQuery = useQuery({
    queryKey: keysQueryKey,
    queryFn: ({ signal }) => {
      if (typeof dataSource.listApiKeys !== 'function') {
        throw new Error('当前数据源未提供应用密钥列表读取能力。')
      }
      return dataSource.listApiKeys(signal)
    },
    enabled: session.authenticated && typeof dataSource.listApiKeys === 'function',
    retry: false,
    refetchOnWindowFocus: false,
  })

  const channelsQuery = useQuery({
    queryKey: ['channels', session.sessionEpoch] as const,
    queryFn: ({ signal }) => dataSource.getChannelCatalog(signal),
    enabled: session.authenticated,
    staleTime: 60_000,
    retry: false,
    refetchOnWindowFocus: false,
  })

  const catalogChannels =
    channelsQuery.data?.channels ?? FALLBACK_CHANNEL_CATALOG
  const channelLabelMap = useMemo(
    () => buildChannelLabelMap(catalogChannels),
    [catalogChannels],
  )

  const allItems = keysQuery.data?.items ?? EMPTY_KEYS
  const currentGeneration = keysQuery.data?.generation ?? null
  const hasValidGeneration = isValidGeneration(currentGeneration)
  const writeLocked = !canManage || !hasValidGeneration || isWriting

  // 6. 本地筛选与分页切片
  const statusOnlyItems = useMemo(
    () => filterApiKeys(allItems, status, '', channelLabelMap),
    [allItems, status, channelLabelMap],
  )
  const filteredItems = useMemo(
    () => filterApiKeys(allItems, status, committedSearch, channelLabelMap),
    [allItems, status, committedSearch, channelLabelMap],
  )
  const paged = useMemo(
    () => sliceApiKeysPage(filteredItems, urlPage, pageSize),
    [filteredItems, urlPage, pageSize],
  )

  // 删除或列表缩短导致当前 URL 页码越界时，基于 URL 状态域页数无痕回正（不因私有搜索改写 URL）
  const statusTotalPages = Math.max(
    1,
    Math.ceil(statusOnlyItems.length / Math.max(1, pageSize)),
  )
  useEffect(() => {
    if (!keysQuery.data) return
    if (urlPage > statusTotalPages) {
      void runWithoutGuardRef.current(() =>
        onUpdateUrlSearch(
          buildKeysSearch({ status, page: statusTotalPages, pageSize }),
          { replace: true },
        ),
      )
    }
  }, [keysQuery.data, urlPage, statusTotalPages, status, pageSize, onUpdateUrlSearch])

  const counts = useMemo(() => {
    let enabledCount = 0
    let disabledCount = 0
    for (const item of allItems) {
      if (item.enabled) enabledCount += 1
      else disabledCount += 1
    }
    return {
      total: allItems.length,
      enabled: enabledCount,
      disabled: disabledCount,
      filtered: filteredItems.length,
    }
  }, [allItems, filteredItems.length])

  const hasActiveFilters =
    status !== 'all' || committedSearch.trim().length > 0

  const isInitialLoading = keysQuery.isPending && !keysQuery.data
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)
  const isInitialError = keysQuery.isError && !keysQuery.data
  const isRefreshError = keysQuery.isError && Boolean(keysQuery.data)
  const safeReadErrorMessage = keysQuery.error
    ? resolveSafeKeyReadErrorMessage(keysQuery.error)
    : ''

  // 7. 写后只读重读（同步真实累计用量与最新列表；失败非破坏性提示，绝不重发写请求）
  const syncFollowUpListRead = useCallback(
    async (
      startEpoch: number,
      options?: { clearGenerationOnError?: boolean },
    ): Promise<boolean> => {
      const markGenerationNullOnFailure = () => {
        if (!options?.clearGenerationOnError) return
        queryClient.setQueryData<ApiKeyListSnapshot>(
          ['api-keys', startEpoch],
          (prev) => (prev ? { ...prev, generation: null } : prev),
        )
      }

      if (typeof dataSource.listApiKeys !== 'function') {
        markGenerationNullOnFailure()
        return false
      }
      try {
        const fresh = await dataSource.listApiKeys()
        if (
          !mountedRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return false
        }
        queryClient.setQueryData<ApiKeyListSnapshot>(
          ['api-keys', startEpoch],
          fresh,
        )
        setPostWriteReloadFailed(false)
        return true
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return false
        }
        markGenerationNullOnFailure()
        setPostWriteReloadFailed(true)
        return false
      }
    },
    [auth, dataSource, queryClient],
  )

  /**
   * 写操作成功后安全更新本地缓存：
   * 1. 若命中幂等且返回的 generation 与 currentGeneration 不一致，严禁将旧 items 贴上最新版本号写入缓存；
   *    先将缓存 generation 置为 null 并标记过期，等待后续只读 listApiKeys 刷新；
   * 2. 否则在写入 result.items 前，为已存在密钥保留既有缓存中的非零 usageSummary，
   *    防止后端写后统计查询降级回填 0 且后续只读刷新失败时误显示历史用量清零。
   * 返回值表示是否属于需要清版本兜底的陈旧幂等命中。
   */
  const applyPostWriteCacheUpdate = useCallback(
    (
      startEpoch: number,
      result: Pick<
        ApiKeyMutationResult | ApiKeyDeleteResult,
        'items' | 'generation' | 'currentGeneration' | 'idempotent'
      >,
    ): boolean => {
      const queryKey = ['api-keys', startEpoch] as const
      const isStaleIdempotent =
        result.idempotent && result.generation !== result.currentGeneration

      if (isStaleIdempotent) {
        queryClient.setQueryData<ApiKeyListSnapshot>(queryKey, (prev) =>
          prev ? { ...prev, generation: null } : prev,
        )
        void queryClient.invalidateQueries({ queryKey, refetchType: 'none' })
        return true
      }

      const prevSnapshot = queryClient.getQueryData<ApiKeyListSnapshot>(queryKey)
      const mergedItems = mergeApiKeyUsageFromPrevious(
        result.items,
        prevSnapshot?.items,
      )
      queryClient.setQueryData<ApiKeyListSnapshot>(queryKey, {
        items: mergedItems,
        generation: isValidGeneration(result.currentGeneration)
          ? result.currentGeneration
          : null,
      })
      return false
    },
    [queryClient],
  )

  const handleManualRefresh = useCallback(async () => {
    const startEpoch = sessionEpochRef.current
    const result = await keysQuery.refetch()
    if (
      mountedRef.current &&
      startEpoch === sessionEpochRef.current &&
      !result.isError
    ) {
      setPostWriteReloadFailed(false)
      if (pageWriteNotice?.kind === 'outcome_unknown') {
        setPageWriteNotice(null)
      }
      if (outcomeUnknownLocked) {
        setOutcomeUnknownLocked(false)
        setDrawerError(null)
      }
    }
  }, [keysQuery, pageWriteNotice, outcomeUnknownLocked])

  const handleRefreshVerifyFromDrawer = useCallback(() => {
    void handleManualRefresh()
  }, [handleManualRefresh])

  // 8. URL 筛选与分页交互
  const handleStatusChange = (nextStatus: KeysStatusFilter) => {
    onUpdateUrlSearch(
      buildKeysSearch({ status: nextStatus, page: 1, pageSize }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handlePageChange = (nextPage: number) => {
    onUpdateUrlSearch(
      buildKeysSearch({ status, page: nextPage, pageSize }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handlePageSizeChange = (rawSize: number) => {
    const valid = parseKeysPageSize(rawSize)
    if (!valid) return
    writeKeysPageSizePreference(valid)
    onUpdateUrlSearch(
      buildKeysSearch({ status, page: 1, pageSize: valid }),
    )
    listScrollRef.current?.scrollTo?.({ top: 0 })
  }

  const handleClearFilters = () => {
    setSearchInput('')
    setCommittedSearch('')
    if (status !== 'all') {
      onUpdateUrlSearch(buildKeysSearch({ status: 'all', page: 1, pageSize }))
    }
  }

  // 9. 打开/切换抽屉与行操作（经统一守卫保护脏草稿与明文弹窗）
  const openCreateDrawerImmediate = useCallback(() => {
    const gen = keysQuery.data?.generation ?? null
    if (!canManage || !isValidGeneration(gen)) return
    drawerSeqRef.current += 1
    conflictSeqRef.current += 1
    setSecretModalScoped(null)
    setConflictScoped(null)
    setDrawerError(null)
    setOutcomeUnknownLocked(false)
    setDrawerDirty(false)
    setDrawerScoped({
      epoch: sessionEpochRef.current,
      data: {
        sessionKey: `create:${drawerSeqRef.current}`,
        mode: 'create',
        baseItem: null,
        baseGeneration: gen,
      },
    })
  }, [canManage, keysQuery.data?.generation])

  const openEditDrawerImmediate = useCallback(
    (item: ApiKeyRecord) => {
      const gen = keysQuery.data?.generation ?? null
      drawerSeqRef.current += 1
      conflictSeqRef.current += 1
      setSecretModalScoped(null)
      setConflictScoped(null)
      setDrawerError(null)
      setOutcomeUnknownLocked(false)
      setDrawerDirty(false)
      setDrawerScoped({
        epoch: sessionEpochRef.current,
        data: {
          sessionKey: `edit:${item.id}:${drawerSeqRef.current}`,
          mode: 'edit',
          baseItem: {
            ...item,
            allowedChannels:
              item.allowedChannels === null ? null : [...item.allowedChannels],
            allowedRoutes:
              item.allowedRoutes === null ? null : [...item.allowedRoutes],
            ipAllow: [...item.ipAllow],
            ipDeny: [...item.ipDeny],
            usageSummary: { ...item.usageSummary },
          },
          baseGeneration: isValidGeneration(gen) ? gen : null,
        },
      })
    },
    [keysQuery.data?.generation],
  )

  const closeDrawerImmediate = useCallback(() => {
    opSeqRef.current += 1
    conflictSeqRef.current += 1
    setDrawerScoped(null)
    setDrawerDirty(false)
    setDrawerError(null)
    setOutcomeUnknownLocked(false)
    setConflictScoped(null)
    currentDraftRef.current = null
  }, [])

  const handleOpenCreate = () => {
    guard.requestGuardedAction(openCreateDrawerImmediate)
  }

  const handleOpenEdit = (item: ApiKeyRecord) => {
    if (
      activeDrawer &&
      activeDrawer.mode === 'edit' &&
      activeDrawer.baseItem?.id === item.id
    ) {
      return
    }
    guard.requestGuardedAction(() => openEditDrawerImmediate(item))
  }

  const handleRequestCloseDrawer = () => {
    guard.requestGuardedAction(closeDrawerImmediate)
  }

  const handleRequestToggle = (item: ApiKeyRecord) => {
    const gen = keysQuery.data?.generation ?? null
    if (!canManage || !isValidGeneration(gen) || submittingRef.current) return
    guard.requestGuardedAction(() => {
      setSecretModalScoped(null)
      setRowConfirmScoped({
        epoch: sessionEpochRef.current,
        data: {
          kind: 'toggle',
          item,
          targetEnabled: !item.enabled,
          baseGeneration: gen,
        },
      })
    })
  }

  const handleRequestRotate = (item: ApiKeyRecord) => {
    const gen = keysQuery.data?.generation ?? null
    if (!canManage || !isValidGeneration(gen) || submittingRef.current) return
    guard.requestGuardedAction(() => {
      setSecretModalScoped(null)
      setRowConfirmScoped({
        epoch: sessionEpochRef.current,
        data: {
          kind: 'rotate',
          item,
          baseGeneration: gen,
        },
      })
    })
  }

  const handleRequestDelete = (item: ApiKeyRecord) => {
    const gen = keysQuery.data?.generation ?? null
    if (!canManage || !isValidGeneration(gen) || submittingRef.current) return
    guard.requestGuardedAction(() => {
      setSecretModalScoped(null)
      setRowConfirmScoped({
        epoch: sessionEpochRef.current,
        data: {
          kind: 'delete',
          item,
          baseGeneration: gen,
        },
      })
    })
  }

  // 10. 409 generation_conflict 重载逻辑（严禁自动重放）
  const reloadEditConflict = useCallback(
    async (
      baseItem: ApiKeyRecord,
      baseGeneration: number,
      originalPatch: ApiKeyPatchFields,
      startEpoch: number,
      opSeq: number,
    ) => {
      const conflictSeq = conflictSeqRef.current + 1
      conflictSeqRef.current = conflictSeq

      setConflictScoped({
        epoch: startEpoch,
        data: {
          kind: 'edit',
          phase: 'reloading',
          keyId: baseItem.id,
          baseItem,
          baseGeneration,
          originalPatch,
        },
      })

      if (typeof dataSource.listApiKeys !== 'function') {
        setConflictScoped({
          epoch: startEpoch,
          data: {
            kind: 'edit',
            phase: 'reload_failed',
            keyId: baseItem.id,
            baseItem,
            baseGeneration,
            originalPatch,
            errorMessage: '当前数据源不支持重新拉取密钥列表。',
          },
        })
        return
      }

      try {
        const fresh = await dataSource.listApiKeys()
        if (
          !mountedRef.current ||
          opSeq !== opSeqRef.current ||
          conflictSeq !== conflictSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        queryClient.setQueryData<ApiKeyListSnapshot>(
          ['api-keys', startEpoch],
          fresh,
        )

        const latestItem =
          fresh.items.find((k) => k.id === baseItem.id) ?? null
        if (!latestItem) {
          setConflictScoped({
            epoch: startEpoch,
            data: {
              kind: 'edit',
              phase: 'target_missing',
              keyId: baseItem.id,
              baseItem,
              baseGeneration,
              latestGeneration: fresh.generation,
            },
          })
          return
        }

        if (!isValidGeneration(fresh.generation)) {
          setConflictScoped({
            epoch: startEpoch,
            data: {
              kind: 'edit',
              phase: 'reload_failed',
              keyId: baseItem.id,
              baseItem,
              baseGeneration,
              originalPatch,
              errorMessage:
                '服务端返回的最新密钥列表缺少有效版本号（generation），无法安全重提。',
            },
          })
          return
        }

        setConflictScoped({
          epoch: startEpoch,
          data: {
            kind: 'edit',
            phase: 'ready',
            keyId: baseItem.id,
            baseItem,
            baseGeneration,
            latestItem,
            latestGeneration: fresh.generation,
            originalPatch,
          },
        })
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          opSeq !== opSeqRef.current ||
          conflictSeq !== conflictSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }
        setConflictScoped({
          epoch: startEpoch,
          data: {
            kind: 'edit',
            phase: 'reload_failed',
            keyId: baseItem.id,
            baseItem,
            baseGeneration,
            originalPatch,
            errorMessage: resolveSafeKeyReadErrorMessage(err),
          },
        })
      }
    },
    [auth, dataSource, queryClient],
  )

  const reloadCreateConflict = useCallback(
    async (baseGeneration: number, startEpoch: number, opSeq: number) => {
      const conflictSeq = conflictSeqRef.current + 1
      conflictSeqRef.current = conflictSeq

      setConflictScoped({
        epoch: startEpoch,
        data: {
          kind: 'create',
          phase: 'reloading',
          baseGeneration,
        },
      })

      if (typeof dataSource.listApiKeys !== 'function') {
        setConflictScoped({
          epoch: startEpoch,
          data: {
            kind: 'create',
            phase: 'reload_failed',
            baseGeneration,
            errorMessage: '当前数据源不支持重新拉取密钥列表。',
          },
        })
        return
      }

      try {
        const fresh = await dataSource.listApiKeys()
        if (
          !mountedRef.current ||
          opSeq !== opSeqRef.current ||
          conflictSeq !== conflictSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        queryClient.setQueryData<ApiKeyListSnapshot>(
          ['api-keys', startEpoch],
          fresh,
        )

        if (!isValidGeneration(fresh.generation)) {
          setConflictScoped({
            epoch: startEpoch,
            data: {
              kind: 'create',
              phase: 'reload_failed',
              baseGeneration,
              errorMessage:
                '服务端返回的最新密钥列表缺少有效版本号（generation），已锁定创建提交。',
            },
          })
          return
        }

        setConflictScoped({
          epoch: startEpoch,
          data: {
            kind: 'create',
            phase: 'ready',
            baseGeneration,
            latestGeneration: fresh.generation,
          },
        })
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          opSeq !== opSeqRef.current ||
          conflictSeq !== conflictSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }
        setConflictScoped({
          epoch: startEpoch,
          data: {
            kind: 'create',
            phase: 'reload_failed',
            baseGeneration,
            errorMessage: resolveSafeKeyReadErrorMessage(err),
          },
        })
      }
    },
    [auth, dataSource, queryClient],
  )

  // 11. 写操作处理器（同步提交锁 + 操作序号 + 会话代次校验 + 严守绝不自动重试）
  const handleSubmitCreate = useCallback(
    async (draft: KeyFormDraft, baseGeneration: number) => {
      if (
        submittingRef.current ||
        !canManage ||
        typeof dataSource.createApiKey !== 'function' ||
        !isValidGeneration(baseGeneration)
      ) {
        return
      }

      const idempotencyKey = generateKeyIdempotencyKey('create')
      const { validation, input } = buildApiKeyCreateInput(
        draft,
        baseGeneration,
        idempotencyKey,
      )
      if (!validation.valid || !input) return

      submittingRef.current = true
      setIsWriting(true)
      setDrawerError(null)
      setPageWriteNotice(null)

      const startEpoch = sessionEpochRef.current
      const opSeq = opSeqRef.current + 1
      opSeqRef.current = opSeq

      abortActiveWrite()
      const controller = new AbortController()
      activeWriteAbortRef.current = controller

      try {
        const result = await dataSource.createApiKey(input, controller.signal)

        // 迟到/跨代/已关闭抽屉响应立即丢弃，绝不弹出过期明文弹窗
        if (
          !mountedRef.current ||
          opSeq !== opSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        const staleIdempotent = applyPostWriteCacheUpdate(startEpoch, result)

        setDrawerScoped(null)
        setDrawerDirty(false)
        setConflictScoped(null)
        setOutcomeUnknownLocked(false)
        currentDraftRef.current = null

        const createdItem = result.item ?? result.items[0] ?? null
        const createdName = createdItem?.name ?? input.name ?? '新应用密钥'
        const createdId = createdItem?.id ?? ''
        const createdPrefix = createdItem?.keyPrefix ?? '—'

        if (typeof result.key === 'string' && result.key.trim().length > 0) {
          setSecretModalScoped({
            epoch: startEpoch,
            data: {
              action: 'create',
              keyId: createdId,
              keyName: createdName,
              keyPrefix: createdPrefix,
              plaintext: result.key,
            },
          })
          // Toast 严禁包含密钥明文
          toast.success('应用密钥已创建')
        } else {
          setPageWriteNotice({
            kind: 'missing_key',
            title: '密钥已创建，但响应未返回一次性明文',
            message: `密钥「${createdName}」已在服务端创建生效，但本次响应未携带完整明文，无法弹窗展示。请在下方列表中核对记录；如确需获取新的完整明文，请另行确认发起轮换。`,
          })
          toast.warning('应用密钥已创建，但未返回一次性明文')
        }

        void syncFollowUpListRead(startEpoch, {
          clearGenerationOnError: staleIdempotent,
        })
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          opSeq !== opSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        const classified = classifyKeyWriteError(
          err,
          '创建应用密钥失败，请刷新核对状态后再试。',
        )

        if (classified.kind === 'generation_conflict') {
          void reloadCreateConflict(baseGeneration, startEpoch, opSeq)
          return
        }

        if (classified.kind === 'outcome_unknown') {
          setOutcomeUnknownLocked(true)
        }
        if (classified.kind === 'secret_replay_unavailable') {
          void syncFollowUpListRead(startEpoch)
        }
        setDrawerError({
          kind: classified.kind,
          message: classified.message,
        })
      } finally {
        if (activeWriteAbortRef.current === controller) {
          activeWriteAbortRef.current = null
        }
        if (opSeq === opSeqRef.current) {
          submittingRef.current = false
          if (mountedRef.current) {
            setIsWriting(false)
          }
        }
      }
    },
    [
      abortActiveWrite,
      applyPostWriteCacheUpdate,
      auth,
      canManage,
      dataSource,
      reloadCreateConflict,
      syncFollowUpListRead,
    ],
  )

  const handleSubmitEdit = useCallback(
    async (
      baseItem: ApiKeyRecord,
      baseGeneration: number,
      patchFields: ApiKeyPatchFields,
    ) => {
      if (
        submittingRef.current ||
        !canManage ||
        typeof dataSource.updateApiKey !== 'function' ||
        !isValidGeneration(baseGeneration)
      ) {
        return
      }
      if (Object.keys(patchFields).length === 0) return

      submittingRef.current = true
      setIsWriting(true)
      setDrawerError(null)
      setPageWriteNotice(null)

      const startEpoch = sessionEpochRef.current
      const opSeq = opSeqRef.current + 1
      opSeqRef.current = opSeq

      abortActiveWrite()
      const controller = new AbortController()
      activeWriteAbortRef.current = controller

      try {
        const result = await dataSource.updateApiKey(
          baseItem.id,
          {
            ...patchFields,
            expectedGeneration: baseGeneration,
            idempotencyKey: generateKeyIdempotencyKey('update'),
          },
          controller.signal,
        )

        if (
          !mountedRef.current ||
          opSeq !== opSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        const staleIdempotent = applyPostWriteCacheUpdate(startEpoch, result)

        setConflictScoped(null)
        setDrawerScoped(null)
        setDrawerDirty(false)
        setOutcomeUnknownLocked(false)
        currentDraftRef.current = null
        toast.success('密钥配置已更新')

        void syncFollowUpListRead(startEpoch, {
          clearGenerationOnError: staleIdempotent,
        })
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          opSeq !== opSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        const classified = classifyKeyWriteError(
          err,
          '更新应用密钥失败，请刷新核对最新状态后重试。',
        )

        if (classified.kind === 'generation_conflict') {
          void reloadEditConflict(
            baseItem,
            baseGeneration,
            patchFields,
            startEpoch,
            opSeq,
          )
          return
        }

        setConflictScoped(null)
        if (classified.kind === 'outcome_unknown') {
          setOutcomeUnknownLocked(true)
        }
        setDrawerError({
          kind: classified.kind,
          message: classified.message,
        })
      } finally {
        if (activeWriteAbortRef.current === controller) {
          activeWriteAbortRef.current = null
        }
        if (opSeq === opSeqRef.current) {
          submittingRef.current = false
          if (mountedRef.current) {
            setIsWriting(false)
          }
        }
      }
    },
    [
      abortActiveWrite,
      applyPostWriteCacheUpdate,
      auth,
      canManage,
      dataSource,
      reloadEditConflict,
      syncFollowUpListRead,
    ],
  )

  const handleConfirmRowAction = useCallback(async () => {
    const action = activeRowConfirm
    if (!action || submittingRef.current || !canManage) return

    submittingRef.current = true
    setIsWriting(true)
    setPageWriteNotice(null)

    const startEpoch = sessionEpochRef.current
    const opSeq = opSeqRef.current + 1
    opSeqRef.current = opSeq

    abortActiveWrite()
    const controller = new AbortController()
    activeWriteAbortRef.current = controller

    try {
      if (action.kind === 'toggle') {
        if (typeof dataSource.updateApiKey !== 'function') return
        const result = await dataSource.updateApiKey(
          action.item.id,
          {
            enabled: action.targetEnabled,
            expectedGeneration: action.baseGeneration,
            idempotencyKey: generateKeyIdempotencyKey('toggle'),
          },
          controller.signal,
        )

        if (
          !mountedRef.current ||
          opSeq !== opSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        const staleIdempotent = applyPostWriteCacheUpdate(startEpoch, result)
        setRowConfirmScoped(null)
        toast.success(
          action.targetEnabled ? '应用密钥已启用' : '应用密钥已禁用',
        )
        void syncFollowUpListRead(startEpoch, {
          clearGenerationOnError: staleIdempotent,
        })
        return
      }

      if (action.kind === 'rotate') {
        if (typeof dataSource.rotateApiKey !== 'function') return
        const result = await dataSource.rotateApiKey(
          action.item.id,
          {
            expectedGeneration: action.baseGeneration,
            idempotencyKey: generateKeyIdempotencyKey('rotate'),
          },
          controller.signal,
        )

        if (
          !mountedRef.current ||
          opSeq !== opSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        const staleIdempotent = applyPostWriteCacheUpdate(startEpoch, result)
        setRowConfirmScoped(null)

        const rotatedItem = result.item ?? action.item
        if (typeof result.key === 'string' && result.key.trim().length > 0) {
          setSecretModalScoped({
            epoch: startEpoch,
            data: {
              action: 'rotate',
              keyId: rotatedItem.id,
              keyName: rotatedItem.name,
              keyPrefix: rotatedItem.keyPrefix,
              plaintext: result.key,
            },
          })
          toast.success('应用密钥已轮换')
        } else {
          setPageWriteNotice({
            kind: 'missing_key',
            title: '密钥已轮换，但响应未返回一次性明文',
            message: `密钥「${rotatedItem.name}」已完成轮换且旧凭据已失效，但本次响应未返回新明文，无法弹窗展示。请先刷新核对列表；如确需获取新的完整明文，请另行确认再次轮换。`,
          })
          toast.warning('应用密钥已轮换，但未返回一次性明文')
        }
        void syncFollowUpListRead(startEpoch, {
          clearGenerationOnError: staleIdempotent,
        })
        return
      }

      if (action.kind === 'delete') {
        if (typeof dataSource.deleteApiKey !== 'function') return
        const result = await dataSource.deleteApiKey(
          action.item.id,
          {
            expectedGeneration: action.baseGeneration,
            idempotencyKey: generateKeyIdempotencyKey('delete'),
          },
          controller.signal,
        )

        if (
          !mountedRef.current ||
          opSeq !== opSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        const staleIdempotent = applyPostWriteCacheUpdate(startEpoch, result)
        setRowConfirmScoped(null)
        toast.success('应用密钥已删除')
        void syncFollowUpListRead(startEpoch, {
          clearGenerationOnError: staleIdempotent,
        })
      }
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        opSeq !== opSeqRef.current ||
        startEpoch !== sessionEpochRef.current ||
        !auth.getSession().authenticated
      ) {
        return
      }

      setRowConfirmScoped(null)
      const actionLabel =
        action.kind === 'toggle'
          ? '切换启停状态'
          : action.kind === 'rotate'
            ? '轮换密钥'
            : '删除密钥'
      const classified = classifyKeyWriteError(
        err,
        `${actionLabel}失败，请刷新列表核对最新状态。`,
      )

      if (
        classified.kind === 'generation_conflict' ||
        classified.kind === 'secret_replay_unavailable' ||
        classified.kind === 'not_found'
      ) {
        void syncFollowUpListRead(startEpoch)
      }

      setPageWriteNotice({
        kind: classified.kind,
        title:
          classified.kind === 'generation_conflict'
            ? `${actionLabel}遇到版本冲突（409），已取消自动重放`
            : classified.kind === 'idempotency_conflict'
              ? `${actionLabel}遇到幂等键冲突（409）`
              : classified.kind === 'secret_replay_unavailable'
                ? '轮换请求已处理，但一次性明文不可重放'
                : classified.kind === 'outcome_unknown'
                  ? `${actionLabel}结果未知，已禁止自动重试`
                  : `${actionLabel}未完成`,
        message: classified.message,
      })
    } finally {
      if (activeWriteAbortRef.current === controller) {
        activeWriteAbortRef.current = null
      }
      if (opSeq === opSeqRef.current) {
        submittingRef.current = false
        if (mountedRef.current) {
          setIsWriting(false)
        }
      }
    }
  }, [
    abortActiveWrite,
    activeRowConfirm,
    applyPostWriteCacheUpdate,
    auth,
    canManage,
    dataSource,
    syncFollowUpListRead,
  ])

  // 12. 冲突对话框回调
  const handleRetryConflictReload = () => {
    if (!activeConflict) return
    const startEpoch = sessionEpochRef.current
    const opSeq = opSeqRef.current
    if (activeConflict.kind === 'edit' && activeConflict.phase === 'reload_failed') {
      void reloadEditConflict(
        activeConflict.baseItem,
        activeConflict.baseGeneration,
        activeConflict.originalPatch,
        startEpoch,
        opSeq,
      )
    } else if (
      activeConflict.kind === 'create' &&
      activeConflict.phase === 'reload_failed'
    ) {
      void reloadCreateConflict(activeConflict.baseGeneration, startEpoch, opSeq)
    }
  }

  const handleDiscardConflictAndLoadLatest = (
    latestItem: ApiKeyRecord | null,
    latestGeneration: number | null,
  ) => {
    conflictSeqRef.current += 1
    setConflictScoped(null)
    setDrawerError(null)
    setOutcomeUnknownLocked(false)
    if (!latestItem) {
      closeDrawerImmediate()
      return
    }
    drawerSeqRef.current += 1
    setDrawerDirty(false)
    setDrawerScoped({
      epoch: sessionEpochRef.current,
      data: {
        sessionKey: `edit:${latestItem.id}:${drawerSeqRef.current}`,
        mode: 'edit',
        baseItem: {
          ...latestItem,
          allowedChannels:
            latestItem.allowedChannels === null
              ? null
              : [...latestItem.allowedChannels],
          allowedRoutes:
            latestItem.allowedRoutes === null
              ? null
              : [...latestItem.allowedRoutes],
          ipAllow: [...latestItem.ipAllow],
          ipDeny: [...latestItem.ipDeny],
          usageSummary: { ...latestItem.usageSummary },
        },
        baseGeneration: isValidGeneration(latestGeneration)
          ? latestGeneration
          : null,
      },
    })
  }

  const handleCloseConflictKeepDraft = () => {
    conflictSeqRef.current += 1
    if (
      activeConflict &&
      activeConflict.kind === 'create' &&
      activeConflict.phase === 'ready' &&
      activeDrawer &&
      activeDrawer.mode === 'create'
    ) {
      setDrawerScoped({
        epoch: sessionEpochRef.current,
        data: {
          ...activeDrawer,
          baseGeneration: activeConflict.latestGeneration,
        },
      })
    }
    setConflictScoped(null)
  }

  const handleConfirmRetryCreate = (latestGeneration: number) => {
    const draft = currentDraftRef.current
    if (!draft) return
    conflictSeqRef.current += 1
    setConflictScoped(null)
    void handleSubmitCreate(draft, latestGeneration)
  }

  // 13. 统计胶囊（DawmUI 独立 28px 竖条只读胶囊，不展示噪声工程版本号）
  const statPillItems = useMemo<readonly StatPillItem[]>(() => {
    const lead: StatPillItem = hasActiveFilters
      ? {
          id: 'matched',
          label: '匹配',
          value: `${counts.filtered}/${counts.total}`,
          tone: 'primary',
        }
      : {
          id: 'total',
          label: '共',
          value: counts.total,
          tone: 'primary',
        }
    return [
      lead,
      { id: 'enabled', label: '启用', value: counts.enabled, tone: 'ok' },
      {
        id: 'disabled',
        label: '禁用',
        value: counts.disabled,
        tone: 'neutral',
      },
    ]
  }, [hasActiveFilters, counts])

  const isEmpty = !isInitialLoading && !isInitialError && paged.pageItems.length === 0

  const rowConfirmDialogProps = (() => {
    if (!activeRowConfirm) return null
    if (activeRowConfirm.kind === 'toggle') {
      const enabling = activeRowConfirm.targetEnabled
      return {
        title: enabling ? '确认启用应用密钥' : '确认禁用应用密钥',
        description: enabling
          ? '启用后，该应用密钥可立即按其渠道、线路与 IP 授权访问 /v1 生图接口。'
          : '禁用后，该应用密钥将立即被 /v1 接口拒绝，历史图片归属与累计调用统计不会丢失。',
        summaryItems: [
          { label: '目标密钥', value: activeRowConfirm.item.name },
          { label: '密钥前缀', value: activeRowConfirm.item.keyPrefix },
          {
            label: '状态变更',
            value: enabling ? '已禁用 → 已启用' : '已启用 → 已禁用',
            tone: enabling ? ('default' as const) : ('warning' as const),
          },
          {
            label: '冻结版本',
            value: `#${activeRowConfirm.baseGeneration}`,
          },
        ],
        warningNote: enabling
          ? undefined
          : '本次操作仅提交启用状态变更，不会修改渠道授权、线路限制或 IP 名单。',
        confirmLabel: enabling ? '确认启用' : '确认禁用',
        confirmVariant: 'primary' as const,
      }
    }
    if (activeRowConfirm.kind === 'rotate') {
      return {
        title: '确认轮换应用密钥',
        description:
          '轮换将生成全新密钥明文（仅本次弹窗显示一次）并立即令旧凭据失效。',
        summaryItems: [
          { label: '目标密钥', value: activeRowConfirm.item.name },
          { label: '当前前缀', value: activeRowConfirm.item.keyPrefix },
          { label: '稳定 ID 与权限', value: '保持不变（渠道/线路/IP/启停沿用）' },
          {
            label: '历史图片与用量',
            value: '保留归属（新凭据可读历史原图与缩略图）',
          },
          {
            label: '冻结版本',
            value: `#${activeRowConfirm.baseGeneration}`,
          },
        ],
        warningNote:
          '旧密钥将立即停止生效；新明文仅展示一次，关闭后无法再次找回。',
        confirmLabel: '确认轮换并签发新密钥',
        confirmVariant: 'primary' as const,
      }
    }
    return {
      title: '确认永久删除应用密钥',
      description: '删除后该密钥将立即永久失效，所有调用端将无法继续使用此密钥。',
      summaryItems: [
        { label: '目标密钥', value: activeRowConfirm.item.name },
        { label: '密钥前缀', value: activeRowConfirm.item.keyPrefix },
        { label: '稳定 ID', value: activeRowConfirm.item.id },
        {
          label: '累计调用统计',
          value: `${activeRowConfirm.item.usageSummary.totalCalls} 次`,
          tone: 'danger' as const,
        },
        {
          label: '冻结版本',
          value: `#${activeRowConfirm.baseGeneration}`,
        },
      ],
      warningNote:
        '此操作不可撤销。删除后即使新建同名应用密钥，也不会继承原密钥的历史图片、缩略图归属或累计调用统计。',
      confirmLabel: '确认永久删除',
      confirmVariant: 'destructive' as const,
    }
  })()

  const rowConfirmOpen = Boolean(activeRowConfirm && rowConfirmDialogProps)

  // 行确认弹窗关闭（取消/完成）后核验焦点归位：行仍在时回到对应触发钮，行已被删时安全回退至页标题或新建按钮
  useEffect(() => {
    if (rowConfirmOpen) {
      wasRowConfirmOpenRef.current = true
      return
    }
    if (!wasRowConfirmOpenRef.current) return
    wasRowConfirmOpenRef.current = false
    const last = lastRowConfirmRef.current
    lastRowConfirmRef.current = null

    if (
      !last ||
      activeSecretModal !== null ||
      activeDrawer !== null ||
      activeConflict !== null ||
      guard.isBlocked
    ) {
      return
    }

    const active = document.activeElement
    const escapedId = escapeKeySelectorAttr(last.keyId)
    const rowContainer = document.querySelector<HTMLElement>(
      `[data-key-row="${escapedId}"], [data-key-card="${escapedId}"]`,
    )
    if (
      active instanceof HTMLElement &&
      rowContainer &&
      rowContainer.contains(active)
    ) {
      return
    }

    if (rowContainer) {
      if (last.kind === 'rotate' || last.kind === 'delete') {
        const moreTrigger = document.querySelector<HTMLElement>(
          `[data-key-more-trigger="${escapedId}"]`,
        )
        if (moreTrigger && isKeyFocusTargetAvailable(moreTrigger)) {
          moreTrigger.focus({ preventScroll: true })
          moreTrigger.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
          return
        }
      }
      restoreKeyOverlayFocus(last.keyId, 'keys-create-trigger')
      return
    }

    const heading = document.getElementById('console-page-heading')
    if (heading && active === heading) {
      return
    }
    if (heading && isKeyFocusTargetAvailable(heading)) {
      heading.focus({ preventScroll: true })
      if (document.activeElement === heading) {
        return
      }
    }
    restoreKeyOverlayFocus(null, 'keys-create-trigger')
  }, [
    rowConfirmOpen,
    activeSecretModal,
    activeDrawer,
    activeConflict,
    guard.isBlocked,
  ])

  return (
    <div
      className={cn(
        'flex w-full min-w-0 flex-col gap-3',
        !isMobile && 'min-h-0 flex-1 [@media(max-height:480px)]:gap-1.5',
      )}
    >
      {/* 工具栏：DawmUI .dk-toolbar-box 风格（私密搜索 + Radix 状态筛选 + 统计胶囊 + 刷新 + 新建） */}
      <section
        aria-label="应用密钥筛选与工具栏"
        className="flex shrink-0 flex-col gap-2"
      >
        {isMobile ? (
          <div className="space-y-2">
            <div className="flex items-center gap-2">
              <div className="relative min-w-0 flex-1">
                <Search
                  className="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                  aria-hidden="true"
                />
                <Input
                  value={searchInput}
                  aria-label="搜索应用密钥"
                  placeholder="搜索名称、前缀、ID、渠道或 IP…"
                  className="pl-8 pr-8"
                  onCompositionStart={() => {
                    isComposingRef.current = true
                  }}
                  onCompositionEnd={(event) => {
                    isComposingRef.current = false
                    const val = event.currentTarget.value
                    setSearchInput(val)
                    setCommittedSearch(val)
                  }}
                  onChange={(event) => {
                    const nextVal = event.target.value
                    setSearchInput(nextVal)
                    if (!isComposingRef.current) {
                      setCommittedSearch(nextVal)
                    }
                  }}
                  onKeyDown={(event) => {
                    if (
                      event.key === 'Enter' &&
                      !isComposingRef.current &&
                      !event.nativeEvent.isComposing
                    ) {
                      event.preventDefault()
                      setCommittedSearch(searchInput)
                    }
                  }}
                />
                {searchInput.length > 0 && (
                  <button
                    type="button"
                    aria-label="清空搜索关键词"
                    onClick={() => {
                      setSearchInput('')
                      setCommittedSearch('')
                    }}
                    className="absolute right-1.5 top-1/2 inline-flex h-6 w-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--elevated)] hover:text-[var(--foreground)]"
                  >
                    <X className="h-3.5 w-3.5" aria-hidden="true" />
                  </button>
                )}
              </div>

              <RefreshButton
                label="刷新密钥列表"
                disabled={keysQuery.isFetching}
                onRefresh={handleManualRefresh}
              />
            </div>

            <div className="flex flex-wrap items-center gap-2">
              <Select
                value={status}
                onValueChange={(value) =>
                  handleStatusChange(value as KeysStatusFilter)
                }
              >
                <SelectTrigger
                  aria-label="筛选密钥状态"
                  className="h-8 w-[112px] px-2.5 text-[12.5px]"
                >
                  <SelectValue placeholder="全部状态" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部状态</SelectItem>
                  <SelectItem value="enabled">已启用</SelectItem>
                  <SelectItem value="disabled">已禁用</SelectItem>
                </SelectContent>
              </Select>

              {hasActiveFilters && (
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label="清除筛选条件"
                  onClick={handleClearFilters}
                  className="text-[var(--primary-text)] hover:bg-[var(--primary-soft)]"
                >
                  <FunnelX className="size-4" aria-hidden="true" />
                </Button>
              )}

              <Button
                id="keys-create-trigger"
                variant="primary"
                size="sm"
                disabled={writeLocked}
                onClick={handleOpenCreate}
                className="ml-auto h-8 px-3 text-[12.5px]"
              >
                <Plus className="size-3.5" aria-hidden="true" />
                <span>新建密钥</span>
              </Button>
            </div>

            <div role="status" aria-live="polite">
              <StatPills ariaLabel="应用密钥统计" items={statPillItems} />
            </div>
          </div>
        ) : (
          <div className="dk-toolbar-box space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2.5 shadow-[var(--shadow-sm)] [@media(max-height:480px)]:space-y-1 [@media(max-height:480px)]:py-1">
            {/* DawmUI 四象限工具栏 Row 1：左 .dk-tb-filters 筛选簇，右 .dk-tb-actions 唯一实心创建按钮 */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="dk-tb-filters flex min-w-0 flex-wrap items-center gap-2">
                <div className="relative w-[268px] min-w-0 transition-[width] duration-200 ease-out focus-within:w-[316px]">
                  <Search
                    className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                    aria-hidden="true"
                  />
                  <Input
                    value={searchInput}
                    aria-label="搜索应用密钥"
                    placeholder="搜索名称、前缀、ID、渠道或 IP…"
                    className="h-8 pl-8 pr-7 text-[13px]"
                    onCompositionStart={() => {
                      isComposingRef.current = true
                    }}
                    onCompositionEnd={(event) => {
                      isComposingRef.current = false
                      const val = event.currentTarget.value
                      setSearchInput(val)
                      setCommittedSearch(val)
                    }}
                    onChange={(event) => {
                      const nextVal = event.target.value
                      setSearchInput(nextVal)
                      if (!isComposingRef.current) {
                        setCommittedSearch(nextVal)
                      }
                    }}
                    onKeyDown={(event) => {
                      if (
                        event.key === 'Enter' &&
                        !isComposingRef.current &&
                        !event.nativeEvent.isComposing
                      ) {
                        event.preventDefault()
                        setCommittedSearch(searchInput)
                      }
                    }}
                  />
                  {searchInput.length > 0 && (
                    <button
                      type="button"
                      aria-label="清空搜索关键词"
                      onClick={() => {
                        setSearchInput('')
                        setCommittedSearch('')
                      }}
                      className="absolute right-1 top-1/2 inline-flex h-6 w-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                    >
                      <X className="h-3.5 w-3.5" aria-hidden="true" />
                    </button>
                  )}
                </div>

                <Select
                  value={status}
                  onValueChange={(value) =>
                    handleStatusChange(value as KeysStatusFilter)
                  }
                >
                  <SelectTrigger
                    aria-label="筛选密钥状态"
                    className="h-8 w-[112px] shrink-0 px-2.5 text-[12.5px]"
                  >
                    <SelectValue placeholder="全部状态" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">全部状态</SelectItem>
                    <SelectItem value="enabled">已启用</SelectItem>
                    <SelectItem value="disabled">已禁用</SelectItem>
                  </SelectContent>
                </Select>

                <div className="size-8 shrink-0">
                  {hasActiveFilters && (
                    <Tooltip>
                      <TooltipTrigger asChild>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          aria-label="清除筛选条件"
                          onClick={handleClearFilters}
                          className="text-[var(--primary-text)] hover:bg-[var(--primary-soft)] hover:text-[var(--primary-text)]"
                        >
                          <FunnelX className="size-4" aria-hidden="true" />
                        </Button>
                      </TooltipTrigger>
                      <TooltipContent side="bottom">清除全部筛选</TooltipContent>
                    </Tooltip>
                  )}
                </div>
              </div>

              <div className="dk-tb-actions ml-auto flex shrink-0 items-center gap-1.5">
                <Button
                  id="keys-create-trigger"
                  variant="primary"
                  size="sm"
                  disabled={writeLocked}
                  onClick={handleOpenCreate}
                  className="h-8 px-3 text-[12.5px]"
                >
                  <Plus className="size-3.5" aria-hidden="true" />
                  <span>新建密钥</span>
                </Button>
              </div>
            </div>

            {/* DawmUI 四象限工具栏 Row 2：无横线，左独立 28px 竖条只读统计胶囊，右 28px 维护簇（刷新 + 视图） */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div role="status" aria-live="polite">
                <StatPills ariaLabel="应用密钥统计" items={statPillItems} />
              </div>

              <div className="dk-toolbar-maint ml-auto flex shrink-0 items-center gap-1.5">
                <RefreshButton
                  label="刷新密钥列表"
                  disabled={keysQuery.isFetching}
                  onRefresh={handleManualRefresh}
                />
                <TableColumnMenu
                  columns={KEYS_COLUMN_OPTIONS}
                  visible={columnVisibility.visible}
                  defaultVisible={KEYS_DEFAULT_COLUMNS}
                  onToggle={columnVisibility.setColumnVisible}
                  onReset={columnVisibility.reset}
                />
              </div>
            </div>
          </div>
        )}
      </section>

      {/* 版本号缺失保护横幅 */}
      {canManage && keysQuery.data && !hasValidGeneration && (
        <div
          role="alert"
          className="flex shrink-0 items-center justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12.5px]"
        >
          <div className="flex min-w-0 items-start gap-2">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
            <span>
              当前密钥列表缺少有效版本号（generation），写操作已安全锁定；请点击刷新按钮重新拉取后再执行新建、编辑、启停、轮换或删除。
            </span>
          </div>
          <Button
            variant="outline"
            size="sm"
            disabled={keysQuery.isFetching}
            onClick={() => void handleManualRefresh()}
          >
            刷新
          </Button>
        </div>
      )}

      {/* 刷新失败过期数据提示 */}
      {isRefreshError && (
        <div
          role="alert"
          className="flex shrink-0 items-center justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12.5px]"
        >
          <div className="flex min-w-0 items-start gap-2">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
            <div className="min-w-0 space-y-0.5">
              <p className="font-medium text-[var(--foreground)]">
                刷新失败，当前展示为上次缓存列表（可能已过期）
              </p>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                {safeReadErrorMessage}
              </p>
            </div>
          </div>
          <Button
            variant="outline"
            size="sm"
            disabled={keysQuery.isFetching}
            onClick={() => void handleManualRefresh()}
          >
            重试
          </Button>
        </div>
      )}

      {/* 写后重读失败非破坏性提示 */}
      {postWriteReloadFailed && (
        <div
          role="status"
          aria-live="polite"
          className="flex shrink-0 items-center justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12.5px]"
        >
          <div className="flex min-w-0 items-start gap-2">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
            <span>{POST_WRITE_RELOAD_FAILED_NOTICE}</span>
          </div>
          <Button
            variant="outline"
            size="sm"
            disabled={keysQuery.isFetching}
            onClick={() => void handleManualRefresh()}
          >
            <RefreshCw className="size-3.5" aria-hidden="true" />
            <span>手动刷新</span>
          </Button>
        </div>
      )}

      {/* 页面级写操作告警（409 冲突 / 结果未知 / 缺明文） */}
      {pageWriteNotice && (
        <div
          role="alert"
          className={cn(
            'flex shrink-0 items-start justify-between gap-3 rounded-xl border px-3 py-2.5 text-[12.5px]',
            pageWriteNotice.kind === 'missing_key' ||
              pageWriteNotice.kind === 'outcome_unknown' ||
              pageWriteNotice.kind === 'secret_replay_unavailable' ||
              pageWriteNotice.kind === 'generation_conflict'
              ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] text-[var(--foreground)]'
              : 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]',
          )}
        >
          <div className="flex min-w-0 items-start gap-2">
            <ShieldAlert
              className="mt-0.5 size-4 shrink-0"
              aria-hidden="true"
            />
            <div className="min-w-0 space-y-0.5">
              <p className="font-semibold">{pageWriteNotice.title}</p>
              <p className="text-[12px] leading-relaxed">
                {pageWriteNotice.message}
              </p>
            </div>
          </div>
          <div className="flex shrink-0 items-center gap-1.5">
            <Button
              variant="outline"
              size="sm"
              disabled={keysQuery.isFetching}
              onClick={() => void handleManualRefresh()}
              className="h-7 px-2 text-[12px]"
            >
              刷新核验
            </Button>
            <button
              type="button"
              aria-label="关闭此提示"
              onClick={() => setPageWriteNotice(null)}
              className="inline-flex size-7 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
            >
              <X className="size-3.5" aria-hidden="true" />
            </button>
          </div>
        </div>
      )}

      {/* 主列表区域：桌面固定表头 + .console-scroll 表体滚；移动单列卡片流 */}
      <div
        className={cn(
          'relative min-w-0',
          !isMobile && 'flex min-h-0 flex-1 flex-col',
        )}
      >
        <div
          ref={listScrollRef}
          role="region"
          aria-label="应用密钥列表"
          aria-busy={isInitialLoading}
          className={cn(
            'flex min-w-0 flex-col',
            !isMobile &&
              'console-scroll min-h-0 flex-1 overflow-auto overscroll-contain',
            !isMobile &&
              !isInitialError &&
              'rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]',
          )}
        >
          {isInitialError ? (
            <div
              role="alert"
              className="flex flex-1 flex-col items-center justify-center gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--card)] px-6 py-10 text-center shadow-[var(--shadow-sm)]"
            >
              <div className="inline-flex h-10 w-10 items-center justify-center rounded-full bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]">
                <AlertTriangle className="h-5 w-5" aria-hidden="true" />
              </div>
              <div className="space-y-1">
                <h2 className="text-[15px] font-semibold text-[var(--foreground)]">
                  应用密钥列表读取失败
                </h2>
                <p className="max-w-md text-[12px] text-[var(--muted-foreground)]">
                  {safeReadErrorMessage}
                </p>
              </div>
              <Button
                variant="primary"
                size="sm"
                disabled={keysQuery.isFetching}
                onClick={() => void handleManualRefresh()}
              >
                重试
              </Button>
            </div>
          ) : isMobile ? (
            isEmpty ? (
              <div className="flex min-h-[30dvh] flex-col items-center justify-center gap-1.5 rounded-xl border border-[var(--border)] bg-[var(--card)] px-4 py-10 text-center">
                <Inbox
                  className="size-8 text-[var(--subtle-foreground)]"
                  aria-hidden="true"
                />
                <p className="text-[14px] font-medium text-[var(--foreground)]">
                  {hasActiveFilters ? '没有符合条件的密钥' : '暂无应用 API 密钥'}
                </p>
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  {hasActiveFilters
                    ? '请调整或清除上方筛选条件后重试'
                    : '点击“新建密钥”签发第一把外部调用凭据'}
                </p>
              </div>
            ) : (
              <KeysCards
                items={paged.pageItems}
                channelLabelMap={channelLabelMap}
                canManage={canManage}
                writeLocked={writeLocked}
                isInitialLoading={isInitialLoading}
                showSkeleton={showSkeleton}
                onOpenEdit={handleOpenEdit}
                onRequestToggle={handleRequestToggle}
                onRequestRotate={handleRequestRotate}
                onRequestDelete={handleRequestDelete}
              />
            )
          ) : isEmpty ? (
            <div className="flex flex-1 flex-col items-center justify-center gap-1.5 px-4 py-12 text-center">
              <Inbox
                className="size-8 text-[var(--subtle-foreground)] [@media(max-height:440px)]:hidden"
                aria-hidden="true"
              />
              <p className="text-[14px] font-medium text-[var(--foreground)]">
                {hasActiveFilters ? '没有符合条件的密钥' : '暂无应用 API 密钥'}
              </p>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                {hasActiveFilters
                  ? '请调整或清除上方筛选条件后重试'
                  : '点击右上角“新建密钥”签发第一把应用 API Key'}
              </p>
            </div>
          ) : (
            <KeysTable
              items={paged.pageItems}
              channelLabelMap={channelLabelMap}
              canManage={canManage}
              writeLocked={writeLocked}
              isMidNarrow={isMidNarrow}
              isInitialLoading={isInitialLoading}
              showSkeleton={showSkeleton}
              columnVisibility={columnVisibility.visible}
              onOpenEdit={handleOpenEdit}
              onRequestToggle={handleRequestToggle}
              onRequestRotate={handleRequestRotate}
              onRequestDelete={handleRequestDelete}
            />
          )}
        </div>
      </div>

      {/* 固定底部分页条：严格使用应用密钥页长 10 / 20 / 50 */}
      <DataTablePagination
        page={paged.currentPage}
        pageSize={pageSize}
        total={paged.total}
        itemCount={paged.pageItems.length}
        pageSizes={ALLOWED_KEYS_PAGE_SIZES}
        disabled={!keysQuery.data}
        ariaLabel="应用密钥列表分页"
        navAriaLabel="密钥分页导航"
        onPageChange={handlePageChange}
        onPageSizeChange={handlePageSizeChange}
      />

      {/* 创建 / 查看 / 编辑抽屉 */}
      <KeyFormDrawer
        session={activeDrawer}
        channels={catalogChannels}
        channelLabelMap={channelLabelMap}
        canManage={canManage}
        isMobile={isMobile}
        submitting={isWriting}
        outcomeUnknownLocked={outcomeUnknownLocked}
        drawerError={drawerError}
        hasUpperOverlay={Boolean(activeConflict) || guard.isBlocked}
        currentDraftRef={currentDraftRef}
        onDirtyChange={setDrawerDirty}
        onRequestClose={handleRequestCloseDrawer}
        onSubmitCreate={(draft, baseGen) =>
          void handleSubmitCreate(draft, baseGen)
        }
        onSubmitEdit={(baseItem, baseGen, patchFields) =>
          void handleSubmitEdit(baseItem, baseGen, patchFields)
        }
        onRefreshVerify={handleRefreshVerifyFromDrawer}
      />

      {/* 一次性明文密钥展示弹窗（纯局部状态，关闭/切会话/离页/pagehide/BFCache 即清） */}
      <KeySecretModal
        secretState={activeSecretModal}
        hasUpperOverlay={guard.isBlocked}
        onClose={() => setSecretModalScoped(null)}
      />

      {/* 409 generation_conflict 差异比对与仅重提主动修改弹窗 */}
      <KeyConflictDiffDialog
        conflict={activeConflict}
        channelLabelMap={channelLabelMap}
        submitting={isWriting}
        hasUpperOverlay={guard.isBlocked}
        onRetryReload={handleRetryConflictReload}
        onConfirmReapplyEdit={(latestItem, latestGeneration, reapplyPatch) => {
          conflictSeqRef.current += 1
          setConflictScoped(null)
          void handleSubmitEdit(latestItem, latestGeneration, reapplyPatch)
        }}
        onConfirmRetryCreate={handleConfirmRetryCreate}
        onDiscardAndLoadLatest={handleDiscardConflictAndLoadLatest}
        onCloseKeepDraft={handleCloseConflictKeepDraft}
      />

      {/* 行快捷操作确认弹窗（启停 / 轮换 / 删除） */}
      <ConfirmActionDialog
        open={rowConfirmOpen}
        onOpenChange={(nextOpen) => {
          if (!nextOpen && !isWriting) {
            setRowConfirmScoped(null)
          }
        }}
        title={rowConfirmDialogProps?.title ?? ''}
        description={rowConfirmDialogProps?.description}
        summaryItems={rowConfirmDialogProps?.summaryItems}
        warningNote={rowConfirmDialogProps?.warningNote}
        confirmLabel={rowConfirmDialogProps?.confirmLabel ?? '确认'}
        confirmVariant={rowConfirmDialogProps?.confirmVariant ?? 'primary'}
        submitting={isWriting}
        onConfirm={handleConfirmRowAction}
      />

      {/* 统一未保存草稿 / 一次性明文 / 在途写离页守卫确认框（始终置顶） */}
      <ConfirmActionDialog {...guard.dialogProps} />
    </div>
  )
}

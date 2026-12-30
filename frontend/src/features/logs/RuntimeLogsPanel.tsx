import * as React from 'react'
import {
  AlertTriangle,
  Check,
  ChevronDown,
  Copy,
  Download,
  FunnelX,
  Inbox,
  Info,
  Lock,
  Pause,
  Play,
  Search,
  SlidersHorizontal,
  Unlock,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError } from '@/api/http'
import { StatPills, type StatPillItem } from '@/components/console/StatPills'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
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
  ConsoleServiceError,
  type RuntimeLogLevel,
  type RuntimeLogsResponse,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import {
  ALLOWED_RUNTIME_LOGS_LIMITS,
  parseRuntimeLogsLimit,
  readRuntimeLogsLimitPreference,
  writeRuntimeLogsLimitPreference,
  type RuntimeLogsLimit,
} from '@/lib/preferences'
import { cn } from '@/lib/utils'
import {
  copyTextSafely,
  createScopedFetchingStore,
  formatRuntimeLevelMeta,
  formatRuntimeLogLine,
  resolveSafeLogErrorMessage,
  triggerJsonBlobDownload,
} from './logsFormat'

type RuntimeLevelFilter = 'all' | RuntimeLogLevel

const AUTO_REFRESH_INTERVAL_MS = 8_000
const DEFAULT_MEMORY_CAPACITY = 1000

/** 安全高亮关键词命中片段（纯文本切片，无正则注入或 HTML 拼接） */
function renderHighlightedMessage(
  message: string,
  keyword: string,
): React.ReactNode {
  const needle = keyword.trim()
  if (!needle) return message
  const lowerMsg = message.toLowerCase()
  const lowerNeedle = needle.toLowerCase()
  let idx = lowerMsg.indexOf(lowerNeedle)
  if (idx === -1) return message

  const parts: React.ReactNode[] = []
  let cursor = 0
  let keySeq = 0
  while (idx !== -1) {
    if (idx > cursor) {
      parts.push(message.slice(cursor, idx))
    }
    parts.push(
      <mark key={`hl-${keySeq++}`}>{message.slice(idx, idx + needle.length)}</mark>,
    )
    cursor = idx + needle.length
    idx = lowerMsg.indexOf(lowerNeedle, cursor)
  }
  if (cursor < message.length) {
    parts.push(message.slice(cursor))
  }
  return parts
}

/**
 * 运行日志面板（`/logs` 页内标签，所有参数仅驻留内存，绝不写入 URL）：
 * - 严格按后端返回 `sources` 展示真实来源（仅内存日志时绝不虚构磁盘文件读取选项）；
 * - 明确展示内存环形缓冲上限（最多 1000 条）与当前过滤命中数 `total`；
 * - 最新日志在前，默认刷新跟随顶部；「锁定滚动」仅停止自动回顶、不停止刷新；
 * - 可选「8 秒自动刷新」采用单飞串行 `setTimeout(8000)`（上一次请求彻底结束后才调度），
 *   切页签/离页/失活/维护态/401 立即清除定时器与 abort 在途请求；
 * - 仅支持复制当前面板与导出当前返回窗口 JSON，不提供文件读取、删除或无限翻页。
 */
export function RuntimeLogsPanel() {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isMobile = useIsMobileViewport()

  const [level, setLevel] = React.useState<RuntimeLevelFilter>('all')
  const [source, setSource] = React.useState<string>('memory')
  const [searchInput, setSearchInput] = React.useState('')
  const [committedSearch, setCommittedSearch] = React.useState('')
  const [limit, setLimit] = React.useState<RuntimeLogsLimit>(() =>
    readRuntimeLogsLimitPreference(),
  )
  const [scrollLocked, setScrollLocked] = React.useState(false)
  const [autoRefresh, setAutoRefresh] = React.useState(false)
  const [copiedLogs, setCopiedLogs] = React.useState(false)
  const [exportMenuOpen, setExportMenuOpen] = React.useState(false)
  const [mobileFilterOpen, setMobileFilterOpen] = React.useState(false)

  const scopeKey = `${session.sessionEpoch}|${level}|${source}|${committedSearch}|${limit}`

  const [snapshotEntry, setSnapshotEntry] = React.useState<{
    scopeKey: string
    data: RuntimeLogsResponse | null
  }>({ scopeKey: '', data: null })
  const [errorEntry, setErrorEntry] = React.useState<{
    scopeKey: string
    message: string | null
  }>({ scopeKey: '', message: null })
  const [fetchingStore] = React.useState(createScopedFetchingStore)
  const fetchingScope = React.useSyncExternalStore(
    fetchingStore.subscribe,
    fetchingStore.getSnapshot,
  )

  const scrollContainerRef = React.useRef<HTMLDivElement | null>(null)
  const isComposingRef = React.useRef(false)
  const searchTimerRef = React.useRef<number | null>(null)
  const autoTimerRef = React.useRef<number | null>(null)
  const copyTimerRef = React.useRef<number | null>(null)
  const activeAbortRef = React.useRef<AbortController | null>(null)
  const reqSeqRef = React.useRef(0)
  const inFlightRef = React.useRef(false)
  const mountedRef = React.useRef(true)
  const autoRefreshRef = React.useRef(autoRefresh)
  const scrollLockedRef = React.useRef(scrollLocked)
  const sessionEpochRef = React.useRef(session.sessionEpoch)
  const authenticatedRef = React.useRef(session.authenticated)
  const suspendedRef = React.useRef(false)

  React.useLayoutEffect(() => {
    autoRefreshRef.current = autoRefresh
    scrollLockedRef.current = scrollLocked
    sessionEpochRef.current = session.sessionEpoch
    authenticatedRef.current = session.authenticated
  })

  const clearAutoTimer = React.useCallback(() => {
    if (autoTimerRef.current !== null) {
      window.clearTimeout(autoTimerRef.current)
      autoTimerRef.current = null
    }
  }, [])

  const abortActiveRequest = React.useCallback(() => {
    reqSeqRef.current += 1
    if (activeAbortRef.current) {
      activeAbortRef.current.abort()
      activeAbortRef.current = null
    }
    inFlightRef.current = false
    fetchingStore.set('')
  }, [fetchingStore])

  React.useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      clearAutoTimer()
      abortActiveRequest()
      if (searchTimerRef.current !== null) {
        window.clearTimeout(searchTimerRef.current)
        searchTimerRef.current = null
      }
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
        copyTimerRef.current = null
      }
    }
  }, [abortActiveRequest, clearAutoTimer])

  const fetchRuntimeLogs = React.useCallback(
    (
      targetScopeKey: string,
      trigger: 'initial' | 'manual' | 'auto',
    ): Promise<void> => {
      if (!mountedRef.current || !authenticatedRef.current) {
        return Promise.resolve()
      }
      const listFn = dataSource.listRuntimeLogs
      if (typeof listFn !== 'function') return Promise.resolve()

      if (trigger === 'auto' && inFlightRef.current) {
        return Promise.resolve()
      }

      clearAutoTimer()
      if (trigger !== 'auto') {
        abortActiveRequest()
      }

      const seq = reqSeqRef.current + 1
      reqSeqRef.current = seq
      const requestEpoch = sessionEpochRef.current
      const controller = new AbortController()
      activeAbortRef.current = controller
      inFlightRef.current = true
      suspendedRef.current = false

      fetchingStore.set(targetScopeKey)

      return (async () => {
        let stopAutoRefresh = false
        try {
          const res = await listFn(
            {
              level: level !== 'all' ? level : undefined,
              source: source || undefined,
              search: committedSearch || undefined,
              limit,
            },
            controller.signal,
          )

          if (
            !mountedRef.current ||
            seq !== reqSeqRef.current ||
            controller.signal.aborted ||
            !authenticatedRef.current ||
            requestEpoch !== sessionEpochRef.current
          ) {
            return
          }

          setSnapshotEntry({ scopeKey: targetScopeKey, data: res })
          setErrorEntry({ scopeKey: targetScopeKey, message: null })

          // 最新日志在前：未锁定滚动时自动跟随顶部
          if (!scrollLockedRef.current) {
            scrollContainerRef.current?.scrollTo?.({ top: 0 })
          }
        } catch (err) {
          if (
            !mountedRef.current ||
            seq !== reqSeqRef.current ||
            controller.signal.aborted ||
            isAbortError(err) ||
            !authenticatedRef.current ||
            requestEpoch !== sessionEpochRef.current
          ) {
            return
          }

          // 401 或 503 维护态立即停止自动刷新并清除定时器
          if (
            err instanceof ConsoleServiceError &&
            (err.status === 401 ||
              err.kind === 'unauthorized' ||
              err.kind === 'maintenance' ||
              err.status === 503)
          ) {
            stopAutoRefresh = true
            suspendedRef.current = true
            clearAutoTimer()
            setAutoRefresh(false)
          }

          setErrorEntry({
            scopeKey: targetScopeKey,
            message: resolveSafeLogErrorMessage(
              err,
              '运行日志读取失败，请稍后重试。',
            ),
          })
        } finally {
          if (activeAbortRef.current === controller) {
            activeAbortRef.current = null
          }
          if (seq === reqSeqRef.current) {
            inFlightRef.current = false
            fetchingStore.set('')
            // 单飞串联调度：仅在上一次请求彻底结束后且仍可见、开启自动刷新时预约 8s
            const isVisible =
              typeof document === 'undefined' ||
              document.visibilityState !== 'hidden'
            if (
              !stopAutoRefresh &&
              !suspendedRef.current &&
              mountedRef.current &&
              authenticatedRef.current &&
              requestEpoch === sessionEpochRef.current &&
              autoRefreshRef.current &&
              isVisible
            ) {
              autoTimerRef.current = window.setTimeout(() => {
                autoTimerRef.current = null
                void fetchRuntimeLogs(targetScopeKey, 'auto')
              }, AUTO_REFRESH_INTERVAL_MS)
            }
          }
        }
      })()
    },
    [
      abortActiveRequest,
      clearAutoTimer,
      committedSearch,
      dataSource.listRuntimeLogs,
      fetchingStore,
      level,
      limit,
      source,
    ],
  )

  // 作用域或会话变更时拉取最新运行日志
  React.useEffect(() => {
    if (!session.authenticated) {
      clearAutoTimer()
      abortActiveRequest()
      return
    }
    void fetchRuntimeLogs(scopeKey, 'initial')
    return () => {
      clearAutoTimer()
      abortActiveRequest()
    }
  }, [
    abortActiveRequest,
    clearAutoTimer,
    fetchRuntimeLogs,
    scopeKey,
    session.authenticated,
  ])

  // 自动刷新开关切换：关闭立刻清定时器，开启且空闲时安排 8s 后单飞拉取
  React.useEffect(() => {
    if (!autoRefresh) {
      clearAutoTimer()
      return
    }
    if (
      !session.authenticated ||
      suspendedRef.current ||
      inFlightRef.current ||
      (typeof document !== 'undefined' && document.visibilityState === 'hidden')
    ) {
      return
    }
    clearAutoTimer()
    autoTimerRef.current = window.setTimeout(() => {
      autoTimerRef.current = null
      void fetchRuntimeLogs(scopeKey, 'auto')
    }, AUTO_REFRESH_INTERVAL_MS)

    return () => {
      clearAutoTimer()
    }
  }, [
    autoRefresh,
    clearAutoTimer,
    fetchRuntimeLogs,
    scopeKey,
    session.authenticated,
  ])

  // 页面切到后台失活立即清除定时器并 abort 在途请求；恢复可见且开启自动刷新时单飞恢复
  React.useEffect(() => {
    if (typeof document === 'undefined') return
    const handleVisibilityChange = () => {
      if (document.visibilityState === 'hidden') {
        clearAutoTimer()
        abortActiveRequest()
      } else if (
        autoRefreshRef.current &&
        authenticatedRef.current &&
        !suspendedRef.current &&
        !inFlightRef.current
      ) {
        void fetchRuntimeLogs(scopeKey, 'auto')
      }
    }
    document.addEventListener('visibilitychange', handleVisibilityChange)
    return () => {
      document.removeEventListener('visibilitychange', handleVisibilityChange)
    }
  }, [abortActiveRequest, clearAutoTimer, fetchRuntimeLogs, scopeKey])

  // 浏览器 pagehide 立即停表、abort 在途请求并清空内存运行日志，防止 BFCache 残留敏感日志
  React.useEffect(() => {
    if (typeof window === 'undefined') return
    const handlePageHide = () => {
      suspendedRef.current = true
      autoRefreshRef.current = false
      clearAutoTimer()
      abortActiveRequest()
      if (searchTimerRef.current !== null) {
        window.clearTimeout(searchTimerRef.current)
        searchTimerRef.current = null
      }
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
        copyTimerRef.current = null
      }
      setAutoRefresh(false)
      setCopiedLogs(false)
      setExportMenuOpen(false)
      setMobileFilterOpen(false)
      setSnapshotEntry({ scopeKey: '', data: null })
      setErrorEntry({ scopeKey: '', message: null })
    }
    window.addEventListener('pagehide', handlePageHide)
    return () => {
      window.removeEventListener('pagehide', handlePageHide)
    }
  }, [abortActiveRequest, clearAutoTimer])

  const hasListApi = typeof dataSource.listRuntimeLogs === 'function'
  const snapshot =
    session.authenticated && snapshotEntry.scopeKey === scopeKey
      ? snapshotEntry.data
      : null
  const loadError = !hasListApi
    ? '当前数据源未装配运行日志读取能力。'
    : session.authenticated && errorEntry.scopeKey === scopeKey
      ? errorEntry.message
      : null
  const isFetching =
    session.authenticated && hasListApi && fetchingScope === scopeKey

  const isInitialLoading = !snapshot && isFetching
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)
  const isInitialError = !snapshot && Boolean(loadError)
  const isRefreshError = Boolean(snapshot && loadError)

  const memoryCapacity = snapshot?.memoryCapacity ?? DEFAULT_MEMORY_CAPACITY
  const items = snapshot?.items ?? []

  const statPillItems = React.useMemo<StatPillItem[]>(
    () => [
      {
        id: 'capacity',
        label: '缓冲上限',
        value: memoryCapacity,
        tone: 'neutral',
      },
      {
        id: 'total',
        label: '命中',
        value: snapshot ? snapshot.total : '—',
        tone: 'primary',
      },
      {
        id: 'shown',
        label: '展示',
        value: items.length,
        tone: 'info',
      },
    ],
    [items.length, memoryCapacity, snapshot],
  )

  // 来源选项严格以服务端真实返回 sources 为准，绝不虚构磁盘文件选项
  const sourceOptions = React.useMemo(() => {
    const opts: Array<{ value: string; label: string }> = []
    const hasMemory = snapshot ? snapshot.sources.memory : true
    if (hasMemory) {
      opts.push({ value: 'memory', label: '内存日志' })
    }
    const files = snapshot?.sources.files ?? []
    for (const file of files) {
      const clean = file.trim()
      if (clean) {
        opts.push({ value: clean, label: `文件：${clean}` })
      }
    }
    if (opts.length === 0) {
      opts.push({ value: 'memory', label: '内存日志' })
    }
    return opts
  }, [snapshot])

  const effectiveSource = sourceOptions.some((o) => o.value === source)
    ? source
    : (sourceOptions[0]?.value ?? 'memory')

  const scheduleSearch = (nextVal: string) => {
    if (searchTimerRef.current !== null) {
      window.clearTimeout(searchTimerRef.current)
    }
    searchTimerRef.current = window.setTimeout(() => {
      searchTimerRef.current = null
      setCommittedSearch(nextVal.trim())
    }, 250)
  }

  const handleLimitChange = (raw: string) => {
    const parsed = parseRuntimeLogsLimit(raw)
    if (!parsed) return
    writeRuntimeLogsLimitPreference(parsed)
    setLimit(parsed)
  }

  const handleCopyPanel = async () => {
    if (items.length === 0) {
      toast.info('当前面板无可复制日志')
      return
    }
    const text = items.map(formatRuntimeLogLine).join('\n')
    const ok = await copyTextSafely(text)
    if (ok) {
      setCopiedLogs(true)
      toast.success(`已复制当前窗口 ${items.length} 条运行日志`)
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
      }
      copyTimerRef.current = window.setTimeout(() => {
        setCopiedLogs(false)
        copyTimerRef.current = null
      }, 1500)
    } else {
      toast.error('复制失败，请检查浏览器剪贴板权限')
    }
  }

  const handleExportWindow = () => {
    if (!snapshot) return
    const payload = {
      exported_at: new Date().toISOString(),
      total: snapshot.total,
      logs: snapshot.items,
    }
    const stamp = new Date().toISOString().replace(/[:.]/g, '-')
    triggerJsonBlobDownload(`runtime-logs-window-${stamp}.json`, payload)
    toast.success(`已导出当前返回窗口（${snapshot.items.length} 条）`)
  }

  const hasActiveFilters = level !== 'all' || Boolean(committedSearch)
  const mobileSheetBadgeCount =
    (level !== 'all' ? 1 : 0) +
    (scrollLocked ? 1 : 0) +
    (autoRefresh ? 1 : 0)

  const handleResetFilters = () => {
    if (searchTimerRef.current !== null) {
      window.clearTimeout(searchTimerRef.current)
      searchTimerRef.current = null
    }
    setLevel('all')
    setSearchInput('')
    setCommittedSearch('')
  }

  const refreshButton = (
    <RefreshButton
      label="刷新运行日志"
      onRefresh={() => fetchRuntimeLogs(scopeKey, 'manual')}
    />
  )

  const copyButton = (
    <Button
      variant="outline"
      size="sm"
      disabled={items.length === 0}
      onClick={() => void handleCopyPanel()}
      className="h-7 px-2.5 text-[12px]"
    >
      {copiedLogs ? (
        <Check
          className="size-3.5 text-[var(--status-normal)]"
          aria-hidden="true"
        />
      ) : (
        <Copy className="size-3.5" aria-hidden="true" />
      )}
      <span>{copiedLogs ? '已复制' : '复制'}</span>
    </Button>
  )

  const exportDropdown = (
    <Popover open={exportMenuOpen} onOpenChange={setExportMenuOpen}>
      <PopoverTrigger asChild>
        <Button
          variant="outline"
          size="sm"
          disabled={!snapshot}
          aria-label="导出运行日志"
          className="h-7 gap-1 px-2.5 text-[12px]"
        >
          <Download className="size-3.5" aria-hidden="true" />
          <span>导出</span>
          <ChevronDown className="size-3" aria-hidden="true" />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="end"
        sideOffset={6}
        aria-label="运行日志导出菜单"
        className="w-60 p-1.5"
      >
        <button
          type="button"
          disabled={!snapshot}
          onClick={() => {
            setExportMenuOpen(false)
            handleExportWindow()
          }}
          className="flex w-full cursor-pointer flex-col items-start gap-0.5 rounded-lg px-2.5 py-2 text-left transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
        >
          <span className="flex items-center gap-1.5 text-[12.5px] font-medium text-[var(--foreground)]">
            <Download
              className="size-3.5 text-[var(--primary-text)]"
              aria-hidden="true"
            />
            <span>导出当前窗口 JSON</span>
          </span>
          <span className="pl-5 text-[11px] text-[var(--muted-foreground)] num-tabular">
            共 {items.length} 条内存运行日志
          </span>
        </button>
      </PopoverContent>
    </Popover>
  )

  const clearAllButton = hasActiveFilters && (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="清除全部运行日志筛选"
          onClick={handleResetFilters}
          className="shrink-0 text-[var(--primary-text)] hover:bg-[var(--primary-soft)]"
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
        'flex min-w-0 flex-col gap-2.5',
        !isMobile && 'h-full min-h-0 flex-1',
      )}
    >
      {/* DawmUI 双行工具栏：桌面 .dk-toolbar-box（无横线）；移动端紧凑双行 + 底部筛选 Sheet */}
      <section
        aria-label="运行日志筛选与控制工具栏"
        className="flex shrink-0 flex-col gap-2"
      >
        {isMobile ? (
          <>
            <div className="flex items-center gap-2">
              <div className="relative min-w-0 flex-1">
                <Search
                  className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                  aria-hidden="true"
                />
                <Input
                  value={searchInput}
                  aria-label="运行日志关键词搜索"
                  placeholder="搜索内存运行日志…"
                  className="pl-8 pr-8"
                  onCompositionStart={() => {
                    isComposingRef.current = true
                  }}
                  onCompositionEnd={(e) => {
                    isComposingRef.current = false
                    const val = e.currentTarget.value
                    setSearchInput(val)
                    scheduleSearch(val)
                  }}
                  onChange={(e) => {
                    const val = e.target.value
                    setSearchInput(val)
                    if (!isComposingRef.current) {
                      scheduleSearch(val)
                    }
                  }}
                  onKeyDown={(e) => {
                    if (
                      e.key === 'Enter' &&
                      !isComposingRef.current &&
                      !e.nativeEvent.isComposing
                    ) {
                      e.preventDefault()
                      if (searchTimerRef.current !== null) {
                        window.clearTimeout(searchTimerRef.current)
                        searchTimerRef.current = null
                      }
                      setCommittedSearch(searchInput.trim())
                    }
                  }}
                />
                {searchInput.length > 0 && (
                  <button
                    type="button"
                    aria-label="清空运行日志搜索"
                    onClick={() => {
                      if (searchTimerRef.current !== null) {
                        window.clearTimeout(searchTimerRef.current)
                        searchTimerRef.current = null
                      }
                      setSearchInput('')
                      setCommittedSearch('')
                    }}
                    className="absolute right-1.5 top-1/2 inline-flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--elevated)]"
                  >
                    <X className="size-3.5" aria-hidden="true" />
                  </button>
                )}
              </div>

              <Button
                variant={mobileSheetBadgeCount > 0 ? 'subtle' : 'secondary'}
                size="md"
                onClick={() => setMobileFilterOpen(true)}
                aria-label={
                  mobileSheetBadgeCount > 0
                    ? `筛选（已启用 ${mobileSheetBadgeCount} 项）`
                    : '筛选'
                }
                className="shrink-0 px-3"
              >
                <SlidersHorizontal className="size-3.5" aria-hidden="true" />
                <span>筛选</span>
                {mobileSheetBadgeCount > 0 && (
                  <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-[var(--primary-solid)] px-1 text-[11px] font-semibold text-[var(--primary-solid-foreground)] num-tabular">
                    {mobileSheetBadgeCount}
                  </span>
                )}
              </Button>

              {refreshButton}
            </div>

            <div className="flex items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2">
              <div
                role="status"
                aria-live="polite"
                data-testid="runtime-logs-meta"
                className="console-scroll min-w-0 flex-1 overflow-x-auto whitespace-nowrap text-[11.5px] text-[var(--muted-foreground)] num-tabular"
              >
                缓冲上限{' '}
                <strong className="text-[var(--foreground)]">
                  {memoryCapacity}
                </strong>{' '}
                · 命中{' '}
                <strong className="text-[var(--foreground)]">
                  {snapshot ? snapshot.total : '—'}
                </strong>{' '}
                · 展示{' '}
                <strong className="text-[var(--foreground)]">
                  {items.length}
                </strong>
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                {copyButton}
                {exportDropdown}
              </div>
            </div>
          </>
        ) : (
          <div className="dk-toolbar-box space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2.5 shadow-[var(--shadow-sm)] [@media(max-height:480px)]:space-y-1 [@media(max-height:480px)]:py-1">
            {/* Row 1：弹性搜索 + 级别/来源/上限下拉 + 按需 FunnelX + 右侧锁定滚动/自动刷新 */}
            <div className="flex flex-wrap items-center gap-2">
              <div className="relative w-[200px] min-w-0 transition-[width] duration-200 ease-out focus-within:w-[260px]">
                <Search
                  className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                  aria-hidden="true"
                />
                <Input
                  value={searchInput}
                  aria-label="运行日志关键词搜索"
                  placeholder="搜索内存运行日志…"
                  className="h-8 pl-8 pr-7 text-[12.5px]"
                  onCompositionStart={() => {
                    isComposingRef.current = true
                  }}
                  onCompositionEnd={(e) => {
                    isComposingRef.current = false
                    const val = e.currentTarget.value
                    setSearchInput(val)
                    scheduleSearch(val)
                  }}
                  onChange={(e) => {
                    const val = e.target.value
                    setSearchInput(val)
                    if (!isComposingRef.current) {
                      scheduleSearch(val)
                    }
                  }}
                  onKeyDown={(e) => {
                    if (
                      e.key === 'Enter' &&
                      !isComposingRef.current &&
                      !e.nativeEvent.isComposing
                    ) {
                      e.preventDefault()
                      if (searchTimerRef.current !== null) {
                        window.clearTimeout(searchTimerRef.current)
                        searchTimerRef.current = null
                      }
                      setCommittedSearch(searchInput.trim())
                    }
                  }}
                />
                {searchInput.length > 0 && (
                  <button
                    type="button"
                    aria-label="清空运行日志搜索"
                    onClick={() => {
                      if (searchTimerRef.current !== null) {
                        window.clearTimeout(searchTimerRef.current)
                        searchTimerRef.current = null
                      }
                      setSearchInput('')
                      setCommittedSearch('')
                    }}
                    className="absolute right-1 top-1/2 inline-flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--hover)]"
                  >
                    <X className="size-3.5" aria-hidden="true" />
                  </button>
                )}
              </div>

              <Select
                value={level}
                onValueChange={(v) => setLevel(v as RuntimeLevelFilter)}
              >
                <SelectTrigger
                  aria-label="筛选运行日志级别"
                  className="h-8 w-[104px] shrink-0 px-2 text-[12.5px]"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部级别</SelectItem>
                  <SelectItem value="debug">DEBUG</SelectItem>
                  <SelectItem value="info">INFO</SelectItem>
                  <SelectItem value="warning">WARNING</SelectItem>
                  <SelectItem value="error">ERROR</SelectItem>
                </SelectContent>
              </Select>

              <Select value={effectiveSource} onValueChange={setSource}>
                <SelectTrigger
                  aria-label="运行日志来源"
                  className="h-8 w-[108px] shrink-0 px-2 text-[12.5px]"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {sourceOptions.map((opt) => (
                    <SelectItem key={opt.value} value={opt.value}>
                      {opt.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <Select value={String(limit)} onValueChange={handleLimitChange}>
                <SelectTrigger
                  aria-label="请求窗口条数上限"
                  className="h-8 w-[112px] shrink-0 px-2 text-[12.5px]"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {ALLOWED_RUNTIME_LOGS_LIMITS.map((opt) => (
                    <SelectItem key={opt} value={String(opt)}>
                      上限 {opt} 条
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <div className="size-8 shrink-0">{clearAllButton}</div>

              <div className="ml-auto flex shrink-0 items-center gap-1.5">
                <Tooltip>
                  <TooltipTrigger asChild>
                    <Button
                      variant={scrollLocked ? 'subtle' : 'outline'}
                      size="sm"
                      aria-pressed={scrollLocked}
                      onClick={() => setScrollLocked((prev) => !prev)}
                      className="h-8 gap-1.5 px-2.5 text-[12px]"
                    >
                      {scrollLocked ? (
                        <Lock className="size-3.5" aria-hidden="true" />
                      ) : (
                        <Unlock className="size-3.5" aria-hidden="true" />
                      )}
                      <span>{scrollLocked ? '已锁定滚动' : '锁定滚动'}</span>
                    </Button>
                  </TooltipTrigger>
                  <TooltipContent side="bottom">
                    开启后刷新不自动回顶（不影响刷新本身）
                  </TooltipContent>
                </Tooltip>

                <Tooltip>
                  <TooltipTrigger asChild>
                    <Button
                      variant={autoRefresh ? 'subtle' : 'outline'}
                      size="sm"
                      aria-pressed={autoRefresh}
                      onClick={() => {
                        suspendedRef.current = false
                        setAutoRefresh((prev) => !prev)
                      }}
                      className="h-8 gap-1.5 px-2.5 text-[12px]"
                    >
                      {autoRefresh ? (
                        <Pause className="size-3.5" aria-hidden="true" />
                      ) : (
                        <Play className="size-3.5" aria-hidden="true" />
                      )}
                      <span>{autoRefresh ? '停止刷新' : '自动刷新'}</span>
                    </Button>
                  </TooltipTrigger>
                  <TooltipContent side="bottom" className="max-w-xs">
                    每次请求彻底结束后间隔 8 秒单飞刷新，切页签或失活自动停止
                  </TooltipContent>
                </Tooltip>
              </div>
            </div>

            {/* Row 2：无横线，左独立 28px 彩色竖条统计胶囊 + 信息提示，右维护簇（复制 → 刷新 → 导出下拉） */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div
                role="status"
                aria-live="polite"
                data-testid="runtime-logs-meta"
                className="flex min-w-0 flex-wrap items-center gap-2"
              >
                <StatPills
                  items={statPillItems}
                  ariaLabel="运行日志窗口统计"
                />
                <Tooltip>
                  <TooltipTrigger asChild>
                    <button
                      type="button"
                      aria-label="查看运行日志窗口说明"
                      className="inline-flex size-6 shrink-0 cursor-pointer items-center justify-center rounded-full text-[var(--subtle-foreground)] transition-colors hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                    >
                      <Info className="size-3.5" aria-hidden="true" />
                    </button>
                  </TooltipTrigger>
                  <TooltipContent
                    side="bottom"
                    className="max-w-xs text-[11.5px] leading-relaxed"
                  >
                    最新日志在前（默认跟随顶部）；仅读取服务端内存环形缓冲（最多{' '}
                    {memoryCapacity} 条），不提供文件读取、删除或无限翻页。
                  </TooltipContent>
                </Tooltip>
              </div>

              <div className="dk-toolbar-maint flex shrink-0 items-center gap-1.5">
                {copyButton}
                {refreshButton}
                {exportDropdown}
              </div>
            </div>
          </div>
        )}
      </section>

      {/* 同条件刷新失败保留旧窗口提示 */}
      {isRefreshError && (
        <div
          role="alert"
          className="flex shrink-0 items-center justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12px]"
        >
          <div className="flex min-w-0 items-start gap-2">
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
              aria-hidden="true"
            />
            <div className="min-w-0">
              <p className="font-medium text-[var(--foreground)]">
                刷新运行日志失败，当前保留上次窗口内容
              </p>
              <p className="text-[var(--muted-foreground)]">{loadError}</p>
            </div>
          </div>
          <Button
            variant="outline"
            size="sm"
            onClick={() => void fetchRuntimeLogs(scopeKey, 'manual')}
          >
            重试
          </Button>
        </div>
      )}

      {/* 运行日志列表主容器 */}
      <div
        className={cn(
          'relative min-w-0',
          !isMobile && 'flex min-h-0 flex-1 flex-col',
        )}
      >
        <div
          ref={scrollContainerRef}
          role="region"
          aria-label="运行日志输出窗口"
          aria-busy={isInitialLoading}
          className={cn(
            'flex min-w-0 flex-col rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]',
            !isMobile &&
              'console-scroll min-h-0 flex-1 overflow-auto overscroll-contain',
          )}
        >
          {isInitialError ? (
            <div
              role="alert"
              className="flex flex-1 flex-col items-center justify-center gap-3 px-6 py-10 text-center"
            >
              <div className="inline-flex size-10 items-center justify-center rounded-full bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]">
                <AlertTriangle className="size-5" aria-hidden="true" />
              </div>
              <div className="space-y-1">
                <h2 className="text-[14.5px] font-semibold text-[var(--foreground)]">
                  运行日志读取失败
                </h2>
                <p className="max-w-md text-[12px] text-[var(--muted-foreground)]">
                  {loadError}
                </p>
              </div>
              <Button
                variant="primary"
                size="sm"
                onClick={() => void fetchRuntimeLogs(scopeKey, 'manual')}
              >
                重试
              </Button>
            </div>
          ) : isInitialLoading ? (
            showSkeleton ? (
              <div className="space-y-2 p-3.5" data-testid="runtime-logs-skeleton">
                {Array.from({ length: 8 }, (_, idx) => (
                  <div
                    key={`rt-skel-${idx}`}
                    className="console-skeleton h-6 rounded"
                  />
                ))}
              </div>
            ) : (
              <div className="flex min-h-[160px] flex-1 items-center justify-center text-[12.5px] text-[var(--muted-foreground)]">
                正在读取运行日志…
              </div>
            )
          ) : items.length === 0 ? (
            <div className="flex min-h-[200px] flex-1 flex-col items-center justify-center gap-1.5 px-4 py-10 text-center">
              <Inbox
                className="size-8 text-[var(--subtle-foreground)]"
                aria-hidden="true"
              />
              <p className="text-[14px] font-medium text-[var(--foreground)]">
                当前内存窗口无匹配运行日志
              </p>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                请尝试放宽级别或关键词过滤条件
              </p>
            </div>
          ) : (
            <ol className="divide-y divide-[var(--border)]/60 p-2 font-mono-tech text-[12px]">
              {items.map((item, index) => {
                const lvlMeta = formatRuntimeLevelMeta(item.level)
                const normalizedLevel = String(item.level ?? '')
                  .trim()
                  .toLowerCase()
                const isErrorLine =
                  normalizedLevel === 'error' ||
                  normalizedLevel === 'fatal' ||
                  normalizedLevel === 'critical'
                const isWarningLine =
                  normalizedLevel === 'warn' || normalizedLevel === 'warning'

                return (
                  <li
                    key={item.id}
                    data-runtime-log-id={item.id}
                    data-line={index + 1}
                    className={cn(
                      'dk-logline flex items-baseline rounded-md px-2 py-1.5 transition-colors hover:bg-[var(--hover)]',
                      isErrorLine && 'bg-[var(--status-abnormal-bg)]/35',
                      isWarningLine && 'bg-[var(--status-limited-bg)]/30',
                    )}
                  >
                    <div className="flex min-w-0 flex-1 flex-col gap-1 sm:flex-row sm:items-baseline sm:gap-2.5">
                      <div className="flex shrink-0 items-center gap-1.5">
                        <span className="text-[11px] text-[var(--subtle-foreground)] num-tabular">
                          {item.time || '—'}
                        </span>
                        <Badge
                          variant={lvlMeta.variant}
                          className="h-[19px] px-1.5 text-[10.5px]"
                        >
                          {lvlMeta.label}
                        </Badge>
                        {item.source && (
                          <span className="rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[10.5px] text-[var(--muted-foreground)]">
                            {item.source}
                          </span>
                        )}
                      </div>
                      <span className="min-w-0 flex-1 break-words text-[var(--foreground)]">
                        {renderHighlightedMessage(item.message, committedSearch)}
                      </span>
                    </div>
                  </li>
                )
              })}
            </ol>
          )}
        </div>
      </div>

      {/* 移动端底部筛选与控制 Sheet */}
      <Dialog
        open={mobileFilterOpen && isMobile}
        onOpenChange={setMobileFilterOpen}
      >
        <DialogContent side="bottom" className="p-0">
          <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
            <DialogTitle>运行日志筛选与控制</DialogTitle>
            <DialogDescription className="mt-1">
              所有运行日志参数仅驻留内存，最新日志在前（最多 {memoryCapacity} 条）。
            </DialogDescription>
          </div>

          <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
            <div className="grid grid-cols-2 gap-2.5">
              <div className="space-y-1.5">
                <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                  日志级别
                </span>
                <Select
                  value={level}
                  onValueChange={(v) => setLevel(v as RuntimeLevelFilter)}
                >
                  <SelectTrigger
                    aria-label="移动端筛选运行日志级别"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">全部级别</SelectItem>
                    <SelectItem value="debug">DEBUG</SelectItem>
                    <SelectItem value="info">INFO</SelectItem>
                    <SelectItem value="warning">WARNING</SelectItem>
                    <SelectItem value="error">ERROR</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className="space-y-1.5">
                <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                  日志来源
                </span>
                <Select value={effectiveSource} onValueChange={setSource}>
                  <SelectTrigger
                    aria-label="移动端运行日志来源"
                    className="w-full"
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {sourceOptions.map((opt) => (
                      <SelectItem key={opt.value} value={opt.value}>
                        {opt.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            </div>

            <div className="space-y-1.5">
              <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                请求窗口条数上限
              </span>
              <Select value={String(limit)} onValueChange={handleLimitChange}>
                <SelectTrigger
                  aria-label="移动端请求窗口条数上限"
                  className="w-full"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {ALLOWED_RUNTIME_LOGS_LIMITS.map((opt) => (
                    <SelectItem key={opt} value={String(opt)}>
                      上限 {opt} 条
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <div className="grid grid-cols-2 gap-2">
              <Button
                variant={scrollLocked ? 'subtle' : 'outline'}
                size="md"
                aria-pressed={scrollLocked}
                onClick={() => setScrollLocked((prev) => !prev)}
                className="w-full justify-center"
              >
                {scrollLocked ? (
                  <Lock className="size-3.5" aria-hidden="true" />
                ) : (
                  <Unlock className="size-3.5" aria-hidden="true" />
                )}
                <span>{scrollLocked ? '已锁定滚动' : '锁定滚动'}</span>
              </Button>

              <Button
                variant={autoRefresh ? 'subtle' : 'outline'}
                size="md"
                aria-pressed={autoRefresh}
                onClick={() => {
                  suspendedRef.current = false
                  setAutoRefresh((prev) => !prev)
                }}
                className="w-full justify-center"
              >
                {autoRefresh ? (
                  <Pause className="size-3.5" aria-hidden="true" />
                ) : (
                  <Play className="size-3.5" aria-hidden="true" />
                )}
                <span>{autoRefresh ? '停止刷新' : '自动刷新'}</span>
              </Button>
            </div>
          </div>

          <div className="flex items-center justify-between gap-2 border-t border-[var(--border)] px-5 py-3.5">
            <Button
              variant="ghost"
              size="sm"
              onClick={() => {
                handleResetFilters()
                setScrollLocked(false)
                setAutoRefresh(false)
              }}
            >
              重置
            </Button>
            <Button
              variant="primary"
              size="md"
              onClick={() => setMobileFilterOpen(false)}
            >
              完成
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </div>
  )
}

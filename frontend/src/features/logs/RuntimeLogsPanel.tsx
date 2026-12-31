import * as React from 'react'
import {
  AlertTriangle,
  ArrowUpToLine,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Download,
  SlidersHorizontal,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError } from '@/api/http'
import { ClearFiltersButton } from '@/components/console/ClearFiltersButton'
import { EmptyState } from '@/components/console/EmptyState'
import { ExpandableSearchInput } from '@/components/console/ExpandableSearchInput'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { StretchSwitch } from '@/components/ui/stretch-switch'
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
type TerminalLevelTone = 'info' | 'warn' | 'error' | 'debug'

const AUTO_REFRESH_INTERVAL_MS = 8_000
const DEFAULT_MEMORY_CAPACITY = 1000
const FOLLOW_PAUSE_THRESHOLD_PX = 24
const FOLLOW_RESUME_THRESHOLD_PX = 16
const MAX_INLINE_KV_VALUE_LEN = 96

interface ParsedStructuredLog {
  readonly headline: string
  readonly pairs: ReadonlyArray<{ readonly key: string; readonly value: string }>
  readonly prettyJson: string
}

function resolveTerminalLevelTone(level: string | undefined): TerminalLevelTone {
  const normalized = String(level ?? '')
    .trim()
    .toLowerCase()
  switch (normalized) {
    case 'error':
    case 'fatal':
    case 'critical':
      return 'error'
    case 'warn':
    case 'warning':
      return 'warn'
    case 'debug':
      return 'debug'
    case 'info':
    default:
      return 'info'
  }
}

function formatCompactJsonValue(value: unknown): string {
  if (value === null) return 'null'
  if (value === undefined) return ''
  if (typeof value === 'string') {
    const clean = value.replace(/\s+/g, ' ').trim()
    if (clean.length > MAX_INLINE_KV_VALUE_LEN) {
      return `${clean.slice(0, MAX_INLINE_KV_VALUE_LEN - 1)}…`
    }
    return clean
  }
  if (typeof value === 'number' || typeof value === 'boolean') {
    return String(value)
  }
  try {
    const serialized = JSON.stringify(value)
    if (serialized.length > MAX_INLINE_KV_VALUE_LEN) {
      return `${serialized.slice(0, MAX_INLINE_KV_VALUE_LEN - 1)}…`
    }
    return serialized
  } catch {
    return String(value)
  }
}

/**
 * 识别 JSON 格式的运行日志正文：
 * - 自动提取 `event` / `msg` / `message` 作为高亮主事件文案；
 * - 其余字段转为紧凑 `key=value` 列表，点击整行或展开键可原地展开格式化 JSON。
 */
function parseStructuredRuntimeMessage(
  message: string,
): ParsedStructuredLog | null {
  const trimmed = message.trim()
  if (!trimmed.startsWith('{') || !trimmed.endsWith('}')) {
    return null
  }
  try {
    const parsed: unknown = JSON.parse(trimmed)
    if (
      parsed === null ||
      typeof parsed !== 'object' ||
      Array.isArray(parsed)
    ) {
      return null
    }
    const record = parsed as Record<string, unknown>
    const eventVal =
      typeof record.event === 'string' && record.event.trim()
        ? record.event.trim()
        : ''
    const msgVal =
      typeof record.msg === 'string' && record.msg.trim()
        ? record.msg.trim()
        : typeof record.message === 'string' && record.message.trim()
          ? record.message.trim()
          : ''

    const headlineParts: string[] = []
    if (eventVal) headlineParts.push(eventVal)
    if (msgVal && msgVal !== eventVal) headlineParts.push(msgVal)
    const headline = headlineParts.join(' · ')

    const consumedKeys = new Set<string>()
    if (eventVal) consumedKeys.add('event')
    if (typeof record.msg === 'string' && record.msg.trim()) {
      consumedKeys.add('msg')
    } else if (typeof record.message === 'string' && record.message.trim()) {
      consumedKeys.add('message')
    }

    const pairs: Array<{ key: string; value: string }> = []
    for (const [k, v] of Object.entries(record)) {
      if (consumedKeys.has(k) || v === undefined) continue
      pairs.push({ key: k, value: formatCompactJsonValue(v) })
    }

    return {
      headline,
      pairs,
      prettyJson: JSON.stringify(record, null, 2),
    }
  } catch {
    return null
  }
}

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
      <mark key={`hl-${keySeq++}`}>
        {message.slice(idx, idx + needle.length)}
      </mark>,
    )
    cursor = idx + needle.length
    idx = lowerMsg.indexOf(lowerNeedle, cursor)
  }
  if (cursor < message.length) {
    parts.push(message.slice(cursor))
  }
  return parts
}

function hasActiveTextSelection(): boolean {
  if (typeof window === 'undefined' || typeof window.getSelection !== 'function') {
    return false
  }
  return Boolean(window.getSelection()?.toString())
}

/**
 * 运行日志面板（`/logs` 页内标签，所有参数仅驻留内存，绝不写入 URL）：
 * - 单行紧凑工具栏 + DawmUI 深色终端视口 `.dk-log-console`；
 * - 行号经 `.dk-logline::before { content: attr(data-line); }` 渲染，用户拖选/复制正文零行号污染；
 * - JSON 行自动提取 `event`/`msg` 与紧凑 `key=value`，支持原地点击展开格式化 JSON；
 * - 可选「8 秒自动刷新」采用单飞串行 `setTimeout(8000)`，切页签/离页/失活/维护态/401 立即清除定时器与 abort；
 * - 底部 28px 终端状态脚条呈现内存环形缓冲计数与跟随最新状态。
 */
export function RuntimeLogsPanel() {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isMobile = useIsMobileViewport()

  const [level, setLevel] = React.useState<RuntimeLevelFilter>('all')
  const [searchInput, setSearchInput] = React.useState('')
  const [committedSearch, setCommittedSearch] = React.useState('')
  const [limit, setLimit] = React.useState<RuntimeLogsLimit>(() =>
    readRuntimeLogsLimitPreference(),
  )
  // 智能跟随最新日志意图（最新日志在顶部）：用户离开顶部时自动暂停跟随，滚回顶部自动恢复
  const [followLatest, setFollowLatest] = React.useState(true)
  const [autoRefresh, setAutoRefresh] = React.useState(false)
  const [exportMenuOpen, setExportMenuOpen] = React.useState(false)
  const [mobileFilterOpen, setMobileFilterOpen] = React.useState(false)
  const [copiedWindow, setCopiedWindow] = React.useState(false)
  const [expandedJsonState, setExpandedJsonState] = React.useState<{
    scopeKey: string
    ids: ReadonlySet<string>
  }>({ scopeKey: '', ids: new Set() })

  const scopeKey = `${session.sessionEpoch}|${level}|memory|${committedSearch}|${limit}`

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
  const searchInputRef = React.useRef<HTMLInputElement | null>(null)
  const isComposingRef = React.useRef(false)
  const searchTimerRef = React.useRef<number | null>(null)
  const copyFeedbackTimerRef = React.useRef<number | null>(null)
  const autoTimerRef = React.useRef<number | null>(null)
  const activeAbortRef = React.useRef<AbortController | null>(null)
  const reqSeqRef = React.useRef(0)
  const inFlightRef = React.useRef(false)
  const mountedRef = React.useRef(true)
  const autoRefreshRef = React.useRef(autoRefresh)
  const followLatestRef = React.useRef(followLatest)
  const sessionEpochRef = React.useRef(session.sessionEpoch)
  const authenticatedRef = React.useRef(session.authenticated)
  const suspendedRef = React.useRef(false)

  React.useLayoutEffect(() => {
    autoRefreshRef.current = autoRefresh
    followLatestRef.current = followLatest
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
      if (copyFeedbackTimerRef.current !== null) {
        window.clearTimeout(copyFeedbackTimerRef.current)
        copyFeedbackTimerRef.current = null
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
              source: 'memory',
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

          // 最新日志在前：处于自动跟随态时随刷新定位至顶部，用户离开顶部浏览旧日志时不打断
          if (followLatestRef.current) {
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
      if (copyFeedbackTimerRef.current !== null) {
        window.clearTimeout(copyFeedbackTimerRef.current)
        copyFeedbackTimerRef.current = null
      }
      setAutoRefresh(false)
      setFollowLatest(true)
      setExportMenuOpen(false)
      setMobileFilterOpen(false)
      setCopiedWindow(false)
      setExpandedJsonState({ scopeKey: '', ids: new Set() })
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
  const activeExpandedIds =
    expandedJsonState.scopeKey === scopeKey
      ? expandedJsonState.ids
      : new Set<string>()

  const toggleExpandJsonRow = React.useCallback(
    (id: string) => {
      setExpandedJsonState((prev) => {
        const nextSet = new Set(prev.scopeKey === scopeKey ? prev.ids : [])
        if (nextSet.has(id)) {
          nextSet.delete(id)
        } else {
          nextSet.add(id)
        }
        return { scopeKey, ids: nextSet }
      })
    },
    [scopeKey],
  )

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

  const handleViewportScroll = (event: React.UIEvent<HTMLDivElement>) => {
    const top = event.currentTarget.scrollTop
    if (top > FOLLOW_PAUSE_THRESHOLD_PX && followLatestRef.current) {
      followLatestRef.current = false
      setFollowLatest(false)
    } else if (top <= FOLLOW_RESUME_THRESHOLD_PX && !followLatestRef.current) {
      followLatestRef.current = true
      setFollowLatest(true)
    }
  }

  const handleJumpToLatest = () => {
    followLatestRef.current = true
    setFollowLatest(true)
    scrollContainerRef.current?.scrollTo?.({ top: 0 })
  }

  const handleToggleFollow = () => {
    if (followLatestRef.current) {
      followLatestRef.current = false
      setFollowLatest(false)
    } else {
      handleJumpToLatest()
    }
  }

  const handleCopyWindow = async () => {
    if (items.length === 0) return
    const text = items.map(formatRuntimeLogLine).join('\n')
    const ok = await copyTextSafely(text)
    if (ok) {
      setCopiedWindow(true)
      if (copyFeedbackTimerRef.current !== null) {
        window.clearTimeout(copyFeedbackTimerRef.current)
      }
      copyFeedbackTimerRef.current = window.setTimeout(() => {
        copyFeedbackTimerRef.current = null
        setCopiedWindow(false)
      }, 1500)
      toast.success(`已复制当前 ${items.length} 条运行日志`)
    } else {
      toast.error('复制运行日志失败，请检查剪贴板权限')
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
    (level !== 'all' ? 1 : 0) + (autoRefresh ? 1 : 0)

  const handleResetFilters = () => {
    if (searchTimerRef.current !== null) {
      window.clearTimeout(searchTimerRef.current)
      searchTimerRef.current = null
    }
    setLevel('all')
    setSearchInput('')
    setCommittedSearch('')
  }

  const handleSearchChange = (val: string) => {
    setSearchInput(val)
    if (!isComposingRef.current) {
      scheduleSearch(val)
    }
  }

  const handleSearchClear = () => {
    if (searchTimerRef.current !== null) {
      window.clearTimeout(searchTimerRef.current)
      searchTimerRef.current = null
    }
    setSearchInput('')
    setCommittedSearch('')
  }

  const handleSearchKeyDown = (event: React.KeyboardEvent<HTMLInputElement>) => {
    if (
      event.key === 'Enter' &&
      !isComposingRef.current &&
      !event.nativeEvent.isComposing
    ) {
      event.preventDefault()
      if (searchTimerRef.current !== null) {
        window.clearTimeout(searchTimerRef.current)
        searchTimerRef.current = null
      }
      setCommittedSearch(searchInput.trim())
    }
  }

  const refreshButton = (
    <RefreshIconButton
      compact={!isMobile}
      fetching={isFetching}
      stale={isRefreshError}
      label="刷新运行日志"
      onRefresh={() => fetchRuntimeLogs(scopeKey, 'manual')}
    />
  )

  const copyButton = (
    <Button
      variant="outline"
      size="sm"
      disabled={items.length === 0}
      onClick={() => void handleCopyWindow()}
      aria-label="复制运行日志"
      className="h-7 gap-1 px-2.5 text-[12px]"
    >
      {copiedWindow ? (
        <Check
          className="size-3.5 text-[var(--status-normal)]"
          strokeWidth={1.75}
          aria-hidden="true"
        />
      ) : (
        <Copy className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
      )}
      <span>{copiedWindow ? '已复制' : '复制'}</span>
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
          <Download className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
          <span>导出</span>
          <ChevronDown className="size-3" strokeWidth={1.75} aria-hidden="true" />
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
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>导出当前窗口 JSON</span>
          </span>
          <span className="pl-5 text-[11px] text-[var(--muted-foreground)] num-tabular">
            共 {items.length} 条运行日志
          </span>
        </button>
      </PopoverContent>
    </Popover>
  )

  const followStatusControl = !followLatest ? (
    <Button
      variant="subtle"
      size="sm"
      onClick={handleJumpToLatest}
      aria-label="已暂停自动跟随，点击回到最新日志"
      className="h-7 gap-1.5 px-2.5 text-[12px]"
    >
      <ArrowUpToLine className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
      <span>回到最新</span>
    </Button>
  ) : (
    <Button
      variant="ghost"
      size="sm"
      onClick={handleToggleFollow}
      data-slot="runtime-follow-indicator"
      aria-label="跟随最新，点击暂停自动跟随"
      title="最新日志显示在顶部；点击可暂停自动跟随，向下滚动也会自动暂停"
      className="h-7 gap-1.5 px-2 text-[12px] text-[var(--muted-foreground)] hover:text-[var(--foreground)]"
    >
      <span
        aria-hidden="true"
        className="size-1.5 rounded-full bg-[var(--status-normal-bar)]"
      />
      <span>跟随最新</span>
    </Button>
  )

  const totalText = snapshot ? snapshot.total.toLocaleString('en-US') : '—'
  const shownText = snapshot ? items.length.toLocaleString('en-US') : '—'
  const capacityText = memoryCapacity.toLocaleString('en-US')

  return (
    <div
      className={cn(
        'flex min-w-0 flex-col gap-2.5',
        !isMobile && 'h-full min-h-0 flex-1',
      )}
    >
      {/* DawmUI 紧凑单行工具栏（桌面 .dk-toolbar-box 单行；移动端紧凑单行 + 底部筛选 Sheet） */}
      <section
        aria-label="运行日志筛选与控制工具栏"
        className="flex shrink-0 flex-col gap-2"
      >
        {isMobile ? (
          <div className="flex flex-wrap items-center gap-2">
            <ExpandableSearchInput
              value={searchInput}
              onChange={handleSearchChange}
              onClear={handleSearchClear}
              onCompositionStart={() => {
                isComposingRef.current = true
              }}
              onCompositionEnd={(e) => {
                isComposingRef.current = false
                const val = e.currentTarget.value
                setSearchInput(val)
                scheduleSearch(val)
              }}
              onKeyDown={handleSearchKeyDown}
              inputRef={searchInputRef}
              ariaLabel="运行日志关键词搜索"
              placeholder="搜索运行日志…"
              clearLabel="清空运行日志搜索"
            />

            <Button
              variant={mobileSheetBadgeCount > 0 ? 'subtle' : 'secondary'}
              size="sm"
              onClick={() => setMobileFilterOpen(true)}
              aria-label={
                mobileSheetBadgeCount > 0
                  ? `筛选（已启用 ${mobileSheetBadgeCount} 项）`
                  : '筛选'
              }
              className="h-8 shrink-0 px-2.5"
            >
              <SlidersHorizontal
                className="size-3.5"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>筛选</span>
              {mobileSheetBadgeCount > 0 && (
                <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-[var(--primary)] px-1 text-[11px] font-semibold text-[var(--primary-foreground)] num-tabular">
                  {mobileSheetBadgeCount}
                </span>
              )}
            </Button>

            <div className="ml-auto flex shrink-0 items-center gap-1.5">
              {!followLatest && followStatusControl}
              {refreshButton}
              {copyButton}
              {exportDropdown}
            </div>
          </div>
        ) : (
          <div className="dk-toolbar-box flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2 shadow-[var(--shadow-sm)] [@media(max-height:480px)]:py-1">
            {/* 左侧：弹性搜索 + 级别 + 上限 + 清筛 */}
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <ExpandableSearchInput
                value={searchInput}
                onChange={handleSearchChange}
                onClear={handleSearchClear}
                onCompositionStart={() => {
                  isComposingRef.current = true
                }}
                onCompositionEnd={(e) => {
                  isComposingRef.current = false
                  const val = e.currentTarget.value
                  setSearchInput(val)
                  scheduleSearch(val)
                }}
                onKeyDown={handleSearchKeyDown}
                inputRef={searchInputRef}
                ariaLabel="运行日志关键词搜索"
                placeholder="搜索运行日志…"
                clearLabel="清空运行日志搜索"
              />

              <Select
                value={level}
                onValueChange={(v) => setLevel(v as RuntimeLevelFilter)}
              >
                <SelectTrigger
                  size="sm"
                  filtered={level !== 'all'}
                  aria-label="筛选运行日志级别"
                  className="w-[108px] shrink-0 px-2 text-[12.5px]"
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

              <Select value={String(limit)} onValueChange={handleLimitChange}>
                <SelectTrigger
                  size="sm"
                  aria-label="请求窗口条数上限"
                  className="w-[112px] shrink-0 px-2 text-[12.5px]"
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

              <ClearFiltersButton
                visible={hasActiveFilters}
                onClear={handleResetFilters}
                label="清除全部运行日志筛选"
                focusAfterClearRef={searchInputRef}
              />
            </div>

            {/* 右侧：自动刷新 + 跟随最新切换/回底 + 刷新 + 复制 + 导出 */}
            <div className="dk-toolbar-maint flex shrink-0 flex-wrap items-center gap-2">
              <Tooltip>
                <TooltipTrigger asChild>
                  <label className="inline-flex cursor-pointer items-center gap-1.5 text-[12px] font-medium text-[var(--foreground)] select-none">
                    <StretchSwitch
                      size="sm"
                      checked={autoRefresh}
                      aria-label="自动刷新"
                      onCheckedChange={(checked) => {
                        suspendedRef.current = false
                        setAutoRefresh(checked)
                      }}
                    />
                    <span>自动刷新</span>
                  </label>
                </TooltipTrigger>
                <TooltipContent side="bottom" className="max-w-xs">
                  开启后每次请求结束间隔 8 秒自动更新，切页或离开自动停止
                </TooltipContent>
              </Tooltip>

              {followStatusControl}
              {refreshButton}
              {copyButton}
              {exportDropdown}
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

      {/* DawmUI 深色终端日志视口（.dk-log-console）：暖深炭背景 + 零行号复制 + 28px 底部终端状态脚条 */}
      <div
        data-testid="runtime-log-console"
        className={cn(
          'dk-log-console',
          !isMobile ? 'min-h-0 flex-1' : 'min-h-[360px]',
        )}
      >
        <div
          ref={scrollContainerRef}
          role="region"
          aria-label="运行日志输出窗口"
          aria-busy={isInitialLoading}
          onScroll={handleViewportScroll}
          className="dk-log-console-body"
        >
          {isInitialError ? (
            <div
              role="alert"
              className="flex flex-1 flex-col items-center justify-center gap-3 px-6 py-10 text-center"
            >
              <div className="inline-flex size-10 items-center justify-center rounded-full bg-[rgba(235,107,98,0.16)] text-[#f0847c]">
                <AlertTriangle className="size-5" aria-hidden="true" />
              </div>
              <div className="space-y-1">
                <h2 className="text-[14.5px] font-semibold text-[#f3efe6]">
                  运行日志读取失败
                </h2>
                <p className="max-w-md text-[12px] text-[#969eae]">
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
              <div
                className="space-y-2 p-3.5"
                data-testid="runtime-logs-skeleton"
              >
                {Array.from({ length: 8 }, (_, idx) => (
                  <div
                    key={`rt-skel-${idx}`}
                    className="h-5 animate-pulse rounded bg-white/[0.06]"
                  />
                ))}
              </div>
            ) : (
              <div className="flex min-h-[160px] flex-1 items-center justify-center text-[12.5px] text-[#969eae]">
                正在读取运行日志…
              </div>
            )
          ) : items.length === 0 ? (
            <div className="flex min-h-[220px] flex-1 flex-col items-center justify-center">
              <EmptyState
                variant="table"
                tone="neutral"
                title={
                  hasActiveFilters ? '没有符合条件的运行日志' : '暂无运行日志'
                }
                description={
                  hasActiveFilters
                    ? '请调整级别或关键词筛选条件后重试'
                    : '最新产生的服务运行日志将实时显示在此处'
                }
              />
            </div>
          ) : (
            <ol className="dk-log-console-list">
              {items.map((item, index) => {
                const lvlMeta = formatRuntimeLevelMeta(item.level)
                const tone = resolveTerminalLevelTone(item.level)
                const structured = parseStructuredRuntimeMessage(item.message)
                const isExpanded =
                  structured !== null && activeExpandedIds.has(item.id)

                return (
                  <li
                    key={item.id}
                    data-runtime-log-id={item.id}
                    data-line={index + 1}
                    data-level={tone}
                    data-expandable={structured ? 'true' : undefined}
                    data-expanded={isExpanded ? 'true' : undefined}
                    onClick={
                      structured
                        ? () => {
                            if (hasActiveTextSelection()) return
                            toggleExpandJsonRow(item.id)
                          }
                        : undefined
                    }
                    className="dk-logline"
                  >
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-col gap-1 sm:flex-row sm:items-baseline sm:gap-2.5">
                        <div className="flex shrink-0 items-center gap-2">
                          <span className="dk-log-ts">{item.time || '—'}</span>
                          <span className="dk-log-lvl" data-level={tone}>
                            {lvlMeta.label}
                          </span>
                        </div>

                        {structured ? (
                          <div className="flex min-w-0 flex-1 items-baseline gap-1.5">
                            <div className="min-w-0 flex-1 break-words">
                              {structured.headline && (
                                <span className="dk-log-event">
                                  {renderHighlightedMessage(
                                    structured.headline,
                                    committedSearch,
                                  )}
                                </span>
                              )}
                              {structured.pairs.map((pair) => (
                                <span key={pair.key} className="dk-log-kv">
                                  <span className="dk-log-kv-key">
                                    {pair.key}
                                  </span>
                                  <span className="dk-log-kv-eq">=</span>
                                  <span className="dk-log-kv-val">
                                    {renderHighlightedMessage(
                                      pair.value,
                                      committedSearch,
                                    )}
                                  </span>
                                </span>
                              ))}
                            </div>
                            <button
                              type="button"
                              aria-expanded={isExpanded}
                              aria-label={
                                isExpanded
                                  ? '收起格式化 JSON'
                                  : '展开格式化 JSON'
                              }
                              onClick={(event) => {
                                event.stopPropagation()
                                toggleExpandJsonRow(item.id)
                              }}
                              className="inline-flex size-5 shrink-0 cursor-pointer items-center justify-center rounded text-[#7d8595] transition-colors hover:bg-white/10 hover:text-[#f3efe6]"
                            >
                              {isExpanded ? (
                                <ChevronDown
                                  className="size-3.5"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                              ) : (
                                <ChevronRight
                                  className="size-3.5"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                              )}
                            </button>
                          </div>
                        ) : (
                          <span className="min-w-0 flex-1 break-words text-[#e6e3dc]">
                            {renderHighlightedMessage(
                              item.message,
                              committedSearch,
                            )}
                          </span>
                        )}
                      </div>

                      {structured && isExpanded && (
                        <pre
                          data-testid={`runtime-log-json-${item.id}`}
                          onClick={(event) => event.stopPropagation()}
                          className="dk-log-json-pre"
                        >
                          {renderHighlightedMessage(
                            structured.prettyJson,
                            committedSearch,
                          )}
                        </pre>
                      )}
                    </div>
                  </li>
                )
              })}
            </ol>
          )}
        </div>

        {/* 底部 28px 终端状态脚条 */}
        <footer className="dk-log-console-footer">
          <div
            role="status"
            aria-live="polite"
            data-testid="runtime-logs-meta"
            className="min-w-0 truncate"
          >
            内存环形缓冲 · 命中 {totalText} / 展示 {shownText}（上限{' '}
            {capacityText}）
          </div>
          <div
            data-testid="runtime-logs-follow-status"
            className="dk-log-console-footer-status"
          >
            <span
              aria-hidden="true"
              className="dk-log-console-dot"
              data-paused={!followLatest ? 'true' : undefined}
            />
            <span>{followLatest ? '跟随最新' : '已暂停置顶跟随'}</span>
          </div>
        </footer>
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
              所有运行日志参数仅驻留内存，最新日志在前（最多 {memoryCapacity}{' '}
              条）。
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
            </div>

            <div className="flex items-center justify-between gap-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 px-3.5 py-2.5">
              <div className="min-w-0 space-y-0.5">
                <span className="block text-[13px] font-medium text-[var(--foreground)]">
                  自动刷新
                </span>
                <span className="block text-[11.5px] text-[var(--muted-foreground)]">
                  每 8 秒自动拉取最新日志，离开页面自动停止
                </span>
              </div>
              <StretchSwitch
                size="sm"
                checked={autoRefresh}
                aria-label="移动端自动刷新"
                onCheckedChange={(checked) => {
                  suspendedRef.current = false
                  setAutoRefresh(checked)
                }}
              />
            </div>
          </div>

          <div className="flex items-center justify-between gap-2 border-t border-[var(--border)] px-5 py-3.5">
            <Button
              variant="ghost"
              size="sm"
              onClick={() => {
                handleResetFilters()
                setAutoRefresh(false)
                handleJumpToLatest()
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

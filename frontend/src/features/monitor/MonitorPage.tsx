import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from 'react'
import { AlertTriangle, Eye } from 'lucide-react'
import { isAbortError } from '@/api/http'
import { sanitizeSafeErrorText } from '@/api/schemas'
import { ClearFiltersButton } from '@/components/console/ClearFiltersButton'
import { EmptyState } from '@/components/console/EmptyState'
import { ExpandableSearchInput } from '@/components/console/ExpandableSearchInput'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import {
  ConsoleServiceError,
  type MonitorCallRecord,
  type MonitorRealtimeSnapshot,
  type MonitorStageEvent,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import {
  readMonitorRefreshIntervalPreference,
  writeMonitorRefreshIntervalPreference,
} from '@/lib/preferences'
import { cn } from '@/lib/utils'
import { MonitorDetailDrawer } from './MonitorDetailDrawer'
import { MonitorMetrics } from './MonitorMetrics'
import {
  buildMonitorQuery,
  DEFAULT_SLOW_THRESHOLD_MS,
  filterTrueSlowCalls,
  formatChannelName,
  formatDurationMs,
  formatMonitorTime,
  formatOperationLabel,
  formatStageLabel,
  getHttpStatusBadgeMeta,
  getStageStatusBadgeMeta,
  hasActiveMonitorFilters,
  INITIAL_MONITOR_FILTERS,
  matchesMonitorSearch,
  resolveRecordStageLabel,
  serializeMonitorFilters,
  shortCallId,
  VERY_SLOW_THRESHOLD_MS,
  type MonitorChannelFilterValue,
  type MonitorFilterState,
  type MonitorStatusFilterValue,
} from './monitorFormat'

type FetchTrigger =
  | 'initial'
  | 'auto'
  | 'manual'
  | 'filter'
  | 'resume'
  | 'visibility'

type MonitorPanelTab = 'active' | 'recent' | 'slow' | 'events'

interface InFlightRequest {
  controller: AbortController
  seq: number
  trigger: FetchTrigger
  promise: Promise<void>
}

interface FetchingStore {
  subscribe: (listener: () => void) => () => void
  getSnapshot: () => boolean
  set: (next: boolean) => void
}

function createFetchingStore(): FetchingStore {
  let fetching = false
  const listeners = new Set<() => void>()
  return {
    subscribe(listener) {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    getSnapshot() {
      return fetching
    },
    set(next) {
      if (fetching === next) return
      fetching = next
      for (const listener of listeners) {
        listener()
      }
    },
  }
}

const BASE_INTERVAL_PRESETS = [5, 10, 30] as const

const CHANNEL_FILTER_OPTIONS: ReadonlyArray<{
  value: MonitorChannelFilterValue
  label: string
}> = [
  { value: 'all', label: '全部渠道' },
  { value: 'chatgpt', label: 'ChatGPT' },
  { value: 'vivify', label: 'Vivify' },
  { value: 'igly', label: 'igly' },
]

const STATUS_FILTER_OPTIONS: ReadonlyArray<{
  value: MonitorStatusFilterValue
  label: string
}> = [
  { value: 'all', label: '全部状态' },
  { value: '200', label: '200 成功' },
  { value: '400', label: '400 请求错误' },
  { value: '429', label: '429 限流' },
  { value: '500', label: '500 服务端错误' },
  { value: '502', label: '502 网关错误' },
  { value: '503', label: '503 服务不可用' },
  { value: 'unknown', label: 'unknown 未知' },
]

function CapabilityUnavailableNotice({ detail }: { detail: string }) {
  return (
    <div
      role="status"
      className="flex flex-1 flex-col items-center justify-center"
    >
      <EmptyState
        variant="table"
        tone="neutral"
        framed={false}
        className="flex flex-1 flex-col items-center justify-center border-0 bg-transparent px-4 py-8"
        title="未开启该项采集"
        description={detail}
      />
    </div>
  )
}

function MonitorInitialSkeleton() {
  return (
    <div
      data-testid="monitor-skeleton"
      aria-busy="true"
      className="space-y-3"
    >
      <Card className="console-skeleton h-[90px]" />
      <Card className="console-skeleton h-[420px]" />
    </div>
  )
}

export function MonitorPage() {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isMobile = useIsMobileViewport()

  const hasMonitorApi = typeof dataSource.getMonitorRealtime === 'function'

  const [intervalSecs, setIntervalSecs] = useState<number>(() =>
    readMonitorRefreshIntervalPreference(),
  )
  const [autoRefresh, setAutoRefresh] = useState<boolean>(true)
  const [isPageVisible, setIsPageVisible] = useState<boolean>(() =>
    typeof document === 'undefined'
      ? true
      : document.visibilityState !== 'hidden',
  )

  // 服务端精确筛选（渠道 / 状态）
  const [filters, setFilters] = useState<MonitorFilterState>(
    INITIAL_MONITOR_FILTERS,
  )
  // 合并后的综合关键词筛选（同时匹配模型名称与 Trace ID / Call ID）
  const [searchKeyword, setSearchKeyword] = useState<string>('')
  // 单焦点 4-Tab 主监控面板当前激活项（默认展示「最近完成」）
  const [activeTab, setActiveTab] = useState<MonitorPanelTab>('recent')

  const currentFilterKey = serializeMonitorFilters(filters)

  // 按 sessionEpoch 与 filterKey 双键隔离页面数据与错误态，杜绝跨筛选误标旧快照
  const [snapshotState, setSnapshotState] = useState<{
    epoch: number
    filterKey: string
    data: MonitorRealtimeSnapshot | null
  }>({ epoch: session.sessionEpoch, filterKey: currentFilterKey, data: null })
  const [errorState, setErrorState] = useState<{
    epoch: number
    filterKey: string
    message: string | null
  }>({
    epoch: session.sessionEpoch,
    filterKey: currentFilterKey,
    message: null,
  })
  const [selectionState, setSelectionState] = useState<{
    epoch: number
    callId: string | null
    source: MonitorPanelTab | null
  }>({ epoch: session.sessionEpoch, callId: null, source: null })

  const snapshot =
    session.authenticated &&
    snapshotState.epoch === session.sessionEpoch &&
    snapshotState.filterKey === currentFilterKey
      ? snapshotState.data
      : null
  const loadError =
    session.authenticated &&
    errorState.epoch === session.sessionEpoch &&
    errorState.filterKey === currentFilterKey
      ? errorState.message
      : null
  const selectedCallId =
    session.authenticated && selectionState.epoch === session.sessionEpoch
      ? selectionState.callId
      : null
  const selectedSource =
    session.authenticated && selectionState.epoch === session.sessionEpoch
      ? selectionState.source
      : null

  const [fetchingStore] = useState<FetchingStore>(createFetchingStore)
  const isFetching = useSyncExternalStore(
    fetchingStore.subscribe,
    fetchingStore.getSnapshot,
  )

  const mountedRef = useRef<boolean>(true)
  const dataSourceRef = useRef(dataSource)
  const sessionEpochRef = useRef<number>(session.sessionEpoch)
  const authenticatedRef = useRef<boolean>(session.authenticated)
  const autoRefreshRef = useRef<boolean>(autoRefresh)
  const filtersRef = useRef<MonitorFilterState>(filters)
  const snapshotRef = useRef<MonitorRealtimeSnapshot | null>(snapshot)
  const prevEpochRef = useRef<number>(session.sessionEpoch)
  const hasLoadedOnceRef = useRef<boolean>(false)

  const seqRef = useRef<number>(0)
  const inFlightRef = useRef<InFlightRequest | null>(null)
  const timerRef = useRef<number | null>(null)

  const triggerElementRef = useRef<HTMLElement | null>(null)
  const fallbackAnchorRef = useRef<HTMLDivElement | null>(null)
  const searchInputRef = useRef<HTMLInputElement | null>(null)

  useLayoutEffect(() => {
    dataSourceRef.current = dataSource
    sessionEpochRef.current = session.sessionEpoch
    authenticatedRef.current = session.authenticated
    autoRefreshRef.current = autoRefresh
    filtersRef.current = filters
    snapshotRef.current = snapshot
  })

  const clearPollTimer = useCallback(() => {
    if (timerRef.current !== null) {
      window.clearInterval(timerRef.current)
      timerRef.current = null
    }
  }, [])

  const abortInFlight = useCallback(() => {
    seqRef.current += 1
    const current = inFlightRef.current
    if (current) {
      inFlightRef.current = null
      current.controller.abort()
    }
    fetchingStore.set(false)
  }, [fetchingStore])

  const runFetch = useCallback(
    (
      trigger: FetchTrigger,
      filtersOverride?: MonitorFilterState,
    ): Promise<void> => {
      const fetchRealtime = dataSourceRef.current.getMonitorRealtime
      if (
        !mountedRef.current ||
        !authenticatedRef.current ||
        typeof fetchRealtime !== 'function'
      ) {
        return Promise.resolve()
      }

      const isHidden =
        typeof document !== 'undefined' && document.visibilityState === 'hidden'

      if (trigger === 'auto') {
        if (!autoRefreshRef.current || isHidden) {
          return Promise.resolve()
        }
        // 单一在途并发锁：上一次请求未结束时跳过本次自动轮询，绝不叠加请求
        if (inFlightRef.current !== null) {
          return Promise.resolve()
        }
      } else if (trigger === 'resume' || trigger === 'visibility') {
        if (isHidden) {
          return Promise.resolve()
        }
        if (inFlightRef.current !== null) {
          return inFlightRef.current.promise
        }
      } else if (trigger === 'manual') {
        if (inFlightRef.current !== null) {
          return inFlightRef.current.promise
        }
      } else {
        abortInFlight()
        if (isHidden) {
          return Promise.resolve()
        }
      }

      const seq = seqRef.current + 1
      seqRef.current = seq
      const requestEpoch = sessionEpochRef.current
      const controller = new AbortController()
      const effectiveFilters = filtersOverride ?? filtersRef.current
      const requestFilterKey = serializeMonitorFilters(effectiveFilters)
      const query = buildMonitorQuery(effectiveFilters)

      fetchingStore.set(true)

      const promise = (async () => {
        try {
          const next = await fetchRealtime(query, controller.signal)
          if (
            !mountedRef.current ||
            seq !== seqRef.current ||
            controller.signal.aborted ||
            !authenticatedRef.current ||
            requestEpoch !== sessionEpochRef.current
          ) {
            return
          }
          snapshotRef.current = next
          setSnapshotState({
            epoch: requestEpoch,
            filterKey: requestFilterKey,
            data: next,
          })
          setErrorState({
            epoch: requestEpoch,
            filterKey: requestFilterKey,
            message: null,
          })
        } catch (err) {
          if (
            !mountedRef.current ||
            seq !== seqRef.current ||
            controller.signal.aborted ||
            isAbortError(err) ||
            !authenticatedRef.current ||
            requestEpoch !== sessionEpochRef.current
          ) {
            return
          }
          if (
            err instanceof ConsoleServiceError &&
            (err.status === 401 || err.kind === 'unauthorized')
          ) {
            clearPollTimer()
          }
          setErrorState({
            epoch: requestEpoch,
            filterKey: requestFilterKey,
            message:
              err instanceof Error
                ? (sanitizeSafeErrorText(err.message) ??
                  '实时监控快照加载失败，请稍后重试。')
                : '实时监控快照加载失败，请稍后重试。',
          })
        } finally {
          if (inFlightRef.current?.seq === seq) {
            inFlightRef.current = null
            fetchingStore.set(false)
          }
        }
      })()

      inFlightRef.current = {
        controller,
        seq,
        trigger,
        promise,
      }

      return promise
    },
    [abortInFlight, clearPollTimer, fetchingStore],
  )

  // 组件挂载/卸载生命周期守卫
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      clearPollTimer()
      abortInFlight()
    }
  }, [abortInFlight, clearPollTimer])

  const {
    channel: filterChannel,
    status: filterStatus,
    model: filterModel,
    traceId: filterTraceId,
  } = filters

  // 会话切换、退出、筛选变更与首屏读取
  useEffect(() => {
    if (!session.authenticated || !hasMonitorApi) {
      clearPollTimer()
      abortInFlight()
      snapshotRef.current = null
      hasLoadedOnceRef.current = false
      prevEpochRef.current = session.sessionEpoch
      return
    }

    const epochChanged = prevEpochRef.current !== session.sessionEpoch
    if (epochChanged) {
      prevEpochRef.current = session.sessionEpoch
      snapshotRef.current = null
    }

    const trigger: FetchTrigger =
      hasLoadedOnceRef.current && !epochChanged ? 'filter' : 'initial'
    hasLoadedOnceRef.current = true

    void runFetch(trigger, {
      channel: filterChannel,
      status: filterStatus,
      model: filterModel,
      traceId: filterTraceId,
    })

    return () => {
      abortInFlight()
    }
  }, [
    session.authenticated,
    session.sessionEpoch,
    filterChannel,
    filterStatus,
    filterModel,
    filterTraceId,
    hasMonitorApi,
    abortInFlight,
    clearPollTimer,
    runFetch,
  ])

  // 页面可见性守卫：隐藏立即停轮询并中止在途，重新可见且未暂停时平稳恢复轮询
  useEffect(() => {
    if (typeof document === 'undefined') return
    const handleVisibilityChange = () => {
      const visible = document.visibilityState !== 'hidden'
      setIsPageVisible(visible)
      if (!visible) {
        clearPollTimer()
        abortInFlight()
      } else if (
        authenticatedRef.current &&
        autoRefreshRef.current &&
        !snapshotRef.current &&
        inFlightRef.current === null
      ) {
        void runFetch('visibility')
      }
    }

    document.addEventListener('visibilitychange', handleVisibilityChange)
    return () => {
      document.removeEventListener('visibilitychange', handleVisibilityChange)
    }
  }, [abortInFlight, clearPollTimer, runFetch])

  // 单一自动轮询定时器：参数变化时总是先清旧定时器再重建，绝不叠加
  useEffect(() => {
    clearPollTimer()
    if (
      !session.authenticated ||
      !hasMonitorApi ||
      !autoRefresh ||
      !isPageVisible
    ) {
      return
    }

    timerRef.current = window.setInterval(() => {
      void runFetch('auto')
    }, intervalSecs * 1000)

    return () => {
      clearPollTimer()
    }
  }, [
    session.authenticated,
    session.sessionEpoch,
    hasMonitorApi,
    autoRefresh,
    isPageVisible,
    intervalSecs,
    clearPollTimer,
    runFetch,
  ])

  const intervalOptions = useMemo(() => {
    const values = new Set<number>(BASE_INTERVAL_PRESETS)
    values.add(intervalSecs)
    return Array.from(values)
      .sort((a, b) => a - b)
      .map((secs) => ({ value: String(secs), label: `${secs}s` }))
  }, [intervalSecs])

  const handleIntervalChange = (nextValue: string) => {
    const parsed = Number(nextValue)
    if (!Number.isFinite(parsed) || parsed <= 0) return
    const rounded = Math.round(parsed)
    setIntervalSecs(rounded)
    writeMonitorRefreshIntervalPreference(rounded)
  }

  const handleSetAutoRefresh = (nextChecked: boolean) => {
    if (!nextChecked) {
      autoRefreshRef.current = false
      setAutoRefresh(false)
      clearPollTimer()
      if (inFlightRef.current?.trigger === 'auto') {
        abortInFlight()
      }
      return
    }
    autoRefreshRef.current = true
    setAutoRefresh(true)
    if (
      typeof document === 'undefined' ||
      document.visibilityState !== 'hidden'
    ) {
      void runFetch('resume')
    }
  }

  const handleManualRefresh = useCallback(() => {
    return runFetch('manual')
  }, [runFetch])

  const handleResetFilters = () => {
    setSearchKeyword('')
    setFilters(INITIAL_MONITOR_FILTERS)
  }

  const handleOpenDetail = useCallback(
    (callId: string, triggerEl: HTMLElement | null, source: MonitorPanelTab) => {
      if (!callId) return
      triggerElementRef.current = triggerEl
      setSelectionState({ epoch: sessionEpochRef.current, callId, source })
    },
    [],
  )

  const handleSelectDetailCall = useCallback((nextCallId: string) => {
    triggerElementRef.current = null
    setSelectionState((prev) => ({
      ...prev,
      epoch: sessionEpochRef.current,
      callId: nextCallId,
    }))
  }, [])

  const handleCloseDetail = useCallback(() => {
    setSelectionState({
      epoch: sessionEpochRef.current,
      callId: null,
      source: null,
    })
  }, [])

  const trimmedSearch = searchKeyword.trim()
  const hasServerFilters = hasActiveMonitorFilters(filters)
  const activeFiltersExist = hasServerFilters || trimmedSearch.length > 0

  const showInitialSkeleton = useDelayedLoading(
    session.authenticated && hasMonitorApi && !snapshot && !loadError && isFetching,
    150,
  )

  const slowThresholdMs =
    snapshot && snapshot.capabilities.slowThresholdMs > 0
      ? snapshot.capabilities.slowThresholdMs
      : DEFAULT_SLOW_THRESHOLD_MS
  const slowThresholdSec = Math.round(slowThresholdMs / 1_000)

  const trueSlowCalls = useMemo<MonitorCallRecord[]>(
    () =>
      snapshot ? filterTrueSlowCalls(snapshot.slow, slowThresholdMs) : [],
    [snapshot, slowThresholdMs],
  )

  // 合并综合搜索框实时匹配模型名称与 Trace ID（同时覆盖 4 个 Tab）
  const filteredActive = useMemo<MonitorCallRecord[]>(() => {
    if (!snapshot) return []
    if (!trimmedSearch) return snapshot.active
    return snapshot.active.filter((item) =>
      matchesMonitorSearch(item, trimmedSearch),
    )
  }, [snapshot, trimmedSearch])

  const filteredRecent = useMemo<MonitorCallRecord[]>(() => {
    if (!snapshot) return []
    if (!trimmedSearch) return snapshot.recent
    return snapshot.recent.filter((item) =>
      matchesMonitorSearch(item, trimmedSearch),
    )
  }, [snapshot, trimmedSearch])

  const filteredSlow = useMemo<MonitorCallRecord[]>(() => {
    if (!trimmedSearch) return trueSlowCalls
    return trueSlowCalls.filter((item) =>
      matchesMonitorSearch(item, trimmedSearch),
    )
  }, [trueSlowCalls, trimmedSearch])

  const filteredEvents = useMemo<MonitorStageEvent[]>(() => {
    if (!snapshot) return []
    if (!trimmedSearch) return snapshot.events
    return snapshot.events.filter((ev) =>
      matchesMonitorSearch(ev, trimmedSearch),
    )
  }, [snapshot, trimmedSearch])

  const tabOptions = useMemo<readonly SegmentedOption<MonitorPanelTab>[]>(() => {
    if (!snapshot) return []
    return [
      {
        value: 'active',
        label: '在途请求',
        count: snapshot.capabilities.activeTracking
          ? filteredActive.length
          : undefined,
      },
      {
        value: 'recent',
        label: '最近完成',
        count: filteredRecent.length,
      },
      {
        value: 'slow',
        label: `慢请求 (≥${slowThresholdSec}s)`,
        count: snapshot.capabilities.durationTracking
          ? filteredSlow.length
          : undefined,
      },
      {
        value: 'events',
        label: '阶段事件流',
        count: snapshot.capabilities.stageEvents
          ? filteredEvents.length
          : undefined,
      },
    ]
  }, [
    snapshot,
    filteredActive.length,
    filteredRecent.length,
    filteredSlow.length,
    filteredEvents.length,
    slowThresholdSec,
  ])

  const drawerOrderedIds = useMemo<readonly string[]>(() => {
    if (!snapshot || !selectedSource) return []
    switch (selectedSource) {
      case 'active':
        return filteredActive.map((item) => item.callId)
      case 'recent':
        return filteredRecent.map((item) => item.callId)
      case 'slow':
        return filteredSlow.map((item) => item.callId)
      case 'events':
        return filteredEvents.map((ev) => ev.callId)
    }
  }, [
    snapshot,
    selectedSource,
    filteredActive,
    filteredRecent,
    filteredSlow,
    filteredEvents,
  ])

  const statusDotClass = loadError
    ? 'bg-[var(--status-abnormal-bar)]'
    : !autoRefresh || !isPageVisible
      ? 'bg-[var(--status-disabled-bar)]'
      : 'bg-[var(--status-normal-bar)]'

  const windowHoverTitle = snapshot
    ? `更新于 ${snapshot.updatedAt} · 窗口 ${snapshot.window.completed.toLocaleString('zh-CN')}/${snapshot.window.completedCapacity.toLocaleString('zh-CN')} · 在途 ${snapshot.window.active.toLocaleString('zh-CN')}`
    : '实时监控'

  const activeTabMetaText = useMemo(() => {
    if (!snapshot) return null
    switch (activeTab) {
      case 'active':
        if (!snapshot.capabilities.activeTracking) return '未采集'
        if (snapshot.window.activeTruncated) {
          return `共 ${snapshot.window.active} 条，仅展示最新 ${snapshot.window.activeCapacity} 条`
        }
        return `在途上限 ${snapshot.window.activeCapacity} 条`
      case 'recent':
        return trimmedSearch
          ? `命中 ${filteredRecent.length} / 窗口 ${snapshot.total}`
          : `展示 ${snapshot.recent.length} / 匹配 ${snapshot.total}`
      case 'slow':
        return snapshot.capabilities.durationTracking
          ? `仅统计耗时 ≥${slowThresholdSec}s`
          : '未采集'
      case 'events':
        return snapshot.capabilities.stageEvents
          ? `${filteredEvents.length} / ${snapshot.window.eventsCapacity}`
          : '未采集'
    }
  }, [
    snapshot,
    activeTab,
    trimmedSearch,
    filteredRecent.length,
    filteredEvents.length,
    slowThresholdSec,
  ])

  return (
    <div
      ref={fallbackAnchorRef}
      tabIndex={-1}
      className="flex min-w-0 flex-col gap-3 outline-none"
    >
      {/* 单行工具栏（.dk-toolbar-box）：左侧渠道/状态/综合搜索/清除 | 右侧更新时间/自动开关/频率/刷新 */}
      <div
        data-slot="monitor-control-bar"
        className="dk-toolbar-box flex flex-wrap items-center justify-between gap-2 px-3 py-2"
      >
        <div className="dk-tb-filters">
          <Select
            value={filters.channel}
            disabled={!session.authenticated || !hasMonitorApi}
            onValueChange={(nextValue) =>
              setFilters((prev) => ({
                ...prev,
                channel: nextValue as MonitorChannelFilterValue,
              }))
            }
          >
            <SelectTrigger
              size="sm"
              filtered={filters.channel !== 'all'}
              aria-label="渠道筛选"
              className="w-[116px] text-[12.5px]"
            >
              <SelectValue placeholder="全部渠道" />
            </SelectTrigger>
            <SelectContent>
              {CHANNEL_FILTER_OPTIONS.map((option) => (
                <SelectItem key={option.value} value={option.value}>
                  {option.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <Select
            value={filters.status}
            disabled={!session.authenticated || !hasMonitorApi}
            onValueChange={(nextValue) =>
              setFilters((prev) => ({
                ...prev,
                status: nextValue as MonitorStatusFilterValue,
              }))
            }
          >
            <SelectTrigger
              size="sm"
              filtered={filters.status !== 'all'}
              aria-label="状态筛选"
              className="w-[132px] text-[12.5px]"
            >
              <SelectValue placeholder="全部状态" />
            </SelectTrigger>
            <SelectContent>
              {STATUS_FILTER_OPTIONS.map((option) => (
                <SelectItem key={option.value} value={option.value}>
                  {option.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <ExpandableSearchInput
            asForm
            inputRef={searchInputRef}
            value={searchKeyword}
            disabled={!session.authenticated || !hasMonitorApi}
            placeholder="搜索模型或 Trace ID…"
            ariaLabel="搜索模型或 Trace ID"
            clearLabel="清空搜索"
            dataSlot="monitor-search"
            onChange={setSearchKeyword}
            onClear={() => setSearchKeyword('')}
            onSubmit={() => {
              // 实时过滤已生效，提交仅阻止表单默认刷新
            }}
          />

          <ClearFiltersButton
            visible={activeFiltersExist}
            dataSlot="monitor-filter-reset"
            label="清除全部筛选"
            focusAfterClearRef={searchInputRef}
            disabled={!session.authenticated || !hasMonitorApi}
            onClear={handleResetFilters}
          />
        </div>

        <div className="dk-tb-actions ml-auto flex-wrap text-[12px] num-tabular">
          <span
            className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]"
            title={windowHoverTitle}
          >
            <span
              className={cn('size-1.5 shrink-0 rounded-full', statusDotClass)}
              aria-hidden="true"
            />
            <span className="whitespace-nowrap">
              {snapshot
                ? `更新 ${formatMonitorTime(snapshot.updatedAt)}`
                : '实时监控'}
            </span>
          </span>

          <span className="h-4 w-px bg-[var(--border)]" aria-hidden="true" />

          <label className="inline-flex cursor-pointer items-center gap-1.5 text-[12px] text-[var(--muted-foreground)] select-none">
            <StretchSwitch
              size="sm"
              checked={autoRefresh}
              disabled={!session.authenticated || !hasMonitorApi}
              aria-label={autoRefresh ? '暂停自动刷新' : '恢复自动刷新'}
              onCheckedChange={handleSetAutoRefresh}
            />
            <span className="whitespace-nowrap">自动</span>
          </label>

          <Select
            value={String(intervalSecs)}
            disabled={!session.authenticated || !hasMonitorApi}
            onValueChange={handleIntervalChange}
          >
            <SelectTrigger
              size="sm"
              aria-label="刷新间隔"
              className="w-[70px] text-[12px] num-tabular"
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {intervalOptions.map((option) => (
                <SelectItem key={option.value} value={option.value}>
                  {option.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <RefreshIconButton
            fetching={isFetching}
            stale={Boolean(snapshot && loadError)}
            label="刷新实时监控"
            disabled={!session.authenticated || !hasMonitorApi}
            onRefresh={handleManualRefresh}
          />
        </div>
      </div>

      {!hasMonitorApi && (
        <Card role="status" className="flex min-h-[260px] flex-col overflow-hidden">
          <CapabilityUnavailableNotice detail="当前运行环境未接入实时监控接口" />
        </Card>
      )}

      {/* 刷新失败但保留上次成功快照：明确提示旧快照已过期与最近更新时间 */}
      {snapshot && loadError && (
        <Card
          role="alert"
          data-testid="monitor-stale-error"
          className="flex flex-wrap items-center gap-3 border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-3.5 py-2.5"
        >
          <AlertTriangle
            className="size-4 shrink-0 text-[var(--status-limited)]"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <div className="min-w-0 flex-1 text-[12.5px]">
            <div className="font-medium text-[var(--foreground)]">
              实时监控刷新失败，当前展示为上次成功快照（已过期 · 最近更新{' '}
              <span className="num-tabular">
                {formatMonitorTime(snapshot.updatedAt)}
              </span>
              ）
            </div>
            <p className="mt-0.5 text-[12px] text-[var(--muted-foreground)]">
              {loadError}
            </p>
          </div>
          <Button
            size="sm"
            variant="secondary"
            disabled={isFetching}
            onClick={() => void runFetch('manual')}
          >
            重试
          </Button>
        </Card>
      )}

      {/* 首次加载失败：明确失败态，绝不以默认 0 伪装成空窗口 */}
      {!snapshot && loadError && (
        <Card
          role="alert"
          data-testid="monitor-initial-error"
          className="flex flex-col items-start gap-3 border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/45 p-5"
        >
          <div className="flex items-center gap-2 text-[14px] font-semibold text-[var(--status-abnormal)]">
            <AlertTriangle
              className="size-4"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>实时监控加载失败</span>
          </div>
          <p className="text-[12.5px] text-[var(--muted-foreground)]">
            {loadError}
          </p>
          <Button
            size="sm"
            variant="secondary"
            disabled={isFetching}
            onClick={() => void runFetch('manual')}
          >
            重新加载
          </Button>
        </Card>
      )}

      {/* 首屏无快照读取中 */}
      {!snapshot &&
        !loadError &&
        hasMonitorApi &&
        session.authenticated &&
        (showInitialSkeleton ? (
          <MonitorInitialSkeleton />
        ) : (
          <div
            className="min-h-[360px]"
            aria-busy="true"
            aria-label="正在加载实时监控快照"
          />
        ))}

      {/* 主监控数据区：5 格紧凑 KPI + 单焦点 4-Tab 占满剩余视口高度主面板 */}
      {snapshot && (
        <>
          <MonitorMetrics
            snapshot={snapshot}
            hasActiveFilters={hasServerFilters}
          />

          <section
            aria-label="实时监控明细"
            className="flex min-w-0 flex-1 flex-col"
          >
            <Card
              data-slot="monitor-main-panel"
              className="flex min-h-[max(360px,calc(100dvh-310px))] flex-1 flex-col overflow-hidden"
            >
              {/* 卡头：左侧 .dk-seg 4-Tab 实时计数分段切换，右侧当前视角上下文摘要 */}
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)]/70 px-3.5 py-2">
                <div className="dk-no-scrollbar max-w-full overflow-x-auto">
                  <SegmentedControl
                    value={activeTab}
                    onValueChange={setActiveTab}
                    options={tabOptions}
                    ariaLabel="实时监控视图"
                    size="sm"
                  />
                </div>
                {activeTabMetaText && (
                  <span
                    className={cn(
                      'text-[12px] tabular-nums',
                      activeTab === 'active' &&
                        snapshot.capabilities.activeTracking &&
                        snapshot.window.activeTruncated
                        ? 'text-[var(--status-limited)]'
                        : 'text-[var(--muted-foreground)]',
                    )}
                  >
                    {activeTabMetaText}
                  </span>
                )}
              </div>

              {/* 内容区：每次仅渲染当前激活 Tab，空数据双轴居中 */}
              <div className="flex min-h-0 flex-1 flex-col">
                {activeTab === 'active' && (
                  !snapshot.capabilities.activeTracking ? (
                    <CapabilityUnavailableNotice detail="未开启在途请求跟踪" />
                  ) : filteredActive.length === 0 ? (
                    <EmptyState
                      variant="table"
                      tone="neutral"
                      title={
                        activeFiltersExist
                          ? '当前筛选条件下无在途请求'
                          : '当前无在途请求'
                      }
                      description={
                        activeFiltersExist
                          ? '可清除筛选条件后重新查看。'
                          : '有新的生图或编辑请求进入时将在此实时显示。'
                      }
                      className="flex flex-1 flex-col items-center justify-center py-8"
                    />
                  ) : isMobile ? (
                    <div className="console-scroll flex-1 divide-y divide-[var(--border)]/70 overflow-y-auto">
                      {filteredActive.map((item) => {
                        const stageLabel = resolveRecordStageLabel(item)
                        return (
                          <div
                            key={item.callId}
                            className="space-y-1.5 px-4 py-3 text-[12.5px]"
                          >
                            <div className="flex items-center justify-between gap-2">
                              <span className="font-mono-tech font-medium text-[var(--foreground)]">
                                {shortCallId(item.callId)}
                              </span>
                              <Badge
                                variant={item.currentStage ? 'info' : 'neutral'}
                              >
                                {stageLabel}
                              </Badge>
                            </div>
                            <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[12px] text-[var(--muted-foreground)]">
                              <span>{formatChannelName(item.channelId)}</span>
                              <span>{formatOperationLabel(item.operation)}</span>
                              <span className="truncate font-mono-tech text-[var(--foreground)]">
                                {item.model || '未知'}
                              </span>
                            </div>
                            <div className="flex items-center justify-between text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                              <span>
                                开始于{' '}
                                {formatMonitorTime(item.startedAt || item.time)}
                              </span>
                              <Button
                                size="sm"
                                variant="ghost"
                                data-monitor-detail-trigger={item.callId}
                                aria-label={`查看在途请求 ${shortCallId(item.callId)} 详情`}
                                onClick={(event) =>
                                  handleOpenDetail(
                                    item.callId,
                                    event.currentTarget,
                                    'active',
                                  )
                                }
                                className="h-7 gap-1 px-2 text-[12px]"
                              >
                                <Eye
                                  className="size-3.5"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                                <span>详情</span>
                              </Button>
                            </div>
                          </div>
                        )
                      })}
                    </div>
                  ) : (
                    <div className="console-scroll max-h-[max(300px,calc(100dvh-368px))] flex-1 overflow-auto">
                      <table className="w-full border-collapse text-left text-[12.5px] num-tabular">
                        <thead className="sticky top-0 z-10 bg-[var(--card)] text-[12px] font-medium text-[var(--muted-foreground)]">
                          <tr className="border-b border-[var(--border)]">
                            <th className="h-8 px-4 font-medium">Call ID</th>
                            <th className="h-8 px-3 font-medium">当前阶段</th>
                            <th className="h-8 px-3 font-medium">渠道</th>
                            <th className="h-8 px-3 font-medium">模型</th>
                            <th className="h-8 px-3 font-medium">操作</th>
                            <th className="h-8 px-3 font-medium">开始时间</th>
                            <th className="h-8 px-4 text-right font-medium">
                              详情
                            </th>
                          </tr>
                        </thead>
                        <tbody className="divide-y divide-[var(--border)]/60">
                          {filteredActive.map((item) => {
                            const stageLabel = resolveRecordStageLabel(item)
                            return (
                              <tr
                                key={item.callId}
                                onClick={(event) => {
                                  const btn =
                                    event.currentTarget.querySelector<HTMLElement>(
                                      '[data-monitor-detail-trigger]',
                                    )
                                  handleOpenDetail(item.callId, btn, 'active')
                                }}
                                className="h-9 cursor-pointer transition-colors hover:bg-[var(--hover)]"
                              >
                                <td className="whitespace-nowrap px-4 font-mono-tech text-[12px] text-[var(--foreground)]">
                                  <span title={item.callId}>
                                    {shortCallId(item.callId)}
                                  </span>
                                </td>
                                <td className="whitespace-nowrap px-3">
                                  <Badge
                                    variant={
                                      item.currentStage ? 'info' : 'neutral'
                                    }
                                  >
                                    {stageLabel}
                                  </Badge>
                                </td>
                                <td className="whitespace-nowrap px-3">
                                  {formatChannelName(item.channelId)}
                                </td>
                                <td className="max-w-[240px] truncate px-3 font-mono-tech text-[12px]">
                                  <span title={item.model || '未知'}>
                                    {item.model || '未知'}
                                  </span>
                                </td>
                                <td className="whitespace-nowrap px-3 text-[var(--muted-foreground)]">
                                  {formatOperationLabel(item.operation)}
                                </td>
                                <td className="whitespace-nowrap px-3 text-[var(--muted-foreground)]">
                                  <span title={item.startedAt || item.time}>
                                    {formatMonitorTime(
                                      item.startedAt || item.time,
                                    )}
                                  </span>
                                </td>
                                <td className="whitespace-nowrap px-4 text-right">
                                  <Button
                                    size="sm"
                                    variant="ghost"
                                    data-monitor-detail-trigger={item.callId}
                                    aria-label={`查看在途请求 ${shortCallId(item.callId)} 详情`}
                                    onClick={(event) => {
                                      event.stopPropagation()
                                      handleOpenDetail(
                                        item.callId,
                                        event.currentTarget,
                                        'active',
                                      )
                                    }}
                                    className="h-7 gap-1 px-2 text-[12px]"
                                  >
                                    <Eye
                                      className="size-3.5"
                                      strokeWidth={1.75}
                                      aria-hidden="true"
                                    />
                                    <span>详情</span>
                                  </Button>
                                </td>
                              </tr>
                            )
                          })}
                        </tbody>
                      </table>
                    </div>
                  )
                )}

                {activeTab === 'recent' && (
                  filteredRecent.length === 0 ? (
                    <EmptyState
                      variant="table"
                      tone="neutral"
                      title={
                        activeFiltersExist
                          ? '当前筛选条件下暂无记录'
                          : '暂无已完成调用记录'
                      }
                      description={
                        activeFiltersExist
                          ? '可清除筛选条件后重新查看。'
                          : '新请求完成后将按时间倒序展示于此。'
                      }
                      className="flex flex-1 flex-col items-center justify-center py-8"
                    />
                  ) : isMobile ? (
                    <div className="console-scroll flex-1 divide-y divide-[var(--border)]/70 overflow-y-auto">
                      {filteredRecent.map((item) => {
                        const statusMeta = getHttpStatusBadgeMeta(item.status)
                        const stageLabel = resolveRecordStageLabel(item)
                        return (
                          <div
                            key={item.callId}
                            className="space-y-1.5 px-4 py-3 text-[12.5px]"
                          >
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <div className="flex items-center gap-1.5">
                                <Badge variant={statusMeta.variant}>
                                  {statusMeta.label}
                                </Badge>
                                <span className="text-[12px] text-[var(--muted-foreground)] num-tabular">
                                  {formatMonitorTime(
                                    item.completedAt ||
                                      item.startedAt ||
                                      item.time,
                                  )}
                                </span>
                              </div>
                              <span className="font-mono-tech text-[12px] font-medium text-[var(--foreground)] num-tabular">
                                {formatDurationMs(item.durationMs)}
                              </span>
                            </div>
                            <div className="flex items-center justify-between gap-2 text-[12px]">
                              <span className="text-[var(--muted-foreground)]">
                                {formatChannelName(item.channelId)} ·{' '}
                                {formatOperationLabel(item.operation)}
                              </span>
                              <span className="text-[11.5px] text-[var(--muted-foreground)]">
                                {stageLabel}
                              </span>
                            </div>
                            <div className="truncate font-mono-tech text-[12px] text-[var(--foreground)]">
                              {item.model || '未知'}
                            </div>
                            <div className="flex items-center justify-between pt-0.5 text-[11.5px] text-[var(--muted-foreground)]">
                              <span className="font-mono-tech">
                                {shortCallId(item.callId)}
                              </span>
                              <Button
                                size="sm"
                                variant="ghost"
                                data-monitor-detail-trigger={item.callId}
                                aria-label={`查看调用 ${shortCallId(item.callId)} 详情`}
                                onClick={(event) =>
                                  handleOpenDetail(
                                    item.callId,
                                    event.currentTarget,
                                    'recent',
                                  )
                                }
                                className="h-7 gap-1 px-2 text-[12px]"
                              >
                                <Eye
                                  className="size-3.5"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                                <span>详情</span>
                              </Button>
                            </div>
                          </div>
                        )
                      })}
                    </div>
                  ) : (
                    <div className="console-scroll max-h-[max(300px,calc(100dvh-368px))] flex-1 overflow-auto">
                      <table className="w-full border-collapse text-left text-[12.5px] num-tabular">
                        <thead className="sticky top-0 z-10 bg-[var(--card)] text-[12px] font-medium text-[var(--muted-foreground)]">
                          <tr className="border-b border-[var(--border)]">
                            <th className="h-8 px-4 font-medium">时间</th>
                            <th className="h-8 px-3 font-medium">状态</th>
                            <th className="h-8 px-3 font-medium">渠道</th>
                            <th className="h-8 px-3 font-medium">模型</th>
                            <th className="h-8 px-3 text-right font-medium">
                              端到端耗时
                            </th>
                            <th className="h-8 px-3 font-medium">阶段</th>
                            <th className="h-8 px-4 text-right font-medium">
                              Call ID
                            </th>
                          </tr>
                        </thead>
                        <tbody className="divide-y divide-[var(--border)]/60">
                          {filteredRecent.map((item) => {
                            const statusMeta = getHttpStatusBadgeMeta(item.status)
                            const stageLabel = resolveRecordStageLabel(item)
                            const isSlowRow =
                              typeof item.durationMs === 'number' &&
                              item.durationMs >= slowThresholdMs
                            return (
                              <tr
                                key={item.callId}
                                onClick={(event) => {
                                  const btn =
                                    event.currentTarget.querySelector<HTMLElement>(
                                      '[data-monitor-detail-trigger]',
                                    )
                                  handleOpenDetail(item.callId, btn, 'recent')
                                }}
                                className="h-9 cursor-pointer transition-colors hover:bg-[var(--hover)]"
                              >
                                <td className="whitespace-nowrap px-4 text-[var(--muted-foreground)]">
                                  <span
                                    title={
                                      item.completedAt ||
                                      item.startedAt ||
                                      item.time
                                    }
                                  >
                                    {formatMonitorTime(
                                      item.completedAt ||
                                        item.startedAt ||
                                        item.time,
                                    )}
                                  </span>
                                </td>
                                <td className="whitespace-nowrap px-3">
                                  <Badge variant={statusMeta.variant}>
                                    {statusMeta.label}
                                  </Badge>
                                </td>
                                <td className="whitespace-nowrap px-3">
                                  {formatChannelName(item.channelId)}
                                </td>
                                <td className="max-w-[240px] truncate px-3 font-mono-tech text-[12px]">
                                  <span title={item.model || '未知'}>
                                    {item.model || '未知'}
                                  </span>
                                </td>
                                <td
                                  className={cn(
                                    'whitespace-nowrap px-3 text-right font-mono-tech text-[12px]',
                                    isSlowRow
                                      ? 'font-semibold text-[var(--status-limited)]'
                                      : 'text-[var(--foreground)]',
                                  )}
                                >
                                  {formatDurationMs(item.durationMs)}
                                </td>
                                <td className="whitespace-nowrap px-3 text-[12px] text-[var(--muted-foreground)]">
                                  {stageLabel}
                                </td>
                                <td className="whitespace-nowrap px-4 text-right">
                                  <Button
                                    size="sm"
                                    variant="ghost"
                                    data-monitor-detail-trigger={item.callId}
                                    aria-label={`查看调用 ${shortCallId(item.callId)} 详情`}
                                    onClick={(event) => {
                                      event.stopPropagation()
                                      handleOpenDetail(
                                        item.callId,
                                        event.currentTarget,
                                        'recent',
                                      )
                                    }}
                                    className="h-7 gap-1 px-2 font-mono-tech text-[12px]"
                                  >
                                    <span>{shortCallId(item.callId)}</span>
                                    <Eye
                                      className="size-3"
                                      strokeWidth={1.75}
                                      aria-hidden="true"
                                    />
                                  </Button>
                                </td>
                              </tr>
                            )
                          })}
                        </tbody>
                      </table>
                    </div>
                  )
                )}

                {activeTab === 'slow' && (
                  !snapshot.capabilities.durationTracking ? (
                    <CapabilityUnavailableNotice detail="未开启请求耗时采集" />
                  ) : filteredSlow.length === 0 ? (
                    <EmptyState
                      variant="table"
                      tone="neutral"
                      title={
                        activeFiltersExist
                          ? `当前筛选条件下暂无耗时 ≥${slowThresholdSec}s 的慢请求`
                          : `暂无耗时 ≥${slowThresholdSec}s 的慢请求`
                      }
                      description={
                        activeFiltersExist
                          ? '可清除筛选条件后重新查看。'
                          : '慢请求按端到端耗时阈值独立判定，不包含快速失败请求。'
                      }
                      className="flex flex-1 flex-col items-center justify-center py-8"
                    />
                  ) : isMobile ? (
                    <div className="console-scroll flex-1 divide-y divide-[var(--border)]/70 overflow-y-auto">
                      {filteredSlow.map((item) => {
                        const statusMeta = getHttpStatusBadgeMeta(item.status)
                        const isVerySlow =
                          typeof item.durationMs === 'number' &&
                          item.durationMs >= VERY_SLOW_THRESHOLD_MS
                        return (
                          <div
                            key={item.callId}
                            className="space-y-1.5 px-4 py-3 text-[12.5px]"
                          >
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <div className="flex items-center gap-1.5">
                                <Badge
                                  variant={isVerySlow ? 'abnormal' : 'limited'}
                                  className="font-mono-tech"
                                >
                                  {formatDurationMs(item.durationMs)}
                                </Badge>
                                <Badge variant={statusMeta.variant}>
                                  {statusMeta.label}
                                </Badge>
                              </div>
                              <span className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                                {formatMonitorTime(
                                  item.completedAt || item.startedAt || item.time,
                                )}
                              </span>
                            </div>
                            <div className="flex items-center justify-between gap-2 text-[12px]">
                              <span className="text-[var(--muted-foreground)]">
                                {formatChannelName(item.channelId)}
                              </span>
                              <span className="truncate font-mono-tech text-[var(--foreground)]">
                                {item.model || '未知'}
                              </span>
                            </div>
                            {item.error && item.error.trim().length > 0 && (
                              <p className="truncate font-mono-tech text-[11.5px] text-[var(--status-abnormal)]">
                                {item.error}
                              </p>
                            )}
                            <div className="flex items-center justify-between pt-0.5 text-[11.5px] text-[var(--muted-foreground)]">
                              <span className="font-mono-tech">
                                {shortCallId(item.callId)}
                              </span>
                              <Button
                                size="sm"
                                variant="ghost"
                                data-monitor-detail-trigger={item.callId}
                                aria-label={`查看慢请求 ${shortCallId(item.callId)} 详情`}
                                onClick={(event) =>
                                  handleOpenDetail(
                                    item.callId,
                                    event.currentTarget,
                                    'slow',
                                  )
                                }
                                className="h-7 gap-1 px-2 text-[12px]"
                              >
                                <Eye
                                  className="size-3.5"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                                <span>详情</span>
                              </Button>
                            </div>
                          </div>
                        )
                      })}
                    </div>
                  ) : (
                    <div className="console-scroll max-h-[max(300px,calc(100dvh-368px))] flex-1 overflow-auto">
                      <table className="w-full border-collapse text-left text-[12.5px] num-tabular">
                        <thead className="sticky top-0 z-10 bg-[var(--card)] text-[12px] font-medium text-[var(--muted-foreground)]">
                          <tr className="border-b border-[var(--border)]">
                            <th className="h-8 px-4 font-medium">时间</th>
                            <th className="h-8 px-3 font-medium">端到端耗时</th>
                            <th className="h-8 px-3 font-medium">状态</th>
                            <th className="h-8 px-3 font-medium">渠道</th>
                            <th className="h-8 px-3 font-medium">模型</th>
                            <th className="h-8 px-3 font-medium">错误摘要</th>
                            <th className="h-8 px-4 text-right font-medium">
                              Call ID
                            </th>
                          </tr>
                        </thead>
                        <tbody className="divide-y divide-[var(--border)]/60">
                          {filteredSlow.map((item) => {
                            const statusMeta = getHttpStatusBadgeMeta(item.status)
                            const isVerySlow =
                              typeof item.durationMs === 'number' &&
                              item.durationMs >= VERY_SLOW_THRESHOLD_MS
                            return (
                              <tr
                                key={item.callId}
                                onClick={(event) => {
                                  const btn =
                                    event.currentTarget.querySelector<HTMLElement>(
                                      '[data-monitor-detail-trigger]',
                                    )
                                  handleOpenDetail(item.callId, btn, 'slow')
                                }}
                                className="h-9 cursor-pointer transition-colors hover:bg-[var(--hover)]"
                              >
                                <td className="whitespace-nowrap px-4 text-[var(--muted-foreground)]">
                                  <span
                                    title={
                                      item.completedAt ||
                                      item.startedAt ||
                                      item.time
                                    }
                                  >
                                    {formatMonitorTime(
                                      item.completedAt ||
                                        item.startedAt ||
                                        item.time,
                                    )}
                                  </span>
                                </td>
                                <td className="whitespace-nowrap px-3">
                                  <Badge
                                    variant={isVerySlow ? 'abnormal' : 'limited'}
                                    className="font-mono-tech"
                                  >
                                    {formatDurationMs(item.durationMs)}
                                  </Badge>
                                </td>
                                <td className="whitespace-nowrap px-3">
                                  <Badge variant={statusMeta.variant}>
                                    {statusMeta.label}
                                  </Badge>
                                </td>
                                <td className="whitespace-nowrap px-3">
                                  {formatChannelName(item.channelId)}
                                </td>
                                <td className="max-w-[200px] truncate px-3 font-mono-tech text-[12px]">
                                  <span title={item.model || '未知'}>
                                    {item.model || '未知'}
                                  </span>
                                </td>
                                <td className="max-w-[220px] truncate px-3 font-mono-tech text-[11.5px]">
                                  {item.error && item.error.trim().length > 0 ? (
                                    <span
                                      title={item.error}
                                      className="text-[var(--status-abnormal)]"
                                    >
                                      {item.error}
                                    </span>
                                  ) : (
                                    <span className="text-[var(--subtle-foreground)]">
                                      —
                                    </span>
                                  )}
                                </td>
                                <td className="whitespace-nowrap px-4 text-right">
                                  <Button
                                    size="sm"
                                    variant="ghost"
                                    data-monitor-detail-trigger={item.callId}
                                    aria-label={`查看慢请求 ${shortCallId(item.callId)} 详情`}
                                    onClick={(event) => {
                                      event.stopPropagation()
                                      handleOpenDetail(
                                        item.callId,
                                        event.currentTarget,
                                        'slow',
                                      )
                                    }}
                                    className="h-7 gap-1 px-2 font-mono-tech text-[12px]"
                                  >
                                    <span>{shortCallId(item.callId)}</span>
                                    <Eye
                                      className="size-3"
                                      strokeWidth={1.75}
                                      aria-hidden="true"
                                    />
                                  </Button>
                                </td>
                              </tr>
                            )
                          })}
                        </tbody>
                      </table>
                    </div>
                  )
                )}

                {activeTab === 'events' && (
                  !snapshot.capabilities.stageEvents ? (
                    <CapabilityUnavailableNotice detail="未开启阶段事件采集" />
                  ) : filteredEvents.length === 0 ? (
                    <EmptyState
                      variant="table"
                      tone="neutral"
                      title={
                        activeFiltersExist
                          ? '当前筛选条件下暂无阶段事件'
                          : '暂无阶段事件记录'
                      }
                      description={
                        activeFiltersExist
                          ? '可清除筛选条件后重新查看。'
                          : '请求流转各执行阶段时将在此按时间倒序记录。'
                      }
                      className="flex flex-1 flex-col items-center justify-center py-8"
                    />
                  ) : (
                    <ol className="console-scroll max-h-[max(300px,calc(100dvh-368px))] flex-1 divide-y divide-[var(--border)]/60 overflow-y-auto">
                      {filteredEvents.map((ev, index) => {
                        const stageMeta = getStageStatusBadgeMeta(ev.status)
                        return (
                          <li
                            key={`${ev.callId}-${ev.stage}-${ev.at}-${index}`}
                            onClick={(event) => {
                              const btn =
                                event.currentTarget.querySelector<HTMLElement>(
                                  '[data-monitor-detail-trigger]',
                                )
                              handleOpenDetail(ev.callId, btn, 'events')
                            }}
                            className="flex cursor-pointer flex-wrap items-center justify-between gap-x-3 gap-y-1 px-4 py-2 text-[12px] transition-colors hover:bg-[var(--hover)] num-tabular"
                          >
                            <div className="flex min-w-0 flex-wrap items-center gap-2">
                              <span
                                className="font-mono-tech text-[11.5px] text-[var(--muted-foreground)]"
                                title={ev.at}
                              >
                                {formatMonitorTime(ev.at)}
                              </span>
                              <span className="font-medium text-[var(--foreground)]">
                                {formatStageLabel(ev.stage)}
                              </span>
                              <Badge variant={stageMeta.variant}>
                                {stageMeta.label}
                              </Badge>
                              <span className="font-mono-tech text-[11.5px] text-[var(--muted-foreground)]">
                                {formatDurationMs(ev.elapsedMs)}
                              </span>
                            </div>

                            <div className="flex min-w-0 flex-wrap items-center gap-2 text-[11.5px] text-[var(--muted-foreground)]">
                              <span className="truncate">
                                {formatChannelName(ev.channelId)}
                                {ev.model ? ` · ${ev.model}` : ''}
                              </span>
                              <Button
                                size="sm"
                                variant="ghost"
                                data-monitor-detail-trigger={ev.callId}
                                aria-label={`查看事件关联调用 ${shortCallId(ev.callId)} 详情`}
                                onClick={(event) => {
                                  event.stopPropagation()
                                  handleOpenDetail(
                                    ev.callId,
                                    event.currentTarget,
                                    'events',
                                  )
                                }}
                                className="h-6 gap-1 px-1.5 font-mono-tech text-[11.5px] text-[var(--primary-text)]"
                              >
                                <span>{shortCallId(ev.callId)}</span>
                                <Eye
                                  className="size-3"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                              </Button>
                            </div>
                          </li>
                        )
                      })}
                    </ol>
                  )
                )}
              </div>
            </Card>
          </section>
        </>
      )}

      {/* 单次调用详情抽屉（仅在点击时按需请求，支持 Alt+↑/↓ 连续翻阅） */}
      <MonitorDetailDrawer
        callId={selectedCallId}
        isMobile={isMobile}
        slowThresholdMs={slowThresholdMs}
        orderedIds={drawerOrderedIds}
        onSelectCall={handleSelectDetailCall}
        triggerElementRef={triggerElementRef}
        fallbackAnchorRef={fallbackAnchorRef}
        onClose={handleCloseDetail}
      />
    </div>
  )
}

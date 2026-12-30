import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type FormEvent,
  type KeyboardEvent,
} from 'react'
import {
  Activity,
  AlertTriangle,
  Clock,
  Eye,
  Info,
  Pause,
  Play,
  Radio,
  RotateCcw,
  Search,
  Timer,
  Workflow,
} from 'lucide-react'
import { isAbortError } from '@/api/http'
import { sanitizeSafeErrorText } from '@/api/schemas'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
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
  ConsoleServiceError,
  type MonitorCallRecord,
  type MonitorRealtimeSnapshot,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import {
  MAX_MONITOR_REFRESH_INTERVAL_SECS,
  MIN_MONITOR_REFRESH_INTERVAL_SECS,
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
      className="flex items-start gap-2 rounded-lg border border-dashed border-[var(--border-strong)] bg-[var(--canvas)] px-3.5 py-3 text-[12px] text-[var(--muted-foreground)]"
    >
      <Info
        size={14}
        className="mt-0.5 shrink-0 text-[var(--status-info)]"
        aria-hidden="true"
      />
      <span>当前接口未提供该采集能力（{detail}）</span>
    </div>
  )
}

function MonitorInitialSkeleton() {
  return (
    <div
      data-testid="monitor-skeleton"
      aria-busy="true"
      className="space-y-[12px]"
    >
      <Card className="console-skeleton h-[90px]" />
      <Card className="console-skeleton h-[132px]" />
      <Card className="console-skeleton h-[260px]" />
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
  const [intervalInput, setIntervalInput] = useState<string>(() =>
    String(intervalSecs),
  )
  const [autoRefresh, setAutoRefresh] = useState<boolean>(true)
  const [isPageVisible, setIsPageVisible] = useState<boolean>(() =>
    typeof document === 'undefined'
      ? true
      : document.visibilityState !== 'hidden',
  )

  const [filters, setFilters] = useState<MonitorFilterState>(
    INITIAL_MONITOR_FILTERS,
  )
  const [modelDraft, setModelDraft] = useState<string>('')
  const [traceIdDraft, setTraceIdDraft] = useState<string>('')

  const currentFilterKey = serializeMonitorFilters(filters)

  // 按 sessionEpoch 与 filterKey 绑定页面数据与错误态：登出、会话切换或切换筛选条件后立即隔离，
  // 跨筛选失败时不借用旧筛选快照误标为新筛选的「筛选命中」过期数据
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
  }>({ epoch: session.sessionEpoch, callId: null })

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

  // 在 layout 阶段同步最新渲染上下文到 refs，满足 React 19 严格 refs 规范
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
        // initial / filter：立即中止旧在途请求并递增请求序号，彻底隔离迟到响应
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

  const applyIntervalInput = useCallback(() => {
    const trimmed = intervalInput.trim()
    if (trimmed.length === 0) {
      setIntervalInput(String(intervalSecs))
      return
    }
    const parsed = Number(trimmed)
    if (!Number.isFinite(parsed)) {
      // 非法输入回退当前合法值，不破坏已有定时器
      setIntervalInput(String(intervalSecs))
      return
    }
    const clamped = Math.min(
      MAX_MONITOR_REFRESH_INTERVAL_SECS,
      Math.max(MIN_MONITOR_REFRESH_INTERVAL_SECS, Math.round(parsed)),
    )
    setIntervalInput(String(clamped))
    if (clamped !== intervalSecs) {
      setIntervalSecs(clamped)
    }
    writeMonitorRefreshIntervalPreference(clamped)
  }, [intervalInput, intervalSecs])

  const handleIntervalKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (event.key === 'Enter') {
      event.preventDefault()
      applyIntervalInput()
    } else if (event.key === 'Escape') {
      event.preventDefault()
      setIntervalInput(String(intervalSecs))
    }
  }

  const handleToggleAutoRefresh = () => {
    if (autoRefresh) {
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
    // 恢复自动刷新时立即触发一次读取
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

  const handleApplyTextFilters = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    setFilters((prev) => ({
      ...prev,
      model: modelDraft.trim(),
      traceId: traceIdDraft.trim(),
    }))
  }

  const handleResetFilters = () => {
    setModelDraft('')
    setTraceIdDraft('')
    setFilters(INITIAL_MONITOR_FILTERS)
  }

  const handleOpenDetail = useCallback(
    (callId: string, triggerEl: HTMLElement | null) => {
      if (!callId) return
      triggerElementRef.current = triggerEl
      setSelectionState({ epoch: sessionEpochRef.current, callId })
    },
    [],
  )

  const handleCloseDetail = useCallback(() => {
    setSelectionState({ epoch: sessionEpochRef.current, callId: null })
  }, [])

  const activeFiltersExist = useMemo(
    () =>
      hasActiveMonitorFilters(filters) ||
      modelDraft.trim().length > 0 ||
      traceIdDraft.trim().length > 0,
    [filters, modelDraft, traceIdDraft],
  )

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

  const statusIndicator = (() => {
    if (loadError) {
      return {
        label: '刷新异常',
        dotClass: 'bg-[var(--status-abnormal-bar)]',
        variant: 'abnormal' as const,
      }
    }
    if (!autoRefresh) {
      return {
        label: '已暂停',
        dotClass: 'bg-[var(--status-disabled-bar)]',
        variant: 'neutral' as const,
      }
    }
    if (!isPageVisible) {
      return {
        label: '后台暂停',
        dotClass: 'bg-[var(--status-disabled-bar)]',
        variant: 'neutral' as const,
      }
    }
    return {
      label: `每 ${intervalSecs}s 自动刷新`,
      dotClass: 'bg-[var(--status-normal-bar)]',
      variant: 'normal' as const,
    }
  })()

  return (
    <div
      ref={fallbackAnchorRef}
      tabIndex={-1}
      className="min-w-0 space-y-[12px] outline-none"
    >
      {/* 顶部控制条：内存窗口说明 + 轮询控制 + 多维筛选 */}
      <Card className="space-y-2.5 px-3.5 py-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 flex-wrap items-center gap-2 text-[12px] num-tabular">
            <Badge
              variant={statusIndicator.variant}
              className="h-6 rounded-full px-2.5 text-[11.5px]"
            >
              <span
                className={cn(
                  'size-1.5 shrink-0 rounded-full',
                  statusIndicator.dotClass,
                )}
                aria-hidden="true"
              />
              <span>{statusIndicator.label}</span>
            </Badge>

            {snapshot ? (
              <>
                <span className="font-medium text-[var(--foreground)]">
                  窗口 {snapshot.window.completed.toLocaleString('zh-CN')} /{' '}
                  {snapshot.window.completedCapacity.toLocaleString('zh-CN')} ·
                  在途 {snapshot.window.active.toLocaleString('zh-CN')}
                </span>
                <span
                  className="inline-flex items-center gap-1 text-[11.5px] text-[var(--muted-foreground)]"
                  title={`服务端快照时间：${snapshot.updatedAt}`}
                >
                  <Clock size={12} aria-hidden="true" />
                  <span>最近更新 {formatMonitorTime(snapshot.updatedAt)}</span>
                </span>
              </>
            ) : (
              <span className="text-[var(--muted-foreground)]">
                进程内实时监控窗口
              </span>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <Button
              size="sm"
              variant={autoRefresh ? 'secondary' : 'primary'}
              aria-pressed={autoRefresh}
              aria-label={autoRefresh ? '暂停自动刷新' : '恢复自动刷新'}
              disabled={!session.authenticated || !hasMonitorApi}
              onClick={handleToggleAutoRefresh}
              className="h-8 gap-1.5 px-2.5 text-[12px]"
            >
              {autoRefresh ? (
                <>
                  <Pause size={13} aria-hidden="true" />
                  <span>暂停</span>
                </>
              ) : (
                <>
                  <Play size={13} aria-hidden="true" />
                  <span>恢复</span>
                </>
              )}
            </Button>

            <label className="inline-flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
              <span className="whitespace-nowrap">间隔</span>
              <Input
                aria-label="刷新间隔（秒）"
                inputMode="numeric"
                value={intervalInput}
                disabled={!session.authenticated || !hasMonitorApi}
                onChange={(event) => setIntervalInput(event.target.value)}
                onBlur={applyIntervalInput}
                onKeyDown={handleIntervalKeyDown}
                className="h-8 w-[64px] px-2 text-center font-mono-tech text-[12.5px] num-tabular"
              />
              <span>秒</span>
            </label>

            <RefreshButton
              label="刷新实时监控"
              disabled={isFetching || !session.authenticated || !hasMonitorApi}
              onRefresh={handleManualRefresh}
            />
          </div>
        </div>

        <p className="text-[11.5px] text-[var(--muted-foreground)]">
          仅展示当前 Go 进程内存窗口（重启不保留，不可替代持久历史日志）；1000 条完成窗口不代表固定时间跨度。
        </p>

        {/* 筛选条：Radix Select（零原生 select）+ 模型/Trace ID 精确筛选 */}
        <form
          onSubmit={handleApplyTextFilters}
          className="flex flex-wrap items-center gap-2 border-t border-[var(--border)] pt-2.5"
        >
          <div className="w-[136px] shrink-0">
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
              <SelectTrigger aria-label="渠道筛选" className="h-8 w-full text-[12.5px]">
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
          </div>

          <div className="w-[144px] shrink-0">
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
              <SelectTrigger aria-label="状态筛选" className="h-8 w-full text-[12.5px]">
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
          </div>

          <Input
            aria-label="模型筛选"
            placeholder="模型（精确匹配）"
            value={modelDraft}
            disabled={!session.authenticated || !hasMonitorApi}
            onChange={(event) => setModelDraft(event.target.value)}
            className="h-8 min-w-[140px] flex-1 basis-[160px] text-[12.5px]"
          />

          <Input
            aria-label="Trace ID 筛选"
            placeholder="Trace ID（区分大小写）"
            value={traceIdDraft}
            disabled={!session.authenticated || !hasMonitorApi}
            onChange={(event) => setTraceIdDraft(event.target.value)}
            className="h-8 min-w-[160px] flex-1 basis-[190px] font-mono-tech text-[12.5px]"
          />

          <div className="flex items-center gap-1.5">
            <Button
              type="submit"
              size="sm"
              variant="secondary"
              disabled={!session.authenticated || !hasMonitorApi}
              className="h-8 gap-1.5 px-2.5 text-[12px]"
            >
              <Search size={13} aria-hidden="true" />
              <span>筛选</span>
            </Button>

            {activeFiltersExist && (
              <Button
                type="button"
                size="sm"
                variant="ghost"
                disabled={!session.authenticated || !hasMonitorApi}
                onClick={handleResetFilters}
                className="h-8 gap-1 px-2 text-[12px]"
              >
                <RotateCcw size={13} aria-hidden="true" />
                <span>重置</span>
              </Button>
            )}
          </div>
        </form>
      </Card>

      {!hasMonitorApi && (
        <Card role="status" className="p-4">
          <CapabilityUnavailableNotice detail="当前运行数据源未接入实时监控接口" />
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
            size={16}
            className="shrink-0 text-[var(--status-limited)]"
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
            <AlertTriangle size={16} aria-hidden="true" />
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

      {/* 主监控数据区 */}
      {snapshot && (
        <>
          <MonitorMetrics
            snapshot={snapshot}
            hasActiveFilters={hasActiveMonitorFilters(filters)}
          />

          {/* 面板 1：在途请求（active） */}
          <section aria-labelledby="monitor-active-heading">
            <Card className="overflow-hidden">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)] px-4 py-2.5">
                <div className="flex flex-wrap items-center gap-2">
                  <Radio
                    size={14}
                    className="shrink-0 text-[var(--primary)]"
                    aria-hidden="true"
                  />
                  <h2
                    id="monitor-active-heading"
                    className="text-[13.5px] font-semibold text-[var(--foreground)]"
                  >
                    在途请求
                  </h2>
                  <Badge variant="info">
                    {snapshot.capabilities.activeTracking
                      ? `${snapshot.active.length} 条`
                      : '未采集'}
                  </Badge>
                  {snapshot.capabilities.activeTracking &&
                    snapshot.window.activeTruncated && (
                      <Badge variant="limited">
                        在途总数 {snapshot.window.active}，明细仅展示最新{' '}
                        {snapshot.window.activeCapacity} 条
                      </Badge>
                    )}
                </div>
                <span className="text-[11.5px] text-[var(--muted-foreground)]">
                  点击 Call ID 查看当前阶段与元数据
                </span>
              </div>

              <div className="p-3">
                {!snapshot.capabilities.activeTracking ? (
                  <CapabilityUnavailableNotice detail="未启用在途请求跟踪" />
                ) : snapshot.active.length === 0 ? (
                  <div className="flex items-center justify-between rounded-lg border border-dashed border-[var(--border)] bg-[var(--canvas)]/60 px-3.5 py-2.5 text-[12px] text-[var(--muted-foreground)]">
                    <span>当前没有正在执行的在途请求。</span>
                    <span className="num-tabular">在途 0</span>
                  </div>
                ) : isMobile ? (
                  <div className="space-y-2">
                    {snapshot.active.map((item) => {
                      const stageLabel = resolveRecordStageLabel(item)
                      return (
                        <div
                          key={item.callId}
                          className="space-y-2 rounded-lg border border-[var(--border)] bg-[var(--canvas)] p-3 text-[12.5px]"
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="font-mono-tech font-medium text-[var(--foreground)]">
                              {shortCallId(item.callId)}
                            </span>
                            <Badge variant={item.currentStage ? 'info' : 'neutral'}>
                              {stageLabel}
                            </Badge>
                          </div>
                          <div className="grid grid-cols-2 gap-x-3 gap-y-1 text-[12px] text-[var(--muted-foreground)]">
                            <span className="truncate">
                              渠道：{formatChannelName(item.channelId)}
                            </span>
                            <span className="truncate">
                              操作：{formatOperationLabel(item.operation)}
                            </span>
                            <span className="col-span-2 truncate font-mono-tech text-[var(--foreground)]">
                              模型：{item.model || '未知'}
                            </span>
                          </div>
                          <div className="flex items-center justify-between border-t border-[var(--border)] pt-2 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                            <span>
                              开始：{formatMonitorTime(item.startedAt || item.time)}
                            </span>
                            <Button
                              size="sm"
                              variant="ghost"
                              data-monitor-detail-trigger={item.callId}
                              aria-label={`查看在途请求 ${shortCallId(item.callId)} 详情`}
                              onClick={(event) =>
                                handleOpenDetail(item.callId, event.currentTarget)
                              }
                              className="h-7 gap-1 px-2 text-[12px]"
                            >
                              <Eye size={13} aria-hidden="true" />
                              <span>详情</span>
                            </Button>
                          </div>
                        </div>
                      )
                    })}
                  </div>
                ) : (
                  <div className="console-scroll max-h-[260px] overflow-auto rounded-lg border border-[var(--border)]">
                    <table className="w-full border-collapse text-left text-[12.5px] num-tabular">
                      <thead className="sticky top-0 z-10 bg-[var(--elevated)] text-[11.5px] font-medium text-[var(--muted-foreground)]">
                        <tr className="border-b border-[var(--border)]">
                          <th className="px-3 py-2 font-medium">Call ID</th>
                          <th className="px-3 py-2 font-medium">当前阶段</th>
                          <th className="px-3 py-2 font-medium">渠道</th>
                          <th className="px-3 py-2 font-medium">模型</th>
                          <th className="px-3 py-2 font-medium">操作</th>
                          <th className="px-3 py-2 font-medium">开始时间</th>
                          <th className="px-3 py-2 text-right font-medium">
                            详情
                          </th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-[var(--border)]">
                        {snapshot.active.map((item) => {
                          const stageLabel = resolveRecordStageLabel(item)
                          return (
                            <tr
                              key={item.callId}
                              onClick={(event) => {
                                const btn =
                                  event.currentTarget.querySelector<HTMLElement>(
                                    '[data-monitor-detail-trigger]',
                                  )
                                handleOpenDetail(item.callId, btn)
                              }}
                              className="cursor-pointer transition-colors hover:bg-[var(--hover)]"
                            >
                              <td className="whitespace-nowrap px-3 py-2 font-mono-tech text-[12px] text-[var(--foreground)]">
                                <span title={item.callId}>
                                  {shortCallId(item.callId)}
                                </span>
                              </td>
                              <td className="whitespace-nowrap px-3 py-2">
                                <Badge
                                  variant={item.currentStage ? 'info' : 'neutral'}
                                >
                                  {stageLabel}
                                </Badge>
                              </td>
                              <td className="whitespace-nowrap px-3 py-2">
                                {formatChannelName(item.channelId)}
                              </td>
                              <td className="max-w-[220px] truncate px-3 py-2 font-mono-tech text-[12px]">
                                <span title={item.model || '未知'}>
                                  {item.model || '未知'}
                                </span>
                              </td>
                              <td className="whitespace-nowrap px-3 py-2 text-[var(--muted-foreground)]">
                                {formatOperationLabel(item.operation)}
                              </td>
                              <td className="whitespace-nowrap px-3 py-2 text-[var(--muted-foreground)]">
                                <span title={item.startedAt || item.time}>
                                  {formatMonitorTime(item.startedAt || item.time)}
                                </span>
                              </td>
                              <td className="whitespace-nowrap px-3 py-2 text-right">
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
                                    )
                                  }}
                                  className="h-7 gap-1 px-2 text-[12px]"
                                >
                                  <Eye size={13} aria-hidden="true" />
                                  <span>详情</span>
                                </Button>
                              </td>
                            </tr>
                          )
                        })}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>
            </Card>
          </section>

          {/* 面板 2：最近完成（recent） */}
          <section aria-labelledby="monitor-recent-heading">
            <Card className="overflow-hidden">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)] px-4 py-2.5">
                <div className="flex flex-wrap items-center gap-2">
                  <Activity
                    size={14}
                    className="shrink-0 text-[var(--status-info)]"
                    aria-hidden="true"
                  />
                  <h2
                    id="monitor-recent-heading"
                    className="text-[13.5px] font-semibold text-[var(--foreground)]"
                  >
                    最近完成
                  </h2>
                  <Badge variant="neutral">
                    展示 {snapshot.recent.length} / 匹配 {snapshot.total}
                  </Badge>
                </div>
                <span className="text-[11.5px] text-[var(--muted-foreground)]">
                  按完成时间倒序 · 点击任一行查看阶段时间线
                </span>
              </div>

              <div className="p-3">
                {snapshot.recent.length === 0 ? (
                  <div className="rounded-lg border border-dashed border-[var(--border)] bg-[var(--canvas)]/60 px-4 py-6 text-center text-[12.5px] text-[var(--muted-foreground)]">
                    {hasActiveMonitorFilters(filters)
                      ? '当前筛选条件下暂无已完成调用记录。'
                      : '当前进程内存窗口暂无已完成调用记录。'}
                  </div>
                ) : isMobile ? (
                  <div className="space-y-2">
                    {snapshot.recent.map((item) => {
                      const statusMeta = getHttpStatusBadgeMeta(item.status)
                      const stageLabel = resolveRecordStageLabel(item)
                      return (
                        <div
                          key={item.callId}
                          className="space-y-2 rounded-lg border border-[var(--border)] bg-[var(--canvas)] p-3 text-[12.5px]"
                        >
                          <div className="flex flex-wrap items-center justify-between gap-2">
                            <div className="flex items-center gap-1.5">
                              <Badge variant={statusMeta.variant}>
                                {statusMeta.label}
                              </Badge>
                              <span className="text-[12px] text-[var(--muted-foreground)] num-tabular">
                                {formatMonitorTime(
                                  item.completedAt || item.startedAt || item.time,
                                )}
                              </span>
                            </div>
                            <span className="font-mono-tech text-[12px] font-medium text-[var(--foreground)] num-tabular">
                              {formatDurationMs(item.durationMs)}
                            </span>
                          </div>
                          <div className="space-y-1 text-[12px]">
                            <div className="flex items-center justify-between gap-2">
                              <span className="text-[var(--muted-foreground)]">
                                {formatChannelName(item.channelId)} ·{' '}
                                {formatOperationLabel(item.operation)}
                              </span>
                              <Badge variant="neutral">{stageLabel}</Badge>
                            </div>
                            <div className="truncate font-mono-tech text-[var(--foreground)]">
                              {item.model || '未知'}
                            </div>
                          </div>
                          <div className="flex items-center justify-between border-t border-[var(--border)] pt-2 text-[11.5px] text-[var(--muted-foreground)]">
                            <span className="font-mono-tech">
                              {shortCallId(item.callId)}
                            </span>
                            <Button
                              size="sm"
                              variant="ghost"
                              data-monitor-detail-trigger={item.callId}
                              aria-label={`查看调用 ${shortCallId(item.callId)} 详情`}
                              onClick={(event) =>
                                handleOpenDetail(item.callId, event.currentTarget)
                              }
                              className="h-7 gap-1 px-2 text-[12px]"
                            >
                              <Eye size={13} aria-hidden="true" />
                              <span>详情</span>
                            </Button>
                          </div>
                        </div>
                      )
                    })}
                  </div>
                ) : (
                  <div className="console-scroll max-h-[380px] overflow-auto rounded-lg border border-[var(--border)]">
                    <table className="w-full border-collapse text-left text-[12.5px] num-tabular">
                      <thead className="sticky top-0 z-10 bg-[var(--elevated)] text-[11.5px] font-medium text-[var(--muted-foreground)]">
                        <tr className="border-b border-[var(--border)]">
                          <th className="px-3 py-2 font-medium">时间</th>
                          <th className="px-3 py-2 font-medium">状态</th>
                          <th className="px-3 py-2 font-medium">渠道</th>
                          <th className="px-3 py-2 font-medium">模型</th>
                          <th className="px-3 py-2 text-right font-medium">
                            端到端耗时
                          </th>
                          <th className="px-3 py-2 font-medium">阶段摘要</th>
                          <th className="px-3 py-2 text-right font-medium">
                            Call ID
                          </th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-[var(--border)]">
                        {snapshot.recent.map((item) => {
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
                                handleOpenDetail(item.callId, btn)
                              }}
                              className="cursor-pointer transition-colors hover:bg-[var(--hover)]"
                            >
                              <td className="whitespace-nowrap px-3 py-2 text-[var(--muted-foreground)]">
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
                              <td className="whitespace-nowrap px-3 py-2">
                                <Badge variant={statusMeta.variant}>
                                  {statusMeta.label}
                                </Badge>
                              </td>
                              <td className="whitespace-nowrap px-3 py-2">
                                {formatChannelName(item.channelId)}
                              </td>
                              <td className="max-w-[220px] truncate px-3 py-2 font-mono-tech text-[12px]">
                                <span title={item.model || '未知'}>
                                  {item.model || '未知'}
                                </span>
                              </td>
                              <td
                                className={cn(
                                  'whitespace-nowrap px-3 py-2 text-right font-mono-tech text-[12px]',
                                  isSlowRow
                                    ? 'font-semibold text-[var(--status-limited)]'
                                    : 'text-[var(--foreground)]',
                                )}
                              >
                                {formatDurationMs(item.durationMs)}
                              </td>
                              <td className="whitespace-nowrap px-3 py-2">
                                <Badge variant="neutral">{stageLabel}</Badge>
                              </td>
                              <td className="whitespace-nowrap px-3 py-2 text-right">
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
                                    )
                                  }}
                                  className="h-7 gap-1 px-2 font-mono-tech text-[12px]"
                                >
                                  <span>{shortCallId(item.callId)}</span>
                                  <Eye size={12} aria-hidden="true" />
                                </Button>
                              </td>
                            </tr>
                          )
                        })}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>
            </Card>
          </section>

          {/* 面板 3 & 4：慢请求（仅 ≥15s）与阶段事件流（最新在前） */}
          <div className="grid grid-cols-1 gap-[12px] xl:grid-cols-12">
            {/* 面板 3：慢请求 */}
            <section
              aria-labelledby="monitor-slow-heading"
              className="min-w-0 xl:col-span-5"
            >
              <Card className="flex h-full flex-col overflow-hidden">
                <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)] px-4 py-2.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <Timer
                      size={14}
                      className="shrink-0 text-[var(--status-limited)]"
                      aria-hidden="true"
                    />
                    <h2
                      id="monitor-slow-heading"
                      className="text-[13.5px] font-semibold text-[var(--foreground)]"
                    >
                      慢请求 (≥{slowThresholdSec}s)
                    </h2>
                    <Badge
                      variant={trueSlowCalls.length > 0 ? 'limited' : 'neutral'}
                    >
                      {snapshot.capabilities.durationTracking
                        ? `${trueSlowCalls.length} 条`
                        : '未采集'}
                    </Badge>
                  </div>
                  <span className="text-[11.5px] text-[var(--muted-foreground)]">
                    仅含耗时超阈值，不混入快失败
                  </span>
                </div>

                <div className="console-scroll max-h-[340px] flex-1 overflow-y-auto p-3">
                  {!snapshot.capabilities.durationTracking ? (
                    <CapabilityUnavailableNotice detail="未启用请求耗时采集" />
                  ) : trueSlowCalls.length === 0 ? (
                    <div className="rounded-lg border border-dashed border-[var(--border)] bg-[var(--canvas)]/60 px-4 py-6 text-center text-[12.5px] text-[var(--muted-foreground)]">
                      当前窗口内暂无耗时 ≥{slowThresholdSec}s 的慢请求。
                    </div>
                  ) : (
                    <ul className="space-y-2">
                      {trueSlowCalls.map((item) => {
                        const statusMeta = getHttpStatusBadgeMeta(item.status)
                        const isVerySlow =
                          typeof item.durationMs === 'number' &&
                          item.durationMs >= VERY_SLOW_THRESHOLD_MS
                        return (
                          <li
                            key={item.callId}
                            className="rounded-lg border border-[var(--border)] bg-[var(--canvas)] p-3 text-[12px] transition-colors hover:border-[var(--border-strong)]"
                          >
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <Badge
                                  variant={isVerySlow ? 'abnormal' : 'limited'}
                                  className="font-mono-tech"
                                >
                                  {formatDurationMs(item.durationMs)}
                                </Badge>
                                <Badge variant={statusMeta.variant}>
                                  {statusMeta.label}
                                </Badge>
                                <span className="text-[11.5px] text-[var(--muted-foreground)]">
                                  {formatChannelName(item.channelId)}
                                </span>
                              </div>
                              <Button
                                size="sm"
                                variant="ghost"
                                data-monitor-detail-trigger={item.callId}
                                aria-label={`查看慢请求 ${shortCallId(item.callId)} 详情`}
                                onClick={(event) =>
                                  handleOpenDetail(
                                    item.callId,
                                    event.currentTarget,
                                  )
                                }
                                className="h-6 gap-1 px-1.5 font-mono-tech text-[11.5px]"
                              >
                                <span>{shortCallId(item.callId)}</span>
                                <Eye size={12} aria-hidden="true" />
                              </Button>
                            </div>

                            <div className="mt-1.5 flex flex-wrap items-center justify-between gap-2 text-[12px]">
                              <span className="truncate font-mono-tech text-[var(--foreground)]">
                                {item.model || '未知'}
                              </span>
                              <span className="text-[11px] text-[var(--muted-foreground)] num-tabular">
                                {formatMonitorTime(
                                  item.completedAt || item.startedAt || item.time,
                                )}
                              </span>
                            </div>

                            {item.error && item.error.trim().length > 0 && (
                              <p className="mt-1.5 break-words rounded-md bg-[var(--status-abnormal-bg)] px-2 py-1 font-mono-tech text-[11.5px] text-[var(--status-abnormal)]">
                                {item.error}
                              </p>
                            )}
                          </li>
                        )
                      })}
                    </ul>
                  )}
                </div>
              </Card>
            </section>

            {/* 面板 4：阶段事件流 */}
            <section
              aria-labelledby="monitor-events-heading"
              className="min-w-0 xl:col-span-7"
            >
              <Card className="flex h-full flex-col overflow-hidden">
                <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)] px-4 py-2.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <Workflow
                      size={14}
                      className="shrink-0 text-[var(--chart-6)]"
                      aria-hidden="true"
                    />
                    <h2
                      id="monitor-events-heading"
                      className="text-[13.5px] font-semibold text-[var(--foreground)]"
                    >
                      阶段事件流
                    </h2>
                    <Badge variant="neutral">
                      {snapshot.capabilities.stageEvents
                        ? `${snapshot.events.length} / ${snapshot.window.eventsCapacity}`
                        : '未采集'}
                    </Badge>
                  </div>
                  <span className="text-[11.5px] text-[var(--muted-foreground)]">
                    最新在前 · 点击关联 Call ID 查看详情
                  </span>
                </div>

                <div className="console-scroll max-h-[340px] flex-1 overflow-y-auto p-3">
                  {!snapshot.capabilities.stageEvents ? (
                    <CapabilityUnavailableNotice detail="未启用阶段事件采集" />
                  ) : snapshot.events.length === 0 ? (
                    <div className="rounded-lg border border-dashed border-[var(--border)] bg-[var(--canvas)]/60 px-4 py-6 text-center text-[12.5px] text-[var(--muted-foreground)]">
                      当前窗口内暂无阶段事件记录。
                    </div>
                  ) : (
                    <ol className="space-y-1.5">
                      {snapshot.events.map((ev, index) => {
                        const stageMeta = getStageStatusBadgeMeta(ev.status)
                        return (
                          <li
                            key={`${ev.callId}-${ev.stage}-${ev.at}-${index}`}
                            className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5 rounded-lg border border-[var(--border)] bg-[var(--canvas)] px-3 py-2 text-[12px] num-tabular"
                          >
                            <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                              <span
                                className="font-mono-tech text-[11.5px] text-[var(--muted-foreground)]"
                                title={ev.at}
                              >
                                {formatMonitorTime(ev.at)}
                              </span>
                              <Badge variant="neutral">
                                {formatStageLabel(ev.stage)}
                              </Badge>
                              <Badge variant={stageMeta.variant}>
                                {stageMeta.label}
                              </Badge>
                              <span className="font-mono-tech text-[11.5px] text-[var(--foreground)]">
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
                                onClick={(event) =>
                                  handleOpenDetail(
                                    ev.callId,
                                    event.currentTarget,
                                  )
                                }
                                className="h-6 gap-1 px-1.5 font-mono-tech text-[11.5px] text-[var(--primary-text)]"
                              >
                                <span>{shortCallId(ev.callId)}</span>
                                <Eye size={11} aria-hidden="true" />
                              </Button>
                            </div>
                          </li>
                        )
                      })}
                    </ol>
                  )}
                </div>
              </Card>
            </section>
          </div>
        </>
      )}

      {/* 单次调用详情抽屉（仅在点击时按需请求） */}
      <MonitorDetailDrawer
        callId={selectedCallId}
        isMobile={isMobile}
        slowThresholdMs={slowThresholdMs}
        triggerElementRef={triggerElementRef}
        fallbackAnchorRef={fallbackAnchorRef}
        onClose={handleCloseDetail}
      />
    </div>
  )
}

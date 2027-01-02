import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from 'react'
import { createPortal } from 'react-dom'
import { AlertTriangle, Info } from 'lucide-react'
import { isAbortError } from '@/api/http'
import { sanitizeSafeErrorText } from '@/api/schemas'
import { EmptyState } from '@/components/console/EmptyState'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import {
  ConsoleServiceError,
  type ModelCatalogSnapshot,
  type MonitorDashboardRangeSeconds,
  type MonitorRealtimeSnapshot,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import {
  canTriggerConsoleHandoff,
  publishConsoleHandoff,
  saveConsoleReturnSnapshot,
  useConsoleReturnRestore,
} from '@/lib/consoleHandoff'
import {
  readMonitorRefreshIntervalPreference,
  writeMonitorRefreshIntervalPreference,
} from '@/lib/preferences'
import { MonitorDetailDrawer } from './MonitorDetailDrawer'
import { MonitorHeaderControls } from './MonitorHeaderControls'
import { MonitorLineLoadCard } from './MonitorLineLoadCard'
import { MonitorMetrics } from './MonitorMetrics'
import { MonitorRequestsWorkspace } from './MonitorRequestsWorkspace'
import { MonitorTrendChart } from './MonitorTrendChart'
import {
  DEFAULT_SLOW_THRESHOLD_MS,
  formatMonitorTime,
  type MonitorLineFilterValue,
  type MonitorQuickStatusFilterValue,
  type MonitorWorkspaceMode,
} from './monitorFormat'

export interface MonitorPageProps {
  /** 由 routes/monitor.tsx 传入的 ConsoleShell headerRight 挂载宿主 */
  headerSlotElement?: HTMLElement | null
  /** 为 true 时仅向 headerSlotElement 传送页头控制簇，不在正文重复渲染 */
  useHeaderPortal?: boolean
  /** J03：已结束请求前往调用日志查看完整记录 */
  onNavigateToCalls?: (callId: string) => void | Promise<unknown>
}

type FetchTrigger =
  | 'initial'
  | 'auto'
  | 'manual'
  | 'range'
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

function createBooleanStore(): FetchingStore {
  let value = false
  const listeners = new Set<() => void>()
  return {
    subscribe(listener) {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    getSnapshot() {
      return value
    },
    set(next) {
      if (value === next) return
      value = next
      for (const listener of listeners) {
        listener()
      }
    },
  }
}

const BASE_INTERVAL_PRESETS = [5, 10, 30] as const

function hasOpenDropdownOverlay(): boolean {
  if (typeof document === 'undefined') return false
  return Boolean(
    document.querySelector(
      '[role="listbox"], [data-slot="select-content"][data-state="open"], [data-slot="popover-content"][data-state="open"]',
    ),
  )
}

function MonitorInitialSkeleton() {
  return (
    <div
      data-testid="monitor-skeleton"
      aria-busy="true"
      className="space-y-3"
    >
      <Card className="console-skeleton h-[92px]" />
      <div className="grid grid-cols-1 gap-3 min-[960px]:grid-cols-12">
        <Card className="console-skeleton h-[296px] min-[960px]:col-span-8" />
        <Card className="console-skeleton h-[296px] min-[960px]:col-span-4" />
      </div>
      <Card className="console-skeleton h-[340px]" />
    </div>
  )
}

/**
 * 实时监控中心（四层架构）：
 * - 页头控制簇（经 headerRight 槽与标题同行，采集状态/时间、暂停/恢复、刷新间隔、手动刷新）
 * - 第一层：五项真实实时 KPI 条（入口 RPM / 当前并发 / 成功率 / P95 耗时 / 异常请求）
 * - 第二层：8:4 运行趋势纯 SVG 单曲线 + 四条规范线路负载（含独立 /api/model-catalog 就绪度）
 * - 第三层：实时请求 / 异常请求 / 阶段事件工作区（抽屉打开时冻结列表顺序与滚动位置）
 * - 第四层：单请求五阶段追踪抽屉（累计差耗时、404/5xx/错 ID 隔离、Esc 回焦与 Alt+↑/↓ 翻阅）
 */
export function MonitorPage({
  headerSlotElement,
  useHeaderPortal = false,
  onNavigateToCalls,
}: MonitorPageProps = {}) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isMobile = useIsMobileViewport()

  const hasMonitorApi = typeof dataSource.getMonitorRealtime === 'function'
  const hasCatalogApi = typeof dataSource.getModelCatalog === 'function'

  const [intervalSecs, setIntervalSecs] = useState<number>(() =>
    readMonitorRefreshIntervalPreference(),
  )
  const [autoRefresh, setAutoRefresh] = useState<boolean>(true)
  const [isPageVisible, setIsPageVisible] = useState<boolean>(() =>
    typeof document === 'undefined'
      ? true
      : document.visibilityState !== 'hidden',
  )
  const [rangeSeconds, setRangeSeconds] =
    useState<MonitorDashboardRangeSeconds>(300)

  // 局部工作区筛选状态（绝不改变上方全局 KPI 与趋势，也不写入 URL/localStorage）
  const [workspaceState, setWorkspaceState] = useState<{
    epoch: number
    mode: MonitorWorkspaceMode
    lineFilter: MonitorLineFilterValue
    statusFilter: MonitorQuickStatusFilterValue
    searchKeyword: string
  }>({
    epoch: session.sessionEpoch,
    mode: 'realtime',
    lineFilter: 'all',
    statusFilter: 'all',
    searchKeyword: '',
  })

  const workspaceMode: MonitorWorkspaceMode =
    workspaceState.epoch === session.sessionEpoch
      ? workspaceState.mode
      : 'realtime'
  const lineFilter: MonitorLineFilterValue =
    workspaceState.epoch === session.sessionEpoch
      ? workspaceState.lineFilter
      : 'all'
  const statusFilter: MonitorQuickStatusFilterValue =
    workspaceState.epoch === session.sessionEpoch
      ? workspaceState.statusFilter
      : 'all'
  const searchKeyword: string =
    workspaceState.epoch === session.sessionEpoch
      ? workspaceState.searchKeyword
      : ''

  const updateWorkspace = useCallback(
    (
      patch: Partial<{
        mode: MonitorWorkspaceMode
        lineFilter: MonitorLineFilterValue
        statusFilter: MonitorQuickStatusFilterValue
        searchKeyword: string
      }>,
    ) => {
      setWorkspaceState((prev) => {
        const base =
          prev.epoch === session.sessionEpoch
            ? prev
            : {
                epoch: session.sessionEpoch,
                mode: 'realtime' as MonitorWorkspaceMode,
                lineFilter: 'all' as MonitorLineFilterValue,
                statusFilter: 'all' as MonitorQuickStatusFilterValue,
                searchKeyword: '',
              }
        return { ...base, ...patch }
      })
    },
    [session.sessionEpoch],
  )

  // 按 sessionEpoch 隔离实时快照、同代并发差值与错误态
  const [snapshotState, setSnapshotState] = useState<{
    epoch: number
    data: MonitorRealtimeSnapshot | null
    activeDelta: number | null
  }>({ epoch: session.sessionEpoch, data: null, activeDelta: null })

  const [errorState, setErrorState] = useState<{
    epoch: number
    message: string | null
  }>({ epoch: session.sessionEpoch, message: null })

  // 独立模型目录就绪度状态（仅挂载与手动刷新时读取，失败独立降级）
  const [catalogState, setCatalogState] = useState<{
    epoch: number
    data: ModelCatalogSnapshot | null
    updatedAt: string | null
    error: string | null
  }>({
    epoch: session.sessionEpoch,
    data: null,
    updatedAt: null,
    error: null,
  })

  // 抽屉选中状态：绑定打开时的 sessionEpoch 与服务端 dashboardEpoch，打开时冻结列表快照；
  // 一旦服务端发生 Reset/换代，立即关闭旧代抽屉并解冻列表，绝不拿新代次重查旧 callId
  const [selectionState, setSelectionState] = useState<{
    epoch: number
    dashboardEpoch: string | null
    callId: string | null
    orderedIds: readonly string[]
    frozenSnapshot: MonitorRealtimeSnapshot | null
  }>({
    epoch: session.sessionEpoch,
    dashboardEpoch: null,
    callId: null,
    orderedIds: [],
    frozenSnapshot: null,
  })

  const snapshot =
    session.authenticated && snapshotState.epoch === session.sessionEpoch
      ? snapshotState.data
      : null
  const activeDelta =
    session.authenticated && snapshotState.epoch === session.sessionEpoch
      ? snapshotState.activeDelta
      : null
  const loadError =
    session.authenticated && errorState.epoch === session.sessionEpoch
      ? errorState.message
      : null

  const catalog =
    session.authenticated && catalogState.epoch === session.sessionEpoch
      ? catalogState.data
      : null
  const catalogUpdatedAt =
    session.authenticated && catalogState.epoch === session.sessionEpoch
      ? catalogState.updatedAt
      : null
  const catalogError =
    session.authenticated && catalogState.epoch === session.sessionEpoch
      ? catalogState.error
      : null

  const currentDashboardEpoch = snapshot?.dashboard?.epoch ?? null
  const isSelectionEpochValid =
    session.authenticated &&
    selectionState.epoch === session.sessionEpoch &&
    selectionState.dashboardEpoch === currentDashboardEpoch

  const selectedCallId = isSelectionEpochValid ? selectionState.callId : null
  const drawerOrderedIds = isSelectionEpochValid
    ? selectionState.orderedIds
    : []
  const frozenWorkspaceSnapshot =
    selectedCallId !== null && selectionState.frozenSnapshot
      ? selectionState.frozenSnapshot
      : null

  const [fetchingStore] = useState<FetchingStore>(createBooleanStore)
  const isFetching = useSyncExternalStore(
    fetchingStore.subscribe,
    fetchingStore.getSnapshot,
  )
  const [rangeSwitchingStore] = useState<FetchingStore>(createBooleanStore)
  const isRangeSwitching = useSyncExternalStore(
    rangeSwitchingStore.subscribe,
    rangeSwitchingStore.getSnapshot,
  )

  const mountedRef = useRef<boolean>(true)
  const dataSourceRef = useRef(dataSource)
  const sessionEpochRef = useRef<number>(session.sessionEpoch)
  const authenticatedRef = useRef<boolean>(session.authenticated)
  const autoRefreshRef = useRef<boolean>(autoRefresh)
  const rangeSecondsRef = useRef<MonitorDashboardRangeSeconds>(rangeSeconds)
  const snapshotRef = useRef<MonitorRealtimeSnapshot | null>(snapshot)
  const prevEpochRef = useRef<number>(session.sessionEpoch)
  const prevActiveRef = useRef<{
    sessionEpoch: number
    dashboardEpoch: string
    active: number
  } | null>(null)
  const chartInteractingRef = useRef<boolean>(false)

  const seqRef = useRef<number>(0)
  const inFlightRef = useRef<InFlightRequest | null>(null)
  const timerRef = useRef<number | null>(null)

  const catalogSeqRef = useRef<number>(0)
  const catalogControllerRef = useRef<AbortController | null>(null)

  const triggerElementRef = useRef<HTMLElement | null>(null)
  const fallbackAnchorRef = useRef<HTMLDivElement | null>(null)

  useLayoutEffect(() => {
    dataSourceRef.current = dataSource
    sessionEpochRef.current = session.sessionEpoch
    authenticatedRef.current = session.authenticated
    autoRefreshRef.current = autoRefresh
    rangeSecondsRef.current = rangeSeconds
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
    rangeSwitchingStore.set(false)
  }, [fetchingStore, rangeSwitchingStore])

  const abortCatalogInFlight = useCallback(() => {
    catalogSeqRef.current += 1
    if (catalogControllerRef.current) {
      catalogControllerRef.current.abort()
      catalogControllerRef.current = null
    }
  }, [])

  const fetchModelCatalog = useCallback((): Promise<void> => {
    const getCatalog = dataSourceRef.current.getModelCatalog
    if (
      !mountedRef.current ||
      !authenticatedRef.current ||
      typeof getCatalog !== 'function'
    ) {
      return Promise.resolve()
    }

    abortCatalogInFlight()
    const seq = catalogSeqRef.current + 1
    catalogSeqRef.current = seq
    const requestEpoch = sessionEpochRef.current
    const controller = new AbortController()
    catalogControllerRef.current = controller

    return getCatalog(controller.signal)
      .then((nextCatalog) => {
        if (
          !mountedRef.current ||
          seq !== catalogSeqRef.current ||
          controller.signal.aborted ||
          !authenticatedRef.current ||
          requestEpoch !== sessionEpochRef.current
        ) {
          return
        }
        setCatalogState({
          epoch: requestEpoch,
          data: nextCatalog,
          updatedAt: new Date().toISOString(),
          error: null,
        })
      })
      .catch((err: unknown) => {
        if (
          !mountedRef.current ||
          seq !== catalogSeqRef.current ||
          controller.signal.aborted ||
          isAbortError(err) ||
          !authenticatedRef.current ||
          requestEpoch !== sessionEpochRef.current
        ) {
          return
        }
        const safeMsg =
          err instanceof Error
            ? (sanitizeSafeErrorText(err.message) ?? '模型目录同步失败')
            : '模型目录同步失败'
        setCatalogState((prev) => ({
          epoch: requestEpoch,
          data: prev.epoch === requestEpoch ? prev.data : null,
          updatedAt: prev.epoch === requestEpoch ? prev.updatedAt : null,
          error: safeMsg,
        }))
      })
      .finally(() => {
        if (catalogControllerRef.current === controller) {
          catalogControllerRef.current = null
        }
      })
  }, [abortCatalogInFlight])

  const runFetch = useCallback(
    (
      trigger: FetchTrigger,
      rangeOverride?: MonitorDashboardRangeSeconds,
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
        if (
          !autoRefreshRef.current ||
          isHidden ||
          inFlightRef.current !== null ||
          hasOpenDropdownOverlay() ||
          chartInteractingRef.current
        ) {
          return Promise.resolve()
        }
      } else if (trigger === 'resume' || trigger === 'visibility') {
        if (isHidden) return Promise.resolve()
        if (inFlightRef.current !== null) {
          return inFlightRef.current.promise
        }
      } else if (trigger === 'manual') {
        if (inFlightRef.current !== null) {
          return inFlightRef.current.promise
        }
      } else {
        abortInFlight()
        if (isHidden) return Promise.resolve()
      }

      const seq = seqRef.current + 1
      seqRef.current = seq
      const requestEpoch = sessionEpochRef.current
      const controller = new AbortController()
      const effectiveRange = rangeOverride ?? rangeSecondsRef.current

      fetchingStore.set(true)
      if (trigger === 'range') {
        rangeSwitchingStore.set(true)
      }

      const promise = (async () => {
        try {
          const next = await fetchRealtime(
            { view: 'dashboard', rangeSeconds: effectiveRange },
            controller.signal,
          )
          if (
            !mountedRef.current ||
            seq !== seqRef.current ||
            controller.signal.aborted ||
            !authenticatedRef.current ||
            requestEpoch !== sessionEpochRef.current
          ) {
            return
          }

          // 仅同会话且同服务端 dashboard.epoch 时计算并发差值；首次、换代或旧服务端一律 null
          const prevDashboardEpoch = snapshotRef.current?.dashboard?.epoch ?? null
          const nextDashboardEpoch = next.dashboard?.epoch ?? null
          const dashboardEpochChanged =
            snapshotRef.current !== null &&
            prevDashboardEpoch !== nextDashboardEpoch

          let nextDelta: number | null = null
          if (next.dashboard) {
            const prev = prevActiveRef.current
            if (
              prev &&
              prev.sessionEpoch === requestEpoch &&
              prev.dashboardEpoch === next.dashboard.epoch
            ) {
              nextDelta = next.dashboard.totals.active - prev.active
            }
            prevActiveRef.current = {
              sessionEpoch: requestEpoch,
              dashboardEpoch: next.dashboard.epoch,
              active: next.dashboard.totals.active,
            }
          } else {
            prevActiveRef.current = null
          }

          snapshotRef.current = next
          if (dashboardEpochChanged) {
            setSelectionState((prev) =>
              prev.callId === null && prev.frozenSnapshot === null
                ? prev
                : {
                    epoch: requestEpoch,
                    dashboardEpoch: null,
                    callId: null,
                    orderedIds: [],
                    frozenSnapshot: null,
                  },
            )
          }
          setSnapshotState({
            epoch: requestEpoch,
            data: next,
            activeDelta: nextDelta,
          })
          setErrorState({
            epoch: requestEpoch,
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
            rangeSwitchingStore.set(false)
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
    [abortInFlight, clearPollTimer, fetchingStore, rangeSwitchingStore],
  )

  // 组件挂载/卸载清理
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      clearPollTimer()
      abortInFlight()
      abortCatalogInFlight()
    }
  }, [abortCatalogInFlight, abortInFlight, clearPollTimer])

  // 会话登录、换代与首次加载（同步独立读取 /api/model-catalog）
  useEffect(() => {
    if (!session.authenticated || !hasMonitorApi) {
      clearPollTimer()
      abortInFlight()
      abortCatalogInFlight()
      snapshotRef.current = null
      prevActiveRef.current = null
      prevEpochRef.current = session.sessionEpoch
      return
    }

    if (prevEpochRef.current !== session.sessionEpoch) {
      prevEpochRef.current = session.sessionEpoch
      snapshotRef.current = null
      prevActiveRef.current = null
    }

    void runFetch('initial', rangeSecondsRef.current)
    void fetchModelCatalog()

    return () => {
      abortInFlight()
      abortCatalogInFlight()
    }
  }, [
    session.authenticated,
    session.sessionEpoch,
    hasMonitorApi,
    abortCatalogInFlight,
    abortInFlight,
    clearPollTimer,
    fetchModelCatalog,
    runFetch,
  ])

  // 页面可见性守卫：隐藏立即停轮询并中止在途，重新可见且未暂停时平稳恢复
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

  // 单一自动轮询定时器：参数变更先清旧再重建，绝不叠加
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

  const handleIntervalChange = useCallback((nextValue: string) => {
    const parsed = Number(nextValue)
    if (!Number.isFinite(parsed) || parsed <= 0) return
    const rounded = Math.round(parsed)
    setIntervalSecs(rounded)
    writeMonitorRefreshIntervalPreference(rounded)
  }, [])

  const handleSetAutoRefresh = useCallback(
    (nextChecked: boolean) => {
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
    },
    [abortInFlight, clearPollTimer, runFetch],
  )

  // 手动刷新同时重拉实时监控快照与 /api/model-catalog（仅手动触发旋转动画）
  const handleManualRefresh = useCallback(() => {
    return Promise.allSettled([runFetch('manual'), fetchModelCatalog()]).then(
      () => undefined,
    )
  }, [fetchModelCatalog, runFetch])

  const handleRangeChange = useCallback(
    (nextRange: MonitorDashboardRangeSeconds) => {
      rangeSecondsRef.current = nextRange
      setRangeSeconds(nextRange)
      void runFetch('range', nextRange)
    },
    [runFetch],
  )

  const handleChartInteractionChange = useCallback((interacting: boolean) => {
    chartInteractingRef.current = interacting
  }, [])

  const handleToggleLineFilter = useCallback(
    (nextLine: MonitorLineFilterValue) => {
      updateWorkspace({ lineFilter: nextLine })
    },
    [updateWorkspace],
  )

  const handleResetFilters = useCallback(() => {
    updateWorkspace({
      lineFilter: 'all',
      statusFilter: 'all',
      searchKeyword: '',
    })
  }, [updateWorkspace])

  const handleOpenDetail = useCallback(
    (
      callId: string,
      triggerEl: HTMLElement | null,
      orderedIds: readonly string[],
    ) => {
      if (!callId) return
      triggerElementRef.current = triggerEl
      setSelectionState({
        epoch: sessionEpochRef.current,
        dashboardEpoch: snapshotRef.current?.dashboard?.epoch ?? null,
        callId,
        orderedIds,
        frozenSnapshot: snapshotRef.current,
      })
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
      dashboardEpoch: null,
      callId: null,
      orderedIds: [],
      frozenSnapshot: null,
    })
  }, [])

  const canTriggerJ03 =
    Boolean(onNavigateToCalls) && canTriggerConsoleHandoff('J03')

  const handleViewFullCallRecord = useCallback(
    (callId: string) => {
      if (!onNavigateToCalls || !canTriggerConsoleHandoff('J03')) return
      const canvas = document.querySelector<HTMLElement>(
        '[data-slot="app-canvas"]',
      )
      saveConsoleReturnSnapshot(
        '/monitor',
        {
          filters: {
            mode: workspaceMode,
            line: lineFilter,
            status: statusFilter,
          },
          scrollTop: canvas?.scrollTop ?? 0,
          scrollContainerSelector: '[data-slot="app-canvas"]',
          focusTargetId: `monitor-full-call:${callId}`,
        },
        { sessionEpoch: sessionEpochRef.current },
      )
      const published = publishConsoleHandoff(
        { flowId: 'J03', callId, allowBoundedRecheck: true },
        { sessionEpoch: sessionEpochRef.current },
      )
      if (!published) return
      handleCloseDetail()
      void onNavigateToCalls(callId)
    },
    [
      onNavigateToCalls,
      workspaceMode,
      lineFilter,
      statusFilter,
      handleCloseDetail,
    ],
  )

  useConsoleReturnRestore('/monitor', {
    sessionEpoch: session.sessionEpoch,
    ready: session.authenticated,
    domReady: Boolean(snapshot),
    onRestoreSnapshot: (returnSnap) => {
      const nextPatch: Partial<{
        mode: MonitorWorkspaceMode
        lineFilter: MonitorLineFilterValue
        statusFilter: MonitorQuickStatusFilterValue
      }> = {}
      const m = returnSnap.filters.mode
      if (m === 'realtime' || m === 'exceptions' || m === 'events') {
        nextPatch.mode = m
      }
      const l = returnSnap.filters.line
      if (typeof l === 'string' && l) {
        nextPatch.lineFilter = l as MonitorLineFilterValue
      }
      const s = returnSnap.filters.status
      if (typeof s === 'string' && s) {
        nextPatch.statusFilter = s as MonitorQuickStatusFilterValue
      }
      if (Object.keys(nextPatch).length > 0) {
        updateWorkspace(nextPatch)
      }
    },
  })

  const showInitialSkeleton = useDelayedLoading(
    session.authenticated && hasMonitorApi && !snapshot && !loadError && isFetching,
    150,
  )
  const showRangeLoading = useDelayedLoading(isRangeSwitching, 150)

  const slowThresholdMs =
    snapshot && snapshot.capabilities.slowThresholdMs > 0
      ? snapshot.capabilities.slowThresholdMs
      : DEFAULT_SLOW_THRESHOLD_MS

  const headerControls = (
    <MonitorHeaderControls
      snapshot={snapshot}
      loadError={loadError}
      autoRefresh={autoRefresh}
      isPageVisible={isPageVisible}
      isFetching={isFetching}
      intervalSecs={intervalSecs}
      intervalOptions={intervalOptions}
      disabled={!session.authenticated || !hasMonitorApi}
      onToggleAutoRefresh={handleSetAutoRefresh}
      onIntervalChange={handleIntervalChange}
      onManualRefresh={handleManualRefresh}
    />
  )

  const workspaceSnapshot = frozenWorkspaceSnapshot ?? snapshot

  return (
    <div
      ref={fallbackAnchorRef}
      tabIndex={-1}
      className="flex min-w-0 flex-col gap-3 outline-none"
    >
      {/* 页头控制簇：在 ConsoleShell 路由中经 Portal 渲染至 headerRight，独立单测中内联渲染 */}
      {useHeaderPortal
        ? headerSlotElement
          ? createPortal(headerControls, headerSlotElement)
          : null
        : (
          <div className="flex flex-wrap items-center justify-end gap-2">
            {headerControls}
          </div>
        )}

      {!hasMonitorApi && (
        <Card
          role="status"
          className="flex min-h-[240px] flex-col items-center justify-center overflow-hidden p-6"
        >
          <EmptyState
            variant="table"
            tone="neutral"
            framed={false}
            title="未接入实时监控接口"
            description="当前运行环境未提供实时监控数据源。"
          />
        </Card>
      )}

      {/* 旧服务端降级提示（!snapshot.dashboard） */}
      {snapshot && !snapshot.dashboard && (
        <Card
          role="status"
          data-testid="monitor-legacy-banner"
          className="flex flex-wrap items-center gap-2.5 border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/35 px-3.5 py-2 text-[12.5px] text-[var(--foreground)]"
        >
          <Info
            className="size-4 shrink-0 text-[var(--status-limited)]"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>
            旧服务仅提供近期明细窗口，暂无法统计完整 60 秒吞吐与趋势。
          </span>
        </Card>
      )}

      {/* 采集失败但保留同代旧快照 */}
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
              实时监控采集失败，当前展示上次成功快照（已过期 · 最近更新{' '}
              <span className="num-tabular">
                {formatMonitorTime(
                  snapshot.dashboard?.asOf || snapshot.updatedAt,
                )}
              </span>
              ）
            </div>
            <p className="mt-0.5 text-[12px] text-[var(--muted-foreground)]">
              {loadError}
            </p>
          </div>
          <Button
            type="button"
            size="sm"
            variant="secondary"
            disabled={isFetching}
            onClick={() => void handleManualRefresh()}
          >
            重试
          </Button>
        </Card>
      )}

      {/* 首载失败：明确失败态，绝不渲染假 0 */}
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
            type="button"
            size="sm"
            variant="secondary"
            disabled={isFetching}
            onClick={() => void handleManualRefresh()}
          >
            重新加载
          </Button>
        </Card>
      )}

      {/* 首载读取中（150ms 后骨架屏） */}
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

      {/* 主体四层视图 */}
      {snapshot && (
        <>
          {/* 第一层：五项真实实时 KPI 条 */}
          <MonitorMetrics snapshot={snapshot} activeDelta={activeDelta} />

          {/* 第二层：8:4 运行趋势 + 四线路负载 */}
          <section
            aria-label="运行趋势与线路负载"
            className="grid grid-cols-1 items-stretch gap-3 min-[960px]:grid-cols-12"
          >
            <div className="min-w-0 min-[960px]:col-span-8">
              <MonitorTrendChart
                dashboard={snapshot.dashboard ?? null}
                requestedRangeSeconds={rangeSeconds}
                isRangeLoading={showRangeLoading}
                isRangeSwitching={isRangeSwitching}
                isMobile={isMobile}
                onRangeChange={handleRangeChange}
                onInteractionChange={handleChartInteractionChange}
              />
            </div>

            <div className="min-w-0 min-[960px]:col-span-4">
              <MonitorLineLoadCard
                dashboard={snapshot.dashboard ?? null}
                catalog={catalog}
                catalogUpdatedAt={catalogUpdatedAt}
                catalogError={catalogError}
                catalogAvailable={hasCatalogApi}
                selectedLineFilter={lineFilter}
                onToggleLineFilter={handleToggleLineFilter}
              />
            </div>
          </section>

          {/* 第三层：实时请求与追踪工作区（抽屉打开时冻结列表顺序与滚动位置） */}
          {workspaceSnapshot && (
            <MonitorRequestsWorkspace
              snapshot={workspaceSnapshot}
              isMobile={isMobile}
              isListFrozen={Boolean(frozenWorkspaceSnapshot)}
              mode={workspaceMode}
              onModeChange={(nextMode) => updateWorkspace({ mode: nextMode })}
              lineFilter={lineFilter}
              onLineFilterChange={(nextLine) =>
                updateWorkspace({ lineFilter: nextLine })
              }
              statusFilter={statusFilter}
              onStatusFilterChange={(nextStatus) =>
                updateWorkspace({ statusFilter: nextStatus })
              }
              searchKeyword={searchKeyword}
              onSearchKeywordChange={(nextSearch) =>
                updateWorkspace({ searchKeyword: nextSearch })
              }
              onResetFilters={handleResetFilters}
              onOpenDetail={handleOpenDetail}
              onViewFullCallRecord={
                canTriggerJ03 ? handleViewFullCallRecord : undefined
              }
            />
          )}
        </>
      )}

      {/* 第四层：单请求五阶段追踪抽屉 */}
      <MonitorDetailDrawer
        callId={selectedCallId}
        dashboardEpoch={snapshot?.dashboard?.epoch ?? null}
        isMobile={isMobile}
        slowThresholdMs={slowThresholdMs}
        orderedIds={drawerOrderedIds}
        onSelectCall={handleSelectDetailCall}
        triggerElementRef={triggerElementRef}
        fallbackAnchorRef={fallbackAnchorRef}
        onClose={handleCloseDetail}
        onViewFullCallRecord={
          canTriggerJ03 ? handleViewFullCallRecord : undefined
        }
      />
    </div>
  )
}

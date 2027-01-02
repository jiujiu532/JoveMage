import { useCallback, useEffect, useRef, useSyncExternalStore } from 'react'
import { isAbortError } from '@/api/http'
import { maskEmbeddedCredentials } from '@/api/schemas'
import type {
  AdminOperationHeader,
  AdminOperationStatus,
  ConsoleDataSource,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
export {
  formatAccountJobReasonLabel,
  formatAdminActionLabel,
  formatAdminModuleLabel,
  formatAdminOperationItemStatusLabel,
  formatAdminOperationStatusLabel,
} from '@/lib/adminOperationLabels'

/**
 * 账号并行批次共享缓存与单一可见性感知轮询器（C02 · A08 / A09）。
 *
 * 核心不变量：
 * 1. 按 (dataSource, sessionEpoch) 隔离进程内内存缓存，按 operationId 索引并严格按 revision 单调合并，
 *    旧乱序回包绝不覆写新进度，亦不重复计数；
 * 2. 全局共享唯一可见性感知轮询定时器：存在活跃作业且标签页可见时 1500ms、后台隐藏时降速至 6000ms、
 *    无活跃作业立即停表、瞬时异常采用有界指数退避（上限 12000ms）；
 * 3. 页面挂载自动拉取 GET /api/admin-operations?module=accounts&page=1&page_size=20，刷新页面后自动重连在途批次；
 * 4. 任意受跟踪批次从活跃态进入终态时标记未读并触发单次合并静默刷新回调；
 * 5. 组件卸载、关闭抽屉、强制导航旁路（401/登出/改密）或 pagehide 仅清空前端本地缓存或暂停轮询，
 *    绝不调用 cancelAdminOperation 中断服务端正在执行的作业。
 */

export const VISIBLE_POLL_INTERVAL_MS = 1_500
export const HIDDEN_POLL_INTERVAL_MS = 6_000
export const MAX_POLL_BACKOFF_MS = 12_000
export const MAX_INITIAL_LOAD_RETRIES = 3
const INITIAL_LOAD_PAGE_SIZE = 20
const MAX_CACHED_OPERATIONS = 40
const MAX_MISSING_ACTIVE_DETAIL_FETCHES = 10

const ACTIVE_STATUSES = new Set<AdminOperationStatus>([
  'queued',
  'running',
  'cancel_requested',
])

export function isAdminOperationActive(status: AdminOperationStatus): boolean {
  return ACTIVE_STATUSES.has(status)
}

export function isAdminOperationTerminal(
  status: AdminOperationStatus,
): boolean {
  return !ACTIVE_STATUSES.has(status)
}

/**
 * 按 revision 单调合并管理操作头：
 * - 更小 revision 一律忽略（防止网络乱序回包回退进度或导致计数倒退）；
 * - 相同 revision 下禁止从终态回退到活跃态，优先保留较新的 updatedAtMs；
 * - 更大 revision 直接采纳最新快照。
 */
export function mergeAdminOperationHeader(
  existing: AdminOperationHeader | undefined,
  incoming: AdminOperationHeader,
): AdminOperationHeader {
  if (!existing) return incoming
  if (incoming.revision < existing.revision) {
    return existing
  }
  if (incoming.revision === existing.revision) {
    const existingTerminal = isAdminOperationTerminal(existing.status)
    const incomingTerminal = isAdminOperationTerminal(incoming.status)
    if (existingTerminal && !incomingTerminal) {
      return existing
    }
    if (!existingTerminal && incomingTerminal) {
      return incoming
    }
    if (incoming.updatedAtMs < existing.updatedAtMs) {
      return existing
    }
    if (
      incoming.updatedAtMs === existing.updatedAtMs &&
      incoming.status === existing.status &&
      incoming.cancelRequested === existing.cancelRequested
    ) {
      return existing
    }
  }
  return incoming
}

export function sortAdminOperations(
  items: readonly AdminOperationHeader[],
): AdminOperationHeader[] {
  return [...items].sort((a, b) => {
    const aActive = isAdminOperationActive(a.status) ? 0 : 1
    const bActive = isAdminOperationActive(b.status) ? 0 : 1
    if (aActive !== bActive) return aActive - bActive
    if (a.createdAtMs !== b.createdAtMs) return b.createdAtMs - a.createdAtMs
    return b.seqId - a.seqId
  })
}

export interface AdminAccountJobsSnapshot {
  readonly operations: readonly AdminOperationHeader[]
  readonly activeOperations: readonly AdminOperationHeader[]
  readonly recentOperations: readonly AdminOperationHeader[]
  readonly activeCount: number
  readonly unreadIds: ReadonlySet<string>
  readonly unreadCount: number
  readonly isLoadingInitial: boolean
  readonly initialLoaded: boolean
  readonly lastPollError: string | null
}

const EMPTY_SNAPSHOT: AdminAccountJobsSnapshot = {
  operations: [],
  activeOperations: [],
  recentOperations: [],
  activeCount: 0,
  unreadIds: new Set<string>(),
  unreadCount: 0,
  isLoadingInitial: false,
  initialLoaded: false,
  lastPollError: null,
}

interface DataSourceJobsStore {
  readonly dataSource: ConsoleDataSource
  boundEpoch: number | null
  authenticated: boolean
  autoLoadEnabled: boolean
  getLiveSession:
    | (() => { authenticated: boolean; sessionEpoch: number })
    | null
  operationsById: Map<string, AdminOperationHeader>
  seenActiveIds: Set<string>
  unreadIds: Set<string>
  isLoadingInitial: boolean
  initialLoaded: boolean
  initialRetryCount: number
  lastPollError: string | null
  consecutiveErrors: number
  subscribers: Set<() => void>
  terminalCallbacks: Set<() => void>
  mountedSubscribers: number
  timerHandle: ReturnType<typeof setTimeout> | null
  inFlightController: AbortController | null
  inFlightPromise: Promise<void> | null
  cleanupMountedListeners: (() => void) | null
  snapshot: AdminAccountJobsSnapshot
}

const storeByDataSource = new WeakMap<ConsoleDataSource, DataSourceJobsStore>()
const trackedStores = new Set<DataSourceJobsStore>()
let globalWipeListenersInstalled = false

function ensureGlobalWipeListeners(): void {
  if (globalWipeListenersInstalled) return
  globalWipeListenersInstalled = true

  const wipeAllTrackedStores = () => {
    for (const store of Array.from(trackedStores)) {
      // 任意路由下触发强制旁路（401/登出/改密）或 pagehide 时均立即清零内存缓存，绝不向后端发送取消请求
      clearStoreCache(store, null, false)
      if (store.mountedSubscribers <= 0) {
        trackedStores.delete(store)
      }
    }
  }

  onForcedNavigationBypass(wipeAllTrackedStores)
  if (typeof window !== 'undefined') {
    window.addEventListener('pagehide', wipeAllTrackedStores)
  }
}

function buildSnapshot(store: DataSourceJobsStore): AdminAccountJobsSnapshot {
  if (!store.authenticated) {
    return EMPTY_SNAPSHOT
  }
  const sorted = sortAdminOperations(Array.from(store.operationsById.values()))
  const activeOperations = sorted.filter((op) =>
    isAdminOperationActive(op.status),
  )
  const recentOperations = sorted.filter((op) =>
    isAdminOperationTerminal(op.status),
  )
  const unreadCopy = new Set<string>()
  for (const id of store.unreadIds) {
    if (store.operationsById.has(id)) {
      unreadCopy.add(id)
    }
  }
  return {
    operations: sorted,
    activeOperations,
    recentOperations,
    activeCount: activeOperations.length,
    unreadIds: unreadCopy,
    unreadCount: unreadCopy.size,
    isLoadingInitial: store.isLoadingInitial,
    initialLoaded: store.initialLoaded,
    lastPollError: store.lastPollError,
  }
}

function emitStore(store: DataSourceJobsStore): void {
  store.snapshot = buildSnapshot(store)
  for (const listener of Array.from(store.subscribers)) {
    listener()
  }
}

function stopPollTimer(store: DataSourceJobsStore): void {
  if (store.timerHandle !== null) {
    clearTimeout(store.timerHandle)
    store.timerHandle = null
  }
}

function abortInFlightPoll(store: DataSourceJobsStore): void {
  if (store.inFlightController) {
    store.inFlightController.abort()
    store.inFlightController = null
  }
  store.inFlightPromise = null
}

function resetStoreInitialRetry(store: DataSourceJobsStore): void {
  store.initialRetryCount = 0
}

function clearStoreCache(
  store: DataSourceJobsStore,
  nextEpoch: number | null,
  nextAuthenticated: boolean,
): void {
  stopPollTimer(store)
  abortInFlightPoll(store)
  store.boundEpoch = nextEpoch
  store.authenticated = nextAuthenticated
  store.operationsById.clear()
  store.seenActiveIds.clear()
  store.unreadIds.clear()
  store.isLoadingInitial = false
  store.initialLoaded = false
  store.initialRetryCount = 0
  store.lastPollError = null
  store.consecutiveErrors = 0
  emitStore(store)
}

function pruneBoundedCache(store: DataSourceJobsStore): void {
  if (store.operationsById.size <= MAX_CACHED_OPERATIONS) return
  const sorted = sortAdminOperations(Array.from(store.operationsById.values()))
  const kept = new Set<string>()
  for (const op of sorted) {
    if (isAdminOperationActive(op.status) || kept.size < MAX_CACHED_OPERATIONS) {
      kept.add(op.operationId)
    }
  }
  for (const id of Array.from(store.operationsById.keys())) {
    if (!kept.has(id)) {
      store.operationsById.delete(id)
      store.unreadIds.delete(id)
      store.seenActiveIds.delete(id)
    }
  }
}

function isDocumentHidden(): boolean {
  return (
    typeof document !== 'undefined' && document.visibilityState === 'hidden'
  )
}

function computePollDelayMs(store: DataSourceJobsStore): number {
  const baseMs = isDocumentHidden()
    ? HIDDEN_POLL_INTERVAL_MS
    : VISIBLE_POLL_INTERVAL_MS
  if (store.consecutiveErrors <= 0) return baseMs
  const multiplier = Math.pow(2, Math.min(store.consecutiveErrors, 3))
  return Math.min(MAX_POLL_BACKOFF_MS, baseMs * multiplier)
}

function hasActiveOperations(store: DataSourceJobsStore): boolean {
  for (const op of store.operationsById.values()) {
    if (isAdminOperationActive(op.status)) return true
  }
  return false
}

function fireCoalescedTerminalCallbacks(store: DataSourceJobsStore): void {
  for (const cb of Array.from(store.terminalCallbacks)) {
    try {
      cb()
    } catch {
      // 单点回调异常不得影响其他订阅方或轮询状态机
    }
  }
}

function mergeBatchIntoStore(
  store: DataSourceJobsStore,
  incomingList: readonly AdminOperationHeader[],
  options?: { markInitialLoaded?: boolean; trackAsNew?: boolean },
): boolean {
  let changed = false
  let transitionedToTerminal = false

  for (const incoming of incomingList) {
    const existing = store.operationsById.get(incoming.operationId)
    const merged = mergeAdminOperationHeader(existing, incoming)
    const wasActive =
      (existing !== undefined && isAdminOperationActive(existing.status)) ||
      store.seenActiveIds.has(incoming.operationId)
    const isNowActive = isAdminOperationActive(merged.status)

    if (isNowActive) {
      store.seenActiveIds.add(merged.operationId)
    } else if (wasActive) {
      store.seenActiveIds.delete(merged.operationId)
      store.unreadIds.add(merged.operationId)
      transitionedToTerminal = true
      changed = true
    } else if (options?.trackAsNew) {
      // 提交返回即终态（例如极快完成的同步或幂等重放终态）亦触发单次列表校准刷新
      transitionedToTerminal = true
    }

    if (existing !== merged) {
      store.operationsById.set(merged.operationId, merged)
      changed = true
    }
  }

  if (options?.markInitialLoaded && !store.initialLoaded) {
    store.initialLoaded = true
    changed = true
  }

  if (store.lastPollError !== null) {
    store.lastPollError = null
    changed = true
  }
  store.consecutiveErrors = 0
  store.initialRetryCount = 0

  pruneBoundedCache(store)
  if (store.operationsById.size > 0) {
    ensureGlobalWipeListeners()
    trackedStores.add(store)
  }
  if (changed) {
    emitStore(store)
  }

  if (transitionedToTerminal) {
    fireCoalescedTerminalCallbacks(store)
  }

  return changed
}

function scheduleNextPoll(store: DataSourceJobsStore): void {
  stopPollTimer(store)
  const shouldRetryInitial =
    !store.initialLoaded &&
    store.autoLoadEnabled &&
    store.lastPollError !== null &&
    store.initialRetryCount < MAX_INITIAL_LOAD_RETRIES

  if (
    !store.authenticated ||
    store.mountedSubscribers <= 0 ||
    (!hasActiveOperations(store) && !shouldRetryInitial)
  ) {
    return
  }
  const hasReadApi =
    typeof store.dataSource.listAdminOperations === 'function' ||
    typeof store.dataSource.getAdminOperationDetail === 'function'
  if (!hasReadApi) return

  const delayMs = computePollDelayMs(store)
  store.timerHandle = setTimeout(() => {
    store.timerHandle = null
    const isInitialRetry = !store.initialLoaded && !hasActiveOperations(store)
    if (isInitialRetry) {
      store.initialRetryCount += 1
    }
    void runStorePoll(store, { isInitial: !store.initialLoaded })
  }, delayMs)
}

async function runStorePoll(
  store: DataSourceJobsStore,
  options: { isInitial: boolean },
): Promise<void> {
  if (!store.authenticated || store.boundEpoch === null) {
    return
  }
  const hasListApi = typeof store.dataSource.listAdminOperations === 'function'
  const hasDetailApi =
    typeof store.dataSource.getAdminOperationDetail === 'function'
  if (!hasListApi && !hasDetailApi) {
    return
  }

  // 若已有在途轮询，复用当前 Promise，防止定时器与手动/可见性触发叠加并发
  if (store.inFlightPromise) {
    return store.inFlightPromise
  }

  const startEpoch = store.boundEpoch
  const controller = new AbortController()
  store.inFlightController = controller

  if (options.isInitial && !store.initialLoaded) {
    store.isLoadingInitial = true
    emitStore(store)
  }

  const exec = (async () => {
    try {
      const collected: AdminOperationHeader[] = []
      const returnedIds = new Set<string>()

      if (hasListApi && store.dataSource.listAdminOperations) {
        const listRes = await store.dataSource.listAdminOperations(
          {
            module: 'accounts',
            page: 1,
            pageSize: INITIAL_LOAD_PAGE_SIZE,
          },
          controller.signal,
        )
        if (
          controller.signal.aborted ||
          !store.authenticated ||
          store.boundEpoch !== startEpoch
        ) {
          return
        }
        for (const op of listRes.items) {
          collected.push(op)
          returnedIds.add(op.operationId)
        }
      }

      // 若存在未落入前 20 条首页的已跟踪活跃作业，补充按 ID 探测其最新头（有界上限）
      if (hasDetailApi && store.dataSource.getAdminOperationDetail) {
        const missingActiveIds: string[] = []
        for (const op of store.operationsById.values()) {
          if (
            isAdminOperationActive(op.status) &&
            !returnedIds.has(op.operationId)
          ) {
            missingActiveIds.push(op.operationId)
            if (missingActiveIds.length >= MAX_MISSING_ACTIVE_DETAIL_FETCHES) {
              break
            }
          }
        }
        if (missingActiveIds.length > 0) {
          const details = await Promise.allSettled(
            missingActiveIds.map((id) =>
              store.dataSource.getAdminOperationDetail!(id, controller.signal),
            ),
          )
          if (
            controller.signal.aborted ||
            !store.authenticated ||
            store.boundEpoch !== startEpoch
          ) {
            return
          }
          for (const settled of details) {
            if (settled.status === 'fulfilled') {
              collected.push(settled.value.operation)
            }
          }
        }
      }

      const wasLoadingInitial = store.isLoadingInitial
      if (wasLoadingInitial) {
        store.isLoadingInitial = false
      }
      const changed = mergeBatchIntoStore(store, collected, {
        markInitialLoaded: options.isInitial,
      })
      // 仅当有真实变更或从首载态退出时才通知订阅者，零变更轮询绝不空刷整页重渲染
      if (!changed && wasLoadingInitial) {
        emitStore(store)
      }
    } catch (err) {
      if (
        isAbortError(err) ||
        controller.signal.aborted ||
        !store.authenticated ||
        store.boundEpoch !== startEpoch
      ) {
        return
      }
      store.isLoadingInitial = false
      store.consecutiveErrors += 1
      const rawMsg =
        err instanceof Error && err.message.trim()
          ? maskEmbeddedCredentials(err.message.trim())
          : '轮询作业进度失败，将自动重试。'
      store.lastPollError = rawMsg
      emitStore(store)
    } finally {
      if (store.inFlightController === controller) {
        store.inFlightController = null
        store.inFlightPromise = null
      }
      if (store.authenticated && store.boundEpoch === startEpoch) {
        scheduleNextPoll(store)
      }
    }
  })()

  store.inFlightPromise = exec
  return exec
}

function ensureMountedListeners(store: DataSourceJobsStore): void {
  ensureGlobalWipeListeners()
  trackedStores.add(store)

  if (store.cleanupMountedListeners) return

  const handleVisibilityChange = () => {
    if (!store.authenticated || store.mountedSubscribers <= 0) return
    if (!hasActiveOperations(store)) {
      stopPollTimer(store)
      return
    }
    if (!isDocumentHidden()) {
      // 切回前台时立即发起一次补采并恢复 1500ms 节奏
      stopPollTimer(store)
      void runStorePoll(store, { isInitial: false })
    } else {
      // 切入后台立即重新排程为 6000ms 低频轮询
      scheduleNextPoll(store)
    }
  }

  const handlePageShow = (event: PageTransitionEvent) => {
    if (!event.persisted || store.mountedSubscribers <= 0) return
    const live = store.getLiveSession?.()
    if (!live || !live.authenticated) {
      clearStoreCache(store, null, false)
      return
    }
    // BFCache 恢复且仍已认证：按最新 sessionEpoch 重新绑定并重拉活跃批次列表
    clearStoreCache(store, live.sessionEpoch, true)
    if (
      store.autoLoadEnabled &&
      typeof store.dataSource.listAdminOperations === 'function'
    ) {
      void runStorePoll(store, { isInitial: true })
    }
  }

  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', handleVisibilityChange)
  }
  if (typeof window !== 'undefined') {
    window.addEventListener('pageshow', handlePageShow)
  }

  store.cleanupMountedListeners = () => {
    if (typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', handleVisibilityChange)
    }
    if (typeof window !== 'undefined') {
      window.removeEventListener('pageshow', handlePageShow)
    }
    store.cleanupMountedListeners = null
  }
}

function getOrCreateStore(
  dataSource: ConsoleDataSource,
): DataSourceJobsStore {
  let store = storeByDataSource.get(dataSource)
  if (!store) {
    store = {
      dataSource,
      boundEpoch: null,
      authenticated: false,
      autoLoadEnabled: false,
      getLiveSession: null,
      operationsById: new Map(),
      seenActiveIds: new Set(),
      unreadIds: new Set(),
      isLoadingInitial: false,
      initialLoaded: false,
      initialRetryCount: 0,
      lastPollError: null,
      consecutiveErrors: 0,
      subscribers: new Set(),
      terminalCallbacks: new Set(),
      mountedSubscribers: 0,
      timerHandle: null,
      inFlightController: null,
      inFlightPromise: null,
      cleanupMountedListeners: null,
      snapshot: EMPTY_SNAPSHOT,
    }
    storeByDataSource.set(dataSource, store)
  }
  return store
}

function mountStoreSubscriber(
  store: DataSourceJobsStore,
  authenticated: boolean,
  sessionEpoch: number,
  autoLoad: boolean,
  getLiveSession: () => { authenticated: boolean; sessionEpoch: number },
): void {
  store.mountedSubscribers += 1
  store.getLiveSession = getLiveSession
  if (autoLoad) {
    store.autoLoadEnabled = true
  }
  ensureMountedListeners(store)

  if (!authenticated) {
    clearStoreCache(store, null, false)
  } else if (store.boundEpoch !== sessionEpoch || !store.authenticated) {
    clearStoreCache(store, sessionEpoch, true)
  }

  if (
    authenticated &&
    autoLoad &&
    typeof store.dataSource.listAdminOperations === 'function'
  ) {
    if (!store.initialLoaded || hasActiveOperations(store)) {
      if (!store.initialLoaded) {
        store.initialRetryCount = 0
      }
      void runStorePoll(store, { isInitial: !store.initialLoaded })
    }
  } else if (authenticated && hasActiveOperations(store)) {
    scheduleNextPoll(store)
  }
}

function unmountStoreSubscriber(store: DataSourceJobsStore): void {
  store.mountedSubscribers = Math.max(0, store.mountedSubscribers - 1)
  if (store.mountedSubscribers === 0) {
    // 离开页面时仅暂停前端轮询定时器与未决读请求，保留同会话缓存且绝不取消后端任务；
    // 若仍有缓存记录，保持在 trackedStores 中以便任意其他路由触发强制旁路/pagehide 时仍能彻底清零
    stopPollTimer(store)
    abortInFlightPoll(store)
    store.cleanupMountedListeners?.()
    if (store.operationsById.size === 0 && store.lastPollError === null) {
      trackedStores.delete(store)
    }
  }
}

export interface UseAdminAccountJobsOptions {
  /** 任意已跟踪作业从活跃态进入终态时触发（单次轮询内多作业同时完成合并触发一次） */
  onAnyJobFinished?: () => void | Promise<void>
  /** 是否在挂载后自动拉取活跃与近期账号批次（默认 true） */
  autoLoad?: boolean
}

export interface UseAdminAccountJobsResult extends AdminAccountJobsSnapshot {
  /** 登记新提交的作业头（按 revision 单调合并并立即唤醒可见性感知轮询器） */
  trackOperation: (header: AdminOperationHeader) => void
  /** 合并来自详情或取消响应的最新作业头（绝不回退 revision） */
  updateOperation: (header: AdminOperationHeader) => void
  /** 清除单个操作的未读红点 */
  markRead: (operationId: string) => void
  /** 清除全部未读红点 */
  markAllRead: () => void
  /** 立即手动拉取一次最新批次列表 */
  refreshNow: () => Promise<void>
}

export function useAdminAccountJobs(
  options?: UseAdminAccountJobsOptions,
): UseAdminAccountJobsResult {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const autoLoad = options?.autoLoad !== false

  const store = getOrCreateStore(dataSource)
  const onAnyJobFinishedRef = useRef(options?.onAnyJobFinished)
  useEffect(() => {
    onAnyJobFinishedRef.current = options?.onAnyJobFinished
  }, [options?.onAnyJobFinished])

  const subscribe = useCallback(
    (listener: () => void) => {
      store.subscribers.add(listener)
      return () => {
        store.subscribers.delete(listener)
      }
    },
    [store],
  )

  const getSnapshot = useCallback(() => {
    if (!session.authenticated || store.boundEpoch !== session.sessionEpoch) {
      return EMPTY_SNAPSHOT
    }
    return store.snapshot
  }, [store, session.authenticated, session.sessionEpoch])

  const snapshot = useSyncExternalStore(subscribe, getSnapshot, getSnapshot)

  // 注册终态合并刷新回调
  useEffect(() => {
    const callback = () => {
      void onAnyJobFinishedRef.current?.()
    }
    store.terminalCallbacks.add(callback)
    return () => {
      store.terminalCallbacks.delete(callback)
    }
  }, [store])

  // 同步 sessionEpoch 隔离、挂载自动重连与卸载安全暂停（卸载绝不调用 cancel）
  useEffect(() => {
    mountStoreSubscriber(
      store,
      session.authenticated,
      session.sessionEpoch,
      autoLoad,
      () => auth.getSession(),
    )
    return () => {
      unmountStoreSubscriber(store)
    }
  }, [store, auth, session.authenticated, session.sessionEpoch, autoLoad])

  const trackOperation = useCallback(
    (header: AdminOperationHeader) => {
      if (!session.authenticated) return
      if (store.boundEpoch !== session.sessionEpoch || !store.authenticated) {
        clearStoreCache(store, session.sessionEpoch, true)
      }
      mergeBatchIntoStore(store, [header], { trackAsNew: true })
      if (isAdminOperationActive(header.status)) {
        scheduleNextPoll(store)
      }
    },
    [store, session.authenticated, session.sessionEpoch],
  )

  const updateOperation = useCallback(
    (header: AdminOperationHeader) => {
      if (!session.authenticated || store.boundEpoch !== session.sessionEpoch) {
        return
      }
      mergeBatchIntoStore(store, [header])
      if (hasActiveOperations(store)) {
        scheduleNextPoll(store)
      } else {
        stopPollTimer(store)
      }
    },
    [store, session.authenticated, session.sessionEpoch],
  )

  const markRead = useCallback(
    (operationId: string) => {
      if (!store.unreadIds.has(operationId)) return
      store.unreadIds.delete(operationId)
      emitStore(store)
    },
    [store],
  )

  const markAllRead = useCallback(() => {
    if (store.unreadIds.size === 0) return
    store.unreadIds.clear()
    emitStore(store)
  }, [store])

  const refreshNow = useCallback(async () => {
    if (!session.authenticated) return
    if (store.boundEpoch !== session.sessionEpoch || !store.authenticated) {
      clearStoreCache(store, session.sessionEpoch, true)
    }
    resetStoreInitialRetry(store)
    await runStorePoll(store, { isInitial: !store.initialLoaded })
  }, [store, session.authenticated, session.sessionEpoch])

  return {
    ...snapshot,
    trackOperation,
    updateOperation,
    markRead,
    markAllRead,
    refreshNow,
  }
}

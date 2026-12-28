import { onScopeDispose, shallowRef, watch, type ShallowRef } from 'vue'
import type { LocationQuery, RouteLocationNormalizedLoaded, Router } from 'vue-router'
import { getNumberPreference, setNumberPreference, type preferenceKeys } from '@/lib/preferences'
import type { ListQueryPolicyName } from '@/router/pages'
import {
  createDefaultListState,
  isRawQueryIdentical,
  isSafePageForSize,
  LIST_PAGE_SIZE_OPTIONS,
  listStateKey,
  parseListQuery,
  serializeListQuery,
  type ListQueryStateMap,
  type RawQueryRecord,
} from '@/router/query'

export type ListPreferenceKey = (typeof preferenceKeys)[keyof typeof preferenceKeys]

export type ListRouteChangeSource = 'init' | 'push' | 'replace' | 'pop'

export interface ListRouteChangeMeta {
  readonly source: ListRouteChangeSource
  readonly previous: unknown
  /** 因翻页/改筛/回放导致的查询条件变更（供页面决定是否清空跨集合选择或非白名单页内搜索） */
  readonly filtersChanged: boolean
  readonly pageChanged: boolean
  readonly pageSizeChanged: boolean
}

export interface ReconcileTotalResult {
  readonly corrected: boolean
  readonly targetPage: number
  readonly needsRefetch: boolean
  readonly exhaustedRetry: boolean
}

export interface LatestRequestHandle {
  readonly seq: number
  readonly signal: AbortSignal
  readonly isCurrent: () => boolean
}

export interface LatestRequestGuard {
  begin: () => LatestRequestHandle
  cancel: () => void
  isCurrent: (seq: number) => boolean
  currentSeq: () => number
}

/**
 * 识别被 AbortController / Axios 主动取消的请求错误，避免切换筛选时弹出假报错。
 */
export function isRequestCanceledError(error: unknown): boolean {
  if (!error || typeof error !== 'object') return false
  const err = error as { name?: unknown; code?: unknown; __CANCEL__?: unknown }
  return (
    err.__CANCEL__ === true
    || err.name === 'AbortError'
    || err.name === 'CanceledError'
    || err.code === 'ERR_CANCELED'
  )
}

/**
 * 最新请求生效守卫：支持中止旧请求与单调序号校验，保证旧响应绝不覆盖新结果、错误或加载态。
 */
export function createLatestRequestGuard(): LatestRequestGuard {
  let seq = 0
  let controller: AbortController | null = null

  function cancel() {
    seq += 1
    if (controller) {
      try {
        controller.abort()
      } catch {
        // 忽略重复 abort
      }
      controller = null
    }
  }

  function begin(): LatestRequestHandle {
    cancel()
    const mySeq = seq
    const nextController = typeof AbortController !== 'undefined' ? new AbortController() : null
    controller = nextController
    return {
      seq: mySeq,
      signal: nextController ? nextController.signal : ({ aborted: false } as AbortSignal),
      isCurrent: () => mySeq === seq,
    }
  }

  return {
    begin,
    cancel,
    isCurrent: (candidate: number) => candidate === seq,
    currentSeq: () => seq,
  }
}

export interface UseListRouteStateOptions<P extends ListQueryPolicyName> {
  policy: P
  route: RouteLocationNormalizedLoaded
  router: Router
  preferenceKey?: ListPreferenceKey
  /** 确认路由快照变化时触发（首次初始化、push、越界 replace 外的有效变化、浏览器前进后退） */
  onChange?: (state: ListQueryStateMap[P], meta: ListRouteChangeMeta) => void | Promise<void>
}

export interface UseListRouteStateReturn<P extends ListQueryPolicyName> {
  state: ShallowRef<ListQueryStateMap[P]>
  pageSizeOptions: readonly number[]
  /** 主动修改筛选条件（原子回第 1 页并 push） */
  setFilters: (patch: Partial<Omit<ListQueryStateMap[P], 'page' | 'pageSize'>>) => Promise<boolean>
  /** 主动切页（push） */
  setPage: (nextPage: number) => Promise<boolean>
  /** 主动修改每页数量（原子回第 1 页、写入偏好并 push） */
  setPageSize: (nextSize: number) => Promise<boolean>
  /** 重置所有 URL 筛选至默认值，保持当前页大小、回到第 1 页 */
  resetFilters: () => Promise<boolean>
  /** 根据服务端返回的真实总数回正越界页码（最多触发一次补查，服务端已返回目标页则不补查） */
  reconcileTotal: (
    total: number,
    options?: { serverReturnedPage?: number },
  ) => Promise<ReconcileTotalResult>
  /** 手动立即按当前路由同步一次（一般无需手动调用，已在挂载阶段自动同步） */
  syncFromRoute: () => Promise<void>
}

function toRawQueryRecord(query: LocationQuery): RawQueryRecord {
  const out: RawQueryRecord = {}
  for (const [key, value] of Object.entries(query)) {
    out[key] = value
  }
  return out
}

function hasFilterDiff<P extends ListQueryPolicyName>(
  a: ListQueryStateMap[P] | null,
  b: ListQueryStateMap[P],
): boolean {
  if (!a) return true
  const keys = Object.keys(b) as Array<keyof ListQueryStateMap[P]>
  for (const key of keys) {
    if (key === 'page' || key === 'pageSize') continue
    if (a[key] !== b[key]) return true
  }
  return false
}

/**
 * 四大核心列表（/accounts、/keys、/logs、/gallery）共享 URL 路由状态控制器。
 *
 * 契约不变量（design.md §3 / T5）：
 * 1. 已确认路由快照为唯一驱动源，无双向深度 watch 互写或跨异步布尔锁；
 * 2. 首次解析即用 `replace` 固定实际 `page_size`（裸列表读合法偏好，带条件/页码深链按表默认）；
 * 3. 仅用户主动改页大小才回写偏好，历史回放绝不覆写偏好；
 * 4. 规范化前后状态等价不重复触发加载；越界回正用 `replace` 且最多允许一次补查。
 */
export function useListRouteState<P extends ListQueryPolicyName>(
  options: UseListRouteStateOptions<P>,
): UseListRouteStateReturn<P> {
  const { policy, route, router, preferenceKey, onChange } = options
  const pageSizeOptions: readonly number[] = LIST_PAGE_SIZE_OPTIONS[policy]

  type PendingNavToken = { key: string; source: ListRouteChangeSource }

  const state = shallowRef(createDefaultListState(policy)) as ShallowRef<ListQueryStateMap[P]>
  let lastAppliedKey = ''
  let lastAppliedState: ListQueryStateMap[P] | null = null
  let pendingNav: PendingNavToken | null = null
  let outOfBoundsRetriedForTransition = false
  let syncSeq = 0
  let destroyed = false

  function readPreferredPageSize(): number | null {
    if (!preferenceKey) return null
    const val = getNumberPreference(preferenceKey, -1, { allowed: pageSizeOptions })
    return val > 0 ? val : null
  }

  function isOnTargetRoute(): boolean {
    return String(route.name || '') === policy
  }

  async function syncFromRoute() {
    if (destroyed || !isOnTargetRoute()) return

    const raw = toRawQueryRecord(route.query)
    const parsed = parseListQuery(policy, raw, {
      preferredPageSize: readPreferredPageSize(),
    })
    const nextState = parsed.state
    const canonicalQuery = serializeListQuery(policy, nextState, { pageSizeMode: 'always' })
    const nextKey = listStateKey(policy, nextState)

    // 首次解析或含非规范参数时，以 replace 写回规范 query（始终固定 page_size）
    if (!isRawQueryIdentical(raw, canonicalQuery)) {
      const previousKey = lastAppliedKey
      const previousState = lastAppliedState
      const isInitial = lastAppliedKey === ''
      const stateChanged = nextKey !== lastAppliedKey
      // 仅在状态真正变化时推进 syncSeq，避免自身 replace 回触发的等价确认误作废当前同步
      const mySeq = stateChanged ? ++syncSeq : syncSeq
      state.value = nextState
      let source: ListRouteChangeSource = isInitial ? 'init' : 'pop'
      if (pendingNav && pendingNav.key === nextKey) {
        source = pendingNav.source
        pendingNav = null
      }

      if (stateChanged) {
        lastAppliedKey = nextKey
        lastAppliedState = nextState
        outOfBoundsRetriedForTransition = false
      }

      const navToken: PendingNavToken = { key: nextKey, source: 'replace' }
      pendingNav = navToken
      let replaceFailed = false
      try {
        const failure = await router.replace({ name: policy, query: canonicalQuery })
        if (failure) replaceFailed = true
      } catch {
        replaceFailed = true
      }

      if (replaceFailed && pendingNav === navToken) {
        pendingNav = null
      }

      // 若 replace 期间被更新的导航/同步取代，立刻放弃旧回调，严禁覆盖新状态或中止新请求
      if (mySeq !== syncSeq || destroyed || !isOnTargetRoute()) {
        return
      }
      if (replaceFailed) {
        // 若并发同键导航已将路由落地为同一规范查询，则不回滚并继续触发本次 onChange，避免首屏丢请求
        const settledCanonical = isRawQueryIdentical(toRawQueryRecord(route.query), canonicalQuery)
        if (!(settledCanonical && stateChanged && nextKey === lastAppliedKey)) {
          if (stateChanged && lastAppliedKey === nextKey) {
            lastAppliedKey = previousKey
            lastAppliedState = previousState
            if (previousState) {
              state.value = previousState
            }
          }
          return
        }
      }

      if (stateChanged && nextKey === lastAppliedKey) {
        const meta: ListRouteChangeMeta = {
          source,
          previous: previousState,
          filtersChanged: hasFilterDiff(previousState, nextState),
          pageChanged: !previousState || previousState.page !== nextState.page,
          pageSizeChanged: !previousState || previousState.pageSize !== nextState.pageSize,
        }
        await onChange?.(nextState, meta)
      }
      return
    }

    // 路由已是规范 query
    let source: ListRouteChangeSource = lastAppliedKey === '' ? 'init' : 'pop'
    if (pendingNav && pendingNav.key === nextKey) {
      source = pendingNav.source
      pendingNav = null
    } else if (pendingNav) {
      pendingNav = null
    }

    state.value = nextState
    if (nextKey === lastAppliedKey) {
      // 规范化 replace 后确认等价，绝不重复触发加载（亦不推进 syncSeq）
      return
    }

    syncSeq += 1
    const previousState = lastAppliedState
    lastAppliedKey = nextKey
    lastAppliedState = nextState
    outOfBoundsRetriedForTransition = false

    const meta: ListRouteChangeMeta = {
      source,
      previous: previousState,
      filtersChanged: hasFilterDiff(previousState, nextState),
      pageChanged: !previousState || previousState.page !== nextState.page,
      pageSizeChanged: !previousState || previousState.pageSize !== nextState.pageSize,
    }
    await onChange?.(nextState, meta)
  }

  async function navigateToState(
    nextState: ListQueryStateMap[P],
    mode: 'push' | 'replace',
  ): Promise<boolean> {
    if (destroyed || !isOnTargetRoute()) return false
    const canonicalQuery = serializeListQuery(policy, nextState, { pageSizeMode: 'always' })
    const nextKey = listStateKey(policy, nextState)
    if (nextKey === lastAppliedKey && isRawQueryIdentical(toRawQueryRecord(route.query), canonicalQuery)) {
      return false
    }
    const navToken: PendingNavToken = { key: nextKey, source: mode }
    pendingNav = navToken
    try {
      const failure = mode === 'push'
        ? await router.push({ name: policy, query: canonicalQuery })
        : await router.replace({ name: policy, query: canonicalQuery })
      // 若导航被取消（例如路由守卫拦截或被更新导航取代），仅清理当前令牌，绝不覆盖后续新导航令牌
      if (failure) {
        if (pendingNav === navToken) {
          pendingNav = null
        }
        return false
      }
      return true
    } catch {
      if (pendingNav === navToken) {
        pendingNav = null
      }
      return false
    }
  }

  async function setFilters(
    patch: Partial<Omit<ListQueryStateMap[P], 'page' | 'pageSize'>>,
  ): Promise<boolean> {
    const merged: ListQueryStateMap[P] = {
      ...state.value,
      ...patch,
      page: 1,
    }
    // 经过同一编解码校验，防止调用方传入非规范值
    const raw = serializeListQuery(policy, merged, { pageSizeMode: 'always' })
    const validated = parseListQuery(policy, raw).state
    return navigateToState(validated, 'push')
  }

  async function setPage(nextPage: number): Promise<boolean> {
    const pageNum = Math.trunc(Number(nextPage))
    const safePage = isSafePageForSize(pageNum, state.value.pageSize) ? pageNum : 1
    if (safePage === state.value.page) return false
    const nextState: ListQueryStateMap[P] = {
      ...state.value,
      page: safePage,
    }
    return navigateToState(nextState, 'push')
  }

  async function setPageSize(nextSize: number): Promise<boolean> {
    const sizeNum = Math.trunc(Number(nextSize))
    if (!pageSizeOptions.includes(sizeNum)) return false
    if (sizeNum === state.value.pageSize && state.value.page === 1) return false
    const nextState: ListQueryStateMap[P] = {
      ...state.value,
      page: 1,
      pageSize: sizeNum,
    }
    const ok = await navigateToState(nextState, 'push')
    if (ok && preferenceKey) {
      setNumberPreference(preferenceKey, sizeNum)
    }
    return ok
  }

  async function resetFilters(): Promise<boolean> {
    const nextState = createDefaultListState(policy, state.value.pageSize)
    return navigateToState(nextState, 'push')
  }

  async function reconcileTotal(
    total: number,
    reconcileOptions?: { serverReturnedPage?: number },
  ): Promise<ReconcileTotalResult> {
    const safeTotal = Math.max(0, Number.isFinite(total) ? Math.trunc(total) : 0)
    const maxPage = Math.max(1, Math.ceil(safeTotal / Math.max(1, state.value.pageSize)))
    if (state.value.page <= maxPage) {
      // 成功落在有效页内后重置越界重试配额，保证后续删除空页或刷新可再次获得一次回正机会
      outOfBoundsRetriedForTransition = false
      return {
        corrected: false,
        targetPage: state.value.page,
        needsRefetch: false,
        exhaustedRetry: false,
      }
    }

    const mySeq = syncSeq
    const nextState: ListQueryStateMap[P] = {
      ...state.value,
      page: maxPage,
    }
    const canonicalQuery = serializeListQuery(policy, nextState, { pageSizeMode: 'always' })
    const nextKey = listStateKey(policy, nextState)

    // 先更新本地状态与去重键，再用 replace 同步地址，避免路由 watcher 误触发额外加载
    const previousKey = lastAppliedKey
    const previousState = lastAppliedState
    if (destroyed || !isOnTargetRoute()) {
      return {
        corrected: false,
        targetPage: maxPage,
        needsRefetch: false,
        exhaustedRetry: false,
      }
    }
    state.value = nextState
    lastAppliedKey = nextKey
    lastAppliedState = nextState
    const navToken: PendingNavToken = { key: nextKey, source: 'replace' }
    pendingNav = navToken
    let replaceFailed = false
    try {
      const failure = await router.replace({ name: policy, query: canonicalQuery })
      if (failure) replaceFailed = true
    } catch {
      replaceFailed = true
    }
    if (replaceFailed) {
      if (pendingNav === navToken) {
        pendingNav = null
      }
      if (mySeq === syncSeq) {
        lastAppliedKey = previousKey
        lastAppliedState = previousState
        if (previousState) {
          state.value = previousState
        }
      }
      return {
        corrected: false,
        targetPage: previousState?.page ?? maxPage,
        needsRefetch: false,
        exhaustedRetry: false,
      }
    }
    if (mySeq !== syncSeq || destroyed || !isOnTargetRoute()) {
      return {
        corrected: false,
        targetPage: maxPage,
        needsRefetch: false,
        exhaustedRetry: false,
      }
    }

    // 服务端已直接回落返回目标页数据时（如 /api/images），无需补查
    if (reconcileOptions?.serverReturnedPage === maxPage) {
      return {
        corrected: true,
        targetPage: maxPage,
        needsRefetch: false,
        exhaustedRetry: false,
      }
    }

    // 同一次状态迁移最多补查一次，防止高频删除引发无限重试循环
    if (outOfBoundsRetriedForTransition) {
      return {
        corrected: true,
        targetPage: maxPage,
        needsRefetch: false,
        exhaustedRetry: true,
      }
    }

    outOfBoundsRetriedForTransition = true
    return {
      corrected: true,
      targetPage: maxPage,
      needsRefetch: true,
      exhaustedRetry: false,
    }
  }

  watch(
    () => route.fullPath,
    () => {
      if (isOnTargetRoute()) {
        void syncFromRoute()
      }
    },
    { immediate: true },
  )

  onScopeDispose(() => {
    destroyed = true
  })

  return {
    state,
    pageSizeOptions,
    setFilters,
    setPage,
    setPageSize,
    resetFilters,
    reconcileTotal,
    syncFromRoute,
  }
}

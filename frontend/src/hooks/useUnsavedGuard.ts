import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from 'react'
import { useBlocker, useRouter } from '@tanstack/react-router'
import type { ConfirmActionDialogProps } from '@/components/console/ConfirmActionDialog'

/**
 * 通用离页与草稿守卫（供 F3 应用密钥/代理管理及 F5 设置中心复用，不耦合具体业务域）。
 *
 * 核心不变量：
 * 1. 基于 TanStack Router `useBlocker({ shouldBlockFn, enableBeforeUnload: false, withResolver: true })`
 *    拦截站内跳转与浏览器历史回退/前进；取消保留草稿且停留原地址，确认后仅在目标路由真正
 *    完成提交（`onResolved`）且位置确实变化时触发 `onDiscard`，重定向链路复用同一次确认不二次弹窗；
 * 2. 站内关闭抽屉 / 切换编辑对象经 `requestGuardedAction` 复用同一确认态，避免重复弹窗；
 * 3. `beforeunload` 监听仅在 `active && !bypass` 期间挂载，非脏态/旁路/卸载立即解绑以保持 BFCache 友好；
 * 4. `bypass=true`（及 `runWithForcedNavigationBypass`）拥有最高优先级，用于 401 失效、主动登出或改密强制退出，
 *    立即撤销待确认态并放行导航，绝不阻断强制退出；
 * 5. `pagehide` 与 `pageshow(event.persisted === true)` 分别触发敏感内存清理与 BFCache 恢复重核回调。
 */

export interface UnsavedGuardDialogCopy {
  /** 确认弹窗标题 */
  title?: string
  /** 确认弹窗正文说明 */
  description?: string
  /** 可选风险提醒（如一次性明文关闭后不可再查） */
  warningNote?: string
  /** 确认按钮文案 */
  confirmLabel?: string
  /** 取消按钮文案 */
  cancelLabel?: string
  /** 确认按钮语义样式 */
  confirmVariant?: ConfirmActionDialogProps['confirmVariant']
}

export interface UseUnsavedGuardOptions {
  /**
   * 是否存在需要保护的未保存状态：
   * 未保存表单草稿、未确认的一次性明文或正在写入时传 `true`。
   */
  active: boolean
  /**
   * 强制放行开关：401 会话失效、主动退出完成或改密强制退出时传 `true`，
   * 立即解除所有路由、站内动作与 `beforeunload` 拦截。
   */
  bypass?: boolean
  /**
   * 可选同步旁路判断（如直接读取外部认证 store 的最新会话态），
   * 在 React 尚未提交重渲染的同一事件循环内亦可即时放行强制退出。
   */
  shouldBypass?: () => boolean
  /**
   * 是否拦截同路径下查询参数（search）变化（如 `/keys?page=2` 回退至 `?page=1`）。
   * 默认 `true`。
   */
  guardSearchChange?: boolean
  /**
   * 可选放行判断（例如同一配置域内切换子页 `/settings/basic` ↔ `/settings/channels/chatgpt`）：
   * 返回 `true` 时直接放行本次导航且绝不丢弃未保存草稿。
   */
  allowNavigation?: (args: {
    currentPathname: string
    nextPathname: string
  }) => boolean
  /**
   * 路由离开经用户确认且目标路由真正切换完成（`onResolved`）后触发，用于销毁旧草稿。
   * 取消离开或导航仍停留在原位置时绝不触发。
   */
  onDiscard?: () => void
  /**
   * 当 `bypass` 切为 `true` 或触发 `runWithForcedNavigationBypass` 时的强制清理回调（可选）。
   */
  onForcedBypass?: () => void
  /**
   * 浏览器 `pagehide` 事件触发时的清理回调（供调用方清零敏感内存与表单明文）。
   */
  onPageHide?: () => void
  /**
   * 浏览器从 BFCache 恢复（`pageshow` 且 `event.persisted === true`）时触发的回调
   * （供调用方重核管理员会话、清理陈旧视图，绝不复现旧明文）。
   */
  onBFCacheRestore?: () => void
  /** 默认确认弹窗文案配置 */
  dialog?: UnsavedGuardDialogCopy
}

export type UnsavedGuardBlockSource = 'route' | 'action' | null

export interface UseUnsavedGuardResult {
  /** 当前守卫是否处于拦截生效态（`active && !bypass`） */
  readonly isActive: boolean
  /** 当前是否存在挂起的确认态（路由阻断或站内受保护动作） */
  readonly isBlocked: boolean
  /** 当前阻断来源：`'route'` | `'action'` | `null` */
  readonly blockSource: UnsavedGuardBlockSource
  /** 是否存在挂起的站内动作（`blockSource === 'action'`） */
  readonly hasPendingAction: boolean
  /** 确认放行当前阻断的路由导航，或执行挂起的站内动作 */
  readonly confirmProceed: () => void
  /**
   * 在「保存并离开」成功落盘且未产生新草稿后放行当前阻断的路由导航：
   * 放行原导航且不触发 `onDiscard`，重定向链路同样复用本次确认不二次弹窗。
   */
  readonly proceedAfterSave?: () => void
  /** 取消当前阻断，保留原路由与未保存草稿 */
  readonly cancelBlock: () => void
  /**
   * 站内关闭抽屉 / 切换对象受保护入口（与路由离开共用同一确认态）：
   * - 非激活态、强制旁路态或已确认放行中的路由切换：直接执行 `action()` 并返回 `true`；
   * - 当前已处于路由阻断弹窗态：避免叠加二次确认，返回 `false`；
   * - 激活态：挂起 `action` 并打开统一确认态，返回 `false`。
   */
  readonly requestGuardedAction: (
    action: () => void,
    dialogOverride?: UnsavedGuardDialogCopy,
  ) => boolean
  /**
   * 内部自校正导航旁路（如末页删除回正页码、保存校验定位栏目）：
   * 放行本次导航且绝不丢弃未保存草稿。
   */
  readonly runWithoutGuard: <T>(action: () => Promise<T> | T) => Promise<T>
  /**
   * 可直接透传给 `@/components/console/ConfirmActionDialog` 的受控属性：
   * `<ConfirmActionDialog {...guard.dialogProps} />`
   */
  readonly dialogProps: ConfirmActionDialogProps
}

const DEFAULT_DIALOG_COPY = {
  title: '未保存的更改',
  description: '当前存在未保存的更改或尚未确认的内容，继续操作将丢弃这些未保存内容，是否继续？',
  confirmLabel: '放弃并继续',
  cancelLabel: '继续编辑',
  confirmVariant: 'destructive' as const,
}

// ---------------------------------------------------------------------------
// 跨组件强制导航旁路协调器（用于 401 失效 / 主动退出 / 改密强制跳登录）
// ---------------------------------------------------------------------------

let forcedBypassDepth = 0
const forcedBypassListeners = new Set<() => void>()

export function isForcedNavigationBypassActive(): boolean {
  return forcedBypassDepth > 0
}

export function onForcedNavigationBypass(listener: () => void): () => void {
  forcedBypassListeners.add(listener)
  return () => {
    forcedBypassListeners.delete(listener)
  }
}

function notifyForcedNavigationBypass(): void {
  for (const listener of Array.from(forcedBypassListeners)) {
    try {
      listener()
    } catch {
      // 单点清理异常不得阻断其余守卫解除或强制跳登录
    }
  }
}

/**
 * 在强制旁路上下文中执行导航（401 失效、主动退出、改密重登），
 * 同步解除全部挂载中的未保存守卫、撤销已打开的确认态并放行本次导航。
 */
export async function runWithForcedNavigationBypass<T>(
  action: () => Promise<T> | T,
): Promise<T> {
  forcedBypassDepth += 1
  notifyForcedNavigationBypass()
  try {
    return await action()
  } finally {
    forcedBypassDepth = Math.max(0, forcedBypassDepth - 1)
  }
}

// ---------------------------------------------------------------------------
// 内部工具：挂起站内动作微型 store 与深比较
// ---------------------------------------------------------------------------

interface PendingGuardedAction {
  readonly action: () => void
  readonly dialog?: UnsavedGuardDialogCopy
}

interface PendingActionStore {
  subscribe: (listener: () => void) => () => void
  getSnapshot: () => PendingGuardedAction | null
  set: (next: PendingGuardedAction | null) => void
  clear: () => void
}

function createPendingActionStore(): PendingActionStore {
  let current: PendingGuardedAction | null = null
  const listeners = new Set<() => void>()

  const emit = () => {
    for (const listener of Array.from(listeners)) {
      listener()
    }
  }

  return {
    subscribe(listener) {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    getSnapshot() {
      return current
    },
    set(next) {
      if (current === next) return
      current = next
      emit()
    },
    clear() {
      if (current === null) return
      current = null
      emit()
    },
  }
}

function areValuesDeepEqual(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true
  if (
    typeof a !== 'object' ||
    typeof b !== 'object' ||
    a === null ||
    b === null
  ) {
    return false
  }
  if (Array.isArray(a) || Array.isArray(b)) {
    if (!Array.isArray(a) || !Array.isArray(b) || a.length !== b.length) {
      return false
    }
    for (let i = 0; i < a.length; i += 1) {
      if (!areValuesDeepEqual(a[i], b[i])) return false
    }
    return true
  }
  const objA = a as Record<string, unknown>
  const objB = b as Record<string, unknown>
  const keysA = Object.keys(objA).filter((k) => objA[k] !== undefined)
  const keysB = Object.keys(objB).filter((k) => objB[k] !== undefined)
  if (keysA.length !== keysB.length) return false
  for (const key of keysA) {
    if (!Object.prototype.hasOwnProperty.call(objB, key)) return false
    if (!areValuesDeepEqual(objA[key], objB[key])) return false
  }
  return true
}

/**
 * 基于 `useUnsavedGuard` 返回值拼装 `@/components/console/ConfirmActionDialog` 属性，
 * 允许按场景覆写文案或附加风险提示。
 */
export function buildUnsavedConfirmDialogProps(
  guard: Pick<UseUnsavedGuardResult, 'dialogProps'>,
  overrides?: Partial<
    Pick<
      ConfirmActionDialogProps,
      | 'title'
      | 'description'
      | 'warningNote'
      | 'confirmLabel'
      | 'cancelLabel'
      | 'confirmVariant'
      | 'summaryItems'
    >
  >,
): ConfirmActionDialogProps {
  if (!overrides) return guard.dialogProps
  return {
    ...guard.dialogProps,
    ...overrides,
  }
}

export function useUnsavedGuard(
  options: UseUnsavedGuardOptions,
): UseUnsavedGuardResult {
  const {
    active,
    bypass = false,
    shouldBypass,
    guardSearchChange = true,
    allowNavigation,
    onDiscard,
    onForcedBypass,
    onPageHide,
    onBFCacheRestore,
    dialog,
  } = options

  const router = useRouter()
  const effectiveActive = active && !bypass

  const [pendingStore] = useState<PendingActionStore>(() =>
    createPendingActionStore(),
  )
  const pendingAction = useSyncExternalStore(
    pendingStore.subscribe,
    pendingStore.getSnapshot,
    pendingStore.getSnapshot,
  )

  const activeRef = useRef(active)
  const bypassRef = useRef(bypass)
  const shouldBypassRef = useRef(shouldBypass)
  const guardSearchChangeRef = useRef(guardSearchChange)
  const allowNavigationRef = useRef(allowNavigation)
  const onDiscardRef = useRef(onDiscard)
  const onForcedBypassRef = useRef(onForcedBypass)
  const onPageHideRef = useRef(onPageHide)
  const onBFCacheRestoreRef = useRef(onBFCacheRestore)

  // 内部自校正导航旁路计数（不丢草稿）
  const internalBypassDepthRef = useRef(0)
  // 用户已确认路由离开、正在等待目标路由 onResolved（重定向链路复用本次确认，绝不二次弹窗）
  const approvedNavigationRef = useRef(false)
  const unsubscribeResolvedRef = useRef<(() => void) | null>(null)
  const prevBypassRef = useRef(bypass)

  const blockerStatusRef = useRef<'idle' | 'blocked'>('idle')
  const blockerProceedRef = useRef<(() => void) | null>(null)
  const blockerResetRef = useRef<(() => void) | null>(null)

  const isEffectivelyActiveNow = useCallback((): boolean => {
    if (!activeRef.current) return false
    if (bypassRef.current) return false
    if (isForcedNavigationBypassActive()) return false
    if (shouldBypassRef.current?.()) return false
    return true
  }, [])

  const disarmApprovedNavigation = useCallback(() => {
    approvedNavigationRef.current = false
    if (unsubscribeResolvedRef.current) {
      const unsub = unsubscribeResolvedRef.current
      unsubscribeResolvedRef.current = null
      unsub()
    }
  }, [])

  const shouldBlockFn = useCallback(
    ({
      current,
      next,
    }: {
      current: { pathname: string; search: unknown }
      next: { pathname: string; search: unknown }
    }): boolean => {
      if (!isEffectivelyActiveNow()) return false
      if (internalBypassDepthRef.current > 0) return false
      if (approvedNavigationRef.current) return false

      const samePath = current.pathname === next.pathname
      if (samePath) {
        if (!guardSearchChangeRef.current) return false
        if (areValuesDeepEqual(current.search, next.search)) return false
      } else if (
        allowNavigationRef.current?.({
          currentPathname: current.pathname,
          nextPathname: next.pathname,
        })
      ) {
        return false
      }

      // 路由级离页接管同一确认态，清空此前未决的站内挂起动作防止双态残留
      pendingStore.clear()
      return true
    },
    [isEffectivelyActiveNow, pendingStore],
  )

  const blocker = useBlocker({
    shouldBlockFn,
    enableBeforeUnload: false,
    disabled: !effectiveActive,
    withResolver: true,
  })

  useLayoutEffect(() => {
    activeRef.current = active
    bypassRef.current = bypass
    shouldBypassRef.current = shouldBypass
    guardSearchChangeRef.current = guardSearchChange
    allowNavigationRef.current = allowNavigation
    onDiscardRef.current = onDiscard
    onForcedBypassRef.current = onForcedBypass
    onPageHideRef.current = onPageHide
    onBFCacheRestoreRef.current = onBFCacheRestore
    blockerStatusRef.current = blocker.status
    blockerProceedRef.current =
      blocker.status === 'blocked' ? blocker.proceed : null
    blockerResetRef.current =
      blocker.status === 'blocked' ? blocker.reset : null
  }, [
    active,
    bypass,
    shouldBypass,
    guardSearchChange,
    allowNavigation,
    onDiscard,
    onForcedBypass,
    onPageHide,
    onBFCacheRestore,
    blocker,
  ])

  // 当 active 变为 false 或 bypass 变为 true 时：立即撤销未决的路由阻断与站内确认态
  useEffect(() => {
    const bypassActivated = bypass && !prevBypassRef.current
    prevBypassRef.current = bypass

    if (!effectiveActive) {
      pendingStore.clear()
      if (bypass) {
        disarmApprovedNavigation()
      }
      if (blocker.status === 'blocked' && !approvedNavigationRef.current) {
        blocker.reset()
      }
      if (bypassActivated) {
        onForcedBypassRef.current?.()
      }
    }
  }, [effectiveActive, bypass, blocker, pendingStore, disarmApprovedNavigation])

  // 订阅全局强制导航旁路（401/退出/改密）：在 React 尚未提交重渲染前同步撤除确认态
  useEffect(() => {
    return onForcedNavigationBypass(() => {
      pendingStore.clear()
      disarmApprovedNavigation()
      if (blockerStatusRef.current === 'blocked') {
        blockerResetRef.current?.()
      }
      onForcedBypassRef.current?.()
    })
  }, [pendingStore, disarmApprovedNavigation])

  // 仅在 active && !bypass 期间挂载 beforeunload 监听，非脏态绝不挂监听以保持 BFCache 友好
  useEffect(() => {
    if (!effectiveActive || typeof window === 'undefined') return
    const handleBeforeUnload = (event: BeforeUnloadEvent) => {
      if (!isEffectivelyActiveNow()) return
      event.preventDefault()
      event.returnValue = ''
    }
    window.addEventListener('beforeunload', handleBeforeUnload)
    return () => {
      window.removeEventListener('beforeunload', handleBeforeUnload)
    }
  }, [effectiveActive, isEffectivelyActiveNow])

  // pagehide：页面隐藏/离开时立即清理敏感内存与未决站内动作
  const hasPageHideCallback = Boolean(onPageHide)
  useEffect(() => {
    if (!hasPageHideCallback || typeof window === 'undefined') return
    const handlePageHide = () => {
      pendingStore.clear()
      onPageHideRef.current?.()
    }
    window.addEventListener('pagehide', handlePageHide)
    return () => {
      window.removeEventListener('pagehide', handlePageHide)
    }
  }, [hasPageHideCallback, pendingStore])

  // pageshow(event.persisted === true)：BFCache 恢复时重核会话、绝不复现旧明文
  const hasBFCacheCallback = Boolean(onBFCacheRestore)
  useEffect(() => {
    if (!hasBFCacheCallback || typeof window === 'undefined') return
    const handlePageShow = (event: PageTransitionEvent) => {
      if (!event.persisted) return
      pendingStore.clear()
      onBFCacheRestoreRef.current?.()
    }
    window.addEventListener('pageshow', handlePageShow)
    return () => {
      window.removeEventListener('pageshow', handlePageShow)
    }
  }, [hasBFCacheCallback, pendingStore])

  // 组件卸载清理：若没有正在提交中的已确认离开导航，释放未决状态与监听
  useEffect(() => {
    return () => {
      pendingStore.clear()
      if (!approvedNavigationRef.current) {
        disarmApprovedNavigation()
        if (blockerStatusRef.current === 'blocked') {
          blockerResetRef.current?.()
        }
      }
    }
  }, [pendingStore, disarmApprovedNavigation])

  const cancelBlock = useCallback(() => {
    pendingStore.clear()
    disarmApprovedNavigation()
    if (blockerStatusRef.current === 'blocked') {
      blockerResetRef.current?.()
    }
  }, [pendingStore, disarmApprovedNavigation])

  const confirmProceed = useCallback(() => {
    // 1. 优先处理路由级阻断：武装单次确认并在 onResolved 真正切换位置后再触发 onDiscard
    if (blockerStatusRef.current === 'blocked' && blockerProceedRef.current) {
      pendingStore.clear()
      disarmApprovedNavigation()

      const fromHref = router.state.location.href
      const fromPathname = router.state.location.pathname
      approvedNavigationRef.current = true

      const unsubscribe = router.subscribe('onResolved', (event) => {
        if (unsubscribeResolvedRef.current === unsubscribe) {
          unsubscribeResolvedRef.current = null
        }
        unsubscribe()
        approvedNavigationRef.current = false

        const locationChanged = guardSearchChangeRef.current
          ? event.toLocation.href !== fromHref
          : event.toLocation.pathname !== fromPathname
        if (locationChanged) {
          onDiscardRef.current?.()
        }
      })
      unsubscribeResolvedRef.current = unsubscribe

      blockerProceedRef.current()
      return
    }

    // 2. 处理站内受保护动作：确认后清空挂起态并执行目标动作，执行期间跳过同源同步导航二次弹窗
    const pending = pendingStore.getSnapshot()
    if (!pending) return
    pendingStore.clear()
    internalBypassDepthRef.current += 1
    try {
      pending.action()
    } finally {
      internalBypassDepthRef.current = Math.max(
        0,
        internalBypassDepthRef.current - 1,
      )
    }
  }, [router, pendingStore, disarmApprovedNavigation])

  const proceedAfterSave = useCallback(() => {
    if (blockerStatusRef.current === 'blocked' && blockerProceedRef.current) {
      pendingStore.clear()
      disarmApprovedNavigation()
      approvedNavigationRef.current = true

      const unsubscribe = router.subscribe('onResolved', () => {
        if (unsubscribeResolvedRef.current === unsubscribe) {
          unsubscribeResolvedRef.current = null
        }
        unsubscribe()
        approvedNavigationRef.current = false
      })
      unsubscribeResolvedRef.current = unsubscribe

      blockerProceedRef.current()
      return
    }
    const pending = pendingStore.getSnapshot()
    if (!pending) return
    pendingStore.clear()
    internalBypassDepthRef.current += 1
    try {
      pending.action()
    } finally {
      internalBypassDepthRef.current = Math.max(
        0,
        internalBypassDepthRef.current - 1,
      )
    }
  }, [router, pendingStore, disarmApprovedNavigation])

  const requestGuardedAction = useCallback(
    (action: () => void, dialogOverride?: UnsavedGuardDialogCopy): boolean => {
      // 非激活态、强制旁路态或已有已确认放行中的路由切换：直接执行，避免二次确认
      if (!isEffectivelyActiveNow() || approvedNavigationRef.current) {
        action()
        return true
      }
      // 路由阻断确认弹窗已打开时，不再叠加或覆盖为第二套确认弹窗
      if (blockerStatusRef.current === 'blocked') {
        return false
      }
      pendingStore.set({ action, dialog: dialogOverride })
      return false
    },
    [isEffectivelyActiveNow, pendingStore],
  )

  const runWithoutGuard = useCallback(
    async <T,>(action: () => Promise<T> | T): Promise<T> => {
      internalBypassDepthRef.current += 1
      try {
        return await action()
      } finally {
        internalBypassDepthRef.current = Math.max(
          0,
          internalBypassDepthRef.current - 1,
        )
      }
    },
    [],
  )

  const blockSource: UnsavedGuardBlockSource = !effectiveActive
    ? null
    : blocker.status === 'blocked'
      ? 'route'
      : pendingAction !== null
        ? 'action'
        : null

  const isBlocked = blockSource !== null
  const hasPendingAction = blockSource === 'action'

  const activeDialogCopy =
    blockSource === 'action' ? (pendingAction?.dialog ?? dialog) : dialog

  const dialogTitle = activeDialogCopy?.title ?? DEFAULT_DIALOG_COPY.title
  const dialogDescription =
    activeDialogCopy?.description ?? DEFAULT_DIALOG_COPY.description
  const dialogWarningNote = activeDialogCopy?.warningNote
  const dialogConfirmLabel =
    activeDialogCopy?.confirmLabel ?? DEFAULT_DIALOG_COPY.confirmLabel
  const dialogCancelLabel =
    activeDialogCopy?.cancelLabel ?? DEFAULT_DIALOG_COPY.cancelLabel
  const dialogConfirmVariant =
    activeDialogCopy?.confirmVariant ?? DEFAULT_DIALOG_COPY.confirmVariant

  const dialogProps = useMemo<ConfirmActionDialogProps>(
    () => ({
      open: isBlocked,
      onOpenChange: (nextOpen) => {
        if (!nextOpen) {
          cancelBlock()
        }
      },
      title: dialogTitle,
      description: dialogDescription,
      warningNote: dialogWarningNote,
      confirmLabel: dialogConfirmLabel,
      cancelLabel: dialogCancelLabel,
      confirmVariant: dialogConfirmVariant,
      onConfirm: () => {
        confirmProceed()
      },
    }),
    [
      isBlocked,
      dialogTitle,
      dialogDescription,
      dialogWarningNote,
      dialogConfirmLabel,
      dialogCancelLabel,
      dialogConfirmVariant,
      cancelBlock,
      confirmProceed,
    ],
  )

  return {
    isActive: effectiveActive,
    isBlocked,
    blockSource,
    hasPendingAction,
    confirmProceed,
    proceedAfterSave,
    cancelBlock,
    requestGuardedAction,
    runWithoutGuard,
    dialogProps,
  }
}

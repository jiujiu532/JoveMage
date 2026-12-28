import { onBeforeUnmount, onMounted, watch } from 'vue'
import { onBeforeRouteLeave, onBeforeRouteUpdate, useRouter, type RouteLocationNormalized } from 'vue-router'
import { useConfirmDialog } from '@/composables/useConfirmDialog'

/**
 * 表单未保存更改保护与强制会话失效旁路协调器（design.md §2.5 / §2.6 / T4）。
 *
 * 核心不变量：
 * 1. 设置、访问控制与密钥表单复用同一套离开确认机制，避免点击事件与路由守卫双重确认；
 * 2. 用户取消时返回 `false`，由 Vue Router 保持当前地址与历史位置，表单草稿不变；
 * 3. 用户确认后仅在导航实际提交（`afterEach`）时丢弃草稿，且在后续 `beforeEach` 重定向延续中复用同一次确认、不弹二次弹窗；
 * 4. 仅存在未保存草稿时挂载 `beforeunload`，保持 BFCache 友好；
 * 5. 强制会话失效（401）、主动退出、修改密码均优先绕过草稿守卫，并立刻撤销确认弹层、定时器与敏感草稿。
 */

let forcedBypassDepth = 0
const forcedCleanupListeners = new Set<() => void>()

export function isForcedNavigationBypassActive(): boolean {
  return forcedBypassDepth > 0
}

/**
 * 注册强制登出/401 失效清理回调（用于撤销弹窗草稿、内存明文、轮询定时器和在途读请求）。
 */
export function onForcedSessionCleanup(listener: () => void): () => void {
  forcedCleanupListeners.add(listener)
  return () => {
    forcedCleanupListeners.delete(listener)
  }
}

/**
 * 立刻执行所有强制失效清理并关闭全部待确认弹层。
 */
export function triggerForcedSessionCleanup(): void {
  const confirmDialog = useConfirmDialog()
  confirmDialog.cancel(true)
  for (const listener of Array.from(forcedCleanupListeners)) {
    try {
      listener()
    } catch {
      // 单点清理失败不得阻塞其余清理或跳转登录页
    }
  }
}

/**
 * 在强制旁路上下文中执行导航（401 失效、主动登出、改密重登），普通未保存守卫不得拦截。
 */
export async function runWithForcedNavigationBypass<T>(action: () => Promise<T> | T): Promise<T> {
  forcedBypassDepth += 1
  triggerForcedSessionCleanup()
  try {
    return await action()
  } finally {
    forcedBypassDepth = Math.max(0, forcedBypassDepth - 1)
  }
}

export interface UseUnsavedGuardOptions {
  /** 是否存在未保存草稿 */
  isDirty: () => boolean
  /** 导航确认并提交成功后调用，用于丢弃未保存草稿 */
  onDiscard: () => void
  /** 离开页面时的提示文案 */
  leaveMessage?: string
  /** 同容器内子路由切换（如设置栏目切换或同页查询回退）时的提示文案 */
  updateMessage?: string
  /** 是否监听同容器内的 `onBeforeRouteUpdate`（Settings 父容器与 /keys 弹窗设为 true） */
  guardRouteUpdate?: boolean
  /** 开启 `guardRouteUpdate` 时是否连同同路径下的 query/fullPath 变化一起守护（如 /keys 后退） */
  guardQueryChange?: boolean
  /** 强制会话失效时的额外清理回调（可选，默认也会清理） */
  onForcedCleanup?: () => void
}

export interface UseUnsavedGuardReturn {
  /**
   * 仅用于保存校验失败时自动定位到其他设置栏目：
   * 允许本次内部跳转绕过离开确认，且保留同一份未保存草稿不丢弃。
   */
  runInternalValidationNavigation: <T>(action: () => Promise<T> | T) => Promise<T>
}

export function useUnsavedGuard(options: UseUnsavedGuardOptions): UseUnsavedGuardReturn {
  const router = useRouter()
  const confirmDialog = useConfirmDialog()

  let internalNavBypassDepth = 0
  let pendingDiscardArmed = false
  let beforeUnloadBound = false
  let removeAfterEach: (() => void) | null = null
  let removeOnError: (() => void) | null = null
  let removeForcedListener: (() => void) | null = null
  let stopDirtyWatch: (() => void) | null = null

  function clearPendingDiscard() {
    pendingDiscardArmed = false
  }

  function handleBeforeUnload(event: BeforeUnloadEvent) {
    if (isForcedNavigationBypassActive() || !options.isDirty()) return
    event.preventDefault()
    event.returnValue = ''
  }

  function syncBeforeUnloadListener(dirty: boolean) {
    if (typeof window === 'undefined') return
    if (dirty && !beforeUnloadBound) {
      window.addEventListener('beforeunload', handleBeforeUnload)
      beforeUnloadBound = true
    } else if (!dirty && beforeUnloadBound) {
      window.removeEventListener('beforeunload', handleBeforeUnload)
      beforeUnloadBound = false
    }
  }

  async function guardNavigation(to: RouteLocationNormalized, message: string): Promise<boolean> {
    if (isForcedNavigationBypassActive() || internalNavBypassDepth > 0) {
      return true
    }
    // 用户已对本次离开导航确认丢弃，后续 beforeEach 触发重定向重入守卫链时直接复用本次确认，绝不二次弹窗
    if (pendingDiscardArmed && Boolean(to.redirectedFrom)) {
      return true
    }
    clearPendingDiscard()
    if (!options.isDirty()) {
      return true
    }
    const confirmed = await confirmDialog.ask({
      title: '未保存的更改',
      message,
      confirmText: '丢弃并继续',
      cancelText: '取消',
    })
    // 确认弹层打开期间若发生强制会话失效，直接放行登录跳转
    if (isForcedNavigationBypassActive()) {
      return true
    }
    if (!confirmed) {
      clearPendingDiscard()
      return false
    }
    // 仅在后续 router.afterEach 确认导航完成且无 failure 时丢弃草稿
    pendingDiscardArmed = true
    return true
  }

  if (options.guardRouteUpdate) {
    onBeforeRouteUpdate(async (to, from) => {
      const sameLocation = options.guardQueryChange
        ? to.fullPath === from.fullPath
        : to.path === from.path
      if (sameLocation) return true
      return guardNavigation(
        to,
        options.updateMessage || '当前有未保存的更改。切换栏目将丢弃这些更改，是否继续？',
      )
    })
  }

  onBeforeRouteLeave(async (to) => {
    return guardNavigation(
      to,
      options.leaveMessage || '当前有未保存的更改。离开页面将丢弃这些更改，是否继续？',
    )
  })

  onMounted(() => {
    stopDirtyWatch = watch(
      () => options.isDirty(),
      (dirty) => {
        syncBeforeUnloadListener(Boolean(dirty))
      },
      { immediate: true },
    )
    removeAfterEach = router.afterEach((_to, _from, failure) => {
      if (!pendingDiscardArmed) return
      pendingDiscardArmed = false
      if (!failure) {
        options.onDiscard()
      }
    })
    removeOnError = router.onError(() => {
      clearPendingDiscard()
    })
    removeForcedListener = onForcedSessionCleanup(() => {
      clearPendingDiscard()
      syncBeforeUnloadListener(false)
      options.onForcedCleanup?.()
    })
  })

  onBeforeUnmount(() => {
    stopDirtyWatch?.()
    stopDirtyWatch = null
    syncBeforeUnloadListener(false)
    removeAfterEach?.()
    removeOnError?.()
    removeForcedListener?.()
    removeAfterEach = null
    removeOnError = null
    removeForcedListener = null
    clearPendingDiscard()
  })

  async function runInternalValidationNavigation<T>(action: () => Promise<T> | T): Promise<T> {
    internalNavBypassDepth += 1
    try {
      return await action()
    } finally {
      internalNavBypassDepth = Math.max(0, internalNavBypassDepth - 1)
    }
  }

  return {
    runInternalValidationNavigation,
  }
}

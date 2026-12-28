import { getSessionEpoch } from '@/api/client'
import { onForcedSessionCleanup } from '@/composables/useUnsavedGuard'

/**
 * 一次性跨页内存交接通道（P6-02 / P6-04 / P6-05）。
 *
 * 安全不变量：
 * 1. 纯标签页进程内内存驻留，严禁写入 URL、`history.state`、`localStorage` 或 `sessionStorage`；
 * 2. 强制绑定 `sessionEpoch`（当前管理员会话代次）、目标路由名与短 TTL（默认 15s）；
 * 3. `consumeOpsHandoff` 消费一次即焚，过期或会话代次不匹配一律清空并返回 `null`；
 * 4. 订阅 `onForcedSessionCleanup`，登出、改密或 401 失效瞬间立即清除；
 * 5. 由 `router/index.ts` 在导航取消、出错或落入非目标页时主动清理。
 */

export const SAFE_OPS_TASK_ID_RE = /^[A-Za-z0-9_.:-]{1,128}$/
export const DEFAULT_OPS_HANDOFF_TTL_MS = 15_000
const MAX_OPS_HANDOFF_TTL_MS = 60_000

export type OpsHandoffPayload =
  | {
      readonly kind: 'gallery_task'
      readonly taskId: string
      readonly imageIndex?: number
    }
  | {
      readonly kind: 'pending_task'
      readonly taskId: string
    }

export type OpsHandoffKind = OpsHandoffPayload['kind']
export type OpsHandoffTargetRoute = 'gallery' | 'debug'

interface StoredOpsHandoff {
  readonly payload: OpsHandoffPayload
  readonly targetRoute: OpsHandoffTargetRoute
  readonly sessionEpoch: number
  readonly expiresAtMs: number
}

let activeHandoff: StoredOpsHandoff | null = null

export function isValidOpsTaskId(value: unknown): value is string {
  if (typeof value !== 'string') return false
  const trimmed = value.trim()
  if (!trimmed || trimmed !== value) return false
  if (trimmed === '.' || trimmed === '..' || trimmed.includes('..')) return false
  return SAFE_OPS_TASK_ID_RE.test(trimmed)
}

export function normalizeOpsTaskId(value: unknown): string {
  if (typeof value !== 'string') return ''
  const trimmed = value.trim()
  if (!trimmed || trimmed === '.' || trimmed === '..' || trimmed.includes('..')) return ''
  return SAFE_OPS_TASK_ID_RE.test(trimmed) ? trimmed : ''
}

export function targetRouteForHandoffKind(kind: OpsHandoffKind): OpsHandoffTargetRoute {
  return kind === 'gallery_task' ? 'gallery' : 'debug'
}

export interface SetOpsHandoffOptions {
  sessionEpoch?: number
  ttlMs?: number
  nowMs?: number
}

export interface ConsumeOpsHandoffOptions {
  nowMs?: number
}

/**
 * 写入一次性跨页内存交接载荷（覆盖此前尚未消费的旧交接）。
 */
export function setOpsHandoff(
  payload: OpsHandoffPayload,
  options?: SetOpsHandoffOptions,
): boolean {
  const cleanTaskId = normalizeOpsTaskId(payload?.taskId)
  if (!cleanTaskId) {
    activeHandoff = null
    return false
  }

  let normalizedPayload: OpsHandoffPayload
  if (payload.kind === 'gallery_task') {
    const rawIdx = payload.imageIndex
    const hasValidIndex = typeof rawIdx === 'number' && Number.isInteger(rawIdx) && rawIdx >= 0
    normalizedPayload = hasValidIndex
      ? { kind: 'gallery_task', taskId: cleanTaskId, imageIndex: rawIdx }
      : { kind: 'gallery_task', taskId: cleanTaskId }
  } else if (payload.kind === 'pending_task') {
    normalizedPayload = { kind: 'pending_task', taskId: cleanTaskId }
  } else {
    activeHandoff = null
    return false
  }

  const now = typeof options?.nowMs === 'number' && Number.isFinite(options.nowMs)
    ? options.nowMs
    : Date.now()
  const rawTtl = options?.ttlMs
  const ttlMs = typeof rawTtl === 'number' && Number.isFinite(rawTtl) && rawTtl > 0
    ? Math.min(Math.trunc(rawTtl), MAX_OPS_HANDOFF_TTL_MS)
    : DEFAULT_OPS_HANDOFF_TTL_MS
  const epoch = typeof options?.sessionEpoch === 'number' && Number.isInteger(options.sessionEpoch)
    ? options.sessionEpoch
    : getSessionEpoch()

  activeHandoff = {
    payload: normalizedPayload,
    targetRoute: targetRouteForHandoffKind(normalizedPayload.kind),
    sessionEpoch: epoch,
    expiresAtMs: now + ttlMs,
  }
  return true
}

/**
 * 消费一次内存跨页交接：
 * - 命中预期类型且会话代次一致、未过期时返回载荷副本并立即销毁；
 * - 会话代次变更或已过期时立即清空并返回 `null`；
 * - 类型不匹配时返回 `null`。
 */
export function consumeOpsHandoff<K extends OpsHandoffKind>(
  expectedKind: K,
  currentEpoch?: number,
  options?: ConsumeOpsHandoffOptions,
): Extract<OpsHandoffPayload, { kind: K }> | null {
  if (!activeHandoff) return null

  const now = typeof options?.nowMs === 'number' && Number.isFinite(options.nowMs)
    ? options.nowMs
    : Date.now()
  const epoch = typeof currentEpoch === 'number' && Number.isInteger(currentEpoch)
    ? currentEpoch
    : getSessionEpoch()

  if (now > activeHandoff.expiresAtMs || activeHandoff.sessionEpoch !== epoch) {
    activeHandoff = null
    return null
  }

  if (activeHandoff.payload.kind !== expectedKind) {
    return null
  }

  const consumed = { ...activeHandoff.payload } as Extract<OpsHandoffPayload, { kind: K }>
  activeHandoff = null
  return consumed
}

/** 立即清空所有挂起交接 */
export function clearOpsHandoff(): void {
  activeHandoff = null
}

/** 若最终导航落点并非交接目标路由，立即清空，避免残留跨页状态 */
export function clearOpsHandoffIfNotTargeting(routeName: unknown): void {
  if (!activeHandoff) return
  if (String(routeName ?? '') !== activeHandoff.targetRoute) {
    activeHandoff = null
  }
}

/** 仅返回挂起目标路由名（供测试断言，绝不返回敏感载荷） */
export function peekOpsHandoffTargetRoute(): OpsHandoffTargetRoute | null {
  return activeHandoff ? activeHandoff.targetRoute : null
}

// 订阅强制会话失效（401、主动登出、改密重登）：立刻焚毁任何挂起交接
onForcedSessionCleanup(() => {
  clearOpsHandoff()
})

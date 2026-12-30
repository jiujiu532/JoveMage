import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'

/**
 * 同标签页单槽内存一次性跨页交接通道（F4 `design.md §3`）。
 *
 * 安全不变量：
 * 1. 纯进程内单槽内存驻留，严禁写入 URL、`history.state`、`localStorage` 或 `sessionStorage`；
 * 2. 仅允许 `{ kind: 'gallery_task', taskId, imageIndex? }` 与 `{ kind: 'pending_task', taskId }`，
 *    绝不接收或转存 `resolution_token`、`rel` 或任务对象快照；
 * 3. 绑定目标路由路径、管理员会话代次（`sessionEpoch`）与短 TTL（默认 15s、上限 60s）；
 * 4. `consumeOpsHandoff` 消费一次即焚；超时或会话代次变更立即清空并返回 `null`；
 * 5. 订阅 `onForcedNavigationBypass`，401 失效、主动退出或改密重登瞬间自动清空。
 */

export const SAFE_OPS_TASK_ID_RE = /^[A-Za-z0-9_.:-]{1,128}$/
export const DEFAULT_OPS_HANDOFF_TTL_MS = 15_000
export const MAX_OPS_HANDOFF_TTL_MS = 60_000

export const OPS_HANDOFF_TARGET_PATHS = {
  gallery_task: '/gallery',
  pending_task: '/debug',
} as const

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
export type OpsHandoffTargetPath =
  (typeof OPS_HANDOFF_TARGET_PATHS)[OpsHandoffKind]

export type OpsHandoffSessionEpochReader = () => number

export interface SetOpsHandoffOptions {
  sessionEpoch?: number
  ttlMs?: number
  nowMs?: number
}

export interface ConsumeOpsHandoffOptions {
  sessionEpoch?: number
  nowMs?: number
}

interface StoredOpsHandoff {
  readonly payload: OpsHandoffPayload
  readonly targetPath: OpsHandoffTargetPath
  readonly sessionEpoch: number
  readonly expiresAtMs: number
}

const DEFAULT_EPOCH_READER: OpsHandoffSessionEpochReader = () => 0

let activeHandoff: StoredOpsHandoff | null = null
let sessionEpochReader: OpsHandoffSessionEpochReader = DEFAULT_EPOCH_READER

function readCurrentSessionEpoch(): number {
  try {
    const epoch = sessionEpochReader()
    return typeof epoch === 'number' && Number.isInteger(epoch) ? epoch : 0
  } catch {
    return 0
  }
}

function normalizeRoutePath(pathname: unknown): string {
  if (typeof pathname !== 'string') return ''
  const trimmed = pathname.trim()
  if (!trimmed.startsWith('/')) return ''
  return trimmed.length > 1 ? trimmed.replace(/\/+$/, '') : trimmed
}

/**
 * 注册管理员会话代次读取器（默认返回 `0`；传入 `null` 恢复默认读取器）。
 */
export function setOpsHandoffSessionEpochReader(
  reader: OpsHandoffSessionEpochReader | null,
): void {
  sessionEpochReader = reader ?? DEFAULT_EPOCH_READER
}

/**
 * 严格校验任务 ID（大小写精确，不允许首尾空白、`.`、`..` 或任意包含 `..` 的值）。
 */
export function isValidOpsTaskId(value: unknown): value is string {
  if (typeof value !== 'string') return false
  const trimmed = value.trim()
  if (!trimmed || trimmed !== value) return false
  if (trimmed === '.' || trimmed === '..' || trimmed.includes('..')) {
    return false
  }
  return SAFE_OPS_TASK_ID_RE.test(trimmed)
}

/**
 * 去除首尾空白并校验任务 ID；合法返回大小写精确的任务 ID，否则返回空串。
 */
export function normalizeOpsTaskId(value: unknown): string {
  if (typeof value !== 'string') return ''
  const trimmed = value.trim()
  if (!trimmed || trimmed === '.' || trimmed === '..' || trimmed.includes('..')) {
    return ''
  }
  return SAFE_OPS_TASK_ID_RE.test(trimmed) ? trimmed : ''
}

/**
 * 按交接类型返回受控目标路由路径（`gallery_task` -> `/gallery`，`pending_task` -> `/debug`）。
 */
export function targetPathForHandoffKind(
  kind: OpsHandoffKind,
): OpsHandoffTargetPath {
  return OPS_HANDOFF_TARGET_PATHS[kind]
}

/**
 * 写入同标签页单槽一次性内存交接载荷（覆盖此前尚未消费的旧交接）。
 * 仅提取白名单字段，丢弃任何多余键；非法 `taskId` 或未知类型会清空旧槽并返回 `false`。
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
    const hasValidIndex =
      typeof rawIdx === 'number' && Number.isInteger(rawIdx) && rawIdx >= 0
    normalizedPayload = hasValidIndex
      ? { kind: 'gallery_task', taskId: cleanTaskId, imageIndex: rawIdx }
      : { kind: 'gallery_task', taskId: cleanTaskId }
  } else if (payload.kind === 'pending_task') {
    normalizedPayload = { kind: 'pending_task', taskId: cleanTaskId }
  } else {
    activeHandoff = null
    return false
  }

  const now =
    typeof options?.nowMs === 'number' && Number.isFinite(options.nowMs)
      ? options.nowMs
      : Date.now()
  const rawTtl = options?.ttlMs
  const truncatedTtl =
    typeof rawTtl === 'number' && Number.isFinite(rawTtl)
      ? Math.trunc(rawTtl)
      : 0
  const ttlMs =
    truncatedTtl > 0
      ? Math.min(truncatedTtl, MAX_OPS_HANDOFF_TTL_MS)
      : DEFAULT_OPS_HANDOFF_TTL_MS
  const epoch =
    typeof options?.sessionEpoch === 'number' &&
    Number.isInteger(options.sessionEpoch)
      ? options.sessionEpoch
      : readCurrentSessionEpoch()

  activeHandoff = {
    payload: normalizedPayload,
    targetPath: targetPathForHandoffKind(normalizedPayload.kind),
    sessionEpoch: epoch,
    expiresAtMs: now + ttlMs,
  }
  return true
}

/**
 * 消费一次内存跨页交接：
 * - 命中预期类型且会话代次一致、未过期时返回最小载荷副本并立即焚毁；
 * - 已过期或会话代次不匹配时立即清空并返回 `null`；
 * - 类型不匹配时返回 `null`。
 */
export function consumeOpsHandoff<K extends OpsHandoffKind>(
  expectedKind: K,
  epochOrOptions?: number | ConsumeOpsHandoffOptions,
  options?: ConsumeOpsHandoffOptions,
): Extract<OpsHandoffPayload, { kind: K }> | null {
  if (!activeHandoff) return null

  const resolvedOpts: ConsumeOpsHandoffOptions | undefined =
    typeof epochOrOptions === 'object' && epochOrOptions !== null
      ? epochOrOptions
      : options
  const explicitEpoch =
    typeof epochOrOptions === 'number'
      ? epochOrOptions
      : resolvedOpts?.sessionEpoch

  const now =
    typeof resolvedOpts?.nowMs === 'number' &&
    Number.isFinite(resolvedOpts.nowMs)
      ? resolvedOpts.nowMs
      : Date.now()
  const epoch =
    typeof explicitEpoch === 'number' && Number.isInteger(explicitEpoch)
      ? explicitEpoch
      : readCurrentSessionEpoch()

  if (now > activeHandoff.expiresAtMs || activeHandoff.sessionEpoch !== epoch) {
    activeHandoff = null
    return null
  }

  if (activeHandoff.payload.kind !== expectedKind) {
    return null
  }

  const consumed = { ...activeHandoff.payload } as Extract<
    OpsHandoffPayload,
    { kind: K }
  >
  activeHandoff = null
  return consumed
}

/** 立即清空当前挂起的跨页内存交接。 */
export function clearOpsHandoff(): void {
  activeHandoff = null
}

/** 若最终导航落点路径并非当前交接目标路径，立即清空，避免残留跨页状态。 */
export function clearOpsHandoffIfNotTargeting(
  pathname: string | null | undefined,
): void {
  if (!activeHandoff) return
  if (normalizeRoutePath(pathname) !== activeHandoff.targetPath) {
    activeHandoff = null
  }
}

/** 仅返回当前挂起的目标路径（绝不暴露敏感载荷）。 */
export function peekOpsHandoffTargetPath(): OpsHandoffTargetPath | null {
  return activeHandoff ? activeHandoff.targetPath : null
}

// 订阅全局强制导航旁路（401 失效、主动登出、改密强制重登）：立即焚毁任何挂起交接
onForcedNavigationBypass(() => {
  clearOpsHandoff()
})

// 页面隐藏/离页（含标签页关闭、刷新与 BFCache 切换）：立即清空挂起内存交接
if (
  typeof window !== 'undefined' &&
  typeof window.addEventListener === 'function'
) {
  window.addEventListener('pagehide', clearOpsHandoff)
}

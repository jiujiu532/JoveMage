import {
  DEFAULT_CONSOLE_HANDOFF_TTL_MS,
  MAX_CONSOLE_HANDOFF_TTL_MS,
  SAFE_HANDOFF_ID_RE,
  clearConsoleHandoff,
  clearConsoleHandoffIfNotTargeting,
  consumeConsoleHandoff,
  peekConsoleHandoffTargetPath,
  publishConsoleHandoff,
  setConsoleHandoffSessionEpochReader,
} from './consoleHandoff'

/**
 * 同标签页单槽内存一次性跨页交接兼容薄封装（F4 -> C01 统一单槽委托层）。
 *
 * 安全不变量：
 * 1. 与 `consoleHandoff.ts` 共享同一进程内单槽内存状态，互斥覆盖、绝不并存冲突交接；
 * 2. 严禁写入 URL、`history.state`、`localStorage`、`sessionStorage` 或 `document.cookie`；
 * 3. `gallery_task` 底层映射到 `J11`（目标 `/gallery`），`pending_task` 底层映射到 `J02` / `J12`（目标 `/debug`）；
 * 4. 绝不接收或转存 `resolution_token`、`rel` 或任务对象快照；消费一次即焚，超时或会话代次变更即销毁。
 */

export const SAFE_OPS_TASK_ID_RE = SAFE_HANDOFF_ID_RE
export const DEFAULT_OPS_HANDOFF_TTL_MS = DEFAULT_CONSOLE_HANDOFF_TTL_MS
export const MAX_OPS_HANDOFF_TTL_MS = MAX_CONSOLE_HANDOFF_TTL_MS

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

/**
 * 注册管理员会话代次读取器（统一委托至 `consoleHandoff.ts` 单槽运行时）。
 */
export function setOpsHandoffSessionEpochReader(
  reader: OpsHandoffSessionEpochReader | null,
): void {
  setConsoleHandoffSessionEpochReader(reader)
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
 * 写入同标签页单槽一次性内存交接载荷（与 `publishConsoleHandoff` 共享同一互斥槽位）。
 */
export function setOpsHandoff(
  payload: OpsHandoffPayload,
  options?: SetOpsHandoffOptions,
): boolean {
  const cleanTaskId = normalizeOpsTaskId(payload?.taskId)
  if (!cleanTaskId) {
    clearConsoleHandoff()
    return false
  }

  if (payload.kind === 'gallery_task') {
    const rawIdx = payload.imageIndex
    const hasValidIndex =
      typeof rawIdx === 'number' && Number.isInteger(rawIdx) && rawIdx >= 0
    const stored = publishConsoleHandoff(
      hasValidIndex
        ? { flowId: 'J11', taskId: cleanTaskId, imageIndex: rawIdx }
        : { flowId: 'J11', taskId: cleanTaskId },
      {
        sessionEpoch: options?.sessionEpoch,
        ttlMs: options?.ttlMs,
        nowMs: options?.nowMs,
        allowPendingTarget: true,
      },
    )
    return stored !== null
  }

  if (payload.kind === 'pending_task') {
    const stored = publishConsoleHandoff(
      { flowId: 'J12', taskId: cleanTaskId },
      {
        sessionEpoch: options?.sessionEpoch,
        ttlMs: options?.ttlMs,
        nowMs: options?.nowMs,
        allowPendingTarget: true,
      },
    )
    return stored !== null
  }

  clearConsoleHandoff()
  return false
}

/**
 * 消费一次内存跨页交接（同时兼容通过 `publishConsoleHandoff` 发布的 `J11` / `J02` / `J12`）。
 */
export function consumeOpsHandoff<K extends OpsHandoffKind>(
  expectedKind: K,
  epochOrOptions?: number | ConsumeOpsHandoffOptions,
  options?: ConsumeOpsHandoffOptions,
): Extract<OpsHandoffPayload, { kind: K }> | null {
  const resolvedOpts: ConsumeOpsHandoffOptions | undefined =
    typeof epochOrOptions === 'object' && epochOrOptions !== null
      ? epochOrOptions
      : options
  const explicitEpoch =
    typeof epochOrOptions === 'number'
      ? epochOrOptions
      : resolvedOpts?.sessionEpoch

  if (expectedKind === 'gallery_task') {
    const consumed = consumeConsoleHandoff(['J11'], {
      sessionEpoch: explicitEpoch,
      nowMs: resolvedOpts?.nowMs,
    })
    if (!consumed) return null
    const { taskId, imageIndex } = consumed.payload
    return (
      imageIndex !== undefined
        ? { kind: 'gallery_task', taskId, imageIndex }
        : { kind: 'gallery_task', taskId }
    ) as Extract<OpsHandoffPayload, { kind: K }>
  }

  if (expectedKind === 'pending_task') {
    const consumed = consumeConsoleHandoff(['J02', 'J12'], {
      sessionEpoch: explicitEpoch,
      nowMs: resolvedOpts?.nowMs,
    })
    if (!consumed) return null
    return {
      kind: 'pending_task',
      taskId: consumed.payload.taskId,
    } as Extract<OpsHandoffPayload, { kind: K }>
  }

  return null
}

/** 立即清空当前挂起的跨页内存交接。 */
export function clearOpsHandoff(): void {
  clearConsoleHandoff()
}

/** 若最终导航落点路径并非当前交接目标路径，立即清空，避免残留跨页状态。 */
export function clearOpsHandoffIfNotTargeting(
  pathname: string | null | undefined,
): void {
  clearConsoleHandoffIfNotTargeting(pathname)
}

/** 仅返回当前挂起的目标路径（若非图库或待核验交接返回 `null`）。 */
export function peekOpsHandoffTargetPath(): OpsHandoffTargetPath | null {
  const target = peekConsoleHandoffTargetPath()
  if (target === '/gallery' || target === '/debug') {
    return target
  }
  return null
}

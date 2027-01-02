import * as React from 'react'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import {
  ACTIVE_CONSOLE_NAV_REGISTRY,
  isPageAvailable,
  normalizeLookupPath,
  type ConsoleNavRegistry,
  type ConsolePageId,
} from './navRegistry'

/**
 * 全站跨页内存交接与同会话返回上下文协议（C01 · J01–J14 / A03）。
 *
 * 严格安全不变量：
 * 1. 纯进程内内存驻留，严禁读写 URL、`history.state`、`localStorage`、`sessionStorage` 或 `document.cookie`；
 * 2. 每次交接生成独立单次 `nonce`、绑定 `sessionEpoch`、来源页、目标页与短 TTL（默认 15s、上限 60s），消费即焚；
 * 3. 所有标识与字段按白名单严格净化，拒绝 `..`、斜杠、控制字符与凭据形态，绝不携带 `resolution_token`、密码、令牌、Cookie、原始邮箱或提示词；
 * 4. 返回快照仅保留安全筛选、分页、滚动锚点与焦点目标标识，绝不恢复过期勾选（selectedIds）或写确认弹层；
 * 5. 订阅 `onForcedNavigationBypass`（401 / 登出 / 改密）与 `pagehide`，会话换代或备份恢复时一键清空全部槽位。
 */

export const SAFE_HANDOFF_ID_RE = /^[A-Za-z0-9_.:-]{1,128}$/
export const SAFE_REL_PATH_RE = /^[A-Za-z0-9_./-]{1,256}$/
export const DEFAULT_CONSOLE_HANDOFF_TTL_MS = 15_000
export const MAX_CONSOLE_HANDOFF_TTL_MS = 60_000
export const DEFAULT_RETURN_SNAPSHOT_TTL_MS = 30 * 60 * 1000
export const MAX_RETURN_SNAPSHOT_ENTRIES = 16

export type ConsoleHandoffFlowId =
  | 'J01'
  | 'J02'
  | 'J03'
  | 'J04'
  | 'J05'
  | 'J06'
  | 'J07'
  | 'J08'
  | 'J09'
  | 'J10'
  | 'J11'
  | 'J12'
  | 'J13'
  | 'J14'

export interface ConsoleHandoffFlowMeta {
  readonly flowId: ConsoleHandoffFlowId
  readonly sourcePageId: ConsolePageId
  readonly targetPageId: ConsolePageId
  readonly targetPath: string
  readonly description: string
}

export const CONSOLE_HANDOFF_FLOWS: Readonly<
  Record<ConsoleHandoffFlowId, ConsoleHandoffFlowMeta>
> = {
  J01: {
    flowId: 'J01',
    sourcePageId: 'overview',
    targetPageId: 'calls',
    targetPath: '/logs',
    description: '概览近期异常 → 调用日志精确请求',
  },
  J02: {
    flowId: 'J02',
    sourcePageId: 'overview',
    targetPageId: 'diagnostics',
    targetPath: '/debug',
    description: '概览待核验 → 单图检测待核验精确定位',
  },
  J03: {
    flowId: 'J03',
    sourcePageId: 'monitor',
    targetPageId: 'calls',
    targetPath: '/logs',
    description: '监控已结束调用 → 调用日志按唯一调用 ID 定位',
  },
  J04: {
    flowId: 'J04',
    sourcePageId: 'accounts',
    targetPageId: 'calls',
    targetPath: '/logs',
    description: '账号查看全部请求 → 调用日志按不透明账号 ID 筛选',
  },
  J05: {
    flowId: 'J05',
    sourcePageId: 'accounts',
    targetPageId: 'operations',
    targetPath: '/task-logs',
    description: '账号作业进度查看全部 → 任务日志筛选该批次',
  },
  J06: {
    flowId: 'J06',
    sourcePageId: 'keys',
    targetPageId: 'calls',
    targetPath: '/logs',
    description: 'API 密钥查看请求 → 调用日志按稳定密钥 ID 筛选',
  },
  J07: {
    flowId: 'J07',
    sourcePageId: 'keys',
    targetPageId: 'operations',
    targetPath: '/task-logs',
    description: 'API 密钥修改历史 → 任务日志按对象类型与 ID 筛选',
  },
  J08: {
    flowId: 'J08',
    sourcePageId: 'gallery',
    targetPageId: 'calls',
    targetPath: '/logs',
    description: '图片查看来源 → 调用日志/历史执行来源定位',
  },
  J09: {
    flowId: 'J09',
    sourcePageId: 'gallery',
    targetPageId: 'storage',
    targetPath: '/storage/sync',
    description: '图片存储异常 → 存储管理同步队列同图同节点定位',
  },
  J10: {
    flowId: 'J10',
    sourcePageId: 'storage',
    targetPageId: 'operations',
    targetPath: '/task-logs',
    description: '存储手动补传批次 → 任务日志对应作业定位',
  },
  J11: {
    flowId: 'J11',
    sourcePageId: 'calls',
    targetPageId: 'gallery',
    targetPath: '/gallery',
    description: '调用结果 → 图片管理聚焦本次全部产物并可定位指定张',
  },
  J12: {
    flowId: 'J12',
    sourcePageId: 'calls',
    targetPageId: 'diagnostics',
    targetPath: '/debug',
    description: '调用待核验 → 单图检测待核验精确定位',
  },
  J13: {
    flowId: 'J13',
    sourcePageId: 'diagnostics',
    targetPageId: 'operations',
    targetPath: '/task-logs',
    description: '人工裁决历史 → 任务日志按裁决对象定位',
  },
  J14: {
    flowId: 'J14',
    sourcePageId: 'backups',
    targetPageId: 'operations',
    targetPath: '/task-logs',
    description: '备份/恢复结果 → 任务日志按操作 ID 定位',
  },
}

export type ConsoleHandoffPayload =
  | {
      readonly flowId: 'J01'
      readonly callId?: string
      readonly legacyTaskId?: string
      readonly allowBoundedRecheck?: boolean
    }
  | {
      readonly flowId: 'J02'
      readonly taskId: string
    }
  | {
      readonly flowId: 'J03'
      readonly callId: string
      readonly allowBoundedRecheck?: boolean
    }
  | {
      readonly flowId: 'J04'
      readonly accountId: string
    }
  | {
      readonly flowId: 'J05'
      readonly operationId: string
    }
  | {
      readonly flowId: 'J06'
      readonly keyId: string
    }
  | {
      readonly flowId: 'J07'
      readonly targetType: 'api_key'
      readonly targetId: string
    }
  | {
      readonly flowId: 'J08'
      readonly callId?: string
      readonly legacyTaskId?: string
      readonly sourceKind?: 'call' | 'legacy_task' | 'admin_diagnostic'
    }
  | {
      readonly flowId: 'J09'
      readonly rel?: string
      readonly nodeId?: string
      readonly taskId?: string
    }
  | {
      readonly flowId: 'J10'
      readonly operationId: string
    }
  | {
      readonly flowId: 'J11'
      readonly taskId: string
      readonly imageIndex?: number
    }
  | {
      readonly flowId: 'J12'
      readonly taskId: string
    }
  | {
      readonly flowId: 'J13'
      readonly targetType: 'pending_verification'
      readonly targetId: string
    }
  | {
      readonly flowId: 'J14'
      readonly operationId: string
    }

export interface StoredConsoleHandoff<
  F extends ConsoleHandoffFlowId = ConsoleHandoffFlowId,
> {
  readonly flowId: F
  readonly sourcePageId: ConsolePageId
  readonly targetPageId: ConsolePageId
  readonly targetPath: string
  readonly nonce: string
  readonly sessionEpoch: number
  readonly expiresAtMs: number
  readonly payload: Extract<ConsoleHandoffPayload, { flowId: F }>
}

export interface PublishConsoleHandoffOptions {
  readonly sessionEpoch?: number
  readonly ttlMs?: number
  readonly nowMs?: number
  readonly registry?: ConsoleNavRegistry
  /** 若为 true（如测试夹具），允许向尚未开放的目标流发布交接；生产默认 false，阻断死跳转。 */
  readonly allowPendingTarget?: boolean
}

export interface ConsumeConsoleHandoffOptions {
  readonly sessionEpoch?: number
  readonly nowMs?: number
  readonly expectedNonce?: string
}

export type ConsoleSessionEpochReader = () => number

const DEFAULT_EPOCH_READER: ConsoleSessionEpochReader = () => 0

let sessionEpochReader: ConsoleSessionEpochReader = DEFAULT_EPOCH_READER
let activeConsoleHandoff: StoredConsoleHandoff | null = null
let nonceCounter = 0

function readCurrentEpoch(): number {
  try {
    const val = sessionEpochReader()
    return typeof val === 'number' && Number.isInteger(val) ? val : 0
  } catch {
    return 0
  }
}

function generateNonce(): string {
  nonceCounter += 1
  if (
    typeof crypto !== 'undefined' &&
    typeof crypto.randomUUID === 'function'
  ) {
    return crypto.randomUUID()
  }
  return `hn_${Date.now().toString(36)}_${nonceCounter.toString(36)}`
}

export function isSafeHandoffIdentifier(value: unknown): value is string {
  if (typeof value !== 'string') return false
  const trimmed = value.trim()
  if (!trimmed || trimmed !== value) return false
  if (trimmed === '.' || trimmed === '..' || trimmed.includes('..')) {
    return false
  }
  // 拒绝明显凭据/邮箱直传（J04/J07 严禁传邮箱或密钥明文）
  if (trimmed.includes('@')) return false
  if (/^(?:eyJ[A-Za-z0-9_-]{8,}|jm_live_|sk-|rt_|sess_|Bearer\s)/i.test(trimmed)) {
    return false
  }
  return SAFE_HANDOFF_ID_RE.test(trimmed)
}

export function normalizeSafeHandoffId(value: unknown): string {
  if (typeof value !== 'string') return ''
  const trimmed = value.trim()
  return isSafeHandoffIdentifier(trimmed) ? trimmed : ''
}

function normalizeSafeRelPath(value: unknown): string {
  if (typeof value !== 'string') return ''
  const trimmed = value.trim()
  if (
    !trimmed ||
    trimmed.startsWith('/') ||
    trimmed.endsWith('/') ||
    trimmed.includes('//') ||
    trimmed.includes('..') ||
    trimmed.includes('\\')
  ) {
    return ''
  }
  if (!SAFE_REL_PATH_RE.test(trimmed)) return ''
  const segments = trimmed.split('/')
  if (segments.some((seg) => !seg || seg === '.' || seg === '..')) {
    return ''
  }
  return trimmed
}

function sanitizeHandoffPayload(
  raw: ConsoleHandoffPayload,
): ConsoleHandoffPayload | null {
  if (!raw || typeof raw !== 'object') return null

  switch (raw.flowId) {
    case 'J01': {
      const callId = normalizeSafeHandoffId(raw.callId)
      const legacyTaskId = normalizeSafeHandoffId(raw.legacyTaskId)
      if (!callId && !legacyTaskId) return null
      return {
        flowId: 'J01',
        ...(callId ? { callId } : {}),
        ...(legacyTaskId ? { legacyTaskId } : {}),
        ...(callId && raw.allowBoundedRecheck !== undefined
          ? { allowBoundedRecheck: raw.allowBoundedRecheck !== false }
          : {}),
      }
    }
    case 'J02': {
      const taskId = normalizeSafeHandoffId(raw.taskId)
      return taskId ? { flowId: 'J02', taskId } : null
    }
    case 'J03': {
      const callId = normalizeSafeHandoffId(raw.callId)
      if (!callId) return null
      return {
        flowId: 'J03',
        callId,
        allowBoundedRecheck: raw.allowBoundedRecheck !== false,
      }
    }
    case 'J04': {
      const accountId = normalizeSafeHandoffId(raw.accountId)
      return accountId ? { flowId: 'J04', accountId } : null
    }
    case 'J05': {
      const operationId = normalizeSafeHandoffId(raw.operationId)
      return operationId ? { flowId: 'J05', operationId } : null
    }
    case 'J06': {
      const keyId = normalizeSafeHandoffId(raw.keyId)
      return keyId ? { flowId: 'J06', keyId } : null
    }
    case 'J07': {
      const targetId = normalizeSafeHandoffId(raw.targetId)
      return targetId
        ? { flowId: 'J07', targetType: 'api_key', targetId }
        : null
    }
    case 'J08': {
      const callId = normalizeSafeHandoffId(raw.callId)
      const legacyTaskId = normalizeSafeHandoffId(raw.legacyTaskId)
      if (!callId && !legacyTaskId) return null
      const sourceKind =
        raw.sourceKind === 'call' ||
        raw.sourceKind === 'legacy_task' ||
        raw.sourceKind === 'admin_diagnostic'
          ? raw.sourceKind
          : undefined
      return {
        flowId: 'J08',
        ...(callId ? { callId } : {}),
        ...(legacyTaskId ? { legacyTaskId } : {}),
        ...(sourceKind ? { sourceKind } : {}),
      }
    }
    case 'J09': {
      const rel = normalizeSafeRelPath(raw.rel)
      const nodeId = normalizeSafeHandoffId(raw.nodeId)
      const taskId = normalizeSafeHandoffId(raw.taskId)
      if (!rel && !nodeId && !taskId) return null
      return {
        flowId: 'J09',
        ...(rel ? { rel } : {}),
        ...(nodeId ? { nodeId } : {}),
        ...(taskId ? { taskId } : {}),
      }
    }
    case 'J10': {
      const operationId = normalizeSafeHandoffId(raw.operationId)
      return operationId ? { flowId: 'J10', operationId } : null
    }
    case 'J11': {
      const taskId = normalizeSafeHandoffId(raw.taskId)
      if (!taskId) return null
      const rawIdx = raw.imageIndex
      const validIdx =
        typeof rawIdx === 'number' && Number.isInteger(rawIdx) && rawIdx >= 0
      return validIdx
        ? { flowId: 'J11', taskId, imageIndex: rawIdx }
        : { flowId: 'J11', taskId }
    }
    case 'J12': {
      const taskId = normalizeSafeHandoffId(raw.taskId)
      return taskId ? { flowId: 'J12', taskId } : null
    }
    case 'J13': {
      const targetId = normalizeSafeHandoffId(raw.targetId)
      return targetId
        ? { flowId: 'J13', targetType: 'pending_verification', targetId }
        : null
    }
    case 'J14': {
      const operationId = normalizeSafeHandoffId(raw.operationId)
      return operationId ? { flowId: 'J14', operationId } : null
    }
    default:
      return null
  }
}

/** 注册会话代次读取器（由 router 与 authService 同步绑定）。 */
export function setConsoleHandoffSessionEpochReader(
  reader: ConsoleSessionEpochReader | null,
): void {
  sessionEpochReader = reader ?? DEFAULT_EPOCH_READER
}

/** 判断某条跨页目标在当前注册表中是否已开放（未开放时隐藏入口，杜绝死链）。 */
export function canTriggerConsoleHandoff(
  flowId: ConsoleHandoffFlowId,
  registry: ConsoleNavRegistry = ACTIVE_CONSOLE_NAV_REGISTRY,
): boolean {
  const meta = CONSOLE_HANDOFF_FLOWS[flowId]
  if (!meta) return false
  return isPageAvailable(meta.targetPageId, registry)
}

/**
 * 发布单次内存交接（带唯一 nonce、sessionEpoch 与短 TTL）。
 * 若目标未开放（且未显式 `allowPendingTarget`）或载荷非法，清空旧槽并返回 `null`。
 */
export function publishConsoleHandoff<P extends ConsoleHandoffPayload>(
  payload: P,
  options?: PublishConsoleHandoffOptions,
): StoredConsoleHandoff<P['flowId']> | null {
  const meta = payload ? CONSOLE_HANDOFF_FLOWS[payload.flowId] : undefined
  if (!meta) {
    activeConsoleHandoff = null
    return null
  }

  const registry = options?.registry ?? ACTIVE_CONSOLE_NAV_REGISTRY
  if (!options?.allowPendingTarget && !canTriggerConsoleHandoff(meta.flowId, registry)) {
    activeConsoleHandoff = null
    return null
  }

  const cleanPayload = sanitizeHandoffPayload(payload)
  if (!cleanPayload) {
    activeConsoleHandoff = null
    return null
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
      ? Math.min(truncatedTtl, MAX_CONSOLE_HANDOFF_TTL_MS)
      : DEFAULT_CONSOLE_HANDOFF_TTL_MS

  const epoch =
    typeof options?.sessionEpoch === 'number' &&
    Number.isInteger(options.sessionEpoch)
      ? options.sessionEpoch
      : readCurrentEpoch()

  const stored: StoredConsoleHandoff<P['flowId']> = {
    flowId: meta.flowId as P['flowId'],
    sourcePageId: meta.sourcePageId,
    targetPageId: meta.targetPageId,
    targetPath: meta.targetPath,
    nonce: generateNonce(),
    sessionEpoch: epoch,
    expiresAtMs: now + ttlMs,
    payload: cleanPayload as Extract<ConsoleHandoffPayload, { flowId: P['flowId'] }>,
  }

  activeConsoleHandoff = stored
  return { ...stored, payload: { ...stored.payload } }
}

/**
 * 按允许接收的 flowId 集合一次性消费当前交接：
 * - 会话换代或超时立即焚毁并返回 `null`；
 * - 命中预期 flowId（及可选 nonce）后立即焚毁并返回副本；
 * - flowId 不匹配返回 `null` 且不提前销毁（由路由切换守卫决定是否清理）。
 */
export function consumeConsoleHandoff<F extends ConsoleHandoffFlowId>(
  acceptedFlows: readonly F[],
  options?: ConsumeConsoleHandoffOptions,
): StoredConsoleHandoff<F> | null {
  if (!activeConsoleHandoff) return null

  const now =
    typeof options?.nowMs === 'number' && Number.isFinite(options.nowMs)
      ? options.nowMs
      : Date.now()
  const epoch =
    typeof options?.sessionEpoch === 'number' &&
    Number.isInteger(options.sessionEpoch)
      ? options.sessionEpoch
      : readCurrentEpoch()

  if (
    now > activeConsoleHandoff.expiresAtMs ||
    activeConsoleHandoff.sessionEpoch !== epoch
  ) {
    activeConsoleHandoff = null
    return null
  }

  if (
    !(acceptedFlows as readonly ConsoleHandoffFlowId[]).includes(
      activeConsoleHandoff.flowId,
    )
  ) {
    return null
  }

  if (
    options?.expectedNonce !== undefined &&
    activeConsoleHandoff.nonce !== options.expectedNonce
  ) {
    return null
  }

  const consumed = {
    ...activeConsoleHandoff,
    payload: { ...activeConsoleHandoff.payload },
  } as StoredConsoleHandoff<F>
  activeConsoleHandoff = null
  return consumed
}

export function clearConsoleHandoff(): void {
  activeConsoleHandoff = null
}

export function peekConsoleHandoffTargetPath(): string | null {
  return activeConsoleHandoff ? activeConsoleHandoff.targetPath : null
}

export function clearConsoleHandoffIfNotTargeting(
  pathname: string | null | undefined,
): void {
  if (!activeConsoleHandoff) return
  const normalized = normalizeLookupPath(pathname ?? '')
  if (!normalized || normalized !== activeConsoleHandoff.targetPath) {
    activeConsoleHandoff = null
  }
}

// ---------------------------------------------------------------------------
// 同会话按路由返回上下文快照（筛选、分页、滚动锚点、焦点；绝不恢复过期勾选或写确认弹层）
// ---------------------------------------------------------------------------

export type SafeFilterPrimitive = string | number | boolean | null

export interface ConsoleReturnSnapshot {
  readonly routeKey: string
  readonly sessionEpoch: number
  readonly savedAtMs: number
  readonly expiresAtMs: number
  readonly filters: Readonly<Record<string, SafeFilterPrimitive>>
  readonly page?: number
  readonly pageSize?: number
  readonly scrollTop: number
  readonly scrollContainerSelector?: string
  readonly scrollAnchorId?: string
  readonly focusTargetId?: string
}

export interface SaveReturnSnapshotInput {
  readonly filters?: Readonly<Record<string, unknown>>
  readonly page?: number
  readonly pageSize?: number
  readonly scrollTop?: number
  readonly scrollContainerSelector?: string
  readonly scrollAnchorId?: string
  readonly focusTargetId?: string
}

export interface SaveReturnSnapshotOptions {
  readonly sessionEpoch?: number
  readonly ttlMs?: number
  readonly nowMs?: number
}

const PROTOTYPE_POLLUTION_KEYS = new Set([
  '__proto__',
  'constructor',
  'prototype',
])

const FORBIDDEN_FILTER_KEY_ROOT_RE =
  /(?:selected|selection|checked|confirm|dialog|modal|password|passphrase|token|secret|cookie|auth|csrf|prompt|credential|apikey|email|proxy)/i

const FORBIDDEN_FILTER_VALUE_RE =
  /(?:@|^[A-Za-z][A-Za-z0-9+.-]*:\/\/[^/\s@]*:[^/\s@]*@|^(?:eyJ[A-Za-z0-9_-]{8,}|jm_live_|sk-|rt_|rtok_|sess_|Bearer\s|Basic\s|Cookie:|__Host-|__Secure-))/i

const ALLOWED_SCROLL_CONTAINER_SELECTORS = new Set([
  '[data-slot="app-canvas"]',
  '[data-slot="table-scroll"]',
  '.console-scroll',
])

const SAFE_FOCUS_TARGET_ID_RE = /^[A-Za-z0-9_.:-]{1,128}$/

const returnSnapshots = new Map<string, ConsoleReturnSnapshot>()
const activeReturnDomRestoreRoutes = new Set<string>()

function sanitizeReturnFilters(
  raw: Readonly<Record<string, unknown>> | undefined,
): Record<string, SafeFilterPrimitive> {
  if (!raw || typeof raw !== 'object') return {}
  const clean: Record<string, SafeFilterPrimitive> = {}
  for (const [key, val] of Object.entries(raw)) {
    if (PROTOTYPE_POLLUTION_KEYS.has(key)) continue
    const collapsedKey = key.toLowerCase().replace(/[^a-z0-9]/g, '')
    if (!collapsedKey || FORBIDDEN_FILTER_KEY_ROOT_RE.test(collapsedKey)) {
      continue
    }
    if (
      val === null ||
      typeof val === 'boolean' ||
      (typeof val === 'number' && Number.isFinite(val))
    ) {
      clean[key] = val
    } else if (typeof val === 'string' && val.length <= 128) {
      if (!FORBIDDEN_FILTER_VALUE_RE.test(val.trim())) {
        clean[key] = val
      }
    }
  }
  return clean
}

function normalizeRouteKey(routeKey: string): string {
  return normalizeLookupPath(routeKey)
}

/**
 * 保存来源路由的同会话返回上下文（筛选、分页、滚动锚点、焦点）。
 * 显式剔除 `selectedIds`、确认弹窗状态与敏感凭据键。
 */
export function saveConsoleReturnSnapshot(
  routeKey: string,
  input: SaveReturnSnapshotInput,
  options?: SaveReturnSnapshotOptions,
): ConsoleReturnSnapshot | null {
  const normalizedKey = normalizeRouteKey(routeKey)
  if (!normalizedKey) return null

  const now =
    typeof options?.nowMs === 'number' && Number.isFinite(options.nowMs)
      ? options.nowMs
      : Date.now()
  const rawTtl = options?.ttlMs
  const ttlMs =
    typeof rawTtl === 'number' && Number.isFinite(rawTtl) && rawTtl > 0
      ? Math.min(Math.trunc(rawTtl), DEFAULT_RETURN_SNAPSHOT_TTL_MS)
      : DEFAULT_RETURN_SNAPSHOT_TTL_MS
  const epoch =
    typeof options?.sessionEpoch === 'number' &&
    Number.isInteger(options.sessionEpoch)
      ? options.sessionEpoch
      : readCurrentEpoch()

  const scrollTop =
    typeof input.scrollTop === 'number' &&
    Number.isFinite(input.scrollTop) &&
    input.scrollTop >= 0
      ? Math.round(input.scrollTop)
      : 0

  const page =
    typeof input.page === 'number' &&
    Number.isSafeInteger(input.page) &&
    input.page >= 1
      ? input.page
      : undefined
  const pageSize =
    typeof input.pageSize === 'number' &&
    Number.isSafeInteger(input.pageSize) &&
    input.pageSize >= 1
      ? input.pageSize
      : undefined

  const scrollContainerSelector =
    input.scrollContainerSelector &&
    ALLOWED_SCROLL_CONTAINER_SELECTORS.has(input.scrollContainerSelector)
      ? input.scrollContainerSelector
      : undefined
  const scrollAnchorId =
    typeof input.scrollAnchorId === 'string' &&
    SAFE_FOCUS_TARGET_ID_RE.test(input.scrollAnchorId)
      ? input.scrollAnchorId
      : undefined
  const focusTargetId =
    typeof input.focusTargetId === 'string' &&
    SAFE_FOCUS_TARGET_ID_RE.test(input.focusTargetId)
      ? input.focusTargetId
      : undefined

  const snapshot: ConsoleReturnSnapshot = {
    routeKey: normalizedKey,
    sessionEpoch: epoch,
    savedAtMs: now,
    expiresAtMs: now + ttlMs,
    filters: sanitizeReturnFilters(input.filters),
    ...(page !== undefined ? { page } : {}),
    ...(pageSize !== undefined ? { pageSize } : {}),
    scrollTop,
    ...(scrollContainerSelector ? { scrollContainerSelector } : {}),
    ...(scrollAnchorId ? { scrollAnchorId } : {}),
    ...(focusTargetId ? { focusTargetId } : {}),
  }

  // 有界淘汰最旧快照，避免长期驻留泄漏
  if (returnSnapshots.has(normalizedKey)) {
    returnSnapshots.delete(normalizedKey)
  } else if (returnSnapshots.size >= MAX_RETURN_SNAPSHOT_ENTRIES) {
    const oldestKey = returnSnapshots.keys().next().value
    if (oldestKey !== undefined) {
      returnSnapshots.delete(oldestKey)
    }
  }
  returnSnapshots.set(normalizedKey, snapshot)
  return { ...snapshot, filters: { ...snapshot.filters } }
}

/**
 * 查看是否存在同会话未过期的返回快照（不消费，供 `PageCanvas` 避免抢先清零滚动位）。
 */
export function hasPendingReturnSnapshot(
  routeKey: string,
  options?: { sessionEpoch?: number; nowMs?: number },
): boolean {
  const normalizedKey = normalizeRouteKey(routeKey)
  if (!normalizedKey) return false
  if (activeReturnDomRestoreRoutes.has(normalizedKey)) return true
  const entry = returnSnapshots.get(normalizedKey)
  if (!entry) return false
  const now =
    typeof options?.nowMs === 'number' && Number.isFinite(options.nowMs)
      ? options.nowMs
      : Date.now()
  const epoch =
    typeof options?.sessionEpoch === 'number' &&
    Number.isInteger(options.sessionEpoch)
      ? options.sessionEpoch
      : readCurrentEpoch()
  if (now > entry.expiresAtMs || entry.sessionEpoch !== epoch) {
    returnSnapshots.delete(normalizedKey)
    return false
  }
  return true
}

/**
 * 一次性消费来源路由的返回快照；跨会话或已过期立即销毁并返回 `null`。
 */
export function consumeConsoleReturnSnapshot(
  routeKey: string,
  options?: { sessionEpoch?: number; nowMs?: number },
): ConsoleReturnSnapshot | null {
  const normalizedKey = normalizeRouteKey(routeKey)
  if (!normalizedKey) return null
  const entry = returnSnapshots.get(normalizedKey)
  if (!entry) return null
  returnSnapshots.delete(normalizedKey)

  const now =
    typeof options?.nowMs === 'number' && Number.isFinite(options.nowMs)
      ? options.nowMs
      : Date.now()
  const epoch =
    typeof options?.sessionEpoch === 'number' &&
    Number.isInteger(options.sessionEpoch)
      ? options.sessionEpoch
      : readCurrentEpoch()

  if (now > entry.expiresAtMs || entry.sessionEpoch !== epoch) {
    return null
  }
  return { ...entry, filters: { ...entry.filters } }
}

export function clearAllConsoleReturnSnapshots(): void {
  returnSnapshots.clear()
  activeReturnDomRestoreRoutes.clear()
}

/**
 * 统一清空全部内存交接与返回快照（登出、401 失效、改密、备份恢复后调用）。
 */
export function clearAllConsoleHandoffsAndReturnState(): void {
  activeConsoleHandoff = null
  returnSnapshots.clear()
  activeReturnDomRestoreRoutes.clear()
}

/**
 * 将返回快照中的滚动位与焦点恢复到当前 DOM：
 * - 优先聚焦原触发元素（按 `id` 或 `data-return-focus-id` 精确匹配，不构造任意 CSS 注入选择器）；
 * - 聚焦后验证 `document.activeElement === targetEl`（覆盖禁用/隐藏/不可聚焦元素）；
 * - 若原目标已消失或不可聚焦，安全回焦 `#console-page-heading`，避免焦点丢失。
 */
export function applyConsoleReturnDomRestore(
  snapshot: Pick<
    ConsoleReturnSnapshot,
    'scrollTop' | 'scrollContainerSelector' | 'scrollAnchorId' | 'focusTargetId'
  >,
): { scrollRestored: boolean; focusRestoredTo: 'target' | 'heading' | 'none' } {
  if (typeof document === 'undefined') {
    return { scrollRestored: false, focusRestoredTo: 'none' }
  }

  let scrollRestored = false
  if (snapshot.scrollAnchorId) {
    const anchorEl = document.getElementById(snapshot.scrollAnchorId)
    if (anchorEl && typeof anchorEl.scrollIntoView === 'function') {
      anchorEl.scrollIntoView({ block: 'center' })
      scrollRestored = true
    }
  }

  if (!scrollRestored && snapshot.scrollTop >= 0) {
    const selector =
      snapshot.scrollContainerSelector &&
      ALLOWED_SCROLL_CONTAINER_SELECTORS.has(snapshot.scrollContainerSelector)
        ? snapshot.scrollContainerSelector
        : '[data-slot="app-canvas"]'
    const container = document.querySelector<HTMLElement>(selector)
    if (container) {
      container.scrollTop = snapshot.scrollTop
      scrollRestored = true
    }
  }

  let focusRestoredTo: 'target' | 'heading' | 'none' = 'none'
  if (snapshot.focusTargetId) {
    const byId = document.getElementById(snapshot.focusTargetId)
    let targetEl: HTMLElement | null = byId
    if (!targetEl) {
      const candidates = document.querySelectorAll<HTMLElement>(
        '[data-return-focus-id]',
      )
      for (const node of candidates) {
        if (node.getAttribute('data-return-focus-id') === snapshot.focusTargetId) {
          targetEl = node
          break
        }
      }
    }
    const isTargetDisabled = Boolean(
      targetEl &&
        'disabled' in targetEl &&
        (targetEl as HTMLButtonElement).disabled,
    )
    if (targetEl && !isTargetDisabled && typeof targetEl.focus === 'function') {
      targetEl.focus({ preventScroll: true })
      if (document.activeElement === targetEl) {
        focusRestoredTo = 'target'
      }
    }
    if (focusRestoredTo !== 'target') {
      const heading = document.getElementById('console-page-heading')
      if (heading && typeof heading.focus === 'function') {
        heading.focus({ preventScroll: true })
        focusRestoredTo = 'heading'
      }
    }
  }

  return { scrollRestored, focusRestoredTo }
}

/**
 * 供业务列表/看板页面复用的同会话返回恢复 Hook（兼容 React `<StrictMode>` 与两阶段恢复）：
 * - 阶段 1（状态恢复）：通过 `cancelled` 标记在微任务中幂等消费快照，避免 `<StrictMode>` 首轮模拟卸载导致快照丢失或被 `PageCanvas` 抢先清零；
 * - 阶段 2（DOM 恢复）：等待目标筛选与分页数据完成渲染（`domReady ?? ready` 为 `true`）后，再恢复滚动位与焦点，确保第 2 页行元素已挂载到 DOM。
 */
export function useConsoleReturnRestore(
  routeKey: string,
  options: {
    readonly sessionEpoch: number
    /** 路由是否允许开始消费返回快照（例如会话已鉴权） */
    readonly ready: boolean
    /** 阶段 2 DOM（分页行/滚动容器）是否已渲染完成；省略时跟随 `ready` */
    readonly domReady?: boolean
    readonly onRestoreSnapshot?: (snapshot: ConsoleReturnSnapshot) => void
  },
): void {
  const normalizedKey = normalizeRouteKey(routeKey)
  const onRestoreRef = React.useRef(options.onRestoreSnapshot)
  const [pendingDomSnapshot, setPendingDomSnapshot] =
    React.useState<ConsoleReturnSnapshot | null>(null)
  const domReady = options.domReady ?? options.ready

  React.useLayoutEffect(() => {
    onRestoreRef.current = options.onRestoreSnapshot
  }, [options.onRestoreSnapshot])

  // 阶段 1：StrictMode 安全的微任务幂等消费，同时保持 restore 标志阻止 PageCanvas 抢先归零
  React.useEffect(() => {
    if (!options.ready || !normalizedKey) return
    if (
      !hasPendingReturnSnapshot(normalizedKey, {
        sessionEpoch: options.sessionEpoch,
      })
    ) {
      return
    }
    let cancelled = false
    activeReturnDomRestoreRoutes.add(normalizedKey)
    void Promise.resolve().then(() => {
      if (cancelled) return
      const snapshot = consumeConsoleReturnSnapshot(normalizedKey, {
        sessionEpoch: options.sessionEpoch,
      })
      if (!snapshot) {
        activeReturnDomRestoreRoutes.delete(normalizedKey)
        return
      }
      onRestoreRef.current?.(snapshot)
      setPendingDomSnapshot(snapshot)
    })
    return () => {
      cancelled = true
    }
  }, [normalizedKey, options.ready, options.sessionEpoch])

  const activeDomSnapshot =
    pendingDomSnapshot &&
    pendingDomSnapshot.sessionEpoch === options.sessionEpoch
      ? pendingDomSnapshot
      : null

  // 阶段 2：等待筛选/分页新数据提交渲染后再执行 DOM 滚动与焦点恢复
  React.useEffect(() => {
    if (!activeDomSnapshot || !domReady || !normalizedKey) {
      if (
        pendingDomSnapshot &&
        pendingDomSnapshot.sessionEpoch !== options.sessionEpoch &&
        normalizedKey
      ) {
        activeReturnDomRestoreRoutes.delete(normalizedKey)
      }
      return
    }
    let cancelled = false
    const runRestore = () => {
      if (cancelled) return
      applyConsoleReturnDomRestore(activeDomSnapshot)
      activeReturnDomRestoreRoutes.delete(normalizedKey)
      setPendingDomSnapshot(null)
    }
    if (
      typeof window !== 'undefined' &&
      typeof window.requestAnimationFrame === 'function'
    ) {
      const rafId = window.requestAnimationFrame(runRestore)
      return () => {
        cancelled = true
        window.cancelAnimationFrame(rafId)
      }
    }
    const timerId = globalThis.setTimeout(runRestore, 0)
    return () => {
      cancelled = true
      globalThis.clearTimeout(timerId)
    }
  }, [
    activeDomSnapshot,
    domReady,
    normalizedKey,
    options.sessionEpoch,
    pendingDomSnapshot,
  ])
}

onForcedNavigationBypass(() => {
  clearAllConsoleHandoffsAndReturnState()
})

if (
  typeof window !== 'undefined' &&
  typeof window.addEventListener === 'function'
) {
  window.addEventListener('pagehide', clearAllConsoleHandoffsAndReturnState)
}

import { redirect, type useNavigate } from '@tanstack/react-router'
import { revokeAllActivePrivateMediaUrls } from '@/api/mediaBinary'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { clearAllConsoleHandoffsAndReturnState } from '@/lib/consoleHandoff'
import { clearOpsHandoff } from '@/lib/opsHandoff'
import {
  resolveConsoleNavDestination,
  type TrustedRouterDestination,
} from '@/lib/routes'
import type { ConsoleNavPath } from './ConsoleShell'

type ConsoleNavigateFn = ReturnType<typeof useNavigate>

export const PENDING_LOGS_SUB_TAB_TTL_MS = 15_000
const PENDING_LOGS_TARGET_PATH = '/logs'

export type PendingLogsSessionEpochReader = () => number

interface StoredPendingLogsSubTab {
  readonly subTab: 'system' | 'runtime'
  readonly sessionEpoch: number
  readonly expiresAtMs: number
}

export interface LegacyTasksRedirectNotice {
  readonly unmappedParams: readonly string[]
  readonly normalizedNotes: readonly string[]
  readonly strippedSensitiveCount: number
}

interface StoredLegacyTasksRedirectNotice {
  readonly notice: LegacyTasksRedirectNotice
  readonly sessionEpoch: number
  readonly expiresAtMs: number
}

const DEFAULT_PENDING_LOGS_EPOCH_READER: PendingLogsSessionEpochReader = () => 0

/**
 * 内存瞬态子页签交接：仅用于从 `/logs/tasks` 切至 `/logs` 下的「运行日志」时一次性生效，
 * 绑定 `sessionEpoch` 与短 TTL（15s），严禁将运行日志参数写入页面 URL 或任何持久化存储。
 */
let pendingLogsSubTab: StoredPendingLogsSubTab | null = null
let pendingLegacyTasksRedirectNotice: StoredLegacyTasksRedirectNotice | null =
  null
let pendingLogsSessionEpochReader: PendingLogsSessionEpochReader =
  DEFAULT_PENDING_LOGS_EPOCH_READER

function readCurrentPendingLogsSessionEpoch(): number {
  try {
    const epoch = pendingLogsSessionEpochReader()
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
export function setPendingLogsSubTabSessionEpochReader(
  reader: PendingLogsSessionEpochReader | null,
): void {
  pendingLogsSessionEpochReader = reader ?? DEFAULT_PENDING_LOGS_EPOCH_READER
}

export function setPendingLogsSubTab(
  subTab: 'system' | 'runtime' | null,
  sessionEpoch?: number,
): void {
  if (!subTab) {
    pendingLogsSubTab = null
    return
  }
  const resolvedEpoch =
    typeof sessionEpoch === 'number' && Number.isInteger(sessionEpoch)
      ? sessionEpoch
      : readCurrentPendingLogsSessionEpoch()
  pendingLogsSubTab = {
    subTab,
    sessionEpoch: resolvedEpoch,
    expiresAtMs: Date.now() + PENDING_LOGS_SUB_TAB_TTL_MS,
  }
}

export function consumePendingLogsSubTab(
  currentEpoch?: number,
): 'system' | 'runtime' | undefined {
  const entry = pendingLogsSubTab
  if (!entry) return undefined
  const resolvedEpoch =
    typeof currentEpoch === 'number' && Number.isInteger(currentEpoch)
      ? currentEpoch
      : readCurrentPendingLogsSessionEpoch()
  // 一次性消费：无论过期、会话换代还是命中，均立即清除内存槽
  pendingLogsSubTab = null
  if (Date.now() > entry.expiresAtMs || entry.sessionEpoch !== resolvedEpoch) {
    return undefined
  }
  return entry.subTab
}

/**
 * 若导航目标路径不是 `/logs`，立即清除挂起的运行日志瞬态子页签与旧 `/logs/tasks` 迁移提示。
 */
export function clearPendingLogsSubTabIfNotTargeting(
  pathname: string | null | undefined,
): void {
  const normalized = normalizeRoutePath(pathname)
  if (pendingLogsSubTab && normalized !== PENDING_LOGS_TARGET_PATH) {
    pendingLogsSubTab = null
  }
  if (
    pendingLegacyTasksRedirectNotice &&
    normalized !== PENDING_LOGS_TARGET_PATH &&
    normalized !== '/logs/tasks'
  ) {
    pendingLegacyTasksRedirectNotice = null
  }
}

/**
 * 写入一次性的旧 `/logs/tasks` → `/logs` 兼容重定向参数归一化提示（仅驻留内存，绝不携带敏感值）。
 */
export function setLegacyTasksRedirectNotice(
  notice: LegacyTasksRedirectNotice | null,
  sessionEpoch?: number,
): void {
  if (!notice) {
    pendingLegacyTasksRedirectNotice = null
    return
  }
  const resolvedEpoch =
    typeof sessionEpoch === 'number' && Number.isInteger(sessionEpoch)
      ? sessionEpoch
      : readCurrentPendingLogsSessionEpoch()
  pendingLegacyTasksRedirectNotice = {
    notice: {
      unmappedParams: [...notice.unmappedParams],
      normalizedNotes: [...notice.normalizedNotes],
      strippedSensitiveCount: Math.max(
        0,
        Math.trunc(notice.strippedSensitiveCount),
      ),
    },
    sessionEpoch: resolvedEpoch,
    expiresAtMs: Date.now() + PENDING_LOGS_SUB_TAB_TTL_MS,
  }
}

/**
 * 一次性消费旧 `/logs/tasks` 兼容重定向提示（绑定 sessionEpoch 与 15s TTL）。
 */
export function consumeLegacyTasksRedirectNotice(
  currentEpoch?: number,
): LegacyTasksRedirectNotice | null {
  const entry = pendingLegacyTasksRedirectNotice
  if (!entry) return null
  const resolvedEpoch =
    typeof currentEpoch === 'number' && Number.isInteger(currentEpoch)
      ? currentEpoch
      : readCurrentPendingLogsSessionEpoch()
  pendingLegacyTasksRedirectNotice = null
  if (Date.now() > entry.expiresAtMs || entry.sessionEpoch !== resolvedEpoch) {
    return null
  }
  return entry.notice
}

// 订阅全局强制导航旁路（401 / 退出 / 改密）与浏览器 pagehide，自动清空瞬态子页签与重定向提示
onForcedNavigationBypass(() => {
  pendingLogsSubTab = null
  pendingLegacyTasksRedirectNotice = null
})

if (typeof window !== 'undefined') {
  window.addEventListener('pagehide', () => {
    pendingLogsSubTab = null
    pendingLegacyTasksRedirectNotice = null
  })
}

/**
 * 将已通过白名单校验的可信业务目标分发到强类型 TanStack Router 导航。
 */
export async function navigateToTrustedDestination(
  navigate: ConsoleNavigateFn,
  dest: TrustedRouterDestination,
  replace = false,
): Promise<void> {
  switch (dest.to) {
    case '/monitor':
      await navigate({ to: '/monitor', replace })
      return
    case '/accounts':
      await navigate({ to: '/accounts', search: dest.search, replace })
      return
    case '/keys':
      await navigate({ to: '/keys', search: dest.search, replace })
      return
    case '/proxy':
      await navigate({ to: '/proxy', replace })
      return
    case '/logs':
      await navigate({ to: '/logs', search: dest.search, replace })
      return
    case '/logs/tasks':
      await navigate({ to: '/logs/tasks', search: dest.search, replace })
      return
    case '/task-logs':
      await navigate({ to: '/task-logs', search: dest.search, replace })
      return
    case '/gallery':
      await navigate({ to: '/gallery', search: dest.search, replace })
      return
    case '/storage':
      await navigate({ to: '/storage', replace })
      return
    case '/storage/sync':
      await navigate({ to: '/storage/sync', search: dest.search, replace })
      return
    case '/storage/maintenance':
      await navigate({ to: '/storage/maintenance', replace })
      return
    case '/debug':
      await navigate({ to: '/debug', replace })
      return
    case '/settings/basic':
      await navigate({ to: '/settings/basic', replace })
      return
    case '/settings/channels/chatgpt':
      await navigate({ to: '/settings/channels/chatgpt', replace })
      return
    case '/settings/channels/vivify':
      await navigate({ to: '/settings/channels/vivify', replace })
      return
    case '/settings/channels/igly':
      await navigate({ to: '/settings/channels/igly', replace })
      return
    case '/settings/api-docs':
      await navigate({ to: '/settings/api-docs', replace })
      return
    case '/settings/image-errors':
      await navigate({ to: '/settings/image-errors', replace })
      return
    case '/settings/security':
      await navigate({ to: '/settings/security', replace })
      return
    case '/backups':
      await navigate({ to: '/backups', replace })
      return
    case '/docs':
      await navigate({ to: '/docs', replace })
      return
    default:
      await navigate({ to: '/', replace })
  }
}

/**
 * 在 `beforeLoad` 中抛出强类型可信重定向（供 `/login` 复用）。
 */
export function throwTrustedRedirect(dest: TrustedRouterDestination): never {
  switch (dest.to) {
    case '/monitor':
      throw redirect({ to: '/monitor', replace: true })
    case '/accounts':
      throw redirect({ to: '/accounts', search: dest.search, replace: true })
    case '/keys':
      throw redirect({ to: '/keys', search: dest.search, replace: true })
    case '/proxy':
      throw redirect({ to: '/proxy', replace: true })
    case '/logs':
      throw redirect({ to: '/logs', search: dest.search, replace: true })
    case '/logs/tasks':
      throw redirect({ to: '/logs/tasks', search: dest.search, replace: true })
    case '/task-logs':
      throw redirect({ to: '/task-logs', search: dest.search, replace: true })
    case '/gallery':
      throw redirect({ to: '/gallery', search: dest.search, replace: true })
    case '/storage':
      throw redirect({ to: '/storage', replace: true })
    case '/storage/sync':
      throw redirect({ to: '/storage/sync', search: dest.search, replace: true })
    case '/storage/maintenance':
      throw redirect({ to: '/storage/maintenance', replace: true })
    case '/debug':
      throw redirect({ to: '/debug', replace: true })
    case '/settings/basic':
      throw redirect({ to: '/settings/basic', replace: true })
    case '/settings/channels/chatgpt':
      throw redirect({ to: '/settings/channels/chatgpt', replace: true })
    case '/settings/channels/vivify':
      throw redirect({ to: '/settings/channels/vivify', replace: true })
    case '/settings/channels/igly':
      throw redirect({ to: '/settings/channels/igly', replace: true })
    case '/settings/api-docs':
      throw redirect({ to: '/settings/api-docs', replace: true })
    case '/settings/image-errors':
      throw redirect({ to: '/settings/image-errors', replace: true })
    case '/settings/security':
      throw redirect({ to: '/settings/security', replace: true })
    case '/backups':
      throw redirect({ to: '/backups', replace: true })
    case '/docs':
      throw redirect({ to: '/docs', replace: true })
    default:
      throw redirect({ to: '/', replace: true })
  }
}

/**
 * 控制台主导航点击统一分发器（同步清空运行日志瞬态页签）。
 */
export function navigateFromConsoleNav(
  navigate: ConsoleNavigateFn,
  to: ConsoleNavPath,
): void {
  pendingLogsSubTab = null
  const dest = resolveConsoleNavDestination(to)
  void navigateToTrustedDestination(navigate, dest, false)
}

/**
 * 退出或改密切代时的统一前端敏感内存清理（清交接槽、返回快照、释放私图 Blob URL、清瞬态子页签）。
 */
export function clearConsoleSessionEphemeralState(): void {
  pendingLogsSubTab = null
  pendingLegacyTasksRedirectNotice = null
  clearOpsHandoff()
  clearAllConsoleHandoffsAndReturnState()
  revokeAllActivePrivateMediaUrls()
}

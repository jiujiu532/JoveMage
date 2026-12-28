/**
 * 账号页全局操作确认降频（localStorage）。
 * key = 动作:范围档；极高危（delete+channel/all）永不可跳过。
 */
import type { AccountGlobalAction, AccountGlobalScope } from './accountPageShared'

export type ConfirmMuteMode = 'always' | '3days' | 'forever'
export type ConfirmLevel = 'low' | 'medium' | 'high' | 'critical'

export type ConfirmMuteEntry = {
  until?: number
  mode?: 'forever'
}

export type ConfirmMuteStore = Record<string, ConfirmMuteEntry>

export const CONFIRM_MUTE_STORAGE_KEY = 'jovemage.confirmMute'
const THREE_DAYS_MS = 3 * 24 * 60 * 60 * 1000

export function muteKey(action: AccountGlobalAction, scope: AccountGlobalScope, policyLimited?: boolean): string {
  if (action === 'inspect') return `${action}:${scope}:limited=${policyLimited ? 1 : 0}`
  return `${action}:${scope}`
}

export function getConfirmLevel(action: AccountGlobalAction, scope: AccountGlobalScope, policyLimited?: boolean): ConfirmLevel {
  if (action === 'delete' && (scope === 'channel' || scope === 'all')) return 'critical'
  if (action === 'delete') return 'high'
  if (action === 'inspect' && policyLimited) return 'high'
  if (action === 'inspect') return 'medium'
  if (action === 'refresh' && (scope === 'channel' || scope === 'all')) return 'medium'
  return 'low'
}

export function canMuteThreeDays(action: AccountGlobalAction, scope: AccountGlobalScope, policyLimited?: boolean): boolean {
  return getConfirmLevel(action, scope, policyLimited) !== 'critical'
}

export function canMuteForever(action: AccountGlobalAction, scope: AccountGlobalScope, policyLimited?: boolean): boolean {
  return getConfirmLevel(action, scope, policyLimited) === 'low'
}

export function requiresDeleteTypedConfirm(action: AccountGlobalAction, scope: AccountGlobalScope): boolean {
  return action === 'delete' && (scope === 'channel' || scope === 'all')
}

function readStore(): ConfirmMuteStore {
  if (typeof window === 'undefined') return {}
  try {
    const raw = window.localStorage.getItem(CONFIRM_MUTE_STORAGE_KEY)
    if (!raw) return {}
    const parsed = JSON.parse(raw) as ConfirmMuteStore
    return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? parsed : {}
  } catch {
    return {}
  }
}

function writeStore(store: ConfirmMuteStore) {
  if (typeof window === 'undefined') return
  try {
    window.localStorage.setItem(CONFIRM_MUTE_STORAGE_KEY, JSON.stringify(store))
  } catch {
    // ignore
  }
}

export function isConfirmMuted(action: AccountGlobalAction, scope: AccountGlobalScope, policyLimited?: boolean): boolean {
  if (getConfirmLevel(action, scope, policyLimited) === 'critical') return false
  const entry = readStore()[muteKey(action, scope, policyLimited)]
  if (!entry) return false
  if (entry.mode === 'forever') return canMuteForever(action, scope, policyLimited)
  const until = Number(entry.until || 0)
  return Number.isFinite(until) && until > Date.now() / 1000
}

export function setConfirmMute(
  action: AccountGlobalAction,
  scope: AccountGlobalScope,
  mode: ConfirmMuteMode,
  policyLimited?: boolean,
) {
  if (mode === 'always') {
    clearConfirmMute(action, scope, policyLimited)
    return
  }
  if (mode === 'forever' && !canMuteForever(action, scope, policyLimited)) return
  if (mode === '3days' && !canMuteThreeDays(action, scope, policyLimited)) return

  const store = readStore()
  const key = muteKey(action, scope, policyLimited)
  if (mode === 'forever') {
    store[key] = { mode: 'forever' }
  } else {
    store[key] = { until: Math.floor((Date.now() + THREE_DAYS_MS) / 1000) }
  }
  writeStore(store)
}

export function clearConfirmMute(action?: AccountGlobalAction, scope?: AccountGlobalScope, policyLimited?: boolean) {
  if (!action || !scope) {
    writeStore({})
    return
  }
  const store = readStore()
  delete store[muteKey(action, scope, policyLimited)]
  writeStore(store)
}

export function scopeLabel(scope: AccountGlobalScope): string {
  switch (scope) {
    case 'selected':
      return '已勾选'
    case 'filter':
      return '当前筛选'
    case 'channel':
      return '当前渠道'
    case 'all':
      return '全部渠道'
    default:
      return String(scope)
  }
}

export function actionTitle(action: AccountGlobalAction): string {
  switch (action) {
    case 'refresh':
      return '探活刷新额度'
    case 'inspect':
      return '巡检探活'
    case 'delete':
      return '清理删除'
    default:
      return '确认操作'
  }
}

export function consequenceText(action: AccountGlobalAction, options?: {
  autoRemoveInvalid?: boolean | null
  autoRemoveRateLimited?: boolean | null
  skipReasons?: Record<string, number>
}): string {
  if (action === 'refresh') {
    return '将调用探活接口（POST /api/accounts/probe）刷新所选渠道账号池的可用状态与剩余额度。'
  }
  if (action === 'inspect') {
    const invalid = options?.autoRemoveInvalid
    const limited = options?.autoRemoveRateLimited
    if (invalid === false && limited === false) {
      return '仅执行远程额度探活并更新状态标记，不会自动删除任何账号。'
    }
    return '将对所选范围发起额度探活，并按各渠道账号策略更新可用/耗尽/异常状态。'
  }
  if (action === 'delete') {
    return '删除后不可恢复，请确认渠道与数量无误。'
  }
  return ''
}

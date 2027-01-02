import {
  ConsoleServiceError,
  type AccountRecord,
  type AccountRouteLine,
  type ProxyGroupOption,
} from '@/contracts/console'
import {
  looksLikeCredentialString,
  maskEmbeddedCredentials,
} from '@/api/schemas'
import type { AccountChannel, AccountEffectiveStatus } from '@/lib/routes'

export type AccountProxyMode = 'global' | 'direct' | 'group' | 'custom'

export type AccountChineseStatus = '正常' | '限流' | '异常' | '禁用'

export const ACCOUNT_CHINESE_STATUS_OPTIONS: ReadonlyArray<{
  value: AccountChineseStatus
  label: string
}> = [
  { value: '正常', label: '正常' },
  { value: '限流', label: '限流' },
  { value: '异常', label: '异常' },
  { value: '禁用', label: '禁用' },
]

export const ACCOUNT_ROUTE_LINE_OPTIONS: ReadonlyArray<{
  value: AccountRouteLine
  channel: AccountChannel
  label: string
  defaultAccountType: string
  description: string
}> = [
  {
    value: 'web',
    channel: 'chatgpt',
    label: 'ChatGPT · Web 线路',
    defaultAccountType: 'free',
    description: '使用 Access Token（必填）与可选 Refresh Token，默认 free 套餐。',
  },
  {
    value: 'codex',
    channel: 'chatgpt',
    label: 'ChatGPT · Codex 线路',
    defaultAccountType: 'plus',
    description: '使用 Access Token（必填）与可选 Refresh Token，默认预填 plus 套餐。',
  },
  {
    value: 'vivify',
    channel: 'vivify',
    label: 'Vivify',
    defaultAccountType: 'vivify',
    description: '支持 Session Token 或 Cookie（至少填写一项）。',
  },
  {
    value: 'igly',
    channel: 'igly',
    label: 'igly',
    defaultAccountType: 'igly',
    description: '支持 Session Token 或 Cookie（至少填写一项）。',
  },
]

export const UNGROUPED_OPTION_VALUE = '__ungrouped__'

export function channelForRouteLine(routeLine: AccountRouteLine): AccountChannel {
  if (routeLine === 'vivify') return 'vivify'
  if (routeLine === 'igly') return 'igly'
  return 'chatgpt'
}

export function isCookieCredentialLine(routeLine: AccountRouteLine): boolean {
  return routeLine === 'vivify' || routeLine === 'igly'
}

export function toChineseAccountStatus(
  status: AccountEffectiveStatus | string | undefined,
): AccountChineseStatus {
  const normalized = String(status ?? '').trim().toLowerCase()
  switch (normalized) {
    case 'normal':
    case '正常':
      return '正常'
    case 'limited':
    case '限流':
      return '限流'
    case 'abnormal':
    case '异常':
    case 'invalid':
    case 'incomplete':
      return '异常'
    case 'disabled':
    case '禁用':
      return '禁用'
    default:
      return '正常'
  }
}

export interface ParsedProxyConfig {
  mode: AccountProxyMode
  proxyGroupId: string
  customProxy: string
  isLegacyProfile: boolean
  isMasked: boolean
}

export function isMaskedProxyValue(raw: string | undefined | null): boolean {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) return false
  return (
    trimmed === '[REDACTED]' ||
    trimmed.includes('[REDACTED]@') ||
    trimmed.includes('***') ||
    trimmed.includes('…') ||
    trimmed.endsWith('...')
  )
}

export function isMaskedCredentialInput(raw: string): boolean {
  const trimmed = raw.trim()
  if (!trimmed) return false
  return (
    trimmed === '[REDACTED]' ||
    trimmed.includes('••••') ||
    trimmed.includes('***') ||
    trimmed.includes('…') ||
    trimmed.endsWith('...')
  )
}

export function parseProxyConfig(
  rawProxy: string | undefined | null,
  legacyProxyGroupId?: string | null,
): ParsedProxyConfig {
  const fallback = legacyProxyGroupId?.trim()
    ? `group:${legacyProxyGroupId.trim()}`
    : ''
  const raw = String(rawProxy ?? '').trim() || fallback
  const lower = raw.toLowerCase()

  if (!raw || lower === 'global') {
    return {
      mode: 'global',
      proxyGroupId: '',
      customProxy: '',
      isLegacyProfile: false,
      isMasked: false,
    }
  }
  if (lower === 'direct') {
    return {
      mode: 'direct',
      proxyGroupId: '',
      customProxy: '',
      isLegacyProfile: false,
      isMasked: false,
    }
  }
  if (lower.startsWith('group:')) {
    return {
      mode: 'group',
      proxyGroupId: raw.slice('group:'.length).trim(),
      customProxy: '',
      isLegacyProfile: false,
      isMasked: false,
    }
  }
  if (lower.startsWith('profile:')) {
    return {
      mode: 'custom',
      proxyGroupId: '',
      customProxy: raw,
      isLegacyProfile: true,
      isMasked: false,
    }
  }
  return {
    mode: 'custom',
    proxyGroupId: '',
    customProxy: raw,
    isLegacyProfile: false,
    isMasked: isMaskedProxyValue(raw),
  }
}

const ALLOWED_CUSTOM_PROXY_SCHEMES = new Set([
  'http',
  'https',
  'socks',
  'socks5',
  'socks5h',
])

export function serializeProxyConfig(
  mode: AccountProxyMode,
  proxyGroupId: string,
  customProxy: string,
): { proxy: string; proxyGroupId: string; error?: string } {
  if (mode === 'global') {
    return { proxy: '', proxyGroupId: '' }
  }
  if (mode === 'direct') {
    return { proxy: 'direct', proxyGroupId: '' }
  }
  if (mode === 'group') {
    const gid = proxyGroupId.trim()
    if (!gid) {
      return { proxy: '', proxyGroupId: '', error: '请选择目标代理组。' }
    }
    return { proxy: `group:${gid}`, proxyGroupId: gid }
  }
  const custom = customProxy.trim()
  if (!custom) {
    return {
      proxy: '',
      proxyGroupId: '',
      error:
        '请填写自定义代理地址（支持 http://、https://、socks5://、socks5h:// 或 socks://）。',
    }
  }
  if (isMaskedProxyValue(custom)) {
    return {
      proxy: '',
      proxyGroupId: '',
      error: '已脱敏代理地址禁止直接或局部提交，请重新输入完整代理地址。',
    }
  }
  if (custom.toLowerCase().startsWith('profile:')) {
    const pid = custom.slice('profile:'.length).trim()
    if (!pid) {
      return { proxy: '', proxyGroupId: '', error: '历史代理配置引用缺少 ID。' }
    }
    return { proxy: `profile:${pid}`, proxyGroupId: '' }
  }
  let parsed: URL
  try {
    parsed = new URL(custom)
  } catch {
    return {
      proxy: '',
      proxyGroupId: '',
      error:
        '自定义代理地址格式无效，请以 http://、https://、socks5://、socks5h:// 或 socks:// 开头。',
    }
  }
  const scheme = parsed.protocol.replace(/:$/, '').toLowerCase()
  if (!parsed.hostname || !ALLOWED_CUSTOM_PROXY_SCHEMES.has(scheme)) {
    return {
      proxy: '',
      proxyGroupId: '',
      error:
        '自定义代理协议仅支持 http://、https://、socks5://、socks5h:// 或 socks:// 且须包含主机名。',
    }
  }
  return { proxy: custom, proxyGroupId: '' }
}

export function formatProxyDisplayLabel(
  rawProxy: string | undefined | null,
  proxyGroups?: readonly ProxyGroupOption[],
): string {
  const raw = String(rawProxy ?? '').trim()
  if (!raw || raw.toLowerCase() === 'global') return '继承默认 / 分组'
  if (raw.toLowerCase() === 'direct') return '显式直连'
  if (raw.toLowerCase().startsWith('group:')) {
    const gid = raw.slice('group:'.length).trim()
    const matched = proxyGroups?.find((g) => g.id === gid)
    return matched ? `代理组：${matched.name}` : `代理组：${gid || '-'}`
  }
  if (raw.toLowerCase().startsWith('profile:')) {
    const pid = raw.slice('profile:'.length).trim()
    return `历史代理配置：${pid || '-'}`
  }
  if (raw === '[REDACTED]') return '已配置（已脱敏）'
  if (looksLikeCredentialString(raw)) return '已配置（已脱敏）'
  return raw
}

/**
 * 校验可选额度字符串：
 * - 空字符串表示未指定（undefined）；
 * - "0" 严格解析为 0；
 * - 拒绝负数、小数、科学计数法或非数字。
 */
export function parseOptionalNonNegIntQuota(
  raw: string,
): { ok: true; value: number | undefined } | { ok: false; error: string } {
  const trimmed = raw.trim()
  if (trimmed === '') {
    return { ok: true, value: undefined }
  }
  if (!/^\d+$/.test(trimmed)) {
    return { ok: false, error: '额度必须为非负整数（留空表示不指定，0 表示明确为零额）。' }
  }
  const num = Number(trimmed)
  if (!Number.isSafeInteger(num) || num < 0) {
    return { ok: false, error: '额度数值超出有效非负整数范围。' }
  }
  return { ok: true, value: num }
}

/**
 * 四类凭据默认遮罩格式：
 * - 长度 <= 12 仅显示圆点；
 * - 长度 > 12 仅展示首尾各 4 位。
 */
export function maskCredentialPreview(value: string): string {
  const trimmed = value.trim()
  if (!trimmed || trimmed === '[REDACTED]') {
    return '未配置'
  }
  if (trimmed.length <= 12) {
    return '••••••••'
  }
  return `${trimmed.slice(0, 4)}••••${trimmed.slice(-4)}`
}

export function normalizeAccountGroupName(name: string): string {
  return name.trim().replace(/\s+/g, ' ').toLowerCase()
}

function stableGroupNameHash(value: string): string {
  let hash = 2166136261
  for (let index = 0; index < value.length; index += 1) {
    hash ^= value.charCodeAt(index)
    hash = Math.imul(hash, 16777619)
  }
  return (hash >>> 0).toString(36)
}

export function createAccountGroupId(name: string): string {
  const hash = stableGroupNameHash(name).slice(0, 6)
  const slug = name
    .trim()
    .toLowerCase()
    .normalize('NFKD')
    .replace(/[^a-z0-9._-]+/g, '-')
    .replace(/[-._]+/g, '-')
    .replace(/^-+|-+$/g, '')
  const base = slug ? `${slug}-${hash}` : `group-${hash}`
  return base.slice(0, 64).replace(/-+$/g, '') || `group-${hash}`
}

export function isUnknownOutcomeError(error: unknown): boolean {
  if (error instanceof ConsoleServiceError) {
    return (
      error.outcomeUnknown ||
      error.kind === 'network_unknown'
    )
  }
  return false
}

export function isConflictError(error: unknown): boolean {
  if (error instanceof ConsoleServiceError) {
    return error.kind === 'conflict' || error.status === 409
  }
  return false
}

export function isNotFoundError(error: unknown): boolean {
  if (error instanceof ConsoleServiceError) {
    return error.status === 404 || error.code === 'not_found'
  }
  return false
}

/**
 * 脱敏错误消息，严禁向界面或 Toast 回显任何凭据原文或代理密码。
 */
export function resolveSafeMutationErrorMessage(
  error: unknown,
  fallback: string,
): string {
  if (error instanceof ConsoleServiceError) {
    if (error.outcomeUnknown || error.kind === 'network_unknown') {
      return '请求超时或网络中断，服务端执行结果未知；请先刷新列表核验实际结果，切勿自动重放。'
    }
    if (error.kind === 'conflict' || error.status === 409) {
      const code = (error.code ?? '').trim().toLowerCase()
      const msg = error.message.trim()
      // 仅对通用版本冲突使用版本冲突兜底文案；放行 idempotency_conflict / not_cancellable / scope_changed 等专有目录文案
      if (!code || code === 'generation_conflict' || code === 'conflict') {
        return '账号池状态已变更（版本冲突 409），请先刷新列表核对最新状态后再操作。'
      }
      if (msg && !looksLikeCredentialString(msg)) {
        return maskEmbeddedCredentials(msg)
      }
      if (code === 'idempotency_conflict') {
        return '幂等键冲突（409）：该请求键已用于其他参数的作业，请重新预览生成新请求后再提交。'
      }
      if (code === 'not_cancellable') {
        return '当前作业已处于终态或不可取消，请刷新查看最新状态。'
      }
      if (code === 'scope_changed') {
        return '目标范围自预览后已发生变化，请重新预览核对最新范围后再提交。'
      }
      return fallback
    }
    const msg = error.message.trim()
    if (msg && !looksLikeCredentialString(msg)) {
      return maskEmbeddedCredentials(msg)
    }
    return fallback
  }
  if (error instanceof Error) {
    const msg = error.message.trim()
    if (msg && !looksLikeCredentialString(msg)) {
      return maskEmbeddedCredentials(msg)
    }
  }
  return fallback
}

export function describeAccountMeterClassification(item: AccountRecord): {
  unitText: string
  stateText: string
  detailText: string
} {
  const meterKind =
    item.meterKind ??
    (item.quota.unit === 'credits' ? 'credits' : 'quota')
  const unitText = meterKind === 'credits' ? '积分 (credits)' : '张/日 (quota)'
  const state =
    item.quotaState ??
    (item.quota.kind === 'unlimited'
      ? 'unlimited'
      : item.quota.kind === 'numeric'
        ? 'known'
        : 'unknown')
  const value =
    item.quotaValue !== undefined
      ? item.quotaValue
      : item.quota.kind === 'numeric'
        ? (item.quota.remaining ?? null)
        : null

  if (state === 'unlimited') {
    return {
      unitText,
      stateText: '无限额度',
      detailText: `${unitText} · 显式不限量，不与数值型余额相加，也不等同于零额`,
    }
  }
  if (state === 'unknown' || value === null) {
    return {
      unitText,
      stateText: '未知',
      detailText: `${unitText} · 尚未探测或未返回可用数值，不等同于确认零额`,
    }
  }
  if (value === 0) {
    return {
      unitText,
      stateText: '已确认零额 (0)',
      detailText: `${unitText} · 经显式计量确认为 0，区别于未知或无限`,
    }
  }
  return {
    unitText,
    stateText: `已知数值 (${value})`,
    detailText: `${unitText} · 当前可用数值型余额`,
  }
}

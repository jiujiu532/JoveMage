import {
  ConsoleServiceError,
  type ProxyGroupRecord,
  type ProxyGroupStrategy,
  type ProxyProfileRecord,
  type ProxySettingsSnapshot,
  type ProxySettingsUpdateResult,
  type ProxyTestResult,
} from '@/contracts/console'
import { maskEmbeddedCredentials } from '@/api/schemas'
import { isValidGeneration } from '@/lib/ipPolicyValidation'

export const DEFAULT_NODE_CONCURRENCY = 30
export const MAX_NODE_CONCURRENCY = 10_000
export const MAX_ROTATION_MINUTES = 1_440

export const MASKED_URL_VALIDATION_ERROR =
  '已遮罩的代理地址不支持局部修改，请保留原值或输入完整新地址'

export const HONEST_FALLBACK_NOTICE =
  '备用出口仅为已保存的代理配置引用，不代表请求出错时会自动故障切换重试，保存成功也不代表已通过实时连通性探测。'

export const HONEST_FALLBACK_SHORT_NOTICE =
  '仅保存配置引用，请求出错时不会自动故障切流。'

export const MASKED_PROXY_TEST_ERROR =
  '代理地址包含脱敏占位（[REDACTED]@），请先输入完整地址或保存后再测试。'

export interface ProxyConnectivityFeedback {
  readonly ok: boolean
  readonly status: number
  readonly latencyMs: number | null
  readonly maskedProxy: string
  readonly summary: string
  readonly reason: string
  readonly checkedAt: string | null
}

export const PROXY_STRATEGY_OPTIONS: ReadonlyArray<{
  value: ProxyGroupStrategy
  label: string
  description: string
}> = [
  {
    value: 'request_random',
    label: '请求随机',
    description: '每次请求从启用节点中随机选取出口',
  },
  {
    value: 'round_robin',
    label: '轮询',
    description: '按顺序轮流分配启用节点',
  },
  {
    value: 'time_window',
    label: '时间窗口',
    description: '按设定分钟周期切换活跃出口节点',
  },
]

const ALLOWED_PROXY_SCHEMES = new Set([
  'http',
  'https',
  'socks',
  'socks5',
  'socks5h',
])

const SCHEME_AUTH_RE = /^([a-z][a-z0-9+.-]*):\/\/([^/\s@]*)@(.+)$/i
const MASKED_TOKEN_RE = /\[REDACTED\]/i

export type DefaultEgressMode =
  | 'unset'
  | 'direct'
  | 'group'
  | 'profile'
  | 'custom'

export type FallbackEgressMode =
  | 'disabled'
  | 'direct'
  | 'group'
  | 'profile'
  | 'custom'

export interface EgressFieldDraft<M extends string> {
  mode: M
  groupId: string
  profileId: string
  customUrl: string
}

export interface EgressFormDraft {
  defaultEgress: EgressFieldDraft<DefaultEgressMode>
  fallbackEgress: EgressFieldDraft<FallbackEgressMode>
}

export function createProxyIdempotencyKey(scope: string): string {
  const safeScope = scope.replace(/[^a-z0-9_-]/gi, '').slice(0, 20) || 'proxy'
  if (
    typeof crypto !== 'undefined' &&
    typeof crypto.randomUUID === 'function'
  ) {
    return `${safeScope}-${crypto.randomUUID()}`
  }
  const rand = Math.random().toString(36).slice(2, 10)
  return `${safeScope}-${Date.now().toString(36)}-${rand}`
}

export function containsMaskedProxyToken(raw: string | null | undefined): boolean {
  const value = String(raw ?? '').trim()
  if (!value) return false
  return (
    MASKED_TOKEN_RE.test(value) ||
    value.includes('***') ||
    value.includes('••••')
  )
}

export function hasProxyCredentials(raw: string | null | undefined): boolean {
  const value = String(raw ?? '').trim()
  if (!value) return false
  const authMatch = value.match(SCHEME_AUTH_RE)
  if (!authMatch) return false
  const userinfo = authMatch[2] ?? ''
  if (!userinfo) return false
  if (MASKED_TOKEN_RE.test(userinfo)) return false
  return true
}

/**
 * 将任意代理引用或代理 URL 脱敏用于界面展示（确认弹窗、冲突对比、摘要芯片），
 * 绝不展示明文用户名或密码，且避免 WHATWG URL 对 `[REDACTED]` 做百分号编码。
 */
export function maskProxyUrlForDisplay(raw: string | null | undefined): string {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) return ''
  const lower = trimmed.toLowerCase()
  if (
    lower === 'direct' ||
    lower.startsWith('group:') ||
    lower.startsWith('profile:')
  ) {
    return trimmed
  }
  const authMatch = trimmed.match(SCHEME_AUTH_RE)
  if (authMatch) {
    const scheme = (authMatch[1] ?? '').toLowerCase()
    const hostAndRest = authMatch[3] ?? ''
    return `${scheme}://[REDACTED]@${hostAndRest}`
  }
  return trimmed
}

/**
 * 校验自定义代理 URL（拒绝空白、非法协议、缺主机名及含 `[REDACTED]` 的局部修改串）。
 */
export function validateCustomProxyUrl(
  raw: string,
  fieldLabel = '代理地址',
): string | null {
  const trimmed = raw.trim()
  if (!trimmed) {
    return `请填写${fieldLabel}。`
  }
  if (/\s/.test(trimmed)) {
    return `${fieldLabel}不能包含空白字符。`
  }
  if (containsMaskedProxyToken(trimmed)) {
    return MASKED_URL_VALIDATION_ERROR
  }

  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return `${fieldLabel}格式无效，请以 http://、https://、socks5://、socks5h:// 或 socks:// 开头。`
  }

  const scheme = parsed.protocol.replace(/:$/, '').toLowerCase()
  if (!ALLOWED_PROXY_SCHEMES.has(scheme) || !parsed.hostname) {
    return `${fieldLabel}仅支持 http://、https://、socks5://、socks5h:// 或 socks:// 且须包含主机名。`
  }
  return null
}

/**
 * 将代理引用或脱敏 URL 归一化用于设置回读比对（协议与主机小写、剥除冗余根斜杠、统一脱敏凭据）。
 */
export function normalizeProxyUrlForCompare(
  raw: string | null | undefined,
): string {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) return ''
  const lower = trimmed.toLowerCase()
  if (lower === 'direct') return 'direct'
  if (lower.startsWith('group:')) {
    return `group:${trimmed.slice('group:'.length).trim()}`
  }
  if (lower.startsWith('profile:')) {
    return `profile:${trimmed.slice('profile:'.length).trim()}`
  }

  const authMatch = trimmed.match(SCHEME_AUTH_RE)
  if (authMatch) {
    const scheme = (authMatch[1] ?? '').toLowerCase()
    const hostAndRest = authMatch[3] ?? ''
    try {
      const parsed = new URL(`${scheme}://${hostAndRest}`)
      const suffix =
        parsed.pathname === '/' && !parsed.search && !parsed.hash
          ? ''
          : `${parsed.pathname}${parsed.search}${parsed.hash}`
      return `${scheme}://[REDACTED]@${parsed.host.toLowerCase()}${suffix}`
    } catch {
      return `${scheme}://[REDACTED]@${hostAndRest}`
    }
  }

  try {
    const parsed = new URL(trimmed)
    const scheme = parsed.protocol.replace(/:$/, '').toLowerCase()
    const suffix =
      parsed.pathname === '/' && !parsed.search && !parsed.hash
        ? ''
        : `${parsed.pathname}${parsed.search}${parsed.hash}`
    return `${scheme}://${parsed.host.toLowerCase()}${suffix}`
  } catch {
    return trimmed
  }
}

export function parseDefaultEgress(
  raw: string | null | undefined,
): EgressFieldDraft<DefaultEgressMode> {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) {
    return { mode: 'unset', groupId: '', profileId: '', customUrl: '' }
  }
  const lower = trimmed.toLowerCase()
  if (lower === 'direct') {
    return { mode: 'direct', groupId: '', profileId: '', customUrl: '' }
  }
  if (lower.startsWith('group:')) {
    return {
      mode: 'group',
      groupId: trimmed.slice('group:'.length).trim(),
      profileId: '',
      customUrl: '',
    }
  }
  if (lower.startsWith('profile:')) {
    return {
      mode: 'profile',
      groupId: '',
      profileId: trimmed.slice('profile:'.length).trim(),
      customUrl: '',
    }
  }
  return { mode: 'custom', groupId: '', profileId: '', customUrl: trimmed }
}

export function parseFallbackEgress(
  raw: string | null | undefined,
): EgressFieldDraft<FallbackEgressMode> {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) {
    return { mode: 'disabled', groupId: '', profileId: '', customUrl: '' }
  }
  const lower = trimmed.toLowerCase()
  if (lower === 'direct') {
    return { mode: 'direct', groupId: '', profileId: '', customUrl: '' }
  }
  if (lower.startsWith('group:')) {
    return {
      mode: 'group',
      groupId: trimmed.slice('group:'.length).trim(),
      profileId: '',
      customUrl: '',
    }
  }
  if (lower.startsWith('profile:')) {
    return {
      mode: 'profile',
      groupId: '',
      profileId: trimmed.slice('profile:'.length).trim(),
      customUrl: '',
    }
  }
  return { mode: 'custom', groupId: '', profileId: '', customUrl: trimmed }
}

export function parseEgressFormDraft(
  settings: Pick<ProxySettingsSnapshot, 'proxy' | 'fallbackProxy'>,
): EgressFormDraft {
  return {
    defaultEgress: parseDefaultEgress(settings.proxy),
    fallbackEgress: parseFallbackEgress(settings.fallbackProxy),
  }
}

export function areEgressFieldsEqual<M extends string>(
  a: EgressFieldDraft<M>,
  b: EgressFieldDraft<M>,
): boolean {
  return (
    a.mode === b.mode &&
    a.groupId === b.groupId &&
    a.profileId === b.profileId &&
    a.customUrl === b.customUrl
  )
}

export function countEgressDirtyFields(
  base: Pick<ProxySettingsSnapshot, 'proxy' | 'fallbackProxy'>,
  draft: EgressFormDraft,
): number {
  const baseDraft = parseEgressFormDraft(base)
  let count = 0
  if (!areEgressFieldsEqual(baseDraft.defaultEgress, draft.defaultEgress)) {
    count += 1
  }
  if (!areEgressFieldsEqual(baseDraft.fallbackEgress, draft.fallbackEgress)) {
    count += 1
  }
  return count
}

export function isEgressFormDirty(
  base: Pick<ProxySettingsSnapshot, 'proxy' | 'fallbackProxy'>,
  draft: EgressFormDraft,
): boolean {
  return countEgressDirtyFields(base, draft) > 0
}

export type SerializeEgressFieldResult =
  | { readonly ok: true; readonly value: string; readonly changed: boolean }
  | { readonly ok: false; readonly error: string }

export function serializeEgressField(
  field: EgressFieldDraft<DefaultEgressMode | FallbackEgressMode>,
  originalRaw: string,
  fieldLabel: string,
): SerializeEgressFieldResult {
  const trimmedOriginal = originalRaw.trim()

  if (field.mode === 'unset' || field.mode === 'disabled') {
    return {
      ok: true,
      value: '',
      changed: trimmedOriginal !== '',
    }
  }
  if (field.mode === 'direct') {
    return {
      ok: true,
      value: 'direct',
      changed: trimmedOriginal.toLowerCase() !== 'direct',
    }
  }
  if (field.mode === 'group') {
    const gid = field.groupId.trim()
    if (!gid) {
      return { ok: false, error: `请为${fieldLabel}选择目标代理组。` }
    }
    const nextVal = `group:${gid}`
    return {
      ok: true,
      value: nextVal,
      changed: nextVal !== trimmedOriginal,
    }
  }
  if (field.mode === 'profile') {
    const pid = field.profileId.trim()
    if (!pid) {
      return { ok: false, error: `请为${fieldLabel}选择目标命名代理配置。` }
    }
    const nextVal = `profile:${pid}`
    return {
      ok: true,
      value: nextVal,
      changed: nextVal !== trimmedOriginal,
    }
  }

  // custom 模式：严格保护已遮罩凭据，未改原值则省略，修改后仍含 [REDACTED] 本地阻断
  const custom = field.customUrl.trim()
  if (custom === trimmedOriginal && trimmedOriginal !== '') {
    return {
      ok: true,
      value: custom,
      changed: false,
    }
  }
  const urlError = validateCustomProxyUrl(custom, `${fieldLabel}自定义代理地址`)
  if (urlError) {
    return { ok: false, error: urlError }
  }
  return {
    ok: true,
    value: custom,
    changed: custom !== trimmedOriginal,
  }
}

export interface EgressDeltaPatchResult {
  readonly ok: boolean
  readonly patch: { proxy?: string; fallbackProxy?: string }
  readonly changedCount: number
  readonly errors: { proxy?: string; fallbackProxy?: string }
}

export function buildEgressDeltaPatch(
  base: Pick<ProxySettingsSnapshot, 'proxy' | 'fallbackProxy'>,
  draft: EgressFormDraft,
): EgressDeltaPatchResult {
  const defaultRes = serializeEgressField(
    draft.defaultEgress,
    base.proxy,
    '默认出口',
  )
  const fallbackRes = serializeEgressField(
    draft.fallbackEgress,
    base.fallbackProxy,
    '备用出口',
  )

  const errors: { proxy?: string; fallbackProxy?: string } = {}
  if (!defaultRes.ok) errors.proxy = defaultRes.error
  if (!fallbackRes.ok) errors.fallbackProxy = fallbackRes.error

  if (!defaultRes.ok || !fallbackRes.ok) {
    return { ok: false, patch: {}, changedCount: 0, errors }
  }

  const patch: { proxy?: string; fallbackProxy?: string } = {}
  let changedCount = 0
  if (defaultRes.changed) {
    patch.proxy = defaultRes.value
    changedCount += 1
  }
  if (fallbackRes.changed) {
    patch.fallbackProxy = fallbackRes.value
    changedCount += 1
  }
  return { ok: true, patch, changedCount, errors: {} }
}

export interface SettingsReadBackVerification {
  readonly verified: boolean
  readonly hasCredentials: boolean
  readonly mismatchedFields: string[]
  readonly message: string
  readonly detailNotes: string[]
}

/**
 * 在 `updateProxySettings` 返回 HTTP 200 后，用即时回读的 `getProxySettings()` 结果核对
 * 每个请求的公开字段变更与版本递增，避免服务端 HTTP 200 静默忽略变更时前端误报成功。
 */
export function verifyProxySettingsReadBack(
  requestedPatch: { proxy?: string; fallbackProxy?: string },
  baseSnapshot: ProxySettingsSnapshot,
  writeResult: ProxySettingsUpdateResult,
  readBack: ProxySettingsSnapshot,
): SettingsReadBackVerification {
  const mismatchedFields: string[] = []
  let hasCredentials = false

  if (requestedPatch.proxy !== undefined) {
    if (hasProxyCredentials(requestedPatch.proxy)) {
      hasCredentials = true
    }
    const expected = normalizeProxyUrlForCompare(requestedPatch.proxy)
    const actual = normalizeProxyUrlForCompare(readBack.proxy)
    if (expected !== actual) {
      mismatchedFields.push('默认出口')
    }
  }

  if (requestedPatch.fallbackProxy !== undefined) {
    if (hasProxyCredentials(requestedPatch.fallbackProxy)) {
      hasCredentials = true
    }
    const expected = normalizeProxyUrlForCompare(requestedPatch.fallbackProxy)
    const actual = normalizeProxyUrlForCompare(readBack.fallbackProxy)
    if (expected !== actual) {
      mismatchedFields.push('备用出口')
    }
  }

  const detailNotes: string[] = []
  if (writeResult.applyMode === 'restart_required') {
    detailNotes.push('配置已落盘，需重启服务后生效。')
  } else if (writeResult.applyMode === 'rolled_back') {
    mismatchedFields.push('服务端已回滚本次设置')
  }
  if (writeResult.degraded) {
    detailNotes.push('主配置已写入，但备份文件降级（degraded），请检查磁盘权限。')
  }

  const generationAdvanced =
    writeResult.idempotent ||
    (isValidGeneration(baseSnapshot.generation) &&
      writeResult.generation > baseSnapshot.generation) ||
    (isValidGeneration(baseSnapshot.generation) &&
      isValidGeneration(readBack.generation) &&
      readBack.generation > baseSnapshot.generation)

  if (mismatchedFields.length > 0) {
    return {
      verified: false,
      hasCredentials,
      mismatchedFields,
      message: `服务端返回成功，但回读核对发现以下字段未按预期生效：${mismatchedFields.join('、')}。请核查配置并刷新确认，切勿盲目重复提交。`,
      detailNotes,
    }
  }

  if (hasCredentials) {
    if (!generationAdvanced) {
      return {
        verified: false,
        hasCredentials: true,
        mismatchedFields: ['版本号未变化'],
        message:
          '服务端返回成功但版本号未变化，无法确认代理凭据已更新；请刷新核对当前配置。',
        detailNotes,
      }
    }
    return {
      verified: true,
      hasCredentials: true,
      mismatchedFields: [],
      message:
        '设置已提交并核对公开字段与版本变化，凭据本身不回显且不代表已通过连通性测试。',
      detailNotes,
    }
  }

  return {
    verified: true,
    hasCredentials: false,
    mismatchedFields: [],
    message: '出口配置已保存并回读确认（仅保存配置，不代表已通过连通性探测）。',
    detailNotes,
  }
}

export function formatEgressDisplayLabel(
  raw: string | null | undefined,
  kind: 'default' | 'fallback',
  groups: readonly ProxyGroupRecord[],
  profiles: readonly ProxyProfileRecord[],
): string {
  const trimmed = String(raw ?? '').trim()
  if (!trimmed) {
    return kind === 'default' ? '未显式设置' : '关闭备用出口'
  }
  const lower = trimmed.toLowerCase()
  if (lower === 'direct') {
    return '明确直连'
  }
  if (lower.startsWith('group:')) {
    const gid = trimmed.slice('group:'.length).trim()
    const matched = groups.find((g) => g.id === gid)
    return matched ? `代理组：${matched.name}` : `代理组：${gid || '—'}`
  }
  if (lower.startsWith('profile:')) {
    const pid = trimmed.slice('profile:'.length).trim()
    const matched = profiles.find((p) => p.id === pid)
    return matched ? `命名配置：${matched.name}` : `命名配置：${pid || '—'}`
  }
  return maskProxyUrlForDisplay(trimmed)
}

export function formatStrategyLabel(strategy: ProxyGroupStrategy): string {
  switch (strategy) {
    case 'round_robin':
      return '轮询'
    case 'time_window':
      return '时间窗口'
    default:
      return '请求随机'
  }
}

export function formatConcurrencyLabel(limit: number): string {
  return limit === 0 ? '0（不限并发）' : `${limit} 并发`
}

export function hasAsciiSlugChar(value: string): boolean {
  return /[a-z0-9]/i.test(value)
}

export function parseStrictConcurrencyLimit(
  raw: string,
): { ok: true; value: number } | { ok: false; error: string } {
  const trimmed = raw.trim()
  if (trimmed === '') {
    return {
      ok: false,
      error: `请填写并发上限（0–${MAX_NODE_CONCURRENCY} 整数，0 表示不限）。`,
    }
  }
  if (!/^\d+$/.test(trimmed)) {
    return {
      ok: false,
      error: `并发上限必须为 0–${MAX_NODE_CONCURRENCY} 之间的整数（不接受负数、小数或非数字）。`,
    }
  }
  const parsed = Number(trimmed)
  if (
    !Number.isInteger(parsed) ||
    !Number.isSafeInteger(parsed) ||
    parsed < 0 ||
    parsed > MAX_NODE_CONCURRENCY
  ) {
    return {
      ok: false,
      error: `并发上限必须在 0–${MAX_NODE_CONCURRENCY} 之间（0 表示不限）。`,
    }
  }
  return { ok: true, value: parsed }
}

export function parseStrictRotationMinutes(
  raw: string,
): { ok: true; value: number } | { ok: false; error: string } {
  const trimmed = raw.trim()
  if (trimmed === '') {
    return {
      ok: false,
      error: `请填写轮换间隔（0–${MAX_ROTATION_MINUTES} 分钟）。`,
    }
  }
  if (!/^\d+(?:\.\d+)?$/.test(trimmed)) {
    return {
      ok: false,
      error: `轮换间隔必须为 0–${MAX_ROTATION_MINUTES} 之间的非负数值。`,
    }
  }
  const parsed = Number(trimmed)
  if (!Number.isFinite(parsed) || parsed < 0 || parsed > MAX_ROTATION_MINUTES) {
    return {
      ok: false,
      error: `轮换间隔必须在 0–${MAX_ROTATION_MINUTES} 分钟之间。`,
    }
  }
  return { ok: true, value: parsed }
}

export type ProxyErrorKind =
  | 'generation_conflict'
  | 'idempotency_conflict'
  | 'reference_conflict'
  | 'not_found'
  | 'reference_check_failed'
  | 'unavailable'
  | 'validation'
  | 'outcome_unknown'
  | 'auth'
  | 'other'

export interface ClassifiedProxyError {
  readonly kind: ProxyErrorKind
  readonly message: string
  readonly conflictGeneration: number | null
  readonly outcomeUnknown: boolean
  readonly code: string | null
  readonly status?: number
}

const REFERENCE_CHECK_FAILED_CODES = new Set([
  'accounts_read_failed',
  'account_groups_read_failed',
  'reference_check_failed',
  'proxy_reference_check_failed',
])

const UNAVAILABLE_CODES = new Set([
  'proxy_unavailable',
  'config_unavailable',
  'write_not_enabled',
  'cancelled',
  'maintenance_mode',
])

export function classifyProxyError(
  error: unknown,
  fallbackMessage: string,
): ClassifiedProxyError {
  if (error instanceof ConsoleServiceError) {
    const code = error.code ?? null
    const safeMsg = maskEmbeddedCredentials(error.message.trim()) || fallbackMessage

    if (error.outcomeUnknown || error.kind === 'network_unknown') {
      return {
        kind: 'outcome_unknown',
        message:
          '请求超时、网络中断或响应异常，无法确认服务端是否已写入；已锁定重复提交，请先刷新核对当前状态，切勿自动重放。',
        conflictGeneration: null,
        outcomeUnknown: true,
        code,
        status: error.status,
      }
    }

    if (code === 'generation_conflict') {
      return {
        kind: 'generation_conflict',
        message:
          '配置已被其他操作更新（版本冲突 409），您的草稿已保留，请先核对服务端最新状态后再决定是否重新提交。',
        conflictGeneration: error.conflictGeneration,
        outcomeUnknown: false,
        code,
        status: error.status,
      }
    }

    if (code === 'idempotency_conflict') {
      return {
        kind: 'idempotency_conflict',
        message:
          '请求已处理或与此前提交内容不一致，系统不会自动重放，请先刷新后核对最新状态。',
        conflictGeneration: null,
        outcomeUnknown: false,
        code,
        status: error.status,
      }
    }

    if (code === 'reference_conflict') {
      return {
        kind: 'reference_conflict',
        message:
          '仍被账号、账号分组、默认出口、备用出口或其他配置引用，无法删除；请先解除所有引用后再试，系统不会自动解绑或回退直连。',
        conflictGeneration: null,
        outcomeUnknown: false,
        code,
        status: error.status,
      }
    }

    if (error.status === 404 || code === 'not_found') {
      return {
        kind: 'not_found',
        message: '目标代理对象在服务端已不存在（404），请刷新列表确认最新状态。',
        conflictGeneration: null,
        outcomeUnknown: false,
        code,
        status: error.status,
      }
    }

    if (code && REFERENCE_CHECK_FAILED_CODES.has(code)) {
      return {
        kind: 'reference_check_failed',
        message:
          '关联引用检查失败（503），已中止删除并保留原条目；请检查数据库连接与存储状态后重试。',
        conflictGeneration: null,
        outcomeUnknown: false,
        code,
        status: error.status,
      }
    }

    if (
      error.status === 503 ||
      error.kind === 'unavailable' ||
      error.kind === 'maintenance' ||
      (code !== null && UNAVAILABLE_CODES.has(code))
    ) {
      return {
        kind: 'unavailable',
        message: safeMsg,
        conflictGeneration: null,
        outcomeUnknown: false,
        code,
        status: error.status,
      }
    }

    if (
      error.status === 401 ||
      error.status === 403 ||
      error.kind === 'unauthorized' ||
      error.kind === 'csrf_or_origin'
    ) {
      return {
        kind: 'auth',
        message: safeMsg,
        conflictGeneration: null,
        outcomeUnknown: false,
        code,
        status: error.status,
      }
    }

    if (error.status === 400 || error.kind === 'validation') {
      return {
        kind: 'validation',
        message: safeMsg,
        conflictGeneration: null,
        outcomeUnknown: false,
        code,
        status: error.status,
      }
    }

    if (error.status === 409 || error.kind === 'conflict') {
      return {
        kind: 'generation_conflict',
        message: safeMsg,
        conflictGeneration: error.conflictGeneration,
        outcomeUnknown: false,
        code,
        status: error.status,
      }
    }

    return {
      kind: 'other',
      message: safeMsg,
      conflictGeneration: null,
      outcomeUnknown: false,
      code,
      status: error.status,
    }
  }

  if (error instanceof Error) {
    const safeMsg = maskEmbeddedCredentials(error.message.trim())
    return {
      kind: 'other',
      message: safeMsg || fallbackMessage,
      conflictGeneration: null,
      outcomeUnknown: false,
      code: null,
    }
  }

  return {
    kind: 'other',
    message: fallbackMessage,
    conflictGeneration: null,
    outcomeUnknown: false,
    code: null,
  }
}

export function isFocusableElement(el: HTMLElement | null): el is HTMLElement {
  if (!el || !el.isConnected) return false
  if (
    el.hasAttribute('disabled') ||
    el.getAttribute('aria-disabled') === 'true'
  ) {
    return false
  }
  if (
    el.hidden ||
    el.closest('[hidden]') ||
    el.getAttribute('aria-hidden') === 'true'
  ) {
    return false
  }
  if (
    typeof window !== 'undefined' &&
    typeof window.getComputedStyle === 'function'
  ) {
    const style = window.getComputedStyle(el)
    if (style.display === 'none' || style.visibility === 'hidden') {
      return false
    }
  }
  return true
}

export function formatProxyTestResult(
  result: ProxyTestResult,
): ProxyConnectivityFeedback {
  const safeMaskedProxy = result.maskedProxy
    ? maskProxyUrlForDisplay(maskEmbeddedCredentials(result.maskedProxy.trim()))
    : ''
  const safeReason = maskEmbeddedCredentials(result.reason.trim())
  const latencyMs =
    typeof result.latencyMs === 'number' &&
    Number.isFinite(result.latencyMs) &&
    result.latencyMs >= 0
      ? Math.round(result.latencyMs)
      : null

  if (result.reachable) {
    return {
      ok: true,
      status: result.status,
      latencyMs,
      maskedProxy: safeMaskedProxy,
      summary: latencyMs !== null ? `可达 · ${latencyMs}ms` : '可达',
      reason: safeReason,
      checkedAt: result.checkedAt || null,
    }
  }

  const fallbackReason = safeReason || '代理目标不可达或连接超时'
  return {
    ok: false,
    status: result.status,
    latencyMs,
    maskedProxy: safeMaskedProxy,
    summary: '不可达',
    reason: fallbackReason,
    checkedAt: result.checkedAt || null,
  }
}

export function formatProxyTestError(
  error: unknown,
  fallbackMessage = '代理连通性测试失败，请稍后重试。',
): ProxyConnectivityFeedback {
  const classified = classifyProxyError(error, fallbackMessage)
  return {
    ok: false,
    status: classified.status ?? 0,
    latencyMs: null,
    maskedProxy: '',
    summary: '测试失败',
    reason: classified.message,
    checkedAt: null,
  }
}

export function restoreProxyFocus(target: HTMLElement | null): void {
  if (isFocusableElement(target)) {
    target.focus({ preventScroll: true })
    return
  }
  document.getElementById('console-page-heading')?.focus()
}

import type { AccountBackendStatus } from '@/api/accounts'
import { channelCredentialType, resolveAccountChannelId } from '@/config/channels'

export type BulkAction = 'refresh' | 'reset' | 'enable' | 'disable' | 'delete'
export type BulkProgressKind = 'refresh' | 'mutation' | 'inspect'
export type AccountGlobalAction = 'refresh' | 'inspect' | 'delete'
export type AccountGlobalScope = 'selected' | 'filter' | 'channel' | 'all'
export type AccountProxyMode = 'global' | 'direct' | 'group' | 'custom'

export type AccountGroupForm = {
  id: string
  name: string
  proxy: string
  proxy_group_id: string
  enabled: boolean
  notes: string
}

export type AccountForm = {
  id: string
  access_token: string
  refresh_token: string
  session_token: string
  cookie: string
  type: string
  source_type: string
  group_id: string
  proxy: string
  quota: string
  status: AccountBackendStatus
}

export type StructuredChatGPTAccountImport = {
  access_token: string
  refresh_token?: string
  id_token?: string
  session_token?: string
  cookie?: string
  client_id?: string
  account_id?: string
  chatgpt_account_id?: string
  email?: string
  user_id?: string
  type?: string
  expires_at?: string | number
}

export const ACCOUNT_PAGE_SIZE_OPTIONS = [20, 50, 100]
export const DEFAULT_PAGE_SIZE = 20
export const REFRESH_BATCH_SIZE = 20
export const IMPORT_BATCH_SIZE = 20

export const ACCOUNT_SOURCE_FILTER_OPTIONS = [
  { label: '全部渠道', value: 'all' },
  { label: 'ChatGPT', value: 'chatgpt' },
  { label: 'Vivify', value: 'vivify' },
  { label: 'igly', value: 'igly' },
] as const

export const ACCOUNT_SOURCE_TYPE_OPTIONS = [
  { label: 'ChatGPT · Web 线路', value: 'web' },
  { label: 'ChatGPT · Codex 线路', value: 'codex' },
  { label: 'Vivify', value: 'vivify' },
  { label: 'igly', value: 'igly' },
] as const

export function createDefaultForm(): AccountForm {
  return {
    id: '',
    access_token: '',
    refresh_token: '',
    session_token: '',
    cookie: '',
    type: 'free',
    source_type: 'web',
    group_id: '',
    proxy: '',
    quota: '',
    status: '正常',
  }
}

/**
 * 判断账号来源是否属于 Cookie / Session 凭据渠道（vivify / igly）。
 * 绝不将未知或旁路渠道改写为已移除渠道。
 */
export function isCookieCredentialSource(sourceType: unknown, channelId?: unknown): boolean {
  return channelCredentialType(resolveAccountChannelId(sourceType, channelId)) === 'cookie'
}

export function createDefaultAccountGroupForm(): AccountGroupForm {
  return {
    id: '',
    name: '',
    proxy: '',
    proxy_group_id: '',
    enabled: true,
    notes: '',
  }
}

export function stableGroupNameHash(value: string) {
  let hash = 2166136261
  for (let index = 0; index < value.length; index += 1) {
    hash ^= value.charCodeAt(index)
    hash = Math.imul(hash, 16777619)
  }
  return (hash >>> 0).toString(36)
}

export function createAccountGroupId(name: string) {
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

export function normalizeAccountGroupName(name: unknown) {
  return String(name || '').trim().replace(/\s+/g, ' ').toLowerCase()
}

export function normalizeErrorMessage(error: unknown): string {
  const raw = error instanceof Error ? error.message : String(error)
  const duplicateMatch = raw.match(
    /duplicate cookie principal:\s*same\s+(__Secure-[^\s]+)\s+as\s+account\s+([a-z0-9_-]+)/i,
  )
  if (!duplicateMatch) return raw
  const [, principal, accountId] = duplicateMatch
  return `账号主身份重复：${principal}（已存在于账号 ${accountId}）`
}

export function normalizeQuota(value: unknown): number | undefined {
  const raw = String(value ?? '').trim()
  if (!raw) return undefined
  const parsed = Number(raw)
  return Number.isFinite(parsed) ? Math.max(0, Math.trunc(parsed)) : undefined
}

export function createExportFilename(extension = 'json') {
  const now = new Date()
  const parts = [
    now.getFullYear(),
    String(now.getMonth() + 1).padStart(2, '0'),
    String(now.getDate()).padStart(2, '0'),
    '-',
    String(now.getHours()).padStart(2, '0'),
    String(now.getMinutes()).padStart(2, '0'),
    String(now.getSeconds()).padStart(2, '0'),
  ]
  return `accounts-export-${parts.join('')}.${extension}`
}

export function uniqueTokens(tokens: string[]) {
  return Array.from(new Set(tokens.map((token) => token.trim()).filter(Boolean)))
}

export function parseTokenLines(text: string) {
  return uniqueTokens(
    text
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter((line) => line && !line.startsWith('#')),
  )
}

/**
 * 解析单行 Cookie 或 Session Token 凭据：
 * - 含分号或 key=value 对（且非纯 base64/JWT 尾部的 '='）识别为 cookie；
 * - 否则作为 session_token 提交。
 */
export function classifyCookieOrSessionCredential(
  rawLine: string,
  mode: 'auto' | 'session_token' | 'cookie' = 'auto',
): { session_token?: string; cookie?: string } {
  const trimmed = rawLine.trim()
  if (!trimmed) return {}
  if (mode === 'session_token') return { session_token: trimmed }
  if (mode === 'cookie') return { cookie: trimmed }
  if (trimmed.includes(';') || /^[a-zA-Z0-9_.-]+=[^\s]+/.test(trimmed)) {
    return { cookie: trimmed }
  }
  return { session_token: trimmed }
}

function asRecord(value: unknown): Record<string, unknown> | null {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null
  return value as Record<string, unknown>
}

function firstNonEmptyString(...values: unknown[]): string {
  for (const value of values) {
    if (typeof value !== 'string') continue
    const trimmed = value.trim()
    if (trimmed) return trimmed
  }
  return ''
}

function firstExpiresAt(...values: unknown[]): string | number | undefined {
  for (const value of values) {
    if (typeof value === 'number' && Number.isFinite(value) && value > 0) return value
    if (typeof value === 'string') {
      const trimmed = value.trim()
      if (trimmed) return trimmed
    }
  }
  return undefined
}

/**
 * 从单条结构化 JSON（Session JSON / CPA JSON / 导出的账号记录）提取 ChatGPT 账号字段，
 * 完整保留 refresh_token、id_token、session_token、cookie、client_id、account_id 等合法字段。
 */
export function extractStructuredChatGPTAccount(value: unknown): StructuredChatGPTAccountImport | null {
  const source = asRecord(value)
  if (!source) return null
  const tokensObj = asRecord(source.tokens)
  const userObj = asRecord(source.user)
  const accountObj = asRecord(source.account)

  const accessToken = firstNonEmptyString(
    source.access_token,
    source.accessToken,
    tokensObj?.access_token,
    tokensObj?.accessToken,
  )
  if (!accessToken) return null

  const refreshToken = firstNonEmptyString(
    source.refresh_token,
    source.refreshToken,
    tokensObj?.refresh_token,
    tokensObj?.refreshToken,
  )
  const idToken = firstNonEmptyString(
    source.id_token,
    source.idToken,
    tokensObj?.id_token,
    tokensObj?.idToken,
  )
  const sessionToken = firstNonEmptyString(
    source.session_token,
    source.sessionToken,
    tokensObj?.session_token,
    tokensObj?.sessionToken,
  )
  const cookie = firstNonEmptyString(source.cookie, source.cookies)
  const clientId = firstNonEmptyString(
    source.client_id,
    source.clientId,
    source.oauth_client_id,
    tokensObj?.client_id,
    tokensObj?.clientId,
  )
  const accountId = firstNonEmptyString(
    source.account_id,
    source.accountId,
    tokensObj?.account_id,
    tokensObj?.accountId,
    accountObj?.id,
  )
  const chatgptAccountId = firstNonEmptyString(
    source.chatgpt_account_id,
    source.chatgptAccountId,
    tokensObj?.chatgpt_account_id,
  )
  const email = firstNonEmptyString(
    source.email,
    userObj?.email,
    accountObj?.email,
  )
  const userId = firstNonEmptyString(
    source.user_id,
    source.userId,
    userObj?.id,
  )
  const type = firstNonEmptyString(
    source.type,
    source.plan_type,
    source.planType,
    accountObj?.planType,
  )
  const expiresAt = firstExpiresAt(
    source.expires_at,
    source.expiresAt,
    source.expires,
    tokensObj?.expires_at,
    tokensObj?.expiresAt,
  )

  return {
    access_token: accessToken,
    ...(refreshToken ? { refresh_token: refreshToken } : {}),
    ...(idToken ? { id_token: idToken } : {}),
    ...(sessionToken ? { session_token: sessionToken } : {}),
    ...(cookie ? { cookie } : {}),
    ...(clientId ? { client_id: clientId } : {}),
    ...(accountId ? { account_id: accountId } : {}),
    ...(chatgptAccountId ? { chatgpt_account_id: chatgptAccountId } : {}),
    ...(email ? { email } : {}),
    ...(userId ? { user_id: userId } : {}),
    ...(type ? { type } : {}),
    ...(expiresAt !== undefined ? { expires_at: expiresAt } : {}),
  }
}

/** 按 access_token 去重并合并补全同一账号的可选字段（如 refresh_token / client_id） */
export function dedupeStructuredChatGPTAccounts(
  records: StructuredChatGPTAccountImport[],
): StructuredChatGPTAccountImport[] {
  const byToken = new Map<string, StructuredChatGPTAccountImport>()
  for (const record of records) {
    const accessToken = String(record?.access_token || '').trim()
    if (!accessToken) continue
    const normalized: StructuredChatGPTAccountImport = {
      ...record,
      access_token: accessToken,
    }
    const existing = byToken.get(accessToken)
    if (!existing) {
      byToken.set(accessToken, normalized)
      continue
    }
    byToken.set(accessToken, {
      ...existing,
      ...Object.fromEntries(
        Object.entries(normalized).filter(([, fieldValue]) => fieldValue !== undefined && fieldValue !== ''),
      ),
      access_token: accessToken,
    })
  }
  return Array.from(byToken.values())
}

function collectStructuredAccountsFromParsed(parsed: unknown): StructuredChatGPTAccountImport[] {
  const candidates: unknown[] = []
  if (Array.isArray(parsed)) {
    candidates.push(...parsed)
  } else {
    const source = asRecord(parsed)
    if (source) {
      if (extractStructuredChatGPTAccount(source)) {
        candidates.push(source)
      } else {
        for (const key of ['accounts', 'items', 'data', 'results']) {
          const rows = source[key]
          if (Array.isArray(rows)) candidates.push(...rows)
        }
      }
    }
  }
  const extracted = candidates
    .map(extractStructuredChatGPTAccount)
    .filter((item): item is StructuredChatGPTAccountImport => item !== null)
  return dedupeStructuredChatGPTAccounts(extracted)
}

export function parseSessionJsonAccounts(rawText: string): StructuredChatGPTAccountImport[] {
  const text = rawText.trim()
  if (!text) throw new Error('请先粘贴 Session JSON')
  const parsed = JSON.parse(text)
  if (!parsed || typeof parsed !== 'object') {
    throw new Error('Session JSON 格式不正确')
  }
  const accounts = collectStructuredAccountsFromParsed(parsed)
  if (!accounts.length) throw new Error('Session JSON 中没有找到 accessToken')
  return accounts
}

export function parseSessionJsonTokens(rawText: string) {
  return parseSessionJsonAccounts(rawText).map((item) => item.access_token)
}

export function tokenFromCPAAccount(value: unknown): string {
  return extractStructuredChatGPTAccount(value)?.access_token || ''
}

export function parseCPAJsonAccounts(rawText: string, label: string): StructuredChatGPTAccountImport[] {
  const text = rawText.trim()
  if (!text) throw new Error(`${label} 是空文件`)
  const parsed = JSON.parse(text)
  const accounts = collectStructuredAccountsFromParsed(parsed)
  if (!accounts.length) throw new Error(`${label} 中没有找到 access_token`)
  return accounts
}

export function parseCPAJsonTokens(rawText: string, label: string) {
  return parseCPAJsonAccounts(rawText, label).map((item) => item.access_token)
}

export type SetErrorFn = (prefix: string, error: unknown, notify?: boolean) => void

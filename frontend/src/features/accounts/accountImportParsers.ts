import type { AccountCreateItemInput } from '@/contracts/console'

export type AccountImportMode =
  | 'access_token'
  | 'session_json'
  | 'cpa_json'
  | 'vivify_credential'
  | 'igly_credential'

export type CookieCredentialFieldMode = 'auto' | 'session_token' | 'cookie'

export type ChatGPTImportLine = 'web' | 'codex'

export interface ParsedImportPreview {
  items: AccountCreateItemInput[]
  totalRawCandidates: number
  dedupedCount: number
  withRefreshCount: number
  cookieCount: number
  sessionCount: number
}

export interface LocalFilePayload {
  name: string
  text: string
}

export type ParseImportOutcome =
  | { ok: true; preview: ParsedImportPreview }
  | { ok: false; error: string }

interface StructuredChatGPTRecord {
  accessToken: string
  refreshToken?: string
  sessionToken?: string
  cookie?: string
  accountId?: string
  email?: string
  userId?: string
  accountType?: string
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

function extractStructuredChatGPTRecord(
  value: unknown,
): StructuredChatGPTRecord | null {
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
  const sessionToken = firstNonEmptyString(
    source.session_token,
    source.sessionToken,
    tokensObj?.session_token,
    tokensObj?.sessionToken,
  )
  const cookie = firstNonEmptyString(source.cookie, source.cookies)
  const accountId = firstNonEmptyString(
    source.account_id,
    source.accountId,
    source.chatgpt_account_id,
    source.chatgptAccountId,
    tokensObj?.account_id,
    tokensObj?.accountId,
    tokensObj?.chatgpt_account_id,
    accountObj?.id,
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
  const accountType = firstNonEmptyString(
    source.type,
    source.plan_type,
    source.planType,
    accountObj?.planType,
  )

  return {
    accessToken,
    ...(refreshToken ? { refreshToken } : {}),
    ...(sessionToken ? { sessionToken } : {}),
    ...(cookie ? { cookie } : {}),
    ...(accountId ? { accountId } : {}),
    ...(email ? { email } : {}),
    ...(userId ? { userId } : {}),
    ...(accountType ? { accountType } : {}),
  }
}

function dedupeAndMergeStructuredRecords(
  records: readonly StructuredChatGPTRecord[],
): {
  merged: StructuredChatGPTRecord[]
  dedupedCount: number
} {
  const byToken = new Map<string, StructuredChatGPTRecord>()
  let dedupedCount = 0

  for (const record of records) {
    const token = record.accessToken.trim()
    if (!token) continue
    const existing = byToken.get(token)
    if (!existing) {
      byToken.set(token, { ...record, accessToken: token })
      continue
    }
    dedupedCount += 1
    byToken.set(token, {
      ...existing,
      ...(record.refreshToken ? { refreshToken: record.refreshToken } : {}),
      ...(record.sessionToken ? { sessionToken: record.sessionToken } : {}),
      ...(record.cookie ? { cookie: record.cookie } : {}),
      ...(record.accountId ? { accountId: record.accountId } : {}),
      ...(record.email ? { email: record.email } : {}),
      ...(record.userId ? { userId: record.userId } : {}),
      ...(record.accountType ? { accountType: record.accountType } : {}),
      accessToken: token,
    })
  }

  return {
    merged: Array.from(byToken.values()),
    dedupedCount,
  }
}

function collectStructuredRecordsFromJson(
  parsed: unknown,
): StructuredChatGPTRecord[] {
  const candidates: unknown[] = []
  if (Array.isArray(parsed)) {
    candidates.push(...parsed)
  } else {
    const rootObj = asRecord(parsed)
    if (rootObj) {
      if (extractStructuredChatGPTRecord(rootObj)) {
        candidates.push(rootObj)
      } else {
        for (const key of ['accounts', 'items', 'data', 'results'] as const) {
          const rows = rootObj[key]
          if (Array.isArray(rows)) {
            candidates.push(...rows)
          }
        }
      }
    }
  }
  const out: StructuredChatGPTRecord[] = []
  for (const entry of candidates) {
    const extracted = extractStructuredChatGPTRecord(entry)
    if (extracted) out.push(extracted)
  }
  return out
}

function toChatGPTCreateItems(
  records: readonly StructuredChatGPTRecord[],
  line: ChatGPTImportLine,
): AccountCreateItemInput[] {
  const defaultType = line === 'codex' ? 'plus' : 'free'
  return records.map((record) => ({
    accessToken: record.accessToken,
    ...(record.refreshToken ? { refreshToken: record.refreshToken } : {}),
    ...(record.sessionToken ? { sessionToken: record.sessionToken } : {}),
    ...(record.cookie ? { cookie: record.cookie } : {}),
    ...(record.accountId ? { accountId: record.accountId } : {}),
    ...(record.email ? { email: record.email } : {}),
    ...(record.userId ? { userId: record.userId } : {}),
    channelId: 'chatgpt',
    sourceType: line,
    accountType: record.accountType || defaultType,
  }))
}

/**
 * 模式 1：多行粘贴或单 .txt 导入 Access Token（Web / Codex）。
 * 去除首尾空白、空行、`#` 注释行并按精确值去重；错误绝不回显凭据原文。
 */
export function parseAccessTokenLines(
  rawText: string,
  line: ChatGPTImportLine,
): ParseImportOutcome {
  const nonCommentLines = rawText
    .split(/\r?\n/)
    .map((lineText) => lineText.trim())
    .filter((lineText) => lineText.length > 0 && !lineText.startsWith('#'))

  if (nonCommentLines.length === 0) {
    return {
      ok: false,
      error: '未检测到有效的 Access Token 行（已忽略空行与 # 注释行）。',
    }
  }

  const unique: string[] = []
  const seen = new Set<string>()
  let dedupedCount = 0
  for (const token of nonCommentLines) {
    if (seen.has(token)) {
      dedupedCount += 1
      continue
    }
    seen.add(token)
    unique.push(token)
  }

  const defaultType = line === 'codex' ? 'plus' : 'free'
  const items: AccountCreateItemInput[] = unique.map((accessToken) => ({
    accessToken,
    channelId: 'chatgpt',
    sourceType: line,
    accountType: defaultType,
  }))

  return {
    ok: true,
    preview: {
      items,
      totalRawCandidates: nonCommentLines.length,
      dedupedCount,
      withRefreshCount: 0,
      cookieCount: 0,
      sessionCount: 0,
    },
  }
}

/**
 * 模式 2：粘贴 Session JSON（单对象 / 数组 / 自动提取 accounts|items|data|results）。
 * 按 Access 去重并合并后出现的非空字段；错误仅报受控原因，绝不回显原文。
 */
export function parseSessionJsonInput(
  rawText: string,
  line: ChatGPTImportLine,
): ParseImportOutcome {
  const trimmed = rawText.trim()
  if (!trimmed) {
    return { ok: false, error: '请先粘贴 Session JSON 内容。' }
  }

  let parsed: unknown
  try {
    parsed = JSON.parse(trimmed)
  } catch {
    return { ok: false, error: 'Session JSON 语法无效，请检查括号与引号格式。' }
  }

  if (!parsed || typeof parsed !== 'object') {
    return { ok: false, error: 'Session JSON 根节点必须是 JSON 对象或数组。' }
  }

  const rawRecords = collectStructuredRecordsFromJson(parsed)
  if (rawRecords.length === 0) {
    return {
      ok: false,
      error: 'Session JSON 中未找到包含有效 access_token / accessToken 的账号条目。',
    }
  }

  const { merged, dedupedCount } = dedupeAndMergeStructuredRecords(rawRecords)
  const items = toChatGPTCreateItems(merged, line)
  const withRefreshCount = items.filter((item) => Boolean(item.refreshToken)).length

  return {
    ok: true,
    preview: {
      items,
      totalRawCandidates: rawRecords.length,
      dedupedCount,
      withRefreshCount,
      cookieCount: 0,
      sessionCount: 0,
    },
  }
}

/**
 * 模式 3：多选 CPA JSON 文件本地解析与合并。
 * 任一文件为空、JSON 语法错误或不含有效条目时，整次解析立即报错停止（报文件序号与名称，不回显凭据）。
 */
export function parseCpaJsonFiles(
  files: readonly LocalFilePayload[],
  line: ChatGPTImportLine,
): ParseImportOutcome {
  if (files.length === 0) {
    return { ok: false, error: '请至少选择一个 .json 文件。' }
  }

  const collected: StructuredChatGPTRecord[] = []

  for (let index = 0; index < files.length; index += 1) {
    const file = files[index]!
    const fileLabel = `第 ${index + 1} 个文件（${file.name || '未命名.json'}）`
    const trimmed = file.text.trim()
    if (!trimmed) {
      return { ok: false, error: `${fileLabel} 为空文件，已中止本次导入。` }
    }

    let parsed: unknown
    try {
      parsed = JSON.parse(trimmed)
    } catch {
      return { ok: false, error: `${fileLabel} JSON 解析失败，已中止本次导入。` }
    }

    if (!parsed || typeof parsed !== 'object') {
      return {
        ok: false,
        error: `${fileLabel} 根节点不是 JSON 对象或数组，已中止本次导入。`,
      }
    }

    const fileRecords = collectStructuredRecordsFromJson(parsed)
    if (fileRecords.length === 0) {
      return {
        ok: false,
        error: `${fileLabel} 中未找到有效 access_token 条目，已中止本次导入。`,
      }
    }

    collected.push(...fileRecords)
  }

  const { merged, dedupedCount } = dedupeAndMergeStructuredRecords(collected)
  const items = toChatGPTCreateItems(merged, line)
  const withRefreshCount = items.filter((item) => Boolean(item.refreshToken)).length

  return {
    ok: true,
    preview: {
      items,
      totalRawCandidates: collected.length,
      dedupedCount,
      withRefreshCount,
      cookieCount: 0,
      sessionCount: 0,
    },
  }
}

/**
 * 判断单行积分渠道凭据归类：
 * - auto：含分号 `;` 或以 `key=value` 开头识别为 cookie，否则识别为 session_token；
 * - session_token / cookie：按手动强制模式归类。
 */
export function classifyCookieChannelLine(
  rawLine: string,
  fieldMode: CookieCredentialFieldMode,
): { kind: 'cookie'; cookie: string } | { kind: 'session'; sessionToken: string } {
  const trimmed = rawLine.trim()
  if (fieldMode === 'cookie') {
    return { kind: 'cookie', cookie: trimmed }
  }
  if (fieldMode === 'session_token') {
    return { kind: 'session', sessionToken: trimmed }
  }
  if (trimmed.includes(';') || /^[a-zA-Z0-9_.-]+=[^\s]+/.test(trimmed)) {
    return { kind: 'cookie', cookie: trimmed }
  }
  return { kind: 'session', sessionToken: trimmed }
}

/**
 * 模式 4 / 5：Vivify 或 igly 多行/单 .txt 凭据解析，严格固定所属渠道。
 */
export function parseCookieChannelLines(
  rawText: string,
  channel: 'vivify' | 'igly',
  fieldMode: CookieCredentialFieldMode,
): ParseImportOutcome {
  const channelLabel = channel === 'igly' ? 'igly' : 'Vivify'
  const lines = rawText
    .split(/\r?\n/)
    .map((lineText) => lineText.trim())
    .filter((lineText) => lineText.length > 0 && !lineText.startsWith('#'))

  if (lines.length === 0) {
    return {
      ok: false,
      error: `未检测到有效的 ${channelLabel} 凭据行（已忽略空行与 # 注释行）。`,
    }
  }

  const seen = new Set<string>()
  let dedupedCount = 0
  let cookieCount = 0
  let sessionCount = 0
  const items: AccountCreateItemInput[] = []

  for (const line of lines) {
    if (seen.has(line)) {
      dedupedCount += 1
      continue
    }
    seen.add(line)
    const classified = classifyCookieChannelLine(line, fieldMode)
    if (classified.kind === 'cookie') {
      cookieCount += 1
      items.push({
        cookie: classified.cookie,
        channelId: channel,
        sourceType: channel,
        accountType: channel,
      })
    } else {
      sessionCount += 1
      items.push({
        sessionToken: classified.sessionToken,
        channelId: channel,
        sourceType: channel,
        accountType: channel,
      })
    }
  }

  return {
    ok: true,
    preview: {
      items,
      totalRawCandidates: lines.length,
      dedupedCount,
      withRefreshCount: 0,
      cookieCount,
      sessionCount,
    },
  }
}

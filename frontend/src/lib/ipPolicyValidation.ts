/**
 * 业务级 IP/CIDR 多行输入严格校验与版本判断纯函数库。
 *
 * 与 Go 后端 `internal/auth/ip_policy.go`（`netip.ParseAddr` / `netip.ParsePrefix` / `parseIPOrCIDR`）
 * 语义严格对齐，供 F3（应用密钥单钥名单）与 F5（全局访问控制与可信代理）共同复用：
 * - 统一 `\r\n` / `\r` 为 `\n`，容许末尾换行，整框为空（或仅末尾换行无内容）代表清空 `[]`；
 * - 绝不静默修剪非法条目；精确报告字段名与 1-indexed 行号；
 * - 拒绝内部空行、首尾空白、IPv6 Zone ID（`%eth0` 等）、非法 IPv4/IPv6、越界 CIDR 前缀、
 *   前导零、多余斜杠、非数字前缀及非法 IPv4-mapped IPv6 CIDR（`::ffff:` 前缀 `< 96`）；
 * - 仅做前端即时定位提示，最终规范化与去重仍以服务端返回值为准。
 */

export interface IpListValidationError {
  readonly field: string
  /** 1-indexed 行号 */
  readonly line: number
  readonly raw: string
  readonly reason: string
  readonly message: string
}

export interface IpListParseResult {
  readonly valid: boolean
  readonly entries: string[]
  readonly errors: IpListValidationError[]
}

export type SingleIpValidationResult =
  | { readonly valid: true; readonly family: 'ipv4' | 'ipv6'; readonly isCidr: boolean }
  | { readonly valid: false; readonly reason: string }

const IPV4_CHARS_RE = /^[0-9.]+$/
const IPV4_OCTET_RE = /^(?:0|[1-9]\d{0,2})$/
const IPV6_CHARS_RE = /^[0-9a-fA-F:.]+$/
const IPV6_HEXTET_RE = /^[0-9a-fA-F]{1,4}$/
const CIDR_PREFIX_RE = /^(?:0|[1-9]\d*)$/

/**
 * 校验持久化策略/密钥/代理域版本号：仅接受非负安全整数（明确包含 `0`）。
 */
export function isValidGeneration(value: unknown): value is number {
  return (
    typeof value === 'number' &&
    Number.isInteger(value) &&
    Number.isSafeInteger(value) &&
    value >= 0
  )
}

/**
 * 严格解析 IPv4（对齐 Go `netip.ParseAddr`：必须 4 段十进制 0–255，禁止前导零）。
 */
function parseStrictIpv4(addr: string): [number, number, number, number] | null {
  if (!addr || !IPV4_CHARS_RE.test(addr)) return null
  const parts = addr.split('.')
  if (parts.length !== 4) return null

  const octets: [number, number, number, number] = [0, 0, 0, 0]
  for (let i = 0; i < 4; i += 1) {
    const part = parts[i]
    if (part === undefined || !IPV4_OCTET_RE.test(part)) return null
    const num = Number(part)
    if (num < 0 || num > 255) return null
    octets[i] = num
  }
  return octets
}

function parseIpv6Side(
  side: string,
  allowTrailingIpv4: boolean,
): { ok: true; words: number[] } | { ok: false } {
  if (side === '') {
    return { ok: true, words: [] }
  }
  if (side.startsWith(':') || side.endsWith(':')) {
    return { ok: false }
  }
  const tokens = side.split(':')
  const words: number[] = []
  for (let i = 0; i < tokens.length; i += 1) {
    const token = tokens[i]
    if (!token) return { ok: false }
    if (token.includes('.')) {
      // 嵌套 IPv4 仅允许出现在整个 IPv6 地址的最后一段
      if (!allowTrailingIpv4 || i !== tokens.length - 1) {
        return { ok: false }
      }
      const v4 = parseStrictIpv4(token)
      if (!v4) return { ok: false }
      words.push((v4[0] << 8) | v4[1], (v4[2] << 8) | v4[3])
    } else {
      if (!IPV6_HEXTET_RE.test(token)) return { ok: false }
      words.push(parseInt(token, 16))
    }
  }
  return { ok: true, words }
}

/**
 * 严格解析 IPv6（对齐 Go `netip.ParseAddr`：最多一处 `::` 且至少压缩 1 组 16-bit，支持尾部 IPv4 映射）。
 */
function parseStrictIpv6(addr: string): { words: number[]; is4In6: boolean } | null {
  if (!addr || !addr.includes(':') || !IPV6_CHARS_RE.test(addr)) return null
  if (addr.includes(':::')) return null

  const halves = addr.split('::')
  if (halves.length > 2) return null

  const hasCompression = halves.length === 2
  let words: number[]

  if (!hasCompression) {
    const fullSide = halves[0] ?? ''
    const parsed = parseIpv6Side(fullSide, true)
    if (!parsed.ok || parsed.words.length !== 8) return null
    words = parsed.words
  } else {
    const leftSide = halves[0] ?? ''
    const rightSide = halves[1] ?? ''
    const left = parseIpv6Side(leftSide, false)
    const right = parseIpv6Side(rightSide, true)
    if (!left.ok || !right.ok) return null
    const explicitCount = left.words.length + right.words.length
    // `::` 必须至少压缩一组全零 16-bit 字段
    if (explicitCount > 7) return null
    const zeroCount = 8 - explicitCount
    words = [...left.words, ...new Array<number>(zeroCount).fill(0), ...right.words]
  }

  const is4In6 =
    words[0] === 0 &&
    words[1] === 0 &&
    words[2] === 0 &&
    words[3] === 0 &&
    words[4] === 0 &&
    words[5] === 0xffff

  return { words, is4In6 }
}

/**
 * 严格校验单条 IPv4 / IPv6 地址或 CIDR 网段。
 */
export function validateSingleIpOrCidr(raw: string): SingleIpValidationResult {
  if (raw === '') {
    return { valid: false, reason: '存在空行，每行必须填写一条有效的 IP 或 CIDR' }
  }
  if (raw.trim() !== raw) {
    return { valid: false, reason: '不能包含首尾空白字符' }
  }
  if (raw.includes('%')) {
    return { valid: false, reason: '不支持 IPv6 区域标识（%zone）' }
  }

  if (raw.includes('/')) {
    const parts = raw.split('/')
    if (parts.length !== 2) {
      return { valid: false, reason: 'CIDR 格式错误：包含多余的斜杠 "/"' }
    }
    const [addrPart, prefixPart] = parts
    if (!addrPart) {
      return { valid: false, reason: 'CIDR 缺少 IP 地址部分' }
    }
    if (!prefixPart) {
      return { valid: false, reason: 'CIDR 缺少前缀长度' }
    }
    if (!CIDR_PREFIX_RE.test(prefixPart)) {
      return { valid: false, reason: 'CIDR 前缀长度必须为不含前导零的非负整数' }
    }

    const bits = Number(prefixPart)
    const ipv4 = parseStrictIpv4(addrPart)
    if (ipv4) {
      if (bits < 0 || bits > 32) {
        return { valid: false, reason: 'IPv4 CIDR 前缀长度必须在 0–32 之间' }
      }
      return { valid: true, family: 'ipv4', isCidr: true }
    }

    const ipv6 = parseStrictIpv6(addrPart)
    if (ipv6) {
      if (bits < 0 || bits > 128) {
        return { valid: false, reason: 'IPv6 CIDR 前缀长度必须在 0–128 之间' }
      }
      if (ipv6.is4In6 && bits < 96) {
        return { valid: false, reason: 'IPv4 映射 IPv6（::ffff:）CIDR 前缀长度必须在 96–128 之间' }
      }
      return { valid: true, family: 'ipv6', isCidr: true }
    }

    return { valid: false, reason: '无效的 IPv4 或 IPv6 地址' }
  }

  if (parseStrictIpv4(raw)) {
    return { valid: true, family: 'ipv4', isCidr: false }
  }
  if (parseStrictIpv6(raw)) {
    return { valid: true, family: 'ipv6', isCidr: false }
  }
  return { valid: false, reason: '无效的 IPv4/IPv6 地址或 CIDR 网段' }
}

/**
 * 统一多行文本换行并移除末尾纯换行（不修剪每行内容与首尾空格），用于脏检查基线比对。
 */
export function normalizeIpTextareaForCompare(rawText: string | null | undefined): string {
  return String(rawText ?? '').replace(/\r\n?/g, '\n').replace(/\n+$/, '')
}

/**
 * 解析并逐行校验多行 IPv4/IPv6/CIDR 输入框文本。
 *
 * - 整框为空或仅含末尾换行时返回 `{ valid: true, entries: [], errors: [] }`；
 * - 任一行非法均返回精确的字段名与 1-indexed 行号错误，且 `entries` 返回空数组，绝不静默丢弃或修剪条目。
 */
export function parseAndValidateIpListText(
  rawText: string | null | undefined,
  fieldLabel: string,
): IpListParseResult {
  const withoutTrailingNewlines = normalizeIpTextareaForCompare(rawText)
  if (withoutTrailingNewlines === '') {
    return { valid: true, entries: [], errors: [] }
  }

  const lines = withoutTrailingNewlines.split('\n')
  const entries: string[] = []
  const errors: IpListValidationError[] = []

  for (let idx = 0; idx < lines.length; idx += 1) {
    const raw = lines[idx] ?? ''
    const line = idx + 1
    const result = validateSingleIpOrCidr(raw)
    if (!result.valid) {
      errors.push({
        field: fieldLabel,
        line,
        raw,
        reason: result.reason,
        message: `${fieldLabel} 第 ${line} 行：${result.reason}`,
      })
    } else {
      entries.push(raw)
    }
  }

  return {
    valid: errors.length === 0,
    entries: errors.length === 0 ? entries : [],
    errors,
  }
}

/**
 * 将服务端返回的 IP/CIDR 数组格式化为多行文本。
 */
export function formatIpListToText(entries: readonly string[] | null | undefined): string {
  if (!Array.isArray(entries) || entries.length === 0) return ''
  return entries.join('\n')
}

/**
 * 精确比对两组 IP/CIDR 字符串数组是否一致（保序逐项比较）。
 */
export function areIpListsEqual(
  a: readonly string[] | null | undefined,
  b: readonly string[] | null | undefined,
): boolean {
  const left = Array.isArray(a) ? a : []
  const right = Array.isArray(b) ? b : []
  if (left.length !== right.length) return false
  for (let i = 0; i < left.length; i += 1) {
    if (left[i] !== right[i]) return false
  }
  return true
}

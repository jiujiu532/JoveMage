import type { AccountRouteLine } from '@/contracts/console'
import type { AccountChannel, AccountEffectiveStatus } from './routes'

export function formatChannelLabel(channel: AccountChannel): string {
  switch (channel) {
    case 'chatgpt':
      return 'ChatGPT'
    case 'vivify':
      return 'Vivify'
    case 'igly':
      return 'igly'
  }
}

export function formatRouteLineLabel(routeLine: AccountRouteLine): string {
  switch (routeLine) {
    case 'web':
      return 'Web'
    case 'codex':
      return 'Codex'
    case 'vivify':
      return 'Vivify'
    case 'igly':
      return 'igly'
  }
}

export function formatAccountStatusLabel(
  status: AccountEffectiveStatus,
): string {
  switch (status) {
    case 'normal':
      return '正常'
    case 'limited':
      return '限流'
    case 'abnormal':
      return '异常'
    case 'disabled':
      return '禁用'
  }
}

const UTC_PLUS_8_OFFSET_MS = 8 * 60 * 60 * 1000

function parseTimestampToUtc8Iso(ts: string | null | undefined): string | null {
  if (!ts) return null
  const trimmed = ts.trim()
  if (!trimmed) return null
  // 已为 "YYYY-MM-DD HH:mm:ss" 形式的展示串时直接保留
  if (/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/.test(trimmed)) {
    return trimmed
  }
  const parsed = Date.parse(trimmed)
  if (Number.isNaN(parsed)) return null
  const shifted = new Date(parsed + UTC_PLUS_8_OFFSET_MS)
  return shifted.toISOString().slice(0, 19).replace('T', ' ')
}

/**
 * 严格按 UTC+8 输出短时间 HH:mm:ss，不依赖浏览器本地时区。
 */
export function formatUtc8ShortTime(ts: string | null | undefined): string {
  if (!ts) return '—'
  const utc8 = parseTimestampToUtc8Iso(ts)
  if (utc8) return utc8.slice(11, 19)
  if (ts.includes(' ')) {
    return ts.split(' ').at(-1) ?? ts
  }
  return ts
}

/**
 * 严格按 UTC+8 输出日期时间（YYYY-MM-DD HH:mm 或含秒），不依赖浏览器本地时区。
 */
export function formatUtc8DateTime(
  ts: string | null | undefined,
  options?: { includeSeconds?: boolean },
): string {
  if (!ts) return '—'
  const utc8 = parseTimestampToUtc8Iso(ts)
  if (!utc8) return ts
  return options?.includeSeconds ? utc8 : utc8.slice(0, 16)
}

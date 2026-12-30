import { sanitizeSafeErrorText } from '@/api/schemas'
import {
  ConsoleServiceError,
  type RuntimeLogItem,
  type SystemLogItem,
  type SystemLogsScope,
} from '@/contracts/console'
import { formatUtc8DateTime } from '@/lib/formatters'
import {
  composePrivateMediaUrl,
  extractControlledMarkdownImageUrls,
} from '@/lib/mediaPaths'

export type LogBadgeVariant =
  | 'normal'
  | 'limited'
  | 'abnormal'
  | 'info'
  | 'neutral'
  | 'primary'
  | 'disabled'

export function formatLogScopeLabel(scope: SystemLogsScope): string {
  return scope === 'sql' ? 'SQL 全集' : '当前窗口'
}

export function formatLogTypeLabel(type: string | undefined): string {
  const normalized = String(type ?? '')
    .trim()
    .toLowerCase()
  if (normalized === 'call') return '调用日志'
  if (normalized === 'account') return '账号日志'
  if (normalized === 'all') return '全部类型'
  return normalized || '调用日志'
}

export function formatLogStatusMeta(
  status: string | undefined,
  statusCode?: number | null,
): { label: string; variant: LogBadgeVariant } {
  const normalized = String(status ?? '')
    .trim()
    .toLowerCase()
  if (
    normalized === 'success' ||
    normalized === 'ok' ||
    normalized === 'succeeded' ||
    (typeof statusCode === 'number' && statusCode >= 200 && statusCode < 300)
  ) {
    return {
      label: typeof statusCode === 'number' ? `成功 (${statusCode})` : '成功',
      variant: 'normal',
    }
  }
  if (normalized === 'limited' || statusCode === 429) {
    return {
      label: typeof statusCode === 'number' ? `限流 (${statusCode})` : '限流',
      variant: 'limited',
    }
  }
  if (
    normalized === 'failed' ||
    normalized === 'error' ||
    (typeof statusCode === 'number' && statusCode >= 400)
  ) {
    return {
      label: typeof statusCode === 'number' ? `失败 (${statusCode})` : '失败',
      variant: 'abnormal',
    }
  }
  return { label: normalized || '记录', variant: 'neutral' }
}

export function formatRuntimeLevelMeta(level: string | undefined): {
  label: string
  variant: LogBadgeVariant
} {
  const normalized = String(level ?? '')
    .trim()
    .toLowerCase()
  switch (normalized) {
    case 'error':
    case 'fatal':
    case 'critical':
      return { label: 'ERROR', variant: 'abnormal' }
    case 'warn':
    case 'warning':
      return { label: 'WARN', variant: 'limited' }
    case 'debug':
      return { label: 'DEBUG', variant: 'neutral' }
    case 'info':
    default:
      return { label: 'INFO', variant: 'info' }
  }
}

export function formatLogTimestampUtc8(ts: string | null | undefined): string {
  return formatUtc8DateTime(ts, { includeSeconds: true })
}

export function formatLogDurationMs(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) {
    return '—'
  }
  if (ms < 1000) return `${Math.round(ms)} ms`
  if (ms < 10_000) return `${(ms / 1000).toFixed(2)} s`
  return `${(ms / 1000).toFixed(1)} s`
}

export function resolveSafeLogErrorMessage(
  err: unknown,
  fallback = '读取日志数据失败，请稍后重试。',
): string {
  if (err instanceof ConsoleServiceError) {
    if (err.kind === 'maintenance' || err.status === 503) {
      return sanitizeSafeErrorText(err.message) ?? '日志存储读取暂不可用，请稍后重试。'
    }
    return sanitizeSafeErrorText(err.message) ?? fallback
  }
  if (err instanceof Error) {
    return sanitizeSafeErrorText(err.message) ?? fallback
  }
  return fallback
}

export function formatRuntimeLogLine(item: RuntimeLogItem): string {
  const ts = item.time || '—'
  const lvl = (item.level || 'INFO').toUpperCase()
  const src = item.source ? `[${item.source}]` : ''
  return `${ts} [${lvl}]${src ? ` ${src}` : ''} ${item.message}`.trim()
}

/**
 * 递归剥离敏感令牌字段（如 `resolution_token`），防止在脱敏 JSON 展示/复制/导出中残留。
 * 超过最大递归深度（depth > 8）时直接截断返回 `'[TRUNCATED]'`，绝不原样透出深层未脱敏对象。
 */
export function stripForbiddenTokensDeep(value: unknown, depth = 0): unknown {
  if (depth > 8) return '[TRUNCATED]'
  if (value === null || value === undefined) return value
  if (Array.isArray(value)) {
    return value.map((entry) => stripForbiddenTokensDeep(entry, depth + 1))
  }
  if (typeof value === 'object') {
    const out: Record<string, unknown> = {}
    for (const [key, entry] of Object.entries(
      value as Record<string, unknown>,
    )) {
      const lower = key.toLowerCase()
      if (lower === 'resolution_token' || lower === 'resolutiontoken') {
        continue
      }
      out[key] = stripForbiddenTokensDeep(entry, depth + 1)
    }
    return out
  }
  return value
}

/**
 * 提取系统日志详情中经同源白名单校验的受控私图地址列表（绝不放行未校验外链）。
 */
export function extractSafeDetailImageUrls(log: SystemLogItem): string[] {
  const seen = new Set<string>()
  const result: string[] = []

  const appendSafe = (candidate: string) => {
    const composed = composePrivateMediaUrl(candidate)
    if (!composed || seen.has(composed)) return
    seen.add(composed)
    result.push(composed)
  }

  if (Array.isArray(log.detail?.urls)) {
    for (const url of log.detail.urls) {
      if (typeof url === 'string' && url.trim()) {
        appendSafe(url)
      }
    }
  }

  const textSources = [
    log.summary,
    log.detail?.requestText,
    log.detail?.requestTextFull,
    log.detail?.upstreamMessagePreview,
    log.detail?.rawUpstreamMessage,
  ]
  for (const text of textSources) {
    if (typeof text !== 'string' || !text) continue
    for (const url of extractControlledMarkdownImageUrls(text)) {
      if (!seen.has(url)) {
        seen.add(url)
        result.push(url)
      }
    }
  }

  return result
}

/**
 * 触发本地脱敏 JSON Blob 下载并立即 revoke Object URL。
 */
export function triggerJsonBlobDownload(
  filename: string,
  payload: unknown,
): void {
  const serialized = JSON.stringify(payload, null, 2)
  const blob = new Blob([serialized], {
    type: 'application/json;charset=utf-8',
  })
  const objectUrl = URL.createObjectURL(blob)
  try {
    const anchor = document.createElement('a')
    anchor.href = objectUrl
    anchor.download = filename
    anchor.rel = 'noopener noreferrer'
    anchor.style.display = 'none'
    document.body.appendChild(anchor)
    anchor.click()
    anchor.remove()
  } finally {
    URL.revokeObjectURL(objectUrl)
  }
}

export async function copyTextSafely(text: string): Promise<boolean> {
  if (!text) return false
  if (
    typeof navigator !== 'undefined' &&
    navigator.clipboard &&
    typeof navigator.clipboard.writeText === 'function'
  ) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      // 回落到 execCommand
    }
  }
  if (typeof document === 'undefined') return false
  const textarea = document.createElement('textarea')
  textarea.value = text
  textarea.setAttribute('readonly', '')
  textarea.style.position = 'fixed'
  textarea.style.opacity = '0'
  document.body.appendChild(textarea)
  textarea.select()
  try {
    return document.execCommand('copy')
  } catch {
    return false
  } finally {
    textarea.remove()
  }
}

export interface ScopedFetchingStore {
  subscribe: (listener: () => void) => () => void
  getSnapshot: () => string
  set: (activeScopeKey: string) => void
}

/**
 * 轻量外部请求状态槽（与 MonitorPage 同模式）：
 * 避免在 useEffect 启动请求时同步 setState 触发 React 19 cascading renders。
 */
export function createScopedFetchingStore(): ScopedFetchingStore {
  let activeScope = ''
  const listeners = new Set<() => void>()
  return {
    subscribe(listener) {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    getSnapshot() {
      return activeScope
    },
    set(next) {
      if (activeScope === next) return
      activeScope = next
      for (const listener of listeners) {
        listener()
      }
    },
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

export function restoreFocusSafely(
  primary: HTMLElement | null,
  fallbackSelector?: string,
): void {
  if (isFocusableElement(primary)) {
    primary.focus({ preventScroll: true })
    primary.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
    return
  }
  if (fallbackSelector && typeof document !== 'undefined') {
    const candidates = document.querySelectorAll<HTMLElement>(fallbackSelector)
    for (const candidate of candidates) {
      if (isFocusableElement(candidate)) {
        candidate.focus({ preventScroll: true })
        candidate.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
        return
      }
    }
  }
  if (typeof document !== 'undefined') {
    const heading = document.getElementById('console-page-heading')
    if (heading) {
      heading.focus({ preventScroll: true })
    }
  }
}

import apiClient from './client'
import {
  readBrowserPathRuntime,
  resolveRuntimeApiBase,
} from '../lib/runtimePaths.ts'
import type {
  ChannelSettingsEntry,
  ImageErrorMessages,
  ImageStorageSettings,
  ProxyRuntimeSettings,
  Settings,
  SettingsUpdateResponse,
  WebDAVStorageNode,
} from '@/types/api'

export type RawSettings = Record<string, any>

export interface WebDAVTestRequest {
  node_id?: string
  url: string
  root_path: string
  username: string
  password?: string
}

export interface WebDAVTestResponse {
  ok: boolean
  status_code?: number
  root_exists?: boolean
  latency_ms?: number
  message: string
}

export interface ImageStorageTestResult {
  ok: boolean
  status?: number
  error?: string | null
}

export interface ImageStorageSyncResult {
  uploaded: number
  skipped: number
  failed: number
}

export interface LocalBackupSummary {
  id: string
  file_name: string
  format_version: string
  created_at: string
  app_version?: string
  schema_version?: number
  source_backend?: string
  mode?: 'data_only' | 'full' | string
  include_images?: boolean
  encrypted?: boolean
  size_bytes: number
  file_count: number
  domain_counts?: Record<string, number>
  domains: string[]
  sha256?: string
  is_safety_snapshot?: boolean
}

export interface LocalBackupListResponse {
  items: LocalBackupSummary[]
  total: number
  format_version: string
  mode?: 'logic' | string
}

export interface LocalBackupCreateRequest {
  include_images?: boolean
  encrypt?: boolean
  passphrase?: string
  confirm_passphrase?: string
}

export interface LocalBackupCreateResponse {
  ok: boolean
  format_version?: string
  item: LocalBackupSummary
}

export interface LocalBackupInspectRequest {
  id?: string
  file_name?: string
  passphrase?: string
}

export interface LogicBackupManifest {
  format_version: string
  backup_id: string
  created_at: string
  app_version: string
  schema_version: number
  source_backend: string
  mode: string
  include_images: boolean
  is_safety_snapshot?: boolean
  domain_counts: Record<string, number>
  image_count: number
  image_bytes: number
}

export interface LocalBackupInspectResponse {
  ok: boolean
  archive_sha256: string
  target_instance_id: string
  target_is_blank: boolean
  encrypted: boolean
  manifest: LogicBackupManifest
  warnings: string[]
  impact_summary: Record<string, any>
}

export interface LocalBackupRestoreRequest {
  id?: string
  file_name?: string
  passphrase?: string
  confirm_overwrite?: boolean
  expected_archive_sha256?: string
  expected_instance_id?: string
  target_data_dir?: string
  target_config_path?: string
}

export interface LocalBackupRestoreResponse {
  ok: boolean
  backup_id: string
  format_version: string
  created_at: string
  app_version?: string
  mode?: string
  include_images?: boolean
  encrypted?: boolean
  source_backend?: string
  target_backend?: string
  target_instance_id?: string
  was_blank_target?: boolean
  archive_sha256?: string
  safety_snapshot_id?: string
  safety_snapshot_file?: string
  restored_counts?: Record<string, number>
  local_images_available?: number
  local_images_missing?: number
  restored_files?: number
  domains?: string[]
}

const DEFAULT_PROXY_RUNTIME_USER_AGENT = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36'

const DEFAULT_IMAGE_ERROR_MESSAGES: ImageErrorMessages = {
  fallback: '图片生成请求失败，请稍后重试。',
  quota: '图片账号额度已用完，请稍后再试或联系管理员。',
  no_account: '当前图片账号暂不可用，可能是账号池、并发或上游波动，请稍后重试。',
  local_busy: '当前没有可用的图片账号或账号并发已满，请稍后重试。',
  unsupported_model: '当前模型不支持图片生成，请检查 model 参数。',
  poll_timeout: '图片任务暂未返回结果，可能仍在排队或上游处理较慢，请重试。',
  stream_interrupted: '图片生成连接中断，可能是上游服务繁忙或网络波动，请重试。',
  connection_failed: '连接上游图片服务失败，可能是网络或代理波动，请重试。',
  connection_timeout: '连接上游图片服务超时，请稍后重试。',
  token_invalid: '图片生成账号状态异常，请稍后重试。',
  text_reply: '上游返回了文本说明，未生成图片。请调整提示词或重试。',
}

/** 首版唯一保留的三个渠道 ID（与 internal/config/settings.go 严格对齐） */
const RETAINED_CHANNEL_IDS = new Set(['chatgpt', 'vivify', 'igly'])

/**
 * 与 Go internal/config/settings.go settingsUpdateKeys 严格对齐的允许写入键表。
 * 绝不携带任何已移除渠道或已删除模块的字段。
 */
const SETTINGS_SAVE_KEYS = [
  'proxy',
  'fallback_proxy',
  'proxy_runtime',
  'base_url',
  'refresh_account_interval_minute',
  'image_retention_days',
  'log_retention_days',
  'image_model_name',
  'default_upstream_model_name',
  'image_codex_model',
  'image_codex_image_model',
  'image_codex_timeout_secs',
  'image_account_daily_limit',
  'image_poll_timeout_secs',
  'image_stream_timeout_secs',
  'image_poll_interval_secs',
  'image_poll_initial_wait_secs',
  'image_account_concurrency',
  'image_parallel_generation',
  'image_remove_conversation_after_result',
  'image_error_friendly_enabled',
  'image_error_messages',
  'image_settle_enabled',
  'image_check_before_hit_enabled',
  'image_settle_secs',
  'image_timeout_retry_secs',
  'auto_remove_invalid_accounts',
  'auto_remove_rate_limited_accounts',
  'image_upscale_enabled',
  'image_upscale_engine',
  'channels',
  'log_levels',
  'global_system_prompt',
  'sensitive_words',
  'ai_review',
  'image_generation',
  'quota_limits',
  'runtime_capacity',
  'image_storage',
  'backup',
  'chat_completion_cache',
  'third_party_apps',
  'vivify_enabled',
  'vivify_poll_interval_sec',
  'vivify_gen_timeout_sec',
  'vivify_retry_max_attempts',
  'vivify_default_model',
  'vivify_base_url',
  'vivify_credits_ttl_minutes',
] as const

function cleanString(value: unknown): string {
  return String(value || '').trim()
}

function hasControlOrBackslashChar(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    if (code < 0x20 || code === 0x7f || code === 0x5c) return true
    if (code >= 0xd800 && code <= 0xdfff) {
      if (code <= 0xdbff) {
        const next = value.charCodeAt(i + 1)
        if (next >= 0xdc00 && next <= 0xdfff) {
          i += 1
          continue
        }
      }
      return true
    }
  }
  return false
}

function hasForbiddenWebDAVEscape(value: string): boolean {
  const lower = value.toLowerCase()
  return (
    lower.includes('%2f') ||
    lower.includes('%5c') ||
    lower.includes('%00') ||
    lower.includes('%3f') ||
    lower.includes('%23') ||
    lower.includes('%2e%2e')
  )
}

export function validateWebDAVPathSegment(seg: string, label = '存储根目录'): string {
  if (!seg || seg === '.' || seg === '..') {
    return `${label}不能包含空段或相对路径段（. / ..）。`
  }
  if (hasControlOrBackslashChar(seg) || seg.includes('/') || seg.includes('?') || seg.includes('#')) {
    return `${label}包含非法字符。`
  }
  if (hasForbiddenWebDAVEscape(seg)) {
    return `${label}包含非法编码序列（%2f/%5c/%2e%2e 等）。`
  }
  let cur = seg
  for (let round = 0; round < 2; round += 1) {
    let decoded: string
    try {
      decoded = decodeURIComponent(cur)
    } catch {
      return `${label}包含无效的百分号编码。`
    }
    if (decoded === '.' || decoded === '..') {
      return `${label}不能包含空段或相对路径段（. / ..）。`
    }
    if (
      hasControlOrBackslashChar(decoded) ||
      decoded.includes('/') ||
      decoded.includes('?') ||
      decoded.includes('#') ||
      hasForbiddenWebDAVEscape(decoded)
    ) {
      return `${label}包含非法编码序列（禁止编码穿越如 %2f/%5c/%2e%2e 或二次编码 %252f/%255c/%252e%252e）。`
    }
    if (decoded === cur) break
    cur = decoded
  }
  return ''
}

export function validateWebDAVRootPath(raw: string): string {
  const text = String(raw ?? '')
  if (hasControlOrBackslashChar(text) || text.includes('?') || text.includes('#')) {
    return '存储根目录不允许包含控制字符、反斜杠（\\）、? 或 #。'
  }
  const clean = text.trim()
  if (!clean) return ''
  if (hasForbiddenWebDAVEscape(clean)) {
    return '存储根目录包含非法编码序列（%2f/%5c/%2e%2e 等）。'
  }
  if (clean.includes('//')) {
    return '存储根目录不能包含双斜杠（//）或空路径段。'
  }
  const trimmed = clean.replace(/^\/+|\/+$/g, '')
  if (!trimmed) return ''
  for (const seg of trimmed.split('/')) {
    const err = validateWebDAVPathSegment(seg, '存储根目录')
    if (err) return err
  }
  return ''
}

export function validatePublicBaseUrl(raw: string): string {
  const text = String(raw ?? '')
  if (hasControlOrBackslashChar(text)) {
    return '对外公开访问前缀包含非法字符（控制字符或反斜杠）。'
  }
  const trimmed = text.trim()
  if (!trimmed) return ''
  if (/\s/.test(trimmed)) {
    return '对外公开访问前缀不能包含空白字符。'
  }
  if (trimmed.includes('?') || trimmed.includes('#')) {
    return '对外公开访问前缀不允许包含查询参数（?）或片段标识（#）。'
  }
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return '对外公开访问前缀须为合法的 http:// 或 https:// URL。'
  }
  const protocol = parsed.protocol.toLowerCase()
  if (protocol !== 'http:' && protocol !== 'https:') {
    return '对外公开访问前缀仅支持 http:// 或 https:// 协议。'
  }
  if (!parsed.host || !parsed.hostname) {
    return '对外公开访问前缀缺少有效的主机地址。'
  }
  const schemeIdx = trimmed.indexOf('://')
  const authority = schemeIdx >= 0 ? trimmed.slice(schemeIdx + 3).split('/')[0] : ''
  if (parsed.username || parsed.password || authority.includes('@')) {
    return '对外公开访问前缀禁止内嵌用户名或密码。'
  }
  if (parsed.search || parsed.hash) {
    return '对外公开访问前缀不允许包含查询参数（?）或片段标识（#）。'
  }
  return ''
}

function numberValue(value: unknown, fallback: number, min?: number, max?: number) {
  if (
    value === null ||
    value === undefined ||
    typeof value === 'boolean' ||
    (typeof value === 'string' && value.trim() === '')
  ) {
    return fallback
  }
  const parsed = Number(value)
  let next = Number.isFinite(parsed) ? parsed : fallback
  if (typeof min === 'number') next = Math.max(min, next)
  if (typeof max === 'number') next = Math.min(max, next)
  return next
}

function boolValue(value: unknown, fallback: boolean) {
  if (typeof value === 'boolean') return value
  if (typeof value === 'string') {
    const raw = value.trim().toLowerCase()
    if (['1', 'true', 'yes', 'on'].includes(raw)) return true
    if (['0', 'false', 'no', 'off'].includes(raw)) return false
  }
  if (value == null) return fallback
  return Boolean(value)
}

function cloneRawSettings<T>(value: T | null | undefined): RawSettings {
  return JSON.parse(JSON.stringify(value || {})) as RawSettings
}

function cloneJsonValue<T>(value: T): T {
  if (typeof value === 'undefined') return value
  return JSON.parse(JSON.stringify(value)) as T
}

export function normalizeThirdPartyApps(raw: unknown): Settings['third_party_apps'] {
  const source = raw && typeof raw === 'object' ? raw as RawSettings : {}
  const infiniteCanvas = source.infinite_canvas && typeof source.infinite_canvas === 'object'
    ? source.infinite_canvas as RawSettings
    : {}
  return {
    infinite_canvas: {
      enabled: boolValue(infiniteCanvas.enabled, false),
      url: cleanString(infiniteCanvas.url) || 'https://canvas.best',
    },
  }
}

export function normalizeProxyRuntime(raw: unknown): ProxyRuntimeSettings {
  const source = raw && typeof raw === 'object' ? raw as RawSettings : {}
  const clearance = source.clearance && typeof source.clearance === 'object'
    ? source.clearance as RawSettings
    : {}

  const egressMode = cleanString(source.egress_mode).toLowerCase()
  const clearanceMode = cleanString(clearance.mode).toLowerCase()
  const statusCodes = Array.isArray(source.reset_session_status_codes)
    ? source.reset_session_status_codes
      .map((item) => Number(item))
      .filter((item) => Number.isInteger(item) && item >= 100 && item <= 599)
    : []

  return {
    enabled: boolValue(source.enabled, false),
    egress_mode: egressMode === 'single_proxy' ? 'single_proxy' : 'direct',
    proxy_url: cleanString(source.proxy_url),
    resource_proxy_url: cleanString(source.resource_proxy_url),
    skip_ssl_verify: boolValue(source.skip_ssl_verify, false),
    reset_session_status_codes: statusCodes.length ? Array.from(new Set(statusCodes)) : [403],
    clearance: {
      enabled: boolValue(clearance.enabled, false),
      mode: ['manual', 'flaresolverr'].includes(clearanceMode) ? clearanceMode as ProxyRuntimeSettings['clearance']['mode'] : 'none',
      cf_cookies: cleanString(clearance.cf_cookies),
      cf_clearance: cleanString(clearance.cf_clearance),
      has_cf_cookies: boolValue(clearance.has_cf_cookies, false),
      has_cf_clearance: boolValue(clearance.has_cf_clearance, false),
      user_agent: cleanString(clearance.user_agent) || DEFAULT_PROXY_RUNTIME_USER_AGENT,
      browser: cleanString(clearance.browser) || 'chrome',
      flaresolverr_url: cleanString(clearance.flaresolverr_url),
      timeout_sec: numberValue(clearance.timeout_sec, 60, 1),
      refresh_interval: numberValue(clearance.refresh_interval, 3600, 60),
      warm_up_on_start: boolValue(clearance.warm_up_on_start, false),
    },
  }
}

function normalizeImageErrorMessages(raw: unknown): ImageErrorMessages {
  const source = raw && typeof raw === 'object' ? raw as RawSettings : {}
  return Object.fromEntries(
    Object.entries(DEFAULT_IMAGE_ERROR_MESSAGES).map(([key, fallback]) => [
      key,
      cleanString(source[key]) || fallback,
    ]),
  ) as ImageErrorMessages
}

/** 三态布尔：null/缺省=跟随全局；true/false=渠道覆盖 */
function triBoolValue(value: unknown): boolean | null | undefined {
  if (value === undefined) return undefined
  if (value === null) return null
  if (typeof value === 'string' && value.trim().toLowerCase() === 'null') return null
  return boolValue(value, false)
}

function trimTrailingSlash(value: unknown): string {
  return cleanString(value).replace(/\/+$/, '')
}

function normalizeChannelSettingsEntry(raw: unknown): ChannelSettingsEntry {
  const source = raw && typeof raw === 'object' ? raw as RawSettings : {}
  const entry: ChannelSettingsEntry = {}
  if ('enabled' in source) {
    entry.enabled = boolValue(source.enabled, false)
  }
  if ('auto_remove_invalid' in source) {
    entry.auto_remove_invalid = triBoolValue(source.auto_remove_invalid) ?? null
  }
  if ('auto_remove_exhausted' in source) {
    entry.auto_remove_exhausted = triBoolValue(source.auto_remove_exhausted) ?? null
  }
  if ('probe_interval_minutes' in source && source.probe_interval_minutes != null && source.probe_interval_minutes !== '') {
    entry.probe_interval_minutes = Math.trunc(numberValue(source.probe_interval_minutes, 5, 1))
  }
  if ('base_url' in source) {
    const v = trimTrailingSlash(source.base_url)
    if (v) entry.base_url = v
  }
  if ('default_model' in source) {
    entry.default_model = cleanString(source.default_model)
  }
  if ('poll_interval_sec' in source && source.poll_interval_sec != null && source.poll_interval_sec !== '') {
    entry.poll_interval_sec = Math.trunc(numberValue(source.poll_interval_sec, 2, 1))
  }
  if ('gen_timeout_sec' in source && source.gen_timeout_sec != null && source.gen_timeout_sec !== '') {
    entry.gen_timeout_sec = Math.trunc(numberValue(source.gen_timeout_sec, 180, 1))
  }
  if ('retry_max_attempts' in source && source.retry_max_attempts != null && source.retry_max_attempts !== '') {
    entry.retry_max_attempts = Math.trunc(numberValue(source.retry_max_attempts, 3, 1))
  }
  if ('credits_ttl_minutes' in source && source.credits_ttl_minutes != null && source.credits_ttl_minutes !== '') {
    entry.credits_ttl_minutes = Math.trunc(numberValue(source.credits_ttl_minutes, 30, 1))
  }
  return entry
}

function normalizeChannelsMap(raw: unknown): NonNullable<Settings['channels']> {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {}
  const result: NonNullable<Settings['channels']> = {}
  for (const [key, value] of Object.entries(raw as RawSettings)) {
    const id = cleanString(key).toLowerCase()
    if (!RETAINED_CHANNEL_IDS.has(id)) continue
    result[id] = normalizeChannelSettingsEntry(value)
  }
  return result
}

function cloneChannelsForSave(raw: Settings['channels'] | undefined): RawSettings {
  const source = raw && typeof raw === 'object' ? raw : {}
  const payload: RawSettings = {}
  for (const [key, value] of Object.entries(source)) {
    const id = cleanString(key).toLowerCase()
    if (!RETAINED_CHANNEL_IDS.has(id) || !value || typeof value !== 'object') continue
    const entry: RawSettings = {}
    if (typeof value.enabled === 'boolean') {
      entry.enabled = value.enabled
    }
    if ('auto_remove_invalid' in value) {
      entry.auto_remove_invalid = value.auto_remove_invalid == null ? null : Boolean(value.auto_remove_invalid)
    }
    if ('auto_remove_exhausted' in value) {
      entry.auto_remove_exhausted = value.auto_remove_exhausted == null ? null : Boolean(value.auto_remove_exhausted)
    }
    if (typeof value.probe_interval_minutes === 'number' && Number.isFinite(value.probe_interval_minutes)) {
      entry.probe_interval_minutes = Math.trunc(Math.max(1, value.probe_interval_minutes))
    }
    if (typeof value.base_url === 'string' && value.base_url.trim()) {
      entry.base_url = value.base_url.trim().replace(/\/+$/, '')
    }
    if (typeof value.default_model === 'string') {
      entry.default_model = value.default_model.trim()
    }
    if (typeof value.poll_interval_sec === 'number' && Number.isFinite(value.poll_interval_sec)) {
      entry.poll_interval_sec = Math.trunc(Math.max(1, value.poll_interval_sec))
    }
    if (typeof value.gen_timeout_sec === 'number' && Number.isFinite(value.gen_timeout_sec)) {
      entry.gen_timeout_sec = Math.trunc(Math.max(1, value.gen_timeout_sec))
    }
    if (typeof value.retry_max_attempts === 'number' && Number.isFinite(value.retry_max_attempts)) {
      entry.retry_max_attempts = Math.trunc(Math.max(1, value.retry_max_attempts))
    }
    if (typeof value.credits_ttl_minutes === 'number' && Number.isFinite(value.credits_ttl_minutes)) {
      entry.credits_ttl_minutes = Math.trunc(Math.max(1, value.credits_ttl_minutes))
    }
    payload[id] = entry
  }
  return payload
}

export function normalizeImageStorage(
  raw: unknown,
  fallbackLocalRetentionDays?: unknown,
): ImageStorageSettings {
  const source = raw && typeof raw === 'object' ? raw as RawSettings : {}
  const rawMode = cleanString(source.mode).toLowerCase()
  let mode: ImageStorageSettings['mode'] = rawMode === 'webdav' || rawMode === 'both' ? rawMode : 'local'
  const enabled = mode === 'local' ? false : boolValue(source.enabled, true)
  if (!enabled) {
    mode = 'local'
  }

  const rawNodes = Array.isArray(source.nodes) ? source.nodes : []
  const nodes: WebDAVStorageNode[] = rawNodes
    .filter((item): item is RawSettings => Boolean(item && typeof item === 'object'))
    .map((item) => ({
      id: cleanString(item.id),
      name: cleanString(item.name),
      url: cleanString(item.url).replace(/\/+$/, ''),
      root_path: cleanString(item.root_path).replace(/^\/+|\/+$/g, '') || 'jovemage/images',
      username: cleanString(item.username),
      password: cleanString(item.password),
      has_password: boolValue(item.has_password, false),
      enabled: boolValue(item.enabled, true),
    }))

  const hasExplicitLocalRetention = !(
    source.local_retention_days === null ||
    source.local_retention_days === undefined ||
    typeof source.local_retention_days === 'boolean' ||
    (typeof source.local_retention_days === 'string' && source.local_retention_days.trim() === '')
  )
  const localRetentionRaw = hasExplicitLocalRetention
    ? source.local_retention_days
    : fallbackLocalRetentionDays
  const normalized: ImageStorageSettings = {
    enabled,
    mode,
    default_node_id: cleanString(source.default_node_id),
    nodes,
    local_retention_days: Math.trunc(numberValue(localRetentionRaw, 15, 0)),
    webdav_retention_days: Math.trunc(numberValue(source.webdav_retention_days, 0, 0)),
    thumbnail_retention_days: Math.trunc(numberValue(source.thumbnail_retention_days, 15, 0)),
    webdav_auto_cleanup: boolValue(source.webdav_auto_cleanup, false),
    public_base_url: cleanString(source.public_base_url).replace(/\/+$/, ''),
  }

  if (typeof source.webdav_url === 'string' && source.webdav_url.trim()) {
    normalized.webdav_url = cleanString(source.webdav_url).replace(/\/+$/, '')
  }
  if (typeof source.webdav_username === 'string' && source.webdav_username.trim()) {
    normalized.webdav_username = cleanString(source.webdav_username)
  }
  if (typeof source.webdav_password === 'string' && source.webdav_password.trim()) {
    normalized.webdav_password = cleanString(source.webdav_password)
  }
  if (source.has_webdav_password !== undefined) {
    normalized.has_webdav_password = boolValue(source.has_webdav_password, false)
  }
  if (typeof source.webdav_root_path === 'string' && source.webdav_root_path.trim()) {
    normalized.webdav_root_path = cleanString(source.webdav_root_path).replace(/^\/+|\/+$/g, '')
  }

  return normalized
}

export function normalizeSettings(raw: RawSettings | null | undefined): Settings {
  const source = { ...(raw || {}) }
  const basic = source.basic && typeof source.basic === 'object' ? source.basic : {}
  const imageStorage = source.image_storage && typeof source.image_storage === 'object' ? source.image_storage : {}
  const aiReview = source.ai_review && typeof source.ai_review === 'object' ? source.ai_review : {}
  const backup = source.backup && typeof source.backup === 'object' ? source.backup : {}
  const backupInclude = backup.include && typeof backup.include === 'object' ? backup.include : {}
  const thirdPartyApps = normalizeThirdPartyApps(source.third_party_apps)
  const proxyRuntime = normalizeProxyRuntime(source.proxy_runtime)
  const channels = normalizeChannelsMap(source.channels)

  // 确保 igly 块在表单编辑时具备合理初始默认值
  const iglyRaw = channels.igly || {}
  channels.igly = {
    enabled: boolValue(iglyRaw.enabled, false),
    base_url: cleanString(iglyRaw.base_url).replace(/\/+$/, '') || 'https://igly.ai',
    default_model: cleanString(iglyRaw.default_model) || 'igly-nano-banana-2',
    poll_interval_sec: Math.trunc(numberValue(iglyRaw.poll_interval_sec, 2, 1)),
    gen_timeout_sec: Math.trunc(numberValue(iglyRaw.gen_timeout_sec, 180, 1)),
    retry_max_attempts: Math.trunc(numberValue(iglyRaw.retry_max_attempts, 3, 1)),
    credits_ttl_minutes: Math.trunc(numberValue(iglyRaw.credits_ttl_minutes, 30, 1)),
    auto_remove_invalid: iglyRaw.auto_remove_invalid ?? null,
    auto_remove_exhausted: iglyRaw.auto_remove_exhausted ?? null,
    ...(typeof iglyRaw.probe_interval_minutes === 'number' ? { probe_interval_minutes: iglyRaw.probe_interval_minutes } : {}),
  }

  const vivifyEnabled = boolValue(source.vivify_enabled ?? channels.vivify?.enabled, false)

  return {
    proxy: cleanString(source.proxy ?? basic.proxy),
    fallback_proxy: cleanString(source.fallback_proxy),
    proxy_runtime: proxyRuntime,
    base_url: cleanString(source.base_url ?? basic.base_url),
    refresh_account_interval_minute: numberValue(source.refresh_account_interval_minute, 5, 1),
    image_retention_days: Math.trunc(numberValue(source.image_retention_days ?? basic.image_expire_hours, 15, 0)),
    log_retention_days: numberValue(source.log_retention_days, 30, 1),
    image_model_name: cleanString(source.image_model_name) || 'gpt-image-2.6',
    default_upstream_model_name: cleanString(source.default_upstream_model_name) || 'auto',
    image_codex_model: cleanString(source.image_codex_model) || 'gpt-6-luna',
    image_codex_image_model: cleanString(source.image_codex_image_model) || 'gpt-image-2.6',
    image_codex_timeout_secs: Math.trunc(numberValue(source.image_codex_timeout_secs, 1200, 30, 3600)),
    image_account_daily_limit: Math.trunc(numberValue(source.image_account_daily_limit, 0, 0)),
    image_poll_timeout_secs: Math.trunc(numberValue(source.image_poll_timeout_secs, 300, 1)),
    image_stream_timeout_secs: Math.trunc(numberValue(source.image_stream_timeout_secs, 300, 1)),
    image_poll_interval_secs: Math.trunc(numberValue(source.image_poll_interval_secs, 5, 1)),
    image_poll_initial_wait_secs: Math.trunc(numberValue(source.image_poll_initial_wait_secs, 10, 0)),
    image_account_concurrency: numberValue(source.image_account_concurrency, 3, 1),
    image_parallel_generation: boolValue(source.image_parallel_generation, true),
    image_remove_conversation_after_result: boolValue(source.image_remove_conversation_after_result, false),
    image_error_friendly_enabled: boolValue(source.image_error_friendly_enabled, false),
    image_error_messages: normalizeImageErrorMessages(source.image_error_messages),
    image_settle_enabled: boolValue(source.image_settle_enabled, true),
    image_check_before_hit_enabled: boolValue(source.image_check_before_hit_enabled, true),
    image_settle_secs: numberValue(source.image_settle_secs, 5, 0.5),
    image_timeout_retry_secs: numberValue(source.image_timeout_retry_secs, 30, 1),
    auto_remove_invalid_accounts: boolValue(source.auto_remove_invalid_accounts, false),
    auto_remove_rate_limited_accounts: boolValue(source.auto_remove_rate_limited_accounts, false),
    image_upscale_enabled: boolValue(source.image_upscale_enabled, false),
    image_upscale_engine: (() => {
      const engine = cleanString(source.image_upscale_engine).toLowerCase()
      if (engine === 'pillow_lanczos' || engine === 'sharp_lanczos3') return engine
      return 'sharp_lanczos3'
    })(),
    channels,
    log_levels: Array.isArray(source.log_levels)
      ? source.log_levels.map((item) => cleanString(item).toLowerCase()).filter((item) => ['debug', 'info', 'warning', 'error'].includes(item))
      : [],
    global_system_prompt: cleanString(source.global_system_prompt),
    sensitive_words: Array.isArray(source.sensitive_words)
      ? source.sensitive_words.map((item) => cleanString(item)).filter(Boolean)
      : [],
    ai_review: {
      enabled: boolValue(aiReview.enabled, false),
      base_url: cleanString(aiReview.base_url),
      api_key: cleanString(aiReview.api_key),
      has_api_key: boolValue(aiReview.has_api_key, false),
      model: cleanString(aiReview.model),
      prompt: cleanString(aiReview.prompt),
    },
    basic: {
      ...basic,
      api_key: cleanString(basic.api_key),
      base_url: cleanString(source.base_url ?? basic.base_url),
      proxy: cleanString(source.proxy ?? basic.proxy),
      image_expire_hours: Math.trunc(numberValue(source.image_retention_days ?? basic.image_expire_hours, 15, 0)),
    },
    image_generation: {
      enabled: boolValue(source.image_generation?.enabled, true),
      supported_models: Array.isArray(source.image_generation?.supported_models) ? source.image_generation.supported_models : [],
      model_options: Array.isArray(source.image_generation?.model_options) ? source.image_generation.model_options : [],
      block_rich_output_on_base_chat_models: boolValue(source.image_generation?.block_rich_output_on_base_chat_models, true),
      output_format: source.image_generation?.output_format === 'base64' ? 'base64' : 'url',
      nanobanana_lane: source.image_generation?.nanobanana_lane || 'fast',
      nanobanana_lane_order: Array.isArray(source.image_generation?.nanobanana_lane_order)
        ? source.image_generation.nanobanana_lane_order
        : ['fast'],
    },
    model_catalog: source.model_catalog && typeof source.model_catalog === 'object'
      ? source.model_catalog
      : undefined,
    quota_limits: {
      enabled: boolValue(source.quota_limits?.enabled, true),
      fast_daily_limit: numberValue(source.quota_limits?.fast_daily_limit, -1),
      thinking_daily_limit: numberValue(source.quota_limits?.thinking_daily_limit, -1),
      pro_daily_limit: numberValue(source.quota_limits?.pro_daily_limit, -1),
      image_daily_limit: numberValue(source.quota_limits?.image_daily_limit, -1),
      music_daily_limit: numberValue(source.quota_limits?.music_daily_limit, -1),
      video_daily_limit: numberValue(source.quota_limits?.video_daily_limit, -1),
    },
    runtime_capacity: {
      uvicorn_workers: numberValue(source.runtime_capacity?.uvicorn_workers, 4, 1),
      text_concurrency_limit: numberValue(source.runtime_capacity?.text_concurrency_limit, 120, 1),
      image_concurrency_limit: numberValue(source.runtime_capacity?.image_concurrency_limit, 24, 1),
      request_queue_timeout_seconds: numberValue(source.runtime_capacity?.request_queue_timeout_seconds, 2, 0.1),
    },
    image_storage: normalizeImageStorage(imageStorage, source.image_retention_days ?? basic.image_expire_hours),
    backup: {
      enabled: boolValue(backup.enabled, false),
      provider: 'cloudflare_r2',
      account_id: cleanString(backup.account_id),
      access_key_id: cleanString(backup.access_key_id),
      secret_access_key: cleanString(backup.secret_access_key),
      has_secret_access_key: boolValue(backup.has_secret_access_key, false),
      bucket: cleanString(backup.bucket),
      prefix: cleanString(backup.prefix) || 'backups',
      interval_minutes: numberValue(backup.interval_minutes, 1440, 1),
      rotation_keep: numberValue(backup.rotation_keep, 10, 0),
      encrypt: boolValue(backup.encrypt, false),
      passphrase: cleanString(backup.passphrase),
      has_passphrase: boolValue(backup.has_passphrase, false),
      include: {
        config: boolValue(backupInclude.config, true),
        logs: boolValue(backupInclude.logs, true),
        dashboard_metrics: boolValue(backupInclude.dashboard_metrics, true),
        image_tasks: boolValue(backupInclude.image_tasks, true),
        accounts_snapshot: boolValue(backupInclude.accounts_snapshot, true),
        auth_keys_snapshot: boolValue(backupInclude.auth_keys_snapshot, true),
        images: boolValue(backupInclude.images, false),
      },
    },
    chat_completion_cache: source.chat_completion_cache && typeof source.chat_completion_cache === 'object'
      ? source.chat_completion_cache
      : undefined,
    third_party_apps: {
      infinite_canvas: {
        enabled: thirdPartyApps.infinite_canvas.enabled,
        url: thirdPartyApps.infinite_canvas.url,
      },
    },
    vivify_enabled: vivifyEnabled,
    vivify_poll_interval_sec: Math.trunc(numberValue(source.vivify_poll_interval_sec, 2, 1)),
    vivify_gen_timeout_sec: numberValue(source.vivify_gen_timeout_sec, 180, 1),
    vivify_retry_max_attempts: numberValue(source.vivify_retry_max_attempts, 3, 1),
    vivify_default_model: cleanString(source.vivify_default_model) || 'vivify-gpt-image-2',
    vivify_base_url: cleanString(source.vivify_base_url).replace(/\/+$/, '') || 'https://vivify.video',
    vivify_credits_ttl_minutes: numberValue(source.vivify_credits_ttl_minutes, 30, 1),
    proxy_profiles: Array.isArray(source.proxy_profiles) ? source.proxy_profiles : [],
  }
}

export function prepareSettingsForEdit(raw: RawSettings | Settings | null | undefined): Settings {
  return normalizeSettings(cloneRawSettings(raw))
}

function serializeImageStorageForSave(
  raw: ImageStorageSettings | undefined,
  fallbackLocalRetentionDays?: unknown,
): RawSettings {
  const storage = cloneRawSettings(normalizeImageStorage(raw, fallbackLocalRetentionDays))
  // 保存多节点配置时剔除过时的顶层单组兼容字段，避免回传冗余旧键
  if (Array.isArray(storage.nodes)) {
    delete storage.webdav_url
    delete storage.webdav_username
    delete storage.webdav_password
    delete storage.has_webdav_password
    delete storage.webdav_root_path
  }
  return storage
}

function toBackendSettings(settings: Settings): RawSettings {
  const normalized = prepareSettingsForEdit(settings)
  const payload: RawSettings = {
    proxy: cleanString(normalized.proxy),
    fallback_proxy: cleanString(normalized.fallback_proxy),
    proxy_runtime: normalizeProxyRuntime(normalized.proxy_runtime),
    base_url: cleanString(normalized.base_url),
    refresh_account_interval_minute: numberValue(normalized.refresh_account_interval_minute, 5, 1),
    image_retention_days: Math.trunc(numberValue(normalized.image_retention_days, 15, 0)),
    log_retention_days: numberValue(normalized.log_retention_days, 30, 1),
    image_model_name: cleanString(normalized.image_model_name) || 'gpt-image-2.6',
    default_upstream_model_name: cleanString(normalized.default_upstream_model_name) || 'auto',
    image_codex_model: cleanString(normalized.image_codex_model) || 'gpt-6-luna',
    image_codex_image_model: cleanString(normalized.image_codex_image_model) || 'gpt-image-2.6',
    image_codex_timeout_secs: Math.trunc(numberValue(normalized.image_codex_timeout_secs, 1200, 30, 3600)),
    image_account_daily_limit: Math.trunc(numberValue(normalized.image_account_daily_limit, 0, 0)),
    image_poll_timeout_secs: Math.trunc(numberValue(normalized.image_poll_timeout_secs, 300, 1)),
    image_stream_timeout_secs: Math.trunc(numberValue(normalized.image_stream_timeout_secs, 300, 1)),
    image_poll_interval_secs: Math.trunc(numberValue(normalized.image_poll_interval_secs, 5, 1)),
    image_poll_initial_wait_secs: Math.trunc(numberValue(normalized.image_poll_initial_wait_secs, 10, 0)),
    image_account_concurrency: numberValue(normalized.image_account_concurrency, 3, 1),
    image_parallel_generation: boolValue(normalized.image_parallel_generation, true),
    image_remove_conversation_after_result: boolValue(normalized.image_remove_conversation_after_result, false),
    image_error_friendly_enabled: boolValue(normalized.image_error_friendly_enabled, false),
    image_error_messages: cloneRawSettings(normalized.image_error_messages),
    image_settle_enabled: boolValue(normalized.image_settle_enabled, true),
    image_check_before_hit_enabled: boolValue(normalized.image_check_before_hit_enabled, true),
    image_settle_secs: numberValue(normalized.image_settle_secs, 5, 0.5),
    image_timeout_retry_secs: numberValue(normalized.image_timeout_retry_secs, 30, 1),
    auto_remove_invalid_accounts: boolValue(normalized.auto_remove_invalid_accounts, false),
    auto_remove_rate_limited_accounts: boolValue(normalized.auto_remove_rate_limited_accounts, false),
    image_upscale_enabled: boolValue(normalized.image_upscale_enabled, false),
    image_upscale_engine: (() => {
      const engine = cleanString(normalized.image_upscale_engine).toLowerCase()
      if (engine === 'pillow_lanczos' || engine === 'sharp_lanczos3') return engine
      return 'sharp_lanczos3'
    })(),
    channels: cloneChannelsForSave(normalized.channels),
    log_levels: Array.isArray(normalized.log_levels) ? [...normalized.log_levels] : [],
    global_system_prompt: cleanString(normalized.global_system_prompt),
    sensitive_words: Array.isArray(normalized.sensitive_words) ? [...normalized.sensitive_words] : [],
    ai_review: cloneRawSettings(normalized.ai_review),
    image_generation: cloneRawSettings(normalized.image_generation),
    quota_limits: cloneRawSettings(normalized.quota_limits),
    runtime_capacity: cloneRawSettings(normalized.runtime_capacity),
    image_storage: serializeImageStorageForSave(normalized.image_storage, normalized.image_retention_days),
    backup: cloneRawSettings(normalized.backup),
    chat_completion_cache: cloneRawSettings(normalized.chat_completion_cache),
    third_party_apps: cloneRawSettings(normalized.third_party_apps),
    vivify_enabled: boolValue(normalized.vivify_enabled, false),
    vivify_poll_interval_sec: Math.trunc(numberValue(normalized.vivify_poll_interval_sec, 2, 1)),
    vivify_gen_timeout_sec: numberValue(normalized.vivify_gen_timeout_sec, 180, 1),
    vivify_retry_max_attempts: numberValue(normalized.vivify_retry_max_attempts, 3, 1),
    vivify_default_model: cleanString(normalized.vivify_default_model) || 'vivify-gpt-image-2',
    vivify_base_url: cleanString(normalized.vivify_base_url).replace(/\/+$/, '') || 'https://vivify.video',
    vivify_credits_ttl_minutes: numberValue(normalized.vivify_credits_ttl_minutes, 30, 1),
  }
  return payload
}

export function prepareSettingsForSave(settings: Settings): RawSettings {
  return toBackendSettings(settings)
}

export function prepareSettingsPatch(settings: Settings, baseline?: Settings | null): RawSettings {
  const next = toBackendSettings(settings)
  if (!baseline) return next
  const previous = toBackendSettings(baseline)
  return Object.fromEntries(
    SETTINGS_SAVE_KEYS
      .filter((key) => JSON.stringify(next[key]) !== JSON.stringify(previous[key]))
      .map((key) => [key, cloneJsonValue(next[key])]),
  )
}

export const settingsApi = {
  async get() {
    const response = await apiClient.get<never, { config: RawSettings }>('/api/settings')
    return normalizeSettings(response.config)
  },

  async update(settings: Settings): Promise<SettingsUpdateResponse> {
    const response = await apiClient.post<RawSettings, { config: RawSettings }>('/api/settings', toBackendSettings(settings))
    return {
      status: 'ok',
      message: 'saved',
      config: normalizeSettings(response.config),
    }
  },

  async updatePartial(payload: RawSettings): Promise<SettingsUpdateResponse> {
    const response = await apiClient.post<RawSettings, { config: RawSettings }>('/api/settings', cloneRawSettings(payload))
    return {
      status: 'ok',
      message: 'saved',
      config: normalizeSettings(response.config),
    }
  },

  testWebDAVNode: (payload: WebDAVTestRequest) =>
    apiClient.post<WebDAVTestRequest, WebDAVTestResponse>('/api/storage/webdav/test', payload, {
      timeout: 30000,
    }),

  listBackups: () =>
    apiClient.get<never, LocalBackupListResponse>('/api/backups'),

  createBackup: (payload: LocalBackupCreateRequest = {}) =>
    apiClient.post<LocalBackupCreateRequest, LocalBackupCreateResponse>('/api/backups', payload),

  uploadBackup: (file: File) => {
    const form = new FormData()
    form.append('file', file)
    return apiClient.post<FormData, LocalBackupCreateResponse>('/api/backups/upload', form, {
      headers: { 'Content-Type': 'multipart/form-data' },
      timeout: 300000,
    })
  },

  inspectBackup: (payload: LocalBackupInspectRequest) =>
    apiClient.post<LocalBackupInspectRequest, LocalBackupInspectResponse>('/api/backups/inspect', payload, {
      timeout: 120000,
    }),

  restoreBackup: (payload: LocalBackupRestoreRequest) =>
    apiClient.post<LocalBackupRestoreRequest, LocalBackupRestoreResponse>('/api/backups/restore', payload, {
      timeout: 300000,
    }),

  backupDownloadUrl: (
    idOrFileName: string,
    runtimeOptions?: { envApiUrl?: string | null; mountBase?: string | null },
  ) => {
    const apiBase = resolveRuntimeApiBase(runtimeOptions ?? readBrowserPathRuntime())
    return `${apiBase}/api/backups/${encodeURIComponent(idOrFileName)}/download`
  },
}

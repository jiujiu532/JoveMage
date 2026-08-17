import apiClient from './client'
import type { ChannelSettingsEntry, DomainBanRule, ImageErrorMessages, ProxyRuntimeSettings, Settings, SettingsUpdateResponse } from '@/types/api'

export type RawSettings = Record<string, any>

export interface BackupTestResult {
  ok: boolean
  status?: number
  error?: string | null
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

export interface BackupState {
  running?: boolean
  last_status?: string
  last_started_at?: string
  last_finished_at?: string
  last_object_key?: string
  last_error?: string
}

export interface BackupItem {
  key: string
  name?: string
  size?: number
  size_bytes?: number
  last_modified?: string
  encrypted?: boolean
}

export interface BackupRunResult {
  key: string
  size: number
  encrypted: boolean
}

export type ThirdPartyAppsSettings = Settings['third_party_apps']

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

/** 公共本地 Turnstile solver 默认地址（对齐 services.solver.registry）。 */
const TURNSTILE_DEFAULT_SOLVER_URLS = ['http://127.0.0.1:5072']

const SETTINGS_SAVE_KEYS = [
  'proxy',
  'fallback_proxy',
  'proxy_runtime',
  'base_url',
  'refresh_account_interval_minute',
  'image_retention_days',
  'log_retention_days',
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
  'public_display',
  'image_generation',
  'quota_limits',
  'runtime_capacity',
  'image_storage',
  'backup',
  'chat_completion_cache',
  'third_party_apps',
  'firefly_enabled',
  'firefly_gen_timeout_sec',
  'firefly_poll_interval_sec',
  'firefly_retry_max_attempts',
  'firefly_refresh_interval_hours',
  'firefly_default_model',
  'firefly_video_enabled',
  'firefly_video_poll_interval_sec',
  'firefly_video_timeout_sec',
  'firefly_video_default_model',
  'vivify_enabled',
  'vivify_poll_interval_sec',
  'vivify_gen_timeout_sec',
  'vivify_retry_max_attempts',
  'vivify_default_model',
  'vivify_base_url',
  'vivify_credits_ttl_minutes',
  'gptimage2_enabled',
  'gptimage2_poll_interval_sec',
  'gptimage2_gen_timeout_sec',
  'gptimage2_retry_max_attempts',
  'gptimage2_base_url',
  'gptimage2_credits_ttl_minutes',
  'domain_ban_rules',
  'turnstile',
] as const

function cleanString(value: unknown): string {
  return String(value || '').trim()
}

function numberValue(value: unknown, fallback: number, min?: number) {
  const parsed = Number(value)
  const next = Number.isFinite(parsed) ? parsed : fallback
  return typeof min === 'number' ? Math.max(min, next) : next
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

export function normalizeThirdPartyApps(raw: unknown): ThirdPartyAppsSettings {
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

function normalizeBanRuleList(raw: unknown): DomainBanRule[] {
  if (!Array.isArray(raw)) return []
  return raw
    .map((item, index) => {
      const source = item && typeof item === 'object' ? item as RawSettings : {}
      const match = cleanString(source.match)
      if (!match) return null
      const id = cleanString(source.id) || undefined
      return {
        ...(id ? { id } : { id: `rule_${index + 1}` }),
        match,
        enabled: boolValue(source.enabled, true),
      }
    })
    .filter((item): item is NonNullable<typeof item> => Boolean(item))
}

/** 自定义拉黑规则按渠道分桶：{global:[], chatgpt:[], vivify:[]...}；旧全局 list 迁移归 chatgpt */
function normalizeDomainBanRules(raw: unknown): Settings['domain_ban_rules'] {
  if (Array.isArray(raw)) {
    return { global: [], chatgpt: normalizeBanRuleList(raw) }
  }
  if (raw && typeof raw === 'object') {
    const result: Record<string, DomainBanRule[]> = {}
    for (const [bucket, items] of Object.entries(raw as Record<string, unknown>)) {
      const key = String(bucket || '').trim().toLowerCase()
      if (!key) continue
      result[key] = normalizeBanRuleList(items)
    }
    if (!result.global) result.global = []
    if (!result.chatgpt) result.chatgpt = []
    return result
  }
  return { global: [], chatgpt: [] }
}

function normalizeSolverUrls(raw: unknown): string[] {
  let items: string[] = []
  if (Array.isArray(raw)) {
    items = raw.map((item) => String(item || '').trim())
  } else if (typeof raw === 'string') {
    items = raw.split(/[\n,]+/).map((item) => item.trim())
  }
  const urls = items
    .map((item) => item.replace(/\/+$/, ''))
    .filter(Boolean)
  return urls.length ? Array.from(new Set(urls)) : [...TURNSTILE_DEFAULT_SOLVER_URLS]
}

/** 本地 Turnstile solver 配置归一化：solver_urls 兼容 list/CSV。 */
function normalizeTurnstile(raw: unknown): Settings['turnstile'] {
  const source = raw && typeof raw === 'object' ? raw as RawSettings : {}
  return { solver_urls: normalizeSolverUrls(source.solver_urls) }
}

/** 本地 Turnstile solver 配置序列化。 */
function serializeTurnstile(settings: Settings['turnstile'] | undefined): RawSettings {
  const source = settings || {} as Settings['turnstile']
  const urls = Array.isArray(source.solver_urls)
    ? source.solver_urls
      .map((item) => String(item || '').trim().replace(/\/+$/, ''))
      .filter(Boolean)
    : []
  return { solver_urls: urls }
}

/** 三态布尔：null/缺省=跟随全局；true/false=渠道覆盖 */
function triBoolValue(value: unknown): boolean | null | undefined {
  if (value === undefined) return undefined
  if (value === null) return null
  if (typeof value === 'string' && value.trim().toLowerCase() === 'null') return null
  return boolValue(value, false)
}

/** 模型价格表：模型 → 非负 USD。空/坏数据 → {}（无价格信息，面板用渠道默认价展示）。 */
function normalizePriceMap(raw: unknown): Record<string, number> {
  if (raw && typeof raw === 'object' && !Array.isArray(raw)) {
    const result: Record<string, number> = {}
    for (const [key, value] of Object.entries(raw as Record<string, unknown>)) {
      const name = cleanString(key)
      if (!name) continue
      const num = Number(value)
      if (!Number.isFinite(num) || num < 0) continue
      result[name] = num
    }
    return result
  }
  return {}
}

/** 可空数值：''/null/非法 → null（未知，不预筛）；合法数字 → number；未定义保持未定义。 */
function nullableNumber(value: unknown): number | null | undefined {
  if (value === undefined) return undefined
  if (value === null || value === '') return null
  const num = Number(value)
  return Number.isFinite(num) ? num : null
}

function normalizeTurnstileMode(value: unknown): ChannelSettingsEntry['turnstile'] {
  const mode = cleanString(value).toLowerCase()
  return ['none', 'detect', 'manual', 'flaresolverr'].includes(mode)
    ? mode as NonNullable<ChannelSettingsEntry['turnstile']>
    : 'none'
}

/** Turnstile 求解方式归一化：local/manual/flaresolverr 合法；其余/空 → ''（未设）。 */
function normalizeTurnstileSolver(value: unknown): NonNullable<ChannelSettingsEntry['turnstile_solver']> {
  const solver = cleanString(value).toLowerCase()
  return ['local', 'manual', 'flaresolverr'].includes(solver)
    ? solver as NonNullable<ChannelSettingsEntry['turnstile_solver']>
    : ''
}

/** 去掉字符串尾斜杠（URL 规范化）；非字符串原样返回 null 标记。 */
function trimTrailingSlash(value: unknown): string {
  return cleanString(value).replace(/\/+$/, '')
}

function normalizeChannelSettingsEntry(raw: unknown): Settings['channels'] extends Record<string, infer T> | undefined ? T : never {
  const source = raw && typeof raw === 'object' ? raw as RawSettings : {}
  const entry: NonNullable<Settings['channels']>[string] = {}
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
  // new-api 图片渠道（elss / tokshub）nested-only 配置
  // 空字符串 URL = 未配，省略该键（后端 channel_config 遇空串会覆盖站点默认，故空=不写）
  if ('control_base' in source) {
    const v = trimTrailingSlash(source.control_base)
    if (v) entry.control_base = v
  }
  if ('api_base' in source) {
    const v = trimTrailingSlash(source.api_base)
    if (v) entry.api_base = v
  }
  if ('default_model' in source) {
    entry.default_model = cleanString(source.default_model)
  }
  if ('upstream_model' in source) {
    entry.upstream_model = cleanString(source.upstream_model)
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
  if ('quota_divisor' in source && source.quota_divisor != null && source.quota_divisor !== '') {
    entry.quota_divisor = Math.trunc(numberValue(source.quota_divisor, 500000, 1))
  }
  if ('model_prices' in source) {
    entry.model_prices = normalizePriceMap(source.model_prices)
  }
  if ('default_price_usd' in source) {
    entry.default_price_usd = nullableNumber(source.default_price_usd)
  }
  if ('turnstile' in source) {
    entry.turnstile = normalizeTurnstileMode(source.turnstile)
  }
  if ('turnstile_solver' in source) {
    entry.turnstile_solver = normalizeTurnstileSolver(source.turnstile_solver)
  }
  if ('turnstile_site_key' in source) {
    entry.turnstile_site_key = cleanString(source.turnstile_site_key)
  }
  if ('turnstile_manual_token' in source) {
    entry.turnstile_manual_token = cleanString(source.turnstile_manual_token)
  }
  if ('flaresolverr_url' in source) {
    entry.flaresolverr_url = cleanString(source.flaresolverr_url)
  }
  return entry
}

/**
 * new-api 渠道（elss / tokshub）条目 = 嵌套 channels.<id> 规范化 + 旧平铺键兜底。
 * 兼容旧配置：nested 字段优先，缺失时读 <id>_* 平铺键（只读兼容，不反向写平铺）。
 * 键名与认证层契约一致（control_base / api_base），绝不写 base_url 或 toks。
 * 平铺特例：api_base 的旧平铺键是 <id>_base_url（后端 channel_value 的 base_url→api_base 别名）。
 */
function normalizeNewApiChannelEntry(
  raw: unknown,
  flat: RawSettings,
  channelId: string,
): NonNullable<Settings['channels']>[string] | undefined {
  const entry = normalizeChannelSettingsEntry(raw)
  const flatKey = (name: string) => `${channelId}_${name}`
  let hasAny = Object.keys(entry).length > 0

  const setFlat = (nestedKey: keyof NonNullable<Settings['channels']>[string], name: string, apply: (value: unknown) => void) => {
    if (entry[nestedKey] !== undefined) return
    const key = name === 'api_base' ? flatKey('base_url') : flatKey(name)
    if (!(key in flat)) return
    apply(flat[key])
    hasAny = true
  }

  setFlat('enabled', 'enabled', (v) => { entry.enabled = boolValue(v, false) })
  setFlat('control_base', 'control_base', (v) => { entry.control_base = trimTrailingSlash(v) })
  setFlat('api_base', 'api_base', (v) => { entry.api_base = trimTrailingSlash(v) })
  setFlat('default_model', 'default_model', (v) => { entry.default_model = cleanString(v) })
  setFlat('upstream_model', 'upstream_model', (v) => { entry.upstream_model = cleanString(v) })
  setFlat('gen_timeout_sec', 'gen_timeout_sec', (v) => { entry.gen_timeout_sec = Math.trunc(numberValue(v, 180, 1)) })
  setFlat('retry_max_attempts', 'retry_max_attempts', (v) => { entry.retry_max_attempts = Math.trunc(numberValue(v, 3, 1)) })
  setFlat('credits_ttl_minutes', 'credits_ttl_minutes', (v) => { entry.credits_ttl_minutes = Math.trunc(numberValue(v, 30, 1)) })
  setFlat('quota_divisor', 'quota_divisor', (v) => { entry.quota_divisor = Math.trunc(numberValue(v, 500000, 1)) })
  setFlat('model_prices', 'model_prices', (v) => { entry.model_prices = normalizePriceMap(v) })
  setFlat('default_price_usd', 'default_price_usd', (v) => { entry.default_price_usd = nullableNumber(v) })

  return hasAny ? entry : undefined
}

function normalizeChannelsMap(raw: unknown): NonNullable<Settings['channels']> {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return {}
  const result: NonNullable<Settings['channels']> = {}
  for (const [key, value] of Object.entries(raw as RawSettings)) {
    const id = cleanString(key).toLowerCase()
    if (!id) continue
    result[id] = normalizeChannelSettingsEntry(value)
  }
  return result
}

function cloneChannelsForSave(raw: Settings['channels'] | undefined): RawSettings {
  const source = raw && typeof raw === 'object' ? raw : {}
  const payload: RawSettings = {}
  for (const [key, value] of Object.entries(source)) {
    const id = cleanString(key).toLowerCase()
    if (!id || !value || typeof value !== 'object') continue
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
    // new-api 图片渠道（elss / tokshub）nested-only 配置；空串 URL 不写，让后端回落站点默认
    if (typeof value.control_base === 'string' && value.control_base.trim()) {
      entry.control_base = value.control_base.trim().replace(/\/+$/, '')
    }
    if (typeof value.api_base === 'string' && value.api_base.trim()) {
      entry.api_base = value.api_base.trim().replace(/\/+$/, '')
    }
    if (typeof value.default_model === 'string') {
      entry.default_model = value.default_model.trim()
    }
    if (typeof value.upstream_model === 'string') {
      entry.upstream_model = value.upstream_model.trim()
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
    if (typeof value.quota_divisor === 'number' && Number.isFinite(value.quota_divisor)) {
      entry.quota_divisor = Math.trunc(Math.max(1, value.quota_divisor))
    }
    if (value.model_prices && typeof value.model_prices === 'object' && !Array.isArray(value.model_prices)) {
      const prices: Record<string, number> = {}
      for (const [name, price] of Object.entries(value.model_prices)) {
        const key = String(name || '').trim()
        const num = Number(price)
        if (!key || !Number.isFinite(num) || num < 0) continue
        prices[key] = num
      }
      entry.model_prices = prices
    }
    if (value.default_price_usd !== undefined) {
      entry.default_price_usd = value.default_price_usd === null ? null : Number(value.default_price_usd)
    }
    if (value.turnstile !== undefined) {
      entry.turnstile = normalizeTurnstileMode(value.turnstile)
    }
    if (value.turnstile_solver !== undefined || value.turnstile === 'detect') {
      // detect 模式：求解方式默认并保存 local；其余模式只写已设的合法求解方式（空=未设不写）
      const solver = value.turnstile_solver === undefined ? '' : normalizeTurnstileSolver(value.turnstile_solver)
      const next = value.turnstile === 'detect' && !solver ? 'local' : solver
      if (next) entry.turnstile_solver = next
    }
    if (typeof value.turnstile_site_key === 'string') {
      entry.turnstile_site_key = value.turnstile_site_key.trim()
    }
    if (typeof value.turnstile_manual_token === 'string') {
      entry.turnstile_manual_token = value.turnstile_manual_token.trim()
    }
    if (typeof value.flaresolverr_url === 'string') {
      entry.flaresolverr_url = value.flaresolverr_url.trim()
    }
    payload[id] = entry
  }
  return payload
}

export function normalizeSettings(raw: RawSettings | null | undefined): Settings {
  const source = { ...(raw || {}) }
  const basic = source.basic && typeof source.basic === 'object' ? source.basic : {}
  const publicDisplay = source.public_display && typeof source.public_display === 'object' ? source.public_display : {}
  const imageStorage = source.image_storage && typeof source.image_storage === 'object' ? source.image_storage : {}
  const aiReview = source.ai_review && typeof source.ai_review === 'object' ? source.ai_review : {}
  const backup = source.backup && typeof source.backup === 'object' ? source.backup : {}
  const backupInclude = backup.include && typeof backup.include === 'object' ? backup.include : {}
  const thirdPartyApps = normalizeThirdPartyApps(source.third_party_apps)
  const proxyRuntime = normalizeProxyRuntime(source.proxy_runtime)

  const normalized = {
    ...source,
    proxy: cleanString(source.proxy ?? basic.proxy),
    fallback_proxy: cleanString(source.fallback_proxy),
    proxy_runtime: proxyRuntime,
    base_url: cleanString(source.base_url ?? basic.base_url),
    refresh_account_interval_minute: numberValue(source.refresh_account_interval_minute, 5, 1),
    image_retention_days: numberValue(source.image_retention_days ?? basic.image_expire_hours, 15, 1),
    log_retention_days: numberValue(source.log_retention_days, 30, 1),
    image_poll_timeout_secs: numberValue(source.image_poll_timeout_secs, 120, 1),
    image_stream_timeout_secs: numberValue(source.image_stream_timeout_secs, 300, 1),
    image_poll_interval_secs: numberValue(source.image_poll_interval_secs, 10, 0.5),
    image_poll_initial_wait_secs: numberValue(source.image_poll_initial_wait_secs, 10, 0),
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
    channels: (() => {
      const channels = normalizeChannelsMap(source.channels)
      // new-api 渠道：嵌套 channels.<id> 为权威；旧平铺键仅兜底显示兼容
      const elssEntry = normalizeNewApiChannelEntry(source.channels?.elss, source, 'elss')
      if (elssEntry) channels.elss = elssEntry
      const tokshubEntry = normalizeNewApiChannelEntry(source.channels?.tokshub, source, 'tokshub')
      if (tokshubEntry) channels.tokshub = tokshubEntry
      return channels
    })(),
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
      image_expire_hours: numberValue(source.image_retention_days ?? basic.image_expire_hours, 15, 1),
    },
    public_display: {
      logo_url: cleanString(publicDisplay.logo_url),
      chat_url: cleanString(publicDisplay.chat_url),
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
    image_storage: {
      enabled: boolValue(imageStorage.enabled, false),
      mode: ['webdav', 'both'].includes(cleanString(imageStorage.mode)) ? cleanString(imageStorage.mode) : 'local',
      webdav_url: cleanString(imageStorage.webdav_url),
      webdav_username: cleanString(imageStorage.webdav_username),
      webdav_password: cleanString(imageStorage.webdav_password),
      has_webdav_password: boolValue(imageStorage.has_webdav_password, false),
      webdav_root_path: cleanString(imageStorage.webdav_root_path) || 'jovemage/images',
      public_base_url: cleanString(imageStorage.public_base_url),
    },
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
        register: boolValue(backupInclude.register, true),
        cpa: boolValue(backupInclude.cpa, true),
        sub2api: boolValue(backupInclude.sub2api, true),
        logs: boolValue(backupInclude.logs, true),
        dashboard_metrics: boolValue(backupInclude.dashboard_metrics, true),
        image_tasks: boolValue(backupInclude.image_tasks, true),
        accounts_snapshot: boolValue(backupInclude.accounts_snapshot, true),
        auth_keys_snapshot: boolValue(backupInclude.auth_keys_snapshot, true),
        images: boolValue(backupInclude.images, false),
      },
    },
    third_party_apps: {
      infinite_canvas: {
        enabled: thirdPartyApps.infinite_canvas.enabled,
        url: thirdPartyApps.infinite_canvas.url,
      },
    },
    firefly_enabled: boolValue(source.firefly_enabled, false),
    firefly_gen_timeout_sec: numberValue(source.firefly_gen_timeout_sec, 180, 1),
    firefly_poll_interval_sec: Math.trunc(numberValue(source.firefly_poll_interval_sec, 3, 1)),
    firefly_retry_max_attempts: numberValue(source.firefly_retry_max_attempts, 3, 1),
    firefly_refresh_interval_hours: Math.trunc(numberValue(source.firefly_refresh_interval_hours, 15, 1)),
    firefly_default_model: cleanString(source.firefly_default_model) || 'firefly-nano-banana-pro',
    firefly_video_enabled: boolValue(source.firefly_video_enabled, false),
    firefly_video_poll_interval_sec: Math.trunc(numberValue(source.firefly_video_poll_interval_sec, 3, 1)),
    firefly_video_timeout_sec: numberValue(source.firefly_video_timeout_sec, 600, 1),
    firefly_video_default_model: cleanString(source.firefly_video_default_model) || 'firefly-sora2-4s-16x9',
    vivify_enabled: boolValue(source.vivify_enabled, false),
    vivify_poll_interval_sec: Math.trunc(numberValue(source.vivify_poll_interval_sec, 2, 1)),
    vivify_gen_timeout_sec: numberValue(source.vivify_gen_timeout_sec, 180, 1),
    vivify_retry_max_attempts: numberValue(source.vivify_retry_max_attempts, 3, 1),
    vivify_default_model: cleanString(source.vivify_default_model) || 'vivify-gpt-image-2',
    vivify_base_url: cleanString(source.vivify_base_url).replace(/\/+$/, '') || 'https://vivify.video',
    vivify_credits_ttl_minutes: numberValue(source.vivify_credits_ttl_minutes, 30, 1),
    domain_ban_rules: normalizeDomainBanRules(source.domain_ban_rules),
    proxy_profiles: Array.isArray(source.proxy_profiles) ? source.proxy_profiles : [],
    turnstile: normalizeTurnstile(source.turnstile),
  } as Settings

  return normalized
}

export function prepareSettingsForEdit(raw: RawSettings | Settings | null | undefined): Settings {
  return normalizeSettings(cloneRawSettings(raw))
}

function toBackendSettings(settings: Settings): RawSettings {
  const normalized = prepareSettingsForEdit(settings)
  const payload: RawSettings = {
    proxy: cleanString(normalized.proxy),
    fallback_proxy: cleanString(normalized.fallback_proxy),
    proxy_runtime: normalizeProxyRuntime(normalized.proxy_runtime),
    base_url: cleanString(normalized.base_url),
    refresh_account_interval_minute: numberValue(normalized.refresh_account_interval_minute, 5, 1),
    image_poll_timeout_secs: numberValue(normalized.image_poll_timeout_secs, 120, 1),
    image_stream_timeout_secs: numberValue(normalized.image_stream_timeout_secs, 300, 1),
    image_poll_interval_secs: numberValue(normalized.image_poll_interval_secs, 10, 0.5),
    image_poll_initial_wait_secs: numberValue(normalized.image_poll_initial_wait_secs, 10, 0),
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
    public_display: cloneRawSettings(normalized.public_display),
    image_generation: cloneRawSettings(normalized.image_generation),
    quota_limits: cloneRawSettings(normalized.quota_limits),
    runtime_capacity: cloneRawSettings(normalized.runtime_capacity),
    image_storage: cloneRawSettings(normalized.image_storage),
    backup: cloneRawSettings(normalized.backup),
    chat_completion_cache: cloneRawSettings(normalized.chat_completion_cache),
    third_party_apps: cloneRawSettings(normalized.third_party_apps),
    firefly_enabled: boolValue(normalized.firefly_enabled, false),
    firefly_gen_timeout_sec: numberValue(normalized.firefly_gen_timeout_sec, 180, 1),
    firefly_poll_interval_sec: Math.trunc(numberValue(normalized.firefly_poll_interval_sec, 3, 1)),
    firefly_retry_max_attempts: numberValue(normalized.firefly_retry_max_attempts, 3, 1),
    firefly_refresh_interval_hours: Math.trunc(numberValue(normalized.firefly_refresh_interval_hours, 15, 1)),
    firefly_default_model: cleanString(normalized.firefly_default_model) || 'firefly-nano-banana-pro',
    firefly_video_enabled: boolValue(normalized.firefly_video_enabled, false),
    firefly_video_poll_interval_sec: Math.trunc(numberValue(normalized.firefly_video_poll_interval_sec, 3, 1)),
    firefly_video_timeout_sec: numberValue(normalized.firefly_video_timeout_sec, 600, 1),
    firefly_video_default_model: cleanString(normalized.firefly_video_default_model) || 'firefly-sora2-4s-16x9',
    vivify_enabled: boolValue(normalized.vivify_enabled, false),
    vivify_poll_interval_sec: Math.trunc(numberValue(normalized.vivify_poll_interval_sec, 2, 1)),
    vivify_gen_timeout_sec: numberValue(normalized.vivify_gen_timeout_sec, 180, 1),
    vivify_retry_max_attempts: numberValue(normalized.vivify_retry_max_attempts, 3, 1),
    vivify_default_model: cleanString(normalized.vivify_default_model) || 'vivify-gpt-image-2',
    vivify_base_url: cleanString(normalized.vivify_base_url).replace(/\/+$/, '') || 'https://vivify.video',
    vivify_credits_ttl_minutes: numberValue(normalized.vivify_credits_ttl_minutes, 30, 1),
    gptimage2_enabled: boolValue(normalized.gptimage2_enabled, false),
    gptimage2_poll_interval_sec: Math.trunc(numberValue(normalized.gptimage2_poll_interval_sec, 2, 1)),
    gptimage2_gen_timeout_sec: numberValue(normalized.gptimage2_gen_timeout_sec, 180, 1),
    gptimage2_retry_max_attempts: numberValue(normalized.gptimage2_retry_max_attempts, 3, 1),
    gptimage2_base_url: cleanString(normalized.gptimage2_base_url).replace(/\/+$/, '') || 'https://gptimage2.ai',
    gptimage2_credits_ttl_minutes: numberValue(normalized.gptimage2_credits_ttl_minutes, 30, 1),
    domain_ban_rules: normalizeDomainBanRules(normalized.domain_ban_rules),
    turnstile: serializeTurnstile(normalized.turnstile),
  }
  payload.image_retention_days = numberValue(
    normalized.image_retention_days,
    15,
    1,
  )
  payload.log_retention_days = numberValue(
    normalized.log_retention_days,
    30,
    1,
  )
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
  async getThirdPartyApps() {
    const response = await apiClient.get<never, { third_party_apps: RawSettings }>('/api/third-party-apps')
    return normalizeThirdPartyApps(response.third_party_apps)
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

  testBackup: () =>
    apiClient.post<Record<string, never>, { result: BackupTestResult }>('/api/backup/test', {}),

  listBackups: () =>
    apiClient.get<never, { items: BackupItem[]; state: BackupState; settings: RawSettings }>('/api/backups'),

  runBackup: () =>
    apiClient.post<Record<string, never>, { result: BackupRunResult }>('/api/backups/run', {}),

  deleteBackup: (key: string) =>
    apiClient.post<{ key: string }, { ok: boolean }>('/api/backups/delete', { key }),

  testImageStorage: () =>
    apiClient.post<Record<string, never>, { result: ImageStorageTestResult }>('/api/image-storage/test', {}),

  syncImageStorage: () =>
    apiClient.post<Record<string, never>, { result: ImageStorageSyncResult }>('/api/image-storage/sync', {}),
}

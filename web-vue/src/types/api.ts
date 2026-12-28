// API 类型定义

export type ProxyRuntimeEgressMode = 'direct' | 'single_proxy'
export type ProxyRuntimeClearanceMode = 'none' | 'manual' | 'flaresolverr'

export interface ProxyRuntimeClearance {
  enabled: boolean
  mode: ProxyRuntimeClearanceMode
  cf_cookies: string
  cf_clearance: string
  has_cf_cookies?: boolean
  has_cf_clearance?: boolean
  user_agent: string
  browser: string
  flaresolverr_url: string
  timeout_sec: number
  refresh_interval: number
  warm_up_on_start: boolean
}

export interface ProxyRuntimeSettings {
  enabled: boolean
  egress_mode: ProxyRuntimeEgressMode
  proxy_url: string
  resource_proxy_url: string
  skip_ssl_verify: boolean
  reset_session_status_codes: number[]
  clearance: ProxyRuntimeClearance
}

export interface ProxyRuntimeStatus {
  enabled: boolean
  egress_mode: string
  proxy_source?: string
  has_proxy: boolean
  skip_ssl_verify?: boolean
  clearance_enabled: boolean
  clearance_mode: string
  has_clearance_bundle: boolean
  cached_clearance_hosts: string[]
}

export interface ClearanceTestResult {
  ok: boolean
  status: string
  latency_ms: number
  has_cookies: boolean
  user_agent: string
  error?: string | null
  runtime?: ProxyRuntimeStatus
}

export interface ImageErrorMessages {
  fallback: string
  quota: string
  no_account: string
  local_busy: string
  unsupported_model: string
  poll_timeout: string
  stream_interrupted: string
  connection_failed: string
  connection_timeout: string
  token_invalid: string
  text_reply: string
}

/** 单渠道设置覆盖；布尔为 null/缺省 = 跟随全局默认 */
export interface ChannelSettingsEntry {
  /** 渠道总开关（channels.chatgpt / channels.vivify / channels.igly） */
  enabled?: boolean
  auto_remove_invalid?: boolean | null
  auto_remove_exhausted?: boolean | null
  /** 探活间隔（分钟）；ChatGPT 仍兼容顶层 refresh_account_interval_minute */
  probe_interval_minutes?: number
  /** 渠道服务根地址（如 https://vivify.video 或 https://igly.ai） */
  base_url?: string
  /** 对外默认模型 ID */
  default_model?: string
  /** 任务轮询间隔（秒） */
  poll_interval_sec?: number
  /** 单次生图超时（秒） */
  gen_timeout_sec?: number
  /** 可轮换错误最大换号重试次数 */
  retry_max_attempts?: number
  /** 余额有效期（分钟）：超过则选中该号时顺手刷新一次余额 */
  credits_ttl_minutes?: number
}

export interface WebDAVStorageNode {
  id: string
  name: string
  url: string
  root_path: string
  username: string
  password: string
  has_password?: boolean
  enabled: boolean
}

export interface ImageStorageSettings {
  enabled: boolean
  mode: 'local' | 'webdav' | 'both'
  default_node_id: string
  nodes: WebDAVStorageNode[]
  /** 本地正式原图保留天数（默认 15，0 表示永久保留，按图片创建时间起算） */
  local_retention_days: number
  /** WebDAV 远端原图保留天数（默认 0 永久保留，>0 为有限天数，按首次上传并核验成功时间起算） */
  webdav_retention_days: number
  /** 本地缩略图缓存保留天数（默认 15，0 表示永久保留） */
  thumbnail_retention_days: number
  /** 是否开启 WebDAV 远端过期自动清理（默认关闭） */
  webdav_auto_cleanup: boolean
  public_base_url: string
  // 兼容旧单组字段（可选）
  webdav_url?: string
  webdav_username?: string
  webdav_password?: string
  has_webdav_password?: boolean
  webdav_root_path?: string
}

export interface Settings {
  proxy?: string
  fallback_proxy?: string
  proxy_runtime: ProxyRuntimeSettings
  base_url?: string
  refresh_account_interval_minute?: number
  image_retention_days?: number
  log_retention_days?: number
  /** 对外 `/v1/models` 与 `/v1/images/*` 提供的 ChatGPT 生图模型名 */
  image_model_name: string
  /** ChatGPT 网页线路发给上游的模型参数 */
  default_upstream_model_name: string
  /** Codex 线路顶层编排模型 */
  image_codex_model: string
  /** Codex 画图工具实际使用的模型 */
  image_codex_image_model: string
  /** Codex 生图超时（秒，范围 30–3600） */
  image_codex_timeout_secs: number
  /** 单账号每日生图软上限（北京时间自然日，0 表示不限制） */
  image_account_daily_limit: number
  image_poll_timeout_secs?: number
  image_stream_timeout_secs?: number
  image_poll_interval_secs?: number
  image_poll_initial_wait_secs?: number
  image_account_concurrency?: number
  image_parallel_generation?: boolean
  image_remove_conversation_after_result?: boolean
  image_error_friendly_enabled?: boolean
  image_error_messages: ImageErrorMessages
  image_settle_enabled?: boolean
  image_check_before_hit_enabled?: boolean
  image_settle_secs?: number
  image_timeout_retry_secs?: number
  /** 全局默认：未按渠道覆盖时使用 */
  auto_remove_invalid_accounts?: boolean
  auto_remove_rate_limited_accounts?: boolean
  /** 图片放大（公共）：默认关 */
  image_upscale_enabled?: boolean
  /** sharp_lanczos3 | pillow_lanczos */
  image_upscale_engine?: string
  /**
   * 按保留渠道（chatgpt / vivify / igly）覆盖配置。
   * 三态：true/false 覆盖；null 或缺省 = 跟随全局 auto_remove_*。
   */
  channels?: Record<string, ChannelSettingsEntry>
  log_levels: string[]
  global_system_prompt?: string
  sensitive_words?: string[]
  ai_review: {
    enabled: boolean
    base_url: string
    api_key: string
    has_api_key?: boolean
    model: string
    prompt: string
  }
  basic: {
    api_key?: string
    base_url?: string
    proxy?: string
    image_expire_hours?: number
  }
  image_generation: {
    enabled: boolean
    supported_models: string[]
    model_options?: string[]
    block_rich_output_on_base_chat_models?: boolean
    output_format?: 'base64' | 'url'
    nanobanana_lane?: 'fast' | 'thinking' | 'pro'
    nanobanana_lane_order?: Array<'fast' | 'thinking' | 'pro'>
  }
  model_catalog?: {
    models?: Array<{
      name: string
      display_name?: string
      lane?: string
      kind?: string
      tool_family?: string
      capabilities?: string[]
      endpoints?: string[]
      aliases?: string[]
      enabled?: boolean
      image_default?: boolean
      lane_order?: string[]
    }>
    image_api_models?: string[]
    all_models?: string[]
  }
  quota_limits: {
    enabled: boolean
    fast_daily_limit: number
    thinking_daily_limit: number
    pro_daily_limit: number
    image_daily_limit: number
    music_daily_limit: number
    video_daily_limit: number
  }
  runtime_capacity: {
    uvicorn_workers: number
    text_concurrency_limit: number
    image_concurrency_limit: number
    request_queue_timeout_seconds: number
  }
  image_storage?: ImageStorageSettings
  backup?: {
    enabled: boolean
    provider: string
    account_id: string
    access_key_id: string
    secret_access_key: string
    has_secret_access_key?: boolean
    bucket: string
    prefix: string
    interval_minutes: number
    rotation_keep: number
    encrypt: boolean
    passphrase: string
    has_passphrase?: boolean
    include: Record<string, boolean>
  }
  chat_completion_cache?: {
    enabled: boolean
    ttl_seconds: number
    max_entries: number
    dedupe_inflight: boolean
    stream_cache: boolean
    normalize_messages: boolean
    drop_adjacent_duplicates: boolean
    drop_assistant_history: boolean
  }
  third_party_apps: {
    infinite_canvas: {
      enabled: boolean
      url: string
    }
  }
  /** Vivify 图像渠道（与 channels.vivify 双向同步） */
  vivify_enabled?: boolean
  vivify_poll_interval_sec?: number
  vivify_gen_timeout_sec?: number
  vivify_retry_max_attempts?: number
  vivify_default_model?: string
  vivify_base_url?: string
  /** 余额有效期（分钟）：超过则选中该号时顺手刷新一次余额 */
  vivify_credits_ttl_minutes?: number
  proxy_profiles?: Array<{
    id: string
    name: string
    proxy: string
    no_proxy?: string
    enabled: boolean
    notes?: string
  }>
}

export interface SettingsUpdateResponse {
  status: string
  message?: string
  restart_required?: boolean
  config?: Settings
  runtime_capacity?: {
    uvicorn_workers: number
    text_concurrency_limit: number
    image_concurrency_limit: number
    request_queue_timeout_seconds: number
  }
}

export interface LogEntry {
  time: string
  level: 'INFO' | 'WARNING' | 'ERROR' | 'CRITICAL' | 'DEBUG'
  message: string
  row_id?: string
  req_id?: string
  tags?: string[]
  account_id?: string
  text?: string
  layer?: 'system' | 'reverse' | 'other'
  lane?: string
  model?: string
  kind?: string
  stage?: string
  served_label?: string
}

export interface AdminLogGroup {
  id: string
  row_ids: string[]
  status: 'success' | 'error' | 'timeout' | 'in_progress'
  account_id: string
  model: string
  lane: string
  terminal_kind: string
  started_at: string
  ended_at: string
  user_preview: string
  assistant_preview: string
  count: number
}

export interface LogsResponse {
  total: number
  limit: number
  logs: LogEntry[]
}

export interface AdminLogStats {
  memory: {
    total: number
    by_level: Record<string, number>
    capacity: number
  }
  active?: {
    source: 'file' | 'memory'
    total: number
  }
  errors: {
    count: number
    recent: LogEntry[]
  }
  chat_count: number
}

export interface AdminLogsResponse extends LogsResponse {
  filters?: {
    level?: string | null
    search?: string | null
    start_time?: string | null
    end_time?: string | null
  }
  groups?: AdminLogGroup[]
  stats: AdminLogStats
}

export interface AdminStatsTrend {
  labels: string[]
  total_requests: number[]
  success_requests?: number[]
  failed_requests: number[]
  rate_limited_requests: number[]
  model_requests?: Record<string, number[]>
  model_ttfb_times?: Record<string, number[]>
  model_total_times?: Record<string, number[]>
}

export type AccountEffectiveStatus = 'normal' | 'limited' | 'abnormal' | 'disabled'

export interface AccountStatusCounts {
  normal: number
  limited: number
  abnormal: number
  disabled: number
}

export interface ChannelAccountSummary {
  channel_id: string
  meter: 'quota' | 'credits'
  total: number
  by_status: AccountStatusCounts
  quota_total?: number
  credits_total?: number
  unlimited_quota_count?: number
  unknown_quota_count: number
}

export interface AccountPoolSummary {
  as_of: string
  total: number
  by_status: AccountStatusCounts
  by_channel: Record<string, ChannelAccountSummary>
  total_quota: number
  total_credits: number
  unlimited_quota_count: number
  unknown_quota_count: number
}

export interface AdminStats {
  total_accounts: number
  active_accounts: number
  abnormal_accounts: number
  disabled_accounts: number
  failed_accounts: number
  rate_limited_accounts: number
  idle_accounts: number
  /** ChatGPT 图片额度剩余（quota 计量） */
  total_quota: number
  /** credits 计量渠道（Vivify / igly）剩余积分汇总 */
  total_credits?: number
  unlimited_quota_count?: number
  unknown_quota_count?: number
  /** 按渠道拆分的额度（chatgpt / vivify / igly） */
  channel_quotas?: Record<string, ChannelQuota>
  /** 账号汇总采样时间（来自 GET /api/accounts/summary） */
  accounts_as_of?: string
  /** 账号汇总读取失败标记（为 true 时禁止展示 0 假装健康） */
  accounts_summary_error?: boolean
  /** 账号汇总读取失败提示（已脱敏） */
  accounts_summary_error_message?: string
  /** 按渠道拆分的账号有效状态与额度汇总 */
  by_channel?: Record<string, ChannelAccountSummary>
  success_count?: number
  failed_count?: number
  recent_failures?: Array<{
    id?: string
    time?: string
    summary?: string
    endpoint?: string
    error_code?: string
    stage?: string
    reason?: string
    conversation_id?: string
  }>
  trend: AdminStatsTrend
}

export interface LoginRequest {
  password: string
}

export interface LoginResponse {
  ok: boolean
  authenticated: boolean
  csrf_token?: string
  version?: string
}

export interface AuthStatusResponse {
  ok: boolean
  authenticated: boolean
  csrf_token?: string
  version?: string
}

export type SetupDatabaseBackend = 'sqlite' | 'mysql' | 'postgres'

export interface SetupDatabaseView {
  backend: SetupDatabaseBackend
  backend_managed_by_env: boolean
  dsn_managed_by_env: boolean
  supported_backends: SetupDatabaseBackend[]
}

export interface SetupStatusResponse {
  installed: boolean
  needs_setup: boolean
  interrupted?: boolean
  database?: SetupDatabaseView
}

export interface SetupDatabaseInput {
  backend: SetupDatabaseBackend
  host?: string
  port?: number
  database?: string
  username?: string
  password?: string
  tls_mode?: string
}

export interface SetupSubmitRequest {
  admin_password: string
  confirm_password: string
  database?: SetupDatabaseInput
}

export interface SetupSubmitResponse {
  ok: boolean
  installed: boolean
  needs_setup: boolean
}

export interface AdminPasswordChangeRequest {
  current_password: string
  new_password: string
}

export interface AdminPasswordChangeResponse {
  ok: boolean
  authenticated: boolean
}

export interface VersionReleaseItem {
  type: string
  content: string
}

export interface VersionReleaseEntry {
  version: string
  date: string
  items: VersionReleaseItem[]
}

export interface DashboardAccountStats {
  total: number
  cumulative_total?: number
  active: number
  limited: number
  abnormal: number
  disabled: number
  /** quota 计量渠道（ChatGPT）剩余图片额度 */
  total_quota: number
  /** credits 计量渠道（Vivify / igly）剩余积分汇总 */
  total_credits?: number
  unlimited_quota_count?: number
  unknown_quota_count?: number
  total_success?: number
  total_fail?: number
  by_type?: Record<string, number>
  channel_quotas?: Record<string, ChannelQuota>
  healthy: boolean
}

export interface DashboardLogSummary {
  total: number
  success: number
  failed: number
  by_endpoint: Record<string, number>
  by_model?: Record<string, number>
  by_status: Record<string, number>
  by_error_code: Record<string, number>
  trend?: AdminStatsTrend
  recent_failures: Array<{
    id?: string
    time?: string
    summary?: string
    endpoint?: string
    error_code?: string
    stage?: string
    reason?: string
    conversation_id?: string
  }>
}

export interface DashboardResponse {
  status: 'ok' | 'degraded'
  healthy: boolean
  version: string
  accounts: DashboardAccountStats
  storage: {
    backend: Record<string, unknown>
    health: Record<string, unknown>
    images: Record<string, unknown>
  }
  logs: DashboardLogSummary
}

/** 单渠道额度：value=剩余量，meter=计量方式（quota=张 / credits=积分），unlimited=无限额账号数（仅 quota） */
export type ChannelQuota = {
  value: number
  meter: 'quota' | 'credits'
  unlimited?: number
}

/** ChatGPT API 密钥可选线路权限 */
export type ChatGptAllowedRoute = 'web' | 'codex'

export type {
  ApiKeyCreatePayload as CreateAPIKeyPayload,
  ApiKeyItem as APIKeyItem,
  ApiKeyUpdatePayload as UpdateAPIKeyPayload,
} from '@/api/userKeys'

export type { Account } from '@/api/accounts'

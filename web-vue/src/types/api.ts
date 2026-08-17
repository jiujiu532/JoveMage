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

/** 域名黑名单自定义规则（随系统设置保存） */
export interface DomainBanRule {
  id?: string
  match: string
  enabled?: boolean
}

/** 自定义拉黑规则按渠道分桶：global=公用，其余为渠道 id */
export type DomainBanRulesByChannel = Record<string, DomainBanRule[]>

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
  /** 渠道总开关（new-api 图片渠道 nested-only；ChatGPT/Firefly/Vivify 走各自平铺键） */
  enabled?: boolean
  auto_remove_invalid?: boolean | null
  auto_remove_exhausted?: boolean | null
  /** 探活间隔（分钟）；ChatGPT 仍兼容顶层 refresh_account_interval_minute */
  probe_interval_minutes?: number
  /** 控制面根地址（认证层契约键名），如 https://elss.ai/api（注册/余额查询用） */
  control_base?: string
  /** 推理面根地址（认证层契约键名），如 https://api.elss.ai（生图请求用） */
  api_base?: string
  /** 对外默认模型 id */
  default_model?: string
  /** 上游模型 id（发往 new-api 网关的真实模型） */
  upstream_model?: string
  /** 单次生图超时（秒） */
  gen_timeout_sec?: number
  /** 可轮换错误最大换号重试次数 */
  retry_max_attempts?: number
  /** 余额有效期（分钟）：超过则选中该号时顺手刷新一次余额 */
  credits_ttl_minutes?: number
  /** new-api 内部 quota 转 USD 除数（usd = quota/divisor；默认 500000） */
  quota_divisor?: number
  /** 模型 → USD/张；权威价格源 */
  model_prices?: Record<string, number>
  /** 价格表缺模型时的兜底；null = 费用未知不做预筛 */
  default_price_usd?: number | null
  /**
   * 注册 Turnstile 兜底（后端 newapi_auth.channel_config 读取，与 channels.<id> 平级）。
   * mode: none | detect | manual | flaresolverr，默认 none。
   */
  turnstile?: 'none' | 'detect' | 'manual' | 'flaresolverr'
  /**
   * detect 命中的求解方式（仅 turnstile=detect 时有意义；后端 newapi_auth 读取）。
   * local=复用全局镜像 solver；manual=手动 token；flaresolverr=FlareSolverr；空=未设。
   */
  turnstile_solver?: 'local' | 'manual' | 'flaresolverr' | ''
  turnstile_site_key?: string
  turnstile_manual_token?: string
  flaresolverr_url?: string
}

export interface Settings {
  proxy?: string
  fallback_proxy?: string
  proxy_runtime: ProxyRuntimeSettings
  base_url?: string
  refresh_account_interval_minute?: number
  image_retention_days?: number
  log_retention_days?: number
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
   * 按渠道覆盖：auto_remove_* / probe_interval_minutes。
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
  public_display: {
    logo_url?: string
    chat_url?: string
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
    chat_models?: string[]
    image_api_models?: string[]
    video_api_models?: string[]
    all_models?: string[]
    base_chat_models?: string[]
    specialized_chat_models?: string[]
    image_capable_chat_models?: string[]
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
  image_storage?: {
    enabled: boolean
    mode: 'local' | 'webdav' | 'both'
    webdav_url: string
    webdav_username: string
    webdav_password: string
    has_webdav_password?: boolean
    webdav_root_path: string
    public_base_url: string
  }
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
  /** Adobe Firefly 渠道（与 ChatGPT 代理/CF 配置独立） */
  firefly_enabled?: boolean
  firefly_gen_timeout_sec?: number
  firefly_poll_interval_sec?: number
  firefly_retry_max_attempts?: number
  firefly_refresh_interval_hours?: number
  firefly_default_model?: string
  /** Adobe Firefly 视频渠道（与图像配置独立） */
  firefly_video_enabled?: boolean
  firefly_video_poll_interval_sec?: number
  firefly_video_timeout_sec?: number
  firefly_video_default_model?: string
  /** Vivify 旁路图像渠道（vivify.video / kie） */
  vivify_enabled?: boolean
  vivify_poll_interval_sec?: number
  vivify_gen_timeout_sec?: number
  vivify_retry_max_attempts?: number
  vivify_default_model?: string
  vivify_base_url?: string
  /** 余额有效期（分钟）：超过则选中该号时顺手刷新一次余额 */
  vivify_credits_ttl_minutes?: number
  /** GPT Image 2 旁路图像渠道（gptimage2.ai，API key 凭证） */
  gptimage2_enabled?: boolean
  gptimage2_poll_interval_sec?: number
  gptimage2_gen_timeout_sec?: number
  gptimage2_retry_max_attempts?: number
  gptimage2_base_url?: string
  gptimage2_credits_ttl_minutes?: number
  /** ELSS 旧平铺配置，仅用于读取兼容；保存时写 channels.elss。 */
  elss_enabled?: boolean
  elss_control_base?: string
  elss_base_url?: string
  elss_default_model?: string
  elss_upstream_model?: string
  elss_gen_timeout_sec?: number
  elss_retry_max_attempts?: number
  elss_credits_ttl_minutes?: number
  elss_model_prices?: Record<string, number>
  elss_default_price_usd?: number | null
  elss_quota_divisor?: number
  /** ToksHub 旧平铺配置，仅用于读取兼容；保存时写 channels.tokshub。 */
  tokshub_enabled?: boolean
  tokshub_control_base?: string
  tokshub_base_url?: string
  tokshub_default_model?: string
  tokshub_upstream_model?: string
  tokshub_gen_timeout_sec?: number
  tokshub_retry_max_attempts?: number
  tokshub_credits_ttl_minutes?: number
  tokshub_model_prices?: Record<string, number>
  tokshub_default_price_usd?: number | null
  tokshub_quota_divisor?: number
  /** 域名黑名单自定义匹配规则（按渠道分桶，global=公用）；名单条目本身不走设置保存 */
  domain_ban_rules?: DomainBanRulesByChannel
  proxy_profiles?: Array<{
    id: string
    name: string
    proxy: string
    no_proxy?: string
    enabled: boolean
    notes?: string
  }>
  /** 公共本地 Turnstile solver 配置（跨 needs_turnstile 渠道共享）。 */
  turnstile: {
    solver_urls: string[]
  }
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
  layer?: 'system' | 'chat' | 'reverse' | 'other'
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

export type PublicLogStatus = 'success' | 'error' | 'timeout' | 'in_progress'

export interface PublicLogEvent {
  time: string
  type: 'start' | 'select' | 'retry' | 'switch' | 'complete'
  status?: 'success' | 'error' | 'timeout'
  content: string
}

export interface PublicLogGroup {
  request_id: string
  start_time: string
  status: PublicLogStatus
  events: PublicLogEvent[]
}

export interface PublicLogsResponse {
  total: number
  logs: PublicLogGroup[]
  error?: string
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
  /** Firefly Credits 剩余汇总（credits 计量） */
  total_credits?: number
  unlimited_quota_count?: number
  unknown_quota_count?: number
  /** 按渠道拆分的额度（可插拔；新渠道自动出现），缺省时前端回落 total_quota/total_credits */
  channel_quotas?: Record<string, ChannelQuota>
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

export interface PublicStats {
  total_visitors: number
  total_requests: number
  requests_per_minute: number
  load_status: 'low' | 'medium' | 'high'
  load_color: string
}

export interface PublicDisplay {
  logo_url?: string
  chat_url?: string
}

export interface UptimeHeartbeat {
  time: string
  success: boolean
  latency_ms?: number | null
  status_code?: number | null
  level?: 'up' | 'down' | 'warn'
}

export interface UptimeService {
  name: string
  status: 'up' | 'down' | 'warn' | 'unknown'
  uptime: number
  total: number
  success: number
  heartbeats: UptimeHeartbeat[]
}

export interface UptimeResponse {
  services: Record<string, UptimeService>
  updated_at: string
}

export interface LoginRequest {
  password: string
}

export interface LoginResponse {
  ok: boolean
  authenticated: boolean
  version: string
  role?: string
  subject_id?: string
  name?: string
  /** 密钥渠道白名单；null/缺省 = 全部渠道 */
  allowed_channels?: string[] | null
}

export interface AuthStatusResponse {
  ok: boolean
  authenticated: boolean
  version: string
  role?: string
  subject_id?: string
  name?: string
  /** 密钥渠道白名单；null/缺省 = 全部渠道 */
  allowed_channels?: string[] | null
}

export interface VersionInfoResponse {
  version: string
  tag: string
  commit: string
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

export interface VersionCheckResponse extends VersionInfoResponse {
  repository: string
  latest_tag: string
  latest_version: string
  release_url: string
  is_latest: boolean
  update_available: boolean
  check_error?: string | null
  releases?: VersionReleaseEntry[]
}

export interface DashboardAccountStats {
  total: number
  cumulative_total?: number
  active: number
  limited: number
  abnormal: number
  disabled: number
  /** ChatGPT 等 quota 计量渠道的剩余图片额度（不含 Firefly） */
  total_quota: number
  /** Firefly 等 credits 计量渠道的剩余 Credits 汇总 */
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

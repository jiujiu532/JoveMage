import apiClient from './client'

export type MonitorMetricMap = Record<string, number>

export interface RealtimeMonitorImage {
  index?: number
  total?: number
  stage?: string
  stage_label?: string
  status?: string
  returned_result?: boolean
  returned_message?: boolean
  metrics?: MonitorMetricMap
  proxy_source?: string
  proxy_hash?: string
  egress_key?: string
  egress_label?: string
  proxy_group_id?: string
  proxy_node_id?: string
  proxy_node_name?: string
  image_egress_limit?: number
  has_proxy?: boolean
  egress_mode?: string
  local_reason?: string
  error?: string
  raw_error?: string
  upstream_error?: string
  upstream_message?: string
}

export interface RealtimeMonitorRecord {
  call_id: string
  trace_id?: string
  time?: string
  method?: string
  endpoint?: string
  channel_id?: string
  operation?: string
  model?: string
  identity_id?: string
  summary?: string
  key_name?: string
  status?: string
  status_code?: number
  stage?: string
  stage_label?: string
  started_at?: string
  ended_at?: string
  updated_at?: string
  elapsed_ms?: number
  stage_elapsed_ms?: number
  duration_ms?: number
  metrics?: MonitorMetricMap
  perf?: MonitorMetricMap
  images?: Record<string, RealtimeMonitorImage>
  account_email?: string
  conversation_id?: string
  error?: string
  raw_error?: string
  upstream_error?: string
  upstream_message?: string
  url_count?: number
  proxy_source?: string
  proxy_hash?: string
  egress_key?: string
  egress_label?: string
  proxy_group_id?: string
  proxy_node_id?: string
  proxy_node_name?: string
  image_egress_limit?: number
  has_proxy?: boolean
  egress_mode?: string
  local_reason?: string
}

export interface RealtimeMonitorSummary {
  active: number
  completed: number
  total?: number
  success: number
  failed: number
  success_rate: number
  avg_duration_ms: number
  p95_duration_ms: number
  metric_p95: MonitorMetricMap
  slow_counts: {
    handler_queue: number
    stream_first_queue: number
    account_wait: number
    egress_wait: number
    total_over_120s: number
    local_reject_or_busy: number
  }
  bottleneck: {
    key: string
    label: string
    value_ms: number
  }
  by_channel: Record<string, number>
  by_operation: Record<string, number>
  by_status: Record<string, number>
  by_endpoint: Record<string, number>
  by_model: Record<string, number>
  active_by_model: Record<string, number>
  active_by_egress?: Record<string, number>
  active_by_stage?: Record<string, number>
}

export interface RealtimeMonitorEvent {
  time: string
  call_id: string
  event: string
  label: string
  model?: string
  index?: number
  total?: number
  status?: string
  [key: string]: unknown
}

export interface RealtimeMonitorResponse {
  updated_at: string
  threadpool: {
    tokens: number
    previous_tokens: number
  }
  window: {
    completed: number
    completed_capacity: number
    events: number
    event_capacity: number
  }
  summary: RealtimeMonitorSummary
  active: RealtimeMonitorRecord[]
  recent: RealtimeMonitorRecord[]
  slow: RealtimeMonitorRecord[]
  events: RealtimeMonitorEvent[]
  metric_labels: Record<string, string>
}

function normalizeRecord(raw: Record<string, any>, index: number): RealtimeMonitorRecord {
  const rawStatus = raw.status
  let status = 'completed'
  let statusCode: number | undefined
  if (typeof rawStatus === 'number' && Number.isFinite(rawStatus)) {
    statusCode = rawStatus
    if (rawStatus >= 200 && rawStatus < 300) status = 'success'
    else if (rawStatus >= 400) status = 'failed'
    else if (rawStatus > 0) status = String(rawStatus)
  } else if (typeof rawStatus === 'string' && rawStatus.trim()) {
    const trimmed = rawStatus.trim()
    const num = Number(trimmed)
    if (Number.isInteger(num) && num >= 100) {
      statusCode = num
      status = num >= 200 && num < 300 ? 'success' : num >= 400 ? 'failed' : trimmed
    } else {
      status = trimmed
    }
  } else if (raw.error) {
    status = 'failed'
  }

  const durationMs = typeof raw.duration_ms === 'number' ? raw.duration_ms : Number(raw.elapsed_ms || 0)
  return {
    ...raw,
    call_id: String(raw.call_id || raw.trace_id || `call-${index}`),
    trace_id: raw.trace_id ? String(raw.trace_id) : undefined,
    time: raw.time ? String(raw.time) : undefined,
    started_at: raw.started_at ? String(raw.started_at) : (raw.time ? String(raw.time) : undefined),
    ended_at: raw.ended_at ? String(raw.ended_at) : (raw.time ? String(raw.time) : undefined),
    status,
    status_code: statusCode,
    duration_ms: Number.isFinite(durationMs) ? durationMs : 0,
    elapsed_ms: typeof raw.elapsed_ms === 'number' ? raw.elapsed_ms : (Number.isFinite(durationMs) ? durationMs : 0),
    key_name: raw.key_name || raw.identity_id || undefined,
  }
}

function computeP95(values: number[]): number {
  if (!values.length) return 0
  const sorted = [...values].sort((a, b) => a - b)
  const idx = Math.min(sorted.length - 1, Math.max(0, Math.ceil(sorted.length * 0.95) - 1))
  return Math.round(sorted[idx] || 0)
}

function normalizeRealtimeResponse(raw: Record<string, any> | null | undefined): RealtimeMonitorResponse {
  const source = raw && typeof raw === 'object' ? raw : {}
  const recentRaw = Array.isArray(source.recent) ? source.recent : []
  const activeRaw = Array.isArray(source.active) ? source.active : []
  const recent = recentRaw.map((item, idx) => normalizeRecord(item || {}, idx))
  const active = activeRaw.map((item, idx) => normalizeRecord(item || {}, idx))
  const slow = Array.isArray(source.slow)
    ? source.slow.map((item: Record<string, any>, idx: number) => normalizeRecord(item || {}, idx))
    : recent.filter((item) => Number(item.duration_ms || 0) >= 15000 || item.status === 'failed').slice(0, 15)

  const rawSummary = source.summary && typeof source.summary === 'object' ? source.summary as Record<string, any> : {}
  const completedCount = Number(
    rawSummary.completed
      ?? rawSummary.total
      ?? source.window?.completed
      ?? recent.length,
  ) || 0

  const byStatus: Record<string, number> = rawSummary.by_status && typeof rawSummary.by_status === 'object'
    ? rawSummary.by_status
    : {}
  let derivedSuccess = 0
  let derivedFailed = 0
  if (Object.keys(byStatus).length > 0) {
    for (const [codeStr, countVal] of Object.entries(byStatus)) {
      const count = Number(countVal) || 0
      const code = Number(codeStr)
      if ((Number.isInteger(code) && code >= 200 && code < 300) || codeStr === 'success') {
        derivedSuccess += count
      } else if ((Number.isInteger(code) && code >= 400) || codeStr === 'failed') {
        derivedFailed += count
      }
    }
  } else {
    derivedSuccess = recent.filter((item) => item.status === 'success').length
    derivedFailed = recent.filter((item) => item.status === 'failed').length
  }

  const successCount = typeof rawSummary.success === 'number' ? rawSummary.success : derivedSuccess
  const failedCount = typeof rawSummary.failed === 'number' ? rawSummary.failed : derivedFailed
  const durations = recent
    .map((item) => Number(item.duration_ms || 0))
    .filter((value) => Number.isFinite(value) && value > 0)
  const avgDuration = typeof rawSummary.avg_duration_ms === 'number'
    ? rawSummary.avg_duration_ms
    : (durations.length ? Math.round(durations.reduce((sum, item) => sum + item, 0) / durations.length) : 0)
  const p95Duration = typeof rawSummary.p95_duration_ms === 'number'
    ? rawSummary.p95_duration_ms
    : computeP95(durations)
  const successRate = typeof rawSummary.success_rate === 'number'
    ? rawSummary.success_rate
    : (completedCount > 0 ? Math.round((successCount / completedCount) * 1000) / 10 : 100)

  return {
    updated_at: String(source.updated_at || ''),
    threadpool: {
      tokens: Number(source.threadpool?.tokens || 0),
      previous_tokens: Number(source.threadpool?.previous_tokens || 0),
    },
    window: {
      completed: Number(source.window?.completed ?? completedCount) || 0,
      completed_capacity: Number(source.window?.completed_capacity || 200),
      events: Number(source.window?.events || 0),
      event_capacity: Number(source.window?.event_capacity || 0),
    },
    summary: {
      active: Number(rawSummary.active ?? active.length) || 0,
      completed: completedCount,
      total: Number(rawSummary.total ?? completedCount) || 0,
      success: successCount,
      failed: failedCount,
      success_rate: successRate,
      avg_duration_ms: avgDuration,
      p95_duration_ms: p95Duration,
      metric_p95: rawSummary.metric_p95 && typeof rawSummary.metric_p95 === 'object' ? rawSummary.metric_p95 : {},
      slow_counts: {
        handler_queue: Number(rawSummary.slow_counts?.handler_queue || 0),
        stream_first_queue: Number(rawSummary.slow_counts?.stream_first_queue || 0),
        account_wait: Number(rawSummary.slow_counts?.account_wait || 0),
        egress_wait: Number(rawSummary.slow_counts?.egress_wait || 0),
        total_over_120s: Number(
          rawSummary.slow_counts?.total_over_120s
            ?? recent.filter((item) => Number(item.duration_ms || 0) >= 120000).length,
        ) || 0,
        local_reject_or_busy: Number(rawSummary.slow_counts?.local_reject_or_busy || 0),
      },
      bottleneck: {
        key: String(rawSummary.bottleneck?.key || ''),
        label: String(rawSummary.bottleneck?.label || '无'),
        value_ms: Number(rawSummary.bottleneck?.value_ms || 0),
      },
      by_channel: rawSummary.by_channel && typeof rawSummary.by_channel === 'object' ? rawSummary.by_channel : {},
      by_operation: rawSummary.by_operation && typeof rawSummary.by_operation === 'object' ? rawSummary.by_operation : {},
      by_status: byStatus,
      by_endpoint: rawSummary.by_endpoint && typeof rawSummary.by_endpoint === 'object' ? rawSummary.by_endpoint : {},
      by_model: rawSummary.by_model && typeof rawSummary.by_model === 'object' ? rawSummary.by_model : {},
      active_by_model: rawSummary.active_by_model && typeof rawSummary.active_by_model === 'object' ? rawSummary.active_by_model : {},
      active_by_egress: rawSummary.active_by_egress && typeof rawSummary.active_by_egress === 'object' ? rawSummary.active_by_egress : {},
      active_by_stage: rawSummary.active_by_stage && typeof rawSummary.active_by_stage === 'object' ? rawSummary.active_by_stage : {},
    },
    active,
    recent,
    slow,
    events: Array.isArray(source.events) ? source.events : [],
    metric_labels: source.metric_labels && typeof source.metric_labels === 'object' ? source.metric_labels : {},
  }
}

export const monitorApi = {
  async realtime() {
    const raw = await apiClient.get<never, Record<string, any>>('/api/monitor/realtime')
    return normalizeRealtimeResponse(raw)
  },
}

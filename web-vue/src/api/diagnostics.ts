import apiClient from './client'
import { normalizeOpsTaskId } from '@/lib/opsHandoff'
import { CANONICAL_CHANNELS } from '@/router/query'

/**
 * 管理员单张图片检测与待人工核验任务 API（R3 / R5 / P6-04 / AC5 / AC6）。
 *
 * 安全与契约边界：
 * 1. 全部复用当前管理员会话 Cookie + X-CSRF-Token，绝不读取或携带应用 API Key；
 * 2. 单次请求严禁由网络层自动重放；
 * 3. 待核验裁决前端仅允许显式提交 `confirm_failed` 或 `allow_retry`，并强制携带本次读取得到的 `resolution_token`；
 *    严禁新增任何 `confirm_succeeded` 或人工上传图片补录入口！
 */

export type DiagnosticOperation = 'generate' | 'edit'

export interface DiagnosticImageItem {
  b64_json?: string
  url?: string
  revised_prompt?: string
}

export interface DiagnosticImageResponse {
  task_id: string
  created: number
  channel_id: string
  line_id?: string
  model: string
  operation: DiagnosticOperation | string
  elapsed_ms: number
  replayed?: boolean
  saved_rels?: string[]
  proxy_source?: string
  caller_kind?: string
  data: DiagnosticImageItem[]
}

export interface DiagnosticImageRequest {
  channel_id: string
  model: string
  operation: DiagnosticOperation
  prompt: string
  size?: string
  quality?: string
  response_format?: 'url' | 'b64_json' | ''
  confirm_quota_consumption: true
  images?: File[]
  /** 单文件兼容别名，若传入会自动合并进 images */
  image?: File | null
  mask?: File | null
}

export type PendingVerificationSource = 'image_task' | 'dedup_fact'

export interface DiagnosticPendingRecord {
  task_id: string
  source?: PendingVerificationSource | string
  caller_kind: string
  caller_id?: string
  caller_name?: string
  caller_label?: string
  operation: string
  channel_id: string
  line_id?: string
  model: string
  account_alias?: string
  requested_count: number
  outbound_count: number
  succeeded_count: number
  status: string
  usage_recorded: boolean
  error_http_status?: number
  error_code?: string
  error_type?: string
  error_message?: string
  retry_after_secs?: number
  created_at: number
  updated_at: number
  elapsed_ms?: number
  recovery_state?: string
  recovery_reason_code?: string
  resolution_token: string
}

export interface PendingVerificationsListParams {
  task_id?: string
  channel?: string
  page?: number
  page_size?: number
}

export interface PendingVerificationsResponse {
  items: DiagnosticPendingRecord[]
  total: number
  page: number
  page_size: number
  as_of: string
}

/** 前端控制台仅允许两种兜底人工裁决，绝不开放 confirm_succeeded 或补图上传 */
export type PendingVerificationAction = 'confirm_failed' | 'allow_retry'

export interface ResolvePendingVerificationPayload {
  action: PendingVerificationAction
  resolution_token: string
  reason?: string
}

const DIAGNOSTIC_IMAGE_TIMEOUT_MS = 1200000
const CHANNEL_SET = new Set<string>(CANONICAL_CHANNELS)
const ALLOWED_PENDING_PAGE_SIZES = [20, 50, 100] as const

function cleanString(value: unknown): string {
  return String(value ?? '').trim()
}

function safeNonNegInt(value: unknown, fallback = 0): number {
  const num = Number(value)
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : fallback
}

/**
 * 构造 `GET /api/diagnostics/pending-verifications` 查询参数。
 */
export function buildPendingVerificationsQueryParams(
  params?: PendingVerificationsListParams,
): Record<string, string | number> {
  const out: Record<string, string | number> = {}
  const taskId = normalizeOpsTaskId(params?.task_id)
  if (taskId) {
    out.task_id = taskId
  }
  const channel = cleanString(params?.channel).toLowerCase()
  if (channel && channel !== 'all' && CHANNEL_SET.has(channel)) {
    out.channel = channel
  }
  const rawPage = Number(params?.page)
  if (Number.isInteger(rawPage) && rawPage >= 1) {
    out.page = rawPage
  }
  const rawPageSize = Number(params?.page_size)
  if (
    Number.isInteger(rawPageSize)
    && (ALLOWED_PENDING_PAGE_SIZES as readonly number[]).includes(rawPageSize)
  ) {
    out.page_size = rawPageSize
  }
  return out
}

export const diagnosticsApi = {
  /** 执行管理员单张图片检测（固定 N = 1，必须显式确认可能消耗上游额度） */
  runImageCheck(payload: DiagnosticImageRequest) {
    if (payload.operation === 'edit') {
      const formData = new FormData()
      formData.append('channel_id', payload.channel_id)
      formData.append('model', payload.model)
      formData.append('operation', 'edit')
      formData.append('prompt', payload.prompt)
      formData.append('n', '1')
      formData.append('confirm_quota_consumption', 'true')
      if (payload.size) formData.append('size', payload.size)
      if (payload.quality) formData.append('quality', payload.quality)
      if (payload.response_format) formData.append('response_format', payload.response_format)
      const files = [
        ...(payload.images || []),
        ...(payload.image ? [payload.image] : []),
      ].filter((file): file is File => Boolean(file))
      const seenFiles = new Set<File>()
      for (const file of files) {
        if (seenFiles.has(file)) continue
        seenFiles.add(file)
        formData.append('image', file, file.name)
      }
      if (payload.mask) {
        formData.append('mask', payload.mask, payload.mask.name)
      }
      return apiClient.post<FormData, DiagnosticImageResponse>('/api/diagnostics/images', formData, {
        timeout: DIAGNOSTIC_IMAGE_TIMEOUT_MS,
      })
    }

    const body: Record<string, unknown> = {
      channel_id: payload.channel_id,
      model: payload.model,
      operation: 'generate',
      prompt: payload.prompt,
      n: 1,
      confirm_quota_consumption: true,
    }
    if (payload.size) body.size = payload.size
    if (payload.quality) body.quality = payload.quality
    if (payload.response_format) body.response_format = payload.response_format

    return apiClient.post<Record<string, unknown>, DiagnosticImageResponse>('/api/diagnostics/images', body, {
      timeout: DIAGNOSTIC_IMAGE_TIMEOUT_MS,
    })
  },

  /** 分页或按精确 task_id 列出处于 pending_verification 待核验任务（含孤立防重事实） */
  async listPendingVerifications(
    params?: PendingVerificationsListParams,
    requestOptions?: { signal?: AbortSignal },
  ): Promise<PendingVerificationsResponse> {
    const queryParams = buildPendingVerificationsQueryParams(params)
    const hasQuery = Object.keys(queryParams).length > 0
    const res = await apiClient.get<never, Partial<PendingVerificationsResponse>>(
      '/api/diagnostics/pending-verifications',
      {
        ...(hasQuery ? { params: queryParams } : {}),
        signal: requestOptions?.signal,
      },
    )
    const items = Array.isArray(res?.items) ? res.items : []
    const page = Math.max(1, safeNonNegInt(res?.page, Number(queryParams.page) || 1))
    const pageSize = Math.max(1, safeNonNegInt(res?.page_size, Number(queryParams.page_size) || 50))
    return {
      items,
      total: safeNonNegInt(res?.total, items.length),
      page,
      page_size: pageSize,
      as_of: cleanString(res?.as_of),
    }
  },

  /**
   * 人工裁决待核验任务：仅允许显式 `confirm_failed` 或 `allow_retry`，
   * 并强制要求携带本次读取获取的 `resolution_token`。
   */
  resolvePendingVerification(taskId: string, payload: ResolvePendingVerificationPayload) {
    const cleanId = normalizeOpsTaskId(taskId)
    if (!cleanId) {
      return Promise.reject(new Error('无效的待核验任务号'))
    }
    const action = cleanString(payload?.action)
    if (action !== 'confirm_failed' && action !== 'allow_retry') {
      return Promise.reject(new Error('仅支持 confirm_failed 或 allow_retry 裁决动作'))
    }
    const resolutionToken = cleanString(payload?.resolution_token)
    if (!resolutionToken) {
      return Promise.reject(new Error('缺少裁决条件令牌（resolution_token），请先刷新最新记录'))
    }
    const reason = cleanString(payload?.reason)
    const body: ResolvePendingVerificationPayload = {
      action,
      resolution_token: resolutionToken,
      ...(reason ? { reason } : {}),
    }
    return apiClient.post<ResolvePendingVerificationPayload, { item: DiagnosticPendingRecord }>(
      `/api/diagnostics/pending-verifications/${encodeURIComponent(cleanId)}/resolve`,
      body,
    )
  },
}

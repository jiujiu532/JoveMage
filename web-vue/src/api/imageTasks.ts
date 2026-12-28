import apiClient from './client'
import type { GalleryFile } from './gallery'
import { normalizeOpsTaskId } from '@/lib/opsHandoff'
import {
  composePrivateMediaUrl,
  readBrowserPathRuntime,
} from '@/lib/runtimePaths'
import {
  CANONICAL_CHANNELS,
  IMAGE_TASK_STATUS_VALUES,
  isValidCalendarDate,
  LIST_PAGE_SIZE_OPTIONS,
} from '@/router/query'

/**
 * 图片任务只读查询 API（P6-02 / P6-05）。
 *
 * 约束：
 * - 全部使用管理员 Cookie 会话读取严格脱敏 DTO（GET /api/image-tasks 与 GET /api/image-tasks/:id）；
 * - 列表绝不请求图片字节或上游状态；
 * - 详情中 `artifacts[].url` 与 `thumbnail_url` 统一经 `runtimePaths.ts` 校验并组合同源受控私图路径，
 *   拒绝任何任意外部链接或路径穿越。
 */

export type ImageTaskStatus = (typeof IMAGE_TASK_STATUS_VALUES)[number]

export type ImageTaskSettlementState =
  | 'settled'
  | 'pending_settlement'
  | 'not_succeeded'
  | 'conflict'
  | 'unknown'

export type ImageTaskRecoveryState =
  | 'none'
  | 'local_repair'
  | 'polling'
  | 'exhausted_manual'
  | 'manual_required'
  | 'recovered_local'
  | 'recovered_upstream'
  | 'imported_disabled'

export interface ImageTaskStorageSummary {
  total: number
  local_available: number
  staging_available: number
  webdav_available: number
  pending_sync: number
  sync_failed: number
  expired: number
  unavailable: number
}

export interface ImageTaskListItem {
  task_id: string
  created_at: number
  updated_at: number
  operation: string
  channel_id: string
  line_id?: string
  model: string
  caller_kind: string
  caller_label: string
  status: ImageTaskStatus | string
  requested_count: number
  succeeded_count: number
  elapsed_ms: number
  generation_state: string
  settlement_state: ImageTaskSettlementState | string
  storage_summary: ImageTaskStorageSummary
  recovery_state: ImageTaskRecoveryState | string
  recovery_reason_code?: string
}

export interface ImageTaskListResponse {
  items: ImageTaskListItem[]
  total: number
  page: number
  page_size: number
  as_of: string
}

export interface ImageTaskDetailItem extends ImageTaskListItem {
  account_alias?: string
  error_code?: string
  error_http_status?: number
  resolution_token?: string
}

export interface ImageTaskArtifactView {
  image_index: number
  rel?: string
  url?: string
  thumbnail_url?: string
  mime_type?: string
  size?: number
  width?: number | null
  height?: number | null
  storage_mode?: string
  replica_status?: string
  local_available: boolean
  staging_available: boolean
  webdav_available: boolean
  webdav_node_id?: string
  webdav_node_disabled?: boolean
  local_expired: boolean
  remote_expired: boolean
  readable: boolean
  status_code: string
}

export interface ImageTaskSettlementView {
  state: ImageTaskSettlementState | string
  task_usage_recorded: boolean
  dedup_usage_settled: boolean
  usage_entry_present: boolean
  usage_entry_aggregated_or_pruned: boolean
  settled_count: number
}

export interface ImageTaskRecoveryView {
  state: ImageTaskRecoveryState | string
  reason_code?: string
  can_auto_recover: boolean
  external_attempts: number
  max_external_attempts: number
  local_attempts: number
  next_attempt_at: number
  deadline_at: number
  source?: string
}

export interface ImageTaskRelatedLogItem {
  id: string
  time: string
  status_code: number
  status_bucket: string
  endpoint: string
  channel_id?: string
  model?: string
  error_code?: string
  summary: string
}

export interface ImageTaskRelatedLogsView {
  items: ImageTaskRelatedLogItem[]
  truncated: boolean
}

export interface ImageTaskDetailResponse {
  item: ImageTaskDetailItem
  artifacts: ImageTaskArtifactView[]
  settlement: ImageTaskSettlementView
  recovery: ImageTaskRecoveryView
  related_logs: ImageTaskRelatedLogsView
  as_of: string
}

export interface ImageTasksListParams {
  channel?: string
  status?: string
  start_date?: string
  end_date?: string
  task_id?: string
  page?: number
  page_size?: number
}

export interface ImageTaskMediaRuntimeOptions {
  mountBase?: string | null
  envApiUrl?: string | null
  trustedOrigin?: string | null
}

const CHANNEL_SET = new Set<string>(CANONICAL_CHANNELS)
const STATUS_SET = new Set<string>(IMAGE_TASK_STATUS_VALUES)
const ALLOWED_PAGE_SIZES: readonly number[] = LIST_PAGE_SIZE_OPTIONS.imageTasks

function cleanString(value: unknown): string {
  return String(value ?? '').trim()
}

function safeNonNegInt(value: unknown, fallback = 0): number {
  const num = Number(value)
  return Number.isFinite(num) && num >= 0 ? Math.trunc(num) : fallback
}

function emptyStorageSummary(): ImageTaskStorageSummary {
  return {
    total: 0,
    local_available: 0,
    staging_available: 0,
    webdav_available: 0,
    pending_sync: 0,
    sync_failed: 0,
    expired: 0,
    unavailable: 0,
  }
}

function normalizeStorageSummary(raw: Partial<ImageTaskStorageSummary> | null | undefined): ImageTaskStorageSummary {
  if (!raw || typeof raw !== 'object') return emptyStorageSummary()
  return {
    total: safeNonNegInt(raw.total),
    local_available: safeNonNegInt(raw.local_available),
    staging_available: safeNonNegInt(raw.staging_available),
    webdav_available: safeNonNegInt(raw.webdav_available),
    pending_sync: safeNonNegInt(raw.pending_sync),
    sync_failed: safeNonNegInt(raw.sync_failed),
    expired: safeNonNegInt(raw.expired),
    unavailable: safeNonNegInt(raw.unavailable),
  }
}

/**
 * 构造 `GET /api/image-tasks` 严格校验后的查询参数字典。
 */
export function buildImageTasksQueryParams(
  params?: ImageTasksListParams,
): Record<string, string | number> {
  const out: Record<string, string | number> = {}
  const channel = cleanString(params?.channel).toLowerCase()
  if (channel && channel !== 'all' && CHANNEL_SET.has(channel)) {
    out.channel = channel
  }
  const status = cleanString(params?.status).toLowerCase()
  if (status && status !== 'all' && STATUS_SET.has(status)) {
    out.status = status
  }

  const rawStart = cleanString(params?.start_date)
  const rawEnd = cleanString(params?.end_date)
  const validStart = rawStart && isValidCalendarDate(rawStart) ? rawStart : ''
  const validEnd = rawEnd && isValidCalendarDate(rawEnd) ? rawEnd : ''
  if (!(validStart && validEnd && validStart > validEnd)) {
    if (validStart) out.start_date = validStart
    if (validEnd) out.end_date = validEnd
  }

  const taskId = normalizeOpsTaskId(params?.task_id)
  if (taskId) {
    out.task_id = taskId
  }

  const rawPage = Number(params?.page)
  const page = Number.isInteger(rawPage) && rawPage >= 1 ? rawPage : 1
  const rawPageSize = Number(params?.page_size)
  const pageSize = Number.isInteger(rawPageSize) && ALLOWED_PAGE_SIZES.includes(rawPageSize)
    ? rawPageSize
    : 20

  out.page = page
  out.page_size = pageSize
  return out
}

/**
 * 归一化单张任务产物的受控同源私有媒体路径：
 * - 非可读产物强制清空 URL，防止意外触发无效图片请求；
 * - 可读产物经 `composePrivateMediaUrl` 严格校验同源逻辑路径并拼接当前部署前缀；
 * - 若 URL 校验未通过（如任意外链或穿越路径），fail-closed 标记 `readable: false`。
 */
export function normalizeTaskArtifactUrls(
  artifact: ImageTaskArtifactView,
  runtimeOptions?: ImageTaskMediaRuntimeOptions,
): ImageTaskArtifactView {
  const runtime = readBrowserPathRuntime()
  const resolvedOpts = {
    mountBase: runtimeOptions?.mountBase !== undefined ? runtimeOptions.mountBase : runtime.mountBase,
    envApiUrl: runtimeOptions?.envApiUrl !== undefined ? runtimeOptions.envApiUrl : runtime.envApiUrl,
    trustedOrigin: runtimeOptions?.trustedOrigin !== undefined ? runtimeOptions.trustedOrigin : runtime.trustedOrigin,
  }

  const rawReadable = Boolean(artifact.readable)
  if (!rawReadable) {
    return {
      ...artifact,
      url: '',
      thumbnail_url: '',
      readable: false,
    }
  }

  const safeUrl = artifact.url ? composePrivateMediaUrl(artifact.url, resolvedOpts) : ''
  const safeThumb = artifact.thumbnail_url
    ? composePrivateMediaUrl(artifact.thumbnail_url, resolvedOpts)
    : ''

  if (!safeUrl) {
    return {
      ...artifact,
      url: '',
      thumbnail_url: '',
      readable: false,
    }
  }

  return {
    ...artifact,
    url: safeUrl,
    thumbnail_url: safeThumb,
    readable: true,
  }
}

/**
 * 将任务详情中的产物条目转换为供 `GalleryLightbox` 与下载工具复用的 `GalleryFile` 视图。
 */
export function artifactToGalleryFile(
  artifact: ImageTaskArtifactView,
  taskItem?: Pick<ImageTaskDetailItem, 'task_id' | 'channel_id' | 'model' | 'created_at'> | null,
): GalleryFile {
  const rel = cleanString(artifact.rel)
  const fallbackName = `${cleanString(taskItem?.task_id) || 'task'}-${artifact.image_index + 1}.png`
  const filename = rel ? (rel.split('/').pop() || fallbackName) : fallbackName
  const createdS = safeNonNegInt(taskItem?.created_at)
  const createdStr = createdS > 0 ? formatTaskTimestamp(createdS) : ''

  return {
    filename,
    path: rel || `${cleanString(taskItem?.task_id)}#${artifact.image_index}`,
    url: cleanString(artifact.url),
    thumbnail_url: cleanString(artifact.thumbnail_url || artifact.url),
    size: safeNonNegInt(artifact.size),
    created_at: createdStr,
    mtime: createdS,
    date: '',
    type: 'image',
    expired: Boolean(!artifact.readable && (artifact.local_expired || artifact.remote_expired || artifact.status_code === 'expired')),
    expires_in_seconds: null,
    tags: [],
    storage: cleanString(artifact.storage_mode) || (artifact.webdav_available ? (artifact.local_available ? 'both' : 'webdav') : 'local'),
    local: Boolean(artifact.local_available),
    webdav: Boolean(artifact.webdav_available),
    width: typeof artifact.width === 'number' ? artifact.width : null,
    height: typeof artifact.height === 'number' ? artifact.height : null,
    staging_available: Boolean(artifact.staging_available),
    webdav_node_id: cleanString(artifact.webdav_node_id) || undefined,
    webdav_node_disabled: Boolean(artifact.webdav_node_disabled),
    replica_status: cleanString(artifact.replica_status) || undefined,
    local_expired: Boolean(artifact.local_expired),
    remote_expired: Boolean(artifact.remote_expired),
    channel_id: cleanString(taskItem?.channel_id) || undefined,
    model: cleanString(taskItem?.model) || undefined,
  }
}

export async function listImageTasks(
  params?: ImageTasksListParams,
  requestOptions?: { signal?: AbortSignal },
): Promise<ImageTaskListResponse> {
  const queryParams = buildImageTasksQueryParams(params)
  const res = await apiClient.get<never, Partial<ImageTaskListResponse>>('/api/image-tasks', {
    params: queryParams,
    signal: requestOptions?.signal,
  })
  const items = Array.isArray(res?.items)
    ? res.items.map((item) => ({
        ...item,
        storage_summary: normalizeStorageSummary(item.storage_summary),
      }))
    : []
  return {
    items,
    total: safeNonNegInt(res?.total, items.length),
    page: Math.max(1, safeNonNegInt(res?.page, Number(queryParams.page) || 1)),
    page_size: Math.max(1, safeNonNegInt(res?.page_size, Number(queryParams.page_size) || 20)),
    as_of: cleanString(res?.as_of),
  }
}

export async function getImageTaskDetail(
  taskId: string,
  requestOptions?: { signal?: AbortSignal; runtimeOptions?: ImageTaskMediaRuntimeOptions },
): Promise<ImageTaskDetailResponse> {
  const cleanId = normalizeOpsTaskId(taskId)
  if (!cleanId) {
    throw new Error('无效的图片任务号格式')
  }
  const res = await apiClient.get<never, Partial<ImageTaskDetailResponse>>(
    `/api/image-tasks/${encodeURIComponent(cleanId)}`,
    { signal: requestOptions?.signal },
  )
  const item: ImageTaskDetailItem = {
    ...(res?.item as ImageTaskDetailItem),
    storage_summary: normalizeStorageSummary(res?.item?.storage_summary),
  }
  const artifacts = Array.isArray(res?.artifacts)
    ? res.artifacts.map((art) => normalizeTaskArtifactUrls(art, requestOptions?.runtimeOptions))
    : []
  const settlement: ImageTaskSettlementView = {
    state: cleanString(res?.settlement?.state) || 'unknown',
    task_usage_recorded: Boolean(res?.settlement?.task_usage_recorded),
    dedup_usage_settled: Boolean(res?.settlement?.dedup_usage_settled),
    usage_entry_present: Boolean(res?.settlement?.usage_entry_present),
    usage_entry_aggregated_or_pruned: Boolean(res?.settlement?.usage_entry_aggregated_or_pruned),
    settled_count: safeNonNegInt(res?.settlement?.settled_count),
  }
  const recovery: ImageTaskRecoveryView = {
    state: cleanString(res?.recovery?.state) || 'none',
    reason_code: cleanString(res?.recovery?.reason_code) || undefined,
    can_auto_recover: Boolean(res?.recovery?.can_auto_recover),
    external_attempts: safeNonNegInt(res?.recovery?.external_attempts),
    max_external_attempts: safeNonNegInt(res?.recovery?.max_external_attempts),
    local_attempts: safeNonNegInt(res?.recovery?.local_attempts),
    next_attempt_at: safeNonNegInt(res?.recovery?.next_attempt_at),
    deadline_at: safeNonNegInt(res?.recovery?.deadline_at),
    source: cleanString(res?.recovery?.source) || undefined,
  }
  const relatedLogs: ImageTaskRelatedLogsView = {
    items: Array.isArray(res?.related_logs?.items) ? res.related_logs.items : [],
    truncated: Boolean(res?.related_logs?.truncated),
  }
  return {
    item,
    artifacts,
    settlement,
    recovery,
    related_logs: relatedLogs,
    as_of: cleanString(res?.as_of),
  }
}

export const imageTasksApi = {
  listImageTasks,
  getImageTaskDetail,
}

// ============================================================================
// 三维度状态与恢复语义展示辅助（纯函数，供列表/详情/图库/诊断共用）
// ============================================================================

export type OpsBadgeTone = 'success' | 'danger' | 'warning' | 'info' | 'muted'

export function formatTaskTimestamp(value: number | string | null | undefined): string {
  if (value === undefined || value === null || value === '' || value === 0) return '-'
  const num = Number(value)
  if (Number.isFinite(num) && num > 0) {
    const ms = num < 1e12 ? num * 1000 : num
    const parsed = new Date(ms)
    if (!Number.isNaN(parsed.getTime())) {
      return new Intl.DateTimeFormat('zh-CN', {
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
      }).format(parsed)
    }
  }
  const parsed = new Date(String(value).trim())
  if (!Number.isNaN(parsed.getTime())) {
    return new Intl.DateTimeFormat('zh-CN', {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
    }).format(parsed)
  }
  return String(value).trim() || '-'
}

export function formatTaskElapsed(ms: number | null | undefined): string {
  const value = Number(ms)
  if (!Number.isFinite(value) || value < 0) return '-'
  if (value === 0) return '0 ms'
  if (value < 1000) return `${Math.round(value)} ms`
  if (value < 10000) return `${(value / 1000).toFixed(2)} s`
  return `${(value / 1000).toFixed(1)} s`
}

export function operationLabel(operation: string | undefined): string {
  const normalized = cleanString(operation).toLowerCase()
  if (normalized === 'edit') return '参考图编辑'
  if (normalized === 'generate') return '文生图'
  return normalized || '-'
}

export function callerKindLabel(callerKind: string | undefined): string {
  const normalized = cleanString(callerKind).toLowerCase()
  if (normalized === 'api_key') return '应用密钥'
  if (normalized === 'admin_diagnostic') return '管理员诊断'
  return normalized || '-'
}

export function generationStateMeta(status: string | undefined): {
  label: string
  tone: OpsBadgeTone
} {
  switch (cleanString(status).toLowerCase()) {
    case 'succeeded':
      return { label: '生成成功', tone: 'success' }
    case 'result_saved':
      return { label: '已保存待结算', tone: 'info' }
    case 'pending_verification':
      return { label: '结果待核验', tone: 'warning' }
    case 'submitting':
      return { label: '提交中', tone: 'info' }
    case 'failed':
      return { label: '明确失败', tone: 'danger' }
    default:
      return { label: cleanString(status) || '未知', tone: 'muted' }
  }
}

export function settlementStateMeta(state: string | undefined): {
  label: string
  tone: OpsBadgeTone
  description: string
} {
  switch (cleanString(state).toLowerCase()) {
    case 'settled':
      return {
        label: '已结算',
        tone: 'success',
        description: '该任务已完成唯一用量结算。',
      }
    case 'pending_settlement':
      return {
        label: '待结算',
        tone: 'warning',
        description: '结果图片已保存，等待后台补齐唯一结算。',
      }
    case 'not_succeeded':
      return {
        label: '未记成功',
        tone: 'muted',
        description: '任务未处于成功终态，未计入成功用量。',
      }
    case 'conflict':
      return {
        label: '依据冲突',
        tone: 'danger',
        description: '任务计量标记、防重事实与明细依据存在冲突，请核查。',
      }
    default:
      return {
        label: '计量未知',
        tone: 'muted',
        description: '当前无法确认该任务的完整计量依据。',
      }
  }
}

export function recoveryStateMeta(state: string | undefined): {
  label: string
  tone: OpsBadgeTone
} {
  switch (cleanString(state).toLowerCase()) {
    case 'polling':
      return { label: '自动回查中', tone: 'info' }
    case 'local_repair':
      return { label: '本地复核中', tone: 'info' }
    case 'recovered_local':
      return { label: '本地图库已恢复', tone: 'success' }
    case 'recovered_upstream':
      return { label: '原任务回查已恢复', tone: 'success' }
    case 'exhausted_manual':
      return { label: '回查耗尽·需人工', tone: 'warning' }
    case 'manual_required':
      return { label: '需人工核验', tone: 'warning' }
    case 'imported_disabled':
      return { label: '备份导入·禁外查', tone: 'muted' }
    case 'none':
    case '':
      return { label: '无需恢复', tone: 'muted' }
    default:
      return { label: cleanString(state), tone: 'muted' }
  }
}

const RECOVERY_REASON_LABELS: Readonly<Record<string, string>> = {
  // 备份导入与恢复元数据
  imported_backup_disabled: '由外部逻辑备份导入，已禁用自动上游回查',
  recovery_metadata_corrupt: '恢复元数据损坏，已禁用自动上游回查',
  recovery_metadata_oversized: '恢复元数据超限，已禁用自动上游回查',
  recovery_version_unsupported: '恢复元数据版本不受支持，已禁用自动上游回查',

  // 预算、截止时间与自动回查停用
  recovery_budget_exhausted: '自动回查轮次已耗尽，转人工核验',
  budget_exhausted: '自动回查轮次或时间窗口已耗尽',
  recovery_deadline_exceeded: '已超过自动回查截止时间，转人工核验',
  deadline_exceeded: '已超过自动回查截止时间',
  local_repair_exhausted: '本地修复重试次数已耗尽，需人工核查',
  external_recovery_disabled: '自动上游回查已禁用，仅支持本地核对与人工裁决',
  upstream_recovery_unwired: '上游自动回查服务未装配，需人工核验',

  // 受理检查点与孤立防重事实
  orphan_dedup_fact: '仅保留独立防重账本依据（原可见任务可能已被覆盖恢复或清理）',
  no_recovery_checkpoint: '无可用上游受理凭据，仅支持本地核对与人工裁决',
  no_checkpoint: '无可用上游受理凭据，仅支持本地核对与人工裁决',
  acceptance_checkpoint_incomplete: '多图上游受理凭据不完整，禁止补发或自动猜查',
  incomplete_checkpoint: '多图上游受理凭据不完整，禁止补发或自动猜查',
  uncertain_acceptance: '上游受理状态不明确，已保留防重锁等待核验',
  client_canceled_after_accept: '上游受理后客户端断开或取消，等待结果核验',
  downstream_error_after_accept: '上游受理后发生后续异常，已转待核验保护',
  startup_submitting_interrupted: '进程重启时任务仍处于提交中，已转入核验与恢复流程',
  local_repair_submitting_interrupted: '本地修复发现中断的提交任务，已转入待核验',

  // 账号、主体、改址与代理门禁
  account_not_found: '原执行账号已不存在，禁止换号并已停止自动回查',
  account_disabled: '原执行账号已禁用，禁止换号并已停止自动回查',
  account_unavailable: '原执行账号已禁用、缺失或变更，已停止自动回查',
  account_channel_mismatch: '原执行账号归属渠道已变更，已停止自动回查',
  account_line_mismatch: '原执行账号线路归属不匹配，已停止自动回查',
  account_subject_changed: '原执行账号主体已变更，禁止错号回查',
  account_subject_unverifiable: '原执行账号主体无法核验，已停止自动回查',
  account_verification_required: '原执行账号触发人工验证暂停，已停止自动回查',
  account_cooldown_deferred: '原执行账号处于冷却期，等待冷却结束后继续回查',
  provider_base_url_changed: '渠道配置地址已变更，已停止自动回查',
  provider_base_changed: '渠道配置地址已变更，已停止自动回查',
  provider_base_url_unverifiable: '渠道配置地址摘要缺失，无法核验并已停止自动回查',
  proxy_unavailable: '原强制代理不可用，禁止降级直连',
  proxy_busy_deferred: '原代理通道暂时繁忙，已延后等待下轮回查',
  rate_budget_deferred: '渠道速率预算繁忙，已延后等待下轮回查',

  // 本地图库核验与落盘冲突
  gallery_blob_missing: '图库记录存在但原图文件缺失，无法仅凭本地完成恢复',
  gallery_partial_images: '图库仅找到部分图片，禁止自动补张并转人工核验',
  gallery_save_failed: '上游结果落盘图库失败，已转待核验等待修复',
  local_gallery_read_error: '读取本地图库索引或文件失败，等待重试',
  local_result_saved_write_error: '结果检查点写入失败，已按退避等待下次本地修复',
  local_dedup_check_error: '防重结算状态核对暂遇错误，稍后重试',
  gallery_owner_mismatch: '图库文件归属与任务调用方不一致，已阻断恢复',
  gallery_channel_mismatch: '图库文件渠道与任务不一致，已阻断恢复',
  gallery_missing_image_index: '图库记录缺少图片序号，无法安全核验',
  gallery_index_out_of_range: '图库记录图片序号越界，无法安全核验',
  gallery_duplicate_index_conflict: '图库存在重复图片序号冲突，已阻断恢复',
  gallery_corrupt_image: '本地图库图片校验损坏，已阻断恢复',
  gallery_sha256_mismatch: '本地图库图片 SHA-256 校验不一致，已阻断恢复',

  // 上游原任务回查与输出校验
  partial_conflict_manual: '多图任务部分成功/失败冲突，禁止自动结案需人工核验',
  output_count_mismatch: '上游返回图片张数与请求张数不符，已转待核验',
  output_empty: '上游未返回任何有效图片，已转待核验',
  output_validation_failed: '上游返回图片二进制或格式校验失败，已转待核验',
  recovery_provider_unavailable: '当前渠道恢复执行器未就绪，暂无法自动回查',
  upstream_poll_error: '上游原任务只读回查出错，等待后续重试或人工核验',
  upstream_poll_uncertain: '上游原任务回查结果不确定，等待后续重试',
  upstream_pending: '上游任务仍在排队或生成中，等待下轮回查',
  upstream_task_failed: '上游明确返回整单终态失败',
  upstream_task_not_found: '上游未找到原任务记录，等待确认或人工核验',
  upstream_task_id_mismatch: '上游返回任务号与受理凭据不匹配，已拒收',
  upstream_job_id_mismatch: '上游返回作业号与受理凭据不匹配，已拒收',
  status_output_conflict: '上游终态与图片输出存在矛盾，已转待核验',
  missing_image_url: '上游标记完成但缺少有效图片地址，已转待核验',
  empty_poll_result: '上游回查返回空结果，等待确认或重试',
  download_or_validate_failed: '拉取或校验上游结果图片失败，等待后续重试',
  poll_interrupted: '上游回查连接中断或超时，等待下轮重试',
  credential_invalid: '原执行账号凭据无效，无法继续自动回查',
  upstream_rate_limited: '上游回查触发限流，已按退避延后重试',
  upstream_verification_required: '上游回查触发风控或人机验证，等待核验',
  upstream_auth_rejected: '上游回查返回鉴权拒绝，等待核验',
  invalid_recovery_request: '自动回查请求参数不完整，无法发起上游查询',
  upstream_poll_recovered: '已通过原任务只读回查找回完整图片结果',

  // 兼容别名
  sync_mode_unsupported: '同步模式无原任务号，无法自动回查',
  unsupported_line: '当前线路不支持跨重启上游任务回查',
  manual_review_required: '需要管理员核实上游实际出图与扣费结果后人工裁决',
}

export function recoveryReasonLabel(reasonCode: string | undefined): string {
  const code = cleanString(reasonCode)
  if (!code) return ''
  return RECOVERY_REASON_LABELS[code] || code
}

export function storageSummaryMeta(summary: ImageTaskStorageSummary | null | undefined): {
  label: string
  tone: OpsBadgeTone
} {
  if (!summary || summary.total <= 0) {
    return { label: '无图片记录', tone: 'muted' }
  }
  const readableApprox = Math.max(
    summary.local_available,
    summary.staging_available,
    summary.webdav_available,
  )
  if (summary.sync_failed > 0) {
    return {
      label: readableApprox > 0 ? `可读·${summary.sync_failed}补传失败` : `${summary.sync_failed} 补传失败`,
      tone: 'danger',
    }
  }
  if (summary.pending_sync > 0) {
    return {
      label: readableApprox > 0 ? `可读·${summary.pending_sync}待补传` : `${summary.pending_sync} 待补传`,
      tone: 'warning',
    }
  }
  if (summary.unavailable > 0 || summary.expired >= summary.total) {
    if (readableApprox > 0 && summary.unavailable < summary.total) {
      return { label: `部分可用 (${summary.total - summary.unavailable}/${summary.total})`, tone: 'warning' }
    }
    return { label: summary.expired > 0 ? '副本已过期' : '副本不可用', tone: 'danger' }
  }
  if (summary.local_available > 0 && summary.webdav_available > 0) {
    return { label: `${summary.total}张 本地+远端`, tone: 'success' }
  }
  if (summary.webdav_available > 0) {
    return { label: `${summary.total}张 仅远端`, tone: 'info' }
  }
  if (summary.local_available > 0) {
    return { label: `${summary.total}张 仅本地`, tone: 'success' }
  }
  if (summary.staging_available > 0) {
    return { label: `${summary.total}张 暂存可读`, tone: 'warning' }
  }
  return { label: `${summary.total}张 索引已留存`, tone: 'muted' }
}

export function artifactStatusMeta(artifact: ImageTaskArtifactView): {
  label: string
  tone: OpsBadgeTone
  hint: string
} {
  const code = cleanString(artifact.status_code).toLowerCase()
  const replica = cleanString(artifact.replica_status).toLowerCase()

  if (artifact.webdav_node_disabled && !artifact.local_available && !artifact.staging_available) {
    return {
      label: '远端节点已停用',
      tone: 'warning',
      hint: `绑定的 WebDAV 节点${artifact.webdav_node_id ? `（${artifact.webdav_node_id}）` : ''}已停用，当前无本地副本可读。`,
    }
  }
  if (replica === 'sync_failed') {
    return {
      label: artifact.readable ? '可读 · WebDAV 补传失败' : 'WebDAV 补传失败',
      tone: 'danger',
      hint: artifact.readable
        ? '本地/暂存副本仍可查看，远端补传失败不影响生图成功与计量，可在图库存储管理发起重试。'
        : '远端补传失败且无本地可读副本。',
    }
  }
  if (replica === 'pending_sync') {
    return {
      label: artifact.readable ? '可读 · WebDAV 待补传' : 'WebDAV 待补传',
      tone: 'warning',
      hint: '等待后台补传至 WebDAV；待补传不算生图失败，授权可读副本可直接预览。',
    }
  }
  if (!artifact.readable) {
    if (code === 'expired' || artifact.local_expired || artifact.remote_expired) {
      return {
        label: '副本已过期',
        tone: 'danger',
        hint: '文件已超过保留期被清理；文件过期不撤销既有生图成功与计量记录。',
      }
    }
    if (code === 'ownership_mismatch' || code === 'conflict') {
      return {
        label: '归属校验冲突',
        tone: 'danger',
        hint: '图库记录与任务归属或摘要不一致，已拒绝展示并阻止替代读取。',
      }
    }
    return {
      label: '副本缺失/不可用',
      tone: 'danger',
      hint: '当前无可用本地或远端副本，不以同名文件替代。',
    }
  }
  if (artifact.local_available && artifact.webdav_available) {
    return {
      label: '本地 + WebDAV 可用',
      tone: 'success',
      hint: '本地原图与远端核验副本均可用。',
    }
  }
  if (artifact.webdav_available) {
    return {
      label: 'WebDAV 远端可用',
      tone: 'info',
      hint: artifact.local_expired
        ? '本地副本已过期，当前可经 WebDAV 远端按需授权读取。'
        : '当前可经 WebDAV 远端按需授权读取。',
    }
  }
  if (artifact.staging_available && !artifact.local_available) {
    return {
      label: '暂存副本可用',
      tone: 'warning',
      hint: '私有暂存副本可读，等待补传完成。',
    }
  }
  return {
    label: '本地可用',
    tone: 'success',
    hint: '本地原图可用。',
  }
}

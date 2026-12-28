import apiClient from './client'
import {
  composePrivateMediaUrl,
  extractPrivateMediaLogicalPath,
  readBrowserPathRuntime,
} from '@/lib/runtimePaths'

export type GalleryMediaType = 'all' | 'image'

export type GalleryReplicaStatus =
  | 'available'
  | 'missing_local'
  | 'pending_sync'
  | 'sync_failed'
  | 'synced'
  | 'expired'
  | string

export interface GalleryFile {
  filename: string
  path: string
  url: string
  thumbnail_url: string
  size: number
  created_at: string
  mtime: number
  date: string
  type: 'image'
  expired: boolean
  expires_in_seconds: number | null
  tags: string[]
  storage: string
  local: boolean
  webdav: boolean
  width: number | null
  height: number | null
  /** P4 私有暂存是否可读 */
  staging_available?: boolean
  /** 绑定的 WebDAV 节点稳定 ID（非远端直链） */
  webdav_node_id?: string
  /** 副本综合状态（available / missing_local / pending_sync / sync_failed / synced / expired） */
  replica_status?: GalleryReplicaStatus
  /** 远端副本首次上传并核验成功 UTC 时间（远端保留期起算点） */
  first_verified_at?: string | null
  /** 本地正式原图是否已过期 */
  local_expired?: boolean
  /** WebDAV 远端副本是否已过期 */
  remote_expired?: boolean
  /** 最近一次脱敏同步错误原因 */
  last_sync_error?: string
  /** WebDAV 远端副本剩余有效秒数（null 表示永久或无远端副本） */
  remote_expires_in_seconds?: number | null
  /** 绑定的 WebDAV 节点当前是否已停用 */
  webdav_node_disabled?: boolean
  /** 产出渠道 ID（chatgpt / vivify / igly） */
  channel_id?: string
  /** 产出模型名 */
  model?: string
}

export interface GalleryFileRaw extends Record<string, any> {
  filename?: string
  name?: string
  path?: string
  rel?: string
  url?: string
  thumbnail_url?: string
  size?: number
  created_at?: string
  date?: string
  expired?: boolean
  expires_in_seconds?: number | null
  tags?: string[]
  storage?: string
  local?: boolean
  webdav?: boolean
  width?: number | null
  height?: number | null
  staging_available?: boolean
  webdav_node_id?: string
  webdav_node_disabled?: boolean
  replica_status?: GalleryReplicaStatus
  first_verified_at?: string | null
  local_expired?: boolean
  remote_expired?: boolean
  last_sync_error?: string
  remote_expires_in_seconds?: number | null
  channel_id?: string
  model?: string
}

export interface MediaSyncErrorItem {
  job_id?: string
  rel: string
  node_id: string
  source_kind?: string
  batch_id?: string
  status?: string
  attempts: number
  max_attempts: number
  last_error: string
  updated_at: number
}

export interface MediaSyncStatus {
  paused?: boolean
  total?: number
  pending: number
  running: number
  cleanup_staging: number
  succeeded: number
  failed: number
  paused_node_disabled: number
  active_batch_id: string
  batch_total: number
  batch_succeeded: number
  batch_failed: number
  batch_pending: number
  recent_errors: MediaSyncErrorItem[]
}

export interface MediaSyncHistoryRequest {
  node_id?: string
}

export interface MediaSyncHistoryResponse {
  ok: boolean
  batch_id: string
  node_id?: string
  scanned?: number
  enqueued: number
  skipped_already_synced: number
  skipped_already_queued: number
  skipped_no_local?: number
  skipped_unowned?: number
  skipped_expired?: number
  skipped_other_node?: number
}

export type MediaHistorySyncResponse = MediaSyncHistoryResponse

export interface MediaSyncRetryRequest {
  rels?: string[]
  job_ids?: string[]
}

export interface MediaSyncRetryResponse {
  ok: boolean
  retried: number
}

export interface MediaReconcileRequest {
  verify_remote?: boolean
  node_id?: string
}

export interface MediaReconcileResponse {
  ok: boolean
  available: number
  missing: number
  staging_available?: number
  staging_missing?: number
  remote_scanned?: number
  remote_verified?: number
  remote_missing?: number
  remote_mismatch?: number
  remote_skipped_disabled?: number
  remote_errors?: number
}

export interface MediaRetentionLocalReport {
  scanned: number
  removed: number
  freed_bytes: number
  protected_unsynced: number
  skipped_no_timestamp?: number
  errors: number
}

export interface MediaRetentionRemoteReport {
  enabled: boolean
  scanned: number
  candidates: number
  removed: number
  freed_bytes: number
  protected_unowned: number
  protected_mismatch: number
  protected_in_flight: number
  skipped_no_verified_at?: number
  skipped_disabled: number
  errors: number
}

export interface MediaRetentionThumbnailsReport {
  scanned: number
  removed: number
  freed_bytes: number
  errors: number
}

export interface MediaRetentionRunReport {
  run_at: string
  local: MediaRetentionLocalReport
  remote: MediaRetentionRemoteReport
  thumbnails: MediaRetentionThumbnailsReport
}

export interface MediaRetentionRunResponse {
  ok: boolean
  report: MediaRetentionRunReport
}

export interface GalleryResponse {
  files: GalleryFile[]
  total: number
  total_size: number
  retention_days: number
  counts: {
    all: number
    image: number
  }
  media_type: GalleryMediaType
  page: number
  page_size: number
  page_count: number
}

export interface ImageStorageStats {
  disk_total_mb: number
  disk_used_mb: number
  disk_free_mb: number
  image_count: number
  image_size_mb: number
  image_size_bytes: number
  /** 数据库图库总记录数（含仅远端或本地已过期记录） */
  catalog_count?: number
}

export type StorageStats = ImageStorageStats

export interface ImageCompressResult {
  compressed: number
  saved_bytes: number
  saved_mb: number
}

export interface ImageCleanupTargetResult {
  removed: number
  freed_mb?: number
  target_free_mb: number
  current_free_mb: number
  done: boolean
  dry_run?: boolean
}

type BackendImageItem = GalleryFileRaw

type BackendImagesResponse = {
  items?: BackendImageItem[]
  total?: number
  total_size?: number
  retention_days?: number
  counts?: Partial<GalleryResponse['counts']>
  limit?: number
  offset?: number
  page?: number
  page_size?: number
  page_count?: number
  has_more?: boolean
}

type BackendTagsResponse = {
  tags?: string[]
}

type BackendSettingsResponse = {
  config?: {
    image_retention_days?: number
    image_storage?: {
      local_retention_days?: number
    }
    basic?: {
      image_expire_hours?: number
    }
  }
}

export type GalleryFilesParams = {
  page?: number
  page_size?: number
  media_type?: GalleryMediaType
  channel?: string
  tag?: string
  search?: string
  start_date?: string
  end_date?: string
}

export interface GalleryMediaPathOptions {
  mountBase?: string | null
  envApiUrl?: string | null
  trustedOrigin?: string | null
  fallbackLogicalPath?: string | null
}

function cleanString(value: unknown): string {
  return String(value || '').trim()
}

function parseTimeMs(value: unknown): number {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return value > 10_000_000_000 ? Math.floor(value) : Math.floor(value * 1000)
  }
  const raw = cleanString(value)
  if (!raw) return 0
  const parsed = Date.parse(raw.replace(' ', 'T'))
  return Number.isNaN(parsed) ? 0 : parsed
}

function normalizeTags(value: unknown): string[] {
  if (!Array.isArray(value)) return []
  return Array.from(new Set(value.map((item) => cleanString(item)).filter(Boolean)))
}

const CANONICAL_GALLERY_CHANNELS = new Set(['chatgpt', 'vivify', 'igly'])

export function normalizeGalleryChannelParam(value?: string | null): string | undefined {
  const normalized = cleanString(value).toLowerCase()
  if (!normalized || normalized === 'all') return undefined
  return CANONICAL_GALLERY_CHANNELS.has(normalized) ? normalized : undefined
}

function encodeLogicalRelPath(rawPath: string): string {
  return rawPath
    .split('/')
    .map((segment) => encodeURIComponent(segment))
    .join('/')
}

/**
 * 提取受控逻辑私有媒体路径（`/images/...` 或 `/image-thumbnails/...`）：
 * 严禁接纳任意外部源链接或路径穿越，校验失败时仅回落到经校验的本地逻辑路径。
 */
export function relativeUrl(
  value: string,
  fallbackPath: string,
  options?: GalleryMediaPathOptions & { fallbackPrefix?: '/images/' | '/image-thumbnails/' },
): string {
  const runtime = readBrowserPathRuntime()
  const resolvedOptions = {
    mountBase: options?.mountBase !== undefined ? options.mountBase : runtime.mountBase,
    envApiUrl: options?.envApiUrl !== undefined ? options.envApiUrl : runtime.envApiUrl,
    trustedOrigin: options?.trustedOrigin !== undefined ? options.trustedOrigin : runtime.trustedOrigin,
  }
  const extracted = extractPrivateMediaLogicalPath(value, resolvedOptions)
  if (extracted) return extracted
  const trimmedFallback = cleanString(fallbackPath).replace(/^\/+/, '')
  if (!trimmedFallback) return ''
  const prefix = options?.fallbackPrefix || '/images/'
  return extractPrivateMediaLogicalPath(`${prefix}${encodeLogicalRelPath(trimmedFallback)}`, resolvedOptions)
}

/**
 * 组合可信同源私有媒体访问地址：先校验逻辑私图路径，再按部署挂载前缀（如 `/jovemage/`）或显式 API 基址拼接。
 * 拒绝任意外部源链接，避免前缀部署下漏拼或重复拼接；`url` 为空但提供 `fallbackLogicalPath` 时仍允许安全回落。
 */
export function resolveGalleryFileUrl(
  url: string,
  baseOrOptions?: string | GalleryMediaPathOptions,
): string {
  const raw = cleanString(url)
  const fallback = typeof baseOrOptions === 'object' ? cleanString(baseOrOptions?.fallbackLogicalPath) : ''
  if (!raw && !fallback) return ''
  const runtime = readBrowserPathRuntime()
  let resolvedOptions: GalleryMediaPathOptions
  if (typeof baseOrOptions === 'string') {
    const legacyBase = cleanString(baseOrOptions)
    resolvedOptions = {
      mountBase: runtime.mountBase,
      envApiUrl: legacyBase && legacyBase !== runtime.trustedOrigin ? legacyBase : runtime.envApiUrl,
      trustedOrigin: runtime.trustedOrigin,
    }
  } else {
    resolvedOptions = {
      mountBase: baseOrOptions?.mountBase !== undefined ? baseOrOptions.mountBase : runtime.mountBase,
      envApiUrl: baseOrOptions?.envApiUrl !== undefined ? baseOrOptions.envApiUrl : runtime.envApiUrl,
      trustedOrigin: baseOrOptions?.trustedOrigin !== undefined ? baseOrOptions.trustedOrigin : runtime.trustedOrigin,
      fallbackLogicalPath: baseOrOptions?.fallbackLogicalPath,
    }
  }
  return composePrivateMediaUrl(raw, resolvedOptions)
}

function expiryFor(createdAtMs: number, retentionDays: number) {
  if (!createdAtMs || retentionDays <= 0) {
    return { expired: false, expires_in_seconds: null }
  }
  const expiresAt = createdAtMs + retentionDays * 86400 * 1000
  const remaining = Math.floor((expiresAt - Date.now()) / 1000)
  return {
    expired: remaining <= 0,
    expires_in_seconds: Math.max(0, remaining),
  }
}

function expiryForItem(item: BackendImageItem, createdAtMs: number, retentionDays: number) {
  if (typeof item.expired === 'boolean' || item.expires_in_seconds !== undefined) {
    const remaining = item.expires_in_seconds === null || item.expires_in_seconds === undefined
      ? null
      : Math.max(0, Number(item.expires_in_seconds) || 0)
    return {
      expired: Boolean(item.expired),
      expires_in_seconds: remaining,
    }
  }
  return expiryFor(createdAtMs, retentionDays)
}

function optionalBool(value: unknown): boolean | undefined {
  if (value === undefined || value === null) return undefined
  return Boolean(value)
}

function optionalNullableNumber(value: unknown): number | null | undefined {
  if (value === undefined) return undefined
  if (
    value === null ||
    typeof value === 'boolean' ||
    (typeof value === 'string' && value.trim() === '')
  ) {
    return null
  }
  const parsed = Number(value)
  return Number.isFinite(parsed) ? Math.max(0, parsed) : null
}

function nullableDimension(value: unknown): number | null {
  if (
    value === null ||
    value === undefined ||
    typeof value === 'boolean' ||
    (typeof value === 'string' && value.trim() === '')
  ) {
    return null
  }
  const parsed = Number(value)
  return Number.isFinite(parsed) ? parsed : null
}

function mapStorageStats(raw: unknown): ImageStorageStats {
  const source = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  const catalogRaw = source.catalog_count
  const hasCatalogCount = !(
    catalogRaw === null ||
    catalogRaw === undefined ||
    typeof catalogRaw === 'boolean' ||
    (typeof catalogRaw === 'string' && catalogRaw.trim() === '')
  )
  const parsedCatalogCount = hasCatalogCount ? Number(catalogRaw) : Number.NaN
  return {
    disk_total_mb: Number(source.disk_total_mb ?? 0) || 0,
    disk_used_mb: Number(source.disk_used_mb ?? 0) || 0,
    disk_free_mb: Number(source.disk_free_mb ?? 0) || 0,
    image_count: Number(source.image_count ?? 0) || 0,
    image_size_mb: Number(source.image_size_mb ?? 0) || 0,
    image_size_bytes: Number(source.image_size_bytes ?? 0) || 0,
    ...(Number.isFinite(parsedCatalogCount) && parsedCatalogCount >= 0
      ? { catalog_count: Math.trunc(parsedCatalogCount) }
      : {}),
  }
}

function mapFile(item: BackendImageItem, retentionDays: number): GalleryFile {
  const path = cleanString(item.path || item.rel || item.name)
  const name = cleanString(item.filename || item.name || path.split('/').pop() || path)
  const createdAt = cleanString(item.created_at)
  const createdAtMs = parseTimeMs(createdAt)
  const expiry = expiryForItem(item, createdAtMs, retentionDays)
  const safePath = path || name

  const local = Boolean(item.local ?? true)
  const webdav = Boolean(item.webdav ?? false)
  const stagingAvailable = optionalBool(item.staging_available)
  const localExpired = optionalBool(item.local_expired)
  const remoteExpired = optionalBool(item.remote_expired)
  const replicaStatus = cleanString(item.replica_status) || undefined
  const webdavNodeId = cleanString(item.webdav_node_id) || undefined
  const firstVerifiedAt = item.first_verified_at === undefined
    ? undefined
    : (item.first_verified_at === null ? null : (cleanString(item.first_verified_at) || null))
  const lastSyncError = cleanString(item.last_sync_error) || undefined
  const remoteExpiresInSeconds = optionalNullableNumber(item.remote_expires_in_seconds)
  const webdavNodeDisabled = optionalBool(item.webdav_node_disabled)
  const channelId = cleanString(item.channel_id) || undefined
  const model = cleanString(item.model) || undefined

  // 后端显式返回布尔值 expired 时直接信任后端 ApplyReplicaExpiry 权威值；
  // 仅当缺失时使用前端回落计算（不把本地过期错误等同为有可读远端/暂存时的整图过期）。
  const hasReadableRemote = webdav && remoteExpired !== true && webdavNodeDisabled !== true
  const hasReadableStaging = Boolean(stagingAvailable)
  const wholeImageExpired = typeof item.expired === 'boolean'
    ? item.expired
    : (hasReadableRemote || hasReadableStaging ? false : expiry.expired)

  return {
    filename: name || safePath,
    path: safePath,
    url: relativeUrl(cleanString(item.url), safePath, { fallbackPrefix: '/images/' }),
    thumbnail_url: relativeUrl(cleanString(item.thumbnail_url), safePath, { fallbackPrefix: '/image-thumbnails/' }),
    size: Number(item.size || 0),
    created_at: createdAt,
    mtime: createdAtMs ? Math.floor(createdAtMs / 1000) : 0,
    date: cleanString(item.date),
    type: 'image',
    expired: wholeImageExpired,
    expires_in_seconds: expiry.expires_in_seconds,
    tags: normalizeTags(item.tags),
    storage: cleanString(item.storage || (webdav ? (local ? 'both' : 'webdav') : 'local')),
    local,
    webdav,
    width: nullableDimension(item.width),
    height: nullableDimension(item.height),
    ...(stagingAvailable !== undefined ? { staging_available: stagingAvailable } : {}),
    ...(webdavNodeId !== undefined ? { webdav_node_id: webdavNodeId } : {}),
    ...(webdavNodeDisabled !== undefined ? { webdav_node_disabled: webdavNodeDisabled } : {}),
    ...(replicaStatus !== undefined ? { replica_status: replicaStatus } : {}),
    ...(firstVerifiedAt !== undefined ? { first_verified_at: firstVerifiedAt } : {}),
    ...(localExpired !== undefined ? { local_expired: localExpired } : {}),
    ...(remoteExpired !== undefined ? { remote_expired: remoteExpired } : {}),
    ...(lastSyncError !== undefined ? { last_sync_error: lastSyncError } : {}),
    ...(remoteExpiresInSeconds !== undefined ? { remote_expires_in_seconds: remoteExpiresInSeconds } : {}),
    ...(channelId !== undefined ? { channel_id: channelId } : {}),
    ...(model !== undefined ? { model } : {}),
  }
}

function paginate<T>(items: T[], page: number, pageSize: number) {
  const safePageSize = Math.min(Math.max(Number(pageSize || 24), 1), 200)
  const pageCount = Math.max(1, Math.ceil(items.length / safePageSize))
  const safePage = Math.min(Math.max(Number(page || 1), 1), pageCount)
  const start = (safePage - 1) * safePageSize
  return {
    items: items.slice(start, start + safePageSize),
    page: safePage,
    pageSize: safePageSize,
    pageCount,
  }
}

function countByType(files: GalleryFile[]) {
  return {
    all: files.length,
    image: files.length,
  }
}

function matchesSearch(file: GalleryFile, search: string) {
  const keyword = search.trim().toLowerCase()
  if (!keyword) return true
  return [
    file.filename,
    file.path,
    file.created_at,
    file.storage,
    file.channel_id,
    file.model,
    ...file.tags,
  ].some((value) => cleanString(value).toLowerCase().includes(keyword))
}

async function getRetentionDays(requestOptions?: { signal?: AbortSignal }) {
  try {
    const settings = await apiClient.get<never, BackendSettingsResponse>('/api/settings', {
      signal: requestOptions?.signal,
    })
    const candidates = [
      settings.config?.image_storage?.local_retention_days,
      settings.config?.image_retention_days,
      settings.config?.basic?.image_expire_hours,
    ]
    for (const raw of candidates) {
      if (
        raw === null ||
        raw === undefined ||
        typeof raw === 'boolean' ||
        (typeof raw === 'string' && String(raw).trim() === '')
      ) {
        continue
      }
      const value = Number(raw)
      if (Number.isFinite(value) && value >= 0) {
        return Math.floor(value)
      }
    }
    return 15
  } catch {
    return 15
  }
}

export type GalleryListParams = GalleryFilesParams & {
  limit?: number
  offset?: number
}

export function buildGalleryQueryParams(params?: GalleryListParams): Record<string, string | number> {
  const requestParams: Record<string, string | number> = {}
  const normalizedChannel = normalizeGalleryChannelParam(params?.channel)
  if (normalizedChannel) requestParams.channel = normalizedChannel
  if (params?.start_date) requestParams.start_date = cleanString(params.start_date)
  if (params?.end_date) requestParams.end_date = cleanString(params.end_date)
  if (params?.media_type && params.media_type !== 'all') requestParams.media_type = params.media_type
  if (params?.tag && params.tag !== 'all') requestParams.tag = cleanString(params.tag)
  if (params?.search) requestParams.search = cleanString(params.search)
  if (params?.limit !== undefined && Number.isFinite(params.limit)) requestParams.limit = Number(params.limit)
  if (params?.offset !== undefined && Number.isFinite(params.offset)) requestParams.offset = Number(params.offset)
  return requestParams
}

async function listMappedFiles(
  params?: GalleryListParams,
  requestOptions?: { signal?: AbortSignal },
) {
  const requestParams = buildGalleryQueryParams(params)
  const images = await apiClient.get<never, BackendImagesResponse>('/api/images', {
    params: requestParams,
    signal: requestOptions?.signal,
  })
  const responseRetentionDays = images.retention_days === undefined || images.retention_days === null
    ? Number.NaN
    : Number(images.retention_days)
  const retentionDays = Number.isFinite(responseRetentionDays) && responseRetentionDays >= 0
    ? Math.floor(responseRetentionDays)
    : await getRetentionDays(requestOptions)

  return {
    files: (images.items || []).map((item) => mapFile(item, retentionDays)),
    retentionDays,
    meta: images,
  }
}

export const galleryApi = {
  getFiles: async (
    params?: GalleryFilesParams,
    requestOptions?: { signal?: AbortSignal },
  ): Promise<GalleryResponse> => {
    const mediaType: GalleryMediaType = params?.media_type || 'all'
    const normalizedChannel = normalizeGalleryChannelParam(params?.channel)
    const tag = cleanString(params?.tag)
    const search = cleanString(params?.search)
    const pageSize = Math.min(Math.max(Number(params?.page_size || 24), 1), 200)
    const requestedPage = Math.max(Number(params?.page || 1), 1)
    const { files, retentionDays, meta } = await listMappedFiles(
      {
        channel: normalizedChannel,
        start_date: params?.start_date,
        end_date: params?.end_date,
        media_type: mediaType,
        tag,
        search,
        limit: pageSize,
        offset: (requestedPage - 1) * pageSize,
      },
      requestOptions,
    )
    const serverPaged = Number.isFinite(Number(meta.total))
    if (serverPaged) {
      const total = Number(meta.total || 0)
      const responsePageSize = Math.max(Number(meta.page_size || pageSize), 1)
      return {
        files,
        total,
        total_size: Number(meta.total_size || 0),
        retention_days: retentionDays,
        counts: {
          all: Number(meta.counts?.all ?? total),
          image: Number(meta.counts?.image ?? total),
        },
        media_type: mediaType,
        page: Math.max(Number(meta.page || 1), 1),
        page_size: responsePageSize,
        page_count: Math.max(Number(meta.page_count || Math.ceil(total / responsePageSize) || 1), 1),
      }
    }

    const counts = countByType(files)
    const filtered = files.filter((file) => {
      if (normalizedChannel && cleanString(file.channel_id).toLowerCase() !== normalizedChannel) return false
      if (tag && tag !== 'all' && !file.tags.includes(tag)) return false
      return matchesSearch(file, search)
    })
    const page = paginate(filtered, requestedPage, pageSize)
    return {
      files: page.items,
      total: filtered.length,
      total_size: filtered.reduce((sum, file) => sum + file.size, 0),
      retention_days: retentionDays,
      counts,
      media_type: mediaType,
      page: page.page,
      page_size: page.pageSize,
      page_count: page.pageCount,
    }
  },

  getTags: async (requestOptions?: { signal?: AbortSignal }) => {
    const response = await apiClient.get<never, BackendTagsResponse>('/api/images/tags', {
      signal: requestOptions?.signal,
    })
    return Array.from(new Set((response.tags || []).map((tag) => cleanString(tag)).filter(Boolean)))
  },

  updateTags: (path: string, tags: string[]) =>
    apiClient.post<{ path: string; tags: string[] }, { ok: boolean; tags: string[] }>('/api/images/tags', {
      path,
      tags,
    }),

  deleteTag: (tag: string) =>
    apiClient.delete<never, { ok: boolean; removed_from: number }>(`/api/images/tags/${encodeURIComponent(tag)}`),

  getStorage: async (requestOptions?: { signal?: AbortSignal }): Promise<ImageStorageStats> => {
    const raw = await apiClient.get<never, unknown>('/api/images/storage', {
      signal: requestOptions?.signal,
    })
    return mapStorageStats(raw)
  },

  getSyncStatus: (batchId?: string, requestOptions?: { signal?: AbortSignal }) =>
    apiClient.get<never, MediaSyncStatus>('/api/images/sync/status', {
      params: batchId ? { batch_id: batchId } : undefined,
      signal: requestOptions?.signal,
    }),

  syncHistory: (payload: MediaSyncHistoryRequest = {}) =>
    apiClient.post<MediaSyncHistoryRequest, MediaSyncHistoryResponse>('/api/images/sync/history', payload),

  retrySync: (payload: MediaSyncRetryRequest = {}) =>
    apiClient.post<MediaSyncRetryRequest, MediaSyncRetryResponse>('/api/images/sync/retry', payload),

  reconcile: (payload: MediaReconcileRequest = {}) =>
    apiClient.post<MediaReconcileRequest, MediaReconcileResponse>('/api/images/reconcile', payload, {
      timeout: 120000,
    }),

  runMediaRetention: () => runMediaRetention(),
}

export function runMediaRetention() {
  return apiClient.post<Record<string, never>, MediaRetentionRunResponse>('/api/images/retention/run', {}, {
    timeout: 120000,
  })
}

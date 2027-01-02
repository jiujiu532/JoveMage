import {
  ConsoleServiceError,
  type GalleryImageItem,
  type ImageStorageNodeItem,
  type ImageTaskArtifactItem,
  type ImageTaskDetailItem,
  type ImageTaskSettlementState,
} from '@/contracts/console'
import {
  buildPrivateMediaLogicalPathFromRel,
  composePrivateMediaUrl,
  extractPrivateMediaLogicalPath,
} from '@/lib/mediaPaths'
import {
  resolveReplicaState,
  sanitizeSyncError,
  type ReplicaBadgeTone,
  type ReplicaDisplayState,
} from '@/lib/mediaReplica'
import type { GalleryUrlSearch } from '@/lib/routes'
import type { BadgeProps } from '@/components/ui/badge'

export const GALLERY_MEDIA_CHANNELS = [
  { value: 'all', label: '全部渠道' },
  { value: 'chatgpt', label: 'ChatGPT' },
  { value: 'vivify', label: 'Vivify' },
  { value: 'igly', label: 'igly' },
] as const

export interface LightboxMediaItem {
  /** 真实图库相对路径 rel（若来自未命中 rel 的聚焦产物，可能为空串） */
  readonly rel: string
  readonly hasRealRel: boolean
  readonly name: string
  readonly filename: string
  readonly url: string
  readonly thumbnailUrl: string
  readonly size: number | null
  readonly width: number | null
  readonly height: number | null
  readonly createdAt: string
  readonly date: string
  readonly channelId: string
  readonly lineId: string
  readonly model: string
  readonly operation: string
  readonly taskId: string
  readonly callId: string
  readonly sourceKind?: 'call' | 'legacy_task' | 'admin_diagnostic'
  readonly tags: string[]
  readonly replica: ReplicaDisplayState
  readonly expiresInSeconds: number | null
  readonly remoteExpiresInSeconds: number | null
  readonly webdavNodeId: string
  /** 仅当来自当前页完整 GalleryImageItem 且具真实 rel 时允许单图标签编辑 */
  readonly fullGalleryItem: GalleryImageItem | null
  /** 若来自聚焦任务产物，记录真实零基 imageIndex */
  readonly artifactImageIndex?: number
}

export type GalleryWriteErrorKind =
  | 'maintenance'
  | 'not_found'
  | 'conflict'
  | 'payload_too_large'
  | 'outcome_unknown'
  | 'validation'
  | 'generic'

export interface ClassifiedGalleryError {
  readonly kind: GalleryWriteErrorKind
  readonly message: string
  readonly outcomeUnknown: boolean
}

const EXPLICIT_SCHEME_OR_PROTOCOL_RE = /^(?:[a-z][a-z0-9+.-]*:|\/\/)/i
const SUPPORTED_THUMBNAIL_EXT_RE = /\.(?:png|jpe?g|webp|gif|bmp|avif)$/i

function hasControlCharInMediaUrl(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    if (code <= 0x1f || code === 0x7f) return true
  }
  return false
}

/**
 * 规范化 URL 查询对象的稳定签名，用于识别页内自发导航与浏览器前进/后退外部导航。
 */
export function serializeGalleryUrlSig(search: GalleryUrlSearch): string {
  return [
    search.channel ?? '',
    search.start_date ?? '',
    search.end_date ?? '',
    search.page ?? '',
    search.page_size ?? '',
  ].join('|')
}

/**
 * 格式化字节容量，绝不对非法或负数输出 NaN。
 */
export function formatGalleryBytes(bytes: number | null | undefined): string {
  if (typeof bytes !== 'number' || !Number.isFinite(bytes) || bytes <= 0) {
    return '0 B'
  }
  if (bytes < 1024) return `${Math.round(bytes)} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  if (bytes < 1024 * 1024 * 1024) {
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
  }
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`
}

/**
 * 将后端以 MB 为单位的磁盘容量转为易读文本。
 */
export function formatGalleryMb(mb: number | null | undefined): string {
  if (typeof mb !== 'number' || !Number.isFinite(mb) || mb < 0) return '—'
  return formatGalleryBytes(mb * 1024 * 1024)
}

/**
 * 映射渠道展示名称（未知保留原值或空串，绝不猜测回落）。
 */
export function formatGalleryChannelName(channelId?: string | null): string {
  const lower = String(channelId ?? '')
    .trim()
    .toLowerCase()
  if (lower === 'chatgpt') return 'ChatGPT'
  if (lower === 'vivify') return 'Vivify'
  if (lower === 'igly') return 'igly'
  return String(channelId ?? '').trim()
}

/**
 * 将 `resolveReplicaState` 语义色调映射至 DawmUI `Badge` variant。
 */
export function replicaToneToBadgeVariant(
  tone: ReplicaBadgeTone,
): NonNullable<BadgeProps['variant']> {
  switch (tone) {
    case 'success':
      return 'normal'
    case 'info':
      return 'info'
    case 'warning':
      return 'limited'
    case 'danger':
      return 'abnormal'
    case 'muted':
      return 'disabled'
    case 'default':
    default:
      return 'neutral'
  }
}

/**
 * 任务生成状态中文标签与徽章语义。
 */
export function getTaskGenerationBadge(state: string): {
  label: string
  variant: NonNullable<BadgeProps['variant']>
} {
  const normalized = String(state || '')
    .trim()
    .toLowerCase()
  switch (normalized) {
    case 'succeeded':
      return { label: '生成成功', variant: 'normal' }
    case 'result_saved':
      return { label: '产物已保存', variant: 'info' }
    case 'pending_verification':
      return { label: '待核验', variant: 'limited' }
    case 'submitting':
      return { label: '提交中', variant: 'primary' }
    case 'failed':
      return { label: '生成失败', variant: 'abnormal' }
    default:
      return { label: state || '未知状态', variant: 'neutral' }
  }
}

/**
 * 任务计量状态中文标签与徽章语义（与生成状态、存储副本状态严格独立）。
 */
export function getTaskSettlementBadge(
  state: ImageTaskSettlementState | string,
): {
  label: string
  variant: NonNullable<BadgeProps['variant']>
} {
  const normalized = String(state || '')
    .trim()
    .toLowerCase()
  switch (normalized) {
    case 'settled':
      return { label: '已结算', variant: 'normal' }
    case 'pending_settlement':
      return { label: '待结算', variant: 'limited' }
    case 'not_succeeded':
      return { label: '未结算（未成功）', variant: 'neutral' }
    case 'conflict':
      return { label: '计量冲突', variant: 'abnormal' }
    case 'unknown':
    default:
      return { label: '计量未知', variant: 'disabled' }
  }
}

/**
 * 解析同源私有原图地址：
 * - 先校验 `rawUrl`；仅当 `rawUrl` 为无外站协议的同源 `/images/` 形态且因未编码 `#`/`?` 失败时，
 *   才回退至 `buildPrivateMediaLogicalPathFromRel(rel, '/images/')`；
 * - 若 `rawUrl` 为空串或携带跨源/非法协议/穿越段，严格 fail-closed 返回空串，绝不隐式补造地址。
 */
export function resolveSafeOriginalMediaUrl(
  rawUrl: string | null | undefined,
  rel?: string | null,
): string {
  const trimmedUrl = String(rawUrl ?? '').trim()
  if (!trimmedUrl) return ''

  const direct = composePrivateMediaUrl(trimmedUrl)
  if (direct) return direct

  // 仅允许对同源未编码特殊字符的 /images/ 相对/站内地址回落至受控 rel 逻辑路径
  if (
    !EXPLICIT_SCHEME_OR_PROTOCOL_RE.test(trimmedUrl) &&
    !trimmedUrl.includes('..') &&
    !trimmedUrl.includes('\\') &&
    (trimmedUrl.startsWith('/images/') || trimmedUrl.startsWith('images/'))
  ) {
    const cleanRel = String(rel ?? '').trim()
    if (cleanRel) {
      const fallbackLogical = buildPrivateMediaLogicalPathFromRel(
        cleanRel,
        '/images/',
      )
      if (fallbackLogical) {
        return composePrivateMediaUrl(fallbackLogical)
      }
    }
  }

  return ''
}

/**
 * 解析同源私有缩略图地址（严格沿用原始相对路径，绝不追加 `.png`，绝不回落至完整原图）：
 * - 遇到显式跨源协议、协议相对 `//`、路径穿越 `..`、反斜杠、控制字符、非光栅图扩展名
 *   或非 `/image-thumbnails/` 路径时，严格 fail-closed 返回空串；
 * - 仅当 `thumbnailUrl` 缺省，或无协议的 `/image-thumbnails/` 路径因文件名含未编码 `#`/`?`
 *   导致直解析失败时，才按合法 `rel` 安全编码构造 `/image-thumbnails/<rel>`。
 */
export function resolveSafeThumbnailMediaUrl(
  thumbnailUrl: string | null | undefined,
  _originalUrl?: string | null,
  rel?: string | null,
): { src: string; fallbackLogicalPath: string } {
  const cleanRel = String(rel ?? '').trim()
  const fallbackLogicalPath = cleanRel
    ? buildPrivateMediaLogicalPathFromRel(cleanRel, '/image-thumbnails/')
    : ''

  const trimmedThumb = String(thumbnailUrl ?? '').trim()

  // 1. 仅缺省时按合法 rel 构造受控缩略图地址（绝不回落原图）
  if (!trimmedThumb) {
    if (!fallbackLogicalPath) {
      return { src: '', fallbackLogicalPath: '' }
    }
    const src = composePrivateMediaUrl(fallbackLogicalPath)
    return src
      ? { src, fallbackLogicalPath }
      : { src: '', fallbackLogicalPath: '' }
  }

  // 2. 显式传入的缩略图地址必须严格通过同源私有路径校验且属于 /image-thumbnails/
  const logicalThumb = extractPrivateMediaLogicalPath(trimmedThumb)
  if (logicalThumb && logicalThumb.startsWith('/image-thumbnails/')) {
    const thumbDirect = composePrivateMediaUrl(trimmedThumb)
    if (thumbDirect) {
      return { src: thumbDirect, fallbackLogicalPath }
    }
  }

  // 3. 仅允许无协议的 /image-thumbnails/ 含未编码 #/? 且末段为合法光栅图扩展名时按 rel 重建
  if (
    !EXPLICIT_SCHEME_OR_PROTOCOL_RE.test(trimmedThumb) &&
    !trimmedThumb.includes('..') &&
    !trimmedThumb.includes('\\') &&
    !hasControlCharInMediaUrl(trimmedThumb) &&
    (trimmedThumb.startsWith('/image-thumbnails/') ||
      trimmedThumb.startsWith('image-thumbnails/')) &&
    (trimmedThumb.includes('#') || trimmedThumb.includes('?')) &&
    SUPPORTED_THUMBNAIL_EXT_RE.test(trimmedThumb) &&
    (cleanRel.includes('#') || cleanRel.includes('?')) &&
    fallbackLogicalPath
  ) {
    const src = composePrivateMediaUrl(fallbackLogicalPath)
    return src
      ? { src, fallbackLogicalPath }
      : { src: '', fallbackLogicalPath: '' }
  }

  return { src: '', fallbackLogicalPath: '' }
}

/**
 * 将普通图库页完整条目转换为灯箱视图模型。
 */
export function galleryItemToLightboxMedia(
  item: GalleryImageItem,
): LightboxMediaItem {
  const cleanRel = String(item.rel || item.path || '').trim()
  return {
    rel: cleanRel,
    hasRealRel: cleanRel.length > 0,
    name: item.name || item.filename || cleanRel || '未命名图片',
    filename: item.filename || item.name || 'jovemage-image.png',
    url: item.url,
    thumbnailUrl: item.thumbnailUrl,
    size: Number.isFinite(item.size) ? item.size : null,
    width: item.width,
    height: item.height,
    createdAt: item.createdAt,
    date: item.date,
    channelId: item.channelId,
    lineId: '',
    model: item.model,
    operation: item.operation,
    taskId: item.taskId,
    callId: item.callId || '',
    sourceKind: item.callId
      ? 'call'
      : item.taskId
        ? 'legacy_task'
        : undefined,
    tags: item.tags,
    replica: resolveReplicaState(item),
    expiresInSeconds: item.expiresInSeconds,
    remoteExpiresInSeconds: item.remoteExpiresInSeconds,
    webdavNodeId: item.webdavNodeId,
    fullGalleryItem: cleanRel.length > 0 ? item : null,
  }
}

/**
 * 将聚焦任务产物转换为灯箱视图模型；仅当真实 `rel` 命中当前页完整图库对象时附带 `fullGalleryItem`。
 */
export function taskArtifactToLightboxMedia(
  artifact: ImageTaskArtifactItem,
  taskItem: ImageTaskDetailItem,
  matchedFullItem: GalleryImageItem | null,
): LightboxMediaItem {
  if (matchedFullItem) {
    const base = galleryItemToLightboxMedia(matchedFullItem)
    const isAdminDiag = taskItem.callerKind === 'admin_diagnostic'
    return {
      ...base,
      lineId: taskItem.lineId || base.lineId,
      taskId: taskItem.taskId || base.taskId,
      sourceKind: isAdminDiag
        ? 'admin_diagnostic'
        : base.callId
          ? 'call'
          : taskItem.taskId || base.taskId
            ? 'legacy_task'
            : undefined,
      artifactImageIndex: artifact.imageIndex,
    }
  }

  const cleanRel = String(artifact.rel || '').trim()
  const baseName = cleanRel
    ? cleanRel.split('/').pop() || cleanRel
    : `task-${taskItem.taskId}-img-${artifact.imageIndex + 1}.png`

  return {
    rel: cleanRel,
    hasRealRel: cleanRel.length > 0,
    name: baseName,
    filename: baseName,
    url: artifact.url,
    thumbnailUrl: artifact.thumbnailUrl,
    size: artifact.size,
    width: artifact.width,
    height: artifact.height,
    createdAt: '',
    date: '',
    channelId: taskItem.channelId,
    lineId: taskItem.lineId,
    model: taskItem.model,
    operation: taskItem.operation,
    taskId: taskItem.taskId,
    callId: '',
    sourceKind:
      taskItem.callerKind === 'admin_diagnostic'
        ? 'admin_diagnostic'
        : taskItem.taskId
          ? 'legacy_task'
          : undefined,
    tags: [],
    replica: resolveReplicaState(artifact),
    expiresInSeconds: null,
    remoteExpiresInSeconds: artifact.remoteExpiresInSeconds,
    webdavNodeId: artifact.webdavNodeId,
    fullGalleryItem: null,
    artifactImageIndex: artifact.imageIndex,
  }
}

/**
 * 识别 `503 maintenance_mode` 全局维护错误。
 */
export function isMaintenanceError(err: unknown): boolean {
  if (!(err instanceof ConsoleServiceError)) return false
  return (
    err.kind === 'maintenance' ||
    err.code === 'maintenance_mode' ||
    (err.status === 503 && err.code === 'maintenance_mode')
  )
}

/**
 * 统一分类图库与存储运维接口错误，并执行二次脱敏。
 */
export function classifyGalleryError(
  err: unknown,
  fallbackMessage: string,
): ClassifiedGalleryError {
  if (err instanceof ConsoleServiceError) {
    const safeMsg = sanitizeSyncError(err.message) || fallbackMessage

    if (isMaintenanceError(err)) {
      return {
        kind: 'maintenance',
        message:
          '系统当前处于维护模式，已暂停写操作与后台轮询；请待维护结束后先刷新核对最新状态。',
        outcomeUnknown: false,
      }
    }

    if (err.outcomeUnknown) {
      return {
        kind: 'outcome_unknown',
        message:
          safeMsg ||
          '请求超时或响应异常，无法确认服务端是否已生效；请先刷新核实最新状态，切勿直接重发。',
        outcomeUnknown: true,
      }
    }

    if (err.status === 404 || err.code === 'not_found') {
      return {
        kind: 'not_found',
        message: safeMsg || '目标记录不存在或已被清理，请刷新核对。',
        outcomeUnknown: false,
      }
    }

    if (err.status === 409 || err.kind === 'conflict') {
      return {
        kind: 'conflict',
        message: safeMsg || '服务端状态或版本冲突，请先刷新核实最新状态后再操作。',
        outcomeUnknown: false,
      }
    }

    if (err.status === 413 || err.code === 'payload_too_large') {
      return {
        kind: 'payload_too_large',
        message: safeMsg || '提交内容超出服务端允许上限，请精简后再试。',
        outcomeUnknown: false,
      }
    }

    if (err.kind === 'validation' || err.status === 400) {
      return {
        kind: 'validation',
        message: safeMsg,
        outcomeUnknown: false,
      }
    }

    return {
      kind: 'generic',
      message: safeMsg,
      outcomeUnknown: false,
    }
  }

  if (err instanceof Error) {
    return {
      kind: 'generic',
      message: sanitizeSyncError(err.message) || fallbackMessage,
      outcomeUnknown: false,
    }
  }

  return {
    kind: 'generic',
    message: fallbackMessage,
    outcomeUnknown: false,
  }
}

/**
 * 解析历史补传目标节点预选规则：
 * - 优先沿用仍处于启用状态的当前选择；
 * - 否则优先选择已启用的默认节点；
 * - 若默认节点未配置或已停用，自动预选首个 `enabled === true` 节点并标记 `usedFallbackDefault=true`；
 * - 无任何启用节点时返回空串。
 */
export function resolvePreferredHistoryTargetNode(params: {
  nodes: readonly ImageStorageNodeItem[]
  defaultNodeId: string
  currentSelectedNodeId: string
}): {
  enabledNodes: ImageStorageNodeItem[]
  defaultEnabledNode: ImageStorageNodeItem | null
  selectedNodeId: string
  selectedNode: ImageStorageNodeItem | null
  usedFallbackDefault: boolean
} {
  const enabledNodes = params.nodes.filter((n) => n.enabled)
  const cleanDefaultId = params.defaultNodeId.trim()
  const defaultEnabledNode = cleanDefaultId
    ? (enabledNodes.find((n) => n.id === cleanDefaultId) ?? null)
    : null

  const cleanCurrent = params.currentSelectedNodeId.trim()
  const currentValid = cleanCurrent
    ? (enabledNodes.find((n) => n.id === cleanCurrent) ?? null)
    : null

  if (currentValid) {
    return {
      enabledNodes,
      defaultEnabledNode,
      selectedNodeId: currentValid.id,
      selectedNode: currentValid,
      usedFallbackDefault:
        !defaultEnabledNode && currentValid.id === enabledNodes[0]?.id,
    }
  }

  if (defaultEnabledNode) {
    return {
      enabledNodes,
      defaultEnabledNode,
      selectedNodeId: defaultEnabledNode.id,
      selectedNode: defaultEnabledNode,
      usedFallbackDefault: false,
    }
  }

  const firstEnabled = enabledNodes[0] ?? null
  return {
    enabledNodes,
    defaultEnabledNode: null,
    selectedNodeId: firstEnabled?.id ?? '',
    selectedNode: firstEnabled,
    usedFallbackDefault: Boolean(firstEnabled),
  }
}

/**
 * 判断同步队列是否存在仍需单飞轮询的进行中工作（含全局与批次待处理）。
 */
export function hasActiveStorageSyncWork(
  status: {
    paused: boolean
    pending: number
    running: number
    cleanupStaging: number
    batchPending: number
  } | null,
): boolean {
  if (!status || status.paused) return false
  return (
    status.pending > 0 ||
    status.running > 0 ||
    status.cleanupStaging > 0 ||
    status.batchPending > 0
  )
}

/**
 * 安全回焦辅助：优先回到原触发元素，若已不可聚焦则退回 `#console-page-heading`。
 */
export function restoreModalReturnFocus(target: HTMLElement | null): void {
  if (
    target &&
    target.isConnected &&
    !target.hasAttribute('disabled') &&
    target.getAttribute('aria-disabled') !== 'true' &&
    !target.hidden &&
    !target.closest('[hidden]') &&
    target.getAttribute('aria-hidden') !== 'true'
  ) {
    target.focus({ preventScroll: true })
    return
  }
  document.getElementById('console-page-heading')?.focus()
}

/**
 * 判断当前键盘事件是否处于表单输入态，用于屏蔽灯箱左右切图热键误触发。
 */
export function isEditableKeyboardTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  const tag = target.tagName.toLowerCase()
  if (tag === 'input' || tag === 'textarea' || tag === 'select') return true
  if (target.isContentEditable) return true
  return Boolean(target.closest('[contenteditable="true"]'))
}

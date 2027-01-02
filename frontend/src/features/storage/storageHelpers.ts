import {
  ConsoleServiceError,
  type ImageStorageMode,
  type ImageStorageSettingsSnapshot,
  type ImageStorageSettingsUpdateInput,
  type ImageStorageWebdavNodeConfig,
  type MediaSyncJobStatus,
} from '@/contracts/console'
import type { BadgeProps } from '@/components/ui/badge'
import { sanitizeSyncError } from '@/lib/mediaReplica'
import {
  DEFAULT_WEBDAV_ROOT_PATH,
  extractHttpUrlOrigin,
  isBlankOrSentinelPassword,
  isSameHttpOrigin,
  normalizeWebdavNodeUrl,
  normalizeWebdavRootPath,
  validatePublicBaseUrl,
  validateWebdavNodeId,
  validateWebdavNodeUrl,
  validateWebdavRootPath,
} from '@/lib/storageValidation'

export type StorageActiveTab = 'nodes' | 'sync' | 'maintenance'

export const STORAGE_TAB_PAGE_TITLES: Readonly<
  Record<StorageActiveTab, string>
> = {
  nodes: '节点配置',
  sync: '同步队列',
  maintenance: '清理与核验',
}

export const STORAGE_TAB_PATHS: Readonly<
  Record<StorageActiveTab, '/storage' | '/storage/sync' | '/storage/maintenance'>
> = {
  nodes: '/storage',
  sync: '/storage/sync',
  maintenance: '/storage/maintenance',
}

export interface ImageStorageNodeDraft {
  readonly id: string
  readonly name: string
  readonly url: string
  readonly rootPath: string
  readonly username: string
  /** 仅保存用户本次输入的明文新密码（绝不回填占位符；pagehide/退出立即清零） */
  readonly password: string
  readonly hasPassword: boolean
  readonly enabled: boolean
}

export interface ImageStorageDraft {
  readonly mode: ImageStorageMode
  readonly enabled: boolean
  readonly defaultNodeId: string
  readonly publicBaseUrl: string
  readonly localRetentionInput: string
  readonly webdavRetentionInput: string
  readonly thumbnailRetentionInput: string
  readonly webdavAutoCleanup: boolean
  readonly nodes: readonly ImageStorageNodeDraft[]
}

export function createDraftFromSnapshot(
  snapshot: ImageStorageSettingsSnapshot,
): ImageStorageDraft {
  return {
    mode: snapshot.mode,
    enabled: snapshot.mode !== 'local',
    defaultNodeId: snapshot.defaultNodeId,
    publicBaseUrl: snapshot.publicBaseUrl,
    localRetentionInput: String(snapshot.localRetentionDays),
    webdavRetentionInput: String(snapshot.webdavRetentionDays),
    thumbnailRetentionInput: String(snapshot.thumbnailRetentionDays),
    webdavAutoCleanup: snapshot.webdavAutoCleanup,
    nodes: snapshot.nodes.map((n) => ({
      id: n.id,
      name: n.name,
      url: n.url,
      rootPath: n.rootPath || DEFAULT_WEBDAV_ROOT_PATH,
      username: n.username,
      password: '',
      hasPassword: n.hasPassword,
      enabled: n.enabled,
    })),
  }
}

export function clearDraftPasswords(
  draft: ImageStorageDraft,
): ImageStorageDraft {
  let changed = false
  const nextNodes = draft.nodes.map((node) => {
    if (!node.password) return node
    changed = true
    return { ...node, password: '' }
  })
  return changed ? { ...draft, nodes: nextNodes } : draft
}

export function parseNonNegRetentionInput(
  raw: string,
  label: string,
): { valid: true; value: number } | { valid: false; error: string } {
  const trimmed = raw.trim()
  if (!trimmed || !/^\d+$/.test(trimmed)) {
    return {
      valid: false,
      error: `${label}必须为大于等于 0 的整数（0 表示永久保留）。`,
    }
  }
  const num = Number(trimmed)
  if (!Number.isSafeInteger(num) || num < 0) {
    return {
      valid: false,
      error: `${label}必须为大于等于 0 的安全整数。`,
    }
  }
  return { valid: true, value: num }
}

function areNodeDraftAndBaselineEqual(
  draft: ImageStorageNodeDraft,
  base: ImageStorageWebdavNodeConfig,
): boolean {
  return (
    draft.id === base.id &&
    draft.name.trim() === base.name.trim() &&
    normalizeWebdavNodeUrl(draft.url) === normalizeWebdavNodeUrl(base.url) &&
    normalizeWebdavRootPath(draft.rootPath) ===
      normalizeWebdavRootPath(base.rootPath) &&
    draft.username.trim() === base.username.trim() &&
    draft.enabled === base.enabled &&
    isBlankOrSentinelPassword(draft.password)
  )
}

export function countImageStorageDraftChanges(
  draft: ImageStorageDraft,
  baseline: ImageStorageSettingsSnapshot,
): number {
  let count = 0
  if (draft.mode !== baseline.mode) count += 1
  if (draft.defaultNodeId.trim() !== baseline.defaultNodeId.trim()) count += 1
  if (
    draft.publicBaseUrl.trim().replace(/\/+$/, '') !==
    baseline.publicBaseUrl.trim().replace(/\/+$/, '')
  ) {
    count += 1
  }
  if (draft.localRetentionInput.trim() !== String(baseline.localRetentionDays)) {
    count += 1
  }
  if (
    draft.webdavRetentionInput.trim() !== String(baseline.webdavRetentionDays)
  ) {
    count += 1
  }
  if (
    draft.thumbnailRetentionInput.trim() !==
    String(baseline.thumbnailRetentionDays)
  ) {
    count += 1
  }
  if (draft.webdavAutoCleanup !== baseline.webdavAutoCleanup) count += 1

  const baseById = new Map<string, ImageStorageWebdavNodeConfig>()
  for (const b of baseline.nodes) {
    baseById.set(b.id, b)
  }
  const seenDraftIds = new Set<string>()
  for (const d of draft.nodes) {
    seenDraftIds.add(d.id)
    const base = baseById.get(d.id)
    if (!base || !areNodeDraftAndBaselineEqual(d, base)) {
      count += 1
    }
  }
  for (const b of baseline.nodes) {
    if (!seenDraftIds.has(b.id)) {
      count += 1
    }
  }
  return count
}

/**
 * 检查某个已保存节点是否发生了跨源 URL 变更且未输入明文新密码。
 */
export function nodeRequiresCrossOriginPassword(
  node: Pick<ImageStorageNodeDraft, 'id' | 'url' | 'password' | 'hasPassword'>,
  savedBaselineNode: ImageStorageWebdavNodeConfig | undefined,
): boolean {
  if (!savedBaselineNode || !savedBaselineNode.hasPassword) return false
  if (!isBlankOrSentinelPassword(node.password)) return false
  const savedOrigin = extractHttpUrlOrigin(savedBaselineNode.url)
  const currentOrigin = extractHttpUrlOrigin(node.url)
  if (!savedOrigin || !currentOrigin) return false
  return savedOrigin !== currentOrigin
}

export interface StorageDraftValidationResult {
  readonly valid: boolean
  readonly errors: readonly string[]
  readonly publicBaseUrlError: string
  readonly localRetentionError: string
  readonly webdavRetentionError: string
  readonly thumbnailRetentionError: string
  readonly defaultNodeWarning: string
  readonly crossOriginPasswordNodeIds: ReadonlySet<string>
}

export function validateImageStorageDraft(
  draft: ImageStorageDraft,
  baseline: ImageStorageSettingsSnapshot,
): StorageDraftValidationResult {
  const errors: string[] = []
  const baselineById = new Map<string, ImageStorageWebdavNodeConfig>()
  for (const node of baseline.nodes) {
    baselineById.set(node.id, node)
  }

  const publicBaseUrlError = validatePublicBaseUrl(draft.publicBaseUrl)
  if (publicBaseUrlError) errors.push(publicBaseUrlError)

  const localRes = parseNonNegRetentionInput(
    draft.localRetentionInput,
    '本地原图保留天数',
  )
  const localRetentionError = localRes.valid ? '' : localRes.error
  if (localRetentionError) errors.push(localRetentionError)

  const webdavRes = parseNonNegRetentionInput(
    draft.webdavRetentionInput,
    'WebDAV 远端原图保留天数',
  )
  const webdavRetentionError = webdavRes.valid ? '' : webdavRes.error
  if (webdavRetentionError) errors.push(webdavRetentionError)

  const thumbRes = parseNonNegRetentionInput(
    draft.thumbnailRetentionInput,
    '缩略图缓存保留天数',
  )
  const thumbnailRetentionError = thumbRes.valid ? '' : thumbRes.error
  if (thumbnailRetentionError) errors.push(thumbnailRetentionError)

  const crossOriginPasswordNodeIds = new Set<string>()
  const seenIds = new Set<string>()
  for (const node of draft.nodes) {
    const idErr = validateWebdavNodeId(node.id)
    if (idErr) errors.push(idErr)
    const lowerId = node.id.trim().toLowerCase()
    if (seenIds.has(lowerId)) {
      errors.push(`节点 ID「${node.id}」重复`)
    }
    seenIds.add(lowerId)

    const urlErr = validateWebdavNodeUrl(node.url)
    if (urlErr) errors.push(`节点「${node.name || node.id}」：${urlErr}`)
    const rootErr = validateWebdavRootPath(node.rootPath)
    if (rootErr) errors.push(`节点「${node.name || node.id}」：${rootErr}`)

    const saved = baselineById.get(node.id)
    if (nodeRequiresCrossOriginPassword(node, saved)) {
      crossOriginPasswordNodeIds.add(node.id)
      errors.push(
        `节点「${node.name || node.id}」跨源变更 WebDAV 地址后必须输入明文新密码（禁止借用已保存凭据）。`,
      )
    }
  }

  let defaultNodeWarning = ''
  if (draft.mode !== 'local') {
    const targetId = draft.defaultNodeId.trim()
    const targetNode = draft.nodes.find((n) => n.id === targetId)
    const modeLabel =
      draft.mode === 'both' ? '双存储（both）' : 'WebDAV 主存储（webdav）'
    if (!targetNode || !targetNode.enabled || !targetNode.url.trim()) {
      defaultNodeWarning = `当前处于 ${modeLabel} 模式，必须指定一个已启用的默认 WebDAV 写入节点（不会静默回退至仅本地）。`
      errors.push(defaultNodeWarning)
    } else if (
      !targetNode.hasPassword &&
      isBlankOrSentinelPassword(targetNode.password)
    ) {
      defaultNodeWarning = `默认写入节点「${targetNode.name || targetNode.id}」尚未配置 WebDAV 密码，请先编辑填写密码。`
      errors.push(defaultNodeWarning)
    }
  }

  return {
    valid: errors.length === 0,
    errors,
    publicBaseUrlError,
    localRetentionError,
    webdavRetentionError,
    thumbnailRetentionError,
    defaultNodeWarning,
    crossOriginPasswordNodeIds,
  }
}

export function buildImageStorageUpdateInput(
  draft: ImageStorageDraft,
  expectedGeneration: number,
  idempotencyKey: string,
): ImageStorageSettingsUpdateInput {
  const localDays = Number(draft.localRetentionInput.trim())
  const webdavDays = Number(draft.webdavRetentionInput.trim())
  const thumbDays = Number(draft.thumbnailRetentionInput.trim())
  return {
    mode: draft.mode,
    enabled: draft.mode !== 'local',
    defaultNodeId: draft.defaultNodeId.trim(),
    publicBaseUrl: draft.publicBaseUrl.trim().replace(/\/+$/, ''),
    localRetentionDays: Math.max(0, Math.trunc(localDays)),
    webdavRetentionDays: Math.max(0, Math.trunc(webdavDays)),
    thumbnailRetentionDays: Math.max(0, Math.trunc(thumbDays)),
    webdavAutoCleanup: draft.webdavAutoCleanup,
    nodes: draft.nodes.map((node) => ({
      id: node.id.trim(),
      name: node.name.trim() || node.id.trim(),
      url: normalizeWebdavNodeUrl(node.url),
      rootPath: normalizeWebdavRootPath(node.rootPath),
      username: node.username.trim(),
      ...(!isBlankOrSentinelPassword(node.password)
        ? { password: node.password.trim() }
        : {}),
      enabled: node.enabled,
    })),
    expectedGeneration,
    idempotencyKey,
  }
}

export function generateStableWebdavNodeId(
  existingNodes: readonly Pick<ImageStorageNodeDraft, 'id'>[],
): string {
  const used = new Set(existingNodes.map((n) => n.id.toLowerCase()))
  for (let i = 1; i <= 999; i += 1) {
    const candidate = `webdav-${i}`
    if (!used.has(candidate)) return candidate
  }
  return `webdav-${Date.now().toString(36)}`
}

export function createStorageIdempotencyKey(prefix: string): string {
  if (
    typeof crypto !== 'undefined' &&
    typeof crypto.randomUUID === 'function'
  ) {
    return `${prefix}_${crypto.randomUUID()}`
  }
  return `${prefix}_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 10)}`
}

export function formatBackendTypeLabel(raw: string): string {
  const lower = raw.trim().toLowerCase()
  if (lower === 'sqlite' || lower === 'sqlite3') return 'SQLite'
  if (lower === 'mysql') return 'MySQL'
  if (lower === 'postgres' || lower === 'postgresql' || lower === 'pg') {
    return 'PostgreSQL'
  }
  if (lower === 'json' || lower === 'file') return 'JSON 文件'
  return raw.trim() || '未知后端'
}

export function formatStorageModeLabel(mode: ImageStorageMode): string {
  if (mode === 'both') return '本地 + WebDAV 双存储'
  if (mode === 'webdav') return '仅 WebDAV 主存储'
  return '仅本地存储'
}

export function formatRetentionDaysLabel(days: number): string {
  if (!Number.isFinite(days) || days <= 0) return '永久保留（0 天）'
  return `${Math.trunc(days)} 天`
}

export function formatSyncJobStatusLabel(
  status: MediaSyncJobStatus | string,
): string {
  switch (status.trim().toLowerCase()) {
    case 'pending':
      return '等待同步'
    case 'running':
      return '执行中'
    case 'cleanup_staging':
      return '暂存清理'
    case 'succeeded':
      return '已成功'
    case 'failed':
      return '失败'
    case 'paused_node_disabled':
      return '节点已停用暂停'
    default:
      return status || '未知'
  }
}

export function syncJobStatusBadgeVariant(
  status: MediaSyncJobStatus | string,
): NonNullable<BadgeProps['variant']> {
  switch (status.trim().toLowerCase()) {
    case 'succeeded':
      return 'normal'
    case 'running':
    case 'cleanup_staging':
      return 'info'
    case 'pending':
      return 'neutral'
    case 'paused_node_disabled':
      return 'limited'
    case 'failed':
      return 'abnormal'
    default:
      return 'disabled'
  }
}

export function formatSyncSourceKindLabel(sourceKind: string): string {
  const lower = sourceKind.trim().toLowerCase()
  if (lower === 'staging') return '暂存补传'
  if (lower === 'local') return '双存储本地'
  return sourceKind || '—'
}

export function formatNullableCount(val: number | null | undefined): string {
  if (val === null || val === undefined || !Number.isFinite(val)) {
    return '未执行'
  }
  return String(Math.trunc(val))
}

export type StorageErrorKind =
  | 'node_in_use'
  | 'generation_conflict'
  | 'idempotency_conflict'
  | 'node_reference_check_failed'
  | 'maintenance'
  | 'outcome_unknown'
  | 'validation'
  | 'generic'

export interface ClassifiedStorageError {
  readonly kind: StorageErrorKind
  readonly code: string | null
  readonly message: string
  readonly outcomeUnknown: boolean
  readonly conflictGeneration: number | null
}

export function classifyStorageError(
  err: unknown,
  fallbackMessage: string,
): ClassifiedStorageError {
  if (err instanceof ConsoleServiceError) {
    const code = err.code ?? null
    const safeMsg = sanitizeSyncError(err.message) || fallbackMessage
    if (err.outcomeUnknown) {
      return {
        kind: 'outcome_unknown',
        code,
        message: safeMsg,
        outcomeUnknown: true,
        conflictGeneration: err.conflictGeneration ?? null,
      }
    }
    if (code === 'node_in_use') {
      return {
        kind: 'node_in_use',
        code,
        message: safeMsg,
        outcomeUnknown: false,
        conflictGeneration: null,
      }
    }
    if (code === 'generation_conflict') {
      return {
        kind: 'generation_conflict',
        code,
        message: safeMsg,
        outcomeUnknown: false,
        conflictGeneration: err.conflictGeneration ?? null,
      }
    }
    if (code === 'idempotency_conflict') {
      return {
        kind: 'idempotency_conflict',
        code,
        message: safeMsg,
        outcomeUnknown: false,
        conflictGeneration: null,
      }
    }
    if (code === 'node_reference_check_failed') {
      return {
        kind: 'node_reference_check_failed',
        code,
        message: safeMsg,
        outcomeUnknown: false,
        conflictGeneration: null,
      }
    }
    if (err.kind === 'maintenance' || code === 'maintenance_mode') {
      return {
        kind: 'maintenance',
        code,
        message: safeMsg,
        outcomeUnknown: false,
        conflictGeneration: null,
      }
    }
    if (err.kind === 'validation') {
      return {
        kind: 'validation',
        code,
        message: safeMsg,
        outcomeUnknown: false,
        conflictGeneration: null,
      }
    }
    return {
      kind: 'generic',
      code,
      message: safeMsg,
      outcomeUnknown: false,
      conflictGeneration: err.conflictGeneration ?? null,
    }
  }
  const raw = err instanceof Error ? err.message : ''
  return {
    kind: 'generic',
    code: null,
    message: sanitizeSyncError(raw) || fallbackMessage,
    outcomeUnknown: false,
    conflictGeneration: null,
  }
}

/**
 * 同步清空页面上所有密码输入框的 DOM `.value`（配合 `pagehide` 与强制旁路，防止 BFCache / 自动填充残留）。
 */
export function clearAllPasswordInputsInDom(): void {
  if (typeof document === 'undefined') return
  const inputs = document.querySelectorAll<HTMLInputElement>(
    'input[type="password"][data-storage-secret="true"]',
  )
  inputs.forEach((el) => {
    el.value = ''
  })
}

export { isSameHttpOrigin }

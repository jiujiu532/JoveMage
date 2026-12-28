import type { GalleryFile } from '@/api/gallery'

export type ReplicaBadgeTone = 'default' | 'success' | 'info' | 'warning' | 'danger' | 'muted'

export type ReplicaResolvedState =
  | 'sync_failed'
  | 'pending_sync'
  | 'synced'
  | 'remote_only'
  | 'local_only'
  | 'node_disabled'
  | 'unavailable'

export interface ReplicaDisplayState {
  state: ReplicaResolvedState
  label: string
  tone: ReplicaBadgeTone
  tooltip: string
  isUnavailable: boolean
  isNodeDisabled: boolean
  canRetry: boolean
  hasReadableLocal: boolean
  hasReadableRemote: boolean
  hasReadableStaging: boolean
  sanitizedError: string
}

/**
 * 前端防御性脱敏：后端已负责脱敏，前端再次拦截任何可能夹带的远端直链、凭据或 Basic Auth 片段，
 * 确保绝不在图库或同步错误面板中渲染远端直链或密码。
 */
export function sanitizeSyncError(raw?: string | null): string {
  const text = String(raw || '').trim()
  if (!text) return ''
  return text
    .replace(/([a-z][a-z0-9+.-]*:\/\/)[^@\s/]+@/gi, '$1[已脱敏]@')
    .replace(/https?:\/\/[^\s"'<>]+/gi, '[已脱敏远端地址]')
    .replace(/(password|passwd|secret|token|authorization)\s*[:=]\s*\S+/gi, '$1=[已脱敏]')
}

export function formatReplicaDuration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return '已过期'
  const d = Math.floor(seconds / 86400)
  const h = Math.floor((seconds % 86400) / 3600)
  const m = Math.floor((seconds % 3600) / 60)
  if (d > 0) return `${d}天 ${h}小时`
  return h > 0 ? `${h}h ${m}m` : `${m}m`
}

export function formatReplicaDateTime(value?: string | number | null): string {
  if (value === undefined || value === null || value === '') return '-'
  let date: Date
  if (typeof value === 'number') {
    const ms = value > 10_000_000_000 ? value : value * 1000
    date = new Date(ms)
  } else {
    date = new Date(String(value).trim())
  }
  if (Number.isNaN(date.getTime())) return String(value)
  return new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  }).format(date)
}

/**
 * 统一解析图库图片的副本与同步状态。
 *
 * 关键不变量：
 * 1. 绝不把「本地已过期但 WebDAV 远端仍可读」误判为整图过期不可访问。
 * 2. 兼容老版本或精简响应（缺省 P4 扩展字段时优雅回落到 local / webdav / storage / expired）。
 */
export function resolveReplicaState(file: GalleryFile): ReplicaDisplayState {
  const status = String(file.replica_status || '').trim().toLowerCase()
  const hasReadableLocal = Boolean(file.local) && file.local_expired !== true
  const hasReadableStaging = Boolean(file.staging_available)
  const nodeDisabled = Boolean(file.webdav_node_disabled)
  const remoteExpiredByServer = Boolean(file.expired && file.remote_expires_in_seconds === 0)
  const isNodeDisabledRemoteOnly = nodeDisabled
    && !hasReadableLocal
    && !hasReadableStaging
    && Boolean(file.webdav)
    && file.remote_expired !== true
  const hasReadableRemote = Boolean(file.webdav)
    && file.remote_expired !== true
    && !nodeDisabled
    && !remoteExpiredByServer
  const hasAnyReadableReplica = hasReadableLocal || hasReadableStaging || hasReadableRemote
  const sanitizedError = sanitizeSyncError(file.last_sync_error)
  const nodeSuffix = file.webdav_node_id ? `（节点 ${file.webdav_node_id}）` : ''

  // 仅远端副本且绑定节点已停用：独立归类为 node_disabled，前端直接展示占位态且避免必 503 请求
  if (isNodeDisabledRemoteOnly) {
    return {
      state: 'node_disabled',
      label: '节点已停用',
      tone: 'warning',
      tooltip: `绑定的 WebDAV 节点${nodeSuffix}已停用，当前无本地可读副本；请在「系统设置 → 图片存储」重新启用该节点后恢复读取`,
      isUnavailable: true,
      isNodeDisabled: true,
      canRetry: false,
      hasReadableLocal: false,
      hasReadableRemote: false,
      hasReadableStaging: false,
      sanitizedError,
    }
  }

  if (status === 'sync_failed') {
    const readableHint = hasReadableLocal
      ? '本地正式原图仍可读'
      : hasReadableStaging
        ? '本地私有暂存仍可读'
        : hasReadableRemote
          ? '远端副本仍可读'
          : '当前无可读副本'
    const disabledHint = nodeDisabled ? '；对应节点已停用，请先前往存储设置启用后再重试' : '，可点击重试补传'
    return {
      state: 'sync_failed',
      label: '补传失败',
      tone: 'danger',
      tooltip: sanitizedError
        ? `远端补传失败${nodeSuffix}：${sanitizedError}（${readableHint}）${nodeDisabled ? '；对应节点已停用，请先启用后再重试' : ''}`
        : `远端补传失败${nodeSuffix}（${readableHint}）${disabledHint}`,
      isUnavailable: !hasAnyReadableReplica,
      isNodeDisabled: false,
      canRetry: !nodeDisabled,
      hasReadableLocal,
      hasReadableRemote,
      hasReadableStaging,
      sanitizedError,
    }
  }

  if (status === 'pending_sync') {
    return {
      state: 'pending_sync',
      label: '待补传',
      tone: 'warning',
      tooltip: hasReadableLocal
        ? `本地正式原图可读，等待后台同步至 WebDAV${nodeSuffix}`
        : hasReadableStaging
          ? `本地私有暂存可读，等待后台补传至 WebDAV${nodeSuffix}`
          : `正在等待同步至 WebDAV${nodeSuffix}`,
      isUnavailable: !hasAnyReadableReplica,
      isNodeDisabled: false,
      canRetry: false,
      hasReadableLocal,
      hasReadableRemote,
      hasReadableStaging,
      sanitizedError,
    }
  }

  // 远端可读时优先区分「本地+远端已同步」与「仅远端」，绝不因本地过期而判为不可访问
  if (hasReadableRemote && hasReadableLocal) {
    return {
      state: 'synced',
      label: '本地+远端已同步',
      tone: 'success',
      tooltip: `本地原图与 WebDAV 远端副本${nodeSuffix}均已核验可读`,
      isUnavailable: false,
      isNodeDisabled: false,
      canRetry: false,
      hasReadableLocal,
      hasReadableRemote,
      hasReadableStaging,
      sanitizedError,
    }
  }

  if (hasReadableRemote && !hasReadableLocal) {
    const detail = file.local_expired
      ? `本地副本已过期，当前可从 WebDAV 远端${nodeSuffix}按需授权回读`
      : `当前由 WebDAV 远端${nodeSuffix}提供按需授权读取`
    return {
      state: 'remote_only',
      label: '仅远端',
      tone: 'info',
      tooltip: detail,
      isUnavailable: false,
      isNodeDisabled: false,
      canRetry: false,
      hasReadableLocal,
      hasReadableRemote,
      hasReadableStaging,
      sanitizedError,
    }
  }

  if (hasReadableLocal) {
    // 兼容旧版未带 local_expired 但带 expired 的本地图
    if (file.local_expired === undefined && file.expired && !file.webdav && !hasReadableStaging) {
      return {
        state: 'unavailable',
        label: '副本不可用',
        tone: 'danger',
        tooltip: '本地图片已过期且无可用远端副本',
        isUnavailable: true,
        isNodeDisabled: false,
        canRetry: false,
        hasReadableLocal: false,
        hasReadableRemote: false,
        hasReadableStaging: false,
        sanitizedError,
      }
    }
    const detail = file.webdav && nodeDisabled
      ? `绑定的 WebDAV 节点${nodeSuffix}已停用，当前优先读取本地正式原图`
      : file.remote_expired
        ? 'WebDAV 远端副本已过期，当前本地原图仍可读'
        : '仅保存在本地数据目录（data/images）'
    return {
      state: 'local_only',
      label: '仅本地',
      tone: 'default',
      tooltip: detail,
      isUnavailable: false,
      isNodeDisabled: false,
      canRetry: false,
      hasReadableLocal,
      hasReadableRemote,
      hasReadableStaging,
      sanitizedError,
    }
  }

  if (hasReadableStaging) {
    return {
      state: 'pending_sync',
      label: '待补传',
      tone: 'warning',
      tooltip: `当前仅本地私有暂存可读，等待补传至 WebDAV${nodeSuffix}`,
      isUnavailable: false,
      isNodeDisabled: false,
      canRetry: false,
      hasReadableLocal,
      hasReadableRemote,
      hasReadableStaging,
      sanitizedError,
    }
  }

  // 所有副本均不可读
  const unavailableReason = status === 'expired' || file.expired || file.local_expired || file.remote_expired
    ? '本地与远端副本均已过期或缺失，保留图库索引与归属记录'
    : status === 'missing_local'
      ? '本地原图缺失且无可用远端副本；如已恢复文件可点击「存储管理 → 核验副本」'
      : '当前无可用本地或远端副本（返回 503 不可用，不自动重新生成）'

  return {
    state: 'unavailable',
    label: '副本不可用',
    tone: 'danger',
    tooltip: unavailableReason,
    isUnavailable: true,
    isNodeDisabled: false,
    canRetry: false,
    hasReadableLocal: false,
    hasReadableRemote: false,
    hasReadableStaging: false,
    sanitizedError,
  }
}

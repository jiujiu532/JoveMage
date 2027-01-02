/**
 * 逐图多副本状态语义解析与防御性错误脱敏纯函数模块（F4 `design.md §3 / §4`）。
 *
 * 关键不变量：
 * 1. 绝不把「本地已过期但远端仍可读」误判为 `unavailable`，仍准确归类为 `remote_only`；
 * 2. 绑定 WebDAV 节点停用且无本地/暂存可读副本时，归类为独立 `node_disabled`（`canRetry: false`）；
 * 3. `sync_failed` 区分本地正式原图/私有暂存/远端仍可读状态，且仅在节点未停用时 `canRetry: true`；
 * 4. `sanitizeSyncError` 前端防御性二次脱敏，清除 `scheme://user:pass@`、裸 `http(s)://...` URL
 *    及 `password/secret/token/authorization` 片段。
 */

export type ReplicaBadgeTone =
  | 'default'
  | 'success'
  | 'info'
  | 'warning'
  | 'danger'
  | 'muted'

export type ReplicaResolvedState =
  | 'sync_failed'
  | 'pending_sync'
  | 'synced'
  | 'remote_only'
  | 'local_only'
  | 'node_disabled'
  | 'unavailable'

/**
 * 通用逐图副本输入结构（兼容图库条目与图片任务产物，支持 camelCase 及可选 snake_case 别名）。
 */
export interface MediaReplicaInput {
  readonly local?: boolean | null
  readonly webdav?: boolean | null
  readonly stagingAvailable?: boolean | null
  readonly staging_available?: boolean | null
  readonly expired?: boolean | null
  readonly localExpired?: boolean | null
  readonly local_expired?: boolean | null
  readonly remoteExpired?: boolean | null
  readonly remote_expired?: boolean | null
  readonly remoteExpiresInSeconds?: number | null
  readonly remote_expires_in_seconds?: number | null
  readonly webdavNodeId?: string | null
  readonly webdav_node_id?: string | null
  readonly webdavNodeDisabled?: boolean | null
  readonly webdav_node_disabled?: boolean | null
  readonly replicaStatus?: string | null
  readonly replica_status?: string | null
  readonly lastSyncError?: string | null
  readonly last_sync_error?: string | null
}

export interface ReplicaDisplayState {
  readonly state: ReplicaResolvedState
  readonly label: string
  readonly tone: ReplicaBadgeTone
  readonly tooltip: string
  readonly isUnavailable: boolean
  readonly isNodeDisabled: boolean
  readonly canRetry: boolean
  readonly hasReadableLocal: boolean
  readonly hasReadableRemote: boolean
  readonly hasReadableStaging: boolean
  readonly sanitizedError: string
}

/**
 * 前端防御性脱敏：后端已脱敏，前端再次拦截可能夹带的远端直链、URL userinfo 或认证凭据片段。
 */
export function sanitizeSyncError(raw?: string | null): string {
  const text = String(raw ?? '').trim()
  if (!text) return ''
  return text
    .replace(/([a-z][a-z0-9+.-]*:\/\/)[^@\s/]+@/gi, '$1[已脱敏]@')
    .replace(/https?:\/\/[^\s"'<>]+/gi, '[已脱敏远端地址]')
    .replace(
      /\b([a-z_]*(?:password|passwd|secret|token|authorization))\s*[:=]\s*(?:(?:Bearer|Basic)\s+)?[^\s,;'"<>]+/gi,
      '$1=[已脱敏]',
    )
}

/**
 * 格式化副本剩余保留时长（秒）。
 */
export function formatReplicaDuration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return '已过期'
  const d = Math.floor(seconds / 86400)
  const h = Math.floor((seconds % 86400) / 3600)
  const m = Math.floor((seconds % 3600) / 60)
  if (d > 0) return `${d}天 ${h}小时`
  return h > 0 ? `${h}h ${m}m` : `${m}m`
}

/**
 * 格式化副本时间点（支持 ISO 字符串、Unix 秒或毫秒时间戳）。
 */
export function formatReplicaDateTime(value?: string | number | null): string {
  if (value === undefined || value === null || value === '') return '-'
  let date: Date
  if (typeof value === 'number') {
    if (!Number.isFinite(value)) return '-'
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
 * 统一解析逐图本地/暂存/远端副本与同步展示语义。
 */
export function resolveReplicaState(
  input: MediaReplicaInput,
): ReplicaDisplayState {
  const local = Boolean(input.local)
  const webdav = Boolean(input.webdav)
  const stagingAvailable = Boolean(
    input.stagingAvailable ?? input.staging_available,
  )
  const expired = Boolean(input.expired)
  const localExpiredRaw =
    input.localExpired !== undefined
      ? input.localExpired
      : input.local_expired
  const remoteExpiredRaw =
    input.remoteExpired !== undefined
      ? input.remoteExpired
      : input.remote_expired
  const remoteExpiresInSeconds =
    input.remoteExpiresInSeconds !== undefined
      ? input.remoteExpiresInSeconds
      : input.remote_expires_in_seconds
  const webdavNodeId = String(
    input.webdavNodeId ?? input.webdav_node_id ?? '',
  ).trim()
  const nodeDisabled = Boolean(
    input.webdavNodeDisabled ?? input.webdav_node_disabled,
  )
  const status = String(input.replicaStatus ?? input.replica_status ?? '')
    .trim()
    .toLowerCase()
  const sanitizedError = sanitizeSyncError(
    input.lastSyncError ?? input.last_sync_error,
  )

  const hasReadableLocal = local && localExpiredRaw !== true
  const hasReadableStaging = stagingAvailable
  const remoteExpiredByServer = Boolean(expired && remoteExpiresInSeconds === 0)
  const isNodeDisabledRemoteOnly =
    nodeDisabled &&
    !hasReadableLocal &&
    !hasReadableStaging &&
    webdav &&
    remoteExpiredRaw !== true
  const hasReadableRemote =
    webdav &&
    remoteExpiredRaw !== true &&
    !nodeDisabled &&
    !remoteExpiredByServer
  const hasAnyReadableReplica =
    hasReadableLocal || hasReadableStaging || hasReadableRemote
  const nodeSuffix = webdavNodeId ? `（节点 ${webdavNodeId}）` : ''

  // 仅远端副本且绑定节点已停用：独立归类为 node_disabled，禁止重试且避免明知必 503 的预览请求
  if (isNodeDisabledRemoteOnly) {
    return {
      state: 'node_disabled',
      label: '节点已停用',
      tone: 'warning',
      tooltip: `绑定的 WebDAV 节点${nodeSuffix}已停用，当前无本地可读副本；请在「存储管理 → 节点配置」重新启用该节点后恢复读取`,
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
    const disabledHint = nodeDisabled
      ? '；对应节点已停用，请先前往存储设置启用后再重试'
      : '，可点击重试补传'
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

  // 远端可读时优先区分「本地+远端已同步」与「仅远端」，绝不因本地过期判为不可访问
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
    const detail = localExpiredRaw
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
    // 兼容精简响应：未显式给出 localExpired 但整图标记 expired 且无远端/暂存副本
    if (
      (localExpiredRaw === undefined || localExpiredRaw === null) &&
      expired &&
      !webdav &&
      !hasReadableStaging
    ) {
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
    const detail =
      webdav && nodeDisabled
        ? `绑定的 WebDAV 节点${nodeSuffix}已停用，当前优先读取本地正式原图`
        : remoteExpiredRaw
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

  const unavailableReason =
    status === 'expired' || expired || localExpiredRaw || remoteExpiredRaw
      ? '本地与远端副本均已过期或缺失，保留图库索引与归属记录'
      : status === 'missing_local'
        ? '本地原图缺失且无可用远端副本；如已恢复文件可点击「存储管理 → 清理与核验」'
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

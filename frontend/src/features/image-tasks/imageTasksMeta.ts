import type {
  ImageTaskArtifactItem,
  ImageTaskStorageSummary,
} from '@/contracts/console'
import { formatChannelLabel, formatUtc8DateTime } from '@/lib/formatters'
import {
  buildPrivateMediaLogicalPathFromRel,
  composePrivateMediaUrl,
} from '@/lib/mediaPaths'
import {
  resolveReplicaState,
  type ReplicaBadgeTone,
  type ReplicaDisplayState,
} from '@/lib/mediaReplica'
import type { AccountChannel } from '@/lib/routes'

export type TaskBadgeVariant =
  | 'normal'
  | 'limited'
  | 'abnormal'
  | 'info'
  | 'neutral'
  | 'primary'
  | 'disabled'

export interface TaskStateMeta {
  readonly label: string
  readonly variant: TaskBadgeVariant
}

export interface SettlementStateMeta extends TaskStateMeta {
  readonly description: string
}

export interface ArtifactDisplayMeta {
  readonly label: string
  readonly variant: TaskBadgeVariant
  readonly hint: string
  readonly replica: ReplicaDisplayState
  readonly safeOriginalUrl: string
  readonly safeThumbnailUrl: string
  readonly fallbackOriginalLogicalPath: string
  readonly canPreviewOrDownload: boolean
}

const CANONICAL_CHANNEL_SET: ReadonlySet<string> = new Set([
  'chatgpt',
  'vivify',
  'igly',
])

export function formatTaskChannelLabel(channelId: string | undefined): string {
  const normalized = String(channelId ?? '')
    .trim()
    .toLowerCase()
  if (!normalized) return '—'
  if (CANONICAL_CHANNEL_SET.has(normalized)) {
    return formatChannelLabel(normalized as AccountChannel)
  }
  return channelId?.trim() || '—'
}

export function formatTaskTimestampUtc8(
  value: number | string | null | undefined,
  options?: { includeSeconds?: boolean },
): string {
  if (value === undefined || value === null || value === '' || value === 0) {
    return '—'
  }
  const includeSeconds = options?.includeSeconds ?? true
  if (typeof value === 'number') {
    if (!Number.isFinite(value) || value <= 0) return '—'
    const ms = value < 1e12 ? value * 1000 : value
    const iso = new Date(ms).toISOString()
    return formatUtc8DateTime(iso, { includeSeconds })
  }
  const trimmed = String(value).trim()
  if (!trimmed) return '—'
  if (/^\d+$/.test(trimmed)) {
    const num = Number(trimmed)
    if (Number.isFinite(num) && num > 0) {
      const ms = num < 1e12 ? num * 1000 : num
      return formatUtc8DateTime(new Date(ms).toISOString(), { includeSeconds })
    }
  }
  return formatUtc8DateTime(trimmed, { includeSeconds })
}

export function formatTaskElapsed(ms: number | null | undefined): string {
  if (ms === undefined || ms === null) return '—'
  const value = Number(ms)
  if (!Number.isFinite(value) || value < 0) return '—'
  if (value === 0) return '0 ms'
  if (value < 1000) return `${Math.round(value)} ms`
  if (value < 10_000) return `${(value / 1000).toFixed(2)} s`
  return `${(value / 1000).toFixed(1)} s`
}

export function formatFileSize(bytes: number | null | undefined): string {
  if (bytes === undefined || bytes === null) return ''
  const value = Number(bytes)
  if (!Number.isFinite(value) || value <= 0) return ''
  if (value < 1024) return `${Math.trunc(value)} B`
  if (value < 1024 * 1024) return `${(value / 1024).toFixed(1)} KB`
  return `${(value / (1024 * 1024)).toFixed(2)} MB`
}

export function formatTaskOperationLabel(operation: string | undefined): string {
  const normalized = String(operation ?? '')
    .trim()
    .toLowerCase()
  if (normalized === 'edit') return '参考图编辑'
  if (normalized === 'generate') return '文生图'
  return normalized || '—'
}

export function formatTaskCallerKindLabel(
  callerKind: string | undefined,
): string {
  const normalized = String(callerKind ?? '')
    .trim()
    .toLowerCase()
  if (normalized === 'api_key') return '应用密钥'
  if (normalized === 'admin_diagnostic') return '管理员诊断'
  return normalized || '—'
}

export function mapReplicaToneToBadgeVariant(
  tone: ReplicaBadgeTone,
): TaskBadgeVariant {
  switch (tone) {
    case 'success':
      return 'normal'
    case 'info':
      return 'info'
    case 'warning':
      return 'limited'
    case 'danger':
      return 'abnormal'
    case 'default':
      return 'primary'
    case 'muted':
    default:
      return 'neutral'
  }
}

export function generationStateMeta(status: string | undefined): TaskStateMeta {
  switch (
    String(status ?? '')
      .trim()
      .toLowerCase()
  ) {
    case 'succeeded':
      return { label: '生成成功', variant: 'normal' }
    case 'result_saved':
      return { label: '已保存待结算', variant: 'info' }
    case 'pending_verification':
      return { label: '结果待核验', variant: 'limited' }
    case 'submitting':
      return { label: '提交中', variant: 'info' }
    case 'failed':
      return { label: '明确失败', variant: 'abnormal' }
    default:
      return { label: String(status ?? '').trim() || '未知', variant: 'neutral' }
  }
}

export function settlementStateMeta(
  state: string | undefined,
): SettlementStateMeta {
  switch (
    String(state ?? '')
      .trim()
      .toLowerCase()
  ) {
    case 'settled':
      return {
        label: '已结算',
        variant: 'normal',
        description: '该任务已完成唯一用量结算。',
      }
    case 'pending_settlement':
      return {
        label: '待结算',
        variant: 'limited',
        description: '结果图片已保存，等待后台补齐唯一用量结算。',
      }
    case 'not_succeeded':
      return {
        label: '未记成功',
        variant: 'neutral',
        description: '任务未进入成功终态，未计入成功用量。',
      }
    case 'conflict':
      return {
        label: '依据冲突',
        variant: 'abnormal',
        description: '任务计量标记、防重事实与明细依据存在冲突，请核查。',
      }
    default:
      return {
        label: '计量未知',
        variant: 'neutral',
        description: '当前无法确认该任务的完整计量依据。',
      }
  }
}

export function recoveryStateMeta(state: string | undefined): TaskStateMeta {
  switch (
    String(state ?? '')
      .trim()
      .toLowerCase()
  ) {
    case 'polling':
      return { label: '自动回查中', variant: 'info' }
    case 'local_repair':
      return { label: '本地复核中', variant: 'info' }
    case 'recovered_local':
      return { label: '本地图库已恢复', variant: 'normal' }
    case 'recovered_upstream':
      return { label: '原任务回查已恢复', variant: 'normal' }
    case 'exhausted_manual':
      return { label: '回查耗尽·需人工', variant: 'limited' }
    case 'manual_required':
      return { label: '需人工核验', variant: 'limited' }
    case 'imported_disabled':
      return { label: '备份导入·禁外查', variant: 'neutral' }
    case 'none':
    case '':
      return { label: '无需恢复', variant: 'neutral' }
    default:
      return { label: String(state ?? '').trim(), variant: 'neutral' }
  }
}

const RECOVERY_REASON_LABELS: Readonly<Record<string, string>> = {
  imported_backup_disabled: '由外部逻辑备份导入，已禁用自动上游回查',
  recovery_metadata_corrupt: '恢复元数据损坏，已禁用自动上游回查',
  recovery_metadata_oversized: '恢复元数据超限，已禁用自动上游回查',
  recovery_version_unsupported: '恢复元数据版本不受支持，已禁用自动上游回查',

  recovery_budget_exhausted: '自动回查轮次已耗尽，转人工核验',
  budget_exhausted: '自动回查轮次或时间窗口已耗尽',
  recovery_deadline_exceeded: '已超过自动回查截止时间，转人工核验',
  deadline_exceeded: '已超过自动回查截止时间',
  local_repair_exhausted: '本地修复重试次数已耗尽，需人工核查',
  external_recovery_disabled: '自动上游回查已禁用，仅支持本地核对与人工裁决',
  upstream_recovery_unwired: '上游自动回查服务未装配，需人工核验',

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

  sync_mode_unsupported: '同步模式无原任务号，无法自动回查',
  unsupported_line: '当前线路不支持跨重启上游任务回查',
  manual_review_required: '需要管理员核实上游实际出图与扣费结果后人工裁决',
}

export function formatRecoveryReason(reasonCode: string | undefined): string {
  const code = String(reasonCode ?? '').trim()
  if (!code) return ''
  const label = RECOVERY_REASON_LABELS[code]
  return label ? `${label}（${code}）` : code
}

export function storageSummaryMeta(
  summary: ImageTaskStorageSummary | null | undefined,
): TaskStateMeta {
  if (!summary || summary.total <= 0) {
    return { label: '无图片记录', variant: 'neutral' }
  }
  const readableApprox = Math.max(
    summary.localAvailable,
    summary.stagingAvailable,
    summary.webdavAvailable,
  )
  if (summary.syncFailed > 0) {
    return {
      label:
        readableApprox > 0
          ? `可读·${summary.syncFailed} 补传失败`
          : `${summary.syncFailed} 补传失败`,
      variant: 'abnormal',
    }
  }
  if (summary.pendingSync > 0) {
    return {
      label:
        readableApprox > 0
          ? `可读·${summary.pendingSync} 待补传`
          : `${summary.pendingSync} 待补传`,
      variant: 'limited',
    }
  }
  if (summary.unavailable > 0 || summary.expired >= summary.total) {
    if (readableApprox > 0 && summary.unavailable < summary.total) {
      return {
        label: `部分可用 (${summary.total - summary.unavailable}/${summary.total})`,
        variant: 'limited',
      }
    }
    return {
      label: summary.expired > 0 ? '副本已过期' : '副本不可用',
      variant: 'abnormal',
    }
  }
  if (summary.localAvailable > 0 && summary.webdavAvailable > 0) {
    return { label: `${summary.total} 张 本地+远端`, variant: 'normal' }
  }
  if (summary.webdavAvailable > 0) {
    return { label: `${summary.total} 张 仅远端`, variant: 'info' }
  }
  if (summary.localAvailable > 0) {
    return { label: `${summary.total} 张 仅本地`, variant: 'normal' }
  }
  if (summary.stagingAvailable > 0) {
    return { label: `${summary.total} 张 暂存可读`, variant: 'limited' }
  }
  return { label: `${summary.total} 张 索引已留存`, variant: 'neutral' }
}

/**
 * 综合 `resolveReplicaState` 与后端 `readable` / `statusCode`、同源私图路径校验，
 * 输出单张任务产物的准确可读性、副本语义与受控预览/下载资格。
 */
export function resolveArtifactDisplayMeta(
  artifact: ImageTaskArtifactItem,
): ArtifactDisplayMeta {
  const replica = resolveReplicaState(artifact)
  const fallbackOriginalLogicalPath = artifact.rel
    ? buildPrivateMediaLogicalPathFromRel(artifact.rel, '/images/')
    : ''
  const fallbackThumbLogicalPath = artifact.rel
    ? buildPrivateMediaLogicalPathFromRel(artifact.rel, '/image-thumbnails/')
    : ''

  const safeOriginalUrl = artifact.readable
    ? composePrivateMediaUrl(artifact.url, {
        fallbackLogicalPath: fallbackOriginalLogicalPath || null,
      })
    : ''
  const safeThumbnailUrl = artifact.readable
    ? composePrivateMediaUrl(artifact.thumbnailUrl, {
        fallbackLogicalPath: fallbackThumbLogicalPath || null,
      })
    : ''

  const canPreviewOrDownload = Boolean(artifact.readable && safeOriginalUrl)
  const code = artifact.statusCode.trim().toLowerCase()

  if (code === 'ownership_mismatch' || code === 'conflict') {
    return {
      label: '归属校验冲突',
      variant: 'abnormal',
      hint: '图库记录与任务归属或摘要不一致，已拒绝展示并阻止替代读取。',
      replica,
      safeOriginalUrl: '',
      safeThumbnailUrl: '',
      fallbackOriginalLogicalPath,
      canPreviewOrDownload: false,
    }
  }

  if (!artifact.readable) {
    if (replica.isNodeDisabled) {
      return {
        label: replica.label,
        variant: mapReplicaToneToBadgeVariant(replica.tone),
        hint: replica.tooltip,
        replica,
        safeOriginalUrl: '',
        safeThumbnailUrl: '',
        fallbackOriginalLogicalPath,
        canPreviewOrDownload: false,
      }
    }
    if (
      code === 'expired' ||
      artifact.expired ||
      artifact.localExpired ||
      artifact.remoteExpired
    ) {
      return {
        label: '副本已过期',
        variant: 'abnormal',
        hint: '文件已超过保留期被清理；文件过期不抹掉既有生成成功与计量记录。',
        replica,
        safeOriginalUrl: '',
        safeThumbnailUrl: '',
        fallbackOriginalLogicalPath,
        canPreviewOrDownload: false,
      }
    }
    return {
      label: replica.label,
      variant: 'abnormal',
      hint: replica.tooltip,
      replica,
      safeOriginalUrl: '',
      safeThumbnailUrl: '',
      fallbackOriginalLogicalPath,
      canPreviewOrDownload: false,
    }
  }

  if (!safeOriginalUrl) {
    return {
      label: '地址校验未通过',
      variant: 'limited',
      hint: '未检测到合法的同源私有媒体地址，已拒绝外部或非常规路径加载。',
      replica,
      safeOriginalUrl: '',
      safeThumbnailUrl: '',
      fallbackOriginalLogicalPath,
      canPreviewOrDownload: false,
    }
  }

  const label =
    replica.state === 'sync_failed'
      ? '可读 · 补传失败'
      : replica.state === 'pending_sync'
        ? '可读 · 待补传'
        : replica.label

  return {
    label,
    variant: mapReplicaToneToBadgeVariant(replica.tone),
    hint: replica.tooltip,
    replica,
    safeOriginalUrl,
    safeThumbnailUrl,
    fallbackOriginalLogicalPath,
    canPreviewOrDownload,
  }
}

export function buildArtifactDownloadFilename(
  artifact: ImageTaskArtifactItem,
  taskId: string,
): string {
  const rel = artifact.rel.trim()
  if (rel) {
    const tail = rel.split('/').pop()?.trim()
    if (tail) return tail
  }
  return `${taskId || 'task'}-idx${artifact.imageIndex}.png`
}

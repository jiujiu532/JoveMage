import {
  BACKUP_INCLUDE_KEYS,
  ConsoleServiceError,
  type BackupDownloadResult,
  type BackupIncludeKey,
  type BackupIncludeMap,
  type BackupSettingsConfig,
  type BackupSettingsPatch,
} from '@/contracts/console'
import { isValidGeneration } from '@/lib/ipPolicyValidation'

/** 服务端 POST /api/backups/upload 有界流式上传上限（512 MiB） */
export const MAX_BACKUP_UPLOAD_BYTES = 512 * 1024 * 1024

/** 支持上传的逻辑备份归档扩展名白名单 */
export const BACKUP_UPLOAD_ACCEPT = '.zip,.age,.zip.age'

/** 远端 R2 定时备份数据域清单（顺序与后端白名单一致） */
export const BACKUP_INCLUDE_OPTIONS: readonly {
  readonly key: BackupIncludeKey
  readonly label: string
  readonly description: string
}[] = [
  { key: 'config', label: '系统配置', description: '业务与渠道运行配置（不含数据库连接与管理员密码）' },
  { key: 'logs', label: '调度与调用日志', description: '历史请求与调度记录' },
  { key: 'dashboard_metrics', label: '概览统计', description: '派生调用指标与聚合统计' },
  { key: 'image_tasks', label: '图片任务记录', description: '图片生成与编辑任务账本' },
  { key: 'accounts_snapshot', label: '三渠道账号快照', description: '账号池、账号组及冷却元数据' },
  { key: 'auth_keys_snapshot', label: 'API 密钥快照', description: '应用 API 密钥哈希、范围与单密钥规则' },
  { key: 'images', label: '图片文件目录', description: '本地正式原图文件（开启后归档体积会明显增大）' },
] as const

const DOMAIN_LABELS: Readonly<Record<string, string>> = {
  accounts: '账号',
  account_groups: '账号组',
  auth_keys: '密钥',
  image_tasks: '图片任务',
  channel_usage: '渠道用量',
  gallery_items: '图库条目',
  gallery_tags: '图库标签',
  call_logs: '调用日志',
  admin_operations: '管理操作',
  admin_operation_items: '操作分项',
  media_replicas: '媒体副本',
  media_sync_jobs: '同步任务',
  config: '系统配置',
  logs: '日志',
  dashboard_metrics: '概览统计',
  accounts_snapshot: '账号快照',
  auth_keys_snapshot: '密钥快照',
  images: '图片文件',
}

/** 格式化字节数（空或负值返回 0 B） */
export function formatBackupBytes(bytes: number | null | undefined): string {
  if (typeof bytes !== 'number' || !Number.isFinite(bytes) || bytes <= 0) {
    return '0 B'
  }
  const units = ['B', 'KiB', 'MiB', 'GiB'] as const
  let value = bytes
  let idx = 0
  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024
    idx += 1
  }
  return `${value.toFixed(idx === 0 ? 0 : value >= 100 ? 0 : 1)} ${units[idx]}`
}

/** 格式化 ISO 时间字符串；非法值原样安全回显或返回空 */
export function formatBackupDateTime(raw: string | null | undefined): string {
  const text = String(raw ?? '').trim()
  if (!text) return ''
  const date = new Date(text)
  if (Number.isNaN(date.getTime())) return text
  return new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  }).format(date)
}

/** 将数据库后端类型转为可读名称；缺失时返回 null（绝不虚构推断） */
export function formatBackendLabel(
  backend: string | null | undefined,
): string | null {
  const normalized = String(backend ?? '').trim().toLowerCase()
  if (!normalized) return null
  if (normalized === 'sqlite') return 'SQLite'
  if (normalized === 'mysql') return 'MySQL'
  if (normalized === 'postgres' || normalized === 'postgresql') {
    return 'PostgreSQL'
  }
  return String(backend).trim()
}

/** 将后端实际返回的数据域计数转为有序展示项；字段缺失返回空数组，绝不虚构 */
export function formatDomainCountsList(
  counts: Record<string, number> | null | undefined,
): Array<{ key: string; label: string; count: number }> {
  if (!counts || typeof counts !== 'object') return []
  const result: Array<{ key: string; label: string; count: number }> = []
  for (const [key, value] of Object.entries(counts)) {
    if (typeof value === 'number' && Number.isFinite(value) && value >= 0) {
      result.push({
        key,
        label: DOMAIN_LABELS[key] ?? key,
        count: Math.trunc(value),
      })
    }
  }
  return result
}

/** 格式化数据域名称列表 */
export function formatDomainLabel(domain: string): string {
  return DOMAIN_LABELS[domain] ?? domain
}

/** 截断 SHA-256 摘要用于界面展示 */
export function truncateSha256(
  sha256: string | null | undefined,
  visibleChars = 24,
): string {
  const clean = String(sha256 ?? '').trim()
  if (!clean) return ''
  if (clean.length <= visibleChars) return clean
  return `${clean.slice(0, visibleChars)}…`
}

/** 判定维护原因是否属于回滚失败维护锁 */
export function isRollbackLockReason(
  reason: string | null | undefined,
): boolean {
  const text = String(reason ?? '').trim()
  if (!text) return false
  return /rollback|回滚/i.test(text)
}

/** 校验待上传归档文件（非空、≤ 512 MiB、扩展名合法） */
export function validateUploadBackupFile(
  file: File | null | undefined,
): { valid: true } | { valid: false; message: string } {
  if (!file) {
    return { valid: false, message: '请选择需要上传的备份归档文件。' }
  }
  if (file.size <= 0) {
    return {
      valid: false,
      message: '所选文件为空（0 字节），请重新选择有效的 .zip 或 .zip.age 归档文件。',
    }
  }
  if (file.size > MAX_BACKUP_UPLOAD_BYTES) {
    return {
      valid: false,
      message: `文件体积（${formatBackupBytes(file.size)}）超过 512 MiB 上传上限，已拦截上传。`,
    }
  }
  const lower = file.name.trim().toLowerCase()
  const extOk =
    lower.endsWith('.zip') ||
    lower.endsWith('.age') ||
    lower.endsWith('.zip.age')
  if (!extOk) {
    return {
      valid: false,
      message: '仅支持上传 .zip、.age 或 .zip.age 格式的逻辑备份归档文件。',
    }
  }
  return { valid: true }
}

/** 净化本地下载文件名，移除路径分隔符与控制字符 */
function sanitizeDownloadFileName(raw: string): string {
  let cleaned = ''
  for (const ch of raw.trim()) {
    const code = ch.charCodeAt(0)
    if (code <= 0x1f || code === 0x7f || '\\/:*?"<>|'.includes(ch)) {
      cleaned += '_'
    } else {
      cleaned += ch
    }
  }
  return cleaned || 'jovemage-backup.zip'
}

/**
 * 触发受保护二进制归档的浏览器下载，并在触发后异步立即释放 Object URL。
 * 仅在拿到合法非空 Blob 后调用；错误响应由调用方提前阻断，绝不保存损坏文件。
 */
export function triggerSafeBlobDownload(result: BackupDownloadResult): void {
  if (!(result.blob instanceof Blob) || result.blob.size <= 0) {
    throw new Error('下载内容为空或非合法归档二进制流，已阻止保存。')
  }
  const objectUrl = URL.createObjectURL(result.blob)
  try {
    const anchor = document.createElement('a')
    anchor.href = objectUrl
    anchor.download = sanitizeDownloadFileName(result.fileName)
    anchor.rel = 'noopener noreferrer'
    anchor.style.display = 'none'
    document.body.appendChild(anchor)
    anchor.click()
    anchor.remove()
  } finally {
    window.setTimeout(() => {
      try {
        URL.revokeObjectURL(objectUrl)
      } catch {
        // 忽略释放异常
      }
    }, 250)
  }
}

/**
 * 同步清空备份工作区指定范围的敏感密码 DOM 输入值，防止 BFCache 或自动填充残留明文。
 */
export function clearBackupSecretInputsInDom(
  scope: 'all' | 'create' | 'restore' | 'r2' = 'all',
): void {
  if (typeof document === 'undefined') return
  const selector =
    scope === 'all'
      ? 'input[data-backup-secret]'
      : `input[data-backup-secret="${scope}"]`
  document.querySelectorAll<HTMLInputElement>(selector).forEach((el) => {
    el.value = ''
  })
}

/** 生成不含秘密信息的非空幂等键 */
export function createBackupIdempotencyKey(scope = 'backup'): string {
  const safeScope = scope.replace(/[^a-z0-9_-]/gi, '').slice(0, 16) || 'backup'
  if (
    typeof crypto !== 'undefined' &&
    typeof crypto.randomUUID === 'function'
  ) {
    return `${safeScope}_${crypto.randomUUID().replace(/-/g, '').slice(0, 20)}`
  }
  return `${safeScope}_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 10)}`
}

// ---------------------------------------------------------------------------
// 备份与恢复错误分类器（精细区分 5 类恢复故障 + outcomeUnknown + 409 冲突）
// ---------------------------------------------------------------------------

export type BackupErrorKind =
  | 'outcome_unknown'
  | 'confirmation_mismatch'
  | 'drain_timeout'
  | 'safety_snapshot_failed'
  | 'backup_restore_failed'
  | 'rollback_failed'
  | 'restore_in_progress'
  | 'password_required'
  | 'invalid_password'
  | 'incompatible_format'
  | 'integrity_check_failed'
  | 'archive_security_violation'
  | 'backup_not_found'
  | 'maintenance_mode'
  | 'generation_conflict'
  | 'idempotency_conflict'
  | 'masked_value_requires_full_replacement'
  | 'validation'
  | 'error'

export interface ClassifiedBackupError {
  readonly kind: BackupErrorKind
  readonly code: string | null
  readonly status: number | null
  readonly message: string
  readonly outcomeUnknown: boolean
  readonly conflictGeneration: number | null
}

export function classifyBackupError(
  error: unknown,
  fallbackMessage: string,
): ClassifiedBackupError {
  if (error instanceof ConsoleServiceError) {
    const code = error.code ?? null
    const status = typeof error.status === 'number' ? error.status : null
    const message = error.message || fallbackMessage

    if (error.outcomeUnknown) {
      return {
        kind: 'outcome_unknown',
        code,
        status,
        message,
        outcomeUnknown: true,
        conflictGeneration: null,
      }
    }

    switch (code) {
      case 'confirmation_mismatch':
        return {
          kind: 'confirmation_mismatch',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'drain_timeout':
        return {
          kind: 'drain_timeout',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'safety_snapshot_failed':
        return {
          kind: 'safety_snapshot_failed',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'backup_restore_failed':
        return {
          kind: 'backup_restore_failed',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'rollback_failed':
        return {
          kind: 'rollback_failed',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'restore_in_progress':
        return {
          kind: 'restore_in_progress',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'password_required':
        return {
          kind: 'password_required',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'invalid_password':
        return {
          kind: 'invalid_password',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'incompatible_format':
        return {
          kind: 'incompatible_format',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'integrity_check_failed':
        return {
          kind: 'integrity_check_failed',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'archive_security_violation':
        return {
          kind: 'archive_security_violation',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'backup_not_found':
        return {
          kind: 'backup_not_found',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'maintenance_mode':
        return {
          kind: 'maintenance_mode',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'generation_conflict':
        return {
          kind: 'generation_conflict',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: error.conflictGeneration ?? null,
        }
      case 'idempotency_conflict':
        return {
          kind: 'idempotency_conflict',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      case 'masked_value_requires_full_replacement':
        return {
          kind: 'masked_value_requires_full_replacement',
          code,
          status,
          message,
          outcomeUnknown: false,
          conflictGeneration: null,
        }
      default:
        break
    }

    if (error.kind === 'maintenance') {
      return {
        kind: 'maintenance_mode',
        code,
        status,
        message,
        outcomeUnknown: false,
        conflictGeneration: null,
      }
    }
    if (status === 404) {
      return {
        kind: 'backup_not_found',
        code,
        status,
        message,
        outcomeUnknown: false,
        conflictGeneration: null,
      }
    }
    if (error.kind === 'validation' || status === 400) {
      return {
        kind: 'validation',
        code,
        status,
        message,
        outcomeUnknown: false,
        conflictGeneration: null,
      }
    }

    return {
      kind: 'error',
      code,
      status,
      message,
      outcomeUnknown: false,
      conflictGeneration: error.conflictGeneration ?? null,
    }
  }

  if (error instanceof Error && error.message) {
    return {
      kind: 'error',
      code: null,
      status: null,
      message: error.message,
      outcomeUnknown: false,
      conflictGeneration: null,
    }
  }

  return {
    kind: 'error',
    code: null,
    status: null,
    message: fallbackMessage,
    outcomeUnknown: false,
    conflictGeneration: null,
  }
}

// ---------------------------------------------------------------------------
// 远端 R2 定时备份配置草稿、校验、差分与 409 安全合并
// ---------------------------------------------------------------------------

export interface BackupR2Draft {
  readonly enabled: boolean
  readonly encrypt: boolean
  readonly accountId: string
  readonly bucket: string
  readonly accessKeyId: string
  /** 仅保存用户本次输入的明文新密钥；留空沿用服务端原值 */
  readonly secretAccessKey: string
  readonly prefix: string
  readonly intervalMinutesInput: string
  readonly rotationKeepInput: string
  /** 仅保存用户本次输入的明文新口令；留空沿用服务端原值 */
  readonly passphrase: string
  readonly include: BackupIncludeMap
}

export function createBackupR2Draft(
  config: BackupSettingsConfig,
): BackupR2Draft {
  const include = {} as Record<BackupIncludeKey, boolean>
  for (const key of BACKUP_INCLUDE_KEYS) {
    include[key] = config.include[key] === true
  }
  return {
    enabled: config.enabled === true,
    encrypt: config.encrypt === true,
    accountId: config.accountId,
    bucket: config.bucket,
    // Access Key ID 按脱敏凭据建模，初始留空；留空沿用服务端已保存值，绝不回显 [REDACTED]
    accessKeyId: '',
    secretAccessKey: '',
    prefix: config.prefix || 'backups',
    intervalMinutesInput: String(config.intervalMinutes),
    rotationKeepInput: String(config.rotationKeep),
    passphrase: '',
    include,
  }
}

export function clearBackupR2DraftSecrets(draft: BackupR2Draft): BackupR2Draft {
  if (!draft.accessKeyId && !draft.secretAccessKey && !draft.passphrase) {
    return draft
  }
  return {
    ...draft,
    accessKeyId: '',
    secretAccessKey: '',
    passphrase: '',
  }
}

export function isSentinelMaskedSecret(value: string): boolean {
  const trimmed = value.trim()
  if (!trimmed) return false
  return trimmed === '********' || trimmed.includes('[REDACTED]')
}

export function isWhitespaceOnlySecret(value: string): boolean {
  return value.length > 0 && value.trim().length === 0
}

export interface BackupR2ValidationResult {
  readonly valid: boolean
  readonly fieldErrors: Readonly<Record<string, string>>
  readonly errors: readonly string[]
}

export function validateBackupR2Draft(
  draft: BackupR2Draft,
): BackupR2ValidationResult {
  const fieldErrors: Record<string, string> = {}
  const errors: string[] = []

  const addError = (field: string, msg: string) => {
    fieldErrors[field] = msg
    errors.push(msg)
  }

  const intervalTrimmed = draft.intervalMinutesInput.trim()
  if (!intervalTrimmed || !/^\d+$/.test(intervalTrimmed)) {
    addError('intervalMinutes', '备份间隔（分钟）必须是大于等于 1 的整数。')
  } else {
    const num = Number(intervalTrimmed)
    if (!Number.isSafeInteger(num) || num < 1) {
      addError('intervalMinutes', '备份间隔（分钟）必须是大于等于 1 的整数。')
    }
  }

  const keepTrimmed = draft.rotationKeepInput.trim()
  if (!keepTrimmed || !/^\d+$/.test(keepTrimmed)) {
    addError('rotationKeep', '保留份数必须是大于等于 0 的整数。')
  } else {
    const num = Number(keepTrimmed)
    if (!Number.isSafeInteger(num) || num < 0) {
      addError('rotationKeep', '保留份数必须是大于等于 0 的整数。')
    }
  }

  if (isWhitespaceOnlySecret(draft.accessKeyId)) {
    addError(
      'accessKeyId',
      'Access Key ID 不可仅填写空白字符，请留空沿用原值或输入完整新 Access Key ID。',
    )
  } else if (isSentinelMaskedSecret(draft.accessKeyId)) {
    addError(
      'accessKeyId',
      'Access Key ID 不可填写打码占位符（如 ******** 或 [REDACTED]），请留空沿用原值或输入完整新值。',
    )
  }

  if (isWhitespaceOnlySecret(draft.secretAccessKey)) {
    addError(
      'secretAccessKey',
      'Secret Access Key 不可仅填写空白字符，请留空沿用原密钥或输入完整新密钥。',
    )
  } else if (isSentinelMaskedSecret(draft.secretAccessKey)) {
    addError(
      'secretAccessKey',
      'Secret Access Key 不可填写打码占位符（如 ********），请留空沿用原密钥或输入完整新密钥。',
    )
  }

  if (isWhitespaceOnlySecret(draft.passphrase)) {
    addError(
      'passphrase',
      '加密口令不可仅填写空白字符，请留空沿用原口令或输入完整新口令。',
    )
  } else if (isSentinelMaskedSecret(draft.passphrase)) {
    addError(
      'passphrase',
      '加密口令不可填写打码占位符（如 ********），请留空沿用原口令或输入完整新口令。',
    )
  }

  return {
    valid: errors.length === 0,
    fieldErrors,
    errors,
  }
}

export function countBackupR2Changes(
  draft: BackupR2Draft,
  baseline: BackupSettingsConfig,
): number {
  let count = 0
  if (draft.enabled !== baseline.enabled) count += 1
  if (draft.encrypt !== baseline.encrypt) count += 1
  if (draft.accountId.trim() !== baseline.accountId.trim()) count += 1
  if (draft.bucket.trim() !== baseline.bucket.trim()) count += 1
  if (draft.accessKeyId.length > 0) count += 1
  if (draft.secretAccessKey.length > 0) count += 1
  if ((draft.prefix.trim() || 'backups') !== (baseline.prefix.trim() || 'backups')) {
    count += 1
  }
  if (draft.intervalMinutesInput.trim() !== String(baseline.intervalMinutes)) {
    count += 1
  }
  if (draft.rotationKeepInput.trim() !== String(baseline.rotationKeep)) {
    count += 1
  }
  if (draft.passphrase.length > 0) count += 1
  for (const key of BACKUP_INCLUDE_KEYS) {
    if (draft.include[key] !== baseline.include[key]) {
      count += 1
    }
  }
  return count
}

export function buildBackupR2Patch(
  draft: BackupR2Draft,
  baseline: BackupSettingsConfig,
): BackupSettingsPatch {
  const intervalMinutes = Number(draft.intervalMinutesInput.trim())
  const rotationKeep = Number(draft.rotationKeepInput.trim())
  const include = {} as Record<BackupIncludeKey, boolean>
  for (const key of BACKUP_INCLUDE_KEYS) {
    include[key] = draft.include[key] === true
  }
  return {
    enabled: draft.enabled,
    provider: 'cloudflare_r2',
    accountId: draft.accountId.trim(),
    accessKeyId: draft.accessKeyId.trim(),
    hasAccessKeyId:
      draft.accessKeyId.trim().length > 0 ? true : baseline.hasAccessKeyId,
    secretAccessKey: draft.secretAccessKey,
    hasSecretAccessKey:
      draft.secretAccessKey.length > 0 ? true : baseline.hasSecretAccessKey,
    bucket: draft.bucket.trim(),
    prefix: draft.prefix.trim() || 'backups',
    intervalMinutes:
      Number.isSafeInteger(intervalMinutes) && intervalMinutes >= 1
        ? intervalMinutes
        : baseline.intervalMinutes,
    rotationKeep:
      Number.isSafeInteger(rotationKeep) && rotationKeep >= 0
        ? rotationKeep
        : baseline.rotationKeep,
    encrypt: draft.encrypt,
    passphrase: draft.passphrase,
    hasPassphrase: draft.passphrase.length > 0 ? true : baseline.hasPassphrase,
    include,
  }
}

export interface BackupR2ConflictDiffItem {
  readonly label: string
  readonly yours: string
  readonly latest: string
}

/** 构造 409 版本冲突脱敏差异列表（绝不暴露密钥与口令明文） */
export function buildBackupR2ConflictDiff(
  draft: BackupR2Draft,
  oldBaseline: BackupSettingsConfig,
  latestBaseline: BackupSettingsConfig,
): BackupR2ConflictDiffItem[] {
  const items: BackupR2ConflictDiffItem[] = []
  const pushIfDifferent = (
    label: string,
    yoursVal: string,
    latestVal: string,
    editedByUser: boolean,
    changedOnServer: boolean,
  ) => {
    if ((editedByUser || changedOnServer) && yoursVal !== latestVal) {
      items.push({ label, yours: yoursVal, latest: latestVal })
    }
  }

  pushIfDifferent(
    '启用定时备份',
    draft.enabled ? '开启' : '关闭',
    latestBaseline.enabled ? '开启' : '关闭',
    draft.enabled !== oldBaseline.enabled,
    latestBaseline.enabled !== oldBaseline.enabled,
  )
  pushIfDifferent(
    '启用备份加密',
    draft.encrypt ? '开启' : '关闭',
    latestBaseline.encrypt ? '开启' : '关闭',
    draft.encrypt !== oldBaseline.encrypt,
    latestBaseline.encrypt !== oldBaseline.encrypt,
  )
  pushIfDifferent(
    'Cloudflare Account ID',
    draft.accountId.trim() || '（空）',
    latestBaseline.accountId.trim() || '（空）',
    draft.accountId.trim() !== oldBaseline.accountId.trim(),
    latestBaseline.accountId.trim() !== oldBaseline.accountId.trim(),
  )
  pushIfDifferent(
    'Bucket 名称',
    draft.bucket.trim() || '（空）',
    latestBaseline.bucket.trim() || '（空）',
    draft.bucket.trim() !== oldBaseline.bucket.trim(),
    latestBaseline.bucket.trim() !== oldBaseline.bucket.trim(),
  )
  if (draft.accessKeyId.trim().length > 0) {
    items.push({
      label: 'Access Key ID',
      yours: '（已填写新 Access Key ID）',
      latest: latestBaseline.hasAccessKeyId ? '已保存（脱敏）' : '未配置',
    })
  }
  if (draft.secretAccessKey.length > 0) {
    items.push({
      label: 'Secret Access Key',
      yours: '（已填写新密钥）',
      latest: latestBaseline.hasSecretAccessKey ? '已保存（脱敏）' : '未配置',
    })
  }
  pushIfDifferent(
    '备份前缀',
    draft.prefix.trim() || 'backups',
    latestBaseline.prefix.trim() || 'backups',
    (draft.prefix.trim() || 'backups') !== (oldBaseline.prefix.trim() || 'backups'),
    (latestBaseline.prefix.trim() || 'backups') !==
      (oldBaseline.prefix.trim() || 'backups'),
  )
  pushIfDifferent(
    '备份间隔（分钟）',
    draft.intervalMinutesInput.trim() || '—',
    String(latestBaseline.intervalMinutes),
    draft.intervalMinutesInput.trim() !== String(oldBaseline.intervalMinutes),
    latestBaseline.intervalMinutes !== oldBaseline.intervalMinutes,
  )
  pushIfDifferent(
    '保留份数',
    draft.rotationKeepInput.trim() || '—',
    String(latestBaseline.rotationKeep),
    draft.rotationKeepInput.trim() !== String(oldBaseline.rotationKeep),
    latestBaseline.rotationKeep !== oldBaseline.rotationKeep,
  )
  if (draft.passphrase.length > 0) {
    items.push({
      label: '加密口令',
      yours: '（已填写新口令）',
      latest: latestBaseline.hasPassphrase ? '已保存（脱敏）' : '未配置',
    })
  }
  for (const opt of BACKUP_INCLUDE_OPTIONS) {
    pushIfDifferent(
      `数据域：${opt.label}`,
      draft.include[opt.key] ? '包含' : '排除',
      latestBaseline.include[opt.key] ? '包含' : '排除',
      draft.include[opt.key] !== oldBaseline.include[opt.key],
      latestBaseline.include[opt.key] !== oldBaseline.include[opt.key],
    )
  }
  return items
}

/**
 * 仅将用户相对旧基线主动修改过的字段重放到服务端最新配置上，
 * 未触碰字段继承服务端最新值，杜绝盲覆盖他人变更。
 */
export function mergeBackupR2DraftOntoLatest(
  draft: BackupR2Draft,
  oldBaseline: BackupSettingsConfig,
  latestBaseline: BackupSettingsConfig,
): BackupR2Draft {
  const merged = createBackupR2Draft(latestBaseline)
  const nextInclude: Record<BackupIncludeKey, boolean> = { ...merged.include }
  for (const key of BACKUP_INCLUDE_KEYS) {
    if (draft.include[key] !== oldBaseline.include[key]) {
      nextInclude[key] = draft.include[key]
    }
  }
  return {
    enabled:
      draft.enabled !== oldBaseline.enabled ? draft.enabled : merged.enabled,
    encrypt:
      draft.encrypt !== oldBaseline.encrypt ? draft.encrypt : merged.encrypt,
    accountId:
      draft.accountId.trim() !== oldBaseline.accountId.trim()
        ? draft.accountId
        : merged.accountId,
    bucket:
      draft.bucket.trim() !== oldBaseline.bucket.trim()
        ? draft.bucket
        : merged.bucket,
    accessKeyId: draft.accessKeyId,
    secretAccessKey: draft.secretAccessKey,
    prefix:
      (draft.prefix.trim() || 'backups') !==
      (oldBaseline.prefix.trim() || 'backups')
        ? draft.prefix
        : merged.prefix,
    intervalMinutesInput:
      draft.intervalMinutesInput.trim() !== String(oldBaseline.intervalMinutes)
        ? draft.intervalMinutesInput
        : merged.intervalMinutesInput,
    rotationKeepInput:
      draft.rotationKeepInput.trim() !== String(oldBaseline.rotationKeep)
        ? draft.rotationKeepInput
        : merged.rotationKeepInput,
    passphrase: draft.passphrase,
    include: nextInclude,
  }
}

export function formatGenerationTag(gen: number | null | undefined): string {
  return isValidGeneration(gen) ? `v${gen}` : '未知'
}

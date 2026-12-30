import type { SystemLogItem } from '@/contracts/console'
import {
  F4_CANONICAL_CHANNELS,
  type F4CanonicalChannelId,
} from '@/lib/f4Query'
import { isValidOpsTaskId } from '@/lib/opsHandoff'

/**
 * 日志 → 原图片任务可靠关联校验模块（F4 `design.md §3`）。
 *
 * 核心安全不变量：
 * 1. 仅允许调用日志（`type === 'call'` 或未标类型），严禁账号/运行日志误链；
 * 2. 仅信任结构化 `detail.taskId`（经 `isValidOpsTaskId` 校验），严禁从 `summary`、
 *    `traceId`、`id`、`call-` 前缀或时间戳猜测任务；
 * 3. 三渠道一致性校验：行 `channel` 与 `detail.channel` / `detail.channelId`
 *    （及原始脱敏载荷中的对应字段）若出现非空值，必须属于保留三渠道且互不冲突；
 * 4. 调用方与密钥标识一致性校验：
 *    - `api_key` 要求 `apiKeyId` / `keyId` 至少其一存在且若两者均存在则不可冲突；
 *    - `admin_diagnostic` 禁止携带任何密钥 ID；
 *    - 未知 `callerKind` 拒绝关联；
 *    - 缺失 `callerKind` 允许继续但明确提示「调用方信息缺省，未核验密钥归属」，
 *      绝不宣称已核验同一把 Key。
 */

export type LogTaskCorrelationRejectionReason =
  | 'not_call_log'
  | 'missing_task_id'
  | 'invalid_task_id'
  | 'invalid_channel'
  | 'channel_mismatch'
  | 'unknown_caller_kind'
  | 'api_key_missing_id'
  | 'api_key_id_conflict'
  | 'admin_diagnostic_with_key_id'

export type LogTaskCorrelationResult =
  | {
      readonly ok: true
      readonly taskId: string
      readonly expectedChannel?: F4CanonicalChannelId
      readonly expectedCallerKind?: 'api_key' | 'admin_diagnostic'
      readonly callerKindMissingWarning: boolean
      readonly warningMessage?: string
    }
  | {
      readonly ok: false
      readonly reason: LogTaskCorrelationRejectionReason
      readonly message: string
      /** 是否属于具备结构化任务号但因元数据冲突/非法而被明确拒绝的可疑记录 */
      readonly hasConflictEvidence: boolean
    }

const CANONICAL_CHANNEL_SET: ReadonlySet<string> = new Set(
  F4_CANONICAL_CHANNELS,
)

function cleanString(value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

function readRawDetailObject(
  rawWireItem: Record<string, unknown> | undefined,
): Record<string, unknown> {
  if (!rawWireItem || typeof rawWireItem !== 'object') return {}
  const candidate = rawWireItem.detail
  if (candidate && typeof candidate === 'object' && !Array.isArray(candidate)) {
    return candidate as Record<string, unknown>
  }
  return {}
}

/**
 * 严格校验一条系统日志是否可安全关联至原图片任务。
 */
export function resolveCorrelatedImageTask(
  log: SystemLogItem,
): LogTaskCorrelationResult {
  // 1. 仅允许调用日志（call 或未标类型），拒绝 account 等非调用日志
  const itemType = cleanString(log.type).toLowerCase()
  const rawType = cleanString(log.rawWireItem?.type).toLowerCase()
  if ((itemType && itemType !== 'call') || (rawType && rawType !== 'call')) {
    return {
      ok: false,
      reason: 'not_call_log',
      message: '非调用类型日志不支持关联原图片任务。',
      hasConflictEvidence: false,
    }
  }

  // 2. 仅信任结构化 detail.taskId，严禁从 summary / traceId / call- 前缀或时间戳猜测
  const rawTaskId = cleanString(log.detail?.taskId)
  if (!rawTaskId) {
    return {
      ok: false,
      reason: 'missing_task_id',
      message: '当前日志未包含结构化任务号（detail.task_id），不进行猜测关联。',
      hasConflictEvidence: false,
    }
  }
  if (!isValidOpsTaskId(rawTaskId)) {
    return {
      ok: false,
      reason: 'invalid_task_id',
      message: '结构化任务号格式无效，已拒绝关联原图片任务。',
      hasConflictEvidence: true,
    }
  }

  // 3. 三渠道一致性校验
  const rawDetail = readRawDetailObject(log.rawWireItem)
  const channelCandidates = [
    cleanString(log.channel).toLowerCase(),
    cleanString(log.detail?.channel).toLowerCase(),
    cleanString(log.detail?.channelId).toLowerCase(),
    cleanString(log.rawWireItem?.channel).toLowerCase(),
    cleanString(log.rawWireItem?.channel_id).toLowerCase(),
    cleanString(rawDetail.channel).toLowerCase(),
    cleanString(rawDetail.channel_id).toLowerCase(),
  ].filter((candidate) => candidate.length > 0 && candidate !== 'unknown')

  let expectedChannel: F4CanonicalChannelId | undefined
  for (const candidate of channelCandidates) {
    if (!CANONICAL_CHANNEL_SET.has(candidate)) {
      return {
        ok: false,
        reason: 'invalid_channel',
        message: `日志渠道标识「${candidate}」不属于保留三渠道，已拒绝关联原图片任务。`,
        hasConflictEvidence: true,
      }
    }
    if (expectedChannel && expectedChannel !== candidate) {
      return {
        ok: false,
        reason: 'channel_mismatch',
        message: '日志顶层渠道与明细渠道不一致，存在归属冲突，已拒绝关联。',
        hasConflictEvidence: true,
      }
    }
    expectedChannel = candidate as F4CanonicalChannelId
  }

  // 4. callerKind 与密钥标识一致性校验
  const rawCallerKindField =
    log.detail?.callerKind !== undefined
      ? log.detail.callerKind
      : rawDetail.caller_kind
  let normalizedCallerKind = ''
  if (
    rawCallerKindField !== undefined &&
    rawCallerKindField !== null &&
    rawCallerKindField !== ''
  ) {
    if (typeof rawCallerKindField !== 'string') {
      return {
        ok: false,
        reason: 'unknown_caller_kind',
        message: '调用方类型字段格式异常，已拒绝关联原图片任务。',
        hasConflictEvidence: true,
      }
    }
    normalizedCallerKind = rawCallerKindField.trim().toLowerCase()
    if (
      normalizedCallerKind !== 'api_key' &&
      normalizedCallerKind !== 'admin_diagnostic'
    ) {
      return {
        ok: false,
        reason: 'unknown_caller_kind',
        message: `未知调用方类型「${normalizedCallerKind}」，已拒绝关联原图片任务。`,
        hasConflictEvidence: true,
      }
    }
  }

  const apiKeyId = cleanString(log.detail?.apiKeyId || rawDetail.api_key_id)
  const keyId = cleanString(log.detail?.keyId || rawDetail.key_id)

  if (apiKeyId && keyId && apiKeyId !== keyId) {
    return {
      ok: false,
      reason: 'api_key_id_conflict',
      message: '日志明细中 api_key_id 与 key_id 冲突，已拒绝关联原图片任务。',
      hasConflictEvidence: true,
    }
  }

  const effectiveKeyId = apiKeyId || keyId

  if (normalizedCallerKind === 'api_key') {
    if (!effectiveKeyId) {
      return {
        ok: false,
        reason: 'api_key_missing_id',
        message:
          '日志标记为应用密钥调用但缺少 api_key_id / key_id 归属证据，已拒绝关联。',
        hasConflictEvidence: true,
      }
    }
    return {
      ok: true,
      taskId: rawTaskId,
      ...(expectedChannel ? { expectedChannel } : {}),
      expectedCallerKind: 'api_key',
      callerKindMissingWarning: false,
    }
  }

  if (normalizedCallerKind === 'admin_diagnostic') {
    if (effectiveKeyId) {
      return {
        ok: false,
        reason: 'admin_diagnostic_with_key_id',
        message:
          '管理员诊断日志异常携带应用密钥标识，归属证据冲突，已拒绝关联。',
        hasConflictEvidence: true,
      }
    }
    return {
      ok: true,
      taskId: rawTaskId,
      ...(expectedChannel ? { expectedChannel } : {}),
      expectedCallerKind: 'admin_diagnostic',
      callerKindMissingWarning: false,
    }
  }

  // 缺失 callerKind 时允许继续，但必须明确提示未核验密钥归属
  return {
    ok: true,
    taskId: rawTaskId,
    ...(expectedChannel ? { expectedChannel } : {}),
    callerKindMissingWarning: true,
    warningMessage: '调用方信息缺省，未核验密钥归属',
  }
}

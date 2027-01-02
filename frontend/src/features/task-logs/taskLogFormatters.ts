import { maskEmbeddedCredentials } from '@/api/schemas'
import type { StatPillItem } from '@/components/console/StatPills'
import type {
  AdminOperationHeader,
  AdminOperationStatus,
  AdminOperationsSummary,
} from '@/contracts/console'
import { isValidCalendarDate } from '@/lib/f4Query'
import { formatUtc8DateTime } from '@/lib/formatters'
import {
  TASK_LOGS_MODULE_OPTIONS,
  formatAccountJobReasonLabel,
  formatAdminActionLabel,
  formatAdminActorTypeLabel,
  formatAdminDiffFieldLabel,
  formatAdminModuleLabel,
  formatAdminOperationDuration,
  formatAdminOperationItemStatusLabel,
  formatAdminOperationStatusLabel,
  formatAdminScopeKeyLabel,
  formatAdminTargetTypeLabel,
  formatElapsedMs,
  isTargetDeletedOperation,
  type TaskLogsActorFilter,
  type TaskLogsModuleFilter,
  type TaskLogsStatusFilter,
} from '@/lib/adminOperationLabels'

export {
  TASK_LOGS_MODULE_OPTIONS,
  formatAccountJobReasonLabel,
  formatAdminActionLabel,
  formatAdminActorTypeLabel,
  formatAdminDiffFieldLabel,
  formatAdminModuleLabel,
  formatAdminOperationDuration,
  formatAdminOperationItemStatusLabel,
  formatAdminOperationStatusLabel,
  formatAdminScopeKeyLabel,
  formatAdminTargetTypeLabel,
  formatElapsedMs,
  isTargetDeletedOperation,
  type TaskLogsActorFilter,
  type TaskLogsModuleFilter,
  type TaskLogsStatusFilter,
}

export const TASK_LOGS_POLL_VISIBLE_MS = 2_000
export const TASK_LOGS_POLL_HIDDEN_MS = 8_000
export const TASK_LOGS_POLL_MAX_BACKOFF_MS = 16_000
export const TASK_LOGS_POLL_MAX_CONSECUTIVE_ERRORS = 5
export const TASK_LOGS_SEARCH_DEBOUNCE_MS = 200

export const TASK_LOGS_STATUS_OPTIONS: ReadonlyArray<{
  readonly value: Exclude<TaskLogsStatusFilter, 'all'>
  readonly label: string
}> = [
  { value: 'active', label: '进行中' },
  { value: 'queued', label: '排队中' },
  { value: 'running', label: '执行中' },
  { value: 'cancel_requested', label: '正在停止' },
  { value: 'succeeded', label: '已完成' },
  { value: 'partial', label: '部分成功' },
  { value: 'failed', label: '执行失败' },
  { value: 'cancelled', label: '已停止' },
  { value: 'interrupted', label: '服务中断' },
  { value: 'rejected', label: '已拒绝' },
  { value: 'uncertain', label: '待核对' },
]

export const TASK_LOGS_ACTOR_OPTIONS: ReadonlyArray<{
  readonly value: Exclude<TaskLogsActorFilter, 'all'>
  readonly label: string
}> = [
  { value: 'admin', label: '管理员操作' },
  { value: 'unauthenticated_security', label: '未认证安全事件' },
]

/**
 * 将 UTC+8 自然日区间（YYYY-MM-DD）转换为服务端 UTC 毫秒时间戳闭区间 [startMs, endMs]。
 */
export function dateRangeToUtcMs(
  startDate: string,
  endDate: string,
): { startMs?: number; endMs?: number } {
  const cleanStart = startDate.trim()
  const cleanEnd = endDate.trim()
  const out: { startMs?: number; endMs?: number } = {}

  if (cleanStart && isValidCalendarDate(cleanStart)) {
    const parsed = Date.parse(`${cleanStart}T00:00:00+08:00`)
    if (Number.isFinite(parsed) && parsed >= 0) {
      out.startMs = parsed
    }
  }
  if (cleanEnd && isValidCalendarDate(cleanEnd)) {
    const parsed = Date.parse(`${cleanEnd}T23:59:59.999+08:00`)
    if (Number.isFinite(parsed) && parsed >= 0) {
      out.endMs = parsed
    }
  }
  if (
    out.startMs !== undefined &&
    out.endMs !== undefined &&
    out.startMs > out.endMs
  ) {
    return {}
  }
  return out
}

export function formatTaskLogTimeUtc8(ms?: number): string {
  if (!ms || !Number.isFinite(ms) || ms <= 0) return '—'
  const iso = new Date(ms).toISOString()
  return formatUtc8DateTime(iso, { includeSeconds: true })
}

export function taskLogStatusBadgeClass(status: AdminOperationStatus): string {
  switch (status) {
    case 'succeeded':
      return 'border-[var(--status-normal-border)] bg-[var(--status-normal-bg)] text-[var(--status-normal)]'
    case 'queued':
    case 'running':
      return 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)] text-[var(--primary-text)]'
    case 'cancel_requested':
    case 'partial':
    case 'cancelled':
    case 'interrupted':
    case 'uncertain':
      return 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] text-[var(--status-limited)]'
    case 'failed':
    case 'rejected':
      return 'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] text-[var(--status-abnormal)]'
  }
}

export function formatBatchCountsBadge(op: AdminOperationHeader): string | null {
  if (op.kind !== 'batch_job') return null
  if (op.counts.total <= 0) return null
  return `${op.counts.succeeded}/${op.counts.total}`
}

export function buildTaskLogStatPills(
  summary: AdminOperationsSummary | undefined,
): StatPillItem[] {
  if (!summary) {
    return [
      { id: 'total', label: '总计', value: undefined, tone: 'info' },
      { id: 'active', label: '进行中', value: undefined, tone: 'primary' },
      { id: 'succeeded', label: '成功', value: undefined, tone: 'ok' },
      { id: 'failed', label: '部分/失败', value: undefined, tone: 'err' },
      { id: 'stopped', label: '已停止/中断', value: undefined, tone: 'warn' },
    ]
  }
  const partialOrFailed =
    summary.partial + summary.failed + summary.rejected + summary.uncertain
  const stoppedOrInterrupted = summary.cancelled + summary.interrupted

  return [
    { id: 'total', label: '总计', value: summary.total, tone: 'info' },
    {
      id: 'active',
      label: '进行中',
      value: summary.active,
      tone: summary.active > 0 ? 'primary' : 'neutral',
    },
    { id: 'succeeded', label: '成功', value: summary.succeeded, tone: 'ok' },
    {
      id: 'failed',
      label: '部分/失败',
      value: partialOrFailed,
      tone: partialOrFailed > 0 ? 'err' : 'neutral',
    },
    {
      id: 'stopped',
      label: '已停止/中断',
      value: stoppedOrInterrupted,
      tone: stoppedOrInterrupted > 0 ? 'warn' : 'neutral',
    },
  ]
}

export function resolveSafeTaskLogsErrorMessage(error: unknown): string {
  if (error instanceof Error && error.message.trim()) {
    return maskEmbeddedCredentials(error.message.trim())
  }
  return '读取任务日志失败，请稍后重试。'
}

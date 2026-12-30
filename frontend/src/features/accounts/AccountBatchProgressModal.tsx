import {
  AlertTriangle,
  CheckCircle2,
  Loader2,
  Minimize2,
  RotateCcw,
  Square,
  XCircle,
} from 'lucide-react'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { cn } from '@/lib/utils'

export type BatchJobKind = 'import' | 'delete'

export interface BatchFailureEntry<TPayload = unknown> {
  /** 1-based 批次序号 */
  batchIndex: number
  /** 本批包含的实际账号条目数 */
  itemCount: number
  /** 脱敏后的受控失败原因 */
  reason: string
  /** 是否为 409 乐观版本冲突 */
  isConflict: boolean
  /** 供人工重试明确失败批的原始载荷 */
  payload: TPayload
}

export interface BatchProgressState<TPayload = unknown> {
  kind: BatchJobKind
  title: string
  scopeLabel: string
  batchSize: number
  total: number
  /** 已尝试处理的账号条数（含成功、跳过、明确失败与结果未知） */
  processed: number
  /** 导入新增数 */
  added: number
  /** 导入跳过数 */
  skipped: number
  /** 导入已刷新数 */
  refreshed: number
  /** 导入是否延后刷新 */
  refreshDeferred: boolean
  /** 删除实际移除数 */
  removed: number
  /** 明确失败的批次（绝不与失败账号数混淆） */
  failedBatches: BatchFailureEntry<TPayload>[]
  /** 后端返回的受控脱敏行级错误摘要 */
  itemErrors: string[]
  /** 因超时/断连导致结果未知的条数 */
  unknownCount: number
  unknownBatchIndex: number | null
  unknownMessage: string | null
  /** 未发送/未执行的剩余条数 */
  unattempted: number
  running: boolean
  stopRequested: boolean
  stopped: boolean
  done: boolean
  minimized: boolean
}

export interface AccountBatchProgressModalProps<TPayload = unknown> {
  state: BatchProgressState<TPayload> | null
  onMinimize: () => void
  onRequestStop: () => void
  onClose: () => void
  onRetryFailedBatches?: () => void
  onRefreshList?: () => void
}

export function AccountBatchProgressModal<TPayload = unknown>({
  state,
  onMinimize,
  onRequestStop,
  onClose,
  onRetryFailedBatches,
  onRefreshList,
}: AccountBatchProgressModalProps<TPayload>) {
  if (!state) return null

  const open = !state.minimized
  const pct =
    state.total > 0
      ? Math.min(100, Math.round((state.processed / state.total) * 100))
      : 0
  const failedBatchItemsTotal = state.failedBatches.reduce(
    (sum, item) => sum + item.itemCount,
    0,
  )
  const hasConflict = state.failedBatches.some((item) => item.isConflict)
  const canRetryFailed =
    !state.running &&
    state.done &&
    state.failedBatches.length > 0 &&
    typeof onRetryFailedBatches === 'function'

  const statusHeading = (() => {
    if (state.running && state.stopRequested) {
      return '正在等待当前批次落定后停止…'
    }
    if (state.running) {
      return `正在按每批 ${state.batchSize} 条串行处理…`
    }
    if (state.unknownCount > 0) {
      return '遇超时或网络中断，已立即停止后续批次'
    }
    if (state.stopped) {
      return '已手动停止（已写入项不会撤销）'
    }
    if (state.failedBatches.length > 0 || state.itemErrors.length > 0) {
      return '执行结束，存在明确失败项'
    }
    return '全部批次处理完成'
  })()

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) {
          if (state.running) {
            onMinimize()
          } else {
            onClose()
          }
        }
      }}
    >
      <DialogContent
        side="center"
        hideCloseButton={state.running}
        className="w-[min(560px,calc(100vw-24px))] space-y-4"
        onEscapeKeyDown={(event) => {
          if (state.running) {
            event.preventDefault()
          }
        }}
        onPointerDownOutside={(event) => {
          if (state.running) {
            event.preventDefault()
          }
        }}
      >
        <div className="space-y-1 pr-8">
          <DialogTitle className="flex items-center gap-2">
            {state.running ? (
              <Loader2
                className="size-4 shrink-0 animate-spin text-[var(--primary)]"
                aria-hidden="true"
              />
            ) : state.unknownCount > 0 ? (
              <AlertTriangle
                className="size-4 shrink-0 text-[var(--status-limited)]"
                aria-hidden="true"
              />
            ) : state.failedBatches.length > 0 ? (
              <XCircle
                className="size-4 shrink-0 text-[var(--status-abnormal)]"
                aria-hidden="true"
              />
            ) : (
              <CheckCircle2
                className="size-4 shrink-0 text-[var(--status-normal)]"
                aria-hidden="true"
              />
            )}
            <span>{state.title}</span>
          </DialogTitle>
          <DialogDescription>
            {state.scopeLabel} · {statusHeading}
          </DialogDescription>
        </div>

        {/* 进度条 */}
        <div className="space-y-1.5">
          <div className="flex items-center justify-between text-[12px] text-[var(--muted-foreground)] num-tabular">
            <span>
              已尝试 {state.processed} / 共 {state.total} 条
            </span>
            <span>{pct}%</span>
          </div>
          <div
            role="progressbar"
            aria-label={state.title}
            aria-valuemin={0}
            aria-valuemax={state.total}
            aria-valuenow={state.processed}
            className="h-2 w-full overflow-hidden rounded-full bg-[var(--elevated)]"
          >
            <div
              className={cn(
                'h-full rounded-full transition-all duration-200',
                state.unknownCount > 0
                  ? 'bg-[var(--status-limited-bar)]'
                  : state.failedBatches.length > 0
                    ? 'bg-[var(--status-abnormal-bar)]'
                    : 'bg-[var(--primary)]',
              )}
              style={{ width: `${pct}%` }}
            />
          </div>
        </div>

        {/* 结构化统计栅格：严格区分已尝试、成功/跳过、明确失败批、未执行与结果未知 */}
        <dl
          aria-label="批处理执行结果统计"
          className="grid grid-cols-2 gap-2 sm:grid-cols-3"
        >
          <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
            <dt className="text-[11px] text-[var(--muted-foreground)]">
              已尝试
            </dt>
            <dd className="mt-0.5 text-[15px] font-semibold text-[var(--foreground)] num-tabular">
              {state.processed} 条
            </dd>
          </div>

          {state.kind === 'import' ? (
            <>
              <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
                <dt className="text-[11px] text-[var(--muted-foreground)]">
                  新增
                </dt>
                <dd className="mt-0.5 text-[15px] font-semibold text-[var(--status-normal)] num-tabular">
                  {state.added} 条
                </dd>
              </div>
              <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
                <dt className="text-[11px] text-[var(--muted-foreground)]">
                  跳过（已存在）
                </dt>
                <dd className="mt-0.5 text-[15px] font-semibold text-[var(--foreground)] num-tabular">
                  {state.skipped} 条
                </dd>
              </div>
            </>
          ) : (
            <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
              <dt className="text-[11px] text-[var(--muted-foreground)]">
                已删除
              </dt>
              <dd className="mt-0.5 text-[15px] font-semibold text-[var(--status-normal)] num-tabular">
                {state.removed} 条
              </dd>
            </div>
          )}

          <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
            <dt className="text-[11px] text-[var(--muted-foreground)]">
              明确失败批
            </dt>
            <dd
              className={cn(
                'mt-0.5 text-[15px] font-semibold num-tabular',
                state.failedBatches.length > 0
                  ? 'text-[var(--status-abnormal)]'
                  : 'text-[var(--foreground)]',
              )}
            >
              {state.failedBatches.length} 批
              {failedBatchItemsTotal > 0 ? `（${failedBatchItemsTotal} 条）` : ''}
            </dd>
          </div>

          <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
            <dt className="text-[11px] text-[var(--muted-foreground)]">
              未执行
            </dt>
            <dd className="mt-0.5 text-[15px] font-semibold text-[var(--foreground)] num-tabular">
              {state.unattempted} 条
            </dd>
          </div>

          <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2">
            <dt className="text-[11px] text-[var(--muted-foreground)]">
              结果未知
            </dt>
            <dd
              className={cn(
                'mt-0.5 text-[15px] font-semibold num-tabular',
                state.unknownCount > 0
                  ? 'text-[var(--status-limited)]'
                  : 'text-[var(--foreground)]',
              )}
            >
              {state.unknownCount} 条
            </dd>
          </div>
        </dl>

        {state.kind === 'import' && (state.refreshed > 0 || state.refreshDeferred) && (
          <p className="text-[12px] text-[var(--muted-foreground)]">
            已立即刷新 {state.refreshed} 条
            {state.refreshDeferred
              ? '；其余账号刷新已延后由后台按需补齐（不代表已刷新成功）。'
              : '。'}
          </p>
        )}

        {/* 结果未知强告警（绝不自动重放） */}
        {state.unknownCount > 0 && (
          <div
            role="alert"
            className="space-y-1 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3.5 py-2.5 text-[12px] text-[var(--foreground)]"
          >
            <p className="font-semibold text-[var(--status-limited)]">
              第 {state.unknownBatchIndex ?? '-'} 批（{state.unknownCount} 条）结果未知，已立即停止后续批次
            </p>
            <p className="leading-relaxed text-[var(--muted-foreground)]">
              {state.unknownMessage ??
                '请求超时或网络连接中断，服务端可能已部分或全部执行。请先刷新列表核验真实状态，严禁自动重放该批次。'}
            </p>
          </div>
        )}

        {/* 409 冲突提示 */}
        {hasConflict && (
          <div
            role="note"
            className="rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3.5 py-2 text-[12px] text-[var(--foreground)]"
          >
            存在 409 版本冲突，建议先刷新账号列表核对最新数据后再决定是否重试。
          </div>
        )}

        {/* 明确失败批明细 */}
        {state.failedBatches.length > 0 && (
          <div className="space-y-1.5">
            <div className="text-[12px] font-medium text-[var(--status-abnormal)]">
              明确失败批次明细（共 {state.failedBatches.length} 批，覆盖 {failedBatchItemsTotal} 条）
            </div>
            <ul className="console-scroll max-h-32 divide-y divide-[var(--border)] overflow-y-auto rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/40 text-[12px]">
              {state.failedBatches.map((entry) => (
                <li
                  key={`failed-batch-${entry.batchIndex}`}
                  className="px-3 py-2 text-[var(--foreground)]"
                >
                  <span className="font-medium num-tabular">
                    第 {entry.batchIndex} 批（{entry.itemCount} 条）：
                  </span>
                  <span className="text-[var(--muted-foreground)]">
                    {entry.reason}
                  </span>
                </li>
              ))}
            </ul>
          </div>
        )}

        {/* 服务端返回的行级脱敏错误 */}
        {state.itemErrors.length > 0 && (
          <div className="space-y-1">
            <div className="text-[12px] font-medium text-[var(--muted-foreground)]">
              服务端返回的条目提示（{state.itemErrors.length} 条）
            </div>
            <ul className="console-scroll max-h-24 list-disc space-y-1 overflow-y-auto rounded-xl border border-[var(--border)] bg-[var(--canvas)] py-2 pl-6 pr-3 text-[12px] text-[var(--muted-foreground)]">
              {state.itemErrors.slice(0, 20).map((msg, idx) => (
                <li key={`item-err-${idx}`}>{msg}</li>
              ))}
            </ul>
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] pt-3">
          <div className="text-[11.5px] text-[var(--muted-foreground)]">
            {state.running
              ? '收起窗口不会中断执行；停止将在当前批次完成后生效，不会撤销已写入项。'
              : '已写入的批次不可自动回滚，请以刷新后的账号列表为准。'}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {state.running ? (
              <>
                <Button variant="outline" size="sm" onClick={onMinimize}>
                  <Minimize2 className="size-3.5" aria-hidden="true" />
                  <span>收起</span>
                </Button>
                <Button
                  variant="destructive"
                  size="sm"
                  disabled={state.stopRequested}
                  onClick={onRequestStop}
                >
                  <Square className="size-3.5" aria-hidden="true" />
                  <span>{state.stopRequested ? '停止中…' : '停止'}</span>
                </Button>
              </>
            ) : (
              <>
                {onRefreshList && (
                  <Button variant="outline" size="sm" onClick={onRefreshList}>
                    刷新核验
                  </Button>
                )}
                {canRetryFailed && (
                  <Button
                    variant="subtle"
                    size="sm"
                    onClick={onRetryFailedBatches}
                  >
                    <RotateCcw className="size-3.5" aria-hidden="true" />
                    <span>重试失败批次（{state.failedBatches.length} 批）</span>
                  </Button>
                )}
                <Button variant="primary" size="sm" onClick={onClose}>
                  完成关闭
                </Button>
              </>
            )}
          </div>
        </div>
      </DialogContent>
    </Dialog>
  )
}

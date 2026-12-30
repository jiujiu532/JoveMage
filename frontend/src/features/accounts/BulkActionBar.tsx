import { useState } from 'react'
import {
  Ban,
  CheckCircle2,
  FolderInput,
  Info,
  Layers,
  Loader2,
  RefreshCw,
  RotateCcw,
  Trash2,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  AccountBatchUpdateAction,
  AccountGroupOption,
  AccountRecord,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { formatChannelLabel, formatRouteLineLabel } from '@/lib/formatters'
import { cn } from '@/lib/utils'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import { AccountStatusBadge } from '@/components/ui/status-badge'
import {
  UNGROUPED_OPTION_VALUE,
  resolveSafeMutationErrorMessage,
} from './accountFormUtils'

export interface BulkActionBarProps {
  inline: boolean
  selectedItems: readonly AccountRecord[]
  availableGroups?: readonly AccountGroupOption[]
  canManage?: boolean
  busy?: boolean
  scopeDialogOpen: boolean
  onScopeDialogOpenChange: (open: boolean) => void
  onClearSelection: () => void
  onMutated?: (options?: { clearSelection?: boolean }) => Promise<void> | void
}

function formatChannelRoute(item: AccountRecord): string {
  if (item.channel === 'chatgpt') {
    return `${formatChannelLabel(item.channel)} · ${formatRouteLineLabel(item.routeLine)}`
  }
  return formatChannelLabel(item.channel)
}

export function BulkActionBar({
  inline,
  selectedItems,
  availableGroups = [],
  canManage = false,
  busy = false,
  scopeDialogOpen,
  onScopeDialogOpenChange,
  onClearSelection,
  onMutated,
}: BulkActionBarProps) {
  const { dataSource } = useConsoleServices()
  const isRealMode = !__DEMO_MODE__ || dataSource.mode === 'real'

  const [pendingOp, setPendingOp] = useState<string | null>(null)
  const [groupMenuOpen, setGroupMenuOpen] = useState(false)
  const [confirmRefreshOpen, setConfirmRefreshOpen] = useState(false)
  const [confirmDeleteOpen, setConfirmDeleteOpen] = useState(false)

  if (selectedItems.length === 0) {
    return null
  }

  const selectedIds = selectedItems.map((item) => item.id)
  const isLocked = busy || pendingOp !== null

  const runBatchStatusAction = async (
    action: AccountBatchUpdateAction,
    status: string,
    label: string,
  ) => {
    if (
      isLocked ||
      selectedIds.length === 0 ||
      typeof dataSource.batchUpdateAccounts !== 'function'
    ) {
      return
    }
    setPendingOp(action)
    try {
      const res = await dataSource.batchUpdateAccounts({
        accountIds: selectedIds,
        action,
        status,
      })
      if (res.errors.length > 0) {
        toast.warning(
          `批量${label}完成：成功更新 ${res.updated} 条，返回 ${res.errors.length} 条提示`,
        )
      } else {
        toast.success(`批量${label}完成：已更新 ${res.updated} 条账号`)
      }
      await onMutated?.({ clearSelection: false })
    } catch (err) {
      toast.error(
        resolveSafeMutationErrorMessage(err, `批量${label}失败，请稍后重试。`),
      )
    } finally {
      setPendingOp(null)
    }
  }

  const runBindGroup = async (targetGroupId: string, groupLabel: string) => {
    if (
      isLocked ||
      selectedIds.length === 0 ||
      typeof dataSource.bindAccountsGroup !== 'function'
    ) {
      return
    }
    setGroupMenuOpen(false)
    setPendingOp('group')
    try {
      const normalized =
        targetGroupId === UNGROUPED_OPTION_VALUE ? '' : targetGroupId
      const res = await dataSource.bindAccountsGroup({
        accountIds: selectedIds,
        groupId: normalized,
      })
      const actionDesc = normalized ? `绑定至「${groupLabel}」` : '解绑为未分组'
      if (res.errors.length > 0) {
        toast.warning(
          `已${actionDesc}：更新 ${res.updated} 条，返回 ${res.errors.length} 条提示`,
        )
      } else {
        toast.success(`已${actionDesc}：共更新 ${res.updated} 条账号`)
      }
      await onMutated?.({ clearSelection: false })
    } catch (err) {
      toast.error(
        resolveSafeMutationErrorMessage(err, '绑定账号分组失败，请稍后重试。'),
      )
    } finally {
      setPendingOp(null)
    }
  }

  const runRefreshSelected = async () => {
    if (
      isLocked ||
      selectedIds.length === 0 ||
      typeof dataSource.refreshAccounts !== 'function'
    ) {
      return
    }
    setPendingOp('refresh')
    try {
      const res = await dataSource.refreshAccounts({
        accountIds: selectedIds,
      })
      setConfirmRefreshOpen(false)
      const summary = `更新 ${res.updated} · 跳过 ${res.skipped} · 冲突 ${res.conflict} · 失效 ${res.invalidated} · 临时错误 ${res.temporaryError}`
      if (res.invalidated > 0 || res.temporaryError > 0 || res.conflict > 0) {
        toast.warning(`已选账号凭据刷新完成（含异常）：${summary}`)
      } else {
        toast.success(`已选账号凭据刷新完成：${summary}`)
      }
      await onMutated?.({ clearSelection: false })
    } catch (err) {
      setConfirmRefreshOpen(false)
      toast.error(
        resolveSafeMutationErrorMessage(
          err,
          '批量刷新授权凭据失败，请稍后重试。',
        ),
      )
    } finally {
      setPendingOp(null)
    }
  }

  const runDeleteSelected = async () => {
    if (
      isLocked ||
      selectedIds.length === 0 ||
      typeof dataSource.deleteAccounts !== 'function'
    ) {
      return
    }
    setPendingOp('delete')
    try {
      const res = await dataSource.deleteAccounts({
        accountIds: selectedIds,
      })
      setConfirmDeleteOpen(false)
      toast.success(`已删除所选账号（实际移除 ${res.removed} 条）`)
      onClearSelection()
      await onMutated?.({ clearSelection: true })
    } catch (err) {
      setConfirmDeleteOpen(false)
      toast.error(
        resolveSafeMutationErrorMessage(err, '删除所选账号失败，请稍后重试。'),
      )
    } finally {
      setPendingOp(null)
    }
  }

  const namedGroups = availableGroups.filter(
    (g) => g.id !== UNGROUPED_OPTION_VALUE,
  )

  return (
    <>
      <div
        role="region"
        aria-label="本页批量选择栏"
        className={cn(
          'flex w-fit max-w-full flex-wrap items-center gap-1.5',
          !inline &&
            'absolute inset-x-0 bottom-2.5 z-10 mx-auto min-h-11 rounded-xl border border-[var(--border-strong)] bg-[var(--popover)]/95 px-2.5 py-1.5 shadow-[var(--shadow-md)] backdrop-blur-sm [@media(max-width:640px)]:sticky [@media(max-width:640px)]:mt-3',
        )}
      >
        <div className="flex items-center gap-2 pr-1 text-[12px] text-[var(--foreground)] num-tabular">
          <span
            className="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-md bg-[var(--primary-soft)] text-[var(--primary-text)]"
            aria-hidden="true"
          >
            <Layers className="h-3.5 w-3.5" />
          </span>
          <span>
            本页已选{' '}
            <strong className="font-semibold text-[var(--primary-text)]">
              {selectedItems.length}
            </strong>{' '}
            条
            <span className="sr-only">
              （仅作用于当前页，不含渠道或全池）
            </span>
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-1">
          {canManage && typeof dataSource.batchUpdateAccounts === 'function' && (
            <>
              <Button
                variant="outline"
                size="sm"
                disabled={isLocked}
                onClick={() =>
                  void runBatchStatusAction('enable', '正常', '启用')
                }
                className="h-7 px-2 text-[12px]"
              >
                {pendingOp === 'enable' ? (
                  <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                ) : (
                  <CheckCircle2 className="size-3.5" aria-hidden="true" />
                )}
                <span>启用</span>
              </Button>

              <Button
                variant="outline"
                size="sm"
                disabled={isLocked}
                onClick={() =>
                  void runBatchStatusAction('disable', '禁用', '禁用')
                }
                className="h-7 px-2 text-[12px]"
              >
                {pendingOp === 'disable' ? (
                  <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                ) : (
                  <Ban className="size-3.5" aria-hidden="true" />
                )}
                <span>禁用</span>
              </Button>

              <Button
                variant="outline"
                size="sm"
                disabled={isLocked}
                onClick={() =>
                  void runBatchStatusAction('reset', '正常', '重置')
                }
                className="h-7 px-2 text-[12px]"
              >
                {pendingOp === 'reset' ? (
                  <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                ) : (
                  <RotateCcw className="size-3.5" aria-hidden="true" />
                )}
                <span>重置</span>
              </Button>
            </>
          )}

          {canManage && typeof dataSource.bindAccountsGroup === 'function' && (
            <Popover open={groupMenuOpen} onOpenChange={setGroupMenuOpen}>
              <PopoverTrigger asChild>
                <Button
                  variant="outline"
                  size="sm"
                  disabled={isLocked}
                  aria-label="绑定分组"
                  className="h-7 px-2 text-[12px]"
                >
                  {pendingOp === 'group' ? (
                    <Loader2
                      className="size-3.5 animate-spin"
                      aria-hidden="true"
                    />
                  ) : (
                    <FolderInput className="size-3.5" aria-hidden="true" />
                  )}
                  <span>分组</span>
                </Button>
              </PopoverTrigger>
              <PopoverContent
                align="center"
                className="w-56 space-y-1 p-2"
                aria-label="选择绑定目标分组"
              >
                <div className="px-2 py-1 text-[11.5px] font-medium text-[var(--muted-foreground)]">
                  将当前页已选 {selectedItems.length} 条绑定至：
                </div>
                <div className="console-scroll max-h-52 space-y-0.5 overflow-y-auto">
                  {namedGroups.map((opt) => (
                    <button
                      key={opt.id}
                      type="button"
                      disabled={isLocked}
                      onClick={() => void runBindGroup(opt.id, opt.name)}
                      className="flex w-full items-center justify-between rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] cursor-pointer"
                    >
                      <span className="truncate">{opt.name}</span>
                    </button>
                  ))}
                  <div className="my-1 border-t border-[var(--border)]" />
                  <button
                    type="button"
                    disabled={isLocked}
                    onClick={() =>
                      void runBindGroup(UNGROUPED_OPTION_VALUE, '未分组')
                    }
                    className="flex w-full items-center rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--status-limited)] transition-colors hover:bg-[var(--elevated)] cursor-pointer"
                  >
                    取消分组（变为未分组）
                  </button>
                </div>
              </PopoverContent>
            </Popover>
          )}

          {canManage && typeof dataSource.refreshAccounts === 'function' && (
            <Button
              variant="outline"
              size="sm"
              disabled={isLocked}
              onClick={() => setConfirmRefreshOpen(true)}
              className="h-7 px-2 text-[12px]"
            >
              {pendingOp === 'refresh' ? (
                <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
              ) : (
                <RefreshCw className="size-3.5" aria-hidden="true" />
              )}
              <span>刷新凭据</span>
            </Button>
          )}

          {canManage && typeof dataSource.deleteAccounts === 'function' && (
            <Button
              variant="destructive"
              size="sm"
              disabled={isLocked}
              onClick={() => setConfirmDeleteOpen(true)}
              className="h-7 px-2 text-[12px]"
            >
              <Trash2 className="size-3.5" aria-hidden="true" />
              <span>删除所选</span>
            </Button>
          )}

          <Button
            variant="subtle"
            size="sm"
            disabled={isLocked}
            onClick={() => onScopeDialogOpenChange(true)}
            className="h-7 px-2 text-[12px]"
          >
            核对范围
          </Button>

          <Button
            variant="ghost"
            size="sm"
            disabled={isLocked}
            aria-label="取消选择"
            title="取消选择 (Esc)"
            className="h-7 gap-1.5 px-2"
            onClick={onClearSelection}
          >
            <X className="size-4" aria-hidden="true" />
            <kbd
              aria-hidden="true"
              className="rounded border border-[var(--border)] px-1 text-[11px] [@media(max-width:640px)]:hidden [@media(max-height:440px)]:hidden"
            >
              Esc
            </kbd>
          </Button>
        </div>
      </div>

      {/* 范围核对弹窗 */}
      <Dialog open={scopeDialogOpen} onOpenChange={onScopeDialogOpenChange}>
        <DialogContent side="center" className="space-y-4">
          <div className="pr-8">
            <DialogTitle>
              核对本页已选范围（{selectedItems.length} 条）
            </DialogTitle>
            <DialogDescription className="mt-1">
              {!__DEMO_MODE__ || isRealMode
                ? '以下列表仅包含当前页显式勾选的账号记录，绝不会扩大为同渠道其余页或全池范围。'
                : '以下列表仅包含当前页显式勾选的合成账号记录，绝不会扩大为同渠道其余页或全池范围。'}
            </DialogDescription>
          </div>

          <ul className="console-scroll max-h-60 divide-y divide-[var(--border)] overflow-y-auto rounded-xl border border-[var(--border)] bg-[var(--canvas)]">
            {selectedItems.map((item) => (
              <li
                key={item.id}
                className="flex items-center justify-between gap-3 px-3 py-2.5"
              >
                <div className="min-w-0 flex-1">
                  <div
                    className="truncate text-[13px] font-medium text-[var(--foreground)]"
                    title={item.identifier}
                  >
                    {item.identifier}
                  </div>
                  <div className="mt-0.5 flex flex-wrap items-center gap-2 text-[11px] text-[var(--muted-foreground)]">
                    <span className="font-mono-tech">{item.id}</span>
                    <span>·</span>
                    <span>{formatChannelRoute(item)}</span>
                  </div>
                </div>
                <AccountStatusBadge status={item.status} className="shrink-0" />
              </li>
            ))}
          </ul>

          {!canManage && (
            <div className="flex items-start gap-2 rounded-lg border border-[var(--border)] bg-[var(--elevated)] px-3 py-2.5 text-[12px] text-[var(--muted-foreground)]">
              <Info
                className="mt-0.5 h-4 w-4 shrink-0 text-[var(--primary-text)]"
                aria-hidden="true"
              />
              <span>
                {!__DEMO_MODE__ || isRealMode
                  ? '当前数据源仅提供只读范围核对，未启用批量启停、分组绑定或删除等写操作能力。'
                  : 'F0 样板仅验证本页选择语义与范围边界，批量停用、解除冷却与探活等写操作将在 F2 正式阶段接入。'}
              </span>
            </div>
          )}

          <div className="flex items-center justify-end gap-2">
            <Button
              variant="outline"
              size="sm"
              onClick={() => {
                onScopeDialogOpenChange(false)
                onClearSelection()
              }}
            >
              取消选择
            </Button>
            <Button
              variant="primary"
              size="sm"
              onClick={() => onScopeDialogOpenChange(false)}
            >
              {!__DEMO_MODE__ || isRealMode ? '关闭' : '关闭预览'}
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      {/* 底栏已选刷新授权凭据确认 */}
      {canManage && (
        <>
          <ConfirmActionDialog
            open={confirmRefreshOpen}
            onOpenChange={setConfirmRefreshOpen}
            title="确认刷新当前页已选账号授权凭据"
            description="仅对当前页已勾选的账号发起 OAuth / 会话续期，不会扩大到其他页、同渠道或全池。"
            summaryItems={[
              { label: '作用范围', value: '仅当前页已勾选' },
              { label: '目标账号数', value: `${selectedItems.length} 条` },
            ]}
            confirmLabel="确认刷新凭据"
            submitting={pendingOp === 'refresh'}
            onConfirm={runRefreshSelected}
          />

          <ConfirmActionDialog
            open={confirmDeleteOpen}
            onOpenChange={setConfirmDeleteOpen}
            title="确认删除当前页已选账号"
            description="本次删除仅移除当前页已勾选的账号，直接一次性提交且不可撤销。"
            summaryItems={[
              { label: '作用范围', value: '仅当前页已勾选' },
              {
                label: '待删除数量',
                value: `${selectedItems.length} 条`,
                tone: 'danger',
              },
            ]}
            warningNote="删除后账号及其凭据将立即移除，不可自动恢复。"
            confirmVariant="destructive"
            confirmLabel="确认删除所选"
            submitting={pendingOp === 'delete'}
            onConfirm={runDeleteSelected}
          />
        </>
      )}
    </>
  )
}

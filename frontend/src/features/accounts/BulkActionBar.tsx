import { useMemo, useState } from 'react'
import {
  Ban,
  CheckCircle2,
  FolderInput,
  Loader2,
  MoreHorizontal,
  RefreshCw,
  RotateCcw,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  AccountBatchUpdateAction,
  AccountGroupOption,
  AccountRecord,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import {
  BulkActionDock,
  type BulkDockAction,
} from '@/components/console/BulkActionDock'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  UNGROUPED_OPTION_VALUE,
  resolveSafeMutationErrorMessage,
} from './accountFormUtils'

export interface BulkActionBarProps {
  selectedItems: readonly AccountRecord[]
  availableGroups?: readonly AccountGroupOption[]
  canManage?: boolean
  busy?: boolean
  onClearSelection: () => void
  onMutated?: (options?: { clearSelection?: boolean }) => Promise<void> | void
}

/**
 * 账号台账批量浮栏：
 * 直接复用 DawmUI v4.4 `BulkActionDock`（44px fixed 居中微磨砂浮岛、22×22 实色计数块、
 * 精炼正向动词 + 1px 竖线隔离危险删除 + × [Esc]），将分组选择与低频动作（重置 / 刷新凭据）
 * 收纳至轻弹窗，彻底淘汰旧版 7 按钮方块堆叠条与橙底「核对范围」废钮。
 */
export function BulkActionBar({
  selectedItems,
  availableGroups = [],
  canManage = false,
  busy = false,
  onClearSelection,
  onMutated,
}: BulkActionBarProps) {
  const { dataSource } = useConsoleServices()

  const [pendingOp, setPendingOp] = useState<string | null>(null)
  const [groupDialogOpen, setGroupDialogOpen] = useState(false)
  const [moreDialogOpen, setMoreDialogOpen] = useState(false)
  const [confirmRefreshOpen, setConfirmRefreshOpen] = useState(false)
  const [confirmDeleteOpen, setConfirmDeleteOpen] = useState(false)

  const selectedIds = useMemo(
    () => selectedItems.map((item) => item.id),
    [selectedItems],
  )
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
          `已${label} ${res.updated} 条账号，返回 ${res.errors.length} 条提示`,
        )
      } else {
        toast.success(`已${label} ${res.updated} 条账号`)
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
    setGroupDialogOpen(false)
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

  if (selectedItems.length === 0) {
    return null
  }

  const hasBatchUpdate =
    canManage && typeof dataSource.batchUpdateAccounts === 'function'
  const hasBindGroup =
    canManage && typeof dataSource.bindAccountsGroup === 'function'
  const hasRefresh =
    canManage && typeof dataSource.refreshAccounts === 'function'
  const hasDelete =
    canManage && typeof dataSource.deleteAccounts === 'function'
  const hasMoreOps = hasBatchUpdate || hasRefresh

  const dockActions: BulkDockAction[] = []
  if (hasBatchUpdate) {
    dockActions.push(
      {
        key: 'enable',
        label: '启用',
        icon:
          pendingOp === 'enable' ? (
            <Loader2 className="size-3.5 animate-spin" strokeWidth={1.75} />
          ) : (
            <CheckCircle2 className="size-3.5" strokeWidth={1.75} />
          ),
        disabled: isLocked,
        onClick: () => void runBatchStatusAction('enable', '正常', '启用'),
      },
      {
        key: 'disable',
        label: '禁用',
        icon:
          pendingOp === 'disable' ? (
            <Loader2 className="size-3.5 animate-spin" strokeWidth={1.75} />
          ) : (
            <Ban className="size-3.5" strokeWidth={1.75} />
          ),
        disabled: isLocked,
        onClick: () => void runBatchStatusAction('disable', '禁用', '禁用'),
      },
    )
  }
  if (hasBindGroup) {
    dockActions.push({
      key: 'group',
      label: '分组',
      icon:
        pendingOp === 'group' ? (
          <Loader2 className="size-3.5 animate-spin" strokeWidth={1.75} />
        ) : (
          <FolderInput className="size-3.5" strokeWidth={1.75} />
        ),
      disabled: isLocked,
      onClick: () => setGroupDialogOpen(true),
    })
  }
  if (hasMoreOps) {
    dockActions.push({
      key: 'more',
      label: '更多',
      icon:
        pendingOp === 'reset' || pendingOp === 'refresh' ? (
          <Loader2 className="size-3.5 animate-spin" strokeWidth={1.75} />
        ) : (
          <MoreHorizontal className="size-3.5" strokeWidth={1.75} />
        ),
      disabled: isLocked,
      onClick: () => setMoreDialogOpen(true),
    })
  }
  if (hasDelete) {
    dockActions.push({
      key: 'delete',
      label: '删除',
      icon: <Trash2 className="size-3.5" strokeWidth={1.75} />,
      danger: true,
      disabled: isLocked,
      onClick: () => setConfirmDeleteOpen(true),
    })
  }

  const namedGroups = availableGroups.filter(
    (g) => g.id !== UNGROUPED_OPTION_VALUE,
  )

  return (
    <>
      <BulkActionDock
        count={selectedItems.length}
        countLabel={`本页已选 ${selectedItems.length} 条（仅作用于当前页，不含渠道或全池）`}
        clearLabel="取消选择"
        ariaLabel="本页批量选择栏"
        onClear={onClearSelection}
        actions={dockActions}
      />

      {/* 绑定目标分组轻弹窗 */}
      {hasBindGroup && (
        <Dialog open={groupDialogOpen} onOpenChange={setGroupDialogOpen}>
          <DialogContent side="center" className="w-[min(400px,calc(100vw-24px))] space-y-3.5">
            <div className="pr-8">
              <DialogTitle>绑定账号分组</DialogTitle>
              <DialogDescription className="mt-1">
                将当前页已选 {selectedItems.length} 条账号归入指定分组或解除分组。
              </DialogDescription>
            </div>

            <div className="console-scroll max-h-60 space-y-1 overflow-y-auto">
              {namedGroups.length === 0 ? (
                <p className="py-3 text-center text-[12.5px] text-[var(--muted-foreground)]">
                  暂无自定义分组，可先在「更多 → 分组管理」中创建。
                </p>
              ) : (
                namedGroups.map((opt) => (
                  <button
                    key={opt.id}
                    type="button"
                    disabled={isLocked}
                    onClick={() => void runBindGroup(opt.id, opt.name)}
                    className="flex w-full cursor-pointer items-center justify-between rounded-lg border border-transparent px-3 py-2 text-left text-[13px] text-[var(--foreground)] transition-colors hover:border-[var(--border)] hover:bg-[var(--elevated)] disabled:opacity-50"
                  >
                    <span className="truncate font-medium">{opt.name}</span>
                  </button>
                ))
              )}

              <div className="my-1.5 border-t border-[var(--border)]" />
              <button
                type="button"
                disabled={isLocked}
                onClick={() =>
                  void runBindGroup(UNGROUPED_OPTION_VALUE, '未分组')
                }
                className="flex w-full cursor-pointer items-center rounded-lg px-3 py-2 text-left text-[12.5px] text-[var(--status-limited)] transition-colors hover:bg-[var(--elevated)] disabled:opacity-50"
              >
                取消分组（变为未分组）
              </button>
            </div>

            <div className="flex justify-end border-t border-[var(--border)] pt-3">
              <Button
                variant="outline"
                size="sm"
                onClick={() => setGroupDialogOpen(false)}
              >
                取消
              </Button>
            </div>
          </DialogContent>
        </Dialog>
      )}

      {/* 低频批量操作轻弹窗（重置状态 / 刷新凭据） */}
      {hasMoreOps && (
        <Dialog open={moreDialogOpen} onOpenChange={setMoreDialogOpen}>
          <DialogContent side="center" className="w-[min(420px,calc(100vw-24px))] space-y-3.5">
            <div className="pr-8">
              <DialogTitle>更多批量操作（已选 {selectedItems.length} 条）</DialogTitle>
              <DialogDescription className="mt-1">
                仅作用于当前页已勾选账号，不会扩大到同渠道其他页或全池。
              </DialogDescription>
            </div>

            <div className="space-y-2">
              {hasBatchUpdate && (
                <button
                  type="button"
                  disabled={isLocked}
                  onClick={() => {
                    setMoreDialogOpen(false)
                    void runBatchStatusAction('reset', '正常', '重置')
                  }}
                  className="flex w-full cursor-pointer items-start gap-3 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3.5 py-2.5 text-left transition-colors hover:border-[var(--border-strong)] hover:bg-[var(--elevated)]/60 disabled:opacity-50"
                >
                  <RotateCcw
                    className="mt-0.5 size-4 shrink-0 text-[var(--muted-foreground)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <div className="min-w-0 space-y-0.5">
                    <div className="text-[13px] font-medium text-[var(--foreground)]">
                      重置状态
                    </div>
                    <div className="text-[12px] text-[var(--muted-foreground)]">
                      将所选账号状态重置为正常，清除限流或异常标记
                    </div>
                  </div>
                </button>
              )}

              {hasRefresh && (
                <button
                  type="button"
                  disabled={isLocked}
                  onClick={() => {
                    setMoreDialogOpen(false)
                    setConfirmRefreshOpen(true)
                  }}
                  className="flex w-full cursor-pointer items-start gap-3 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3.5 py-2.5 text-left transition-colors hover:border-[var(--border-strong)] hover:bg-[var(--elevated)]/60 disabled:opacity-50"
                >
                  <RefreshCw
                    className="mt-0.5 size-4 shrink-0 text-[var(--primary-text)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <div className="min-w-0 space-y-0.5">
                    <div className="text-[13px] font-medium text-[var(--foreground)]">
                      刷新凭据
                    </div>
                    <div className="text-[12px] text-[var(--muted-foreground)]">
                      对所选账号发起 OAuth / 会话续期（需二次确认）
                    </div>
                  </div>
                </button>
              )}
            </div>

            <div className="flex justify-end border-t border-[var(--border)] pt-3">
              <Button
                variant="outline"
                size="sm"
                onClick={() => setMoreDialogOpen(false)}
              >
                取消
              </Button>
            </div>
          </DialogContent>
        </Dialog>
      )}

      {/* 底栏已选刷新授权凭据与删除二次确认 */}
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

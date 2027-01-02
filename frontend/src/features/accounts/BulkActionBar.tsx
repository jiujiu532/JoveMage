import { useMemo, useState } from 'react'
import {
  Activity,
  Ban,
  CheckCircle2,
  FolderInput,
  Loader2,
  RefreshCw,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  AccountBatchUpdateAction,
  AccountGroupOption,
  AccountJobAction,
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
  /** C02 Scope 2（ids）统一批量作业入口：启用时六项动作全部直走预览 → 确认 → 并行提交 */
  onRequestJobAction?: (
    action: AccountJobAction,
    selectedItems: readonly AccountRecord[],
  ) => void
  onClearSelection: () => void
  onMutated?: (options?: { clearSelection?: boolean }) => Promise<void> | void
}

/**
 * 账号台账 Scope 2（当前页已勾选）浮岛批量栏（C02 · A05）：
 * - 直接平铺露出全部六项动作，固定顺序：更新额度 · 刷新凭据 · 启用 · 禁用 · 分组 · 删除；
 * - 彻底移除隐藏「更多」二级弹窗；窄屏支持自适应换行或横向滚动，绝不隐藏任何动作；
 * - 优先接入 C02 统一并行作业流（preview -> confirm -> submit），仅在旧数据源未装配时保留同步回退。
 */
export function BulkActionBar({
  selectedItems,
  availableGroups = [],
  canManage = false,
  busy = false,
  onRequestJobAction,
  onClearSelection,
  onMutated,
}: BulkActionBarProps) {
  const { dataSource } = useConsoleServices()

  const [pendingOp, setPendingOp] = useState<string | null>(null)
  const [groupDialogOpen, setGroupDialogOpen] = useState(false)
  const [confirmRefreshOpen, setConfirmRefreshOpen] = useState(false)
  const [confirmDeleteOpen, setConfirmDeleteOpen] = useState(false)

  const selectedIds = useMemo(
    () => selectedItems.map((item) => item.id),
    [selectedItems],
  )
  const isLocked = busy || pendingOp !== null

  const runLegacyBatchStatusAction = async (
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

  const runLegacyBindGroup = async (
    targetGroupId: string,
    groupLabel: string,
  ) => {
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

  const runLegacyRefreshSelected = async () => {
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

  const runLegacyDeleteSelected = async () => {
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

  const useJobFlow = Boolean(canManage && onRequestJobAction)
  const hasBatchUpdate =
    canManage && typeof dataSource.batchUpdateAccounts === 'function'
  const hasBindGroup =
    canManage && typeof dataSource.bindAccountsGroup === 'function'
  const hasRefresh =
    canManage && typeof dataSource.refreshAccounts === 'function'
  const hasDelete =
    canManage && typeof dataSource.deleteAccounts === 'function'

  // 严格固定顺序：更新额度 · 刷新凭据 · 启用 · 禁用 · 分组 · 删除（无隐藏「更多」）
  const dockActions: BulkDockAction[] = []

  if (useJobFlow && onRequestJobAction) {
    dockActions.push(
      {
        key: 'probe',
        label: '更新额度',
        icon: <Activity className="size-3.5" strokeWidth={1.75} />,
        disabled: isLocked,
        onClick: () => onRequestJobAction('probe', selectedItems),
      },
      {
        key: 'refresh',
        label: '刷新凭据',
        icon: <RefreshCw className="size-3.5" strokeWidth={1.75} />,
        disabled: isLocked,
        onClick: () => onRequestJobAction('refresh', selectedItems),
      },
      {
        key: 'enable',
        label: '启用',
        icon: <CheckCircle2 className="size-3.5" strokeWidth={1.75} />,
        disabled: isLocked,
        onClick: () => onRequestJobAction('enable', selectedItems),
      },
      {
        key: 'disable',
        label: '禁用',
        icon: <Ban className="size-3.5" strokeWidth={1.75} />,
        disabled: isLocked,
        onClick: () => onRequestJobAction('disable', selectedItems),
      },
      {
        key: 'group',
        label: '分组',
        icon: <FolderInput className="size-3.5" strokeWidth={1.75} />,
        disabled: isLocked,
        onClick: () => onRequestJobAction('group', selectedItems),
      },
      {
        key: 'delete',
        label: '删除',
        icon: <Trash2 className="size-3.5" strokeWidth={1.75} />,
        danger: true,
        disabled: isLocked,
        onClick: () => onRequestJobAction('delete', selectedItems),
      },
    )
  } else {
    // 兼容同步旧数据源回退：同样平铺直露可用动作，绝不隐藏进「更多」
    if (hasRefresh) {
      dockActions.push({
        key: 'refresh',
        label: '刷新凭据',
        icon:
          pendingOp === 'refresh' ? (
            <Loader2 className="size-3.5 animate-spin" strokeWidth={1.75} />
          ) : (
            <RefreshCw className="size-3.5" strokeWidth={1.75} />
          ),
        disabled: isLocked,
        onClick: () => setConfirmRefreshOpen(true),
      })
    }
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
          onClick: () =>
            void runLegacyBatchStatusAction('enable', '正常', '启用'),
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
          onClick: () =>
            void runLegacyBatchStatusAction('disable', '禁用', '禁用'),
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
        className="max-md:flex-wrap max-md:justify-center max-md:py-1.5 md:flex-nowrap md:overflow-x-auto"
      />

      {/* 兼容旧同步数据源的分组绑定轻弹窗 */}
      {!useJobFlow && hasBindGroup && (
        <Dialog open={groupDialogOpen} onOpenChange={setGroupDialogOpen}>
          <DialogContent
            side="center"
            className="w-[min(400px,calc(100vw-24px))] space-y-3.5"
          >
            <div className="pr-8">
              <DialogTitle>绑定账号分组</DialogTitle>
              <DialogDescription className="mt-1">
                将当前页已选 {selectedItems.length}{' '}
                条账号归入指定分组或解除分组。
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
                    onClick={() => void runLegacyBindGroup(opt.id, opt.name)}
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
                  void runLegacyBindGroup(UNGROUPED_OPTION_VALUE, '未分组')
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

      {/* 兼容旧同步数据源的刷新与删除确认弹窗 */}
      {!useJobFlow && canManage && (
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
            onConfirm={runLegacyRefreshSelected}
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
            onConfirm={runLegacyDeleteSelected}
          />
        </>
      )}
    </>
  )
}

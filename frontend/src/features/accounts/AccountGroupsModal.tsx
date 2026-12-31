import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  FolderPlus,
  Loader2,
  Pencil,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import type { AccountGroupDetail } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { EmptyState } from '@/components/console/EmptyState'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import {
  createAccountGroupId,
  formatProxyDisplayLabel,
  normalizeAccountGroupName,
  parseProxyConfig,
  resolveSafeMutationErrorMessage,
  serializeProxyConfig,
  type AccountProxyMode,
} from './accountFormUtils'

export interface AccountGroupsModalProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  onGroupsChanged: (deletedGroupId?: string) => Promise<void> | void
}

function AccountGroupsModalBody({
  onClose,
  onGroupsChanged,
}: {
  onClose: () => void
  onGroupsChanged: (deletedGroupId?: string) => Promise<void> | void
}) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const queryClient = useQueryClient()

  const catalogQuery = useQuery({
    queryKey: ['account-groups-catalog', session.sessionEpoch],
    queryFn: ({ signal }) => {
      if (!dataSource.getAccountGroupsCatalog) {
        return Promise.resolve({ groups: [], proxyGroups: [] })
      }
      return dataSource.getAccountGroupsCatalog(signal)
    },
    enabled:
      session.authenticated &&
      typeof dataSource.getAccountGroupsCatalog === 'function',
    staleTime: 10_000,
    retry: false,
    refetchOnWindowFocus: false,
  })

  const groups = catalogQuery.data?.groups ?? []
  const proxyGroups = catalogQuery.data?.proxyGroups ?? []

  const [editingGroupId, setEditingGroupId] = useState<string>('')
  const [name, setName] = useState<string>('')
  const [enabled, setEnabled] = useState<boolean>(true)
  const [proxyMode, setProxyMode] = useState<AccountProxyMode>('global')
  const [proxyGroupId, setProxyGroupId] = useState<string>('')
  const [customProxy, setCustomProxy] = useState<string>('')
  const [proxyTouched, setProxyTouched] = useState<boolean>(false)
  const [originalProxyMasked, setOriginalProxyMasked] = useState<boolean>(false)
  const [notes, setNotes] = useState<string>('')

  const [saving, setSaving] = useState<boolean>(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [deletingTarget, setDeletingTarget] =
    useState<AccountGroupDetail | null>(null)

  const resetForm = () => {
    setEditingGroupId('')
    setName('')
    setEnabled(true)
    setProxyMode('global')
    setProxyGroupId('')
    setCustomProxy('')
    setProxyTouched(false)
    setOriginalProxyMasked(false)
    setNotes('')
    setFormError(null)
  }

  const startEditGroup = (group: AccountGroupDetail) => {
    const parsedProxy = parseProxyConfig(group.proxy, group.proxyGroupId)
    setEditingGroupId(group.id)
    setName(group.name || group.id)
    setEnabled(group.enabled)
    setProxyMode(parsedProxy.mode)
    setProxyGroupId(parsedProxy.proxyGroupId)
    setCustomProxy(parsedProxy.isMasked ? '' : parsedProxy.customProxy)
    setOriginalProxyMasked(parsedProxy.isMasked)
    setProxyTouched(false)
    setNotes(group.notes || '')
    setFormError(null)
  }

  const handleSave = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (saving) return
    setFormError(null)

    if (typeof dataSource.saveAccountGroup !== 'function') {
      setFormError('当前数据源不支持保存账号分组。')
      return
    }

    const trimmedName = name.trim()
    if (!trimmedName) {
      setFormError('请填写分组名称。')
      return
    }

    const isEditing = Boolean(editingGroupId)
    const targetId = isEditing
      ? editingGroupId
      : createAccountGroupId(trimmedName)
    const normalizedName = normalizeAccountGroupName(trimmedName)
    const duplicated = groups.some(
      (g) =>
        g.id !== targetId &&
        normalizeAccountGroupName(g.name || g.id) === normalizedName,
    )
    if (duplicated) {
      setFormError('分组名称已存在（忽略首尾及多余空白和大小写），请使用其他名称。')
      return
    }

    let serializedProxy: { proxy: string; proxyGroupId: string }
    const keepMasked = isEditing && originalProxyMasked && !proxyTouched
    if (!keepMasked) {
      const checked = serializeProxyConfig(proxyMode, proxyGroupId, customProxy)
      if (checked.error) {
        setFormError(checked.error)
        return
      }
      serializedProxy = checked
    } else {
      const existing = groups.find((g) => g.id === editingGroupId)
      serializedProxy = {
        proxy: existing?.proxy ?? '',
        proxyGroupId: existing?.proxyGroupId ?? '',
      }
    }

    setSaving(true)
    try {
      const result = await dataSource.saveAccountGroup({
        id: targetId,
        name: trimmedName,
        proxy: serializedProxy.proxy,
        proxyGroupId: serializedProxy.proxyGroupId,
        enabled,
        notes: notes.trim(),
        createOnly: !isEditing,
      })
      queryClient.setQueryData(
        ['account-groups-catalog', session.sessionEpoch],
        {
          groups: result.groups,
          proxyGroups: result.proxyGroups,
          generation: result.generation,
        },
      )
      toast.success(isEditing ? '账号分组已更新' : '账号分组已创建')
      resetForm()
      await onGroupsChanged()
    } catch (err) {
      setFormError(
        resolveSafeMutationErrorMessage(
          err,
          isEditing ? '更新账号分组失败，请重试。' : '创建账号分组失败，请重试。',
        ),
      )
    } finally {
      setSaving(false)
    }
  }

  const handleConfirmDeleteGroup = async () => {
    if (!deletingTarget || typeof dataSource.deleteAccountGroup !== 'function') {
      return
    }
    const targetId = deletingTarget.id
    try {
      const result = await dataSource.deleteAccountGroup(targetId)
      queryClient.setQueryData(
        ['account-groups-catalog', session.sessionEpoch],
        {
          groups: result.groups,
          proxyGroups: result.proxyGroups,
          generation: result.generation,
        },
      )
      if (editingGroupId === targetId) {
        resetForm()
      }
      setDeletingTarget(null)
      toast.success('账号分组已删除（原成员账号已转为未分组）')
      await onGroupsChanged(targetId)
    } catch (err) {
      setFormError(
        resolveSafeMutationErrorMessage(err, '删除账号分组失败，请稍后重试。'),
      )
      setDeletingTarget(null)
    }
  }

  return (
    <>
      <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
        <DialogTitle>账号分组管理</DialogTitle>
        <DialogDescription className="mt-1">
          管理账号分组名称、启停状态与默认出口代理绑定；删除分组仅解散归属关系，绝不删除账号。
        </DialogDescription>
      </div>

      <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
        {formError && (
          <div
            role="alert"
            className="flex items-start gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2.5 text-[12px] text-[var(--foreground)]"
          >
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>{formError}</span>
          </div>
        )}

        {/* 新建 / 编辑分组表单 */}
        <form
          onSubmit={(event) => void handleSave(event)}
          aria-label="保存账号分组表单"
          className="space-y-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)] p-3.5"
        >
          <div className="flex items-center justify-between gap-2">
            <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
              {editingGroupId ? `编辑分组（ID: ${editingGroupId}）` : '新建账号分组'}
            </h3>
            {editingGroupId && (
              <Button variant="ghost" size="sm" onClick={resetForm}>
                取消编辑
              </Button>
            )}
          </div>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div className="space-y-1">
              <label
                htmlFor="group-form-name"
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                分组名称（必填）
              </label>
              <Input
                id="group-form-name"
                value={name}
                placeholder="例如：生产主力组"
                onChange={(event) => setName(event.target.value)}
              />
            </div>

            <div className="space-y-1">
              <label
                htmlFor="group-form-proxy-mode"
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                分组出口代理模式
              </label>
              <Select
                value={proxyMode}
                onValueChange={(value) => {
                  setProxyMode(value as AccountProxyMode)
                  setProxyTouched(true)
                }}
              >
                <SelectTrigger
                  id="group-form-proxy-mode"
                  aria-label="分组代理模式"
                  className="w-full"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="global">继承全局默认代理</SelectItem>
                  <SelectItem value="direct">显式直连</SelectItem>
                  <SelectItem value="group">绑定代理组</SelectItem>
                  <SelectItem value="custom">自定义代理地址</SelectItem>
                </SelectContent>
              </Select>
            </div>
          </div>

          {proxyMode === 'group' && (
            <div className="space-y-1">
              <label
                htmlFor="group-form-proxy-group"
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                选择绑定代理组
              </label>
              <Select
                value={proxyGroupId || '__none__'}
                onValueChange={(value) => {
                  setProxyGroupId(value === '__none__' ? '' : value)
                  setProxyTouched(true)
                }}
              >
                <SelectTrigger
                  id="group-form-proxy-group"
                  aria-label="选择分组代理组"
                  className="w-full"
                >
                  <SelectValue placeholder="请选择代理组" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="__none__">请选择代理组</SelectItem>
                  {proxyGroups.map((pg) => (
                    <SelectItem key={pg.id} value={pg.id}>
                      {pg.enabled ? pg.name : `停用 · ${pg.name}`}（{pg.memberCount} 节点）
                    </SelectItem>
                  ))}
                  {proxyGroupId &&
                    !proxyGroups.some((pg) => pg.id === proxyGroupId) && (
                      <SelectItem value={proxyGroupId}>
                        {proxyGroupId}
                      </SelectItem>
                    )}
                </SelectContent>
              </Select>
            </div>
          )}

          {proxyMode === 'custom' && (
            <div className="space-y-1">
              <label
                htmlFor="group-form-custom-proxy"
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                自定义代理地址
              </label>
              <Input
                id="group-form-custom-proxy"
                value={customProxy}
                autoComplete="off"
                spellCheck={false}
                placeholder={
                  editingGroupId && originalProxyMasked && !proxyTouched
                    ? '留空保留原已脱敏代理；或输入完整新地址替换'
                    : 'http://127.0.0.1:7890 或 socks5h://127.0.0.1:1080'
                }
                onChange={(event) => {
                  setCustomProxy(event.target.value)
                  setProxyTouched(true)
                }}
              />
            </div>
          )}

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-[1fr_auto] sm:items-end">
            <div className="space-y-1">
              <label
                htmlFor="group-form-notes"
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                备注（可选）
              </label>
              <Input
                id="group-form-notes"
                value={notes}
                placeholder="分组用途说明"
                onChange={(event) => setNotes(event.target.value)}
              />
            </div>

            <div className="inline-flex h-9 items-center gap-2.5 rounded-lg border border-[var(--border)] bg-[var(--card)] px-3 text-[12.5px] text-[var(--foreground)]">
              <StretchSwitch
                id="group-form-enabled"
                size="sm"
                checked={enabled}
                aria-label="启用该分组"
                onCheckedChange={setEnabled}
              />
              <label
                htmlFor="group-form-enabled"
                className="cursor-pointer select-none"
              >
                {enabled ? '启用分组' : '停用分组'}
              </label>
            </div>
          </div>

          <div className="flex justify-end">
            <Button
              type="submit"
              variant="primary"
              size="sm"
              disabled={saving}
              aria-busy={saving}
            >
              {saving ? (
                <Loader2 className="size-3.5 animate-spin" strokeWidth={1.75} aria-hidden="true" />
              ) : (
                <FolderPlus className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
              )}
              <span>
                {saving
                  ? '保存中…'
                  : editingGroupId
                    ? '保存分组修改'
                    : '新建分组'}
              </span>
            </Button>
          </div>
        </form>

        {/* 现有分组列表 */}
        <section aria-label="已有账号分组列表" className="space-y-2">
          <div className="flex items-center justify-between">
            <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
              已有分组（{groups.length}）
            </h3>
            {catalogQuery.isFetching && (
              <span className="text-[11.5px] text-[var(--muted-foreground)]">
                同步中…
              </span>
            )}
          </div>

          {catalogQuery.isError ? (
            <div
              role="alert"
              className="flex items-center justify-between gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2.5 text-[12px]"
            >
              <span>分组目录读取失败，请重试。</span>
              <Button
                variant="outline"
                size="sm"
                onClick={() => void catalogQuery.refetch()}
              >
                重试
              </Button>
            </div>
          ) : groups.length === 0 ? (
            <EmptyState
              variant="quiet"
              tone="neutral"
              title="暂无自定义账号分组"
              description="可在上方表单新建分组并绑定默认出口代理。"
            />
          ) : (
            <ul className="divide-y divide-[var(--border)] rounded-xl border border-[var(--border)] bg-[var(--canvas)]">
              {groups.map((group) => (
                <li
                  key={group.id}
                  className="flex flex-col gap-2 px-3.5 py-2.5 sm:flex-row sm:items-center sm:justify-between"
                >
                  <div className="min-w-0 flex-1 space-y-0.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-medium text-[var(--foreground)]">
                        {group.name}
                      </span>
                      <span className="font-mono-tech text-[11px] text-[var(--muted-foreground)]">
                        {group.id}
                      </span>
                      {!group.enabled && (
                        <span className="rounded bg-[var(--status-disabled-bg)] px-1.5 py-0.5 text-[11px] text-[var(--status-disabled)]">
                          已停用
                        </span>
                      )}
                      <span className="rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] text-[var(--muted-foreground)] num-tabular">
                        {group.accountCount} 个账号
                      </span>
                    </div>
                    <div className="text-[11.5px] text-[var(--muted-foreground)]">
                      出口：
                      {formatProxyDisplayLabel(
                        group.proxy ||
                          (group.proxyGroupId
                            ? `group:${group.proxyGroupId}`
                            : ''),
                        proxyGroups,
                      )}
                      {group.notes ? ` · ${group.notes}` : ''}
                    </div>
                  </div>

                  <div className="flex shrink-0 items-center gap-1.5">
                    <Button
                      variant="outline"
                      size="sm"
                      aria-label={`编辑分组 ${group.name}`}
                      onClick={() => startEditGroup(group)}
                    >
                      <Pencil className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                      <span>编辑</span>
                    </Button>
                    <Button
                      variant="danger-ghost"
                      size="sm"
                      aria-label={`删除分组 ${group.name}`}
                      onClick={() => setDeletingTarget(group)}
                    >
                      <Trash2 className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                      <span>删除</span>
                    </Button>
                  </div>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>

      <div className="flex items-center justify-end border-t border-[var(--border)] px-5 py-3">
        <Button variant="outline" size="sm" onClick={onClose}>
          关闭
        </Button>
      </div>

      <ConfirmActionDialog
        open={Boolean(deletingTarget)}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) setDeletingTarget(null)
        }}
        title="确认删除账号分组"
        description={
          deletingTarget
            ? `即将删除分组「${deletingTarget.name}」。`
            : undefined
        }
        summaryItems={
          deletingTarget
            ? [
                { label: '目标分组', value: deletingTarget.name },
                {
                  label: '受影响账号数',
                  value: `${deletingTarget.accountCount} 个`,
                  tone: deletingTarget.accountCount > 0 ? 'warning' : 'default',
                },
                {
                  label: '账号处理方式',
                  value: '仅解散分组，保留账号变为未分组',
                },
              ]
            : []
        }
        warningNote="删除分组仅解散归属关系，绝不会删除任何账号及其凭据；受影响成员将自动变为未分组。"
        confirmVariant="destructive"
        confirmLabel="确认解散分组"
        onConfirm={handleConfirmDeleteGroup}
      />
    </>
  )
}

export function AccountGroupsModal({
  open,
  onOpenChange,
  onGroupsChanged,
}: AccountGroupsModalProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        side="center"
        className="flex max-h-[88dvh] w-[min(640px,calc(100vw-24px))] flex-col p-0"
      >
        {open ? (
          <AccountGroupsModalBody
            onClose={() => onOpenChange(false)}
            onGroupsChanged={onGroupsChanged}
          />
        ) : null}
      </DialogContent>
    </Dialog>
  )
}

import { AlertTriangle, GitCompare, Loader2, RefreshCw } from 'lucide-react'
import type { ApiKeyRecord } from '@/contracts/console'
import { cn } from '@/lib/utils'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  buildConflictDiffRows,
  buildReapplyPatchForLatest,
  type ApiKeyPatchFields,
} from './keysHelpers'

export type KeyConflictState =
  | {
      readonly kind: 'edit'
      readonly phase: 'reloading'
      readonly keyId: string
      readonly baseItem: ApiKeyRecord
      readonly baseGeneration: number
      readonly originalPatch: ApiKeyPatchFields
    }
  | {
      readonly kind: 'edit'
      readonly phase: 'reload_failed'
      readonly keyId: string
      readonly baseItem: ApiKeyRecord
      readonly baseGeneration: number
      readonly originalPatch: ApiKeyPatchFields
      readonly errorMessage: string
    }
  | {
      readonly kind: 'edit'
      readonly phase: 'target_missing'
      readonly keyId: string
      readonly baseItem: ApiKeyRecord
      readonly baseGeneration: number
      readonly latestGeneration: number | null
    }
  | {
      readonly kind: 'edit'
      readonly phase: 'ready'
      readonly keyId: string
      readonly baseItem: ApiKeyRecord
      readonly baseGeneration: number
      readonly latestItem: ApiKeyRecord
      readonly latestGeneration: number
      readonly originalPatch: ApiKeyPatchFields
    }
  | {
      readonly kind: 'create'
      readonly phase: 'reloading'
      readonly baseGeneration: number
    }
  | {
      readonly kind: 'create'
      readonly phase: 'reload_failed'
      readonly baseGeneration: number
      readonly errorMessage: string
    }
  | {
      readonly kind: 'create'
      readonly phase: 'ready'
      readonly baseGeneration: number
      readonly latestGeneration: number
    }

export interface KeyConflictDiffDialogProps {
  conflict: KeyConflictState | null
  channelLabelMap: ReadonlyMap<string, string>
  submitting: boolean
  hasUpperOverlay: boolean
  onRetryReload: () => void
  onConfirmReapplyEdit: (
    latestItem: ApiKeyRecord,
    latestGeneration: number,
    reapplyPatch: ApiKeyPatchFields,
  ) => void
  onConfirmRetryCreate: (latestGeneration: number) => void
  onDiscardAndLoadLatest: (
    latestItem: ApiKeyRecord | null,
    latestGeneration: number | null,
  ) => void
  onCloseKeepDraft: () => void
}

export function KeyConflictDiffDialog({
  conflict,
  channelLabelMap,
  submitting,
  hasUpperOverlay,
  onRetryReload,
  onConfirmReapplyEdit,
  onConfirmRetryCreate,
  onDiscardAndLoadLatest,
  onCloseKeepDraft,
}: KeyConflictDiffDialogProps) {
  const open = conflict !== null

  const editDiffData =
    conflict && conflict.kind === 'edit' && conflict.phase === 'ready'
      ? (() => {
          const reapplyPatch = buildReapplyPatchForLatest(
            conflict.originalPatch,
            conflict.latestItem,
          )
          return {
            rows: buildConflictDiffRows(
              conflict.baseItem,
              conflict.latestItem,
              conflict.originalPatch,
              channelLabelMap,
              reapplyPatch,
            ),
            reapplyPatch,
          }
        })()
      : null

  const hasRemainingEdits =
    editDiffData !== null && Object.keys(editDiffData.reapplyPatch).length > 0

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && !submitting) {
          onCloseKeepDraft()
        }
      }}
    >
      <DialogContent
        side="center"
        hideCloseButton={submitting}
        onEscapeKeyDown={(event) => {
          if (submitting || hasUpperOverlay) {
            event.preventDefault()
          }
        }}
        onPointerDownOutside={(event) => {
          if (submitting) event.preventDefault()
        }}
        className="w-[min(660px,calc(100vw-24px))] space-y-4"
      >
        <div className="space-y-1.5 pr-8">
          <DialogTitle className="flex items-center gap-2">
            <GitCompare
              className="size-4 shrink-0 text-[var(--status-limited)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>配置版本冲突</span>
          </DialogTitle>
          <DialogDescription className="text-[12.5px]">
            密钥列表在您编辑期间已被其他操作更新。您的草稿已完整保留，未触碰的字段绝不会被旧表单覆盖。
          </DialogDescription>
        </div>

        {conflict?.phase === 'reloading' && (
          <div
            role="status"
            aria-live="polite"
            className="flex items-center gap-2.5 rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-4 py-6 text-[13px] text-[var(--muted-foreground)]"
          >
            <Loader2 className="size-4 animate-spin" aria-hidden="true" />
            <span>正在拉取服务端最新密钥版本并比对字段差异…</span>
          </div>
        )}

        {conflict?.phase === 'reload_failed' && (
          <div className="space-y-4">
            <div
              role="alert"
              className="flex items-start gap-2.5 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-3 text-[12.5px] leading-relaxed text-[var(--status-abnormal)]"
            >
              <AlertTriangle
                className="mt-0.5 size-4 shrink-0"
                aria-hidden="true"
              />
              <div className="space-y-1">
                <p className="font-medium">
                  发生版本冲突，但拉取最新密钥列表失败，已安全禁用重提。
                </p>
                <p>{conflict.errorMessage}</p>
              </div>
            </div>
            <div className="flex flex-wrap items-center justify-end gap-2">
              <Button variant="ghost" size="sm" onClick={onCloseKeepDraft}>
                返回保留草稿
              </Button>
              <Button
                variant="outline"
                size="sm"
                onClick={onRetryReload}
              >
                <RefreshCw className="size-3.5" aria-hidden="true" />
                <span>重新拉取最新版本</span>
              </Button>
            </div>
          </div>
        )}

        {conflict?.kind === 'edit' && conflict.phase === 'target_missing' && (
          <div className="space-y-4">
            <div
              role="alert"
              className="flex items-start gap-2.5 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-3 text-[12.5px] leading-relaxed text-[var(--status-abnormal)]"
            >
              <AlertTriangle
                className="mt-0.5 size-4 shrink-0"
                aria-hidden="true"
              />
              <div className="space-y-1">
                <p className="font-medium">
                  目标密钥「{conflict.baseItem.name}」（{conflict.keyId}
                  ）在服务端已不存在
                </p>
                <p>
                  该密钥可能已被其他管理员删除，因此无法继续提交本次修改。
                </p>
              </div>
            </div>
            <div className="flex items-center justify-end gap-2">
              <Button
                variant="primary"
                size="sm"
                onClick={() =>
                  onDiscardAndLoadLatest(null, conflict.latestGeneration)
                }
              >
                放弃草稿并关闭
              </Button>
            </div>
          </div>
        )}

        {conflict?.kind === 'edit' &&
          conflict.phase === 'ready' &&
          editDiffData && (
            <div className="space-y-4">
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3 py-2 text-[12px] text-[var(--muted-foreground)] num-tabular">
                <span>
                  目标密钥：<strong className="text-[var(--foreground)]">{conflict.latestItem.name}</strong>
                </span>
                <span>
                  打开时版本 #{conflict.baseGeneration} → 当前最新 #
                  {conflict.latestGeneration}
                </span>
              </div>

              <div className="console-scroll max-h-[300px] overflow-auto rounded-xl border border-[var(--border)]">
                <table className="w-full border-separate border-spacing-0 text-left text-[12px]">
                  <thead>
                    <tr>
                      <th className="sticky top-0 h-9 bg-[var(--card)] px-3 text-[12px] font-medium text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]">
                        字段
                      </th>
                      <th className="sticky top-0 h-9 bg-[var(--card)] px-3 text-[12px] font-medium text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]">
                        服务端最新值
                      </th>
                      <th className="sticky top-0 h-9 bg-[var(--card)] px-3 text-[12px] font-medium text-[var(--muted-foreground)] shadow-[inset_0_-1px_0_var(--border)]">
                        我的待提交修改
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {editDiffData.rows.map((row) => (
                      <tr
                        key={row.field}
                        className={cn(
                          '[&:not(:last-child)>td]:border-b',
                          row.editedByUser && 'bg-[var(--primary-soft)]/30',
                        )}
                      >
                        <td className="border-[var(--border)] px-3 py-2 align-top font-medium whitespace-nowrap text-[var(--foreground)]">
                          <div className="flex flex-col gap-1">
                            <span>{row.label}</span>
                            {row.changedByOther && (
                              <Badge variant="limited">他人已修改</Badge>
                            )}
                          </div>
                        </td>
                        <td className="border-[var(--border)] px-3 py-2 align-top break-words text-[var(--foreground)]">
                          {row.serverLatestText}
                        </td>
                        <td className="border-[var(--border)] px-3 py-2 align-top break-words">
                          {row.editedByUser ? (
                            <span className="font-medium text-[var(--primary-text)]">
                              {row.userPendingText}
                            </span>
                          ) : (
                            <span className="text-[var(--muted-foreground)]">
                              未修改（保留服务端最新值）
                            </span>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>

              {!hasRemainingEdits && (
                <div
                  role="status"
                  className="rounded-lg border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)] px-3 py-2 text-[12px] text-[var(--status-normal)]"
                >
                  服务端最新内容已与您的修改完全一致，无需重复提交。
                </div>
              )}

              <div className="flex flex-wrap items-center justify-end gap-2 pt-1">
                <Button
                  variant="outline"
                  size="sm"
                  disabled={submitting}
                  onClick={() =>
                    onDiscardAndLoadLatest(
                      conflict.latestItem,
                      conflict.latestGeneration,
                    )
                  }
                >
                  放弃草稿并加载最新内容
                </Button>
                {hasRemainingEdits && (
                  <Button
                    variant="primary"
                    size="sm"
                    disabled={submitting}
                    aria-busy={submitting}
                    onClick={() =>
                      onConfirmReapplyEdit(
                        conflict.latestItem,
                        conflict.latestGeneration,
                        editDiffData.reapplyPatch,
                      )
                    }
                  >
                    {submitting && (
                      <Loader2
                        className="size-3.5 animate-spin"
                        aria-hidden="true"
                      />
                    )}
                    <span>按最新版本仅重提我的修改</span>
                  </Button>
                )}
              </div>
            </div>
          )}

        {conflict?.kind === 'create' && conflict.phase === 'ready' && (
          <div className="space-y-4">
            <div className="rounded-xl border border-[var(--border)] bg-[var(--canvas)] px-3.5 py-3 text-[12.5px] leading-relaxed text-[var(--foreground)]">
              密钥列表版本已从{' '}
              <strong className="num-tabular">#{conflict.baseGeneration}</strong>{' '}
              更新至{' '}
              <strong className="num-tabular">
                #{conflict.latestGeneration}
              </strong>
              。您填写的新建密钥草稿已保留，确认后将以最新版本号重新提交创建。
            </div>
            <div className="flex flex-wrap items-center justify-end gap-2">
              <Button
                variant="outline"
                size="sm"
                disabled={submitting}
                onClick={onCloseKeepDraft}
              >
                返回继续编辑草稿
              </Button>
              <Button
                variant="primary"
                size="sm"
                disabled={submitting}
                aria-busy={submitting}
                onClick={() => onConfirmRetryCreate(conflict.latestGeneration)}
              >
                {submitting && (
                  <Loader2
                    className="size-3.5 animate-spin"
                    aria-hidden="true"
                  />
                )}
                <span>按最新版本重新提交创建</span>
              </Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

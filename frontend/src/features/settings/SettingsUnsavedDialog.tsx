import { Loader2 } from 'lucide-react'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'

export interface SettingsUnsavedDialogProps {
  open: boolean
  title?: string
  description?: string
  saving?: boolean
  canSave?: boolean
  saveDisabledReason?: string
  onContinueEditing: () => void
  onDiscardAndLeave: () => void
  onSaveAndLeave: () => void | Promise<void>
}

/**
 * DawmUI v4.4 整组保存跨模块离页三选一确认弹窗：
 * - 「继续编辑」（Esc / 遮罩同效）：取消导航、留在当前模块并保留草稿；
 * - 「放弃并离开」：不提交，丢弃当前域未保存草稿并前往目标；
 * - 「保存并离开」：复用同一校验与保存流程，仅确认成功且无新改动时放行原导航一次。
 */
export function SettingsUnsavedDialog({
  open,
  title = '当前存在未保存的更改',
  description = '您即将离开当前配置域。您可以继续留在页面编辑、放弃未保存草稿并离开，或立即校验并保存后再离开。',
  saving = false,
  canSave = true,
  saveDisabledReason,
  onContinueEditing,
  onDiscardAndLeave,
  onSaveAndLeave,
}: SettingsUnsavedDialogProps) {
  const handleOpenChange = (nextOpen: boolean) => {
    if (!nextOpen && !saving) {
      onContinueEditing()
    }
  }

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent
        side="center"
        hideCloseButton={saving}
        onEscapeKeyDown={(event) => {
          if (saving) {
            event.preventDefault()
          }
        }}
        onPointerDownOutside={(event) => {
          if (saving) {
            event.preventDefault()
          }
        }}
        className="w-[min(460px,calc(100vw-24px))] space-y-4 p-6"
      >
        <div className="space-y-1.5 pr-7">
          <DialogTitle className="text-[16px]">{title}</DialogTitle>
          <DialogDescription className="text-[13px] leading-relaxed">
            {description}
          </DialogDescription>
        </div>

        {!canSave && saveDisabledReason && (
          <p
            role="note"
            className="rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3 py-2 text-[12px] leading-relaxed text-[var(--foreground)]"
          >
            {saveDisabledReason}
          </p>
        )}

        <div className="flex flex-wrap items-center justify-end gap-2 pt-1">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={saving}
            onClick={onContinueEditing}
          >
            继续编辑
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={saving}
            onClick={onDiscardAndLeave}
            className="text-[var(--status-abnormal)] hover:text-[var(--status-abnormal)]"
          >
            放弃并离开
          </Button>
          <Button
            type="button"
            variant="primary"
            size="sm"
            disabled={saving || !canSave}
            aria-busy={saving}
            onClick={() => void onSaveAndLeave()}
          >
            {saving && (
              <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
            )}
            <span>{saving ? '保存中…' : '保存并离开'}</span>
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  )
}

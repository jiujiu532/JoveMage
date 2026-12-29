import { Info, Layers, X } from 'lucide-react'
import type { AccountRecord } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { formatChannelLabel, formatRouteLineLabel } from '@/lib/formatters'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { AccountStatusBadge } from '@/components/ui/status-badge'

export interface BulkActionBarProps {
  inline: boolean
  selectedItems: readonly AccountRecord[]
  scopeDialogOpen: boolean
  onScopeDialogOpenChange: (open: boolean) => void
  onClearSelection: () => void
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
  scopeDialogOpen,
  onScopeDialogOpenChange,
  onClearSelection,
}: BulkActionBarProps) {
  const { dataSource } = useConsoleServices()
  const isRealMode = !__DEMO_MODE__ || dataSource.mode === 'real'

  if (selectedItems.length === 0) {
    return null
  }

  return (
    <>
      <div
        role="region"
        aria-label="本页批量选择栏"
        className={cn(
          'flex w-fit max-w-full items-center gap-2 whitespace-nowrap',
          !inline && 'absolute inset-x-0 bottom-2.5 z-10 mx-auto h-11 rounded-xl border border-[var(--border-strong)] bg-[var(--popover)]/95 pr-1.5 pl-3 shadow-[var(--shadow-md)] backdrop-blur-sm [@media(max-width:640px)]:sticky [@media(max-width:640px)]:mt-3',
        )}
      >
        <div className="flex items-center gap-2 text-[12px] text-[var(--foreground)] num-tabular">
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
            条<span className="sr-only">（仅作用于当前页，不含渠道或全池）</span>
          </span>
        </div>

        <div className="flex items-center gap-1.5">
          <Button
            variant="subtle"
            size="sm"
            onClick={() => onScopeDialogOpenChange(true)}
          >
            核对范围
          </Button>
          <Button
            variant="ghost"
            size="sm"
            aria-label="取消选择"
            title="取消选择 (Esc)"
            className="gap-1.5 px-2"
            onClick={onClearSelection}
          >
            <X className="size-4" aria-hidden="true" />
            <kbd aria-hidden="true" className="rounded border border-[var(--border)] px-1 text-[11px] [@media(max-width:640px)]:hidden [@media(max-height:440px)]:hidden">
              Esc
            </kbd>
          </Button>
        </div>
      </div>

      <Dialog open={scopeDialogOpen} onOpenChange={onScopeDialogOpenChange}>
        <DialogContent side="center" className="space-y-4">
          <div className="pr-8">
            <DialogTitle>
              核对本页已选范围（{selectedItems.length} 条）
            </DialogTitle>
            <DialogDescription className="mt-1">
              {isRealMode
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

          <div className="flex items-start gap-2 rounded-lg border border-[var(--border)] bg-[var(--elevated)] px-3 py-2.5 text-[12px] text-[var(--muted-foreground)]">
            <Info
              className="mt-0.5 h-4 w-4 shrink-0 text-[var(--primary-text)]"
              aria-hidden="true"
            />
            <span>
              {isRealMode
                ? '当前仅提供只读范围核对，批量停用、解除冷却与探活等批量操作将在 F2 阶段接入。'
                : 'F0 样板仅验证本页选择语义与范围边界，批量停用、解除冷却与探活等写操作将在 F2 正式阶段接入。'}
            </span>
          </div>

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
              {isRealMode ? '关闭' : '关闭预览'}
            </Button>
          </div>
        </DialogContent>
      </Dialog>
    </>
  )
}

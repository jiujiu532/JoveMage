import { useState } from 'react'
import type { AccountGroupOption } from '@/contracts/console'
import type {
  AccountChannelFilter,
  AccountStatusFilter,
} from '@/lib/routes'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'

export interface MobileFilterDraft {
  channel: AccountChannelFilter
  status: AccountStatusFilter
  group: string
}

export interface MobileFilterSheetProps {
  open: boolean
  activeFilters: MobileFilterDraft
  availableGroups: readonly AccountGroupOption[]
  onOpenChange: (open: boolean) => void
  onApply: (draft: MobileFilterDraft) => void
}

function MobileFilterSheetBody({
  initialDraft,
  availableGroups,
  onCancel,
  onApply,
}: {
  initialDraft: MobileFilterDraft
  availableGroups: readonly AccountGroupOption[]
  onCancel: () => void
  onApply: (draft: MobileFilterDraft) => void
}) {
  const [draft, setDraft] = useState<MobileFilterDraft>(() => ({
    ...initialDraft,
  }))

  const groupChoices: readonly AccountGroupOption[] =
    draft.group !== 'all' &&
    !availableGroups.some((option) => option.id === draft.group)
      ? [
          {
            id: draft.group,
            name: draft.group === '__ungrouped__' ? '未分组' : draft.group,
          },
          ...availableGroups,
        ]
      : availableGroups

  return (
    <>
      <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
        <DialogTitle>筛选账号条件</DialogTitle>
        <DialogDescription className="mt-1">
          修改以下条件仅保存在本地草稿中，点击“应用筛选”后统一生效。
        </DialogDescription>
      </div>

      <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
        <div className="space-y-1.5">
          <label
            htmlFor="mobile-filter-channel"
            className="block text-[12px] font-medium text-[var(--muted-foreground)]"
          >
            渠道
          </label>
          <Select
            value={draft.channel}
            onValueChange={(value) =>
              setDraft((prev) => ({
                ...prev,
                channel: value as AccountChannelFilter,
              }))
            }
          >
            <SelectTrigger
              id="mobile-filter-channel"
              aria-label="移动端筛选渠道"
              className="w-full"
            >
              <SelectValue placeholder="全部渠道" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部渠道</SelectItem>
              <SelectItem value="chatgpt">ChatGPT</SelectItem>
              <SelectItem value="vivify">Vivify</SelectItem>
              <SelectItem value="igly">igly</SelectItem>
            </SelectContent>
          </Select>
        </div>

        <div className="space-y-1.5">
          <label
            htmlFor="mobile-filter-status"
            className="block text-[12px] font-medium text-[var(--muted-foreground)]"
          >
            有效状态
          </label>
          <Select
            value={draft.status}
            onValueChange={(value) =>
              setDraft((prev) => ({
                ...prev,
                status: value as AccountStatusFilter,
              }))
            }
          >
            <SelectTrigger
              id="mobile-filter-status"
              aria-label="移动端筛选状态"
              className="w-full"
            >
              <SelectValue placeholder="全部状态" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部状态</SelectItem>
              <SelectItem value="normal">正常</SelectItem>
              <SelectItem value="limited">限流</SelectItem>
              <SelectItem value="abnormal">异常</SelectItem>
              <SelectItem value="disabled">禁用</SelectItem>
            </SelectContent>
          </Select>
        </div>

        <div className="space-y-1.5">
          <label
            htmlFor="mobile-filter-group"
            className="block text-[12px] font-medium text-[var(--muted-foreground)]"
          >
            分组
          </label>
          <Select
            value={draft.group}
            onValueChange={(value) =>
              setDraft((prev) => ({
                ...prev,
                group: value,
              }))
            }
          >
            <SelectTrigger
              id="mobile-filter-group"
              aria-label="移动端筛选分组"
              className="w-full"
            >
              <SelectValue placeholder="全部分组" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部分组</SelectItem>
              {groupChoices.map((option) => (
                <SelectItem
                  key={option.id}
                  value={option.id}
                  title={option.name}
                >
                  <span className="block max-w-[260px] truncate">
                    {option.name}
                  </span>
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
      </div>

      <div className="flex items-center justify-between gap-2 border-t border-[var(--border)] px-5 py-3.5">
        <Button
          variant="ghost"
          size="sm"
          onClick={() =>
            setDraft({ channel: 'all', status: 'all', group: 'all' })
          }
        >
          重置草稿
        </Button>
        <div className="flex items-center gap-2">
          <Button variant="outline" size="md" onClick={onCancel}>
            取消
          </Button>
          <Button
            variant="primary"
            size="md"
            onClick={() => onApply(draft)}
          >
            应用筛选
          </Button>
        </div>
      </div>
    </>
  )
}

export function MobileFilterSheet({
  open,
  activeFilters,
  availableGroups,
  onOpenChange,
  onApply,
}: MobileFilterSheetProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent side="bottom" className="p-0">
        {open ? (
          <MobileFilterSheetBody
            initialDraft={activeFilters}
            availableGroups={availableGroups}
            onCancel={() => onOpenChange(false)}
            onApply={(draft) => {
              onApply(draft)
              onOpenChange(false)
            }}
          />
        ) : null}
      </DialogContent>
    </Dialog>
  )
}

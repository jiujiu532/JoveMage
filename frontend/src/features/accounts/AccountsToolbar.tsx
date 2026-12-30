import { useState, type ReactNode } from 'react'
import {
  Activity,
  ChevronDown,
  FolderCog,
  FunnelX,
  LayoutGrid,
  Loader2,
  Plus,
  Search,
  SlidersHorizontal,
  Table2,
  Trash2,
  Upload,
  X,
} from 'lucide-react'
import type { AccountGroupOption } from '@/contracts/console'
import { formatChannelLabel } from '@/lib/formatters'
import type { AccountsViewMode } from '@/lib/preferences'
import type {
  AccountChannelFilter,
  AccountStatusFilter,
} from '@/lib/routes'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import { RefreshButton } from '@/components/ui/refresh-button'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import type { BatchProgressState } from './AccountBatchProgressModal'

export type GlobalProbeScope = 'channel' | 'all'
export type GlobalDeleteScope = 'selected' | 'filter' | 'channel' | 'all'

export interface AccountsToolbarProps {
  isMobile: boolean
  inlineBulk: boolean
  bulkBar: ReactNode
  searchInput: string
  status: AccountStatusFilter
  channel: AccountChannelFilter
  group: string
  selectedGroupName: string
  availableGroups: readonly AccountGroupOption[]
  hasActiveFilters: boolean
  activeSheetFilterCount: number
  scopePillText: string
  scopePillTitle?: string
  mobileAllChecked: boolean | 'indeterminate'
  mobileSelectDisabled: boolean
  desktopView: AccountsViewMode
  isFetching: boolean
  canManage: boolean
  selectedCount: number
  globalBusy: boolean
  minimizedProgress: BatchProgressState<unknown> | null
  isComposingRef: React.MutableRefObject<boolean>
  debounceTimerRef: React.MutableRefObject<number | null>
  onSearchInputChange: (nextVal: string) => void
  onScheduleSearchCommit: (nextVal: string) => void
  onCommitSearchValue: (rawVal: string) => void
  onStatusChange: (nextStatus: AccountStatusFilter) => void
  onChannelChange: (nextChannel: AccountChannelFilter) => void
  onGroupChange: (nextGroup: string) => void
  onClearAllFilters: () => void
  onOpenMobileFilter: () => void
  onToggleAllPage: (checked: boolean) => void
  onManualRefresh: () => Promise<void>
  onDesktopViewChange: (nextView: AccountsViewMode) => void
  onOpenAddModal: () => void
  onOpenImportModal: () => void
  onOpenGroupsModal: () => void
  onRequestGlobalProbe: (scope: GlobalProbeScope) => void
  onRequestGlobalDelete: (scope: GlobalDeleteScope) => void
  onRestoreMinimizedProgress: () => void
}

export function AccountsToolbar({
  isMobile,
  inlineBulk,
  bulkBar,
  searchInput,
  status,
  channel,
  group,
  selectedGroupName,
  availableGroups,
  hasActiveFilters,
  activeSheetFilterCount,
  scopePillText,
  scopePillTitle,
  mobileAllChecked,
  mobileSelectDisabled,
  desktopView,
  isFetching,
  canManage,
  selectedCount,
  globalBusy,
  minimizedProgress,
  isComposingRef,
  debounceTimerRef,
  onSearchInputChange,
  onScheduleSearchCommit,
  onCommitSearchValue,
  onStatusChange,
  onChannelChange,
  onGroupChange,
  onClearAllFilters,
  onOpenMobileFilter,
  onToggleAllPage,
  onManualRefresh,
  onDesktopViewChange,
  onOpenAddModal,
  onOpenImportModal,
  onOpenGroupsModal,
  onRequestGlobalProbe,
  onRequestGlobalDelete,
  onRestoreMinimizedProgress,
}: AccountsToolbarProps) {
  const [globalMenuOpen, setGlobalMenuOpen] = useState(false)

  const refreshButton = (
    <RefreshButton
      label="刷新账号列表"
      disabled={isFetching}
      onRefresh={onManualRefresh}
    />
  )

  const clearFilters = hasActiveFilters && (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="清除全部筛选"
          onClick={onClearAllFilters}
          className="shrink-0 text-[var(--primary-text)] hover:bg-[var(--primary-soft)] hover:text-[var(--primary-text)]"
        >
          <FunnelX className="size-4" aria-hidden="true" />
        </Button>
      </TooltipTrigger>
      <TooltipContent side="bottom">清除全部筛选</TooltipContent>
    </Tooltip>
  )

  const channelLabel =
    channel === 'all' ? '全部渠道' : formatChannelLabel(channel)

  const progressRestoreChip = minimizedProgress && (
    <Button
      variant="subtle"
      size="sm"
      onClick={onRestoreMinimizedProgress}
      aria-label="展开批处理进度"
      className="h-7 gap-1.5 px-2 text-[12px] num-tabular"
    >
      {minimizedProgress.running && (
        <Loader2 className="size-3 animate-spin" aria-hidden="true" />
      )}
      <span>
        {minimizedProgress.running
          ? `${minimizedProgress.kind === 'import' ? '导入中' : '删除中'} ${minimizedProgress.processed}/${minimizedProgress.total}`
          : `${minimizedProgress.kind === 'import' ? '导入' : '删除'}结果`}
      </span>
    </Button>
  )

  const globalActionsMenu = canManage && (
    <Popover open={globalMenuOpen} onOpenChange={setGlobalMenuOpen}>
      <PopoverTrigger asChild>
        <Button
          variant="outline"
          size="sm"
          disabled={globalBusy}
          aria-label="全局操作"
          className="h-7 gap-1 px-2 text-[12px]"
        >
          <span>全局操作</span>
          <ChevronDown className="size-3.5" aria-hidden="true" />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="end"
        className="w-64 space-y-2 p-2.5"
        aria-label="全局探活与范围删除菜单"
      >
        <div className="space-y-1">
          <div className="px-2 py-0.5 text-[11px] font-semibold text-[var(--muted-foreground)]">
            刷新额度 / 巡检探活（仅渠道或全池）
          </div>
          {channel !== 'all' && (
            <button
              type="button"
              disabled={globalBusy}
              onClick={() => {
                setGlobalMenuOpen(false)
                onRequestGlobalProbe('channel')
              }}
              className="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] cursor-pointer disabled:opacity-50"
            >
              <Activity
                className="size-3.5 shrink-0 text-[var(--primary-text)]"
                aria-hidden="true"
              />
              <span>探活当前渠道（{channelLabel}）</span>
            </button>
          )}
          <button
            type="button"
            disabled={globalBusy}
            onClick={() => {
              setGlobalMenuOpen(false)
              onRequestGlobalProbe('all')
            }}
            className="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] cursor-pointer disabled:opacity-50"
          >
            <Activity
              className="size-3.5 shrink-0 text-[var(--primary-text)]"
              aria-hidden="true"
            />
            <span>探活全池账号</span>
          </button>
        </div>

        <div className="border-t border-[var(--border)] pt-2 space-y-1">
          <div className="px-2 py-0.5 text-[11px] font-semibold text-[var(--status-abnormal)]">
            范围删除（每批 50 条串行）
          </div>

          <button
            type="button"
            disabled={globalBusy || selectedCount === 0}
            onClick={() => {
              setGlobalMenuOpen(false)
              onRequestGlobalDelete('selected')
            }}
            className="flex w-full items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] cursor-pointer disabled:cursor-not-allowed disabled:opacity-45"
          >
            <span className="flex items-center gap-2">
              <Trash2
                className="size-3.5 shrink-0 text-[var(--status-abnormal)]"
                aria-hidden="true"
              />
              <span>删除当前已选</span>
            </span>
            <span className="text-[11px] text-[var(--muted-foreground)] num-tabular">
              {selectedCount} 条
            </span>
          </button>

          <button
            type="button"
            disabled={globalBusy}
            onClick={() => {
              setGlobalMenuOpen(false)
              onRequestGlobalDelete('filter')
            }}
            className="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] cursor-pointer disabled:opacity-50"
          >
            <Trash2
              className="size-3.5 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <span>删除当前筛选</span>
          </button>

          {channel !== 'all' && (
            <button
              type="button"
              disabled={globalBusy}
              onClick={() => {
                setGlobalMenuOpen(false)
                onRequestGlobalDelete('channel')
              }}
              className="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--status-abnormal)] transition-colors hover:bg-[var(--status-abnormal-bg)] cursor-pointer disabled:opacity-50"
            >
              <Trash2 className="size-3.5 shrink-0" aria-hidden="true" />
              <span>删除当前渠道（{channelLabel}）</span>
            </button>
          )}

          <button
            type="button"
            disabled={globalBusy}
            onClick={() => {
              setGlobalMenuOpen(false)
              onRequestGlobalDelete('all')
            }}
            className="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] font-medium text-[var(--status-abnormal)] transition-colors hover:bg-[var(--status-abnormal-bg)] cursor-pointer disabled:opacity-50"
          >
            <Trash2 className="size-3.5 shrink-0" aria-hidden="true" />
            <span>删除全池账号</span>
          </button>
        </div>
      </PopoverContent>
    </Popover>
  )

  return (
    <section
      aria-label="账号筛选与工具栏"
      className="flex shrink-0 flex-col gap-2"
    >
      {isMobile ? (
        <>
          <div className="flex items-center gap-2">
            <div className="relative min-w-0 flex-1">
              <Search
                className="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                aria-hidden="true"
              />
              <Input
                value={searchInput}
                aria-label="搜索账号"
                placeholder="搜索账号标识、ID 或分组..."
                className="pl-8 pr-8"
                onCompositionStart={() => {
                  isComposingRef.current = true
                  if (debounceTimerRef.current !== null) {
                    window.clearTimeout(debounceTimerRef.current)
                    debounceTimerRef.current = null
                  }
                }}
                onCompositionEnd={(event) => {
                  isComposingRef.current = false
                  onScheduleSearchCommit(event.currentTarget.value)
                }}
                onChange={(event) => {
                  const nextVal = event.target.value
                  onSearchInputChange(nextVal)
                  if (!isComposingRef.current) {
                    onScheduleSearchCommit(nextVal)
                  }
                }}
                onKeyDown={(event) => {
                  if (
                    event.key === 'Enter' &&
                    !isComposingRef.current &&
                    !event.nativeEvent.isComposing
                  ) {
                    event.preventDefault()
                    onCommitSearchValue(searchInput)
                  }
                }}
              />
              {searchInput.length > 0 && (
                <button
                  type="button"
                  aria-label="清空搜索关键词"
                  onClick={() => {
                    onSearchInputChange('')
                    onCommitSearchValue('')
                  }}
                  className="absolute right-1.5 top-1/2 inline-flex h-6 w-6 -translate-y-1/2 items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--elevated)] hover:text-[var(--foreground)] cursor-pointer"
                >
                  <X className="h-3.5 w-3.5" aria-hidden="true" />
                </button>
              )}
            </div>

            <Button
              variant={activeSheetFilterCount > 0 ? 'subtle' : 'secondary'}
              size="md"
              onClick={onOpenMobileFilter}
              aria-label={
                activeSheetFilterCount > 0
                  ? `筛选（已选 ${activeSheetFilterCount} 项）`
                  : '筛选'
              }
              className="shrink-0 px-3"
            >
              <SlidersHorizontal className="h-3.5 w-3.5" aria-hidden="true" />
              <span>筛选</span>
              {activeSheetFilterCount > 0 && (
                <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-[var(--primary-solid)] px-1 text-[11px] font-semibold text-[var(--primary-solid-foreground)] num-tabular">
                  {activeSheetFilterCount}
                </span>
              )}
            </Button>

            {refreshButton}
          </div>

          {canManage && (
            <div className="flex flex-wrap items-center gap-1.5">
              <Button
                variant="primary"
                size="sm"
                disabled={globalBusy}
                onClick={onOpenAddModal}
                className="h-7 px-2.5 text-[12px]"
              >
                <Plus className="size-3.5" aria-hidden="true" />
                <span>添加账号</span>
              </Button>
              <Button
                variant="outline"
                size="sm"
                disabled={globalBusy}
                onClick={onOpenImportModal}
                className="h-7 px-2.5 text-[12px]"
              >
                <Upload className="size-3.5" aria-hidden="true" />
                <span>批量导入</span>
              </Button>
              <Button
                variant="outline"
                size="sm"
                disabled={globalBusy}
                onClick={onOpenGroupsModal}
                className="h-7 px-2.5 text-[12px]"
              >
                <FolderCog className="size-3.5" aria-hidden="true" />
                <span>分组管理</span>
              </Button>
              {globalActionsMenu}
              {progressRestoreChip}
            </div>
          )}

          <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2">
            <label className="inline-flex items-center gap-2 text-[12px] font-medium text-[var(--foreground)] cursor-pointer select-none">
              <Checkbox
                checked={mobileAllChecked}
                disabled={mobileSelectDisabled}
                aria-label="全选本页"
                onCheckedChange={(checked) =>
                  onToggleAllPage(checked === true)
                }
              />
              <span>全选本页</span>
            </label>

            <div className="flex flex-wrap items-center gap-2">
              <span
                role="status"
                aria-live="polite"
                title={scopePillTitle}
                className="inline-flex items-center rounded-md border border-[var(--border)] bg-[var(--elevated)] px-2 py-0.5 text-[12px] text-[var(--muted-foreground)] num-tabular"
              >
                {scopePillText}
              </span>

              {clearFilters}
            </div>
          </div>
        </>
      ) : (
        <div className="dk-toolbar-box space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2.5 shadow-[var(--shadow-sm)] [@media(max-height:480px)]:space-y-1 [@media(max-height:480px)]:py-1">
          {/* DawmUI 四象限工具栏 Row 1：弹性搜索 + 32px 自定义下拉 + 按需 FunnelX */}
          <div className="flex items-center gap-2">
            <div className="relative w-[220px] min-w-0 transition-[width] duration-200 ease-out focus-within:w-[272px]">
              <Search
                className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                aria-hidden="true"
              />
              <Input
                value={searchInput}
                aria-label="搜索账号"
                placeholder="搜索账号标识、ID 或分组..."
                className="h-8 pl-8 pr-7 text-[13px]"
                onCompositionStart={() => {
                  isComposingRef.current = true
                  if (debounceTimerRef.current !== null) {
                    window.clearTimeout(debounceTimerRef.current)
                    debounceTimerRef.current = null
                  }
                }}
                onCompositionEnd={(event) => {
                  isComposingRef.current = false
                  onScheduleSearchCommit(event.currentTarget.value)
                }}
                onChange={(event) => {
                  const nextVal = event.target.value
                  onSearchInputChange(nextVal)
                  if (!isComposingRef.current) {
                    onScheduleSearchCommit(nextVal)
                  }
                }}
                onKeyDown={(event) => {
                  if (
                    event.key === 'Enter' &&
                    !isComposingRef.current &&
                    !event.nativeEvent.isComposing
                  ) {
                    event.preventDefault()
                    onCommitSearchValue(searchInput)
                  }
                }}
              />
              {searchInput.length > 0 && (
                <button
                  type="button"
                  aria-label="清空搜索关键词"
                  onClick={() => {
                    onSearchInputChange('')
                    onCommitSearchValue('')
                  }}
                  className="absolute right-1 top-1/2 inline-flex h-6 w-6 -translate-y-1/2 items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)] cursor-pointer"
                >
                  <X className="h-3.5 w-3.5" aria-hidden="true" />
                </button>
              )}
            </div>

            <Select
              value={status}
              onValueChange={(value) =>
                onStatusChange(value as AccountStatusFilter)
              }
            >
              <SelectTrigger
                aria-label="筛选状态"
                className="h-8 w-[96px] shrink-0 px-2 text-[12.5px] lg:w-[112px]"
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

            <Select
              value={channel}
              onValueChange={(value) =>
                onChannelChange(value as AccountChannelFilter)
              }
            >
              <SelectTrigger
                aria-label="筛选渠道"
                className="h-8 w-[100px] shrink-0 px-2 text-[12.5px] lg:w-[120px]"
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

            <Select value={group} onValueChange={onGroupChange}>
              <SelectTrigger
                aria-label="筛选分组"
                title={selectedGroupName}
                className="h-8 w-[124px] shrink-0 px-2 text-[12.5px] lg:w-[164px]"
              >
                <SelectValue placeholder="全部分组" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部分组</SelectItem>
                {availableGroups.map((option) => (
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

            <div className="size-8 shrink-0">{clearFilters}</div>
          </div>

          {/* DawmUI 四象限工具栏 Row 2：无横线，左 28px 竖条只读统计胶囊，右齐高维护簇 */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div
              role="status"
              aria-live="polite"
              title={scopePillTitle}
              className="inline-flex h-7 items-center gap-2 rounded-full border border-[var(--border)] bg-[var(--canvas)]/65 px-3 text-[12px] text-[var(--muted-foreground)] num-tabular"
            >
              <span
                className="h-3 w-[2.5px] shrink-0 rounded-full bg-[var(--primary)]"
                aria-hidden="true"
              />
              <span>{scopePillText}</span>
            </div>

            {inlineBulk && bulkBar}

            <div className="flex flex-wrap items-center gap-1.5">
              {progressRestoreChip}

              {canManage && (
                <>
                  <Button
                    variant="primary"
                    size="sm"
                    disabled={globalBusy}
                    onClick={onOpenAddModal}
                    className="h-7 px-2.5 text-[12px]"
                  >
                    <Plus className="size-3.5" aria-hidden="true" />
                    <span>添加账号</span>
                  </Button>

                  <Button
                    variant="outline"
                    size="sm"
                    disabled={globalBusy}
                    onClick={onOpenImportModal}
                    className="h-7 px-2.5 text-[12px]"
                  >
                    <Upload className="size-3.5" aria-hidden="true" />
                    <span>批量导入</span>
                  </Button>

                  <Button
                    variant="outline"
                    size="sm"
                    disabled={globalBusy}
                    onClick={onOpenGroupsModal}
                    className="h-7 px-2.5 text-[12px]"
                  >
                    <FolderCog className="size-3.5" aria-hidden="true" />
                    <span>分组管理</span>
                  </Button>

                  {globalActionsMenu}
                </>
              )}

              {refreshButton}

              <Select
                value={desktopView}
                onValueChange={(value) =>
                  onDesktopViewChange(value as AccountsViewMode)
                }
              >
                <SelectTrigger
                  aria-label="切换桌面展示视图"
                  title={desktopView === 'compact' ? '视图：表格' : '视图：卡片'}
                  className="h-[30px] gap-1 rounded-md border-0 bg-transparent px-1.5 text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                >
                  {desktopView === 'compact' ? (
                    <Table2 className="size-4" aria-hidden="true" />
                  ) : (
                    <LayoutGrid className="size-4" aria-hidden="true" />
                  )}
                  <span className="sr-only">
                    <SelectValue />
                  </span>
                </SelectTrigger>
                <SelectContent className="min-w-32" align="end">
                  <SelectItem value="compact">表格</SelectItem>
                  <SelectItem value="cards">卡片</SelectItem>
                </SelectContent>
              </Select>
            </div>
          </div>
        </div>
      )}
    </section>
  )
}

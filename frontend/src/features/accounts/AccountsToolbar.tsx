import { useState, type ReactNode } from 'react'
import {
  Activity,
  Check,
  ChevronDown,
  FolderCog,
  FunnelX,
  LayoutGrid,
  Loader2,
  Plus,
  RotateCcw,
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
import { cn } from '@/lib/utils'
import { StatPills, type StatPillItem } from '@/components/console/StatPills'
import type { TableColumnMenuOption } from '@/components/console/TableColumnMenu'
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
  statPillItems: readonly StatPillItem[]
  hasLoadedData: boolean
  mobileAllChecked: boolean | 'indeterminate'
  mobileSelectDisabled: boolean
  desktopView: AccountsViewMode
  columnOptions: readonly TableColumnMenuOption[]
  columnVisibility: Readonly<Record<string, boolean>>
  defaultColumnVisibility: Readonly<Record<string, boolean>>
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
  onToggleColumn: (columnId: string, nextVisible: boolean) => void
  onResetColumns: () => void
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
  statPillItems,
  hasLoadedData,
  mobileAllChecked,
  mobileSelectDisabled,
  desktopView,
  columnOptions,
  columnVisibility,
  defaultColumnVisibility,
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
  onToggleColumn,
  onResetColumns,
  onOpenAddModal,
  onOpenImportModal,
  onOpenGroupsModal,
  onRequestGlobalProbe,
  onRequestGlobalDelete,
  onRestoreMinimizedProgress,
}: AccountsToolbarProps) {
  const [globalMenuOpen, setGlobalMenuOpen] = useState(false)
  const [viewMenuOpen, setViewMenuOpen] = useState(false)

  const visibleColCount = columnOptions.reduce(
    (acc, col) =>
      acc + (col.locked || columnVisibility[col.id] !== false ? 1 : 0),
    0,
  )
  const hasHiddenColumn = columnOptions.some(
    (col) => !col.locked && columnVisibility[col.id] === false,
  )
  const hasColumnDiff = columnOptions.some(
    (col) =>
      !col.locked &&
      (columnVisibility[col.id] ?? true) !==
        (defaultColumnVisibility[col.id] ?? true),
  )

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
      className="h-8 gap-1.5 px-2.5 text-[12px] num-tabular"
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
          className="h-8 gap-1 px-2.5 text-[12px]"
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
              <div role="status" aria-live="polite" title={scopePillTitle}>
                {hasLoadedData && (
                  <span className="sr-only">{scopePillText}</span>
                )}
                <StatPills ariaLabel="账号范围统计" items={statPillItems} />
              </div>

              {clearFilters}
            </div>
          </div>
        </>
      ) : (
        <div className="dk-toolbar-box space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2.5 shadow-[var(--shadow-sm)] [@media(max-height:480px)]:space-y-1 [@media(max-height:480px)]:py-1">
          {/* DawmUI 四象限工具栏 Row 1：左 .dk-tb-filters 筛选簇，右 .dk-tb-actions 写入/批量/唯一主 CTA */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="dk-tb-filters flex min-w-0 flex-wrap items-center gap-2">
              <div className="relative w-[200px] min-w-0 transition-[width] duration-200 ease-out focus-within:w-[256px] lg:w-[220px] lg:focus-within:w-[272px]">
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

            {(canManage || minimizedProgress) && (
              <div className="dk-tb-actions ml-auto flex shrink-0 flex-wrap items-center gap-1.5">
                {progressRestoreChip}

                {canManage && (
                  <>
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={globalBusy}
                      onClick={onOpenImportModal}
                      className="h-8 px-2.5 text-[12px]"
                    >
                      <Upload className="size-3.5" aria-hidden="true" />
                      <span>批量导入</span>
                    </Button>

                    <Button
                      variant="outline"
                      size="sm"
                      disabled={globalBusy}
                      onClick={onOpenGroupsModal}
                      className="h-8 px-2.5 text-[12px]"
                    >
                      <FolderCog className="size-3.5" aria-hidden="true" />
                      <span>分组管理</span>
                    </Button>

                    {globalActionsMenu}

                    <Button
                      variant="primary"
                      size="sm"
                      disabled={globalBusy}
                      onClick={onOpenAddModal}
                      className="h-8 px-3 text-[12.5px]"
                    >
                      <Plus className="size-3.5" aria-hidden="true" />
                      <span>添加账号</span>
                    </Button>
                  </>
                )}
              </div>
            )}
          </div>

          {/* DawmUI 四象限工具栏 Row 2：无横线，左独立 28px 竖条只读统计胶囊，右 28px 维护簇（刷新 + 统一视图/列菜单） */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div role="status" aria-live="polite" title={scopePillTitle}>
              {hasLoadedData && <span className="sr-only">{scopePillText}</span>}
              <StatPills ariaLabel="账号范围统计" items={statPillItems} />
            </div>

            {inlineBulk && bulkBar}

            <div className="dk-toolbar-maint ml-auto flex shrink-0 items-center gap-1.5">
              {refreshButton}

              <Popover open={viewMenuOpen} onOpenChange={setViewMenuOpen}>
                <PopoverTrigger asChild>
                  <Button
                    variant="outline"
                    size="sm"
                    aria-label="切换视图与显示列"
                    className={cn(
                      'h-7 gap-1.5 rounded-lg bg-[var(--card)] px-2.5 text-[12.5px] font-medium shadow-[var(--shadow-sm)]',
                      desktopView === 'compact' &&
                        hasHiddenColumn &&
                        'border-[var(--primary-soft-border)] text-[var(--primary-text)]',
                    )}
                  >
                    {desktopView === 'compact' ? (
                      <Table2 className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                    ) : (
                      <LayoutGrid
                        className="h-3.5 w-3.5 shrink-0"
                        aria-hidden="true"
                      />
                    )}
                    <span>
                      {desktopView === 'compact' ? '视图 · 表格' : '视图 · 卡片'}
                    </span>
                    <ChevronDown
                      className={cn(
                        'h-3.5 w-3.5 shrink-0 text-[var(--muted-foreground)] transition-transform duration-150',
                        viewMenuOpen && 'rotate-180',
                      )}
                      aria-hidden="true"
                    />
                  </Button>
                </PopoverTrigger>
                <PopoverContent
                  align="end"
                  sideOffset={6}
                  aria-label="展示视图与显示列"
                  className="dk-col-menu flex w-[204px] flex-col overflow-hidden p-1.5"
                >
                  <div className="shrink-0 px-1.5 pt-0.5 pb-1 text-[11.5px] font-semibold text-[var(--muted-foreground)]">
                    展示方式
                  </div>
                  <div
                    role="radiogroup"
                    aria-label="桌面展示视图"
                    className="grid gap-0.5 pb-1.5"
                  >
                    <button
                      type="button"
                      role="radio"
                      aria-checked={desktopView === 'compact'}
                      onClick={() => onDesktopViewChange('compact')}
                      className={cn(
                        'flex min-h-[28px] w-full cursor-pointer items-center justify-between gap-2 rounded-lg px-2 text-[12.5px] transition-colors',
                        desktopView === 'compact'
                          ? 'bg-[var(--primary-soft)]/70 font-medium text-[var(--primary-text)]'
                          : 'text-[var(--foreground)] hover:bg-[var(--elevated)]',
                      )}
                    >
                      <span className="inline-flex items-center gap-2">
                        <Table2
                          className="h-3.5 w-3.5 shrink-0"
                          aria-hidden="true"
                        />
                        <span>表格</span>
                      </span>
                      {desktopView === 'compact' && (
                        <Check
                          className="h-3.5 w-3.5 shrink-0 text-[var(--primary)]"
                          aria-hidden="true"
                        />
                      )}
                    </button>

                    <button
                      type="button"
                      role="radio"
                      aria-checked={desktopView === 'cards'}
                      onClick={() => {
                        onDesktopViewChange('cards')
                        setViewMenuOpen(false)
                      }}
                      className={cn(
                        'flex min-h-[28px] w-full cursor-pointer items-center justify-between gap-2 rounded-lg px-2 text-[12.5px] transition-colors',
                        desktopView === 'cards'
                          ? 'bg-[var(--primary-soft)]/70 font-medium text-[var(--primary-text)]'
                          : 'text-[var(--foreground)] hover:bg-[var(--elevated)]',
                      )}
                    >
                      <span className="inline-flex items-center gap-2">
                        <LayoutGrid
                          className="h-3.5 w-3.5 shrink-0"
                          aria-hidden="true"
                        />
                        <span>卡片</span>
                      </span>
                      {desktopView === 'cards' && (
                        <Check
                          className="h-3.5 w-3.5 shrink-0 text-[var(--primary)]"
                          aria-hidden="true"
                        />
                      )}
                    </button>
                  </div>

                  {desktopView === 'compact' && (
                    <div className="border-t border-[var(--border)] pt-1.5">
                      <div className="flex shrink-0 items-center justify-between px-1.5 pb-1 text-[11.5px] font-semibold text-[var(--muted-foreground)]">
                        <span>显示列</span>
                        <span className="num-tabular rounded-full bg-[var(--elevated)] px-[7px] py-[1px] text-[11px] font-semibold text-[var(--muted-foreground)]">
                          {visibleColCount}/{columnOptions.length}
                        </span>
                      </div>

                      <div className="console-scroll grid max-h-[240px] gap-0.5 overflow-y-auto py-0.5">
                        {columnOptions.map((col) => {
                          const isChecked = col.locked
                            ? true
                            : columnVisibility[col.id] !== false
                          return (
                            <label
                              key={col.id}
                              className={cn(
                                'flex min-h-[27px] w-full items-center gap-[9px] rounded-lg px-1.5 text-[12.5px] text-[var(--foreground)] transition-colors select-none',
                                col.locked
                                  ? 'cursor-not-allowed opacity-55'
                                  : 'cursor-pointer hover:bg-[var(--elevated)]',
                              )}
                            >
                              <Checkbox
                                checked={isChecked}
                                disabled={col.locked}
                                aria-label={col.label}
                                onCheckedChange={(state) => {
                                  if (col.locked) return
                                  onToggleColumn(col.id, state === true)
                                }}
                              />
                              <span className="min-w-0 flex-1 truncate">
                                {col.label}
                              </span>
                            </label>
                          )
                        })}
                      </div>

                      {hasColumnDiff && (
                        <div className="shrink-0 border-t border-[var(--border)] pt-1">
                          <button
                            type="button"
                            onClick={onResetColumns}
                            className="flex min-h-[28px] w-full cursor-pointer items-center gap-1.5 rounded-lg px-1.5 text-[12px] text-[var(--muted-foreground)] transition-colors hover:bg-[var(--elevated)] hover:text-[var(--foreground)]"
                          >
                            <RotateCcw
                              className="h-3.5 w-3.5 shrink-0"
                              aria-hidden="true"
                            />
                            <span>恢复默认列</span>
                          </button>
                        </div>
                      )}
                    </div>
                  )}
                </PopoverContent>
              </Popover>
            </div>
          </div>
        </div>
      )}
    </section>
  )
}

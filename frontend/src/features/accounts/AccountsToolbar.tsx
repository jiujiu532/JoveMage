import { useMemo, useRef, useState } from 'react'
import {
  Activity,
  ChevronDown,
  FolderCog,
  Loader2,
  MoreHorizontal,
  Plus,
  SlidersHorizontal,
  Trash2,
  Upload,
} from 'lucide-react'
import type { AccountGroupOption } from '@/contracts/console'
import { formatChannelLabel } from '@/lib/formatters'
import type {
  AccountChannelFilter,
  AccountStatusFilter,
} from '@/lib/routes'
import { cn } from '@/lib/utils'
import { ClearFiltersButton } from '@/components/console/ClearFiltersButton'
import { ExpandableSearchInput } from '@/components/console/ExpandableSearchInput'
import { PrivacyToggleButton } from '@/components/console/PrivacyToggleButton'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { StatPills, type StatPillItem } from '@/components/console/StatPills'
import {
  TableColumnMenu,
  type TableColumnMenuOption,
} from '@/components/console/TableColumnMenu'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import {
  SearchableSelect,
  type SearchableSelectOption,
} from '@/components/ui/searchable-select'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import type { BatchProgressState } from './AccountBatchProgressModal'

export type GlobalProbeScope = 'channel' | 'all'
export type GlobalDeleteScope = 'selected' | 'filter' | 'channel' | 'all'

export interface AccountsToolbarProps {
  isMobile: boolean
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
  statsLoading: boolean
  hasLoadedData: boolean
  mobileAllChecked: boolean | 'indeterminate'
  mobileSelectDisabled: boolean
  privacyMasked: boolean
  columnOptions: readonly TableColumnMenuOption[]
  columnVisibility: Readonly<Record<string, boolean>>
  defaultColumnVisibility: Readonly<Record<string, boolean>>
  isFetching: boolean
  refreshStale: boolean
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
  onTogglePrivacyMask: () => void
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
  statsLoading,
  hasLoadedData,
  mobileAllChecked,
  mobileSelectDisabled,
  privacyMasked,
  columnOptions,
  columnVisibility,
  defaultColumnVisibility,
  isFetching,
  refreshStale,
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
  onTogglePrivacyMask,
  onToggleColumn,
  onResetColumns,
  onOpenAddModal,
  onOpenImportModal,
  onOpenGroupsModal,
  onRequestGlobalProbe,
  onRequestGlobalDelete,
  onRestoreMinimizedProgress,
}: AccountsToolbarProps) {
  const [actionsMenuOpen, setActionsMenuOpen] = useState(false)
  const searchInputRef = useRef<HTMLInputElement | null>(null)

  const groupSelectOptions = useMemo<readonly SearchableSelectOption[]>(
    () =>
      availableGroups.map((opt) => ({
        value: opt.id,
        label: opt.name,
      })),
    [availableGroups],
  )

  const channelLabel =
    channel === 'all' ? '全部渠道' : formatChannelLabel(channel)

  const searchControl = (
    <ExpandableSearchInput
      inputRef={searchInputRef}
      value={searchInput}
      ariaLabel="搜索账号"
      placeholder="搜索账号标识、ID 或分组..."
      clearLabel="清空搜索关键词"
      dataSlot="accounts-search"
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
      onChange={(nextVal) => {
        onSearchInputChange(nextVal)
        if (!isComposingRef.current) {
          onScheduleSearchCommit(nextVal)
        }
      }}
      onClear={() => {
        onSearchInputChange('')
        onCommitSearchValue('')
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
  )

  const progressRestoreChip = minimizedProgress && (
    <Button
      variant="subtle"
      size="sm"
      onClick={onRestoreMinimizedProgress}
      aria-label="展开批处理进度"
      className="h-8 gap-1.5 px-2.5 text-[12px] num-tabular"
    >
      {minimizedProgress.running && (
        <Loader2 className="size-3 animate-spin" strokeWidth={1.75} aria-hidden="true" />
      )}
      <span>
        {minimizedProgress.running
          ? `${minimizedProgress.kind === 'import' ? '导入中' : '删除中'} ${minimizedProgress.processed}/${minimizedProgress.total}`
          : `${minimizedProgress.kind === 'import' ? '导入' : '删除'}结果`}
      </span>
    </Button>
  )

  // 将低频批量导入、分组管理、额度探活与范围删除统一收纳至克制次级菜单，释放 Row 1 空间突出唯一主 CTA
  const manageActionsMenu = canManage && (
    <Popover open={actionsMenuOpen} onOpenChange={setActionsMenuOpen}>
      <PopoverTrigger asChild>
        <Button
          variant="outline"
          size="sm"
          disabled={globalBusy}
          aria-label="更多管理操作"
          className="h-8 gap-1 px-2.5 text-[12px]"
        >
          <MoreHorizontal className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
          <span>更多</span>
          <ChevronDown
            className={cn(
              'size-3.5 text-[var(--muted-foreground)] transition-transform duration-150',
              actionsMenuOpen && 'rotate-180',
            )}
            strokeWidth={1.75}
            aria-hidden="true"
          />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="end"
        sideOffset={6}
        className="w-64 space-y-2 p-2"
        aria-label="账号管理与批量操作菜单"
      >
        <div className="space-y-0.5">
          <div className="px-2 py-0.5 text-[11px] font-semibold text-[var(--muted-foreground)]">
            导入与分组
          </div>
          <button
            type="button"
            disabled={globalBusy}
            onClick={() => {
              setActionsMenuOpen(false)
              onOpenImportModal()
            }}
            className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:opacity-50"
          >
            <Upload
              className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>批量导入</span>
          </button>
          <button
            type="button"
            disabled={globalBusy}
            onClick={() => {
              setActionsMenuOpen(false)
              onOpenGroupsModal()
            }}
            className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:opacity-50"
          >
            <FolderCog
              className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>分组管理</span>
          </button>
        </div>

        <div className="space-y-0.5 border-t border-[var(--border)] pt-2">
          <div className="px-2 py-0.5 text-[11px] font-semibold text-[var(--muted-foreground)]">
            刷新额度 / 巡检探活（仅渠道或全池）
          </div>
          {channel !== 'all' && (
            <button
              type="button"
              disabled={globalBusy}
              onClick={() => {
                setActionsMenuOpen(false)
                onRequestGlobalProbe('channel')
              }}
              className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:opacity-50"
            >
              <Activity
                className="size-3.5 shrink-0 text-[var(--primary-text)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>探活当前渠道（{channelLabel}）</span>
            </button>
          )}
          <button
            type="button"
            disabled={globalBusy}
            onClick={() => {
              setActionsMenuOpen(false)
              onRequestGlobalProbe('all')
            }}
            className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:opacity-50"
          >
            <Activity
              className="size-3.5 shrink-0 text-[var(--primary-text)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>探活全池账号</span>
          </button>
        </div>

        <div className="space-y-0.5 border-t border-[var(--border)] pt-2">
          <div className="px-2 py-0.5 text-[11px] font-semibold text-[var(--status-abnormal)]">
            范围删除（每批 50 条串行）
          </div>

          <button
            type="button"
            disabled={globalBusy || selectedCount === 0}
            onClick={() => {
              setActionsMenuOpen(false)
              onRequestGlobalDelete('selected')
            }}
            className="flex w-full cursor-pointer items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-45"
          >
            <span className="flex items-center gap-2">
              <Trash2
                className="size-3.5 shrink-0 text-[var(--status-abnormal)]"
                strokeWidth={1.75}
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
              setActionsMenuOpen(false)
              onRequestGlobalDelete('filter')
            }}
            className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:opacity-50"
          >
            <Trash2
              className="size-3.5 shrink-0 text-[var(--status-abnormal)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>删除当前筛选</span>
          </button>

          {channel !== 'all' && (
            <button
              type="button"
              disabled={globalBusy}
              onClick={() => {
                setActionsMenuOpen(false)
                onRequestGlobalDelete('channel')
              }}
              className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] text-[var(--status-abnormal)] transition-colors hover:bg-[var(--status-abnormal-bg)] disabled:opacity-50"
            >
              <Trash2 className="size-3.5 shrink-0" strokeWidth={1.75} aria-hidden="true" />
              <span>删除当前渠道（{channelLabel}）</span>
            </button>
          )}

          <button
            type="button"
            disabled={globalBusy}
            onClick={() => {
              setActionsMenuOpen(false)
              onRequestGlobalDelete('all')
            }}
            className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12.5px] font-medium text-[var(--status-abnormal)] transition-colors hover:bg-[var(--status-abnormal-bg)] disabled:opacity-50"
          >
            <Trash2 className="size-3.5 shrink-0" strokeWidth={1.75} aria-hidden="true" />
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
            {searchControl}

            <Button
              variant={activeSheetFilterCount > 0 ? 'subtle' : 'secondary'}
              size="sm"
              onClick={onOpenMobileFilter}
              aria-label={
                activeSheetFilterCount > 0
                  ? `筛选（已选 ${activeSheetFilterCount} 项）`
                  : '筛选'
              }
              className="h-8 shrink-0 px-2.5"
            >
              <SlidersHorizontal
                className="size-3.5"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>筛选</span>
              {activeSheetFilterCount > 0 && (
                <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-[var(--primary)] px-1 text-[11px] font-semibold text-[var(--primary-foreground)] num-tabular">
                  {activeSheetFilterCount}
                </span>
              )}
            </Button>

            <PrivacyToggleButton
              masked={privacyMasked}
              onToggle={onTogglePrivacyMask}
              className="size-8"
            />

            <RefreshIconButton
              fetching={isFetching}
              stale={refreshStale}
              onRefresh={onManualRefresh}
              label="刷新账号列表"
            />
          </div>

          {(canManage || minimizedProgress) && (
            <div className="flex flex-wrap items-center gap-1.5">
              {progressRestoreChip}
              {manageActionsMenu}
              {canManage && (
                <Button
                  variant="primary"
                  size="sm"
                  disabled={globalBusy}
                  onClick={onOpenAddModal}
                  className="ml-auto h-8 px-3 text-[12.5px]"
                >
                  <Plus className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                  <span>添加账号</span>
                </Button>
              )}
            </div>
          )}

          <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2">
            <label className="inline-flex cursor-pointer items-center gap-2 text-[12px] font-medium text-[var(--foreground)] select-none">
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

            <div className="flex min-w-0 flex-1 items-center justify-end gap-2">
              <div
                role="status"
                aria-live="polite"
                title={scopePillTitle}
                className="min-w-0"
              >
                {hasLoadedData && (
                  <span className="sr-only">{scopePillText}</span>
                )}
                <StatPills
                  ariaLabel="账号范围统计"
                  items={statPillItems}
                  loading={statsLoading}
                />
              </div>

              <ClearFiltersButton
                visible={hasActiveFilters}
                label="清除全部筛选"
                focusAfterClearRef={searchInputRef}
                onClear={onClearAllFilters}
              />
            </div>
          </div>
        </>
      ) : (
        <div className="dk-toolbar-box space-y-2 rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2.5 shadow-[var(--shadow-sm)] [@media(max-height:480px)]:space-y-1 [@media(max-height:480px)]:py-1">
          {/* DawmUI 四象限工具栏 Row 1：左 .dk-tb-filters 筛选簇，右 .dk-tb-actions 收紧次级菜单 + 唯一实心赤陶主 CTA */}
          <div className="flex flex-wrap items-center gap-2">
            <div className="dk-tb-filters flex min-w-0 flex-1 flex-wrap items-center gap-2">
              {searchControl}

              <Select
                value={status}
                onValueChange={(value) =>
                  onStatusChange(value as AccountStatusFilter)
                }
              >
                <SelectTrigger
                  size="sm"
                  filtered={status !== 'all'}
                  aria-label="筛选状态"
                  className="w-[100px] shrink-0 px-2.5 text-[12.5px] lg:w-[110px]"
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
                  size="sm"
                  filtered={channel !== 'all'}
                  aria-label="筛选渠道"
                  className="w-[104px] shrink-0 px-2.5 text-[12.5px] lg:w-[118px]"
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

              <SearchableSelect
                value={group}
                onValueChange={onGroupChange}
                options={groupSelectOptions}
                allOption={{ value: 'all', label: '全部分组' }}
                searchThreshold={8}
                placeholder="全部分组"
                searchPlaceholder="搜索分组…"
                emptyText="无匹配分组"
                ariaLabel="筛选分组"
                title={selectedGroupName}
                filtered={group !== 'all'}
                className="w-[126px] shrink-0 lg:w-[148px]"
              />

              <ClearFiltersButton
                visible={hasActiveFilters}
                label="清除全部筛选"
                focusAfterClearRef={searchInputRef}
                onClear={onClearAllFilters}
              />
            </div>

            {(canManage || minimizedProgress) && (
              <div className="dk-tb-actions ml-auto flex shrink-0 items-center gap-1.5">
                {progressRestoreChip}
                {manageActionsMenu}
                {canManage && (
                  <Button
                    variant="primary"
                    size="sm"
                    disabled={globalBusy}
                    onClick={onOpenAddModal}
                    className="h-8 px-3 text-[12.5px]"
                  >
                    <Plus className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                    <span>添加账号</span>
                  </Button>
                )}
              </div>
            )}
          </div>

          {/* DawmUI 四象限工具栏 Row 2：左结果集 StatPills，右维护簇严格按 脱敏眼 → 刷新 → 列显隐 排序 */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div role="status" aria-live="polite" title={scopePillTitle}>
              {hasLoadedData && <span className="sr-only">{scopePillText}</span>}
              <StatPills
                ariaLabel="账号范围统计"
                items={statPillItems}
                loading={statsLoading}
              />
            </div>

            <div className="dk-toolbar-maint ml-auto flex shrink-0 items-center gap-1.5">
              <PrivacyToggleButton
                masked={privacyMasked}
                onToggle={onTogglePrivacyMask}
              />

              <RefreshIconButton
                compact
                fetching={isFetching}
                stale={refreshStale}
                onRefresh={onManualRefresh}
                label="刷新账号列表"
              />

              <TableColumnMenu
                columns={columnOptions}
                visible={columnVisibility}
                defaultVisible={defaultColumnVisibility}
                onToggle={onToggleColumn}
                onReset={onResetColumns}
              />
            </div>
          </div>
        </div>
      )}
    </section>
  )
}

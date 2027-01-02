import { useMemo, useRef, useState, type MutableRefObject } from 'react'
import {
  createColumnHelper,
  flexRender,
  getCoreRowModel,
  useReactTable,
} from '@tanstack/react-table'
import {
  Activity,
  Ban,
  CheckCircle2,
  Eye,
  FolderInput,
  KeyRound,
  MoreHorizontal,
  Power,
  RefreshCw,
  Settings2,
  Snowflake,
  Trash2,
} from 'lucide-react'
import type {
  AccountJobAction,
  AccountQuota,
  AccountRecord,
} from '@/contracts/console'
import {
  formatChannelLabel,
  formatRouteLineLabel,
  formatUtc8DateTime,
} from '@/lib/formatters'
import { cn } from '@/lib/utils'
import { MicroCopyButton } from '@/components/console/CollapsibleErrorBar'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import { AccountStatusBadge } from '@/components/ui/status-badge'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'

export interface AccountsTableProps {
  items: readonly AccountRecord[]
  selectedIds: ReadonlySet<string>
  isMidNarrow: boolean
  isInitialLoading: boolean
  showSkeleton: boolean
  privacyMasked?: boolean
  canManage?: boolean
  /** 仅标记当前正在执行同步单行操作的账号 ID 集合，绝不锁死整页或其它账号 */
  busyAccountIds?: ReadonlySet<string>
  /** 兼容旧全局忙锁回退（如旧同步批处理运行中） */
  rowBusy?: boolean
  /** 宽表可选列显隐（quota / group / lastCheckedAt），默认全显 */
  columnVisibility?: Readonly<Record<string, boolean>>
  onToggleRow: (id: string, checked: boolean, shiftKey: boolean) => void
  onToggleAllPage: (checked: boolean) => void
  onOpenDetail: (id: string) => void
  onOpenSettings?: (id: string) => void
  onOpenCredentials?: (id: string) => void
  onToggleStatus?: (item: AccountRecord) => void
  onClearCooldown?: (item: AccountRecord) => void
  /** C02 Scope 3 统一单账号六动作入口（更新额度 / 刷新凭据 / 启用 / 禁用 / 分组 / 删除） */
  onRequestSingleJob?: (action: AccountJobAction, item: AccountRecord) => void
  /** 旧同步回退回调（当数据源未装配 C02 作业接口时使用） */
  onRequestRefresh?: (item: AccountRecord) => void
  onRequestDelete?: (item: AccountRecord) => void
}

interface AccountsTableMeta {
  selectedIds: ReadonlySet<string>
  headerChecked: boolean | 'indeterminate'
  headerDisabled: boolean
  privacyMasked: boolean
  canManage: boolean
  rowBusy: boolean
  busyAccountIds?: ReadonlySet<string>
  shiftKeyRef: MutableRefObject<boolean>
  onToggleRow: (id: string, checked: boolean, shiftKey: boolean) => void
  onToggleAllPage: (checked: boolean) => void
  onOpenDetail: (id: string) => void
  onOpenSettings?: (id: string) => void
  onOpenCredentials?: (id: string) => void
  onToggleStatus?: (item: AccountRecord) => void
  onClearCooldown?: (item: AccountRecord) => void
  onRequestSingleJob?: (action: AccountJobAction, item: AccountRecord) => void
  onRequestRefresh?: (item: AccountRecord) => void
  onRequestDelete?: (item: AccountRecord) => void
}

const columnHelper = createColumnHelper<AccountRecord>()

function formatChannelRoute(item: AccountRecord): string {
  if (item.channel === 'chatgpt') {
    return `${formatChannelLabel(item.channel)} · ${formatRouteLineLabel(item.routeLine)}`
  }
  return formatChannelLabel(item.channel)
}

function QuotaDisplay({ quota }: { quota: AccountQuota }) {
  if (quota.kind === 'unlimited') {
    return (
      <span className="inline-flex h-[22px] items-center rounded-[6px] bg-[var(--primary-soft)] px-2 text-[12px] font-medium text-[var(--primary-text)] whitespace-nowrap">
        {quota.label}
      </span>
    )
  }
  if (quota.kind === 'unknown') {
    return (
      <span className="inline-flex h-[22px] items-center rounded-[6px] bg-[var(--status-disabled-bg)] px-2 text-[12px] text-[var(--status-disabled)] whitespace-nowrap">
        {quota.label}
      </span>
    )
  }
  const isZero = (quota.remaining ?? 0) === 0
  return (
    <span
      className={cn(
        'text-[13px] num-tabular whitespace-nowrap',
        isZero
          ? 'font-semibold text-[var(--status-limited)]'
          : 'font-medium text-[var(--foreground)]',
      )}
    >
      {quota.label}
    </span>
  )
}

function AccountRowMoreMenu({
  item,
  disabled,
  privacyMasked,
  onOpenSettings,
  onOpenCredentials,
  onClearCooldown,
  onRequestSingleJob,
  onRequestRefresh,
  onRequestDelete,
}: {
  item: AccountRecord
  disabled: boolean
  privacyMasked: boolean
  onOpenSettings?: (id: string) => void
  onOpenCredentials?: (id: string) => void
  onClearCooldown?: (item: AccountRecord) => void
  onRequestSingleJob?: (action: AccountJobAction, item: AccountRecord) => void
  onRequestRefresh?: (item: AccountRecord) => void
  onRequestDelete?: (item: AccountRecord) => void
}) {
  const [open, setOpen] = useState(false)
  const triggerRef = useRef<HTMLButtonElement | null>(null)
  const openingOverlayRef = useRef(false)

  const targetLabel = privacyMasked ? item.id : item.identifier

  const runOverlayAction = (fn: () => void) => {
    openingOverlayRef.current = true
    // 先将焦点交回常驻按钮，避免 Popover 卸载导致确认弹窗/抽屉捕获已分离节点
    triggerRef.current?.focus({ preventScroll: true })
    setOpen(false)
    fn()
  }

  return (
    <Popover
      open={open}
      onOpenChange={(nextOpen) => {
        if (nextOpen) {
          openingOverlayRef.current = false
        }
        setOpen(nextOpen)
      }}
    >
      <PopoverTrigger asChild>
        <Button
          ref={triggerRef}
          variant="ghost"
          size="icon-sm"
          disabled={disabled}
          data-account-more-trigger={item.id}
          title="单账号操作"
          aria-label={`更多操作 ${targetLabel}`}
          className="size-8 hover:text-[var(--foreground)]"
        >
          <MoreHorizontal
            className="size-3.5"
            strokeWidth={1.75}
            aria-hidden="true"
          />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="end"
        sideOffset={4}
        className="w-44 p-1"
        aria-label={`账号 ${targetLabel} 更多操作`}
        onCloseAutoFocus={(event) => {
          if (openingOverlayRef.current) {
            event.preventDefault()
            openingOverlayRef.current = false
          }
        }}
      >
        {/* C02 Scope 3：单账号菜单直达全部六项作业（更新额度 / 刷新凭据 / 启用 / 禁用 / 分组 / 删除） */}
        {onRequestSingleJob ? (
          <>
            <button
              type="button"
              disabled={disabled}
              onClick={() =>
                runOverlayAction(() => onRequestSingleJob('probe', item))
              }
              className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Activity
                className="size-3.5 shrink-0 text-[var(--primary-text)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>更新额度</span>
            </button>

            <button
              type="button"
              disabled={disabled}
              onClick={() =>
                runOverlayAction(() => onRequestSingleJob('refresh', item))
              }
              className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
            >
              <RefreshCw
                className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>刷新凭据</span>
            </button>

            <button
              type="button"
              disabled={disabled}
              onClick={() =>
                runOverlayAction(() => onRequestSingleJob('enable', item))
              }
              className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
            >
              <CheckCircle2
                className="size-3.5 shrink-0 text-[var(--status-normal)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>启用</span>
            </button>

            <button
              type="button"
              disabled={disabled}
              onClick={() =>
                runOverlayAction(() => onRequestSingleJob('disable', item))
              }
              className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Ban
                className="size-3.5 shrink-0 text-[var(--status-limited)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>禁用</span>
            </button>

            <button
              type="button"
              disabled={disabled}
              onClick={() =>
                runOverlayAction(() => onRequestSingleJob('group', item))
              }
              className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
            >
              <FolderInput
                className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>分组</span>
            </button>

            <div className="my-1 border-t border-[var(--border)]" />
          </>
        ) : (
          onRequestRefresh && (
            <button
              type="button"
              disabled={disabled}
              onClick={() => runOverlayAction(() => onRequestRefresh(item))}
              className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
            >
              <RefreshCw
                className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>刷新凭据</span>
            </button>
          )
        )}

        {onClearCooldown && (
          <button
            type="button"
            disabled={disabled}
            onClick={() => {
              setOpen(false)
              onClearCooldown(item)
            }}
            className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
          >
            <Snowflake
              className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>解除冷却</span>
          </button>
        )}

        {onOpenSettings && (
          <button
            type="button"
            disabled={disabled}
            onClick={() => runOverlayAction(() => onOpenSettings(item.id))}
            className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
          >
            <Settings2
              className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>账号设置</span>
          </button>
        )}

        {onOpenCredentials && (
          <button
            type="button"
            disabled={disabled}
            onClick={() => runOverlayAction(() => onOpenCredentials(item.id))}
            className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--foreground)] transition-colors hover:bg-[var(--elevated)] disabled:cursor-not-allowed disabled:opacity-50"
          >
            <KeyRound
              className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>凭据管理</span>
          </button>
        )}

        {(onRequestSingleJob || onRequestDelete) && (
          <>
            <div className="my-1 border-t border-[var(--border)]" />
            <button
              type="button"
              disabled={disabled}
              onClick={() =>
                runOverlayAction(() => {
                  if (onRequestSingleJob) {
                    onRequestSingleJob('delete', item)
                  } else {
                    onRequestDelete?.(item)
                  }
                })
              }
              className="flex w-full cursor-pointer items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-[12.5px] text-[var(--status-abnormal)] transition-colors hover:bg-[var(--status-abnormal-bg)] disabled:cursor-not-allowed disabled:opacity-50"
            >
              <Trash2
                className="size-3.5 shrink-0"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>删除</span>
            </button>
          </>
        )}
      </PopoverContent>
    </Popover>
  )
}

/**
 * 静态列定义：通过 table.options.meta 读取动态选择态与回调，
 * 避免勾选状态变化导致 flexRender 重新挂载单元格并丢失键盘焦点。
 */
const ACCOUNT_COLUMNS = [
  columnHelper.display({
    id: 'select',
    header: ({ table }) => {
      const meta = table.options.meta as AccountsTableMeta
      return (
        <div className="flex items-center justify-center">
          <Checkbox
            checked={meta.headerChecked}
            disabled={meta.headerDisabled}
            aria-label="全选本页账号"
            onCheckedChange={(checked) => {
              meta.onToggleAllPage(checked === true)
            }}
          />
        </div>
      )
    },
    cell: ({ row, table }) => {
      const meta = table.options.meta as AccountsTableMeta
      const item = row.original
      const isSelected = meta.selectedIds.has(item.id)
      const labelTarget = meta.privacyMasked ? item.id : item.identifier
      return (
        <div className="flex items-center justify-center">
          <Checkbox
            checked={isSelected}
            aria-label={`选择账号 ${labelTarget}`}
            onClick={(event) => {
              meta.shiftKeyRef.current = event.shiftKey
            }}
            onCheckedChange={(checked) => {
              const withShift = meta.shiftKeyRef.current
              meta.shiftKeyRef.current = false
              meta.onToggleRow(item.id, checked === true, withShift)
            }}
          />
        </div>
      )
    },
  }),
  columnHelper.accessor('identifier', {
    header: '账号',
    cell: ({ row, table }) => {
      const meta = table.options.meta as AccountsTableMeta
      const item = row.original
      // A06：固定宽度容器 + 常驻 MicroCopyButton，切换打码不抖动列宽、行高稳守 52px，打码态点击仍复制完整邮箱/账号
      return (
        <div className="dk-copyable w-[195px] lg:w-[230px] xl:w-[280px]">
          <span
            data-sensitive=""
            className="min-w-0 flex-1 truncate text-[13px] font-medium text-[var(--foreground)]"
            title={meta.privacyMasked ? undefined : item.identifier}
          >
            {item.identifier}
          </span>
          <MicroCopyButton
            value={item.identifier}
            label={
              meta.privacyMasked
                ? `复制账号 ${item.id}`
                : `复制账号 ${item.identifier}`
            }
            copiedText="已复制账号"
          />
        </div>
      )
    },
  }),
  columnHelper.display({
    id: 'channelRoute',
    header: '渠道 / 线路',
    cell: ({ row }) => {
      const item = row.original
      return (
        <span className="inline-flex h-[22px] items-center rounded-[6px] bg-[var(--elevated)]/80 px-2 text-[12px] font-medium text-[var(--foreground)] whitespace-nowrap">
          {formatChannelRoute(item)}
        </span>
      )
    },
  }),
  columnHelper.accessor('status', {
    header: '状态',
    cell: ({ row }) => <AccountStatusBadge status={row.original.status} />,
  }),
  columnHelper.accessor('quota', {
    header: '额度 / 积分',
    cell: ({ row }) => <QuotaDisplay quota={row.original.quota} />,
  }),
  columnHelper.accessor('group', {
    header: '分组',
    cell: ({ row }) => (
      <div
        className="max-w-[125px] truncate text-[13px] text-[var(--muted-foreground)] lg:max-w-[155px] xl:max-w-[210px]"
        title={row.original.group}
      >
        {row.original.group}
      </div>
    ),
  }),
  columnHelper.accessor('lastCheckedAt', {
    header: '上次检测',
    cell: ({ row }) => {
      const value = row.original.lastCheckedAt
      const display = value ? formatUtc8DateTime(value) : '不可用'
      return (
        <span
          className="text-[12px] text-[var(--muted-foreground)] num-tabular whitespace-nowrap"
          title={value ?? '不可用'}
        >
          {display}
        </span>
      )
    },
  }),
  columnHelper.display({
    id: 'actions',
    header: '操作',
    cell: ({ row, table }) => {
      const meta = table.options.meta as AccountsTableMeta
      const item = row.original
      const labelTarget = meta.privacyMasked ? item.id : item.identifier
      const isDisabledStatus = item.status === 'disabled'
      const isThisRowBusy =
        meta.rowBusy || Boolean(meta.busyAccountIds?.has(item.id))

      if (!meta.canManage) {
        return (
          <Button
            variant="ghost"
            size="icon-sm"
            title="查看详情"
            data-account-detail-trigger={item.id}
            aria-label={`查看 ${labelTarget} 详情`}
            onClick={() => meta.onOpenDetail(item.id)}
            className="size-8 hover:text-[var(--primary-text)]"
          >
            <Eye className="size-4" strokeWidth={1.75} aria-hidden="true" />
          </Button>
        )
      }

      return (
        <div className="inline-flex items-center justify-center gap-1">
          <Tooltip>
            <TooltipTrigger asChild>
              <Button
                variant="ghost"
                size="icon-sm"
                data-account-detail-trigger={item.id}
                aria-label={`查看 ${labelTarget} 详情`}
                onClick={() => meta.onOpenDetail(item.id)}
                className="size-8 hover:text-[var(--primary-text)]"
              >
                <Eye className="size-4" strokeWidth={1.75} aria-hidden="true" />
              </Button>
            </TooltipTrigger>
            <TooltipContent side="bottom">查看详情</TooltipContent>
          </Tooltip>

          {meta.onToggleStatus && (
            <Tooltip>
              <TooltipTrigger asChild>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  disabled={isThisRowBusy}
                  aria-label={
                    isDisabledStatus
                      ? `启用账号 ${labelTarget}`
                      : `禁用账号 ${labelTarget}`
                  }
                  onClick={() => meta.onToggleStatus?.(item)}
                  className={cn(
                    'size-8',
                    isDisabledStatus
                      ? 'hover:text-[var(--status-normal)]'
                      : 'hover:text-[var(--status-limited)]',
                  )}
                >
                  <Power
                    className="size-4"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                </Button>
              </TooltipTrigger>
              <TooltipContent side="bottom">
                {isDisabledStatus ? '启用账号' : '禁用账号'}
              </TooltipContent>
            </Tooltip>
          )}

          <AccountRowMoreMenu
            item={item}
            disabled={isThisRowBusy}
            privacyMasked={meta.privacyMasked}
            onOpenSettings={meta.onOpenSettings}
            onOpenCredentials={meta.onOpenCredentials}
            onClearCooldown={meta.onClearCooldown}
            onRequestSingleJob={meta.onRequestSingleJob}
            onRequestRefresh={meta.onRequestRefresh}
            onRequestDelete={meta.onRequestDelete}
          />
        </div>
      )
    },
  }),
]

export function AccountsTable({
  items,
  selectedIds,
  isMidNarrow,
  isInitialLoading,
  showSkeleton,
  privacyMasked = false,
  canManage = false,
  busyAccountIds,
  rowBusy = false,
  columnVisibility: userColumnVisibility,
  onToggleRow,
  onToggleAllPage,
  onOpenDetail,
  onOpenSettings,
  onOpenCredentials,
  onToggleStatus,
  onClearCooldown,
  onRequestSingleJob,
  onRequestRefresh,
  onRequestDelete,
}: AccountsTableProps) {
  const shiftKeyRef = useRef(false)

  const tableData = useMemo(() => [...items], [items])

  const allSelected = items.length > 0 && selectedIds.size === items.length
  const someSelected = selectedIds.size > 0 && !allSelected
  const headerChecked: boolean | 'indeterminate' = allSelected
    ? true
    : someSelected
      ? 'indeterminate'
      : false

  const columnVisibility = useMemo(
    () => ({
      quota: userColumnVisibility?.quota !== false,
      group: !isMidNarrow && userColumnVisibility?.group !== false,
      lastCheckedAt:
        !isMidNarrow && userColumnVisibility?.lastCheckedAt !== false,
    }),
    [isMidNarrow, userColumnVisibility],
  )

  const meta: AccountsTableMeta = {
    selectedIds,
    headerChecked,
    headerDisabled: items.length === 0 || isInitialLoading,
    privacyMasked,
    canManage,
    rowBusy,
    busyAccountIds,
    shiftKeyRef,
    onToggleRow,
    onToggleAllPage,
    onOpenDetail,
    onOpenSettings,
    onOpenCredentials,
    onToggleStatus,
    onClearCooldown,
    onRequestSingleJob,
    onRequestRefresh,
    onRequestDelete,
  }

  // TanStack Table v8 仅负责呈现已分页数据，不做客户端二次分页或过滤
  // eslint-disable-next-line react-hooks/incompatible-library
  const table = useReactTable({
    data: tableData,
    columns: ACCOUNT_COLUMNS,
    state: {
      columnVisibility,
    },
    meta,
    getCoreRowModel: getCoreRowModel(),
    getRowId: (row) => row.id,
  })

  return (
    <table className="w-full shrink-0 border-separate border-spacing-0 text-left">
      <thead className="sticky top-0 z-10 bg-[var(--card)] shadow-[inset_0_-1px_0_var(--border)]">
        {table.getHeaderGroups().map((headerGroup) => (
          <tr key={headerGroup.id}>
            {headerGroup.headers.map((header) => (
              <th
                key={header.id}
                scope="col"
                className={cn(
                  'h-10 bg-[var(--card)] px-3.5 text-[12px] font-medium tracking-wide text-[var(--muted-foreground)] whitespace-nowrap shadow-[inset_0_-1px_0_var(--border)]',
                  header.id === 'select' && 'w-11 px-2 text-center',
                  header.id === 'actions' &&
                    cn(
                      'dk-col-pin px-2.5 text-center [thead_&]:bg-[var(--card)]',
                      canManage ? 'w-[120px]' : 'w-14',
                    ),
                )}
              >
                {header.isPlaceholder
                  ? null
                  : flexRender(
                      header.column.columnDef.header,
                      header.getContext(),
                    )}
              </th>
            ))}
          </tr>
        ))}
      </thead>

      <tbody>
        {isInitialLoading
          ? showSkeleton &&
            Array.from({ length: 6 }, (_, idx) => (
              <tr
                key={idx}
                data-skeleton="true"
                aria-hidden="true"
                className="dk-sticky-row h-[52px] [&:not(:last-child)>td]:border-b"
              >
                {table.getVisibleLeafColumns().map(({ id }) => (
                  <td
                    key={id}
                    className={cn(
                      'h-[52px] border-[var(--border)] px-3.5 py-2.5 align-middle',
                      id === 'select' && 'w-11 px-2 text-center',
                      id === 'actions' && 'dk-col-pin px-2.5 text-center',
                    )}
                  >
                    <div
                      className={cn(
                        'console-skeleton h-4 rounded',
                        id === 'select' || id === 'actions'
                          ? 'mx-auto w-4'
                          : 'w-3/4',
                      )}
                    />
                  </td>
                ))}
              </tr>
            ))
          : table.getRowModel().rows.map((row) => {
              const isSelected = selectedIds.has(row.original.id)
              return (
                <tr
                  key={row.id}
                  data-account-row={row.original.id}
                  data-selected={isSelected ? 'true' : undefined}
                  className="dk-sticky-row h-[52px] transition-colors [&:not(:last-child)>td]:border-b"
                >
                  {row.getVisibleCells().map((cell) => (
                    <td
                      key={cell.id}
                      className={cn(
                        'h-[52px] border-[var(--border)] px-3.5 py-2.5 align-middle',
                        cell.column.id === 'select' && 'w-11 px-2 text-center',
                        cell.column.id === 'actions' &&
                          'dk-col-pin px-2.5 text-center',
                      )}
                    >
                      {flexRender(
                        cell.column.columnDef.cell,
                        cell.getContext(),
                      )}
                    </td>
                  ))}
                </tr>
              )
            })}
      </tbody>
    </table>
  )
}

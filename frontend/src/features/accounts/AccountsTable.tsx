import { useMemo, useRef, type MutableRefObject } from 'react'
import {
  createColumnHelper,
  flexRender,
  getCoreRowModel,
  useReactTable,
} from '@tanstack/react-table'
import { Eye } from 'lucide-react'
import type { AccountQuota, AccountRecord } from '@/contracts/console'
import {
  formatChannelLabel,
  formatRouteLineLabel,
  formatUtc8DateTime,
} from '@/lib/formatters'
import { cn } from '@/lib/utils'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { AccountStatusBadge } from '@/components/ui/status-badge'

export interface AccountsTableProps {
  items: readonly AccountRecord[]
  selectedIds: ReadonlySet<string>
  isMidNarrow: boolean
  isInitialLoading: boolean
  showSkeleton: boolean
  /** 宽表可选列显隐（quota / group / lastCheckedAt），默认全显 */
  columnVisibility?: Readonly<Record<string, boolean>>
  onToggleRow: (id: string, checked: boolean, shiftKey: boolean) => void
  onToggleAllPage: (checked: boolean) => void
  onOpenDetail: (id: string) => void
}

interface AccountsTableMeta {
  selectedIds: ReadonlySet<string>
  headerChecked: boolean | 'indeterminate'
  headerDisabled: boolean
  shiftKeyRef: MutableRefObject<boolean>
  onToggleRow: (id: string, checked: boolean, shiftKey: boolean) => void
  onToggleAllPage: (checked: boolean) => void
  onOpenDetail: (id: string) => void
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
      return (
        <div className="flex items-center justify-center">
          <Checkbox
            checked={isSelected}
            aria-label={`选择账号 ${item.identifier}`}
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
    header: '账号标识',
    cell: ({ row }) => {
      const item = row.original
      return (
        <div
          className="max-w-[175px] truncate text-[13px] font-medium text-[var(--foreground)] lg:max-w-[205px] xl:max-w-[260px]"
          title={item.identifier}
        >
          {item.identifier}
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
        className="max-w-[125px] lg:max-w-[155px] xl:max-w-[210px] truncate text-[13px] text-[var(--muted-foreground)]"
        title={row.original.group}
      >
        {row.original.group}
      </div>
    ),
  }),
  columnHelper.accessor('lastCheckedAt', {
    header: '最近核检',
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
      return (
        <Button
          variant="ghost"
          size="icon-sm"
          title="查看详情"
          data-account-detail-trigger={item.id}
          aria-label={`查看 ${item.identifier} 详情`}
          onClick={() => meta.onOpenDetail(item.id)}
          className="size-7 hover:text-[var(--primary-text)]"
        >
          <Eye className="size-4" aria-hidden="true" />
        </Button>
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
  columnVisibility: userColumnVisibility,
  onToggleRow,
  onToggleAllPage,
  onOpenDetail,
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
    shiftKeyRef,
    onToggleRow,
    onToggleAllPage,
    onOpenDetail,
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
      <thead>
        {table.getHeaderGroups().map((headerGroup) => (
          <tr key={headerGroup.id}>
            {headerGroup.headers.map((header) => (
              <th
                key={header.id}
                scope="col"
                className={cn(
                  'sticky top-0 z-10 h-9 border-b border-[var(--border)] bg-[var(--elevated)] px-2.5 text-[12px] font-medium text-[var(--muted-foreground)] whitespace-nowrap',
                  header.id === 'select' && 'w-10 px-2 text-center',
                  header.id === 'actions' &&
                    'right-0 z-20 w-14 border-l [border-left-style:dashed] px-2 text-center',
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
        {isInitialLoading ? (
          showSkeleton && Array.from({ length: 6 }, (_, idx) => (
            <tr key={idx} aria-hidden="true">
              {table.getVisibleLeafColumns().map(({ id }) => (
                <td key={id} className="h-10 border-b border-[var(--border)] px-2.5">
                  <div className={cn(
                    'console-skeleton h-4 rounded',
                    id === 'select' || id === 'actions' ? 'mx-auto w-4' : 'w-3/4',
                  )} />
                </td>
              ))}
            </tr>
          ))
        ) : (
          table.getRowModel().rows.map((row) => {
            const isSelected = selectedIds.has(row.original.id)
            return (
              <tr
                key={row.id}
                data-selected={isSelected ? 'true' : undefined}
                className={cn(
                  'group/row transition-colors [&:not(:last-child)>td]:border-b',
                  isSelected
                    ? 'bg-[var(--primary-soft)]/50'
                    : 'hover:bg-[var(--hover)]',
                )}
              >
                {row.getVisibleCells().map((cell) => (
                  <td
                    key={cell.id}
                    className={cn(
                      'h-10 border-[var(--border)] px-2.5 py-1 align-middle',
                      cell.column.id === 'select' && 'w-10 px-2 text-center',
                      cell.column.id === 'actions' &&
                        cn(
                          'sticky right-0 z-[2] border-l [border-left-style:dashed] px-2 text-center transition-colors',
                          isSelected
                            ? 'bg-[var(--elevated)]'
                            : 'bg-[var(--card)] group-hover/row:bg-[var(--elevated)]',
                        ),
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
          })
        )}
      </tbody>
    </table>
  )
}

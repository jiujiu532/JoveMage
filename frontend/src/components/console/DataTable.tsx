import {
  flexRender,
  getCoreRowModel,
  useReactTable,
  type ColumnDef,
  type RowData,
  type VisibilityState,
} from '@tanstack/react-table'
import type { HTMLAttributes, ReactNode } from 'react'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { cn } from '@/lib/utils'
import { EmptyState } from './EmptyState'

export interface DataTableColumnMeta {
  /** 最右侧操作列不透明双底色粘滞（.dk-col-pin），横向滚动时绝不透底穿帮。 */
  readonly pinRight?: boolean
  readonly headClassName?: string
  readonly cellClassName?: string
}

function columnMetaOf(meta: unknown): DataTableColumnMeta | undefined {
  return typeof meta === 'object' && meta !== null
    ? (meta as DataTableColumnMeta)
    : undefined
}

export interface DataTableProps<TData extends RowData> {
  /** 列定义需保持引用稳定（useMemo），否则行模型每次渲染都会重建。 */
  readonly columns: ColumnDef<TData, unknown>[]
  readonly data: TData[]
  /** 可选列显隐映射（直接对接 usePersistedColumnVisibility）。 */
  readonly columnVisibility?: VisibilityState
  /** 加载中：150ms 延迟后渲染骨架行，不使用整页 spinner。 */
  readonly loading?: boolean
  /** 调用方已完成 150ms 延迟判定时置 true，立即渲染骨架避免双重延迟。 */
  readonly immediateSkeleton?: boolean
  readonly skeletonRows?: number
  /** 空数据时展示的内容，默认居中渲染表内 EmptyState。 */
  readonly empty?: ReactNode
  readonly emptyTitle?: string
  readonly emptyDescription?: string
  readonly getRowId?: (row: TData, index: number) => string
  /** 选中行标记：赋予 data-selected="true"，联动 .dk-sticky-row 与 .dk-col-pin 柔底高亮与左竖条。 */
  readonly isRowSelected?: (row: TData) => boolean
  readonly onRowClick?: (row: TData) => void
  /** 可选为每行附加自定义属性（如 data-* 锚点）。 */
  readonly getRowProps?: (row: TData) => HTMLAttributes<HTMLTableRowElement>
  /** 列表页固定头部 + 内部独立滚动模式：自身作为唯一滚动容器且表头不透明吸顶。 */
  readonly stickyHeader?: boolean
  /** 通透无框模式：直接铺在主画布内，去掉内层二次圆角边框与阴影，配合底部通栏分界线分页器。 */
  readonly bare?: boolean
  /** 表级隐私脱敏态：启用后容器写入 data-privacy="masked"，自动模糊所有 [data-sensitive] 单元。 */
  readonly privacyMasked?: boolean
  /** 一体化底栏（如卡片内嵌分页器）。 */
  readonly footer?: ReactNode
  readonly ariaLabel?: string
  readonly tableClassName?: string
  readonly className?: string
}

/**
 * 统一数据表原语（基于 @tanstack/react-table v8）：
 * - 通透吸顶表头（bg-[var(--card)] + inset 1px 底线）、h-9 行高、双底色 .dk-col-pin 粘滞操作列；
 * - 150ms 延迟骨架行、选中行联动、空态保留表头并居中渲染 EmptyState。
 */
export function DataTable<TData extends RowData>({
  columns,
  data,
  columnVisibility,
  loading = false,
  immediateSkeleton = false,
  skeletonRows = 8,
  empty,
  emptyTitle = '暂无数据',
  emptyDescription,
  getRowId,
  isRowSelected,
  onRowClick,
  getRowProps,
  stickyHeader = false,
  bare = false,
  privacyMasked = false,
  footer,
  ariaLabel,
  tableClassName,
  className,
}: DataTableProps<TData>) {
  // eslint-disable-next-line react-hooks/incompatible-library -- @tanstack/react-table v8 标准入口
  const table = useReactTable({
    data,
    columns,
    state: columnVisibility ? { columnVisibility } : undefined,
    getCoreRowModel: getCoreRowModel(),
    getRowId,
  })

  const headerGroups = table.getHeaderGroups()
  const rows = table.getRowModel().rows
  const leafColumns = table.getVisibleLeafColumns()
  const headerSurface = bare ? 'bg-[var(--canvas)]' : 'bg-[var(--card)]'
  const delayedSkeleton = useDelayedLoading(loading && !immediateSkeleton, 150)
  const showSkeleton = loading && (immediateSkeleton || delayedSkeleton)

  return (
    <div
      data-slot="data-table"
      data-bare={bare ? 'true' : 'false'}
      data-privacy={privacyMasked ? 'masked' : undefined}
      aria-busy={loading || undefined}
      className={cn(
        'flex w-full flex-col overflow-hidden',
        bare
          ? 'bg-transparent'
          : 'rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)]',
        stickyHeader && 'min-h-0 flex-1',
        className,
      )}
    >
      <div
        className={cn(
          stickyHeader
            ? 'console-scroll flex min-h-0 flex-1 flex-col overflow-auto'
            : 'console-scroll overflow-x-auto',
        )}
      >
        <table
          aria-label={ariaLabel}
          className={cn(
            'w-full caption-bottom border-separate border-spacing-0 text-[13px]',
            tableClassName,
          )}
        >
          <thead
            className={cn(
              stickyHeader
                ? `sticky top-0 z-10 ${headerSurface}`
                : `${headerSurface}`,
            )}
          >
            {headerGroups.map((group) => (
              <tr key={group.id}>
                {group.headers.map((header) => {
                  const meta = columnMetaOf(header.column.columnDef.meta)
                  return (
                    <th
                      key={header.id}
                      scope="col"
                      className={cn(
                        'h-9 border-b border-[var(--border)] px-3 text-left align-middle text-[12px] font-medium tracking-wide whitespace-nowrap text-[var(--muted-foreground)]',
                        headerSurface,
                        meta?.pinRight && 'dk-col-pin',
                        meta?.pinRight && !bare && '[thead_&]:bg-[var(--card)]',
                        meta?.headClassName,
                      )}
                    >
                      {header.isPlaceholder
                        ? null
                        : flexRender(
                            header.column.columnDef.header,
                            header.getContext(),
                          )}
                    </th>
                  )
                })}
              </tr>
            ))}
          </thead>
          <tbody>
            {loading
              ? showSkeleton
                ? Array.from({ length: skeletonRows }, (_, rowIndex) => (
                    <tr
                      key={`skeleton-${rowIndex}`}
                      data-skeleton="true"
                      className="dk-sticky-row h-9 [&>td]:border-b [&>td]:border-[var(--border)] last:[&>td]:border-b-0"
                    >
                      {leafColumns.map((column, cellIndex) => {
                        const meta = columnMetaOf(column.columnDef.meta)
                        return (
                          <td
                            key={`skeleton-${rowIndex}-${column.id ?? cellIndex}`}
                            className={cn(
                              'h-9 px-3 align-middle whitespace-nowrap',
                              meta?.pinRight && 'dk-col-pin',
                              meta?.cellClassName,
                            )}
                          >
                            <div
                              className="console-skeleton h-3.5 w-full max-w-32 rounded"
                              aria-hidden="true"
                            />
                          </td>
                        )
                      })}
                    </tr>
                  ))
                : null
              : rows.map((row) => {
                  const selected = isRowSelected
                    ? isRowSelected(row.original)
                    : false
                  const extraRowProps = getRowProps?.(row.original)
                  const {
                    className: extraClassName,
                    onClick: extraOnClick,
                    ...restRowProps
                  } = extraRowProps ?? {}
                  return (
                    <tr
                      key={row.id}
                      {...restRowProps}
                      data-selected={selected ? 'true' : undefined}
                      className={cn(
                        'dk-sticky-row h-9 transition-colors [&>td]:border-b [&>td]:border-[var(--border)] last:[&>td]:border-b-0',
                        onRowClick && 'cursor-pointer',
                        extraClassName,
                      )}
                      onClick={(event) => {
                        extraOnClick?.(event)
                        if (!event.defaultPrevented && onRowClick) {
                          onRowClick(row.original)
                        }
                      }}
                    >
                      {row.getVisibleCells().map((cell) => {
                        const meta = columnMetaOf(cell.column.columnDef.meta)
                        return (
                          <td
                            key={cell.id}
                            className={cn(
                              'h-9 px-3 align-middle whitespace-nowrap',
                              meta?.pinRight && 'dk-col-pin',
                              meta?.cellClassName,
                            )}
                          >
                            {flexRender(
                              cell.column.columnDef.cell,
                              cell.getContext(),
                            )}
                          </td>
                        )
                      })}
                    </tr>
                  )
                })}
          </tbody>
        </table>
        {!loading && rows.length === 0 ? (
          <div
            className="flex min-h-0 flex-1 flex-col items-center justify-center"
            aria-live="polite"
          >
            {empty ?? (
              <EmptyState
                variant="table"
                tone="neutral"
                title={emptyTitle}
                description={emptyDescription}
              />
            )}
          </div>
        ) : null}
        {loading ? <span className="sr-only">正在加载列表数据…</span> : null}
      </div>
      {footer}
    </div>
  )
}

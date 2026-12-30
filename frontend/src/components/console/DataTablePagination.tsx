import { ChevronLeft, ChevronRight } from 'lucide-react'
import { Button } from '@/components/ui/button'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { ALLOWED_ACCOUNT_PAGE_SIZES } from '@/lib/preferences'
import { cn } from '@/lib/utils'

type PageToken = number | 'ellipsis-left' | 'ellipsis-right'

function buildPageTokens(currentPage: number, totalPages: number): PageToken[] {
  const safeTotal = Math.max(1, totalPages)
  if (safeTotal <= 7) {
    return Array.from({ length: safeTotal }, (_, idx) => idx + 1)
  }
  const clampedCurrent = Math.min(Math.max(1, currentPage), safeTotal)
  const tokens: PageToken[] = [1]
  const start = Math.max(2, clampedCurrent - 1)
  const end = Math.min(safeTotal - 1, clampedCurrent + 1)
  if (start > 2) tokens.push('ellipsis-left')
  for (let p = start; p <= end; p += 1) {
    tokens.push(p)
  }
  if (end < safeTotal - 1) tokens.push('ellipsis-right')
  tokens.push(safeTotal)
  return tokens
}

export interface DataTablePaginationProps {
  /** 当前 1-based 页码 */
  page: number
  /** 当前每页条数 */
  pageSize: number
  /** 筛选后的总条数 */
  total: number
  /** 可选：当前页实际条数（用于末页/动态窗口下精确计算起止序号） */
  itemCount?: number
  /** 允许切换的页长列表，默认 20 / 50 / 100 */
  pageSizes?: readonly number[]
  /** 整体禁用（例如首载中或切页锁定） */
  disabled?: boolean
  /** 可选自定义左侧摘要文案 */
  summaryText?: string
  /** footer 无障碍名称 */
  ariaLabel?: string
  /** 页码导航区域无障碍名称 */
  navAriaLabel?: string
  onPageChange: (nextPage: number) => void
  onPageSizeChange?: (nextPageSize: number) => void
  className?: string
}

/**
 * DawmUI 扁平细线分页条（F2/F3/F4 列表共享原语）：
 * 不另包外框卡片，以贯通细线与表体呼吸分隔，支持每页 20/50/100 切换、起止序号与键盘操作。
 */
export function DataTablePagination({
  page,
  pageSize,
  total,
  itemCount,
  pageSizes = ALLOWED_ACCOUNT_PAGE_SIZES,
  disabled = false,
  summaryText,
  ariaLabel = '列表分页',
  navAriaLabel = '分页导航',
  onPageChange,
  onPageSizeChange,
  className,
}: DataTablePaginationProps) {
  const safeTotal = Math.max(0, Math.trunc(total))
  const safePageSize = Math.max(1, Math.trunc(pageSize))
  const totalPages = Math.max(1, Math.ceil(safeTotal / safePageSize))
  const currentPage = Math.min(Math.max(1, Math.trunc(page)), totalPages)
  const pageTokens = buildPageTokens(currentPage, totalPages)

  const computedSummary = (() => {
    if (summaryText !== undefined) return summaryText
    if (safeTotal === 0) return '共 0 条'
    const rangeStart = (currentPage - 1) * safePageSize + 1
    const rawEnd =
      itemCount !== undefined && itemCount > 0
        ? rangeStart + Math.trunc(itemCount) - 1
        : currentPage * safePageSize
    const rangeEnd = Math.min(safeTotal, Math.max(rangeStart, rawEnd))
    return `显示第 ${rangeStart}–${rangeEnd} 条，共 ${safeTotal} 条`
  })()

  return (
    <footer
      aria-label={ariaLabel}
      className={cn(
        'flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] py-3 text-[12.5px] [@media(max-height:480px)]:py-1',
        className,
      )}
    >
      <div className="text-[var(--muted-foreground)] num-tabular">
        {computedSummary}
      </div>

      <div className="flex flex-wrap items-center gap-2.5">
        {onPageSizeChange && pageSizes.length > 0 && (
          <Select
            value={String(safePageSize)}
            disabled={disabled}
            onValueChange={(raw) => {
              const parsed = Number(raw)
              if (Number.isSafeInteger(parsed) && parsed > 0) {
                onPageSizeChange(parsed)
              }
            }}
          >
            <SelectTrigger
              aria-label="每页显示条数"
              className="h-8 w-[108px] px-2.5 text-[12px]"
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {pageSizes.map((size) => (
                <SelectItem key={size} value={String(size)}>
                  每页 {size} 条
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}

        <nav aria-label={navAriaLabel} className="flex items-center gap-1.5">
          <Button
            variant="outline"
            size="sm"
            aria-label="上一页"
            disabled={disabled || currentPage <= 1}
            onClick={() => onPageChange(currentPage - 1)}
            className="size-8 bg-[var(--card)] p-0 shadow-[var(--shadow-sm)]"
          >
            <ChevronLeft className="h-3.5 w-3.5" aria-hidden="true" />
          </Button>

          {pageTokens.map((token) =>
            typeof token === 'number' ? (
              <Button
                key={token}
                variant={token === currentPage ? 'primary' : 'outline'}
                size="sm"
                aria-label={`第 ${token} 页`}
                aria-current={token === currentPage ? 'page' : undefined}
                disabled={disabled}
                onClick={() => {
                  if (token !== currentPage) {
                    onPageChange(token)
                  }
                }}
                className={cn(
                  'h-8 min-w-8 px-2 num-tabular shadow-[var(--shadow-sm)]',
                  token !== currentPage && 'bg-[var(--card)]',
                )}
              >
                {token}
              </Button>
            ) : (
              <span
                key={token}
                aria-hidden="true"
                className="px-1 text-[12px] text-[var(--muted-foreground)]"
              >
                …
              </span>
            ),
          )}

          <Button
            variant="outline"
            size="sm"
            aria-label="下一页"
            disabled={disabled || currentPage >= totalPages}
            onClick={() => onPageChange(currentPage + 1)}
            className="size-8 bg-[var(--card)] p-0 shadow-[var(--shadow-sm)]"
          >
            <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
          </Button>
        </nav>
      </div>
    </footer>
  )
}

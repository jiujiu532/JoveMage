import * as React from 'react'
import {
  ChevronLeft,
  ChevronRight,
  ChevronsLeft,
  ChevronsRight,
} from 'lucide-react'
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
  /** 是否贯通内嵌画布左右边距（默认 true，弹窗/子面板内部传 false） */
  bleed?: boolean
  onPageChange: (nextPage: number) => void
  onPageSizeChange?: (nextPageSize: number) => void
  className?: string
}

/**
 * DawmUI v4.4 贯通细线自适应分页条（.dk-pager-bar + .dk-cq-pager-stage）：
 * - 贯通 1px 顶部分隔线与淡底面，支持 bleed=false 适配弹层与子面板；
 * - 激活页钮采用赤陶品牌主色 --primary 配 --primary-foreground 与 active:scale-95 按压微回弹；
 * - 容器查询 <=440px 自动折叠总条数与页码列为紧凑指示，<=280px 隐藏首末页按钮；
 * - 总页数 > 10 时按需展示紧凑「跳至 X 页」直达输入。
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
  bleed = true,
  onPageChange,
  onPageSizeChange,
  className,
}: DataTablePaginationProps) {
  const safeTotal = Math.max(0, Math.trunc(total))
  const safePageSize = Math.max(1, Math.trunc(pageSize))
  const totalPages = Math.max(1, Math.ceil(safeTotal / safePageSize))
  const currentPage = Math.min(Math.max(1, Math.trunc(page)), totalPages)
  const pageTokens = buildPageTokens(currentPage, totalPages)
  const [jumpDraft, setJumpDraft] = React.useState('')

  const rangeBounds = (() => {
    if (safeTotal === 0) return null
    const rangeStart = (currentPage - 1) * safePageSize + 1
    const rawEnd =
      itemCount !== undefined && itemCount > 0
        ? rangeStart + Math.trunc(itemCount) - 1
        : currentPage * safePageSize
    const rangeEnd = Math.min(safeTotal, Math.max(rangeStart, rawEnd))
    return { rangeStart, rangeEnd }
  })()

  const commitJump = () => {
    const trimmed = jumpDraft.trim()
    if (!trimmed) return
    setJumpDraft('')
    if (disabled) return
    if (!/^\d+$/.test(trimmed)) return
    const parsed = Number(trimmed)
    if (
      Number.isSafeInteger(parsed) &&
      parsed >= 1 &&
      parsed <= totalPages &&
      parsed !== currentPage
    ) {
      onPageChange(parsed)
    }
  }

  return (
    <footer
      aria-label={ariaLabel}
      className={cn(
        'dk-cq-pager-stage shrink-0 border-t border-[var(--border)] bg-[var(--card)]/55 py-2.5 text-[12.5px] [@media(max-height:480px)]:py-1.5',
        bleed ? '-mx-4 px-4 sm:-mx-6 sm:px-6' : 'w-full',
        className,
      )}
    >
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <div className="dk-pager-total text-[var(--muted-foreground)] num-tabular">
          {summaryText !== undefined ? (
            summaryText
          ) : rangeBounds === null ? (
            <>
              共{' '}
              <strong className="font-semibold text-[var(--foreground)]">
                0
              </strong>{' '}
              条
            </>
          ) : (
            <>
              显示第 {rangeBounds.rangeStart}–{rangeBounds.rangeEnd} 条，共{' '}
              <strong className="font-semibold text-[var(--foreground)]">
                {safeTotal}
              </strong>{' '}
              条
            </>
          )}
        </div>

        <div className="ml-auto flex flex-wrap items-center gap-x-3 gap-y-2">
          {onPageSizeChange && pageSizes.length > 0 && (
            <div className="inline-flex items-center gap-1.5 text-[12.5px] text-[var(--muted-foreground)]">
              <span aria-hidden="true">每页</span>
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
                  icon="chevrons"
                  aria-label="每页显示条数"
                  className="h-8 min-w-[68px] px-2.5 text-[12.5px] whitespace-nowrap num-tabular"
                >
                  <SelectValue>{safePageSize}</SelectValue>
                </SelectTrigger>
                <SelectContent className="min-w-[68px]">
                  {pageSizes.map((size) => (
                    <SelectItem
                      key={size}
                      value={String(size)}
                      className="whitespace-nowrap num-tabular"
                    >
                      <span className="sr-only">每页</span> {size}{' '}
                      <span className="sr-only">条</span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <span aria-hidden="true">条</span>
            </div>
          )}

          <nav
            aria-label={navAriaLabel}
            className="inline-flex items-center gap-1.5"
          >
            <Button
              variant="outline"
              size="sm"
              aria-label="首页"
              title="首页"
              disabled={disabled || currentPage <= 1}
              onClick={() => onPageChange(1)}
              className="dk-pager-edge size-8 rounded-lg bg-[var(--card)] p-0 shadow-[var(--shadow-sm)] transition-transform active:scale-95"
            >
              <ChevronsLeft
                className="h-3.5 w-3.5"
                strokeWidth={1.75}
                aria-hidden="true"
              />
            </Button>

            <Button
              variant="outline"
              size="sm"
              aria-label="上一页"
              title="上一页"
              disabled={disabled || currentPage <= 1}
              onClick={() => onPageChange(currentPage - 1)}
              className="size-8 rounded-lg bg-[var(--card)] p-0 shadow-[var(--shadow-sm)] transition-transform active:scale-95"
            >
              <ChevronLeft
                className="h-3.5 w-3.5"
                strokeWidth={1.75}
                aria-hidden="true"
              />
            </Button>

            <div className="dk-pager-numbers inline-flex items-center gap-1.5">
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
                      'h-8 min-w-8 rounded-lg px-2 num-tabular shadow-[var(--shadow-sm)] transition-transform active:scale-95',
                      token === currentPage
                        ? 'border-transparent bg-[var(--primary)] text-[var(--primary-foreground,var(--primary-solid-foreground))] hover:bg-[var(--primary)]/90'
                        : 'bg-[var(--card)]',
                    )}
                  >
                    {token}
                  </Button>
                ) : (
                  <span
                    key={token}
                    aria-hidden="true"
                    className="inline-flex h-8 min-w-6 items-center justify-center text-[12px] text-[var(--muted-foreground)] select-none"
                  >
                    …
                  </span>
                ),
              )}
            </div>

            <span
              aria-live="polite"
              className="dk-pager-compact-ind items-center px-1.5 text-[12.5px] font-medium text-[var(--muted-foreground)] num-tabular"
            >
              {currentPage}/{totalPages}
            </span>

            <Button
              variant="outline"
              size="sm"
              aria-label="下一页"
              title="下一页"
              disabled={disabled || currentPage >= totalPages}
              onClick={() => onPageChange(currentPage + 1)}
              className="size-8 rounded-lg bg-[var(--card)] p-0 shadow-[var(--shadow-sm)] transition-transform active:scale-95"
            >
              <ChevronRight
                className="h-3.5 w-3.5"
                strokeWidth={1.75}
                aria-hidden="true"
              />
            </Button>

            <Button
              variant="outline"
              size="sm"
              aria-label="末页"
              title="末页"
              disabled={disabled || currentPage >= totalPages}
              onClick={() => onPageChange(totalPages)}
              className="dk-pager-edge size-8 rounded-lg bg-[var(--card)] p-0 shadow-[var(--shadow-sm)] transition-transform active:scale-95"
            >
              <ChevronsRight
                className="h-3.5 w-3.5"
                strokeWidth={1.75}
                aria-hidden="true"
              />
            </Button>
          </nav>

          {totalPages > 10 && (
            <div className="inline-flex items-center gap-1.5 text-[12px] text-[var(--subtle-foreground)]">
              <span aria-hidden="true">跳至</span>
              <input
                type="text"
                inputMode="numeric"
                aria-label="跳转页码"
                disabled={disabled}
                value={jumpDraft}
                onChange={(event) => setJumpDraft(event.target.value)}
                onKeyDown={(event) => {
                  if (event.nativeEvent.isComposing) return
                  if (event.key === 'Enter') {
                    event.preventDefault()
                    commitJump()
                  }
                }}
                onBlur={commitJump}
                className="h-7 w-[46px] rounded-[7px] border border-[var(--border)] bg-[var(--card)] px-1.5 text-center text-[12px] text-[var(--foreground)] num-tabular outline-none transition-colors focus:border-[var(--primary)] disabled:cursor-not-allowed disabled:opacity-50"
              />
              <span aria-hidden="true">页</span>
            </div>
          )}
        </div>
      </div>
    </footer>
  )
}

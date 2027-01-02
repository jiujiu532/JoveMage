import {
  Fragment,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
} from 'react'
import { Check, ChevronDown, Search, X } from 'lucide-react'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import { cn } from '@/lib/utils'

export interface SearchableSelectOption {
  readonly value: string
  readonly label: string
  readonly hint?: string
  readonly disabled?: boolean
  readonly keywords?: readonly string[]
}

export interface SearchableSelectProps {
  /** 可选 DOM id，供外部 `<label htmlFor>` 精确关联触发按钮 */
  id?: string
  value: string
  onValueChange: (value: string) => void
  options: readonly SearchableSelectOption[]
  /** 顶部「全部 / 不限」公共选项（按 DawmUI v4.4 规范不计入 >= 8 搜索门槛） */
  allOption?: { readonly value: string; readonly label: string }
  placeholder?: string
  searchPlaceholder?: string
  emptyText?: string
  ariaLabel: string
  title?: string
  disabled?: boolean
  /** 非默认筛选激活态：点亮品牌细边并前置 6px 品牌主色圆点 */
  filtered?: boolean
  className?: string
  contentClassName?: string
  align?: 'start' | 'center' | 'end'
  /** 真实业务选项达到该阈值时展示固定搜索框，默认按 DawmUI v4.4 为 8 */
  searchThreshold?: number
}

interface InternalSelectItem {
  readonly key: string
  readonly value: string
  readonly label: string
  readonly hint?: string
  readonly disabled?: boolean
  readonly isAllOption: boolean
}

function matchesSearchNeedle(
  option: SearchableSelectOption,
  needle: string,
): boolean {
  if (option.label.toLowerCase().includes(needle)) return true
  if (option.value.toLowerCase().includes(needle)) return true
  if (option.hint && option.hint.toLowerCase().includes(needle)) return true
  if (
    option.keywords &&
    option.keywords.some((kw) => kw.toLowerCase().includes(needle))
  ) {
    return true
  }
  return false
}

function buildVisibleItems(
  options: readonly SearchableSelectOption[],
  allOption: SearchableSelectProps['allOption'],
  query: string,
): InternalSelectItem[] {
  const needle = query.trim().toLowerCase()
  const items: InternalSelectItem[] = []

  if (allOption) {
    if (!needle || allOption.label.toLowerCase().includes(needle)) {
      items.push({
        key: '__all__',
        value: allOption.value,
        label: allOption.label,
        isAllOption: true,
      })
    }
  }

  for (let i = 0; i < options.length; i += 1) {
    const opt = options[i]
    if (!opt) continue
    if (needle && !matchesSearchNeedle(opt, needle)) continue
    items.push({
      key: `opt:${i}:${opt.value}`,
      value: opt.value,
      label: opt.label,
      hint: opt.hint,
      disabled: opt.disabled,
      isAllOption: false,
    })
  }

  return items
}

function findNextEnabledIndex(
  items: readonly InternalSelectItem[],
  currentIndex: number,
  direction: 1 | -1,
): number {
  const len = items.length
  if (len === 0) return -1

  if (currentIndex < 0 || currentIndex >= len) {
    if (direction === 1) {
      return items.findIndex((item) => !item.disabled)
    }
    for (let i = len - 1; i >= 0; i -= 1) {
      if (!items[i]?.disabled) return i
    }
    return -1
  }

  for (let step = 1; step <= len; step += 1) {
    const nextIdx = (currentIndex + direction * step + len) % len
    if (!items[nextIdx]?.disabled) return nextIdx
  }
  return -1
}

function findFirstEnabledIndex(items: readonly InternalSelectItem[]): number {
  return items.findIndex((item) => !item.disabled)
}

function findLastEnabledIndex(items: readonly InternalSelectItem[]): number {
  for (let i = items.length - 1; i >= 0; i -= 1) {
    if (!items[i]?.disabled) return i
  }
  return -1
}

/**
 * DawmUI v4.4 可检索自定义下拉选择器（`.dk-select` 协议）：
 * - 基于非模态 Radix Popover 实现，无原生 `<select>`，在弹层内外均可稳定交互；
 * - 是否展示顶部搜索框严格取决于过滤前真实业务项数量 `options.length >= searchThreshold`（默认 8，`allOption` 不计入）；
 * - 过滤剩 1 项或 0 项时永不撤回搜索框，输入过程绝不改动当前选中值，无匹配展示静默空态，关闭浮层清空临时搜索词。
 */
export function SearchableSelect({
  id,
  value,
  onValueChange,
  options,
  allOption,
  placeholder = '请选择',
  searchPlaceholder = '搜索选项…',
  emptyText = '无匹配选项',
  ariaLabel,
  title,
  disabled = false,
  filtered = false,
  className,
  contentClassName,
  align = 'start',
  searchThreshold = 8,
}: SearchableSelectProps) {
  const [open, setOpen] = useState(false)
  const [searchQuery, setSearchQuery] = useState('')
  const [highlightedIndex, setHighlightedIndex] = useState(-1)

  const baseId = useId()
  const listboxId = `${baseId}-listbox`
  const searchInputRef = useRef<HTMLInputElement>(null)
  const listboxRef = useRef<HTMLDivElement>(null)
  const optionNodesRef = useRef<Map<string, HTMLDivElement>>(new Map())
  const keyboardNavRef = useRef(false)

  // 搜索框展示严格依据过滤前真实业务选项数量（不计 allOption）
  const showSearch = options.length >= searchThreshold
  const effectiveOpen = disabled ? false : open

  const visibleItems = useMemo(
    () => buildVisibleItems(options, allOption, showSearch ? searchQuery : ''),
    [options, allOption, showSearch, searchQuery],
  )

  const selectedLabel = useMemo(() => {
    if (allOption && allOption.value === value) return allOption.label
    const matched = options.find((opt) => opt.value === value)
    return matched ? matched.label : null
  }, [allOption, options, value])

  const displayText = selectedLabel ?? placeholder
  const hasSelectedMatch = selectedLabel !== null

  // 派生有效高亮下标，避免选项动态变化后越界或停留在禁用项
  const activeHighlightedIndex = useMemo(() => {
    if (
      highlightedIndex >= 0 &&
      highlightedIndex < visibleItems.length &&
      !visibleItems[highlightedIndex]?.disabled
    ) {
      return highlightedIndex
    }
    if (showSearch && searchQuery.trim() !== '') {
      return findFirstEnabledIndex(visibleItems)
    }
    return -1
  }, [highlightedIndex, visibleItems, showSearch, searchQuery])

  const activeItem =
    activeHighlightedIndex >= 0
      ? visibleItems[activeHighlightedIndex]
      : undefined
  const activeOptionId = activeItem
    ? `${baseId}-opt-${activeHighlightedIndex}`
    : undefined

  // 仅在键盘导航切换高亮项时滚动到可视区，避免鼠标悬停抖动
  useEffect(() => {
    if (!effectiveOpen || !keyboardNavRef.current || !activeItem) return
    keyboardNavRef.current = false
    optionNodesRef.current
      .get(activeItem.key)
      ?.scrollIntoView?.({ block: 'nearest' })
  }, [effectiveOpen, activeItem])

  function handleOpenChange(nextOpen: boolean) {
    if (disabled && nextOpen) return
    if (!nextOpen) {
      setOpen(false)
      setSearchQuery('')
      setHighlightedIndex(-1)
      return
    }
    const fullItems = buildVisibleItems(options, allOption, '')
    const currentSelectedIdx = fullItems.findIndex(
      (item) => item.value === value && !item.disabled,
    )
    setSearchQuery('')
    setHighlightedIndex(currentSelectedIdx)
    keyboardNavRef.current = currentSelectedIdx >= 0
    setOpen(true)
  }

  function handleSearchChange(nextQuery: string) {
    setSearchQuery(nextQuery)
    const nextItems = buildVisibleItems(options, allOption, nextQuery)
    if (nextQuery.trim() !== '') {
      setHighlightedIndex(findFirstEnabledIndex(nextItems))
    } else {
      const currentSelectedIdx = nextItems.findIndex(
        (item) => item.value === value && !item.disabled,
      )
      setHighlightedIndex(currentSelectedIdx)
    }
  }

  function handleSelectItem(item: InternalSelectItem) {
    if (item.disabled) return
    handleOpenChange(false)
    if (item.value !== value) {
      onValueChange(item.value)
    }
  }

  function handleTriggerKeyDown(event: KeyboardEvent<HTMLButtonElement>) {
    if (disabled || effectiveOpen) return
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      handleOpenChange(true)
    }
  }

  function handleListKeyDown(
    event: KeyboardEvent<HTMLInputElement | HTMLDivElement>,
    fromSearchInput: boolean,
  ) {
    if (event.key === 'ArrowDown') {
      event.preventDefault()
      const next = findNextEnabledIndex(visibleItems, activeHighlightedIndex, 1)
      if (next >= 0) {
        keyboardNavRef.current = true
        setHighlightedIndex(next)
      }
      return
    }
    if (event.key === 'ArrowUp') {
      event.preventDefault()
      const next = findNextEnabledIndex(
        visibleItems,
        activeHighlightedIndex,
        -1,
      )
      if (next >= 0) {
        keyboardNavRef.current = true
        setHighlightedIndex(next)
      }
      return
    }
    if (!fromSearchInput && event.key === 'Home') {
      event.preventDefault()
      const first = findFirstEnabledIndex(visibleItems)
      if (first >= 0) {
        keyboardNavRef.current = true
        setHighlightedIndex(first)
      }
      return
    }
    if (!fromSearchInput && event.key === 'End') {
      event.preventDefault()
      const last = findLastEnabledIndex(visibleItems)
      if (last >= 0) {
        keyboardNavRef.current = true
        setHighlightedIndex(last)
      }
      return
    }
    if (event.key === 'Enter') {
      event.preventDefault()
      if (activeItem && !activeItem.disabled) {
        handleSelectItem(activeItem)
      }
      return
    }
    if (!fromSearchInput && event.key === ' ') {
      event.preventDefault()
      if (activeItem && !activeItem.disabled) {
        handleSelectItem(activeItem)
      }
    }
  }

  const hasQuery = showSearch && searchQuery.trim() !== ''

  return (
    <Popover open={effectiveOpen} onOpenChange={handleOpenChange}>
      <PopoverTrigger asChild>
        <button
          id={id}
          type="button"
          role="combobox"
          data-slot="searchable-select-trigger"
          data-filtered={filtered ? 'true' : undefined}
          aria-expanded={effectiveOpen}
          aria-haspopup="listbox"
          aria-controls={effectiveOpen ? listboxId : undefined}
          aria-label={ariaLabel}
          title={title ?? displayText}
          disabled={disabled}
          onKeyDown={handleTriggerKeyDown}
          className={cn(
            'group/select-trigger inline-flex h-8 min-w-0 cursor-pointer items-center justify-between gap-2 rounded-lg border border-[var(--border)] bg-[var(--card)] px-2.5 text-[12.5px] text-[var(--foreground)] shadow-[var(--elevation-sm)] transition-[border-color,background-color,box-shadow] duration-150 outline-none',
            'hover:border-[var(--border-strong)]',
            'data-[filtered=true]:border-[var(--primary-ring)] data-[filtered=true]:bg-[var(--popover)]',
            'focus-visible:border-[var(--primary)] focus-visible:outline-none focus-visible:ring-[3px] focus-visible:ring-[var(--focus-soft)]',
            'data-[state=open]:border-[var(--primary)] data-[state=open]:bg-[var(--popover)] data-[state=open]:shadow-[0_0_0_3px_var(--focus-soft)]',
            'forced-colors:focus-visible:[outline:2px_solid_Highlight]',
            'disabled:cursor-not-allowed disabled:opacity-50',
            className,
          )}
        >
          <span className="flex min-w-0 items-center gap-1.5">
            {filtered && (
              <span
                aria-hidden="true"
                data-slot="filter-dot"
                className="size-1.5 shrink-0 rounded-full bg-[var(--primary)]"
              />
            )}
            <span
              className={cn(
                'truncate',
                !hasSelectedMatch && 'text-[var(--muted-foreground)]',
              )}
            >
              {displayText}
            </span>
          </span>
          <ChevronDown
            aria-hidden="true"
            strokeWidth={1.75}
            className="h-3.5 w-3.5 shrink-0 text-[var(--muted-foreground)] motion-safe:transition-[transform,color] duration-200 ease-out group-hover/select-trigger:text-[var(--foreground)] group-data-[state=open]/select-trigger:rotate-180 group-data-[state=open]/select-trigger:text-[var(--primary)]"
          />
        </button>
      </PopoverTrigger>
      <PopoverContent
        align={align}
        sideOffset={6}
        collisionPadding={12}
        aria-label={`${ariaLabel}下拉列表`}
        onOpenAutoFocus={(event) => {
          event.preventDefault()
          if (showSearch) {
            searchInputRef.current?.focus()
          } else {
            listboxRef.current?.focus()
          }
        }}
        className={cn(
          'z-[70] w-auto min-w-[var(--radix-popover-trigger-width)] max-w-[min(22rem,calc(100vw-24px))] overflow-hidden rounded-xl border border-[var(--border-strong)] bg-[var(--popover)] p-1 text-[var(--popover-foreground)] shadow-[var(--elevation-pop)]',
          contentClassName,
        )}
      >
        {showSearch && (
          <div className="mb-1 border-b border-[var(--border)] pb-1">
            <div className="relative flex items-center">
              <Search
                aria-hidden="true"
                strokeWidth={1.75}
                className="pointer-events-none absolute left-2 h-3.5 w-3.5 text-[var(--muted-foreground)]"
              />
              <input
                ref={searchInputRef}
                type="text"
                value={searchQuery}
                onChange={(event) => handleSearchChange(event.target.value)}
                onKeyDown={(event) => handleListKeyDown(event, true)}
                placeholder={searchPlaceholder}
                aria-label={`搜索${ariaLabel}`}
                aria-controls={listboxId}
                aria-activedescendant={activeOptionId}
                autoComplete="off"
                spellCheck={false}
                className="h-7 w-full rounded-md bg-[var(--canvas)]/70 pl-7 pr-6 text-[12px] text-[var(--foreground)] placeholder:text-[var(--subtle-foreground)] outline-none transition-colors focus:bg-[var(--elevated)]/70"
              />
              {searchQuery && (
                <button
                  type="button"
                  data-slot="clear-inline-btn"
                  tabIndex={-1}
                  aria-label="清空搜索"
                  onClick={() => {
                    handleSearchChange('')
                    searchInputRef.current?.focus()
                  }}
                  className="absolute right-1.5 inline-flex h-4 w-4 cursor-pointer items-center justify-center rounded text-[var(--muted-foreground)] hover:text-[var(--foreground)]"
                >
                  <X className="h-3 w-3" strokeWidth={1.75} aria-hidden="true" />
                </button>
              )}
            </div>
          </div>
        )}

        <div
          ref={listboxRef}
          id={listboxId}
          role="listbox"
          aria-label={ariaLabel}
          aria-activedescendant={!showSearch ? activeOptionId : undefined}
          tabIndex={showSearch ? undefined : -1}
          onKeyDown={
            showSearch ? undefined : (event) => handleListKeyDown(event, false)
          }
          className="dawm-scroll max-h-60 overflow-y-auto p-0.5 outline-none"
        >
          {visibleItems.length === 0 ? (
            <div
              role="status"
              aria-live="polite"
              className="px-2.5 py-4 text-center text-[12px] text-[var(--muted-foreground)]"
            >
              {emptyText}
            </div>
          ) : (
            visibleItems.map((item, idx) => {
              const isSelected = item.value === value
              const isHighlighted = idx === activeHighlightedIndex
              const showAllDivider =
                item.isAllOption && !hasQuery && visibleItems.length > 1

              return (
                <Fragment key={item.key}>
                  <div
                    ref={(node) => {
                      if (node) {
                        optionNodesRef.current.set(item.key, node)
                      } else {
                        optionNodesRef.current.delete(item.key)
                      }
                    }}
                    id={`${baseId}-opt-${idx}`}
                    role="option"
                    aria-selected={isSelected}
                    aria-disabled={item.disabled || undefined}
                    data-state={isSelected ? 'checked' : 'unchecked'}
                    data-highlighted={isHighlighted ? '' : undefined}
                    data-disabled={item.disabled ? '' : undefined}
                    onMouseDown={(event) => {
                      // 避免点击选项时触发搜索框失焦闪烁
                      event.preventDefault()
                    }}
                    onMouseEnter={() => {
                      if (!item.disabled) {
                        setHighlightedIndex(idx)
                      }
                    }}
                    onClick={() => handleSelectItem(item)}
                    className={cn(
                      'relative flex w-full cursor-pointer select-none items-center justify-between gap-2 rounded-lg py-1.5 pl-2.5 pr-8 text-left text-[12.5px] text-[var(--foreground)] outline-none transition-colors duration-100',
                      isHighlighted &&
                        !item.disabled &&
                        !isSelected &&
                        'bg-[var(--elevated)]',
                      isSelected &&
                        'bg-[var(--primary-soft)] font-medium text-[var(--primary-text)]',
                      item.disabled &&
                        'pointer-events-none cursor-not-allowed opacity-40',
                    )}
                  >
                    <span className="min-w-0 truncate">{item.label}</span>
                    {item.hint && (
                      <span className="shrink-0 text-[11px] text-[var(--muted-foreground)]">
                        {item.hint}
                      </span>
                    )}
                    {isSelected && (
                      <span className="pointer-events-none absolute right-2 flex h-4 w-4 items-center justify-center">
                        <Check
                          className="h-3.5 w-3.5 text-[var(--primary)]"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                      </span>
                    )}
                  </div>
                  {showAllDivider && (
                    <div
                      role="separator"
                      className="my-1 border-t border-[var(--border)]"
                    />
                  )}
                </Fragment>
              )
            })
          )}
        </div>
      </PopoverContent>
    </Popover>
  )
}

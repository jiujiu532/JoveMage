import * as React from 'react'
import { ChevronDown, Columns3, RotateCcw } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { cn } from '@/lib/utils'

const COLUMN_STORAGE_PREFIX = 'jm-console:cols:'

export interface TableColumnMenuOption {
  readonly id: string
  readonly label: string
  /** 锁定列（如首列标识或尾列操作区）禁用取消勾选 */
  readonly locked?: boolean
}

export interface TableColumnMenuProps {
  /** 可选列定义（可含 locked 置灰项，或仅传可切换列） */
  readonly columns: readonly TableColumnMenuOption[]
  /** 当前列显隐映射（未显式设为 false 时默认可见） */
  readonly visible: Readonly<Record<string, boolean>>
  /** 切换单列显隐 */
  readonly onToggle: (columnId: string, nextVisible: boolean) => void
  /** 恢复默认列回调（任意列被隐藏或偏离默认时展示底部按钮） */
  readonly onReset?: () => void
  /** 可选默认显隐基准，用于判断是否偏离默认列 */
  readonly defaultVisible?: Readonly<Record<string, boolean>>
  readonly disabled?: boolean
  readonly className?: string
}

function getColumnStorageKey(tableId: string): string {
  return `${COLUMN_STORAGE_PREFIX}${tableId}`
}

function readPersistedColumnVisibility(
  tableId: string,
  defaultVisible: Record<string, boolean>,
): Record<string, boolean> {
  const next: Record<string, boolean> = { ...defaultVisible }
  if (typeof window === 'undefined') return next
  try {
    const raw = window.localStorage.getItem(getColumnStorageKey(tableId))
    if (!raw) return next
    const parsed: unknown = JSON.parse(raw)
    if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
      return next
    }
    const record = parsed as Record<string, unknown>
    for (const key of Object.keys(defaultVisible)) {
      const value = record[key]
      if (typeof value === 'boolean') {
        next[key] = value
      }
    }
  } catch {
    // 忽略损坏 JSON 或受限本地存储
  }
  return next
}

function writePersistedColumnVisibility(
  tableId: string,
  visible: Record<string, boolean>,
): void {
  if (typeof window === 'undefined') return
  try {
    window.localStorage.setItem(
      getColumnStorageKey(tableId),
      JSON.stringify(visible),
    )
  } catch {
    // 隐私模式或存储配额不足时静默降级
  }
}

function removePersistedColumnVisibility(tableId: string): void {
  if (typeof window === 'undefined') return
  try {
    window.localStorage.removeItem(getColumnStorageKey(tableId))
  } catch {
    // 忽略受限存储异常
  }
}

export interface UsePersistedColumnVisibilityResult {
  readonly visible: Record<string, boolean>
  readonly setColumnVisible: (columnId: string, nextVisible: boolean) => void
  readonly toggleColumn: (columnId: string) => void
  readonly reset: () => void
  readonly isModified: boolean
  readonly isVisible: (columnId: string) => boolean
}

/**
 * 持久化宽表列显隐偏好（存储键：`jm-console:cols:${tableId}`）：
 * 自动校验键集合并忽略非法/历史残留字段，安全容忍隐私模式异常。
 */
// eslint-disable-next-line react-refresh/only-export-components -- 供组件与各台账页面共用列显隐持久化 Hook
export function usePersistedColumnVisibility(
  tableId: string,
  defaultVisible: Record<string, boolean>,
): UsePersistedColumnVisibilityResult {
  const [prevTableId, setPrevTableId] = React.useState(tableId)
  const [visible, setVisible] = React.useState<Record<string, boolean>>(() =>
    readPersistedColumnVisibility(tableId, defaultVisible),
  )

  if (prevTableId !== tableId) {
    setPrevTableId(tableId)
    setVisible(readPersistedColumnVisibility(tableId, defaultVisible))
  }

  const defaultVisibleRef = React.useRef(defaultVisible)
  React.useLayoutEffect(() => {
    defaultVisibleRef.current = defaultVisible
  }, [defaultVisible])

  const setColumnVisible = React.useCallback(
    (columnId: string, nextVisible: boolean) => {
      const defaults = defaultVisibleRef.current
      if (!Object.prototype.hasOwnProperty.call(defaults, columnId)) return
      setVisible((prev) => {
        const merged: Record<string, boolean> = {
          ...defaults,
          ...prev,
          [columnId]: nextVisible,
        }
        writePersistedColumnVisibility(tableId, merged)
        return merged
      })
    },
    [tableId],
  )

  const toggleColumn = React.useCallback(
    (columnId: string) => {
      const defaults = defaultVisibleRef.current
      if (!Object.prototype.hasOwnProperty.call(defaults, columnId)) return
      setVisible((prev) => {
        const current = prev[columnId] ?? defaults[columnId] ?? true
        const merged: Record<string, boolean> = {
          ...defaults,
          ...prev,
          [columnId]: !current,
        }
        writePersistedColumnVisibility(tableId, merged)
        return merged
      })
    },
    [tableId],
  )

  const reset = React.useCallback(() => {
    const restored = { ...defaultVisibleRef.current }
    setVisible(restored)
    removePersistedColumnVisibility(tableId)
  }, [tableId])

  const isModified = Object.keys(defaultVisible).some(
    (key) => (visible[key] ?? defaultVisible[key]) !== defaultVisible[key],
  )

  const isVisible = React.useCallback(
    (columnId: string) => visible[columnId] ?? defaultVisibleRef.current[columnId] ?? true,
    [visible],
  )

  return {
    visible,
    setColumnVisible,
    toggleColumn,
    reset,
    isModified,
    isVisible,
  }
}

/**
 * DawmUI v4.4 宽表列显隐菜单（.dk-col-menu）：
 * 紧凑 28px 触发键 + 204px 弹层清单 + 锁定列禁用态 + 隐藏列时按需浮现「恢复默认列」。
 */
export function TableColumnMenu({
  columns,
  visible,
  onToggle,
  onReset,
  defaultVisible,
  disabled = false,
  className,
}: TableColumnMenuProps) {
  const [open, setOpen] = React.useState(false)

  const visibleCount = columns.reduce(
    (acc, col) => acc + (col.locked || visible[col.id] !== false ? 1 : 0),
    0,
  )

  const hasHiddenColumn = columns.some(
    (col) => !col.locked && visible[col.id] === false,
  )
  const hasDiffFromDefault = defaultVisible
    ? columns.some(
        (col) =>
          !col.locked &&
          (visible[col.id] ?? true) !== (defaultVisible[col.id] ?? true),
      )
    : false
  const isModified = defaultVisible ? hasDiffFromDefault : hasHiddenColumn
  const showReset = Boolean(onReset && isModified)

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          variant="outline"
          size="sm"
          disabled={disabled}
          aria-label="自定义显示列"
          className={cn(
            'h-7 gap-1.5 rounded-lg bg-[var(--card)] px-2.5 text-[12.5px] font-medium shadow-[var(--shadow-sm)]',
            isModified &&
              'border-[var(--primary-soft-border)] text-[var(--primary-text)]',
            className,
          )}
        >
          <Columns3 className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <span>视图</span>
          <ChevronDown
            className={cn(
              'h-3.5 w-3.5 shrink-0 text-[var(--muted-foreground)] transition-transform duration-150',
              open && 'rotate-180',
            )}
            aria-hidden="true"
          />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        align="end"
        sideOffset={6}
        aria-label="自定义显示列"
        className="dk-col-menu flex w-[204px] flex-col overflow-hidden p-1.5"
      >
        <div className="flex shrink-0 items-center justify-between border-b border-[var(--border)] px-1.5 pt-0.5 pb-1.5 text-[12.5px] font-semibold text-[var(--foreground)]">
          <span>显示列</span>
          <span className="num-tabular rounded-full bg-[var(--elevated)] px-[7px] py-[2px] text-[11.5px] font-semibold text-[var(--muted-foreground)]">
            {visibleCount}/{columns.length}
          </span>
        </div>

        <div className="console-scroll grid max-h-[296px] gap-0.5 overflow-y-auto py-1">
          {columns.map((col) => {
            const isChecked = col.locked ? true : visible[col.id] !== false
            return (
              <label
                key={col.id}
                className={cn(
                  'flex min-h-[27px] w-full items-center gap-[9px] rounded-lg px-1.5 text-[12.5px] text-[var(--foreground)] transition-colors select-none',
                  col.locked || disabled
                    ? 'cursor-not-allowed opacity-55'
                    : 'cursor-pointer hover:bg-[var(--elevated)]',
                )}
              >
                <Checkbox
                  checked={isChecked}
                  disabled={col.locked || disabled}
                  aria-label={col.label}
                  onCheckedChange={(state) => {
                    if (col.locked) return
                    onToggle(col.id, state === true)
                  }}
                />
                <span className="min-w-0 flex-1 truncate">{col.label}</span>
              </label>
            )
          })}
        </div>

        {showReset && onReset && (
          <div className="shrink-0 border-t border-[var(--border)] pt-1">
            <button
              type="button"
              disabled={disabled}
              onClick={() => onReset()}
              className="flex min-h-[28px] w-full cursor-pointer items-center gap-1.5 rounded-lg px-1.5 text-[12px] text-[var(--muted-foreground)] transition-colors hover:bg-[var(--elevated)] hover:text-[var(--foreground)] disabled:cursor-not-allowed disabled:opacity-50"
            >
              <RotateCcw className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              <span>恢复默认列</span>
            </button>
          </div>
        )}
      </PopoverContent>
    </Popover>
  )
}

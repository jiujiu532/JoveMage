import { useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react'
import { CalendarDays, ChevronDown, ChevronLeft, ChevronRight } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import type { ChartRange } from '@/contracts/console'
import { cn } from '@/lib/utils'

// F0 固定的演示统计窗口，不随浏览器时区或系统时间变化；F1 真实模式固定按 UTC+8 计算自然日。
const DEMO_LAST_DAY = '2026-12-29'
const DAY = 86_400_000
const UTC8_OFFSET_MS = 8 * 60 * 60 * 1000
const weekdays = ['一', '二', '三', '四', '五', '六', '日']

export type DateRangePickerMode = 'real' | 'demo'

function shiftDay(date: string, days: number): string {
  return new Date(Date.parse(date) + days * DAY).toISOString().slice(0, 10)
}

function recentDays(lastDay: string, days: number): { start: string; end: string } {
  return { start: shiftDay(lastDay, 1 - days), end: lastDay }
}

// eslint-disable-next-line react-refresh/only-export-components -- 概览页与日期选择器共用 UTC+8 当日计算
export function getUtc8TodayDay(now: Date | number = Date.now()): string {
  const ts = typeof now === 'number' ? now : now.getTime()
  return new Date(ts + UTC8_OFFSET_MS).toISOString().slice(0, 10)
}

function resolveEffectiveMode(mode: DateRangePickerMode): DateRangePickerMode {
  return __DEMO_MODE__ && mode === 'demo' ? 'demo' : 'real'
}

function resolveLastDay(mode: DateRangePickerMode, todayDay?: string): string {
  if (todayDay) return todayDay
  if (__DEMO_MODE__ && mode === 'demo') {
    return DEMO_LAST_DAY
  }
  return getUtc8TodayDay()
}

function resolveRangeDates(
  range: ChartRange,
  lastDay: string,
  mode: DateRangePickerMode,
): { start: string; end: string } {
  if (typeof range !== 'string') return range
  if (range === '7d') return recentDays(lastDay, 7)
  // 真实模式不提供滚动 24 小时口径，若收到 '24h' 统一回落到 UTC+8 今日单日。
  if (resolveEffectiveMode(mode) === 'real') return { start: lastDay, end: lastDay }
  return recentDays(lastDay, 2)
}

function countInclusiveDays(start: string, end: string): number {
  return Math.max(1, Math.round((Date.parse(end) - Date.parse(start)) / DAY) + 1)
}

function spanText(
  range: ChartRange,
  lastDay: string,
  mode: DateRangePickerMode,
): string {
  const { start, end } = resolveRangeDates(range, lastDay, mode)
  if (mode === 'real' && start === end) {
    return start
  }
  return `${start} – ${end}`
}

function durationText(
  range: ChartRange,
  lastDay: string,
  mode: DateRangePickerMode,
): string {
  const effectiveMode = resolveEffectiveMode(mode)
  if (__DEMO_MODE__ && effectiveMode === 'demo' && range === '24h') return '24 小时'
  const { start, end } = resolveRangeDates(range, lastDay, effectiveMode)
  const days = countInclusiveDays(start, end)
  if (effectiveMode === 'real' && start === end && start === lastDay) {
    return '今日'
  }
  return `${days} 天`
}

function triggerAriaLabel(
  range: ChartRange,
  lastDay: string,
  mode: DateRangePickerMode,
): string {
  const effectiveMode = resolveEffectiveMode(mode)
  const span = spanText(range, lastDay, effectiveMode)
  if (effectiveMode === 'real') {
    const { start, end } = resolveRangeDates(range, lastDay, effectiveMode)
    const days = countInclusiveDays(start, end)
    if (start === end && start === lastDay) {
      return `日期范围：${span}，今日（1 天）`
    }
    return `日期范围：${span}，${days} 天`
  }
  return `日期范围：${span}，${durationText(range, lastDay, effectiveMode)}`
}

// eslint-disable-next-line react-refresh/only-export-components -- 概览页与选择器共用同一范围文案
export function formatRangeLabel(
  range: ChartRange,
  options?: { mode?: DateRangePickerMode; todayDay?: string },
): string {
  const effectiveMode = resolveEffectiveMode(options?.mode ?? 'demo')
  if (effectiveMode === 'real') {
    const lastDay = resolveLastDay('real', options?.todayDay)
    const { start, end } = resolveRangeDates(range, lastDay, 'real')
    if (start === end) {
      return start === lastDay ? `${start}（今日）` : start
    }
    return `${start} – ${end}`
  }
  if (__DEMO_MODE__ && range === '24h') return '近 24 小时'
  return range === '7d' ? '近 7 天' : `${typeof range === 'string' ? range : `${range.start} – ${range.end}`}`
}

type PickerProps = {
  value: ChartRange
  onChange: (range: ChartRange) => void
  mode?: DateRangePickerMode
  todayDay?: string
}

export function DateRangePicker({
  value,
  onChange,
  mode = 'demo',
  todayDay,
}: PickerProps) {
  const [open, setOpen] = useState(false)
  const lastDay = resolveLastDay(mode, todayDay)

  return (
    <Popover modal open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          aria-label={triggerAriaLabel(value, lastDay, mode)}
          className="group h-9 max-w-full gap-1.5 px-2 text-xs tabular-nums sm:gap-2 sm:px-3 sm:text-[13px]"
        >
          <CalendarDays className="size-4 text-[var(--primary-text)]" aria-hidden />
          <span>{spanText(value, lastDay, mode)}</span>
          <span className="rounded-full bg-[var(--primary-soft)] px-2 py-0.5 text-xs font-semibold text-[var(--primary-text)]">
            {durationText(value, lastDay, mode)}
          </span>
          <ChevronDown
            aria-hidden
            className="size-3.5 motion-safe:transition-transform group-data-[state=open]:rotate-180"
          />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        aria-label="选择日期范围"
        align="start"
        collisionPadding={12}
        className="max-h-[var(--radix-popover-content-available-height)] w-[min(22rem,calc(100vw-24px))] overflow-y-auto overscroll-contain text-xs tabular-nums"
      >
        <RangePanel
          value={value}
          mode={mode}
          lastDay={lastDay}
          onCancel={() => setOpen(false)}
          onChange={(range) => {
            onChange(range)
            setOpen(false)
          }}
        />
      </PopoverContent>
    </Popover>
  )
}

// Radix 关闭时卸载面板，Esc、外部点击和取消都只丢弃本次草稿。
function RangePanel({
  value,
  mode,
  lastDay,
  onChange,
  onCancel,
}: {
  value: ChartRange
  mode: DateRangePickerMode
  lastDay: string
  onChange: (range: ChartRange) => void
  onCancel: () => void
}) {
  const firstDay = shiftDay(lastDay, -364)
  const firstMonth = firstDay.slice(0, 7)
  const lastMonth = lastDay.slice(0, 7)
  const clampDay = (day: string) =>
    day < firstDay ? firstDay : day > lastDay ? lastDay : day

  const initialDraft: ChartRange =
    mode === 'real' && value === '24h' ? { start: lastDay, end: lastDay } : value
  const [draft, setDraft] = useState<ChartRange>(initialDraft)
  const [anchor, setAnchor] = useState<string | null>(null)
  const { start, end } = resolveRangeDates(draft, lastDay, mode)
  const [cursor, setCursor] = useState(() => clampDay(end))
  const [viewMode, setViewMode] = useState<'year' | 'month' | 'day'>('day')

  const month = cursor.slice(0, 7)
  const year = cursor.slice(0, 4)
  const first = `${month}-01`
  const previous = shiftDay(first, -1).slice(0, 7)
  const next = shiftDay(first, 31).slice(0, 7)
  const last = shiftDay(`${next}-01`, -1)
  const leading = (new Date(first).getUTCDay() + 6) % 7
  const focusDay = useRef(false)
  const activeDay = useRef<HTMLButtonElement>(null)

  const presets: readonly { label: string; range: ChartRange }[] =
    mode === 'real'
      ? [
          { label: '今日', range: { start: lastDay, end: lastDay } },
          { label: '近 7 天', range: recentDays(lastDay, 7) },
          { label: '近 30 天', range: recentDays(lastDay, 30) },
          { label: '近 90 天', range: recentDays(lastDay, 90) },
          { label: '本月', range: { start: `${lastMonth}-01`, end: lastDay } },
        ]
      : [
          { label: '近 7 天', range: '7d' },
          { label: '近 30 天', range: recentDays(lastDay, 30) },
          { label: '近 90 天', range: recentDays(lastDay, 90) },
          { label: '本月', range: { start: `${lastMonth}-01`, end: lastDay } },
        ]

  const selectableYears = Array.from(
    new Set([firstMonth.slice(0, 4), lastMonth.slice(0, 4)]),
  )

  useLayoutEffect(() => {
    if (focusDay.current && activeDay.current) {
      activeDay.current.focus()
      focusDay.current = false
    }
  }, [cursor, viewMode])

  function showMonth(target: string) {
    const day = `${target}-01`
    // 年月网格会卸载，翻到边界时导航按钮也会禁用，均把焦点交还日历。
    focusDay.current =
      viewMode !== 'day' || target <= firstMonth || target >= lastMonth
    setCursor(clampDay(day))
    setViewMode('day')
  }

  function applyPreset(range: ChartRange) {
    setDraft(range)
    setAnchor(null)
    setCursor(clampDay(resolveRangeDates(range, lastDay, mode).end))
    setViewMode('day')
  }

  function pick(day: string) {
    setCursor(day)
    if (anchor === null) {
      setDraft({ start: day, end: day })
      setAnchor(day)
    } else {
      setDraft(
        day < anchor
          ? { start: day, end: anchor }
          : { start: anchor, end: day },
      )
      setAnchor(null)
    }
  }

  function move(event: KeyboardEvent<HTMLButtonElement>, day: string) {
    const steps: Record<string, number> = {
      ArrowLeft: -1,
      ArrowRight: 1,
      ArrowUp: -7,
      ArrowDown: 7,
    }
    const delta = steps[event.key]
    let target: string
    if (delta) target = shiftDay(day, delta)
    else if (event.key === 'Home') target = first
    else if (event.key === 'End') target = last
    else if (event.key === 'PageUp') target = `${previous}-01`
    else if (event.key === 'PageDown') target = `${next}-01`
    else return
    event.preventDefault()
    const bounded = clampDay(target)
    if (bounded === day) return
    focusDay.current = true
    setCursor(bounded)
  }

  const daysInDraft = countInclusiveDays(start, end)
  const isRealToday = mode === 'real' && start === end && start === lastDay
  const summaryDuration =
    mode === 'demo' && draft === '24h'
      ? '共 24 小时'
      : isRealToday
        ? '今日 · 共 1 天'
        : `共 ${daysInDraft} 天`

  return (
    <>
      <div
        className={cn(
          'grid gap-1',
          mode === 'real' ? 'grid-cols-5' : 'grid-cols-4',
        )}
      >
        {presets.map(({ label, range }) => {
          const presetDates = resolveRangeDates(range, lastDay, mode)
          const selected =
            !(mode === 'demo' && draft === '24h') &&
            presetDates.start === start &&
            presetDates.end === end
          return (
            <Button
              key={label}
              size="sm"
              className="px-0 text-[11.5px] sm:text-[12px]"
              aria-pressed={selected}
              variant={selected ? 'subtle' : 'ghost'}
              onClick={() => applyPreset(range)}
            >
              {label}
            </Button>
          )
        })}
      </div>
      <div className="my-2 flex items-center justify-between">
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="上个月"
          disabled={month <= firstMonth}
          onClick={() => showMonth(previous)}
        >
          <ChevronLeft className="size-4" aria-hidden />
        </Button>
        <div className="flex items-center">
          <Button
            variant="ghost"
            size="sm"
            aria-expanded={viewMode === 'year'}
            onClick={() => setViewMode(viewMode === 'year' ? 'day' : 'year')}
          >
            {year} 年 <ChevronDown className="size-3" aria-hidden />
          </Button>
          <Button
            variant="ghost"
            size="sm"
            aria-expanded={viewMode === 'month'}
            onClick={() => setViewMode(viewMode === 'month' ? 'day' : 'month')}
          >
            {Number(month.slice(5))} 月 <ChevronDown className="size-3" aria-hidden />
          </Button>
        </div>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="下个月"
          disabled={month >= lastMonth}
          onClick={() => showMonth(next)}
        >
          <ChevronRight className="size-4" aria-hidden />
        </Button>
      </div>
      {viewMode === 'year' ? (
        <div className="grid grid-cols-2 gap-2 py-4">
          {selectableYears.map((y) => {
            const target = `${y}-${month.slice(5)}`
            return (
              <Button
                key={y}
                variant={year === y ? 'subtle' : 'ghost'}
                onClick={() => showMonth(target)}
              >
                {y}
              </Button>
            )
          })}
        </div>
      ) : viewMode === 'month' ? (
        <div className="grid grid-cols-3 gap-2 py-2">
          {Array.from({ length: 12 }, (_, i) => {
            const target = `${year}-${String(i + 1).padStart(2, '0')}`
            return (
              <Button
                key={target}
                variant={target === month ? 'subtle' : 'ghost'}
                disabled={target < firstMonth || target > lastMonth}
                onClick={() => showMonth(target)}
              >
                {i + 1} 月
              </Button>
            )
          })}
        </div>
      ) : (
        <div
          role="group"
          aria-label={`${month} 日历`}
          className="grid grid-cols-7 gap-y-1 text-center"
        >
          {weekdays.map((day) => (
            <span key={day} className="leading-6 text-[var(--muted-foreground)]">
              {day}
            </span>
          ))}
          {Array.from({ length: leading }, (_, i) => (
            <span key={i} />
          ))}
          {Array.from({ length: Number(last.slice(8)) }, (_, index) => {
            const day = shiftDay(first, index)
            const selected = start <= day && day <= end
            const endpoint = day === start || day === end
            return (
              <button
                type="button"
                key={day}
                aria-label={day}
                aria-pressed={selected}
                disabled={day < firstDay || day > lastDay}
                ref={day === cursor ? activeDay : undefined}
                tabIndex={day === cursor ? 0 : -1}
                onClick={() => pick(day)}
                onKeyDown={(event) => move(event, day)}
                className={cn(
                  'relative h-9 cursor-pointer focus-visible:z-10 disabled:cursor-not-allowed disabled:opacity-35',
                  selected
                    ? 'bg-[var(--primary-soft)]'
                    : 'rounded-lg enabled:hover:bg-[var(--hover)]',
                  day === start && 'rounded-l-lg',
                  day === end && 'rounded-r-lg',
                )}
              >
                <span
                  className={cn(
                    'grid h-full place-items-center rounded-lg',
                    endpoint &&
                      'bg-[var(--primary-text)] font-semibold text-[var(--primary-solid-foreground)]',
                  )}
                >
                  {index + 1}
                  {day === lastDay && (
                    <span
                      aria-hidden
                      className="absolute bottom-1 size-1 rounded-full bg-current"
                    />
                  )}
                </span>
              </button>
            )
          })}
        </div>
      )}
      <div className="mt-3 border-t pt-3">
        <div
          aria-live="polite"
          className="flex flex-wrap items-center justify-between gap-1 font-medium"
        >
          <span>{spanText(draft, lastDay, mode)}</span>
          <span className="text-[var(--primary-text)]">{summaryDuration}</span>
          {anchor && (
            <span className="w-full text-[var(--muted-foreground)]">
              请选择另一日期，或确认单日
            </span>
          )}
        </div>
        <div
          className={cn(
            'mt-3 flex items-center gap-1',
            mode === 'real' && 'justify-end',
          )}
        >
          {__DEMO_MODE__ && mode === 'demo' && (
            <Button
              size="sm"
              className="mr-auto"
              variant={draft === '24h' ? 'subtle' : 'ghost'}
              aria-pressed={draft === '24h'}
              onClick={() => applyPreset('24h')}
            >
              近 24 小时
            </Button>
          )}
          <Button variant="ghost" size="sm" onClick={onCancel}>
            取消
          </Button>
          <Button variant="primary" size="sm" onClick={() => onChange(draft)}>
            确认
          </Button>
        </div>
      </div>
    </>
  )
}

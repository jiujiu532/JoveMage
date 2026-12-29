import { useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react'
import { CalendarDays, ChevronDown, ChevronLeft, ChevronRight } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import type { ChartRange } from '@/contracts/console'
import { cn } from '@/lib/utils'

// F0 固定的统计窗口，不随浏览器时区或系统时间变化。与数据源边界由契约测试对齐。
const LAST_DAY = '2026-12-29'
const DAY = 86_400_000
const FIRST_DAY = shiftDay(LAST_DAY, -364)
const firstMonth = FIRST_DAY.slice(0, 7)
const lastMonth = LAST_DAY.slice(0, 7)
const weekdays = ['一', '二', '三', '四', '五', '六', '日']

function shiftDay(date: string, days: number) {
  return new Date(Date.parse(date) + days * DAY).toISOString().slice(0, 10)
}

function recent(days: number) {
  return { start: shiftDay(LAST_DAY, 1 - days), end: LAST_DAY }
}

const presets = [
  { label: '近 7 天', range: '7d' },
  { label: '近 30 天', range: recent(30) },
  { label: '近 90 天', range: recent(90) },
  { label: '本月', range: { start: `${lastMonth}-01`, end: LAST_DAY } },
] as const

function dates(range: ChartRange) {
  return typeof range === 'string' ? recent(range === '7d' ? 7 : 2) : range
}

function spanText(range: ChartRange) {
  const { start, end } = dates(range)
  return `${start} – ${end}`
}

function duration(range: ChartRange) {
  if (range === '24h') return '24 小时'
  const { start, end } = dates(range)
  return `${(Date.parse(end) - Date.parse(start)) / DAY + 1} 天`
}

// eslint-disable-next-line react-refresh/only-export-components -- 概览页与选择器共用同一范围文案
export function formatRangeLabel(range: ChartRange): string {
  if (range === '24h') return '近 24 小时'
  return range === '7d' ? '近 7 天' : spanText(range)
}

type PickerProps = { value: ChartRange; onChange: (range: ChartRange) => void }

export function DateRangePicker({ value, onChange }: PickerProps) {
  const [open, setOpen] = useState(false)
  return (
    <Popover modal open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          aria-label={`日期范围：${spanText(value)}，${duration(value)}`}
          className="group h-9 max-w-full gap-1.5 px-2 text-xs tabular-nums sm:gap-2 sm:px-3 sm:text-[13px]"
        >
          <CalendarDays className="size-4 text-[var(--primary-text)]" aria-hidden />
          <span>{spanText(value)}</span>
          <span className="rounded-full bg-[var(--primary-soft)] px-2 py-0.5 text-xs font-semibold text-[var(--primary-text)]">
            {duration(value)}
          </span>
          <ChevronDown aria-hidden className="size-3.5 motion-safe:transition-transform group-data-[state=open]:rotate-180" />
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
function RangePanel({ value, onChange, onCancel }: PickerProps & { onCancel: () => void }) {
  const [draft, setDraft] = useState(value)
  const [anchor, setAnchor] = useState<string | null>(null)
  const { start, end } = dates(draft)
  const [cursor, setCursor] = useState(end)
  const [mode, setMode] = useState<'year' | 'month' | 'day'>('day')
  const month = cursor.slice(0, 7)
  const year = cursor.slice(0, 4)
  const first = `${month}-01`
  const previous = shiftDay(first, -1).slice(0, 7)
  const next = shiftDay(first, 31).slice(0, 7)
  const last = shiftDay(`${next}-01`, -1)
  const leading = (new Date(first).getUTCDay() + 6) % 7
  const focusDay = useRef(false)
  const activeDay = useRef<HTMLButtonElement>(null)

  useLayoutEffect(() => {
    if (focusDay.current && activeDay.current) {
      activeDay.current.focus()
      focusDay.current = false
    }
  }, [cursor, mode])

  function showMonth(target: string) {
    const day = `${target}-01`
    // 年月网格会卸载，翻到边界时导航按钮也会禁用，均把焦点交还日历。
    focusDay.current = mode !== 'day' || target === firstMonth || target === lastMonth
    setCursor(day < FIRST_DAY ? FIRST_DAY : day > LAST_DAY ? LAST_DAY : day)
    setMode('day')
  }

  function preset(range: ChartRange) {
    setDraft(range)
    setAnchor(null)
    setCursor(dates(range).end)
    setMode('day')
  }

  function pick(day: string) {
    setCursor(day)
    if (anchor === null) {
      setDraft({ start: day, end: day })
      setAnchor(day)
    } else {
      setDraft(day < anchor ? { start: day, end: anchor } : { start: anchor, end: day })
      setAnchor(null)
    }
  }

  function move(event: KeyboardEvent<HTMLButtonElement>, day: string) {
    const steps: Record<string, number> = { ArrowLeft: -1, ArrowRight: 1, ArrowUp: -7, ArrowDown: 7 }
    const delta = steps[event.key]
    let target: string
    if (delta) target = shiftDay(day, delta)
    else if (event.key === 'Home') target = first
    else if (event.key === 'End') target = last
    else if (event.key === 'PageUp') target = `${previous}-01`
    else if (event.key === 'PageDown') target = `${next}-01`
    else return
    event.preventDefault()
    const bounded = target < FIRST_DAY ? FIRST_DAY : target > LAST_DAY ? LAST_DAY : target
    if (bounded === day) return
    focusDay.current = true
    setCursor(bounded)
  }

  return (
    <>
      <div className="grid grid-cols-4 gap-1">
        {presets.map(({ label, range }) => {
          const selected = spanText(range) === spanText(draft)
          return (
            <Button key={label} size="sm" className="px-0" aria-pressed={selected}
              variant={selected ? 'subtle' : 'ghost'} onClick={() => preset(range)}>
              {label}
            </Button>
          )
        })}
      </div>
      <div className="my-2 flex items-center justify-between">
        <Button variant="ghost" size="icon-sm" aria-label="上个月" disabled={month === firstMonth}
          onClick={() => showMonth(previous)}>
          <ChevronLeft className="size-4" aria-hidden />
        </Button>
        <div className="flex items-center">
          <Button variant="ghost" size="sm" aria-expanded={mode === 'year'}
            onClick={() => setMode(mode === 'year' ? 'day' : 'year')}>
            {year} 年 <ChevronDown className="size-3" aria-hidden />
          </Button>
          <Button variant="ghost" size="sm" aria-expanded={mode === 'month'}
            onClick={() => setMode(mode === 'month' ? 'day' : 'month')}>
            {Number(month.slice(5))} 月 <ChevronDown className="size-3" aria-hidden />
          </Button>
        </div>
        <Button variant="ghost" size="icon-sm" aria-label="下个月" disabled={month === lastMonth}
          onClick={() => showMonth(next)}>
          <ChevronRight className="size-4" aria-hidden />
        </Button>
      </div>
      {mode === 'year' ? (
        <div className="grid grid-cols-2 gap-2 py-4">
          {[firstMonth.slice(0, 4), lastMonth.slice(0, 4)].map((y) => {
            const target = `${y}-${month.slice(5)}`
            return (
              <Button key={y} variant={year === y ? 'subtle' : 'ghost'}
                onClick={() => showMonth(target)}>
                {y}
              </Button>
            )
          })}
        </div>
      ) : mode === 'month' ? (
        <div className="grid grid-cols-3 gap-2 py-2">
          {Array.from({ length: 12 }, (_, i) => {
            const target = `${year}-${String(i + 1).padStart(2, '0')}`
            return (
              <Button key={target} variant={target === month ? 'subtle' : 'ghost'}
                disabled={target < firstMonth || target > lastMonth} onClick={() => showMonth(target)}>
                {i + 1} 月
              </Button>
            )
          })}
        </div>
      ) : (
        <div role="group" aria-label={`${month} 日历`} className="grid grid-cols-7 gap-y-1 text-center">
          {weekdays.map((day) => <span key={day} className="leading-6 text-[var(--muted-foreground)]">{day}</span>)}
          {Array.from({ length: leading }, (_, i) => <span key={i} />)}
          {Array.from({ length: Number(last.slice(8)) }, (_, index) => {
            const day = shiftDay(first, index)
            const selected = start <= day && day <= end
            const endpoint = day === start || day === end
            return (
              <button
                type="button" key={day} aria-label={day} aria-pressed={selected}
                disabled={day < FIRST_DAY || day > LAST_DAY}
                ref={day === cursor ? activeDay : undefined} tabIndex={day === cursor ? 0 : -1}
                onClick={() => pick(day)} onKeyDown={(event) => move(event, day)}
                className={cn(
                  'relative h-9 cursor-pointer focus-visible:z-10 disabled:cursor-not-allowed disabled:opacity-35',
                  selected ? 'bg-[var(--primary-soft)]' : 'rounded-lg enabled:hover:bg-[var(--hover)]',
                  day === start && 'rounded-l-lg', day === end && 'rounded-r-lg',
                )}
              >
                <span className={cn('grid h-full place-items-center rounded-lg',
                  endpoint && 'bg-[var(--primary-text)] font-semibold text-[var(--primary-solid-foreground)]')}>
                  {index + 1}
                  {day === LAST_DAY && <span aria-hidden className="absolute bottom-1 size-1 rounded-full bg-current" />}
                </span>
              </button>
            )
          })}
        </div>
      )}
      <div className="mt-3 border-t pt-3">
        <div aria-live="polite" className="flex flex-wrap items-center justify-between gap-1 font-medium">
          <span>{spanText(draft)}</span>
          <span className="text-[var(--primary-text)]">共 {duration(draft)}</span>
          {anchor && <span className="w-full text-[var(--muted-foreground)]">请选择另一日期，或确认单日</span>}
        </div>
        <div className="mt-3 flex items-center gap-1">
          <Button size="sm" className="mr-auto" variant={draft === '24h' ? 'subtle' : 'ghost'}
            aria-pressed={draft === '24h'} onClick={() => preset('24h')}>近 24 小时</Button>
          <Button variant="ghost" size="sm" onClick={onCancel}>取消</Button>
          <Button variant="primary" size="sm" onClick={() => onChange(draft)}>确认</Button>
        </div>
      </div>
    </>
  )
}

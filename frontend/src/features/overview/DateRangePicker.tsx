import { useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react'
import {
  AlertCircle,
  CalendarDays,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
} from 'lucide-react'
import { Button } from '@/components/ui/button'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import type { OverviewStatsRange } from '@/contracts/console'
import { cn } from '@/lib/utils'

const DAY = 86_400_000
const UTC8_OFFSET_MS = 8 * 60 * 60 * 1000
const MAX_CUSTOM_DAYS = 365
const ISO_DAY_RE = /^\d{4}-\d{2}-\d{2}$/
const weekdays = ['一', '二', '三', '四', '五', '六', '日']

export type DateRangePickerMode = 'real' | 'demo'

export type CustomDateValidationResult =
  | { ok: true; days: number }
  | {
      ok: false
      code:
        | 'invalid_format'
        | 'reverse_order'
        | 'future_date'
        | 'exceeds_max_days'
      message: string
    }

function isValidIsoDay(day: string): boolean {
  if (!ISO_DAY_RE.test(day)) return false
  const parsed = Date.parse(`${day}T00:00:00Z`)
  if (Number.isNaN(parsed)) return false
  return new Date(parsed).toISOString().slice(0, 10) === day
}

function shiftDay(date: string, days: number): string {
  return new Date(Date.parse(`${date}T00:00:00Z`) + days * DAY)
    .toISOString()
    .slice(0, 10)
}

function recentDays(lastDay: string, days: number): { start: string; end: string } {
  return { start: shiftDay(lastDay, 1 - days), end: lastDay }
}

function countInclusiveDays(start: string, end: string): number {
  return Math.round(
    (Date.parse(`${end}T00:00:00Z`) - Date.parse(`${start}T00:00:00Z`)) / DAY,
  ) + 1
}

/**
 * 校验 UTC+8 双端包含自选自然日区间：拒绝非法日期、反序、未来日期与超过 365 个自然日。
 */
// eslint-disable-next-line react-refresh/only-export-components -- 供组件与单测共用校验契约
export function validateCustomDateRange(
  startRaw: string,
  endRaw: string,
  todayDay: string,
): CustomDateValidationResult {
  const start = startRaw.trim()
  const end = endRaw.trim()
  if (!isValidIsoDay(start) || !isValidIsoDay(end)) {
    return {
      ok: false,
      code: 'invalid_format',
      message: '请输入合法的 YYYY-MM-DD 日期（UTC+8）',
    }
  }
  if (start > end) {
    return {
      ok: false,
      code: 'reverse_order',
      message: '开始日期不能晚于结束日期',
    }
  }
  if (start > todayDay || end > todayDay) {
    return {
      ok: false,
      code: 'future_date',
      message: '查询日期不能晚于今日（UTC+8）',
    }
  }
  const days = countInclusiveDays(start, end)
  if (days > MAX_CUSTOM_DAYS) {
    return {
      ok: false,
      code: 'exceeds_max_days',
      message: `自定义日期跨度不能超过 ${MAX_CUSTOM_DAYS} 个自然日`,
    }
  }
  return { ok: true, days }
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
    return '2026-12-29'
  }
  return getUtc8TodayDay()
}

function resolveRangeDates(
  range: OverviewStatsRange,
  lastDay: string,
  mode: DateRangePickerMode,
  supportsRolling24h: boolean,
): { start: string; end: string } | null {
  const effectiveMode = resolveEffectiveMode(mode)
  if (typeof range !== 'string') return range
  if (range === 'today') return { start: lastDay, end: lastDay }
  if (range === '7d') return recentDays(lastDay, 7)
  if (range === '30d') return recentDays(lastDay, 30)
  if (range === '90d') return recentDays(lastDay, 90)
  if (range === 'this_month') {
    return { start: `${lastDay.slice(0, 7)}-01`, end: lastDay }
  }
  // range === '24h'
  if (effectiveMode === 'real') {
    if (supportsRolling24h) {
      // 滚动 24 小时按统计截止完整分钟窗口界定，不伪装成自然日区间
      return null
    }
    return { start: lastDay, end: lastDay }
  }
  return recentDays(lastDay, 2)
}

function spanText(
  range: OverviewStatsRange,
  lastDay: string,
  mode: DateRangePickerMode,
  supportsRolling24h: boolean,
): string {
  const effectiveMode = resolveEffectiveMode(mode)
  if (effectiveMode === 'real' && supportsRolling24h && range === '24h') {
    return '滚动 24 小时'
  }
  const dates = resolveRangeDates(range, lastDay, effectiveMode, supportsRolling24h)
  if (!dates) return '滚动 24 小时'
  if (effectiveMode === 'real' && dates.start === dates.end) {
    return dates.start
  }
  return `${dates.start} – ${dates.end}`
}

function durationText(
  range: OverviewStatsRange,
  lastDay: string,
  mode: DateRangePickerMode,
  supportsRolling24h: boolean,
): string {
  const effectiveMode = resolveEffectiveMode(mode)
  if (__DEMO_MODE__ && effectiveMode === 'demo' && range === '24h') {
    return '24 小时'
  }
  if (effectiveMode === 'real' && supportsRolling24h) {
    if (range === '24h') return '按小时'
    if (range === 'today') return '今日'
    if (range === '7d') return '近 7 日'
    if (range === '30d') return '近 30 日'
    if (range === '90d') return '近 90 日'
    if (range === 'this_month') return '本月'
  }
  const dates = resolveRangeDates(range, lastDay, effectiveMode, supportsRolling24h)
  if (!dates) return '按小时'
  const days = Math.max(1, countInclusiveDays(dates.start, dates.end))
  if (effectiveMode === 'real' && dates.start === dates.end && dates.start === lastDay) {
    return '今日'
  }
  return `${days} 天`
}

function triggerAriaLabel(
  range: OverviewStatsRange,
  lastDay: string,
  mode: DateRangePickerMode,
  supportsRolling24h: boolean,
): string {
  const effectiveMode = resolveEffectiveMode(mode)
  if (effectiveMode === 'real' && supportsRolling24h && range === '24h') {
    return '日期范围：滚动 24 小时（UTC+8）'
  }
  const span = spanText(range, lastDay, effectiveMode, supportsRolling24h)
  if (effectiveMode === 'real') {
    const dates = resolveRangeDates(range, lastDay, effectiveMode, supportsRolling24h)
    const days = dates
      ? Math.max(1, countInclusiveDays(dates.start, dates.end))
      : 1
    if (range === 'today' || (dates && dates.start === dates.end && dates.start === lastDay)) {
      return `日期范围：${span}，今日（1 天）`
    }
    if (range === '7d') return `日期范围：${span}，近 7 日（7 天）`
    if (range === '30d') return `日期范围：${span}，近 30 日（30 天）`
    if (range === '90d') return `日期范围：${span}，近 90 日（90 天）`
    if (range === 'this_month') return `日期范围：${span}，本月（${days} 天）`
    return `日期范围：${span}，${days} 天`
  }
  return `日期范围：${span}，${durationText(range, lastDay, effectiveMode, supportsRolling24h)}`
}

// eslint-disable-next-line react-refresh/only-export-components -- 概览页与选择器共用同一范围文案
export function formatRangeLabel(
  range: OverviewStatsRange,
  options?: {
    mode?: DateRangePickerMode
    todayDay?: string
    supportsRolling24h?: boolean
  },
): string {
  const effectiveMode = resolveEffectiveMode(options?.mode ?? 'demo')
  const supportsRolling24h = options?.supportsRolling24h ?? true
  if (effectiveMode === 'real') {
    const lastDay = resolveLastDay('real', options?.todayDay)
    if (supportsRolling24h) {
      if (range === '24h') return '滚动 24 小时'
      if (range === 'today') return '今日'
      if (range === '7d') return '近 7 日'
      if (range === '30d') return '近 30 日'
      if (range === '90d') return '近 90 日'
      if (range === 'this_month') return '本月'
    }
    const dates = resolveRangeDates(range, lastDay, 'real', supportsRolling24h)
    if (!dates) return '滚动 24 小时'
    if (dates.start === dates.end) {
      return dates.start === lastDay ? `${dates.start}（今日）` : dates.start
    }
    return `${dates.start} – ${dates.end}`
  }
  if (__DEMO_MODE__ && range === '24h') return '近 24 小时'
  if (range === '7d') return '近 7 天'
  if (range === 'today') return '今日'
  if (range === '30d') return '近 30 天'
  if (range === '90d') return '近 90 天'
  if (range === 'this_month') return '本月'
  return typeof range === 'string' ? range : `${range.start} – ${range.end}`
}

export type DateRangePickerProps = {
  value: OverviewStatsRange
  onChange: (range: OverviewStatsRange) => void
  mode?: DateRangePickerMode
  todayDay?: string
  /** F2 派生统计默认支持滚动 24 小时；仅无 getOverviewStats 的兼容退路置为 false */
  supportsRolling24h?: boolean
}

export function DateRangePicker({
  value,
  onChange,
  mode = 'demo',
  todayDay,
  supportsRolling24h = true,
}: DateRangePickerProps) {
  const [open, setOpen] = useState(false)
  const effectiveMode = resolveEffectiveMode(mode)
  const lastDay = resolveLastDay(effectiveMode, todayDay)

  return (
    <Popover modal open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          aria-label={triggerAriaLabel(
            value,
            lastDay,
            effectiveMode,
            supportsRolling24h,
          )}
          className="group h-9 max-w-full gap-1.5 px-2 text-xs tabular-nums sm:gap-2 sm:px-3 sm:text-[13px]"
        >
          <CalendarDays
            className="size-4 text-[var(--primary-text)]"
            aria-hidden
          />
          <span>
            {spanText(value, lastDay, effectiveMode, supportsRolling24h)}
          </span>
          <span className="rounded-full bg-[var(--primary-soft)] px-2 py-0.5 text-xs font-semibold text-[var(--primary-text)]">
            {durationText(value, lastDay, effectiveMode, supportsRolling24h)}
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
        className="max-h-[var(--radix-popover-content-available-height)] w-[min(23rem,calc(100vw-24px))] overflow-y-auto overscroll-contain text-xs tabular-nums"
      >
        <RangePanel
          value={value}
          mode={effectiveMode}
          lastDay={lastDay}
          supportsRolling24h={supportsRolling24h}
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
  supportsRolling24h,
  onChange,
  onCancel,
}: {
  value: OverviewStatsRange
  mode: DateRangePickerMode
  lastDay: string
  supportsRolling24h: boolean
  onChange: (range: OverviewStatsRange) => void
  onCancel: () => void
}) {
  const isReal = mode === 'real'
  const lastYearNum = Number(lastDay.slice(0, 4))
  // 真实模式支持浏览过往 5 年内自然日，同时由 validateCustomDateRange 严格守卫 ≤365 天与非未来日期；
  // 演示模式保持 F0 固定 365 天滚动窗口边界。
  const firstDay = isReal
    ? `${lastYearNum - 4}-01-01`
    : shiftDay(lastDay, -364)
  const firstMonth = firstDay.slice(0, 7)
  const lastMonth = lastDay.slice(0, 7)
  const clampDay = (day: string) =>
    day < firstDay ? firstDay : day > lastDay ? lastDay : day

  const initialDraft: OverviewStatsRange =
    isReal && !supportsRolling24h && value === '24h'
      ? { start: lastDay, end: lastDay }
      : value
  const initialDates = resolveRangeDates(
    initialDraft,
    lastDay,
    mode,
    supportsRolling24h,
  )

  const [draft, setDraft] = useState<OverviewStatsRange>(initialDraft)
  const [customStartInput, setCustomStartInput] = useState<string>(
    initialDates?.start ?? lastDay,
  )
  const [customEndInput, setCustomEndInput] = useState<string>(
    initialDates?.end ?? lastDay,
  )
  const [editingCustomText, setEditingCustomText] = useState(false)
  const [anchor, setAnchor] = useState<string | null>(null)

  const resolvedDates = resolveRangeDates(
    draft,
    lastDay,
    mode,
    supportsRolling24h,
  )
  const [cursor, setCursor] = useState(() =>
    clampDay(resolvedDates?.end ?? lastDay),
  )
  const [viewMode, setViewMode] = useState<'year' | 'month' | 'day'>('day')

  const month = cursor.slice(0, 7)
  const year = cursor.slice(0, 4)
  const first = `${month}-01`
  const previous = shiftDay(first, -1).slice(0, 7)
  const next = shiftDay(first, 31).slice(0, 7)
  const last = shiftDay(`${next}-01`, -1)
  const leading = (new Date(`${first}T00:00:00Z`).getUTCDay() + 6) % 7
  const focusDay = useRef(false)
  const activeDay = useRef<HTMLButtonElement>(null)

  const presets: readonly { label: string; range: OverviewStatsRange }[] =
    isReal
      ? supportsRolling24h
        ? [
            { label: '滚动 24 小时', range: '24h' },
            { label: '今日', range: 'today' },
            { label: '近 7 日', range: '7d' },
            { label: '近 30 日', range: '30d' },
            { label: '近 90 日', range: '90d' },
            { label: '本月', range: 'this_month' },
          ]
        : [
            { label: '今日', range: { start: lastDay, end: lastDay } },
            { label: '近 7 日', range: recentDays(lastDay, 7) },
            { label: '近 30 日', range: recentDays(lastDay, 30) },
            { label: '近 90 日', range: recentDays(lastDay, 90) },
            { label: '本月', range: { start: `${lastMonth}-01`, end: lastDay } },
          ]
      : [
          { label: '近 7 天', range: '7d' },
          { label: '近 30 天', range: recentDays(lastDay, 30) },
          { label: '近 90 天', range: recentDays(lastDay, 90) },
          { label: '本月', range: { start: `${lastMonth}-01`, end: lastDay } },
        ]

  const selectableYears = isReal
    ? Array.from(
        new Set(
          Array.from({ length: 5 }, (_, idx) =>
            String(lastYearNum - 4 + idx),
          ),
        ),
      )
    : Array.from(new Set([firstMonth.slice(0, 4), lastMonth.slice(0, 4)]))

  useLayoutEffect(() => {
    if (focusDay.current && activeDay.current) {
      activeDay.current.focus()
      focusDay.current = false
    }
  }, [cursor, viewMode])

  function showMonth(target: string) {
    const day = `${target}-01`
    focusDay.current =
      viewMode !== 'day' || target <= firstMonth || target >= lastMonth
    setCursor(clampDay(day))
    setViewMode('day')
  }

  function applyPreset(range: OverviewStatsRange) {
    setDraft(range)
    setAnchor(null)
    setEditingCustomText(false)
    const dates = resolveRangeDates(range, lastDay, mode, supportsRolling24h)
    if (dates) {
      setCustomStartInput(dates.start)
      setCustomEndInput(dates.end)
      setCursor(clampDay(dates.end))
    } else {
      setCursor(lastDay)
    }
    setViewMode('day')
  }

  function pick(day: string) {
    setCursor(day)
    setEditingCustomText(false)
    if (anchor === null) {
      setDraft({ start: day, end: day })
      setCustomStartInput(day)
      setCustomEndInput(day)
      setAnchor(day)
    } else {
      const nextRange =
        day < anchor
          ? { start: day, end: anchor }
          : { start: anchor, end: day }
      setDraft(nextRange)
      setCustomStartInput(nextRange.start)
      setCustomEndInput(nextRange.end)
      setAnchor(null)
    }
  }

  function handleCustomTextChange(nextStart: string, nextEnd: string) {
    setCustomStartInput(nextStart)
    setCustomEndInput(nextEnd)
    setEditingCustomText(true)
    setAnchor(null)
    setDraft({ start: nextStart.trim(), end: nextEnd.trim() })
    if (isValidIsoDay(nextEnd.trim()) && nextEnd.trim() <= lastDay) {
      setCursor(clampDay(nextEnd.trim()))
    } else if (isValidIsoDay(nextStart.trim()) && nextStart.trim() <= lastDay) {
      setCursor(clampDay(nextStart.trim()))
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

  const customValidation: CustomDateValidationResult | null = (() => {
    if (!isReal) return null
    if (typeof draft === 'string') return null
    return validateCustomDateRange(
      editingCustomText ? customStartInput : draft.start,
      editingCustomText ? customEndInput : draft.end,
      lastDay,
    )
  })()

  const canConfirm = customValidation === null || customValidation.ok

  const highlightDates =
    resolvedDates &&
    isValidIsoDay(resolvedDates.start) &&
    isValidIsoDay(resolvedDates.end) &&
    resolvedDates.start <= resolvedDates.end
      ? resolvedDates
      : null

  const summaryMainText = (() => {
    if (isReal && supportsRolling24h && draft === '24h') {
      return '滚动 24 小时（UTC+8）'
    }
    if (customValidation && !customValidation.ok) {
      return `${customStartInput.trim() || '—'} – ${customEndInput.trim() || '—'}`
    }
    return spanText(draft, lastDay, mode, supportsRolling24h)
  })()

  const summaryDuration = (() => {
    if (__DEMO_MODE__ && mode === 'demo' && draft === '24h') {
      return '共 24 小时'
    }
    if (isReal && supportsRolling24h && draft === '24h') {
      return '按小时'
    }
    if (customValidation && !customValidation.ok) {
      return '范围无效'
    }
    if (!highlightDates) return '—'
    const days = Math.max(
      1,
      countInclusiveDays(highlightDates.start, highlightDates.end),
    )
    if (
      isReal &&
      highlightDates.start === highlightDates.end &&
      highlightDates.start === lastDay
    ) {
      return '今日 · 共 1 天'
    }
    return `共 ${days} 天`
  })()

  return (
    <>
      <div
        className={cn(
          'grid gap-1',
          isReal
            ? supportsRolling24h
              ? 'grid-cols-3'
              : 'grid-cols-5'
            : 'grid-cols-4',
        )}
      >
        {presets.map(({ label, range }) => {
          const selected = (() => {
            if (isReal && supportsRolling24h) {
              if (typeof draft === 'string' && typeof range === 'string') {
                return draft === range
              }
              return false
            }
            if (__DEMO_MODE__ && mode === 'demo' && draft === '24h') {
              return false
            }
            const presetDates = resolveRangeDates(
              range,
              lastDay,
              mode,
              supportsRolling24h,
            )
            return Boolean(
              presetDates &&
                highlightDates &&
                presetDates.start === highlightDates.start &&
                presetDates.end === highlightDates.end,
            )
          })()
          return (
            <Button
              key={label}
              size="sm"
              className="px-1.5 text-[11.5px] sm:text-[12px]"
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
            {Number(month.slice(5))} 月{' '}
            <ChevronDown className="size-3" aria-hidden />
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
        <div
          className={cn(
            'grid gap-2 py-4',
            selectableYears.length > 2 ? 'grid-cols-3' : 'grid-cols-2',
          )}
        >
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
            <span
              key={day}
              className="leading-6 text-[var(--muted-foreground)]"
            >
              {day}
            </span>
          ))}
          {Array.from({ length: leading }, (_, i) => (
            <span key={i} />
          ))}
          {Array.from({ length: Number(last.slice(8)) }, (_, index) => {
            const day = shiftDay(first, index)
            const selected = Boolean(
              highlightDates &&
                highlightDates.start <= day &&
                day <= highlightDates.end,
            )
            const endpoint = Boolean(
              highlightDates &&
                (day === highlightDates.start || day === highlightDates.end),
            )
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
                  highlightDates && day === highlightDates.start && 'rounded-l-lg',
                  highlightDates && day === highlightDates.end && 'rounded-r-lg',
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

      {isReal && (
        <div className="mt-2.5 border-t pt-2.5">
          <div className="mb-1.5 flex items-center justify-between text-[11px] text-[var(--muted-foreground)]">
            <span>自选自然日（UTC+8，含首尾）</span>
            <span>最多 {MAX_CUSTOM_DAYS} 天</span>
          </div>
          <div className="grid grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)] items-center gap-1.5">
            <input
              type="text"
              inputMode="numeric"
              aria-label="开始日期"
              placeholder="YYYY-MM-DD"
              value={customStartInput}
              onChange={(e) =>
                handleCustomTextChange(e.target.value, customEndInput)
              }
              className="h-8 w-full min-w-0 rounded-lg border border-[var(--border)] bg-[var(--canvas)]/70 px-2 text-[12px] text-[var(--foreground)] num-tabular outline-none transition-colors focus:border-[var(--primary)]"
            />
            <span className="text-[var(--muted-foreground)]">–</span>
            <input
              type="text"
              inputMode="numeric"
              aria-label="结束日期"
              placeholder="YYYY-MM-DD"
              value={customEndInput}
              onChange={(e) =>
                handleCustomTextChange(customStartInput, e.target.value)
              }
              className="h-8 w-full min-w-0 rounded-lg border border-[var(--border)] bg-[var(--canvas)]/70 px-2 text-[12px] text-[var(--foreground)] num-tabular outline-none transition-colors focus:border-[var(--primary)]"
            />
          </div>
          {customValidation && !customValidation.ok && (
            <p
              role="alert"
              className="mt-1.5 flex items-center gap-1 text-[11.5px] text-[var(--status-abnormal)]"
            >
              <AlertCircle size={12} className="shrink-0" aria-hidden="true" />
              <span>{customValidation.message}</span>
            </p>
          )}
        </div>
      )}

      <div className="mt-3 border-t pt-3">
        <div
          aria-live="polite"
          className="flex flex-wrap items-center justify-between gap-1 font-medium"
        >
          <span>{summaryMainText}</span>
          <span
            className={cn(
              canConfirm
                ? 'text-[var(--primary-text)]'
                : 'text-[var(--status-abnormal)]',
            )}
          >
            {summaryDuration}
          </span>
          {anchor && (
            <span className="w-full text-[var(--muted-foreground)]">
              请选择另一日期，或确认单日
            </span>
          )}
        </div>
        <div
          className={cn(
            'mt-3 flex items-center gap-1',
            isReal && 'justify-end',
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
          <Button
            variant="primary"
            size="sm"
            disabled={!canConfirm}
            onClick={() => {
              if (!canConfirm) return
              onChange(draft)
            }}
          >
            确认
          </Button>
        </div>
      </div>
    </>
  )
}

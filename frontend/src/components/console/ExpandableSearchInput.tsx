import { Search, X } from 'lucide-react'
import {
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
  type AnimationEvent,
  type CompositionEvent,
  type CompositionEventHandler,
  type FocusEvent,
  type FormEvent,
  type KeyboardEvent,
  type KeyboardEventHandler,
  type RefObject,
} from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { cn } from '@/lib/utils'

const EXPANDED_WIDTH_PX = 256
// 弹簧过冲峰值约为 260.7px，预留 8px 安全余量防止 flex-wrap 工具栏展开中段瞬时折行。
const EXPAND_OVERSHOOT_BUFFER_PX = 8
const MOBILE_MAX_WIDTH_PX = 640
const JSDOM_DESKTOP_FALLBACK_PX = 1024
const DEFAULT_GAP_PX = 8

export interface ExpandableSearchInputProps {
  readonly value: string
  readonly onChange: (value: string) => void
  readonly onClear?: () => void
  /** 为 true 时使用 <form role="search"> 包裹以支持原生回车提交。 */
  readonly asForm?: boolean
  readonly onSubmit?: () => void
  readonly placeholder: string
  readonly ariaLabel: string
  readonly clearLabel?: string
  readonly disabled?: boolean
  readonly maxLength?: number
  readonly inputRef?: RefObject<HTMLInputElement | null>
  /** 可选覆盖空间检测结果（主要用于单测或固定窄容器场景）。 */
  readonly canExpand?: boolean
  /** 透传 IME 组合输入开始回调。 */
  readonly onCompositionStart?: CompositionEventHandler<HTMLInputElement>
  /** 透传 IME 组合输入结束回调。 */
  readonly onCompositionEnd?: CompositionEventHandler<HTMLInputElement>
  /** 透传键盘事件回调。 */
  readonly onKeyDown?: KeyboardEventHandler<HTMLInputElement>
  readonly dataSlot?: string
  readonly className?: string
}

function elementWidth(el: Element): number {
  const rectWidth = el.getBoundingClientRect().width
  if (rectWidth > 0) return rectWidth
  return el instanceof HTMLElement ? el.offsetWidth : 0
}

/**
 * 测量父级工具栏是否有足够空间安全伸展至 256px（含弹性过冲余量）而不引起换行：
 * - 手机窄屏（<= 640px）不启用桌面伸展，交由弹性宽度占满同行剩余空间；
 * - 桌面端按父容器可用宽与其余直接子项宽之和判定；空间不足时保持 208px 原宽不伸展。
 */
function measureSearchCanExpand(slotEl: HTMLElement | null): boolean {
  if (typeof window === 'undefined') return false
  if (
    typeof window.matchMedia === 'function' &&
    window.matchMedia(`(max-width: ${MOBILE_MAX_WIDTH_PX}px)`).matches
  ) {
    return false
  }
  if (window.innerWidth > 0 && window.innerWidth <= MOBILE_MAX_WIDTH_PX) {
    return false
  }
  const parent = slotEl?.parentElement
  if (!parent) return window.innerWidth >= JSDOM_DESKTOP_FALLBACK_PX

  const style = window.getComputedStyle(parent)
  const padLeft = Number.parseFloat(style.paddingLeft) || 0
  const padRight = Number.parseFloat(style.paddingRight) || 0
  const available = parent.clientWidth - padLeft - padRight

  // jsdom 默认无布局宽度（clientWidth === 0）时按窗口宽度兜底
  if (available <= 0) {
    return window.innerWidth >= JSDOM_DESKTOP_FALLBACK_PX
  }
  if (available < MOBILE_MAX_WIDTH_PX) return false

  const rawGap = Number.parseFloat(style.columnGap || style.gap)
  const gap = Number.isFinite(rawGap) ? rawGap : DEFAULT_GAP_PX

  let otherWidth = 0
  let visibleCount = 1 // 含自身槽位
  for (const child of Array.from(parent.children)) {
    if (child === slotEl) continue
    const childStyle = window.getComputedStyle(child)
    if (childStyle.display === 'none') continue
    const width = elementWidth(child)
    if (width <= 0) continue
    otherWidth += width
    visibleCount += 1
  }

  const required =
    otherWidth +
    EXPANDED_WIDTH_PX +
    EXPAND_OVERSHOOT_BUFFER_PX +
    Math.max(0, visibleCount - 1) * gap
  return available >= required
}

/**
 * 列表工具栏搜索框（零占位 + 点击/聚焦弹性蠕动展开 + IME 合成兼容）：
 * - 默认与相邻筛选控件保持紧凑原宽 208px（w-52），绝不预留多余空白占位；
 * - 桌面空间充足时，聚焦经弹性曲线平滑蠕动伸展至 256px（w-64），失焦平滑收起且不引发工具栏换行；
 * - 空间不足时保持 208px 不伸展；手机端（<= 640px）占满同行剩余宽度；减少动画偏好下禁用过渡与回弹。
 */
export function ExpandableSearchInput({
  value,
  onChange,
  onClear,
  asForm = false,
  onSubmit,
  placeholder,
  ariaLabel,
  clearLabel = '清空搜索',
  disabled = false,
  maxLength,
  inputRef,
  canExpand: canExpandProp,
  onCompositionStart,
  onCompositionEnd,
  onKeyDown,
  dataSlot = 'expandable-search',
  className,
}: ExpandableSearchInputProps) {
  const slotRef = useRef<HTMLDivElement | HTMLFormElement | null>(null)
  const boxRef = useRef<HTMLDivElement | null>(null)
  const localInputRef = useRef<HTMLInputElement | null>(null)
  const composingRef = useRef(false)
  const [focused, setFocused] = useState(false)
  const [measuredCanExpand, setMeasuredCanExpand] = useState<boolean>(false)
  const [animPhase, setAnimPhase] = useState<'idle' | 'expand' | 'collapse'>(
    'idle',
  )
  const [prevExpanded, setPrevExpanded] = useState(false)

  // 聚焦态切换 disabled 后浏览器不派发 blur；同步复位避免恢复启用时卡在展开态或误播动画。
  if (disabled && focused) {
    setFocused(false)
  }

  const canExpand = canExpandProp ?? measuredCanExpand
  const isExpanded = !disabled && canExpand && focused

  if (prevExpanded !== isExpanded) {
    setPrevExpanded(isExpanded)
    setAnimPhase(isExpanded ? 'expand' : 'collapse')
  }

  useLayoutEffect(() => {
    if (canExpandProp !== undefined) return
    const slotEl = slotRef.current
    const update = () => {
      const next = measureSearchCanExpand(slotEl)
      setMeasuredCanExpand((prev) => (prev === next ? prev : next))
    }
    update()

    const parent = slotEl?.parentElement
    const observers: Array<() => void> = []

    if (parent && typeof ResizeObserver !== 'undefined') {
      const ro = new ResizeObserver(update)
      // 同时监听父容器与非自身直接兄弟元素，确保时间范围等相邻控件文字变宽时也能实时重算伸展空间。
      const syncObserved = () => {
        ro.disconnect()
        ro.observe(parent)
        for (const child of Array.from(parent.children)) {
          if (child !== slotEl) ro.observe(child)
        }
      }
      syncObserved()
      observers.push(() => ro.disconnect())

      if (typeof MutationObserver !== 'undefined') {
        const mo = new MutationObserver(() => {
          syncObserved()
          update()
        })
        mo.observe(parent, { childList: true })
        observers.push(() => mo.disconnect())
      }
    } else if (parent && typeof MutationObserver !== 'undefined') {
      const mo = new MutationObserver(update)
      mo.observe(parent, { childList: true })
      observers.push(() => mo.disconnect())
    }
    window.addEventListener('resize', update)
    observers.push(() => window.removeEventListener('resize', update))

    return () => {
      for (const cleanup of observers) cleanup()
    }
  }, [canExpandProp])

  const setMergedInputRef = useCallback(
    (node: HTMLInputElement | null) => {
      localInputRef.current = node
      if (inputRef) inputRef.current = node
    },
    [inputRef],
  )

  const handleFocus = () => {
    if (!disabled) setFocused(true)
  }

  const handleBlur = (event: FocusEvent<HTMLInputElement>) => {
    if (!boxRef.current?.contains(event.relatedTarget as Node | null)) {
      setFocused(false)
    }
  }

  const handleClear = () => {
    if (onClear) onClear()
    else onChange('')
    localInputRef.current?.focus({ preventScroll: true })
  }

  const handleCompositionStart = (
    event: CompositionEvent<HTMLInputElement>,
  ) => {
    composingRef.current = true
    onCompositionStart?.(event)
  }

  const handleCompositionEnd = (event: CompositionEvent<HTMLInputElement>) => {
    composingRef.current = false
    onCompositionEnd?.(event)
  }

  const handleKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (
      event.key === 'Enter' &&
      (composingRef.current || event.nativeEvent.isComposing)
    ) {
      event.preventDefault()
    }
    onKeyDown?.(event)
  }

  const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (composingRef.current) return
    onSubmit?.()
  }

  const handleAnimEnd = (event: AnimationEvent<HTMLDivElement>) => {
    if (event.target !== event.currentTarget) return
    if (
      (animPhase === 'expand' && event.animationName === 'dk-rubber-expand') ||
      (animPhase === 'collapse' && event.animationName === 'dk-rubber-collapse')
    ) {
      setAnimPhase('idle')
    }
  }

  const slotClassName = cn(
    'dk-search-slot relative min-w-0 flex-1 min-[641px]:flex-none motion-reduce:transition-none',
    isExpanded ? 'min-[641px]:w-64' : 'min-[641px]:w-52',
    className,
  )

  const inner = (
    <div
      ref={boxRef}
      data-slot="expandable-search-box"
      data-expanded={isExpanded ? 'true' : 'false'}
      onAnimationEnd={handleAnimEnd}
      className="relative w-full motion-reduce:animate-none"
    >
      <Search
        className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
        strokeWidth={1.75}
        aria-hidden="true"
      />
      <Input
        ref={setMergedInputRef}
        value={value}
        disabled={disabled}
        maxLength={maxLength}
        onFocus={handleFocus}
        onBlur={handleBlur}
        onCompositionStart={handleCompositionStart}
        onCompositionEnd={handleCompositionEnd}
        onKeyDown={handleKeyDown}
        onChange={(event) => onChange(event.target.value)}
        placeholder={placeholder}
        aria-label={ariaLabel}
        className="h-8 rounded-lg pr-8 pl-8"
      />
      {value !== '' ? (
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          className="absolute top-1/2 right-0 -translate-y-1/2"
          aria-label={clearLabel}
          title={clearLabel}
          onMouseDown={(event) => event.preventDefault()}
          onClick={handleClear}
        >
          <X className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
        </Button>
      ) : null}
    </div>
  )

  const slotProps = {
    'data-slot': dataSlot,
    'data-can-expand': canExpand ? 'true' : 'false',
    'data-expanded': isExpanded ? 'true' : 'false',
    'data-anim': animPhase === 'idle' ? undefined : animPhase,
    className: slotClassName,
  }

  if (asForm) {
    return (
      <form
        ref={(node) => {
          slotRef.current = node
        }}
        role="search"
        {...slotProps}
        onSubmit={handleSubmit}
      >
        {inner}
      </form>
    )
  }

  return (
    <div
      ref={(node) => {
        slotRef.current = node
      }}
      {...slotProps}
    >
      {inner}
    </div>
  )
}

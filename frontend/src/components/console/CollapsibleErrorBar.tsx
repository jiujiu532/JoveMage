import { AlertTriangle, Check, ChevronRight, Copy } from 'lucide-react'
import { useEffect, useRef, useState, type MouseEvent, type ReactNode } from 'react'
import { toast } from 'sonner'
import { cn } from '@/lib/utils'

export interface CopyIconButtonProps {
  readonly value: string
  /** 按钮可读名称与悬停提示（动词短语，如「复制邮箱」）。 */
  readonly label: string
  /** 复制成功后弹出的提示文案；省略时回退「已复制」。 */
  readonly copiedText?: string
  readonly className?: string
}

/** 全站抽屉内轻态复制图标按钮（含 1.6s 变绿勾反馈，独立于父级折叠交互）。 */
export function CopyIconButton({
  value,
  label,
  copiedText = '已复制',
  className,
}: CopyIconButtonProps) {
  const [copied, setCopied] = useState(false)
  const timerRef = useRef<number | undefined>(undefined)
  useEffect(() => () => window.clearTimeout(timerRef.current), [])

  const copy = async (event: MouseEvent<HTMLButtonElement>) => {
    event.stopPropagation()
    try {
      await navigator.clipboard.writeText(value)
      setCopied(true)
      window.clearTimeout(timerRef.current)
      timerRef.current = window.setTimeout(() => setCopied(false), 1600)
      toast.success(copiedText)
    } catch {
      toast.error('复制失败')
    }
  }

  return (
    <button
      type="button"
      onClick={(event) => void copy(event)}
      aria-label={label}
      title={label}
      data-copied={copied ? 'true' : undefined}
      className={cn(
        'inline-flex size-6 shrink-0 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] transition-colors outline-none hover:bg-[var(--elevated)] hover:text-[var(--foreground)] focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]',
        className,
      )}
    >
      {copied ? (
        <Check
          className="size-3.5 text-[var(--status-normal)]"
          strokeWidth={1.75}
          aria-hidden="true"
        />
      ) : (
        <Copy className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
      )}
    </button>
  )
}

export interface MicroCopyButtonProps {
  readonly value: string
  /** 按钮可读名称与悬停提示（如「复制任务 ID」）。 */
  readonly label: string
  /** 复制成功提示；省略时默认「已复制」。 */
  readonly copiedText?: string
  /** 为 true 时仅原地变绿勾，不弹出 toast。 */
  readonly silent?: boolean
  readonly className?: string
}

/**
 * 表格行内微型复制按钮（.dk-micro-copy，用于 ID / 前缀 / 账号一键原位复制）：
 * 悬停所属 .dk-copyable 单元或获得键盘焦点时显露，点击阻止冒泡避免误触行点击，1.6s 变绿勾。
 */
export function MicroCopyButton({
  value,
  label,
  copiedText = '已复制',
  silent = false,
  className,
}: MicroCopyButtonProps) {
  const [copied, setCopied] = useState(false)
  const timerRef = useRef<number | undefined>(undefined)
  useEffect(() => () => window.clearTimeout(timerRef.current), [])

  const copy = async (event: MouseEvent<HTMLButtonElement>) => {
    event.stopPropagation()
    try {
      await navigator.clipboard.writeText(value)
      setCopied(true)
      window.clearTimeout(timerRef.current)
      timerRef.current = window.setTimeout(() => setCopied(false), 1600)
      if (!silent) toast.success(copiedText)
    } catch {
      if (!silent) toast.error('复制失败')
    }
  }

  return (
    <button
      type="button"
      onClick={(event) => void copy(event)}
      aria-label={label}
      title={label}
      data-slot="micro-copy-button"
      data-copied={copied ? 'true' : undefined}
      className={cn(
        'dk-micro-copy outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]',
        copied && 'is-copied',
        className,
      )}
    >
      {copied ? (
        <Check className="size-3" strokeWidth={1.75} aria-hidden="true" />
      ) : (
        <Copy className="size-3" strokeWidth={1.75} aria-hidden="true" />
      )}
    </button>
  )
}

export interface CollapsibleErrorBarProps {
  /** 主标题或折叠单行核心摘要（如「最近失败原因」）。 */
  readonly title: string
  /** 折叠态紧跟标题的单行截断摘要；省略时仅展示标题与徽章。 */
  readonly summary?: string
  /** 展开后的完整脱敏详情（如完整报错或排查建议）。 */
  readonly detail?: string
  /** 可选受控错误分类 / 错误码（展开时以代码胶囊呈现）。 */
  readonly category?: string
  /** 折叠态常驻展示的关键状态徽章（如连续失败次数）。 */
  readonly badges?: ReactNode
  /** 独立复制按钮写入剪贴板的脱敏文本；省略时不渲染复制按钮。 */
  readonly copyValue?: string
  readonly copyLabel?: string
  readonly copiedText?: string
  /** 展开正文字体风格：报错原文用等宽，排查说明用正文无衬线。 */
  readonly detailMono?: boolean
  /** 记录标识变更时自动复位回折叠态，防止跨记录继承展开状态。 */
  readonly resetKey?: string
  readonly dataSlot?: string
  readonly className?: string
}

/**
 * 全站详情抽屉统一的紧凑折叠错误诊断栏：
 * - 默认收成 1 行摘要 + 关键状态徽章 + 独立复制按钮（点击复制不触发展开）；
 * - 点击整行展开完整脱敏详情与错误码，切记录时自动恢复折叠。
 */
export function CollapsibleErrorBar({
  title,
  summary,
  detail,
  category,
  badges,
  copyValue,
  copyLabel = '复制错误信息',
  copiedText = '已复制错误信息',
  detailMono = true,
  resetKey,
  dataSlot = 'collapsible-error-bar',
  className,
}: CollapsibleErrorBarProps) {
  const [state, setState] = useState<{
    key: string | undefined
    expanded: boolean
  }>({
    key: resetKey,
    expanded: false,
  })
  const expanded = state.key === resetKey ? state.expanded : false
  if (state.key !== resetKey) {
    setState({ key: resetKey, expanded: false })
  }

  const expandable = Boolean(detail || category)

  return (
    <section
      data-slot={dataSlot}
      data-expanded={expanded ? 'true' : 'false'}
      className={cn(
        'rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2',
        className,
      )}
    >
      <div className="flex items-center gap-1.5">
        {expandable ? (
          <button
            type="button"
            aria-expanded={expanded}
            onClick={() => setState({ key: resetKey, expanded: !expanded })}
            className="flex min-w-0 flex-1 cursor-pointer items-center gap-2 rounded text-left outline-none focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)]"
          >
            <AlertTriangle
              className="size-3.5 shrink-0 text-[var(--status-abnormal)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span
              className={cn(
                'text-[12.5px] font-medium text-[var(--status-abnormal)]',
                summary ? 'shrink-0' : 'min-w-0 truncate',
              )}
            >
              {title}
            </span>
            {!expanded && summary ? (
              <span className="font-mono-tech min-w-0 flex-1 truncate text-[12px] text-[var(--foreground)]/85">
                {summary}
              </span>
            ) : null}
            {badges ? (
              <span className="ml-auto flex shrink-0 items-center gap-1.5">
                {badges}
              </span>
            ) : null}
            <ChevronRight
              className={cn(
                'size-3.5 shrink-0 text-[var(--status-abnormal)]/80 transition-transform duration-150',
                !badges && 'ml-auto',
                expanded && 'rotate-90',
              )}
              strokeWidth={1.75}
              aria-hidden="true"
            />
          </button>
        ) : (
          <div className="flex min-w-0 flex-1 items-center gap-2">
            <AlertTriangle
              className="size-3.5 shrink-0 text-[var(--status-abnormal)]"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span
              className={cn(
                'text-[12.5px] font-medium text-[var(--status-abnormal)]',
                summary ? 'shrink-0' : 'min-w-0 truncate',
              )}
            >
              {title}
            </span>
            {summary ? (
              <span className="font-mono-tech min-w-0 flex-1 truncate text-[12px] text-[var(--foreground)]/85">
                {summary}
              </span>
            ) : null}
            {badges ? (
              <span className="ml-auto flex shrink-0 items-center gap-1.5">
                {badges}
              </span>
            ) : null}
          </div>
        )}

        {copyValue ? (
          <CopyIconButton
            value={copyValue}
            label={copyLabel}
            copiedText={copiedText}
          />
        ) : null}
      </div>

      {expanded && expandable ? (
        <div className="mt-2 space-y-1.5 border-t border-[var(--status-abnormal-border)] pt-2">
          {category ? (
            <div>
              <code className="font-mono-tech inline-block rounded bg-[var(--card)]/75 px-1.5 py-0.5 text-[11px] text-[var(--status-abnormal)]">
                {category}
              </code>
            </div>
          ) : null}
          {detail ? (
            <p
              className={cn(
                'leading-relaxed whitespace-pre-wrap break-words text-[var(--foreground)]',
                detailMono
                  ? 'font-mono-tech text-[12px]'
                  : 'text-[12.5px] text-[var(--foreground)]/90',
              )}
            >
              {detail}
            </p>
          ) : null}
        </div>
      ) : null}
    </section>
  )
}

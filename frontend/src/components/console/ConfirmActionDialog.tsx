import * as React from 'react'
import { AlertTriangle, Loader2 } from 'lucide-react'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { cn } from '@/lib/utils'

export interface ConfirmActionSummaryItem {
  label: string
  value: string | number
  tone?: 'default' | 'warning' | 'danger'
}

export interface ConfirmActionDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description?: string
  /** 受影响范围与数量摘要列表 */
  summaryItems?: readonly ConfirmActionSummaryItem[]
  /** 风险提示说明 */
  warningNote?: string
  /** 可选强确认短语（如 "DELETE"），未精确匹配前禁用确认按钮 */
  confirmPhrase?: string
  /** 强确认输入框标签文案 */
  confirmPhraseLabel?: string
  /** 确认按钮文案 */
  confirmLabel?: string
  /** 提交中确认按钮文案 */
  submittingLabel?: string
  /** 取消按钮文案 */
  cancelLabel?: string
  /** 确认按钮语义样式 */
  confirmVariant?: 'primary' | 'destructive'
  /** 外部受控加载锁，与内部防重复点击锁合并生效 */
  submitting?: boolean
  /** 外部附加禁用条件（如目标集合失效需重新确认） */
  confirmDisabled?: boolean
  /** 确认回调，支持异步 Promise；提交期间锁定防重复点击 */
  onConfirm: () => void | Promise<void>
  children?: React.ReactNode
}

interface ConfirmActionDialogBodyProps {
  title: string
  description?: string
  summaryItems?: readonly ConfirmActionSummaryItem[]
  warningNote?: string
  requiredPhrase: string
  confirmPhraseLabel?: string
  confirmLabel: string
  submittingLabel: string
  cancelLabel: string
  confirmVariant: 'primary' | 'destructive'
  isBusy: boolean
  confirmDisabled: boolean
  onCancel: () => void
  onConfirmClick: () => Promise<void>
  children?: React.ReactNode
}

/**
 * 承载强确认短语草稿的内部主体：
 * 随 Radix DialogContent 打开挂载、关闭卸载，天然保证任意方式关闭重开后草稿自动复位。
 */
function ConfirmActionDialogBody({
  title,
  description,
  summaryItems,
  warningNote,
  requiredPhrase,
  confirmPhraseLabel,
  confirmLabel,
  submittingLabel,
  cancelLabel,
  confirmVariant,
  isBusy,
  confirmDisabled,
  onCancel,
  onConfirmClick,
  children,
}: ConfirmActionDialogBodyProps) {
  const [phraseInput, setPhraseInput] = React.useState('')
  const inputId = React.useId()

  const phraseMatched =
    requiredPhrase.length === 0 || phraseInput === requiredPhrase
  const isConfirmDisabled = isBusy || confirmDisabled || !phraseMatched

  return (
    <>
      <div className="space-y-1.5 pr-7">
        <DialogTitle>{title}</DialogTitle>
        {description ? (
          <DialogDescription className="text-[13px] leading-relaxed">
            {description}
          </DialogDescription>
        ) : (
          <DialogDescription className="sr-only">{title}</DialogDescription>
        )}
      </div>

      {summaryItems && summaryItems.length > 0 && (
        <dl
          aria-label="操作影响范围摘要"
          className="divide-y divide-[var(--border)] rounded-xl border border-[var(--border)] bg-[var(--canvas)]/70 px-3.5 text-[12.5px]"
        >
          {summaryItems.map((item) => (
            <div
              key={item.label}
              className="flex items-center justify-between gap-3 py-2"
            >
              <dt className="text-[var(--muted-foreground)]">{item.label}</dt>
              <dd
                className={cn(
                  'text-right font-medium num-tabular',
                  item.tone === 'danger' && 'text-[var(--status-abnormal)]',
                  item.tone === 'warning' && 'text-[var(--status-limited)]',
                  (!item.tone || item.tone === 'default') &&
                    'text-[var(--foreground)]',
                )}
              >
                {item.value}
              </dd>
            </div>
          ))}
        </dl>
      )}

      {warningNote && (
        <div
          role="note"
          className="flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3 py-2 text-[12px] leading-relaxed text-[var(--foreground)]"
        >
          <AlertTriangle
            className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
            aria-hidden="true"
          />
          <span>{warningNote}</span>
        </div>
      )}

      {children}

      {requiredPhrase.length > 0 && (
        <div className="space-y-1.5">
          <label
            htmlFor={inputId}
            className="block text-[12.5px] font-medium text-[var(--foreground)]"
          >
            {confirmPhraseLabel ?? (
              <>
                请输入{' '}
                <code className="font-mono-tech rounded border border-[var(--border-strong)] bg-[var(--canvas)] px-1.5 py-0.5 text-[12px] font-semibold">
                  {requiredPhrase}
                </code>{' '}
                以确认此操作
              </>
            )}
          </label>
          <Input
            id={inputId}
            value={phraseInput}
            disabled={isBusy}
            autoComplete="off"
            spellCheck={false}
            placeholder={requiredPhrase}
            onChange={(event) => setPhraseInput(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === 'Enter' && !isConfirmDisabled) {
                event.preventDefault()
                void onConfirmClick()
              }
            }}
          />
        </div>
      )}

      <div className="flex items-center justify-end gap-2 pt-1">
        <Button
          variant="ghost"
          size="sm"
          disabled={isBusy}
          onClick={onCancel}
        >
          {cancelLabel}
        </Button>
        <Button
          variant={confirmVariant}
          size="sm"
          disabled={isConfirmDisabled}
          aria-busy={isBusy}
          onClick={() => void onConfirmClick()}
        >
          {isBusy && (
            <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
          )}
          <span>{isBusy ? submittingLabel : confirmLabel}</span>
        </Button>
      </div>
    </>
  )
}

function isFocusableElement(el: HTMLElement): boolean {
  if (!el.isConnected) return false
  if (
    el.hasAttribute('disabled') ||
    el.getAttribute('aria-disabled') === 'true'
  ) {
    return false
  }
  if (
    el.hidden ||
    el.closest('[hidden]') ||
    el.getAttribute('aria-hidden') === 'true'
  ) {
    return false
  }
  if (
    typeof window !== 'undefined' &&
    typeof window.getComputedStyle === 'function'
  ) {
    const style = window.getComputedStyle(el)
    if (style.display === 'none' || style.visibility === 'hidden') {
      return false
    }
  }
  return true
}

function restoreFocusAfterClose(target: HTMLElement | null): void {
  if (target && isFocusableElement(target)) {
    target.focus({ preventScroll: true })
    return
  }
  document.getElementById('console-page-heading')?.focus()
}

/**
 * 控制台通用二次确认对话框（基于 Radix Dialog）：
 * 支持范围/数量摘要、可选强确认短语（如 DELETE）、提交中防重复点击锁，以及取消/Esc 关闭自动回焦触发源。
 */
export function ConfirmActionDialog({
  open,
  onOpenChange,
  title,
  description,
  summaryItems,
  warningNote,
  confirmPhrase,
  confirmPhraseLabel,
  confirmLabel = '确认',
  submittingLabel = '处理中…',
  cancelLabel = '取消',
  confirmVariant = 'primary',
  submitting = false,
  confirmDisabled = false,
  onConfirm,
  children,
}: ConfirmActionDialogProps) {
  const requiredPhrase = confirmPhrase?.trim() ?? ''
  const [internalSubmitting, setInternalSubmitting] = React.useState(false)
  const inFlightRef = React.useRef(false)
  const returnFocusRef = React.useRef<HTMLElement | null>(null)
  const wasOpenRef = React.useRef(false)
  const handledCloseFocusRef = React.useRef(false)
  const isBusy = submitting || internalSubmitting

  const restoreAndClearReturnFocus = React.useCallback(() => {
    if (handledCloseFocusRef.current) return
    handledCloseFocusRef.current = true
    const target = returnFocusRef.current
    returnFocusRef.current = null
    restoreFocusAfterClose(target)
  }, [])

  React.useEffect(() => {
    if (open) {
      wasOpenRef.current = true
      handledCloseFocusRef.current = false
      return
    }
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      restoreAndClearReturnFocus()
    }
  }, [open, restoreAndClearReturnFocus])

  const handleOpenChange = (nextOpen: boolean) => {
    if (!nextOpen && isBusy) {
      return
    }
    onOpenChange(nextOpen)
  }

  const handleConfirmClick = async () => {
    if (isBusy || confirmDisabled || inFlightRef.current) {
      return
    }
    inFlightRef.current = true
    setInternalSubmitting(true)
    try {
      await onConfirm()
    } finally {
      inFlightRef.current = false
      setInternalSubmitting(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent
        side="center"
        hideCloseButton={isBusy}
        onOpenAutoFocus={(event) => {
          const active = document.activeElement
          const contentEl = event.currentTarget
          if (
            active instanceof HTMLElement &&
            active !== document.body &&
            !(contentEl instanceof HTMLElement && contentEl.contains(active))
          ) {
            returnFocusRef.current = active
          }
        }}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          restoreAndClearReturnFocus()
        }}
        onEscapeKeyDown={(event) => {
          if (isBusy) event.preventDefault()
        }}
        onPointerDownOutside={(event) => {
          if (isBusy) event.preventDefault()
        }}
        onInteractOutside={(event) => {
          if (isBusy) event.preventDefault()
        }}
        className="space-y-4"
      >
        <ConfirmActionDialogBody
          key={requiredPhrase}
          title={title}
          description={description}
          summaryItems={summaryItems}
          warningNote={warningNote}
          requiredPhrase={requiredPhrase}
          confirmPhraseLabel={confirmPhraseLabel}
          confirmLabel={confirmLabel}
          submittingLabel={submittingLabel}
          cancelLabel={cancelLabel}
          confirmVariant={confirmVariant}
          isBusy={isBusy}
          confirmDisabled={confirmDisabled}
          onCancel={() => handleOpenChange(false)}
          onConfirmClick={handleConfirmClick}
        >
          {children}
        </ConfirmActionDialogBody>
      </DialogContent>
    </Dialog>
  )
}

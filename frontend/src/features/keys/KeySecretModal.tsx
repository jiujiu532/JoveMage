import { useLayoutEffect, useRef, useState } from 'react'
import { AlertTriangle, Check, Copy, KeyRound } from 'lucide-react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  SECRET_ONE_TIME_WARNING,
  restoreKeyOverlayFocus,
} from './keysHelpers'

export interface OneTimeSecretModalState {
  readonly action: 'create' | 'rotate'
  readonly keyId: string
  readonly keyName: string
  readonly keyPrefix: string
  readonly plaintext: string
}

export interface KeySecretModalProps {
  secretState: OneTimeSecretModalState | null
  /** 若更高层确认弹窗（如离页守卫）已打开，仅由最顶层浮层响应 Esc */
  hasUpperOverlay: boolean
  onClose: () => void
}

function KeySecretModalBody({
  secretState,
  onClose,
}: {
  secretState: OneTimeSecretModalState
  onClose: () => void
}) {
  const [copyStatus, setCopyStatus] = useState<'idle' | 'copied' | 'failed'>(
    'idle',
  )
  const inputRef = useRef<HTMLInputElement | null>(null)

  const handleSelectAll = () => {
    const input = inputRef.current
    if (!input) return
    input.focus()
    input.select()
  }

  const handleCopy = async () => {
    const text = secretState.plaintext
    try {
      if (
        typeof navigator === 'undefined' ||
        !navigator.clipboard ||
        typeof navigator.clipboard.writeText !== 'function'
      ) {
        throw new Error('clipboard_unavailable')
      }
      await navigator.clipboard.writeText(text)
      setCopyStatus('copied')
      // Toast 仅含中性动作摘要，绝不包含任何密钥明文字符
      toast.success('已复制到剪贴板')
    } catch {
      setCopyStatus('failed')
      handleSelectAll()
    }
  }

  const title =
    secretState.action === 'create'
      ? '应用密钥已创建（仅展示一次）'
      : '应用密钥已轮换（仅展示一次）'

  return (
    <div
      data-slot="secret-receipt"
      className="dk-secret-receipt flex flex-col gap-3.5"
    >
      <div className="space-y-1 pr-8">
        <DialogTitle className="flex items-center gap-2">
          <KeyRound
            className="size-4 shrink-0 text-[var(--primary)]"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>{title}</span>
        </DialogTitle>
        <DialogDescription className="text-[12.5px]">
          密钥「{secretState.keyName}」· 前缀{' '}
          <code className="font-mono-tech rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11.5px] text-[var(--foreground)]">
            {secretState.keyPrefix}
          </code>
        </DialogDescription>
      </div>

      {/* DawmUI .dk-secret-note：无框琥珀提醒行，杜绝套娃警告框 */}
      <p
        role="alert"
        className="dk-secret-note flex items-start gap-1.5 text-[12.5px] leading-relaxed text-[var(--status-limited)]"
      >
        <AlertTriangle
          className="mt-0.5 size-3.5 shrink-0"
          strokeWidth={1.75}
          aria-hidden="true"
        />
        <span>{SECRET_ONE_TIME_WARNING}</span>
      </p>

      {/* DawmUI .dk-secret-box：单一凹槽密钥条（内嵌只读明文与复制动作） */}
      <div className="space-y-1.5">
        <label
          htmlFor="one-time-secret-input"
          className="sr-only"
        >
          完整应用 API Key
        </label>
        <div className="dk-secret-box flex items-center gap-2 rounded-[9px] border border-[var(--border-strong)] bg-[var(--canvas)] py-1.5 pr-1.5 pl-3 transition-colors focus-within:border-[var(--primary)] focus-within:ring-[3px] focus-within:ring-[var(--focus-soft)]">
          <input
            ref={inputRef}
            id="one-time-secret-input"
            type="text"
            readOnly
            value={secretState.plaintext}
            autoComplete="off"
            spellCheck={false}
            aria-label="一次性完整密钥明文"
            onClick={handleSelectAll}
            onFocus={(event) => event.currentTarget.select()}
            className="font-mono-tech h-7 min-w-0 flex-1 bg-transparent text-[12.5px] text-[var(--foreground)] outline-none select-all"
          />
          <Button
            variant={copyStatus === 'copied' ? 'outline' : 'primary'}
            size="sm"
            aria-label="复制完整密钥"
            onClick={() => void handleCopy()}
            className="h-7 shrink-0 gap-1.5 px-2.5 text-[12px]"
          >
            {copyStatus === 'copied' ? (
              <Check
                className="size-3.5 text-[var(--status-normal)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
            ) : (
              <Copy className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
            )}
            <span>{copyStatus === 'copied' ? '已复制' : '复制完整密钥'}</span>
          </Button>
        </div>

        {copyStatus === 'failed' && (
          <p
            role="alert"
            className="text-[12px] leading-relaxed text-[var(--status-abnormal)]"
          >
            自动复制失败，请手动选中上方密钥复制后再关闭。
          </p>
        )}
      </div>

      {/* DawmUI .dk-secret-foot：底线确认与清晰复制回执栏 */}
      <div className="dk-secret-foot flex flex-wrap items-center justify-between gap-2.5 border-t border-[var(--border)] pt-3">
        <div className="min-w-0 text-[12px]">
          {copyStatus === 'copied' ? (
            <span
              role="status"
              aria-live="polite"
              className="inline-flex items-center gap-1.5 font-medium text-[var(--status-normal)]"
            >
              <Check className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
              <span>已复制到剪贴板</span>
            </span>
          ) : (
            <span className="text-[var(--muted-foreground)]">
              请妥善保存完整密钥后再关闭
            </span>
          )}
        </div>
        <Button
          variant={copyStatus === 'copied' ? 'primary' : 'outline'}
          size="sm"
          onClick={onClose}
        >
          我已妥善保存并关闭
        </Button>
      </div>
    </div>
  )
}

/**
 * 一次性完整密钥明文弹窗（DawmUI .dk-secret-receipt 单层平铺质感）：
 * - 明文仅存活于本次弹窗开启期间的局部 React 状态，关闭即销毁；
 * - 绝不落入 TanStack Query、Mutation、URL、history、localStorage、sessionStorage 或 Toast；
 * - 复制失败保持弹窗打开并选中只读文本供手动复制。
 */
export function KeySecretModal({
  secretState,
  hasUpperOverlay,
  onClose,
}: KeySecretModalProps) {
  const open = secretState !== null
  const lastTargetIdRef = useRef<string | null>(null)

  useLayoutEffect(() => {
    if (secretState) {
      lastTargetIdRef.current = secretState.keyId
    }
  }, [secretState])

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) {
          onClose()
        }
      }}
    >
      <DialogContent
        side="center"
        onPointerDownOutside={(event) => {
          // 防止误点遮罩导致一次性明文直接丢失
          event.preventDefault()
        }}
        onEscapeKeyDown={(event) => {
          if (hasUpperOverlay) {
            event.preventDefault()
          }
        }}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          restoreKeyOverlayFocus(lastTargetIdRef.current, 'keys-create-trigger')
        }}
        className="w-[min(520px,calc(100vw-24px))]"
      >
        {secretState && (
          <KeySecretModalBody
            key={`${secretState.action}:${secretState.keyId}:${secretState.keyPrefix}`}
            secretState={secretState}
            onClose={onClose}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

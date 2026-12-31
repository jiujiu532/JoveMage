import * as React from 'react'
import { AlertTriangle, Loader2, RefreshCw, ShieldAlert } from 'lucide-react'
import { ThemeControl } from '@/components/layout/ThemeControl'
import { BrandMark } from '@/components/ui/brand-mark'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import type { ConsoleErrorInfo } from '@/contracts/console'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'

function GateShell({ children }: { children: React.ReactNode }) {
  return (
    <main className="relative flex min-h-svh w-full items-center justify-center bg-[var(--background)] px-4 py-10 text-[var(--foreground)]">
      <div className="absolute top-4 right-4 sm:top-5 sm:right-6">
        <ThemeControl />
      </div>
      {children}
    </main>
  )
}

function GateBrandHeader({ title }: { title?: string }) {
  return (
    <div className="flex items-center gap-2.5">
      <span
        aria-hidden="true"
        className="flex size-8 shrink-0 items-center justify-center rounded-lg border border-[var(--border)] bg-[var(--background)] shadow-[var(--elevation-sm)]"
      >
        <BrandMark size={20} />
      </span>
      {title ? (
        <h1 className="text-page-title tracking-[-0.02em] text-[var(--foreground)]">
          {title}
        </h1>
      ) : (
        <span className="truncate text-[16px] font-semibold tracking-[-0.02em] text-[var(--foreground)]">
          JoveMage
        </span>
      )}
      <span className="font-mono-tech ml-auto shrink-0 text-[11px] font-medium text-[var(--muted-foreground)]">
        v{__APP_VERSION__}
      </span>
    </div>
  )
}

export interface AuthBootCheckingViewProps {
  /** 延迟显示加载提示的毫秒数，默认 150ms 以避免快网闪屏 */
  delayMs?: number
}

/**
 * 首次启动探测门禁视图：前 150ms 保持静默画布避免闪屏，超过阈值后展示轻量骨架与状态说明。
 */
export function AuthBootCheckingView({
  delayMs = 150,
}: AuthBootCheckingViewProps) {
  const showCheckingCard = useDelayedLoading(true, delayMs)

  if (!showCheckingCard) {
    return (
      <div
        className="flex min-h-svh flex-col bg-[var(--background)] text-[var(--foreground)]"
        aria-busy="true"
      />
    )
  }

  return (
    <GateShell>
      <Card
        role="status"
        aria-live="polite"
        aria-busy="true"
        className="w-full max-w-[380px] rounded-2xl border border-[var(--border)] bg-[var(--card)] p-6 shadow-[var(--shadow-md)]"
      >
        <GateBrandHeader />

        <div className="mt-5 flex items-center gap-2.5 text-[14px] font-medium text-[var(--foreground)]">
          <Loader2
            className="size-4 shrink-0 animate-spin text-[var(--primary)]"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>正在核查服务与会话状态...</span>
        </div>

        <p className="mt-1.5 text-[12.5px] leading-relaxed text-[var(--muted-foreground)]">
          正在确认服务可用性与当前登录状态，请稍候。
        </p>

        <div className="mt-5 space-y-2.5" aria-hidden="true">
          <div className="console-skeleton h-9 w-full rounded-lg" />
          <div className="console-skeleton h-9 w-3/4 rounded-lg" />
        </div>
      </Card>
    </GateShell>
  )
}

export interface AuthBootErrorViewProps {
  error?: ConsoleErrorInfo | null
  isRetrying?: boolean
  onRetry: () => void
}

/**
 * 启动探测失败门禁视图：遇到服务不可用、超时、无效 JSON 或矛盾状态时，
 * 仅展示明确说明与重试连接入口，绝不误导跳转首装或登录页。
 */
export function AuthBootErrorView({
  error,
  isRetrying = false,
  onRetry,
}: AuthBootErrorViewProps) {
  const message =
    error?.message ||
    '无法连接管理服务或服务端返回了无法识别的状态数据，请检查服务运行状态后重试。'

  return (
    <GateShell>
      <Card className="w-full max-w-[400px] rounded-2xl border border-[var(--border)] bg-[var(--card)] p-6 shadow-[var(--shadow-md)]">
        <GateBrandHeader title="无法确认服务状态" />

        <p className="mt-2 text-[13px] leading-relaxed text-[var(--muted-foreground)]">
          暂时无法连接管理服务，请确认服务正常运行后重试。
        </p>

        <div
          role="alert"
          aria-live="polite"
          className="mt-4 flex items-start gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-2.5 text-[12px] leading-relaxed text-[var(--status-abnormal)]"
        >
          <AlertTriangle
            className="mt-0.5 size-3.5 shrink-0"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>{message}</span>
        </div>

        <div className="mt-5">
          <Button
            type="button"
            variant="primary"
            disabled={isRetrying}
            aria-busy={isRetrying}
            onClick={onRetry}
            className="h-9 w-full rounded-lg font-medium"
          >
            {isRetrying ? (
              <>
                <Loader2
                  className="size-4 animate-spin"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>正在重新连接...</span>
              </>
            ) : (
              <>
                <RefreshCw
                  className="size-3.5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>重试连接</span>
              </>
            )}
          </Button>
        </div>
      </Card>
    </GateShell>
  )
}

export interface SessionUncertainViewProps {
  reason?: string | null
  isRechecking?: boolean
  onRecheck: () => void
}

/**
 * 会话结果未知锁定视图：退出或修改密码因网络中断/超时未获得明确结果时，
 * 立即锁定受保护视图，仅允许只读核查服务端会话状态，绝不自动重放写请求。
 */
export function SessionUncertainView({
  reason,
  isRechecking = false,
  onRecheck,
}: SessionUncertainViewProps) {
  const detail =
    reason ||
    '上一次登录状态变更未收到服务端响应，为避免重复操作已暂停访问。'

  return (
    <GateShell>
      <Card className="w-full max-w-[400px] rounded-2xl border border-[var(--border)] bg-[var(--card)] p-6 shadow-[var(--shadow-md)]">
        <GateBrandHeader title="登录状态待核查" />

        <p className="mt-2 text-[13px] leading-relaxed text-[var(--muted-foreground)]">
          当前已暂停控制台访问，请先核查登录状态后再继续操作。
        </p>

        <div
          role="alert"
          aria-live="polite"
          className="mt-4 flex items-start gap-2 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3.5 py-2.5 text-[12px] leading-relaxed text-[var(--status-limited)]"
        >
          <ShieldAlert
            className="mt-0.5 size-3.5 shrink-0"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>{detail}</span>
        </div>

        <div className="mt-5">
          <Button
            type="button"
            variant="primary"
            disabled={isRechecking}
            aria-busy={isRechecking}
            onClick={onRecheck}
            className="h-9 w-full rounded-lg font-medium"
          >
            {isRechecking ? (
              <>
                <Loader2
                  className="size-4 animate-spin"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>正在核查会话状态...</span>
              </>
            ) : (
              <>
                <RefreshCw
                  className="size-3.5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>重新核查会话状态</span>
              </>
            )}
          </Button>
        </div>
      </Card>
    </GateShell>
  )
}

import * as React from 'react'
import { AlertTriangle, Loader2, RefreshCw, ShieldAlert } from 'lucide-react'
import { ThemeControl } from '@/components/layout/ThemeControl'
import { Badge } from '@/components/ui/badge'
import { BrandMark } from '@/components/ui/brand-mark'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import type { ConsoleErrorInfo } from '@/contracts/console'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'

function GateShell({ children }: { children: React.ReactNode }) {
  return (
    <div className="flex min-h-dvh flex-col bg-[var(--canvas)] text-[var(--foreground)]">
      {/* 顶部轻栏：与登录页一致，仅提供主题切换 */}
      <header className="flex h-14 shrink-0 items-center justify-end gap-3 px-4 sm:px-6">
        <ThemeControl />
      </header>
      <main className="flex flex-1 items-center justify-center px-4 py-8 sm:px-6">
        {children}
      </main>
    </div>
  )
}

function GateBrandHeader({ badge }: { badge?: React.ReactNode }) {
  return (
    <div className="flex items-center justify-between gap-2">
      <div className="flex min-w-0 items-center gap-2.5">
        <BrandMark size={32} />
        <div className="flex min-w-0 items-baseline gap-1.5">
          <span className="truncate text-[16px] font-semibold tracking-[-0.02em] text-[var(--foreground)]">
            JoveMage
          </span>
          <span className="font-mono-tech shrink-0 text-[11px] font-medium text-[var(--muted-foreground)]">
            v{__APP_VERSION__}
          </span>
        </div>
      </div>
      {badge}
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
        className="flex min-h-dvh flex-col bg-[var(--canvas)] text-[var(--foreground)]"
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
        className="w-full max-w-[400px] border-[var(--border)] bg-[var(--card)] p-6 shadow-[var(--shadow-md)]"
      >
        <GateBrandHeader />

        <div className="mt-5 flex items-center gap-2.5 text-[14px] font-medium text-[var(--foreground)]">
          <Loader2
            className="h-4 w-4 shrink-0 animate-spin text-[var(--primary)]"
            aria-hidden="true"
          />
          <span>正在核查服务与会话状态...</span>
        </div>

        <p className="mt-1.5 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
          正在依次探测实例初始化与管理员登录状态，请稍候。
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
      <Card className="w-full max-w-[420px] border-[var(--border)] bg-[var(--card)] p-6 shadow-[var(--shadow-md)]">
        <GateBrandHeader
          badge={
            <Badge variant="abnormal" className="gap-1">
              <AlertTriangle className="h-3 w-3" aria-hidden="true" />
              <span>连接异常</span>
            </Badge>
          }
        />

        <div className="mt-5">
          <h1 className="text-[20px] font-semibold tracking-[-0.015em] text-[var(--foreground)]">
            无法确认实例状态
          </h1>
          <p className="mt-1 text-[13px] leading-relaxed text-[var(--muted-foreground)]">
            在确认实例初始化与会话状态前，系统不会进入控制台或展示初始化表单，请排查服务连接后重试。
          </p>
        </div>

        <div
          role="alert"
          aria-live="polite"
          className="mt-4 flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-2.5 text-[12px] leading-relaxed text-[var(--status-abnormal)]"
        >
          <AlertTriangle
            className="mt-0.5 h-3.5 w-3.5 shrink-0"
            aria-hidden="true"
          />
          <span>{message}</span>
        </div>

        <div className="mt-5">
          <Button
            type="button"
            variant="primary"
            size="lg"
            disabled={isRetrying}
            aria-busy={isRetrying}
            onClick={onRetry}
            className="w-full"
          >
            {isRetrying ? (
              <>
                <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />
                <span>正在重新连接...</span>
              </>
            ) : (
              <>
                <RefreshCw className="h-4 w-4" aria-hidden="true" />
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
    '上一次会话变更请求（退出登录或修改密码）因网络中断或响应超时未能确认结果，系统不会自动重放该写操作。'

  return (
    <GateShell>
      <Card className="w-full max-w-[420px] border-[var(--border)] bg-[var(--card)] p-6 shadow-[var(--shadow-md)]">
        <GateBrandHeader
          badge={
            <Badge variant="limited" className="gap-1">
              <ShieldAlert className="h-3 w-3" aria-hidden="true" />
              <span>状态待核查</span>
            </Badge>
          }
        />

        <div className="mt-5">
          <h1 className="text-[20px] font-semibold tracking-[-0.015em] text-[var(--foreground)]">
            会话结果未知，已暂停访问
          </h1>
          <p className="mt-1 text-[13px] leading-relaxed text-[var(--muted-foreground)]">
            为避免在状态未明时展示过期数据或重复提交敏感写入，当前已锁定受保护页面，请先只读核查服务端会话状态。
          </p>
        </div>

        <div
          role="alert"
          aria-live="polite"
          className="mt-4 flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3.5 py-2.5 text-[12px] leading-relaxed text-[var(--status-limited)]"
        >
          <ShieldAlert
            className="mt-0.5 h-3.5 w-3.5 shrink-0"
            aria-hidden="true"
          />
          <span>{detail}</span>
        </div>

        <div className="mt-5">
          <Button
            type="button"
            variant="primary"
            size="lg"
            disabled={isRechecking}
            aria-busy={isRechecking}
            onClick={onRecheck}
            className="w-full"
          >
            {isRechecking ? (
              <>
                <Loader2 className="h-4 w-4 animate-spin" aria-hidden="true" />
                <span>正在核查会话状态...</span>
              </>
            ) : (
              <>
                <RefreshCw className="h-4 w-4" aria-hidden="true" />
                <span>重新核查会话状态</span>
              </>
            )}
          </Button>
        </div>
      </Card>
    </GateShell>
  )
}

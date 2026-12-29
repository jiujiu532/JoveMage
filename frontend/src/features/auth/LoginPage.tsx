import * as React from 'react'
import { zodResolver } from '@hookform/resolvers/zod'
import {
  AlertCircle,
  Clock,
  Eye,
  EyeOff,
  FlaskConical,
  Info,
  Loader2,
  LockKeyhole,
} from 'lucide-react'
import { useForm } from 'react-hook-form'
import { z } from 'zod'
import { ThemeControl } from '@/components/layout/ThemeControl'
import { Badge } from '@/components/ui/badge'
import { BrandMark } from '@/components/ui/brand-mark'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { ConsoleServiceError } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { sanitizeRedirectTarget } from '@/lib/routes'

export interface LoginPageProps {
  redirectTo: string
  onLoginSuccess: (safeTarget: string) => void
}

function createLoginFormSchema(isDemoPreview: boolean) {
  return z.object({
    password: z.string().refine((value) => value.trim().length > 0, {
      message: isDemoPreview ? '请输入演示密码' : '请输入管理员密码',
    }),
  })
}

type LoginFormValues = z.infer<ReturnType<typeof createLoginFormSchema>>

export function LoginPage({ redirectTo, onLoginSuccess }: LoginPageProps) {
  const { auth, demoControls } = useConsoleServices()
  const session = useAuthSession()
  const isDemoPreview =
    __DEMO_MODE__ && (Boolean(demoControls) || session.isDemoPreview)
  const loginFormSchema = React.useMemo(
    () => createLoginFormSchema(isDemoPreview),
    [isDemoPreview],
  )

  const [showPassword, setShowPassword] = React.useState(false)
  const [submitting, setSubmitting] = React.useState(false)
  const [authError, setAuthError] = React.useState<string | null>(null)
  const [rateLimitRemaining, setRateLimitRemaining] = React.useState(0)
  const [rateLimitExpiredNotice, setRateLimitExpiredNotice] = React.useState<
    string | null
  >(null)

  const submittingRef = React.useRef(false)
  const rateLimitRef = React.useRef(0)
  const passwordInputRef = React.useRef<HTMLInputElement | null>(null)
  const abortRef = React.useRef<AbortController | null>(null)

  const {
    register,
    handleSubmit,
    setValue,
    formState: { errors },
  } = useForm<LoginFormValues>({
    resolver: zodResolver(loginFormSchema),
    defaultValues: { password: '' },
    shouldFocusError: false,
  })

  // 每秒递减 429 限流倒计时，归零后自动恢复可提交并保留提示
  React.useEffect(() => {
    rateLimitRef.current = rateLimitRemaining
    if (rateLimitRemaining <= 0) return
    const timer = window.setTimeout(() => {
      setRateLimitRemaining((prev) => {
        const next = Math.max(0, prev - 1)
        rateLimitRef.current = next
        return next
      })
    }, 1000)
    return () => {
      window.clearTimeout(timer)
    }
  }, [rateLimitRemaining])

  // 组件卸载时中止在途请求并清空密码状态
  React.useEffect(() => {
    return () => {
      abortRef.current?.abort()
      abortRef.current = null
      setValue('password', '', { shouldValidate: false, shouldDirty: false })
    }
  }, [setValue])

  const {
    ref: registerPasswordRef,
    onChange: registerPasswordOnChange,
    ...passwordField
  } = register('password')

  const safeTarget = sanitizeRedirectTarget(redirectTo)
  const isRateLimited = rateLimitRemaining > 0
  const sessionNotice = session.sessionNotice?.trim() || null

  const activeRateLimitMessage = isRateLimited
    ? `登录尝试过于频繁，请在 ${rateLimitRemaining} 秒后重试`
    : rateLimitExpiredNotice

  const errorMessage =
    activeRateLimitMessage ?? authError ?? errors.password?.message ?? null
  const isWarningToneError = Boolean(activeRateLimitMessage)

  const handleFormSubmit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (submittingRef.current || rateLimitRef.current > 0) return
    submittingRef.current = true

    const runValidatedSubmit = handleSubmit(
      async (values) => {
        setAuthError(null)
        setRateLimitExpiredNotice(null)
        auth.clearNotice?.()
        setSubmitting(true)
        const controller = new AbortController()
        abortRef.current = controller

        try {
          await auth.login(values.password, controller.signal)
          if (controller.signal.aborted) {
            submittingRef.current = false
            setSubmitting(false)
            return
          }
          setValue('password', '', {
            shouldValidate: false,
            shouldDirty: false,
          })
          submittingRef.current = false
          setSubmitting(false)
          onLoginSuccess(safeTarget)
        } catch (err) {
          if (err instanceof DOMException && err.name === 'AbortError') {
            submittingRef.current = false
            setSubmitting(false)
            return
          }

          if (err instanceof ConsoleServiceError) {
            if (err.kind === 'rate_limited') {
              const retrySecs =
                typeof err.retryAfterSeconds === 'number' &&
                Number.isFinite(err.retryAfterSeconds) &&
                err.retryAfterSeconds > 0
                  ? Math.ceil(err.retryAfterSeconds)
                  : 0
              if (retrySecs > 0) {
                rateLimitRef.current = retrySecs
                setRateLimitRemaining(retrySecs)
                setRateLimitExpiredNotice(
                  '登录尝试过于频繁，冷却已结束，可重新尝试登录。',
                )
                setAuthError(null)
              } else {
                setRateLimitRemaining(0)
                setRateLimitExpiredNotice(null)
                setAuthError(
                  err.message || '登录尝试过于频繁，请冷却结束后再试。',
                )
              }
              submittingRef.current = false
              setSubmitting(false)
              return
            }

            if (
              err.kind === 'invalid_credentials' ||
              err.kind === 'unauthorized'
            ) {
              setAuthError(
                err.message || '管理员密码不正确，请核对后重试。',
              )
              setValue('password', '', {
                shouldValidate: false,
                shouldDirty: false,
              })
              submittingRef.current = false
              setSubmitting(false)
              passwordInputRef.current?.focus()
              return
            }

            // 403 同源拒绝、503 未配置/维护态、网络异常等展示白名单安全中文提示
            setAuthError(
              err.message || '登录请求未能完成，请检查服务状态后重试。',
            )
            submittingRef.current = false
            setSubmitting(false)
            return
          }

          // F0 模拟预览模式保留原有 Error 提示与清框回焦；真实模式绝不透传未知错误原文
          const fallbackMessage =
            isDemoPreview && err instanceof Error && err.message
              ? err.message
              : '登录请求未能完成，请核对网络与服务状态后重试。'
          setAuthError(fallbackMessage)
          if (isDemoPreview) {
            setValue('password', '', {
              shouldValidate: false,
              shouldDirty: false,
            })
            submittingRef.current = false
            setSubmitting(false)
            passwordInputRef.current?.focus()
            return
          }
          submittingRef.current = false
          setSubmitting(false)
        } finally {
          if (abortRef.current === controller) {
            abortRef.current = null
          }
        }
      },
      () => {
        setAuthError(null)
        submittingRef.current = false
        passwordInputRef.current?.focus()
      },
    )

    void runValidatedSubmit(event).catch(() => {
      submittingRef.current = false
      setSubmitting(false)
    })
  }

  return (
    <div className="flex min-h-dvh flex-col bg-[var(--canvas)] text-[var(--foreground)]">
      {/* 顶部轻栏：保持极简，仅提供主题切换 */}
      <header className="flex h-14 shrink-0 items-center justify-end gap-3 px-4 sm:px-6">
        <ThemeControl />
      </header>

      <main className="flex flex-1 items-center justify-center px-4 py-8 sm:px-6">
        <Card className="w-full max-w-[400px] border-[var(--border)] bg-[var(--card)] p-6 shadow-[var(--shadow-md)]">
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
            {isDemoPreview && (
              <Badge variant="primary" className="gap-1">
                <FlaskConical className="h-3 w-3" aria-hidden="true" />
                <span>模拟预览</span>
              </Badge>
            )}
          </div>

          <div className="mt-5">
            <h1 className="text-[20px] font-semibold tracking-[-0.015em] text-[var(--foreground)]">
              管理员登录
            </h1>
            <p className="mt-1 text-[13px] leading-relaxed text-[var(--muted-foreground)]">
              验证身份后进入控制台，查看渠道运行状态与账号详情。
            </p>
          </div>

          {sessionNotice && (
            <div
              role="status"
              aria-live="polite"
              className="mt-4 flex items-start gap-2 rounded-lg border border-[var(--status-info-border)] bg-[var(--status-info-bg)] px-3.5 py-2.5 text-[12px] leading-relaxed text-[var(--status-info)]"
            >
              <Info
                className="mt-0.5 h-3.5 w-3.5 shrink-0"
                aria-hidden="true"
              />
              <span>{sessionNotice}</span>
            </div>
          )}

          {isDemoPreview && (
            <div className="mt-4 rounded-lg border border-[var(--primary-soft-border)] bg-[var(--primary-soft)] px-3.5 py-2.5">
              <p className="text-[12px] leading-relaxed text-[var(--foreground)]">
                模拟预览模式：请输入公开示例密码{' '}
                <code className="font-mono-tech rounded border border-[var(--border)] bg-[var(--card)] px-1.5 py-0.5 text-[12px] font-semibold text-[var(--primary-text)]">
                  demo
                </code>{' '}
                进入（不会发送任何真实请求，也不会保存输入）
              </p>
            </div>
          )}

          <form
            onSubmit={handleFormSubmit}
            noValidate
            className="mt-5 space-y-4"
          >
            <div className="space-y-1.5">
              <label
                htmlFor="login-password"
                className="flex items-center gap-1.5 text-[13px] font-medium text-[var(--foreground)]"
              >
                <LockKeyhole
                  className="h-3.5 w-3.5 text-[var(--muted-foreground)]"
                  aria-hidden="true"
                />
                <span>管理员密码</span>
              </label>

              <div className="relative">
                <Input
                  id="login-password"
                  type={showPassword ? 'text' : 'password'}
                  autoComplete="off"
                  autoCapitalize="off"
                  autoCorrect="off"
                  spellCheck={false}
                  placeholder={
                    isDemoPreview ? '请输入示例密码 demo' : '请输入管理员密码'
                  }
                  readOnly={submitting}
                  aria-busy={submitting}
                  aria-invalid={Boolean(errorMessage)}
                  aria-describedby={
                    errorMessage ? 'login-password-error' : undefined
                  }
                  className="h-10 pr-10 text-[14px]"
                  {...passwordField}
                  onChange={(event) => {
                    if (authError) {
                      setAuthError(null)
                    }
                    void registerPasswordOnChange(event)
                  }}
                  ref={(element) => {
                    registerPasswordRef(element)
                    passwordInputRef.current = element
                  }}
                />

                <button
                  type="button"
                  onClick={() => setShowPassword((prev) => !prev)}
                  aria-label={showPassword ? '隐藏密码' : '显示密码'}
                  aria-pressed={showPassword}
                  className="absolute right-1.5 top-1/2 inline-flex h-7 w-7 -translate-y-1/2 items-center justify-center rounded-md text-[var(--muted-foreground)] transition-colors hover:bg-[var(--elevated)] hover:text-[var(--foreground)] cursor-pointer"
                >
                  {showPassword ? (
                    <EyeOff className="h-4 w-4" aria-hidden="true" />
                  ) : (
                    <Eye className="h-4 w-4" aria-hidden="true" />
                  )}
                </button>
              </div>
            </div>

            {errorMessage && (
              <div
                id="login-password-error"
                role="alert"
                aria-live="polite"
                className={
                  isWarningToneError
                    ? 'flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12px] leading-relaxed text-[var(--status-limited)]'
                    : 'flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] leading-relaxed text-[var(--status-abnormal)]'
                }
              >
                {isWarningToneError ? (
                  <Clock
                    className="mt-0.5 h-3.5 w-3.5 shrink-0"
                    aria-hidden="true"
                  />
                ) : (
                  <AlertCircle
                    className="mt-0.5 h-3.5 w-3.5 shrink-0"
                    aria-hidden="true"
                  />
                )}
                <span className="num-tabular">{errorMessage}</span>
              </div>
            )}

            <Button
              type="submit"
              variant="primary"
              size="lg"
              disabled={submitting || isRateLimited}
              className="w-full"
            >
              {submitting ? (
                <>
                  <Loader2
                    className="h-4 w-4 animate-spin"
                    aria-hidden="true"
                  />
                  <span>正在进入...</span>
                </>
              ) : isRateLimited ? (
                <span className="num-tabular">
                  请在 {rateLimitRemaining} 秒后重试
                </span>
              ) : (
                <span>进入控制台</span>
              )}
            </Button>

            {safeTarget !== '/' && (
              <p className="text-center text-[12px] text-[var(--muted-foreground)]">
                登录成功后将自动返回原目标页面
              </p>
            )}
          </form>
        </Card>
      </main>
    </div>
  )
}

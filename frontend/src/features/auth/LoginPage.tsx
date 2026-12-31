import * as React from 'react'
import { zodResolver } from '@hookform/resolvers/zod'
import { AlertCircle, Clock, Info, Loader2 } from 'lucide-react'
import { useForm } from 'react-hook-form'
import { z } from 'zod'
import { ThemeControl } from '@/components/layout/ThemeControl'
import { BrandMark } from '@/components/ui/brand-mark'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { PasswordEyeButton } from '@/components/ui/password-eye-button'
import { ConsoleServiceError } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { sanitizeRedirectTarget } from '@/lib/routes'

export interface LoginPageProps {
  redirectTo: string
  onLoginSuccess: (safeTarget: string) => void
}

const loginFormSchema = z.object({
  password: z.string().refine((value) => value.trim().length > 0, {
    message: '请输入管理员密码',
  }),
})

type LoginFormValues = z.infer<typeof loginFormSchema>

export function LoginPage({ redirectTo, onLoginSuccess }: LoginPageProps) {
  const { auth } = useConsoleServices()
  const session = useAuthSession()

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

          // 未知非受控异常绝不透传原文，统一展示白名单安全中文提示
          setAuthError('登录请求未能完成，请核对网络与服务状态后重试。')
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
    <main className="relative flex min-h-svh w-full items-center justify-center bg-[var(--background)] px-4 py-10 text-[var(--foreground)]">
      {/* 右上角轻量悬浮主题切换按钮 */}
      <div className="absolute top-4 right-4 sm:top-5 sm:right-6">
        <ThemeControl />
      </div>

      <Card className="w-full max-w-[380px] rounded-2xl border border-[var(--border)] bg-[var(--card)] p-6 shadow-[var(--shadow-md)]">
        <div className="flex flex-col gap-1.5">
          <div className="flex items-center gap-2.5">
            <span
              aria-hidden="true"
              className="flex size-8 shrink-0 items-center justify-center rounded-lg border border-[var(--border)] bg-[var(--background)] shadow-[var(--elevation-sm)]"
            >
              <BrandMark size={20} />
            </span>
            <h1 className="text-page-title tracking-[-0.02em] text-[var(--foreground)]">
              JoveMage
            </h1>
            <span className="font-mono-tech ml-auto shrink-0 text-[11px] font-medium text-[var(--muted-foreground)]">
              v{__APP_VERSION__}
            </span>
          </div>
          <p className="text-[13px] leading-relaxed text-[var(--muted-foreground)]">
            输入管理员密码进入控制台
          </p>
        </div>

        {sessionNotice && (
          <div
            role="status"
            aria-live="polite"
            className="mt-4 flex items-start gap-2 rounded-xl border border-[var(--status-info-border)] bg-[var(--status-info-bg)] px-3.5 py-2.5 text-[12px] leading-relaxed text-[var(--status-info)]"
          >
            <Info
              className="mt-0.5 size-3.5 shrink-0"
              strokeWidth={1.75}
              aria-hidden="true"
            />
            <span>{sessionNotice}</span>
          </div>
        )}

        <form onSubmit={handleFormSubmit} noValidate className="mt-5 space-y-4">
          <div className="space-y-1.5">
            <label
              htmlFor="login-password"
              className="block text-[13px] font-medium text-[var(--foreground)]"
            >
              管理员密码
            </label>

            <div className="relative flex items-center">
              <Input
                id="login-password"
                type={showPassword ? 'text' : 'password'}
                autoComplete="off"
                autoCapitalize="off"
                autoCorrect="off"
                spellCheck={false}
                placeholder="请输入管理员密码"
                readOnly={submitting}
                aria-busy={submitting}
                aria-invalid={Boolean(errorMessage)}
                aria-describedby={
                  errorMessage ? 'login-password-error' : undefined
                }
                className="h-9 rounded-lg pr-9"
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

              <PasswordEyeButton
                revealed={showPassword}
                disabled={submitting}
                showLabel="显示密码"
                hideLabel="隐藏密码"
                onToggle={() => setShowPassword((prev) => !prev)}
                className="absolute right-1.5"
              />
            </div>
          </div>

          {errorMessage && (
            <div
              id="login-password-error"
              role="alert"
              aria-live="polite"
              className={
                isWarningToneError
                  ? 'flex items-start gap-2 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3 py-2 text-[12px] leading-relaxed text-[var(--status-limited)]'
                  : 'flex items-start gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] leading-relaxed text-[var(--status-abnormal)]'
              }
            >
              {isWarningToneError ? (
                <Clock
                  className="mt-0.5 size-3.5 shrink-0"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
              ) : (
                <AlertCircle
                  className="mt-0.5 size-3.5 shrink-0"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
              )}
              <span className="num-tabular">{errorMessage}</span>
            </div>
          )}

          <Button
            type="submit"
            variant="primary"
            disabled={submitting || isRateLimited}
            className="mt-0.5 h-9 w-full rounded-lg font-medium"
          >
            {submitting ? (
              <>
                <Loader2
                  className="size-4 animate-spin"
                  strokeWidth={1.75}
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
  )
}

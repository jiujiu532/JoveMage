import * as React from 'react'
import { zodResolver } from '@hookform/resolvers/zod'
import { AlertCircle, Loader2 } from 'lucide-react'
import { useForm } from 'react-hook-form'
import { z } from 'zod'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { PasswordEyeButton } from '@/components/ui/password-eye-button'
import { ConsoleServiceError } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'

export interface ChangePasswordDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  onPasswordChanged: () => void
}

const utf8Encoder = new TextEncoder()

function getUtf8ByteLength(value: string): number {
  return utf8Encoder.encode(value).length
}

const changePasswordSchema = z
  .object({
    currentPassword: z.string(),
    newPassword: z.string(),
    confirmPassword: z.string(),
  })
  .superRefine((data, ctx) => {
    if (data.currentPassword.trim().length === 0) {
      ctx.addIssue({
        code: 'custom',
        path: ['currentPassword'],
        message: '请输入当前管理员密码',
      })
    }

    const trimmedNew = data.newPassword.trim()
    if (trimmedNew.length === 0) {
      ctx.addIssue({
        code: 'custom',
        path: ['newPassword'],
        message: '请输入新管理员密码，且不能为空白',
      })
    } else if (getUtf8ByteLength(trimmedNew) < 8) {
      ctx.addIssue({
        code: 'custom',
        path: ['newPassword'],
        message: '新密码去除首尾空白后至少需要 8 字节（UTF-8）',
      })
    } else if (data.newPassword === data.currentPassword) {
      ctx.addIssue({
        code: 'custom',
        path: ['newPassword'],
        message: '新密码不能与当前密码相同',
      })
    }

    if (data.confirmPassword.length === 0) {
      ctx.addIssue({
        code: 'custom',
        path: ['confirmPassword'],
        message: '请再次输入新密码以确认',
      })
    } else if (data.confirmPassword !== data.newPassword) {
      ctx.addIssue({
        code: 'custom',
        path: ['confirmPassword'],
        message: '两次输入的新密码必须完全一致',
      })
    }
  })

type ChangePasswordFormValues = z.infer<typeof changePasswordSchema>

const EMPTY_VALUES: ChangePasswordFormValues = {
  currentPassword: '',
  newPassword: '',
  confirmPassword: '',
}

interface ChangePasswordDialogBodyProps {
  onRequestClose: () => void
  onSubmittingChange: (submitting: boolean) => void
  onPasswordChanged: () => void
}

/**
 * 弹窗内部表单：随弹窗关闭立即卸载并清空全部敏感输入，避免在 Effect 中同步 setState。
 */
function ChangePasswordDialogBody({
  onRequestClose,
  onSubmittingChange,
  onPasswordChanged,
}: ChangePasswordDialogBodyProps) {
  const { auth } = useConsoleServices()

  const [showCurrent, setShowCurrent] = React.useState(false)
  const [showNew, setShowNew] = React.useState(false)
  const [showConfirm, setShowConfirm] = React.useState(false)
  const [submitting, setSubmitting] = React.useState(false)
  const [submitError, setSubmitError] = React.useState<string | null>(null)

  const submittingRef = React.useRef(false)
  const mountedRef = React.useRef(true)
  const currentPasswordRef = React.useRef<HTMLInputElement | null>(null)

  const {
    register,
    handleSubmit,
    reset,
    setValue,
    setError,
    clearErrors,
    formState: { errors },
  } = useForm<ChangePasswordFormValues>({
    resolver: zodResolver(changePasswordSchema),
    defaultValues: EMPTY_VALUES,
    shouldFocusError: true,
  })

  const clearSensitiveState = React.useCallback(() => {
    reset(EMPTY_VALUES)
    setShowCurrent(false)
    setShowNew(false)
    setShowConfirm(false)
    setSubmitError(null)
  }, [reset])

  // 组件卸载（含关闭弹窗）时立即清空内存中的密码状态
  React.useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      reset(EMPTY_VALUES)
      onSubmittingChange(false)
    }
  }, [reset, onSubmittingChange])

  const {
    ref: registerCurrentRef,
    onChange: registerCurrentOnChange,
    ...currentPasswordField
  } = register('currentPassword')
  const { onChange: registerNewOnChange, ...newPasswordField } =
    register('newPassword')
  const { onChange: registerConfirmOnChange, ...confirmPasswordField } =
    register('confirmPassword')

  const updateSubmitting = (next: boolean) => {
    submittingRef.current = next
    setSubmitting(next)
    onSubmittingChange(next)
  }

  const handleFormSubmit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (submittingRef.current) return
    submittingRef.current = true

    const runValidatedSubmit = handleSubmit(
      async (values) => {
        setSubmitError(null)
        if (!auth.changePassword) {
          setSubmitError('当前模式不支持修改管理员密码。')
          submittingRef.current = false
          return
        }

        updateSubmitting(true)
        try {
          await auth.changePassword({
            currentPassword: values.currentPassword,
            newPassword: values.newPassword,
          })
          if (mountedRef.current) {
            clearSensitiveState()
            updateSubmitting(false)
            onRequestClose()
          }
          // 改密成功后 authService 可能已同步卸载受保护外壳，仍必须完成无回跳登录导航
          onPasswordChanged()
        } catch (err) {
          if (!mountedRef.current) return
          updateSubmitting(false)

          if (err instanceof ConsoleServiceError) {
            if (err.outcomeUnknown || err.kind === 'network_unknown') {
              // authService 已将 session 切至 session_uncertain，关闭弹窗交由根壳展示结果未知锁定视图
              clearSensitiveState()
              onRequestClose()
              return
            }

            if (
              err.kind === 'invalid_credentials' ||
              err.code === 'invalid_credentials'
            ) {
              const credMessage = '当前管理员密码不正确，请核对后重试'
              setError('currentPassword', {
                type: 'server',
                message: credMessage,
              })
              setSubmitError(credMessage)
              setValue('currentPassword', '', {
                shouldValidate: false,
                shouldDirty: false,
              })
              currentPasswordRef.current?.focus()
              return
            }

            // 400 / 403 CSRF / 5xx：在弹窗内展示明确错误，不关窗、不谎报成功
            setSubmitError(
              err.message || '修改管理员密码失败，请检查输入或刷新页面后重试。',
            )
            return
          }

          setSubmitError('修改管理员密码未能完成，请稍后重试。')
        }
      },
      () => {
        setSubmitError(null)
        submittingRef.current = false
      },
    )

    void runValidatedSubmit(event).catch(() => {
      if (!mountedRef.current) return
      updateSubmitting(false)
    })
  }

  return (
    <form onSubmit={handleFormSubmit} noValidate className="mt-5 space-y-4">
      {submitError && (
        <div
          role="alert"
          aria-live="polite"
          className="flex items-start gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] leading-relaxed text-[var(--status-abnormal)]"
        >
          <AlertCircle
            className="mt-0.5 size-3.5 shrink-0"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>{submitError}</span>
        </div>
      )}

      {/* 当前管理员密码 */}
      <div className="space-y-1.5">
        <label
          htmlFor="change-current-password"
          className="block text-[13px] font-medium text-[var(--foreground)]"
        >
          当前管理员密码
        </label>
        <div className="relative flex items-center">
          <Input
            id="change-current-password"
            type={showCurrent ? 'text' : 'password'}
            autoComplete="off"
            autoCapitalize="off"
            autoCorrect="off"
            spellCheck={false}
            placeholder="请输入当前管理员密码"
            readOnly={submitting}
            aria-invalid={Boolean(errors.currentPassword)}
            aria-describedby={
              errors.currentPassword
                ? 'change-current-password-error'
                : undefined
            }
            className="h-9 rounded-lg pr-9"
            {...currentPasswordField}
            onChange={(event) => {
              if (submitError) setSubmitError(null)
              if (errors.currentPassword) clearErrors('currentPassword')
              void registerCurrentOnChange(event)
            }}
            ref={(element) => {
              registerCurrentRef(element)
              currentPasswordRef.current = element
            }}
          />
          <PasswordEyeButton
            revealed={showCurrent}
            disabled={submitting}
            showLabel="显示当前密码"
            hideLabel="隐藏当前密码"
            onToggle={() => setShowCurrent((prev) => !prev)}
            className="absolute right-1.5"
          />
        </div>
        {errors.currentPassword?.message && (
          <p
            id="change-current-password-error"
            className="text-[12px] text-[var(--status-abnormal)]"
          >
            {errors.currentPassword.message}
          </p>
        )}
      </div>

      {/* 新管理员密码 */}
      <div className="space-y-1.5">
        <label
          htmlFor="change-new-password"
          className="block text-[13px] font-medium text-[var(--foreground)]"
        >
          新管理员密码
        </label>
        <div className="relative flex items-center">
          <Input
            id="change-new-password"
            type={showNew ? 'text' : 'password'}
            autoComplete="new-password"
            autoCapitalize="off"
            autoCorrect="off"
            spellCheck={false}
            placeholder="至少 8 字节，不含纯空白"
            readOnly={submitting}
            aria-invalid={Boolean(errors.newPassword)}
            aria-describedby={
              errors.newPassword ? 'change-new-password-error' : undefined
            }
            className="h-9 rounded-lg pr-9"
            {...newPasswordField}
            onChange={(event) => {
              if (submitError) setSubmitError(null)
              if (errors.newPassword) clearErrors('newPassword')
              void registerNewOnChange(event)
            }}
          />
          <PasswordEyeButton
            revealed={showNew}
            disabled={submitting}
            showLabel="显示新密码"
            hideLabel="隐藏新密码"
            onToggle={() => setShowNew((prev) => !prev)}
            className="absolute right-1.5"
          />
        </div>
        {errors.newPassword?.message && (
          <p
            id="change-new-password-error"
            className="text-[12px] text-[var(--status-abnormal)]"
          >
            {errors.newPassword.message}
          </p>
        )}
      </div>

      {/* 确认新密码 */}
      <div className="space-y-1.5">
        <label
          htmlFor="change-confirm-password"
          className="block text-[13px] font-medium text-[var(--foreground)]"
        >
          确认新密码
        </label>
        <div className="relative flex items-center">
          <Input
            id="change-confirm-password"
            type={showConfirm ? 'text' : 'password'}
            autoComplete="new-password"
            autoCapitalize="off"
            autoCorrect="off"
            spellCheck={false}
            placeholder="再次输入新管理员密码"
            readOnly={submitting}
            aria-invalid={Boolean(errors.confirmPassword)}
            aria-describedby={
              errors.confirmPassword
                ? 'change-confirm-password-error'
                : undefined
            }
            className="h-9 rounded-lg pr-9"
            {...confirmPasswordField}
            onChange={(event) => {
              if (submitError) setSubmitError(null)
              if (errors.confirmPassword) clearErrors('confirmPassword')
              void registerConfirmOnChange(event)
            }}
          />
          <PasswordEyeButton
            revealed={showConfirm}
            disabled={submitting}
            showLabel="显示确认新密码"
            hideLabel="隐藏确认新密码"
            onToggle={() => setShowConfirm((prev) => !prev)}
            className="absolute right-1.5"
          />
        </div>
        {errors.confirmPassword?.message && (
          <p
            id="change-confirm-password-error"
            className="text-[12px] text-[var(--status-abnormal)]"
          >
            {errors.confirmPassword.message}
          </p>
        )}
      </div>

      <div className="flex items-center justify-end gap-2 pt-2">
        <Button
          type="button"
          variant="secondary"
          disabled={submitting}
          onClick={() => {
            clearSensitiveState()
            onRequestClose()
          }}
        >
          取消
        </Button>
        <Button
          type="submit"
          variant="primary"
          disabled={submitting}
          aria-busy={submitting}
        >
          {submitting ? (
            <>
              <Loader2
                className="size-4 animate-spin"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>正在更新密码...</span>
            </>
          ) : (
            <span>确认修改</span>
          )}
        </Button>
      </div>
    </form>
  )
}

export function ChangePasswordDialog({
  open,
  onOpenChange,
  onPasswordChanged,
}: ChangePasswordDialogProps) {
  const [submitting, setSubmitting] = React.useState(false)
  const submittingRef = React.useRef(false)

  const handleSubmittingChange = React.useCallback((next: boolean) => {
    submittingRef.current = next
    setSubmitting(next)
  }, [])

  const handleDialogOpenChange = (nextOpen: boolean) => {
    if (!nextOpen && submittingRef.current) {
      return
    }
    onOpenChange(nextOpen)
  }

  return (
    <Dialog open={open} onOpenChange={handleDialogOpenChange}>
      <DialogContent
        side="center"
        hideCloseButton={submitting}
        onEscapeKeyDown={(event) => {
          if (submittingRef.current) {
            event.preventDefault()
          }
        }}
        onPointerDownOutside={(event) => {
          if (submittingRef.current) {
            event.preventDefault()
          }
        }}
        className="w-[min(440px,calc(100vw-24px))] p-6"
      >
        <div className="pr-8">
          <DialogTitle className="text-[16px]">修改管理员密码</DialogTitle>
          <DialogDescription className="mt-1 leading-relaxed">
            修改成功后将退出当前及所有已登录会话，需使用新密码重新登录。
          </DialogDescription>
        </div>

        {open && (
          <ChangePasswordDialogBody
            onRequestClose={() => onOpenChange(false)}
            onSubmittingChange={handleSubmittingChange}
            onPasswordChanged={onPasswordChanged}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

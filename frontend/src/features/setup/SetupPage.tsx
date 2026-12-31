import * as React from 'react'
import { zodResolver } from '@hookform/resolvers/zod'
import {
  AlertCircle,
  AlertTriangle,
  Info,
  Loader2,
  RefreshCw,
} from 'lucide-react'
import { Controller, useForm, useWatch } from 'react-hook-form'
import { z } from 'zod'
import { ThemeControl } from '@/components/layout/ThemeControl'
import { Badge } from '@/components/ui/badge'
import { BrandMark } from '@/components/ui/brand-mark'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { PasswordEyeButton } from '@/components/ui/password-eye-button'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  ConsoleServiceError,
  type AuthSession,
  type SetupBackend,
  type SetupDatabaseInfo,
  type SetupSubmitInput,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'

export interface SetupPageProps {
  onSetupCompleted: () => void
  onAlreadyInstalled?: () => void
}

const utf8Encoder = new TextEncoder()

function getUtf8ByteLength(value: string): number {
  return utf8Encoder.encode(value).length
}

const BACKEND_LABEL_MAP: Record<SetupBackend, string> = {
  sqlite: 'SQLite',
  mysql: 'MySQL',
  postgres: 'PostgreSQL',
}

const MYSQL_TLS_OPTIONS = [
  { value: 'preferred', label: '优先加密（preferred）' },
  { value: 'false', label: '关闭 TLS（false）' },
  { value: 'skip-verify', label: '加密跳过证书校验（skip-verify）' },
  { value: 'true', label: '强制校验 CA（true）' },
] as const

const POSTGRES_TLS_OPTIONS = [
  { value: 'prefer', label: '优先加密（prefer）' },
  { value: 'disable', label: '关闭 SSL（disable）' },
  { value: 'require', label: '强制加密（require）' },
  { value: 'verify-ca', label: '校验 CA（verify-ca）' },
  { value: 'verify-full', label: '校验 CA 与域名（verify-full）' },
] as const

const MYSQL_TLS_VALUE_SET = new Set<string>(
  MYSQL_TLS_OPTIONS.map((item) => item.value),
)
const POSTGRES_TLS_VALUE_SET = new Set<string>(
  POSTGRES_TLS_OPTIONS.map((item) => item.value),
)

const OUTCOME_UNKNOWN_CODES = new Set<string>([
  'setup_timeout',
  'runtime_activation_failed',
  'server_shutting_down',
])

const DEFAULT_SUPPORTED_BACKENDS: SetupBackend[] = [
  'sqlite',
  'mysql',
  'postgres',
]

interface SetupFormValues {
  adminPassword: string
  confirmPassword: string
  backend: SetupBackend
  host: string
  port: string
  database: string
  username: string
  dbPassword: string
  tlsMode: string
}

function defaultPortForBackend(backend: SetupBackend): string {
  if (backend === 'mysql') return '3306'
  if (backend === 'postgres') return '5432'
  return ''
}

function defaultTlsForBackend(backend: SetupBackend): string {
  if (backend === 'mysql') return 'preferred'
  if (backend === 'postgres') return 'prefer'
  return ''
}

function resolveInitialFormValues(
  dbInfo: SetupDatabaseInfo | null,
): SetupFormValues {
  const supported =
    dbInfo?.supportedBackends && dbInfo.supportedBackends.length > 0
      ? dbInfo.supportedBackends
      : DEFAULT_SUPPORTED_BACKENDS
  const backend: SetupBackend =
    dbInfo?.backend && supported.includes(dbInfo.backend)
      ? dbInfo.backend
      : (supported[0] ?? 'sqlite')
  const dsnManaged = Boolean(dbInfo?.dsnManagedByEnv)

  return {
    adminPassword: '',
    confirmPassword: '',
    backend,
    host: '',
    port: dsnManaged ? '' : defaultPortForBackend(backend),
    database: '',
    username: '',
    dbPassword: '',
    tlsMode: dsnManaged ? '' : defaultTlsForBackend(backend),
  }
}

function createSetupFormSchema(options: {
  supportedBackends: readonly SetupBackend[]
  dsnManagedByEnv: boolean
}) {
  return z
    .object({
      adminPassword: z.string(),
      confirmPassword: z.string(),
      backend: z.enum(['sqlite', 'mysql', 'postgres']),
      host: z.string(),
      port: z.string(),
      database: z.string(),
      username: z.string(),
      dbPassword: z.string(),
      tlsMode: z.string(),
    })
    .superRefine((data, ctx) => {
      const trimmedPw = data.adminPassword.trim()
      if (trimmedPw.length === 0) {
        ctx.addIssue({
          code: 'custom',
          path: ['adminPassword'],
          message: '管理员密码不能为空白，请设置至少 8 字节密码',
        })
      } else if (getUtf8ByteLength(trimmedPw) < 8) {
        ctx.addIssue({
          code: 'custom',
          path: ['adminPassword'],
          message: '管理员密码去除首尾空白后至少需要 8 字节（UTF-8）',
        })
      }

      if (data.confirmPassword.length === 0) {
        ctx.addIssue({
          code: 'custom',
          path: ['confirmPassword'],
          message: '请再次输入管理员密码以确认',
        })
      } else if (data.confirmPassword !== data.adminPassword) {
        ctx.addIssue({
          code: 'custom',
          path: ['confirmPassword'],
          message: '两次输入的管理员密码必须完全一致',
        })
      }

      if (!options.supportedBackends.includes(data.backend)) {
        ctx.addIssue({
          code: 'custom',
          path: ['backend'],
          message: '当前实例不支持所选数据库类型',
        })
      }

      if (
        !options.dsnManagedByEnv &&
        (data.backend === 'mysql' || data.backend === 'postgres')
      ) {
        if (data.host.trim().length === 0) {
          ctx.addIssue({
            code: 'custom',
            path: ['host'],
            message: '请填写数据库主机地址',
          })
        }

        const portStr = data.port.trim()
        const portNum = /^[0-9]+$/.test(portStr) ? Number(portStr) : Number.NaN
        if (!Number.isInteger(portNum) || portNum < 1 || portNum > 65535) {
          ctx.addIssue({
            code: 'custom',
            path: ['port'],
            message: '数据库端口必须是 1 到 65535 之间的整数',
          })
        }

        if (data.database.trim().length === 0) {
          ctx.addIssue({
            code: 'custom',
            path: ['database'],
            message: '请填写数据库名称',
          })
        }

        if (data.username.trim().length === 0) {
          ctx.addIssue({
            code: 'custom',
            path: ['username'],
            message: '请填写数据库用户名',
          })
        }

        const allowedTls =
          data.backend === 'mysql'
            ? MYSQL_TLS_VALUE_SET
            : POSTGRES_TLS_VALUE_SET
        if (!allowedTls.has(data.tlsMode)) {
          ctx.addIssue({
            code: 'custom',
            path: ['tlsMode'],
            message: '请选择当前数据库支持的 TLS / SSL 模式',
          })
        }
      }
    })
}

function getDbInfoSignature(info: SetupDatabaseInfo | null): string {
  if (!info) return 'none'
  return `${info.backend}|${info.backendManagedByEnv}|${info.dsnManagedByEnv}|${info.supportedBackends.join(',')}`
}

function isInstalledSession(next: AuthSession): boolean {
  return (
    next.setup.state === 'installed' ||
    next.phase === 'unauthenticated' ||
    next.phase === 'authenticated'
  )
}

function isOutcomeUnknownError(err: ConsoleServiceError): boolean {
  return (
    err.outcomeUnknown ||
    err.kind === 'network_unknown' ||
    (err.code !== null &&
      err.code !== undefined &&
      OUTCOME_UNKNOWN_CODES.has(err.code))
  )
}

export function SetupPage({
  onSetupCompleted,
  onAlreadyInstalled,
}: SetupPageProps) {
  const { auth } = useConsoleServices()
  const session = useAuthSession()

  const dbInfo = session.setup.database
  const supportedBackends = React.useMemo<SetupBackend[]>(() => {
    if (dbInfo?.supportedBackends && dbInfo.supportedBackends.length > 0) {
      return dbInfo.supportedBackends
    }
    return DEFAULT_SUPPORTED_BACKENDS
  }, [dbInfo])

  const backendManagedByEnv = Boolean(dbInfo?.backendManagedByEnv)
  const dsnManagedByEnv = Boolean(dbInfo?.dsnManagedByEnv)

  const [showAdminPassword, setShowAdminPassword] = React.useState(false)
  const [showConfirmPassword, setShowConfirmPassword] = React.useState(false)
  const [showDbPassword, setShowDbPassword] = React.useState(false)
  const [submitting, setSubmitting] = React.useState(false)
  const [rechecking, setRechecking] = React.useState(false)

  const [submitError, setSubmitError] = React.useState<string | null>(null)
  const [inProgressConflict, setInProgressConflict] = React.useState(false)
  const [localInterruptedLock, setLocalInterruptedLock] = React.useState(false)
  const [outcomeUnknownLocked, setOutcomeUnknownLocked] = React.useState(false)
  const [outcomeUnknownMessage, setOutcomeUnknownMessage] = React.useState<
    string | null
  >(null)
  const [recheckNotice, setRecheckNotice] = React.useState<string | null>(null)
  const [recheckError, setRecheckError] = React.useState<string | null>(null)

  const submittingRef = React.useRef(false)
  const recheckingRef = React.useRef(false)
  const outcomeUnknownRef = React.useRef(false)
  const interruptedRef = React.useRef(false)
  const abortRef = React.useRef<AbortController | null>(null)

  const isInterruptedView =
    session.phase === 'setup_interrupted' ||
    session.setup.state === 'interrupted' ||
    localInterruptedLock

  React.useEffect(() => {
    outcomeUnknownRef.current = outcomeUnknownLocked
    interruptedRef.current = isInterruptedView
  }, [outcomeUnknownLocked, isInterruptedView])

  const formSchema = React.useMemo(
    () =>
      createSetupFormSchema({
        supportedBackends,
        dsnManagedByEnv,
      }),
    [supportedBackends, dsnManagedByEnv],
  )

  const {
    register,
    control,
    setValue,
    clearErrors,
    handleSubmit,
    formState: { errors },
  } = useForm<SetupFormValues>({
    resolver: zodResolver(formSchema),
    defaultValues: resolveInitialFormValues(dbInfo),
    shouldFocusError: true,
  })

  const selectedBackend = useWatch({
    control,
    name: 'backend',
  })
  const requiresExternalDb =
    !dsnManagedByEnv &&
    (selectedBackend === 'mysql' || selectedBackend === 'postgres')

  const clearSensitiveFields = React.useCallback(() => {
    setValue('adminPassword', '', { shouldValidate: false, shouldDirty: false })
    setValue('confirmPassword', '', {
      shouldValidate: false,
      shouldDirty: false,
    })
    setValue('dbPassword', '', { shouldValidate: false, shouldDirty: false })
  }, [setValue])

  const prevDbSignatureRef = React.useRef<string>(getDbInfoSignature(dbInfo))

  // 仅当服务端返回的 database 配置视图真正发生变化时同步后端与环境变量接管约束
  React.useEffect(() => {
    const nextSignature = getDbInfoSignature(dbInfo)
    if (prevDbSignatureRef.current === nextSignature) {
      return
    }
    prevDbSignatureRef.current = nextSignature
    if (!dbInfo) return

    const nextBackend: SetupBackend = supportedBackends.includes(dbInfo.backend)
      ? dbInfo.backend
      : (supportedBackends[0] ?? 'sqlite')

    setValue('backend', nextBackend, {
      shouldValidate: false,
      shouldDirty: false,
    })

    if (dbInfo.dsnManagedByEnv || nextBackend === 'sqlite') {
      setValue('host', '', { shouldValidate: false, shouldDirty: false })
      setValue('port', '', { shouldValidate: false, shouldDirty: false })
      setValue('database', '', { shouldValidate: false, shouldDirty: false })
      setValue('username', '', { shouldValidate: false, shouldDirty: false })
      setValue('dbPassword', '', { shouldValidate: false, shouldDirty: false })
      setValue('tlsMode', '', { shouldValidate: false, shouldDirty: false })
    } else {
      setValue('port', defaultPortForBackend(nextBackend), {
        shouldValidate: false,
        shouldDirty: false,
      })
      setValue('tlsMode', defaultTlsForBackend(nextBackend), {
        shouldValidate: false,
        shouldDirty: false,
      })
    }
  }, [dbInfo, supportedBackends, setValue])

  // 组件卸载时中止在途请求并清空敏感密码状态
  React.useEffect(() => {
    return () => {
      abortRef.current?.abort()
      abortRef.current = null
      clearSensitiveFields()
    }
  }, [clearSensitiveFields])

  const handleBackendChange = (next: SetupBackend) => {
    if (
      backendManagedByEnv ||
      dsnManagedByEnv ||
      submitting ||
      outcomeUnknownLocked ||
      !supportedBackends.includes(next) ||
      next === selectedBackend
    ) {
      return
    }

    setSubmitError(null)
    setInProgressConflict(false)
    setRecheckNotice(null)
    setValue('backend', next, { shouldValidate: false, shouldDirty: true })
    clearErrors(['host', 'port', 'database', 'username', 'dbPassword', 'tlsMode'])

    if (next === 'sqlite') {
      // 切回 SQLite：立即清空所有外库连接字段
      setValue('host', '', { shouldValidate: false, shouldDirty: false })
      setValue('port', '', { shouldValidate: false, shouldDirty: false })
      setValue('database', '', { shouldValidate: false, shouldDirty: false })
      setValue('username', '', { shouldValidate: false, shouldDirty: false })
      setValue('dbPassword', '', { shouldValidate: false, shouldDirty: false })
      setValue('tlsMode', '', { shouldValidate: false, shouldDirty: false })
      return
    }

    // 切换至 MySQL 或 PostgreSQL：重置默认端口、对应 TLS 模式并清空前一个引擎的数据库密码
    setValue('port', defaultPortForBackend(next), {
      shouldValidate: false,
      shouldDirty: true,
    })
    setValue('tlsMode', defaultTlsForBackend(next), {
      shouldValidate: false,
      shouldDirty: true,
    })
    setValue('dbPassword', '', { shouldValidate: false, shouldDirty: false })
  }

  const handleRecheck = async () => {
    if (recheckingRef.current) return
    recheckingRef.current = true
    setRechecking(true)
    setRecheckError(null)
    setRecheckNotice(null)

    const controller = new AbortController()
    abortRef.current = controller

    try {
      const nextSession = await auth.recheckSetup(controller.signal)
      if (controller.signal.aborted) return

      if (isInstalledSession(nextSession)) {
        clearSensitiveFields()
        setOutcomeUnknownLocked(false)
        setOutcomeUnknownMessage(null)
        setLocalInterruptedLock(false)
        setInProgressConflict(false)
        onSetupCompleted()
        return
      }

      if (
        nextSession.phase === 'setup_interrupted' ||
        nextSession.setup.state === 'interrupted'
      ) {
        setLocalInterruptedLock(true)
        setOutcomeUnknownLocked(false)
        setOutcomeUnknownMessage(null)
        setInProgressConflict(false)
        setRecheckNotice(
          '复查确认：首次安装仍处于中断锁定态，请先重启服务或修复数据库后重试。',
        )
        return
      }

      if (
        nextSession.phase === 'setup_required' ||
        nextSession.setup.state === 'needs_setup'
      ) {
        setLocalInterruptedLock(false)
        setOutcomeUnknownLocked(false)
        setOutcomeUnknownMessage(null)
        setInProgressConflict(false)
        setSubmitError(null)
        setRecheckNotice('复查确认：实例仍处于待安装状态，可核对配置后继续提交。')
        return
      }

      setRecheckError(
        nextSession.bootError?.message ||
          '无法确认实例安装状态，请检查服务连通性后重试。',
      )
    } catch (err) {
      if (err instanceof DOMException && err.name === 'AbortError') return
      if (err instanceof ConsoleServiceError) {
        setRecheckError(
          err.message || '重新检查安装状态失败，请稍后重试。',
        )
      } else {
        setRecheckError('重新检查安装状态失败，请检查网络连接后重试。')
      }
    } finally {
      if (abortRef.current === controller) {
        abortRef.current = null
      }
      recheckingRef.current = false
      setRechecking(false)
    }
  }

  const handleFormSubmit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (
      submittingRef.current ||
      outcomeUnknownRef.current ||
      interruptedRef.current
    ) {
      return
    }
    submittingRef.current = true

    const runValidatedSubmit = handleSubmit(
      async (values) => {
        setSubmitError(null)
        setInProgressConflict(false)
        setRecheckNotice(null)
        setRecheckError(null)

        if (!auth.completeSetup) {
          setSubmitError('当前模式不支持提交首次安装。')
          submittingRef.current = false
          return
        }

        const effectiveBackend: SetupBackend = backendManagedByEnv
          ? (dbInfo?.backend ?? values.backend)
          : values.backend

        // 严格按后端结构化入参契约构造：密码保留原始输入不裁切；dsnManagedByEnv 时绝不提交外部连接覆盖字段
        const payload: SetupSubmitInput = {
          adminPassword: values.adminPassword,
          confirmPassword: values.confirmPassword,
        }

        if (!dsnManagedByEnv) {
          if (effectiveBackend === 'sqlite') {
            payload.database = { backend: 'sqlite' }
          } else {
            payload.database = {
              backend: effectiveBackend,
              host: values.host.trim(),
              port: Number(values.port.trim()),
              database: values.database.trim(),
              username: values.username.trim(),
              password: values.dbPassword,
              tlsMode: values.tlsMode,
            }
          }
        }

        setSubmitting(true)
        const controller = new AbortController()
        abortRef.current = controller

        try {
          await auth.completeSetup(payload, controller.signal)
          if (controller.signal.aborted) {
            submittingRef.current = false
            setSubmitting(false)
            return
          }
          // 安装成功后立即清空敏感密码并前往登录页（绝不自动登录）
          clearSensitiveFields()
          submittingRef.current = false
          setSubmitting(false)
          onSetupCompleted()
        } catch (err) {
          if (err instanceof DOMException && err.name === 'AbortError') {
            submittingRef.current = false
            setSubmitting(false)
            return
          }

          submittingRef.current = false
          setSubmitting(false)

          if (err instanceof ConsoleServiceError) {
            if (err.code === 'already_installed') {
              clearSensitiveFields()
              setSubmitError(
                '实例已完成安装，首次安装入口已永久关闭，正在前往登录页。',
              )
              if (onAlreadyInstalled) {
                onAlreadyInstalled()
              } else {
                onSetupCompleted()
              }
              return
            }

            if (err.code === 'setup_interrupted') {
              setLocalInterruptedLock(true)
              setSubmitError(null)
              setInProgressConflict(false)
              return
            }

            if (err.code === 'setup_in_progress') {
              setInProgressConflict(true)
              setSubmitError(
                '已有安装提交正在执行中，请勿重复提交，可稍后重新检查安装状态。',
              )
              return
            }

            if (isOutcomeUnknownError(err)) {
              outcomeUnknownRef.current = true
              setOutcomeUnknownLocked(true)
              setOutcomeUnknownMessage(
                '安装结果未知，服务器可能已完成或正在写入，请先重新检查安装状态。',
              )
              setSubmitError(null)
              return
            }

            // 400 / 403 / 502 / 409(非空库/旧数据) / 500：明确展示中文错误，允许修改后重试
            setSubmitError(
              err.message || '初始化未能完成，请核对配置后重试。',
            )
            return
          }

          // 未知异常按结果未知 fail-closed 锁定，禁止盲目重复 POST
          outcomeUnknownRef.current = true
          setOutcomeUnknownLocked(true)
          setOutcomeUnknownMessage(
            '安装结果未知，服务器可能已完成或正在写入，请先重新检查安装状态。',
          )
          setSubmitError(null)
        } finally {
          if (abortRef.current === controller) {
            abortRef.current = null
          }
        }
      },
      () => {
        setSubmitError(null)
        submittingRef.current = false
      },
    )

    void runValidatedSubmit(event).catch(() => {
      submittingRef.current = false
      setSubmitting(false)
    })
  }

  const backendOptions: SegmentedOption<SetupBackend>[] = supportedBackends.map(
    (backend) => ({
      value: backend,
      label: BACKEND_LABEL_MAP[backend],
      disabled: backendManagedByEnv || submitting || outcomeUnknownLocked,
    }),
  )

  const tlsOptions =
    selectedBackend === 'mysql' ? MYSQL_TLS_OPTIONS : POSTGRES_TLS_OPTIONS
  const isFormLocked = submitting || outcomeUnknownLocked

  return (
    <main className="relative flex min-h-svh w-full items-center justify-center bg-[var(--background)] px-4 py-10 text-[var(--foreground)]">
      {/* 右上角轻量悬浮主题切换按钮 */}
      <div className="absolute top-4 right-4 sm:top-5 sm:right-6">
        <ThemeControl />
      </div>

      <Card className="w-full max-w-[460px] rounded-2xl border border-[var(--border)] bg-[var(--card)] p-6 shadow-[var(--shadow-md)]">
        <div className="flex flex-col gap-1.5">
          <div className="flex items-center gap-2.5">
            <span
              aria-hidden="true"
              className="flex size-8 shrink-0 items-center justify-center rounded-lg border border-[var(--border)] bg-[var(--background)] shadow-[var(--elevation-sm)]"
            >
              <BrandMark size={20} />
            </span>
            <h1 className="text-page-title tracking-[-0.02em] text-[var(--foreground)]">
              {isInterruptedView ? '首次安装已中断锁定' : '初始化 JoveMage 实例'}
            </h1>
            <span className="font-mono-tech ml-auto shrink-0 text-[11px] font-medium text-[var(--muted-foreground)]">
              v{__APP_VERSION__}
            </span>
          </div>
          <p className="text-[13px] leading-relaxed text-[var(--muted-foreground)]">
            {isInterruptedView
              ? '检测到上次初始化在写入阶段中断，当前实例已自动保护既有凭据状态。'
              : '设置管理员密码并选择数据存储方式，完成后前往登录。'}
          </p>
        </div>

        {isInterruptedView ? (
          /* 视图 1：安装中途中断锁定视图（严禁渲染安装表单或提交按钮） */
          <div className="mt-5 space-y-4">
            <div
              role="alert"
              aria-live="polite"
              className="space-y-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-3 text-[12px] leading-relaxed text-[var(--status-abnormal)]"
            >
              <div className="flex items-start gap-2 font-medium">
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>
                  首次安装在中途中断，已锁定已写入凭据禁止覆写或重新认领。
                </span>
              </div>
              <p className="pl-6">
                请先检查目标数据库连通性与数据目录权限，然后重启 JoveMage
                服务以自动续办未完成的同一次安装。
              </p>
            </div>

            {recheckNotice && (
              <div
                role="status"
                aria-live="polite"
                className="flex items-start gap-2 rounded-xl border border-[var(--status-info-border)] bg-[var(--status-info-bg)] px-3 py-2 text-[12px] leading-relaxed text-[var(--status-info)]"
              >
                <Info
                  className="mt-0.5 size-3.5 shrink-0"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>{recheckNotice}</span>
              </div>
            )}

            {recheckError && (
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
                <span>{recheckError}</span>
              </div>
            )}

            <Button
              type="button"
              variant="primary"
              disabled={rechecking}
              aria-busy={rechecking}
              onClick={() => void handleRecheck()}
              className="h-9 w-full rounded-lg font-medium"
            >
              {rechecking ? (
                <>
                  <Loader2
                    className="size-4 animate-spin"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>正在检查安装状态...</span>
                </>
              ) : (
                <>
                  <RefreshCw
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>重新检查安装状态</span>
                </>
              )}
            </Button>
          </div>
        ) : (
          /* 视图 2：待安装初始化表单（干净 divide-y 分层，零套娃子卡） */
          <>
            {outcomeUnknownLocked && (
              <div
                role="alert"
                aria-live="polite"
                className="mt-4 space-y-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3.5 py-3 text-[12px] leading-relaxed text-[var(--status-limited)]"
              >
                <div className="flex items-start gap-2">
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>
                    {outcomeUnknownMessage ??
                      '安装结果未知，服务器可能已完成或正在写入，请先重新检查安装状态。'}
                  </span>
                </div>
                <div className="pl-6">
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    disabled={rechecking}
                    aria-busy={rechecking}
                    onClick={() => void handleRecheck()}
                  >
                    {rechecking ? (
                      <>
                        <Loader2
                          className="size-3.5 animate-spin"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>正在检查安装状态...</span>
                      </>
                    ) : (
                      <>
                        <RefreshCw
                          className="size-3.5"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>重新检查安装状态</span>
                      </>
                    )}
                  </Button>
                </div>
              </div>
            )}

            {recheckNotice && (
              <div
                role="status"
                aria-live="polite"
                className="mt-4 flex items-start gap-2 rounded-xl border border-[var(--status-info-border)] bg-[var(--status-info-bg)] px-3 py-2 text-[12px] leading-relaxed text-[var(--status-info)]"
              >
                <Info
                  className="mt-0.5 size-3.5 shrink-0"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>{recheckNotice}</span>
              </div>
            )}

            {recheckError && (
              <div
                role="alert"
                aria-live="polite"
                className="mt-4 flex items-start gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] leading-relaxed text-[var(--status-abnormal)]"
              >
                <AlertCircle
                  className="mt-0.5 size-3.5 shrink-0"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>{recheckError}</span>
              </div>
            )}

            {submitError && (
              <div
                role="alert"
                aria-live="polite"
                className="mt-4 space-y-2.5 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3.5 py-2.5 text-[12px] leading-relaxed text-[var(--status-abnormal)]"
              >
                <div className="flex items-start gap-2">
                  <AlertCircle
                    className="mt-0.5 size-3.5 shrink-0"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>{submitError}</span>
                </div>
                {inProgressConflict && (
                  <div className="pl-5">
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      disabled={rechecking}
                      aria-busy={rechecking}
                      onClick={() => void handleRecheck()}
                    >
                      {rechecking ? (
                        <>
                          <Loader2
                            className="size-3.5 animate-spin"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                          <span>正在检查安装状态...</span>
                        </>
                      ) : (
                        <>
                          <RefreshCw
                            className="size-3.5"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          />
                          <span>重新检查安装状态</span>
                        </>
                      )}
                    </Button>
                  </div>
                )}
              </div>
            )}

            <form
              onSubmit={handleFormSubmit}
              noValidate
              className="mt-5 divide-y divide-[var(--border)]"
            >
              {/* 第一层：管理员密码 */}
              <div className="space-y-3.5 pb-4">
                <div className="space-y-1.5">
                  <label
                    htmlFor="setup-admin-password"
                    className="block text-[13px] font-medium text-[var(--foreground)]"
                  >
                    设置管理员密码
                  </label>
                  <div className="relative flex items-center">
                    <Input
                      id="setup-admin-password"
                      type={showAdminPassword ? 'text' : 'password'}
                      autoComplete="new-password"
                      autoCapitalize="off"
                      autoCorrect="off"
                      spellCheck={false}
                      placeholder="至少 8 字节，不含纯空白"
                      readOnly={isFormLocked}
                      aria-invalid={Boolean(errors.adminPassword)}
                      aria-describedby={
                        errors.adminPassword
                          ? 'setup-admin-password-error'
                          : undefined
                      }
                      className="h-9 rounded-lg pr-9"
                      {...register('adminPassword')}
                    />
                    <PasswordEyeButton
                      revealed={showAdminPassword}
                      disabled={isFormLocked}
                      showLabel="显示管理员密码"
                      hideLabel="隐藏管理员密码"
                      onToggle={() => setShowAdminPassword((prev) => !prev)}
                      className="absolute right-1.5"
                    />
                  </div>
                  {errors.adminPassword?.message && (
                    <p
                      id="setup-admin-password-error"
                      className="text-[12px] text-[var(--status-abnormal)]"
                    >
                      {errors.adminPassword.message}
                    </p>
                  )}
                </div>

                <div className="space-y-1.5">
                  <label
                    htmlFor="setup-confirm-password"
                    className="block text-[13px] font-medium text-[var(--foreground)]"
                  >
                    确认管理员密码
                  </label>
                  <div className="relative flex items-center">
                    <Input
                      id="setup-confirm-password"
                      type={showConfirmPassword ? 'text' : 'password'}
                      autoComplete="new-password"
                      autoCapitalize="off"
                      autoCorrect="off"
                      spellCheck={false}
                      placeholder="再次输入管理员密码"
                      readOnly={isFormLocked}
                      aria-invalid={Boolean(errors.confirmPassword)}
                      aria-describedby={
                        errors.confirmPassword
                          ? 'setup-confirm-password-error'
                          : undefined
                      }
                      className="h-9 rounded-lg pr-9"
                      {...register('confirmPassword')}
                    />
                    <PasswordEyeButton
                      revealed={showConfirmPassword}
                      disabled={isFormLocked}
                      showLabel="显示确认密码"
                      hideLabel="隐藏确认密码"
                      onToggle={() => setShowConfirmPassword((prev) => !prev)}
                      className="absolute right-1.5"
                    />
                  </div>
                  {errors.confirmPassword?.message && (
                    <p
                      id="setup-confirm-password-error"
                      className="text-[12px] text-[var(--status-abnormal)]"
                    >
                      {errors.confirmPassword.message}
                    </p>
                  )}
                </div>
              </div>

              {/* 第二层：数据存储（扁平无嵌套子卡） */}
              <div className="space-y-3 py-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-[13px] font-medium text-[var(--foreground)]">
                    数据存储
                  </span>
                  {(backendManagedByEnv || dsnManagedByEnv) && (
                    <Badge variant="limited">环境变量接管</Badge>
                  )}
                </div>

                {dsnManagedByEnv ? (
                  <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                    数据库连接已由环境变量接管，连接凭据不在此回显，提交时将直接沿用当前环境配置。
                  </p>
                ) : (
                  <>
                    <div className="space-y-1.5">
                      <SegmentedControl
                        value={selectedBackend}
                        onValueChange={handleBackendChange}
                        options={backendOptions}
                        ariaLabel="选择数据库类型"
                      />

                      {backendManagedByEnv && (
                        <p className="text-[12px] text-[var(--muted-foreground)]">
                          存储类型已由环境变量固定，当前为只读状态。
                        </p>
                      )}
                    </div>

                    {selectedBackend === 'sqlite' ? (
                      <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                        使用内置 SQLite 数据库，无需额外部署外置服务。
                      </p>
                    ) : null}

                    {requiresExternalDb && (
                      <div className="space-y-3 pt-1">
                        <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                          填写已创建的空库连接信息，提交时自动校验连接并初始化。
                        </p>

                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                          <div className="space-y-1 sm:col-span-2">
                            <label
                              htmlFor="setup-db-host"
                              className="block text-[12px] font-medium text-[var(--foreground)]"
                            >
                              主机地址
                            </label>
                            <Input
                              id="setup-db-host"
                              type="text"
                              autoComplete="off"
                              autoCapitalize="off"
                              autoCorrect="off"
                              spellCheck={false}
                              placeholder="127.0.0.1"
                              readOnly={isFormLocked}
                              aria-invalid={Boolean(errors.host)}
                              aria-describedby={
                                errors.host ? 'setup-db-host-error' : undefined
                              }
                              className="h-9 rounded-lg"
                              {...register('host')}
                            />
                            {errors.host?.message && (
                              <p
                                id="setup-db-host-error"
                                className="text-[11.5px] text-[var(--status-abnormal)]"
                              >
                                {errors.host.message}
                              </p>
                            )}
                          </div>

                          <div className="space-y-1">
                            <label
                              htmlFor="setup-db-port"
                              className="block text-[12px] font-medium text-[var(--foreground)]"
                            >
                              端口
                            </label>
                            <Input
                              id="setup-db-port"
                              type="text"
                              inputMode="numeric"
                              autoComplete="off"
                              placeholder={defaultPortForBackend(
                                selectedBackend,
                              )}
                              readOnly={isFormLocked}
                              aria-invalid={Boolean(errors.port)}
                              aria-describedby={
                                errors.port ? 'setup-db-port-error' : undefined
                              }
                              className="num-tabular h-9 rounded-lg"
                              {...register('port')}
                            />
                            {errors.port?.message && (
                              <p
                                id="setup-db-port-error"
                                className="text-[11.5px] text-[var(--status-abnormal)]"
                              >
                                {errors.port.message}
                              </p>
                            )}
                          </div>
                        </div>

                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                          <div className="space-y-1">
                            <label
                              htmlFor="setup-db-name"
                              className="block text-[12px] font-medium text-[var(--foreground)]"
                            >
                              数据库名称
                            </label>
                            <Input
                              id="setup-db-name"
                              type="text"
                              autoComplete="off"
                              autoCapitalize="off"
                              autoCorrect="off"
                              spellCheck={false}
                              placeholder="jovemage"
                              readOnly={isFormLocked}
                              aria-invalid={Boolean(errors.database)}
                              aria-describedby={
                                errors.database
                                  ? 'setup-db-name-error'
                                  : undefined
                              }
                              className="h-9 rounded-lg"
                              {...register('database')}
                            />
                            {errors.database?.message && (
                              <p
                                id="setup-db-name-error"
                                className="text-[11.5px] text-[var(--status-abnormal)]"
                              >
                                {errors.database.message}
                              </p>
                            )}
                          </div>

                          <div className="space-y-1">
                            <label
                              htmlFor="setup-db-tls"
                              className="block text-[12px] font-medium text-[var(--foreground)]"
                            >
                              TLS / SSL 模式
                            </label>
                            <Controller
                              control={control}
                              name="tlsMode"
                              render={({ field }) => (
                                <Select
                                  key={selectedBackend}
                                  value={field.value}
                                  onValueChange={field.onChange}
                                  disabled={isFormLocked}
                                >
                                  <SelectTrigger
                                    id="setup-db-tls"
                                    aria-label="TLS / SSL 模式"
                                    aria-invalid={Boolean(errors.tlsMode)}
                                    className="w-full"
                                  >
                                    <SelectValue placeholder="请选择加密模式" />
                                  </SelectTrigger>
                                  <SelectContent>
                                    {tlsOptions.map((item) => (
                                      <SelectItem
                                        key={item.value}
                                        value={item.value}
                                      >
                                        {item.label}
                                      </SelectItem>
                                    ))}
                                  </SelectContent>
                                </Select>
                              )}
                            />
                            {errors.tlsMode?.message && (
                              <p
                                id="setup-db-tls-error"
                                className="text-[11.5px] text-[var(--status-abnormal)]"
                              >
                                {errors.tlsMode.message}
                              </p>
                            )}
                          </div>
                        </div>

                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                          <div className="space-y-1">
                            <label
                              htmlFor="setup-db-user"
                              className="block text-[12px] font-medium text-[var(--foreground)]"
                            >
                              用户名
                            </label>
                            <Input
                              id="setup-db-user"
                              type="text"
                              autoComplete="off"
                              autoCapitalize="off"
                              autoCorrect="off"
                              spellCheck={false}
                              placeholder={
                                selectedBackend === 'mysql'
                                  ? 'root'
                                  : 'postgres'
                              }
                              readOnly={isFormLocked}
                              aria-invalid={Boolean(errors.username)}
                              aria-describedby={
                                errors.username
                                  ? 'setup-db-user-error'
                                  : undefined
                              }
                              className="h-9 rounded-lg"
                              {...register('username')}
                            />
                            {errors.username?.message && (
                              <p
                                id="setup-db-user-error"
                                className="text-[11.5px] text-[var(--status-abnormal)]"
                              >
                                {errors.username.message}
                              </p>
                            )}
                          </div>

                          <div className="space-y-1">
                            <label
                              htmlFor="setup-db-password"
                              className="block text-[12px] font-medium text-[var(--foreground)]"
                            >
                              数据库密码
                            </label>
                            <div className="relative flex items-center">
                              <Input
                                id="setup-db-password"
                                type={showDbPassword ? 'text' : 'password'}
                                autoComplete="new-password"
                                autoCapitalize="off"
                                autoCorrect="off"
                                spellCheck={false}
                                placeholder="选填，按实际库配置"
                                readOnly={isFormLocked}
                                className="h-9 rounded-lg pr-9"
                                {...register('dbPassword')}
                              />
                              <PasswordEyeButton
                                revealed={showDbPassword}
                                disabled={isFormLocked}
                                showLabel="显示数据库密码"
                                hideLabel="隐藏数据库密码"
                                onToggle={() =>
                                  setShowDbPassword((prev) => !prev)
                                }
                                className="absolute right-1.5"
                              />
                            </div>
                          </div>
                        </div>
                      </div>
                    )}
                  </>
                )}
              </div>

              {/* 第三层：提交动作与简洁提示 */}
              <div className="space-y-3 pt-4">
                <Button
                  type="submit"
                  variant="primary"
                  disabled={submitting || outcomeUnknownLocked}
                  aria-busy={submitting}
                  className="h-9 w-full rounded-lg font-medium"
                >
                  {submitting ? (
                    <>
                      <Loader2
                        className="size-4 animate-spin"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                      <span>正在初始化实例...</span>
                    </>
                  ) : (
                    <span>完成安装</span>
                  )}
                </Button>

                <p className="text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
                  公网部署建议在内网完成首次初始化，避免未保护实例被提前认领。
                </p>
              </div>
            </form>
          </>
        )}
      </Card>
    </main>
  )
}

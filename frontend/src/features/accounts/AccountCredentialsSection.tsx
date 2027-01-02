import { useCallback, useEffect, useRef, useState } from 'react'
import { Check, Copy, Eye, EyeOff, Loader2, ShieldAlert } from 'lucide-react'
import { toast } from 'sonner'
import type {
  AccountRecord,
  RevealedAccountCredentials,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { Button } from '@/components/ui/button'
import {
  maskCredentialPreview,
  resolveSafeMutationErrorMessage,
} from './accountFormUtils'

type CredentialFieldKey =
  | 'accessToken'
  | 'refreshToken'
  | 'sessionToken'
  | 'cookie'

interface CredentialFieldMeta {
  key: CredentialFieldKey
  label: string
  hasFlag: (account: AccountRecord) => boolean | undefined
}

const CREDENTIAL_FIELDS: readonly CredentialFieldMeta[] = [
  {
    key: 'accessToken',
    label: 'Access Token',
    hasFlag: (account) => account.hasAccessToken,
  },
  {
    key: 'refreshToken',
    label: 'Refresh Token',
    hasFlag: (account) => account.hasRefreshToken,
  },
  {
    key: 'sessionToken',
    label: 'Session Token',
    hasFlag: (account) => account.hasSessionToken,
  },
  {
    key: 'cookie',
    label: 'Cookie',
    hasFlag: (account) => account.hasCookie,
  },
]

export interface AccountCredentialsSectionProps {
  account: AccountRecord
  /** 仅当抽屉打开且处于「编辑与凭据」激活态时允许保留私有内存明文；变 false 立刻销毁实例清空明文 */
  active: boolean
  /** 原地保存或替换凭据后递增，强制卸载旧实例并清零私有明文缓存 */
  credentialRevision?: number
}

async function copyTextToClipboard(text: string): Promise<boolean> {
  if (
    typeof navigator !== 'undefined' &&
    navigator.clipboard &&
    typeof navigator.clipboard.writeText === 'function'
  ) {
    await navigator.clipboard.writeText(text)
    return true
  }
  return false
}

function AccountCredentialsInner({
  account,
  active,
  authenticated,
  sessionEpoch,
}: {
  account: AccountRecord
  active: boolean
  authenticated: boolean
  sessionEpoch: number
}) {
  const { dataSource } = useConsoleServices()

  // 纯组件私有短期内存；由外层 key={secretScopeKey} 保证切行/切页签/关抽屉/会话变化时彻底卸载销毁
  const [revealed, setRevealed] = useState<RevealedAccountCredentials | null>(
    null,
  )
  const [visibleFields, setVisibleFields] = useState<
    ReadonlySet<CredentialFieldKey>
  >(() => new Set())
  const [loadingField, setLoadingField] = useState<CredentialFieldKey | null>(
    null,
  )
  const [copiedField, setCopiedField] = useState<CredentialFieldKey | null>(
    null,
  )
  const [errorMessage, setErrorMessage] = useState<string | null>(null)

  const abortRef = useRef<AbortController | null>(null)
  const copyTimerRef = useRef<number | null>(null)
  const mountedRef = useRef(true)
  const wipeSeqRef = useRef(0)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      if (abortRef.current) {
        abortRef.current.abort()
        abortRef.current = null
      }
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
        copyTimerRef.current = null
      }
    }
  }, [])

  // 强制旁路（401/登出/改密）或 pagehide / BFCache 切换时同步中止在途请求并清零内存明文
  useEffect(() => {
    const wipePlaintext = () => {
      wipeSeqRef.current += 1
      if (abortRef.current) {
        abortRef.current.abort()
        abortRef.current = null
      }
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
        copyTimerRef.current = null
      }
      setRevealed(null)
      setVisibleFields(new Set())
      setLoadingField(null)
      setCopiedField(null)
      setErrorMessage(null)
    }
    const unsubBypass = onForcedNavigationBypass(wipePlaintext)
    const handlePageHide = () => wipePlaintext()
    const handlePageShow = (event: PageTransitionEvent) => {
      if (event.persisted) wipePlaintext()
    }
    if (typeof window !== 'undefined') {
      window.addEventListener('pagehide', handlePageHide)
      window.addEventListener('pageshow', handlePageShow)
    }
    return () => {
      unsubBypass()
      if (typeof window !== 'undefined') {
        window.removeEventListener('pagehide', handlePageHide)
        window.removeEventListener('pageshow', handlePageShow)
      }
    }
  }, [])

  const effectiveRevealed =
    active && authenticated && revealed && revealed.accountId === account.id
      ? revealed
      : null

  const ensureCredentialsLoaded = useCallback(
    async (
      field: CredentialFieldKey,
    ): Promise<RevealedAccountCredentials | null> => {
      if (!active || !authenticated) return null
      if (effectiveRevealed) return effectiveRevealed
      if (typeof dataSource.revealAccountCredentials !== 'function') {
        setErrorMessage('当前数据源不支持按需读取账号凭据。')
        return null
      }

      if (abortRef.current) {
        abortRef.current.abort()
      }
      const controller = new AbortController()
      abortRef.current = controller
      const targetId = account.id
      const reqSeq = wipeSeqRef.current

      setLoadingField(field)
      setErrorMessage(null)
      try {
        const fetched = await dataSource.revealAccountCredentials(targetId, {
          channel: account.channel,
          signal: controller.signal,
        })
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          wipeSeqRef.current !== reqSeq ||
          fetched.accountId !== targetId
        ) {
          return null
        }
        setRevealed(fetched)
        return fetched
      } catch (err) {
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          wipeSeqRef.current !== reqSeq
        ) {
          return null
        }
        setErrorMessage(
          resolveSafeMutationErrorMessage(
            err,
            '临时读取账号凭据失败，请稍后重试。',
          ),
        )
        return null
      } finally {
        if (abortRef.current === controller) {
          abortRef.current = null
        }
        if (mountedRef.current) {
          setLoadingField((prev) => (prev === field ? null : prev))
        }
      }
    },
    [active, authenticated, effectiveRevealed, dataSource, account.id, account.channel],
  )

  const handleToggleReveal = async (field: CredentialFieldKey) => {
    if (visibleFields.has(field)) {
      setVisibleFields((prev) => {
        const next = new Set(prev)
        next.delete(field)
        return next
      })
      return
    }
    const creds = await ensureCredentialsLoaded(field)
    if (!creds || !mountedRef.current) return
    const rawVal = creds[field]?.trim()
    if (!rawVal || rawVal === '[REDACTED]') {
      return
    }
    setVisibleFields((prev) => {
      const next = new Set(prev)
      next.add(field)
      return next
    })
  }

  const handleCopyCredential = async (
    field: CredentialFieldKey,
    label: string,
  ) => {
    const creds = await ensureCredentialsLoaded(field)
    if (!creds || !mountedRef.current) return
    const rawVal = creds[field]?.trim()
    if (!rawVal || rawVal === '[REDACTED]') {
      toast.warning(`${label} 未配置或已屏蔽，无法复制`)
      return
    }
    try {
      const ok = await copyTextToClipboard(rawVal)
      if (!ok) {
        toast.error(
          `当前浏览器环境不支持剪贴板写入，请先点击查看再手动复制 ${label}`,
        )
        return
      }
      if (!mountedRef.current) return
      setCopiedField(field)
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
      }
      copyTimerRef.current = window.setTimeout(() => {
        if (mountedRef.current) {
          setCopiedField(null)
        }
        copyTimerRef.current = null
      }, 2000)
      // 严守规范：复制成功提示仅含字段名，绝不含任何凭据字符
      toast.success(`已复制 ${label}`)
    } catch {
      toast.error(`复制 ${label} 失败，请检查浏览器剪贴板权限`)
    }
  }

  const canRevealCapability =
    authenticated &&
    sessionEpoch >= 0 &&
    typeof dataSource.revealAccountCredentials === 'function'

  return (
    <section
      aria-label="当前凭据按需查看与复制"
      className="space-y-2.5 pb-4"
    >
      <div className="flex items-start justify-between gap-2">
        <div>
          <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
            已保存凭据（默认遮罩）
          </h3>
          <p className="mt-0.5 text-[11.5px] leading-relaxed text-[var(--muted-foreground)]">
            凭据仅在点击查看或复制时临时按需读取于当前内存，切换账号、切离页签、关闭抽屉或会话变更后立即清除。
          </p>
        </div>
      </div>

      {errorMessage && (
        <div
          role="alert"
          className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] text-[var(--foreground)]"
        >
          <ShieldAlert
            className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
            strokeWidth={1.75}
            aria-hidden="true"
          />
          <span>{errorMessage}</span>
        </div>
      )}

      <div className="divide-y divide-[var(--border)]">
        {CREDENTIAL_FIELDS.map((field) => {
          const configuredFlag = field.hasFlag(account)
          const loadedRaw = effectiveRevealed?.[field.key]?.trim()
          const isLoaded = effectiveRevealed !== null
          const isRedactedOrEmpty = isLoaded
            ? !loadedRaw || loadedRaw === '[REDACTED]'
            : configuredFlag === false
          const isRevealedVisible =
            !isRedactedOrEmpty &&
            isLoaded &&
            visibleFields.has(field.key) &&
            Boolean(loadedRaw)
          const isLoading = loadingField === field.key

          let displayText: string
          if (isRedactedOrEmpty) {
            displayText = '未配置'
          } else if (isRevealedVisible && loadedRaw) {
            displayText = loadedRaw
          } else if (isLoaded && loadedRaw) {
            displayText = maskCredentialPreview(loadedRaw)
          } else {
            displayText = '••••••••（已配置，点击按需读取）'
          }

          const actionDisabled =
            !canRevealCapability || isRedactedOrEmpty || loadingField !== null

          return (
            <div
              key={field.key}
              className="flex flex-col gap-2 py-2.5 first:pt-1 last:pb-0 sm:flex-row sm:items-center sm:justify-between"
            >
              <div className="min-w-0 flex-1 space-y-0.5">
                <div className="text-[12px] font-medium text-[var(--muted-foreground)]">
                  {field.label}
                </div>
                <div
                  data-credential-value={field.key}
                  className="font-mono-tech break-all text-[12px] text-[var(--foreground)]"
                >
                  {displayText}
                </div>
              </div>

              <div className="flex shrink-0 items-center gap-1.5">
                <Button
                  variant="outline"
                  size="sm"
                  disabled={actionDisabled}
                  aria-label={
                    isRevealedVisible
                      ? `隐藏 ${field.label}`
                      : `查看 ${field.label}`
                  }
                  onClick={() => void handleToggleReveal(field.key)}
                  className="h-7 px-2 text-[11.5px]"
                >
                  {isLoading ? (
                    <Loader2
                      className="size-3.5 animate-spin"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  ) : isRevealedVisible ? (
                    <EyeOff className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                  ) : (
                    <Eye className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                  )}
                  <span>{isRevealedVisible ? '隐藏' : '查看'}</span>
                </Button>

                <Button
                  variant="outline"
                  size="sm"
                  disabled={actionDisabled}
                  aria-label={`复制 ${field.label}`}
                  onClick={() =>
                    void handleCopyCredential(field.key, field.label)
                  }
                  className="h-7 px-2 text-[11.5px]"
                >
                  {copiedField === field.key ? (
                    <Check
                      className="size-3.5 text-[var(--status-normal)]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  ) : (
                    <Copy className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
                  )}
                  <span>{copiedField === field.key ? '已复制' : '复制'}</span>
                </Button>
              </div>
            </div>
          )
        })}
      </div>
    </section>
  )
}

/**
 * 四类账号凭据按需遮罩查看与复制外层包装：
 * 以 `account.id | active | authenticated | sessionEpoch | credentialRevision` 作为 React key，
 * 任一维度变化（含原地保存/替换凭据）时立即卸载旧子组件并中止在途请求，确保明文对象从内存中彻底清除。
 */
export function AccountCredentialsSection({
  account,
  active,
  credentialRevision = 0,
}: AccountCredentialsSectionProps) {
  const session = useAuthSession()
  const secretScopeKey = `${account.id}|${active ? '1' : '0'}|${session.authenticated ? '1' : '0'}|${session.sessionEpoch}|${credentialRevision}`

  return (
    <AccountCredentialsInner
      key={secretScopeKey}
      account={account}
      active={active}
      authenticated={session.authenticated}
      sessionEpoch={session.sessionEpoch}
    />
  )
}

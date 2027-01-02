import { useEffect, useState } from 'react'
import { AlertTriangle, Loader2, RefreshCw, Save } from 'lucide-react'
import { toast } from 'sonner'
import type { AccountRecord, AccountUpdateInput } from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { AccountCredentialsSection } from './AccountCredentialsSection'
import {
  isConflictError,
  isCookieCredentialLine,
  isMaskedCredentialInput,
  isNotFoundError,
  resolveSafeMutationErrorMessage,
} from './accountFormUtils'

export interface AccountCredentialsTabProps {
  account: AccountRecord
  /** 账号域乐观并发版本（可选，用于 409 冲突检测与刷新后续提） */
  expectedGeneration?: number
  /** 仅当抽屉打开且激活「凭据管理」页签时为 true；变 false 立即卸载明文查看区 */
  active: boolean
  onDirtyChange?: (dirty: boolean) => void
  onUpdated: () => Promise<void> | void
  /** 409 冲突后的严格重拉回调（失败抛错以便保留冲突态）；未提供时回落 onUpdated */
  onRefreshConflict?: () => Promise<void>
}

function AccountCredentialsTabInner({
  account,
  expectedGeneration,
  active,
  onDirtyChange,
  onUpdated,
  onRefreshConflict,
}: AccountCredentialsTabProps) {
  const { dataSource } = useConsoleServices()

  const [credentialRevision, setCredentialRevision] = useState(0)
  const [newAccessToken, setNewAccessToken] = useState('')
  const [newRefreshToken, setNewRefreshToken] = useState('')
  const [newSessionToken, setNewSessionToken] = useState('')
  const [newCookie, setNewCookie] = useState('')

  const [submitting, setSubmitting] = useState(false)
  const [refreshingConflict, setRefreshingConflict] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [hasConflict, setHasConflict] = useState(false)

  const isCookieChannel = isCookieCredentialLine(account.routeLine)
  const isDirty = isCookieChannel
    ? newSessionToken.trim().length > 0 || newCookie.trim().length > 0
    : newAccessToken.trim().length > 0 || newRefreshToken.trim().length > 0

  useEffect(() => {
    onDirtyChange?.(isDirty)
  }, [isDirty, onDirtyChange])

  useEffect(() => {
    return () => {
      onDirtyChange?.(false)
    }
  }, [onDirtyChange])

  // 强制旁路（401/登出/改密）或 pagehide 立即清空替换凭据输入，杜绝任何明文残留
  useEffect(() => {
    const clearDraft = () => {
      setNewAccessToken('')
      setNewRefreshToken('')
      setNewSessionToken('')
      setNewCookie('')
      setFormError(null)
      setHasConflict(false)
      setCredentialRevision((rev) => rev + 1)
    }
    const unsubBypass = onForcedNavigationBypass(clearDraft)
    const handlePageHide = () => clearDraft()
    if (typeof window !== 'undefined') {
      window.addEventListener('pagehide', handlePageHide)
    }
    return () => {
      unsubBypass()
      if (typeof window !== 'undefined') {
        window.removeEventListener('pagehide', handlePageHide)
      }
    }
  }, [])

  const handleRefreshAfterConflict = async () => {
    if (refreshingConflict) return
    setRefreshingConflict(true)
    try {
      await (onRefreshConflict ? onRefreshConflict() : onUpdated())
      setHasConflict(false)
      setFormError(null)
      toast.info('已刷新最新账号状态，您的替换凭据草稿已保留，核对后可重新保存。')
    } catch (err) {
      // 刷新失败保留 hasConflict = true 以便继续重试刷新，并展示安全报错
      const safeMsg = resolveSafeMutationErrorMessage(
        err,
        '刷新最新账号状态失败，请稍后重试。',
      )
      setFormError(`刷新最新状态失败：${safeMsg}`)
      toast.error(`刷新最新状态失败：${safeMsg}`)
    } finally {
      setRefreshingConflict(false)
    }
  }

  const handleSubmit = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (submitting) return
    setFormError(null)
    setHasConflict(false)

    if (typeof dataSource.updateAccount !== 'function') {
      setFormError('当前数据源不支持替换账号凭据。')
      return
    }

    const payload: AccountUpdateInput = {
      accountId: account.id,
      ...(expectedGeneration !== undefined ? { expectedGeneration } : {}),
    }

    let hasAnyReplacement = false
    if (isCookieChannel) {
      const nextSession = newSessionToken.trim()
      const nextCookie = newCookie.trim()
      if (nextSession) {
        if (isMaskedCredentialInput(nextSession)) {
          setFormError(
            '新 Session Token 不能包含遮罩占位，请粘贴完整新凭据或留空。',
          )
          return
        }
        payload.sessionToken = nextSession
        hasAnyReplacement = true
      }
      if (nextCookie) {
        if (isMaskedCredentialInput(nextCookie)) {
          setFormError('新 Cookie 不能包含遮罩占位，请粘贴完整新凭据或留空。')
          return
        }
        payload.cookie = nextCookie
        hasAnyReplacement = true
      }
    } else {
      const nextAccess = newAccessToken.trim()
      const nextRefresh = newRefreshToken.trim()
      if (nextAccess) {
        if (isMaskedCredentialInput(nextAccess)) {
          setFormError(
            '新 Access Token 不能包含遮罩占位，请粘贴完整新凭据或留空。',
          )
          return
        }
        payload.newAccessToken = nextAccess
        hasAnyReplacement = true
      }
      if (nextRefresh) {
        if (isMaskedCredentialInput(nextRefresh)) {
          setFormError(
            '新 Refresh Token 不能包含遮罩占位，请粘贴完整新凭据或留空。',
          )
          return
        }
        payload.refreshToken = nextRefresh
        hasAnyReplacement = true
      }
    }

    if (!hasAnyReplacement) {
      setFormError('请至少填写一项需要替换的新凭据。')
      return
    }

    setSubmitting(true)
    try {
      await dataSource.updateAccount(payload)
      // 保存成功后立即清空输入，并递增 revision 强制卸载重建凭据查看区，彻底清零旧明文缓存
      setNewAccessToken('')
      setNewRefreshToken('')
      setNewSessionToken('')
      setNewCookie('')
      setCredentialRevision((rev) => rev + 1)
      onDirtyChange?.(false)
      toast.success('账号凭据已更新')
      await onUpdated()
    } catch (err) {
      if (isNotFoundError(err)) {
        setFormError(
          '未找到该账号（404），可能已被删除或标识已失效，请刷新列表确认。',
        )
      } else if (isConflictError(err)) {
        // 局部冲突保稿：不清空用户输入
        setHasConflict(true)
        setFormError(
          '账号数据已被其他操作更新（版本冲突 409），您的输入草稿已保留；请刷新最新状态后再确认保存。',
        )
      } else {
        setFormError(
          resolveSafeMutationErrorMessage(
            err,
            '更新账号凭据失败，请检查输入并重试。',
          ),
        )
      }
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <div className="divide-y divide-[var(--border)]">
      <AccountCredentialsSection
        account={account}
        active={active}
        credentialRevision={credentialRevision}
      />

      {typeof dataSource.updateAccount === 'function' && (
        <form
          onSubmit={(event) => void handleSubmit(event)}
          aria-label="替换账号凭据表单"
          className="space-y-3 pt-4"
        >
          <div>
            <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
              替换凭据（可选）
            </h3>
            <p className="mt-0.5 text-[11.5px] text-[var(--muted-foreground)]">
              输入框默认留空，仅填写需要替换的项；保存后将立即清空输入并重新遮罩。
            </p>
          </div>

          {formError && (
            <div
              role="alert"
              className="flex flex-col gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] text-[var(--foreground)]"
            >
              <div className="flex items-start gap-2">
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>{formError}</span>
              </div>
              {hasConflict && (
                <div className="flex justify-end">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={refreshingConflict}
                    onClick={() => void handleRefreshAfterConflict()}
                    className="h-7 gap-1 px-2.5 text-[11.5px]"
                  >
                    <RefreshCw
                      className={`size-3.5 ${refreshingConflict ? 'animate-spin' : ''}`}
                      aria-hidden="true"
                    />
                    <span>刷新最新状态</span>
                  </Button>
                </div>
              )}
            </div>
          )}

          {isCookieChannel ? (
            <div className="space-y-2.5">
              <div className="space-y-1">
                <label
                  htmlFor={`cred-new-session-${account.id}`}
                  className="block text-[12px] text-[var(--muted-foreground)]"
                >
                  新 Session Token
                </label>
                <Input
                  id={`cred-new-session-${account.id}`}
                  type="password"
                  value={newSessionToken}
                  autoComplete="new-password"
                  spellCheck={false}
                  placeholder="留空不修改"
                  onChange={(event) => setNewSessionToken(event.target.value)}
                />
              </div>
              <div className="space-y-1">
                <label
                  htmlFor={`cred-new-cookie-${account.id}`}
                  className="block text-[12px] text-[var(--muted-foreground)]"
                >
                  新 Cookie
                </label>
                <Input
                  id={`cred-new-cookie-${account.id}`}
                  type="password"
                  value={newCookie}
                  autoComplete="new-password"
                  spellCheck={false}
                  placeholder="留空不修改"
                  onChange={(event) => setNewCookie(event.target.value)}
                />
              </div>
            </div>
          ) : (
            <div className="space-y-2.5">
              <div className="space-y-1">
                <label
                  htmlFor={`cred-new-access-${account.id}`}
                  className="block text-[12px] text-[var(--muted-foreground)]"
                >
                  新 Access Token
                </label>
                <Input
                  id={`cred-new-access-${account.id}`}
                  type="password"
                  value={newAccessToken}
                  autoComplete="new-password"
                  spellCheck={false}
                  placeholder="留空不修改"
                  onChange={(event) => setNewAccessToken(event.target.value)}
                />
              </div>
              <div className="space-y-1">
                <label
                  htmlFor={`cred-new-refresh-${account.id}`}
                  className="block text-[12px] text-[var(--muted-foreground)]"
                >
                  新 Refresh Token
                </label>
                <Input
                  id={`cred-new-refresh-${account.id}`}
                  type="password"
                  value={newRefreshToken}
                  autoComplete="new-password"
                  spellCheck={false}
                  placeholder="留空不修改"
                  onChange={(event) => setNewRefreshToken(event.target.value)}
                />
              </div>
            </div>
          )}

          <div className="flex items-center justify-end gap-2 pt-2">
            <Button
              type="submit"
              variant="primary"
              size="sm"
              disabled={submitting || !isDirty}
              aria-busy={submitting}
            >
              {submitting ? (
                <Loader2
                  className="size-3.5 animate-spin"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
              ) : (
                <Save
                  className="size-3.5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
              )}
              <span>{submitting ? '保存中…' : '保存凭据'}</span>
            </Button>
          </div>
        </form>
      )}
    </div>
  )
}

/**
 * 账号详情抽屉「凭据管理」专用页签（C02 · A06 / A07）：
 * - 以 account.id | authenticated | sessionEpoch 作为 React key，
 *   切号、登出或会话换代立即卸载销毁内部表单状态与内存明文。
 */
export function AccountCredentialsTab(props: AccountCredentialsTabProps) {
  const session = useAuthSession()
  const scopeKey = `${props.account.id}|${session.authenticated ? '1' : '0'}|${session.sessionEpoch}`
  return <AccountCredentialsTabInner key={scopeKey} {...props} />
}

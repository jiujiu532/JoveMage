import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { AlertTriangle, Loader2, Save } from 'lucide-react'
import { toast } from 'sonner'
import type {
  AccountGroupOption,
  AccountRecord,
  AccountUpdateInput,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { SearchableSelect } from '@/components/ui/searchable-select'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { AccountCredentialsSection } from './AccountCredentialsSection'
import {
  ACCOUNT_CHINESE_STATUS_OPTIONS,
  UNGROUPED_OPTION_VALUE,
  isCookieCredentialLine,
  isMaskedCredentialInput,
  isNotFoundError,
  parseOptionalNonNegIntQuota,
  parseProxyConfig,
  resolveSafeMutationErrorMessage,
  serializeProxyConfig,
  toChineseAccountStatus,
  type AccountChineseStatus,
  type AccountProxyMode,
} from './accountFormUtils'

export interface AccountEditTabProps {
  account: AccountRecord
  availableGroups: readonly AccountGroupOption[]
  /** 仅当抽屉打开且激活「编辑与凭据」页签时为 true */
  active: boolean
  onUpdated: () => Promise<void> | void
}

function resolveInitialQuotaText(account: AccountRecord): string {
  if (
    account.quotaState === 'known' &&
    account.quotaValue !== null &&
    account.quotaValue !== undefined
  ) {
    return String(account.quotaValue)
  }
  if (
    account.quota.kind === 'numeric' &&
    account.quota.remaining !== undefined
  ) {
    return String(account.quota.remaining)
  }
  return ''
}

export function AccountEditTab({
  account,
  availableGroups,
  active,
  onUpdated,
}: AccountEditTabProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()

  const initialProxy = parseProxyConfig(account.proxy)
  const [status, setStatus] = useState<AccountChineseStatus>(() =>
    toChineseAccountStatus(account.rawStatus ?? account.status),
  )
  const [accountType, setAccountType] = useState<string>(
    () => account.accountType ?? '',
  )
  const [quotaText, setQuotaText] = useState<string>(() =>
    resolveInitialQuotaText(account),
  )
  const [groupId, setGroupId] = useState<string>(
    () => account.groupId || UNGROUPED_OPTION_VALUE,
  )
  const [proxyMode, setProxyMode] = useState<AccountProxyMode>(
    () => initialProxy.mode,
  )
  const [proxyGroupId, setProxyGroupId] = useState<string>(
    () => initialProxy.proxyGroupId,
  )
  const [customProxy, setCustomProxy] = useState<string>(() =>
    initialProxy.isMasked ? '' : initialProxy.customProxy,
  )
  const [proxyTouched, setProxyTouched] = useState(false)
  const [credentialRevision, setCredentialRevision] = useState(0)

  // 替换凭据输入始终默认留空；仅显式输入非空、非遮罩新值时随 updateAccount 提交
  const [newAccessToken, setNewAccessToken] = useState('')
  const [newRefreshToken, setNewRefreshToken] = useState('')
  const [newSessionToken, setNewSessionToken] = useState('')
  const [newCookie, setNewCookie] = useState('')

  const [submitting, setSubmitting] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)

  // 仅当进入「编辑与凭据」页签时按需读取分组与代理组目录
  const catalogQuery = useQuery({
    queryKey: ['account-groups-catalog', session.sessionEpoch],
    queryFn: ({ signal }) => {
      if (!dataSource.getAccountGroupsCatalog) {
        return Promise.resolve({ groups: [], proxyGroups: [] })
      }
      return dataSource.getAccountGroupsCatalog(signal)
    },
    enabled:
      active &&
      session.authenticated &&
      typeof dataSource.getAccountGroupsCatalog === 'function',
    staleTime: 30_000,
    retry: false,
    refetchOnWindowFocus: false,
  })

  const groupChoices: AccountGroupOption[] = (() => {
    const map = new Map<string, AccountGroupOption>()
    map.set(UNGROUPED_OPTION_VALUE, {
      id: UNGROUPED_OPTION_VALUE,
      name: '未分组',
    })
    const catalogGroups = catalogQuery.data?.groups ?? []
    for (const g of catalogGroups) {
      map.set(g.id, {
        id: g.id,
        name: g.enabled ? g.name : `停用 · ${g.name}`,
      })
    }
    for (const g of availableGroups) {
      if (!map.has(g.id)) {
        map.set(g.id, g)
      }
    }
    if (groupId && !map.has(groupId)) {
      map.set(groupId, { id: groupId, name: account.group || groupId })
    }
    return Array.from(map.values())
  })()

  const proxyGroups = catalogQuery.data?.proxyGroups ?? []
  const isCookieChannel = isCookieCredentialLine(account.routeLine)
  const keepOriginalMaskedProxy = initialProxy.isMasked && !proxyTouched

  const handleSubmit = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (submitting) return
    setFormError(null)

    if (typeof dataSource.updateAccount !== 'function') {
      setFormError('当前数据源不支持编辑账号。')
      return
    }

    const parsedQuota = parseOptionalNonNegIntQuota(quotaText)
    if (!parsedQuota.ok) {
      setFormError(parsedQuota.error)
      return
    }

    // 校验代理：若原代理为遮罩值且未改动，则省略 proxy 字段保持后端原值
    let proxyField: string | undefined
    if (!keepOriginalMaskedProxy) {
      const serialized = serializeProxyConfig(
        proxyMode,
        proxyGroupId,
        customProxy,
      )
      if (serialized.error) {
        setFormError(serialized.error)
        return
      }
      proxyField = serialized.proxy
    }

    // 校验可选替换凭据（严禁将遮罩占位当成新凭据提交）
    const payload: AccountUpdateInput = {
      accountId: account.id,
      status,
      groupId: groupId === UNGROUPED_OPTION_VALUE ? '' : groupId,
    }

    if (accountType.trim().length > 0) {
      payload.accountType = accountType.trim()
    }
    if (parsedQuota.value !== undefined) {
      payload.quota = parsedQuota.value
    }
    if (proxyField !== undefined) {
      payload.proxy = proxyField
    }

    if (isCookieChannel) {
      const nextSession = newSessionToken.trim()
      const nextCookie = newCookie.trim()
      if (nextSession) {
        if (isMaskedCredentialInput(nextSession)) {
          setFormError('新 Session Token 不能包含遮罩占位，请粘贴完整新凭据或留空。')
          return
        }
        payload.sessionToken = nextSession
      }
      if (nextCookie) {
        if (isMaskedCredentialInput(nextCookie)) {
          setFormError('新 Cookie 不能包含遮罩占位，请粘贴完整新凭据或留空。')
          return
        }
        payload.cookie = nextCookie
      }
    } else {
      const nextAccess = newAccessToken.trim()
      const nextRefresh = newRefreshToken.trim()
      if (nextAccess) {
        if (isMaskedCredentialInput(nextAccess)) {
          setFormError('新 Access Token 不能包含遮罩占位，请粘贴完整新凭据或留空。')
          return
        }
        payload.newAccessToken = nextAccess
      }
      if (nextRefresh) {
        if (isMaskedCredentialInput(nextRefresh)) {
          setFormError('新 Refresh Token 不能包含遮罩占位，请粘贴完整新凭据或留空。')
          return
        }
        payload.refreshToken = nextRefresh
      }
    }

    setSubmitting(true)
    try {
      await dataSource.updateAccount(payload)
      // 保存成功后立刻清空替换凭据输入，并递增修订号强制卸载清零旧私有明文缓存
      setNewAccessToken('')
      setNewRefreshToken('')
      setNewSessionToken('')
      setNewCookie('')
      setCredentialRevision((rev) => rev + 1)
      toast.success('账号配置已保存')
      await onUpdated()
    } catch (err) {
      if (isNotFoundError(err)) {
        setFormError(
          '未找到该账号（404），可能已被删除或标识已失效，已阻止误走新增；请刷新列表确认。',
        )
      } else {
        setFormError(
          resolveSafeMutationErrorMessage(
            err,
            '保存账号配置失败，请检查输入并重试。',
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

      <form
        onSubmit={(event) => void handleSubmit(event)}
        aria-label="编辑账号配置表单"
        className="divide-y divide-[var(--border)] pt-4"
      >
        <div className="space-y-3 pb-4">
          <div>
            <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
              基础属性与代理配置
            </h3>
            <p className="mt-0.5 text-[11.5px] text-[var(--muted-foreground)]">
              替换凭据输入框默认留空，不填则保留原有凭据不变。
            </p>
          </div>

          {formError && (
            <div
              role="alert"
              className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2 text-[12px] text-[var(--foreground)]"
            >
              <AlertTriangle
                className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                strokeWidth={1.75}
                aria-hidden="true"
              />
              <span>{formError}</span>
            </div>
          )}

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div className="space-y-1">
              <label
                htmlFor={`edit-status-${account.id}`}
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                账号状态
              </label>
              <Select
                value={status}
                onValueChange={(value) =>
                  setStatus(value as AccountChineseStatus)
                }
              >
                <SelectTrigger
                  id={`edit-status-${account.id}`}
                  aria-label="编辑账号状态"
                  className="w-full"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {ACCOUNT_CHINESE_STATUS_OPTIONS.map((opt) => (
                    <SelectItem key={opt.value} value={opt.value}>
                      {opt.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <div className="space-y-1">
              <label
                htmlFor={`edit-quota-${account.id}`}
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                {account.quota.unit === 'credits'
                  ? '剩余积分（留空不改，0 表示零额）'
                  : '额度上限（留空不改，0 表示零额）'}
              </label>
              <Input
                id={`edit-quota-${account.id}`}
                value={quotaText}
                inputMode="numeric"
                placeholder="留空不覆盖；输入 0 表示明确零额"
                onChange={(event) => setQuotaText(event.target.value)}
              />
            </div>

            <div className="space-y-1">
              <label
                htmlFor={`edit-group-${account.id}`}
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                所属分组
              </label>
              <SearchableSelect
                value={groupId}
                onValueChange={setGroupId}
                options={groupChoices.map((opt) => ({
                  value: opt.id,
                  label: opt.name,
                }))}
                searchThreshold={8}
                placeholder="未分组"
                searchPlaceholder="搜索分组…"
                emptyText="无匹配分组"
                ariaLabel="编辑账号所属分组"
                className="h-9 w-full text-[13px]"
              />
            </div>

            <div className="space-y-1">
              <label
                htmlFor={`edit-type-${account.id}`}
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                套餐 / 类型标识
              </label>
              <Input
                id={`edit-type-${account.id}`}
                value={accountType}
                placeholder={
                  account.routeLine === 'codex'
                    ? 'plus'
                    : account.routeLine === 'web'
                      ? 'free'
                      : account.routeLine
                }
                onChange={(event) => setAccountType(event.target.value)}
              />
            </div>
          </div>
        </div>

        {/* 代理配置四模式（平铺无套卡） */}
        <div className="space-y-2.5 py-4">
          <div className="space-y-1">
            <label
              htmlFor={`edit-proxy-mode-${account.id}`}
              className="block text-[12px] font-medium text-[var(--muted-foreground)]"
            >
              出口代理模式
            </label>
            <Select
              value={proxyMode}
              onValueChange={(value) => {
                setProxyMode(value as AccountProxyMode)
                setProxyTouched(true)
              }}
            >
              <SelectTrigger
                id={`edit-proxy-mode-${account.id}`}
                aria-label="编辑账号代理模式"
                className="w-full"
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="global">继承默认 / 分组代理</SelectItem>
                <SelectItem value="direct">显式直连</SelectItem>
                <SelectItem value="group">指定代理组</SelectItem>
                <SelectItem value="custom">自定义代理地址</SelectItem>
              </SelectContent>
            </Select>
          </div>

          {keepOriginalMaskedProxy && (
            <p className="text-[11.5px] text-[var(--muted-foreground)]">
              当前账号已配置含脱敏口令的代理（{account.proxy}），保持未修改将原样保留；如需替换请重新输入完整地址或切换代理模式。
            </p>
          )}

          {proxyMode === 'group' && (
            <div className="space-y-1">
              <label
                htmlFor={`edit-proxy-group-${account.id}`}
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                选择代理组
              </label>
              <Select
                value={proxyGroupId || '__none__'}
                onValueChange={(value) => {
                  setProxyGroupId(value === '__none__' ? '' : value)
                  setProxyTouched(true)
                }}
              >
                <SelectTrigger
                  id={`edit-proxy-group-${account.id}`}
                  aria-label="编辑账号代理组"
                  className="w-full"
                >
                  <SelectValue placeholder="请选择代理组" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="__none__">请选择代理组</SelectItem>
                  {proxyGroups.map((pg) => (
                    <SelectItem key={pg.id} value={pg.id}>
                      {pg.enabled ? pg.name : `停用 · ${pg.name}`}（{pg.memberCount} 节点）
                    </SelectItem>
                  ))}
                  {proxyGroupId &&
                    !proxyGroups.some((pg) => pg.id === proxyGroupId) && (
                      <SelectItem value={proxyGroupId}>
                        {proxyGroupId}
                      </SelectItem>
                    )}
                </SelectContent>
              </Select>
            </div>
          )}

          {proxyMode === 'custom' && (
            <div className="space-y-1">
              <label
                htmlFor={`edit-custom-proxy-${account.id}`}
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                自定义代理地址
              </label>
              <Input
                id={`edit-custom-proxy-${account.id}`}
                value={customProxy}
                autoComplete="off"
                spellCheck={false}
                placeholder={
                  keepOriginalMaskedProxy
                    ? '留空保留原已脱敏代理；或输入完整 http/https/socks5/socks5h:// 地址替换'
                    : 'http://127.0.0.1:7890 或 socks5://127.0.0.1:1080'
                }
                onChange={(event) => {
                  setCustomProxy(event.target.value)
                  setProxyTouched(true)
                }}
              />
            </div>
          )}
        </div>

        {/* 可选替换凭据（默认留空，平铺无套卡） */}
        <div className="space-y-2.5 py-4">
          <div className="text-[12px] font-medium text-[var(--foreground)]">
            替换凭据（可选，留空表示不修改现有凭据）
          </div>
          {isCookieChannel ? (
            <div className="space-y-2.5">
              <div className="space-y-1">
                <label
                  htmlFor={`edit-new-session-${account.id}`}
                  className="block text-[12px] text-[var(--muted-foreground)]"
                >
                  新 Session Token
                </label>
                <Input
                  id={`edit-new-session-${account.id}`}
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
                  htmlFor={`edit-new-cookie-${account.id}`}
                  className="block text-[12px] text-[var(--muted-foreground)]"
                >
                  新 Cookie
                </label>
                <Input
                  id={`edit-new-cookie-${account.id}`}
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
                  htmlFor={`edit-new-access-${account.id}`}
                  className="block text-[12px] text-[var(--muted-foreground)]"
                >
                  新 Access Token
                </label>
                <Input
                  id={`edit-new-access-${account.id}`}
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
                  htmlFor={`edit-new-refresh-${account.id}`}
                  className="block text-[12px] text-[var(--muted-foreground)]"
                >
                  新 Refresh Token
                </label>
                <Input
                  id={`edit-new-refresh-${account.id}`}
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
        </div>

        <div className="flex items-center justify-end gap-2 pt-3">
          <Button
            type="submit"
            variant="primary"
            size="sm"
            disabled={submitting}
            aria-busy={submitting}
          >
            {submitting ? (
              <Loader2 className="size-3.5 animate-spin" strokeWidth={1.75} aria-hidden="true" />
            ) : (
              <Save className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
            )}
            <span>{submitting ? '保存中…' : '保存修改'}</span>
          </Button>
        </div>
      </form>
    </div>
  )
}

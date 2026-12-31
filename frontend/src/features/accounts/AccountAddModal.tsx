import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { AlertTriangle, CheckCircle2, Loader2, Plus } from 'lucide-react'
import { toast } from 'sonner'
import type {
  AccountCreateBatchResult,
  AccountCreateItemInput,
  AccountGroupOption,
  AccountRouteLine,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  ACCOUNT_CHINESE_STATUS_OPTIONS,
  ACCOUNT_ROUTE_LINE_OPTIONS,
  UNGROUPED_OPTION_VALUE,
  channelForRouteLine,
  isCookieCredentialLine,
  parseOptionalNonNegIntQuota,
  resolveSafeMutationErrorMessage,
  serializeProxyConfig,
  type AccountChineseStatus,
  type AccountProxyMode,
} from './accountFormUtils'

export interface AccountAddModalProps {
  open: boolean
  initialRouteLine?: AccountRouteLine
  availableGroups: readonly AccountGroupOption[]
  onOpenChange: (open: boolean) => void
  onCreated: () => Promise<void> | void
}

function routeLineSummarySubtitle(line: AccountRouteLine): string {
  switch (line) {
    case 'web':
      return '网页端线路 · 默认 free'
    case 'codex':
      return 'Codex 线路 · 默认 plus'
    case 'vivify':
      return 'Vivify 凭据线路'
    case 'igly':
      return 'igly 凭据线路'
  }
}

function defaultAccountTypeForLine(line: AccountRouteLine): string {
  const matched = ACCOUNT_ROUTE_LINE_OPTIONS.find((opt) => opt.value === line)
  return matched?.defaultAccountType ?? 'free'
}

function AccountAddModalBody({
  initialRouteLine,
  availableGroups,
  onClose,
  onCreated,
}: {
  initialRouteLine: AccountRouteLine
  availableGroups: readonly AccountGroupOption[]
  onClose: () => void
  onCreated: () => Promise<void> | void
}) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()

  const [routeLine, setRouteLine] =
    useState<AccountRouteLine>(initialRouteLine)
  const [accountType, setAccountType] = useState<string>(() =>
    defaultAccountTypeForLine(initialRouteLine),
  )
  const [status, setStatus] = useState<AccountChineseStatus>('正常')
  const [quotaText, setQuotaText] = useState<string>('')
  const [groupId, setGroupId] = useState<string>(UNGROUPED_OPTION_VALUE)
  const [proxyMode, setProxyMode] = useState<AccountProxyMode>('global')
  const [proxyGroupId, setProxyGroupId] = useState<string>('')
  const [customProxy, setCustomProxy] = useState<string>('')
  const [notes, setNotes] = useState<string>('')

  // 凭据输入按路线区分
  const [accessToken, setAccessToken] = useState<string>('')
  const [refreshToken, setRefreshToken] = useState<string>('')
  const [sessionToken, setSessionToken] = useState<string>('')
  const [cookie, setCookie] = useState<string>('')

  const [submitting, setSubmitting] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [submitResult, setSubmitResult] =
    useState<AccountCreateBatchResult | null>(null)

  const catalogQuery = useQuery({
    queryKey: ['account-groups-catalog', session.sessionEpoch],
    queryFn: ({ signal }) => {
      if (!dataSource.getAccountGroupsCatalog) {
        return Promise.resolve({ groups: [], proxyGroups: [] })
      }
      return dataSource.getAccountGroupsCatalog(signal)
    },
    enabled:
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
      name: '不绑定分组（未分组）',
    })
    for (const g of catalogQuery.data?.groups ?? []) {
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
    return Array.from(map.values())
  })()

  const proxyGroups = catalogQuery.data?.proxyGroups ?? []
  const isCookieChannel = isCookieCredentialLine(routeLine)
  const currentLineMeta =
    ACCOUNT_ROUTE_LINE_OPTIONS.find((opt) => opt.value === routeLine) ??
    ACCOUNT_ROUTE_LINE_OPTIONS[0]!

  const handleRouteLineChange = (nextLine: AccountRouteLine) => {
    setRouteLine(nextLine)
    setAccountType(defaultAccountTypeForLine(nextLine))
    setFormError(null)
    setSubmitResult(null)
  }

  const handleSubmit = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (submitting) return
    setFormError(null)
    setSubmitResult(null)

    if (typeof dataSource.createAccounts !== 'function') {
      setFormError('当前数据源不支持手动新增账号。')
      return
    }

    const parsedQuota = parseOptionalNonNegIntQuota(quotaText)
    if (!parsedQuota.ok) {
      setFormError(parsedQuota.error)
      return
    }

    const serializedProxy = serializeProxyConfig(
      proxyMode,
      proxyGroupId,
      customProxy,
    )
    if (serializedProxy.error) {
      setFormError(serializedProxy.error)
      return
    }

    const item: AccountCreateItemInput = {
      channelId: channelForRouteLine(routeLine),
      sourceType: routeLine,
      accountType: accountType.trim() || defaultAccountTypeForLine(routeLine),
      status,
      groupId: groupId === UNGROUPED_OPTION_VALUE ? '' : groupId,
      proxy: serializedProxy.proxy,
    }

    if (parsedQuota.value !== undefined) {
      item.quota = parsedQuota.value
    }
    if (notes.trim().length > 0) {
      item.notes = notes.trim()
    }

    if (isCookieChannel) {
      const cleanSession = sessionToken.trim()
      const cleanCookie = cookie.trim()
      if (!cleanSession && !cleanCookie) {
        setFormError(
          `${currentLineMeta.label} 至少需要填写 Session Token 或 Cookie 中的一项。`,
        )
        return
      }
      if (cleanSession) item.sessionToken = cleanSession
      if (cleanCookie) item.cookie = cleanCookie
    } else {
      const cleanAccess = accessToken.trim()
      const cleanRefresh = refreshToken.trim()
      if (!cleanAccess) {
        setFormError(`${currentLineMeta.label} 必须填写 Access Token。`)
        return
      }
      item.accessToken = cleanAccess
      if (cleanRefresh) item.refreshToken = cleanRefresh
    }

    setSubmitting(true)
    try {
      const result = await dataSource.createAccounts({
        accounts: [item],
        tokens: [],
        refresh: !isCookieChannel,
        returnItems: true,
      })
      setSubmitResult(result)
      // 提交成功后立即清空敏感凭据输入框
      setAccessToken('')
      setRefreshToken('')
      setSessionToken('')
      setCookie('')
      if (result.added > 0) {
        toast.success(
          result.refreshDeferred
            ? `已新增 ${result.added} 个账号（上游刷新已延后）`
            : `已新增 ${result.added} 个账号`,
        )
      } else if (result.skipped > 0) {
        toast.warning(`账号已存在，已跳过 ${result.skipped} 条`)
      } else if (result.errors.length > 0) {
        toast.error('新增账号返回错误，请查看详情')
      }
      await onCreated()
    } catch (err) {
      setFormError(
        resolveSafeMutationErrorMessage(
          err,
          '新增账号失败，请核对凭据、分组或代理设置后重试。',
        ),
      )
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <>
      <div className="border-b border-[var(--border)] px-5 py-4 pr-12">
        <DialogTitle>手动添加账号</DialogTitle>
        <DialogDescription className="mt-1">
          支持 ChatGPT Web / Codex、Vivify、igly 四条独立线路；空额度与明确 0 严格区分。
        </DialogDescription>
      </div>

      <form
        onSubmit={(event) => void handleSubmit(event)}
        aria-label="手动添加账号表单"
        className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4"
      >
        {/* 四线路选择器 */}
        <div className="space-y-1.5">
          <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
            选择渠道与执行线路
          </span>
          <div
            role="radiogroup"
            aria-label="渠道与执行线路"
            className="grid grid-cols-2 gap-2"
          >
            {ACCOUNT_ROUTE_LINE_OPTIONS.map((opt) => {
              const selected = opt.value === routeLine
              return (
                <button
                  key={opt.value}
                  type="button"
                  role="radio"
                  aria-checked={selected}
                  disabled={submitting}
                  onClick={() => handleRouteLineChange(opt.value)}
                  className={`rounded-xl border px-3 py-2 text-left transition-colors cursor-pointer ${
                    selected
                      ? 'border-[var(--primary)] bg-[var(--primary-soft)] text-[var(--primary-text)]'
                      : 'border-[var(--border)] bg-[var(--canvas)] text-[var(--foreground)] hover:border-[var(--border-strong)]'
                  }`}
                >
                  <div className="text-[12.5px] font-semibold">{opt.label}</div>
                  <div className="mt-0.5 text-[11px] text-[var(--muted-foreground)]">
                    {routeLineSummarySubtitle(opt.value)}
                  </div>
                </button>
              )
            })}
          </div>
          <p className="text-[11.5px] text-[var(--muted-foreground)]">
            {currentLineMeta.description}
          </p>
        </div>

        {formError && (
          <div
            role="alert"
            className="flex items-start gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] px-3 py-2.5 text-[12px] text-[var(--foreground)]"
          >
            <AlertTriangle
              className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <span>{formError}</span>
          </div>
        )}

        {submitResult && (
          <div
            role="status"
            className="space-y-1.5 rounded-xl border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)] px-3.5 py-2.5 text-[12px] text-[var(--foreground)]"
          >
            <div className="flex items-center gap-1.5 font-semibold text-[var(--status-normal)]">
              <CheckCircle2 className="size-4 shrink-0" aria-hidden="true" />
              <span>提交完成</span>
            </div>
            <div className="flex flex-wrap gap-x-3 gap-y-1 num-tabular">
              <span>新增：{submitResult.added}</span>
              <span>跳过：{submitResult.skipped}</span>
              <span>已刷新：{submitResult.refreshed}</span>
              {submitResult.refreshDeferred && (
                <span className="text-[var(--status-limited)]">
                  刷新已延后（未立即完成上游探测）
                </span>
              )}
            </div>
            {submitResult.errors.length > 0 && (
              <ul className="list-disc pl-5 text-[var(--status-abnormal)]">
                {submitResult.errors.map((errMsg, idx) => (
                  <li key={`create-err-${idx}`}>{errMsg}</li>
                ))}
              </ul>
            )}
          </div>
        )}

        {/* 凭据输入区 */}
        <div className="space-y-2.5 rounded-xl border border-[var(--border)] bg-[var(--canvas)] p-3.5">
          <div className="text-[12.5px] font-semibold text-[var(--foreground)]">
            账号凭据
          </div>

          {isCookieChannel ? (
            <>
              <div className="space-y-1">
                <label
                  htmlFor="add-session-token"
                  className="block text-[12px] font-medium text-[var(--muted-foreground)]"
                >
                  Session Token（与 Cookie 至少填一项）
                </label>
                <Input
                  id="add-session-token"
                  type="password"
                  value={sessionToken}
                  autoComplete="new-password"
                  spellCheck={false}
                  placeholder={`输入 ${currentLineMeta.label} Session Token`}
                  onChange={(event) => setSessionToken(event.target.value)}
                />
              </div>

              <div className="space-y-1">
                <label
                  htmlFor="add-cookie"
                  className="block text-[12px] font-medium text-[var(--muted-foreground)]"
                >
                  Cookie（与 Session Token 至少填一项）
                </label>
                <textarea
                  id="add-cookie"
                  rows={2}
                  value={cookie}
                  autoComplete="off"
                  spellCheck={false}
                  placeholder={`输入完整 ${currentLineMeta.label} Cookie 字符串`}
                  onChange={(event) => setCookie(event.target.value)}
                  className="w-full rounded-lg border border-[var(--border)] bg-[var(--card)] px-3 py-2 text-[12.5px] text-[var(--foreground)] placeholder:text-[var(--subtle-foreground)] focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)]"
                />
              </div>
            </>
          ) : (
            <>
              <div className="space-y-1">
                <label
                  htmlFor="add-access-token"
                  className="block text-[12px] font-medium text-[var(--muted-foreground)]"
                >
                  Access Token（必填）
                </label>
                <Input
                  id="add-access-token"
                  type="password"
                  value={accessToken}
                  autoComplete="new-password"
                  spellCheck={false}
                  placeholder="粘贴 ChatGPT Access Token"
                  onChange={(event) => setAccessToken(event.target.value)}
                />
              </div>

              <div className="space-y-1">
                <label
                  htmlFor="add-refresh-token"
                  className="block text-[12px] font-medium text-[var(--muted-foreground)]"
                >
                  Refresh Token（可选，用于 OAuth 续期）
                </label>
                <Input
                  id="add-refresh-token"
                  type="password"
                  value={refreshToken}
                  autoComplete="new-password"
                  spellCheck={false}
                  placeholder="可选，粘贴 Refresh Token"
                  onChange={(event) => setRefreshToken(event.target.value)}
                />
              </div>
            </>
          )}
        </div>

        {/* 独立属性配置 */}
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div className="space-y-1">
            <label
              htmlFor="add-status"
              className="block text-[12px] font-medium text-[var(--muted-foreground)]"
            >
              初始状态
            </label>
            <Select
              value={status}
              onValueChange={(value) =>
                setStatus(value as AccountChineseStatus)
              }
            >
              <SelectTrigger
                id="add-status"
                aria-label="新增账号初始状态"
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
              htmlFor="add-quota"
              className="block text-[12px] font-medium text-[var(--muted-foreground)]"
            >
              {isCookieChannel
                ? '初始积分（可选，0 明确表示零额）'
                : '初始额度（可选，0 明确表示零额）'}
            </label>
            <Input
              id="add-quota"
              value={quotaText}
              inputMode="numeric"
              placeholder="留空不指定；输入 0 表示明确零额"
              onChange={(event) => setQuotaText(event.target.value)}
            />
          </div>

          <div className="space-y-1">
            <label
              htmlFor="add-account-type"
              className="block text-[12px] font-medium text-[var(--muted-foreground)]"
            >
              套餐 / 类型
            </label>
            <Input
              id="add-account-type"
              value={accountType}
              placeholder={defaultAccountTypeForLine(routeLine)}
              onChange={(event) => setAccountType(event.target.value)}
            />
          </div>

          <div className="space-y-1">
            <label
              htmlFor="add-group"
              className="block text-[12px] font-medium text-[var(--muted-foreground)]"
            >
              所属账号分组
            </label>
            <Select value={groupId} onValueChange={setGroupId}>
              <SelectTrigger
                id="add-group"
                aria-label="新增账号所属分组"
                className="w-full"
              >
                <SelectValue placeholder="不绑定分组（未分组）" />
              </SelectTrigger>
              <SelectContent>
                {groupChoices.map((opt) => (
                  <SelectItem key={opt.id} value={opt.id}>
                    {opt.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
        </div>

        {/* 代理配置 */}
        <div className="space-y-2 rounded-xl border border-[var(--border)] bg-[var(--canvas)] p-3.5">
          <div className="space-y-1">
            <label
              htmlFor="add-proxy-mode"
              className="block text-[12px] font-medium text-[var(--muted-foreground)]"
            >
              出口代理设置
            </label>
            <Select
              value={proxyMode}
              onValueChange={(value) =>
                setProxyMode(value as AccountProxyMode)
              }
            >
              <SelectTrigger
                id="add-proxy-mode"
                aria-label="新增账号代理模式"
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

          {proxyMode === 'group' && (
            <div className="space-y-1">
              <label
                htmlFor="add-proxy-group"
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                选择代理组
              </label>
              <Select
                value={proxyGroupId || '__none__'}
                onValueChange={(value) =>
                  setProxyGroupId(value === '__none__' ? '' : value)
                }
              >
                <SelectTrigger
                  id="add-proxy-group"
                  aria-label="新增账号代理组"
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
                </SelectContent>
              </Select>
            </div>
          )}

          {proxyMode === 'custom' && (
            <div className="space-y-1">
              <label
                htmlFor="add-custom-proxy"
                className="block text-[12px] font-medium text-[var(--muted-foreground)]"
              >
                自定义代理地址
              </label>
              <Input
                id="add-custom-proxy"
                value={customProxy}
                autoComplete="off"
                spellCheck={false}
                placeholder="http://127.0.0.1:7890 或 socks5h://127.0.0.1:1080"
                onChange={(event) => setCustomProxy(event.target.value)}
              />
            </div>
          )}
        </div>

        <div className="space-y-1">
          <label
            htmlFor="add-notes"
            className="block text-[12px] font-medium text-[var(--muted-foreground)]"
          >
            备注（可选）
          </label>
          <Input
            id="add-notes"
            value={notes}
            placeholder="可选运维备注"
            onChange={(event) => setNotes(event.target.value)}
          />
        </div>

        <div className="flex items-center justify-end gap-2 border-t border-[var(--border)] pt-3">
          <Button
            variant="ghost"
            size="sm"
            disabled={submitting}
            onClick={onClose}
          >
            关闭
          </Button>
          <Button
            type="submit"
            variant="primary"
            size="sm"
            disabled={submitting}
            aria-busy={submitting}
          >
            {submitting ? (
              <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
            ) : (
              <Plus className="size-3.5" aria-hidden="true" />
            )}
            <span>{submitting ? '提交中…' : '确认添加'}</span>
          </Button>
        </div>
      </form>
    </>
  )
}

export function AccountAddModal({
  open,
  initialRouteLine = 'web',
  availableGroups,
  onOpenChange,
  onCreated,
}: AccountAddModalProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        side="center"
        className="flex max-h-[88dvh] w-[min(560px,calc(100vw-24px))] flex-col p-0"
      >
        {open ? (
          <AccountAddModalBody
            initialRouteLine={initialRouteLine}
            availableGroups={availableGroups}
            onClose={() => onOpenChange(false)}
            onCreated={onCreated}
          />
        ) : null}
      </DialogContent>
    </Dialog>
  )
}

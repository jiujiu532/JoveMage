import { useEffect, useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { AlertTriangle, Loader2, RefreshCw, Save } from 'lucide-react'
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
import {
  ACCOUNT_CHINESE_STATUS_OPTIONS,
  UNGROUPED_OPTION_VALUE,
  isConflictError,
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
  /** 账号域乐观并发版本（可选，用于 409 版本冲突检测） */
  expectedGeneration?: number
  /** 仅当抽屉打开且激活「账号设置」页签时为 true */
  active: boolean
  /** 向抽屉汇报未保存草稿状态，用于切换页签/关闭抽屉离页守卫 */
  onDirtyChange?: (dirty: boolean) => void
  onUpdated: () => Promise<void> | void
  /** 409 冲突后的严格重拉回调（失败抛错以便保留冲突态）；未提供时回落 onUpdated */
  onRefreshConflict?: () => Promise<void>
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

interface SettingsBaseline {
  status: AccountChineseStatus
  accountType: string
  quotaText: string
  groupId: string
  proxyMode: AccountProxyMode
  proxyGroupId: string
  customProxy: string
  isMaskedProxy: boolean
}

function buildSettingsBaseline(account: AccountRecord): SettingsBaseline {
  const parsedProxy = parseProxyConfig(account.proxy)
  return {
    status: toChineseAccountStatus(account.rawStatus ?? account.status),
    accountType: account.accountType ?? '',
    quotaText: resolveInitialQuotaText(account),
    groupId: account.groupId || UNGROUPED_OPTION_VALUE,
    proxyMode: parsedProxy.mode,
    proxyGroupId: parsedProxy.proxyGroupId,
    customProxy: parsedProxy.isMasked ? '' : parsedProxy.customProxy,
    isMaskedProxy: parsedProxy.isMasked,
  }
}

function areSettingsBaselinesEqual(
  a: SettingsBaseline,
  b: SettingsBaseline,
): boolean {
  return (
    a.status === b.status &&
    a.accountType === b.accountType &&
    a.quotaText === b.quotaText &&
    a.groupId === b.groupId &&
    a.proxyMode === b.proxyMode &&
    a.proxyGroupId === b.proxyGroupId &&
    a.customProxy === b.customProxy &&
    a.isMaskedProxy === b.isMaskedProxy
  )
}

/**
 * 账号详情抽屉「账号设置」页签（C02 · A07）：
 * - 严格仅负责状态、额度、分组、套餐类型与出口代理设置，绝不混入任何凭据查看或替换控件；
 * - 实时追踪脏态供抽屉离页守卫保护；
 * - 遭遇 409 版本冲突时保留用户编辑草稿并提供「刷新最新状态」按钮核对后续提。
 */
export function AccountEditTab({
  account,
  availableGroups,
  expectedGeneration,
  active,
  onDirtyChange,
  onUpdated,
  onRefreshConflict,
}: AccountEditTabProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()

  const externalBaseline = useMemo(
    () => buildSettingsBaseline(account),
    [account],
  )
  const [syncedExternal, setSyncedExternal] = useState<SettingsBaseline>(
    () => externalBaseline,
  )
  const [baseline, setBaseline] = useState<SettingsBaseline>(
    () => externalBaseline,
  )
  const [status, setStatus] = useState<AccountChineseStatus>(
    () => baseline.status,
  )
  const [accountType, setAccountType] = useState<string>(
    () => baseline.accountType,
  )
  const [quotaText, setQuotaText] = useState<string>(() => baseline.quotaText)
  const [groupId, setGroupId] = useState<string>(() => baseline.groupId)
  const [proxyMode, setProxyMode] = useState<AccountProxyMode>(
    () => baseline.proxyMode,
  )
  const [proxyGroupId, setProxyGroupId] = useState<string>(
    () => baseline.proxyGroupId,
  )
  const [customProxy, setCustomProxy] = useState<string>(
    () => baseline.customProxy,
  )
  const [proxyTouched, setProxyTouched] = useState(false)

  const [submitting, setSubmitting] = useState(false)
  const [refreshingConflict, setRefreshingConflict] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [hasConflict, setHasConflict] = useState(false)

  const isDirty = useMemo(() => {
    if (status !== baseline.status) return true
    if (accountType.trim() !== baseline.accountType.trim()) return true
    if (quotaText.trim() !== baseline.quotaText.trim()) return true
    if (groupId !== baseline.groupId) return true
    if (proxyTouched) {
      if (proxyMode !== baseline.proxyMode) return true
      if (proxyGroupId !== baseline.proxyGroupId) return true
      if (customProxy.trim() !== baseline.customProxy.trim()) return true
    }
    return false
  }, [
    status,
    accountType,
    quotaText,
    groupId,
    proxyTouched,
    proxyMode,
    proxyGroupId,
    customProxy,
    baseline,
  ])

  // Render-time state sync：未脏态且外部 account 刷新变更时自动同步 baseline 与表单字段；脏态保留用户草稿
  if (!areSettingsBaselinesEqual(syncedExternal, externalBaseline)) {
    setSyncedExternal(externalBaseline)
    if (!isDirty) {
      setBaseline(externalBaseline)
      setStatus(externalBaseline.status)
      setAccountType(externalBaseline.accountType)
      setQuotaText(externalBaseline.quotaText)
      setGroupId(externalBaseline.groupId)
      setProxyMode(externalBaseline.proxyMode)
      setProxyGroupId(externalBaseline.proxyGroupId)
      setCustomProxy(externalBaseline.customProxy)
      setProxyTouched(false)
    }
  }

  useEffect(() => {
    onDirtyChange?.(isDirty)
  }, [isDirty, onDirtyChange])

  useEffect(() => {
    return () => {
      onDirtyChange?.(false)
    }
  }, [onDirtyChange])

  // 仅当进入「账号设置」页签时按需读取分组与代理组目录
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
  const keepOriginalMaskedProxy = baseline.isMaskedProxy && !proxyTouched

  const handleRefreshAfterConflict = async () => {
    if (refreshingConflict) return
    setRefreshingConflict(true)
    try {
      await (onRefreshConflict ? onRefreshConflict() : onUpdated())
      setHasConflict(false)
      setFormError(null)
      toast.info('已刷新最新账号状态，您的编辑草稿已保留，核对后可重新保存。')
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
      setFormError('当前数据源不支持编辑账号设置。')
      return
    }

    const parsedQuota = parseOptionalNonNegIntQuota(quotaText)
    if (!parsedQuota.ok) {
      setFormError(parsedQuota.error)
      return
    }

    // 若原代理为遮罩值且未改动，则省略 proxy 字段保持后端原值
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

    const payload: AccountUpdateInput = {
      accountId: account.id,
      status,
      groupId: groupId === UNGROUPED_OPTION_VALUE ? '' : groupId,
      ...(expectedGeneration !== undefined ? { expectedGeneration } : {}),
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

    setSubmitting(true)
    try {
      await dataSource.updateAccount(payload)
      const nextBaseline: SettingsBaseline = {
        status,
        accountType: accountType.trim(),
        quotaText: quotaText.trim(),
        groupId,
        proxyMode,
        proxyGroupId,
        customProxy: customProxy.trim(),
        isMaskedProxy: keepOriginalMaskedProxy,
      }
      setBaseline(nextBaseline)
      setProxyTouched(false)
      onDirtyChange?.(false)
      toast.success('账号设置已保存')
      await onUpdated()
    } catch (err) {
      if (isNotFoundError(err)) {
        setFormError(
          '未找到该账号（404），可能已被删除或标识已失效，已阻止误走新增；请刷新列表确认。',
        )
      } else if (isConflictError(err)) {
        // 局部冲突保稿：绝不覆盖用户未保存草稿
        setHasConflict(true)
        setFormError(
          '账号配置已被其他操作更新（版本冲突 409），您的编辑草稿已保留；请刷新最新状态核对后再确认保存。',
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
    <form
      onSubmit={(event) => void handleSubmit(event)}
      aria-label="编辑账号配置表单"
      className="divide-y divide-[var(--border)]"
    >
      <div className="space-y-3 pb-4">
        <div>
          <h3 className="text-[13px] font-semibold text-[var(--foreground)]">
            基础属性与分组
          </h3>
          <p className="mt-0.5 text-[11.5px] text-[var(--muted-foreground)]">
            修改账号状态、额度上限、所属分组与出口代理；凭据查看与替换请切换至「凭据管理」页签。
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
              id={`edit-group-${account.id}`}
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
                    {pg.enabled ? pg.name : `停用 · ${pg.name}`}（
                    {pg.memberCount} 节点）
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

      <div className="flex items-center justify-between gap-2 pt-3">
        <span className="text-[11.5px] text-[var(--muted-foreground)]">
          {isDirty ? '存在未保存的修改' : '当前设置与已保存状态一致'}
        </span>
        <Button
          type="submit"
          variant="primary"
          size="sm"
          disabled={submitting}
          aria-busy={submitting}
        >
          {submitting ? (
            <Loader2
              className="size-3.5 animate-spin"
              strokeWidth={1.75}
              aria-hidden="true"
            />
          ) : (
            <Save className="size-3.5" strokeWidth={1.75} aria-hidden="true" />
          )}
          <span>{submitting ? '保存中…' : '保存修改'}</span>
        </Button>
      </div>
    </form>
  )
}

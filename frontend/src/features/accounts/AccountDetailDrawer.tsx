import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  AlertTriangle,
  Clock,
  Info,
  KeyRound,
  Loader2,
  Power,
  RefreshCw,
  Snowflake,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  AccountDetailRecord,
  AccountGroupOption,
  AccountQuota,
  AccountRecord,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { formatChannelLabel, formatRouteLineLabel } from '@/lib/formatters'
import { cn } from '@/lib/utils'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { SegmentedControl } from '@/components/ui/segmented-control'
import { AccountStatusBadge } from '@/components/ui/status-badge'
import { AccountEditTab } from './AccountEditTab'
import { AccountUsageTab } from './AccountUsageTab'
import {
  describeAccountMeterClassification,
  formatProxyDisplayLabel,
  resolveSafeMutationErrorMessage,
} from './accountFormUtils'

const REAL_READ_ONLY_NOTICE =
  '当前数据源仅提供只读账号台账与诊断状态展示，未启用账号编辑、凭据查看与写操作能力。'

const DEMO_FALLBACK_READ_ONLY_NOTICE = __DEMO_MODE__
  ? 'F0 样板仅展示脱敏只读信息，凭据操作与真实探活将在 F2 接入。'
  : ''

type DrawerTab = 'overview' | 'edit' | 'usage'

const DRAWER_TAB_OPTIONS = [
  { value: 'overview', label: '概览与状态' },
  { value: 'edit', label: '编辑与凭据' },
  { value: 'usage', label: '用量记录' },
] as const

export interface AccountDetailDrawerProps {
  accountId: string | null
  /** 真实模式下直接复用当前页已投影记录，严守零额外请求 */
  selectedRecord?: AccountRecord | null
  /** 短期单调修订号，用于 F0 演示模式隔离查询缓存键且不把账号标识写入缓存键 */
  requestRevision?: number
  availableGroups?: readonly AccountGroupOption[]
  canManage?: boolean
  isMobile: boolean
  onClose: () => void
  onAccountMutated?: () => Promise<void> | void
}

function escapeAttrSelector(value: string): string {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') {
    return CSS.escape(value)
  }
  return value.replace(/["\\]/g, '\\$&')
}

function isFocusableTrigger(el: HTMLElement): boolean {
  if (!el.isConnected) return false
  if (
    el.hasAttribute('disabled') ||
    el.getAttribute('aria-disabled') === 'true'
  ) {
    return false
  }
  if (
    el.hidden ||
    el.closest('[hidden]') ||
    el.getAttribute('aria-hidden') === 'true'
  ) {
    return false
  }
  if (
    typeof window !== 'undefined' &&
    typeof window.getComputedStyle === 'function'
  ) {
    const style = window.getComputedStyle(el)
    if (style.display === 'none' || style.visibility === 'hidden') {
      return false
    }
  }
  return true
}

function focusSafelyAfterClose(
  targetId: string | null,
  isRealMode: boolean,
): void {
  if (targetId) {
    const selector = `[data-account-detail-trigger="${escapeAttrSelector(targetId)}"]`
    const triggerEl = document.querySelector<HTMLElement>(selector)
    if (triggerEl && isFocusableTrigger(triggerEl)) {
      triggerEl.focus({ preventScroll: true })
      // 断点切换可能令原行移出视口；可见时 nearest 不改变位置。
      triggerEl.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
      return
    }
  }

  // 真实模式下若原行因刷新/翻页/筛选离开当前页，优先回焦当前页可见的首个详情触发按钮
  if (isRealMode) {
    const triggers = document.querySelectorAll<HTMLElement>(
      '[data-account-detail-trigger]',
    )
    for (const candidate of triggers) {
      if (isFocusableTrigger(candidate)) {
        candidate.focus({ preventScroll: true })
        candidate.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
        return
      }
    }
  }

  document.getElementById('console-page-heading')?.focus()
}

function describeQuotaExplanation(quota: AccountQuota): string {
  const unitText =
    quota.unit === 'images_per_day'
      ? '单位：张/日（图片软上限）'
      : '单位：积分'

  if (quota.kind === 'unlimited') {
    return `${unitText} · 不限量额度，不与数值型余额相加`
  }
  if (quota.kind === 'unknown') {
    return `${unitText} · 暂未同步或待探测，不代表零额`
  }
  if ((quota.remaining ?? 0) === 0) {
    return `${unitText} · 明确为零额，区别于未知或无限`
  }
  return `${unitText} · 当前可用数值型余额`
}

export function AccountDetailDrawer({
  accountId,
  selectedRecord = null,
  requestRevision = 0,
  availableGroups = [],
  canManage = false,
  isMobile,
  onClose,
  onAccountMutated,
}: AccountDetailDrawerProps) {
  const { dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isRealMode = !__DEMO_MODE__ || dataSource.mode === 'real'
  const isOpen = Boolean(accountId) && (!isRealMode || Boolean(selectedRecord))

  const [tabState, setTabState] = useState<{
    accountId: string | null
    tab: DrawerTab
  }>({
    accountId: null,
    tab: 'overview',
  })
  const [actionBusy, setActionBusy] = useState<
    null | 'toggle' | 'cooldown' | 'refresh' | 'delete'
  >(null)
  const [actionFeedback, setActionFeedback] = useState<{
    scopeKey: string
    tone: 'info' | 'warning' | 'error'
    message: string
  } | null>(null)
  const [confirmRefreshScope, setConfirmRefreshScope] = useState<string | null>(
    null,
  )
  const [confirmDeleteScope, setConfirmDeleteScope] = useState<string | null>(
    null,
  )

  const drawerScopeKey = `${accountId ?? ''}|${isOpen ? '1' : '0'}`
  const effectiveActionFeedback =
    actionFeedback?.scopeKey === drawerScopeKey ? actionFeedback : null
  const confirmRefreshOpen =
    isOpen && confirmRefreshScope === drawerScopeKey
  const confirmDeleteOpen =
    isOpen && confirmDeleteScope === drawerScopeKey

  const setConfirmRefreshOpen = (nextOpen: boolean) => {
    setConfirmRefreshScope(nextOpen ? drawerScopeKey : null)
  }
  const setConfirmDeleteOpen = (nextOpen: boolean) => {
    setConfirmDeleteScope(nextOpen ? drawerScopeKey : null)
  }
  const showActionFeedback = (
    feedback: { tone: 'info' | 'warning' | 'error'; message: string } | null,
  ) => {
    setActionFeedback(
      feedback ? { ...feedback, scopeKey: drawerScopeKey } : null,
    )
  }

  const lastOpenedIdRef = useRef<string | null>(null)
  const wasOpenRef = useRef(false)
  const handledCloseFocusRef = useRef(false)

  const activeTab: DrawerTab =
    canManage && isOpen && tabState.accountId === accountId
      ? tabState.tab
      : 'overview'

  const setActiveTab = (nextTab: DrawerTab) => {
    setTabState({ accountId, tab: nextTab })
  }

  useLayoutEffect(() => {
    if (accountId) {
      lastOpenedIdRef.current = accountId
    }
  }, [accountId])

  useEffect(() => {
    if (isOpen) {
      wasOpenRef.current = true
      handledCloseFocusRef.current = false
      return
    }
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      if (!handledCloseFocusRef.current) {
        handledCloseFocusRef.current = true
        focusSafelyAfterClose(lastOpenedIdRef.current, isRealMode)
      }
    }
  }, [isOpen, isRealMode])

  const detailQuery = useQuery({
    queryKey: ['account-detail', session.sessionEpoch, requestRevision],
    queryFn: ({ signal }) => {
      if (!dataSource.getAccountDetail || !accountId) {
        throw new Error('账号详情读取能力不可用')
      }
      return dataSource.getAccountDetail(accountId, signal)
    },
    enabled:
      !isRealMode &&
      Boolean(accountId) &&
      session.authenticated &&
      typeof dataSource.getAccountDetail === 'function',
    retry: false,
    refetchOnWindowFocus: false,
  })

  const detail: AccountDetailRecord | AccountRecord | null = isRealMode
    ? selectedRecord
    : (detailQuery.data ?? null)

  const isInitialLoading =
    !isRealMode && Boolean(accountId) && !detail && detailQuery.isPending
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)

  const channelRouteDisplay = detail
    ? detail.channel === 'chatgpt'
      ? `${formatChannelLabel(detail.channel)} · ${formatRouteLineLabel(detail.routeLine)}`
      : `${formatChannelLabel(detail.channel)}（${formatRouteLineLabel(detail.routeLine)}）`
    : ''

  const showSplitCooldowns =
    isRealMode ||
    (detail !== null &&
      (detail.imageCooldownUntil !== undefined ||
        detail.uploadCooldownUntil !== undefined))

  const legacyCooldownUntil: string | null =
    !showSplitCooldowns &&
    detail !== null &&
    'cooldownUntil' in detail &&
    typeof detail.cooldownUntil === 'string' &&
    detail.cooldownUntil.length > 0
      ? detail.cooldownUntil
      : null

  const readOnlyNotice = isRealMode
    ? (detail?.readOnlyNotice ?? REAL_READ_ONLY_NOTICE)
    : (detail?.readOnlyNotice ?? DEMO_FALLBACK_READ_ONLY_NOTICE)

  const handleToggleDisable = async () => {
    if (!detail || actionBusy || typeof dataSource.updateAccount !== 'function') {
      return
    }
    const nextDisabled = detail.status !== 'disabled'
    setActionBusy('toggle')
    showActionFeedback(null)
    try {
      await dataSource.updateAccount({
        accountId: detail.id,
        status: nextDisabled ? '禁用' : '正常',
      })
      toast.success(nextDisabled ? '已禁用该账号' : '已启用该账号')
      await onAccountMutated?.()
    } catch (err) {
      showActionFeedback({
        tone: 'error',
        message: resolveSafeMutationErrorMessage(
          err,
          nextDisabled ? '禁用账号失败，请重试。' : '启用账号失败，请重试。',
        ),
      })
    } finally {
      setActionBusy(null)
    }
  }

  const handleClearCooldown = async () => {
    if (
      !detail ||
      actionBusy ||
      typeof dataSource.clearAccountCooldown !== 'function'
    ) {
      return
    }
    setActionBusy('cooldown')
    showActionFeedback(null)
    try {
      const res = await dataSource.clearAccountCooldown(detail.id)
      if (res.cleared) {
        toast.success('已解除账号冷却与待验证暂停状态')
        showActionFeedback({
          tone: 'info',
          message: '冷却与暂停状态已清除，账号池已同步刷新。',
        })
      } else {
        toast.info('该账号当前无生效冷却或暂停状态，无需变更')
        showActionFeedback({
          tone: 'info',
          message: '当前无生效冷却或待验证暂停状态（cleared=false），账号状态保持不变。',
        })
      }
      await onAccountMutated?.()
    } catch (err) {
      showActionFeedback({
        tone: 'error',
        message: resolveSafeMutationErrorMessage(
          err,
          '解除冷却失败，请稍后重试。',
        ),
      })
    } finally {
      setActionBusy(null)
    }
  }

  const handleConfirmRefreshCredential = async () => {
    if (
      !detail ||
      actionBusy ||
      typeof dataSource.refreshAccounts !== 'function'
    ) {
      return
    }
    setActionBusy('refresh')
    showActionFeedback(null)
    try {
      const res = await dataSource.refreshAccounts({ accountId: detail.id })
      setConfirmRefreshOpen(false)
      const summary = `更新 ${res.updated} · 跳过 ${res.skipped} · 冲突 ${res.conflict} · 失效 ${res.invalidated} · 临时错误 ${res.temporaryError}`
      if (res.updated > 0) {
        toast.success(`授权凭据刷新完成：${summary}`)
        showActionFeedback({ tone: 'info', message: `刷新结果：${summary}` })
      } else if (res.invalidated > 0 || res.temporaryError > 0 || res.conflict > 0) {
        toast.warning(`授权凭据刷新存在异常：${summary}`)
        showActionFeedback({ tone: 'warning', message: `刷新结果：${summary}` })
      } else {
        toast.info(`授权凭据刷新完成：${summary}`)
        showActionFeedback({ tone: 'info', message: `刷新结果：${summary}` })
      }
      await onAccountMutated?.()
    } catch (err) {
      setConfirmRefreshOpen(false)
      showActionFeedback({
        tone: 'error',
        message: resolveSafeMutationErrorMessage(
          err,
          '刷新授权凭据失败，请稍后重试。',
        ),
      })
    } finally {
      setActionBusy(null)
    }
  }

  const handleConfirmDeleteSingle = async () => {
    if (
      !detail ||
      actionBusy ||
      typeof dataSource.deleteAccounts !== 'function'
    ) {
      return
    }
    setActionBusy('delete')
    showActionFeedback(null)
    try {
      const res = await dataSource.deleteAccounts({ accountIds: [detail.id] })
      setConfirmDeleteOpen(false)
      toast.success(`已删除账号（移除 ${res.removed} 条）`)
      onClose()
      await onAccountMutated?.()
    } catch (err) {
      setConfirmDeleteOpen(false)
      showActionFeedback({
        tone: 'error',
        message: resolveSafeMutationErrorMessage(
          err,
          '删除账号失败，请稍后重试。',
        ),
      })
    } finally {
      setActionBusy(null)
    }
  }

  const meterInfo = detail ? describeAccountMeterClassification(detail) : null

  return (
    <Dialog
      open={isOpen}
      onOpenChange={(nextOpen) => {
        if (!nextOpen) onClose()
      }}
    >
      <DialogContent
        side={isMobile ? 'bottom' : 'right'}
        className={cn('p-0', canManage && !isMobile && 'w-[min(540px,100vw)]')}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          handledCloseFocusRef.current = true
          focusSafelyAfterClose(lastOpenedIdRef.current, isRealMode)
        }}
      >
        <div className="space-y-3 border-b border-[var(--border)] px-5 py-4 pr-12">
          <div>
            <DialogTitle className="break-words">
              {detail ? detail.identifier : canManage ? '账号详情与管理' : '账号只读详情'}
            </DialogTitle>
            <DialogDescription className="mt-1 flex flex-wrap items-center gap-2">
              {detail ? (
                <>
                  <span className="font-mono-tech">{detail.id}</span>
                  <AccountStatusBadge status={detail.status} />
                </>
              ) : (
                <span>
                  {!__DEMO_MODE__ || isRealMode
                    ? '查看脱敏后的账号信息'
                    : '查看脱敏后的模拟账号只读信息'}
                </span>
              )}
            </DialogDescription>
          </div>

          {canManage && detail && (
            <SegmentedControl<DrawerTab>
              value={activeTab}
              onValueChange={setActiveTab}
              options={DRAWER_TAB_OPTIONS}
              ariaLabel="账号详情页签"
              size="xs"
            />
          )}
        </div>

        <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
          {isInitialLoading ? (
            showSkeleton ? (
              <div className="space-y-4" aria-hidden="true">
                <div className="h-20 rounded-xl console-skeleton" />
                <div className="space-y-2.5 rounded-xl border border-[var(--border)] p-4">
                  {Array.from({ length: 6 }).map((_, idx) => (
                    <div
                      key={`detail-sk-${idx}`}
                      className="flex items-center justify-between gap-4"
                    >
                      <div className="h-3.5 w-20 rounded console-skeleton" />
                      <div className="h-3.5 w-40 rounded console-skeleton" />
                    </div>
                  ))}
                </div>
              </div>
            ) : (
              <div className="min-h-[200px]" aria-busy="true" />
            )
          ) : !isRealMode && detailQuery.isError && !detail ? (
            <div
              role="alert"
              className="flex flex-col items-start gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] p-4 text-[var(--foreground)]"
            >
              <div className="flex items-center gap-2 font-semibold text-[var(--status-abnormal)]">
                <AlertTriangle className="h-4 w-4 shrink-0" aria-hidden="true" />
                <span>账号详情读取失败</span>
              </div>
              <p className="text-[12px] text-[var(--muted-foreground)]">
                {detailQuery.error instanceof Error
                  ? detailQuery.error.message
                  : '读取账号详情时发生异常，请重试。'}
              </p>
              <Button
                variant="outline"
                size="sm"
                onClick={() => void detailQuery.refetch()}
              >
                重试
              </Button>
            </div>
          ) : detail ? (
            activeTab === 'edit' && canManage ? (
              <AccountEditTab
                key={detail.id}
                account={detail}
                availableGroups={availableGroups}
                active={isOpen && activeTab === 'edit'}
                onUpdated={async () => {
                  await onAccountMutated?.()
                }}
              />
            ) : activeTab === 'usage' && canManage ? (
              <AccountUsageTab
                key={detail.id}
                accountId={detail.id}
                active={isOpen && activeTab === 'usage'}
              />
            ) : (
              <>
                {!isRealMode && detailQuery.isError && (
                  <div
                    role="alert"
                    className="flex items-center justify-between gap-3 rounded-xl border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-3.5 py-2.5 text-[12px]"
                  >
                    <span className="text-[var(--foreground)]">
                      详情刷新失败，当前展示为上次缓存数据。
                    </span>
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => void detailQuery.refetch()}
                    >
                      重试
                    </Button>
                  </div>
                )}

                {effectiveActionFeedback && (
                  <div
                    role={
                      effectiveActionFeedback.tone === 'error'
                        ? 'alert'
                        : 'status'
                    }
                    className={cn(
                      'rounded-xl border px-3.5 py-2.5 text-[12px]',
                      effectiveActionFeedback.tone === 'error' &&
                        'border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)] text-[var(--foreground)]',
                      effectiveActionFeedback.tone === 'warning' &&
                        'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] text-[var(--foreground)]',
                      effectiveActionFeedback.tone === 'info' &&
                        'border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/50 text-[var(--foreground)]',
                    )}
                  >
                    {effectiveActionFeedback.message}
                  </div>
                )}

                <section className="space-y-2 rounded-xl border border-[var(--border)] bg-[var(--canvas)] p-3.5">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="text-[12px] font-medium text-[var(--muted-foreground)]">
                      当前状态与诊断说明
                    </span>
                    <AccountStatusBadge status={detail.status} />
                  </div>
                  <p className="text-[13px] font-medium text-[var(--foreground)]">
                    {detail.statusSummary}
                  </p>
                  {detail.statusReason && (
                    <p className="text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                      {detail.statusReason}
                    </p>
                  )}
                  {legacyCooldownUntil && (
                    <div className="flex items-center gap-1.5 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] px-2.5 py-1.5 text-[12px] text-[var(--status-limited)] num-tabular">
                      <Clock className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                      <span>冷却截止：{legacyCooldownUntil}</span>
                    </div>
                  )}
                </section>

                {/* 行级安全操作区（仅 F2 写能力可用时展示） */}
                {canManage && (
                  <section
                    aria-label="单账号快捷运维操作"
                    className="flex flex-wrap items-center gap-2 rounded-xl border border-[var(--border)] bg-[var(--canvas)] p-3"
                  >
                    {typeof dataSource.updateAccount === 'function' && (
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={actionBusy !== null}
                        onClick={() => void handleToggleDisable()}
                      >
                        {actionBusy === 'toggle' ? (
                          <Loader2
                            className="size-3.5 animate-spin"
                            aria-hidden="true"
                          />
                        ) : (
                          <Power className="size-3.5" aria-hidden="true" />
                        )}
                        <span>
                          {detail.status === 'disabled' ? '启用账号' : '禁用账号'}
                        </span>
                      </Button>
                    )}

                    {typeof dataSource.clearAccountCooldown === 'function' && (
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={actionBusy !== null}
                        onClick={() => void handleClearCooldown()}
                      >
                        {actionBusy === 'cooldown' ? (
                          <Loader2
                            className="size-3.5 animate-spin"
                            aria-hidden="true"
                          />
                        ) : (
                          <Snowflake className="size-3.5" aria-hidden="true" />
                        )}
                        <span>解除冷却</span>
                      </Button>
                    )}

                    {typeof dataSource.refreshAccounts === 'function' && (
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={actionBusy !== null}
                        onClick={() => setConfirmRefreshOpen(true)}
                      >
                        {actionBusy === 'refresh' ? (
                          <Loader2
                            className="size-3.5 animate-spin"
                            aria-hidden="true"
                          />
                        ) : (
                          <RefreshCw className="size-3.5" aria-hidden="true" />
                        )}
                        <span>刷新授权凭据</span>
                      </Button>
                    )}

                    {typeof dataSource.deleteAccounts === 'function' && (
                      <Button
                        variant="destructive"
                        size="sm"
                        disabled={actionBusy !== null}
                        onClick={() => setConfirmDeleteOpen(true)}
                      >
                        <Trash2 className="size-3.5" aria-hidden="true" />
                        <span>删除账号</span>
                      </Button>
                    )}

                    <Button
                      variant="subtle"
                      size="sm"
                      disabled={actionBusy !== null}
                      onClick={() => setActiveTab('edit')}
                    >
                      <KeyRound className="size-3.5" aria-hidden="true" />
                      <span>编辑 / 查看凭据</span>
                    </Button>
                  </section>
                )}

                <dl className="divide-y divide-[var(--border)] rounded-xl border border-[var(--border)] bg-[var(--canvas)] text-[13px]">
                  <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      账号标识
                    </dt>
                    <dd className="break-all font-medium text-[var(--foreground)]">
                      {detail.identifier}
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      {!__DEMO_MODE__ || isRealMode ? '不透明 ID' : '合成 ID'}
                    </dt>
                    <dd className="font-mono-tech text-[12px] text-[var(--foreground)]">
                      {detail.id}
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      渠道 / 线路
                    </dt>
                    <dd className="text-[var(--foreground)]">
                      {channelRouteDisplay}
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      所属分组
                    </dt>
                    <dd className="break-words text-[var(--foreground)]">
                      {detail.group}
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      额度 / 积分
                    </dt>
                    <dd className="space-y-0.5">
                      <div className="flex flex-wrap items-center gap-2 font-medium text-[var(--foreground)] num-tabular">
                        <span>{detail.quota.label}</span>
                        {canManage && meterInfo && (
                          <span className="rounded bg-[var(--elevated)] px-1.5 py-0.5 text-[11px] font-normal text-[var(--muted-foreground)]">
                            {meterInfo.stateText}
                          </span>
                        )}
                      </div>
                      <div className="text-[11px] text-[var(--muted-foreground)]">
                        {canManage && meterInfo
                          ? meterInfo.detailText
                          : describeQuotaExplanation(detail.quota)}
                      </div>
                    </dd>
                  </div>

                  {canManage && (
                    <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                      <dt className="text-[12px] text-[var(--muted-foreground)]">
                        出口代理
                      </dt>
                      <dd className="break-all text-[12.5px] text-[var(--foreground)]">
                        {formatProxyDisplayLabel(detail.proxy)}
                      </dd>
                    </div>
                  )}

                  {showSplitCooldowns && (
                    <>
                      <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                        <dt className="text-[12px] text-[var(--muted-foreground)]">
                          生图冷却截止
                        </dt>
                        <dd
                          className={cn(
                            'flex items-center gap-1.5 num-tabular',
                            detail.imageCooldownUntil
                              ? 'font-medium text-[var(--status-limited)]'
                              : 'text-[var(--muted-foreground)]',
                          )}
                        >
                          {detail.imageCooldownUntil && (
                            <Clock
                              className="h-3.5 w-3.5 shrink-0"
                              aria-hidden="true"
                            />
                          )}
                          <span>{detail.imageCooldownUntil ?? '无冷却'}</span>
                        </dd>
                      </div>

                      <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                        <dt className="text-[12px] text-[var(--muted-foreground)]">
                          上传冷却截止
                        </dt>
                        <dd
                          className={cn(
                            'flex items-center gap-1.5 num-tabular',
                            detail.uploadCooldownUntil
                              ? 'font-medium text-[var(--status-limited)]'
                              : 'text-[var(--muted-foreground)]',
                          )}
                        >
                          {detail.uploadCooldownUntil && (
                            <Clock
                              className="h-3.5 w-3.5 shrink-0"
                              aria-hidden="true"
                            />
                          )}
                          <span>{detail.uploadCooldownUntil ?? '无冷却'}</span>
                        </dd>
                      </div>
                    </>
                  )}

                  {!__DEMO_MODE__ || isRealMode ? (
                    <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                      <dt className="text-[12px] text-[var(--muted-foreground)]">
                        今日已生图
                      </dt>
                      <dd className="num-tabular text-[var(--foreground)]">
                        {detail.dailyImageCount !== null &&
                        detail.dailyImageCount !== undefined
                          ? `${detail.dailyImageCount} 张`
                          : '不可用'}
                      </dd>
                    </div>
                  ) : (
                    <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                      <dt className="text-[12px] text-[var(--muted-foreground)]">
                        近 24 小时调用
                      </dt>
                      <dd className="num-tabular text-[var(--foreground)]">
                        {detail.recentCalls24h !== undefined
                          ? `${detail.recentCalls24h} 次`
                          : '不可用'}
                      </dd>
                    </div>
                  )}

                  <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      最近核检时间
                    </dt>
                    <dd className="num-tabular text-[var(--foreground)]">
                      {detail.lastCheckedAt ?? '不可用'}
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      最近使用时间
                    </dt>
                    <dd className="num-tabular text-[var(--foreground)]">
                      {detail.lastUsedAt ?? (isRealMode ? '不可用' : '暂无记录')}
                    </dd>
                  </div>

                  {canManage && detail.notes && (
                    <div className="grid grid-cols-1 gap-1 px-3.5 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                      <dt className="text-[12px] text-[var(--muted-foreground)]">
                        备注
                      </dt>
                      <dd className="break-words text-[var(--foreground)]">
                        {detail.notes}
                      </dd>
                    </div>
                  )}
                </dl>

                {!canManage && (
                  <div className="flex items-start gap-2 rounded-xl border border-[var(--border)] bg-[var(--elevated)] px-3.5 py-3 text-[12px] text-[var(--muted-foreground)]">
                    <Info
                      className="mt-0.5 h-4 w-4 shrink-0 text-[var(--primary-text)]"
                      aria-hidden="true"
                    />
                    <span>{readOnlyNotice}</span>
                  </div>
                )}
              </>
            )
          ) : null}
        </div>

        <div className="flex items-center justify-end border-t border-[var(--border)] px-5 py-3">
          <Button variant="outline" size="sm" onClick={onClose}>
            关闭
          </Button>
        </div>

        {/* 单号刷新授权凭据二次确认 */}
        {canManage && detail && (
          <>
            <ConfirmActionDialog
              open={confirmRefreshOpen}
              onOpenChange={setConfirmRefreshOpen}
              title="确认刷新该账号授权凭据"
              description="将向对应渠道上游发起单号 OAuth / 会话续期请求，不会扩大至其他账号，亦非额度探活。"
              summaryItems={[
                { label: '目标账号标识', value: detail.identifier },
                { label: '稳定不透明 ID', value: detail.id },
                { label: '渠道 / 线路', value: channelRouteDisplay },
              ]}
              confirmLabel="确认刷新凭据"
              submitting={actionBusy === 'refresh'}
              onConfirm={handleConfirmRefreshCredential}
            />

            <ConfirmActionDialog
              open={confirmDeleteOpen}
              onOpenChange={setConfirmDeleteOpen}
              title="确认删除该账号"
              description="删除操作不可撤销，该账号及其保存的凭据将立即从号池移除。"
              summaryItems={[
                { label: '目标账号标识', value: detail.identifier },
                { label: '稳定不透明 ID', value: detail.id },
                { label: '渠道 / 线路', value: channelRouteDisplay },
              ]}
              confirmVariant="destructive"
              confirmLabel="确认删除"
              submitting={actionBusy === 'delete'}
              onConfirm={handleConfirmDeleteSingle}
            />
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

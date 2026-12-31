import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import {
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
  AccountGroupOption,
  AccountQuota,
  AccountRecord,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import type { DrawerPagerState } from '@/hooks/useDrawerPager'
import { formatChannelLabel, formatRouteLineLabel } from '@/lib/formatters'
import { cn } from '@/lib/utils'
import {
  CollapsibleErrorBar,
  CopyIconButton,
} from '@/components/console/CollapsibleErrorBar'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { DrawerPagerNav } from '@/components/console/DrawerPagerNav'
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

const READ_ONLY_NOTICE =
  '当前数据源仅提供只读账号台账与诊断状态展示，未启用账号编辑、凭据查看与写操作能力。'

export type AccountDrawerTab = 'overview' | 'edit' | 'usage'

const DRAWER_TAB_OPTIONS = [
  { value: 'overview', label: '概览与状态' },
  { value: 'edit', label: '编辑与凭据' },
  { value: 'usage', label: '用量记录' },
] as const

export interface AccountDetailDrawerProps {
  accountId: string | null
  /** 打开/翻阅序号，用于在切条或指定打开某页签时重置激活页签 */
  openRevision?: number
  initialTab?: AccountDrawerTab
  /** 直接复用当前页已投影记录，严守零额外请求 */
  selectedRecord?: AccountRecord | null
  availableGroups?: readonly AccountGroupOption[]
  canManage?: boolean
  isMobile: boolean
  /** 本页连续翻阅状态（由宿主 useDrawerPager 提供） */
  pager?: DrawerPagerState | null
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

function focusSafelyAfterClose(targetId: string | null): void {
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

  // 若原行因刷新/翻页/筛选离开当前页，优先回焦当前页可见的首个详情触发按钮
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
  openRevision = 0,
  initialTab = 'overview',
  selectedRecord = null,
  availableGroups = [],
  canManage = false,
  isMobile,
  pager = null,
  onClose,
  onAccountMutated,
}: AccountDetailDrawerProps) {
  const { dataSource } = useConsoleServices()
  const detail: AccountRecord | null = selectedRecord
  const isOpen = Boolean(accountId) && Boolean(detail)
  const tabScopeKey = `${accountId ?? ''}|${openRevision}`

  const [tabState, setTabState] = useState<{
    scopeKey: string
    tab: AccountDrawerTab
  }>({
    scopeKey: '',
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

  const activeTab: AccountDrawerTab = !canManage || !isOpen
    ? 'overview'
    : tabState.scopeKey === tabScopeKey
      ? tabState.tab
      : initialTab

  const setActiveTab = (nextTab: AccountDrawerTab) => {
    setTabState({ scopeKey: tabScopeKey, tab: nextTab })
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
        focusSafelyAfterClose(lastOpenedIdRef.current)
      }
    }
  }, [isOpen])

  const channelRouteDisplay = detail
    ? detail.channel === 'chatgpt'
      ? `${formatChannelLabel(detail.channel)} · ${formatRouteLineLabel(detail.routeLine)}`
      : `${formatChannelLabel(detail.channel)}（${formatRouteLineLabel(detail.routeLine)}）`
    : ''

  const readOnlyNotice = detail?.readOnlyNotice ?? READ_ONLY_NOTICE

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
          message: '当前无生效冷却或待验证暂停状态，账号状态保持不变。',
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
  const isErrorOrLimited =
    detail !== null &&
    (detail.status === 'abnormal' || detail.status === 'limited')
  const showOverviewFooter = canManage && detail !== null && activeTab === 'overview'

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
          focusSafelyAfterClose(lastOpenedIdRef.current)
        }}
      >
        {/* 顶栏：标识 + 稳定 ID + 状态 + 本页翻阅控件 DrawerPagerNav */}
        <div className="shrink-0 space-y-3 border-b border-[var(--border)] px-5 py-4 pr-12">
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0 flex-1">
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
                  <span>查看脱敏后的账号信息</span>
                )}
              </DialogDescription>
            </div>
            <DrawerPagerNav pager={pager} className="shrink-0" />
          </div>

          {canManage && detail && (
            <SegmentedControl<AccountDrawerTab>
              value={activeTab}
              onValueChange={setActiveTab}
              options={DRAWER_TAB_OPTIONS}
              ariaLabel="账号详情页签"
              size="xs"
            />
          )}
        </div>

        {/* 滚动正文：去套卡平铺，异常/限流状态原因接入 CollapsibleErrorBar */}
        <div className="console-scroll min-h-0 flex-1 overflow-y-auto px-5 py-4">
          {detail ? (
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
              <div className="divide-y divide-[var(--border)]">
                {effectiveActionFeedback && (
                  <div className="pb-4">
                    {effectiveActionFeedback.tone === 'error' ? (
                      <CollapsibleErrorBar
                        resetKey={`${detail.id}:${effectiveActionFeedback.message}`}
                        title="操作未完成"
                        summary={effectiveActionFeedback.message}
                        detail={effectiveActionFeedback.message}
                        copyValue={effectiveActionFeedback.message}
                        copyLabel="复制失败原因"
                        copiedText="已复制失败原因"
                        detailMono={false}
                      />
                    ) : (
                      <div
                        role="status"
                        className={cn(
                          'rounded-lg border px-3 py-2 text-[12px]',
                          effectiveActionFeedback.tone === 'warning'
                            ? 'border-[var(--status-limited-border)] bg-[var(--status-limited-bg)] text-[var(--foreground)]'
                            : 'border-[var(--primary-soft-border)] bg-[var(--primary-soft)]/50 text-[var(--foreground)]',
                        )}
                      >
                        {effectiveActionFeedback.message}
                      </div>
                    )}
                  </div>
                )}

                {/* 当前状态与诊断说明：异常/限流使用紧凑折叠诊断栏，正常/禁用平铺说明 */}
                <section className="space-y-2 py-4 first:pt-0">
                  {isErrorOrLimited ? (
                    <CollapsibleErrorBar
                      resetKey={detail.id}
                      title={detail.statusSummary}
                      summary={detail.statusReason ?? undefined}
                      detail={detail.statusReason ?? undefined}
                      category={
                        detail.reasonCode && detail.reasonCode !== 'normal'
                          ? detail.reasonCode
                          : undefined
                      }
                      copyValue={
                        detail.statusReason
                          ? `${detail.statusSummary}：${detail.statusReason}`
                          : detail.statusSummary
                      }
                      copyLabel="复制诊断信息"
                      copiedText="已复制诊断信息"
                      detailMono={false}
                    />
                  ) : (
                    <>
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
                    </>
                  )}
                </section>

                {/* 脱敏元数据清单（平铺细线分隔，零套卡） */}
                <dl className="divide-y divide-[var(--border)] py-1 text-[13px]">
                  <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      账号标识
                    </dt>
                    <dd className="flex items-center justify-between gap-2">
                      <span className="min-w-0 break-all font-medium text-[var(--foreground)]">
                        {detail.identifier}
                      </span>
                      <CopyIconButton
                        value={detail.identifier}
                        label="复制账号标识"
                        copiedText="已复制账号标识"
                      />
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      不透明 ID
                    </dt>
                    <dd className="flex items-center justify-between gap-2">
                      <span className="font-mono-tech min-w-0 break-all text-[12px] text-[var(--foreground)]">
                        {detail.id}
                      </span>
                      <CopyIconButton
                        value={detail.id}
                        label="复制账号 ID"
                        copiedText="已复制账号 ID"
                      />
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      渠道 / 线路
                    </dt>
                    <dd className="text-[var(--foreground)]">
                      {channelRouteDisplay}
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      所属分组
                    </dt>
                    <dd className="break-words text-[var(--foreground)]">
                      {detail.group}
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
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
                    <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                      <dt className="text-[12px] text-[var(--muted-foreground)]">
                        出口代理
                      </dt>
                      <dd className="break-all text-[12.5px] text-[var(--foreground)]">
                        {formatProxyDisplayLabel(detail.proxy)}
                      </dd>
                    </div>
                  )}

                  <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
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
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                      )}
                      <span>{detail.imageCooldownUntil ?? '无冷却'}</span>
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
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
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                      )}
                      <span>{detail.uploadCooldownUntil ?? '无冷却'}</span>
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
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

                  <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      最近核检时间
                    </dt>
                    <dd className="num-tabular text-[var(--foreground)]">
                      {detail.lastCheckedAt ?? '不可用'}
                    </dd>
                  </div>

                  <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                    <dt className="text-[12px] text-[var(--muted-foreground)]">
                      最近使用时间
                    </dt>
                    <dd className="num-tabular text-[var(--foreground)]">
                      {detail.lastUsedAt ?? '不可用'}
                    </dd>
                  </div>

                  {canManage && detail.notes && (
                    <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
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
                  <p className="flex items-start gap-2 pt-3.5 text-[12px] leading-relaxed text-[var(--muted-foreground)]">
                    <Info
                      className="mt-0.5 h-3.5 w-3.5 shrink-0 text-[var(--subtle-foreground)]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>{readOnlyNotice}</span>
                  </p>
                )}
              </div>
            )
          ) : null}
        </div>

        {/* 抽屉底栏：仅在概览管理态收口单账号操作（左次要 / 右高频 + danger-ghost 删除），无多余重复「关闭」按钮 */}
        {showOverviewFooter && (
          <div
            role="group"
            aria-label="单账号快捷运维操作"
            className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] bg-[var(--popover)] px-4 pt-2.5 pb-[max(0.625rem,env(safe-area-inset-bottom))]"
          >
            <div className="flex flex-wrap items-center gap-1.5">
              {typeof dataSource.clearAccountCooldown === 'function' && (
                <Button
                  variant="outline"
                  size="sm"
                  disabled={actionBusy !== null}
                  onClick={() => void handleClearCooldown()}
                  className="h-7 gap-1 px-2.5 text-[12px]"
                >
                  {actionBusy === 'cooldown' ? (
                    <Loader2
                      className="size-3.5 animate-spin"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  ) : (
                    <Snowflake
                      className="size-3.5"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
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
                  className="h-7 gap-1 px-2.5 text-[12px]"
                >
                  {actionBusy === 'refresh' ? (
                    <Loader2
                      className="size-3.5 animate-spin"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  ) : (
                    <RefreshCw
                      className="size-3.5"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  )}
                  <span>刷新授权凭据</span>
                </Button>
              )}

              <Button
                variant="ghost"
                size="sm"
                disabled={actionBusy !== null}
                onClick={() => setActiveTab('edit')}
                className="h-7 gap-1 px-2.5 text-[12px]"
              >
                <KeyRound
                  className="size-3.5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>编辑 / 查看凭据</span>
              </Button>
            </div>

            <div className="flex items-center gap-1.5">
              {typeof dataSource.updateAccount === 'function' && (
                <Button
                  variant="outline"
                  size="sm"
                  disabled={actionBusy !== null}
                  onClick={() => void handleToggleDisable()}
                  className="h-7 gap-1 px-2.5 text-[12px]"
                >
                  {actionBusy === 'toggle' ? (
                    <Loader2
                      className="size-3.5 animate-spin"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  ) : (
                    <Power
                      className="size-3.5"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                  )}
                  <span>
                    {detail.status === 'disabled' ? '启用账号' : '禁用账号'}
                  </span>
                </Button>
              )}

              {typeof dataSource.deleteAccounts === 'function' && (
                <Button
                  variant="danger-ghost"
                  size="sm"
                  disabled={actionBusy !== null}
                  onClick={() => setConfirmDeleteOpen(true)}
                  className="h-7 gap-1 px-2.5 text-[12px]"
                >
                  <Trash2
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>删除账号</span>
                </Button>
              )}
            </div>
          </div>
        )}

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

import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import {
  Activity,
  Clock,
  FileText,
  FolderInput,
  Info,
  KeyRound,
  Loader2,
  Power,
  RefreshCw,
  Settings2,
  Snowflake,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  AccountGroupOption,
  AccountJobAction,
  AccountQuota,
  AccountRecord,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import type { DrawerPagerState } from '@/hooks/useDrawerPager'
import {
  isForcedNavigationBypassActive,
  onForcedNavigationBypass,
  type UseUnsavedGuardResult,
} from '@/hooks/useUnsavedGuard'
import {
  formatChannelLabel,
  formatRouteLineLabel,
  formatUtc8DateTime,
} from '@/lib/formatters'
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
import { AccountCredentialsTab } from './AccountCredentialsTab'
import { AccountEditTab } from './AccountEditTab'
import { AccountUsageTab } from './AccountUsageTab'
import {
  describeAccountMeterClassification,
  formatProxyDisplayLabel,
  resolveSafeMutationErrorMessage,
} from './accountFormUtils'

const READ_ONLY_NOTICE =
  '当前数据源仅提供只读账号台账与诊断状态展示，未启用账号编辑、凭据查看与写操作能力。'

export type AccountDrawerTab = 'overview' | 'settings' | 'credentials' | 'usage'

const DRAWER_TAB_OPTIONS = [
  { value: 'overview', label: '账号详情' },
  { value: 'settings', label: '账号设置' },
  { value: 'credentials', label: '凭据管理' },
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
  /** 账号域乐观并发版本（可选，透传给设置/凭据保存表单） */
  accountsGeneration?: number
  canManage?: boolean
  isMobile: boolean
  /** 本页连续翻阅状态（由宿主 useDrawerPager 提供） */
  pager?: DrawerPagerState | null
  /** 可选宿主共享未保存守卫（接入 useUnsavedGuard 统一路由/返回/切页签/关抽屉确认） */
  unsavedGuard?: Pick<UseUnsavedGuardResult, 'requestGuardedAction'>
  /** 向宿主同步抽屉内是否存在未保存草稿（设置/凭据页签） */
  onDirtyChange?: (dirty: boolean) => void
  onClose: () => void
  onAccountMutated?: () => Promise<void> | void
  /** 409 冲突后的严格重拉回调（失败抛错以便保留冲突态） */
  onRefreshConflict?: () => Promise<void>
  /** 可选统一单账号作业入口（启用 C02 并行作业流时，更新额度/刷新凭据/分组/删除复用 preview->submit） */
  onRequestSingleAccountJob?: (
    action: AccountJobAction,
    item: AccountRecord,
  ) => void
  /** C04 J04 跨页跳转回调：按不透明账号 ID 在调用日志中查看该账号全部请求（严禁传邮箱） */
  onViewAccountCalls?: (item: AccountRecord) => void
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
      triggerEl.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
      return
    }
  }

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

function formatReadableUtc8Timestamp(
  ts: string | null | undefined,
  emptyFallback: string,
): string {
  if (!ts) return emptyFallback
  const formatted = formatUtc8DateTime(ts, { includeSeconds: true })
  if (formatted === '—') return emptyFallback
  return `${formatted} (UTC+8)`
}

export function AccountDetailDrawer({
  accountId,
  openRevision = 0,
  initialTab = 'overview',
  selectedRecord = null,
  availableGroups = [],
  accountsGeneration,
  canManage = false,
  isMobile,
  pager = null,
  unsavedGuard,
  onDirtyChange,
  onClose,
  onAccountMutated,
  onRefreshConflict,
  onRequestSingleAccountJob,
  onViewAccountCalls,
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

  // 未保存草稿守卫（覆盖页签切换、抽屉关闭与本页上下翻阅；强制旁路立即放行）
  const [dirtyState, setDirtyState] = useState<{
    scopeKey: string
    dirty: boolean
  }>({ scopeKey: '', dirty: false })
  const [pendingLeaveAction, setPendingLeaveAction] = useState<
    (() => void) | null
  >(null)

  const drawerScopeKey = `${accountId ?? ''}|${isOpen ? '1' : '0'}`
  const effectiveActionFeedback =
    actionFeedback?.scopeKey === drawerScopeKey ? actionFeedback : null
  const confirmRefreshOpen = isOpen && confirmRefreshScope === drawerScopeKey
  const confirmDeleteOpen = isOpen && confirmDeleteScope === drawerScopeKey
  const hasUnsavedChanges =
    isOpen && dirtyState.scopeKey === tabScopeKey && dirtyState.dirty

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
  const hasUnsavedRef = useRef(hasUnsavedChanges)

  const activeTab: AccountDrawerTab =
    !canManage || !isOpen
      ? 'overview'
      : tabState.scopeKey === tabScopeKey
        ? tabState.tab
        : initialTab

  const setActiveTabImmediate = useCallback(
    (nextTab: AccountDrawerTab) => {
      setDirtyState({ scopeKey: tabScopeKey, dirty: false })
      onDirtyChange?.(false)
      setTabState({ scopeKey: tabScopeKey, tab: nextTab })
    },
    [onDirtyChange, tabScopeKey],
  )

  const handleDirtyChange = useCallback(
    (dirty: boolean) => {
      setDirtyState({ scopeKey: tabScopeKey, dirty })
      onDirtyChange?.(dirty)
    },
    [onDirtyChange, tabScopeKey],
  )

  const requestLeaveIfDirty = useCallback(
    (proceed: () => void) => {
      if (unsavedGuard) {
        unsavedGuard.requestGuardedAction(proceed)
        return
      }
      if (!hasUnsavedRef.current || isForcedNavigationBypassActive()) {
        proceed()
        return
      }
      setPendingLeaveAction(() => proceed)
    },
    [unsavedGuard],
  )

  const handleRequestTabChange = useCallback(
    (nextTab: AccountDrawerTab) => {
      if (nextTab === activeTab) return
      requestLeaveIfDirty(() => {
        setActiveTabImmediate(nextTab)
      })
    },
    [activeTab, requestLeaveIfDirty, setActiveTabImmediate],
  )

  const handleRequestClose = useCallback(() => {
    requestLeaveIfDirty(() => {
      setDirtyState({ scopeKey: tabScopeKey, dirty: false })
      onDirtyChange?.(false)
      onClose()
    })
  }, [onClose, onDirtyChange, requestLeaveIfDirty, tabScopeKey])

  // 宿主接入 unsavedGuard 时，宿主 useDrawerPager 的 onSelect 已统一走同一守卫（覆盖按钮与 Alt+↑/↓）；
  // 独立渲染无 unsavedGuard 时保留本地回退包装
  const guardedPager = useMemo<DrawerPagerState | null>(() => {
    if (!pager) return null
    if (unsavedGuard) return pager
    return {
      ...pager,
      goPrev: () => {
        if (!pager.canPrev) return
        requestLeaveIfDirty(() => {
          setDirtyState({ scopeKey: tabScopeKey, dirty: false })
          onDirtyChange?.(false)
          pager.goPrev()
        })
      },
      goNext: () => {
        if (!pager.canNext) return
        requestLeaveIfDirty(() => {
          setDirtyState({ scopeKey: tabScopeKey, dirty: false })
          onDirtyChange?.(false)
          pager.goNext()
        })
      },
    }
  }, [onDirtyChange, pager, requestLeaveIfDirty, tabScopeKey, unsavedGuard])

  useLayoutEffect(() => {
    hasUnsavedRef.current = hasUnsavedChanges
    if (accountId) {
      lastOpenedIdRef.current = accountId
    }
  }, [accountId, hasUnsavedChanges])

  useEffect(() => {
    onDirtyChange?.(hasUnsavedChanges)
  }, [hasUnsavedChanges, onDirtyChange])

  useEffect(() => {
    return () => {
      onDirtyChange?.(false)
    }
  }, [onDirtyChange])

  // 仅当未挂载宿主 unsavedGuard 时提供本地 beforeunload 兜底，并同步检查 hasUnsavedRef 与强制旁路状态
  useEffect(() => {
    if (unsavedGuard || !hasUnsavedChanges || typeof window === 'undefined') {
      return
    }
    const handleBeforeUnload = (event: BeforeUnloadEvent) => {
      if (!hasUnsavedRef.current || isForcedNavigationBypassActive()) return
      event.preventDefault()
      event.returnValue = ''
    }
    window.addEventListener('beforeunload', handleBeforeUnload)
    return () => {
      window.removeEventListener('beforeunload', handleBeforeUnload)
    }
  }, [unsavedGuard, hasUnsavedChanges])

  // 401 失效/登出/改密强制旁路：立即撤除未决离页确认并清空脏态
  useEffect(() => {
    return onForcedNavigationBypass(() => {
      hasUnsavedRef.current = false
      setDirtyState({ scopeKey: '', dirty: false })
      onDirtyChange?.(false)
      setPendingLeaveAction(null)
    })
  }, [onDirtyChange])

  useEffect(() => {
    if (isOpen) {
      wasOpenRef.current = true
      handledCloseFocusRef.current = false
      return
    }
    if (wasOpenRef.current) {
      wasOpenRef.current = false
      setPendingLeaveAction(null)
      setDirtyState({ scopeKey: '', dirty: false })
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
        ...(accountsGeneration !== undefined
          ? { expectedGeneration: accountsGeneration }
          : {}),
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
      } else if (
        res.invalidated > 0 ||
        res.temporaryError > 0 ||
        res.conflict > 0
      ) {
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
  const showOverviewFooter =
    canManage && detail !== null && activeTab === 'overview'

  return (
    <>
      <Dialog
        open={isOpen}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) handleRequestClose()
        }}
      >
        <DialogContent
          side={isMobile ? 'bottom' : 'right'}
          className={cn(
            'p-0',
            canManage && !isMobile && 'w-[min(560px,100vw)]',
          )}
          onCloseAutoFocus={(event) => {
            event.preventDefault()
            handledCloseFocusRef.current = true
            focusSafelyAfterClose(lastOpenedIdRef.current)
          }}
        >
          {/* 顶栏：账号 + 稳定 ID + 状态 + 本页翻阅控件 DrawerPagerNav + 四页签分段控制 */}
          <div className="shrink-0 space-y-3 border-b border-[var(--border)] px-5 py-4 pr-12">
            <div className="flex items-start justify-between gap-2">
              <div className="min-w-0 flex-1">
                <DialogTitle className="break-words">
                  {detail
                    ? detail.identifier
                    : canManage
                      ? '账号详情与管理'
                      : '账号只读详情'}
                </DialogTitle>
                <DialogDescription className="mt-1 flex flex-wrap items-center gap-2">
                  {detail ? (
                    <>
                      <span className="font-mono-tech">{detail.id}</span>
                      <AccountStatusBadge status={detail.status} />
                    </>
                  ) : (
                    <span>查看账号信息</span>
                  )}
                </DialogDescription>
              </div>
              <DrawerPagerNav pager={guardedPager} className="shrink-0" />
            </div>

            {canManage && detail && (
              <SegmentedControl<AccountDrawerTab>
                value={activeTab}
                onValueChange={handleRequestTabChange}
                options={DRAWER_TAB_OPTIONS}
                ariaLabel="账号详情页签"
                size="xs"
              />
            )}
          </div>

          {/* 滚动正文：四个页签严格职责分离 */}
          <div className="console-scroll min-h-0 flex-1 overflow-y-auto px-5 py-4">
            {detail ? (
              activeTab === 'settings' && canManage ? (
                <AccountEditTab
                  key={detail.id}
                  account={detail}
                  availableGroups={availableGroups}
                  expectedGeneration={accountsGeneration}
                  active={isOpen && activeTab === 'settings'}
                  onDirtyChange={handleDirtyChange}
                  onUpdated={async () => {
                    await onAccountMutated?.()
                  }}
                  onRefreshConflict={onRefreshConflict}
                />
              ) : activeTab === 'credentials' && canManage ? (
                <AccountCredentialsTab
                  key={detail.id}
                  account={detail}
                  expectedGeneration={accountsGeneration}
                  active={isOpen && activeTab === 'credentials'}
                  onDirtyChange={handleDirtyChange}
                  onUpdated={async () => {
                    await onAccountMutated?.()
                  }}
                  onRefreshConflict={onRefreshConflict}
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

                  {/* 当前状态与诊断说明 */}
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

                  {/* 账号元数据清单（平铺细线分隔，零套卡，可读 UTC+8 时间，只读冷却状态无自定义时长控件） */}
                  <dl className="divide-y divide-[var(--border)] py-1 text-[13px]">
                    <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                      <dt className="text-[12px] text-[var(--muted-foreground)]">
                        账号
                      </dt>
                      <dd className="flex items-center justify-between gap-2">
                        <span className="min-w-0 break-all font-medium text-[var(--foreground)]">
                          {detail.identifier}
                        </span>
                        <CopyIconButton
                          value={detail.identifier}
                          label="复制账号"
                          copiedText="已复制账号"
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
                        title={detail.imageCooldownUntil ?? '无冷却'}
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
                        <span>
                          {formatReadableUtc8Timestamp(
                            detail.imageCooldownUntil,
                            '无冷却',
                          )}
                        </span>
                      </dd>
                    </div>

                    <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                      <dt className="text-[12px] text-[var(--muted-foreground)]">
                        上传冷却截止
                      </dt>
                      <dd
                        title={detail.uploadCooldownUntil ?? '无冷却'}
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
                        <span>
                          {formatReadableUtc8Timestamp(
                            detail.uploadCooldownUntil,
                            '无冷却',
                          )}
                        </span>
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
                        上次检测时间
                      </dt>
                      <dd
                        title={detail.lastCheckedAt ?? '不可用'}
                        className="num-tabular text-[var(--foreground)]"
                      >
                        {formatReadableUtc8Timestamp(
                          detail.lastCheckedAt,
                          '不可用',
                        )}
                      </dd>
                    </div>

                    <div className="grid grid-cols-1 gap-1 py-2.5 sm:grid-cols-[112px_1fr] sm:gap-3">
                      <dt className="text-[12px] text-[var(--muted-foreground)]">
                        最近使用时间
                      </dt>
                      <dd
                        title={detail.lastUsedAt ?? '不可用'}
                        className="num-tabular text-[var(--foreground)]"
                      >
                        {formatReadableUtc8Timestamp(
                          detail.lastUsedAt,
                          '不可用',
                        )}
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

                  {onViewAccountCalls && (
                    <div className="flex items-center justify-between gap-2 py-3">
                      <span className="text-[12px] text-[var(--muted-foreground)]">
                        按不透明账号 ID 追踪该账号的历史外部调用记录
                      </span>
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        data-testid="account-view-all-calls"
                        onClick={() => onViewAccountCalls(detail)}
                        className="h-7 shrink-0 gap-1.5 px-2.5 text-[12px]"
                      >
                        <FileText
                          className="size-3.5"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>查看全部请求</span>
                      </Button>
                    </div>
                  )}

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

          {/* 抽屉底栏：仅在「账号详情」管理态收口单账号运维操作 */}
          {showOverviewFooter && (
            <div
              role="group"
              aria-label="单账号快捷运维操作"
              className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-[var(--border)] bg-[var(--popover)] px-4 pt-2.5 pb-[max(0.625rem,env(safe-area-inset-bottom))]"
            >
              <div className="flex flex-wrap items-center gap-1.5">
                {onRequestSingleAccountJob && (
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={actionBusy !== null}
                    onClick={() => onRequestSingleAccountJob('probe', detail)}
                    className="h-7 gap-1 px-2.5 text-[12px]"
                  >
                    <Activity
                      className="size-3.5"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>更新额度</span>
                  </Button>
                )}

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

                {(onRequestSingleAccountJob ||
                  typeof dataSource.refreshAccounts === 'function') && (
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={actionBusy !== null}
                    onClick={() => {
                      if (onRequestSingleAccountJob) {
                        onRequestSingleAccountJob('refresh', detail)
                      } else {
                        setConfirmRefreshOpen(true)
                      }
                    }}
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
                    <span>刷新凭据</span>
                  </Button>
                )}

                {onRequestSingleAccountJob && (
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={actionBusy !== null}
                    onClick={() => onRequestSingleAccountJob('group', detail)}
                    className="h-7 gap-1 px-2.5 text-[12px]"
                  >
                    <FolderInput
                      className="size-3.5"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>分组</span>
                  </Button>
                )}

                <Button
                  variant="ghost"
                  size="sm"
                  disabled={actionBusy !== null}
                  onClick={() => handleRequestTabChange('settings')}
                  className="h-7 gap-1 px-2 text-[12px]"
                >
                  <Settings2
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>账号设置</span>
                </Button>

                <Button
                  variant="ghost"
                  size="sm"
                  disabled={actionBusy !== null}
                  onClick={() => handleRequestTabChange('credentials')}
                  className="h-7 gap-1 px-2 text-[12px]"
                >
                  <KeyRound
                    className="size-3.5"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>凭据管理</span>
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

                {(onRequestSingleAccountJob ||
                  typeof dataSource.deleteAccounts === 'function') && (
                  <Button
                    variant="danger-ghost"
                    size="sm"
                    disabled={actionBusy !== null}
                    onClick={() => {
                      if (onRequestSingleAccountJob) {
                        onRequestSingleAccountJob('delete', detail)
                      } else {
                        setConfirmDeleteOpen(true)
                      }
                    }}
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

          {/* 兼容回退：无 C02 作业流时的单号同步二次确认 */}
          {canManage && detail && !onRequestSingleAccountJob && (
            <>
              <ConfirmActionDialog
                open={confirmRefreshOpen}
                onOpenChange={setConfirmRefreshOpen}
                title="确认刷新该账号授权凭据"
                description="将向对应渠道上游发起单号 OAuth / 会话续期请求，不会扩大至其他账号，亦非额度探活。"
                summaryItems={[
                  { label: '目标账号', value: detail.identifier },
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
                  { label: '目标账号', value: detail.identifier },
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

      {/* 未挂载宿主 unsavedGuard 时的独立兜底未保存更改离页确认弹窗 */}
      {!unsavedGuard && (
        <ConfirmActionDialog
          open={pendingLeaveAction !== null}
          onOpenChange={(nextOpen) => {
            if (!nextOpen) setPendingLeaveAction(null)
          }}
          title="未保存的更改"
          description="当前页签存在未保存的修改，切换页签或关闭抽屉将丢弃未保存草稿，是否继续？"
          confirmVariant="destructive"
          confirmLabel="放弃并离开"
          cancelLabel="继续编辑"
          onConfirm={() => {
            const proceed = pendingLeaveAction
            setPendingLeaveAction(null)
            hasUnsavedRef.current = false
            onDirtyChange?.(false)
            proceed?.()
          }}
        />
      )}
    </>
  )
}

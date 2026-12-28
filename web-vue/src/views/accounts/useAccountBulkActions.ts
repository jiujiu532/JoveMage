import { computed, type Ref } from 'vue'
import { accountsApi, type Account, type AccountTaskTier } from '@/api/accounts'
import { statsApi, useAccountsSummaryState } from '@/api/stats'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import { useToast } from '@/composables/useToast'
import {
  type BulkAction,
  type BulkProgressKind,
  type SetErrorFn,
} from './accountPageShared'
import type { UseAccountTaskProgressReturn } from './useAccountTaskProgress'

export type UseAccountBulkActionsOptions = {
  setError: SetErrorFn
  loadData: (options?: { silentErrorToast?: boolean }) => Promise<void>
  accounts?: Ref<Account[]>
  selectedIds: Ref<string[]>
  clearSelection: () => void
  taskProgress: UseAccountTaskProgressReturn
}

export type BulkProbeScopeDescription = {
  sourceTargets: string[]
  targetLabel: string
  expandedFromSelection: boolean
  confirmMessage: string
}

/**
 * 计算探活刷新实际作用的后端范围：POST /api/accounts/probe 仅按渠道/全池粒度执行，
 * 绝不将渠道/全池级探活冒充为「仅所选 N 个账号」。
 */
export function describeBulkProbeScope(
  targetIds: string[],
  accountsList: Account[] | undefined,
  sourceHint?: string,
): BulkProbeScopeDescription {
  const cleanHint = String(sourceHint || '').trim().toLowerCase()
  let sourceTargets: string[] = []
  let expandedFromSelection = false

  if (cleanHint) {
    sourceTargets = [cleanHint]
  } else if (accountsList?.length && targetIds.length) {
    const idSet = new Set(targetIds)
    const matchedSources = Array.from(
      new Set(
        accountsList
          .filter((item) => idSet.has(item.id))
          .map((item) => String(item.channel_id || item.source_type || '').trim().toLowerCase())
          .filter(Boolean),
      ),
    )
    sourceTargets = matchedSources.length ? matchedSources : ['all']
    expandedFromSelection = true
  } else {
    sourceTargets = ['all']
    expandedFromSelection = targetIds.length > 0
  }

  const isAllPool = sourceTargets.includes('all')
  const targetLabel = isAllPool
    ? '全部保留渠道（全池）'
    : `${sourceTargets.join(' / ')} 渠道（渠道级）`

  const confirmMessage = expandedFromSelection
    ? `注意：后端探活接口仅支持按渠道/全池执行，本次将探活刷新「${targetLabel}」下的全部账号，而非仅所选的 ${targetIds.length} 个账号。是否继续？`
    : `即将通过探活接口刷新「${targetLabel}」下的全部账号状态与剩余额度，是否继续？`

  return {
    sourceTargets: isAllPool ? ['all'] : sourceTargets,
    targetLabel,
    expandedFromSelection,
    confirmMessage,
  }
}

/**
 * 批量操作：对接 Go 同步接口（POST /api/accounts/probe、POST /api/accounts/batch-update、DELETE /api/accounts）。
 */
export function useAccountBulkActions(options: UseAccountBulkActionsOptions) {
  const {
    setError,
    accounts,
    selectedIds,
    clearSelection,
    loadData,
    taskProgress,
  } = options
  const toast = useToast()
  const confirmDialog = useConfirmDialog()

  const {
    batchBusy,
    batchActionLabel,
    setLocalBusy,
  } = taskProgress

  const showRefreshProgress = taskProgress.modalOpen
  const refreshProgressTitle = computed(() => taskProgress.modalTask.value?.title || '')
  const refreshProgress = computed(() => {
    const task = taskProgress.modalTask.value
    if (!task) return null
    return {
      total: task.total,
      processed: task.progress,
      done: task.uiStatus === 'completed' || task.uiStatus === 'stopped' || task.uiStatus === 'failed',
      error: task.error || null,
      total_quota: 0 as number | undefined,
      result: task.result,
    }
  })
  const refreshProgressKind = computed<BulkProgressKind>(() => {
    const type = String(taskProgress.modalTask.value?.type || '')
    if (type === 'account_inspect') return 'inspect'
    if (type === 'account_refresh') return 'refresh'
    return 'mutation'
  })
  const bulkStopRequested = computed(() => Boolean(taskProgress.modalTask.value?.cancelRequested))
  const refreshProgressPercent = computed(() => {
    const task = taskProgress.modalTask.value
    if (!task || !task.total) return 0
    return Math.min(100, Math.round((task.progress / task.total) * 100))
  })
  const refreshProgressMetricLabel = computed(() => (
    refreshProgressKind.value === 'refresh' ? '探活刷新' : '处理账号'
  ))
  const refreshProgressMetricValue = computed(() => {
    const task = taskProgress.modalTask.value
    if (!task) return '-'
    return `${task.progress} 个`
  })
  const refreshProgressStatusText = computed(() => taskProgress.modalStatusText.value)
  const canStopRefreshProgress = computed(() => taskProgress.canCancelModal.value)

  function openBulkProgress(_title: string, _total: number, _kind: BulkProgressKind) {
    // 同步操作由 setLocalBusy 驱动状态展示
  }

  async function requestStopRefreshProgress() {
    await taskProgress.requestStopModal()
  }

  function closeRefreshProgress() {
    taskProgress.closeModal()
  }

  async function refreshAccountsWithProgress(
    accountIds: string[],
    title: string,
    opts?: { skipConfirm?: boolean; tier?: AccountTaskTier; sourceHint?: string },
  ) {
    const targetIds = Array.from(new Set(accountIds.filter(Boolean)))
    if (!targetIds.length && !opts?.sourceHint) {
      toast.warning('没有可探活刷新的账号')
      return
    }

    const probeScope = describeBulkProbeScope(targetIds, accounts?.value, opts?.sourceHint)

    if (!opts?.skipConfirm) {
      const confirmed = await confirmDialog.ask({
        title: probeScope.expandedFromSelection ? `${title}（实际为${probeScope.targetLabel}）` : title,
        message: probeScope.confirmMessage,
        confirmText: '确认按实际范围探活',
        cancelText: '取消',
      })
      if (!confirmed) return
    }

    setLocalBusy(true, title)
    try {
      const sourceTargets = probeScope.sourceTargets

      let refreshed = 0
      let okCount = 0
      let exhaustedCount = 0
      let invalidCount = 0
      const errors: string[] = []
      for (const src of sourceTargets) {
        const res = await accountsApi.probeChannel(src)
        refreshed += Number(res.pool_refreshed || 0)
        okCount += Number(res.probed?.ok || 0)
        exhaustedCount += Number(res.probed?.exhausted || 0)
        invalidCount += Number(res.probed?.invalid || 0)
        if (Array.isArray(res.pool_refresh_errors)) {
          errors.push(...res.pool_refresh_errors.filter(Boolean))
        }
      }

      await loadData({ silentErrorToast: true })
      if (errors.length > 0) {
        toast.warning(`${title}完成：已刷新 ${refreshed} 个（可用 ${okCount} / 耗尽 ${exhaustedCount} / 异常 ${invalidCount}），错误 ${errors.length} 条`)
      } else {
        toast.success(`${title}完成：已刷新 ${refreshed} 个（可用 ${okCount} / 耗尽 ${exhaustedCount} / 异常 ${invalidCount}）`)
      }
    } catch (error) {
      setError(`${title}失败`, error)
    } finally {
      setLocalBusy(false)
    }
  }

  async function refreshAllAccounts() {
    await refreshAccountsWithProgress([], '探活刷新全池账号额度', { sourceHint: 'all' })
  }

  async function refreshSelectedAccounts() {
    await refreshAccountsWithProgress(selectedIds.value, '探活刷新所属渠道账号额度（非仅所选）')
  }

  async function runBulkAction(
    action: BulkAction,
    ids?: string[],
  ) {
    const targetIds = (ids || selectedIds.value).filter(Boolean)
    if (!targetIds.length) {
      toast.warning('请先选择账号')
      return
    }

    if (action === 'refresh') {
      await refreshAccountsWithProgress(targetIds, '探活刷新所属渠道账号额度（渠道级，非仅所选）')
      return
    }

    const actionMeta = {
      reset: { title: '批量重置账号状态（仅所选）', confirmText: '确认重置所选' },
      enable: { title: '批量启用账号（仅所选）', confirmText: '确认启用所选' },
      disable: { title: '批量禁用账号（仅所选）', confirmText: '确认禁用所选' },
      delete: { title: '批量删除账号（仅所选）', confirmText: '确认删除所选' },
    }[action]

    const confirmed = await confirmDialog.ask({
      title: actionMeta.title,
      message: `仅对已勾选的 ${targetIds.length} 个账号执行该操作（不影响当前页或同渠道的其他账号），是否继续？`,
      confirmText: actionMeta.confirmText,
      cancelText: '取消',
    })
    if (!confirmed) return

    setLocalBusy(true, actionMeta.title)
    try {
      const result = action === 'delete'
        ? await accountsApi.bulkDelete(targetIds)
        : action === 'enable'
          ? await accountsApi.bulkEnable(targetIds)
          : action === 'disable'
            ? await accountsApi.bulkDisable(targetIds)
            : await accountsApi.bulkReset(targetIds)

      const errors = Array.isArray(result?.errors) ? result.errors.filter(Boolean) : []
      if (errors.length) {
        toast.warning(`${actionMeta.title}完成，成功 ${result.success_count ?? 0}，失败 ${errors.length}`)
      } else {
        toast.success(`${actionMeta.title}完成，共 ${result.success_count ?? targetIds.length} 个`)
      }
      clearSelection()
      await loadData({ silentErrorToast: true })
      if (useAccountsSummaryState().value.summary) {
        void statsApi.refreshAccountsSummary()
      }
    } catch (error) {
      setError(`${actionMeta.title}失败`, error)
    } finally {
      setLocalBusy(false)
    }
  }

  return {
    batchBusy,
    batchActionLabel,
    showRefreshProgress,
    refreshProgressTitle,
    refreshProgress,
    refreshProgressKind,
    bulkStopRequested,
    refreshProgressPercent,
    refreshProgressMetricLabel,
    refreshProgressMetricValue,
    refreshProgressStatusText,
    canStopRefreshProgress,
    openBulkProgress,
    requestStopRefreshProgress,
    closeRefreshProgress,
    refreshAccountsWithProgress,
    refreshAllAccounts,
    refreshSelectedAccounts,
    runBulkAction,
  }
}

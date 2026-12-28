import { computed, ref, type Ref } from 'vue'
import {
  accountsApi,
  type AccountInspectResult,
  type AccountTaskTier,
} from '@/api/accounts'
import { statsApi, useAccountsSummaryState } from '@/api/stats'
import { useToast } from '@/composables/useToast'
import { useAccountGlobalConfirm } from '@/composables/useAccountGlobalConfirm'
import { channelShortName, getChannel, useChannelRegistry } from '@/config/channels'
import {
  normalizeErrorMessage,
  type AccountGlobalAction,
  type AccountGlobalScope,
  type BulkProgressKind,
  type SetErrorFn,
} from './accountPageShared'
import type { UseAccountTaskProgressReturn } from './useAccountTaskProgress'

export type UseAccountGlobalActionsOptions = {
  setError: SetErrorFn
  loadData: (options?: { silentErrorToast?: boolean }) => Promise<void>
  keyword: Ref<string>
  statusFilter: Ref<string>
  groupFilter: Ref<string>
  sourceFilter: Ref<string>
  channelCounts: Ref<Record<string, number>>
  accountListTotal: Ref<number>
  accountAllTotal: Ref<number>
  hasLoadedAllTotal?: Ref<boolean>
  selectedIds: Ref<string[]>
  clearSelection: () => void
  openBulkProgress?: (title: string, total: number, kind: BulkProgressKind) => void
  refreshProgress?: Ref<unknown>
  batchBusy?: Ref<boolean>
  batchActionLabel?: Ref<string>
  bulkStopRequested?: Ref<boolean>
  refreshAccountsWithProgress: (
    accountIds: string[],
    title: string,
    options?: { skipConfirm?: boolean; tier?: AccountTaskTier; sourceHint?: string },
  ) => Promise<void>
  taskProgress: UseAccountTaskProgressReturn
}

export type InspectSummary = AccountInspectResult & { scopeText: string }

export type ResolvedProbeExecutionScope = {
  actualScope: 'channel' | 'all'
  sourceHint: string
  actualCount: number
  expanded: boolean
  scopeText: string
  scopeDetail: string
  consequence: string
}

/**
 * 诚实计算探活/巡检的实际执行范围（POST /api/accounts/probe 仅支持渠道级或全池级）：
 * 绝不把渠道/全池探活冒充为「仅当前筛选」或「仅所选账号」。
 */
export function resolveProbeExecutionScope(input: {
  requestedScope: AccountGlobalScope
  sourceFilter: string
  channelLabel: string
  channelCount: number
  allCount: number
  selectedCount: number
}): ResolvedProbeExecutionScope {
  const normalizedSource = String(input.sourceFilter || '').trim().toLowerCase()
  const hasSpecificChannel = normalizedSource !== '' && normalizedSource !== 'all'
  const expanded = input.requestedScope === 'filter' || input.requestedScope === 'selected'

  if (input.requestedScope === 'all' || !hasSpecificChannel) {
    const actualCount = Math.max(0, Number(input.allCount) || 0)
    return {
      actualScope: 'all',
      sourceHint: 'all',
      actualCount,
      expanded,
      scopeText: '全部保留渠道（全池级）',
      scopeDetail: expanded
        ? `后端探活接口仅支持渠道/全池级执行，本次将探活全部保留渠道（共 ${actualCount} 个账号），而非仅当前筛选或已勾选子集。`
        : `即：ChatGPT / Vivify / igly 全部保留渠道的账号（共 ${actualCount} 个）`,
      consequence: '将对全部保留渠道账号池发起远程额度探活（全池级操作），不会删除账号。',
    }
  }

  const actualCount = Math.max(0, Number(input.channelCount) || 0)
  return {
    actualScope: 'channel',
    sourceHint: normalizedSource,
    actualCount,
    expanded,
    scopeText: `${input.channelLabel} 渠道（渠道级）`,
    scopeDetail: expanded
      ? `后端探活接口仅支持渠道/全池级执行，本次将探活「${input.channelLabel}」渠道下的全部账号（共 ${actualCount} 个），而非仅当前筛选或已勾选子集。`
      : `即：${input.channelLabel} 渠道下的全部账号（共 ${actualCount} 个）`,
    consequence: `将对「${input.channelLabel}」渠道全部账号发起远程额度探活（渠道级操作），不会删除账号。`,
  }
}

/**
 * 顶栏全局批量操作（一键巡检探活 / 刷新额度 / 清理删除 / 导出）。
 * 支持 chatgpt、vivify、igly 全部三个保留渠道。
 */
export function useAccountGlobalActions(options: UseAccountGlobalActionsOptions) {
  const {
    setError,
    loadData,
    keyword,
    statusFilter,
    groupFilter,
    sourceFilter,
    channelCounts,
    accountListTotal,
    accountAllTotal,
    selectedIds,
    clearSelection,
    refreshAccountsWithProgress,
    taskProgress,
  } = options
  const toast = useToast()
  const confirm = useAccountGlobalConfirm()
  const accountsSummaryState = useAccountsSummaryState()
  const channelRegistry = useChannelRegistry()

  function hasAdditionalFilters(): boolean {
    return (
      (Boolean(statusFilter.value) && statusFilter.value !== 'all')
      || (Boolean(groupFilter.value) && groupFilter.value !== 'all')
      || Boolean(keyword.value.trim())
    )
  }

  const channelLabel = computed(() => {
    const current = sourceFilter.value
    if (!current || current === 'all') return '全部保留渠道'
    const channel = getChannel(current)
    return channel ? channelShortName(channel) : current
  })

  function statusText(status: string): string {
    switch (status) {
      case 'normal': return '正常'
      case 'limited': return '限流'
      case 'abnormal': return '异常'
      case 'disabled': return '禁用'
      default: return '全部状态'
    }
  }

  function filterSummary(): string {
    const parts: string[] = []
    const kw = keyword.value.trim()
    if (kw) parts.push(`关键词「${kw}」`)
    if (statusFilter.value && statusFilter.value !== 'all') parts.push(`状态=${statusText(statusFilter.value)}`)
    if (groupFilter.value && groupFilter.value !== 'all') parts.push(`账号组=${groupFilter.value}`)
    if (sourceFilter.value && sourceFilter.value !== 'all') parts.push(`渠道=${channelLabel.value}`)
    return parts.length ? parts.join('、') : '未设任何筛选（即全部账号）'
  }

  function scopeDetailText(scope: AccountGlobalScope): string {
    if (scope === 'selected') return `仅作用于当前已勾选的 ${selectedIds.value.length} 个账号，不影响其他账号`
    if (scope === 'filter') return `精确匹配以下有效状态筛选条件（status_mode=effective）：${filterSummary()}`
    if (scope === 'channel') return `即：${channelLabel.value} 渠道下的全部账号`
    if (scope === 'all') return '即：ChatGPT / Vivify / igly 全部保留渠道的账号'
    return ''
  }

  const inspectSummary = ref<InspectSummary | null>(null)
  const showInspectSummary = ref(false)
  const inspectStopRequested = computed(() => false)

  function resolveAllCount(): number {
    if (options.hasLoadedAllTotal?.value) {
      return Math.max(0, Number(accountAllTotal.value) || 0)
    }
    if (accountAllTotal.value > 0) return accountAllTotal.value
    const summaryTotal = accountsSummaryState.value.summary?.total
    if (typeof summaryTotal === 'number' && Number.isFinite(summaryTotal)) {
      return Math.max(0, Math.trunc(summaryTotal))
    }
    return hasAdditionalFilters() ? 0 : Math.max(0, Number(accountListTotal.value) || 0)
  }

  /**
   * 解析当前渠道的权威未筛选账号总数：
   * - 无附加筛选时优先采用当前渠道实时未筛选列表计数（channelCounts[ch] / accountListTotal），
   *   避免先访概览缓存旧 summary 后再在本页增删账号导致弹窗数量陈旧；
   * - 存在状态/分组/关键字筛选时，优先级为 summary.by_channel[ch].total > 未筛选 channelCounts[ch] > 注册表计数，
   *   均不可得时返回 null，严禁回落到筛选后的 accountListTotal。
   */
  function resolveAuthoritativeChannelCount(): number | null {
    const ch = String(sourceFilter.value || '').trim().toLowerCase()
    if (!ch || ch === 'all') {
      return resolveAllCount()
    }
    const unfiltered = !hasAdditionalFilters()
    if (unfiltered) {
      const cached = channelCounts.value[ch]
      if (typeof cached === 'number' && Number.isFinite(cached)) {
        return Math.max(0, Math.trunc(cached))
      }
      if (options.hasLoadedAllTotal?.value) {
        return Math.max(0, Number(accountListTotal.value) || 0)
      }
    }
    const summaryTotal = accountsSummaryState.value.summary?.by_channel?.[ch]?.total
    if (typeof summaryTotal === 'number' && Number.isFinite(summaryTotal)) {
      return Math.max(0, Math.trunc(summaryTotal))
    }
    const cached = channelCounts.value[ch]
    if (typeof cached === 'number' && Number.isFinite(cached)) {
      return Math.max(0, Math.trunc(cached))
    }
    void channelRegistry.value
    const regCount = getChannel(ch)?.account_count
    if (typeof regCount === 'number' && Number.isFinite(regCount)) {
      return Math.max(0, Math.trunc(regCount))
    }
    if (unfiltered) {
      return Math.max(0, Number(accountListTotal.value) || 0)
    }
    return null
  }

  async function resolveLiveChannelCount(forceRefresh = false): Promise<number | null> {
    if (!forceRefresh) {
      const known = resolveAuthoritativeChannelCount()
      if (known !== null) return known
    }
    const ch = String(sourceFilter.value || '').trim().toLowerCase()
    if (!ch || ch === 'all') return resolveAllCount()

    try {
      const state = await statsApi.refreshAccountsSummary()
      const fromSummary = state.summary?.by_channel?.[ch]?.total
      if (typeof fromSummary === 'number' && Number.isFinite(fromSummary)) {
        return Math.max(0, Math.trunc(fromSummary))
      }
    } catch {
      // 汇总读取失败时降级精确读取渠道 IDs 总数
    }

    try {
      const res = await accountsApi.fetchAccountIds({
        keyword: '',
        status: 'all',
        group_id: 'all',
        source_type: ch,
      })
      const parsedTotal = Number(res.total)
      return Number.isFinite(parsedTotal) ? Math.max(0, Math.trunc(parsedTotal)) : res.tokens.length
    } catch (error) {
      setError('获取当前渠道真实账号总数失败', error)
      return null
    }
  }

  function scopeCount(scope: 'selected' | 'filter' | 'all'): number
  function scopeCount(scope: AccountGlobalScope): number | null
  function scopeCount(scope: AccountGlobalScope): number | null {
    if (scope === 'selected') return selectedIds.value.length
    if (scope === 'channel') return resolveAuthoritativeChannelCount()
    if (scope === 'all') return resolveAllCount()
    return accountListTotal.value
  }

  function filterParams(includeSource = true) {
    return {
      keyword: keyword.value || undefined,
      status: (statusFilter.value || 'all') as 'all' | 'normal' | 'limited' | 'abnormal' | 'disabled',
      group_id: groupFilter.value || 'all',
      source_type: includeSource ? (sourceFilter.value || 'all') : 'all',
    }
  }

  async function resolveTokens(scope: AccountGlobalScope): Promise<string[]> {
    if (scope === 'selected') return selectedIds.value.filter(Boolean)
    const params = scope === 'all'
      ? { keyword: '', status: 'all' as const, group_id: 'all', source_type: 'all' }
      : scope === 'channel'
        ? { source_type: sourceFilter.value || 'all' }
        : filterParams(true)
    const { tokens } = await accountsApi.fetchAccountIds(params)
    return tokens
  }

  // ── 探活刷新额度（POST /api/accounts/probe：仅渠道级 / 全池级）──────
  async function runGlobalRefresh(scope: AccountGlobalScope) {
    const hasSpecificChannel = Boolean(sourceFilter.value && sourceFilter.value !== 'all')
    let channelCount = resolveAuthoritativeChannelCount()
    if (scope !== 'all' && hasSpecificChannel && (channelCount === null || hasAdditionalFilters())) {
      channelCount = await resolveLiveChannelCount(true)
      if (channelCount === null) return
    }
    const resolved = resolveProbeExecutionScope({
      requestedScope: scope,
      sourceFilter: sourceFilter.value,
      channelLabel: channelLabel.value,
      channelCount: channelCount ?? 0,
      allCount: scopeCount('all'),
      selectedCount: selectedIds.value.length,
    })
    if (!resolved.actualCount) {
      toast.warning('没有可探活刷新的账号')
      return
    }
    const res = await confirm.ask({
      action: 'refresh',
      scope: resolved.actualScope,
      count: resolved.actualCount,
      channelLabel: resolved.actualScope === 'all' ? '全部保留渠道' : channelLabel.value,
      scopeText: resolved.scopeText,
      scopeDetail: resolved.scopeDetail,
      consequence: resolved.consequence,
      force: true,
    })
    if (!res.confirmed) return

    await refreshAccountsWithProgress(
      [],
      `探活刷新${resolved.scopeText}`,
      { skipConfirm: true, sourceHint: resolved.sourceHint },
    )
  }

  // ── 清理删除（DELETE /api/accounts：精确按所选或有效状态筛选 IDs）──
  async function runGlobalDelete(scope: AccountGlobalScope) {
    const count = scope === 'channel'
      ? await resolveLiveChannelCount(true)
      : scopeCount(scope)
    if (count === null) return
    if (!count) {
      toast.warning('没有可删除的账号')
      return
    }
    const res = await confirm.ask({
      action: 'delete',
      scope,
      count,
      channelLabel: scope === 'all' ? '全部保留渠道' : channelLabel.value,
      scopeText: scope === 'selected' ? '仅已勾选账号' : scope === 'filter' ? '当前有效状态筛选（精确匹配）' : undefined,
      scopeDetail: scopeDetailText(scope),
    })
    if (!res.confirmed) return

    let tokens: string[]
    try {
      tokens = await resolveTokens(scope)
    } catch (error) {
      setError('获取账号列表失败', error)
      return
    }
    if (!tokens.length) {
      toast.warning('没有可删除的账号')
      return
    }

    const title = `删除${scopeLabelText(scope)}账号`
    taskProgress.setLocalBusy(true, title)
    try {
      let success = 0
      const errors: string[] = []
      const batchSize = 50
      for (let index = 0; index < tokens.length; index += batchSize) {
        const batch = tokens.slice(index, index + batchSize)
        try {
          const result = await accountsApi.bulkDelete(batch)
          success += Number(result?.success_count ?? 0)
          if (Array.isArray(result?.errors)) errors.push(...result.errors.filter(Boolean))
        } catch (batchError) {
          errors.push(normalizeErrorMessage(batchError))
        }
      }
      await loadData({ silentErrorToast: true })
      if (accountsSummaryState.value.summary) {
        void statsApi.refreshAccountsSummary()
      }
      clearSelection()
      if (errors.length) {
        toast.warning(`删除完成，成功 ${success} 个，失败 ${errors.length} 个`)
      } else {
        toast.success(`已删除 ${success} 个账号`)
      }
    } finally {
      taskProgress.setLocalBusy(false)
    }
  }

  // ── 一键巡检探活（对接 POST /api/accounts/probe：仅渠道级 / 全池级）──
  async function runInspect(scope: 'filter' | 'channel' | 'all') {
    const hasSpecificChannel = Boolean(sourceFilter.value && sourceFilter.value !== 'all')
    let channelCount = resolveAuthoritativeChannelCount()
    if (scope !== 'all' && hasSpecificChannel && (channelCount === null || hasAdditionalFilters())) {
      channelCount = await resolveLiveChannelCount(true)
      if (channelCount === null) return
    }
    const resolved = resolveProbeExecutionScope({
      requestedScope: scope,
      sourceFilter: sourceFilter.value,
      channelLabel: channelLabel.value,
      channelCount: channelCount ?? 0,
      allCount: scopeCount('all'),
      selectedCount: selectedIds.value.length,
    })
    if (!resolved.actualCount) {
      toast.warning('没有可巡检探活的账号')
      return
    }

    const res = await confirm.ask({
      action: 'inspect',
      scope: resolved.actualScope,
      count: resolved.actualCount,
      channelLabel: resolved.actualScope === 'all' ? '全部保留渠道' : channelLabel.value,
      scopeText: resolved.scopeText,
      scopeDetail: resolved.scopeDetail,
      consequence: resolved.consequence,
      force: true,
    })
    if (!res.confirmed) return

    taskProgress.setLocalBusy(true, `巡检探活${resolved.scopeText}`)
    try {
      const probeResult = await accountsApi.probeChannel(resolved.sourceHint)
      await loadData({ silentErrorToast: true })
      if (accountsSummaryState.value.summary) {
        void statsApi.refreshAccountsSummary()
      }
      const ok = Number(probeResult.probed?.ok || 0)
      const exhausted = Number(probeResult.probed?.exhausted || 0)
      const invalid = Number(probeResult.probed?.invalid || 0)
      const unreachable = Number(probeResult.probed?.unreachable || 0)
      const refreshed = Number(probeResult.pool_refreshed || 0)
      inspectSummary.value = {
        scopeText: resolved.scopeText,
        total: refreshed + (probeResult.pool_refresh_errors?.length || 0),
        processed: refreshed,
        ok,
        removed_invalid: 0,
        removed_quota_exhausted: 0,
        marked_invalid: invalid,
        marked_rate_limited: exhausted,
        refresh_failed: unreachable + (probeResult.pool_refresh_errors?.length || 0),
        errors: probeResult.pool_refresh_errors || [],
      }
      showInspectSummary.value = true
      toast.success(`巡检探活完成：已刷新 ${refreshed} 个账号`)
    } catch (error) {
      setError('巡检探活失败', error)
    } finally {
      taskProgress.setLocalBusy(false)
    }
  }

  function openInspectSummaryFromTask() {
    if (inspectSummary.value) {
      showInspectSummary.value = true
    }
  }

  async function requestStopInspect() {
    return
  }

  function closeInspectSummary() {
    showInspectSummary.value = false
  }

  // ── 批量重置（selected）─────────────────────────────────────────
  async function runResetSelected() {
    const ids = selectedIds.value.filter(Boolean)
    if (!ids.length) {
      toast.warning('请先选择账号')
      return
    }
    taskProgress.setLocalBusy(true, '批量重置账号状态')
    try {
      const result = await accountsApi.bulkReset(ids)
      await loadData({ silentErrorToast: true })
      clearSelection()
      if (result.errors?.length) {
        toast.warning(`重置完成，成功 ${result.success_count} 个，失败 ${result.errors.length} 个`)
      } else {
        toast.success(`已重置 ${result.success_count || ids.length} 个账号状态`)
      }
    } catch (error) {
      setError('批量重置失败', error)
    } finally {
      taskProgress.setLocalBusy(false)
    }
  }

  function scopeLabelText(scope: AccountGlobalScope): string {
    switch (scope) {
      case 'selected': return '已勾选'
      case 'filter': return '当前筛选'
      case 'channel': return '当前渠道'
      case 'all': return '全部渠道'
      default: return String(scope)
    }
  }

  return {
    confirm,
    channelLabel,
    scopeCount,
    inspectSummary,
    showInspectSummary,
    inspectStopRequested,
    closeInspectSummary,
    openInspectSummaryFromTask,
    runGlobalRefresh,
    runGlobalDelete,
    runInspect,
    requestStopInspect,
    runResetSelected,
  }
}

export type { AccountGlobalAction }

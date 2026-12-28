import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { accountsApi } from '@/api/accounts'
import type { Account, AccountListParams } from '@/api/accounts'
import { statsApi, useAccountsSummaryState } from '@/api/stats'
import {
  createLatestRequestGuard,
  isRequestCanceledError,
  useListRouteState,
  type UseListRouteStateReturn,
} from '@/composables/useListRouteState'
import { usePagedList } from '@/composables/usePagedList'
import { useToast } from '@/composables/useToast'
import { onForcedSessionCleanup } from '@/composables/useUnsavedGuard'
import {
  buildChannelTabOptions,
  channelShortName,
  getChannel,
  listChannels,
  resolveAccountChannelId,
  useChannelRegistry,
} from '@/config/channels'
import { preferenceKeys } from '@/lib/preferences'
import type { AccountsStatusFilter, ChannelFilterValue } from '@/router/query'
import { type AccountStatusFilter } from './viewUtils'
import {
  ACCOUNT_PAGE_SIZE_OPTIONS,
  DEFAULT_PAGE_SIZE,
  type SetErrorFn,
} from './accountPageShared'

export type UseAccountListQueryOptions = {
  setError: SetErrorFn
  pruneSelection?: (ids: string[]) => void
  clearSelection?: () => void
}

export type AccountChannelFilter = ChannelFilterValue

function firstStringValue(value: string | number | string[] | null | undefined): string {
  if (Array.isArray(value)) return String(value[0] ?? '').trim()
  return String(value ?? '').trim()
}

function normalizeChannelFilter(value: string | number | string[] | null | undefined): ChannelFilterValue {
  const lower = firstStringValue(value).toLowerCase()
  if (lower === 'chatgpt' || lower === 'vivify' || lower === 'igly') return lower
  return 'all'
}

function normalizeStatusFilter(value: string | string[] | null | undefined): AccountsStatusFilter {
  const lower = firstStringValue(value).toLowerCase()
  if (lower === 'normal' || lower === 'limited' || lower === 'abnormal' || lower === 'disabled') {
    return lower
  }
  return 'all'
}

/**
 * 账号列表：路由受控筛选、分页、防竞态加载与越界回正。
 */
export function useAccountListQuery(options: UseAccountListQueryOptions) {
  const { setError } = options
  const toast = useToast()
  const route = useRoute()
  const router = useRouter()

  const loading = ref(false)
  /** 页内内存筛选（不写入 URL，历史回放时复位） */
  const keyword = ref('')
  const groupFilter = ref('all')
  /** URL 同步筛选（单一真源为已确认路由快照） */
  const statusFilter = ref<AccountStatusFilter>('all')
  /** 渠道 Tab：all | chatgpt | vivify | igly */
  const sourceFilter = ref<AccountChannelFilter>('all')
  const channelCounts = ref<Record<string, number>>({})
  const {
    page: currentPage,
    pageSize,
    pageCount,
    totalCount: accountListTotal,
    pageSizeOptions,
    resetToFirst,
  } = usePagedList({
    defaultPageSize: DEFAULT_PAGE_SIZE,
    pageSizeOptions: ACCOUNT_PAGE_SIZE_OPTIONS,
    preferenceKey: preferenceKeys.accountsPageSize,
    mode: 'page',
    routeControlled: true,
  })
  const accounts = ref<Account[]>([])
  const accountAllTotal = ref(0)
  const hasLoadedAllTotal = ref(false)

  const requestGuard = createLatestRequestGuard()
  let listReloadTimer: number | undefined

  const filteredAccounts = computed(() => accounts.value)
  const pagedAccounts = computed(() => accounts.value)

  const statusFilterOptions = [
    { label: '全部状态', value: 'all' },
    { label: '正常', value: 'normal' },
    { label: '限流', value: 'limited' },
    { label: '异常', value: 'abnormal' },
    { label: '禁用', value: 'disabled' },
  ] as const

  const channelRegistry = useChannelRegistry()
  const accountsSummaryState = useAccountsSummaryState()

  function hasAdditionalFilters(): boolean {
    return (
      statusFilter.value !== 'all'
      || groupFilter.value !== 'all'
      || Boolean(keyword.value.trim())
    )
  }

  let summaryWarmupRequested = false
  function ensureFilteredChannelSummaryLoaded() {
    const ch = sourceFilter.value
    if (!ch || ch === 'all') return
    if (!hasAdditionalFilters()) return
    const summary = accountsSummaryState.value.summary
    if (typeof summary?.by_channel?.[ch]?.total === 'number') return
    if (accountsSummaryState.value.loading || summaryWarmupRequested) return
    summaryWarmupRequested = true
    void statsApi.refreshAccountsSummary().finally(() => {
      summaryWarmupRequested = false
    })
  }

  const channelTabOptions = computed(() => {
    void channelRegistry.value
    const counts: Record<string, number> = {}
    for (const channel of listChannels()) {
      if (typeof channel.account_count === 'number') {
        counts[channel.id] = channel.account_count
      }
    }
    for (const [key, val] of Object.entries(channelCounts.value)) {
      if (typeof val === 'number' && Number.isFinite(val)) {
        counts[key] = val
      }
    }
    const summary = accountsSummaryState.value.summary
    if (summary) {
      counts.all = summary.total
      for (const [channelId, chSum] of Object.entries(summary.by_channel || {})) {
        if (typeof chSum?.total === 'number' && Number.isFinite(chSum.total)) {
          counts[channelId] = chSum.total
        }
      }
    }
    const unfiltered = !hasAdditionalFilters()
    if (hasLoadedAllTotal.value) {
      counts.all = accountAllTotal.value
    } else if (accountAllTotal.value > 0) {
      counts.all = accountAllTotal.value
    } else if (unfiltered && sourceFilter.value === 'all') {
      counts.all = accountListTotal.value
    }
    if (unfiltered && sourceFilter.value && sourceFilter.value !== 'all' && channelCounts.value[sourceFilter.value] !== undefined) {
      counts[sourceFilter.value] = channelCounts.value[sourceFilter.value]
    }
    const tabs = buildChannelTabOptions(counts)
    // 深链访问某保留渠道时，即使 /api/channels 尚未回传或渠道未启用，也不得复位 sourceFilter
    if (sourceFilter.value !== 'all' && !tabs.some((tab) => tab.value === sourceFilter.value)) {
      const descriptor = getChannel(sourceFilter.value)
      if (descriptor) {
        tabs.push({
          label: channelShortName(descriptor),
          value: descriptor.id,
          count: counts[descriptor.id],
        })
      }
    }
    return tabs
  })

  const sourceFilterOptions = computed(() =>
    channelTabOptions.value.map((item) => ({ label: item.label, value: item.value })),
  )

  function cancelScheduledReload() {
    if (listReloadTimer !== undefined) {
      window.clearTimeout(listReloadTimer)
      listReloadTimer = undefined
    }
  }

  function cancelPendingRequests() {
    cancelScheduledReload()
    requestGuard.cancel()
    loading.value = false
  }

  function accountListParams(): AccountListParams {
    return {
      page: currentPage.value,
      page_size: pageSize.value,
      keyword: keyword.value.trim(),
      status: statusFilter.value,
      group_id: groupFilter.value,
      source_type: sourceFilter.value,
    }
  }

  function estimateChannelCountsFromPage(rows: Account[], allTotal: number, listTotal: number, filter: string) {
    const next = { ...channelCounts.value }
    // 仅在无任何状态/分组/关键字附加筛选时，才允许使用 listTotal 推算或更新渠道总数；
    // 存在附加筛选时严禁用筛选子集 listTotal 覆盖 channelCounts[filter]。
    const unfiltered = !hasAdditionalFilters()
    if (filter === 'all') {
      if (Number.isFinite(allTotal) && allTotal >= 0) {
        next.all = allTotal
      } else if (unfiltered) {
        next.all = listTotal
      }
      if (unfiltered) {
        const local: Record<string, number> = {}
        for (const row of rows) {
          const channelId = resolveAccountChannelId(row.source_type, row.channel_id)
          if (channelId !== 'unknown') {
            local[channelId] = (local[channelId] || 0) + 1
          }
        }
        for (const channel of listChannels()) {
          if (local[channel.id] != null) {
            next[channel.id] = Math.max(next[channel.id] || 0, local[channel.id])
          }
        }
      }
    } else if (filter) {
      if (unfiltered) {
        next[filter] = listTotal
      }
      if (Number.isFinite(allTotal) && allTotal >= 0) next.all = allTotal
    }
    channelCounts.value = next
  }

  function applyChannelCounts(counts: Record<string, number> | undefined | null) {
    if (!counts || typeof counts !== 'object') return
    channelCounts.value = { ...channelCounts.value, ...counts }
  }

  let routeState!: UseListRouteStateReturn<'accounts'>

  async function loadData(loadOptions?: { silentErrorToast?: boolean; clearOnError?: boolean }) {
    cancelScheduledReload()
    const handle = requestGuard.begin()
    loading.value = true
    try {
      const res = await accountsApi.list(accountListParams(), { signal: handle.signal })
      if (!handle.isCurrent()) return
      const nextAccounts = (res.accounts || []).map((item) => ({
        ...item,
        lanes: Array.isArray(item.lanes) ? item.lanes : [],
        model_ids: {
          fast: item.model_ids?.fast || '',
          thinking: item.model_ids?.thinking || '',
          pro: item.model_ids?.pro || '',
        },
      }))
      const nextTotal = Number(res.total ?? nextAccounts.length ?? 0)
      const nextAllTotal = Number(res.all_total ?? 0)

      const reconcile = await routeState.reconcileTotal(nextTotal, {
        serverReturnedPage: nextTotal === 0 ? 1 : undefined,
      })
      if (!handle.isCurrent()) return
      if (reconcile.corrected) {
        currentPage.value = reconcile.targetPage
        if (reconcile.needsRefetch) {
          await loadData(loadOptions)
          return
        }
        if (reconcile.exhaustedRetry && nextTotal > 0) {
          toast.info('账号列表在加载期间持续变化，已定位至最新有效页，请点击刷新获取内容')
        }
      }

      accountListTotal.value = nextTotal
      accountAllTotal.value = nextAllTotal
      hasLoadedAllTotal.value = true
      accounts.value = nextAccounts
      estimateChannelCountsFromPage(
        nextAccounts,
        nextAllTotal,
        nextTotal,
        sourceFilter.value,
      )
      options.pruneSelection?.(accounts.value.map((item) => item.id))
    } catch (error) {
      if (!handle.isCurrent() || handle.signal.aborted || isRequestCanceledError(error)) {
        return
      }
      if (loadOptions?.clearOnError) {
        accounts.value = []
        accountListTotal.value = 0
      }
      setError('加载失败', error, !loadOptions?.silentErrorToast)
    } finally {
      if (handle.isCurrent()) {
        loading.value = false
      }
    }
  }

  routeState = useListRouteState({
    policy: 'accounts',
    route,
    router,
    preferenceKey: preferenceKeys.accountsPageSize,
    onChange: async (nextState, meta) => {
      cancelScheduledReload()
      if (meta.source === 'pop') {
        keyword.value = ''
        groupFilter.value = 'all'
      }
      if (meta.source !== 'init') {
        options.clearSelection?.()
      }
      sourceFilter.value = nextState.channel
      statusFilter.value = nextState.status
      currentPage.value = nextState.page
      pageSize.value = nextState.pageSize
      await loadData({
        silentErrorToast: true,
        clearOnError: meta.filtersChanged || meta.pageChanged || meta.pageSizeChanged,
      })
    },
  })

  function setSourceFilter(value: AccountChannelFilter | string | number | string[]) {
    const next = normalizeChannelFilter(value)
    if (sourceFilter.value === next) return
    void routeState.setFilters({ channel: next })
  }

  function setStatusFilter(value: AccountStatusFilter | string | string[]) {
    const next = normalizeStatusFilter(value)
    if (statusFilter.value === next) return
    void routeState.setFilters({ status: next })
  }

  function setKeyword(value: string) {
    const next = String(value ?? '').trim()
    if (keyword.value === next) return
    keyword.value = next
    options.clearSelection?.()
    cancelScheduledReload()
    listReloadTimer = window.setTimeout(() => {
      listReloadTimer = undefined
      if (currentPage.value > 1) {
        void routeState.setPage(1)
        return
      }
      void loadData({ silentErrorToast: true })
    }, 200)
  }

  function setGroupFilter(value: string | string[]) {
    const next = firstStringValue(value) || 'all'
    if (groupFilter.value === next) return
    groupFilter.value = next
    options.clearSelection?.()
    cancelScheduledReload()
    if (currentPage.value > 1) {
      void routeState.setPage(1)
      return
    }
    void loadData({ silentErrorToast: true })
  }

  function setPage(nextPage: number) {
    void routeState.setPage(nextPage)
  }

  function setPageSize(nextSize: number) {
    void routeState.setPageSize(nextSize)
  }

  watch(
    [sourceFilter, statusFilter, groupFilter, keyword],
    () => {
      ensureFilteredChannelSummaryLoaded()
    },
    { immediate: true },
  )

  const removeForcedCleanup = onForcedSessionCleanup(() => {
    cancelPendingRequests()
    summaryWarmupRequested = false
    channelCounts.value = {}
    hasLoadedAllTotal.value = false
  })

  onBeforeUnmount(() => {
    removeForcedCleanup()
    cancelPendingRequests()
  })

  return {
    loading,
    keyword,
    statusFilter,
    groupFilter,
    sourceFilter,
    channelCounts,
    statusFilterOptions,
    sourceFilterOptions,
    channelTabOptions,
    accounts,
    accountListTotal,
    accountAllTotal,
    hasLoadedAllTotal,
    currentPage,
    pageSize,
    pageSizeOptions,
    pageCount,
    filteredAccounts,
    pagedAccounts,
    resetToFirst,
    accountListParams,
    loadData,
    applyChannelCounts,
    setSourceFilter,
    setStatusFilter,
    setKeyword,
    setGroupFilter,
    setPage,
    setPageSize,
  }
}

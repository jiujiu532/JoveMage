import { computed, onActivated, onMounted, reactive, ref } from 'vue'
import { accountsApi, normalizeAccountBackendStatus } from '@/api/accounts'
import { statsApi, useAccountsSummaryState } from '@/api/stats'
import { parseProxyReference, serializeProxyReference } from '@/api/proxy'
import type { Account } from '@/api/accounts'
import { useClipboard } from '@/composables/useClipboard'
import { useConfirmDialog } from '@/composables/useConfirmDialog'
import { useMediaQuery } from '@/composables/useMediaQuery'
import { useSelectionSet } from '@/composables/useSelectionSet'
import { useToast } from '@/composables/useToast'
import { MQ } from '@/lib/breakpoints'
import {
  getStringPreference,
  preferenceKeys,
  setStringPreference,
} from '@/lib/preferences'
import { resolveAccountChannelId } from '@/config/channels'
import { accountCooldownSummary, accountCreditsText, accountQuotaText, statusCategory } from './viewUtils'
import {
  ACCOUNT_SOURCE_TYPE_OPTIONS,
  createDefaultForm,
  isCookieCredentialSource,
  normalizeErrorMessage,
  normalizeQuota,
  type AccountProxyMode,
} from './accountPageShared'
import { useAccountListQuery } from './useAccountListQuery'
import { useAccountGroups } from './useAccountGroups'
import { useAccountBulkActions } from './useAccountBulkActions'
import { useAccountImport, type AccountImportMode } from './useAccountImport'
import { useAccountGlobalActions } from './useAccountGlobalActions'
import { useAccountTaskProgress } from './useAccountTaskProgress'

export type AccountsViewMode = 'cards' | 'compact' | 'single' | 'double'
export type { AccountImportMode }

export function normalizeAccountsViewMode(value: string | null | undefined): AccountsViewMode {
  const raw = String(value || '').trim().toLowerCase()
  if (raw === 'list') return 'compact'
  if (raw === 'cards' || raw === 'compact' || raw === 'single' || raw === 'double') return raw
  return 'compact'
}

export function useAccountsPage() {
  const toast = useToast()
  const { copy } = useClipboard()
  const confirmDialog = useConfirmDialog()

  function setError(prefix: string, error: unknown, notify = true) {
    const message = normalizeErrorMessage(error)
    if (notify) toast.error(`${prefix}: ${message}`)
  }

  let pruneSelectionRef: ((ids: string[]) => void) | undefined
  let clearSelectionRef: (() => void) | undefined
  const list = useAccountListQuery({
    setError,
    pruneSelection: (ids) => pruneSelectionRef?.(ids),
    clearSelection: () => clearSelectionRef?.(),
  })
  const {
    loading,
    keyword,
    statusFilter,
    groupFilter,
    sourceFilter,
    statusFilterOptions,
    sourceFilterOptions: sourceFilterOptionList,
    channelTabOptions,
    channelCounts,
    applyChannelCounts,
    setSourceFilter,
    setStatusFilter,
    setKeyword,
    setGroupFilter,
    setPage,
    setPageSize,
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
    loadData,
  } = list

  const groups = useAccountGroups({
    setError,
    loadData,
    groupFilter,
  })
  const {
    accountGroups,
    proxyGroups,
    accountGroupsLoading,
    showAccountGroupsModal,
    accountGroupSaving,
    editingAccountGroupId,
    selectedBindGroupId,
    accountGroupProxyMode,
    selectedAccountGroupProxyGroupId,
    accountGroupCustomProxyInput,
    accountGroupForm,
    groupFilterOptions,
    accountGroupOptions,
    accountGroupProxyOptions,
    bindAccountGroupOptions,
    accountGroupProxyPreview,
    applyAccountGroupsPayload,
    loadAccountGroups,
    resetAccountGroupForm,
    openAccountGroupsModal,
    closeAccountGroupsModal,
    editAccountGroup,
    saveAccountGroup,
    deleteAccountGroup,
    setAccountGroupProxyMode,
    selectAccountGroupProxyGroup,
    setAccountGroupCustomProxyInput,
  } = groups

  const {
    selected: selectedIds,
    selectedCount,
    allVisibleSelected,
    isSelected,
    toggle: toggleSelect,
    toggleAllVisible: toggleSelectAllVisible,
    clear: clearSelection,
    prune: pruneSelection,
  } = useSelectionSet<string>({
    getVisibleIds: () => pagedAccounts.value
      .filter((item) => !item.is_demo)
      .map((item) => item.id),
  })
  pruneSelectionRef = pruneSelection
  clearSelectionRef = clearSelection

  const taskProgress = useAccountTaskProgress({
    loadData,
    clearSelection,
    setError,
  })

  const bulk = useAccountBulkActions({
    setError,
    loadData,
    accounts,
    selectedIds,
    clearSelection,
    taskProgress,
  })
  const {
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
  } = bulk

  const globalActions = useAccountGlobalActions({
    setError,
    loadData,
    keyword,
    statusFilter,
    groupFilter,
    sourceFilter,
    channelCounts,
    accountListTotal,
    accountAllTotal,
    hasLoadedAllTotal,
    selectedIds,
    clearSelection,
    openBulkProgress,
    refreshProgress,
    batchBusy,
    batchActionLabel,
    bulkStopRequested,
    refreshAccountsWithProgress,
    taskProgress,
  })

  const accountImport = useAccountImport({
    setError,
    loadData,
    openLocalProgress: taskProgress.openLocalProgress,
    updateLocalProgress: taskProgress.updateLocalProgress,
    localStopRequested: taskProgress.localStopRequested,
  })
  const {
    importBusy,
    showImportModal,
    importMode,
    importModeOptions,
    importModeSections,
    chatgptImportLine,
    chatgptLineOptions,
    credentialFieldMode,
    credentialFieldModeOptions,
    manualTokenText,
    sessionJsonText,
    vivifyCredentialText,
    iglyCredentialText,
    setImportMode,
    openImportModal,
    closeImportModal,
    importManualTokenText,
    importTokenTextFile,
    importSessionJson,
    importLocalCPAFiles,
    importVivifyCredentialText,
    importVivifyCredentialFile,
    importIglyCredentialText,
    importIglyCredentialFile,
  } = accountImport

  const saving = ref(false)
  const showModal = ref(false)
  const editingId = ref<string | null>(null)
  const editingBackendId = ref<string | null>(null)
  const editingAccount = ref<Account | null>(null)
  const viewMode = ref<AccountsViewMode>('compact')
  const isTabletDown = useMediaQuery(MQ.tabletDown)
  const effectiveViewMode = computed<AccountsViewMode>(() => {
    if (isTabletDown.value && viewMode.value === 'compact') return 'cards'
    return viewMode.value
  })
  const refreshingAccountId = ref('')
  const resettingAccountId = ref('')
  const clearingCooldownAccountId = ref('')
  const proxyMode = ref<AccountProxyMode>('global')
  const selectedProxyGroupId = ref('')
  const customProxyInput = ref('')
  const form = reactive(createDefaultForm())
  const isCookieForm = computed(() => isCookieCredentialSource(form.source_type))
  const formChannelId = computed(() => resolveAccountChannelId(form.source_type))
  const editingCreditsSummaryText = ref('')
  const accountStatusOptions = [
    { label: '正常', value: '正常' },
    { label: '限流', value: '限流' },
    { label: '异常', value: '异常' },
    { label: '禁用', value: '禁用' },
  ] as const
  const accountSourceTypeOptions = ACCOUNT_SOURCE_TYPE_OPTIONS
  const sourceFilterOptions = sourceFilterOptionList

  let hasActivatedOnce = false

  const abnormalAccountIds = computed(() => (
    accounts.value
      .filter((item) => statusCategory(item) === 'abnormal')
      .map((item) => item.id)
  ))
  const abnormalAccountCount = computed(() => abnormalAccountIds.value.length)

  const accountProxyModeOptions = [
    { label: '使用默认代理', value: 'global' },
    { label: '强制直连', value: 'direct' },
    { label: '代理组（多节点）', value: 'group' },
    { label: '自定义代理', value: 'custom' },
  ] as const

  const proxyGroupOptions = computed(() => {
    const rows = proxyGroups.value.map((group) => ({
      label: `${group.enabled === false ? '停用 · ' : ''}${group.name || group.id}${Array.isArray(group.nodes) ? ` · ${group.nodes.length} 个节点` : ''}`,
      value: group.id,
    }))
    const selectedId = selectedProxyGroupId.value
    if (selectedId && !rows.some((item) => item.value === selectedId)) {
      rows.unshift({ label: `未知代理组 · ${selectedId}`, value: selectedId })
    }
    return [
      { label: '选择代理组', value: '' },
      ...rows,
    ]
  })

  const accountProxyPreview = computed(() => {
    const reference = parseProxyReference(form.proxy)
    if (reference.mode === 'global') return '使用默认代理'
    if (reference.mode === 'direct') return '强制直连'
    if (reference.mode === 'profile') {
      return `历史兼容引用：profile:${reference.value || '-'}`
    }
    if (reference.mode === 'group') {
      const group = proxyGroups.value.find((item) => item.id === reference.value)
      return `代理组：${group?.name || reference.value}`
    }
    return reference.value
  })

  async function copyAccountToken(item: Account) {
    const isCookie = isCookieCredentialSource(item.source_type, item.channel_id)
    const rawCandidates: Array<{ label: string; value: unknown }> = isCookie
      ? [
          { label: 'Session Token', value: item.session_token },
          { label: 'Cookie', value: item.cookie },
          { label: 'Access Token', value: item.access_token },
          { label: '账号标识', value: item.backend_id },
        ]
      : [
          { label: 'Access Token', value: item.access_token },
          { label: 'Refresh Token', value: item.refresh_token },
          { label: 'Session Token', value: item.session_token },
          { label: 'Cookie', value: item.cookie },
          { label: '账号标识', value: item.backend_id },
        ]
    const matched = rawCandidates.find((entry) => {
      const value = String(entry.value || '').trim()
      return Boolean(value) && value !== '[REDACTED]' && !value.includes('[REDACTED]')
    })
    if (!matched) {
      toast.warning('当前账号没有可复制的凭据')
      return
    }

    await copy(String(matched.value).trim(), {
      success: `${matched.label} 已复制`,
      error: '复制失败',
    })
  }

  function resetForm() {
    editingId.value = null
    editingBackendId.value = null
    editingAccount.value = null
    Object.assign(form, createDefaultForm())
    editingCreditsSummaryText.value = ''
    syncProxyControlsFromValue(form.proxy)
  }

  function syncProxyControlsFromValue(value: unknown) {
    const reference = parseProxyReference(value)
    customProxyInput.value = ''
    selectedProxyGroupId.value = ''
    proxyMode.value = reference.mode === 'profile' ? 'custom' : reference.mode
    if (reference.mode === 'profile') {
      customProxyInput.value = String(value || '').trim()
      return
    }
    if (reference.mode === 'group') {
      selectedProxyGroupId.value = reference.value
      return
    }
    if (reference.mode === 'custom') {
      customProxyInput.value = reference.value
    }
  }

  function setProxyMode(mode: string) {
    const nextMode = ['global', 'direct', 'group', 'custom'].includes(mode)
      ? mode as AccountProxyMode
      : 'global'
    proxyMode.value = nextMode
    if (nextMode === 'global') {
      form.proxy = serializeProxyReference('global')
    } else if (nextMode === 'direct') {
      form.proxy = serializeProxyReference('direct')
    } else if (nextMode === 'group') {
      form.proxy = serializeProxyReference('group', selectedProxyGroupId.value)
    } else {
      form.proxy = serializeProxyReference('custom', customProxyInput.value)
    }
  }

  function selectProxyGroup(groupId: string) {
    selectedProxyGroupId.value = groupId.trim()
    proxyMode.value = 'group'
    form.proxy = serializeProxyReference('group', selectedProxyGroupId.value)
  }

  function setCustomProxyInput(value: string) {
    customProxyInput.value = value.trim()
    proxyMode.value = 'custom'
    form.proxy = serializeProxyReference('custom', customProxyInput.value)
  }

  function setViewMode(mode: AccountsViewMode | string) {
    const next = normalizeAccountsViewMode(mode)
    viewMode.value = next
    setStringPreference(preferenceKeys.accountsViewMode, next)
  }

  function openCreateModal(options?: { source_type?: string }) {
    resetForm()
    const sourceType = String(options?.source_type || '').trim().toLowerCase()
    if (sourceType) {
      form.source_type = sourceType
      if (isCookieCredentialSource(sourceType)) {
        form.type = sourceType
      } else if (sourceType === 'codex') {
        form.type = 'plus'
      }
    } else if (sourceFilter.value === 'vivify' || sourceFilter.value === 'igly') {
      form.source_type = sourceFilter.value
      form.type = sourceFilter.value
    }
    void loadAccountGroups({ silentErrorToast: true })
    showModal.value = true
  }

  function openEditModal(item: Account) {
    editingId.value = item.id
    editingBackendId.value = item.backend_id || null
    editingAccount.value = item
    form.id = item.id
    // 编辑模式下四类凭据替换输入框均默认留空（保持原凭据不变）；已存凭据通过上方凭据面板查看/复制
    form.access_token = ''
    form.refresh_token = ''
    form.session_token = ''
    form.cookie = ''
    const src = item.source_type || item.channel_id || 'web'
    form.source_type = src
    form.type = item.type || (isCookieCredentialSource(src, item.channel_id) ? src : 'free')
    form.group_id = item.group_id || ''
    form.proxy = item.proxy || ''
    form.quota = item.image_quota_unknown ? '' : String(item.quota ?? '')
    form.status = normalizeAccountBackendStatus(item.backend_status, item.enabled ? '正常' : '禁用')
    editingCreditsSummaryText.value = isCookieCredentialSource(src, item.channel_id)
      ? [accountQuotaText(item), accountCreditsText(item)].filter(Boolean).join(' · ')
      : ''
    syncProxyControlsFromValue(form.proxy)
    void loadAccountGroups({ silentErrorToast: true })
    showModal.value = true
  }

  function closeModal() {
    showModal.value = false
    resetForm()
  }

  async function saveAccount() {
    const sourceType = form.source_type.trim() || 'web'
    const isCookie = isCookieCredentialSource(sourceType)
    const isEditing = Boolean(editingId.value)

    if (isCookie) {
      if (!isEditing && !form.session_token.trim() && !form.cookie.trim() && !form.access_token.trim()) {
        toast.warning('请填写 Session Token 或 Cookie（二选一）')
        return
      }
    } else if (!isEditing && !form.access_token.trim()) {
      toast.warning('Access Token 不能为空')
      return
    }

    saving.value = true
    const accountIdForNotice = editingId.value || form.id || ''

    try {
      const payloadId = editingId.value || form.id || undefined
      await accountsApi.upsert({
        id: payloadId,
        backend_id: editingBackendId.value || undefined,
        access_token: form.access_token.trim() || undefined,
        refresh_token: form.refresh_token.trim() || undefined,
        session_token: form.session_token.trim() || undefined,
        cookie: form.cookie.trim() || undefined,
        type: form.type.trim() || (isCookie ? sourceType : 'free'),
        source_type: sourceType,
        group_id: form.group_id.trim(),
        proxy: form.proxy.trim(),
        quota: normalizeQuota(form.quota),
        backend_status: form.status,
        enabled: form.status !== '禁用',
      })
      toast.success(isEditing ? `账号 ${accountIdForNotice} 已更新` : '账号已添加')
      closeModal()
      await loadData({ silentErrorToast: true })
      if (useAccountsSummaryState().value.summary) {
        void statsApi.refreshAccountsSummary()
      }
    } catch (error) {
      setError('保存失败', error)
    } finally {
      saving.value = false
    }
  }

  async function toggleEnabled(item: Account) {
    const nextEnabled = !item.enabled
    const confirmed = await confirmDialog.ask({
      title: nextEnabled ? '确认启用账号' : '确认禁用账号',
      message: `即将${nextEnabled ? '启用' : '禁用'}账号 ${item.id}。这会影响该账号是否参与后续请求分配，是否继续？`,
      confirmText: nextEnabled ? '启用' : '禁用',
      cancelText: '取消',
    })
    if (!confirmed) return

    try {
      if (item.enabled) {
        await accountsApi.disable(item.id)
      } else {
        await accountsApi.enable(item.id)
      }
      toast.success(`账号 ${item.id} 已${item.enabled ? '禁用' : '启用'}`)
      await loadData({ silentErrorToast: true })
      if (useAccountsSummaryState().value.summary) {
        void statsApi.refreshAccountsSummary()
      }
    } catch (error) {
      setError('切换状态失败', error)
    }
  }

  /**
   * 触发单账号授权/会话续期（对接 POST /api/accounts/refresh）
   */
  async function refreshToken(accountId: string) {
    const target = accounts.value.find((item) => item.id === accountId)
    const sourceLabel = target?.source_type || target?.channel_id || '-'
    const confirmed = await confirmDialog.ask({
      title: '刷新账号授权凭据',
      message: `即将对账号 ${accountId}（来源 ${sourceLabel}）执行单飞授权/会话续期（POST /api/accounts/refresh），是否继续？`,
      confirmText: '开始刷新',
      cancelText: '取消',
    })
    if (!confirmed) return

    refreshingAccountId.value = accountId
    try {
      const res = await accountsApi.refreshToken(accountId, target?.source_type || target?.channel_id)
      const first = res.results?.[0]
      if (res.updated > 0) {
        toast.success(`账号 ${accountId} 授权凭据已续期更新`)
      } else if (res.invalidated > 0) {
        toast.warning(`账号 ${accountId} 续期失败并标记失效${first?.reason ? `：${first.reason}` : ''}`)
      } else if (res.temporary_error > 0) {
        toast.warning(`账号 ${accountId} 续期遇到临时错误${first?.reason ? `：${first.reason}` : ''}`)
      } else {
        toast.info(`账号 ${accountId} 已检查（状态：${first?.outcome || 'skipped'}${first?.reason ? ` · ${first.reason}` : ''}）`)
      }
      await loadData({ silentErrorToast: true })
    } catch (error) {
      toast.error(`刷新授权失败：${normalizeErrorMessage(error)}`)
      await loadData({ silentErrorToast: true })
    } finally {
      refreshingAccountId.value = ''
    }
  }

  async function resetAccountState(accountId: string) {
    const confirmed = await confirmDialog.ask({
      title: '重置账号状态',
      message: `是否重置账号 ${accountId} 的异常/限流状态与冷却？`,
      confirmText: '确认重置',
      cancelText: '取消',
    })
    if (!confirmed) return

    resettingAccountId.value = accountId
    try {
      await accountsApi.resetAccountState(accountId)
      toast.success(`账号 ${accountId} 已重置`)
      await loadData({ silentErrorToast: true })
    } catch (error) {
      toast.error(`账号 ${accountId} 重置失败：${normalizeErrorMessage(error)}`)
      await loadData({ silentErrorToast: true })
    } finally {
      resettingAccountId.value = ''
    }
  }

  async function clearAccountCooldown(accountId: string) {
    const target = accounts.value.find((item) => item.id === accountId)
      || (editingAccount.value?.id === accountId ? editingAccount.value : undefined)
    const detail = target ? accountCooldownSummary(target) : ''
    const confirmed = await confirmDialog.ask({
      title: '解除账号冷却',
      message: `确认解除账号 ${accountId} 的冷却与待验证暂停状态吗？${detail ? `\n\n当前状态：${detail}` : ''}\n\n解除后该账号将重新参与请求调度。`,
      confirmText: '确认解除',
      cancelText: '取消',
    })
    if (!confirmed) return

    const targetBackendId = target?.backend_id
      || (editingAccount.value?.id === accountId ? (editingBackendId.value || editingAccount.value.backend_id) : undefined)
      || ''
    const requestAccountId = targetBackendId || accountId

    clearingCooldownAccountId.value = accountId
    try {
      const response = await accountsApi.clearAccountCooldown(requestAccountId)
      toast.success(`账号 ${accountId} 冷却已解除`)
      await loadData({ silentErrorToast: true })
      const currentEditing = editingAccount.value
      const matchesEditing = Boolean(
        currentEditing && (
          currentEditing.id === accountId
          || (Boolean(targetBackendId) && currentEditing.backend_id === targetBackendId)
          || (Boolean(response.account_id) && currentEditing.backend_id === response.account_id)
        ),
      )
      if (currentEditing && matchesEditing) {
        const refreshedFromList = accounts.value.find((item) => (
          item.id === currentEditing.id
          || item.id === accountId
          || (Boolean(targetBackendId) && item.backend_id === targetBackendId)
          || (Boolean(response.account_id) && item.backend_id === response.account_id)
        )) || null
        const refreshedFromResponse = response.account
          ? {
              ...response.account,
              id: currentEditing.id,
              backend_id: response.account.backend_id || currentEditing.backend_id || response.account_id || undefined,
            }
          : null
        const refreshed = refreshedFromList || refreshedFromResponse
        if (refreshed) {
          editingAccount.value = refreshed
          if (refreshed.backend_id) {
            editingBackendId.value = refreshed.backend_id
          }
          form.status = normalizeAccountBackendStatus(refreshed.backend_status, refreshed.enabled ? '正常' : '禁用')
        } else {
          // 列表处于 status=limited 筛选导致账号离开当前页且接口未返 item 时，原地清理弹窗与表单冷却状态
          const wasLimited = (
            currentEditing.backend_status === '限流'
            || currentEditing.status === 'cooling'
            || String(currentEditing.status || '') === 'limited'
            || statusCategory(currentEditing) === 'limited'
          )
          const nextEditing: Account = {
            ...currentEditing,
            image_cooldown_until: undefined,
            upload_cooldown_until: undefined,
            verification_required: false,
            verification_reason: undefined,
            restore_at: 0,
          }
          if (wasLimited) {
            nextEditing.backend_status = '正常'
            nextEditing.status = 'ready'
            if (nextEditing.status_reason_code === 'image_quota_exhausted') {
              nextEditing.status_reason_code = ''
            }
            if (nextEditing.last_error_kind === 'quota_exhausted') {
              nextEditing.last_error_kind = ''
            }
            if (nextEditing.status_reason) {
              nextEditing.status_reason = ''
            }
            if (nextEditing.quota_summary?.image) {
              nextEditing.quota_summary = {
                ...nextEditing.quota_summary,
                image: {
                  ...nextEditing.quota_summary.image,
                  limited: false,
                },
              }
            }
          }
          editingAccount.value = nextEditing
          if (wasLimited || form.status === '限流') {
            form.status = normalizeAccountBackendStatus(nextEditing.backend_status, nextEditing.enabled ? '正常' : '禁用')
          }
        }
      }
    } catch (error) {
      toast.error(`账号 ${accountId} 解除冷却失败：${normalizeErrorMessage(error)}`)
      await loadData({ silentErrorToast: true })
    } finally {
      clearingCooldownAccountId.value = ''
    }
  }

  async function removeAccount(accountId: string) {
    const confirmed = await confirmDialog.ask({
      title: '删除账号',
      message: `确认删除账号 ${accountId} 吗？此操作不可恢复。`,
      confirmText: '确认删除',
      cancelText: '取消',
    })
    if (!confirmed) return

    try {
      await accountsApi.delete(accountId)
      toast.success(`账号 ${accountId} 已删除`)
      await loadData({ silentErrorToast: true })
      if (useAccountsSummaryState().value.summary) {
        void statsApi.refreshAccountsSummary()
      }
    } catch (error) {
      setError('删除失败', error)
    }
  }

  async function bindSelectedAccountsToGroup() {
    const targetIds = selectedIds.value.filter(Boolean)
    if (!targetIds.length) {
      toast.warning('请先选择账号')
      return
    }
    const nextGroupId = selectedBindGroupId.value === '__ungrouped__' ? '' : selectedBindGroupId.value.trim()
    if (selectedBindGroupId.value !== '__ungrouped__' && !nextGroupId) {
      toast.warning('请先选择要绑定的账号组')
      return
    }
    const groupName = nextGroupId
      ? accountGroups.value.find((group) => group.id === nextGroupId)?.name || nextGroupId
      : '未分组'
    const confirmed = await confirmDialog.ask({
      title: '批量绑定账号组',
      message: `确认把选中的 ${targetIds.length} 个账号绑定到 ${groupName} 吗？`,
      confirmText: '确认绑定',
      cancelText: '取消',
    })
    if (!confirmed) return

    openBulkProgress('批量绑定账号组', targetIds.length, 'mutation')
    taskProgress.setLocalBusy(true, '批量绑定账号组')
    try {
      const result = await accountsApi.bindGroup(targetIds, nextGroupId)
      toast.success(`已绑定 ${result.updated || 0} 个账号`)
      applyAccountGroupsPayload({ groups: result.groups, proxy_groups: proxyGroups.value })
      clearSelection()
      await loadData({ silentErrorToast: true })
    } catch (error) {
      setError('批量绑定账号组失败', error)
    } finally {
      taskProgress.setLocalBusy(false)
    }
  }

  async function runBulkActionGuarded(action: string) {
    if (action === 'reset') {
      await globalActions.runResetSelected()
      return
    }
    await runBulkAction(action as 'refresh' | 'enable' | 'disable' | 'delete')
  }

  onMounted(() => {
    viewMode.value = normalizeAccountsViewMode(getStringPreference(preferenceKeys.accountsViewMode))
    // 账号列表主查询由 useListRouteState 首次同步单一路径驱动，账号组独立加载避免阻塞或重复查询
    void loadAccountGroups({ silentErrorToast: true })
  })

  onActivated(() => {
    if (!hasActivatedOnce) {
      hasActivatedOnce = true
      return
    }
    if (showModal.value || showImportModal.value || showAccountGroupsModal.value) return
    if (saving.value || batchBusy.value || importBusy.value || accountGroupsLoading.value || accountGroupSaving.value) return
    void loadData({ silentErrorToast: true })
    void loadAccountGroups({ silentErrorToast: true })
  })

  return {
    loading,
    saving,
    showModal,
    keyword,
    statusFilter,
    groupFilter,
    sourceFilter,
    statusFilterOptions,
    sourceFilterOptions,
    channelTabOptions,
    applyChannelCounts,
    setSourceFilter,
    setStatusFilter,
    setKeyword,
    setGroupFilter,
    setPage,
    setPageSize,
    groupFilterOptions,
    editingId,
    editingBackendId,
    editingAccount,
    accounts,
    accountListTotal,
    accountAllTotal,
    selectedIds,
    selectedCount,
    abnormalAccountCount,
    allVisibleSelected,
    currentPage,
    pageSize,
    pageSizeOptions,
    pageCount,
    batchBusy,
    batchActionLabel,
    viewMode,
    effectiveViewMode,
    refreshingAccountId,
    resettingAccountId,
    clearingCooldownAccountId,
    importBusy,
    showImportModal,
    importMode,
    importModeOptions,
    importModeSections,
    chatgptImportLine,
    chatgptLineOptions,
    credentialFieldMode,
    credentialFieldModeOptions,
    manualTokenText,
    sessionJsonText,
    vivifyCredentialText,
    iglyCredentialText,
    accountGroups,
    proxyGroups,
    accountGroupsLoading,
    showAccountGroupsModal,
    accountGroupSaving,
    editingAccountGroupId,
    accountGroupForm,
    accountGroupOptions,
    accountGroupProxyOptions,
    bindAccountGroupOptions,
    selectedBindGroupId,
    proxyMode,
    accountGroupProxyMode,
    accountProxyModeOptions,
    proxyGroupOptions,
    selectedProxyGroupId,
    customProxyInput,
    selectedAccountGroupProxyGroupId,
    accountGroupCustomProxyInput,
    accountProxyPreview,
    accountGroupProxyPreview,
    showRefreshProgress,
    refreshProgressTitle,
    refreshProgress,
    refreshProgressKind,
    refreshProgressPercent,
    refreshProgressMetricLabel,
    refreshProgressMetricValue,
    refreshProgressStatusText,
    canStopRefreshProgress,
    bulkStopRequested,
    accountStatusOptions,
    accountSourceTypeOptions,
    isCookieForm,
    formChannelId,
    editingCreditsSummaryText,
    form,
    filteredAccounts,
    pagedAccounts,
    setViewMode,
    isSelected,
    toggleSelect,
    clearSelection,
    toggleSelectAllVisible,
    setImportMode,
    openImportModal,
    closeImportModal,
    loadAccountGroups,
    openAccountGroupsModal,
    closeAccountGroupsModal,
    resetAccountGroupForm,
    editAccountGroup,
    saveAccountGroup,
    deleteAccountGroup,
    setProxyMode,
    selectProxyGroup,
    setCustomProxyInput,
    setAccountGroupProxyMode,
    selectAccountGroupProxyGroup,
    setAccountGroupCustomProxyInput,
    importManualTokenText,
    importTokenTextFile,
    importSessionJson,
    importLocalCPAFiles,
    importVivifyCredentialText,
    importVivifyCredentialFile,
    importIglyCredentialText,
    importIglyCredentialFile,
    refreshAllAccounts,
    refreshSelectedAccounts,
    requestStopRefreshProgress,
    closeRefreshProgress,
    loadData,
    copyAccountToken,
    openCreateModal,
    openEditModal,
    closeModal,
    saveAccount,
    toggleEnabled,
    refreshToken,
    resetAccountState,
    clearAccountCooldown,
    removeAccount,
    runBulkAction: runBulkActionGuarded,
    bindSelectedAccountsToGroup,
    globalActions,
    taskProgress,
  }
}

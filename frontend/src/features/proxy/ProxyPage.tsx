import * as React from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Plus } from 'lucide-react'
import { toast } from 'sonner'
import type {
  ProxyGroupDeleteResult,
  ProxyGroupRecord,
  ProxyGroupSaveInput,
  ProxyGroupSaveResult,
  ProxyGroupsListSnapshot,
  ProxyProfileDeleteResult,
  ProxyProfileRecord,
  ProxyProfileSaveInput,
  ProxyProfileSaveResult,
  ProxyProfilesListSnapshot,
  ProxySettingsSnapshot,
  ProxySettingsUpdateInput,
  ProxySettingsUpdateResult,
  ProxyTestInput,
  ProxyTestResult,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useUnsavedGuard } from '@/hooks/useUnsavedGuard'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { SegmentedControl } from '@/components/ui/segmented-control'
import {
  EgressSettingsSection,
  type EgressSettingsSectionHandle,
} from './EgressSettingsSection'
import {
  ProxyGroupEditorModal,
  type ProxyGroupEditorModalHandle,
  type ProxyGroupEditorSession,
} from './ProxyGroupEditorModal'
import {
  ProxyGroupsSection,
  type ProxyDomainNotice,
} from './ProxyGroupsSection'
import {
  ProxyProfileEditorModal,
  type ProxyProfileEditorModalHandle,
  type ProxyProfileEditorSession,
} from './ProxyProfileEditorModal'
import { ProxyProfilesSection } from './ProxyProfilesSection'
import {
  classifyProxyError,
  createProxyIdempotencyKey,
  restoreProxyFocus,
} from './proxyHelpers'

interface DeleteGroupConfirmState {
  group: ProxyGroupRecord
  frozenGeneration: number
  triggerEl: HTMLElement | null
}

interface DeleteProfileConfirmState {
  profile: ProxyProfileRecord
  frozenGeneration: number
  triggerEl: HTMLElement | null
}

type ProxyListTab = 'groups' | 'profiles'

function ProxyWorkspace({
  sessionEpoch,
  authenticated,
}: {
  sessionEpoch: number
  authenticated: boolean
}) {
  const { auth, dataSource } = useConsoleServices()
  const queryClient = useQueryClient()

  const canWriteSettings =
    typeof dataSource.updateProxySettings === 'function'
  const canWriteGroups =
    typeof dataSource.saveProxyGroup === 'function' &&
    typeof dataSource.deleteProxyGroup === 'function'
  const canWriteProfiles =
    typeof dataSource.saveProxyProfile === 'function' &&
    typeof dataSource.deleteProxyProfile === 'function'
  const testProxyConnectivityFn = dataSource.testProxyConnectivity
  const handleTestProxyConnectivity = React.useMemo(
    () =>
      typeof testProxyConnectivityFn === 'function'
        ? (input: ProxyTestInput, signal?: AbortSignal): Promise<ProxyTestResult> =>
            testProxyConnectivityFn(input, signal)
        : undefined,
    [testProxyConnectivityFn],
  )

  // -------------------------------------------------------------------------
  // 5 路严格分域查询（均按 sessionEpoch 隔离；aggregate 与 runtime 仅作只读展示）
  // -------------------------------------------------------------------------
  const settingsQuery = useQuery({
    queryKey: ['proxy-settings', sessionEpoch],
    queryFn: ({ signal }) => {
      if (!dataSource.getProxySettings) {
        return Promise.reject(new Error('当前数据源未提供代理出口设置读取接口'))
      }
      return dataSource.getProxySettings(signal)
    },
    enabled: authenticated && typeof dataSource.getProxySettings === 'function',
    staleTime: 10_000,
    retry: false,
    refetchOnWindowFocus: false,
  })

  const groupsQuery = useQuery({
    queryKey: ['proxy-groups', sessionEpoch],
    queryFn: ({ signal }) => {
      if (!dataSource.listProxyGroups) {
        return Promise.reject(new Error('当前数据源未提供代理组列表接口'))
      }
      return dataSource.listProxyGroups(signal)
    },
    enabled: authenticated && typeof dataSource.listProxyGroups === 'function',
    staleTime: 10_000,
    retry: false,
    refetchOnWindowFocus: false,
  })

  const profilesQuery = useQuery({
    queryKey: ['proxy-profiles', sessionEpoch],
    queryFn: ({ signal }) => {
      if (!dataSource.listProxyProfiles) {
        return Promise.reject(new Error('当前数据源未提供命名代理配置列表接口'))
      }
      return dataSource.listProxyProfiles(signal)
    },
    enabled:
      authenticated && typeof dataSource.listProxyProfiles === 'function',
    staleTime: 10_000,
    retry: false,
    refetchOnWindowFocus: false,
  })

  const aggregateQuery = useQuery({
    queryKey: ['proxy-aggregate', sessionEpoch],
    queryFn: ({ signal }) => {
      if (!dataSource.getProxyAggregate) {
        return Promise.reject(new Error('当前数据源未提供代理聚合接口'))
      }
      return dataSource.getProxyAggregate(signal)
    },
    enabled:
      authenticated && typeof dataSource.getProxyAggregate === 'function',
    staleTime: 10_000,
    retry: false,
    refetchOnWindowFocus: false,
  })

  const runtimeQuery = useQuery({
    queryKey: ['proxy-runtime', sessionEpoch],
    queryFn: ({ signal }) => {
      if (!dataSource.getProxyRuntime) {
        return Promise.reject(new Error('当前数据源未提供代理运行态接口'))
      }
      return dataSource.getProxyRuntime(signal)
    },
    enabled: authenticated && typeof dataSource.getProxyRuntime === 'function',
    staleTime: 10_000,
    retry: false,
    refetchOnWindowFocus: false,
  })

  const groups = groupsQuery.data?.groups ?? []
  const groupsGeneration = groupsQuery.data?.generation ?? null
  const profiles = profilesQuery.data?.profiles ?? []
  const profilesGeneration = profilesQuery.data?.generation ?? null

  // -------------------------------------------------------------------------
  // 编辑器模态框、删除确认与写状态管理
  // -------------------------------------------------------------------------
  const egressRef = React.useRef<EgressSettingsSectionHandle | null>(null)
  const groupModalRef = React.useRef<ProxyGroupEditorModalHandle | null>(null)
  const profileModalRef = React.useRef<ProxyProfileEditorModalHandle | null>(
    null,
  )

  const [egressDirty, setEgressDirty] = React.useState(false)
  const [egressSaving, setEgressSaving] = React.useState(false)
  const [activeListTab, setActiveListTab] =
    React.useState<ProxyListTab>('groups')

  const [groupEditorSession, setGroupEditorSession] =
    React.useState<ProxyGroupEditorSession | null>(null)
  const [groupEditorReturnFocus, setGroupEditorReturnFocus] =
    React.useState<HTMLElement | null>(null)
  const [groupModalDirty, setGroupModalDirty] = React.useState(false)
  const [groupModalSaving, setGroupModalSaving] = React.useState(false)

  const [profileEditorSession, setProfileEditorSession] =
    React.useState<ProxyProfileEditorSession | null>(null)
  const [profileEditorReturnFocus, setProfileEditorReturnFocus] =
    React.useState<HTMLElement | null>(null)
  const [profileModalDirty, setProfileModalDirty] = React.useState(false)
  const [profileModalSaving, setProfileModalSaving] = React.useState(false)

  const [deleteGroupConfirm, setDeleteGroupConfirm] =
    React.useState<DeleteGroupConfirmState | null>(null)
  const [deleteProfileConfirm, setDeleteProfileConfirm] =
    React.useState<DeleteProfileConfirmState | null>(null)

  const [togglingGroupId, setTogglingGroupId] = React.useState<string | null>(
    null,
  )
  const [deletingGroupId, setDeletingGroupId] = React.useState<string | null>(
    null,
  )
  const [groupNotice, setGroupNotice] =
    React.useState<ProxyDomainNotice | null>(null)
  const [groupActionLocked, setGroupActionLocked] = React.useState(false)

  const [togglingProfileId, setTogglingProfileId] = React.useState<
    string | null
  >(null)
  const [deletingProfileId, setDeletingProfileId] = React.useState<
    string | null
  >(null)
  const [profileNotice, setProfileNotice] =
    React.useState<ProxyDomainNotice | null>(null)
  const [profileActionLocked, setProfileActionLocked] = React.useState(false)

  const editorSeqRef = React.useRef(0)
  const groupOpSeqRef = React.useRef(0)
  const profileOpSeqRef = React.useRef(0)
  const groupRowBusyRef = React.useRef(false)
  const profileRowBusyRef = React.useRef(false)
  const mountedRef = React.useRef(true)
  const epochRef = React.useRef(sessionEpoch)

  React.useLayoutEffect(() => {
    epochRef.current = sessionEpoch
  })

  React.useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const anyWriteInFlight =
    egressSaving ||
    groupModalSaving ||
    profileModalSaving ||
    togglingGroupId !== null ||
    deletingGroupId !== null ||
    togglingProfileId !== null ||
    deletingProfileId !== null

  const clearAllSensitiveAndCloseModals = React.useCallback(() => {
    egressRef.current?.clearSensitiveInputs()
    groupModalRef.current?.clearSensitiveInputs()
    profileModalRef.current?.clearSensitiveInputs()
    setGroupEditorSession(null)
    setGroupModalDirty(false)
    setGroupModalSaving(false)
    setProfileEditorSession(null)
    setProfileModalDirty(false)
    setProfileModalSaving(false)
    setDeleteGroupConfirm(null)
    setDeleteProfileConfirm(null)
  }, [])

  const discardAllDrafts = React.useCallback(() => {
    egressRef.current?.resetDraft()
    clearAllSensitiveAndCloseModals()
    setEgressDirty(false)
  }, [clearAllSensitiveAndCloseModals])

  // -------------------------------------------------------------------------
  // 统一离页与草稿守卫（路由离开、历史回退、抽屉关闭、强制登出、pagehide & BFCache）
  // -------------------------------------------------------------------------
  const guard = useUnsavedGuard({
    active:
      egressDirty ||
      groupModalDirty ||
      profileModalDirty ||
      anyWriteInFlight,
    bypass: !authenticated,
    shouldBypass: () => !auth.getSession().authenticated,
    onDiscard: discardAllDrafts,
    onForcedBypass: discardAllDrafts,
    onPageHide: () => {
      // 页面隐藏时立即清除已输入的含口令代理地址并关闭编辑弹窗
      clearAllSensitiveAndCloseModals()
    },
    onBFCacheRestore: () => {
      clearAllSensitiveAndCloseModals()
      void auth.recheckSession()
    },
    dialog: {
      title: '离开当前代理编辑？',
      description:
        '当前存在未保存的代理配置草稿或正在提交的写操作，继续操作将放弃未保存更改。',
      confirmLabel: '放弃并继续',
      cancelLabel: '继续编辑',
      confirmVariant: 'destructive',
    },
  })

  // -------------------------------------------------------------------------
  // 刷新辅助方法（均不覆盖未保存草稿与打开中的编辑器冻结基线）
  // -------------------------------------------------------------------------
  const reloadSettingsFresh =
    React.useCallback(async (): Promise<ProxySettingsSnapshot | null> => {
      if (!dataSource.getProxySettings) return null
      const latest = await dataSource.getProxySettings()
      if (mountedRef.current && epochRef.current === sessionEpoch) {
        queryClient.setQueryData(['proxy-settings', sessionEpoch], latest)
      }
      return latest
    }, [dataSource, queryClient, sessionEpoch])

  const reloadGroupsFresh =
    React.useCallback(async (): Promise<ProxyGroupsListSnapshot | null> => {
      if (!dataSource.listProxyGroups) return null
      const latest = await dataSource.listProxyGroups()
      if (mountedRef.current && epochRef.current === sessionEpoch) {
        queryClient.setQueryData(['proxy-groups', sessionEpoch], latest)
      }
      return latest
    }, [dataSource, queryClient, sessionEpoch])

  const reloadProfilesFresh =
    React.useCallback(async (): Promise<ProxyProfilesListSnapshot | null> => {
      if (!dataSource.listProxyProfiles) return null
      const latest = await dataSource.listProxyProfiles()
      if (mountedRef.current && epochRef.current === sessionEpoch) {
        queryClient.setQueryData(['proxy-profiles', sessionEpoch], latest)
      }
      return latest
    }, [dataSource, queryClient, sessionEpoch])

  const refreshAllReadViews = React.useCallback(async () => {
    setGroupActionLocked(false)
    setProfileActionLocked(false)
    await Promise.allSettled([
      settingsQuery.refetch(),
      groupsQuery.refetch(),
      profilesQuery.refetch(),
      aggregateQuery.refetch(),
      runtimeQuery.refetch(),
    ])
  }, [
    settingsQuery,
    groupsQuery,
    profilesQuery,
    aggregateQuery,
    runtimeQuery,
  ])

  const syncAfterProxyGroupMutation = React.useCallback(
    async (
      result?: Pick<
        ProxyGroupSaveResult | ProxyGroupDeleteResult,
        'groups' | 'profiles' | 'generation'
      >,
    ) => {
      if (result && mountedRef.current && epochRef.current === sessionEpoch) {
        queryClient.setQueryData<ProxyGroupsListSnapshot>(
          ['proxy-groups', sessionEpoch],
          {
            groups: result.groups,
            generation: result.generation,
          },
        )
        queryClient.setQueryData<ProxyProfilesListSnapshot>(
          ['proxy-profiles', sessionEpoch],
          {
            profiles: result.profiles,
            generation: result.generation,
          },
        )
      }
      // 同步刷新代理域列表、只读聚合/运行态以及 F2 账号分组代理候选，绝不干扰 Layer 1 未保存草稿
      await Promise.allSettled([
        queryClient.invalidateQueries({
          queryKey: ['proxy-groups', sessionEpoch],
        }),
        queryClient.invalidateQueries({
          queryKey: ['proxy-profiles', sessionEpoch],
        }),
        queryClient.invalidateQueries({
          queryKey: ['proxy-aggregate', sessionEpoch],
        }),
        queryClient.invalidateQueries({
          queryKey: ['proxy-runtime', sessionEpoch],
        }),
        queryClient.invalidateQueries({
          queryKey: ['account-groups-catalog'],
        }),
      ])
    },
    [queryClient, sessionEpoch],
  )

  const syncAfterProxyProfileMutation = React.useCallback(
    async (
      result?: Pick<
        ProxyProfileSaveResult | ProxyProfileDeleteResult,
        'profiles' | 'groups' | 'generation'
      >,
    ) => {
      if (result && mountedRef.current && epochRef.current === sessionEpoch) {
        queryClient.setQueryData<ProxyProfilesListSnapshot>(
          ['proxy-profiles', sessionEpoch],
          {
            profiles: result.profiles,
            generation: result.generation,
          },
        )
        queryClient.setQueryData<ProxyGroupsListSnapshot>(
          ['proxy-groups', sessionEpoch],
          {
            groups: result.groups,
            generation: result.generation,
          },
        )
      }
      await Promise.allSettled([
        queryClient.invalidateQueries({
          queryKey: ['proxy-profiles', sessionEpoch],
        }),
        queryClient.invalidateQueries({
          queryKey: ['proxy-groups', sessionEpoch],
        }),
        queryClient.invalidateQueries({
          queryKey: ['proxy-aggregate', sessionEpoch],
        }),
        queryClient.invalidateQueries({
          queryKey: ['proxy-runtime', sessionEpoch],
        }),
      ])
    },
    [queryClient, sessionEpoch],
  )

  // -------------------------------------------------------------------------
  // Layer 1: Settings 域写操作适配器
  // -------------------------------------------------------------------------
  const handleSubmitSettings = React.useCallback(
    async (
      input: ProxySettingsUpdateInput,
    ): Promise<ProxySettingsUpdateResult> => {
      if (!dataSource.updateProxySettings) {
        throw new Error('当前数据源不支持保存代理出口设置')
      }
      return dataSource.updateProxySettings(input)
    },
    [dataSource],
  )

  const handleAfterSettingsSaved = React.useCallback(
    async (
      readBack: ProxySettingsSnapshot | null,
      _writeResult: ProxySettingsUpdateResult,
    ) => {
      if (readBack && mountedRef.current && epochRef.current === sessionEpoch) {
        queryClient.setQueryData(['proxy-settings', sessionEpoch], readBack)
      }
      await Promise.allSettled([
        queryClient.invalidateQueries({
          queryKey: ['proxy-aggregate', sessionEpoch],
        }),
        queryClient.invalidateQueries({
          queryKey: ['proxy-runtime', sessionEpoch],
        }),
      ])
    },
    [queryClient, sessionEpoch],
  )

  // -------------------------------------------------------------------------
  // Layer 2: Proxy Groups 操作（新建 / 编辑 / 整组启停 / 删除）
  // -------------------------------------------------------------------------
  const handleOpenCreateGroup = (triggerEl: HTMLElement | null) => {
    if (!canWriteGroups || !isValidGeneration(groupsGeneration)) return
    setGroupNotice(null)
    setGroupEditorReturnFocus(triggerEl)
    setGroupModalDirty(false)
    setGroupEditorSession({
      mode: 'create',
      baseGroup: null,
      frozenGeneration: groupsGeneration,
      openSeq: ++editorSeqRef.current,
    })
  }

  const handleOpenEditGroup = (
    group: ProxyGroupRecord,
    triggerEl: HTMLElement | null,
  ) => {
    if (!canWriteGroups || !isValidGeneration(groupsGeneration)) return
    setGroupNotice(null)
    setGroupEditorReturnFocus(triggerEl)
    setGroupModalDirty(false)
    // 冻结当前快照的代理组副本与 proxy 域版本，后台刷新绝不覆写
    const frozenClone: ProxyGroupRecord = {
      ...group,
      nodes: group.nodes.map((node) => ({ ...node })),
    }
    setGroupEditorSession({
      mode: 'edit',
      baseGroup: frozenClone,
      frozenGeneration: groupsGeneration,
      openSeq: ++editorSeqRef.current,
    })
  }

  const handleCloseGroupEditorForce = React.useCallback(() => {
    groupModalRef.current?.clearSensitiveInputs()
    setGroupEditorSession(null)
    setGroupModalDirty(false)
    setGroupModalSaving(false)
  }, [])

  const handleRequestCloseGroupEditor = React.useCallback(() => {
    if (groupModalSaving) return
    if (!groupModalDirty) {
      handleCloseGroupEditorForce()
      return
    }
    guard.requestGuardedAction(handleCloseGroupEditorForce, {
      title: '放弃未保存的代理组修改？',
      description: '当前代理组草稿尚未保存，关闭弹窗将丢失已编辑内容。',
      confirmLabel: '放弃并关闭',
      cancelLabel: '继续编辑',
      confirmVariant: 'destructive',
    })
  }, [
    groupModalSaving,
    groupModalDirty,
    guard,
    handleCloseGroupEditorForce,
  ])

  const handleSaveProxyGroup = React.useCallback(
    async (input: ProxyGroupSaveInput): Promise<ProxyGroupSaveResult> => {
      if (!dataSource.saveProxyGroup) {
        throw new Error('当前数据源不支持保存代理组')
      }
      return dataSource.saveProxyGroup(input)
    },
    [dataSource],
  )

  const handleQuickToggleGroup = async (group: ProxyGroupRecord) => {
    if (
      !canWriteGroups ||
      !dataSource.saveProxyGroup ||
      !isValidGeneration(groupsGeneration) ||
      groupRowBusyRef.current ||
      groupActionLocked
    ) {
      return
    }

    const opSeq = ++groupOpSeqRef.current
    const startEpoch = epochRef.current
    const frozenGen = groupsGeneration
    const nextEnabled = !group.enabled
    const idempotencyKey = createProxyIdempotencyKey('group-toggle')

    groupRowBusyRef.current = true
    setTogglingGroupId(group.id)
    setGroupNotice(null)

    try {
      // 严格完整组保存：保留稳定 ID、策略、轮换间隔、备注及所有节点的 ID/URL/并发/启停/备注
      const result = await dataSource.saveProxyGroup({
        id: group.id,
        name: group.name,
        strategy: group.strategy,
        rotationIntervalMinutes: group.rotationIntervalMinutes,
        enabled: nextEnabled,
        notes: group.notes,
        nodes: group.nodes.map((node) => ({
          id: node.id,
          name: node.name,
          url: node.url,
          enabled: node.enabled,
          imageConcurrencyLimit: node.imageConcurrencyLimit,
          notes: node.notes,
        })),
        createOnly: false,
        expectedGeneration: frozenGen,
        idempotencyKey,
      })

      if (
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== groupOpSeqRef.current
      ) {
        return
      }

      await syncAfterProxyGroupMutation(result)
      if (result.degraded) {
        toast.warning(
          `代理组「${group.name}」已${nextEnabled ? '启用' : '停用'}，但备份文件写入降级`,
        )
      } else {
        toast.success(
          `代理组「${group.name}」已${nextEnabled ? '启用' : '停用'}`,
        )
      }
    } catch (error) {
      if (
        isAbortError(error) ||
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== groupOpSeqRef.current
      ) {
        return
      }

      const classified = classifyProxyError(
        error,
        `${nextEnabled ? '启用' : '停用'}代理组失败，请稍后重试。`,
      )

      if (classified.kind === 'outcome_unknown') {
        setGroupActionLocked(true)
        setGroupNotice({
          tone: 'error',
          message: classified.message,
          actionLabel: '刷新并核对',
          onAction: () => void refreshAllReadViews(),
        })
        toast.error('启停操作结果未知，已锁定重复操作，请刷新核对')
        return
      }

      if (classified.kind === 'generation_conflict') {
        await reloadGroupsFresh().catch(() => null)
        if (!mountedRef.current || epochRef.current !== startEpoch) return
        setGroupNotice({
          tone: 'warning',
          message: `代理组列表版本冲突（原 v${frozenGen}），已为您刷新最新列表，请核对后再操作（未静默覆盖）。`,
        })
        toast.warning('代理组版本冲突（409），已刷新最新列表')
        return
      }

      setGroupNotice({
        tone: 'error',
        message: classified.message,
      })
      toast.error(classified.message)
    } finally {
      if (mountedRef.current && opSeq === groupOpSeqRef.current) {
        groupRowBusyRef.current = false
        setTogglingGroupId(null)
      }
    }
  }

  const handleRequestDeleteGroup = (
    group: ProxyGroupRecord,
    triggerEl: HTMLElement | null,
  ) => {
    if (
      !canWriteGroups ||
      !isValidGeneration(groupsGeneration) ||
      groupRowBusyRef.current ||
      groupActionLocked
    ) {
      return
    }
    setGroupNotice(null)
    setDeleteGroupConfirm({
      group,
      frozenGeneration: groupsGeneration,
      triggerEl,
    })
  }

  const handleConfirmDeleteGroup = async () => {
    const target = deleteGroupConfirm
    if (
      !target ||
      !dataSource.deleteProxyGroup ||
      groupRowBusyRef.current ||
      groupActionLocked
    ) {
      return
    }

    const opSeq = ++groupOpSeqRef.current
    const startEpoch = epochRef.current
    const idempotencyKey = createProxyIdempotencyKey('group-delete')

    groupRowBusyRef.current = true
    setDeletingGroupId(target.group.id)
    setGroupNotice(null)

    try {
      const result = await dataSource.deleteProxyGroup(target.group.id, {
        expectedGeneration: target.frozenGeneration,
        idempotencyKey,
      })

      if (
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== groupOpSeqRef.current
      ) {
        return
      }

      setDeleteGroupConfirm(null)
      await syncAfterProxyGroupMutation(result)
      if (result.degraded) {
        toast.warning(
          `代理组「${target.group.name}」已删除，但备份文件写入降级`,
        )
      } else {
        toast.success(`代理组「${target.group.name}」已删除`)
      }
      restoreProxyFocus(target.triggerEl)
    } catch (error) {
      if (
        isAbortError(error) ||
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== groupOpSeqRef.current
      ) {
        return
      }

      setDeleteGroupConfirm(null)
      const classified = classifyProxyError(
        error,
        '删除代理组失败，原条目已保留，请检查后重试。',
      )

      if (classified.kind === 'outcome_unknown') {
        setGroupActionLocked(true)
        setGroupNotice({
          tone: 'error',
          message: classified.message,
          actionLabel: '刷新并核对',
          onAction: () => void refreshAllReadViews(),
        })
        toast.error('删除结果未知，已锁定重复操作，请刷新核对')
        return
      }

      if (classified.kind === 'reference_conflict') {
        // 引用保护拒绝：严禁移除行、严禁自动解绑或回落直连
        setGroupNotice({
          tone: 'warning',
          message: `无法删除代理组「${target.group.name}」：${classified.message}`,
        })
        toast.warning('代理组仍被引用，已拒绝删除，请先解除引用')
        return
      }

      if (classified.kind === 'not_found') {
        await syncAfterProxyGroupMutation()
        if (!mountedRef.current || epochRef.current !== startEpoch) return
        setGroupNotice({
          tone: 'info',
          message: `代理组「${target.group.name}」在服务端已不存在（404），已为您刷新最新列表。`,
        })
        toast.info('目标代理组已不存在，已刷新列表')
        return
      }

      if (classified.kind === 'reference_check_failed' || classified.kind === 'unavailable') {
        // 503 引用检查失败或存储不可用：保留行原样，绝不乐观删除
        setGroupNotice({
          tone: 'error',
          message: classified.message,
        })
        toast.error(classified.message)
        return
      }

      if (classified.kind === 'generation_conflict') {
        await reloadGroupsFresh().catch(() => null)
        if (!mountedRef.current || epochRef.current !== startEpoch) return
        setGroupNotice({
          tone: 'warning',
          message: `删除代理组时版本冲突（原 v${target.frozenGeneration}），已刷新最新列表，请核对后再操作。`,
        })
        toast.warning('删除发生版本冲突（409），已刷新最新列表')
        return
      }

      setGroupNotice({
        tone: 'error',
        message: classified.message,
      })
      toast.error(classified.message)
    } finally {
      if (mountedRef.current && opSeq === groupOpSeqRef.current) {
        groupRowBusyRef.current = false
        setDeletingGroupId(null)
      }
    }
  }

  // -------------------------------------------------------------------------
  // Layer 3: Named Proxy Profiles 操作（新建 / 编辑 / 启停 / 删除）
  // -------------------------------------------------------------------------
  const handleOpenCreateProfile = (triggerEl: HTMLElement | null) => {
    if (!canWriteProfiles || !isValidGeneration(profilesGeneration)) return
    setProfileNotice(null)
    setProfileEditorReturnFocus(triggerEl)
    setProfileModalDirty(false)
    setProfileEditorSession({
      mode: 'create',
      baseProfile: null,
      frozenGeneration: profilesGeneration,
      openSeq: ++editorSeqRef.current,
    })
  }

  const handleOpenEditProfile = (
    profile: ProxyProfileRecord,
    triggerEl: HTMLElement | null,
  ) => {
    if (!canWriteProfiles || !isValidGeneration(profilesGeneration)) return
    setProfileNotice(null)
    setProfileEditorReturnFocus(triggerEl)
    setProfileModalDirty(false)
    setProfileEditorSession({
      mode: 'edit',
      baseProfile: { ...profile },
      frozenGeneration: profilesGeneration,
      openSeq: ++editorSeqRef.current,
    })
  }

  const handleCloseProfileEditorForce = React.useCallback(() => {
    profileModalRef.current?.clearSensitiveInputs()
    setProfileEditorSession(null)
    setProfileModalDirty(false)
    setProfileModalSaving(false)
  }, [])

  const handleRequestCloseProfileEditor = React.useCallback(() => {
    if (profileModalSaving) return
    if (!profileModalDirty) {
      handleCloseProfileEditorForce()
      return
    }
    guard.requestGuardedAction(handleCloseProfileEditorForce, {
      title: '放弃未保存的命名配置修改？',
      description: '当前命名代理配置草稿尚未保存，关闭弹窗将丢失已编辑内容。',
      confirmLabel: '放弃并关闭',
      cancelLabel: '继续编辑',
      confirmVariant: 'destructive',
    })
  }, [
    profileModalSaving,
    profileModalDirty,
    guard,
    handleCloseProfileEditorForce,
  ])

  const handleSaveProxyProfile = React.useCallback(
    async (input: ProxyProfileSaveInput): Promise<ProxyProfileSaveResult> => {
      if (!dataSource.saveProxyProfile) {
        throw new Error('当前数据源不支持保存命名代理配置')
      }
      return dataSource.saveProxyProfile(input)
    },
    [dataSource],
  )

  const handleQuickToggleProfile = async (profile: ProxyProfileRecord) => {
    if (
      !canWriteProfiles ||
      !dataSource.saveProxyProfile ||
      !isValidGeneration(profilesGeneration) ||
      profileRowBusyRef.current ||
      profileActionLocked
    ) {
      return
    }

    const opSeq = ++profileOpSeqRef.current
    const startEpoch = epochRef.current
    const frozenGen = profilesGeneration
    const nextEnabled = !profile.enabled
    const idempotencyKey = createProxyIdempotencyKey('profile-toggle')

    profileRowBusyRef.current = true
    setTogglingProfileId(profile.id)
    setProfileNotice(null)

    try {
      const result = await dataSource.saveProxyProfile({
        id: profile.id,
        name: profile.name,
        proxy: profile.proxy,
        noProxy: profile.noProxy,
        enabled: nextEnabled,
        notes: profile.notes,
        createOnly: false,
        expectedGeneration: frozenGen,
        idempotencyKey,
      })

      if (
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== profileOpSeqRef.current
      ) {
        return
      }

      await syncAfterProxyProfileMutation(result)
      if (result.degraded) {
        toast.warning(
          `命名配置「${profile.name}」已${nextEnabled ? '启用' : '停用'}，但备份文件写入降级`,
        )
      } else {
        toast.success(
          `命名配置「${profile.name}」已${nextEnabled ? '启用' : '停用'}`,
        )
      }
    } catch (error) {
      if (
        isAbortError(error) ||
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== profileOpSeqRef.current
      ) {
        return
      }

      const classified = classifyProxyError(
        error,
        `${nextEnabled ? '启用' : '停用'}命名代理配置失败，请稍后重试。`,
      )

      if (classified.kind === 'outcome_unknown') {
        setProfileActionLocked(true)
        setProfileNotice({
          tone: 'error',
          message: classified.message,
          actionLabel: '刷新并核对',
          onAction: () => void refreshAllReadViews(),
        })
        toast.error('启停结果未知，已锁定重复操作，请刷新核对')
        return
      }

      if (classified.kind === 'generation_conflict') {
        await reloadProfilesFresh().catch(() => null)
        if (!mountedRef.current || epochRef.current !== startEpoch) return
        setProfileNotice({
          tone: 'warning',
          message: `命名配置列表版本冲突（原 v${frozenGen}），已为您刷新最新列表，请核对后再操作。`,
        })
        toast.warning('命名配置版本冲突（409），已刷新最新列表')
        return
      }

      setProfileNotice({
        tone: 'error',
        message: classified.message,
      })
      toast.error(classified.message)
    } finally {
      if (mountedRef.current && opSeq === profileOpSeqRef.current) {
        profileRowBusyRef.current = false
        setTogglingProfileId(null)
      }
    }
  }

  const handleRequestDeleteProfile = (
    profile: ProxyProfileRecord,
    triggerEl: HTMLElement | null,
  ) => {
    if (
      !canWriteProfiles ||
      !isValidGeneration(profilesGeneration) ||
      profileRowBusyRef.current ||
      profileActionLocked
    ) {
      return
    }
    setProfileNotice(null)
    setDeleteProfileConfirm({
      profile,
      frozenGeneration: profilesGeneration,
      triggerEl,
    })
  }

  const handleConfirmDeleteProfile = async () => {
    const target = deleteProfileConfirm
    if (
      !target ||
      !dataSource.deleteProxyProfile ||
      profileRowBusyRef.current ||
      profileActionLocked
    ) {
      return
    }

    const opSeq = ++profileOpSeqRef.current
    const startEpoch = epochRef.current
    const idempotencyKey = createProxyIdempotencyKey('profile-delete')

    profileRowBusyRef.current = true
    setDeletingProfileId(target.profile.id)
    setProfileNotice(null)

    try {
      const result = await dataSource.deleteProxyProfile(target.profile.id, {
        expectedGeneration: target.frozenGeneration,
        idempotencyKey,
      })

      if (
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== profileOpSeqRef.current
      ) {
        return
      }

      setDeleteProfileConfirm(null)
      await syncAfterProxyProfileMutation(result)
      if (result.degraded) {
        toast.warning(
          `命名配置「${target.profile.name}」已删除，但备份文件写入降级`,
        )
      } else {
        toast.success(`命名配置「${target.profile.name}」已删除`)
      }
      restoreProxyFocus(target.triggerEl)
    } catch (error) {
      if (
        isAbortError(error) ||
        !mountedRef.current ||
        epochRef.current !== startEpoch ||
        opSeq !== profileOpSeqRef.current
      ) {
        return
      }

      setDeleteProfileConfirm(null)
      const classified = classifyProxyError(
        error,
        '删除命名代理配置失败，原条目已保留，请检查后重试。',
      )

      if (classified.kind === 'outcome_unknown') {
        setProfileActionLocked(true)
        setProfileNotice({
          tone: 'error',
          message: classified.message,
          actionLabel: '刷新并核对',
          onAction: () => void refreshAllReadViews(),
        })
        toast.error('删除结果未知，已锁定重复操作，请刷新核对')
        return
      }

      if (classified.kind === 'reference_conflict') {
        setProfileNotice({
          tone: 'warning',
          message: `无法删除命名配置「${target.profile.name}」：${classified.message}`,
        })
        toast.warning('命名配置仍被引用，已拒绝删除，请先解除引用')
        return
      }

      if (classified.kind === 'not_found') {
        await syncAfterProxyProfileMutation()
        if (!mountedRef.current || epochRef.current !== startEpoch) return
        setProfileNotice({
          tone: 'info',
          message: `命名配置「${target.profile.name}」在服务端已不存在（404），已为您刷新最新列表。`,
        })
        toast.info('目标命名配置已不存在，已刷新列表')
        return
      }

      if (classified.kind === 'reference_check_failed' || classified.kind === 'unavailable') {
        setProfileNotice({
          tone: 'error',
          message: classified.message,
        })
        toast.error(classified.message)
        return
      }

      if (classified.kind === 'generation_conflict') {
        await reloadProfilesFresh().catch(() => null)
        if (!mountedRef.current || epochRef.current !== startEpoch) return
        setProfileNotice({
          tone: 'warning',
          message: `删除命名配置时版本冲突（原 v${target.frozenGeneration}），已刷新最新列表，请核对后再操作。`,
        })
        toast.warning('删除发生版本冲突（409），已刷新最新列表')
        return
      }

      setProfileNotice({
        tone: 'error',
        message: classified.message,
      })
      toast.error(classified.message)
    } finally {
      if (mountedRef.current && opSeq === profileOpSeqRef.current) {
        profileRowBusyRef.current = false
        setDeletingProfileId(null)
      }
    }
  }

  const settingsErrorMessage = settingsQuery.isError
    ? classifyProxyError(
        settingsQuery.error,
        '未能读取默认/备用出口配置。',
      ).message
    : null
  const groupsErrorMessage = groupsQuery.isError
    ? classifyProxyError(groupsQuery.error, '未能读取代理组列表。').message
    : null
  const profilesErrorMessage = profilesQuery.isError
    ? classifyProxyError(profilesQuery.error, '未能读取命名代理配置列表。')
        .message
    : null

  const isAnyFetching =
    settingsQuery.isFetching ||
    groupsQuery.isFetching ||
    profilesQuery.isFetching ||
    aggregateQuery.isFetching ||
    runtimeQuery.isFetching

  const isAnyReadError =
    settingsQuery.isError ||
    groupsQuery.isError ||
    profilesQuery.isError ||
    aggregateQuery.isError ||
    runtimeQuery.isError

  const listTabOptions = React.useMemo(
    () =>
      [
        {
          value: 'groups' as const,
          label: '代理组与节点',
          count: groups.length,
        },
        {
          value: 'profiles' as const,
          label: '命名代理配置',
          count: profiles.length,
        },
      ] as const,
    [groups.length, profiles.length],
  )

  return (
    <section
      aria-label="代理管理工作区"
      className={`flex w-full min-w-0 grow shrink-0 flex-col gap-4 ${egressDirty ? 'pb-16' : ''}`}
    >
      {/* 上半部：单行紧凑默认出口策略带（含可折叠备用出口，settings 域） */}
      <EgressSettingsSection
        ref={egressRef}
        settings={settingsQuery.data}
        settingsLoading={settingsQuery.isPending}
        settingsError={settingsErrorMessage}
        groups={groups}
        profiles={profiles}
        groupsError={groupsQuery.isError}
        profilesError={profilesQuery.isError}
        groupsLoading={groupsQuery.isPending}
        profilesLoading={profilesQuery.isPending}
        runtime={runtimeQuery.data}
        aggregate={aggregateQuery.data}
        runtimeError={runtimeQuery.isError}
        aggregateError={aggregateQuery.isError}
        runtimeLoading={runtimeQuery.isPending || aggregateQuery.isPending}
        canWrite={canWriteSettings}
        sessionEpoch={sessionEpoch}
        onRetryReadSettings={reloadSettingsFresh}
        onSubmitSettings={handleSubmitSettings}
        onAfterSettingsSaved={handleAfterSettingsSaved}
        onTestConnectivity={handleTestProxyConnectivity}
        onDirtyChange={setEgressDirty}
        onSavingChange={setEgressSaving}
      />

      {/* 下半部：唯一主列表卡（2-Tab 统一承载「代理组与节点」与「命名代理配置」，proxy 域） */}
      <Card
        aria-label="代理资源列表"
        className="flex min-h-[320px] min-w-0 grow shrink-0 flex-col overflow-hidden"
      >
        <div className="flex min-h-[54px] flex-wrap items-center justify-between gap-2.5 border-b border-[var(--border)] px-5 py-2.5">
          <SegmentedControl
            ariaLabel="代理列表分类"
            value={activeListTab}
            onValueChange={setActiveListTab}
            options={listTabOptions}
          />

          <div className="flex shrink-0 items-center gap-2">
            {activeListTab === 'groups' ? (
              <Button
                variant="primary"
                size="sm"
                disabled={
                  !canWriteGroups ||
                  !isValidGeneration(groupsGeneration) ||
                  groupsQuery.isError ||
                  groupActionLocked
                }
                onClick={(event) => handleOpenCreateGroup(event.currentTarget)}
              >
                <Plus
                  className="size-3.5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>新建代理组</span>
              </Button>
            ) : (
              <Button
                variant="primary"
                size="sm"
                disabled={
                  !canWriteProfiles ||
                  !isValidGeneration(profilesGeneration) ||
                  profilesQuery.isError ||
                  profileActionLocked
                }
                onClick={(event) =>
                  handleOpenCreateProfile(event.currentTarget)
                }
              >
                <Plus
                  className="size-3.5"
                  strokeWidth={1.75}
                  aria-hidden="true"
                />
                <span>新建命名配置</span>
              </Button>
            )}

            <RefreshIconButton
              fetching={isAnyFetching}
              stale={isAnyReadError}
              label="刷新代理配置"
              disabled={!authenticated}
              onRefresh={refreshAllReadViews}
              className="h-8 w-8 border border-[var(--border)] bg-[var(--card)] hover:border-[var(--border-strong)] hover:bg-[var(--elevated)]"
            />
          </div>
        </div>

        {activeListTab === 'groups' ? (
          <ProxyGroupsSection
            groups={groups}
            generation={groupsGeneration}
            aggregate={aggregateQuery.data}
            loading={groupsQuery.isPending}
            error={groupsErrorMessage}
            canWrite={canWriteGroups}
            sessionEpoch={sessionEpoch}
            togglingGroupId={togglingGroupId}
            deletingGroupId={deletingGroupId}
            actionLocked={groupActionLocked}
            notice={groupNotice}
            onDismissNotice={() => setGroupNotice(null)}
            onRetryRead={() => groupsQuery.refetch()}
            onEditGroup={handleOpenEditGroup}
            onToggleGroup={(group) => void handleQuickToggleGroup(group)}
            onDeleteGroup={handleRequestDeleteGroup}
            onTestConnectivity={handleTestProxyConnectivity}
          />
        ) : (
          <ProxyProfilesSection
            profiles={profiles}
            generation={profilesGeneration}
            loading={profilesQuery.isPending}
            error={profilesErrorMessage}
            canWrite={canWriteProfiles}
            sessionEpoch={sessionEpoch}
            togglingProfileId={togglingProfileId}
            deletingProfileId={deletingProfileId}
            actionLocked={profileActionLocked}
            notice={profileNotice}
            onDismissNotice={() => setProfileNotice(null)}
            onRetryRead={() => profilesQuery.refetch()}
            onEditProfile={handleOpenEditProfile}
            onToggleProfile={(profile) => void handleQuickToggleProfile(profile)}
            onDeleteProfile={handleRequestDeleteProfile}
            onTestConnectivity={handleTestProxyConnectivity}
          />
        )}
      </Card>

      {/* 代理组新建 / 编辑弹窗 */}
      <ProxyGroupEditorModal
        ref={groupModalRef}
        editorSession={groupEditorSession}
        sessionEpoch={sessionEpoch}
        overlayBlocked={guard.isBlocked}
        returnFocusTo={groupEditorReturnFocus}
        onSaveGroup={handleSaveProxyGroup}
        onReloadGroups={reloadGroupsFresh}
        onSavedSuccess={syncAfterProxyGroupMutation}
        onTestConnectivity={handleTestProxyConnectivity}
        onRequestClose={handleRequestCloseGroupEditor}
        onForceClose={handleCloseGroupEditorForce}
        onDirtyChange={setGroupModalDirty}
        onSavingChange={setGroupModalSaving}
      />

      {/* 命名代理配置新建 / 编辑弹窗 */}
      <ProxyProfileEditorModal
        ref={profileModalRef}
        editorSession={profileEditorSession}
        sessionEpoch={sessionEpoch}
        overlayBlocked={guard.isBlocked}
        returnFocusTo={profileEditorReturnFocus}
        onSaveProfile={handleSaveProxyProfile}
        onReloadProfiles={reloadProfilesFresh}
        onSavedSuccess={syncAfterProxyProfileMutation}
        onTestConnectivity={handleTestProxyConnectivity}
        onRequestClose={handleRequestCloseProfileEditor}
        onForceClose={handleCloseProfileEditorForce}
        onDirtyChange={setProfileModalDirty}
        onSavingChange={setProfileModalSaving}
      />

      {/* 删除代理组二次确认弹窗 */}
      <ConfirmActionDialog
        open={deleteGroupConfirm !== null}
        onOpenChange={(nextOpen) => {
          if (!nextOpen && deletingGroupId === null) {
            const trigger = deleteGroupConfirm?.triggerEl ?? null
            setDeleteGroupConfirm(null)
            restoreProxyFocus(trigger)
          }
        }}
        title="确认删除代理组"
        description={
          deleteGroupConfirm
            ? `即将删除代理组「${deleteGroupConfirm.group.name}」。`
            : undefined
        }
        summaryItems={
          deleteGroupConfirm
            ? [
                { label: '目标代理组', value: deleteGroupConfirm.group.name },
                {
                  label: '组内节点数',
                  value: `${deleteGroupConfirm.group.nodes.length} 个`,
                },
                {
                  label: '校验版本',
                  value: `proxy v${deleteGroupConfirm.frozenGeneration}`,
                },
              ]
            : []
        }
        warningNote="若该代理组仍被账号、账号分组、默认出口、备用出口或运行态引用，服务端将拒绝删除；系统不会自动解绑或回退直连。"
        confirmVariant="destructive"
        confirmLabel="确认删除"
        submittingLabel="删除中…"
        submitting={deletingGroupId !== null}
        onConfirm={handleConfirmDeleteGroup}
      />

      {/* 删除命名代理配置二次确认弹窗 */}
      <ConfirmActionDialog
        open={deleteProfileConfirm !== null}
        onOpenChange={(nextOpen) => {
          if (!nextOpen && deletingProfileId === null) {
            const trigger = deleteProfileConfirm?.triggerEl ?? null
            setDeleteProfileConfirm(null)
            restoreProxyFocus(trigger)
          }
        }}
        title="确认删除命名代理配置"
        description={
          deleteProfileConfirm
            ? `即将删除命名代理配置「${deleteProfileConfirm.profile.name}」。`
            : undefined
        }
        summaryItems={
          deleteProfileConfirm
            ? [
                {
                  label: '目标命名配置',
                  value: deleteProfileConfirm.profile.name,
                },
                {
                  label: '校验版本',
                  value: `proxy v${deleteProfileConfirm.frozenGeneration}`,
                },
              ]
            : []
        }
        warningNote="若该命名配置仍被账号、账号分组、默认出口、备用出口或运行态引用，服务端将拒绝删除；系统不会自动解绑或回退直连。"
        confirmVariant="destructive"
        confirmLabel="确认删除"
        submittingLabel="删除中…"
        submitting={deletingProfileId !== null}
        onConfirm={handleConfirmDeleteProfile}
      />

      {/* 顶层统一离页 / 放弃草稿确认弹窗（永远处于最顶层处理 Esc） */}
      <ConfirmActionDialog {...guard.dialogProps} />
    </section>
  )
}

export function ProxyPage() {
  const session = useAuthSession()

  return (
    <ProxyWorkspace
      key={session.sessionEpoch}
      sessionEpoch={session.sessionEpoch}
      authenticated={session.authenticated}
    />
  )
}

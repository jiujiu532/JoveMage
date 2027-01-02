import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  CheckCircle2,
  Database,
  HardDrive,
  Info,
  Loader2,
  Pencil,
  PlugZap,
  Plus,
  RefreshCw,
  Server,
  ShieldAlert,
  Star,
  Trash2,
  XCircle,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  ImageStorageMode,
  ImageStorageSettingsSnapshot,
  ImageStorageSummary,
  ImageStorageWebdavNodeConfig,
  StorageInfoSnapshot,
  WebdavNodeTestResult,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import {
  onForcedNavigationBypass,
  useUnsavedGuard,
} from '@/hooks/useUnsavedGuard'
import { isValidGeneration } from '@/lib/ipPolicyValidation'
import { sanitizeSyncError } from '@/lib/mediaReplica'
import {
  DEFAULT_WEBDAV_ROOT_PATH,
  isBlankOrSentinelPassword,
  normalizeWebdavNodeUrl,
  normalizeWebdavRootPath,
  validateWebdavNodeUrl,
  validateWebdavRootPath,
} from '@/lib/storageValidation'
import { cn } from '@/lib/utils'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { DirtySaveBar } from '@/components/console/DirtySaveBar'
import { EmptyState } from '@/components/console/EmptyState'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import {
  SearchableSelect,
  type SearchableSelectOption,
} from '@/components/ui/searchable-select'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import { StretchSwitch } from '@/components/ui/stretch-switch'
import {
  formatGalleryBytes,
  formatGalleryMb,
} from '@/features/gallery/galleryHelpers'
import {
  buildImageStorageUpdateInput,
  classifyStorageError,
  clearAllPasswordInputsInDom,
  clearDraftPasswords,
  countImageStorageDraftChanges,
  createDraftFromSnapshot,
  createStorageIdempotencyKey,
  formatBackendTypeLabel,
  formatRetentionDaysLabel,
  nodeRequiresCrossOriginPassword,
  parseNonNegRetentionInput,
  validateImageStorageDraft,
  type ImageStorageDraft,
  type ImageStorageNodeDraft,
} from './storageHelpers'
import { WebdavNodeEditorDialog } from './WebdavNodeEditorDialog'

export interface StorageNodesPageProps {
  onNavigateToSync?: () => void
}

interface ConflictBannerState {
  readonly kind: 'node_in_use' | 'generation_conflict' | 'idempotency_conflict' | 'outcome_unknown' | 'error'
  readonly message: string
  readonly conflictGeneration?: number | null
}

const STORAGE_MODE_OPTIONS: readonly SegmentedOption<ImageStorageMode>[] = [
  { value: 'local', label: '仅本地' },
  { value: 'both', label: '本地 + WebDAV' },
  { value: 'webdav', label: '仅 WebDAV' },
]

/**
 * 存储管理子页 1：节点配置（`/storage`）。
 * - 顶部紧凑双卡：真实数据库后端状态（`/api/storage/info`）与真实本地磁盘/图库空间（`/api/images/storage`）严格分离；
 * - 唯一图片存储配置编辑源：三模式切换（切回 local 绝不清空既有节点）、默认写入节点（SearchableSelect）、公开访问前缀、三项保留天数与远端自动清理开关；
 * - 多 WebDAV 节点增删改启停、单节点显式连通测试、跨源改址强制明文新密码、`409 node_in_use`/`409 generation_conflict` 保稿恢复、单一 `.dk-dirty-bar` 与完整 `useUnsavedGuard`。
 */
export function StorageNodesPage({
  onNavigateToSync,
}: StorageNodesPageProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()

  // 独立读状态：数据库后端信息、本地磁盘统计、图片存储配置基线
  const [storageInfo, setStorageInfo] = useState<StorageInfoSnapshot | null>(
    null,
  )
  const [storageInfoError, setStorageInfoError] = useState('')
  const [storageInfoLoading, setStorageInfoLoading] = useState(false)

  const [diskSummary, setDiskSummary] = useState<ImageStorageSummary | null>(
    null,
  )
  const [diskSummaryError, setDiskSummaryError] = useState('')
  const [diskSummaryLoading, setDiskSummaryLoading] = useState(false)

  const [baseline, setBaseline] = useState<ImageStorageSettingsSnapshot | null>(
    null,
  )
  const [draft, setDraft] = useState<ImageStorageDraft | null>(null)
  const [settingsLoading, setSettingsLoading] = useState(false)
  const [settingsError, setSettingsError] = useState('')

  // 节点弹窗、删除确认、节点测试结果与保存状态
  const [nodeModalState, setNodeModalState] = useState<{
    open: boolean
    mode: 'create' | 'edit'
    targetNode: ImageStorageNodeDraft | null
  }>({ open: false, mode: 'create', targetNode: null })
  const [removeNodeTarget, setRemoveNodeTarget] =
    useState<ImageStorageNodeDraft | null>(null)

  const [testingNodeId, setTestingNodeId] = useState('')
  const [nodeTestResults, setNodeTestResults] = useState<
    Record<string, WebdavNodeTestResult>
  >({})

  const [saving, setSaving] = useState(false)
  const [conflictBanner, setConflictBanner] =
    useState<ConflictBannerState | null>(null)
  const [saveSuccessNote, setSaveSuccessNote] = useState('')

  const mountedRef = useRef(true)
  const sessionEpochRef = useRef(session.sessionEpoch)
  const infoAbortRef = useRef<AbortController | null>(null)
  const diskAbortRef = useRef<AbortController | null>(null)
  const settingsAbortRef = useRef<AbortController | null>(null)
  const testAbortRef = useRef<AbortController | null>(null)
  const saveAbortRef = useRef<AbortController | null>(null)

  useEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
  }, [session.sessionEpoch])

  const loadStorageInfo = useCallback(async () => {
    if (
      !auth.getSession().authenticated ||
      typeof dataSource.getStorageInfo !== 'function'
    ) {
      return
    }
    const startEpoch = sessionEpochRef.current
    infoAbortRef.current?.abort()
    const controller = new AbortController()
    infoAbortRef.current = controller
    setStorageInfoLoading(true)
    setStorageInfoError('')
    try {
      const res = await dataSource.getStorageInfo(controller.signal)
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setStorageInfo(res)
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setStorageInfoError(
        classifyStorageError(err, '读取数据库后端状态失败').message,
      )
    } finally {
      if (infoAbortRef.current === controller) infoAbortRef.current = null
      if (mountedRef.current) setStorageInfoLoading(false)
    }
  }, [auth, dataSource])

  const loadDiskSummary = useCallback(async () => {
    if (
      !auth.getSession().authenticated ||
      typeof dataSource.getImageStorageSummary !== 'function'
    ) {
      return
    }
    const startEpoch = sessionEpochRef.current
    diskAbortRef.current?.abort()
    const controller = new AbortController()
    diskAbortRef.current = controller
    setDiskSummaryLoading(true)
    setDiskSummaryError('')
    try {
      const res = await dataSource.getImageStorageSummary(controller.signal)
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setDiskSummary(res)
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      setDiskSummaryError(
        classifyStorageError(err, '读取本地磁盘统计失败').message,
      )
    } finally {
      if (diskAbortRef.current === controller) diskAbortRef.current = null
      if (mountedRef.current) setDiskSummaryLoading(false)
    }
  }, [auth, dataSource])

  const loadSettings = useCallback(
    async (options?: { preserveDraft?: boolean }) => {
      if (
        !auth.getSession().authenticated ||
        typeof dataSource.getImageStorageSettings !== 'function'
      ) {
        return null
      }
      const startEpoch = sessionEpochRef.current
      settingsAbortRef.current?.abort()
      const controller = new AbortController()
      settingsAbortRef.current = controller
      setSettingsLoading(true)
      setSettingsError('')
      try {
        const res = await dataSource.getImageStorageSettings(controller.signal)
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current
        ) {
          return null
        }
        setBaseline(res)
        if (!options?.preserveDraft) {
          setDraft(createDraftFromSnapshot(res))
          setConflictBanner(null)
        }
        return res
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          startEpoch !== sessionEpochRef.current
        ) {
          return null
        }
        setSettingsError(
          classifyStorageError(err, '读取图片存储配置失败，请稍后重试。')
            .message,
        )
        return null
      } finally {
        if (settingsAbortRef.current === controller) {
          settingsAbortRef.current = null
        }
        if (mountedRef.current) setSettingsLoading(false)
      }
    },
    [auth, dataSource],
  )

  useEffect(() => {
    if (!session.authenticated) return
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      void Promise.allSettled([
        loadStorageInfo(),
        loadDiskSummary(),
        loadSettings(),
      ])
    })
    return () => {
      cancelled = true
    }
  }, [
    session.authenticated,
    session.sessionEpoch,
    loadStorageInfo,
    loadDiskSummary,
    loadSettings,
  ])

  const wipeSensitivePasswordsAndInFlight = useCallback(() => {
    testAbortRef.current?.abort()
    testAbortRef.current = null
    clearAllPasswordInputsInDom()
    if (mountedRef.current) {
      setDraft((prev) => (prev ? clearDraftPasswords(prev) : prev))
      setNodeModalState({ open: false, mode: 'create', targetNode: null })
      setRemoveNodeTarget(null)
      setTestingNodeId('')
    }
  }, [])

  // 会话切换、强制旁路与卸载清理
  useEffect(() => {
    mountedRef.current = true
    const abortAll = () => {
      infoAbortRef.current?.abort()
      infoAbortRef.current = null
      diskAbortRef.current?.abort()
      diskAbortRef.current = null
      settingsAbortRef.current?.abort()
      settingsAbortRef.current = null
      testAbortRef.current?.abort()
      testAbortRef.current = null
      saveAbortRef.current?.abort()
      saveAbortRef.current = null
    }

    const wipeAll = () => {
      abortAll()
      clearAllPasswordInputsInDom()
      if (mountedRef.current) {
        setStorageInfo(null)
        setDiskSummary(null)
        setBaseline(null)
        setDraft(null)
        setNodeModalState({ open: false, mode: 'create', targetNode: null })
        setRemoveNodeTarget(null)
        setNodeTestResults({})
        setConflictBanner(null)
        setSaveSuccessNote('')
        setTestingNodeId('')
        setSaving(false)
      }
    }

    const unsubBypass = onForcedNavigationBypass(() => {
      wipeSensitivePasswordsAndInFlight()
    })

    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        wipeAll()
      }
    })

    return () => {
      mountedRef.current = false
      unsubBypass()
      unsubAuth()
      abortAll()
      clearAllPasswordInputsInDom()
    }
  }, [auth, wipeSensitivePasswordsAndInFlight])

  const dirtyCount = useMemo(() => {
    if (!draft || !baseline) return 0
    return countImageStorageDraftChanges(draft, baseline)
  }, [baseline, draft])

  const isDirty = dirtyCount > 0

  const validation = useMemo(() => {
    if (!draft || !baseline) return null
    return validateImageStorageDraft(draft, baseline)
  }, [baseline, draft])

  const parsedWebdavRetention = useMemo(
    () =>
      draft
        ? parseNonNegRetentionInput(
            draft.webdavRetentionInput,
            'WebDAV 远端原图保留天数',
          )
        : null,
    [draft],
  )

  const baselineNodeById = useMemo(() => {
    const map = new Map<string, ImageStorageWebdavNodeConfig>()
    for (const node of baseline?.nodes ?? []) {
      map.set(node.id, node)
    }
    return map
  }, [baseline])

  const guard = useUnsavedGuard({
    active: isDirty || saving,
    bypass: !session.authenticated,
    shouldBypass: () => !auth.getSession().authenticated,
    onDiscard: () => {
      clearAllPasswordInputsInDom()
      if (baseline) {
        setDraft(createDraftFromSnapshot(baseline))
      }
      setConflictBanner(null)
      setNodeModalState({ open: false, mode: 'create', targetNode: null })
    },
    onForcedBypass: () => {
      wipeSensitivePasswordsAndInFlight()
    },
    onPageHide: () => {
      wipeSensitivePasswordsAndInFlight()
    },
    dialog: {
      title: '放弃未保存的存储配置更改？',
      description:
        '当前存储模式、保留策略或 WebDAV 节点草稿尚未保存，离开后将丢失这些改动并清空所有已输入的明文密码。',
      confirmLabel: '放弃并离开',
      cancelLabel: '继续编辑',
    },
  })

  const defaultNodeOptions = useMemo<SearchableSelectOption[]>(() => {
    if (!draft) return []
    const options: SearchableSelectOption[] = draft.nodes.map((node) => ({
      value: node.id,
      label: node.enabled
        ? `${node.name || node.id}（${node.id}）`
        : `${node.name || node.id}（${node.id} · 已停用）`,
      disabled: !node.enabled,
      keywords: [node.id, node.name, node.url],
    }))
    if (
      draft.defaultNodeId &&
      !options.some((o) => o.value === draft.defaultNodeId)
    ) {
      options.unshift({
        value: draft.defaultNodeId,
        label: `${draft.defaultNodeId}（节点已移除）`,
        disabled: true,
      })
    }
    return options
  }, [draft])

  const enabledNodeCount = useMemo(
    () => (draft ? draft.nodes.filter((n) => n.enabled).length : 0),
    [draft],
  )

  const handleModeChange = (nextMode: ImageStorageMode) => {
    setDraft((prev) => {
      if (!prev) return prev
      if (nextMode === 'local') {
        // 切回 local 仅关闭新图远端写入，绝不清空既有 nodes 或 defaultNodeId
        return {
          ...prev,
          mode: 'local',
          enabled: false,
        }
      }
      const nextDefault =
        prev.defaultNodeId ||
        prev.nodes.find((n) => n.enabled)?.id ||
        ''
      return {
        ...prev,
        mode: nextMode,
        enabled: true,
        defaultNodeId: nextDefault,
      }
    })
    setSaveSuccessNote('')
  }

  const handleTestExistingNode = async (node: ImageStorageNodeDraft) => {
    if (testingNodeId || typeof dataSource.testWebdavNode !== 'function') return
    const urlErr = validateWebdavNodeUrl(node.url)
    if (urlErr) {
      toast.error(urlErr)
      return
    }
    const rootErr = validateWebdavRootPath(node.rootPath)
    if (rootErr) {
      toast.error(rootErr)
      return
    }
    const saved = baselineNodeById.get(node.id)
    if (nodeRequiresCrossOriginPassword(node, saved)) {
      const msg =
        '检测到该节点跨源变更了 WebDAV 地址且未填写新密码，请先点击「编辑」输入明文新密码后再测试连接（禁止跨源借用原密码）。'
      setNodeTestResults((prev) => ({
        ...prev,
        [node.id]: {
          ok: false,
          statusCode: 0,
          rootExists: false,
          latencyMs: 0,
          message: msg,
        },
      }))
      toast.error(msg)
      return
    }

    testAbortRef.current?.abort()
    const controller = new AbortController()
    testAbortRef.current = controller
    const startEpoch = sessionEpochRef.current
    setTestingNodeId(node.id)
    try {
      const res = await dataSource.testWebdavNode(
        {
          nodeId: node.id,
          url: normalizeWebdavNodeUrl(node.url),
          rootPath: normalizeWebdavRootPath(node.rootPath),
          username: node.username.trim(),
          ...(!isBlankOrSentinelPassword(node.password)
            ? { password: node.password.trim() }
            : {}),
        },
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      const safeRes: WebdavNodeTestResult = {
        ...res,
        message: sanitizeSyncError(res.message),
      }
      setNodeTestResults((prev) => ({ ...prev, [node.id]: safeRes }))
      if (safeRes.ok) {
        toast.success(`节点「${node.name || node.id}」连接测试成功`)
      } else {
        toast.error(
          safeRes.message || `节点「${node.name || node.id}」连接测试失败`,
        )
      }
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      const classified = classifyStorageError(err, '连接测试请求失败')
      setNodeTestResults((prev) => ({
        ...prev,
        [node.id]: {
          ok: false,
          statusCode: 0,
          rootExists: false,
          latencyMs: 0,
          message: classified.message,
        },
      }))
      toast.error(classified.message)
    } finally {
      if (testAbortRef.current === controller) testAbortRef.current = null
      if (mountedRef.current) {
        setTestingNodeId((prev) => (prev === node.id ? '' : prev))
      }
    }
  }

  const handleToggleNodeEnabled = (node: ImageStorageNodeDraft) => {
    const nextEnabled = !node.enabled
    setDraft((prev) => {
      if (!prev) return prev
      return {
        ...prev,
        nodes: prev.nodes.map((item) =>
          item.id === node.id ? { ...item, enabled: nextEnabled } : item,
        ),
      }
    })
    if (
      !nextEnabled &&
      draft &&
      draft.mode !== 'local' &&
      draft.defaultNodeId === node.id
    ) {
      toast.warning(
        '已停用当前默认写入节点：如需继续使用远端写入，请先启用或切换其他默认节点后再保存。',
      )
    }
    setSaveSuccessNote('')
  }

  const handleSetDefaultNode = (node: ImageStorageNodeDraft) => {
    if (!node.enabled) {
      toast.warning('已停用的节点不能设为默认写入节点，请先启用该节点。')
      return
    }
    setDraft((prev) => (prev ? { ...prev, defaultNodeId: node.id } : prev))
    setSaveSuccessNote('')
  }

  const handleConfirmRemoveNode = () => {
    if (!removeNodeTarget) return
    const target = removeNodeTarget
    setDraft((prev) => {
      if (!prev) return prev
      return {
        ...prev,
        nodes: prev.nodes.filter((item) => item.id !== target.id),
        defaultNodeId:
          prev.defaultNodeId === target.id ? '' : prev.defaultNodeId,
      }
    })
    setNodeTestResults((prev) => {
      const next = { ...prev }
      delete next[target.id]
      return next
    })
    setRemoveNodeTarget(null)
    setSaveSuccessNote('')
    toast.success(
      `已从草稿中移除节点「${target.name || target.id}」，请点击底部「保存配置」提交生效。`,
    )
  }

  const handleNodeModalSubmit = (
    node: ImageStorageNodeDraft,
    testResult: WebdavNodeTestResult | null,
  ) => {
    const isCreate = nodeModalState.mode === 'create'
    const previousNode = !isCreate
      ? (draft?.nodes.find((item) => item.id === node.id) ??
        nodeModalState.targetNode)
      : null
    const connectionFieldsChanged =
      !isCreate &&
      previousNode !== null &&
      (normalizeWebdavNodeUrl(previousNode.url) !==
        normalizeWebdavNodeUrl(node.url) ||
        normalizeWebdavRootPath(previousNode.rootPath) !==
          normalizeWebdavRootPath(node.rootPath) ||
        previousNode.username.trim() !== node.username.trim() ||
        previousNode.password !== node.password)

    setDraft((prev) => {
      if (!prev) return prev
      if (isCreate) {
        const nextNodes = [...prev.nodes, node]
        const nextDefault =
          !prev.defaultNodeId && node.enabled ? node.id : prev.defaultNodeId
        return {
          ...prev,
          defaultNodeId: nextDefault,
          nodes: nextNodes,
        }
      }
      return {
        ...prev,
        nodes: prev.nodes.map((item) => (item.id === node.id ? node : item)),
      }
    })
    if (testResult) {
      setNodeTestResults((prev) => ({ ...prev, [node.id]: testResult }))
    } else if (connectionFieldsChanged) {
      // 地址/根目录/用户名/密码变更且未重新测试时，立即清除卡片上陈旧的连接测试缓存
      setNodeTestResults((prev) => {
        if (!(node.id in prev)) return prev
        const next = { ...prev }
        delete next[node.id]
        return next
      })
    }
    setNodeModalState({ open: false, mode: 'create', targetNode: null })
    setSaveSuccessNote('')
    toast.success(
      isCreate
        ? `已将节点「${node.name}」加入草稿，请点击底部「保存配置」生效。`
        : `已更新节点「${node.name}」草稿，请点击底部「保存配置」生效。`,
    )
  }

  const handleResetDraft = () => {
    if (!baseline) return
    clearAllPasswordInputsInDom()
    setDraft(createDraftFromSnapshot(baseline))
    setConflictBanner(null)
    setSaveSuccessNote('')
  }

  const handleSave = async () => {
    if (
      saving ||
      !draft ||
      !baseline ||
      typeof dataSource.updateImageStorageSettings !== 'function'
    ) {
      return
    }
    if (!validation?.valid) {
      toast.error(validation?.errors[0] || '请先修正配置表单中的校验错误。')
      return
    }
    if (baseline.generation === null || !isValidGeneration(baseline.generation)) {
      toast.error('当前缺少有效的配置版本号，请先刷新最新配置后再保存。')
      return
    }

    saveAbortRef.current?.abort()
    const controller = new AbortController()
    saveAbortRef.current = controller
    const startEpoch = sessionEpochRef.current
    setSaving(true)
    setConflictBanner(null)
    setSaveSuccessNote('')

    try {
      const input = buildImageStorageUpdateInput(
        draft,
        baseline.generation,
        createStorageIdempotencyKey('imgstorage'),
      )
      const result = await dataSource.updateImageStorageSettings(
        input,
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      clearAllPasswordInputsInDom()
      const nextSnapshot: ImageStorageSettingsSnapshot = {
        mode: result.mode,
        enabled: result.enabled,
        defaultNodeId: result.defaultNodeId,
        publicBaseUrl: result.publicBaseUrl,
        localRetentionDays: result.localRetentionDays,
        webdavRetentionDays: result.webdavRetentionDays,
        thumbnailRetentionDays: result.thumbnailRetentionDays,
        webdavAutoCleanup: result.webdavAutoCleanup,
        nodes: result.nodes,
        generation: result.generation,
      }
      setBaseline(nextSnapshot)
      setDraft(createDraftFromSnapshot(nextSnapshot))
      const applyHint =
        result.applyMode === 'restart_required'
          ? '（部分配置需重启生效）'
          : '（已热生效）'
      const degradedHint = result.degraded ? '，当前处于降级回写状态' : ''
      const note = `图片存储配置已保存${applyHint}${degradedHint}，当前版本 v${result.generation}。`
      setSaveSuccessNote(note)
      toast.success(note)
      void Promise.allSettled([loadStorageInfo(), loadDiskSummary()])
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return
      }
      const classified = classifyStorageError(err, '保存图片存储配置失败')
      // 409 node_in_use / 409 generation_conflict / 409 idempotency_conflict / 未知结果均严格保留用户草稿
      if (classified.kind === 'node_in_use') {
        setConflictBanner({
          kind: 'node_in_use',
          message:
            classified.message ||
            '目标 WebDAV 节点仍被已有图片或待补传任务引用，服务端已拒绝删除或改址（已保留当前草稿）。',
        })
      } else if (classified.kind === 'generation_conflict') {
        setConflictBanner({
          kind: 'generation_conflict',
          message:
            classified.conflictGeneration !== null
              ? `配置已被其他操作更新至版本 v${classified.conflictGeneration}（已保留你的当前草稿）。请先刷新最新版本号后再确认提交，或放弃草稿加载最新配置。`
              : '配置版本已过期（409 generation_conflict），已保留你的当前草稿。请刷新最新配置后再确认提交。',
          conflictGeneration: classified.conflictGeneration,
        })
      } else if (classified.kind === 'idempotency_conflict') {
        setConflictBanner({
          kind: 'idempotency_conflict',
          message:
            '幂等键冲突（409 idempotency_conflict）：服务端检测到重复提交了不同内容，请刷新核对当前配置后再操作。',
        })
      } else if (classified.kind === 'outcome_unknown') {
        setConflictBanner({
          kind: 'outcome_unknown',
          message:
            '配置保存结果未知（网络超时或中断），已保留当前草稿且未自动重试。请先刷新核对当前已生效配置。',
        })
      } else {
        setConflictBanner({
          kind: 'error',
          message: classified.message,
        })
      }
      toast.error(classified.message)
    } finally {
      if (saveAbortRef.current === controller) saveAbortRef.current = null
      if (mountedRef.current) setSaving(false)
    }
  }

  const handleRefreshAll = useCallback(async () => {
    await Promise.allSettled([
      loadStorageInfo(),
      loadDiskSummary(),
      loadSettings({ preserveDraft: isDirty }),
    ])
  }, [isDirty, loadDiskSummary, loadSettings, loadStorageInfo])

  const isInitialLoading =
    settingsLoading && baseline === null && !settingsError
  const showSkeleton = useDelayedLoading(isInitialLoading, 150)

  const diskUsagePercent = useMemo(() => {
    if (!diskSummary || diskSummary.diskTotalMb <= 0) return null
    return Math.min(
      100,
      Math.max(
        0,
        Math.round((diskSummary.diskUsedMb / diskSummary.diskTotalMb) * 100),
      ),
    )
  }, [diskSummary])

  return (
    <div className="space-y-4 pb-20">
      {/* 1. 顶部紧凑状态带：数据库后端状态 与 本地磁盘/图库空间 严格区分真实值与不可用 */}
      <section
        aria-label="存储后端与本地容量摘要"
        className="grid grid-cols-1 gap-3 lg:grid-cols-2"
      >
        {/* 卡片 A：数据库后端健康与连接池（/api/storage/info） */}
        <div className="flex min-w-0 flex-col justify-between gap-2.5 rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]">
          <div className="flex items-start justify-between gap-2">
            <div className="flex min-w-0 items-center gap-2">
              <div className="inline-flex size-8 shrink-0 items-center justify-center rounded-lg bg-[var(--primary-soft)] text-[var(--primary-text)]">
                <Database className="size-4" strokeWidth={1.75} aria-hidden="true" />
              </div>
              <div className="min-w-0">
                <p className="text-[13px] font-semibold text-[var(--foreground)]">
                  数据库存储后端
                </p>
                <p className="text-[11.5px] text-[var(--muted-foreground)]">
                  元信息与业务数据持久化健康态（非图片磁盘容量）
                </p>
              </div>
            </div>
            <div className="flex shrink-0 items-center gap-1.5">
              {storageInfo ? (
                <Badge
                  variant={
                    storageInfo.maintenance
                      ? 'limited'
                      : storageInfo.ok
                        ? 'normal'
                        : 'abnormal'
                  }
                >
                  {storageInfo.maintenance
                    ? '维护中'
                    : storageInfo.ok
                      ? '健康'
                      : '异常'}
                </Badge>
              ) : storageInfoError ? (
                <Badge variant="disabled">不可用</Badge>
              ) : null}
              <RefreshIconButton
                compact
                fetching={storageInfoLoading || diskSummaryLoading || settingsLoading}
                label="刷新存储状态"
                onRefresh={handleRefreshAll}
              />
            </div>
          </div>

          {storageInfoError ? (
            <p className="text-[12px] text-[var(--status-limited)]">
              后端信息暂不可用：{storageInfoError}
            </p>
          ) : storageInfo ? (
            <dl className="grid grid-cols-2 gap-x-4 gap-y-1.5 text-[12px] sm:grid-cols-3">
              <div>
                <dt className="text-[var(--muted-foreground)]">后端类型</dt>
                <dd className="font-medium text-[var(--foreground)]">
                  {formatBackendTypeLabel(storageInfo.backendType)}
                </dd>
              </div>
              <div>
                <dt className="text-[var(--muted-foreground)]">Schema 版本</dt>
                <dd className="font-medium num-tabular text-[var(--foreground)]">
                  {storageInfo.schemaVersion !== null
                    ? `v${storageInfo.schemaVersion}`
                    : '未返回'}
                </dd>
              </div>
              <div>
                <dt className="text-[var(--muted-foreground)]">连接池</dt>
                <dd className="font-medium num-tabular text-[var(--foreground)]">
                  {storageInfo.pool && storageInfo.pool.openConnections !== null
                    ? `${storageInfo.pool.inUse ?? 0} 活跃 / ${storageInfo.pool.openConnections} 打开${
                        storageInfo.pool.maxOpenConnections
                          ? `（上限 ${storageInfo.pool.maxOpenConnections}）`
                          : ''
                      }`
                    : '无连接池统计'}
                </dd>
              </div>
            </dl>
          ) : (
            <div className="console-skeleton h-9 w-full rounded-md" />
          )}
        </div>

        {/* 卡片 B：本地磁盘与图库空间（/api/images/storage） */}
        <div className="flex min-w-0 flex-col justify-between gap-2.5 rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]">
          <div className="flex items-start justify-between gap-2">
            <div className="flex min-w-0 items-center gap-2">
              <div className="inline-flex size-8 shrink-0 items-center justify-center rounded-lg bg-[var(--elevated)] text-[var(--foreground)]">
                <HardDrive className="size-4" strokeWidth={1.75} aria-hidden="true" />
              </div>
              <div className="min-w-0">
                <p className="text-[13px] font-semibold text-[var(--foreground)]">
                  本地磁盘与图库空间
                </p>
                <p className="text-[11.5px] text-[var(--muted-foreground)]">
                  本地正式原图占用与宿主卷可用空间
                </p>
              </div>
            </div>
            {diskSummary && diskUsagePercent !== null ? (
              <Badge
                variant={
                  diskUsagePercent >= 90
                    ? 'abnormal'
                    : diskUsagePercent >= 75
                      ? 'limited'
                      : 'neutral'
                }
                className="num-tabular"
              >
                卷已用 {diskUsagePercent}%
              </Badge>
            ) : diskSummaryError ? (
              <Badge variant="disabled">不可用</Badge>
            ) : null}
          </div>

          {diskSummaryError ? (
            <p className="text-[12px] text-[var(--status-limited)]">
              磁盘统计暂不可用：{diskSummaryError}
            </p>
          ) : diskSummary ? (
            <div className="space-y-2">
              <dl className="grid grid-cols-2 gap-x-4 gap-y-1.5 text-[12px] sm:grid-cols-3">
                <div>
                  <dt className="text-[var(--muted-foreground)]">本地图片</dt>
                  <dd className="font-medium num-tabular text-[var(--foreground)]">
                    {diskSummary.imageCount} 张 ·{' '}
                    {formatGalleryBytes(diskSummary.imageSizeBytes)}
                  </dd>
                </div>
                <div>
                  <dt className="text-[var(--muted-foreground)]">全目录条目</dt>
                  <dd className="font-medium num-tabular text-[var(--foreground)]">
                    {diskSummary.catalogCount !== null
                      ? `${diskSummary.catalogCount} 条`
                      : '未采集'}
                  </dd>
                </div>
                <div>
                  <dt className="text-[var(--muted-foreground)]">磁盘剩余</dt>
                  <dd className="font-medium num-tabular text-[var(--foreground)]">
                    {diskSummary.diskTotalMb > 0
                      ? `${formatGalleryMb(diskSummary.diskFreeMb)} / ${formatGalleryMb(diskSummary.diskTotalMb)}`
                      : '容量不可用'}
                  </dd>
                </div>
              </dl>
              {diskUsagePercent !== null && (
                <div
                  aria-label={`本地磁盘已用 ${diskUsagePercent}%`}
                  className="h-1.5 w-full overflow-hidden rounded-full bg-[var(--elevated)]"
                >
                  <div
                    className={cn(
                      'h-full rounded-full transition-all',
                      diskUsagePercent >= 90
                        ? 'bg-[var(--status-abnormal-bar)]'
                        : diskUsagePercent >= 75
                          ? 'bg-[var(--status-limited-bar)]'
                          : 'bg-[var(--primary)]',
                    )}
                    style={{ width: `${diskUsagePercent}%` }}
                  />
                </div>
              )}
            </div>
          ) : (
            <div className="console-skeleton h-9 w-full rounded-md" />
          )}
        </div>
      </section>

      {/* 冲突 / 保存状态横幅（严格保稿恢复） */}
      {conflictBanner && (
        <div
          role="alert"
          data-testid="storage-conflict-banner"
          className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/65 px-4 py-3 text-[12.5px] text-[var(--foreground)]"
        >
          <div className="flex min-w-0 flex-1 items-start gap-2.5">
            <ShieldAlert
              className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <div className="min-w-0 space-y-1">
              <p className="font-semibold">
                {conflictBanner.kind === 'node_in_use'
                  ? '保存被拒绝：节点仍被引用（409 node_in_use）'
                  : conflictBanner.kind === 'generation_conflict'
                    ? '保存冲突：配置版本已更新（409 generation_conflict）'
                    : conflictBanner.kind === 'idempotency_conflict'
                      ? '幂等提交冲突（409 idempotency_conflict）'
                      : conflictBanner.kind === 'outcome_unknown'
                        ? '保存结果未知，请先核对最新配置'
                        : '保存图片存储配置失败'}
              </p>
              <p className="break-all text-[var(--muted-foreground)]">
                {conflictBanner.message}
              </p>
            </div>
          </div>
          <div className="flex shrink-0 flex-wrap items-center gap-2">
            {conflictBanner.kind === 'generation_conflict' && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={async () => {
                  const latest = await loadSettings({ preserveDraft: true })
                  if (latest) {
                    setConflictBanner(null)
                    toast.success(
                      `已更新最新版本号 v${latest.generation ?? 0} 并保留当前草稿，可重新确认保存。`,
                    )
                  }
                }}
              >
                <RefreshCw className="size-3.5" aria-hidden="true" />
                <span>刷新版本（保留草稿）</span>
              </Button>
            )}
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => void loadSettings({ preserveDraft: false })}
            >
              <RefreshCw className="size-3.5" aria-hidden="true" />
              <span>刷新最新配置</span>
            </Button>
          </div>
        </div>
      )}

      {saveSuccessNote && !isDirty && (
        <div
          role="status"
          className="flex items-center gap-2 rounded-xl border border-[var(--status-normal-border)] bg-[var(--status-normal-bg)]/55 px-4 py-2.5 text-[12.5px] text-[var(--foreground)]"
        >
          <CheckCircle2
            className="size-4 shrink-0 text-[var(--status-normal)]"
            aria-hidden="true"
          />
          <span>{saveSuccessNote}</span>
        </div>
      )}

      {/* 2. 主配置表单主体 */}
      {showSkeleton ? (
        <div
          aria-label="正在加载图片存储配置骨架"
          className="grid grid-cols-1 gap-4 xl:grid-cols-2"
        >
          <div className="console-skeleton h-72 rounded-xl" />
          <div className="console-skeleton h-72 rounded-xl" />
        </div>
      ) : settingsError && !draft ? (
        <div
          role="alert"
          className="flex flex-col items-center justify-center gap-3 rounded-xl border border-[var(--border)] bg-[var(--card)] px-6 py-12 text-center"
        >
          <AlertTriangle
            className="size-8 text-[var(--status-abnormal)]"
            aria-hidden="true"
          />
          <div className="space-y-1">
            <p className="text-[14.5px] font-semibold text-[var(--foreground)]">
              加载图片存储配置失败
            </p>
            <p className="text-[12.5px] text-[var(--muted-foreground)]">
              {settingsError}
            </p>
          </div>
          <Button
            type="button"
            variant="primary"
            size="sm"
            onClick={() => void loadSettings()}
          >
            重新加载
          </Button>
        </div>
      ) : draft && baseline ? (
        <>
          <div className="grid grid-cols-1 gap-4 xl:grid-cols-2">
            {/* 写入模式与默认目标 */}
            <section
              aria-label="存储模式与默认写入节点"
              className="space-y-4 rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]"
            >
              <div className="space-y-0.5">
                <h2 className="text-[14px] font-semibold text-[var(--foreground)]">
                  存储模式与写入策略
                </h2>
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  控制新生成原图的保存位置；切换至「仅本地」不会清空既有 WebDAV 节点配置。
                </p>
              </div>

              <div className="space-y-1.5">
                <span className="block text-[12.5px] font-medium text-[var(--foreground)]">
                  写入模式
                </span>
                <SegmentedControl
                  value={draft.mode}
                  onValueChange={handleModeChange}
                  options={STORAGE_MODE_OPTIONS}
                  ariaLabel="图片存储模式"
                  equal
                  disabled={saving}
                  className="w-full"
                />
              </div>

              <div className="flex items-start gap-2 rounded-lg border border-[var(--border)] bg-[var(--canvas)]/70 px-3 py-2 text-[12px] text-[var(--muted-foreground)]">
                <Info className="mt-0.5 size-4 shrink-0 text-[var(--primary-text)]" aria-hidden="true" />
                <div className="space-y-1">
                  <p>
                    切换模式仅影响<strong className="text-[var(--foreground)]">新生成图片</strong>，历史图片保持原位可读，绝不自动批量上传或删除。
                  </p>
                  {onNavigateToSync && (
                    <button
                      type="button"
                      onClick={onNavigateToSync}
                      className="cursor-pointer font-medium text-[var(--primary-text)] underline-offset-2 hover:underline"
                    >
                      前往「同步队列」发起历史补传 →
                    </button>
                  )}
                </div>
              </div>

              <div className="space-y-1.5">
                <span className="block text-[12.5px] font-medium text-[var(--foreground)]">
                  默认写入节点
                </span>
                {defaultNodeOptions.length > 0 ? (
                  <SearchableSelect
                    value={draft.defaultNodeId}
                    onValueChange={(nextId) => {
                      const target = draft.nodes.find((n) => n.id === nextId)
                      if (target && !target.enabled) {
                        toast.warning('已停用节点不可设为默认写入节点。')
                        return
                      }
                      setDraft((prev) =>
                        prev ? { ...prev, defaultNodeId: nextId } : prev,
                      )
                    }}
                    options={defaultNodeOptions}
                    placeholder="请选择默认 WebDAV 写入节点"
                    searchPlaceholder="搜索节点名称或 ID…"
                    emptyText="无匹配节点"
                    ariaLabel="默认 WebDAV 写入节点"
                    disabled={saving}
                    searchThreshold={8}
                    className="w-full"
                  />
                ) : (
                  <div className="rounded-lg border border-dashed border-[var(--border)] bg-[var(--canvas)]/50 px-3 py-2 text-[12px] text-[var(--muted-foreground)]">
                    暂无可选 WebDAV 节点，请在下方节点列表点击「新增节点」。
                  </div>
                )}
                {validation?.defaultNodeWarning && (
                  <p
                    role="alert"
                    className="text-[11.5px] font-medium text-[var(--status-abnormal)]"
                  >
                    {validation.defaultNodeWarning}
                  </p>
                )}
              </div>

              <div className="space-y-1.5">
                <label
                  htmlFor="storage-public-base-url"
                  className="block text-[12.5px] font-medium text-[var(--foreground)]"
                >
                  对外公开访问前缀（可选）
                </label>
                <Input
                  id="storage-public-base-url"
                  value={draft.publicBaseUrl}
                  onChange={(e) =>
                    setDraft((prev) =>
                      prev ? { ...prev, publicBaseUrl: e.target.value } : prev,
                    )
                  }
                  disabled={saving}
                  placeholder="留空默认使用当前网关地址或 base_url（所有图片经网关鉴权读取）"
                  className="font-mono-tech"
                />
                {validation?.publicBaseUrlError && (
                  <p className="text-[11.5px] font-medium text-[var(--status-abnormal)]">
                    {validation.publicBaseUrlError}
                  </p>
                )}
              </div>
            </section>

            {/* 独立保留策略与远端过期清理 */}
            <section
              aria-label="独立保留策略与远端清理"
              className="space-y-4 rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]"
            >
              <div className="space-y-0.5">
                <h2 className="text-[14px] font-semibold text-[var(--foreground)]">
                  独立保留策略与远端自动清理
                </h2>
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  本地原图、WebDAV 远端原图与缩略图缓存三项保留期独立生效，0 表示永久保留。
                </p>
              </div>

              <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                <div className="space-y-1.5">
                  <label
                    htmlFor="storage-local-retention"
                    className="block text-[12px] font-medium text-[var(--foreground)]"
                  >
                    本地原图（天）
                  </label>
                  <Input
                    id="storage-local-retention"
                    type="number"
                    min={0}
                    step={1}
                    value={draft.localRetentionInput}
                    onChange={(e) =>
                      setDraft((prev) =>
                        prev
                          ? { ...prev, localRetentionInput: e.target.value }
                          : prev,
                      )
                    }
                    disabled={saving}
                    className="num-tabular"
                  />
                  {validation?.localRetentionError ? (
                    <p className="text-[11px] text-[var(--status-abnormal)]">
                      {validation.localRetentionError}
                    </p>
                  ) : (
                    <p className="text-[11px] text-[var(--muted-foreground)]">
                      {formatRetentionDaysLabel(
                        Number(draft.localRetentionInput),
                      )}
                    </p>
                  )}
                </div>

                <div className="space-y-1.5">
                  <label
                    htmlFor="storage-webdav-retention"
                    className="block text-[12px] font-medium text-[var(--foreground)]"
                  >
                    WebDAV 远端（天）
                  </label>
                  <Input
                    id="storage-webdav-retention"
                    type="number"
                    min={0}
                    step={1}
                    value={draft.webdavRetentionInput}
                    onChange={(e) =>
                      setDraft((prev) =>
                        prev
                          ? { ...prev, webdavRetentionInput: e.target.value }
                          : prev,
                      )
                    }
                    disabled={saving}
                    className="num-tabular"
                  />
                  {validation?.webdavRetentionError ? (
                    <p className="text-[11px] text-[var(--status-abnormal)]">
                      {validation.webdavRetentionError}
                    </p>
                  ) : (
                    <p className="text-[11px] text-[var(--muted-foreground)]">
                      {formatRetentionDaysLabel(
                        Number(draft.webdavRetentionInput),
                      )}
                    </p>
                  )}
                </div>

                <div className="space-y-1.5">
                  <label
                    htmlFor="storage-thumbnail-retention"
                    className="block text-[12px] font-medium text-[var(--foreground)]"
                  >
                    缩略图缓存（天）
                  </label>
                  <Input
                    id="storage-thumbnail-retention"
                    type="number"
                    min={0}
                    step={1}
                    value={draft.thumbnailRetentionInput}
                    onChange={(e) =>
                      setDraft((prev) =>
                        prev
                          ? { ...prev, thumbnailRetentionInput: e.target.value }
                          : prev,
                      )
                    }
                    disabled={saving}
                    className="num-tabular"
                  />
                  {validation?.thumbnailRetentionError ? (
                    <p className="text-[11px] text-[var(--status-abnormal)]">
                      {validation.thumbnailRetentionError}
                    </p>
                  ) : (
                    <p className="text-[11px] text-[var(--muted-foreground)]">
                      {formatRetentionDaysLabel(
                        Number(draft.thumbnailRetentionInput),
                      )}
                    </p>
                  )}
                </div>
              </div>

              <div className="flex items-center justify-between gap-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/60 px-3.5 py-3">
                <div className="min-w-0">
                  <p className="text-[13px] font-medium text-[var(--foreground)]">
                    启用 WebDAV 远端过期自动清理
                  </p>
                  <p className="text-[11.5px] text-[var(--muted-foreground)]">
                    默认关闭；仅在显式开启且远端保留天数大于 0 时，按确认归属与首次核验时间删除到期远端副本。
                  </p>
                </div>
                <StretchSwitch
                  checked={draft.webdavAutoCleanup}
                  onCheckedChange={(checked) =>
                    setDraft((prev) =>
                      prev ? { ...prev, webdavAutoCleanup: checked } : prev,
                    )
                  }
                  disabled={saving}
                  aria-label="启用 WebDAV 远端过期自动清理"
                />
              </div>

              {draft.webdavAutoCleanup && parsedWebdavRetention && (
                <div
                  data-testid="webdav-auto-cleanup-notice"
                  className="flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3 py-2 text-[12px] text-[var(--foreground)]"
                >
                  <AlertTriangle
                    className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                    aria-hidden="true"
                  />
                  <span>
                    {!parsedWebdavRetention.valid
                      ? '请先输入有效的非负整数远端保留天数（大于 0 时远端自动清理才会生效）。'
                      : parsedWebdavRetention.value === 0
                        ? '当前远端保留天数为 0（永久保留），需设置大于 0 的天数后远端清理才会生效。'
                        : `已开启远端自动清理：超过 ${parsedWebdavRetention.value} 天的已核验归属远端副本将在清理周期中被删除；唯一未同步本地/暂存副本始终受保护。`}
                  </span>
                </div>
              )}
            </section>
          </div>

          {/* 3. 多节点 WebDAV 管理列表 */}
          <section
            aria-label="WebDAV 存储节点列表"
            className="space-y-3 rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="min-w-0 space-y-0.5">
                <div className="flex flex-wrap items-center gap-2">
                  <h2 className="text-[14px] font-semibold text-[var(--foreground)]">
                    WebDAV 存储节点
                  </h2>
                  <Badge variant="neutral" className="num-tabular">
                    共 {draft.nodes.length} 个 · 已启用 {enabledNodeCount} 个
                  </Badge>
                  {baseline.generation !== null && (
                    <span className="text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                      配置版本 v{baseline.generation}
                    </span>
                  )}
                </div>
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  历史图片与同步任务始终绑定原节点 ID；仍被引用的节点删除或跨位置修改将在保存时被保护拦截。
                </p>
              </div>

              <Button
                type="button"
                variant="primary"
                size="sm"
                disabled={saving}
                onClick={() =>
                  setNodeModalState({
                    open: true,
                    mode: 'create',
                    targetNode: null,
                  })
                }
              >
                <Plus className="size-3.5" aria-hidden="true" />
                <span>新增节点</span>
              </Button>
            </div>

            {draft.nodes.length === 0 ? (
              <EmptyState
                variant="quiet"
                tone="neutral"
                icon={<Server strokeWidth={1.75} />}
                title="暂未配置 WebDAV 节点"
                description="仅本地存储无需配置节点；如需开启双存储或 WebDAV 主存储，请点击右上角「新增节点」。"
              />
            ) : (
              <div className="space-y-2.5">
                {draft.nodes.map((node) => {
                  const isDefault = draft.defaultNodeId === node.id
                  const isTesting = testingNodeId === node.id
                  const testResult = nodeTestResults[node.id]
                  const needsCrossOriginPwd =
                    validation?.crossOriginPasswordNodeIds.has(node.id) ?? false
                  const hasNewPassword = !isBlankOrSentinelPassword(
                    node.password,
                  )

                  return (
                    <article
                      key={node.id}
                      data-testid={`webdav-node-card-${node.id}`}
                      className="flex flex-col gap-3 rounded-xl border border-[var(--border)] bg-[var(--canvas)]/55 p-3.5 lg:flex-row lg:items-start lg:justify-between"
                    >
                      <div className="min-w-0 flex-1 space-y-1.5">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="text-[13.5px] font-semibold text-[var(--foreground)]">
                            {node.name || node.id}
                          </span>
                          <code className="font-mono-tech rounded border border-[var(--border)] bg-[var(--card)] px-1.5 py-0.5 text-[11px] text-[var(--foreground)]">
                            {node.id}
                          </code>
                          {isDefault && <Badge variant="info">默认写入</Badge>}
                          <Badge variant={node.enabled ? 'normal' : 'disabled'}>
                            {node.enabled ? '已启用' : '已停用'}
                          </Badge>
                          {hasNewPassword ? (
                            <Badge variant="limited">新密码待保存</Badge>
                          ) : node.hasPassword ? (
                            <Badge variant="normal">已保存密码</Badge>
                          ) : (
                            <Badge variant="neutral">未设密码</Badge>
                          )}
                        </div>

                        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-[12px] text-[var(--muted-foreground)]">
                          <span className="min-w-0 break-all">
                            地址：
                            <code className="font-mono-tech text-[var(--foreground)]">
                              {node.url || '—'}
                            </code>
                          </span>
                          <span className="min-w-0 break-all">
                            根目录：
                            <code className="font-mono-tech text-[var(--foreground)]">
                              {node.rootPath || DEFAULT_WEBDAV_ROOT_PATH}
                            </code>
                          </span>
                          <span>
                            用户名：
                            <span className="text-[var(--foreground)]">
                              {node.username || '未填写'}
                            </span>
                          </span>
                        </div>

                        {needsCrossOriginPwd && (
                          <p
                            role="alert"
                            className="text-[11.5px] font-medium text-[var(--status-limited)]"
                          >
                            已跨源变更地址：请点击「编辑」输入明文新密码后再测试或保存。
                          </p>
                        )}

                        {testResult && (
                          <div
                            role="status"
                            className="mt-1.5 rounded-lg border border-[var(--border)] bg-[var(--card)] px-3 py-2 text-[12px]"
                          >
                            <div className="flex flex-wrap items-center gap-1.5 font-medium">
                              {testResult.ok ? (
                                <CheckCircle2
                                  className="size-3.5 text-[var(--status-normal)]"
                                  aria-hidden="true"
                                />
                              ) : (
                                <XCircle
                                  className="size-3.5 text-[var(--status-abnormal)]"
                                  aria-hidden="true"
                                />
                              )}
                              <span
                                className={
                                  testResult.ok
                                    ? 'text-[var(--status-normal)]'
                                    : 'text-[var(--status-abnormal)]'
                                }
                              >
                                {testResult.ok ? '连接测试成功' : '连接测试失败'}
                              </span>
                              {testResult.statusCode > 0 && (
                                <span className="text-[var(--muted-foreground)] num-tabular">
                                  · HTTP {testResult.statusCode}
                                </span>
                              )}
                              <span className="text-[var(--muted-foreground)]">
                                · 根目录
                                {testResult.rootExists ? '已存在' : '待创建'}
                              </span>
                              {testResult.latencyMs > 0 && (
                                <span className="text-[var(--muted-foreground)] num-tabular">
                                  · {testResult.latencyMs} ms
                                </span>
                              )}
                            </div>
                            {testResult.message && (
                              <p className="mt-0.5 break-all text-[11.5px] text-[var(--muted-foreground)]">
                                {testResult.message}
                              </p>
                            )}
                          </div>
                        )}
                      </div>

                      <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                        <Button
                          type="button"
                          variant="outline"
                          size="xs"
                          disabled={
                            saving ||
                            Boolean(testingNodeId) ||
                            typeof dataSource.testWebdavNode !== 'function'
                          }
                          onClick={() => void handleTestExistingNode(node)}
                        >
                          {isTesting ? (
                            <Loader2
                              className="size-3 animate-spin"
                              aria-hidden="true"
                            />
                          ) : (
                            <PlugZap className="size-3" aria-hidden="true" />
                          )}
                          <span>{isTesting ? '测试中…' : '测试连接'}</span>
                        </Button>

                        {!isDefault && (
                          <Button
                            type="button"
                            variant="outline"
                            size="xs"
                            disabled={saving || !node.enabled}
                            onClick={() => handleSetDefaultNode(node)}
                          >
                            <Star className="size-3" aria-hidden="true" />
                            <span>设为默认</span>
                          </Button>
                        )}

                        <Button
                          type="button"
                          variant="outline"
                          size="xs"
                          disabled={saving}
                          onClick={() => handleToggleNodeEnabled(node)}
                        >
                          <span>{node.enabled ? '停用' : '启用'}</span>
                        </Button>

                        <Button
                          type="button"
                          variant="outline"
                          size="xs"
                          disabled={saving}
                          onClick={() =>
                            setNodeModalState({
                              open: true,
                              mode: 'edit',
                              targetNode: node,
                            })
                          }
                        >
                          <Pencil className="size-3" aria-hidden="true" />
                          <span>编辑</span>
                        </Button>

                        <Button
                          type="button"
                          variant="outline"
                          size="xs"
                          disabled={saving}
                          onClick={() => setRemoveNodeTarget(node)}
                          className="text-[var(--status-abnormal)] hover:text-[var(--status-abnormal)]"
                        >
                          <Trash2 className="size-3" aria-hidden="true" />
                          <span>删除</span>
                        </Button>
                      </div>
                    </article>
                  )
                })}
              </div>
            )}
          </section>

          {/* 4. 唯一底部 .dk-dirty-bar 保存/放弃栏 */}
          <DirtySaveBar
            dirty={isDirty}
            count={dirtyCount}
            pending={saving}
            disabled={!validation?.valid}
            submitLabel={saving ? '保存中…' : '保存配置'}
            onReset={handleResetDraft}
            onSubmit={() => void handleSave()}
          />
        </>
      ) : null}

      {/* 新增/编辑 WebDAV 节点弹窗 */}
      <WebdavNodeEditorDialog
        open={nodeModalState.open}
        mode={nodeModalState.mode}
        initialNode={nodeModalState.targetNode}
        savedBaselineNode={
          nodeModalState.targetNode
            ? baselineNodeById.get(nodeModalState.targetNode.id)
            : undefined
        }
        existingNodes={draft?.nodes ?? []}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) {
            setNodeModalState({ open: false, mode: 'create', targetNode: null })
          }
        }}
        onSubmit={handleNodeModalSubmit}
      />

      {/* 删除节点确认弹窗 */}
      <ConfirmActionDialog
        open={removeNodeTarget !== null}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) setRemoveNodeTarget(null)
        }}
        title="移除 WebDAV 存储节点"
        description={
          removeNodeTarget
            ? `确定从草稿中移除节点「${removeNodeTarget.name || removeNodeTarget.id}」（${removeNodeTarget.id}）吗？`
            : ''
        }
        warningNote="若该节点仍有关联图片或同步任务，提交保存时服务端将返回 409 node_in_use 拒绝删除以保护既有副本引用。"
        confirmLabel="确认移除"
        confirmVariant="destructive"
        onConfirm={handleConfirmRemoveNode}
      />

      {/* 离页守卫确认弹窗 */}
      <ConfirmActionDialog {...guard.dialogProps} />
    </div>
  )
}

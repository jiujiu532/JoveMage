import * as React from 'react'
import { useRouter } from '@tanstack/react-router'
import {
  AlertCircle,
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  Copy,
  Download,
  ExternalLink,
  Image as ImageIcon,
  Images,
  Info,
  Loader2,
  Play,
  ShieldAlert,
  SlidersHorizontal,
  Sparkles,
  StopCircle,
  Wand2,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError, toConsoleErrorInfo } from '@/api/http'
import { MicroCopyButton } from '@/components/console/CollapsibleErrorBar'
import { ConfirmActionDialog } from '@/components/console/ConfirmActionDialog'
import { EmptyState } from '@/components/console/EmptyState'
import {
  PrivateMediaImage,
  buildCopyablePrivateMediaLink,
  downloadPrivateMedia,
} from '@/components/console/PrivateMediaImage'
import { RefreshIconButton } from '@/components/console/RefreshIconButton'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import {
  SearchableSelect,
  type SearchableSelectOption,
} from '@/components/ui/searchable-select'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@/components/ui/segmented-control'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import type {
  AccountRouteLine,
  ChannelCatalogSnapshot,
  ConsoleErrorInfo,
  DiagnosticImageInput,
  DiagnosticImageResult,
  ModelCatalogLineItem,
  ModelCatalogSnapshot,
} from '@/contracts/console'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useUnsavedGuard } from '@/hooks/useUnsavedGuard'
import {
  DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES,
  getUtf8ByteLength,
  validateDiagnosticEditFiles,
  validateDiagnosticSubmission,
  type DiagnosticOperation,
  type DiagnosticResponseFormat,
} from '@/lib/diagnosticValidation'
import { formatChannelLabel, formatRouteLineLabel } from '@/lib/formatters'
import { useConsoleReturnRestore } from '@/lib/consoleHandoff'
import { buildPrivateMediaLogicalPathFromRel } from '@/lib/mediaPaths'
import { consumeOpsHandoff } from '@/lib/opsHandoff'
import { parsePendingVerificationsPageSize } from '@/lib/preferences'
import type { AccountChannel } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { DebugViewTabs, type DebugActiveTab } from './DebugViewTabs'
import { DiagnosticEditDropzone } from './DiagnosticEditDropzone'
import {
  PendingVerificationsWorkspace,
  type PendingFocusRequest,
  type PendingRestoreScope,
  type PendingVerificationsWorkspaceHandle,
} from './PendingVerificationsWorkspace'
import {
  DIAGNOSTIC_QUALITY_OPTIONS,
  DIAGNOSTIC_RESPONSE_FORMAT_OPTIONS,
  DIAGNOSTIC_SIZE_OPTIONS,
  OPTIONAL_SELECT_DEFAULT,
  buildDiagnosticCatalogView,
  buildSafeInlineDataUrlFromBase64,
  checkDiagnosticSelectionAgainstCatalog,
  classifyDiagnosticFailure,
  copyTextToClipboard,
  createSafeLocalPreviewUrl,
  downloadInlineBase64Image,
  formatCatalogLineShortTitle,
  formatCatalogLineTitle,
  formatElapsedMs,
  formatLineDisplayName,
  lineStatusLabel,
  pickDefaultDiagnosticSelection,
  probeLocalImageDimensions,
  revokeSafeLocalPreviewUrl,
  type DiagnosticFailureState,
  type DiagnosticLocalFileItem,
} from './diagnosticsHelpers'

/** 提示词 UTF-8 字节计数显露阈值：达到 75%（24,576 字节）或超限时才柔和展示，默认零工程师恐吓 */
const PROMPT_BYTE_WARN_THRESHOLD = Math.floor(
  DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES * 0.75,
)

const STAGE_DOT_MATRIX_STYLE: React.CSSProperties = {
  backgroundImage:
    'radial-gradient(circle, color-mix(in srgb, var(--foreground) 11%, transparent) 1px, transparent 1px)',
  backgroundSize: '16px 16px',
}

export interface DebugCenterPageHandle {
  focusPendingTask: (taskId: string) => void
}

export interface DebugCenterPageProps {
  /** 受控子页签（由路由外壳挂载于 ConsoleShell 页头右侧时传入）；未传时内部自管 */
  activeTab?: DebugActiveTab
  /** 子页签变更回调（点击页签、消费跨页交接、focusPendingTask 或失败指引跳转时触发） */
  onTabChange?: (next: DebugActiveTab) => void
  /** 向路由外壳同步待核验真实积压总数（供页头右侧徽标展示） */
  onPendingCountChange?: (count: number | null) => void
  /** 由路由外壳挂载页头右侧 DebugViewTabs 时传 true，避免正文重复渲染 */
  hideInlineTabs?: boolean
  /** 对 source === 'image_task' 的待核验行或诊断成功任务打开共享任务详情弹窗 */
  onOpenTaskDetail?: (taskId: string) => void
  /** 诊断失败且无权威任务号时引导管理员前往 /logs 人工核对 */
  onNavigateToImageTasks?: () => void
  /** 诊断成功产物点击在图库定位（写入一次性 gallery_task 交接并跳转 /gallery） */
  onOpenTaskInGallery?: (taskId: string, imageIndex?: number) => void
  /** C04 J13：待核验人工裁决审计历史跳转至 `/task-logs` */
  onViewResolutionHistory?: (taskId: string) => void | Promise<unknown>
}

/** 1200s 单图测试执行期间接入统一离页守卫（仅在存在 TanStack Router 上下文时挂载） */
function DiagnosticSubmittingGuard({
  active,
  bypass,
  onDiscard,
}: {
  active: boolean
  bypass: boolean
  onDiscard: () => void
}) {
  const { auth } = useConsoleServices()
  const guard = useUnsavedGuard({
    active,
    bypass,
    shouldBypass: () => !auth.getSession().authenticated,
    onDiscard,
    dialog: {
      title: '单图测试仍在执行中',
      description:
        '当前生成测试正在等待上游返回，离开页面将中止浏览器本地等待，但不会撤销服务端可能已受理的生图请求。',
      warningNote:
        '离开后请前往「待核验」或「图片任务」核实本次请求状态，避免重复扣费。',
      confirmLabel: '离开并中止等待',
      cancelLabel: '继续等待',
      confirmVariant: 'destructive',
    },
  })

  return <ConfirmActionDialog {...guard.dialogProps} />
}

function DebugCenterWorkspace({
  sessionEpoch,
  authenticated,
  activeTab: controlledTab,
  onTabChange,
  onPendingCountChange,
  hideInlineTabs = false,
  focusHandlerRef,
  onOpenTaskDetail,
  onNavigateToImageTasks,
  onOpenTaskInGallery,
  onViewResolutionHistory,
}: DebugCenterPageProps & {
  sessionEpoch: number
  authenticated: boolean
  focusHandlerRef: React.MutableRefObject<((taskId: string) => void) | null>
}) {
  const { dataSource } = useConsoleServices()
  const routerContext = useRouter({ warn: false })
  const canRunDiagnostic = typeof dataSource.runDiagnosticImage === 'function'
  const canFetchCatalogs =
    authenticated &&
    typeof dataSource.getModelCatalog === 'function' &&
    typeof dataSource.getChannelCatalog === 'function'
  const canFetchPendingCount =
    authenticated && typeof dataSource.listPendingVerifications === 'function'

  // -------------------------------------------------------------------------
  // 0. 页签切换、待核验积压数预取与跨页/详情聚焦协调
  // -------------------------------------------------------------------------
  const [internalTab, setInternalTab] =
    React.useState<DebugActiveTab>('diagnose')
  const effectiveTab: DebugActiveTab = controlledTab ?? internalTab

  const [pendingCount, setPendingCount] = React.useState<number | null>(null)
  const [pendingFocusRequest, setPendingFocusRequest] =
    React.useState<PendingFocusRequest | null>(null)
  const [pendingRestoreScope, setPendingRestoreScope] =
    React.useState<PendingRestoreScope | null>(null)
  const [pendingReturnTarget, setPendingReturnTarget] = React.useState<{
    tab: DebugActiveTab
  } | null>(null)
  const [pendingListSettled, setPendingListSettled] = React.useState(false)
  const [prevEffectiveTab, setPrevEffectiveTab] =
    React.useState<DebugActiveTab>(effectiveTab)
  if (prevEffectiveTab !== effectiveTab) {
    setPrevEffectiveTab(effectiveTab)
    if (effectiveTab === 'diagnose') {
      setPendingFocusRequest(null)
      setPendingRestoreScope(null)
    }
  }

  const pendingWorkspaceRef =
    React.useRef<PendingVerificationsWorkspaceHandle | null>(null)
  const mountedRef = React.useRef(true)
  const pendingCountAbortRef = React.useRef<AbortController | null>(null)
  const pendingCountSeqRef = React.useRef(0)
  const consumedInitialHandoffRef = React.useRef(false)
  const focusSeqRef = React.useRef(0)
  const effectiveTabRef = React.useRef<DebugActiveTab>(effectiveTab)
  const onTabChangeRef = React.useRef(onTabChange)
  const onPendingCountChangeRef = React.useRef(onPendingCountChange)

  React.useEffect(() => {
    effectiveTabRef.current = effectiveTab
    onTabChangeRef.current = onTabChange
    onPendingCountChangeRef.current = onPendingCountChange
  }, [effectiveTab, onTabChange, onPendingCountChange])

  const switchTab = React.useCallback((next: DebugActiveTab) => {
    setInternalTab(next)
    onTabChangeRef.current?.(next)
  }, [])

  const syncPendingCount = React.useCallback((next: number | null) => {
    setPendingCount(next)
    onPendingCountChangeRef.current?.(next)
  }, [])

  // 轻量只读获取待核验总数（绝不阻断主表单，绝不将列表项或 resolutionToken 写入状态或缓存）
  const fetchPendingCountSummary = React.useCallback(async () => {
    if (
      !canFetchPendingCount ||
      typeof dataSource.listPendingVerifications !== 'function'
    ) {
      return
    }
    pendingCountAbortRef.current?.abort()
    const controller = new AbortController()
    pendingCountAbortRef.current = controller
    const seq = pendingCountSeqRef.current + 1
    pendingCountSeqRef.current = seq

    try {
      const res = await dataSource.listPendingVerifications(
        { page: 1, pageSize: 20 },
        controller.signal,
      )
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        seq !== pendingCountSeqRef.current
      ) {
        return
      }
      // 仅提取 total 计数，立即丢弃 items 保持 resolutionToken 严格隔离
      syncPendingCount(res.total)
    } catch {
      // 计数预取失败静默降级，绝不阻断主表单操作
    } finally {
      if (pendingCountAbortRef.current === controller) {
        pendingCountAbortRef.current = null
      }
    }
  }, [canFetchPendingCount, dataSource, syncPendingCount])

  const handleFocusPendingTask = React.useCallback(
    (taskId: string, source: 'handoff' | 'focus' = 'focus') => {
      focusSeqRef.current += 1
      const req: PendingFocusRequest = {
        taskId,
        seq: focusSeqRef.current,
        source,
      }
      if (
        effectiveTabRef.current === 'pending' &&
        pendingWorkspaceRef.current
      ) {
        setPendingFocusRequest(null)
        pendingWorkspaceRef.current.focusTask(taskId, source)
      } else {
        setPendingFocusRequest(req)
        switchTab('pending')
      }
    },
    [switchTab],
  )

  React.useLayoutEffect(() => {
    focusHandlerRef.current = (taskId: string) =>
      handleFocusPendingTask(taskId, 'focus')
    return () => {
      focusHandlerRef.current = null
    }
  }, [focusHandlerRef, handleFocusPendingTask])

  const handleManualTabChange = React.useCallback(
    (next: DebugActiveTab) => {
      if (next === effectiveTabRef.current) return
      setPendingFocusRequest(null)
      setPendingRestoreScope(null)
      setPendingReturnTarget(null)
      switchTab(next)
    },
    [switchTab],
  )

  const handleGoToPendingTab = React.useCallback(() => {
    setPendingFocusRequest(null)
    switchTab('pending')
  }, [switchTab])

  const handleConsumePendingFocus = React.useCallback((seq: number) => {
    setPendingFocusRequest((current) =>
      current?.seq === seq ? null : current,
    )
  }, [])

  // -------------------------------------------------------------------------
  // 1. 实时模型目录与渠道能力（绝不以静态 17 模型兜底，支持 BFCache pageshow 恢复）
  // -------------------------------------------------------------------------
  const catalogAbortRef = React.useRef<AbortController | null>(null)
  const catalogReqSeqRef = React.useRef(0)
  const hasInitializedSelectionRef = React.useRef(false)

  const [modelCatalog, setModelCatalog] =
    React.useState<ModelCatalogSnapshot | null>(null)
  const [channelCatalog, setChannelCatalog] =
    React.useState<ChannelCatalogSnapshot | null>(null)
  const [catalogLoaded, setCatalogLoaded] = React.useState(false)
  const [catalogFetchPhase, setCatalogFetchPhase] = React.useState<
    'idle' | 'loading' | 'aborted' | 'settled'
  >(() => (canFetchCatalogs ? 'loading' : 'idle'))
  const [catalogManualLoading, setCatalogManualLoading] = React.useState(false)
  const [catalogError, setCatalogError] =
    React.useState<ConsoleErrorInfo | null>(null)

  const catalogLoading = catalogManualLoading || catalogFetchPhase === 'loading'

  // 同会话返回上下文恢复（例如从 J13 /task-logs 返回时切回「待核验」页签，待数据渲染后再恢复滚动与焦点）
  const debugReturnDomReady = React.useMemo(() => {
    if (!pendingReturnTarget) return true
    if (pendingReturnTarget.tab === 'pending') {
      return effectiveTab === 'pending' && pendingListSettled
    }
    return (
      effectiveTab === 'diagnose' &&
      (!canFetchCatalogs || catalogFetchPhase !== 'loading')
    )
  }, [
    pendingReturnTarget,
    effectiveTab,
    pendingListSettled,
    canFetchCatalogs,
    catalogFetchPhase,
  ])

  useConsoleReturnRestore('/debug', {
    sessionEpoch,
    ready: authenticated,
    domReady: debugReturnDomReady,
    onRestoreSnapshot: (snapshot) => {
      const targetTab: DebugActiveTab =
        snapshot.filters.tab === 'pending' ? 'pending' : 'diagnose'
      setPendingReturnTarget({ tab: targetTab })
      if (targetTab === 'pending') {
        const nextChannel =
          snapshot.filters.channel === 'chatgpt' ||
          snapshot.filters.channel === 'vivify' ||
          snapshot.filters.channel === 'igly'
            ? snapshot.filters.channel
            : 'all'
        const nextPage =
          typeof snapshot.page === 'number' && snapshot.page >= 1
            ? snapshot.page
            : 1
        const nextPageSize =
          snapshot.pageSize !== undefined
            ? (parsePendingVerificationsPageSize(snapshot.pageSize) ??
              undefined)
            : undefined
        const restoreScope: PendingRestoreScope = {
          channel: nextChannel,
          page: nextPage,
          ...(nextPageSize !== undefined ? { pageSize: nextPageSize } : {}),
        }
        if (
          effectiveTabRef.current === 'pending' &&
          pendingWorkspaceRef.current
        ) {
          pendingWorkspaceRef.current.restoreScope(restoreScope)
        } else {
          setPendingListSettled(false)
          setPendingRestoreScope(restoreScope)
          switchTab('pending')
        }
      } else if (effectiveTabRef.current !== 'diagnose') {
        switchTab('diagnose')
      }
    },
  })

  React.useEffect(() => {
    if (!pendingReturnTarget || !debugReturnDomReady) return
    let cancelled = false
    void Promise.resolve().then(() => {
      if (!cancelled) setPendingReturnTarget(null)
    })
    return () => {
      cancelled = true
    }
  }, [pendingReturnTarget, debugReturnDomReady])

  // -------------------------------------------------------------------------
  // 2. 单图测试请求参数（纯内存驻留，严禁写入 URL / history / Storage）
  // -------------------------------------------------------------------------
  const [selectedChannel, setSelectedChannel] = React.useState<
    AccountChannel | ''
  >('')
  const [selectedModel, setSelectedModel] = React.useState<string>('')
  const [preselectedLineHint, setPreselectedLineHint] =
    React.useState<AccountRouteLine | null>(null)
  const [operation, setOperation] =
    React.useState<DiagnosticOperation>('generate')
  const [operationNotice, setOperationNotice] = React.useState<string | null>(
    null,
  )
  const [prompt, setPrompt] = React.useState<string>('')
  const [size, setSize] = React.useState<string>(OPTIONAL_SELECT_DEFAULT)
  const [quality, setQuality] = React.useState<string>(OPTIONAL_SELECT_DEFAULT)
  const [responseFormat, setResponseFormat] =
    React.useState<DiagnosticResponseFormat>('b64_json')
  const [paramsPopoverOpen, setParamsPopoverOpen] = React.useState(false)
  const [confirmQuotaConsumption, setConfirmQuotaConsumption] =
    React.useState<boolean>(false)

  // 结果未知防重提软锁（用户需勾选确认已核查或更换条件才可再次发起）
  const [unknownOutcomeLocked, setUnknownOutcomeLocked] =
    React.useState<boolean>(false)
  const [unknownOutcomeAck, setUnknownOutcomeAck] =
    React.useState<boolean>(false)

  // 编辑模式参考图（保序 1–16 张）与独立蒙版槽（纯内存驻留）
  const localFileSeqRef = React.useRef(0)
  const editImagesRef = React.useRef<DiagnosticLocalFileItem[]>([])
  const editMaskRef = React.useRef<DiagnosticLocalFileItem | null>(null)

  const [editImages, setEditImages] = React.useState<DiagnosticLocalFileItem[]>(
    [],
  )
  const [editMask, setEditMask] =
    React.useState<DiagnosticLocalFileItem | null>(null)

  React.useEffect(() => {
    editImagesRef.current = editImages
  }, [editImages])

  React.useEffect(() => {
    editMaskRef.current = editMask
  }, [editMask])

  // -------------------------------------------------------------------------
  // 3. 单飞提交锁与测试结果 / 失败指引状态
  // -------------------------------------------------------------------------
  const submittingRef = React.useRef(false)
  const submitAbortRef = React.useRef<AbortController | null>(null)
  const downloadAbortRef = React.useRef<AbortController | null>(null)
  const [isSubmitting, setIsSubmitting] = React.useState(false)
  const [lastResult, setLastResult] =
    React.useState<DiagnosticImageResult | null>(null)
  const [lastFailure, setLastFailure] =
    React.useState<DiagnosticFailureState | null>(null)
  const [downloadingIndex, setDownloadingIndex] = React.useState<number | null>(
    null,
  )

  const catalogView = React.useMemo(
    () => buildDiagnosticCatalogView(modelCatalog, channelCatalog),
    [modelCatalog, channelCatalog],
  )

  const currentChannelGroup = React.useMemo(
    () =>
      catalogView.channels.find((ch) => ch.channelId === selectedChannel) ??
      null,
    [catalogView.channels, selectedChannel],
  )

  const currentChannelSupportsEdit = Boolean(
    currentChannelGroup?.enabled && currentChannelGroup.supportsEdit,
  )

  const selectionCheck = React.useMemo(
    () =>
      checkDiagnosticSelectionAgainstCatalog({
        catalogError,
        catalogLoaded,
        catalogView,
        channelId: selectedChannel,
        model: selectedModel,
      }),
    [catalogError, catalogLoaded, catalogView, selectedChannel, selectedModel],
  )

  const releaseAllEditFiles = React.useCallback(() => {
    for (const item of editImagesRef.current) {
      revokeSafeLocalPreviewUrl(item.previewUrl)
    }
    if (editMaskRef.current) {
      revokeSafeLocalPreviewUrl(editMaskRef.current.previewUrl)
    }
    editImagesRef.current = []
    editMaskRef.current = null
    setEditImages([])
    setEditMask(null)
  }, [])

  const resetQuotaConfirmation = React.useCallback(() => {
    setConfirmQuotaConsumption(false)
  }, [])

  const clearUnknownOutcomeLock = React.useCallback(() => {
    setUnknownOutcomeLocked(false)
    setUnknownOutcomeAck(false)
  }, [])

  // 并行拉取实时模型目录与渠道能力（所有 setState 仅在异步回调中完成）
  const applyCatalogFetchSuccess = React.useCallback(
    (
      nextModels: ModelCatalogSnapshot,
      nextChannels: ChannelCatalogSnapshot,
    ) => {
      const nextView = buildDiagnosticCatalogView(nextModels, nextChannels)
      setModelCatalog(nextModels)
      setChannelCatalog(nextChannels)
      setCatalogLoaded(true)
      setCatalogFetchPhase('settled')
      setCatalogError(null)

      if (!hasInitializedSelectionRef.current) {
        hasInitializedSelectionRef.current = true
        const picked = pickDefaultDiagnosticSelection(nextView, nextModels)
        setSelectedChannel(picked.channelId)
        setSelectedModel(picked.model)
      } else {
        // 刷新后重置耗额确认，防止模型热变更或渠道调整后误用旧确认直接提交
        setConfirmQuotaConsumption(false)
      }
    },
    [],
  )

  const reloadCatalogs = React.useCallback(
    async (options: { isManual: boolean }) => {
      if (
        !authenticated ||
        typeof dataSource.getModelCatalog !== 'function' ||
        typeof dataSource.getChannelCatalog !== 'function'
      ) {
        return
      }
      catalogAbortRef.current?.abort()
      const controller = new AbortController()
      catalogAbortRef.current = controller
      const seq = catalogReqSeqRef.current + 1
      catalogReqSeqRef.current = seq

      if (options.isManual) {
        setCatalogManualLoading(true)
      } else {
        setCatalogFetchPhase('loading')
      }
      setCatalogError(null)

      try {
        const [nextModels, nextChannels] = await Promise.all([
          dataSource.getModelCatalog(controller.signal),
          dataSource.getChannelCatalog(controller.signal),
        ])
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          seq !== catalogReqSeqRef.current
        ) {
          return
        }
        applyCatalogFetchSuccess(nextModels, nextChannels)
      } catch (err) {
        if (
          !mountedRef.current ||
          isAbortError(err) ||
          controller.signal.aborted ||
          seq !== catalogReqSeqRef.current
        ) {
          return
        }
        setCatalogFetchPhase('settled')
        setCatalogError(toConsoleErrorInfo(err))
        setConfirmQuotaConsumption(false)
      } finally {
        if (mountedRef.current && seq === catalogReqSeqRef.current) {
          if (options.isManual) {
            setCatalogManualLoading(false)
          }
          setCatalogFetchPhase((prev) => (prev === 'loading' ? 'settled' : prev))
        }
      }
    },
    [applyCatalogFetchSuccess, authenticated, dataSource],
  )

  const handleRefreshCatalogs = React.useCallback(
    () => reloadCatalogs({ isManual: true }),
    [reloadCatalogs],
  )

  // 首次进入加载实时目录
  React.useEffect(() => {
    if (
      !canFetchCatalogs ||
      typeof dataSource.getModelCatalog !== 'function' ||
      typeof dataSource.getChannelCatalog !== 'function'
    ) {
      return
    }
    catalogAbortRef.current?.abort()
    const controller = new AbortController()
    catalogAbortRef.current = controller
    const seq = catalogReqSeqRef.current + 1
    catalogReqSeqRef.current = seq

    Promise.all([
      dataSource.getModelCatalog(controller.signal),
      dataSource.getChannelCatalog(controller.signal),
    ])
      .then(([nextModels, nextChannels]) => {
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          seq !== catalogReqSeqRef.current
        ) {
          return
        }
        applyCatalogFetchSuccess(nextModels, nextChannels)
      })
      .catch((err: unknown) => {
        if (
          !mountedRef.current ||
          isAbortError(err) ||
          controller.signal.aborted ||
          seq !== catalogReqSeqRef.current
        ) {
          return
        }
        setCatalogFetchPhase('settled')
        setCatalogError(toConsoleErrorInfo(err))
        setConfirmQuotaConsumption(false)
      })

    return () => {
      controller.abort()
    }
  }, [applyCatalogFetchSuccess, canFetchCatalogs, dataSource])

  // 首次进入：轻量预取待核验总数 + 自动消费一次性 pending_task 内存交接
  React.useEffect(() => {
    if (!authenticated) return

    let controller: AbortController | null = null
    if (
      canFetchPendingCount &&
      typeof dataSource.listPendingVerifications === 'function'
    ) {
      pendingCountAbortRef.current?.abort()
      controller = new AbortController()
      pendingCountAbortRef.current = controller
      const seq = pendingCountSeqRef.current + 1
      pendingCountSeqRef.current = seq

      dataSource
        .listPendingVerifications({ page: 1, pageSize: 20 }, controller.signal)
        .then((res) => {
          if (
            !mountedRef.current ||
            controller?.signal.aborted ||
            seq !== pendingCountSeqRef.current
          ) {
            return
          }
          // 仅提取 total 计数，立即丢弃 items 保持 resolutionToken 严格隔离
          syncPendingCount(res.total)
        })
        .catch(() => {
          // 计数预取失败静默降级，绝不阻断主表单操作
        })
        .finally(() => {
          if (pendingCountAbortRef.current === controller) {
            pendingCountAbortRef.current = null
          }
        })
    }

    if (!consumedInitialHandoffRef.current) {
      consumedInitialHandoffRef.current = true
      const handoff = consumeOpsHandoff('pending_task', sessionEpoch)
      if (handoff) {
        queueMicrotask(() => {
          if (!mountedRef.current) return
          handleFocusPendingTask(handoff.taskId, 'handoff')
        })
      }
    }

    return () => {
      controller?.abort()
    }
  }, [
    authenticated,
    canFetchPendingCount,
    dataSource,
    handleFocusPendingTask,
    sessionEpoch,
    syncPendingCount,
  ])

  // 卸载 / pagehide 清敏 + pageshow(persisted=true) BFCache 恢复（根治 catalogLoading 死锁）
  React.useEffect(() => {
    mountedRef.current = true
    const handlePageHide = () => {
      catalogAbortRef.current?.abort()
      pendingCountAbortRef.current?.abort()
      submitAbortRef.current?.abort()
      downloadAbortRef.current?.abort()
      downloadAbortRef.current = null
      submittingRef.current = false
      setIsSubmitting(false)
      setDownloadingIndex(null)
      setCatalogManualLoading(false)
      setCatalogFetchPhase((prev) => (prev === 'loading' ? 'aborted' : prev))
      setParamsPopoverOpen(false)
      setPendingFocusRequest(null)
      setPendingRestoreScope(null)
      setPendingReturnTarget(null)
      setConfirmQuotaConsumption(false)
      setUnknownOutcomeLocked(false)
      setUnknownOutcomeAck(false)
      setLastResult(null)
      setLastFailure(null)
      releaseAllEditFiles()
    }
    const handlePageShow = (event: PageTransitionEvent) => {
      if (!event.persisted || !mountedRef.current) return
      submittingRef.current = false
      setIsSubmitting(false)
      setDownloadingIndex(null)
      setCatalogManualLoading(false)
      setCatalogError(null)
      setConfirmQuotaConsumption(false)
      void reloadCatalogs({ isManual: false })
      void fetchPendingCountSummary()
    }
    window.addEventListener('pagehide', handlePageHide)
    window.addEventListener('pageshow', handlePageShow)
    return () => {
      mountedRef.current = false
      window.removeEventListener('pagehide', handlePageHide)
      window.removeEventListener('pageshow', handlePageShow)
      catalogAbortRef.current?.abort()
      pendingCountAbortRef.current?.abort()
      submitAbortRef.current?.abort()
      downloadAbortRef.current?.abort()
      downloadAbortRef.current = null
      submittingRef.current = false
      releaseAllEditFiles()
    }
  }, [fetchPendingCountSummary, releaseAllEditFiles, reloadCatalogs])

  // -------------------------------------------------------------------------
  // 参数切换与多参考图/蒙版管理
  // 降摩擦：仅在切换渠道、模型、操作模式或提交完成后重置耗额勾选，修改提示词或尺寸/画质/格式不重置
  // -------------------------------------------------------------------------
  const applyChannelSwitch = React.useCallback(
    (
      nextChannel: AccountChannel,
      preferredModel?: string,
      hintLine?: AccountRouteLine | null,
    ) => {
      const targetGroup = catalogView.channels.find(
        (ch) => ch.channelId === nextChannel,
      )
      const nextModel =
        preferredModel && targetGroup?.models.includes(preferredModel)
          ? preferredModel
          : (targetGroup?.models[0] ?? '')

      setSelectedChannel(nextChannel)
      setSelectedModel(nextModel)
      setPreselectedLineHint(hintLine ?? null)
      resetQuotaConfirmation()
      clearUnknownOutcomeLock()

      const nextSupportsEdit = Boolean(
        targetGroup?.enabled && targetGroup.supportsEdit,
      )
      if (!nextSupportsEdit && operation === 'edit') {
        setOperation('generate')
        releaseAllEditFiles()
        setOperationNotice(
          `渠道「${targetGroup?.label ?? formatChannelLabel(nextChannel)}」仅支持文生图，已自动切换回文生图模式并清空编辑附件。`,
        )
      } else {
        setOperationNotice(null)
      }
    },
    [
      catalogView.channels,
      clearUnknownOutcomeLock,
      operation,
      releaseAllEditFiles,
      resetQuotaConfirmation,
    ],
  )

  const handleSelectCatalogLine = (line: ModelCatalogLineItem) => {
    if (isSubmitting) return
    const targetGroup = catalogView.channels.find(
      (ch) => ch.channelId === line.channelId,
    )
    if (!targetGroup || !targetGroup.enabled || targetGroup.models.length === 0) {
      toast.info(
        `${formatCatalogLineTitle(line)} 当前${lineStatusLabel(line.status)}且暂无实时可用模型，请先检查配置后刷新目录。`,
      )
      return
    }
    const preferredModel =
      line.models.find((m) => targetGroup.models.includes(m)) ??
      targetGroup.models[0]
    applyChannelSwitch(line.channelId, preferredModel, line.lineId)
  }

  const handleChannelSelectChange = (nextRaw: string) => {
    if (nextRaw !== 'chatgpt' && nextRaw !== 'vivify' && nextRaw !== 'igly') {
      return
    }
    applyChannelSwitch(nextRaw, undefined, null)
  }

  const handleModelSelectChange = (nextModel: string) => {
    setSelectedModel(nextModel)
    setPreselectedLineHint(null)
    resetQuotaConfirmation()
    clearUnknownOutcomeLock()
  }

  const handleOperationChange = (nextOp: DiagnosticOperation) => {
    if (nextOp === operation) return
    if (nextOp === 'edit' && !currentChannelSupportsEdit) {
      setOperationNotice(
        `当前渠道仅支持文生图，请切换至 ChatGPT 后使用参考图编辑。`,
      )
      return
    }
    setOperation(nextOp)
    setOperationNotice(null)
    resetQuotaConfirmation()
    clearUnknownOutcomeLock()
    if (nextOp === 'generate') {
      releaseAllEditFiles()
    }
  }

  const handleApplyFirstAvailableModel = () => {
    const picked = pickDefaultDiagnosticSelection(catalogView, modelCatalog)
    if (!picked.channelId || !picked.model) return
    applyChannelSwitch(picked.channelId, picked.model, null)
  }

  const handleAddEditImages = (files: File[]) => {
    if (files.length === 0 || isSubmitting) return
    clearUnknownOutcomeLock()

    const createdItems: DiagnosticLocalFileItem[] = files.map((file) => {
      localFileSeqRef.current += 1
      return {
        localId: `img-${localFileSeqRef.current}`,
        file,
        previewUrl: createSafeLocalPreviewUrl(file),
        width: null,
        height: null,
        probing: true,
        decodeError: null,
      }
    })

    setEditImages((prev) => [...prev, ...createdItems])

    for (const item of createdItems) {
      void probeLocalImageDimensions(item.file).then((probe) => {
        if (!mountedRef.current) return
        setEditImages((prev) =>
          prev.map((entry) =>
            entry.localId === item.localId
              ? {
                  ...entry,
                  width: probe.width,
                  height: probe.height,
                  decodeError: probe.decodeError,
                  probing: false,
                }
              : entry,
          ),
        )
      })
    }
  }

  const handleRemoveEditImage = (localId: string) => {
    if (isSubmitting) return
    clearUnknownOutcomeLock()
    setEditImages((prev) => {
      const target = prev.find((item) => item.localId === localId)
      if (target) revokeSafeLocalPreviewUrl(target.previewUrl)
      return prev.filter((item) => item.localId !== localId)
    })
  }

  const handleMoveEditImage = (fromIndex: number, toIndex: number) => {
    if (isSubmitting) return
    if (fromIndex === toIndex) return
    clearUnknownOutcomeLock()
    setEditImages((prev) => {
      if (
        fromIndex < 0 ||
        fromIndex >= prev.length ||
        toIndex < 0 ||
        toIndex >= prev.length
      ) {
        return prev
      }
      const next = [...prev]
      const [moved] = next.splice(fromIndex, 1)
      if (!moved) return prev
      next.splice(toIndex, 0, moved)
      return next
    })
  }

  const handleClearEditImages = () => {
    if (isSubmitting) return
    clearUnknownOutcomeLock()
    setEditImages((prev) => {
      for (const item of prev) {
        revokeSafeLocalPreviewUrl(item.previewUrl)
      }
      return []
    })
  }

  const handleSetEditMask = (file: File | null) => {
    if (isSubmitting) return
    clearUnknownOutcomeLock()
    if (!file) {
      setEditMask((prev) => {
        if (prev) revokeSafeLocalPreviewUrl(prev.previewUrl)
        return null
      })
      return
    }

    localFileSeqRef.current += 1
    const nextLocalId = `mask-${localFileSeqRef.current}`
    const nextItem: DiagnosticLocalFileItem = {
      localId: nextLocalId,
      file,
      previewUrl: createSafeLocalPreviewUrl(file),
      width: null,
      height: null,
      probing: true,
      decodeError: null,
    }

    setEditMask((prev) => {
      if (prev) revokeSafeLocalPreviewUrl(prev.previewUrl)
      return nextItem
    })

    void probeLocalImageDimensions(file).then((probe) => {
      if (!mountedRef.current) return
      setEditMask((prev) =>
        prev && prev.localId === nextLocalId
          ? {
              ...prev,
              width: probe.width,
              height: probe.height,
              decodeError: probe.decodeError,
              probing: false,
            }
          : prev,
      )
    })
  }

  // -------------------------------------------------------------------------
  // 前置校验计算（复用 @/lib/diagnosticValidation 纯函数）
  // -------------------------------------------------------------------------
  const promptByteLength = React.useMemo(
    () => getUtf8ByteLength(prompt.trim()),
    [prompt],
  )
  const promptTooLong = promptByteLength > DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES
  const showPromptByteCounter =
    promptByteLength >= PROMPT_BYTE_WARN_THRESHOLD || promptTooLong

  const isProbingAnyFile = React.useMemo(
    () =>
      operation === 'edit' &&
      (editImages.some((item) => item.probing) || Boolean(editMask?.probing)),
    [editImages, editMask, operation],
  )

  const editImageCandidates = React.useMemo(
    () =>
      editImages.map((item) => ({
        name: item.file.name,
        size: item.file.size,
        type: item.file.type,
        width: item.probing ? undefined : item.width,
        height: item.probing ? undefined : item.height,
        decodeError: item.probing ? null : item.decodeError,
      })),
    [editImages],
  )

  const editMaskCandidate = React.useMemo(
    () =>
      editMask
        ? {
            name: editMask.file.name,
            size: editMask.file.size,
            type: editMask.file.type,
            width: editMask.probing ? undefined : editMask.width,
            height: editMask.probing ? undefined : editMask.height,
            decodeError: editMask.probing ? null : editMask.decodeError,
          }
        : null,
    [editMask],
  )

  const effectiveSize = size === OPTIONAL_SELECT_DEFAULT ? '' : size
  const effectiveQuality = quality === OPTIONAL_SELECT_DEFAULT ? '' : quality

  const editFilesValidation = React.useMemo(() => {
    if (operation !== 'edit') {
      return {
        valid: true,
        errors: [],
        totalImageBytes: 0,
        estimatedMultipartBytes: 0,
      }
    }
    const extraFieldBytes =
      promptByteLength +
      getUtf8ByteLength(selectedChannel) +
      getUtf8ByteLength(selectedModel) +
      getUtf8ByteLength(effectiveSize) +
      getUtf8ByteLength(effectiveQuality) +
      getUtf8ByteLength(responseFormat)
    return validateDiagnosticEditFiles({
      images: editImageCandidates,
      mask: editMaskCandidate,
      extraFieldBytes,
    })
  }, [
    editImageCandidates,
    editMaskCandidate,
    effectiveQuality,
    effectiveSize,
    operation,
    promptByteLength,
    responseFormat,
    selectedChannel,
    selectedModel,
  ])

  const submissionValidation = React.useMemo(
    () =>
      validateDiagnosticSubmission({
        channelId: selectedChannel,
        model: selectedModel,
        operation,
        prompt,
        confirmQuotaConsumption,
        n: 1,
        size: effectiveSize || undefined,
        quality: effectiveQuality || undefined,
        responseFormat,
        images: operation === 'edit' ? editImageCandidates : [],
        mask: operation === 'edit' ? editMaskCandidate : null,
        channelSupportsEdit: currentChannelSupportsEdit,
        channelEnabled: currentChannelGroup?.enabled,
      }),
    [
      confirmQuotaConsumption,
      currentChannelGroup?.enabled,
      currentChannelSupportsEdit,
      editImageCandidates,
      editMaskCandidate,
      effectiveQuality,
      effectiveSize,
      operation,
      prompt,
      responseFormat,
      selectedChannel,
      selectedModel,
    ],
  )

  const blockedByUnknownOutcomeLock =
    unknownOutcomeLocked && !unknownOutcomeAck

  const canSubmit =
    authenticated &&
    canRunDiagnostic &&
    !isSubmitting &&
    !catalogLoading &&
    selectionCheck.valid &&
    !isProbingAnyFile &&
    !blockedByUnknownOutcomeLock &&
    submissionValidation.valid

  // -------------------------------------------------------------------------
  // 单飞提交与本地中止
  // -------------------------------------------------------------------------
  const handleAbortWaiting = React.useCallback(() => {
    submitAbortRef.current?.abort()
  }, [])

  const handleSubmitDiagnostic = async (event: React.FormEvent) => {
    event.preventDefault()

    // 双重单飞与前置拦截，绝不绕过确认、软锁或校验发出出站请求
    if (submittingRef.current || !canSubmit) return
    if (!selectedChannel || typeof dataSource.runDiagnosticImage !== 'function') {
      return
    }
    if (operation === 'edit' && !currentChannelSupportsEdit) {
      return
    }

    const finalCheck = validateDiagnosticSubmission({
      channelId: selectedChannel,
      model: selectedModel,
      operation,
      prompt,
      confirmQuotaConsumption,
      n: 1,
      size: effectiveSize || undefined,
      quality: effectiveQuality || undefined,
      responseFormat,
      images: operation === 'edit' ? editImageCandidates : [],
      mask: operation === 'edit' ? editMaskCandidate : null,
      channelSupportsEdit: currentChannelSupportsEdit,
      channelEnabled: currentChannelGroup?.enabled,
    })
    if (!finalCheck.valid) {
      return
    }

    const payload: DiagnosticImageInput =
      operation === 'edit'
        ? {
            channelId: selectedChannel,
            model: selectedModel.trim(),
            operation: 'edit',
            prompt: prompt.trim(),
            n: 1,
            confirmQuotaConsumption: true,
            ...(effectiveSize ? { size: effectiveSize } : {}),
            ...(effectiveQuality ? { quality: effectiveQuality } : {}),
            responseFormat,
            images: editImages.map((item) => item.file),
            mask: editMask ? editMask.file : null,
          }
        : {
            // 文生图模式严禁附带 images 或 mask
            channelId: selectedChannel,
            model: selectedModel.trim(),
            operation: 'generate',
            prompt: prompt.trim(),
            n: 1,
            confirmQuotaConsumption: true,
            ...(effectiveSize ? { size: effectiveSize } : {}),
            ...(effectiveQuality ? { quality: effectiveQuality } : {}),
            responseFormat,
          }

    // 提交触发瞬间立即上锁并自动重置耗额勾选与防重软锁，防双击及后续误提
    submittingRef.current = true
    setIsSubmitting(true)
    setParamsPopoverOpen(false)
    setConfirmQuotaConsumption(false)
    setUnknownOutcomeLocked(false)
    setUnknownOutcomeAck(false)
    setLastResult(null)
    setLastFailure(null)

    const controller = new AbortController()
    submitAbortRef.current = controller

    try {
      const result = await dataSource.runDiagnosticImage(
        payload,
        controller.signal,
      )
      if (!mountedRef.current || controller.signal.aborted) return
      setLastResult(result)
      setLastFailure(null)
      toast.success(
        `生成完成：实际线路 ${formatLineDisplayName(result.channelId, result.lineId)}`,
      )
    } catch (err) {
      if (!mountedRef.current) return
      if (isAbortError(err)) {
        setLastFailure({
          category: 'local_timeout_or_network',
          info: {
            kind: 'network_unknown',
            code: 'local_aborted',
            errorType: null,
            elapsedMs: null,
            message:
              '已中止浏览器本地等待，但取消本地等待不会撤销服务端可能已受理的生图请求。',
            retryAfterSeconds: null,
            outcomeUnknown: true,
          },
          localAbortNotice:
            '请先前往「待核验」或「图片任务」核实状态，切勿盲目重发。',
        })
        setUnknownOutcomeLocked(true)
        setUnknownOutcomeAck(false)
        void fetchPendingCountSummary()
        return
      }
      const classified = classifyDiagnosticFailure(err)
      setLastResult(null)
      setLastFailure(classified)
      if (
        classified.category === 'verification_pending_code' ||
        classified.category === 'local_timeout_or_network'
      ) {
        setUnknownOutcomeLocked(true)
        setUnknownOutcomeAck(false)
        void fetchPendingCountSummary()
      }
    } finally {
      if (submitAbortRef.current === controller) {
        submitAbortRef.current = null
      }
      submittingRef.current = false
      if (mountedRef.current) {
        setIsSubmitting(false)
      }
    }
  }

  const handleCopyPrivateLink = async (
    rawUrl?: string,
    fallbackLogicalPath?: string,
  ) => {
    const link = buildCopyablePrivateMediaLink(rawUrl, fallbackLogicalPath)
    if (!link) {
      toast.error('当前图片缺少可校验的同源私图链接，无法复制')
      return
    }
    const ok = await copyTextToClipboard(link)
    if (ok) {
      toast.success('已复制同源私图链接')
    } else {
      toast.error('复制链接失败，请稍后重试')
    }
  }

  const handleDownloadResultImage = async (
    index: number,
    options: {
      url?: string
      fallbackLogicalPath?: string
      safeInlineDataUrl?: string | null
      taskId: string
    },
  ) => {
    if (downloadingIndex !== null) return
    downloadAbortRef.current?.abort()
    const controller = new AbortController()
    downloadAbortRef.current = controller
    setDownloadingIndex(index)
    try {
      const filename = `${options.taskId}-${index + 1}.png`
      if (options.url || options.fallbackLogicalPath) {
        await downloadPrivateMedia(dataSource, {
          url: options.url,
          fallbackLogicalPath: options.fallbackLogicalPath,
          filename,
          signal: controller.signal,
        })
        if (!mountedRef.current || controller.signal.aborted) return
        toast.success('已开始下载原图')
      } else if (options.safeInlineDataUrl) {
        downloadInlineBase64Image(options.safeInlineDataUrl, filename)
        if (!mountedRef.current || controller.signal.aborted) return
        toast.success('已开始下载本地预览图')
      } else {
        if (!mountedRef.current || controller.signal.aborted) return
        toast.error('当前产物缺少可下载的合法图片数据')
      }
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        controller.signal.aborted
      ) {
        return
      }
      const info = toConsoleErrorInfo(err)
      toast.error(info.message || '下载原图失败')
    } finally {
      if (downloadAbortRef.current === controller) {
        downloadAbortRef.current = null
      }
      if (mountedRef.current) {
        setDownloadingIndex(null)
      }
    }
  }

  const operationOptions = React.useMemo<
    readonly SegmentedOption<DiagnosticOperation>[]
  >(
    () => [
      { value: 'generate', label: '文生图', icon: Sparkles },
      {
        value: 'edit',
        label: '参考图编辑',
        icon: Wand2,
        disabled: !currentChannelSupportsEdit,
      },
    ],
    [currentChannelSupportsEdit],
  )

  const isSelectedModelStale = Boolean(
    selectedModel && !(currentChannelGroup?.models ?? []).includes(selectedModel),
  )

  const selectedModelOptions = React.useMemo<SearchableSelectOption[]>(() => {
    const models = currentChannelGroup?.models ?? []
    if (selectedModel && !models.includes(selectedModel)) {
      return [
        {
          value: selectedModel,
          label: `${selectedModel}（已不在实时目录）`,
          disabled: true,
        },
        ...models.map((m) => ({ value: m, label: m, disabled: false })),
      ]
    }
    return models.map((m) => ({ value: m, label: m, disabled: false }))
  }, [currentChannelGroup?.models, selectedModel])

  const sizeSummaryLabel = React.useMemo(() => {
    if (size === OPTIONAL_SELECT_DEFAULT) return '默认尺寸'
    return (
      DIAGNOSTIC_SIZE_OPTIONS.find((opt) => opt.value === size)?.label ?? size
    )
  }, [size])

  const qualitySummaryLabel = React.useMemo(() => {
    if (quality === OPTIONAL_SELECT_DEFAULT) return '默认画质'
    const matched = DIAGNOSTIC_QUALITY_OPTIONS.find(
      (opt) => opt.value === quality,
    )?.label
    return matched ? `画质 ${matched}` : quality
  }, [quality])

  const responseFormatSummaryLabel = React.useMemo(
    () =>
      DIAGNOSTIC_RESPONSE_FORMAT_OPTIONS.find(
        (opt) => opt.value === responseFormat,
      )?.label ?? '内联 Base64',
    [responseFormat],
  )

  const hasCustomParams =
    size !== OPTIONAL_SELECT_DEFAULT ||
    quality !== OPTIONAL_SELECT_DEFAULT ||
    responseFormat !== 'b64_json'

  return (
    <div
      data-testid="debug-center-page"
      className="flex min-w-0 grow shrink-0 flex-col gap-3"
    >
      {/* 独立渲染（未由路由挂载至 ConsoleShell headerRight）时提供内联二段子页签 */}
      {!hideInlineTabs && (
        <div className="flex items-center justify-end">
          <DebugViewTabs
            value={effectiveTab}
            pendingCount={pendingCount}
            onChange={handleManualTabChange}
          />
        </div>
      )}

      {effectiveTab === 'pending' ? (
        <PendingVerificationsWorkspace
          ref={pendingWorkspaceRef}
          sessionEpoch={sessionEpoch}
          authenticated={authenticated}
          initialFocusRequest={pendingFocusRequest}
          initialRestoreScope={pendingRestoreScope}
          onInitialFocusConsumed={handleConsumePendingFocus}
          onListSettledChange={setPendingListSettled}
          onOpenTaskDetail={onOpenTaskDetail}
          onUnfilteredTotalChange={syncPendingCount}
          onResolvedMutate={() => void fetchPendingCountSummary()}
          onViewResolutionHistory={onViewResolutionHistory}
        />
      ) : (
        /* ================================================================= */
        /* 一体化双栏工作台：38% 克制参数栏（唯一白卡）: 62% 点阵画纸预览舞台   */
        /* ================================================================= */
        <div className="grid min-w-0 grow shrink-0 grid-cols-1 items-stretch gap-4 lg:grid-cols-[minmax(360px,430px)_minmax(0,1fr)]">
          {/* 左栏：克制参数栏（唯一白卡） */}
          <section
            aria-label="单图测试参数表单"
            className="flex min-w-0 flex-col rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--elevation-sm)]"
          >
            {/* 精简头部：标题 + 单行副说明 + 唯一 1 个柔和边框 32×32 刷新目录图标钮 */}
            <div className="mb-3 flex items-start justify-between gap-2">
              <div className="min-w-0">
                <div className="flex items-center gap-1.5">
                  <h2 className="text-[14.5px] font-semibold tracking-[-0.01em] text-[var(--foreground)]">
                    生成测试
                  </h2>
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <button
                        type="button"
                        aria-label="线路调度说明"
                        data-testid="catalog-line-routing-info"
                        className="inline-flex size-5 shrink-0 cursor-pointer items-center justify-center rounded-full text-[var(--muted-foreground)] transition-colors hover:bg-[var(--hover)] hover:text-[var(--foreground)] pointer-coarse:size-10"
                      >
                        <Info
                          className="size-3.5"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                      </button>
                    </TooltipTrigger>
                    <TooltipContent
                      side="bottom"
                      className="max-w-[290px] font-normal leading-relaxed"
                    >
                      点击下方线路仅预选渠道与模型，实际执行线路以服务端调度结果为准，不承诺固定
                      Web / Codex。
                    </TooltipContent>
                  </Tooltip>
                </div>
                <p className="mt-0.5 truncate text-[12px] text-[var(--muted-foreground)]">
                  直连实时目录，每次生成 1 张且独立统计
                </p>
              </div>

              <RefreshIconButton
                fetching={catalogLoading}
                stale={Boolean(catalogError)}
                label="刷新目录"
                disabled={
                  !authenticated ||
                  isSubmitting ||
                  (catalogFetchPhase === 'loading' && !catalogLoaded)
                }
                onRefresh={handleRefreshCatalogs}
                className="border border-[var(--border)] bg-[var(--card)] hover:bg-[var(--elevated)]"
              />
            </div>

            {/* 嵌入紧凑 4 线路状态速选行（2×2 网格，390px 手机端完整可读绝不撞脸） */}
            <div
              role="region"
              aria-label="四线路实时状态"
              className="mb-3.5 space-y-2"
            >
              {catalogView.lines.length > 0 && (
                <div className="grid grid-cols-2 gap-1.5">
                  {catalogView.lines.map((line) => {
                    const chGroup = catalogView.channels.find(
                      (c) => c.channelId === line.channelId,
                    )
                    const hasSelectableModel = Boolean(
                      chGroup?.enabled && chGroup.models.length > 0,
                    )
                    const isSelectedChannel = selectedChannel === line.channelId
                    const isSelectedModelInLine =
                      isSelectedChannel &&
                      selectedModel.length > 0 &&
                      line.models.includes(selectedModel)
                    const isActiveCard =
                      isSelectedModelInLine &&
                      (preselectedLineHint === null ||
                        preselectedLineHint === line.lineId)
                    const statusDotClass =
                      line.status === 'ready'
                        ? 'bg-[var(--status-normal-bar)]'
                        : line.status === 'unavailable'
                          ? 'bg-[var(--status-limited-bar)]'
                          : line.status === 'disabled'
                            ? 'bg-[var(--status-disabled-bar)]'
                            : 'bg-[var(--muted-foreground)]/45'

                    return (
                      <Tooltip key={`${line.channelId}:${line.lineId}`}>
                        <TooltipTrigger asChild>
                          <button
                            type="button"
                            disabled={isSubmitting}
                            data-testid={`catalog-line-${line.channelId}-${line.lineId}`}
                            data-active={isActiveCard ? 'true' : undefined}
                            onClick={() => handleSelectCatalogLine(line)}
                            className={cn(
                              'flex h-8 min-w-0 cursor-pointer items-center justify-between gap-1.5 rounded-lg border px-2 text-[11.5px] transition-colors outline-none',
                              'focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] disabled:cursor-not-allowed disabled:opacity-60',
                              isActiveCard
                                ? 'border-[var(--primary)] bg-[var(--primary-soft)]/70 text-[var(--foreground)]'
                                : 'border-[var(--border)] bg-[var(--canvas)]/60 text-[var(--foreground)] hover:border-[var(--border-strong)] hover:bg-[var(--hover)]',
                            )}
                          >
                            <span className="flex min-w-0 items-center gap-1.5">
                              <span
                                aria-hidden="true"
                                className={cn(
                                  'size-1.5 shrink-0 rounded-full',
                                  statusDotClass,
                                )}
                              />
                              <span className="truncate font-medium">
                                {formatCatalogLineShortTitle(line)}
                              </span>
                            </span>
                            <span className="num-tabular shrink-0 text-[10.5px] text-[var(--muted-foreground)]">
                              {line.status === 'ready'
                                ? `${line.models.length} 模型`
                                : lineStatusLabel(line.status)}
                            </span>
                          </button>
                        </TooltipTrigger>
                        <TooltipContent
                          side="bottom"
                          className="max-w-[290px] space-y-1 text-[11.5px] font-normal leading-relaxed"
                        >
                          <div className="flex items-center justify-between gap-3 font-medium">
                            <span>{formatCatalogLineTitle(line)}</span>
                            <span>{lineStatusLabel(line.status)}</span>
                          </div>
                          <div className="num-tabular text-[var(--muted-foreground)]">
                            可用账号 {line.availableAccounts} /{' '}
                            {line.configuredAccounts} ·{' '}
                            {line.supportsEdit ? '文生图 + 编辑' : '仅文生图'}
                          </div>
                          <div className="font-mono-tech break-words text-[11px]">
                            {hasSelectableModel
                              ? line.models.join('、')
                              : '无实时可用模型'}
                          </div>
                          {!line.wired && (
                            <div className="text-[var(--status-limited)]">
                              当前线路尚未完成接线
                            </div>
                          )}
                        </TooltipContent>
                      </Tooltip>
                    )
                  })}
                </div>
              )}

              {/* 单一目录状态反馈：不画第二条大黄框，不放第二个刷新按钮 */}
              {catalogError ? (
                <div
                  role="alert"
                  className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/45 px-2.5 py-2 text-[12px] text-[var(--foreground)]"
                >
                  <AlertCircle
                    className="mt-0.5 size-3.5 shrink-0 text-[var(--status-abnormal)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <span>
                    实时模型目录获取失败：{catalogError.message}
                    （已禁止提交，不使用静态模型兜底，请点击右上角刷新重试）
                  </span>
                </div>
              ) : catalogLoaded && !catalogView.hasAnyAvailableModel ? (
                <p
                  role="status"
                  data-testid="catalog-empty-hint"
                  className="text-[12px] leading-relaxed text-[var(--muted-foreground)]"
                >
                  暂无可用图片模型，请先检查渠道配置与账号池状态后点击右上角刷新。
                </p>
              ) : catalogLoaded && !selectionCheck.valid ? (
                <div
                  role="alert"
                  data-testid="catalog-selection-mismatch"
                  className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-2.5 py-2 text-[12px] text-[var(--foreground)]"
                >
                  <div className="flex min-w-0 flex-1 items-start gap-1.5">
                    <AlertTriangle
                      className="mt-0.5 size-3.5 shrink-0 text-[var(--status-limited)]"
                      strokeWidth={1.75}
                      aria-hidden="true"
                    />
                    <span>{selectionCheck.reason}</span>
                  </div>
                  <Button
                    variant="outline"
                    size="xs"
                    disabled={isSubmitting}
                    onClick={handleApplyFirstAvailableModel}
                  >
                    选用首个可用模型
                  </Button>
                </div>
              ) : null}
            </div>

            <form
              onSubmit={(event) => void handleSubmitDiagnostic(event)}
              noValidate
              className="flex grow flex-col space-y-3.5"
            >
              {/* 渠道与模型双列并排 */}
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div className="min-w-0 space-y-1.5">
                  <label
                    htmlFor="diagnostic-channel-select"
                    className="block text-[12.5px] font-medium text-[var(--foreground)]"
                  >
                    目标渠道
                  </label>
                  <Select
                    value={selectedChannel}
                    disabled={
                      isSubmitting ||
                      catalogLoading ||
                      catalogView.channels.length === 0
                    }
                    onValueChange={handleChannelSelectChange}
                  >
                    <SelectTrigger
                      id="diagnostic-channel-select"
                      aria-label="目标渠道"
                      className="w-full"
                    >
                      <SelectValue placeholder="请选择实时可用渠道" />
                    </SelectTrigger>
                    <SelectContent>
                      {catalogView.channels.map((ch) => (
                        <SelectItem
                          key={ch.channelId}
                          value={ch.channelId}
                          disabled={!ch.enabled || ch.models.length === 0}
                        >
                          {ch.label}
                          {!ch.enabled
                            ? '（已禁用）'
                            : ch.models.length === 0
                              ? '（无实时模型）'
                              : ''}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>

                <div className="min-w-0 space-y-1.5">
                  <span className="block text-[12.5px] font-medium text-[var(--foreground)]">
                    图片模型
                  </span>
                  <SearchableSelect
                    value={selectedModel}
                    onValueChange={handleModelSelectChange}
                    options={selectedModelOptions}
                    searchThreshold={8}
                    ariaLabel="图片模型"
                    placeholder="暂无可用模型"
                    searchPlaceholder="搜索模型名…"
                    emptyText="无匹配模型"
                    disabled={
                      isSubmitting ||
                      catalogLoading ||
                      selectedModelOptions.length === 0
                    }
                    className={cn(
                      'h-9 w-full px-3 text-[13px]',
                      selectedModel && !isSelectedModelStale && 'font-mono-tech',
                    )}
                  />
                </div>
              </div>

              {/* 操作模式：无冗余灰药丸与重复小字，真实 disabled 防键盘穿透 */}
              <div className="space-y-1.5">
                <span className="block text-[12.5px] font-medium text-[var(--foreground)]">
                  操作模式
                </span>
                <SegmentedControl
                  value={operation}
                  onValueChange={handleOperationChange}
                  options={operationOptions}
                  ariaLabel="单图测试操作模式"
                  disabled={isSubmitting}
                />
                {operationNotice && (
                  <p
                    role="status"
                    className="text-[11.5px] leading-relaxed text-[var(--status-limited)]"
                  >
                    {operationNotice}
                  </p>
                )}
              </div>

              {/* 参考图与蒙版投放区（仅 ChatGPT + edit 展示） */}
              {operation === 'edit' && currentChannelSupportsEdit && (
                <DiagnosticEditDropzone
                  images={editImages}
                  mask={editMask}
                  disabled={isSubmitting}
                  validationErrors={editFilesValidation.errors}
                  totalImageBytes={editFilesValidation.totalImageBytes}
                  estimatedMultipartBytes={
                    editFilesValidation.estimatedMultipartBytes
                  }
                  onAddImages={handleAddEditImages}
                  onRemoveImage={handleRemoveEditImage}
                  onMoveImage={handleMoveEditImage}
                  onClearImages={handleClearEditImages}
                  onSetMask={handleSetEditMask}
                />
              )}

              {/* 提示词：默认零工程师字节计数恐吓，≥75%（24,576 字节）或超限时才柔和展示 */}
              <div className="space-y-1.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <label
                    htmlFor="diagnostic-prompt-input"
                    className="text-[12.5px] font-medium text-[var(--foreground)]"
                  >
                    提示词
                  </label>
                  {showPromptByteCounter && (
                    <span
                      data-testid="prompt-byte-counter"
                      className={cn(
                        'num-tabular text-[11.5px]',
                        promptTooLong
                          ? 'font-semibold text-[var(--status-abnormal)]'
                          : 'text-[var(--status-limited)]',
                      )}
                    >
                      {promptByteLength.toLocaleString('en-US')} /{' '}
                      {DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES.toLocaleString('en-US')}{' '}
                      字节
                    </span>
                  )}
                </div>
                <textarea
                  id="diagnostic-prompt-input"
                  rows={3}
                  disabled={isSubmitting}
                  aria-invalid={promptTooLong}
                  value={prompt}
                  placeholder="描述希望生成的画面内容，例如：暖色棉纸肌理上的极简几何静物插画，柔和自然光"
                  onChange={(event) => {
                    setPrompt(event.target.value)
                    if (unknownOutcomeLocked) {
                      clearUnknownOutcomeLock()
                    }
                  }}
                  className={cn(
                    'console-scroll min-h-[84px] w-full resize-y rounded-lg border bg-[var(--card)] px-3 py-2 text-[13px] text-[var(--foreground)] placeholder:text-[var(--muted-foreground)] transition-colors',
                    'hover:border-[var(--border-strong)] focus-visible:border-[var(--focus-ring)] focus-visible:outline-2 focus-visible:outline-[var(--focus-ring)] focus-visible:outline-offset-0',
                    'disabled:cursor-not-allowed disabled:opacity-50',
                    promptTooLong
                      ? 'border-[var(--status-abnormal)]'
                      : 'border-[var(--border)]',
                  )}
                />
                {promptTooLong && (
                  <p
                    role="alert"
                    className="text-[12px] text-[var(--status-abnormal)]"
                  >
                    提示词 UTF-8 长度超过 32 KiB（32,768 字节）上限，请精简后再提交。
                  </p>
                )}
              </div>

              {/* 低频参数微调 Popover：collisionPadding + available-height 防 900px 视口腰斩 */}
              <div className="flex flex-wrap items-center justify-between gap-2">
                <Popover
                  open={paramsPopoverOpen}
                  onOpenChange={setParamsPopoverOpen}
                >
                  <PopoverTrigger asChild>
                    <button
                      type="button"
                      disabled={isSubmitting}
                      aria-label="生成参数设置"
                      data-testid="diagnostic-params-trigger"
                      data-filtered={hasCustomParams ? 'true' : undefined}
                      className={cn(
                        'inline-flex h-8 max-w-full cursor-pointer items-center gap-2 rounded-lg border px-2.5 text-[12px] transition-colors outline-none',
                        'focus-visible:ring-2 focus-visible:ring-[var(--focus-ring)] disabled:cursor-not-allowed disabled:opacity-50',
                        hasCustomParams
                          ? 'border-[var(--primary)]/45 bg-[var(--primary-soft)]/55 text-[var(--foreground)] hover:border-[var(--primary)]'
                          : 'border-[var(--border)] bg-[var(--canvas)]/60 text-[var(--foreground)] hover:border-[var(--border-strong)] hover:bg-[var(--hover)]',
                      )}
                    >
                      <SlidersHorizontal
                        className="size-3.5 shrink-0 text-[var(--muted-foreground)]"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                      <span className="truncate">
                        参数：{sizeSummaryLabel} · {qualitySummaryLabel} ·{' '}
                        {responseFormatSummaryLabel}
                      </span>
                      <ChevronDown
                        className={cn(
                          'size-3.5 shrink-0 text-[var(--muted-foreground)] transition-transform duration-150',
                          paramsPopoverOpen && 'rotate-180',
                        )}
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                    </button>
                  </PopoverTrigger>
                  <PopoverContent
                    align="start"
                    sideOffset={6}
                    avoidCollisions
                    collisionPadding={12}
                    aria-label="生成参数设置面板"
                    className="console-scroll max-h-[var(--radix-popover-content-available-height)] w-[300px] space-y-3 overflow-y-auto p-3.5"
                  >
                    <div className="flex items-center justify-between gap-2 border-b border-[var(--border)] pb-2">
                      <span className="text-[12.5px] font-semibold text-[var(--foreground)]">
                        生成参数微调
                      </span>
                      {hasCustomParams && (
                        <button
                          type="button"
                          onClick={() => {
                            setSize(OPTIONAL_SELECT_DEFAULT)
                            setQuality(OPTIONAL_SELECT_DEFAULT)
                            setResponseFormat('b64_json')
                          }}
                          className="cursor-pointer text-[11.5px] font-medium text-[var(--primary-text)] hover:underline"
                        >
                          恢复默认
                        </button>
                      )}
                    </div>

                    <div className="space-y-2.5">
                      <div className="min-w-0 space-y-1">
                        <label
                          htmlFor="diagnostic-size-select"
                          className="block text-[12px] font-medium text-[var(--foreground)]"
                        >
                          尺寸（可选）
                        </label>
                        <Select
                          value={size}
                          disabled={isSubmitting}
                          onValueChange={(next) => setSize(next)}
                        >
                          <SelectTrigger
                            id="diagnostic-size-select"
                            size="sm"
                            filtered={size !== OPTIONAL_SELECT_DEFAULT}
                            aria-label="尺寸"
                            className="w-full"
                          >
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            {DIAGNOSTIC_SIZE_OPTIONS.map((opt) => (
                              <SelectItem key={opt.value} value={opt.value}>
                                {opt.label}
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                      </div>

                      <div className="min-w-0 space-y-1">
                        <label
                          htmlFor="diagnostic-quality-select"
                          className="block text-[12px] font-medium text-[var(--foreground)]"
                        >
                          画质（可选）
                        </label>
                        <Select
                          value={quality}
                          disabled={isSubmitting}
                          onValueChange={(next) => setQuality(next)}
                        >
                          <SelectTrigger
                            id="diagnostic-quality-select"
                            size="sm"
                            filtered={quality !== OPTIONAL_SELECT_DEFAULT}
                            aria-label="画质"
                            className="w-full"
                          >
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            {DIAGNOSTIC_QUALITY_OPTIONS.map((opt) => (
                              <SelectItem key={opt.value} value={opt.value}>
                                {opt.label}
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                      </div>

                      <div className="min-w-0 space-y-1">
                        <label
                          htmlFor="diagnostic-format-select"
                          className="block text-[12px] font-medium text-[var(--foreground)]"
                        >
                          返回格式
                        </label>
                        <Select
                          value={responseFormat}
                          disabled={isSubmitting}
                          onValueChange={(next) => {
                            if (next === 'b64_json' || next === 'url') {
                              setResponseFormat(next)
                            }
                          }}
                        >
                          <SelectTrigger
                            id="diagnostic-format-select"
                            size="sm"
                            filtered={responseFormat !== 'b64_json'}
                            aria-label="返回格式"
                            className="w-full"
                          >
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            {DIAGNOSTIC_RESPONSE_FORMAT_OPTIONS.map((opt) => (
                              <SelectItem key={opt.value} value={opt.value}>
                                {opt.label}
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                      </div>
                    </div>
                  </PopoverContent>
                </Popover>
              </div>

              {/* 结果未知防重提软锁（仅在最近一次结果未知后显露） */}
              {unknownOutcomeLocked && (
                <div
                  role="note"
                  data-testid="unknown-outcome-soft-lock"
                  className="space-y-1.5 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/45 px-3 py-2 text-[12px]"
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-medium text-[var(--status-limited)]">
                      上次请求结果未知，已暂时锁定重复提交
                    </span>
                    <button
                      type="button"
                      onClick={handleGoToPendingTab}
                      className="shrink-0 cursor-pointer text-[11.5px] font-medium text-[var(--primary-text)] hover:underline"
                    >
                      去待核验查看
                    </button>
                  </div>
                  <label
                    htmlFor="diagnostic-unknown-outcome-ack"
                    className="flex cursor-pointer items-center gap-2 text-[var(--foreground)] select-none"
                  >
                    <Checkbox
                      id="diagnostic-unknown-outcome-ack"
                      data-testid="unknown-outcome-ack-checkbox"
                      checked={unknownOutcomeAck}
                      disabled={isSubmitting}
                      onCheckedChange={(checked) =>
                        setUnknownOutcomeAck(checked === true)
                      }
                    />
                    <span>我已核查任务状态，确认仍需重新发起</span>
                  </label>
                </div>
              )}

              {/* 精简单行耗额确认 */}
              <div className="mt-auto border-t border-[var(--border)] pt-3">
                <label
                  htmlFor="diagnostic-quota-confirm"
                  className="flex cursor-pointer items-center gap-2 text-[12.5px] leading-snug text-[var(--foreground)] select-none"
                >
                  <Checkbox
                    id="diagnostic-quota-confirm"
                    checked={confirmQuotaConsumption}
                    disabled={isSubmitting || !canRunDiagnostic}
                    onCheckedChange={(checked) =>
                      setConfirmQuotaConsumption(checked === true)
                    }
                  />
                  <span className="min-w-0 flex-1">
                    我已确认本次测试消耗真实上游额度（生成 1 张）
                  </span>
                </label>
              </div>

              {/* 图片尺寸探测提示 */}
              {isProbingAnyFile && (
                <p className="flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
                  <Loader2
                    className="size-3.5 animate-spin"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  正在解析本地参考图/蒙版像素尺寸，完成后即可提交…
                </p>
              )}

              {/* 单一主提交按钮 + 辅助动作 */}
              <div className="flex flex-wrap items-center justify-between gap-2 pt-0.5">
                <div className="flex items-center gap-2">
                  {isSubmitting && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={handleAbortWaiting}
                    >
                      <StopCircle
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                      <span>中止本地等待</span>
                    </Button>
                  )}
                  {!isSubmitting && (lastResult || lastFailure) && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => {
                        setLastResult(null)
                        setLastFailure(null)
                      }}
                    >
                      清空结果
                    </Button>
                  )}
                </div>

                <Button
                  type="submit"
                  variant="primary"
                  size="md"
                  disabled={!canSubmit}
                  aria-busy={isSubmitting}
                  data-testid="diagnostic-submit-button"
                >
                  {isSubmitting ? (
                    <>
                      <Loader2
                        className="size-4 animate-spin"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                      <span>生成中…</span>
                    </>
                  ) : (
                    <>
                      <Play
                        className="size-3.5"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                      <span>发起生成测试</span>
                    </>
                  )}
                </Button>
              </div>
            </form>
          </section>

          {/* 右栏：微凹暖纸/暗房点阵出图画纸预览舞台（与左栏白卡形成高级材质反差） */}
          <section
            aria-label="生成预览舞台"
            data-testid="diagnostic-result-panel"
            style={STAGE_DOT_MATRIX_STYLE}
            className="flex min-h-[380px] min-w-0 flex-col overflow-hidden rounded-xl border border-[var(--border)] bg-[color-mix(in_srgb,var(--muted)_34%,var(--canvas))] shadow-[inset_0_1px_2px_rgba(44,34,24,0.05)] dark:bg-[color-mix(in_srgb,var(--shell)_76%,var(--canvas))] dark:shadow-[inset_0_1px_0_rgba(242,243,247,0.04)]"
          >
            {/* 轻量舞台顶条 */}
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)]/70 bg-[var(--card)]/65 px-4 py-2.5 backdrop-blur-[2px]">
              <h2 className="text-[13.5px] font-semibold tracking-[-0.01em] text-[var(--foreground)]">
                预览舞台
              </h2>
              {isSubmitting ? (
                <Badge variant="info">执行中</Badge>
              ) : lastResult ? (
                <Badge variant="normal">
                  <CheckCircle2
                    className="size-3"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  生成成功
                </Badge>
              ) : lastFailure ? (
                <Badge
                  variant={
                    lastFailure.category === 'verification_pending_code' ||
                    lastFailure.category === 'local_timeout_or_network'
                      ? 'limited'
                      : 'abnormal'
                  }
                >
                  {lastFailure.category === 'verification_pending_code'
                    ? '结果待核验'
                    : lastFailure.category === 'local_timeout_or_network'
                      ? '结果未知'
                      : '生成未成功'}
                </Badge>
              ) : null}
            </div>

            <div className="flex grow shrink-0 flex-col p-4">
              {isSubmitting ? (
                <div className="flex grow flex-col items-center justify-center gap-3 px-4 py-10 text-center">
                  <Loader2
                    className="size-7 animate-spin text-[var(--primary)]"
                    strokeWidth={1.75}
                    aria-hidden="true"
                  />
                  <div className="space-y-1">
                    <p className="text-[13.5px] font-medium text-[var(--foreground)]">
                      正在调用上游执行单图测试（最长等待 1200 秒）…
                    </p>
                    <p className="text-[12px] text-[var(--muted-foreground)]">
                      已锁定防重提交，请勿刷新页面或重复点击。
                    </p>
                  </div>
                </div>
              ) : lastResult ? (
                <div className="space-y-4">
                  {/* 主角置顶：语义令牌画框大图 + 高频操作栏 */}
                  <div
                    data-testid="diagnostic-hero-result"
                    className="space-y-3"
                  >
                    {lastResult.images.length > 0 ? (
                      lastResult.images.map((img, idx) => {
                        const fallbackRel =
                          img.rel ?? lastResult.savedRels[idx] ?? ''
                        const fallbackLogicalPath = fallbackRel
                          ? buildPrivateMediaLogicalPathFromRel(
                              fallbackRel,
                              '/images/',
                            )
                          : ''
                        const hasPrivateSource = Boolean(
                          (img.url && img.url.trim().length > 0) ||
                            fallbackLogicalPath,
                        )
                        const safeInlineDataUrl = !hasPrivateSource
                          ? buildSafeInlineDataUrlFromBase64(img.b64Json)
                          : null
                        const copyableLink = hasPrivateSource
                          ? buildCopyablePrivateMediaLink(
                              img.url,
                              fallbackLogicalPath || undefined,
                            )
                          : ''

                        return (
                          <div
                            key={`${lastResult.taskId}-img-${idx}`}
                            className="space-y-2.5"
                          >
                            {hasPrivateSource ? (
                              <PrivateMediaImage
                                src={img.url}
                                fallbackLogicalPath={
                                  fallbackLogicalPath || undefined
                                }
                                kind="original"
                                lazy={false}
                                alt={`单图诊断产物 #${idx + 1}`}
                                className="aspect-square max-h-[380px] w-full rounded-lg bg-[var(--shell)] dark:bg-[var(--shell)] ring-1 ring-inset ring-[var(--border)]"
                              />
                            ) : safeInlineDataUrl ? (
                              <div className="flex max-h-[380px] w-full items-center justify-center overflow-hidden rounded-lg bg-[var(--shell)] dark:bg-[var(--shell)] ring-1 ring-inset ring-[var(--border)]">
                                <img
                                  src={safeInlineDataUrl}
                                  alt={`单图诊断内联产物 #${idx + 1}`}
                                  draggable={false}
                                  className="max-h-[380px] w-full object-contain"
                                />
                              </div>
                            ) : (
                              <div
                                role="alert"
                                className="flex items-center gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--card)]/95 px-3 py-4 text-[12px] text-[var(--status-abnormal)]"
                              >
                                <ShieldAlert
                                  className="size-4 shrink-0"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                                <span>
                                  返回图片载荷未通过安全校验（已拒绝不安全的内联或外站地址）。
                                </span>
                              </div>
                            )}

                            <div className="flex flex-wrap items-center gap-1.5">
                              <Button
                                variant="outline"
                                size="sm"
                                disabled={
                                  downloadingIndex !== null ||
                                  (!hasPrivateSource && !safeInlineDataUrl)
                                }
                                onClick={() =>
                                  void handleDownloadResultImage(idx, {
                                    url: img.url,
                                    fallbackLogicalPath:
                                      fallbackLogicalPath || undefined,
                                    safeInlineDataUrl,
                                    taskId: lastResult.taskId,
                                  })
                                }
                                className="h-7 px-2.5 text-[11.5px]"
                              >
                                <Download
                                  className="size-3.5"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                                <span>
                                  {downloadingIndex === idx
                                    ? '下载中…'
                                    : hasPrivateSource
                                      ? '下载原图'
                                      : '下载本地图'}
                                </span>
                              </Button>

                              {hasPrivateSource && (
                                <Button
                                  variant="outline"
                                  size="sm"
                                  disabled={!copyableLink}
                                  onClick={() =>
                                    void handleCopyPrivateLink(
                                      img.url,
                                      fallbackLogicalPath || undefined,
                                    )
                                  }
                                  className="h-7 px-2.5 text-[11.5px]"
                                >
                                  <Copy
                                    className="size-3.5"
                                    strokeWidth={1.75}
                                    aria-hidden="true"
                                  />
                                  <span>复制私图链接</span>
                                </Button>
                              )}

                              <Button
                                variant="outline"
                                size="sm"
                                disabled={!onOpenTaskInGallery}
                                onClick={() =>
                                  onOpenTaskInGallery?.(lastResult.taskId, idx)
                                }
                                className="h-7 px-2.5 text-[11.5px]"
                              >
                                <Images
                                  className="size-3.5"
                                  strokeWidth={1.75}
                                  aria-hidden="true"
                                />
                                <span>在图库中定位</span>
                              </Button>

                              {idx === 0 && (
                                <Button
                                  variant="outline"
                                  size="sm"
                                  disabled={!onOpenTaskDetail}
                                  onClick={() =>
                                    onOpenTaskDetail?.(lastResult.taskId)
                                  }
                                  className="h-7 px-2.5 text-[11.5px]"
                                >
                                  <ExternalLink
                                    className="size-3.5"
                                    strokeWidth={1.75}
                                    aria-hidden="true"
                                  />
                                  <span>查看任务详情</span>
                                </Button>
                              )}
                            </div>

                            {img.revisedPrompt && (
                              <div className="rounded-lg border border-[var(--border)] bg-[var(--card)]/90 px-3 py-2 text-[11.5px]">
                                <span className="font-medium text-[var(--muted-foreground)]">
                                  上游修正提示词：
                                </span>
                                <p className="mt-0.5 text-[var(--foreground)]">
                                  {img.revisedPrompt}
                                </p>
                              </div>
                            )}
                          </div>
                        )
                      })
                    ) : (
                      <div className="space-y-2.5 rounded-lg border border-[var(--border)] bg-[var(--card)]/90 px-4 py-6 text-center">
                        <p className="text-[12px] text-[var(--muted-foreground)]">
                          本次响应未附带内联或私图预览条目，请查看任务详情核对已落盘产物。
                        </p>
                        <div className="flex flex-wrap items-center justify-center gap-1.5">
                          <Button
                            variant="outline"
                            size="sm"
                            disabled={!onOpenTaskDetail}
                            onClick={() =>
                              onOpenTaskDetail?.(lastResult.taskId)
                            }
                            className="h-7 px-2.5 text-[11.5px]"
                          >
                            <ExternalLink
                              className="size-3.5"
                              strokeWidth={1.75}
                              aria-hidden="true"
                            />
                            <span>查看任务详情</span>
                          </Button>
                          <Button
                            variant="outline"
                            size="sm"
                            disabled={
                              !onOpenTaskInGallery ||
                              lastResult.savedRels.length === 0
                            }
                            onClick={() =>
                              onOpenTaskInGallery?.(lastResult.taskId, 0)
                            }
                            className="h-7 px-2.5 text-[11.5px]"
                          >
                            <Images
                              className="size-3.5"
                              strokeWidth={1.75}
                              aria-hidden="true"
                            />
                            <span>在图库中定位</span>
                          </Button>
                        </div>
                      </div>
                    )}
                  </div>

                  {/* 执行元信息与实际调度线路（简洁分隔） */}
                  <div
                    data-testid="diagnostic-result-meta"
                    className="divide-y divide-[var(--border)] rounded-lg border border-[var(--border)] bg-[var(--card)]/95 px-3.5"
                  >
                    <div
                      data-testid="diagnostic-actual-line-banner"
                      className="space-y-0.5 py-2.5"
                    >
                      <div className="flex flex-wrap items-center gap-2 text-[12.5px] font-semibold text-[var(--foreground)]">
                        <span>
                          实际执行线路：
                          {formatLineDisplayName(
                            lastResult.channelId,
                            lastResult.lineId,
                          )}
                        </span>
                        {lastResult.replayed && (
                          <Badge variant="limited">幂等重放</Badge>
                        )}
                      </div>
                      {preselectedLineHint &&
                        preselectedLineHint !== lastResult.lineId && (
                          <p className="text-[11.5px] text-[var(--muted-foreground)]">
                            此前预选了{' '}
                            {formatRouteLineLabel(preselectedLineHint)}{' '}
                            线路，服务端实际调度至{' '}
                            <span className="font-medium text-[var(--foreground)]">
                              {formatLineDisplayName(
                                lastResult.channelId,
                                lastResult.lineId,
                              )}
                            </span>{' '}
                            执行。
                          </p>
                        )}
                    </div>

                    <dl className="grid grid-cols-1 gap-x-4 gap-y-2 py-2.5 text-[12px] sm:grid-cols-2">
                      <div className="sm:col-span-2">
                        <dt className="text-[11.5px] text-[var(--muted-foreground)]">
                          任务 ID
                        </dt>
                        <dd className="dk-copyable mt-0.5 inline-flex max-w-full items-center gap-1.5">
                          <code className="font-mono-tech break-all text-[12px] font-semibold text-[var(--foreground)]">
                            {lastResult.taskId}
                          </code>
                          <MicroCopyButton
                            value={lastResult.taskId}
                            label="复制任务 ID"
                            copiedText={`已复制任务 ID：${lastResult.taskId}`}
                          />
                        </dd>
                      </div>

                      <div>
                        <dt className="text-[11.5px] text-[var(--muted-foreground)]">
                          模型 / 模式
                        </dt>
                        <dd className="mt-0.5 text-[var(--foreground)]">
                          <span className="font-mono-tech">
                            {lastResult.model}
                          </span>{' '}
                          ·{' '}
                          {lastResult.operation === 'edit'
                            ? '参考图编辑'
                            : '文生图'}
                        </dd>
                      </div>

                      <div>
                        <dt className="text-[11.5px] text-[var(--muted-foreground)]">
                          耗时 / 执行状态
                        </dt>
                        <dd className="num-tabular mt-0.5 text-[var(--foreground)]">
                          {formatElapsedMs(lastResult.elapsedMs)} ·{' '}
                          {lastResult.replayed ? '幂等重放' : '新执行'}
                        </dd>
                      </div>

                      <div>
                        <dt className="text-[11.5px] text-[var(--muted-foreground)]">
                          出口代理来源
                        </dt>
                        <dd
                          className={cn(
                            'mt-0.5 text-[var(--foreground)]',
                            lastResult.proxySource && 'font-mono-tech',
                          )}
                        >
                          {lastResult.proxySource || '—'}
                        </dd>
                      </div>

                      {lastResult.savedRels.length > 0 && (
                        <div className="sm:col-span-2">
                          <dt className="text-[11.5px] text-[var(--muted-foreground)]">
                            已保存路径
                          </dt>
                          <dd className="mt-1 space-y-1">
                            {lastResult.savedRels.map((rel) => (
                              <code
                                key={rel}
                                className="font-mono-tech block break-all rounded bg-[var(--canvas)]/70 px-2 py-1 text-[11.5px] text-[var(--foreground)]"
                              >
                                {rel}
                              </code>
                            ))}
                          </dd>
                        </div>
                      )}
                    </dl>
                  </div>
                </div>
              ) : lastFailure ? (
                <div
                  className="space-y-3.5 rounded-xl border border-[var(--border)] bg-[var(--card)]/95 p-4"
                  data-testid="diagnostic-failure-box"
                >
                  {/* 白名单脱敏错误摘要 */}
                  <div
                    role="alert"
                    className={cn(
                      'space-y-2.5 border-l-2 pl-3',
                      lastFailure.category === 'verification_pending_code' ||
                        lastFailure.category === 'local_timeout_or_network'
                        ? 'border-[var(--status-limited)]'
                        : 'border-[var(--status-abnormal)]',
                    )}
                  >
                    <div className="flex items-start gap-2">
                      {lastFailure.category === 'verification_pending_code' ||
                      lastFailure.category === 'local_timeout_or_network' ? (
                        <AlertTriangle
                          className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                      ) : (
                        <AlertCircle
                          className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                      )}
                      <div className="min-w-0 space-y-1">
                        <p className="text-[13px] font-semibold text-[var(--foreground)]">
                          {lastFailure.info.message}
                        </p>
                        {lastFailure.localAbortNotice && (
                          <p className="text-[12px] text-[var(--muted-foreground)]">
                            {lastFailure.localAbortNotice}
                          </p>
                        )}
                      </div>
                    </div>

                    {/* 白名单结构化错误字段 */}
                    <dl className="grid grid-cols-2 gap-x-4 gap-y-2 border-t border-[var(--border)]/70 pt-2.5 text-[11.5px] num-tabular">
                      <div>
                        <dt className="text-[var(--muted-foreground)]">
                          错误码
                        </dt>
                        <dd
                          className={cn(
                            'mt-0.5 font-semibold text-[var(--foreground)]',
                            lastFailure.info.code && 'font-mono-tech',
                          )}
                        >
                          {lastFailure.info.code || '—'}
                        </dd>
                      </div>
                      <div>
                        <dt className="text-[var(--muted-foreground)]">
                          错误类型
                        </dt>
                        <dd
                          className={cn(
                            'mt-0.5 text-[var(--foreground)]',
                            lastFailure.info.errorType && 'font-mono-tech',
                          )}
                        >
                          {lastFailure.info.errorType || '—'}
                        </dd>
                      </div>
                      <div>
                        <dt className="text-[var(--muted-foreground)]">
                          服务端耗时
                        </dt>
                        <dd className="mt-0.5 text-[var(--foreground)]">
                          {formatElapsedMs(lastFailure.info.elapsedMs)}
                        </dd>
                      </div>
                      <div>
                        <dt className="text-[var(--muted-foreground)]">
                          限流等待
                        </dt>
                        <dd className="mt-0.5 text-[var(--foreground)]">
                          {typeof lastFailure.info.retryAfterSeconds ===
                            'number' && lastFailure.info.retryAfterSeconds > 0
                            ? `${lastFailure.info.retryAfterSeconds} 秒`
                            : '—'}
                        </dd>
                      </div>
                    </dl>
                  </div>

                  {/* 无权威任务号诚实指引（绝不按时间猜测最近任务，绝不自动重发） */}
                  <div
                    data-testid="diagnostic-no-task-id-guidance"
                    className="space-y-3 border-t border-[var(--border)] pt-3.5 text-[12px]"
                  >
                    <div className="space-y-1.5 leading-relaxed text-[var(--foreground)]">
                      <p className="font-semibold">
                        错误响应不含权威任务号 — 请按以下指引人工核对
                      </p>
                      {lastFailure.category === 'verification_pending_code' ? (
                        <p className="text-[var(--muted-foreground)]">
                          服务端返回错误码{' '}
                          <code className="font-mono-tech text-[var(--foreground)]">
                            verification_pending
                          </code>
                          ，表示上游受理结果未确认；它与已查实的{' '}
                          <code className="font-mono-tech text-[var(--foreground)]">
                            pending_verification
                          </code>{' '}
                          任务状态不同。系统不会按时间自动猜测最近一条任务，也不会自动重发，请手动前往「待核验」或「图片任务」查实。
                        </p>
                      ) : lastFailure.category ===
                        'local_timeout_or_network' ? (
                        <p className="text-[var(--muted-foreground)]">
                          浏览器本地等待超时、被中止或网络中断时，无法断言服务端是否已挂起为{' '}
                          <code className="font-mono-tech text-[var(--foreground)]">
                            pending_verification
                          </code>{' '}
                          或是否尚未受理。系统不会按时间自动猜测最近一条任务，也不会自动重发，请通过下方入口人工核查。
                        </p>
                      ) : (
                        <p className="text-[var(--muted-foreground)]">
                          该失败响应不包含权威任务号。系统不会按时间自动关联最近任务，也不会自动重发请求；如需核实后端执行记录，请手动进入「待核验」或「图片任务」查验。
                        </p>
                      )}
                    </div>

                    <div className="flex flex-wrap items-center gap-2">
                      <Button
                        variant="secondary"
                        size="sm"
                        onClick={handleGoToPendingTab}
                      >
                        <ShieldAlert
                          className="size-3.5"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>前往待核验核对</span>
                      </Button>
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={!onNavigateToImageTasks}
                        onClick={() => onNavigateToImageTasks?.()}
                      >
                        <ExternalLink
                          className="size-3.5"
                          strokeWidth={1.75}
                          aria-hidden="true"
                        />
                        <span>前往图片任务列表核对</span>
                      </Button>
                    </div>
                  </div>
                </div>
              ) : (
                <div className="flex grow flex-col items-center justify-center">
                  <EmptyState
                    variant="fill"
                    framed={false}
                    tone="neutral"
                    icon={<ImageIcon strokeWidth={1.75} />}
                    title="等待发起生成测试"
                    description="选择可用渠道与模型并填写提示词后，在此预览生成结果与执行详情"
                  />
                </div>
              )}
            </div>
          </section>
        </div>
      )}

      {/* 1200s 执行中接入统一离页守卫防误离开 */}
      {Boolean(routerContext) && (
        <DiagnosticSubmittingGuard
          active={isSubmitting}
          bypass={!authenticated}
          onDiscard={handleAbortWaiting}
        />
      )}
    </div>
  )
}

/**
 * F4 单图检测与待核验页面（`/debug`）：
 * 按管理员 `sessionEpoch` 与认证态强制隔离重建，确保退出登录、401 失效或会话切换后内存参数、本地编辑文件、诊断预览与核验凭证瞬间清零。
 */
export const DebugCenterPage = React.forwardRef<
  DebugCenterPageHandle,
  DebugCenterPageProps
>(function DebugCenterPage(props, ref) {
  const session = useAuthSession()
  const focusHandlerRef = React.useRef<((taskId: string) => void) | null>(null)

  React.useImperativeHandle(
    ref,
    () => ({
      focusPendingTask: (taskId: string) => {
        focusHandlerRef.current?.(taskId)
      },
    }),
    [],
  )

  return (
    <DebugCenterWorkspace
      key={`${session.sessionEpoch}:${session.authenticated ? 'auth' : 'guest'}`}
      sessionEpoch={session.sessionEpoch}
      authenticated={session.authenticated}
      focusHandlerRef={focusHandlerRef}
      {...props}
    />
  )
})

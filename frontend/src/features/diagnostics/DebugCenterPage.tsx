import * as React from 'react'
import {
  AlertCircle,
  AlertTriangle,
  CheckCircle2,
  Copy,
  Download,
  ExternalLink,
  Image as ImageIcon,
  Images,
  Info,
  Loader2,
  Play,
  ShieldAlert,
  Sparkles,
  StopCircle,
  Wand2,
} from 'lucide-react'
import { toast } from 'sonner'
import { isAbortError, toConsoleErrorInfo } from '@/api/http'
import {
  PrivateMediaImage,
  buildCopyablePrivateMediaLink,
  downloadPrivateMedia,
} from '@/components/console/PrivateMediaImage'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { RefreshButton } from '@/components/ui/refresh-button'
import {
  SearchableSelect,
  type SearchableSelectOption,
} from '@/components/ui/searchable-select'
import { SegmentedControl } from '@/components/ui/segmented-control'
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
import {
  DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES,
  getUtf8ByteLength,
  validateDiagnosticEditFiles,
  validateDiagnosticSubmission,
  type DiagnosticOperation,
  type DiagnosticResponseFormat,
} from '@/lib/diagnosticValidation'
import { formatChannelLabel, formatRouteLineLabel } from '@/lib/formatters'
import { buildPrivateMediaLogicalPathFromRel } from '@/lib/mediaPaths'
import type { AccountChannel } from '@/lib/routes'
import { cn } from '@/lib/utils'
import { DiagnosticEditDropzone } from './DiagnosticEditDropzone'
import {
  PendingVerificationsWorkspace,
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
  formatCatalogLineTitle,
  formatElapsedMs,
  formatLineDisplayName,
  lineStatusBadgeVariant,
  lineStatusLabel,
  pickDefaultDiagnosticSelection,
  probeLocalImageDimensions,
  revokeSafeLocalPreviewUrl,
  type DiagnosticFailureState,
  type DiagnosticLocalFileItem,
} from './diagnosticsHelpers'

export interface DebugCenterPageHandle {
  focusPendingTask: (taskId: string) => void
}

export interface DebugCenterPageProps {
  /** 对 source === 'image_task' 的待核验行或诊断成功任务打开共享任务详情弹窗 */
  onOpenTaskDetail?: (taskId: string) => void
  /** 诊断失败且无权威任务号时引导管理员前往 /logs/tasks 人工核对 */
  onNavigateToImageTasks?: () => void
  /** 诊断成功产物点击在图库定位（写入一次性 gallery_task 交接并跳转 /gallery） */
  onOpenTaskInGallery?: (taskId: string, imageIndex?: number) => void
}

const OPERATION_SEGMENTS = [
  { value: 'generate' as const, label: '文生图', icon: Sparkles },
  { value: 'edit' as const, label: '参考图编辑', icon: Wand2 },
] as const

function DebugCenterWorkspace({
  sessionEpoch,
  authenticated,
  pendingWorkspaceRef,
  onOpenTaskDetail,
  onNavigateToImageTasks,
  onOpenTaskInGallery,
}: DebugCenterPageProps & {
  sessionEpoch: number
  authenticated: boolean
  pendingWorkspaceRef: React.RefObject<PendingVerificationsWorkspaceHandle | null>
}) {
  const { dataSource } = useConsoleServices()
  const canRunDiagnostic = typeof dataSource.runDiagnosticImage === 'function'

  // -------------------------------------------------------------------------
  // 1. 实时模型目录与渠道能力（绝不以静态 17 模型兜底）
  // -------------------------------------------------------------------------
  const catalogAbortRef = React.useRef<AbortController | null>(null)
  const catalogReqSeqRef = React.useRef(0)
  const hasInitializedSelectionRef = React.useRef(false)

  const [modelCatalog, setModelCatalog] =
    React.useState<ModelCatalogSnapshot | null>(null)
  const [channelCatalog, setChannelCatalog] =
    React.useState<ChannelCatalogSnapshot | null>(null)
  const [catalogLoaded, setCatalogLoaded] = React.useState(false)
  const [catalogManualLoading, setCatalogManualLoading] = React.useState(false)
  const [catalogError, setCatalogError] =
    React.useState<ConsoleErrorInfo | null>(null)

  const canFetchCatalogs =
    authenticated &&
    typeof dataSource.getModelCatalog === 'function' &&
    typeof dataSource.getChannelCatalog === 'function'
  const catalogLoading =
    catalogManualLoading ||
    (canFetchCatalogs && !catalogLoaded && catalogError === null)

  // -------------------------------------------------------------------------
  // 2. 单图诊断请求参数（纯内存驻留，严禁写入 URL / history / Storage）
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
  const [confirmQuotaConsumption, setConfirmQuotaConsumption] =
    React.useState<boolean>(false)

  // 编辑模式参考图（保序 1–16 张）与独立蒙版槽（纯内存驻留）
  const localFileSeqRef = React.useRef(0)
  const mountedRef = React.useRef(true)
  const editImagesRef = React.useRef<DiagnosticLocalFileItem[]>([])
  const editMaskRef = React.useRef<DiagnosticLocalFileItem | null>(null)

  const [editImages, setEditImages] = React.useState<DiagnosticLocalFileItem[]>(
    [],
  )
  const [editMask, setEditMask] =
    React.useState<DiagnosticLocalFileItem | null>(null)

  // 同步引用，供卸载 / pagehide 释放全部 ObjectURL
  React.useEffect(() => {
    editImagesRef.current = editImages
  }, [editImages])

  React.useEffect(() => {
    editMaskRef.current = editMask
  }, [editMask])

  // -------------------------------------------------------------------------
  // 3. 单飞提交锁与诊断结果 / 失败指引状态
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
      setCatalogError(null)

      if (!hasInitializedSelectionRef.current) {
        hasInitializedSelectionRef.current = true
        const picked = pickDefaultDiagnosticSelection(nextView, nextModels)
        setSelectedChannel(picked.channelId)
        setSelectedModel(picked.model)
      } else {
        // 刷新后若当前选择失配或过期，重置额度确认并交由 selectionCheck 明确阻断提示
        setConfirmQuotaConsumption(false)
      }
    },
    [],
  )

  const handleRefreshCatalogs = React.useCallback(async () => {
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

    setCatalogManualLoading(true)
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
      setCatalogError(toConsoleErrorInfo(err))
      setConfirmQuotaConsumption(false)
    } finally {
      if (mountedRef.current && seq === catalogReqSeqRef.current) {
        setCatalogManualLoading(false)
      }
    }
  }, [applyCatalogFetchSuccess, authenticated, dataSource])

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
        setCatalogError(toConsoleErrorInfo(err))
        setConfirmQuotaConsumption(false)
      })

    return () => {
      controller.abort()
    }
  }, [applyCatalogFetchSuccess, canFetchCatalogs, dataSource])

  // 卸载 / pagehide：立即中止在途请求（含原图下载）、释放本地文件引用与内存结果预览
  React.useEffect(() => {
    mountedRef.current = true
    const handlePageHide = () => {
      catalogAbortRef.current?.abort()
      submitAbortRef.current?.abort()
      downloadAbortRef.current?.abort()
      downloadAbortRef.current = null
      submittingRef.current = false
      setIsSubmitting(false)
      setDownloadingIndex(null)
      setConfirmQuotaConsumption(false)
      setLastResult(null)
      setLastFailure(null)
      releaseAllEditFiles()
    }
    window.addEventListener('pagehide', handlePageHide)
    return () => {
      mountedRef.current = false
      window.removeEventListener('pagehide', handlePageHide)
      catalogAbortRef.current?.abort()
      submitAbortRef.current?.abort()
      downloadAbortRef.current?.abort()
      downloadAbortRef.current = null
      submittingRef.current = false
      releaseAllEditFiles()
    }
  }, [releaseAllEditFiles])

  // -------------------------------------------------------------------------
  // 参数切换与多参考图/蒙版管理（任意修改均立即重置耗额确认）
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
    if (
      nextRaw !== 'chatgpt' &&
      nextRaw !== 'vivify' &&
      nextRaw !== 'igly'
    ) {
      return
    }
    applyChannelSwitch(nextRaw, undefined, null)
  }

  const handleModelSelectChange = (nextModel: string) => {
    setSelectedModel(nextModel)
    setPreselectedLineHint(null)
    resetQuotaConfirmation()
  }

  const handleOperationChange = (nextOp: DiagnosticOperation) => {
    if (nextOp === operation) return
    if (nextOp === 'edit' && !currentChannelSupportsEdit) {
      setOperationNotice(
        `当前渠道（${currentChannelGroup?.label ?? (selectedChannel ? formatChannelLabel(selectedChannel) : '未选渠道')}）不支持参考图编辑，仅支持文生图；请切换至 ChatGPT 后再使用编辑模式。`,
      )
      return
    }
    setOperation(nextOp)
    setOperationNotice(null)
    resetQuotaConfirmation()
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
    resetQuotaConfirmation()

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
    resetQuotaConfirmation()
    setEditImages((prev) => {
      const target = prev.find((item) => item.localId === localId)
      if (target) revokeSafeLocalPreviewUrl(target.previewUrl)
      return prev.filter((item) => item.localId !== localId)
    })
  }

  const handleMoveEditImage = (fromIndex: number, toIndex: number) => {
    if (isSubmitting) return
    if (fromIndex === toIndex) return
    resetQuotaConfirmation()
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
    resetQuotaConfirmation()
    setEditImages((prev) => {
      for (const item of prev) {
        revokeSafeLocalPreviewUrl(item.previewUrl)
      }
      return []
    })
  }

  const handleSetEditMask = (file: File | null) => {
    if (isSubmitting) return
    resetQuotaConfirmation()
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

  const canSubmit =
    authenticated &&
    canRunDiagnostic &&
    !isSubmitting &&
    !catalogLoading &&
    selectionCheck.valid &&
    !isProbingAnyFile &&
    submissionValidation.valid

  // -------------------------------------------------------------------------
  // 单飞提交与本地中止
  // -------------------------------------------------------------------------
  const handleSubmitDiagnostic = async (event: React.FormEvent) => {
    event.preventDefault()

    // 双重单飞与前置拦截，绝不绕过确认或校验发出出站请求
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

    // 提交触发瞬间立即上锁并自动重置耗额勾选，防双击及后续误提
    submittingRef.current = true
    setIsSubmitting(true)
    setConfirmQuotaConsumption(false)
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
        `单图诊断完成：实际线路 ${formatLineDisplayName(result.channelId, result.lineId)}`,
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
            '请先前往待核验工作区或图片任务列表核实状态，切勿盲目重发。',
        })
        return
      }
      setLastResult(null)
      setLastFailure(classifyDiagnosticFailure(err))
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

  const handleAbortWaiting = () => {
    submitAbortRef.current?.abort()
  }

  const handleCopyTaskId = async (taskId: string) => {
    const ok = await copyTextToClipboard(taskId)
    if (ok) {
      toast.success(`已复制任务 ID：${taskId}`)
    } else {
      toast.error('复制失败，请手动选中复制任务 ID')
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

  const isSelectedModelStale = Boolean(
    selectedModel && !(currentChannelGroup?.models ?? []).includes(selectedModel),
  )

  const selectedModelOptions = React.useMemo<SearchableSelectOption[]>(() => {
    const models = currentChannelGroup?.models ?? []
    // 若用户刷新后旧模型过期，保留一个标记过期的占位展示以让用户看清失配项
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

  return (
    <div
      data-testid="debug-center-page"
      className="min-w-0 space-y-4"
    >
      {/* ================================================================= */}
      {/* 第一层：四线路实时能力带（无外层大卡片，画布直出标题栏 + 4 张单层卡） */}
      {/* ================================================================= */}
      <section
        aria-label="四线路实时能力带"
        className="space-y-3"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <h2 className="text-[14px] font-semibold tracking-[-0.01em] text-[var(--foreground)]">
              实时模型目录与四线路能力
            </h2>
            <Tooltip>
              <TooltipTrigger asChild>
                <button
                  type="button"
                  aria-label="线路调度说明"
                  data-testid="catalog-line-routing-info"
                  className="inline-flex size-5 shrink-0 cursor-pointer items-center justify-center rounded-full text-[var(--muted-foreground)] transition-colors hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                >
                  <Info className="size-3.5" aria-hidden="true" />
                </button>
              </TooltipTrigger>
              <TooltipContent
                side="bottom"
                className="max-w-[320px] font-normal leading-relaxed"
              >
                点击线路仅预选渠道与模型，实际执行线路以服务端响应{' '}
                <code className="font-mono-tech text-[11.5px]">line_id</code>{' '}
                为准，不承诺固定 Web / Codex。
              </TooltipContent>
            </Tooltip>
            <Badge
              variant={
                catalogError
                  ? 'abnormal'
                  : catalogView.hasAnyAvailableModel
                    ? 'normal'
                    : 'neutral'
              }
              className="num-tabular"
            >
              {catalogError
                ? '目录加载失败'
                : catalogLoading && !catalogLoaded
                  ? '读取目录中…'
                  : catalogView.hasAnyAvailableModel
                    ? `实时可用 ${catalogView.runtimeImageModels.size} 个模型`
                    : '暂无实时可用模型'}
            </Badge>
          </div>

          <div className="flex shrink-0 items-center gap-1.5">
            <RefreshButton
              label="刷新目录"
              disabled={!authenticated || catalogLoading || isSubmitting}
              onRefresh={handleRefreshCatalogs}
            />
          </div>
        </div>

        {/* 目录加载失败提示 */}
        {catalogError && (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/45 px-3.5 py-2.5 text-[12.5px] text-[var(--foreground)]"
          >
            <div className="flex min-w-0 items-center gap-2">
              <AlertCircle
                className="size-4 shrink-0 text-[var(--status-abnormal)]"
                aria-hidden="true"
              />
              <span>
                实时模型目录获取失败：{catalogError.message}
                （已禁止提交，不使用静态模型兜底，请先刷新目录。）
              </span>
            </div>
            <Button
              variant="outline"
              size="sm"
              disabled={catalogLoading}
              onClick={() => void handleRefreshCatalogs()}
              className="h-7 px-2.5 text-[11.5px]"
            >
              重试刷新
            </Button>
          </div>
        )}

        {/* 四线路单层卡片网格（零卡套卡） */}
        {catalogView.lines.length > 0 ? (
          <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2 xl:grid-cols-4">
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

              return (
                <button
                  key={`${line.channelId}:${line.lineId}`}
                  type="button"
                  disabled={isSubmitting}
                  data-testid={`catalog-line-${line.channelId}-${line.lineId}`}
                  onClick={() => handleSelectCatalogLine(line)}
                  className={cn(
                    'flex min-w-0 flex-col gap-2 rounded-xl border p-3.5 text-left shadow-[var(--shadow-sm)] transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-60',
                    isActiveCard
                      ? 'border-[var(--primary)] bg-[var(--primary-soft)]/55'
                      : 'border-[var(--border)] bg-[var(--card)] hover:border-[var(--border-strong)] hover:bg-[var(--elevated)]/65',
                  )}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="truncate text-[13px] font-semibold text-[var(--foreground)]">
                      {formatCatalogLineTitle(line)}
                    </span>
                    <Badge variant={lineStatusBadgeVariant(line.status)}>
                      {lineStatusLabel(line.status)}
                    </Badge>
                  </div>

                  <div className="flex flex-wrap items-center justify-between gap-1.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                    <span>
                      可用账号{' '}
                      <strong className="font-semibold text-[var(--foreground)]">
                        {line.availableAccounts}
                      </strong>{' '}
                      / {line.configuredAccounts}
                    </span>
                    <Badge
                      variant={line.supportsEdit ? 'primary' : 'neutral'}
                      className="h-[20px] px-1.5 text-[11px]"
                    >
                      {line.supportsEdit ? '文生图 + 编辑' : '仅文生图'}
                    </Badge>
                  </div>

                  <div className="flex min-w-0 items-center justify-between gap-2 text-[11px] text-[var(--muted-foreground)]">
                    <span
                      className={cn(
                        'truncate',
                        hasSelectableModel && 'font-mono-tech',
                      )}
                    >
                      {hasSelectableModel
                        ? line.models.slice(0, 2).join(', ') +
                          (line.models.length > 2
                            ? ` +${line.models.length - 2}`
                            : '')
                        : '无实时可用模型'}
                    </span>
                    {!line.wired && (
                      <span className="shrink-0 text-[var(--status-limited)]">
                        未接线
                      </span>
                    )}
                  </div>
                </button>
              )
            })}
          </div>
        ) : catalogLoaded && !catalogError ? (
          <div className="rounded-xl border border-[var(--border)] bg-[var(--card)] px-4 py-5 text-[12.5px] text-[var(--muted-foreground)] shadow-[var(--shadow-sm)]">
            实时目录未返回任何可用线路。请确认后端渠道配置后点击「刷新目录」。
          </div>
        ) : null}
      </section>

      {/* ================================================================= */}
      {/* 第二层：主体双栏诊断工作区（左表单 / 右结果与无任务号指引）          */}
      {/* ================================================================= */}
      <div className="grid min-w-0 grid-cols-1 gap-4 xl:grid-cols-[minmax(0,1.06fr)_minmax(0,0.94fr)]">
        {/* 左栏：单图诊断请求表单 */}
        <section
          aria-label="单图诊断请求表单"
          className="min-w-0 rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]"
        >
          <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
            <div>
              <h2 className="text-[14px] font-semibold tracking-[-0.01em] text-[var(--foreground)]">
                单图诊断请求
              </h2>
              <p className="mt-0.5 text-[12px] text-[var(--muted-foreground)]">
                参数仅驻留当前页面内存，按{' '}
                <code className="font-mono-tech text-[11.5px] text-[var(--foreground)]">
                  admin_diagnostic
                </code>{' '}
                独立统计。
              </p>
            </div>
            <Badge variant="neutral">单张生成</Badge>
          </div>

          {/* 目录/选择过期或失配告警条 */}
          {!selectionCheck.valid && catalogLoaded && (
            <div
              role="alert"
              data-testid="catalog-selection-mismatch"
              className="mb-3 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/50 px-3 py-2 text-[12px] text-[var(--foreground)]"
            >
              <div className="flex min-w-0 items-start gap-2">
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                  aria-hidden="true"
                />
                <span>{selectionCheck.reason}</span>
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                {catalogView.hasAnyAvailableModel && (
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={isSubmitting}
                    onClick={handleApplyFirstAvailableModel}
                    className="h-7 px-2 text-[11.5px]"
                  >
                    选用首个可用模型
                  </Button>
                )}
                <Button
                  variant="outline"
                  size="sm"
                  disabled={catalogLoading || isSubmitting}
                  onClick={() => void handleRefreshCatalogs()}
                  className="h-7 px-2 text-[11.5px]"
                >
                  刷新目录
                </Button>
              </div>
            </div>
          )}

          <form
            onSubmit={(event) => void handleSubmitDiagnostic(event)}
            noValidate
            className="space-y-4"
          >
            {/* 渠道与模型选择（全用 Radix Select，零原生 <select>） */}
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div className="min-w-0 space-y-1.5">
                <label className="block text-[12.5px] font-medium text-[var(--foreground)]">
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
                <label className="block text-[12.5px] font-medium text-[var(--foreground)]">
                  图片模型
                </label>
                <SearchableSelect
                  value={selectedModel}
                  onValueChange={handleModelSelectChange}
                  options={selectedModelOptions}
                  searchThreshold={8}
                  ariaLabel="图片模型"
                  placeholder="当前渠道暂无实时模型"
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

            {/* 操作模式切换（SegmentedControl） */}
            <div className="space-y-1.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-[12.5px] font-medium text-[var(--foreground)]">
                  操作模式
                </span>
                <span className="text-[11.5px] text-[var(--muted-foreground)]">
                  {currentChannelSupportsEdit
                    ? '当前渠道支持文生图与 1–16 张参考图编辑'
                    : '当前渠道仅支持文生图（参考图编辑已禁用）'}
                </span>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <SegmentedControl
                  value={operation}
                  onValueChange={handleOperationChange}
                  options={OPERATION_SEGMENTS}
                  ariaLabel="单图诊断操作模式"
                  className={cn(isSubmitting && 'pointer-events-none opacity-60')}
                />
                {!currentChannelSupportsEdit && (
                  <Badge variant="neutral">仅文生图</Badge>
                )}
              </div>
              {operationNotice && (
                <p
                  role="status"
                  className="text-[12px] text-[var(--status-limited)]"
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

            {/* 提示词（含实时 UTF-8 字节计数 / 32 KiB 上限） */}
            <div className="space-y-1.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <label
                  htmlFor="diagnostic-prompt-input"
                  className="text-[12.5px] font-medium text-[var(--foreground)]"
                >
                  提示词（必填）
                </label>
                <span
                  data-testid="prompt-byte-counter"
                  className={cn(
                    'num-tabular text-[11.5px]',
                    promptTooLong
                      ? 'font-semibold text-[var(--status-abnormal)]'
                      : 'text-[var(--muted-foreground)]',
                  )}
                >
                  {promptByteLength.toLocaleString('en-US')} /{' '}
                  {DIAGNOSTIC_MAX_PROMPT_UTF8_BYTES.toLocaleString('en-US')} 字节
                  （32 KiB）
                </span>
              </div>
              <textarea
                id="diagnostic-prompt-input"
                rows={4}
                disabled={isSubmitting}
                aria-invalid={promptTooLong}
                value={prompt}
                placeholder="输入单图诊断提示词，例如：暖色棉纸肌理上的极简几何静物插画，柔和自然光"
                onChange={(event) => {
                  setPrompt(event.target.value)
                  resetQuotaConfirmation()
                }}
                className={cn(
                  'w-full rounded-lg border bg-[var(--card)] px-3 py-2 text-[13px] text-[var(--foreground)] placeholder:text-[var(--muted-foreground)] transition-colors',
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

            {/* 可选参数：尺寸 / 画质 / 返回格式（全用 Radix Select，零原生 <select>） */}
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
              <div className="min-w-0 space-y-1.5">
                <label className="block text-[12px] font-medium text-[var(--foreground)]">
                  尺寸（可选）
                </label>
                <Select
                  value={size}
                  disabled={isSubmitting}
                  onValueChange={(next) => {
                    setSize(next)
                    resetQuotaConfirmation()
                  }}
                >
                  <SelectTrigger aria-label="尺寸" className="w-full">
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

              <div className="min-w-0 space-y-1.5">
                <label className="block text-[12px] font-medium text-[var(--foreground)]">
                  画质（可选）
                </label>
                <Select
                  value={quality}
                  disabled={isSubmitting}
                  onValueChange={(next) => {
                    setQuality(next)
                    resetQuotaConfirmation()
                  }}
                >
                  <SelectTrigger aria-label="画质" className="w-full">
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

              <div className="min-w-0 space-y-1.5">
                <label className="block text-[12px] font-medium text-[var(--foreground)]">
                  返回格式
                </label>
                <Select
                  value={responseFormat}
                  disabled={isSubmitting}
                  onValueChange={(next) => {
                    if (next === 'b64_json' || next === 'url') {
                      setResponseFormat(next)
                      resetQuotaConfirmation()
                    }
                  }}
                >
                  <SelectTrigger aria-label="返回格式" className="w-full">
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

            {/* 显式耗额确认勾选（无内嵌框，细线分隔；修改任一参数、编辑文件或提交后立即自动重置） */}
            <div className="border-t border-[var(--border)] pt-3.5">
              <label className="flex cursor-pointer items-start gap-2.5 select-none">
                <Checkbox
                  id="diagnostic-quota-confirm"
                  checked={confirmQuotaConsumption}
                  disabled={isSubmitting || !canRunDiagnostic}
                  onCheckedChange={(checked) =>
                    setConfirmQuotaConsumption(checked === true)
                  }
                  className="mt-0.5"
                />
                <span className="min-w-0 flex-1 text-[12.5px] leading-relaxed font-medium text-[var(--foreground)]">
                  <span className="inline-flex items-center gap-1.5">
                    <AlertTriangle
                      className="size-3.5 shrink-0 text-[var(--status-limited)]"
                      aria-hidden="true"
                    />
                    <span>
                      我已确认本次单图诊断将消耗真实上游账号额度（仅生成 1 张）
                    </span>
                  </span>
                  <span className="mt-0.5 block text-[11.5px] font-normal text-[var(--muted-foreground)]">
                    修改任一请求参数、编辑文件列表或每次提交后，此勾选都会自动重置。
                  </span>
                </span>
              </label>
            </div>

            {/* 图片尺寸探测提示 */}
            {isProbingAnyFile && (
              <p className="flex items-center gap-1.5 text-[12px] text-[var(--muted-foreground)]">
                <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                正在解析本地参考图/蒙版像素尺寸，完成后即可提交…
              </p>
            )}

            {/* 单一主提交按钮 + 辅助操作 */}
            <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
              <div className="flex items-center gap-2">
                {isSubmitting && (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={handleAbortWaiting}
                  >
                    <StopCircle className="size-3.5" aria-hidden="true" />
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
                    清空本次结果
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
                      aria-hidden="true"
                    />
                    <span>诊断执行中…</span>
                  </>
                ) : (
                  <>
                    <Play className="size-3.5" aria-hidden="true" />
                    <span>发起单图诊断</span>
                  </>
                )}
              </Button>
            </div>
          </form>
        </section>

        {/* 右栏：本次诊断结果 / 失败与无权威任务号指引 */}
        <section
          aria-label="本次诊断结果区"
          data-testid="diagnostic-result-panel"
          className="flex min-w-0 flex-col rounded-xl border border-[var(--border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]"
        >
          <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
            <h2 className="text-[14px] font-semibold tracking-[-0.01em] text-[var(--foreground)]">
              本次诊断结果与核对指引
            </h2>
            {lastResult && (
              <Badge variant="normal">
                <CheckCircle2 className="size-3" aria-hidden="true" />
                诊断成功
              </Badge>
            )}
            {lastFailure && (
              <Badge
                variant={
                  lastFailure.category === 'verification_pending_code' ||
                  lastFailure.category === 'local_timeout_or_network'
                    ? 'limited'
                    : 'abnormal'
                }
              >
                {lastFailure.category === 'verification_pending_code'
                  ? '待核验错误码'
                  : lastFailure.category === 'local_timeout_or_network'
                    ? '结果未知'
                    : '诊断未成功'}
              </Badge>
            )}
          </div>

          {isSubmitting ? (
            <div className="flex flex-1 flex-col items-center justify-center gap-3 px-4 py-10 text-center">
              <Loader2
                className="size-7 animate-spin text-[var(--primary)]"
                aria-hidden="true"
              />
              <div className="space-y-1">
                <p className="text-[13.5px] font-medium text-[var(--foreground)]">
                  正在调用上游执行单图诊断（最长等待 1200 秒）…
                </p>
                <p className="text-[12px] text-[var(--muted-foreground)]">
                  请求已锁定单飞防连点；请勿刷新页面或重复提交，以免造成重复扣费。
                </p>
              </div>
            </div>
          ) : lastResult ? (
            <div className="space-y-4">
              {/* 实际执行线路显著提示（单层无卡套卡） */}
              <div
                data-testid="diagnostic-actual-line-banner"
                className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border)] pb-3"
              >
                <div className="min-w-0 space-y-0.5">
                  <div className="flex flex-wrap items-center gap-2 text-[12.5px] font-semibold text-[var(--foreground)]">
                    <span>
                      实际执行线路：
                      {formatLineDisplayName(
                        lastResult.channelId,
                        lastResult.lineId,
                      )}
                    </span>
                    <Badge variant="info" className="font-mono-tech">
                      line_id: {lastResult.lineId}
                    </Badge>
                    {lastResult.replayed && (
                      <Badge variant="limited">幂等重放</Badge>
                    )}
                  </div>
                  {preselectedLineHint &&
                    preselectedLineHint !== lastResult.lineId && (
                      <p className="text-[11.5px] text-[var(--muted-foreground)]">
                        提示：此前预选了 {formatRouteLineLabel(preselectedLineHint)}{' '}
                        线路，服务端实际调度至{' '}
                        <code className="font-mono-tech text-[var(--foreground)]">
                          {lastResult.lineId}
                        </code>{' '}
                        执行。
                      </p>
                    )}
                </div>

                <div className="flex flex-wrap items-center gap-1.5">
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={!onOpenTaskDetail}
                    onClick={() => onOpenTaskDetail?.(lastResult.taskId)}
                    className="h-7 px-2.5 text-[11.5px]"
                  >
                    <ExternalLink className="size-3.5" aria-hidden="true" />
                    <span>查看任务详情</span>
                  </Button>
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={
                      !onOpenTaskInGallery ||
                      (lastResult.savedRels.length === 0 &&
                        lastResult.images.length === 0)
                    }
                    onClick={() => onOpenTaskInGallery?.(lastResult.taskId, 0)}
                    className="h-7 px-2.5 text-[11.5px]"
                  >
                    <Images className="size-3.5" aria-hidden="true" />
                    <span>在图库中定位</span>
                  </Button>
                </div>
              </div>

              {/* 脱敏元数据网格（扁平无嵌套框） */}
              <dl className="grid grid-cols-1 gap-x-4 gap-y-2.5 text-[12px] sm:grid-cols-2">
                <div className="sm:col-span-2">
                  <dt className="text-[11.5px] text-[var(--muted-foreground)]">
                    权威任务 ID
                  </dt>
                  <dd className="mt-0.5 flex items-center gap-1.5">
                    <code className="font-mono-tech break-all text-[12px] font-semibold text-[var(--foreground)]">
                      {lastResult.taskId}
                    </code>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label="复制任务 ID"
                      onClick={() => void handleCopyTaskId(lastResult.taskId)}
                      className="size-6 shrink-0"
                    >
                      <Copy className="size-3" aria-hidden="true" />
                    </Button>
                  </dd>
                </div>

                <div>
                  <dt className="text-[11.5px] text-[var(--muted-foreground)]">
                    渠道 / 实际线路
                  </dt>
                  <dd className="mt-0.5 font-medium text-[var(--foreground)]">
                    {lastResult.channelId} /{' '}
                    <code className="font-mono-tech">{lastResult.lineId}</code>
                  </dd>
                </div>

                <div>
                  <dt className="text-[11.5px] text-[var(--muted-foreground)]">
                    模型 / 模式
                  </dt>
                  <dd className="mt-0.5 font-mono-tech text-[var(--foreground)]">
                    {lastResult.model} · {lastResult.operation}
                  </dd>
                </div>

                <div>
                  <dt className="text-[11.5px] text-[var(--muted-foreground)]">
                    耗时 / 重放标识
                  </dt>
                  <dd className="mt-0.5 num-tabular text-[var(--foreground)]">
                    {formatElapsedMs(lastResult.elapsedMs)} ·{' '}
                    {lastResult.replayed ? '重放命中' : '新执行'}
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
                      已落盘相对路径
                    </dt>
                    <dd className="mt-1 space-y-1">
                      {lastResult.savedRels.map((rel) => (
                        <code
                          key={rel}
                          className="font-mono-tech block break-all rounded bg-[var(--card)] px-2 py-1 text-[11.5px] text-[var(--foreground)]"
                        >
                          {rel}
                        </code>
                      ))}
                    </dd>
                  </div>
                )}
              </dl>

              {/* 返回产物预览列表 */}
              {lastResult.images.length > 0 ? (
                <div className="space-y-3">
                  {lastResult.images.map((img, idx) => {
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
                        className="space-y-2.5 border-t border-[var(--border)] pt-3"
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
                            className="aspect-square max-h-[340px] w-full rounded-lg border border-[var(--border)]"
                          />
                        ) : safeInlineDataUrl ? (
                          <div className="flex max-h-[340px] w-full items-center justify-center overflow-hidden rounded-lg border border-[var(--border)] bg-[var(--elevated)]/60">
                            <img
                              src={safeInlineDataUrl}
                              alt={`单图诊断内联产物 #${idx + 1}`}
                              draggable={false}
                              className="max-h-[340px] w-full object-contain"
                            />
                          </div>
                        ) : (
                          <div
                            role="alert"
                            className="flex items-center gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/40 px-3 py-4 text-[12px] text-[var(--status-abnormal)]"
                          >
                            <ShieldAlert
                              className="size-4 shrink-0"
                              aria-hidden="true"
                            />
                            <span>
                              返回图片载荷未通过安全校验（已拒绝不安全的内联或外站地址）。
                            </span>
                          </div>
                        )}

                        <div className="flex flex-wrap items-center gap-2">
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
                              <Copy className="size-3.5" aria-hidden="true" />
                              <span>复制私图链接</span>
                            </Button>
                          )}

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
                            <Download className="size-3.5" aria-hidden="true" />
                            <span>
                              {downloadingIndex === idx
                                ? '下载中…'
                                : hasPrivateSource
                                  ? '下载原图'
                                  : '下载本地图'}
                            </span>
                          </Button>

                          <Button
                            variant="outline"
                            size="sm"
                            disabled={!onOpenTaskInGallery}
                            onClick={() =>
                              onOpenTaskInGallery?.(lastResult.taskId, idx)
                            }
                            className="h-7 px-2.5 text-[11.5px]"
                          >
                            <Images className="size-3.5" aria-hidden="true" />
                            <span>在图库中定位</span>
                          </Button>
                        </div>

                        {img.revisedPrompt && (
                          <div className="border-l-2 border-[var(--border)] pl-3 text-[11.5px]">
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
                  })}
                </div>
              ) : (
                <p className="border-t border-[var(--border)] py-5 text-center text-[12px] text-[var(--muted-foreground)]">
                  本次响应未附带内联或私图预览条目，请点击上方「查看任务详情」核对落盘产物。
                </p>
              )}
            </div>
          ) : lastFailure ? (
            <div className="space-y-3.5" data-testid="diagnostic-failure-box">
              {/* 白名单脱敏错误摘要（扁平分隔，无卡套卡） */}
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
                      aria-hidden="true"
                    />
                  ) : (
                    <AlertCircle
                      className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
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

                {/* 白名单结构化错误字段（仅保留 code / errorType / elapsedMs / retryAfterSeconds） */}
                <dl className="grid grid-cols-2 gap-x-4 gap-y-2 border-t border-[var(--border)]/70 pt-2.5 text-[11.5px] num-tabular">
                  <div>
                    <dt className="text-[var(--muted-foreground)]">错误码</dt>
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
                    <dt className="text-[var(--muted-foreground)]">错误类型</dt>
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
                    <dt className="text-[var(--muted-foreground)]">限流等待</dt>
                    <dd className="mt-0.5 text-[var(--foreground)]">
                      {typeof lastFailure.info.retryAfterSeconds === 'number' &&
                      lastFailure.info.retryAfterSeconds > 0
                        ? `${lastFailure.info.retryAfterSeconds} 秒`
                        : '—'}
                    </dd>
                  </div>
                </dl>
              </div>

              {/* 核心红线：无权威任务号诚实指引（细线分隔，绝不按时间猜测最近任务，绝不自动重发） */}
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
                      ，表示上游受理结果未确认；请注意它仅是错误码，与已查实的{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        pending_verification
                      </code>{' '}
                      任务状态不同。系统不会按时间自动猜测最近一条任务，也不会自动重发，请手动前往待核验工作区或图片任务列表查实。
                    </p>
                  ) : lastFailure.category === 'local_timeout_or_network' ? (
                    <p className="text-[var(--muted-foreground)]">
                      浏览器本地等待超时、被中止或网络中断时，无法断言服务端是否已挂起为{' '}
                      <code className="font-mono-tech text-[var(--foreground)]">
                        pending_verification
                      </code>{' '}
                      或是否尚未受理。系统不会按时间自动猜测最近一条任务，也不会自动重发，请通过下方入口人工核查。
                    </p>
                  ) : (
                    <p className="text-[var(--muted-foreground)]">
                      该失败响应不包含权威任务号。系统不会按时间自动关联最近任务，也不会自动重发请求；如需核实后端执行记录，请手动进入待核验工作区或图片任务列表查验。
                    </p>
                  )}
                </div>

                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    variant="secondary"
                    size="sm"
                    onClick={() =>
                      pendingWorkspaceRef.current?.expandAndScrollIntoView()
                    }
                  >
                    <ShieldAlert className="size-3.5" aria-hidden="true" />
                    <span>展开待核验工作区核对</span>
                  </Button>
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={!onNavigateToImageTasks}
                    onClick={() => onNavigateToImageTasks?.()}
                  >
                    <ExternalLink className="size-3.5" aria-hidden="true" />
                    <span>前往图片任务列表核对</span>
                  </Button>
                </div>
              </div>
            </div>
          ) : (
            <div className="flex flex-1 flex-col items-center justify-center gap-2.5 px-4 py-10 text-center">
              <ImageIcon
                className="size-7 text-[var(--muted-foreground)] opacity-70"
                aria-hidden="true"
              />
              <div className="space-y-1">
                <p className="text-[13px] font-medium text-[var(--foreground)]">
                  尚未发起本次单图诊断
                </p>
                <p className="max-w-[360px] text-[12px] text-[var(--muted-foreground)]">
                  在左侧选择实时可用渠道与模型、填写提示词并手动勾选耗额确认后，点击「发起单图诊断」；刷新或重新访问页面绝不会自动生图。
                </p>
              </div>
            </div>
          )}
        </section>
      </div>

      {/* ================================================================= */}
      {/* 第三层：独立可展开/收起的待核验条件裁决工作区                       */}
      {/* ================================================================= */}
      <PendingVerificationsWorkspace
        ref={pendingWorkspaceRef}
        sessionEpoch={sessionEpoch}
        authenticated={authenticated}
        onOpenTaskDetail={onOpenTaskDetail}
      />
    </div>
  )
}

/**
 * F4 调试中心页面（`/debug`）：
 * 按管理员 `sessionEpoch` 与认证态强制隔离重建，确保退出登录、401 失效或会话切换后内存参数、本地编辑文件、诊断预览与核验令牌瞬间清零。
 */
export const DebugCenterPage = React.forwardRef<
  DebugCenterPageHandle,
  DebugCenterPageProps
>(function DebugCenterPage(props, ref) {
  const session = useAuthSession()
  const pendingWorkspaceRef =
    React.useRef<PendingVerificationsWorkspaceHandle | null>(null)

  React.useImperativeHandle(
    ref,
    () => ({
      focusPendingTask: (taskId: string) => {
        pendingWorkspaceRef.current?.focusTask(taskId)
      },
    }),
    [],
  )

  return (
    <DebugCenterWorkspace
      key={`${session.sessionEpoch}:${session.authenticated ? 'auth' : 'guest'}`}
      sessionEpoch={session.sessionEpoch}
      authenticated={session.authenticated}
      pendingWorkspaceRef={pendingWorkspaceRef}
      {...props}
    />
  )
})

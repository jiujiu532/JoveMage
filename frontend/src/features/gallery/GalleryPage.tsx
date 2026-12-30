import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import {
  AlertTriangle,
  Check,
  Copy,
  Database,
  Download,
  ExternalLink,
  Eye,
  FunnelX,
  HardDrive,
  Image as ImageIcon,
  Inbox,
  Layers,
  Loader2,
  RotateCcw,
  Search,
  ShieldAlert,
  SlidersHorizontal,
  Tag,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import type {
  GalleryImageItem,
  GalleryImagesResponse,
  ImageStorageSummary,
  ImageTaskArtifactItem,
  ImageTaskDetailResponse,
  StorageSyncStatusSnapshot,
} from '@/contracts/console'
import { isAbortError } from '@/api/http'
import { useConsoleServices } from '@/contracts/context'
import { useAuthSession } from '@/hooks/useAuthSession'
import { useDelayedLoading } from '@/hooks/useDelayedLoading'
import { useIsMobileViewport } from '@/hooks/useMediaQuery'
import { onForcedNavigationBypass } from '@/hooks/useUnsavedGuard'
import type { F4ChannelFilter } from '@/lib/f4Query'
import { formatUtc8DateTime } from '@/lib/formatters'
import { buildPrivateMediaLogicalPathFromRel } from '@/lib/mediaPaths'
import {
  formatReplicaDuration,
  resolveReplicaState,
  sanitizeSyncError,
} from '@/lib/mediaReplica'
import { consumeOpsHandoff } from '@/lib/opsHandoff'
import {
  ALLOWED_GALLERY_PAGE_SIZES,
  DEFAULT_GALLERY_PAGE_SIZE,
  parseGalleryPageSize,
  writeGalleryPageSizePreference,
  type GalleryPageSize,
} from '@/lib/preferences'
import {
  buildGalleryUrlSearch,
  resolveNormalizedGallerySearch,
  type GalleryUrlSearch,
} from '@/lib/routes'
import { cn } from '@/lib/utils'
import {
  CalendarDateRangePicker,
  type CalendarDateRangeValue,
} from '@/components/console/CalendarDateRangePicker'
import { DataTablePagination } from '@/components/console/DataTablePagination'
import {
  PrivateMediaImage,
  buildCopyablePrivateMediaLink,
  downloadPrivateMedia,
} from '@/components/console/PrivateMediaImage'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { RefreshButton } from '@/components/ui/refresh-button'
import {
  SearchableSelect,
  type SearchableSelectOption,
} from '@/components/ui/searchable-select'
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
import {
  GALLERY_MEDIA_CHANNELS,
  classifyGalleryError,
  formatGalleryBytes,
  formatGalleryChannelName,
  formatGalleryMb,
  galleryItemToLightboxMedia,
  getTaskGenerationBadge,
  getTaskSettlementBadge,
  isMaintenanceError,
  replicaToneToBadgeVariant,
  resolveSafeOriginalMediaUrl,
  resolveSafeThumbnailMediaUrl,
  serializeGalleryUrlSig,
  taskArtifactToLightboxMedia,
  type LightboxMediaItem,
} from './galleryHelpers'
import { GalleryLightboxModal } from './GalleryLightboxModal'
import { GalleryStorageModal } from './GalleryStorageModal'
import {
  GalleryTagEditorModal,
  type TagSaveFollowUpOutcome,
} from './GalleryTagEditorModal'

export interface GalleryPageProps {
  urlSearch: GalleryUrlSearch
  onUpdateUrlSearch: (
    next: GalleryUrlSearch,
    options?: { replace?: boolean },
  ) => void
  onOpenTaskInPending?: (taskId: string) => void
}

interface MemoryFilterState {
  readonly trackedUrlSig: string
  readonly expectedOwnSig: string | null
  readonly searchInput: string
  readonly committedSearch: string
  readonly tagFilter: string
}

interface FocusTargetRequest {
  readonly taskId: string
  readonly imageIndex: number | null
  readonly epoch: number
  readonly seq: number
  readonly autoOpenLightbox?: boolean
}

type LightboxSelection =
  | {
      readonly source: 'gallery'
      readonly rel: string
    }
  | {
      readonly source: 'focused'
      readonly taskId: string
      readonly imageIndex: number
    }

const SEARCH_DEBOUNCE_MS = 250
const EMPTY_ITEMS: readonly GalleryImageItem[] = []

async function copyPrivateLinkToClipboard(text: string): Promise<boolean> {
  if (!text) return false
  if (
    typeof navigator !== 'undefined' &&
    navigator.clipboard &&
    typeof navigator.clipboard.writeText === 'function'
  ) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      // 回落到临时 textarea 复制
    }
  }
  if (typeof document === 'undefined') return false
  const textarea = document.createElement('textarea')
  textarea.value = text
  textarea.setAttribute('readonly', '')
  textarea.style.position = 'fixed'
  textarea.style.opacity = '0'
  document.body.appendChild(textarea)
  textarea.select()
  try {
    return document.execCommand('copy')
  } catch {
    return false
  } finally {
    textarea.remove()
  }
}

/**
 * 图库、单图标签、受控灯箱预览、任务精确定位与多副本存储运维主页面（F4 W3-2）：
 * - 以实际受控缩略图网格为主体，配合独立口径统计条、零原生 `<select>` 筛选工具栏与独立运维弹层；
 * - URL 仅同步 `channel`/`start_date`/`end_date`/`page`/`page_size`（24/48/96），搜索与标签仅驻留内存并在前进/后退时复位；
 * - 标签、磁盘摘要与同步队列摘要各自独立降级，任何一项失败绝不清空主图库列表。
 */
export function GalleryPage({
  urlSearch,
  onUpdateUrlSearch,
  onOpenTaskInPending,
}: GalleryPageProps) {
  const { auth, dataSource } = useConsoleServices()
  const session = useAuthSession()
  const isMobile = useIsMobileViewport()

  const canRetrySync = typeof dataSource.retryStorageSync === 'function'

  // 1. URL 白名单参数与页长偏好规范化（仅主动修改页长才写偏好；分享链与前进后退绝不覆写）
  const channel: F4ChannelFilter = urlSearch.channel ?? 'all'
  const startDate = urlSearch.start_date ?? ''
  const endDate = urlSearch.end_date ?? ''
  const urlPage = urlSearch.page ?? 1
  const normalizedResolution = resolveNormalizedGallerySearch(urlSearch)
  const pageSize: GalleryPageSize =
    parseGalleryPageSize(urlSearch.page_size) ??
    normalizedResolution.normalized.page_size ??
    DEFAULT_GALLERY_PAGE_SIZE

  const urlSig = serializeGalleryUrlSig(urlSearch)

  // 2. 仅驻留内存的搜索框（250ms 防抖）与标签筛选（即时），浏览器前进/后退时自动复位
  const [memoryFilters, setMemoryFilters] = useState<MemoryFilterState>(() => ({
    trackedUrlSig: urlSig,
    expectedOwnSig: null,
    searchInput: '',
    committedSearch: '',
    tagFilter: 'all',
  }))

  // 当 urlSearch 发生非本页发起的外部变化（浏览器前进/后退）时同步复位内存搜索与标签筛选
  if (memoryFilters.trackedUrlSig !== urlSig) {
    const prevParts = memoryFilters.trackedUrlSig.split('|')
    const nextParts = urlSig.split('|')
    const isInitialPageSizeNormalizationOnly =
      prevParts[4] === '' &&
      nextParts[4] !== '' &&
      prevParts[0] === nextParts[0] &&
      prevParts[1] === nextParts[1] &&
      prevParts[2] === nextParts[2] &&
      prevParts[3] === nextParts[3]

    if (
      memoryFilters.expectedOwnSig === urlSig ||
      isInitialPageSizeNormalizationOnly
    ) {
      setMemoryFilters({
        ...memoryFilters,
        trackedUrlSig: urlSig,
        expectedOwnSig: null,
      })
    } else {
      setMemoryFilters({
        trackedUrlSig: urlSig,
        expectedOwnSig: null,
        searchInput: '',
        committedSearch: '',
        tagFilter: 'all',
      })
    }
  }

  const { searchInput, committedSearch, tagFilter } = memoryFilters

  // 3. 主图库列表与三类独立降级副数据源状态
  const [galleryData, setGalleryData] = useState<GalleryImagesResponse | null>(
    null,
  )
  const [galleryDataScopeKey, setGalleryDataScopeKey] = useState('')
  const [galleryLoading, setGalleryLoading] = useState(false)
  const [galleryError, setGalleryError] = useState('')
  const [maintenanceMode, setMaintenanceMode] = useState(false)

  const [allTags, setAllTags] = useState<string[]>([])
  const [tagsError, setTagsError] = useState('')

  const [storageSummary, setStorageSummary] =
    useState<ImageStorageSummary | null>(null)
  const [storageSummaryError, setStorageSummaryError] = useState('')

  const [syncStatusSummary, setSyncStatusSummary] =
    useState<StorageSyncStatusSnapshot | null>(null)
  const [syncSummaryError, setSyncSummaryError] = useState('')

  // 4. 跨页精确定位（gallery_task handoff）独立聚焦区状态
  const [focusTarget, setFocusTarget] = useState<FocusTargetRequest | null>(
    null,
  )
  const [focusedTaskDetail, setFocusedTaskDetail] =
    useState<ImageTaskDetailResponse | null>(null)
  const [focusedTaskLoading, setFocusedTaskLoading] = useState(false)
  const [focusedTaskError, setFocusedTaskError] = useState('')
  const [focusedPreviewNotice, setFocusedPreviewNotice] = useState('')

  // 5. 灯箱、单图标签弹窗、多副本存储弹层与单图快捷操作状态
  const [lightboxSelection, setLightboxSelection] =
    useState<LightboxSelection | null>(null)
  const [tagEditorTarget, setTagEditorTarget] = useState<{
    readonly item: GalleryImageItem
    readonly scopeKey: string
  } | null>(null)
  const [storageModalOpen, setStorageModalOpen] = useState(false)
  const [mobileFilterSheetOpen, setMobileFilterSheetOpen] = useState(false)
  const [retryingRelMap, setRetryingRelMap] = useState<Record<string, boolean>>(
    {},
  )
  const [copiedKey, setCopiedKey] = useState('')
  const [downloadingKey, setDownloadingKey] = useState('')

  // 并发/中止/会话代次引用
  const mountedRef = useRef(true)
  const sessionEpochRef = useRef(session.sessionEpoch)
  const focusedTaskDetailRef = useRef<ImageTaskDetailResponse | null>(null)
  const galleryReqSeqRef = useRef(0)
  const tagsReqSeqRef = useRef(0)
  const storageReqSeqRef = useRef(0)
  const syncReqSeqRef = useRef(0)
  const focusTriggerSeqRef = useRef(0)
  const focusReqSeqRef = useRef(0)
  const searchDebounceSeqRef = useRef(0)

  const galleryAbortRef = useRef<AbortController | null>(null)
  const tagsAbortRef = useRef<AbortController | null>(null)
  const storageAbortRef = useRef<AbortController | null>(null)
  const syncAbortRef = useRef<AbortController | null>(null)
  const focusAbortRef = useRef<AbortController | null>(null)
  const retryAbortMapRef = useRef<Map<string, AbortController>>(new Map())
  const downloadAbortRef = useRef<AbortController | null>(null)

  const searchTimerRef = useRef<number | null>(null)
  const copyTimerRef = useRef<number | null>(null)
  const isComposingRef = useRef(false)
  const lastNormalizedSigRef = useRef<string | null>(null)
  const lastLoadedScopeKeyRef = useRef('')
  const suppressAutoLoadScopeKeyRef = useRef<string | null>(null)
  const currentUrlParamsRef = useRef({
    channel,
    startDate,
    endDate,
    urlPage,
    pageSize,
  })

  useEffect(() => {
    currentUrlParamsRef.current = {
      channel,
      startDate,
      endDate,
      urlPage,
      pageSize,
    }
  }, [channel, startDate, endDate, urlPage, pageSize])

  useEffect(() => {
    sessionEpochRef.current = session.sessionEpoch
  }, [session.sessionEpoch])

  useEffect(() => {
    focusedTaskDetailRef.current = focusedTaskDetail
  }, [focusedTaskDetail])

  const cancelSearchTimer = useCallback(() => {
    searchDebounceSeqRef.current += 1
    if (searchTimerRef.current !== null) {
      window.clearTimeout(searchTimerRef.current)
      searchTimerRef.current = null
    }
  }, [])

  const updateUrlAsOwn = useCallback(
    (next: GalleryUrlSearch, options?: { replace?: boolean }) => {
      const nextSig = serializeGalleryUrlSig(next)
      setMemoryFilters((prev) => ({
        ...prev,
        expectedOwnSig: nextSig,
      }))
      onUpdateUrlSearch(next, options)
    },
    [onUpdateUrlSearch],
  )

  // 首次裸进或未显式带 page_size 时，用 replace: true 补齐规范 page_size（不覆写用户偏好）
  useEffect(() => {
    if (urlSearch.page_size !== undefined) {
      lastNormalizedSigRef.current = null
      return
    }
    const sig = `${urlSearch.channel ?? ''}|${urlSearch.start_date ?? ''}|${urlSearch.end_date ?? ''}|${urlSearch.page ?? ''}`
    if (lastNormalizedSigRef.current === sig) return
    const { normalized, needsReplace } =
      resolveNormalizedGallerySearch(urlSearch)
    if (needsReplace) {
      lastNormalizedSigRef.current = sig
      onUpdateUrlSearch(normalized, { replace: true })
    }
  }, [urlSearch, onUpdateUrlSearch])

  // 监听真实浏览器 popstate：同步取消防抖计时并复位内存搜索与标签筛选
  useEffect(() => {
    if (typeof window === 'undefined') return
    const handlePopState = () => {
      cancelSearchTimer()
      setMemoryFilters((prev) => ({
        ...prev,
        expectedOwnSig: null,
        searchInput: '',
        committedSearch: '',
        tagFilter: 'all',
      }))
    }
    window.addEventListener('popstate', handlePopState)
    return () => window.removeEventListener('popstate', handlePopState)
  }, [cancelSearchTimer])

  const scopeKey = useMemo(
    () =>
      [
        session.sessionEpoch,
        channel,
        startDate,
        endDate,
        committedSearch.trim(),
        tagFilter,
        urlPage,
        pageSize,
      ].join('|'),
    [
      session.sessionEpoch,
      channel,
      startDate,
      endDate,
      committedSearch,
      tagFilter,
      urlPage,
      pageSize,
    ],
  )

  // 换页/换筛选（scopeKey 变化）时自动清空旧标签编辑目标，避免跨范围沿用旧卡片对象
  if (tagEditorTarget !== null && tagEditorTarget.scopeKey !== scopeKey) {
    setTagEditorTarget(null)
  }

  const isRefreshError = Boolean(
    galleryError && galleryData !== null && galleryDataScopeKey === scopeKey,
  )

  // 读取主图库列表（强制正 limit、中止过期请求、丢弃乱序响应、同范围失败保旧页、换范围失败不沿用旧内容）
  const loadGalleryList = useCallback(
    async (options?: {
      overrideTag?: string
      overrideSearch?: string
      overridePage?: number
    }): Promise<boolean> => {
      if (
        !auth.getSession().authenticated ||
        typeof dataSource.listGalleryImages !== 'function'
      ) {
        return false
      }

      const effectiveTag = options?.overrideTag ?? tagFilter
      const effectiveSearch = (options?.overrideSearch ?? committedSearch).trim()
      const effectivePage = options?.overridePage ?? urlPage
      const safeLimit: GalleryPageSize =
        parseGalleryPageSize(pageSize) ?? DEFAULT_GALLERY_PAGE_SIZE
      const offset = Math.max(0, (effectivePage - 1) * safeLimit)

      const startEpoch = sessionEpochRef.current
      const targetScopeKey = [
        startEpoch,
        channel,
        startDate,
        endDate,
        effectiveSearch,
        effectiveTag,
        effectivePage,
        safeLimit,
      ].join('|')
      const isSameScope = lastLoadedScopeKeyRef.current === targetScopeKey

      galleryAbortRef.current?.abort()
      const controller = new AbortController()
      galleryAbortRef.current = controller
      const reqSeq = ++galleryReqSeqRef.current

      setGalleryLoading(true)
      setGalleryError('')
      if (!isSameScope) {
        setGalleryData(null)
        setGalleryDataScopeKey('')
      }

      try {
        const res = await dataSource.listGalleryImages(
          {
            channel: channel !== 'all' ? channel : undefined,
            startDate: startDate || undefined,
            endDate: endDate || undefined,
            search: effectiveSearch || undefined,
            tag: effectiveTag !== 'all' ? effectiveTag : undefined,
            limit: safeLimit,
            offset,
          },
          controller.signal,
        )

        if (
          !mountedRef.current ||
          reqSeq !== galleryReqSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          controller.signal.aborted
        ) {
          return false
        }

        setMaintenanceMode(false)
        setGalleryError('')
        setGalleryData(res)
        setGalleryDataScopeKey(targetScopeKey)
        lastLoadedScopeKeyRef.current = targetScopeKey

        // 服务端若将越界页码回正（如空集返回第 1 页或末页缩短），无痕替换当前 URL 页码
        const serverTargetPage =
          res.total === 0 ? 1 : Math.max(1, Math.min(res.page, res.pageCount || 1))
        if (effectivePage > serverTargetPage) {
          updateUrlAsOwn(
            buildGalleryUrlSearch({
              channel,
              startDate,
              endDate,
              page: serverTargetPage,
              pageSize: safeLimit,
            }),
            { replace: true },
          )
        }

        return true
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          reqSeq !== galleryReqSeqRef.current ||
          startEpoch !== sessionEpochRef.current
        ) {
          return false
        }
        if (isMaintenanceError(err)) {
          setMaintenanceMode(true)
        }
        const classified = classifyGalleryError(
          err,
          '加载图库列表失败，请稍后重试。',
        )
        setGalleryError(classified.message)
        if (!isSameScope) {
          setGalleryData(null)
          setGalleryDataScopeKey('')
        }
        return false
      } finally {
        if (galleryAbortRef.current === controller) {
          galleryAbortRef.current = null
        }
        if (mountedRef.current && reqSeq === galleryReqSeqRef.current) {
          setGalleryLoading(false)
        }
      }
    },
    [
      auth,
      channel,
      committedSearch,
      dataSource,
      endDate,
      pageSize,
      startDate,
      tagFilter,
      updateUrlAsOwn,
      urlPage,
    ],
  )

  // 独立读取全局标签列表（失败降级，绝不清空主图库列表）
  const loadTags = useCallback(async (): Promise<boolean> => {
    if (
      !auth.getSession().authenticated ||
      typeof dataSource.listGalleryTags !== 'function'
    ) {
      return false
    }
    tagsAbortRef.current?.abort()
    const controller = new AbortController()
    tagsAbortRef.current = controller
    const reqSeq = ++tagsReqSeqRef.current
    const startEpoch = sessionEpochRef.current

    try {
      const res = await dataSource.listGalleryTags(controller.signal)
      if (
        !mountedRef.current ||
        reqSeq !== tagsReqSeqRef.current ||
        startEpoch !== sessionEpochRef.current ||
        controller.signal.aborted
      ) {
        return false
      }
      setTagsError('')
      setAllTags(Array.isArray(res.tags) ? res.tags : [])
      return true
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        reqSeq !== tagsReqSeqRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return false
      }
      if (isMaintenanceError(err)) {
        setMaintenanceMode(true)
      }
      const classified = classifyGalleryError(err, '读取标签列表失败')
      setTagsError(classified.message)
      return false
    } finally {
      if (tagsAbortRef.current === controller) {
        tagsAbortRef.current = null
      }
    }
  }, [auth, dataSource])

  // 独立读取磁盘与图库空间摘要（失败降级，绝不清空主图库列表）
  const loadStorageSummary = useCallback(async (): Promise<boolean> => {
    if (
      !auth.getSession().authenticated ||
      typeof dataSource.getImageStorageSummary !== 'function'
    ) {
      return false
    }
    storageAbortRef.current?.abort()
    const controller = new AbortController()
    storageAbortRef.current = controller
    const reqSeq = ++storageReqSeqRef.current
    const startEpoch = sessionEpochRef.current

    try {
      const res = await dataSource.getImageStorageSummary(controller.signal)
      if (
        !mountedRef.current ||
        reqSeq !== storageReqSeqRef.current ||
        startEpoch !== sessionEpochRef.current ||
        controller.signal.aborted
      ) {
        return false
      }
      setStorageSummaryError('')
      setStorageSummary(res)
      return true
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        reqSeq !== storageReqSeqRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return false
      }
      if (isMaintenanceError(err)) {
        setMaintenanceMode(true)
      }
      const classified = classifyGalleryError(err, '读取磁盘摘要失败')
      setStorageSummaryError(classified.message)
      return false
    } finally {
      if (storageAbortRef.current === controller) {
        storageAbortRef.current = null
      }
    }
  }, [auth, dataSource])

  // 独立读取同步队列摘要（失败降级，绝不清空主图库列表）
  const loadSyncSummary = useCallback(async (): Promise<boolean> => {
    if (
      !auth.getSession().authenticated ||
      typeof dataSource.getStorageSyncStatus !== 'function'
    ) {
      return false
    }
    syncAbortRef.current?.abort()
    const controller = new AbortController()
    syncAbortRef.current = controller
    const reqSeq = ++syncReqSeqRef.current
    const startEpoch = sessionEpochRef.current

    try {
      const res = await dataSource.getStorageSyncStatus(
        undefined,
        controller.signal,
      )
      if (
        !mountedRef.current ||
        reqSeq !== syncReqSeqRef.current ||
        startEpoch !== sessionEpochRef.current ||
        controller.signal.aborted
      ) {
        return false
      }
      setSyncSummaryError('')
      setSyncStatusSummary(res)
      return true
    } catch (err) {
      if (
        isAbortError(err) ||
        !mountedRef.current ||
        reqSeq !== syncReqSeqRef.current ||
        startEpoch !== sessionEpochRef.current
      ) {
        return false
      }
      if (isMaintenanceError(err)) {
        setMaintenanceMode(true)
      }
      const classified = classifyGalleryError(err, '读取同步摘要失败')
      setSyncSummaryError(classified.message)
      return false
    } finally {
      if (syncAbortRef.current === controller) {
        syncAbortRef.current = null
      }
    }
  }, [auth, dataSource])

  // 范围变化时重新拉取主列表
  useEffect(() => {
    if (!session.authenticated) return
    if (suppressAutoLoadScopeKeyRef.current === scopeKey) {
      suppressAutoLoadScopeKeyRef.current = null
      return
    }
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      void loadGalleryList()
    })
    return () => {
      cancelled = true
    }
  }, [session.authenticated, scopeKey, loadGalleryList])

  // 会话就绪/换代时独立并行拉取标签、磁盘摘要、同步摘要
  useEffect(() => {
    if (!session.authenticated) return
    let cancelled = false
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      void Promise.allSettled([
        loadTags(),
        loadStorageSummary(),
        loadSyncSummary(),
      ])
    })
    return () => {
      cancelled = true
    }
  }, [
    session.authenticated,
    session.sessionEpoch,
    loadTags,
    loadStorageSummary,
    loadSyncSummary,
  ])

  // 跨页精确定位（Step A：仅消费一次 gallery_task 交接并写入组件状态，兼容 React 19 StrictMode 双挂载）
  useEffect(() => {
    if (!session.authenticated) return
    let cancelled = false
    const currentEpoch = session.sessionEpoch
    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      const handoff = consumeOpsHandoff('gallery_task', currentEpoch)
      if (!handoff) return
      const seq = ++focusTriggerSeqRef.current
      setFocusTarget({
        taskId: handoff.taskId,
        imageIndex:
          typeof handoff.imageIndex === 'number' ? handoff.imageIndex : null,
        epoch: currentEpoch,
        seq,
        autoOpenLightbox: true,
      })
    })
    return () => {
      cancelled = true
    }
  }, [session.authenticated, session.sessionEpoch, urlSig])

  // 跨页精确定位（Step B：按 focusTarget 独立拉取 /api/image-tasks/{id}，严格核对 taskId 与 imageIndex）
  useEffect(() => {
    if (
      !focusTarget ||
      !session.authenticated ||
      focusTarget.epoch !== session.sessionEpoch
    ) {
      return
    }

    let cancelled = false
    const controller = new AbortController()
    const target = focusTarget

    void Promise.resolve().then(() => {
      if (cancelled || !mountedRef.current) return
      if (typeof dataSource.getImageTaskDetail !== 'function') {
        setFocusedTaskError('当前数据源不支持按任务号读取图片任务详情。')
        return
      }

      focusAbortRef.current?.abort()
      focusAbortRef.current = controller
      const reqSeq = ++focusReqSeqRef.current

      setFocusedTaskLoading(true)
      setFocusedTaskError('')
      if (target.autoOpenLightbox !== false) {
        setFocusedPreviewNotice('')
        setFocusedTaskDetail(null)
      }

      void dataSource
        .getImageTaskDetail(target.taskId, controller.signal)
        .then((detail) => {
          if (
            cancelled ||
            !mountedRef.current ||
            reqSeq !== focusReqSeqRef.current ||
            target.epoch !== sessionEpochRef.current ||
            controller.signal.aborted
          ) {
            return
          }

          // 严格二次核对精确任务 ID（大小写敏感），错配绝不展示或打开灯箱
          if (!detail?.item || detail.item.taskId !== target.taskId) {
            setFocusedTaskDetail(null)
            setFocusedTaskError(
              '返回的任务号与目标定位任务不一致，已丢弃结果并拒绝展示。',
            )
            setLightboxSelection((prev) =>
              prev?.source === 'focused' ? null : prev,
            )
            return
          }

          setFocusedTaskDetail(detail)

          if (target.autoOpenLightbox === false) {
            return
          }

          if (target.imageIndex !== null) {
            // 严格按真实零基 artifact.imageIndex 匹配（含 0），严禁用数组下标代替
            const matched = detail.artifacts.find(
              (art) => art.imageIndex === target.imageIndex,
            )
            if (!matched) {
              setFocusedPreviewNotice(
                `未找到序号为 #${target.imageIndex + 1}（image_index=${target.imageIndex}）的产物，已拒绝以其他图片替代。`,
              )
              return
            }
            const safeUrl = resolveSafeOriginalMediaUrl(
              matched.url,
              matched.rel,
            )
            if (!matched.readable) {
              const replica = resolveReplicaState(matched)
              setFocusedPreviewNotice(
                replica.isNodeDisabled
                  ? `目标产物 #${matched.imageIndex + 1} 绑定的 WebDAV 节点已停用，当前不可读，未以其他图片替代。`
                  : `目标产物 #${matched.imageIndex + 1} 当前不可读（${replica.label}），未以其他图片替代。`,
              )
              return
            }
            if (!safeUrl) {
              setFocusedPreviewNotice(
                `目标产物 #${matched.imageIndex + 1} 缺少合法同源私有图片地址，已拒绝预览且未以其他图片替代。`,
              )
              return
            }
            setLightboxSelection({
              source: 'focused',
              taskId: detail.item.taskId,
              imageIndex: matched.imageIndex,
            })
            return
          }

          // 未指定 imageIndex 时取首张 readable 且具备合法同源私图地址的产物
          const firstReadable = detail.artifacts.find(
            (art) =>
              art.readable &&
              resolveSafeOriginalMediaUrl(art.url, art.rel).length > 0,
          )
          if (firstReadable) {
            setLightboxSelection({
              source: 'focused',
              taskId: detail.item.taskId,
              imageIndex: firstReadable.imageIndex,
            })
          } else if (detail.artifacts.length > 0) {
            setFocusedPreviewNotice(
              '该任务所有产物当前均不可读或缺少合法同源私图地址，未自动打开预览。',
            )
          }
        })
        .catch((err) => {
          if (
            cancelled ||
            isAbortError(err) ||
            !mountedRef.current ||
            reqSeq !== focusReqSeqRef.current ||
            target.epoch !== sessionEpochRef.current
          ) {
            return
          }
          const classified = classifyGalleryError(
            err,
            '读取目标图片任务详情失败，请稍后重试。',
          )
          if (classified.kind === 'maintenance') {
            setMaintenanceMode(true)
          }
          setFocusedTaskDetail(null)
          setFocusedTaskError(classified.message)
        })
        .finally(() => {
          if (focusAbortRef.current === controller) {
            focusAbortRef.current = null
          }
          if (mountedRef.current && reqSeq === focusReqSeqRef.current) {
            setFocusedTaskLoading(false)
          }
        })
    })

    return () => {
      cancelled = true
      controller.abort()
    }
  }, [focusTarget, session.authenticated, session.sessionEpoch, dataSource])

  // 静默刷新聚焦任务详情（用于单图补传重试成功后的随访更新：绝不清空旧详情，绝不强行重开或抢回灯箱）
  const refreshFocusedTaskSilent = useCallback(
    async (taskId: string) => {
      if (
        !mountedRef.current ||
        !auth.getSession().authenticated ||
        typeof dataSource.getImageTaskDetail !== 'function'
      ) {
        return
      }
      const startEpoch = sessionEpochRef.current
      focusAbortRef.current?.abort()
      const controller = new AbortController()
      focusAbortRef.current = controller
      const reqSeq = ++focusReqSeqRef.current

      try {
        const detail = await dataSource.getImageTaskDetail(
          taskId,
          controller.signal,
        )
        if (
          !mountedRef.current ||
          reqSeq !== focusReqSeqRef.current ||
          startEpoch !== sessionEpochRef.current ||
          controller.signal.aborted ||
          !auth.getSession().authenticated
        ) {
          return
        }
        if (!detail?.item || detail.item.taskId !== taskId) {
          return
        }
        setFocusedTaskDetail(detail)
        setFocusedTaskError('')
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          reqSeq !== focusReqSeqRef.current ||
          startEpoch !== sessionEpochRef.current
        ) {
          return
        }
        if (isMaintenanceError(err)) {
          setMaintenanceMode(true)
        }
      } finally {
        if (focusAbortRef.current === controller) {
          focusAbortRef.current = null
        }
      }
    },
    [auth, dataSource],
  )

  // 会话切换、登出、强制旁路、pagehide 与卸载清理
  useEffect(() => {
    mountedRef.current = true

    const abortAllInFlight = () => {
      cancelSearchTimer()
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
        copyTimerRef.current = null
      }
      galleryReqSeqRef.current += 1
      tagsReqSeqRef.current += 1
      storageReqSeqRef.current += 1
      syncReqSeqRef.current += 1
      focusReqSeqRef.current += 1
      galleryAbortRef.current?.abort()
      galleryAbortRef.current = null
      tagsAbortRef.current?.abort()
      tagsAbortRef.current = null
      storageAbortRef.current?.abort()
      storageAbortRef.current = null
      syncAbortRef.current?.abort()
      syncAbortRef.current = null
      focusAbortRef.current?.abort()
      focusAbortRef.current = null
      downloadAbortRef.current?.abort()
      downloadAbortRef.current = null
      retryAbortMapRef.current.forEach((ctrl) => ctrl.abort())
      retryAbortMapRef.current.clear()
    }

    const wipeSessionState = () => {
      abortAllInFlight()
      lastLoadedScopeKeyRef.current = ''
      focusedTaskDetailRef.current = null
      if (mountedRef.current) {
        setMemoryFilters((prev) => ({
          ...prev,
          searchInput: '',
          committedSearch: '',
          tagFilter: 'all',
        }))
        setGalleryData(null)
        setGalleryDataScopeKey('')
        setGalleryLoading(false)
        setGalleryError('')
        setAllTags([])
        setTagsError('')
        setStorageSummary(null)
        setStorageSummaryError('')
        setSyncStatusSummary(null)
        setSyncSummaryError('')
        setFocusTarget(null)
        setFocusedTaskDetail(null)
        setFocusedTaskLoading(false)
        setFocusedTaskError('')
        setFocusedPreviewNotice('')
        setLightboxSelection(null)
        setTagEditorTarget(null)
        setStorageModalOpen(false)
        setMobileFilterSheetOpen(false)
        setRetryingRelMap({})
        setCopiedKey('')
        setDownloadingKey('')
        setMaintenanceMode(false)
      }
    }

    const unsubBypass = onForcedNavigationBypass(wipeSessionState)
    let lastEpoch = auth.getSession().sessionEpoch
    let lastAuth = auth.getSession().authenticated
    const unsubAuth = auth.subscribe(() => {
      const next = auth.getSession()
      if (next.sessionEpoch !== lastEpoch || next.authenticated !== lastAuth) {
        lastEpoch = next.sessionEpoch
        lastAuth = next.authenticated
        wipeSessionState()
      }
    })

    const handlePageHide = () => {
      const urlState = currentUrlParamsRef.current
      suppressAutoLoadScopeKeyRef.current = [
        sessionEpochRef.current,
        urlState.channel,
        urlState.startDate,
        urlState.endDate,
        '',
        'all',
        urlState.urlPage,
        urlState.pageSize,
      ].join('|')
      wipeSessionState()
    }
    if (typeof window !== 'undefined') {
      window.addEventListener('pagehide', handlePageHide)
    }

    return () => {
      mountedRef.current = false
      unsubBypass()
      unsubAuth()
      if (typeof window !== 'undefined') {
        window.removeEventListener('pagehide', handlePageHide)
      }
      abortAllInFlight()
    }
  }, [auth, cancelSearchTimer])

  // 派生视图数据
  const galleryItems = galleryData?.items ?? EMPTY_ITEMS
  const filteredTotal = galleryData?.total ?? 0
  const filteredTotalSize = galleryData?.totalSize ?? 0
  const serverPage = galleryData?.page ?? urlPage
  const serverPageCount = galleryData?.pageCount ?? 1

  const isFirstLoadNoData =
    galleryLoading && galleryData === null && !galleryError
  const showSkeleton = useDelayedLoading(isFirstLoadNoData, 150)

  const hasActiveFilters =
    channel !== 'all' ||
    tagFilter !== 'all' ||
    Boolean(startDate) ||
    Boolean(endDate) ||
    searchInput.trim().length > 0

  const activeSheetFilterCount =
    (channel !== 'all' ? 1 : 0) +
    (tagFilter !== 'all' ? 1 : 0) +
    (startDate || endDate ? 1 : 0)

  // 标签选项（若当前内存选中的 tagFilter 尚未在 allTags 中，仍保留以保持 Select 受控）
  const tagSelectOptions = useMemo(() => {
    const set = new Set<string>(allTags)
    if (tagFilter !== 'all' && tagFilter.trim()) {
      set.add(tagFilter)
    }
    return Array.from(set)
  }, [allTags, tagFilter])

  const tagSearchableOptions = useMemo<SearchableSelectOption[]>(
    () => tagSelectOptions.map((tag) => ({ value: tag, label: tag })),
    [tagSelectOptions],
  )

  // 解析同步队列摘要徽章
  const syncBadgeSummary = useMemo<{
    label: string
    variant: 'abnormal' | 'limited' | 'info' | 'normal' | 'disabled'
  } | null>(() => {
    if (maintenanceMode) {
      return { label: '维护模式', variant: 'abnormal' }
    }
    if (syncSummaryError) {
      return { label: '摘要异常', variant: 'disabled' }
    }
    if (!syncStatusSummary) return null
    if (syncStatusSummary.paused) {
      return { label: '队列已暂停', variant: 'limited' }
    }
    if (syncStatusSummary.failed > 0) {
      return { label: `${syncStatusSummary.failed} 失败`, variant: 'abnormal' }
    }
    const activeCount =
      syncStatusSummary.pending +
      syncStatusSummary.running +
      syncStatusSummary.cleanupStaging
    if (activeCount > 0) {
      return { label: `${activeCount} 同步中`, variant: 'info' }
    }
    if (syncStatusSummary.pausedNodeDisabled > 0) {
      return {
        label: `${syncStatusSummary.pausedNodeDisabled} 节点停用`,
        variant: 'limited',
      }
    }
    return { label: '队列空闲', variant: 'normal' }
  }, [maintenanceMode, syncStatusSummary, syncSummaryError])

  // 解析当前灯箱展示条目及前后切换列表
  const galleryNavigableItems = useMemo(
    () =>
      galleryItems.filter((item) => {
        const replica = resolveReplicaState(item)
        if (replica.isUnavailable || replica.isNodeDisabled) return false
        return resolveSafeOriginalMediaUrl(item.url, item.rel).length > 0
      }),
    [galleryItems],
  )

  const focusedNavigableArtifacts = useMemo(() => {
    if (!focusedTaskDetail) return [] as ImageTaskArtifactItem[]
    return focusedTaskDetail.artifacts.filter(
      (art) =>
        art.readable &&
        resolveSafeOriginalMediaUrl(art.url, art.rel).length > 0,
    )
  }, [focusedTaskDetail])

  const resolvedLightbox = useMemo<{
    media: LightboxMediaItem | null
    positionLabel?: string
    hasPrev: boolean
    hasNext: boolean
    onPrev?: () => void
    onNext?: () => void
  }>(() => {
    if (!lightboxSelection) {
      return { media: null, hasPrev: false, hasNext: false }
    }
    if (lightboxSelection.source === 'gallery') {
      const idx = galleryNavigableItems.findIndex(
        (it) => it.rel === lightboxSelection.rel,
      )
      const currentItem =
        idx >= 0
          ? galleryNavigableItems[idx]
          : galleryItems.find((it) => it.rel === lightboxSelection.rel)
      if (!currentItem) {
        return { media: null, hasPrev: false, hasNext: false }
      }
      const hasPrev = idx > 0
      const hasNext = idx >= 0 && idx < galleryNavigableItems.length - 1
      return {
        media: galleryItemToLightboxMedia(currentItem),
        positionLabel:
          idx >= 0 ? `${idx + 1} / ${galleryNavigableItems.length}` : undefined,
        hasPrev,
        hasNext,
        onPrev: hasPrev
          ? () =>
              setLightboxSelection({
                source: 'gallery',
                rel: galleryNavigableItems[idx - 1]!.rel,
              })
          : undefined,
        onNext: hasNext
          ? () =>
              setLightboxSelection({
                source: 'gallery',
                rel: galleryNavigableItems[idx + 1]!.rel,
              })
          : undefined,
      }
    }

    // focused task artifact
    if (
      !focusedTaskDetail ||
      focusedTaskDetail.item.taskId !== lightboxSelection.taskId
    ) {
      return { media: null, hasPrev: false, hasNext: false }
    }
    const currentArt = focusedTaskDetail.artifacts.find(
      (art) => art.imageIndex === lightboxSelection.imageIndex,
    )
    if (!currentArt) {
      return { media: null, hasPrev: false, hasNext: false }
    }
    const cleanRel = currentArt.rel.trim()
    const matchedFullItem = cleanRel
      ? (galleryItems.find((it) => it.rel === cleanRel) ?? null)
      : null
    const navIdx = focusedNavigableArtifacts.findIndex(
      (art) => art.imageIndex === currentArt.imageIndex,
    )
    const hasPrev = navIdx > 0
    const hasNext =
      navIdx >= 0 && navIdx < focusedNavigableArtifacts.length - 1

    return {
      media: taskArtifactToLightboxMedia(
        currentArt,
        focusedTaskDetail.item,
        matchedFullItem,
      ),
      positionLabel:
        navIdx >= 0
          ? `任务产物 ${navIdx + 1} / ${focusedNavigableArtifacts.length}`
          : undefined,
      hasPrev,
      hasNext,
      onPrev: hasPrev
        ? () =>
            setLightboxSelection({
              source: 'focused',
              taskId: focusedTaskDetail.item.taskId,
              imageIndex: focusedNavigableArtifacts[navIdx - 1]!.imageIndex,
            })
        : undefined,
      onNext: hasNext
        ? () =>
            setLightboxSelection({
              source: 'focused',
              taskId: focusedTaskDetail.item.taskId,
              imageIndex: focusedNavigableArtifacts[navIdx + 1]!.imageIndex,
            })
        : undefined,
    }
  }, [
    focusedNavigableArtifacts,
    focusedTaskDetail,
    galleryItems,
    galleryNavigableItems,
    lightboxSelection,
  ])

  const activeTagEditorItem = useMemo(() => {
    if (!tagEditorTarget || tagEditorTarget.scopeKey !== scopeKey) {
      return null
    }
    return (
      galleryItems.find((it) => it.rel === tagEditorTarget.item.rel) ??
      tagEditorTarget.item
    )
  }, [galleryItems, scopeKey, tagEditorTarget])

  // 筛选与分页交互处理
  const handleChannelChange = useCallback(
    (nextChannel: F4ChannelFilter) => {
      if (nextChannel === channel) return
      updateUrlAsOwn(
        buildGalleryUrlSearch({
          channel: nextChannel,
          startDate,
          endDate,
          page: 1,
          pageSize,
        }),
      )
    },
    [channel, endDate, pageSize, startDate, updateUrlAsOwn],
  )

  const handleDateRangeChange = useCallback(
    ({ startDate: nextStart, endDate: nextEnd }: CalendarDateRangeValue) => {
      if (nextStart === startDate && nextEnd === endDate) return
      updateUrlAsOwn(
        buildGalleryUrlSearch({
          channel,
          startDate: nextStart,
          endDate: nextEnd,
          page: 1,
          pageSize,
        }),
      )
    },
    [channel, endDate, pageSize, startDate, updateUrlAsOwn],
  )

  const handleResetSheetFilters = useCallback(() => {
    if (tagFilter !== 'all') {
      setMemoryFilters((prev) => ({
        ...prev,
        tagFilter: 'all',
      }))
    }
    if (
      channel !== 'all' ||
      startDate ||
      endDate ||
      (tagFilter !== 'all' && urlPage > 1)
    ) {
      updateUrlAsOwn(
        buildGalleryUrlSearch({
          channel: 'all',
          startDate: '',
          endDate: '',
          page: 1,
          pageSize,
        }),
      )
    }
  }, [
    channel,
    endDate,
    pageSize,
    startDate,
    tagFilter,
    updateUrlAsOwn,
    urlPage,
  ])

  const handlePageChange = useCallback(
    (nextPage: number) => {
      if (nextPage === urlPage) return
      updateUrlAsOwn(
        buildGalleryUrlSearch({
          channel,
          startDate,
          endDate,
          page: nextPage,
          pageSize,
        }),
      )
    },
    [channel, endDate, pageSize, startDate, updateUrlAsOwn, urlPage],
  )

  const handlePageSizeChange = useCallback(
    (nextSizeRaw: number) => {
      const valid = parseGalleryPageSize(nextSizeRaw)
      if (!valid || valid === pageSize) return
      // 仅主动修改页长才持久化偏好
      writeGalleryPageSizePreference(valid)
      updateUrlAsOwn(
        buildGalleryUrlSearch({
          channel,
          startDate,
          endDate,
          page: 1,
          pageSize: valid,
        }),
      )
    },
    [channel, endDate, pageSize, startDate, updateUrlAsOwn],
  )

  const commitSearchImmediately = useCallback(
    (nextSearch: string) => {
      cancelSearchTimer()
      setMemoryFilters((prev) => ({
        ...prev,
        searchInput: nextSearch,
        committedSearch: nextSearch,
      }))
      if (urlPage > 1) {
        updateUrlAsOwn(
          buildGalleryUrlSearch({
            channel,
            startDate,
            endDate,
            page: 1,
            pageSize,
          }),
        )
      }
    },
    [
      cancelSearchTimer,
      channel,
      endDate,
      pageSize,
      startDate,
      updateUrlAsOwn,
      urlPage,
    ],
  )

  const scheduleDebouncedSearch = useCallback(
    (nextSearch: string) => {
      cancelSearchTimer()
      const debounceSeq = searchDebounceSeqRef.current
      searchTimerRef.current = window.setTimeout(() => {
        searchTimerRef.current = null
        if (!mountedRef.current || debounceSeq !== searchDebounceSeqRef.current) {
          return
        }
        setMemoryFilters((prev) => ({
          ...prev,
          committedSearch: nextSearch,
        }))
        if (urlPage > 1) {
          updateUrlAsOwn(
            buildGalleryUrlSearch({
              channel,
              startDate,
              endDate,
              page: 1,
              pageSize,
            }),
          )
        }
      }, SEARCH_DEBOUNCE_MS)
    },
    [
      cancelSearchTimer,
      channel,
      endDate,
      pageSize,
      startDate,
      updateUrlAsOwn,
      urlPage,
    ],
  )

  const handleTagFilterChange = useCallback(
    (nextTag: string) => {
      const normalized = nextTag || 'all'
      if (normalized === tagFilter) return
      setMemoryFilters((prev) => ({
        ...prev,
        tagFilter: normalized,
      }))
      if (urlPage > 1) {
        updateUrlAsOwn(
          buildGalleryUrlSearch({
            channel,
            startDate,
            endDate,
            page: 1,
            pageSize,
          }),
        )
      }
    },
    [channel, endDate, pageSize, startDate, tagFilter, updateUrlAsOwn, urlPage],
  )

  const handleClearFilters = useCallback(() => {
    cancelSearchTimer()
    setMemoryFilters((prev) => ({
      ...prev,
      searchInput: '',
      committedSearch: '',
      tagFilter: 'all',
    }))
    if (channel !== 'all' || startDate || endDate || urlPage > 1) {
      updateUrlAsOwn(
        buildGalleryUrlSearch({
          channel: 'all',
          startDate: '',
          endDate: '',
          page: 1,
          pageSize,
        }),
      )
    }
  }, [
    cancelSearchTimer,
    channel,
    endDate,
    pageSize,
    startDate,
    updateUrlAsOwn,
    urlPage,
  ])

  const handleManualRefresh = useCallback(async () => {
    await Promise.allSettled([
      loadGalleryList(),
      loadTags(),
      loadStorageSummary(),
      loadSyncSummary(),
    ])
  }, [loadGalleryList, loadStorageSummary, loadSyncSummary, loadTags])

  // 单图复制链接
  const handleCopyItemLink = useCallback(
    async (
      key: string,
      rawUrl: string | null | undefined,
      rel?: string | null,
    ) => {
      const safeOriginal = resolveSafeOriginalMediaUrl(rawUrl, rel)
      const fallbackOriginal = rel?.trim()
        ? buildPrivateMediaLogicalPathFromRel(rel.trim(), '/images/')
        : null
      const copyUrl = safeOriginal
        ? buildCopyablePrivateMediaLink(safeOriginal, fallbackOriginal)
        : ''
      if (!copyUrl) {
        toast.error('缺少合法同源私有图片链接，无法复制')
        return
      }
      const ok = await copyPrivateLinkToClipboard(copyUrl)
      if (!ok) {
        toast.error('复制私有链接失败，请检查剪贴板权限')
        return
      }
      setCopiedKey(key)
      toast.success('同源私有图片链接已复制')
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current)
      }
      copyTimerRef.current = window.setTimeout(() => {
        setCopiedKey('')
        copyTimerRef.current = null
      }, 1800)
    },
    [],
  )

  // 单图下载原图（绑定组件卸载/离页 AbortSignal，卸载或中止后静默跳过 toast）
  const handleDownloadItem = useCallback(
    async (params: {
      key: string
      rawUrl: string | null | undefined
      rel?: string | null
      filename: string
    }) => {
      if (downloadingKey === params.key) return
      const safeOriginal = resolveSafeOriginalMediaUrl(
        params.rawUrl,
        params.rel,
      )
      if (!safeOriginal) {
        toast.error('缺少合法同源原图地址，已拒绝下载（绝不回退缩略图）')
        return
      }
      downloadAbortRef.current?.abort()
      const controller = new AbortController()
      downloadAbortRef.current = controller
      const startEpoch = sessionEpochRef.current
      setDownloadingKey(params.key)
      try {
        const fallbackOriginal = params.rel?.trim()
          ? buildPrivateMediaLogicalPathFromRel(params.rel.trim(), '/images/')
          : null
        await downloadPrivateMedia(dataSource, {
          url: safeOriginal,
          fallbackLogicalPath: fallbackOriginal,
          filename: params.filename || 'jovemage-image.png',
          signal: controller.signal,
        })
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }
        toast.success(`已开始下载原图 ${params.filename}`)
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current
        ) {
          return
        }
        const msg =
          sanitizeSyncError(err instanceof Error ? err.message : '') ||
          '下载原图失败（未回退缩略图）'
        toast.error(msg)
      } finally {
        if (downloadAbortRef.current === controller) {
          downloadAbortRef.current = null
        }
        if (mountedRef.current) {
          setDownloadingKey((prev) => (prev === params.key ? '' : prev))
        }
      }
    },
    [auth, dataSource, downloadingKey],
  )

  // 单图重试补传（按 rel 维护独立 AbortController，绝不误杀并发重试；仅命中聚焦产物时静默刷新详情）
  const handleRetrySingleRel = useCallback(
    async (rel: string) => {
      const cleanRel = rel.trim()
      if (
        !cleanRel ||
        !canRetrySync ||
        typeof dataSource.retryStorageSync !== 'function' ||
        retryingRelMap[cleanRel] ||
        retryAbortMapRef.current.has(cleanRel) ||
        maintenanceMode ||
        isRefreshError
      ) {
        return
      }

      const startEpoch = sessionEpochRef.current
      const controller = new AbortController()
      retryAbortMapRef.current.set(cleanRel, controller)
      setRetryingRelMap((prev) => ({ ...prev, [cleanRel]: true }))

      try {
        const res = await dataSource.retryStorageSync(
          { mode: 'rels', rels: [cleanRel] },
          controller.signal,
        )
        if (
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current ||
          !auth.getSession().authenticated
        ) {
          return
        }

        if (res.retried === 0) {
          toast.warning(
            '未重新入队任何任务（可能对应节点仍停用或任务已不在可重试状态）',
          )
          void loadSyncSummary()
          return
        }

        // 服务端确认重新入队后更新本地卡片副本状态为待补传，并刷新列表与同步摘要
        setGalleryData((prev) => {
          if (!prev) return prev
          return {
            ...prev,
            items: prev.items.map((item) =>
              item.rel === cleanRel
                ? { ...item, replicaStatus: 'pending_sync', lastSyncError: '' }
                : item,
            ),
          }
        })
        toast.success(`已重新入队 ${res.retried} 个补传任务（不改绑节点）`)
        void Promise.allSettled([loadGalleryList(), loadSyncSummary()])

        // 仅当被重试 rel 属于当前聚焦任务产物时，静默刷新聚焦详情（绝不清空旧详情或强行重开灯箱）
        const currentFocused = focusedTaskDetailRef.current
        if (
          currentFocused &&
          currentFocused.artifacts.some((art) => art.rel.trim() === cleanRel)
        ) {
          void refreshFocusedTaskSilent(currentFocused.item.taskId)
        }
      } catch (err) {
        if (
          isAbortError(err) ||
          !mountedRef.current ||
          controller.signal.aborted ||
          startEpoch !== sessionEpochRef.current
        ) {
          return
        }
        const classified = classifyGalleryError(err, '单图重试补传失败')
        if (classified.kind === 'maintenance') {
          setMaintenanceMode(true)
        }
        toast.error(classified.message)
      } finally {
        if (retryAbortMapRef.current.get(cleanRel) === controller) {
          retryAbortMapRef.current.delete(cleanRel)
        }
        if (mountedRef.current) {
          setRetryingRelMap((prev) => {
            const next = { ...prev }
            delete next[cleanRel]
            return next
          })
        }
      }
    },
    [
      auth,
      canRetrySync,
      dataSource,
      isRefreshError,
      loadGalleryList,
      loadSyncSummary,
      maintenanceMode,
      refreshFocusedTaskSilent,
      retryingRelMap,
    ],
  )

  // 单图标签保存成功回调：立即同步卡片/灯箱，并随访刷新全局标签与失配筛选列表
  const handleTagSaved = useCallback(
    async (rel: string, savedTags: string[]): Promise<TagSaveFollowUpOutcome> => {
      setGalleryData((prev) => {
        if (!prev) return prev
        return {
          ...prev,
          items: prev.items.map((item) =>
            item.rel === rel ? { ...item, tags: savedTags } : item,
          ),
        }
      })
      setTagEditorTarget((prev) =>
        prev && prev.item.rel === rel
          ? { ...prev, item: { ...prev.item, tags: savedTags } }
          : prev,
      )

      const activeTagMismatched =
        tagFilter !== 'all' && !savedTags.includes(tagFilter)

      const tagsOk = await loadTags()
      let listOk = true
      if (activeTagMismatched) {
        listOk = await loadGalleryList()
      }

      if (!tagsOk || !listOk) {
        return {
          refreshFailed: true,
          activeTagMismatched,
          refreshErrorMessage:
            '单图标签已保存成功，但随访刷新全局标签或图库列表失败；请稍后手动刷新核对，切勿重复提交保存。',
        }
      }

      return {
        refreshFailed: false,
        activeTagMismatched,
      }
    },
    [loadGalleryList, loadTags, tagFilter],
  )

  const handleClearFocus = useCallback(() => {
    focusReqSeqRef.current += 1
    focusAbortRef.current?.abort()
    focusAbortRef.current = null
    focusedTaskDetailRef.current = null
    setFocusTarget(null)
    setFocusedTaskDetail(null)
    setFocusedTaskLoading(false)
    setFocusedTaskError('')
    setFocusedPreviewNotice('')
    setLightboxSelection((prev) => (prev?.source === 'focused' ? null : prev))
  }, [])

  const handleRefreshFocusedTask = useCallback(() => {
    setFocusTarget((prev) =>
      prev
        ? {
            ...prev,
            seq: ++focusTriggerSeqRef.current,
            autoOpenLightbox: false,
          }
        : null,
    )
  }, [])

  const paginationSummaryText = useMemo(() => {
    if (filteredTotal === 0) return '共 0 张图片'
    const startIdx = (serverPage - 1) * pageSize + 1
    const endIdx = Math.min(
      filteredTotal,
      Math.max(startIdx, startIdx + galleryItems.length - 1),
    )
    return `显示第 ${startIdx}–${endIdx} 张，共 ${filteredTotal} 张（第 ${serverPage} / ${Math.max(1, serverPageCount)} 页）`
  }, [filteredTotal, galleryItems.length, pageSize, serverPage, serverPageCount])

  return (
    <div className="flex w-full min-w-0 flex-col gap-4">
      {/* 1. 顶部独立口径紧凑摘要条（单一卡片 2×2 / 4×1，数值严禁滥用等宽字体） */}
      <section
        aria-label="图库与存储摘要"
        className="grid grid-cols-2 overflow-hidden rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)] xl:grid-cols-4"
      >
        {/* 筛选命中 */}
        <div className="flex min-w-0 items-center justify-between gap-2.5 border-r border-b border-[var(--border)] px-3.5 py-2.5 xl:border-b-0">
          <div className="min-w-0 space-y-0.5">
            <p className="truncate text-[11.5px] text-[var(--muted-foreground)]">
              当前筛选命中
            </p>
            <p className="truncate text-[18px] font-semibold leading-tight num-tabular text-[var(--foreground)]">
              {galleryData ? `${filteredTotal} 张` : galleryLoading ? '加载中…' : '—'}
            </p>
            <p className="truncate text-[11.5px] text-[var(--subtle-foreground)] num-tabular">
              {galleryData
                ? `筛选占用 ${formatGalleryBytes(filteredTotalSize)}`
                : '服务端先筛后分页'}
            </p>
          </div>
          <div className="hidden size-8 shrink-0 place-items-center rounded-lg bg-[var(--primary-soft)] text-[var(--primary-text)] sm:grid">
            <ImageIcon className="size-4" aria-hidden="true" />
          </div>
        </div>

        {/* 本地磁盘原图 */}
        <div className="flex min-w-0 items-center justify-between gap-2.5 border-b border-[var(--border)] px-3.5 py-2.5 xl:border-r xl:border-b-0">
          <div className="min-w-0 space-y-0.5">
            <p className="truncate text-[11.5px] text-[var(--muted-foreground)]">
              本地磁盘原图
            </p>
            <p className="truncate text-[18px] font-semibold leading-tight num-tabular text-[var(--foreground)]">
              {storageSummary ? `${storageSummary.imageCount} 张` : '—'}
            </p>
            <p className="truncate text-[11.5px] text-[var(--subtle-foreground)] num-tabular">
              {storageSummaryError
                ? '磁盘摘要暂不可用'
                : storageSummary
                  ? `${formatGalleryBytes(storageSummary.imageSizeBytes)} · 剩余 ${formatGalleryMb(storageSummary.diskFreeMb)}`
                  : '正在读取磁盘摘要…'}
            </p>
          </div>
          <div className="hidden size-8 shrink-0 place-items-center rounded-lg bg-[var(--elevated)] text-[var(--foreground)] sm:grid">
            <HardDrive className="size-4" aria-hidden="true" />
          </div>
        </div>

        {/* SQL 全目录记录（与本地磁盘、筛选命中严格分列） */}
        <div className="flex min-w-0 items-center justify-between gap-2.5 border-r border-[var(--border)] px-3.5 py-2.5">
          <div className="min-w-0 space-y-0.5">
            <p className="truncate text-[11.5px] text-[var(--muted-foreground)]">
              SQL 全目录记录
            </p>
            <p className="truncate text-[18px] font-semibold leading-tight num-tabular text-[var(--foreground)]">
              {storageSummary && storageSummary.catalogCount !== null
                ? `${storageSummary.catalogCount} 条`
                : '—'}
            </p>
            <p className="truncate text-[11.5px] text-[var(--subtle-foreground)]">
              {storageSummaryError
                ? '目录计数暂不可用'
                : storageSummary && storageSummary.catalogCount !== null
                  ? '含本地与仅远端 WebDAV 记录'
                  : '服务端未返回独立目录计数'}
            </p>
          </div>
          <div className="hidden size-8 shrink-0 place-items-center rounded-lg bg-[var(--status-info-bg)] text-[var(--status-info)] sm:grid">
            <Layers className="size-4" aria-hidden="true" />
          </div>
        </div>

        {/* 同步队列摘要与存储管理入口 */}
        <div className="flex min-w-0 flex-col justify-between gap-1.5 px-3.5 py-2.5 sm:flex-row sm:items-center sm:gap-2.5">
          <div className="min-w-0 space-y-0.5">
            <div className="flex flex-wrap items-center gap-1.5">
              <p className="text-[11.5px] text-[var(--muted-foreground)]">
                副本同步队列
              </p>
              {syncBadgeSummary && (
                <Badge variant={syncBadgeSummary.variant}>
                  {syncBadgeSummary.label}
                </Badge>
              )}
            </div>
            <p className="truncate text-[11.5px] text-[var(--subtle-foreground)] num-tabular">
              {syncSummaryError
                ? '同步摘要暂不可用'
                : syncStatusSummary
                  ? `待补传 ${syncStatusSummary.pending} · 失败 ${syncStatusSummary.failed} · 停用 ${syncStatusSummary.pausedNodeDisabled}`
                  : '查看多副本同步与核验'}
            </p>
          </div>
          <Button
            variant="outline"
            size="sm"
            onClick={() => setStorageModalOpen(true)}
            className="h-7 shrink-0 self-start px-2.5 text-[12px] sm:h-8 sm:self-center"
          >
            <Database className="size-3.5" aria-hidden="true" />
            <span>存储管理</span>
          </Button>
        </div>
      </section>

      {/* 2. DawmUI 筛选工具栏（零原生 <select> 与 <input type="date">；桌面单行弹性搜索，移动折叠底部 Sheet） */}
      <section
        aria-label="图库筛选工具栏"
        className="dk-toolbar-box rounded-xl border border-[var(--border)] bg-[var(--card)] px-3 py-2 shadow-[var(--shadow-sm)]"
      >
        {isMobile ? (
          <div className="flex items-center gap-2">
            <div className="relative min-w-0 flex-1">
              <Search
                className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                aria-hidden="true"
              />
              <Input
                value={searchInput}
                aria-label="搜索图库"
                placeholder="搜索文件名、路径、标签…"
                className="h-8 pl-8 pr-7 text-[13px]"
                onCompositionStart={() => {
                  isComposingRef.current = true
                }}
                onCompositionEnd={(event) => {
                  isComposingRef.current = false
                  const nextVal = event.currentTarget.value
                  setMemoryFilters((prev) => ({ ...prev, searchInput: nextVal }))
                  scheduleDebouncedSearch(nextVal)
                }}
                onChange={(event) => {
                  const nextVal = event.target.value
                  setMemoryFilters((prev) => ({ ...prev, searchInput: nextVal }))
                  if (!isComposingRef.current) {
                    scheduleDebouncedSearch(nextVal)
                  }
                }}
                onKeyDown={(event) => {
                  if (
                    event.key === 'Enter' &&
                    !isComposingRef.current &&
                    !event.nativeEvent.isComposing
                  ) {
                    event.preventDefault()
                    commitSearchImmediately(searchInput)
                  }
                }}
              />
              {searchInput.length > 0 && (
                <button
                  type="button"
                  aria-label="清空图库搜索"
                  onClick={() => commitSearchImmediately('')}
                  className="absolute right-1 top-1/2 inline-flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                >
                  <X className="size-3.5" aria-hidden="true" />
                </button>
              )}
            </div>

            <Button
              variant={activeSheetFilterCount > 0 ? 'subtle' : 'secondary'}
              size="sm"
              onClick={() => setMobileFilterSheetOpen(true)}
              aria-label={
                activeSheetFilterCount > 0
                  ? `筛选（已选 ${activeSheetFilterCount} 项）`
                  : '筛选'
              }
              className="h-8 shrink-0 px-2.5 text-[12.5px]"
            >
              <SlidersHorizontal className="size-3.5" aria-hidden="true" />
              <span>筛选</span>
              {activeSheetFilterCount > 0 && (
                <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-[var(--primary-solid)] px-1 text-[11px] font-semibold text-[var(--primary-solid-foreground)] num-tabular">
                  {activeSheetFilterCount}
                </span>
              )}
            </Button>

            <RefreshButton
              label="刷新图库"
              onRefresh={handleManualRefresh}
            />
          </div>
        ) : (
          <div className="flex flex-wrap items-center gap-2">
            {/* UTC+8 自然日区间选择器（URL 白名单 start_date / end_date） */}
            <CalendarDateRangePicker
              startDate={startDate}
              endDate={endDate}
              onChange={handleDateRangeChange}
              placeholder="全部时间"
              ariaLabel="日期范围"
              className="shrink-0"
            />

            {/* 内存关键词弹性搜索 */}
            <div className="relative w-[216px] min-w-0 transition-[width] duration-200 ease-out focus-within:w-[276px]">
              <Search
                className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--muted-foreground)]"
                aria-hidden="true"
              />
              <Input
                value={searchInput}
                aria-label="搜索图库"
                placeholder="搜索文件名、路径、标签…"
                className="h-8 pl-8 pr-7 text-[13px]"
                onCompositionStart={() => {
                  isComposingRef.current = true
                }}
                onCompositionEnd={(event) => {
                  isComposingRef.current = false
                  const nextVal = event.currentTarget.value
                  setMemoryFilters((prev) => ({ ...prev, searchInput: nextVal }))
                  scheduleDebouncedSearch(nextVal)
                }}
                onChange={(event) => {
                  const nextVal = event.target.value
                  setMemoryFilters((prev) => ({ ...prev, searchInput: nextVal }))
                  if (!isComposingRef.current) {
                    scheduleDebouncedSearch(nextVal)
                  }
                }}
                onKeyDown={(event) => {
                  if (
                    event.key === 'Enter' &&
                    !isComposingRef.current &&
                    !event.nativeEvent.isComposing
                  ) {
                    event.preventDefault()
                    commitSearchImmediately(searchInput)
                  }
                }}
              />
              {searchInput.length > 0 && (
                <button
                  type="button"
                  aria-label="清空图库搜索"
                  onClick={() => commitSearchImmediately('')}
                  className="absolute right-1 top-1/2 inline-flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded-md text-[var(--muted-foreground)] hover:bg-[var(--hover)] hover:text-[var(--foreground)]"
                >
                  <X className="size-3.5" aria-hidden="true" />
                </button>
              )}
            </div>

            {/* 渠道筛选（Radix Select） */}
            <Select
              value={channel}
              onValueChange={(value) =>
                handleChannelChange(value as F4ChannelFilter)
              }
            >
              <SelectTrigger
                aria-label="按渠道筛选图库"
                className="h-8 w-[112px] shrink-0 px-2.5 text-[12.5px]"
              >
                <SelectValue placeholder="全部渠道" />
              </SelectTrigger>
              <SelectContent>
                {GALLERY_MEDIA_CHANNELS.map((opt) => (
                  <SelectItem key={opt.value} value={opt.value}>
                    {opt.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>

            {/* 标签筛选（DawmUI SearchableSelect，>= 8 个业务标签自动开启内置搜索，即时生效仅内存） */}
            <SearchableSelect
              value={tagFilter}
              onValueChange={handleTagFilterChange}
              options={tagSearchableOptions}
              allOption={{ value: 'all', label: '全部标签' }}
              placeholder="全部标签"
              searchPlaceholder="搜索标签…"
              emptyText="无匹配标签"
              ariaLabel="按标签筛选图库"
              searchThreshold={8}
              className="w-[132px] shrink-0"
            />

            {/* 固定 32px 槽位：按需显示清除全部筛选（FunnelX） */}
            <div className="size-8 shrink-0">
              {hasActiveFilters && (
                <Tooltip>
                  <TooltipTrigger asChild>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label="清除全部筛选"
                      onClick={handleClearFilters}
                      className="size-8 shrink-0 text-[var(--primary-text)] hover:bg-[var(--primary-soft)] hover:text-[var(--primary-text)]"
                    >
                      <FunnelX className="size-4" aria-hidden="true" />
                    </Button>
                  </TooltipTrigger>
                  <TooltipContent side="bottom">清除全部筛选</TooltipContent>
                </Tooltip>
              )}
            </div>

            <div className="ml-auto flex shrink-0 items-center gap-1.5">
              <RefreshButton
                label="刷新图库"
                onRefresh={handleManualRefresh}
              />
            </div>
          </div>
        )}

        {/* 独立副读降级提示（绝不清空主图库） */}
        {(tagsError || maintenanceMode) && (
          <div className="mt-2 flex flex-wrap items-center gap-2 border-t border-[var(--border)] pt-2 text-[12px]">
            {maintenanceMode && (
              <span
                role="alert"
                className="inline-flex items-center gap-1.5 text-[var(--status-abnormal)]"
              >
                <ShieldAlert className="size-3.5 shrink-0" aria-hidden="true" />
                <span>
                  系统当前处于 503 维护模式，已禁止标签与补传写操作，恢复后请手动刷新。
                </span>
              </span>
            )}
            {tagsError && (
              <span
                role="status"
                className="inline-flex items-center gap-1 text-[var(--status-limited)]"
              >
                <AlertTriangle className="size-3.5 shrink-0" aria-hidden="true" />
                <span>标签候选读取降级：{tagsError}</span>
              </span>
            )}
          </div>
        )}
      </section>

      {/* 3. 跨页精确定位聚焦区（gallery_task handoff 消费端，独立于普通图库翻页与筛选） */}
      {focusTarget && (
        <section
          aria-label="已定位图片任务产物"
          className="space-y-3 rounded-xl border-2 border-[var(--primary-soft-border)] bg-[var(--card)] p-4 shadow-[var(--shadow-sm)]"
        >
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div className="min-w-0 space-y-1.5">
              <div className="flex flex-wrap items-center gap-2">
                <Badge variant="primary">已定位图片任务产物</Badge>
                <code className="font-mono-tech text-[12.5px] font-semibold text-[var(--foreground)]">
                  {focusTarget.taskId}
                </code>
                {focusedTaskDetail?.item.channelId && (
                  <Badge variant="neutral">
                    {formatGalleryChannelName(focusedTaskDetail.item.channelId)}
                    {focusedTaskDetail.item.lineId
                      ? ` / ${focusedTaskDetail.item.lineId}`
                      : ''}
                  </Badge>
                )}
                {focusedTaskDetail?.item.model && (
                  <Badge variant="neutral">
                    {focusedTaskDetail.item.model}
                  </Badge>
                )}
              </div>

              {focusedTaskDetail && (
                <div className="flex flex-wrap items-center gap-2 text-[12px]">
                  <Badge
                    variant={
                      getTaskGenerationBadge(
                        focusedTaskDetail.item.generationState ||
                          focusedTaskDetail.item.status,
                      ).variant
                    }
                  >
                    生成：
                    {
                      getTaskGenerationBadge(
                        focusedTaskDetail.item.generationState ||
                          focusedTaskDetail.item.status,
                      ).label
                    }
                  </Badge>
                  <Badge
                    variant={
                      getTaskSettlementBadge(focusedTaskDetail.settlement.state)
                        .variant
                    }
                  >
                    计量：
                    {
                      getTaskSettlementBadge(focusedTaskDetail.settlement.state)
                        .label
                    }
                  </Badge>
                  <span className="text-[var(--muted-foreground)] num-tabular">
                    共 {focusedTaskDetail.artifacts.length} 张关联产物（独立于下方图库分页与筛选）
                  </span>
                </div>
              )}
            </div>

            <div className="flex shrink-0 flex-wrap items-center gap-2">
              {onOpenTaskInPending &&
                focusedTaskDetail?.item.status === 'pending_verification' && (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() =>
                      onOpenTaskInPending(focusedTaskDetail.item.taskId)
                    }
                  >
                    <ExternalLink className="size-3.5" aria-hidden="true" />
                    <span>前往待核验</span>
                  </Button>
                )}
              <Button
                variant="outline"
                size="sm"
                disabled={focusedTaskLoading}
                onClick={handleRefreshFocusedTask}
              >
                {focusedTaskLoading ? (
                  <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                ) : (
                  <RotateCcw className="size-3.5" aria-hidden="true" />
                )}
                <span>刷新任务产物</span>
              </Button>
              <Button variant="primary" size="sm" onClick={handleClearFocus}>
                清除定位
              </Button>
            </div>
          </div>

          {focusedTaskLoading && !focusedTaskDetail && (
            <div className="flex items-center gap-2 rounded-lg border border-dashed border-[var(--border)] px-3.5 py-4 text-[12.5px] text-[var(--muted-foreground)]">
              <Loader2 className="size-4 animate-spin" aria-hidden="true" />
              <span>正在按任务号精确读取图片产物与逐图副本状态…</span>
            </div>
          )}

          {focusedTaskError && (
            <div
              role="alert"
              className="flex items-start gap-2 rounded-lg border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/65 px-3.5 py-3 text-[12.5px] text-[var(--foreground)]"
            >
              <AlertTriangle
                className="mt-0.5 size-4 shrink-0 text-[var(--status-abnormal)]"
                aria-hidden="true"
              />
              <span>{focusedTaskError}</span>
            </div>
          )}

          {focusedPreviewNotice && (
            <div
              role="status"
              className="flex items-start gap-2 rounded-lg border border-[var(--status-limited-border)] bg-[var(--status-limited-bg)]/55 px-3.5 py-2.5 text-[12px] text-[var(--foreground)]"
            >
              <AlertTriangle
                className="mt-0.5 size-4 shrink-0 text-[var(--status-limited)]"
                aria-hidden="true"
              />
              <span>{focusedPreviewNotice}</span>
            </div>
          )}

          {focusedTaskDetail && focusedTaskDetail.artifacts.length === 0 && (
            <p className="rounded-lg border border-dashed border-[var(--border)] px-3.5 py-4 text-center text-[12.5px] text-[var(--muted-foreground)]">
              该任务暂无可见图片产物记录。
            </p>
          )}

          {focusedTaskDetail && focusedTaskDetail.artifacts.length > 0 && (
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
              {focusedTaskDetail.artifacts.map((art) => {
                const replica = resolveReplicaState(art)
                const cleanRel = art.rel.trim()
                const safeOrigUrl = resolveSafeOriginalMediaUrl(
                  art.url,
                  cleanRel,
                )
                const thumbInfo = resolveSafeThumbnailMediaUrl(
                  art.thumbnailUrl,
                  art.url,
                  cleanRel,
                )
                const isTargetHighlighted =
                  focusTarget.imageIndex !== null &&
                  art.imageIndex === focusTarget.imageIndex
                const canPreview =
                  art.readable &&
                  !replica.isUnavailable &&
                  !replica.isNodeDisabled &&
                  safeOrigUrl.length > 0
                const matchedFullItem = cleanRel
                  ? (galleryItems.find((g) => g.rel === cleanRel) ?? null)
                  : null
                const artifactKey = `focus-${focusedTaskDetail.item.taskId}-${art.imageIndex}`

                return (
                  <article
                    key={artifactKey}
                    className={cn(
                      'flex min-w-0 flex-col overflow-hidden rounded-xl border bg-[var(--canvas)]/60',
                      isTargetHighlighted
                        ? 'border-[var(--primary)] ring-2 ring-[var(--primary-soft)]'
                        : 'border-[var(--border)]',
                    )}
                  >
                    <button
                      type="button"
                      disabled={!canPreview}
                      aria-label={`预览定位任务产物 #${art.imageIndex + 1}`}
                      onClick={() => {
                        if (!canPreview) return
                        setLightboxSelection({
                          source: 'focused',
                          taskId: focusedTaskDetail.item.taskId,
                          imageIndex: art.imageIndex,
                        })
                      }}
                      className="relative aspect-[4/3] w-full overflow-hidden text-left disabled:cursor-not-allowed cursor-pointer"
                    >
                      <PrivateMediaImage
                        src={thumbInfo.src}
                        fallbackLogicalPath={thumbInfo.fallbackLogicalPath || null}
                        kind="thumbnail"
                        lazy={false}
                        disabled={
                          !canPreview ||
                          (!thumbInfo.src && !thumbInfo.fallbackLogicalPath)
                        }
                        disabledLabel={
                          replica.isNodeDisabled
                            ? '节点已停用'
                            : !art.readable
                              ? '产物不可读'
                              : !safeOrigUrl
                                ? '无合法私图地址'
                                : !thumbInfo.src && !thumbInfo.fallbackLogicalPath
                                  ? '无合法缩略图地址'
                                  : '副本不可用'
                        }
                        alt={`任务 ${focusedTaskDetail.item.taskId} 产物 #${art.imageIndex + 1}`}
                        className="h-full w-full"
                        imgClassName="object-cover"
                      />
                      <div className="pointer-events-none absolute top-2 left-2 flex flex-wrap gap-1">
                        <Badge
                          variant={replicaToneToBadgeVariant(replica.tone)}
                          title={replica.tooltip}
                        >
                          {replica.label}
                        </Badge>
                      </div>
                    </button>

                    <div className="flex flex-1 flex-col justify-between gap-2 p-2.5 text-[12px]">
                      <div className="space-y-1">
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-semibold num-tabular text-[var(--foreground)]">
                            图 #{art.imageIndex + 1}（index={art.imageIndex}）
                          </span>
                          {!art.readable && (
                            <Badge variant="abnormal">不可读</Badge>
                          )}
                        </div>
                        <p
                          className={cn(
                            'truncate text-[11px] text-[var(--muted-foreground)]',
                            cleanRel && 'font-mono-tech',
                          )}
                        >
                          {cleanRel || '无 rel（仅只读展示）'}
                        </p>
                        <p className="text-[11px] text-[var(--subtle-foreground)] num-tabular">
                          {art.width && art.height
                            ? `${art.width}×${art.height}`
                            : '尺寸未知'}
                          {art.size !== null ? ` · ${formatGalleryBytes(art.size)}` : ''}
                          {art.webdavNodeId ? ` · 节点 ${art.webdavNodeId}` : ''}
                        </p>
                      </div>

                      <div className="flex flex-wrap items-center gap-1.5 border-t border-[var(--border)] pt-2">
                        <Button
                          variant="outline"
                          size="sm"
                          disabled={!canPreview}
                          onClick={() =>
                            setLightboxSelection({
                              source: 'focused',
                              taskId: focusedTaskDetail.item.taskId,
                              imageIndex: art.imageIndex,
                            })
                          }
                          className="h-7 px-2 text-[11.5px]"
                        >
                          <Eye className="size-3" aria-hidden="true" />
                          <span>预览</span>
                        </Button>
                        <Button
                          variant="outline"
                          size="sm"
                          disabled={
                            !canPreview || downloadingKey === artifactKey
                          }
                          onClick={() =>
                            void handleDownloadItem({
                              key: artifactKey,
                              rawUrl: art.url,
                              rel: cleanRel,
                              filename:
                                cleanRel.split('/').pop() ||
                                `${focusedTaskDetail.item.taskId}-${art.imageIndex + 1}.png`,
                            })
                          }
                          className="h-7 px-2 text-[11.5px]"
                        >
                          <Download className="size-3" aria-hidden="true" />
                          <span>下载</span>
                        </Button>
                        {matchedFullItem && (
                          <Button
                            variant="outline"
                            size="sm"
                            disabled={isRefreshError}
                            title={
                              isRefreshError
                                ? '当前页刷新失败，快照已陈旧，已锁定标签编辑，请刷新图库恢复'
                                : undefined
                            }
                            onClick={() => {
                              if (!isRefreshError) {
                                setTagEditorTarget({
                                  item: matchedFullItem,
                                  scopeKey,
                                })
                              }
                            }}
                            className="h-7 px-2 text-[11.5px]"
                          >
                            <Tag className="size-3" aria-hidden="true" />
                            <span>标签</span>
                          </Button>
                        )}
                        {replica.canRetry && (
                          <Button
                            variant="outline"
                            size="sm"
                            disabled={
                              !cleanRel ||
                              !canRetrySync ||
                              Boolean(retryingRelMap[cleanRel]) ||
                              maintenanceMode ||
                              isRefreshError
                            }
                            title={
                              !cleanRel
                                ? '缺少相对路径 rel，禁止补传重试'
                                : isRefreshError
                                  ? '当前页刷新失败，快照已陈旧，已锁定补传重试，请刷新图库恢复'
                                  : undefined
                            }
                            onClick={() => {
                              if (cleanRel && !isRefreshError) {
                                void handleRetrySingleRel(cleanRel)
                              }
                            }}
                            className="h-7 px-2 text-[11.5px]"
                          >
                            <RotateCcw className="size-3" aria-hidden="true" />
                            <span>重试补传</span>
                          </Button>
                        )}
                      </div>
                    </div>
                  </article>
                )
              })}
            </div>
          )}
        </section>
      )}

      {/* 同范围刷新错误横幅（保留旧页不清空，并锁定依赖旧页快照的标签编辑与补传重试） */}
      {isRefreshError && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--status-abnormal-bg)]/60 px-3.5 py-2.5 text-[12.5px] text-[var(--foreground)]"
        >
          <div className="flex min-w-0 items-center gap-2">
            <AlertTriangle
              className="size-4 shrink-0 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <span>
              刷新图库失败：{galleryError}（已保留当前页数据，已锁定标签编辑与单图补传重试，请重试加载恢复后再操作）
            </span>
          </div>
          <Button
            variant="outline"
            size="sm"
            onClick={() => void loadGalleryList()}
          >
            重试加载
          </Button>
        </div>
      )}

      {/* 4. 主图库主体（图片网格为主，局部延迟骨架 / 错误 / 空态 / 卡片网格 + 唯一分页） */}
      <section aria-label="图库图片列表" className="min-w-0 space-y-4">
        {showSkeleton ? (
          <div
            aria-label="正在加载图库骨架"
            className="grid grid-cols-1 gap-3.5 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4"
          >
            {Array.from({ length: 8 }, (_, idx) => (
              <div
                key={idx}
                className="overflow-hidden rounded-xl border border-[var(--border)] bg-[var(--card)]"
              >
                <div className="console-skeleton aspect-[4/3] w-full" />
                <div className="space-y-2 p-3">
                  <div className="console-skeleton h-4 w-3/4 rounded" />
                  <div className="console-skeleton h-3 w-1/2 rounded" />
                  <div className="console-skeleton h-7 w-full rounded-md" />
                </div>
              </div>
            ))}
          </div>
        ) : galleryError && !galleryData ? (
          <div
            role="alert"
            className="flex flex-col items-center justify-center gap-3 rounded-xl border border-[var(--status-abnormal-border)] bg-[var(--card)] px-4 py-12 text-center"
          >
            <AlertTriangle
              className="size-8 text-[var(--status-abnormal)]"
              aria-hidden="true"
            />
            <div className="space-y-1">
              <p className="text-[14px] font-semibold text-[var(--foreground)]">
                加载图库失败
              </p>
              <p className="max-w-md text-[12.5px] text-[var(--muted-foreground)]">
                {galleryError}
              </p>
            </div>
            <Button
              variant="outline"
              size="sm"
              onClick={() => void loadGalleryList()}
            >
              重新加载
            </Button>
          </div>
        ) : galleryData && galleryItems.length === 0 ? (
          <div className="flex min-h-[240px] flex-col items-center justify-center gap-3 px-4 py-14 text-center">
            <Inbox
              className="size-9 text-[var(--muted-foreground)]/60"
              aria-hidden="true"
            />
            <div className="space-y-1">
              <p className="text-[14px] font-semibold text-[var(--foreground)]">
                暂无匹配的图片记录
              </p>
              <p className="text-[12.5px] text-[var(--muted-foreground)]">
                {hasActiveFilters
                  ? '当前筛选条件下没有命中图片，可调整渠道、日期、标签或关键词后再试。'
                  : '图库中尚未保存可见图片记录。'}
              </p>
            </div>
            {hasActiveFilters && (
              <Button variant="outline" size="sm" onClick={handleClearFilters}>
                清除筛选条件
              </Button>
            )}
          </div>
        ) : galleryItems.length > 0 ? (
          <>
            <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
              {galleryItems.map((item, idx) => {
                const replica = resolveReplicaState(item)
                const cleanRel = item.rel.trim()
                const cardKey = cleanRel || item.path || `gallery-item-${idx}`
                const safeOriginalUrl = resolveSafeOriginalMediaUrl(
                  item.url,
                  cleanRel,
                )
                const thumbInfo = resolveSafeThumbnailMediaUrl(
                  item.thumbnailUrl,
                  item.url,
                  cleanRel,
                )
                const thumbDisabled =
                  replica.isUnavailable ||
                  replica.isNodeDisabled ||
                  (!thumbInfo.src && !thumbInfo.fallbackLogicalPath)
                const canPreview =
                  !replica.isUnavailable &&
                  !replica.isNodeDisabled &&
                  safeOriginalUrl.length > 0
                const channelName = formatGalleryChannelName(item.channelId)
                const isRetrying = Boolean(cleanRel && retryingRelMap[cleanRel])
                const isCopied = copiedKey === cardKey
                const isDownloading = downloadingKey === cardKey
                const visibleTags = item.tags.slice(0, 4)
                const extraTagCount = Math.max(
                  0,
                  item.tags.length - visibleTags.length,
                )

                return (
                  <article
                    key={cardKey}
                    className="group/card flex min-w-0 flex-col overflow-hidden rounded-xl border border-[var(--border)] bg-[var(--card)] shadow-[var(--shadow-sm)] transition-colors hover:border-[var(--border-strong)]"
                  >
                    {/* 图片主体视窗 */}
                    <button
                      type="button"
                      disabled={!canPreview}
                      aria-label={`预览图片 ${item.name || item.rel}`}
                      onClick={() => {
                        if (!canPreview) return
                        setLightboxSelection({
                          source: 'gallery',
                          rel: item.rel,
                        })
                      }}
                      className="relative aspect-[4/3] w-full overflow-hidden bg-[var(--canvas)] text-left disabled:cursor-not-allowed cursor-pointer"
                    >
                      <PrivateMediaImage
                        src={thumbInfo.src}
                        fallbackLogicalPath={
                          thumbInfo.fallbackLogicalPath || null
                        }
                        kind="thumbnail"
                        lazy={true}
                        disabled={thumbDisabled}
                        disabledLabel={
                          replica.isNodeDisabled
                            ? '节点已停用'
                            : replica.isUnavailable
                              ? '副本不可用'
                              : '无合法缩略图地址'
                        }
                        alt={item.name || item.rel}
                        className="h-full w-full"
                        imgClassName="object-cover transition-transform duration-200 group-hover/card:scale-[1.02]"
                      />

                      {/* 副本状态角标 */}
                      <div className="pointer-events-none absolute top-2 left-2 flex max-w-[calc(100%-16px)] flex-wrap gap-1">
                        <Badge
                          variant={replicaToneToBadgeVariant(replica.tone)}
                          title={replica.tooltip}
                          className="shadow-[var(--shadow-sm)] backdrop-blur-xs"
                        >
                          {replica.label}
                        </Badge>
                      </div>

                      {channelName && (
                        <div className="pointer-events-none absolute top-2 right-2">
                          <Badge
                            variant="neutral"
                            className="bg-[var(--card)]/90 text-[var(--foreground)] shadow-[var(--shadow-sm)] backdrop-blur-xs"
                          >
                            {channelName}
                          </Badge>
                        </div>
                      )}
                    </button>

                    {/* 元信息与标签 */}
                    <div className="flex flex-1 flex-col justify-between gap-2.5 p-3">
                      <div className="min-w-0 space-y-1.5">
                        <p
                          className="truncate text-[13px] font-semibold text-[var(--foreground)]"
                          title={item.name || item.rel}
                        >
                          {item.name || item.filename || item.rel}
                        </p>

                        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11.5px] text-[var(--muted-foreground)] num-tabular">
                          {item.model && (
                            <span className="font-mono-tech max-w-[140px] truncate">
                              {item.model}
                            </span>
                          )}
                          {item.width && item.height && (
                            <span>
                              {item.width}×{item.height}
                            </span>
                          )}
                          <span>{formatGalleryBytes(item.size)}</span>
                          <span>
                            {item.date ||
                              formatUtc8DateTime(item.createdAt).slice(0, 10)}
                          </span>
                        </div>

                        {item.expiresInSeconds !== null && (
                          <p className="text-[11px] text-[var(--subtle-foreground)] num-tabular">
                            本地剩余：{formatReplicaDuration(item.expiresInSeconds)}
                          </p>
                        )}

                        {replica.state === 'sync_failed' && (
                          <p
                            className="line-clamp-2 break-words rounded-md bg-[var(--status-abnormal-bg)]/55 px-2 py-1 text-[11px] text-[var(--status-abnormal)]"
                            title={replica.tooltip}
                          >
                            补传失败（不影响已生成结果）：
                            {replica.sanitizedError || '请点击重试补传或前往存储管理核查'}
                          </p>
                        )}

                        {visibleTags.length > 0 && (
                          <div className="flex flex-wrap items-center gap-1 pt-0.5">
                            {visibleTags.map((tag) => (
                              <button
                                key={tag}
                                type="button"
                                onClick={() => handleTagFilterChange(tag)}
                                className={cn(
                                  'inline-flex h-5 max-w-[120px] items-center truncate rounded px-1.5 text-[11px] transition-colors cursor-pointer',
                                  tagFilter === tag
                                    ? 'bg-[var(--primary-soft)] font-medium text-[var(--primary-text)]'
                                    : 'bg-[var(--elevated)] text-[var(--muted-foreground)] hover:text-[var(--foreground)]',
                                )}
                              >
                                {tag}
                              </button>
                            ))}
                            {extraTagCount > 0 && (
                              <span className="text-[11px] text-[var(--subtle-foreground)] num-tabular">
                                +{extraTagCount}
                              </span>
                            )}
                          </div>
                        )}
                      </div>

                      {/* 卡片操作条 */}
                      <div className="flex flex-wrap items-center gap-1 border-t border-[var(--border)] pt-2">
                        <Button
                          variant="ghost"
                          size="sm"
                          disabled={!canPreview}
                          aria-label={`打开灯箱预览 ${item.name || item.rel}`}
                          onClick={() =>
                            setLightboxSelection({
                              source: 'gallery',
                              rel: item.rel,
                            })
                          }
                          className="h-7 px-2 text-[11.5px]"
                        >
                          <Eye className="size-3.5" aria-hidden="true" />
                          <span>预览</span>
                        </Button>

                        <Button
                          variant="ghost"
                          size="sm"
                          disabled={!cleanRel || isRefreshError}
                          aria-label={`编辑标签 ${item.name || item.rel}`}
                          title={
                            !cleanRel
                              ? '缺少相对路径 rel，禁止编辑标签'
                              : isRefreshError
                                ? '当前页刷新失败，快照已陈旧，已锁定标签编辑，请刷新图库恢复'
                                : undefined
                          }
                          onClick={() => {
                            if (cleanRel && !isRefreshError) {
                              setTagEditorTarget({ item, scopeKey })
                            }
                          }}
                          className="h-7 px-2 text-[11.5px]"
                        >
                          <Tag className="size-3.5" aria-hidden="true" />
                          <span>标签</span>
                        </Button>

                        <Button
                          variant="ghost"
                          size="icon-sm"
                          disabled={!safeOriginalUrl}
                          aria-label={`复制私有链接 ${item.name || item.rel}`}
                          title="复制同源私有链接"
                          onClick={() =>
                            void handleCopyItemLink(cardKey, item.url, cleanRel)
                          }
                          className="size-7"
                        >
                          {isCopied ? (
                            <Check
                              className="size-3.5 text-[var(--status-normal)]"
                              aria-hidden="true"
                            />
                          ) : (
                            <Copy className="size-3.5" aria-hidden="true" />
                          )}
                        </Button>

                        <Button
                          variant="ghost"
                          size="icon-sm"
                          disabled={!canPreview || isDownloading}
                          aria-label={`下载原图 ${item.name || item.rel}`}
                          title="下载同源原图"
                          onClick={() =>
                            void handleDownloadItem({
                              key: cardKey,
                              rawUrl: item.url,
                              rel: cleanRel,
                              filename: item.filename || item.name || 'image.png',
                            })
                          }
                          className="size-7"
                        >
                          {isDownloading ? (
                            <Loader2
                              className="size-3.5 animate-spin"
                              aria-hidden="true"
                            />
                          ) : (
                            <Download className="size-3.5" aria-hidden="true" />
                          )}
                        </Button>

                        {replica.canRetry && (
                          <Button
                            variant="outline"
                            size="sm"
                            disabled={
                              !cleanRel ||
                              !canRetrySync ||
                              isRetrying ||
                              maintenanceMode ||
                              isRefreshError
                            }
                            title={
                              !cleanRel
                                ? '缺少相对路径 rel，禁止单图补传重试'
                                : !canRetrySync
                                  ? '当前数据源不支持重试补传'
                                  : isRefreshError
                                    ? '当前页刷新失败，快照已陈旧，已锁定单图补传重试，请刷新图库恢复'
                                    : undefined
                            }
                            onClick={() => {
                              if (cleanRel && !isRefreshError) {
                                void handleRetrySingleRel(cleanRel)
                              }
                            }}
                            className="ml-auto h-7 px-2 text-[11.5px]"
                          >
                            {isRetrying ? (
                              <Loader2
                                className="size-3 animate-spin"
                                aria-hidden="true"
                              />
                            ) : (
                              <RotateCcw className="size-3" aria-hidden="true" />
                            )}
                            <span>{isRetrying ? '提交中…' : '重试补传'}</span>
                          </Button>
                        )}
                      </div>
                    </div>
                  </article>
                )
              })}
            </div>

            <DataTablePagination
              page={serverPage}
              pageSize={pageSize}
              total={filteredTotal}
              itemCount={galleryItems.length}
              pageSizes={ALLOWED_GALLERY_PAGE_SIZES}
              disabled={galleryLoading}
              summaryText={paginationSummaryText}
              ariaLabel="图库分页"
              navAriaLabel="图库分页导航"
              onPageChange={handlePageChange}
              onPageSizeChange={handlePageSizeChange}
            />
          </>
        ) : null}
      </section>

      {/* 受控原图灯箱 */}
      <GalleryLightboxModal
        open={resolvedLightbox.media !== null}
        item={resolvedLightbox.media}
        positionLabel={resolvedLightbox.positionLabel}
        hasPrev={resolvedLightbox.hasPrev}
        hasNext={resolvedLightbox.hasNext}
        childModalOpen={activeTagEditorItem !== null}
        maintenanceMode={maintenanceMode}
        refreshLocked={isRefreshError}
        isRetrying={Boolean(
          resolvedLightbox.media?.hasRealRel &&
            retryingRelMap[resolvedLightbox.media.rel],
        )}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) setLightboxSelection(null)
        }}
        onPrev={resolvedLightbox.onPrev}
        onNext={resolvedLightbox.onNext}
        onEditTags={(fullItem) => {
          if (!isRefreshError) {
            setTagEditorTarget({ item: fullItem, scopeKey })
          }
        }}
        onRetrySync={(rel) => void handleRetrySingleRel(rel)}
        onOpenTaskInPending={
          lightboxSelection?.source === 'focused' &&
          focusedTaskDetail?.item.status === 'pending_verification' &&
          focusedTaskDetail.item.taskId === lightboxSelection.taskId
            ? onOpenTaskInPending
            : undefined
        }
      />

      {/* 单图标签编辑弹窗（无全局删标签入口） */}
      <GalleryTagEditorModal
        open={activeTagEditorItem !== null}
        item={activeTagEditorItem}
        allTags={allTags}
        maintenanceMode={maintenanceMode}
        refreshLocked={isRefreshError}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) setTagEditorTarget(null)
        }}
        onSaved={handleTagSaved}
        onMaintenanceDetected={() => setMaintenanceMode(true)}
      />

      {/* 移动端底部筛选 Sheet */}
      <Dialog
        open={isMobile && mobileFilterSheetOpen}
        onOpenChange={setMobileFilterSheetOpen}
      >
        <DialogContent side="bottom" className="p-0">
          <div className="border-b border-[var(--border)] px-5 py-3.5 pr-12">
            <DialogTitle>筛选图库</DialogTitle>
            <DialogDescription className="mt-0.5">
              按 UTC+8 日期范围、渠道或标签筛选当前图库列表。
            </DialogDescription>
          </div>

          <div className="console-scroll flex-1 space-y-4 overflow-y-auto px-5 py-4">
            <div className="space-y-1.5">
              <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                日期范围（UTC+8）
              </span>
              <CalendarDateRangePicker
                startDate={startDate}
                endDate={endDate}
                onChange={handleDateRangeChange}
                placeholder="全部时间"
                ariaLabel="日期范围"
                className="h-9 w-full justify-between"
              />
            </div>

            <div className="space-y-1.5">
              <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                渠道
              </span>
              <Select
                value={channel}
                onValueChange={(value) =>
                  handleChannelChange(value as F4ChannelFilter)
                }
              >
                <SelectTrigger
                  aria-label="按渠道筛选图库"
                  className="h-9 w-full px-3 text-[13px]"
                >
                  <SelectValue placeholder="全部渠道" />
                </SelectTrigger>
                <SelectContent>
                  {GALLERY_MEDIA_CHANNELS.map((opt) => (
                    <SelectItem key={opt.value} value={opt.value}>
                      {opt.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <div className="space-y-1.5">
              <span className="block text-[12px] font-medium text-[var(--muted-foreground)]">
                标签
              </span>
              <SearchableSelect
                value={tagFilter}
                onValueChange={handleTagFilterChange}
                options={tagSearchableOptions}
                allOption={{ value: 'all', label: '全部标签' }}
                placeholder="全部标签"
                searchPlaceholder="搜索标签…"
                emptyText="无匹配标签"
                ariaLabel="按标签筛选图库"
                searchThreshold={8}
                className="h-9 w-full"
              />
            </div>
          </div>

          <div className="flex items-center justify-between gap-2 border-t border-[var(--border)] px-5 py-3">
            <Button
              variant="ghost"
              size="sm"
              disabled={activeSheetFilterCount === 0}
              onClick={handleResetSheetFilters}
            >
              重置
            </Button>
            <Button
              variant="primary"
              size="sm"
              onClick={() => setMobileFilterSheetOpen(false)}
            >
              完成
            </Button>
          </div>
        </DialogContent>
      </Dialog>

      {/* 多副本存储与同步运维弹层 */}
      <GalleryStorageModal
        open={storageModalOpen}
        onOpenChange={setStorageModalOpen}
        storageSummary={storageSummary}
        filteredTotal={filteredTotal}
        filteredTotalSize={filteredTotalSize}
        onStorageSummaryUpdated={setStorageSummary}
        onSyncStatusUpdated={setSyncStatusSummary}
        onGalleryChanged={async () => {
          await loadGalleryList()
        }}
        onMaintenanceDetected={() => setMaintenanceMode(true)}
      />
    </div>
  )
}

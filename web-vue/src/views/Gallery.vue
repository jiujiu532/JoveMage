<template>
  <div class="gallery-page">
    <PagePanel class="gallery-hero">
      <PanelHeader title="图片管理">
        <template #actions>
          <Button size="sm" variant="outline" :disabled="isLoading" @click="openStorageModal">
            <span>存储管理</span>
            <span
              v-if="syncBadgeSummary"
              class="ml-1.5 rounded-sm px-1.5 py-0.5 text-[10px] font-semibold"
              :class="syncBadgeSummary.tone === 'danger'
                ? 'bg-rose-500/15 text-rose-600 dark:text-rose-300'
                : syncBadgeSummary.tone === 'warning'
                  ? 'bg-amber-500/15 text-amber-700 dark:text-amber-300'
                  : 'bg-sky-500/15 text-sky-700 dark:text-sky-300'"
            >
              {{ syncBadgeSummary.label }}
            </span>
          </Button>
          <Button size="sm" variant="outline" :disabled="isLoading" @click="refreshAll">
            {{ isLoading ? '刷新中...' : '刷新' }}
          </Button>
        </template>
      </PanelHeader>
      <MetricStrip
        :items="galleryMetricItems"
        columns-class="grid-cols-1 sm:grid-cols-2 lg:grid-cols-4"
        density="compact"
      />
      <FilterToolbar class="gallery-filter-grid" gap="tight" mobile-mode="stack">
        <Input
          :model-value="searchQuery"
          type="text"
          placeholder="搜索文件名、路径、标签"
          block
          root-class="gallery-filter-search"
          @update:model-value="handleSearchInput"
        />
        <div class="gallery-filter-field gallery-filter-field--channel">
          <GroupedSelectMenu
            :model-value="channelFilter"
            :options="channelFilterOptions"
            placeholder="全部渠道"
            selected-indicator="none"
            aria-label="渠道筛选"
            @update:model-value="handleChannelChange"
          />
        </div>
        <div class="gallery-filter-field gallery-filter-field--tag">
          <GroupedSelectMenu
            :model-value="tagFilter"
            :options="tagOptions"
            placeholder="全部标签"
            selected-indicator="none"
            @update:model-value="handleTagFilterChange"
          />
        </div>
        <DateRangeInputs
          :start="startDate"
          :end="endDate"
          class="gallery-date-range"
          input-root-class="gallery-date-input"
          @update:start="handleStartDateChange"
          @update:end="handleEndDateChange"
        />
      </FilterToolbar>
    </PagePanel>

    <!-- P6 一次性内存交接：任务结果定位视图（不写入 URL，不遍历图库分页） -->
    <PagePanel v-if="focusedTaskId" class="space-y-4 border-2 border-[var(--bauhaus-blue)]">
      <div class="flex flex-wrap items-start justify-between gap-3">
        <div class="min-w-0 space-y-1.5">
          <div class="flex flex-wrap items-center gap-2">
            <span class="ui-section-kicker">任务结果定位视图</span>
            <code class="font-mono text-xs font-bold text-foreground">{{ focusedTaskId }}</code>
            <ChannelBadge v-if="focusedTaskDetail?.item.channel_id" :channel="focusedTaskDetail.item.channel_id" size="xs" force />
            <MetaChip v-if="focusedTaskDetail?.item.line_id" size="xs" tone="muted">
              {{ focusedTaskDetail.item.line_id }}
            </MetaChip>
            <MetaChip v-if="focusedTaskDetail?.item.model" size="xs" tone="muted">
              {{ focusedTaskDetail.item.model }}
            </MetaChip>
          </div>
          <div v-if="focusedTaskDetail" class="flex flex-wrap items-center gap-1.5">
            <StateBadge
              :tone="generationStateMeta(focusedTaskDetail.item.generation_state || focusedTaskDetail.item.status).tone"
              size="xs"
              shape="rounded"
              :bordered="false"
            >
              生成：{{ generationStateMeta(focusedTaskDetail.item.generation_state || focusedTaskDetail.item.status).label }}
            </StateBadge>
            <StateBadge
              :tone="settlementStateMeta(focusedTaskDetail.settlement.state).tone"
              size="xs"
              shape="rounded"
              :bordered="false"
            >
              计量：{{ settlementStateMeta(focusedTaskDetail.settlement.state).label }}
            </StateBadge>
            <span class="text-xs text-muted-foreground">
              共 {{ focusedTaskDetail.artifacts.length }} 张关联产物（无需翻找图库分页；刷新后恢复普通图库视图）
            </span>
          </div>
        </div>
        <div class="flex flex-wrap items-center gap-2 shrink-0">
          <Button
            size="xs"
            variant="outline"
            :disabled="focusedTaskLoading"
            @click="loadFocusedTask(focusedTaskId, focusedImageIndex)"
          >
            {{ focusedTaskLoading ? '加载中...' : '刷新任务结果' }}
          </Button>
          <Button size="xs" variant="primary" @click="closeTaskFocus">
            返回原图库列表
          </Button>
        </div>
      </div>

      <PageLoadingState
        v-if="focusedTaskLoading && !focusedTaskDetail"
        compact
        dashed
        title="正在按任务号定位授权结果"
        description="按需读取该任务的已核验产物与副本状态..."
      />

      <div
        v-else-if="focusedTaskError"
        class="rounded-sm border-2 border-[var(--bauhaus-red)] bg-[hsl(var(--tone-error-bg))] p-3.5 text-xs text-foreground"
        role="alert"
      >
        <p class="font-bold text-[hsl(var(--tone-error-foreground))]">无法加载任务结果</p>
        <p class="mt-1 leading-5">{{ focusedTaskError }}</p>
      </div>

      <StateBlock
        v-else-if="focusedTaskDetail && focusedTaskDetail.artifacts.length === 0"
        compact
        dashed
        title="该任务暂无图库产物"
        description="该任务未保存可见图片产物、已失败或所有产物记录已不可见。"
      />

      <div v-else-if="focusedTaskDetail" class="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
        <article
          v-for="art in focusedTaskDetail.artifacts"
          :key="`focus-${art.image_index}-${art.rel || 'empty'}`"
          class="flex flex-col overflow-hidden rounded-sm border border-border bg-card"
          :class="{ 'ring-2 ring-[var(--bauhaus-blue)]': focusedImageIndex === art.image_index }"
        >
          <button
            type="button"
            class="flex aspect-square w-full items-center justify-center overflow-hidden bg-muted/30 text-left disabled:cursor-not-allowed"
            :disabled="!art.readable || !art.url"
            @click="openFocusedArtifactPreview(art)"
          >
            <img
              v-if="art.readable && (art.thumbnail_url || art.url) && !isBroken(art.rel || `focus-${art.image_index}`)"
              :src="art.thumbnail_url || art.url"
              :alt="`任务 ${focusedTaskId} 第 ${art.image_index + 1} 张`"
              class="h-full w-full object-contain"
              @error="(event) => handleImageError(event, art.rel || `focus-${art.image_index}`)"
            />
            <div v-else class="flex flex-col items-center gap-1.5 px-4 text-center text-xs text-muted-foreground">
              <Icon :icon="art.webdav_node_disabled ? 'lucide:server-off' : 'lucide:image-off'" class="h-8 w-8 opacity-60" />
              <span class="font-medium text-foreground">{{ artifactStatusMeta(art).label }}</span>
              <span class="text-[11px] leading-4">{{ artifactStatusMeta(art).hint }}</span>
            </div>
          </button>
          <div class="flex flex-1 flex-col justify-between gap-2 p-2.5 text-xs">
            <div class="space-y-1">
              <div class="flex items-center justify-between gap-1.5">
                <span class="font-mono font-bold text-foreground">图 #{{ art.image_index + 1 }}</span>
                <StateBadge :tone="artifactStatusMeta(art).tone" size="xs" shape="rounded" :bordered="false">
                  {{ artifactStatusMeta(art).label }}
                </StateBadge>
              </div>
              <p class="text-[11px] text-muted-foreground">
                <span v-if="art.width && art.height">{{ art.width }}×{{ art.height }}</span>
                <span v-if="art.size && art.size > 0"> · {{ formatSize(art.size) }}</span>
                <span v-if="art.webdav_node_id"> · 节点 {{ art.webdav_node_id }}</span>
              </p>
            </div>
            <div class="flex items-center gap-1.5 pt-1">
              <Button
                size="xs"
                variant="outline"
                :disabled="!art.readable || !art.url"
                @click="openFocusedArtifactPreview(art)"
              >
                预览
              </Button>
              <Button
                size="xs"
                variant="outline"
                :disabled="!art.readable || !art.url"
                @click="downloadFocusedArtifact(art)"
              >
                下载
              </Button>
            </div>
          </div>
        </article>
      </div>
    </PagePanel>

    <PagePanel flush>
      <div class="gallery-content-toolbar">
        <div class="min-w-0">
          <p class="ui-section-kicker">当前视图</p>
          <p class="mt-1 text-xs text-muted-foreground">{{ paginationSummary }}</p>
        </div>
      </div>

      <PageLoadingState
        v-if="!hasLoadedOnce && files.length === 0"
        class="gallery-state-block"
        title="正在加载图片"
        description="读取图片记录、标签和分页数据。"
      />

      <StateBlock
        v-else-if="files.length === 0"
        class="gallery-state-block"
        :title="galleryLoadError ? '图片管理加载失败' : '暂无图片'"
        :description="galleryLoadError || '换个筛选条件或刷新后再看。'"
      >
        <template #media>
          <Icon icon="lucide:image-off" class="h-12 w-12 text-muted-foreground/40" />
        </template>
      </StateBlock>

      <div v-else class="space-y-4 p-4 lg:p-5">
        <div class="image-grid">
          <GalleryImageCard
            v-for="file in files"
            :key="file.path"
            :file="file"
            :previewable="canPreviewFile(file)"
            :copied="copiedFileKey === file.path"
            :retrying="Boolean(retryingPaths[file.path])"
            :image-url="getFileUrl(file.thumbnail_url || file.url)"
            :storage-label="storageLabel(file)"
            :size-label="formatSize(file.size)"
            :dimensions="formatDimensions(file)"
            :time-remaining="file.expires_in_seconds !== null ? formatTimeRemaining(file.expires_in_seconds) : ''"
            :channel-id="resolveGalleryChannelId(file)"
            @preview="openPreview"
            @image-error="(event, item) => handleImageError(event, item.path)"
            @copy="copyFileLink"
            @edit-tags="openTagEditor"
            @download="downloadFile"
            @tag-click="setTagFilter"
            @retry-sync="retrySingleFile"
          />
        </div>

        <ListPagination
          :page="currentPage"
          :page-size="pageSize"
          :total-count="totalItems"
          :page-size-options="galleryPageSizeOptions"
          unit="张图片"
          :disabled="isLoading"
          @update:page="handlePageChange"
          @update:page-size="handlePageSizeChange"
        />
      </div>
    </PagePanel>

    <GalleryLightbox
      :file="previewFile"
      :image-url="previewFile ? getFileUrl(previewFile.url) : ''"
      :size-label="previewFile ? formatSize(previewFile.size) : ''"
      :copied="Boolean(previewFile && copiedFileKey === previewFile.path)"
      :show-tag-action="lightboxShowTagAction"
      :show-retry-action="lightboxShowRetryAction"
      :retrying="Boolean(previewFile && retryingPaths[previewFile.path])"
      @close="closePreview"
      @download="downloadFile"
      @copy="copyFileLink"
      @edit-tags="openTagEditor"
      @retry-sync="retrySingleFile"
    />

    <GalleryTagEditorModal
      :file="tagEditorFile"
      :image-url="tagEditorFile ? getFileUrl(tagEditorFile.thumbnail_url || tagEditorFile.url) : ''"
      :draft="tagDraft"
      :draft-tags="draftTags"
      :all-tags="allTags"
      :is-saving="isTagSaving"
      @close="closeTagEditor"
      @clear="tagDraft = ''"
      @save="saveTagEditor"
      @toggle-tag="toggleDraftTag"
      @update:draft="tagDraft = $event"
    />

    <GalleryStorageModal
      :open="isStorageModalOpen"
      :storage-stats="storageStats"
      :total-items="totalItems"
      :total-size="totalSize"
      :total-count-all="counts.all"
      @close="closeStorageModal"
      @storage-updated="storageStats = $event"
      @sync-status-updated="syncStatusSummary = $event"
      @gallery-changed="loadGallery"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Icon } from '@iconify/vue'
import { getSessionEpoch, type ApiClientError } from '@/api/client'
import {
  galleryApi,
  resolveGalleryFileUrl,
  type GalleryFile,
  type ImageStorageStats,
  type MediaSyncStatus,
} from '@/api/gallery'
import {
  artifactStatusMeta,
  artifactToGalleryFile,
  generationStateMeta,
  imageTasksApi,
  settlementStateMeta,
  type ImageTaskArtifactView,
  type ImageTaskDetailItem,
  type ImageTaskDetailResponse,
} from '@/api/imageTasks'
import { Button, Input } from 'nanocat-ui'
import ChannelBadge from '@/components/ai/ChannelBadge.vue'
import DateRangeInputs from '@/components/ai/DateRangeInputs.vue'
import FilterToolbar from '@/components/ai/FilterToolbar.vue'
import GalleryImageCard from '@/components/ai/GalleryImageCard.vue'
import ListPagination from '@/components/ai/ListPagination.vue'
import MetaChip from '@/components/ai/MetaChip.vue'
import MetricStrip from '@/components/ai/MetricStrip.vue'
import PageLoadingState from '@/components/ai/PageLoadingState.vue'
import PagePanel from '@/components/ai/PagePanel.vue'
import PanelHeader from '@/components/ai/PanelHeader.vue'
import StateBadge from '@/components/ai/StateBadge.vue'
import StateBlock from '@/components/ai/StateBlock.vue'
import GroupedSelectMenu from '@/components/ui/GroupedSelectMenu.vue'
import { useBrokenMedia } from '@/composables/useBrokenMedia'
import { useClipboard } from '@/composables/useClipboard'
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
  buildChannelFilterOptions,
  channelShortName,
  getChannel,
  resolvePublicChannelId,
  useChannelRegistry,
} from '@/config/channels'
import { downloadUrlAsFile } from '@/lib/downloads'
import { formatReplicaDuration, resolveReplicaState, sanitizeSyncError } from '@/lib/mediaReplica'
import { consumeOpsHandoff } from '@/lib/opsHandoff'
import { preferenceKeys } from '@/lib/preferences'
import { isValidCalendarDate, type ChannelFilterValue } from '@/router/query'

const GalleryLightbox = defineAsyncComponent(() => import('@/components/ai/GalleryLightbox.vue'))
const GalleryTagEditorModal = defineAsyncComponent(() => import('@/components/ai/GalleryTagEditorModal.vue'))
const GalleryStorageModal = defineAsyncComponent(() => import('@/components/ai/GalleryStorageModal.vue'))

const toast = useToast()
const { copy } = useClipboard()
const route = useRoute()
const router = useRouter()
const { isBroken, markBroken: handleImageError, reset: resetBrokenImages } = useBrokenMedia()

const files = ref<GalleryFile[]>([])
const totalSize = ref(0)
const isLoading = ref(true)
const hasLoadedOnce = ref(false)
const galleryLoadError = ref('')
const isTagSaving = ref(false)
const previewFile = ref<GalleryFile | null>(null)
/** 当前灯箱预览是否来自 focusedTaskDetail 且未匹配到含完整标签的当前页 GalleryFile */
const previewFromFocusedTask = ref(false)
/** 当前聚焦任务预览产物是否具备真实 rel 路径（无合法 rel 时禁止发起重试补传） */
const previewArtifactHasRel = ref(true)
const tagEditorFile = ref<GalleryFile | null>(null)

const lightboxShowTagAction = computed(() => (
  Boolean(previewFile.value) && !previewFromFocusedTask.value
))
const lightboxShowRetryAction = computed(() => (
  Boolean(previewFile.value)
  && (!previewFromFocusedTask.value || previewArtifactHasRel.value)
))
const tagDraft = ref('')
const copiedFileKey = ref('')
/** 页内内存筛选（不写入 URL，历史回放时复位） */
const tagFilter = ref('all')
const searchQuery = ref('')
/** URL 同步筛选：all | chatgpt | vivify | igly */
const channelFilter = ref<ChannelFilterValue>('all')
const startDate = ref('')
const endDate = ref('')
const galleryPageSizeOptions = [24, 48, 96]
const {
  page: currentPage,
  pageSize,
  pageCount,
  totalCount: totalItems,
} = usePagedList({
  defaultPageSize: 24,
  pageSizeOptions: galleryPageSizeOptions,
  preferenceKey: preferenceKeys.galleryPageSize,
  mode: 'page',
  routeControlled: true,
})
const counts = ref({ all: 0, image: 0 })
const allTags = ref<string[]>([])
const storageStats = ref<ImageStorageStats | null>(null)
const syncStatusSummary = ref<MediaSyncStatus | null>(null)
const isStorageModalOpen = ref(false)
const retryingPaths = reactive<Record<string, boolean>>({})

const channelRegistry = useChannelRegistry()
const channelFilterOptions = computed(() => {
  void channelRegistry.value
  const options = buildChannelFilterOptions({ allLabel: '全部渠道' })
  if (channelFilter.value !== 'all' && !options.some((item) => item.value === channelFilter.value)) {
    const descriptor = getChannel(channelFilter.value)
    if (descriptor) {
      options.push({ label: channelShortName(descriptor), value: descriptor.id })
    }
  }
  return options
})

/**
 * 读取画廊文件的持久化结构化渠道归属（与后端服务端 channel 筛选口径严格一致）：
 * 仅以 file.channel_id / channel / source_type 为准，不依据文件名、标签或模型猜测覆盖。
 */
function resolveGalleryChannelId(file: GalleryFile | null | undefined): string {
  if (!file) return ''
  const raw = file as GalleryFile & { channel?: string; source_type?: string }
  const candidate = file.channel_id || raw.channel || raw.source_type
  const resolved = resolvePublicChannelId(candidate)
  return resolved !== 'unknown' ? resolved : ''
}

const tagOptions = computed(() => [
  { label: '全部标签', value: 'all' },
  ...allTags.value.map((tag) => ({ label: tag, value: tag })),
])

const paginationSummary = computed(() => `第 ${currentPage.value} / ${pageCount.value} 页，共 ${totalItems.value} 张`)
const draftTags = computed(() => parseTags(tagDraft.value))
const syncBadgeSummary = computed<{ label: string; tone: 'danger' | 'warning' | 'info' } | null>(() => {
  const status = syncStatusSummary.value
  if (!status) return null
  if (status.paused) {
    return { label: '队列已暂停', tone: 'warning' }
  }
  if (status.failed > 0) {
    return { label: `${status.failed} 失败`, tone: 'danger' }
  }
  const active = status.pending + status.running + status.cleanup_staging
  if (active > 0) {
    return { label: `${active} 同步中`, tone: 'info' }
  }
  return null
})

const requestGuard = createLatestRequestGuard()
const taskFocusRequestGuard = createLatestRequestGuard()
const focusedTaskId = ref('')
const focusedImageIndex = ref<number | null>(null)
const focusedTaskDetail = ref<ImageTaskDetailResponse | null>(null)
const focusedTaskLoading = ref(false)
const focusedTaskError = ref('')
let copyResetTimer: number | null = null
let searchTimer: number | null = null

function firstStringValue(value: string | string[] | null | undefined): string {
  if (Array.isArray(value)) return String(value[0] ?? '').trim()
  return String(value ?? '').trim()
}

function normalizeChannelFilter(value: string | string[] | null | undefined): ChannelFilterValue {
  const lower = firstStringValue(value).toLowerCase()
  if (lower === 'chatgpt' || lower === 'vivify' || lower === 'igly') return lower
  return 'all'
}

function cancelSearchTimer() {
  if (searchTimer !== null) {
    window.clearTimeout(searchTimer)
    searchTimer = null
  }
}

function stopAllTimersAndRequests() {
  cancelSearchTimer()
  if (copyResetTimer !== null) {
    window.clearTimeout(copyResetTimer)
    copyResetTimer = null
  }
  requestGuard.cancel()
  taskFocusRequestGuard.cancel()
  isLoading.value = false
  focusedTaskLoading.value = false
}

function resetPreviewState() {
  previewFile.value = null
  previewFromFocusedTask.value = false
  previewArtifactHasRel.value = true
}

function setFocusedArtifactPreview(
  artifact: ImageTaskArtifactView,
  taskItem: ImageTaskDetailItem,
) {
  const cleanRel = String(artifact.rel || '').trim()
  const matchedInPage = cleanRel
    ? files.value.find((item) => fileIdentityKey(item) === cleanRel) || null
    : null
  if (matchedInPage) {
    previewFile.value = matchedInPage
    previewFromFocusedTask.value = false
    previewArtifactHasRel.value = true
    return
  }
  previewFile.value = artifactToGalleryFile(artifact, taskItem)
  previewFromFocusedTask.value = true
  previewArtifactHasRel.value = Boolean(cleanRel)
}

async function loadFocusedTask(taskId: string, imageIndex: number | null = null) {
  const cleanId = String(taskId || '').trim()
  if (!cleanId) return
  focusedTaskId.value = cleanId
  focusedImageIndex.value = imageIndex
  focusedTaskDetail.value = null
  focusedTaskError.value = ''
  resetPreviewState()

  const handle = taskFocusRequestGuard.begin()
  focusedTaskLoading.value = true
  try {
    const res = await imageTasksApi.getImageTaskDetail(cleanId, { signal: handle.signal })
    if (!handle.isCurrent()) return
    // 防御性校验：返回的任务号必须与当前定位请求精确一致，不匹配时拒绝展示并报错
    if (res.item?.task_id !== cleanId) {
      focusedTaskDetail.value = null
      resetPreviewState()
      focusedTaskError.value = '返回的任务号与当前定位请求不一致，已拒绝展示。'
      return
    }
    focusedTaskDetail.value = res
    // 若交接指定了图片序号且该产物可读，自动打开灯箱直接定位目标图片
    if (typeof imageIndex === 'number') {
      const targetArt = res.artifacts.find((art) => art.image_index === imageIndex)
      if (targetArt && targetArt.readable && targetArt.url) {
        setFocusedArtifactPreview(targetArt, res.item)
      }
    }
  } catch (err: unknown) {
    if (!handle.isCurrent() || handle.signal.aborted || isRequestCanceledError(err)) {
      return
    }
    resetPreviewState()
    const apiErr = err as ApiClientError | undefined
    if (apiErr?.status === 404) {
      focusedTaskError.value = '未找到该图片任务，可能已被清理或不属于当前可见任务历史。'
    } else if (apiErr?.status === 403 || apiErr?.status === 409) {
      focusedTaskError.value = apiErr.message || '该任务归属校验冲突或无权查看，已拒绝展示。'
    } else {
      focusedTaskError.value = apiErr?.message || '读取任务结果失败，请稍后重试。'
    }
  } finally {
    if (handle.isCurrent()) {
      focusedTaskLoading.value = false
    }
  }
}

function consumeGalleryHandoffIfAny() {
  if (route.name !== 'gallery') return
  const handoff = consumeOpsHandoff('gallery_task', getSessionEpoch())
  if (!handoff) return
  void loadFocusedTask(
    handoff.taskId,
    typeof handoff.imageIndex === 'number' ? handoff.imageIndex : null,
  )
}

function openFocusedArtifactPreview(artifact: ImageTaskArtifactView) {
  if (!artifact.readable || !artifact.url || !focusedTaskDetail.value) return
  focusedImageIndex.value = artifact.image_index
  setFocusedArtifactPreview(artifact, focusedTaskDetail.value.item)
}

async function downloadFocusedArtifact(artifact: ImageTaskArtifactView) {
  if (!artifact.readable || !artifact.url || !focusedTaskDetail.value) return
  await downloadFile(artifactToGalleryFile(artifact, focusedTaskDetail.value.item))
}

function closeTaskFocus() {
  taskFocusRequestGuard.cancel()
  focusedTaskLoading.value = false
  focusedTaskId.value = ''
  focusedImageIndex.value = null
  focusedTaskDetail.value = null
  focusedTaskError.value = ''
  resetPreviewState()
}

function getFileUrl(url: string) {
  return resolveGalleryFileUrl(url)
}

function fileIdentityKey(file: GalleryFile): string {
  const rawRel = (file as GalleryFile & { rel?: string }).rel
  return String(rawRel || file.path || '').trim()
}

let routeState!: UseListRouteStateReturn<'gallery'>

async function loadGallery(options?: { clearOnError?: boolean }) {
  cancelSearchTimer()
  const handle = requestGuard.begin()
  isLoading.value = true
  galleryLoadError.value = ''
  try {
    const [data, tags] = await Promise.all([
      galleryApi.getFiles(
        {
          page: currentPage.value,
          page_size: pageSize.value,
          media_type: 'all',
          channel: channelFilter.value !== 'all' ? channelFilter.value : undefined,
          tag: tagFilter.value,
          search: searchQuery.value,
          start_date: startDate.value,
          end_date: endDate.value,
        },
        { signal: handle.signal },
      ),
      galleryApi.getTags({ signal: handle.signal }).catch(() => allTags.value),
    ])
    if (!handle.isCurrent()) return

    // 渠道筛选已下推至服务端 /api/images，直接使用后端分页结果、总数、总占用与有效页码
    files.value = data.files
    if (previewFile.value) {
      const previewKey = fileIdentityKey(previewFile.value)
      if (previewKey) {
        const refreshedPreview = data.files.find((item) => fileIdentityKey(item) === previewKey)
        if (refreshedPreview) {
          previewFile.value = refreshedPreview
          previewFromFocusedTask.value = false
          previewArtifactHasRel.value = true
        }
      }
    }
    totalSize.value = data.total_size
    totalItems.value = data.total
    counts.value = data.counts
    currentPage.value = data.page
    allTags.value = tags || []
    resetBrokenImages()

    const reconcile = await routeState.reconcileTotal(data.total, {
      serverReturnedPage: data.total === 0 ? 1 : data.page,
    })
    if (!handle.isCurrent()) return
    if (reconcile.corrected) {
      currentPage.value = reconcile.targetPage
    }

    void galleryApi.getStorage({ signal: handle.signal })
      .then((storage) => {
        if (handle.isCurrent()) storageStats.value = storage || null
      })
      .catch(() => undefined)
    void galleryApi.getSyncStatus(undefined, { signal: handle.signal })
      .then((status) => {
        if (handle.isCurrent()) syncStatusSummary.value = status || null
      })
      .catch(() => undefined)
  } catch (error: any) {
    if (!handle.isCurrent() || handle.signal.aborted || isRequestCanceledError(error)) {
      return
    }
    if (options?.clearOnError) {
      files.value = []
      totalItems.value = 0
      totalSize.value = 0
    }
    galleryLoadError.value = error?.message || '加载图片管理失败'
    toast.error(galleryLoadError.value, '加载失败')
  } finally {
    if (handle.isCurrent()) {
      isLoading.value = false
      hasLoadedOnce.value = true
    }
  }
}

routeState = useListRouteState({
  policy: 'gallery',
  route,
  router,
  preferenceKey: preferenceKeys.galleryPageSize,
  onChange: async (nextState, meta) => {
    cancelSearchTimer()
    if (meta.source === 'pop') {
      searchQuery.value = ''
      tagFilter.value = 'all'
    }
    channelFilter.value = nextState.channel
    startDate.value = nextState.startDate
    endDate.value = nextState.endDate
    currentPage.value = nextState.page
    pageSize.value = nextState.pageSize
    await loadGallery({
      clearOnError: meta.filtersChanged || meta.pageChanged || meta.pageSizeChanged,
    })
  },
})

function handleChannelChange(value: string | string[]) {
  const nextChannel = normalizeChannelFilter(value)
  if (channelFilter.value === nextChannel) return
  void routeState.setFilters({ channel: nextChannel })
}

function handleStartDateChange(value: string) {
  const nextStart = String(value || '').trim()
  if (nextStart && !isValidCalendarDate(nextStart)) return
  if (nextStart === startDate.value) return
  const nextEnd = nextStart && endDate.value && nextStart > endDate.value ? '' : endDate.value
  void routeState.setFilters({ startDate: nextStart, endDate: nextEnd })
}

function handleEndDateChange(value: string) {
  const nextEnd = String(value || '').trim()
  if (nextEnd && !isValidCalendarDate(nextEnd)) return
  if (nextEnd === endDate.value) return
  const nextStart = nextEnd && startDate.value && startDate.value > nextEnd ? '' : startDate.value
  void routeState.setFilters({ startDate: nextStart, endDate: nextEnd })
}

function handlePageChange(nextPage: number) {
  void routeState.setPage(nextPage)
}

function handlePageSizeChange(nextSize: number) {
  void routeState.setPageSize(nextSize)
}

function handleSearchInput(value: string) {
  const next = String(value ?? '')
  if (searchQuery.value === next) return
  searchQuery.value = next
  cancelSearchTimer()
  searchTimer = window.setTimeout(() => {
    searchTimer = null
    if (currentPage.value > 1) {
      void routeState.setPage(1)
      return
    }
    void loadGallery()
  }, 250)
}

function handleTagFilterChange(value: string | string[]) {
  const next = firstStringValue(value) || 'all'
  if (tagFilter.value === next) return
  tagFilter.value = next
  cancelSearchTimer()
  if (currentPage.value > 1) {
    void routeState.setPage(1)
    return
  }
  void loadGallery()
}

async function refreshAll() {
  await loadGallery()
}

function openStorageModal() {
  isStorageModalOpen.value = true
}

function closeStorageModal() {
  isStorageModalOpen.value = false
}

async function retrySingleFile(file: GalleryFile) {
  if (!file?.path || retryingPaths[file.path]) return
  if (previewFromFocusedTask.value && previewFile.value?.path === file.path && !previewArtifactHasRel.value) {
    return
  }
  retryingPaths[file.path] = true
  try {
    const res = await galleryApi.retrySync({ rels: [file.path] })
    if (res.retried === 0) {
      toast.warning('当前没有可重试的失败任务，请检查对应节点是否已启用')
      void loadGallery()
      return
    }
    // 仅在服务端确认重新入队后更新卡片与预览状态为待补传，随后刷新列表与同步摘要
    files.value = files.value.map((item) => (
      item.path === file.path
        ? { ...item, replica_status: 'pending_sync', last_sync_error: '' }
        : item
    ))
    if (previewFile.value?.path === file.path) {
      previewFile.value = { ...previewFile.value, replica_status: 'pending_sync', last_sync_error: '' }
    }
    toast.success('已重新提交补传任务')
    void loadGallery()
    if (focusedTaskId.value) {
      void loadFocusedTask(focusedTaskId.value)
    }
  } catch (error: any) {
    toast.error(sanitizeSyncError(error?.message) || '重试补传失败', '重试失败')
  } finally {
    delete retryingPaths[file.path]
  }
}

async function downloadFile(file: GalleryFile) {
  try {
    await downloadUrlAsFile(getFileUrl(file.url), file.filename, { localPath: file.path })
    toast.success(`已开始下载 ${file.filename}`)
  } catch (error: any) {
    toast.error(error?.message || '无法读取图片文件', '下载失败')
  }
}

async function copyFileLink(file: GalleryFile | null) {
  if (!file) return
  const url = getFileUrl(file.url)
  if (!url) {
    copiedFileKey.value = ''
    toast.error('当前图片地址无效，无法复制。')
    return
  }
  const copyUrl = url.startsWith('/') && !url.startsWith('//') && typeof window !== 'undefined' && window.location?.origin
    ? new URL(url, window.location.origin).toString()
    : url
  const ok = await copy(copyUrl, {
    success: '图片链接已复制。',
    error: '复制链接失败。',
  })
  if (!ok) {
    copiedFileKey.value = ''
    return
  }
  copiedFileKey.value = file.path
  if (copyResetTimer !== null) {
    window.clearTimeout(copyResetTimer)
  }
  copyResetTimer = window.setTimeout(() => {
    copiedFileKey.value = ''
    copyResetTimer = null
  }, 1800)
}

function openPreview(file: GalleryFile) {
  previewFile.value = file
  previewFromFocusedTask.value = false
  previewArtifactHasRel.value = true
}

function closePreview() {
  resetPreviewState()
}

function openTagEditor(file: GalleryFile) {
  // 来自聚焦任务且未匹配到当前图库页完整标签的数据，禁止编辑以防空 tags 覆写清空原标签
  if (previewFromFocusedTask.value && previewFile.value?.path === file.path) {
    return
  }
  tagEditorFile.value = file
  tagDraft.value = file.tags.join(', ')
}

function closeTagEditor() {
  if (isTagSaving.value) return
  tagEditorFile.value = null
  tagDraft.value = ''
}

async function saveTagEditor() {
  const file = tagEditorFile.value
  if (!file) return
  const tags = draftTags.value
  isTagSaving.value = true
  try {
    const result = await galleryApi.updateTags(file.path, tags)
    applyFileTags(file.path, result.tags || tags)
    allTags.value = await galleryApi.getTags()
    if (tagFilter.value !== 'all' && !(result.tags || tags).includes(tagFilter.value)) {
      await loadGallery()
    }
    toast.success('标签已保存。', '保存成功')
    closeTagEditor()
  } catch (error: any) {
    toast.error(error?.message || '保存标签失败', '保存失败')
  } finally {
    isTagSaving.value = false
  }
}

function applyFileTags(path: string, tags: string[]) {
  files.value = files.value.map((file) => (file.path === path ? { ...file, tags } : file))
  if (previewFile.value?.path === path) previewFile.value = { ...previewFile.value, tags }
  if (tagEditorFile.value?.path === path) tagEditorFile.value = { ...tagEditorFile.value, tags }
}

function parseTags(value: string) {
  return Array.from(new Set(value.split(/[,\s，、]+/).map((tag) => tag.trim()).filter(Boolean)))
}

function toggleDraftTag(tag: string) {
  const next = new Set(draftTags.value)
  if (next.has(tag)) {
    next.delete(tag)
  } else {
    next.add(tag)
  }
  tagDraft.value = Array.from(next).join(', ')
}

function setTagFilter(tag: string) {
  handleTagFilterChange(tag)
}

function formatSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`
}

function formatTimeRemaining(seconds: number): string {
  return formatReplicaDuration(seconds)
}

function formatDimensions(file: GalleryFile): string {
  return file.width && file.height ? `${file.width}x${file.height}` : ''
}

function storageLabel(file: GalleryFile): string {
  return resolveReplicaState(file).label
}

function canPreviewFile(file: GalleryFile): boolean {
  const replica = resolveReplicaState(file)
  if (replica.isUnavailable) return false
  return (file.size > 0 || (file.size === 0 && replica.hasReadableRemote)) && !isBroken(file.path)
}

const galleryMetricItems = computed(() => [
  // 蓝 / 红 / 黄(可读 warning-strong) / ink；iconBg 透明保留（! 压过 MetricStrip tone 底），描边由组件 2px ink 统一
  { label: '当前视图', value: totalItems.value, icon: 'lucide:image', iconClass: '!text-[var(--bauhaus-blue)]', iconBgClass: '!bg-transparent' },
  {
    label: '图库总量',
    value: storageStats.value?.catalog_count ?? Math.max(counts.value.all, storageStats.value?.image_count ?? 0),
    icon: 'lucide:archive',
    iconClass: '!text-[var(--bauhaus-red)]',
    iconBgClass: '!bg-transparent',
  },
  { label: '当前占用', value: formatSize(totalSize.value), icon: 'lucide:database', iconClass: '!text-[hsl(var(--tone-warning-strong))]', iconBgClass: '!bg-transparent' },
  { label: '磁盘剩余', value: storageStats.value ? formatSize(storageStats.value.disk_free_mb * 1024 * 1024) : '-', icon: 'lucide:hard-drive', iconClass: '!text-[var(--bauhaus-ink)]', iconBgClass: '!bg-transparent' },
])

watch(
  () => route.fullPath,
  () => {
    consumeGalleryHandoffIfAny()
  },
)

onMounted(() => {
  consumeGalleryHandoffIfAny()
})

const removeForcedCleanup = onForcedSessionCleanup(() => {
  stopAllTimersAndRequests()
  closeTaskFocus()
})

onBeforeUnmount(() => {
  removeForcedCleanup()
  stopAllTimersAndRequests()
})
</script>

<style scoped>
.gallery-page {
  --gallery-radius: var(--radius);

  display: flex;
  flex-direction: column;
  gap: 16px;
}

.gallery-hero {
  display: flex;
  flex-direction: column;
  gap: 14px;
  padding: 18px 20px;
}

:deep(.gallery-filter-search) {
  flex: 1 1 15rem;
  min-width: min(100%, 14rem);
}

.gallery-filter-field {
  flex: 0 0 9rem;
  min-width: 8rem;
}

.gallery-filter-field--tag {
  flex-basis: 9rem;
}

.gallery-date-range {
  --date-range-flex: 0 1 17rem;
  --date-range-min-width: min(100%, 16rem);
  --date-range-input-min-width: 7.25rem;
}

@media (max-width: 640px) {
  .gallery-hero {
    padding: 14px;
  }

  :deep(.gallery-filter-search),
  .gallery-date-range,
  .gallery-filter-field {
    flex: 1 1 auto;
    min-width: 0;
    width: 100%;
  }
}

.gallery-content-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 14px 16px;
  border-bottom: 1px solid hsl(var(--border));
  background: hsl(var(--card));
}

.gallery-state-block {
  min-height: 320px;
  border: 0;
  border-radius: 0;
}

.image-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(168px, 1fr));
  gap: 12px;
}

@media (min-width: 1280px) {
  .image-grid {
    grid-template-columns: repeat(auto-fill, minmax(190px, 1fr));
  }
}

@media (max-width: 640px) {
  .gallery-content-toolbar {
    align-items: stretch;
    border-radius: var(--gallery-radius);
  }
}

@media (max-width: 420px) {
  .image-grid {
    grid-template-columns: repeat(auto-fill, minmax(136px, 1fr));
  }
}
</style>

<template>
  <ModalShell
    :open="open"
    max-width="58rem"
    :z-index="140"
    align="start"
    placement="end"
    panel-class="flex h-[calc(100vh-32px)] max-h-[calc(100vh-32px)] flex-col"
    close-on-backdrop
    @close="handleClose"
  >
    <ModalHeader
      title="图片任务详情"
      :subtitle="taskId ? `任务号：${taskId}` : undefined"
      @close="handleClose"
    >
      <template #actions>
        <Button
          v-if="taskId"
          size="xs"
          variant="outline"
          :disabled="loading"
          @click="loadDetail(taskId)"
        >
          {{ loading ? '刷新中...' : '刷新' }}
        </Button>
      </template>
    </ModalHeader>

    <div class="scrollbar-slim flex-1 space-y-5 overflow-y-auto px-5 py-4">
      <PageLoadingState
        v-if="loading && !detail"
        title="正在加载图片任务详情"
        description="按需读取任务状态、计量依据、副本元数据与已核验关联日志..."
        compact
        dashed
      />

      <div
        v-else-if="loadError"
        class="rounded-sm border-2 border-[var(--bauhaus-red)] bg-[hsl(var(--tone-error-bg))] p-4"
        role="alert"
      >
        <div class="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
          <div class="space-y-1">
            <p class="text-sm font-bold text-[hsl(var(--tone-error-foreground))]">
              {{ loadErrorTitle }}
            </p>
            <p class="text-xs leading-5 text-foreground">{{ loadError }}</p>
          </div>
          <Button
            v-if="taskId && !isNotFoundError"
            size="xs"
            variant="outline"
            :disabled="loading"
            @click="loadDetail(taskId)"
          >
            重新加载
          </Button>
        </div>
      </div>

      <template v-else-if="detail">
        <!-- 顶部三态独立总览 + 跨页安全定位操作 -->
        <section class="task-detail-hero">
          <div class="flex flex-wrap items-start justify-between gap-3">
            <div class="min-w-0 space-y-2">
              <div class="flex flex-wrap items-center gap-1.5">
                <ChannelBadge :channel="detail.item.channel_id" size="xs" force />
                <MetaChip v-if="detail.item.line_id" size="xs" tone="muted">
                  {{ detail.item.line_id }}
                </MetaChip>
                <MetaChip size="xs">{{ operationLabel(detail.item.operation) }}</MetaChip>
                <MetaChip size="xs" tone="muted">{{ detail.item.model || '-' }}</MetaChip>
                <MetaChip size="xs" tone="muted">
                  {{ callerKindLabel(detail.item.caller_kind) }}
                  <template v-if="detail.item.caller_label"> · {{ detail.item.caller_label }}</template>
                </MetaChip>
              </div>

              <div class="flex flex-wrap items-center gap-2">
                <div class="task-dim-pill">
                  <span class="task-dim-pill__label">生成状态</span>
                  <StateBadge :tone="genMeta.tone" size="xs" shape="rounded" :bordered="false">
                    {{ genMeta.label }}
                  </StateBadge>
                </div>
                <div class="task-dim-pill">
                  <span class="task-dim-pill__label">计量状态</span>
                  <StateBadge :tone="settleMeta.tone" size="xs" shape="rounded" :bordered="false">
                    {{ settleMeta.label }}
                  </StateBadge>
                </div>
                <div class="task-dim-pill">
                  <span class="task-dim-pill__label">副本摘要</span>
                  <StateBadge :tone="storageMeta.tone" size="xs" shape="rounded" :bordered="false">
                    {{ storageMeta.label }}
                  </StateBadge>
                </div>
              </div>
            </div>

            <div class="flex flex-wrap items-center gap-2 shrink-0">
              <Button
                v-if="!hideGalleryAction && canLocateInGallery"
                size="xs"
                variant="outline"
                @click="locateInGallery()"
              >
                在图库定位
              </Button>
              <Button
                v-if="!hidePendingAction && detail.item.status === 'pending_verification'"
                size="xs"
                variant="primary"
                @click="locateInPendingCenter"
              >
                前往待核验处理
              </Button>
            </div>
          </div>

          <div class="mt-3 flex flex-wrap items-center justify-between gap-2 border-t border-border/80 pt-2.5 text-[11px] text-muted-foreground">
            <span>
              请求/成功张数：<strong class="font-mono text-foreground">{{ detail.item.succeeded_count }} / {{ detail.item.requested_count }}</strong>
              · 耗时：<strong class="font-mono text-foreground">{{ formatTaskElapsed(detail.item.elapsed_ms) }}</strong>
            </span>
            <span v-if="detail.as_of">快照时间：{{ formatTaskTimestamp(detail.as_of) }}</span>
          </div>
        </section>

        <!-- 1. 基础信息 -->
        <section class="task-detail-section">
          <div class="task-detail-section__header">
            <span>基础信息</span>
          </div>
          <div class="task-detail-grid">
            <DetailFieldCard
              v-for="field in basicFields"
              :key="field.label"
              :class="{ 'task-detail-grid__wide': field.wide }"
              :label="field.label"
              :value="field.value"
              :copyable="field.copyable"
              variant="row"
              @copy="copyText"
            />
          </div>
        </section>

        <!-- 2. 计量状态（独立维度） -->
        <section class="task-detail-section">
          <div class="task-detail-section__header">
            <span>计量状态</span>
            <StateBadge :tone="settleMeta.tone" size="xs" shape="rounded" :bordered="false">
              {{ settleMeta.label }}
            </StateBadge>
          </div>
          <p class="text-xs leading-5 text-foreground">{{ settlementNarrative }}</p>
          <div class="mt-2.5 flex flex-wrap gap-1.5">
            <MetaChip size="xs" :tone="detail.settlement.task_usage_recorded ? 'info' : 'muted'">
              任务计量标记：{{ detail.settlement.task_usage_recorded ? '已记录' : '未记录' }}
            </MetaChip>
            <MetaChip size="xs" :tone="detail.settlement.dedup_usage_settled ? 'info' : 'muted'">
              防重结算事实：{{ detail.settlement.dedup_usage_settled ? '已结算' : '未结算' }}
            </MetaChip>
            <MetaChip size="xs" :tone="detail.settlement.usage_entry_present ? 'info' : 'muted'">
              独立明细：{{ detail.settlement.usage_entry_present ? '保留中' : '未见独立行' }}
            </MetaChip>
            <MetaChip v-if="detail.settlement.usage_entry_aggregated_or_pruned" size="xs" tone="warning">
              明细已归并或清理（不影响已结算事实）
            </MetaChip>
            <MetaChip size="xs" tone="muted">
              已结算张数：{{ detail.settlement.settled_count }}
            </MetaChip>
          </div>
        </section>

        <!-- 3. 自动恢复状态（独立维度，绝不编造进度条） -->
        <section class="task-detail-section">
          <div class="task-detail-section__header">
            <span>自动恢复状态</span>
            <StateBadge :tone="recMeta.tone" size="xs" shape="rounded" :bordered="false">
              {{ recMeta.label }}
            </StateBadge>
          </div>
          <div class="task-detail-grid">
            <DetailFieldCard
              label="自动回查能力"
              :value="detail.recovery.can_auto_recover ? '支持（原任务只读回查）' : '不支持 / 已停止'"
              variant="row"
            />
            <DetailFieldCard
              label="上游回查轮次"
              :value="externalAttemptsLabel"
              variant="row"
            />
            <DetailFieldCard
              label="本地复核次数"
              :value="String(detail.recovery.local_attempts)"
              variant="row"
            />
            <DetailFieldCard
              v-if="detail.recovery.source"
              label="恢复来源"
              :value="detail.recovery.source"
              variant="row"
            />
            <DetailFieldCard
              v-if="detail.recovery.next_attempt_at > 0"
              label="下次处理时间"
              :value="formatTaskTimestamp(detail.recovery.next_attempt_at)"
              variant="row"
            />
            <DetailFieldCard
              v-if="detail.recovery.deadline_at > 0"
              label="回查截止时间"
              :value="formatTaskTimestamp(detail.recovery.deadline_at)"
              variant="row"
            />
            <DetailFieldCard
              v-if="detail.recovery.reason_code"
              class="task-detail-grid__wide"
              label="原因说明"
              :value="formattedRecoveryReason"
              variant="row"
            />
          </div>
        </section>

        <!-- 4. 每张图副本与存储状态（按需主动点击预览与下载，不自动预读图片字节） -->
        <section class="task-detail-section">
          <div class="task-detail-section__header">
            <span>产物图片与存储副本（{{ detail.artifacts.length }} 张）</span>
            <span class="text-[11px] font-normal text-muted-foreground">
              仅点击「预览原图」或「下载」时按需经受保护媒体通道读取
            </span>
          </div>

          <StateBlock
            v-if="detail.artifacts.length === 0"
            compact
            dashed
            title="暂无可展示的图片产物"
            description="该任务尚未保存图片结果、已失败或对应图库记录不存在。"
          />

          <div v-else class="space-y-2.5">
            <article
              v-for="art in detail.artifacts"
              :key="`art-${art.image_index}-${art.rel || 'empty'}`"
              class="artifact-row"
            >
              <div class="min-w-0 flex-1 space-y-1.5">
                <div class="flex flex-wrap items-center gap-1.5">
                  <span class="font-mono text-xs font-bold text-foreground">
                    图 #{{ art.image_index + 1 }}
                  </span>
                  <StateBadge
                    :tone="artifactStatusMeta(art).tone"
                    size="xs"
                    shape="rounded"
                    :bordered="false"
                  >
                    {{ artifactStatusMeta(art).label }}
                  </StateBadge>
                  <MetaChip v-if="art.storage_mode" size="xs" tone="muted">
                    模式 {{ art.storage_mode }}
                  </MetaChip>
                  <MetaChip v-if="art.width && art.height" size="xs" tone="muted">
                    {{ art.width }}×{{ art.height }}
                  </MetaChip>
                  <MetaChip v-if="art.size && art.size > 0" size="xs" tone="muted">
                    {{ formatBytes(art.size) }}
                  </MetaChip>
                  <MetaChip v-if="art.webdav_node_id" size="xs" tone="muted">
                    节点 {{ art.webdav_node_id }}
                  </MetaChip>
                </div>

                <div class="flex flex-wrap items-center gap-1.5 text-[11px]">
                  <span
                    class="replica-flag"
                    :class="art.local_available ? 'is-ok' : (art.local_expired ? 'is-warn' : 'is-off')"
                  >
                    本地：{{ art.local_available ? '可用' : (art.local_expired ? '已过期' : '无') }}
                  </span>
                  <span v-if="art.staging_available" class="replica-flag is-warn">
                    暂存：可读
                  </span>
                  <span
                    class="replica-flag"
                    :class="art.webdav_node_disabled ? 'is-warn' : (art.webdav_available ? 'is-ok' : (art.remote_expired ? 'is-warn' : 'is-off'))"
                  >
                    WebDAV：{{ art.webdav_node_disabled ? '节点已停用' : (art.webdav_available ? '可用' : (art.remote_expired ? '已过期' : '无')) }}
                  </span>
                  <span v-if="art.status_code" class="font-mono text-muted-foreground">
                    status={{ art.status_code }}
                  </span>
                </div>

                <p class="text-[11px] leading-4 text-muted-foreground">
                  {{ artifactStatusMeta(art).hint }}
                </p>
              </div>

              <div class="flex flex-wrap items-center gap-1.5 shrink-0">
                <Button
                  size="xs"
                  variant="outline"
                  :disabled="!art.readable || !art.url"
                  :title="art.readable ? '按需读取并预览原图' : artifactStatusMeta(art).hint"
                  @click="openArtifactPreview(art)"
                >
                  预览原图
                </Button>
                <Button
                  size="xs"
                  variant="outline"
                  :disabled="!art.readable || !art.url || downloadingIndex === art.image_index"
                  @click="downloadArtifact(art)"
                >
                  {{ downloadingIndex === art.image_index ? '下载中...' : '下载' }}
                </Button>
                <Button
                  v-if="!hideGalleryAction"
                  size="xs"
                  variant="ghost"
                  @click="locateInGallery(art.image_index)"
                >
                  图库定位
                </Button>
              </div>
            </article>
          </div>
        </section>

        <!-- 5. 已核验关联调用日志 -->
        <section class="task-detail-section">
          <div class="task-detail-section__header">
            <span>已核验关联日志（{{ detail.related_logs.items.length }} 条）</span>
            <MetaChip v-if="detail.related_logs.truncated" size="xs" tone="warning">
              已截断 · 仅展示最近部分已核验记录
            </MetaChip>
          </div>

          <p
            v-if="detail.related_logs.truncated"
            class="mb-2.5 rounded-sm border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-foreground"
          >
            该任务的候选关联日志超出展示上限，下方仅列出已通过结构化任务号与归属核验的最近部分记录。
          </p>

          <p
            v-if="detail.related_logs.items.length === 0"
            class="text-xs leading-5 text-muted-foreground"
          >
            暂无已核验关联日志。普通日志可能延迟、已被清理或缺少任务号，不影响图片任务、图库与计量事实。
          </p>

          <div v-else class="space-y-2">
            <div
              v-for="log in detail.related_logs.items"
              :key="log.id"
              class="rounded-sm border border-border bg-muted/20 px-3 py-2 text-xs"
            >
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="flex flex-wrap items-center gap-1.5">
                  <span class="font-mono text-[11px] text-muted-foreground">{{ log.time || '-' }}</span>
                  <StateBadge
                    :tone="relatedLogTone(log.status_bucket, log.status_code)"
                    size="xs"
                    shape="rounded"
                    :bordered="false"
                  >
                    {{ log.status_code ? `HTTP ${log.status_code}` : (log.status_bucket || '记录') }}
                  </StateBadge>
                  <MetaChip v-if="log.endpoint" size="xs" tone="muted">{{ log.endpoint }}</MetaChip>
                  <MetaChip v-if="log.error_code" size="xs" tone="warning">{{ log.error_code }}</MetaChip>
                </div>
                <span class="font-mono text-[11px] text-muted-foreground">{{ log.id }}</span>
              </div>
              <p v-if="log.summary" class="mt-1 break-words text-xs text-foreground">
                {{ log.summary }}
              </p>
            </div>
          </div>
        </section>
      </template>
    </div>

    <GalleryLightbox
      :file="previewGalleryFile"
      :image-url="previewGalleryFile ? previewGalleryFile.url : ''"
      :size-label="previewGalleryFile ? formatBytes(previewGalleryFile.size) : ''"
      :copied="Boolean(previewGalleryFile && copiedArtifactPath === previewGalleryFile.path)"
      :show-actions="true"
      :show-tag-action="false"
      :show-retry-action="false"
      @close="closeArtifactPreview"
      @download="downloadLightboxFile"
      @copy="copyLightboxFile"
    />
  </ModalShell>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, onBeforeUnmount, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Button } from 'nanocat-ui'
import type { ApiClientError } from '@/api/client'
import type { GalleryFile } from '@/api/gallery'
import {
  artifactStatusMeta,
  artifactToGalleryFile,
  callerKindLabel,
  formatTaskElapsed,
  formatTaskTimestamp,
  generationStateMeta,
  imageTasksApi,
  operationLabel,
  recoveryReasonLabel,
  recoveryStateMeta,
  settlementStateMeta,
  storageSummaryMeta,
  type ImageTaskArtifactView,
  type ImageTaskDetailResponse,
  type OpsBadgeTone,
} from '@/api/imageTasks'
import ChannelBadge from '@/components/ai/ChannelBadge.vue'
import DetailFieldCard from '@/components/ai/DetailFieldCard.vue'
import MetaChip from '@/components/ai/MetaChip.vue'
import ModalHeader from '@/components/ai/ModalHeader.vue'
import ModalShell from '@/components/ai/ModalShell.vue'
import PageLoadingState from '@/components/ai/PageLoadingState.vue'
import StateBadge from '@/components/ai/StateBadge.vue'
import StateBlock from '@/components/ai/StateBlock.vue'
import { useClipboard } from '@/composables/useClipboard'
import { createLatestRequestGuard, isRequestCanceledError } from '@/composables/useListRouteState'
import { useToast } from '@/composables/useToast'
import { onForcedSessionCleanup } from '@/composables/useUnsavedGuard'
import { downloadUrlAsFile } from '@/lib/downloads'
import { isValidOpsTaskId, setOpsHandoff } from '@/lib/opsHandoff'
import { buildGalleryTarget } from '@/router/target'

const GalleryLightbox = defineAsyncComponent(() => import('@/components/ai/GalleryLightbox.vue'))

const props = withDefaults(defineProps<{
  open: boolean
  taskId: string
  expectedEvidence?: { channelId?: string; callerKind?: string } | null
  hideGalleryAction?: boolean
  hidePendingAction?: boolean
}>(), {
  expectedEvidence: null,
  hideGalleryAction: false,
  hidePendingAction: false,
})

const emit = defineEmits<{
  (e: 'close'): void
}>()

const router = useRouter()
const toast = useToast()
const { copy } = useClipboard()

const requestGuard = createLatestRequestGuard()
const loading = ref(false)
const detail = ref<ImageTaskDetailResponse | null>(null)
const loadError = ref('')
const loadErrorStatus = ref<number | undefined>(undefined)
const previewArtifact = ref<ImageTaskArtifactView | null>(null)
const downloadingIndex = ref<number | null>(null)
const copiedArtifactPath = ref('')
let copyResetTimer: number | null = null
let previouslyFocusedElement: HTMLElement | null = null
let keydownListenerAttached = false

function handleDocumentKeydown(event: KeyboardEvent) {
  if (event.key !== 'Escape' || !props.open) return
  event.preventDefault()
  event.stopPropagation()
  if (previewArtifact.value) {
    closeArtifactPreview()
    return
  }
  handleClose()
}

function attachKeyboardAndCaptureFocus() {
  if (typeof document === 'undefined') return
  if (!previouslyFocusedElement) {
    const active = document.activeElement
    if (active && typeof (active as HTMLElement).focus === 'function') {
      previouslyFocusedElement = active as HTMLElement
    }
  }
  if (!keydownListenerAttached) {
    document.addEventListener('keydown', handleDocumentKeydown)
    keydownListenerAttached = true
  }
}

function detachKeyboardAndRestoreFocus(restoreFocus = true) {
  if (typeof document !== 'undefined' && keydownListenerAttached) {
    document.removeEventListener('keydown', handleDocumentKeydown)
    keydownListenerAttached = false
  }
  const target = previouslyFocusedElement
  previouslyFocusedElement = null
  if (restoreFocus && target && typeof target.focus === 'function') {
    if (target.isConnected !== false) {
      try {
        target.focus()
      } catch {
        // 忽略已不可聚焦元素
      }
    }
  }
}

const isNotFoundError = computed(() => loadErrorStatus.value === 404)

const loadErrorTitle = computed(() => {
  if (loadErrorStatus.value === 404) return '未找到对应图片任务'
  if (loadErrorStatus.value === 403) return '无权访问或归属校验不通过'
  if (loadErrorStatus.value === 409) return '任务状态或归属发生冲突'
  if (loadErrorStatus.value === 503) return '图片任务查询暂不可用'
  return '加载图片任务详情失败'
})

const genMeta = computed(() =>
  generationStateMeta(detail.value?.item.generation_state || detail.value?.item.status),
)
const settleMeta = computed(() => settlementStateMeta(detail.value?.settlement.state))
const storageMeta = computed(() => storageSummaryMeta(detail.value?.item.storage_summary))
const recMeta = computed(() => recoveryStateMeta(detail.value?.recovery.state))

const canLocateInGallery = computed(() => {
  if (!detail.value) return false
  if (detail.value.artifacts.length > 0) return true
  const status = String(detail.value.item.status || '').toLowerCase()
  return detail.value.item.succeeded_count > 0 || status === 'succeeded' || status === 'result_saved'
})

const settlementNarrative = computed(() => {
  const s = detail.value?.settlement
  if (!s) return ''
  if (s.state === 'settled') {
    if (s.usage_entry_aggregated_or_pruned) {
      return '已完成唯一用量结算；对应的原始用量明细行已归并或按保留策略清理，但已结算事实不受影响。'
    }
    if (s.usage_entry_present) {
      return '已完成唯一用量结算，且保留对应的独立用量明细行。'
    }
    return '已完成唯一用量结算。'
  }
  return settlementStateMeta(s.state).description
})

const externalAttemptsLabel = computed(() => {
  const rec = detail.value?.recovery
  if (!rec) return '-'
  if (rec.max_external_attempts > 0) {
    return `${rec.external_attempts} / ${rec.max_external_attempts} 轮`
  }
  return `${rec.external_attempts} 轮（无外部回查上限）`
})

const formattedRecoveryReason = computed(() => {
  const code = detail.value?.recovery.reason_code
  if (!code) return ''
  const human = recoveryReasonLabel(code)
  return human === code ? code : `${human}（${code}）`
})

const basicFields = computed(() => {
  const item = detail.value?.item
  if (!item) return []
  const fields: Array<{ label: string; value: string; copyable?: boolean; wide?: boolean }> = [
    { label: '任务 ID', value: item.task_id, copyable: true, wide: true },
    { label: '操作类型', value: operationLabel(item.operation) },
    { label: '渠道 / 线路', value: [item.channel_id, item.line_id].filter(Boolean).join(' / ') || '-' },
    { label: '模型', value: item.model || '-', copyable: true },
    {
      label: '调用来源',
      value: [callerKindLabel(item.caller_kind), item.caller_label].filter(Boolean).join(' · ') || '-',
    },
    { label: '账号别名', value: item.account_alias || '-' },
    { label: '张数', value: `成功 ${item.succeeded_count} / 请求 ${item.requested_count}` },
    { label: '总耗时', value: formatTaskElapsed(item.elapsed_ms) },
    { label: '创建时间', value: formatTaskTimestamp(item.created_at) },
    { label: '更新时间', value: formatTaskTimestamp(item.updated_at) },
  ]
  if (item.error_code) {
    fields.push({ label: '错误码', value: item.error_code, copyable: true })
  }
  if (item.error_http_status && item.error_http_status > 0) {
    fields.push({ label: 'HTTP 状态码', value: String(item.error_http_status) })
  }
  return fields
})

const previewGalleryFile = computed<GalleryFile | null>(() => {
  if (!previewArtifact.value || !detail.value) return null
  return artifactToGalleryFile(previewArtifact.value, detail.value.item)
})

function formatBytes(bytes: number | undefined): string {
  const value = Number(bytes || 0)
  if (!Number.isFinite(value) || value <= 0) return ''
  if (value < 1024) return `${value} B`
  if (value < 1024 * 1024) return `${(value / 1024).toFixed(1)} KB`
  return `${(value / (1024 * 1024)).toFixed(2)} MB`
}

function relatedLogTone(bucket: string | undefined, statusCode: number | undefined): OpsBadgeTone {
  const b = String(bucket || '').toLowerCase()
  if (b === 'success' || (statusCode && statusCode >= 200 && statusCode < 300)) return 'success'
  if (b === 'limited' || statusCode === 429) return 'warning'
  if (b === 'failed' || (statusCode && statusCode >= 400)) return 'danger'
  return 'muted'
}

function clearCopyTimer() {
  if (copyResetTimer !== null) {
    window.clearTimeout(copyResetTimer)
    copyResetTimer = null
  }
}

async function copyText(value: string) {
  const clean = String(value || '').trim()
  if (!clean) return
  await copy(clean)
}

async function loadDetail(targetTaskId: string) {
  const trimmed = String(targetTaskId || '').trim()
  // 快速切换或错误时先清空旧任务详情，严禁展示其他任务的陈旧数据
  detail.value = null
  loadError.value = ''
  loadErrorStatus.value = undefined
  previewArtifact.value = null
  downloadingIndex.value = null

  if (!trimmed) return
  if (!isValidOpsTaskId(trimmed)) {
    requestGuard.cancel()
    loading.value = false
    loadErrorStatus.value = 400
    loadError.value = '任务号格式不合法，无法查询对应图片任务。'
    return
  }

  const expectedChannelId = String(props.expectedEvidence?.channelId || '').trim().toLowerCase()
  const expectedCallerKind = String(props.expectedEvidence?.callerKind || '').trim().toLowerCase()

  const handle = requestGuard.begin()
  loading.value = true
  try {
    const res = await imageTasksApi.getImageTaskDetail(trimmed, { signal: handle.signal })
    if (!handle.isCurrent()) return
    // 二次核对响应任务号与当前请求一致，防止乱序污染
    if (res.item?.task_id !== trimmed) {
      detail.value = null
      loadErrorStatus.value = 409
      loadError.value = '返回的任务号与当前请求不一致，已拒绝展示。'
      return
    }
    // 来源日志证据交叉核验：渠道或调用方归属与预期不一致时拒绝展示任务内容
    const actualChannelId = String(res.item?.channel_id || '').trim().toLowerCase()
    const actualCallerKind = String(res.item?.caller_kind || '').trim().toLowerCase()
    const conflicts: string[] = []
    if (expectedChannelId && actualChannelId !== expectedChannelId) {
      conflicts.push('渠道')
    }
    if (expectedCallerKind && actualCallerKind !== expectedCallerKind) {
      conflicts.push('调用方归属')
    }
    if (conflicts.length > 0) {
      detail.value = null
      loadErrorStatus.value = 409
      loadError.value = `返回的图片任务${conflicts.join('与')}与来源日志记录不一致，存在归属/渠道冲突，已拒绝展示该任务内容。`
      return
    }
    detail.value = res
  } catch (err: unknown) {
    if (!handle.isCurrent() || handle.signal.aborted || isRequestCanceledError(err)) {
      return
    }
    const apiErr = err as ApiClientError | undefined
    loadErrorStatus.value = apiErr?.status
    if (apiErr?.status === 404) {
      loadError.value = '未找到该图片任务，可能已被清理、未创建可见任务记录或不属于当前历史。'
    } else if (apiErr?.status === 403) {
      loadError.value = '当前会话无权访问该任务或归属校验不通过。'
    } else if (apiErr?.status === 409) {
      loadError.value = apiErr.message || '任务状态或归属存在冲突，请刷新后核查。'
    } else {
      loadError.value = apiErr?.message || '读取图片任务详情失败，请稍后重试。'
    }
  } finally {
    if (handle.isCurrent()) {
      loading.value = false
    }
  }
}

function openArtifactPreview(artifact: ImageTaskArtifactView) {
  if (!artifact.readable || !artifact.url) return
  previewArtifact.value = artifact
}

function closeArtifactPreview() {
  previewArtifact.value = null
}

async function downloadArtifact(artifact: ImageTaskArtifactView) {
  if (!artifact.readable || !artifact.url || !detail.value) return
  const targetTaskId = detail.value.item.task_id
  const file = artifactToGalleryFile(artifact, detail.value.item)
  downloadingIndex.value = artifact.image_index
  try {
    await downloadUrlAsFile(file.url, file.filename)
    toast.success(`已开始下载 ${file.filename}`)
  } catch (error: any) {
    toast.error(error?.message || '无法读取该图片文件', '下载失败')
  } finally {
    if (downloadingIndex.value === artifact.image_index && detail.value?.item.task_id === targetTaskId) {
      downloadingIndex.value = null
    }
  }
}

async function downloadLightboxFile(file: GalleryFile) {
  try {
    await downloadUrlAsFile(file.url, file.filename)
    toast.success(`已开始下载 ${file.filename}`)
  } catch (error: any) {
    toast.error(error?.message || '无法读取该图片文件', '下载失败')
  }
}

async function copyLightboxFile(file: GalleryFile) {
  if (!file.url) return
  const copyUrl = file.url.startsWith('/') && !file.url.startsWith('//') && typeof window !== 'undefined' && window.location?.origin
    ? new URL(file.url, window.location.origin).toString()
    : file.url
  const ok = await copy(copyUrl, {
    success: '同源受保护图片路径已复制。',
    error: '复制链接失败。',
  })
  if (!ok) return
  copiedArtifactPath.value = file.path
  clearCopyTimer()
  copyResetTimer = window.setTimeout(() => {
    copiedArtifactPath.value = ''
    copyResetTimer = null
  }, 1800)
}

async function locateInGallery(imageIndex?: number) {
  const current = detail.value
  if (!current?.item?.task_id) return
  const targetIndex = typeof imageIndex === 'number'
    ? imageIndex
    : current.artifacts.find((art) => art.readable && art.url)?.image_index
  const stored = setOpsHandoff({
    kind: 'gallery_task',
    taskId: current.item.task_id,
    ...(typeof targetIndex === 'number' ? { imageIndex: targetIndex } : {}),
  })
  if (!stored) {
    toast.error('当前任务号格式无效，无法建立图库定位交接。')
    return
  }
  handleClose()
  const target = buildGalleryTarget()
  await router.push({ name: target.name, query: target.query })
}

async function locateInPendingCenter() {
  const current = detail.value
  if (!current?.item?.task_id) return
  const stored = setOpsHandoff({
    kind: 'pending_task',
    taskId: current.item.task_id,
  })
  if (!stored) {
    toast.error('当前任务号格式无效，无法建立待核验交接。')
    return
  }
  handleClose()
  await router.push({ name: 'debug' })
}

function handleClose() {
  requestGuard.cancel()
  loading.value = false
  previewArtifact.value = null
  downloadingIndex.value = null
  detachKeyboardAndRestoreFocus(true)
  emit('close')
}

watch(
  () => [
    props.open,
    props.taskId,
    props.expectedEvidence?.channelId ?? '',
    props.expectedEvidence?.callerKind ?? '',
  ] as const,
  ([isOpen, nextTaskId]) => {
    if (!isOpen) {
      requestGuard.cancel()
      loading.value = false
      previewArtifact.value = null
      downloadingIndex.value = null
      detachKeyboardAndRestoreFocus(true)
      return
    }
    attachKeyboardAndCaptureFocus()
    void loadDetail(nextTaskId)
  },
  { immediate: true },
)

const removeForcedCleanup = onForcedSessionCleanup(() => {
  requestGuard.cancel()
  clearCopyTimer()
  loading.value = false
  detail.value = null
  loadError.value = ''
  previewArtifact.value = null
  downloadingIndex.value = null
  detachKeyboardAndRestoreFocus(false)
  if (props.open) {
    emit('close')
  }
})

onBeforeUnmount(() => {
  removeForcedCleanup()
  requestGuard.cancel()
  clearCopyTimer()
  detachKeyboardAndRestoreFocus(false)
})
</script>

<style scoped>
.task-detail-hero {
  border: 2px solid var(--bauhaus-ink, hsl(var(--border)));
  border-radius: var(--radius);
  background: hsl(var(--card));
  padding: 14px;
}

html[data-theme='dark'] .task-detail-hero {
  border-color: hsl(var(--border));
}

.task-dim-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--muted) / 0.25);
  padding: 3px 6px;
}

.task-dim-pill__label {
  font-size: 11px;
  font-weight: 600;
  color: hsl(var(--muted-foreground));
}

.task-detail-section {
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--card));
  padding: 12px 14px;
}

.task-detail-section__header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 10px;
  font-size: 12px;
  font-weight: 600;
  color: hsl(var(--foreground));
}

.task-detail-grid {
  display: grid;
  gap: 6px 12px;
}

.task-detail-grid__wide {
  grid-column: 1 / -1;
}

@media (min-width: 640px) {
  .task-detail-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

.artifact-row {
  display: flex;
  flex-direction: column;
  gap: 10px;
  border: 1px solid hsl(var(--border));
  border-radius: var(--radius);
  background: hsl(var(--muted) / 0.16);
  padding: 10px 12px;
}

@media (min-width: 768px) {
  .artifact-row {
    flex-direction: row;
    align-items: center;
    justify-content: space-between;
  }
}

.replica-flag {
  display: inline-flex;
  align-items: center;
  border-radius: var(--radius);
  border: 1px solid hsl(var(--border));
  padding: 1px 6px;
  font-weight: 600;
}

.replica-flag.is-ok {
  border-color: color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 50%, transparent);
  background: color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 12%, transparent);
  color: var(--bauhaus-blue, #2d5da1);
}

.replica-flag.is-warn {
  border-color: color-mix(in srgb, hsl(var(--tone-warning-strong, 38 92% 40%)) 50%, transparent);
  background: color-mix(in srgb, var(--bauhaus-postit, #fff9c4) 45%, transparent);
  color: hsl(var(--foreground));
}

.replica-flag.is-off {
  background: hsl(var(--muted) / 0.45);
  color: hsl(var(--muted-foreground));
}
</style>

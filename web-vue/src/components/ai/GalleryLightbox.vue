<template>
  <Teleport to="body">
    <div v-if="file" class="lightbox" @click.self="$emit('close')">
      <div class="lightbox-content">
        <button class="lightbox-close" @click="$emit('close')">
          <Icon icon="lucide:x" />
        </button>
        <img
          v-if="canShowImage"
          :src="imageUrl"
          :alt="file.filename"
          class="lightbox-media"
        />
        <div v-else class="lightbox-placeholder" :class="{ 'is-node-disabled': isNodeDisabled }">
          <Icon :icon="isNodeDisabled ? 'lucide:server-off' : 'lucide:image-off'" class="lightbox-placeholder__icon" />
          <p class="lightbox-placeholder__title">
            {{ isNodeDisabled ? 'WebDAV 节点已停用' : '当前无可读图片副本' }}
          </p>
          <p class="lightbox-placeholder__desc">
            {{ isNodeDisabled
              ? `该图片当前仅存放在已停用的 WebDAV 节点${file.webdav_node_id ? `（${file.webdav_node_id}）` : ''}中，请在「系统设置 → 图片存储」重新启用该节点后恢复读取。`
              : (replicaInfo?.tooltip || '本地与远端副本均不可用，图库索引与归属记录已保留。') }}
          </p>
        </div>
        <div class="lightbox-footer">
          <div class="lightbox-meta">
            <span class="lightbox-meta__name" :title="file.path">{{ file.filename }}</span>
            <span v-if="sizeLabel" class="lightbox-meta__item">{{ sizeLabel }}</span>
            <span v-if="file.created_at" class="lightbox-meta__item">生成于 {{ file.created_at }}</span>
            <span v-if="replicaInfo && !isLogPreview" class="lightbox-meta__badge" :class="`is-${replicaInfo.tone}`">
              {{ replicaInfo.label }}
            </span>
            <span v-if="file.webdav_node_id" class="lightbox-meta__item">节点 {{ file.webdav_node_id }}</span>
            <span v-if="file.first_verified_at" class="lightbox-meta__item">
              首次核验 {{ formatReplicaDateTime(file.first_verified_at) }}
            </span>
          </div>
          <p v-if="replicaInfo?.canRetry && replicaInfo.sanitizedError" class="lightbox-sync-error">
            补传失败：{{ replicaInfo.sanitizedError }}
          </p>
          <div v-if="canShowDownload || canShowCopy || canShowTag || canShowRetry" class="lightbox-actions">
            <button
              v-if="canShowRetry"
              class="lightbox-btn lightbox-btn--retry"
              :disabled="retrying"
              @click="emitFile('retry-sync')"
            >
              <Icon :icon="retrying ? 'lucide:loader-2' : 'lucide:rotate-cw'" :class="{ 'animate-spin': retrying }" />
              {{ retrying ? '重试中...' : '重试补传' }}
            </button>
            <button
              v-if="canShowDownload"
              class="lightbox-btn"
              :disabled="isUnavailableMedia"
              :title="isNodeDisabled ? '节点已停用，重新启用后恢复下载' : (isUnavailableMedia ? '当前无可读副本' : '')"
              @click="emitFile('download')"
            >
              <Icon icon="lucide:download" />
              下载
            </button>
            <button v-if="canShowCopy" class="lightbox-btn" @click="emitFile('copy')">
              <Icon :icon="copied ? 'lucide:check' : 'lucide:copy'" />
              {{ copied ? '已复制' : '复制链接' }}
            </button>
            <button v-if="canShowTag" class="lightbox-btn" @click="emitFile('edit-tags')">
              <Icon icon="lucide:tag" />
              标签
            </button>
          </div>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { Icon } from '@iconify/vue'
import type { GalleryFile } from '@/api/gallery'
import { formatReplicaDateTime, resolveReplicaState } from '@/lib/mediaReplica'

const props = withDefaults(defineProps<{
  file: GalleryFile | null
  imageUrl: string
  sizeLabel: string
  copied: boolean
  showActions?: boolean
  showDownloadAction?: boolean
  showCopyAction?: boolean
  showTagAction?: boolean
  showRetryAction?: boolean
  retrying?: boolean
}>(), {
  showActions: true,
  showDownloadAction: true,
  showCopyAction: true,
  showTagAction: true,
  showRetryAction: false,
  retrying: false,
})

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'download', file: GalleryFile): void
  (e: 'copy', file: GalleryFile): void
  (e: 'edit-tags', file: GalleryFile): void
  (e: 'retry-sync', file: GalleryFile): void
}>()

const replicaInfo = computed(() => (props.file ? resolveReplicaState(props.file) : null))
const isLogPreview = computed(() => props.file?.storage === 'log')
const isNodeDisabled = computed(() => Boolean(!isLogPreview.value && replicaInfo.value?.isNodeDisabled))
const isUnavailableMedia = computed(() => Boolean(!isLogPreview.value && replicaInfo.value?.isUnavailable))
const canShowImage = computed(() => Boolean(props.imageUrl) && !isUnavailableMedia.value)
const canShowDownload = computed(() => props.showActions && props.showDownloadAction)
const canShowCopy = computed(() => props.showActions && props.showCopyAction)
const canShowTag = computed(() => props.showActions && props.showTagAction)
const canShowRetry = computed(() => Boolean(props.showActions && props.showRetryAction && replicaInfo.value?.canRetry))

function emitFile(event: 'download' | 'copy' | 'edit-tags' | 'retry-sync') {
  if (!props.file) return
  emit(event, props.file)
}
</script>

<style scoped>
.lightbox {
  position: fixed;
  inset: 0;
  z-index: 220;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px;
  background: var(--overlay-backdrop);
}

.lightbox-content {
  position: relative;
  display: flex;
  max-width: 92vw;
  max-height: 92vh;
  flex-direction: column;
  align-items: center;
}

.lightbox-close {
  position: absolute;
  top: -40px;
  right: -4px;
  display: flex;
  width: 34px;
  height: 34px;
  align-items: center;
  justify-content: center;
  border: 1px solid rgba(255, 255, 255, 0.18);
  border-radius: var(--radius);
  background: rgba(255, 255, 255, 0.14);
  color: white;
  cursor: pointer;
  transition: background 0.15s;
}

.lightbox-close:hover {
  background: rgba(255, 255, 255, 0.28);
}

.lightbox-media {
  max-width: 100%;
  max-height: 80vh;
  border-radius: var(--gallery-radius, var(--radius));
  object-fit: contain;
}

.lightbox-placeholder {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 10px;
  width: min(86vw, 28rem);
  min-height: 15rem;
  padding: 28px 24px;
  border: 1px solid rgba(255, 255, 255, 0.22);
  border-radius: var(--gallery-radius, var(--radius));
  background: rgba(24, 24, 28, 0.86);
  color: rgba(255, 255, 255, 0.9);
  text-align: center;
}

.lightbox-placeholder.is-node-disabled {
  border-color: rgba(250, 214, 102, 0.65);
  background: rgba(54, 42, 14, 0.84);
}

.lightbox-placeholder__icon {
  width: 40px;
  height: 40px;
  opacity: 0.88;
}

.lightbox-placeholder__title {
  margin: 0;
  font-size: 15px;
  font-weight: 700;
}

.lightbox-placeholder__desc {
  margin: 0;
  font-size: 12px;
  line-height: 1.55;
  color: rgba(255, 255, 255, 0.78);
}

.lightbox-footer {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
  width: min(100%, 42rem);
  margin-top: 12px;
}

.lightbox-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  gap: 8px 12px;
  max-width: 100%;
  font-size: 12px;
  line-height: 1.4;
  color: rgba(255, 255, 255, 0.78);
  text-align: center;
}

.lightbox-meta__name {
  max-width: min(100%, 28rem);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.lightbox-meta__item {
  white-space: nowrap;
}

.lightbox-meta__badge {
  display: inline-flex;
  align-items: center;
  padding: 2px 7px;
  border-radius: var(--radius);
  border: 1px solid rgba(255, 255, 255, 0.35);
  background: rgba(255, 255, 255, 0.12);
  color: #ffffff;
  font-size: 11px;
  font-weight: 600;
  white-space: nowrap;
}

.lightbox-meta__badge.is-success {
  border-color: rgba(110, 180, 255, 0.7);
  background: rgba(45, 93, 161, 0.72);
}

.lightbox-meta__badge.is-info {
  border-color: rgba(130, 196, 255, 0.65);
  background: rgba(34, 72, 118, 0.72);
}

.lightbox-meta__badge.is-warning {
  border-color: rgba(250, 214, 102, 0.75);
  background: rgba(128, 98, 22, 0.78);
}

.lightbox-meta__badge.is-danger {
  border-color: rgba(255, 115, 115, 0.8);
  background: rgba(185, 38, 38, 0.82);
}

.lightbox-sync-error {
  max-width: 100%;
  border-radius: var(--radius);
  border: 1px solid rgba(248, 113, 113, 0.5);
  background: rgba(153, 27, 27, 0.45);
  padding: 5px 10px;
  font-size: 11px;
  line-height: 1.45;
  color: #fee2e2;
  text-align: center;
  word-break: break-word;
}

.lightbox-btn--retry {
  border-color: rgba(251, 191, 36, 0.75);
  background: rgba(180, 83, 9, 0.35);
}

.lightbox-btn:disabled {
  cursor: not-allowed;
  opacity: 0.6;
}

.lightbox-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  gap: 8px;
}

.lightbox-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 5px 10px;
  border: 1px solid rgba(255, 255, 255, 0.35);
  border-radius: var(--radius);
  background: transparent;
  color: white;
  font-size: 11px;
  cursor: pointer;
  transition: background 0.15s, border-color 0.15s;
}

.lightbox-btn:hover {
  border-color: rgba(255, 255, 255, 0.65);
  background: rgba(255, 255, 255, 0.1);
}

/* 窄屏：关闭钮收进画面内，操作钮加大，尊重 safe-area */
@media (max-width: 640px) {
  .lightbox {
    padding:
      max(12px, env(safe-area-inset-top, 0px))
      max(12px, env(safe-area-inset-right, 0px))
      max(16px, env(safe-area-inset-bottom, 0px))
      max(12px, env(safe-area-inset-left, 0px));
  }

  .lightbox-content {
    max-width: 100%;
    max-height: 100%;
    width: 100%;
  }

  .lightbox-close {
    top: 8px;
    right: 8px;
    z-index: 3;
    width: 40px;
    height: 40px;
    border-width: 1.5px;
    background: rgba(0, 0, 0, 0.45);
  }

  .lightbox-media {
    max-height: min(70vh, calc(100dvh - 11rem));
  }

  .lightbox-footer {
    gap: 8px;
    margin-top: 10px;
    padding-bottom: env(safe-area-inset-bottom, 0px);
  }

  .lightbox-meta {
    gap: 6px 10px;
    font-size: 12px;
  }

  .lightbox-actions {
    gap: 8px;
    width: 100%;
  }

  .lightbox-btn {
    min-height: 40px;
    padding: 8px 14px;
    font-size: 13px;
    gap: 6px;
  }
}
</style>

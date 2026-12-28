<template>
  <article
    class="gallery-image-card gallery-item"
    :class="{ 'is-selected': selected, 'is-expired': replica.isUnavailable }"
  >
    <div class="media-wrapper" @click="$emit('preview', file)">
      <img
        v-if="canRenderImage"
        :src="imageUrl"
        :alt="file.filename"
        loading="lazy"
        class="media-content"
        @error="$emit('image-error', $event, file)"
      />
      <div v-else class="media-fallback" :class="{ 'is-node-disabled': replica.isNodeDisabled }">
        <Icon :icon="replica.isNodeDisabled ? 'lucide:server-off' : 'lucide:image-off'" class="h-8 w-8" />
        <span class="media-fallback__title">
          {{ replica.isNodeDisabled ? '节点已停用' : (replica.isUnavailable ? '副本不可用' : '无法预览') }}
        </span>
        <span v-if="replica.isNodeDisabled" class="media-fallback__hint">
          重新启用节点后恢复读取
        </span>
      </div>

      <div class="media-topline">
        <span></span>
        <div class="media-topline__right">
          <ChannelBadge
            v-if="channelId"
            :channel="channelId"
            size="xs"
            force
            class="media-channel-badge"
          />
          <Tooltip :text="replica.tooltip">
            <span class="media-badge" :class="badgeToneClass">{{ replica.label }}</span>
          </Tooltip>
        </div>
      </div>

      <div class="media-overlay">
        <button
          v-if="replica.canRetry"
          type="button"
          class="overlay-btn warning"
          title="重试补传"
          :disabled="retrying"
          @click.stop="$emit('retry-sync', file)"
        >
          <Icon :icon="retrying ? 'lucide:loader-2' : 'lucide:rotate-cw'" :class="{ 'animate-spin': retrying }" />
        </button>
        <button type="button" class="overlay-btn" title="复制链接" @click.stop="$emit('copy', file)">
          <Icon :icon="copied ? 'lucide:check' : 'lucide:copy'" />
        </button>
        <button type="button" class="overlay-btn" title="编辑标签" @click.stop="$emit('edit-tags', file)">
          <Icon icon="lucide:tag" />
        </button>
        <button
          type="button"
          class="overlay-btn"
          :title="replica.isNodeDisabled ? '节点已停用，重新启用后可下载' : (replica.isUnavailable ? '当前无可读副本' : '下载')"
          :disabled="replica.isUnavailable"
          @click.stop="$emit('download', file)"
        >
          <Icon icon="lucide:download" />
        </button>
      </div>
    </div>

    <div class="file-info">
      <p class="file-name" :title="file.path">{{ file.filename }}</p>
      <div class="file-meta">
        <span>{{ sizeLabel }}</span>
        <span v-if="dimensions">{{ dimensions }}</span>
        <Tooltip
          v-if="localCountdownText"
          :text="localCountdownTooltip"
        >
          <span class="file-countdown">{{ localCountdownText }}</span>
        </Tooltip>
        <Tooltip
          v-else-if="remoteStatusMeta"
          :text="remoteStatusMeta.tooltip"
        >
          <span class="file-remote-note">{{ remoteStatusMeta.label }}</span>
        </Tooltip>
      </div>

      <div v-if="replica.canRetry" class="sync-failed-bar">
        <span
          class="sync-failed-bar__msg"
          :title="replica.sanitizedError || '远端补传失败，可点击重试'"
        >
          <Icon icon="lucide:circle-alert" class="h-3 w-3 shrink-0" />
          <span class="truncate">{{ replica.sanitizedError || '远端补传失败' }}</span>
        </span>
        <button
          type="button"
          class="sync-failed-bar__retry"
          :disabled="retrying"
          @click.stop="$emit('retry-sync', file)"
        >
          {{ retrying ? '重试中...' : '重试补传' }}
        </button>
      </div>

      <div v-if="file.tags.length" class="tag-row">
        <button
          v-for="tag in file.tags"
          :key="`${file.path}-${tag}`"
          type="button"
          class="tag-chip"
          @click="$emit('tag-click', tag)"
        >
          {{ tag }}
        </button>
      </div>
    </div>
  </article>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { Icon } from '@iconify/vue'
import { Tooltip } from 'nanocat-ui'
import type { GalleryFile } from '@/api/gallery'
import { formatReplicaDuration, resolveReplicaState } from '@/lib/mediaReplica'
import ChannelBadge from './ChannelBadge.vue'

const props = withDefaults(defineProps<{
  file: GalleryFile
  selected?: boolean
  previewable: boolean
  copied: boolean
  imageUrl: string
  storageLabel?: string
  sizeLabel: string
  dimensions: string
  timeRemaining: string
  /** 渠道 id（chatgpt / vivify / igly） */
  channelId?: string
  /** 当前卡片是否正在执行单张重试补传 */
  retrying?: boolean
}>(), {
  selected: false,
  storageLabel: '',
  channelId: '',
  retrying: false,
})

defineEmits<{
  (e: 'preview', file: GalleryFile): void
  (e: 'image-error', event: Event, file: GalleryFile): void
  (e: 'copy', file: GalleryFile): void
  (e: 'edit-tags', file: GalleryFile): void
  (e: 'download', file: GalleryFile): void
  (e: 'tag-click', tag: string): void
  (e: 'retry-sync', file: GalleryFile): void
}>()

const replica = computed(() => resolveReplicaState(props.file))
// 防御性拦截：不可读（含 node_disabled）卡片绝不渲染 <img>，避免触发必 503 的 /image-thumbnails/* 请求
const canRenderImage = computed(() => props.previewable && !replica.value.isUnavailable)

const badgeToneClass = computed(() => {
  if (replica.value.tone === 'danger') return 'danger'
  if (replica.value.tone === 'warning') return 'warning'
  if (replica.value.tone === 'success') return 'success'
  if (replica.value.tone === 'info') return 'info'
  return ''
})

const localCountdownText = computed(() => {
  if (!replica.value.hasReadableLocal) return ''
  if (props.file.expires_in_seconds === null || props.file.expires_in_seconds <= 0) return ''
  return props.timeRemaining || formatReplicaDuration(props.file.expires_in_seconds)
})

const localCountdownTooltip = computed(() => {
  if (!localCountdownText.value) return ''
  if (replica.value.hasReadableRemote) {
    return `本地副本将在 ${localCountdownText.value} 后到期，到期后仍可从 WebDAV 远端按需回读`
  }
  return `本地副本将在 ${localCountdownText.value} 后自动清理`
})

const remoteStatusMeta = computed(() => {
  if (replica.value.hasReadableLocal || !replica.value.hasReadableRemote) return null
  const remoteRemain = props.file.remote_expires_in_seconds
  if (typeof remoteRemain === 'number' && remoteRemain > 0) {
    const formatted = formatReplicaDuration(remoteRemain)
    return {
      label: `远端 ${formatted}`,
      tooltip: `本地副本已不可用，远端副本将在 ${formatted} 后到期（按首次上传核验成功时间起算）`,
    }
  }
  if (props.file.local_expired) {
    return {
      label: '远端可读',
      tooltip: '本地原图已过期，当前由 WebDAV 远端提供授权回读',
    }
  }
  return null
})
</script>

<style scoped>
.gallery-item {
  --gallery-card-bg: hsl(var(--card));
  --gallery-card-border: hsl(var(--border));
  --gallery-card-hover-border: var(--bauhaus-ink);
  --gallery-card-shadow: 3px 3px 0 0 var(--bauhaus-ink);
  --gallery-media-bg: hsl(var(--muted));
  --gallery-badge-bg: rgba(255, 255, 255, 0.92);
  --gallery-badge-fg: hsl(var(--foreground));
  --gallery-float-bg: rgba(255, 255, 255, 0.92);
  --gallery-float-border: rgba(255, 255, 255, 0.6);
  --gallery-float-fg: hsl(var(--foreground));
  --gallery-float-hover-bg: hsl(var(--foreground));
  --gallery-float-hover-fg: hsl(var(--card));

  display: flex;
  height: 100%;
  flex-direction: column;
  overflow: hidden;
  border: 2px solid var(--gallery-card-border);
  border-radius: var(--radius);
  background: var(--gallery-card-bg);
  transition: border-color 0.12s, box-shadow 0.08s, transform 0.08s;
}

.gallery-item:hover {
  border-color: var(--gallery-card-hover-border);
  box-shadow: var(--gallery-card-shadow);
  transform: translate(-1px, -1px);
}

.gallery-item.is-selected {
  border-color: var(--bauhaus-blue);
  box-shadow: 3px 3px 0 0 var(--bauhaus-blue);
}

.gallery-item.is-expired {
  opacity: 0.68;
}

.media-wrapper {
  position: relative;
  aspect-ratio: 1 / 1;
  overflow: hidden;
  cursor: pointer;
  background: var(--gallery-media-bg);
}

.media-content {
  display: block;
  width: 100%;
  height: 100%;
  object-fit: cover;
  transition: transform 0.2s, opacity 0.2s;
}

.media-fallback {
  display: flex;
  width: 100%;
  height: 100%;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 6px;
  padding: 0 12px;
  text-align: center;
  color: hsl(var(--muted-foreground));
  font-size: 12px;
}

.media-fallback__title {
  font-weight: 600;
}

.media-fallback__hint {
  font-size: 10px;
  line-height: 1.35;
  opacity: 0.85;
}

.media-fallback.is-node-disabled {
  color: hsl(var(--tone-warning-foreground, var(--foreground)));
  background: hsl(var(--tone-warning-bg, 48 96% 89%) / 0.32);
}

.gallery-item:hover .media-content {
  transform: scale(1.025);
}

.media-topline {
  position: absolute;
  top: 8px;
  left: 8px;
  right: 8px;
  z-index: 2;
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
  pointer-events: none;
}

.media-topline :deep(*) {
  pointer-events: auto;
}

.media-topline__right {
  display: inline-flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.media-channel-badge {
  box-shadow: 0 0 0 1px rgba(255, 255, 255, 0.55);
  backdrop-filter: blur(8px);
}

.media-badge {
  display: inline-flex;
  align-items: center;
  padding: 3px 7px;
  border: 1px solid var(--bauhaus-ink);
  border-radius: var(--radius);
  background: var(--gallery-badge-bg);
  color: var(--gallery-badge-fg);
  font-size: 10px;
  font-weight: 600;
  line-height: 1.2;
  white-space: nowrap;
  box-shadow: var(--shadow-hard-sm);
  backdrop-filter: blur(8px);
}

.media-badge.success {
  border-color: var(--bauhaus-blue, #2d5da1);
  background: var(--bauhaus-blue, #2d5da1);
  color: #ffffff;
}

.media-badge.info {
  border-color: var(--bauhaus-blue, #2d5da1);
  background: color-mix(in srgb, var(--bauhaus-blue, #2d5da1) 18%, white);
  color: var(--bauhaus-blue, #2d5da1);
}

.media-badge.warning {
  border-color: var(--bauhaus-ink, #2d2d2d);
  background: var(--bauhaus-postit, #fff9c4);
  color: var(--bauhaus-ink, #2d2d2d);
}

.media-badge.danger {
  border-color: var(--bauhaus-red);
  background: var(--bauhaus-red);
  color: white;
}

.media-overlay {
  position: absolute;
  inset: auto 8px 8px 8px;
  z-index: 2;
  display: flex;
  justify-content: flex-end;
  gap: 6px;
  opacity: 0;
  transition: opacity 0.15s;
}

.media-wrapper:hover .media-overlay,
.gallery-item.is-selected .media-overlay {
  opacity: 1;
}

.overlay-btn {
  display: inline-flex;
  width: 30px;
  height: 30px;
  align-items: center;
  justify-content: center;
  border: 1.5px solid var(--bauhaus-ink);
  border-radius: var(--radius);
  background: var(--gallery-float-bg);
  color: var(--gallery-float-fg);
  cursor: pointer;
  transition: background 0.12s, color 0.12s, transform 0.08s, box-shadow 0.08s;
  backdrop-filter: blur(8px);
}

.overlay-btn:disabled {
  cursor: not-allowed;
  opacity: 0.6;
}

.overlay-btn:hover:not(:disabled) {
  transform: translate(-1px, -1px);
  box-shadow: 2px 2px 0 0 var(--bauhaus-ink);
  background: var(--gallery-float-hover-bg);
  color: var(--gallery-float-hover-fg);
}

.overlay-btn.warning:hover:not(:disabled) {
  background: var(--bauhaus-blue, #2d5da1);
  color: white;
}

.overlay-btn.danger:hover:not(:disabled) {
  background: var(--bauhaus-red);
  color: white;
}

.overlay-btn svg {
  width: 15px;
  height: 15px;
}

.file-info {
  display: flex;
  min-height: 88px;
  flex: 1 1 auto;
  flex-direction: column;
  padding: 10px;
}

.file-name {
  margin: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 12px;
  font-weight: 600;
  color: hsl(var(--foreground));
}

.file-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-top: 6px;
  min-height: 16px;
  font-size: 11px;
  color: hsl(var(--muted-foreground));
}

.file-countdown {
  color: hsl(25 95% 53%);
  font-weight: 500;
  cursor: help;
}

.file-remote-note {
  color: var(--bauhaus-blue, #2d5da1);
  font-weight: 600;
  cursor: help;
}

.sync-failed-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  margin-top: 7px;
  border: 1px solid hsl(var(--tone-error-border, 0 84% 60%) / 0.45);
  border-radius: var(--radius);
  background: hsl(var(--tone-error-bg, 0 93% 94%) / 0.7);
  padding: 4px 6px;
  font-size: 10px;
  color: hsl(var(--tone-error-foreground, var(--destructive)));
}

.sync-failed-bar__msg {
  display: inline-flex;
  min-width: 0;
  flex: 1 1 auto;
  align-items: center;
  gap: 4px;
}

.sync-failed-bar__retry {
  flex: 0 0 auto;
  border: 1px solid currentColor;
  border-radius: var(--radius);
  background: transparent;
  padding: 1px 6px;
  font-size: 10px;
  font-weight: 600;
  color: inherit;
  cursor: pointer;
  transition: background 0.12s, color 0.12s;
}

.sync-failed-bar__retry:hover:not(:disabled) {
  background: var(--bauhaus-red, #ff4d4d);
  border-color: var(--bauhaus-red, #ff4d4d);
  color: #ffffff;
}

.sync-failed-bar__retry:disabled {
  cursor: not-allowed;
  opacity: 0.6;
}

.tag-row {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
  margin-top: 8px;
  max-height: 23px;
  overflow: hidden;
}

.tag-chip {
  display: inline-flex;
  max-width: 100%;
  align-items: center;
  padding: 3px 8px;
  border: 1px solid hsl(var(--border));
  border-radius: 999px;
  background: hsl(var(--background));
  color: hsl(var(--muted-foreground));
  font-size: 11px;
  line-height: 1.2;
  cursor: pointer;
  transition: border-color 0.15s, color 0.15s, background 0.15s;
}

.tag-chip:hover {
  border-color: hsl(var(--primary) / 0.45);
  background: hsl(var(--primary) / 0.08);
  color: hsl(var(--foreground));
}

/* 触控 / 窄屏：hover-only 操作常显，保证可点 */
@media (hover: none), (max-width: 640px) {
  .media-overlay {
    opacity: 1;
  }

  .overlay-btn {
    width: 34px;
    height: 34px;
  }

  .gallery-item:hover {
    transform: none;
  }

  .gallery-item:hover .media-content {
    transform: none;
  }
}

@media (max-width: 640px) {
  .file-info {
    height: auto;
    min-height: 72px;
    padding: 8px;
  }

  .file-name {
    font-size: 11px;
  }

  .file-meta {
    margin-top: 4px;
    font-size: 10px;
  }

  .tag-row {
    margin-top: 6px;
  }
}

@media (max-width: 420px) {
  .file-info {
    padding: 8px;
  }
}
</style>

<style>
html[data-theme="dark"] .gallery-image-card.gallery-item {
  --gallery-card-bg: var(--bauhaus-card);
  --gallery-card-border: var(--bauhaus-line-soft);
  --gallery-card-hover-border: var(--bauhaus-ink);
  /* 深色 ink 近白，硬阴影变白框；用柔和深色投影 */
  --gallery-card-shadow: 0 3px 9px rgba(0, 0, 0, 0.55);
  --gallery-media-bg: hsl(0 0% 14%);
  --gallery-badge-bg: rgba(22, 22, 22, 0.78);
  --gallery-badge-fg: rgba(255, 255, 255, 0.9);
  --gallery-float-bg: rgba(22, 22, 22, 0.78);
  --gallery-float-border: rgba(255, 255, 255, 0.18);
  --gallery-float-fg: rgba(255, 255, 255, 0.9);
  --gallery-float-hover-bg: rgba(255, 255, 255, 0.9);
  --gallery-float-hover-fg: hsl(0 0% 8%);
}

html[data-theme="dark"] .gallery-image-card.gallery-item .media-badge.info {
  background: rgba(34, 72, 118, 0.9);
  border-color: #6ab0f3;
  color: #e6f2ff;
}

html[data-theme="dark"] .gallery-image-card.gallery-item .media-badge.warning {
  background: rgba(88, 72, 24, 0.92);
  border-color: #e7c96f;
  color: #fff6d6;
}

html[data-theme="dark"] .gallery-image-card.gallery-item .file-remote-note {
  color: #7cc0ff;
}

html[data-theme="dark"] .gallery-image-card.gallery-item .sync-failed-bar {
  background: rgba(120, 28, 28, 0.35);
  border-color: rgba(248, 113, 113, 0.45);
  color: #fecaca;
}

html[data-theme="dark"] .gallery-image-card.gallery-item.is-selected {
  box-shadow: 0 3px 9px rgba(0, 0, 0, 0.55);
}
</style>

<template>
  <div class="cg-panel">
    <FormSection
      collapsible
      icon="mdi:chat-outline"
      title="ChatGPT"
      subtitle="主体渠道：探活、出图节奏与官网会话清理。账号策略未覆盖时跟随全局默认。"
    >
      <div class="cg-stack">
        <div class="cg-hero cg-hero--on">
          <div class="cg-hero__icon" aria-hidden="true">
            <Icon icon="mdi:chat-outline" class="h-5 w-5" />
          </div>
          <div class="cg-hero__text">
            <p class="cg-hero__title">ChatGPT 渠道</p>
            <p class="cg-hero__desc">
              默认主体渠道，始终可用。本页只收 ChatGPT 私货：探活、出图节奏、图片确认与渠道账号策略。
            </p>
          </div>
          <div class="cg-hero__control">
            <span class="cg-hero__badge">主体 · 默认开</span>
          </div>
        </div>

        <!-- 账号策略：三态（跟随全局 / 开 / 关） -->
        <section class="cg-card">
          <header class="cg-card__header">
            <span class="cg-card__icon" aria-hidden="true"><Icon icon="mdi:account-cog-outline" class="h-4 w-4" /></span>
            <div class="cg-card__headtext">
              <p class="cg-card__title">账号策略</p>
              <p class="cg-card__desc">未设置则用全局默认（见基础配置）。写入 channels.chatgpt.*。</p>
            </div>
            <span class="cg-card__tag">override · global</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="自动移除异常账号">
              <template #label-extra>
                <HelpTip text="三态：跟随全局 / 开启 / 关闭。渠道覆盖优先于基础配置里的全局账号策略。" />
              </template>
              <GroupedSelectMenu
                :model-value="invalidPolicy"
                :options="triStateOptions"
                selected-indicator="none"
                aria-label="ChatGPT 自动移除异常账号"
                block
                @update:model-value="setInvalidPolicy"
              />
            </FormField>
            <FormField label="自动移除额度耗尽账号">
              <template #label-extra>
                <HelpTip text="三态：跟随全局 / 开启 / 关闭。建议 ChatGPT 默认跟随或关闭，避免误删。" />
              </template>
              <GroupedSelectMenu
                :model-value="exhaustedPolicy"
                :options="triStateOptions"
                selected-indicator="none"
                aria-label="ChatGPT 自动移除额度耗尽账号"
                block
                @update:model-value="setExhaustedPolicy"
              />
            </FormField>
            <FormField label="探活间隔">
              <template #label-extra>
                <HelpTip text="单位分钟。对应 refresh_account_interval_minute，并同步 channels.chatgpt.probe_interval_minutes。" />
              </template>
              <Input
                :model-value="probeIntervalField.input.value"
                type="number"
                step="1"
                block
                placeholder="5"
                @update:model-value="probeIntervalField.update"
              />
            </FormField>
          </div>
          <p class="cg-card__hint">
            全局默认（未单独设置时生效）：异常账号 {{ globalInvalidLabel }} · 额度耗尽 {{ globalExhaustedLabel }}
          </p>
        </section>

        <!-- 出图节奏：从基础配置挪来的 ChatGPT 超时 -->
        <section class="cg-card">
          <header class="cg-card__header">
            <span class="cg-card__icon" aria-hidden="true"><Icon icon="mdi:timer-sand" class="h-4 w-4" /></span>
            <div class="cg-card__headtext">
              <p class="cg-card__title">出图节奏</p>
              <p class="cg-card__desc">ChatGPT 官网生图的轮询、SSE 流与超时后额外等待。</p>
            </div>
            <span class="cg-card__tag">poll · stream</span>
          </header>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <FormField label="图片轮询超时">
              <template #label-extra>
                <HelpTip text="单位秒，等待上游图片结果的最长时间。" />
              </template>
              <Input
                :model-value="imagePollTimeoutField.input.value"
                type="number"
                block
                placeholder="120"
                @update:model-value="imagePollTimeoutField.update"
              />
            </FormField>
            <FormField label="上游流超时">
              <template #label-extra>
                <HelpTip text="单位秒，限制 ChatGPT 生图 SSE 流最长等待时间。" />
              </template>
              <Input
                :model-value="imageStreamTimeoutField.input.value"
                type="number"
                block
                placeholder="300"
                @update:model-value="imageStreamTimeoutField.update"
              />
            </FormField>
            <FormField label="超时继续等待">
              <template #label-extra>
                <HelpTip text="单位秒，图片超时后继续等待的额外时间。" />
              </template>
              <Input
                :model-value="imageTimeoutRetryField.input.value"
                type="number"
                block
                placeholder="30"
                @update:model-value="imageTimeoutRetryField.update"
              />
            </FormField>
          </div>
        </section>

        <!-- 图片确认：清 ChatGPT 官网会话 -->
        <section class="cg-card">
          <header class="cg-card__header">
            <span class="cg-card__icon" aria-hidden="true"><Icon icon="mdi:image-check-outline" class="h-4 w-4" /></span>
            <div class="cg-card__headtext">
              <p class="cg-card__title">图片确认</p>
              <p class="cg-card__desc">结果稳定后再返回；可选清理 ChatGPT 官网会话。</p>
            </div>
            <span class="cg-card__tag">settle · cleanup</span>
          </header>
          <div class="cg-check-grid">
            <div class="cg-check-item">
              <Checkbox
                :model-value="Boolean(settings.image_settle_enabled)"
                @update:model-value="settings.image_settle_enabled = Boolean($event)"
              >
                图片二次确认机制
              </Checkbox>
              <HelpTip text="找到图片结果后再等待指定秒数复查一次，减少结果尚未稳定时提前返回。" />
            </div>
            <div class="cg-check-item">
              <Checkbox
                :model-value="Boolean(settings.image_remove_conversation_after_result)"
                @update:model-value="settings.image_remove_conversation_after_result = Boolean($event)"
              >
                图片成功后删除官网会话
              </Checkbox>
              <HelpTip text="默认关闭。仅在图片已成功保存后尝试隐藏 ChatGPT 官网 conversation；失败只记日志，不影响返回。" />
            </div>
          </div>
          <div class="mt-3">
            <FormField label="二次确认等待（秒）">
              <Input
                :model-value="imageSettleSecondsField.input.value"
                type="number"
                block
                placeholder="5"
                :disabled="!settings.image_settle_enabled"
                @update:model-value="imageSettleSecondsField.update"
              />
            </FormField>
          </div>
        </section>

        <SurfaceBox tone="muted" density="compact" class="text-xs leading-5 text-muted-foreground">
          稳定代理 / CF 清障仍在「基础配置」公共区。本页超时与会话清理只影响 ChatGPT 出图链路。
        </SurfaceBox>
      </div>
    </FormSection>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Icon } from '@iconify/vue'
import { Checkbox, FormField, HelpTip, Input } from 'nanocat-ui'
import FormSection from '@/components/ai/FormSection.vue'
import SurfaceBox from '@/components/ai/SurfaceBox.vue'
import GroupedSelectMenu from '@/components/ui/GroupedSelectMenu.vue'
import type { ChannelSettingsEntry, Settings } from '@/types/api'

const props = defineProps<{
  settings: Settings
}>()

const CHANNEL_ID = 'chatgpt'

/** 三态：follow=null 跟随全局；on/off 写入 channels.<id> */
const triStateOptions = [
  { label: '跟随全局', value: 'follow' },
  { label: '开启', value: 'on' },
  { label: '关闭', value: 'off' },
]

type NumberFieldBinding = {
  input: ReturnType<typeof ref<string>>
  update: (value: string) => void
}

function intValue(value: number, fallback: number, min = 0, max?: number) {
  let next = Number.isFinite(value) ? Math.trunc(value) : fallback
  if (next < min) next = min
  if (typeof max === 'number' && next > max) next = max
  return next
}

function numberValue(value: number, fallback: number, min = 0, max?: number) {
  let next = Number.isFinite(value) ? value : fallback
  if (next < min) next = min
  if (typeof max === 'number' && next > max) next = max
  return next
}

function createNumberField(
  getter: () => number,
  setter: (value: number) => void,
  options: { integer?: boolean; min?: number; max?: number; fallback?: number } = {},
): NumberFieldBinding {
  const input = ref('')

  watch(getter, (value) => {
    const next = String(value)
    if (input.value !== next) input.value = next
  }, { immediate: true })

  const update = (value: string) => {
    input.value = value
    const parsed = Number(value)
    if (value.trim() === '' || !Number.isFinite(parsed)) return
    const min = options.min ?? 0
    const fallback = options.fallback ?? getter()
    const next = options.integer
      ? intValue(parsed, fallback, min, options.max)
      : numberValue(parsed, fallback, min, options.max)
    setter(next)
  }

  return { input, update }
}

function ensureChannelEntry(): ChannelSettingsEntry {
  if (!props.settings.channels || typeof props.settings.channels !== 'object') {
    props.settings.channels = {}
  }
  if (!props.settings.channels[CHANNEL_ID]) {
    props.settings.channels[CHANNEL_ID] = {}
  }
  return props.settings.channels[CHANNEL_ID]
}

function triStateFrom(value: boolean | null | undefined): string {
  if (value === true) return 'on'
  if (value === false) return 'off'
  return 'follow'
}

function applyTriState(key: 'auto_remove_invalid' | 'auto_remove_exhausted', mode: string) {
  const entry = ensureChannelEntry()
  if (mode === 'on') entry[key] = true
  else if (mode === 'off') entry[key] = false
  else entry[key] = null
}

const invalidPolicy = computed(() => triStateFrom(props.settings.channels?.[CHANNEL_ID]?.auto_remove_invalid))
const exhaustedPolicy = computed(() => triStateFrom(props.settings.channels?.[CHANNEL_ID]?.auto_remove_exhausted))

function setInvalidPolicy(value: string | number) {
  applyTriState('auto_remove_invalid', String(value))
}

function setExhaustedPolicy(value: string | number) {
  applyTriState('auto_remove_exhausted', String(value))
}

const globalInvalidLabel = computed(() => (props.settings.auto_remove_invalid_accounts ? '开' : '关'))
const globalExhaustedLabel = computed(() => (props.settings.auto_remove_rate_limited_accounts ? '开' : '关'))

// 探活：兼容顶层 refresh_account_interval_minute，并镜像 channels.chatgpt.probe_interval_minutes
const probeIntervalField = createNumberField(
  () => {
    const channelProbe = props.settings.channels?.[CHANNEL_ID]?.probe_interval_minutes
    if (typeof channelProbe === 'number' && Number.isFinite(channelProbe) && channelProbe > 0) {
      return Math.trunc(channelProbe)
    }
    return Number(props.settings.refresh_account_interval_minute ?? 5)
  },
  (value) => {
    props.settings.refresh_account_interval_minute = value
    ensureChannelEntry().probe_interval_minutes = value
  },
  { integer: true, min: 1, fallback: 5 },
)

const imagePollTimeoutField = createNumberField(
  () => Number(props.settings.image_poll_timeout_secs ?? 120),
  (value) => {
    props.settings.image_poll_timeout_secs = value
  },
  { integer: true, min: 1, fallback: 120 },
)

const imageStreamTimeoutField = createNumberField(
  () => Number(props.settings.image_stream_timeout_secs ?? 300),
  (value) => {
    props.settings.image_stream_timeout_secs = value
  },
  { integer: true, min: 1, fallback: 300 },
)

const imageTimeoutRetryField = createNumberField(
  () => Number(props.settings.image_timeout_retry_secs ?? 30),
  (value) => {
    props.settings.image_timeout_retry_secs = value
  },
  { integer: true, min: 1, fallback: 30 },
)

const imageSettleSecondsField = createNumberField(
  () => Number(props.settings.image_settle_secs ?? 5),
  (value) => {
    props.settings.image_settle_secs = value
  },
  { min: 0.5, fallback: 5 },
)
</script>

<style scoped>
.cg-panel {
  width: 100%;
  max-width: none;
  min-width: 0;
}

.cg-stack {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.cg-hero {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 14px 16px;
  border: 2px solid var(--bauhaus-line-soft);
  border-radius: var(--radius);
  background: hsl(var(--card));
  transition: border-color 0.15s ease, box-shadow 0.15s ease, background 0.15s ease;
}

.cg-hero--on {
  border-color: var(--bauhaus-ink);
  box-shadow: var(--shadow-hard-sm);
}

.cg-hero__icon {
  display: grid;
  place-items: center;
  width: 40px;
  height: 40px;
  flex-shrink: 0;
  border: 2px solid var(--bauhaus-ink);
  border-radius: var(--radius);
  background: hsl(var(--primary));
  color: hsl(var(--primary-foreground));
}

.cg-hero__text {
  min-width: 0;
  flex: 1;
}

.cg-hero__title {
  font-size: 14px;
  font-weight: 700;
  color: hsl(var(--foreground));
}

.cg-hero__desc {
  margin-top: 2px;
  font-size: 12px;
  line-height: 1.5;
  color: hsl(var(--muted-foreground));
}

.cg-hero__control {
  flex-shrink: 0;
}

.cg-hero__badge {
  display: inline-block;
  padding: 4px 10px;
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.04em;
  border: 1px solid var(--bauhaus-line-soft);
  border-radius: 999px;
  background: hsl(var(--muted));
  color: hsl(var(--muted-foreground));
}

.cg-card {
  padding: 14px 16px;
  border: 2px solid var(--bauhaus-ink);
  border-radius: var(--radius);
  background: hsl(var(--card));
  box-shadow: var(--shadow-hard-sm);
}

.cg-card__header {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-bottom: 12px;
  padding-bottom: 10px;
  border-bottom: 1px solid var(--bauhaus-line-soft);
}

.cg-card__icon {
  display: grid;
  place-items: center;
  width: 28px;
  height: 28px;
  flex-shrink: 0;
  border: 2px solid var(--bauhaus-ink);
  border-radius: var(--radius);
  background: hsl(var(--accent));
  color: hsl(var(--accent-foreground));
}

.cg-card__headtext {
  min-width: 0;
  flex: 1;
}

.cg-card__title {
  font-size: 13px;
  font-weight: 700;
  color: hsl(var(--foreground));
}

.cg-card__desc {
  margin-top: 1px;
  font-size: 12px;
  line-height: 1.45;
  color: hsl(var(--muted-foreground));
}

.cg-card__tag {
  flex-shrink: 0;
  padding: 2px 8px;
  font-size: 10px;
  font-weight: 600;
  letter-spacing: 0.04em;
  border: 1px solid var(--bauhaus-line-soft);
  border-radius: 999px;
  background: hsl(var(--muted));
  color: hsl(var(--muted-foreground));
  font-family: var(--font-mono, monospace);
}

.cg-card__hint {
  margin: 10px 0 0;
  font-size: 11px;
  line-height: 1.45;
  color: hsl(var(--muted-foreground));
}

.cg-check-grid {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.cg-check-item {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border: 1px solid var(--bauhaus-line-soft);
  border-radius: var(--radius);
  background: hsl(var(--muted) / 0.35);
}

html[data-theme='dark'] .cg-card,
html[data-theme='dark'] .cg-hero {
  background: var(--bauhaus-card);
}

html[data-theme='dark'] .cg-hero--on,
html[data-theme='dark'] .cg-card {
  box-shadow: var(--shadow-hard-soft);
}
</style>
